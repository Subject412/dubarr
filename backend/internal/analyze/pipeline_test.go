package analyze

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/Subject412/dubarr/backend/internal/dsp/correlate"
	"github.com/Subject412/dubarr/backend/internal/dsp/fixtures"
	"github.com/Subject412/dubarr/backend/internal/dsp/mfcc"
	"github.com/Subject412/dubarr/backend/internal/dsp/wav"
	"github.com/Subject412/dubarr/backend/internal/reflang"
	"github.com/Subject412/dubarr/backend/internal/sync"
)

// pipelineConfig is the settled policy with one worker, so a scripted engine's
// call order is the checkpoint order and every routing assertion below is
// about the strategy rather than about the scheduler.
func pipelineConfig() Config {
	cfg := DefaultConfig()
	cfg.ParallelCheckpoints = 1
	return cfg
}

// enginesFor keys one scripted engine under waveform, the only matcher a
// release before #83 had. It is how the existing engine-only tests reach the
// pipeline's engines map.
func enginesFor(e Engine) map[TechniqueID]Engine {
	return map[TechniqueID]Engine{TechniqueWaveform: e}
}

// secondOpinion is [waveform on every checkpoint, then the given technique] with
// the shipped thresholds — the shape #82 exists to make possible.
func secondOpinion(id TechniqueID, when When) Strategy {
	return strategyOf(PresetCustom,
		alwaysEntry(TechniqueWaveform, WhenAlways),
		alwaysEntry(id, when),
	)
}

// stripAdditive removes the fields #82 adds to a report — strategy, notes, the
// winning technique and the attempts — so what is left can be compared with the
// 0.4.0 shape byte for byte.
func stripAdditive(t *testing.T, raw []byte) map[string]json.RawMessage {
	t.Helper()
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("decode report: %v (%s)", err, raw)
	}
	delete(doc, "strategy")
	delete(doc, "notes")
	var checkpoints []map[string]json.RawMessage
	if err := json.Unmarshal(doc["checkpoints"], &checkpoints); err != nil {
		t.Fatalf("decode checkpoints: %v (%s)", err, doc["checkpoints"])
	}
	for _, cp := range checkpoints {
		delete(cp, "technique")
		delete(cp, "attempts")
	}
	blob, err := json.Marshal(checkpoints)
	if err != nil {
		t.Fatalf("re-encode checkpoints: %v", err)
	}
	doc["checkpoints"] = blob
	return doc
}

// TestPipelineDefaultStrategyIsOutputNeutral is the merge gate for the slice.
//
// The same synthetic pair runs twice: once through the legacy balanced
// baseline (the engines map, one waveform entry, one always step) and once
// through the 0.4.0 path, reconstructed here by driving the engine loop
// directly with a single engine and no routing at all. Every value the old
// report published must be equal element for element, and the pinned literals
// below must not move: this is the D4 promise that 0.5.0 changes nothing until
// the operator adds a technique.
//
// The legacy half is deliberately independent of the production helpers. The
// plan and the engine jobs are built here from the pinned literals, not by
// calling runJob (or anything that wraps it): a comparison that asked the code
// under test what to compare against would pass while runJob shifted a slice
// start or dropped window_sec.
func TestPipelineDefaultStrategyIsOutputNeutral(t *testing.T) {
	// Pinned pre-change values: the scripted answers, and what 0.4.0 made of
	// them. A change to any of these is a behaviour change, not a refactor.
	wantOffsets := []float64{1200, 1210, 1195, 1205, 1198, 1202}
	wantQualities := []float64{0.91, 0.92, 0.90, 0.93, 0.94, 0.95}
	const wantMaxDriftMS = 15.0

	// The pinned plan: the six windows the settled policy measures on a 600 s
	// pair — 10%, 25%, 40%, 55%, 70%, 85%, each 190 s wide (max_offset_sec 180
	// + CheckWindowMarginSec 10), centred and clamped into the duration. All
	// six land on a whole 8 kHz sample, so the snapped plan prints them
	// verbatim.
	wantSlices := []float64{0, 55, 145, 235, 325, 410}
	const wantSliceLen = 190.0

	req := request(t.TempDir())

	// (a) the legacy balanced baseline, through the engines map: no positional
	// engine at all, so the map is the only way a technique can run.
	cfg := pipelineConfig()
	cfg.Strategy = DefaultStrategy()
	cfg.Engines = enginesFor(&scriptedEngine{offsets: wantOffsets, qualities: wantQualities})
	got, err := Analyze(context.Background(), nil, cfg, req)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}

	if !reflect.DeepEqual(got.OffsetsMS, wantOffsets) {
		t.Fatalf("offsets_ms = %v, want the pinned 0.4.0 values %v", got.OffsetsMS, wantOffsets)
	}
	if !reflect.DeepEqual(got.Qualities, wantQualities) {
		t.Fatalf("qualities = %v, want the pinned 0.4.0 values %v", got.Qualities, wantQualities)
	}
	if got.Verdict != VerdictOK || got.Classification != ClassificationStable {
		t.Fatalf("verdict/classification = %q/%q, want ok/stable", got.Verdict, got.Classification)
	}
	if got.MaxDriftMS != wantMaxDriftMS {
		t.Fatalf("max_drift_ms = %v, want %v", got.MaxDriftMS, wantMaxDriftMS)
	}
	if got.PrecisionMS != 0 {
		t.Fatalf("precision_ms = %v, want 0: the scripted engine reports none", got.PrecisionMS)
	}
	if !reflect.DeepEqual(got.MatchZ, []float64{0, 0, 0, 0, 0, 0}) {
		t.Fatalf("match_z = %v, want no z recorded", got.MatchZ)
	}
	if !reflect.DeepEqual(got.Strategy, DefaultStrategy()) {
		t.Fatalf("report strategy = %+v, want the shipped default", got.Strategy)
	}
	if len(got.Notes) != 0 {
		t.Fatalf("report notes = %v, want none: nothing was skipped", got.Notes)
	}
	for i, cp := range got.Checkpoints {
		if cp.Technique != string(TechniqueWaveform) {
			t.Fatalf("checkpoint %d technique = %q, want %q", i, cp.Technique, TechniqueWaveform)
		}
		if len(cp.Attempts) != 1 || !cp.Attempts[0].Accepted {
			t.Fatalf("checkpoint %d attempts = %+v, want one accepted waveform attempt", i, cp.Attempts)
		}
	}

	// (b) the 0.4.0 path: one engine, no strategy, no routing. The loop below is
	// the body Analyze ran before #82, with its inputs spelled out here.
	legacyCfg := pipelineConfig()
	plan := planForPipeline(t, legacyCfg, req.DurationSec)
	if len(plan) != len(wantSlices) {
		t.Fatalf("plan length = %d, want %d", len(plan), len(wantSlices))
	}
	for i, w := range plan {
		if w.FilmStartSec != wantSlices[i] || w.LenSec != wantSliceLen {
			t.Fatalf("plan[%d] = start %v len %v, want start %v len %v",
				i, w.FilmStartSec, w.LenSec, wantSlices[i], wantSliceLen)
		}
	}
	eng := &scriptedEngine{offsets: wantOffsets, qualities: wantQualities}
	legacyOffsets := make([]float64, len(plan))
	legacyQualities := make([]float64, len(plan))
	legacyMatchZ := make([]float64, len(plan))
	legacyPoints := make([]Checkpoint, len(plan))
	for i, w := range plan {
		// 0.4.0's job: the request's two staged files, the window's film start,
		// the planned length, and window_sec set to the analysed slice length so
		// the engine searches the whole offset bound rather than the checkpoint
		// window. None of these come from runJob.
		length := wantSliceLen
		job := sync.Job{
			TargetPath:    req.TargetPath,
			DonorPath:     req.DonorPath,
			SliceStartSec: wantSlices[i],
			SliceLenSec:   wantSliceLen,
			WindowSec:     &length,
		}
		res, err := eng.Run(context.Background(), job)
		if err != nil {
			t.Fatalf("legacy checkpoint %d: %v", i, err)
		}
		legacyOffsets[i] = res.OffsetMS
		legacyQualities[i] = res.CorrelationQuality
		legacyMatchZ[i] = res.MatchZ
		legacyPoints[i] = Checkpoint{
			PositionPct:   w.PositionPct,
			SliceStartSec: wantSlices[i],
			SliceLenSec:   wantSliceLen,
			OffsetMS:      res.OffsetMS,
			Quality:       res.CorrelationQuality,
			OffsetSubMS:   res.OffsetSubMS,
			MatchZ:        res.MatchZ,
			PrecisionMS:   res.PrecisionMS,
		}
	}
	fit := FitTimeline(plan, legacyOffsets, legacyQualities, legacyMatchZ, DefaultThresholds)
	verdict, classification, drift := classify(legacyOffsets, legacyQualities, legacyMatchZ, nil,
		float64(legacyCfg.MaxOffsetSec)*1000, DefaultThresholds)
	targets, vault, policy, original := sameLangRefs()
	resolved := reflang.Resolve(targets, vault, policy, original)
	legacy := Report{
		Verdict:        verdict,
		OffsetsMS:      legacyOffsets,
		Qualities:      legacyQualities,
		MaxDriftMS:     drift,
		Classification: classification,
		Checkpoints:    legacyPoints,
		SyncMethod:     resolved.Pairs[0].Method,
		Reason:         resolved.Pairs[0].Reason,
		MatchZ:         legacyMatchZ,
		Thresholds:     DefaultThresholds,
		Fit:            &fit,
	}

	gotRaw, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("marshal report: %v", err)
	}
	legacyRaw, err := json.Marshal(legacy)
	if err != nil {
		t.Fatalf("marshal legacy report: %v", err)
	}
	if gotDoc, wantDoc := stripAdditive(t, gotRaw), stripAdditive(t, legacyRaw); !reflect.DeepEqual(gotDoc, wantDoc) {
		t.Fatalf("the legacy balanced baseline's report differs from the 0.4.0 path beyond the additive fields:\n got %s\nwant %s",
			gotRaw, legacyRaw)
	}
}

// planForPipeline rebuilds the window plan the analysis will use.
func planForPipeline(t *testing.T, cfg Config, durationSec float64) []Window {
	t.Helper()
	timing := Timing{
		Target: SourceTiming{DurationSec: durationSec, OriginKnown: true},
		Donor:  SourceTiming{DurationSec: durationSec, OriginKnown: true},
	}
	plan, err := PlanWindows(timing, cfg.CheckpointPositionsPct, searchWindowSec(cfg))
	if err != nil {
		t.Fatalf("PlanWindows: %v", err)
	}
	return plan
}

// TestPipelineFallsBackOnOneCheckpointOnly is D4's per-checkpoint promise: the
// second technique runs only where the first was weak, and that one checkpoint
// answers from the fallback while every other checkpoint keeps the first
// answer.
func TestPipelineFallsBackOnOneCheckpointOnly(t *testing.T) {
	wf := &scriptedEngine{
		offsets:   []float64{1200, 1200, 1195, 1200, 1200, 1200},
		qualities: []float64{0.9, 0.9, 0.05, 0.9, 0.9, 0.9},
	}
	second := &scriptedEngine{offsets: []float64{1300}, qualities: []float64{0.8}}

	cfg := pipelineConfig()
	cfg.Strategy = secondOpinion(TechniqueMFCC, WhenBelowConfidence)
	cfg.Engines = map[TechniqueID]Engine{TechniqueWaveform: wf, TechniqueMFCC: second}

	rep, err := Analyze(context.Background(), nil, cfg, request(t.TempDir()))
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}

	weak := rep.Checkpoints[2]
	if len(weak.Attempts) != 2 {
		t.Fatalf("checkpoint 2 attempts = %+v, want two (waveform, then the second opinion)", weak.Attempts)
	}
	if weak.Attempts[0].Technique != string(TechniqueWaveform) || weak.Attempts[0].Accepted {
		t.Fatalf("checkpoint 2 first attempt = %+v, want the refused waveform answer", weak.Attempts[0])
	}
	if weak.Attempts[1].Technique != string(TechniqueMFCC) || !weak.Attempts[1].Accepted {
		t.Fatalf("checkpoint 2 second attempt = %+v, want the accepted fallback", weak.Attempts[1])
	}
	if weak.Technique != string(TechniqueMFCC) || weak.OffsetMS != 1300 {
		t.Fatalf("checkpoint 2 = %q/%v, want mfcc/1300", weak.Technique, weak.OffsetMS)
	}

	for i, cp := range rep.Checkpoints {
		if i == 2 {
			continue
		}
		if len(cp.Attempts) != 1 {
			t.Fatalf("checkpoint %d attempts = %+v, want only the waveform answer", i, cp.Attempts)
		}
		if cp.Technique != string(TechniqueWaveform) || cp.OffsetMS != 1200 {
			t.Fatalf("checkpoint %d = %q/%v, want waveform/1200", i, cp.Technique, cp.OffsetMS)
		}
	}

	// The first technique runs on every checkpoint by definition; the second
	// opinion runs exactly where it was needed.
	if len(wf.calls) != 6 {
		t.Fatalf("waveform ran %d times, want 6", len(wf.calls))
	}
	if len(second.calls) != 1 {
		t.Fatalf("the fallback ran %d times, want 1", len(second.calls))
	}
}

// TestPipelineBelowConfidenceIsSkippedWhenConfident: a second opinion costs a
// second decode and correlation, so it must not run where the first answer was
// already confident.
func TestPipelineBelowConfidenceIsSkippedWhenConfident(t *testing.T) {
	wf := &scriptedEngine{offsets: []float64{1200, 1200, 1200, 1200, 1200, 1200}, qualities: []float64{0.9, 0.9, 0.9, 0.9, 0.9, 0.9}}
	// An engine with no scripted answers: if it is called at all the scripted
	// engine itself fails the test with "unexpected extra job".
	second := &scriptedEngine{}

	cfg := pipelineConfig()
	cfg.Strategy = secondOpinion(TechniqueMFCC, WhenBelowConfidence)
	cfg.Engines = map[TechniqueID]Engine{TechniqueWaveform: wf, TechniqueMFCC: second}

	rep, err := Analyze(context.Background(), nil, cfg, request(t.TempDir()))
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if len(second.calls) != 0 {
		t.Fatalf("the second opinion ran %d times over confident checkpoints, want 0", len(second.calls))
	}
	for i, cp := range rep.Checkpoints {
		if len(cp.Attempts) != 1 {
			t.Fatalf("checkpoint %d attempts = %+v, want only the waveform answer", i, cp.Attempts)
		}
	}
}

// TestPipelineAboveDriftRunsOnOutliersOnly: `above_drift` is evaluated in the
// second phase, where the fitted line exists, so it must run on exactly the
// checkpoints that break the trend — and the re-fit must show the trend it
// repaired.
func TestPipelineAboveDriftRunsOnOutliersOnly(t *testing.T) {
	// Five flat checkpoints and one 2 s spike at index 2: over four times the
	// stable band (160 ms), so it is the one point over the threshold.
	wf := &scriptedEngine{
		offsets:   []float64{1200, 1200, 3200, 1200, 1200, 1200},
		qualities: []float64{0.9, 0.9, 0.9, 0.9, 0.9, 0.9},
	}
	// The repair answers 1190 with a healthier peak, so it wins on quality and
	// the checkpoint rejoins the trend.
	repair := &scriptedEngine{offsets: []float64{1190}, qualities: []float64{0.95}}

	cfg := pipelineConfig()
	cfg.Strategy = secondOpinion(TechniqueMFCC, WhenAboveDrift)
	cfg.Engines = map[TechniqueID]Engine{TechniqueWaveform: wf, TechniqueMFCC: repair}

	before := FitTimeline(planForPipeline(t, cfg, 600), []float64{1200, 1200, 3200, 1200, 1200, 1200},
		[]float64{0.9, 0.9, 0.9, 0.9, 0.9, 0.9}, nil, DefaultThresholds)

	rep, err := Analyze(context.Background(), nil, cfg, request(t.TempDir()))
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}

	if len(repair.calls) != 1 {
		t.Fatalf("the above_drift step ran %d times, want 1 (on the single outlier)", len(repair.calls))
	}
	if got, want := repair.calls[0].SliceStartSec, rep.Checkpoints[2].SliceStartSec; got != want {
		t.Fatalf("the above_drift step ran on the window at %v, want the outlier at %v", got, want)
	}
	spike := rep.Checkpoints[2]
	if spike.Technique != string(TechniqueMFCC) || spike.OffsetMS != 1190 {
		t.Fatalf("the outlier = %q/%v, want mfcc/1190", spike.Technique, spike.OffsetMS)
	}
	if len(spike.Attempts) != 2 {
		t.Fatalf("the outlier attempts = %+v, want the phase-1 answer and the repair", spike.Attempts)
	}
	if spike.Attempts[0].Accepted || !spike.Attempts[1].Accepted {
		t.Fatalf("attempts = %+v, want the replaced answer cleared and the repair accepted", spike.Attempts)
	}
	if rep.OffsetsMS[2] != 1190 {
		t.Fatalf("offsets_ms[2] = %v, want 1190", rep.OffsetsMS[2])
	}
	if rep.Fit == nil {
		t.Fatal("report.fit = nil, want the trend")
	}
	if rep.Fit.MaxResidualMS >= DefaultThresholds.AboveDriftResidualMS {
		t.Fatalf("fit.max_residual_ms = %v, want below %v after the repair (was %v)",
			rep.Fit.MaxResidualMS, DefaultThresholds.AboveDriftResidualMS, before.MaxResidualMS)
	}
	if rep.Fit.MaxResidualMS >= before.MaxResidualMS {
		t.Fatalf("the re-fit's max residual = %v, want it to shrink from %v",
			rep.Fit.MaxResidualMS, before.MaxResidualMS)
	}
	if rep.Verdict != VerdictOK {
		t.Fatalf("verdict = %q, want ok once the outlier is repaired", rep.Verdict)
	}
}

// TestPipelineOnlyOneAttemptIsAccepted is the row's own invariant: a checkpoint
// states one answer, so its attempt list may carry at most one accepted attempt
// — and that attempt must be the one whose values the row reports.
//
// Phase 2 is where the two can diverge: an `above_drift` technique that clears
// its own gates but does not beat the incumbent is appended after the accepted
// phase-1 answer, and marking it accepted would make one row claim two answers.
func TestPipelineOnlyOneAttemptIsAccepted(t *testing.T) {
	// Five flat points and a 2 s spike at index 2, so the above_drift step runs
	// on exactly that checkpoint.
	cfgFor := func(repairedQuality float64) Config {
		cfg := pipelineConfig()
		cfg.Strategy = secondOpinion(TechniqueMFCC, WhenAboveDrift)
		cfg.Engines = map[TechniqueID]Engine{
			TechniqueWaveform: &scriptedEngine{
				offsets:   []float64{1200, 1200, 3200, 1200, 1200, 1200},
				qualities: []float64{0.9, 0.9, 0.9, 0.9, 0.9, 0.9},
			},
			// 0.10 is the second opinion's floor, so both candidates below clear
			// their own gates; only the first one beats the incumbent's 0.9.
			TechniqueMFCC: &scriptedEngine{offsets: []float64{1190}, qualities: []float64{repairedQuality}},
		}
		return cfg
	}

	for _, tc := range []struct {
		name          string
		repaired      float64
		wantTechnique string
		wantOffsetMS  float64
	}{
		{name: "the challenger wins", repaired: 0.95,
			wantTechnique: string(TechniqueMFCC), wantOffsetMS: 1190},
		{name: "the incumbent keeps the checkpoint", repaired: 0.70,
			wantTechnique: string(TechniqueWaveform), wantOffsetMS: 3200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rep, err := Analyze(context.Background(), nil, cfgFor(tc.repaired), request(t.TempDir()))
			if err != nil {
				t.Fatalf("Analyze: %v", err)
			}
			spike := rep.Checkpoints[2]
			if spike.Technique != tc.wantTechnique || spike.OffsetMS != tc.wantOffsetMS {
				t.Fatalf("the outlier = %q/%v, want %q/%v",
					spike.Technique, spike.OffsetMS, tc.wantTechnique, tc.wantOffsetMS)
			}
			if len(spike.Attempts) != 2 {
				t.Fatalf("the outlier attempts = %+v, want the phase-1 answer and the repair", spike.Attempts)
			}
			for i, cp := range rep.Checkpoints {
				accepted := 0
				var winner Attempt
				for _, attempt := range cp.Attempts {
					if attempt.Accepted {
						accepted++
						winner = attempt
					}
				}
				if accepted > 1 {
					t.Fatalf("checkpoint %d carries %d accepted attempts (%+v), want at most one",
						i, accepted, cp.Attempts)
				}
				if i != 2 {
					continue
				}
				if accepted != 1 {
					t.Fatalf("the outlier carries %d accepted attempts (%+v), want exactly one",
						accepted, cp.Attempts)
				}
				if winner.Technique != cp.Technique || winner.OffsetMS != cp.OffsetMS {
					t.Fatalf("the accepted attempt = %+v, want the row's own %q/%v",
						winner, cp.Technique, cp.OffsetMS)
				}
			}
		})
	}
}

// TestPipelineAllTechniquesFailIsTheLowestIndexError: when every technique on a
// checkpoint errors, the job fails with the lowest failing checkpoint, never
// with whichever goroutine lost the race — and a technique error never becomes
// a zero offset.
func TestPipelineAllTechniquesFailIsTheLowestIndexError(t *testing.T) {
	starts := checkpointStarts(DefaultConfig())
	const wantErr = "analyze: checkpoint 25%: checkpoint 25 exploded"

	for _, workers := range []int{1, 6} {
		cfg := parallelConfig(t, workers)
		cfg.Strategy = secondOpinion(TechniqueMFCC, WhenBelowConfidence)
		// Both techniques fail at checkpoints 1 and 3; checkpoint 3 fails
		// sooner, so returning the first error to arrive would name 40%.
		cfg.Engines = map[TechniqueID]Engine{
			TechniqueWaveform: &failingEngine{
				starts: starts,
				fail:   map[int]string{1: "checkpoint 25 exploded", 3: "checkpoint 40 exploded"},
				delay:  map[int]time.Duration{1: 8 * time.Millisecond, 3: time.Millisecond},
			},
			TechniqueMFCC: &failingEngine{
				starts: starts,
				fail:   map[int]string{1: "checkpoint 25 exploded", 3: "checkpoint 40 exploded"},
				delay:  map[int]time.Duration{1: 2 * time.Millisecond, 3: time.Millisecond},
			},
		}
		if _, err := Analyze(context.Background(), nil, cfg, request(t.TempDir())); err == nil {
			t.Fatalf("workers=%d: Analyze succeeded, want checkpoint 25%%", workers)
		} else if err.Error() != wantErr {
			t.Fatalf("workers=%d: error = %q, want %q", workers, err, wantErr)
		}
	}
}

// TestPipelineReportRecordsStrategy: a report is self-describing, because the
// strategy is what makes two reports comparable.
func TestPipelineReportRecordsStrategy(t *testing.T) {
	cfg := pipelineConfig()
	cfg.Strategy = strategyOf(PresetCustom,
		alwaysEntry(TechniqueWaveform, WhenAlways),
		Technique{ID: TechniqueMFCC, Enabled: true, When: WhenBelowConfidence, MinConfidence: 0.20, MinMatchZ: 8.0},
	)
	cfg.Engines = map[TechniqueID]Engine{
		TechniqueWaveform: &scriptedEngine{offsets: []float64{1200, 1200, 1200, 1200, 1200, 1200}},
		TechniqueMFCC:     &scriptedEngine{},
	}
	rep, err := Analyze(context.Background(), nil, cfg, request(t.TempDir()))
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if !reflect.DeepEqual(rep.Strategy, cfg.Strategy) {
		t.Fatalf("report.strategy = %+v, want the configured %+v", rep.Strategy, cfg.Strategy)
	}
	if rep.Strategy.Preset != PresetCustom {
		t.Fatalf("report.strategy.preset = %q, want %q", rep.Strategy.Preset, PresetCustom)
	}
	if len(rep.Strategy.Techniques) != 2 || rep.Strategy.Techniques[1].MinMatchZ != 8.0 {
		t.Fatalf("report.strategy.techniques = %+v, want both entries with their thresholds", rep.Strategy.Techniques)
	}
}

// TestPipelinePrecisionIsTheCoarsestSelected: a report whose answers are half
// sample-accurate and half hop-quantised must not advertise the better number.
func TestPipelinePrecisionIsTheCoarsestSelected(t *testing.T) {
	wf := &scriptedEngine{
		offsets:    []float64{1200, 1200, 1195, 1200, 1200, 1200},
		qualities:  []float64{0.9, 0.9, 0.05, 0.9, 0.9, 0.9},
		precisions: []float64{0.125, 0.125, 0.125, 0.125, 0.125, 0.125},
	}
	coarse := &scriptedEngine{offsets: []float64{1300}, qualities: []float64{0.8}, precisions: []float64{10}}

	cfg := pipelineConfig()
	cfg.Strategy = secondOpinion(TechniqueMFCC, WhenBelowConfidence)
	cfg.Engines = map[TechniqueID]Engine{TechniqueWaveform: wf, TechniqueMFCC: coarse}

	rep, err := Analyze(context.Background(), nil, cfg, request(t.TempDir()))
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if rep.PrecisionMS != 10 {
		t.Fatalf("report.precision_ms = %v, want 10 (the coarsest selected answer)", rep.PrecisionMS)
	}
	if rep.Checkpoints[2].PrecisionMS != 10 {
		t.Fatalf("checkpoint 2 precision_ms = %v, want its own 10", rep.Checkpoints[2].PrecisionMS)
	}
	if rep.Checkpoints[0].PrecisionMS != 0.125 {
		t.Fatalf("checkpoint 0 precision_ms = %v, want the waveform's 0.125", rep.Checkpoints[0].PrecisionMS)
	}
}

// TestPipelineSkipsATechniqueWithNoEngine: a configured technique this build
// cannot run (mfcc before slice 04 registers its engine) is skipped with a
// report note — a settings row must never fail every job.
func TestPipelineSkipsATechniqueWithNoEngine(t *testing.T) {
	cfg := pipelineConfig()
	cfg.Strategy = secondOpinion(TechniqueMFCC, WhenBelowConfidence)
	cfg.Engines = enginesFor(&scriptedEngine{
		offsets:   []float64{1200, 1200, 1200, 1200, 1200, 1200},
		qualities: []float64{0.9, 0.9, 0.9, 0.9, 0.9, 0.9},
	})

	rep, err := Analyze(context.Background(), nil, cfg, request(t.TempDir()))
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if len(rep.Notes) != 1 || rep.Notes[0] != `technique "mfcc" skipped: no engine registered` {
		t.Fatalf("report notes = %v, want one note naming the skipped technique", rep.Notes)
	}
	for i, cp := range rep.Checkpoints {
		if len(cp.Attempts) != 1 || cp.Attempts[0].Technique != string(TechniqueWaveform) {
			t.Fatalf("checkpoint %d attempts = %+v, want only the waveform answer", i, cp.Attempts)
		}
	}
	if rep.Verdict != VerdictOK {
		t.Fatalf("verdict = %q, want ok: a skipped technique changes nothing", rep.Verdict)
	}
}

// The media this test replays: the 10 s, 8 kHz excerpts under
// internal/dsp/testdata/wav that the correlate goldens record and that
// TestMFCCAgreesWithWaveformOnCommittedExcerpts (package mfcc) re-judges. Those
// WAVs are developer-local copyrighted film audio and are not committed, so the
// test skips when the directory is absent; the mfcc fixture's own WAVs are
// gitignored too, so real audio has to come from here.
//
// excerptMono stays fatal on a missing file: a present excerpt directory with
// one file gone is a broken checkout (a partial restore), not a reason to skip,
// and masking it would hide exactly the fixture corruption this test catches.
const (
	excerptTarget = "shrek-cp40-target.wav"
	excerptDonor  = "shrek-cp40-donor.wav"
	excerptRate   = 8000
	excerptLenSec = 10.0
)

// excerptMono reads one developer-local excerpt whole. It is deliberately
// fatal, never a skip: the directory guard already ran.
func excerptMono(t *testing.T, name string) []float32 {
	t.Helper()
	path := filepath.Join("..", "dsp", "testdata", "wav", name)
	reader, err := wav.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer reader.Close()
	if got := reader.SampleRate(); got != excerptRate {
		t.Fatalf("%s: sample rate %d Hz, want %d", path, got, excerptRate)
	}
	mono, err := reader.ReadMono(0, reader.Frames())
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return mono
}

// unrelatedNoise builds a deterministic white-noise slice of the given length —
// the "no match" side of the pair. The generator is a 64-bit LCG rather than the
// standard library's, so no fixture depends on a generator that may change.
func unrelatedNoise(seed uint64, samples int) []float32 {
	state := seed | 1
	out := make([]float32, samples)
	for i := range out {
		state = state*6364136223846793005 + 1442695040888963407
		out[i] = float32((float64(state>>40)/8388608.0 - 1.0) * 0.1)
	}
	return out
}

// mfccOn runs the real mel-cepstral matcher on a slice pair. The numbers are not
// scripted anywhere: the scale the z lives on is the whole subject of the test.
func mfccOn(t *testing.T, target, donor []float32) correlate.Analysis {
	t.Helper()
	got, err := mfcc.Analyze(context.Background(), target, donor, excerptRate, excerptLenSec, nil)
	if err != nil {
		t.Fatalf("mfcc.Analyze: %v", err)
	}
	return got
}

// seamResult maps one matcher's answer onto the engine seam's result, the way
// the engine registered for that technique does.
func seamResult(a correlate.Analysis, rate uint32) sync.Result {
	ms := 1000 / float64(rate)
	return sync.Result{
		OffsetMS:           float64(a.OffsetSamples) * ms,
		OffsetSubMS:        a.OffsetSubSamples * ms,
		CorrelationQuality: float64(a.Quality),
		MatchZ:             float64(a.MatchZ),
		PrecisionMS:        a.PrecisionMS,
	}
}

// shippedMaximumAccuracy is settings.PresetTechniques(analyze.PresetMaximumAccuracy)
// spelled out. This package cannot import settings — settings imports analyze —
// so the list is repeated here; settings' TestPresetTechniques pins the same
// values, which is what keeps the two in step.
func shippedMaximumAccuracy() Strategy {
	return strategyOf(PresetMaximumAccuracy,
		Technique{ID: TechniqueWaveform, Enabled: true, When: WhenAlways,
			MinConfidence: LowQualityThreshold, MinMatchZ: DefaultThresholds.MatchZMaybe, ZGate: true},
		// Judged on quality alone: the mel-cepstral matcher's z is a diagnostic
		// on a different curve, so the shipped step carries no σ band for it.
		Technique{ID: TechniqueMFCC, Enabled: true, When: WhenBelowConfidence,
			MinConfidence: 0.15, MinMatchZ: 0, ZGate: false},
	)
}

// TestMFCCIsGatedByQualityNotZ replaces
// TestMFCCMatchZUsesTheSameScaleAsWaveform, which was empirically false on real
// material: a correct mel-cepstral answer scores z 5.3 while the waveform matcher
// scores 21-28 on the same pair, because this matcher scores a few thousand
// heavily overlapping hop lags where the sample correlator scores ~8·10⁴
// near-independent ones. A shared 5/10 σ band therefore refuses the very answers
// MFCC exists for, so the shipped maximum_accuracy step judges its mfcc entry on
// quality and records the z it saw.
func TestMFCCIsGatedByQualityNotZ(t *testing.T) {
	const oldBand = 8.0 // the min_match_z the shipped step used to carry

	if err := fixtures.RequireExcerptDir(filepath.Join("..", "dsp", "testdata")); err != nil {
		if !errors.Is(err, fixtures.ErrExcerptsAbsent) {
			t.Fatalf("excerpt fixtures: %v", err)
		}
		t.Skip(err)
	}

	mfccStep := shippedMaximumAccuracy().Techniques[1]
	if mfccStep.ZGate || mfccStep.MinMatchZ != 0 {
		t.Fatalf("the shipped mfcc step = %+v, want it judged on quality alone", mfccStep)
	}

	target := excerptMono(t, excerptTarget)
	donor := excerptMono(t, excerptDonor)
	clean := seamResult(mfccOn(t, target, donor), excerptRate)
	noise := seamResult(mfccOn(t, target, unrelatedNoise(0x5eed, len(target))), excerptRate)

	// A correct answer on the local excerpt: quality clears the step's floor and
	// the z sits well under the band the step used to carry.
	if clean.CorrelationQuality < mfccStep.MinConfidence {
		t.Fatalf("the correct excerpt scored quality %v, want >= %v: the pair stopped being a match",
			clean.CorrelationQuality, mfccStep.MinConfidence)
	}
	if clean.MatchZ == 0 || clean.MatchZ >= oldBand {
		t.Fatalf("the correct excerpt scored z %v, want a recorded value under %v: this test exists because the band refuses it",
			clean.MatchZ, oldBand)
	}
	if !accepts(mfccStep, clean) {
		t.Fatalf("the shipped maximum_accuracy step refused a correct answer (quality %v, z %v)",
			clean.CorrelationQuality, clean.MatchZ)
	}
	// The same entry with the z gate on — the shape the step had before the
	// ruling — refuses it. That is the defect, stated as an assertion.
	gated := mfccStep
	gated.ZGate = true
	gated.MinMatchZ = oldBand
	if accepts(gated, clean) {
		t.Fatalf("a %vσ z-gated entry accepted the correct answer (z %v): if the band no longer refuses it, this test's premise is gone",
			oldBand, clean.MatchZ)
	}

	// An unrelated pair is refused, and it is MinConfidence that refuses it: the
	// z gate is off, so nothing else is consulted.
	if noise.CorrelationQuality >= mfccStep.MinConfidence {
		t.Fatalf("the unrelated-noise pair scored quality %v, want under %v: pick a pair that really is unrelated instead of lowering the floor",
			noise.CorrelationQuality, mfccStep.MinConfidence)
	}
	if accepts(mfccStep, noise) {
		t.Fatalf("the unrelated-noise pair was accepted (quality %v, z %v), want it refused on confidence",
			noise.CorrelationQuality, noise.MatchZ)
	}

	// Through the pipeline: the waveform answer is weak (which is what makes a
	// second opinion run at all), the mfcc step answers with the measured values,
	// and the attempt records the z without being gated by it.
	cfgFor := func(second *scriptedEngine) Config {
		cfg := pipelineConfig()
		cfg.Strategy = shippedMaximumAccuracy()
		cfg.Engines = map[TechniqueID]Engine{
			TechniqueWaveform: &scriptedEngine{offsets: []float64{0}, qualities: []float64{0.05}},
			TechniqueMFCC:     second,
		}
		return cfg
	}
	window := Window{PositionPct: 25, LenSec: excerptLenSec}
	slicer := &recordingSlicer{target: excerptTarget, donor: excerptDonor}

	scripted := func(r sync.Result) *scriptedEngine {
		return &scriptedEngine{
			offsets:    []float64{r.OffsetMS},
			qualities:  []float64{r.CorrelationQuality},
			matchZ:     []float64{r.MatchZ},
			precisions: []float64{r.PrecisionMS},
		}
	}

	cp, err := evaluateCheckpoint(context.Background(), cfgFor(scripted(clean)), slicer, window)
	if err != nil {
		t.Fatalf("evaluateCheckpoint: %v", err)
	}
	if len(cp.Attempts) != 2 {
		t.Fatalf("attempts = %+v, want the waveform answer and the mfcc second opinion", cp.Attempts)
	}
	if cp.Attempts[0].Technique != string(TechniqueWaveform) || cp.Attempts[0].Accepted {
		t.Fatalf("first attempt = %+v, want the refused waveform answer", cp.Attempts[0])
	}
	second := cp.Attempts[1]
	if second.Technique != string(TechniqueMFCC) || !second.Accepted {
		t.Fatalf("the mfcc attempt = %+v, want an accepted answer: quality %v clears %v and the σ gate is off",
			second, clean.CorrelationQuality, mfccStep.MinConfidence)
	}
	if second.MatchZ == 0 || second.MatchZ != clean.MatchZ {
		t.Fatalf("attempt match_z = %v, want the %v the matcher reported: z is recorded as a diagnostic",
			second.MatchZ, clean.MatchZ)
	}
	if cp.Technique != string(TechniqueMFCC) {
		t.Fatalf("checkpoint technique = %q, want %q", cp.Technique, TechniqueMFCC)
	}
	if math.Abs(cp.OffsetMS-clean.OffsetMS) > 10 {
		t.Fatalf("checkpoint offset = %v ms, want %v ms ± 10 (the hop)", cp.OffsetMS, clean.OffsetMS)
	}

	// The same pipeline on the unrelated pair: no answer is accepted, and the z
	// is still there to read.
	cp, err = evaluateCheckpoint(context.Background(), cfgFor(scripted(noise)), slicer, window)
	if err != nil {
		t.Fatalf("evaluateCheckpoint (noise): %v", err)
	}
	if len(cp.Attempts) != 2 {
		t.Fatalf("attempts = %+v, want both techniques attempted on the noise pair", cp.Attempts)
	}
	if cp.Attempts[1].Accepted {
		t.Fatalf("the noise attempt = %+v, want it refused on confidence", cp.Attempts[1])
	}
	if cp.Attempts[1].MatchZ != noise.MatchZ {
		t.Fatalf("noise attempt match_z = %v, want the recorded %v", cp.Attempts[1].MatchZ, noise.MatchZ)
	}
}
