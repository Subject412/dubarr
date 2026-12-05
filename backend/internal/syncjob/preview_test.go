package syncjob

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Subject412/dubarr/backend/internal/preview"
	"github.com/Subject412/dubarr/backend/internal/store"
)

// previewTestStore satisfies preview.Store for a Manager that only ever calls
// Open in these tests; no generation runs.
type previewTestStore struct{}

func (previewTestStore) SyncJobByID(context.Context, int64) (store.SyncJobRecord, bool, error) {
	return store.SyncJobRecord{}, false, nil
}

func (previewTestStore) VaultTrackByID(context.Context, int64) (store.VaultTrackRecord, bool, error) {
	return store.VaultTrackRecord{}, false, nil
}

func (previewTestStore) VaultSetByID(context.Context, int64) (store.VaultSetRecord, bool, error) {
	return store.VaultSetRecord{}, false, nil
}

func (previewTestStore) SiblingVaultTracks(context.Context, int64, int64) ([]store.VaultTrackRecord, error) {
	return nil, nil
}

func (previewTestStore) LibraryCacheJobTargetByID(context.Context, int64) (store.LibraryCacheJobTarget, bool, error) {
	return store.LibraryCacheJobTarget{}, false, nil
}

// fakePreviewer drives the route state while delegating Open to the real
// manager, so path confinement is exercised rather than reimplemented.
type fakePreviewer struct {
	manager     *preview.Manager
	state       preview.PreviewState
	manifest    *preview.Manifest
	failure     string
	ensureCalls []int64

	mu          sync.Mutex
	deleteCalls []int64
	deleted     chan int64
}

func (f *fakePreviewer) Ensure(_ context.Context, jobID int64) {
	f.ensureCalls = append(f.ensureCalls, jobID)
}

// Delete is called off the HTTP path, so the channel is how a test waits for it
// and the mutex keeps the recorded calls race-free.
func (f *fakePreviewer) Delete(jobID int64) error {
	f.mu.Lock()
	f.deleteCalls = append(f.deleteCalls, jobID)
	f.mu.Unlock()
	if f.deleted != nil {
		select {
		case f.deleted <- jobID:
		default:
		}
	}
	return nil
}

func (f *fakePreviewer) waitDeleted(t *testing.T) int64 {
	t.Helper()
	select {
	case id := <-f.deleted:
		return id
	case <-time.After(5 * time.Second):
		t.Fatal("preview Delete was not called")
		return 0
	}
}

func (f *fakePreviewer) State(int64) preview.PreviewState { return f.state }

func (f *fakePreviewer) Manifest(jobID int64, scene int) (*preview.Manifest, error) {
	if f.manifest == nil {
		return nil, fmt.Errorf("%w: job %d scene %d", fs.ErrNotExist, jobID, scene)
	}
	return f.manifest, nil
}

func (f *fakePreviewer) Open(jobID int64, scene int, name string) (*os.File, string, time.Time, error) {
	return f.manager.Open(jobID, scene, name)
}

func (f *fakePreviewer) Failure(int64) string { return f.failure }

type previewFixture struct {
	*queueFixture
	previewer *fakePreviewer
	mux       *http.ServeMux
	svc       *Service
	cacheDir  string
}

func newPreviewFixture(t *testing.T) *previewFixture {
	t.Helper()
	q := newQueueFixture(t)
	cacheDir := t.TempDir()
	manager, err := preview.New(preview.Dependencies{CacheDir: cacheDir, Store: previewTestStore{}})
	if err != nil {
		t.Fatalf("preview.New: %v", err)
	}
	pv := &fakePreviewer{manager: manager, state: preview.StateNone}
	mux := http.NewServeMux()
	svc := RegisterRoutes(mux, Dependencies{
		DB:               q.db.DB,
		Settings:         q.settings,
		MuxWorkerPresent: q.presence,
		RequireAdmin:     func(h http.Handler) http.Handler { return h },
		WorkDir:          q.workDir,
		Previewer:        pv,
	})
	return &previewFixture{queueFixture: q, previewer: pv, mux: mux, svc: svc, cacheDir: cacheDir}
}

func (f *previewFixture) writeSample(t *testing.T, jobID int64, scene int, name string, body []byte) {
	t.Helper()
	dir := filepath.Join(f.cacheDir, strconv.FormatInt(jobID, 10), "scene"+strconv.Itoa(scene))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir scene: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), body, 0o600); err != nil {
		t.Fatalf("write sample %q: %v", name, err)
	}
}

func previewGet(t *testing.T, mux *http.ServeMux, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

// TestPreviewManifestFollowsTheCacheState pins the 200/202/409 contract and
// that Ensure is only asked for when there is nothing in the cache.
func TestPreviewManifestFollowsTheCacheState(t *testing.T) {
	f := newPreviewFixture(t)
	review := f.seed(t, store.SyncJobNeedsReview)
	manifest := &preview.Manifest{SchemaVersion: preview.SchemaVersion, JobID: review, Scene: 0}
	f.previewer.manifest = manifest

	f.previewer.state = preview.StateReady
	rec := previewGet(t, f.mux, fmt.Sprintf("/api/sync/jobs/%d/preview?scene=0", review))
	if rec.Code != http.StatusOK {
		t.Fatalf("ready preview = %d, body %s, want 200", rec.Code, rec.Body.String())
	}
	var got preview.Manifest
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	if got.JobID != review || got.SchemaVersion != preview.SchemaVersion {
		t.Errorf("manifest = %+v, want the cached scene", got)
	}
	if len(f.previewer.ensureCalls) != 0 {
		t.Errorf("ready preview called Ensure %v", f.previewer.ensureCalls)
	}

	empty := f.seed(t, store.SyncJobNeedsReview)
	f.previewer.state = preview.StateNone
	rec = previewGet(t, f.mux, fmt.Sprintf("/api/sync/jobs/%d/preview", empty))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("none preview = %d, want 202", rec.Code)
	}
	if body := strings.TrimSpace(rec.Body.String()); body != `{"state":"generating"}` {
		t.Errorf("none preview body = %s, want the generating state", body)
	}
	if len(f.previewer.ensureCalls) != 1 || f.previewer.ensureCalls[0] != empty {
		t.Errorf("Ensure calls = %v, want [%d]", f.previewer.ensureCalls, empty)
	}

	generating := f.seed(t, store.SyncJobNeedsReview)
	f.previewer.state = preview.StateGenerating
	rec = previewGet(t, f.mux, fmt.Sprintf("/api/sync/jobs/%d/preview", generating))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("generating preview = %d, want 202", rec.Code)
	}
	if len(f.previewer.ensureCalls) != 1 {
		t.Errorf("generating preview queued another Ensure: %v", f.previewer.ensureCalls)
	}

	f.previewer.state = preview.StateFailed
	f.previewer.failure = "ffmpeg: encoder missing"
	rec = previewGet(t, f.mux, fmt.Sprintf("/api/sync/jobs/%d/preview", review))
	if rec.Code != http.StatusConflict {
		t.Fatalf("failed preview = %d, want 409", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "encoder missing") {
		t.Errorf("failed preview body = %s, want the recorded sentence", rec.Body.String())
	}

	queued := f.seed(t, store.SyncJobQueued)
	rec = previewGet(t, f.mux, fmt.Sprintf("/api/sync/jobs/%d/preview", queued))
	if rec.Code != http.StatusConflict {
		t.Errorf("preview of a queued job = %d, want 409", rec.Code)
	}

	rec = previewGet(t, f.mux, "/api/sync/jobs/999999/preview")
	if rec.Code != http.StatusNotFound {
		t.Errorf("preview of an unknown job = %d, want 404", rec.Code)
	}

	f.previewer.state = preview.StateReady
	f.previewer.manifest = nil
	rec = previewGet(t, f.mux, fmt.Sprintf("/api/sync/jobs/%d/preview?scene=3", review))
	if rec.Code != http.StatusNotFound {
		t.Errorf("preview of an ungenerated scene = %d, want 404", rec.Code)
	}
}

// TestPreviewMediaServesByteRanges pins http.ServeContent's contract: 206 with
// Content-Range and the exact bytes, the right MIME, no caching, and 416 on an
// unsatisfiable range.
func TestPreviewMediaServesByteRanges(t *testing.T) {
	f := newPreviewFixture(t)
	jobID := f.seed(t, store.SyncJobNeedsReview)
	body := make([]byte, 1000)
	for i := range body {
		body[i] = byte(i)
	}
	f.writeSample(t, jobID, 0, "video.mp4", body)
	f.writeSample(t, jobID, 0, "target-2.m4a", body)
	f.previewer.state = preview.StateReady

	req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/sync/jobs/%d/preview/0/video.mp4", jobID), nil)
	req.Header.Set("Range", "bytes=10-19")
	rec := httptest.NewRecorder()
	f.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusPartialContent {
		t.Fatalf("ranged media = %d, want 206", rec.Code)
	}
	if got := rec.Header().Get("Content-Range"); got != "bytes 10-19/1000" {
		t.Errorf("Content-Range = %q, want bytes 10-19/1000", got)
	}
	if got := rec.Header().Get("Content-Type"); got != "video/mp4" {
		t.Errorf("Content-Type = %q, want video/mp4", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "private, no-store" {
		t.Errorf("Cache-Control = %q, want private, no-store", got)
	}
	if want := body[10:20]; string(rec.Body.Bytes()) != string(want) {
		t.Errorf("ranged body = %v, want %v", rec.Body.Bytes(), want)
	}

	rec = previewGet(t, f.mux, fmt.Sprintf("/api/sync/jobs/%d/preview/0/target-2.m4a", jobID))
	if rec.Code != http.StatusOK {
		t.Fatalf("audio media = %d, want 200", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != "audio/mp4" {
		t.Errorf("audio Content-Type = %q, want audio/mp4", got)
	}

	req = httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/sync/jobs/%d/preview/0/video.mp4", jobID), nil)
	req.Header.Set("Range", "bytes=1000-2000")
	rec = httptest.NewRecorder()
	f.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestedRangeNotSatisfiable {
		t.Errorf("out-of-range request = %d, want 416", rec.Code)
	}
}

// TestPreviewMediaRefusesPathsOutsideTheScene calls the handler with path
// values a router would decode, so traversal is not laundered by path cleaning.
func TestPreviewMediaRefusesPathsOutsideTheScene(t *testing.T) {
	f := newPreviewFixture(t)
	jobID := f.seed(t, store.SyncJobNeedsReview)
	f.writeSample(t, jobID, 0, "video.mp4", []byte("video"))
	// A sibling at the cache root would be reachable if the scene dir were
	// not the confinement boundary.
	if err := os.WriteFile(filepath.Join(f.cacheDir, "secret.mp4"), []byte("secret"), 0o600); err != nil {
		t.Fatalf("write secret: %v", err)
	}
	f.previewer.state = preview.StateReady

	cases := []struct {
		label string
		scene string
		file  string
	}{
		{"parent traversal", "0", "../secret.mp4"},
		{"nested traversal", "0", "scene1/video.mp4"},
		{"absolute", "0", "/etc/passwd"},
		{"unknown name", "0", "target-0.txt"},
		{"unknown scene", "1", "video.mp4"},
		{"negative scene", "-1", "video.mp4"},
		{"non-numeric scene", "x", "video.mp4"},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, "/api/sync/jobs/preview", nil)
		req.SetPathValue("id", strconv.FormatInt(jobID, 10))
		req.SetPathValue("scene", tc.scene)
		req.SetPathValue("file", tc.file)
		rec := httptest.NewRecorder()
		f.svc.handlePreviewMedia(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s: media = %d, body %s, want 404", tc.label, rec.Code, rec.Body.String())
		}
	}

	queued := f.seed(t, store.SyncJobQueued)
	req := httptest.NewRequest(http.MethodGet, "/api/sync/jobs/preview", nil)
	req.SetPathValue("id", strconv.FormatInt(queued, 10))
	req.SetPathValue("scene", "0")
	req.SetPathValue("file", "video.mp4")
	rec := httptest.NewRecorder()
	f.svc.handlePreviewMedia(rec, req)
	if rec.Code != http.StatusConflict {
		t.Errorf("media of a queued job = %d, want 409", rec.Code)
	}
}

// TestPreviewRoutesNeedAPreviewer is the un-wired composition root: both
// routes answer 503 rather than dereferencing a nil manager.
func TestPreviewRoutesNeedAPreviewer(t *testing.T) {
	f := newFixture(t)
	for _, path := range []string{
		"/api/sync/jobs/1/preview",
		"/api/sync/jobs/1/preview/0/video.mp4",
	} {
		rec := previewGet(t, f.mux, path)
		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("GET %s without a previewer = %d, want 503", path, rec.Code)
		}
	}
}

// TestQueueCarriesPreviewStateForReviewRows pins the poll field: only a review
// row reports a cache state, and an un-wired manager reports "none".
func TestQueueCarriesPreviewStateForReviewRows(t *testing.T) {
	f := newPreviewFixture(t)
	review := f.seed(t, store.SyncJobNeedsReview)
	queued := f.seed(t, store.SyncJobQueued)
	f.previewer.state = preview.StateReady

	payload := getQueue(t, f.mux)
	byID := map[int64]string{}
	for _, item := range payload.Items {
		byID[item.ID] = item.PreviewState
	}
	if got := byID[review]; got != string(preview.StateReady) {
		t.Errorf("review preview_state = %q, want ready", got)
	}
	if got := byID[queued]; got != "" {
		t.Errorf("queued preview_state = %q, want empty", got)
	}

	unwired := newQueueFixture(t)
	reviewOnly := unwired.seed(t, store.SyncJobNeedsReview)
	payload = getQueue(t, unwired.mux)
	for _, item := range payload.Items {
		if item.ID == reviewOnly && item.PreviewState != string(preview.StateNone) {
			t.Errorf("preview_state without a previewer = %q, want none", item.PreviewState)
		}
	}
}
