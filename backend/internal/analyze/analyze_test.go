package analyze

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Subject412/dubarr/backend/internal/probe"
	"github.com/Subject412/dubarr/backend/internal/reflang"
	"github.com/Subject412/dubarr/backend/internal/sync"
)

// Wall-clock budgets for the integration tests that drive the real engine.
const (
	// testJobTimeout is the explicit per-checkpoint engine budget handed to
	// both the runner (sync.WithTimeout) and [Config.JobTimeout].
	//
	// It is deliberately much larger than production's derived budget
	// ([DefaultJobTimeout] floors the 190 s slice at 120 s): that budget is a
	// production policy covered by TestJobTimeoutPolicy, and reusing it here
	// would make a loaded machine indistinguishable from a broken
	// correlation — the job would starve and the cap would fire instead of
	// the offset assertion.
	testJobTimeout = 10 * time.Minute
	// testAnalysisBudget bounds one whole Analyze call. Six checkpoints may
	// each use testJobTimeout, so this is only a hang guard, never a
	// performance assertion.
	testAnalysisBudget = 30 * time.Minute
)

// testJobConfig is DefaultConfig with the integration-test budget, so a real
// engine run is never capped by production's wall-clock policy.
func testJobConfig() Config {
	cfg := DefaultConfig()
	cfg.JobTimeout = testJobTimeout
	return cfg
}

// requireEngine returns the in-process engine. It needs no external toolchain:
// the DSP code is compiled into the test binary.
func requireEngine(t *testing.T) Engine {
	t.Helper()
	// The runner's own timeout must match [Config.JobTimeout], otherwise it
	// caps the job below the budget the analysis asks for.
	return sync.New(sync.WithTimeout(testJobTimeout))
}

// echoResult is a successful engine answer that echoes the slice the job asked
// for, as the real engine does. The analyser reads the echo to detect a short
// slice, so a stub that leaves Analyzed.Len at zero is claiming it analysed
// nothing.
func echoResult(job sync.Job, offset, quality float64) sync.Result {
	return sync.Result{
		OffsetMS:           offset,
		CorrelationQuality: quality,
		SampleRate:         8000,
		Analyzed:           sync.Analyzed{Start: job.SliceStartSec, Len: job.SliceLenSec},
	}
}

// scriptedEngine is the aggregation seam: it returns canned offsets per job so
// the classification logic is unit-tested without the Rust binary.
//
// The answers are consumed in call order, which is why the routing tests pin
// one worker: with a single worker the call order is the checkpoint order, so
// a scripted answer per call is a scripted answer per checkpoint.
//
// matchZ and precisions are the 0.5.0 diagnostics; an absent script leaves them
// at 0, which is the documented "this engine does not report one" sentinel and
// the shape every pre-change test was written against.
type scriptedEngine struct {
	offsets    []float64
	qualities  []float64
	matchZ     []float64
	precisions []float64
	calls      []sync.Job
	err        error
}

func (e *scriptedEngine) Run(_ context.Context, job sync.Job) (sync.Result, error) {
	e.calls = append(e.calls, job)
	if e.err != nil {
		return sync.Result{}, e.err
	}
	i := len(e.calls) - 1
	if i >= len(e.offsets) {
		return sync.Result{}, errors.New("scripted engine: unexpected extra job")
	}
	q := 0.9
	if i < len(e.qualities) {
		q = e.qualities[i]
	}
	result := echoResult(job, e.offsets[i], q)
	if i < len(e.matchZ) {
		result.MatchZ = e.matchZ[i]
	}
	if i < len(e.precisions) {
		result.PrecisionMS = e.precisions[i]
	}
	return result, nil
}

func sameLangRefs() ([]probe.AudioTrack, []probe.AudioTrack, reflang.Languages, string) {
	target := []probe.AudioTrack{
		{Index: 1, Language: "pol", LanguageISO1: "pl", LanguageISO2B: "pol", Channels: 2},
		{Index: 2, Language: "eng", LanguageISO1: "en", LanguageISO2B: "eng", Channels: 2},
	}
	vault := []probe.AudioTrack{
		{Index: 0, Language: "eng", LanguageISO1: "en", LanguageISO2B: "eng", Channels: 2},
	}
	return target, vault, reflang.Languages{Targets: []string{"pl"}}, "eng"
}

func lowpassRefs() ([]probe.AudioTrack, []probe.AudioTrack, reflang.Languages, string) {
	target := []probe.AudioTrack{
		{Index: 1, Language: "pol", LanguageISO1: "pl", LanguageISO2B: "pol", Channels: 2},
	}
	vault := []probe.AudioTrack{
		{Index: 0, Language: "pol", LanguageISO1: "pl", LanguageISO2B: "pol", Channels: 2},
	}
	return target, vault, reflang.Languages{Targets: []string{"pl"}}, ""
}

func request(path string) Request {
	t, v, p, orig := sameLangRefs()
	return Request{
		TargetPath:       filepath.Join(path, "target.wav"),
		DonorPath:        filepath.Join(path, "donor.wav"),
		DurationSec:      600,
		TargetTracks:     t,
		VaultTracks:      v,
		Policy:           p,
		OriginalLanguage: orig,
	}
}

func TestAnalyzeStable(t *testing.T) {
	eng := &scriptedEngine{offsets: []float64{1200, 1210, 1195, 1205, 1198, 1202}, qualities: []float64{0.91, 0.92, 0.9, 0.93, 0.94, 0.95}}
	cfg := DefaultConfig()
	rep, err := Analyze(context.Background(), eng, cfg, request(t.TempDir()))
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if rep.Verdict != VerdictOK {
		t.Fatalf("verdict = %q, want %q", rep.Verdict, VerdictOK)
	}
	if rep.Classification != ClassificationStable {
		t.Fatalf("classification = %q, want %q", rep.Classification, ClassificationStable)
	}
	if rep.SyncMethod != reflang.SameLangReference {
		t.Fatalf("sync_method = %q, want %q", rep.SyncMethod, reflang.SameLangReference)
	}
	if got, want := rep.MaxDriftMS, 15.0; math.Abs(got-want) > 1e-9 {
		t.Fatalf("max_drift_ms = %v, want %v", got, want)
	}
	if len(rep.OffsetsMS) != 6 || len(rep.Qualities) != 6 || len(rep.Checkpoints) != 6 {
		t.Fatalf("report lengths = %d/%d/%d, want 6", len(rep.OffsetsMS), len(rep.Qualities), len(rep.Checkpoints))
	}
	// slice_start = pct*duration - window/2, clamped into the file and then
	// snapped to a whole 8 kHz sample. The analysed slice is widened to
	// max_offset_sec + margin (190 s). Both values below land on an exact
	// sample, so the snapped plan still prints 0 and 235: the plan is
	// sample-exact, not merely rounded twice.
	const sliceLen = 190.0
	wantFirst := 0.0
	if got := rep.Checkpoints[0].SliceStartSec; math.Abs(got-wantFirst) > 1e-9 {
		t.Fatalf("first slice_start = %v, want %v", got, wantFirst)
	}
	want55 := 235.0 // 0.55*600 - sliceLen/2, exactly 1 880 000 samples
	if got := rep.Checkpoints[3].SliceStartSec; math.Abs(got-want55) > 1e-9 {
		t.Fatalf("55%% slice_start = %v, want %v", got, want55)
	}
	if len(eng.calls) != 6 {
		t.Fatalf("engine calls = %d, want 6", len(eng.calls))
	}
	if got, want := eng.calls[0].SliceLenSec, sliceLen; got != want {
		t.Fatalf("slice_len = %v, want %v", got, want)
	}
	// The engine search window must cover the full max_offset_sec bound, not
	// just the 150 s checkpoint window.
	if eng.calls[0].WindowSec == nil {
		t.Fatal("window_sec = nil, want the analysed slice length")
	}
	if got, want := *eng.calls[0].WindowSec, sliceLen; got != want {
		t.Fatalf("window_sec = %v, want %v", got, want)
	}
	if got, want := *eng.calls[0].WindowSec, float64(DefaultMaxOffsetSec); got < want {
		t.Fatalf("window_sec = %v, want >= max_offset_sec %v", got, want)
	}
}

// The former TestSliceWindow lives on as TestPlanWindows in plan_test.go: the
// window geometry is now [PlanWindows] data, not a helper inside Analyze.

func TestAnalyzeDrifting(t *testing.T) {
	eng := &scriptedEngine{offsets: []float64{500, 500, 500, 2000, 2000, 2000}}
	rep, err := Analyze(context.Background(), eng, DefaultConfig(), request(t.TempDir()))
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if rep.Verdict != VerdictDrifting || rep.Classification != ClassificationDrifting {
		t.Fatalf("verdict/classification = %q/%q, want drifting/drifting", rep.Verdict, rep.Classification)
	}
	if got, want := rep.MaxDriftMS, 1500.0; math.Abs(got-want) > 1e-9 {
		t.Fatalf("max_drift_ms = %v, want %v", got, want)
	}
}

func TestAnalyzeOutOfRange(t *testing.T) {
	eng := &scriptedEngine{offsets: []float64{200000, 200100, 199900, 200050, 200000, 200010}}
	cfg := DefaultConfig()
	cfg.MaxOffsetSec = 180
	rep, err := Analyze(context.Background(), eng, cfg, request(t.TempDir()))
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if rep.Verdict != VerdictOutOfRange || rep.Classification != ClassificationOutOfRange {
		t.Fatalf("verdict/classification = %q/%q, want out_of_range", rep.Verdict, rep.Classification)
	}
}

// TestAnalyzeVerdictPrecedence drives the aggregation seam through the
// precedence matrix out_of_range > unreliable > drifting > ok.
func TestAnalyzeVerdictPrecedence(t *testing.T) {
	const hi = 0.9
	stable := []float64{1200, 1210, 1195, 1205, 1198, 1202}
	drifting := []float64{500, 500, 500, 2000, 2000, 2000}
	beyond := []float64{200000, 200100, 199900, 200050, 200000, 200010}

	cases := []struct {
		name           string
		offsets        []float64
		qualities      []float64
		wantVerdict    string
		wantClass      string
		wantMaxDriftMS float64
	}{
		{
			name:        "ok",
			offsets:     stable,
			qualities:   []float64{hi, hi, hi, hi, hi, hi},
			wantVerdict: VerdictOK, wantClass: ClassificationStable,
			wantMaxDriftMS: 15,
		},
		{
			name:        "drifting",
			offsets:     drifting,
			qualities:   []float64{hi, hi, hi, hi, hi, hi},
			wantVerdict: VerdictDrifting, wantClass: ClassificationDrifting,
			wantMaxDriftMS: 1500,
		},
		{
			name:        "single weak checkpoint is unreliable",
			offsets:     stable,
			qualities:   []float64{hi, hi, 0.05, hi, hi, hi},
			wantVerdict: VerdictUnreliable, wantClass: ClassificationUnreliable,
			wantMaxDriftMS: 15,
		},
		{
			name:        "unreliable outranks drifting",
			offsets:     drifting,
			qualities:   []float64{hi, hi, 0.02, hi, hi, hi},
			wantVerdict: VerdictUnreliable, wantClass: ClassificationUnreliable,
			wantMaxDriftMS: 1500,
		},
		{
			name:        "out_of_range outranks unreliable",
			offsets:     beyond,
			qualities:   []float64{0.05, 0.05, 0.05, 0.05, 0.05, 0.05},
			wantVerdict: VerdictOutOfRange, wantClass: ClassificationOutOfRange,
			wantMaxDriftMS: 200,
		},
		{
			name:        "quality at threshold is trusted",
			offsets:     stable,
			qualities:   []float64{hi, hi, LowQualityThreshold, hi, hi, hi},
			wantVerdict: VerdictOK, wantClass: ClassificationStable,
			// #306: the 0.10 point is below DriftQualityFloor, so it is
			// trusted (not unreliable) but does not define the drift set:
			// the reported spread is the five confident points' 12 ms.
			wantMaxDriftMS: 12,
		},
		{
			name:        "quality just below threshold is unreliable",
			offsets:     stable,
			qualities:   []float64{hi, hi, math.Nextafter(LowQualityThreshold, 0), hi, hi, hi},
			wantVerdict: VerdictUnreliable, wantClass: ClassificationUnreliable,
			wantMaxDriftMS: 15,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			eng := &scriptedEngine{offsets: tc.offsets, qualities: tc.qualities}
			rep, err := Analyze(context.Background(), eng, DefaultConfig(), request(t.TempDir()))
			if err != nil {
				t.Fatalf("Analyze: %v", err)
			}
			if rep.Verdict != tc.wantVerdict || rep.Classification != tc.wantClass {
				t.Fatalf("verdict/classification = %q/%q, want %q/%q",
					rep.Verdict, rep.Classification, tc.wantVerdict, tc.wantClass)
			}
			if math.Abs(rep.MaxDriftMS-tc.wantMaxDriftMS) > 1e-9 {
				t.Fatalf("max_drift_ms = %v, want %v", rep.MaxDriftMS, tc.wantMaxDriftMS)
			}
			if len(rep.Qualities) != len(tc.qualities) {
				t.Fatalf("qualities length = %d, want %d", len(rep.Qualities), len(tc.qualities))
			}
		})
	}
}

func TestAnalyzeLowpass(t *testing.T) {
	eng := &scriptedEngine{offsets: []float64{100, 100, 100, 100, 100, 100}}
	req := request(t.TempDir())
	req.TargetTracks, req.VaultTracks, req.Policy, req.OriginalLanguage = lowpassRefs()
	rep, err := Analyze(context.Background(), eng, DefaultConfig(), req)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if rep.SyncMethod != reflang.LowpassFallback {
		t.Fatalf("sync_method = %q, want %q", rep.SyncMethod, reflang.LowpassFallback)
	}
}

func TestAnalyzeNoReference(t *testing.T) {
	eng := &scriptedEngine{offsets: []float64{0}}
	req := request(t.TempDir())
	req.TargetTracks = nil
	if _, err := Analyze(context.Background(), eng, DefaultConfig(), req); err == nil {
		t.Fatal("Analyze with no reference pairs: want error")
	}
	if len(eng.calls) != 0 {
		t.Fatalf("engine ran %d jobs before rejecting, want 0", len(eng.calls))
	}
}

func TestAnalyzeEngineError(t *testing.T) {
	eng := &scriptedEngine{err: sync.ErrAnalysis}
	_, err := Analyze(context.Background(), eng, DefaultConfig(), request(t.TempDir()))
	if !errors.Is(err, sync.ErrAnalysis) {
		t.Fatalf("Analyze error = %v, want sync.ErrAnalysis", err)
	}
}

// TestValidateCheckpointPositions is the one checkpoint domain both the
// analyser and settings use: distinct positions in 1..99, at least two of them.
// A one-point list has no x-variance, so its slope and r² mean nothing.
func TestValidateCheckpointPositions(t *testing.T) {
	cases := []struct {
		name      string
		positions []int
		wantErr   string
	}{
		{"empty", []int{}, "empty"},
		{"single point", []int{50}, "50"},
		{"zero", []int{0, 50}, "0"},
		{"hundred", []int{50, 100}, "100"},
		{"negative", []int{-5, 50}, "-5"},
		{"duplicate", []int{10, 10}, "10"},
		{"duplicate later", []int{10, 10, 25}, "10"},
		{"two in range", []int{1, 99}, ""},
		{"three in range", []int{15, 50, 85}, ""},
		{"shipped default", DefaultCheckpointPositionsPct, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateCheckpointPositions(tc.positions)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("ValidateCheckpointPositions(%v) = %v, want nil", tc.positions, err)
				}
				return
			}
			if err == nil {
				t.Fatalf("ValidateCheckpointPositions(%v) = nil, want error naming %s", tc.positions, tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("ValidateCheckpointPositions(%v) = %q, want message naming %s", tc.positions, err, tc.wantErr)
			}
		})
	}
}

func TestConfigValidate(t *testing.T) {
	cases := []Config{
		{CheckpointPositionsPct: []int{0, 50}, CheckpointWindowSec: 150, MaxOffsetSec: 180},
		{CheckpointPositionsPct: []int{101, 50}, CheckpointWindowSec: 150, MaxOffsetSec: 180},
		{CheckpointPositionsPct: []int{10, 10}, CheckpointWindowSec: 150, MaxOffsetSec: 180},
		{CheckpointPositionsPct: []int{10}, CheckpointWindowSec: 150, MaxOffsetSec: 180},
		{CheckpointPositionsPct: []int{10, 50}, CheckpointWindowSec: 0, MaxOffsetSec: 180},
		{CheckpointPositionsPct: []int{10, 50}, CheckpointWindowSec: 150, MaxOffsetSec: 0},
	}
	for i, c := range cases {
		if err := c.validate(); err == nil {
			t.Fatalf("case %d: validate(%+v) = nil, want error", i, c)
		}
	}
	if err := DefaultConfig().validate(); err != nil {
		t.Fatalf("DefaultConfig().validate: %v", err)
	}
}

// TestJobTimeoutPolicy pins the production per-checkpoint budget
// ([DefaultJobTimeout]) and the explicit override [JobTimeout] honours.
//
// Integration tests pass their own, much larger [Config.JobTimeout]: the
// derived production budget must not double as the thing that turns a loaded
// machine into a red suite, so its behaviour is asserted here instead.
//
// Every expectation below is a literal, deliberately not derived from
// MinJobTimeoutMS/JobTimeoutBaseMS/JobTimeoutPer10SecMS: this test is the
// specification of the policy, so it must fail when the policy changes instead
// of moving along with the constant it is supposed to guard.
func TestJobTimeoutPolicy(t *testing.T) {
	// want = 30 s base + 1 s per 10 s of slice, floored at 120 s.
	cases := []struct {
		name     string
		sliceLen float64
		want     time.Duration
	}{
		// 30 s + 19 s = 49 s, so the 120 s floor wins for the settled slice.
		{"settled 190 s slice sits on the floor", 190, 120 * time.Second},
		// 30 s + 6 s = 36 s, well below the floor: the floor still wins.
		{"short 60 s slice sits on the floor", 60, 120 * time.Second},
		// 30 s + 90 s = 120 s, exactly at the floor boundary.
		{"900 s slice lands exactly on the floor", 900, 120 * time.Second},
		// 30 s + 120 s = 150 s, clearly above the floor.
		{"1200 s slice scales past the floor", 1200, 150 * time.Second},
		// 30 s + 200 s = 230 s, deep past the floor.
		{"2000 s slice scales past the floor", 2000, 230 * time.Second},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := DefaultJobTimeout(tc.sliceLen); got != tc.want {
				t.Fatalf("DefaultJobTimeout(%v) = %v, want %v", tc.sliceLen, got, tc.want)
			}
		})
	}

	cfg := DefaultConfig()
	// DefaultConfig analyses a 190 s slice (max_offset_sec + margin), whose
	// 49 s derivation is floored: the effective budget is exactly 120 s.
	if got, want := JobTimeout(cfg), 120*time.Second; got != want {
		t.Fatalf("JobTimeout(DefaultConfig()) = %v, want %v", got, want)
	}
	cfg.JobTimeout = testJobTimeout
	if got := JobTimeout(cfg); got != testJobTimeout {
		t.Fatalf("JobTimeout(explicit %v) = %v, want the explicit value", testJobTimeout, got)
	}
}

func TestReportJSONShape(t *testing.T) {
	rep := Report{
		Verdict:        VerdictOK,
		OffsetsMS:      []float64{1, 2},
		Qualities:      []float64{0.5, 0.6},
		MaxDriftMS:     1,
		Classification: ClassificationStable,
		SyncMethod:     reflang.SameLangReference,
	}
	raw, err := json.Marshal(rep)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for _, key := range []string{"verdict", "offsets_ms", "qualities", "max_drift_ms", "classification", "sync_method"} {
		if _, ok := fields[key]; !ok {
			t.Fatalf("report JSON missing %q: %s", key, raw)
		}
	}
}

// TestVerdictUnreliableNeedsBothScores pins the conjunction D2 asks for: the
// old quality floor must fail *and* the new z must dissent. A weak quality with
// a strong z is the old gate alone; a healthy quality with a weak z is the
// future gate alone. Neither is `unreliable` on its own.
func TestVerdictUnreliableNeedsBothScores(t *testing.T) {
	offsets := []float64{1200, 1210, 1195}
	qualities := []float64{0.9, 0.05, 0.9}

	verdict, classification, _ := classify(offsets, qualities, []float64{30, 3, 30}, nil, testAcceptBoundMS, DefaultThresholds)
	if verdict != VerdictUnreliable || classification != ClassificationUnreliable {
		t.Fatalf("weak quality with a dissenting z = %q/%q, want unreliable/unreliable", verdict, classification)
	}

	verdict, classification, _ = classify(offsets, qualities, []float64{30, 12, 30}, nil, testAcceptBoundMS, DefaultThresholds)
	if verdict != VerdictOK || classification != ClassificationStable {
		t.Fatalf("weak quality with an agreeing z = %q/%q, want ok/stable (the conjunction must not invent distrust)", verdict, classification)
	}
}

// TestVerdictUnreliableOnALegacyReport is the compatibility guard: a 0.4.0
// report carries no z at all, and a weak quality must classify exactly as it
// did then.
func TestVerdictUnreliableOnALegacyReport(t *testing.T) {
	verdict, classification, drift := classify(
		[]float64{1200, 1210, 1195},
		[]float64{0.9, 0.05, 0.9},
		nil,
		nil,
		testAcceptBoundMS,
		DefaultThresholds,
	)
	if verdict != VerdictUnreliable || classification != ClassificationUnreliable {
		t.Fatalf("legacy report verdict = %q/%q, want unreliable/unreliable", verdict, classification)
	}
	if drift != 15 {
		t.Fatalf("max drift = %v, want 15", drift)
	}
}

// TestVerdictCannotReclassifyA04OKCheckpoint is D2's hard requirement, one
// checkpoint at a time: a quality 0.4.0 called fine (at or above the floor)
// keeps its verdict whatever the z says — including the absent z (0) and a z
// just under the "needs a human look" floor.
func TestVerdictCannotReclassifyA04OKCheckpoint(t *testing.T) {
	stable := []float64{1200, 1210, 1195, 1205, 1198, 1202}
	drifting := []float64{500, 500, 500, 2000, 2000, 2000}

	cases := []struct {
		name    string
		quality float64
		z       float64
		offsets []float64
		want    string
	}{
		{name: "at the floor, no z", quality: 0.10, z: 0, offsets: stable, want: VerdictOK},
		{name: "just above the floor, z 1", quality: 0.11, z: 1, offsets: stable, want: VerdictOK},
		{name: "healthy quality, z just under the floor", quality: 0.5, z: 4.9, offsets: stable, want: VerdictOK},
		// #306: 0.10 and 0.11 sit below DriftQualityFloor, so this spread is
		// not drift evidence and the job stays the ordinary copy. The point
		// still may never become unreliable, which the first assertion below
		// keeps pinning.
		{name: "at the floor, drifting spread", quality: 0.10, z: 0, offsets: drifting, want: VerdictOK},
		{name: "just above the floor, z 1, drifting spread", quality: 0.11, z: 1, offsets: drifting, want: VerdictOK},
		{name: "healthy quality, z just under the floor, drifting spread", quality: 0.5, z: 4.9, offsets: drifting, want: VerdictDrifting},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			qualities := make([]float64, len(tc.offsets))
			matchZ := make([]float64, len(tc.offsets))
			for i := range qualities {
				qualities[i] = tc.quality
				matchZ[i] = tc.z
			}
			verdict, _, _ := classify(tc.offsets, qualities, matchZ, nil, testAcceptBoundMS, DefaultThresholds)
			if verdict == VerdictUnreliable {
				t.Fatalf("verdict = %q for quality %v, z %v: a 0.4.0 ok checkpoint reclassified (want %q)",
					verdict, tc.quality, tc.z, tc.want)
			}
			if verdict != tc.want {
				t.Fatalf("verdict = %q, want %q", verdict, tc.want)
			}
		})
	}
}

// TestClassifyLiveLowpassCheckpoints is #306's live shape: four weak
// checkpoints disagree wildly, but only two clear the drift quality floor and
// they agree. The verdict must be the ordinary copy, the reported drift reads
// the confident set alone, and the applied offset stays the median of every
// point (663 ms, not the low-quality spread).
func TestClassifyLiveLowpassCheckpoints(t *testing.T) {
	offsets := []float64{645.6, 645.6, 685.6, 700.5, 679.8, 564.8}
	qualities := []float64{0.735, 0.505, 0.145, 0.141, 0.144, 0.116}

	verdict, classification, drift := classify(offsets, qualities, nil, nil, testAcceptBoundMS, DefaultThresholds)
	if verdict != VerdictOK || classification != ClassificationStable {
		t.Fatalf("verdict/classification = %q/%q, want %q/%q: two agreeing confident points are not drift",
			verdict, classification, VerdictOK, ClassificationStable)
	}
	if drift != 0 {
		t.Fatalf("max drift = %v, want 0: only the two 645.6 ms points are confident", drift)
	}
	if got := math.Round(medianOf(offsets)); got != 663 {
		t.Fatalf("round(median(all offsets)) = %v, want 663: the applied median is unchanged", got)
	}
}

// TestClassifyDriftQualityFloor pins the confident-set rule: only checkpoints
// with quality >= th.DriftQuality may define a drift, and three of them are
// needed. The existing unreliable rule keeps its precedence.
func TestClassifyDriftQualityFloor(t *testing.T) {
	cases := []struct {
		name     string
		offsets  []float64
		qual     []float64
		matchZ   []float64
		want     string
		wantClas string
	}{
		{
			name:     "two confident, four low-quality far apart",
			offsets:  []float64{0, 0, 5000, 5000, 5000, 5000},
			qual:     []float64{0.9, 0.9, 0.15, 0.15, 0.15, 0.15},
			want:     VerdictOK,
			wantClas: ClassificationStable,
		},
		{
			name:     "three confident, three low-quality far apart",
			offsets:  []float64{0, 0, 5000, 5000, 5000, 5000},
			qual:     []float64{0.9, 0.9, 0.9, 0.15, 0.15, 0.15},
			want:     VerdictDrifting,
			wantClas: ClassificationDrifting,
		},
		{
			name:     "four low-quality only, far apart",
			offsets:  []float64{0, 5000, 0, 5000},
			qual:     []float64{0.15, 0.15, 0.15, 0.15},
			want:     VerdictOK,
			wantClas: ClassificationStable,
		},
		{
			name:     "two confident plus one 0.04 with no z",
			offsets:  []float64{0, 0, 100},
			qual:     []float64{0.9, 0.9, 0.04},
			matchZ:   nil,
			want:     VerdictUnreliable,
			wantClas: ClassificationUnreliable,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			verdict, classification, _ := classify(tc.offsets, tc.qual, tc.matchZ, nil, testAcceptBoundMS, DefaultThresholds)
			if verdict != tc.want || classification != tc.wantClas {
				t.Fatalf("verdict/classification = %q/%q, want %q/%q",
					verdict, classification, tc.want, tc.wantClas)
			}
		})
	}
}

// TestAnalyzeLowpassWithPiecewiseOff drives the whole pipeline on the live
// low-pass report with the default (piecewise-off) config: the job publishes
// the ordinary copy and must not carry a "cut not confident" review reason for
// a plan that never ran.
func TestAnalyzeLowpassWithPiecewiseOff(t *testing.T) {
	eng := &scriptedEngine{
		offsets:   []float64{645.6, 645.6, 685.6, 700.5, 679.8, 564.8},
		qualities: []float64{0.735, 0.505, 0.145, 0.141, 0.144, 0.116},
	}
	req := request(t.TempDir())
	req.TargetTracks, req.VaultTracks, req.Policy, req.OriginalLanguage = lowpassRefs()
	cfg := DefaultConfig()
	rep, err := Analyze(context.Background(), eng, cfg, req)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if rep.Verdict != VerdictOK || rep.Classification != ClassificationStable {
		t.Fatalf("verdict/classification = %q/%q, want %q/%q",
			rep.Verdict, rep.Classification, VerdictOK, ClassificationStable)
	}
	if rep.ReviewReason != "" {
		t.Fatalf("review reason = %q, want empty: piecewise is off, so no cut was judged", rep.ReviewReason)
	}
	if rep.Piecewise != nil {
		t.Fatalf("piecewise = %+v, want nil with piecewise off", rep.Piecewise)
	}
	if got := math.Round(medianOf(rep.OffsetsMS)); got != 663 {
		t.Fatalf("round(median(offsets)) = %v, want 663", got)
	}
}

// table and from nowhere else: a hand-built table with an absurd band and a
// zero floor must change the answer, which no surviving literal could do.
func TestThresholdsTableIsTheOnlySource(t *testing.T) {
	if DefaultThresholds.StableSpreadMS != StableSpreadThresholdMS {
		t.Fatalf("DefaultThresholds.StableSpreadMS = %v, want the existing constant %v",
			DefaultThresholds.StableSpreadMS, StableSpreadThresholdMS)
	}
	if DefaultThresholds.LowQuality != LowQualityThreshold {
		t.Fatalf("DefaultThresholds.LowQuality = %v, want the existing constant %v",
			DefaultThresholds.LowQuality, LowQualityThreshold)
	}
	if DefaultThresholds.DriftQuality != DriftQualityFloor {
		t.Fatalf("DefaultThresholds.DriftQuality = %v, want the existing constant %v",
			DefaultThresholds.DriftQuality, DriftQualityFloor)
	}
	if DefaultThresholds.MatchZMaybe != 5.0 || DefaultThresholds.MatchZGood != 10.0 {
		t.Fatalf("DefaultThresholds z bands = %v/%v, want 5/10",
			DefaultThresholds.MatchZMaybe, DefaultThresholds.MatchZGood)
	}

	// A 5 s spread that the 40 ms band would call drifting: the table's band
	// is the only thing that decides.
	spread := []float64{0, 2500, 5000}
	qualities := []float64{0.9, 0.9, 0.9}
	wide := DefaultThresholds
	wide.StableSpreadMS = 1e9
	if verdict, _, _ := classify(spread, qualities, nil, nil, testAcceptBoundMS, wide); verdict != VerdictOK {
		t.Fatalf("verdict = %q with a 1e9 ms band, want ok", verdict)
	}
	if verdict, _, _ := classify(spread, qualities, nil, nil, testAcceptBoundMS, DefaultThresholds); verdict != VerdictDrifting {
		t.Fatalf("verdict = %q with the default band, want drifting", verdict)
	}

	// A zero floor cannot be reached, so nothing is unreliable however weak
	// the correlation and however absent the z.
	weak := DefaultThresholds
	weak.LowQuality = 0
	if verdict, _, _ := classify(spread, []float64{0.01, 0.01, 0.01}, nil, nil, testAcceptBoundMS, weak); verdict == VerdictUnreliable {
		t.Fatalf("verdict = %q with LowQuality 0, want anything but unreliable", verdict)
	}

	// The drift quality floor is the table's number too: three confident points
	// spread 100 ms apart stay ok while only they count, and become drifting
	// when the hand-built floor admits the weak points as well.
	mixed := []float64{0, 0, 0, 100, 100, 100}
	mixedQualities := []float64{0.9, 0.9, 0.9, 0.15, 0.15, 0.15}
	if verdict, _, _ := classify(mixed, mixedQualities, nil, nil, testAcceptBoundMS, DefaultThresholds); verdict != VerdictOK {
		t.Fatalf("verdict = %q with the default DriftQuality, want ok (the weak points are not evidence)", verdict)
	}
	allAdmitted := DefaultThresholds
	allAdmitted.DriftQuality = 0
	if verdict, _, _ := classify(mixed, mixedQualities, nil, nil, testAcceptBoundMS, allAdmitted); verdict != VerdictDrifting {
		t.Fatalf("verdict = %q with DriftQuality 0, want drifting (the table's floor decides)", verdict)
	}
}

// TestReportJSONShapeCarriesMatchZ extends TestReportJSONShape: the new keys
// travel with every report and the existing ones still do.
func TestReportJSONShapeCarriesMatchZ(t *testing.T) {
	rep := Report{
		Verdict:        VerdictOK,
		OffsetsMS:      []float64{1, 2},
		Qualities:      []float64{0.5, 0.6},
		MaxDriftMS:     1,
		Classification: ClassificationStable,
		Checkpoints: []Checkpoint{
			{PositionPct: 10, OffsetMS: 1, Quality: 0.5, OffsetSubMS: 1.3, MatchZ: 27.5, PrecisionMS: 0.125},
			{PositionPct: 25, OffsetMS: 2, Quality: 0.6, OffsetSubMS: 2.1, MatchZ: 31.0, PrecisionMS: 0.125},
		},
		SyncMethod:  reflang.SameLangReference,
		MatchZ:      []float64{27.5, 31},
		PrecisionMS: 0.125,
		Thresholds:  DefaultThresholds,
	}
	raw, err := json.Marshal(rep)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for _, key := range []string{
		"verdict", "offsets_ms", "qualities", "max_drift_ms", "classification", "sync_method",
		"match_z", "precision_ms", "thresholds",
	} {
		if _, ok := fields[key]; !ok {
			t.Fatalf("report JSON missing %q: %s", key, raw)
		}
	}
	// The per-checkpoint keys are not omitempty either: 0 is the documented
	// "not recorded" sentinel, not an absent field.
	var checkpoints []map[string]json.RawMessage
	if err := json.Unmarshal(fields["checkpoints"], &checkpoints); err != nil {
		t.Fatalf("unmarshal checkpoints: %v", err)
	}
	for _, key := range []string{"offset_sub_ms", "match_z", "precision_ms"} {
		if _, ok := checkpoints[0][key]; !ok {
			t.Fatalf("checkpoint JSON missing %q: %s", key, fields["checkpoints"])
		}
	}
	// A zero z is a real value, not an omission.
	legacy := Report{Verdict: VerdictOK, OffsetsMS: []float64{1}, Qualities: []float64{0.5}, MatchZ: []float64{0}}
	zeroRaw, err := json.Marshal(legacy)
	if err != nil {
		t.Fatalf("marshal zero-z report: %v", err)
	}
	var zeroFields map[string]json.RawMessage
	if err := json.Unmarshal(zeroRaw, &zeroFields); err != nil {
		t.Fatalf("unmarshal zero-z report: %v", err)
	}
	if string(zeroFields["match_z"]) == "" {
		t.Fatalf("report JSON dropped a zero match_z: %s", zeroRaw)
	}
}

// TestApplicationJSONCarriesTailSilence is #129: a piecewise render that leaves
// the film's end silent records how much, so a reader can tell the finding from
// a clean success. A copy that covers the film carries no key at all, which is
// what omitempty buys and why the frontend can treat absence as "covers".
func TestApplicationJSONCarriesTailSilence(t *testing.T) {
	raw, err := json.Marshal(Application{
		Mode:          "piecewise",
		Note:          "re-encoded (piecewise, 2 segments)",
		TailSilenceMS: 12000,
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !strings.Contains(string(raw), `"tail_silence_ms":12000`) {
		t.Fatalf("application JSON missing the tail silence: %s", raw)
	}

	covered, err := json.Marshal(Application{Mode: "copy", Note: "copied untouched"})
	if err != nil {
		t.Fatalf("marshal covered: %v", err)
	}
	if strings.Contains(string(covered), "tail_silence_ms") {
		t.Fatalf("application JSON carries a tail silence when the dub covers the film: %s", covered)
	}
}

// TestApplicationTrimmedMSRoundTrip is #240: the measured cut rides in the
// report as application.trimmed_ms, and a fitting dub — whose measured cut is
// zero — carries no key at all, so absence is what the SPA reads as "nothing was
// trimmed" (ADR-0027).
func TestApplicationTrimmedMSRoundTrip(t *testing.T) {
	raw, err := json.Marshal(Application{
		Mode:      "copy",
		Note:      "copied untouched, trimmed 62.500 s past the film",
		TrimmedMS: 62500,
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got := string(fields["trimmed_ms"]); got != "62500" {
		t.Fatalf("trimmed_ms = %s, want 62500 in %s", got, raw)
	}
	var back Application
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatalf("round trip: %v", err)
	}
	if back.TrimmedMS != 62500 {
		t.Fatalf("round-tripped trimmed_ms = %d, want 62500", back.TrimmedMS)
	}

	fitted, err := json.Marshal(Application{Mode: "copy", Note: "copied untouched"})
	if err != nil {
		t.Fatalf("marshal fitted: %v", err)
	}
	if strings.Contains(string(fitted), "trimmed_ms") {
		t.Fatalf("application JSON carries a trimmed_ms for a dub that fitted: %s", fitted)
	}
}

// TestApplicationDubShortfallRoundTrip is #536: a constant-offset mux whose
// published track ends before the film records how far in
// application.dub_shortfall_ms, and a covering dub carries no key at all, so
// absence stays the SPA's "covers the film" signal.
func TestApplicationDubShortfallRoundTrip(t *testing.T) {
	raw, err := json.Marshal(Application{
		Mode:           "copy",
		Note:           "copied untouched",
		DubShortfallMS: 853000,
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got := string(fields["dub_shortfall_ms"]); got != "853000" {
		t.Fatalf("dub_shortfall_ms = %s, want 853000 in %s", got, raw)
	}
	var back Application
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatalf("round trip: %v", err)
	}
	if back.DubShortfallMS != 853000 {
		t.Fatalf("round-tripped dub_shortfall_ms = %d, want 853000", back.DubShortfallMS)
	}

	covering, err := json.Marshal(Application{Mode: "copy", Note: "copied untouched"})
	if err != nil {
		t.Fatalf("marshal covering: %v", err)
	}
	if strings.Contains(string(covering), "dub_shortfall_ms") {
		t.Fatalf("application JSON carries a shortfall for a dub that covers the film: %s", covering)
	}
}

// TestReportCarriesFit: the report publishes the trend next to the spread.
//
// The fixture is the drifting one above, and it is a *step*: the offsets jump
// once and stay put, so the fit must call it a cut — a step is not a drift and
// must never be made muxable by the tempo path. The second half of the test is
// a real linear ramp, which is what a drift looks like.
func TestReportCarriesFit(t *testing.T) {
	eng := &scriptedEngine{offsets: []float64{500, 500, 500, 2000, 2000, 2000}}
	rep, err := Analyze(context.Background(), eng, DefaultConfig(), request(t.TempDir()))
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if rep.Fit == nil {
		t.Fatal("report.fit = nil, want the trend")
	}
	if rep.Fit.Shape != ShapeCut {
		t.Fatalf("fit.shape = %q (slope %v, R2 %v), want %q for a one-step timeline",
			rep.Fit.Shape, rep.Fit.SlopeMSPerSec, rep.Fit.R2, ShapeCut)
	}
	if rep.Fit.SlopeMSPerSec == 0 {
		t.Fatal("fit.slope_ms_per_sec = 0, want the non-zero slope a step produces")
	}
	if rep.Fit.Points != len(rep.OffsetsMS) {
		t.Fatalf("fit.points = %d, want %d", rep.Fit.Points, len(rep.OffsetsMS))
	}

	// A genuine ramp at 40.96 ms/s (25.000 -> 23.976 fps): the fit reports the
	// drift and the factor that would remove it, and analyze leaves
	// TempoApplied alone — only the worker knows whether an encode can run.
	timing := Timing{
		Target: SourceTiming{DurationSec: 600, OriginKnown: true},
		Donor:  SourceTiming{DurationSec: 600, OriginKnown: true},
	}
	windows, err := PlanWindows(timing, DefaultCheckpointPositionsPct, searchWindowSec(DefaultConfig()))
	if err != nil {
		t.Fatalf("PlanWindows: %v", err)
	}
	ramp := make([]float64, len(windows))
	for i, w := range windows {
		ramp[i] = -340 + 40.96*w.FilmStartSec
	}
	rep, err = Analyze(context.Background(), &scriptedEngine{offsets: ramp}, DefaultConfig(), request(t.TempDir()))
	if err != nil {
		t.Fatalf("Analyze(ramp): %v", err)
	}
	if rep.Verdict != VerdictDrifting {
		t.Fatalf("verdict = %q, want %q", rep.Verdict, VerdictDrifting)
	}
	if rep.Fit == nil || rep.Fit.Shape != ShapeDrift {
		t.Fatalf("fit = %+v, want shape %q", rep.Fit, ShapeDrift)
	}
	if math.Abs(rep.Fit.SlopeMSPerSec-40.96) > 0.2 {
		t.Fatalf("fit.slope_ms_per_sec = %v, want 40.96", rep.Fit.SlopeMSPerSec)
	}
	if math.Abs(rep.Fit.TempoFactor-0.95904) > 2e-4 {
		t.Fatalf("fit.tempo_factor = %v, want 0.95904", rep.Fit.TempoFactor)
	}
	if rep.Fit.TempoFactor >= 1 {
		t.Fatalf("fit.tempo_factor = %v for a positive slope, want < 1: the dub runs fast and is slowed",
			rep.Fit.TempoFactor)
	}
	if rep.Fit.TempoApplied {
		t.Fatal("fit.tempo_applied = true, want false: analyze never claims the encode happened")
	}
}

func TestReportJSONShapeCarriesFit(t *testing.T) {
	rep := Report{
		Verdict:        VerdictOK,
		OffsetsMS:      []float64{1, 2, 3},
		Qualities:      []float64{0.5, 0.6, 0.7},
		Classification: ClassificationStable,
		SyncMethod:     reflang.SameLangReference,
		Fit: &LineFit{
			SlopeMSPerSec: 40.96, InterceptMS: -340, ResidualRMSMS: 1.2, MaxResidualMS: 3.4,
			R2: 0.999, Points: 3, Shape: ShapeDrift, TempoFactor: 0.95904,
		},
	}
	raw, err := json.Marshal(rep)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if _, ok := fields["fit"]; !ok {
		t.Fatalf("report JSON missing fit: %s", raw)
	}
	var fit map[string]json.RawMessage
	if err := json.Unmarshal(fields["fit"], &fit); err != nil {
		t.Fatalf("unmarshal fit: %v", err)
	}
	for _, key := range []string{
		"slope_ms_per_sec", "intercept_ms", "residual_rms_ms", "max_residual_ms",
		"r2", "points", "shape", "tempo_factor", "tempo_applied",
	} {
		if _, ok := fit[key]; !ok {
			t.Fatalf("fit JSON missing %q: %s", key, fields["fit"])
		}
	}

	// A 0.4.0 row has no trend at all: the key must be absent, not zeroed, so
	// the UI can tell "never measured" from "measured as flat".
	legacy := Report{Verdict: VerdictOK, OffsetsMS: []float64{1}, Qualities: []float64{0.5}}
	legacyRaw, err := json.Marshal(legacy)
	if err != nil {
		t.Fatalf("marshal legacy: %v", err)
	}
	var legacyFields map[string]json.RawMessage
	if err := json.Unmarshal(legacyRaw, &legacyFields); err != nil {
		t.Fatalf("unmarshal legacy: %v", err)
	}
	if _, ok := legacyFields["fit"]; ok {
		t.Fatalf("legacy report JSON carries fit: %s", legacyRaw)
	}
	if _, ok := legacyFields["application"]; ok {
		t.Fatalf("legacy report JSON carries application: %s", legacyRaw)
	}
}

// TestIntegrationConstantOffsetPrecision runs the existing constant-offset pair
// through the real engine and adds the precision the report now states: the
// staged WAVs are written at 1 kHz, the runner analyses them at the file's rate,
// so one sample is 1 ms. The offsets themselves are unchanged.
func TestIntegrationConstantOffsetPrecision(t *testing.T) {
	eng := requireEngine(t)
	dir := t.TempDir()
	n := durationS * sampleRate
	target := noiseSignal(n, 11)
	writeWAV(t, filepath.Join(dir, "target.wav"), target)
	writeWAV(t, filepath.Join(dir, "donor.wav"), shiftedDonor(target, 1200))

	req := request(dir)
	req.DurationSec = 0 // derive from the WAV headers
	ctx, cancel := context.WithTimeout(context.Background(), testAnalysisBudget)
	defer cancel()
	rep, err := Analyze(ctx, eng, testJobConfig(), req)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if rep.Verdict != VerdictOK {
		t.Fatalf("verdict = %q (offsets %v, drift %v), want ok", rep.Verdict, rep.OffsetsMS, rep.MaxDriftMS)
	}
	for i, off := range rep.OffsetsMS {
		if math.Abs(off-1200) > 5 {
			t.Fatalf("checkpoint %d offset = %v, want ~1200", i, off)
		}
	}
	if rep.PrecisionMS != 1.0 {
		t.Fatalf("precision_ms = %v, want 1.0 (one sample of the 1 kHz fixture)", rep.PrecisionMS)
	}
	if len(rep.MatchZ) != len(rep.OffsetsMS) {
		t.Fatalf("match_z has %d entries for %d checkpoints, want one each", len(rep.MatchZ), len(rep.OffsetsMS))
	}
	for i, z := range rep.MatchZ {
		if !(z > 0) || math.IsNaN(z) || math.IsInf(z, 0) {
			t.Fatalf("checkpoint %d match_z = %v on a clean pair, want a finite positive number", i, z)
		}
	}
}

// Integration: synthesised WAV pairs through the real Rust engine.

const (
	sampleRate = 1000
	durationS  = 600
)

// noiseSignal mirrors internal/sync's deterministic broadband noise.
func noiseSignal(n int, seed uint64) []float32 {
	out := make([]float32, n)
	x := seed | 1
	for i := range out {
		x = x*6364136223846793005 + 1442695040888963407
		out[i] = float32(int64(x>>33)) / float32(1<<31)
	}
	return out
}

// shiftedDonor returns donor[t] = target[t+lead], i.e. the donor runs lead
// samples ahead, so offset_ms = t_target - t_donor is positive.
func shiftedDonor(target []float32, lead int) []float32 {
	out := make([]float32, len(target))
	copy(out, target[lead:])
	return out
}

// piecewiseDonor shifts by leadA before split and leadB from split on. Test
// checkpoint windows straddle neither side of split.
func piecewiseDonor(target []float32, leadA, leadB, split int) []float32 {
	out := make([]float32, len(target))
	for i := range out {
		lead := leadA
		if i >= split {
			lead = leadB
		}
		if i+lead < len(target) {
			out[i] = target[i+lead]
		}
	}
	return out
}

// writeWAV writes mono float32 PCM in a RIFF/WAVE container.
func writeWAV(t *testing.T, path string, samples []float32) {
	t.Helper()
	writeWAVRate(t, path, samples, sampleRate)
}

// writeWAVRate is writeWAV with an explicit sample rate.
func writeWAVRate(tb testing.TB, path string, samples []float32, rate uint32) {
	tb.Helper()
	f, err := os.Create(path)
	if err != nil {
		tb.Fatalf("create %s: %v", path, err)
	}
	defer f.Close()

	const headerLen = 44
	dataLen := len(samples) * 4
	var h [headerLen]byte
	copy(h[0:4], "RIFF")
	binary.LittleEndian.PutUint32(h[4:8], uint32(36+dataLen))
	copy(h[8:12], "WAVE")
	copy(h[12:16], "fmt ")
	binary.LittleEndian.PutUint32(h[16:20], 16)
	binary.LittleEndian.PutUint16(h[20:22], 3) // IEEE float
	binary.LittleEndian.PutUint16(h[22:24], 1) // mono
	binary.LittleEndian.PutUint32(h[24:28], rate)
	binary.LittleEndian.PutUint32(h[28:32], rate*4)
	binary.LittleEndian.PutUint16(h[32:34], 4)
	binary.LittleEndian.PutUint16(h[34:36], 32)
	copy(h[36:40], "data")
	binary.LittleEndian.PutUint32(h[40:44], uint32(dataLen))
	if _, err := f.Write(h[:]); err != nil {
		tb.Fatalf("write header: %v", err)
	}
	buf := make([]byte, 0, 64*1024)
	for _, s := range samples {
		buf = binary.LittleEndian.AppendUint32(buf, math.Float32bits(s))
		if len(buf) >= 64*1024 {
			if _, err := f.Write(buf); err != nil {
				tb.Fatalf("write samples: %v", err)
			}
			buf = buf[:0]
		}
	}
	if _, err := f.Write(buf); err != nil {
		tb.Fatalf("write tail: %v", err)
	}
}

func TestIntegrationConstantOffset(t *testing.T) {
	eng := requireEngine(t)
	dir := t.TempDir()
	n := durationS * sampleRate
	target := noiseSignal(n, 11)
	writeWAV(t, filepath.Join(dir, "target.wav"), target)
	writeWAV(t, filepath.Join(dir, "donor.wav"), shiftedDonor(target, 1200))

	req := request(dir)
	req.DurationSec = 0 // derive from the WAV headers
	ctx, cancel := context.WithTimeout(context.Background(), testAnalysisBudget)
	defer cancel()
	rep, err := Analyze(ctx, eng, testJobConfig(), req)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if rep.Verdict != VerdictOK {
		t.Fatalf("verdict = %q (offsets %v, drift %v), want ok", rep.Verdict, rep.OffsetsMS, rep.MaxDriftMS)
	}
	for i, off := range rep.OffsetsMS {
		if math.Abs(off-1200) > 5 {
			t.Fatalf("checkpoint %d offset = %v, want ~1200", i, off)
		}
	}
	if rep.MaxDriftMS > 40 {
		t.Fatalf("max drift = %v, want <= 40", rep.MaxDriftMS)
	}
}

// TestIntegrationPiecewiseDrift is the re-cut fixture run against the real
// engine: one 2.5 s step at 712 s. Piecewise is disabled here, which is the
// shipped default (05-piecewise-sync.md), so the verdict stays `drifting`.
func TestIntegrationPiecewiseDrift(t *testing.T) {
	assertPiecewiseDrift(t)
}

// TestIntegrationPiecewiseDriftKeepsDriftingVerdict is the named assertion the
// #86 plan states (docs/plans/0.5.0/02-line-fit-drift.md): a step is a
// `drifting` verdict whose trend is a `cut`, never a `drift` — otherwise the
// worker would try to tempo-correct a re-cut and make it muxable.
func TestIntegrationPiecewiseDriftKeepsDriftingVerdict(t *testing.T) {
	assertPiecewiseDrift(t)
}

// assertPiecewiseDrift runs the step fixture once per named test: a `drifting`
// verdict paired with a `cut` shape is the whole point of both.
func assertPiecewiseDrift(t *testing.T) {
	t.Helper()
	eng := requireEngine(t)
	dir := t.TempDir()
	const dur = 1500
	n := dur * sampleRate
	target := noiseSignal(n, 13)
	// 190 s windows centred on 10/25/40/55/70/85 %: 55-245, 280-470, 505-695,
	// 730-920, 955-1145, 1180-1370. A split at 712 s leaves every window
	// entirely on one side.
	donor := piecewiseDonor(target, 500, 2000, 712*sampleRate)
	writeWAV(t, filepath.Join(dir, "target.wav"), target)
	writeWAV(t, filepath.Join(dir, "donor.wav"), donor)

	req := request(dir)
	req.DurationSec = dur
	ctx, cancel := context.WithTimeout(context.Background(), testAnalysisBudget)
	defer cancel()
	rep, err := Analyze(ctx, eng, testJobConfig(), req)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if rep.Verdict != VerdictDrifting || rep.Classification != ClassificationDrifting {
		t.Fatalf("verdict/classification = %q/%q (offsets %v), want drifting", rep.Verdict, rep.Classification, rep.OffsetsMS)
	}
	if rep.MaxDriftMS < 1000 {
		t.Fatalf("max drift = %v, want >= 1000", rep.MaxDriftMS)
	}
	// #86: a re-cut is a step, not a drift. The trend must say so — a job like
	// this stays unmuxable and waits for piecewise segmentation (slice 05).
	// The test keeps its name and its `drifting` verdict because piecewise is
	// off here, which is the shipped default (05-piecewise-sync.md).
	if rep.Fit == nil {
		t.Fatal("report.fit = nil, want the trend")
	}
	if rep.Fit.Shape != ShapeCut {
		t.Fatalf("fit.shape = %q (slope %v, R2 %v), want %q: a step is not a drift",
			rep.Fit.Shape, rep.Fit.SlopeMSPerSec, rep.Fit.R2, ShapeCut)
	}
	if rep.Fit.TempoFactor != 0 {
		t.Fatalf("fit.tempo_factor = %v, want 0: a cut cannot be tempo-corrected", rep.Fit.TempoFactor)
	}
}

func TestIntegrationOutOfRange(t *testing.T) {
	eng := requireEngine(t)
	dir := t.TempDir()
	n := durationS * sampleRate
	target := noiseSignal(n, 17)
	writeWAV(t, filepath.Join(dir, "target.wav"), target)
	// A 5 s shift is visible inside every 150 s slice but exceeds the
	// configured 2 s acceptance bound.
	writeWAV(t, filepath.Join(dir, "donor.wav"), shiftedDonor(target, 5*sampleRate))

	cfg := testJobConfig()
	cfg.MaxOffsetSec = 2
	req := request(dir)
	req.DurationSec = 0
	ctx, cancel := context.WithTimeout(context.Background(), testAnalysisBudget)
	defer cancel()
	rep, err := Analyze(ctx, eng, cfg, req)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if rep.Verdict != VerdictOutOfRange {
		t.Fatalf("verdict = %q (offsets %v), want out_of_range", rep.Verdict, rep.OffsetsMS)
	}
}

// recordingEngine wraps the real engine and keeps the jobs it was handed, so
// integration tests can assert the window the analysis asked for.
type recordingEngine struct {
	inner Engine
	calls []sync.Job
}

func (r *recordingEngine) Run(ctx context.Context, job sync.Job) (sync.Result, error) {
	r.calls = append(r.calls, job)
	return r.inner.Run(ctx, job)
}

// TestIntegrationOffsetWithinSearchWindow places the donor 165 s ahead: beyond
// the 150 s checkpoint window but inside the 180 s max_offset_sec bound. The
// engine can only report it because the analysed slice is widened to
// max_offset_sec + margin; with a 150 s slice the lag cap hides it.
func TestIntegrationOffsetWithinSearchWindow(t *testing.T) {
	eng := &recordingEngine{inner: requireEngine(t)}
	dir := t.TempDir()
	const (
		rate   = 8000
		dur    = 600
		leadMS = 165000
	)
	target := noiseSignal(dur*rate, 19)
	writeWAVRate(t, filepath.Join(dir, "target.wav"), target, rate)
	writeWAVRate(t, filepath.Join(dir, "donor.wav"), shiftedDonor(target, leadMS*rate/1000), rate)

	req := request(dir)
	req.DurationSec = dur
	ctx, cancel := context.WithTimeout(context.Background(), testAnalysisBudget)
	defer cancel()
	rep, err := Analyze(ctx, eng, testJobConfig(), req)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	want := float64(DefaultMaxOffsetSec + CheckWindowMarginSec) // 190 s slice
	for i, job := range eng.calls {
		if job.SliceLenSec != want {
			t.Fatalf("checkpoint %d slice_len = %v, want %v", i, job.SliceLenSec, want)
		}
		if job.WindowSec == nil || *job.WindowSec != want {
			t.Fatalf("checkpoint %d window_sec = %v, want %v", i, job.WindowSec, want)
		}
	}
	for i, off := range rep.OffsetsMS {
		if math.Abs(off-leadMS) > 50 {
			t.Fatalf("checkpoint %d offset = %v, want ~%v", i, off, leadMS)
		}
	}
	// 165 s is inside the settled 180 s acceptance bound.
	if rep.Verdict != VerdictOK || rep.Classification != ClassificationStable {
		t.Fatalf("verdict/classification = %q/%q (offsets %v), want ok/stable", rep.Verdict, rep.Classification, rep.OffsetsMS)
	}
}

// Parallel checkpoints (U-DSP.7).
//
// The invariant under test is the report, not the speed: it must be
// byte-identical for any worker count, and the error must be the lowest failing
// checkpoint whatever order the goroutines finished in.

// withMemAvailable substitutes the effective-memory-limit seam for one test.
// The package's tests are sequential (none calls t.Parallel), so a plain
// variable swap is enough; restore happens on cleanup even after a fatal
// assertion.
func withMemAvailable(t *testing.T, available uint64, ok bool) {
	t.Helper()
	prev := memAvailable
	memAvailable = func() (uint64, bool) { return available, ok }
	t.Cleanup(func() { memAvailable = prev })
}

// parallelConfig is the settled config with n workers and a budget that lets n
// of them through, so a test that is not about the memory ceiling cannot be
// silently reduced by this host's free RAM.
func parallelConfig(t *testing.T, n int) Config {
	t.Helper()
	withMemAvailable(t, 2*checkpointBytes(MaxParallelCheckpoints), true)
	cfg := DefaultConfig()
	cfg.ParallelCheckpoints = n
	return cfg
}

// checkpointStarts maps a checkpoint's planned film start to its index, so a
// stub engine can answer per checkpoint instead of per call order — which is
// what makes a completion-order bug visible.
func checkpointStarts(cfg Config) map[float64]int {
	timing := Timing{
		Target: SourceTiming{DurationSec: 600, OriginKnown: true},
		Donor:  SourceTiming{DurationSec: 600, OriginKnown: true},
	}
	plan, err := PlanWindows(timing, cfg.CheckpointPositionsPct, searchWindowSec(cfg))
	if err != nil {
		panic(err)
	}
	starts := make(map[float64]int, len(plan))
	for i, w := range plan {
		starts[w.FilmStartSec] = i
	}
	return starts
}

// reverseOrderEngine answers per checkpoint but finishes in reverse: the last
// checkpoint returns first. A report assembled in completion order would be
// reversed, so n=1 equality is a real assertion, not a tautology.
type reverseOrderEngine struct {
	starts  map[float64]int
	offsets []float64
}

func (e *reverseOrderEngine) Run(ctx context.Context, job sync.Job) (sync.Result, error) {
	idx, ok := e.starts[job.SliceStartSec]
	if !ok {
		return sync.Result{}, fmt.Errorf("unstubbed slice start %v", job.SliceStartSec)
	}
	if d := time.Duration(len(e.offsets)-1-idx) * 5 * time.Millisecond; d > 0 {
		select {
		case <-time.After(d):
		case <-ctx.Done():
			return sync.Result{}, ctx.Err()
		}
	}
	return echoResult(job, e.offsets[idx], 0.9+float64(idx)/100), nil
}

// TestParallelReportIsOrderIndependent is the invariant: the marshalled report
// for n workers equals the n=1 report byte for byte, while the stub completes
// the checkpoints in the opposite order.
func TestParallelReportIsOrderIndependent(t *testing.T) {
	base := DefaultConfig()
	starts := checkpointStarts(base)
	offsets := []float64{1200, 1203, 1201, 1204, 1202, 1205}

	var want []byte
	for _, n := range []int{1, 2, 4, 6} {
		cfg := parallelConfig(t, n)
		eng := &reverseOrderEngine{starts: starts, offsets: offsets}
		rep, err := Analyze(context.Background(), eng, cfg, request(t.TempDir()))
		if err != nil {
			t.Fatalf("n=%d: Analyze: %v", n, err)
		}
		raw, err := json.Marshal(rep)
		if err != nil {
			t.Fatalf("n=%d: marshal: %v", n, err)
		}
		if n == 1 {
			want = raw
			if len(rep.Checkpoints) != len(offsets) {
				t.Fatalf("checkpoints = %d, want %d", len(rep.Checkpoints), len(offsets))
			}
			for i, cp := range rep.Checkpoints {
				if cp.PositionPct != base.CheckpointPositionsPct[i] || cp.OffsetMS != offsets[i] {
					t.Fatalf("checkpoint %d = %+v, want position %d offset %v",
						i, cp, base.CheckpointPositionsPct[i], offsets[i])
				}
			}
			continue
		}
		if !bytes.Equal(raw, want) {
			t.Fatalf("n=%d report differs from n=1:\n got %s\nwant %s", n, raw, want)
		}
	}
}

// countingEngine tracks how many Run calls are in flight at once. With
// together > 0 it also holds every call until that many are in flight
// together, so the observed maximum is exact rather than a timing guess.
type countingEngine struct {
	together int32
	hold     time.Duration
	open     chan struct{}
	opened   atomic.Bool
	inFlight atomic.Int32
	max      atomic.Int32
}

func newCountingEngine(together int32, hold time.Duration) *countingEngine {
	e := &countingEngine{together: together, hold: hold}
	if together > 0 {
		e.open = make(chan struct{})
	}
	return e
}

func (e *countingEngine) Run(ctx context.Context, job sync.Job) (sync.Result, error) {
	cur := e.inFlight.Add(1)
	defer e.inFlight.Add(-1)
	for {
		max := e.max.Load()
		if cur <= max || e.max.CompareAndSwap(max, cur) {
			break
		}
	}
	if e.together > 0 {
		if cur >= e.together && e.opened.CompareAndSwap(false, true) {
			close(e.open)
		}
		select {
		case <-e.open:
		case <-ctx.Done():
			return sync.Result{}, ctx.Err()
		case <-time.After(10 * time.Second):
			return sync.Result{}, fmt.Errorf("%d checkpoints never ran together, want %d", e.max.Load(), e.together)
		}
		return echoResult(job, 1200, 0.9), nil
	}
	if e.hold > 0 {
		select {
		case <-time.After(e.hold):
		case <-ctx.Done():
			return sync.Result{}, ctx.Err()
		}
	}
	return echoResult(job, 1200, 0.9), nil
}

// TestParallelConcurrencyCap proves the workers are really concurrent and never
// exceed the clamp: maxInFlight is exactly min(n, checkpoints), never more.
func TestParallelConcurrencyCap(t *testing.T) {
	for _, n := range []int{1, 3, 6} {
		cfg := parallelConfig(t, n)
		want := int32(min(n, len(cfg.CheckpointPositionsPct)))
		eng := newCountingEngine(want, 0)
		if _, err := Analyze(context.Background(), eng, cfg, request(t.TempDir())); err != nil {
			t.Fatalf("n=%d: Analyze: %v", n, err)
		}
		if got := eng.max.Load(); got != want {
			t.Fatalf("n=%d: max in flight = %d, want %d", n, got, want)
		}
	}
}

// failingEngine fails the checkpoints in fail, with a per-checkpoint delay, and
// deliberately ignores the context: a checkpoint's own failure must be
// observable even after a sibling has already cancelled the job.
type failingEngine struct {
	starts map[float64]int
	fail   map[int]string
	delay  map[int]time.Duration
}

func (e *failingEngine) Run(_ context.Context, job sync.Job) (sync.Result, error) {
	idx, ok := e.starts[job.SliceStartSec]
	if !ok {
		return sync.Result{}, fmt.Errorf("unstubbed slice start %v", job.SliceStartSec)
	}
	time.Sleep(e.delay[idx])
	if msg, bad := e.fail[idx]; bad {
		return sync.Result{}, errors.New(msg)
	}
	return echoResult(job, 1200, 0.9), nil
}

// TestParallelErrorIsLowestIndex pins the deterministic first error: the higher
// checkpoint fails FASTER, so returning whichever error arrived first would name
// checkpoint 55%; every worker count must name checkpoint 25% instead.
func TestParallelErrorIsLowestIndex(t *testing.T) {
	starts := checkpointStarts(DefaultConfig())
	const wantErr = "analyze: checkpoint 25%: checkpoint 25 exploded"

	for _, n := range []int{1, 2, 3, 6} {
		cfg := parallelConfig(t, n)
		// Repeated so a scheduler-dependent implementation has twenty chances
		// to lose the race differently.
		for attempt := 0; attempt < 20; attempt++ {
			eng := &failingEngine{
				starts: starts,
				fail:   map[int]string{1: "checkpoint 25 exploded", 4: "checkpoint 55 exploded"},
				delay:  map[int]time.Duration{1: 8 * time.Millisecond, 4: time.Millisecond},
			}
			_, err := Analyze(context.Background(), eng, cfg, request(t.TempDir()))
			if err == nil {
				t.Fatalf("n=%d attempt %d: Analyze succeeded, want checkpoint 25%%", n, attempt)
			}
			if err.Error() != wantErr {
				t.Fatalf("n=%d attempt %d: error = %q, want %q", n, attempt, err, wantErr)
			}
		}
	}
}

// blockEngine parks every call until its context is done, as the real engine's
// cooperative cancellation does.
type blockEngine struct{ started chan struct{} }

func (e *blockEngine) Run(ctx context.Context, _ sync.Job) (sync.Result, error) {
	select {
	case e.started <- struct{}{}:
	default:
	}
	<-ctx.Done()
	return sync.Result{}, ctx.Err()
}

// TestParallelCancelStopsAll cancels mid-run: every worker must return, Analyze
// must report one typed error, and no goroutine may be left behind.
func TestParallelCancelStopsAll(t *testing.T) {
	before := runtime.NumGoroutine()

	cfg := parallelConfig(t, 4)
	eng := &blockEngine{started: make(chan struct{}, 1)}
	req := request(t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	finished := make(chan error, 1)
	go func() {
		_, err := Analyze(ctx, eng, cfg, req)
		finished <- err
	}()

	select {
	case <-eng.started:
	case <-time.After(10 * time.Second):
		t.Fatal("no checkpoint reached the engine")
	}
	cancel()

	select {
	case err := <-finished:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Analyze error = %v, want a wrapped context.Canceled", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Analyze did not return after the cancel: a worker is still parked")
	}

	// Every worker exits before Analyze returns; the poll only absorbs the
	// runtime's own bookkeeping.
	deadline := time.Now().Add(5 * time.Second)
	for runtime.NumGoroutine() > before && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if after := runtime.NumGoroutine(); after > before {
		t.Fatalf("goroutines before/after = %d/%d, want no leak", before, after)
	}
}

// TestMemoryCeilingReducesWorkers gives the seam a budget that fits exactly
// three workers: n is reduced from 4, the reduction is logged once, and the
// report is still the n=1 report.
func TestMemoryCeilingReducesWorkers(t *testing.T) {
	withMemAvailable(t, 2*checkpointBytes(3), true)

	// The package's tests are sequential, and the reduction is logged from
	// this test's own goroutine, so an unlocked buffer is enough.
	var logged bytes.Buffer
	prevLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(prevLogger) })

	req := request(t.TempDir())
	single := DefaultConfig()
	single.ParallelCheckpoints = 1
	eng := newCountingEngine(0, 0)
	want, err := Analyze(context.Background(), eng, single, req)
	if err != nil {
		t.Fatalf("n=1: Analyze: %v", err)
	}
	wantJSON, err := json.Marshal(want)
	if err != nil {
		t.Fatalf("marshal n=1: %v", err)
	}

	cfg := DefaultConfig()
	cfg.ParallelCheckpoints = 4
	reduced := newCountingEngine(0, 20*time.Millisecond)
	rep, err := Analyze(context.Background(), reduced, cfg, req)
	if err != nil {
		t.Fatalf("reduced: Analyze: %v", err)
	}
	repJSON, err := json.Marshal(rep)
	if err != nil {
		t.Fatalf("marshal reduced: %v", err)
	}
	if !bytes.Equal(repJSON, wantJSON) {
		t.Fatalf("reduced report differs from n=1:\n got %s\nwant %s", repJSON, wantJSON)
	}

	const line = "analyze: parallel checkpoints reduced 4 → 3 (memory budget)"
	text := logged.String()
	if !strings.Contains(text, line) {
		t.Fatalf("log = %q, want %q", text, line)
	}
	if n := strings.Count(text, "\n"); n != 1 {
		t.Fatalf("log lines = %d, want exactly 1: %q", n, text)
	}
	if got := reduced.max.Load(); got != 3 {
		t.Fatalf("max in flight = %d, want the reduced 3", got)
	}
}

// TestParallelWorkerClamp guards the clamp order independently of the engine:
// the setting is 0/negative → 1, capped at MaxParallelCheckpoints and at the
// checkpoint count, and only then reduced by memory.
func TestParallelWorkerClamp(t *testing.T) {
	withMemAvailable(t, 1<<62, true)
	cases := []struct {
		name      string
		workers   int
		positions []int
		want      int
	}{
		{"zero means one", 0, DefaultCheckpointPositionsPct, 1},
		{"negative means one", -3, DefaultCheckpointPositionsPct, 1},
		{"configured value stands", 4, DefaultCheckpointPositionsPct, 4},
		{"the whole list", 6, DefaultCheckpointPositionsPct, 6},
		{"capped at the hard bound", 99, []int{10, 20, 30, 40, 50, 60, 70, 80, 90}, MaxParallelCheckpoints},
		{"capped at the checkpoint count", 8, []int{10, 20, 30}, 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := DefaultConfig()
			cfg.ParallelCheckpoints = tc.workers
			cfg.CheckpointPositionsPct = tc.positions
			if got := parallelWorkers(cfg); got != tc.want {
				t.Fatalf("parallelWorkers(%d workers, %d checkpoints) = %d, want %d",
					tc.workers, len(tc.positions), got, tc.want)
			}
		})
	}
}

// The effective memory limit.
//
// The guard exists for a container on a larger host, and MemAvailable there
// describes the host: reading only /proc/meminfo would permit every worker on
// a 4 GB container in a 128 GB TrueNAS box and let the OOM killer decide.
// These tests pin the resolution order — cgroup v2, then cgroup v1, then
// MemAvailable, and the smaller of the cgroup limit and MemAvailable.

// withCgroupRoot points the production reader at a temporary cgroup tree.
func withCgroupRoot(t *testing.T, root string) {
	t.Helper()
	prev := cgroupRoot
	cgroupRoot = root
	t.Cleanup(func() { cgroupRoot = prev })
}

// writeCgroupLimit creates one cgroup memory-limit file under root, with
// parents. An empty content means "the file does not exist".
func writeCgroupLimit(t *testing.T, root, rel, content string) {
	t.Helper()
	if content == "" {
		return
	}
	path := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir for %s: %v", rel, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", rel, err)
	}
}

func TestEffectiveMemLimit(t *testing.T) {
	// A 4 GiB container limit, and what MemAvailable reports on a large host.
	const container = uint64(4) << 30
	const host = uint64(120) << 30
	// What cgroup v1 writes when the group has no limit: page-aligned 2^63,
	// i.e. "unlimited", not 8 EiB of RAM.
	const v1Unlimited = "9223372036854771712\n"
	cases := []struct {
		name      string
		v2        string
		v1        string
		meminfo   uint64
		meminfoOK bool
		want      uint64
		wantOK    bool
	}{
		{"v2 limit beats a large MemAvailable", "4294967296\n", "", host, true, container, true},
		{"v2 max means unlimited and falls through", "max\n", "", host, true, host, true},
		{"v1 limit", "", "4294967296\n", host, true, container, true},
		{"v1 near-2^63 means unlimited", "", v1Unlimited, host, true, host, true},
		{"no cgroup file uses MemAvailable", "", "", host, true, host, true},
		{"nothing readable is unknown", "", "", 0, false, 0, false},
		{"MemAvailable wins when it is the smaller ceiling", "17179869184\n", "", container, true, container, true},
		{"v2 wins over v1", "2147483648\n", "4294967296\n", host, true, 2 << 30, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeCgroupLimit(t, root, "memory.max", tc.v2)
			writeCgroupLimit(t, root, "memory/memory.limit_in_bytes", tc.v1)
			meminfo := func() (uint64, bool) { return tc.meminfo, tc.meminfoOK }
			got, ok := effectiveMemLimit(root, meminfo)
			if got != tc.want || ok != tc.wantOK {
				t.Fatalf("effectiveMemLimit = (%d, %v), want (%d, %v)", got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

// TestReadEffectiveMemLimitReadsCgroupRoot checks the production wiring: the
// seam's default reader consults cgroupRoot, so a 2 GiB memory.max caps the
// budget whatever this host's MemAvailable happens to be.
func TestReadEffectiveMemLimitReadsCgroupRoot(t *testing.T) {
	root := t.TempDir()
	writeCgroupLimit(t, root, "memory.max", "2147483648\n")
	withCgroupRoot(t, root)

	got, ok := readEffectiveMemLimit()
	if !ok {
		t.Fatal("readEffectiveMemLimit reported no limit with a 2 GiB memory.max present")
	}
	if got > 2<<30 {
		t.Fatalf("readEffectiveMemLimit = %d, want at most the 2 GiB cgroup limit", got)
	}
}

// The cost model.

// TestCheckpointCostModel pins total(n) = 200 MiB + n x 400 MiB, the arithmetic
// written out in the constants' doc comment.
func TestCheckpointCostModel(t *testing.T) {
	cases := map[int]uint64{0: 0, 1: 600 << 20, 2: 1000 << 20, 3: 1400 << 20, 4: 1800 << 20, 8: 3400 << 20}
	for n, want := range cases {
		if got := checkpointBytes(n); got != want {
			t.Errorf("checkpointBytes(%d) = %d MiB, want %d MiB", n, got>>20, want>>20)
		}
	}
}

// TestWorkerClampForContainerSizes pins the worker counts quoted in
// [parallelWorkers] and in internal/dsp/PERF.md, so the documentation cannot
// drift from the model. The setting is the full 8 in every case, so what is
// measured is the ceiling, not the setting. The checkpoint count is a ceiling
// of its own — the settled policy has six — which is why the last two rows use
// a nine-checkpoint config to see the memory ceiling alone.
func TestWorkerClampForContainerSizes(t *testing.T) {
	const GiB = uint64(1) << 30
	nine := []int{10, 20, 30, 40, 50, 60, 70, 80, 90}
	cases := []struct {
		name      string
		container uint64
		positions []int // nil keeps the settled six
		want      int
	}{
		{"1 GiB, settled six", 1 * GiB, nil, 1},
		{"2 GiB, settled six", 2 * GiB, nil, 2},
		{"4 GiB, settled six", 4 * GiB, nil, 4},
		{"6 GiB, settled six: budget allows 7, the six checkpoints cap it", 6 * GiB, nil, 6},
		{"6 GiB, nine checkpoints", 6 * GiB, nine, 7},
		{"16 GiB, settled six", 16 * GiB, nil, 6},
		{"16 GiB, nine checkpoints: the hard bound", 16 * GiB, nine, MaxParallelCheckpoints},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			withMemAvailable(t, tc.container, true)
			cfg := DefaultConfig()
			cfg.ParallelCheckpoints = MaxParallelCheckpoints
			if tc.positions != nil {
				cfg.CheckpointPositionsPct = tc.positions
			}
			if got := parallelWorkers(cfg); got != tc.want {
				t.Fatalf("container %d GiB: parallelWorkers = %d, want %d",
					tc.container/GiB, got, tc.want)
			}
		})
	}
}

// TestContainerBytesForFourWorkers pins the second documented figure: 3600 MiB
// is the smallest container whose half-budget holds four workers, and one byte
// less drops to three.
func TestContainerBytesForFourWorkers(t *testing.T) {
	const need = 3600 << 20
	if got := 2 * checkpointBytes(4); got != need {
		t.Fatalf("2 x checkpointBytes(4) = %d MiB, want the documented 3600 MiB", got>>20)
	}
	cfg := DefaultConfig()
	cfg.ParallelCheckpoints = 4

	withMemAvailable(t, need, true)
	if got := parallelWorkers(cfg); got != 4 {
		t.Fatalf("container 3600 MiB: parallelWorkers = %d, want 4", got)
	}
	withMemAvailable(t, need-1, true)
	if got := parallelWorkers(cfg); got != 3 {
		t.Fatalf("container 3600 MiB - 1: parallelWorkers = %d, want 3", got)
	}
}

// --- piecewise (#84) -------------------------------------------------------

// TestPiecewiseDisabledReportIsUnchanged is invariant 1 of slice 05, pinned
// rather than argued: with the legacy balanced baseline the report carries no
// piecewise key, no review reason, the same six checkpoints at the same
// percentages and the same verdict numbers it did before the feature existed.
//
// "Byte-identical to main" is checked as "no new key and the same values": a
// golden file of main's bytes would rot the moment an unrelated field is added,
// which is not what this guard is about.
func TestPiecewiseDisabledReportIsUnchanged(t *testing.T) {
	offsets := []float64{1200, 1210, 1195, 1205, 1198, 1202}
	qualities := []float64{0.91, 0.92, 0.90, 0.93, 0.94, 0.95}
	cfg := DefaultConfig()
	cfg.ParallelCheckpoints = 1
	rep, err := Analyze(context.Background(), &scriptedEngine{offsets: offsets, qualities: qualities},
		cfg, request(t.TempDir()))
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	raw, err := json.Marshal(rep)
	if err != nil {
		t.Fatalf("marshal report: %v", err)
	}
	for _, key := range []string{`"piecewise"`, `"review_reason"`} {
		if bytes.Contains(raw, []byte(key)) {
			t.Fatalf("report contains %s with the legacy balanced baseline; the feature is off (D5) and must not "+
				"change one byte of a report it never ran for:\n%s", key, raw)
		}
	}
	if len(rep.Checkpoints) != len(DefaultCheckpointPositionsPct) {
		t.Fatalf("checkpoints = %d, want the legacy %d: the dense plan was selected while piecewise is off",
			len(rep.Checkpoints), len(DefaultCheckpointPositionsPct))
	}
	for i, pct := range DefaultCheckpointPositionsPct {
		if got := rep.Checkpoints[i].PositionPct; got != pct {
			t.Fatalf("checkpoint %d position = %d%%, want the legacy %d%%", i, got, pct)
		}
		if got := rep.Checkpoints[i].OffsetMS; math.Abs(got-offsets[i]) > 1e-9 {
			t.Fatalf("checkpoint %d offset = %v, want %v", i, got, offsets[i])
		}
	}
	if rep.Verdict != VerdictOK || rep.Classification != ClassificationStable {
		t.Fatalf("verdict = %q/%q, want ok/stable", rep.Verdict, rep.Classification)
	}
	if math.Abs(rep.MaxDriftMS-15) > 1e-9 {
		t.Fatalf("max_drift_ms = %v, want 15 (the raw spread, as before)", rep.MaxDriftMS)
	}
	if rep.Piecewise != nil {
		t.Fatalf("report.Piecewise = %+v, want nil", *rep.Piecewise)
	}
	if rep.ReviewReason != "" {
		t.Fatalf("review_reason = %q, want empty", rep.ReviewReason)
	}
}

// TestReportJSONShapeCarriesPiecewise pins the wire shape the SPA reads: the
// segment fields D2b fixed, the boundary fields, and a review reason that is
// absent unless it says something.
func TestReportJSONShapeCarriesPiecewise(t *testing.T) {
	rep := Report{
		Verdict:        VerdictOK,
		Classification: ClassificationPiecewise,
		Piecewise: &Piecewise{
			Segments: []Segment{
				{StartSec: 0, EndSec: 600, OffsetMS: 500, Confidence: 0.9, Points: 12},
				{StartSec: 600, EndSec: 1200, OffsetMS: 2500, Confidence: 0.8, Points: 11},
			},
			Boundaries:       []Boundary{{AtSec: 600, UncertaintySec: 22.5, StepMS: 2000}},
			DominantOffsetMS: 1480,
			StepSec:          45,
		},
	}
	raw, err := json.Marshal(rep)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if _, ok := fields["piecewise"]; !ok {
		t.Fatalf("no piecewise key: %s", raw)
	}
	if _, ok := fields["review_reason"]; ok {
		t.Fatalf("review_reason present while empty: %s", raw)
	}
	var pw map[string]json.RawMessage
	if err := json.Unmarshal(fields["piecewise"], &pw); err != nil {
		t.Fatalf("piecewise is not an object: %s", fields["piecewise"])
	}
	for _, key := range []string{"segments", "boundaries", "dominant_offset_ms", "step_sec"} {
		if _, ok := pw[key]; !ok {
			t.Fatalf("piecewise.%s missing: %s", key, fields["piecewise"])
		}
	}
	if _, ok := pw["rejected_reason"]; ok {
		t.Fatalf("rejected_reason present on an accepted plan: %s", fields["piecewise"])
	}
	var segments []map[string]float64
	if err := json.Unmarshal(pw["segments"], &segments); err != nil {
		t.Fatalf("segments: %v", err)
	}
	for _, key := range []string{"start_sec", "end_sec", "offset_ms", "confidence", "points"} {
		if _, ok := segments[0][key]; !ok {
			t.Fatalf("segment.%s missing: %s", key, pw["segments"])
		}
	}
}

// TestPiecewiseOutOfRangeStillWins pins the one precedence the new rule had to
// respect: an out-of-range checkpoint fails the job whatever the segmentation
// says about the rest of the timeline.
func TestPiecewiseOutOfRangeStillWins(t *testing.T) {
	offsets := []float64{500, 500, 500, 500, 2500, 2500, 2500, 200100}
	accepted := &Piecewise{
		Segments: []Segment{
			{StartSec: 0, EndSec: 300, OffsetMS: 500, Confidence: 0.9, Points: 4},
			{StartSec: 300, EndSec: 700, OffsetMS: 2500, Confidence: 0.9, Points: 4},
		},
		Boundaries:       []Boundary{{AtSec: 300, UncertaintySec: 22.5, StepMS: 2000}},
		DominantOffsetMS: 1500,
	}
	verdict, classification, _ := classify(offsets, fillQualities(len(offsets), 0.9), nil, accepted,
		testAcceptBoundMS, DefaultThresholds)
	if verdict != VerdictOutOfRange || classification != ClassificationOutOfRange {
		t.Fatalf("verdict = %q/%q, want %q/%q: an out-of-range checkpoint outranks an accepted segmentation",
			verdict, classification, VerdictOutOfRange, ClassificationOutOfRange)
	}
}

// TestClassifyPiecewiseOutranksUnreliable pins the *render* half of the
// precedence, which the plan states explicitly:
//
//	out_of_range > piecewise-render-ok > unreliable > piecewise-copy-ok > drifting > ok
//
// A multi-segment plan has a measured boundary and tiles the film, so its
// accepted residual outranks a distrusted sample. The one-segment copy rule sits
// below the loop instead (see TestClassifyOneSegmentPiecewiseCannotLaunderUnreliable).
func TestClassifyPiecewiseOutranksUnreliable(t *testing.T) {
	offsets := []float64{1200, 1210, 1195, 2500}
	qualities := []float64{0.9, 0.9, 0.02, 0.9}
	accepted := &Piecewise{
		Segments: []Segment{
			{StartSec: 0, EndSec: 300, OffsetMS: 1200, Confidence: 0.9, Points: 3},
			{StartSec: 300, EndSec: 600, OffsetMS: 2500, Confidence: 0.9, Points: 1},
		},
		Boundaries:       []Boundary{{AtSec: 300, UncertaintySec: 22.5, StepMS: 1300}},
		DominantOffsetMS: 1805,
		maxResidualMS:    7,
	}
	verdict, classification, drift := classify(offsets, qualities, nil, accepted, testAcceptBoundMS, DefaultThresholds)
	if verdict != VerdictOK || classification != ClassificationPiecewise {
		t.Fatalf("verdict = %q/%q, want ok/piecewise", verdict, classification)
	}
	if drift != accepted.maxResidualMS {
		t.Fatalf("max_drift_ms = %v, want the segmentation's residual %v, not the %v ms step it removed",
			drift, accepted.maxResidualMS, 1300.0)
	}

	// Without an accepted plan the same evidence is unreliable: the piecewise
	// rule is what changed the answer, nothing else.
	if verdict, _, _ := classify(offsets, qualities, nil, nil, testAcceptBoundMS, DefaultThresholds); verdict != VerdictUnreliable {
		t.Fatalf("verdict without segmentation = %q, want %q", verdict, VerdictUnreliable)
	}
}

// TestClassifyOneSegmentPiecewiseMeasuresSpreadFromTheMedian is the unit-level
// statement of #246's copy rule: for an accepted one-segment plan the drift is
// the largest distance of a checkpoint from the rounded median the copy applies,
// not the raw sample spread. The fixture's two outliers straddle the consensus,
// so the raw spread crosses the 40 ms band and the old rule refused the job.
func TestClassifyOneSegmentPiecewiseMeasuresSpreadFromTheMedian(t *testing.T) {
	offsets := []float64{
		-314, -332.375, -332.25, -332.25, -357.875, -357.875,
		-329.5, -327.875, -329.5, -327.875, -332.75, -335.375,
	}
	qualities := fillQualities(len(offsets), 0.4)
	one := &Piecewise{
		Segments:         []Segment{{StartSec: 0, EndSec: 560, OffsetMS: -332.25, Points: len(offsets)}},
		DominantOffsetMS: -332.25,
	}

	verdict, classification, drift := classify(offsets, qualities, nil, one, testAcceptBoundMS, DefaultThresholds)
	if verdict != VerdictOK || classification != ClassificationStable {
		t.Fatalf("verdict = %q/%q, want %q/%q", verdict, classification, VerdictOK, ClassificationStable)
	}
	if got, want := drift, 25.875; math.Abs(got-want) > 1e-9 {
		t.Fatalf("max_drift_ms = %v, want %v: the distance from the applied, rounded median", got, want)
	}

	low, high := offsets[0], offsets[0]
	for _, off := range offsets[1:] {
		if off < low {
			low = off
		}
		if off > high {
			high = off
		}
	}
	if spread := high - low; math.Abs(spread-43.875) > 1e-9 {
		t.Fatalf("raw spread = %v, want 43.875: the fixture must cross the 40 ms band", spread)
	}
	// Without the plan the same evidence is refused, which is the bug this
	// branch fixes.
	if v, _, _ := classify(offsets, qualities, nil, nil, testAcceptBoundMS, DefaultThresholds); v != VerdictDrifting {
		t.Fatalf("verdict without segmentation = %q, want %q: the fixture no longer reproduces the bug",
			v, VerdictDrifting)
	}
}

// TestClassifyOneSegmentPiecewiseKeepsItsGuards pins what the copy rule must
// still refuse. The band is a bound on every point, not a vote: a genuine ramp,
// a genuine cut left as one segment, and a single one-sided outlier beyond the
// band all stay `drifting`. A timeline whose raw spread is already inside the
// band keeps its verdict *and* its raw-spread `max_drift_ms`: the new branch is
// consulted only where the old rule would have refused.
func TestClassifyOneSegmentPiecewiseKeepsItsGuards(t *testing.T) {
	const points = 12
	grid := func(i int) float64 { return 22.5 + 45*float64(i) }

	ramp := make([]float64, points) // 2 ms/s over the 495 s the grid spans
	for i := range ramp {
		ramp[i] = 400 + 2*grid(i)
	}
	step := make([]float64, points) // a 1.5 s cut the plan failed to segment
	for i := range step {
		step[i] = 400
		if i >= points/2 {
			step[i] = 1900
		}
	}
	outlier := make([]float64, points) // one point 43.875 ms off the consensus
	outlier[points-1] = 43.875
	atBound := make([]float64, points) // the median distance is exactly the band
	atBound[points-1] = DefaultThresholds.StableSpreadMS
	jitter := []float64{400, 405, 395, 410, 390, 400, 402, 398, 401, 399, 396, 404}

	plan := func() *Piecewise {
		return &Piecewise{
			Segments:         []Segment{{StartSec: 0, EndSec: 560, OffsetMS: 0, Points: points}},
			DominantOffsetMS: 0,
		}
	}
	spread := func(offsets []float64) float64 {
		low, high := offsets[0], offsets[0]
		for _, off := range offsets[1:] {
			if off < low {
				low = off
			}
			if off > high {
				high = off
			}
		}
		return high - low
	}

	cases := []struct {
		name      string
		offsets   []float64
		want      string
		class     string
		consulted bool // the raw spread must cross the band, so the branch ran
	}{
		{name: "ramp is drift", offsets: ramp, want: VerdictDrifting, class: ClassificationDrifting, consulted: true},
		{name: "cut left whole is drift", offsets: step, want: VerdictDrifting, class: ClassificationDrifting, consulted: true},
		{name: "one-sided outlier is drift", offsets: outlier, want: VerdictDrifting, class: ClassificationDrifting, consulted: true},
		{name: "a point on the bound is drift", offsets: atBound, want: VerdictDrifting, class: ClassificationDrifting, consulted: true},
		{name: "already-stable keeps its raw spread", offsets: jitter, want: VerdictOK, class: ClassificationStable, consulted: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := spread(tc.offsets)
			if tc.consulted && raw < DefaultThresholds.StableSpreadMS {
				t.Fatalf("raw spread = %v, want >= %v: the copy branch must be the thing under test",
					raw, DefaultThresholds.StableSpreadMS)
			}
			if !tc.consulted && raw >= DefaultThresholds.StableSpreadMS {
				t.Fatalf("raw spread = %v, want < %v: this case pins that the branch is not consulted",
					raw, DefaultThresholds.StableSpreadMS)
			}
			verdict, classification, drift := classify(tc.offsets, fillQualities(len(tc.offsets), 0.4), nil,
				plan(), testAcceptBoundMS, DefaultThresholds)
			if verdict != tc.want || classification != tc.class {
				t.Fatalf("verdict = %q/%q, want %q/%q", verdict, classification, tc.want, tc.class)
			}
			if math.Abs(drift-raw) > 1e-9 {
				t.Fatalf("max_drift_ms = %v, want the raw spread %v", drift, raw)
			}
		})
	}
}

// TestClassifyOneSegmentPiecewiseCannotLaunderUnreliable pins the copy rule
// *after* the unreliable loop: a copy applies one constant and has no measured
// boundary, so a residual inside the band must never excuse a checkpoint whose
// quality is below the floor and whose z dissents (or is absent, which is every
// 0.4.0 row).
//
// The offsets are ten 0s, −25 and +25: the raw spread is 50 ms (>= the band, so
// the copy branch is reachable) while every point sits 25 ms from the rounded
// median, well inside it. If the branch were hoisted above the loop it would
// publish `ok` here; the loop must refuse first.
func TestClassifyOneSegmentPiecewiseCannotLaunderUnreliable(t *testing.T) {
	const points = 12
	offsets := make([]float64, points)
	offsets[points-2] = -25
	offsets[points-1] = 25
	qualities := fillQualities(points, 0.9)
	qualities[4] = 0.05
	one := &Piecewise{
		Segments:         []Segment{{StartSec: 0, EndSec: 560, Points: points}},
		DominantOffsetMS: 0,
	}

	if v, c, _ := classify(offsets, qualities, nil, one, testAcceptBoundMS, DefaultThresholds); v != VerdictUnreliable || c != ClassificationUnreliable {
		t.Fatalf("no z: verdict = %q/%q, want %q/%q: the copy rule must sit after the unreliable loop",
			v, c, VerdictUnreliable, ClassificationUnreliable)
	}

	matchZ := make([]float64, points)
	for i := range matchZ {
		matchZ[i] = 20
	}
	matchZ[4] = 2 // below MatchZMaybe: the weak checkpoint's z dissents
	if v, c, _ := classify(offsets, qualities, matchZ, one, testAcceptBoundMS, DefaultThresholds); v != VerdictUnreliable || c != ClassificationUnreliable {
		t.Fatalf("dissenting z: verdict = %q/%q, want %q/%q: a residual inside the band cannot launder distrust",
			v, c, VerdictUnreliable, ClassificationUnreliable)
	}
}

// TestAnalyzePiecewisePlanFallsBackOnShortMedia is #391: media shorter than
// one dense window has no dense plan to place, and must not fail the job. It
// runs the ordinary six-checkpoint plan, records the substitution and — the
// part that decides completed vs needs_review — never consults the segmenter
// (which would reject six points as too few). A 600 s control proves the
// fallback did not replace the dense path.
func TestAnalyzePiecewisePlanFallsBackOnShortMedia(t *testing.T) {
	cfg := DefaultConfig()
	cfg.ParallelCheckpoints = 1
	cfg.AnalysisSource = AnalysisSourceWindows
	cfg.Piecewise.Enabled = true
	cfg.Piecewise.StepSec = 45
	cfg.Piecewise.WindowSec = 60

	shortReq := request(t.TempDir())
	shortReq.DurationSec = 30
	shortSlicer := &recordingSlicer{target: shortReq.TargetPath, donor: shortReq.DonorPath}
	shortCfg := cfg
	shortCfg.Slicer = shortSlicer

	shortOffsets := make([]float64, len(DefaultCheckpointPositionsPct))
	for i := range shortOffsets {
		shortOffsets[i] = -340
	}
	shortEng := &scriptedEngine{offsets: shortOffsets, qualities: fillQualities(len(shortOffsets), 0.9)}

	short, err := Analyze(context.Background(), shortEng, shortCfg, shortReq)
	if err != nil {
		t.Fatalf("30 s Analyze: %v", err)
	}
	if got, want := len(short.Checkpoints), len(DefaultCheckpointPositionsPct); got != want {
		t.Fatalf("30 s checkpoints = %d, want the ordinary six-point plan's %d", got, want)
	}
	for i, cp := range short.Checkpoints {
		if cp.SliceStartSec != 0 || cp.SliceLenSec != 30 {
			t.Fatalf("30 s checkpoint %d slice = %v+%v, want 0+30 (clamped to the whole clip)",
				i, cp.SliceStartSec, cp.SliceLenSec)
		}
	}
	if short.Piecewise != nil {
		t.Fatalf("30 s report.Piecewise = %+v, want nil: the dense plan was never placed", short.Piecewise)
	}
	if short.PiecewiseFallback != PiecewiseFallbackDensePlanShort {
		t.Fatalf("30 s piecewise_fallback = %q, want %q", short.PiecewiseFallback, PiecewiseFallbackDensePlanShort)
	}
	if short.ReviewReason != "" {
		t.Fatalf("30 s review_reason = %q, want empty: the fallback must complete quietly", short.ReviewReason)
	}
	if short.Application != nil {
		t.Fatalf("30 s application = %+v, want nil: the fallback is a plain copy", short.Application)
	}
	if short.Verdict != VerdictOK {
		t.Fatalf("30 s verdict = %q, want %q", short.Verdict, VerdictOK)
	}
	if slices, _ := shortSlicer.counts(); slices != len(DefaultCheckpointPositionsPct) {
		t.Fatalf("30 s slicer calls = %d, want %d (one per ordinary checkpoint)", slices, len(DefaultCheckpointPositionsPct))
	}
	if len(shortEng.calls) != len(DefaultCheckpointPositionsPct) {
		t.Fatalf("30 s engine jobs = %d, want %d", len(shortEng.calls), len(DefaultCheckpointPositionsPct))
	}

	// 600 s is long enough for a dense grid: it must still plan piecewise, and
	// the fallback must stay empty. The dense plan is computed first so the
	// scripted answers track the grid rather than a guessed count.
	timing := Timing{
		Target: SourceTiming{DurationSec: 600, OriginKnown: true},
		Donor:  SourceTiming{DurationSec: 600, OriginKnown: true},
	}
	densePlan, err := PlanWindowsEvery(timing, cfg.Piecewise.StepSec, cfg.Piecewise.WindowSec)
	if err != nil {
		t.Fatalf("600 s PlanWindowsEvery: %v", err)
	}
	if len(densePlan) <= len(DefaultCheckpointPositionsPct) {
		t.Fatalf("600 s dense plan = %d checkpoints, want more than the ordinary %d",
			len(densePlan), len(DefaultCheckpointPositionsPct))
	}

	longReq := request(t.TempDir())
	longReq.DurationSec = 600
	longCfg := cfg
	longCfg.Slicer = &recordingSlicer{target: longReq.TargetPath, donor: longReq.DonorPath}

	longOffsets := make([]float64, len(densePlan))
	for i := range longOffsets {
		longOffsets[i] = -340
	}
	longEng := &scriptedEngine{offsets: longOffsets, qualities: fillQualities(len(longOffsets), 0.9)}

	long, err := Analyze(context.Background(), longEng, longCfg, longReq)
	if err != nil {
		t.Fatalf("600 s Analyze: %v", err)
	}
	if len(long.Checkpoints) != len(densePlan) {
		t.Fatalf("600 s checkpoints = %d, want the dense plan's %d", len(long.Checkpoints), len(densePlan))
	}
	if long.Piecewise == nil {
		t.Fatal("600 s report.Piecewise is nil: a long-enough clip must still plan piecewise")
	}
	if long.PiecewiseFallback != "" {
		t.Fatalf("600 s piecewise_fallback = %q, want empty: the requested plan ran", long.PiecewiseFallback)
	}
}

// TestPiecewiseSingleSegmentIsAnOrdinaryConstantOffset: the dense plan found one
// plateau, which is the answer on a clean film. That is not a rejection — the
// job is the ordinary constant-offset copy — so the fixture asserts acceptance
// rather than the D5 fallback (that path is
// TestBuildSegmentsRejectsAnUnconfidentBoundary).
//
// The engine is scripted from the plan the analysis actually requests, not from
// a fixed list: a fixture that guesses the grid goes stale the moment the
// policy, the duration or MaxDenseSamples changes, and a scripted engine that
// runs out of answers fails "unexpected extra job" instead of testing the
// aggregation.
func TestPiecewiseSingleSegmentIsAnOrdinaryConstantOffset(t *testing.T) {
	cfg := DefaultConfig()
	cfg.ParallelCheckpoints = 1
	cfg.Piecewise.Enabled = true
	cfg.Piecewise.StepSec = 45
	cfg.Piecewise.WindowSec = 45

	req := request(t.TempDir())
	timing := Timing{
		Target: SourceTiming{DurationSec: req.DurationSec, OriginKnown: true},
		Donor:  SourceTiming{DurationSec: req.DurationSec, OriginKnown: true},
	}
	plan, err := PlanWindowsEvery(timing, cfg.Piecewise.StepSec, cfg.Piecewise.WindowSec)
	if err != nil {
		t.Fatalf("PlanWindowsEvery: %v", err)
	}
	if len(plan) < piecewiseMinPoints {
		t.Fatalf("dense plan = %d checkpoints, want at least %d: fewer cannot be segmented",
			len(plan), piecewiseMinPoints)
	}
	// Every checkpoint answers the same offset: nothing to segment.
	offsets := make([]float64, len(plan))
	for i := range offsets {
		offsets[i] = 400
	}
	eng := &scriptedEngine{offsets: offsets, qualities: fillQualities(len(offsets), 0.9)}

	rep, err := Analyze(context.Background(), eng, cfg, req)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if rep.Piecewise == nil {
		t.Fatal("report.Piecewise is nil: a job that ran the dense plan must say so")
	}
	if rep.Piecewise.RejectedReason != "" {
		t.Fatalf("rejected_reason = %q, want empty: one plateau is not a rejected plan",
			rep.Piecewise.RejectedReason)
	}
	if len(rep.Piecewise.Segments) != 1 || len(rep.Piecewise.Boundaries) != 0 {
		t.Fatalf("segments/boundaries = %d/%d, want 1/0: %+v",
			len(rep.Piecewise.Segments), len(rep.Piecewise.Boundaries), rep.Piecewise.Segments)
	}
	// The plan tiles the film even when nothing was cut: it starts at 0 and runs
	// to the film's own length, not to the last window the grid could place. A
	// plan that stopped at the last kept window would publish a track short of
	// the film by the grid's trailing margin.
	if got := rep.Piecewise.Segments[0].StartSec; got != 0 {
		t.Fatalf("first segment starts at %v s, want 0: the report must tile the film", got)
	}
	if got, want := rep.Piecewise.Segments[0].EndSec, req.DurationSec; got != want {
		t.Fatalf("last segment ends at %v s, want the film's %v s", got, want)
	}
	if got := rep.Piecewise.DominantOffsetMS; math.Abs(got-400) > 1e-9 {
		t.Fatalf("dominant offset = %v, want the single offset 400", got)
	}
	// The verdict is the one the job would get without the feature: one offset
	// is `ok`/`stable` and, because the raw spread is already inside the band,
	// the one-segment copy branch is never consulted — the drift stays the raw
	// spread (here 0).
	if rep.Verdict != VerdictOK || rep.Classification != ClassificationStable {
		t.Fatalf("verdict/classification = %q/%q, want %q/%q: a single-offset plan is judged as before",
			rep.Verdict, rep.Classification, VerdictOK, ClassificationStable)
	}
	if rep.MaxDriftMS != 0 {
		t.Fatalf("max_drift_ms = %v, want 0: the offsets are one number", rep.MaxDriftMS)
	}
	if rep.ReviewReason != "" {
		t.Fatalf("review_reason = %q, want empty: a clean single-offset film needs no human look", rep.ReviewReason)
	}
	// A single offset needs no re-encode: the report records the copy it will be.
	if rep.Application == nil {
		t.Fatal("application is nil, want the single-offset copy application")
	}
	if rep.Application.Mode != "copy" || rep.Application.SegmentCount != 0 || rep.Application.Segments != nil {
		t.Fatalf("application = %+v, want a plain copy with no segments", *rep.Application)
	}
	if want := len(plan); len(rep.Checkpoints) != want {
		t.Fatalf("checkpoints = %d, want the dense plan's %d", len(rep.Checkpoints), want)
	}
}

// TestPiecewiseSingleSegmentOutliersStayOK is #246. A dense, accepted
// one-segment plan is judged on the offset the copy actually applies — the
// median — not on the raw sample extremes. The fixture is the issue's own:
// twelve checkpoints whose raw spread is 43.875 ms because two samples straddle
// the consensus, while every point sits within 25.875 ms of the rounded median
// the worker muxes at. With piecewise on the verdict must be the `ok`/`stable`
// the same donor gets with the feature off.
func TestPiecewiseSingleSegmentOutliersStayOK(t *testing.T) {
	cfg := DefaultConfig()
	cfg.ParallelCheckpoints = 1
	cfg.Piecewise.Enabled = true
	cfg.Piecewise.StepSec = 45
	cfg.Piecewise.WindowSec = 45

	offsets := []float64{
		-314, -332.375, -332.25, -332.25, -357.875, -357.875,
		-329.5, -327.875, -329.5, -327.875, -332.75, -335.375,
	}
	qualities := []float64{0.367, 0.423, 0.429, 0.343, 0.544, 0.434, 0.477, 0.148, 0.227, 0.187, 0.165, 0.239}
	eng := &scriptedEngine{offsets: offsets, qualities: qualities}

	req := request(t.TempDir())
	req.DurationSec = 560 // exactly twelve 45 s windows: centres 22.5 .. 517.5
	rep, err := Analyze(context.Background(), eng, cfg, req)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}

	if len(rep.Checkpoints) != 12 {
		t.Fatalf("checkpoints = %d, want the fixture's 12", len(rep.Checkpoints))
	}
	if rep.Piecewise == nil {
		t.Fatal("report.Piecewise is nil: the dense plan ran and must be reported")
	}
	if rep.Piecewise.RejectedReason != "" {
		t.Fatalf("rejected_reason = %q, want empty: the plan is one accepted segment", rep.Piecewise.RejectedReason)
	}
	if len(rep.Piecewise.Segments) != 1 || len(rep.Piecewise.Boundaries) != 0 {
		t.Fatalf("segments/boundaries = %d/%d, want 1/0: %+v",
			len(rep.Piecewise.Segments), len(rep.Piecewise.Boundaries), rep.Piecewise.Segments)
	}

	// Guard that the fixture still reproduces the bug: the raw spread crosses
	// the 40 ms band, so the old rule refuses the job.
	low, high := rep.OffsetsMS[0], rep.OffsetsMS[0]
	for _, off := range rep.OffsetsMS[1:] {
		if off < low {
			low = off
		}
		if off > high {
			high = off
		}
	}
	if spread := high - low; math.Abs(spread-43.875) > 1e-9 {
		t.Fatalf("raw spread = %v, want 43.875: the fixture must still cross the 40 ms band", spread)
	}

	if rep.Verdict != VerdictOK || rep.Classification != ClassificationStable {
		t.Fatalf("verdict = %q/%q, want %q/%q", rep.Verdict, rep.Classification, VerdictOK, ClassificationStable)
	}
	if rep.ReviewReason != "" {
		t.Fatalf("review_reason = %q, want empty: a clean constant-offset copy needs no human look", rep.ReviewReason)
	}
	if got, want := rep.MaxDriftMS, 25.875; math.Abs(got-want) > 1e-9 {
		t.Fatalf("max_drift_ms = %v, want %v: the distance from the applied, rounded median, not the raw spread", got, want)
	}
	if got := rep.Piecewise.DominantOffsetMS; math.Abs(got-(-332.25)) > 1e-9 {
		t.Fatalf("dominant offset = %v, want the median -332.25", got)
	}
	// The acceptance sentence: the copy muxes within 5 ms of the -334 ms the
	// same donor gets with piecewise off.
	if got := math.Abs(rep.Piecewise.DominantOffsetMS - (-334)); got > 5 {
		t.Fatalf("median is %v ms from -334, want at most 5", got)
	}
	if rep.Application == nil {
		t.Fatal("application is nil, want the one-segment copy application")
	}
	if rep.Application.Mode != "copy" || rep.Application.SegmentCount != 0 {
		t.Fatalf("application = %+v, want a plain copy with no segments", *rep.Application)
	}
}

// TestPiecewiseDisabledIgnoresAScriptedDensePlan is the other half of the off
// switch: a caller with a piecewise policy that is off plans six checkpoints
// even though the policy object exists.
func TestPiecewiseDisabledIgnoresAScriptedDensePlan(t *testing.T) {
	cfg := DefaultConfig()
	cfg.ParallelCheckpoints = 1
	cfg.Piecewise = DefaultPiecewisePolicy() // off, but present
	eng := &scriptedEngine{offsets: []float64{500, 500, 500, 500, 500, 500}, qualities: fillQualities(6, 0.9)}
	rep, err := Analyze(context.Background(), eng, cfg, request(t.TempDir()))
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if len(rep.Checkpoints) != len(DefaultCheckpointPositionsPct) {
		t.Fatalf("checkpoints = %d, want the shipped %d", len(rep.Checkpoints), len(DefaultCheckpointPositionsPct))
	}
	if rep.Piecewise != nil {
		t.Fatal("report.Piecewise is set for a policy that is off")
	}
}

// TestPiecewiseRemove20StraddlingCheckpointIsOK is #247's report-level proof:
// the lab's remove20 fixture — a 20 s deletion at 270 s whose straddling
// checkpoint has quality 0.069 — must reach classify as a two-segment render,
// so the verdict is ok/piecewise with the segmentation's residual as its drift.
// Pre-fix the segmenter vetoed the join, and the lone low-quality point made the
// report `unreliable` with no plan at all.
func TestPiecewiseRemove20StraddlingCheckpointIsOK(t *testing.T) {
	eng := &scriptedEngine{
		offsets: []float64{
			-314, -332.375, -332.25, -332.25, -357.875, -357.875,
			19671.5, 19672.125, 19671.5, 19672, 19664.625, 19667.375,
		},
		qualities: []float64{
			0.367, 0.423, 0.429, 0.343, 0.544, 0.437,
			0.069, 0.179, 0.228, 0.202, 0.204, 0.222,
		},
	}
	cfg := DefaultConfig()
	cfg.ParallelCheckpoints = 1
	cfg.Piecewise.Enabled = true
	cfg.Piecewise.StepSec = 45
	cfg.Piecewise.WindowSec = 60
	req := request(t.TempDir())
	req.DurationSec = 600

	rep, err := Analyze(context.Background(), eng, cfg, req)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if len(rep.Checkpoints) != 12 {
		t.Fatalf("checkpoints = %d, want the dense plan's 12", len(rep.Checkpoints))
	}
	// The headline: a lone unreadable straddler must not demote the whole
	// report to unreliable when the join around it was measured.
	if rep.Verdict != VerdictOK || rep.Classification != ClassificationPiecewise {
		t.Fatalf("verdict/classification = %q/%q, want %q/%q (piecewise %+v)",
			rep.Verdict, rep.Classification, VerdictOK, ClassificationPiecewise, rep.Piecewise)
	}
	if rep.Piecewise == nil {
		t.Fatal("report.Piecewise is nil: the dense plan ran and must be reported")
	}
	if rep.Piecewise.RejectedReason != "" {
		t.Fatalf("rejected: %q (segments %+v, boundaries %+v)",
			rep.Piecewise.RejectedReason, rep.Piecewise.Segments, rep.Piecewise.Boundaries)
	}
	if len(rep.Piecewise.Segments) != 2 || len(rep.Piecewise.Boundaries) != 1 {
		t.Fatalf("segments/boundaries = %d/%d, want 2/1: %+v",
			len(rep.Piecewise.Segments), len(rep.Piecewise.Boundaries), rep.Piecewise.Segments)
	}
	if got := math.Abs(rep.Piecewise.Boundaries[0].AtSec - 270); got > 5 {
		t.Fatalf("boundary at %v s, want 270 ± 5", rep.Piecewise.Boundaries[0].AtSec)
	}
	if rep.ReviewReason != "" {
		t.Fatalf("review reason = %q, want none: the plan was accepted", rep.ReviewReason)
	}
	if got, want := rep.MaxDriftMS, 25.5625; math.Abs(got-want) > 1e-9 {
		t.Fatalf("max_drift_ms = %v, want the segmentation's residual %v", got, want)
	}
	// The plan tiles the film: concat needs segment 2 to start at the boundary
	// and the last segment to end at the film's duration.
	first, second := rep.Piecewise.Segments[0], rep.Piecewise.Segments[1]
	if first.StartSec != 0 {
		t.Fatalf("first segment starts at %v s, want 0", first.StartSec)
	}
	if second.StartSec != rep.Piecewise.Boundaries[0].AtSec {
		t.Fatalf("second segment starts at %v s but the boundary is %v s",
			second.StartSec, rep.Piecewise.Boundaries[0].AtSec)
	}
	if second.EndSec != 600 {
		t.Fatalf("second segment ends at %v s, want the film's 600", second.EndSec)
	}
}

// TestFineJoinNoProbeOnShortMiddle is the live twocuts15 fixture through the
// report: 15 s removed at 270 s and at 315 s leaves a 45 s middle, genuinely
// shorter than the 120 s floor. BuildSegments refuses the plan before Analyze
// reaches refineJoins, so no probe is spent and the reason names the after side.
func TestFineJoinNoProbeOnShortMiddle(t *testing.T) {
	offsets := []float64{
		-314, -332.375, -332.25, -332.25, -357.875, -357.875,
		14670.5, 29672.125, 29671.5, 29642, 29664.625, 29667.375,
	}
	qualities := []float64{
		0.367, 0.423, 0.429, 0.343, 0.544, 0.385,
		0.265, 0.207, 0.235, 0.208, 0.264, 0.223,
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
		t.Fatalf("probes = %d, want 0: a short middle is refused before any probe", prober.calls)
	}
	if report.Piecewise == nil || report.Piecewise.accepted() {
		t.Fatalf("piecewise = %+v, want the refused short-middle plan", report.Piecewise)
	}
	const want = "the side after the boundary is shorter than 120 s of film"
	if !strings.Contains(report.Piecewise.RejectedReason, want) {
		t.Fatalf("rejected_reason = %q, want it to name the after side (%q)",
			report.Piecewise.RejectedReason, want)
	}
}

// TestFineJoinNoProbeOnGappedJoin is the live driftcut20 fixture: three
// unreadable checkpoints sit between two runs and an outlier elsewhere rules out
// the one-straddler excuse. BuildSegments refuses the join as never measured, so
// no probe is spent.
func TestFineJoinNoProbeOnGappedJoin(t *testing.T) {
	offsets := []float64{
		-305.625, -281, -214.5, -55534.125, -173.125, -132.75,
		19970.25, 20036.875, 20076.75, 20092.75, 20142.375, 20191.125,
	}
	qualities := []float64{
		0.4, 0.196, 0.141, 0.187, 0.142, 0.237,
		0.054, 0.076, 0.089, 0.111, 0.138, 0.245,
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
		t.Fatalf("probes = %d, want 0: a gapped join is refused before any probe", prober.calls)
	}
	if report.Piecewise == nil {
		t.Fatal("report.Piecewise is nil: the dense plan ran and must be reported")
	}
	if report.Piecewise.accepted() {
		t.Fatalf("piecewise = %+v, want the refused gapped plan", report.Piecewise)
	}
	if report.Piecewise.RejectedReason == "" {
		t.Fatal("rejected_reason is empty: a refused plan must say why")
	}
}

// TestPiecewiseTwoDeletionsAreOK is #248's report-level proof: the live
// twocuts20 fixture — 20 s removed at 180 s and at 420 s — must survive the
// length rule, have its coarse 405 s join placed by the probe bracket, and
// reach classify as a three-segment render. The verdict is ok/piecewise with
// the segmentation's residual as its drift, and no review reason: the fine
// join is a measurement, not a caveat.
func TestPiecewiseTwoDeletionsAreOK(t *testing.T) {
	_, offsets, qualities := twoCuts20(t)
	cfg := twoCutsConfig()
	prober := &scriptedProber{}
	cfg.Prober = prober
	engine := &probeAnswerEngine{
		base: &scriptedEngine{offsets: offsets, qualities: qualities},
		truths: []cutTruth{
			{from: 0, to: 300, cutSec: 180, stepSec: 19.974375, leftMS: -332.25},
			{from: 300, to: 1e9, cutSec: 420, stepSec: 20.00075, leftMS: 19671.5},
		},
	}
	req := request(t.TempDir())
	req.DurationSec = 600

	rep, err := Analyze(context.Background(), engine, cfg, req)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if len(rep.Checkpoints) != 12 {
		t.Fatalf("checkpoints = %d, want the dense plan's 12", len(rep.Checkpoints))
	}
	if rep.Piecewise == nil {
		t.Fatal("report.Piecewise is nil: the dense plan ran and must be reported")
	}
	if rep.Piecewise.RejectedReason != "" {
		t.Fatalf("rejected: %q (segments %+v, boundaries %+v)",
			rep.Piecewise.RejectedReason, rep.Piecewise.Segments, rep.Piecewise.Boundaries)
	}
	if len(rep.Piecewise.Segments) != 3 || len(rep.Piecewise.Boundaries) != 2 {
		t.Fatalf("segments/boundaries = %d/%d, want 3/2: %+v",
			len(rep.Piecewise.Segments), len(rep.Piecewise.Boundaries), rep.Piecewise.Segments)
	}
	first := rep.Piecewise.Boundaries[0]
	if got := math.Abs(first.AtSec - 180); got > 3 {
		t.Fatalf("first boundary at %v s, want the true 180 ± 3 (the probe resolution)", first.AtSec)
	}
	second := rep.Piecewise.Boundaries[1]
	if second.AtSec < 418 || second.AtSec > 421 {
		t.Fatalf("second boundary at %v s, want 418–421", second.AtSec)
	}
	if second.UncertaintySec > fineJoinSafeSec {
		t.Fatalf("second uncertainty = %v s, want ≤ %v", second.UncertaintySec, fineJoinSafeSec)
	}
	if len(prober.calls) == 0 {
		t.Fatal("no probes spent: the 405 join must be placed by the probe bracket")
	}
	if rep.Verdict != VerdictOK || rep.Classification != ClassificationPiecewise {
		t.Fatalf("verdict/classification = %q/%q, want %q/%q (piecewise %+v)",
			rep.Verdict, rep.Classification, VerdictOK, ClassificationPiecewise, rep.Piecewise)
	}
	if rep.ReviewReason != "" {
		t.Fatalf("review reason = %q, want none: the plan was accepted", rep.ReviewReason)
	}
	if got, want := rep.MaxDriftMS, 29.375; math.Abs(got-want) > 1e-9 {
		t.Fatalf("max_drift_ms = %v, want the segmentation's residual %v", got, want)
	}
	// The plan tiles the film around the refined joins: concat needs each
	// segment to start where the previous one ends and the last to reach 600.
	segments := rep.Piecewise.Segments
	if segments[0].StartSec != 0 || segments[0].EndSec != first.AtSec {
		t.Fatalf("first segment = %v..%v, want 0..%v", segments[0].StartSec, segments[0].EndSec, first.AtSec)
	}
	if segments[1].StartSec != first.AtSec || segments[1].EndSec != second.AtSec {
		t.Fatalf("second segment = %v..%v, want %v..%v",
			segments[1].StartSec, segments[1].EndSec, first.AtSec, second.AtSec)
	}
	if segments[2].StartSec != second.AtSec || segments[2].EndSec != 600 {
		t.Fatalf("third segment = %v..%v, want %v..600",
			segments[2].StartSec, segments[2].EndSec, second.AtSec)
	}
}

// TestIntegrationPiecewiseAcceptedIsOK is the acceptance-criteria end-to-end
// case, on real audio: a 25-minute timeline the donor re-cuts by 1.5 s at
// 675 s. With segmentation on, the job is `ok`/`piecewise`, one boundary is
// reported where the edit is, and the drift the report states is the residual
// the segmentation left — a few milliseconds — instead of the 1.5 s step.
//
// The same traffic with piecewise off is TestIntegrationPiecewiseDrift, which
// must keep saying `drifting`: that is the whole point of the feature.
func TestIntegrationPiecewiseAcceptedIsOK(t *testing.T) {
	dir := t.TempDir()
	const (
		dur      = 1500
		splitSec = 675
		leadA    = 500
		leadB    = 2000
	)
	n := dur * sampleRate
	target := noiseSignal(n, 13)
	donor := piecewiseDonor(target, leadA, leadB, splitSec*sampleRate)
	writeWAV(t, filepath.Join(dir, "target.wav"), target)
	writeWAV(t, filepath.Join(dir, "donor.wav"), donor)

	cfg := DefaultConfig()
	cfg.ParallelCheckpoints = 1
	cfg.Piecewise.Enabled = true
	cfg.Piecewise.StepSec = 45
	cfg.Piecewise.WindowSec = 45
	// The dense grid is planned from the timeline length, so the request must
	// carry it: the shipped `request` helper describes a 600 s film, and a plan
	// that stops at 585 s never samples the cut at 675 s.
	req := request(dir)
	req.DurationSec = dur
	// The join is positive, gap-free and 22.5 s wide, so it triggers fine join
	// placement; a scripted prober for this fixture's known 1.5 s cut supplies
	// the measurement the production slicer would (#248).
	cfg.Prober = &scriptedProber{}
	engine := &probeAnswerEngine{
		base:   requireEngine(t),
		truths: []cutTruth{{from: 0, to: 1e9, cutSec: splitSec, stepSec: 1.5, leftMS: leadA}},
	}
	rep, err := Analyze(context.Background(), engine, cfg, req)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if rep.Piecewise == nil {
		t.Fatal("report.Piecewise is nil: the dense plan ran and must be reported")
	}
	if rep.Piecewise.RejectedReason != "" {
		t.Fatalf("rejected: %q (segments %+v, boundaries %+v)",
			rep.Piecewise.RejectedReason, rep.Piecewise.Segments, rep.Piecewise.Boundaries)
	}
	if len(rep.Piecewise.Segments) != 2 || len(rep.Piecewise.Boundaries) != 1 {
		t.Fatalf("segments/boundaries = %d/%d, want 2/1: %+v",
			len(rep.Piecewise.Segments), len(rep.Piecewise.Boundaries), rep.Piecewise.Segments)
	}
	if got := math.Abs(rep.Piecewise.Boundaries[0].AtSec - splitSec); got > 45 {
		t.Fatalf("boundary at %v s, want ~%v s (±one 45 s step)", rep.Piecewise.Boundaries[0].AtSec, splitSec)
	}
	if got, want := rep.Piecewise.Boundaries[0].StepMS, float64(leadB-leadA); math.Abs(got-want) > 20 {
		t.Fatalf("boundary step = %v ms, want ~%v", got, want)
	}
	if rep.Verdict != VerdictOK || rep.Classification != ClassificationPiecewise {
		t.Fatalf("verdict = %q/%q, want %q/%q", rep.Verdict, rep.Classification, VerdictOK, ClassificationPiecewise)
	}
	if rep.MaxDriftMS >= 40 {
		t.Fatalf("max_drift_ms = %v, want the residual (< the 40 ms stable band), not the 1.5 s step it removed",
			rep.MaxDriftMS)
	}
	// The raw timeline still shows the cut: the fit describes the evidence, the
	// segmentation describes what the job did about it.
	if rep.Fit == nil || rep.Fit.Shape != ShapeCut {
		t.Fatalf("fit = %+v, want shape %q: the report must still say the timeline was cut", rep.Fit, ShapeCut)
	}
	if rep.Piecewise.Segments[0].OffsetMS >= rep.Piecewise.Segments[1].OffsetMS {
		t.Fatalf("segment offsets = %v then %v, want the first half closer: the donor gains lead at the cut",
			rep.Piecewise.Segments[0].OffsetMS, rep.Piecewise.Segments[1].OffsetMS)
	}
	if got, want := rep.Piecewise.StepSec, 45.0; math.Abs(got-want) > 1e-9 {
		t.Fatalf("piecewise.step_sec = %v, want %v", got, want)
	}
}

// TestReportLowpassFilterOmitempty pins the report's own self-description: a
// low-pass report names the selected band, and a same-language report has no
// key at all rather than an empty one.
func TestReportLowpassFilterOmitempty(t *testing.T) {
	fallback := Report{SyncMethod: reflang.LowpassFallback, LowpassFilter: "bandreject_speech"}
	data, err := json.Marshal(fallback)
	if err != nil {
		t.Fatalf("marshal fallback report: %v", err)
	}
	if !strings.Contains(string(data), `"lowpass_filter":"bandreject_speech"`) {
		t.Errorf("fallback report does not name the band: %s", data)
	}

	sameLang := Report{SyncMethod: reflang.SameLangReference}
	data, err = json.Marshal(sameLang)
	if err != nil {
		t.Fatalf("marshal same-language report: %v", err)
	}
	if strings.Contains(string(data), `"lowpass_filter"`) {
		t.Errorf("same-language report carries a lowpass_filter key: %s", data)
	}
}
