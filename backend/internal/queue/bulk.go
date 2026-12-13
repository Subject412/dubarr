package queue

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/Subject412/dubarr/backend/internal/store"
)

// maxBulkBody bounds a bulk request body. It is transport hygiene only: there
// is no row-count cap, so an 8 MiB envelope can carry thousands of ids.
const maxBulkBody = 8 << 20

// The per-row outcome vocabulary. The UI renders these three words; a refusal
// is never reported as a generic failure.
const (
	bulkApplied = "applied"
	bulkSkipped = "skipped"
	bulkFailed  = "failed"
)

// bulkResult is one row's outcome. Both feature packages define this shape
// locally (there is no shared transport package); status is the row's current
// or new lifecycle status when known, reason is the operator sentence the
// single row would have answered, verbatim.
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

// bulkIDsRequest is the shared envelope of the immediate donor transitions.
type bulkIDsRequest struct {
	IDs []int64 `json:"ids"`
}

// bulkApproveRow is one approval in a bulk request. There is no per-row
// library_cache_id: bulk approve never creates a match, so a row without one
// skips with the single route's sentence.
type bulkApproveRow struct {
	ID     int64          `json:"id"`
	Tracks []approveTrack `json:"tracks"`
}

type bulkApproveRequest struct {
	Rows                 []bulkApproveRow `json:"rows"`
	ForceIgnoreTagFilter bool             `json:"force_ignore_tag_filter"`
}

// decodeBulkBody bounds the body and decodes the envelope. A malformed body is
// the caller's 400; it never becomes a per-row outcome.
func decodeBulkBody(w http.ResponseWriter, r *http.Request, out any) error {
	if r.Body == nil {
		return errors.New("queue: bulk body is missing")
	}
	return json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBulkBody)).Decode(out)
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
			writeError(w, http.StatusBadRequest, "invalid queue id")
			return nil, false
		}
	}
	return dedupeIDs(req.IDs), true
}

// bulkRowResult classifies one row's error into the shared envelope. A typed
// refusal or store sentinel is a skip with the single route's sentence; an
// unexpected fault is logged and reported as failed with the action's generic
// 500 sentence.
func bulkRowResult(id int64, status store.ImportStatus, err error, action string,
	skip func(error) (string, bool), generic string) bulkResult {
	if err == nil {
		return bulkResult{ID: id, Outcome: bulkApplied, Status: string(status)}
	}
	if sentence, ok := skip(err); ok {
		return bulkResult{ID: id, Outcome: bulkSkipped, Status: string(status), Reason: sentence}
	}
	slog.Default().Warn("queue bulk action: row failed",
		"component", "queue", "action", action, "queue_id", id, "error", err)
	return bulkResult{ID: id, Outcome: bulkFailed, Status: string(status), Reason: generic}
}

// queueSkipSentence reports the sentence a skipped transition row reads. It
// covers both the typed refusals requeueOne returns and the store sentinels
// shared with the single routes.
func queueSkipSentence(err error) (string, bool) {
	var refusal *importRefusal
	if errors.As(err, &refusal) {
		return refusal.message, true
	}
	if _, sentence, ok := queueMutationRefusal(err); ok {
		return sentence, true
	}
	return "", false
}

// approveSkipSentence is queueSkipSentence plus approveCandidate's typed
// refusals, whose message is already the operator sentence.
func approveSkipSentence(err error) (string, bool) {
	if _, sentence, ok := approveRefusalHTTP(err); ok {
		return sentence, true
	}
	return queueSkipSentence(err)
}

// handleBulkApprove answers POST /api/queue/bulk/approve: one outcome per
// requested row, in request order, after deduplicating the ids. The envelope
// checks (body, empty rows, a non-positive id, the force override) run before
// any row, with the single handler's precedence. Processing is sequential:
// approveCandidate already serialises on approveMu, so parallelising would only
// queue on that mutex.
func (s *Service) handleBulkApprove(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.DB == nil {
		writeError(w, http.StatusServiceUnavailable, "queue store is not configured")
		return
	}
	var req bulkApproveRequest
	if err := decodeBulkBody(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	// The flag requests the escape hatch; it does not grant it. Refuse the
	// whole envelope before any row, exactly as the single handler does.
	if req.ForceIgnoreTagFilter && !s.forceTagOverrideAllowed(r.Context()) {
		writeError(w, http.StatusConflict, "force override disabled")
		return
	}
	if len(req.Rows) == 0 {
		writeError(w, http.StatusBadRequest, "select at least one queue item")
		return
	}
	for _, row := range req.Rows {
		if row.ID <= 0 {
			writeError(w, http.StatusBadRequest, "invalid queue id")
			return
		}
	}
	// Deduplicate in request order; the first row for an id is the one the
	// operator's selection meant.
	seen := make(map[int64]struct{}, len(req.Rows))
	results := make([]bulkResult, 0, len(req.Rows))
	for _, row := range req.Rows {
		if _, dup := seen[row.ID]; dup {
			continue
		}
		seen[row.ID] = struct{}{}
		if len(row.Tracks) == 0 {
			results = append(results, bulkResult{
				ID:      row.ID,
				Outcome: bulkSkipped,
				Reason:  "select at least one donor track",
			})
			continue
		}
		status, err := s.approveOne(r.Context(), row.ID, approveRequest{
			Tracks:               row.Tracks,
			ForceIgnoreTagFilter: req.ForceIgnoreTagFilter,
		})
		results = append(results, bulkRowResult(row.ID, status, err, "approve",
			approveSkipSentence, "could not update the queue item"))
	}
	writeJSON(w, http.StatusOK, bulkResponse{Results: results})
}

// handleBulkReject answers POST /api/queue/bulk/reject: each pending row goes
// to ignored and any job its approval already bred is cancelled by origin, the
// same log-only cleanup the single route performs.
func (s *Service) handleBulkReject(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.DB == nil {
		writeError(w, http.StatusServiceUnavailable, "queue store is not configured")
		return
	}
	ids, ok := decodeBulkIDs(w, r, "select at least one queue item")
	if !ok {
		return
	}
	results := make([]bulkResult, 0, len(ids))
	for _, id := range ids {
		err := s.store.RejectImportCandidate(r.Context(), id)
		if err == nil {
			if _, cerr := s.store.CancelSyncJobsByOrigin(r.Context(), id, store.CancelReasonRejection); cerr != nil {
				slog.Default().Warn("queue bulk reject: cancel sync jobs by origin",
					"component", "queue", "queue_id", id, "error", cerr)
			}
		}
		status := store.ImportIgnored
		if err != nil {
			status = ""
		}
		results = append(results, bulkRowResult(id, status, err, "reject",
			queueSkipSentence, "could not update the queue item"))
	}
	writeJSON(w, http.StatusOK, bulkResponse{Results: results})
}

// handleBulkRequeue answers POST /api/queue/bulk/requeue: Requeue and Restore
// stay one action, exactly as the row menu offers them. A pending row is an
// idempotent applied (no write); ignored restores; extracting requeues;
// completed and failed skip with the single route's sentence.
func (s *Service) handleBulkRequeue(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.DB == nil {
		writeError(w, http.StatusServiceUnavailable, "queue store is not configured")
		return
	}
	ids, ok := decodeBulkIDs(w, r, "select at least one queue item")
	if !ok {
		return
	}
	results := make([]bulkResult, 0, len(ids))
	for _, id := range ids {
		status, err := s.requeueOne(r.Context(), id)
		results = append(results, bulkRowResult(id, status, err, "requeue",
			queueSkipSentence, "could not update the queue item"))
	}
	writeJSON(w, http.StatusOK, bulkResponse{Results: results})
}

// handleBulkDismiss answers POST /api/queue/bulk/dismiss: only a failed,
// undismissed row is written, and the failed status and recorded error stay
// untouched, as the single route does.
func (s *Service) handleBulkDismiss(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.DB == nil {
		writeError(w, http.StatusServiceUnavailable, "queue store is not configured")
		return
	}
	ids, ok := decodeBulkIDs(w, r, "select at least one queue item")
	if !ok {
		return
	}
	skip := func(err error) (string, bool) {
		if errors.Is(err, store.ErrImportCandidateState) {
			// The shared mapper's state sentence names the approve move; a
			// dismissal conflict is a row that is not failed, or already
			// acknowledged.
			return "only a failed queue item can be dismissed", true
		}
		return queueSkipSentence(err)
	}
	results := make([]bulkResult, 0, len(ids))
	for _, id := range ids {
		err := s.store.DismissFailedImportCandidate(r.Context(), id)
		status := store.ImportFailed
		if err != nil {
			status = ""
		}
		results = append(results, bulkRowResult(id, status, err, "dismiss",
			skip, "could not update the queue item"))
	}
	writeJSON(w, http.StatusOK, bulkResponse{Results: results})
}
