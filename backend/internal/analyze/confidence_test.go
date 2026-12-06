package analyze

import (
	"math"
	"testing"
)

// assertConfidence compares with a tolerance: the stored REAL is unrounded, so
// 100 × the median of an even count can land a floating-point ulp off.
func assertConfidence(t *testing.T, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-9 {
		t.Errorf("ConfidenceScore() = %v, want %v", got, want)
	}
}

// TestReportConfidenceScoreMedian pins the scalar's arithmetic: 100 × the
// median correlation quality, clamped to 0..100, non-finite qualities skipped
// rather than poisoning the median, and zero when nothing was recorded.
func TestReportConfidenceScoreMedian(t *testing.T) {
	tests := []struct {
		name      string
		qualities []float64
		want      float64
	}{
		{name: "odd count", qualities: []float64{0.9, 0.7, 0.5}, want: 70},
		{name: "even count averages the middle", qualities: []float64{0.95, 0.9, 0.8, 0.6}, want: 85},
		{name: "two values", qualities: []float64{0.8, 0.6}, want: 70},
		{name: "empty", qualities: nil, want: 0},
		{name: "clamped high", qualities: []float64{1.2}, want: 100},
		{name: "clamped low", qualities: []float64{-0.5}, want: 0},
		{name: "NaN ignored", qualities: []float64{math.NaN(), 0.5}, want: 50},
		{name: "Inf ignored", qualities: []float64{math.Inf(1), 0.4, 0.6}, want: 50},
		{name: "all non-finite", qualities: []float64{math.NaN(), math.Inf(-1)}, want: 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := Report{Qualities: tc.qualities}
			assertConfidence(t, r.ConfidenceScore(), tc.want)
		})
	}
}

// TestReportConfidenceScoreFallsBackToCheckpoints pins the flat-view fallback:
// a report that carries checkpoint rows but no Qualities slice still scores.
func TestReportConfidenceScoreFallsBackToCheckpoints(t *testing.T) {
	r := Report{Checkpoints: []Checkpoint{
		{Quality: 0.6}, {Quality: 0.9}, {Quality: 0.3},
	}}
	assertConfidence(t, r.ConfidenceScore(), 60)

	// The flat view wins when both are present.
	r.Qualities = []float64{0.9, 0.9}
	assertConfidence(t, r.ConfidenceScore(), 90)
}

// TestReportConfidenceScoreUsesTheFitsTrustedPoints pins the tempo shape: the
// score is over the checkpoints FitTimeline trusted, not a checkpoint the fit
// distrusted.
func TestReportConfidenceScoreUsesTheFitsTrustedPoints(t *testing.T) {
	r := Report{
		Qualities:  []float64{0.05, 0.9, 0.8, 0.7},
		MatchZ:     []float64{0, 5, 5, 5},
		Thresholds: DefaultThresholds,
		Fit:        &LineFit{TempoApplied: true},
	}
	assertConfidence(t, r.ConfidenceScore(), 80)

	// Fewer than three trusted points is no sample at all: FitTimeline uses
	// every checkpoint then, so the scalar does too.
	r.Qualities = []float64{0.05, 0.9, 0.8}
	r.MatchZ = []float64{0, 5, 5}
	assertConfidence(t, r.ConfidenceScore(), 80)
}

// TestReportConfidenceScoreUsesKeptPointsForARejectedPiecewise pins the
// rejected-plan shape: the same points DominantOffsetMS is taken over — those
// clearing LowQuality, falling back to all when none do.
func TestReportConfidenceScoreUsesKeptPointsForARejectedPiecewise(t *testing.T) {
	r := Report{
		Qualities:  []float64{0.05, 0.9, 0.8},
		Thresholds: DefaultThresholds,
		Piecewise:  &Piecewise{RejectedReason: "too few points"},
	}
	assertConfidence(t, r.ConfidenceScore(), 85)

	// Every point below the floor: the dominant offset falls back to all, and
	// so does the scalar.
	r.Qualities = []float64{0.05, 0.02}
	assertConfidence(t, r.ConfidenceScore(), 3.5)
}

// TestReportConfidenceScoreAcceptsAnAcceptedPiecewise pins the accepted shape:
// the tiling is supported by every sampled point, so every quality counts.
func TestReportConfidenceScoreAcceptsAnAcceptedPiecewise(t *testing.T) {
	r := Report{
		Qualities:  []float64{0.6, 0.8},
		Thresholds: DefaultThresholds,
		Piecewise:  &Piecewise{},
	}
	assertConfidence(t, r.ConfidenceScore(), 70)
}
