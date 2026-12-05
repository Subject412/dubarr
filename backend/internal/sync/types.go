package sync

import (
	"fmt"
	"math"

	"github.com/Subject412/dubarr/backend/internal/dsp/correlate"
)

// Job is one correlation job, run in-process against the Go DSP engine.
//
// TargetPath and DonorPath are staged WAV files; SliceStartSec/SliceLenSec
// select the window analysed in both, on the same timeline positions.
// WindowSec bounds the absolute offset search and defaults to
// [DefaultWindowSec] when nil. Seed is an operator hint that narrows which
// genuine peak is selected; nil is the unseeded run.
type Job struct {
	TargetPath    string
	DonorPath     string
	SliceStartSec float64
	SliceLenSec   float64
	WindowSec     *float64
	Seed          *correlate.Seed
}

// Analyzed is the window that was actually analysed, in seconds
// (sync-engine/src/job.rs `Analyzed`).
type Analyzed struct {
	Start float64 `json:"start"`
	Len   float64 `json:"len"`
}

// Result is one correlation's answer. OffsetMS = target time - donor time, so a
// positive value means the donor track must be delayed.
//
// OffsetSubMS, MatchZ and PrecisionMS are the 0.5.0 diagnostics: the
// interpolated (never applied) offset, the peak's distance from the window's
// own lag distribution in standard deviations, and one sample of the analysis
// rate in milliseconds. They are appended after the 0.4.0 fields so the JSON
// key order of an existing object is unchanged, and they are omitempty so a
// zero value reads as "not recorded" rather than "measured zero".
type Result struct {
	OffsetMS           float64  `json:"offset_ms"`
	CorrelationQuality float64  `json:"correlation_quality"`
	SampleRate         uint32   `json:"sample_rate"`
	Analyzed           Analyzed `json:"analyzed"`
	OffsetSubMS        float64  `json:"offset_sub_ms,omitempty"`
	MatchZ             float64  `json:"match_z,omitempty"`
	PrecisionMS        float64  `json:"precision_ms,omitempty"`
	// Seeded says the matcher applied the job's seed; SeedFallback says it then
	// still used the global peak. A matcher that ignores seeds (MFCC in v1)
	// reports both false. Both are omitempty so an unseeded result keeps its
	// old JSON shape.
	Seeded       bool `json:"seeded,omitempty"`
	SeedFallback bool `json:"seed_fallback,omitempty"`
}

// validate rejects a job the engine would reject, before any file is opened. It
// mirrors the cheap checks in job.rs, with the same wording.
func (j Job) validate() error {
	if j.TargetPath == "" {
		return fmt.Errorf("target source is empty")
	}
	if j.DonorPath == "" {
		return fmt.Errorf("donor source is empty")
	}
	if math.IsNaN(j.SliceStartSec) || math.IsInf(j.SliceStartSec, 0) || j.SliceStartSec < 0 {
		return fmt.Errorf("slice_start_sec must be a non-negative number")
	}
	if math.IsNaN(j.SliceLenSec) || math.IsInf(j.SliceLenSec, 0) || j.SliceLenSec <= 0 {
		return fmt.Errorf("slice_len_sec must be a positive number")
	}
	if j.WindowSec != nil {
		w := *j.WindowSec
		if math.IsNaN(w) || math.IsInf(w, 0) || w <= 0 {
			return fmt.Errorf("window_sec must be a positive number")
		}
	}
	return nil
}
