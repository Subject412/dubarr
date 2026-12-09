package transcode

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// segmentedPair is the two-segment render the argv tests pin: a 20-minute
// opening run and a 15-minute run after the cut deleted 2 s of the dub. It
// tiles the target timeline from 0 — the only shape [BuildSegmentedArgs]
// accepts, because concat places the first piece at the track's start and
// stacks the rest behind it.
func segmentedPair() []Segment {
	return []Segment{
		{StartSec: 0, EndSec: 1200, OffsetMS: 800},
		{StartSec: 1200, EndSec: 2100, OffsetMS: 2800},
	}
}

// TestBuildSegmentedArgsRendersTrimDelayAndConcat pins the one-pass filtergraph:
// one atrim/adelay/apad chain per segment, one concat, one mapping.
func TestBuildSegmentedArgsRendersTrimDelayAndConcat(t *testing.T) {
	plan := Plan{Codec: CodecFLAC, ChannelLayout: "stereo", SampleRate: 48000}
	args, err := BuildSegmentedArgs(Request{
		Input:    "/work/dub.mka",
		Output:   "/work/audio.transcoded.mka",
		Plan:     plan,
		Segments: segmentedPair(),
	})
	if err != nil {
		t.Fatalf("BuildSegmentedArgs: %v", err)
	}
	joined := strings.Join(args, " ")
	// Positions are target-timeline seconds shifted back by the segment's own
	// offset: 0 - 0.8 = -0.8 in the dub, so the opening run needs 800 ms of lead
	// silence and reads the dub from 0 to 1199.2. The cut deleted 2 s, so the
	// run after it would raw-start at 1200 - 2.8 = 1197.2 — before the opening
	// run's source end. Those samples were already emitted once, so that span
	// becomes 2 s of lead silence and the trim resumes at 1199.2 (#313).
	for _, want := range []string{
		"atrim=start=0.000000:end=1199.200000",
		"atrim=start=1199.200000:end=2097.200000",
		"asetpts=PTS-STARTPTS",
		"aformat=sample_fmts=fltp:channel_layouts=stereo",
		"aresample=48000",
		"adelay=delays=800:all=1",
		"adelay=delays=2000:all=1",
		"apad=whole_dur=1200.000000",
		"apad=whole_dur=900.000000",
		"atrim=duration=1200.000000",
		"atrim=duration=900.000000",
		"concat=n=2:v=0:a=1[out]",
		"-map [out]",
		"-c:a flac",
		"-ar 48000",
		"-f matroska /work/audio.transcoded.mka",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("argv %v missing %q", args, want)
		}
	}
	if got := strings.Count(joined, "atrim=start="); got != 2 {
		t.Fatalf("argv has %d atrim=start= branches, want 2: %v", got, args)
	}
	if got := strings.Count(joined, "adelay="); got != 2 {
		t.Fatalf("argv has %d adelay branches, want 2: %v", got, args)
	}
	if got := strings.Count(joined, "concat="); got != 1 {
		t.Fatalf("argv has %d concat filters, want exactly 1: %v", got, args)
	}
	if got := strings.Count(joined, "-map [out]"); got != 1 {
		t.Fatalf("argv maps the concat output %d times, want 1: %v", got, args)
	}
	// One input, one encode: the whole point of the slice (ADR-0010).
	if got := strings.Count(joined, "-i "); got != 1 {
		t.Fatalf("argv has %d inputs, want 1: %v", got, args)
	}
	if got := strings.Count(joined, "-c:a"); got != 1 {
		t.Fatalf("argv has %d audio encoders, want 1: %v", got, args)
	}
}

// atrimSpan is one branch's source window, parsed out of the filtergraph.
type atrimSpan struct {
	startMS float64
	endMS   float64
}

// atrimSpanRE matches the per-branch source window. It deliberately ignores
// `atrim=duration=`: that filter trims the branch's output to its length, while
// this one selects which samples of the dub the branch reads.
var atrimSpanRE = regexp.MustCompile(`atrim=start=([0-9.]+):end=([0-9.]+)`)

// sourceSpans returns each branch's source window in plan order.
func sourceSpans(t *testing.T, argv []string) []atrimSpan {
	t.Helper()
	matches := atrimSpanRE.FindAllStringSubmatch(strings.Join(argv, " "), -1)
	spans := make([]atrimSpan, 0, len(matches))
	for _, m := range matches {
		start, err := strconv.ParseFloat(m[1], 64)
		if err != nil {
			t.Fatalf("parse atrim start %q: %v", m[1], err)
		}
		end, err := strconv.ParseFloat(m[2], 64)
		if err != nil {
			t.Fatalf("parse atrim end %q: %v", m[2], err)
		}
		spans = append(spans, atrimSpan{startMS: start * 1000, endMS: end * 1000})
	}
	return spans
}

// assertNoSourceReplay proves the render never emits a source sample twice:
// every branch starts at or after the previous branch's source end, within the
// tiling tolerance. A deletion must fill its hole with lead silence, not replay
// the dub (ADR-0020, #313).
func assertNoSourceReplay(t *testing.T, argv []string, wantBranches int) {
	t.Helper()
	spans := sourceSpans(t, argv)
	if len(spans) != wantBranches {
		t.Fatalf("parsed %d source windows, want %d: %v", len(spans), wantBranches, argv)
	}
	for i := 1; i < len(spans); i++ {
		if spans[i].startMS < spans[i-1].endMS-segmentTilingToleranceMS {
			t.Fatalf("segment %d replays source [%v, %v] ms already emitted by segment %d ending at %v ms: %v",
				i+1, spans[i].startMS, spans[i].endMS, i, spans[i-1].endMS, argv)
		}
	}
}

// TestBuildSegmentedArgsFillsACutWithSilence pins the #313 render contract: a
// re-cut shifts the source window at a join, and the render may only move it
// forward. A deletion (a positive offset step) would replay the previous run's
// tail, so it is clamped to that end and the skipped span becomes lead silence
// through the existing adelay. An insertion (a negative step) starts after the
// previous source end, so the donor span in between is simply not emitted.
func TestBuildSegmentedArgsFillsACutWithSilence(t *testing.T) {
	plan := Plan{Codec: CodecFLAC, ChannelLayout: "stereo", SampleRate: 48000}
	cases := []struct {
		name     string
		segments []Segment
		wants    []string
	}{
		{
			// 800 -> 2800 ms: the cut deleted 2 s, so the raw second window
			// (1197.2) begins inside the first (ends 1199.2). The 2 s overlap
			// becomes lead silence; the windows touch at 1199.2.
			name: "deletion fills the hole with lead silence",
			segments: []Segment{
				{StartSec: 0, EndSec: 1200, OffsetMS: 800},
				{StartSec: 1200, EndSec: 2100, OffsetMS: 2800},
			},
			wants: []string{
				"atrim=start=0.000000:end=1199.200000",
				"atrim=start=1199.200000:end=2097.200000",
				"adelay=delays=800:all=1",
				"adelay=delays=2000:all=1",
			},
		},
		{
			// 2800 -> 800 ms: an insertion. The raw second window starts at
			// 1199.2, after the first one's source end, so the 2 s donor span in
			// between is dropped — not repeated and not padded.
			name: "insertion drops the extra donor span",
			segments: []Segment{
				{StartSec: 0, EndSec: 1200, OffsetMS: 2800},
				{StartSec: 1200, EndSec: 2100, OffsetMS: 800},
			},
			wants: []string{
				"atrim=start=0.000000:end=1197.200000",
				"atrim=start=1199.200000:end=2099.200000",
				"adelay=delays=2800:all=1",
				"adelay=delays=0:all=1",
			},
		},
		{
			// 2500 -> 3000 ms: a 0.5 s deletion, not a whole second. The 500 ms
			// overlap becomes 500 ms of lead silence.
			name: "smaller overlap becomes lead silence",
			segments: []Segment{
				{StartSec: 0, EndSec: 60, OffsetMS: 2500},
				{StartSec: 60, EndSec: 160, OffsetMS: 3000},
			},
			wants: []string{
				"atrim=start=57.500000:end=157.000000",
				"adelay=delays=500:all=1",
			},
		},
		{
			// A run that moved entirely inside the previous source span reads
			// nothing: its full length is silence and the source end does not
			// move backwards.
			name: "a window inside the previous span becomes silence",
			segments: []Segment{
				{StartSec: 0, EndSec: 1200, OffsetMS: 800},
				{StartSec: 1200, EndSec: 1300, OffsetMS: 200000},
			},
			wants: []string{
				"atrim=start=1199.200000:end=1199.200000",
				"adelay=delays=199200:all=1",
				"apad=whole_dur=100.000000",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			args, err := BuildSegmentedArgs(Request{
				Input:    "/work/dub.mka",
				Output:   "/work/out.mka",
				Plan:     plan,
				Segments: tc.segments,
			})
			if err != nil {
				t.Fatalf("BuildSegmentedArgs: %v", err)
			}
			joined := strings.Join(args, " ")
			for _, want := range tc.wants {
				if !strings.Contains(joined, want) {
					t.Fatalf("argv %v missing %q", args, want)
				}
			}
			assertNoSourceReplay(t, args, len(tc.segments))
			// The fix must not buy a hole with a second input or a second
			// encode: one input, one encoder, one concat (ADR-0010).
			if got := strings.Count(joined, "-i "); got != 1 {
				t.Fatalf("argv has %d inputs, want 1: %v", got, args)
			}
			if got := strings.Count(joined, "-c:a"); got != 1 {
				t.Fatalf("argv has %d audio encoders, want 1: %v", got, args)
			}
			if got := strings.Count(joined, "concat="); got != 1 {
				t.Fatalf("argv has %d concat filters, want exactly 1: %v", got, args)
			}
		})
	}
}

// TestBuildSegmentedArgsClampsAtTheEdges: a segment the dub does not cover
// becomes silence of exactly the right length — lead silence for a negative
// source start, trailing silence for a window past the dub's end. The plan
// still tiles the target timeline (0 -> 60 -> 160 s); the dub is only 120 s
// long, so the last run's second half is silence.
func TestBuildSegmentedArgsClampsAtTheEdges(t *testing.T) {
	plan := Plan{Codec: CodecFLAC, ChannelLayout: "stereo", SampleRate: 48000}
	args, err := BuildSegmentedArgs(Request{
		Input:            "/work/dub.mka",
		Output:           "/work/out.mka",
		Plan:             plan,
		SourceDurationMS: 120000,
		Segments: []Segment{
			// 2.5 s of the dub does not exist yet: the film starts before it.
			{StartSec: 0, EndSec: 60, OffsetMS: 2500},
			// The dub ends at 120 s; this run needs 40 s past it.
			{StartSec: 60, EndSec: 160, OffsetMS: 0},
		},
	})
	if err != nil {
		t.Fatalf("BuildSegmentedArgs: %v", err)
	}
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "atrim=start=0.000000:end=57.500000") {
		t.Fatalf("negative source start not clamped to the dub's first sample: %v", args)
	}
	if !strings.Contains(joined, "adelay=delays=2500:all=1") {
		t.Fatalf("negative source start did not become 2500 ms of lead silence: %v", args)
	}
	// The second run ends 40 s past the dub: the trim stops at the duration and
	// apad produces the rest of the segment as silence.
	if !strings.Contains(joined, "atrim=start=60.000000:end=120.000000") {
		t.Fatalf("window past the dub's end not clamped to the duration: %v", args)
	}
	if !strings.Contains(joined, "apad=whole_dur=100.000000") {
		t.Fatalf("window past the dub's end not padded to its segment length: %v", args)
	}
}

// TestBuildSegmentedArgsRejectsAGap is the render's half of the tiling rule:
// concat stacks the pieces back to back in plan order and knows nothing about
// absolute time, so a plan with a hole would splice the film together and pull
// everything after the hole earlier by the length of the hole. There is no
// filtergraph that could notice, so the plan is refused instead.
func TestBuildSegmentedArgsRejectsAGap(t *testing.T) {
	req := Request{
		Input:  "/work/dub.mka",
		Output: "/work/out.mka",
		Plan:   Plan{Codec: CodecFLAC},
		Segments: []Segment{
			{StartSec: 0, EndSec: 1200, OffsetMS: 800},
			// 10 s of film are missing between the two runs.
			{StartSec: 1210, EndSec: 2100, OffsetMS: 2800},
		},
	}
	if _, err := BuildSegmentedArgs(req); !errors.Is(err, ErrInvalidPlan) {
		t.Fatalf("BuildSegmentedArgs = %v, want ErrInvalidPlan for a plan with a gap", err)
	}
}

// TestBuildSegmentedArgsRejectsANonZeroStart pins the case that used to shift a
// whole published track: the opening checkpoints fell below the quality floor
// (a quiet or fade-in opening is enough), so the plan began at the first kept
// window — 45 s into the film. concat would place that run at time 0, the
// published track would be 45 s early, and the worker would still record a sync
// offset of 0 because nothing here disagreed. It disagrees now.
func TestBuildSegmentedArgsRejectsANonZeroStart(t *testing.T) {
	req := Request{
		Input:  "/work/dub.mka",
		Output: "/work/out.mka",
		Plan:   Plan{Codec: CodecFLAC},
		Segments: []Segment{
			{StartSec: 45, EndSec: 1215, OffsetMS: 800},
			{StartSec: 1215, EndSec: 2115, OffsetMS: 2800},
		},
	}
	if _, err := BuildSegmentedArgs(req); !errors.Is(err, ErrInvalidPlan) {
		t.Fatalf("BuildSegmentedArgs = %v, want ErrInvalidPlan for a plan that starts at 45 s", err)
	}
}

// TestBuildSegmentedArgsRejectsAPlanShortOfTheTarget: when the caller knows how
// long the target track is, the plan's last edge must reach it. A plan that
// ends early renders a track that stops before the film, which is exactly the
// truncation the verification would otherwise inherit from the plan itself.
func TestBuildSegmentedArgsRejectsAPlanShortOfTheTarget(t *testing.T) {
	req := Request{
		Input:  "/work/dub.mka",
		Output: "/work/out.mka",
		Plan:   Plan{Codec: CodecFLAC},
		// The segments stop at 2100 s; the film is 2400 s long.
		TargetDurationMS: 2400000,
		Segments:         segmentedPair(),
	}
	if _, err := BuildSegmentedArgs(req); !errors.Is(err, ErrInvalidPlan) {
		t.Fatalf("BuildSegmentedArgs = %v, want ErrInvalidPlan for a plan short of the target", err)
	}
	// The same plan against its own total is accepted: without a known target
	// length the segments are the only statement of how long the render is.
	req.TargetDurationMS = 0
	if _, err := BuildSegmentedArgs(req); err != nil {
		t.Fatalf("BuildSegmentedArgs = %v, want the tiling plan accepted without a target length", err)
	}
}

func TestSegmentsTotalMSIsTheSum(t *testing.T) {
	// 1200 s + 900 s of film time, reported in milliseconds.
	if got, want := SegmentsTotalMS(segmentedPair()), int64(2100000); got != want {
		t.Fatalf("SegmentsTotalMS = %d, want %d", got, want)
	}
	// A zero-length segment contributes nothing rather than shifting the
	// expected duration.
	if got := SegmentsTotalMS([]Segment{{StartSec: 10, EndSec: 10}, {StartSec: 0, EndSec: 1}}); got != 1000 {
		t.Fatalf("SegmentsTotalMS with an empty segment = %d, want 1000", got)
	}
	if got := SegmentsTotalMS(nil); got != 0 {
		t.Fatalf("SegmentsTotalMS(nil) = %d, want 0", got)
	}
}

// TestSegmentsTotalMSIsMilliseconds pins the unit of the contract: segments are
// seconds of film time, the total is milliseconds. A one-segment plan of 1.5 s
// must report 1500, not 1 or 1.5.
func TestSegmentsTotalMSIsMilliseconds(t *testing.T) {
	if got, want := SegmentsTotalMS([]Segment{{StartSec: 0, EndSec: 1.5}}), int64(1500); got != want {
		t.Fatalf("SegmentsTotalMS(1.5 s) = %d, want %d ms", got, want)
	}
	// Two segments: 1.5 s + 2.5 s = 4 s = 4000 ms.
	if got, want := SegmentsTotalMS([]Segment{
		{StartSec: 0, EndSec: 1.5},
		{StartSec: 1.5, EndSec: 4},
	}), int64(4000); got != want {
		t.Fatalf("SegmentsTotalMS(1.5 s + 2.5 s) = %d, want %d ms", got, want)
	}
}

// fakeTool stands in for ffmpeg and ffprobe: it records every invocation,
// reports a probed duration per path, and creates the file ffmpeg was asked for
// so the existence check passes without running anything.
type fakeTool struct {
	calls []string
	// probeMS is the duration every path without an override reports.
	probeMS int64
	// byPath overrides the duration for one path, so a test can make the dub
	// longer than the cut track rendered from it.
	byPath map[string]int64
	// channels and channelLayout describe the probed audio stream. Both are
	// optional: channels defaults to the layout's count (2 without one) and an
	// empty layout reports none, so existing tests keep their probe.
	channels      int
	channelLayout string
	// codec is the probed codec_name; empty reports flac, what the existing
	// tests encode to.
	codec string
}

func (f *fakeTool) run(_ context.Context, name string, args ...string) ([]byte, error) {
	f.calls = append(f.calls, name+" "+strings.Join(args, " "))
	if strings.HasSuffix(name, "ffprobe") {
		ms := f.probeMS
		if len(args) > 0 {
			if override, ok := f.byPath[args[len(args)-1]]; ok {
				ms = override
			}
		}
		channels := f.channels
		if channels == 0 && f.channelLayout != "" {
			channels = LayoutChannels[f.channelLayout]
		}
		if channels == 0 {
			channels = 2
		}
		codec := f.codec
		if codec == "" {
			codec = "flac"
		}
		return []byte(fmt.Sprintf(
			`{"streams":[{"codec_name":%q,"codec_type":"audio","channels":%d,"channel_layout":%q,"duration":"%.3f"}],"format":{}}`,
			codec, channels, f.channelLayout, float64(ms)/1000)), nil
	}
	// ffmpeg: the output path is the last argv element.
	if len(args) == 0 {
		return nil, errors.New("ffmpeg called without arguments")
	}
	if err := os.WriteFile(args[len(args)-1], []byte("encoded"), 0o600); err != nil {
		return nil, err
	}
	return nil, nil
}

func (f *fakeTool) ffmpegCalls() []string {
	var out []string
	for _, c := range f.calls {
		if strings.HasPrefix(c, "/fake/ffmpeg ") {
			out = append(out, c)
		}
	}
	return out
}

func segmentedRequest() Request {
	return Request{
		Input:  "/work/dub.mka",
		Output: "/tmp/out.mka",
		Plan:   Plan{RuleIndex: NoRule, Codec: CodecFLAC, ChannelLayout: "stereo", SampleRate: 48000},
		Segments: []Segment{
			{StartSec: 0, EndSec: 3000, OffsetMS: 0},
			{StartSec: 3000, EndSec: 6000, OffsetMS: 0},
		},
	}
}

// TestSegmentedEncodeIsOnePass: three segments, one ffmpeg invocation.
func TestSegmentedEncodeIsOnePass(t *testing.T) {
	// The three runs add up to 9000 s of film time, so the fake probe reports
	// 9 000 000 ms.
	tool := &fakeTool{probeMS: 9000000}
	tr := New(Dependencies{FFmpegPath: "/fake/ffmpeg", FFprobePath: "/fake/ffprobe", Run: tool.run})

	req := segmentedRequest()
	req.Output = t.TempDir() + "/out.mka"
	req.Segments = []Segment{
		{StartSec: 0, EndSec: 3000, OffsetMS: 0},
		{StartSec: 3000, EndSec: 6000, OffsetMS: 500},
		{StartSec: 6000, EndSec: 9000, OffsetMS: 1200},
	}
	if _, err := tr.Transcode(context.Background(), req); err != nil {
		t.Fatalf("Transcode: %v", err)
	}
	calls := tool.ffmpegCalls()
	if len(calls) != 1 {
		t.Fatalf("ffmpeg invocations = %d, want exactly 1 for 3 segments: %v", len(calls), calls)
	}
	if !strings.Contains(calls[0], "concat=n=3:v=0:a=1[out]") {
		t.Fatalf("the single invocation does not concatenate all 3 segments: %s", calls[0])
	}
}

// TestSegmentedEncodeVerifiesTheSegmentsTotal proves the verification compares
// the output against what the segments add up to, not against the input's
// duration: the segments ask for 6000 s (6 000 000 ms) while the fake probe
// reports only 20 s for the input.
func TestSegmentedEncodeVerifiesTheSegmentsTotal(t *testing.T) {
	req := segmentedRequest()
	req.Output = t.TempDir() + "/out.mka"
	// The input is probed as 20 s on purpose: using it as the expected duration
	// would reject the correct 6000 s render by a wide margin.
	tool := &fakeTool{
		probeMS: 6000000,
		byPath:  map[string]int64{req.Input: 20000},
	}
	tr := New(Dependencies{FFmpegPath: "/fake/ffmpeg", FFprobePath: "/fake/ffprobe", Run: tool.run})

	res, err := tr.Transcode(context.Background(), req)
	if err != nil {
		t.Fatalf("Transcode rejected a render that matches SegmentsTotalMS: %v", err)
	}
	if res.DurationMS != 6000000 {
		t.Fatalf("result duration = %d ms, want the probed 6000000", res.DurationMS)
	}
}

// TestSegmentedEncodeVerifiesAgainstTheTargetLength: when the caller knows how
// long the target track is, that number — not the plan's own total — is what a
// segmented render must match. The two agree on a tiled plan, which is the
// point: the comparison now measures the render against the film instead of
// against the plan that produced it, so a short render still fails.
func TestSegmentedEncodeVerifiesAgainstTheTargetLength(t *testing.T) {
	req := segmentedRequest()
	req.Output = t.TempDir() + "/out.mka"
	req.TargetDurationMS = 6000000
	tool := &fakeTool{
		probeMS: 4500000,
		byPath:  map[string]int64{req.Input: 20000},
	}
	tr := New(Dependencies{FFmpegPath: "/fake/ffmpeg", FFprobePath: "/fake/ffprobe", Run: tool.run})

	if _, err := tr.Transcode(context.Background(), req); !errors.Is(err, ErrVerify) {
		t.Fatalf("Transcode = %v, want ErrVerify for a render short of the target track", err)
	}
}

// TestSegmentedEncodeUsesTheResolvedPlanLayout: the piecewise render receives
// the plan Transcode resolved, not the caller's raw one. An Opus rule with no
// layout over a 5.1(side) source must carry the normalised 5.1 on every concat
// branch, still in one pass (#495).
func TestSegmentedEncodeUsesTheResolvedPlanLayout(t *testing.T) {
	req := segmentedRequest()
	req.Output = t.TempDir() + "/out.mka"
	req.Plan = Plan{Codec: CodecOpus, BitrateBPS: 128000}
	tool := &fakeTool{probeMS: 6000000, channels: 6, channelLayout: "5.1(side)", codec: "opus"}
	tr := New(Dependencies{FFmpegPath: "/fake/ffmpeg", FFprobePath: "/fake/ffprobe", Run: tool.run})

	res, err := tr.Transcode(context.Background(), req)
	if err != nil {
		t.Fatalf("Transcode: %v", err)
	}
	joined := strings.Join(res.Command, " ")
	// One branch per segment, each converting to the layout the probe resolved.
	if got := strings.Count(joined, "aformat=sample_fmts=fltp:channel_layouts=5.1"); got != 2 {
		t.Fatalf("argv has %d normalised branches, want 2: %v", got, res.Command)
	}
	if strings.Contains(joined, "5.1(side)") {
		t.Fatalf("argv still carries the unencodable 5.1(side) layout: %v", res.Command)
	}
	// One input, one encode: the point of the piecewise render (ADR-0010).
	if got := strings.Count(joined, "-i "); got != 1 {
		t.Fatalf("argv has %d inputs, want 1: %v", got, res.Command)
	}
	if got := strings.Count(joined, "-c:a"); got != 1 {
		t.Fatalf("argv has %d audio encoders, want 1: %v", got, res.Command)
	}
	if !strings.Contains(joined, "-c:a libopus") {
		t.Fatalf("argv does not encode to libopus: %v", res.Command)
	}
}

func TestSegmentedEncodeFailsWhenTheRenderIsShort(t *testing.T) {
	req := segmentedRequest()
	req.Output = t.TempDir() + "/out.mka"
	// 1500 s short of the 6000 s the segments ask for, and far short of the
	// input's probed duration.
	tool := &fakeTool{
		probeMS: 4500000,
		byPath:  map[string]int64{req.Input: 20000},
	}
	tr := New(Dependencies{FFmpegPath: "/fake/ffmpeg", FFprobePath: "/fake/ffprobe", Run: tool.run})

	if _, err := tr.Transcode(context.Background(), req); !errors.Is(err, ErrVerify) {
		t.Fatalf("Transcode = %v, want ErrVerify for a render short of SegmentsTotalMS", err)
	}
}

// TestBuildSegmentedArgsRejectsUnusableRequests: a segmented render is always an
// encode, always has at least one segment, and never carries a tempo factor
// (the graph places absolute positions; a stretch would move them).
func TestBuildSegmentedArgsRejectsUnusableRequests(t *testing.T) {
	base := Request{Input: "/work/in.mka", Output: "/work/out.mka", Segments: segmentedPair()}
	cases := []struct {
		name string
		req  Request
	}{
		{"keep plan", func() Request { r := base; r.Plan = Plan{Codec: CodecKeep}; return r }()},
		{"no segments", func() Request { r := base; r.Plan = Plan{Codec: CodecFLAC}; r.Segments = nil; return r }()},
		{"empty segment", func() Request {
			r := base
			r.Plan = Plan{Codec: CodecFLAC}
			r.Segments = []Segment{{StartSec: 0, EndSec: 10}, {StartSec: 10, EndSec: 10}}
			return r
		}()},
		{"tempo factor", func() Request {
			r := base
			r.Plan = Plan{Codec: CodecFLAC, TempoFactor: 0.95904}
			return r
		}()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := BuildSegmentedArgs(tc.req); !errors.Is(err, ErrInvalidPlan) {
				t.Fatalf("BuildSegmentedArgs = %v, want ErrInvalidPlan", err)
			}
		})
	}
}
