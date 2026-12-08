package analyze

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
)

// This file pins the two halves of #84 that decide *what* a piecewise job
// measures: the dense checkpoint grid (#86's six percentages cannot locate a
// boundary) and the split-penalty segmenter that reads the grid's answers.

// filmTiming is a Timing whose two inputs are both durationSec long, which is
// the case the plans are unit-tested on: max_offset_sec is not part of planning.
func filmTiming(durationSec float64) Timing {
	return Timing{
		Target: SourceTiming{DurationSec: durationSec, OriginKnown: true},
		Donor:  SourceTiming{DurationSec: durationSec, OriginKnown: true},
	}
}

// denseGrid is the window list a dense plan of n checkpoints produces: windows
// stepSec apart, each windowSec long, on the target timeline. The segmenter only
// reads FilmStartSec and LenSec, so this is the same data PlanWindowsEvery
// returns without the sample snapping.
func denseGrid(n int, stepSec, windowSec float64) []Window {
	windows := make([]Window, n)
	for i := range windows {
		windows[i] = Window{
			PositionPct:  i,
			FilmStartSec: float64(i) * stepSec,
			LenSec:       windowSec,
		}
	}
	return windows
}

// flatQualities is n confident checkpoints: every point testifies.
func flatQualities(n int, q float64) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = q
	}
	return out
}

// pseudoJitter is a deterministic pseudo-random value in ±amplitude: a sine
// hash rather than a real generator, so a failure is reproducible and the test
// needs no seed to report.
func pseudoJitter(i int, amplitude float64) float64 {
	x := math.Sin(float64(i)*12.9898+7.13) * 43758.5453
	return (x - math.Floor(x) - 0.5) * 2 * amplitude
}

// TestPlanWindowsEveryRefusesWhenNoDenseWindowFits is the zero-window boundary:
// one dense window exists iff base >= step/2 + window/2 + CheckWindowMarginSec,
// which at the shipped 45 s/60 s/10 s values is exactly 62.5 s. Below it the
// planner refuses with the ErrNoDenseWindow sentinel (still an ErrWindowPlan);
// at it, exactly one window fits and opens at 0.
func TestPlanWindowsEveryRefusesWhenNoDenseWindowFits(t *testing.T) {
	const (
		step   = 45.0
		window = 60.0
	)
	for _, dur := range []float64{30, 62.4} {
		plan, err := PlanWindowsEvery(filmTiming(dur), step, window)
		if plan != nil {
			t.Fatalf("%v s: plan = %v, want nil", dur, plan)
		}
		if !errors.Is(err, ErrNoDenseWindow) {
			t.Fatalf("%v s: error = %v, want ErrNoDenseWindow", dur, err)
		}
		if !errors.Is(err, ErrWindowPlan) {
			t.Fatalf("%v s: error = %v, want it to still match ErrWindowPlan", dur, err)
		}
	}

	plan, err := PlanWindowsEvery(filmTiming(62.5), step, window)
	if err != nil {
		t.Fatalf("62.5 s: PlanWindowsEvery: %v", err)
	}
	if len(plan) != 1 {
		t.Fatalf("62.5 s: windows = %d, want exactly one", len(plan))
	}
	if plan[0].FilmStartSec != 0 || plan[0].LenSec != window {
		t.Fatalf("62.5 s: window = %v+%v, want 0+%v", plan[0].FilmStartSec, plan[0].LenSec, window)
	}
}

// TestPlanWindowsEveryCoversTheTimeline pins the dense grid's geometry on a
// 90-minute film: 119 centres, one step apart, none of them reading into the
// last ten seconds.
func TestPlanWindowsEveryCoversTheTimeline(t *testing.T) {
	const (
		dur      = 5400.0
		step     = 45.0
		window   = 60.0
		lastEdge = dur - CheckWindowMarginSec
	)
	plan, err := PlanWindowsEvery(filmTiming(dur), step, window)
	if err != nil {
		t.Fatalf("PlanWindowsEvery: %v", err)
	}
	if want := 119; len(plan) != want {
		t.Fatalf("windows = %d, want %d (a 5400 s film every 45 s)", len(plan), want)
	}

	// The first window is centred on step/2 = 22.5 s, so the clamp pulls it back
	// to the start of the file: it opens at 0 and is a whole window long.
	if plan[0].FilmStartSec != 0 || plan[0].LenSec != window {
		t.Fatalf("first window = %v+%v, want 0+%v (clamped to the start)", plan[0].FilmStartSec, plan[0].LenSec, window)
	}
	for i := 1; i < len(plan); i++ {
		// Centre i is at step/2 + i*step, so the window opens half a window
		// before it.
		wantStart := step/2 + float64(i)*step - window/2
		if diff := plan[i].FilmStartSec - wantStart; math.Abs(diff) > 1e-9 {
			t.Fatalf("window %d starts at %v, want %v: the grid is not one step apart", i, plan[i].FilmStartSec, wantStart)
		}
		if plan[i].LenSec != window {
			t.Fatalf("window %d length = %v, want %v", i, plan[i].LenSec, window)
		}
	}

	last := plan[len(plan)-1]
	lastCentre := last.FilmStartSec + last.LenSec/2
	if end := last.FilmStartSec + last.LenSec; end > lastEdge+1e-9 {
		t.Fatalf("last window ends at %v, want <= %v (it must not read into the tail margin)", end, lastEdge)
	}
	// A uniform grid cannot land exactly on the bound: the last centre is
	// within one step of it, never further.
	if lastCentre < lastEdge-window/2-step {
		t.Fatalf("last centre = %v, want >= %v: the grid stopped more than one step early", lastCentre, lastEdge-window/2-step)
	}
}

// TestPlanWindowsEveryWidensPastTheCap is the cost guard: a ten-hour source
// degrades in resolution instead of allocating an unbounded plan, and the step
// it really used is what the report will state.
func TestPlanWindowsEveryWidensPastTheCap(t *testing.T) {
	const (
		dur  = 36000.0
		step = 45.0
	)
	if got, want := DenseStepSec(dur, step), dur/MaxDenseSamples; math.Abs(got-want) > 1e-9 {
		t.Fatalf("DenseStepSec(%v, %v) = %v, want %v", dur, step, got, want)
	}
	plan, err := PlanWindowsEvery(filmTiming(dur), step, 60)
	if err != nil {
		t.Fatalf("PlanWindowsEvery: %v", err)
	}
	if len(plan) > MaxDenseSamples {
		t.Fatalf("windows = %d, want at most %d", len(plan), MaxDenseSamples)
	}
	if len(plan) != MaxDenseSamples {
		t.Fatalf("windows = %d, want the cap %d: the widened step should fill it", len(plan), MaxDenseSamples)
	}
	if got, want := windowSpacingSec(plan), dur/MaxDenseSamples; math.Abs(got-want) > 1e-9 {
		t.Fatalf("effective step = %v, want %v: the report must state the widened step", got, want)
	}
}

// TestPlanWindowsEveryKeepsTheShopPedPlanAlone guards the shipped path: the
// dense planner is a new function, and the six-point plan is untouched.
func TestPlanWindowsEveryKeepsTheShippedPlanAlone(t *testing.T) {
	timing := filmTiming(5400)
	shipped, err := PlanWindows(timing, DefaultCheckpointPositionsPct, DefaultCheckpointWindowSec)
	if err != nil {
		t.Fatalf("PlanWindows: %v", err)
	}
	if len(shipped) != len(DefaultCheckpointPositionsPct) {
		t.Fatalf("shipped plan = %d windows, want %d", len(shipped), len(DefaultCheckpointPositionsPct))
	}
	if shipped[0].PositionPct != DefaultCheckpointPositionsPct[0] || shipped[0].FilmStartSec != 5400*0.10-75 {
		t.Fatalf("first shipped window = %+v, want the 10%% checkpoint at %v", shipped[0], 5400*0.10-75)
	}
}

// TestBuildSegmentsFindsOneCut is the whole feature in one fixture: 160 points,
// flat at 0 up to the halfway mark and at +2500 ms after it. The boundary must
// be recovered to within one step, and the step and the fallback offset stated.
func TestBuildSegmentsFindsOneCut(t *testing.T) {
	const (
		points = 160
		step   = 45.0
		cut    = 2500.0
	)
	windows := denseGrid(points, step, 60)
	offsets := make([]float64, points)
	for i := points / 2; i < points; i++ {
		offsets[i] = cut
	}
	pw := BuildSegments(windows, offsets, flatQualities(points, 0.9), DefaultPiecewisePolicy(), DefaultThresholds)
	if pw.RejectedReason != "" {
		t.Fatalf("rejected: %q (segments %+v)", pw.RejectedReason, pw.Segments)
	}
	if len(pw.Segments) != 2 || len(pw.Boundaries) != 1 {
		t.Fatalf("segments/boundaries = %d/%d, want 2/1: %+v", len(pw.Segments), len(pw.Boundaries), pw.Segments)
	}
	// The halfway mark is 50 % of 160 points 45 s apart: 3600 s of film.
	if got := math.Abs(pw.Boundaries[0].AtSec - 3600); got > step {
		t.Fatalf("boundary at %v s, want ~3600 (±%v)", pw.Boundaries[0].AtSec, step)
	}
	if got := pw.Boundaries[0].StepMS; math.Abs(got-cut) > 1e-9 {
		t.Fatalf("boundary step = %v ms, want %v", got, cut)
	}
	if got := pw.Boundaries[0].UncertaintySec; math.Abs(got-step/2) > 1e-9 {
		t.Fatalf("boundary uncertainty = %v s, want %v (half a step)", got, step/2)
	}
	if got := math.Abs(pw.DominantOffsetMS - 1250); got > 1e-9 {
		t.Fatalf("dominant offset = %v, want the median of the whole timeline (1250): "+
			"the fallback is a median, not the larger segment's offset", pw.DominantOffsetMS)
	}
	if got, want := pw.Segments[0].OffsetMS, 0.0; math.Abs(got-want) > 1e-9 {
		t.Fatalf("first segment offset = %v, want %v", got, want)
	}
	if got := pw.Segments[1].OffsetMS; math.Abs(got-cut) > 1e-9 {
		t.Fatalf("second segment offset = %v, want %v", got, cut)
	}
	if got := pw.Segments[0].Points + pw.Segments[1].Points; got != points {
		t.Fatalf("points covered = %d, want %d", got, points)
	}
	if got, want := pw.StepSec, step; math.Abs(got-want) > 1e-9 {
		t.Fatalf("step_sec = %v, want %v", got, want)
	}
}

// TestBuildSegmentsTilesTheFilm is the first half of defect #84's render path:
// an accepted plan must cover the whole film. The opening checkpoint of this
// fixture is a quiet/fade-in window whose quality is below the floor, so it
// cannot testify and the first *kept* point is index 1 — 45 s into the film.
//
// BuildSegments stops at the evidence it has (it is never handed the film's
// length), so the tiling is the caller's finalisation step: analyze extends an
// accepted plan to 0 and to the film's duration before the report is stored.
// Without it the worker's concat would place the first kept window at time 0
// (a 45 s shift) and the published track would stop at the last kept window's
// end (a lost tail).
func TestBuildSegmentsTilesTheFilm(t *testing.T) {
	const (
		points   = 40
		step     = 45.0
		window   = 60.0
		duration = 1830.0 // the film, a little past the last planned window
		cut      = 2500.0
	)
	windows := denseGrid(points, step, window)
	offsets := make([]float64, points)
	for i := points / 2; i < points; i++ {
		offsets[i] = cut
	}
	qualities := flatQualities(points, 0.9)
	// The opening cannot testify: below thresholds.LowQuality.
	qualities[0] = 0.05

	pw := BuildSegments(windows, offsets, qualities, DefaultPiecewisePolicy(), DefaultThresholds)
	if pw.RejectedReason != "" {
		t.Fatalf("rejected: %q (segments %+v)", pw.RejectedReason, pw.Segments)
	}
	if len(pw.Segments) != 2 {
		t.Fatalf("segments = %d, want 2: %+v", len(pw.Segments), pw.Segments)
	}
	// The defect, pinned: the segmenter alone starts at the first kept window
	// and ends at the last one, which is not the film.
	if got := pw.Segments[0].StartSec; got != windows[1].FilmStartSec {
		t.Fatalf("untiled first start = %v s, want the first kept window's %v s: "+
			"the fixture must drop window 0 for the tiling to be what is tested",
			got, windows[1].FilmStartSec)
	}
	lastKept := windows[len(windows)-1]
	if got, want := pw.Segments[1].EndSec, lastKept.FilmStartSec+lastKept.LenSec; got != want {
		t.Fatalf("untiled last end = %v s, want the last kept window's end %v s", got, want)
	}

	pw.tileToFilm(duration)

	if got := pw.Segments[0].StartSec; got != 0 {
		t.Fatalf("first start = %v s, want 0: concat places the first run at the track's start, "+
			"so any other value shifts the whole published track", got)
	}
	if got := pw.Segments[len(pw.Segments)-1].EndSec; got != duration {
		t.Fatalf("last end = %v s, want the film's %v s: a shorter plan loses the tail", got, duration)
	}
	for k := 1; k < len(pw.Segments); k++ {
		if got, want := pw.Segments[k].StartSec, pw.Segments[k-1].EndSec; got != want {
			t.Fatalf("segment %d starts at %v s but segment %d ends at %v s: the run would repeat or drop audio",
				k, got, k-1, want)
		}
	}
	// Tiling moves the outer edges only: the evidence behind each run (its
	// offset, confidence and point count) is untouched.
	if got, want := pw.Segments[0].Points, points/2-1; got != want {
		t.Fatalf("first segment points = %d, want %d: the dropped opening must not be re-counted", got, want)
	}
	if got, want := pw.Segments[1].Points, points/2; got != want {
		t.Fatalf("second segment points = %d, want %d", got, want)
	}
	if got := pw.Segments[1].OffsetMS; math.Abs(got-cut) > 1e-9 {
		t.Fatalf("second segment offset = %v ms, want %v: tiling must not move an offset", got, cut)
	}
	if got, want := pw.Segments[0].EndSec, pw.Segments[1].StartSec; got != want {
		t.Fatalf("the join moved: %v s vs %v s", got, want)
	}
}

// TestBuildSegmentsRejectedPlanIsNotTiled: tiling is the finalisation of an
// *accepted* plan. A rejected segmentation is never published — the job falls
// back to the dominant offset and fails for review — so it must not grow edges
// that claim film the analysis refused to stand behind.
func TestBuildSegmentsRejectedPlanIsNotTiled(t *testing.T) {
	const points = 160
	offsets := make([]float64, points)
	qualities := flatQualities(points, 0.9)
	for i := points / 2; i < points; i++ {
		offsets[i] = 2500
	}
	// Two dropped points at the join, not one: #247 excuses a single straddler
	// only, so the confidence veto still refuses this plan.
	qualities[points/2-1] = 0.05
	qualities[points/2] = 0.05

	pw := BuildSegments(denseGrid(points, 45, 60), offsets, qualities, DefaultPiecewisePolicy(), DefaultThresholds)
	if pw.accepted() {
		t.Fatalf("fixture is not rejected: %+v", pw.Segments)
	}
	before := append([]Segment(nil), pw.Segments...)
	pw.tileToFilm(8000)
	if len(pw.Segments) != len(before) {
		t.Fatalf("segments changed: %d -> %d", len(before), len(pw.Segments))
	}
	for k := range before {
		if pw.Segments[k] != before[k] {
			t.Fatalf("segment %d changed from %+v to %+v: a rejected plan must not be tiled",
				k, before[k], pw.Segments[k])
		}
	}
}

// TestBuildSegmentsKeepsACleanTimelineAtOneSegment: ordinary jitter is not a
// cut, and the one-segment answer is *accepted* — it is the ordinary
// constant-offset job, not a rejected plan. An operator who switches
// segmentation on must not see every clean film surfaced for review.
func TestBuildSegmentsKeepsACleanTimelineAtOneSegment(t *testing.T) {
	const points = 160
	offsets := make([]float64, points)
	for i := range offsets {
		offsets[i] = 1200 + pseudoJitter(i, 10)
	}
	pw := BuildSegments(denseGrid(points, 45, 60), offsets, flatQualities(points, 0.9), DefaultPiecewisePolicy(), DefaultThresholds)
	if len(pw.Segments) != 1 || len(pw.Boundaries) != 0 {
		t.Fatalf("segments/boundaries = %d/%d, want 1/0: ±10 ms of jitter is not a cut", len(pw.Segments), len(pw.Boundaries))
	}
	if !pw.accepted() {
		t.Fatalf("the one-segment plan was not accepted: rejected_reason = %q", pw.RejectedReason)
	}
	if pw.RejectedReason != "" {
		t.Fatalf("rejected_reason = %q, want empty: one plateau is the ordinary constant-offset job", pw.RejectedReason)
	}
	if pw.cut() {
		t.Fatal("cut() is true for a single segment: nothing was split, so nothing may be classified piecewise")
	}
	if !pw.oneSegment() {
		t.Fatalf("oneSegment() is false for the accepted one-segment plan (%+v): the verdict branch would not judge it by its applied offset",
			pw.Segments)
	}
}

// TestBuildSegmentsPenaltySuppressesNoiseSplits is the reason the penalty
// exists, stated as a comparison on the same noisy timeline: the DP splinters it
// at a 1 ms penalty and leaves it whole at the shipped 250 ms.
//
// The comparison is made on the DP rather than on the finished segmentation
// because the two gates answer different questions: the penalty decides whether
// a split is worth buying, the min-step rule decides whether the bought step is
// real. A ±40 ms jitter can never clear the 80 ms min step, so BuildSegments
// would report one segment either way and the comparison would prove nothing.
func TestBuildSegmentsPenaltySuppressesNoiseSplits(t *testing.T) {
	const points = 160
	offsets := make([]float64, points)
	for i := range offsets {
		offsets[i] = 700 + pseudoJitter(i, 40)
	}
	windows := denseGrid(points, 45, 60)
	qualities := flatQualities(points, 0.9)

	suppressed := BuildSegments(windows, offsets, qualities, DefaultPiecewisePolicy(), DefaultThresholds)
	if len(suppressed.Segments) != 1 {
		t.Fatalf("default penalty produced %d segments: the split penalty is not suppressing noise (%+v)",
			len(suppressed.Segments), suppressed.Segments)
	}

	cost := segmentCosts(offsets)
	shipped := len(cheapestRuns(cost, DefaultPiecewisePolicy().SplitPenaltyMS*DefaultPiecewisePolicy().SplitPenaltyMS))
	if shipped != 1 {
		t.Fatalf("the DP bought %d runs at the shipped 250 ms penalty, want 1", shipped)
	}
	eager := len(cheapestRuns(cost, 1*1))
	if eager <= shipped {
		t.Fatalf("the DP bought %d runs at a 1 ms penalty and %d at 250 ms: "+
			"the penalty is not what suppresses the splits", eager, shipped)
	}
}

// TestBuildSegmentsRejectsAnUnconfidentBoundary is D5's rule: the two
// checkpoints either side of the join are unreadable, so the join was never
// measured. The step is real but the plan is refused, nothing is guessed, and
// the fallback offset is still the median of what did testify.
func TestBuildSegmentsRejectsAnUnconfidentBoundary(t *testing.T) {
	const points = 160
	offsets := make([]float64, points)
	qualities := flatQualities(points, 0.9)
	for i := points / 2; i < points; i++ {
		offsets[i] = 2500
	}
	// The join lies between these two points, and both of them are noise. The
	// gap is two points wide, which #247 does not excuse: a single straddler is
	// evidence, two still mean the join was never measured.
	qualities[points/2-1] = 0.05
	qualities[points/2] = 0.05

	pw := BuildSegments(denseGrid(points, 45, 60), offsets, qualities, DefaultPiecewisePolicy(), DefaultThresholds)
	if len(pw.Segments) != 1 {
		t.Fatalf("segments = %d, want 1: an unconfident boundary must merge, not split (%+v)",
			len(pw.Segments), pw.Segments)
	}
	if pw.RejectedReason == "" {
		t.Fatal("rejected_reason is empty: the operator would never learn why the cut was not applied")
	}
	// The reason names the join it refused, to within the resolution the plan
	// was built at: dropping the two unreadable points leaves the neighbouring
	// centres a step either side of 3600.
	var at float64
	if _, err := fmt.Sscanf(pw.RejectedReason, "boundary at %f s", &at); err != nil {
		t.Fatalf("rejected_reason = %q, want it to open with the boundary's time: %v", pw.RejectedReason, err)
	}
	if got := math.Abs(at - 3600); got > 45 {
		t.Fatalf("rejected_reason names %v s, want the join at ~3600 s", at)
	}
	if !strings.Contains(pw.RejectedReason, "not confident") {
		t.Fatalf("rejected_reason = %q, want it to say the boundary is not confident", pw.RejectedReason)
	}
	if got := math.Abs(pw.DominantOffsetMS - 1250); got > 1e-9 {
		t.Fatalf("dominant offset = %v, want the median of the surviving points (1250)", pw.DominantOffsetMS)
	}
}

// TestBuildSegmentsExcusesAStraddlingCheckpoint is #247: the 20 s deletion at
// 270 s drops exactly one checkpoint — the window that straddles the cut — and
// its offset is still the correct upper-side offset. The lone gap must not veto
// the join: the confident flanks disagree by a real step and the straddler
// attaches clearly to the upper one, so the join moves from the kept-edge
// midpoint (292.5 s) to the straddler's edge (270 s).
//
// The grid is the lab's planner output, not [denseGrid]: index 0 is clamped to
// the start, so its centre is 30 s and the twelfth is 517.5 s.
func TestBuildSegmentsExcusesAStraddlingCheckpoint(t *testing.T) {
	windows, err := PlanWindowsEvery(filmTiming(600), 45, 60)
	if err != nil {
		t.Fatalf("PlanWindowsEvery: %v", err)
	}
	if len(windows) != 12 {
		t.Fatalf("windows = %d, want the lab's 12", len(windows))
	}
	if got := windowCentreSec(windows[6]); got != 292.5 {
		t.Fatalf("window 6 centre = %v s, want 292.5: the fixture must straddle the 270 s cut", got)
	}
	offsets := []float64{
		-314, -332.375, -332.25, -332.25, -357.875, -357.875,
		19671.5, 19672.125, 19671.5, 19672, 19664.625, 19667.375,
	}
	qualities := []float64{
		0.367, 0.423, 0.429, 0.343, 0.544, 0.437,
		0.069, 0.179, 0.228, 0.202, 0.204, 0.222,
	}
	if qualities[6] >= DefaultThresholds.LowQuality {
		t.Fatalf("quality 6 = %v, want below the floor %v: the fixture must drop the straddler",
			qualities[6], DefaultThresholds.LowQuality)
	}
	// The old boundary is the midpoint of the *kept* neighbours, raw 5 and 7.
	if got := (windowCentreSec(windows[5]) + windowCentreSec(windows[7])) / 2; got != 292.5 {
		t.Fatalf("kept-neighbour midpoint = %v s, want the old boundary 292.5", got)
	}

	pw := BuildSegments(windows, offsets, qualities, DefaultPiecewisePolicy(), DefaultThresholds)
	if pw.RejectedReason != "" {
		t.Fatalf("rejected: %q (segments %+v)", pw.RejectedReason, pw.Segments)
	}
	if len(pw.Segments) != 2 || len(pw.Boundaries) != 1 {
		t.Fatalf("segments/boundaries = %d/%d, want 2/1: %+v",
			len(pw.Segments), len(pw.Boundaries), pw.Segments)
	}
	b := pw.Boundaries[0]
	if got := math.Abs(b.AtSec - 270); got > 5 {
		t.Fatalf("boundary at %v s, want 270 ± 5: the straddler sits on the upper side", b.AtSec)
	}
	if b.UncertaintySec != 22.5 {
		t.Fatalf("boundary uncertainty = %v s, want 22.5 (half the one-step anchor)", b.UncertaintySec)
	}
	if got := math.Abs(b.StepMS - 20000); got > 10 {
		t.Fatalf("boundary step = %v ms, want 20000 ± 10", b.StepMS)
	}
	if pw.Segments[0].Points != 6 || pw.Segments[1].Points != 5 {
		t.Fatalf("points = %d/%d, want 6/5: the straddler must not be counted",
			pw.Segments[0].Points, pw.Segments[1].Points)
	}
	if pw.DominantOffsetMS != -314 {
		t.Fatalf("dominant offset = %v, want -314 (the whole-kept median, unchanged)", pw.DominantOffsetMS)
	}
	if got := math.Abs(pw.Segments[0].OffsetMS - (-332.3125)); got > 1e-9 {
		t.Fatalf("first segment offset = %v, want -332.3125", pw.Segments[0].OffsetMS)
	}
	if got := math.Abs(pw.Segments[1].OffsetMS - 19671.5); got > 1e-9 {
		t.Fatalf("second segment offset = %v, want 19671.5", pw.Segments[1].OffsetMS)
	}
	if !pw.cut() {
		t.Fatal("cut() is false: a two-segment plan is a render")
	}
	if got := math.Abs(pw.maxResidualMS - 25.5625); got > 1e-9 {
		t.Fatalf("max residual = %v ms, want 25.5625 (< the 40 ms band)", pw.maxResidualMS)
	}
}

// TestBuildSegmentsInsertionJoinIsUnchanged is the comparator: the same grid
// with the insert20 value at the join (0.538, above the floor) has no gap at
// all, so the anchor is the ordinary kept-edge pair and the boundary — which an
// insertion puts at 270 s by construction — does not move.
func TestBuildSegmentsInsertionJoinIsUnchanged(t *testing.T) {
	windows, err := PlanWindowsEvery(filmTiming(600), 45, 60)
	if err != nil {
		t.Fatalf("PlanWindowsEvery: %v", err)
	}
	offsets := []float64{
		-314, -332.375, -332.25, -332.25, -357.875, -357.875,
		19671.5, 19672.125, 19671.5, 19672, 19664.625, 19667.375,
	}
	qualities := []float64{
		0.367, 0.423, 0.429, 0.343, 0.544, 0.437,
		0.069, 0.179, 0.228, 0.202, 0.204, 0.222,
	}
	qualities[6] = 0.538 // the insert20 reading: confident, so no gap

	pw := BuildSegments(windows, offsets, qualities, DefaultPiecewisePolicy(), DefaultThresholds)
	if pw.RejectedReason != "" {
		t.Fatalf("rejected: %q (segments %+v)", pw.RejectedReason, pw.Segments)
	}
	if len(pw.Segments) != 2 || len(pw.Boundaries) != 1 {
		t.Fatalf("segments/boundaries = %d/%d, want 2/1: %+v",
			len(pw.Segments), len(pw.Boundaries), pw.Segments)
	}
	if got := math.Abs(pw.Boundaries[0].AtSec - 270); got > 5 {
		t.Fatalf("boundary at %v s, want 270 ± 5: an insertion's join was already there", pw.Boundaries[0].AtSec)
	}
	if pw.Segments[1].Points != 6 {
		t.Fatalf("second segment points = %d, want 6: no point was dropped", pw.Segments[1].Points)
	}
}

// TestBuildSegmentsRejectsAnAmbiguousStraddler keeps the conservative half:
// the same lone low-quality point, but its offset sits exactly between the two
// confident flanks, so it attaches to neither side. The join is refused with
// the same reason and the runs merge, as before.
func TestBuildSegmentsRejectsAnAmbiguousStraddler(t *testing.T) {
	windows, err := PlanWindowsEvery(filmTiming(600), 45, 60)
	if err != nil {
		t.Fatalf("PlanWindowsEvery: %v", err)
	}
	offsets := []float64{
		-314, -332.375, -332.25, -332.25, -357.875, -357.875,
		19671.5, 19672.125, 19671.5, 19672, 19664.625, 19667.375,
	}
	qualities := []float64{
		0.367, 0.423, 0.429, 0.343, 0.544, 0.437,
		0.069, 0.179, 0.228, 0.202, 0.204, 0.222,
	}
	// Exactly equidistant from the confident neighbours at raw 5 and 7.
	offsets[6] = (-357.875 + 19672.125) / 2

	pw := BuildSegments(windows, offsets, qualities, DefaultPiecewisePolicy(), DefaultThresholds)
	if len(pw.Segments) != 1 {
		t.Fatalf("segments = %d, want 1: an ambiguous straddler must not be guessed (%+v)",
			len(pw.Segments), pw.Segments)
	}
	if !strings.Contains(pw.RejectedReason, "not confident") {
		t.Fatalf("rejected_reason = %q, want the unchanged confidence veto", pw.RejectedReason)
	}
	var at float64
	if _, err := fmt.Sscanf(pw.RejectedReason, "boundary at %f s", &at); err != nil {
		t.Fatalf("rejected_reason = %q, want it to open with the boundary's time: %v", pw.RejectedReason, err)
	}
	if got := math.Abs(at - 292.5); got > 1e-9 {
		t.Fatalf("rejected_reason names %v s, want the ordinary kept-edge midpoint 292.5", at)
	}
	if pw.DominantOffsetMS != -314 {
		t.Fatalf("dominant offset = %v, want -314 (the silent point cannot testify)", pw.DominantOffsetMS)
	}
}

// TestJoinAnchor pins the predicate itself on hand-built arrays: the DP fixture
// cannot reach the 249/250 ms edge, a tie, or a gap of two.
func TestJoinAnchor(t *testing.T) {
	const (
		lower = 0.0
		upper = 2000.0
	)
	policy := DefaultPiecewisePolicy()
	th := DefaultThresholds
	cases := []struct {
		name    string
		kept    []int
		y       []float64 // kept offsets, by kept position
		offsets []float64 // raw offsets, by raw window
		want    joinAnchor
	}{
		{
			name:    "no gap is the ordinary pair",
			kept:    []int{0, 1},
			y:       []float64{lower, upper},
			offsets: []float64{lower, upper},
			want:    joinAnchor{left: 0, right: 1, gap: 0},
		},
		{
			name:    "one gap point nearer the upper flank",
			kept:    []int{0, 2},
			y:       []float64{lower, upper},
			offsets: []float64{lower, upper - 100, upper},
			want:    joinAnchor{left: 0, right: 1, gap: 1, excused: true},
		},
		{
			name:    "one gap point nearer the lower flank",
			kept:    []int{0, 2},
			y:       []float64{lower, upper},
			offsets: []float64{lower, lower + 100, upper},
			want:    joinAnchor{left: 1, right: 2, gap: 1, excused: true},
		},
		{
			name:    "249 ms from the nearer flank is attached",
			kept:    []int{0, 2},
			y:       []float64{lower, upper},
			offsets: []float64{lower, upper - 249, upper},
			want:    joinAnchor{left: 0, right: 1, gap: 1, excused: true},
		},
		{
			name:    "260 ms from the nearer flank is not attached",
			kept:    []int{0, 2},
			y:       []float64{lower, upper},
			offsets: []float64{lower, upper - 260, upper},
			want:    joinAnchor{left: 0, right: 2, gap: 1},
		},
		{
			name:    "an exact tie is ambiguous",
			kept:    []int{0, 2},
			y:       []float64{lower, upper},
			offsets: []float64{lower, (lower + upper) / 2, upper},
			want:    joinAnchor{left: 0, right: 2, gap: 1},
		},
		{
			// The flanks are 200 ms apart, so the step check passes, but the
			// straddler sits inside the band of both: excusing it would pick the
			// side on 20 ms of difference.
			name:    "both flanks within the band is ambiguous",
			kept:    []int{0, 2},
			y:       []float64{lower, lower + 200},
			offsets: []float64{lower, lower + 90, lower + 200},
			want:    joinAnchor{left: 0, right: 2, gap: 1},
		},
		{
			name:    "both flanks within the band, mirrored",
			kept:    []int{0, 2},
			y:       []float64{lower, lower + 200},
			offsets: []float64{lower, lower + 110, lower + 200},
			want:    joinAnchor{left: 0, right: 2, gap: 1},
		},
		{
			// The near side is inclusive: exactly at the tolerance is attached.
			name:    "the nearer flank exactly at the band is inside",
			kept:    []int{0, 2},
			y:       []float64{lower, upper},
			offsets: []float64{lower, upper - 250, upper},
			want:    joinAnchor{left: 0, right: 1, gap: 1, excused: true},
		},
		{
			// The far side is strict: exactly at the tolerance is not outside.
			name:    "the farther flank exactly at the band is not outside",
			kept:    []int{0, 2},
			y:       []float64{lower, lower + 300},
			offsets: []float64{lower, lower + 50, lower + 300},
			want:    joinAnchor{left: 0, right: 2, gap: 1},
		},
		{
			name:    "flanks only 50 ms apart are not a step",
			kept:    []int{0, 2},
			y:       []float64{lower, lower + 50},
			offsets: []float64{lower, lower + 40, lower + 50},
			want:    joinAnchor{left: 0, right: 2, gap: 1},
		},
		{
			name:    "two gap points are not excused",
			kept:    []int{0, 3},
			y:       []float64{lower, upper},
			offsets: []float64{lower, upper - 100, upper - 200, upper},
			want:    joinAnchor{left: 0, right: 3, gap: 2},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := joinAnchorFor(
				pointRun{first: 0, last: 0}, pointRun{first: 1, last: 1},
				tc.y, tc.kept, tc.offsets, policy, th)
			if got != tc.want {
				t.Fatalf("joinAnchorFor = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// TestBuildSegmentsAcceptsTwoDeletions is the live twocuts20 fixture: 20 s
// removed at 180 s and at 420 s on a 600 s film. Every checkpoint is above the
// quality floor, so nothing is dropped and the DP finds the three plateaus. The
// tail run's three kept centres span 90 s, but the film it will render is
// 547.5 − 405 = 142.5 s — above the shipped 120 s — so the plan must survive at
// the coarse 405 s join. (Moving that join to the true 420 s is fine join
// placement, a separate unit; this test pins the coarse plan.)
//
// The surviving join evidence must mark the 405 s join triggerable: not
// excused, no gap, a positive step, and the one-step anchor uncertainty.
func TestBuildSegmentsAcceptsTwoDeletions(t *testing.T) {
	windows, err := PlanWindowsEvery(filmTiming(600), 45, 60)
	if err != nil {
		t.Fatalf("PlanWindowsEvery: %v", err)
	}
	if len(windows) != 12 {
		t.Fatalf("windows = %d, want the lab's 12", len(windows))
	}
	if got := windowCentreSec(windows[9]); got != 427.5 {
		t.Fatalf("window 9 centre = %v s, want 427.5: the fixture must bracket the 420 s cut", got)
	}
	offsets := []float64{
		-314, -332.375, -332.25, -332.25, 19642.125, 19672.125,
		19670.5, 19672.125, 19671.5, 39672.25, 39664.75, 39664.5,
	}
	qualities := []float64{
		0.367, 0.423, 0.429, 0.334, 0.418, 0.174,
		0.505, 0.179, 0.228, 0.204, 0.392, 0.275,
	}
	for i, q := range qualities {
		if q < DefaultThresholds.LowQuality {
			t.Fatalf("quality %d = %v, want above the floor %v: twocuts20 drops no point",
				i, q, DefaultThresholds.LowQuality)
		}
	}

	pw := BuildSegments(windows, offsets, qualities, DefaultPiecewisePolicy(), DefaultThresholds)
	if pw.RejectedReason != "" {
		t.Fatalf("rejected: %q (segments %+v)", pw.RejectedReason, pw.Segments)
	}
	if len(pw.Segments) != 3 || len(pw.Boundaries) != 2 {
		t.Fatalf("segments/boundaries = %d/%d, want 3/2: %+v",
			len(pw.Segments), len(pw.Boundaries), pw.Segments)
	}
	// The coarse joins are the midpoints of the kept flanks: 157.5/202.5 and
	// 382.5/427.5. 405 is not the true 420 s cut, and this unit does not move it.
	if pw.Boundaries[0].AtSec != 180 || pw.Boundaries[1].AtSec != 405 {
		t.Fatalf("boundaries = %v/%v s, want the coarse 180/405",
			pw.Boundaries[0].AtSec, pw.Boundaries[1].AtSec)
	}
	if pw.Boundaries[0].UncertaintySec != 22.5 || pw.Boundaries[1].UncertaintySec != 22.5 {
		t.Fatalf("uncertainties = %v/%v s, want 22.5/22.5",
			pw.Boundaries[0].UncertaintySec, pw.Boundaries[1].UncertaintySec)
	}
	if pw.Segments[0].Points != 4 || pw.Segments[1].Points != 5 || pw.Segments[2].Points != 3 {
		t.Fatalf("points = %d/%d/%d, want 4/5/3",
			pw.Segments[0].Points, pw.Segments[1].Points, pw.Segments[2].Points)
	}
	segments := []float64{-332.25, 19671.5, 39664.75}
	for k, want := range segments {
		if got := pw.Segments[k].OffsetMS; math.Abs(got-want) > 1e-9 {
			t.Fatalf("segment %d offset = %v ms, want %v", k, got, want)
		}
	}

	// The evidence Unit 2 reads: one entry per surviving boundary, aligned with
	// Boundaries, stating the flanks the join sits between.
	if len(pw.joins) != len(pw.Boundaries) {
		t.Fatalf("join evidence = %d, want %d (one per surviving boundary)",
			len(pw.joins), len(pw.Boundaries))
	}
	second := pw.joins[1]
	if second.excused || second.gap != 0 {
		t.Fatalf("405 s join evidence = %+v, want it not excused and gap-free", second)
	}
	if second.leftCenter != 382.5 || second.rightCenter != 427.5 {
		t.Fatalf("405 s join flanks = %v/%v s, want 382.5/427.5",
			second.leftCenter, second.rightCenter)
	}
	if second.leftOffset != 19671.5 || second.rightOffset != 39672.25 {
		t.Fatalf("405 s join offsets = %v/%v ms, want 19671.5/39672.25",
			second.leftOffset, second.rightOffset)
	}
	if second.rightOffset-second.leftOffset <= 0 {
		t.Fatalf("405 s join step = %v ms, want a positive deletion step",
			second.rightOffset-second.leftOffset)
	}
	for k := range pw.joins {
		if (pw.joins[k].rightCenter-pw.joins[k].leftCenter)/2 != pw.Boundaries[k].UncertaintySec {
			t.Fatalf("join %d evidence flanks disagree with boundary uncertainty %v",
				k, pw.Boundaries[k].UncertaintySec)
		}
	}
	// The first join is triggerable too: a 20 s deletion over a clean pair.
	if first := pw.joins[0]; first.excused || first.gap != 0 || first.rightOffset-first.leftOffset <= 0 {
		t.Fatalf("180 s join evidence = %+v, want a positive gap-free deletion", first)
	}
}

// TestBuildSegmentsNamesAShortSide pins the length rule's measurement and its
// wording: a side is the film between its neighbouring joins, and the refusal
// names which side is short. MinSegmentSec is raised to 200 s so a genuine
// 135 s middle segment stays genuinely short; at the shipped 120 s the same
// island is a real segment (pinned by twocuts20's 142.5 s tail).
func TestBuildSegmentsNamesAShortSide(t *testing.T) {
	policy := DefaultPiecewisePolicy()
	policy.MinSegmentSec = 200
	const points = 30
	before := make([]float64, points)
	for i := 0; i <= 2; i++ {
		before[i] = 2500
	}
	after := make([]float64, points)
	for i := 14; i <= 16; i++ {
		after[i] = 2500
	}
	// Eight points at 15/20 put the split at 62.5 s with the film end at 125 s:
	// both rendered sides are 62.5 s, shorter than 200 s.
	both := make([]float64, 8)
	for i := 4; i < 8; i++ {
		both[i] = 2500
	}
	cases := []struct {
		name    string
		grid    []Window
		offsets []float64
		want    string
	}{
		{
			name:    "the side before the boundary",
			grid:    denseGrid(points, 45, 60),
			offsets: before,
			want:    "the side before the boundary is shorter than 200 s of film",
		},
		{
			name:    "the side after the boundary",
			grid:    denseGrid(points, 45, 60),
			offsets: after,
			want:    "the side after the boundary is shorter than 200 s of film",
		},
		{
			name:    "both sides",
			grid:    denseGrid(8, 15, 20),
			offsets: both,
			want:    "both sides are shorter than 200 s of film",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pw := BuildSegments(tc.grid, tc.offsets, flatQualities(len(tc.grid), 0.9), policy, DefaultThresholds)
			if !strings.Contains(pw.RejectedReason, tc.want) {
				t.Fatalf("rejected_reason = %q, want it to contain %q", pw.RejectedReason, tc.want)
			}
			if strings.Contains(pw.RejectedReason, "one side") {
				t.Fatalf("rejected_reason = %q, want the side named", pw.RejectedReason)
			}
		})
	}
}

// TestBuildSegmentsNamesASparseSide keeps the length rule from swallowing the
// evidence rule: the two-point island is 90 s of film at a 30 s floor, so it is
// long enough, and the point count — naming the after side — is what refuses it.
func TestBuildSegmentsNamesASparseSide(t *testing.T) {
	const points = 30
	offsets := make([]float64, points)
	for i := 14; i <= 15; i++ {
		offsets[i] = 2500
	}
	policy := DefaultPiecewisePolicy()
	policy.MinSegmentSec = 30

	pw := BuildSegments(denseGrid(points, 45, 60), offsets, flatQualities(points, 0.9), policy, DefaultThresholds)
	want := "the side after the boundary has fewer than three checkpoints"
	if !strings.Contains(pw.RejectedReason, want) {
		t.Fatalf("rejected_reason = %q, want it to contain %q", pw.RejectedReason, want)
	}
	if strings.Contains(pw.RejectedReason, "one side") {
		t.Fatalf("rejected_reason = %q, want the side named", pw.RejectedReason)
	}
}

// TestBuildSegmentsKeepsTheSecondBoundaryAfterAMerge pins the join-position
// invariant: the first join (a 135 s middle at a 200 s floor) merges away, and
// the surviving second join keeps the position its rule checked — the midpoint
// of raw 16 and 17, 772.5 s — not a position recomputed after the merge.
func TestBuildSegmentsKeepsTheSecondBoundaryAfterAMerge(t *testing.T) {
	const points = 30
	offsets := make([]float64, points)
	for i := 14; i <= 16; i++ {
		offsets[i] = 2500
	}
	for i := 17; i < points; i++ {
		offsets[i] = 5000
	}
	policy := DefaultPiecewisePolicy()
	policy.MinSegmentSec = 200

	pw := BuildSegments(denseGrid(points, 45, 60), offsets, flatQualities(points, 0.9), policy, DefaultThresholds)
	if len(pw.Segments) != 2 || len(pw.Boundaries) != 1 {
		t.Fatalf("segments/boundaries = %d/%d, want 2/1: the first join merges away (%+v)",
			len(pw.Segments), len(pw.Boundaries), pw.Segments)
	}
	if got := pw.Boundaries[0].AtSec; got != 772.5 {
		t.Fatalf("surviving boundary at %v s, want 772.5: the precomputed join position", got)
	}
	if got := []int{pw.Segments[0].Points, pw.Segments[1].Points}; got[0] != 17 || got[1] != 13 {
		t.Fatalf("points = %v, want 17/13 after the merge", got)
	}
	if pw.RejectedReason == "" {
		t.Fatal("rejected_reason is empty: the short first join must still be reported")
	}
	var at float64
	if _, err := fmt.Sscanf(pw.RejectedReason, "boundary at %f s", &at); err != nil {
		t.Fatalf("rejected_reason = %q, want it to open with the boundary's time: %v", pw.RejectedReason, err)
	}
	if got := math.Abs(at - 637.5); got > 1e-9 {
		t.Fatalf("rejected_reason names %v s, want the merged first join at 637.5 s", at)
	}
}

// TestBuildSegmentsRefusesATwoCutFilmWithAShortMiddle is the live twocuts15
// fixture: 15 s removed at 270 s and at 315 s, so the middle segment is 45 s of
// film. It is genuinely shorter than 120 s, so the plan stays refused — the
// coarse length rule refuses it before any probe could be spent — and the reason
// names the short side, not the one-point middle's symptom.
func TestBuildSegmentsRefusesATwoCutFilmWithAShortMiddle(t *testing.T) {
	windows, err := PlanWindowsEvery(filmTiming(600), 45, 60)
	if err != nil {
		t.Fatalf("PlanWindowsEvery: %v", err)
	}
	if len(windows) != 12 {
		t.Fatalf("windows = %d, want the lab's 12", len(windows))
	}
	if got := windowCentreSec(windows[6]); got != 292.5 {
		t.Fatalf("window 6 centre = %v s, want 292.5: the fixture must straddle the 270 s join", got)
	}
	offsets := []float64{
		-314, -332.375, -332.25, -332.25, -357.875, -357.875,
		14670.5, 29672.125, 29671.5, 29642, 29664.625, 29667.375,
	}
	qualities := []float64{
		0.367, 0.423, 0.429, 0.343, 0.544, 0.385,
		0.265, 0.207, 0.235, 0.208, 0.264, 0.223,
	}
	for i, q := range qualities {
		if q < DefaultThresholds.LowQuality {
			t.Fatalf("quality %d = %v, want above the floor %v: twocuts15 drops no point",
				i, q, DefaultThresholds.LowQuality)
		}
	}

	pw := BuildSegments(windows, offsets, qualities, DefaultPiecewisePolicy(), DefaultThresholds)
	if len(pw.Segments) != 2 {
		t.Fatalf("segments = %d, want the 2 surviving runs (%+v)", len(pw.Segments), pw.Segments)
	}
	const want = "boundary at 270.0 s is not confident enough (the side after the boundary is shorter than 120 s of film)"
	if pw.RejectedReason != want {
		t.Fatalf("rejected_reason = %q, want %q", pw.RejectedReason, want)
	}
}

// TestBuildSegmentsDroppedPointOffAJoinStaysDropped is invariant 4: the fix
// excuses a straddler at a join, never re-admits a low-quality point to the DP.
// The outlier here is away from any boundary, so the plan stays one segment; if
// the point ever entered the DP its 5 s offset would split the flat timeline.
func TestBuildSegmentsDroppedPointOffAJoinStaysDropped(t *testing.T) {
	const points = 12
	offsets := make([]float64, points)
	for i := range offsets {
		offsets[i] = 400
	}
	qualities := flatQualities(points, 0.9)
	qualities[3] = 0.05
	offsets[3] = 5000

	pw := BuildSegments(denseGrid(points, 45, 60), offsets, qualities, DefaultPiecewisePolicy(), DefaultThresholds)
	if len(pw.Segments) != 1 || len(pw.Boundaries) != 0 {
		t.Fatalf("segments/boundaries = %d/%d, want 1/0: an off-join point must stay dropped (%+v)",
			len(pw.Segments), len(pw.Boundaries), pw.Segments)
	}
	if pw.RejectedReason != "" {
		t.Fatalf("rejected_reason = %q, want empty: one plateau is the ordinary job", pw.RejectedReason)
	}
	if !pw.oneSegment() {
		t.Fatal("oneSegment() is false for the accepted one-segment plan")
	}
}

// TestBuildSegmentsMergesShortRuns: a three-point island at the shipped grid
// measures 135 s of film, so the default 200 s floor is what makes it a
// measurement accident rather than an edit here. At the shipped 120 s the same
// island is a real segment — that is the corrected meaning of the rule, pinned
// by twocuts20's 142.5 s tail.
func TestBuildSegmentsMergesShortRuns(t *testing.T) {
	const points = 30
	offsets := make([]float64, points)
	for i := 14; i <= 16; i++ {
		offsets[i] = 2500
	}
	policy := DefaultPiecewisePolicy()
	policy.MinSegmentSec = 200
	pw := BuildSegments(denseGrid(points, 45, 60), offsets, flatQualities(points, 0.9), policy, DefaultThresholds)
	if len(pw.Segments) != 1 {
		t.Fatalf("segments = %d, want 1: a 135 s island is shorter than min_segment_sec (%v s)",
			len(pw.Segments), policy.MinSegmentSec)
	}
	if pw.Segments[0].Points != points {
		t.Fatalf("merged segment covers %d points, want %d", pw.Segments[0].Points, points)
	}
}

// TestBuildSegmentsDropsNothingWhenQualityIsHigh: the quality gate only removes
// points that cannot testify.
func TestBuildSegmentsDropsNothingWhenQualityIsHigh(t *testing.T) {
	const points = 160
	offsets := make([]float64, points)
	for i := points / 2; i < points; i++ {
		offsets[i] = 2500
	}
	pw := BuildSegments(denseGrid(points, 45, 60), offsets, flatQualities(points, 0.9), DefaultPiecewisePolicy(), DefaultThresholds)
	covered := 0
	for _, segment := range pw.Segments {
		covered += segment.Points
	}
	if covered != points {
		t.Fatalf("segments cover %d points, want all %d: nothing was below the quality floor", covered, points)
	}
}

// TestBuildSegmentsCapsSegments: a jagged timeline that wants five segments is
// cut down to MaxSegments by dropping the cheapest splits, not by refusing.
func TestBuildSegmentsCapsSegments(t *testing.T) {
	const plateaus = 5
	const perPlateau = 40
	points := plateaus * perPlateau
	offsets := make([]float64, points)
	for i := range offsets {
		offsets[i] = float64(i/perPlateau) * 500
	}
	policy := DefaultPiecewisePolicy()
	policy.MaxSegments = 3
	pw := BuildSegments(denseGrid(points, 45, 60), offsets, flatQualities(points, 0.9), policy, DefaultThresholds)
	if len(pw.Segments) != 3 {
		t.Fatalf("segments = %d, want the cap 3", len(pw.Segments))
	}
	if len(pw.Boundaries) != 2 {
		t.Fatalf("boundaries = %d, want 2", len(pw.Boundaries))
	}
	if pw.RejectedReason != "" {
		t.Fatalf("rejected_reason = %q, want empty: a cap that still leaves three segments is not a rejection",
			pw.RejectedReason)
	}
}

// TestBuildSegmentsRespectsMinStepMS: 2 x StableSpreadMS is the smallest real
// step, so 50 ms is jitter and 100 ms is a cut.
func TestBuildSegmentsRespectsMinStepMS(t *testing.T) {
	const points = 160
	if got := DefaultThresholds.MinStepMS(); math.Abs(got-80) > 1e-9 {
		t.Fatalf("MinStepMS() = %v, want 80 (2 x the 40 ms stable band)", got)
	}
	for _, tc := range []struct {
		step float64
		want int
	}{
		{step: 50, want: 1},
		{step: 100, want: 2},
	} {
		offsets := make([]float64, points)
		for i := points / 2; i < points; i++ {
			offsets[i] = tc.step
		}
		pw := BuildSegments(denseGrid(points, 45, 60), offsets, flatQualities(points, 0.9), DefaultPiecewisePolicy(), DefaultThresholds)
		if len(pw.Segments) != tc.want {
			t.Fatalf("a %v ms step produced %d segments, want %d (%q)",
				tc.step, len(pw.Segments), tc.want, pw.RejectedReason)
		}
	}
}

// TestBuildSegmentsNeedsEnoughPoints: six confident checkpoints are the shipped
// plan, and the shipped plan cannot be segmented.
func TestBuildSegmentsNeedsEnoughPoints(t *testing.T) {
	const points = 6
	offsets := make([]float64, points)
	for i := range offsets {
		offsets[i] = 400
	}
	pw := BuildSegments(denseGrid(points, 300, 60), offsets, flatQualities(points, 0.9), DefaultPiecewisePolicy(), DefaultThresholds)
	if pw.RejectedReason != reasonTooFewPoints {
		t.Fatalf("rejected_reason = %q, want %q", pw.RejectedReason, reasonTooFewPoints)
	}
	if len(pw.Segments) != 0 {
		t.Fatalf("segments = %d, want none: there is no evidence to describe", len(pw.Segments))
	}
	if pw.DominantOffsetMS != 400 {
		t.Fatalf("dominant offset = %v, want the median of the points that did testify (400)", pw.DominantOffsetMS)
	}
}

// TestPiecewisePolicyDefaults pins the shipped block and the normalisation that
// makes an absent one legal: off, and the documented numbers behind it.
func TestPiecewisePolicyDefaults(t *testing.T) {
	shipped := DefaultPiecewisePolicy()
	if shipped.Enabled {
		t.Fatal("the shipped piecewise policy is enabled: D5 makes segmentation opt-in")
	}
	want := PiecewisePolicy{StepSec: 45, WindowSec: 60, SplitPenaltyMS: 250, MinSegmentSec: 120, MaxSegments: 12}
	if shipped.Normalised() != want {
		t.Fatalf("DefaultPiecewisePolicy() = %+v, want %+v", shipped, want)
	}
	// The zero value means the same thing: off at the documented numbers, which
	// is why an absent settings block needs no migration and no flag (D1).
	if zero := (PiecewisePolicy{}); zero.Normalised() != want {
		t.Fatalf("zero policy normalises to %+v, want %+v", zero.Normalised(), want)
	}
	if !(PiecewisePolicy{}).IsZero() || !shipped.IsZero() {
		t.Fatal("the shipped policy is not its own zero value: every report would grow a piecewise key")
	}
	enabled := shipped
	enabled.Enabled = true
	if enabled.IsZero() {
		t.Fatal("an enabled policy is reported as zero: the report would not say what it ran")
	}
	tuned := shipped
	tuned.StepSec = 30
	if tuned.IsZero() {
		t.Fatal("a tuned policy is reported as zero: the report would not say what it ran")
	}
}

// driftCheckpoints is n checkpoints on a 60 s window grid: centres stepSec
// apart from start+30, offsets following a line of slopeMSPerSec from base.
// It is the dense-plan shape ResidualDrift is measured on.
func driftCheckpoints(start, stepSec float64, n int, base, slopeMSPerSec, quality float64) []Checkpoint {
	out := make([]Checkpoint, n)
	for i := 0; i < n; i++ {
		out[i] = Checkpoint{
			PositionPct:   i,
			SliceStartSec: start + float64(i)*stepSec,
			SliceLenSec:   60,
			OffsetMS:      base + slopeMSPerSec*float64(i)*stepSec,
			Quality:       quality,
		}
	}
	return out
}

// cutPlan is an accepted piecewise plan over the given zero-based runs.
func cutPlan(segments ...Segment) *Piecewise {
	return &Piecewise{Segments: segments}
}

// globalFit is the line FitTimeline draws over every checkpoint's window
// centre — the contaminated measurement ResidualDrift must not use.
func globalFit(cps []Checkpoint, th Thresholds) LineFit {
	windows := make([]Window, len(cps))
	offsets := make([]float64, len(cps))
	qualities := make([]float64, len(cps))
	for i, c := range cps {
		windows[i] = Window{FilmStartSec: c.SliceStartSec + c.SliceLenSec/2}
		offsets[i] = c.OffsetMS
		qualities[i] = c.Quality
	}
	return FitTimeline(windows, offsets, qualities, nil, th)
}

// TestResidualDriftWorstSegment pins the reading: three runs, the middle one
// drifting 2.5 ms/s and the last 4.0 ms/s, so the worst is the last run's and
// the index is zero-based.
func TestResidualDriftWorstSegment(t *testing.T) {
	plan := cutPlan(
		Segment{StartSec: 0, EndSec: 1500},
		Segment{StartSec: 1500, EndSec: 3000},
		Segment{StartSec: 3000, EndSec: 4500},
	)
	cps := append(driftCheckpoints(0, 45, 5, 1000, 0, 0.9),
		driftCheckpoints(1500, 45, 5, 2000, 2.5, 0.9)...)
	cps = append(cps, driftCheckpoints(3000, 45, 5, 3000, 4.0, 0.9)...)

	slope, segment, ok := ResidualDrift(cps, plan, DefaultThresholds)
	if !ok {
		t.Fatal("ResidualDrift() ok = false, want the steepest run reported")
	}
	if math.Abs(slope-4.0) > 1e-9 {
		t.Fatalf("slope = %v ms/s, want 4.0", slope)
	}
	if segment != 2 {
		t.Fatalf("segment = %d, want 2 (zero-based worst run)", segment)
	}
}

// TestResidualDriftIgnoresCrossBoundaryPairs reproduces #239's false number: a
// 2 s re-cut with flat runs gives the global line a large slope because the
// pairs that straddle the join dominate its median, while no run drifts.
func TestResidualDriftIgnoresCrossBoundaryPairs(t *testing.T) {
	plan := cutPlan(
		Segment{StartSec: 0, EndSec: 1500},
		Segment{StartSec: 1500, EndSec: 3000},
	)
	cps := append(driftCheckpoints(1320, 45, 4, 1000, 0, 0.9),
		driftCheckpoints(1500, 45, 4, 3000, 0, 0.9)...)

	global := globalFit(cps, DefaultThresholds)
	if math.Abs(global.SlopeMSPerSec) <= 5 {
		t.Fatalf("global slope = %v ms/s, want a contaminated value above 5", global.SlopeMSPerSec)
	}

	if slope, segment, ok := ResidualDrift(cps, plan, DefaultThresholds); ok {
		t.Fatalf("ResidualDrift() = (%v, %d, true), want false: each run is flat", slope, segment)
	}
}

// TestResidualDriftAssignsByWindowCentre pins the assignment rule: with 60 s
// windows and a join at 1500 s, the checkpoint starting at 1485 s has its
// centre at 1515 s and belongs to the right-hand run. A start-based assignment
// would leave that run with three points — below the four-point minimum — and
// no fit at all.
func TestResidualDriftAssignsByWindowCentre(t *testing.T) {
	plan := cutPlan(
		Segment{StartSec: 0, EndSec: 1500},
		Segment{StartSec: 1500, EndSec: 3000},
	)
	cps := []Checkpoint{
		{SliceStartSec: 1440, SliceLenSec: 60, OffsetMS: 1000, Quality: 0.9},
		{SliceStartSec: 1485, SliceLenSec: 60, OffsetMS: 1000, Quality: 0.9},
		{SliceStartSec: 1500, SliceLenSec: 60, OffsetMS: 1060, Quality: 0.9},
		{SliceStartSec: 1545, SliceLenSec: 60, OffsetMS: 1240, Quality: 0.9},
		{SliceStartSec: 1590, SliceLenSec: 60, OffsetMS: 1420, Quality: 0.9},
	}

	slope, segment, ok := ResidualDrift(cps, plan, DefaultThresholds)
	if !ok {
		t.Fatal("ResidualDrift() ok = false: the 1485 s checkpoint was assigned by slice start")
	}
	if math.Abs(slope-4.0) > 1e-9 {
		t.Fatalf("slope = %v ms/s, want 4.0", slope)
	}
	if segment != 1 {
		t.Fatalf("segment = %d, want 1", segment)
	}
}

// TestResidualDriftNoCut covers every plan that is not an accepted multi-run
// cut: there is no residual to name and nothing may be guessed at.
func TestResidualDriftNoCut(t *testing.T) {
	cps := driftCheckpoints(0, 45, 5, 1000, 4, 0.9)
	cases := []struct {
		name string
		plan *Piecewise
	}{
		{"nil plan", nil},
		{"one segment", cutPlan(Segment{StartSec: 0, EndSec: 3000})},
		{"rejected plan", &Piecewise{
			Segments:       []Segment{{StartSec: 0, EndSec: 1500}, {StartSec: 1500, EndSec: 3000}},
			RejectedReason: reasonTooFewPoints,
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if slope, segment, ok := ResidualDrift(cps, tc.plan, DefaultThresholds); ok {
				t.Fatalf("ResidualDrift() = (%v, %d, true), want false", slope, segment)
			}
		})
	}
}

// TestResidualDriftZeroThresholdsUsesDefaults: a hand-built report with no
// table must not read as a drift. With a literal zero table every non-zero R²
// and a zero slope clear the drift rule, so the helper falls back to the
// shipped thresholds.
func TestResidualDriftZeroThresholdsUsesDefaults(t *testing.T) {
	plan := cutPlan(
		Segment{StartSec: 0, EndSec: 1500},
		Segment{StartSec: 1500, EndSec: 3000},
	)
	cps := append(driftCheckpoints(0, 45, 5, 1000, 0, 0.9),
		driftCheckpoints(1500, 45, 5, 2000, 0, 0.9)...)

	if slope, segment, ok := ResidualDrift(cps, plan, Thresholds{}); ok {
		t.Fatalf("ResidualDrift() = (%v, %d, true) with a zero table, want false", slope, segment)
	}
}

// TestResidualDriftThreePointsAreNotEnough: three points are not a sample. The
// median of only three pairwise slopes is the one pair that straddles a bad end
// point, so one bad match *becomes* the slope; the four-point minimum skips the
// run before that can happen.
func TestResidualDriftThreePointsAreNotEnough(t *testing.T) {
	plan := cutPlan(
		Segment{StartSec: 0, EndSec: 1500},
		Segment{StartSec: 1500, EndSec: 3000},
	)
	cps := driftCheckpoints(0, 45, 5, 1000, 0, 0.9)
	cps = append(cps, driftCheckpoints(1500, 45, 3, 2000, 4.0, 0.9)...)
	cps[len(cps)-1].OffsetMS += 250 // the poisoned end point

	if slope, segment, ok := ResidualDrift(cps, plan, DefaultThresholds); ok {
		t.Fatalf("ResidualDrift() = (%v, %d, true), want false: three points are not a sample", slope, segment)
	}
}

// TestResidualDriftCleanThreePointsAreNotEnough pins the four-point floor on a
// run the residual gate has no reason to refuse: the three points sit exactly
// on their line (R² = 1, residual 0), so only the sample-size rule can skip
// them. With a three-point floor this run is reported as the 4.0 ms/s drift it
// looks like — the number a single bad end point would later manufacture there.
func TestResidualDriftCleanThreePointsAreNotEnough(t *testing.T) {
	plan := cutPlan(
		Segment{StartSec: 0, EndSec: 1500},
		Segment{StartSec: 1500, EndSec: 3000},
	)
	cps := driftCheckpoints(0, 45, 5, 1000, 0, 0.9)
	cps = append(cps, driftCheckpoints(1500, 45, 3, 2000, 4.0, 0.9)...)

	// Fixture guard: the run is a textbook line (slope 4.0, residual 0), so
	// it is the four-point floor and not the residual gate that refuses it.
	// The fit still reports the line, but three points cannot be classified as
	// a drift — the corrected gate requires four confident points before a
	// factor may be emitted.
	if fit := globalFit(cps[5:], DefaultThresholds); fit.Shape != ShapeInsufficient ||
		math.Abs(fit.SlopeMSPerSec-4.0) > 1e-9 || fit.MaxResidualMS > 1e-9 {
		t.Fatalf("cleaned run = (%q, slope %v, residual %v ms), want an insufficient line at 4.0 ms/s on its line: the fixture is not clean",
			fit.Shape, fit.SlopeMSPerSec, fit.MaxResidualMS)
	}

	if slope, segment, ok := ResidualDrift(cps, plan, DefaultThresholds); ok {
		t.Fatalf("ResidualDrift() = (%v, %d, true), want false: three points are not a sample", slope, segment)
	}
}

// TestResidualDriftRejectsPoisonedEndpoints: the inlier gate trims a lone bad
// checkpoint — one witness cannot convict the line it is the only outlier
// against — but two points off the line leave too few inliers to fit. R² is
// taken about zero, so a large absolute offset keeps it near 1 even for a line
// the end points have bent; the inlier count is what refuses it.
func TestResidualDriftRejectsPoisonedEndpoints(t *testing.T) {
	plan := cutPlan(
		Segment{StartSec: 0, EndSec: 1500},
		Segment{StartSec: 1500, EndSec: 3000},
	)
	clean := append(driftCheckpoints(0, 45, 5, 1000, 4.0, 0.9),
		driftCheckpoints(1500, 45, 5, 2000, 0, 0.9)...)

	slope, segment, ok := ResidualDrift(clean, plan, DefaultThresholds)
	if !ok || math.Abs(slope-4.0) > 1e-9 || segment != 0 {
		t.Fatalf("ResidualDrift(clean) = (%v, %d, %v), want (4.0, 0, true)", slope, segment, ok)
	}

	// One poisoned end point is exactly what the inlier gate exists to trim:
	// the five-point Theil–Sen line ignores it and the run is still a drift.
	poisoned := append([]Checkpoint(nil), clean...)
	poisoned[4].OffsetMS += 300 // 300 ms past the line: beyond the inlier band

	if slope, segment, ok := ResidualDrift(poisoned, plan, DefaultThresholds); !ok ||
		math.Abs(slope-4.0) > 1e-9 || segment != 0 {
		t.Fatalf("ResidualDrift(one poisoned point) = (%v, %d, %v), want (4.0, 0, true): a single outlier is trimmed",
			slope, segment, ok)
	}

	// Two poisoned points leave only three inliers, below the four-point
	// floor, so the run is refused rather than corrected.
	poisoned[0].OffsetMS += 300

	if slope, segment, ok := ResidualDrift(poisoned, plan, DefaultThresholds); ok {
		t.Fatalf("ResidualDrift(two poisoned points) = (%v, %d, true), want false: too few inliers remain", slope, segment)
	}
}

// TestResidualDriftTieKeepsLowerIndex: two runs of equal |slope| are equally
// bad, so the reported index has to be deterministic and the lower one.
func TestResidualDriftTieKeepsLowerIndex(t *testing.T) {
	plan := cutPlan(
		Segment{StartSec: 0, EndSec: 1500},
		Segment{StartSec: 1500, EndSec: 3000},
	)
	cps := append(driftCheckpoints(0, 45, 5, 1000, 4.0, 0.9),
		driftCheckpoints(1500, 45, 5, 2000, -4.0, 0.9)...)

	slope, segment, ok := ResidualDrift(cps, plan, DefaultThresholds)
	if !ok {
		t.Fatal("ResidualDrift() ok = false, want one of the equal-magnitude runs reported")
	}
	if segment != 0 {
		t.Fatalf("segment = %d, want 0: a tie keeps the lower index", segment)
	}
	if math.Abs(slope-4.0) > 1e-9 {
		t.Fatalf("slope = %v ms/s, want the lower-index run's +4.0", slope)
	}
}

// TestResidualDriftExcludesLowQuality: an unreadable checkpoint inside a run is
// a non-match, not evidence. Five points on one 4.0 ms/s line with three below
// LowQuality leave only two points, so the run is skipped. The guard drops only
// the drift-quality floor, not the quality gate: with DriftQuality = 0
// FitTimeline reads all five as a drift, which is what makes this test prove
// ResidualDrift's own quality filter ran rather than the fit having quietly
// excluded them.
func TestResidualDriftExcludesLowQuality(t *testing.T) {
	plan := cutPlan(
		Segment{StartSec: 0, EndSec: 1500},
		Segment{StartSec: 1500, EndSec: 3000},
	)
	cps := driftCheckpoints(0, 45, 5, 1000, 0, 0.9)
	run := driftCheckpoints(1500, 45, 5, 2000, 4.0, 0.9)
	for i := 0; i < 3; i++ {
		run[i].Quality = 0.05 // below LowQuality: a non-match, not evidence
	}
	cps = append(cps, run...)

	ungated := DefaultThresholds
	ungated.DriftQuality = 0 // remove the drift floor so the five points speak
	if fit := globalFit(run, ungated); fit.Shape != ShapeDrift || math.Abs(fit.SlopeMSPerSec-4.0) > 1e-9 {
		t.Fatalf("ungated run = (%q, %v), want a 4.0 ms/s drift: the test would not prove the gate", fit.Shape, fit.SlopeMSPerSec)
	}
	if slope, segment, ok := ResidualDrift(cps, plan, DefaultThresholds); ok {
		t.Fatalf("ResidualDrift() = (%v, %d, true), want false: the gate leaves two points", slope, segment)
	}
}

// TestPiecewisePolicyValidation pins the sync.strategy ranges, message and
// all: the settings layer prefixes them with the section key.
func TestPiecewisePolicyValidation(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(*PiecewisePolicy)
		wantErr string
	}{
		{"shipped", func(*PiecewisePolicy) {}, ""},
		{"enabled at the shipped numbers", func(p *PiecewisePolicy) { p.Enabled = true }, ""},
		{"step too small", func(p *PiecewisePolicy) { p.StepSec = 5 }, "piecewise.step_sec must be 15..300"},
		{"step too large", func(p *PiecewisePolicy) { p.StepSec = 301 }, "piecewise.step_sec must be 15..300"},
		{"window too small", func(p *PiecewisePolicy) { p.WindowSec = 19 }, "piecewise.window_sec must be 20..190"},
		{"window too large", func(p *PiecewisePolicy) { p.WindowSec = 200 }, "piecewise.window_sec must be 20..190"},
		{"window wider than two steps", func(p *PiecewisePolicy) { p.StepSec = 20; p.WindowSec = 60 }, "piecewise.window_sec must be at most twice step_sec"},
		{"penalty too small", func(p *PiecewisePolicy) { p.SplitPenaltyMS = 10 }, "piecewise.split_penalty_ms must be 50..5000"},
		{"segment too short", func(p *PiecewisePolicy) { p.MinSegmentSec = 10 }, "piecewise.min_segment_sec must be 30..3600"},
		{"too few segments", func(p *PiecewisePolicy) { p.MaxSegments = 1 }, "piecewise.max_segments must be 2..40"},
		{"window past the search bound", func(p *PiecewisePolicy) { p.Enabled = true; p.StepSec = 90; p.WindowSec = 180 }, "when piecewise is enabled"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			policy := DefaultPiecewisePolicy()
			tc.mutate(&policy)
			err := policy.validate()
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("validate() = %v, want nil", err)
			case tc.wantErr != "" && err == nil:
				t.Fatalf("validate() = nil, want %q", tc.wantErr)
			case tc.wantErr != "" && !strings.Contains(err.Error(), tc.wantErr):
				t.Fatalf("validate() = %v, want it to contain %q", err, tc.wantErr)
			}
		})
	}
}

// TestResidualDriftPre312ThresholdsRefuseATwoPointLine reproduces a report
// persisted before #312: its thresholds JSON carries no drift_quality,
// drift_min_points or drift_inlier_residual_ms, so decoding it leaves all three
// zero. With a zero inlier band and a zero point floor the gate would accept the
// two checkpoints the robust line happens to pass through; ResidualDrift must
// fall back to the shipped table and refuse a two-point line.
func TestResidualDriftPre312ThresholdsRefuseATwoPointLine(t *testing.T) {
	pre312 := DefaultThresholds
	pre312.DriftQuality, pre312.DriftMinPoints, pre312.DriftInlierResidualMS = 0, 0, 0

	plan := cutPlan(
		Segment{StartSec: 0, EndSec: 1500},
		Segment{StartSec: 1500, EndSec: 3000},
	)
	// Four checkpoints in the first run: the fitted line passes exactly through
	// the first two (centres 30 and 60 s, a 2 ms/s line) and misses the pair
	// at 90 s. A zero band therefore leaves exactly those two inliers; the
	// shipped 40 ms band and four-point floor leave the run without a drift.
	cps := []Checkpoint{
		{SliceStartSec: 0, SliceLenSec: 60, OffsetMS: 0, Quality: 0.9},
		{SliceStartSec: 30, SliceLenSec: 60, OffsetMS: 60, Quality: 0.9},
		{SliceStartSec: 60, SliceLenSec: 60, OffsetMS: 100, Quality: 0.9},
		{SliceStartSec: 60, SliceLenSec: 60, OffsetMS: 200, Quality: 0.9},
	}

	if slope, segment, ok := ResidualDrift(cps, plan, pre312); ok {
		t.Fatalf("ResidualDrift() = (%v, %d, true), want false: two points cannot define a drift",
			slope, segment)
	}
}
