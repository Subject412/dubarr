package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/Subject412/dubarr/backend/internal/donor"
	"github.com/Subject412/dubarr/backend/internal/extract"
	"github.com/Subject412/dubarr/backend/internal/library"
	"github.com/Subject412/dubarr/backend/internal/queue"
	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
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
		WatchDir:   watchDir,
		WorkDir:    filepath.Join(dir, "work"),
		MediaRoots: []string{},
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
// selecting Automatic is a stored preference only. A scan with
// process_mode=automatic records the file and leaves it pending_approval; no
// sync job is born, because no code path reads the mode yet.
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
		WatchDir:   watchDir,
		WorkDir:    filepath.Join(dir, "work"),
		MediaRoots: []string{},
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

// TestAutomaticProcessModeDoesNotApproveDonors is the regression pin for D3:
// selecting Automatic is a stored preference only. A scan with
// process_mode=automatic records the file and leaves it pending_approval; no
// sync job is born, because no code path reads the mode yet.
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
		WatchDir:   watchDir,
		WorkDir:    filepath.Join(dir, "work"),
		MediaRoots: []string{},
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

	// The settled policy wants the Polish dub (target and vault both lack it)
	// and keeps the English reference (target has it, vault does not), so the
	// vault holds one file per wanted track.
	want := map[string]bool{
		"Shrek (2001).pl.mka": false,
		"Shrek (2001).en.mka": false,
	}
	entries, err := os.ReadDir(rig.vaultDir)
	if err != nil {
		t.Fatalf("read vault dir: %v", err)
	}
	if len(entries) != len(want) {
		t.Fatalf("vault files = %d, want %d (%v)", len(entries), len(want), vaultNames(entries))
	}
	for _, entry := range entries {
		if _, ok := want[entry.Name()]; !ok {
			t.Fatalf("unexpected vault file %q", entry.Name())
		}
		want[entry.Name()] = true
		path := filepath.Join(rig.vaultDir, entry.Name())
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat vault file: %v", err)
		}
		if info.Mode().Perm() != 0o444 {
			t.Errorf("%s mode = %o, want 0444", entry.Name(), info.Mode().Perm())
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read vault file: %v", err)
		}
		if len(data) == 0 {
			t.Errorf("%s is empty", entry.Name())
		}
		sum := sha256.Sum256(data)
		var recorded string
		if err := rig.store.DB.QueryRow(
			`SELECT sha256 FROM audio_tracks WHERE file_path = ?`, path).Scan(&recorded); err != nil {
			t.Fatalf("read recorded sha256 for %s: %v", entry.Name(), err)
		}
		if got := hex.EncodeToString(sum[:]); got != recorded {
			t.Errorf("%s recorded sha256 = %s, want hash of file content %s", entry.Name(), recorded, got)
		}
	}

	// Zero staging leftovers: the import directory is gone and the extraction
	// root holds no job directories.
	rig.assertStagingEmpty(t)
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
	for _, entry := range entries {
		t.Errorf("vault file %q created for a failed extraction", entry.Name())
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
		WatchDir:   rig.mediaDir,
		VaultDir:   rig.vaultDir,
		WorkDir:    rig.workDir,
		MediaRoots: []string{rig.mediaDir},
	})
	if err != nil {
		t.Fatalf("marshal storage: %v", err)
	}
	if err := settingsStore.Set(context.Background(), settings.KeyStoragePaths, raw); err != nil {
		t.Fatalf("set storage: %v", err)
	}
	return rig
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

// seedApprovedDonor links a pending candidate to an eligible arr target and
// approves it through the real queue API. The listing's donation state names the
// wanted tracks; approve posts exactly those, as the Donors page does.
func (r *extractRig) seedApprovedDonor(t *testing.T, donorPath, title string, year int) int64 {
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
		RequireAdmin: func(h http.Handler) http.Handler { return h },
	})
	var id int64
	if err := r.store.DB.QueryRowContext(ctx,
		`SELECT id FROM import_queue WHERE source_file_path = ?`, donorPath).Scan(&id); err != nil {
		t.Fatalf("queue id: %v", err)
	}

	// The listing is what the operator sees: the donation state and the track
	// table. Approve sends the wanted stream indexes back explicitly.
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/watch/files", nil))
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
			selection = append(selection, map[string]any{
				"stream_index": track.StreamIndex,
				"lang_iso2":    track.Language,
			})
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
