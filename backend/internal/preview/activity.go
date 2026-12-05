package preview

import (
	"encoding/binary"
	"io"
	"math"
	"sort"
)

// silenceLinear is -45 dBFS as a linear RMS. A second whose RMS is below it
// counts as silent for the activity score.
const silenceLinear = 0.005623413251903491 // math.Pow(10, -45.0/20)

// Scene is one candidate preview window: where it starts in the film and how
// much audio activity it contains. The bench consumes them newest-first as
// "try another scene" (P4).
type Scene struct {
	StartMS int64   `json:"start_ms"`
	Score   float64 `json:"score"`
}

// readRMS decodes 8 kHz mono s16le samples and returns one linear RMS value per
// elapsed second. It streams, so the full film never lands on disk, and a
// truncated final second is kept (it is still audio the operator can hear).
func readRMS(r io.Reader, rate int) ([]float64, error) {
	if rate <= 0 {
		return nil, io.ErrUnexpectedEOF
	}
	buf := make([]byte, 64*1024)
	var pending []byte
	var sum float64
	var count int
	var out []float64
	flush := func() {
		if count == 0 {
			return
		}
		out = append(out, math.Sqrt(sum/float64(count)))
		sum, count = 0, 0
	}
	for {
		n, err := r.Read(buf)
		if n > 0 {
			data := buf[:n]
			if len(pending) > 0 {
				data = append(pending, data...)
				pending = nil
			}
			i := 0
			for ; i+1 < len(data); i += 2 {
				sample := int16(binary.LittleEndian.Uint16(data[i:]))
				v := float64(sample) / 32768
				sum += v * v
				count++
				if count == rate {
					flush()
				}
			}
			if i < len(data) {
				pending = append([]byte(nil), data[i:]...)
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	flush()
	return out, nil
}

// planScenes turns per-second RMS into the best non-overlapping candidate
// windows. A film no longer than the window is its own window; an all-silent
// film has no activity to rank, so the midpoint is the one legal answer and
// lowActivity is true. Otherwise candidates are restricted to [5%, 95%−W] and
// the best three, at least W apart, are returned best-first.
func planScenes(rms []float64, windowSec int) ([]Scene, bool) {
	if len(rms) == 0 || windowSec <= 0 {
		return nil, true
	}
	if len(rms) <= windowSec {
		score, _ := scoreWindow(rms, 0, len(rms))
		return []Scene{{StartMS: 0, Score: score}}, allSilent(rms)
	}
	if allSilent(rms) {
		start := (len(rms) - windowSec) / 2
		return []Scene{{StartMS: int64(start) * 1000}}, true
	}

	maxStart := len(rms) - windowSec
	lo := int(math.Ceil(0.05 * float64(len(rms))))
	hi := int(math.Floor(0.95*float64(len(rms)))) - windowSec
	if lo > maxStart {
		lo = maxStart
	}
	if lo < 0 {
		lo = 0
	}
	if hi > maxStart {
		hi = maxStart
	}
	if hi < lo {
		hi = lo
	}

	type candidate struct {
		start int
		score float64
	}
	candidates := make([]candidate, 0, hi-lo+1)
	for start := lo; start <= hi; start++ {
		score, _ := scoreWindow(rms, start, windowSec)
		candidates = append(candidates, candidate{start: start, score: score})
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].score != candidates[j].score {
			return candidates[i].score > candidates[j].score
		}
		return candidates[i].start < candidates[j].start
	})

	chosen := make([]candidate, 0, 3)
	for _, c := range candidates {
		overlaps := false
		for _, prev := range chosen {
			delta := c.start - prev.start
			if delta < 0 {
				delta = -delta
			}
			if delta < windowSec {
				overlaps = true
				break
			}
		}
		if overlaps {
			continue
		}
		chosen = append(chosen, c)
		if len(chosen) == 3 {
			break
		}
	}

	scenes := make([]Scene, 0, len(chosen))
	for _, c := range chosen {
		scenes = append(scenes, Scene{StartMS: int64(c.start) * 1000, Score: c.score})
	}
	return scenes, false
}

// scoreWindow is the activity score of one window:
//
//	activeFraction + 0.5·mean(|ΔRMS|) + 0.3·(1−silenceFraction)
//	  − 2·longestSilentRun/windowLength
//
// It rewards audible seconds and changes in loudness, and punishes silence
// twice: a large silent share and one long uninterrupted gap. It also returns
// the longest silent run, which the caller only needs for diagnostics.
func scoreWindow(rms []float64, start, w int) (score float64, longestSilent int) {
	if w <= 0 || start < 0 || start+w > len(rms) {
		return 0, 0
	}
	active, silent := 0, 0
	run := 0
	var deltaSum float64
	var prev float64
	for i := start; i < start+w; i++ {
		v := rms[i]
		if v >= silenceLinear {
			active++
			run = 0
		} else {
			silent++
			run++
			if run > longestSilent {
				longestSilent = run
			}
		}
		if i > start {
			deltaSum += math.Abs(v - prev)
		}
		prev = v
	}
	length := float64(w)
	score = float64(active)/length +
		0.3*(1-float64(silent)/length) -
		2*float64(longestSilent)/length
	if w > 1 {
		score += 0.5 * deltaSum / float64(w-1)
	}
	return score, longestSilent
}

func allSilent(rms []float64) bool {
	for _, v := range rms {
		if v >= silenceLinear {
			return false
		}
	}
	return true
}
