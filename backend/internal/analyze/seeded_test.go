package analyze

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"github.com/Subject412/dubarr/backend/internal/sync"
)

// seedScriptEngine is a canned engine that also records every job it was handed
// and can stamp the seeded-provenance flag on its answers, so the pipeline's
// copy of that flag is observable without a real correlation.
type seedScriptEngine struct {
	offsets   []float64
	fallbacks []bool
	calls     []sync.Job
}

func (e *seedScriptEngine) Run(_ context.Context, job sync.Job) (sync.Result, error) {
	e.calls = append(e.calls, job)
	i := len(e.calls) - 1
	if i >= len(e.offsets) {
		return sync.Result{}, fmt.Errorf("seed script: unexpected extra job")
	}
	result := echoResult(job, e.offsets[i], 0.9)
	if i < len(e.fallbacks) {
		result.SeedFallback = e.fallbacks[i]
	}
	return result, nil
}

// TestSeedReachesTheEngineAndTheReport proves the three-field hint travels from
// Config into every sync.Job and back out in Report.Seed.
func TestSeedReachesTheEngineAndTheReport(t *testing.T) {
	eng := &seedScriptEngine{offsets: []float64{1200, 1210, 1195, 1205, 1198, 1202}}
	cfg := DefaultConfig()
	cfg.Seed = &SeedInfo{OffsetMS: 1180, FilmTimeMS: 90000, BandMS: 2000}

	rep, err := Analyze(context.Background(), eng, cfg, request(t.TempDir()))
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if len(eng.calls) != 6 {
		t.Fatalf("engine calls = %d, want 6", len(eng.calls))
	}
	for i, job := range eng.calls {
		if job.Seed == nil {
			t.Fatalf("checkpoint %d job seed = nil, want the configured seed", i)
		}
		if job.Seed.OffsetMS != 1180 || job.Seed.BandMS != 2000 {
			t.Fatalf("checkpoint %d job seed = %+v, want offset 1180 band 2000", i, job.Seed)
		}
	}
	if rep.Seed == nil {
		t.Fatal("report seed = nil, want the configured seed")
	}
	if want := (SeedInfo{OffsetMS: 1180, FilmTimeMS: 90000, BandMS: 2000}); *rep.Seed != want {
		t.Fatalf("report seed = %+v, want %+v", *rep.Seed, want)
	}
}

// TestSeedDefaultBandIsApplied pins that a caller may omit the band and that the
// report records the band the run actually used.
func TestSeedDefaultBandIsApplied(t *testing.T) {
	eng := &seedScriptEngine{offsets: []float64{1200, 1210, 1195, 1205, 1198, 1202}}
	cfg := DefaultConfig()
	cfg.Seed = &SeedInfo{OffsetMS: 1180, FilmTimeMS: 90000}

	rep, err := Analyze(context.Background(), eng, cfg, request(t.TempDir()))
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if rep.Seed == nil || rep.Seed.BandMS != DefaultSeedBandMS {
		t.Fatalf("report seed = %+v, want band_ms %d", rep.Seed, DefaultSeedBandMS)
	}
	for i, job := range eng.calls {
		if job.Seed == nil || job.Seed.BandMS != DefaultSeedBandMS {
			t.Fatalf("checkpoint %d job seed = %+v, want band_ms %d", i, job.Seed, DefaultSeedBandMS)
		}
	}
}

// TestPipelineCopiesTheWinningSeedFallback proves the flag the engine reported
// for the winning technique reaches both the attempt and the checkpoint; the
// report only records what the engine measured.
func TestPipelineCopiesTheWinningSeedFallback(t *testing.T) {
	eng := &seedScriptEngine{
		offsets:   []float64{1200, 1210, 1195, 1205, 1198, 1202},
		fallbacks: []bool{false, true, false, true, false, true},
	}
	cfg := DefaultConfig()
	cfg.Seed = &SeedInfo{OffsetMS: 1180, FilmTimeMS: 90000, BandMS: 2000}

	rep, err := Analyze(context.Background(), eng, cfg, request(t.TempDir()))
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	for i, want := range eng.fallbacks {
		if got := rep.Checkpoints[i].SeedFallback; got != want {
			t.Fatalf("checkpoint %d seed_fallback = %v, want %v", i, got, want)
		}
		if len(rep.Checkpoints[i].Attempts) == 0 {
			t.Fatalf("checkpoint %d has no attempts", i)
		}
		if got := rep.Checkpoints[i].Attempts[0].SeedFallback; got != want {
			t.Fatalf("checkpoint %d attempt seed_fallback = %v, want %v", i, got, want)
		}
	}
}

// TestUnseededAnalysisIsUnchanged is the no-behaviour-change guard: the same
// engine answers give the same offsets, qualities, z, drift and verdict with or
// without a seed. Only the provenance fields differ.
func TestUnseededAnalysisIsUnchanged(t *testing.T) {
	offsets := []float64{1200, 1210, 1195, 1205, 1198, 1202}
	plain := &seedScriptEngine{offsets: offsets}
	seeded := &seedScriptEngine{offsets: offsets}

	plainReport, err := Analyze(context.Background(), plain, DefaultConfig(), request(t.TempDir()))
	if err != nil {
		t.Fatalf("plain Analyze: %v", err)
	}
	cfg := DefaultConfig()
	cfg.Seed = &SeedInfo{OffsetMS: 1180, FilmTimeMS: 90000, BandMS: 2000}
	seededReport, err := Analyze(context.Background(), seeded, cfg, request(t.TempDir()))
	if err != nil {
		t.Fatalf("seeded Analyze: %v", err)
	}

	if plainReport.Seed != nil {
		t.Fatalf("plain report seed = %+v, want nil", plainReport.Seed)
	}
	if !reflect.DeepEqual(plainReport.OffsetsMS, seededReport.OffsetsMS) ||
		!reflect.DeepEqual(plainReport.Qualities, seededReport.Qualities) ||
		!reflect.DeepEqual(plainReport.MatchZ, seededReport.MatchZ) {
		t.Fatalf("seeded answers differ: offsets %v/%v, qualities %v/%v, z %v/%v",
			plainReport.OffsetsMS, seededReport.OffsetsMS,
			plainReport.Qualities, seededReport.Qualities,
			plainReport.MatchZ, seededReport.MatchZ)
	}
	if plainReport.Verdict != seededReport.Verdict ||
		plainReport.Classification != seededReport.Classification ||
		plainReport.MaxDriftMS != seededReport.MaxDriftMS {
		t.Fatalf("verdict/classification/drift = %q/%q/%v with seed, %q/%q/%v without",
			seededReport.Verdict, seededReport.Classification, seededReport.MaxDriftMS,
			plainReport.Verdict, plainReport.Classification, plainReport.MaxDriftMS)
	}
}
