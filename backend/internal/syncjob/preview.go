package syncjob

import (
	"context"
	"errors"
	"fmt"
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
	Delete(jobID int64) error
	State(jobID int64) preview.PreviewState
	Manifest(jobID int64, scene int) (*preview.Manifest, error)
	Open(jobID int64, scene int, name string) (*os.File, string, time.Time, error)
}

// previewFailure is an optional extension: a manager that can name why the last
// generation failed, so the manifest route can report the recorded sentence.
type previewFailure interface {
	Failure(jobID int64) string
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
// 409 so a stale page cannot resurrect a job that has moved on.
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

	switch state := s.previewer.State(id); state {
	case preview.StateReady:
		manifest, err := s.previewer.Manifest(id, scene)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				writeError(w, http.StatusNotFound, "preview scene not found")
				return
			}
			writeError(w, http.StatusInternalServerError, "could not read the preview manifest")
			return
		}
		writeJSON(w, http.StatusOK, manifest)
	case preview.StateNone:
		s.previewer.Ensure(r.Context(), id)
		writeJSON(w, http.StatusAccepted, map[string]string{"state": string(preview.StateGenerating)})
	case preview.StateGenerating:
		writeJSON(w, http.StatusAccepted, map[string]string{"state": string(preview.StateGenerating)})
	case preview.StateFailed:
		sentence := "preview generation failed"
		if reporter, ok := s.previewer.(previewFailure); ok {
			if recorded := strings.TrimSpace(reporter.Failure(id)); recorded != "" {
				sentence = recorded
			}
		}
		writeError(w, http.StatusConflict, sentence)
	default:
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("unknown preview state %q", state))
	}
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
