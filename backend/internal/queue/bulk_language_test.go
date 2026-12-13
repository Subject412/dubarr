package queue

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Subject412/dubarr/backend/internal/donor"
)

// languageProbeJSON is one donor with a single audio track at index 1 carrying
// the given raw tag, so a preview matrix can give each row its own tag.
func languageProbeJSON(language string) string {
	return fmt.Sprintf(`{"format":{"format_name":"matroska","duration":"10.0"},"streams":[
 {"index":0,"codec_type":"video","codec_name":"h264"},
 {"index":1,"codec_type":"audio","codec_name":"eac3","channels":6,"channel_layout":"5.1","duration":"10.0","tags":{"language":%q}}
]}`, language)
}

func decodeBulkLanguagePreview(t *testing.T, rec *httptest.ResponseRecorder) bulkLanguagePreviewResponse {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("bulk language preview = %d: %s", rec.Code, rec.Body.String())
	}
	var body bulkLanguagePreviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode bulk language preview: %v (%s)", err, rec.Body.String())
	}
	return body
}

// languageAssignments reads one row's persisted pending assignment map.
func (h *harness) languageAssignments(t *testing.T, id int64) map[int]string {
	t.Helper()
	var raw string
	if err := h.db.QueryRow(
		`SELECT COALESCE(parsed_raw_json, '') FROM import_queue WHERE id = ?`, id).Scan(&raw); err != nil {
		t.Fatalf("read parsed_raw_json for %d: %v", id, err)
	}
	doc := map[string]json.RawMessage{}
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &doc); err != nil {
			t.Fatalf("decode parsed_raw_json for %d: %v (%s)", id, err, raw)
		}
	}
	blob, ok := doc["language_assignments"]
	if !ok {
		return nil
	}
	var assignments map[string]string
	if err := json.Unmarshal(blob, &assignments); err != nil {
		t.Fatalf("decode language_assignments for %d: %v", id, err)
	}
	out := make(map[int]string, len(assignments))
	for key, lang := range assignments {
		var streamIndex int
		if _, err := fmt.Sscanf(key, "%d", &streamIndex); err != nil {
			continue
		}
		out[streamIndex] = lang
	}
	return out
}

// TestBulkLanguagePreviewSkipsTaggedAndAlreadyTagged is the preview matrix: an
// untagged track applies, an equal tag is already_tagged, a different tag is
// never overwritten, a repeated assignment is a no-op, a missing track and a
// row that left pending approval are skipped, and each row carries its code.
func TestBulkLanguagePreviewSkipsTaggedAndAlreadyTagged(t *testing.T) {
	h := newHarness(t)
	untagged := h.seedCandidate(t, "Untagged.mkv", "eligible", `["en"]`)
	tagged := h.seedCandidate(t, "Tagged.mkv", "eligible", `["en"]`)
	french := h.seedCandidate(t, "French.mkv", "eligible", `["en"]`)
	alreadySet := h.seedCandidate(t, "AlreadySet.mkv", "eligible", `["en"]`)
	extracting := h.seedCandidate(t, "Extracting.mkv", "eligible", `["en"]`)

	paths := map[string]string{
		h.sourcePath(t, untagged):   "und",
		h.sourcePath(t, tagged):     "eng",
		h.sourcePath(t, french):     "fra",
		h.sourcePath(t, alreadySet): "und",
	}
	h.probeJSONForPath = func(path string) string {
		if language, ok := paths[path]; ok {
			return languageProbeJSON(language)
		}
		return harnessProbeJSON
	}
	if _, err := h.db.Exec(
		`UPDATE import_queue SET parsed_raw_json = ? WHERE id = ?`,
		`{"language_assignments":{"1":"pl"}}`, alreadySet); err != nil {
		t.Fatalf("seed the pending assignment: %v", err)
	}
	if _, err := h.db.Exec(
		`UPDATE import_queue SET status = 'extracting' WHERE id = ?`, extracting); err != nil {
		t.Fatalf("seed the extracting row: %v", err)
	}

	body := decodeBulkLanguagePreview(t, h.postBulk(t, "/api/queue/bulk/language/preview", bulkLanguagePreviewRequest{
		IDs:         []int64{untagged, tagged, french, alreadySet, extracting},
		StreamIndex: 1,
		Language:    "pl",
	}))
	if body.Apply != 1 || body.Skip != 4 {
		t.Errorf("preview counts = %d apply / %d skip, want 1/4", body.Apply, body.Skip)
	}
	if body.PlanID == "" || body.PlanHash == "" || body.ExpiresAt == "" {
		t.Errorf("preview plan = %q/%q/%q, want all three for one applicable row",
			body.PlanID, body.PlanHash, body.ExpiresAt)
	}
	if len(body.Rows) != 5 {
		t.Fatalf("rows = %d, want one per id", len(body.Rows))
	}
	want := []struct {
		apply        bool
		code, detail string
	}{
		{true, "", ""},
		{false, bulkLanguageCodeTaggedDifferently, "track 1 is tagged en; a bulk set never overwrites a tag"},
		{false, bulkLanguageCodeTaggedDifferently, "track 1 is tagged fr; a bulk set never overwrites a tag"},
		{false, bulkLanguageCodeAlreadySet, "track 1 is already set to pl"},
		{false, bulkLanguageCodeNotPending, "this row is no longer pending approval"},
	}
	for i, expected := range want {
		row := body.Rows[i]
		if row.Apply != expected.apply || row.Code != expected.code || row.Detail != expected.detail {
			t.Errorf("row %d = %+v, want apply=%t code=%q detail=%q",
				i, row, expected.apply, expected.code, expected.detail)
		}
	}
	if body.Rows[0].CurrentLanguage != "" || body.Rows[0].Title == "" || body.Rows[0].Filename == "" {
		t.Errorf("apply row = %+v, want empty current tag and a display name", body.Rows[0])
	}

	// en -> en is already_tagged, and a plan with no applicable row carries no
	// plan id at all.
	alreadyTagged := decodeBulkLanguagePreview(t, h.postBulk(t, "/api/queue/bulk/language/preview", bulkLanguagePreviewRequest{
		IDs: []int64{tagged}, StreamIndex: 1, Language: "en",
	}))
	if alreadyTagged.Apply != 0 || len(alreadyTagged.Rows) != 1 ||
		alreadyTagged.Rows[0].Code != bulkLanguageCodeAlreadyTagged ||
		alreadyTagged.Rows[0].Detail != "track 1 is already tagged en" {
		t.Errorf("already-tagged preview = %+v", alreadyTagged)
	}
	if alreadyTagged.PlanID != "" || alreadyTagged.PlanHash != "" || alreadyTagged.ExpiresAt != "" {
		t.Errorf("zero-apply preview carried a plan: %+v", alreadyTagged)
	}

	// A track index the file does not have is a per-row skip.
	missing := decodeBulkLanguagePreview(t, h.postBulk(t, "/api/queue/bulk/language/preview", bulkLanguagePreviewRequest{
		IDs: []int64{untagged}, StreamIndex: 9, Language: "pl",
	}))
	if missing.Apply != 0 || missing.Rows[0].Code != bulkLanguageCodeTrackMissing ||
		missing.Rows[0].Detail != "the file has no track 9" {
		t.Errorf("missing-track preview = %+v", missing.Rows)
	}
}

// TestBulkLanguagePreviewRejectsAnUnknownLanguage pins the envelope validation:
// the language is parsed once, before any row, with the approve sentence family.
func TestBulkLanguagePreviewRejectsAnUnknownLanguage(t *testing.T) {
	h := newHarness(t)
	id := h.seedCandidate(t, "Unknown.mkv", "eligible", `["en"]`)
	rec := h.postBulk(t, "/api/queue/bulk/language/preview", bulkLanguagePreviewRequest{
		IDs: []int64{id}, StreamIndex: 1, Language: "klingon",
	})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "is not recognised") {
		t.Errorf("unknown language = %d %s, want the recognised-language sentence", rec.Code, rec.Body.String())
	}
}

// TestBulkLanguageApplyIsStaleAfterAStatusChange pins apply's re-probe: a row
// that left pending_approval between preview and apply skips as plan_changed,
// the rest still write, and an unknown plan id is a 409 stale_plan.
func TestBulkLanguageApplyIsStaleAfterAStatusChange(t *testing.T) {
	h := newHarness(t)
	h.probeJSON = undProbeJSON
	changed := h.seedCandidate(t, "Changed.mkv", "eligible", `["en"]`)
	steady := h.seedCandidate(t, "Steady.mkv", "eligible", `["en"]`)

	preview := decodeBulkLanguagePreview(t, h.postBulk(t, "/api/queue/bulk/language/preview", bulkLanguagePreviewRequest{
		IDs: []int64{changed, steady}, StreamIndex: 1, Language: "pl",
	}))
	if preview.Apply != 2 {
		t.Fatalf("preview apply = %d, want 2 (%+v)", preview.Apply, preview.Rows)
	}
	if _, err := h.db.Exec(
		`UPDATE import_queue SET status = 'extracting' WHERE id = ?`, changed); err != nil {
		t.Fatalf("move the changed row: %v", err)
	}

	body := decodeBulkResponse(t, h.postBulk(t, "/api/queue/bulk/language/apply", bulkLanguageApplyRequest{
		PlanID: preview.PlanID, PlanHash: preview.PlanHash, Confirm: true,
	}))
	if len(body.Results) != 2 {
		t.Fatalf("apply results = %+v, want one per planned row", body.Results)
	}
	first, second := body.Results[0], body.Results[1]
	if first.ID != changed || first.Outcome != bulkSkipped || first.Code != bulkLanguageCodePlanChanged ||
		first.Reason != bulkLanguagePlanChangedReason || first.Status != "extracting" {
		t.Errorf("changed row = %+v, want the plan_changed skip", first)
	}
	if second.ID != steady || second.Outcome != bulkApplied || second.Status != "pending_approval" {
		t.Errorf("steady row = %+v, want applied pending_approval", second)
	}
	if got := h.languageAssignments(t, changed); len(got) != 0 {
		t.Errorf("changed row assignments = %v, want none written", got)
	}
	if got := h.languageAssignments(t, steady); got[1] != "pl" {
		t.Errorf("steady row assignments = %v, want {1: pl}", got)
	}

	// The applied row is still pending: bulk language never approves.
	if got := h.queueStatus(t, steady); got != "pending_approval" {
		t.Errorf("steady row status = %q, want pending_approval", got)
	}

	rec := h.postBulk(t, "/api/queue/bulk/language/apply", bulkLanguageApplyRequest{
		PlanID: "bl-missing", PlanHash: "sha256:deadbeef", Confirm: true,
	})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "stale_plan") {
		t.Errorf("bogus plan = %d %s, want 409 stale_plan", rec.Code, rec.Body.String())
	}
}

// TestBulkLanguageApplyPersistsAndTheListingShowsReady is the #537 acceptance
// path: apply stores the pending language, a plain listing derives the verdict
// from it and exposes language_assignments, and the request's assign= preview
// still wins for that one read.
func TestBulkLanguageApplyPersistsAndTheListingShowsReady(t *testing.T) {
	h := newHarness(t)
	watchDir := t.TempDir()
	h.setWatchDir(t, watchDir)
	donorPath := writeWatchFile(t, watchDir, "Smerfy.S01E01.mkv", 1)
	id := h.seedCandidate(t, "Smerfy.mkv", "eligible", `["en"]`)
	if _, err := h.db.Exec(
		`UPDATE import_queue SET source_file_path = ?, filename = ? WHERE id = ?`,
		donorPath, "Smerfy.S01E01.mkv", id); err != nil {
		t.Fatalf("put the donor in the watch folder: %v", err)
	}
	h.probeJSON = undProbeJSON

	preview := decodeBulkLanguagePreview(t, h.postBulk(t, "/api/queue/bulk/language/preview", bulkLanguagePreviewRequest{
		IDs: []int64{id}, StreamIndex: 1, Language: "pl",
	}))
	if preview.Apply != 1 {
		t.Fatalf("preview = %+v, want the untagged track to apply", preview.Rows)
	}
	decodeBulkResponse(t, h.postBulk(t, "/api/queue/bulk/language/apply", bulkLanguageApplyRequest{
		PlanID: preview.PlanID, PlanHash: preview.PlanHash, Confirm: true,
	}))

	body := decodeWatchFiles(t, h.request(http.MethodGet, "/api/watch/files"))
	var candidate *WatchFileCandidate
	for _, item := range body.Items {
		if item.Candidate != nil && item.Candidate.ID == id {
			candidate = item.Candidate
			break
		}
	}
	if candidate == nil {
		t.Fatalf("listing did not show the candidate: %+v", body.Items)
	}
	if candidate.State != string(donor.StateReady) {
		t.Errorf("state = %q, want ready (%s)", candidate.State, candidate.StateReason)
	}
	if len(candidate.LanguageAssignments) != 1 ||
		candidate.LanguageAssignments[0] != (WatchFileLanguageAssignment{StreamIndex: 1, Language: "pl"}) {
		t.Errorf("language_assignments = %+v, want the persisted {1, pl}", candidate.LanguageAssignments)
	}

	// The single-row preview is still a query: it wins over the stored map for
	// this one read, and the row's persisted value is unchanged. German is not
	// a donor language, so the overridden verdict is visibly not "ready".
	rec := h.request(http.MethodGet, "/api/watch/files?assign="+itoa(id)+":1:de")
	queried := decodeWatchFiles(t, rec)
	for _, item := range queried.Items {
		if item.Candidate == nil || item.Candidate.ID != id {
			continue
		}
		if len(item.Candidate.LanguageAssignments) != 1 ||
			item.Candidate.LanguageAssignments[0] != (WatchFileLanguageAssignment{StreamIndex: 1, Language: "de"}) {
			t.Errorf("query assignment = %+v, want de to win", item.Candidate.LanguageAssignments)
		}
		var track *WatchFileTrack
		for i := range item.Candidate.Tracks {
			if item.Candidate.Tracks[i].StreamIndex == 1 {
				track = &item.Candidate.Tracks[i]
				break
			}
		}
		if track == nil || track.Language != "de" || track.Wanted ||
			track.Reason != string(donor.ReasonNotInDonorLanguages) {
			t.Errorf("query track = %+v, want the de assignment to drive the verdict", track)
		}
	}
	if got := h.languageAssignments(t, id); got[1] != "pl" {
		t.Errorf("stored assignment after a query preview = %v, want {1: pl}", got)
	}
}
