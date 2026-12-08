package store

import (
	"context"
	"path/filepath"
	"testing"
)

// setStartGate writes the approval posture directly so a test can start from
// any row fact without going through the switch-time stamp.
func setStartGate(t *testing.T, st *Store, id int64, gated bool) {
	t.Helper()
	if _, err := st.DB.Exec(
		`UPDATE sync_mux_jobs SET start_gated = ? WHERE id = ?`, boolInt(gated), id); err != nil {
		t.Fatalf("set job %d start_gated %v: %v", id, gated, err)
	}
}

// markPublishRequested seeds the durable Publish request directly, the way the
// publish endpoint does, so a test can admit a manual-origin parked row to the
// mux.
func markPublishRequested(t *testing.T, st *Store, id int64) {
	t.Helper()
	if _, err := st.DB.Exec(
		`UPDATE sync_mux_jobs SET publish_requested_at = CURRENT_TIMESTAMP WHERE id = ?`, id); err != nil {
		t.Fatalf("seed the publish request for job %d: %v", id, err)
	}
}

// TestSyncJobMuxAdmissionRequiresPublish pins the manual-origin mux gate. A
// parked Studio job is never admitted by analysis intent — a run marker, a
// Sync Hint or an ungated Automatic pass — because the mux writes the target
// file. Only an explicit publish request admits it. A queue-origin row keeps
// today's whole-run admission, since its approval already meant "publish".
func TestSyncJobMuxAdmissionRequiresPublish(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	admitted := func(t *testing.T, id int64, automatic bool) bool {
		t.Helper()
		var n int
		if err := st.DB.QueryRow(
			`SELECT count(*) FROM sync_mux_jobs WHERE id = ? AND `+SyncJobMuxAdmissionWhere(automatic),
			id).Scan(&n); err != nil {
			t.Fatalf("read mux admission for job %d: %v", id, err)
		}
		return n == 1
	}

	// No hint, Manual: the selection and the claim both refuse a manual-origin
	// parked row without a publish request, and the row stays put.
	plain := insertJobInStatus(t, st, SyncJobReadyForReview)
	if admitted(t, plain, false) {
		t.Error("a manual-origin parked row without Publish was mux-admitted by the Manual selection")
	}
	if started, err := st.StartSyncJobMux(ctx, plain, false); err != nil || started {
		t.Errorf("StartSyncJobMux without Publish = %v/%v, want false/nil", started, err)
	}
	if got := mustJob(t, st, plain).Status; got != SyncJobReadyForReview {
		t.Errorf("a refused start moved the row to %q, want ready_for_review", got)
	}

	// A hint is analysis intent, not library-write intent: it does not admit the
	// hinted row in either mode.
	hinted := insertJobInStatus(t, st, SyncJobReadyForReview)
	if _, err := st.DB.Exec(
		`INSERT INTO sync_hints (sync_job_id, film_time_ms, donor_shift_ms) VALUES (?, 1000, 250)`,
		hinted); err != nil {
		t.Fatalf("seed the hint: %v", err)
	}
	if admitted(t, hinted, false) || admitted(t, hinted, true) {
		t.Error("a Sync Hint mux-admitted a manual-origin parked row")
	}
	if started, err := st.StartSyncJobMux(ctx, hinted, false); err != nil || started {
		t.Errorf("StartSyncJobMux of a hinted manual row = %v/%v, want false/nil", started, err)
	}

	// An ungated Automatic pass is the same analysis intent: start_gated=0 does
	// not open the library write.
	ungated := insertJobInStatus(t, st, SyncJobReadyForReview)
	setStartGate(t, st, ungated, false)
	if admitted(t, ungated, true) {
		t.Error("an ungated Automatic pass mux-admitted a manual-origin parked row")
	}

	// Publish is the one admission. It sets the publish request and the run
	// marker together (the endpoint's durable write), so the same manual-origin
	// row now muxes.
	markPublishRequested(t, st, plain)
	if _, err := st.DB.Exec(
		`UPDATE sync_mux_jobs SET mux_requested_at = CURRENT_TIMESTAMP WHERE id = ?`, plain); err != nil {
		t.Fatalf("seed the publish run marker: %v", err)
	}
	if !admitted(t, plain, false) {
		t.Error("a published manual-origin parked row was not mux-admitted")
	}
	if started, err := st.StartSyncJobMux(ctx, plain, true); err != nil || !started {
		t.Fatalf("StartSyncJobMux after Publish = %v/%v, want true/nil", started, err)
	}
	if got := mustJob(t, st, plain).Status; got != SyncJobMuxing {
		t.Errorf("status after the publish start = %q, want muxing", got)
	}

	// A queue-origin row keeps today's whole-run admission: its approval already
	// meant "publish", so a run marker that survives the park muxes it with no
	// Publish call.
	queueID := insertApprovalQueueRow(t, st, t.TempDir(), "Queue Movie.pl.mka")
	queueJob := insertJobInStatus(t, st, SyncJobReadyForReview)
	if _, err := st.DB.Exec(
		`UPDATE sync_mux_jobs SET origin_queue_id = ?, mux_requested_at = CURRENT_TIMESTAMP WHERE id = ?`,
		queueID, queueJob); err != nil {
		t.Fatalf("set queue origin and run marker: %v", err)
	}
	if !admitted(t, queueJob, false) {
		t.Error("a queue-origin parked row was not mux-admitted without Publish")
	}
	if started, err := st.StartSyncJobMux(ctx, queueJob, true); err != nil || !started {
		t.Fatalf("StartSyncJobMux of a queue-origin row = %v/%v, want true/nil", started, err)
	}
}

// TestSyncJobStartAdmission is the admission table: every queued row fact the
// selection and the claim read. Manual is exactly today's rule (marker or
// hint); Automatic also admits ungated rows, but a start-gated row still waits
// for its own marker or hint.
func TestSyncJobStartAdmission(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	cases := []struct {
		name             string
		automatic        bool
		gated, requested bool
		hinted, want     bool
	}{
		{"manual unrequested waits", false, false, false, false, false},
		{"manual requested", false, false, true, false, true},
		{"manual hinted", false, false, false, true, true},
		{"manual gated requested", false, true, true, false, true},
		{"automatic ungated is work", true, false, false, false, true},
		{"automatic gated waits", true, true, false, false, false},
		{"automatic gated requested", true, true, true, false, true},
		{"automatic gated hinted", true, true, false, true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id := insertJobInStatus(t, st, SyncJobQueued)
			setStartGate(t, st, id, tc.gated)
			if tc.requested {
				if _, err := st.DB.Exec(
					`UPDATE sync_mux_jobs SET mux_requested_at = CURRENT_TIMESTAMP WHERE id = ?`, id); err != nil {
					t.Fatalf("seed the run marker: %v", err)
				}
			}
			if tc.hinted {
				if _, err := st.DB.Exec(
					`INSERT INTO sync_hints (sync_job_id, film_time_ms, donor_shift_ms) VALUES (?, 1000, 250)`,
					id); err != nil {
					t.Fatalf("seed the hint: %v", err)
				}
			}

			claimed, err := st.ClaimSyncJob(ctx, id, tc.automatic)
			if err != nil {
				t.Fatalf("ClaimSyncJob(automatic=%v) error: %v", tc.automatic, err)
			}
			if claimed != tc.want {
				t.Fatalf("ClaimSyncJob(automatic=%v) = %v, want %v", tc.automatic, claimed, tc.want)
			}
			wantStatus := SyncJobQueued
			if tc.want {
				wantStatus = SyncJobAnalyzing
			}
			if rec := mustJob(t, st, id); rec.Status != wantStatus {
				t.Errorf("status = %q, want %q", rec.Status, wantStatus)
			}
		})
	}
}

// TestClaimSyncJobAdmitsOnlyQueuedRows pins the other half of the table: a
// start-gated or ungated row in any other status is never claimed, whatever the
// mode.
func TestClaimSyncJobAdmitsOnlyQueuedRows(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	for _, status := range syncJobStatusOrder {
		if status == SyncJobQueued {
			continue
		}
		for _, gated := range []bool{false, true} {
			id := insertJobInStatus(t, st, status)
			setStartGate(t, st, id, gated)
			claimed, err := st.ClaimSyncJob(ctx, id, true)
			if err != nil {
				t.Fatalf("ClaimSyncJob(%s, gated=%v) error: %v", status, gated, err)
			}
			if claimed {
				t.Errorf("ClaimSyncJob(%s, gated=%v) = true, want false", status, gated)
			}
			if rec := mustJob(t, st, id); rec.Status != status {
				t.Errorf("%s row moved to %q after a refused claim", status, rec.Status)
			}
		}
	}
}

// TestCreateSyncJobPersistsStartGate is the birth posture: the insert writes the
// flag and both reads (the row and the queue projection) carry it back.
func TestCreateSyncJobPersistsStartGate(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	base := mustJob(t, st, insertAnalysisJob(t, st, t.TempDir()))
	dir := t.TempDir()
	cacheID := insertArrCacheRow(t, st, insertArrInstance(t, st), 7, "M", dir, "[]",
		filepath.Join(dir, "Movie.mkv"))
	rec, err := st.CreateSyncJob(ctx, SyncJobCreate{
		VaultTrackID:         base.TargetTrackID,
		TargetLibraryCacheID: cacheID,
		TargetVideoPath:      filepath.Join(dir, "Movie.mkv"),
		TargetLangISO2:       base.TargetLangISO2,
		StartGated:           true,
	})
	if err != nil {
		t.Fatalf("CreateSyncJob: %v", err)
	}
	if !rec.StartGated {
		t.Error("SyncJobRecord.StartGated = false, want true")
	}

	queue, err := st.ListMuxQueueJobs(ctx)
	if err != nil {
		t.Fatalf("ListMuxQueueJobs: %v", err)
	}
	found := false
	for _, job := range queue {
		if job.ID != rec.ID {
			continue
		}
		found = true
		if !job.StartGated {
			t.Error("MuxQueueJob.StartGated = false, want true")
		}
	}
	if !found {
		t.Fatalf("created job %d is missing from the queue", rec.ID)
	}
}

// TestSetSyncJobStartGate covers the switch-time stamp: only a startable row
// that still waits for a click is written, and the status is preserved.
func TestSetSyncJobStartGate(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	queued := insertJobInStatus(t, st, SyncJobQueued)
	ready := insertJobInStatus(t, st, SyncJobReadyForReview)
	requested := insertJobInStatus(t, st, SyncJobQueued)
	if _, err := st.DB.Exec(
		`UPDATE sync_mux_jobs SET mux_requested_at = CURRENT_TIMESTAMP WHERE id = ?`, requested); err != nil {
		t.Fatalf("seed the run marker: %v", err)
	}
	hinted := insertJobInStatus(t, st, SyncJobReadyForReview)
	if _, err := st.DB.Exec(
		`INSERT INTO sync_hints (sync_job_id, film_time_ms, donor_shift_ms) VALUES (?, 1000, 250)`,
		hinted); err != nil {
		t.Fatalf("seed the hint: %v", err)
	}
	held := insertJobInStatus(t, st, SyncJobHeld)
	analyzing := insertJobInStatus(t, st, SyncJobAnalyzing)
	failed := insertJobInStatus(t, st, SyncJobFailed)

	updated, err := st.SetSyncJobStartGate(ctx, true)
	if err != nil {
		t.Fatalf("SetSyncJobStartGate(true): %v", err)
	}
	if updated != 2 {
		t.Errorf("updated = %d, want 2 (the plain queued and ready rows)", updated)
	}
	for _, tc := range []struct {
		id   int64
		name string
		want bool
	}{
		{queued, "queued", true},
		{ready, "ready_for_review", true},
		{requested, "requested", false},
		{hinted, "hinted", false},
		{held, "held", false},
		{analyzing, "analyzing", false},
		{failed, "failed", false},
	} {
		if got := mustJob(t, st, tc.id).StartGated; got != tc.want {
			t.Errorf("%s start_gated = %v, want %v", tc.name, got, tc.want)
		}
	}
	seeded := []struct {
		id     int64
		status SyncJobStatus
	}{
		{queued, SyncJobQueued},
		{ready, SyncJobReadyForReview},
		{requested, SyncJobQueued},
		{hinted, SyncJobReadyForReview},
		{held, SyncJobHeld},
		{analyzing, SyncJobAnalyzing},
		{failed, SyncJobFailed},
	}
	for _, row := range seeded {
		if got := mustJob(t, st, row.id).Status; got != row.status {
			t.Errorf("job %d status = %q after the stamp, want %q (status-preserving)",
				row.id, got, row.status)
		}
	}

	// Idempotent: a second stamp writes the rows again and changes nothing.
	updated, err = st.SetSyncJobStartGate(ctx, true)
	if err != nil {
		t.Fatalf("second SetSyncJobStartGate(true): %v", err)
	}
	if updated != 2 {
		t.Errorf("second updated = %d, want 2", updated)
	}
	if got := mustJob(t, st, queued).StartGated; !got {
		t.Error("second stamp cleared start_gated on the queued row")
	}

	updated, err = st.SetSyncJobStartGate(ctx, false)
	if err != nil {
		t.Fatalf("SetSyncJobStartGate(false): %v", err)
	}
	if updated != 2 {
		t.Errorf("release updated = %d, want 2", updated)
	}
	for _, id := range []int64{queued, ready} {
		if got := mustJob(t, st, id).StartGated; got {
			t.Errorf("job %d start_gated = true after release", id)
		}
	}
}
