package transcode

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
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

// TestDubShortfallMS pins #536's maths: the published track's end is
// dubMS + offset on the film's clock, and only a shortfall strictly past
// TrimFloorMS (1 s) is worth reporting. Exactly 1000 ms stays silent.
func TestDubShortfallMS(t *testing.T) {
	cases := []struct {
		name                    string
		filmMS, dubMS, offsetMS int64
		want                    int64
	}{
		{"short dub 853 s early", 1425000, 748256, -176256, 853000},
		{"zero offset", 1425000, 572000, 0, 853000},
		{"exactly one second", 100000, 99000, 0, 0},
		{"just over one second", 100001, 99000, 0, 1001},
		{"covering dub", 100000, 100000, 0, 0},
		{"longer dub", 100000, 101000, 0, 0},
		{"positive offset moves the end later", 100000, 90000, 20000, 0},
		{"negative offset moves the end earlier", 100000, 90000, -20000, 30000},
		{"unknown film", 0, 90000, 0, 0},
		{"unknown dub", 100000, 0, 0, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := DubShortfallMS(tc.filmMS, tc.dubMS, tc.offsetMS); got != tc.want {
				t.Fatalf("DubShortfallMS(%d, %d, %d) = %d, want %d",
					tc.filmMS, tc.dubMS, tc.offsetMS, got, tc.want)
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

func TestTrimCopyRejectsAnUnmeasurableOutput(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "in.mka")
	out := filepath.Join(dir, "out.mka")

	stub := func(_ context.Context, _ string, args ...string) ([]byte, error) {
		if hasArg(args, "-show_entries") {
			dur := 8000
			if args[len(args)-1] == out {
				dur = 0
			}
			return []byte(fmt.Sprintf(
				`{"streams":[{"codec_name":"flac","codec_type":"audio","channels":2,"duration":"%.6f"}],"format":{"duration":"%.6f"}}`,
				float64(dur)/1000, float64(dur)/1000)), nil
		}
		return nil, os.WriteFile(out, []byte("x"), 0o644)
	}
	tr := New(Dependencies{FFmpegPath: "ffmpeg", FFprobePath: "ffprobe", Run: stub})
	_, err := tr.TrimCopy(context.Background(), TrimRequest{Input: in, Output: out, CutMS: 5000})
	if !errors.Is(err, ErrVerify) {
		t.Fatalf("error = %v, want ErrVerify for a cut whose output states no duration", err)
	}
}

func TestTrimPacketGranularity(t *testing.T) {
	requireTools(t)
	tr := New(Dependencies{})
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()

	cases := []struct {
		name       string
		sampleRate int
		encoder    string
		codecArgs  []string
	}{
		{"flac_48k", 48000, "flac", []string{"-c:a", "flac", "-frame_size", "4096"}},
		{"flac_44k1", 44100, "flac", []string{"-c:a", "flac", "-frame_size", "4096"}},
		{"flac_32k", 32000, "flac", []string{"-c:a", "flac", "-frame_size", "4096"}},
		{"flac_22k05", 22050, "flac", []string{"-c:a", "flac", "-frame_size", "4096"}},
		{"pcm_s16le_48k", 48000, "pcm_s16le", []string{"-c:a", "pcm_s16le"}},
		{"ac3_48k", 48000, "ac3", []string{"-c:a", "ac3", "-b:a", "128k"}},
		{"opus_48k", 48000, "libopus", []string{"-c:a", "libopus", "-b:a", "128k"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if ok, detail := tr.EncoderAvailable(ctx, tc.encoder); !ok {
				t.Skipf("encoder %s unavailable on this host: %s", tc.encoder, detail)
			}
			dir := t.TempDir()
			src := buildTrimFixtureAt(t, dir, "src.mka", tc.sampleRate, 10, tc.codecArgs...)
			cutSec, cutMS := oneSamplePastFrameBoundary(t, src, tc.sampleRate)

			// Measure the raw copy directly: TrimCopy refuses at the bound it
			// is meant to prove, so a test that went through it could never
			// catch a too-tight TrimToleranceMS.
			out := filepath.Join(dir, "out.mka")
			raw := exec.Command("ffmpeg", "-hide_banner", "-nostdin", "-y",
				"-i", src,
				"-map", "0:a:0", "-vn", "-sn", "-dn", "-map_metadata", "0",
				"-c", "copy", "-t", fmt.Sprintf("%.6f", cutSec),
				"-f", "matroska", out)
			if b, err := raw.CombinedOutput(); err != nil {
				t.Fatalf("raw copy: %v: %s", err, b)
			}
			afterMS := probeFormatDurationMS(t, out)
			overshoot := afterMS - cutMS
			if overshoot < 0 {
				overshoot = 0
			}
			t.Logf("%s: cut %d ms, raw copy ended at %d ms, overshoot %d ms (TrimToleranceMS %d)",
				tc.name, cutMS, afterMS, overshoot, TrimToleranceMS)
			if overshoot > TrimToleranceMS {
				t.Fatalf("%s overshoots a %d ms cut by %d ms, more than TrimToleranceMS %d",
					tc.name, cutMS, overshoot, TrimToleranceMS)
			}
		})
	}
}

// TestTrimCopyAcceptsLowRateLossless is the regression the raw packet test
// cannot express: a 4096-sample FLAC frame is 128 ms at 32 kHz and 186 ms at
// 22.05 kHz, so the old 100 ms bound rejected a valid job. TrimCopy must accept
// the measured overhang, not just the constant allow it on paper.
func TestTrimCopyAcceptsLowRateLossless(t *testing.T) {
	requireTools(t)
	cases := []struct {
		name string
		rate int
	}{
		{"flac_32k", 32000},
		{"flac_22k05", 22050},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			src := buildTrimFixtureAt(t, dir, "src.mka", tc.rate, 10, "-c:a", "flac", "-frame_size", "4096")
			_, cutMS := oneSamplePastFrameBoundary(t, src, tc.rate)
			// TrimCopy's API is millisecond-granular, so step 1 ms past the
			// frame boundary: the block that starts there is still written
			// whole, which is the overhang this test needs.
			cutMS++
			out := filepath.Join(dir, "out.mka")
			res, err := New(Dependencies{}).TrimCopy(context.Background(), TrimRequest{
				Input: src, Output: out, CutMS: cutMS,
			})
			if err != nil {
				t.Fatalf("TrimCopy: %v", err)
			}
			if !res.Trimmed {
				t.Fatalf("a 10 s FLAC at a %d ms cut was not trimmed: %+v", cutMS, res)
			}
			overshoot := res.AfterMS - cutMS
			t.Logf("%s: cut %d ms, got %d ms, overshoot %d ms (TrimToleranceMS %d)",
				tc.name, cutMS, res.AfterMS, overshoot, TrimToleranceMS)
			if overshoot <= 100 {
				t.Fatalf("%s overshoot %d ms does not exercise a block past the old 100 ms bound", tc.name, overshoot)
			}
			if overshoot > TrimToleranceMS {
				t.Fatalf("%s overshoots a %d ms cut by %d ms, more than TrimToleranceMS %d",
					tc.name, cutMS, overshoot, TrimToleranceMS)
			}
		})
	}
}

func TestCheckTrimBound(t *testing.T) {
	cases := []struct {
		name    string
		gotMS   int64
		wantErr bool
	}{
		{"fits below the cut", 4800, false},
		{"at the tolerance edge", 5000 + TrimToleranceMS, false},
		{"past the tolerance", 5001 + TrimToleranceMS, true},
		{"unmeasurable output", 0, true},
		{"negative duration", -1, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := checkTrimBound(StreamInfo{DurationMS: tc.gotMS}, 5000)
			if tc.wantErr && !errors.Is(err, ErrVerify) {
				t.Fatalf("checkTrimBound(%d) = %v, want ErrVerify", tc.gotMS, err)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("checkTrimBound(%d) = %v, want nil", tc.gotMS, err)
			}
		})
	}
}

// buildTrimFixture generates a 48 kHz stereo sine track in the codec an
// encoder name selects.
func buildTrimFixture(t *testing.T, dir, name, encoder string, seconds int) string {
	t.Helper()
	codecArgs := []string{"-c:a", encoder}
	if encoder == "libopus" || encoder == "ac3" {
		codecArgs = append(codecArgs, "-b:a", "128k")
	}
	return buildTrimFixtureAt(t, dir, name, 48000, seconds, codecArgs...)
}

// buildTrimFixtureAt generates a stereo sine track at sampleRate, appending
// codecArgs after the input so a caller can pin a codec's frame size.
func buildTrimFixtureAt(t *testing.T, dir, name string, sampleRate, seconds int, codecArgs ...string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	args := []string{
		"-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", fmt.Sprintf("sine=frequency=440:duration=%d:sample_rate=%d", seconds, sampleRate),
		"-ac", "2",
	}
	args = append(args, codecArgs...)
	args = append(args, path)
	if out, err := exec.Command("ffmpeg", args...).CombinedOutput(); err != nil {
		t.Fatalf("build fixture %s: %v: %s", name, err, out)
	}
	return path
}

// oneSamplePastFrameBoundary returns a mid-file packet boundary plus one
// sample, so the packet that starts there is written whole and the copy ends
// up a full block late — the worst case the tolerance must cover.
func oneSamplePastFrameBoundary(t *testing.T, path string, sampleRate int) (float64, int64) {
	t.Helper()
	out, err := exec.Command("ffprobe", "-v", "error", "-select_streams", "a:0",
		"-show_entries", "packet=pts_time", "-of", "csv=p=0", path).Output()
	if err != nil {
		t.Fatalf("probe packets of %s: %v", path, err)
	}
	var pts []float64
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		v, err := strconv.ParseFloat(strings.TrimSpace(line), 64)
		if err != nil {
			continue
		}
		pts = append(pts, v)
	}
	if len(pts) < 5 {
		t.Fatalf("only %d timed packets in %s", len(pts), path)
	}
	boundary := pts[len(pts)/2]
	cutSec := boundary + 1.0/float64(sampleRate)
	return cutSec, int64(math.Round(cutSec * 1000))
}

func probeFormatDurationMS(t *testing.T, path string) int64 {
	t.Helper()
	out, err := exec.Command("ffprobe", "-v", "error", "-show_entries", "format=duration",
		"-of", "csv=p=0", path).Output()
	if err != nil {
		t.Fatalf("probe duration of %s: %v", path, err)
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
	if err != nil {
		t.Fatalf("parse duration of %s: %v", path, err)
	}
	return int64(math.Round(v * 1000))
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
