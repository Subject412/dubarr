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

// TestRequestSyncJobMux covers the durable start request: only a
// ready_for_review job gains mux_requested_at, every other live or terminal
// status is refused, and StartSyncJobMux consumes the request by moving the job
// to muxing and clearing the marker in one guarded write. An unrequested ready
// job starts too: Automatic mode has no marker to consume.
func TestRequestSyncJobMux(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	readyID := insertJobInStatus(t, st, SyncJobReadyForReview)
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

	for _, status := range []SyncJobStatus{SyncJobAnalyzing, SyncJobMuxing, SyncJobFailed} {
		t.Run(string(status), func(t *testing.T) {
			id := insertJobInStatus(t, st, status)
			if err := st.RequestSyncJobMux(ctx, id); !errors.Is(err, ErrSyncJobState) {
				t.Fatalf("request mux of %s job error = %v, want ErrSyncJobState", status, err)
			}
			if _, marker := syncJobMarkers(t, st, id); marker.Valid {
				t.Errorf("%s job mux_requested_at = %q, want NULL", status, marker.String)
			}
		})
	}

	// Start consumes the request: ready_for_review -> muxing, marker cleared.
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

	// Automatic mode starts a ready row with no recorded request; the start
	// clears a marker that is not there and leaves it NULL.
	unrequestedID := insertJobInStatus(t, st, SyncJobReadyForReview)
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
