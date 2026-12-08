package store

import (
	"context"
	"database/sql"
	"errors"
	"testing"
)

// insertJobInStatus creates a usable sync job and rewrites its status, so a
// test can start from any state without hand-building the vault chain.
func insertJobInStatus(t *testing.T, st *Store, status SyncJobStatus) int64 {
	t.Helper()
	id := insertAnalysisJob(t, st, t.TempDir())
	if _, err := st.DB.Exec(
		`UPDATE sync_mux_jobs SET status = ? WHERE id = ?`, status, id); err != nil {
		t.Fatalf("set job %d status %q: %v", id, status, err)
	}
	return id
}

// syncJobMarkers reads the raw markers so the test can tell NULL from an empty
// string.
func syncJobMarkers(t *testing.T, st *Store, id int64) (dismissed, muxRequested sql.NullString) {
	t.Helper()
	if err := st.DB.QueryRow(
		`SELECT dismissed_at, mux_requested_at FROM sync_mux_jobs WHERE id = ?`, id).
		Scan(&dismissed, &muxRequested); err != nil {
		t.Fatalf("read markers of job %d: %v", id, err)
	}
	return dismissed, muxRequested
}

// TestDismissFailedSyncJob covers the dismissal matrix on sync_mux_jobs: only a
// failed, undismissed job keeps its terminal status and error while gaining the
// marker; completed, cancelled and ready rows are refused with a NULL marker.
func TestDismissFailedSyncJob(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	const muxError = "mkvmerge: boom"
	failedID := insertJobInStatus(t, st, SyncJobFailed)
	if _, err := st.DB.Exec(
		`UPDATE sync_mux_jobs SET error_message = ? WHERE id = ?`, muxError, failedID); err != nil {
		t.Fatalf("record the failed job error: %v", err)
	}

	if err := st.DismissFailedSyncJob(ctx, failedID); err != nil {
		t.Fatalf("dismiss failed job: %v", err)
	}
	rec, ok, err := st.SyncJobByID(ctx, failedID)
	if err != nil || !ok {
		t.Fatalf("SyncJobByID after dismiss = %v/%v", ok, err)
	}
	if rec.Status != SyncJobFailed || rec.ErrorMessage != muxError {
		t.Fatalf("dismissed job = %q/%q, want failed with the stored error",
			rec.Status, rec.ErrorMessage)
	}
	if rec.DismissedAt == "" {
		t.Fatal("SyncJobByID DismissedAt = empty, want the stored marker")
	}
	dismissed, _ := syncJobMarkers(t, st, failedID)
	if !dismissed.Valid {
		t.Fatal("dismissed_at is NULL after a successful dismiss")
	}

	// Idempotence through the guard: the second dismiss is a conflict and does
	// not rewrite the first acknowledgement.
	if err := st.DismissFailedSyncJob(ctx, failedID); !errors.Is(err, ErrSyncJobState) {
		t.Fatalf("second dismiss error = %v, want ErrSyncJobState", err)
	}
	if again, _ := syncJobMarkers(t, st, failedID); again != dismissed {
		t.Errorf("dismissed_at after second dismiss = %v, want %v", again, dismissed)
	}

	for _, status := range []SyncJobStatus{SyncJobCompleted, SyncJobCancelled, SyncJobReadyForReview} {
		t.Run(string(status), func(t *testing.T) {
			id := insertJobInStatus(t, st, status)
			if err := st.DismissFailedSyncJob(ctx, id); !errors.Is(err, ErrSyncJobState) {
				t.Fatalf("dismiss %s job error = %v, want ErrSyncJobState", status, err)
			}
			if marker, _ := syncJobMarkers(t, st, id); marker.Valid {
				t.Errorf("%s job dismissed_at = %q, want NULL", status, marker.String)
			}
		})
	}

	if err := st.DismissFailedSyncJob(ctx, 4242); !errors.Is(err, ErrSyncJobNotFound) {
		t.Fatalf("unknown id error = %v, want ErrSyncJobNotFound", err)
	}
}

// TestRequestSyncJobMux covers the durable start request on both startable
// statuses: ready_for_review starts the mux and queued starts the whole sync,
// each gaining mux_requested_at without changing status. Every other live or
// terminal status is refused, and StartSyncJobMux consumes a ready request by
// moving the job to muxing and clearing the marker in one guarded write. An
// unrequested ready job starts too: Automatic mode has no marker to consume.
func TestRequestSyncJobMux(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	readyID := insertJobInStatus(t, st, SyncJobReadyForReview)
	// The ready mux is a library write, so a manual-origin row needs its publish
	// request before a start is legal; this test is about the start marker.
	markPublishRequested(t, st, readyID)
	if err := st.RequestSyncJobMux(ctx, readyID); err != nil {
		t.Fatalf("request mux of ready job: %v", err)
	}
	rec, ok, err := st.SyncJobByID(ctx, readyID)
	if err != nil || !ok {
		t.Fatalf("SyncJobByID after request = %v/%v", ok, err)
	}
	if rec.Status != SyncJobReadyForReview {
		t.Errorf("status after request = %q, want %q (the request is a marker)", rec.Status, SyncJobReadyForReview)
	}
	if rec.MuxRequestedAt == "" {
		t.Fatal("MuxRequestedAt = empty, want the stored request")
	}

	// A second request is a conflict, not a silent success: the row already
	// carries the marker.
	if err := st.RequestSyncJobMux(ctx, readyID); !errors.Is(err, ErrSyncJobState) {
		t.Fatalf("second request error = %v, want ErrSyncJobState", err)
	}

	// A queued row starts the whole sync: the marker is written and the status
	// stays queued until the worker claims it. Nothing else is touched.
	queuedID := insertJobInStatus(t, st, SyncJobQueued)
	if _, err := st.DB.Exec(
		`UPDATE sync_mux_jobs SET error_message = NULL WHERE id = ?`, queuedID); err != nil {
		t.Fatalf("clear queued error: %v", err)
	}
	if err := st.RequestSyncJobMux(ctx, queuedID); err != nil {
		t.Fatalf("request start of queued job: %v", err)
	}
	rec, ok, err = st.SyncJobByID(ctx, queuedID)
	if err != nil || !ok {
		t.Fatalf("SyncJobByID after queued request = %v/%v", ok, err)
	}
	if rec.Status != SyncJobQueued {
		t.Errorf("queued status after request = %q, want %q (the request is a marker)", rec.Status, SyncJobQueued)
	}
	if rec.MuxRequestedAt == "" {
		t.Fatal("queued MuxRequestedAt = empty, want the stored start request")
	}
	if rec.ErrorMessage != "" || rec.HeldReason != "" {
		t.Errorf("queued row changed beyond the marker: error %q, held reason %q", rec.ErrorMessage, rec.HeldReason)
	}
	if err := st.RequestSyncJobMux(ctx, queuedID); !errors.Is(err, ErrSyncJobState) {
		t.Fatalf("second queued request error = %v, want ErrSyncJobState", err)
	}

	for _, status := range []SyncJobStatus{
		SyncJobHeld, SyncJobAnalyzing, SyncJobNeedsReview, SyncJobMuxing,
		SyncJobCompleted, SyncJobFailed, SyncJobCancelled,
	} {
		t.Run(string(status), func(t *testing.T) {
			id := insertJobInStatus(t, st, status)
			if err := st.RequestSyncJobMux(ctx, id); !errors.Is(err, ErrSyncJobState) {
				t.Fatalf("request start of %s job error = %v, want ErrSyncJobState", status, err)
			}
			if _, marker := syncJobMarkers(t, st, id); marker.Valid {
				t.Errorf("%s job mux_requested_at = %q, want NULL", status, marker.String)
			}
		})
	}

	// A queued row is not a mux start: StartSyncJobMux only admits
	// ready_for_review, so the request stays pending for the analysis claim.
	if started, err := st.StartSyncJobMux(ctx, queuedID, true); err != nil || started {
		t.Fatalf("start queued job = %v/%v, want false/nil", started, err)
	}
	if _, marker := syncJobMarkers(t, st, queuedID); !marker.Valid {
		t.Error("a refused mux start cleared the queued start request")
	}

	// Start consumes the ready request: ready_for_review -> muxing, marker clear.
	started, err := st.StartSyncJobMux(ctx, readyID, true)
	if err != nil || !started {
		t.Fatalf("start requested job = %v/%v, want true/nil", started, err)
	}
	rec, ok, err = st.SyncJobByID(ctx, readyID)
	if err != nil || !ok {
		t.Fatalf("SyncJobByID after start = %v/%v", ok, err)
	}
	if rec.Status != SyncJobMuxing {
		t.Errorf("status after start = %q, want %q", rec.Status, SyncJobMuxing)
	}
	if rec.MuxRequestedAt != "" {
		t.Errorf("MuxRequestedAt after start = %q, want empty", rec.MuxRequestedAt)
	}
	if _, marker := syncJobMarkers(t, st, readyID); marker.Valid {
		t.Errorf("mux_requested_at after start = %q, want NULL", marker.String)
	}

	// Automatic mode starts a published ready row with no recorded request; the
	// start clears a marker that is not there and leaves it NULL.
	unrequestedID := insertJobInStatus(t, st, SyncJobReadyForReview)
	markPublishRequested(t, st, unrequestedID)
	started, err = st.StartSyncJobMux(ctx, unrequestedID, false)
	if err != nil || !started {
		t.Fatalf("start unrequested ready job = %v/%v, want true/nil", started, err)
	}
	if rec, _, _ := st.SyncJobByID(ctx, unrequestedID); rec.Status != SyncJobMuxing {
		t.Errorf("unrequested job status = %q, want %q", rec.Status, SyncJobMuxing)
	}

	if err := st.RequestSyncJobMux(ctx, 4242); !errors.Is(err, ErrSyncJobNotFound) {
		t.Fatalf("unknown id error = %v, want ErrSyncJobNotFound", err)
	}
	if started, err := st.StartSyncJobMux(ctx, 4242, false); err != nil || started {
		t.Fatalf("start unknown id = %v/%v, want false/nil", started, err)
	}
}

// TestSyncJobRunRequestMarkerLifecycle pins every non-click writer of the run
// request: a hint sets it atomically with needs_review -> queued, a hold clears
// it, both failure paths clear it, and a target-changed requeue sets it so the
// operator's intent survives the re-run.
func TestSyncJobRunRequestMarkerLifecycle(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	assertMarker := func(t *testing.T, id int64, want bool) {
		t.Helper()
		_, marker := syncJobMarkers(t, st, id)
		if marker.Valid != want {
			t.Fatalf("job %d mux_requested_at = %v, want set=%v", id, marker, want)
		}
		if want && marker.String == "" {
			t.Fatalf("job %d mux_requested_at = empty, want a timestamp", id)
		}
	}
	assertNoPublish := func(t *testing.T, id int64) {
		t.Helper()
		var marker sql.NullString
		if err := st.DB.QueryRow(
			`SELECT publish_requested_at FROM sync_mux_jobs WHERE id = ?`, id).Scan(&marker); err != nil {
			t.Fatalf("read publish marker of job %d: %v", id, err)
		}
		if marker.Valid {
			t.Fatalf("job %d publish_requested_at = %q, want NULL", id, marker.String)
		}
	}

	t.Run("hint sets the marker with the queue move", func(t *testing.T) {
		id := insertJobInStatus(t, st, SyncJobNeedsReview)
		if _, queued, err := st.RecordSyncHintAndQueue(ctx, id, SyncHint{
			FilmTimeMS: 1000, DonorShiftMS: 120,
		}); err != nil || !queued {
			t.Fatalf("RecordSyncHintAndQueue = %v/%v, want true/nil", queued, err)
		}
		if rec := mustJob(t, st, id); rec.Status != SyncJobQueued {
			t.Fatalf("status after hint = %q, want queued", rec.Status)
		}
		assertMarker(t, id, true)
	})

	t.Run("hold clears the marker", func(t *testing.T) {
		id := insertJobInStatus(t, st, SyncJobQueued)
		if err := st.RequestSyncJobMux(ctx, id); err != nil {
			t.Fatalf("request start: %v", err)
		}
		if ok, err := st.ClaimSyncJob(ctx, id, true); err != nil || !ok {
			t.Fatalf("ClaimSyncJob = %v/%v", ok, err)
		}
		markPublishRequested(t, st, id)
		if held, err := st.HoldSyncJob(ctx, id, HeldReasonWaitingForTags); err != nil || !held {
			t.Fatalf("HoldSyncJob = %v/%v", held, err)
		}
		if rec := mustJob(t, st, id); rec.Status != SyncJobHeld {
			t.Fatalf("status after hold = %q, want held", rec.Status)
		}
		assertMarker(t, id, false)
		assertNoPublish(t, id)
	})

	t.Run("fail clears the marker", func(t *testing.T) {
		id := insertJobInStatus(t, st, SyncJobQueued)
		if err := st.RequestSyncJobMux(ctx, id); err != nil {
			t.Fatalf("request start: %v", err)
		}
		if ok, err := st.ClaimSyncJob(ctx, id, true); err != nil || !ok {
			t.Fatalf("ClaimSyncJob = %v/%v", ok, err)
		}
		markPublishRequested(t, st, id)
		if failed, err := st.FailSyncJob(ctx, id, "analysis broke"); err != nil || !failed {
			t.Fatalf("FailSyncJob = %v/%v", failed, err)
		}
		if rec := mustJob(t, st, id); rec.Status != SyncJobFailed {
			t.Fatalf("status after failure = %q, want failed", rec.Status)
		}
		assertMarker(t, id, false)
		assertNoPublish(t, id)
	})

	t.Run("report-bearing failure clears the marker", func(t *testing.T) {
		id := insertJobInStatus(t, st, SyncJobQueued)
		if err := st.RequestSyncJobMux(ctx, id); err != nil {
			t.Fatalf("request start: %v", err)
		}
		if ok, err := st.ClaimSyncJob(ctx, id, true); err != nil || !ok {
			t.Fatalf("ClaimSyncJob = %v/%v", ok, err)
		}
		markPublishRequested(t, st, id)
		if failed, err := st.RecordSyncJobReportAndFail(ctx, id, "same_lang_reference", 10, 0, nil, "unmuxable", "", ""); err != nil || !failed {
			t.Fatalf("RecordSyncJobReportAndFail = %v/%v", failed, err)
		}
		if rec := mustJob(t, st, id); rec.Status != SyncJobFailed {
			t.Fatalf("status after report failure = %q, want failed", rec.Status)
		}
		assertMarker(t, id, false)
		assertNoPublish(t, id)
	})

	t.Run("target-changed requeue sets the marker", func(t *testing.T) {
		id := insertJobInStatus(t, st, SyncJobMuxing)
		markPublishRequested(t, st, id)
		if requeued, err := st.RequeueSyncJob(ctx, id); err != nil || !requeued {
			t.Fatalf("RequeueSyncJob = %v/%v", requeued, err)
		}
		if rec := mustJob(t, st, id); rec.Status != SyncJobQueued {
			t.Fatalf("status after requeue = %q, want queued", rec.Status)
		}
		assertMarker(t, id, true)
		assertNoPublish(t, id)
	})
}
