package store

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
)

// seedQueueJob inserts one sync job with its own media/track pair and returns
// the job id. name keeps the UNIQUE file_path distinct per row.
func seedQueueJob(t *testing.T, st *Store, dir, name, title string, season, episode *int, lang string, status SyncJobStatus) int64 {
	t.Helper()
	mediaType := "movie"
	if season != nil {
		mediaType = "series"
	}
	res, err := st.DB.Exec(
		`INSERT INTO vault_media (media_type, title, year, vault_folder_path)
		 VALUES (?, ?, 2001, ?)`, mediaType, title, dir)
	if err != nil {
		t.Fatalf("insert vault media %s: %v", name, err)
	}
	mediaID, _ := res.LastInsertId()
	res, err = st.DB.Exec(`
		INSERT INTO audio_tracks
			(vault_media_id, season_number, episode_number, group_uuid, lang_iso2,
			 variant, file_path, sha256, codec, channels, channel_count)
		VALUES (?, ?, ?, 'group-1', ?, 'dubbing', ?, 'sha', 'pcm_s16le', '5.1', 6)`,
		mediaID, season, episode, lang, filepath.Join(dir, fmt.Sprintf("%s.%s.mka", name, lang)))
	if err != nil {
		t.Fatalf("insert audio track %s: %v", name, err)
	}
	trackID, _ := res.LastInsertId()
	res, err = st.DB.Exec(`
		INSERT INTO sync_mux_jobs (target_track_id, target_video_path, target_lang_iso2, status)
		VALUES (?, ?, ?, ?)`,
		trackID, filepath.Join(dir, "Shrek (2001).mkv"), lang, status)
	if err != nil {
		t.Fatalf("insert sync job %s: %v", name, err)
	}
	jobID, _ := res.LastInsertId()
	return jobID
}

// TestListMuxQueueJobsCarriesOrigin pins the queue projection's origin: a
// manual (Studio) row reads 0 and a queue-origin row reads its import_queue id,
// which is how the API marks a row manual.
func TestListMuxQueueJobsCarriesOrigin(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()
	dir := t.TempDir()

	manual := seedQueueJob(t, st, dir, "manual", "Manual", nil, nil, "pl", SyncJobReadyForReview)
	automatic := seedQueueJob(t, st, dir, "automatic", "Automatic", nil, nil, "pl", SyncJobReadyForReview)
	queueID := insertApprovalQueueRow(t, st, dir, "Automatic.PL.mka")
	if _, err := st.DB.Exec(
		`UPDATE sync_mux_jobs SET origin_queue_id = ? WHERE id = ?`, queueID, automatic); err != nil {
		t.Fatalf("set queue origin: %v", err)
	}

	jobs, err := st.ListMuxQueueJobs(ctx)
	if err != nil {
		t.Fatalf("ListMuxQueueJobs: %v", err)
	}
	origins := map[int64]int64{}
	for _, job := range jobs {
		origins[job.ID] = job.OriginQueueID
	}
	if got := origins[manual]; got != 0 {
		t.Errorf("manual row OriginQueueID = %d, want 0", got)
	}
	if got := origins[automatic]; got != queueID {
		t.Errorf("queue-origin row OriginQueueID = %d, want %d", got, queueID)
	}
}

// TestAnchorFilmTimePicksBestCheckpoint pins the bench's opening position: the
// film midpoint of the checkpoint with the highest match_z when any checkpoint
// measured a z, otherwise the highest quality, and 0 when there are none.
func TestAnchorFilmTimePicksBestCheckpoint(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()
	dir := t.TempDir()

	zWins := seedQueueJob(t, st, dir, "z-wins", "Shrek", nil, nil, "pl", SyncJobNeedsReview)
	qualityWins := seedQueueJob(t, st, dir, "quality-wins", "Shrek", nil, nil, "pl", SyncJobNeedsReview)
	noCheckpoints := seedQueueJob(t, st, dir, "no-checkpoints", "Shrek", nil, nil, "pl", SyncJobNeedsReview)

	reports := map[int64]string{
		// The quality-best checkpoint is deliberately not the z-best one, and
		// the high-z checkpoint is not the first in the list.
		zWins: `{"verdict":"drift","checkpoints":[` +
			`{"slice_start_sec":200,"slice_len_sec":40,"correlation_quality":0.90,"match_z":1.5},` +
			`{"slice_start_sec":400,"slice_len_sec":20,"correlation_quality":0.40,"match_z":14.0}]}`,
		qualityWins: `{"verdict":"unreliable","checkpoints":[` +
			`{"slice_start_sec":10,"slice_len_sec":10,"correlation_quality":0.30,"match_z":0},` +
			`{"slice_start_sec":50,"slice_len_sec":30,"correlation_quality":0.80,"match_z":0}]}`,
		noCheckpoints: `{"verdict":"out_of_range","checkpoints":[]}`,
	}
	for id, report := range reports {
		if _, err := st.DB.Exec(
			`UPDATE sync_mux_jobs SET checkpoints_json = ? WHERE id = ?`, report, id); err != nil {
			t.Fatalf("record report of job %d: %v", id, err)
		}
	}

	jobs, err := st.ListMuxQueueJobs(ctx)
	if err != nil {
		t.Fatalf("ListMuxQueueJobs: %v", err)
	}
	byID := map[int64]MuxQueueJob{}
	for _, job := range jobs {
		byID[job.ID] = job
	}
	for _, tc := range []struct {
		id   int64
		want int64
		why  string
	}{
		{zWins, 410000, "highest match_z (start 400 s + 20/2)"},
		{qualityWins, 65000, "highest quality when no z was measured (start 50 s + 30/2)"},
		{noCheckpoints, 0, "no checkpoints"},
	} {
		if got := byID[tc.id].AnchorFilmTimeMS; got != tc.want {
			t.Errorf("job %d anchor = %d, want %d (%s)", tc.id, got, tc.want, tc.why)
		}
	}
}

// TestListMuxQueueCarriesDubShortfall pins #536's queue projection: a live
// muxing row whose report recorded application.dub_shortfall_ms reads it, and a
// report without the key reads 0.
func TestListMuxQueueCarriesDubShortfall(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()
	dir := t.TempDir()

	short := seedQueueJob(t, st, dir, "short", "Shrek", nil, nil, "pl", SyncJobMuxing)
	covering := seedQueueJob(t, st, dir, "covering", "Shrek", nil, nil, "pl", SyncJobMuxing)
	if _, err := st.DB.Exec(
		`UPDATE sync_mux_jobs SET checkpoints_json = ?, calculated_offset_ms = -176256 WHERE id = ?`,
		`{"verdict":"ok","application":{"mode":"copy","note":"copied untouched",`+
			`"dub_shortfall_ms":853000}}`, short); err != nil {
		t.Fatalf("record short report: %v", err)
	}
	if _, err := st.DB.Exec(
		`UPDATE sync_mux_jobs SET checkpoints_json = ? WHERE id = ?`,
		`{"verdict":"ok","application":{"mode":"copy","note":"copied untouched"}}`, covering); err != nil {
		t.Fatalf("record covering report: %v", err)
	}

	jobs, err := st.ListMuxQueueJobs(ctx)
	if err != nil {
		t.Fatalf("ListMuxQueueJobs: %v", err)
	}
	byID := map[int64]MuxQueueJob{}
	for _, job := range jobs {
		byID[job.ID] = job
	}
	if got := byID[short].DubShortfallMS; got != 853000 {
		t.Errorf("short row DubShortfallMS = %d, want 853000", got)
	}
	if got := byID[covering].DubShortfallMS; got != 0 {
		t.Errorf("covering row DubShortfallMS = %d, want 0", got)
	}
}

// TestListMuxQueueJobs covers the joined read: only the live states plus an
// undismissed failed row, oldest first, with the media identity, the resolved
// language name and the parsed report fields.
func TestListMuxQueueJobs(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()
	dir := t.TempDir()

	season, episode := 1, 2
	queued := seedQueueJob(t, st, dir, "queued", "Shrek", nil, nil, "pl", SyncJobQueued)
	held := seedQueueJob(t, st, dir, "held", "Friends", &season, &episode, "pol", SyncJobHeld)
	analyzing := seedQueueJob(t, st, dir, "analyzing", "Shrek", nil, nil, "pl", SyncJobAnalyzing)
	review := seedQueueJob(t, st, dir, "review", "Shrek", nil, nil, "pl", SyncJobNeedsReview)
	ready := seedQueueJob(t, st, dir, "ready", "Friends", &season, &episode, "pl", SyncJobReadyForReview)
	requested := seedQueueJob(t, st, dir, "requested", "Shrek", nil, nil, "pl", SyncJobReadyForReview)
	muxing := seedQueueJob(t, st, dir, "muxing", "Shrek", nil, nil, "pl", SyncJobMuxing)
	failed := seedQueueJob(t, st, dir, "failed", "Shrek", nil, nil, "pl", SyncJobFailed)
	completed := seedQueueJob(t, st, dir, "completed", "Shrek", nil, nil, "pl", SyncJobCompleted)
	cancelled := seedQueueJob(t, st, dir, "cancelled", "Shrek", nil, nil, "pl", SyncJobCancelled)
	dismissed := seedQueueJob(t, st, dir, "dismissed", "Shrek", nil, nil, "pl", SyncJobFailed)

	if _, err := st.DB.Exec(
		`UPDATE sync_mux_jobs SET dismissed_at = CURRENT_TIMESTAMP WHERE id = ?`, dismissed); err != nil {
		t.Fatalf("dismiss failed job: %v", err)
	}
	if _, err := st.DB.Exec(
		`UPDATE sync_mux_jobs SET held_reason = ? WHERE id = ?`, HeldReasonWaitingForTags, held); err != nil {
		t.Fatalf("set held reason: %v", err)
	}
	if _, err := st.DB.Exec(
		`UPDATE sync_mux_jobs SET error_message = 'mkvmerge: boom' WHERE id = ?`, failed); err != nil {
		t.Fatalf("set failed error: %v", err)
	}
	if _, err := st.DB.Exec(
		`UPDATE sync_mux_jobs SET checkpoints_json = ?, calculated_offset_ms = -420 WHERE id = ?`,
		`{"verdict":"ok","precision_ms":1.25,"checkpoints":[]}`, ready); err != nil {
		t.Fatalf("record report: %v", err)
	}
	if _, err := st.DB.Exec(
		`UPDATE sync_mux_jobs SET mux_requested_at = CURRENT_TIMESTAMP WHERE id = ?`, requested); err != nil {
		t.Fatalf("request mux: %v", err)
	}
	// A manual-approved ready row carries the approval posture beside the
	// identity the queue reports.
	if _, err := st.DB.Exec(
		`UPDATE sync_mux_jobs SET start_gated = 1 WHERE id = ?`, ready); err != nil {
		t.Fatalf("gate the ready job: %v", err)
	}
	// The review row carries the report that parked it, a review reason and two
	// hints; the anchor is the highest-match_z checkpoint's film midpoint.
	if _, err := st.DB.Exec(
		`UPDATE sync_mux_jobs SET calculated_offset_ms = 333, checkpoints_json = ? WHERE id = ?`,
		`{"verdict":"unreliable","precision_ms":6.5,"review_reason":"the cut was not confident",`+
			`"checkpoints":[`+
			`{"slice_start_sec":100,"slice_len_sec":20,"correlation_quality":0.40,"match_z":12.5},`+
			`{"slice_start_sec":300,"slice_len_sec":40,"correlation_quality":0.90,"match_z":0}]}`,
		review); err != nil {
		t.Fatalf("record review report: %v", err)
	}
	for _, shift := range []int64{250, 275} {
		if _, err := st.DB.Exec(
			`INSERT INTO sync_hints (sync_job_id, film_time_ms, donor_shift_ms) VALUES (?, 1000, ?)`,
			review, shift); err != nil {
			t.Fatalf("insert review hint %d: %v", shift, err)
		}
	}

	jobs, err := st.ListMuxQueueJobs(ctx)
	if err != nil {
		t.Fatalf("ListMuxQueueJobs: %v", err)
	}
	got := make([]int64, 0, len(jobs))
	for _, job := range jobs {
		got = append(got, job.ID)
	}
	want := []int64{queued, held, analyzing, review, ready, requested, muxing, failed}
	if len(got) != len(want) {
		t.Fatalf("queue ids = %v, want %v (completed/cancelled/dismissed excluded)", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("queue ids = %v, want %v (oldest first)", got, want)
		}
	}

	byID := map[int64]MuxQueueJob{}
	for _, job := range jobs {
		byID[job.ID] = job
	}
	for _, hidden := range []struct {
		id   int64
		name string
	}{{completed, "completed"}, {cancelled, "cancelled"}, {dismissed, "dismissed failed"}} {
		if _, ok := byID[hidden.id]; ok {
			t.Errorf("a %s job is in the queue", hidden.name)
		}
	}

	heldJob := byID[held]
	if heldJob.HeldReason != HeldReasonWaitingForTags {
		t.Errorf("held reason = %q, want %q", heldJob.HeldReason, HeldReasonWaitingForTags)
	}
	if heldJob.LangISO2 != "pol" || heldJob.LanguageName != "Polish" {
		t.Errorf("held language = %q/%q, want pol/Polish", heldJob.LangISO2, heldJob.LanguageName)
	}
	if heldJob.MediaTitle != "Friends" || heldJob.MediaType != "series" || heldJob.Year != 2001 {
		t.Errorf("held media = %q/%q/%d, want Friends/series/2001",
			heldJob.MediaTitle, heldJob.MediaType, heldJob.Year)
	}
	if heldJob.Season == nil || *heldJob.Season != 1 || heldJob.Episode == nil || *heldJob.Episode != 2 {
		t.Errorf("held season/episode = %v/%v, want 1/2", heldJob.Season, heldJob.Episode)
	}

	readyJob := byID[ready]
	if !readyJob.StartGated {
		t.Error("ready start_gated = false, want true for a manual-approved row")
	}
	if byID[queued].StartGated {
		t.Error("queued start_gated = true, want false")
	}
	if readyJob.Verdict != "ok" || readyJob.PrecisionMS != 1.25 {
		t.Errorf("ready report = %q/%.2f, want ok/1.25", readyJob.Verdict, readyJob.PrecisionMS)
	}
	if readyJob.CalculatedOffsetMS != -420 {
		t.Errorf("ready offset = %d, want -420", readyJob.CalculatedOffsetMS)
	}
	if readyJob.HintCount != 0 || readyJob.LastHintMS != nil {
		t.Errorf("ready hints = %d/%v, want 0/nil before a submission",
			readyJob.HintCount, readyJob.LastHintMS)
	}

	reviewJob := byID[review]
	if reviewJob.Status != SyncJobNeedsReview {
		t.Errorf("review row status = %q, want needs_review", reviewJob.Status)
	}
	if reviewJob.Verdict != "unreliable" || reviewJob.PrecisionMS != 6.5 {
		t.Errorf("review report = %q/%.2f, want unreliable/6.5", reviewJob.Verdict, reviewJob.PrecisionMS)
	}
	if reviewJob.CalculatedOffsetMS != 333 {
		t.Errorf("review offset = %d, want the best-effort 333", reviewJob.CalculatedOffsetMS)
	}
	if reviewJob.ReviewReason != "the cut was not confident" {
		t.Errorf("review reason = %q, want the report's reason", reviewJob.ReviewReason)
	}
	if reviewJob.AnchorFilmTimeMS != 110000 {
		t.Errorf("review anchor = %d, want 110000 (highest match_z checkpoint midpoint)",
			reviewJob.AnchorFilmTimeMS)
	}
	if reviewJob.HintCount != 2 || reviewJob.LastHintMS == nil || *reviewJob.LastHintMS != 275 {
		t.Errorf("review hints = %d/%v, want 2/275 (the newest)",
			reviewJob.HintCount, reviewJob.LastHintMS)
	}
	if readyJob.ReviewReason != "" || readyJob.AnchorFilmTimeMS != 0 {
		t.Errorf("ready review fields = %q/%d, want empty/0",
			readyJob.ReviewReason, readyJob.AnchorFilmTimeMS)
	}
	if readyJob.TargetFilename != "Shrek (2001).mkv" {
		t.Errorf("target filename = %q", readyJob.TargetFilename)
	}
	// Requested is mux_requested_at IS NOT NULL, not the marker's text: the
	// asked row is true, the identical parked row beside it is false.
	if !byID[requested].Requested || byID[requested].MuxRequestedAt == "" {
		t.Errorf("requested job = %v/%q, want true with a marker",
			byID[requested].Requested, byID[requested].MuxRequestedAt)
	}
	if readyJob.Requested || readyJob.MuxRequestedAt != "" {
		t.Errorf("unrequested parked job = %v/%q, want false with no marker",
			readyJob.Requested, readyJob.MuxRequestedAt)
	}

	preAnalysis := byID[queued]
	if preAnalysis.Verdict != "" || preAnalysis.PrecisionMS != 0 {
		t.Errorf("pre-analysis report = %q/%.2f, want empty/0",
			preAnalysis.Verdict, preAnalysis.PrecisionMS)
	}
	if preAnalysis.Season != nil || preAnalysis.Episode != nil {
		t.Errorf("movie season/episode = %v/%v, want nil", preAnalysis.Season, preAnalysis.Episode)
	}
}

// TestListMuxQueueJobsCarriesDonorAndArrContext pins the mux queue filters'
// fields (#543): an origin-queue job carries the donor filename and its
// matched target's arr context, while a Studio job carries none.
func TestListMuxQueueJobsCarriesDonorAndArrContext(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()
	dir := t.TempDir()

	studio := seedQueueJob(t, st, dir, "studio", "Shrek", nil, nil, "pl", SyncJobReadyForReview)
	fromQueue := seedQueueJob(t, st, dir, "from-queue", "Smerfy", nil, nil, "pl", SyncJobReadyForReview)

	queueID := insertApprovalQueueRow(t, st, dir, "Smerfy.S01E01.avi")
	cacheID := libraryFixture(t, st, ctx, "Smerfy")[0]
	if _, err := st.DB.ExecContext(ctx,
		`UPDATE arr_instances SET name = 'Sonarr', type = 'sonarr'`); err != nil {
		t.Fatalf("name the arr instance: %v", err)
	}
	if _, err := st.DB.ExecContext(ctx,
		`UPDATE arr_library_cache
		    SET media_type = 'episode', season_number = 1, episode_number = 1,
		        root_folder_path = '/media/tv'
		  WHERE id = ?`, cacheID); err != nil {
		t.Fatalf("seed the cache root folder: %v", err)
	}
	var instanceID int64
	if err := st.DB.QueryRowContext(ctx, `SELECT id FROM arr_instances`).Scan(&instanceID); err != nil {
		t.Fatalf("read instance id: %v", err)
	}
	if _, err := st.DB.ExecContext(ctx,
		`UPDATE import_queue SET matched_library_cache_id = ?, matched_arr_instance_id = ?
		  WHERE id = ?`, cacheID, instanceID, queueID); err != nil {
		t.Fatalf("link the queue row: %v", err)
	}
	if _, err := st.DB.ExecContext(ctx,
		`UPDATE sync_mux_jobs SET origin_queue_id = ? WHERE id = ?`, queueID, fromQueue); err != nil {
		t.Fatalf("set queue origin: %v", err)
	}

	jobs, err := st.ListMuxQueueJobs(ctx)
	if err != nil {
		t.Fatalf("ListMuxQueueJobs: %v", err)
	}
	byID := map[int64]MuxQueueJob{}
	for _, job := range jobs {
		byID[job.ID] = job
	}

	origin := byID[fromQueue]
	if origin.DonorFilename != "Smerfy.S01E01.avi" {
		t.Errorf("origin donor filename = %q, want Smerfy.S01E01.avi", origin.DonorFilename)
	}
	if origin.ArrInstanceID != instanceID || origin.ArrInstanceName != "Sonarr" {
		t.Errorf("origin arr context = %d/%q, want %d/Sonarr",
			origin.ArrInstanceID, origin.ArrInstanceName, instanceID)
	}
	if origin.RootFolder != "/media/tv" {
		t.Errorf("origin root folder = %q, want /media/tv", origin.RootFolder)
	}

	manual := byID[studio]
	if manual.DonorFilename != "" || manual.ArrInstanceID != 0 ||
		manual.ArrInstanceName != "" || manual.RootFolder != "" {
		t.Errorf("studio context = %q/%d/%q/%q, want empty",
			manual.DonorFilename, manual.ArrInstanceID, manual.ArrInstanceName, manual.RootFolder)
	}

	// The target's cache row vanished: the queue row keeps its own instance id,
	// so the job still reports the arr instance and its name; the root folder
	// was the cache row's snapshot and is now unknown.
	if _, err := st.DB.ExecContext(ctx,
		`UPDATE import_queue SET matched_library_cache_id = NULL WHERE id = ?`, queueID); err != nil {
		t.Fatalf("drop the cache link: %v", err)
	}
	jobs, err = st.ListMuxQueueJobs(ctx)
	if err != nil {
		t.Fatalf("ListMuxQueueJobs after the cache vanished: %v", err)
	}
	orphaned := MuxQueueJob{}
	for _, job := range jobs {
		if job.ID == fromQueue {
			orphaned = job
		}
	}
	if orphaned.ArrInstanceID != instanceID || orphaned.ArrInstanceName != "Sonarr" {
		t.Errorf("orphaned arr context = %d/%q, want %d/Sonarr",
			orphaned.ArrInstanceID, orphaned.ArrInstanceName, instanceID)
	}
	if orphaned.RootFolder != "" {
		t.Errorf("orphaned root folder = %q, want empty (the cache row is gone)", orphaned.RootFolder)
	}
	if orphaned.DonorFilename != "Smerfy.S01E01.avi" {
		t.Errorf("orphaned donor filename = %q, want Smerfy.S01E01.avi", orphaned.DonorFilename)
	}
}
