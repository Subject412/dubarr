package syncworker

// Phase 9 of the 0.8 queues plan: analysis parks at ready_for_review, and the
// mux is a separate worker step started by an operator request or by Automatic
// mode. These tests pin the six cases the plan lists, including the crash-safe
// hand-off: everything the mux needs is on the row, not in the analysis pass's
// memory.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Subject412/dubarr/backend/internal/analyze"
	"github.com/Subject412/dubarr/backend/internal/mux"
	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
)

// parkForMux records a muxable report on a claimed job and parks it: the state
// the analysis step leaves behind for the mux step.
func parkForMux(t *testing.T, r *rig, jobID int64, report analyze.Report) {
	t.Helper()
	ctx := context.Background()
	if ok, err := r.store.ClaimSyncJob(ctx, jobID, true); err != nil || !ok {
		t.Fatalf("ClaimSyncJob(%d) = %v/%v", jobID, ok, err)
	}
	offset := int64(1205)
	if err := r.store.RecordSyncJobReport(ctx, jobID, string(report.SyncMethod), offset, report.ConfidenceScore(), report, "", "", ""); err != nil {
		t.Fatalf("RecordSyncJobReport(%d): %v", jobID, err)
	}
	if ok, err := r.store.ParkSyncJobForReview(ctx, jobID); err != nil || !ok {
		t.Fatalf("ParkSyncJobForReview(%d) = %v/%v", jobID, ok, err)
	}
}

// newTrackJob inserts one more vault track against the rig's media and creates
// a queued job for it against the same target. It carries the queue (automatic)
// origin, so the chain keeps its whole-run semantics: a manual-origin Studio
// job parks after analysis and waits for Publish.
func newTrackJob(t *testing.T, r *rig, filename string) (jobID, trackID int64) {
	t.Helper()
	var mediaID int64
	if err := r.store.DB.QueryRow(
		`SELECT vault_media_id FROM audio_tracks WHERE id = ?`, r.trackID).Scan(&mediaID); err != nil {
		t.Fatalf("read media id: %v", err)
	}
	path := filepath.Join(filepath.Dir(r.target), filename)
	if err := os.WriteFile(path, []byte(filename), 0o600); err != nil {
		t.Fatalf("write track %s: %v", filename, err)
	}
	trackID = insertTrack(t, r.store.DB, mediaID, path)
	queueID := r.queueID
	rec, err := r.store.CreateSyncJob(context.Background(), store.SyncJobCreate{
		VaultTrackID:         trackID,
		TargetLibraryCacheID: r.libID,
		TargetVideoPath:      r.target,
		TargetLangISO2:       "pl",
		OriginQueueID:        &queueID,
	})
	if err != nil {
		t.Fatalf("CreateSyncJob(%s): %v", filename, err)
	}
	return rec.ID, trackID
}

func jobRec(t *testing.T, r *rig, id int64) store.SyncJobRecord {
	t.Helper()
	rec, ok, err := r.store.SyncJobByID(context.Background(), id)
	if err != nil || !ok {
		t.Fatalf("SyncJobByID(%d) = %v/%v", id, ok, err)
	}
	return rec
}

// group 1: in Manual mode a queued job is not work until the operator starts
// the run. A pass makes no executor or mux call, the row stays queued and no
// request marker is written behind the operator's back.
func TestManualQueuedWaitsForStart(t *testing.T) {
	r := newRig(t)
	setManualMux(t, r)
	jobID := r.newJob(t)

	ex := &fakeExecutor{report: stableReport()}
	mx := &fakeMuxer{}
	w := newWorker(t, r, ex, mx, &fakeRescanner{})

	processPass(t, w)
	processPass(t, w)

	if len(ex.calls) != 0 {
		t.Fatalf("Execute calls = %v, want none before Start", ex.calls)
	}
	if len(mx.jobs) != 0 {
		t.Fatalf("Mux calls = %d, want 0 in Manual mode before Start", len(mx.jobs))
	}
	rec := jobRec(t, r, jobID)
	if rec.Status != store.SyncJobQueued {
		t.Fatalf("status = %q (%s), want queued", rec.Status, rec.ErrorMessage)
	}
	if rec.MuxRequestedAt != "" {
		t.Fatalf("mux_requested_at = %q, want none", rec.MuxRequestedAt)
	}
}

// group 1b: one Start owns the whole run. In Manual a requested queued job
// analyses, records its report and muxes in a single drain pass, ending
// completed with the marker consumed.
func TestManualStartAnalysesAndMuxesInOnePass(t *testing.T) {
	r := newRig(t)
	setManualMux(t, r)
	jobID := r.newJob(t)
	if err := r.store.RequestSyncJobMux(context.Background(), jobID); err != nil {
		t.Fatalf("RequestSyncJobMux: %v", err)
	}

	ex := &fakeExecutor{report: stableReport()}
	mx := &fakeMuxer{}
	w := newWorker(t, r, ex, mx, &fakeRescanner{})
	processPass(t, w)

	if len(ex.calls) != 1 || ex.calls[0] != jobID {
		t.Fatalf("Execute calls = %v, want [%d]", ex.calls, jobID)
	}
	if len(mx.jobs) != 1 || mx.jobs[0].ID != jobID {
		t.Fatalf("Mux calls = %+v, want one mux of job %d in the same pass", mx.jobs, jobID)
	}
	rec := jobRec(t, r, jobID)
	if rec.Status != store.SyncJobCompleted {
		t.Fatalf("status = %q (%s), want completed", rec.Status, rec.ErrorMessage)
	}
	if rec.CalculatedOffsetMS != 1205 {
		t.Fatalf("calculated_offset_ms = %d, want the median 1205", rec.CalculatedOffsetMS)
	}
	var stored analyze.Report
	if err := json.Unmarshal([]byte(rec.CheckpointsJSON), &stored); err != nil {
		t.Fatalf("decode persisted report: %v", err)
	}
	if stored.Verdict != analyze.VerdictOK {
		t.Fatalf("persisted report verdict = %q, want ok", stored.Verdict)
	}
	if rec.MuxRequestedAt != "" {
		t.Fatalf("mux_requested_at = %q, want the request consumed by the run", rec.MuxRequestedAt)
	}
	if _, err := os.Stat(filepath.Join(r.workDir, "jobs", strconv.FormatInt(jobID, 10))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staging should be removed after the mux, stat err = %v", err)
	}
}

// group 2: Automatic mode carries the same job from analysis through mux in
// one worker pass and completes it with the output path.
func TestAutomaticModeAnalysesAndMuxesInOnePass(t *testing.T) {
	r := newRig(t) // the rig runs Automatic
	jobID := r.newJob(t)

	out := filepath.Join(filepath.Dir(r.target), "Movie (2020) [ArcA310].dubarr.mkv")
	mx := &fakeMuxer{result: mux.Result{OutputPath: out}}
	w := newWorker(t, r, &fakeExecutor{report: stableReport()}, mx, &fakeRescanner{})
	processPass(t, w)

	if len(mx.jobs) != 1 {
		t.Fatalf("Mux calls = %d, want 1", len(mx.jobs))
	}
	rec := jobRec(t, r, jobID)
	if rec.Status != store.SyncJobCompleted {
		t.Fatalf("status = %q (%s), want completed", rec.Status, rec.ErrorMessage)
	}
	if rec.OutputPath != out {
		t.Fatalf("output_path = %q, want %q", rec.OutputPath, out)
	}
}

// group 2b: a job approved while Manual was on is start-gated even after the
// switch to Automatic. A pass does not analyse it until the operator starts it;
// the request then carries it through in one pass.
func TestStartGatedQueuedWaitsInAutomaticMode(t *testing.T) {
	r := newRig(t) // the rig runs Automatic
	jobID := r.newJob(t)
	if _, err := r.store.SetSyncJobStartGate(context.Background(), true); err != nil {
		t.Fatalf("SetSyncJobStartGate(true): %v", err)
	}

	ex := &fakeExecutor{report: stableReport()}
	mx := &fakeMuxer{}
	w := newWorker(t, r, ex, mx, &fakeRescanner{})
	processPass(t, w)

	if len(ex.calls) != 0 {
		t.Fatalf("Execute calls = %v, want none for a start-gated queued row", ex.calls)
	}
	rec := jobRec(t, r, jobID)
	if rec.Status != store.SyncJobQueued || !rec.StartGated {
		t.Fatalf("row = %q gated %v, want queued and gated", rec.Status, rec.StartGated)
	}

	if err := r.store.RequestSyncJobMux(context.Background(), jobID); err != nil {
		t.Fatalf("RequestSyncJobMux: %v", err)
	}
	processPass(t, w)
	if len(ex.calls) != 1 {
		t.Fatalf("Execute calls = %v after the operator start, want one", ex.calls)
	}
	if rec := jobRec(t, r, jobID); rec.Status != store.SyncJobCompleted {
		t.Fatalf("status = %q (%s), want completed after the start", rec.Status, rec.ErrorMessage)
	}
}

// group 2c: a start-gated parked row is not muxed by an Automatic pass either;
// only the operator's durable request starts it.
func TestStartGatedParkedWaitsInAutomaticMode(t *testing.T) {
	r := newRig(t) // the rig runs Automatic
	jobID := r.newJob(t)
	parkForMux(t, r, jobID, stableReport())
	if _, err := r.store.SetSyncJobStartGate(context.Background(), true); err != nil {
		t.Fatalf("SetSyncJobStartGate(true): %v", err)
	}

	out := filepath.Join(filepath.Dir(r.target), "Movie (2020) [ArcA310].gated.mkv")
	mx := &fakeMuxer{result: mux.Result{OutputPath: out}}
	w := newWorker(t, r, &fakeExecutor{report: stableReport()}, mx, &fakeRescanner{})
	processPass(t, w)
	if len(mx.jobs) != 0 {
		t.Fatalf("Mux calls = %d, want 0 for a start-gated parked row", len(mx.jobs))
	}
	if rec := jobRec(t, r, jobID); rec.Status != store.SyncJobReadyForReview {
		t.Fatalf("status = %q, want ready_for_review", rec.Status)
	}

	if err := r.store.RequestSyncJobMux(context.Background(), jobID); err != nil {
		t.Fatalf("RequestSyncJobMux: %v", err)
	}
	processPass(t, w)
	if len(mx.jobs) != 1 || mx.jobs[0].ID != jobID {
		t.Fatalf("Mux calls = %+v, want one mux of job %d after the request", mx.jobs, jobID)
	}
	if rec := jobRec(t, r, jobID); rec.Status != store.SyncJobCompleted {
		t.Fatalf("status = %q (%s), want completed", rec.Status, rec.ErrorMessage)
	}
}

// group 3: a request marker on a parked job starts the mux on the next pass in
// Manual mode. The mux step stages the vault track again, so the file the muxer
// receives exists (the analysis staging was cleaned).
func TestRequestMarkerStartsMuxAndRestages(t *testing.T) {
	r := newRig(t)
	setManualMux(t, r)
	jobID := r.newJob(t)
	parkForMux(t, r, jobID, stableReport())
	expectedStage := filepath.Join(r.workDir, "jobs", strconv.FormatInt(jobID, 10),
		fmt.Sprintf("target-%d-track.pl.mka", r.trackID))

	staged := false
	mx := &fakeMuxer{check: func(job mux.Job) {
		if job.AudioPath != expectedStage {
			t.Errorf("mux audio = %q, want the re-staged copy %q", job.AudioPath, expectedStage)
		}
		if info, err := os.Stat(job.AudioPath); err != nil || !info.Mode().IsRegular() {
			t.Errorf("mux audio %s was not staged for the mux pass (stat err = %v)", job.AudioPath, err)
			return
		}
		staged = true
	}}
	w := newWorker(t, r, &fakeExecutor{report: stableReport()}, mx, &fakeRescanner{})

	processPass(t, w)
	rec := jobRec(t, r, jobID)
	if rec.Status != store.SyncJobReadyForReview {
		t.Fatalf("status before the request = %q, want ready_for_review", rec.Status)
	}
	if len(mx.jobs) != 0 {
		t.Fatalf("Mux calls = %d before the request, want 0", len(mx.jobs))
	}
	if err := r.store.RequestSyncJobMux(context.Background(), jobID); err != nil {
		t.Fatalf("RequestSyncJobMux: %v", err)
	}
	if rec = jobRec(t, r, jobID); rec.MuxRequestedAt == "" {
		t.Fatal("request marker was not recorded on the row")
	}

	processPass(t, w)

	if len(mx.jobs) != 1 || !staged {
		t.Fatalf("Mux calls = %d, staged = %v; want one mux of a re-staged copy", len(mx.jobs), staged)
	}
	rec = jobRec(t, r, jobID)
	if rec.Status != store.SyncJobCompleted {
		t.Fatalf("status = %q (%s), want completed", rec.Status, rec.ErrorMessage)
	}
	if rec.MuxRequestedAt != "" {
		t.Fatalf("mux_requested_at = %q, want it cleared by the start", rec.MuxRequestedAt)
	}
	if _, err := os.Stat(filepath.Join(r.workDir, "jobs", strconv.FormatInt(jobID, 10))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staging should be removed after the mux, stat err = %v", err)
	}
}

// TestMuxRefusesMismatchedPairBeforeStaging is #498 at the worker: the row may
// have been created before the server guard, or its target may have changed
// while it waited. The identity check runs before the transcode plan and any
// staging, so the job fails terminally and the muxer is never called.
func TestMuxRefusesMismatchedPairBeforeStaging(t *testing.T) {
	r := newRig(t) // Automatic: the parked job's mux is selected without a request.
	jobID := r.newJob(t)
	parkForMux(t, r, jobID, stableReport())

	if _, err := r.store.DB.Exec(
		`UPDATE arr_library_cache SET title = 'Shrek 2', year = 2004 WHERE id = ?`,
		r.libID); err != nil {
		t.Fatalf("retitle library %d: %v", r.libID, err)
	}

	mx := &fakeMuxer{}
	w := newWorker(t, r, &fakeExecutor{}, mx, &fakeRescanner{})
	processPass(t, w)

	if len(mx.jobs) != 0 {
		t.Fatalf("Mux calls = %d, want 0 for a mismatched pair", len(mx.jobs))
	}
	rec := jobRec(t, r, jobID)
	if rec.Status != store.SyncJobFailed {
		t.Fatalf("status = %q (%s), want failed", rec.Status, rec.ErrorMessage)
	}
	if !strings.Contains(rec.ErrorMessage, "different titles") {
		t.Fatalf("error_message = %q, want the different-titles sentence", rec.ErrorMessage)
	}
	if _, err := os.Stat(filepath.Join(r.workDir, "jobs", strconv.FormatInt(jobID, 10))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staging should not exist for a refused pair, stat err = %v", err)
	}
}

// group 4: a requested job whose recorded report is not muxable fails with the
// existing ErrUnmuxableVerdict sentence (including review_reason) and never
// reaches the muxer.
func TestRequestedUnmuxableReportFailsWithoutMux(t *testing.T) {
	r := newRig(t)
	setManualMux(t, r)
	jobID := r.newJob(t)

	report := driftReport()
	report.Fit.Shape = analyze.ShapeCut
	report.Fit.TempoFactor = 0
	report.ReviewReason = "cut not confident — applied the dominant offset"
	parkForMux(t, r, jobID, report)
	if err := r.store.RequestSyncJobMux(context.Background(), jobID); err != nil {
		t.Fatalf("RequestSyncJobMux: %v", err)
	}

	mx := &fakeMuxer{}
	w := newWorker(t, r, &fakeExecutor{}, mx, &fakeRescanner{})
	processPass(t, w)

	if len(mx.jobs) != 0 {
		t.Fatalf("Mux calls = %d, want 0 for an unmuxable report", len(mx.jobs))
	}
	rec := jobRec(t, r, jobID)
	if rec.Status != store.SyncJobFailed {
		t.Fatalf("status = %q, want failed", rec.Status)
	}
	for _, want := range []string{"not muxable", "drifting", "cut not confident"} {
		if !strings.Contains(rec.ErrorMessage, want) {
			t.Fatalf("error_message = %q, want it to carry %q", rec.ErrorMessage, want)
		}
	}
}

// group 4b: a started job whose report needs a human parks at needs_review
// with no mux and no leftover run request; the hint is then the only action.
func TestManualStartedReviewableReportParksWithoutMux(t *testing.T) {
	r := newRig(t)
	setManualMux(t, r)
	jobID := r.newJob(t)
	if err := r.store.RequestSyncJobMux(context.Background(), jobID); err != nil {
		t.Fatalf("RequestSyncJobMux: %v", err)
	}

	report := analyze.Report{
		Verdict:        analyze.VerdictUnreliable,
		Classification: analyze.ClassificationUnreliable,
		SyncMethod:     "same_lang_reference",
		OffsetsMS:      []float64{1200, 1210},
	}
	mx := &fakeMuxer{}
	w := newWorker(t, r, &fakeExecutor{report: report}, mx, &fakeRescanner{})
	processPass(t, w)

	if len(mx.jobs) != 0 {
		t.Fatalf("Mux calls = %d, want 0 for a reviewable report", len(mx.jobs))
	}
	rec := jobRec(t, r, jobID)
	if rec.Status != store.SyncJobNeedsReview {
		t.Fatalf("status = %q (%s), want needs_review", rec.Status, rec.ErrorMessage)
	}
	if rec.MuxRequestedAt != "" {
		t.Fatalf("mux_requested_at = %q, want cleared when the row entered review", rec.MuxRequestedAt)
	}
}

// group 4c: a hint is durable start intent. Submitting one on a parked row
// re-analyses and muxes in the same drain, with no second Start.
func TestManualHintRunsWithoutSecondStart(t *testing.T) {
	r := newRig(t)
	setManualMux(t, r)
	jobID := r.newJob(t)
	if err := r.store.RequestSyncJobMux(context.Background(), jobID); err != nil {
		t.Fatalf("RequestSyncJobMux: %v", err)
	}
	review := analyze.Report{
		Verdict:        analyze.VerdictUnreliable,
		Classification: analyze.ClassificationUnreliable,
		SyncMethod:     "same_lang_reference",
		OffsetsMS:      []float64{1200, 1210},
	}
	w := newWorker(t, r, &fakeExecutor{report: review}, &fakeMuxer{}, &fakeRescanner{})
	processPass(t, w)
	if rec := jobRec(t, r, jobID); rec.Status != store.SyncJobNeedsReview {
		t.Fatalf("status before the hint = %q, want needs_review", rec.Status)
	}

	if _, queued, err := r.store.RecordSyncHintAndQueue(context.Background(), jobID, store.SyncHint{
		FilmTimeMS: 10000, DonorShiftMS: 999,
	}); err != nil || !queued {
		t.Fatalf("RecordSyncHintAndQueue = %v/%v, want true/nil", queued, err)
	}
	if rec := jobRec(t, r, jobID); rec.Status != store.SyncJobQueued || rec.MuxRequestedAt == "" {
		t.Fatalf("hinted job = %q/marker %q, want queued with the hint's run request",
			rec.Status, rec.MuxRequestedAt)
	}

	mx := &fakeMuxer{}
	w = newWorker(t, r, &fakeExecutor{report: stableReport()}, mx, &fakeRescanner{})
	processPass(t, w)

	if len(mx.jobs) != 1 {
		t.Fatalf("Mux calls = %d, want 1 without a second Start", len(mx.jobs))
	}
	if rec := jobRec(t, r, jobID); rec.Status != store.SyncJobCompleted {
		t.Fatalf("status = %q (%s), want completed", rec.Status, rec.ErrorMessage)
	}
}

// TestManualHintedReheldJobRunsAfterRelease pins ADR-0030's durable hint across
// a gate re-hold. The hint queues the row, the claim-time re-check holds it for
// a target that vanished (clearing the run marker), and the release returns it
// to queued with only the hint row left. Manual must still select and claim it
// without a second Start: the hint is the durable intent, the marker is not.
func TestManualHintedReheldJobRunsAfterRelease(t *testing.T) {
	r := newRig(t)
	setManualMux(t, r)
	ctx := context.Background()
	jobID := r.newJob(t)
	if err := r.store.RequestSyncJobMux(ctx, jobID); err != nil {
		t.Fatalf("RequestSyncJobMux: %v", err)
	}

	// An unreliable report parks the run at needs_review and clears the marker.
	review := analyze.Report{
		Verdict:        analyze.VerdictUnreliable,
		Classification: analyze.ClassificationUnreliable,
		SyncMethod:     "same_lang_reference",
		OffsetsMS:      []float64{1200, 1210},
	}
	w := newWorker(t, r, &fakeExecutor{report: review}, &fakeMuxer{}, &fakeRescanner{})
	processPass(t, w)
	if rec := jobRec(t, r, jobID); rec.Status != store.SyncJobNeedsReview {
		t.Fatalf("status before the hint = %q, want needs_review", rec.Status)
	}

	if _, queued, err := r.store.RecordSyncHintAndQueue(ctx, jobID, store.SyncHint{
		FilmTimeMS: 10000, DonorShiftMS: 999,
	}); err != nil || !queued {
		t.Fatalf("RecordSyncHintAndQueue = %v/%v, want true/nil", queued, err)
	}

	// The target vanishes before the re-analysis, so the claim-time re-check
	// holds the row and clears the marker the hint set.
	if err := os.Remove(r.target); err != nil {
		t.Fatalf("remove target: %v", err)
	}
	processPass(t, w)
	rec := jobRec(t, r, jobID)
	if rec.Status != store.SyncJobHeld || rec.HeldReason != store.HeldReasonMissingTarget {
		t.Fatalf("status after the claim-time re-check = %q (%s), want held/missing_target",
			rec.Status, rec.HeldReason)
	}
	if rec.MuxRequestedAt != "" {
		t.Fatalf("mux_requested_at = %q, want cleared by the hold", rec.MuxRequestedAt)
	}

	// The projection releases it back to queued with no marker at all.
	released, err := r.store.ReleaseHeldJobs(ctx, func(store.HeldJob) bool { return true })
	if err != nil || released != 1 {
		t.Fatalf("ReleaseHeldJobs = %d/%v, want 1/nil", released, err)
	}
	if rec := jobRec(t, r, jobID); rec.Status != store.SyncJobQueued || rec.MuxRequestedAt != "" {
		t.Fatalf("released job = %q/marker %q, want queued with no marker", rec.Status, rec.MuxRequestedAt)
	}
	if err := os.WriteFile(r.target, []byte("target"), 0o600); err != nil {
		t.Fatalf("restore target: %v", err)
	}

	// Manual still runs it: the hint is the admission the selection and the
	// atomic claim share.
	ex := &fakeExecutor{report: stableReport()}
	mx := &fakeMuxer{}
	w = newWorker(t, r, ex, mx, &fakeRescanner{})
	processPass(t, w)
	if len(ex.calls) != 1 || ex.calls[0] != jobID {
		t.Fatalf("Execute calls = %v, want [%d] without a second Start", ex.calls, jobID)
	}
	if rec := jobRec(t, r, jobID); rec.Status != store.SyncJobCompleted {
		t.Fatalf("status after the hinted rerun = %q (%s), want completed", rec.Status, rec.ErrorMessage)
	}
}

// group 4d: a held job promoted by the eligibility projection waits for Start
// in Manual, exactly like any other queued birth.
func TestManualReleasedHeldJobWaitsForStart(t *testing.T) {
	r := newRig(t)
	setManualMux(t, r)
	ctx := context.Background()
	queueID := r.queueID
	rec, err := r.store.CreateSyncJob(ctx, store.SyncJobCreate{
		VaultTrackID:         r.trackID,
		TargetLibraryCacheID: r.libID,
		TargetVideoPath:      r.target,
		TargetLangISO2:       "pl",
		Status:               store.SyncJobHeld,
		HeldReason:           store.HeldReasonWaitingForTags,
		OriginQueueID:        &queueID,
	})
	if err != nil {
		t.Fatalf("CreateSyncJob(held): %v", err)
	}
	released, err := r.store.ReleaseHeldJobs(ctx, func(store.HeldJob) bool { return true })
	if err != nil || released != 1 {
		t.Fatalf("ReleaseHeldJobs = %d/%v, want 1/nil", released, err)
	}
	if rec := jobRec(t, r, rec.ID); rec.Status != store.SyncJobQueued {
		t.Fatalf("status after release = %q, want queued", rec.Status)
	}

	ex := &fakeExecutor{report: stableReport()}
	mx := &fakeMuxer{}
	w := newWorker(t, r, ex, mx, &fakeRescanner{})
	processPass(t, w)
	if len(ex.calls) != 0 || len(mx.jobs) != 0 {
		t.Fatalf("released job ran before Start: executor %v, mux %d", ex.calls, len(mx.jobs))
	}

	if err := r.store.RequestSyncJobMux(ctx, rec.ID); err != nil {
		t.Fatalf("RequestSyncJobMux: %v", err)
	}
	processPass(t, w)
	if rec := jobRec(t, r, rec.ID); rec.Status != store.SyncJobCompleted {
		t.Fatalf("status after Start = %q (%s), want completed", rec.Status, rec.ErrorMessage)
	}
}

// group 4e: a target-changed requeue keeps the operator's run request, so the
// next Manual pass re-analyses and muxes the new file without a second click.
func TestManualRequeuePreservesTheRunRequest(t *testing.T) {
	r := newRig(t)
	setManualMux(t, r)
	jobID := r.newJob(t)
	if err := r.store.RequestSyncJobMux(context.Background(), jobID); err != nil {
		t.Fatalf("RequestSyncJobMux: %v", err)
	}

	ex := &fakeExecutor{report: stableReport()}
	requeue := &scriptedMuxer{errs: map[int64]error{
		jobID: fmt.Errorf("%w: %s", mux.ErrTargetChanged, r.target),
	}}
	w := newWorker(t, r, ex, requeue, &fakeRescanner{})
	processPass(t, w)

	if len(ex.calls) != 1 || requeue.count(jobID) != 1 {
		t.Fatalf("first pass executor %v mux %d, want one of each", ex.calls, requeue.count(jobID))
	}
	rec := jobRec(t, r, jobID)
	if rec.Status != store.SyncJobQueued {
		t.Fatalf("status after requeue = %q, want queued", rec.Status)
	}
	if rec.MuxRequestedAt == "" {
		t.Fatal("the requeue did not preserve the run request")
	}

	mx := &fakeMuxer{}
	w = newWorker(t, r, &fakeExecutor{report: stableReport()}, mx, &fakeRescanner{})
	processPass(t, w)
	if len(mx.jobs) != 1 {
		t.Fatalf("Mux calls = %d on the pass after the requeue, want 1 without another Start", len(mx.jobs))
	}
	if rec := jobRec(t, r, jobID); rec.Status != store.SyncJobCompleted {
		t.Fatalf("status after the second pass = %q (%s), want completed", rec.Status, rec.ErrorMessage)
	}
}

// group 5: candidates counts parked and muxing jobs, so a second ready job for
// the same target/language reaches mux as an ambiguity instead of a second
// appended track.
func TestCandidatesCountParkedAndMuxingJobs(t *testing.T) {
	r := newRig(t)
	setManualMux(t, r)
	jobA := r.newJob(t)
	jobB, trackB := newTrackJob(t, r, "b.pl.mka")
	jobC, trackC := newTrackJob(t, r, "c.pl.mka")
	parkForMux(t, r, jobA, stableReport())
	parkForMux(t, r, jobB, stableReport())
	parkForMux(t, r, jobC, stableReport())
	if ok, err := r.store.StartSyncJobMux(context.Background(), jobC, false); err != nil || !ok {
		t.Fatalf("StartSyncJobMux(%d) = %v/%v", jobC, ok, err)
	}

	recA := jobRec(t, r, jobA)
	w := newWorker(t, r, &fakeExecutor{}, &fakeMuxer{}, &fakeRescanner{})
	candidates, err := w.candidates(context.Background(), jobA, recA)
	if err != nil {
		t.Fatalf("candidates: %v", err)
	}
	seen := map[int64]bool{}
	for _, c := range candidates {
		seen[c.TrackID] = true
	}
	if !seen[trackB] || !seen[trackC] {
		t.Fatalf("candidates = %+v, want parked track %d and muxing track %d", candidates, trackB, trackC)
	}

	if err := r.store.RequestSyncJobMux(context.Background(), jobA); err != nil {
		t.Fatalf("RequestSyncJobMux: %v", err)
	}
	mx := &fakeMuxer{
		err: fmt.Errorf("%w: two parked tracks for the target", mux.ErrAmbiguous),
		check: func(job mux.Job) {
			ids := map[int64]bool{}
			for _, c := range job.Candidates {
				ids[c.TrackID] = true
			}
			if !ids[trackB] || !ids[trackC] {
				t.Errorf("mux candidates = %+v, want the other parked jobs", job.Candidates)
			}
		},
	}
	w = newWorker(t, r, &fakeExecutor{}, mx, &fakeRescanner{})
	processPass(t, w)

	if len(mx.jobs) != 1 {
		t.Fatalf("Mux calls = %d, want 1", len(mx.jobs))
	}
	if rec := jobRec(t, r, jobA); rec.Status != store.SyncJobFailed || !strings.Contains(rec.ErrorMessage, "ambiguous") {
		t.Fatalf("job = %q/%q, want a failed ambiguity", rec.Status, rec.ErrorMessage)
	}
}

// group 7: a manual (Studio) job muxes only through Publish. The approval that
// created a queue job already meant "write the library"; a manual job's
// analysis says nothing about the target, so its mux is a separate, durable
// request the operator makes from the Studio.

// readyManualJob creates a Studio job and parks it at ready_for_review with the
// report the mux step needs: the state Publish acts on.
func readyManualJob(t *testing.T, r *rig) int64 {
	t.Helper()
	jobID := r.newManualJob(t)
	parkForMux(t, r, jobID, stableReport())
	return jobID
}

// TestManualReadyNotAutoMuxedInAutomaticMode: an Automatic pass claims and
// analyses an ungated manual row, then parks it instead of muxing it. Automatic
// is the mode that would mux an ungated queue-origin ready row itself, so this
// is the gate, not the mode switch, doing the work.
func TestManualReadyNotAutoMuxedInAutomaticMode(t *testing.T) {
	r := newRig(t) // Automatic
	jobID := r.newManualJob(t)

	ex := &fakeExecutor{report: stableReport()}
	mx := &fakeMuxer{}
	w := newWorker(t, r, ex, mx, &fakeRescanner{})
	processPass(t, w)

	if len(ex.calls) != 1 || ex.calls[0] != jobID {
		t.Fatalf("Execute calls = %v, want [%d] (the analysis runs)", ex.calls, jobID)
	}
	if len(mx.jobs) != 0 {
		t.Fatalf("Mux calls = %d, want 0: a manual row muxes only after Publish", len(mx.jobs))
	}
	rec := jobRec(t, r, jobID)
	if rec.Status != store.SyncJobReadyForReview {
		t.Fatalf("status = %q (%s), want ready_for_review", rec.Status, rec.ErrorMessage)
	}
	if rec.MuxRequestedAt != "" || rec.PublishRequestedAt != "" {
		t.Fatalf("markers after the park = mux %q / publish %q, want both empty",
			rec.MuxRequestedAt, rec.PublishRequestedAt)
	}
}

// TestManualStartMarkerDoesNotMux: the queue's Start writes mux_requested_at,
// which is analysis intent, not publish intent. A manual ready row that carries
// it is still not selected for the mux, in either mode.
func TestManualStartMarkerDoesNotMux(t *testing.T) {
	for _, tc := range []struct {
		name      string
		automatic bool
	}{
		{"manual", false},
		{"automatic", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			if !tc.automatic {
				setManualMux(t, r)
			}
			jobID := readyManualJob(t, r)
			if err := r.store.RequestSyncJobMux(context.Background(), jobID); err != nil {
				t.Fatalf("RequestSyncJobMux: %v", err)
			}

			mx := &fakeMuxer{}
			w := newWorker(t, r, &fakeExecutor{report: stableReport()}, mx, &fakeRescanner{})
			processPass(t, w)

			if len(mx.jobs) != 0 {
				t.Fatalf("Mux calls = %d, want 0 for a start marker on a manual row", len(mx.jobs))
			}
			rec := jobRec(t, r, jobID)
			if rec.Status != store.SyncJobReadyForReview {
				t.Fatalf("status = %q (%s), want ready_for_review", rec.Status, rec.ErrorMessage)
			}
			if rec.MuxRequestedAt == "" {
				t.Errorf("mux_requested_at was cleared, want the operator's start marker left as it was")
			}
			if rec.PublishRequestedAt != "" {
				t.Errorf("publish_requested_at = %q, want none (no Publish was made)", rec.PublishRequestedAt)
			}
		})
	}
}

// TestManualHintDoesNotMux: a hint is durable analysis intent (ADR-0030) and
// admits a queue-origin job to the mux in Manual mode, but it is not a publish
// request: a hinted manual row stays parked.
func TestManualHintDoesNotMux(t *testing.T) {
	for _, tc := range []struct {
		name      string
		automatic bool
	}{
		{"manual", false},
		{"automatic", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			if !tc.automatic {
				setManualMux(t, r)
			}
			jobID := readyManualJob(t, r)
			if _, err := r.store.DB.Exec(
				`INSERT INTO sync_hints (sync_job_id, film_time_ms, donor_shift_ms) VALUES (?, 10000, 9999)`,
				jobID); err != nil {
				t.Fatalf("insert hint: %v", err)
			}

			mx := &fakeMuxer{}
			w := newWorker(t, r, &fakeExecutor{report: stableReport()}, mx, &fakeRescanner{})
			processPass(t, w)

			if len(mx.jobs) != 0 {
				t.Fatalf("Mux calls = %d, want 0 for a hint on a manual row", len(mx.jobs))
			}
			rec := jobRec(t, r, jobID)
			if rec.Status != store.SyncJobReadyForReview {
				t.Fatalf("status = %q (%s), want ready_for_review", rec.Status, rec.ErrorMessage)
			}
			if rec.PublishRequestedAt != "" {
				t.Errorf("publish_requested_at = %q, want none (a hint is not a publish)", rec.PublishRequestedAt)
			}
		})
	}
}

// TestManualPublishMuxesWithReplaceAndCompletes: Publish is the admission. The
// worker muxes with replace and skips the separate-output resolution even
// though the settings ask for it, because a publish means "write this target".
func TestManualPublishMuxesWithReplaceAndCompletes(t *testing.T) {
	r := newRig(t)
	// Separate mode needs storage.paths.output_dir, which this rig does not
	// configure: a publish that consulted it would abort instead of completing.
	setMuxOptions(t, r.settings, settings.MuxOptions{
		OutputMode:  settings.MuxOutputSeparate,
		ProcessMode: settings.MuxProcessManual,
	})
	jobID := readyManualJob(t, r)
	if err := r.store.RequestSyncJobPublish(context.Background(), jobID); err != nil {
		t.Fatalf("RequestSyncJobPublish: %v", err)
	}

	mx := &fakeMuxer{result: mux.Result{OutputPath: r.target}}
	w := newWorker(t, r, &fakeExecutor{report: stableReport()}, mx, &fakeRescanner{})
	processPass(t, w)

	if len(mx.jobs) != 1 || mx.jobs[0].ID != jobID {
		t.Fatalf("Mux calls = %+v, want one mux of job %d", mx.jobs, jobID)
	}
	if got := mx.jobs[0].OutputMode; got != settings.MuxOutputReplace {
		t.Errorf("publish mux mode = %q, want replace", got)
	}
	if got := mx.jobs[0].OutputDir; got != "" {
		t.Errorf("publish mux output dir = %q, want empty (replace writes the target)", got)
	}
	rec := jobRec(t, r, jobID)
	if rec.Status != store.SyncJobCompleted {
		t.Fatalf("status = %q (%s), want completed", rec.Status, rec.ErrorMessage)
	}
	if rec.PublishRequestedAt != "" || rec.MuxRequestedAt != "" {
		t.Errorf("markers after completion = publish %q / mux %q, want both spent",
			rec.PublishRequestedAt, rec.MuxRequestedAt)
	}
}

// TestManualPublishFailureReturnsToReadyAndLeavesTarget: a publish that cannot
// complete goes back to ready_for_review with the error instead of ending
// terminal, and the target is untouched. Only a new Publish retries it.
func TestManualPublishFailureReturnsToReadyAndLeavesTarget(t *testing.T) {
	r := newRig(t)
	setManualMux(t, r)
	jobID := readyManualJob(t, r)
	if err := r.store.RequestSyncJobPublish(context.Background(), jobID); err != nil {
		t.Fatalf("RequestSyncJobPublish: %v", err)
	}
	before, err := os.ReadFile(r.target)
	if err != nil {
		t.Fatalf("read target: %v", err)
	}

	mx := &fakeMuxer{err: fmt.Errorf("%w: target is not a Matroska container", mux.ErrUnsupportedContainer)}
	w := newWorker(t, r, &fakeExecutor{report: stableReport()}, mx, &fakeRescanner{})
	processPass(t, w)

	if len(mx.jobs) != 1 {
		t.Fatalf("Mux calls = %d, want 1", len(mx.jobs))
	}
	rec := jobRec(t, r, jobID)
	if rec.Status != store.SyncJobReadyForReview {
		t.Fatalf("status = %q (%s), want ready_for_review after a failed publish", rec.Status, rec.ErrorMessage)
	}
	if !strings.Contains(rec.ErrorMessage, "not a Matroska container") {
		t.Errorf("error_message = %q, want the mux failure", rec.ErrorMessage)
	}
	if rec.PublishRequestedAt != "" || rec.MuxRequestedAt != "" {
		t.Errorf("markers after abort = publish %q / mux %q, want both cleared",
			rec.PublishRequestedAt, rec.MuxRequestedAt)
	}
	after, err := os.ReadFile(r.target)
	if err != nil {
		t.Fatalf("read target after the failed publish: %v", err)
	}
	if string(before) != string(after) {
		t.Errorf("target changed during a failed publish: %q -> %q", before, after)
	}

	// The cleared marker is the gate: the aborted row does not retry itself.
	processPass(t, w)
	if len(mx.jobs) != 1 {
		t.Errorf("Mux calls = %d after the abort, want no retry without a new Publish", len(mx.jobs))
	}
}

// TestPublishedJobNeverReturnsToReadyAfterFinishPanic pins the abort gate to
// "the mux returned success", not to the stage name. A panic after the publish
// is recovered and retagged "panic", so the old stage-string check re-opened
// the row and let a second Publish write the file again. The panic is injected
// at the first log line after Mux returns nil, the point where the finish
// path's own panic would surface with the file already written.
func TestPublishedJobNeverReturnsToReadyAfterFinishPanic(t *testing.T) {
	r := newRig(t)
	setManualMux(t, r)
	jobID := readyManualJob(t, r)
	if err := r.store.RequestSyncJobPublish(context.Background(), jobID); err != nil {
		t.Fatalf("RequestSyncJobPublish: %v", err)
	}

	mx := &fakeMuxer{result: mux.Result{OutputPath: r.target}}
	logf := func(format string, args ...any) {
		if strings.Contains(fmt.Sprintf(format, args...), "mux published") {
			panic("finish boom")
		}
	}
	w := newWorkerLogging(t, r, &fakeExecutor{report: stableReport()}, mx, &fakeRescanner{}, logf)
	processPass(t, w)

	if len(mx.jobs) != 1 {
		t.Fatalf("Mux calls = %d, want the publish to run once", len(mx.jobs))
	}
	rec := jobRec(t, r, jobID)
	// The design floor: the file is written, so ready_for_review — the only
	// state Publish admits — is forbidden. The terminal write was lost, so
	// completed is unreachable; failed is the state this design intends: the
	// row is terminal, dismissable and refuses another Publish.
	if rec.Status != store.SyncJobFailed {
		t.Fatalf("status = %q (%s), want failed: a published row must not be re-publishable",
			rec.Status, rec.ErrorMessage)
	}
	if rec.PublishRequestedAt != "" || rec.MuxRequestedAt != "" {
		t.Errorf("markers after the panic = publish %q / mux %q, want both cleared",
			rec.PublishRequestedAt, rec.MuxRequestedAt)
	}
	if err := r.store.RequestSyncJobPublish(context.Background(), jobID); err == nil {
		t.Errorf("a second Publish was accepted on a published job, want ErrSyncJobState")
	}
	processPass(t, w)
	if len(mx.jobs) != 1 {
		t.Errorf("Mux calls = %d after a second pass, want no second publish", len(mx.jobs))
	}
}

// TestManualPublishGateChangeHolds: the target stopped passing the gate while
// the job waited, so the publishing mux re-holds it before writing anything and
// clears the publish request. The operator gets the reason, not a failed job.
func TestManualPublishGateChangeHolds(t *testing.T) {
	r := newRig(t) // Automatic: the publishing mux is still the one that starts
	jobID := readyManualJob(t, r)
	requireTagFilter(t, r.settings, "[NotOnTheTarget]")
	if err := r.store.RequestSyncJobPublish(context.Background(), jobID); err != nil {
		t.Fatalf("RequestSyncJobPublish: %v", err)
	}

	mx := &fakeMuxer{}
	w := newWorker(t, r, &fakeExecutor{report: stableReport()}, mx, &fakeRescanner{})
	processPass(t, w)

	if len(mx.jobs) != 0 {
		t.Fatalf("Mux calls = %d, want 0 for a target that lost the gate", len(mx.jobs))
	}
	rec := jobRec(t, r, jobID)
	if rec.Status != store.SyncJobHeld || rec.HeldReason != store.HeldReasonWaitingForTags {
		t.Fatalf("job = %q (%s), want held/%s", rec.Status, rec.HeldReason, store.HeldReasonWaitingForTags)
	}
	if rec.PublishRequestedAt != "" || rec.MuxRequestedAt != "" {
		t.Errorf("markers after the hold = publish %q / mux %q, want both cleared",
			rec.PublishRequestedAt, rec.MuxRequestedAt)
	}
}

// group 6: a row left in muxing by a crash is not picked up by the drain, and
// a target-changed requeue returns to queued without being analysed or muxed
// again in the same pass.
func TestDrainLeavesMuxingRowsAndRequeuesOnce(t *testing.T) {
	t.Run("stale muxing row is skipped", func(t *testing.T) {
		r := newRig(t)
		jobID := r.newJob(t)
		parkForMux(t, r, jobID, stableReport())
		if ok, err := r.store.StartSyncJobMux(context.Background(), jobID, false); err != nil || !ok {
			t.Fatalf("StartSyncJobMux = %v/%v", ok, err)
		}

		ex := &fakeExecutor{report: stableReport()}
		mx := &fakeMuxer{}
		w := newWorker(t, r, ex, mx, &fakeRescanner{})
		processPass(t, w)

		if len(ex.calls) != 0 || len(mx.jobs) != 0 {
			t.Fatalf("work ran for a muxing row: executor %v, mux %d", ex.calls, len(mx.jobs))
		}
		if rec := jobRec(t, r, jobID); rec.Status != store.SyncJobMuxing {
			t.Fatalf("status = %q, want it left muxing", rec.Status)
		}
	})

	t.Run("target changed requeues once", func(t *testing.T) {
		r := newRig(t)
		requeuedID := r.newJob(t)
		laterID := r.newJob(t)

		ex := &fakeExecutor{report: stableReport()}
		mx := &scriptedMuxer{errs: map[int64]error{
			requeuedID: fmt.Errorf("%w: %s", mux.ErrTargetChanged, r.target),
		}}
		w := newWorker(t, r, ex, mx, &fakeRescanner{})
		w.drain(context.Background())

		var analyses int
		for _, id := range ex.calls {
			if id == requeuedID {
				analyses++
			}
		}
		if analyses != 1 {
			t.Fatalf("requeued job analysed %d times in one pass, want 1", analyses)
		}
		if got := mx.count(requeuedID); got != 1 {
			t.Fatalf("requeued job muxed %d times in one pass, want 1", got)
		}
		if rec := jobRec(t, r, requeuedID); rec.Status != store.SyncJobQueued {
			t.Fatalf("requeued status = %q, want queued", rec.Status)
		}
		if rec := jobRec(t, r, laterID); rec.Status != store.SyncJobCompleted {
			t.Fatalf("job behind the requeue = %q, want completed", rec.Status)
		}
	})
}
