package analyze

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"testing"

	"github.com/Subject412/dubarr/backend/internal/sync"
)

// --- the twocuts20 fixture ------------------------------------------------

// twoCuts20 is the live #248 fixture: a 600 s film with 20 s removed at 180 s
// and at 420 s. Every checkpoint is above the quality floor, so the coarse plan
// survives the length rule with joins at 180 s and 405 s — the second one is
// 15 s from the true cut and is what fine join placement must move.
func twoCuts20(t *testing.T) ([]Window, []float64, []float64) {
	t.Helper()
	windows, err := PlanWindowsEvery(filmTiming(600), 45, 60)
	if err != nil {
		t.Fatalf("PlanWindowsEvery: %v", err)
	}
	if len(windows) != 12 {
		t.Fatalf("windows = %d, want the lab's 12", len(windows))
	}
	offsets := []float64{
		-314, -332.375, -332.25, -332.25, 19642.125, 19672.125,
		19670.5, 19672.125, 19671.5, 39672.25, 39664.75, 39664.5,
	}
	qualities := []float64{
		0.367, 0.423, 0.429, 0.334, 0.418, 0.174,
		0.505, 0.179, 0.228, 0.204, 0.392, 0.275,
	}
	return windows, offsets, qualities
}

// twoCutsConfig is the shipped piecewise policy at the lab's grid.
func twoCutsConfig() Config {
	cfg := DefaultConfig()
	cfg.ParallelCheckpoints = 1
	cfg.Piecewise = DefaultPiecewisePolicy()
	cfg.Piecewise.Enabled = true
	return cfg
}

// --- the scripted probe seam ----------------------------------------------

// probeCall is one position/flank the analyser asked the prober to cut.
type probeCall struct {
	targetFilmSec float64
	donorFilmSec  float64
	lenSec        float64
	id            int
}

// scriptedProber is the Prober half of the seam: it cuts nothing, but it
// returns the Window and Slice a real slicer would, with both explicit seeks
// encoded in the target path so the fake engine can answer deterministically.
// It also implements Release, so the analyser's release of a probe window is
// observable.
type scriptedProber struct {
	calls    []probeCall
	released []int
}

func (p *scriptedProber) Probe(_ context.Context, targetFilmSec, donorFilmSec, lenSec float64, id int) (Window, Slice, error) {
	p.calls = append(p.calls, probeCall{targetFilmSec, donorFilmSec, lenSec, id})
	w := Window{
		PositionPct:   id,
		FilmStartSec:  targetFilmSec,
		LenSec:        lenSec,
		TargetSeekSec: targetFilmSec,
		DonorSeekSec:  donorFilmSec,
	}
	return w, Slice{
		TargetPath:     probePath(targetFilmSec, donorFilmSec),
		DonorPath:      "probe-donor",
		EngineStartSec: 0,
		LenSec:         lenSec,
	}, nil
}

func (p *scriptedProber) Release(w Window) { p.released = append(p.released, w.PositionPct) }

// probePath is the address the fake engine reads: the two film positions the
// slice was cut at. No media is involved.
func probePath(targetFilmSec, donorFilmSec float64) string {
	return "probe:" + strconv.FormatFloat(targetFilmSec, 'g', -1, 64) +
		":" + strconv.FormatFloat(donorFilmSec, 'g', -1, 64)
}

func parseProbePath(path string) (targetFilmSec, donorFilmSec float64, ok bool) {
	parts := strings.Split(path, ":")
	if len(parts) != 3 || parts[0] != "probe" {
		return 0, 0, false
	}
	targetFilmSec, err := strconv.ParseFloat(parts[1], 64)
	if err != nil {
		return 0, 0, false
	}
	donorFilmSec, err = strconv.ParseFloat(parts[2], 64)
	if err != nil {
		return 0, 0, false
	}
	return targetFilmSec, donorFilmSec, true
}

// countingProber fails the test if a probe is spent at all: the ordinary-job
// tests assert zero.
type countingProber struct {
	calls int
}

func (p *countingProber) Probe(_ context.Context, targetFilmSec, donorFilmSec, lenSec float64, id int) (Window, Slice, error) {
	p.calls++
	return Window{}, Slice{}, fmt.Errorf("unexpected probe at %v s (donor %v s, id %d)", targetFilmSec, donorFilmSec, id)
}

// cutTruth is one join the fake engine knows: the true cut, the two flank
// offsets, and the probe-centre range that belongs to it.
type cutTruth struct {
	from, to        float64
	cutSec          float64
	leftMS, rightMS float64
}

// probeAnswerEngine answers the probe jobs the scripted prober returns, and
// delegates every other job to base. A probe whose window lies wholly on one
// side of the true cut matches that side's offset at zero lag; a window that
// straddles the cut matches both (a mixed window). unusable makes every probe
// a weak non-match, which is the "the material cannot place this join" case.
type probeAnswerEngine struct {
	base     Engine
	truths   []cutTruth
	unusable bool
	calls    int
}

func (e *probeAnswerEngine) Run(ctx context.Context, job sync.Job) (sync.Result, error) {
	targetFilmSec, donorFilmSec, ok := parseProbePath(job.TargetPath)
	if !ok {
		if e.base == nil {
			return sync.Result{}, fmt.Errorf("probeAnswerEngine: unexpected non-probe job")
		}
		return e.base.Run(ctx, job)
	}
	e.calls++
	if e.unusable {
		return echoResult(job, 0, 0.01), nil
	}
	centre := targetFilmSec + job.SliceLenSec/2
	var truth cutTruth
	found := false
	for _, candidate := range e.truths {
		if centre >= candidate.from && centre <= candidate.to {
			truth, found = candidate, true
			break
		}
	}
	if !found {
		return sync.Result{}, fmt.Errorf("probeAnswerEngine: no truth for probe at %v s", centre)
	}
	diffMS := (targetFilmSec - donorFilmSec) * 1000
	leftFlank := math.Abs(diffMS-truth.leftMS) < 1e-6
	rightFlank := math.Abs(diffMS-truth.rightMS) < 1e-6
	if !leftFlank && !rightFlank {
		return echoResult(job, 0, 0.01), nil
	}
	before := targetFilmSec+job.SliceLenSec <= truth.cutSec
	after := targetFilmSec >= truth.cutSec
	matches := (before && leftFlank) || (after && rightFlank) || (!before && !after)
	if matches {
		return echoResult(job, 0, 0.9), nil
	}
	return echoResult(job, 0, 0.01), nil
}

// centres lists the probe positions the analyser spent, in tens of seconds.
func (p *scriptedProber) centres() []float64 {
	out := make([]float64, 0, len(p.calls))
	for _, call := range p.calls {
		out = append(out, call.targetFilmSec+call.lenSec/2)
	}
	return out
}

// --- tests ----------------------------------------------------------------

// TestRefineJoinsNarrowsTheSecondDeletion is the crux: the coarse 405 s join is
// replaced by the probe bracket's midpoint, within the issue's ±5 s, and the
// report states the bracket's half-width — at most 4 s — instead of the 22.5 s
// anchor uncertainty.
func TestRefineJoinsNarrowsTheSecondDeletion(t *testing.T) {
	windows, offsets, qualities := twoCuts20(t)
	pw := BuildSegments(windows, offsets, qualities, DefaultPiecewisePolicy(), DefaultThresholds)
	if pw.RejectedReason != "" {
		t.Fatalf("coarse plan rejected: %q", pw.RejectedReason)
	}
	if pw.Boundaries[1].AtSec != 405 {
		t.Fatalf("coarse second boundary = %v s, want 405 before refinement", pw.Boundaries[1].AtSec)
	}

	prober := &scriptedProber{}
	engine := &probeAnswerEngine{truths: []cutTruth{
		{from: 0, to: 300, cutSec: 180, leftMS: -332.25, rightMS: 19642.125},
		{from: 300, to: 1e9, cutSec: 420, leftMS: 19671.5, rightMS: 39672.25},
	}}
	cfg := twoCutsConfig()
	cfg.Prober = prober

	if err := refineJoins(context.Background(), engine, cfg, nil, windows, &pw, DefaultThresholds); err != nil {
		t.Fatalf("refineJoins: %v", err)
	}
	if pw.RejectedReason != "" {
		t.Fatalf("refined plan rejected: %q", pw.RejectedReason)
	}
	second := pw.Boundaries[1]
	if math.Abs(second.AtSec-420) > 5 {
		t.Fatalf("refined second boundary = %v s, want 420 ± 5", second.AtSec)
	}
	if second.UncertaintySec > fineJoinSafeSec {
		t.Fatalf("refined uncertainty = %v s, want ≤ %v", second.UncertaintySec, fineJoinSafeSec)
	}
	if bracket := 2 * second.UncertaintySec; bracket > 2*fineJoinSafeSec {
		t.Fatalf("bracket width = %v s, want ≤ %v", bracket, 2*fineJoinSafeSec)
	}
	// The first join's coarse midpoint is exactly the true 180 s cut, and both
	// flank hypotheses match there: the window proves the edit is inside it, so
	// one position pins the join to 180.
	if first := pw.Boundaries[0]; math.Abs(first.AtSec-180) > 1e-9 {
		t.Fatalf("first boundary = %v s, want the true 180", first.AtSec)
	}
	if len(prober.calls) == 0 {
		t.Fatal("no probes spent: the 405 join must be placed by a probe")
	}
	if len(prober.released) != len(prober.calls) {
		t.Fatalf("released %d probe windows, cut %d", len(prober.released), len(prober.calls))
	}
	// The schedule: the 180 join spends one position (both flanks match on the
	// window centred on the cut); the 405 join needs three — the midpoint 405,
	// the left quarter 413.625 and the right three-quarter 425.03125 — and never
	// takes the old mixed 418.875.
	centres := prober.centres()
	wantSecond := []float64{405, 413.625, 425.03125}
	var gotSecond []float64
	for k := 2; k < len(centres); k += 2 { // one entry per position, left flank first
		gotSecond = append(gotSecond, centres[k])
	}
	if len(gotSecond) != len(wantSecond) {
		t.Fatalf("second join probes at %v, want %v", gotSecond, wantSecond)
	}
	for k, want := range wantSecond {
		if math.Abs(gotSecond[k]-want) > 1e-9 {
			t.Fatalf("second join probe %d at %v s, want %v s", k, gotSecond[k], want)
		}
	}
	if got := len(centres); got != 8 {
		t.Fatalf("probe calls = %d, want 8 (four positions, two flanks)", got)
	}
	// The refined position is the bracket's midpoint, which is inside the
	// measured bracket and within the 4 s resolution of the true 420 s edit.
	if math.Abs(second.AtSec-420) > fineJoinSafeSec {
		t.Fatalf("second join error = %v s, want ≤ %v", math.Abs(second.AtSec-420), fineJoinSafeSec)
	}
}

// TestRefineJoinsRefusesAnUnnarrowableJoin is the guard: a positive, gap-free
// deletion join the probes cannot place must refuse the plan, not render the
// coarse repeat. Every probe is a weak non-match, so the bracket never moves.
func TestRefineJoinsRefusesAnUnnarrowableJoin(t *testing.T) {
	windows, offsets, qualities := twoCuts20(t)
	pw := BuildSegments(windows, offsets, qualities, DefaultPiecewisePolicy(), DefaultThresholds)
	prober := &scriptedProber{}
	cfg := twoCutsConfig()
	cfg.Prober = prober

	before := append([]Segment(nil), pw.Segments...)
	if err := refineJoins(context.Background(), &probeAnswerEngine{unusable: true}, cfg, nil, windows, &pw, DefaultThresholds); err != nil {
		t.Fatalf("refineJoins: %v", err)
	}
	if pw.accepted() {
		t.Fatal("plan accepted: an unnarrowable triggering join must be refused")
	}
	for _, want := range []string{
		"boundary at 180.0 s",
		"not confident enough",
		"fine join placement could not narrow",
	} {
		if !strings.Contains(pw.RejectedReason, want) {
			t.Fatalf("rejected_reason = %q, want it to contain %q", pw.RejectedReason, want)
		}
	}
	// Six positions per join, two correlations each: the budget is spent, not
	// exceeded.
	for _, call := range prober.calls {
		if call.lenSec != fineJoinProbeSec {
			t.Fatalf("probe length = %v s, want %v", call.lenSec, fineJoinProbeSec)
		}
	}
	if got := len(prober.calls); got > fineJoinMaxProbes*2*len(pw.joins) {
		t.Fatalf("probes = %d, want ≤ %d", got, fineJoinMaxProbes*2*len(pw.joins))
	}
	// A rejected plan is never tiled: the segments keep the coarse edges.
	pw.tileToFilm(600)
	for k := range before {
		if pw.Segments[k] != before[k] {
			t.Fatalf("segment %d changed by tileToFilm on a rejected plan: %+v → %+v",
				k, before[k], pw.Segments[k])
		}
	}
}

// TestRefineJoinsRefusesWithoutAProber is the safety half of the guard: a
// piecewise caller with no prober at all refuses a wide positive join rather
// than publishing the coarse repeat.
func TestRefineJoinsRefusesWithoutAProber(t *testing.T) {
	_, offsets, qualities := twoCuts20(t)
	cfg := twoCutsConfig()
	cfg.AnalysisSource = AnalysisSourceWindows
	req := request(t.TempDir())
	req.DurationSec = 600
	// A slicer that is emphatically not a Prober: the checkpoints run, the
	// probe has nowhere to go.
	cfg.Slicer = wholeFileSlicer{TargetPath: req.TargetPath, DonorPath: req.DonorPath}
	engine := &scriptedEngine{offsets: offsets, qualities: qualities}

	report, err := Analyze(context.Background(), engine, cfg, req)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if report.Piecewise == nil || report.Piecewise.accepted() {
		t.Fatalf("piecewise = %+v, want a rejected plan", report.Piecewise)
	}
	if !strings.Contains(report.Piecewise.RejectedReason, "fine join placement could not narrow") {
		t.Fatalf("rejected_reason = %q, want the fine-join guard", report.Piecewise.RejectedReason)
	}
	if !strings.Contains(report.ReviewReason, "cut not confident") {
		t.Fatalf("review reason = %q, want the existing wrapper", report.ReviewReason)
	}
	// No render: the plan was never tiled to the film's 600 s.
	segments := report.Piecewise.Segments
	if got := segments[len(segments)-1].EndSec; got == 600 {
		t.Fatalf("last segment ends at the film's 600: a rejected plan must not be tiled")
	}
}

// TestFineJoinNoProbeOnCleanTimeline: one dense plateau has no join to place.
func TestFineJoinNoProbeOnCleanTimeline(t *testing.T) {
	offsets := make([]float64, 12)
	for i := range offsets {
		offsets[i] = -340
	}
	cfg := twoCutsConfig()
	prober := &countingProber{}
	cfg.Prober = prober
	req := request(t.TempDir())
	req.DurationSec = 600

	report, err := Analyze(context.Background(),
		&scriptedEngine{offsets: offsets, qualities: fillQualities(len(offsets), 0.9)}, cfg, req)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if prober.calls != 0 {
		t.Fatalf("probes = %d, want 0 on a clean timeline", prober.calls)
	}
	if report.Piecewise == nil || len(report.Piecewise.Segments) != 1 {
		t.Fatalf("piecewise = %+v, want one segment", report.Piecewise)
	}
}

// TestFineJoinNoProbeOnStraddlerJoin: remove20's join is excused, so its
// position is already measured and no probe is spent.
func TestFineJoinNoProbeOnStraddlerJoin(t *testing.T) {
	offsets := []float64{
		-314, -332.375, -332.25, -332.25, -357.875, -357.875,
		19671.5, 19672.125, 19671.5, 19672, 19664.625, 19667.375,
	}
	qualities := []float64{
		0.367, 0.423, 0.429, 0.343, 0.544, 0.437,
		0.069, 0.179, 0.228, 0.202, 0.204, 0.222,
	}
	cfg := twoCutsConfig()
	prober := &countingProber{}
	cfg.Prober = prober
	req := request(t.TempDir())
	req.DurationSec = 600

	report, err := Analyze(context.Background(),
		&scriptedEngine{offsets: offsets, qualities: qualities}, cfg, req)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if prober.calls != 0 {
		t.Fatalf("probes = %d, want 0: an excused straddler already placed the join", prober.calls)
	}
	if report.Piecewise == nil || len(report.Piecewise.Segments) != 2 {
		t.Fatalf("piecewise = %+v, want two segments", report.Piecewise)
	}
}

// TestFineJoinNoProbeOnInsertion: insert20's negative step means the render
// skips the extra donor scene, so there is no repeat to remove.
func TestFineJoinNoProbeOnInsertion(t *testing.T) {
	offsets := []float64{
		-314, -332.375, -332.25, -332.25, -357.875, -357.875,
		-20329.5, -20357.875, -20329.5, -20328, -20328, -20332.75,
	}
	qualities := []float64{
		0.367, 0.423, 0.429, 0.343, 0.544, 0.452,
		0.538, 0.154, 0.251, 0.192, 0.252, 0.237,
	}
	cfg := twoCutsConfig()
	prober := &countingProber{}
	cfg.Prober = prober
	req := request(t.TempDir())
	req.DurationSec = 600

	report, err := Analyze(context.Background(),
		&scriptedEngine{offsets: offsets, qualities: qualities}, cfg, req)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if prober.calls != 0 {
		t.Fatalf("probes = %d, want 0: an insertion is negative-step", prober.calls)
	}
	if report.Piecewise == nil || len(report.Piecewise.Segments) != 2 {
		t.Fatalf("piecewise = %+v, want two segments", report.Piecewise)
	}
}

// TestFineJoinNoProbeOnNarrowJoin: a join whose flanks are four seconds apart
// has a midpoint error of two seconds, already inside the budget.
func TestFineJoinNoProbeOnNarrowJoin(t *testing.T) {
	pw := Piecewise{
		Boundaries: []Boundary{{AtSec: 400, UncertaintySec: 2, StepMS: 20000}},
		Segments: []Segment{
			{StartSec: 0, EndSec: 400},
			{StartSec: 400, EndSec: 600},
		},
		joins: []joinEvidence{{
			leftCenter: 398, rightCenter: 402,
			leftOffset: 0, rightOffset: 20000,
		}},
	}
	prober := &countingProber{}
	cfg := twoCutsConfig()
	cfg.Prober = prober
	windows, err := PlanWindowsEvery(filmTiming(600), 45, 60)
	if err != nil {
		t.Fatalf("PlanWindowsEvery: %v", err)
	}

	if err := refineJoins(context.Background(), &probeAnswerEngine{}, cfg, nil, windows, &pw, DefaultThresholds); err != nil {
		t.Fatalf("refineJoins: %v", err)
	}
	if prober.calls != 0 {
		t.Fatalf("probes = %d, want 0 on a narrow join", prober.calls)
	}
	if pw.RejectedReason != "" {
		t.Fatalf("rejected: %q, want the coarse (already narrow) plan kept", pw.RejectedReason)
	}
}

// TestRefineJoinsProbeBudget bounds the pathological case: six positions per
// join and twenty-four per job. Both are refused, not rendered coarse.
func TestRefineJoinsProbeBudget(t *testing.T) {
	t.Run("per join", func(t *testing.T) {
		pw, windows := joinPlanFixture(1)
		prober := &scriptedProber{}
		cfg := twoCutsConfig()
		cfg.Prober = prober
		if err := refineJoins(context.Background(), &probeAnswerEngine{unusable: true}, cfg, nil, windows, &pw, DefaultThresholds); err != nil {
			t.Fatalf("refineJoins: %v", err)
		}
		if pw.accepted() {
			t.Fatal("plan accepted: six unusable positions must end in the guard")
		}
		if got := len(prober.calls); got != fineJoinMaxProbes*2 {
			t.Fatalf("probes = %d, want %d (six positions, two flanks)", got, fineJoinMaxProbes*2)
		}
	})
	t.Run("per job", func(t *testing.T) {
		pw, windows := joinPlanFixture(5)
		prober := &scriptedProber{}
		cfg := twoCutsConfig()
		cfg.Prober = prober
		if err := refineJoins(context.Background(), &probeAnswerEngine{unusable: true}, cfg, nil, windows, &pw, DefaultThresholds); err != nil {
			t.Fatalf("refineJoins: %v", err)
		}
		if pw.accepted() {
			t.Fatal("plan accepted: the per-job probe cap must end in the guard")
		}
		if got, want := len(prober.calls), fineJoinJobProbeCap*2; got != want {
			t.Fatalf("probes = %d, want the %d-position cap (%d correlations)", got, fineJoinJobProbeCap, want)
		}
	})
}

// TestRefineJoinsRejectsARefinedShortSide: a join that was long enough at its
// coarse midpoint may not be after the probe moves it; the plan is refused with
// the side named, exactly as the length rule says.
func TestRefineJoinsRejectsARefinedShortSide(t *testing.T) {
	// The coarse midpoint leaves exactly the 120 s minimum after it; the true
	// cut is 7 s later, so the refined join leaves 115.5 s and must refuse.
	pw := Piecewise{
		Boundaries: []Boundary{{AtSec: 480, UncertaintySec: 10, StepMS: 20000}},
		Segments: []Segment{
			{StartSec: 0, EndSec: 480},
			{StartSec: 480, EndSec: 600},
		},
		joins: []joinEvidence{{
			leftCenter: 470, rightCenter: 490,
			leftOffset: 0, rightOffset: 20000,
		}},
	}
	prober := &scriptedProber{}
	cfg := twoCutsConfig()
	cfg.Prober = prober
	engine := &probeAnswerEngine{truths: []cutTruth{
		{from: 0, to: 1e9, cutSec: 487, leftMS: 0, rightMS: 20000},
	}}
	if reason := fineJoinSideReason([]float64{480}, 600, 120); reason != "" {
		t.Fatalf("the coarse join is already short (%q); the refinement must be what rejects it", reason)
	}

	if err := refineJoins(context.Background(), engine, cfg, nil, []Window{{FilmStartSec: 0, LenSec: 600}}, &pw, DefaultThresholds); err != nil {
		t.Fatalf("refineJoins: %v", err)
	}
	if pw.accepted() {
		t.Fatalf("plan accepted at %v s, want the refined short tail refused", pw.Boundaries[0].AtSec)
	}
	if pw.Boundaries[0].AtSec <= 480 {
		t.Fatalf("refined boundary = %v s, want it moved past the coarse 480", pw.Boundaries[0].AtSec)
	}
	for _, want := range []string{
		"the side after the boundary",
		"shorter than 120 s of film",
	} {
		if !strings.Contains(pw.RejectedReason, want) {
			t.Fatalf("rejected_reason = %q, want it to contain %q", pw.RejectedReason, want)
		}
	}
}

// TestRefineJoinsCancelIsAnError: a cancelled context stops the job; it is not
// a plan rejection and must not be recorded as one.
func TestRefineJoinsCancelIsAnError(t *testing.T) {
	windows, offsets, qualities := twoCuts20(t)
	pw := BuildSegments(windows, offsets, qualities, DefaultPiecewisePolicy(), DefaultThresholds)
	cfg := twoCutsConfig()
	cfg.Prober = &scriptedProber{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := refineJoins(ctx, &probeAnswerEngine{}, cfg, nil, windows, &pw, DefaultThresholds)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("refineJoins error = %v, want context.Canceled", err)
	}
	if pw.RejectedReason != "" {
		t.Fatalf("rejected_reason = %q, want a cancellation to stay an error", pw.RejectedReason)
	}
}

// TestProbeResultCause pins the diagnostics that make a failed fine join
// explicable from the lab log. The old boolean collapsed four causes; the
// classifier must return them as distinct strings, and must agree with the
// boolean [probeFlank] derives from it at every boundary it uses.
func TestProbeResultCause(t *testing.T) {
	low := fineJoinQualityFloor
	strong := low + 0.2
	cases := []struct {
		name   string
		result sync.Result
		want   probeCause
	}{
		{"strong zero lag", sync.Result{CorrelationQuality: strong, OffsetMS: 0}, probeCauseOK},
		{"lag above tolerance", sync.Result{CorrelationQuality: strong, OffsetMS: fineJoinToleranceMS + 1}, probeCauseLag},
		{"negative lag above tolerance", sync.Result{CorrelationQuality: strong, OffsetMS: -fineJoinToleranceMS - 1}, probeCauseLag},
		{"lag at the tolerance edge", sync.Result{CorrelationQuality: strong, OffsetMS: fineJoinToleranceMS}, probeCauseOK},
		{"quality below the floor", sync.Result{CorrelationQuality: math.Nextafter(low, 0), OffsetMS: 0}, probeCauseQuality},
		{"quality at the floor", sync.Result{CorrelationQuality: low, OffsetMS: 0}, probeCauseOK},
		{"non-finite lag", sync.Result{CorrelationQuality: strong, OffsetMS: math.NaN()}, probeCauseQuality},
		{"infinite lag", sync.Result{CorrelationQuality: strong, OffsetMS: math.Inf(-1)}, probeCauseQuality},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := probeResultCause(c.result, DefaultThresholds)
			if got != c.want {
				t.Fatalf("cause = %q, want %q", got, c.want)
			}
			if ok := got == probeCauseOK; ok != (c.want == probeCauseOK) {
				t.Fatalf("cause %q and probeFlank's boolean disagree", got)
			}
		})
	}

	// The strings the failure paths beside the classifier set, and the ones it
	// returns, are the stable names a log search relies on.
	want := map[probeCause]string{
		probeCauseSeek:    "seek",
		probeCauseDecode:  "decode",
		probeCauseQuality: "quality",
		probeCauseLag:     "lag",
		probeCauseOK:      "ok",
	}
	seen := map[probeCause]bool{}
	for c, text := range want {
		if string(c) != text {
			t.Fatalf("cause = %q, want the stable string %q", c, text)
		}
		if seen[c] {
			t.Fatalf("cause %q is not distinct", c)
		}
		seen[c] = true
	}
}

// probeFuncEngine answers a probe job from a pure function. It is the seam the
// schedule, classification and convergence tests script directly.
type probeFuncEngine func(job sync.Job) (sync.Result, error)

func (f probeFuncEngine) Run(_ context.Context, job sync.Job) (sync.Result, error) {
	return f(job)
}

// TestRefineJoinsMixedProbeIsNotASide pins the live failure the first design
// mistook for a measurement: a window that straddles the edit returns the left
// hypothesis at quality 0.160 (live) and the right at 0.095 — neither above the
// 0.18 floor. That window is no information: the classifier must not move the
// bracket and must take the next scheduled fraction, never `lo` to the 0.16
// probe's edge. (A window where *both* flanks clear the floor is different: it
// proves the edit is inside the window and narrows the bracket to it.)
func TestRefineJoinsMixedProbeIsNotASide(t *testing.T) {
	const lo, hi = 410.0, 422.0
	pw := Piecewise{
		Boundaries: []Boundary{{AtSec: (lo + hi) / 2, UncertaintySec: (hi - lo) / 2, StepMS: 20000}},
		Segments: []Segment{
			{StartSec: 0, EndSec: (lo + hi) / 2},
			{StartSec: (lo + hi) / 2, EndSec: 600},
		},
		joins: []joinEvidence{{
			leftCenter: lo, rightCenter: hi,
			leftOffset: 0, rightOffset: 20000,
		}},
	}
	prober := &scriptedProber{}
	cfg := twoCutsConfig()
	cfg.Prober = prober
	engine := probeFuncEngine(func(job sync.Job) (sync.Result, error) {
		target, donor, ok := parseProbePath(job.TargetPath)
		if !ok {
			return sync.Result{}, fmt.Errorf("unexpected non-probe job at %q", job.TargetPath)
		}
		centre := target + job.SliceLenSec/2
		diff := (target - donor) * 1000
		if math.Abs(centre-416) < 1e-9 {
			if math.Abs(diff) < 1e-6 { // the left flank's donor seek
				return echoResult(job, 5.5, 0.160), nil
			}
			return echoResult(job, 0, 0.095), nil
		}
		// Every other position is unusable: only the bracket movement is under
		// test, so the join still ends in the guard with the coarse position.
		return echoResult(job, 0, 0.01), nil
	})

	if err := refineJoins(context.Background(), engine, cfg, nil, []Window{{FilmStartSec: 0, LenSec: 600}}, &pw, DefaultThresholds); err != nil {
		t.Fatalf("refineJoins: %v", err)
	}
	centres := prober.centres()
	if len(centres) < 3 {
		t.Fatalf("probes = %v, want at least the midpoint and the next fraction", centres)
	}
	// The midpoint probe is a mixed 416. If its 0.160 had been taken as a left
	// edge, lo would be 420 and the next fraction would be 420.5, not 413.
	if math.Abs(centres[2]-413) > 1e-9 {
		t.Fatalf("second position = %v s, want 413 s: the mixed 0.160 moved the bracket", centres[2])
	}
	if pw.accepted() {
		t.Fatal("plan accepted: no homogeneous side ever placed the join")
	}
	if !strings.Contains(pw.RejectedReason, "fine join placement could not narrow") {
		t.Fatalf("rejected_reason = %q, want the fine-join guard", pw.RejectedReason)
	}
	if got := pw.Boundaries[0].AtSec; math.Abs(got-416) > 1e-9 {
		t.Fatalf("refused boundary = %v s, want the coarse 416 s (a no-info probe does not move it)", got)
	}
}

// TestFineJoinMixedQualityIsNotASide pins the floor against the live mixed
// qualities: 0.126 and 0.160 are below 0.18, while the homogeneous windows
// (0.208–0.280) are above it.
func TestFineJoinMixedQualityIsNotASide(t *testing.T) {
	for _, quality := range []float64{0.126, 0.160} {
		got := probeResultCause(sync.Result{CorrelationQuality: quality, OffsetMS: 5.5}, DefaultThresholds)
		if got == probeCauseOK {
			t.Fatalf("quality %v classified as a side, want no information", quality)
		}
	}
	if got := probeResultCause(sync.Result{CorrelationQuality: 0.208, OffsetMS: 5.5}, DefaultThresholds); got != probeCauseOK {
		t.Fatalf("homogeneous quality 0.208 = %q, want ok", got)
	}
}

// TestRefineJoinsConvergesForEveryCut is the worst-case proof for the schedule:
// every true cut across the 45 s bracket, in 0.5 s steps, must be placed in at
// most six positions, with an error no larger than the probe's 4 s half-width.
func TestRefineJoinsConvergesForEveryCut(t *testing.T) {
	const lo, hi = 382.5, 427.5
	for cut := lo; cut <= hi; cut += 0.5 {
		cut := cut
		t.Run(fmt.Sprintf("cut_%.1f", cut), func(t *testing.T) {
			pw := Piecewise{
				Boundaries: []Boundary{{AtSec: (lo + hi) / 2, UncertaintySec: (hi - lo) / 2, StepMS: 20000}},
				Segments: []Segment{
					{StartSec: 0, EndSec: (lo + hi) / 2},
					{StartSec: (lo + hi) / 2, EndSec: 600},
				},
				joins: []joinEvidence{{
					leftCenter: lo, rightCenter: hi,
					leftOffset: 0, rightOffset: 20000,
				}},
			}
			prober := &scriptedProber{}
			cfg := twoCutsConfig()
			cfg.Prober = prober
			engine := probeFuncEngine(func(job sync.Job) (sync.Result, error) {
				target, donor, ok := parseProbePath(job.TargetPath)
				if !ok {
					return sync.Result{}, fmt.Errorf("unexpected non-probe job at %q", job.TargetPath)
				}
				left := math.Abs((target-donor)*1000) < 1e-6
				before := target+job.SliceLenSec <= cut
				after := target >= cut
				switch {
				case before && left, after && !left:
					return echoResult(job, 0, 0.9), nil
				case !before && !after:
					// The window contains the edit: both hypotheses match, so
					// the window is the bracket.
					return echoResult(job, 0, 0.9), nil
				}
				return echoResult(job, 0, 0.01), nil
			})

			if err := refineJoins(context.Background(), engine, cfg, nil,
				[]Window{{FilmStartSec: 0, LenSec: 600}}, &pw, DefaultThresholds); err != nil {
				t.Fatalf("refineJoins: %v", err)
			}
			if !pw.accepted() {
				t.Fatalf("cut %v refused: %q", cut, pw.RejectedReason)
			}
			if got := len(prober.calls); got > fineJoinMaxProbes*2 {
				t.Fatalf("probes = %d, want ≤ %d (six positions, two flanks)", got, fineJoinMaxProbes*2)
			}
			if got := pw.Boundaries[0].AtSec; math.Abs(got-cut) > fineJoinSafeSec {
				t.Fatalf("join at %v s for cut %v s: error %v > %v", got, cut, math.Abs(got-cut), fineJoinSafeSec)
			}
		})
	}
}

// TestProbeEchoSlackAcceptsAFrameGateLegalSlice pins the 180 s decode failure:
// the frame gate accepts a 10 s decode up to 1% short, so an 8 s probe whose
// echo is 7.99 s must not become `decode`; a half-length slice still must.
func TestProbeEchoSlackAcceptsAFrameGateLegalSlice(t *testing.T) {
	cfg := twoCutsConfig()
	slice := Slice{TargetPath: "t.wav", DonorPath: "d.wav", EngineStartSec: 2, LenSec: fineJoinProbeSec}
	engine := probeFuncEngine(func(job sync.Job) (sync.Result, error) {
		return sync.Result{Analyzed: sync.Analyzed{Start: job.SliceStartSec, Len: 7.99}}, nil
	})
	if _, err := runProbeJob(context.Background(), engine, cfg, slice); err != nil {
		t.Fatalf("a frame-gate-legal 10 ms short echo was called decode: %v", err)
	}

	half := probeFuncEngine(func(job sync.Job) (sync.Result, error) {
		return sync.Result{Analyzed: sync.Analyzed{Start: job.SliceStartSec, Len: 4.0}}, nil
	})
	if _, err := runProbeJob(context.Background(), half, cfg, slice); !errors.Is(err, ErrShortWindow) {
		t.Fatalf("half-length echo error = %v, want ErrShortWindow", err)
	}
}

// TestProbeLogCarriesTheDecodeError makes the next lab run self-explanatory: a
// probe that failed to decode logs the error and the echo fields, so an
// engine failure and a short echo are distinguishable without a debug flag.
func TestProbeLogCarriesTheDecodeError(t *testing.T) {
	var logged bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	defer slog.SetDefault(previous)

	windows, offsets, qualities := twoCuts20(t)
	pw := BuildSegments(windows, offsets, qualities, DefaultPiecewisePolicy(), DefaultThresholds)
	prober := &scriptedProber{}
	cfg := twoCutsConfig()
	cfg.Prober = prober
	engine := probeFuncEngine(func(job sync.Job) (sync.Result, error) {
		return sync.Result{}, errors.New("probe decode exploded")
	})

	if err := refineJoins(context.Background(), engine, cfg, nil, windows, &pw, DefaultThresholds); err != nil {
		t.Fatalf("refineJoins: %v", err)
	}
	logs := logged.String()
	for _, want := range []string{
		"analyze: fine join probe",
		"probe decode exploded",
		"left_error=",
		"left_analyzed_len_sec=",
		"left_engine_start_sec=",
		"left_slice_len_sec=8",
		"left_target=",
		"left_donor=",
		"right_error=",
	} {
		if !strings.Contains(logs, want) {
			t.Fatalf("probe log is missing %q\n%s", want, logs)
		}
	}
}

// joinPlanFixture builds a plan with n triggerable deletions, 150 s or more
// apart, on a 1200 s film.
func joinPlanFixture(n int) (Piecewise, []Window) {
	const filmEnd = 1200.0
	pw := Piecewise{
		Boundaries: make([]Boundary, n),
		Segments:   make([]Segment, n+1),
		joins:      make([]joinEvidence, n),
	}
	for k := 0; k < n; k++ {
		at := 150.0 + 200*float64(k)
		pw.Boundaries[k] = Boundary{AtSec: at, UncertaintySec: 10, StepMS: 20000}
		pw.joins[k] = joinEvidence{
			leftCenter: at - 10, rightCenter: at + 10,
			leftOffset: 0, rightOffset: 20000,
		}
	}
	pw.Segments[0].StartSec = 0
	for k := 0; k < n; k++ {
		pw.Segments[k].EndSec = pw.Boundaries[k].AtSec
		pw.Segments[k+1].StartSec = pw.Boundaries[k].AtSec
	}
	pw.Segments[n].EndSec = filmEnd
	return pw, []Window{{FilmStartSec: 0, LenSec: filmEnd}}
}
