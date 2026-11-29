package queue

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/Subject412/dubarr/backend/internal/settings"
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

// TestWatchFilesNotPickedUp keeps a file the stability gate has not recorded
// visible, with no candidate and therefore no actions.
func TestWatchFilesNotPickedUp(t *testing.T) {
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

// TestWatchFilesCandidateStatuses exposes every status but derives a match
// verdict only for pending rows.
func TestWatchFilesCandidateStatuses(t *testing.T) {
	h := newHarness(t)
	watchDir := t.TempDir()
	h.setWatchDir(t, watchDir)
	completedPath := writeWatchFile(t, watchDir, "completed.mkv", 1)
	ignoredPath := writeWatchFile(t, watchDir, "ignored.mkv", 1)
	completedID := h.insertCandidate(t, completedPath, "completed", 1)
	ignoredID := h.insertCandidate(t, ignoredPath, "ignored", 1)

	body := decodeWatchFiles(t, h.request(http.MethodGet, "/api/watch/files"))
	if len(body.Items) != 2 {
		t.Fatalf("items = %d, want 2", len(body.Items))
	}
	for _, item := range body.Items {
		if item.Candidate == nil {
			t.Fatalf("%s: candidate = nil", item.Path)
		}
		wantID := completedID
		wantStatus := "completed"
		if item.Path == ignoredPath {
			wantID, wantStatus = ignoredID, "ignored"
		}
		if item.Candidate.ID != wantID || item.Candidate.Status != wantStatus {
			t.Errorf("%s candidate = %+v, want id %d status %q", item.Path, item.Candidate, wantID, wantStatus)
		}
		if item.Candidate.MatchState != "" || item.Candidate.MatchReason != "" || item.Candidate.MatchBlocker != "" {
			t.Errorf("%s non-pending row carries a match verdict: %+v", item.Path, item.Candidate)
		}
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
// no queue status and creates no sync job.
func TestWatchFilesDoesNotWrite(t *testing.T) {
	h := newHarness(t)
	watchDir := t.TempDir()
	h.setWatchDir(t, watchDir)
	path := writeWatchFile(t, watchDir, "donor.mkv", 1)
	h.insertCandidate(t, path, "pending_approval", 1)

	snapshot := func() string {
		t.Helper()
		var queueRows string
		if err := h.db.QueryRow(
			`SELECT COALESCE(group_concat(id || ':' || status, ','), '')
			 FROM (SELECT id, status FROM import_queue ORDER BY id)`).Scan(&queueRows); err != nil {
			t.Fatalf("snapshot import_queue: %v", err)
		}
		var jobs int
		if err := h.db.QueryRow(`SELECT count(*) FROM sync_mux_jobs`).Scan(&jobs); err != nil {
			t.Fatalf("snapshot sync_mux_jobs: %v", err)
		}
		return fmt.Sprintf("%s|%d", queueRows, jobs)
	}

	before := snapshot()
	body := decodeWatchFiles(t, h.request(http.MethodGet, "/api/watch/files"))
	if len(body.Items) != 1 || body.Items[0].Candidate == nil {
		t.Fatalf("listing did not join the seeded row: %+v", body.Items)
	}
	if after := snapshot(); after != before {
		t.Fatalf("a GET changed the database: before %q, after %q", before, after)
	}
}
