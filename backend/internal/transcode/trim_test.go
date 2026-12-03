package transcode

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestTrimCutMSSignWithOffset(t *testing.T) {
	cases := []struct {
		name         string
		film, offset int64
		want         int64
	}{
		{"positive offset delays the dub", 600000, 2500, 597500},
		{"negative offset advances the dub", 600000, -2500, 602500},
		{"zero offset", 600000, 0, 600000},
		{"unknown film length", 0, 2500, 0},
		{"offset past the film", 600000, 700000, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := TrimCutMS(tc.film, tc.offset); got != tc.want {
				t.Fatalf("TrimCutMS(%d, %d) = %d, want %d", tc.film, tc.offset, got, tc.want)
			}
		})
	}
}

func TestTrimOverhangFloor(t *testing.T) {
	cases := []struct {
		name     string
		dub, cut int64
		want     int64
	}{
		{"overlong dub", 660000, 597500, 62500},
		{"below the floor", 598000, 597500, 0},
		{"exact fit", 597500, 597500, 0},
		{"clears the floor exactly", 598500, 597500, 1000},
		{"unknown dub length", 0, 597500, 0},
		{"unknown cut", 660000, 0, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := TrimOverhangMS(tc.dub, tc.cut); got != tc.want {
				t.Fatalf("TrimOverhangMS(%d, %d) = %d, want %d", tc.dub, tc.cut, got, tc.want)
			}
		})
	}
}

func TestTrimCopyIsLosslessStreamCopy(t *testing.T) {
	requireTools(t)
	dir := t.TempDir()
	src := buildTrimFixture(t, dir, "src.mka", "flac", 8)
	out := filepath.Join(dir, "out.mka")

	res, err := New(Dependencies{}).TrimCopy(context.Background(), TrimRequest{
		Input: src, Output: out, CutMS: 3500, LangISO2: "pl", Title: "Polish",
	})
	if err != nil {
		t.Fatalf("TrimCopy: %v", err)
	}
	if !res.Trimmed || res.Path != out {
		t.Fatalf("result = %+v, want a trimmed copy at %s", res, out)
	}
	if res.Codec != "flac" || res.Channels != 2 {
		t.Fatalf("result = %+v, want FLAC stereo", res)
	}
	if !hasArgs(res.Command, "-c", "copy") {
		t.Fatalf("argv is not a stream copy: %v", res.Command)
	}
	for _, encoder := range []string{"libopus", "aac", "flac", "pcm_s16le", "-c:a"} {
		if hasArg(res.Command, encoder) {
			t.Fatalf("argv contains encoder %q; the no-rule cut must not encode: %v", encoder, res.Command)
		}
	}

	// A stream copy re-times packets; it does not decode them. The kept prefix
	// must therefore decode bit-identically to the source.
	srcPCM := decodePCM(t, src)
	outPCM := decodePCM(t, out)
	if len(outPCM) == 0 || len(outPCM) > len(srcPCM) {
		t.Fatalf("decoded %d bytes from the cut, source has %d", len(outPCM), len(srcPCM))
	}
	if !bytes.Equal(srcPCM[:len(outPCM)], outPCM) {
		t.Fatal("the kept prefix is not bit-identical to the source")
	}
}

func TestTrimCopyLeavesAFittingDubAlone(t *testing.T) {
	requireTools(t)
	dir := t.TempDir()
	src := buildTrimFixture(t, dir, "src.mka", "flac", 5)
	for _, cut := range []int64{5000, 6000} {
		out := filepath.Join(dir, fmt.Sprintf("out-%d.mka", cut))
		res, err := New(Dependencies{}).TrimCopy(context.Background(), TrimRequest{
			Input: src, Output: out, CutMS: cut,
		})
		if err != nil {
			t.Fatalf("TrimCopy(cut %d): %v", cut, err)
		}
		if res.Trimmed || res.Path != src {
			t.Fatalf("cut %d: result = %+v, want the untouched input", cut, res)
		}
		if _, err := os.Stat(out); !os.IsNotExist(err) {
			t.Fatalf("cut %d: TrimCopy wrote an output for a fitting dub", cut)
		}
	}
}

func TestTrimCopyRejectsANonPositiveCut(t *testing.T) {
	for _, cut := range []int64{0, -1} {
		_, err := New(Dependencies{}).TrimCopy(context.Background(), TrimRequest{
			Input: "in.mka", Output: "out.mka", CutMS: cut,
		})
		if !errors.Is(err, ErrInvalidPlan) {
			t.Fatalf("cut %d: error = %v, want ErrInvalidPlan", cut, err)
		}
	}
}

func TestTrimCopyEnforcesTheUpperBound(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "in.mka")
	out := filepath.Join(dir, "out.mka")
	const inputMS, cutMS, outputMS = 8000, 5000, 6000

	stub := func(_ context.Context, _ string, args ...string) ([]byte, error) {
		if hasArg(args, "-show_entries") {
			dur := inputMS
			if args[len(args)-1] == out {
				dur = outputMS
			}
			return []byte(fmt.Sprintf(
				`{"streams":[{"codec_name":"flac","codec_type":"audio","channels":2,"duration":"%.6f"}],"format":{"duration":"%.6f"}}`,
				float64(dur)/1000, float64(dur)/1000)), nil
		}
		return nil, os.WriteFile(out, []byte("x"), 0o644)
	}
	tr := New(Dependencies{FFmpegPath: "ffmpeg", FFprobePath: "ffprobe", Run: stub})
	_, err := tr.TrimCopy(context.Background(), TrimRequest{Input: in, Output: out, CutMS: cutMS})
	if !errors.Is(err, ErrVerify) {
		t.Fatalf("error = %v, want ErrVerify for a 6 s output of a 5 s cut", err)
	}
}

func TestTrimPacketGranularity(t *testing.T) {
	requireTools(t)
	tr := New(Dependencies{})
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()

	cases := []struct {
		name    string
		encoder string
	}{
		{"flac", "flac"},
		{"pcm_s16le", "pcm_s16le"},
		{"ac3", "ac3"},
		{"opus", "libopus"},
	}
	// Mid-file cuts chosen to hit different packet alignments, including the
	// ones that measured the largest overshoot for each codec.
	cuts := []int64{2881, 3292, 3500, 4500, 4717}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if ok, detail := tr.EncoderAvailable(ctx, tc.encoder); !ok {
				t.Skipf("encoder %s unavailable on this host: %s", tc.encoder, detail)
			}
			dir := t.TempDir()
			src := buildTrimFixture(t, dir, "src.mka", tc.encoder, 10)
			out := filepath.Join(dir, "out.mka")
			for _, cutMS := range cuts {
				res, err := tr.TrimCopy(ctx, TrimRequest{Input: src, Output: out, CutMS: cutMS})
				if err != nil {
					t.Fatalf("TrimCopy(cut %d): %v", cutMS, err)
				}
				if !res.Trimmed {
					t.Fatalf("a 10 s %s source at a %d ms cut was not trimmed: %+v", tc.name, cutMS, res)
				}
				overshoot := res.AfterMS - cutMS
				if overshoot < 0 {
					overshoot = 0
				}
				t.Logf("%s: cut %d ms, got %d ms, overshoot %d ms (TrimToleranceMS %d)",
					tc.name, cutMS, res.AfterMS, overshoot, TrimToleranceMS)
				if overshoot > TrimToleranceMS {
					t.Fatalf("%s overshoots a %d ms cut by %d ms, more than TrimToleranceMS %d",
						tc.name, cutMS, overshoot, TrimToleranceMS)
				}
			}
		})
	}
}

// buildTrimFixture generates a 48 kHz stereo sine track in the codec an
// encoder name selects.
func buildTrimFixture(t *testing.T, dir, name, encoder string, seconds int) string {
	t.Helper()
	path := filepath.Join(dir, name)
	args := []string{
		"-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", fmt.Sprintf("sine=frequency=440:duration=%d:sample_rate=48000", seconds),
		"-ac", "2", "-c:a", encoder,
	}
	if encoder == "libopus" || encoder == "ac3" {
		args = append(args, "-b:a", "128k")
	}
	args = append(args, path)
	if out, err := exec.Command("ffmpeg", args...).CombinedOutput(); err != nil {
		t.Fatalf("build %s fixture: %v: %s", encoder, err, out)
	}
	return path
}

// decodePCM decodes the whole audio stream to raw s16le for a byte compare.
func decodePCM(t *testing.T, path string) []byte {
	t.Helper()
	out, err := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error",
		"-i", path, "-map", "0:a:0", "-f", "s16le", "-acodec", "pcm_s16le", "-").Output()
	if err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	return out
}

func hasArg(args []string, want string) bool {
	for _, arg := range args {
		if arg == want {
			return true
		}
	}
	return false
}

func hasArgs(args []string, first, second string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == first && args[i+1] == second {
			return true
		}
	}
	return false
}

func argValue(t *testing.T, args []string, flag string) string {
	t.Helper()
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag {
			return args[i+1]
		}
	}
	t.Fatalf("argv %v has no %s", args, flag)
	return ""
}
