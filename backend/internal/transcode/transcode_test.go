package transcode

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func requireTools(t *testing.T) {
	t.Helper()
	for _, tool := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not on PATH", tool)
		}
	}
}

func TestBuildArgsIsSinglePass(t *testing.T) {
	plan := Plan{
		Codec: CodecOpus, BitrateBPS: 160000, Channels: 2, ChannelLayout: "stereo",
		SampleRate: 48000, TempoFactor: 1.001,
	}
	args, err := BuildArgs(Request{Input: "/work/in.mka", Output: "/work/out.mka", Plan: plan, LangISO2: "pl", Title: "Polish"})
	if err != nil {
		t.Fatalf("BuildArgs: %v", err)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"-i /work/in.mka",
		"-c:a libopus",
		"-b:a 160000",
		"-ar 48000",
		"atempo=1.001000",
		"aformat=channel_layouts=stereo",
		"language=pl",
		"title=Polish",
		"-f matroska /work/out.mka",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("argv %v missing %q", args, want)
		}
	}
	if strings.Count(joined, "-i ") != 1 || strings.Count(joined, "-c:a") != 1 {
		t.Fatalf("argv is not a single encode pass: %v", args)
	}
	// Tempo must precede the layout conversion so ffmpeg applies the stretch
	// before the downmix (documented precedence, Q20).
	if strings.Index(joined, "atempo=") > strings.Index(joined, "aformat=") {
		t.Fatalf("atempo must precede aformat: %v", args)
	}
}

func TestBuildArgsRejectsKeepAndUnknown(t *testing.T) {
	if _, err := BuildArgs(Request{Input: "in", Output: "out", Plan: Plan{Codec: CodecKeep}}); !errors.Is(err, ErrInvalidPlan) {
		t.Fatalf("keep plan error = %v, want ErrInvalidPlan", err)
	}
	if _, err := BuildArgs(Request{Input: "in", Output: "out", Plan: Plan{Codec: "mp3"}}); !errors.Is(err, ErrInvalidPlan) {
		t.Fatalf("unknown codec error = %v, want ErrInvalidPlan", err)
	}
}

func TestVerify(t *testing.T) {
	want := Expect{Codec: CodecOpus, Channels: 2, DurationMS: 60000}
	if err := Verify(StreamInfo{Codec: "opus", Channels: 2, DurationMS: 60000}, want); err != nil {
		t.Fatalf("Verify = %v, want nil", err)
	}
	if err := Verify(StreamInfo{Codec: "opus", Channels: 2, DurationMS: 61000}, want); err != nil {
		t.Fatalf("1 s drift within tolerance: %v", err)
	}
	cases := []struct {
		name string
		got  StreamInfo
	}{
		{"codec", StreamInfo{Codec: "aac", Channels: 2, DurationMS: 60000}},
		{"channels", StreamInfo{Codec: "opus", Channels: 6, DurationMS: 60000}},
		{"duration", StreamInfo{Codec: "opus", Channels: 2, DurationMS: 90000}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := Verify(tc.got, want); !errors.Is(err, ErrVerify) {
				t.Fatalf("Verify = %v, want ErrVerify", err)
			}
		})
	}
}

func TestEncoderAvailable(t *testing.T) {
	requireTools(t)
	tr := New(Dependencies{})
	for _, enc := range []string{"libopus", "aac", "flac", "pcm_s16le"} {
		ok, detail := tr.EncoderAvailable(context.Background(), enc)
		if !ok {
			t.Fatalf("encoder %s unavailable: %s", enc, detail)
		}
	}
	if ok, _ := tr.EncoderAvailable(context.Background(), "definitely_not_an_encoder"); ok {
		t.Fatal("bogus encoder reported available")
	}
	if ok, _ := tr.EncoderAvailable(context.Background(), ""); ok {
		t.Fatal("empty encoder reported available")
	}
}

func TestTranscodeOpusStereoFromPCM(t *testing.T) {
	requireTools(t)
	dir := t.TempDir()
	src := filepath.Join(dir, "src.mka")
	// A 5.1 48 kHz PCM track, like a lossless vault track that a rule targets.
	if out, err := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=6:sample_rate=48000",
		"-af", "aformat=channel_layouts=5.1", "-c:a", "pcm_s16le", src).CombinedOutput(); err != nil {
		t.Fatalf("build fixture: %v: %s", err, out)
	}
	before := hashFile(t, src)
	out := filepath.Join(dir, "out.mka")

	plan := Plan{RuleIndex: 0, Codec: CodecOpus, BitrateBPS: 96000, Channels: 2, ChannelLayout: "stereo"}
	tr := New(Dependencies{})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	res, err := tr.Transcode(ctx, Request{
		Input: src, Output: out, Plan: plan, SourceChannels: 6, SourceDurationMS: 6000,
		LangISO2: "pl", Title: "Polish",
	})
	if err != nil {
		t.Fatalf("Transcode: %v", err)
	}
	if res.Codec != "opus" || res.Channels != 2 {
		t.Fatalf("result = %+v, want opus stereo", res)
	}
	// The input is never modified: transcode reads the temp folder copy only.
	if after := hashFile(t, src); after != before {
		t.Fatalf("input hash changed: %s -> %s", before, after)
	}

	// The encoded file itself carries the requested stream.
	tr2 := New(Dependencies{})
	got, err := tr2.probe(ctx, mustLookPath(t, "ffprobe"), out)
	if err != nil {
		t.Fatalf("probe output: %v", err)
	}
	if got.Codec != "opus" || got.Channels != 2 {
		t.Fatalf("probed output = %+v, want opus stereo", got)
	}
	if got.BitrateBPS == 0 {
		t.Fatalf("probed output has no bitrate: %+v", got)
	}
}

func TestBuildArgsFoldsTrimIntoOnePass(t *testing.T) {
	plan := Plan{
		Codec: CodecOpus, BitrateBPS: 160000, Channels: 2, ChannelLayout: "stereo",
		SampleRate: 48000, TempoFactor: 1.001,
	}
	args, err := BuildArgs(Request{
		Input: "/work/in.mka", Output: "/work/out.mka", Plan: plan,
		LangISO2: "pl", Title: "Polish", TrimMS: 4000,
	})
	if err != nil {
		t.Fatalf("BuildArgs: %v", err)
	}
	af := argValue(t, args, "-af")
	filters := strings.Split(af, ",")
	if got, want := filters[len(filters)-1], "atrim=duration=4.000000"; got != want {
		t.Fatalf("last filter = %q, want %q (filters %v)", got, want, filters)
	}
	if !strings.Contains(af, "atempo=1.001000") {
		t.Fatalf("argv lost the tempo filter: %q", af)
	}
	if strings.Index(af, "atempo=") > strings.Index(af, "atrim=") {
		t.Fatalf("atrim must run after atempo: %q", af)
	}
	if strings.Index(af, "aformat=") > strings.Index(af, "atrim=") {
		t.Fatalf("atrim must be the last filter, after aformat: %q", af)
	}
	joined := strings.Join(args, " ")
	if strings.Count(joined, "-i ") != 1 || strings.Count(joined, "-c:a") != 1 {
		t.Fatalf("trim must not add a second pass: %v", args)
	}
	if !strings.Contains(joined, "-c:a libopus") {
		t.Fatalf("argv missing the rule encoder: %v", args)
	}
}

func TestBuildArgsUnchangedWithoutTrim(t *testing.T) {
	plan := Plan{
		Codec: CodecOpus, BitrateBPS: 160000, Channels: 2, ChannelLayout: "stereo",
		SampleRate: 48000, TempoFactor: 1.001,
	}
	want := []string{
		"-hide_banner", "-nostdin", "-y",
		"-i", "/work/in.mka",
		"-map", "0:a:0", "-vn", "-sn", "-dn",
		"-map_metadata", "0",
		"-af", "atempo=1.001000,aformat=channel_layouts=stereo",
		"-c:a", "libopus", "-b:a", "160000", "-ar", "48000",
		"-metadata:s:a:0", "language=pl",
		"-metadata:s:a:0", "title=Polish",
		"-f", "matroska", "/work/out.mka",
	}
	got, err := BuildArgs(Request{
		Input: "/work/in.mka", Output: "/work/out.mka", Plan: plan,
		LangISO2: "pl", Title: "Polish",
	})
	if err != nil {
		t.Fatalf("BuildArgs: %v", err)
	}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("argv changed without a trim:\n got %v\nwant %v", got, want)
	}
}

// streamTagValues collects the stream metadata the argv asks ffmpeg to write,
// so a test can assert the tag without depending on where in the argv it sits.
func streamTagValues(args []string, key string) []string {
	var out []string
	for i := 0; i+1 < len(args); i++ {
		if args[i] != "-metadata:s:a:0" {
			continue
		}
		if v, ok := strings.CutPrefix(args[i+1], key+"="); ok {
			out = append(out, v)
		}
	}
	return out
}

// TestBuildArgsPrefersTheISO639TwoLetterTag pins the ingest path's tag: when
// the caller resolved the ISO 639-2/B code it is what the stream carries, and
// LangISO2 stays the fallback so the rule/mux argv does not change.
func TestBuildArgsPrefersTheISO639TwoLetterTag(t *testing.T) {
	plan := Plan{Codec: CodecOpus, BitrateBPS: 160000, Channels: 2, ChannelLayout: "stereo"}
	args, err := BuildArgs(Request{
		Input: "/work/in.mka", Output: "/work/out.mka", Plan: plan,
		LangISO3: "pol", LangISO2: "pl", Title: "Polish",
	})
	if err != nil {
		t.Fatalf("BuildArgs: %v", err)
	}
	if got := streamTagValues(args, "language"); len(got) != 1 || got[0] != "pol" {
		t.Fatalf("language tags = %v, want [pol] (argv %v)", got, args)
	}
	if got := streamTagValues(args, "title"); len(got) != 1 || got[0] != "Polish" {
		t.Fatalf("title tags = %v, want [Polish] (argv %v)", got, args)
	}

	fallback, err := BuildArgs(Request{
		Input: "/work/in.mka", Output: "/work/out.mka", Plan: plan,
		LangISO2: "pl", Title: "Polish",
	})
	if err != nil {
		t.Fatalf("BuildArgs without ISO3: %v", err)
	}
	if got := streamTagValues(fallback, "language"); len(got) != 1 || got[0] != "pl" {
		t.Fatalf("fallback language tags = %v, want [pl]", got)
	}
}

// TestBuildSegmentedArgsPrefersTheISO639TwoLetterTag: the piecewise render
// shares the metadata helper, so the archived tag is the same either way.
func TestBuildSegmentedArgsPrefersTheISO639TwoLetterTag(t *testing.T) {
	args, err := BuildSegmentedArgs(Request{
		Input: "/work/dub.mka", Output: "/work/audio.transcoded.mka",
		Plan:     Plan{Codec: CodecFLAC, ChannelLayout: "stereo", SampleRate: 48000},
		Segments: segmentedPair(),
		LangISO3: "pol", LangISO2: "pl", Title: "Polish",
	})
	if err != nil {
		t.Fatalf("BuildSegmentedArgs: %v", err)
	}
	if got := streamTagValues(args, "language"); len(got) != 1 || got[0] != "pol" {
		t.Fatalf("language tags = %v, want [pol] (argv %v)", got, args)
	}
	if got := streamTagValues(args, "title"); len(got) != 1 || got[0] != "Polish" {
		t.Fatalf("title tags = %v, want [Polish] (argv %v)", got, args)
	}
}

func TestTranscodeTrimsInOnePass(t *testing.T) {
	requireTools(t)
	dir := t.TempDir()
	src := buildTrimFixture(t, dir, "src.mka", "flac", 10)
	out := filepath.Join(dir, "out.mka")
	before := hashFile(t, src)

	var ffmpegCalls int
	tr := New(Dependencies{Run: func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if filepath.Base(name) == "ffmpeg" {
			ffmpegCalls++
		}
		return execRun(ctx, name, args...)
	}})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	res, err := tr.Transcode(ctx, Request{
		Input: src, Output: out, Plan: Plan{Codec: CodecFLAC}, TrimMS: 4000,
	})
	if err != nil {
		t.Fatalf("Transcode: %v", err)
	}
	if ffmpegCalls != 1 {
		t.Fatalf("ffmpeg invoked %d times, want exactly 1 (one pass, no second encode)", ffmpegCalls)
	}
	if res.Codec != "flac" {
		t.Fatalf("codec = %q, want flac", res.Codec)
	}
	if res.DurationMS > 4100 {
		t.Fatalf("trimmed duration = %d ms, want at most 4100 (cut 4000 + %d tolerance)",
			res.DurationMS, TrimToleranceMS)
	}
	if res.TrimmedMS < 5800 || res.TrimmedMS > 6000 {
		t.Fatalf("TrimmedMS = %d, want ~6000", res.TrimmedMS)
	}
	if !strings.Contains(strings.Join(res.Command, " "), "atrim=duration=4.000000") {
		t.Fatalf("argv does not carry the trim: %v", res.Command)
	}
	if hashFile(t, src) != before {
		t.Fatal("Transcode modified its input")
	}
}

func TestTranscodeIgnoresACutPastTheEnd(t *testing.T) {
	requireTools(t)
	dir := t.TempDir()
	src := buildTrimFixture(t, dir, "src.mka", "flac", 5)
	out := filepath.Join(dir, "out.mka")

	// A stale audio_tracks.duration_ms can produce a cut past the probed input;
	// the whole track must survive rather than be zeroed or refused.
	res, err := New(Dependencies{}).Transcode(context.Background(), Request{
		Input: src, Output: out, Plan: Plan{Codec: CodecFLAC}, TrimMS: 9000,
	})
	if err != nil {
		t.Fatalf("Transcode: %v", err)
	}
	if res.TrimmedMS != 0 {
		t.Fatalf("TrimmedMS = %d, want 0 for a cut past the end", res.TrimmedMS)
	}
	if res.DurationMS < 4900 || res.DurationMS > 5100 {
		t.Fatalf("duration = %d ms, want the whole ~5000 ms track", res.DurationMS)
	}
	if strings.Contains(strings.Join(res.Command, " "), "atrim=") {
		t.Fatalf("argv must carry no atrim for a cut past the end: %v", res.Command)
	}
}

func TestTranscodeDoesNotTrimAgainstAStaleSourceDuration(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "in.mka")
	out := filepath.Join(dir, "out.mka")

	// The input probe states no duration; audio_tracks.SourceDurationMS is the
	// stale value. It must not justify a cut: trim arithmetic is measured.
	stub := func(_ context.Context, _ string, args ...string) ([]byte, error) {
		if hasArg(args, "-show_entries") {
			dur := 0
			if args[len(args)-1] == out {
				dur = 10000
			}
			return []byte(fmt.Sprintf(
				`{"streams":[{"codec_name":"flac","codec_type":"audio","channels":2,"duration":"%.6f"}],"format":{"duration":"%.6f"}}`,
				float64(dur)/1000, float64(dur)/1000)), nil
		}
		return nil, os.WriteFile(out, []byte("x"), 0o644)
	}
	tr := New(Dependencies{FFmpegPath: "ffmpeg", FFprobePath: "ffprobe", Run: stub})
	res, err := tr.Transcode(context.Background(), Request{
		Input: in, Output: out, Plan: Plan{Codec: CodecFLAC},
		SourceDurationMS: 10000, TrimMS: 4000,
	})
	if err != nil {
		t.Fatalf("Transcode: %v", err)
	}
	if res.TrimmedMS != 0 {
		t.Fatalf("TrimmedMS = %d, want 0: a stale SourceDurationMS must not be trimmed against", res.TrimmedMS)
	}
	if strings.Contains(strings.Join(res.Command, " "), "atrim=") {
		t.Fatalf("argv must carry no atrim without a measured input duration: %v", res.Command)
	}
}

func TestTranscodeFailsWhenVerificationCannotRun(t *testing.T) {
	requireTools(t)
	dir := t.TempDir()
	plan := Plan{Codec: CodecOpus, BitrateBPS: 64000, Channels: 2, ChannelLayout: "stereo"}
	_, err := New(Dependencies{}).Transcode(context.Background(), Request{
		Input: filepath.Join(dir, "missing.mka"), Output: filepath.Join(dir, "out.mka"), Plan: plan,
	})
	if err == nil {
		t.Fatal("Transcode accepted a missing input")
	}
	if !errors.Is(err, ErrTool) {
		t.Fatalf("error = %v, want ErrTool", err)
	}
}

func hashFile(t *testing.T, path string) string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		t.Fatalf("hash %s: %v", path, err)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func mustLookPath(t *testing.T, name string) string {
	t.Helper()
	path, err := exec.LookPath(name)
	if err != nil {
		t.Fatalf("LookPath %s: %v", name, err)
	}
	return path
}
