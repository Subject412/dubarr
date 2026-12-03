package analyze

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"path/filepath"

	"github.com/Subject412/dubarr/backend/internal/sync"
)

// Fine join placement (#248): where a re-cut's deletion join was measured only
// to the midpoint of two confident checkpoints, and that midpoint is too coarse
// to render.
//
// The segmenter places a join between the two raw flanks it may testify about.
// With a 45 s grid that midpoint can be 22.5 s from the edit, and a deletion
// rendered at a join 15 s early repeats the last 15 s of the run before it and
// drops the 15 s after it. A denser global grid is the wrong answer — it is a
// cost on every job for a handful of joins — so this file narrows one join at a
// time with a handful of short probes, and refuses the plan when it cannot.
//
// Nothing here re-runs the dense plan, changes a window, offset or threshold,
// or touches the render: it moves [Boundary.AtSec] before [Piecewise.tileToFilm]
// exactly as the coarse position would have moved, and states the smaller
// uncertainty it actually measured.

const (
	// fineJoinSafeSec is the largest coarse uncertainty a join may keep without
	// a probe: a midpoint 4 s from the edit is inside the owner's 2–5 s budget.
	fineJoinSafeSec = 4.0
	// fineJoinProbeSec is the length of one probe window. Half of it is the
	// bracket a probe that contains the edit can prove, so it is also the
	// final resolution.
	fineJoinProbeSec = 8.0
	// fineJoinToleranceMS is how far a probe's lag may sit from zero and still
	// count as that flank's match. The donor slice already carries the flank's
	// offset, so a correct side is a zero-lag match.
	fineJoinToleranceMS = 500.0
	// fineJoinQualityFloor is the probe's own confidence floor. A homogeneous
	// 8 s window measured 0.208–0.280 on the live media, while the windows
	// straddling the edit measured 0.126–0.160; the floor sits between them so
	// an unusable window can never be read as a side.
	fineJoinQualityFloor = 0.18
	// fineJoinMaxProbes is the most bracket positions one join may spend.
	fineJoinMaxProbes = 6
	// fineJoinJobProbeCap bounds the whole job: four joins at six positions, or
	// fewer each. Beyond it an unrefined triggering join is refused.
	fineJoinJobProbeCap = 24

	// fineJoinFirstProbeID keeps probe window ids clear of every checkpoint
	// percentage (1..99): the production slicer names its files by that id.
	fineJoinFirstProbeID = 1001

	// fineJoinGuard is the parenthesised truth behind the shared
	// boundaryUnconfident prefix (see [boundaryUnconfident]).
	fineJoinGuard = "fine join placement could not narrow the join below 4 s"
)

// fineJoinFractions is the fixed position schedule, as fractions of the current
// bracket: the midpoint first (the coarse join itself), then the quarters, then
// the eighths. The midpoint and quarters are the positions the first live probe
// run used; the eighths are the fallback when an earlier probe is mixed and
// carries no information. The fractions never repeat for one bracket.
var fineJoinFractions = [...]float64{0.5, 0.25, 0.75, 0.125, 0.875, 0.375, 0.625}

// Prober cuts one short probe with an explicit donor seek. Analyze uses it only
// for fine join placement; the production implementation is *windowSlicer.
//
// targetFilmSec and donorFilmSec are the starts of the two slices on their own
// timelines, so the probe window may straddle the join without the two sides
// sharing one position. id names the probe's files (it is never a checkpoint
// percentage). A returned error is an unusable probe, unless ctx is done.
type Prober interface {
	Probe(ctx context.Context, targetFilmSec, donorFilmSec, lenSec float64, id int) (Window, Slice, error)
}

// fineJoinTriggers reports whether one surviving join needs a probe.
//
// The trigger is the repeat/drop risk and nothing else: a deletion (positive
// step) whose flanks are too far apart for the midpoint to be safe, with no gap
// and no excused straddler — those two shapes already carry a measured
// position. An insertion is negative-step (the post run starts later in the
// donor, so the render skips the extra scene cleanly) and does not trigger.
func fineJoinTriggers(j joinEvidence, uncertaintySec float64) bool {
	return !j.excused && j.gap == 0 &&
		j.rightOffset-j.leftOffset > 0 &&
		uncertaintySec > fineJoinSafeSec
}

// refineJoins narrows every triggering join of an accepted plan and re-checks
// the side lengths against the moved positions. It is the only place a plan
// accepted by [BuildSegments] can become rejected.
//
// The bracket starts as the two flank centres. Each probe cuts an
// fineJoinProbeSec target slice centred on a scheduled fraction of the bracket
// and two donor slices at that flank's offset. A side counts only when it is
// *homogeneous* — quality at or above [fineJoinQualityFloor] and lag within
// [fineJoinToleranceMS]. A window with both flanks matching contains the edit,
// so the probe window itself narrows the bracket; a window with neither
// matching (the live mixed windows) carries no information. A homogeneous left
// moves the bracket's lower edge to the probe's right edge, a homogeneous right
// moves its upper edge to the probe's left edge, and a no-information probe
// leaves the bracket for the next fraction. Six positions or a bracket no wider
// than 2 × [fineJoinSafeSec] end it.
//
// A join that could not be narrowed — or any triggering join when no prober is
// plumbed through — rejects the plan with the shared boundaryUnconfident prefix;
// it never leaves the coarse repeat for the renderer. A cancelled context is
// returned as an error, never recorded as a rejection.
func refineJoins(ctx context.Context, engine Engine, cfg Config, slicer Slicer, plan []Window,
	built *Piecewise, th Thresholds) error {

	if built == nil || !built.accepted() || len(built.joins) == 0 {
		return nil
	}
	if len(plan) == 0 {
		return nil
	}
	policy := cfg.Piecewise.Normalised()
	prober := cfg.Prober
	if prober == nil {
		if p, ok := slicer.(Prober); ok {
			prober = p
		}
	}
	probeEngine, ok := cfg.engineFor(TechniqueWaveform)
	if !ok {
		probeEngine = engine
	}
	// The same lower bound [BuildSegments] uses for the last side: the end of
	// the last planned window, not the film's duration (which Analyze knows but
	// the segmenter never did).
	filmEnd := plan[len(plan)-1].FilmStartSec + plan[len(plan)-1].LenSec

	at := make([]float64, len(built.joins))
	uncertainty := make([]float64, len(built.joins))
	for k := range built.joins {
		at[k] = joinAt(built.joins[k])
		uncertainty[k] = (built.joins[k].rightCenter - built.joins[k].leftCenter) / 2
	}

	probeID := fineJoinFirstProbeID
	spent := 0
	refined := false
	rejected := ""
	for k := range built.joins {
		join := built.joins[k]
		if !fineJoinTriggers(join, uncertainty[k]) {
			continue
		}
		if prober == nil || probeEngine == nil {
			if rejected == "" {
				rejected = fmt.Sprintf(boundaryUnconfident, at[k], fineJoinGuard)
			}
			continue
		}
		coarse := at[k]
		budget := fineJoinMaxProbes
		if remaining := fineJoinJobProbeCap - spent; remaining < budget {
			budget = remaining
		}
		lo, hi := join.leftCenter, join.rightCenter
		used := 0
		for used < budget && hi-lo > 2*fineJoinSafeSec {
			if err := ctx.Err(); err != nil {
				return fmt.Errorf("analyze: fine join placement: %w", err)
			}
			fraction := fineJoinFractions[used%len(fineJoinFractions)]
			centre := lo + (hi-lo)*fraction
			start := centre - fineJoinProbeSec/2
			used++
			spent++

			leftSeek := start - join.leftOffset/1000
			rightSeek := start - join.rightOffset/1000

			leftOK, leftProbe, err := probeFlank(ctx, probeEngine, cfg, prober, slicer,
				start, leftSeek, fineJoinProbeSec, probeID, th)
			probeID++
			if err != nil {
				return err
			}
			rightOK, rightProbe, err := probeFlank(ctx, probeEngine, cfg, prober, slicer,
				start, rightSeek, fineJoinProbeSec, probeID, th)
			probeID++
			if err != nil {
				return err
			}

			slog.Default().Info("analyze: fine join probe",
				"boundary_sec", coarse, "probe_sec", centre, "fraction", fraction,
				"left", leftOK, "right", rightOK, "lo_sec", lo, "hi_sec", hi,
				"left_cause", leftProbe.Cause, "right_cause", rightProbe.Cause,
				"left_quality", leftProbe.Quality, "right_quality", rightProbe.Quality,
				"left_offset_ms", leftProbe.OffsetMS, "right_offset_ms", rightProbe.OffsetMS,
				"left_target_seek_sec", leftProbe.TargetSeekSec,
				"left_donor_seek_sec", leftProbe.DonorSeekSec,
				"right_target_seek_sec", rightProbe.TargetSeekSec,
				"right_donor_seek_sec", rightProbe.DonorSeekSec,
				"left_error", leftProbe.Error,
				"left_analyzed_len_sec", leftProbe.AnalyzedLenSec,
				"left_engine_start_sec", leftProbe.EngineStartSec,
				"left_slice_len_sec", leftProbe.SliceLenSec,
				"left_target", leftProbe.TargetBase, "left_donor", leftProbe.DonorBase,
				"right_error", rightProbe.Error,
				"right_analyzed_len_sec", rightProbe.AnalyzedLenSec,
				"right_engine_start_sec", rightProbe.EngineStartSec,
				"right_slice_len_sec", rightProbe.SliceLenSec,
				"right_target", rightProbe.TargetBase, "right_donor", rightProbe.DonorBase)
			switch {
			case leftOK && rightOK:
				// Both flanks matching proves the edit is inside this 8 s
				// window: the window itself is the bracket, and its half-width
				// is the safe bound. This is the only use of a mixed window —
				// it is never taken as either side's edge.
				lo = math.Max(lo, centre-fineJoinProbeSec/2)
				hi = math.Min(hi, centre+fineJoinProbeSec/2)
			case leftOK:
				lo = math.Max(lo, centre+fineJoinProbeSec/2)
			case rightOK:
				hi = math.Min(hi, centre-fineJoinProbeSec/2)
			}
			// Neither flank matching is an unusable probe: it carries no
			// information and the next scheduled fraction is taken.
		}
		if hi-lo > 2*fineJoinSafeSec {
			if rejected == "" {
				rejected = fmt.Sprintf(boundaryUnconfident, at[k], fineJoinGuard)
			}
			continue
		}
		at[k] = (lo + hi) / 2
		uncertainty[k] = (hi - lo) / 2
		refined = true
		slog.Default().Info("analyze: fine join placed",
			"coarse_sec", coarse, "at_sec", at[k],
			"uncertainty_sec", uncertainty[k], "positions", used)
	}

	// The moved joins are what the report and the render will use, accepted or
	// not: they are the measurement that was made, not a guess left alongside.
	for k := range built.Boundaries {
		built.Boundaries[k].AtSec = at[k]
		built.Boundaries[k].UncertaintySec = uncertainty[k]
	}
	for k := range built.Segments {
		if k > 0 {
			built.Segments[k].StartSec = built.Boundaries[k-1].AtSec
		}
		if k < len(built.Boundaries) {
			built.Segments[k].EndSec = built.Boundaries[k].AtSec
		}
	}

	// A refined join can shorten a side that the coarse measurement accepted;
	// that is the honest rejection, and it names the side like every other
	// length refusal.
	if rejected == "" && refined {
		rejected = fineJoinSideReason(at, filmEnd, policy.MinSegmentSec)
	}
	if rejected != "" {
		built.RejectedReason = rejected
	}
	return nil
}

// fineJoinSideReason re-applies the length rule to the refined positions: a
// side is the film between its neighbouring joins (0 and the last planned
// window's end at the outer edges).
func fineJoinSideReason(at []float64, filmEnd, minSegmentSec float64) string {
	for k := range at {
		before := at[k]
		if k > 0 {
			before = at[k] - at[k-1]
		}
		after := filmEnd - at[k]
		if k+1 < len(at) {
			after = at[k+1] - at[k]
		}
		var reason string
		switch {
		case before < minSegmentSec && after < minSegmentSec:
			reason = fmt.Sprintf("both sides are shorter than %g s of film", minSegmentSec)
		case before < minSegmentSec:
			reason = fmt.Sprintf("%s is shorter than %g s of film", sideBefore, minSegmentSec)
		case after < minSegmentSec:
			reason = fmt.Sprintf("%s is shorter than %g s of film", sideAfter, minSegmentSec)
		}
		if reason != "" {
			return fmt.Sprintf(boundaryUnconfident, at[k], reason)
		}
	}
	return ""
}

// probeCause names why one flank probe did or did not testify. The strings are
// stable so a lab log can be grepped; they classify, they do not replace the
// raw quality and lag logged beside them.
type probeCause string

const (
	// probeCauseSeek: the slice could not be cut (a seek past a file edge, an
	// invalid position), or the position was already unusable.
	probeCauseSeek probeCause = "seek"
	// probeCauseDecode: the cut was made but the engine refused it (a decode
	// error, a short echo).
	probeCauseDecode probeCause = "decode"
	// probeCauseQuality: the correlation was too weak, or its lag was not a
	// finite number. The two share [probeFlank]'s floor check; the raw quality
	// in the log tells them apart.
	probeCauseQuality probeCause = "quality"
	// probeCauseLag: the peak was trustworthy but further than
	// [fineJoinToleranceMS] from zero, so this flank does not own the window.
	probeCauseLag probeCause = "lag"
	// probeCauseOK: a trustworthy zero-lag match.
	probeCauseOK probeCause = "ok"
)

// probeReport is one flank probe's diagnostic. Quality and OffsetMS are NaN
// when the probe never produced a measurement (a seek or decode failure), so an
// unmeasured field is never mistaken for a measured zero. The remaining fields
// are the evidence a log line needs to tell a seek failure from a decode
// failure from a short echo.
type probeReport struct {
	Cause         probeCause
	Quality       float64
	OffsetMS      float64
	TargetSeekSec float64
	DonorSeekSec  float64
	// Error is the failure that kept this probe from testifying, if any.
	Error error
	// AnalyzedLenSec, EngineStartSec and SliceLenSec are the engine's echo and
	// the slice it was handed: together they show a `decode` cause was the echo
	// check rather than the engine.
	AnalyzedLenSec float64
	EngineStartSec float64
	SliceLenSec    float64
	// TargetBase and DonorBase are the probe's file names, no directories.
	TargetBase string
	DonorBase  string
}

// probeResultCause classifies a completed probe. Only a homogeneous side counts:
// quality at or above [fineJoinQualityFloor] and a lag within
// [fineJoinToleranceMS]. It is pure: the caller still decides the boolean, and
// the answer is exactly the branch it would have taken.
func probeResultCause(result sync.Result, th Thresholds) probeCause {
	offset := result.OffsetMS
	floor := fineJoinQualityFloor
	if th.LowQuality > floor {
		floor = th.LowQuality
	}
	switch {
	case result.CorrelationQuality < floor,
		math.IsNaN(offset), math.IsInf(offset, 0):
		return probeCauseQuality
	case abs(offset) > fineJoinToleranceMS:
		return probeCauseLag
	default:
		return probeCauseOK
	}
}

// probeFlank cuts one flank's probe and reports whether it matched at zero lag,
// with a diagnostic naming why it did or did not. Anything that keeps the probe
// from testifying — a seek before the head of a file, a decode the frame gate
// refuses, a short echo, a weak or off-tolerance peak — is an unusable probe:
// false, no error. Only a cancelled context is an error, because that is the
// job ending rather than the material refusing.
func probeFlank(ctx context.Context, engine Engine, cfg Config, prober Prober, slicer Slicer,
	targetFilmSec, donorFilmSec, lenSec float64, id int, th Thresholds) (bool, probeReport, error) {

	report := probeReport{
		Cause:          probeCauseSeek,
		Quality:        math.NaN(),
		OffsetMS:       math.NaN(),
		AnalyzedLenSec: math.NaN(),
		TargetSeekSec:  targetFilmSec,
		DonorSeekSec:   donorFilmSec,
	}
	if targetFilmSec < 0 || donorFilmSec < 0 ||
		math.IsNaN(targetFilmSec) || math.IsNaN(donorFilmSec) {
		return false, report, nil
	}
	w, slice, err := prober.Probe(ctx, targetFilmSec, donorFilmSec, lenSec, id)
	if err != nil {
		report.Error = err
		return false, report, probeFailure(ctx, err, report)
	}
	defer releaseProbe(prober, slicer, w)
	report.EngineStartSec = slice.EngineStartSec
	report.SliceLenSec = slice.LenSec
	report.TargetBase = filepath.Base(slice.TargetPath)
	report.DonorBase = filepath.Base(slice.DonorPath)

	result, err := runProbeJob(ctx, engine, cfg, slice)
	if err != nil {
		report.Cause = probeCauseDecode
		report.Error = err
		return false, report, probeFailure(ctx, err, report)
	}
	report.AnalyzedLenSec = result.Analyzed.Len
	report.Quality = result.CorrelationQuality
	report.OffsetMS = result.OffsetMS
	report.Cause = probeResultCause(result, th)
	return report.Cause == probeCauseOK, report, nil
}

// probeFailure separates "the job is ending" from "this probe cannot testify",
// and records on the unusable-probe line which cause and which seeks it was.
func probeFailure(ctx context.Context, err error, report probeReport) error {
	if ctx.Err() != nil {
		return fmt.Errorf("analyze: fine join placement: %w", ctx.Err())
	}
	slog.Default().Debug("analyze: probe unusable",
		"cause", report.Cause,
		"target_seek_sec", report.TargetSeekSec,
		"donor_seek_sec", report.DonorSeekSec,
		"quality", report.Quality, "offset_ms", report.OffsetMS,
		"error", err)
	return nil
}

// releaseProbe removes a probe's files. The prober is normally the slicer too;
// the separated form covers a caller that sets Config.Prober alone.
func releaseProbe(prober Prober, slicer Slicer, w Window) {
	if rel, ok := prober.(interface{ Release(Window) }); ok {
		rel.Release(w)
		return
	}
	if slicer != nil {
		slicer.Release(w)
	}
}

// runProbeJob is [runJob] for a short probe: the same engine, the same
// per-job budget, the same echo check, but the search bound is twice the probe
// length (a probe asks "is the edit inside this window", so the engine must be
// able to reach either half) rather than the analysed slice's length.
//
// The echo slack matches the frame gate's 1 % (window_decode.go's verifyWindow)
// instead of one sample. A probe is decoded as pre-roll + probe length, so a
// frame-gate-legal decode 10 ms short of a 10 s file left the engine reading
// 7.99 s of an 8 s probe, which the one-sample check called a decode failure:
// that was the silent NaN `decode` on the live 180 s join. A slice that really
// lost its audio — half length — is still far below the slack and fails.
func runProbeJob(ctx context.Context, engine Engine, cfg Config, slice Slice) (sync.Result, error) {
	if slice.LenSec <= 0 {
		return sync.Result{}, fmt.Errorf("analyze: probe slice length %v is not positive", slice.LenSec)
	}
	search := 2 * slice.LenSec
	job := sync.Job{
		TargetPath:    slice.TargetPath,
		DonorPath:     slice.DonorPath,
		SliceStartSec: slice.EngineStartSec,
		SliceLenSec:   slice.LenSec,
		WindowSec:     &search,
	}
	jobCtx, cancel := context.WithTimeout(ctx, JobTimeout(cfg))
	defer cancel()

	result, err := engine.Run(jobCtx, job)
	if err != nil {
		return sync.Result{}, err
	}
	slack := math.Max(1.0/analysisSampleRate, 0.01*(slice.EngineStartSec+slice.LenSec))
	if result.Analyzed.Len < slice.LenSec-slack {
		return sync.Result{}, fmt.Errorf("%w: analyzed.len %.6f s, probe %.6f s",
			ErrShortWindow, result.Analyzed.Len, slice.LenSec)
	}
	return result, nil
}
