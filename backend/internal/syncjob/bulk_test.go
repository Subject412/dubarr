package syncjob

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Subject412/dubarr/backend/internal/store"
)

// postBulk posts a bulk body and decodes the shared envelope.
func postBulk(t *testing.T, f *fixture, path, body string) bulkResponse {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	f.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("%s = %d: %s", path, rec.Code, rec.Body.String())
	}
	var response bulkResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode bulk response: %v (%s)", err, rec.Body.String())
	}
	return response
}

// bulkResultMap indexes the envelope by id for order-independent assertions.
func bulkResultMap(results []bulkResult) map[int64]bulkResult {
	byID := make(map[int64]bulkResult, len(results))
	for _, result := range results {
		byID[result.ID] = result
	}
	return byID
}

// jobRecord reads one job back from the store.
func jobRecord(t *testing.T, f *fixture, id int64) store.SyncJobRecord {
	t.Helper()
	rec, found, err := f.db.SyncJobByID(context.Background(), id)
	if err != nil || !found {
		t.Fatalf("SyncJobByID(%d) = found %v err %v", id, found, err)
	}
	return rec
}

// muxRequested reads the durable start marker the bulk route writes.
func muxRequested(t *testing.T, f *fixture, id int64) bool {
	t.Helper()
	var requested int
	if err := f.db.DB.QueryRow(
		`SELECT mux_requested_at IS NOT NULL FROM sync_mux_jobs WHERE id = ?`, id).Scan(&requested); err != nil {
		t.Fatalf("read mux marker for job %d: %v", id, err)
	}
	return requested != 0
}

// TestBulkMuxStartsEachJobAndSkipsManualReady is #537's mux acceptance path: a
// queued job and an automatic ready job get the marker, a manual Studio ready
// job is skipped with the single route's sentence, and an unknown id skips
// without stopping the batch. A duplicate id is deduplicated.
func TestBulkMuxStartsEachJobAndSkipsManualReady(t *testing.T) {
	q := newQueueFixture(t)
	q.wireWorker(t)
	queued := q.seed(t, store.SyncJobQueued)
	automaticReady := q.seedAutomatic(t, store.SyncJobReadyForReview)
	manualReady := q.seed(t, store.SyncJobReadyForReview)

	body := fmt.Sprintf(`{"ids":[%d,%d,%d,4242,%d]}`, queued, automaticReady, manualReady, queued)
	response := postBulk(t, q.fixture, "/api/sync/jobs/bulk/mux", body)
	if len(response.Results) != 4 {
		t.Fatalf("results = %+v, want one per unique id", response.Results)
	}
	byID := bulkResultMap(response.Results)
	if got := byID[queued]; got.Outcome != bulkApplied || got.Status != string(store.SyncJobQueued) {
		t.Errorf("queued job = %+v, want applied/queued", got)
	}
	if got := byID[automaticReady]; got.Outcome != bulkApplied || got.Status != string(store.SyncJobReadyForReview) {
		t.Errorf("automatic ready job = %+v, want applied/ready_for_review", got)
	}
	if got := byID[manualReady]; got.Outcome != bulkSkipped ||
		got.Reason != "this is a manual job: Publish it from the Studio instead" {
		t.Errorf("manual ready job = %+v, want the manual-job sentence", got)
	}
	if got := byID[4242]; got.Outcome != bulkSkipped || got.Reason != "sync job not found" {
		t.Errorf("unknown job = %+v, want skipped/not found", got)
	}

	if !muxRequested(t, q.fixture, queued) {
		t.Error("queued job has no mux_requested_at marker")
	}
	if !muxRequested(t, q.fixture, automaticReady) {
		t.Error("automatic ready job has no mux_requested_at marker")
	}
	if muxRequested(t, q.fixture, manualReady) {
		t.Error("manual ready job got a marker; Publish is its only admission")
	}
}

// TestBulkMuxRequiresWorker pins the envelope 503: without the worker no row is
// attempted and no marker is written.
func TestBulkMuxRequiresWorker(t *testing.T) {
	q := newQueueFixture(t)
	job := q.seed(t, store.SyncJobQueued)

	req := httptest.NewRequest(http.MethodPost, "/api/sync/jobs/bulk/mux",
		strings.NewReader(fmt.Sprintf(`{"ids":[%d]}`, job)))
	rec := httptest.NewRecorder()
	q.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("bulk mux without worker = %d %s, want 503", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), "the sync worker is not running") {
		t.Errorf("body = %q, want the worker sentence", rec.Body)
	}
	if muxRequested(t, q.fixture, job) {
		t.Error("a row was attempted without a worker")
	}
}

// TestBulkCancelAndDismissPerRow is the mux immediate transitions' matrix: the
// cancellable statuses move to cancelled, the rest skip with the single route's
// sentence, and dismissal writes only failed rows.
func TestBulkCancelAndDismissPerRow(t *testing.T) {
	q := newQueueFixture(t)

	queued := q.seed(t, store.SyncJobQueued)
	completed := q.seed(t, store.SyncJobCompleted)
	cancelBody := fmt.Sprintf(`{"ids":[%d,%d,4242]}`, queued, completed)
	cancel := postBulk(t, q.fixture, "/api/sync/jobs/bulk/cancel", cancelBody)
	cancelByID := bulkResultMap(cancel.Results)
	if got := cancelByID[queued]; got.Outcome != bulkApplied || got.Status != string(store.SyncJobCancelled) {
		t.Errorf("queued cancel = %+v, want applied/cancelled", got)
	}
	if got := cancelByID[completed]; got.Outcome != bulkSkipped ||
		got.Reason != "only a queued, held or needs-review job can be cancelled" {
		t.Errorf("completed cancel = %+v, want the cancel guard", got)
	}
	if got := cancelByID[4242]; got.Outcome != bulkSkipped || got.Reason != "sync job not found" {
		t.Errorf("unknown cancel = %+v, want skipped/not found", got)
	}
	if got := jobRecord(t, q.fixture, queued).Status; got != store.SyncJobCancelled {
		t.Errorf("cancelled job status = %q, want cancelled", got)
	}
	if got := jobRecord(t, q.fixture, queued).HeldReason; got != store.CancelReasonOperator {
		t.Errorf("cancelled job reason = %q, want %q", got, store.CancelReasonOperator)
	}

	failed := q.seed(t, store.SyncJobFailed)
	pending := q.seed(t, store.SyncJobQueued)
	dismissBody := fmt.Sprintf(`{"ids":[%d,%d,4242]}`, failed, pending)
	dismiss := postBulk(t, q.fixture, "/api/sync/jobs/bulk/dismiss", dismissBody)
	dismissByID := bulkResultMap(dismiss.Results)
	if got := dismissByID[failed]; got.Outcome != bulkApplied || got.Status != string(store.SyncJobFailed) {
		t.Errorf("failed dismiss = %+v, want applied/failed", got)
	}
	if got := dismissByID[pending]; got.Outcome != bulkSkipped ||
		got.Reason != "only a failed sync job can be dismissed" {
		t.Errorf("pending dismiss = %+v, want the dismiss guard", got)
	}
	if got := dismissByID[4242]; got.Outcome != bulkSkipped || got.Reason != "sync job not found" {
		t.Errorf("unknown dismiss = %+v, want skipped/not found", got)
	}

	// A second dismissal is the same refusal.
	again := postBulk(t, q.fixture, "/api/sync/jobs/bulk/dismiss", fmt.Sprintf(`{"ids":[%d]}`, failed))
	if got := again.Results[0]; got.Outcome != bulkSkipped ||
		got.Reason != "only a failed sync job can be dismissed" {
		t.Errorf("second dismiss = %+v, want the dismiss guard", got)
	}
}

// TestBulkSyncJobEnvelopeErrors pins the envelope refusals: an empty selection,
// a non-positive id and a malformed body answer 400 before any row.
func TestBulkSyncJobEnvelopeErrors(t *testing.T) {
	q := newQueueFixture(t)
	for _, tc := range []struct {
		name string
		path string
		body string
		want string
	}{
		{"empty mux ids", "/api/sync/jobs/bulk/mux", `{"ids":[]}`, "select at least one sync job"},
		{"empty cancel ids", "/api/sync/jobs/bulk/cancel", `{"ids":[]}`, "select at least one sync job"},
		{"non-positive id", "/api/sync/jobs/bulk/dismiss", `{"ids":[0]}`, "invalid sync job id"},
		{"malformed body", "/api/sync/jobs/bulk/cancel", `{`, "invalid request body"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			rec := httptest.NewRecorder()
			q.mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s = %d %s, want 400", tc.path, rec.Code, rec.Body)
			}
			if !strings.Contains(rec.Body.String(), tc.want) {
				t.Errorf("%s body = %q, want %q", tc.path, rec.Body, tc.want)
			}
		})
	}
}

// TestBulkMuxRoutesDoNotShadowSyncJobIDs pins ServeMux precedence: the literal
// /bulk/... segment is not parsed as {id} = "bulk" (which would answer
// "invalid sync job id"), and the bulk envelope is returned instead.
func TestBulkMuxRoutesDoNotShadowSyncJobIDs(t *testing.T) {
	q := newQueueFixture(t)
	job := q.seed(t, store.SyncJobQueued)

	body := fmt.Sprintf(`{"ids":[%d]}`, job)
	response := postBulk(t, q.fixture, "/api/sync/jobs/bulk/cancel", body)
	if len(response.Results) != 1 || response.Results[0].ID != job {
		t.Fatalf("bulk cancel results = %+v, want the envelope for job %d", response.Results, job)
	}
}
