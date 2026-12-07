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
