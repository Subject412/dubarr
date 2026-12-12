package transcode

import (
	"context"
	"fmt"
	"os"
	"strings"
)

// TrimFloorMS is the smallest overhang worth cutting, in milliseconds. A tail
// shorter than this is left alone and unreported so a near-fit job keeps
// today's audio path, mkvmerge argv and container byte-for-byte. It is the same
// floor the piecewise path uses for TailSilenceMS (ADR-0027).
const TrimFloorMS int64 = 1000

// TrimToleranceMS is how far past the requested cut a lossless stream copy may
// land. A copy re-times packets but cannot cut inside a compressed block: the
// last packet that starts before the cut is written whole, so the output ends
// up to one block late.
//
// The value is measured, not assumed. The packet-granularity test
// (TestTrimPacketGranularity) performs the raw `-c copy -t` cut on 10 s sources
// at a cut one sample past a packet boundary, across 4096-sample FLAC at 48,
// 44.1, 32 and 22.05 kHz and 48 kHz PCM/AC3/Opus, and guards this constant. On
// the reference host (ffmpeg n9.1) the measured overshoots were FLAC 85, 93,
// 128 and 186 ms respectively, PCM 21 ms, AC3 37 ms and Opus 27 ms.
//
// The bound is sized for the largest legal lossless block rather than for the
// fixture: vault FLAC commonly carries 4096-sample frames, which is 186 ms at
// 22.05 kHz, so 250 ms covers that worst case with the container's millisecond
// rounding. The mux's 1 s growth bound remains the backstop (ADR-0027).
const TrimToleranceMS int64 = 250

// TrimCutMS is the position in the staged dub copy that lands on the film's
// last frame: the amount to keep, in milliseconds. The mux corrects the head
// with mkvmerge `--sync 0:<offset_ms>` where offset_ms = t_target − t_donor, so
// content at dub time t lands at film time t + offset. The dub sample that
// lands on the film's end F is therefore t = F − offset.
//
// It returns 0 when the film length is unknown (filmMS <= 0) or the cut would
// not be positive — an offset at or past the film is a misalignment, not a
// tail, and must not truncate the whole track.
func TrimCutMS(filmMS, offsetMS int64) int64 {
	if filmMS <= 0 {
		return 0
	}
	cut := filmMS - offsetMS
	if cut <= 0 {
		return 0
	}
	return cut
}

// DubShortfallMS reports how far the published track's end falls short of the
// film's end on a constant-offset mux timeline, in milliseconds. The mux
// corrects the head with `--sync 0:<offset_ms>` where offset_ms = t_target −
// t_donor, so content at dub time t lands at film time t + offset and the
// track's end is dubMS + offset. A negative offset advances the whole track, so
// it ends earlier; a positive one delays it, so it ends later and can turn a
// short dub into a covering one.
//
// It returns 0 when either length is unknown (<= 0), when the track reaches or
// passes the film, or when the shortfall is not strictly more than
// [TrimFloorMS]. Exactly 1000 ms short stays silent: the issue's rule is "more
// than 1 s", which is the one deliberate off-by-one against [TrimOverhangMS]'s
// overhang-below-the-floor test (#536).
func DubShortfallMS(filmMS, dubMS, offsetMS int64) int64 {
	if filmMS <= 0 || dubMS <= 0 {
		return 0
	}
	short := filmMS - (dubMS + offsetMS)
	if short <= TrimFloorMS {
		return 0
	}
	return short
}

// TrimOverhangMS reports how much of a dub of dubMS runs past cutMS, in
// milliseconds, subject to [TrimFloorMS]. It returns 0 when the dub fits, when
// either length is unknown (<= 0), or when the overhang is below the floor —
// in all of those cases the job keeps today's audio path and report.
func TrimOverhangMS(dubMS, cutMS int64) int64 {
	if dubMS <= 0 || cutMS <= 0 {
		return 0
	}
	over := dubMS - cutMS
	if over < TrimFloorMS {
		return 0
	}
	return over
}

// TrimRequest is one lossless cut of the staged dub copy. Input is the
// Copy-on-Work artifact; Output must live inside the same job's temp folder
// (the caller enforces that, ADR-0002). CutMS is the amount to keep, on the
// copy's own timeline; the caller derives it with [TrimCutMS]. LangISO2/Title
// are copied onto the cut stream so the mux still sees the archived language
// even when the container does not carry it through a stream copy.
type TrimRequest struct {
	Input    string
	Output   string
	CutMS    int64
	LangISO2 string
	Title    string
}

// TrimResult describes one TrimCopy. A dub that already fits is returned
// untouched: Path is the input, Trimmed is false and no output file is written.
type TrimResult struct {
	Path     string
	Codec    string
	Channels int
	// BeforeMS is the probe's measured input length; AfterMS is the measured
	// output length.
	BeforeMS int64
	AfterMS  int64
	// Trimmed reports whether a cut was applied.
	Trimmed bool
	// Command is the exact ffmpeg argv (including argv[0]) for job logs; nil
	// when nothing was cut.
	Command []string
}

// TrimCopy cuts the staged dub copy losslessly at req.CutMS, before mkvmerge
// runs. It probes the input first; when the dub already fits (or the overhang
// is below [TrimFloorMS]) it writes nothing and returns the input unchanged.
// Otherwise it runs `ffmpeg -c copy -t`, re-probes the output and verifies the
// codec and channel count match the input and that the result is no longer
// than CutMS + [TrimToleranceMS]. A mismatch is ErrVerify and nothing is
// published.
//
// This is the no-rule path: no encoder is in the argv, only a stream copy, so
// the published prefix stays bit-identical to the vault track. When a rule
// encodes the dub anyway the cut is folded into that one pass instead (see
// [BuildArgs]).
func (t *Transcoder) TrimCopy(ctx context.Context, req TrimRequest) (TrimResult, error) {
	if strings.TrimSpace(req.Input) == "" || strings.TrimSpace(req.Output) == "" {
		return TrimResult{}, fmt.Errorf("%w: input and output are required", ErrInvalidPlan)
	}
	if req.CutMS <= 0 {
		return TrimResult{}, fmt.Errorf("%w: cut must be positive, got %d ms", ErrInvalidPlan, req.CutMS)
	}
	probeBin, err := t.ffprobe()
	if err != nil {
		return TrimResult{}, err
	}
	src, err := t.probe(ctx, probeBin, req.Input)
	if err != nil {
		return TrimResult{}, fmt.Errorf("%w: probe input: %v", ErrTool, err)
	}
	if TrimOverhangMS(src.DurationMS, req.CutMS) == 0 {
		// The dub fits (or the overhang is below the floor): leave it exactly
		// as today.
		return TrimResult{
			Path:     req.Input,
			Codec:    src.Codec,
			Channels: src.Channels,
			BeforeMS: src.DurationMS,
			AfterMS:  src.DurationMS,
		}, nil
	}

	ffmpeg, err := t.ffmpeg()
	if err != nil {
		return TrimResult{}, err
	}
	args := []string{
		"-hide_banner", "-nostdin", "-y",
		"-i", req.Input,
		"-map", "0:a:0", "-vn", "-sn", "-dn",
		"-map_metadata", "0",
	}
	args = streamMetadataArgs(args, "", req.LangISO2, req.Title)
	args = append(args,
		"-c", "copy",
		"-t", seconds(float64(req.CutMS)/1000),
		"-f", "matroska", req.Output,
	)
	if err := t.invoke(ctx, ffmpeg, args...); err != nil {
		return TrimResult{}, err
	}
	if fi, statErr := os.Stat(req.Output); statErr != nil || fi.Size() == 0 {
		return TrimResult{}, fmt.Errorf("%w: ffmpeg produced no output at %s", ErrTool, req.Output)
	}

	got, err := t.probe(ctx, probeBin, req.Output)
	if err != nil {
		return TrimResult{}, fmt.Errorf("%w: probe output: %v", ErrVerify, err)
	}
	// Verify enforces the codec/channel identity and the loose duration band;
	// checkTrimBound adds the tight upper bound that keeps the published track
	// on the film rather than merely somewhere near the cut.
	if err := Verify(got, Expect{Codec: src.Codec, Channels: src.Channels, DurationMS: req.CutMS}); err != nil {
		return TrimResult{}, err
	}
	if err := checkTrimBound(got, req.CutMS); err != nil {
		return TrimResult{}, err
	}
	return TrimResult{
		Path:     req.Output,
		Codec:    got.Codec,
		Channels: got.Channels,
		BeforeMS: src.DurationMS,
		AfterMS:  got.DurationMS,
		Trimmed:  true,
		Command:  append([]string{ffmpeg}, args...),
	}, nil
}

// checkTrimBound enforces the tight upper bound a lossless cut must satisfy:
// the measured output may overrun the cut by [TrimToleranceMS], no more, and
// it must be measurable at all. An unmeasurable output after a cut cannot be
// shown to fit, so it is ErrVerify rather than a silent pass with
// TrimmedMS 0.
func checkTrimBound(got StreamInfo, cutMS int64) error {
	if got.DurationMS <= 0 {
		return fmt.Errorf("%w: cut to %d ms but the output states no duration", ErrVerify, cutMS)
	}
	if got.DurationMS > cutMS+TrimToleranceMS {
		return fmt.Errorf("%w: trimmed to %d ms, want at most %d ms (cut %d ms + %d ms tolerance)",
			ErrVerify, got.DurationMS, cutMS+TrimToleranceMS, cutMS, TrimToleranceMS)
	}
	return nil
}
