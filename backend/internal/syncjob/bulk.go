package syncjob

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/Subject412/dubarr/backend/internal/store"
)

// The per-row outcome vocabulary of the bulk mux routes. A refusal is a skip
// carrying the single row's sentence; only an unexpected fault is failed.
const (
	bulkApplied = "applied"
	bulkSkipped = "skipped"
	bulkFailed  = "failed"
)

// maxBulkBody bounds a bulk request body. It is transport hygiene, not a row
// cap: there is no limit on how many jobs one request may name.
const maxBulkBody = 8 << 20

// bulkResult is one row's outcome. The queue package defines the same shape
// locally: there is no shared transport package, and six duplicated fields are
// cheaper than one.
type bulkResult struct {
	ID      int64  `json:"id"`
	Outcome string `json:"outcome"`
	Status  string `json:"status,omitempty"`
	Reason  string `json:"reason,omitempty"`
	Code    string `json:"code,omitempty"`
}

type bulkResponse struct {
	Results []bulkResult `json:"results"`
}

// bulkIDsRequest is the id envelope all three mux bulk routes share.
type bulkIDsRequest struct {
	IDs []int64 `json:"ids"`
}

// syncJobRefusal is a refused mux action: the operator sentence plus the HTTP
// status the single-row route answers. The extracted requestMuxOne and
// cancelOne return it so the bulk loop can report exactly the same sentence.
type syncJobRefusal struct {
	status  int
	message string
}

func (e *syncJobRefusal) Error() string { return e.message }

func syncJobRefusedf(status int, format string, args ...any) error {
	return &syncJobRefusal{status: status, message: fmt.Sprintf(format, args...)}
}

// writeSyncJobRefusal answers a typed refusal with its own status and sentence;
// every other error is the action's generic 500.
func writeSyncJobRefusal(w http.ResponseWriter, err error, fallback string) {
	if errors.Is(err, errReadSyncJob) {
		writeError(w, http.StatusInternalServerError, errReadSyncJob.Error())
		return
	}
	var refusal *syncJobRefusal
	if errors.As(err, &refusal) {
		writeError(w, refusal.status, refusal.message)
		return
	}
	writeError(w, http.StatusInternalServerError, fallback)
}

// syncJobSkipSentence reports the single row's sentence for a refused action.
func syncJobSkipSentence(err error) (string, bool) {
	var refusal *syncJobRefusal
	if errors.As(err, &refusal) {
		return refusal.message, true
	}
	return "", false
}

// decodeBulkBody bounds the body and decodes the envelope.
func decodeBulkBody(w http.ResponseWriter, r *http.Request, out any) error {
	if r.Body == nil {
		return errors.New("syncjob: bulk body is missing")
	}
	return json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBulkBody)).Decode(out)
}

// decodeBulkIDs decodes and validates the shared id envelope. It answers the
// envelope errors itself (400) and reports whether the caller should continue.
func decodeBulkIDs(w http.ResponseWriter, r *http.Request, emptyMessage string) ([]int64, bool) {
	var req bulkIDsRequest
	if err := decodeBulkBody(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return nil, false
	}
	if len(req.IDs) == 0 {
		writeError(w, http.StatusBadRequest, emptyMessage)
		return nil, false
	}
	for _, id := range req.IDs {
		if id <= 0 {
			writeError(w, http.StatusBadRequest, "invalid sync job id")
			return nil, false
		}
	}
	return dedupeIDs(req.IDs), true
}

// dedupeIDs returns ids in request order with later duplicates dropped: a
// duplicate is a stale selection, not a row error, and gets one outcome.
func dedupeIDs(ids []int64) []int64 {
	seen := make(map[int64]struct{}, len(ids))
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

// bulkRowResult classifies one row. A typed refusal is a skip with the single
// route's sentence; anything else is a real fault, logged and reported as
// failed with the action's generic 500 sentence.
func bulkRowResult(id int64, status store.SyncJobStatus, err error, action string,
	skip func(error) (string, bool), generic string) bulkResult {
	if err == nil {
		return bulkResult{ID: id, Outcome: bulkApplied, Status: string(status)}
	}
	if sentence, ok := skip(err); ok {
		return bulkResult{ID: id, Outcome: bulkSkipped, Status: string(status), Reason: sentence}
	}
	slog.Default().Warn("syncjob bulk action: row failed",
		"component", "syncjob", "action", action, "job_id", id, "error", err)
	return bulkResult{ID: id, Outcome: bulkFailed, Status: string(status), Reason: generic}
}

// handleBulkRequestMux answers POST /api/sync/jobs/bulk/mux: the worker check
// runs once for the envelope, and every row then takes the single route's
// prechecks. A started row keeps its startable status (the marker is the
// request) and the durable marker shows on the next queue read.
func (s *Service) handleBulkRequestMux(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.DB == nil {
		writeError(w, http.StatusServiceUnavailable, "sync job store is not configured")
		return
	}
	ids, ok := decodeBulkIDs(w, r, "select at least one sync job")
	if !ok {
		return
	}
	// The worker consumes the marker; without it no row could ever start, so
	// the whole envelope is a 503 and no marker is written.
	if !s.muxWorkerPresentNow() {
		writeError(w, http.StatusServiceUnavailable, "the sync worker is not running")
		return
	}
	results := make([]bulkResult, 0, len(ids))
	for _, id := range ids {
		status, err := s.requestMuxOne(r.Context(), id)
		results = append(results, bulkRowResult(id, status, err, "mux",
			syncJobSkipSentence, "could not request the mux"))
	}
	writeJSON(w, http.StatusOK, bulkResponse{Results: results})
}

// handleBulkDismiss answers POST /api/sync/jobs/bulk/dismiss: only a failed,
// undismissed job is written, and its terminal status and recorded error stay
// untouched, as the single route does.
func (s *Service) handleBulkDismiss(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.DB == nil {
		writeError(w, http.StatusServiceUnavailable, "sync job store is not configured")
		return
	}
	ids, ok := decodeBulkIDs(w, r, "select at least one sync job")
	if !ok {
		return
	}
	results := make([]bulkResult, 0, len(ids))
	for _, id := range ids {
		err := s.store.DismissFailedSyncJob(r.Context(), id)
		status := store.SyncJobFailed
		switch {
		case err == nil:
		case errors.Is(err, store.ErrSyncJobState):
			results = append(results, bulkResult{
				ID: id, Outcome: bulkSkipped,
				Reason: "only a failed sync job can be dismissed",
			})
			continue
		case errors.Is(err, store.ErrSyncJobNotFound):
			results = append(results, bulkResult{
				ID: id, Outcome: bulkSkipped,
				Reason: "sync job not found",
			})
			continue
		default:
			status = ""
		}
		results = append(results, bulkRowResult(id, status, err, "dismiss",
			syncJobSkipSentence, "could not dismiss the sync job"))
	}
	writeJSON(w, http.StatusOK, bulkResponse{Results: results})
}

// handleBulkCancel answers POST /api/sync/jobs/bulk/cancel: every row takes the
// single route's precheck, and a cancelled row drops its disposable preview
// samples exactly as the single route does.
func (s *Service) handleBulkCancel(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.DB == nil {
		writeError(w, http.StatusServiceUnavailable, "sync job store is not configured")
		return
	}
	ids, ok := decodeBulkIDs(w, r, "select at least one sync job")
	if !ok {
		return
	}
	results := make([]bulkResult, 0, len(ids))
	for _, id := range ids {
		status, err := s.cancelOne(r.Context(), id)
		results = append(results, bulkRowResult(id, status, err, "cancel",
			syncJobSkipSentence, "could not cancel the sync job"))
	}
	writeJSON(w, http.StatusOK, bulkResponse{Results: results})
}
