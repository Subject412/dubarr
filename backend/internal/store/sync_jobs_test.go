package store

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

// TestSyncJobOutputPathPersists covers migration 0003 and the job projection:
// the recorded publish destination is read back by SyncJobByID and can be
// cleared again.

func TestSyncJobOutputPathPersists(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	// The column is a forward migration, not part of schema.sql's 0001 mirror.
	var columns int
	if err := st.DB.QueryRow(
		`SELECT count(*) FROM pragma_table_info('sync_mux_jobs') WHERE name = 'output_path'`,
	).Scan(&columns); err != nil {
		t.Fatalf("inspect sync_mux_jobs: %v", err)
	}
	if columns != 1 {
		t.Fatalf("sync_mux_jobs.output_path columns = %d, want 1 (migration 0003)", columns)
	}

	res, err := st.DB.Exec(
		`INSERT INTO vault_media (media_type, title, vault_folder_path) VALUES ('movie', 'M', ?)`, dir)
	if err != nil {
		t.Fatalf("insert vault media: %v", err)
	}
	mediaID, _ := res.LastInsertId()
	res, err = st.DB.Exec(`
		INSERT INTO audio_tracks
			(vault_media_id, group_uuid, lang_iso2, variant, file_path, sha256,
			 codec, channels, channel_count)
		VALUES (?, 'group-1', 'pl', 'dubbing', ?, 'sha', 'pcm_s16le', '2.0', 2)`,
		mediaID, filepath.Join(dir, "track.pl.mka"))
	if err != nil {
		t.Fatalf("insert audio track: %v", err)
	}
	trackID, _ := res.LastInsertId()
	res, err = st.DB.Exec(`
		INSERT INTO sync_mux_jobs (target_track_id, target_video_path, target_lang_iso2, status)
		VALUES (?, ?, 'pl', 'queued')`, trackID, filepath.Join(dir, "Movie.mkv"))
	if err != nil {
		t.Fatalf("insert sync job: %v", err)
	}
	jobID, _ := res.LastInsertId()

	rec, ok, err := st.SyncJobByID(ctx, jobID)
	if err != nil || !ok {
		t.Fatalf("SyncJobByID = %v/%v", ok, err)
	}
	if rec.OutputPath != "" {
		t.Fatalf("fresh output_path = %q, want empty", rec.OutputPath)
	}

	const output = "/outputs/Movie (2021).dubarr.mkv"
	if err := st.SetSyncJobOutputPath(ctx, jobID, output); err != nil {
		t.Fatalf("SetSyncJobOutputPath: %v", err)
	}
	rec, ok, err = st.SyncJobByID(ctx, jobID)
	if err != nil || !ok {
		t.Fatalf("SyncJobByID after set = %v/%v", ok, err)
	}
	if rec.OutputPath != output {
		t.Errorf("output_path = %q, want %q", rec.OutputPath, output)
	}

	if err := st.SetSyncJobOutputPath(ctx, jobID, ""); err != nil {
		t.Fatalf("clear output path: %v", err)
	}
	if rec, _, _ = st.SyncJobByID(ctx, jobID); rec.OutputPath != "" {
		t.Errorf("output_path = %q, want empty after clear", rec.OutputPath)
	}

	if err := st.SetSyncJobOutputPath(ctx, jobID+999, output); err == nil {
		t.Error("SetSyncJobOutputPath accepted a missing job")
	}
}

// TestLibraryCacheJobTargetCarriesArrMetadata wires the mux re-check: the job
// projection must carry the arr tag labels and canonical root folder from
// arr_library_cache so gate source_mode=arr/both can decide, and a legacy row
// with no tag snapshot must decode as empty rather than error.
func TestLibraryCacheJobTargetCarriesArrMetadata(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	res, err := st.DB.Exec(
		`INSERT INTO arr_instances (name, type, base_url, api_key_enc, api_key_last4, enabled) VALUES ('Radarr', 'radarr', 'http://radarr', x'00', 'abcd', 1)`)
	if err != nil {
		t.Fatalf("insert arr instance: %v", err)
	}
	instanceID, _ := res.LastInsertId()
	if _, err := st.SyncLibraryCache(ctx, instanceID, []LibraryCacheItem{{
		MediaType:         "movie",
		ExternalItemID:    7,
		Title:             "Shrek",
		TargetFilePath:    "/media/movies/Shrek/Shrek.mkv",
		RootFolderPath:    "/media/movies",
		ArrTagIDs:         []int64{1, 4},
		ArrTagLabels:      []string{"dub", "Polish Dubbing"},
		EligibilityStatus: "eligible",
	}}); err != nil {
		t.Fatalf("SyncLibraryCache: %v", err)
	}
	var id int64
	if err := st.DB.QueryRow(`SELECT id FROM arr_library_cache`).Scan(&id); err != nil {
		t.Fatalf("read cache id: %v", err)
	}
	got, ok, err := st.LibraryCacheJobTargetByID(ctx, id)
	if err != nil || !ok {
		t.Fatalf("LibraryCacheJobTargetByID = %v/%v", ok, err)
	}
	if len(got.ArrTagLabels) != 2 || got.ArrTagLabels[1] != "Polish Dubbing" || got.RootFolderPath != "/media/movies" {
		t.Errorf("job target arr metadata = %+v, want labels and root folder", got)
	}
}

// TestSyncJobAnalysisSourcePersists covers migration 0007 and the job
// projection: both columns exist on a fresh database, a new row has no mode,
// RecordSyncJobReport records what the job did, and a later record overwrites
// it (the worker writes the row again after the mux).
func TestSyncJobAnalysisSourcePersists(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	// Forward migrations, not part of schema.sql's 0001 mirror.
	for _, column := range []string{"analysis_source", "analysis_fallback"} {
		var columns int
		if err := st.DB.QueryRow(
			`SELECT count(*) FROM pragma_table_info('sync_mux_jobs') WHERE name = ?`, column,
		).Scan(&columns); err != nil {
			t.Fatalf("inspect sync_mux_jobs.%s: %v", column, err)
		}
		if columns != 1 {
			t.Fatalf("sync_mux_jobs.%s columns = %d, want 1 (migration 0007)", column, columns)
		}
	}

	jobID := insertAnalysisJob(t, st, dir)
	rec, ok, err := st.SyncJobByID(ctx, jobID)
	if err != nil || !ok {
		t.Fatalf("SyncJobByID = %v/%v", ok, err)
	}
	if rec.AnalysisSource != "" || rec.AnalysisFallback != "" {
		t.Fatalf("fresh row analysis = %q/%q, want empty", rec.AnalysisSource, rec.AnalysisFallback)
	}

	if err := st.RecordSyncJobReport(ctx, jobID, "same_lang_reference", 120, 0, nil, "", "windows", ""); err != nil {
		t.Fatalf("RecordSyncJobReport: %v", err)
	}
	rec, _, err = st.SyncJobByID(ctx, jobID)
	if err != nil {
		t.Fatalf("SyncJobByID after finish: %v", err)
	}
	if rec.AnalysisSource != "windows" || rec.AnalysisFallback != "" {
		t.Errorf("analysis = %q/%q, want windows/empty", rec.AnalysisSource, rec.AnalysisFallback)
	}

	// The worker finishes the row again after the mux; the mode must survive it.
	if err := st.RecordSyncJobReport(ctx, jobID, "same_lang_reference", 120, 0, nil, "", "full", "2-suspect-windows"); err != nil {
		t.Fatalf("RecordSyncJobReport (worker): %v", err)
	}
	rec, _, err = st.SyncJobByID(ctx, jobID)
	if err != nil {
		t.Fatalf("SyncJobByID after worker finish: %v", err)
	}
	if rec.AnalysisSource != "full" || rec.AnalysisFallback != "2-suspect-windows" {
		t.Errorf("analysis = %q/%q, want full/2-suspect-windows", rec.AnalysisSource, rec.AnalysisFallback)
	}

	// An empty mode is stored as NULL, so a job without one reads the same as a
	// row that predates the column.
	if err := st.RecordSyncJobReport(ctx, jobID, "same_lang_reference", 120, 0, nil, "", "", ""); err != nil {
		t.Fatalf("RecordSyncJobReport (cleared): %v", err)
	}
	rec, _, err = st.SyncJobByID(ctx, jobID)
	if err != nil {
		t.Fatalf("SyncJobByID after clear: %v", err)
	}
	if rec.AnalysisSource != "" || rec.AnalysisFallback != "" {
		t.Errorf("analysis = %q/%q, want empty after clear", rec.AnalysisSource, rec.AnalysisFallback)
	}
}

// TestRecordSyncJobReportPreservesStatus pins the split: recording a report is
// not a lifecycle move, so neither the analysis write nor the worker's write
// after the mux changes the row's status.
func TestRecordSyncJobReportPreservesStatus(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	jobID := insertJobInStatus(t, st, SyncJobAnalyzing)
	report := map[string]any{"verdict": "ok", "sync_method": "same_lang_reference"}
	if err := st.RecordSyncJobReport(ctx, jobID, "same_lang_reference", 1200, 0, report, "", "windows", ""); err != nil {
		t.Fatalf("RecordSyncJobReport: %v", err)
	}
	rec, ok, err := st.SyncJobByID(ctx, jobID)
	if err != nil || !ok {
		t.Fatalf("SyncJobByID = %v/%v", ok, err)
	}
	if rec.Status != SyncJobAnalyzing {
		t.Fatalf("status after recording the analysis report = %q, want %q", rec.Status, SyncJobAnalyzing)
	}
	if rec.SyncMethod != "same_lang_reference" || rec.CalculatedOffsetMS != 1200 ||
		rec.AnalysisSource != "windows" || rec.AnalysisFallback != "" || rec.ErrorMessage != "" {
		t.Errorf("recorded report = %+v, want method/offset/source/fallback and no error", rec)
	}
	if !strings.Contains(rec.CheckpointsJSON, `"verdict":"ok"`) {
		t.Errorf("checkpoints_json = %q, want the marshalled report", rec.CheckpointsJSON)
	}

	// The worker records the row again after the mux, while it is muxing; the
	// status must survive that write too.
	muxingID := insertJobInStatus(t, st, SyncJobMuxing)
	if err := st.RecordSyncJobReport(ctx, muxingID, "same_lang_reference", 5, 0, nil, "", "", ""); err != nil {
		t.Fatalf("RecordSyncJobReport (muxing): %v", err)
	}
	rec, _, err = st.SyncJobByID(ctx, muxingID)
	if err != nil {
		t.Fatalf("SyncJobByID after muxing record: %v", err)
	}
	if rec.Status != SyncJobMuxing {
		t.Errorf("status after the muxing record = %q, want %q", rec.Status, SyncJobMuxing)
	}
	if rec.CheckpointsJSON != "[]" {
		t.Errorf("nil report checkpoints = %q, want []", rec.CheckpointsJSON)
	}
}

// TestRecordSyncJobReportAndParkIsAtomic pins the worker's analysis hand-off:
// the report and the analyzing -> ready_for_review move commit together, so a
// crash cannot leave a valid report on a row nothing reclaims. The crash-shaped
// case is a row that is not analyzing: the method writes neither column, so the
// report can never become visible without the park.
func TestRecordSyncJobReportAndParkIsAtomic(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	jobID := insertJobInStatus(t, st, SyncJobAnalyzing)
	report := map[string]any{"verdict": "ok", "sync_method": "same_lang_reference"}
	parked, err := st.RecordSyncJobReportAndPark(ctx, jobID, "same_lang_reference", 1200, 0, report, "", "windows", "")
	if err != nil || !parked {
		t.Fatalf("RecordSyncJobReportAndPark = %v/%v, want true/nil", parked, err)
	}
	rec, ok, err := st.SyncJobByID(ctx, jobID)
	if err != nil || !ok {
		t.Fatalf("SyncJobByID = %v/%v", ok, err)
	}
	if rec.Status != SyncJobReadyForReview {
		t.Fatalf("status = %q, want %q", rec.Status, SyncJobReadyForReview)
	}
	if rec.SyncMethod != "same_lang_reference" || rec.CalculatedOffsetMS != 1200 ||
		rec.AnalysisSource != "windows" || !strings.Contains(rec.CheckpointsJSON, `"verdict":"ok"`) {
		t.Errorf("parked report = %+v, want method/offset/source and the marshalled report", rec)
	}

	// A row that already left analyzing is the crash-shaped refusal: the report
	// write is rolled back with the park, leaving the row exactly as it was.
	queuedID := insertJobInStatus(t, st, SyncJobQueued)
	before, _, err := st.SyncJobByID(ctx, queuedID)
	if err != nil {
		t.Fatalf("SyncJobByID before refusal: %v", err)
	}
	parked, err = st.RecordSyncJobReportAndPark(ctx, queuedID, "same_lang_reference", 999, 0,
		map[string]any{"verdict": "ok"}, "boom", "windows", "fallback")
	if err != nil || parked {
		t.Fatalf("RecordSyncJobReportAndPark on a queued row = %v/%v, want false/nil", parked, err)
	}
	after, _, err := st.SyncJobByID(ctx, queuedID)
	if err != nil {
		t.Fatalf("SyncJobByID after refusal: %v", err)
	}
	if after.Status != SyncJobQueued || after.SyncMethod != "" || after.CalculatedOffsetMS != 0 ||
		after.ErrorMessage != "" || after.AnalysisSource != "" || after.AnalysisFallback != "" ||
		after.CheckpointsJSON != before.CheckpointsJSON {
		t.Errorf("refused row changed: before %+v, after %+v", before, after)
	}
}

// TestRecordSyncJobReportAndFailIsAtomic pins the report-bearing failure: the
// report and the analyzing -> failed move commit together, so a job that fails
// after its analysis still shows its offset/verdict/precision and a crash can
// never leave either write without the other. The crash-shaped case is a row
// that is not a declared source: neither column is written.
func TestRecordSyncJobReportAndFailIsAtomic(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	jobID := insertJobInStatus(t, st, SyncJobAnalyzing)
	report := map[string]any{"verdict": "drifting", "precision_ms": 1.5,
		"sync_method": "same_lang_reference"}
	failed, err := st.RecordSyncJobReportAndFail(ctx, jobID, "same_lang_reference", -340, 0, report,
		"sync report is not muxable", "windows", "")
	if err != nil || !failed {
		t.Fatalf("RecordSyncJobReportAndFail = %v/%v, want true/nil", failed, err)
	}
	rec, ok, err := st.SyncJobByID(ctx, jobID)
	if err != nil || !ok {
		t.Fatalf("SyncJobByID = %v/%v", ok, err)
	}
	if rec.Status != SyncJobFailed {
		t.Fatalf("status = %q, want %q", rec.Status, SyncJobFailed)
	}
	if rec.SyncMethod != "same_lang_reference" || rec.CalculatedOffsetMS != -340 ||
		rec.ErrorMessage != "sync report is not muxable" || rec.AnalysisSource != "windows" ||
		!strings.Contains(rec.CheckpointsJSON, `"verdict":"drifting"`) ||
		!strings.Contains(rec.CheckpointsJSON, `"precision_ms":1.5`) {
		t.Errorf("failed row = %+v, want the report plus the failure message", rec)
	}

	// Failed is terminal: a second report-bearing failure is refused and the
	// first report stays exactly as it was, so both columns move together or
	// neither does.
	failed, err = st.RecordSyncJobReportAndFail(ctx, jobID, "different_method", 999, 0,
		map[string]any{"verdict": "ok"}, "boom", "full", "fallback")
	if err != nil || failed {
		t.Fatalf("RecordSyncJobReportAndFail on a failed row = %v/%v, want false/nil", failed, err)
	}
	after, _, err := st.SyncJobByID(ctx, jobID)
	if err != nil {
		t.Fatalf("SyncJobByID after refusal: %v", err)
	}
	if after.SyncMethod != rec.SyncMethod || after.CalculatedOffsetMS != rec.CalculatedOffsetMS ||
		after.ErrorMessage != rec.ErrorMessage || after.AnalysisSource != rec.AnalysisSource ||
		after.AnalysisFallback != rec.AnalysisFallback ||
		after.CheckpointsJSON != rec.CheckpointsJSON {
		t.Errorf("refused row changed: before %+v, after %+v", rec, after)
	}

	// A row in no declared source (queued) is the crash-shaped refusal: neither
	// the report nor the status is written.
	queuedID := insertJobInStatus(t, st, SyncJobQueued)
	before, _, err := st.SyncJobByID(ctx, queuedID)
	if err != nil {
		t.Fatalf("SyncJobByID before refusal: %v", err)
	}
	failed, err = st.RecordSyncJobReportAndFail(ctx, queuedID, "same_lang_reference", 999, 0,
		map[string]any{"verdict": "ok"}, "boom", "windows", "")
	if err != nil || failed {
		t.Fatalf("RecordSyncJobReportAndFail on a queued row = %v/%v, want false/nil", failed, err)
	}
	queuedAfter, _, err := st.SyncJobByID(ctx, queuedID)
	if err != nil {
		t.Fatalf("SyncJobByID after queued refusal: %v", err)
	}
	if queuedAfter.Status != SyncJobQueued || queuedAfter.SyncMethod != "" ||
		queuedAfter.CalculatedOffsetMS != 0 || queuedAfter.ErrorMessage != "" ||
		queuedAfter.CheckpointsJSON != before.CheckpointsJSON {
		t.Errorf("refused queued row changed: before %+v, after %+v", before, queuedAfter)
	}
}

// TestRecordSyncJobReportAndNeedsReviewIsAtomic covers the review park
// (ADR-0030): the report and analyzing -> needs_review commit together, the
// verdict/review_reason stay the only reason (error_message is cleared, never
// written), and a row that is no longer analyzing gains neither write.
func TestRecordSyncJobReportAndNeedsReviewIsAtomic(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	jobID := insertJobInStatus(t, st, SyncJobAnalyzing)
	if _, err := st.DB.Exec(
		`UPDATE sync_mux_jobs SET error_message = 'previous attempt' WHERE id = ?`, jobID); err != nil {
		t.Fatalf("seed error_message: %v", err)
	}
	report := map[string]any{
		"verdict": "unreliable", "precision_ms": 4.5,
		"review_reason": "the cut was not confident",
		"checkpoints": []any{map[string]any{
			"slice_start_sec": 100.0, "slice_len_sec": 20.0,
			"offset_ms": -340.0, "match_z": 3.2, "correlation_quality": 0.4,
		}},
	}
	moved, err := st.RecordSyncJobReportAndNeedsReview(ctx, jobID, "same_lang_reference", -340, 0,
		report, "windows", "")
	if err != nil || !moved {
		t.Fatalf("RecordSyncJobReportAndNeedsReview = %v/%v, want true/nil", moved, err)
	}
	rec, ok, err := st.SyncJobByID(ctx, jobID)
	if err != nil || !ok {
		t.Fatalf("SyncJobByID = %v/%v", ok, err)
	}
	if rec.Status != SyncJobNeedsReview {
		t.Fatalf("status = %q, want %q", rec.Status, SyncJobNeedsReview)
	}
	if rec.ErrorMessage != "" {
		t.Errorf("error_message = %q, want cleared: the report is the reason", rec.ErrorMessage)
	}
	if rec.SyncMethod != "same_lang_reference" || rec.CalculatedOffsetMS != -340 ||
		rec.AnalysisSource != "windows" ||
		!strings.Contains(rec.CheckpointsJSON, `"verdict":"unreliable"`) ||
		!strings.Contains(rec.CheckpointsJSON, `"review_reason":"the cut was not confident"`) {
		t.Errorf("review row = %+v, want the recorded report", rec)
	}

	// needs_review is not a declared source for itself: a second park is
	// refused and leaves the first report and its cleared error untouched.
	moved, err = st.RecordSyncJobReportAndNeedsReview(ctx, jobID, "lowpass_fallback", 999, 0,
		map[string]any{"verdict": "out_of_range"}, "full", "fallback")
	if err != nil || moved {
		t.Fatalf("second park = %v/%v, want false/nil", moved, err)
	}
	after, _, err := st.SyncJobByID(ctx, jobID)
	if err != nil {
		t.Fatalf("SyncJobByID after refusal: %v", err)
	}
	if after.Status != SyncJobNeedsReview || after.SyncMethod != rec.SyncMethod ||
		after.CalculatedOffsetMS != rec.CalculatedOffsetMS ||
		after.CheckpointsJSON != rec.CheckpointsJSON || after.ErrorMessage != "" {
		t.Errorf("refused review row changed: before %+v, after %+v", rec, after)
	}

	// A queued row is the crash-shaped refusal: neither the report nor the
	// status is written.
	queuedID := insertJobInStatus(t, st, SyncJobQueued)
	before, _, err := st.SyncJobByID(ctx, queuedID)
	if err != nil {
		t.Fatalf("SyncJobByID before refusal: %v", err)
	}
	moved, err = st.RecordSyncJobReportAndNeedsReview(ctx, queuedID, "same_lang_reference", 999, 0,
		map[string]any{"verdict": "unreliable"}, "windows", "")
	if err != nil || moved {
		t.Fatalf("park of a queued row = %v/%v, want false/nil", moved, err)
	}
	queuedAfter, _, err := st.SyncJobByID(ctx, queuedID)
	if err != nil {
		t.Fatalf("SyncJobByID after queued refusal: %v", err)
	}
	if queuedAfter.Status != SyncJobQueued || queuedAfter.SyncMethod != "" ||
		queuedAfter.CalculatedOffsetMS != 0 || queuedAfter.ErrorMessage != "" ||
		queuedAfter.CheckpointsJSON != before.CheckpointsJSON {
		t.Errorf("refused queued row changed: before %+v, after %+v", before, queuedAfter)
	}
}

// TestNeedsReviewParkClearsMuxRequest follows the requeue path (muxing ->
// queued -> analyzing) into review and pins that a stale start request does not
// survive: the marker is cleared by the park itself, so the queue reports
// requested:false and an un-hinted manual ready_for_review cannot auto-mux.
func TestNeedsReviewParkClearsMuxRequest(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	jobID := insertJobInStatus(t, st, SyncJobMuxing)
	if _, err := st.DB.Exec(`
		UPDATE sync_mux_jobs SET mux_requested_at = CURRENT_TIMESTAMP,
		       error_message = 'mux stopped' WHERE id = ?`, jobID); err != nil {
		t.Fatalf("seed the request marker: %v", err)
	}
	if moved, err := st.RequeueSyncJob(ctx, jobID); err != nil || !moved {
		t.Fatalf("RequeueSyncJob = %v/%v, want true/nil", moved, err)
	}
	if moved, err := st.ClaimSyncJob(ctx, jobID, true); err != nil || !moved {
		t.Fatalf("ClaimSyncJob = %v/%v, want true/nil", moved, err)
	}
	// Requeue/claim do not own the marker: it is still there when review starts.
	_, muxRequested := syncJobMarkers(t, st, jobID)
	if !muxRequested.Valid {
		t.Fatal("the seeded mux_requested_at vanished before the review park")
	}

	moved, err := st.RecordSyncJobReportAndNeedsReview(ctx, jobID, "same_lang_reference", -200, 0,
		map[string]any{"verdict": "unreliable", "checkpoints": []any{}},
		"windows", "")
	if err != nil || !moved {
		t.Fatalf("RecordSyncJobReportAndNeedsReview = %v/%v, want true/nil", moved, err)
	}
	rec := mustJob(t, st, jobID)
	if rec.Status != SyncJobNeedsReview {
		t.Fatalf("status = %q, want needs_review", rec.Status)
	}
	_, muxRequested = syncJobMarkers(t, st, jobID)
	if muxRequested.Valid {
		t.Errorf("mux_requested_at = %q after the review park, want NULL", muxRequested.String)
	}
	if rec.MuxRequestedAt != "" {
		t.Errorf("SyncJobRecord.MuxRequestedAt = %q, want empty", rec.MuxRequestedAt)
	}

	jobs, err := st.ListMuxQueueJobs(ctx)
	if err != nil {
		t.Fatalf("ListMuxQueueJobs: %v", err)
	}
	for _, job := range jobs {
		if job.ID != jobID {
			continue
		}
		if job.Requested || job.MuxRequestedAt != "" {
			t.Errorf("queue row = requested %v marker %q, want false/empty",
				job.Requested, job.MuxRequestedAt)
		}
		return
	}
	t.Fatalf("review job %d is missing from the queue", jobID)
}

// TestClaimSyncJobRequiresRunRequest pins the atomic Manual admission: a
// queued row with neither the run marker nor a hint cannot be claimed, so the
// #48 select/claim race cannot start an unrequested job. In Automatic the same
// ungated row is work, and each of the two durable admissions (marker, hint) is
// enough on its own in either mode.
func TestClaimSyncJobRequiresRunRequest(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	unrequested := insertJobInStatus(t, st, SyncJobQueued)
	if moved, err := st.ClaimSyncJob(ctx, unrequested, false); err != nil || moved {
		t.Fatalf("ClaimSyncJob(manual) = %v/%v, want false/nil", moved, err)
	}
	if rec := mustJob(t, st, unrequested); rec.Status != SyncJobQueued {
		t.Fatalf("refused row status = %q, want queued", rec.Status)
	}
	if moved, err := st.ClaimSyncJob(ctx, unrequested, true); err != nil || !moved {
		t.Fatalf("ClaimSyncJob(automatic, ungated) = %v/%v, want true/nil", moved, err)
	}
	if rec := mustJob(t, st, unrequested); rec.Status != SyncJobAnalyzing {
		t.Fatalf("claimed row status = %q, want analyzing", rec.Status)
	}

	requested := insertJobInStatus(t, st, SyncJobQueued)
	if _, err := st.DB.Exec(
		`UPDATE sync_mux_jobs SET mux_requested_at = CURRENT_TIMESTAMP WHERE id = ?`, requested); err != nil {
		t.Fatalf("seed the run marker: %v", err)
	}
	if moved, err := st.ClaimSyncJob(ctx, requested, false); err != nil || !moved {
		t.Fatalf("ClaimSyncJob(manual, marked) = %v/%v, want true/nil", moved, err)
	}

	hinted := insertJobInStatus(t, st, SyncJobQueued)
	if _, err := st.DB.Exec(
		`INSERT INTO sync_hints (sync_job_id, film_time_ms, donor_shift_ms) VALUES (?, 10000, 500)`,
		hinted); err != nil {
		t.Fatalf("seed the hint: %v", err)
	}
	if moved, err := st.ClaimSyncJob(ctx, hinted, false); err != nil || !moved {
		t.Fatalf("ClaimSyncJob(manual, hinted) = %v/%v, want true/nil", moved, err)
	}
	if rec := mustJob(t, st, hinted); rec.Status != SyncJobAnalyzing {
		t.Fatalf("hinted row status = %q, want analyzing", rec.Status)
	}
}

// TestSyncJobAnalysisSourceMigrationOnPopulatedDB applies 0007 to a database
// that stopped at 0006 and already holds a job: the ALTER TABLE runs over data,
// and the existing row simply has no analysis mode.
func TestSyncJobAnalysisSourceMigrationOnPopulatedDB(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, DBFile)
	db, err := sql.Open("sqlite", dsn(dbPath))
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	ctx := context.Background()

	// The schema an upgrade finds: everything up to 0006, with a row in it.
	if _, err := migrate(db, migrationsBefore(t, 7)); err != nil {
		t.Fatalf("migrate up to 0006: %v", err)
	}
	st := &Store{DB: db, dataDir: dir, dbPath: dbPath}
	jobID := insertAnalysisJob(t, st, dir)

	version, err := migrate(db, embeddedMigrations)
	if err != nil {
		t.Fatalf("migrate 0007 onto populated database: %v", err)
	}
	// Later revisions (0008) ride along on the same database, so the expected
	// end version is the highest embedded one.
	if want := latestMigrationVersion(t); version != want {
		t.Fatalf("schema version = %d, want %d", version, want)
	}

	rec, ok, err := st.SyncJobByID(ctx, jobID)
	if err != nil || !ok {
		t.Fatalf("SyncJobByID after migration = %v/%v", ok, err)
	}
	if rec.Status != SyncJobQueued || rec.AnalysisSource != "" || rec.AnalysisFallback != "" {
		t.Fatalf("existing row = status %q, analysis %q/%q; want queued with no mode",
			rec.Status, rec.AnalysisSource, rec.AnalysisFallback)
	}
}

// migrationsBefore is the embedded migration set below version: the schema an
// upgrade starts from.
func migrationsBefore(t *testing.T, version int) fs.FS {
	t.Helper()
	entries, err := fs.ReadDir(embeddedMigrations, "migrations")
	if err != nil {
		t.Fatalf("read embedded migrations: %v", err)
	}
	out := fstest.MapFS{}
	for _, entry := range entries {
		prefix, _, ok := strings.Cut(entry.Name(), "_")
		if !ok {
			t.Fatalf("migration %q has no version prefix", entry.Name())
		}
		n, err := strconv.Atoi(prefix)
		if err != nil {
			t.Fatalf("migration %q version: %v", entry.Name(), err)
		}
		if n >= version {
			continue
		}
		name := path.Join("migrations", entry.Name())
		body, err := fs.ReadFile(embeddedMigrations, name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		out[name] = &fstest.MapFile{Data: body}
	}
	return out
}

// insertAnalysisJob creates one queued job for the analysis-source tests.
func insertAnalysisJob(t *testing.T, st *Store, dir string) int64 {
	t.Helper()
	res, err := st.DB.Exec(
		`INSERT INTO vault_media (media_type, title, vault_folder_path) VALUES ('movie', 'M', ?)`, dir)
	if err != nil {
		t.Fatalf("insert vault media: %v", err)
	}
	mediaID, _ := res.LastInsertId()
	res, err = st.DB.Exec(`
		INSERT INTO audio_tracks
			(vault_media_id, group_uuid, lang_iso2, variant, file_path, sha256,
			 codec, channels, channel_count)
		VALUES (?, 'group-1', 'pl', 'dubbing', ?, 'sha', 'pcm_s16le', '2.0', 2)`,
		mediaID, filepath.Join(dir, "track.pl.mka"))
	if err != nil {
		t.Fatalf("insert audio track: %v", err)
	}
	trackID, _ := res.LastInsertId()
	res, err = st.DB.Exec(`
		INSERT INTO sync_mux_jobs (target_track_id, target_video_path, target_lang_iso2, status)
		VALUES (?, ?, 'pl', 'queued')`, trackID, filepath.Join(dir, "Movie.mkv"))
	if err != nil {
		t.Fatalf("insert sync job: %v", err)
	}
	jobID, _ := res.LastInsertId()
	return jobID
}

// latestMigrationVersion is the head of the embedded migration set, i.e. what
// any upgrade ends on.
func latestMigrationVersion(t *testing.T) int {
	t.Helper()
	all, err := loadMigrations(embeddedMigrations)
	if err != nil {
		t.Fatalf("load migrations: %v", err)
	}
	if len(all) == 0 {
		t.Fatal("no embedded migrations")
	}
	return all[len(all)-1].Version
}

// insertArrInstance creates the Radarr row an arr_library_cache row hangs off.
func insertArrInstance(t *testing.T, st *Store) int64 {
	t.Helper()
	res, err := st.DB.Exec(
		`INSERT INTO arr_instances (name, type, base_url, api_key_enc, api_key_last4, enabled)
		 VALUES ('Radarr', 'radarr', 'http://radarr', x'00', 'abcd', 1)`)
	if err != nil {
		t.Fatalf("insert arr instance: %v", err)
	}
	id, _ := res.LastInsertId()
	return id
}

// insertArrCacheRow creates one matched library row with an arr tag snapshot.
func insertArrCacheRow(t *testing.T, st *Store, instanceID, externalID int64, title, rootFolder, labelsJSON, targetPath string) int64 {
	t.Helper()
	res, err := st.DB.Exec(`
		INSERT INTO arr_library_cache
		    (arr_instance_id, media_type, external_item_id, title, root_folder_path,
		     arr_tag_labels_json, target_file_path, eligibility_status)
		VALUES (?, 'movie', ?, ?, ?, ?, ?, 'waiting_for_tags')`,
		instanceID, externalID, title, rootFolder, labelsJSON, targetPath)
	if err != nil {
		t.Fatalf("insert arr library cache: %v", err)
	}
	id, _ := res.LastInsertId()
	return id
}

// insertApprovalQueueRow creates the pending_approval import_queue row an approved job
// records as its origin.
func insertApprovalQueueRow(t *testing.T, st *Store, dir, filename string) int64 {
	t.Helper()
	res, err := st.DB.Exec(`
		INSERT INTO import_queue (source_file_path, filename, file_size, status)
		VALUES (?, ?, 1024, 'pending_approval')`,
		filepath.Join(dir, filename), filename)
	if err != nil {
		t.Fatalf("insert import queue row: %v", err)
	}
	id, _ := res.LastInsertId()
	return id
}

// insertVaultTrack archives one vault track, the donor a sync job muxes in.
func insertVaultTrack(t *testing.T, st *Store, dir, name string) int64 {
	t.Helper()
	res, err := st.DB.Exec(
		`INSERT INTO vault_media (media_type, title, vault_folder_path) VALUES ('movie', ?, ?)`,
		name, dir)
	if err != nil {
		t.Fatalf("insert vault media: %v", err)
	}
	mediaID, _ := res.LastInsertId()
	res, err = st.DB.Exec(`
		INSERT INTO audio_tracks
		    (vault_media_id, group_uuid, lang_iso2, variant, file_path, sha256,
		     codec, channels, channel_count)
		VALUES (?, ?, 'pl', 'dubbing', ?, 'sha', 'pcm_s16le', '2.0', 2)`,
		mediaID, "group-"+name, filepath.Join(dir, name+".pl.mka"))
	if err != nil {
		t.Fatalf("insert audio track: %v", err)
	}
	id, _ := res.LastInsertId()
	return id
}

// setJobStatus forces a job into a status the constructor cannot produce, so the
// guarded transitions can be exercised from every starting state.
func setJobStatus(t *testing.T, st *Store, id int64, status SyncJobStatus) {
	t.Helper()
	if _, err := st.DB.Exec(
		`UPDATE sync_mux_jobs SET status = ? WHERE id = ?`, status, id); err != nil {
		t.Fatalf("set sync job %d status %q: %v", id, status, err)
	}
}

// mustJob reads a job or fails the test.
func mustJob(t *testing.T, st *Store, id int64) SyncJobRecord {
	t.Helper()
	rec, ok, err := st.SyncJobByID(context.Background(), id)
	if err != nil || !ok {
		t.Fatalf("SyncJobByID(%d) = %v/%v", id, ok, err)
	}
	return rec
}

// TestCreateSyncJobRecordsHeldIntent pins what approval writes (migration 0008):
// the state the intent is recorded in, the closed held reason, the persisted
// force override and the origin queue row. A forced job can never be held, and
// only queued/held may be created.
func TestCreateSyncJobRecordsHeldIntent(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	instanceID := insertArrInstance(t, st)
	targetPath := filepath.Join(dir, "Shrek (2001).mkv")
	cacheID := insertArrCacheRow(t, st, instanceID, 1, "Shrek", "/media/movies", `["dub"]`, targetPath)
	queueID := insertApprovalQueueRow(t, st, dir, "Shrek.PL.DUB.mkv")
	trackID := insertVaultTrack(t, st, dir, "shrek")

	held, err := st.CreateSyncJob(ctx, SyncJobCreate{
		VaultTrackID: trackID, TargetLibraryCacheID: cacheID,
		TargetVideoPath: targetPath, TargetLangISO2: "pl",
		Status: SyncJobHeld, HeldReason: HeldReasonWaitingForTags,
		OriginQueueID: &queueID,
	})
	if err != nil {
		t.Fatalf("CreateSyncJob(held): %v", err)
	}
	if held.Status != SyncJobHeld || held.HeldReason != HeldReasonWaitingForTags {
		t.Errorf("held job = status %q reason %q, want held/waiting_for_tags", held.Status, held.HeldReason)
	}
	if held.OriginQueueID != queueID {
		t.Errorf("origin_queue_id = %d, want %d", held.OriginQueueID, queueID)
	}
	if held.ForceIgnoreTagFilter {
		t.Error("force_ignore_tag_filter = true on a non-forced job")
	}

	queued, err := st.CreateSyncJob(ctx, SyncJobCreate{
		VaultTrackID: trackID, TargetLibraryCacheID: cacheID,
		TargetVideoPath: targetPath, TargetLangISO2: "pl",
		OriginQueueID: &queueID,
	})
	if err != nil {
		t.Fatalf("CreateSyncJob(queued): %v", err)
	}
	if queued.Status != SyncJobQueued || queued.HeldReason != "" {
		t.Errorf("default job = status %q reason %q, want queued with no reason", queued.Status, queued.HeldReason)
	}

	forced, err := st.CreateSyncJob(ctx, SyncJobCreate{
		VaultTrackID: trackID, TargetLibraryCacheID: cacheID,
		TargetVideoPath: targetPath, TargetLangISO2: "pl",
		ForceIgnoreTagFilter: true,
	})
	if err != nil {
		t.Fatalf("CreateSyncJob(forced): %v", err)
	}
	if forced.Status != SyncJobQueued || !forced.ForceIgnoreTagFilter {
		t.Errorf("forced job = status %q force %v, want queued/true",
			forced.Status, forced.ForceIgnoreTagFilter)
	}
	if forced.OriginQueueID != 0 {
		t.Errorf("manual job origin_queue_id = %d, want 0", forced.OriginQueueID)
	}

	// A forced job is the operator's override: it is inserted queued and cannot
	// be created waiting for a gate that was already bypassed.
	for _, tc := range []struct {
		name string
		in   SyncJobCreate
	}{
		{name: "held without a reason", in: SyncJobCreate{Status: SyncJobHeld}},
		{name: "held with an unknown reason", in: SyncJobCreate{Status: SyncJobHeld, HeldReason: "because"}},
		{name: "held with a cancel reason", in: SyncJobCreate{Status: SyncJobHeld, HeldReason: CancelReasonRejection}},
		{name: "forced but held", in: SyncJobCreate{Status: SyncJobHeld, HeldReason: HeldReasonWaitingForTags, ForceIgnoreTagFilter: true}},
		{name: "a status the intent cannot start in", in: SyncJobCreate{Status: SyncJobMuxing}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.in.VaultTrackID, tc.in.TargetLibraryCacheID = trackID, cacheID
			tc.in.TargetVideoPath, tc.in.TargetLangISO2 = targetPath, "pl"
			if _, err := st.CreateSyncJob(ctx, tc.in); err == nil {
				t.Fatal("CreateSyncJob accepted an invalid intent")
			}
		})
	}
}

// TestReleaseHeldJobsOnlyPromotesEligible is the projection: only the held job
// whose target passes now is promoted, the released row keeps no hold reason,
// the ineligible row keeps its reason, and a forced queued row is never touched.
func TestReleaseHeldJobsOnlyPromotesEligible(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	instanceID := insertArrInstance(t, st)
	trackID := insertVaultTrack(t, st, dir, "shrek")
	eligiblePath := filepath.Join(dir, "eligible.mkv")
	ineligiblePath := filepath.Join(dir, "waiting.mkv")
	forcedPath := filepath.Join(dir, "forced.mkv")

	nextExternalID := int64(0)
	newJob := func(target string, c SyncJobCreate) SyncJobRecord {
		nextExternalID++
		c.VaultTrackID, c.TargetLangISO2 = trackID, "pl"
		c.TargetLibraryCacheID = insertArrCacheRow(t, st, instanceID,
			nextExternalID, "Shrek", "/media/movies", `[]`, target)
		c.TargetVideoPath = target
		rec, err := st.CreateSyncJob(ctx, c)
		if err != nil {
			t.Fatalf("CreateSyncJob(%s): %v", target, err)
		}
		return rec
	}
	eligible := newJob(eligiblePath, SyncJobCreate{Status: SyncJobHeld, HeldReason: HeldReasonWaitingForTags})
	ineligible := newJob(ineligiblePath, SyncJobCreate{Status: SyncJobHeld, HeldReason: HeldReasonMissingTarget})
	forced := newJob(forcedPath, SyncJobCreate{ForceIgnoreTagFilter: true})

	calls := 0
	released, err := st.ReleaseHeldJobs(ctx, func(job HeldJob) bool {
		calls++
		// A forced row is invisible to the projection, not merely skipped.
		if job.ForceIgnoreTagFilter {
			t.Errorf("projection was asked about forced job %d", job.ID)
		}
		return job.TargetVideoPath == eligiblePath
	})
	if err != nil {
		t.Fatalf("ReleaseHeldJobs: %v", err)
	}
	if released != 1 {
		t.Fatalf("released = %d, want 1", released)
	}
	if calls != 2 {
		t.Errorf("projection calls = %d, want 2 (the two held rows)", calls)
	}

	if got := mustJob(t, st, eligible.ID); got.Status != SyncJobQueued || got.HeldReason != "" {
		t.Errorf("eligible job = status %q reason %q, want queued with no reason", got.Status, got.HeldReason)
	}
	if got := mustJob(t, st, ineligible.ID); got.Status != SyncJobHeld || got.HeldReason != HeldReasonMissingTarget {
		t.Errorf("ineligible job = status %q reason %q, want held/missing_target", got.Status, got.HeldReason)
	}
	if got := mustJob(t, st, forced.ID); got.Status != SyncJobQueued || !got.ForceIgnoreTagFilter {
		t.Errorf("forced job = status %q force %v, want queued/true", got.Status, got.ForceIgnoreTagFilter)
	}

	// Idempotent: the same projection finds nothing newly eligible — the row it
	// released is queued now, and the ineligible one is still ineligible.
	again, err := st.ReleaseHeldJobs(ctx, func(job HeldJob) bool {
		return job.TargetVideoPath == eligiblePath
	})
	if err != nil {
		t.Fatalf("ReleaseHeldJobs (second pass): %v", err)
	}
	if again != 0 {
		t.Errorf("second pass released = %d, want 0", again)
	}

	if _, err := st.ReleaseHeldJobs(ctx, nil); err == nil {
		t.Error("ReleaseHeldJobs accepted a nil projection")
	}
}

// TestHeldJobsCarriesArrMetadata pins the single-query join the projection
// needs: the target path, the persisted override and reason, and the arr title,
// root folder and decoded tag labels. A job without a cache row reports
// HasArrRow=false instead of a zero-valued row.
func TestHeldJobsCarriesArrMetadata(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	instanceID := insertArrInstance(t, st)
	trackID := insertVaultTrack(t, st, dir, "shrek")
	withArr := filepath.Join(dir, "with-arr.mkv")
	cacheID := insertArrCacheRow(t, st, instanceID, 1, "Shrek", "/media/movies",
		`["dub","Polish Dubbing"]`, withArr)
	if _, err := st.CreateSyncJob(ctx, SyncJobCreate{
		VaultTrackID: trackID, TargetLibraryCacheID: cacheID,
		TargetVideoPath: withArr, TargetLangISO2: "pl",
		Status: SyncJobHeld, HeldReason: HeldReasonWaitingForTags,
	}); err != nil {
		t.Fatalf("CreateSyncJob(with arr): %v", err)
	}

	// No cache row: a row deleted out from under the job is the SET NULL case.
	noArr := filepath.Join(dir, "no-arr.mkv")
	if _, err := st.DB.Exec(`
		INSERT INTO sync_mux_jobs
		    (target_track_id, target_video_path, target_lang_iso2, status, held_reason)
		VALUES (?, ?, 'pl', 'held', 'missing_target')`, trackID, noArr); err != nil {
		t.Fatalf("insert cache-less held job: %v", err)
	}
	// A queued job is not part of the projection.
	if _, err := st.CreateSyncJob(ctx, SyncJobCreate{
		VaultTrackID: trackID, TargetLibraryCacheID: cacheID,
		TargetVideoPath: filepath.Join(dir, "queued.mkv"), TargetLangISO2: "pl",
	}); err != nil {
		t.Fatalf("CreateSyncJob(queued): %v", err)
	}

	held, err := st.HeldJobs(ctx)
	if err != nil {
		t.Fatalf("HeldJobs: %v", err)
	}
	if len(held) != 2 {
		t.Fatalf("HeldJobs = %d rows, want 2", len(held))
	}
	first, second := held[0], held[1]
	if first.TargetVideoPath != withArr || !first.HasArrRow || first.ArrTitle != "Shrek" ||
		first.ArrRootFolder != "/media/movies" {
		t.Errorf("arr-backed held job = %+v, want Shrek in /media/movies", first)
	}
	if len(first.ArrTags) != 2 || first.ArrTags[1] != "Polish Dubbing" {
		t.Errorf("arr tags = %v, want the decoded label snapshot", first.ArrTags)
	}
	if !first.TargetLibraryCacheID.Valid || first.TargetLibraryCacheID.Int64 != cacheID {
		t.Errorf("target_library_cache_id = %+v, want %d", first.TargetLibraryCacheID, cacheID)
	}
	if second.HasArrRow || second.ArrTitle != "" || len(second.ArrTags) != 0 {
		t.Errorf("cache-less held job = %+v, want no arr metadata", second)
	}
	if second.HeldReason != HeldReasonMissingTarget {
		t.Errorf("cache-less held job reason = %q, want missing_target", second.HeldReason)
	}
}

// TestHoldSyncJobGuardsTransitions is the guarded matrix: only a claimed job
// (analyzing or muxing) may be demoted to held, so a completed, failed or
// cancelled job can never be re-held by a stale pass.
func TestHoldSyncJobGuardsTransitions(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	instanceID := insertArrInstance(t, st)
	trackID := insertVaultTrack(t, st, dir, "shrek")
	cacheID := insertArrCacheRow(t, st, instanceID, 1, "Shrek", "/media/movies", `[]`,
		filepath.Join(dir, "Shrek.mkv"))

	newJob := func() SyncJobRecord {
		rec, err := st.CreateSyncJob(ctx, SyncJobCreate{
			VaultTrackID: trackID, TargetLibraryCacheID: cacheID,
			TargetVideoPath: filepath.Join(dir, "Shrek.mkv"), TargetLangISO2: "pl",
		})
		if err != nil {
			t.Fatalf("CreateSyncJob: %v", err)
		}
		return rec
	}

	for _, tc := range []struct {
		status SyncJobStatus
		want   bool
	}{
		{SyncJobAnalyzing, true},
		{SyncJobMuxing, true},
		{SyncJobQueued, false},
		{SyncJobHeld, false},
		{SyncJobReadyForReview, false},
		{SyncJobCompleted, false},
		{SyncJobFailed, false},
		{SyncJobCancelled, false},
	} {
		t.Run(string(tc.status), func(t *testing.T) {
			job := newJob()
			setJobStatus(t, st, job.ID, tc.status)
			held, err := st.HoldSyncJob(ctx, job.ID, HeldReasonWaitingForTags)
			if err != nil {
				t.Fatalf("HoldSyncJob: %v", err)
			}
			if held != tc.want {
				t.Fatalf("HoldSyncJob from %q = %v, want %v", tc.status, held, tc.want)
			}
			got := mustJob(t, st, job.ID)
			if !tc.want {
				if got.Status != tc.status {
					t.Errorf("status = %q, want it unchanged at %q", got.Status, tc.status)
				}
				return
			}
			if got.Status != SyncJobHeld || got.HeldReason != HeldReasonWaitingForTags {
				t.Errorf("held job = status %q reason %q, want held/waiting_for_tags",
					got.Status, got.HeldReason)
			}
			// The claim-time re-check is one-way per attempt: a re-held job
			// waits for the next projection, it is not held twice.
			if again, err := st.HoldSyncJob(ctx, job.ID, HeldReasonMissingTarget); err != nil || again {
				t.Errorf("second HoldSyncJob = %v/%v, want false/nil", again, err)
			}
		})
	}

	if _, err := st.HoldSyncJob(ctx, newJob().ID, "because"); err == nil {
		t.Error("HoldSyncJob accepted free-text reason")
	}
	if _, err := st.HoldSyncJob(ctx, newJob().ID, CancelReasonRejection); err == nil {
		t.Error("HoldSyncJob accepted a cancel reason")
	}
	if _, err := st.HoldSyncJob(ctx, 999999, HeldReasonWaitingForTags); err != nil {
		t.Errorf("HoldSyncJob(missing job) = %v, want false/nil", err)
	}
}

// TestCancelSyncJobGuardsTransitions pins that cancellation admits exactly the
// table's moves into cancelled: queued, held and needs_review today; a running
// job is left to the worker, and a terminal row stays terminal. The hand-written
// matrix is the independent check; the derived half below ties the write to
// syncJobStatusSources so the two cannot drift in either direction.
func TestCancelSyncJobGuardsTransitions(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	instanceID := insertArrInstance(t, st)
	trackID := insertVaultTrack(t, st, dir, "shrek")
	cacheID := insertArrCacheRow(t, st, instanceID, 1, "Shrek", "/media/movies", `[]`,
		filepath.Join(dir, "Shrek.mkv"))

	newJob := func(status SyncJobStatus) SyncJobRecord {
		rec, err := st.CreateSyncJob(ctx, SyncJobCreate{
			VaultTrackID: trackID, TargetLibraryCacheID: cacheID,
			TargetVideoPath: filepath.Join(dir, "Shrek.mkv"), TargetLangISO2: "pl",
		})
		if err != nil {
			t.Fatalf("CreateSyncJob: %v", err)
		}
		setJobStatus(t, st, rec.ID, status)
		return rec
	}

	for _, tc := range []struct {
		status SyncJobStatus
		want   bool
	}{
		{SyncJobQueued, true},
		{SyncJobHeld, true},
		{SyncJobNeedsReview, true},
		{SyncJobAnalyzing, false},
		{SyncJobReadyForReview, false},
		{SyncJobMuxing, false},
		{SyncJobCompleted, false},
		{SyncJobFailed, false},
		{SyncJobCancelled, false},
	} {
		t.Run(string(tc.status), func(t *testing.T) {
			job := newJob(tc.status)
			cancelled, err := st.CancelSyncJob(ctx, job.ID, CancelReasonRejection)
			if err != nil {
				t.Fatalf("CancelSyncJob: %v", err)
			}
			if cancelled != tc.want {
				t.Fatalf("CancelSyncJob from %q = %v, want %v", tc.status, cancelled, tc.want)
			}
			got := mustJob(t, st, job.ID)
			if !tc.want {
				if got.Status != tc.status {
					t.Errorf("status = %q, want it unchanged at %q", got.Status, tc.status)
				}
				if got.HeldReason != "" {
					t.Errorf("refused cancel wrote held_reason %q, want it untouched", got.HeldReason)
				}
				return
			}
			if got.Status != SyncJobCancelled || got.HeldReason != CancelReasonRejection {
				t.Errorf("cancelled job = status %q reason %q, want cancelled/cancelled_by_rejection",
					got.Status, got.HeldReason)
			}
		})
	}

	// Derived half: the table, not this test's matrix, decides the legal set.
	// Every source it returns must be admitted and every other status refused,
	// so narrowing or widening the transition table cannot leave the write
	// behind (or ahead of) it.
	sources := syncJobStatusSources(SyncJobCancelled)
	for _, status := range allSyncJobStatuses() {
		t.Run("derived/"+string(status), func(t *testing.T) {
			job := newJob(status)
			cancelled, err := st.CancelSyncJob(ctx, job.ID, CancelReasonRejection)
			if err != nil {
				t.Fatalf("CancelSyncJob: %v", err)
			}
			want := slices.Contains(sources, status)
			if cancelled != want {
				t.Fatalf("CancelSyncJob from %q = %v, want %v (sources %v)",
					status, cancelled, want, sources)
			}
			got := mustJob(t, st, job.ID)
			if want {
				if got.Status != SyncJobCancelled {
					t.Errorf("status = %q, want cancelled", got.Status)
				}
				return
			}
			if got.Status != status || got.HeldReason != "" {
				t.Errorf("refused cancel left status %q reason %q, want %q with no reason",
					got.Status, got.HeldReason, status)
			}
		})
	}

	// The operator's own withdrawal records its own code, distinct from the
	// queue-rejection path, so History can say who withdrew the job.
	operatorJob := newJob(SyncJobQueued)
	operatorCancelled, err := st.CancelSyncJob(ctx, operatorJob.ID, CancelReasonOperator)
	if err != nil || !operatorCancelled {
		t.Fatalf("CancelSyncJob(operator) = %v/%v, want true/nil", operatorCancelled, err)
	}
	if got := mustJob(t, st, operatorJob.ID); got.Status != SyncJobCancelled ||
		got.HeldReason != CancelReasonOperator {
		t.Errorf("operator cancel = status %q reason %q, want cancelled/cancelled_by_operator",
			got.Status, got.HeldReason)
	}

	if _, err := st.CancelSyncJob(ctx, newJob(SyncJobQueued).ID, "because"); err == nil {
		t.Error("CancelSyncJob accepted free-text reason")
	}
}

// TestCancelSyncJobsByOriginLeavesCompletedRows is rejection's half of the
// slice: every queued, held or needs_review job created by the queue row is
// cancelled, a finished or running job is left alone, and another row's jobs
// never move.
func TestCancelSyncJobsByOriginLeavesCompletedRows(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	instanceID := insertArrInstance(t, st)
	trackID := insertVaultTrack(t, st, dir, "shrek")
	cacheID := insertArrCacheRow(t, st, instanceID, 1, "Shrek", "/media/movies", `[]`,
		filepath.Join(dir, "Shrek.mkv"))
	origin := insertApprovalQueueRow(t, st, dir, "Shrek.PL.DUB.mkv")
	otherOrigin := insertApprovalQueueRow(t, st, dir, "Other.PL.DUB.mkv")

	newJob := func(queueID int64, status SyncJobStatus) SyncJobRecord {
		rec, err := st.CreateSyncJob(ctx, SyncJobCreate{
			VaultTrackID: trackID, TargetLibraryCacheID: cacheID,
			TargetVideoPath: filepath.Join(dir, "Shrek.mkv"), TargetLangISO2: "pl",
			OriginQueueID: &queueID,
		})
		if err != nil {
			t.Fatalf("CreateSyncJob: %v", err)
		}
		setJobStatus(t, st, rec.ID, status)
		return rec
	}
	held := newJob(origin, SyncJobHeld)
	queued := newJob(origin, SyncJobQueued)
	review := newJob(origin, SyncJobNeedsReview)
	completed := newJob(origin, SyncJobCompleted)
	analyzing := newJob(origin, SyncJobAnalyzing)
	unrelated := newJob(otherOrigin, SyncJobHeld)

	n, err := st.CancelSyncJobsByOrigin(ctx, origin, CancelReasonRejection)
	if err != nil {
		t.Fatalf("CancelSyncJobsByOrigin: %v", err)
	}
	if n != 3 {
		t.Fatalf("cancelled = %d, want 3 (held + queued + needs_review)", n)
	}
	for _, id := range []int64{held.ID, queued.ID, review.ID} {
		got := mustJob(t, st, id)
		if got.Status != SyncJobCancelled || got.HeldReason != CancelReasonRejection {
			t.Errorf("job %d = status %q reason %q, want cancelled/cancelled_by_rejection",
				id, got.Status, got.HeldReason)
		}
	}
	if got := mustJob(t, st, completed.ID); got.Status != SyncJobCompleted {
		t.Errorf("completed job = %q, want completed", got.Status)
	}
	if got := mustJob(t, st, analyzing.ID); got.Status != SyncJobAnalyzing {
		t.Errorf("running job = %q, want analyzing (left to the worker)", got.Status)
	}
	if got := mustJob(t, st, unrelated.ID); got.Status != SyncJobHeld {
		t.Errorf("other origin job = %q, want held", got.Status)
	}

	// A second rejection pass finds nothing left to cancel.
	if again, err := st.CancelSyncJobsByOrigin(ctx, origin, CancelReasonRejection); err != nil || again != 0 {
		t.Errorf("second pass = %d/%v, want 0/nil", again, err)
	}
	if _, err := st.CancelSyncJobsByOrigin(ctx, 0, CancelReasonRejection); err == nil {
		t.Error("CancelSyncJobsByOrigin accepted a zero queue id")
	}
}

// TestOriginHasLiveSyncJobIncludesNeedsReview pins approve's idempotence: a
// review row is still live (a hint can queue it again), so a retried approval
// must not breed a second job for the same queue row. Terminal rows are not
// live, and another origin never answers for this one.
func TestOriginHasLiveSyncJobIncludesNeedsReview(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	instanceID := insertArrInstance(t, st)
	trackID := insertVaultTrack(t, st, dir, "shrek")
	cacheID := insertArrCacheRow(t, st, instanceID, 1, "Shrek", "/media/movies", `[]`,
		filepath.Join(dir, "Shrek.mkv"))

	for _, tc := range []struct {
		status SyncJobStatus
		live   bool
	}{
		{SyncJobQueued, true},
		{SyncJobHeld, true},
		{SyncJobAnalyzing, true},
		{SyncJobNeedsReview, true},
		{SyncJobReadyForReview, true},
		{SyncJobMuxing, true},
		{SyncJobCompleted, false},
		{SyncJobFailed, false},
		{SyncJobCancelled, false},
	} {
		t.Run(string(tc.status), func(t *testing.T) {
			origin := insertApprovalQueueRow(t, st, dir, "Shrek."+string(tc.status)+".mkv")
			rec, err := st.CreateSyncJob(ctx, SyncJobCreate{
				VaultTrackID: trackID, TargetLibraryCacheID: cacheID,
				TargetVideoPath: filepath.Join(dir, "Shrek.mkv"), TargetLangISO2: "pl",
				OriginQueueID: &origin,
			})
			if err != nil {
				t.Fatalf("CreateSyncJob: %v", err)
			}
			setJobStatus(t, st, rec.ID, tc.status)
			live, err := st.OriginHasLiveSyncJob(ctx, origin)
			if err != nil {
				t.Fatalf("OriginHasLiveSyncJob: %v", err)
			}
			if live != tc.live {
				t.Fatalf("OriginHasLiveSyncJob(%q) = %v, want %v", tc.status, live, tc.live)
			}
			if live {
				other, err := st.OriginHasLiveSyncJob(ctx, origin+1000)
				if err != nil {
					t.Fatalf("OriginHasLiveSyncJob(other): %v", err)
				}
				if other {
					t.Errorf("another origin answered live for a %q job", tc.status)
				}
			}
		})
	}
	if _, err := st.OriginHasLiveSyncJob(ctx, 0); err == nil {
		t.Error("OriginHasLiveSyncJob accepted a zero queue id")
	}
}

// TestMigration0008RebuildsSyncMuxJobsPreservingRows upgrades a populated
// pre-0008 database: the rebuild keeps every row, id and value (including the
// columns added by 0003 and 0007), defaults the three new columns, and accepts
// the two new statuses.
func TestMigration0008RebuildsSyncMuxJobsPreservingRows(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, DBFile)
	db, err := sql.Open("sqlite", dsn(dbPath))
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	if _, err := migrate(db, migrationsBefore(t, 8)); err != nil {
		t.Fatalf("migrate up to 0007: %v", err)
	}
	st := &Store{DB: db, dataDir: dir, dbPath: dbPath}
	trackID := insertVaultTrack(t, st, dir, "shrek")

	// One row in every status the pre-0008 CHECK allows, each carrying the
	// forward-migration columns so a lost column shows up as a lost value.
	oldStatuses := []SyncJobStatus{
		SyncJobQueued, SyncJobAnalyzing, SyncJobReadyForReview,
		SyncJobMuxing, SyncJobCompleted, SyncJobFailed,
	}
	ids := make(map[SyncJobStatus]int64, len(oldStatuses))
	for i, status := range oldStatuses {
		res, err := st.DB.Exec(`
			INSERT INTO sync_mux_jobs
			    (target_track_id, target_video_path, target_lang_iso2, status,
			     work_dir_path, manual_offset_ms, output_path,
			     analysis_source, analysis_fallback)
			VALUES (?, ?, 'pl', ?, ?, ?, ?, 'windows', '')`,
			trackID, filepath.Join(dir, string(status)+".mkv"), status,
			filepath.Join(dir, "work-"+string(status)), i*10, filepath.Join(dir, "out-"+string(status)))
		if err != nil {
			t.Fatalf("insert %s job: %v", status, err)
		}
		ids[status], _ = res.LastInsertId()
	}

	version, err := migrate(db, embeddedMigrations)
	if err != nil {
		t.Fatalf("migrate 0008 onto populated database: %v", err)
	}
	if want := latestMigrationVersion(t); version != want {
		t.Fatalf("schema version = %d, want %d", version, want)
	}

	for _, column := range []string{"force_ignore_tag_filter", "held_reason", "origin_queue_id"} {
		if !columnExists(t, db, "sync_mux_jobs", column) {
			t.Errorf("sync_mux_jobs.%s missing after 0008", column)
		}
	}

	var count int
	if err := db.QueryRow(`SELECT count(*) FROM sync_mux_jobs`).Scan(&count); err != nil {
		t.Fatalf("count sync jobs: %v", err)
	}
	if count != len(oldStatuses) {
		t.Fatalf("sync_mux_jobs rows = %d, want %d", count, len(oldStatuses))
	}

	for _, status := range oldStatuses {
		got := mustJob(t, st, ids[status])
		if got.Status != status {
			t.Errorf("job %d status = %q, want %q", ids[status], got.Status, status)
		}
		if got.OutputPath != filepath.Join(dir, "out-"+string(status)) {
			t.Errorf("job %d output_path = %q, want it preserved", ids[status], got.OutputPath)
		}
		if got.WorkDirPath != filepath.Join(dir, "work-"+string(status)) {
			t.Errorf("job %d work_dir_path = %q, want it preserved", ids[status], got.WorkDirPath)
		}
		if got.AnalysisSource != "windows" {
			t.Errorf("job %d analysis_source = %q, want windows", ids[status], got.AnalysisSource)
		}
		if got.ForceIgnoreTagFilter || got.HeldReason != "" || got.OriginQueueID != 0 {
			t.Errorf("job %d new columns = force %v reason %q origin %d, want 0/\"\"/0",
				ids[status], got.ForceIgnoreTagFilter, got.HeldReason, got.OriginQueueID)
		}
	}

	// The new CHECK accepts held and cancelled, and still rejects a typo.
	if _, err := db.Exec(
		`UPDATE sync_mux_jobs SET status = 'held', held_reason = 'waiting_for_tags' WHERE id = ?`,
		ids[SyncJobQueued]); err != nil {
		t.Fatalf("0008 CHECK rejected held: %v", err)
	}
	if _, err := db.Exec(
		`UPDATE sync_mux_jobs SET status = 'cancelled' WHERE id = ?`,
		ids[SyncJobAnalyzing]); err != nil {
		t.Fatalf("0008 CHECK rejected cancelled: %v", err)
	}
	if _, err := db.Exec(
		`UPDATE sync_mux_jobs SET status = 'parked' WHERE id = ?`,
		ids[SyncJobFailed]); err == nil {
		t.Error("0008 CHECK accepted an unknown status")
	}

	// The four indexes the pre-0008 table had three of are rebuilt.
	for _, index := range []string{
		"idx_sync_jobs_status", "idx_sync_jobs_target_track",
		"idx_sync_jobs_target_cache", "idx_sync_jobs_origin_queue",
	} {
		var n int
		if err := db.QueryRow(
			`SELECT count(*) FROM sqlite_master WHERE type = 'index' AND name = ?`,
			index).Scan(&n); err != nil {
			t.Fatalf("inspect index %s: %v", index, err)
		}
		if n != 1 {
			t.Errorf("index %s missing after 0008", index)
		}
	}

	// Re-opening an up-to-date database applies nothing (the restart test's
	// premise: the hold is state, not an in-memory timer).
	if again, err := migrate(db, embeddedMigrations); err != nil || again != version {
		t.Errorf("second migrate pass = %d/%v, want %d/nil", again, err, version)
	}
	if got := mustJob(t, st, ids[SyncJobQueued]); got.Status != SyncJobHeld {
		t.Errorf("held row after re-migrate = %q, want held", got.Status)
	}
}

// TestSiblingVaultTracksScopesToActiveSet pins P6 (#262): reference candidates
// are the other members of the target track's own active set. A member of a
// different set, a legacy row with set_id NULL, and any member of an inactive
// set are never staged.
func TestSiblingVaultTracksScopesToActiveSet(t *testing.T) {
	ctx := context.Background()

	cases := []struct {
		name  string
		build func(t *testing.T, st *Store, mediaID int64) (setID, targetID int64, want []int64)
	}{
		{
			name: "same-set sibling staged and cross-set row never staged",
			build: func(t *testing.T, st *Store, mediaID int64) (int64, int64, []int64) {
				home := mustCreateVaultSet(t, st, VaultSetCreate{
					GroupUUID: "set-home", VaultMediaID: mediaID,
				})
				target := insertVaultSetMember(t, st, home.ID, mediaID, nil, nil, "pl", "dubbing")
				sibling := insertVaultSetMember(t, st, home.ID, mediaID, nil, nil, "en", "standard")
				other := mustCreateVaultSet(t, st, VaultSetCreate{
					GroupUUID: "set-other", VaultMediaID: mediaID,
				})
				insertVaultSetMember(t, st, other.ID, mediaID, nil, nil, "de", "dubbing")
				return home.ID, target, []int64{sibling}
			},
		},
		{
			name: "legacy set_id NULL never staged",
			build: func(t *testing.T, st *Store, mediaID int64) (int64, int64, []int64) {
				home := mustCreateVaultSet(t, st, VaultSetCreate{
					GroupUUID: "set-legacy", VaultMediaID: mediaID,
				})
				target := insertVaultSetMember(t, st, home.ID, mediaID, nil, nil, "pl", "dubbing")
				// Same media and group_uuid as the target, but detached: the old
				// group-scoped query would have staged it.
				if _, err := st.DB.Exec(`
					INSERT INTO audio_tracks
					    (vault_media_id, group_uuid, lang_iso2, variant, file_path,
					     sha256, codec, channels, channel_count)
					VALUES (?, 'set-legacy', 'en', 'standard', ?, 'sha-legacy',
					        'eac3', '2.0', 2)`,
					mediaID, "/vault/legacy.mka"); err != nil {
					t.Fatalf("insert legacy row: %v", err)
				}
				return home.ID, target, nil
			},
		},
		{
			name: "inactive set stages nothing",
			build: func(t *testing.T, st *Store, mediaID int64) (int64, int64, []int64) {
				home := mustCreateVaultSet(t, st, VaultSetCreate{
					GroupUUID: "set-retiring", VaultMediaID: mediaID,
				})
				target := insertVaultSetMember(t, st, home.ID, mediaID, nil, nil, "pl", "dubbing")
				insertVaultSetMember(t, st, home.ID, mediaID, nil, nil, "en", "standard")
				forceVaultSetState(t, st, home.ID, VaultSetRetiring)
				return home.ID, target, nil
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st, err := Open(t.TempDir())
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			t.Cleanup(func() { _ = st.Close() })
			mediaID, err := st.EnsureVaultMedia(ctx, VaultMediaRecord{
				MediaType: "movie", Title: "Siblings", FolderPath: t.TempDir(),
			})
			if err != nil {
				t.Fatalf("EnsureVaultMedia: %v", err)
			}

			setID, targetID, want := tc.build(t, st, mediaID)
			got, err := st.SiblingVaultTracks(ctx, setID, targetID)
			if err != nil {
				t.Fatalf("SiblingVaultTracks: %v", err)
			}
			gotIDs := make([]int64, len(got))
			for i := range got {
				gotIDs[i] = got[i].ID
			}
			if !slices.Equal(gotIDs, want) {
				t.Fatalf("staged siblings = %v, want %v", gotIDs, want)
			}
		})
	}
}

// TestReportWritersPersistConfidenceScore pins the 0..100 scalar on all four
// report writers: the value is stored beside the offset and the lifecycle move
// is unchanged.
func TestReportWritersPersistConfidenceScore(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()
	const confidence = 73.5
	report := map[string]any{"verdict": "ok", "sync_method": "same_lang_reference"}

	tests := []struct {
		name       string
		from       SyncJobStatus
		wantStatus SyncJobStatus
		call       func(id int64) error
	}{
		{
			name: "status-preserving report", from: SyncJobMuxing, wantStatus: SyncJobMuxing,
			call: func(id int64) error {
				return st.RecordSyncJobReport(ctx, id, "same_lang_reference", 1200, confidence, report, "", "windows", "")
			},
		},
		{
			name: "park", from: SyncJobAnalyzing, wantStatus: SyncJobReadyForReview,
			call: func(id int64) error {
				_, err := st.RecordSyncJobReportAndPark(ctx, id, "same_lang_reference", 1200, confidence, report, "", "windows", "")
				return err
			},
		},
		{
			name: "fail", from: SyncJobAnalyzing, wantStatus: SyncJobFailed,
			call: func(id int64) error {
				_, err := st.RecordSyncJobReportAndFail(ctx, id, "same_lang_reference", 1200, confidence, report, "boom", "windows", "")
				return err
			},
		},
		{
			name: "needs review", from: SyncJobAnalyzing, wantStatus: SyncJobNeedsReview,
			call: func(id int64) error {
				_, err := st.RecordSyncJobReportAndNeedsReview(ctx, id, "same_lang_reference", 1200, confidence, report, "windows", "")
				return err
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			jobID := insertJobInStatus(t, st, tc.from)
			if err := tc.call(jobID); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			rec, ok, err := st.SyncJobByID(ctx, jobID)
			if err != nil || !ok {
				t.Fatalf("SyncJobByID = %v/%v", ok, err)
			}
			if rec.ConfidenceScore != confidence {
				t.Errorf("confidence_score = %v, want %v", rec.ConfidenceScore, confidence)
			}
			if rec.Status != tc.wantStatus {
				t.Errorf("status = %q, want %q", rec.Status, tc.wantStatus)
			}
			if rec.CalculatedOffsetMS != 1200 {
				t.Errorf("calculated_offset_ms = %d, want 1200", rec.CalculatedOffsetMS)
			}
		})
	}
}

// TestRecordSyncJobReportZeroWithoutAnalysis pins the overwrite: a report with
// no quality writes 0 rather than leaving the previous scalar behind.
func TestRecordSyncJobReportZeroWithoutAnalysis(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	jobID := insertJobInStatus(t, st, SyncJobMuxing)
	if err := st.RecordSyncJobReport(ctx, jobID, "same_lang_reference", 1200, 88, map[string]any{"verdict": "ok"}, "", "", ""); err != nil {
		t.Fatalf("RecordSyncJobReport: %v", err)
	}
	rec, _, err := st.SyncJobByID(ctx, jobID)
	if err != nil {
		t.Fatalf("SyncJobByID: %v", err)
	}
	if rec.ConfidenceScore != 88 {
		t.Fatalf("confidence_score = %v, want 88 before the empty report", rec.ConfidenceScore)
	}

	if err := st.RecordSyncJobReport(ctx, jobID, "", 0, 0, nil, "", "", ""); err != nil {
		t.Fatalf("RecordSyncJobReport (nil): %v", err)
	}
	rec, _, err = st.SyncJobByID(ctx, jobID)
	if err != nil {
		t.Fatalf("SyncJobByID after nil: %v", err)
	}
	if rec.ConfidenceScore != 0 {
		t.Errorf("confidence_score = %v, want 0 after a report with no analysis", rec.ConfidenceScore)
	}
}

// insertSpeedJob seeds the minimum rows RecordSyncJobSpeed needs: one vault
// media, one track and one queued job. The speed columns are an operator
// diagnostic, so the job never has to leave queued for the write to apply.
func insertSpeedJob(t *testing.T, st *Store) int64 {
	t.Helper()
	dir := t.TempDir()
	res, err := st.DB.Exec(
		`INSERT INTO vault_media (media_type, title, vault_folder_path) VALUES ('movie', 'M', ?)`, dir)
	if err != nil {
		t.Fatalf("insert vault media: %v", err)
	}
	mediaID, _ := res.LastInsertId()
	res, err = st.DB.Exec(`
		INSERT INTO audio_tracks
			(vault_media_id, group_uuid, lang_iso2, variant, file_path, sha256,
			 codec, channels, channel_count)
		VALUES (?, 'group-1', 'pl', 'dubbing', ?, 'sha', 'pcm_s16le', '2.0', 2)`,
		mediaID, filepath.Join(dir, "track.pl.mka"))
	if err != nil {
		t.Fatalf("insert audio track: %v", err)
	}
	trackID, _ := res.LastInsertId()
	res, err = st.DB.Exec(`
		INSERT INTO sync_mux_jobs (target_track_id, target_video_path, target_lang_iso2, status)
		VALUES (?, ?, 'pl', 'queued')`, trackID, filepath.Join(dir, "Movie.mkv"))
	if err != nil {
		t.Fatalf("insert sync job: %v", err)
	}
	id, _ := res.LastInsertId()
	return id
}

// TestRecordSyncJobSpeedWritesAndReadsColumns pins the #312 diagnostic columns:
// a fresh row defaults to 1.0/none, RecordSyncJobSpeed writes the tempo factor
// and mode, and an invalid mode is refused by the validator rather than by a
// raw SQL CHECK error.
func TestRecordSyncJobSpeedWritesAndReadsColumns(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()
	id := insertSpeedJob(t, st)

	rec, ok, err := st.SyncJobByID(ctx, id)
	if err != nil || !ok {
		t.Fatalf("SyncJobByID = %v/%v", ok, err)
	}
	if rec.DetectedFPSRatio != 1.0 || rec.SpeedMode != SpeedModeNone {
		t.Fatalf("fresh speed columns = %v/%q, want 1.0/none", rec.DetectedFPSRatio, rec.SpeedMode)
	}

	if err := st.RecordSyncJobSpeed(ctx, id, 0.959040959, SpeedModePALPitchRestore); err != nil {
		t.Fatalf("RecordSyncJobSpeed: %v", err)
	}
	rec, ok, err = st.SyncJobByID(ctx, id)
	if err != nil || !ok {
		t.Fatalf("SyncJobByID after write = %v/%v", ok, err)
	}
	if rec.DetectedFPSRatio != 0.959040959 || rec.SpeedMode != SpeedModePALPitchRestore {
		t.Fatalf("speed columns = %v/%q, want 0.959040959/pal_pitch_restore",
			rec.DetectedFPSRatio, rec.SpeedMode)
	}

	if err := st.RecordSyncJobSpeed(ctx, id, 0.99, "bogus"); err == nil {
		t.Fatal("RecordSyncJobSpeed accepted a mode outside the vocabulary")
	}
	if err := st.RecordSyncJobSpeed(ctx, id, 0.4, SpeedModePreservePitch); err == nil {
		t.Fatal("RecordSyncJobSpeed accepted a tempo ratio outside 0.5..2.0")
	}
	if err := st.RecordSyncJobSpeed(ctx, id+999, 1.0, SpeedModeNone); err == nil {
		t.Fatal("RecordSyncJobSpeed accepted a missing job")
	}

	rec, _, _ = st.SyncJobByID(ctx, id)
	if rec.DetectedFPSRatio != 0.959040959 || rec.SpeedMode != SpeedModePALPitchRestore {
		t.Fatalf("a refused write changed the row: %v/%q", rec.DetectedFPSRatio, rec.SpeedMode)
	}
}

// insertMediaJob creates one queued job whose vault media carries the given
// identity, with the episode numbers set only when Valid, and returns the job
// id. It is the media-join fixture: the row itself is built directly so the
// test controls title, year, type, season and episode.
func insertMediaJob(t *testing.T, st *Store, mediaType, title string, year int, season, episode sql.NullInt64) int64 {
	t.Helper()
	dir := t.TempDir()
	res, err := st.DB.Exec(
		`INSERT INTO vault_media (media_type, title, year, vault_folder_path) VALUES (?, ?, ?, ?)`,
		mediaType, title, year, dir)
	if err != nil {
		t.Fatalf("insert vault media %q: %v", title, err)
	}
	mediaID, _ := res.LastInsertId()
	res, err = st.DB.Exec(`
		INSERT INTO audio_tracks
		    (vault_media_id, season_number, episode_number, group_uuid, lang_iso2,
		     variant, file_path, sha256, codec, channels, channel_count)
		VALUES (?, ?, ?, ?, 'pl', 'dubbing', ?, 'sha', 'pcm_s16le', '2.0', 2)`,
		mediaID, season, episode, "group-"+title, filepath.Join(dir, "track.pl.mka"))
	if err != nil {
		t.Fatalf("insert audio track for %q: %v", title, err)
	}
	trackID, _ := res.LastInsertId()
	res, err = st.DB.Exec(`
		INSERT INTO sync_mux_jobs (target_track_id, target_video_path, target_lang_iso2, status)
		VALUES (?, ?, 'pl', 'queued')`, trackID, filepath.Join(dir, "target.mkv"))
	if err != nil {
		t.Fatalf("insert sync job for %q: %v", title, err)
	}
	jobID, _ := res.LastInsertId()
	return jobID
}

// TestSyncJobReadsCarryMediaIdentity pins the media join on both reads: a job is
// labelled with its vault media (title, year, type), and a series episode also
// carries its season and episode. A movie's pointers stay nil.
func TestSyncJobReadsCarryMediaIdentity(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	movieID := insertMediaJob(t, st, "movie", "Heat", 1995, sql.NullInt64{}, sql.NullInt64{})
	episodeID := insertMediaJob(t, st, "series", "The Wire", 2002,
		sql.NullInt64{Int64: 2, Valid: true}, sql.NullInt64{Int64: 5, Valid: true})

	recs, err := st.ListSyncJobs(ctx)
	if err != nil {
		t.Fatalf("ListSyncJobs: %v", err)
	}
	if len(recs) != 2 {
		t.Fatalf("jobs = %d, want 2", len(recs))
	}
	byID := make(map[int64]SyncJobRecord, len(recs))
	for _, rec := range recs {
		byID[rec.ID] = rec
	}

	movie := byID[movieID]
	if movie.MediaTitle != "Heat" || movie.MediaYear != 1995 || movie.MediaType != "movie" {
		t.Errorf("movie media = %q/%d/%q, want Heat/1995/movie",
			movie.MediaTitle, movie.MediaYear, movie.MediaType)
	}
	if movie.Season != nil || movie.Episode != nil {
		t.Errorf("movie season/episode = %v/%v, want nil/nil", movie.Season, movie.Episode)
	}

	episode := byID[episodeID]
	if episode.MediaTitle != "The Wire" || episode.MediaYear != 2002 || episode.MediaType != "series" {
		t.Errorf("episode media = %q/%d/%q, want The Wire/2002/series",
			episode.MediaTitle, episode.MediaYear, episode.MediaType)
	}
	if episode.Season == nil || *episode.Season != 2 || episode.Episode == nil || *episode.Episode != 5 {
		t.Errorf("episode season/episode = %v/%v, want 2/5", episode.Season, episode.Episode)
	}

	detail, ok, err := st.SyncJobByID(ctx, episodeID)
	if err != nil || !ok {
		t.Fatalf("SyncJobByID = %v/%v", ok, err)
	}
	if detail.MediaTitle != "The Wire" || detail.MediaYear != 2002 || detail.MediaType != "series" ||
		detail.Season == nil || *detail.Season != 2 || detail.Episode == nil || *detail.Episode != 5 {
		t.Errorf("detail media = %q/%d/%q season=%v episode=%v, want the list's label",
			detail.MediaTitle, detail.MediaYear, detail.MediaType, detail.Season, detail.Episode)
	}
}

// TestListActiveSyncJobsCapsAndCounts pins the Studio read: only non-terminal
// rows, newest first, at most limit of them, plus the true active count. The
// excluded statuses are the transition table's terminal derivation, never a
// retyped list.
func TestListActiveSyncJobsCapsAndCounts(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	for _, status := range allSyncJobStatuses() {
		insertJobInStatus(t, st, status)
	}

	terminal := SyncJobTerminalStatuses()
	items, total, err := st.ListActiveSyncJobs(ctx, 0)
	if err != nil {
		t.Fatalf("ListActiveSyncJobs: %v", err)
	}
	if want := int64(len(SyncJobActiveStatuses())); total != want {
		t.Fatalf("total = %d, want %d active rows", total, want)
	}
	if len(items) != int(total) {
		t.Fatalf("items = %d, want total %d (the limit is larger than the set)", len(items), total)
	}
	for i, rec := range items {
		for _, finished := range terminal {
			if rec.Status == finished {
				t.Fatalf("active list carries terminal %q", rec.Status)
			}
		}
		if i > 0 && items[i-1].ID < rec.ID {
			t.Fatalf("active list order = ids %d then %d, want newest first", items[i-1].ID, rec.ID)
		}
	}

	capped, total, err := st.ListActiveSyncJobs(ctx, 2)
	if err != nil {
		t.Fatalf("ListActiveSyncJobs(2): %v", err)
	}
	if total != int64(len(items)) {
		t.Errorf("capped total = %d, want the true count %d", total, len(items))
	}
	if len(capped) != 2 || capped[0].ID != items[0].ID || capped[1].ID != items[1].ID {
		t.Fatalf("capped list = %+v, want the first two of %+v", capped, items[:2])
	}

	// A huge limit is the server's cap, not an error and not extra rows.
	wide, total, err := st.ListActiveSyncJobs(ctx, 500)
	if err != nil {
		t.Fatalf("ListActiveSyncJobs(500): %v", err)
	}
	if total != int64(len(items)) || len(wide) != len(items) {
		t.Fatalf("wide list = %d items/total %d, want %d/%d", len(wide), total, len(items), len(items))
	}
}

// TestCreateSyncJobRecordsStartMarker pins start-on-create: Requested records
// mux_requested_at in the insert, so a Manual pass claims the row with no second
// call, and an unrequested row stays unclaimable. A held row refuses the request
// because the marker means something on a startable row only.
func TestCreateSyncJobRecordsStartMarker(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	instanceID := insertArrInstance(t, st)
	targetPath := filepath.Join(dir, "Heat (1995).mkv")
	cacheID := insertArrCacheRow(t, st, instanceID, 1, "Heat", "/media/movies", `["dub"]`, targetPath)
	trackID := insertVaultTrack(t, st, dir, "heat")

	create := func(start bool) (SyncJobRecord, error) {
		return st.CreateSyncJob(ctx, SyncJobCreate{
			VaultTrackID:         trackID,
			TargetLibraryCacheID: cacheID,
			TargetVideoPath:      targetPath,
			TargetLangISO2:       "pl",
			Requested:            start,
		})
	}

	plain, err := create(false)
	if err != nil {
		t.Fatalf("CreateSyncJob without start: %v", err)
	}
	if plain.MuxRequestedAt != "" {
		t.Fatalf("mux_requested_at = %q on an unrequested job, want empty", plain.MuxRequestedAt)
	}
	if moved, err := st.ClaimSyncJob(ctx, plain.ID, false); err != nil || moved {
		t.Fatalf("manual claim of an unrequested job = %v/%v, want false/nil", moved, err)
	}

	started, err := create(true)
	if err != nil {
		t.Fatalf("CreateSyncJob with start: %v", err)
	}
	if started.MuxRequestedAt == "" {
		t.Fatal("mux_requested_at = empty on a requested job, want the start marker")
	}
	if moved, err := st.ClaimSyncJob(ctx, started.ID, false); err != nil || !moved {
		t.Fatalf("manual claim of a requested job = %v/%v, want true/nil", moved, err)
	}

	if _, err := st.CreateSyncJob(ctx, SyncJobCreate{
		VaultTrackID: trackID, TargetLibraryCacheID: cacheID,
		TargetVideoPath: targetPath, TargetLangISO2: "pl",
		Status: SyncJobHeld, HeldReason: HeldReasonWaitingForTags, Requested: true,
	}); err == nil {
		t.Fatal("CreateSyncJob accepted a start request on a held job")
	}
}

// TestManualAnalysisParkClearsStartRequest pins the Studio's start:true
// semantics: the marker admits the analysis only. Once a manual-origin row
// parks at ready_for_review the spent marker is cleared, so a Manual pass
// cannot mux it without the Publish gate. A queue-origin row keeps the
// whole-run marker and still claims its mux.
func TestManualAnalysisParkClearsStartRequest(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	instanceID := insertArrInstance(t, st)
	targetPath := filepath.Join(dir, "Heat (1995).mkv")
	cacheID := insertArrCacheRow(t, st, instanceID, 1, "Heat", "/media/movies", `["dub"]`, targetPath)
	trackID := insertVaultTrack(t, st, dir, "heat")
	queueID := insertApprovalQueueRow(t, st, dir, "heat.pl.mka")

	create := func(origin *int64) SyncJobRecord {
		rec, err := st.CreateSyncJob(ctx, SyncJobCreate{
			VaultTrackID:         trackID,
			TargetLibraryCacheID: cacheID,
			TargetVideoPath:      targetPath,
			TargetLangISO2:       "pl",
			OriginQueueID:        origin,
			Requested:            true,
		})
		if err != nil {
			t.Fatalf("CreateSyncJob: %v", err)
		}
		return rec
	}
	park := func(id int64) {
		if moved, err := st.ClaimSyncJob(ctx, id, false); err != nil || !moved {
			t.Fatalf("ClaimSyncJob(%d) = %v/%v, want true/nil", id, moved, err)
		}
		if moved, err := st.RecordSyncJobReportAndPark(ctx, id, "manual", 1205, 90, []any{}, "", "", ""); err != nil || !moved {
			t.Fatalf("RecordSyncJobReportAndPark(%d) = %v/%v, want true/nil", id, moved, err)
		}
		if rec := mustJob(t, st, id); rec.Status != SyncJobReadyForReview {
			t.Fatalf("job %d status = %q, want ready_for_review", id, rec.Status)
		}
	}

	manual := create(nil)
	park(manual.ID)
	if _, marker := syncJobMarkers(t, st, manual.ID); marker.Valid {
		t.Fatalf("manual park kept mux_requested_at = %q, want NULL", marker.String)
	}
	// Both request-requiring claims refuse the parked row: the marker that
	// admitted the analysis is spent, so the mux waits for Publish.
	if moved, err := st.ClaimSyncJob(ctx, manual.ID, false); err != nil || moved {
		t.Fatalf("ClaimSyncJob(manual parked) = %v/%v, want false/nil", moved, err)
	}
	if moved, err := st.StartSyncJobMux(ctx, manual.ID, true); err != nil || moved {
		t.Fatalf("StartSyncJobMux(manual parked, requested) = %v/%v, want false/nil", moved, err)
	}

	queue := create(&queueID)
	park(queue.ID)
	if rec := mustJob(t, st, queue.ID); rec.MuxRequestedAt == "" {
		t.Fatal("queue-origin park lost mux_requested_at, want the whole-run marker kept")
	}
	if moved, err := st.StartSyncJobMux(ctx, queue.ID, true); err != nil || !moved {
		t.Fatalf("StartSyncJobMux(queue-origin parked) = %v/%v, want true/nil", moved, err)
	}
}

// TestRequestSyncJobPublish pins the Publish request: exactly a manual
// ready_for_review row is admitted, both markers are written (the admission and
// the run marker), a duplicate/other state/queue-origin row is refused, and the
// publish marker survives the start so a failed mux can tell it was a publish.
func TestRequestSyncJobPublish(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	manual := insertJobInStatus(t, st, SyncJobReadyForReview)
	if err := st.RequestSyncJobPublish(ctx, manual); err != nil {
		t.Fatalf("RequestSyncJobPublish: %v", err)
	}
	rec := mustJob(t, st, manual)
	if rec.Status != SyncJobReadyForReview {
		t.Errorf("status after Publish = %q, want ready_for_review (the request is a marker)", rec.Status)
	}
	if rec.PublishRequestedAt == "" || rec.MuxRequestedAt == "" {
		t.Fatalf("markers after Publish = publish %q / mux %q, want both set",
			rec.PublishRequestedAt, rec.MuxRequestedAt)
	}
	if err := st.RequestSyncJobPublish(ctx, manual); !errors.Is(err, ErrSyncJobState) {
		t.Errorf("second Publish error = %v, want ErrSyncJobState", err)
	}

	// The request admits the mux in Manual, and survives the start: the failed
	// publish path reads it to return the row to ready.
	if started, err := st.StartSyncJobMux(ctx, manual, true); err != nil || !started {
		t.Fatalf("StartSyncJobMux after Publish = %v/%v, want true/nil", started, err)
	}
	rec = mustJob(t, st, manual)
	if rec.Status != SyncJobMuxing {
		t.Fatalf("status after start = %q, want muxing", rec.Status)
	}
	if rec.MuxRequestedAt != "" || rec.PublishRequestedAt == "" {
		t.Errorf("markers after start = mux %q / publish %q, want run cleared and publish kept",
			rec.MuxRequestedAt, rec.PublishRequestedAt)
	}
	if completed, err := st.CompleteSyncJob(ctx, manual); err != nil || !completed {
		t.Fatalf("CompleteSyncJob = %v/%v, want true/nil", completed, err)
	}
	if rec := mustJob(t, st, manual); rec.PublishRequestedAt != "" {
		t.Errorf("completed row kept publish_requested_at = %q, want NULL", rec.PublishRequestedAt)
	}

	// Only a parked row: a queued job's whole-run start is a different marker.
	queued := insertJobInStatus(t, st, SyncJobQueued)
	if err := st.RequestSyncJobPublish(ctx, queued); !errors.Is(err, ErrSyncJobState) {
		t.Errorf("Publish of a queued job error = %v, want ErrSyncJobState", err)
	}

	// Only a manual row: an approval's queue origin already meant publish.
	queueID := insertApprovalQueueRow(t, st, t.TempDir(), "Queue.PL.mka")
	automatic := insertJobInStatus(t, st, SyncJobReadyForReview)
	if _, err := st.DB.Exec(
		`UPDATE sync_mux_jobs SET origin_queue_id = ? WHERE id = ?`, queueID, automatic); err != nil {
		t.Fatalf("set queue origin: %v", err)
	}
	if err := st.RequestSyncJobPublish(ctx, automatic); !errors.Is(err, ErrSyncJobState) {
		t.Errorf("Publish of a queue-origin job error = %v, want ErrSyncJobState", err)
	}
	if rec := mustJob(t, st, automatic); rec.PublishRequestedAt != "" {
		t.Errorf("refused Publish set publish_requested_at = %q", rec.PublishRequestedAt)
	}

	if err := st.RequestSyncJobPublish(ctx, 424242); !errors.Is(err, ErrSyncJobNotFound) {
		t.Errorf("Publish of an unknown id error = %v, want ErrSyncJobNotFound", err)
	}
}

// TestAbortPublish pins the failed-publish move: a muxing row that carries the
// publish request returns to ready_for_review with the error and no markers; a
// queue-origin or non-muxing row is refused (FailSyncJob keeps those).
func TestAbortPublish(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	id := insertJobInStatus(t, st, SyncJobMuxing)
	markPublishRequested(t, st, id)
	if _, err := st.DB.Exec(
		`UPDATE sync_mux_jobs SET mux_requested_at = CURRENT_TIMESTAMP WHERE id = ?`, id); err != nil {
		t.Fatalf("seed the run marker: %v", err)
	}
	aborted, err := st.AbortPublish(ctx, id, "mkvmerge: boom")
	if err != nil || !aborted {
		t.Fatalf("AbortPublish = %v/%v, want true/nil", aborted, err)
	}
	rec := mustJob(t, st, id)
	if rec.Status != SyncJobReadyForReview {
		t.Errorf("status after abort = %q, want ready_for_review", rec.Status)
	}
	if !strings.Contains(rec.ErrorMessage, "mkvmerge: boom") {
		t.Errorf("error_message = %q, want the publish failure", rec.ErrorMessage)
	}
	if rec.MuxRequestedAt != "" || rec.PublishRequestedAt != "" {
		t.Errorf("markers after abort = mux %q / publish %q, want both empty",
			rec.MuxRequestedAt, rec.PublishRequestedAt)
	}
	if err := st.RequestSyncJobPublish(ctx, id); err != nil {
		t.Errorf("republishing an aborted row: %v", err)
	}

	// A queue-origin mux has no publish request: its failure is terminal.
	queueID := insertApprovalQueueRow(t, st, t.TempDir(), "Queue.PL.mka")
	automatic := insertJobInStatus(t, st, SyncJobMuxing)
	if _, err := st.DB.Exec(
		`UPDATE sync_mux_jobs SET origin_queue_id = ? WHERE id = ?`, queueID, automatic); err != nil {
		t.Fatalf("set queue origin: %v", err)
	}
	if aborted, err := st.AbortPublish(ctx, automatic, "boom"); err != nil || aborted {
		t.Errorf("AbortPublish of a queue-origin mux = %v/%v, want false/nil", aborted, err)
	}
	if rec := mustJob(t, st, automatic); rec.Status != SyncJobMuxing {
		t.Errorf("refused abort moved the row to %q", rec.Status)
	}

	// A published row is not muxing: nothing to abort.
	ready := insertJobInStatus(t, st, SyncJobReadyForReview)
	markPublishRequested(t, st, ready)
	if aborted, err := st.AbortPublish(ctx, ready, "boom"); err != nil || aborted {
		t.Errorf("AbortPublish of a ready row = %v/%v, want false/nil", aborted, err)
	}
	if aborted, err := st.AbortPublish(ctx, 424242, "boom"); err != nil || aborted {
		t.Errorf("AbortPublish of an unknown id = %v/%v, want false/nil", aborted, err)
	}
}

// TestSyncJobByIDReadsSpeedColumns proves the select/scan pair picks up a value
// written behind store's back, so a row migrated or edited by hand still reads.
func TestSyncJobByIDReadsSpeedColumns(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()
	id := insertSpeedJob(t, st)

	if _, err := st.DB.Exec(
		`UPDATE sync_mux_jobs SET detected_fps_ratio = 0.96, speed_mode = ? WHERE id = ?`,
		SpeedModePreservePitch, id); err != nil {
		t.Fatalf("raw update: %v", err)
	}
	rec, ok, err := st.SyncJobByID(ctx, id)
	if err != nil || !ok {
		t.Fatalf("SyncJobByID = %v/%v", ok, err)
	}
	if rec.DetectedFPSRatio != 0.96 || rec.SpeedMode != SpeedModePreservePitch {
		t.Fatalf("speed columns = %v/%q, want 0.96/preserve_pitch", rec.DetectedFPSRatio, rec.SpeedMode)
	}
}

// A job's session override round-trips through the read model, survives a
// restart, and a row without one reads empty while the column stays NULL — the
// pre-migration shape. NULL and "" are the same automatic path.
func TestSyncJobConfigOverrideRoundTrip(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	open := func() *Store {
		st, err := Open(dir)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		return st
	}
	st := open()

	instanceID := insertArrInstance(t, st)
	targetPath := filepath.Join(dir, "Heat (1995).mkv")
	cacheID := insertArrCacheRow(t, st, instanceID, 1, "Heat", "/media/movies", `["dub"]`, targetPath)
	trackID := insertVaultTrack(t, st, dir, "heat")

	const wrapper = `{"sections":{"sync.defaults":{"max_offset_sec":120}},"fields":["sync.defaults.max_offset_sec"]}`
	withOverride, err := st.CreateSyncJob(ctx, SyncJobCreate{
		VaultTrackID: trackID, TargetLibraryCacheID: cacheID,
		TargetVideoPath: targetPath, TargetLangISO2: "pl",
		ConfigOverrideJSON: wrapper,
	})
	if err != nil {
		t.Fatalf("CreateSyncJob with override: %v", err)
	}
	if withOverride.ConfigOverrideJSON != wrapper {
		t.Fatalf("returned override = %q, want %q", withOverride.ConfigOverrideJSON, wrapper)
	}

	plain, err := st.CreateSyncJob(ctx, SyncJobCreate{
		VaultTrackID: trackID, TargetLibraryCacheID: cacheID,
		TargetVideoPath: targetPath, TargetLangISO2: "pl",
	})
	if err != nil {
		t.Fatalf("CreateSyncJob without override: %v", err)
	}
	if plain.ConfigOverrideJSON != "" {
		t.Fatalf("plain override = %q, want empty", plain.ConfigOverrideJSON)
	}
	var stored sql.NullString
	if err := st.DB.QueryRow(`SELECT config_override_json FROM sync_mux_jobs WHERE id = ?`, plain.ID).Scan(&stored); err != nil {
		t.Fatalf("read plain column: %v", err)
	}
	if stored.Valid {
		t.Fatalf("plain config_override_json = %q, want NULL", stored.String)
	}

	// Restart: the override is durable, not process state.
	if err := st.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	st = open()
	defer st.Close()

	rec, ok, err := st.SyncJobByID(ctx, withOverride.ID)
	if err != nil || !ok {
		t.Fatalf("SyncJobByID after restart = ok=%v err=%v", ok, err)
	}
	if rec.ConfigOverrideJSON != wrapper {
		t.Errorf("override after restart = %q, want %q", rec.ConfigOverrideJSON, wrapper)
	}
	jobs, err := st.ListSyncJobs(ctx)
	if err != nil {
		t.Fatalf("ListSyncJobs: %v", err)
	}
	var listed string
	for _, job := range jobs {
		if job.ID == withOverride.ID {
			listed = job.ConfigOverrideJSON
		}
	}
	if listed != wrapper {
		t.Errorf("list override = %q, want %q", listed, wrapper)
	}

	// A legacy row (column NULL) reads as the automatic path.
	if _, err := st.DB.Exec(`UPDATE sync_mux_jobs SET config_override_json = NULL WHERE id = ?`, withOverride.ID); err != nil {
		t.Fatalf("null the override: %v", err)
	}
	legacy, ok, err := st.SyncJobByID(ctx, withOverride.ID)
	if err != nil || !ok {
		t.Fatalf("legacy read = ok=%v err=%v", ok, err)
	}
	if legacy.ConfigOverrideJSON != "" {
		t.Errorf("legacy override = %q, want empty", legacy.ConfigOverrideJSON)
	}
}
