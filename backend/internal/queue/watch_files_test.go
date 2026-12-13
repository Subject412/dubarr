package queue

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Subject412/dubarr/backend/internal/donor"
	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
)

// setWatchDir writes storage.paths.watch_dir through the settings store, the
// way the wizard does, so the endpoint reads a real section.
func (h *harness) setWatchDir(t *testing.T, dir string) {
	t.Helper()
	raw, err := json.Marshal(settings.StoragePaths{WatchDir: dir})
	if err != nil {
		t.Fatalf("marshal storage: %v", err)
	}
	if err := h.settings.Set(context.Background(), settings.KeyStoragePaths, raw); err != nil {
		t.Fatalf("set storage paths: %v", err)
	}
}

// setLanguagesPolicy writes languages.policy through the settings store, the
// way the card does, so the selection reads a real section.
func (h *harness) setLanguagesPolicy(t *testing.T, policy settings.LanguagesPolicy) {
	t.Helper()
	raw, err := json.Marshal(policy)
	if err != nil {
		t.Fatalf("marshal languages policy: %v", err)
	}
	if err := h.settings.Set(context.Background(), settings.KeyLanguagesPolicy, raw); err != nil {
		t.Fatalf("set languages policy: %v", err)
	}
}

// setArrConnections writes arr.connections through the settings store, the way
// the Radarr/Sonarr cards do, so the diagnosis reads a real section.
func (h *harness) setArrConnections(t *testing.T, conns ...settings.ArrConnection) {
	t.Helper()
	raw, err := json.Marshal(settings.ArrConnections{Instances: conns})
	if err != nil {
		t.Fatalf("marshal arr connections: %v", err)
	}
	if err := h.settings.Set(context.Background(), settings.KeyArrConnections, raw); err != nil {
		t.Fatalf("set arr connections: %v", err)
	}
}

// insertArrInstance writes one arr_instances row directly, so a test can give
// the read-time diagnosis a health verdict without running a sync pass. A nil
// ok means never attempted (NULL); a nil lastError means the column stays NULL.
func (h *harness) insertArrInstance(t *testing.T, kind string, enabled bool, ok *bool, lastError string) {
	t.Helper()
	var okValue any
	if ok != nil {
		if *ok {
			okValue = 1
		} else {
			okValue = 0
		}
	}
	var errorValue any
	if lastError != "" {
		errorValue = lastError
	}
	if _, err := h.db.ExecContext(context.Background(),
		`INSERT INTO arr_instances
		 (name, type, base_url, api_key_enc, api_key_last4, enabled, last_sync_ok, last_sync_error)
		 VALUES (?, ?, ?, x'00', '0000', ?, ?, ?)`,
		kind, kind, "http://"+kind+".invalid:7878", enabled, okValue, errorValue); err != nil {
		t.Fatalf("insert arr instance %q: %v", kind, err)
	}
}

func boolPointer(value bool) *bool { return &value }

// writeWatchFile creates one media file under dir and returns its canonical
// path, which is the key the scanner records and the listing joins on.
func writeWatchFile(t *testing.T, dir, name string, size int) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, make([]byte, size), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatalf("EvalSymlinks %s: %v", path, err)
	}
	return canonical
}

// insertCandidate writes one import_queue row directly, so a test can control
// the status and the path independently of the scanner.
func (h *harness) insertCandidate(t *testing.T, source, status string, size int64) int64 {
	t.Helper()
	res, err := h.db.ExecContext(context.Background(),
		`INSERT INTO import_queue (source_file_path, filename, file_size, status)
		 VALUES (?, ?, ?, ?)`,
		source, filepath.Base(source), size, status)
	if err != nil {
		t.Fatalf("insert import_queue %q: %v", source, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("candidate id: %v", err)
	}
	return id
}

func decodeWatchFiles(t *testing.T, rec *httptest.ResponseRecorder) WatchFilesResponse {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/watch/files = %d: %s", rec.Code, rec.Body.String())
	}
	var body WatchFilesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode watch files: %v (%s)", err, rec.Body.String())
	}
	return body
}

// TestWatchFilesListsDiskAndJoinsCandidates is the D1 acceptance path: the disk
// walk decides what is listed, and only a row whose path still exists is
// joined. Ghost rows from older layouts never surface.
func TestWatchFilesListsDiskAndJoinsCandidates(t *testing.T) {
	h := newHarness(t)
	watchDir := t.TempDir()
	h.setWatchDir(t, watchDir)

	first := writeWatchFile(t, watchDir, "Minions and Monsters 2026 PL.DUB.mkv", 100)
	second := writeWatchFile(t, watchDir, filepath.Join("nested", "Shrek.2001.PL.DUB.mp4"), 200)
	firstID := h.insertCandidate(t, first, "pending_approval", 100)
	secondID := h.insertCandidate(t, second, "pending_approval", 200)
	ghosts := []string{
		"/media/dubarrwatch/old-1.mkv",
		"/media/dubarrwatch/old-2.mkv",
		"/media/watch/old-3.mkv",
		"/media/watch/old-4.mkv",
	}
	for _, ghost := range ghosts {
		h.insertCandidate(t, ghost, "pending_approval", 10)
	}

	body := decodeWatchFiles(t, h.request(http.MethodGet, "/api/watch/files"))
	if !body.Configured || body.WatchDir != watchDir {
		t.Fatalf("response header = %+v", body)
	}
	if body.ScanError != "" {
		t.Errorf("scan_error = %q, want empty", body.ScanError)
	}
	if len(body.Items) != 2 {
		t.Fatalf("items = %d, want the two files on disk", len(body.Items))
	}
	got := map[string]*WatchFileCandidate{}
	for _, item := range body.Items {
		got[item.Path] = item.Candidate
		if item.Candidate == nil {
			t.Errorf("%s: candidate = nil, want the joined row", item.Path)
		}
	}
	if c := got[first]; c == nil || c.ID != firstID || c.Status != "pending_approval" {
		t.Errorf("first candidate = %+v, want id %d", c, firstID)
	}
	if c := got[second]; c == nil || c.ID != secondID || c.Status != "pending_approval" {
		t.Errorf("second candidate = %+v, want id %d", c, secondID)
	}
	for _, ghost := range ghosts {
		for _, item := range body.Items {
			if item.Path == ghost {
				t.Errorf("ghost path %s was listed", ghost)
			}
		}
	}
}

// TestWatchFilesListsRejectedRow is #196 as amended by #503: a rejected row
// whose donor file is still on disk is listed, projected as rejected and
// marked restorable, with no tracks and no probe. It is not absent: restore is
// an action the page must offer.
func TestWatchFilesListsRejectedRow(t *testing.T) {
	h := newHarness(t)
	watchDir := t.TempDir()
	h.setWatchDir(t, watchDir)

	pendingPath := writeWatchFile(t, watchDir, "pending.mkv", 1)
	pendingID := h.insertCandidate(t, pendingPath, "pending_approval", 1)

	ignoredPath := writeWatchFile(t, watchDir, "ignored.mkv", 1)
	ignoredID := h.insertCandidate(t, ignoredPath, "ignored", 1)

	body := decodeWatchFiles(t, h.request(http.MethodGet, "/api/watch/files"))
	if len(body.Items) != 2 {
		t.Fatalf("items = %+v, want the pending and rejected rows", body.Items)
	}
	byPath := map[string]WatchFileItem{}
	for _, item := range body.Items {
		byPath[item.Path] = item
	}
	item, ok := byPath[pendingPath]
	if !ok || item.Candidate == nil || item.Candidate.ID != pendingID || item.Candidate.Status != "pending_approval" {
		t.Errorf("pending item = %+v, want the pending row %d", item, pendingID)
	}
	item, ok = byPath[ignoredPath]
	if !ok || item.Candidate == nil {
		t.Fatalf("rejected item = %+v, want the ignored row %d listed", item, ignoredID)
	}
	if item.Candidate.ID != ignoredID || item.Candidate.Status != "ignored" {
		t.Errorf("rejected candidate = %+v, want id %d status ignored", item.Candidate, ignoredID)
	}
	if item.Candidate.State != string(donor.StateRejected) {
		t.Errorf("rejected state = %q, want %q", item.Candidate.State, donor.StateRejected)
	}
	if item.Candidate.StateReason != "Rejected; restore it to review the donor again." {
		t.Errorf("rejected reason = %q", item.Candidate.StateReason)
	}
	if !item.Candidate.Restorable {
		t.Error("rejected candidate is not marked restorable")
	}
	if len(item.Candidate.Tracks) != 0 {
		t.Errorf("rejected tracks = %v, want none", item.Candidate.Tracks)
	}
	if h.probeCalls != 0 {
		t.Errorf("probe calls = %d, want none for a rejected row", h.probeCalls)
	}
}

// TestWatchFilesKeepsUnrecordedFile keeps a file the stability gate has not
// recorded visible, with no candidate and therefore no actions.
func TestWatchFilesKeepsUnrecordedFile(t *testing.T) {
	h := newHarness(t)
	watchDir := t.TempDir()
	h.setWatchDir(t, watchDir)
	path := writeWatchFile(t, watchDir, "still-settling.mkv", 321)

	body := decodeWatchFiles(t, h.request(http.MethodGet, "/api/watch/files"))
	if len(body.Items) != 1 {
		t.Fatalf("items = %d, want the settling file", len(body.Items))
	}
	item := body.Items[0]
	if item.Path != path || item.Filename != "still-settling.mkv" || item.FileSize != 321 {
		t.Errorf("item = %+v", item)
	}
	if item.ModifiedAt == "" {
		t.Error("modified_at is empty")
	}
	if item.Candidate != nil {
		t.Errorf("candidate = %+v, want nil", item.Candidate)
	}
}

// TestWatchFilesCandidateStatuses lists the statuses that are work: a pending
// row and a restorable rejection are joined and projected, while a completed
// row past the grace window leaves its file out of the listing entirely (#196,
// #503).
func TestWatchFilesCandidateStatuses(t *testing.T) {
	h := newHarness(t)
	watchDir := t.TempDir()
	h.setWatchDir(t, watchDir)
	pendingPath := writeWatchFile(t, watchDir, "pending.mkv", 1)
	completedPath := writeWatchFile(t, watchDir, "completed.mkv", 1)
	ignoredPath := writeWatchFile(t, watchDir, "ignored.mkv", 1)
	pendingID := h.insertCandidate(t, pendingPath, "pending_approval", 1)
	completedID := h.insertCandidate(t, completedPath, "completed", 1)
	ignoredID := h.insertCandidate(t, ignoredPath, "ignored", 1)
	if _, err := h.db.Exec(
		`UPDATE import_queue SET updated_at = datetime('now', '-1 hour') WHERE id = ?`, completedID); err != nil {
		t.Fatalf("age the completed row: %v", err)
	}

	body := decodeWatchFiles(t, h.request(http.MethodGet, "/api/watch/files"))
	if len(body.Items) != 2 {
		t.Fatalf("items = %+v, want the pending and rejected rows", body.Items)
	}
	byPath := map[string]WatchFileItem{}
	for _, item := range body.Items {
		byPath[item.Path] = item
	}
	item, ok := byPath[pendingPath]
	if !ok || item.Candidate == nil {
		t.Fatalf("pending item = %+v, want the joined row", item)
	}
	if item.Candidate.ID != pendingID || item.Candidate.Status != "pending_approval" {
		t.Errorf("candidate = %+v, want id %d status pending_approval", item.Candidate, pendingID)
	}
	if item.Candidate.State == "" || item.Candidate.StateReason == "" {
		t.Errorf("candidate lacks a donor state: %+v", item.Candidate)
	}
	rejected, ok := byPath[ignoredPath]
	if !ok || rejected.Candidate == nil || rejected.Candidate.ID != ignoredID {
		t.Fatalf("rejected item = %+v, want the ignored row %d", rejected, ignoredID)
	}
	if rejected.Candidate.State != string(donor.StateRejected) || !rejected.Candidate.Restorable {
		t.Errorf("rejected candidate = %+v, want a restorable rejected projection", rejected.Candidate)
	}
	for _, item := range body.Items {
		if item.Path == completedPath {
			t.Error("a completed row past the grace window was listed")
		}
	}
}

// TestWatchFilesKeepsFailedUntilDismissed is the dismissal lifecycle on the
// listing: a failed row with a recorded error is work until the operator
// acknowledges it, after which the next listing omits it. The donor file itself
// stays on disk; dismissal moves only the row's marker.
func TestWatchFilesKeepsFailedUntilDismissed(t *testing.T) {
	h := newHarness(t)
	watchDir := t.TempDir()
	h.setWatchDir(t, watchDir)
	path := writeWatchFile(t, watchDir, "failed.mkv", 1)
	id := h.insertCandidate(t, path, "failed", 1)
	if _, err := h.db.Exec(
		`UPDATE import_queue SET error_message = 'ffmpeg exited 1' WHERE id = ?`, id); err != nil {
		t.Fatalf("set failed error: %v", err)
	}

	body := decodeWatchFiles(t, h.request(http.MethodGet, "/api/watch/files"))
	candidate := oneCandidate(t, body)
	if candidate.State != string(donor.StateFailed) {
		t.Fatalf("state = %q, want failed (%s)", candidate.State, candidate.StateReason)
	}
	if candidate.StateReason != "ffmpeg exited 1" {
		t.Errorf("state_reason = %q, want the recorded error", candidate.StateReason)
	}

	if rec := h.postJSON(t, "/api/queue/"+itoa(id)+"/dismiss", ""); rec.Code != http.StatusOK {
		t.Fatalf("dismiss = %d: %s", rec.Code, rec.Body.String())
	}

	body = decodeWatchFiles(t, h.request(http.MethodGet, "/api/watch/files"))
	if len(body.Items) != 0 {
		t.Fatalf("items after dismiss = %+v, want none", body.Items)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("dismiss touched the donor file: %v", err)
	}
}

// TestWatchFilesUnconfigured serves an explicit empty state, not an error.
func TestWatchFilesUnconfigured(t *testing.T) {
	h := newHarness(t)
	// Seed leaves storage.paths.watch_dir blank.

	body := decodeWatchFiles(t, h.request(http.MethodGet, "/api/watch/files"))
	if body.Configured {
		t.Error("configured = true with a blank watch_dir")
	}
	if body.WatchDir != "" {
		t.Errorf("watch_dir = %q, want empty", body.WatchDir)
	}
	if len(body.Items) != 0 {
		t.Errorf("items = %v, want none", body.Items)
	}
	if body.ScanError != "" {
		t.Errorf("scan_error = %q, want empty", body.ScanError)
	}
}

// TestWatchFilesUnreadable reports a configured-but-missing folder as a
// sentence the page can show, not as a failed request.
func TestWatchFilesUnreadable(t *testing.T) {
	h := newHarness(t)
	missing := filepath.Join(t.TempDir(), "not-there")
	h.setWatchDir(t, missing)

	body := decodeWatchFiles(t, h.request(http.MethodGet, "/api/watch/files"))
	if !body.Configured {
		t.Error("configured = false for a set watch_dir")
	}
	if body.WatchDir != missing {
		t.Errorf("watch_dir = %q, want %q", body.WatchDir, missing)
	}
	if body.ScanError == "" {
		t.Error("scan_error is empty for an unreadable watch dir")
	}
	if len(body.Items) != 0 {
		t.Errorf("items = %v, want none", body.Items)
	}
}

// TestWatchFilesRequiresAdmin proves the route honours the wrapper and leaks no
// file list when it refuses.
func TestWatchFilesRequiresAdmin(t *testing.T) {
	h := newHarness(t)
	watchDir := t.TempDir()
	h.setWatchDir(t, watchDir)
	writeWatchFile(t, watchDir, "secret.mkv", 1)

	mux := http.NewServeMux()
	RegisterRoutes(mux, Dependencies{
		DB:       h.db,
		Settings: h.settings,
		RequireAdmin: func(http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				writeError(w, http.StatusForbidden, "admin only")
			})
		},
	})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/watch/files", nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("GET /api/watch/files = %d, want 403", rec.Code)
	}
	var body WatchFilesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err == nil && len(body.Items) != 0 {
		t.Errorf("refused response leaked %d item(s)", len(body.Items))
	}
}

// TestWatchFilesDoesNotWrite pins the read-only contract: the listing changes
// no queue status, creates no sync job and never touches the vault, even when
// it probes a matched movie to derive its track table.
func TestWatchFilesDoesNotWrite(t *testing.T) {
	h := newHarness(t)
	watchDir := t.TempDir()
	h.setWatchDir(t, watchDir)
	path := writeWatchFile(t, watchDir, "donor.mkv", 1)
	cacheID, _ := h.seedLibraryRow(t, "Minions and Monsters", 2026)
	id := h.insertCandidate(t, path, "pending_approval", 1)
	h.linkCandidate(t, id, cacheID)

	snapshot := func() string {
		t.Helper()
		var queueRows string
		if err := h.db.QueryRow(
			`SELECT COALESCE(group_concat(id || ':' || status, ','), '')
			 FROM (SELECT id, status FROM import_queue ORDER BY id)`).Scan(&queueRows); err != nil {
			t.Fatalf("snapshot import_queue: %v", err)
		}
		var (
			jobs   int
			tracks int
			media  int
		)
		if err := h.db.QueryRow(`SELECT count(*) FROM sync_mux_jobs`).Scan(&jobs); err != nil {
			t.Fatalf("snapshot sync_mux_jobs: %v", err)
		}
		if err := h.db.QueryRow(`SELECT count(*) FROM audio_tracks`).Scan(&tracks); err != nil {
			t.Fatalf("snapshot audio_tracks: %v", err)
		}
		if err := h.db.QueryRow(`SELECT count(*) FROM vault_media`).Scan(&media); err != nil {
			t.Fatalf("snapshot vault_media: %v", err)
		}
		return fmt.Sprintf("%s|%d|%d|%d", queueRows, jobs, tracks, media)
	}

	before := snapshot()
	body := decodeWatchFiles(t, h.request(http.MethodGet, "/api/watch/files"))
	if len(body.Items) != 1 || body.Items[0].Candidate == nil {
		t.Fatalf("listing did not join the seeded row: %+v", body.Items)
	}
	if body.Items[0].Candidate.State != string(donor.StateReady) {
		t.Fatalf("state = %q, want a probed ready row (%s)", body.Items[0].Candidate.State, body.Items[0].Candidate.StateReason)
	}
	if after := snapshot(); after != before {
		t.Fatalf("a GET changed the database: before %q, after %q", before, after)
	}
}

// linkCandidate points one queue row at an arr library target.
func (h *harness) linkCandidate(t *testing.T, queueID, cacheID int64) {
	t.Helper()
	if _, err := h.db.Exec(
		`UPDATE import_queue SET matched_library_cache_id = ? WHERE id = ?`,
		cacheID, queueID); err != nil {
		t.Fatalf("link candidate %d to library %d: %v", queueID, cacheID, err)
	}
}

// recordIdentity persists an arr parse outcome through the store's guarded
// write, the way the automatic matcher does.
func (h *harness) recordIdentity(t *testing.T, id int64, identity store.ImportIdentity) {
	t.Helper()
	written, err := (&store.Store{DB: h.db}).RecordImportIdentity(context.Background(), id, identity)
	if err != nil || !written {
		t.Fatalf("RecordImportIdentity(%d) = (written=%v, err=%v)", id, written, err)
	}
}

// seedWatchCandidate writes one media file in the watch root, records its
// pending queue row and returns both the canonical path and the queue id.
func (h *harness) seedWatchCandidate(t *testing.T, watchDir, name string, size int) (string, int64) {
	t.Helper()
	path := writeWatchFile(t, watchDir, name, size)
	return path, h.insertCandidate(t, path, "pending_approval", int64(size))
}

// oneCandidate returns the only item's candidate, failing the test otherwise.
func oneCandidate(t *testing.T, body WatchFilesResponse) *WatchFileCandidate {
	t.Helper()
	if len(body.Items) != 1 {
		t.Fatalf("items = %d, want one", len(body.Items))
	}
	if body.Items[0].Candidate == nil {
		t.Fatalf("%s: candidate = nil, want the seeded row", body.Items[0].Path)
	}
	return body.Items[0].Candidate
}

// TestWatchFilesReportsReadyMovie is the probed path: a matched movie with a
// real target, a readable donor and the shipped policy produce the per-track
// set difference, not a status label.
func TestWatchFilesReportsReadyMovie(t *testing.T) {
	h := newHarness(t)
	watchDir := t.TempDir()
	h.setWatchDir(t, watchDir)
	path, id := h.seedWatchCandidate(t, watchDir, "Minions and Monsters 2026 PL.DUB.MD.1080p.mp4", 123)
	cacheID, targetPath := h.seedLibraryRow(t, "Minions and Monsters", 2026)
	h.linkCandidate(t, id, cacheID)

	body := decodeWatchFiles(t, h.request(http.MethodGet, "/api/watch/files"))
	if body.ScanError != "" || body.PolicyError != "" {
		t.Fatalf("scan_error/policy_error = %q/%q, want empty", body.ScanError, body.PolicyError)
	}
	if body.Items[0].Path != path {
		t.Errorf("item path = %q, want %q", body.Items[0].Path, path)
	}
	candidate := oneCandidate(t, body)
	if candidate.State != string(donor.StateReady) {
		t.Fatalf("state = %q, want ready (%s)", candidate.State, candidate.StateReason)
	}
	if !strings.Contains(candidate.StateReason, "donor tracks") || !strings.Contains(candidate.StateReason, "wanted") {
		t.Errorf("state_reason = %q, want the wanted-track count", candidate.StateReason)
	}
	if candidate.TargetFilename != filepath.Base(targetPath) {
		t.Errorf("target_filename = %q, want %q", candidate.TargetFilename, filepath.Base(targetPath))
	}
	if !slices.Equal(candidate.TargetLanguages, []string{"en"}) || !candidate.TargetLanguagesKnown {
		t.Errorf("target languages = %v (known %v), want [en]", candidate.TargetLanguages, candidate.TargetLanguagesKnown)
	}
	if candidate.VaultLanguages == nil || len(candidate.VaultLanguages) != 0 {
		t.Errorf("vault languages = %v, want an empty list", candidate.VaultLanguages)
	}
	if len(candidate.Tracks) != 2 {
		t.Fatalf("tracks = %+v, want the donor's two audio tracks", candidate.Tracks)
	}
	polish, english := candidate.Tracks[0], candidate.Tracks[1]
	if polish.StreamIndex != 1 || polish.Language != "pl" || polish.LanguageRaw != "pol" ||
		!polish.Wanted || !polish.Mux || polish.TargetHas || polish.VaultHas ||
		polish.Reason != string(donor.ReasonWantedTargetAndVault) {
		t.Errorf("Polish track = %+v, want wanted+mux as wanted_target_and_vault", polish)
	}
	if english.StreamIndex != 2 || english.Language != "en" || !english.Wanted || english.Mux ||
		!english.TargetHas || english.VaultHas || english.Reason != string(donor.ReasonWantedVaultOnly) {
		t.Errorf("English track = %+v, want archive-only wanted_vault_only", english)
	}
	if h.probeCalls != 1 {
		t.Errorf("probe calls = %d, want exactly one", h.probeCalls)
	}
	if candidate.OriginalLanguage != "en" {
		t.Errorf("original_language = %q, want the matched title's en", candidate.OriginalLanguage)
	}
}

// twoWantedLanguages seeds a donor whose Polish and English tracks the target
// lacks and the policy targets, so both tracks are wanted and target-needing.
func (h *harness) twoWantedLanguages(t *testing.T) (string, int64) {
	t.Helper()
	watchDir := t.TempDir()
	h.setWatchDir(t, watchDir)
	h.setLanguagesPolicy(t, settings.LanguagesPolicy{
		DonorLanguages:     []string{"pl", "en"},
		TargetLanguages:    []string{"pl", "en"},
		ReferenceLanguages: []string{"en"},
	})
	path, id := h.seedWatchCandidate(t, watchDir, "Minions and Monsters 2026 PL.DUB.MK.mkv", 1)
	cacheID, _ := h.seedLibraryRow(t, "Minions and Monsters", 2026)
	h.linkCandidate(t, id, cacheID)
	// The target holds neither donor language; arr reports only one.
	if _, err := h.db.Exec(
		`UPDATE arr_library_cache SET audio_languages_json = '["fr"]' WHERE id = ?`, cacheID); err != nil {
		t.Fatalf("set target languages: %v", err)
	}
	return path, id
}

// TestWatchFilesMarksOneMuxWinner: both donor languages are wanted for the
// target, but one approval records one mux. The listing marks exactly the track
// approve would mux and tells the other it is muxed in a later run, instead of
// labelling two tracks "mux" when only one can be.
func TestWatchFilesMarksOneMuxWinner(t *testing.T) {
	h := newHarness(t)
	h.twoWantedLanguages(t)

	candidate := oneCandidate(t, decodeWatchFiles(t, h.request(http.MethodGet, "/api/watch/files")))
	if len(candidate.Tracks) != 2 {
		t.Fatalf("tracks = %+v, want the donor's two tracks", candidate.Tracks)
	}
	winner, later := candidate.Tracks[0], candidate.Tracks[1]
	if winner.StreamIndex != 1 || !winner.Wanted || !winner.Mux ||
		winner.Reason != string(donor.ReasonWantedTargetAndVault) {
		t.Errorf("first target-needing track = %+v, want wanted+mux as the winner", winner)
	}
	if later.StreamIndex != 2 || !later.Wanted || later.Mux ||
		later.Reason != string(donor.ReasonWantedMuxLater) {
		t.Errorf("second target-needing track = %+v, want wanted but not mux, reason %q",
			later, donor.ReasonWantedMuxLater)
	}
	muxes := 0
	for _, track := range candidate.Tracks {
		if track.Mux {
			muxes++
		}
	}
	if muxes != 1 {
		t.Errorf("tracks with mux:true = %d, want exactly one", muxes)
	}
}

// TestApproveMuxesTheListedWinner binds the two projections: approving what the
// listing marked wanted records the mux on the same stream the listing called
// mux, and on no other.
func TestApproveMuxesTheListedWinner(t *testing.T) {
	h := newHarness(t)
	_, id := h.twoWantedLanguages(t)

	candidate := oneCandidate(t, decodeWatchFiles(t, h.request(http.MethodGet, "/api/watch/files")))
	type requestTrack struct {
		StreamIndex int    `json:"stream_index"`
		LangISO2    string `json:"lang_iso2"`
	}
	requested := make([]requestTrack, 0, len(candidate.Tracks))
	listedMux := 0
	for _, track := range candidate.Tracks {
		if track.Mux {
			listedMux = track.StreamIndex
		}
		if track.Wanted {
			requested = append(requested, requestTrack{StreamIndex: track.StreamIndex, LangISO2: track.Language})
		}
	}
	body, err := json.Marshal(map[string]any{"tracks": requested})
	if err != nil {
		t.Fatalf("marshal approve body: %v", err)
	}
	rec := h.postJSON(t, "/api/queue/"+itoa(id)+"/approve", string(body))
	if rec.Code != http.StatusOK {
		t.Fatalf("approve = %d, body %s", rec.Code, rec.Body.String())
	}

	got := h.selectedTracks(t, id)
	muxes := 0
	approvedMux := 0
	for _, entry := range got {
		if entry.Mux {
			muxes++
			approvedMux = entry.StreamIndex
		}
	}
	if muxes != 1 {
		t.Fatalf("selection %+v has %d mux entries, want exactly one", got, muxes)
	}
	if listedMux == 0 || approvedMux != listedMux {
		t.Errorf("approve muxed stream %d, the listing marked %d", approvedMux, listedMux)
	}
}

// TestWatchFilesAssignmentRecomputesTheDecision binds the preview query to
// approve: `?assign=<queue>:<stream>:<language>` renders what approve will
// record, because both call donor.DecideWithAssignment with the same map. An
// unassigned untagged track keeps its "untagged" reason.
func TestWatchFilesAssignmentRecomputesTheDecision(t *testing.T) {
	h := newHarness(t)
	h.probeJSON = undProbeJSON
	watchDir := t.TempDir()
	h.setWatchDir(t, watchDir)
	_, id := h.seedWatchCandidate(t, watchDir, "Minions and Monsters 2026 PL.DUB.mkv", 1)
	cacheID, _ := h.seedLibraryRow(t, "Minions and Monsters", 2026)
	h.linkCandidate(t, id, cacheID)

	plain := oneCandidate(t, decodeWatchFiles(t, h.request(http.MethodGet, "/api/watch/files")))
	if len(plain.Tracks) == 0 || plain.Tracks[0].StreamIndex != 1 {
		t.Fatalf("tracks = %+v, want the untagged stream 1", plain.Tracks)
	}
	if plain.Tracks[0].Language != "" || plain.Tracks[0].Wanted ||
		plain.Tracks[0].Reason != string(donor.ReasonUntagged) {
		t.Errorf("unassigned track = %+v, want it to keep reason untagged", plain.Tracks[0])
	}

	assigned := oneCandidate(t, decodeWatchFiles(t,
		h.request(http.MethodGet, fmt.Sprintf("/api/watch/files?assign=%d:1:pl", id))))
	if len(assigned.Tracks) == 0 || assigned.Tracks[0].StreamIndex != 1 {
		t.Fatalf("tracks = %+v, want the assigned stream 1", assigned.Tracks)
	}
	listed := assigned.Tracks[0]
	if listed.Language != "pl" || !listed.Wanted || !listed.Mux ||
		listed.Reason != string(donor.ReasonWantedTargetAndVault) {
		t.Fatalf("assigned track = %+v, want pl wanted and muxed", listed)
	}

	rec := h.postJSON(t, "/api/queue/"+itoa(id)+"/approve",
		`{"tracks":[{"stream_index":1,"lang_iso2":"pl","language_confirmed":true}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("approve = %d, body %s", rec.Code, rec.Body.String())
	}
	got := h.selectedTracks(t, id)
	if len(got) != 1 {
		t.Fatalf("selection = %+v, want one entry", got)
	}
	if got[0].StreamIndex != listed.StreamIndex || got[0].LangISO2 != listed.Language ||
		got[0].Mux != listed.Mux || got[0].ReuseVaultTrackID != listed.ReuseVaultTrackID {
		t.Errorf("approved selection %+v disagrees with the assigned listing %+v", got[0], listed)
	}
}

// TestWatchFilesMarksMissingReuseVaultFile is #512's listing half: the page
// offers the reuse, so it must say the bytes are gone. One batched stat per page
// marks the track whose file vanished and leaves a present one unflagged.
func TestWatchFilesMarksMissingReuseVaultFile(t *testing.T) {
	h := newHarness(t)
	watchDir := t.TempDir()
	h.setWatchDir(t, watchDir)
	_, id := h.seedWatchCandidate(t, watchDir, "Minions and Monsters 2026 PL.DUB.mkv", 1)
	cacheID, _ := h.seedLibraryRow(t, "Minions and Monsters", 2026)
	h.linkCandidate(t, id, cacheID)
	vault := h.seedVaultMovie(t, "Minions and Monsters", 2026, "pl", "en")

	flagFor := func(streamIndex int) (bool, int64) {
		t.Helper()
		candidate := oneCandidate(t, decodeWatchFiles(t, h.request(http.MethodGet, "/api/watch/files")))
		for _, track := range candidate.Tracks {
			if track.StreamIndex == streamIndex {
				return track.ReuseVaultFileMissing, track.ReuseVaultTrackID
			}
		}
		t.Fatalf("stream %d is not listed (%+v)", streamIndex, candidate.Tracks)
		return false, 0
	}

	// The Polish track is the reuse (the target already has English); its file
	// is present, so the flag is false.
	missing, reuseID := flagFor(1)
	if reuseID != vault["pl"] {
		t.Fatalf("reuse id = %d, want %d", reuseID, vault["pl"])
	}
	if missing {
		t.Error("reuse_vault_file_missing = true, want false for a present file")
	}

	if err := os.Remove(h.vaultTrackPath(t, vault["pl"])); err != nil {
		t.Fatalf("remove vault file: %v", err)
	}
	missing, _ = flagFor(1)
	if !missing {
		t.Error("reuse_vault_file_missing = false, want true for a removed file")
	}
	// A track the target already has is not a reuse, so it is never flagged.
	if flagged, reuse := flagFor(2); flagged || reuse != 0 {
		t.Errorf("en track = (missing=%v, reuse=%d), want an unflagged non-reuse", flagged, reuse)
	}
}

// TestReuseVaultFileSymlinkIsMissingEverywhere pins that the queue's two read
// surfaces agree with vaultapi's listing and Organise on a symlink: a link at
// the stored reuse path resolves under os.Stat but is not the archived track,
// so the page flags it and approve refuses it with the missing-file sentence.
func TestReuseVaultFileSymlinkIsMissingEverywhere(t *testing.T) {
	h := newHarness(t)
	watchDir := t.TempDir()
	h.setWatchDir(t, watchDir)
	_, id := h.seedWatchCandidate(t, watchDir, "Minions and Monsters 2026 PL.DUB.mkv", 1)
	cacheID, _ := h.seedLibraryRow(t, "Minions and Monsters", 2026)
	h.linkCandidate(t, id, cacheID)
	vault := h.seedVaultMovie(t, "Minions and Monsters", 2026, "pl")

	stored := h.vaultTrackPath(t, vault["pl"])
	target := filepath.Join(t.TempDir(), "elsewhere.mka")
	if err := os.WriteFile(target, []byte("vault"), 0o600); err != nil {
		t.Fatalf("write symlink target: %v", err)
	}
	if err := os.Remove(stored); err != nil {
		t.Fatalf("remove vault file: %v", err)
	}
	if err := os.Symlink(target, stored); err != nil {
		t.Fatalf("symlink vault file: %v", err)
	}

	candidate := oneCandidate(t, decodeWatchFiles(t, h.request(http.MethodGet, "/api/watch/files")))
	listed := false
	for _, track := range candidate.Tracks {
		if track.StreamIndex != 1 {
			continue
		}
		listed = true
		if track.ReuseVaultTrackID != vault["pl"] || !track.ReuseVaultFileMissing {
			t.Errorf("listing = (reuse %d, missing %v), want the symlinked reuse flagged",
				track.ReuseVaultTrackID, track.ReuseVaultFileMissing)
		}
	}
	if !listed {
		t.Fatalf("stream 1 is not listed (%+v)", candidate.Tracks)
	}

	rec := h.postJSON(t, "/api/queue/"+itoa(id)+"/approve",
		`{"tracks":[{"stream_index":1,"lang_iso2":"pl"}]}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("approve symlinked vault file = %d, want 409, body %s", rec.Code, rec.Body.String())
	}
	body := errorMessage(t, rec)
	for _, want := range []string{"pl", stored, "missing from disk"} {
		if !strings.Contains(body, want) {
			t.Errorf("refusal %q does not name %q", body, want)
		}
	}
	if status := h.queueStatus(t, id); status != "pending_approval" {
		t.Errorf("status = %q, want pending_approval", status)
	}
}

// TestWatchFilesReportsNothingWanted proves the set difference can end with no
// track to take, and the row says why instead of staying silent.
func TestWatchFilesReportsNothingWanted(t *testing.T) {
	h := newHarness(t)
	watchDir := t.TempDir()
	h.setWatchDir(t, watchDir)
	_, id := h.seedWatchCandidate(t, watchDir, "Minions and Monsters 2026 PL.DUB.mkv", 1)
	cacheID, _ := h.seedLibraryRow(t, "Minions and Monsters", 2026)
	h.linkCandidate(t, id, cacheID)
	if _, err := h.db.Exec(
		`UPDATE arr_library_cache SET audio_languages_json = '["pl","en"]' WHERE id = ?`, cacheID); err != nil {
		t.Fatalf("set target languages: %v", err)
	}
	h.seedVaultMovie(t, "Minions and Monsters", 2026, "pl", "en")

	candidate := oneCandidate(t, decodeWatchFiles(t, h.request(http.MethodGet, "/api/watch/files")))
	if candidate.State != string(donor.StateNothingWanted) {
		t.Fatalf("state = %q, want nothing_wanted (%s)", candidate.State, candidate.StateReason)
	}
	if !strings.Contains(candidate.StateReason, "Nothing to take:") ||
		!strings.Contains(candidate.StateReason, "Polish") ||
		!strings.Contains(candidate.StateReason, "English") {
		t.Errorf("state_reason = %q, want the per-track reasons", candidate.StateReason)
	}
	if donor.State(candidate.State).CanApprove() {
		t.Error("nothing_wanted is approvable")
	}
	for _, track := range candidate.Tracks {
		if track.Wanted {
			t.Errorf("track %d is wanted, want none", track.StreamIndex)
		}
	}
	if len(candidate.VaultLanguages) != 2 {
		t.Errorf("vault languages = %v, want pl and en", candidate.VaultLanguages)
	}
}

// TestWatchFilesReportsNotInLibrary shows the parsed identity and never probes a
// row arr could not place in the synced mirror.
func TestWatchFilesReportsNotInLibrary(t *testing.T) {
	h := newHarness(t)
	h.probeJSON = "not json" // a probe would turn the row donor_unreadable
	watchDir := t.TempDir()
	h.setWatchDir(t, watchDir)
	_, id := h.seedWatchCandidate(t, watchDir, "Kraina.Lodu.2013.PL.mkv", 1)
	h.recordIdentity(t, id, store.ImportIdentity{
		Outcome:   string(donor.IdentityNotInLibrary),
		Title:     "Kraina Lodu",
		Year:      2013,
		MediaType: "movie",
	})

	candidate := oneCandidate(t, decodeWatchFiles(t, h.request(http.MethodGet, "/api/watch/files")))
	if candidate.State != string(donor.StateNotInLibrary) {
		t.Fatalf("state = %q, want not_in_library (%s)", candidate.State, candidate.StateReason)
	}
	if candidate.ParsedTitle != "Kraina Lodu" || candidate.ParsedYear != 2013 {
		t.Errorf("parsed identity = %q (%d), want Kraina Lodu (2013)", candidate.ParsedTitle, candidate.ParsedYear)
	}
	if candidate.Matched {
		t.Error("matched = true, want an unmatched not-in-library row")
	}
	if candidate.Tracks == nil || len(candidate.Tracks) != 0 {
		t.Errorf("tracks = %v, want an empty list", candidate.Tracks)
	}
	if donor.State(candidate.State).CanApprove() {
		t.Error("not_in_library is approvable")
	}
	if h.probeCalls != 0 {
		t.Errorf("probe calls = %d, want none", h.probeCalls)
	}
}

// TestWatchFilesCandidateCarriesMatchEvidence pins the projection of the
// identity document onto the candidate the donor card reads: the match
// evidence, the parsed coordinates and the auto-accepted badge cross the HTTP
// response, not just the store summary.
func TestWatchFilesCandidateCarriesMatchEvidence(t *testing.T) {
	h := newHarness(t)
	watchDir := t.TempDir()
	h.setWatchDir(t, watchDir)
	_, id := h.seedWatchCandidate(t, watchDir, "The.Show.S01E02.PL.DUB.mkv", 1)
	// One document, as approve/matcher write it: the identity member carries
	// the parse and match evidence, auto_accepted is the approval's own member.
	if _, err := h.db.Exec(
		`UPDATE import_queue SET parse_confidence = 'exact', parsed_raw_json = ? WHERE id = ?`,
		`{"identity":{"outcome":"exact","title":"The Show","year":2020,"media_type":"episode",`+
			`"matched_by":"tvdb","season_numbers":[1],"episode_numbers":[2],"multi_episode":true},`+
			`"auto_accepted":true}`, id); err != nil {
		t.Fatalf("seed identity document: %v", err)
	}

	candidate := oneCandidate(t, decodeWatchFiles(t, h.request(http.MethodGet, "/api/watch/files")))
	if candidate.MatchedBy != "tvdb" {
		t.Errorf("matched_by = %q, want tvdb", candidate.MatchedBy)
	}
	if !slices.Equal(candidate.ParsedSeasonNumbers, []int{1}) {
		t.Errorf("parsed_season_numbers = %v, want [1]", candidate.ParsedSeasonNumbers)
	}
	if !slices.Equal(candidate.ParsedEpisodeNumbers, []int{2}) {
		t.Errorf("parsed_episode_numbers = %v, want [2]", candidate.ParsedEpisodeNumbers)
	}
	if !candidate.MultiEpisode {
		t.Error("multi_episode = false, want true")
	}
	if !candidate.AutoAccepted {
		t.Error("auto_accepted = false, want true")
	}
}

// TestWatchFilesReportsMultiEpisodeParked keeps a multi-episode donor visible
// and parked: one approval muxes into one target file, so the row says why and
// never probes the donor even when it is matched to an episode.
func TestWatchFilesReportsMultiEpisodeParked(t *testing.T) {
	h := newHarness(t)
	watchDir := t.TempDir()
	h.setWatchDir(t, watchDir)
	_, id := h.seedWatchCandidate(t, watchDir, "The.Show.S01E02E03.PL.DUB.mkv", 1)
	cacheID, _ := h.seedLibraryRow(t, "The Show", 2020)
	if _, err := h.db.Exec(
		`UPDATE arr_library_cache SET media_type = 'episode', season_number = 1, episode_number = 2
		 WHERE id = ?`, cacheID); err != nil {
		t.Fatalf("make episode row: %v", err)
	}
	h.linkCandidate(t, id, cacheID)
	if _, err := h.db.Exec(
		`UPDATE import_queue SET parsed_raw_json = ? WHERE id = ?`,
		`{"identity":{"outcome":"exact","title":"The Show","year":2020,"media_type":"episode",`+
			`"season_numbers":[1],"episode_numbers":[2,3],"multi_episode":true}}`, id); err != nil {
		t.Fatalf("seed multi-episode identity: %v", err)
	}

	candidate := oneCandidate(t, decodeWatchFiles(t, h.request(http.MethodGet, "/api/watch/files")))
	if candidate.State != string(donor.StateMultiEpisodeParked) {
		t.Fatalf("state = %q, want multi_episode_parked (%s)", candidate.State, candidate.StateReason)
	}
	wantReason := multiEpisodeRefusal([]int{1}, []int{2, 3})
	if candidate.StateReason != wantReason {
		t.Errorf("state_reason = %q, want the parked sentence %q", candidate.StateReason, wantReason)
	}
	if !strings.Contains(candidate.StateReason, "S01E02E03") {
		t.Errorf("state_reason = %q, want the claimed numbers", candidate.StateReason)
	}
	if donor.State(candidate.State).CanApprove() {
		t.Error("multi_episode_parked is approvable")
	}
	if !donor.State(candidate.State).CanReject() {
		t.Error("multi_episode_parked cannot be rejected")
	}
	if h.probeCalls != 0 {
		t.Errorf("probe calls = %d, want none", h.probeCalls)
	}
}

// TestWatchFilesReportsMatchedEpisodeReady is the single-episode path the live
// Sonarr rows take after a manual match: a real target and a probed donor
// produce the same per-track set difference a movie does.
func TestWatchFilesReportsMatchedEpisodeReady(t *testing.T) {
	h := newHarness(t)
	watchDir := t.TempDir()
	h.setWatchDir(t, watchDir)
	_, id := h.seedWatchCandidate(t, watchDir, "The.Show.S01E02.PL.DUB.mkv", 1)
	cacheID, targetPath := h.seedLibraryRow(t, "The Show", 2020)
	if _, err := h.db.Exec(
		`UPDATE arr_library_cache SET media_type = 'episode', season_number = 1, episode_number = 2
		 WHERE id = ?`, cacheID); err != nil {
		t.Fatalf("make episode row: %v", err)
	}
	h.linkCandidate(t, id, cacheID)

	candidate := oneCandidate(t, decodeWatchFiles(t, h.request(http.MethodGet, "/api/watch/files")))
	if candidate.State != string(donor.StateReady) {
		t.Fatalf("state = %q, want ready (%s)", candidate.State, candidate.StateReason)
	}
	if candidate.MediaType != "episode" {
		t.Errorf("media_type = %q, want episode", candidate.MediaType)
	}
	if candidate.SeasonNumber == nil || *candidate.SeasonNumber != 1 ||
		candidate.EpisodeNumber == nil || *candidate.EpisodeNumber != 2 {
		t.Errorf("coordinates = S%vE%v, want S01E02", candidate.SeasonNumber, candidate.EpisodeNumber)
	}
	if candidate.TargetFilename != filepath.Base(targetPath) {
		t.Errorf("target_filename = %q, want %q", candidate.TargetFilename, filepath.Base(targetPath))
	}
	if len(candidate.Tracks) != 2 {
		t.Fatalf("tracks = %+v, want the donor's two audio tracks", candidate.Tracks)
	}
	if h.probeCalls != 1 {
		t.Errorf("probe calls = %d, want exactly one", h.probeCalls)
	}
	if !donor.State(candidate.State).CanApprove() {
		t.Error("a ready episode cannot be approved")
	}
}

// TestWatchFilesReportsTargetMissing pins both "no target path" and "a path
// that is not a regular file" as target_missing, with no probe.
func TestWatchFilesReportsTargetMissing(t *testing.T) {
	t.Run("empty target path", func(t *testing.T) {
		h := newHarness(t)
		watchDir := t.TempDir()
		h.setWatchDir(t, watchDir)
		_, id := h.seedWatchCandidate(t, watchDir, "Minions and Monsters 2026 PL.DUB.mkv", 1)
		cacheID, _ := h.seedLibraryRow(t, "Minions and Monsters", 2026)
		if _, err := h.db.Exec(
			`UPDATE arr_library_cache SET target_file_path = '' WHERE id = ?`, cacheID); err != nil {
			t.Fatalf("clear target path: %v", err)
		}
		h.linkCandidate(t, id, cacheID)

		candidate := oneCandidate(t, decodeWatchFiles(t, h.request(http.MethodGet, "/api/watch/files")))
		if candidate.State != string(donor.StateTargetMissing) {
			t.Fatalf("state = %q, want target_missing", candidate.State)
		}
		if h.probeCalls != 0 {
			t.Errorf("probe calls = %d, want none", h.probeCalls)
		}
	})

	t.Run("target path is a directory", func(t *testing.T) {
		h := newHarness(t)
		watchDir := t.TempDir()
		h.setWatchDir(t, watchDir)
		_, id := h.seedWatchCandidate(t, watchDir, "Minions and Monsters 2026 PL.DUB.mkv", 1)
		cacheID, _ := h.seedLibraryRow(t, "Minions and Monsters", 2026)
		dir := filepath.Join(h.media, "target-dir.mkv")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatalf("mkdir target dir: %v", err)
		}
		if _, err := h.db.Exec(
			`UPDATE arr_library_cache SET target_file_path = ? WHERE id = ?`, dir, cacheID); err != nil {
			t.Fatalf("set target dir: %v", err)
		}
		h.linkCandidate(t, id, cacheID)

		candidate := oneCandidate(t, decodeWatchFiles(t, h.request(http.MethodGet, "/api/watch/files")))
		if candidate.State != string(donor.StateTargetMissing) {
			t.Fatalf("state = %q, want target_missing", candidate.State)
		}
		if h.probeCalls != 0 {
			t.Errorf("probe calls = %d, want none", h.probeCalls)
		}
	})
}

// TestWatchFilesReportsDonorUnreadable proves a failed ffprobe is its own state
// with no track table and no approve.
func TestWatchFilesReportsDonorUnreadable(t *testing.T) {
	h := newHarness(t)
	h.probeJSON = "not json"
	watchDir := t.TempDir()
	h.setWatchDir(t, watchDir)
	_, id := h.seedWatchCandidate(t, watchDir, "Minions and Monsters 2026 PL.DUB.mkv", 1)
	cacheID, _ := h.seedLibraryRow(t, "Minions and Monsters", 2026)
	h.linkCandidate(t, id, cacheID)

	candidate := oneCandidate(t, decodeWatchFiles(t, h.request(http.MethodGet, "/api/watch/files")))
	if candidate.State != string(donor.StateDonorUnreadable) {
		t.Fatalf("state = %q, want donor_unreadable", candidate.State)
	}
	if candidate.StateReason != "ffprobe could not read this donor file." {
		t.Errorf("state_reason = %q", candidate.StateReason)
	}
	if len(candidate.Tracks) != 0 {
		t.Errorf("tracks = %+v, want none", candidate.Tracks)
	}
	if donor.State(candidate.State).CanApprove() {
		t.Error("donor_unreadable is approvable")
	}
	if h.probeCalls != 1 {
		t.Errorf("probe calls = %d, want one", h.probeCalls)
	}
}

// TestWatchFilesReportsPostApprovalStates is #196's counterpart, extended by
// #335 and #503: an in-flight extraction, a just-completed row, an undismissed
// failure and a restorable rejection are all work. The failed row still projects
// to its terminal state with no tracks and no action; the rejected row is
// restorable and likewise spends no probe.
func TestWatchFilesReportsPostApprovalStates(t *testing.T) {
	h := newHarness(t)
	watchDir := t.TempDir()
	h.setWatchDir(t, watchDir)
	cacheID, _ := h.seedLibraryRow(t, "Minions and Monsters", 2026)

	paths := map[string]string{}
	for _, status := range []string{"extracting", "completed", "failed", "ignored"} {
		path := writeWatchFile(t, watchDir, status+".mkv", 1)
		id := h.insertCandidate(t, path, status, 1)
		h.linkCandidate(t, id, cacheID)
		paths[status] = path
		if status == "extracting" {
			if _, err := h.db.Exec(
				`UPDATE import_queue SET stage = ?, started_at = CURRENT_TIMESTAMP WHERE id = ?`,
				string(store.ImportStageVerifying), id); err != nil {
				t.Fatalf("seed extracting stage: %v", err)
			}
		}
	}
	if _, err := h.db.Exec(
		`UPDATE import_queue SET error_message = 'ffmpeg exited 1' WHERE status = 'failed'`); err != nil {
		t.Fatalf("set failed error: %v", err)
	}

	body := decodeWatchFiles(t, h.request(http.MethodGet, "/api/watch/files"))
	if len(body.Items) != 4 {
		t.Fatalf("items = %+v, want extracting, completed, failed and rejected", body.Items)
	}
	byPath := map[string]WatchFileItem{}
	for _, item := range body.Items {
		byPath[item.Path] = item
	}
	rejected, ok := byPath[paths["ignored"]]
	if !ok || rejected.Candidate == nil {
		t.Fatalf("rejected row = %+v, want a candidate", rejected)
	}
	if rejected.Candidate.State != string(donor.StateRejected) || !rejected.Candidate.Restorable {
		t.Errorf("rejected candidate = %+v, want a restorable rejected projection", rejected.Candidate)
	}
	if len(rejected.Candidate.Tracks) != 0 {
		t.Errorf("rejected tracks = %v, want none", rejected.Candidate.Tracks)
	}
	extracting, ok := byPath[paths["extracting"]]
	if !ok || extracting.Candidate == nil {
		t.Fatalf("extracting row = %+v, want a candidate", extracting)
	}
	if extracting.Candidate.State != string(donor.StateApproved) {
		t.Errorf("extracting state = %q, want %q", extracting.Candidate.State, donor.StateApproved)
	}
	if extracting.Candidate.Stage != string(store.ImportStageVerifying) {
		t.Errorf("stage = %q, want %q", extracting.Candidate.Stage, store.ImportStageVerifying)
	}
	if extracting.Candidate.StartedAt == "" {
		t.Error("started_at is empty for an extracting row")
	}
	completed, ok := byPath[paths["completed"]]
	if !ok || completed.Candidate == nil || completed.Candidate.State != string(donor.StateCompleted) {
		t.Errorf("completed row = %+v, want the completed projection", completed)
	}

	item := byPath[paths["failed"]]
	candidate := item.Candidate
	if candidate == nil {
		t.Fatalf("failed candidate = nil")
	}
	if candidate.State != string(donor.StateFailed) {
		t.Errorf("failed projected to %q, want %q", candidate.State, donor.StateFailed)
	}
	if candidate.Tracks == nil || len(candidate.Tracks) != 0 {
		t.Errorf("failed tracks = %v, want an empty list", candidate.Tracks)
	}
	if state := donor.State(candidate.State); state.CanApprove() || state.CanReject() {
		t.Errorf("failed offers an action (%q)", candidate.State)
	}
	if candidate.StateReason != "ffmpeg exited 1" {
		t.Errorf("failed reason = %q, want the recorded error", candidate.StateReason)
	}
	if h.probeCalls != 0 {
		t.Errorf("probe calls = %d, want none", h.probeCalls)
	}
}

// TestVisibleImportRowGrace pins the pure visibility predicate with a fixed
// clock: extracting is always visible, failed until dismissed, a rejected row is
// visible while its file exists (the walk decides the file), and completed only
// inside the 30 s grace, failing closed on an empty or unparseable timestamp so
// a legacy row can never resurrect.
func TestVisibleImportRowGrace(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	tests := []struct {
		name      string
		status    string
		updated   string
		dismissed string
		want      bool
	}{
		{name: "pending is visible", status: "pending_approval", want: true},
		{name: "extracting is visible", status: "extracting", want: true},
		{name: "failed undismissed is visible", status: "failed", want: true},
		{name: "failed dismissed is hidden", status: "failed", dismissed: "2026-01-02 03:00:00"},
		{name: "completed 29s old is visible", status: "completed", updated: "2026-01-02 03:03:36", want: true},
		{name: "completed exactly at the grace edge is visible", status: "completed", updated: "2026-01-02 03:03:35", want: true},
		{name: "completed past the grace is hidden", status: "completed", updated: "2026-01-02 03:03:34"},
		{name: "completed in the future is hidden", status: "completed", updated: "2026-01-02 03:05:00"},
		{name: "completed with no timestamp is hidden", status: "completed"},
		{name: "completed with an unparseable timestamp is hidden", status: "completed", updated: "not a time"},
		{name: "ignored is visible", status: "ignored", want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			row := store.ImportCandidateSummary{
				Status:      tt.status,
				UpdatedAt:   tt.updated,
				DismissedAt: tt.dismissed,
			}
			if got := visibleImportRow(row, now); got != tt.want {
				t.Errorf("visibleImportRow(%q, %q) = %v, want %v", tt.status, tt.updated, got, tt.want)
			}
		})
	}
}

// TestWatchFilesSynthesisesRowsWithoutFiles is #335's visibility contract: an
// in-flight, just-completed and undismissed-failed row whose source file is gone
// still appears, built from the row, while an approvable pending row or a
// restorable rejection without a file is never offered. Once the completed grace
// expires it disappears.
func TestWatchFilesSynthesisesRowsWithoutFiles(t *testing.T) {
	h := newHarness(t)
	watchDir := t.TempDir()
	h.setWatchDir(t, watchDir)

	extracting := h.insertCandidate(t, filepath.Join(watchDir, "gone-extracting.mkv"), "extracting", 9)
	if _, err := h.db.Exec(
		`UPDATE import_queue SET stage = ?, started_at = '2026-01-02 03:04:05' WHERE id = ?`,
		string(store.ImportStageWritingVault), extracting); err != nil {
		t.Fatalf("seed extracting progress: %v", err)
	}
	failed := h.insertCandidate(t, filepath.Join(watchDir, "gone-failed.mkv"), "failed", 8)
	if _, err := h.db.Exec(
		`UPDATE import_queue SET error_message = 'mkvextract: boom' WHERE id = ?`, failed); err != nil {
		t.Fatalf("seed failed error: %v", err)
	}
	completed := h.insertCandidate(t, filepath.Join(watchDir, "gone-completed.mkv"), "completed", 6)
	h.insertCandidate(t, filepath.Join(watchDir, "gone-pending.mkv"), "pending_approval", 7)
	h.insertCandidate(t, filepath.Join(watchDir, "gone-rejected.mkv"), "ignored", 5)

	body := decodeWatchFiles(t, h.request(http.MethodGet, "/api/watch/files"))
	if len(body.Items) != 3 {
		t.Fatalf("items = %+v, want extracting, failed and completed", body.Items)
	}
	byPath := map[string]WatchFileItem{}
	for _, item := range body.Items {
		byPath[item.Path] = item
	}
	if _, ok := byPath[filepath.Join(watchDir, "gone-pending.mkv")]; ok {
		t.Error("a pending row without a source file was synthesised; an approvable row must never be offered")
	}
	if _, ok := byPath[filepath.Join(watchDir, "gone-rejected.mkv")]; ok {
		t.Error("a rejected row without a source file was synthesised; restore needs the donor file")
	}

	extractingItem, ok := byPath[filepath.Join(watchDir, "gone-extracting.mkv")]
	if !ok || extractingItem.Candidate == nil {
		t.Fatalf("extracting row = %+v, want a synthesised candidate", extractingItem)
	}
	if extractingItem.FileSize != 9 || extractingItem.Filename != "gone-extracting.mkv" {
		t.Errorf("synthesised metadata = size %d name %q, want the row's", extractingItem.FileSize, extractingItem.Filename)
	}
	if got := extractingItem.Candidate.Stage; got != string(store.ImportStageWritingVault) {
		t.Errorf("stage = %q, want %q", got, store.ImportStageWritingVault)
	}
	if got := extractingItem.Candidate.StartedAt; got != "2026-01-02T03:04:05Z" {
		t.Errorf("started_at = %q, want RFC 3339 UTC", got)
	}
	if extractingItem.ModifiedAt == "" {
		t.Error("modified_at is empty for a synthesised row")
	}

	failedItem, ok := byPath[filepath.Join(watchDir, "gone-failed.mkv")]
	if !ok || failedItem.Candidate == nil {
		t.Fatalf("failed row = %+v, want a synthesised candidate", failedItem)
	}
	if failedItem.Candidate.StateReason != "mkvextract: boom" {
		t.Errorf("failed reason = %q, want the recorded error", failedItem.Candidate.StateReason)
	}
	if _, ok := byPath[filepath.Join(watchDir, "gone-completed.mkv")]; !ok {
		t.Error("a just-completed row is not visible")
	}

	if _, err := h.db.Exec(
		`UPDATE import_queue SET updated_at = datetime('now', '-1 hour') WHERE id = ?`, completed); err != nil {
		t.Fatalf("age the completed row: %v", err)
	}
	body = decodeWatchFiles(t, h.request(http.MethodGet, "/api/watch/files"))
	for _, item := range body.Items {
		if item.Path == filepath.Join(watchDir, "gone-completed.mkv") {
			t.Error("a completed row past the grace window is still visible")
		}
	}
}

// TestWatchFilesDonorStates is the one table over every state the listing can
// project: an unrecorded file, each pending projection and the terminal statuses
// it still lists (failed and a restorable rejection). It pins the state, its
// sentence, the actions it offers and whether the listing had to probe, so the
// listing and donor.Derive cannot drift apart. The post-approval statuses are
// pinned by TestWatchFilesReportsPostApprovalStates, not repeated here.
func TestWatchFilesDonorStates(t *testing.T) {
	tests := []struct {
		name string
		// status "" means no import_queue row: the scanner has not recorded the
		// file yet.
		status  string
		matched bool
		// libraryType is the matched arr row's media_type; "" uses the helper's
		// movie row.
		libraryType string
		// identity is the persisted parse written before any match.
		identity store.ImportIdentity
		// target is "" for the helper's regular file, "missing" for an empty
		// target path and "directory" for a target that is not a file.
		target string
		// unreadableDonor makes ffprobe fail for this case.
		unreadableDonor bool
		// targetAndVaultHaveIt puts both donor languages in the target and the
		// vault, so no track is wanted.
		targetAndVaultHaveIt bool
		// multiEpisode persists multi_episode:true with coordinates in the
		// identity document, the way the parse records a season pack or a
		// multi-episode release. multiEpisodeFlagOnly persists the legacy shape
		// the flag can outlive to: no season and no episode.
		multiEpisode         bool
		multiEpisodeFlagOnly bool
		wantState            donor.State
		wantReason           string
		wantArrStatus        string
		wantApprove          bool
		wantReject           bool
		wantProbe            int
		wantTracks           int
	}{
		{
			name:      "no row",
			wantState: donor.StateNotPickedUp,
		},
		{
			name: "pending unmatched is not identified", status: "pending_approval",
			wantState: donor.StateNotIdentified, wantReason: "No Radarr or Sonarr connection is set up or enabled",
			wantArrStatus: "not_configured",
			wantReject:    true,
		},
		{
			name: "pending unmatched with an unparsed name is not identified", status: "pending_approval",
			identity:  store.ImportIdentity{Outcome: string(donor.IdentityUnparsed)},
			wantState: donor.StateNotIdentified, wantReason: "No Radarr or Sonarr connection is set up or enabled",
			wantArrStatus: "not_configured",
			wantReject:    true,
		},
		{
			name: "pending unmatched with a tie is not identified", status: "pending_approval",
			identity:  store.ImportIdentity{Outcome: string(donor.IdentityAmbiguous), Title: "Shrek", Year: 2001},
			wantState: donor.StateNotIdentified, wantReason: "No Radarr or Sonarr connection is set up or enabled",
			wantArrStatus: "not_configured",
			wantReject:    true,
		},
		{
			name: "pending not in the synced library", status: "pending_approval",
			identity: store.ImportIdentity{
				Outcome: string(donor.IdentityNotInLibrary), Title: "Kraina Lodu", Year: 2013, MediaType: "movie",
			},
			wantState: donor.StateNotInLibrary, wantReason: "No mirrored title matches \"Kraina Lodu\" (2013)",
			wantReject: true,
		},
		{
			name: "unmatched episode donor is not in the library", status: "pending_approval",
			// The live Sonarr shape: a localized title with real coordinates
			// that the English mirror does not spell, so the card offers the
			// manual picker instead of a park.
			identity: store.ImportIdentity{
				Outcome: string(donor.IdentityNotInLibrary), Title: "Nowe Przygody Kubusia Puchatka",
				Year: 1988, MediaType: "episode", SeasonNumbers: []int{1}, EpisodeNumbers: []int{1},
			},
			wantState: donor.StateNotInLibrary, wantReason: "No mirrored title matches \"Nowe Przygody Kubusia Puchatka\" (1988)",
			wantReject: true,
		},
		{
			name: "pending not in the synced library names the nearest held title", status: "pending_approval",
			identity: store.ImportIdentity{
				Outcome: string(donor.IdentityNotInLibrary), Title: "Kraina Lodu", Year: 2000, MediaType: "movie",
				NearestTitle: "Kraina Lodu", NearestYear: 2013,
			},
			wantState:  donor.StateNotInLibrary,
			wantReason: "The library holds \"Kraina Lodu\" (2013), but not at this release's 2000.",
			wantReject: true,
		},
		{
			name: "pending unmatched with an unusable identity needs a match", status: "pending_approval",
			// arr named a title but nothing the rungs can use: the parse is what
			// failed, so the card offers the search and never "add it".
			identity: store.ImportIdentity{
				Outcome: string(donor.IdentityUnusable), Title: "encanto", MediaType: "episode",
			},
			wantState:  donor.StateNeedsMatch,
			wantReason: "The filename could not be read as a title",
			wantReject: true,
		},
		{
			name: "matched movie without a target path", status: "pending_approval",
			matched: true, target: "missing",
			wantState: donor.StateTargetMissing, wantReason: "The matched target file is missing",
			wantReject: true,
		},
		{
			name: "matched movie whose target is a directory", status: "pending_approval",
			matched: true, target: "directory",
			wantState: donor.StateTargetMissing, wantReason: "The matched target file is missing",
			wantReject: true,
		},
		{
			name: "matched movie with an unreadable donor", status: "pending_approval",
			matched: true, unreadableDonor: true,
			wantState: donor.StateDonorUnreadable, wantReason: "ffprobe could not read this donor file",
			wantReject: true, wantProbe: 1,
		},
		{
			name: "matched movie with nothing wanted", status: "pending_approval",
			matched: true, targetAndVaultHaveIt: true,
			wantState: donor.StateNothingWanted, wantReason: "Nothing to take:",
			wantReject: true, wantProbe: 1, wantTracks: 2,
		},
		{
			name: "matched movie ready", status: "pending_approval",
			matched:   true,
			wantState: donor.StateReady, wantReason: "donor tracks",
			wantApprove: true, wantReject: true, wantProbe: 1, wantTracks: 2,
		},
		{
			name: "matched episode is ready", status: "pending_approval",
			matched: true, libraryType: "episode",
			wantState: donor.StateReady, wantReason: "donor tracks",
			wantApprove: true, wantReject: true, wantProbe: 1, wantTracks: 2,
		},
		{
			name: "matched multi-episode donor parks", status: "pending_approval",
			matched: true, libraryType: "episode", multiEpisode: true,
			wantState: donor.StateMultiEpisodeParked, wantReason: "S01E01E02",
			wantReject: true,
		},
		{
			name: "multi flag without coordinates does not park", status: "pending_approval",
			matched: true, libraryType: "episode", multiEpisodeFlagOnly: true,
			wantState: donor.StateReady, wantReason: "donor tracks",
			wantApprove: true, wantReject: true, wantProbe: 1, wantTracks: 2,
		},
		{
			name: "rejected is restorable and spends no probe", status: "ignored", matched: true,
			wantState: donor.StateRejected, wantReason: "Rejected; restore it",
		},
		{
			name: "failed is terminal", status: "failed", matched: true,
			wantState: donor.StateFailed, wantReason: "ffmpeg exited 1",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			watchDir := t.TempDir()
			h.setWatchDir(t, watchDir)
			path := writeWatchFile(t, watchDir, "donor.mkv", 1)

			if tt.status == "" {
				body := decodeWatchFiles(t, h.request(http.MethodGet, "/api/watch/files"))
				if len(body.Items) != 1 || body.Items[0].Candidate != nil {
					t.Fatalf("items = %+v, want one unrecorded file with no candidate", body.Items)
				}
				if h.probeCalls != 0 {
					t.Errorf("probe calls = %d, want none", h.probeCalls)
				}
				return
			}

			id := h.insertCandidate(t, path, tt.status, 1)
			if tt.matched {
				cacheID, _ := h.seedLibraryRow(t, "Minions and Monsters", 2026)
				libraryType := tt.libraryType
				if libraryType == "" {
					libraryType = "movie"
				}
				var season, episode any
				if libraryType == "episode" {
					season, episode = 1, 2
				}
				if _, err := h.db.Exec(
					`UPDATE arr_library_cache SET media_type = ?, season_number = ?, episode_number = ?
					 WHERE id = ?`, libraryType, season, episode, cacheID); err != nil {
					t.Fatalf("set library media type: %v", err)
				}
				switch tt.target {
				case "missing":
					if _, err := h.db.Exec(
						`UPDATE arr_library_cache SET target_file_path = '' WHERE id = ?`, cacheID); err != nil {
						t.Fatalf("clear target path: %v", err)
					}
				case "directory":
					dir := filepath.Join(h.media, "target-dir.mkv")
					if err := os.Mkdir(dir, 0o700); err != nil {
						t.Fatalf("mkdir target dir: %v", err)
					}
					if _, err := h.db.Exec(
						`UPDATE arr_library_cache SET target_file_path = ? WHERE id = ?`, dir, cacheID); err != nil {
						t.Fatalf("set target dir: %v", err)
					}
				}
				if tt.targetAndVaultHaveIt {
					if _, err := h.db.Exec(
						`UPDATE arr_library_cache SET audio_languages_json = '["pl","en"]' WHERE id = ?`, cacheID); err != nil {
						t.Fatalf("set target languages: %v", err)
					}
					h.seedVaultMovie(t, "Minions and Monsters", 2026, "pl", "en")
				}
				h.linkCandidate(t, id, cacheID)
			}
			if tt.identity.Outcome != "" {
				// The parse is persisted before the match exists, the way the
				// automatic matcher writes it.
				h.recordIdentity(t, id, tt.identity)
			}
			if tt.multiEpisode {
				if _, err := h.db.Exec(
					`UPDATE import_queue SET parsed_raw_json = ? WHERE id = ?`,
					`{"identity":{"outcome":"exact","media_type":"episode",`+
						`"season_numbers":[1],"episode_numbers":[1,2],"multi_episode":true}}`, id); err != nil {
					t.Fatalf("seed multi-episode identity: %v", err)
				}
			}
			if tt.multiEpisodeFlagOnly {
				if _, err := h.db.Exec(
					`UPDATE import_queue SET parsed_raw_json = ? WHERE id = ?`,
					`{"identity":{"outcome":"exact","media_type":"episode","multi_episode":true}}`, id); err != nil {
					t.Fatalf("seed legacy multi flag identity: %v", err)
				}
			}
			if tt.unreadableDonor {
				h.probeJSON = "not json"
			}
			if tt.status == "failed" {
				if _, err := h.db.Exec(
					`UPDATE import_queue SET error_message = 'ffmpeg exited 1' WHERE id = ?`, id); err != nil {
					t.Fatalf("set failed error: %v", err)
				}
			}

			candidate := oneCandidate(t, decodeWatchFiles(t, h.request(http.MethodGet, "/api/watch/files")))
			if candidate.State != string(tt.wantState) {
				t.Fatalf("state = %q, want %q (reason %q)", candidate.State, tt.wantState, candidate.StateReason)
			}
			if candidate.StateReason == "" {
				t.Errorf("state %q has no sentence", tt.wantState)
			}
			if !strings.Contains(candidate.StateReason, tt.wantReason) {
				t.Errorf("state_reason = %q, want it to contain %q", candidate.StateReason, tt.wantReason)
			}
			if candidate.ArrStatus != tt.wantArrStatus {
				t.Errorf("arr_status = %q, want %q", candidate.ArrStatus, tt.wantArrStatus)
			}
			state := donor.State(candidate.State)
			if state.CanApprove() != tt.wantApprove {
				t.Errorf("%q CanApprove() = %v, want %v", candidate.State, !tt.wantApprove, tt.wantApprove)
			}
			if state.CanReject() != tt.wantReject {
				t.Errorf("%q CanReject() = %v, want %v", candidate.State, !tt.wantReject, tt.wantReject)
			}
			wantRestorable := tt.wantState == donor.StateRejected
			if state.Restorable() != wantRestorable {
				t.Errorf("%q Restorable() = %v, want %v", candidate.State, !wantRestorable, wantRestorable)
			}
			if candidate.Restorable != wantRestorable {
				t.Errorf("candidate.Restorable = %v, want %v", candidate.Restorable, wantRestorable)
			}
			if h.probeCalls != tt.wantProbe {
				t.Errorf("probe calls = %d, want %d", h.probeCalls, tt.wantProbe)
			}
			if len(candidate.Tracks) != tt.wantTracks {
				t.Errorf("tracks = %d, want %d", len(candidate.Tracks), tt.wantTracks)
			}
		})
	}
}

// TestWatchFilesNotIdentifiedArrState is #463: a not_identified row names its
// true blocker from the server. The diagnosis is a projection of the saved
// connections and the last arr_instances verdict, so the listing never dials
// arr. Every subtest reads GET /api/watch/files once.
func TestWatchFilesNotIdentifiedArrState(t *testing.T) {
	radarrURL := "http://radarr.invalid:7878"
	sonarrURL := "http://sonarr.invalid:8989"
	tests := []struct {
		name  string
		conns []settings.ArrConnection
		rows  []struct {
			kind      string
			ok        *bool
			lastError string
		}
		wantStatus string
		wantKind   string
		wantReason string
	}{
		{
			name:       "no connections",
			wantStatus: "not_configured",
			wantReason: "No Radarr or Sonarr connection is set up or enabled; set one up or enable it in Settings → Radarr/Sonarr.",
		},
		{
			name:  "radarr saved but disabled",
			conns: []settings.ArrConnection{arrConnection("radarr", radarrURL, false)},
			rows: []struct {
				kind      string
				ok        *bool
				lastError string
			}{{"radarr", boolPointer(true), ""}},
			wantStatus: "not_configured",
			wantKind:   "radarr",
			wantReason: "No Radarr or Sonarr connection is set up or enabled; set one up or enable it in Settings → Radarr/Sonarr.",
		},
		{
			name:       "radarr enabled but never attempted",
			conns:      []settings.ArrConnection{arrConnection("radarr", radarrURL, true)},
			wantStatus: "unchecked",
			wantKind:   "radarr",
			wantReason: "The Radarr connection has not been checked yet; identify the release, or test it in Settings → Radarr/Sonarr.",
		},
		{
			name:  "radarr reachable",
			conns: []settings.ArrConnection{arrConnection("radarr", radarrURL, true)},
			rows: []struct {
				kind      string
				ok        *bool
				lastError string
			}{{"radarr", boolPointer(true), ""}},
			wantStatus: "reachable",
			wantReason: "arr has not proved a title; identify it or match it manually.",
		},
		{
			name:  "radarr rejected the API key",
			conns: []settings.ArrConnection{arrConnection("radarr", radarrURL, true)},
			rows: []struct {
				kind      string
				ok        *bool
				lastError string
			}{{"radarr", boolPointer(false), "arr: authentication failed: GET /api/v3/movie: HTTP 401"}},
			wantStatus: "connection_failed",
			wantKind:   "radarr",
			wantReason: "The Radarr connection failed: the API key was rejected. Check the Radarr card in Settings → Radarr/Sonarr.",
		},
		{
			name:  "radarr unreachable",
			conns: []settings.ArrConnection{arrConnection("radarr", radarrURL, true)},
			rows: []struct {
				kind      string
				ok        *bool
				lastError string
			}{{"radarr", boolPointer(false), "arr: network error: dial tcp: connection refused"}},
			wantStatus: "connection_failed",
			wantKind:   "radarr",
			wantReason: "The Radarr connection failed: it could not be reached. Check the Radarr card in Settings → Radarr/Sonarr.",
		},
		{
			name: "both enabled, one works",
			conns: []settings.ArrConnection{
				arrConnection("radarr", radarrURL, true),
				arrConnection("sonarr", sonarrURL, true),
			},
			rows: []struct {
				kind      string
				ok        *bool
				lastError string
			}{
				{"radarr", boolPointer(true), ""},
				{"sonarr", boolPointer(false), "arr: network error: timeout"},
			},
			wantStatus: "reachable",
			wantReason: "arr has not proved a title; identify it or match it manually.",
		},
		{
			name: "both enabled, both failed",
			conns: []settings.ArrConnection{
				arrConnection("radarr", radarrURL, true),
				arrConnection("sonarr", sonarrURL, true),
			},
			rows: []struct {
				kind      string
				ok        *bool
				lastError string
			}{
				{"radarr", boolPointer(false), "arr: authentication failed: HTTP 401"},
				{"sonarr", boolPointer(false), "arr: network error: timeout"},
			},
			wantStatus: "connection_failed",
			wantReason: "The Radarr and Sonarr connections failed. Check them in Settings → Radarr/Sonarr.",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			watchDir := t.TempDir()
			h.setWatchDir(t, watchDir)
			h.setArrConnections(t, tt.conns...)
			for _, row := range tt.rows {
				h.insertArrInstance(t, row.kind, true, row.ok, row.lastError)
			}
			h.seedWatchCandidate(t, watchDir, "Some.Release.2026.PL.DUB.mkv", 1)

			candidate := oneCandidate(t, decodeWatchFiles(t, h.request(http.MethodGet, "/api/watch/files")))
			if candidate.State != string(donor.StateNotIdentified) {
				t.Fatalf("state = %q, want not_identified (%s)", candidate.State, candidate.StateReason)
			}
			if candidate.ArrStatus != tt.wantStatus {
				t.Errorf("arr_status = %q, want %q", candidate.ArrStatus, tt.wantStatus)
			}
			if candidate.ArrKind != tt.wantKind {
				t.Errorf("arr_kind = %q, want %q", candidate.ArrKind, tt.wantKind)
			}
			if candidate.StateReason != tt.wantReason {
				t.Errorf("state_reason = %q, want %q", candidate.StateReason, tt.wantReason)
			}
			if h.probeCalls != 0 {
				t.Errorf("probe calls = %d, want none for an unmatched row", h.probeCalls)
			}
		})
	}
}

// TestWatchFilesArrStatusOnlyOnNotIdentified keeps the additive field off every
// row the approval path reads: arr_status is a not-identified diagnostic, not a
// donor state.
func TestWatchFilesArrStatusOnlyOnNotIdentified(t *testing.T) {
	h := newHarness(t)
	watchDir := t.TempDir()
	h.setWatchDir(t, watchDir)
	h.setArrConnections(t, arrConnection("radarr", "http://radarr.invalid:7878", true))
	h.insertArrInstance(t, "radarr", true, boolPointer(true), "")

	unmatchedPath, _ := h.seedWatchCandidate(t, watchDir, "Some.Release.2026.PL.DUB.mkv", 1)
	readyPath, readyID := h.seedWatchCandidate(t, watchDir, "Minions and Monsters 2026 PL.DUB.mkv", 1)
	cacheID, _ := h.seedLibraryRow(t, "Minions and Monsters", 2026)
	h.linkCandidate(t, readyID, cacheID)

	body := decodeWatchFiles(t, h.request(http.MethodGet, "/api/watch/files"))
	byPath := make(map[string]*WatchFileCandidate, len(body.Items))
	for _, item := range body.Items {
		byPath[item.Path] = item.Candidate
	}
	unmatched := byPath[unmatchedPath]
	if unmatched == nil || unmatched.ArrStatus != "reachable" {
		t.Fatalf("unmatched row = %+v, want arr_status reachable", unmatched)
	}
	ready := byPath[readyPath]
	if ready == nil || ready.State != string(donor.StateReady) {
		t.Fatalf("ready row = %+v, want a ready candidate", ready)
	}
	if ready.ArrStatus != "" || ready.ArrKind != "" {
		t.Errorf("ready row carries arr_status/arr_kind = %q/%q, want empty", ready.ArrStatus, ready.ArrKind)
	}
}

// TestWatchFilesMatchedMediaTypeWins is #188 in both directions: once a row is
// matched, the matched library row's media type decides the park and the
// persisted parse of the filename decides nothing.
func TestWatchFilesMatchedMediaTypeWins(t *testing.T) {
	t.Run("parsed episode, matched movie is ready", func(t *testing.T) {
		h := newHarness(t)
		watchDir := t.TempDir()
		h.setWatchDir(t, watchDir)
		_, id := h.seedWatchCandidate(t, watchDir, "The.Show.S01E02.PL.DUB.mkv", 1)
		h.recordIdentity(t, id, store.ImportIdentity{
			Outcome:   string(donor.IdentityExact),
			Title:     "The Show",
			Year:      2020,
			MediaType: "episode",
		})
		cacheID, _ := h.seedLibraryRow(t, "Minions and Monsters", 2026) // a movie
		h.linkCandidate(t, id, cacheID)

		candidate := oneCandidate(t, decodeWatchFiles(t, h.request(http.MethodGet, "/api/watch/files")))
		if candidate.State != string(donor.StateReady) {
			t.Fatalf("state = %q, want ready: the matched movie decides (%s)", candidate.State, candidate.StateReason)
		}
		if len(candidate.Tracks) != 2 {
			t.Errorf("tracks = %d, want the probed donor's two tracks", len(candidate.Tracks))
		}
		if h.probeCalls != 1 {
			t.Errorf("probe calls = %d, want one", h.probeCalls)
		}
	})

	t.Run("parsed movie, matched episode is ready", func(t *testing.T) {
		h := newHarness(t)
		watchDir := t.TempDir()
		h.setWatchDir(t, watchDir)
		_, id := h.seedWatchCandidate(t, watchDir, "Minions and Monsters 2026 PL.DUB.mkv", 1)
		h.recordIdentity(t, id, store.ImportIdentity{
			Outcome:   string(donor.IdentityExact),
			Title:     "Minions and Monsters",
			Year:      2026,
			MediaType: "movie",
		})
		cacheID, _ := h.seedLibraryRow(t, "The Show", 2020)
		if _, err := h.db.Exec(
			`UPDATE arr_library_cache SET media_type = 'episode', season_number = 1, episode_number = 2
			 WHERE id = ?`, cacheID); err != nil {
			t.Fatalf("make episode row: %v", err)
		}
		h.linkCandidate(t, id, cacheID)

		candidate := oneCandidate(t, decodeWatchFiles(t, h.request(http.MethodGet, "/api/watch/files")))
		if candidate.State != string(donor.StateReady) {
			t.Fatalf("state = %q, want ready: the matched episode decides (%s)",
				candidate.State, candidate.StateReason)
		}
		if len(candidate.Tracks) != 2 {
			t.Errorf("tracks = %d, want the probed donor's two tracks", len(candidate.Tracks))
		}
		if h.probeCalls != 1 {
			t.Errorf("probe calls = %d, want one", h.probeCalls)
		}
	})
}

// TestWatchFilesFailedRowReportsVaultLanguages is #190 part 2 inside #196's
// visibility rule: a failed row is still listed, and it reports the languages
// the vault holds for the title it produced without a probe.
func TestWatchFilesFailedRowReportsVaultLanguages(t *testing.T) {
	h := newHarness(t)
	watchDir := t.TempDir()
	h.setWatchDir(t, watchDir)
	h.seedVaultMovie(t, "Minions and Monsters", 2026, "pl", "en")
	cacheID, _ := h.seedLibraryRow(t, "Minions and Monsters", 2026)

	for _, name := range []string{"first-failed.mkv", "second-failed.mkv"} {
		path := writeWatchFile(t, watchDir, name, 1)
		id := h.insertCandidate(t, path, "failed", 1)
		h.linkCandidate(t, id, cacheID)
	}

	body := decodeWatchFiles(t, h.request(http.MethodGet, "/api/watch/files"))
	if len(body.Items) != 2 {
		t.Fatalf("items = %d, want both failed rows", len(body.Items))
	}
	for _, item := range body.Items {
		candidate := item.Candidate
		if candidate == nil {
			t.Fatalf("%s: candidate = nil", item.Path)
		}
		if candidate.State != string(donor.StateFailed) {
			t.Errorf("state = %q, want failed", candidate.State)
		}
		if !slices.Equal(candidate.VaultLanguages, []string{"en", "pl"}) {
			t.Errorf("vault languages = %v, want the tracks it produced", candidate.VaultLanguages)
		}
		if len(candidate.Tracks) != 0 {
			t.Errorf("tracks = %d, want none", len(candidate.Tracks))
		}
	}
	if h.probeCalls != 0 {
		t.Errorf("probe calls = %d, want none", h.probeCalls)
	}
}

// TestWatchFilesDedupesCanonicalAlias proves a symlink alias inside the watch
// root cannot produce a second item, a second row or a second approve target.
func TestWatchFilesDedupesCanonicalAlias(t *testing.T) {
	h := newHarness(t)
	watchDir := t.TempDir()
	h.setWatchDir(t, watchDir)
	real := writeWatchFile(t, watchDir, "Shrek (2001) PL.DUB.mkv", 10)
	if err := os.Symlink(real, filepath.Join(watchDir, "Shrek alias.mkv")); err != nil {
		t.Fatalf("symlink alias: %v", err)
	}
	cacheID, _ := h.seedLibraryRow(t, "Shrek", 2001)
	id := h.insertCandidate(t, real, "pending_approval", 10)
	h.linkCandidate(t, id, cacheID)

	body := decodeWatchFiles(t, h.request(http.MethodGet, "/api/watch/files"))
	if len(body.Items) != 1 {
		t.Fatalf("items = %d, want exactly one for the aliased file", len(body.Items))
	}
	if body.Items[0].Path != real {
		t.Errorf("item path = %q, want the canonical %q", body.Items[0].Path, real)
	}
	if candidate := oneCandidate(t, body); candidate.ID != id {
		t.Errorf("candidate id = %d, want %d", candidate.ID, id)
	}
	var rows int
	if err := h.db.QueryRow(`SELECT count(*) FROM import_queue`).Scan(&rows); err != nil {
		t.Fatalf("count import_queue: %v", err)
	}
	if rows != 1 {
		t.Errorf("import_queue rows = %d, want the one seeded row", rows)
	}
}

// TestWatchFilesSharesOneVaultReadPerTitle pins the shape of the page's one
// batched vault read: two listed queue rows matched to the same library target
// contribute a single id, so the IN list binds one placeholder for the title and
// both donors still report its languages. A hidden row contributes no id (#196).
func TestWatchFilesSharesOneVaultReadPerTitle(t *testing.T) {
	h := newHarness(t)
	watchDir := t.TempDir()
	h.setWatchDir(t, watchDir)
	h.seedVaultMovie(t, "Minions and Monsters", 2026, "pl", "en")
	cacheID, _ := h.seedLibraryRow(t, "Minions and Monsters", 2026)

	// One finished donor of the same title, past the grace window: its
	// languages are read for nobody.
	hidden := writeWatchFile(t, watchDir, "finished-donor.mkv", 1)
	hiddenID := h.insertCandidate(t, hidden, "completed", 1)
	if _, err := h.db.Exec(
		`UPDATE import_queue SET updated_at = datetime('now', '-1 hour') WHERE id = ?`, hiddenID); err != nil {
		t.Fatalf("age the completed row: %v", err)
	}
	h.linkCandidate(t, hiddenID, cacheID)

	for _, name := range []string{"first-donor.mkv", "second-donor.mkv"} {
		path := writeWatchFile(t, watchDir, name, 1)
		h.linkCandidate(t, h.insertCandidate(t, path, "failed", 1), cacheID)
	}

	rows, err := (&store.Store{DB: h.db}).ListImportCandidates(context.Background())
	if err != nil {
		t.Fatalf("ListImportCandidates: %v", err)
	}
	if got := vaultCacheIDs(rows, time.Now()); !slices.Equal(got, []int64{cacheID}) {
		t.Fatalf("vault cache ids = %v, want one id for the shared title", got)
	}

	body := decodeWatchFiles(t, h.request(http.MethodGet, "/api/watch/files"))
	if len(body.Items) != 2 {
		t.Fatalf("items = %d, want both donors", len(body.Items))
	}
	for _, item := range body.Items {
		if item.Candidate == nil {
			t.Fatalf("%s: candidate = nil", item.Path)
		}
		if !slices.Equal(item.Candidate.VaultLanguages, []string{"en", "pl"}) {
			t.Errorf("%s vault languages = %v, want the shared title's tracks", item.Path, item.Candidate.VaultLanguages)
		}
	}
}

// TestWatchFilesScanErrorIsHuman pins each root failure to one short sentence,
// never a Go error chain. The per-file case reports a count.
func TestWatchFilesScanErrorIsHuman(t *testing.T) {
	assertHuman := func(t *testing.T, sentence string) {
		t.Helper()
		if strings.Contains(sentence, "watch:") || strings.Contains(sentence, "stat ") ||
			strings.Contains(sentence, "no such file") || strings.Contains(sentence, "permission denied") {
			t.Errorf("scan_error %q leaks a filesystem error chain", sentence)
		}
	}

	t.Run("missing root", func(t *testing.T) {
		h := newHarness(t)
		missing := filepath.Join(t.TempDir(), "not-there")
		h.setWatchDir(t, missing)

		body := decodeWatchFiles(t, h.request(http.MethodGet, "/api/watch/files"))
		want := "Watch folder " + missing + " does not exist."
		if body.ScanError != want {
			t.Errorf("scan_error = %q, want %q", body.ScanError, want)
		}
		assertHuman(t, body.ScanError)
		if len(body.Items) != 0 {
			t.Errorf("items = %v, want none", body.Items)
		}
	})

	t.Run("not a directory", func(t *testing.T) {
		h := newHarness(t)
		file := filepath.Join(t.TempDir(), "watch.mkv")
		if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
			t.Fatalf("write root file: %v", err)
		}
		h.setWatchDir(t, file)

		body := decodeWatchFiles(t, h.request(http.MethodGet, "/api/watch/files"))
		want := "Watch folder " + file + " is not a directory."
		if body.ScanError != want {
			t.Errorf("scan_error = %q, want %q", body.ScanError, want)
		}
		assertHuman(t, body.ScanError)
	})

	t.Run("unreadable root", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("running as root: permissions cannot make a folder unreadable")
		}
		h := newHarness(t)
		closed := t.TempDir()
		if err := os.Chmod(closed, 0o000); err != nil {
			t.Fatalf("chmod closed root: %v", err)
		}
		t.Cleanup(func() { _ = os.Chmod(closed, 0o700) })
		h.setWatchDir(t, closed)

		body := decodeWatchFiles(t, h.request(http.MethodGet, "/api/watch/files"))
		want := "Watch folder " + closed + " is not readable."
		if body.ScanError != want {
			t.Errorf("scan_error = %q, want %q", body.ScanError, want)
		}
		assertHuman(t, body.ScanError)
	})

	t.Run("unreadable item", func(t *testing.T) {
		h := newHarness(t)
		watchDir := t.TempDir()
		h.setWatchDir(t, watchDir)
		writeWatchFile(t, watchDir, "kept.mkv", 1)
		if err := os.Symlink(filepath.Join(watchDir, "gone.mkv"), filepath.Join(watchDir, "dangling.mkv")); err != nil {
			t.Fatalf("symlink dangling: %v", err)
		}

		body := decodeWatchFiles(t, h.request(http.MethodGet, "/api/watch/files"))
		want := "1 item in the Watch Folder could not be read."
		if body.ScanError != want {
			t.Errorf("scan_error = %q, want %q", body.ScanError, want)
		}
		assertHuman(t, body.ScanError)
		if len(body.Items) != 1 || body.Items[0].Filename != "kept.mkv" {
			t.Errorf("items = %+v, want the readable file to survive", body.Items)
		}
	})
}

// TestWatchFilesPolicyErrorFallsBack proves an undecodable languages policy
// still renders the list on the shipped defaults and says so.
func TestWatchFilesPolicyErrorFallsBack(t *testing.T) {
	h := newHarness(t)
	watchDir := t.TempDir()
	h.setWatchDir(t, watchDir)
	_, id := h.seedWatchCandidate(t, watchDir, "Minions and Monsters 2026 PL.DUB.mkv", 1)
	cacheID, _ := h.seedLibraryRow(t, "Minions and Monsters", 2026)
	h.linkCandidate(t, id, cacheID)
	if _, err := h.db.Exec(
		`INSERT INTO settings (key, value, updated_at) VALUES (?, '{not json', '2026-01-01 00:00:00')
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		settings.KeyLanguagesPolicy); err != nil {
		t.Fatalf("corrupt languages.policy: %v", err)
	}

	body := decodeWatchFiles(t, h.request(http.MethodGet, "/api/watch/files"))
	if body.PolicyError == "" {
		t.Fatal("policy_error is empty for an undecodable languages.policy")
	}
	if !strings.Contains(body.PolicyError, "languages.policy") {
		t.Errorf("policy_error = %q, want it to name the section", body.PolicyError)
	}
	if strings.Contains(body.PolicyError, "invalid character") {
		t.Errorf("policy_error %q leaks the decoder error", body.PolicyError)
	}
	candidate := oneCandidate(t, body)
	if candidate.State != string(donor.StateReady) {
		t.Errorf("state = %q, want ready on the shipped defaults (%s)", candidate.State, candidate.StateReason)
	}
}

// TestNeedsMatchReasonOffersPickNeverAdd pins the one sentence for needs_match:
// it names the failed read, offers the library search and a manual pick, and
// never advises adding the title in Radarr/Sonarr.
func TestNeedsMatchReasonOffersPickNeverAdd(t *testing.T) {
	row := store.ImportCandidateSummary{
		IdentityOutcome: string(donor.IdentityUnusable),
		ParsedTitle:     "encanto",
		ParsedMediaType: "episode",
	}
	sentence := donorReason(donor.StateNeedsMatch, row, nil, arrAvailability{})
	if sentence != needsMatchReason {
		t.Errorf("state_reason = %q, want %q", sentence, needsMatchReason)
	}
	if strings.Contains(sentence, "Add it") {
		t.Errorf("needs_match advises adding the title: %q", sentence)
	}
	if !strings.Contains(sentence, "Search the library") {
		t.Errorf("needs_match does not offer the library search: %q", sentence)
	}
}
