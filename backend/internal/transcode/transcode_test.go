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

// TestResolvePlanLayout: an Opus plan with no explicit layout substitutes the
// canonical same-count layout only when the probed source layout is one libopus
// cannot encode. Everything else keeps the argv exactly as it was (#495).
func TestResolvePlanLayout(t *testing.T) {
	tests := []struct {
		name     string
		plan     Plan
		probed   string
		channels int
		want     string
		wantErr  string
	}{
		{"side 5.1 becomes 5.1", Plan{Codec: CodecOpus}, "5.1(side)", 6, "5.1", ""},
		{"5.0 side becomes 5.0", Plan{Codec: CodecOpus}, "5.0(side)", 5, "5.0", ""},
		{"6.0 becomes 5.1", Plan{Codec: CodecOpus}, "6.0", 6, "5.1", ""},
		{"7.0 becomes 6.1", Plan{Codec: CodecOpus}, "7.0", 7, "6.1", ""},
		{"7.1 wide becomes 7.1", Plan{Codec: CodecOpus}, "7.1(wide)", 8, "7.1", ""},
		{"7.1 wide-side becomes 7.1", Plan{Codec: CodecOpus}, "7.1(wide-side)", 8, "7.1", ""},
		{"4.0 becomes quad", Plan{Codec: CodecOpus}, "4.0", 4, "quad", ""},
		{"supported layout is untouched", Plan{Codec: CodecOpus}, "5.1", 6, "", ""},
		{"stereo is untouched", Plan{Codec: CodecOpus}, "stereo", 2, "", ""},
		{"unknown source layout is untouched", Plan{Codec: CodecOpus}, "", 6, "", ""},
		{"non-opus keeps the source layout", Plan{Codec: CodecAAC}, "5.1(side)", 6, "", ""},
		{"explicit supported layout is honoured", Plan{Codec: CodecOpus, ChannelLayout: "stereo"}, "5.1(side)", 6, "stereo", ""},
		{"explicit unencodable layout is refused", Plan{Codec: CodecOpus, ChannelLayout: "5.1(side)"}, "5.1", 6, "", "libopus"},
		{"no same-count opus layout", Plan{Codec: CodecOpus}, "7.1.4", 12, "", "12"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolvePlanLayout(tc.plan, tc.probed, tc.channels)
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("resolvePlanLayout = %+v, want an error naming %q", got, tc.wantErr)
				}
				if !errors.Is(err, ErrInvalidPlan) {
					t.Fatalf("error %v is not ErrInvalidPlan", err)
				}
				for _, want := range []string{tc.wantErr, "libopus"} {
					if !strings.Contains(err.Error(), want) {
						t.Fatalf("error %q does not mention %q", err, want)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("resolvePlanLayout: %v", err)
			}
			if got.ChannelLayout != tc.want {
				t.Fatalf("resolved layout = %q, want %q", got.ChannelLayout, tc.want)
			}
		})
	}
}

// side51Fixture writes a 6-channel 5.1(side) FLAC track in Matroska, the shape
// a lossless vault track has when it was extracted from a 5.1(side) source. The
// intermediate WAV carries the channel mask ffprobe needs; FLAC stores it, so
// the .mka probes as 5.1(side) exactly like the reproduction in #495.
func side51Fixture(t *testing.T, dir, name, layout string, seconds int) string {
	t.Helper()
	wav := filepath.Join(dir, "fixture.wav")
	out := filepath.Join(dir, name)
	if o, err := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", fmt.Sprintf("sine=frequency=440:duration=%d:sample_rate=48000", seconds),
		"-af", "aformat=channel_layouts="+layout, "-c:a", "pcm_s16le", wav).CombinedOutput(); err != nil {
		t.Fatalf("build fixture wav: %v: %s", err, o)
	}
	if o, err := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error", "-y",
		"-i", wav, "-c:a", "flac", out).CombinedOutput(); err != nil {
		t.Fatalf("build fixture mka: %v: %s", err, o)
	}
	return out
}

// TestTranscodeOpusNormalisesSideLayout is #495's acceptance: the default Opus
// rule (codec + bitrate, no layout) must encode a real 5.1(side) track as
// six-channel Opus 5.1 in the same one pass, leaving the input untouched.
func TestTranscodeOpusNormalisesSideLayout(t *testing.T) {
	requireTools(t)
	dir := t.TempDir()
	src := side51Fixture(t, dir, "side51.mka", "5.1(side)", 4)
	out := filepath.Join(dir, "out.mka")
	before := hashFile(t, src)

	tr := New(Dependencies{})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	res, err := tr.Transcode(ctx, Request{
		Input: src, Output: out,
		Plan:             Plan{RuleIndex: 0, Codec: CodecOpus, BitrateBPS: 128000},
		SourceChannels:   6,
		SourceDurationMS: 4000,
	})
	if err != nil {
		t.Fatalf("Transcode(opus, 5.1(side)): %v", err)
	}
	if res.Codec != "opus" || res.Channels != 6 || res.ChannelLayout != "5.1" {
		t.Fatalf("result = %+v, want opus 6 channels 5.1", res)
	}
	joined := strings.Join(res.Command, " ")
	for _, want := range []string{"-af aformat=channel_layouts=5.1", "-c:a libopus"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("argv %v missing %q", res.Command, want)
		}
	}
	if strings.Count(joined, "-i ") != 1 || strings.Count(joined, "-c:a") != 1 {
		t.Fatalf("normalisation must stay one encode pass: %v", res.Command)
	}
	if after := hashFile(t, src); after != before {
		t.Fatalf("input hash changed: %s -> %s", before, after)
	}
}

// TestTranscodeOpusLayoutFollowsProbedChannels: the canonical layout is chosen
// from the file ffprobe read, not from the stored channel count. Here the row
// says 2 channels while the artifact is a 6-channel 5.1(side) track, so the
// encode is asked for 5.1 — and Verify then surfaces the disagreement with the
// stored count instead of the encode quietly downmixing to the stale one.
func TestTranscodeOpusLayoutFollowsProbedChannels(t *testing.T) {
	tool := &fakeTool{probeMS: 6000, channels: 6, channelLayout: "5.1(side)", codec: "opus"}
	tr := New(Dependencies{FFmpegPath: "/fake/ffmpeg", FFprobePath: "/fake/ffprobe", Run: tool.run})

	_, err := tr.Transcode(context.Background(), Request{
		Input:          "/work/dub.mka",
		Output:         t.TempDir() + "/out.mka",
		Plan:           Plan{Codec: CodecOpus, BitrateBPS: 128000},
		SourceChannels: 2,
	})
	if !errors.Is(err, ErrVerify) {
		t.Fatalf("Transcode = %v, want ErrVerify for a stored count that disagrees with the probe", err)
	}
	if !strings.Contains(err.Error(), "6 channels, want 2") {
		t.Fatalf("error %q does not report the probed 6 channels against the stored 2", err)
	}
	calls := tool.ffmpegCalls()
	if len(calls) != 1 {
		t.Fatalf("ffmpeg invocations = %d, want 1: %v", len(calls), calls)
	}
	for _, want := range []string{"aformat=channel_layouts=5.1", "-c:a libopus"} {
		if !strings.Contains(calls[0], want) {
			t.Fatalf("argv %q missing %q", calls[0], want)
		}
	}
	if strings.Contains(calls[0], "channel_layouts=stereo") {
		t.Fatalf("argv normalised the layout to the stored count, not the probed one: %s", calls[0])
	}
}

// TestTranscodeOpusKeepsSupportedLayoutUntouched: a source already in an Opus
// layout must produce the argv it did before #495 — no aformat filter.
func TestTranscodeOpusKeepsSupportedLayoutUntouched(t *testing.T) {
	requireTools(t)
	dir := t.TempDir()
	src := side51Fixture(t, dir, "plain51.mka", "5.1", 3)
	out := filepath.Join(dir, "out.mka")

	res, err := New(Dependencies{}).Transcode(context.Background(), Request{
		Input: src, Output: out,
		Plan:             Plan{RuleIndex: 0, Codec: CodecOpus, BitrateBPS: 128000},
		SourceChannels:   6,
		SourceDurationMS: 3000,
	})
	if err != nil {
		t.Fatalf("Transcode(opus, 5.1): %v", err)
	}
	if strings.Contains(strings.Join(res.Command, " "), "aformat=") {
		t.Fatalf("supported layout must not add a layout filter: %v", res.Command)
	}
	if res.Channels != 6 || res.ChannelLayout != "5.1" {
		t.Fatalf("result = %+v, want 6 channels 5.1", res)
	}
}

// TestTranscodeOpusLayoutFromProbedInput uses the fake probe to model a
// 5.1(side) input and a >8-channel one without invoking ffprobe: the first
// resolves to 5.1 in the argv, the second fails with a readable ErrInvalidPlan
// instead of an ffmpeg banner.
func TestTranscodeOpusLayoutFromProbedInput(t *testing.T) {
	t.Run("side becomes 5.1", func(t *testing.T) {
		tool := &fakeTool{probeMS: 6000, channels: 6, channelLayout: "5.1(side)", codec: "opus"}
		tr := New(Dependencies{FFmpegPath: "/fake/ffmpeg", FFprobePath: "/fake/ffprobe", Run: tool.run})
		if _, err := tr.Transcode(context.Background(), Request{
			Input:  "/work/dub.mka",
			Output: t.TempDir() + "/out.mka",
			Plan:   Plan{Codec: CodecOpus, BitrateBPS: 128000},
		}); err != nil {
			t.Fatalf("Transcode: %v", err)
		}
		calls := tool.ffmpegCalls()
		if len(calls) != 1 {
			t.Fatalf("ffmpeg invocations = %d, want 1: %v", len(calls), calls)
		}
		for _, want := range []string{"aformat=channel_layouts=5.1", "-c:a libopus"} {
			if !strings.Contains(calls[0], want) {
				t.Fatalf("argv %q missing %q", calls[0], want)
			}
		}
	})

	t.Run("too many channels", func(t *testing.T) {
		tool := &fakeTool{probeMS: 6000, channels: 12, channelLayout: "7.1.4"}
		tr := New(Dependencies{FFmpegPath: "/fake/ffmpeg", FFprobePath: "/fake/ffprobe", Run: tool.run})
		_, err := tr.Transcode(context.Background(), Request{
			Input:  "/work/dub.mka",
			Output: t.TempDir() + "/out.mka",
			Plan:   Plan{Codec: CodecOpus, BitrateBPS: 128000},
		})
		if !errors.Is(err, ErrInvalidPlan) {
			t.Fatalf("Transcode = %v, want ErrInvalidPlan", err)
		}
		if !strings.Contains(err.Error(), "12 channels") || !strings.Contains(err.Error(), "libopus") {
			t.Fatalf("error %q does not name libopus and the channel count", err)
		}
		if calls := tool.ffmpegCalls(); len(calls) != 0 {
			t.Fatalf("an unencodable plan still invoked ffmpeg: %v", calls)
		}
	})
}

// TestTranscodeOpusRejectsExplicitUnencodableLayout: validation catches this at
// save time, so the encode path must refuse it defensively, before any tool.
func TestTranscodeOpusRejectsExplicitUnencodableLayout(t *testing.T) {
	tool := &fakeTool{probeMS: 6000, channels: 6, channelLayout: "5.1(side)"}
	tr := New(Dependencies{FFmpegPath: "/fake/ffmpeg", FFprobePath: "/fake/ffprobe", Run: tool.run})
	_, err := tr.Transcode(context.Background(), Request{
		Input:  "/work/dub.mka",
		Output: t.TempDir() + "/out.mka",
		Plan:   Plan{Codec: CodecOpus, ChannelLayout: "5.1(side)"},
	})
	if !errors.Is(err, ErrInvalidPlan) {
		t.Fatalf("Transcode = %v, want ErrInvalidPlan", err)
	}
	if calls := tool.ffmpegCalls(); len(calls) != 0 {
		t.Fatalf("an unencodable explicit layout still invoked ffmpeg: %v", calls)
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

// TestInvokeErrorKeepsTheToolTail pins #496 at the transcode wrapper: the
// stored reason must be the cause ffmpeg printed, not the input banner.
func TestInvokeErrorKeepsTheToolTail(t *testing.T) {
	out := strings.Join([]string{
		"Input #0, matroska,webm, from 'dub.mka':",
		"  Duration: 01:00:00.00, start: 0.000000, bitrate: 1536 kb/s",
		"  Stream #0:0(pol): Audio: pcm_s24le, 48000 Hz, 5.1(side), s32 (24 bit)",
		"Stream mapping:",
		"  Stream #0:0 -> #0:0 (pcm_s24le (native) -> opus (libopus))",
		"Press [q] to stop, [?] for help",
		"[aost#0:0/libopus] [enc:libopus] Could not open encoder before EOF",
		"[aost#0:0/libopus] Task finished with error code: -22 (Invalid argument)",
		"[aost#0:0/libopus] Terminating thread with return code -22 (Invalid argument)",
		"Conversion failed!",
	}, "\n")
	tr := New(Dependencies{
		FFmpegPath: "/fake/ffmpeg",
		Run: func(context.Context, string, ...string) ([]byte, error) {
			return []byte(out), errors.New("exit status 234")
		},
	})
	err := tr.invoke(context.Background(), "/fake/ffmpeg", "-i", "dub.mka")
	if !errors.Is(err, ErrTool) {
		t.Fatalf("invoke error = %v, want ErrTool", err)
	}
	for _, want := range []string{"Could not open encoder before EOF", "Invalid argument", "Conversion failed!"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q should carry %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "Input #0") {
		t.Errorf("error %q should not lead with the banner", err)
	}
}
