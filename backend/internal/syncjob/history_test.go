package syncjob

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Subject412/dubarr/backend/internal/store"
)

// historyFixture is the queue fixture plus a distinct arr instance for the
// episode cache rows the series filter needs. The mux rows are created through
// newQueueFixture.seed, so they are real sync_mux_jobs rows.
type historyFixture struct {
	*queueFixture
	instanceID int64
}

func newHistoryFixture(t *testing.T) *historyFixture {
	t.Helper()
	f := &historyFixture{queueFixture: newQueueFixture(t)}
	res, err := f.db.DB.Exec(`INSERT INTO arr_instances
		(name, type, base_url, api_key_enc, api_key_last4)
		VALUES ('history', 'sonarr', 'http://sonarr', X'00', '0000')`)
	if err != nil {
		t.Fatalf("insert history arr instance: %v", err)
	}
	f.instanceID, _ = res.LastInsertId()
	return f
}

// seedExtraction inserts one import_queue row in status and returns its id.
func (f *historyFixture) seedExtraction(t *testing.T, name string, status store.ImportStatus, cacheID int64, errMsg string) int64 {
	t.Helper()
	res, err := f.db.DB.Exec(`
		INSERT INTO import_queue
		    (source_file_path, filename, file_size, status, error_message,
		     matched_library_cache_id)
		VALUES (?, ?, 1024, ?, NULLIF(?, ''), NULLIF(?, 0))`,
		filepath.Join("/watch", name), name, string(status), errMsg, cacheID)
	if err != nil {
		t.Fatalf("insert extraction row %s: %v", name, err)
	}
	id, _ := res.LastInsertId()
	return id
}

// seedEpisodeCache inserts one Sonarr episode cache row and returns its id.
func (f *historyFixture) seedEpisodeCache(t *testing.T, externalID, seriesID, season, episode int64) int64 {
	t.Helper()
	res, err := f.db.DB.Exec(`
		INSERT INTO arr_library_cache
		    (arr_instance_id, media_type, external_item_id, series_id, title, year,
		     season_number, episode_number, target_file_path, eligibility_status)
		VALUES (?, 'episode', ?, ?, 'Series', 2019, ?, ?, ?, 'eligible')`,
		f.instanceID, externalID, seriesID, season, episode,
		filepath.Join("/media", fmt.Sprintf("s%d.mkv", externalID)))
	if err != nil {
		t.Fatalf("insert episode cache row %d: %v", externalID, err)
	}
	id, _ := res.LastInsertId()
	return id
}

// seedArchivedTrack links one archived audio_tracks row to a queue row, the
// post-0012 shape the extraction languages come from.
func (f *historyFixture) seedArchivedTrack(t *testing.T, queueID int64, lang string) {
	t.Helper()
	res, err := f.db.DB.Exec(
		`INSERT INTO vault_media (media_type, title, vault_folder_path) VALUES ('movie', ?, ?)`,
		"donor", filepath.Join("/vault", fmt.Sprintf("q%d", queueID)))
	if err != nil {
		t.Fatalf("insert archived media: %v", err)
	}
	mediaID, _ := res.LastInsertId()
	if _, err := f.db.DB.Exec(`
		INSERT INTO audio_tracks
		    (vault_media_id, import_queue_id, group_uuid, lang_iso2, variant,
		     file_path, sha256, codec, channels, channel_count)
		VALUES (?, ?, ?, ?, 'dubbing', ?, ?, 'pcm_s16le', '2.0', 2)`,
		mediaID, queueID, fmt.Sprintf("group-%d-%s", queueID, lang), lang,
		filepath.Join("/vault", fmt.Sprintf("q%d.%s.mka", queueID, lang)),
		fmt.Sprintf("sha-%d-%s", queueID, lang)); err != nil {
		t.Fatalf("insert archived track: %v", err)
	}
}

func historyGet(t *testing.T, mux *http.ServeMux, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

func decodeHistory[T any](t *testing.T, rec *httptest.ResponseRecorder) HistoryPage[T] {
	t.Helper()
	var page HistoryPage[T]
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode %s: %v", rec.Body.String(), err)
	}
	return page
}

// TestHistoryHTTPTruthTable is test group 1: one row per request contract,
// including the 400 for both id filters and the 200 empty page for an unknown id.
func TestHistoryHTTPTruthTable(t *testing.T) {
	f := newHistoryFixture(t)

	ep1 := f.seedEpisodeCache(t, 1001, 3, 1, 1)
	ep2 := f.seedEpisodeCache(t, 1002, 3, 1, 2)
	epOther := f.seedEpisodeCache(t, 1003, 4, 2, 1)

	ignored := f.seedExtraction(t, "ignored.mkv", store.ImportIgnored, 0, "")
	f.seedExtraction(t, "pending.mkv", store.ImportPendingApproval, 0, "")
	f.seedExtraction(t, "extracting.mkv", store.ImportExtracting, 0, "")
	completedExt := f.seedExtraction(t, "completed.mkv", store.ImportCompleted, f.libID, "")
	failedExt := f.seedExtraction(t, "failed.mkv", store.ImportFailed, 0, "mkvextract: boom")
	epExtA := f.seedExtraction(t, "ep-a.mkv", store.ImportCompleted, ep1, "")
	epExtB := f.seedExtraction(t, "ep-b.mkv", store.ImportFailed, ep2, "mkvextract: boom")
	epExtC := f.seedExtraction(t, "ep-c.mkv", store.ImportCompleted, epOther, "")

	ids := map[store.SyncJobStatus]int64{}
	for _, status := range []store.SyncJobStatus{
		store.SyncJobQueued, store.SyncJobHeld, store.SyncJobAnalyzing,
		store.SyncJobReadyForReview, store.SyncJobMuxing, store.SyncJobCompleted,
		store.SyncJobFailed, store.SyncJobCancelled,
	} {
		ids[status] = f.seed(t, status)
	}
	// Per-file scoping: the completed movie mux stays on the movie cache row,
	// the failed and cancelled muxes belong to two episodes of series 3.
	if _, err := f.db.DB.Exec(`UPDATE sync_mux_jobs SET target_library_cache_id = ? WHERE id IN (?, ?)`,
		ep1, ids[store.SyncJobFailed], ids[store.SyncJobCancelled]); err != nil {
		t.Fatalf("set failed mux target: %v", err)
	}
	if _, err := f.db.DB.Exec(`UPDATE sync_mux_jobs SET target_library_cache_id = ? WHERE id = ?`,
		ep2, ids[store.SyncJobCancelled]); err != nil {
		t.Fatalf("set cancelled mux target: %v", err)
	}
	// Provenance: the completed mux came from the completed extraction; the
	// failed and cancelled rows were started by hand.
	if _, err := f.db.DB.Exec(`UPDATE sync_mux_jobs SET origin_queue_id = ? WHERE id = ?`,
		completedExt, ids[store.SyncJobCompleted]); err != nil {
		t.Fatalf("link mux origin: %v", err)
	}

	// statuses returns the statuses of the decoded payload, so each narrowing
	// is asserted against the persisted vocabulary rather than the public one.
	extractionStatuses := func(t *testing.T, rec *httptest.ResponseRecorder) []string {
		t.Helper()
		page := decodeHistory[ExtractionHistoryItem](t, rec)
		out := make([]string, len(page.Items))
		for i, item := range page.Items {
			out[i] = item.Status
		}
		return out
	}
	extractionIDs := func(t *testing.T, rec *httptest.ResponseRecorder) []int64 {
		t.Helper()
		page := decodeHistory[ExtractionHistoryItem](t, rec)
		out := make([]int64, len(page.Items))
		for i, item := range page.Items {
			out[i] = item.ID
		}
		return out
	}
	muxIDs := func(t *testing.T, rec *httptest.ResponseRecorder) []int64 {
		t.Helper()
		page := decodeHistory[MuxHistoryItem](t, rec)
		out := make([]int64, len(page.Items))
		for i, item := range page.Items {
			out[i] = item.ID
		}
		return out
	}

	cases := []struct {
		name string
		path string
		want int
		// check runs on a 200 response; nil checks only the status code.
		check func(t *testing.T, rec *httptest.ResponseRecorder)
	}{
		{
			name: "extractions terminal only", path: "/api/history/extractions", want: http.StatusOK,
			check: func(t *testing.T, rec *httptest.ResponseRecorder) {
				t.Helper()
				got := extractionIDs(t, rec)
				want := []int64{epExtC, epExtB, epExtA, failedExt, completedExt}
				if fmt.Sprint(got) != fmt.Sprint(want) {
					t.Errorf("extractions = %v, want %v (newest first, terminal only)", got, want)
				}
				for _, id := range got {
					if id == ignored {
						t.Errorf("ignored row %d is in history", ignored)
					}
				}
			},
		},
		{
			name: "muxes terminal only", path: "/api/history/muxes", want: http.StatusOK,
			check: func(t *testing.T, rec *httptest.ResponseRecorder) {
				t.Helper()
				got := muxIDs(t, rec)
				want := []int64{ids[store.SyncJobCancelled], ids[store.SyncJobFailed], ids[store.SyncJobCompleted]}
				if fmt.Sprint(got) != fmt.Sprint(want) {
					t.Errorf("muxes = %v, want %v (newest first, terminal only)", got, want)
				}
			},
		},
		{name: "limit accepted", path: "/api/history/extractions?limit=10", want: http.StatusOK},
		{name: "limit zero", path: "/api/history/extractions?limit=0", want: http.StatusBadRequest},
		{name: "limit too large", path: "/api/history/extractions?limit=201", want: http.StatusBadRequest},
		{name: "limit non-numeric", path: "/api/history/extractions?limit=abc", want: http.StatusBadRequest},
		{name: "before_id zero", path: "/api/history/extractions?before_id=0", want: http.StatusBadRequest},
		{name: "before_id negative", path: "/api/history/extractions?before_id=-1", want: http.StatusBadRequest},
		{name: "before_id non-numeric", path: "/api/history/extractions?before_id=abc", want: http.StatusBadRequest},
		{
			name: "extractions completed", path: "/api/history/extractions?status=completed", want: http.StatusOK,
			check: func(t *testing.T, rec *httptest.ResponseRecorder) {
				t.Helper()
				for _, status := range extractionStatuses(t, rec) {
					if status != string(store.ImportCompleted) {
						t.Errorf("status = %q, want completed", status)
					}
				}
			},
		},
		{
			name: "extractions failed", path: "/api/history/extractions?status=failed", want: http.StatusOK,
			check: func(t *testing.T, rec *httptest.ResponseRecorder) {
				t.Helper()
				if got := extractionIDs(t, rec); fmt.Sprint(got) != fmt.Sprint([]int64{epExtB, failedExt}) {
					t.Errorf("failed extractions = %v, want %v", got, []int64{epExtB, failedExt})
				}
			},
		},
		{
			name: "muxes completed", path: "/api/history/muxes?status=completed", want: http.StatusOK,
			check: func(t *testing.T, rec *httptest.ResponseRecorder) {
				t.Helper()
				if got := muxIDs(t, rec); fmt.Sprint(got) != fmt.Sprint([]int64{ids[store.SyncJobCompleted]}) {
					t.Errorf("completed muxes = %v", got)
				}
			},
		},
		{
			name: "muxes failed", path: "/api/history/muxes?status=failed", want: http.StatusOK,
			check: func(t *testing.T, rec *httptest.ResponseRecorder) {
				t.Helper()
				if got := muxIDs(t, rec); fmt.Sprint(got) != fmt.Sprint([]int64{ids[store.SyncJobFailed]}) {
					t.Errorf("failed muxes = %v", got)
				}
			},
		},
		{
			name: "muxes cancelled", path: "/api/history/muxes?status=cancelled", want: http.StatusOK,
			check: func(t *testing.T, rec *httptest.ResponseRecorder) {
				t.Helper()
				if got := muxIDs(t, rec); fmt.Sprint(got) != fmt.Sprint([]int64{ids[store.SyncJobCancelled]}) {
					t.Errorf("cancelled muxes = %v", got)
				}
			},
		},
		{
			name: "muxes source manual", path: "/api/history/muxes?source=manual", want: http.StatusOK,
			check: func(t *testing.T, rec *httptest.ResponseRecorder) {
				t.Helper()
				want := []int64{ids[store.SyncJobCancelled], ids[store.SyncJobFailed]}
				if got := muxIDs(t, rec); fmt.Sprint(got) != fmt.Sprint(want) {
					t.Errorf("source=manual muxes = %v, want %v", got, want)
				}
			},
		},
		{
			name: "muxes source automatic", path: "/api/history/muxes?source=automatic", want: http.StatusOK,
			check: func(t *testing.T, rec *httptest.ResponseRecorder) {
				t.Helper()
				if got := muxIDs(t, rec); fmt.Sprint(got) != fmt.Sprint([]int64{ids[store.SyncJobCompleted]}) {
					t.Errorf("source=automatic muxes = %v, want the origin row", got)
				}
			},
		},
		{name: "muxes source unknown", path: "/api/history/muxes?source=nonsense", want: http.StatusBadRequest},
		{name: "extractions source refused", path: "/api/history/extractions?source=manual", want: http.StatusBadRequest},
		{name: "extractions ignored", path: "/api/history/extractions?status=ignored", want: http.StatusBadRequest},
		{name: "extractions pending_approval", path: "/api/history/extractions?status=pending_approval", want: http.StatusBadRequest},
		{name: "extractions extracting", path: "/api/history/extractions?status=extracting", want: http.StatusBadRequest},
		{name: "muxes queued", path: "/api/history/muxes?status=queued", want: http.StatusBadRequest},
		{name: "muxes running", path: "/api/history/muxes?status=running", want: http.StatusBadRequest},
		{name: "muxes done", path: "/api/history/muxes?status=done", want: http.StatusBadRequest},
		{
			name: "extractions per file", path: fmt.Sprintf("/api/history/extractions?library_cache_id=%d", f.libID), want: http.StatusOK,
			check: func(t *testing.T, rec *httptest.ResponseRecorder) {
				t.Helper()
				if got := extractionIDs(t, rec); fmt.Sprint(got) != fmt.Sprint([]int64{completedExt}) {
					t.Errorf("library_cache_id extractions = %v, want %v", got, []int64{completedExt})
				}
			},
		},
		{
			name: "muxes per file", path: fmt.Sprintf("/api/history/muxes?library_cache_id=%d", f.libID), want: http.StatusOK,
			check: func(t *testing.T, rec *httptest.ResponseRecorder) {
				t.Helper()
				if got := muxIDs(t, rec); fmt.Sprint(got) != fmt.Sprint([]int64{ids[store.SyncJobCompleted]}) {
					t.Errorf("library_cache_id muxes = %v", got)
				}
			},
		},
		{
			name: "extractions per series", path: "/api/history/extractions?series_id=3", want: http.StatusOK,
			check: func(t *testing.T, rec *httptest.ResponseRecorder) {
				t.Helper()
				got := extractionIDs(t, rec)
				if fmt.Sprint(got) != fmt.Sprint([]int64{epExtB, epExtA}) {
					t.Errorf("series_id extractions = %v, want %v (episode rows only)", got, []int64{epExtB, epExtA})
				}
				for _, id := range got {
					if id == epExtC {
						t.Errorf("series_id=3 swept in episode of series 4")
					}
				}
			},
		},
		{
			name: "muxes per series", path: "/api/history/muxes?series_id=3", want: http.StatusOK,
			check: func(t *testing.T, rec *httptest.ResponseRecorder) {
				t.Helper()
				got := muxIDs(t, rec)
				want := []int64{ids[store.SyncJobCancelled], ids[store.SyncJobFailed]}
				if fmt.Sprint(got) != fmt.Sprint(want) {
					t.Errorf("series_id muxes = %v, want %v", got, want)
				}
			},
		},
		{
			name: "extractions both id filters",
			path: fmt.Sprintf("/api/history/extractions?library_cache_id=%d&series_id=3", f.libID),
			want: http.StatusBadRequest,
		},
		{
			name: "muxes both id filters",
			path: fmt.Sprintf("/api/history/muxes?library_cache_id=%d&series_id=3", f.libID),
			want: http.StatusBadRequest,
		},
		{
			name: "extractions unknown id", path: "/api/history/extractions?library_cache_id=999999", want: http.StatusOK,
			check: func(t *testing.T, rec *httptest.ResponseRecorder) {
				t.Helper()
				if page := decodeHistory[ExtractionHistoryItem](t, rec); len(page.Items) != 0 || page.NextBeforeID != 0 {
					t.Errorf("unknown id = %v with cursor %d, want an empty page without a cursor", page.Items, page.NextBeforeID)
				}
			},
		},
		{
			name: "muxes unknown id", path: "/api/history/muxes?series_id=999999", want: http.StatusOK,
			check: func(t *testing.T, rec *httptest.ResponseRecorder) {
				t.Helper()
				if page := decodeHistory[MuxHistoryItem](t, rec); len(page.Items) != 0 || page.NextBeforeID != 0 {
					t.Errorf("unknown id = %v with cursor %d, want an empty page without a cursor", page.Items, page.NextBeforeID)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := historyGet(t, f.mux, tc.path)
			if rec.Code != tc.want {
				t.Fatalf("GET %s = %d %s, want %d", tc.path, rec.Code, rec.Body, tc.want)
			}
			if tc.check != nil {
				tc.check(t, rec)
			}
		})
	}
}

// TestHistoryStoreErrorIs500 keeps a failed store read from looking like an
// empty ledger.
func TestHistoryStoreErrorIs500(t *testing.T) {
	f := newHistoryFixture(t)
	if err := f.db.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	for _, path := range []string{"/api/history/extractions", "/api/history/muxes"} {
		if rec := historyGet(t, f.mux, path); rec.Code != http.StatusInternalServerError {
			t.Fatalf("GET %s with a closed store = %d, want 500", path, rec.Code)
		}
	}
}

// TestHistoryPayloadCarriesTheRow is test group 2: one completed mux exposes
// every column the page shows, and a cancelled row carries a sentence, never a
// raw cancellation code.
func TestHistoryPayloadCarriesTheRow(t *testing.T) {
	f := newHistoryFixture(t)
	donor := f.seedExtraction(t, "Shrek.donor.mkv", store.ImportCompleted, f.libID, "")

	completed := f.seed(t, store.SyncJobCompleted)
	if _, err := f.db.DB.Exec(`
		UPDATE sync_mux_jobs
		   SET target_video_path = ?, target_lang_iso2 = 'pl', calculated_offset_ms = -1200,
		       checkpoints_json = '{"verdict":"unambiguous","precision_ms":1.5,`+
		`"application":{"mode":"copy","note":"copied untouched","dub_shortfall_ms":853000}}',
		       output_path = ?, origin_queue_id = ?
		 WHERE id = ?`,
		"/media/Shrek (2001).mkv", "/out/Shrek (2001).mkv", donor, completed); err != nil {
		t.Fatalf("set completed mux fields: %v", err)
	}

	rejected := f.seed(t, store.SyncJobCancelled)
	if _, err := f.db.DB.Exec(`UPDATE sync_mux_jobs SET held_reason = ? WHERE id = ?`,
		store.CancelReasonRejection, rejected); err != nil {
		t.Fatalf("set rejection reason: %v", err)
	}
	changed := f.seed(t, store.SyncJobCancelled)
	if _, err := f.db.DB.Exec(`UPDATE sync_mux_jobs SET held_reason = ? WHERE id = ?`,
		store.HeldReasonTargetChanged, changed); err != nil {
		t.Fatalf("set target changed reason: %v", err)
	}
	operator := f.seed(t, store.SyncJobCancelled)
	if _, err := f.db.DB.Exec(`UPDATE sync_mux_jobs SET held_reason = ? WHERE id = ?`,
		store.CancelReasonOperator, operator); err != nil {
		t.Fatalf("set operator reason: %v", err)
	}
	blank := f.seed(t, store.SyncJobCancelled)
	manual := f.seed(t, store.SyncJobCompleted)

	failed := f.seed(t, store.SyncJobFailed)
	const muxError = "mkvmerge: boom"
	if _, err := f.db.DB.Exec(`UPDATE sync_mux_jobs SET error_message = ? WHERE id = ?`,
		muxError, failed); err != nil {
		t.Fatalf("set mux error: %v", err)
	}

	page := decodeHistory[MuxHistoryItem](t, historyGet(t, f.mux, "/api/history/muxes"))
	byID := map[int64]MuxHistoryItem{}
	for _, item := range page.Items {
		byID[item.ID] = item
	}

	got, ok := byID[completed]
	if !ok {
		t.Fatalf("completed mux %d is not in %v", completed, page.Items)
	}
	want := MuxHistoryItem{
		ID:                  completed,
		Status:              string(store.SyncJobCompleted),
		Manual:              false,
		MediaTitle:          "Fixture",
		MediaType:           "movie",
		MediaYear:           2020,
		TargetFilename:      "Shrek (2001).mkv",
		Language:            "pl",
		LanguageName:        "Polish",
		CalculatedOffsetMS:  -1200,
		Verdict:             "unambiguous",
		PrecisionMS:         1.5,
		DubShortfallMS:      853000,
		OutputPath:          "/out/Shrek (2001).mkv",
		Reason:              "The mux completed.",
		OriginDonorFilename: "Shrek.donor.mkv",
	}
	want.CreatedAt, want.FinishedAt = got.CreatedAt, got.FinishedAt
	if got != want {
		t.Errorf("completed mux = %+v\nwant %+v", got, want)
	}
	if item := byID[manual]; !item.Manual {
		t.Errorf("mux %d without an origin reads manual=false, want true", manual)
	}
	if item := byID[manual]; item.DubShortfallMS != 0 {
		t.Errorf("covering mux shortfall = %d, want 0", item.DubShortfallMS)
	}

	// The zero shortfall is omitted from the payload, not serialised as 0
	// (#536); the completed row carries the measured 853000.
	rawRec := historyGet(t, f.mux, "/api/history/muxes")
	var raw struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(rawRec.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode raw mux history: %v", err)
	}
	rawByID := map[int64]map[string]any{}
	for _, item := range raw.Items {
		id, _ := item["id"].(float64)
		rawByID[int64(id)] = item
	}
	if _, ok := rawByID[completed]["dub_shortfall_ms"]; !ok {
		t.Error("completed mux is missing dub_shortfall_ms")
	}
	if value, ok := rawByID[manual]["dub_shortfall_ms"]; ok {
		t.Errorf("covering mux serialises dub_shortfall_ms = %v, want the key absent at zero", value)
	}

	if item := byID[rejected]; item.Reason == store.CancelReasonRejection ||
		!strings.Contains(item.Reason, "rejected") {
		t.Errorf("rejected mux reason = %q, want a sentence, not the code", item.Reason)
	}
	if item := byID[changed]; item.Reason == store.HeldReasonTargetChanged ||
		item.Reason == byID[rejected].Reason || !strings.Contains(item.Reason, "changed") {
		t.Errorf("target-changed mux reason = %q, want its own sentence", item.Reason)
	}
	if item := byID[operator]; item.Reason == store.CancelReasonOperator ||
		item.Reason == byID[rejected].Reason || !strings.Contains(item.Reason, "operator") {
		t.Errorf("operator-cancelled mux reason = %q, want its own sentence", item.Reason)
	}
	if item := byID[blank]; item.Reason != "Cancelled." {
		t.Errorf("blank cancellation reason = %q, want %q", item.Reason, "Cancelled.")
	}
	if item := byID[failed]; item.Reason != muxError || item.ErrorMessage != muxError {
		t.Errorf("failed mux = reason %q error %q, want %q on both", item.Reason, item.ErrorMessage, muxError)
	}
}

// TestHistoryExtractionPayload is test group 3: a completed extraction exposes
// the donor file, its title, archived languages and track count; a failed one
// exposes its error.
func TestHistoryExtractionPayload(t *testing.T) {
	f := newHistoryFixture(t)
	completed := f.seedExtraction(t, "Shrek.donor.mkv", store.ImportCompleted, f.libID, "")
	f.seedArchivedTrack(t, completed, "pl")
	f.seedArchivedTrack(t, completed, "en")
	failed := f.seedExtraction(t, "broken.donor.mkv", store.ImportFailed, 0, "mkvextract: boom")

	page := decodeHistory[ExtractionHistoryItem](t, historyGet(t, f.mux, "/api/history/extractions"))
	byID := map[int64]ExtractionHistoryItem{}
	for _, item := range page.Items {
		byID[item.ID] = item
	}

	got, ok := byID[completed]
	if !ok {
		t.Fatalf("completed extraction %d is not in %v", completed, page.Items)
	}
	if got.Status != string(store.ImportCompleted) || got.DonorFilename != "Shrek.donor.mkv" {
		t.Errorf("completed extraction = status %q donor %q", got.Status, got.DonorFilename)
	}
	if got.MediaTitle != "Fixture" || got.MediaType != "movie" {
		t.Errorf("completed extraction media = %q/%q, want Fixture/movie", got.MediaTitle, got.MediaType)
	}
	if fmt.Sprint(got.Languages) != fmt.Sprint([]string{"en", "pl"}) || got.TrackCount != 2 {
		t.Errorf("completed extraction languages = %v count %d, want [en pl] and 2", got.Languages, got.TrackCount)
	}
	if got.ErrorMessage != "" {
		t.Errorf("completed extraction error = %q, want empty", got.ErrorMessage)
	}

	gotFailed := byID[failed]
	if gotFailed.Status != string(store.ImportFailed) || gotFailed.ErrorMessage != "mkvextract: boom" {
		t.Errorf("failed extraction = status %q error %q", gotFailed.Status, gotFailed.ErrorMessage)
	}
}

// TestHistoryExtractionEpisodeMediaTypeIsSeries pins the wire vocabulary: an
// extraction matched to a Sonarr episode is served as `series`, the same word a
// mux row uses, so the UI labels it SxxEyy instead of falling back to a year.
// arr's own `episode` never reaches the wire.
func TestHistoryExtractionEpisodeMediaTypeIsSeries(t *testing.T) {
	f := newHistoryFixture(t)
	cache := f.seedEpisodeCache(t, 2001, 9, 3, 4)
	episode := f.seedExtraction(t, "The.Office.S03E04.mkv", store.ImportCompleted, cache, "")
	movie := f.seedExtraction(t, "Shrek.donor.mkv", store.ImportCompleted, f.libID, "")

	rec := historyGet(t, f.mux, "/api/history/extractions")
	if body := rec.Body.String(); strings.Contains(body, `"media_type":"episode"`) {
		t.Fatalf("extraction payload still speaks the arr vocabulary: %s", body)
	}
	page := decodeHistory[ExtractionHistoryItem](t, rec)
	byID := map[int64]ExtractionHistoryItem{}
	for _, item := range page.Items {
		byID[item.ID] = item
	}

	got, ok := byID[episode]
	if !ok {
		t.Fatalf("episode extraction %d is not in %v", episode, page.Items)
	}
	if got.MediaType != "series" {
		t.Errorf("episode extraction media_type = %q, want series (not episode, not movie)", got.MediaType)
	}
	if got.SeasonNumber == nil || *got.SeasonNumber != 3 ||
		got.EpisodeNumber == nil || *got.EpisodeNumber != 4 {
		t.Errorf("episode extraction coordinates = %v/%v, want season 3 episode 4",
			got.SeasonNumber, got.EpisodeNumber)
	}
	if got.MediaTitle != "Series" {
		t.Errorf("episode extraction title = %q, want Series", got.MediaTitle)
	}
	if gotMovie := byID[movie]; gotMovie.MediaType != "movie" {
		t.Errorf("movie extraction media_type = %q, want movie unchanged", gotMovie.MediaType)
	}
}

// TestHistoryPaginationContract is test group 4: next_before_id is the last
// returned id, following it yields the next page, and a complete page carries
// no cursor at all.
func TestHistoryPaginationContract(t *testing.T) {
	f := newHistoryFixture(t)
	var seeded []int64
	for i := 0; i < 5; i++ {
		seeded = append(seeded, f.seedExtraction(t, fmt.Sprintf("page-%d.mkv", i), store.ImportCompleted, 0, ""))
	}
	// Seeded ascending; the ledger is newest first.
	var want []int64
	for i := len(seeded) - 1; i >= 0; i-- {
		want = append(want, seeded[i])
	}

	first := decodeHistory[ExtractionHistoryItem](t, historyGet(t, f.mux, "/api/history/extractions?limit=2"))
	if len(first.Items) != 2 {
		t.Fatalf("first page = %v, want 2 rows", first.Items)
	}
	if first.NextBeforeID != first.Items[1].ID {
		t.Fatalf("first page cursor = %d, want last returned id %d", first.NextBeforeID, first.Items[1].ID)
	}
	second := decodeHistory[ExtractionHistoryItem](t, historyGet(t, f.mux,
		fmt.Sprintf("/api/history/extractions?limit=2&before_id=%d", first.NextBeforeID)))
	if len(second.Items) != 2 || second.Items[0].ID >= first.Items[1].ID {
		t.Fatalf("second page = %v after cursor %d, want the next two older rows", second.Items, first.NextBeforeID)
	}
	last := decodeHistory[ExtractionHistoryItem](t, historyGet(t, f.mux,
		fmt.Sprintf("/api/history/extractions?limit=2&before_id=%d", second.NextBeforeID)))
	if len(last.Items) != 1 || last.NextBeforeID != 0 {
		t.Fatalf("last page = %v with cursor %d, want one row and no cursor", last.Items, last.NextBeforeID)
	}

	var walked []int64
	before := int64(0)
	for {
		path := "/api/history/extractions?limit=2"
		if before > 0 {
			path += fmt.Sprintf("&before_id=%d", before)
		}
		page := decodeHistory[ExtractionHistoryItem](t, historyGet(t, f.mux, path))
		for _, item := range page.Items {
			walked = append(walked, item.ID)
		}
		if page.NextBeforeID == 0 {
			break
		}
		before = page.NextBeforeID
	}
	if fmt.Sprint(walked) != fmt.Sprint(want) {
		t.Fatalf("walked ids = %v, want %v (no overlap, no gap)", walked, want)
	}

	// The terminal page must omit the key, not send 0.
	raw := map[string]json.RawMessage{}
	rec := historyGet(t, f.mux, "/api/history/extractions?limit=5")
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode raw page: %v", err)
	}
	if _, ok := raw["next_before_id"]; ok {
		t.Errorf("complete page carries next_before_id: %s", rec.Body)
	}

	// The mux route honours the same contract.
	muxA := f.seed(t, store.SyncJobCompleted)
	muxB := f.seed(t, store.SyncJobCompleted)
	muxFirst := decodeHistory[MuxHistoryItem](t, historyGet(t, f.mux, "/api/history/muxes?limit=1"))
	if len(muxFirst.Items) != 1 || muxFirst.NextBeforeID != muxFirst.Items[0].ID {
		t.Fatalf("mux first page = %v cursor %d, want one row and its id", muxFirst.Items, muxFirst.NextBeforeID)
	}
	muxSecond := decodeHistory[MuxHistoryItem](t, historyGet(t, f.mux,
		fmt.Sprintf("/api/history/muxes?limit=1&before_id=%d", muxFirst.NextBeforeID)))
	if len(muxSecond.Items) != 1 || muxSecond.Items[0].ID != muxA || muxFirst.Items[0].ID != muxB {
		t.Fatalf("mux second page = %v, want the older row %d", muxSecond.Items, muxA)
	}
}

// TestHistoryDefaultLimit pins the default page size to 50 and keeps the
// default page from silently truncating: it carries a cursor.
func TestHistoryDefaultLimit(t *testing.T) {
	f := newHistoryFixture(t)
	for i := 0; i < 55; i++ {
		f.seedExtraction(t, fmt.Sprintf("bulk-%02d.mkv", i), store.ImportCompleted, 0, "")
	}
	page := decodeHistory[ExtractionHistoryItem](t, historyGet(t, f.mux, "/api/history/extractions"))
	if len(page.Items) != 50 {
		t.Fatalf("default page = %d rows, want 50", len(page.Items))
	}
	if page.NextBeforeID != page.Items[49].ID {
		t.Fatalf("default page cursor = %d, want %d", page.NextBeforeID, page.Items[49].ID)
	}
	next := decodeHistory[ExtractionHistoryItem](t, historyGet(t, f.mux,
		fmt.Sprintf("/api/history/extractions?before_id=%d", page.NextBeforeID)))
	if len(next.Items) != 5 || next.NextBeforeID != 0 {
		t.Fatalf("second default page = %d rows cursor %d, want the remaining 5 and no cursor",
			len(next.Items), next.NextBeforeID)
	}
}

// TestHistoryRoutesAreAdmin is test group 5: both routes are mounted by
// RegisterRoutes, and with no RequireAdmin they answer 503 instead of running
// unauthenticated.
func TestHistoryRoutesAreAdmin(t *testing.T) {
	f := newFixture(t)
	mux := http.NewServeMux()
	RegisterRoutes(mux, Dependencies{DB: f.db.DB})
	for _, path := range []string{"/api/history/extractions", "/api/history/muxes"} {
		if rec := historyGet(t, mux, path); rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("GET %s with nil RequireAdmin = %d %s, want 503", path, rec.Code, rec.Body)
		}
		if rec := historyGet(t, f.mux, path); rec.Code != http.StatusOK {
			t.Fatalf("GET %s through RegisterRoutes = %d %s, want 200", path, rec.Code, rec.Body)
		}
	}
}
