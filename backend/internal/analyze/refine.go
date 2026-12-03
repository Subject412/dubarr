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
	// count as its flank's match. The donor slice already carries the flank's
	// offset, so a correct side is a zero-lag match.
	fineJoinToleranceMS = 500.0
	// fineJoinMatchOverlapSec and fineJoinFailOverlapSec are the calibrated
	// pre-cut margins: a left match proves more than this much of the window
	// lies before the edit, and a left fail proves less than that much. Live
	// matches run down to 2.8125 s of pre-cut audio and the highest failing row
	// is 1.656 s; the margins sit outside that transition on both sides.
	fineJoinMatchOverlapSec = 0.5
	fineJoinFailOverlapSec  = 3.5
	// fineJoinMinQuality is a sanity floor for a measured offset (silence, a
	// zeroed quality, NaN), not a separator: live matches run as low as 0.126
	// and live failures as high as 0.365.
	fineJoinMinQuality = 0.05
	// fineJoinZFloor is the correlation confidence a probe's peak needs to
	// testify, whether it sits at zero lag (a match) or at the correlator's
	// search edge (a fail). Live true matches carry MatchZ 11.137–26.752 and
	// the live true fails 5.857–8.98, so 4.0 sits below both bands; a weaker
	// peak on music or silence is no information, never a lo or hi update.
	fineJoinZFloor = 4.0
	// fineJoinBisectionProbes is the most bisection positions one join may
	// spend, whatever its control cost. The control proves the left side exists
	// and anchors every later fail; it and its retry consume the position
	// budget only, never a bisection.
	fineJoinBisectionProbes = 6
	// fineJoinMaxPositions is the control (or its retry) plus the bisections:
	// one correlated position each, eight in the worst case. A join that
	// cannot reach a ≤4 s bracket in this many is refused, not rendered coarse.
	fineJoinMaxPositions = 8
	// fineJoinJobProbeCap bounds the whole job: three joins at eight positions.
	// Beyond it an unrefined triggering join is refused.
	fineJoinJobProbeCap = 24

	// fineJoinFirstProbeID keeps probe window ids clear of every checkpoint
	// percentage (1..99): the production slicer names its files by that id.
	fineJoinFirstProbeID = 1001

	// fineJoinGuard is the parenthesised truth behind the shared
	// boundaryUnconfident prefix (see [boundaryUnconfident]).
	fineJoinGuard = "fine join placement could not narrow the join below 4 s"
)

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
// A deletion at target J of length S has no donor copy of [J, J+S], so the
// right hypothesis is untestable inside the join's bracket and is never probed.
// The edit is placed from the pre-cut side only: an 8 s window centred at p
// contains x = J − (p−4) seconds of audio that maps under the left offset. A
// calibrated one-sided bisection reads that overlap — a match proves
// x > [fineJoinMatchOverlapSec], a fail proves x < [fineJoinFailOverlapSec] —
// and moves lo to p−3.5 or hi to p−0.5. A positive control at the bracket's
// lower edge must match before the bisection is trusted; it anchors every fail
// and proves the left offset is corroborated. One quiet or failed control is
// retried a quarter window in (still pre-cut) before the join is refused; both
// correlations count against the join's positions, neither against its
// bisections. A no-information probe moves the position, never the bracket.
// Six bisections or a bracket no wider than 2 × [fineJoinSafeSec] end it, and
// the join is the bracket's midpoint.
//
// A join that could not be narrowed — or any triggering join when no prober is
// plumbed through — rejects the plan with the shared boundaryUnconfident prefix;
// it never leaves the coarse repeat for the renderer. A cancelled context is
// returned as an error, never recorded as a rejection.
func refineJoins(ctx context.Context, engine Engine, cfg Config, slicer Slicer, plan []Window,
	built *Piecewise, _ Thresholds) error {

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
		remaining := fineJoinJobProbeCap - spent
		if remaining <= 0 {
			if rejected == "" {
				rejected = fmt.Sprintf(boundaryUnconfident, at[k], fineJoinGuard)
			}
			continue
		}
		budget := fineJoinMaxPositions
		if remaining < budget {
			budget = remaining
		}
		lo, hi := join.leftCenter, join.rightCenter
		tried := map[float64]bool{lo: true}
		used := 0
		bisections := 0

		if err := ctx.Err(); err != nil {
			return fmt.Errorf("analyze: fine join placement: %w", err)
		}
		// Control: the window centred on the left flank's own anchor. Because
		// the segmenter states J ≥ lo, this window always has pre-cut audio;
		// a fail or no-info here usually means the left side is not where the
		// plan says. But one quiet control (music, silence) must not refuse an
		// exact join, so retry a quarter window in — still before the cut —
		// once before refusing. Both correlations count against the position
		// budget; neither spends a bisection.
		position := lo
		used++
		spent++
		report, err := probePosition(ctx, probeEngine, cfg, prober, slicer,
			position, join.leftOffset, fineJoinProbeSec, probeID)
		probeID++
		if err != nil {
			return err
		}
		logProbe(coarse, position, "control", lo, hi, report)
		if report.Cause != probeCauseOK {
			retry := lo + fineJoinProbeSec/4
			if used >= budget || retry >= hi || tried[retry] {
				if rejected == "" {
					rejected = fmt.Sprintf(boundaryUnconfident, at[k], fineJoinGuard)
				}
				continue
			}
			position = retry
			tried[position] = true
			used++
			spent++
			report, err = probePosition(ctx, probeEngine, cfg, prober, slicer,
				position, join.leftOffset, fineJoinProbeSec, probeID)
			probeID++
			if err != nil {
				return err
			}
			logProbe(coarse, position, "control retry", lo, hi, report)
			if report.Cause != probeCauseOK {
				if rejected == "" {
					rejected = fmt.Sprintf(boundaryUnconfident, at[k], fineJoinGuard)
				}
				continue
			}
		}

		for hi-lo > 2*fineJoinSafeSec && used < budget && bisections < fineJoinBisectionProbes {
			if err := ctx.Err(); err != nil {
				return fmt.Errorf("analyze: fine join placement: %w", err)
			}
			position, ok = nextProbePosition(lo, hi, position, tried)
			if !ok {
				break
			}
			tried[position] = true
			used++
			spent++
			bisections++
			report, err := probePosition(ctx, probeEngine, cfg, prober, slicer,
				position, join.leftOffset, fineJoinProbeSec, probeID)
			probeID++
			if err != nil {
				return err
			}
			logProbe(coarse, position, "bisection", lo, hi, report)
			switch report.Cause {
			case probeCauseOK:
				// x(p) > 0.5, so J > p−3.5: raise lo.
				lo = math.Max(lo, position-fineJoinFailOverlapSec)
			case probeCauseLag:
				// x(p) < 3.5, so J < p−0.5: lower hi.
				hi = math.Min(hi, position-fineJoinMatchOverlapSec)
			}
			// probeCauseQuality (and seek/decode that reached the logger) is no
			// information: the bracket does not move and the next position is
			// taken.
			if hi < lo {
				break // the calibration was contradicted: refuse below
			}
		}
		if hi < lo || hi-lo > 2*fineJoinSafeSec {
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

// probePosition cuts one 8 s probe centred at centre, seeking the donor at that
// position shifted by the left flank's offset. It is the only shape of probe
// the one-sided design makes: one target window, one donor seek.
func probePosition(ctx context.Context, engine Engine, cfg Config, prober Prober, slicer Slicer,
	centre, leftOffsetMS, lenSec float64, id int) (probeReport, error) {

	start := centre - lenSec/2
	_, report, err := probeFlank(ctx, engine, cfg, prober, slicer,
		start, start-leftOffsetMS/1000, lenSec, id)
	return report, err
}

// nextProbePosition chooses the next bisection position without repeating one.
// The bracket's midpoint is the first choice; after a no-information probe the
// upper half's midpoint is next, then the lower half's, so a probe that cannot
// testify still moves the schedule rather than stalling it.
func nextProbePosition(lo, hi, last float64, tried map[float64]bool) (float64, bool) {
	candidates := []float64{(lo + hi) / 2}
	if last > lo && last < hi {
		candidates = append(candidates, (last+hi)/2, (last+lo)/2)
	}
	for _, position := range candidates {
		if position > lo && position < hi && !tried[position] {
			return position, true
		}
	}
	return 0, false
}

// logProbe is one probe position's diagnostic: the bracket it was read against,
// the lag that classified it, and the echo fields that separate a decode
// failure from a short slice. MatchZ is logged and is the confidence gate for a
// match and a fail alike (see [fineJoinZFloor]).
func logProbe(coarse, position float64, role string, lo, hi float64, report probeReport) {
	slog.Default().Info("analyze: fine join probe",
		"boundary_sec", coarse, "probe_sec", position, "role", role,
		"lo_sec", lo, "hi_sec", hi,
		"cause", report.Cause,
		"quality", report.Quality, "offset_ms", report.OffsetMS, "match_z", report.MatchZ,
		"target_seek_sec", report.TargetSeekSec, "donor_seek_sec", report.DonorSeekSec,
		"error", report.Error,
		"analyzed_len_sec", report.AnalyzedLenSec,
		"engine_start_sec", report.EngineStartSec,
		"slice_len_sec", report.SliceLenSec,
		"target", report.TargetBase, "donor", report.DonorBase)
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
	// probeCauseQuality: no information — the correlation was below the
	// [fineJoinMinQuality] sanity floor, its lag was not a finite number, or
	// the peak — at zero lag or at the search edge — fell below
	// [fineJoinZFloor]. The raw quality and z in the log separate the three.
	probeCauseQuality probeCause = "quality"
	// probeCauseLag: a confident peak further than [fineJoinToleranceMS] from
	// zero, so this window is not on the pre-cut side (a window wholly inside
	// the deleted span lands at the search edge).
	probeCauseLag probeCause = "lag"
	// probeCauseOK: a usable zero-lag match.
	probeCauseOK probeCause = "ok"
)

// probeReport is one flank probe's diagnostic. Quality and OffsetMS are NaN
// when the probe never produced a measurement (a seek or decode failure), so an
// unmeasured field is never mistaken for a measured zero. The remaining fields
// are the evidence a log line needs to tell a seek failure from a decode
// failure from a short echo.
type probeReport struct {
	Cause    probeCause
	Quality  float64
	OffsetMS float64
	// MatchZ is the engine's correlation statistic. A peak below
	// [fineJoinZFloor] — at zero lag or at the search edge — is a coincidence,
	// not evidence either way.
	MatchZ        float64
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

// probeResultCause classifies a completed probe by its lag, not its quality.
// A measured result (finite lag, quality at or above [fineJoinMinQuality]) must
// also carry the confidence of [fineJoinZFloor] before it testifies: within
// [fineJoinToleranceMS] it is a match, beyond it a fail at the correlator's
// search edge. Anything weaker or unmeasured is no information: the live 0.126
// and 0.365 rows prove quality cannot separate the two, and a quiet peak cannot
// be told from a coincidence on music or silence — a quiet edge peak must not
// lower hi, just as a quiet zero-lag peak must not raise lo.
func probeResultCause(result sync.Result) probeCause {
	offset := result.OffsetMS
	switch {
	case math.IsNaN(offset), math.IsInf(offset, 0),
		math.IsNaN(result.CorrelationQuality), result.CorrelationQuality < fineJoinMinQuality:
		return probeCauseQuality
	case math.IsNaN(result.MatchZ), result.MatchZ < fineJoinZFloor:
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
// refuses, a short echo, an unmeasured, weak or off-tolerance peak — is an
// unusable probe: false, no error. Only a cancelled context is an error, because
// that is the job ending rather than the material refusing.
func probeFlank(ctx context.Context, engine Engine, cfg Config, prober Prober, slicer Slicer,
	targetFilmSec, donorFilmSec, lenSec float64, id int) (bool, probeReport, error) {

	report := probeReport{
		Cause:          probeCauseSeek,
		Quality:        math.NaN(),
		OffsetMS:       math.NaN(),
		MatchZ:         math.NaN(),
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
	report.MatchZ = result.MatchZ
	report.Cause = probeResultCause(result)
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
