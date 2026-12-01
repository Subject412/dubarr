package queue

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Subject412/dubarr/backend/internal/donor"
	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
)

// upgradeFixture is the queue harness with a configured Audio Vault: a preview
// stats the archived file, so these tests need a real one on disk.
type upgradeFixture struct {
	*harness
	vaultDir string
}

func newUpgradeFixture(t *testing.T) *upgradeFixture {
	t.Helper()
	h := newHarness(t)
	vaultDir := t.TempDir()
	raw, err := json.Marshal(settings.StoragePaths{VaultDir: vaultDir})
	if err != nil {
		t.Fatalf("marshal storage paths: %v", err)
	}
	if err := h.settings.Set(context.Background(), settings.KeyStoragePaths, raw); err != nil {
		t.Fatalf("set storage paths: %v", err)
	}
	return &upgradeFixture{harness: h, vaultDir: vaultDir}
}

// seedVaultTrack writes one archived movie track the matched cache row can
// resolve (title + year), returning its audio_tracks id. name distinguishes
// languages: file_path is UNIQUE.
func (u *upgradeFixture) seedVaultTrack(t *testing.T, lang, name, sha string, content []byte) int64 {
	t.Helper()
	ctx := context.Background()
	var (
		title string
		year  int64
	)
	if err := u.db.QueryRowContext(ctx,
		`SELECT title, COALESCE(year, 0) FROM arr_library_cache ORDER BY id LIMIT 1`).
		Scan(&title, &year); err != nil {
		t.Fatalf("read matched cache row: %v", err)
	}
	res, err := u.db.ExecContext(ctx,
		`INSERT INTO vault_media (media_type, title, year, vault_folder_path) VALUES ('movie', ?, ?, ?)`,
		title, year, u.vaultDir)
	if err != nil {
		t.Fatalf("insert vault media: %v", err)
	}
	mediaID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("vault media id: %v", err)
	}

	rel := filepath.ToSlash(filepath.Join("movies", name))
	path := filepath.Join(u.vaultDir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("create vault folder: %v", err)
	}
	if err := os.WriteFile(path, content, 0o444); err != nil {
		t.Fatalf("write vault track: %v", err)
	}

	res, err = u.db.ExecContext(ctx,
		`INSERT INTO audio_tracks
		 (vault_media_id, group_uuid, lang_iso2, variant, file_path, sha256,
		  codec, channels, channel_count, bitrate_bps)
		 VALUES (?, ?, ?, 'dubbing', ?, ?, 'ac3', '5.1', 6, 640000)`,
		mediaID, "group-"+lang, lang, rel, sha)
	if err != nil {
		t.Fatalf("insert vault track: %v", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("vault track id: %v", err)
	}
	return id
}

// seedSeriesVaultTrack writes one archived episode track for the matched
// episode row: a series vault_media plus an audio_tracks row at the cache row's
// season/episode, so VaultTracksForTarget resolves it exactly like a movie.
func (u *upgradeFixture) seedSeriesVaultTrack(t *testing.T, lang, name, sha string, content []byte) int64 {
	t.Helper()
	ctx := context.Background()
	var (
		title           string
		year            int64
		season, episode int64
	)
	if err := u.db.QueryRowContext(ctx,
		`SELECT title, COALESCE(year, 0), COALESCE(season_number, 0), COALESCE(episode_number, 0)
		   FROM arr_library_cache ORDER BY id LIMIT 1`).
		Scan(&title, &year, &season, &episode); err != nil {
		t.Fatalf("read matched episode row: %v", err)
	}
	res, err := u.db.ExecContext(ctx,
		`INSERT INTO vault_media (media_type, title, year, vault_folder_path) VALUES ('series', ?, ?, ?)`,
		title, year, u.vaultDir)
	if err != nil {
		t.Fatalf("insert series vault media: %v", err)
	}
	mediaID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("series vault media id: %v", err)
	}

	rel := filepath.ToSlash(filepath.Join("tvseries", name))
	path := filepath.Join(u.vaultDir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("create series vault folder: %v", err)
	}
	if err := os.WriteFile(path, content, 0o444); err != nil {
		t.Fatalf("write series vault track: %v", err)
	}

	res, err = u.db.ExecContext(ctx,
		`INSERT INTO audio_tracks
		 (vault_media_id, season_number, episode_number, group_uuid, lang_iso2, variant,
		  file_path, sha256, codec, channels, channel_count, bitrate_bps)
		 VALUES (?, ?, ?, ?, ?, 'dubbing', ?, ?, 'ac3', '5.1', 6, 640000)`,
		mediaID, season, episode, "group-"+lang, lang, rel, sha)
	if err != nil {
		t.Fatalf("insert series vault track: %v", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("series vault track id: %v", err)
	}
	return id
}

// seedMuxJob records one job that published trackID in the given status.
func (u *upgradeFixture) seedMuxJob(t *testing.T, cacheID, trackID int64, targetPath, status string) int64 {
	t.Helper()
	res, err := u.db.ExecContext(context.Background(),
		`INSERT INTO sync_mux_jobs
		 (target_track_id, target_library_cache_id, target_video_path, target_lang_iso2, status)
		 VALUES (?, ?, ?, 'pl', ?)`, trackID, cacheID, targetPath, status)
	if err != nil {
		t.Fatalf("insert mux job (%s): %v", status, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("mux job id: %v", err)
	}
	return id
}

// seedCompletedMuxJob records a completed job that published trackID, the
// history the preview reports as affected.
func (u *upgradeFixture) seedCompletedMuxJob(t *testing.T, cacheID, trackID int64, targetPath string) int64 {
	t.Helper()
	return u.seedMuxJob(t, cacheID, trackID, targetPath, "completed")
}

// cacheIDOf reads the queue row's matched cache id.
func (u *upgradeFixture) cacheIDOf(t *testing.T, queueID int64) int64 {
	t.Helper()
	var cacheID int64
	if err := u.db.QueryRowContext(context.Background(),
		`SELECT COALESCE(matched_library_cache_id, 0) FROM import_queue WHERE id = ?`,
		queueID).Scan(&cacheID); err != nil {
		t.Fatalf("queue row %d cache id: %v", queueID, err)
	}
	return cacheID
}

// statusOf reads one queue row's status and its stored selection.
func (u *upgradeFixture) statusOf(t *testing.T, queueID int64) (string, []store.ImportTrackSelection) {
	t.Helper()
	var (
		status string
		raw    string
	)
	if err := u.db.QueryRowContext(context.Background(),
		`SELECT status, COALESCE(selected_exports_json, '') FROM import_queue WHERE id = ?`,
		queueID).Scan(&status, &raw); err != nil {
		t.Fatalf("queue row %d: %v", queueID, err)
	}
	var selection []store.ImportTrackSelection
	if strings.TrimSpace(raw) != "" && raw != "null" {
		if err := json.Unmarshal([]byte(raw), &selection); err != nil {
			t.Fatalf("queue row %d selection %q: %v", queueID, raw, err)
		}
	}
	return status, selection
}

func errorMessage(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body: %v", err)
	}
	return body["error"]
}

func (u *upgradeFixture) preview(t *testing.T, queueID int64, streamIndex string) upgradePreview {
	t.Helper()
	rec := u.request(http.MethodGet, "/api/queue/"+itoa(queueID)+"/upgrade?stream_index="+streamIndex)
	if rec.Code != http.StatusOK {
		t.Fatalf("preview = %d, body %s", rec.Code, rec.Body.String())
	}
	var preview upgradePreview
	if err := json.Unmarshal(rec.Body.Bytes(), &preview); err != nil {
		t.Fatalf("decode preview: %v", err)
	}
	return preview
}

// upgradeBody is the POST body the UI sends back after a preview.
func upgradeBody(preview upgradePreview) string {
	raw, _ := json.Marshal(map[string]any{
		"stream_index": preview.New.StreamIndex,
		"language":     preview.Language,
		"preview_hash": preview.PreviewHash,
	})
	return string(raw)
}

// donorPathOf reads the queue row's donor file path.
func (u *upgradeFixture) donorPathOf(t *testing.T, queueID int64) string {
	t.Helper()
	var path string
	if err := u.db.QueryRowContext(context.Background(),
		`SELECT source_file_path FROM import_queue WHERE id = ?`, queueID).Scan(&path); err != nil {
		t.Fatalf("queue row %d donor path: %v", queueID, err)
	}
	return path
}

// wantUpgradeHash derives the preview token independently of the handler: the
// documented formula over the operator's inputs plus the donor file's observed
// size and mtime. A change to either side alone fails the comparison, which is
// the point of the token.
func wantUpgradeHash(t *testing.T, preview upgradePreview, donorPath string) string {
	t.Helper()
	info, err := os.Stat(donorPath)
	if err != nil {
		t.Fatalf("stat donor %s: %v", donorPath, err)
	}
	raw := fmt.Sprintf("%d\x00%d\x00%d\x00%s\x00%s\x00%s\x00%t\x00%s\x00%s\x00%d\x00%d\x00%d",
		preview.QueueID, preview.Old.TrackID, preview.New.StreamIndex, preview.Language,
		preview.Old.SHA256, preview.TargetPath, preview.Mux,
		preview.New.Codec, preview.New.Channels, preview.New.BitrateBPS,
		info.Size(), info.ModTime().UnixNano())
	sum := sha256.Sum256([]byte(raw))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// TestUpgradePreviewListsOldNewAndAffectedTargets pins the documented preview
// shape and that it writes nothing: the old archived track, the donor stream,
// the mux verdict, the completed targets still carrying the old bytes, and a
// hash over exactly those facts.
func TestUpgradePreviewListsOldNewAndAffectedTargets(t *testing.T) {
	u := newUpgradeFixture(t)
	id := u.seedCandidate(t, "Minions and Monsters (2026).mkv", "eligible", `["en"]`)
	cacheID := u.cacheIDOf(t, id)
	oldContent := []byte("old polish audio")
	oldID := u.seedVaultTrack(t, "pl", "Minions.pl.mka", "old-sha", oldContent)
	jobID := u.seedCompletedMuxJob(t, cacheID, oldID, "/media/Minions and Monsters (2026).mkv")

	preview := u.preview(t, id, "1")

	if preview.QueueID != id || preview.LibraryCacheID != cacheID {
		t.Errorf("queue/cache = %d/%d, want %d/%d", preview.QueueID, preview.LibraryCacheID, id, cacheID)
	}
	if preview.Language != "pl" || preview.LibraryTitle != "Minions and Monsters" || preview.Year != 2026 {
		t.Errorf("title/language = %q/%q/%d", preview.LibraryTitle, preview.Language, preview.Year)
	}
	if preview.TargetPath == "" {
		t.Error("target_path is empty")
	}
	if preview.Old.TrackID != oldID || preview.Old.SHA256 != "old-sha" ||
		preview.Old.FilePath != "movies/Minions.pl.mka" ||
		preview.Old.Codec != "ac3" || preview.Old.Channels != "5.1" ||
		preview.Old.ChannelCount != 6 || preview.Old.BitrateBPS != 640000 ||
		preview.Old.Size != int64(len(oldContent)) {
		t.Errorf("old = %+v", preview.Old)
	}
	if preview.New.StreamIndex != 1 || preview.New.Language != "pl" ||
		preview.New.Codec != "eac3" || preview.New.Channels != "5.1" ||
		preview.New.ChannelCount != 6 || preview.New.BitrateBPS != 640000 {
		t.Errorf("new = %+v", preview.New)
	}
	if !preview.Mux {
		t.Error("mux = false, want true: the target lacks pl and pl is a target language")
	}
	if len(preview.AffectedTargets) != 1 {
		t.Fatalf("affected_targets = %+v, want 1", preview.AffectedTargets)
	}
	if got := preview.AffectedTargets[0]; got.JobID != jobID ||
		got.TargetPath != "/media/Minions and Monsters (2026).mkv" || got.Status != "completed" {
		t.Errorf("affected target = %+v", got)
	}
	wantHash := wantUpgradeHash(t, preview, u.donorPathOf(t, id))
	if preview.PreviewHash != wantHash {
		t.Errorf("preview_hash = %q, want %q (independent derivation)", preview.PreviewHash, wantHash)
	}

	// A preview is read-only: the row is still pending with no selection.
	if status, selection := u.statusOf(t, id); status != "pending_approval" || len(selection) != 0 {
		t.Errorf("after preview: status=%q selection=%+v, want pending_approval and none", status, selection)
	}
}

// TestUpgradePreviewRefusesNoVaultTrack is the "nothing to replace" refusal: a
// language the target lacks but the vault never archived cannot be upgraded.
func TestUpgradePreviewRefusesNoVaultTrack(t *testing.T) {
	u := newUpgradeFixture(t)
	id := u.seedCandidate(t, "Minions and Monsters (2026).mkv", "eligible", `["en"]`)

	rec := u.request(http.MethodGet, "/api/queue/"+itoa(id)+"/upgrade?stream_index=1")
	if rec.Code != http.StatusConflict {
		t.Fatalf("preview = %d, body %s, want 409", rec.Code, rec.Body.String())
	}
	if msg := errorMessage(t, rec); !strings.Contains(msg, "no pl track") {
		t.Errorf("error = %q, want it to name the missing vault language", msg)
	}
	if status, _ := u.statusOf(t, id); status != "pending_approval" {
		t.Errorf("status = %q, want the row left pending", status)
	}
}

// TestUpgradePreviewAcceptsEpisodeTarget is the upgrade half of the write
// boundary: an episode target resolves its series vault track at the exact
// season/episode and previews the replacement, with no series refusal.
func TestUpgradePreviewAcceptsEpisodeTarget(t *testing.T) {
	u := newUpgradeFixture(t)
	id := u.seedCandidate(t, "The Show S01E02 [ArcA310].mkv", "eligible", `["en"]`)
	cacheID := u.cacheIDOf(t, id)
	u.makeMatchedEpisode(t, id, 1, 2)
	oldID := u.seedSeriesVaultTrack(t, "pl", "The Show S01E02.pl.mka", "old-sha", []byte("old polish audio"))
	var targetPath string
	if err := u.db.QueryRow(
		`SELECT target_file_path FROM arr_library_cache WHERE id = ?`, cacheID).Scan(&targetPath); err != nil {
		t.Fatalf("read episode target: %v", err)
	}

	preview := u.preview(t, id, "1")

	if preview.QueueID != id || preview.LibraryCacheID != cacheID {
		t.Errorf("queue/cache = %d/%d, want %d/%d", preview.QueueID, preview.LibraryCacheID, id, cacheID)
	}
	if preview.Language != "pl" || preview.TargetPath != targetPath {
		t.Errorf("language/target = %q/%q, want pl/%q", preview.Language, preview.TargetPath, targetPath)
	}
	if preview.Old.TrackID != oldID || preview.Old.FilePath != "tvseries/The Show S01E02.pl.mka" {
		t.Errorf("old track = %+v, want the series vault track %d", preview.Old, oldID)
	}
}

// TestUpgradePreviewRefusesMultiEpisodeDonor keeps the multi-episode rule on the
// upgrade path too: one replacement names one target, so the preview is a 409
// with the listing's own sentence, before the donor is probed.
func TestUpgradePreviewRefusesMultiEpisodeDonor(t *testing.T) {
	u := newUpgradeFixture(t)
	id := u.seedCandidate(t, "The Show S01E01E02 [ArcA310].mkv", "eligible", `["en"]`)
	u.makeMatchedEpisode(t, id, 1, 1)
	u.seedSeriesVaultTrack(t, "pl", "The Show S01E01.pl.mka", "old-sha", []byte("old polish audio"))
	u.seedMultiEpisodeIdentity(t, id)

	rec := u.request(http.MethodGet, "/api/queue/"+itoa(id)+"/upgrade?stream_index=1")
	if rec.Code != http.StatusConflict {
		t.Fatalf("preview multi-episode = %d, want 409, body %s", rec.Code, rec.Body.String())
	}
	want := donorReason(donor.StateMultiEpisodeParked, store.ImportCandidateSummary{}, nil)
	if got := errorMessage(t, rec); got != want {
		t.Errorf("refusal = %q, want the listed state sentence %q", got, want)
	}
	if u.probeCalls != 0 {
		t.Errorf("probe calls = %d, want the refusal before any probe", u.probeCalls)
	}
}

// TestUpgradeApplyStalePreviewHashIsConflict proves the hash is recomputed from
// current state: a track whose digest changed after the preview is a 409 and
// nothing is approved.
func TestUpgradeApplyStalePreviewHashIsConflict(t *testing.T) {
	u := newUpgradeFixture(t)
	id := u.seedCandidate(t, "Minions and Monsters (2026).mkv", "eligible", `["en"]`)
	oldID := u.seedVaultTrack(t, "pl", "Minions.pl.mka", "old-sha", []byte("old audio"))
	preview := u.preview(t, id, "1")

	// The archived bytes moved on (an organise pass, a manual edit): the hash
	// the operator saw no longer describes the track.
	if _, err := u.db.Exec(`UPDATE audio_tracks SET sha256 = 'new-sha' WHERE id = ?`, oldID); err != nil {
		t.Fatalf("change old track digest: %v", err)
	}

	rec := u.postJSON(t, "/api/queue/"+itoa(id)+"/upgrade", upgradeBody(preview))
	if rec.Code != http.StatusConflict {
		t.Fatalf("apply = %d, body %s, want 409", rec.Code, rec.Body.String())
	}
	if msg := errorMessage(t, rec); !strings.Contains(msg, "stale") {
		t.Errorf("error = %q, want the stale-preview sentence", msg)
	}
	if status, selection := u.statusOf(t, id); status != "pending_approval" || len(selection) != 0 {
		t.Errorf("after refusal: status=%q selection=%+v, want pending_approval and none", status, selection)
	}
}

// TestUpgradeApplyArchivesOnlyWhenTargetHasLanguage pins the mux rule's other
// half: a target that already carries the language gets an archive-only
// replacement, recorded as Mux=false.
func TestUpgradeApplyArchivesOnlyWhenTargetHasLanguage(t *testing.T) {
	u := newUpgradeFixture(t)
	id := u.seedCandidate(t, "Minions and Monsters (2026).mkv", "eligible", `["pl","en"]`)
	oldID := u.seedVaultTrack(t, "pl", "Minions.pl.mka", "old-sha", []byte("old audio"))

	preview := u.preview(t, id, "1")
	if preview.Mux {
		t.Fatalf("preview.Mux = true, want false: the target already carries pl")
	}

	rec := u.postJSON(t, "/api/queue/"+itoa(id)+"/upgrade", upgradeBody(preview))
	if rec.Code != http.StatusOK {
		t.Fatalf("apply = %d, body %s", rec.Code, rec.Body.String())
	}
	var body map[string]bool
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode apply: %v", err)
	}
	if !body["approved"] || !body["replacing"] {
		t.Errorf("apply body = %v, want approved+replacing", body)
	}

	status, selection := u.statusOf(t, id)
	if status != "extracting" {
		t.Fatalf("status = %q, want extracting", status)
	}
	if len(selection) != 1 {
		t.Fatalf("selection = %+v, want exactly the replacement track", selection)
	}
	got := selection[0]
	if got.ReplaceVaultTrackID != oldID || got.ReuseVaultTrackID != 0 || got.Mux {
		t.Errorf("selection = %+v, want replace=%d, no reuse, mux=false", got, oldID)
	}
	if got.StreamIndex != 1 || got.LangISO2 != "pl" || got.ProbedLangISO2 != "pl" {
		t.Errorf("selection = %+v, want stream 1 pl probed pl", got)
	}
}

// TestUpgradeApplyMuxesWhenTargetLacksLanguage pins the mux rule: the target
// lacks the language and the language is in target_languages, so the approval
// muxes the replaced track.
func TestUpgradeApplyMuxesWhenTargetLacksLanguage(t *testing.T) {
	u := newUpgradeFixture(t)
	id := u.seedCandidate(t, "Minions and Monsters (2026).mkv", "eligible", `["en"]`)
	oldID := u.seedVaultTrack(t, "pl", "Minions.pl.mka", "old-sha", []byte("old audio"))

	preview := u.preview(t, id, "1")
	if !preview.Mux {
		t.Fatalf("preview.Mux = false, want true: the target lacks pl")
	}
	rec := u.postJSON(t, "/api/queue/"+itoa(id)+"/upgrade", upgradeBody(preview))
	if rec.Code != http.StatusOK {
		t.Fatalf("apply = %d, body %s", rec.Code, rec.Body.String())
	}

	status, selection := u.statusOf(t, id)
	if status != "extracting" {
		t.Fatalf("status = %q, want extracting", status)
	}
	if len(selection) != 1 || !selection[0].Mux || selection[0].ReplaceVaultTrackID != oldID {
		t.Fatalf("selection = %+v, want one muxing replacement of track %d", selection, oldID)
	}
	// The operator's action is never badged as auto-accepted.
	var raw string
	if err := u.db.QueryRow(`SELECT COALESCE(parsed_raw_json, '') FROM import_queue WHERE id = ?`, id).Scan(&raw); err != nil {
		t.Fatalf("read parsed doc: %v", err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatalf("decode parsed doc: %v", err)
	}
	if _, ok := doc["auto_accepted"]; ok {
		t.Errorf("parsed_raw_json carries auto_accepted: %s", raw)
	}
}

// TestUpgradeApplyDoesNotTouchOtherLanguages proves the approval names only
// the replaced track: a vault sibling in another language keeps its row and
// its bytes.
func TestUpgradeApplyDoesNotTouchOtherLanguages(t *testing.T) {
	u := newUpgradeFixture(t)
	id := u.seedCandidate(t, "Minions and Monsters (2026).mkv", "eligible", `["en"]`)
	plContent := []byte("old polish audio")
	enContent := []byte("old english audio")
	plID := u.seedVaultTrack(t, "pl", "Minions.pl.mka", "pl-old-sha", plContent)
	enID := u.seedVaultTrack(t, "en", "Minions.en.mka", "en-old-sha", enContent)

	preview := u.preview(t, id, "1")
	if rec := u.postJSON(t, "/api/queue/"+itoa(id)+"/upgrade", upgradeBody(preview)); rec.Code != http.StatusOK {
		t.Fatalf("apply = %d, body %s", rec.Code, rec.Body.String())
	}

	_, selection := u.statusOf(t, id)
	if len(selection) != 1 {
		t.Fatalf("selection = %+v, want only the pl replacement", selection)
	}
	if got := selection[0]; got.ReplaceVaultTrackID != plID {
		t.Fatalf("selection replaces track %d, want the pl track %d", got.ReplaceVaultTrackID, plID)
	}

	var (
		enSHA  string
		enFile string
		rows   int
	)
	if err := u.db.QueryRow(`SELECT COALESCE(sha256, ''), COALESCE(file_path, '') FROM audio_tracks WHERE id = ?`, enID).
		Scan(&enSHA, &enFile); err != nil {
		t.Fatalf("read en track: %v", err)
	}
	if enSHA != "en-old-sha" || enFile != "movies/Minions.en.mka" {
		t.Errorf("en track = %q/%q, want it untouched", enSHA, enFile)
	}
	if err := u.db.QueryRow(`SELECT count(*) FROM audio_tracks WHERE id IN (?, ?)`, plID, enID).Scan(&rows); err != nil {
		t.Fatalf("count tracks: %v", err)
	}
	if rows != 2 {
		t.Errorf("audio_tracks rows = %d, want both languages still present", rows)
	}
	if got, err := os.ReadFile(filepath.Join(u.vaultDir, "movies", "Minions.en.mka")); err != nil || string(got) != string(enContent) {
		t.Errorf("en vault bytes = %q (err %v), want untouched", got, err)
	}
}

// worseProbeJSON is the same donor rewritten in place: stream 1 is still Polish
// at index 1, but now a worse codec and bitrate.
const worseProbeJSON = `{"format":{"format_name":"matroska","duration":"10.0"},"streams":[
 {"index":0,"codec_type":"video","codec_name":"h264"},
 {"index":1,"codec_type":"audio","codec_name":"ac3","channels":2,"channel_layout":"stereo","duration":"10.0","bit_rate":"192000","tags":{"language":"pol"}}
]}`

// commentaryProbeJSON tags stream 1 as commentary, which approve refuses.
const commentaryProbeJSON = `{"format":{"format_name":"matroska","duration":"10.0"},"streams":[
 {"index":0,"codec_type":"video","codec_name":"h264"},
 {"index":1,"codec_type":"audio","codec_name":"eac3","channels":6,"channel_layout":"5.1","duration":"10.0","bit_rate":"640000","disposition":{"comment":1},"tags":{"language":"pol","title":"Commentary"}}
]}`

// TestUpgradeApplyRefusesAChangedTargetLanguageSet is the archive-only <-> mux
// flip: the row, track, digest and target path are unchanged, only the target
// gained the language, so the stale preview must not apply.
func TestUpgradeApplyRefusesAChangedTargetLanguageSet(t *testing.T) {
	u := newUpgradeFixture(t)
	id := u.seedCandidate(t, "Minions and Monsters (2026).mkv", "eligible", `["en"]`)
	u.seedVaultTrack(t, "pl", "Minions.pl.mka", "old-sha", []byte("old audio"))
	preview := u.preview(t, id, "1")
	if !preview.Mux {
		t.Fatalf("preview.Mux = false, want true before the change")
	}

	// The target gained the language: the same inputs now describe an
	// archive-only replacement.
	if _, err := u.db.Exec(`UPDATE arr_library_cache SET audio_languages_json = '["pl","en"]'`); err != nil {
		t.Fatalf("update target languages: %v", err)
	}
	flipped := u.preview(t, id, "1")
	if flipped.Mux {
		t.Errorf("after the target gained pl: Mux = true, want false")
	}
	if flipped.PreviewHash == preview.PreviewHash {
		t.Errorf("preview_hash unchanged after the mux verdict flipped: %q", flipped.PreviewHash)
	}

	rec := u.postJSON(t, "/api/queue/"+itoa(id)+"/upgrade", upgradeBody(preview))
	if rec.Code != http.StatusConflict {
		t.Fatalf("apply = %d, body %s, want 409", rec.Code, rec.Body.String())
	}
	if msg := errorMessage(t, rec); !strings.Contains(msg, "stale") {
		t.Errorf("error = %q, want the stale-preview sentence", msg)
	}
	if status, selection := u.statusOf(t, id); status != "pending_approval" || len(selection) != 0 {
		t.Errorf("after refusal: status=%q selection=%+v, want pending_approval and none", status, selection)
	}
}

// TestUpgradeApplyRefusesAChangedDonorStream is the rewritten-donor case: same
// index, same language, same old digest, but a worse codec/bitrate at the
// index the operator previewed.
func TestUpgradeApplyRefusesAChangedDonorStream(t *testing.T) {
	u := newUpgradeFixture(t)
	id := u.seedCandidate(t, "Minions and Monsters (2026).mkv", "eligible", `["en"]`)
	u.seedVaultTrack(t, "pl", "Minions.pl.mka", "old-sha", []byte("old audio"))
	preview := u.preview(t, id, "1")
	if preview.New.Codec != "eac3" || preview.New.BitrateBPS != 640000 {
		t.Fatalf("preview.New = %+v, want the original eac3 640k stream", preview.New)
	}

	u.probeJSON = worseProbeJSON
	rec := u.postJSON(t, "/api/queue/"+itoa(id)+"/upgrade", upgradeBody(preview))
	if rec.Code != http.StatusConflict {
		t.Fatalf("apply = %d, body %s, want 409", rec.Code, rec.Body.String())
	}
	if msg := errorMessage(t, rec); !strings.Contains(msg, "stale") {
		t.Errorf("error = %q, want the stale-preview sentence", msg)
	}
	changed := u.preview(t, id, "1")
	if changed.New.Codec != "ac3" || changed.New.BitrateBPS != 192000 {
		t.Errorf("fresh preview = %+v, want the rewritten ac3 192k stream", changed.New)
	}
	if changed.PreviewHash == preview.PreviewHash {
		t.Errorf("preview_hash unchanged after the donor stream changed: %q", changed.PreviewHash)
	}
	if status, selection := u.statusOf(t, id); status != "pending_approval" || len(selection) != 0 {
		t.Errorf("after refusal: status=%q selection=%+v, want pending_approval and none", status, selection)
	}
}

// TestUpgradePreviewConfirmsAnUntaggedDonorStream covers the only branch that
// derives LanguageConfirmed: an untagged stream is refused without a language,
// and a named one previews, applies, and records the confirmation with an empty
// probed tag.
func TestUpgradePreviewConfirmsAnUntaggedDonorStream(t *testing.T) {
	u := newUpgradeFixture(t)
	u.probeJSON = undProbeJSON
	id := u.seedCandidate(t, "Minions and Monsters (2026).mkv", "eligible", `["en"]`)
	oldID := u.seedVaultTrack(t, "pl", "Minions.pl.mka", "old-sha", []byte("old audio"))

	rec := u.request(http.MethodGet, "/api/queue/"+itoa(id)+"/upgrade?stream_index=1")
	if rec.Code != http.StatusConflict {
		t.Fatalf("preview without language = %d, body %s, want 409", rec.Code, rec.Body.String())
	}
	if msg := errorMessage(t, rec); !strings.Contains(msg, "no language tag") {
		t.Errorf("error = %q, want the untagged-stream sentence", msg)
	}

	preview := u.preview(t, id, "1&language=pl")
	if preview.Language != "pl" || preview.New.Language != "pl" || !preview.Mux {
		t.Errorf("preview = %+v, want the confirmed pl stream muxing", preview)
	}
	rec = u.postJSON(t, "/api/queue/"+itoa(id)+"/upgrade", upgradeBody(preview))
	if rec.Code != http.StatusOK {
		t.Fatalf("apply = %d, body %s", rec.Code, rec.Body.String())
	}

	_, selection := u.statusOf(t, id)
	if len(selection) != 1 {
		t.Fatalf("selection = %+v, want 1", selection)
	}
	if got := selection[0]; got.LangISO2 != "pl" || got.ProbedLangISO2 != "" || !got.LanguageConfirmed ||
		got.ReplaceVaultTrackID != oldID || !got.Mux {
		t.Errorf("selection = %+v, want pl confirmed from an untagged stream replacing %d", got, oldID)
	}
}

// TestUpgradeApplyRefusesWhenTheRowLeftPendingApproval proves the apply is the
// same guarded transition as approve: a row that moved on cannot be upgraded.
func TestUpgradeApplyRefusesWhenTheRowLeftPendingApproval(t *testing.T) {
	u := newUpgradeFixture(t)
	id := u.seedCandidate(t, "Minions and Monsters (2026).mkv", "eligible", `["en"]`)
	u.seedVaultTrack(t, "pl", "Minions.pl.mka", "old-sha", []byte("old audio"))
	preview := u.preview(t, id, "1")
	if _, err := u.db.Exec(`UPDATE import_queue SET status = 'extracting' WHERE id = ?`, id); err != nil {
		t.Fatalf("move row to extracting: %v", err)
	}

	rec := u.postJSON(t, "/api/queue/"+itoa(id)+"/upgrade", upgradeBody(preview))
	if rec.Code != http.StatusConflict {
		t.Fatalf("apply = %d, body %s, want 409", rec.Code, rec.Body.String())
	}
	if msg := errorMessage(t, rec); !strings.Contains(msg, "no longer pending approval") {
		t.Errorf("error = %q, want the pending-approval sentence", msg)
	}
	if status, selection := u.statusOf(t, id); status != "extracting" || len(selection) != 0 {
		t.Errorf("after refusal: status=%q selection=%+v, want extracting and no selection", status, selection)
	}
}

// TestUpgradePreviewListsOnlyCompletedAffectedTargets proves affected_targets
// is the jobs that actually published the old track: a failed one and one
// still muxing are not targets carrying the archaived bytes.
func TestUpgradePreviewListsOnlyCompletedAffectedTargets(t *testing.T) {
	u := newUpgradeFixture(t)
	id := u.seedCandidate(t, "Minions and Monsters (2026).mkv", "eligible", `["en"]`)
	cacheID := u.cacheIDOf(t, id)
	oldID := u.seedVaultTrack(t, "pl", "Minions.pl.mka", "old-sha", []byte("old audio"))
	published := u.seedCompletedMuxJob(t, cacheID, oldID, "/media/Minions (2026).mkv")
	u.seedMuxJob(t, cacheID, oldID, "/media/Minions failed.mkv", "failed")
	u.seedMuxJob(t, cacheID, oldID, "/media/Minions muxing.mkv", "muxing")

	preview := u.preview(t, id, "1")
	if len(preview.AffectedTargets) != 1 {
		t.Fatalf("affected_targets = %+v, want only the completed job", preview.AffectedTargets)
	}
	if got := preview.AffectedTargets[0]; got.JobID != published || got.Status != "completed" {
		t.Errorf("affected target = %+v, want job %d completed", got, published)
	}
}

// TestUpgradePreviewRefusesStreamsApproveWouldRefuse pins the two selection
// verdicts the preview now shares with approve, before anything is written.
func TestUpgradePreviewRefusesStreamsApproveWouldRefuse(t *testing.T) {
	t.Run("commentary stream", func(t *testing.T) {
		u := newUpgradeFixture(t)
		u.probeJSON = commentaryProbeJSON
		id := u.seedCandidate(t, "Minions and Monsters (2026).mkv", "eligible", `["en"]`)
		u.seedVaultTrack(t, "pl", "Minions.pl.mka", "old-sha", []byte("old audio"))

		rec := u.request(http.MethodGet, "/api/queue/"+itoa(id)+"/upgrade?stream_index=1")
		if rec.Code != http.StatusConflict {
			t.Fatalf("preview = %d, body %s, want 409", rec.Code, rec.Body.String())
		}
		if msg := errorMessage(t, rec); msg != "donor track 1 is commentary" {
			t.Errorf("error = %q, want approve's commentary sentence", msg)
		}
	})

	t.Run("language outside donor_languages", func(t *testing.T) {
		u := newUpgradeFixture(t)
		policy := settings.LanguagesPolicy{
			DonorLanguages:          []string{"pl"},
			TargetLanguages:         []string{"pl"},
			ReferenceLanguages:      []string{"pl"},
			OriginalLanguageFromArr: true,
			PreferOriginalLanguage:  true,
			ExportMode:              "rule_based",
		}
		raw, err := json.Marshal(policy)
		if err != nil {
			t.Fatalf("marshal policy: %v", err)
		}
		if err := u.settings.Set(context.Background(), settings.KeyLanguagesPolicy, raw); err != nil {
			t.Fatalf("set policy: %v", err)
		}
		id := u.seedCandidate(t, "Minions and Monsters (2026).mkv", "eligible", `["en"]`)
		u.seedVaultTrack(t, "en", "Minions.en.mka", "en-sha", []byte("old english"))

		rec := u.request(http.MethodGet, "/api/queue/"+itoa(id)+"/upgrade?stream_index=2")
		if rec.Code != http.StatusConflict {
			t.Fatalf("preview = %d, body %s, want 409", rec.Code, rec.Body.String())
		}
		if msg := errorMessage(t, rec); msg != `donor language "en" is not in donor_languages` {
			t.Errorf("error = %q, want approve's policy sentence", msg)
		}
		if status, selection := u.statusOf(t, id); status != "pending_approval" || len(selection) != 0 {
			t.Errorf("after refusal: status=%q selection=%+v, want pending_approval and none", status, selection)
		}
	})
}

// duplicateProbeJSON is a donor with two Polish tracks: index 1 is the better
// one (5.1, 640k), index 2 the duplicate-language loser approve refuses.
const duplicateProbeJSON = `{"format":{"format_name":"matroska","duration":"10.0"},"streams":[
 {"index":0,"codec_type":"video","codec_name":"h264"},
 {"index":1,"codec_type":"audio","codec_name":"eac3","channels":6,"channel_layout":"5.1","duration":"10.0","bit_rate":"640000","tags":{"language":"pol"}},
 {"index":2,"codec_type":"audio","codec_name":"ac3","channels":2,"channel_layout":"stereo","duration":"10.0","bit_rate":"192000","tags":{"language":"pol"}}
]}`

// TestUpgradePreviewRefusesADuplicateLanguageLoser pins approve's third
// selection refusal: the demoted stream of a language still previews as an
// ordinary upgrade unless it is refused, which would apply the worse of two
// same-language tracks archive-only.
func TestUpgradePreviewRefusesADuplicateLanguageLoser(t *testing.T) {
	u := newUpgradeFixture(t)
	u.probeJSON = duplicateProbeJSON
	id := u.seedCandidate(t, "Minions and Monsters (2026).mkv", "eligible", `["en"]`)
	u.seedVaultTrack(t, "pl", "Minions.pl.mka", "old-sha", []byte("old audio"))

	if winner := u.preview(t, id, "1"); !winner.Mux {
		t.Fatalf("preview of the better pl stream: Mux = false, want true")
	}
	rec := u.request(http.MethodGet, "/api/queue/"+itoa(id)+"/upgrade?stream_index=2")
	if rec.Code != http.StatusConflict {
		t.Fatalf("preview of the duplicate loser = %d, body %s, want 409", rec.Code, rec.Body.String())
	}
	if msg := errorMessage(t, rec); msg != `donor language "pl" already has a better track; this one is not selected` {
		t.Errorf("error = %q, want approve's duplicate-language sentence", msg)
	}
	if status, selection := u.statusOf(t, id); status != "pending_approval" || len(selection) != 0 {
		t.Errorf("after refusal: status=%q selection=%+v, want pending_approval and none", status, selection)
	}
}

// TestUpgradeApplyRefusesADonorRewrittenWithTheSameDescriptors is the stamp in
// the token: the donor keeps its probed codec/layout/bitrate (the probe is
// pinned) and its size, and only its bytes and mtime changed. Without the
// size/mtime inputs the token would be identical and a worse stream would
// replace better archived audio.
func TestUpgradeApplyRefusesADonorRewrittenWithTheSameDescriptors(t *testing.T) {
	u := newUpgradeFixture(t)
	id := u.seedCandidate(t, "Minions and Monsters (2026).mkv", "eligible", `["en"]`)
	u.seedVaultTrack(t, "pl", "Minions.pl.mka", "old-sha", []byte("old audio"))
	preview := u.preview(t, id, "1")

	donorPath := u.donorPathOf(t, id)
	info, err := os.Stat(donorPath)
	if err != nil {
		t.Fatalf("stat donor: %v", err)
	}
	if err := os.WriteFile(donorPath, bytes.Repeat([]byte("R"), int(info.Size())), 0o644); err != nil {
		t.Fatalf("rewrite donor: %v", err)
	}
	rewritten := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(donorPath, rewritten, rewritten); err != nil {
		t.Fatalf("restamp donor: %v", err)
	}

	rec := u.postJSON(t, "/api/queue/"+itoa(id)+"/upgrade", upgradeBody(preview))
	if rec.Code != http.StatusConflict {
		t.Fatalf("apply = %d, body %s, want 409", rec.Code, rec.Body.String())
	}
	if msg := errorMessage(t, rec); !strings.Contains(msg, "stale") {
		t.Errorf("error = %q, want the stale-preview sentence", msg)
	}
	fresh := u.preview(t, id, "1")
	if fresh.New != preview.New {
		t.Errorf("fresh new = %+v, want the unchanged descriptors %+v", fresh.New, preview.New)
	}
	if fresh.PreviewHash == preview.PreviewHash {
		t.Errorf("preview_hash unchanged after the donor was rewritten: %q", fresh.PreviewHash)
	}
	if status, selection := u.statusOf(t, id); status != "pending_approval" || len(selection) != 0 {
		t.Errorf("after refusal: status=%q selection=%+v, want pending_approval and none", status, selection)
	}
}

// TestUpgradePreviewHashSeparatesFields pins the injective encoding: a target
// path is library-supplied free text, so with a "|" join these two states
// serialise identically ("...|aa|/media/x|y|true|...") and a stale preview
// would apply.
func TestUpgradePreviewHashSeparatesFields(t *testing.T) {
	stamp := donorStamp{size: 1234, modTimeN: 42}
	a := upgradePreview{
		QueueID:    7,
		Language:   "pl",
		TargetPath: "/media/x|y",
		Old:        upgradeOldTrack{TrackID: 41, SHA256: "aa"},
		New: upgradeNewTrack{
			StreamIndex: 1, Codec: "eac3", Channels: "5.1", BitrateBPS: 640000,
		},
		Mux: true,
	}
	b := a
	b.Old.SHA256 = "aa|/media/x"
	b.TargetPath = "y"

	if upgradePreviewHash(a, stamp) == upgradePreviewHash(b, stamp) {
		t.Error("different states hashed alike: a target path containing | shifted a field boundary")
	}
	if upgradePreviewHash(a, stamp) != upgradePreviewHash(a, stamp) {
		t.Error("the same state hashed differently on two calls")
	}
}
