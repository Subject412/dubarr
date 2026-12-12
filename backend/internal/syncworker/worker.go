// Package syncworker is the M5-3 background consumer for sync jobs: one drain
// goroutine runs a job in two steps. Analysis claims a queued row, calls
// [syncjob.Service.Execute] (M4-6), decides the worker's own tempo/piecewise
// correction, records the report and parks the row at ready_for_review. The
// mux step claims that parked row, re-checks its target and gate, re-stages
// the vault track (Copy-on-Work), rebuilds the plan from the persisted report,
// muxes, and notifies Radarr/Sonarr (internal/arrrescan, M5-4).
//
// The pause between the two steps is the Mux Queue's Manual mode (the shipped
// default): a queued row waits for the operator's Start before its analysis, and
// a parked row starts its mux when the operator requests it (mux_requested_at)
// or when mux.options.process_mode is automatic. A crash between the steps loses
// only the work directory, never the report.
//
// The worker never analyses, muxes or rescans itself. It sequences the
// existing seams: [syncjob.Service.Execute] writes the DriftReport, internal/mux
// publishes a muxable verdict into the target, and internal/arrrescan notifies
// Radarr/Sonarr best-effort.
//
// Failure policy:
//
//   - Execute failure, a mux failure, or a non-muxable verdict with nothing to
//     review (no checkpoint offset, or a rejected piecewise plan): the job is
//     marked failed with a bounded, redacted excerpt of the reason — the stage
//     prefix plus the meaningful tail of the tool output — staging under
//     {WORK_DIR}/jobs/{id}/ is removed and no mux is attempted.
//   - A non-muxable verdict with at least one checkpoint offset (drifting,
//     unreliable, out_of_range) parks at needs_review instead, where a hint
//     seeds the next analysis and the engine still owns the published offset
//     (ADR-0030).
//   - A mux refusal is terminal, never retried: [mux.ErrUnsupportedContainer]
//     (a target or destination that is not Matroska) and the other mux
//     sentinels surface unchanged from Mux, so the job is marked failed once
//     with the sentinel's own message and no second attempt is made.
//   - A target the media manager replaced mid-mux ([mux.ErrTargetChanged],
//     ADR-0018) is not a failure: nothing was published, so the job returns to
//     queued with one log line and is skipped for the rest of that pass. The
//     drain keeps running the jobs behind it and ends only when no queued job
//     is left unvisited; a later pass picks the requeued row up against the new
//     file. Attempt caps and backoff are a later unit.
//   - A rescan failure is logged and never changes a good mux result
//     (M5-4 contract: best-effort, non-fatal).
//   - Staging is removed once the worker is done with the job, on success, on
//     failure and when the job parks for review (issue #23): the mux step
//     stages the vault track again rather than depending on a directory that
//     may not survive a restart. Directories left by an interrupted run are
//     reaped when the worker starts.
//
// A panic in any seam is recovered and recorded as the job's failure so one
// bad job cannot kill the drain loop.
package syncworker

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Subject412/dubarr/backend/internal/analyze"
	"github.com/Subject412/dubarr/backend/internal/arrrescan"
	"github.com/Subject412/dubarr/backend/internal/gate"
	"github.com/Subject412/dubarr/backend/internal/logs"
	"github.com/Subject412/dubarr/backend/internal/mux"
	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
	"github.com/Subject412/dubarr/backend/internal/transcode"
	"github.com/Subject412/dubarr/backend/internal/workdir"
)

// DefaultInterval is the idle poll cadence between queue passes.
const DefaultInterval = 2 * time.Second

// Typed constructor failures. A missing seam is a composition-root bug, so New
// fails closed instead of silently skipping a stage.
var (
	ErrNoWorkDir   = errors.New("syncworker: work directory is not configured")
	ErrNoStore     = errors.New("syncworker: job store is required")
	ErrNoExecutor  = errors.New("syncworker: sync job executor is required")
	ErrNoMuxer     = errors.New("syncworker: muxer is required")
	ErrNoRescanner = errors.New("syncworker: arr rescanner is required")
	// ErrUnmuxableVerdict reports a report the sync analysis itself rejected
	// (drifting, unreliable, out_of_range). Mux is never attempted.
	ErrUnmuxableVerdict = errors.New("syncworker: sync report is not muxable")
	// ErrEncoderUnavailable reports that an enabled Transcode Rule needs an
	// ffmpeg encoder this host does not provide (ADR-0010). The job fails
	// before any analysis, staging or mux work starts.
	ErrEncoderUnavailable = errors.New("syncworker: required audio encoder is unavailable")
	// ErrRateUnconfirmed reports a frame-rate difference the engine suspects
	// but cannot confirm: the measured tempo disagrees with the container's
	// frame-rate ratio, the factor is outside the single encoder's range, or
	// the trusted line does not hold within the inlier band. It is terminal,
	// not reviewable — a hint cannot remove a clock difference, and publishing
	// the median of a ramped checkpoint set is the bug #312 fixes.
	ErrRateUnconfirmed = errors.New("syncworker: rate difference could not be confirmed")
	// errRequeued is an internal signal, never surfaced to a caller: the job
	// was put back on the queue (a target that changed mid-mux, ADR-0018)
	// instead of failing. The drain pass records the id as visited and moves on
	// to the next queued job rather than re-running the same row.
	errRequeued = errors.New("syncworker: job requeued")
)

// Executor is the M4-6 analysis seam. *syncjob.Service satisfies it.
type Executor interface {
	// Execute runs the analysis and writes nothing: source is the mode it
	// actually used (windows, or full after a fallback) and fallback is why a
	// windowed request did not run as windows. The worker records all three
	// when it parks the job.
	Execute(ctx context.Context, jobID int64) (report analyze.Report, source, fallback string, err error)
}

// Muxer is the M5-1 muxing seam. *mux.Muxer satisfies it.
type Muxer interface {
	Mux(ctx context.Context, job mux.Job) (mux.Result, error)
	// FilmDurationMS reports the picture's length in path, in milliseconds,
	// using ADR-0027's clock: the first video stream's own duration, then its
	// packet span, then the container. 0 with a nil error means the file
	// states no length, which disables the trim for that job rather than
	// failing it.
	FilmDurationMS(ctx context.Context, path string) (int64, error)
	// VideoFrameRate reports the first video stream's frame rate, preferring
	// avg_frame_rate over r_frame_rate. 0 with a nil error means no video
	// stream or no stated rate, which skips the rate cross-check (#312).
	VideoFrameRate(ctx context.Context, path string) (float64, error)
}

// Rescanner is the M5-4 rescan seam. *arrrescan.Rescanner satisfies it.
type Rescanner interface {
	RescanAfterMux(ctx context.Context, row arrrescan.LibraryCacheRow) error
}

// Transcoder is the ADR-0010 opt-in audio encode seam. *transcode.Transcoder
// satisfies it; tests inject a fake to assert the plan and the failure paths.
type Transcoder interface {
	// EncoderAvailable is the pre-job check: a missing libopus must surface
	// as ErrEncoderUnavailable before any work happens. A drift correction's
	// encoder is checked after Execute instead, because its factor does not
	// exist before the report does; that check still precedes the encode.
	EncoderAvailable(ctx context.Context, encoder string) (bool, string)
	// Transcode performs one ffmpeg pass on the copy in the temp folder and
	// verifies the result.
	Transcode(ctx context.Context, req transcode.Request) (transcode.Result, error)
	// TrimCopy cuts the staged dub copy losslessly before the mux (the
	// no-rule path, ADR-0027). TrimResult.Trimmed false means the dub
	// already fits and the input is returned untouched.
	TrimCopy(ctx context.Context, req transcode.TrimRequest) (transcode.TrimResult, error)
}

// Previewer is the disposable sync-bench sample cache (ADR-0030). It is the
// slice of *preview.Manager the worker drives; nil disables both hooks.
// Ensure is asynchronous by contract, so parking never waits for a transcode,
// and Delete is idempotent, so a missed delete is caught by the sweep.
type Previewer interface {
	Ensure(ctx context.Context, jobID int64)
	Delete(jobID int64) error
}

// Dependencies configure a Worker.
type Dependencies struct {
	// Store persists sync job state and reads the vault/library rows. Required.
	Store *store.Store
	// Settings supplies storage.paths, target.tag_filter, mux.options and
	// security.options. Optional: without it the gate is non-enforcing and the
	// mux runs in replace mode.
	Settings *settings.Store
	// Executor runs the M4-6 analysis. Required.
	Executor Executor
	// Muxer publishes a successful analysis. Required.
	Muxer Muxer
	// Rescanner notifies the arr instance after a publish. Required.
	Rescanner Rescanner
	// Transcoder applies opt-in Transcode Rules (ADR-0010). Optional: nil
	// builds the ffmpeg-backed transcoder, so the composition root needs no
	// extra wiring and a host without ffmpeg fails only the affected job.
	Transcoder Transcoder
	// Previewer generates a job's disposable bench samples when it parks for
	// review and drops them once it leaves. Optional: nil disables both hooks.
	Previewer Previewer
	// WorkDir is storage.paths.work_dir (the temp folder root). Required.
	WorkDir string
	// Interval is the idle cadence; 0 selects DefaultInterval.
	Interval time.Duration
	// Logf receives worker decisions at info: job claimed, mux published.
	// Nil uses log.Printf.
	Logf func(format string, args ...any)
	// Errorf receives a job failure at error, with the job id and the stage it
	// failed at. Nil falls back to Logf so a bare worker still reports it.
	Errorf func(format string, args ...any)
}

// Worker consumes queued sync jobs serially.
type Worker struct {
	store      *store.Store
	settings   *settings.Store
	executor   Executor
	muxer      Muxer
	rescanner  Rescanner
	transcoder Transcoder
	previewer  Previewer
	workDir    string
	interval   time.Duration
	logf       func(string, ...any)
	errorf     func(string, ...any)

	mu      sync.Mutex
	started bool
	stopped bool
	cancel  context.CancelFunc
	wg      sync.WaitGroup
}

// New validates deps and builds a Worker.
func New(deps Dependencies) (*Worker, error) {
	if strings.TrimSpace(deps.WorkDir) == "" {
		return nil, ErrNoWorkDir
	}
	if deps.Store == nil || deps.Store.DB == nil {
		return nil, ErrNoStore
	}
	if deps.Executor == nil {
		return nil, ErrNoExecutor
	}
	if deps.Muxer == nil {
		return nil, ErrNoMuxer
	}
	if deps.Rescanner == nil {
		return nil, ErrNoRescanner
	}
	if deps.Interval < 0 {
		return nil, fmt.Errorf("syncworker: interval must not be negative, got %v", deps.Interval)
	}
	interval := deps.Interval
	if interval == 0 {
		interval = DefaultInterval
	}
	logf := deps.Logf
	if logf == nil {
		logf = log.Printf
	}
	errorf := deps.Errorf
	if errorf == nil {
		errorf = logf
	}
	transcoder := deps.Transcoder
	if transcoder == nil {
		transcoder = transcode.New(transcode.Dependencies{})
	}
	return &Worker{
		store:      deps.Store,
		settings:   deps.Settings,
		executor:   deps.Executor,
		muxer:      deps.Muxer,
		rescanner:  deps.Rescanner,
		transcoder: transcoder,
		previewer:  deps.Previewer,
		workDir:    deps.WorkDir,
		interval:   interval,
		logf:       logf,
		errorf:     errorf,
	}, nil
}

// Start launches the drain loop. Start is idempotent and a no-op after Stop.
//
// Before draining, Start reaps every {WORK_DIR}/jobs/{id}/ directory left over
// from a previous run (issue #23): staging only has meaning for the job that
// created it, so anything already on disk at boot belongs to a crashed or
// killed run.
func (w *Worker) Start(ctx context.Context) {
	w.mu.Lock()
	if w.started || w.stopped {
		w.mu.Unlock()
		return
	}
	w.started = true
	ctx, cancel := context.WithCancel(ctx)
	w.cancel = cancel
	w.mu.Unlock()

	w.reapStale(time.Now())

	w.mu.Lock()
	w.wg.Add(1)
	w.mu.Unlock()

	go func() {
		defer w.wg.Done()
		w.runLoop(ctx)
	}()
}

// reapStale removes sync staging directories older than boot. Failures are
// logged: a leftover directory must never keep the worker from draining.
func (w *Worker) reapStale(boot time.Time) {
	stager, err := workdir.New(w.workDir, w.store, w.settings)
	if err != nil {
		w.logf("syncworker: startup reap skipped: %v", err)
		return
	}
	if err := stager.ReapStale(boot); err != nil {
		w.logf("syncworker: startup reap: %v", err)
	}
}

// Stop cancels the loop and waits for the in-flight job to finish. Stop is
// permanent; Start afterwards is a no-op.
func (w *Worker) Stop() {
	w.mu.Lock()
	w.stopped = true
	cancel := w.cancel
	w.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	w.wg.Wait()
}

// Interval reports the effective idle cadence.
func (w *Worker) Interval() time.Duration { return w.interval }

func (w *Worker) runLoop(ctx context.Context) {
	// Drain once immediately so a job queued before Start is not delayed.
	w.drain(ctx)

	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.drain(ctx)
		}
	}
}

// drain processes queued jobs back-to-back until the queue is empty or the
// context is cancelled. A job failure is recorded on the row and never stops
// the loop. A job that went back on the queue (a target that changed mid-mux)
// keeps its low id, so the pass remembers every id it visited and excludes
// them from the next selection: the requeued row cannot be picked up again in
// the same pass, and the jobs behind it still run instead of starving until a
// whole interval has passed.
func (w *Worker) drain(ctx context.Context) {
	visited := make(map[unitKey]bool)
	for {
		if ctx.Err() != nil {
			return
		}
		processed, err := w.processOnce(ctx, visited)
		if err != nil {
			w.logf("syncworker: pass: %v", err)
			return
		}
		if !processed {
			return
		}
	}
}

// ProcessOnce picks and processes at most one queued job (lowest id first).
// processed is false when the queue is empty. A job-level failure is recorded
// on the row and reported as processed with a nil error; only store failures
// while recording the outcome are returned. A job returned to the queue (a
// target that changed mid-mux) is handled — requeued and logged once — and
// still reported as processed, because this call did run a job; a one-shot
// caller simply finds the row queued again.
func (w *Worker) ProcessOnce(ctx context.Context) (processed bool, err error) {
	return w.processOnce(ctx, nil)
}

// unitKind is the one step a worker pass performs for a job: its analysis, or
// the mux of a report the analysis already parked.
type unitKind int

const (
	unitAnalyze unitKind = iota
	unitMux
)

// unitKey is one step of one job: a pass may analyse a row and then mux it, so
// the exclusion is per step, not per id.
type unitKey struct {
	id   int64
	kind unitKind
}

// processOnce is ProcessOnce restricted to the jobs a drain pass has not
// handled yet: every step it handles is recorded in visited (nil outside a
// pass), so a row that returns to a selectable state with the same low id is
// not selected twice for that step. The analysis of a row and its later mux
// are different steps, so parking does not hide the row from the same pass.
//
// The order is the plan's: a requested mux first (the operator clicked),
// then the lowest-id queued analysis, then - in Automatic mode only - the
// oldest job parked at ready_for_review.
func (w *Worker) processOnce(ctx context.Context, visited map[unitKey]bool) (bool, error) {
	if ctx.Err() != nil {
		return false, nil
	}
	id, kind, muxRequested, ok, err := w.nextUnit(ctx, visited)
	if err != nil {
		return false, err
	}
	if !ok {
		return false, nil
	}
	if visited != nil {
		visited[unitKey{id: id, kind: kind}] = true
	}
	if kind == unitAnalyze {
		w.logf("syncworker: job %d claimed", id)
	}
	// Issue #23: whatever happens to the job, its staging directory is
	// removed once the worker is done with it - completed (after mux), failed,
	// parked for review, or requeued (a changed target; the next attempt
	// re-stages from scratch).
	defer w.cleanup(id)

	// A panic in any stage must fail only this job. published is an out-param
	// because a panic unwinds past muxJob's return: it must still tell this
	// recovered path whether the mux already wrote the file.
	var jobErr error
	published := false
	func() {
		defer func() {
			if r := recover(); r != nil {
				jobErr = atStage("panic", fmt.Errorf("syncworker: job %d panic: %v", id, r))
			}
		}()
		if kind == unitMux {
			jobErr = w.muxJob(ctx, id, muxRequested, &published)
		} else {
			jobErr = w.processJob(ctx, id)
		}
	}()

	if jobErr != nil {
		// The job was put back on the queue, not failed: its status and its one
		// log line are already written, so this pass moves on to the next
		// queued job instead of re-running the same row (ADR-0018).
		if errors.Is(jobErr, errRequeued) {
			// Both steps are spent for this pass: the row is queued again, and
			// selecting it for analysis would re-run the job this drain just
			// muxed, even when that mux followed a park from an earlier pass
			// (only the mux step was marked visited above).
			if visited != nil {
				visited[unitKey{id: id, kind: unitAnalyze}] = true
				visited[unitKey{id: id, kind: unitMux}] = true
			}
			return true, nil
		}
		// A manual publish that never published returns to ready_for_review
		// with the error, so the operator can fix the cause and Publish again.
		// The guard (still muxing with publish_requested_at set) keeps a
		// queue-origin mux on the terminal FailSyncJob path. published is the
		// only admission: once the mux returned success the file is written,
		// and a later failure — including a panic, which climbs out of the
		// finish path retagged "panic" rather than "finish" — must never make
		// the row publishable a second time.
		if kind == unitMux && !published {
			aborted, aerr := w.store.AbortPublish(context.WithoutCancel(ctx), id, errorSummary(jobErr))
			if aerr != nil {
				return true, aerr
			}
			if aborted {
				w.logf("syncworker: job %d publish failed; returned to ready: %v", id, jobErr)
				return true, nil
			}
		}
		w.errorf("syncworker: job %d failed at %s: %v", id, failureStage(jobErr), jobErr)
		// The guarded move is refused once the row has already left the claimed
		// states (a requeue, or a failure recorded elsewhere); that is not an
		// error this pass can fix.
		if _, ferr := w.store.FailSyncJob(context.WithoutCancel(ctx), id, errorSummary(jobErr)); ferr != nil {
			return true, ferr
		}
	}
	return true, nil
}

// nextUnit picks the one job a pass runs next, in the drain order: a mux a
// marker or hint admitted, then the lowest-id startable queued analysis, then
// (Automatic only) the oldest parked job. In Manual a queued row is work only
// when the operator (or a hint) requested the run. muxRequested reports whether
// the selected row carried the operator's request marker, so the start can
// require the marker that selection relied on.
func (w *Worker) nextUnit(ctx context.Context, visited map[unitKey]bool) (id int64, kind unitKind, muxRequested, ok bool, err error) {
	automatic := w.automaticMux(ctx)
	if id, requested, ok, err := w.nextReadyForMux(ctx, false, visited); err != nil {
		return 0, unitAnalyze, false, false, err
	} else if ok {
		return id, unitMux, requested, true, nil
	}
	if id, ok, err := w.nextQueued(ctx, visited, automatic); err != nil {
		return 0, unitAnalyze, false, false, err
	} else if ok {
		return id, unitAnalyze, false, true, nil
	}
	if automatic {
		if id, _, ok, err := w.nextReadyForMux(ctx, true, visited); err != nil {
			return 0, unitAnalyze, false, false, err
		} else if ok {
			return id, unitMux, false, true, nil
		}
	}
	return 0, unitAnalyze, false, false, nil
}

// processJob runs the analysis step for one queued job: claim, gate, plan,
// Execute, then the worker's own correction and muxability decision. It parks
// the row at ready_for_review; the mux is a separate unit (muxJob), so a
// restart between the two loses only the work directory, never the report.
// The report and the park are one transaction, so a crash cannot leave a valid
// report on an analyzing row that nothing reclaims. A failure after the report
// exists takes the same transaction with the fail (failAnalyzedJob), so the
// failed row keeps its offset/verdict/precision instead of only the error.
// The claim is the first persisted move, so every later error in this job is
// an analyzing -> failed transition the table admits.
func (w *Worker) processJob(ctx context.Context, id int64) error {
	rec, ok, err := w.store.SyncJobByID(ctx, id)
	if err != nil {
		return atStage("load", err)
	}
	if !ok {
		return atStage("load", fmt.Errorf("syncworker: job %d not found", id))
	}

	// Claim-time re-check (#48): the selection (nextQueued) and this load are not
	// one transaction, and a held row is only ever promoted by a projection that
	// ran on some earlier snapshot. Before spending an analysis on it, claim the
	// row and prove its target still passes the gate; a job that turned
	// ineligible under us goes back to held instead of muxing into a file the
	// upstream pipeline may still replace. A forced job is never re-held — the
	// operator's override is persisted on the row and outranks the gate.
	if rec.Status != store.SyncJobQueued {
		w.logf("syncworker: debug: job %d is %q, skipping", id, rec.Status)
		return nil
	}
	// The claim must re-prove the admission the selection relied on, in the
	// same UPDATE: in Manual the marker or a hint (ADR-0030), in Automatic also
	// an ungated row, never a start-gated one.
	claimed, err := w.store.ClaimSyncJob(ctx, id, w.automaticMux(ctx))
	if err != nil {
		return atStage("claim", err)
	}
	if !claimed {
		// The row left queued between the selection and the claim (a cancel, or
		// another claim). Nothing is ours to run.
		w.logf("syncworker: job %d left the queue before its claim", id)
		return nil
	}
	reason, err := w.reholdReason(ctx, rec)
	if err != nil {
		return atStage("gate", err)
	}
	if reason != "" {
		held, err := w.store.HoldSyncJob(ctx, id, reason)
		if err != nil {
			return atStage("hold", err)
		}
		if held {
			w.logf("syncworker: job %d re-held (%s): its target is no longer eligible", id, reason)
		}
		return nil
	}

	// ADR-0010: Transcode Rules are matched against PRE-TEMPO vault-track
	// metadata and the required encoder is verified BEFORE the job does any
	// work, so a missing libopus fails with a clear error instead of midway
	// through an encode (Q19).
	plan, track, err := w.transcodePlan(ctx, rec)
	if err != nil {
		return atStage("plan", err)
	}
	if err := w.checkRuleEncoder(ctx, rec, plan); err != nil {
		return err
	}

	report, source, fallback, err := w.executor.Execute(ctx, id)
	if err != nil {
		return atStage("analyze", err)
	}
	applied, _, segments, err := w.applyReportPlan(ctx, rec, track, plan, report)
	if err != nil {
		// The report exists, so the failure keeps it: an encoder the correction
		// needs must not erase the offset/verdict/precision the pass produced.
		return w.failAnalyzedJob(ctx, id, applied, source, fallback, segments, err)
	}
	report = applied
	if !muxableReport(report) {
		if reviewableReport(report) {
			return w.parkForHand(ctx, id, report, source, fallback, segments)
		}
		return w.failAnalyzedJob(ctx, id, report, source, fallback, segments, unmuxableFailure(report))
	}

	offset := appliedOffset(report, segments)
	parked, err := w.store.RecordSyncJobReportAndPark(ctx, id, string(report.SyncMethod), offset, report.ConfidenceScore(), report,
		"", source, fallback)
	if err != nil {
		return atStage("record", err)
	}
	if !parked {
		return atStage("park", fmt.Errorf("syncworker: job %d is no longer analyzing", id))
	}
	w.recordSpeed(ctx, id, report)
	w.logf("syncworker: job %d analysis recorded; waiting for its mux (ready_for_review)", id)
	return nil
}

// failAnalyzedJob records the report an analysis pass already produced and
// fails the job in one transaction, so a failure after the report exists (an
// unmuxable verdict, an encoder the correction needs) still leaves the offset,
// verdict and precision on the row instead of only the error. It returns err
// unchanged so the failure line keeps the stage and sentence it always had; a
// row that already left analyzing is left untouched.
func (w *Worker) failAnalyzedJob(ctx context.Context, id int64, report analyze.Report, source, fallback string, segments []transcode.Segment, err error) error {
	offset := appliedOffset(report, segments)
	if _, ferr := w.store.RecordSyncJobReportAndFail(context.WithoutCancel(ctx), id,
		string(report.SyncMethod), offset, report.ConfidenceScore(), report, errorSummary(err), source, fallback); ferr != nil {
		w.errorf("syncworker: job %d report+failed not recorded: %v", id, ferr)
	} else {
		w.recordSpeed(context.WithoutCancel(ctx), id, report)
	}
	return err
}

// parkForHand records the report an analysis pass produced and moves
// analyzing -> needs_review in one transaction (ADR-0030). It is the review
// pause, not a failure: error_message stays NULL because the report's verdict
// and review_reason are the reason, and the operator's next act is a hint. A
// row that already left analyzing is left untouched, exactly as the fail path
// treats it.
func (w *Worker) parkForHand(ctx context.Context, id int64, report analyze.Report, source, fallback string, segments []transcode.Segment) error {
	offset := appliedOffset(report, segments)
	parked, err := w.store.RecordSyncJobReportAndNeedsReview(context.WithoutCancel(ctx), id,
		string(report.SyncMethod), offset, report.ConfidenceScore(), report, source, fallback)
	if err != nil {
		return atStage("record", err)
	}
	if !parked {
		return atStage("park", fmt.Errorf("syncworker: job %d is no longer analyzing", id))
	}
	w.recordSpeed(ctx, id, report)
	w.logf("syncworker: job %d analysis recorded; needs a hint (needs_review)", id)
	// The review row is what the samples are for, so generation starts now
	// (ADR-0030). Ensure is asynchronous; the analysis path never waits for a
	// transcode, and a failed generation leaves the numeric hint path intact.
	if w.previewer != nil {
		w.previewer.Ensure(context.WithoutCancel(ctx), id)
	}
	return nil
}

// applyReportPlan folds the worker's own correction decision into the report
// and the encode plan: a piecewise render, a tempo correction, or nothing.
// Both processJob and muxJob run it, so the plan a parked job finally executes
// is recomputed from the persisted report and the current settings, not carried
// across a restart in memory. The encoder checks that can only run once the
// report exists live here, and the report's Application names the encode that
// will actually run.
func (w *Worker) applyReportPlan(ctx context.Context, rec store.SyncJobRecord, track store.VaultTrackRecord, plan transcode.Plan, report analyze.Report) (analyze.Report, transcode.Plan, []transcode.Segment, error) {
	// #86: a clean frame-rate drift is corrected by this worker, folded into the
	// one encode the plan already describes (a matched rule's, or a tempo-only
	// FLAC one). The decision is taken before the muxability gate because the
	// gate must see whether the drift was actually compensated — and only the
	// worker knows whether an encode path exists; analyze never sets
	// TempoApplied itself.
	//
	// #84 sits first and is mutually exclusive with it by construction: a
	// piecewise render requires an accepted segmentation, the tempo path requires
	// a drifting verdict, and analyze never emits both for the same report. If
	// they ever did, the cut wins and Application records only that.
	//
	// A *rejected* segmentation is never guessed at (D5): no cut, no tempo — a
	// drift that came from a re-cut is not a frame-rate drift — just the dominant
	// single offset, with report.review_reason surfaced on the failure below.
	var segments []transcode.Segment
	switch {
	case piecewiseRender(report):
		segments = toTranscodeSegments(report.Piecewise.Segments)
		// A cut track is always an encode: the matched rule's codec when there
		// is one, FLAC otherwise. Lossless, because the operator switched this
		// on for timing, not to spend quality (ADR-0010's boundary).
		if !plan.Encode() {
			plan = transcode.Plan{RuleIndex: transcode.NoRule, Codec: transcode.CodecFLAC}
			// The rule path's encoder check ran before Execute. This one could
			// not: the FLAC plan did not exist until the report did.
			if available, detail := w.transcoder.EncoderAvailable(ctx, plan.Encoder()); !available {
				return report, plan, segments, atStage("encoder", fmt.Errorf("%w: piecewise render needs %s for audio track %d: %s",
					ErrEncoderUnavailable, plan.Encoder(), rec.TargetTrackID, detail))
			}
		}
		// #129: a dub shorter than the film leaves the film's end silent, and
		// the render pads that tail (see analyze.Segment's tiling note). Say so
		// in milliseconds instead of letting a 20-minute dub under a 22-minute
		// film read as a clean success.
		//
		// The sign is the renderer's own convention, not a guess:
		// BuildSegmentedArgs trims a run at [StartSec - OffsetMS/1000,
		// EndSec - OffsetMS/1000) of the dub (backend/internal/transcode/
		// segments.go), so the source window is the film span moved back by the
		// offset and a film position t is dub position t - offset/1000. The
		// dub's last sample therefore sits at film time dubSec + offset/1000,
		// and the tail is what the last run's end leaves beyond it. Offsets are
		// per-segment, so it is the LAST run's offset that places the dub's end;
		// segment 0's offset belongs to a different part of the film.
		//
		// What this measures is the film's silent tail after the cut render: it
		// is NOT the residual drift (that is Fit) and NOT the mux offset (0 for
		// a tiled plan).
		var tailMS int64
		if track.DurationMS > 0 && len(report.Piecewise.Segments) > 0 {
			last := report.Piecewise.Segments[0]
			for _, seg := range report.Piecewise.Segments[1:] {
				if seg.EndSec > last.EndSec {
					last = seg
				}
			}
			dubSec := float64(track.DurationMS) / 1000
			tailSec := last.EndSec - (dubSec + last.OffsetMS/1000)
			tailMS = int64(math.Round(tailSec * 1000))
			// Under a second is padding noise and a negative tail means the
			// dub covers the film: neither is a finding, so the field stays
			// zero and omitempty drops the key.
			if tailMS < 1000 {
				tailMS = 0
			}
		}
		note := fmt.Sprintf("re-encoded (piecewise, %d segments)", len(segments))
		// #239: a cut does not cancel a drift inside a run. The global Fit is
		// not a residual on a cut timeline — fitLine medians pairwise slopes,
		// so pairs straddling a join dominate it — the run's own checkpoints
		// are. Record the worst one; do not fix it (ADR-0020: no stretch
		// inside the segmented render).
		if slope, seg, ok := analyze.ResidualDrift(report.Checkpoints, report.Piecewise, report.Thresholds); ok {
			note += fmt.Sprintf("; residual drift %.2f ms/s in segment %d", math.Abs(slope), seg+1)
		}
		report.Application = &analyze.Application{
			Mode:          "piecewise",
			Note:          note,
			SegmentCount:  len(segments),
			Segments:      report.Piecewise.Segments,
			TailSilenceMS: tailMS,
		}
	case piecewiseRejected(report):
		// Deliberately no cut and no tempo: appliedOffset uses the plan's
		// dominant single offset, and the gate refuses the job so the operator
		// sees report.review_reason (D5).
	case tempoEligible(report):
		// #312: the fit's factor is a measurement, not a licence to encode.
		// Cross-check it against the container's frame-rate ratio before
		// folding it into the plan; a disagreement is terminal.
		if err := w.confirmRate(ctx, rec, track, report.Fit); err != nil {
			return report, plan, segments, err
		}
		report.Fit.TempoApplied = true
		plan = plan.WithTempo(report.Fit.TempoFactor)
		if !plan.Encode() {
			// No rule matched, so there is no codec to fold the factor into:
			// materialise a lossless one. FLAC is the only lossless encoder
			// this build always carries, so a correction nobody configured
			// cannot cost the dub any quality.
			plan = transcode.Plan{RuleIndex: transcode.NoRule, Codec: transcode.CodecFLAC}.WithTempo(report.Fit.TempoFactor)
		}
		// The rule path's encoder check ran before Execute (ADR-0010). This one
		// cannot: the factor does not exist until the report does.
		if available, detail := w.transcoder.EncoderAvailable(ctx, plan.Encoder()); !available {
			return report, plan, segments, atStage("encoder", fmt.Errorf("%w: tempo %.4f needs %s for audio track %d: %s",
				ErrEncoderUnavailable, report.Fit.TempoFactor, plan.Encoder(), rec.TargetTrackID, detail))
		}
		// The note names the factor to five decimals: the factors this slice
		// produces are 5-decimal numbers (0.95904 for the 25.000 -> 23.976
		// drift), and %.4f would print 0.9590 — a different number from the
		// one the encode was given.
		report.Application = &analyze.Application{
			Mode: "re-encoded",
			Note: fmt.Sprintf("re-encoded (tempo %.5f)", report.Fit.TempoFactor),
		}
	}
	// #312: a rate the engine suspected but could not confirm never reaches
	// the mux. The refusal comes after the switch so a real cut keeps its
	// piecewise handling, and it is terminal: no constant offset is published.
	if unconfirmedRate(report) {
		return report, plan, segments, w.rateUnconfirmedFailure(ctx, rec, track, report)
	}
	return report, plan, segments, nil
}

// The relative bands the rate cross-check uses. They are deliberately tighter
// than the 0.5 % drift a listener can hear: inside 0.2 % the measured factor is
// the same standard ratio with noise on it, so the container value is the more
// exact one; past 0.5 % the two sources are describing different rates and one
// of them is wrong.
const (
	rateSnapTolerance         = 0.002
	rateDisagreementTolerance = 0.005
)

// confirmRate cross-checks a fit's tempo factor against the target's container
// frame rate relative to the donor's and rewrites the fit with the value the
// encode will actually use (#312). A tempo factor is a measurement, so it must
// survive an independent source before it authorises an encode:
//
//   - within 0.2 % of targetFPS/donorFPS, snap to that exact ratio;
//   - between 0.2 % and 0.5 %, keep the measured factor;
//   - beyond 0.5 %, return ErrRateUnconfirmed naming both.
//
// A missing rate on either side skips the cross-check: the measured factor
// stands, and [speedModeFor] recognises the standard PAL ratios from the factor
// alone. The rewritten SlopeMSPerSec is (1-final)*1000, so the report continues
// to describe the correction the encode applied.
func (w *Worker) confirmRate(ctx context.Context, rec store.SyncJobRecord, track store.VaultTrackRecord, fit *analyze.LineFit) error {
	measured := fit.TempoFactor
	final := measured
	donorFPS := track.SourceFPS
	targetFPS := float64(0)

	if path, err := w.targetVideoPath(ctx, rec); err != nil {
		return err
	} else if path != "" {
		if fps, ferr := w.muxer.VideoFrameRate(ctx, path); ferr != nil {
			w.logf("syncworker: job %d frame-rate probe failed (%v); using the measured tempo %.5f", rec.ID, ferr, measured)
		} else {
			targetFPS = fps
		}
	}

	if targetFPS > 0 && donorFPS > 0 {
		container := targetFPS / donorFPS
		rel := math.Abs(measured-container) / container
		switch {
		case rel > rateDisagreementTolerance:
			return fmt.Errorf("%w: measured %.5f (%.2f ms/s) disagrees with the container ratio %.5f (target %.3f fps / donor %.3f fps) by %.2f%%; refusing to correct",
				ErrRateUnconfirmed, measured, fit.SlopeMSPerSec, container, targetFPS, donorFPS, rel*100)
		case rel <= rateSnapTolerance:
			final = container
		}
	} else {
		// Diagnostic only: with either side unknown there is no container ratio
		// to check against, so the measured factor stands. A legacy vault row
		// (source_fps = 0, written before ingest carried the donor rate) takes
		// exactly this path.
		w.logf("syncworker: job %d frame-rate cross-check skipped (target %.3f fps, donor %.3f fps); using the measured tempo %.5f",
			rec.ID, targetFPS, donorFPS, measured)
	}

	if err := transcode.ValidateTempo(final); err != nil {
		return fmt.Errorf("%w: tempo %.5f is outside the single encoder's 0.5..2.0 range",
			ErrRateUnconfirmed, final)
	}

	fit.TempoFactor = final
	fit.SlopeMSPerSec = (1 - final) * 1000
	fit.SpeedMode = speedModeFor(donorFPS, targetFPS, final)
	return nil
}

// speedModeFor names how a confirmed factor was applied. The PAL 25 -> 23.976
// (or 24) transfer is the one case where the pitch moved with the rate, so it
// is restored rather than preserved; every other correction keeps the pitch.
// When either rate is unknown the standard PAL factors are recognised within
// 0.2 %.
func speedModeFor(donorFPS, targetFPS, factor float64) string {
	const tolerance = 0.001
	near := func(a, b float64) bool { return math.Abs(a-b) <= tolerance*b }
	if donorFPS > 0 && targetFPS > 0 {
		if near(donorFPS, 25) && (near(targetFPS, 24000.0/1001.0) || near(targetFPS, 24)) {
			return store.SpeedModePALPitchRestore
		}
		return store.SpeedModePreservePitch
	}
	for _, pal := range []float64{0.95904, 0.96} {
		if math.Abs(factor-pal) <= rateSnapTolerance*pal {
			return store.SpeedModePALPitchRestore
		}
	}
	return store.SpeedModePreservePitch
}

// targetVideoPath resolves the job's live target: the recorded path, else the
// library-cache row the job was created against. Empty means the probe is
// skipped, never a failure.
func (w *Worker) targetVideoPath(ctx context.Context, rec store.SyncJobRecord) (string, error) {
	if path := strings.TrimSpace(rec.TargetVideoPath); path != "" {
		return path, nil
	}
	if rec.TargetLibraryCacheID <= 0 {
		return "", nil
	}
	lib, ok, err := w.store.LibraryCacheJobTargetByID(ctx, rec.TargetLibraryCacheID)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", nil
	}
	return strings.TrimSpace(lib.TargetFilePath), nil
}

// rateUnconfirmedFailure is the terminal error for a report whose rate the
// engine could not confirm. A factor the encoder's range refuses is named as
// such; otherwise the trusted line, the factor it implies and the residual it
// leaves are the reason, with the container cross-check when both rates are
// known. It always wraps ErrRateUnconfirmed.
func (w *Worker) rateUnconfirmedFailure(ctx context.Context, rec store.SyncJobRecord, track store.VaultTrackRecord, report analyze.Report) error {
	fit := report.Fit
	if fit == nil {
		return ErrRateUnconfirmed
	}
	factor := fit.TempoFactor
	if factor == 0 && fit.SlopeMSPerSec != 0 {
		factor = 1 - fit.SlopeMSPerSec/1000
	}
	if factor != 0 && transcode.ValidateTempo(factor) != nil {
		return fmt.Errorf("%w: tempo %.5f is outside the single encoder's 0.5..2.0 range",
			ErrRateUnconfirmed, factor)
	}

	detail := fmt.Sprintf("measured %.2f ms/s (tempo %.5f) does not hold within %.0f ms (max residual %.0f ms)",
		fit.SlopeMSPerSec, factor, analyze.DriftInlierResidualMS, fit.MaxResidualMS)
	if targetFPS, donorFPS := w.rateEvidence(ctx, rec, track); targetFPS > 0 && donorFPS > 0 {
		detail += fmt.Sprintf("; container ratio %.5f (target %.3f fps / donor %.3f fps)",
			targetFPS/donorFPS, targetFPS, donorFPS)
	}
	return fmt.Errorf("%w: %s; refusing to publish a constant offset", ErrRateUnconfirmed, detail)
}

// rateEvidence probes the target's frame rate and reads the donor's, for the
// refusal message only. Any failure yields 0s and the message omits the
// cross-check: the refusal already stands on the fit alone.
func (w *Worker) rateEvidence(ctx context.Context, rec store.SyncJobRecord, track store.VaultTrackRecord) (targetFPS, donorFPS float64) {
	path, err := w.targetVideoPath(ctx, rec)
	if err != nil || path == "" {
		return 0, track.SourceFPS
	}
	if fps, ferr := w.muxer.VideoFrameRate(ctx, path); ferr == nil {
		targetFPS = fps
	}
	return targetFPS, track.SourceFPS
}

// muxJob runs the mux step for one job parked at ready_for_review: claim it,
// re-check the target and gate it was parked against, copy the vault track
// again (Copy-on-Work), rebuild the encode plan from the persisted report and
// the current settings, mux, rescan and complete.
//
// Every input is re-read here rather than carried from the analysis pass: the
// row may have waited across a restart, and the analysis staging is removed
// when the job parks.
//
// published reports whether the mux returned success and therefore wrote the
// file. It is set before finish runs, so the caller's panic recovery can tell
// "never published" from "published and then failed" even though a panic
// unwinds past this function's return.
func (w *Worker) muxJob(ctx context.Context, id int64, requested bool, published *bool) error {
	rec, ok, err := w.store.SyncJobByID(ctx, id)
	if err != nil {
		return atStage("load", err)
	}
	if !ok {
		return atStage("load", fmt.Errorf("syncworker: job %d not found", id))
	}
	if rec.Status != store.SyncJobReadyForReview {
		w.logf("syncworker: debug: job %d is %q, skipping its mux", id, rec.Status)
		return nil
	}
	started, err := w.store.StartSyncJobMux(ctx, id, requested)
	if err != nil {
		return atStage("start", err)
	}
	if !started {
		w.logf("syncworker: job %d left ready_for_review before its mux", id)
		return nil
	}

	// The target may have moved and the gate may have changed while the job
	// waited; a job that no longer passes goes back to held, never into a file
	// the upstream pipeline may still replace.
	reason, err := w.reholdReason(ctx, rec)
	if err != nil {
		return atStage("gate", err)
	}
	if reason != "" {
		held, err := w.store.HoldSyncJob(ctx, id, reason)
		if err != nil {
			return atStage("hold", err)
		}
		if held {
			w.logf("syncworker: job %d re-held (%s): its target is no longer eligible", id, reason)
		}
		return nil
	}

	// #498: a vault track and a library target from different titles are never
	// muxed. This runs before the transcode plan and staging, so a row created
	// before the server guard (or whose target changed while it waited) fails
	// terminally instead of opening the container.
	if ok, err := w.store.VaultTrackMatchesLibraryTarget(ctx, rec.TargetTrackID, rec.TargetLibraryCacheID); err != nil {
		return atStage("identity", err)
	} else if !ok {
		return atStage("identity", fmt.Errorf("syncworker: job %d: vault track %d and library target %d are different titles",
			id, rec.TargetTrackID, rec.TargetLibraryCacheID))
	}

	report, err := recordedReport(rec)
	if err != nil {
		return atStage("report", err)
	}
	plan, track, err := w.transcodePlan(ctx, rec)
	if err != nil {
		return atStage("plan", err)
	}
	if err := w.checkRuleEncoder(ctx, rec, plan); err != nil {
		return err
	}
	report, plan, segments, err := w.applyReportPlan(ctx, rec, track, plan, report)
	if err != nil {
		return err
	}
	if !muxableReport(report) {
		return unmuxableFailure(report)
	}

	lib, ok, err := w.store.LibraryCacheJobTargetByID(ctx, rec.TargetLibraryCacheID)
	if err != nil {
		return atStage("target", err)
	}
	if !ok {
		return atStage("target", fmt.Errorf("syncworker: library target %d not found", rec.TargetLibraryCacheID))
	}
	targetPath := strings.TrimSpace(rec.TargetVideoPath)
	if targetPath == "" {
		targetPath = lib.TargetFilePath
	}
	// #312: the offset travels with the factor the encode actually applies.
	// applyReportPlan re-confirms the rate against the live container, so a
	// target whose frame rate changed while the job waited re-snaps the factor
	// (inside the 0.2 % band) — and the stored offset would then belong to the
	// old factor. Recompute it from the re-confirmed report; a disagreement
	// past the band already failed the job in confirmRate.
	offset := appliedOffset(report, segments)
	if offset != rec.CalculatedOffsetMS {
		w.logf("syncworker: job %d offset moved from %d to %d ms after re-confirming its rate",
			id, rec.CalculatedOffsetMS, offset)
	}

	// ADR-0027: cut a dub that runs past the film's end before the mux. A
	// segmented render already tiles the film, so it skips the probe and the
	// cut entirely. A probe that fails or states no length disables only the
	// trim for this job with one log line: the mux's growth bound still
	// protects the file, so a probe quirk must not fail an otherwise good job.
	filmMS := int64(0)
	if len(segments) == 0 {
		filmMS = w.filmDurationMS(ctx, id, targetPath)
	}
	trimMS := int64(0)
	if len(segments) == 0 && filmMS > 0 {
		trimMS = transcode.TrimCutMS(filmMS, offset)
	}

	audio, err := w.stageForMux(ctx, rec)
	if err != nil {
		return atStage("staging", err)
	}
	var trimmedMS, dubMS int64
	if plan.Encode() {
		// The cut rides in the rule's existing single encode (no second pass).
		if audio, trimmedMS, dubMS, err = w.transcodeStaged(ctx, id, audio, plan, segments, track, trimMS); err != nil {
			return atStage("transcode", err)
		}
	} else if trimMS > 0 {
		// The no-rule path: a lossless stream copy of the staged dub, before
		// mkvmerge sees it. The output is per-job and removed with the
		// staging. A failed cut is a job failure at stage trim; the original
		// is untouched and the existing cleanup handles the rest.
		res, err := w.transcoder.TrimCopy(ctx, transcode.TrimRequest{
			Input:    audio,
			Output:   filepath.Join(w.workDir, "jobs", strconv.FormatInt(id, 10), "audio.trimmed.mka"),
			CutMS:    trimMS,
			LangISO2: track.LangISO2,
		})
		if err != nil {
			return atStage("trim", err)
		}
		if res.Trimmed {
			audio = res.Path
			trimmedMS = res.BeforeMS - res.AfterMS
		}
		// The copy's own measured length, cut or not: the trim already probed
		// it, so the shortfall needs no second subprocess (#536).
		dubMS = res.AfterMS
	}
	if trimmedMS > 0 {
		w.logf("syncworker: job %d trimmed %d ms past the film (film %d ms, offset %d ms, cut %d ms)",
			id, trimmedMS, filmMS, offset, trimMS)
		applyTrim(&report, trimmedMS, plan.Encode())
	}
	// #536: the copy just measured also says where its own end lands on the
	// film's clock. A shortfall is a publish outcome, not a refusal: the owner
	// decision is publish + warn, so this records and logs only. A rendered
	// piecewise job already tiles the film, and #129 owns its tail, so it is
	// skipped exactly like the trim.
	if len(segments) == 0 && filmMS > 0 {
		shortfallMS := transcode.DubShortfallMS(filmMS, dubMS, offset)
		switch {
		case shortfallMS > 0:
			w.logf("syncworker: job %d dub ends %d ms before the film (film %d ms, dub %d ms, offset %d ms)",
				id, shortfallMS, filmMS, dubMS, offset)
			applyDubShortfall(&report, shortfallMS, plan.Encode())
			// Record before the mux so the live row can show the warning in the
			// Mux Queue, which never lists a completed row. This is an UPDATE,
			// not a status move: a failure is logged and never blocks the
			// publish, and finish remains the authoritative write.
			if err := w.store.RecordSyncJobReport(ctx, id, string(report.SyncMethod), offset,
				report.ConfidenceScore(), report, "", rec.AnalysisSource, rec.AnalysisFallback); err != nil {
				w.logf("syncworker: job %d shortfall report not recorded before the mux: %v", id, err)
			}
		case dubMS <= 0 && (plan.Encode() || trimMS > 0):
			// A pass ran but stated no length. The warning is disabled only:
			// the publish continues (ADR-0027's trim-probe policy).
			w.logf("syncworker: job %d dub length unavailable; leaving the report without a shortfall", id)
		}
	}
	rule, err := w.gateRule(ctx)
	if err != nil {
		return atStage("gate", err)
	}
	candidates, err := w.candidates(ctx, id, rec)
	if err != nil {
		return atStage("candidates", err)
	}

	opts, _ := w.muxOptions(ctx)
	mode := settings.MuxOutputReplace
	outputDir := ""
	if rec.PublishRequestedAt == "" {
		mode, outputDir, err = w.outputDestination(ctx, opts)
		if err != nil {
			return atStage("output", err)
		}
	}
	// A publish request is the operator saying "write the library", so it
	// forces replace mode and skips outputDestination: a separate-mode setting
	// never diverts a manual publish away from its target.
	res, err := w.muxer.Mux(ctx, mux.Job{
		ID:             id,
		WorkDir:        w.workDir,
		TargetPath:     targetPath,
		TargetLangISO2: rec.TargetLangISO2,
		AudioPath:      audio,
		SyncOffsetMS:   offset,
		FilmDurationMS: filmMS,
		OutputMode:     mode,
		OutputDir:      outputDir,
		Gate:           rule,
		Arr:            gate.ArrMetadata{Found: true, Tags: lib.ArrTagLabels, RootFolder: lib.RootFolderPath},
		Force:          rec.ForceIgnoreTagFilter || w.forceOverride(ctx),
		Report:         report,
		Candidates:     candidates,
	})
	if err != nil {
		// ADR-0018: the media manager replaced the target while the mux ran, so
		// Mux published nothing (no temp, no .bak, target untouched). That is
		// not a failure of this job — the upgrade has to be analysed against
		// the new file — so the row goes back to queued, with one log line, and
		// the pass skips it for the rest of its run instead of re-running it at
		// once.
		if errors.Is(err, mux.ErrTargetChanged) {
			// The requeue must outlive a shutdown cancellation: leaving the row
			// in "muxing" would strand it, since nothing reaps that status.
			if _, rerr := w.store.RequeueSyncJob(context.WithoutCancel(ctx), id); rerr != nil {
				return rerr
			}
			w.logf("syncworker: job %d target changed during the mux; requeued to run again against the new file", id)
			return errRequeued
		}
		// A mux sentinel — a non-Matroska container (mux.ErrUnsupportedContainer)
		// included — is terminal: it is returned unwrapped and processOnce
		// records it as the job's failed status once, with no retry.
		return atStage("mux", err)
	}
	// The mux returned success: the target is written. Record that before any
	// later step can fail or panic; only this flag decides whether a failure
	// may return the row to ready_for_review.
	*published = true

	// ADR-0011: record where the file landed so the API/UI can show it. This
	// write must outlive a shutdown cancellation (the mux already published);
	// a failure is logged and never undoes the publish.
	if err := w.store.SetSyncJobOutputPath(context.WithoutCancel(ctx), id, res.OutputPath); err != nil {
		w.logf("syncworker: job %d output path: %v", id, err)
	}
	w.logf("syncworker: job %d mux published: %s (mode=%s, offset=%d ms)", id, res.OutputPath, mode, offset)

	// M5-4: rescan is best-effort and never undoes a published mux. Separate
	// mode leaves the library Target untouched, so there is nothing for the
	// arr to rescan (ADR-0011).
	if mode != settings.MuxOutputSeparate {
		if row, err := w.rescanRow(ctx, rec.TargetLibraryCacheID); err != nil {
			w.logf("syncworker: job %d rescan skipped: %v", id, err)
		} else if err := w.rescanner.RescanAfterMux(ctx, row); err != nil {
			w.logf("syncworker: job %d rescan: %v", id, err)
		}
	}

	// The mux already published, so the terminal status write must outlive a
	// shutdown cancellation: a SIGTERM during the up-to-30s rescan window would
	// otherwise fail this write and leave the row marking a published job
	// failed. Only this last write is detached; the rescan above stays
	// cancellable and best-effort.
	//
	// The analysis source and its fallback travel from the row the analysis
	// wrote: the final record must not erase how the report was produced.
	if err := w.finish(context.WithoutCancel(ctx), id, offset, report, rec); err != nil {
		return atStage("finish", err)
	}
	// The job is terminal, so nothing will read its review samples again.
	w.dropPreview(id)
	return nil
}

// recordedReport decodes the report the analysis persisted on the row. An
// empty column is a job parked without a report, which the muxability gate
// refuses exactly like an unmuxable verdict.
func recordedReport(rec store.SyncJobRecord) (analyze.Report, error) {
	raw := strings.TrimSpace(rec.CheckpointsJSON)
	if raw == "" || raw == "[]" || raw == "null" {
		return analyze.Report{}, nil
	}
	var report analyze.Report
	if err := json.Unmarshal([]byte(raw), &report); err != nil {
		return analyze.Report{}, fmt.Errorf("syncworker: decode job %d report: %w", rec.ID, err)
	}
	return report, nil
}

// filmDurationMS probes the live target's picture clock (ADR-0027). An error or
// a file that states no length disables the trim for this job with one log
// line instead of failing it: the mux's growth bound is the independent
// backstop, and failing every job on a probe quirk is worse than today's
// behaviour.
func (w *Worker) filmDurationMS(ctx context.Context, jobID int64, targetPath string) int64 {
	filmMS, err := w.muxer.FilmDurationMS(ctx, targetPath)
	if err != nil {
		if errors.Is(err, mux.ErrTool) {
			// The mux derives its stale-length check from the same film length,
			// so a zero here costs more than the trim: the published container
			// loses its drift guard too. Still not a job failure (a probe quirk
			// must not kill an otherwise good job), but say both plainly.
			w.logf("syncworker: job %d film length probe failed (%v); skipping the trim and the mux drift guard is lost", jobID, err)
			return 0
		}
		w.logf("syncworker: job %d film length unavailable (%v); skipping the trim", jobID, err)
		return 0
	}
	if filmMS <= 0 {
		w.logf("syncworker: job %d film length unknown; skipping the trim", jobID)
		return 0
	}
	return filmMS
}

// applyTrim records the measured cut in the report and names it in the note.
// Mode is kept from whatever produced the job (a tempo correction, a rule
// encode), with one correction: the ordinary one-plateau analysis reports
// {Mode:"copy", Note:"copied untouched"} regardless of the rule this pass may
// later match, so an encoded job must not keep that claim. A plain rule encode
// left the block nil, and is materialised as re-encoded. A fitting dub never
// reaches this, so its report is unchanged.
func applyTrim(report *analyze.Report, trimmedMS int64, encoded bool) {
	if report.Application == nil {
		report.Application = &analyze.Application{}
	}
	if report.Application.Mode == "" || (encoded && report.Application.Mode == "copy") {
		if encoded {
			report.Application.Mode = "re-encoded"
			report.Application.Note = "re-encoded"
		} else {
			report.Application.Mode = "copy"
			report.Application.Note = "copied untouched"
		}
	}
	report.Application.TrimmedMS = trimmedMS
	cut := fmt.Sprintf("trimmed %.3f s past the film", float64(trimmedMS)/1000)
	if note := strings.TrimSpace(report.Application.Note); note == "" {
		report.Application.Note = cut
	} else {
		report.Application.Note = note + ", " + cut
	}
}

// applyDubShortfall records how far the published constant-offset track ends
// before the film (#536). Unlike a trim it is not an action applied to the
// copy, so the note is not rewritten: the number is the finding, and the UI
// owns the sentence. A report with no Application block is materialised with
// the same defaults applyTrim uses — including its encoded correction — so a
// rule encode cannot leave the report claiming `copy`. A dub that covers the
// film never reaches this, so its report is unchanged.
func applyDubShortfall(report *analyze.Report, shortfallMS int64, encoded bool) {
	if report.Application == nil {
		report.Application = &analyze.Application{}
	}
	if report.Application.Mode == "" || (encoded && report.Application.Mode == "copy") {
		if encoded {
			report.Application.Mode = "re-encoded"
			report.Application.Note = "re-encoded"
		} else {
			report.Application.Mode = "copy"
			report.Application.Note = "copied untouched"
		}
	}
	report.Application.DubShortfallMS = shortfallMS
}

// stageForMux copies the job's vault track into {WORK_DIR}/jobs/{id}/ again.
// The analysis staging was removed when the job parked, so the mux pass must
// stage from scratch (ADR-0002: Copy-on-Work, never read the vault in place).
func (w *Worker) stageForMux(ctx context.Context, rec store.SyncJobRecord) (string, error) {
	stager, err := workdir.New(w.workDir, w.store, w.settings)
	if err != nil {
		return "", err
	}
	staging, err := stager.Stage(ctx, workdir.Job{ID: rec.ID, TargetTrackID: rec.TargetTrackID})
	if err != nil {
		return "", err
	}
	return staging.Target.Path, nil
}

// checkRuleEncoder is the ADR-0010 pre-flight for a plan a Transcode Rule
// produced: a missing encoder fails with a clear error before any staging,
// encode or mux work starts.
func (w *Worker) checkRuleEncoder(ctx context.Context, rec store.SyncJobRecord, plan transcode.Plan) error {
	if !plan.Encode() {
		return nil
	}
	if available, detail := w.transcoder.EncoderAvailable(ctx, plan.Encoder()); !available {
		return atStage("encoder", fmt.Errorf("%w: rule %d needs %s for audio track %d: %s",
			ErrEncoderUnavailable, plan.RuleIndex+1, plan.Encoder(), rec.TargetTrackID, detail))
	}
	return nil
}

// unmuxableFailure is the one failure sentence for a report the worker may not
// publish, shared by the analysis and the mux pass so a requested job that is
// not muxable fails exactly as it did before it parked.
func unmuxableFailure(report analyze.Report) error {
	reason := strings.TrimSpace(report.Reason)
	if review := strings.TrimSpace(report.ReviewReason); review != "" {
		reason = strings.TrimSpace(reason + " — " + review)
	}
	return atStage("verdict", fmt.Errorf("%w: verdict %q (%s)", ErrUnmuxableVerdict, report.Verdict, reason))
}

// appliedOffset is the constant mkvmerge --sync shift the mux must apply.
//
// #86: mkvmerge --sync shifts the whole track by one constant, so the number to
// give it is the offset the tempo-corrected track still has at t = 0 — the
// intercept, scaled by the factor the encode applied. The fit measures the
// intercept on the UNCORRECTED timeline; the encode has already stretched it by
// TempoFactor, so the residual constant is intercept/TempoFactor, not the raw
// intercept (a 30 s intercept at 5 ms/s would otherwise leave ~150 ms, well
// outside the 40 ms stable band). The median is only the right constant for a
// timeline with no trend: on a linear ramp it leaves half the drift in place. A
// report without a fit (a 0.4.0 row) keeps the median.
//
// #84: a piecewise render needs no shift at all, and that is a claim about the
// plan rather than about mkvmerge. concat stacks the runs in plan order, so the
// track is aligned only because analyze tiles an accepted plan from 0 to the
// film's end: the first run really does land at time 0 and the last one on the
// film's last frame. transcode refuses any other shape, which is what keeps
// this 0 honest — with a plan that started at the first kept window, concat
// would still place it at 0 and the published track would be early by that
// much. The stored 0 plus application.mode is the signature of that mechanism.
// A rejected segmentation keeps the median, and uses the plan's dominant offset
// when analyze reported one: that is the 0.4.0 fallback D5 promises.
func appliedOffset(report analyze.Report, segments []transcode.Segment) int64 {
	if unconfirmedRate(report) {
		return 0
	}
	offset := medianOffsetMS(report.OffsetsMS)
	switch {
	case len(segments) > 0:
		offset = 0
	case report.Fit != nil && report.Fit.TempoApplied && report.Fit.TempoFactor > 0:
		offset = int64(math.Round(report.Fit.InterceptMS / report.Fit.TempoFactor))
	case piecewiseRejected(report):
		offset = int64(math.Round(report.Piecewise.DominantOffsetMS))
	case report.Fit != nil && report.Fit.Shape == analyze.ShapeDrift && !report.Fit.TempoApplied:
		// A parked drift the worker refused to encode (an unreliable or
		// out_of_range verdict) still has a fit, and the median of a ramped set
		// is half the drift — the number #312 exists to reject. The fit's line
		// is the measured ramp itself, and its intercept is where that line
		// crosses t = 0: the one constant consistent with the evidence, stored
		// as the review row's best-effort label rather than a published shift.
		// No encode ran (TempoApplied is false), so the raw intercept needs no
		// factor scaling.
		offset = int64(math.Round(report.Fit.InterceptMS))
	}
	return offset
}

// recordSpeed writes the rate-correction diagnostic columns after a report has
// been persisted: the factor the encode applied and the mode that names it, or
// 1.0/none for everything else, including a refused ramp. The report JSON
// already carries the same evidence, so a failed column write is logged and
// never undoes a good park, mux or failure.
func (w *Worker) recordSpeed(ctx context.Context, id int64, report analyze.Report) {
	ratio, mode := 1.0, store.SpeedModeNone
	if report.Fit != nil && report.Fit.TempoApplied && report.Fit.TempoFactor > 0 {
		ratio = report.Fit.TempoFactor
		mode = report.Fit.SpeedMode
		if mode == "" {
			mode = store.SpeedModePreservePitch
		}
	}
	if err := w.store.RecordSyncJobSpeed(ctx, id, ratio, mode); err != nil {
		w.logf("syncworker: job %d speed columns not recorded: %v", id, err)
	}
}

// finish records the final report and completes the job. Both writes must
// outlive a shutdown cancellation: the mux already published, so leaving the
// row in muxing would strand it. They are separate moves because the report is
// status-preserving and completed is a terminal transition.
func (w *Worker) finish(ctx context.Context, id int64, offset int64, report analyze.Report, rec store.SyncJobRecord) error {
	if err := w.store.RecordSyncJobReport(ctx, id, string(report.SyncMethod), offset, report.ConfidenceScore(), report, "",
		rec.AnalysisSource, rec.AnalysisFallback); err != nil {
		return err
	}
	w.recordSpeed(ctx, id, report)
	completed, err := w.store.CompleteSyncJob(ctx, id)
	if err != nil {
		return err
	}
	if !completed {
		return fmt.Errorf("syncworker: job %d is no longer muxing", id)
	}
	return nil
}

// muxableVerdict accepts exactly the verdicts this worker may publish without a
// correction of its own. The classification word "stable" is tolerated because
// analyze emits it alongside verdict ok in older reports. A drifting verdict is
// not accepted here: [muxableReport] decides that case, because it depends on
// whether the drift was actually compensated.
func muxableVerdict(verdict string) bool {
	switch strings.ToLower(strings.TrimSpace(verdict)) {
	case analyze.VerdictOK, analyze.ClassificationStable:
		return true
	default:
		return false
	}
}

// muxableReport is the gate the job must clear before anything is encoded or
// muxed: the pre-#86 rules, plus one new case.
//
// A drifting verdict is publishable when the trend is a clean drift the encoder
// can represent and this worker has folded the correction into the job's single
// encode (Fit.TempoApplied). The mux then runs at intercept/TempoFactor and the
// row says so in report.application. Everything else keeps today's behaviour:
// a cut needs per-segment work, an unreliable or out-of-range report needs a
// human, and a drift whose factor the worker refused to apply must not be
// published with half the correction missing.
//
// #84 adds one refusal and no acceptance. An accepted segmentation whose cut
// was rendered is already muxable through muxableVerdict(ok) — the classification
// is `piecewise`, the verdict is `ok` — so nothing here needs to wave it
// through. A *rejected* one is refused even when the verdict looks acceptable:
// the analysis found a boundary it could not stand behind, and publishing the
// dominant offset as if the timeline were flat is exactly the guess D5 says
// must not happen. The operator sees review_reason instead.
func muxableReport(report analyze.Report) bool {
	if unconfirmedRate(report) {
		return false
	}
	if piecewiseRejected(report) {
		return false
	}
	if muxableVerdict(report.Verdict) {
		return true
	}
	if !strings.EqualFold(strings.TrimSpace(report.Verdict), analyze.VerdictDrifting) {
		return false
	}
	return report.Fit != nil && report.Fit.Shape == analyze.ShapeDrift && report.Fit.TempoApplied
}

// reviewableReport reports whether an unmuxable report is worth a human hint:
// a low-confidence verdict (drifting, unreliable, out_of_range) that still
// carries at least one measured checkpoint offset (ADR-0030). Such a report
// parks at needs_review instead of failing, because a hint can steer the
// engine to the right peak and the engine still measures the final offset.
//
// A rejected piecewise plan is never reviewable: the segmenter refused a
// boundary, and no timing hint can make that cut trustworthy, so it stays
// terminal failed. A report with no offsets is a hard error (Execute refuses
// it) and also stays failed.
func reviewableReport(report analyze.Report) bool {
	if unconfirmedRate(report) {
		return false
	}
	if piecewiseRejected(report) {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(report.Verdict)) {
	case analyze.VerdictDrifting, analyze.VerdictUnreliable, analyze.VerdictOutOfRange:
		return len(report.OffsetsMS) > 0
	default:
		return false
	}
}

// unconfirmedRate reports whether the report names a clock difference the
// engine cannot stand behind. Fit.RateSuspect is the veto flag and is
// unconditional; a ShapeDrift with no TempoApplied is a drift the worker
// refused to encode (an out-of-range factor does not reach the tempo arm at
// all). Both are terminal: a hint cannot remove a clock difference, and the
// median of a ramped set is the bug #312 fixes.
//
// The drift arm only fires on a verdict that would otherwise publish. An
// unreliable or out_of_range report publishes nothing, so ADR-0030 parks it
// for a hint; the confirmed fit beside that verdict describes the same
// timeline, not a second, harsher refusal. Refusing it here would turn the
// review park into a terminal failure with a message the evidence contradicts.
//
// A cut is not a rate: an accepted piecewise render is corrected by its
// per-segment offsets, and a rejected plan is already parked by D5 and
// publishes nothing. Neither may turn into a rate refusal.
func unconfirmedRate(report analyze.Report) bool {
	if piecewiseRender(report) || piecewiseRejected(report) {
		return false
	}
	if report.Fit == nil {
		return false
	}
	if report.Fit.RateSuspect {
		return true
	}
	if report.Fit.Shape != analyze.ShapeDrift || report.Fit.TempoApplied {
		return false
	}
	return muxableVerdict(report.Verdict) ||
		strings.EqualFold(strings.TrimSpace(report.Verdict), analyze.VerdictDrifting)
}

// piecewiseCut reports whether the report carries a segmentation the job could
// cut on: the feature ran, nothing was rejected, and more than one run survived.
//
// A one-segment plan is an accepted plan and not a cut — the dense plan looked
// and found nothing to re-cut, which is the ordinary constant-offset job, and
// re-encoding it would cost the operator a lossless generation for no reason.
func piecewiseCut(report analyze.Report) bool {
	p := report.Piecewise
	return p != nil && p.RejectedReason == "" && len(p.Segments) > 1
}

// piecewiseRejected reports whether the segmenter refused a boundary it was not
// confident about. Such a report is never cut, never tempo-corrected and never
// published; it falls back to the dominant single offset, for review.
func piecewiseRejected(report analyze.Report) bool {
	p := report.Piecewise
	return p != nil && strings.TrimSpace(p.RejectedReason) != ""
}

// piecewiseRender is the one case this worker cuts and renders: an accepted
// segmentation with a real boundary, on the ok verdict the segmenter produced
// for it. Any other verdict means the report needs a human, so no encode is
// spent on it.
func piecewiseRender(report analyze.Report) bool {
	return piecewiseCut(report) && strings.EqualFold(strings.TrimSpace(report.Verdict), analyze.VerdictOK)
}

// toTranscodeSegments maps the report's segments onto the encoder's: the report
// keeps the evidence (confidence, points), the encoder needs only the window and
// the offset that places it.
func toTranscodeSegments(segs []analyze.Segment) []transcode.Segment {
	out := make([]transcode.Segment, len(segs))
	for i, s := range segs {
		out[i] = transcode.Segment{StartSec: s.StartSec, EndSec: s.EndSec, OffsetMS: s.OffsetMS}
	}
	return out
}

// tempoEligible reports whether the report describes a drift this worker can
// correct in one encode: a drifting verdict, a clean drift shape, a factor the
// encoder's range accepts.
//
// The verdict is part of the test, not just the shape. A cut must never be
// stretched, and an out_of_range or unreliable report also carries a fit:
// stretching a timeline whose offsets are already outside the checkpoint window,
// or whose matches the engine did not trust, would be guessing. An ok report is
// copied untouched exactly as before — it needs no correction.
func tempoEligible(report analyze.Report) bool {
	if report.Fit == nil || report.Fit.Shape != analyze.ShapeDrift {
		return false
	}
	if !strings.EqualFold(strings.TrimSpace(report.Verdict), analyze.VerdictDrifting) {
		return false
	}
	if report.Fit.TempoFactor == 0 {
		return false
	}
	// A report is data, and a factor outside the single encode's range is one
	// this release cannot honour — refuse rather than clamp.
	return transcode.ValidateTempo(report.Fit.TempoFactor) == nil
}

// nextQueued returns the lowest-id queued job that this pass has not visited
// yet. The WHERE guard is the store's one start-admission predicate, so the
// selection and the claim cannot drift: Manual admits only a row the operator or
// a hint requested, Automatic also admits an ungated row. The visited exclusion
// is the whole point: a requeued row keeps its id and would otherwise be
// selected first on every iteration, starving everything behind it for the rest
// of the pass.
func (w *Worker) nextQueued(ctx context.Context, visited map[unitKey]bool, automatic bool) (int64, bool, error) {
	query := `SELECT id FROM sync_mux_jobs WHERE status = 'queued' AND ` +
		store.SyncJobStartAdmissionWhere(automatic) + ` ORDER BY id ASC`
	rows, err := w.store.DB.QueryContext(ctx, query)
	if err != nil {
		return 0, false, fmt.Errorf("syncworker: read queued jobs: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return 0, false, fmt.Errorf("syncworker: read queued jobs: %w", err)
		}
		if !visited[unitKey{id: id, kind: unitAnalyze}] {
			return id, true, nil
		}
	}
	if err := rows.Err(); err != nil {
		return 0, false, fmt.Errorf("syncworker: read queued jobs: %w", err)
	}
	return 0, false, nil
}

// nextReadyForMux returns the oldest job parked at ready_for_review that a
// pass has not visited. The WHERE guard is the store's one mux-admission
// predicate, which is the analysis admission AND the Publish gate: Manual
// admits a row the operator requested or one carrying a sync hint (ADR-0030),
// Automatic also admits an ungated parked job, but neither muxes a manual
// (Studio) row without an explicit publish request. A start-gated row therefore
// still waits for its own marker even after the mode switches. The hint row is
// the durable "this job is assisted" marker: a hinted queue-origin job muxes in
// Manual mode with no second click, and a normal parked job with no hint still
// waits.
func (w *Worker) nextReadyForMux(ctx context.Context, automatic bool, visited map[unitKey]bool) (id int64, requested, ok bool, err error) {
	rows, err := w.store.DB.QueryContext(ctx, `
		SELECT id, mux_requested_at IS NOT NULL FROM sync_mux_jobs
		WHERE status = ? AND `+store.SyncJobMuxAdmissionWhere(automatic)+`
		ORDER BY id ASC`, store.SyncJobReadyForReview)
	if err != nil {
		return 0, false, false, fmt.Errorf("syncworker: read ready jobs: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var marker int
		if err := rows.Scan(&id, &marker); err != nil {
			return 0, false, false, fmt.Errorf("syncworker: read ready jobs: %w", err)
		}
		if visited[unitKey{id: id, kind: unitMux}] {
			continue
		}
		return id, marker == 1, true, nil
	}
	if err := rows.Err(); err != nil {
		return 0, false, false, fmt.Errorf("syncworker: read ready jobs: %w", err)
	}
	return 0, false, false, nil
}

// automaticMux reports whether mux.options.process_mode lets the worker run a
// queued job's analysis and start a parked job's mux without an operator
// request. An absent or unreadable section is the shipped Manual default, so
// jobs wait rather than run unattended.
func (w *Worker) automaticMux(ctx context.Context) bool {
	opts, ok := w.muxOptions(ctx)
	if !ok {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(opts.ProcessMode), settings.MuxProcessAutomatic)
}

// candidates lists the live sync jobs for this target plus the job itself, so
// mux's ambiguity check fails loudly when two tracks are queued or parked for
// the same target language. A parked job (ready_for_review) is still pending
// work, and the job being muxed (muxing) is live until it completes; completed,
// failed and cancelled jobs are history, not queue.
func (w *Worker) candidates(ctx context.Context, jobID int64, rec store.SyncJobRecord) ([]mux.Candidate, error) {
	rows, err := w.store.DB.QueryContext(ctx, `
		SELECT j.target_track_id, COALESCE(t.lang_iso2, ''), COALESCE(t.variant, '')
		FROM sync_mux_jobs j
		JOIN audio_tracks t ON t.id = j.target_track_id
		WHERE j.target_video_path = ? AND j.id <> ? AND j.status IN ('queued', 'analyzing', 'ready_for_review', 'muxing')
		ORDER BY j.id`, rec.TargetVideoPath, jobID)
	if err != nil {
		return nil, fmt.Errorf("syncworker: read queued candidates: %w", err)
	}
	defer rows.Close()
	candidates := []mux.Candidate{}
	seen := map[int64]bool{}
	for rows.Next() {
		var c mux.Candidate
		if err := rows.Scan(&c.TrackID, &c.LangISO2, &c.Variant); err != nil {
			return nil, fmt.Errorf("syncworker: scan candidate: %w", err)
		}
		c.TargetFilename = rec.TargetVideoPath
		if seen[c.TrackID] {
			continue
		}
		seen[c.TrackID] = true
		candidates = append(candidates, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("syncworker: iterate candidates: %w", err)
	}
	if !seen[rec.TargetTrackID] {
		track, ok, err := w.store.VaultTrackByID(ctx, rec.TargetTrackID)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, fmt.Errorf("syncworker: vault track %d not found", rec.TargetTrackID)
		}
		candidates = append(candidates, mux.Candidate{
			TrackID:        track.ID,
			LangISO2:       track.LangISO2,
			Variant:        track.Variant,
			TargetFilename: rec.TargetVideoPath,
		})
	}
	return candidates, nil
}

// rescanRow reads the arr_library_cache columns RescanAfterMux needs. It is a
// direct query because the store projection does not carry the arr ids.
func (w *Worker) rescanRow(ctx context.Context, id int64) (arrrescan.LibraryCacheRow, error) {
	var row arrrescan.LibraryCacheRow
	err := w.store.DB.QueryRowContext(ctx, `
		SELECT arr_instance_id, media_type, external_item_id, COALESCE(series_id, 0)
		FROM arr_library_cache WHERE id = ?`, id).
		Scan(&row.ArrInstanceID, &row.MediaType, &row.ExternalItemID, &row.SeriesID)
	if errors.Is(err, sql.ErrNoRows) {
		return arrrescan.LibraryCacheRow{}, fmt.Errorf("syncworker: library target %d not found", id)
	}
	if err != nil {
		return arrrescan.LibraryCacheRow{}, fmt.Errorf("syncworker: read library target %d: %w", id, err)
	}
	return row, nil
}

func (w *Worker) gateRule(ctx context.Context) (gate.Rule, error) {
	if w.settings == nil {
		return gate.Rule{}, nil
	}
	raw, ok, err := w.settings.Get(ctx, settings.KeyTargetTagFilter)
	if err != nil {
		return gate.Rule{}, fmt.Errorf("syncworker: read target.tag_filter: %w", err)
	}
	if !ok {
		// Mirror the other settings readers: an absent section means the seeded
		// default filter, never a zero Rule that silently admits everything.
		tf, _ := settings.Defaults("")[settings.KeyTargetTagFilter].(settings.TargetTagFilter)
		return gate.RuleFromTagFilter(tf), nil
	}
	var tf settings.TargetTagFilter
	if err := json.Unmarshal(raw, &tf); err != nil {
		return gate.Rule{}, fmt.Errorf("syncworker: decode target.tag_filter: %w", err)
	}
	return gate.RuleFromTagFilter(tf), nil
}

// reholdReason answers "would the gate refuse this job's target right now?" and
// returns the closed-vocabulary reason when it would, "" when the job may run.
//
// A forced job is never re-held: force_ignore_tag_filter is the operator's
// persisted "start it now" and outranks the gate everywhere (birth, projection,
// claim). A vanished target is missing_target rather than a tag verdict, so the
// UI can say the file is gone instead of asking for tags that cannot help.
func (w *Worker) reholdReason(ctx context.Context, rec store.SyncJobRecord) (string, error) {
	if rec.ForceIgnoreTagFilter {
		return "", nil
	}
	lib, hasLib, err := w.store.LibraryCacheJobTargetByID(ctx, rec.TargetLibraryCacheID)
	if err != nil {
		return "", err
	}
	target := strings.TrimSpace(rec.TargetVideoPath)
	if target == "" && hasLib {
		target = strings.TrimSpace(lib.TargetFilePath)
	}
	if target == "" {
		return store.HeldReasonMissingTarget, nil
	}
	if info, err := os.Stat(target); err != nil || !info.Mode().IsRegular() {
		return store.HeldReasonMissingTarget, nil
	}
	rule, err := w.gateRule(ctx)
	if err != nil {
		return "", err
	}
	if !rule.EligiblePath(target, gate.ArrMetadata{
		Found:      hasLib,
		Tags:       lib.ArrTagLabels,
		RootFolder: lib.RootFolderPath,
	}) {
		return store.HeldReasonWaitingForTags, nil
	}
	return "", nil
}

// forceOverride maps the appliance-wide security switch onto mux.Force. The
// per-job flag (migration 0008) is the operator's recorded override for one
// approval; this is the appliance-wide opt-in that also covers manual Studio
// jobs, which carry no approval to record it on. The mux is called with the OR
// of the two.
func (w *Worker) forceOverride(ctx context.Context) bool {
	if w.settings == nil {
		return false
	}
	raw, ok, err := w.settings.Get(ctx, settings.KeySecurityOptions)
	if err != nil || !ok {
		return false
	}
	var sec settings.SecurityOptions
	if json.Unmarshal(raw, &sec) != nil {
		return false
	}
	return sec.AllowForceTagOverride
}

// muxOptions reads settings mux.options once per job. ok=false means the
// settings are unavailable, and the caller falls back to the shipped defaults
// (replace mode).
func (w *Worker) muxOptions(ctx context.Context) (settings.MuxOptions, bool) {
	if w.settings == nil {
		return settings.MuxOptions{}, false
	}
	raw, ok, err := w.settings.Get(ctx, settings.KeyMuxOptions)
	if err != nil || !ok {
		return settings.MuxOptions{}, false
	}
	var opts settings.MuxOptions
	if json.Unmarshal(raw, &opts) != nil {
		return settings.MuxOptions{}, false
	}
	return opts, true
}

// audioOptions reads settings audio.options once per job. ok=false means the
// section is absent (a legacy database), which means no rules at all.
func (w *Worker) audioOptions(ctx context.Context) (settings.AudioOptions, bool, error) {
	if w.settings == nil {
		return settings.AudioOptions{}, false, nil
	}
	raw, ok, err := w.settings.Get(ctx, settings.KeyAudioOptions)
	if err != nil {
		return settings.AudioOptions{}, false, fmt.Errorf("syncworker: read audio.options: %w", err)
	}
	if !ok {
		return settings.AudioOptions{}, false, nil
	}
	var opts settings.AudioOptions
	if err := json.Unmarshal(raw, &opts); err != nil {
		return settings.AudioOptions{}, false, fmt.Errorf("syncworker: decode audio.options: %w", err)
	}
	return opts, true, nil
}

// transcodePlan resolves the first matching Transcode Rule against the vault
// track's PRE-TEMPO metadata (Q19). It always returns the vault track row so
// the encode step can verify against its channels/duration. A missing or empty
// rule list is not an error: the job keeps the historical copy behaviour.
func (w *Worker) transcodePlan(ctx context.Context, rec store.SyncJobRecord) (transcode.Plan, store.VaultTrackRecord, error) {
	track, ok, err := w.store.VaultTrackByID(ctx, rec.TargetTrackID)
	if err != nil {
		return transcode.Plan{}, store.VaultTrackRecord{}, err
	}
	if !ok {
		return transcode.Plan{}, store.VaultTrackRecord{}, fmt.Errorf("syncworker: vault track %d not found", rec.TargetTrackID)
	}
	opts, found, err := w.audioOptions(ctx)
	if err != nil {
		return transcode.Plan{}, store.VaultTrackRecord{}, err
	}
	if !found || len(opts.Rules) == 0 {
		return transcode.Plan{}, track, nil
	}
	plan, matched := transcode.Match(opts.Rules, transcode.TrackMeta{
		Codec:         track.Codec,
		ChannelCount:  track.ChannelCount,
		ChannelLayout: track.Channels,
		BitrateBPS:    track.BitrateBPS,
		SampleRate:    track.SampleRate,
		LangISO2:      track.LangISO2,
		Variant:       track.Variant,
	})
	if !matched {
		return transcode.Plan{}, track, nil
	}
	return plan, track, nil
}

// transcodeStaged applies a matched rule to the Copy-on-Work .mka Execute
// staged. The vault file is never opened here (ADR-0002); the output lives in
// the same job directory so mux's confinement check still accepts it.
//
// Timing and transcoding are one encode (Q20): the mux path's offset is an
// mkvmerge `--sync` flag, not a re-encode, and any tempo factor must be folded
// into this same plan (Plan.WithTempo) rather than applied as a second pass.
// Language and title survive because mux writes both onto the appended track —
// the language tag and that language's own name (U10) — so the encode does not
// have to carry them.
//
// segs, when non-empty, is the #84 piecewise render: the same one pass cuts,
// pads and concatenates the segments, which is why a piecewise job's log line
// names the segments instead of a rule the operator may not have written.
//
// trimMS, when > 0, is ADR-0027's cut on the output timeline. It rides in this
// one request so the rule's encode and the cut stay a single ffmpeg pass; the
// measured amount removed comes back as the second return value, and the
// measured length of the final copy (Result.DurationMS, on the output/target
// timeline after any tempo) as the third, so the caller can compare the dub's
// end to the film's without a second probe (#536).
func (w *Worker) transcodeStaged(ctx context.Context, jobID int64, audio string, plan transcode.Plan, segs []transcode.Segment, track store.VaultTrackRecord, trimMS int64) (string, int64, int64, error) {
	out := filepath.Join(w.workDir, "jobs", strconv.FormatInt(jobID, 10), "audio.transcoded.mka")
	label := encodeLabel(plan)
	if len(segs) > 0 {
		label = fmt.Sprintf("piecewise, %d segments", len(segs))
	}
	res, err := w.transcoder.Transcode(ctx, transcode.Request{
		Input:            audio,
		Output:           out,
		Plan:             plan,
		Segments:         segs,
		SourceChannels:   track.ChannelCount,
		SourceDurationMS: track.DurationMS,
		LangISO2:         track.LangISO2,
		TrimMS:           trimMS,
	})
	if err != nil {
		return "", 0, 0, fmt.Errorf("syncworker: job %d transcode (%s): %w", jobID, label, err)
	}
	w.logf("syncworker: job %d transcoded %s to %s (%d ch, %d bps)", jobID, label, res.Codec, res.Channels, res.BitrateBPS)
	// libopus cannot encode layouts outside its mapping family 1, so the
	// transcode substitutes the canonical same-count layout (5.1(side) → 5.1,
	// #495). The stored track still says 5.1(side); say what was applied.
	//
	// Only an Opus encode with no requested layout has anything substituted:
	// every other codec reports whatever the source had, so a textual
	// difference there is not a normalisation and must stay out of the log. A
	// stored row with no layout says nothing, which is exactly when the
	// substitution is worth reporting, so it is compared without an
	// empty-string guard.
	if plan.Codec == transcode.CodecOpus && plan.ChannelLayout == "" &&
		res.ChannelLayout != "" && !strings.EqualFold(res.ChannelLayout, track.Channels) {
		w.logf("syncworker: job %d transcode: channel layout %s normalised to %s for %s",
			jobID, track.Channels, res.ChannelLayout, res.Codec)
	}
	return res.Path, res.TrimmedMS, res.DurationMS, nil
}

// encodeLabel names the encode a plan asks for, in job logs and errors: "rule N"
// when a rule produced it, "tempo-only" when the plan exists solely to correct a
// drift (RuleIndex == transcode.NoRule), plus the factor when a drift
// correction rides along with a rule. Without it, a tempo-only plan would log
// as "rule 0" — a rule the operator never wrote.
func encodeLabel(plan transcode.Plan) string {
	label := "tempo-only"
	if plan.RuleIndex != transcode.NoRule {
		label = fmt.Sprintf("rule %d", plan.RuleIndex+1)
	}
	if plan.TempoFactor != 0 && plan.TempoFactor != 1 {
		label += fmt.Sprintf(" + tempo %.4f", plan.TempoFactor)
	}
	return label
}

// outputDestination resolves mux.options.output_mode and re-validates
// storage.paths.output_dir in the worker (ADR-0011). The settings API already
// checks the shape, but a row can be edited directly in SQLite, and the
// EvalSymlinks-resolved vault guard is only meaningful here.
//
// replace mode returns the empty output dir; Mux then publishes in place.
func (w *Worker) outputDestination(ctx context.Context, opts settings.MuxOptions) (string, string, error) {
	mode := strings.TrimSpace(opts.OutputMode)
	if mode == "" {
		mode = settings.MuxOutputReplace
	}
	if mode != settings.MuxOutputSeparate {
		// An unknown mode is rejected by the muxer itself.
		return mode, "", nil
	}
	if w.settings == nil {
		return "", "", fmt.Errorf("%w: storage.paths is unavailable", mux.ErrOutputDir)
	}
	raw, ok, err := w.settings.Get(ctx, settings.KeyStoragePaths)
	if err != nil {
		return "", "", fmt.Errorf("syncworker: read storage.paths: %w", err)
	}
	if !ok {
		return "", "", fmt.Errorf("%w: storage.paths is not configured", mux.ErrOutputDir)
	}
	var paths settings.StoragePaths
	if err := json.Unmarshal(raw, &paths); err != nil {
		return "", "", fmt.Errorf("%w: decode storage.paths: %v", mux.ErrOutputDir, err)
	}
	if strings.TrimSpace(paths.OutputDir) == "" {
		return "", "", fmt.Errorf("%w: separate output mode requires storage.paths.output_dir", mux.ErrOutputDir)
	}
	resolved, err := resolveOutputRoot(paths.OutputDir)
	if err != nil {
		return "", "", err
	}
	// ADR-0002: never write into the Audio Vault. Compare canonical paths when
	// the vault exists, and fall back to the cleaned lexical paths otherwise.
	if strings.TrimSpace(paths.VaultDir) != "" {
		if withinDir(canonicalDir(paths.VaultDir), resolved) {
			return "", "", fmt.Errorf("%w: %s is the vault folder or inside it", mux.ErrOutputDir, resolved)
		}
	}
	// #513 defence in depth: a separate-mode mux must not write into the watch
	// tree either, or the scanner re-ingests its own output. Settings refuses
	// this lexically on save; a row edited directly in SQLite only reaches here.
	if strings.TrimSpace(paths.WatchDir) != "" {
		watch := canonicalDir(paths.WatchDir)
		if withinDir(watch, resolved) {
			return "", "", fmt.Errorf("%w: %s is the watch folder or inside it (storage.paths.watch_dir)", mux.ErrOutputDir, resolved)
		}
	}
	return settings.MuxOutputSeparate, resolved, nil
}

// canonicalDir cleans, absolutises and (when it exists) EvalSymlinks-resolves a
// configured root, so a comparison cannot be fooled by a symlinked watch or
// vault folder. An unresolvable path stays at its cleaned absolute form.
func canonicalDir(dir string) string {
	path := filepath.Clean(strings.TrimSpace(dir))
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	if canonical, err := filepath.EvalSymlinks(path); err == nil {
		path = canonical
	}
	return path
}

// resolveOutputRoot canonicalizes and checks the separate-mode destination root.
func resolveOutputRoot(dir string) (string, error) {
	abs, err := filepath.Abs(strings.TrimSpace(dir))
	if err != nil {
		return "", fmt.Errorf("%w: %s: %v", mux.ErrOutputDir, dir, err)
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("%w: %s: %v", mux.ErrOutputDir, dir, err)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", fmt.Errorf("%w: %s: %v", mux.ErrOutputDir, dir, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%w: %s is not a directory", mux.ErrOutputDir, resolved)
	}
	return resolved, nil
}

// withinDir reports whether target is root or below it.
func withinDir(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// cleanup removes {WORK_DIR}/jobs/{id}/ once a job finishes. Cleanup errors are
// logged; the job outcome is already recorded.
func (w *Worker) cleanup(jobID int64) {
	stager, err := workdir.New(w.workDir, w.store, w.settings)
	if err != nil {
		w.logf("syncworker: job %d cleanup: %v", jobID, err)
		return
	}
	if err := stager.Cleanup(jobID); err != nil {
		w.logf("syncworker: job %d cleanup: %v", jobID, err)
	}
}

// dropPreview removes a job's disposable bench samples in the background: the
// mux already published, so a slow disk must not hold the drain. Delete is
// idempotent, and the cache sweep catches anything left behind (ADR-0030).
func (w *Worker) dropPreview(jobID int64) {
	if w.previewer == nil {
		return
	}
	go func() {
		if err := w.previewer.Delete(jobID); err != nil {
			w.logf("syncworker: job %d preview cleanup: %v", jobID, err)
		}
	}()
}

// medianOffsetMS mirrors syncjob's persisted offset: the median checkpoint
// offset, rounded. An empty report yields 0 (the muxer resolves the verdict).
func medianOffsetMS(offsets []float64) int64 {
	if len(offsets) == 0 {
		return 0
	}
	sorted := append([]float64(nil), offsets...)
	sort.Float64s(sorted)
	mid := len(sorted) / 2
	median := sorted[mid]
	if len(sorted)%2 == 0 {
		median = (sorted[mid-1] + sorted[mid]) / 2
	}
	return int64(math.Round(median))
}

// stageError names the pipeline stage a job failure came from, so the failure
// line can say where the job stopped instead of only what broke. Unwrap keeps
// the mux sentinels and errRequeued reachable through errors.Is.
type stageError struct {
	stage string
	err   error
}

func (e *stageError) Error() string { return e.err.Error() }
func (e *stageError) Unwrap() error { return e.err }

// atStage tags err with the stage it failed at. A nil error stays nil.
func atStage(stage string, err error) error {
	if err == nil {
		return nil
	}
	return &stageError{stage: stage, err: err}
}

// failureStage reports the stage a job error was tagged with ("unknown" for an
// error that never passed through atStage).
func failureStage(err error) string {
	var se *stageError
	if errors.As(err, &se) {
		return se.stage
	}
	return "unknown"
}

// errorSummary shapes an error for sync_mux_jobs.error_message: one line,
// redacted, and capped at 1000 bytes as a head+tail window rather than a head
// only. The head keeps the stage prefix ("syncworker: job N transcode (rule
// 1)"); the tail keeps the tool's cause, which is what the queue row needs to
// be diagnosable (#496).
func errorSummary(err error) string {
	msg := strings.Join(strings.Fields(err.Error()), " ")
	msg = logs.Redact(msg)
	const limit = 1000
	if len(msg) <= limit {
		return msg
	}
	const head = 300
	headEnd := head
	for headEnd > 0 && !utf8.RuneStart(msg[headEnd]) {
		headEnd--
	}
	tailLen := limit - headEnd - len("…")
	tailStart := len(msg) - tailLen
	for tailStart < len(msg) && !utf8.RuneStart(msg[tailStart]) {
		tailStart++
	}
	return msg[:headEnd] + "…" + msg[tailStart:]
}
