package correlate

import (
	"context"
	"fmt"
	"math"
	"math/bits"

	"github.com/go-fft/fft"
)

// MinSliceSamples is the shortest slice the correlator analyses, in samples.
// It mirrors MIN_SLICE_SAMPLES (lib.rs:24): below it the correlation is noise.
const MinSliceSamples = 64

// SeedMinQualityRatio is how close a seeded candidate's full-curve quality must
// come to the global peak's before the seed may select it. An in-band peak that
// scores below 0.8 of the global prominence is treated as a weaker alignment
// (a repeated musical phrase, a shared sample library) rather than the hint's
// answer, and the run falls back to the global peak. It is a divisor-free ratio
// of two qualities computed over the same lag curve, so it does not depend on
// the material's absolute correlation strength.
const SeedMinQualityRatio = 0.8

// Seed is a human hint that narrows *which* lag wins without shrinking the lag
// scan, the lag curve the confidence numbers are measured on, or the applied
// precision. OffsetMS is the hinted `t_target - t_donor`, in milliseconds, and
// BandMS is the half-width of the accepted window around it.
//
// A seeded run still scans the full range and still reports Quality and MatchZ
// over the whole curve: the seed only lets a genuine in-band peak outrank a
// stronger global one. With no such peak the global peak wins and
// [Analysis.SeedFallback] says so.
type Seed struct {
	OffsetMS int64
	BandMS   int64
}

// lagCheckInterval is how often the lag scan looks at ctx. The scan can run for
// a second at nfft = 2^22, which is longer than the deadline wants to wait.
const lagCheckInterval = 4096

// scratchFree is how many nfft-sized buffers a [Scratch] keeps: the two padded
// inputs plus one spare, which is the working set of a single correlation.
const scratchFree = 3

// Analysis is one correlation's answer.
type Analysis struct {
	// OffsetSamples is `t_target - t_donor` in samples: a positive value means
	// the target's audio runs late relative to the donor.
	//
	// It is the integer lag of the selected maximum: the global maximum, unless
	// a seed was supplied and its in-band candidate cleared
	// [SeedMinQualityRatio] (see [AnalyzeSeeded]). Either way it is what the mux
	// stage applies.
	OffsetSamples int64

	// Quality is the global peak's prominence over the median lag response, in
	// `0..=1`; see [peakProminence]. It is the 0.4.0 confidence number and
	// keeps its exact formula and meaning. A seed never re-scores it: the
	// curve is the full lag range.
	Quality float32

	// OffsetSubSamples is OffsetSamples plus the parabolic interpolation of the
	// three lag scores around the peak. It is diagnostics, never applied: at
	// 8 kHz one sample is 0.125 ms and the consumer is `mkvmerge --sync 0:<ms>`.
	// It lies within half a sample of OffsetSamples.
	OffsetSubSamples float64

	// MatchZ is the global peak's distance from the window's own lag
	// distribution, in standard deviations; see [matchZ]. It is scale-free, so
	// it is comparable between a quiet dub and a loud one. 0 means "no z"
	// (fewer than two scored lags, or a flat curve). A seed never re-scores it:
	// the distribution is the full lag range.
	MatchZ float32

	// PrecisionMS is one sample of the analysis rate, in milliseconds: the
	// measurement precision of OffsetSamples and OffsetSubSamples.
	PrecisionMS float64

	// Seeded is true when the matcher applied a seed: the waveform matcher with
	// a non-nil Seed. A matcher that ignores seeds (MFCC in v1) reports false,
	// so an MFCC-only strategy cannot claim a seeded run it did not make.
	Seeded bool

	// SeedFallback is true when a seed was supplied and the matcher fell back to
	// the global peak (no in-band candidate, or one below
	// [SeedMinQualityRatio]), so OffsetSamples is the global peak. It is false
	// for an unseeded run, which has no seed to fall back from.
	SeedFallback bool
}

// result is what one correlation produced, including the peak NCC that
// [Analysis] does not expose. Tests read it to assert the normalisation
// directly rather than through the prominence formula.
type result struct {
	offset  int64
	peak    float64
	quality float32
	// subSamples is the interpolated peak position, in lag units.
	subSamples float64
	// matchZ is the peak scored against the lag curve, in std deviations.
	matchZ float64
	// seeded is true when a seed was supplied to this correlation.
	seeded bool
	// seedFallback is true when a supplied seed did not select the answer.
	seedFallback bool
}

// InvalidJob reports an argument the correlator cannot use. It renders the
// reference engine's text, so a job's recorded error keeps its shape.
type InvalidJob struct {
	Msg string
}

// Error implements error as `invalid job: <msg>`.
func (e *InvalidJob) Error() string { return "invalid job: " + e.Msg }

// SilentSlice reports a slice that carries no signal (RMS is effectively zero)
// and so cannot be correlated.
type SilentSlice struct {
	// Which names the slice: "target" or "donor".
	Which string
}

// Error implements error as `<which> slice is silent (no signal to correlate)`.
func (e *SilentSlice) Error() string {
	return e.Which + " slice is silent (no signal to correlate)"
}

// SliceTooShort reports a slice shorter than [MinSliceSamples].
type SliceTooShort struct {
	Samples int
	Min     int
}

// Error implements error as `slice too short: <n> samples (minimum <min>)`.
func (e *SliceTooShort) Error() string {
	return fmt.Sprintf("slice too short: %d samples (minimum %d)", e.Samples, e.Min)
}

// NoValidLag reports that no lag inside the search window had both enough
// overlap and enough signal to score.
type NoValidLag struct{}

// Error implements error as `no valid correlation lag inside the search
// window`.
func (e *NoValidLag) Error() string {
	return "no valid correlation lag inside the search window"
}

// Scratch recycles the nfft-sized complex buffers of repeated correlations of
// one length. A job that walks six checkpoints of the same window reuses them
// instead of allocating two fresh 33.55 MB padded inputs per checkpoint at
// nfft = 2^22.
//
// It is not safe for concurrent use: give each worker its own. Buffers are
// dropped when a correlation of a different nfft asks for the pool, because a
// shorter or longer transform cannot use them.
type Scratch struct {
	nfft int
	free [][]complex64
}

// NewScratch returns an empty buffer pool.
func NewScratch() *Scratch { return &Scratch{} }

// Analyze correlates on the package-level [Analyze], using this pool's
// buffers for the two padded inputs.
func (s *Scratch) Analyze(ctx context.Context, target, donor []float32, sampleRate uint32, windowSec float64) (Analysis, error) {
	return s.AnalyzeSeeded(ctx, target, donor, sampleRate, windowSec, nil)
}

// AnalyzeSeeded is [Scratch.Analyze] with a sync hint: the full lag range is
// scanned as always, and the hint only decides which genuine peak is selected
// (see [AnalyzeSeeded]).
func (s *Scratch) AnalyzeSeeded(ctx context.Context, target, donor []float32, sampleRate uint32, windowSec float64, seed *Seed) (Analysis, error) {
	r, err := correlate(ctx, s, target, donor, sampleRate, windowSec, seed)
	if err != nil {
		return Analysis{}, err
	}
	return Analysis{
		OffsetSamples:    r.offset,
		Quality:          r.quality,
		OffsetSubSamples: r.subSamples,
		MatchZ:           float32(r.matchZ),
		PrecisionMS:      1000 / float64(sampleRate),
		Seeded:           r.seeded,
		SeedFallback:     r.seedFallback,
	}, nil
}

// Analyze correlates target against donor, both sampled at sampleRate, and
// returns the offset of the correlation peak and its prominence. windowSec
// bounds the absolute offset searched, in seconds — the reference engine passes
// the analysed window's length.
//
// A cancelled ctx returns an error wrapping ctx.Err() and never a partial
// Analysis.
//
// For a job that correlates several slices of the same length, use a [Scratch]
// instead: this function allocates one nfft-sized buffer per transform.
func Analyze(ctx context.Context, target, donor []float32, sampleRate uint32, windowSec float64) (Analysis, error) {
	return AnalyzeSeeded(ctx, target, donor, sampleRate, windowSec, nil)
}

// AnalyzeSeeded correlates exactly as [Analyze] does and then lets a sync hint
// choose between genuine peaks.
//
// The lag scan stays the full range, so the lag curve — and therefore Quality
// and MatchZ — is identical to the unseeded run's. Inside [seed.OffsetMS ±
// seed.BandMS] the strongest candidate is found; it replaces the global peak
// only when its quality, measured against the same full curve, is at least
// [SeedMinQualityRatio] of the global peak's. A weaker or absent in-band
// candidate leaves the global answer in place and sets
// [Analysis.SeedFallback]. A nil seed is exactly [Analyze].
func AnalyzeSeeded(ctx context.Context, target, donor []float32, sampleRate uint32, windowSec float64, seed *Seed) (Analysis, error) {
	r, err := correlate(ctx, nil, target, donor, sampleRate, windowSec, seed)
	if err != nil {
		return Analysis{}, err
	}
	return Analysis{
		OffsetSamples:    r.offset,
		Quality:          r.quality,
		OffsetSubSamples: r.subSamples,
		MatchZ:           float32(r.matchZ),
		PrecisionMS:      1000 / float64(sampleRate),
		Seeded:           r.seeded,
		SeedFallback:     r.seedFallback,
	}, nil
}

// correlate runs one correlation, taking and returning its padded inputs from
// s when s is not nil.
func correlate(ctx context.Context, s *Scratch, target, donor []float32, sampleRate uint32, windowSec float64, seed *Seed) (result, error) {

	// Validation, in the reference engine's order and wording
	// (correlation.rs:68-97). The order is part of the contract: a caller with
	// two problems gets the error the Rust engine reported for the same input.
	if sampleRate == 0 {
		return result{}, &InvalidJob{Msg: "sample_rate must be greater than zero"}
	}
	if math.IsNaN(windowSec) || math.IsInf(windowSec, 0) || windowSec <= 0 {
		return result{}, &InvalidJob{Msg: "window_sec must be a positive number"}
	}
	nx, ny := len(target), len(donor)
	if nx < MinSliceSamples {
		return result{}, &SliceTooShort{Samples: nx, Min: MinSliceSamples}
	}
	if ny < MinSliceSamples {
		return result{}, &SliceTooShort{Samples: ny, Min: MinSliceSamples}
	}

	// The search bound and the overlap every scored lag needs
	// (correlation.rs:93-97, :130). math.Round and Rust's f64::round both round
	// half away from zero, so window_sec maps to the same sample count. The
	// comparison is done in float64 so a window far wider than the slice
	// saturates at shorter-1 instead of converting an out-of-range float.
	shorter := min(nx, ny)
	maxLag := shorter - 1
	if requested := math.Round(windowSec * float64(sampleRate)); requested < float64(maxLag) {
		maxLag = int(requested)
	}
	if maxLag == 0 {
		return result{}, &NoValidLag{}
	}

	// Nothing below this point is cheap, so a cancelled caller leaves without
	// allocating a buffer.
	if err := ctx.Err(); err != nil {
		return result{}, fmt.Errorf("correlate: %w", err)
	}

	x, err := prepare(target, "target")
	if err != nil {
		return result{}, err
	}
	y, err := prepare(donor, "donor")
	if err != nil {
		return result{}, err
	}

	nfft := nextPow2(nx + ny - 1)
	opts := fft.Options{NoFMA: true}

	// X and Y: the forward transforms of the prepared slices, zero-padded to
	// nfft. FFT32With copies its input into a new nfft buffer, so the padded
	// input is dead the moment the spectrum exists and goes straight back.
	xb := s.take(nfft)
	fillPadded(xb, x)
	X := fft.FFT32With(xb, opts)
	s.give(xb)
	xb = nil
	if err := ctx.Err(); err != nil {
		return result{}, fmt.Errorf("correlate: %w", err)
	}

	yb := s.take(nfft)
	fillPadded(yb, y)
	Y := fft.FFT32With(yb, opts)
	s.give(yb)
	yb = nil
	if err := ctx.Err(); err != nil {
		return result{}, fmt.Errorf("correlate: %w", err)
	}

	// X * conj(Y) in float32 (correlation.rs:118-121). The product replaces X,
	// so no third spectrum is allocated for it.
	for i := range X {
		xr, xi := real(X[i]), imag(X[i])
		yr, yi := real(Y[i]), imag(Y[i])
		X[i] = complex(xr*yr+xi*yi, xi*yr-xr*yi)
	}
	Y = nil

	// The inverse, and no scale after it. go-fft's IFFT32 is normalised by
	// nfft where rustfft's inverse is not, so the engine's `scale := 1/nfft`
	// (correlation.rs:123-126) is dropped rather than ported: with both, every
	// NCC would be ~1/nfft and Quality ~1e-7. TestAutocorrelationPeakIsOne is
	// the guard. (A reusable fft.Plan32 would let dst alias src and allocate
	// nothing, but NewPlan32 takes the fused kernel where one exists, whose
	// bits depend on the CPU — hence the ...With forms, as the port requires.)
	corr := fft.IFFT32With(X, opts)
	s.give(X)
	X = nil
	defer s.give(corr)
	if err := ctx.Err(); err != nil {
		return result{}, fmt.Errorf("correlate: %w", err)
	}

	px := prefixSquares(x)
	py := prefixSquares(y)
	// The prepared slices are not needed past their prefix energy.
	x, y = nil, nil
	minOverlap := max(16, shorter/20)

	// The lag scan, verbatim from correlation.rs:128-162: lag k>0 indexes the
	// correlation at k, lag k<0 at nfft-k, the overlap shrinks as |k| grows,
	// and a lag whose two energies do not multiply to something positive is
	// skipped rather than scored (so no NaN and no Inf ever reaches scores).
	// The comparison is strictly `>`, so a tie keeps the lowest lag.
	//
	// Two float64 accumulators ride along for matchZ and two locals capture the
	// scores either side of the current best for the parabolic fit. Both are
	// free: no second pass, no second allocation.
	scores := make([]float64, 0, 2*maxLag+1)
	best, peak, found := int64(0), 0.0, false
	var sum, sumSq float64

	// Seeded candidate tracking. The scan itself is unchanged: the hint only
	// gets a second best-so-far, restricted to the lags inside its band, with
	// its own neighbour capture so the parabolic fit describes the peak that is
	// actually selected. The band is in samples; a zero or negative band matches
	// no lag, so the run reports a fallback rather than claiming the seed won.
	seeded := seed != nil
	var seedLag, seedBand int64
	if seeded {
		seedLag = int64(math.Round(float64(seed.OffsetMS) * float64(sampleRate) / 1000))
		seedBand = int64(math.Round(float64(seed.BandMS) * float64(sampleRate) / 1000))
	}
	var bandBest int64
	var bandPeakVal float64
	bandFound := false
	bandLeft, bandRight := math.NaN(), math.NaN()
	var bandBestIdx = -1

	// Neighbour capture. `scores` holds only the lags that survived the overlap
	// and denom tests, so it is not index-aligned with lag and cannot be
	// indexed by i-1/i+1 afterwards. When a new best is found at loop index i,
	// the left neighbour is the previously scored lag's ncc if that lag was
	// exactly i-1; when the scan later reaches i+1, that ncc becomes the right
	// neighbour. NaN means "never seen", which parabolicPeak turns into 0.
	// prevIdx starts at -2, not -1: at i == 0 the capture test `prevIdx == i-1`
	// would hold for a -1 seed and hand parabolicPeak prevNCC's zero value as a
	// real left neighbour, bending the fit for a peak that is the scan's first
	// scored lag. -2 keeps the `== i-1` test and fails it at i == 0, where
	// left stays NaN.
	left, right := math.NaN(), math.NaN()
	var prevIdx, bestIdx = -2, -1
	var prevNCC float64

	for i := 0; i <= 2*maxLag; i++ {
		if i%lagCheckInterval == 0 {
			if err := ctx.Err(); err != nil {
				return result{}, fmt.Errorf("correlate: %w", err)
			}
		}
		lag := int64(i - maxLag)

		var count, xStart, yStart int
		if lag >= 0 {
			l := int(lag)
			count = min(nx, ny+l) - l
			xStart, yStart = l, 0
		} else {
			l := int(-lag)
			count = min(nx, ny-l)
			xStart, yStart = 0, l
		}
		if count < minOverlap {
			continue
		}

		index := int(lag)
		if lag < 0 {
			index = nfft + int(lag)
		}
		raw := float64(real(corr[index]))
		denom := math.Sqrt(energy(px, xStart, count) * energy(py, yStart, count))
		if denom <= 1e-12 {
			continue
		}
		ncc := raw / denom
		if ncc > 1 {
			ncc = 1
		} else if ncc < -1 {
			ncc = -1
		}
		scores = append(scores, ncc)
		sum += ncc
		sumSq += ncc * ncc
		if !found || ncc > peak {
			left, right = math.NaN(), math.NaN()
			if prevIdx == i-1 {
				left = prevNCC
			}
			best, peak, found = lag, ncc, true
			bestIdx = i
		} else if i == bestIdx+1 {
			right = ncc
		}
		if seeded && seedBand > 0 && lag >= seedLag-seedBand && lag <= seedLag+seedBand {
			if !bandFound || ncc > bandPeakVal {
				bandLeft, bandRight = math.NaN(), math.NaN()
				if prevIdx == i-1 {
					bandLeft = prevNCC
				}
				bandBest, bandPeakVal, bandFound = lag, ncc, true
				bandBestIdx = i
			} else if i == bandBestIdx+1 {
				bandRight = ncc
			}
		}
		prevIdx, prevNCC = i, ncc
	}

	if !found {
		return result{}, &NoValidLag{}
	}

	// Both candidates are scored on the full lag curve, so a narrow band cannot
	// inflate confidence: select the median once and keep every reported number
	// the unseeded run's. The seeded candidate only replaces the applied lag —
	// and with it the parabolic fit — when it clears the quality gate; otherwise
	// the global peak stands and the fallback is recorded.
	median := selectOrderStatistic(scores, len(scores)/2)
	quality := prominence(peak, median)

	offset := best
	delta := parabolicPeak(left, peak, right)
	fallback := false
	if seeded {
		if bandFound {
			if bandQuality := prominence(bandPeakVal, median); bandQuality >= quality*SeedMinQualityRatio {
				offset = bandBest
				delta = parabolicPeak(bandLeft, bandPeakVal, bandRight)
			} else {
				fallback = true
			}
		} else {
			fallback = true
		}
	}
	z := matchZ(peak, len(scores), sum, sumSq)

	return result{
		offset:       offset,
		peak:         peak,
		quality:      quality,
		subSamples:   float64(offset) + delta,
		matchZ:       z,
		seeded:       seed != nil,
		seedFallback: fallback,
	}, nil
}

// prepare removes DC, scales to unit RMS and rejects a silent slice, in the
// reference engine's arithmetic (correlation.rs:23-40): the mean and the RMS
// are accumulated in float64 from the float32 samples, the reciprocal of the
// RMS is rounded once to float32, and the samples are scaled in float32.
func prepare(samples []float32, which string) ([]float32, error) {
	var sum float64
	for _, s := range samples {
		sum += float64(s)
	}
	mean := sum / float64(len(samples))

	centered := make([]float32, len(samples))
	for i, s := range samples {
		centered[i] = float32(float64(s) - mean)
	}

	var squares float64
	for _, s := range centered {
		squares += float64(s) * float64(s)
	}
	rms := math.Sqrt(squares / float64(len(centered)))
	if rms <= 1e-9 {
		return nil, &SilentSlice{Which: which}
	}

	scale := 1 / float32(rms)
	for i := range centered {
		centered[i] *= scale
	}
	return centered, nil
}

// prefixSquares returns the running sum of squares, so the energy of any
// `[start, start+length)` range is one subtraction.
func prefixSquares(samples []float32) []float64 {
	prefix := make([]float64, len(samples)+1)
	var acc float64
	for i, s := range samples {
		acc += float64(s) * float64(s)
		prefix[i+1] = acc
	}
	return prefix
}

// energy is the sum of squares over samples[start:start+length].
func energy(prefix []float64, start, length int) float64 {
	return prefix[start+length] - prefix[start]
}

// peakProminence scores the peak against the median lag response, in `0..=1`,
// as correlation.rs:188-202 does: `(peak - median) / (1 - median)`, clamped,
// and 0 when there is no headroom above the median.
//
// The median is exactly the order statistic a full sort would have left at
// `len(scores)/2` — the upper middle of an even-length slice, as the reference's
// sort-then-index does — but it is picked by [selectOrderStatistic] instead of
// by sorting ~2.9 M values to read one index. Selection is exact, so every
// reported number stays the sorted pick's number.
//
// No NaN-handling comparator is needed — unlike the Rust version, which needs
// partial_cmp(...).unwrap_or — because the scan skips every lag whose
// `denom <= 1e-12` before dividing, so scores holds only finite values and both
// the comparisons here and the selection are a total order over them.
//
// It reorders scores in place. Its callers ([correlate] and the tests) drop the
// slice as soon as the quality is computed, so no copy is made; a caller that
// needs its input intact must pass a clone.
func peakProminence(peak float64, scores []float64) float32 {
	if len(scores) == 0 {
		return 0
	}
	return prominence(peak, selectOrderStatistic(scores, len(scores)/2))
}

// prominence is [peakProminence]'s formula with the median already selected, so
// a run that scores more than one candidate against the same curve pays for the
// selection once.
func prominence(peak, median float64) float32 {
	value := 0.0
	if headroom := 1 - median; headroom > 1e-12 {
		value = (peak - median) / headroom
	}
	return float32(min(max(value, 0), 1))
}

// selectInsertionLimit is the window size at which [selectOrderStatistic]
// stops partitioning and finishes with a straight insertion sort: below it a
// whole pass is cheaper than the branchy swap loop, and the window is then
// fully ordered anyway.
const selectInsertionLimit = 16

// selectOrderStatistic returns the k-th smallest element of a, for
// `0 <= k < len(a)`: the value a full sort would have left at index k, exactly
// — no sampling, no interpolation, no approximation — without sorting the
// slice. It reorders a in place and allocates nothing on any input it meets in
// practice.
//
// It is introselect: quickselect with a median-of-three pivot, the insertion
// finish below [selectInsertionLimit], and a depth limit of 2*ceil(log2 n)
// partitions after which it falls back to [heapSelect], so an adversarial
// ordering cannot drive it quadratic.
//
// Comparisons only (never arithmetic on the values), so it is a total order over
// the finite scores of [peakProminence] and returns bit-identical elements.
func selectOrderStatistic(a []float64, k int) float64 {
	lo, hi := 0, len(a)-1
	for depth := 2 * bits.Len(uint(len(a))); hi > lo; {
		window := hi - lo + 1
		if window <= selectInsertionLimit {
			insertionSort(a[lo : hi+1])
			break
		}
		if depth == 0 {
			return heapSelect(a[lo:hi+1], k-lo)
		}
		depth--

		// Median of three: order a[lo], a[mid] and a[hi] so the pivot is a
		// value present in the window and neither extreme, which keeps the
		// already-sorted and reverse-sorted inputs cheap.
		mid := lo + window/2
		if a[mid] < a[lo] {
			a[mid], a[lo] = a[lo], a[mid]
		}
		if a[hi] < a[lo] {
			a[hi], a[lo] = a[lo], a[hi]
		}
		if a[hi] < a[mid] {
			a[hi], a[mid] = a[mid], a[hi]
		}
		pivot := a[mid]

		// Hoare partition. Both scans have a sentinel: a[lo] <= pivot makes the
		// left one stop at `mid` in the worst case, a[hi] >= pivot the right
		// one. On a run of equal scores the two scans still meet in the middle,
		// so duplicates cost one level per halving rather than a full pass.
		i, j := lo, hi
		for i <= j {
			for a[i] < pivot {
				i++
			}
			for a[j] > pivot {
				j--
			}
			if i <= j {
				a[i], a[j] = a[j], a[i]
				i++
				j--
			}
		}
		// Now a[lo..j] <= pivot <= a[i..hi], and i == j+1, so k is on exactly
		// one side of the split.
		if k <= j {
			hi = j
		} else {
			lo = i
		}
	}
	return a[k]
}

// insertionSort sorts a ascending in place; the tail window of
// [selectOrderStatistic] is short enough that a straight pass wins.
func insertionSort(a []float64) {
	for i := 1; i < len(a); i++ {
		v := a[i]
		j := i
		for j > 0 && v < a[j-1] {
			a[j] = a[j-1]
			j--
		}
		a[j] = v
	}
}

// heapSelect returns the k-th smallest element of a by keeping a max-heap over
// the k+1 smallest values seen so far: the root is the answer once every value
// has been offered. It is O(len(a) log(k+1)) whatever the input order, which is
// the escape from a run of bad pivots at [selectOrderStatistic]'s depth limit;
// it is the only path that allocates, and only when that limit is reached.
func heapSelect(a []float64, k int) float64 {
	h := make([]float64, 0, k+1)
	for _, v := range a {
		if len(h) <= k {
			h = append(h, v)
			for i := len(h) - 1; i > 0; {
				parent := (i - 1) / 2
				if h[parent] >= h[i] {
					break
				}
				h[parent], h[i] = h[i], h[parent]
				i = parent
			}
			continue
		}
		if v >= h[0] {
			continue
		}
		h[0] = v
		for i := 0; ; {
			left, right := 2*i+1, 2*i+2
			largest := i
			if left < len(h) && h[left] > h[largest] {
				largest = left
			}
			if right < len(h) && h[right] > h[largest] {
				largest = right
			}
			if largest == i {
				break
			}
			h[i], h[largest] = h[largest], h[i]
			i = largest
		}
	}
	return h[0]
}

// nextPow2 returns the smallest power of two that is >= n, as Rust's
// usize::next_power_of_two does.
func nextPow2(n int) int {
	p := 1
	for p < n {
		p <<= 1
	}
	return p
}

// fillPadded writes samples into buf as reals and zeroes everything past them,
// so the transform sees the zero padding a linear (not circular) correlation
// needs.
func fillPadded(buf []complex64, samples []float32) {
	for i, s := range samples {
		buf[i] = complex(s, 0)
	}
	clear(buf[len(samples):])
}

// take returns a complex buffer of n points, from the pool when one of that
// length is waiting. Its contents are left over from the previous use;
// [fillPadded] overwrites every element it needs.
func (s *Scratch) take(n int) []complex64 {
	if s == nil {
		return make([]complex64, n)
	}
	if s.nfft != n {
		s.nfft, s.free = n, nil
	}
	if last := len(s.free) - 1; last >= 0 {
		buf := s.free[last]
		s.free = s.free[:last]
		return buf
	}
	return make([]complex64, n)
}

// give returns a buffer to the pool. Buffers of another length, and a pool that
// is already holding its working set, are dropped.
func (s *Scratch) give(buf []complex64) {
	if s == nil || len(buf) != s.nfft || len(s.free) >= scratchFree {
		return
	}
	s.free = append(s.free, buf)
}
