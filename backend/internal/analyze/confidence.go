package analyze

import "math"

// ConfidenceScore is the 0..100 scalar persisted in
// sync_mux_jobs.confidence_score: 100 × the median correlation quality of the
// checkpoints behind the report's published offset. It is 0 when no checkpoint
// was recorded.
//
// The subset is shape-aware and reuses the report's own answer rather than
// inventing a second rule: a plain constant offset takes every checkpoint, an
// applied tempo takes the trusted points FitTimeline used, an accepted
// piecewise plan takes every point (the tiling is supported by all of them),
// and a rejected plan takes the points that clear LowQuality, the same set
// DominantOffsetMS is taken over. Non-finite qualities are skipped so a NaN
// cannot poison the median; the result is clamped to 0..100.
//
// This is descriptive, not a verdict: a low score never fails, parks or gates a
// job.
func (r Report) ConfidenceScore() float64 {
	qualities := r.confidenceQualities()
	if len(qualities) == 0 {
		return 0
	}
	score := 100 * medianOf(qualities)
	if math.IsNaN(score) || score < 0 {
		return 0
	}
	if score > 100 {
		return 100
	}
	return score
}

// confidenceQualities is the quality subset behind the published offset.
func (r Report) confidenceQualities() []float64 {
	qualities := r.qualityView()
	n := len(qualities)
	if n == 0 {
		return nil
	}

	var picked []float64
	switch {
	case r.Fit != nil && r.Fit.TempoApplied:
		keep := trustedCheckpoints(n, qualities, r.MatchZ, r.Thresholds)
		if len(keep) < 3 {
			// FitTimeline's ≥ 3 fallback: fewer than three trusted points is
			// no sample, so the fit leans on all of them.
			picked = qualities
		} else {
			picked = qualitiesAt(qualities, keep)
		}
	case r.Piecewise != nil && r.Piecewise.accepted():
		picked = qualities
	case r.Piecewise != nil:
		kept := make([]float64, 0, n)
		for _, q := range qualities {
			if q >= r.Thresholds.LowQuality {
				kept = append(kept, q)
			}
		}
		if len(kept) == 0 {
			kept = qualities
		}
		picked = kept
	default:
		picked = qualities
	}
	return finiteOnly(picked)
}

// qualityView is the flat quality slice, falling back to the checkpoint rows
// for a report that carries rows but a missing flat view.
func (r Report) qualityView() []float64 {
	if len(r.Qualities) > 0 {
		return r.Qualities
	}
	if len(r.Checkpoints) > 0 {
		out := make([]float64, len(r.Checkpoints))
		for i, cp := range r.Checkpoints {
			out[i] = cp.Quality
		}
		return out
	}
	return nil
}

// qualitiesAt collects the values named by keep, so the scalar is one median
// call over exactly the points that may testify.
func qualitiesAt(values []float64, keep []int) []float64 {
	out := make([]float64, len(keep))
	for k, i := range keep {
		out[k] = values[i]
	}
	return out
}

// finiteOnly drops NaN and infinities: a non-finite quality is no evidence and
// must not poison the median.
func finiteOnly(values []float64) []float64 {
	out := make([]float64, 0, len(values))
	for _, v := range values {
		if !math.IsNaN(v) && !math.IsInf(v, 0) {
			out = append(out, v)
		}
	}
	return out
}
