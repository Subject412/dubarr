package queue

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// postBulk marshals an envelope and posts it to one bulk route.
func (h *harness) postBulk(t *testing.T, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal bulk body: %v", err)
	}
	return h.postJSON(t, path, string(raw))
}

func decodeBulkResponse(t *testing.T, rec *httptest.ResponseRecorder) bulkResponse {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("bulk route = %d: %s", rec.Code, rec.Body.String())
	}
	var body bulkResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode bulk response: %v (%s)", err, rec.Body.String())
	}
	return body
}

// sourcePath reads the row's donor path, so a test can give one donor a
// different probe than the rest.
func (h *harness) sourcePath(t *testing.T, id int64) string {
	t.Helper()
	var path string
	if err := h.db.QueryRow(`SELECT source_file_path FROM import_queue WHERE id = ?`, id).Scan(&path); err != nil {
		t.Fatalf("read source path of queue row %d: %v", id, err)
	}
	return path
}

// TestBulkApproveAppliesValidRowsAndReportsTheGuardMessage is P2's approve
// matrix: one ready row becomes extracting, and each refused row reads the exact
// sentence the single-row route answers, without aborting the rest.
func TestBulkApproveAppliesValidRowsAndReportsTheGuardMessage(t *testing.T) {
	h := newHarness(t)
	valid := h.seedCandidate(t, "Valid [ArcA310].mkv", "eligible", `["en"]`)
	untagged := h.seedCandidate(t, "Untagged [ArcA310].mkv", "eligible", `["en"]`)
	multi := h.seedCandidate(t, "Multi [ArcA310].mkv", "eligible", `["en"]`)
	extracting := h.seedCandidate(t, "Extracting [ArcA310].mkv", "eligible", `["en"]`)
	h.seedMultiEpisodeIdentity(t, multi)
	if _, err := h.db.Exec(
		`UPDATE import_queue SET status = 'extracting' WHERE id = ?`, extracting); err != nil {
		t.Fatalf("seed extracting row: %v", err)
	}
	// The untagged row's donor is the only file that probes without a language
	// tag; its target still probes with audio.
	untaggedSource := h.sourcePath(t, untagged)
	h.probeJSONForPath = func(path string) string {
		if path == untaggedSource {
			return undProbeJSON
		}
		return harnessProbeJSON
	}

	rec := h.postBulk(t, "/api/queue/bulk/approve", bulkApproveRequest{
		Rows: []bulkApproveRow{
			{ID: valid, Tracks: []approveTrack{{StreamIndex: 1, LangISO2: "pl"}}},
			{ID: untagged, Tracks: []approveTrack{{StreamIndex: 1}}},
			{ID: multi, Tracks: []approveTrack{{StreamIndex: 1, LangISO2: "pl"}}},
			{ID: extracting, Tracks: []approveTrack{{StreamIndex: 1, LangISO2: "pl"}}},
		},
	})
	body := decodeBulkResponse(t, rec)
	if len(body.Results) != 4 {
		t.Fatalf("results = %+v, want one per row", body.Results)
	}
	want := []bulkResult{
		{ID: valid, Outcome: bulkApplied, Status: "extracting"},
		{ID: untagged, Outcome: bulkSkipped, Status: "pending_approval",
			Reason: "donor track 1 has no language tag; choose one"},
		{ID: multi, Outcome: bulkSkipped, Status: "pending_approval",
			Reason: multiEpisodeRefusal([]int{1}, []int{1, 2})},
		{ID: extracting, Outcome: bulkSkipped, Status: "extracting",
			Reason: "queue item is no longer pending approval"},
	}
	for i := range want {
		if body.Results[i] != want[i] {
			t.Errorf("result %d = %+v, want %+v", i, body.Results[i], want[i])
		}
	}
	if got := h.queueStatus(t, valid); got != "extracting" {
		t.Errorf("valid row status = %q, want extracting", got)
	}
	for _, id := range []int64{untagged, multi} {
		if got := h.queueStatus(t, id); got != "pending_approval" {
			t.Errorf("refused row %d status = %q, want pending_approval", id, got)
		}
	}
	if got := h.queueStatus(t, extracting); got != "extracting" {
		t.Errorf("already-extracting row status = %q, want extracting", got)
	}
}

// TestBulkApproveDeduplicatesIDs pins that a repeated id is one result and one
// write, not a row error.
func TestBulkApproveDeduplicatesIDs(t *testing.T) {
	h := newHarness(t)
	id := h.seedCandidate(t, "Duplicate [ArcA310].mkv", "eligible", `["en"]`)
	row := bulkApproveRow{ID: id, Tracks: []approveTrack{{StreamIndex: 1, LangISO2: "pl"}}}

	body := decodeBulkResponse(t, h.postBulk(t, "/api/queue/bulk/approve", bulkApproveRequest{
		Rows: []bulkApproveRow{row, row},
	}))
	if len(body.Results) != 1 {
		t.Fatalf("results = %+v, want one result per unique id", body.Results)
	}
	if body.Results[0].Outcome != bulkApplied {
		t.Errorf("outcome = %q, want applied", body.Results[0].Outcome)
	}
	if got := h.queueStatus(t, id); got != "extracting" {
		t.Errorf("status = %q, want extracting", got)
	}
}

// TestBulkApproveDoesNotAbortOnUnknownRow pins that an unknown id is a per-row
// skip and the rest of the selection still applies.
func TestBulkApproveDoesNotAbortOnUnknownRow(t *testing.T) {
	h := newHarness(t)
	first := h.seedCandidate(t, "First [ArcA310].mkv", "eligible", `["en"]`)
	second := h.seedCandidate(t, "Second [ArcA310].mkv", "eligible", `["en"]`)

	body := decodeBulkResponse(t, h.postBulk(t, "/api/queue/bulk/approve", bulkApproveRequest{
		Rows: []bulkApproveRow{
			{ID: 4242, Tracks: []approveTrack{{StreamIndex: 1, LangISO2: "pl"}}},
			{ID: first, Tracks: []approveTrack{{StreamIndex: 1, LangISO2: "pl"}}},
			{ID: second, Tracks: []approveTrack{{StreamIndex: 1, LangISO2: "pl"}}},
		},
	}))
	if len(body.Results) != 3 {
		t.Fatalf("results = %+v, want three", body.Results)
	}
	if got := body.Results[0]; got.Outcome != bulkSkipped || got.Reason != "queue item not found" {
		t.Errorf("unknown row = %+v, want skipped queue item not found", got)
	}
	for _, result := range body.Results[1:] {
		if result.Outcome != bulkApplied {
			t.Errorf("row %d = %+v, want applied", result.ID, result)
		}
	}
}

// TestBulkQueueEnvelopeErrors pins the envelope refusals: a bad body, an empty
// set and a non-positive id are 400s with the routes' sentences, and none of
// them runs a row.
func TestBulkQueueEnvelopeErrors(t *testing.T) {
	h := newHarness(t)
	cases := []struct {
		name string
		path string
		body string
		want string
	}{
		{"empty approve rows", "/api/queue/bulk/approve", `{"rows":[]}`, "select at least one queue item"},
		{"empty reject ids", "/api/queue/bulk/reject", `{"ids":[]}`, "select at least one queue item"},
		{"empty requeue ids", "/api/queue/bulk/requeue", `{}`, "select at least one queue item"},
		{"non-positive id", "/api/queue/bulk/dismiss", `{"ids":[0]}`, "invalid queue id"},
		{"malformed body", "/api/queue/bulk/reject", `{`, "invalid request body"},
	}
	for _, tc := range cases {
		rec := h.postJSON(t, tc.path, tc.body)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400", tc.name, rec.Code)
			continue
		}
		var payload map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("%s: decode error body: %v", tc.name, err)
		}
		if payload["error"] != tc.want {
			t.Errorf("%s error = %q, want %q", tc.name, payload["error"], tc.want)
		}
	}
}

// TestBulkApproveRefusesDisabledForceOverride pins the single handler's
// precedence: the flag is refused for the whole request before any row, and the
// row is left pending.
func TestBulkApproveRefusesDisabledForceOverride(t *testing.T) {
	h := newHarness(t)
	id := h.seedCandidate(t, "Force [ArcA310].mkv", "eligible", `["en"]`)

	rec := h.postBulk(t, "/api/queue/bulk/approve", bulkApproveRequest{
		ForceIgnoreTagFilter: true,
		Rows: []bulkApproveRow{
			{ID: id, Tracks: []approveTrack{{StreamIndex: 1, LangISO2: "pl"}}},
		},
	})
	if rec.Code != http.StatusConflict {
		t.Fatalf("force override = %d, want 409: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "force override disabled") {
		t.Errorf("body = %s, want the force override sentence", rec.Body.String())
	}
	if got := h.queueStatus(t, id); got != "pending_approval" {
		t.Errorf("status = %q, want pending_approval", got)
	}
}

// TestBulkRejectRequeueDismissPerRow is the immediate-transition matrix: each
// action reports the single route's status and sentence per row.
func TestBulkRejectRequeueDismissPerRow(t *testing.T) {
	t.Run("reject", func(t *testing.T) {
		h := newHarness(t)
		pending := h.insertCandidate(t, "/watch/reject-pending.mkv", "pending_approval", 1)
		ignored := h.insertCandidate(t, "/watch/reject-ignored.mkv", "ignored", 1)

		body := decodeBulkResponse(t, h.postBulk(t, "/api/queue/bulk/reject",
			bulkIDsRequest{IDs: []int64{pending, ignored, 4242}}))
		want := []bulkResult{
			{ID: pending, Outcome: bulkApplied, Status: "ignored"},
			{ID: ignored, Outcome: bulkSkipped, Reason: "queue item is no longer pending approval"},
			{ID: 4242, Outcome: bulkSkipped, Reason: "queue item not found"},
		}
		for i := range want {
			if body.Results[i] != want[i] {
				t.Errorf("result %d = %+v, want %+v", i, body.Results[i], want[i])
			}
		}
		if got := h.queueStatus(t, pending); got != "ignored" {
			t.Errorf("rejected status = %q, want ignored", got)
		}
	})

	t.Run("requeue", func(t *testing.T) {
		h := newHarness(t)
		pending := h.insertCandidate(t, "/watch/requeue-pending.mkv", "pending_approval", 1)
		ignored := h.insertCandidate(t, "/watch/requeue-ignored.mkv", "ignored", 1)
		extracting := h.insertCandidate(t, "/watch/requeue-extracting.mkv", "extracting", 1)
		completed := h.insertCandidate(t, "/watch/requeue-completed.mkv", "completed", 1)
		failed := h.insertCandidate(t, "/watch/requeue-failed.mkv", "failed", 1)

		body := decodeBulkResponse(t, h.postBulk(t, "/api/queue/bulk/requeue",
			bulkIDsRequest{IDs: []int64{pending, ignored, extracting, completed, failed, 4242}}))
		want := []bulkResult{
			{ID: pending, Outcome: bulkApplied, Status: "pending_approval"},
			{ID: ignored, Outcome: bulkApplied, Status: "pending_approval"},
			{ID: extracting, Outcome: bulkApplied, Status: "pending_approval"},
			{ID: completed, Outcome: bulkSkipped, Status: "completed",
				Reason: "queue item has already finished extracting"},
			{ID: failed, Outcome: bulkSkipped, Status: "failed",
				Reason: "queue item has already finished extracting"},
			{ID: 4242, Outcome: bulkSkipped, Reason: "queue item not found"},
		}
		for i := range want {
			if body.Results[i] != want[i] {
				t.Errorf("result %d = %+v, want %+v", i, body.Results[i], want[i])
			}
		}
		for _, id := range []int64{pending, ignored, extracting} {
			if got := h.queueStatus(t, id); got != "pending_approval" {
				t.Errorf("row %d status = %q, want pending_approval", id, got)
			}
		}
		if got := h.queueStatus(t, completed); got != "completed" {
			t.Errorf("completed row status = %q, want completed", got)
		}
	})

	t.Run("dismiss", func(t *testing.T) {
		h := newHarness(t)
		failed := h.insertCandidate(t, "/watch/dismiss-failed.mkv", "failed", 1)
		pending := h.insertCandidate(t, "/watch/dismiss-pending.mkv", "pending_approval", 1)
		completed := h.insertCandidate(t, "/watch/dismiss-completed.mkv", "completed", 1)

		body := decodeBulkResponse(t, h.postBulk(t, "/api/queue/bulk/dismiss",
			bulkIDsRequest{IDs: []int64{failed, pending, completed, 4242}}))
		want := []bulkResult{
			{ID: failed, Outcome: bulkApplied, Status: "failed"},
			{ID: pending, Outcome: bulkSkipped, Reason: "only a failed queue item can be dismissed"},
			{ID: completed, Outcome: bulkSkipped, Reason: "only a failed queue item can be dismissed"},
			{ID: 4242, Outcome: bulkSkipped, Reason: "queue item not found"},
		}
		for i := range want {
			if body.Results[i] != want[i] {
				t.Errorf("result %d = %+v, want %+v", i, body.Results[i], want[i])
			}
		}
		var marker *string
		if err := h.db.QueryRow(`SELECT dismissed_at FROM import_queue WHERE id = ?`, failed).Scan(&marker); err != nil {
			t.Fatalf("read dismissed_at: %v", err)
		}
		if marker == nil {
			t.Error("failed row got no dismissed_at")
		}

		again := decodeBulkResponse(t, h.postBulk(t, "/api/queue/bulk/dismiss",
			bulkIDsRequest{IDs: []int64{failed}}))
		if got := again.Results[0]; got.Outcome != bulkSkipped ||
			got.Reason != "only a failed queue item can be dismissed" {
			t.Errorf("second dismiss = %+v, want the not-failed skip", got)
		}
	})
}

// TestBulkRoutesDoNotShadowQueueIDs pins ServeMux's precedence: the literal
// /bulk/... segment is the bulk envelope, never queue id "bulk".
func TestBulkRoutesDoNotShadowQueueIDs(t *testing.T) {
	h := newHarness(t)
	id := h.insertCandidate(t, "/watch/shadow.mkv", "pending_approval", 1)

	rec := h.postJSON(t, "/api/queue/bulk/reject", `{"ids":[`+itoa(id)+`]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("bulk reject = %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "invalid queue id") {
		t.Fatalf("/bulk/... was parsed as {id}=bulk: %s", rec.Body.String())
	}
	body := decodeBulkResponse(t, rec)
	if len(body.Results) != 1 || body.Results[0].ID != id || body.Results[0].Outcome != bulkApplied {
		t.Errorf("bulk envelope = %+v, want one applied result for %d", body.Results, id)
	}

	// The approve route must answer its own empty-set sentence, not the
	// single route's id parser.
	rec = h.postJSON(t, "/api/queue/bulk/approve", `{"rows":[]}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "select at least one queue item") {
		t.Errorf("bulk approve empty rows = %d %s, want the bulk sentence", rec.Code, rec.Body.String())
	}

	// The literal language route is a bulk envelope too: an empty id set gets
	// the bulk sentence, not "invalid queue id" from {id}.
	rec = h.postJSON(t, "/api/queue/bulk/language/preview", `{"ids":[],"stream_index":1,"language":"pl"}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "select at least one queue item") {
		t.Errorf("bulk language preview empty ids = %d %s, want the bulk sentence", rec.Code, rec.Body.String())
	}
}
