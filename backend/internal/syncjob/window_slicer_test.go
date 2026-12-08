package syncjob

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
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Subject412/dubarr/backend/internal/analyze"
	"github.com/Subject412/dubarr/backend/internal/dsp/wav"
	"github.com/Subject412/dubarr/backend/internal/probe"
	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
	syncpkg "github.com/Subject412/dubarr/backend/internal/sync"
)

// The fixture durations mirror the real pair used by the source-timing work:
// the container states both, the target is half a second longer, and the
// analysed track starts half a second into the target container.
const (
	testTargetDur   = 5431772 * time.Millisecond
	testDonorDur    = 5431232 * time.Millisecond
	testTargetStart = 500 * time.Millisecond
	testDonorStart  = 20 * time.Millisecond
)

// pinMaximumAccuracy stores the seeded Maximum-accuracy section — the shipped
// fresh-install default, whose piecewise block is on — for a test whose subject
// is the piecewise path (#391). newHarness pins the legacy balanced/off section
// instead; call this after it to switch.
func pinMaximumAccuracy(t *testing.T, f *fixture) {
	t.Helper()
	raw, err := json.Marshal(settings.StrategyOptions(settings.Preset(analyze.PresetMaximumAccuracy)))
	if err != nil {
		t.Fatalf("marshal maximum-accuracy strategy: %v", err)
	}
	if err := f.settings.Set(context.Background(), settings.KeySyncStrategy, raw); err != nil {
		t.Fatalf("pin maximum-accuracy strategy: %v", err)
	}
}

// TestShortMediaPiecewiseRunsTheOrdinaryPlan is #391 at the job seam: a clip
// shorter than one dense window keeps analysis_source=windows and runs the
// ordinary six-checkpoint plan; Execute returns the report's piecewise_fallback
// as the row's analysis_fallback instead of failing. Segmentation never runs
// (six points would be rejected and park the job at needs_review), and the
// fallback does not escalate to a whole-track decode.
func TestShortMediaPiecewiseRunsTheOrdinaryPlan(t *testing.T) {
	h := newHarness(t, withDurations(30*time.Second, 30*time.Second))
	pinMaximumAccuracy(t, h.f)
	h.engine.script = flatScript(-340)

	jobID := h.newJob(t, analyze.AnalysisSourceWindows)
	report, source, fallback, err := h.execute(t, jobID)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	if source != analyze.AnalysisSourceWindows {
		t.Fatalf("analysis_source = %q, want %q: the fallback keeps the requested mode",
			source, analyze.AnalysisSourceWindows)
	}
	if fallback != analyze.PiecewiseFallbackDensePlanShort {
		t.Fatalf("analysis_fallback = %q, want %q", fallback, analyze.PiecewiseFallbackDensePlanShort)
	}
	if report.PiecewiseFallback != analyze.PiecewiseFallbackDensePlanShort {
		t.Fatalf("report.piecewise_fallback = %q, want %q",
			report.PiecewiseFallback, analyze.PiecewiseFallbackDensePlanShort)
	}
	if report.Piecewise != nil {
		t.Fatalf("report.Piecewise = %+v, want nil: the dense plan was never placed", report.Piecewise)
	}
	if report.ReviewReason != "" {
		t.Fatalf("review_reason = %q, want empty: the fallback must complete quietly", report.ReviewReason)
	}
	if report.Verdict != analyze.VerdictOK {
		t.Fatalf("verdict = %q, want %q", report.Verdict, analyze.VerdictOK)
	}
	if got, want := len(report.Checkpoints), len(analyze.DefaultCheckpointPositionsPct); got != want {
		t.Fatalf("checkpoints = %d, want the ordinary %d", got, want)
	}
	for i, cp := range report.Checkpoints {
		if cp.SliceStartSec != 0 || cp.SliceLenSec != 30 {
			t.Fatalf("checkpoint %d slice = %v+%v, want 0+30 (clamped to the 30 s clip)",
				i, cp.SliceStartSec, cp.SliceLenSec)
		}
	}
	if got := h.wholeDecodeCount(); got != 0 {
		t.Fatalf("whole-track decodes = %d, want 0: the fallback stays windowed", got)
	}
}

// TestModeDecision is the whole decision table: windows only when the setting
// asks for it, both inputs stated a duration, both stated an origin and the
// plan validates. Everything else is full, with a reason an operator can read.
func TestModeDecision(t *testing.T) {
	windows := analyze.DefaultConfig()
	windows.AnalysisSource = analyze.AnalysisSourceWindows
	full := analyze.DefaultConfig()
	full.AnalysisSource = analyze.AnalysisSourceFull

	known := SourceTimings{
		Target: SourceTiming{Duration: testTargetDur, Known: true},
		Donor:  SourceTiming{Duration: testDonorDur, Known: true},
	}
	noDonorDuration := known
	noDonorDuration.Donor.Duration = 0
	noTargetDuration := known
	noTargetDuration.Target.Duration = 0
	unknownDonorOrigin := known
	unknownDonorOrigin.Donor.Known = false
	unknownTargetOrigin := known
	unknownTargetOrigin.Target.Known = false
	// A file shorter than the window is not a planning failure: the planner
	// shrinks the window to the file (its own "file shorter than window" case),
	// so a 100 s film analysed with a 190 s window is simply the whole file.
	// reasonPlanInvalid therefore stays a defensive branch - the clamp cannot
	// produce an unplaceable window, which the planner's tests also record.
	shortFile := SourceTimings{
		Target: SourceTiming{Duration: 100 * time.Second, Known: true},
		Donor:  SourceTiming{Duration: 100 * time.Second, Known: true},
	}

	cases := []struct {
		name       string
		cfg        analyze.Config
		timings    SourceTimings
		wantSource string
		wantReason string
	}{
		{"windows and both timings", windows, known, analyze.AnalysisSourceWindows, ""},
		{"setting says full", full, known, analyze.AnalysisSourceFull, reasonSettingFull},
		{"donor duration unknown", windows, noDonorDuration, analyze.AnalysisSourceFull, reasonNoDuration},
		{"target duration unknown", windows, noTargetDuration, analyze.AnalysisSourceFull, reasonNoDuration},
		{"donor origin unknown", windows, unknownDonorOrigin, analyze.AnalysisSourceFull, reasonUnknownOrigin},
		{"target origin unknown", windows, unknownTargetOrigin, analyze.AnalysisSourceFull, reasonUnknownOrigin},
		{"no timing probed at all", windows, SourceTimings{}, analyze.AnalysisSourceFull, reasonNoDuration},
		{"plan does not fit", windows, shortFile, analyze.AnalysisSourceWindows, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mode := decideAnalysisSource(tc.cfg, tc.timings)
			if mode.Source != tc.wantSource || mode.Reason != tc.wantReason {
				t.Fatalf("mode = %q/%q, want %q/%q", mode.Source, mode.Reason, tc.wantSource, tc.wantReason)
			}
			if mode.Source != analyze.AnalysisSourceWindows {
				if mode.DurationSec != 0 || mode.Checkpoints != 0 {
					t.Errorf("full mode carries duration %v and %d windows, want none",
						mode.DurationSec, mode.Checkpoints)
				}
				return
			}
			// The base is whichever source is shorter, for every case - not the
			// fixture's duration, which only applies to the full-length ones.
			want := math.Min(tc.timings.Target.Duration.Seconds(), tc.timings.Donor.Duration.Seconds())
			if mode.DurationSec != want {
				t.Errorf("duration base = %v s, want the shorter source %v s", mode.DurationSec, want)
			}
			if want := len(windows.CheckpointPositionsPct); mode.Checkpoints != want {
				t.Errorf("windows = %d, want %d", mode.Checkpoints, want)
			}
		})
	}
}

// TestFallbackOnTwoSuspects drives the whole fallback: two windows pinned to the
// engine's search edge cannot be repaired one at a time, so the job decodes both
// whole tracks, its report is the full-mode report, and the row says what
// happened.
func TestFallbackOnTwoSuspects(t *testing.T) {
	h := newHarness(t)
	// The windows at 25% and 70% sit on the boundary: |lag| == max_lag.
	script := flatScript(-340)
	script["25"] = []answer{{offsetMS: 190000, quality: 0.9}}
	script["70"] = []answer{{offsetMS: -190000, quality: 0.9}}
	h.engine.script = script

	jobID := h.newJob(t, analyze.AnalysisSourceWindows)
	report, source, fallback, err := h.execute(t, jobID)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	if got := h.wholeDecodeCount(); got != 2 {
		t.Errorf("whole-track decodes = %d, want 2 (the fallback decodes both sides)", got)
	}
	equalCheckpoints(t, report, h.referenceReport(t, h.modeDuration()))

	rec := h.job(t, jobID)
	if rec.Status != store.SyncJobAnalyzing {
		t.Fatalf("status = %q, want analyzing (Execute is status-preserving; parking is the worker's step)", rec.Status)
	}
	if source != analyze.AnalysisSourceFull || fallback != "2-suspect-windows" {
		t.Fatalf("analysis = %q/%q, want full/2-suspect-windows", source, fallback)
	}
}

// TestRetryRecoversOneSuspect is the repair path: one spike is re-decoded once
// at the longer pre-roll, and when it lands in the band the job keeps the
// windowed source and records no fallback, states the retried value at that
// index and leaves the other five checkpoints byte-identical.
func TestRetryRecoversOneSuspect(t *testing.T) {
	h := newHarness(t)
	script := flatScript(-340)
	script["40"] = []answer{
		{offsetMS: 800, quality: 0.42},  // first pass: a lone spike
		{offsetMS: -341, quality: 0.93}, // retry: back on the line
	}
	h.engine.script = script

	firstPass := h.referenceReport(t, h.modeDuration())

	jobID := h.newJob(t, analyze.AnalysisSourceWindows)
	report, source, fallback, err := h.execute(t, jobID)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got := h.wholeDecodeCount(); got != 0 {
		t.Fatalf("whole-track decodes = %d, want 0 (the retry repaired the job)", got)
	}

	if source != analyze.AnalysisSourceWindows || fallback != "" {
		t.Fatalf("analysis = %q/%q, want windows with no fallback", source, fallback)
	}
	if got := report.OffsetsMS[2]; got != -341 {
		t.Errorf("retried checkpoint offset = %v, want -341", got)
	}
	if got := report.Qualities[2]; got != 0.93 {
		t.Errorf("retried checkpoint quality = %v, want 0.93", got)
	}
	for i := range report.Checkpoints {
		if i == 2 {
			continue
		}
		if got, want := checkpointJSON(t, report.Checkpoints[i]), checkpointJSON(t, firstPass.Checkpoints[i]); got != want {
			t.Errorf("checkpoint %d changed by the retry\n got %s\nwant %s", i, got, want)
		}
	}
	// The re-decode used the longer pre-roll, on the flagged window only.
	retried := h.decodeCalls(WindowRetryPrerollSec)
	if len(retried) != 2 {
		t.Fatalf("decodes at %gs = %v, want both sides of one window", WindowRetryPrerollSec, retried)
	}
	for _, call := range retried {
		if !strings.HasPrefix(call, "40/") {
			t.Errorf("retry decoded %q, want only the window at 40%%", call)
		}
	}
}

// TestShortWindowFallsBack is the decode-failure path: a window whose frame
// gate fails is not a failed job, it is a fallback whose count says how many
// window decodes the job lost.
func TestShortWindowFallsBack(t *testing.T) {
	cases := []struct {
		name string
		// fails reports whether the decode at this pre-roll fails.
		fails func(preroll float64) bool
		want  string
	}{
		{"retry recovers the window", func(preroll float64) bool { return preroll == WindowPrerollSec }, "1-short-window"},
		{"retry fails too", func(preroll float64) bool { return true }, "2-short-window"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			// The other five checkpoints must still answer, or the "a window
			// failure must not fail the job" claim is tested against a harness
			// that fails everything for an unrelated reason.
			h.engine.script = flatScript(-340)
			h.decode.fail = func(w analyze.Window, side Side, preroll float64) error {
				if w.PositionPct != 40 || side != SideTarget || !tc.fails(preroll) {
					return nil
				}
				return &ErrShortWindow{Path: "t.wav", Frames: 100, Want: 4000}
			}
			jobID := h.newJob(t, analyze.AnalysisSourceWindows)
			report, source, fallback, err := h.execute(t, jobID)
			if err != nil {
				t.Fatalf("Execute: %v (a window failure must not fail the job)", err)
			}
			if report.Verdict == "" {
				t.Error("fallback report has no verdict")
			}
			rec := h.job(t, jobID)
			if rec.Status != store.SyncJobAnalyzing {
				t.Fatalf("status = %q, want analyzing", rec.Status)
			}
			if source != analyze.AnalysisSourceFull || fallback != tc.want {
				t.Fatalf("analysis = %q/%q, want full/%s", source, fallback, tc.want)
			}
			if got := h.wholeDecodeCount(); got != 2 {
				t.Errorf("whole-track decodes = %d, want 2", got)
			}
		})
	}
}

// TestLongerDonorCompletesAnalysis is issue #249's acceptance row: a donor 60 s
// longer than the film. The container claims a 600.021 s target track while the
// whole decode holds 600.0135 s, so the windowed 85 % window ends past the audio
// and its echo comes back short. The fallback must still complete: its plan is
// made from the decoded WAVs, so the tail checkpoint reads exactly the audio the
// target holds and the job records full + 1-short-window.
func TestLongerDonorCompletesAnalysis(t *testing.T) {
	const (
		probeTarget   = 600021 * time.Millisecond // 600.021 s
		probeDonor    = 660000 * time.Millisecond // 660.000 s, 60 s longer
		decodedTarget = 600013500 * time.Microsecond
		decodedDonor  = probeDonor
	)
	h := newHarness(t,
		withDurations(probeTarget, probeDonor),
		withDecodedDurations(decodedTarget, decodedDonor))
	// The first windowed pass at 85 % reads 7.5 ms less than it planned: its
	// decode ends at the target's real tail, not the container's claim.
	script := flatScript(-340)
	script["85"] = []answer{{offsetMS: -340, quality: 0.9, analyzedLen: 189.9925}}
	h.engine.script = script

	jobID := h.newJob(t, analyze.AnalysisSourceWindows)
	report, source, fallback, err := h.execute(t, jobID)
	if err != nil {
		t.Fatalf("Execute: %v (a longer donor must not fail the job)", err)
	}
	if source != analyze.AnalysisSourceFull || fallback != "1-short-window" {
		t.Fatalf("analysis = %q/%q, want full/1-short-window", source, fallback)
	}
	if got, want := len(report.Checkpoints), len(analyze.DefaultCheckpointPositionsPct); got != want {
		t.Fatalf("checkpoints = %d, want %d", got, want)
	}
	if got := h.wholeDecodeCount(); got != 2 {
		t.Errorf("whole-track decodes = %d, want 2", got)
	}

	decodedTargetSec := decodedTarget.Seconds()
	oneSample := 1.0 / windowSampleRate
	checkpoint := checkpointAt(t, report, 85)
	if want := 410.0135; math.Abs(checkpoint.SliceStartSec-want) > 1e-9 {
		t.Errorf("85%% slice_start_sec = %v, want %v", checkpoint.SliceStartSec, want)
	}
	if want := sliceLenSec(analyze.DefaultConfig()); checkpoint.SliceLenSec != want {
		t.Errorf("85%% slice_len_sec = %v, want %v", checkpoint.SliceLenSec, want)
	}
	if end := checkpoint.SliceStartSec + checkpoint.SliceLenSec; math.Abs(end-decodedTargetSec) > oneSample {
		t.Errorf("85%% window ends at %.6f s, decoded target ends at %.6f s", end, decodedTargetSec)
	}
}

// TestShorterDonorKeepsTodaysFallback is acceptance 3: an equal-or-shorter donor
// must plan exactly as it did before the clamp. The probe base is servable, so
// the whole-file pass keeps it and the six checkpoints are the pre-change plan
// field by field; the fallback reason is unchanged too.
func TestShorterDonorKeepsTodaysFallback(t *testing.T) {
	const (
		probeTarget   = 600021 * time.Millisecond
		probeDonor    = 600000 * time.Millisecond // equal-or-shorter shape
		decodedTarget = 600013500 * time.Microsecond
		decodedDonor  = probeDonor
	)
	h := newHarness(t,
		withDurations(probeTarget, probeDonor),
		withDecodedDurations(decodedTarget, decodedDonor))
	script := flatScript(-340)
	script["85"] = []answer{{offsetMS: -340, quality: 0.9, analyzedLen: 189.9925}}
	h.engine.script = script

	jobID := h.newJob(t, analyze.AnalysisSourceWindows)
	report, source, fallback, err := h.execute(t, jobID)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if source != analyze.AnalysisSourceFull || fallback != "1-short-window" {
		t.Fatalf("analysis = %q/%q, want full/1-short-window", source, fallback)
	}

	checkpoint := checkpointAt(t, report, 85)
	if want := 410.0; math.Abs(checkpoint.SliceStartSec-want) > 1e-9 {
		t.Errorf("85%% slice_start_sec = %v, want %v", checkpoint.SliceStartSec, want)
	}
	if want := sliceLenSec(analyze.DefaultConfig()); checkpoint.SliceLenSec != want {
		t.Errorf("85%% slice_len_sec = %v, want %v", checkpoint.SliceLenSec, want)
	}

	// The plan the mode decision made from the probe timings before the clamp:
	// this pair must reproduce it exactly.
	probeTiming := analyze.Timing{
		Target: analyze.SourceTiming{DurationSec: probeTarget.Seconds(), OriginKnown: true},
		Donor:  analyze.SourceTiming{DurationSec: probeDonor.Seconds(), OriginKnown: true},
	}
	want, err := analyze.PlanWindows(probeTiming, analyze.DefaultCheckpointPositionsPct,
		sliceLenSec(analyze.DefaultConfig()))
	if err != nil {
		t.Fatalf("reference plan: %v", err)
	}
	if len(report.Checkpoints) != len(want) {
		t.Fatalf("checkpoints = %d, want %d", len(report.Checkpoints), len(want))
	}
	for i := range want {
		got := report.Checkpoints[i]
		if math.Abs(got.SliceStartSec-want[i].FilmStartSec) > 1e-9 {
			t.Errorf("checkpoint %d%% slice_start_sec = %v, want %v",
				got.PositionPct, got.SliceStartSec, want[i].FilmStartSec)
		}
		if got.SliceLenSec != want[i].LenSec {
			t.Errorf("checkpoint %d%% slice_len_sec = %v, want %v",
				got.PositionPct, got.SliceLenSec, want[i].LenSec)
		}
	}
}

// TestWindowSlicerProbe is the no-media probe seam (#248): a probe cuts the
// target at the film position and the donor at its own explicit seek, each
// carrying that input's timeline correction, returns the Slice the engine
// reads, never enters the window failure map, and counts its decoded seconds.
func TestWindowSlicerProbe(t *testing.T) {
	const (
		targetFilm       = 420.0
		donorFilm        = 400.0
		probeLen         = 8.0
		targetCorrection = 0.5
		donorCorrection  = 0.02
	)
	jobDir := t.TempDir()
	var calls []analyze.Window
	slicer := newWindowSlicer(windowSlicerSpec{
		jobDir:           jobDir,
		targetPath:       "/target.mkv",
		donorPath:        "/donor.mkv",
		targetCorrection: targetCorrection,
		donorCorrection:  donorCorrection,
		decode: func(_ context.Context, _, _ string, _ int, _ string,
			w analyze.Window, _ Side, _ float64, _ string) error {
			calls = append(calls, w)
			return nil
		},
	})

	w, slice, err := slicer.Probe(context.Background(), targetFilm, donorFilm, probeLen, 1001)
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if len(calls) != 2 {
		t.Fatalf("decode calls = %d, want one per side", len(calls))
	}
	for _, got := range calls {
		if got.TargetSeekSec != targetFilm+targetCorrection {
			t.Errorf("target seek = %v, want %v", got.TargetSeekSec, targetFilm+targetCorrection)
		}
		if got.DonorSeekSec != donorFilm+donorCorrection {
			t.Errorf("donor seek = %v, want %v", got.DonorSeekSec, donorFilm+donorCorrection)
		}
		if got.FilmStartSec != targetFilm || got.LenSec != probeLen || got.PositionPct != 1001 {
			t.Errorf("probe window = %+v, want film %v for %v s at id 1001", got, targetFilm, probeLen)
		}
	}
	if w.PositionPct != 1001 || w.FilmStartSec != targetFilm || w.LenSec != probeLen {
		t.Fatalf("returned window = %+v", w)
	}
	if slice.LenSec != probeLen {
		t.Errorf("slice length = %v, want %v", slice.LenSec, probeLen)
	}
	if slice.TargetPath != windowFilePath(jobDir, w, SideTarget) ||
		slice.DonorPath != windowFilePath(jobDir, w, SideDonor) {
		t.Errorf("slice paths = %q/%q, want the probe's own window files", slice.TargetPath, slice.DonorPath)
	}
	preroll := commonPreroll(WindowPrerollSec, targetFilm+targetCorrection, donorFilm+donorCorrection)
	if slice.EngineStartSec != preroll {
		t.Errorf("engine start = %v, want the present pre-roll %v", slice.EngineStartSec, preroll)
	}
	if got, want := slicer.DecodedSeconds(), 2*(preroll+probeLen); math.Abs(got-want) > 1e-9 {
		t.Errorf("decoded seconds = %v, want %v", got, want)
	}
	if _, _, ok := slicer.Failure(); ok {
		t.Error("a probe wrote the window failure map: probe failures are a plan guard, not a job window")
	}

	// A probe whose decode fails is unusable, not a suspect window: nothing may
	// reach the retry/fallback policy's map.
	failing := newWindowSlicer(windowSlicerSpec{
		jobDir:     jobDir,
		targetPath: "/target.mkv",
		donorPath:  "/donor.mkv",
		decode: func(_ context.Context, _, _ string, _ int, _ string,
			_ analyze.Window, _ Side, _ float64, _ string) error {
			return errors.New("decode failed")
		},
	})
	if _, _, err := failing.Probe(context.Background(), targetFilm, donorFilm, probeLen, 1002); err == nil {
		t.Fatal("Probe = nil error, want the decode failure")
	}
	if _, _, ok := failing.Failure(); ok {
		t.Error("a failed probe entered the window failure map: it must stay a plan guard")
	}

	// The probe decode is gated by the same verifyWindow as any window: a 10 s
	// file (2 s pre-roll + the 8 s probe) that is 10 ms short is frame-gate
	// legal — the case that used to reach the analyser's one-sample echo check
	// as a silent `decode` — while a half-length slice is refused. The echo
	// slack in analyze.runProbeJob is calibrated against this gate.
	const want = int64((WindowPrerollSec + probeLen) * windowSampleRate)
	short := filepath.Join(t.TempDir(), "probe-short.wav")
	writeFloatWAV(t, short, int(want-int64(0.01*windowSampleRate)), windowSampleRate)
	if err := verifyWindow(short, want, windowSampleRate); err != nil {
		t.Fatalf("a 10 ms-short 10 s probe is frame-gate legal, got %v", err)
	}
	half := filepath.Join(t.TempDir(), "probe-half.wav")
	writeFloatWAV(t, half, int(want/2), windowSampleRate)
	if err := verifyWindow(half, want, windowSampleRate); err == nil {
		t.Fatal("a half-length probe passed the frame gate")
	}
}

// TestDecodedSecondsCounter is the structural speed gate: a windowed job reads
// the windows it planned and nothing else, a full job reads both whole tracks.
func TestDecodedSecondsCounter(t *testing.T) {
	h := newHarness(t, withDurations(testTargetDur, testTargetDur))
	h.engine.script = flatScript(-340)

	windowed := h.newJob(t, analyze.AnalysisSourceWindows)
	run, err := h.runAnalysis(t, windowed)
	if err != nil {
		t.Fatalf("runAnalysis (windows): %v", err)
	}
	gate := 6 * 2 * (190 + WindowPrerollSec)
	if run.DecodedSec > gate {
		t.Errorf("windowed run decoded %v s, gate is %v s", run.DecodedSec, gate)
	}
	if run.DecodedSec != gate {
		t.Errorf("windowed run decoded %v s, want %v s (six windows, both sides)", run.DecodedSec, gate)
	}
	windowedSec := run.DecodedSec

	full := h.newJob(t, analyze.AnalysisSourceFull)
	run, err = h.runAnalysis(t, full)
	if err != nil {
		t.Fatalf("runAnalysis (full): %v", err)
	}
	if want := 2 * testTargetDur.Seconds(); run.DecodedSec != want {
		t.Errorf("full run decoded %v s, want %v s (both whole tracks)", run.DecodedSec, want)
	}
	if run.DecodedSec <= windowedSec {
		t.Errorf("full run decoded %v s, no more than the windowed run's %v s", run.DecodedSec, windowedSec)
	}
}

// TestLogLines pins the two operator lines: the mode decision always, the
// fallback when it fires, both naming the job.
func TestLogLines(t *testing.T) {
	h := newHarness(t)

	h.engine = h.newStub(flatScript(-340))
	cleanJob := h.newJob(t, analyze.AnalysisSourceWindows)
	if _, _, _, err := h.execute(t, cleanJob); err != nil {
		t.Fatalf("Execute (windows): %v", err)
	}

	falling := flatScript(-340)
	falling["25"] = []answer{{offsetMS: 190000, quality: 0.9}}
	falling["70"] = []answer{{offsetMS: -190000, quality: 0.9}}
	h.engine = h.newStub(falling)
	fallbackJob := h.newJob(t, analyze.AnalysisSourceWindows)
	if _, _, _, err := h.execute(t, fallbackJob); err != nil {
		t.Fatalf("Execute (fallback): %v", err)
	}

	logs := h.logs.String()
	for _, want := range []string{
		fmt.Sprintf("job %d analysis_source=windows windows=6 preroll=2s", cleanJob),
		fmt.Sprintf("job %d analysis_source=windows windows=6 preroll=2s", fallbackJob),
		fmt.Sprintf("job %d analysis fallback=full reason=2-suspect-windows", fallbackJob),
	} {
		if !strings.Contains(logs, want) {
			t.Errorf("log is missing %q\n%s", want, logs)
		}
	}
	if strings.Contains(logs, fmt.Sprintf("job %d analysis fallback", cleanJob)) {
		t.Errorf("job %d logged a fallback it did not take\n%s", cleanJob, logs)
	}
}

// --- harness ---------------------------------------------------------------

// harness is one fixture wired to stubs: no ffmpeg, no media, no ffprobe, and
// a scripted engine. Everything below those seams is the production path.
type harness struct {
	t         *testing.T
	f         *fixture
	logs      *bytes.Buffer
	engine    *stubEngine
	decode    *decodeStub
	targetDur time.Duration
	donorDur  time.Duration
	// decodedTarget/decodedDonor are what the two whole-track decodes really
	// hold. They default to the probe durations; a fixture whose container
	// claim overstates the decode sets them apart (issue #249).
	decodedTarget time.Duration
	decodedDonor  time.Duration
	targetPath    string
	libID         int64
	plID          int64

	mu           sync.Mutex
	wholeDecodes int
}

type harnessOption func(*harness)

// withDurations sets the lengths the two containers report.
func withDurations(target, donor time.Duration) harnessOption {
	return func(h *harness) {
		h.targetDur, h.donorDur = target, donor
	}
}

// withDecodedDurations sets what the two whole-track decodes really hold,
// independently of what the containers claim: the probe can promise a tail the
// decoder never writes (issue #249).
func withDecodedDurations(target, donor time.Duration) harnessOption {
	return func(h *harness) {
		h.decodedTarget, h.decodedDonor = target, donor
	}
}

func newHarness(t *testing.T, opts ...harnessOption) *harness {
	t.Helper()
	h := &harness{
		t:         t,
		f:         newFixture(t),
		logs:      &bytes.Buffer{},
		decode:    &decodeStub{},
		targetDur: testTargetDur,
		donorDur:  testDonorDur,
	}
	for _, opt := range opts {
		opt(h)
	}
	// A fixture that does not distinguish probe from decode decodes exactly
	// what its containers stated, which is the healthy pair every older test
	// uses.
	if h.decodedTarget == 0 {
		h.decodedTarget = h.targetDur
	}
	if h.decodedDonor == 0 {
		h.decodedDonor = h.donorDur
	}
	h.engine = h.newStub(nil)

	dir := t.TempDir()
	h.targetPath = filepath.Join(dir, "Movie.mkv")
	if err := os.WriteFile(h.targetPath, []byte("not really a matroska file"), 0o600); err != nil {
		t.Fatal(err)
	}
	plPath := filepath.Join(dir, "track.pl.mka")
	enPath := filepath.Join(dir, "track.en.mka")
	for _, path := range []string{plPath, enPath} {
		if err := os.WriteFile(path, []byte("not really an mka: "+filepath.Base(path)), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	mediaID := insertMedia(t, h.f.db)
	h.plID = insertTrack(t, h.f.db.DB, mediaID, "group-1", "pl", plPath)
	insertTrack(t, h.f.db.DB, mediaID, "group-1", "en", enPath)
	h.libID = insertLibrary(t, h.f.db.DB, h.targetPath, "eligible", "eng")

	h.f.svc.logger = slog.New(slog.NewTextHandler(h.logs, nil))
	// Not a real binary: every decode in this file is stubbed, so a job that
	// tried to run ffmpeg would fail loudly instead of quietly working.
	h.f.svc.ffmpegPath = "/nonexistent/ffmpeg"
	h.f.svc.probeTimings = h.probe
	h.f.svc.probeTarget = h.probe
	h.f.svc.windowDecode = h.decode.decode
	h.f.svc.wholeDecode = h.wholeDecode
	h.f.svc.engine = h.engine
	// The subject is the slicer and its scripted six-point plan, not the shipped
	// preset: pin the analyzer's balanced/off section so the plan is unchanged.
	pinLegacyStrategy(t, h.f)
	return h
}

// newStub builds an engine stub whose window positions match this fixture's
// plan, so a whole-file pass can be answered from the same script.
func (h *harness) newStub(script map[string][]answer) *stubEngine {
	positions := planPositions(math.Min(h.targetDur.Seconds(), h.donorDur.Seconds()),
		sliceLenSec(analyze.DefaultConfig()))
	return &stubEngine{script: script, positions: positions, seen: map[string]int{}}
}

// probe answers both probe seams from the harness's timings: the target is a
// video container whose analysed track starts half a second in, the staged
// donor is an audio file.
func (h *harness) probe(ctx context.Context, path string) (probe.MediaInfo, error) {
	if path == h.targetPath {
		return probe.MediaInfo{
			Path: path, Duration: h.targetDur, StartTimeKnown: true,
			Tracks: []probe.AudioTrack{{
				Index: 0, Channels: 2, Codec: "pcm_s16le", Language: "eng", LanguageISO1: "en",
				Duration: h.targetDur, StartTime: testTargetStart, StartTimeKnown: true,
			}},
		}, nil
	}
	return probe.MediaInfo{
		Path: path, Duration: h.donorDur, StartTime: testDonorStart, StartTimeKnown: true,
		Tracks: []probe.AudioTrack{{
			Index: 0, Channels: 2, Codec: "pcm_s16le", Language: "en", LanguageISO1: "en",
			Duration: h.donorDur, StartTime: testDonorStart, StartTimeKnown: true,
		}},
	}, nil
}

// wholeDecode stands in for the two whole-track decodes. It writes a header
// declaring what the decode really holds — the probe's own length unless the
// fixture says the container overstates it — because the setting-full path and
// the fallback derive their plan from those headers. No samples are written;
// the stub engine reads only the frame count.
func (h *harness) wholeDecode(ctx context.Context, ffmpeg, input string, stream int, filter, out string) error {
	h.mu.Lock()
	h.wholeDecodes++
	h.mu.Unlock()
	dur := h.decodedTarget
	if input != h.targetPath {
		dur = h.decodedDonor
	}
	return writeHeaderOnlyWAV(out, dur, windowSampleRate)
}

func (h *harness) wholeDecodeCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.wholeDecodes
}

// newJob records the analysis source in settings and posts one job.
func (h *harness) newJob(t *testing.T, source string) int64 {
	t.Helper()
	row := fmt.Sprintf(`{"analysis_source":%q}`, source)
	if _, err := h.f.db.DB.ExecContext(context.Background(),
		`INSERT OR REPLACE INTO settings (key, value) VALUES (?, ?)`,
		settings.KeySyncDefaults, row); err != nil {
		t.Fatalf("set %s: %v", row, err)
	}
	h.f.svc.engine = h.engine
	rec := postJob(t, h.f.mux, fmt.Sprintf(`{"vault_track_id":%d,"target_library_cache_id":%d}`,
		h.plID, h.libID))
	if rec.Code != 201 {
		t.Fatalf("create job = %d %s", rec.Code, rec.Body)
	}
	var job JobInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &job); err != nil {
		t.Fatalf("decode job: %v", err)
	}
	return job.ID
}

// execute stands in for the worker's claim. Execute writes nothing to the row,
// so it returns the report and the mode/fallback the worker would record; the
// row itself stays analyzing, exactly as a real pass leaves it mid-job.
func (h *harness) execute(t *testing.T, jobID int64) (analyze.Report, string, string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// The job must be analyzing before the analysis runs, exactly as in
	// production: the fixture approves under Manual, so the operator's start is
	// the admission the claim re-proves.
	if err := h.f.db.RequestSyncJobMux(ctx, jobID); err != nil {
		t.Fatalf("RequestSyncJobMux(%d): %v", jobID, err)
	}
	if _, err := h.f.db.ClaimSyncJob(ctx, jobID, true); err != nil {
		t.Fatalf("ClaimSyncJob(%d): %v", jobID, err)
	}
	return h.f.svc.Execute(ctx, jobID)
}

func (h *harness) runAnalysis(t *testing.T, jobID int64) (analysisRun, error) {
	t.Helper()
	return h.f.svc.runAnalysis(context.Background(), h.job(t, jobID))
}

func (h *harness) job(t *testing.T, jobID int64) store.SyncJobRecord {
	t.Helper()
	rec, ok, err := h.f.db.SyncJobByID(context.Background(), jobID)
	if err != nil || !ok {
		t.Fatalf("SyncJobByID = %v/%v", ok, err)
	}
	return rec
}

// modeDuration is the window plan's duration base for this fixture.
func (h *harness) modeDuration() float64 {
	return math.Min(h.targetDur.Seconds(), h.donorDur.Seconds())
}

// referenceReport runs the plan outside the job with no slicer: the whole-file
// analysis over the same duration, whose checkpoint fields are the plan's own.
// It is the byte-identical reference the retry must not disturb.
func (h *harness) referenceReport(t *testing.T, durationSec float64) analyze.Report {
	t.Helper()
	policy, cfg, _, _, _ := h.f.svc.analysisPolicy(context.Background(), store.SyncJobRecord{})
	cfg.Slicer = nil
	report, err := analyze.Analyze(context.Background(), h.engine, cfg, analyze.Request{
		TargetPath:  "/reference/target.wav",
		DonorPath:   "/reference/donor.wav",
		DurationSec: durationSec,
		TargetTracks: []probe.AudioTrack{
			{Index: 0, Channels: 2, Language: "eng", LanguageISO1: "en"},
		},
		VaultTracks: []probe.AudioTrack{
			{Index: 0, Channels: 2, Language: "pl", LanguageISO1: "pl"},
			{Index: 1, Channels: 2, Language: "en", LanguageISO1: "en"},
		},
		Policy:           policy,
		OriginalLanguage: "eng",
	})
	if err != nil {
		t.Fatalf("reference analyze: %v", err)
	}
	return report
}

// decodeCalls lists the windows decoded at one pre-roll, as "pct/side".
func (h *harness) decodeCalls(preroll float64) []string {
	return h.decode.at(preroll)
}

// --- stubs -----------------------------------------------------------------

// decodeStub stands in for the window decode and its frame gate.
type decodeStub struct {
	mu    sync.Mutex
	calls []decodeCall
	fail  func(w analyze.Window, side Side, preroll float64) error
}

type decodeCall struct {
	positionPct int
	side        Side
	preroll     float64
}

func (d *decodeStub) decode(ctx context.Context, ffmpeg, input string, stream int, filter string,
	w analyze.Window, side Side, preroll float64, out string) error {
	d.mu.Lock()
	d.calls = append(d.calls, decodeCall{positionPct: w.PositionPct, side: side, preroll: preroll})
	fail := d.fail
	d.mu.Unlock()
	if fail != nil {
		return fail(w, side, preroll)
	}
	return nil
}

func (d *decodeStub) at(preroll float64) []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]string, 0, len(d.calls))
	for _, c := range d.calls {
		if c.preroll == preroll {
			out = append(out, fmt.Sprintf("%d/%s", c.positionPct, c.side))
		}
	}
	return out
}

// answer is one scripted engine result. analyzedLen is what the engine says it
// read, in seconds; 0 means "exactly the planned length". A non-zero value lets
// a fixture echo a short window (a decode that ended before the plan did)
// without changing the plan itself.
type answer struct {
	offsetMS    float64
	quality     float64
	analyzedLen float64
}

// stubEngine answers every engine call from a script keyed by the window the
// job is about, so a test decides what each window measured and what the retry
// of one window measures. A whole-file pass is answered with the window's
// first-pass value: it analyses the same plan, at the same film positions.
type stubEngine struct {
	mu        sync.Mutex
	script    map[string][]answer
	positions map[string]float64
	calls     int
	seen      map[string]int
}

func (e *stubEngine) Run(ctx context.Context, job syncpkg.Job) (syncpkg.Result, error) {
	key, whole := e.windowKey(job)
	e.mu.Lock()
	e.calls++
	nth := 1
	if !whole {
		e.seen[key]++
		nth = e.seen[key]
	}
	answers := e.script[key]
	e.mu.Unlock()
	if len(answers) == 0 {
		return syncpkg.Result{}, fmt.Errorf("stubEngine: no script for %q", key)
	}
	if nth > len(answers) {
		nth = len(answers)
	}
	a := answers[nth-1]
	analyzedLen := a.analyzedLen
	if whole {
		// A whole-file job reads the two staged WAVs, so it can only echo what
		// they hold: the same rounding and truncation sync.Runner applies. A
		// reference analysis over paths that were never decoded (the harness's
		// byte-identical reference report) keeps the plan's own length.
		decoded, ok, err := wholeAnalyzedLen(job)
		if err != nil {
			return syncpkg.Result{}, err
		}
		if ok {
			analyzedLen = decoded
		}
	}
	if analyzedLen == 0 {
		analyzedLen = job.SliceLenSec
	}
	return syncpkg.Result{
		OffsetMS:           a.offsetMS,
		CorrelationQuality: a.quality,
		SampleRate:         windowSampleRate,
		Analyzed:           syncpkg.Analyzed{Start: job.SliceStartSec, Len: analyzedLen},
	}, nil
}

// wholeAnalyzedLen is how much audio a whole-file job really reads: the start
// and length rounded to frames exactly as sync.Runner does, truncated at the
// shorter of the two WAVs' last frame. The one-sample edge between the plan's
// seconds and the frame grid is absorbed here, as the echo check absorbs it.
//
// ok is false when the paths are not on disk: the harness's reference report
// analyses planned paths that were never decoded, and keeps the old behaviour
// of echoing the plan.
func wholeAnalyzedLen(job syncpkg.Job) (seconds float64, ok bool, err error) {
	for _, path := range []string{job.TargetPath, job.DonorPath} {
		if _, statErr := os.Stat(path); statErr != nil {
			return 0, false, nil
		}
	}
	minFrames := int64(-1)
	rate := uint32(0)
	for _, path := range []string{job.TargetPath, job.DonorPath} {
		reader, openErr := wav.Open(path)
		if openErr != nil {
			return 0, false, fmt.Errorf("stubEngine: %w", openErr)
		}
		frames := reader.Frames()
		if rate == 0 {
			rate = reader.SampleRate()
		}
		reader.Close()
		if minFrames < 0 || frames < minFrames {
			minFrames = frames
		}
	}
	if rate == 0 {
		return 0, false, fmt.Errorf("stubEngine: decoded pair states a 0 Hz sample rate")
	}
	start := int64(math.Round(job.SliceStartSec * float64(rate)))
	if start >= minFrames {
		return 0, false, fmt.Errorf("stubEngine: slice start %.6f s is at or past the decoded pair's %.6f s",
			job.SliceStartSec, float64(minFrames)/float64(rate))
	}
	length := int64(math.Round(job.SliceLenSec * float64(rate)))
	if available := minFrames - start; length > available {
		length = available
	}
	return float64(length) / float64(rate), true, nil
}

// windowKey names the window an engine job belongs to. A windowed job points at
// {jobDir}/win/{pct}/t.wav; a whole-file job points at the staged WAV and
// carries the plan's film start, so the position is recovered from there.
func (e *stubEngine) windowKey(job syncpkg.Job) (string, bool) {
	dir := filepath.Dir(job.TargetPath)
	if filepath.Base(filepath.Dir(dir)) == "win" {
		return filepath.Base(dir), false
	}
	for key, start := range e.positions {
		if math.Abs(start-job.SliceStartSec) < 0.5 {
			return key, true
		}
	}
	return "whole", true
}

// planPositions maps each checkpoint percentage to the film position the plan
// gives it: the same clamp analyze.PlanWindows applies, for a duration base.
func planPositions(durationSec, windowSec float64) map[string]float64 {
	positions := map[string]float64{}
	for _, pct := range analyze.DefaultCheckpointPositionsPct {
		start := float64(pct)/100*durationSec - windowSec/2
		if start < 0 {
			start = 0
		}
		if max := durationSec - windowSec; start > max {
			start = max
		}
		positions[fmt.Sprintf("%d", pct)] = start
	}
	return positions
}

// flatScript scripts one answer for every checkpoint.
func flatScript(offsetMS float64) map[string][]answer {
	script := map[string][]answer{}
	for _, pct := range analyze.DefaultCheckpointPositionsPct {
		script[fmt.Sprintf("%d", pct)] = []answer{{offsetMS: offsetMS, quality: 0.9}}
	}
	return script
}

// --- assertions ------------------------------------------------------------

func checkpointJSON(t *testing.T, checkpoint analyze.Checkpoint) string {
	t.Helper()
	raw, err := json.Marshal(checkpoint)
	if err != nil {
		t.Fatalf("marshal checkpoint %d: %v", checkpoint.PositionPct, err)
	}
	return string(raw)
}

// equalCheckpoints reports whether two reports say the same thing.
func equalCheckpoints(t *testing.T, got, want analyze.Report) {
	t.Helper()
	if len(got.Checkpoints) != len(want.Checkpoints) {
		t.Fatalf("checkpoints = %d, want %d", len(got.Checkpoints), len(want.Checkpoints))
	}
	for i := range want.Checkpoints {
		if gotJSON, wantJSON := checkpointJSON(t, got.Checkpoints[i]), checkpointJSON(t, want.Checkpoints[i]); gotJSON != wantJSON {
			t.Errorf("checkpoint %d\n got %s\nwant %s", i, gotJSON, wantJSON)
		}
	}
	if got.Verdict != want.Verdict || got.SyncMethod != want.SyncMethod {
		t.Errorf("verdict/method = %q/%q, want %q/%q", got.Verdict, got.SyncMethod, want.Verdict, want.SyncMethod)
	}
}

// writeHeaderOnlyWAV writes a RIFF header declaring durationSec of PCM16 audio
// and no samples at all: the analysis reads durations from the header when the
// mode has none to offer, and the stub engine opens nothing.
func writeHeaderOnlyWAV(path string, duration time.Duration, sampleRate int) error {
	const bits = 16
	byteRate := sampleRate * bits / 8
	dataSize := uint32(duration.Seconds() * float64(byteRate))

	var buf bytes.Buffer
	buf.WriteString("RIFF")
	binary.Write(&buf, binary.LittleEndian, uint32(36))
	buf.WriteString("WAVEfmt ")
	binary.Write(&buf, binary.LittleEndian, uint32(16))
	binary.Write(&buf, binary.LittleEndian, uint16(1)) // PCM
	binary.Write(&buf, binary.LittleEndian, uint16(1)) // mono
	binary.Write(&buf, binary.LittleEndian, uint32(sampleRate))
	binary.Write(&buf, binary.LittleEndian, uint32(byteRate))
	binary.Write(&buf, binary.LittleEndian, uint16(bits/8)) // block align
	binary.Write(&buf, binary.LittleEndian, uint16(bits))
	buf.WriteString("data")
	binary.Write(&buf, binary.LittleEndian, dataSize)

	if dir := filepath.Dir(path); dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		return err
	}
	// The declared data chunk has to exist in the file: wav.Open clamps a
	// declared chunk to the bytes the file really holds, so a header with no
	// samples behind it reads as zero frames. Extend sparsely rather than
	// writing the silence: the fixture declares audio, so the file must hold it.
	return os.Truncate(path, int64(buf.Len())+int64(dataSize))
}
