package syncjob

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Subject412/dubarr/backend/internal/preview"
	"github.com/Subject412/dubarr/backend/internal/store"
)

// Previewer is the disposable sync-bench sample cache the review row streams
// from (ADR-0030). The preview package's Manager satisfies it; a nil dependency
// disables the routes with a 503 and reports preview_state "none".
type Previewer interface {
	Ensure(ctx context.Context, jobID int64)
	EnsureScene(ctx context.Context, jobID int64, scene int)
	Delete(jobID int64) error
	State(jobID int64) preview.PreviewState
	SceneState(jobID int64, scene int) preview.PreviewState
	Manifest(jobID int64, scene int) (*preview.Manifest, error)
	Open(jobID int64, scene int, name string) (*os.File, string, time.Time, error)
}

// previewFailure is an optional extension: a manager that can name why one
// scene's last generation failed, so the manifest route can report the sentence.
type previewFailure interface {
	SceneFailure(jobID int64, scene int) string
}

// previewState is the cache-derived state a queue row polls. It is "none" when
// no manager is wired, never an empty string.
func (s *Service) previewState(jobID int64) string {
	if s.previewer == nil {
		return string(preview.StateNone)
	}
	return string(s.previewer.State(jobID))
}

// dropPreview deletes a job's disposable samples in the background once it has
// left review (ADR-0030). Neither the HTTP response nor the worker drain may
// wait on the disk; Delete is idempotent and the sweep catches a missed delete.
func (s *Service) dropPreview(jobID int64) {
	if s.previewer == nil {
		return
	}
	previewer := s.previewer
	go func() {
		if err := previewer.Delete(jobID); err != nil && s.logger != nil {
			s.logger.Warn(fmt.Sprintf("syncjob: job %d preview cleanup: %v", jobID, err))
		}
	}()
}

// handlePreview serves one scene's manifest, starting a generation when the
// cache is empty. Only a job in review owns samples; every other status is a
// 409 so a stale page cannot resurrect a job that has moved on. Without a
// ?scene query it serves scene 0, the default sample; the bench always passes
// the scene it is playing.
func (s *Service) handlePreview(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.DB == nil {
		writeError(w, http.StatusServiceUnavailable, "sync job store is not configured")
		return
	}
	if s.previewer == nil {
		writeError(w, http.StatusServiceUnavailable, "preview samples are not configured")
		return
	}
	id, ok := syncJobID(w, r)
	if !ok {
		return
	}
	rec, found, err := s.store.SyncJobByID(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read the sync job")
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "sync job not found")
		return
	}
	if rec.Status != store.SyncJobNeedsReview {
		writeError(w, http.StatusConflict, "only a job in review has preview samples")
		return
	}
	scene := 0
	if raw := strings.TrimSpace(r.URL.Query().Get("scene")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, "invalid preview scene")
			return
		}
		scene = n
	}

	// A named scene is only addressable once the ranking that lists it is
	// published. Scene 0 always is: a request without ?scene still serves the
	// default sample, which is also how a crash-recovery page asks for it.
	if scene > 0 {
		first, err := s.previewer.Manifest(id, 0)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				writeError(w, http.StatusNotFound, "preview scene not found")
				return
			}
			writeError(w, http.StatusInternalServerError, "could not read the preview manifest")
			return
		}
		if scene >= len(first.Scenes) {
			writeError(w, http.StatusNotFound, "preview scene not found")
			return
		}
	}

	// A published scene is served even while another scene encodes: every scene
	// has its own manifest, so a scene-1 lock never hides scene 0.
	if manifest, err := s.previewer.Manifest(id, scene); err == nil {
		writeJSON(w, http.StatusOK, manifest)
		return
	} else if !errors.Is(err, fs.ErrNotExist) {
		writeError(w, http.StatusInternalServerError, "could not read the preview manifest")
		return
	}

	switch state := s.previewer.SceneState(id, scene); state {
	case preview.StateFailed:
		sentence := "preview generation failed"
		if reporter, ok := s.previewer.(previewFailure); ok {
			if recorded := strings.TrimSpace(reporter.SceneFailure(id, scene)); recorded != "" {
				sentence = recorded
			}
		}
		writeError(w, http.StatusConflict, sentence)
	case preview.StateGenerating:
		// Queued or encoding: the bench polls again.
		writeJSON(w, http.StatusAccepted, map[string]string{"state": string(preview.StateGenerating)})
	case preview.StateNone, preview.StateReady:
		// Nothing on disk for this scene yet: queue the one the bench asked
		// for. Scene 0 stays on Ensure, the worker's crash-recovery entry.
		if scene == 0 {
			s.previewer.Ensure(r.Context(), id)
		} else {
			s.previewer.EnsureScene(r.Context(), id, scene)
		}
		writeJSON(w, http.StatusAccepted, map[string]string{"state": string(preview.StateGenerating)})
	default:
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("unknown preview state %q", state))
	}
}

// sceneRequest is the POST /api/sync/jobs/{id}/preview/scene body.
type sceneRequest struct {
	Index *int `json:"index"`
}

// handlePreviewScene regenerates one candidate window of a job in review. The
// index is bounded by the published scene list, so a stale bench cannot start an
// encode for a window this job never offered; the work is queued on the same
// single generation worker as the default scene and answers before it runs. A
// scene that is already published is an idempotent no-op: EnsureScene skips it
// and the route still answers 202, so the bench can re-ask for a window it
// already has.
func (s *Service) handlePreviewScene(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.DB == nil {
		writeError(w, http.StatusServiceUnavailable, "sync job store is not configured")
		return
	}
	if s.previewer == nil {
		writeError(w, http.StatusServiceUnavailable, "preview samples are not configured")
		return
	}
	id, ok := syncJobID(w, r)
	if !ok {
		return
	}
	var req sceneRequest
	if r.Body == nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Index == nil || *req.Index < 0 {
		writeError(w, http.StatusBadRequest, "invalid preview scene")
		return
	}
	scene := *req.Index

	rec, found, err := s.store.SyncJobByID(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read the sync job")
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "sync job not found")
		return
	}
	if rec.Status != store.SyncJobNeedsReview {
		writeError(w, http.StatusConflict, "only a job in review has preview samples")
		return
	}
	manifest, err := s.previewer.Manifest(id, 0)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			writeError(w, http.StatusNotFound, "preview scene not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "could not read the preview manifest")
		return
	}
	if scene >= len(manifest.Scenes) {
		writeError(w, http.StatusNotFound, "preview scene not found")
		return
	}
	s.previewer.EnsureScene(r.Context(), id, scene)
	writeJSON(w, http.StatusAccepted, map[string]any{
		"state": string(preview.StateGenerating),
		"scene": scene,
	})
}

// handlePreviewMedia streams one sample file. http.ServeContent owns HEAD,
// Range, If-Range, 206 and 416; the manager owns confinement and MIME.
func (s *Service) handlePreviewMedia(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.DB == nil {
		writeError(w, http.StatusServiceUnavailable, "sync job store is not configured")
		return
	}
	if s.previewer == nil {
		writeError(w, http.StatusServiceUnavailable, "preview samples are not configured")
		return
	}
	id, ok := syncJobID(w, r)
	if !ok {
		return
	}
	rec, found, err := s.store.SyncJobByID(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read the sync job")
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "sync job not found")
		return
	}
	if rec.Status != store.SyncJobNeedsReview {
		writeError(w, http.StatusConflict, "only a job in review has preview samples")
		return
	}
	scene, err := strconv.Atoi(r.PathValue("scene"))
	if err != nil || scene < 0 {
		writeError(w, http.StatusNotFound, "preview sample not found")
		return
	}
	name := r.PathValue("file")
	f, mime, modTime, err := s.previewer.Open(id, scene, name)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			writeError(w, http.StatusNotFound, "preview sample not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "could not open the preview sample")
		return
	}
	defer func() { _ = f.Close() }()

	w.Header().Set("Content-Type", mime)
	w.Header().Set("Cache-Control", "private, no-store")
	http.ServeContent(w, r, name, modTime, f)
}
