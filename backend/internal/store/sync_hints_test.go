package store

import (
	"context"
	"errors"
	"testing"
)

func int64Ptr(v int64) *int64       { return &v }
func float64Ptr(v float64) *float64 { return &v }

func countSyncHints(t *testing.T, st *Store, jobID int64) int {
	t.Helper()
	var n int
	if err := st.DB.QueryRow(
		`SELECT count(*) FROM sync_hints WHERE sync_job_id = ?`, jobID).Scan(&n); err != nil {
		t.Fatalf("count sync hints of job %d: %v", jobID, err)
	}
	return n
}

// TestRecordSyncHintAndQueueIsAtomic is the hint submit half of ADR-0030: the
// insert and needs_review -> queued commit together, the queued row loses its
// old error, and a row in any other state gains no orphan hint.
func TestRecordSyncHintAndQueueIsAtomic(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	jobID := insertJobInStatus(t, st, SyncJobNeedsReview)
	if _, err := st.DB.Exec(
		`UPDATE sync_mux_jobs SET error_message = 'previous attempt' WHERE id = ?`, jobID); err != nil {
		t.Fatalf("seed error_message: %v", err)
	}

	in := SyncHint{
		FilmTimeMS:    125000,
		DonorShiftMS:  -1840,
		LocalOffsetMS: int64Ptr(-1837),
		LocalMatchZ:   float64Ptr(9.25),
		LocalQuality:  float64Ptr(0.62),
	}
	hint, queued, err := st.RecordSyncHintAndQueue(ctx, jobID, in)
	if err != nil || !queued {
		t.Fatalf("RecordSyncHintAndQueue = %v/%v, want true/nil", queued, err)
	}
	if hint.ID <= 0 || hint.SyncJobID != jobID || hint.CreatedAt == "" {
		t.Errorf("returned hint = %+v, want an id, the job id and created_at", hint)
	}
	if hint.FilmTimeMS != in.FilmTimeMS || hint.DonorShiftMS != in.DonorShiftMS ||
		hint.LocalOffsetMS == nil || *hint.LocalOffsetMS != *in.LocalOffsetMS ||
		hint.LocalMatchZ == nil || *hint.LocalMatchZ != *in.LocalMatchZ ||
		hint.LocalQuality == nil || *hint.LocalQuality != *in.LocalQuality ||
		hint.LocalError != "" {
		t.Errorf("returned hint = %+v, want the submitted values", hint)
	}

	rec := mustJob(t, st, jobID)
	if rec.Status != SyncJobQueued {
		t.Errorf("status after hint = %q, want %q", rec.Status, SyncJobQueued)
	}
	if rec.ErrorMessage != "" {
		t.Errorf("error_message after hint = %q, want cleared", rec.ErrorMessage)
	}

	latest, found, err := st.LatestSyncHint(ctx, jobID)
	if err != nil || !found {
		t.Fatalf("LatestSyncHint = %v/%v, want found", found, err)
	}
	if latest.ID != hint.ID || latest.FilmTimeMS != in.FilmTimeMS ||
		latest.DonorShiftMS != in.DonorShiftMS ||
		latest.LocalOffsetMS == nil || *latest.LocalOffsetMS != *in.LocalOffsetMS ||
		latest.LocalMatchZ == nil || *latest.LocalMatchZ != *in.LocalMatchZ ||
		latest.LocalQuality == nil || *latest.LocalQuality != *in.LocalQuality {
		t.Errorf("latest hint = %+v, want the recorded hint", latest)
	}
	hints, err := st.ListSyncHints(ctx, jobID)
	if err != nil || len(hints) != 1 || hints[0].ID != hint.ID {
		t.Fatalf("ListSyncHints = %+v/%v, want the one hint", hints, err)
	}

	// A job that is no longer needs_review is refused as a state conflict and
	// the transaction rolls the insert back: no orphan history.
	for _, status := range []SyncJobStatus{
		SyncJobQueued, SyncJobHeld, SyncJobAnalyzing, SyncJobReadyForReview,
		SyncJobMuxing, SyncJobCompleted, SyncJobFailed, SyncJobCancelled,
	} {
		t.Run(string(status), func(t *testing.T) {
			id := insertJobInStatus(t, st, status)
			_, moved, err := st.RecordSyncHintAndQueue(ctx, id, SyncHint{
				FilmTimeMS: 1000, DonorShiftMS: 250,
			})
			if err != nil {
				t.Fatalf("RecordSyncHintAndQueue from %q: %v", status, err)
			}
			if moved {
				t.Fatalf("RecordSyncHintAndQueue from %q = true, want false", status)
			}
			if n := countSyncHints(t, st, id); n != 0 {
				t.Errorf("hints after a refused submit from %q = %d, want 0 (the insert must roll back)", status, n)
			}
			if got := mustJob(t, st, id); got.Status != status {
				t.Errorf("status after refusal = %q, want unchanged %q", got.Status, status)
			}
		})
	}

	// An unknown job is the same false, not a foreign-key error leaking out.
	if _, moved, err := st.RecordSyncHintAndQueue(ctx, 424242, SyncHint{
		FilmTimeMS: 0, DonorShiftMS: 0,
	}); err != nil || moved {
		t.Errorf("RecordSyncHintAndQueue(missing) = %v/%v, want false/nil", moved, err)
	}
	if _, _, err := st.RecordSyncHintAndQueue(ctx, 0, SyncHint{}); err == nil {
		t.Error("RecordSyncHintAndQueue accepted a zero job id")
	}
}

// TestRecordSyncHintAndQueueRefusedSubmissionIsClean pins the submission
// contract: a refused or raced submission leaves no orphan hint, keeps the row's
// status, and returns false with a nil error. A second submission after a
// successful one is the lost race.
func TestRecordSyncHintAndQueueRefusedSubmissionIsClean(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	// A job the worker already claimed: no review state, no hint.
	claimed := insertJobInStatus(t, st, SyncJobAnalyzing)
	if _, moved, err := st.RecordSyncHintAndQueue(ctx, claimed, SyncHint{
		FilmTimeMS: 1000, DonorShiftMS: 250,
	}); err != nil || moved {
		t.Fatalf("submit on an analyzing job = %v/%v, want false/nil", moved, err)
	}
	if n := countSyncHints(t, st, claimed); n != 0 {
		t.Errorf("hints after a refused submission = %d, want 0", n)
	}
	if got := mustJob(t, st, claimed); got.Status != SyncJobAnalyzing {
		t.Errorf("status after a refused submission = %q, want unchanged %q", got.Status, SyncJobAnalyzing)
	}

	// The race: one submit wins and queues the job; the second finds queued and
	// is refused with err=nil, leaving exactly the winner's hint.
	raced := insertJobInStatus(t, st, SyncJobNeedsReview)
	if _, moved, err := st.RecordSyncHintAndQueue(ctx, raced, SyncHint{
		FilmTimeMS: 2000, DonorShiftMS: -100,
	}); err != nil || !moved {
		t.Fatalf("first submission = %v/%v, want true/nil", moved, err)
	}
	if _, moved, err := st.RecordSyncHintAndQueue(ctx, raced, SyncHint{
		FilmTimeMS: 3000, DonorShiftMS: -90,
	}); err != nil || moved {
		t.Fatalf("losing submission = %v/%v, want false/nil (not an error)", moved, err)
	}
	if n := countSyncHints(t, st, raced); n != 1 {
		t.Errorf("hints after the lost race = %d, want 1 (only the winner)", n)
	}
	if got := mustJob(t, st, raced); got.Status != SyncJobQueued {
		t.Errorf("status after the lost race = %q, want queued", got.Status)
	}
}

// TestLatestSyncHintWins covers the round loop: every submission is kept, the
// highest id is the active seed, and a nil local result reads as nil rather
// than as a zero measurement.
func TestLatestSyncHintWins(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	jobID := insertJobInStatus(t, st, SyncJobNeedsReview)
	first, moved, err := st.RecordSyncHintAndQueue(ctx, jobID, SyncHint{
		FilmTimeMS: 5000, DonorShiftMS: 300, LocalError: "not enough donor audio before this point",
	})
	if err != nil || !moved {
		t.Fatalf("first hint = %v/%v, want true/nil", moved, err)
	}
	if first.LocalOffsetMS != nil || first.LocalMatchZ != nil || first.LocalQuality != nil {
		t.Errorf("failed local refine = %+v, want nil measurements", first)
	}

	// The worker parks the job again after an unconvincing seeded run; the
	// next submission becomes the seed and the history survives.
	setJobStatus(t, st, jobID, SyncJobNeedsReview)
	second, moved, err := st.RecordSyncHintAndQueue(ctx, jobID, SyncHint{
		FilmTimeMS: 60000, DonorShiftMS: -1450,
		LocalOffsetMS: int64Ptr(-1448), LocalMatchZ: float64Ptr(11.5),
		LocalQuality: float64Ptr(0.71),
	})
	if err != nil || !moved {
		t.Fatalf("second hint = %v/%v, want true/nil", moved, err)
	}
	if second.ID <= first.ID {
		t.Fatalf("second hint id = %d, want > first id %d", second.ID, first.ID)
	}

	latest, found, err := st.LatestSyncHint(ctx, jobID)
	if err != nil || !found {
		t.Fatalf("LatestSyncHint = %v/%v, want found", found, err)
	}
	if latest.ID != second.ID || latest.DonorShiftMS != -1450 {
		t.Errorf("latest hint = id %d shift %d, want id %d shift -1450",
			latest.ID, latest.DonorShiftMS, second.ID)
	}

	hints, err := st.ListSyncHints(ctx, jobID)
	if err != nil {
		t.Fatalf("ListSyncHints: %v", err)
	}
	if len(hints) != 2 || hints[0].ID != second.ID || hints[1].ID != first.ID {
		t.Fatalf("ListSyncHints ids = %v, want [%d %d] (newest first)",
			[]int64{hints[0].ID, hints[1].ID}, second.ID, first.ID)
	}
	if hints[1].LocalError != "not enough donor audio before this point" {
		t.Errorf("first hint local error = %q, want the recorded error", hints[1].LocalError)
	}

	// A job with no history is found=false, not an error.
	if _, found, err := st.LatestSyncHint(ctx, 424242); err != nil || found {
		t.Errorf("LatestSyncHint(missing) = %v/%v, want false/nil", found, err)
	}
	empty, err := st.ListSyncHints(ctx, 424242)
	if err != nil || len(empty) != 0 {
		t.Errorf("ListSyncHints(missing) = %v/%v, want empty/nil", empty, err)
	}
}

// TestRecordSyncHintAndQueueRejectsNegativeFilmTime keeps the schema CHECK in
// the loop: a negative playhead is a store error and no hint is left behind.
func TestRecordSyncHintAndQueueRejectsNegativeFilmTime(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	jobID := insertJobInStatus(t, st, SyncJobNeedsReview)
	if _, _, err := st.RecordSyncHintAndQueue(ctx, jobID, SyncHint{
		FilmTimeMS: -1, DonorShiftMS: 0,
	}); err == nil {
		t.Fatal("RecordSyncHintAndQueue accepted a negative film time")
	} else if errors.Is(err, ErrSyncJobState) {
		t.Fatalf("negative film time reported as a state conflict: %v", err)
	}
	if n := countSyncHints(t, st, jobID); n != 0 {
		t.Errorf("hints after a rejected film time = %d, want 0", n)
	}
	if got := mustJob(t, st, jobID); got.Status != SyncJobNeedsReview {
		t.Errorf("status after a rejected film time = %q, want needs_review", got.Status)
	}
}
