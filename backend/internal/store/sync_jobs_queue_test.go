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

// TestListMuxQueueJobs covers the joined read: only the five live states plus an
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

	jobs, err := st.ListMuxQueueJobs(ctx)
	if err != nil {
		t.Fatalf("ListMuxQueueJobs: %v", err)
	}
	got := make([]int64, 0, len(jobs))
	for _, job := range jobs {
		got = append(got, job.ID)
	}
	want := []int64{queued, held, analyzing, ready, requested, muxing, failed}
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
	if readyJob.Verdict != "ok" || readyJob.PrecisionMS != 1.25 {
		t.Errorf("ready report = %q/%.2f, want ok/1.25", readyJob.Verdict, readyJob.PrecisionMS)
	}
	if readyJob.CalculatedOffsetMS != -420 {
		t.Errorf("ready offset = %d, want -420", readyJob.CalculatedOffsetMS)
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
