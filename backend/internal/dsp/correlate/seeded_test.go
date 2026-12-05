package correlate

import (
	"context"
	"testing"
)

// twoPeakProgramme builds a target and a donor whose lag curve has exactly two
// genuine cross-correlation peaks: the full-strength copy at globalLag and a
// weaker copy at bandLag, scaled by ratio. The donor is the sum of the target
// advanced by each lag, so the band peak's NCC is ratio times the global peak's
// (up to the overlap and normalisation each lag sees), which is the quality
// ratio the seed gate compares.
func twoPeakProgramme(n, globalLag, bandLag int, ratio float32) (target, donor []float32) {
	target = whiteProgramme(n, 0x5EED)
	donor = make([]float32, n)
	for i := range donor {
		if j := i + globalLag; j >= 0 && j < n {
			donor[i] += target[j]
		}
		if j := i + bandLag; j >= 0 && j < n {
			donor[i] += ratio * target[j]
		}
	}
	return target, donor
}

// TestAnalyzeSeededPrefersTheHintBand is the two-peak case the hint exists for:
// the global peak is one alignment, a slightly weaker second alignment sits in
// the seeded band, and the seeded run selects the in-band peak instead of the
// global one.
func TestAnalyzeSeededPrefersTheHintBand(t *testing.T) {
	const (
		rate       = uint32(8000)
		globalLag  = 600
		bandLag    = -600
		bandMS     = int64(40) // ±320 samples, around the band peak
		bandOffset = int64(-75)
	)
	target, donor := twoPeakProgramme(12000, globalLag, bandLag, 0.9)

	plain, err := Analyze(context.Background(), target, donor, rate, 1.0)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if plain.OffsetSamples != globalLag {
		t.Fatalf("plain offset = %d, want the global peak at %d", plain.OffsetSamples, globalLag)
	}

	seeded, err := AnalyzeSeeded(context.Background(), target, donor, rate, 1.0,
		&Seed{OffsetMS: bandOffset, BandMS: bandMS})
	if err != nil {
		t.Fatalf("AnalyzeSeeded: %v", err)
	}
	if seeded.OffsetSamples != bandLag {
		t.Fatalf("seeded offset = %d, want the in-band peak at %d", seeded.OffsetSamples, bandLag)
	}
	if seeded.SeedFallback {
		t.Fatal("seed_fallback = true, want the in-band peak to win")
	}
	// The reported confidence is the global curve's, not a re-scored band.
	if seeded.Quality != plain.Quality {
		t.Fatalf("quality = %v, want the full-curve %v", seeded.Quality, plain.Quality)
	}
	if seeded.MatchZ != plain.MatchZ {
		t.Fatalf("match_z = %v, want the full-curve %v", seeded.MatchZ, plain.MatchZ)
	}
}

// TestAnalyzeSeededFallsBackFromAWeakInBandPeak proves the gate: an in-band
// candidate that is a real but much weaker peak (ratio well below
// [SeedMinQualityRatio]) does not win just because the seed says so.
func TestAnalyzeSeededFallsBackFromAWeakInBandPeak(t *testing.T) {
	const (
		rate      = uint32(8000)
		globalLag = 600
		bandLag   = -600
	)
	target, donor := twoPeakProgramme(12000, globalLag, bandLag, 0.5)

	plain, err := Analyze(context.Background(), target, donor, rate, 1.0)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	seeded, err := AnalyzeSeeded(context.Background(), target, donor, rate, 1.0,
		&Seed{OffsetMS: -75, BandMS: 40})
	if err != nil {
		t.Fatalf("AnalyzeSeeded: %v", err)
	}
	if seeded.OffsetSamples != plain.OffsetSamples {
		t.Fatalf("seeded offset = %d, want the global peak %d", seeded.OffsetSamples, plain.OffsetSamples)
	}
	if !seeded.SeedFallback {
		t.Fatal("seed_fallback = false, want a fallback from the weak in-band peak")
	}
	if seeded.Quality != plain.Quality || seeded.MatchZ != plain.MatchZ {
		t.Fatalf("seeded confidence = %v/%v, want the full-curve %v/%v",
			seeded.Quality, seeded.MatchZ, plain.Quality, plain.MatchZ)
	}
}

// TestAnalyzeSeededFallsBackWhenTheBandMissesTheScan covers the two ways a
// supplied seed has no candidate at all: a band entirely outside the scanned
// lag range, and a zero half-width. Both must report a fallback rather than
// looking like a successful seeded run.
func TestAnalyzeSeededFallsBackWhenTheBandMissesTheScan(t *testing.T) {
	const rate = uint32(8000)
	target, donor := twoPeakProgramme(12000, 600, -600, 0.9)

	plain, err := Analyze(context.Background(), target, donor, rate, 1.0)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	cases := map[string]*Seed{
		// 100 s at 8 kHz is far beyond the analysed slice's ±8000-sample
		// search range, so no scored lag can be inside the band.
		"band outside the scan": {OffsetMS: 100_000, BandMS: 4000},
		"zero band":             {OffsetMS: -75, BandMS: 0},
	}
	for name, seed := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := AnalyzeSeeded(context.Background(), target, donor, rate, 1.0, seed)
			if err != nil {
				t.Fatalf("AnalyzeSeeded: %v", err)
			}
			if got.OffsetSamples != plain.OffsetSamples {
				t.Fatalf("offset = %d, want the global peak %d", got.OffsetSamples, plain.OffsetSamples)
			}
			if !got.Seeded {
				t.Fatal("seeded = false, want true for a non-nil seed")
			}
			if !got.SeedFallback {
				t.Fatal("seed_fallback = false, want true when no lag is in the band")
			}
		})
	}
}

// TestAnalyzeSeededDoesNotInflateTheFullCurveZ pins that the seed narrows only
// which lag is selected: a band of ten milliseconds around the alternative peak
// still reports the z and quality the whole lag curve produced, so a narrow
// band cannot manufacture confidence.
func TestAnalyzeSeededDoesNotInflateTheFullCurveZ(t *testing.T) {
	const rate = uint32(8000)
	target, donor := twoPeakProgramme(12000, 600, -600, 0.9)

	plain, err := Analyze(context.Background(), target, donor, rate, 1.0)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	seeded, err := AnalyzeSeeded(context.Background(), target, donor, rate, 1.0,
		&Seed{OffsetMS: -75, BandMS: 10})
	if err != nil {
		t.Fatalf("AnalyzeSeeded: %v", err)
	}
	if seeded.OffsetSamples != -600 {
		t.Fatalf("seeded offset = %d, want %d", seeded.OffsetSamples, -600)
	}
	if seeded.MatchZ != plain.MatchZ {
		t.Fatalf("match_z = %v, want the full-curve %v", seeded.MatchZ, plain.MatchZ)
	}
	if seeded.Quality != plain.Quality {
		t.Fatalf("quality = %v, want the full-curve %v", seeded.Quality, plain.Quality)
	}
}

// TestAnalyzeIsTheNilSeedWrapper pins that the unseeded entry points are the
// nil-seed wrappers, bit for bit: adding the seed must not move a plain job.
func TestAnalyzeIsTheNilSeedWrapper(t *testing.T) {
	const (
		rate  = uint32(8000)
		shift = 1200
	)
	base := whiteProgramme(16000, 0xBEEF)
	target := make([]float32, shift+len(base))
	copy(target[shift:], base)
	target, donor := target[:len(base)], base

	plain, err := Analyze(context.Background(), target, donor, rate, 1.0)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	nilSeed, err := AnalyzeSeeded(context.Background(), target, donor, rate, 1.0, nil)
	if err != nil {
		t.Fatalf("AnalyzeSeeded(nil): %v", err)
	}
	if plain != nilSeed {
		t.Fatalf("Analyze = %+v, AnalyzeSeeded(nil) = %+v, want identical", plain, nilSeed)
	}
	if nilSeed.SeedFallback {
		t.Fatal("nil-seed fallback = true, want false")
	}

	scratchPlain, err := NewScratch().Analyze(context.Background(), target, donor, rate, 1.0)
	if err != nil {
		t.Fatalf("Scratch.Analyze: %v", err)
	}
	scratchNil, err := NewScratch().AnalyzeSeeded(context.Background(), target, donor, rate, 1.0, nil)
	if err != nil {
		t.Fatalf("Scratch.AnalyzeSeeded(nil): %v", err)
	}
	if scratchPlain != scratchNil || scratchPlain != plain {
		t.Fatalf("scratch = %+v / %+v, package = %+v, want identical", scratchPlain, scratchNil, plain)
	}
}
