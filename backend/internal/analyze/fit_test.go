package analyze

import (
	"math"
	"testing"
)

// fitWindows builds the settled checkpoint plan for a film of the given length.
//
// FitTimeline measures against [Window.FilmStartSec] — the window's position in
// the film, which is also what the report publishes as slice_start_sec — so a
// fixture generates its offsets from the windows it hands in, never from the
// percentage the window was planned at.
func fitWindows(t *testing.T, durationSec float64) []Window {
	t.Helper()
	timing := Timing{
		Target: SourceTiming{DurationSec: durationSec, OriginKnown: true},
		Donor:  SourceTiming{DurationSec: durationSec, OriginKnown: true},
	}
	plan, err := PlanWindows(timing, DefaultCheckpointPositionsPct, 190)
	if err != nil {
		t.Fatalf("PlanWindows: %v", err)
	}
	if len(plan) != len(DefaultCheckpointPositionsPct) {
		t.Fatalf("plan length = %d, want %d", len(plan), len(DefaultCheckpointPositionsPct))
	}
	return plan
}

// rampOffsets is the offset a drift of slopeMSPerSec and interceptMS produces at
// every window's film position: offset(t) = intercept + slope*t.
func rampOffsets(windows []Window, slopeMSPerSec, interceptMS float64) []float64 {
	offsets := make([]float64, len(windows))
	for i, w := range windows {
		offsets[i] = interceptMS + slopeMSPerSec*w.FilmStartSec
	}
	return offsets
}

// TestFitTimelineConstant: a flat timeline with decode jitter is a constant
// shift, not a sloped line, and nothing to stretch.
func TestFitTimelineConstant(t *testing.T) {
	windows := fitWindows(t, 5400)
	offsets := []float64{1200, 1205, 1195, 1202, 1198, 1201}

	fit := FitTimeline(windows, offsets, fillQualities(len(offsets), 0.9), nil, DefaultThresholds)
	if fit.Shape != ShapeConstant {
		t.Fatalf("shape = %q (slope %v, R2 %v), want %q",
			fit.Shape, fit.SlopeMSPerSec, fit.R2, ShapeConstant)
	}
	if abs(fit.SlopeMSPerSec) >= 1 {
		t.Fatalf("slope = %v ms/s, want < 1 for a flat timeline", fit.SlopeMSPerSec)
	}
	if fit.R2 < DefaultThresholds.FitR2Min {
		t.Fatalf("R2 = %v, want >= %v", fit.R2, DefaultThresholds.FitR2Min)
	}
	if fit.TempoFactor != 0 {
		t.Fatalf("tempo factor = %v, want 0: a constant shift is not a drift", fit.TempoFactor)
	}
	if fit.Points != len(offsets) {
		t.Fatalf("points = %d, want %d", fit.Points, len(offsets))
	}
	if math.Abs(fit.InterceptMS-1200) > 20 {
		t.Fatalf("intercept = %v ms, want ~1200", fit.InterceptMS)
	}
}

// TestFitTimelineDriftRecoversTempoFactor is the 25.000 -> 23.976 fps case: the
// fit must return the slope the fixture was built from and the atempo factor
// that removes it. The factor is BELOW 1 on purpose: a positive offset slope
// means the donor runs fast, so the correction is a slow-down — 1 + slope/1000
// would stretch it further and double the drift. TempoApplied stays false —
// analyze never sets it, because it does not know whether an encode path exists.
func TestFitTimelineDriftRecoversTempoFactor(t *testing.T) {
	windows := fitWindows(t, 5400)
	offsets := rampOffsets(windows, 40.96, -340)

	fit := FitTimeline(windows, offsets, fillQualities(len(offsets), 0.9), nil, DefaultThresholds)
	if fit.Shape != ShapeDrift {
		t.Fatalf("shape = %q (slope %v, R2 %v), want %q", fit.Shape, fit.SlopeMSPerSec, fit.R2, ShapeDrift)
	}
	if math.Abs(fit.SlopeMSPerSec-40.96) >= 0.2 {
		t.Fatalf("slope = %v ms/s, want 40.96", fit.SlopeMSPerSec)
	}
	if math.Abs(fit.TempoFactor-0.95904) >= 2e-4 {
		t.Fatalf("tempo factor = %v, want 0.95904", fit.TempoFactor)
	}
	if fit.TempoFactor >= 1 {
		t.Fatalf("tempo factor = %v for a positive slope, want < 1: a fast dub is slowed, never stretched",
			fit.TempoFactor)
	}
	if fit.TempoApplied {
		t.Fatal("TempoApplied = true, want false: analyze must never claim the encode happened")
	}
	if math.Abs(fit.InterceptMS-(-340)) > 0.2 {
		t.Fatalf("intercept = %v ms, want -340", fit.InterceptMS)
	}
}

// TestFitTimelineCutAtTheSplit is the shape a drift must never be mistaken for:
// two flat halves 2.5 s apart. The split is known to lie between the 40 % and
// 55 % windows, so the boundary is the midpoint of that gap with half the gap
// as its uncertainty.
func TestFitTimelineCutAtTheSplit(t *testing.T) {
	windows := fitWindows(t, 5400)
	offsets := []float64{-1200, -1195, -1205, 1300, 1295, 1305}

	fit := FitTimeline(windows, offsets, fillQualities(len(offsets), 0.9), nil, DefaultThresholds)
	if fit.Shape != ShapeCut {
		t.Fatalf("shape = %q (slope %v, R2 %v), want %q", fit.Shape, fit.SlopeMSPerSec, fit.R2, ShapeCut)
	}
	if fit.TempoFactor != 0 {
		t.Fatalf("tempo factor = %v, want 0: a cut is not a drift", fit.TempoFactor)
	}
	low, high := windows[2].FilmStartSec, windows[3].FilmStartSec
	if fit.CutAtSec <= low || fit.CutAtSec >= high {
		t.Fatalf("cut at %v s, want strictly between the neighbouring windows %v and %v s",
			fit.CutAtSec, low, high)
	}
	if math.Abs(fit.CutUncertaintySec-(high-low)/2) > 1e-9 {
		t.Fatalf("cut uncertainty = %v s, want half the gap %v s", fit.CutUncertaintySec, (high-low)/2)
	}
	if fit.RateSuspect {
		t.Fatal("RateSuspect = true for a real cut: a re-cut is never a rate difference")
	}
}

// TestFitTimelineMixedWhenTheLineDoesNotHold: offsets with neither a line nor a
// single step behind them. The fixture is fixed, not random, so the verdict is
// reproducible.
func TestFitTimelineMixedWhenTheLineDoesNotHold(t *testing.T) {
	windows := fitWindows(t, 5400)
	offsets := []float64{912, -1503, 421, 1187, -640, 1902}

	fit := FitTimeline(windows, offsets, fillQualities(len(offsets), 0.9), nil, DefaultThresholds)
	if fit.Shape != ShapeMixed {
		t.Fatalf("shape = %q (slope %v, R2 %v), want %q", fit.Shape, fit.SlopeMSPerSec, fit.R2, ShapeMixed)
	}
	if fit.TempoFactor != 0 {
		t.Fatalf("tempo factor = %v, want 0 for a timeline no line explains", fit.TempoFactor)
	}
	if fit.RateSuspect {
		t.Fatal("RateSuspect = true for a non-monotonic mix: it must park for review, not be failed as a rate difference")
	}
}

// TestFitTimelineLivePALReport pins the stored shrek2/pal row that published a
// constant offset from a ramped timeline. Only three of its six checkpoints
// clear the 0.20 drift floor, so the correction gate cannot confirm a rate;
// the trusted six-point line is still monotonic and above the slope floor, so
// the fit must refuse with RateSuspect rather than report a drift or a factor.
// MaxResidualMS mirrors the live report's seconds-wide miss (2885.69 ms).
func TestFitTimelineLivePALReport(t *testing.T) {
	starts := []float64{0, 48.8575, 135.172, 221.486375, 307.800875, 385.429875}
	offsets := []float64{-23680, -19100, -12860, -11100, -7720, -7720}
	qualities := []float64{0.342, 0.206, 0.191, 0.203, 0.121, 0.132}
	matchZ := []float64{5.238, 4.053, 3.910, 3.671, 5.996, 5.072}

	windows := make([]Window, len(starts))
	for i, start := range starts {
		windows[i] = Window{FilmStartSec: start}
	}

	fit := FitTimeline(windows, offsets, qualities, matchZ, DefaultThresholds)
	if fit.Shape == ShapeDrift {
		t.Fatalf("shape = %q (slope %v, R2 %v), want anything but %q: the line misses its own checkpoints",
			fit.Shape, fit.SlopeMSPerSec, fit.R2, ShapeDrift)
	}
	if fit.TempoFactor != 0 {
		t.Fatalf("tempo factor = %v, want 0: an unconfirmed rate must not authorise an encode", fit.TempoFactor)
	}
	if !fit.RateSuspect {
		t.Fatalf("RateSuspect = false for the live PAL ramp (slope %v, max residual %v ms); want a refusal",
			fit.SlopeMSPerSec, fit.MaxResidualMS)
	}
	if fit.MaxResidualMS <= 2000 {
		t.Fatalf("max residual = %v ms, want > 2000: the live fit misses its checkpoints by seconds",
			fit.MaxResidualMS)
	}
}

// TestFitTimelineInsufficientBelowThreePoints: two checkpoints still report the
// line they define, but the shape says the sample is too small to classify.
func TestFitTimelineInsufficientBelowThreePoints(t *testing.T) {
	windows := fitWindows(t, 5400)[:2]
	offsets := []float64{-340, -300}

	fit := FitTimeline(windows, offsets, fillQualities(len(offsets), 0.9), nil, DefaultThresholds)
	if fit.Shape != ShapeInsufficient {
		t.Fatalf("shape = %q, want %q", fit.Shape, ShapeInsufficient)
	}
	if fit.Points != 2 {
		t.Fatalf("points = %d, want 2", fit.Points)
	}
	if math.IsNaN(fit.SlopeMSPerSec) || math.IsInf(fit.SlopeMSPerSec, 0) {
		t.Fatalf("slope = %v, want a finite number even below three points", fit.SlopeMSPerSec)
	}
	if fit.TempoFactor != 0 {
		t.Fatalf("tempo factor = %v, want 0", fit.TempoFactor)
	}
}

// TestFitTimelineIgnoresAnUnconfidentPoint: one checkpoint the engine did not
// trust cannot bend the trend it is supposed to be measured against. It sits
// 3 s off the line and below the quality floor, so the fit must drop it and
// report the five that are left.
func TestFitTimelineIgnoresAnUnconfidentPoint(t *testing.T) {
	windows := fitWindows(t, 5400)
	offsets := rampOffsets(windows, 40.96, -340)
	offsets[4] += 3000
	qualities := fillQualities(len(offsets), 0.9)
	qualities[4] = 0.04 // below LowQualityThreshold, and no z to outvote it

	fit := FitTimeline(windows, offsets, qualities, nil, DefaultThresholds)
	if fit.Points != len(offsets)-1 {
		t.Fatalf("points = %d, want %d: the unconfident checkpoint must not be fitted", fit.Points, len(offsets)-1)
	}
	if math.Abs(fit.SlopeMSPerSec-40.96) >= 0.2 {
		t.Fatalf("slope = %v ms/s, want the drift's 40.96, not the outlier's", fit.SlopeMSPerSec)
	}
	if fit.Shape != ShapeDrift {
		t.Fatalf("shape = %q (slope %v, R2 %v), want %q", fit.Shape, fit.SlopeMSPerSec, fit.R2, ShapeDrift)
	}
}

// TestFitTimelineOutlierDoesNotMoveTheSlope reuses the fallback fixture's spike:
// one window 1.14 s off a flat timeline. A least-squares line would take the
// bait; the robust one must stay flat.
func TestFitTimelineOutlierDoesNotMoveTheSlope(t *testing.T) {
	windows := fitWindows(t, 5400)
	offsets := []float64{-340, -340, 800, -340, -340, -340}

	fit := FitTimeline(windows, offsets, fillQualities(len(offsets), 0.9), nil, DefaultThresholds)
	if abs(fit.SlopeMSPerSec) >= 1 {
		t.Fatalf("slope = %v ms/s, want < 1: one spike must not define the trend", fit.SlopeMSPerSec)
	}
	if fit.Shape == ShapeDrift {
		t.Fatalf("shape = %q, want anything but %q for a single spike", fit.Shape, ShapeDrift)
	}
}

// TestTempoFactorForRejectsOutOfRange pins the encoder's own range and the
// direction of the correction: atempo honours 0.5..2.0 (transcode.ValidateTempo),
// which with factor = 1 - slope/1000 is slopes of -1000..+500 ms/s. One step
// past either end must be refused rather than clamped, and a positive slope —
// a dub that runs fast — must land BELOW 1, because it has to be slowed.
func TestTempoFactorForRejectsOutOfRange(t *testing.T) {
	for _, tc := range []struct {
		slope  float64
		factor float64
		ok     bool
	}{
		// Terms of factor = 1 - slope/1000 that fall outside atempo's
		// 0.5..2.0, plus the zero slope, which corrects nothing.
		{slope: 600, ok: false},
		{slope: -1200, ok: false},
		{slope: 0, ok: false},
		// The 25.000 -> 23.976 fps pair, in both directions: a positive
		// slope is a fast dub and a factor below 1.
		{slope: 40.96, factor: 0.95904, ok: true},
		{slope: -40.96, factor: 1.04096, ok: true},
	} {
		got, ok := tempoFactorFor(tc.slope)
		if ok != tc.ok {
			t.Fatalf("tempoFactorFor(%v) = %v/%v, want %v/%v", tc.slope, got, ok, tc.factor, tc.ok)
		}
		if !tc.ok {
			if got != 0 {
				t.Fatalf("tempoFactorFor(%v) = %v/false, want 0/false outside atempo's 0.5..2.0", tc.slope, got)
			}
			continue
		}
		if math.Abs(got-tc.factor) > 1e-9 {
			t.Fatalf("tempoFactorFor(%v) = %v, want %v", tc.slope, got, tc.factor)
		}
	}
}

// TestTempoFactorForMatchesTheFramesPerSecondRatio ties the formula to the
// physical case it exists for. A 25.000 fps dub against a 23.976 fps target
// advances 23.976/25 of a second per target second, so the offset grows by
// (1 - 23.976/25) * 1000 ms/s and the correction that removes it is exactly
// that duration ratio — below 1, a slow-down. This is the one number a wrong
// sign cannot be caught on elsewhere: transcode.Verify expects duration/f,
// which a wrongly-signed factor satisfies just as well.
func TestTempoFactorForMatchesTheFramesPerSecondRatio(t *testing.T) {
	const (
		dubFPS    = 25.0
		targetFPS = 23.976
	)
	slope := (1 - targetFPS/dubFPS) * 1000
	factor, ok := tempoFactorFor(slope)
	if !ok {
		t.Fatalf("tempoFactorFor(%v) = %v/false, want the factor for the 25.000 -> 23.976 drift", slope, factor)
	}
	want := targetFPS / dubFPS
	if math.Abs(factor-want) >= 1e-6 {
		t.Fatalf("tempo factor = %v, want 23.976/25 = %v", factor, want)
	}
	if factor >= 1 {
		t.Fatalf("tempo factor = %v, want < 1: the 25 fps dub runs fast and must be slowed", factor)
	}
}

// TestFitLineIsUnchangedByTheMove guards the relocation out of fallback.go: the
// exact tuples the fallback policy's cases exercise, asserted against fitLine
// directly. A changed body would move at least one of them.
func TestFitLineIsUnchangedByTheMove(t *testing.T) {
	// A constant timeline: slope zero, intercept the offset. Exact, not
	// approximate — five of the six values are identical.
	constant := []timelinePoint{
		{10, -340}, {20, -340}, {30, -340}, {40, -340}, {50, -340}, {60, -340},
	}
	if slope, intercept := fitLine(constant); slope != 0 || intercept != -340 {
		t.Fatalf("fitLine(constant) = %v/%v, want 0/-340", slope, intercept)
	}

	// The fallback's spike fixture: the median of pairwise slopes is 0 and the
	// spike carries the whole 1140 ms residual.
	spike := []timelinePoint{
		{10, -340}, {20, -340}, {30, 800}, {40, -340}, {50, -340}, {60, -340},
	}
	slope, intercept := fitLine(spike)
	if slope != 0 || intercept != -340 {
		t.Fatalf("fitLine(spike) = %v/%v, want 0/-340", slope, intercept)
	}
	if got := spike[2].y - (slope*spike[2].x + intercept); got != 1140 {
		t.Fatalf("spike residual = %v ms, want 1140", got)
	}

	// The fallback's 240 ms ramp over equally spaced windows: the median
	// pairwise slope is the ramp's, which the test derives from the points it
	// built instead of hard-coding a spacing. The windows are snapped to whole
	// samples, so the spacing is only equal to within a sample — hence the
	// relative tolerance rather than an exact compare.
	windows := fallbackWindows(t, len(DefaultCheckpointPositionsPct))
	ramp := []float64{-340, -292, -244, -196, -148, -100}
	points := make([]timelinePoint, len(ramp))
	for i := range ramp {
		points[i] = timelinePoint{x: windows[i].FilmStartSec, y: ramp[i]}
	}
	wantSlope := (ramp[1] - ramp[0]) / (points[1].x - points[0].x)
	wantIntercept := ramp[0] - wantSlope*points[0].x
	gotSlope, gotIntercept := fitLine(points)
	if math.Abs(gotSlope-wantSlope) > 1e-4*wantSlope || math.Abs(gotIntercept-wantIntercept) > 0.1 {
		t.Fatalf("fitLine(ramp) = %v/%v, want %v/%v", gotSlope, gotIntercept, wantSlope, wantIntercept)
	}

	// Two points define the line exactly.
	two := []timelinePoint{{10, 1000}, {20, 2000}}
	if slope, intercept := fitLine(two); math.Abs(slope-100) > 1e-12 || math.Abs(intercept) > 1e-12 {
		t.Fatalf("fitLine(two points) = %v/%v, want 100/0", slope, intercept)
	}
}

// TestFitTimelineDriftSurvivesAWeakR2 is the case a plain least-squares R² gets
// wrong: five confident checkpoints on a 2 ms/s ramp plus one confident 3 s
// spike. The all-point line's R² falls below th.FitR2Min, so a fit judged on it
// would refuse the ramp; the correction gate reads only inliers, keeps the
// Theil–Sen slope at 2 ms/s, trims the spike and emits its factor.
func TestFitTimelineDriftSurvivesAWeakR2(t *testing.T) {
	windows := fitWindows(t, 5400)
	offsets := rampOffsets(windows, 2, -340)
	offsets[2] += 3000
	qualities := fillQualities(len(offsets), 0.9)

	all := pointsAt(windows, offsets, []int{0, 1, 2, 3, 4, 5})
	slope, intercept := fitLine(all)
	if _, _, r2 := fitStats(all, slope, intercept); r2 >= DefaultThresholds.FitR2Min {
		t.Fatalf("all-point R2 = %v, want below %v: the fixture must not be a clean line",
			r2, DefaultThresholds.FitR2Min)
	}

	fit := FitTimeline(windows, offsets, qualities, nil, DefaultThresholds)
	if fit.Shape != ShapeDrift {
		t.Fatalf("shape = %q (slope %v, R2 %v), want %q: the ramp survives one confident spike",
			fit.Shape, fit.SlopeMSPerSec, fit.R2, ShapeDrift)
	}
	if math.Abs(fit.SlopeMSPerSec-2) >= 0.05 {
		t.Fatalf("slope = %v ms/s, want the ramp's 2", fit.SlopeMSPerSec)
	}
	if fit.Points != len(offsets)-1 {
		t.Fatalf("points = %d, want %d: the spike must be trimmed from the inlier line",
			fit.Points, len(offsets)-1)
	}
	if fit.MaxResidualMS > DefaultThresholds.DriftInlierResidualMS {
		t.Fatalf("max residual = %v ms, want within the inlier band %v",
			fit.MaxResidualMS, DefaultThresholds.DriftInlierResidualMS)
	}
	if math.Abs(fit.TempoFactor-0.998) >= 1e-9 {
		t.Fatalf("tempo factor = %v, want 1 - 2/1000 = 0.998", fit.TempoFactor)
	}
}

// TestFitTimelinePALRampRequiresFourInliers pins the correction gate's point
// floor: the clean 40.96 ms/s PAL ramp is a drift when four checkpoints are
// confident, and a 2.5 s/checkpoint ramp with only three confident ones must not
// authorise an encode. Three points can always be read as a cut, so the test
// asserts no factor and not ShapeDrift rather than a particular other shape.
func TestFitTimelinePALRampRequiresFourInliers(t *testing.T) {
	windows := fitWindows(t, 5400)

	four := windows[:4]
	fourFit := FitTimeline(four, rampOffsets(four, 40.96, -340), fillQualities(4, 0.9), nil, DefaultThresholds)
	if fourFit.Shape != ShapeDrift {
		t.Fatalf("four confident points: shape = %q (slope %v, R2 %v), want %q",
			fourFit.Shape, fourFit.SlopeMSPerSec, fourFit.R2, ShapeDrift)
	}
	if math.Abs(fourFit.TempoFactor-0.95904) >= 2e-4 {
		t.Fatalf("four confident points: tempo factor = %v, want 0.95904", fourFit.TempoFactor)
	}

	three := windows[:3]
	threeFit := FitTimeline(three, rampOffsets(three, 40.96, -340), fillQualities(3, 0.9), nil, DefaultThresholds)
	if threeFit.Shape == ShapeDrift {
		t.Fatalf("three confident points: shape = %q (slope %v), want anything but %q",
			threeFit.Shape, threeFit.SlopeMSPerSec, ShapeDrift)
	}
	if threeFit.TempoFactor != 0 {
		t.Fatalf("three confident points: tempo factor = %v, want 0: three points cannot authorise an encode",
			threeFit.TempoFactor)
	}
}

// TestFitTimelineLowQualityRampIsNotDrift: four checkpoints at quality 0.15 sit
// above the low-quality floor but below the drift floor, so they are trusted
// evidence for the reported line and no evidence at all for a rate. The ramp
// must not become a factor. RateSuspect is not asserted here; the live six-point
// test covers the veto.
func TestFitTimelineLowQualityRampIsNotDrift(t *testing.T) {
	windows := fitWindows(t, 5400)[:4]
	offsets := rampOffsets(windows, 40.96, -340)

	fit := FitTimeline(windows, offsets, fillQualities(len(offsets), 0.15), nil, DefaultThresholds)
	if fit.Shape == ShapeDrift {
		t.Fatalf("shape = %q (slope %v), want anything but %q: quality 0.15 is below the drift floor",
			fit.Shape, fit.SlopeMSPerSec, ShapeDrift)
	}
	if fit.TempoFactor != 0 {
		t.Fatalf("tempo factor = %v, want 0: low-quality checkpoints cannot authorise a tempo", fit.TempoFactor)
	}
}
