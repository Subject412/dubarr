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

// probeCall is one position the analyser asked the prober to cut. A probe is a
// single correlation: there is no second flank.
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

// --- the fake engine, built around the live model -------------------------

// modelOverlapSec is the amount of pre-cut audio a window must contain before
// the left flank matches: between the live fail at 1.656 s and the live match
// at 2.8125 s. It is 2.6, not the old 2.0, because the live bench fails at
// x=2.375 and only matches at 2.8125.
const modelOverlapSec = 2.6

// modelMatchZ is a live-shaped MatchZ for a genuine zero-lag match. The
// production floor is fineJoinZFloor; live true matches run 11.137–26.752.
const modelMatchZ = 12.0

// modelFailZ is a live-shaped MatchZ for a probe at the correlator's search
// edge. Live true fails run 5.857–8.98, so the floor leaves them fails.
const modelFailZ = 6.0

// matchResult is echoResult for a probe the fake engine matched at zero lag,
// carrying the correlation confidence that keeps it a match.
func matchResult(job sync.Job, offset, quality float64) sync.Result {
	result := echoResult(job, offset, quality)
	result.MatchZ = modelMatchZ
	return result
}

// failResult is echoResult for a probe that landed at the correlator's search
// edge: a fail with the confidence of the live fail rows, so the z floor reads
// it as a fail rather than as quiet material that cannot testify.
func failResult(job sync.Job, offset, quality float64) sync.Result {
	result := echoResult(job, offset, quality)
	result.MatchZ = modelFailZ
	return result
}

// cutTruth is one join the fake engine knows: the true cut J, the deletion
// step S, the left offset, and the probe-centre range that belongs to it.
type cutTruth struct {
	from, to float64
	cutSec   float64
	stepSec  float64 // S, for the right-flank documentation test
	leftMS   float64 // oL
}

// resumeSec is where donor content starts matching the right flank again.
func (t cutTruth) resumeSec() float64 { return t.cutSec + t.stepSec }

// rightOffsetMS is the right flank's explicit donor offset.
func (t cutTruth) rightOffsetMS() float64 { return t.leftMS + t.stepSec*1000 }

// probeAnswerEngine answers the probe jobs the scripted prober returns, with
// the live model: a left probe matches while at least overlapSec of its window
// lies before the cut, and a right probe only once its window starts at the
// resume. The target passage [J, J+S] has no donor counterpart, so a window
// wholly inside it matches neither. unusable makes every probe a weak non-match.
type probeAnswerEngine struct {
	base     Engine
	truths   []cutTruth
	overlap  float64 // modelOverlapSec when zero
	unusable bool
	calls    int
}

func (e *probeAnswerEngine) overlapSec() float64 {
	if e.overlap > 0 {
		return e.overlap
	}
	return modelOverlapSec
}

// answer returns the (offsetMS, quality) the live engine gives one window on
// one flank. Left matches run at a few ms and q ≈0.15; left failures land at the
// correlator's search edge with a low quality.
func (e *probeAnswerEngine) answer(t cutTruth, targetFilmSec, lenSec float64, left bool) (float64, float64) {
	if left {
		if t.cutSec-targetFilmSec >= e.overlapSec() {
			return 5.5, 0.16
		}
		return 7397.0, 0.147
	}
	if targetFilmSec >= t.resumeSec() {
		return 6.0, 0.15
	}
	return -7400.0, 0.12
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
	rightFlank := math.Abs(diffMS-truth.rightOffsetMS()) < 1e-6
	if !leftFlank && !rightFlank {
		return echoResult(job, 0, 0.01), nil
	}
	offset, quality := e.answer(truth, targetFilmSec, job.SliceLenSec, leftFlank)
	result := echoResult(job, offset, quality)
	if math.Abs(offset) <= fineJoinToleranceMS {
		result.MatchZ = modelMatchZ
	} else {
		result.MatchZ = modelFailZ
	}
	return result, nil
}

// probeFuncEngine answers a probe job from a pure function. It is the seam the
// schedule, classification and convergence tests script directly.
type probeFuncEngine func(job sync.Job) (sync.Result, error)

func (f probeFuncEngine) Run(_ context.Context, job sync.Job) (sync.Result, error) {
	return f(job)
}

// centres lists the probe positions the analyser spent.
func (p *scriptedProber) centres() []float64 {
	out := make([]float64, 0, len(p.calls))
	for _, call := range p.calls {
		out = append(out, call.targetFilmSec+call.lenSec/2)
	}
	return out
}

// singleJoinPlan builds a one-join plan whose bracket is [lo, hi] and whose
// left offset is 0 (so the donor seek is the window start).
func singleJoinPlan(lo, hi float64) Piecewise {
	return Piecewise{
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
}

// --- classification -------------------------------------------------------

// TestProbeClassifiesTheLiveRowsByLagNotQuality is the live probe table: valid
// left matches run as low as q 0.126, and a failed left probe as high as 0.365.
// Lag separates them by three orders of magnitude, so quality is only a sanity
// floor and never a separator. The z floor applies to both sides: the live
// 421.625 fail carries 8.98 and stays a fail, while a quiet edge peak is no
// information.
func TestProbeClassifiesTheLiveRowsByLagNotQuality(t *testing.T) {
	cases := []struct {
		name    string
		quality float64
		offset  float64
		matchZ  float64
		want    probeCause
	}{
		{"180 control", 0.271, -18.625, modelMatchZ, probeCauseOK},
		{"180 after 182.3", 0.179, 7312.25, modelFailZ, probeCauseLag},
		{"180 after 184.6", 0.184, 7589.375, modelFailZ, probeCauseLag},
		{"180 after 186.9", 0.268, 7592.875, modelFailZ, probeCauseLag},
		{"180 after 193.9", 0.365, -7596.375, modelFailZ, probeCauseLag},
		{"180 after 196.2", 0.287, 7566.125, modelFailZ, probeCauseLag},
		{"180 after 182.75 quiet edge", 0.166, -6562.125, 1.0, probeCauseQuality},
		{"420 control", 0.280, 7.625, modelMatchZ, probeCauseOK},
		{"420 407.3", 0.245, 5.500, modelMatchZ, probeCauseOK},
		{"420 409.6", 0.154, 6.000, modelMatchZ, probeCauseOK},
		{"420 414.9", 0.160, 5.500, modelMatchZ, probeCauseOK},
		{"420 415.9", 0.150, 5.875, modelMatchZ, probeCauseOK},
		{"420 417.2", 0.126, 2.125, modelMatchZ, probeCauseOK},
		{"420 418.3", 0.147, 7397.0, modelFailZ, probeCauseLag},
		{"420 421.625", 0.104, 7034.25, 8.98, probeCauseLag},
		{"420 418.9", 0.095, 7172.625, modelFailZ, probeCauseLag},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := probeResultCause(sync.Result{
				CorrelationQuality: c.quality, OffsetMS: c.offset, MatchZ: c.matchZ,
			})
			if got != c.want {
				t.Fatalf("quality %v lag %v matchZ %v = %q, want %q",
					c.quality, c.offset, c.matchZ, got, c.want)
			}
		})
	}
	if got := probeResultCause(sync.Result{CorrelationQuality: 0.3, OffsetMS: math.NaN(), MatchZ: modelMatchZ}); got != probeCauseQuality {
		t.Fatalf("non-finite lag = %q, want no information", got)
	}
	if got := probeResultCause(sync.Result{CorrelationQuality: 0.049, OffsetMS: 5.5, MatchZ: modelMatchZ}); got != probeCauseQuality {
		t.Fatalf("quality below the sanity floor = %q, want no information", got)
	}
	if got := probeResultCause(sync.Result{CorrelationQuality: 0.05, OffsetMS: 5.5, MatchZ: modelMatchZ}); got != probeCauseOK {
		t.Fatalf("quality at the sanity floor = %q, want ok", got)
	}
}

// TestProbeResultCause pins the diagnostics that make a failed fine join
// explicable from the lab log.
func TestProbeResultCause(t *testing.T) {
	const low = 0.05
	strong := low + 0.2
	cases := []struct {
		name   string
		result sync.Result
		want   probeCause
	}{
		{"strong zero lag", sync.Result{CorrelationQuality: strong, OffsetMS: 0, MatchZ: modelMatchZ}, probeCauseOK},
		{"lag above tolerance", sync.Result{CorrelationQuality: strong, OffsetMS: fineJoinToleranceMS + 1, MatchZ: modelMatchZ}, probeCauseLag},
		{"negative lag above tolerance", sync.Result{CorrelationQuality: strong, OffsetMS: -fineJoinToleranceMS - 1, MatchZ: modelMatchZ}, probeCauseLag},
		{"lag above tolerance below the z floor", sync.Result{CorrelationQuality: strong, OffsetMS: fineJoinToleranceMS + 1, MatchZ: fineJoinZFloor - 0.1}, probeCauseQuality},
		{"lag at the tolerance edge", sync.Result{CorrelationQuality: strong, OffsetMS: fineJoinToleranceMS, MatchZ: modelMatchZ}, probeCauseOK},
		{"quality below the floor", sync.Result{CorrelationQuality: math.Nextafter(low, 0), OffsetMS: 0, MatchZ: modelMatchZ}, probeCauseQuality},
		{"quality at the floor", sync.Result{CorrelationQuality: low, OffsetMS: 0, MatchZ: modelMatchZ}, probeCauseOK},
		{"non-finite lag", sync.Result{CorrelationQuality: strong, OffsetMS: math.NaN(), MatchZ: modelMatchZ}, probeCauseQuality},
		{"infinite lag", sync.Result{CorrelationQuality: strong, OffsetMS: math.Inf(-1), MatchZ: modelMatchZ}, probeCauseQuality},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := probeResultCause(c.result)
			if got != c.want {
				t.Fatalf("cause = %q, want %q", got, c.want)
			}
		})
	}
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

// TestProbeMatchConfidenceFloor pins the calibrated MatchZ floor on both sides:
// a zero-lag peak on quiet music or silence is a coincidence, not a match, and
// raising lo on it would move the join past a deletion the probe never saw; a
// quiet peak at the search edge is equally no evidence, so it must not lower hi.
// Live true matches run 11.137–26.752 and live true fails 5.857–8.98, so the
// floor sits safely below both bands.
func TestProbeMatchConfidenceFloor(t *testing.T) {
	const wantFloor = 4.0
	if fineJoinZFloor != wantFloor {
		t.Fatalf("z floor = %v, want %v", fineJoinZFloor, wantFloor)
	}
	if got := probeResultCause(sync.Result{
		CorrelationQuality: 0.3, OffsetMS: 5.5, MatchZ: wantFloor - 0.1,
	}); got != probeCauseQuality {
		t.Fatalf("zero-lag match below the floor = %q, want no information", got)
	}
	if got := probeResultCause(sync.Result{
		CorrelationQuality: 0.3, OffsetMS: 5.5, MatchZ: wantFloor,
	}); got != probeCauseOK {
		t.Fatalf("zero-lag match at the floor = %q, want ok", got)
	}
	if got := probeResultCause(sync.Result{
		CorrelationQuality: 0.3, OffsetMS: 5.5, MatchZ: math.NaN(),
	}); got != probeCauseQuality {
		t.Fatalf("zero-lag match without a z = %q, want no information", got)
	}
	if got := probeResultCause(sync.Result{
		CorrelationQuality: 0.3, OffsetMS: 7397.0, MatchZ: wantFloor - 0.1,
	}); got != probeCauseQuality {
		t.Fatalf("edge fail below the floor = %q, want no information", got)
	}
	if got := probeResultCause(sync.Result{
		CorrelationQuality: 0.3, OffsetMS: 7397.0, MatchZ: wantFloor,
	}); got != probeCauseLag {
		t.Fatalf("edge fail at the floor = %q, want lag", got)
	}
	if got := probeResultCause(sync.Result{
		CorrelationQuality: 0.3, OffsetMS: 7397.0, MatchZ: math.NaN(),
	}); got != probeCauseQuality {
		t.Fatalf("edge fail without a z = %q, want no information", got)
	}

	pw := singleJoinPlan(382.5, 427.5)
	prober := &scriptedProber{}
	cfg := twoCutsConfig()
	cfg.Prober = prober
	engine := probeFuncEngine(func(job sync.Job) (sync.Result, error) {
		target, _, ok := parseProbePath(job.TargetPath)
		if !ok {
			return sync.Result{}, fmt.Errorf("unexpected non-probe job")
		}
		centre := target + job.SliceLenSec/2
		switch {
		case math.Abs(centre-382.5) < 1e-9:
			return matchResult(job, 5.5, 0.2), nil // the control
		case math.Abs(centre-405) < 1e-9:
			// A coincidental zero-lag peak: below the floor, so it must be no
			// information and leave the bracket alone.
			return sync.Result{
				CorrelationQuality: 0.3, OffsetMS: 5.5, MatchZ: wantFloor - 0.1,
				Analyzed: sync.Analyzed{Start: job.SliceStartSec, Len: job.SliceLenSec},
			}, nil
		default:
			if 420-target >= modelOverlapSec {
				return matchResult(job, 5.5, 0.16), nil
			}
			return failResult(job, 7397.0, 0.147), nil
		}
	})

	if err := refineJoins(context.Background(), engine, cfg, nil,
		[]Window{{FilmStartSec: 0, LenSec: 600}}, &pw, DefaultThresholds); err != nil {
		t.Fatalf("refineJoins: %v", err)
	}
	if !pw.accepted() {
		t.Fatalf("plan rejected: %q", pw.RejectedReason)
	}
	centres := prober.centres()
	if len(centres) < 3 {
		t.Fatalf("positions = %v, want the control, the below-floor match and the next probe", centres)
	}
	if math.Abs(centres[1]-405) > 1e-9 {
		t.Fatalf("first bisection = %v s, want 405", centres[1])
	}
	// A below-floor match at 405 leaves the bracket unchanged, so the next
	// position is the upper half's midpoint. A lo update would have chosen
	// 414.5 instead.
	if math.Abs(centres[2]-416.25) > 1e-9 {
		t.Fatalf("probe after the below-floor match = %v s, want 416.25: the bracket must not move", centres[2])
	}
	if got := pw.Boundaries[0].AtSec; math.Abs(got-420) > fineJoinSafeSec {
		t.Fatalf("join = %v s, want within %v of 420", got, fineJoinSafeSec)
	}
}

// --- one-sided placement --------------------------------------------------

// TestRefineJoinsPlacesTheFirstJoinAt180: the control at the bracket's lower
// edge matches, and the bisection places the join in 179–182 in four positions.
func TestRefineJoinsPlacesTheFirstJoinAt180(t *testing.T) {
	windows, offsets, qualities := twoCuts20(t)
	pw := BuildSegments(windows, offsets, qualities, DefaultPiecewisePolicy(), DefaultThresholds)
	if pw.RejectedReason != "" {
		t.Fatalf("coarse plan rejected: %q", pw.RejectedReason)
	}
	if pw.Boundaries[0].AtSec != 180 {
		t.Fatalf("coarse first boundary = %v s, want 180", pw.Boundaries[0].AtSec)
	}

	prober := &scriptedProber{}
	engine := &probeAnswerEngine{truths: []cutTruth{
		{from: 0, to: 300, cutSec: 180, stepSec: 19.974375, leftMS: -332.25},
		{from: 300, to: 1e9, cutSec: 420, stepSec: 20.00075, leftMS: 19671.5},
	}}
	cfg := twoCutsConfig()
	cfg.Prober = prober

	if err := refineJoins(context.Background(), engine, cfg, nil, windows, &pw, DefaultThresholds); err != nil {
		t.Fatalf("refineJoins: %v", err)
	}
	if pw.RejectedReason != "" {
		t.Fatalf("refined plan rejected: %q", pw.RejectedReason)
	}
	first := pw.Boundaries[0]
	if first.AtSec < 179 || first.AtSec > 182 {
		t.Fatalf("first boundary = %v s, want 179–182", first.AtSec)
	}
	if first.UncertaintySec > fineJoinSafeSec {
		t.Fatalf("first uncertainty = %v s, want ≤ %v", first.UncertaintySec, fineJoinSafeSec)
	}
	centres := prober.centres()
	if len(centres) < 4 {
		t.Fatalf("probes = %v, want the control and three bisections", centres)
	}
	want := []float64{157.5, 180, 189.5, 182.75}
	for k, w := range want {
		if math.Abs(centres[k]-w) > 1e-9 {
			t.Fatalf("first join probe %d at %v s, want %v s", k, centres[k], w)
		}
	}
}

// TestRefineJoinsNarrowsTheSecondDeletion is the crux: the coarse 405 s join is
// replaced by the probe bracket's midpoint, within 418–421, and the report
// states the bracket's half-width — at most 4 s — instead of the 22.5 s anchor
// uncertainty. Every probe uses the left flank.
func TestRefineJoinsNarrowsTheSecondDeletion(t *testing.T) {
	windows, offsets, qualities := twoCuts20(t)
	pw := BuildSegments(windows, offsets, qualities, DefaultPiecewisePolicy(), DefaultThresholds)
	prober := &scriptedProber{}
	engine := &probeAnswerEngine{truths: []cutTruth{
		{from: 0, to: 300, cutSec: 180, stepSec: 19.974375, leftMS: -332.25},
		{from: 300, to: 1e9, cutSec: 420, stepSec: 20.00075, leftMS: 19671.5},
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
	if second.AtSec < 418 || second.AtSec > 421 {
		t.Fatalf("refined second boundary = %v s, want 418–421", second.AtSec)
	}
	if second.UncertaintySec > fineJoinSafeSec {
		t.Fatalf("refined uncertainty = %v s, want ≤ %v", second.UncertaintySec, fineJoinSafeSec)
	}

	centres := prober.centres()
	// The first join spends four positions; the second's control is next. The
	// 421.625 probe is the first with too little pre-cut audio (x=2.375 < 2.6),
	// so it lowers hi and the 5.375 s bracket is already safe.
	wantSecond := []float64{382.5, 405, 414.5, 419.25, 421.625}
	if len(centres) != 4+len(wantSecond) {
		t.Fatalf("probe positions = %v, want the two joins' %d positions", centres, 4+len(wantSecond))
	}
	for k, w := range wantSecond {
		if math.Abs(centres[4+k]-w) > 1e-9 {
			t.Fatalf("second join probe %d at %v s, want %v s", k, centres[4+k], w)
		}
	}
	if len(prober.released) != len(prober.calls) {
		t.Fatalf("released %d probe windows, cut %d", len(prober.released), len(prober.calls))
	}
	for _, call := range prober.calls[4:] {
		if diff := (call.targetFilmSec - call.donorFilmSec) * 1000; math.Abs(diff-19671.5) > 1 {
			t.Fatalf("second join probe used offset %v ms, want the left flank 19671.5", diff)
		}
	}
}

// TestRefineJoinsFiftyFiftyWindowIsLeftNotTheEdit: the live 50/50 window at
// p=J matches the left flank at −18.6 ms. It moves lo to p−3.5, never to the
// window edge or the centre, and the join is not pinned to p.
func TestRefineJoinsFiftyFiftyWindowIsLeftNotTheEdit(t *testing.T) {
	pw := singleJoinPlan(412.5, 427.5)
	pw.joins[0].leftOffset = 19671.5
	pw.joins[0].rightOffset = 39672.25
	prober := &scriptedProber{}
	cfg := twoCutsConfig()
	cfg.Prober = prober
	engine := probeFuncEngine(func(job sync.Job) (sync.Result, error) {
		target, _, ok := parseProbePath(job.TargetPath)
		if !ok {
			return sync.Result{}, fmt.Errorf("unexpected non-probe job")
		}
		centre := target + job.SliceLenSec/2
		switch {
		case math.Abs(centre-412.5) < 1e-9:
			return matchResult(job, 5.5, 0.2), nil
		case math.Abs(centre-420) < 1e-9:
			return matchResult(job, -18.625, 0.271), nil
		default:
			return failResult(job, 7397.0, 0.147), nil
		}
	})

	if err := refineJoins(context.Background(), engine, cfg, nil, []Window{{FilmStartSec: 0, LenSec: 600}}, &pw, DefaultThresholds); err != nil {
		t.Fatalf("refineJoins: %v", err)
	}
	if !pw.accepted() {
		t.Fatalf("plan rejected: %q", pw.RejectedReason)
	}
	centres := prober.centres()
	want := []float64{412.5, 420, 422}
	if len(centres) != len(want) {
		t.Fatalf("positions = %v, want %v", centres, want)
	}
	for k, w := range want {
		if math.Abs(centres[k]-w) > 1e-9 {
			t.Fatalf("position %d = %v s, want %v s", k, centres[k], w)
		}
	}
	if got := pw.Boundaries[0].AtSec; math.Abs(got-419) > 1e-9 {
		t.Fatalf("join = %v s, want 419 (the bracket midpoint after lo=p−3.5)", got)
	}
	if got := probeResultCause(sync.Result{CorrelationQuality: 0.271, OffsetMS: -18.625, MatchZ: modelMatchZ}); got != probeCauseOK {
		t.Fatalf("the live 50/50 row = %q, want ok", got)
	}
}

// TestRefineJoinsAbsentSpanMatchesNeitherFlank: a window wholly inside [J, J+S]
// matches neither flank; the left classifier says fail and moves hi, and the
// right model lands at the search edge too (the v1 mistake).
func TestRefineJoinsAbsentSpanMatchesNeitherFlank(t *testing.T) {
	const cut, step = 420.0, 20.0
	pw := singleJoinPlan(420, 436)
	prober := &scriptedProber{}
	cfg := twoCutsConfig()
	cfg.Prober = prober
	engine := &probeAnswerEngine{truths: []cutTruth{
		{from: 0, to: 1e9, cutSec: cut, stepSec: step, leftMS: 0},
	}}

	if err := refineJoins(context.Background(), engine, cfg, nil, []Window{{FilmStartSec: 0, LenSec: 600}}, &pw, DefaultThresholds); err != nil {
		t.Fatalf("refineJoins: %v", err)
	}
	if !pw.accepted() {
		t.Fatalf("plan rejected: %q", pw.RejectedReason)
	}
	// The first bisection is at 428: its window [424, 432] is wholly in
	// [420, 440], so it fails and hi moves to 427.5.
	if got := pw.Boundaries[0].AtSec; math.Abs(got-423.75) > 1e-9 {
		t.Fatalf("join = %v s, want the narrowed 423.75", got)
	}
	leftOffset, leftQuality := engine.answer(engine.truths[0], 424, 8, true)
	if got := probeResultCause(sync.Result{CorrelationQuality: leftQuality, OffsetMS: leftOffset, MatchZ: modelFailZ}); got != probeCauseLag {
		t.Fatalf("left absent-span row = %q, want lag", got)
	}
	rightOffset, rightQuality := engine.answer(engine.truths[0], 424, 8, false)
	if got := probeResultCause(sync.Result{CorrelationQuality: rightQuality, OffsetMS: rightOffset, MatchZ: modelFailZ}); got != probeCauseLag {
		t.Fatalf("right absent-span row = %q, want lag", got)
	}
}

// TestFineJoinRightSideCannotMatchBelowJPlusS is why the right flank is
// deleted: for J=420, S=20 the right hypothesis only sees windows starting at
// or after 440, while the coarse bracket tops out at 427.5.
func TestFineJoinRightSideCannotMatchBelowJPlusS(t *testing.T) {
	const lo, hi, cut, step = 382.5, 427.5, 420.0, 20.0
	engine := &probeAnswerEngine{truths: []cutTruth{{cutSec: cut, stepSec: step, leftMS: 19671.5}}}
	truth := engine.truths[0]
	for p := 405.0; p <= hi; p += 0.5 {
		target := p - 4
		offset, quality := engine.answer(truth, target, 8, false)
		if got := probeResultCause(sync.Result{CorrelationQuality: quality, OffsetMS: offset, MatchZ: modelFailZ}); got != probeCauseLag {
			t.Fatalf("right probe at p=%v (window start %v) = %q, want the search edge", p, target, got)
		}
	}
	offset, quality := engine.answer(truth, 440, 8, false)
	if got := probeResultCause(sync.Result{CorrelationQuality: quality, OffsetMS: offset, MatchZ: modelMatchZ}); got != probeCauseOK {
		t.Fatalf("right probe whose window starts at the resume = %q, want ok", got)
	}
	if hi >= 444 {
		t.Fatalf("coarse bracket reaches %v, the first right-probe centre that can match", hi)
	}
}

// TestRefineJoinsControlFailRefuses: the control at the bracket's lower edge
// must match; when both the control and its quarter-window retry are a lag, the
// left side or its offset is wrong and the plan is refused after those two
// correlations.
func TestRefineJoinsControlFailRefuses(t *testing.T) {
	pw, windows := joinPlanFixture(1)
	before := append([]Segment(nil), pw.Segments...)
	prober := &scriptedProber{}
	cfg := twoCutsConfig()
	cfg.Prober = prober
	// The true cut sits below the bracket: the control's window has no pre-cut
	// audio, so it returns the search edge.
	engine := &probeAnswerEngine{truths: []cutTruth{
		{from: 0, to: 1e9, cutSec: 136, stepSec: 20, leftMS: 0},
	}}

	if err := refineJoins(context.Background(), engine, cfg, nil, windows, &pw, DefaultThresholds); err != nil {
		t.Fatalf("refineJoins: %v", err)
	}
	if pw.accepted() {
		t.Fatal("plan accepted: a failed control must refuse")
	}
	if !strings.Contains(pw.RejectedReason, "fine join placement could not narrow") {
		t.Fatalf("rejected_reason = %q, want the fine-join guard", pw.RejectedReason)
	}
	if got := len(prober.calls); got != 2 {
		t.Fatalf("probes = %d, want the control and its retry", got)
	}
	if got := prober.centres()[1]; math.Abs(got-142) > 1e-9 {
		t.Fatalf("control retry = %v s, want 142 (lo + a quarter window)", got)
	}
	pw.tileToFilm(1200)
	for k := range before {
		if pw.Segments[k] != before[k] {
			t.Fatalf("segment %d changed by tileToFilm on a rejected plan: %+v → %+v",
				k, before[k], pw.Segments[k])
		}
	}
}

// TestRefineJoinsControlRetryRecovers: one quiet control at the left flank's
// centre must not refuse an exact join. The retry a quarter window in still
// sees pre-cut audio, matches, and the bisection proceeds; both correlations
// count against the join's positions.
func TestRefineJoinsControlRetryRecovers(t *testing.T) {
	pw := singleJoinPlan(382.5, 427.5)
	prober := &scriptedProber{}
	cfg := twoCutsConfig()
	cfg.Prober = prober
	engine := probeFuncEngine(func(job sync.Job) (sync.Result, error) {
		target, _, ok := parseProbePath(job.TargetPath)
		if !ok {
			return sync.Result{}, fmt.Errorf("unexpected non-probe job")
		}
		centre := target + job.SliceLenSec/2
		if math.Abs(centre-382.5) < 1e-9 {
			return failResult(job, 7397.0, 0.147), nil // the control fails at its anchor
		}
		if 420-target >= modelOverlapSec {
			return matchResult(job, 5.5, 0.16), nil
		}
		return failResult(job, 7397.0, 0.147), nil
	})

	if err := refineJoins(context.Background(), engine, cfg, nil,
		[]Window{{FilmStartSec: 0, LenSec: 600}}, &pw, DefaultThresholds); err != nil {
		t.Fatalf("refineJoins: %v", err)
	}
	if !pw.accepted() {
		t.Fatalf("plan rejected: %q", pw.RejectedReason)
	}
	centres := prober.centres()
	if len(centres) < 2 {
		t.Fatalf("positions = %v, want the control and its retry", centres)
	}
	if math.Abs(centres[0]-382.5) > 1e-9 || math.Abs(centres[1]-384.5) > 1e-9 {
		t.Fatalf("first two positions = %v, want the control at 382.5 and the retry at 384.5", centres)
	}
	if len(centres) > fineJoinMaxPositions {
		t.Fatalf("positions = %d, want ≤ %d: the retry counts against the join",
			len(centres), fineJoinMaxPositions)
	}
	if got := pw.Boundaries[0].AtSec; math.Abs(got-420) > fineJoinSafeSec {
		t.Fatalf("join = %v s, want within %v of 420", got, fineJoinSafeSec)
	}
}

// TestRefineJoinsControlRetryKeepsTheBisectionBudget is the worst case a retry
// can reach: the control fails, the retry matches, and the cut sits near the
// bracket's upper edge, so every bisection only raises lo by a little. Six
// bisections — not five — are needed to bring the bracket under 8 s. The
// control and its retry cost positions, never a bisection.
func TestRefineJoinsControlRetryKeepsTheBisectionBudget(t *testing.T) {
	pw := singleJoinPlan(382.5, 427.5)
	prober := &scriptedProber{}
	cfg := twoCutsConfig()
	cfg.Prober = prober
	engine := probeFuncEngine(func(job sync.Job) (sync.Result, error) {
		target, _, ok := parseProbePath(job.TargetPath)
		if !ok {
			return sync.Result{}, fmt.Errorf("unexpected non-probe job")
		}
		centre := target + job.SliceLenSec/2
		if math.Abs(centre-382.5) < 1e-9 {
			return failResult(job, 7397.0, 0.147), nil // the control fails at its anchor
		}
		if 427-target >= modelOverlapSec {
			return matchResult(job, 5.5, 0.16), nil
		}
		return failResult(job, 7397.0, 0.147), nil
	})

	if err := refineJoins(context.Background(), engine, cfg, nil,
		[]Window{{FilmStartSec: 0, LenSec: 600}}, &pw, DefaultThresholds); err != nil {
		t.Fatalf("refineJoins: %v", err)
	}
	if !pw.accepted() {
		t.Fatalf("plan rejected after a retried control: %q", pw.RejectedReason)
	}
	centres := prober.centres()
	if math.Abs(centres[0]-382.5) > 1e-9 || math.Abs(centres[1]-384.5) > 1e-9 {
		t.Fatalf("first two positions = %v, want the control at 382.5 and the retry at 384.5", centres)
	}
	if len(centres) != 8 {
		t.Fatalf("positions = %d (%v), want the control, its retry and six bisections", len(centres), centres)
	}
	if got, want := pw.Boundaries[0].AtSec, 423.703125; math.Abs(got-want) > 1e-9 {
		t.Fatalf("join = %v s, want %v: six bisections must be spent", got, want)
	}
	if got := math.Abs(pw.Boundaries[0].AtSec - 427); got > fineJoinSafeSec {
		t.Fatalf("join error = %v s, want ≤ %v", got, fineJoinSafeSec)
	}
}

// TestRefineJoinsRefusesAnUnnarrowableJoin: both the control and its retry are
// no information; the material cannot testify and the plan is refused.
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
		t.Fatal("plan accepted: an unmeasurable triggering join must be refused")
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
	if got := len(prober.calls); got != 2*len(pw.joins) {
		t.Fatalf("probes = %d, want a control and its retry per triggering join (%d)", got, 2*len(pw.joins))
	}
	for _, call := range prober.calls {
		if call.lenSec != fineJoinProbeSec {
			t.Fatalf("probe length = %v s, want %v", call.lenSec, fineJoinProbeSec)
		}
	}
	pw.tileToFilm(600)
	for k := range before {
		if pw.Segments[k] != before[k] {
			t.Fatalf("segment %d changed by tileToFilm on a rejected plan: %+v → %+v",
				k, before[k], pw.Segments[k])
		}
	}
}

// TestRefineJoinsAllBisectionFailConverges: with J at the bracket's lower edge
// the control matches (x=4) and every midpoint fails; the bracket still
// narrows to ≤8 s and the join is accepted within 4 s.
func TestRefineJoinsAllBisectionFailConverges(t *testing.T) {
	pw := singleJoinPlan(382.5, 427.5)
	prober := &scriptedProber{}
	cfg := twoCutsConfig()
	cfg.Prober = prober
	engine := &probeAnswerEngine{truths: []cutTruth{
		{from: 0, to: 1e9, cutSec: 382.5, stepSec: 20, leftMS: 0},
	}}

	if err := refineJoins(context.Background(), engine, cfg, nil, []Window{{FilmStartSec: 0, LenSec: 600}}, &pw, DefaultThresholds); err != nil {
		t.Fatalf("refineJoins: %v", err)
	}
	if !pw.accepted() {
		t.Fatalf("plan rejected: %q", pw.RejectedReason)
	}
	got := pw.Boundaries[0].AtSec
	if math.Abs(got-384.875) > 1e-9 {
		t.Fatalf("join = %v s, want 384.875", got)
	}
	if math.Abs(got-382.5) > fineJoinSafeSec {
		t.Fatalf("join error = %v s, want ≤ %v", math.Abs(got-382.5), fineJoinSafeSec)
	}
	if got := len(prober.calls); got > 7 {
		t.Fatalf("positions = %d, want ≤ 7", got)
	}
}

// TestRefineJoinsConvergesForEveryCut is the worst-case proof: every true cut
// across the 45 s bracket, for three empirical match thresholds, must be placed
// in at most seven positions, with an error no larger than 4 s. The set spans
// the live transition bracketed by 1.656 s (fail) and 2.8125 s (match): 2.6 is
// the model's own threshold and 2.8 is just below the live match.
func TestRefineJoinsConvergesForEveryCut(t *testing.T) {
	const lo, hi = 382.5, 427.5
	for _, overlap := range []float64{1.0, 2.6, 2.8} {
		for cut := lo; cut <= hi; cut += 0.5 {
			overlap, cut := overlap, cut
			t.Run(fmt.Sprintf("overlap_%.1f_cut_%.1f", overlap, cut), func(t *testing.T) {
				pw := singleJoinPlan(lo, hi)
				prober := &scriptedProber{}
				cfg := twoCutsConfig()
				cfg.Prober = prober
				engine := &probeAnswerEngine{
					overlap: overlap,
					truths:  []cutTruth{{from: 0, to: 1e9, cutSec: cut, stepSec: 20, leftMS: 0}},
				}
				if err := refineJoins(context.Background(), engine, cfg, nil,
					[]Window{{FilmStartSec: 0, LenSec: 600}}, &pw, DefaultThresholds); err != nil {
					t.Fatalf("refineJoins: %v", err)
				}
				if !pw.accepted() {
					t.Fatalf("cut %v refused: %q", cut, pw.RejectedReason)
				}
				if got := len(prober.calls); got > 7 {
					t.Fatalf("positions = %d, want ≤ 7", got)
				}
				if got := pw.Boundaries[0].AtSec; math.Abs(got-cut) > fineJoinSafeSec {
					t.Fatalf("join at %v s for cut %v s: error %v > %v", got, cut, math.Abs(got-cut), fineJoinSafeSec)
				}
				if got := pw.Boundaries[0].UncertaintySec; got > fineJoinSafeSec {
					t.Fatalf("uncertainty = %v s, want ≤ %v", got, fineJoinSafeSec)
				}
			})
		}
	}
}

// TestRefineJoinsNoInfoMovesPosition: a no-info probe leaves the bracket alone
// and the next position is the upper half's midpoint, never a repeat.
func TestRefineJoinsNoInfoMovesPosition(t *testing.T) {
	pw := singleJoinPlan(382.5, 427.5)
	prober := &scriptedProber{}
	cfg := twoCutsConfig()
	cfg.Prober = prober
	engine := probeFuncEngine(func(job sync.Job) (sync.Result, error) {
		target, _, ok := parseProbePath(job.TargetPath)
		if !ok {
			return sync.Result{}, fmt.Errorf("unexpected non-probe job")
		}
		centre := target + job.SliceLenSec/2
		if math.Abs(centre-405) < 1e-9 {
			return echoResult(job, 0, 0.01), nil // no information
		}
		if 420-target >= modelOverlapSec {
			return matchResult(job, 5.5, 0.16), nil
		}
		return failResult(job, 7397.0, 0.147), nil
	})

	if err := refineJoins(context.Background(), engine, cfg, nil, []Window{{FilmStartSec: 0, LenSec: 600}}, &pw, DefaultThresholds); err != nil {
		t.Fatalf("refineJoins: %v", err)
	}
	if !pw.accepted() {
		t.Fatalf("plan rejected: %q", pw.RejectedReason)
	}
	centres := prober.centres()
	if len(centres) < 3 {
		t.Fatalf("positions = %v, want the control, the no-info probe and the retry", centres)
	}
	if math.Abs(centres[1]-405) > 1e-9 {
		t.Fatalf("first bisection = %v s, want 405", centres[1])
	}
	if math.Abs(centres[2]-416.25) > 1e-9 {
		t.Fatalf("retry after no information = %v s, want 416.25", centres[2])
	}
	if got := pw.Boundaries[0].AtSec; math.Abs(got-420) > fineJoinSafeSec {
		t.Fatalf("join = %v s, want within %v of 420", got, fineJoinSafeSec)
	}
}

// TestRefineJoinsProbeBudget bounds the pathological cases: eight positions per
// join (a control or its retry plus six bisections) and twenty-four per job.
// Both are refused, not rendered coarse.
func TestRefineJoinsProbeBudget(t *testing.T) {
	t.Run("per join", func(t *testing.T) {
		pw, windows := joinPlanFixture(1)
		prober := &scriptedProber{}
		cfg := twoCutsConfig()
		cfg.Prober = prober
		engine := controlMatchEngine(140)
		if err := refineJoins(context.Background(), engine, cfg, nil, windows, &pw, DefaultThresholds); err != nil {
			t.Fatalf("refineJoins: %v", err)
		}
		if pw.accepted() {
			t.Fatal("plan accepted: seven no-info positions must end in the guard")
		}
		if got := len(prober.calls); got != 7 {
			t.Fatalf("positions = %d, want 7 (control + six bisections)", got)
		}
	})
	t.Run("per job", func(t *testing.T) {
		pw, windows := joinPlanFixture(5)
		prober := &scriptedProber{}
		cfg := twoCutsConfig()
		cfg.Prober = prober
		engine := controlMatchEngine(140, 340, 540, 740, 940)
		if err := refineJoins(context.Background(), engine, cfg, nil, windows, &pw, DefaultThresholds); err != nil {
			t.Fatalf("refineJoins: %v", err)
		}
		if pw.accepted() {
			t.Fatal("plan accepted: the per-job probe cap must end in the guard")
		}
		if got := len(prober.calls); got != 24 {
			t.Fatalf("positions = %d, want the 24-position cap", got)
		}
		for _, call := range prober.calls {
			if call.donorFilmSec != call.targetFilmSec {
				t.Fatalf("probe at %v used donor %v: a one-flank probe has one correlation",
					call.targetFilmSec, call.donorFilmSec)
			}
		}
	})
}

// controlMatchEngine matches only at the given control centres and returns no
// information elsewhere, so the bracket never narrows.
func controlMatchEngine(controls ...float64) probeFuncEngine {
	return func(job sync.Job) (sync.Result, error) {
		target, _, ok := parseProbePath(job.TargetPath)
		if !ok {
			return sync.Result{}, fmt.Errorf("unexpected non-probe job")
		}
		centre := target + job.SliceLenSec/2
		for _, c := range controls {
			if math.Abs(centre-c) < 1e-9 {
				return matchResult(job, 5.5, 0.2), nil
			}
		}
		return echoResult(job, 0, 0.01), nil
	}
}

// TestRefineJoinsRejectsARefinedShortSide: a join that was long enough at its
// coarse midpoint may not be after the probe moves it; the plan is refused with
// the side named.
func TestRefineJoinsRejectsARefinedShortSide(t *testing.T) {
	// The coarse midpoint leaves exactly the 120 s minimum after it; the true
	// cut is 7 s later, so the refined join leaves less than 120 s and refuses.
	pw := singleJoinPlan(470, 490)
	pw.joins[0].leftOffset = 0
	pw.joins[0].rightOffset = 20000
	prober := &scriptedProber{}
	cfg := twoCutsConfig()
	cfg.Prober = prober
	engine := &probeAnswerEngine{truths: []cutTruth{
		{from: 0, to: 1e9, cutSec: 487, stepSec: 20, leftMS: 0},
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
		"error=",
		"analyzed_len_sec=",
		"engine_start_sec=",
		"slice_len_sec=8",
		"target=",
		"donor=",
		"match_z=",
	} {
		if !strings.Contains(logs, want) {
			t.Fatalf("probe log is missing %q\n%s", want, logs)
		}
	}
	if strings.Contains(logs, "right_") {
		t.Fatalf("probe log still carries the deleted right flank\n%s", logs)
	}
}

// --- ordinary jobs never probe -------------------------------------------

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

// joinPlanFixture builds a plan with n triggerable deletions, 200 s apart, on a
// 1200 s film, with a 20 s step and a [±10 s] bracket.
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
