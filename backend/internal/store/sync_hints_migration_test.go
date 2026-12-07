package store

import (
	"database/sql"
	"fmt"
	"reflect"
	"testing"
)

// syncJobSnapshot is one sync_mux_jobs row with every column the 0018 rebuild
// copies, each read through its nullable shape so a lost NULL and a lost value
// fail differently.
type syncJobSnapshot struct {
	ID                   int64
	TargetTrackID        int64
	RefTrackID           sql.NullInt64
	TargetLibraryCacheID sql.NullInt64
	TargetVideoPath      string
	TargetLangISO2       string
	TargetAudioStreamIdx sql.NullInt64
	WorkDirPath          sql.NullString
	Status               string
	ForceIgnoreTagFilter int
	HeldReason           sql.NullString
	OriginQueueID        sql.NullInt64
	SyncMethod           sql.NullString
	CalculatedOffsetMS   sql.NullInt64
	ManualOffsetMS       sql.NullInt64
	ConfidenceScore      sql.NullFloat64
	DetectedFPSRatio     sql.NullFloat64
	SpeedMode            string
	CheckpointsJSON      string
	AnalysisSource       sql.NullString
	AnalysisFallback     sql.NullString
	TrackTitleInMKV      string
	SetAsDefault         sql.NullInt64
	ErrorMessage         sql.NullString
	OutputPath           sql.NullString
	DismissedAt          sql.NullString
	MuxRequestedAt       sql.NullString
	CreatedAt            string
	UpdatedAt            string
}

func readSyncJobSnapshot(t *testing.T, db *sql.DB, id int64) syncJobSnapshot {
	t.Helper()
	var row syncJobSnapshot
	if err := db.QueryRow(`
		SELECT id, target_track_id, ref_track_id, target_library_cache_id,
		       target_video_path, target_lang_iso2, target_audio_stream_index,
		       work_dir_path, status, force_ignore_tag_filter, held_reason,
		       origin_queue_id, sync_method, calculated_offset_ms, manual_offset_ms,
		       confidence_score, detected_fps_ratio, speed_mode, checkpoints_json,
		       analysis_source, analysis_fallback, track_title_in_mkv, set_as_default,
		       error_message, output_path, dismissed_at, mux_requested_at,
		       created_at, updated_at
		FROM sync_mux_jobs WHERE id = ?`, id).
		Scan(&row.ID, &row.TargetTrackID, &row.RefTrackID, &row.TargetLibraryCacheID,
			&row.TargetVideoPath, &row.TargetLangISO2, &row.TargetAudioStreamIdx,
			&row.WorkDirPath, &row.Status, &row.ForceIgnoreTagFilter, &row.HeldReason,
			&row.OriginQueueID, &row.SyncMethod, &row.CalculatedOffsetMS, &row.ManualOffsetMS,
			&row.ConfidenceScore, &row.DetectedFPSRatio, &row.SpeedMode, &row.CheckpointsJSON,
			&row.AnalysisSource, &row.AnalysisFallback, &row.TrackTitleInMKV, &row.SetAsDefault,
			&row.ErrorMessage, &row.OutputPath, &row.DismissedAt, &row.MuxRequestedAt,
			&row.CreatedAt, &row.UpdatedAt); err != nil {
		t.Fatalf("read sync job %d snapshot: %v", id, err)
	}
	return row
}

// TestMigration0018RebuildsSyncJobsPreservingRows is the irreversible half of
// #253: 0018 rebuilds sync_mux_jobs for the needs_review CHECK and creates
// sync_hints. Every pre-0018 status is inserted with a non-default value in
// every column and compared whole after the migration, so a dropped column (a
// realistic copy-list mistake) fails rather than silently losing data.
func TestMigration0018RebuildsSyncJobsPreservingRows(t *testing.T) {
	db := openPreMigrationsDB(t, 18) // every revision below 0018, recorded
	st := &Store{DB: db}
	dir := t.TempDir()

	if tableExists(t, db, "sync_hints") {
		t.Fatal("baseline already has sync_hints; it was not built pre-0018")
	}

	instanceID := insertArrInstance(t, st)
	targetTrackID := insertVaultTrack(t, st, dir, "target")
	refTrackID := insertVaultTrack(t, st, dir, "reference")
	cacheID := insertArrCacheRow(t, st, instanceID, 77, "Shrek", "/media/movies", `["dub"]`,
		dir+"/Shrek (2001).mkv")
	origin := insertApprovalQueueRow(t, st, dir, "Shrek.PL.DUB.mkv")

	statuses := []SyncJobStatus{
		SyncJobQueued, SyncJobHeld, SyncJobAnalyzing, SyncJobReadyForReview,
		SyncJobMuxing, SyncJobCompleted, SyncJobFailed, SyncJobCancelled,
	}
	before := make(map[SyncJobStatus]syncJobSnapshot, len(statuses))
	for i, status := range statuses {
		// Non-default every column, including the ones that only mean something
		// in one state: the copy is a byte-for-byte move, not a reinterpretation.
		res, err := db.Exec(`
			INSERT INTO sync_mux_jobs
			    (target_track_id, ref_track_id, target_library_cache_id,
			     target_video_path, target_lang_iso2, target_audio_stream_index,
			     work_dir_path, status, force_ignore_tag_filter, held_reason,
			     origin_queue_id, sync_method, calculated_offset_ms, manual_offset_ms,
			     confidence_score, detected_fps_ratio, speed_mode, checkpoints_json,
			     analysis_source, analysis_fallback, track_title_in_mkv, set_as_default,
			     error_message, output_path, dismissed_at, mux_requested_at,
			     created_at, updated_at)
			VALUES (?, ?, ?, ?, 'pl', ?, ?, ?, 1, ?, ?, 'same_lang_reference', ?,
			        ?, ?, 0.959041, 'preserve_pitch', ?, 'windows', '2-suspect-windows',
			        ?, 1, ?, ?, ?, ?, ?, ?)`,
			targetTrackID, refTrackID, cacheID,
			fmt.Sprintf("%s/%s.mkv", dir, status), i+2,
			fmt.Sprintf("%s/work-%s", dir, status), status, HeldReasonWaitingForTags,
			origin, i*10-100, 500+i, 55.5+float64(i),
			fmt.Sprintf(`{"verdict":"unreliable","seq":%d,"checkpoints":[]}`, i),
			"Polish Dubbing "+string(status), "attempt "+string(status),
			fmt.Sprintf("%s/out-%s.mkv", dir, status),
			"2026-01-02 03:04:05", "2026-01-02 03:04:06",
			fmt.Sprintf("2026-02-%02d 10:00:00", i+1),
			fmt.Sprintf("2026-02-%02d 11:00:00", i+1))
		if err != nil {
			t.Fatalf("insert pre-0018 %s job: %v", status, err)
		}
		id, err := res.LastInsertId()
		if err != nil {
			t.Fatalf("pre-0018 %s job id: %v", status, err)
		}
		before[status] = readSyncJobSnapshot(t, db, id)
	}

	// The real runner, not the migration file by hand: 0018 is the only
	// revision the baseline is missing; everything after it rides along and
	// advances the head, read from the shared helper.
	wantVersion := latestMigrationVersion(t)
	version, err := migrate(db, embeddedMigrations)
	if err != nil {
		t.Fatalf("migrate 0018 onto the populated database: %v", err)
	}
	if version != wantVersion {
		t.Fatalf("schema version = %d, want %d", version, wantVersion)
	}

	for _, status := range statuses {
		got := readSyncJobSnapshot(t, db, before[status].ID)
		if !reflect.DeepEqual(got, before[status]) {
			t.Errorf("%s row changed across 0018:\nbefore %+v\nafter  %+v", status, before[status], got)
		}
	}
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM sync_mux_jobs`).Scan(&count); err != nil {
		t.Fatalf("count sync jobs: %v", err)
	}
	if count != len(statuses) {
		t.Errorf("sync_mux_jobs rows = %d, want %d", count, len(statuses))
	}

	// The new CHECK accepts needs_review and still rejects a typo.
	res, err := db.Exec(`
		INSERT INTO sync_mux_jobs (target_track_id, target_video_path, target_lang_iso2, status)
		VALUES (?, ?, 'pl', 'needs_review')`,
		targetTrackID, dir+"/review.mkv")
	if err != nil {
		t.Fatalf("0018 CHECK rejected needs_review: %v", err)
	}
	reviewID, _ := res.LastInsertId()
	if _, err := db.Exec(`UPDATE sync_mux_jobs SET status = 'parked' WHERE id = ?`, reviewID); err == nil {
		t.Error("0018 CHECK accepted an unknown status")
	}

	// sync_hints exists, starts empty, and cascades from its job.
	if !tableExists(t, db, "sync_hints") {
		t.Fatal("sync_hints missing after 0018")
	}
	var hintCount int
	if err := db.QueryRow(`SELECT count(*) FROM sync_hints`).Scan(&hintCount); err != nil {
		t.Fatalf("count sync_hints after 0018: %v", err)
	}
	if hintCount != 0 {
		t.Errorf("sync_hints rows = %d, want 0 after the migration", hintCount)
	}
	if _, err := db.Exec(`
		INSERT INTO sync_hints (sync_job_id, film_time_ms, donor_shift_ms)
		VALUES (?, 1200, -75)`, reviewID); err != nil {
		t.Fatalf("insert hint on the review row: %v", err)
	}
	if _, err := db.Exec(`DELETE FROM sync_mux_jobs WHERE id = ?`, reviewID); err != nil {
		t.Fatalf("delete the review job: %v", err)
	}
	if n := countSyncHints(t, st, reviewID); n != 0 {
		t.Errorf("hints after deleting their job = %d, want 0 (ON DELETE CASCADE)", n)
	}

	// Recorded once, and a restart applies nothing further.
	var recorded int
	if err := db.QueryRow(
		`SELECT count(*) FROM schema_migrations WHERE version = 18`).Scan(&recorded); err != nil {
		t.Fatalf("count schema_migrations version 18: %v", err)
	}
	if recorded != 1 {
		t.Errorf("schema_migrations rows for version 18 = %d, want 1", recorded)
	}
	if again, err := migrate(db, embeddedMigrations); err != nil || again != version {
		t.Errorf("second migrate pass = %d/%v, want %d/nil", again, err, version)
	}
	if err := db.QueryRow(
		`SELECT count(*) FROM schema_migrations WHERE version = 18`).Scan(&recorded); err != nil {
		t.Fatalf("count schema_migrations version 18 after restart: %v", err)
	}
	if recorded != 1 {
		t.Errorf("schema_migrations rows for version 18 after restart = %d, want 1", recorded)
	}

	// The four indexes are rebuilt under the live table name.
	for _, index := range []string{
		"idx_sync_jobs_status", "idx_sync_jobs_target_track",
		"idx_sync_jobs_target_cache", "idx_sync_jobs_origin_queue",
		"idx_sync_hints_job",
	} {
		var n int
		if err := db.QueryRow(
			`SELECT count(*) FROM sqlite_master WHERE type = 'index' AND name = ?`,
			index).Scan(&n); err != nil {
			t.Fatalf("inspect index %s: %v", index, err)
		}
		if n != 1 {
			t.Errorf("index %s missing after 0018", index)
		}
	}
}
