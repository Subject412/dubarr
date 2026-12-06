package acceptance

// P6 (#261, ADR-0031) — a compressed reference must not move the answer.
//
// A `reference` vault row may be encoded to Opus at ingest. It is kept only as
// a timing reference, so the one thing that must survive the encode is time:
// the Opus pre-skip/encoder delay has to be trimmed by the decoder instead of
// arriving as an offset. Two layers prove it, neither of which needs a media
// fixture to compile:
//
//   - TestReferenceOpusPreSkipWithinOneSample is the cheap, always-available
//     guard. It synthesises a deterministic 7.1 PCM source with ffmpeg, encodes
//     it with the exact P3 plan ([transcode.Plan]: Opus, 96 kbps, 2 ch, 48 kHz),
//     decodes both sides to the engine's mono 8 kHz analysis rate and
//     cross-correlates them with [correlate.Analyze]. The peak must sit within
//     one analysis sample (0.125 ms). This runs under `go test ./...` wherever
//     ffmpeg has libopus.
//
//   - TestReferenceOpusSameAnswer is the real 7.1 donor comparison. It is
//     opt-in (`DUBARR_REFERENCE_OPUS_DONOR`) because it needs a real multi-
//     channel file that is not in the repository. It archives the same donor
//     twice — a lossless reference and the P3 Opus encode — and runs the real
//     sync engine against the same target and checkpoint plan for both. Shape,
//     verdict, technique winners, per-checkpoint offsets and the published
//     offset must agree within the existing cross-path tolerance
//     ([windowedCrossPathOffsetMS], 1.5 ms). The stored Opus row is checked too.
//
// # Mutations this is meant to catch
//
// Encoding the reference before the timeline is trimmed, or dropping the
// Matroska CodecDelay so libopus's pre-skip is played as audio, moves the Opus
// correlation by ~6.5 ms (roughly 52 samples at 8 kHz) and turns the synthetic
// bound red before anyone runs the 7.1 fixture. Changing the 7.1 -> stereo
// downmix to drop channels rather than mix them moves the real comparison.
//
// # Skipping
//
// The synthetic guard skips only when ffmpeg/ffprobe are absent (or the ffmpeg
// build has no libopus). The real comparison skips without its env var, exactly
// like the rest of this suite does without testfiles/.

import (
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Subject412/dubarr/backend/internal/analyze"
	"github.com/Subject412/dubarr/backend/internal/dsp/correlate"
	"github.com/Subject412/dubarr/backend/internal/probe"
	"github.com/Subject412/dubarr/backend/internal/reflang"
	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
	syncengine "github.com/Subject412/dubarr/backend/internal/sync"
	"github.com/Subject412/dubarr/backend/internal/syncjob"
	"github.com/Subject412/dubarr/backend/internal/transcode"
	"github.com/Subject412/dubarr/backend/internal/vault"
)

// referenceOpusPlan is the exact ingest encode P3 applies to a reference-only
// track. It is repeated here rather than imported from extract because the
// acceptance test pins the plan the product must keep shipping; a change to the
// product plan is meant to be visible here.
func referenceOpusPlan() transcode.Plan {
	return transcode.Plan{
		Codec:         transcode.CodecOpus,
		BitrateBPS:    96000,
		Channels:      2,
		ChannelLayout: "stereo",
		SampleRate:    48000,
	}
}

// TestReferenceOpusPreSkipWithinOneSample proves ffmpeg/libopus encodes a 7.1
// source onto the same timeline it came from: after decoding both sides at the
// 8 kHz analysis rate, the correlation peak is within one sample of zero.
func TestReferenceOpusPreSkipWithinOneSample(t *testing.T) {
	requireFFmpeg(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	transcoder := transcode.New(transcode.Dependencies{})
	if ok, detail := transcoder.EncoderAvailable(ctx, "libopus"); !ok {
		t.Skipf("ffmpeg has no libopus encoder, so the reference encode cannot run: %s", detail)
	}

	dir := t.TempDir()
	source := filepath.Join(dir, "reference-source.wav")
	// Seeded pink noise is deterministic and broadband, so the correlation peak
	// is unambiguous. The pan filter makes it a real 7.1 file rather than a mono
	// one ffmpeg would up-mix for us.
	runFFmpeg(t, ctx,
		"-f", "lavfi", "-i", "anoisesrc=c=pink:r=48000:a=0.5:d=8:seed=1234",
		"-af", "pan=7.1|c0=c0|c1=c0|c2=c0|c3=c0|c4=c0|c5=c0|c6=c0|c7=c0",
		"-c:a", "pcm_s24le", source)

	prober := probe.New(probe.Dependencies{})
	src, err := prober.Probe(ctx, source)
	if err != nil {
		t.Fatalf("probe synthetic source: %v", err)
	}
	if len(src.Tracks) != 1 || src.Tracks[0].Channels != 8 {
		t.Fatalf("synthetic source audio = %+v, want exactly one 8-channel (7.1) track", src.Tracks)
	}

	encoded := filepath.Join(dir, "reference.opus.mka")
	got, err := transcoder.Transcode(ctx, transcode.Request{
		Input: source, Output: encoded, Plan: referenceOpusPlan(),
		SourceChannels: src.Tracks[0].Channels, LangISO2: "en",
	})
	if err != nil {
		t.Fatalf("encode synthetic reference: %v", err)
	}
	if got.Codec != "opus" || got.Channels != 2 {
		t.Fatalf("encoded reference = %s/%dch, want opus/2ch", got.Codec, got.Channels)
	}

	// The engine's analysis rate: mono, 8 kHz, float32. The Opus file is the
	// target and the source is the donor, so a positive offset would mean the
	// encoded reference runs late — exactly what an untrimmed pre-skip looks
	// like.
	opusSamples := decodeMono8k(t, ctx, encoded)
	sourceSamples := decodeMono8k(t, ctx, source)
	analysis, err := correlate.Analyze(ctx, opusSamples, sourceSamples, 8000, 0.1)
	if err != nil {
		t.Fatalf("correlate decoded reference: %v", err)
	}
	if analysis.PrecisionMS != 0.125 {
		t.Fatalf("analysis precision = %v ms, want 0.125 ms (one sample at 8 kHz)", analysis.PrecisionMS)
	}
	offsetMS := float64(analysis.OffsetSamples) * analysis.PrecisionMS
	if math.Abs(offsetMS) > analysis.PrecisionMS {
		t.Fatalf("Opus reference shifted the timeline: offset %d samples (%.3f ms) exceeds one sample (0.125 ms); "+
			"the pre-skip/encoder delay must be trimmed by the decode, not applied as audio; peak quality %.3f",
			analysis.OffsetSamples, offsetMS, analysis.Quality)
	}
	t.Logf("Opus pre-skip: offset %d samples (%.3f ms), quality %.3f, precision %.3f ms",
		analysis.OffsetSamples, offsetMS, analysis.Quality, analysis.PrecisionMS)
}

// TestReferenceOpusSameAnswer compares the lossless reference and the P3 Opus
// encode of one real 7.1 donor. Both are archived as `reference` rows; each run
// pairs its reference with its own archival dub against the same target video
// and checkpoint plan. The reports must agree within the existing cross-path
// tolerance.
func TestReferenceOpusSameAnswer(t *testing.T) {
	donorEnv := strings.TrimSpace(os.Getenv("DUBARR_REFERENCE_OPUS_DONOR"))
	if donorEnv == "" {
		t.Skip("real 7.1 reference comparison: set DUBARR_REFERENCE_OPUS_DONOR=/absolute/path/to/7.1-donor (optionally DUBARR_REFERENCE_OPUS_TARGET) to run it")
	}
	requireAcceptanceTools(t)

	h := newHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Minute)
	defer cancel()

	donor := copyEnvMedia(t, donorEnv, h.donors)
	target, refLang := resolveReferenceOpusTarget(t, ctx, h, donor)
	h.setReferencePolicy(t, []string{"pl"}, []string{refLang})

	libraryID := h.insertLibraryRow(t, h.insertInstance(t, "http://127.0.0.1:1", false),
		"Reference Opus", 2026, refLang, target)

	// One media identity per run: audio_tracks is unique on
	// (media, season, episode, language, variant), so two references for the
	// same media must differ in variant (and do) and two dubs in different runs
	// must not share a media row.
	type referenceVariant struct {
		name    string
		tmdbID  int64
		variant string
		opus    bool
	}
	variants := []referenceVariant{
		{name: "lossless", tmdbID: 9001, variant: "original"},
		{name: "opus", tmdbID: 9002, variant: "standard", opus: true},
	}

	var dubIDs []int64
	var opusRow vaultTrack
	for _, v := range variants {
		media := store.VaultMediaRecord{
			MediaType: "movie", Title: "Reference Opus " + v.name, Year: 2026,
			TMDBID: v.tmdbID, OriginalLanguageISO2: refLang,
		}
		baseName := "Reference Opus " + v.name
		group := "reference-opus-" + v.name

		// The vault writer consumes (removes) the staged file once it has been
		// archived, so each archive gets its own lossless extraction. Both are
		// stream copies of the same donor stream, so they are the same bytes.
		dubPick := h.stageDonorStream(t, donor, "0:a:0", "pl", "reference-opus-"+v.name+"-dub.mka")
		dub := h.archive(t, vault.Request{
			StagedPath: dubPick.StagedPath, BaseName: baseName, Language: "pl", Variant: "dubbing",
			Media: media, GroupUUID: group, Codec: dubPick.Track.Codec,
			Channels: channelsLabel(dubPick.Track), ChannelCount: dubPick.Track.Channels,
			DurationMS: dubPick.DurationMS, SourceReleaseName: filepath.Base(donor),
			TrackRole: store.TrackRoleArchival,
		})
		dubIDs = append(dubIDs, dub.ID)

		refPick := h.stageDonorStream(t, donor, "0:a:0", refLang, "reference-opus-"+v.name+"-ref.mka")
		refPath, codec, channels := refPick.StagedPath, refPick.Track.Codec, channelsLabel(refPick.Track)
		channelCount, bitrate, sampleRate := refPick.Track.Channels, refPick.Track.BitrateBPS, refPick.Track.SampleRate
		durationMS := refPick.DurationMS
		sourceCodec, sourceChannels := "", 0
		if v.opus {
			// P3's encode, from the staged lossless extraction, exactly as
			// ingest does it.
			opusPath := strings.TrimSuffix(refPick.StagedPath, ".mka") + ".reference.mka"
			encoded, err := transcode.New(transcode.Dependencies{}).Transcode(ctx, transcode.Request{
				Input: refPick.StagedPath, Output: opusPath, Plan: referenceOpusPlan(),
				SourceChannels: refPick.Track.Channels, LangISO2: refLang,
			})
			if err != nil {
				t.Fatalf("encode the real 7.1 reference: %v", err)
			}
			refPath, codec, channels = opusPath, encoded.Codec, "2.0"
			channelCount, bitrate, sampleRate = encoded.Channels, encoded.BitrateBPS, 48000
			durationMS = encoded.DurationMS
			sourceCodec, sourceChannels = refPick.Track.Codec, refPick.Track.Channels
		}
		ref := h.archive(t, vault.Request{
			StagedPath: refPath, BaseName: baseName, Language: refLang, Variant: v.variant,
			Media: media, GroupUUID: group, Codec: codec, Channels: channels,
			ChannelCount: channelCount, BitrateBPS: bitrate, SampleRate: sampleRate,
			DurationMS: durationMS, SourceReleaseName: filepath.Base(donor),
			TrackRole:   store.TrackRoleReference,
			SourceCodec: sourceCodec, SourceChannelCount: sourceChannels,
		})
		if v.opus {
			opusRow = ref
		}
	}

	jobSvc := h.referenceOpusJobService(t)
	var reports []windowedRun
	for _, dubID := range dubIDs {
		reports = append(reports, h.runParityJob(t, ctx, jobSvc, target, libraryID, dubID, analyze.AnalysisSourceFull))
	}

	assertReferenceOpusRow(t, h, opusRow.ID)
	// The archived Opus file survives the write; the staged one was consumed
	// by the vault write, so read the row's path for the failure timeline.
	assertSameReferenceAnswer(t, ctx, opusRow.Path, reports[0], reports[1])
}

// requireFFmpeg skips when the two tools the synthetic guard needs are absent.
// It deliberately does not use requireAcceptanceTools: no real media or
// Matroska CLI is involved, so a host with plain ffmpeg still gets the guard.
func requireFFmpeg(t *testing.T) {
	t.Helper()
	for _, tool := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not on PATH; the Opus pre-skip guard needs ffmpeg", tool)
		}
	}
}

// runFFmpeg runs one ffmpeg invocation and fails with its stderr on error.
func runFFmpeg(t *testing.T, ctx context.Context, args ...string) {
	t.Helper()
	full := append([]string{"-v", "error", "-nostdin", "-y"}, args...)
	out, err := exec.CommandContext(ctx, "ffmpeg", full...).CombinedOutput()
	if err != nil {
		t.Fatalf("ffmpeg %s: %v\n%s", strings.Join(full, " "), err, out)
	}
}

// decodeMono8k decodes the first audio stream to the engine's analysis rate and
// reads the raw float32 little-endian samples.
func decodeMono8k(t *testing.T, ctx context.Context, path string) []float32 {
	t.Helper()
	raw := filepath.Join(t.TempDir(), "mono8k.f32")
	runFFmpeg(t, ctx, "-i", path, "-map", "0:a:0", "-ac", "1", "-ar", "8000",
		"-f", "f32le", "-acodec", "pcm_f32le", raw)
	data, err := os.ReadFile(raw)
	if err != nil {
		t.Fatalf("read decoded %s: %v", path, err)
	}
	if len(data)%4 != 0 {
		t.Fatalf("decoded %s has %d bytes, not a whole number of float32 samples", path, len(data))
	}
	samples := make([]float32, len(data)/4)
	for i := range samples {
		samples[i] = math.Float32frombits(binary.LittleEndian.Uint32(data[i*4:]))
	}
	if len(samples) < correlate.MinSliceSamples {
		t.Fatalf("decoded %s has %d samples, below the correlator minimum %d", path, len(samples), correlate.MinSliceSamples)
	}
	return samples
}

// copyEnvMedia copies an absolute path supplied by the environment into the
// harness tree, so the acceptance chain never drives a file outside its own
// scratch and never touches the operator's original.
func copyEnvMedia(t *testing.T, src, dstDir string) string {
	t.Helper()
	if !filepath.IsAbs(src) {
		t.Fatalf("media path %q must be absolute", src)
	}
	if info, err := os.Stat(src); err != nil || info.IsDir() {
		t.Fatalf("media path %q is not a readable file: %v", src, err)
	}
	dst := filepath.Join(dstDir, filepath.Base(src))
	if err := copyFile(src, dst); err != nil {
		t.Fatalf("copy %s: %v", src, err)
	}
	return dst
}

// resolveReferenceOpusTarget returns the target video and the language the
// reference track should carry.
//
// With DUBARR_REFERENCE_OPUS_TARGET the operator supplies the target; its first
// usable non-Polish audio stream names the reference language (Poland is the
// target import language, so it can never double as the reference). Without it,
// the donor's own audio is remuxed into a throwaway audio-only Matroska tagged
// English. That keeps the test runnable with just one env var and still exercises
// the pre-skip on real 7.1 samples: the lossless and Opus references then have a
// known answer of zero.
func resolveReferenceOpusTarget(t *testing.T, ctx context.Context, h *harness, donor string) (string, string) {
	t.Helper()
	if env := strings.TrimSpace(os.Getenv("DUBARR_REFERENCE_OPUS_TARGET")); env != "" {
		target := copyEnvMedia(t, env, h.media)
		info, err := probe.New(probe.Dependencies{}).Probe(ctx, target)
		if err != nil {
			t.Fatalf("probe target %s: %v", target, err)
		}
		lang := preferredReferenceLanguage(info.Tracks, "pl")
		if lang == "" {
			t.Skipf("target %s has no usable non-Polish audio stream; set DUBARR_REFERENCE_OPUS_TARGET to a file whose reference language is tagged", target)
		}
		return target, lang
	}

	// Analysis reads audio only, so the fallback target is an audio-only
	// Matroska. Stream-copy keeps this cheap even for a feature-length donor.
	target := filepath.Join(h.media, "reference-opus-target.mkv")
	runFFmpeg(t, ctx, "-i", donor, "-map", "0:a:0", "-c:a", "copy",
		"-metadata:s:a:0", "language=eng", "-f", "matroska", target)
	return target, "en"
}

// preferredReferenceLanguage picks the language of the highest-quality usable
// track, skipping commentary and the target import language (a target language
// is the dub being synchronised and may never also be its own reference).
func preferredReferenceLanguage(tracks []probe.AudioTrack, avoid string) string {
	var best probe.AudioTrack
	found := false
	for _, tr := range tracks {
		if tr.IsCommentary() {
			continue
		}
		lang := tr.LanguageISO1
		if lang == "" {
			lang = probe.ISO639_1(tr.Language)
		}
		if lang == "" || lang == avoid {
			continue
		}
		if !found || tr.Channels > best.Channels || (tr.Channels == best.Channels && tr.Index < best.Index) {
			best, found = tr, true
		}
	}
	if !found {
		return ""
	}
	if best.LanguageISO1 != "" {
		return best.LanguageISO1
	}
	return probe.ISO639_1(best.Language)
}

// setReferencePolicy writes the one languages policy both runs resolve against:
// the dub is Polish (a target language), the reference is refLang.
func (h *harness) setReferencePolicy(t *testing.T, targets, references []string) {
	t.Helper()
	donors := append(append([]string{}, targets...), references...)
	lp := settings.LanguagesPolicy{
		DonorLanguages:         donors,
		TargetLanguages:        targets,
		ReferenceLanguages:     references,
		PreferOriginalLanguage: false,
		ExportMode:             "rule_based",
	}
	raw, err := json.Marshal(lp)
	if err != nil {
		t.Fatalf("encode languages policy: %v", err)
	}
	if err := h.ss.Set(context.Background(), settings.KeyLanguagesPolicy, raw); err != nil {
		t.Fatalf("set languages policy: %v", err)
	}
}

// referenceOpusJobService builds the sync service the two analysis runs share.
func (h *harness) referenceOpusJobService(t *testing.T) *syncjob.Service {
	t.Helper()
	engine := syncengine.New(syncengine.WithTimeout(testJobTimeout))
	return syncjob.RegisterRoutes(http.NewServeMux(), syncjob.Dependencies{
		DB: h.st.DB, Settings: h.ss, WorkDir: h.work,
		Engine: budgetEngine{inner: engine},
		Logger: slog.New(slog.NewTextHandler(h.logs, nil)),
	})
}

// assertReferenceOpusRow pins the stored provenance of the compressed
// reference: timing-only role, the Opus identity P3 produces, and the lossless
// source it was encoded from.
func assertReferenceOpusRow(t *testing.T, h *harness, id int64) {
	t.Helper()
	var (
		role           string
		codec          string
		channelCount   int
		sampleRate     int
		sourceCodec    sql.NullString
		sourceChannels sql.NullInt64
	)
	err := h.st.DB.QueryRow(`SELECT track_role, codec, channel_count, sample_rate,
		source_codec, source_channel_count FROM audio_tracks WHERE id = ?`, id).
		Scan(&role, &codec, &channelCount, &sampleRate, &sourceCodec, &sourceChannels)
	if err != nil {
		t.Fatalf("read reference row %d: %v", id, err)
	}
	if role != string(store.TrackRoleReference) {
		t.Errorf("reference row %d track_role = %q, want %q", id, role, store.TrackRoleReference)
	}
	if codec != "opus" {
		t.Errorf("reference row %d codec = %q, want opus", id, codec)
	}
	if channelCount != 2 {
		t.Errorf("reference row %d channel_count = %d, want 2", id, channelCount)
	}
	if sampleRate != 48000 {
		t.Errorf("reference row %d sample_rate = %d, want 48000", id, sampleRate)
	}
	if !sourceCodec.Valid || sourceCodec.String == "" {
		t.Errorf("reference row %d source_codec is NULL, want the lossless source codec", id)
	}
	if !sourceChannels.Valid || sourceChannels.Int64 == 0 {
		t.Errorf("reference row %d source_channel_count is NULL, want the lossless channel count", id)
	}
}

// assertSameReferenceAnswer compares the lossless report with the Opus one.
// Waveform checkpoints keep the 1.5 ms cross-path bound; an MFCC checkpoint is
// compared within its own stated precision. The published offset (the median
// the mux applies, see syncjob.medianOffset) keeps the same 1.5 ms bound.
func assertSameReferenceAnswer(t *testing.T, ctx context.Context, opusPath string, lossless, opus windowedRun) {
	t.Helper()
	if lossless.report.Verdict != opus.report.Verdict {
		t.Fatalf("verdict lossless=%q opus=%q (reason %q)", lossless.report.Verdict, opus.report.Verdict, opus.report.Reason)
	}
	if lossless.report.Classification != opus.report.Classification {
		t.Fatalf("shape/classification lossless=%q opus=%q", lossless.report.Classification, opus.report.Classification)
	}
	if lossless.report.SyncMethod != opus.report.SyncMethod {
		t.Fatalf("sync method lossless=%q opus=%q", lossless.report.SyncMethod, opus.report.SyncMethod)
	}
	if got := opus.report.SyncMethod; got != reflang.SameLangReference && got != reflang.LowpassFallback {
		t.Fatalf("opus report sync method = %q, want a reference strategy", got)
	}
	if len(lossless.report.Checkpoints) != len(opus.report.Checkpoints) {
		t.Fatalf("checkpoints lossless=%d opus=%d; the two runs must share the plan",
			len(lossless.report.Checkpoints), len(opus.report.Checkpoints))
	}

	table := []string{fmt.Sprintf("%-6s %10s %10s %9s %-9s", "pos%", "lossless", "opus", "delta", "technique")}
	problems := make([]string, 0)
	for i := range lossless.report.Checkpoints {
		l, o := lossless.report.Checkpoints[i], opus.report.Checkpoints[i]
		if l.PositionPct != o.PositionPct {
			problems = append(problems, fmt.Sprintf("checkpoint %d position lossless=%d%% opus=%d%%", i, l.PositionPct, o.PositionPct))
			continue
		}
		delta := o.OffsetMS - l.OffsetMS
		bound := windowedCrossPathOffsetMS
		if l.Technique == "mfcc" || o.Technique == "mfcc" {
			bound = math.Max(l.PrecisionMS, o.PrecisionMS)
			if bound <= 0 {
				bound = windowedCrossPathOffsetMS
			}
		}
		table = append(table, fmt.Sprintf("%-6d %10.3f %10.3f %+9.3f %-9s", l.PositionPct, l.OffsetMS, o.OffsetMS, delta, o.Technique))
		if math.Abs(delta) > bound {
			problems = append(problems, fmt.Sprintf(
				"checkpoint %d%%: offset lossless=%.3f ms opus=%.3f ms, |Δ|=%.3f ms > %.3f ms (%s)",
				l.PositionPct, l.OffsetMS, o.OffsetMS, math.Abs(delta), bound, o.Technique))
		}
		if l.Technique != o.Technique {
			problems = append(problems, fmt.Sprintf("checkpoint %d%%: technique lossless=%q opus=%q",
				l.PositionPct, l.Technique, o.Technique))
		}
	}

	publishedLossless := medianOffsetMS(lossless.report.OffsetsMS)
	publishedOpus := medianOffsetMS(opus.report.OffsetsMS)
	if delta := publishedOpus - publishedLossless; math.Abs(float64(delta)) > windowedCrossPathOffsetMS {
		problems = append(problems, fmt.Sprintf("published offset lossless=%d ms opus=%d ms, |Δ|=%d ms > %.3f ms",
			publishedLossless, publishedOpus, delta, windowedCrossPathOffsetMS))
	}

	if len(problems) > 0 {
		t.Fatalf("the Opus reference changed the answer (ADR-0031: if this fails the design is wrong, not the test)\n%s\nOpus source: %s\n%s",
			strings.Join(problems, "\n"), opusFileTimeline(t, ctx, opusPath), strings.Join(table, "\n"))
	}
	t.Logf("same answer: verdict %q, shape %q, method %q, published offset %d ms (bound %.1f ms)\n%s",
		opus.report.Verdict, opus.report.Classification, opus.report.SyncMethod,
		publishedOpus, windowedCrossPathOffsetMS, strings.Join(table, "\n"))
}

// medianOffsetMS mirrors syncjob.medianOffset: the offset the mux stage applies
// is the median of the checkpoint offsets, rounded.
func medianOffsetMS(offsets []float64) int64 {
	if len(offsets) == 0 {
		return 0
	}
	sorted := append([]float64(nil), offsets...)
	sort.Float64s(sorted)
	mid := len(sorted) / 2
	median := sorted[mid]
	if len(sorted)%2 == 0 {
		median = (sorted[mid-1] + sorted[mid]) / 2
	}
	return int64(math.Round(median))
}

// opusFileTimeline names the Opus file's start_time and declared duration for
// the failure output: an untrimmed pre-skip shows up here first.
func opusFileTimeline(t *testing.T, ctx context.Context, path string) string {
	t.Helper()
	cmd := exec.CommandContext(ctx, "ffprobe", "-v", "error",
		"-show_entries", "stream=start_time,duration:format=duration", "-of", "default=nw=1", path)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Sprintf("Opus timeline: ffprobe %s: %v", path, err)
	}
	return "Opus timeline (" + filepath.Base(path) + "):\n" + strings.TrimSpace(string(out))
}
