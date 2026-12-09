package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Subject412/dubarr/backend/internal/donor"
	"github.com/Subject412/dubarr/backend/internal/extract"
	"github.com/Subject412/dubarr/backend/internal/library"
	"github.com/Subject412/dubarr/backend/internal/naming"
	"github.com/Subject412/dubarr/backend/internal/probe"
	"github.com/Subject412/dubarr/backend/internal/queue"
	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
	"github.com/Subject412/dubarr/backend/internal/syncjob"
	"github.com/Subject412/dubarr/backend/internal/vault"
	"github.com/Subject412/dubarr/backend/internal/vaultpath"
)

// testPollDeadline bounds the wait for an asynchronous poll or worker pass to
// land a row. It is a hang guard, not a correctness signal: a loaded runner
// taking longer to reach the assertion is not a defect.
const testPollDeadline = 60 * time.Second

// TestWireScannerIngestsDonorsUngated is the M2 acceptance path at the
// composition root: discovery records dropped files as donors, never tag-gating
// them (ADR-0005). A tagged and an untagged MKV dropped into the configured
// watch folder are both ingested; neither carries a stored gate verdict, and
// GET /api/watch/files lists both with a pending donor candidate. The old
// GET /api/queue route is retired.
func TestWireScannerIngestsDonorsUngated(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	settingsStore := settings.New(st.DB)
	if err := settingsStore.Seed(ctx, dir); err != nil {
		t.Fatalf("seed settings: %v", err)
	}

	watchDir := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watchDir, 0o700); err != nil {
		t.Fatalf("mkdir watch dir: %v", err)
	}
	storageRaw, err := json.Marshal(settings.StoragePaths{
		WatchDir: watchDir,
		WorkDir:  filepath.Join(dir, "work"),
	})
	if err != nil {
		t.Fatalf("marshal storage: %v", err)
	}
	if err := settingsStore.Set(ctx, settings.KeyStoragePaths, storageRaw); err != nil {
		t.Fatalf("set storage: %v", err)
	}
	// A 1 s cadence keeps the test fast; the default is 60 s.
	watchRaw, err := json.Marshal(settings.WatchOptions{ScanIntervalSec: 1, StabilityCheckIntervalSec: 4})
	if err != nil {
		t.Fatalf("marshal watch options: %v", err)
	}
	if err := settingsStore.Set(ctx, settings.KeyWatchOptions, watchRaw); err != nil {
		t.Fatalf("set watch options: %v", err)
	}
	// ADR-0012 ships an empty default; this test asserts a configured marker on
	// the donor filename, so it sets the criterion explicitly.
	tagRaw, err := json.Marshal(settings.TargetTagFilter{
		RequiredFilenameTags: []string{"[ArcA310]"},
		TagMatchMode:         "ANY",
		EnforceTagFilter:     true,
	})
	if err != nil {
		t.Fatalf("marshal tag filter: %v", err)
	}
	if err := settingsStore.Set(ctx, settings.KeyTargetTagFilter, tagRaw); err != nil {
		t.Fatalf("set tag filter: %v", err)
	}

	sc, err := wireScanner(ctx, scannerWiring{
		Settings: settingsStore,
		Store:    st,
		Logf:     t.Logf,
	})
	if err != nil {
		t.Fatalf("wireScanner: %v", err)
	}
	if sc == nil {
		t.Fatal("wireScanner returned no scanner for a configured watch dir")
	}
	sc.Start(ctx)
	defer sc.Stop()

	// One donor carries the marker, one does not: both are donors and neither
	// is gated at discovery.
	tagged := buildWiringMKV(t, watchDir, "Shrek (2001) [ArcA310].mkv")
	untagged := buildWiringMKV(t, watchDir, "Shrek (2001) PL.DUB.mkv")

	var rows []store.ImportCandidateSummary
	deadline := time.Now().Add(testPollDeadline)
	for time.Now().Before(deadline) {
		rows, err = st.ListPendingImportCandidates(ctx)
		if err != nil {
			t.Fatalf("list candidates: %v", err)
		}
		if len(rows) == 2 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if len(rows) != 2 {
		t.Fatalf("recorded rows = %d, want both dropped MKVs", len(rows))
	}
	recorded := map[string]bool{}
	for _, row := range rows {
		recorded[row.SourceFilePath] = true
		if row.Matched {
			t.Errorf("%s: matched = true, want an unmatched donor drop", row.SourceFilePath)
		}
		if row.Eligibility != "missing_target" {
			t.Errorf("%s: eligibility = %q, want missing_target (no arr target yet)", row.SourceFilePath, row.Eligibility)
		}
	}
	if !recorded[tagged] || !recorded[untagged] {
		t.Fatalf("recorded paths = %v, want %s and %s", recorded, tagged, untagged)
	}

	// Discovery stored no gate verdict on either row.
	for _, source := range []string{tagged, untagged} {
		var raw string
		if err := st.DB.QueryRowContext(ctx,
			`SELECT COALESCE(parsed_raw_json, '') FROM import_queue WHERE source_file_path = ?`, source).Scan(&raw); err != nil {
			t.Fatalf("read parsed_raw_json for %s: %v", source, err)
		}
		if raw == "" {
			continue
		}
		var doc map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &doc); err != nil {
			t.Fatalf("parsed_raw_json for %s is not an object: %v (%s)", source, err, raw)
		}
		if _, ok := doc["gate"]; ok {
			t.Errorf("%s carries a stored gate verdict: %s", source, raw)
		}
	}

	mux := http.NewServeMux()
	queue.RegisterRoutes(mux, queue.Dependencies{
		DB:           st.DB,
		Settings:     settingsStore,
		RequireAdmin: func(h http.Handler) http.Handler { return h },
	})

	// The donor listing is the one view of a donor; GET /api/queue is retired
	// (the plan removes it so the old pairing cannot survive as a second path).
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/queue", nil))
	if rec.Code != http.StatusNotFound && rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET /api/queue = %d, want the retired route (404/405)", rec.Code)
	}

	// Both drops appear in the listing with their candidate and no gate verdict.
	// No arr is wired, so neither row can be identified.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/watch/files", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/watch/files = %d, body %s", rec.Code, rec.Body.String())
	}
	var listing struct {
		Items []struct {
			Path      string `json:"path"`
			Candidate *struct {
				Matched     bool   `json:"matched"`
				State       string `json:"state"`
				StateReason string `json:"state_reason"`
				Tracks      []struct {
					Wanted bool `json:"wanted"`
				} `json:"tracks"`
			} `json:"candidate"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listing); err != nil {
		t.Fatalf("decode watch files: %v", err)
	}
	if len(listing.Items) != 2 {
		t.Fatalf("watch items = %d, want both dropped MKVs", len(listing.Items))
	}
	listed := map[string]bool{}
	for _, item := range listing.Items {
		listed[item.Path] = true
		if item.Candidate == nil {
			t.Errorf("%s: no candidate, want the recorded donor", item.Path)
			continue
		}
		if item.Candidate.State != string(donor.StateNotIdentified) {
			t.Errorf("%s: state = %q (%s), want not_identified", item.Path, item.Candidate.State, item.Candidate.StateReason)
		}
		if item.Candidate.Matched {
			t.Errorf("%s: matched = true, want an unmatched donor drop", item.Path)
		}
		if len(item.Candidate.Tracks) != 0 {
			t.Errorf("%s: tracks = %+v, want none for an unidentified donor", item.Path, item.Candidate.Tracks)
		}
	}
	canonical := func(path string) string {
		if resolved, err := filepath.EvalSymlinks(path); err == nil {
			return resolved
		}
		return path
	}
	// Discovery does not gate a donor, so the tagged and the untagged file are
	// both listed, once each.
	if !listed[canonical(tagged)] || !listed[canonical(untagged)] {
		t.Errorf("listed paths = %v, want %s and %s", listed, tagged, untagged)
	}
}

// TestAutomaticProcessModeDoesNotApproveDonors is the regression pin for D3:
// selecting Automatic is a stored preference, not a scan-side approval. A scan
// with process_mode=automatic records the file and leaves it pending_approval;
// no sync job is born here. The automatic approval lives in the ingest match
// hook (queue.AutoMatch), which this scanner-only wiring does not run.
func TestAutomaticProcessModeDoesNotApproveDonors(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	settingsStore := settings.New(st.DB)
	if err := settingsStore.Seed(ctx, dir); err != nil {
		t.Fatalf("seed settings: %v", err)
	}

	watchDir := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watchDir, 0o700); err != nil {
		t.Fatalf("mkdir watch dir: %v", err)
	}
	storageRaw, err := json.Marshal(settings.StoragePaths{
		WatchDir: watchDir,
		WorkDir:  filepath.Join(dir, "work"),
	})
	if err != nil {
		t.Fatalf("marshal storage: %v", err)
	}
	if err := settingsStore.Set(ctx, settings.KeyStoragePaths, storageRaw); err != nil {
		t.Fatalf("set storage: %v", err)
	}
	watchRaw, err := json.Marshal(settings.WatchOptions{
		ScanIntervalSec:           1,
		StabilityCheckIntervalSec: 4,
		ProcessMode:               settings.WatchProcessAutomatic,
	})
	if err != nil {
		t.Fatalf("marshal watch options: %v", err)
	}
	if err := settingsStore.Set(ctx, settings.KeyWatchOptions, watchRaw); err != nil {
		t.Fatalf("set watch options: %v", err)
	}

	sc, err := wireScanner(ctx, scannerWiring{
		Settings: settingsStore,
		Store:    st,
		Logf:     t.Logf,
	})
	if err != nil {
		t.Fatalf("wireScanner: %v", err)
	}
	if sc == nil {
		t.Fatal("wireScanner returned no scanner for a configured watch dir")
	}
	sc.Start(ctx)
	defer sc.Stop()

	dropped := buildWiringMKV(t, watchDir, "Shrek (2001) PL.DUB.mkv")

	var (
		id     int64
		status string
	)
	deadline := time.Now().Add(testPollDeadline)
	for {
		err := st.DB.QueryRowContext(ctx,
			`SELECT id, status FROM import_queue WHERE source_file_path = ?`, dropped).
			Scan(&id, &status)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the automatic-mode scan did not record %s: %v", dropped, err)
		}
		time.Sleep(50 * time.Millisecond)
	}

	if status != "pending_approval" {
		t.Errorf("status with process_mode=automatic = %q, want pending_approval", status)
	}
	var jobs int
	if err := st.DB.QueryRowContext(ctx, `SELECT count(*) FROM sync_mux_jobs`).Scan(&jobs); err != nil {
		t.Fatalf("count sync_mux_jobs: %v", err)
	}
	if jobs != 0 {
		t.Errorf("sync_mux_jobs rows = %d with process_mode=automatic, want 0", jobs)
	}
}

// TestWireScannerWithoutWatchDirIsDisabled verifies the scanner stays off when
// storage.paths.watch_dir is unset, so a fresh install can serve the wizard.
func TestWireScannerWithoutWatchDirIsDisabled(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	settingsStore := settings.New(st.DB)
	if err := settingsStore.Seed(context.Background(), dir); err != nil {
		t.Fatalf("seed settings: %v", err)
	}

	var logged int
	sc, err := wireScanner(context.Background(), scannerWiring{
		Settings: settingsStore,
		Store:    st,
		Logf:     func(string, ...any) { logged++ },
	})
	if err != nil {
		t.Fatalf("wireScanner: %v", err)
	}
	if sc != nil {
		t.Fatal("wireScanner started a scanner without a configured watch dir")
	}
	if logged != 1 {
		t.Errorf("log calls = %d, want 1", logged)
	}
}

// TestWireLibraryRoutes mounts the library group the composition root wires:
// both read routes answer 200 on an admin-passing mux over a seeded store.
func TestWireLibraryRoutes(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	res, err := st.DB.ExecContext(ctx,
		`INSERT INTO arr_instances (name, type, base_url, api_key_enc, api_key_last4)
		 VALUES ('main', 'radarr', 'http://radarr.invalid', x'00', '0000')`)
	if err != nil {
		t.Fatalf("insert arr instance: %v", err)
	}
	instanceID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("instance id: %v", err)
	}
	if _, err := st.DB.ExecContext(ctx,
		`INSERT INTO arr_library_cache
		 (arr_instance_id, media_type, external_item_id, title, root_folder_path,
		  target_file_path, eligibility_status)
		 VALUES (?, 'movie', 1, 'Shrek', '/media/movies', '/media/movies/Shrek.mkv', 'eligible')`,
		instanceID); err != nil {
		t.Fatalf("insert library cache: %v", err)
	}

	mux := http.NewServeMux()
	library.RegisterRoutes(mux, library.Dependencies{
		DB:           st.DB,
		RequireAdmin: func(h http.Handler) http.Handler { return h },
	})

	for path, key := range map[string]string{
		"/api/library/items":  "items",
		"/api/library/health": "instances",
	} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d, body %s", path, rec.Code, rec.Body.String())
		}
		var body map[string]json.RawMessage
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
		if _, ok := body[key]; !ok {
			t.Errorf("GET %s body has no %q key: %s", path, key, rec.Body.String())
		}
	}
}

// TestWireExtractPipelineArchivesApprovedDonor is the M3-4 acceptance path at
// the composition root: GET /api/watch/files reports the donation state and the
// wanted tracks, POST /api/queue/{id}/approve records that explicit selection,
// the wired extraction worker stages the selected tracks, and the vault hook
// publishes them as immutable .{iso2}.mka files with a matching sha256 while
// leaving no staging behind.
func TestWireExtractPipelineArchivesApprovedDonor(t *testing.T) {
	rig := newExtractRig(t)
	donorPath := rig.buildWiringDonor(t, "Shrek (2001) PL.DUB.mkv", "pol", "eng")
	id := rig.seedApprovedDonor(t, donorPath, "Shrek", 2001)

	rig.startWorker(t)

	status, msg := rig.waitStatus(t, id, "completed")
	if msg != "" {
		t.Fatalf("completed row carries error %q", msg)
	}
	if status != "completed" {
		t.Fatalf("status = %q, want completed", status)
	}

	// The arr target lives under the configured media root, so the write path
	// projects the archive into vault/media/, and the file name is the template
	// stem. The settled policy exports the Polish dub and keeps the English
	// reference, so the vault holds one file per selected track.
	rows, err := rig.store.DB.Query(`
		SELECT t.file_path, t.lang_iso2, t.variant, t.codec, t.channels, t.sha256,
		       t.track_role, t.source_codec, t.source_channel_count,
		       m.vault_folder_path
		  FROM audio_tracks t JOIN vault_media m ON m.id = t.vault_media_id
		 ORDER BY t.id`)
	if err != nil {
		t.Fatalf("read archived tracks: %v", err)
	}
	defer rows.Close()
	tmpl, err := naming.Parse(settings.DefaultMovieTemplate)
	if err != nil {
		t.Fatalf("parse the shipped movie template: %v", err)
	}
	seen := map[string]bool{}
	count := 0
	for rows.Next() {
		var (
			filePath, lang, variant, codec, channels, recorded, role, mediaFolder string
			sourceCodec                                                           sql.NullString
			sourceChannels                                                        sql.NullInt64
		)
		if err := rows.Scan(&filePath, &lang, &variant, &codec, &channels, &recorded,
			&role, &sourceCodec, &sourceChannels, &mediaFolder); err != nil {
			t.Fatalf("scan archived track: %v", err)
		}
		count++
		// The hook forwards the staged role. This fixture's arr original is
		// English, so `org` makes English a shared target language and the
		// stronger archival role wins even though reference_languages names it.
		// Compression is off here, so the source provenance columns stay NULL;
		// TestHookArchivesReferenceRowWithRole covers the reference-only row.
		if role != string(store.TrackRoleArchival) {
			t.Errorf("%s track_role = %q, want %q", lang, role, store.TrackRoleArchival)
		}
		if sourceCodec.Valid || sourceChannels.Valid {
			t.Errorf("%s source provenance = (%v, %v), want NULL with reference compression off",
				lang, sourceCodec, sourceChannels)
		}
		if filepath.IsAbs(filePath) {
			t.Errorf("file_path = %q, want a vault-relative path", filePath)
		}
		if filepath.Dir(filePath) != "media" {
			t.Errorf("file_path %q is not in the projected media folder", filePath)
		}
		if mediaFolder != "media" {
			t.Errorf("vault_folder_path = %q, want the relative title folder media", mediaFolder)
		}
		stem, err := tmpl.Render(naming.Track{
			Title: "Shrek", Year: 2001, Variant: variant, Codec: codec, Channels: channels,
		})
		if err != nil {
			t.Fatalf("render the template stem: %v", err)
		}
		if want := stem + "." + lang + ".mka"; filepath.Base(filePath) != want {
			t.Errorf("archived name = %q, want the template stem %q", filepath.Base(filePath), want)
		}
		if seen[filePath] {
			t.Errorf("duplicate archived path %q", filePath)
		}
		seen[filePath] = true

		path := filepath.Join(rig.vaultDir, filePath)
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat vault file: %v", err)
		}
		if info.Mode().Perm() != 0o444 {
			t.Errorf("%s mode = %o, want 0444", filePath, info.Mode().Perm())
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read vault file: %v", err)
		}
		if len(data) == 0 {
			t.Errorf("%s is empty", filePath)
		}
		sum := sha256.Sum256(data)
		if got := hex.EncodeToString(sum[:]); got != recorded {
			t.Errorf("%s recorded sha256 = %s, want hash of file content %s", filePath, recorded, got)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate archived tracks: %v", err)
	}
	if count != 2 {
		t.Fatalf("archived tracks = %d, want one per selected language (%v)", count, seen)
	}

	// Zero staging leftovers: the import directory is gone and the extraction
	// root holds no job directories.
	rig.assertStagingEmpty(t)
}

// TestWireExtractRecordsTheMeasuredVaultDuration is #242 part 1's end-to-end
// acceptance: a Matroska-donor extraction stores its measured packet span in
// audio_tracks.duration_ms. Whether ffprobe's estimate is materially wrong is
// not required; TestStagedTrackDurationPrefersTheMeasuredLength proves the
// choice deterministically. The vault file is a real Matroska container
// (ADR-0029).
func TestWireExtractRecordsTheMeasuredVaultDuration(t *testing.T) {
	rig := newExtractRig(t)
	donorPath := rig.buildWiringAACDonor(t, "Shrek (2001) PL.DUB.mkv")
	id := rig.seedApprovedDonor(t, donorPath, "Shrek", 2001)

	rig.startWorker(t)

	status, msg := rig.waitStatus(t, id, "completed")
	if status != "completed" {
		t.Fatalf("status = %q (%s), want completed", status, msg)
	}
	if msg != "" {
		t.Fatalf("completed row carries error %q", msg)
	}

	var count int
	if err := rig.store.DB.QueryRow(`SELECT count(*) FROM audio_tracks`).Scan(&count); err != nil {
		t.Fatalf("count archived tracks: %v", err)
	}
	if count != 1 {
		t.Fatalf("audio_tracks rows = %d, want 1", count)
	}
	var (
		durationMS int64
		filePath   string
	)
	if err := rig.store.DB.QueryRow(
		`SELECT duration_ms, file_path FROM audio_tracks`).Scan(&durationMS, &filePath); err != nil {
		t.Fatalf("read the archived track: %v", err)
	}

	path := filepath.Join(rig.vaultDir, filePath)
	format := ffprobeFormatName(t, path)
	if !strings.Contains(format, "matroska") {
		t.Fatalf("vault file format = %q, want a real Matroska container (ADR-0029)", format)
	}
	span := packetSpanMS(t, path)
	estimate := formatDurationMS(t, path)
	if absDiffMS(span, estimate) <= 100 {
		t.Logf("fixture note: ffprobe's estimate %d ms is within 100 ms of the measured span %d ms; the deterministic unit test carries the distinction",
			estimate, span)
	}
	if absDiffMS(durationMS, span) > 2 {
		t.Errorf("audio_tracks.duration_ms = %d, want the measured span %d (ffprobe estimated %d)",
			durationMS, span, estimate)
	}
}

// TestVaultWriteUsesTheConfirmedLanguage is #197's end-to-end proof: an untagged
// donor track that the operator named Polish is archived as a .pl.mka with
// lang_iso2 pl, and the job born from it carries target_lang_iso2 pl, which is
// what makes the mux write --language 0:pol and --track-name 0:Polish.
func TestVaultWriteUsesTheConfirmedLanguage(t *testing.T) {
	rig := newExtractRig(t)
	donorPath := rig.buildWiringDonor(t, "Minions (2026) PL.DUB.mkv", "und", "eng")
	id := rig.seedApprovedDonorAssigned(t, donorPath, "Minions", 2026, map[int]string{1: "pl"})

	rig.startWorker(t)

	status, msg := rig.waitStatus(t, id, "completed")
	if msg != "" {
		t.Fatalf("completed row carries error %q", msg)
	}
	if status != "completed" {
		t.Fatalf("status = %q, want completed", status)
	}

	var (
		lang, filePath string
		targetLang     string
	)
	if err := rig.store.DB.QueryRow(
		`SELECT lang_iso2, file_path FROM audio_tracks WHERE lang_iso2 = 'pl'`).
		Scan(&lang, &filePath); err != nil {
		t.Fatalf("read the archived Polish track: %v", err)
	}
	if !strings.HasSuffix(filePath, ".pl.mka") {
		t.Errorf("archived file_path = %q, want a .pl.mka name", filePath)
	}
	if err := rig.store.DB.QueryRow(`SELECT target_lang_iso2 FROM sync_mux_jobs`).Scan(&targetLang); err != nil {
		t.Fatalf("read the born sync job: %v", err)
	}
	if targetLang != "pl" {
		t.Errorf("target_lang_iso2 = %q, want pl (the confirmed language)", targetLang)
	}
	rig.assertStagingEmpty(t)
}

// TestArchivePlanForProjectsTheArrFolder is the hook-level half of P5: the
// folder comes from the arr target and the library roots the mirror recorded,
// the stem from vault.naming, and a row without a target falls back to the vault
// root instead of blocking the archive.
func TestArchivePlanForProjectsTheArrFolder(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ss := settings.New(st.DB)
	if err := ss.Seed(ctx, dir); err != nil {
		t.Fatalf("seed settings: %v", err)
	}
	content := t.TempDir()
	movies := filepath.Join(content, "movies")
	tv := filepath.Join(content, "tvseries")
	for _, p := range []string{movies, tv} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", p, err)
		}
	}
	seedLibraryRoot(t, st, "movie", movies)
	seedLibraryRoot(t, st, "episode", tv)

	movieFolder := filepath.Join(movies, "Shrek (2001)")
	movieJob := store.ImportExtractionJob{
		ID: 1, MediaType: "movie", Title: "Shrek", Year: 2001,
		TargetVideoPath: filepath.Join(movieFolder, "f.mkv"),
		MediaFolderPath: movieFolder,
	}
	media, folder, stems, err := archivePlanFor(ctx, st, ss, "", movieJob, []extract.StagedTrack{
		{Variant: "dubbing", Codec: "eac3", Channels: "5.1"},
	})
	if err != nil {
		t.Fatalf("archivePlanFor(movie): %v", err)
	}
	if folder != "movies/Shrek (2001)" || media.FolderPath != "movies/Shrek (2001)" {
		t.Errorf("movie folder = %q / hint %q", folder, media.FolderPath)
	}
	if len(stems) != 1 || stems[0] != "Shrek (2001) [Dubbing EAC3 5.1]" {
		t.Errorf("movie stems = %v, want the template stem", stems)
	}

	season, episode := 1, 2
	showFolder := filepath.Join(tv, "Show")
	episodeJob := store.ImportExtractionJob{
		ID: 2, MediaType: "episode", Title: "Show",
		TargetVideoPath: filepath.Join(showFolder, "Season 01", "e.mkv"),
		MediaFolderPath: showFolder,
		SeasonNumber:    &season, EpisodeNumber: &episode,
	}
	media, folder, stems, err = archivePlanFor(ctx, st, ss, "Epilogue", episodeJob, []extract.StagedTrack{
		{Variant: "lektor", Codec: "ac3", Channels: "2.0"},
	})
	if err != nil {
		t.Fatalf("archivePlanFor(episode): %v", err)
	}
	if folder != "tvseries/Show/Season 01" || media.FolderPath != "tvseries/Show" {
		t.Errorf("episode folder = %q / hint %q", folder, media.FolderPath)
	}
	if len(stems) != 1 || stems[0] != "Show - S01E02 - Epilogue [Lektor AC3 2.0]" {
		t.Errorf("episode stems = %v, want the episode template stem", stems)
	}

	// The target vanished between approval and extraction: archive at the root
	// with the template stem rather than fail the row.
	movieJob.TargetVideoPath = ""
	media, folder, stems, err = archivePlanFor(ctx, st, ss, "", movieJob, []extract.StagedTrack{
		{Variant: "dubbing", Codec: "eac3", Channels: "5.1"},
	})
	if err != nil {
		t.Fatalf("archivePlanFor(no target): %v", err)
	}
	if folder != "" || media.FolderPath != "" {
		t.Errorf("fallback folder = %q / hint %q, want the vault root", folder, media.FolderPath)
	}
	if len(stems) != 1 || stems[0] != "Shrek (2001) [Dubbing EAC3 5.1]" {
		t.Errorf("fallback stems = %v, want the template stem", stems)
	}
}

// TestArchivePlanForSkipsARootInsideTheVault is the #192.1 defence at the write
// path: a stored media root nested with the vault must never project. The
// archive falls back to the vault root (decision 4) rather than filing audio in
// a library folder inside the vault; a valid root beside it still wins.
func TestArchivePlanForSkipsARootInsideTheVault(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ss := settings.New(st.DB)
	if err := ss.Seed(ctx, dir); err != nil {
		t.Fatalf("seed settings: %v", err)
	}
	vaultDir := filepath.Join(dir, "vault")
	nested := filepath.Join(vaultDir, "library")
	movies := filepath.Join(t.TempDir(), "movies")
	for _, p := range []string{nested, movies} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", p, err)
		}
	}
	// Roots come from the arr mirror (ADR-0025), not a setting. The vault dir
	// is still a setting, because a mirror root nested with it must be skipped
	// rather than projected into (#192.1).
	storageRaw, err := json.Marshal(settings.StoragePaths{
		VaultDir: vaultDir, WorkDir: filepath.Join(dir, "work"),
	})
	if err != nil {
		t.Fatalf("marshal storage.paths: %v", err)
	}
	if err := ss.Set(ctx, settings.KeyStoragePaths, storageRaw); err != nil {
		t.Fatalf("set storage.paths: %v", err)
	}

	seedLibraryRoot(t, st, "movie", nested)
	nestedFolder := filepath.Join(nested, "Shrek (2001)")
	job := store.ImportExtractionJob{
		ID: 1, MediaType: "movie", Title: "Shrek", Year: 2001,
		TargetVideoPath: filepath.Join(nestedFolder, "f.mkv"),
		MediaFolderPath: nestedFolder,
	}
	media, folder, stems, err := archivePlanFor(ctx, st, ss, "", job, []extract.StagedTrack{
		{Variant: "dubbing", Codec: "eac3", Channels: "5.1"},
	})
	if err != nil {
		t.Fatalf("archivePlanFor(nested root): %v", err)
	}
	if folder != "" || media.FolderPath != "" {
		t.Errorf("archived into %q / hint %q, want the vault root", folder, media.FolderPath)
	}
	if len(stems) != 1 || stems[0] != "Shrek (2001) [Dubbing EAC3 5.1]" {
		t.Errorf("nested-root stems = %v, want the template stem", stems)
	}

	// The nested root is skipped, not the whole set: an untainted root still
	// projects its folder.
	seedLibraryRoot(t, st, "movie", movies)
	movieFolder := filepath.Join(movies, "Shrek (2001)")
	job.TargetVideoPath = filepath.Join(movieFolder, "f.mkv")
	job.MediaFolderPath = movieFolder
	media, folder, _, err = archivePlanFor(ctx, st, ss, "", job, []extract.StagedTrack{
		{Variant: "dubbing", Codec: "eac3", Channels: "5.1"},
	})
	if err != nil {
		t.Fatalf("archivePlanFor(valid root): %v", err)
	}
	if folder != "movies/Shrek (2001)" || media.FolderPath != "movies/Shrek (2001)" {
		t.Errorf("folder = %q / hint %q, want the valid root's projection", folder, media.FolderPath)
	}
}

// TestArchivePlanForRendersTheImdbIDAtTheProjectedPath is the write-path half
// of the {ImdbId} contract. A template that uses the token must land the archive
// at exactly the path the Vault projection (vaultpath.Expected) derives,
// otherwise every fresh archive is immediately needs_organise.
func TestArchivePlanForRendersTheImdbIDAtTheProjectedPath(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ss := settings.New(st.DB)
	if err := ss.Seed(ctx, dir); err != nil {
		t.Fatalf("seed settings: %v", err)
	}

	movies := filepath.Join(t.TempDir(), "movies")
	movieFolder := filepath.Join(movies, "Shrek (2001)")
	vaultDir := filepath.Join(dir, "vault")
	workDir := filepath.Join(dir, "work")
	for _, p := range []string{movieFolder, vaultDir, workDir} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", p, err)
		}
	}
	storageRaw, err := json.Marshal(settings.StoragePaths{
		VaultDir: vaultDir,
		WorkDir:  workDir,
	})
	if err != nil {
		t.Fatalf("marshal storage.paths: %v", err)
	}
	if err := ss.Set(ctx, settings.KeyStoragePaths, storageRaw); err != nil {
		t.Fatalf("set storage.paths: %v", err)
	}
	seedLibraryRoot(t, st, "movie", movies)
	const movieTemplate = "{Title} ({Year}) [{ImdbId}]"
	namingRaw, err := json.Marshal(settings.VaultNaming{
		MovieTemplate:   movieTemplate,
		EpisodeTemplate: settings.DefaultEpisodeTemplate,
	})
	if err != nil {
		t.Fatalf("marshal vault.naming: %v", err)
	}
	if err := ss.Set(ctx, settings.KeyVaultNaming, namingRaw); err != nil {
		t.Fatalf("set vault.naming: %v", err)
	}

	job := store.ImportExtractionJob{
		ID: 1, MediaType: "movie", Title: "Shrek", Year: 2001,
		IMDBID:          "tt0126029",
		TargetVideoPath: filepath.Join(movieFolder, "f.mkv"),
		MediaFolderPath: movieFolder,
	}
	staged := []extract.StagedTrack{{
		Variant: "dubbing", Codec: "eac3", Channels: "5.1", ChannelCount: 6, Language: "pol",
	}}
	media, folder, stems, err := archivePlanFor(ctx, st, ss, "", job, staged)
	if err != nil {
		t.Fatalf("archivePlanFor: %v", err)
	}
	mediaID, err := st.EnsureVaultMedia(ctx, media)
	if err != nil {
		t.Fatalf("EnsureVaultMedia: %v", err)
	}
	set, err := st.CreateVaultSet(ctx, store.VaultSetCreate{
		GroupUUID: "group-imdb", VaultMediaID: mediaID,
	})
	if err != nil {
		t.Fatalf("CreateVaultSet: %v", err)
	}

	stagedDir := filepath.Join(workDir, "extract", "1")
	if err := os.MkdirAll(stagedDir, 0o700); err != nil {
		t.Fatalf("mkdir staging: %v", err)
	}
	stagedPath := filepath.Join(stagedDir, "donor.pl.mka")
	if err := os.WriteFile(stagedPath, []byte("imdb payload"), 0o600); err != nil {
		t.Fatalf("write staged: %v", err)
	}
	writer, err := vault.New(vault.Dependencies{Store: st, Settings: ss, DataDir: dir})
	if err != nil {
		t.Fatalf("vault.New: %v", err)
	}
	entry, err := writer.Write(ctx, vault.Request{
		StagedPath:   stagedPath,
		BaseName:     stems[0],
		Folder:       folder,
		Language:     "pol",
		Media:        media,
		SetID:        set.ID,
		Variant:      "dubbing",
		Codec:        "eac3",
		Channels:     "5.1",
		ChannelCount: 6,
	})
	if err != nil {
		t.Fatalf("Write: %v", err)
	}

	movieTmpl, err := naming.Parse(movieTemplate)
	if err != nil {
		t.Fatalf("Parse(%q): %v", movieTemplate, err)
	}
	episodeTmpl, err := naming.Parse(settings.DefaultEpisodeTemplate)
	if err != nil {
		t.Fatalf("parse the episode template: %v", err)
	}
	projection, failure := vaultpath.Folder(vaultDir, job.TargetVideoPath, job.MediaFolderPath, []string{movies})
	if failure != vaultpath.FailureNone {
		t.Fatalf("Folder: %q", failure)
	}
	expected, err := vaultpath.Expected(naming.Track{
		Title: "Shrek", Year: 2001, Variant: "dubbing", Codec: "eac3",
		Channels: "5.1", LangISO2: "pl", IMDBID: job.IMDBID,
	}, "movie", projection, movieTmpl, episodeTmpl)
	if err != nil {
		t.Fatalf("Expected: %v", err)
	}
	if got, want := entry.Path, filepath.Join(vaultDir, expected); got != want {
		t.Fatalf("archived path = %q, want vaultpath.Expected %q", got, want)
	}
	if strings.HasSuffix(entry.Path, "[].pl.mka") || !strings.Contains(filepath.Base(entry.Path), job.IMDBID) {
		t.Fatalf("archived name = %q, want the IMDb id rendered", filepath.Base(entry.Path))
	}
}

// TestWireExtractPipelineFailsCorruptDonorCleanly covers the failure side: a
// donor that becomes corrupt after its tracks were approved can never be
// silently extracted. The worker re-probes the donor, fails the row with a
// reason, creates no vault file and leaves no staging behind.
func TestWireExtractPipelineFailsCorruptDonorCleanly(t *testing.T) {
	rig := newExtractRig(t)
	donorPath := rig.buildWiringDonor(t, "Broken (2020) PL.DUB.mkv", "pol", "eng")
	id := rig.seedApprovedDonor(t, donorPath, "Broken", 2020)

	// The file is replaced after approval: the recorded stream indexes and
	// languages no longer describe it, and a fresh probe cannot read it.
	if err := os.WriteFile(donorPath, []byte("this is not matroska"), 0o600); err != nil {
		t.Fatalf("corrupt donor: %v", err)
	}

	rig.startWorker(t)

	status, msg := rig.waitStatus(t, id, "failed")
	if status != "failed" || msg == "" {
		t.Fatalf("status = %q err %q, want failed with a reason", status, msg)
	}
	entries, err := os.ReadDir(rig.vaultDir)
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("read vault dir: %v", err)
	}
	if len(entries) > 0 {
		// A successful archive may have created folders, but a failed
		// extraction must never publish a track anywhere under the vault.
		err := filepath.WalkDir(rig.vaultDir, func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !entry.IsDir() {
				t.Errorf("vault file %q created for a failed extraction", path)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk vault: %v", err)
		}
	}
	rig.assertStagingEmpty(t)
}

// extractRig is the composition-root fixture shared by the M3-4 tests.
type extractRig struct {
	t        *testing.T
	dir      string
	mediaDir string
	vaultDir string
	workDir  string
	store    *store.Store
	settings *settings.Store
	worker   *extract.Worker
}

func newExtractRig(t *testing.T) *extractRig {
	t.Helper()
	for _, name := range []string{"mkvmerge", "ffprobe"} {
		if _, err := exec.LookPath(name); err != nil {
			t.Skipf("%s not on PATH: %v", name, err)
		}
	}
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	settingsStore := settings.New(st.DB)
	if err := settingsStore.Seed(context.Background(), dir); err != nil {
		t.Fatalf("seed settings: %v", err)
	}
	rig := &extractRig{
		t:        t,
		dir:      dir,
		mediaDir: filepath.Join(dir, "media"),
		vaultDir: filepath.Join(dir, "vault"),
		workDir:  filepath.Join(dir, "work"),
		store:    st,
		settings: settingsStore,
	}
	if err := os.MkdirAll(rig.mediaDir, 0o700); err != nil {
		t.Fatalf("mkdir media: %v", err)
	}
	raw, err := json.Marshal(settings.StoragePaths{
		WatchDir: rig.mediaDir,
		VaultDir: rig.vaultDir,
		WorkDir:  rig.workDir,
	})
	if err != nil {
		t.Fatalf("marshal storage: %v", err)
	}
	if err := settingsStore.Set(context.Background(), settings.KeyStoragePaths, raw); err != nil {
		t.Fatalf("set storage: %v", err)
	}
	seedLibraryRoot(t, st, "movie", rig.mediaDir)
	return rig
}

// seedLibraryRoot records a library root on an arr mirror row: the vault
// projection reads its roots from arr_library_cache.root_folder_path now that
// storage.paths.media_roots has retired (ADR-0025). A fixture that configured a
// root but wrote no cache row would project outside_media_roots. The fixture
// instance created when no instance of that kind exists is disabled, so nothing
// here reaches an arr through it.
func seedLibraryRoot(t *testing.T, st *store.Store, mediaType, root string) {
	t.Helper()
	ctx := context.Background()
	kind := "radarr"
	if mediaType == "episode" {
		kind = "sonarr"
	}
	var instanceID int64
	err := st.DB.QueryRowContext(ctx,
		`SELECT id FROM arr_instances WHERE type = ? ORDER BY id LIMIT 1`, kind).Scan(&instanceID)
	if errors.Is(err, sql.ErrNoRows) {
		res, ierr := st.DB.ExecContext(ctx,
			`INSERT INTO arr_instances (name, type, base_url, api_key_enc, api_key_last4, enabled)
			 VALUES ('fixture-roots', ?, 'http://fixture.invalid', X'00', '0000', 0)`, kind)
		if ierr != nil {
			t.Fatalf("insert fixture arr instance: %v", ierr)
		}
		if instanceID, ierr = res.LastInsertId(); ierr != nil {
			t.Fatalf("fixture arr instance id: %v", ierr)
		}
	} else if err != nil {
		t.Fatalf("read arr instance: %v", err)
	}
	// 0006 makes (instance, media type, external_item_id) unique. Arr ids are
	// positive, so one below the current minimum is a free fixture id.
	if _, err := st.DB.ExecContext(ctx,
		`INSERT INTO arr_library_cache
		 (arr_instance_id, media_type, external_item_id, title, media_folder_path,
		  root_folder_path, eligibility_status)
		 VALUES (?, ?,
		         (SELECT COALESCE(MIN(external_item_id), 0) - 1
		            FROM arr_library_cache WHERE arr_instance_id = ? AND media_type = ?),
		         'fixture root', ?, ?, 'missing_target')`,
		instanceID, mediaType, instanceID, mediaType, root, root); err != nil {
		t.Fatalf("seed library root %s: %v", root, err)
	}
}

func (r *extractRig) startWorker(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	w, err := wireExtractWorker(ctx, extractWiring{
		Settings: r.settings,
		Store:    r.store,
		DataDir:  r.dir,
		Interval: 20 * time.Millisecond,
		Logf:     t.Logf,
	})
	if err != nil {
		t.Fatalf("wireExtractWorker: %v", err)
	}
	if w == nil {
		t.Fatal("wireExtractWorker returned no worker for configured storage")
	}
	w.Start(ctx)
	t.Cleanup(w.Stop)
	r.worker = w
}

// buildWiringDonor muxes one tiny WAV audio track per language into a donor MKV
// under the media root.
func (r *extractRig) buildWiringDonor(t *testing.T, name string, langs ...string) string {
	t.Helper()
	mkvmerge, err := exec.LookPath("mkvmerge")
	if err != nil {
		t.Skipf("mkvmerge not on PATH: %v", err)
	}
	out := filepath.Join(r.mediaDir, name)
	args := []string{"-o", out, "--quiet"}
	for i, lang := range langs {
		wav := filepath.Join(t.TempDir(), fmt.Sprintf("track-%d.wav", i))
		writeWiringWAV(t, wav)
		args = append(args, "--language", "0:"+lang, wav)
	}
	if outp, err := exec.Command(mkvmerge, args...).CombinedOutput(); err != nil {
		t.Fatalf("mkvmerge donor: %v: %s", err, outp)
	}
	return out
}

// buildWiringAACDonor renders a 5 s AAC track and muxes it into a Matroska
// donor under the media root, tagged Polish. The extractor stages it as a real
// Matroska container (ADR-0029).
func (r *extractRig) buildWiringAACDonor(t *testing.T, name string) string {
	t.Helper()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skipf("ffmpeg not on PATH: %v", err)
	}
	mkvmerge, err := exec.LookPath("mkvmerge")
	if err != nil {
		t.Skipf("mkvmerge not on PATH: %v", err)
	}
	src := filepath.Join(t.TempDir(), "aac-source.mp4")
	args := []string{
		"-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=5",
		"-ac", "2", "-c:a", "aac", "-b:a", "128k", src,
	}
	if outp, err := exec.Command(ffmpeg, args...).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg aac donor: %v: %s", err, outp)
	}
	out := filepath.Join(r.mediaDir, name)
	if outp, err := exec.Command(mkvmerge, "-o", out, "--quiet",
		"--language", "0:pol", src).CombinedOutput(); err != nil {
		t.Fatalf("mkvmerge aac donor: %v: %s", err, outp)
	}
	return out
}

// ffprobeBinary resolves ffprobe, skipping the test when the host lacks it.
func ffprobeBinary(t *testing.T) string {
	t.Helper()
	path, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skipf("ffprobe not on PATH: %v", err)
	}
	return path
}

// ffprobeFormatName returns ffprobe's format_name for path.
func ffprobeFormatName(t *testing.T, path string) string {
	t.Helper()
	outp, err := exec.Command(ffprobeBinary(t), "-v", "error",
		"-show_entries", "format=format_name",
		"-of", "default=noprint_wrappers=1:nokey=1", path).Output()
	if err != nil {
		t.Fatalf("ffprobe format_name %s: %v", path, err)
	}
	return strings.TrimSpace(string(outp))
}

// formatDurationMS returns ffprobe's format-level duration estimate in ms.
func formatDurationMS(t *testing.T, path string) int64 {
	t.Helper()
	outp, err := exec.Command(ffprobeBinary(t), "-v", "error",
		"-show_entries", "format=duration",
		"-of", "default=noprint_wrappers=1:nokey=1", path).Output()
	if err != nil {
		t.Fatalf("ffprobe format duration %s: %v", path, err)
	}
	seconds, err := strconv.ParseFloat(strings.TrimSpace(string(outp)), 64)
	if err != nil {
		t.Fatalf("parse format duration %q: %v", strings.TrimSpace(string(outp)), err)
	}
	return int64(math.Round(seconds * 1000))
}

// packetSpanMS returns max(pts+duration) − min(pts) over the first audio
// stream's packets, rounded to ms. It is test-local on purpose: the production
// primitive is unexported in internal/extract.
func packetSpanMS(t *testing.T, path string) int64 {
	t.Helper()
	outp, err := exec.Command(ffprobeBinary(t), "-v", "error",
		"-select_streams", "a:0",
		"-show_entries", "packet=pts_time,duration_time",
		"-of", "csv=p=0", path).Output()
	if err != nil {
		t.Fatalf("ffprobe packets %s: %v", path, err)
	}
	var minPts, maxEnd float64
	seen := false
	for _, line := range strings.Split(strings.TrimSpace(string(outp)), "\n") {
		fields := strings.Split(strings.TrimSpace(line), ",")
		if len(fields) < 2 {
			continue
		}
		pts, err := strconv.ParseFloat(strings.TrimSpace(fields[0]), 64)
		if err != nil {
			continue
		}
		dur, err := strconv.ParseFloat(strings.TrimSpace(fields[1]), 64)
		if err != nil {
			dur = 0
		}
		end := pts + dur
		if !seen || pts < minPts {
			minPts = pts
		}
		if !seen || end > maxEnd {
			maxEnd = end
		}
		seen = true
	}
	if !seen {
		t.Fatalf("ffprobe reported no packet timing for %s", path)
	}
	return int64(math.Round((maxEnd - minPts) * 1000))
}

// absDiffMS returns |a - b| in milliseconds.
func absDiffMS(a, b int64) int64 {
	if a > b {
		return a - b
	}
	return b - a
}

// seedApprovedDonor links a pending candidate to an eligible arr target and
// approves it through the real queue API. The listing's donation state names the
// wanted tracks; approve posts exactly those, as the Donors page does.
func (r *extractRig) seedApprovedDonor(t *testing.T, donorPath, title string, year int) int64 {
	t.Helper()
	return r.seedApprovedDonorAssigned(t, donorPath, title, year, nil)
}

// rigTargetProbeJSON is #516's matched-target answer for the rig's plain-text
// target stubs. They exist to satisfy the regular-file check and are not media
// files, so the fixture stands in for a target video carrying one audio track.
const rigTargetProbeJSON = `{"format":{"format_name":"matroska","duration":"600.0"},"streams":[
 {"index":0,"codec_type":"audio","codec_name":"eac3","channels":6,"channel_layout":"5.1","duration":"600.0","tags":{"language":"eng"}}]}`

// approveProber is the prober the rig wires into queue.RegisterRoutes through
// the same queue.Dependencies.Prober seam main.go uses. Approval now probes the
// matched target as well as the donor (#516); the fixtures build real donor MKVs
// but a plain-text target stub, so the donor goes to the host ffprobe and only
// targetPath gets the canned one-audio-track answer. A blanket canned probe
// would hide a real donor's tracks, and a real probe on the stub would refuse
// the row as unprobeable.
func (r *extractRig) approveProber(targetPath string) *probe.Prober {
	return probe.New(probe.Dependencies{
		FFprobePath: "ffprobe",
		LookPath:    func(string) (string, error) { return "ffprobe", nil },
		Run: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			if len(args) > 0 && args[len(args)-1] == targetPath {
				return []byte(rigTargetProbeJSON), nil
			}
			return exec.CommandContext(ctx, name, args...).Output()
		},
		CacheSize: -1,
	})
}

// seedApprovedDonorAssigned is seedApprovedDonor with the operator's language
// assignments, sent as the listing's ?assign query and confirmed in the approve
// body the way the Donors page does after a track is named.
func (r *extractRig) seedApprovedDonorAssigned(t *testing.T, donorPath, title string, year int, assign map[int]string) int64 {
	t.Helper()
	// The scanner and the listing both record the canonical path
	// (import_queue.source_file_path is that resolution), so seed the row the
	// same way.
	if resolved, err := filepath.EvalSymlinks(donorPath); err == nil {
		donorPath = resolved
	}
	ctx := context.Background()
	targetPath := filepath.Join(r.mediaDir, fmt.Sprintf("%s (%d) [ArcA310].mkv", title, year))
	if err := os.WriteFile(targetPath, []byte("target"), 0o644); err != nil {
		t.Fatalf("write target: %v", err)
	}

	res, err := r.store.DB.ExecContext(ctx,
		`INSERT INTO arr_instances (name, type, base_url, api_key_enc, api_key_last4)
		 VALUES ('main', 'radarr', 'http://radarr.invalid', x'00', '0000')`)
	if err != nil {
		t.Fatalf("insert arr instance: %v", err)
	}
	instanceID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("instance id: %v", err)
	}
	res, err = r.store.DB.ExecContext(ctx,
		`INSERT INTO arr_library_cache
		 (arr_instance_id, media_type, external_item_id, title, original_language_iso2, year,
		  target_file_path, audio_languages_json, eligibility_status)
		 VALUES (?, 'movie', 1, ?, 'en', ?, ?, '["en"]', 'eligible')`,
		instanceID, title, year, targetPath)
	if err != nil {
		t.Fatalf("insert library cache: %v", err)
	}
	cacheID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("cache id: %v", err)
	}

	created, err := r.store.RecordImportCandidate(ctx, donorPath, filepath.Base(donorPath), 1)
	if err != nil || !created {
		t.Fatalf("RecordImportCandidate: created=%v err=%v", created, err)
	}
	if _, err := r.store.DB.ExecContext(ctx,
		`UPDATE import_queue SET matched_arr_instance_id = ?, matched_library_cache_id = ?
		 WHERE source_file_path = ?`, instanceID, cacheID, donorPath); err != nil {
		t.Fatalf("link candidate: %v", err)
	}

	mux := http.NewServeMux()
	queue.RegisterRoutes(mux, queue.Dependencies{
		DB:           r.store.DB,
		Settings:     r.settings,
		Prober:       r.approveProber(targetPath),
		RequireAdmin: func(h http.Handler) http.Handler { return h },
	})
	var id int64
	if err := r.store.DB.QueryRowContext(ctx,
		`SELECT id FROM import_queue WHERE source_file_path = ?`, donorPath).Scan(&id); err != nil {
		t.Fatalf("queue id: %v", err)
	}

	// The listing is what the operator sees: the donation state and the track
	// table. Approve sends the wanted stream indexes back explicitly.
	listingPath := "/api/watch/files"
	if len(assign) > 0 {
		parts := make([]string, 0, len(assign))
		for stream, lang := range assign {
			parts = append(parts, fmt.Sprintf("%d:%d:%s", id, stream, lang))
		}
		listingPath += "?assign=" + strings.Join(parts, ",")
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, listingPath, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/watch/files = %d, body %s", rec.Code, rec.Body.String())
	}
	var listing struct {
		Items []struct {
			Path      string `json:"path"`
			Candidate *struct {
				State  string `json:"state"`
				Tracks []struct {
					StreamIndex int    `json:"stream_index"`
					Language    string `json:"language"`
					Wanted      bool   `json:"wanted"`
				} `json:"tracks"`
			} `json:"candidate"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listing); err != nil {
		t.Fatalf("decode watch files: %v", err)
	}
	var (
		state     string
		selection []map[string]any
	)
	for _, item := range listing.Items {
		if item.Path != donorPath || item.Candidate == nil {
			continue
		}
		state = item.Candidate.State
		for _, track := range item.Candidate.Tracks {
			if !track.Wanted {
				continue
			}
			entry := map[string]any{
				"stream_index": track.StreamIndex,
				"lang_iso2":    track.Language,
			}
			if _, named := assign[track.StreamIndex]; named {
				entry["language_confirmed"] = true
			}
			selection = append(selection, entry)
		}
	}
	if state != string(donor.StateReady) {
		t.Fatalf("%s: donation state = %q, want ready", donorPath, state)
	}
	if len(selection) == 0 {
		t.Fatalf("%s: listing named no wanted track to approve", donorPath)
	}
	body, err := json.Marshal(map[string]any{"tracks": selection})
	if err != nil {
		t.Fatalf("marshal approve body: %v", err)
	}
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/queue/%d/approve", id), bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST approve = %d, body %s", rec.Code, rec.Body.String())
	}
	return id
}

func (r *extractRig) waitStatus(t *testing.T, id int64, want string) (status, errMsg string) {
	t.Helper()
	deadline := time.Now().Add(testPollDeadline)
	for {
		if err := r.store.DB.QueryRow(`SELECT status, COALESCE(error_message, '') FROM import_queue WHERE id = ?`, id).
			Scan(&status, &errMsg); err != nil {
			t.Fatalf("read queue status: %v", err)
		}
		if status == want {
			return status, errMsg
		}
		if time.Now().After(deadline) {
			return status, errMsg
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (r *extractRig) assertStagingEmpty(t *testing.T) {
	t.Helper()
	root := filepath.Join(r.workDir, "extract")
	entries, err := os.ReadDir(root)
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("read staging root: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("staging leftovers: %v", vaultNames(entries))
	}
}

func writeWiringWAV(t *testing.T, path string) {
	t.Helper()
	const (
		sampleRate = 8000
		samples    = 800
		dataLen    = samples * 2
	)
	var buf bytes.Buffer
	buf.WriteString("RIFF")
	binary.Write(&buf, binary.LittleEndian, uint32(36+dataLen))
	buf.WriteString("WAVEfmt ")
	binary.Write(&buf, binary.LittleEndian, uint32(16))
	binary.Write(&buf, binary.LittleEndian, uint16(1))
	binary.Write(&buf, binary.LittleEndian, uint16(1))
	binary.Write(&buf, binary.LittleEndian, uint32(sampleRate))
	binary.Write(&buf, binary.LittleEndian, uint32(sampleRate*2))
	binary.Write(&buf, binary.LittleEndian, uint16(2))
	binary.Write(&buf, binary.LittleEndian, uint16(16))
	buf.WriteString("data")
	binary.Write(&buf, binary.LittleEndian, uint32(dataLen))
	buf.Write(make([]byte, dataLen))
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatalf("write wav: %v", err)
	}
}

func vaultNames(entries []os.DirEntry) []string {
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

// buildWiringMKV muxes a tiny WAV into dir/name with mkvmerge, skipping when
// mkvtoolnix is unavailable (it is on PATH in production and CI).
func buildWiringMKV(t *testing.T, dir, name string) string {
	t.Helper()
	mkvmerge, err := exec.LookPath("mkvmerge")
	if err != nil {
		t.Skipf("mkvmerge not on PATH: %v", err)
	}

	wav := filepath.Join(t.TempDir(), "source.wav")
	const (
		sampleRate = 8000
		samples    = 800
		dataLen    = samples * 2
	)
	var buf bytes.Buffer
	buf.WriteString("RIFF")
	binary.Write(&buf, binary.LittleEndian, uint32(36+dataLen))
	buf.WriteString("WAVEfmt ")
	binary.Write(&buf, binary.LittleEndian, uint32(16))
	binary.Write(&buf, binary.LittleEndian, uint16(1))
	binary.Write(&buf, binary.LittleEndian, uint16(1))
	binary.Write(&buf, binary.LittleEndian, uint32(sampleRate))
	binary.Write(&buf, binary.LittleEndian, uint32(sampleRate*2))
	binary.Write(&buf, binary.LittleEndian, uint16(2))
	binary.Write(&buf, binary.LittleEndian, uint16(16))
	buf.WriteString("data")
	binary.Write(&buf, binary.LittleEndian, uint32(dataLen))
	buf.Write(make([]byte, dataLen))
	if err := os.WriteFile(wav, buf.Bytes(), 0o600); err != nil {
		t.Fatalf("write wav: %v", err)
	}

	out := filepath.Join(dir, name)
	if outp, err := exec.Command(mkvmerge, "-o", out, "--quiet", wav).CombinedOutput(); err != nil {
		t.Fatalf("mkvmerge: %v: %s", err, outp)
	}
	return out
}

// TestReplaceTrackIDForMatchesTheStream is the wiring half of a manual upgrade:
// the approval records the row to replace on the selection entry for one stream,
// and only that stream's write carries it. Every other stream, and every
// ordinary archive, passes 0 so the writer keeps the write-once path.
func TestReplaceTrackIDForMatchesTheStream(t *testing.T) {
	tracks := []store.ImportTrackSelection{
		{StreamIndex: 1, LangISO2: "pl", ReplaceVaultTrackID: 42},
		{StreamIndex: 2, LangISO2: "en"},
	}
	if got := replaceTrackIDFor(tracks, 1); got != 42 {
		t.Errorf("replaceTrackIDFor(stream 1) = %d, want 42", got)
	}
	if got := replaceTrackIDFor(tracks, 2); got != 0 {
		t.Errorf("replaceTrackIDFor(stream 2) = %d, want 0", got)
	}
	if got := replaceTrackIDFor(tracks, 9); got != 0 {
		t.Errorf("replaceTrackIDFor(absent stream 9) = %d, want 0", got)
	}

	archive := []store.ImportTrackSelection{
		{StreamIndex: 0, LangISO2: "pl"},
		{StreamIndex: 1, LangISO2: "en"},
	}
	for _, stream := range []int{0, 1} {
		if got := replaceTrackIDFor(archive, stream); got != 0 {
			t.Errorf("ordinary archive stream %d = %d, want 0", stream, got)
		}
	}
	if got := replaceTrackIDFor(nil, 0); got != 0 {
		t.Errorf("no selection = %d, want 0", got)
	}
}

// TestVaultHookReplacesTheChosenTrackInPlace is #130's end-to-end proof at the
// hook: an approval carrying ReplaceVaultTrackID reaches vault.Writer, so a
// second pass over the same language keeps the audio_tracks row and its path,
// records the swap and parks the previous bytes in the audited trash instead of
// archiving a second track. A plain selection still archives a new row.
func TestVaultHookReplacesTheChosenTrackInPlace(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ss := settings.New(st.DB)
	if err := ss.Seed(ctx, dir); err != nil {
		t.Fatalf("seed settings: %v", err)
	}
	mediaDir := filepath.Join(dir, "media")
	movieFolder := filepath.Join(mediaDir, "Shrek (2001)")
	vaultDir := filepath.Join(dir, "vault")
	workDir := filepath.Join(dir, "work")
	for _, p := range []string{movieFolder, vaultDir, workDir} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", p, err)
		}
	}
	storageRaw, err := json.Marshal(settings.StoragePaths{VaultDir: vaultDir, WorkDir: workDir})
	if err != nil {
		t.Fatalf("marshal storage.paths: %v", err)
	}
	if err := ss.Set(ctx, settings.KeyStoragePaths, storageRaw); err != nil {
		t.Fatalf("set storage.paths: %v", err)
	}
	seedLibraryRoot(t, st, "movie", mediaDir)
	target := filepath.Join(movieFolder, "Shrek.mkv")
	if err := os.WriteFile(target, []byte("target"), 0o644); err != nil {
		t.Fatalf("write target: %v", err)
	}

	res, err := st.DB.ExecContext(ctx,
		`INSERT INTO import_queue (source_file_path, filename, file_size, status)
		 VALUES ('/w/donor.mkv', 'donor.mkv', 1024, 'extracting')`)
	if err != nil {
		t.Fatalf("insert the approving queue row: %v", err)
	}
	queueID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("queue id: %v", err)
	}

	job := store.ImportExtractionJob{
		ID: queueID, Filename: "Shrek (2001) PL.DUB.mkv", MediaType: "movie",
		Title: "Shrek", Year: 2001,
		TargetVideoPath: target,
		MediaFolderPath: movieFolder,
	}
	writer, err := vault.New(vault.Dependencies{Store: st, Settings: ss, DataDir: dir})
	if err != nil {
		t.Fatalf("vault.New: %v", err)
	}
	hook := newVaultHook(writer, st, ss)
	stagedDir := filepath.Join(workDir, "extract", "1")
	if err := os.MkdirAll(stagedDir, 0o700); err != nil {
		t.Fatalf("mkdir staging: %v", err)
	}
	stage := func(name, content string) string {
		t.Helper()
		// The writer removes an emptied import directory, so each pass re-creates it.
		if err := os.MkdirAll(stagedDir, 0o700); err != nil {
			t.Fatalf("mkdir staging: %v", err)
		}
		path := filepath.Join(stagedDir, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatalf("write staged %s: %v", name, err)
		}
		return path
	}
	track := extract.StagedTrack{
		StreamIndex: 5, Language: "pol", Variant: "dubbing", Codec: "ac3",
		Channels: "2.0", ChannelCount: 2, Duration: time.Second,
	}

	// A plain selection archives a new row; the second pass replaces it.
	oldContent := "old ac3 polish dub"
	first := track
	first.SourceFPS = 25
	first.Path = stage("old.pl.mka", oldContent)
	job.SelectedTracks = []store.ImportTrackSelection{{StreamIndex: 5, LangISO2: "pl"}}
	if err := hook(ctx, job, []extract.StagedTrack{first}); err != nil {
		t.Fatalf("vault hook (archive): %v", err)
	}

	var (
		oldID    int64
		oldPath  string
		oldSHA   string
		trackCnt int
	)
	if err := st.DB.QueryRowContext(ctx, `SELECT count(*) FROM audio_tracks`).Scan(&trackCnt); err != nil {
		t.Fatalf("count audio_tracks: %v", err)
	}
	if trackCnt != 1 {
		t.Fatalf("audio_tracks rows after the archive = %d, want 1", trackCnt)
	}
	if err := st.DB.QueryRowContext(ctx,
		`SELECT id, file_path, sha256 FROM audio_tracks`).Scan(&oldID, &oldPath, &oldSHA); err != nil {
		t.Fatalf("read the archived track: %v", err)
	}
	oldDigest := sha256.Sum256([]byte(oldContent))
	if hex.EncodeToString(oldDigest[:]) != oldSHA {
		t.Fatalf("archived sha256 = %s, want the old bytes' digest", oldSHA)
	}

	newContent := "better ac3 polish dub"
	second := track
	// The replacement donor's rate must land on the kept row; the old donor's 25
	// must not survive the swap.
	second.SourceFPS = 24
	second.Path = stage("new.pl.mka", newContent)
	job.SelectedTracks = []store.ImportTrackSelection{{
		StreamIndex: 5, LangISO2: "pl", ReplaceVaultTrackID: oldID,
	}}
	if err := hook(ctx, job, []extract.StagedTrack{second}); err != nil {
		t.Fatalf("vault hook (replace): %v", err)
	}

	newDigest := sha256.Sum256([]byte(newContent))
	wantNewSHA := hex.EncodeToString(newDigest[:])
	var (
		gotID   int64
		gotPath string
		gotSHA  string
		gotFPS  float64
	)
	if err := st.DB.QueryRowContext(ctx, `SELECT count(*) FROM audio_tracks`).Scan(&trackCnt); err != nil {
		t.Fatalf("count audio_tracks: %v", err)
	}
	if trackCnt != 1 {
		t.Fatalf("audio_tracks rows after the replacement = %d, want the same row", trackCnt)
	}
	if err := st.DB.QueryRowContext(ctx,
		`SELECT id, file_path, sha256, source_fps FROM audio_tracks`).Scan(&gotID, &gotPath, &gotSHA, &gotFPS); err != nil {
		t.Fatalf("read the replaced track: %v", err)
	}
	if gotID != oldID || gotPath != oldPath {
		t.Errorf("replacement row = (%d, %q), want the kept identity (%d, %q)", gotID, gotPath, oldID, oldPath)
	}
	if gotFPS != 24 {
		t.Errorf("replaced source_fps = %v, want the new donor's 24 (not the old row's 25)", gotFPS)
	}
	if gotSHA != wantNewSHA {
		t.Errorf("track sha256 = %s, want the new bytes' digest %s", gotSHA, wantNewSHA)
	}
	archived, err := os.ReadFile(filepath.Join(vaultDir, oldPath))
	if err != nil {
		t.Fatalf("read the vault file: %v", err)
	}
	if string(archived) != newContent {
		t.Errorf("vault file = %q, want the new bytes", archived)
	}

	var (
		auditTrack, auditQueue int64
		trashPath              string
		oldSHA256, newSHA256   string
		auditStatus            string
		actor, reason          string
	)
	rows, err := st.DB.QueryContext(ctx,
		`SELECT COALESCE(track_id, 0), COALESCE(import_queue_id, 0), trash_path,
		        old_sha256, new_sha256, status, COALESCE(actor, ''), COALESCE(reason, '')
		   FROM vault_replacements`)
	if err != nil {
		t.Fatalf("read vault_replacements: %v", err)
	}
	defer rows.Close()
	if !rows.Next() {
		t.Fatal("vault_replacements has no audit row for the swap")
	}
	if err := rows.Scan(&auditTrack, &auditQueue, &trashPath, &oldSHA256, &newSHA256,
		&auditStatus, &actor, &reason); err != nil {
		t.Fatalf("scan vault_replacements: %v", err)
	}
	if rows.Next() {
		t.Error("vault_replacements has more than one audit row for one swap")
	}
	if auditTrack != oldID || auditQueue != queueID || auditStatus != "completed" {
		t.Errorf("audit = (track %d, queue %d, %s), want (%d, %d, completed)",
			auditTrack, auditQueue, auditStatus, oldID, queueID)
	}
	if oldSHA256 != oldSHA || newSHA256 != wantNewSHA {
		t.Errorf("audit digests = (%s, %s), want (%s, %s)", oldSHA256, newSHA256, oldSHA, wantNewSHA)
	}
	// actor/reason stay NULL: the queue row is the record of who approved.
	if actor != "" || reason != "" {
		t.Errorf("audit actor/reason = (%q, %q), want NULL", actor, reason)
	}
	oldBytes, err := os.ReadFile(filepath.Join(vaultDir, filepath.FromSlash(trashPath)))
	if err != nil {
		t.Fatalf("read the trashed bytes: %v", err)
	}
	if string(oldBytes) != oldContent {
		t.Errorf("trash holds %q, want the previous bytes", oldBytes)
	}
}

// TestVaultHookPersistsTheDonorFrameRate is #509's persistence half: extraction
// carries the donor's video rate on every staged track, and the composition
// root must hand it to the writer so ADR-0032's container cross-check is not
// skipped on every real row. This fails while the hook drops the value and the
// row keeps 0.
func TestVaultHookPersistsTheDonorFrameRate(t *testing.T) {
	r := newVaultHookRig(t, "Shrek (2001) PL.mkv")
	want := 24000.0 / 1001.0
	tracks := []extract.StagedTrack{{
		StreamIndex: 0, Language: "pol", Variant: "standard",
		Path:  r.stage(t, "new.pl.mka", "polish dub"),
		Codec: "ac3", Channels: "2.0", ChannelCount: 2,
		SourceFPS: want, Duration: time.Second,
	}}
	job := r.job(store.ImportTrackSelection{StreamIndex: 0, LangISO2: "pl"})
	if err := r.hook(r.ctx, job, tracks); err != nil {
		t.Fatalf("vault hook: %v", err)
	}
	var got float64
	if err := r.st.DB.QueryRowContext(r.ctx,
		`SELECT source_fps FROM audio_tracks ORDER BY id DESC LIMIT 1`).Scan(&got); err != nil {
		t.Fatalf("read source_fps: %v", err)
	}
	if math.Abs(got-want) > 1e-12 {
		t.Errorf("source_fps = %.16f, want %.16f", got, want)
	}
}

// TestVaultHookPersistsAnUnknownFrameRateAsZero pins the no-guess rule: a donor
// with no usable rate stores 0, never NULL, so reads and the cross-check see
// the documented unknown value.
func TestVaultHookPersistsAnUnknownFrameRateAsZero(t *testing.T) {
	r := newVaultHookRig(t, "Shrek (2001) PL.mkv")
	tracks := []extract.StagedTrack{{
		StreamIndex: 0, Language: "pol", Variant: "standard",
		Path:  r.stage(t, "new.pl.mka", "polish dub"),
		Codec: "ac3", Channels: "2.0", ChannelCount: 2,
		Duration: time.Second,
	}}
	job := r.job(store.ImportTrackSelection{StreamIndex: 0, LangISO2: "pl"})
	if err := r.hook(r.ctx, job, tracks); err != nil {
		t.Fatalf("vault hook: %v", err)
	}
	var got sql.NullFloat64
	if err := r.st.DB.QueryRowContext(r.ctx,
		`SELECT source_fps FROM audio_tracks ORDER BY id DESC LIMIT 1`).Scan(&got); err != nil {
		t.Fatalf("read source_fps: %v", err)
	}
	if !got.Valid {
		t.Fatal("source_fps is NULL, want the stored 0")
	}
	if got.Float64 != 0 {
		t.Errorf("source_fps = %v, want 0", got.Float64)
	}
}

// TestVaultHookArchivesOneVaultSetPerExtraction proves P2 at the hook: one
// archive job writes exactly one active Vault Set, every extracted track joins
// it, and they all share its group UUID and media row (ADR-0028).
func TestVaultHookArchivesOneVaultSetPerExtraction(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ss := settings.New(st.DB)
	if err := ss.Seed(ctx, dir); err != nil {
		t.Fatalf("seed settings: %v", err)
	}
	mediaDir := filepath.Join(dir, "media")
	movieFolder := filepath.Join(mediaDir, "Shrek (2001)")
	vaultDir := filepath.Join(dir, "vault")
	workDir := filepath.Join(dir, "work")
	for _, p := range []string{movieFolder, vaultDir, workDir} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", p, err)
		}
	}
	storageRaw, err := json.Marshal(settings.StoragePaths{VaultDir: vaultDir, WorkDir: workDir})
	if err != nil {
		t.Fatalf("marshal storage.paths: %v", err)
	}
	if err := ss.Set(ctx, settings.KeyStoragePaths, storageRaw); err != nil {
		t.Fatalf("set storage.paths: %v", err)
	}
	seedLibraryRoot(t, st, "movie", mediaDir)
	target := filepath.Join(movieFolder, "Shrek.mkv")
	if err := os.WriteFile(target, []byte("target"), 0o644); err != nil {
		t.Fatalf("write target: %v", err)
	}

	res, err := st.DB.ExecContext(ctx,
		`INSERT INTO import_queue (source_file_path, filename, file_size, status)
		 VALUES ('/w/donor.mkv', 'Shrek (2001) PL+EN.mkv', 2048, 'extracting')`)
	if err != nil {
		t.Fatalf("insert the approving queue row: %v", err)
	}
	queueID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("queue id: %v", err)
	}

	job := store.ImportExtractionJob{
		ID: queueID, Filename: "Shrek (2001) PL+EN.mkv", MediaType: "movie",
		Title: "Shrek", Year: 2001,
		TargetVideoPath: target,
		MediaFolderPath: movieFolder,
		// No Mux selection: an archive-only approval, so no sync job is born.
		SelectedTracks: []store.ImportTrackSelection{
			{StreamIndex: 0, LangISO2: "pl"},
			{StreamIndex: 1, LangISO2: "en"},
		},
	}
	writer, err := vault.New(vault.Dependencies{Store: st, Settings: ss, DataDir: dir})
	if err != nil {
		t.Fatalf("vault.New: %v", err)
	}
	hook := newVaultHook(writer, st, ss)
	stagedDir := filepath.Join(workDir, "extract", "1")
	if err := os.MkdirAll(stagedDir, 0o700); err != nil {
		t.Fatalf("mkdir staging: %v", err)
	}
	writeStaged := func(name, content string) string {
		t.Helper()
		path := filepath.Join(stagedDir, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatalf("write staged %s: %v", name, err)
		}
		return path
	}
	tracks := []extract.StagedTrack{
		{
			StreamIndex: 0, Language: "pol", Variant: "dubbing",
			Path: writeStaged("donor.pl.mka", "polish dub"), Codec: "ac3",
			Channels: "2.0", ChannelCount: 2, Duration: time.Second,
		},
		{
			StreamIndex: 1, Language: "eng", Variant: "original",
			Path: writeStaged("donor.en.mka", "english reference"), Codec: "ac3",
			Channels: "2.0", ChannelCount: 2, Duration: time.Second,
		},
	}
	if err := hook(ctx, job, tracks); err != nil {
		t.Fatalf("vault hook: %v", err)
	}

	var setCount int
	if err := st.DB.QueryRowContext(ctx, `SELECT count(*) FROM vault_sets`).Scan(&setCount); err != nil {
		t.Fatalf("count vault_sets: %v", err)
	}
	if setCount != 1 {
		t.Fatalf("vault_sets rows = %d, want exactly one set per extraction", setCount)
	}
	var (
		setID, setMediaID      int64
		setState, setGroupUUID string
		setDonorLabel          string
	)
	if err := st.DB.QueryRowContext(ctx,
		`SELECT id, vault_media_id, state, group_uuid, COALESCE(donor_label, '')
		   FROM vault_sets`).Scan(&setID, &setMediaID, &setState, &setGroupUUID, &setDonorLabel); err != nil {
		t.Fatalf("read the vault set: %v", err)
	}
	if setState != string(store.VaultSetActive) {
		t.Errorf("set state = %q, want active", setState)
	}
	if setDonorLabel != job.Filename {
		t.Errorf("set donor label = %q, want the donor filename %q", setDonorLabel, job.Filename)
	}
	if setGroupUUID == "" {
		t.Error("set group uuid is empty")
	}

	rows, err := st.DB.QueryContext(ctx,
		`SELECT COALESCE(set_id, 0), group_uuid, vault_media_id
		   FROM audio_tracks ORDER BY id`)
	if err != nil {
		t.Fatalf("read archived tracks: %v", err)
	}
	defer rows.Close()
	members := 0
	for rows.Next() {
		var (
			trackSetID, trackMediaID int64
			trackGroupUUID           string
		)
		if err := rows.Scan(&trackSetID, &trackGroupUUID, &trackMediaID); err != nil {
			t.Fatalf("scan archived track: %v", err)
		}
		members++
		if trackSetID != setID {
			t.Errorf("track set_id = %d, want %d", trackSetID, setID)
		}
		if trackGroupUUID != setGroupUUID {
			t.Errorf("track group_uuid = %q, want the set's %q", trackGroupUUID, setGroupUUID)
		}
		if trackMediaID != setMediaID {
			t.Errorf("track vault_media_id = %d, want the set's %d", trackMediaID, setMediaID)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate archived tracks: %v", err)
	}
	if members != len(tracks) {
		t.Errorf("archived members = %d, want %d", members, len(tracks))
	}
}

// TestHookArchivesReferenceRowWithRole is P2d at the composition root: the hook
// forwards the staged role and lossless source provenance, so the archived row
// names the reference-only track and what it was encoded from. An archive-only
// approval (Mux=false) births no sync job.
func TestHookArchivesReferenceRowWithRole(t *testing.T) {
	r := newVaultHookRig(t, "Shrek (2001) PL+EN.mkv")
	job := r.job(store.ImportTrackSelection{
		StreamIndex: 0, LangISO2: "eng", TrackRole: store.TrackRoleReference,
	})
	tracks := []extract.StagedTrack{{
		StreamIndex: 0, Language: "eng", Variant: "standard",
		Path:               r.stage(t, "donor.en.mka", "english reference"),
		Role:               store.TrackRoleReference,
		SourceCodec:        "flac",
		SourceChannelCount: 8,
		Codec:              "opus", Channels: "2.0", ChannelCount: 2,
		SampleRate: 48000, Duration: time.Second,
	}}
	if err := r.hook(r.ctx, job, tracks); err != nil {
		t.Fatalf("vault hook: %v", err)
	}

	var (
		role, sourceCodec string
		sourceChannels    int
	)
	if err := r.st.DB.QueryRowContext(r.ctx,
		`SELECT track_role, source_codec, source_channel_count FROM audio_tracks`).
		Scan(&role, &sourceCodec, &sourceChannels); err != nil {
		t.Fatalf("read the archived reference row: %v", err)
	}
	if role != string(store.TrackRoleReference) {
		t.Errorf("track_role = %q, want %q", role, store.TrackRoleReference)
	}
	if sourceCodec != "flac" || sourceChannels != 8 {
		t.Errorf("source provenance = (%q, %d), want (flac, 8)", sourceCodec, sourceChannels)
	}
	var jobs int
	if err := r.st.DB.QueryRowContext(r.ctx, `SELECT count(*) FROM sync_mux_jobs`).Scan(&jobs); err != nil {
		t.Fatalf("count sync jobs: %v", err)
	}
	if jobs != 0 {
		t.Errorf("sync_mux_jobs rows = %d, want none for an archive-only approval", jobs)
	}
}

// TestVaultHookRefusesReferenceMuxTarget is P4 at the composition root: the
// archived row the hook resolved as the mux target is reference-only, so the
// birth fails the queue row loudly and no sync job exists.
func TestVaultHookRefusesReferenceMuxTarget(t *testing.T) {
	r := newVaultHookRig(t, "Shrek (2001) PL+EN.mkv")
	job := r.job(store.ImportTrackSelection{
		StreamIndex: 0, LangISO2: "eng", TrackRole: store.TrackRoleReference, Mux: true,
	})
	tracks := []extract.StagedTrack{{
		StreamIndex: 0, Language: "eng", Variant: "standard",
		Path:               r.stage(t, "donor.en.mka", "english reference"),
		Role:               store.TrackRoleReference,
		SourceCodec:        "flac",
		SourceChannelCount: 8,
		Codec:              "opus", Channels: "2.0", ChannelCount: 2,
		SampleRate: 48000, Duration: time.Second,
	}}
	err := r.hook(r.ctx, job, tracks)
	if err == nil {
		t.Fatal("vault hook returned nil, want the reference-only mux refusal")
	}
	for _, want := range []string{
		fmt.Sprintf("birth sync job for queue row %d", job.ID),
		"is reference-only and cannot be a mux source",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
	var jobs int
	if err := r.st.DB.QueryRowContext(r.ctx, `SELECT count(*) FROM sync_mux_jobs`).Scan(&jobs); err != nil {
		t.Fatalf("count sync jobs: %v", err)
	}
	if jobs != 0 {
		t.Errorf("sync_mux_jobs rows = %d, want none for a refused mux target", jobs)
	}
}

// TestVaultHookArchivesReferenceWithoutMux pins the archive-only path: a
// reference-only approval (Mux=false) archives the row and returns nil.
func TestVaultHookArchivesReferenceWithoutMux(t *testing.T) {
	r := newVaultHookRig(t, "Shrek (2001) PL+EN.mkv")
	job := r.job(store.ImportTrackSelection{
		StreamIndex: 0, LangISO2: "eng", TrackRole: store.TrackRoleReference, Mux: false,
	})
	tracks := []extract.StagedTrack{{
		StreamIndex: 0, Language: "eng", Variant: "standard",
		Path:               r.stage(t, "donor.en.mka", "english reference"),
		Role:               store.TrackRoleReference,
		SourceCodec:        "flac",
		SourceChannelCount: 8,
		Codec:              "opus", Channels: "2.0", ChannelCount: 2,
		SampleRate: 48000, Duration: time.Second,
	}}
	if err := r.hook(r.ctx, job, tracks); err != nil {
		t.Fatalf("vault hook: %v", err)
	}
	var role string
	if err := r.st.DB.QueryRowContext(r.ctx, `SELECT track_role FROM audio_tracks`).Scan(&role); err != nil {
		t.Fatalf("read the archived reference row: %v", err)
	}
	if role != string(store.TrackRoleReference) {
		t.Errorf("track_role = %q, want %q", role, store.TrackRoleReference)
	}
	var jobs int
	if err := r.st.DB.QueryRowContext(r.ctx, `SELECT count(*) FROM sync_mux_jobs`).Scan(&jobs); err != nil {
		t.Fatalf("count sync jobs: %v", err)
	}
	if jobs != 0 {
		t.Errorf("sync_mux_jobs rows = %d, want none for an archive-only approval", jobs)
	}
}

// TestVaultHookSupersedesTheSetWhenTheFirstWriteFails pins the cleanup path:
// a set created for an extraction whose first archive write fails is
// superseded instead of being left empty and active.
func TestVaultHookSupersedesTheSetWhenTheFirstWriteFails(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ss := settings.New(st.DB)
	if err := ss.Seed(ctx, dir); err != nil {
		t.Fatalf("seed settings: %v", err)
	}
	vaultDir := filepath.Join(dir, "vault")
	workDir := filepath.Join(dir, "work")
	for _, p := range []string{vaultDir, workDir} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", p, err)
		}
	}
	storageRaw, err := json.Marshal(settings.StoragePaths{VaultDir: vaultDir, WorkDir: workDir})
	if err != nil {
		t.Fatalf("marshal storage.paths: %v", err)
	}
	if err := ss.Set(ctx, settings.KeyStoragePaths, storageRaw); err != nil {
		t.Fatalf("set storage.paths: %v", err)
	}

	writer, err := vault.New(vault.Dependencies{Store: st, Settings: ss, DataDir: dir})
	if err != nil {
		t.Fatalf("vault.New: %v", err)
	}
	hook := newVaultHook(writer, st, ss)
	job := store.ImportExtractionJob{
		Filename: "Shrek (2001) PL.mkv", MediaType: "movie", Title: "Shrek",
		Year: 2001, TMDBID: 809,
		SelectedTracks: []store.ImportTrackSelection{{StreamIndex: 0, LangISO2: "pl"}},
	}
	tracks := []extract.StagedTrack{{
		StreamIndex: 0, Language: "pol", Variant: "dubbing",
		// The missing staged file makes the first Write fail before a member
		// lands.
		Path:  filepath.Join(workDir, "extract", "1", "missing.mka"),
		Codec: "ac3", Channels: "2.0", ChannelCount: 2, Duration: time.Second,
	}}
	if err := hook(ctx, job, tracks); err == nil {
		t.Fatal("the hook succeeded with a missing staged file")
	}

	var (
		setID    int64
		setState string
	)
	if err := st.DB.QueryRowContext(ctx,
		`SELECT id, state FROM vault_sets`).Scan(&setID, &setState); err != nil {
		t.Fatalf("read the vault set: %v", err)
	}
	if setState != string(store.VaultSetSuperseded) {
		t.Errorf("set %d state = %q, want superseded after a failed first write", setID, setState)
	}
	var members int
	if err := st.DB.QueryRowContext(ctx,
		`SELECT count(*) FROM audio_tracks WHERE set_id = ?`, setID).Scan(&members); err != nil {
		t.Fatalf("count members: %v", err)
	}
	if members != 0 {
		t.Errorf("set %d members = %d, want 0", setID, members)
	}
}

// TestCleanupSupersedesAnEmptySetFromACancelledRequest pins the
// context.WithoutCancel seam in vaultSetCleanupContext: the request that
// created the set may fail because its own ctx was cancelled, and the cleanup
// must still read and supersede the empty set instead of returning the
// cancellation.
func TestCleanupSupersedesAnEmptySetFromACancelledRequest(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	mediaID, err := st.EnsureVaultMedia(ctx, store.VaultMediaRecord{
		MediaType: "movie", Title: "Shrek", Year: 2001, TMDBID: 809,
	})
	if err != nil {
		t.Fatalf("EnsureVaultMedia: %v", err)
	}
	set, err := st.CreateVaultSet(ctx, store.VaultSetCreate{
		GroupUUID:    "cancelled-request-group",
		VaultMediaID: mediaID,
		State:        store.VaultSetActive,
	})
	if err != nil {
		t.Fatalf("CreateVaultSet: %v", err)
	}

	requestCtx, cancelRequest := context.WithCancel(ctx)
	cancelRequest()
	cleanupCtx, cancelCleanup := vaultSetCleanupContext(requestCtx)
	defer cancelCleanup()
	err = discardEmptyArchiveSet(cleanupCtx, st, set.ID)
	if errors.Is(err, context.Canceled) {
		t.Errorf("cleanup from a cancelled request returned the cancellation: %v", err)
	}
	if err != nil {
		t.Fatalf("supersede empty set %d from a cancelled request: %v", set.ID, err)
	}

	got, found, err := st.VaultSetByID(ctx, set.ID)
	if err != nil {
		t.Fatalf("VaultSetByID(%d): %v", set.ID, err)
	}
	if !found {
		t.Fatalf("set %d disappeared instead of being superseded", set.ID)
	}
	if got.State != store.VaultSetSuperseded {
		t.Errorf("set %d state = %q, want superseded", set.ID, got.State)
	}
}

// TestVaultHookNamesTheArchiveFromTheQueueRowsOwnEpisodeTitle is #192.2 at the
// consumer: two Sonarr instances disagree about S01E02's title, the queue row
// is matched to the second instance's cache row, and the archived stem carries
// that row's title rather than the other instance's.
func TestVaultHookNamesTheArchiveFromTheQueueRowsOwnEpisodeTitle(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ss := settings.New(st.DB)
	if err := ss.Seed(ctx, dir); err != nil {
		t.Fatalf("seed settings: %v", err)
	}
	mediaDir := filepath.Join(dir, "media")
	vaultDir := filepath.Join(dir, "vault")
	workDir := filepath.Join(dir, "work")
	for _, p := range []string{
		filepath.Join(mediaDir, "tvseries", "Show", "Season 01"), vaultDir, workDir,
	} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", p, err)
		}
	}
	storageRaw, err := json.Marshal(settings.StoragePaths{
		VaultDir: vaultDir,
		WorkDir:  workDir,
	})
	if err != nil {
		t.Fatalf("marshal storage.paths: %v", err)
	}
	if err := ss.Set(ctx, settings.KeyStoragePaths, storageRaw); err != nil {
		t.Fatalf("set storage.paths: %v", err)
	}
	seedLibraryRoot(t, st, "episode", mediaDir)
	target := filepath.Join(mediaDir, "tvseries", "Show", "Season 01", "e.mkv")
	if err := os.WriteFile(target, []byte("target"), 0o644); err != nil {
		t.Fatalf("write target: %v", err)
	}

	// Two instances, two titles for one episode; the approval named the second.
	const tvdbID = 555
	insertRow := func(instanceName, title, episodeTitle string) int64 {
		t.Helper()
		res, err := st.DB.ExecContext(ctx,
			`INSERT INTO arr_instances (name, type, base_url, api_key_enc, api_key_last4, enabled)
			 VALUES (?, 'sonarr', 'http://sonarr:8989', 'enc', '0000', 1)`, instanceName)
		if err != nil {
			t.Fatalf("insert arr instance %s: %v", instanceName, err)
		}
		instanceID, err := res.LastInsertId()
		if err != nil {
			t.Fatalf("instance id: %v", err)
		}
		res, err = st.DB.ExecContext(ctx,
			`INSERT INTO arr_library_cache
			 (arr_instance_id, media_type, external_item_id, series_id, tvdb_id, title,
			  year, season_number, episode_number, episode_title, media_folder_path,
			  target_file_path, eligibility_status)
			 VALUES (?, 'episode', 1, 1, ?, 'Show', 2005, 1, 2, ?,
			         ?, ?, 'eligible')`,
			instanceID, tvdbID, episodeTitle,
			filepath.Join(mediaDir, "tvseries", "Show"), target)
		if err != nil {
			t.Fatalf("insert cache row %q: %v", episodeTitle, err)
		}
		id, err := res.LastInsertId()
		if err != nil {
			t.Fatalf("cache id: %v", err)
		}
		return id
	}
	// The other instance's row is the survivor the projection would prefer; the
	// matched row is the one the archive must name.
	survivorID := insertRow("sonarr-1", "Show", "Epilogue")
	matchedID := insertRow("sonarr-2", "Show", "Nights Out")
	if _, err := st.DB.ExecContext(ctx,
		`UPDATE arr_library_cache SET last_seen_at = '2030-01-01 00:00:00' WHERE id = ?`,
		survivorID); err != nil {
		t.Fatalf("stamp the survivor row: %v", err)
	}

	// An archive-only approval still has its queue row; the hook records it on
	// the track, which is the link the readers resolve without a sync job.
	res, err := st.DB.ExecContext(ctx,
		`INSERT INTO import_queue
		 (source_file_path, filename, file_size, status, matched_library_cache_id)
		 VALUES ('/w/donor.mkv', 'donor.mkv', 1024, 'extracting', ?)`, matchedID)
	if err != nil {
		t.Fatalf("insert the approving queue row: %v", err)
	}
	queueID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("queue id: %v", err)
	}

	stagedDir := filepath.Join(workDir, "extract", "1")
	if err := os.MkdirAll(stagedDir, 0o700); err != nil {
		t.Fatalf("mkdir staging: %v", err)
	}
	stagedPath := filepath.Join(stagedDir, "donor.pl.mka")
	if err := os.WriteFile(stagedPath, []byte("dub payload"), 0o600); err != nil {
		t.Fatalf("write staged: %v", err)
	}

	season, episode := 1, 2
	job := store.ImportExtractionJob{
		ID: queueID, Filename: "donor.mkv", MediaType: "episode", Title: "Show", Year: 2005,
		TVDBID: tvdbID, MatchedLibraryCacheID: matchedID,
		TargetVideoPath: target,
		MediaFolderPath: filepath.Join(mediaDir, "tvseries", "Show"),
		SeasonNumber:    &season, EpisodeNumber: &episode,
	}

	writer, err := vault.New(vault.Dependencies{Store: st, Settings: ss, DataDir: dir})
	if err != nil {
		t.Fatalf("vault.New: %v", err)
	}
	hook := newVaultHook(writer, st, ss)
	// No mux selection: an archive-only approval, so no sync job is born and
	// this test exercises naming alone.
	if err := hook(ctx, job, []extract.StagedTrack{{
		Path: stagedPath, Language: "pol", Variant: "lektor", Codec: "ac3",
		Channels: "2.0", ChannelCount: 2, Duration: time.Second,
	}}); err != nil {
		t.Fatalf("vault hook: %v", err)
	}

	want := "Show - S01E02 - Nights Out [Lektor AC3 2.0].pl.mka"
	var found []string
	err = filepath.WalkDir(vaultDir, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !d.IsDir() {
			found = append(found, d.Name())
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk vault: %v", err)
	}
	if len(found) != 1 || found[0] != want {
		t.Fatalf("archived files = %v, want [%s]", found, want)
	}

	// The hook recorded the queue row it wrote for, so both readers name the
	// same title the archive did — not the other instance's survivor row.
	var trackID, linkedQueue int64
	if err := st.DB.QueryRowContext(ctx,
		`SELECT id, COALESCE(import_queue_id, 0) FROM audio_tracks`).Scan(&trackID, &linkedQueue); err != nil {
		t.Fatalf("read the archived track: %v", err)
	}
	if linkedQueue != queueID {
		t.Fatalf("track import_queue_id = %d, want %d", linkedQueue, queueID)
	}
	listing, err := st.ListVaultTracks(ctx)
	if err != nil {
		t.Fatalf("ListVaultTracks: %v", err)
	}
	if len(listing) != 1 || listing[0].EpisodeTitle != "Nights Out" {
		t.Fatalf("listing = %+v, want the queue row's Nights Out", listing)
	}
	planRows, err := st.VaultTrackPlanRows(ctx, "series", []int64{trackID})
	if err != nil {
		t.Fatalf("VaultTrackPlanRows: %v", err)
	}
	if len(planRows) != 1 || planRows[0].EpisodeTitle != "Nights Out" {
		t.Fatalf("plan rows = %+v, want the queue row's Nights Out", planRows)
	}
	if planRows[0].EpisodeTitle != listing[0].EpisodeTitle {
		t.Fatalf("the two readers disagree: plan %q, listing %q",
			planRows[0].EpisodeTitle, listing[0].EpisodeTitle)
	}
}

// TestVaultHookFailsTheRowWhenTheTitleReadFails pins the failure contract: the
// archive never proceeds with a guessed title when the cache row cannot be
// read.
func TestVaultHookFailsTheRowWhenTheTitleReadFails(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	// The title read happens before anything is written, so neither the writer
	// nor the settings store is reached on this path.
	hook := newVaultHook(nil, st, nil)
	err = hook(context.Background(), store.ImportExtractionJob{
		ID: 7, MatchedLibraryCacheID: 42,
	}, nil)
	if err == nil {
		t.Fatal("the hook archived without an episode title")
	}
	for _, want := range []string{"queue row 7", "episode title"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want it to name %q", err, want)
		}
	}
}

// TestWireSyncQueueRoutes checks the composition-root registration of the Mux
// Queue slice: the three routes are mounted on the root mux. An unauthenticated
// service (RequireAdmin nil) answers 503 on a registered path, so a 503 here
// proves the route exists and a 404 would prove it does not.
func TestWireSyncQueueRoutes(t *testing.T) {
	mux := http.NewServeMux()
	syncjob.RegisterRoutes(mux, syncjob.Dependencies{})

	routes := []struct {
		method, path string
	}{
		{http.MethodGet, "/api/sync/queue"},
		{http.MethodPost, "/api/sync/jobs/1/mux"},
		{http.MethodPost, "/api/sync/jobs/1/dismiss"},
	}
	for _, route := range routes {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(route.method, route.path, nil))
		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("%s %s = %d, want 503: the route is not registered",
				route.method, route.path, rec.Code)
		}
	}
}

// vaultHookRig is the minimum wiring around newVaultHook these tests need: a
// seeded store and settings, a movie library root, an extracting queue row and
// a staging directory the hook may empty.
type vaultHookRig struct {
	ctx         context.Context
	dir         string
	movieFolder string
	vaultDir    string
	workDir     string
	st          *store.Store
	ss          *settings.Store
	writer      *vault.Writer
	hook        extract.VaultHook
	target      string
	queueID     int64
	filename    string
}

func newVaultHookRig(t *testing.T, filename string) *vaultHookRig {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ss := settings.New(st.DB)
	if err := ss.Seed(ctx, dir); err != nil {
		t.Fatalf("seed settings: %v", err)
	}
	mediaDir := filepath.Join(dir, "media")
	movieFolder := filepath.Join(mediaDir, "Shrek (2001)")
	vaultDir := filepath.Join(dir, "vault")
	workDir := filepath.Join(dir, "work")
	for _, p := range []string{movieFolder, vaultDir, workDir} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", p, err)
		}
	}
	storageRaw, err := json.Marshal(settings.StoragePaths{VaultDir: vaultDir, WorkDir: workDir})
	if err != nil {
		t.Fatalf("marshal storage.paths: %v", err)
	}
	if err := ss.Set(ctx, settings.KeyStoragePaths, storageRaw); err != nil {
		t.Fatalf("set storage.paths: %v", err)
	}
	seedLibraryRoot(t, st, "movie", mediaDir)
	target := filepath.Join(movieFolder, "Shrek.mkv")
	if err := os.WriteFile(target, []byte("target"), 0o644); err != nil {
		t.Fatalf("write target: %v", err)
	}
	res, err := st.DB.ExecContext(ctx,
		`INSERT INTO import_queue (source_file_path, filename, file_size, status)
		 VALUES ('/w/donor.mkv', ?, 2048, 'extracting')`, filename)
	if err != nil {
		t.Fatalf("insert the approving queue row: %v", err)
	}
	queueID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("queue id: %v", err)
	}
	writer, err := vault.New(vault.Dependencies{Store: st, Settings: ss, DataDir: dir})
	if err != nil {
		t.Fatalf("vault.New: %v", err)
	}
	return &vaultHookRig{
		ctx: ctx, dir: dir, movieFolder: movieFolder, vaultDir: vaultDir,
		workDir: workDir, st: st, ss: ss, writer: writer,
		hook: newVaultHook(writer, st, ss), target: target, queueID: queueID,
		filename: filename,
	}
}

// stage writes one staged extraction output under the job's staging directory.
func (r *vaultHookRig) stage(t *testing.T, name, content string) string {
	t.Helper()
	stagedDir := filepath.Join(r.workDir, "extract", "1")
	if err := os.MkdirAll(stagedDir, 0o700); err != nil {
		t.Fatalf("mkdir staging: %v", err)
	}
	path := filepath.Join(stagedDir, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write staged %s: %v", name, err)
	}
	return path
}

// job builds an extraction job for the rig's movie and queue row.
func (r *vaultHookRig) job(tracks ...store.ImportTrackSelection) store.ImportExtractionJob {
	return store.ImportExtractionJob{
		ID: r.queueID, Filename: r.filename, MediaType: "movie",
		Title: "Shrek", Year: 2001,
		TargetVideoPath: r.target,
		MediaFolderPath: r.movieFolder,
		SelectedTracks:  tracks,
	}
}

// seededSet archives a standard-variant pl+en set through the hook and returns
// its id, group and member ids by language.
func (r *vaultHookRig) seededSet(t *testing.T) (int64, string, map[string]int64) {
	t.Helper()
	job := r.job(
		store.ImportTrackSelection{StreamIndex: 0, LangISO2: "pl"},
		store.ImportTrackSelection{StreamIndex: 1, LangISO2: "en"},
	)
	tracks := []extract.StagedTrack{
		{StreamIndex: 0, Language: "pol", Variant: "standard", Path: r.stage(t, "old.pl.mka", "old polish"), Codec: "ac3", Channels: "2.0", ChannelCount: 2, Duration: time.Second},
		{StreamIndex: 1, Language: "eng", Variant: "standard", Path: r.stage(t, "old.en.mka", "old english"), Codec: "ac3", Channels: "2.0", ChannelCount: 2, Duration: time.Second},
	}
	if err := r.hook(r.ctx, job, tracks); err != nil {
		t.Fatalf("seed the old vault set: %v", err)
	}
	var (
		setID int64
		group string
	)
	if err := r.st.DB.QueryRowContext(r.ctx,
		`SELECT id, group_uuid FROM vault_sets WHERE state = 'active'`).Scan(&setID, &group); err != nil {
		t.Fatalf("read the seeded set: %v", err)
	}
	ids := map[string]int64{}
	rows, err := r.st.DB.QueryContext(r.ctx,
		`SELECT id, lang_iso2 FROM audio_tracks WHERE set_id = ?`, setID)
	if err != nil {
		t.Fatalf("read seeded members: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var lang string
		if err := rows.Scan(&id, &lang); err != nil {
			t.Fatalf("scan seeded member: %v", err)
		}
		ids[lang] = id
	}
	return setID, group, ids
}

func setState(t *testing.T, st *store.Store, ctx context.Context, id int64) string {
	t.Helper()
	var state string
	if err := st.DB.QueryRowContext(ctx, `SELECT state FROM vault_sets WHERE id = ?`, id).Scan(&state); err != nil {
		t.Fatalf("read state of vault set %d: %v", id, err)
	}
	return state
}

func setMemberCount(t *testing.T, st *store.Store, ctx context.Context, id int64) int {
	t.Helper()
	var n int
	if err := st.DB.QueryRowContext(ctx,
		`SELECT count(*) FROM audio_tracks WHERE set_id = ?`, id).Scan(&n); err != nil {
		t.Fatalf("count members of vault set %d: %v", id, err)
	}
	return n
}

// TestVaultHookUpgradesTheWholeSet proves P4b's apply at the hook: a complete
// donor writes a new installing set, moves every replacement row into it with
// the new group UUID, and supersedes the old set only after the members moved.
// The approval is archive-only, so the transitions still complete before the
// hook returns.
func TestVaultHookUpgradesTheWholeSet(t *testing.T) {
	r := newVaultHookRig(t, "Shrek (2001) PL+EN.mkv")
	oldSet, oldGroup, ids := r.seededSet(t)

	upgrade := r.job(
		store.ImportTrackSelection{StreamIndex: 3, LangISO2: "pl", ReplaceVaultTrackID: ids["pl"]},
		store.ImportTrackSelection{StreamIndex: 4, LangISO2: "en", ReplaceVaultTrackID: ids["en"]},
	)
	upgrade.ReplaceSetID = oldSet
	upgrade.Filename = "Shrek (2001) PL+EN BETTER.mkv"
	tracks := []extract.StagedTrack{
		{StreamIndex: 3, Language: "pol", Variant: "standard", Path: r.stage(t, "new.pl.mka", "new polish"), Codec: "eac3", Channels: "5.1", ChannelCount: 6, Duration: time.Second},
		{StreamIndex: 4, Language: "eng", Variant: "standard", Path: r.stage(t, "new.en.mka", "new english"), Codec: "eac3", Channels: "5.1", ChannelCount: 6, Duration: time.Second},
	}
	if err := r.hook(r.ctx, upgrade, tracks); err != nil {
		t.Fatalf("whole-set upgrade hook: %v", err)
	}

	var (
		setCount           int
		newSetID           int64
		newGroup, newState string
	)
	if err := r.st.DB.QueryRowContext(r.ctx, `SELECT count(*) FROM vault_sets`).Scan(&setCount); err != nil {
		t.Fatalf("count sets: %v", err)
	}
	if setCount != 2 {
		t.Fatalf("vault_sets = %d, want the old and the new set", setCount)
	}
	if err := r.st.DB.QueryRowContext(r.ctx,
		`SELECT id, group_uuid, state FROM vault_sets WHERE id <> ?`, oldSet).
		Scan(&newSetID, &newGroup, &newState); err != nil {
		t.Fatalf("read the new set: %v", err)
	}
	if newState != string(store.VaultSetActive) {
		t.Errorf("new set state = %q, want active", newState)
	}
	if newGroup == oldGroup || newGroup == "" {
		t.Errorf("new group uuid = %q, want a fresh uuid, not the old %q", newGroup, oldGroup)
	}
	if got := setState(t, r.st, r.ctx, oldSet); got != string(store.VaultSetSuperseded) {
		t.Errorf("old set state = %q, want superseded", got)
	}
	if got := setMemberCount(t, r.st, r.ctx, oldSet); got != 0 {
		t.Errorf("old set members = %d, want 0", got)
	}
	if got := setMemberCount(t, r.st, r.ctx, newSetID); got != 2 {
		t.Errorf("new set members = %d, want 2", got)
	}
	rows, err := r.st.DB.QueryContext(r.ctx,
		`SELECT id, COALESCE(set_id, 0), group_uuid, sha256, lang_iso2, file_path
		   FROM audio_tracks ORDER BY id`)
	if err != nil {
		t.Fatalf("read upgraded members: %v", err)
	}
	defer rows.Close()
	moved := 0
	for rows.Next() {
		var (
			id, setID  int64
			group, sha string
			lang, path string
		)
		if err := rows.Scan(&id, &setID, &group, &sha, &lang, &path); err != nil {
			t.Fatalf("scan upgraded member: %v", err)
		}
		moved++
		if setID != newSetID || group != newGroup {
			t.Errorf("track %d = set %d/group %q, want %d/%q", id, setID, group, newSetID, newGroup)
		}
		if id != ids["pl"] && id != ids["en"] {
			t.Errorf("track id %d is not one of the replaced rows", id)
		}
		got, err := os.ReadFile(filepath.Join(r.vaultDir, filepath.FromSlash(path)))
		want := "new " + map[string]string{"pl": "polish", "en": "english"}[lang]
		if err != nil || string(got) != want {
			t.Errorf("vault file for %s = %q (err %v), want %q", lang, got, err, want)
		}
	}
	if moved != 2 {
		t.Errorf("audio_tracks = %d, want the two replaced rows", moved)
	}
	var replacements int
	if err := r.st.DB.QueryRowContext(r.ctx,
		`SELECT count(*) FROM vault_replacements WHERE status = 'completed'`).Scan(&replacements); err != nil {
		t.Fatalf("count replacements: %v", err)
	}
	if replacements != 2 {
		t.Errorf("completed replacements = %d, want one per member", replacements)
	}
}

// TestVaultHookRetiresUnsuppliedMembersOnlyOnApproval proves the partial donor
// path: with retire_missing recorded, the unsupplied member moves to the Vault
// Trash with an audit row while the supplied member moves into the new set.
func TestVaultHookRetiresUnsuppliedMembers(t *testing.T) {
	r := newVaultHookRig(t, "Shrek (2001) PL.mkv")
	oldSet, _, ids := r.seededSet(t)

	upgrade := r.job(
		store.ImportTrackSelection{StreamIndex: 3, LangISO2: "pl", ReplaceVaultTrackID: ids["pl"]},
	)
	upgrade.ReplaceSetID = oldSet
	upgrade.RetireUnsupplied = true
	tracks := []extract.StagedTrack{
		{StreamIndex: 3, Language: "pol", Variant: "standard", Path: r.stage(t, "new.pl.mka", "new polish"), Codec: "eac3", Channels: "5.1", ChannelCount: 6, Duration: time.Second},
	}
	if err := r.hook(r.ctx, upgrade, tracks); err != nil {
		t.Fatalf("partial whole-set upgrade hook: %v", err)
	}

	var newSetID int64
	if err := r.st.DB.QueryRowContext(r.ctx,
		`SELECT id FROM vault_sets WHERE state = 'active'`).Scan(&newSetID); err != nil {
		t.Fatalf("read the new active set: %v", err)
	}
	if got := setState(t, r.st, r.ctx, oldSet); got != string(store.VaultSetSuperseded) {
		t.Errorf("old set state = %q, want superseded", got)
	}
	if got := setMemberCount(t, r.st, r.ctx, newSetID); got != 1 {
		t.Errorf("new set members = %d, want the one supplied member", got)
	}
	var (
		retiredTrack, retiredSet int64
		reason, trashPath        string
	)
	if err := r.st.DB.QueryRowContext(r.ctx,
		`SELECT COALESCE(track_id, 0), COALESCE(set_id, 0), reason, trash_path
		   FROM vault_retirements`).Scan(&retiredTrack, &retiredSet, &reason, &trashPath); err != nil {
		t.Fatalf("read the retirement audit: %v", err)
	}
	if retiredTrack != 0 || retiredSet != oldSet || reason == "" {
		// track_id is ON DELETE SET NULL, so the deleted member's id is gone;
		// the set and reason carry the audit.
		t.Errorf("retirement = track %d set %d reason %q, want set %d and a reason", retiredTrack, retiredSet, reason, oldSet)
	}
	if _, err := os.Stat(filepath.Join(r.vaultDir, filepath.FromSlash(trashPath))); err != nil {
		t.Errorf("trash file %s is missing: %v", trashPath, err)
	}
	var enRemaining int
	if err := r.st.DB.QueryRowContext(r.ctx,
		`SELECT count(*) FROM audio_tracks WHERE id = ?`, ids["en"]).Scan(&enRemaining); err != nil {
		t.Fatalf("count the en member: %v", err)
	}
	if enRemaining != 0 {
		t.Errorf("the unsupplied en member survived, want it retired")
	}
}

// TestVaultHookAppliesALektorOnlySetAsAVariantUpgrade pins the fallback the
// variant-only old set unlocks: a lektor set has no standard member to replace
// by id, so every selection is a new standard archive (ReplaceVaultTrackID 0)
// into the replacement set, and the unsupplied lektor member is retired to the
// Vault Trash. The new set ends active with only the donor's standard track.
func TestVaultHookAppliesALektorOnlySetAsAVariantUpgrade(t *testing.T) {
	r := newVaultHookRig(t, "Shrek (2001) PL lektor.mkv")
	seed := r.job(store.ImportTrackSelection{StreamIndex: 0, LangISO2: "pl"})
	seedTracks := []extract.StagedTrack{
		{StreamIndex: 0, Language: "pol", Variant: "lektor", Path: r.stage(t, "old.pl.lektor.mka", "old lektor"), Codec: "ac3", Channels: "2.0", ChannelCount: 2, Duration: time.Second},
	}
	if err := r.hook(r.ctx, seed, seedTracks); err != nil {
		t.Fatalf("seed the lektor-only vault set: %v", err)
	}
	var oldSet int64
	if err := r.st.DB.QueryRowContext(r.ctx,
		`SELECT id FROM vault_sets WHERE state = 'active'`).Scan(&oldSet); err != nil {
		t.Fatalf("read the seeded lektor set: %v", err)
	}

	upgrade := r.job(
		store.ImportTrackSelection{StreamIndex: 3, LangISO2: "pl", ReplaceVaultTrackID: 0},
	)
	upgrade.ReplaceSetID = oldSet
	upgrade.RetireUnsupplied = true
	tracks := []extract.StagedTrack{
		{StreamIndex: 3, Language: "pol", Variant: "standard", Path: r.stage(t, "new.pl.mka", "new polish"), Codec: "eac3", Channels: "5.1", ChannelCount: 6, Duration: time.Second},
	}
	if err := r.hook(r.ctx, upgrade, tracks); err != nil {
		t.Fatalf("lektor-only whole-set upgrade hook: %v", err)
	}

	var newSetID int64
	if err := r.st.DB.QueryRowContext(r.ctx,
		`SELECT id FROM vault_sets WHERE state = 'active'`).Scan(&newSetID); err != nil {
		t.Fatalf("read the new active set: %v", err)
	}
	if got := setState(t, r.st, r.ctx, oldSet); got != string(store.VaultSetSuperseded) {
		t.Errorf("old set state = %q, want superseded", got)
	}
	if got := setMemberCount(t, r.st, r.ctx, oldSet); got != 0 {
		t.Errorf("old set members = %d, want 0", got)
	}
	if got := setMemberCount(t, r.st, r.ctx, newSetID); got != 1 {
		t.Errorf("new set members = %d, want the one standard member", got)
	}
	var (
		variant string
		relPath string
	)
	if err := r.st.DB.QueryRowContext(r.ctx,
		`SELECT variant, file_path FROM audio_tracks WHERE set_id = ?`, newSetID).
		Scan(&variant, &relPath); err != nil {
		t.Fatalf("read the new standard member: %v", err)
	}
	if variant != "standard" {
		t.Errorf("new member variant = %q, want standard", variant)
	}
	if got, err := os.ReadFile(filepath.Join(r.vaultDir, filepath.FromSlash(relPath))); err != nil || string(got) != "new polish" {
		t.Errorf("new member file = %q (err %v), want the donor's new standard bytes", got, err)
	}
	var trashPath string
	if err := r.st.DB.QueryRowContext(r.ctx,
		`SELECT trash_path FROM vault_retirements WHERE set_id = ?`, oldSet).Scan(&trashPath); err != nil {
		t.Fatalf("read the retirement audit: %v", err)
	}
	if retired, err := os.ReadFile(filepath.Join(r.vaultDir, filepath.FromSlash(trashPath))); err != nil || string(retired) != "old lektor" {
		t.Errorf("trash file %s = %q (err %v), want the retired lektor bytes", trashPath, retired, err)
	}
}

// TestVaultHookCompensatesAFailedWholeSetUpgrade pins the early-failure branch:
// nothing was written, so the old set returns to active and the empty new set is
// abandoned as superseded.
func TestVaultHookCompensatesAFailedWholeSetUpgrade(t *testing.T) {
	r := newVaultHookRig(t, "Shrek (2001) PL+EN.mkv")
	oldSet, _, ids := r.seededSet(t)

	upgrade := r.job(
		store.ImportTrackSelection{StreamIndex: 3, LangISO2: "pl", ReplaceVaultTrackID: ids["pl"]},
		store.ImportTrackSelection{StreamIndex: 4, LangISO2: "en", ReplaceVaultTrackID: ids["en"]},
	)
	upgrade.ReplaceSetID = oldSet
	tracks := []extract.StagedTrack{{
		StreamIndex: 3, Language: "pol", Variant: "standard",
		// No staged file: the first write fails before any member lands.
		Path:  filepath.Join(r.workDir, "extract", "1", "missing.pl.mka"),
		Codec: "ac3", Channels: "2.0", ChannelCount: 2, Duration: time.Second,
	}}
	if err := r.hook(r.ctx, upgrade, tracks); err == nil {
		t.Fatal("the hook succeeded with a missing staged file")
	}

	if got := setState(t, r.st, r.ctx, oldSet); got != string(store.VaultSetActive) {
		t.Errorf("old set state = %q, want active after compensation", got)
	}
	if got := setMemberCount(t, r.st, r.ctx, oldSet); got != 2 {
		t.Errorf("old set members = %d, want both members still in place", got)
	}
	var (
		newSetID    int64
		newSetState string
	)
	if err := r.st.DB.QueryRowContext(r.ctx,
		`SELECT id, state FROM vault_sets WHERE id <> ?`, oldSet).
		Scan(&newSetID, &newSetState); err != nil {
		t.Fatalf("read the abandoned set: %v", err)
	}
	if newSetState != string(store.VaultSetSuperseded) {
		t.Errorf("new set state = %q, want superseded after an early failure", newSetState)
	}
	var replacements int
	if err := r.st.DB.QueryRowContext(r.ctx,
		`SELECT count(*) FROM vault_replacements`).Scan(&replacements); err != nil {
		t.Fatalf("count replacements: %v", err)
	}
	if replacements != 0 {
		t.Errorf("vault_replacements = %d, want none before the first write", replacements)
	}
}

// TestVaultHookLeavesBothSetsNeedsAttentionOnAPartialUpgrade pins the unprovable
// branch: once one member moved, the sets cannot be put back, so both are marked
// needs_attention for the operator and the report rather than left mid-swap.
func TestVaultHookLeavesBothSetsNeedsAttentionOnAPartialUpgrade(t *testing.T) {
	r := newVaultHookRig(t, "Shrek (2001) PL+EN.mkv")
	oldSet, _, ids := r.seededSet(t)

	upgrade := r.job(
		store.ImportTrackSelection{StreamIndex: 3, LangISO2: "pl", ReplaceVaultTrackID: ids["pl"]},
		store.ImportTrackSelection{StreamIndex: 4, LangISO2: "en", ReplaceVaultTrackID: ids["en"]},
	)
	upgrade.ReplaceSetID = oldSet
	// The first member lands; the second has no staged file, so the swap stops
	// after a durable write and can no longer be compensated.
	tracks := []extract.StagedTrack{
		{StreamIndex: 3, Language: "pol", Variant: "standard", Path: r.stage(t, "new.pl.mka", "new polish"), Codec: "eac3", Channels: "5.1", ChannelCount: 6, Duration: time.Second},
		{StreamIndex: 4, Language: "eng", Variant: "standard", Path: filepath.Join(r.workDir, "extract", "1", "missing.en.mka"), Codec: "eac3", Channels: "5.1", ChannelCount: 6, Duration: time.Second},
	}
	if err := r.hook(r.ctx, upgrade, tracks); err == nil {
		t.Fatal("the hook succeeded with a missing staged file after the first write")
	}

	if got := setState(t, r.st, r.ctx, oldSet); got != string(store.VaultSetNeedsAttention) {
		t.Errorf("old set state = %q, want needs_attention", got)
	}
	var newSetID int64
	if err := r.st.DB.QueryRowContext(r.ctx,
		`SELECT id FROM vault_sets WHERE id <> ?`, oldSet).Scan(&newSetID); err != nil {
		t.Fatalf("read the installing set: %v", err)
	}
	if got := setState(t, r.st, r.ctx, newSetID); got != string(store.VaultSetNeedsAttention) {
		t.Errorf("new set state = %q, want needs_attention", got)
	}
	var replacements int
	if err := r.st.DB.QueryRowContext(r.ctx,
		`SELECT count(*) FROM vault_replacements WHERE status = 'completed'`).Scan(&replacements); err != nil {
		t.Fatalf("count replacements: %v", err)
	}
	if replacements != 1 {
		t.Errorf("completed replacements = %d, want the one member that landed", replacements)
	}
}

// TestVaultHookUpgradeBirthsTheMuxJob proves a whole-set upgrade does not stop
// at the archive: when an approved stream is the mux slot, the hook completes
// the set transitions and then lets BirthSyncJob record the job against the
// moved member.
func TestVaultHookUpgradeBirthsTheMuxJob(t *testing.T) {
	r := newVaultHookRig(t, "Shrek (2001) PL+EN.mkv")
	oldSet, _, ids := r.seededSet(t)
	var cacheID int64
	if err := r.st.DB.QueryRowContext(r.ctx,
		`SELECT id FROM arr_library_cache ORDER BY id LIMIT 1`).Scan(&cacheID); err != nil {
		t.Fatalf("read library cache id: %v", err)
	}

	upgrade := r.job(
		store.ImportTrackSelection{StreamIndex: 3, LangISO2: "pl", Mux: true, ReplaceVaultTrackID: ids["pl"]},
		store.ImportTrackSelection{StreamIndex: 4, LangISO2: "en", ReplaceVaultTrackID: ids["en"]},
	)
	upgrade.ReplaceSetID = oldSet
	upgrade.MatchedLibraryCacheID = cacheID
	upgrade.ForceIgnoreTagFilter = true
	upgrade.Filename = "Shrek (2001) PL+EN BETTER.mkv"
	tracks := []extract.StagedTrack{
		{StreamIndex: 3, Language: "pol", Variant: "standard", Path: r.stage(t, "new.pl.mka", "new polish"), Codec: "eac3", Channels: "5.1", ChannelCount: 6, Duration: time.Second},
		{StreamIndex: 4, Language: "eng", Variant: "standard", Path: r.stage(t, "new.en.mka", "new english"), Codec: "eac3", Channels: "5.1", ChannelCount: 6, Duration: time.Second},
	}
	if err := r.hook(r.ctx, upgrade, tracks); err != nil {
		t.Fatalf("whole-set upgrade hook: %v", err)
	}

	var (
		jobTrackID, jobCacheID, originID int64
		status, lang                     string
	)
	if err := r.st.DB.QueryRowContext(r.ctx,
		`SELECT target_track_id, target_library_cache_id, target_lang_iso2, status, origin_queue_id
		   FROM sync_mux_jobs`).
		Scan(&jobTrackID, &jobCacheID, &lang, &status, &originID); err != nil {
		t.Fatalf("read the born sync job: %v", err)
	}
	if jobTrackID != ids["pl"] || jobCacheID != cacheID || lang != "pl" ||
		status != string(store.SyncJobQueued) || originID != r.queueID {
		t.Errorf("sync job = track %d cache %d lang %q status %q origin %d, want %d/%d/pl/queued/%d",
			jobTrackID, jobCacheID, lang, status, originID, ids["pl"], cacheID, r.queueID)
	}
	if got := setState(t, r.st, r.ctx, oldSet); got != string(store.VaultSetSuperseded) {
		t.Errorf("old set state = %q, want superseded before the job was born", got)
	}
}

// TestVaultHookTreatsAPublishedNewMemberAsAWrite pins the other durable-only
// write: writeNew publishes a new-language destination before it records the
// audio_tracks row, and a plain archive writes no vault_replacements row. When
// the row insert fails after the publish, the destination itself must count as
// a write, so both sets go needs_attention instead of the old set being
// reactivated over an orphan that would make every retry collide.
func TestVaultHookTreatsAPublishedNewMemberAsAWrite(t *testing.T) {
	r := newVaultHookRig(t, "Shrek (2001) PL+EN+DE.mkv")
	oldSet, _, ids := r.seededSet(t)
	// Make the new member's row insert fail after its bytes are published.
	if _, err := r.st.DB.ExecContext(r.ctx, `CREATE TRIGGER fail_new_member
		BEFORE INSERT ON audio_tracks WHEN NEW.lang_iso2 = 'de'
		BEGIN SELECT RAISE(ABORT, 'simulated post-publish failure'); END`); err != nil {
		t.Fatalf("create the post-publish failure trigger: %v", err)
	}

	upgrade := r.job(
		store.ImportTrackSelection{StreamIndex: 2, LangISO2: "de"},
		store.ImportTrackSelection{StreamIndex: 0, LangISO2: "pl", ReplaceVaultTrackID: ids["pl"]},
		store.ImportTrackSelection{StreamIndex: 1, LangISO2: "en", ReplaceVaultTrackID: ids["en"]},
	)
	upgrade.ReplaceSetID = oldSet
	tracks := []extract.StagedTrack{
		// The new language is written first, so no earlier write can prove the
		// set partial: only its published destination can.
		{StreamIndex: 2, Language: "ger", Variant: "standard", Path: r.stage(t, "new.de.mka", "new german"), Codec: "eac3", Channels: "5.1", ChannelCount: 6, Duration: time.Second},
		{StreamIndex: 0, Language: "pol", Variant: "standard", Path: r.stage(t, "new.pl.mka", "new polish"), Codec: "eac3", Channels: "5.1", ChannelCount: 6, Duration: time.Second},
		{StreamIndex: 1, Language: "eng", Variant: "standard", Path: r.stage(t, "new.en.mka", "new english"), Codec: "eac3", Channels: "5.1", ChannelCount: 6, Duration: time.Second},
	}
	if err := r.hook(r.ctx, upgrade, tracks); err == nil {
		t.Fatal("the hook succeeded after the new member's insert failed")
	}

	var published string
	if err := filepath.Walk(r.vaultDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.IsDir() && strings.HasSuffix(path, ".de.mka") {
			published = path
		}
		return nil
	}); err != nil {
		t.Fatalf("walk the vault: %v", err)
	}
	if published == "" {
		t.Fatal("the new member's destination was not published; the test did not reach the durable write")
	}
	if got := setState(t, r.st, r.ctx, oldSet); got != string(store.VaultSetNeedsAttention) {
		t.Errorf("old set state = %q, want needs_attention, not rollback", got)
	}
	var newSetID int64
	if err := r.st.DB.QueryRowContext(r.ctx,
		`SELECT id FROM vault_sets WHERE id <> ?`, oldSet).Scan(&newSetID); err != nil {
		t.Fatalf("read the new set: %v", err)
	}
	if got := setState(t, r.st, r.ctx, newSetID); got != string(store.VaultSetNeedsAttention) {
		t.Errorf("new set state = %q, want needs_attention", got)
	}
}

// TestVaultHookRefusesAnUnsuppliedMemberWithoutRetire pins the hook's half of
// the partial-set refusal: the missing member is named by inference and the
// hook stops before it creates or writes a set.
func TestVaultHookRefusesAnUnsuppliedMemberWithoutRetire(t *testing.T) {
	r := newVaultHookRig(t, "Shrek (2001) PL.mkv")
	oldSet, _, ids := r.seededSet(t)

	upgrade := r.job(
		store.ImportTrackSelection{StreamIndex: 3, LangISO2: "pl", ReplaceVaultTrackID: ids["pl"]},
	)
	upgrade.ReplaceSetID = oldSet
	tracks := []extract.StagedTrack{{
		StreamIndex: 3, Language: "pol", Variant: "standard",
		Path: r.stage(t, "new.pl.mka", "new polish"), Codec: "eac3", Channels: "5.1",
		ChannelCount: 6, Duration: time.Second,
	}}
	err := r.hook(r.ctx, upgrade, tracks)
	if err == nil {
		t.Fatal("the hook upgraded a partial set without the operator's retire_missing")
	}
	if !strings.Contains(err.Error(), "retire_missing") {
		t.Errorf("error = %v, want it to name retire_missing", err)
	}
	var setCount int
	if err := r.st.DB.QueryRowContext(r.ctx, `SELECT count(*) FROM vault_sets`).Scan(&setCount); err != nil {
		t.Fatalf("count sets: %v", err)
	}
	if setCount != 1 {
		t.Errorf("vault_sets = %d, want only the original set", setCount)
	}
	if got := setState(t, r.st, r.ctx, oldSet); got != string(store.VaultSetActive) {
		t.Errorf("old set state = %q, want it left active", got)
	}
	if got := setMemberCount(t, r.st, r.ctx, oldSet); got != 2 {
		t.Errorf("old set members = %d, want both left in place", got)
	}
}

// TestVaultSetUpgradeFailCountsPreparedReplacementAsAWrite pins the compensation
// decision at its hard edge: Writer.Write can return nil with an error after the
// bytes and a prepared vault_replacements row are durable. That row, not a
// returned entry, is the proof a write landed; the early-failure branch must not
// reactivate the old set over the new bytes.
func TestVaultSetUpgradeFailCountsPreparedReplacementAsAWrite(t *testing.T) {
	r := newVaultHookRig(t, "Shrek (2001) PL+EN.mkv")
	oldSetID, _, ids := r.seededSet(t)
	oldSet, found, err := r.st.VaultSetByID(r.ctx, oldSetID)
	if err != nil || !found {
		t.Fatalf("read old set = (found=%v, err=%v)", found, err)
	}
	if moved, err := r.st.TransitionVaultSet(r.ctx, oldSetID, store.VaultSetRetiring); err != nil || !moved {
		t.Fatalf("start retiring the old set = (moved=%v, err=%v)", moved, err)
	}
	newSet, err := r.st.CreateVaultSet(r.ctx, store.VaultSetCreate{
		GroupUUID:     oldSet.GroupUUID + "-new",
		VaultMediaID:  oldSet.VaultMediaID,
		State:         store.VaultSetInstalling,
		ImportQueueID: r.queueID,
		DonorLabel:    "Shrek (2001) PL+EN BETTER.mkv",
	})
	if err != nil {
		t.Fatalf("create the installing set: %v", err)
	}
	track, found, err := r.st.VaultTrackByID(r.ctx, ids["pl"])
	if err != nil || !found {
		t.Fatalf("read replacement target = (found=%v, err=%v)", found, err)
	}
	if _, err := r.st.CreateVaultReplacement(r.ctx, store.VaultReplacementRecord{
		TrackID:       track.ID,
		ImportQueueID: r.queueID,
		VaultMediaID:  track.VaultMediaID,
		LangISO2:      track.LangISO2,
		FinalPath:     track.FilePath,
		TrashPath:     ".trash/prepared.pl.mka",
		OldSHA256:     track.SHA256,
		NewSHA256:     "new-sha",
		Status:        store.VaultReplacementPrepared,
	}); err != nil {
		t.Fatalf("record the prepared replacement: %v", err)
	}

	upgrade := &vaultSetUpgrade{oldSet: oldSet, newSetID: newSet.ID, jobID: r.queueID}
	if err := upgrade.fail(r.ctx, r.st, errors.New("simulated failure after the bytes landed")); err == nil {
		t.Fatal("fail returned no error")
	}
	if got := setState(t, r.st, r.ctx, oldSetID); got != string(store.VaultSetNeedsAttention) {
		t.Errorf("old set state = %q, want needs_attention", got)
	}
	if got := setState(t, r.st, r.ctx, newSet.ID); got != string(store.VaultSetNeedsAttention) {
		t.Errorf("new set state = %q, want needs_attention", got)
	}
}
