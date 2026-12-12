package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"testing"
)

// seedHistoryCacheRow inserts one arr_library_cache row of either media type and
// returns its id. seriesID is ignored for a movie; season/episode are nil for a
// movie too.
func seedHistoryCacheRow(t *testing.T, st *Store, instanceID, externalID int64, mediaType, title string, seriesID int64, season, episode *int) int64 {
	t.Helper()
	res, err := st.DB.Exec(`
		INSERT INTO arr_library_cache
		    (arr_instance_id, media_type, external_item_id, series_id, title, year,
		     season_number, episode_number, target_file_path, eligibility_status)
		VALUES (?, ?, ?, NULLIF(?, 0), ?, 2001, ?, ?, ?, 'eligible')`,
		instanceID, mediaType, externalID, seriesID, title, season, episode,
		filepath.Join("/media", title+".mkv"))
	if err != nil {
		t.Fatalf("insert history cache row %s: %v", title, err)
	}
	id, _ := res.LastInsertId()
	return id
}

// seedHistoryQueueRow inserts one import_queue row in status with an optional
// match, selection and error, and returns its id. name keeps the UNIQUE
// source_file_path distinct per row.
func seedHistoryQueueRow(t *testing.T, st *Store, name string, status ImportStatus, selection string, cacheID int64, errorMessage string) int64 {
	t.Helper()
	if selection == "" {
		selection = "[]"
	}
	res, err := st.DB.Exec(`
		INSERT INTO import_queue
		    (source_file_path, filename, file_size, status, error_message,
		     matched_library_cache_id, selected_exports_json)
		VALUES (?, ?, 1024, ?, NULLIF(?, ''), NULLIF(?, 0), ?)`,
		filepath.Join("/watch", name), name, string(status), errorMessage, cacheID, selection)
	if err != nil {
		t.Fatalf("insert history queue row %s: %v", name, err)
	}
	id, _ := res.LastInsertId()
	return id
}

// seedHistoryArchivedTrack archives one audio track linked to a queue row, the
// post-0012 shape the extraction rows report languages from.
func seedHistoryArchivedTrack(t *testing.T, st *Store, queueID int64, lang string) int64 {
	t.Helper()
	res, err := st.DB.Exec(
		`INSERT INTO vault_media (media_type, title, vault_folder_path) VALUES ('movie', ?, ?)`,
		"donor", filepath.Join("/vault", fmt.Sprintf("q%d", queueID)))
	if err != nil {
		t.Fatalf("insert archived media: %v", err)
	}
	mediaID, _ := res.LastInsertId()
	res, err = st.DB.Exec(`
		INSERT INTO audio_tracks
		    (vault_media_id, import_queue_id, group_uuid, lang_iso2, variant,
		     file_path, sha256, codec, channels, channel_count)
		VALUES (?, ?, ?, ?, 'dubbing', ?, 'sha', 'pcm_s16le', '2.0', 2)`,
		mediaID, queueID, fmt.Sprintf("group-%d-%s", queueID, lang), lang,
		filepath.Join("/vault", fmt.Sprintf("q%d.%s.mka", queueID, lang)))
	if err != nil {
		t.Fatalf("insert archived track: %v", err)
	}
	id, _ := res.LastInsertId()
	return id
}

// historyIDs projects the page's ids for order-preserving assertions.
func extractionHistoryIDs(page ExtractionHistoryPage) []int64 {
	ids := make([]int64, len(page.Items))
	for i, row := range page.Items {
		ids[i] = row.ID
	}
	return ids
}

func muxHistoryIDs(page MuxHistoryPage) []int64 {
	ids := make([]int64, len(page.Items))
	for i, row := range page.Items {
		ids[i] = row.ID
	}
	return ids
}

// TestExtractionHistoryOnlyTerminalOutcomes pins the extraction tab to the two
// terminal outcomes. ignored is a rejection, not an extraction, and the live
// states never reach the ledger.
func TestExtractionHistoryOnlyTerminalOutcomes(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	seedHistoryQueueRow(t, st, "pending.mkv", ImportPendingApproval, "", 0, "")
	seedHistoryQueueRow(t, st, "extracting.mkv", ImportExtracting, "", 0, "")
	completed := seedHistoryQueueRow(t, st, "completed.mkv", ImportCompleted, "", 0, "")
	seedHistoryQueueRow(t, st, "ignored.mkv", ImportIgnored, "", 0, "")
	failed := seedHistoryQueueRow(t, st, "failed.mkv", ImportFailed, "", 0, "mkvextract: boom")

	page, err := st.ListExtractionHistory(ctx, HistoryQuery{})
	if err != nil {
		t.Fatalf("ListExtractionHistory: %v", err)
	}
	want := []int64{failed, completed}
	if got := extractionHistoryIDs(page); !reflect.DeepEqual(got, want) {
		t.Fatalf("extraction ids = %v, want %v (newest first, terminal only)", got, want)
	}
	if page.NextBeforeID != 0 {
		t.Errorf("NextBeforeID = %d, want 0 on a complete page", page.NextBeforeID)
	}
}

// TestExtractionHistoryKeysetPagination walks id DESC two at a time: no overlap,
// no gap, and the cursor is absent on the last page.
func TestExtractionHistoryKeysetPagination(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	ids := make([]int64, 0, 5)
	for i := 0; i < 5; i++ {
		ids = append(ids, seedHistoryQueueRow(t, st, fmt.Sprintf("file-%d.mkv", i), ImportCompleted, "", 0, ""))
	}
	// ids is ascending; the ledger is newest first.
	wantAll := []int64{ids[4], ids[3], ids[2], ids[1], ids[0]}

	var got []int64
	before := int64(0)
	for pageNo := 0; ; pageNo++ {
		page, err := st.ListExtractionHistory(ctx, HistoryQuery{BeforeID: before, Limit: 2})
		if err != nil {
			t.Fatalf("page %d: %v", pageNo, err)
		}
		got = append(got, extractionHistoryIDs(page)...)
		if len(page.Items) == 0 {
			break
		}
		if page.NextBeforeID == 0 {
			break
		}
		before = page.NextBeforeID
	}
	if !reflect.DeepEqual(got, wantAll) {
		t.Fatalf("paged ids = %v, want %v", got, wantAll)
	}

	// First page: last returned id is the cursor, not the extra fetched row.
	first, err := st.ListExtractionHistory(ctx, HistoryQuery{Limit: 2})
	if err != nil {
		t.Fatalf("first page: %v", err)
	}
	if first.NextBeforeID != wantAll[1] {
		t.Fatalf("first page NextBeforeID = %d, want %d", first.NextBeforeID, wantAll[1])
	}
	// The final page carries no cursor.
	last, err := st.ListExtractionHistory(ctx, HistoryQuery{BeforeID: wantAll[3], Limit: 2})
	if err != nil {
		t.Fatalf("last page: %v", err)
	}
	if len(last.Items) != 1 || last.NextBeforeID != 0 {
		t.Fatalf("last page = %v, NextBeforeID %d; want one row and no cursor",
			extractionHistoryIDs(last), last.NextBeforeID)
	}
}

// TestExtractionHistoryPerFileFilters covers the detail-page reads: one cache
// row or every episode cache row of one Sonarr series, never a same-titled movie.
func TestExtractionHistoryPerFileFilters(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	instance := insertArrInstance(t, st)
	season, episode := 1, 1
	movieA := seedHistoryCacheRow(t, st, instance, 1, "movie", "Shrek", 0, nil, nil)
	movieB := seedHistoryCacheRow(t, st, instance, 2, "movie", "Shrek", 0, nil, nil)
	ep7a := seedHistoryCacheRow(t, st, instance, 100, "episode", "Shrek", 7, &season, &episode)
	ep7b := seedHistoryCacheRow(t, st, instance, 101, "episode", "Shrek", 7, &season, &episode)
	ep8 := seedHistoryCacheRow(t, st, instance, 200, "episode", "Shrek", 8, &season, &episode)

	qA1 := seedHistoryQueueRow(t, st, "a1.mkv", ImportCompleted, "", movieA, "")
	qA2 := seedHistoryQueueRow(t, st, "a2.mkv", ImportFailed, "", movieA, "")
	qB := seedHistoryQueueRow(t, st, "b.mkv", ImportCompleted, "", movieB, "")
	q7a := seedHistoryQueueRow(t, st, "7a.mkv", ImportCompleted, "", ep7a, "")
	q7b := seedHistoryQueueRow(t, st, "7b.mkv", ImportCompleted, "", ep7b, "")
	q8 := seedHistoryQueueRow(t, st, "8.mkv", ImportCompleted, "", ep8, "")

	byFile, err := st.ListExtractionHistory(ctx, HistoryQuery{LibraryCacheID: movieA})
	if err != nil {
		t.Fatalf("filter by library_cache_id: %v", err)
	}
	if got, want := extractionHistoryIDs(byFile), []int64{qA2, qA1}; !reflect.DeepEqual(got, want) {
		t.Fatalf("library_cache_id=%d ids = %v, want %v", movieA, got, want)
	}

	bySeries, err := st.ListExtractionHistory(ctx, HistoryQuery{SeriesID: 7})
	if err != nil {
		t.Fatalf("filter by series_id: %v", err)
	}
	if got, want := extractionHistoryIDs(bySeries), []int64{q7b, q7a}; !reflect.DeepEqual(got, want) {
		t.Fatalf("series_id=7 ids = %v, want %v (episode rows only)", got, want)
	}
	for _, id := range extractionHistoryIDs(bySeries) {
		if id == qB || id == q8 {
			t.Fatalf("series_id=7 swept in row %d", id)
		}
	}
}

// TestExtractionHistoryLanguages covers the three language shapes: linked
// archived tracks, the pre-0012 selection fallback, and a failed row that
// reports what it attempted.
func TestExtractionHistoryLanguages(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	archived := seedHistoryQueueRow(t, st, "archived.mkv", ImportCompleted, "", 0, "")
	seedHistoryArchivedTrack(t, st, archived, "pl")
	seedHistoryArchivedTrack(t, st, archived, "en")

	pre0012 := seedHistoryQueueRow(t, st, "legacy.mkv", ImportCompleted,
		`[{"stream_index":1,"lang_iso2":"pl"},{"stream_index":2,"lang_iso2":"pl"},{"stream_index":3,"lang_iso2":"de"}]`, 0, "")

	failed := seedHistoryQueueRow(t, st, "failed.mkv", ImportFailed,
		`[{"stream_index":1,"lang_iso2":"fr"},{"stream_index":2,"lang_iso2":"it"}]`, 0, "mkvextract: boom")

	page, err := st.ListExtractionHistory(ctx, HistoryQuery{})
	if err != nil {
		t.Fatalf("ListExtractionHistory: %v", err)
	}
	byID := map[int64]ExtractionHistoryRow{}
	for _, row := range page.Items {
		byID[row.ID] = row
	}

	if row := byID[archived]; !reflect.DeepEqual(row.Languages, []string{"en", "pl"}) || row.TrackCount != 2 {
		t.Errorf("archived row = languages %v, count %d; want [en pl] and 2", row.Languages, row.TrackCount)
	}
	if row := byID[pre0012]; !reflect.DeepEqual(row.Languages, []string{"pl", "de"}) || row.TrackCount != 3 {
		t.Errorf("pre-0012 row = languages %v, count %d; want [pl de] and 3 from the selection", row.Languages, row.TrackCount)
	}
	if row := byID[failed]; !reflect.DeepEqual(row.Languages, []string{"fr", "it"}) || row.TrackCount != 2 {
		t.Errorf("failed row = languages %v, count %d; want the attempted [fr it] and 2", row.Languages, row.TrackCount)
	}
	if row := byID[failed]; row.ErrorMessage != "mkvextract: boom" {
		t.Errorf("failed row error = %q, want the stored error", row.ErrorMessage)
	}
	if row := byID[archived]; row.Status != ImportCompleted || row.DonorFilename != "archived.mkv" {
		t.Errorf("archived row = %q/%q, want completed/archived.mkv", row.Status, row.DonorFilename)
	}
}

// TestMuxHistoryOnlyTerminalStatuses seeds every persisted job status and pins
// the ledger to the three terminal ones, newest id first.
func TestMuxHistoryOnlyTerminalStatuses(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()
	dir := t.TempDir()

	ids := map[SyncJobStatus]int64{}
	for i, status := range allSyncJobStatuses() {
		name := fmt.Sprintf("job-%d", i)
		ids[status] = seedQueueJob(t, st, dir, name, "Shrek", nil, nil, "pl", status)
	}

	page, err := st.ListMuxHistory(ctx, HistoryQuery{})
	if err != nil {
		t.Fatalf("ListMuxHistory: %v", err)
	}
	want := []int64{ids[SyncJobCancelled], ids[SyncJobFailed], ids[SyncJobCompleted]}
	if got := muxHistoryIDs(page); !reflect.DeepEqual(got, want) {
		t.Fatalf("mux ids = %v, want %v (terminal only, newest first)", got, want)
	}
	for _, row := range page.Items {
		switch row.Status {
		case SyncJobCompleted, SyncJobFailed, SyncJobCancelled:
		default:
			t.Fatalf("mux history returned non-terminal %q", row.Status)
		}
	}
}

// TestMuxHistoryCarriesDubShortfall pins #536's durable surface: a completed
// mux whose report recorded application.dub_shortfall_ms reads it forever, and a
// row without the key reads 0 (old rows are never backfilled).
func TestMuxHistoryCarriesDubShortfall(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()
	dir := t.TempDir()

	short := seedQueueJob(t, st, dir, "short", "Shrek", nil, nil, "pl", SyncJobCompleted)
	covering := seedQueueJob(t, st, dir, "covering", "Shrek", nil, nil, "pl", SyncJobCompleted)
	if _, err := st.DB.Exec(
		`UPDATE sync_mux_jobs SET checkpoints_json = ? WHERE id = ?`,
		`{"verdict":"ok","application":{"mode":"copy","dub_shortfall_ms":853000}}`, short); err != nil {
		t.Fatalf("record short report: %v", err)
	}
	if _, err := st.DB.Exec(
		`UPDATE sync_mux_jobs SET checkpoints_json = ? WHERE id = ?`,
		`{"verdict":"ok","application":{"mode":"copy","note":"copied untouched"}}`, covering); err != nil {
		t.Fatalf("record covering report: %v", err)
	}

	page, err := st.ListMuxHistory(ctx, HistoryQuery{})
	if err != nil {
		t.Fatalf("ListMuxHistory: %v", err)
	}
	byID := map[int64]MuxHistoryRow{}
	for _, row := range page.Items {
		byID[row.ID] = row
	}
	if got := byID[short].DubShortfallMS; got != 853000 {
		t.Errorf("short row DubShortfallMS = %d, want 853000", got)
	}
	if got := byID[covering].DubShortfallMS; got != 0 {
		t.Errorf("covering row DubShortfallMS = %d, want 0", got)
	}
}

// TestMuxHistoryPerFileFilters is the same matrix on the mux side.
func TestMuxHistoryPerFileFilters(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()
	dir := t.TempDir()

	instance := insertArrInstance(t, st)
	season, episode := 1, 1
	movieA := seedHistoryCacheRow(t, st, instance, 1, "movie", "Shrek", 0, nil, nil)
	movieB := seedHistoryCacheRow(t, st, instance, 2, "movie", "Shrek 2", 0, nil, nil)
	ep7a := seedHistoryCacheRow(t, st, instance, 100, "episode", "Shrek", 7, &season, &episode)
	ep7b := seedHistoryCacheRow(t, st, instance, 101, "episode", "Shrek", 7, &season, &episode)
	ep8 := seedHistoryCacheRow(t, st, instance, 200, "episode", "Shrek", 8, &season, &episode)

	seed := func(name string, status SyncJobStatus, cacheID int64) int64 {
		id := seedQueueJob(t, st, dir, name, name, nil, nil, "pl", status)
		if _, err := st.DB.Exec(
			`UPDATE sync_mux_jobs SET target_library_cache_id = ? WHERE id = ?`, cacheID, id); err != nil {
			t.Fatalf("link job %s: %v", name, err)
		}
		return id
	}
	jA1 := seed("a1", SyncJobCompleted, movieA)
	jA2 := seed("a2", SyncJobFailed, movieA)
	seed("b", SyncJobCompleted, movieB)
	j7a := seed("7a", SyncJobCompleted, ep7a)
	j7b := seed("7b", SyncJobFailed, ep7b)
	seed("8", SyncJobCompleted, ep8)

	byFile, err := st.ListMuxHistory(ctx, HistoryQuery{LibraryCacheID: movieA})
	if err != nil {
		t.Fatalf("filter by library_cache_id: %v", err)
	}
	if got, want := muxHistoryIDs(byFile), []int64{jA2, jA1}; !reflect.DeepEqual(got, want) {
		t.Fatalf("library_cache_id=%d ids = %v, want %v", movieA, got, want)
	}

	bySeries, err := st.ListMuxHistory(ctx, HistoryQuery{SeriesID: 7})
	if err != nil {
		t.Fatalf("filter by series_id: %v", err)
	}
	if got, want := muxHistoryIDs(bySeries), []int64{j7b, j7a}; !reflect.DeepEqual(got, want) {
		t.Fatalf("series_id=7 ids = %v, want %v", got, want)
	}
}

// TestHistorySurvivesDeletedCacheRow pins the documented attribution gap: the
// global ledger keeps the event after arr deletes the cache row, while the
// per-file filter can no longer find it.
func TestHistorySurvivesDeletedCacheRow(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()
	dir := t.TempDir()

	instance := insertArrInstance(t, st)
	cacheID := seedHistoryCacheRow(t, st, instance, 1, "movie", "Shrek", 0, nil, nil)

	extraction := seedHistoryQueueRow(t, st, "Shrek.PL.DUB.mkv", ImportCompleted, "", cacheID, "")

	mux := seedQueueJob(t, st, dir, "mux", "Shrek", nil, nil, "pl", SyncJobCompleted)
	if _, err := st.DB.Exec(
		`UPDATE sync_mux_jobs SET target_library_cache_id = ? WHERE id = ?`, cacheID, mux); err != nil {
		t.Fatalf("link mux job: %v", err)
	}

	if _, err := st.DB.Exec(`DELETE FROM arr_library_cache WHERE id = ?`, cacheID); err != nil {
		t.Fatalf("delete cache row: %v", err)
	}
	var stillLinked sql.NullInt64
	if err := st.DB.QueryRow(
		`SELECT matched_library_cache_id FROM import_queue WHERE id = ?`, extraction).Scan(&stillLinked); err != nil {
		t.Fatalf("read extraction link: %v", err)
	}
	if stillLinked.Valid {
		t.Fatalf("matched_library_cache_id = %d after delete, want NULL (ON DELETE SET NULL)", stillLinked.Int64)
	}

	extractions, err := st.ListExtractionHistory(ctx, HistoryQuery{})
	if err != nil {
		t.Fatalf("global extraction list: %v", err)
	}
	if len(extractions.Items) != 1 {
		t.Fatalf("global extraction rows = %d, want the event to survive", len(extractions.Items))
	}
	if row := extractions.Items[0]; row.MediaTitle != "Shrek.PL.DUB.mkv" {
		t.Errorf("unattributed extraction title = %q, want the donor filename", row.MediaTitle)
	}

	muxes, err := st.ListMuxHistory(ctx, HistoryQuery{})
	if err != nil {
		t.Fatalf("global mux list: %v", err)
	}
	if len(muxes.Items) != 1 {
		t.Fatalf("global mux rows = %d, want the event to survive", len(muxes.Items))
	}
	if row := muxes.Items[0]; row.MediaTitle != "Shrek" {
		t.Errorf("unattributed mux title = %q, want the vault title", row.MediaTitle)
	}

	perFile, err := st.ListExtractionHistory(ctx, HistoryQuery{LibraryCacheID: cacheID})
	if err != nil {
		t.Fatalf("per-file extraction list: %v", err)
	}
	if len(perFile.Items) != 0 {
		t.Errorf("per-file extraction rows = %d, want 0 without an attribution", len(perFile.Items))
	}
	perFileMux, err := st.ListMuxHistory(ctx, HistoryQuery{LibraryCacheID: cacheID})
	if err != nil {
		t.Fatalf("per-file mux list: %v", err)
	}
	if len(perFileMux.Items) != 0 {
		t.Errorf("per-file mux rows = %d, want 0 without an attribution", len(perFileMux.Items))
	}
}

// TestMuxHistorySourceFilter pins the provenance split: a job with no
// origin_queue_id is manual, one with an origin is automatic, and the filter
// narrows to either side across pages.
func TestMuxHistorySourceFilter(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()
	dir := t.TempDir()

	origin := seedHistoryQueueRow(t, st, "origin.mkv", ImportCompleted, "", 0, "")
	automatic := seedQueueJob(t, st, dir, "automatic", "Shrek", nil, nil, "pl", SyncJobCompleted)
	manualA := seedQueueJob(t, st, dir, "manual-a", "Shrek", nil, nil, "pl", SyncJobCompleted)
	manualB := seedQueueJob(t, st, dir, "manual-b", "Shrek", nil, nil, "pl", SyncJobCompleted)
	if _, err := st.DB.Exec(`UPDATE sync_mux_jobs SET origin_queue_id = ? WHERE id = ?`,
		origin, automatic); err != nil {
		t.Fatalf("link automatic origin: %v", err)
	}

	all, err := st.ListMuxHistory(ctx, HistoryQuery{})
	if err != nil {
		t.Fatalf("unfiltered mux history: %v", err)
	}
	if got, want := muxHistoryIDs(all), []int64{manualB, manualA, automatic}; !reflect.DeepEqual(got, want) {
		t.Fatalf("unfiltered ids = %v, want %v", got, want)
	}
	manualFlags := map[int64]bool{}
	for _, row := range all.Items {
		manualFlags[row.ID] = row.Manual
	}
	if manualFlags[automatic] {
		t.Errorf("job %d with an origin reads manual", automatic)
	}
	for _, id := range []int64{manualA, manualB} {
		if !manualFlags[id] {
			t.Errorf("job %d without an origin reads automatic", id)
		}
	}

	bySource := map[string][]int64{}
	for _, source := range []string{"automatic", "manual"} {
		page, err := st.ListMuxHistory(ctx, HistoryQuery{Source: source})
		if err != nil {
			t.Fatalf("source=%s: %v", source, err)
		}
		bySource[source] = muxHistoryIDs(page)
	}
	if got, want := bySource["automatic"], []int64{automatic}; !reflect.DeepEqual(got, want) {
		t.Errorf("automatic ids = %v, want %v", got, want)
	}
	if got, want := bySource["manual"], []int64{manualB, manualA}; !reflect.DeepEqual(got, want) {
		t.Errorf("manual ids = %v, want %v", got, want)
	}

	// The filter survives the cursor: without it, the second page would show
	// the automatic row instead of the older manual one.
	first, err := st.ListMuxHistory(ctx, HistoryQuery{Source: "manual", Limit: 1})
	if err != nil {
		t.Fatalf("manual first page: %v", err)
	}
	if len(first.Items) != 1 || first.Items[0].ID != manualB || first.NextBeforeID != manualB {
		t.Fatalf("manual first page = %v cursor %d, want row %d and its cursor",
			muxHistoryIDs(first), first.NextBeforeID, manualB)
	}
	second, err := st.ListMuxHistory(ctx, HistoryQuery{Source: "manual", BeforeID: first.NextBeforeID, Limit: 1})
	if err != nil {
		t.Fatalf("manual second page: %v", err)
	}
	if got, want := muxHistoryIDs(second), []int64{manualA}; !reflect.DeepEqual(got, want) || second.NextBeforeID != 0 {
		t.Fatalf("manual second page = %v cursor %d, want %v and no cursor", got, second.NextBeforeID, want)
	}

	if _, err := st.ListMuxHistory(ctx, HistoryQuery{Source: "nonsense"}); !errors.Is(err, ErrHistoryQuery) {
		t.Errorf("unknown source error = %v, want ErrHistoryQuery", err)
	}
	if _, err := st.ListExtractionHistory(ctx, HistoryQuery{Source: "manual"}); !errors.Is(err, ErrHistoryQuery) {
		t.Errorf("extraction source error = %v, want ErrHistoryQuery", err)
	}
}

// TestHistoryStatusFilterValidation pins that an unknown or non-terminal status
// is refused instead of silently treated as "no filter", and that the two id
// filters cannot be combined.
func TestHistoryStatusFilterValidation(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	for _, status := range []string{"ignored", "pending_approval", "extracting", "scanning", "bogus"} {
		t.Run("extraction/"+status, func(t *testing.T) {
			if _, err := st.ListExtractionHistory(ctx, HistoryQuery{Status: status}); !errors.Is(err, ErrHistoryQuery) {
				t.Fatalf("status %q error = %v, want ErrHistoryQuery", status, err)
			}
		})
	}
	for _, status := range []string{"queued", "held", "analyzing", "ready_for_review", "muxing", "running", "done", "bogus"} {
		t.Run("mux/"+status, func(t *testing.T) {
			if _, err := st.ListMuxHistory(ctx, HistoryQuery{Status: status}); !errors.Is(err, ErrHistoryQuery) {
				t.Fatalf("status %q error = %v, want ErrHistoryQuery", status, err)
			}
		})
	}

	for _, tc := range []struct {
		name  string
		query HistoryQuery
	}{
		{"both id filters", HistoryQuery{LibraryCacheID: 1, SeriesID: 1}},
		{"negative cache id", HistoryQuery{LibraryCacheID: -1}},
		{"negative series id", HistoryQuery{SeriesID: -1}},
		{"negative before_id", HistoryQuery{BeforeID: -1}},
		{"limit over max", HistoryQuery{Limit: 201}},
		{"negative limit", HistoryQuery{Limit: -1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := st.ListExtractionHistory(ctx, tc.query); !errors.Is(err, ErrHistoryQuery) {
				t.Fatalf("extraction %s error = %v, want ErrHistoryQuery", tc.name, err)
			}
			if _, err := st.ListMuxHistory(ctx, tc.query); !errors.Is(err, ErrHistoryQuery) {
				t.Fatalf("mux %s error = %v, want ErrHistoryQuery", tc.name, err)
			}
		})
	}

	// The admitted statuses stay admitted.
	if _, err := st.ListExtractionHistory(ctx, HistoryQuery{Status: "completed"}); err != nil {
		t.Fatalf("extraction completed: %v", err)
	}
	if _, err := st.ListExtractionHistory(ctx, HistoryQuery{Status: "failed"}); err != nil {
		t.Fatalf("extraction failed: %v", err)
	}
	for _, status := range []string{"completed", "failed", "cancelled"} {
		if _, err := st.ListMuxHistory(ctx, HistoryQuery{Status: status}); err != nil {
			t.Fatalf("mux %s: %v", status, err)
		}
	}
}
