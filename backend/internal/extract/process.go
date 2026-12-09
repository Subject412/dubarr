package extract

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Subject412/dubarr/backend/internal/mkvident"
	"github.com/Subject412/dubarr/backend/internal/probe"
	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
	"github.com/Subject412/dubarr/backend/internal/transcode"
)

// processJob extracts and validates the approved donor tracks into a staging
// directory and hands them to the vault hook. Reuse entries are not extracted:
// the hook births the mux job from the existing vault track. When every entry is
// a reuse there is no donor probe and no staging directory at all.
func (w *Worker) processJob(ctx context.Context, job store.ImportExtractionJob) (err error) {
	if len(job.SelectedTracks) == 0 {
		return fmt.Errorf("extract: job %d: no donor tracks were recorded for this approval", job.ID)
	}
	extracts := make([]store.ImportTrackSelection, 0, len(job.SelectedTracks))
	for _, selection := range job.SelectedTracks {
		if selection.ReuseVaultTrackID == 0 {
			extracts = append(extracts, selection)
		}
	}

	staged := []StagedTrack{}
	if len(extracts) > 0 {
		staged, err = w.extractTracks(ctx, job, extracts)
		if err != nil {
			return err
		}
	}

	// Hand the validated staging output to the vault pipeline (M3-4). The hook
	// owns the staged files on success; on failure the deferred cleanup inside
	// extractTracks wipes the job directory, matching the extraction failure
	// contract.
	if w.vaultHook != nil {
		w.setImportStage(ctx, job.ID, store.ImportStageWritingVault)
		if err := w.vaultHook(ctx, job, staged); err != nil {
			return fmt.Errorf("extract: vault: %w", err)
		}
	}
	return nil
}

// extractTracks probes the donor once, extracts exactly the recorded stream
// indexes and validates each output. It owns the staging directory: created
// before the first extraction and wiped on any failure.
func (w *Worker) extractTracks(ctx context.Context, job store.ImportExtractionJob, extracts []store.ImportTrackSelection) (staged []StagedTrack, err error) {
	root, err := w.stagingRoot(ctx)
	if err != nil {
		return nil, err
	}
	jobDir := filepath.Join(root, strconv.FormatInt(job.ID, 10))

	// A stale directory for this id can only be a leftover from an interrupted
	// run; start from a clean slate.
	if err := os.RemoveAll(jobDir); err != nil {
		return nil, fmt.Errorf("extract: clear staging %s: %w", jobDir, err)
	}
	if err := os.MkdirAll(jobDir, 0o700); err != nil {
		return nil, fmt.Errorf("extract: create staging %s: %w", jobDir, err)
	}
	ok := false
	defer func() {
		if !ok {
			if rmErr := os.RemoveAll(jobDir); rmErr != nil {
				w.logf("extract: job %d: remove staging %s: %v", job.ID, jobDir, rmErr)
			}
		}
	}()

	// The donor is always the dropped file the row records.
	donor := job.SourceFilePath
	if strings.TrimSpace(donor) == "" {
		return nil, fmt.Errorf("extract: job %d: no donor file", job.ID)
	}
	info, err := os.Stat(donor)
	if err != nil {
		return nil, fmt.Errorf("extract: donor %s: %w", donor, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("extract: donor %s is not a regular file", donor)
	}

	media, err := w.prober.Probe(ctx, donor)
	if err != nil {
		return nil, fmt.Errorf("extract: probe donor: %w", err)
	}
	w.debugf("extract: job %d probed donor %s: %d audio track(s), duration %v",
		job.ID, donor, len(media.Tracks), media.Duration)
	if media.VideoFPS > 0 {
		w.debugf("extract: job %d donor video frame rate %g fps", job.ID, media.VideoFPS)
	} else {
		w.debugf("extract: job %d donor states no usable video frame rate; the sync cross-check will use the measured factor", job.ID)
	}
	tracks, err := selectTracks(job, extracts, media)
	if err != nil {
		return nil, err
	}
	w.debugf("extract: job %d selected %d of %d donor track(s)", job.ID, len(tracks), len(media.Tracks))

	staged, err = w.extractSelected(ctx, job, donor, jobDir, media, tracks)
	if err != nil {
		return nil, err
	}
	ok = true
	return staged, nil
}

// extractSelected extracts and validates the selected tracks with the tool the
// donor's container requires. The branch reads the probe result, never the file
// name: an MP4 named .mkv (or the reverse) is exactly the misclassification a
// filename check would make.
func (w *Worker) extractSelected(ctx context.Context, job store.ImportExtractionJob, donor, jobDir string, media *probe.MediaInfo, tracks []selectedTrack) ([]StagedTrack, error) {
	// The mode is an ingest-time decision, read once for the whole job. A
	// failed read must fail the row: silently choosing a mode could archive
	// the wrong shape (ADR-0031).
	options, err := w.vaultOptions(ctx)
	if err != nil {
		return nil, err
	}
	compress := options.CompressReferences
	if compress {
		for _, track := range tracks {
			if track.Role != store.TrackRoleReference {
				continue
			}
			// Pre-flight the encoder before the first extraction, so a missing
			// libopus fails loudly instead of half-way through a job.
			available := false
			detail := "no transcoder is configured"
			if w.transcoder != nil {
				available, detail = w.transcoder.EncoderAvailable(ctx, "libopus")
			}
			if !available {
				if detail == "" {
					detail = "encoder unavailable"
				}
				return nil, fmt.Errorf("%w for reference track %d (%s): %s",
					ErrReferenceEncoder, track.Track.Index, track.Language, detail)
			}
			break
		}
	}

	// The language is resolved here, once per selected track, because it is
	// what both the archived stream's tag/title and the row are written from
	// (the donor filename is never read for it). A token outside the
	// vocabulary writes no tag: selectTracks refuses such an approval, and the
	// vault writer refuses the row, so nothing is guessed into the container.
	for i := range tracks {
		if lang, ok := probe.ParseLanguage(tracks[i].Language); ok {
			tracks[i].Lang = lang
		}
	}

	// Measure the selected streams' own packet timelines before any extraction
	// argv so the reference is the track, not the container. A failed pass is a
	// degraded measurement, never a row failure: the metadata tiers take over.
	donorPackets, err := w.donorAudioLengths(ctx, donor)
	if err != nil {
		w.logf("extract: job %d: measure donor %s packets: %v; using the metadata durations", job.ID, donor, err)
		donorPackets = map[int]time.Duration{}
	}

	base := strings.TrimSuffix(job.Filename, filepath.Ext(job.Filename))
	var outputs []string
	var durations []time.Duration
	w.setImportStage(ctx, job.ID, store.ImportStageExtracting)
	if isMatroskaFormat(media.Format) {
		outputs, durations, err = w.extractMatroska(ctx, donor, jobDir, base, media, tracks, donorPackets)
	} else {
		outputs, durations, err = w.extractWithFFmpeg(ctx, donor, jobDir, base, media, tracks, donorPackets)
	}
	if err != nil {
		return nil, err
	}

	w.setImportStage(ctx, job.ID, store.ImportStageVerifying)
	for i, out := range outputs {
		if err := w.validateExtraction(ctx, out, tracks[i].Track, durations[i]); err != nil {
			return nil, err
		}
	}

	staged := make([]StagedTrack, 0, len(outputs))
	for i, out := range outputs {
		info, err := w.prober.Probe(ctx, out)
		if err != nil {
			return nil, fmt.Errorf("extract: probe staged output %s: %w", out, err)
		}
		// The staged track is what the vault writer archives, so the container
		// must be true before it leaves extraction (ADR-0029). Both extraction
		// paths are checked here rather than trusting the tool that wrote them.
		if !isMatroskaFormat(info.Format) {
			return nil, fmt.Errorf("extract: staged output %s is %q, not a Matroska container", out, info.Format)
		}
		// The lossless extraction validated above is the pre-encode track: its
		// codec and channel count are the provenance a compressed reference
		// records.
		pre := info.Tracks[0]
		// The measured span is taken once, before any encode, so the size
		// decision and the staged row describe the same duration (#327).
		length, source := w.extractionLength(ctx, out, info)
		sourceCodec, sourceChannels := "", 0
		if compress && tracks[i].Role == store.TrackRoleReference {
			encoded, err := w.encodeReference(ctx, job.ID, out, pre, tracks[i].Lang, length)
			if err != nil {
				return nil, err
			}
			if encoded {
				sourceCodec, sourceChannels = pre.Codec, pre.Channels
				w.prober.Invalidate(out)
				info, err = w.prober.Probe(ctx, out)
				if err != nil {
					return nil, fmt.Errorf("extract: probe encoded reference %s: %w", out, err)
				}
				if !isMatroskaFormat(info.Format) {
					return nil, fmt.Errorf("extract: encoded reference %s is %q, not a Matroska container", out, info.Format)
				}
			}
		}
		got := info.Tracks[0]
		bitrate := stagedTrackBitrate(info, got.BitrateBPS, length)
		w.debugf("extract: job %d probed staged %s: codec=%s channels=%d bitrate=%d probed duration=%v measured=%v from %s",
			job.ID, out, got.Codec, got.Channels, bitrate, info.Duration, length, source)
		staged = append(staged, StagedTrack{
			StreamIndex:        tracks[i].Track.Index,
			Path:               out,
			Language:           tracks[i].Language,
			Role:               tracks[i].Role,
			SourceCodec:        sourceCodec,
			SourceChannelCount: sourceChannels,
			SourceFPS:          media.VideoFPS,
			Codec:              got.Codec,
			Channels:           ChannelLayout(got),
			ChannelCount:       got.Channels,
			BitrateBPS:         bitrate,
			SampleRate:         got.SampleRate,
			Duration:           stagedTrackDuration(length, source, info),
		})
	}
	return staged, nil
}

// vaultOptions reads vault.options once per extraction job. A nil settings
// reader or an absent row means the shipped default (compression off); a read
// or decode failure fails the job rather than guessing a mode.
func (w *Worker) vaultOptions(ctx context.Context) (settings.VaultOptions, error) {
	var options settings.VaultOptions
	if w.settings == nil {
		return options, nil
	}
	raw, ok, err := w.settings.Get(ctx, settings.KeyVaultOptions)
	if err != nil {
		return options, fmt.Errorf("extract: read %s: %w", settings.KeyVaultOptions, err)
	}
	if !ok {
		return options, nil
	}
	if err := json.Unmarshal(raw, &options); err != nil {
		return options, fmt.Errorf("extract: decode %s: %w", settings.KeyVaultOptions, err)
	}
	return options, nil
}

// encodeReference applies the reference size guard (ADR-0031, #327) and, when
// the encode is worth it, publishes the Opus result over the staged lossless
// file. The estimate is checked before the encode and the measured temp after
// it, because the 96 kbps estimate ignores container overhead; either refusal
// leaves the lossless file in place. It reports whether the staged file now
// holds the encoded bytes, so the caller records provenance only for a
// reference it actually compressed.
func (w *Worker) encodeReference(ctx context.Context, jobID int64, staged string, pre probe.AudioTrack, lang probe.Language, length time.Duration) (bool, error) {
	lossless, err := os.Stat(staged)
	if err != nil {
		return false, fmt.Errorf("extract: stat staged reference %s: %w", staged, err)
	}
	verdict := transcode.ReferenceCompressionVerdict(pre.Codec, pre.BitrateBPS, length.Milliseconds(), lossless.Size(), pre.Channels)
	if !verdict.Applicable {
		w.debugf("extract: job %d: keep reference %s lossless: %s: %s",
			jobID, staged, verdict.ReasonCode, verdict.Reason)
		return false, nil
	}

	plan := transcode.Plan{
		Codec:         transcode.CodecOpus,
		BitrateBPS:    transcode.ReferenceBitrateBPS,
		Channels:      2,
		ChannelLayout: "stereo",
		SampleRate:    48000,
	}
	tmp := strings.TrimSuffix(staged, ".mka") + ".reference.tmp"
	req := transcode.Request{
		Input:          staged,
		Output:         tmp,
		Plan:           plan,
		SourceChannels: pre.Channels,
		LangISO3:       lang.ISO2B,
		LangISO2:       lang.Code,
		Title:          lang.Name,
	}
	if _, err := w.transcoder.Transcode(ctx, req); err != nil {
		w.removeReferenceTemp(tmp)
		return false, fmt.Errorf("extract: encode reference track %s: %w", staged, err)
	}
	encoded, err := os.Stat(tmp)
	if err != nil {
		w.removeReferenceTemp(tmp)
		return false, fmt.Errorf("extract: stat encoded reference %s: %w", tmp, err)
	}
	if !transcode.ReferenceSavingWorthwhile(lossless.Size(), encoded.Size()) {
		w.removeReferenceTemp(tmp)
		w.debugf("extract: job %d: discard reference encode %s: %d bytes is not a worthwhile saving over %d bytes",
			jobID, staged, encoded.Size(), lossless.Size())
		return false, nil
	}
	if err := os.Rename(tmp, staged); err != nil {
		w.removeReferenceTemp(tmp)
		return false, fmt.Errorf("extract: publish reference track %s: %w", staged, err)
	}
	return true, nil
}

func (w *Worker) removeReferenceTemp(path string) {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		w.debugf("extract: remove reference temp %s: %v", path, err)
	}
}

// isMatroskaFormat reports whether ffprobe's format_name names the Matroska
// family (Matroska and its WebM subset), the only containers mkvextract reads.
// ffprobe joins names with commas ("matroska,webm"), so every token is checked.
func isMatroskaFormat(format string) bool {
	for _, name := range strings.Split(format, ",") {
		switch strings.TrimSpace(name) {
		case "matroska", "webm":
			return true
		}
	}
	return false
}

// stagedTrackPath is the output name shared by both extraction paths:
// <base>.<language>.<stream index>.mka. An unset language falls back to "und"
// so the staged file is always well formed.
func stagedTrackPath(jobDir, base string, track selectedTrack) string {
	lang := track.Language
	if lang == "" {
		lang = "und"
	}
	return filepath.Join(jobDir, fmt.Sprintf("%s.%s.%d.mka", base, lang, track.Track.Index))
}

// extractMatroska extracts Matroska/WebM donors with mkvextract. mkvmerge also
// identifies the donor here: its audio ids address mkvextract's output, and the
// audio-count comparison catches a donor whose streams ffprobe and mkvtoolnix
// disagree on. That identification is Matroska-only and must not run for other
// containers.
func (w *Worker) extractMatroska(ctx context.Context, donor, jobDir, base string, media *probe.MediaInfo, tracks []selectedTrack, donorPackets map[int]time.Duration) ([]string, []time.Duration, error) {
	mkvTracks, err := w.audioTracks(ctx, donor)
	if err != nil {
		return nil, nil, err
	}
	if len(mkvTracks) != len(media.Tracks) {
		return nil, nil, fmt.Errorf("extract: donor %s: mkvmerge reports %d audio tracks, probe reports %d",
			donor, len(mkvTracks), len(media.Tracks))
	}

	bin, err := w.mkvextractBinary()
	if err != nil {
		return nil, nil, err
	}
	args := []string{"tracks", donor}
	outputs := make([]string, 0, len(tracks))
	raws := make([]string, 0, len(tracks))
	durations := make([]time.Duration, 0, len(tracks))
	for _, track := range tracks {
		// mkvmerge's audio ids are not ffprobe stream indices: the video stream
		// shifts every container index. Pair the probed track with the mkvmerge
		// entry at the same position among the audio streams instead.
		pos, err := audioPosition(media.Tracks, track.Track.Index)
		if err != nil {
			return nil, nil, fmt.Errorf("extract: donor %s: %w", donor, err)
		}
		out := stagedTrackPath(jobDir, base, track)
		// mkvextract writes the track's elementary stream, not a container; the
		// raw bytes are staged beside the final name and wrapped before the
		// vault sees them. The extension is a local scratch name only.
		raw := out + ".extracted"
		args = append(args, fmt.Sprintf("%d:%s", mkvTracks[pos].ID, raw))
		outputs = append(outputs, out)
		raws = append(raws, raw)
		// Validate against this track's own donor length: donor audio tracks
		// may differ in length, so the container duration is only a fallback.
		// The selected stream's packet span is the reference; its probe
		// duration and mkvmerge's per-track value follow, then a direct measure
		// of the track for mkvmerge versions that omit per-track statistics.
		duration, source := donorDuration(donorPackets, track.Track, mkvTracks[pos].Duration)
		if duration <= 0 {
			measured, merr := w.measureDonorTrack(ctx, donor, mkvTracks[pos].ID)
			if merr != nil {
				return nil, nil, fmt.Errorf("extract: donor %s track %d: %w", donor, mkvTracks[pos].ID, merr)
			}
			duration, source = measured, "track"
		}
		if duration <= 0 {
			duration, source = media.Duration, "container"
		}
		w.debugf("extract: donor %s stream %d: reference %v from %s",
			donor, track.Track.Index, duration, source)
		durations = append(durations, duration)
	}
	if outp, err := w.run(ctx, bin, args...); err != nil {
		return nil, nil, fmt.Errorf("extract: mkvextract %s: %w: %s", donor, err, firstLine(outp))
	}
	for i := range outputs {
		if _, err := w.wrapMatroska(ctx, raws[i], outputs[i], tracks[i].Lang); err != nil {
			return nil, nil, err
		}
		if err := os.Remove(raws[i]); err != nil {
			return nil, nil, fmt.Errorf("extract: remove raw track %s: %w", raws[i], err)
		}
	}
	return outputs, durations, nil
}

// wrapMatroska republishes an extracted elementary stream as a real Matroska
// container. It is a copy operation: -c copy preserves the donor's codec,
// channel count, sample rate and packet timeline, so no audio is re-encoded.
// The language and title tags are written from the selected track's parsed
// language, so the archived stream states what the vault row records. src and
// dst both live in the job staging directory; only dst reaches the vault
// writer, and the final rename makes it appear atomically (ADR-0029).
func (w *Worker) wrapMatroska(ctx context.Context, src, dst string, lang probe.Language) (string, error) {
	bin, err := w.ffmpegBinary()
	if err != nil {
		return "", err
	}
	// ffmpeg picks its demuxer from the content, so the source needs no
	// container extension; -f matroska makes the muxer explicit for the partial
	// name, which does not end in .mka.
	partial := dst + ".partial"
	args := []string{"-nostdin", "-y", "-i", src, "-map", "0:a:0", "-c", "copy"}
	args = append(args, archiveMetadataArgs(lang)...)
	args = append(args, "-f", "matroska", partial)
	outp, err := w.run(ctx, bin, args...)
	if err != nil {
		if rmErr := os.Remove(partial); rmErr != nil && !os.IsNotExist(rmErr) {
			w.debugf("extract: remove partial %s: %v", partial, rmErr)
		}
		return "", fmt.Errorf("extract: wrap %s in Matroska: %w: %s", src, err, firstLine(outp))
	}
	if err := os.Rename(partial, dst); err != nil {
		return "", fmt.Errorf("extract: publish wrapped track %s: %w", dst, err)
	}
	return dst, nil
}

// archiveMetadataArgs is the stream tag pair every archive path writes: the
// ISO 639-2/B language code and the language's display name as the title. The
// caller has already resolved the language through probe.ParseLanguage, so an
// unmapped token can never reach the container.
//
// A zero language still states language=und: the ffmpeg path is a stream copy,
// so an unset tag would silently inherit the donor's own language — exactly the
// guess the archive path forbids. "und" states the language is undetermined,
// and no title is invented for it.
func archiveMetadataArgs(lang probe.Language) []string {
	code := lang.ISO2B
	if code == "" {
		code = "und"
	}
	args := []string{"-metadata:s:a:0", "language=" + code}
	if lang.Name != "" {
		args = append(args, "-metadata:s:a:0", "title="+lang.Name)
	}
	return args
}

// extractWithFFmpeg copies each selected audio stream out of a non-Matroska
// donor (MP4/M4A/MOV and friends) into the same .mka staging shape mkvextract
// produces. The stream is remuxed, never re-encoded: -c copy keeps the donor
// codec and channel count so validateExtraction checks the same facts on both
// paths, and ffmpeg's .mka output muxer writes a real Matroska container in the
// same pass — this path needs no separate wrap (ADR-0029). ffprobe remains the
// source of the stream index, duration and language.
func (w *Worker) extractWithFFmpeg(ctx context.Context, donor, jobDir, base string, media *probe.MediaInfo, tracks []selectedTrack, donorPackets map[int]time.Duration) ([]string, []time.Duration, error) {
	bin, err := w.ffmpegBinary()
	if err != nil {
		return nil, nil, err
	}
	outputs := make([]string, 0, len(tracks))
	durations := make([]time.Duration, 0, len(tracks))
	for _, track := range tracks {
		out := stagedTrackPath(jobDir, base, track)
		args := []string{"-nostdin", "-i", donor, "-map", fmt.Sprintf("0:%d", track.Track.Index), "-c", "copy"}
		// The stream copy keeps the donor's language tag when it has one, so
		// the archive tag is set explicitly from the selected language.
		args = append(args, archiveMetadataArgs(track.Lang)...)
		args = append(args, out)
		if outp, err := w.run(ctx, bin, args...); err != nil {
			return nil, nil, fmt.Errorf("extract: ffmpeg %s: %w: %s", donor, err, firstLine(outp))
		}
		outputs = append(outputs, out)
		// The selected stream's packet span is the reference; a non-Matroska
		// container often omits per-stream duration, so the container duration
		// is the only fallback and the tolerance absorbs the padding.
		duration, source := donorDuration(donorPackets, track.Track, 0)
		if duration <= 0 {
			duration, source = media.Duration, "container"
		}
		w.debugf("extract: donor %s stream %d: reference %v from %s",
			donor, track.Track.Index, duration, source)
		durations = append(durations, duration)
	}
	return outputs, durations, nil
}

// trackLanguage is the token the vault uses to name the archived file: the
// normalized ISO 639-1 code when the donor tag resolved, else the ISO 639-2/B
// form (the vault rejects "und", which the export policy never selects).
func trackLanguage(track probe.AudioTrack) string {
	if track.LanguageISO1 != "" {
		return track.LanguageISO1
	}
	return track.LanguageISO2B
}

// ChannelLayout is the human-readable layout stored with the vault entry,
// normalizing ffprobe's mono/stereo names to the "1.0"/"2.0" form. It has one
// owner: extraction stores what it returns, and the queue upgrade preview calls
// it so the "new" audio it shows is exactly what a replacement would record.
func ChannelLayout(track probe.AudioTrack) string {
	switch track.ChannelLayout {
	case "mono":
		return "1.0"
	case "stereo":
		return "2.0"
	case "":
		if track.Channels > 0 {
			return fmt.Sprintf("%d.0", track.Channels)
		}
	}
	return track.ChannelLayout
}

// selectedTrack is one approval entry resolved against a fresh donor probe: the
// probed track the extractor reads from, and the language the approval chose to
// archive. The two differ for an operator-named untagged track or a confirmed
// override, and the chosen language is what the vault and the mux tag receive.
type selectedTrack struct {
	Track    probe.AudioTrack
	Language string
	// Lang is Language resolved through probe.ParseLanguage once per job. The
	// archived stream's language tag and title and the vault row are all
	// written from it, so they cannot disagree.
	Lang probe.Language
	// Role is the archived role the approval recorded (ADR-0031). A legacy
	// approval without the JSON field reads as archival here, so nothing
	// downstream has to guess.
	Role store.TrackRole
}

// selectTracks resolves the recorded stream indexes against a fresh probe and
// returns the tracks in selection order, each paired with the language the
// approval chose. It never consults languages.policy: the operator's explicit
// approval is the selection, and the policy was applied when that approval was
// validated.
//
// A recorded index that is no longer present or a commentary track is a clear
// row failure. The language check is about the file as it is now:
//
//   - A non-empty ProbedLangISO2 must still match the probe. If the donor was
//     replaced after approval the languages differ, and the job is refused even
//     when the operator confirmed the choice: that confirmation was about the
//     file as approved, not this one.
//   - An untagged track (the probe has no usable language) is accepted only when
//     the operator named it (LanguageConfirmed and a chosen language).
//   - A selection with no recorded probed language (an approval from before the
//     field existed) keeps the old rule: the probe must match the chosen
//     language.
func selectTracks(job store.ImportExtractionJob, selections []store.ImportTrackSelection, media *probe.MediaInfo) ([]selectedTrack, error) {
	if len(selections) == 0 {
		return nil, fmt.Errorf("extract: job %d: no donor tracks were recorded for this approval", job.ID)
	}
	if len(media.Tracks) == 0 {
		return nil, fmt.Errorf("extract: donor %s has no audio tracks", job.SourceFilePath)
	}
	selected := make([]selectedTrack, 0, len(selections))
	for _, selection := range selections {
		var track *probe.AudioTrack
		for i := range media.Tracks {
			if media.Tracks[i].Index == selection.StreamIndex {
				track = &media.Tracks[i]
				break
			}
		}
		if track == nil {
			return nil, fmt.Errorf("extract: job %d: recorded stream index %d is not in the donor", job.ID, selection.StreamIndex)
		}
		if track.IsCommentary() {
			return nil, fmt.Errorf("extract: job %d: stream index %d is commentary", job.ID, selection.StreamIndex)
		}

		live := trackLanguage(*track)
		recorded := probe.ISO639_1(selection.LangISO2)
		switch probed := probe.ISO639_1(selection.ProbedLangISO2); {
		case probed != "":
			if !strings.EqualFold(live, probed) {
				return nil, fmt.Errorf("extract: job %d: stream index %d is now %q, not the probed %q",
					job.ID, selection.StreamIndex, live, probed)
			}
			if recorded == "" {
				return nil, fmt.Errorf("extract: job %d: stream index %d has no usable language", job.ID, selection.StreamIndex)
			}
		case live == "" || strings.EqualFold(live, "und"):
			if !selection.LanguageConfirmed || recorded == "" {
				return nil, fmt.Errorf("extract: job %d: stream index %d has no usable language", job.ID, selection.StreamIndex)
			}
		default:
			if recorded == "" || !strings.EqualFold(live, recorded) {
				return nil, fmt.Errorf("extract: job %d: stream index %d is now %s, not the recorded %s",
					job.ID, selection.StreamIndex, live, selection.LangISO2)
			}
		}
		selected = append(selected, selectedTrack{
			Track:    *track,
			Language: recorded,
			Role:     selection.TrackRole.Effective(),
		})
	}
	return selected, nil
}

// mkvAudioTrack is one audio track as mkvmerge identifies it: the id
// mkvextract addresses and the track's own duration (zero when the container
// does not expose one).
type mkvAudioTrack struct {
	ID       int
	Duration time.Duration
}

// mkvIdentification is the subset of mkvmerge -J this package reads.
type mkvIdentification struct {
	Tracks []struct {
		ID         int    `json:"id"`
		Type       string `json:"type"`
		Properties struct {
			// Duration is nanoseconds across formats that store it.
			Duration json.RawMessage `json:"duration"`
			// TagDuration is mkvmerge's DURATION statistic
			// ("HH:MM:SS.nnnnnnnnn"), present for most Matroska files.
			TagDuration string `json:"tag_duration"`
		} `json:"properties"`
	} `json:"tracks"`
}

// decodeMkvIdentification decodes one identification document into a fresh
// struct, so a failed attempt cannot leave partial fields behind for a retry.
func decodeMkvIdentification(outp []byte) (mkvIdentification, error) {
	var doc mkvIdentification
	err := json.Unmarshal(outp, &doc)
	return doc, err
}

// audioTracks returns mkvmerge's audio track entries for the donor, in
// container order (which matches probe's audio-stream order). mkvextract ids
// are not ffprobe stream indices, so they must come from mkvmerge -J.
//
// The identification, its one-retry decode boundary and the versioned failure
// live in mkvident so extraction and the processing gate cannot drift apart. A
// non-zero exit is not retried (a second run cannot change a missing or corrupt
// input), and the version is read only while building a failure.
func (w *Worker) audioTracks(ctx context.Context, donor string) ([]mkvAudioTrack, error) {
	bin, err := w.mkvmergeBinary()
	if err != nil {
		return nil, err
	}
	var doc mkvIdentification
	_, err = mkvident.Identify(ctx, w.identify, bin, donor, "extract", func(raw []byte) error {
		var decodeErr error
		doc, decodeErr = decodeMkvIdentification(raw)
		return decodeErr
	})
	if err != nil {
		return nil, err
	}
	tracks := make([]mkvAudioTrack, 0, len(doc.Tracks))
	for _, track := range doc.Tracks {
		if track.Type != "audio" {
			continue
		}
		duration := parseNanoDuration(track.Properties.Duration)
		if duration <= 0 {
			duration = parseTagDuration(track.Properties.TagDuration)
		}
		tracks = append(tracks, mkvAudioTrack{ID: track.ID, Duration: duration})
	}
	return tracks, nil
}

// measureDonorTrack extracts one donor track to a scratch file, giving its own
// duration independently of mkvmerge's identification version. The scratch file
// is a raw elementary stream, so it is measured the same way a legacy raw staged
// output is.
func (w *Worker) measureDonorTrack(ctx context.Context, donor string, id int) (time.Duration, error) {
	bin, err := w.mkvextractBinary()
	if err != nil {
		return 0, err
	}
	dir, err := os.MkdirTemp("", "dubarr-donor-measure-*")
	if err != nil {
		return 0, err
	}
	defer os.RemoveAll(dir)
	out := filepath.Join(dir, "track.mka")
	outp, err := w.run(ctx, bin, "tracks", donor, fmt.Sprintf("%d:%s", id, out))
	if err != nil {
		return 0, fmt.Errorf("mkvextract track %d: %w: %s", id, err, firstLine(outp))
	}
	info, err := w.prober.Probe(ctx, out)
	if err != nil {
		return 0, fmt.Errorf("probe extracted donor track %d: %w", id, err)
	}
	length, source := w.extractionLength(ctx, out, info)
	w.debugf("extract: measured donor track %d: %v from %s", id, length, source)
	return length, nil
}

// audioPosition maps a probed track's container-wide stream index to its
// ordinal among the donor's audio streams; that ordinal pairs it with the
// matching mkvmerge audio entry.
func audioPosition(probed []probe.AudioTrack, streamIndex int) (int, error) {
	for i, track := range probed {
		if track.Index == streamIndex {
			return i, nil
		}
	}
	return -1, fmt.Errorf("audio stream %d not found in probe result", streamIndex)
}

// parseNanoDuration decodes mkvmerge's properties.duration, which is a JSON
// number of nanoseconds (occasionally a numeric string).
func parseNanoDuration(raw json.RawMessage) time.Duration {
	if len(raw) == 0 {
		return 0
	}
	var nanos float64
	if err := json.Unmarshal(raw, &nanos); err != nil {
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return 0
		}
		if v, err := strconv.ParseFloat(text, 64); err == nil {
			nanos = v
		} else {
			return 0
		}
	}
	if nanos <= 0 {
		return 0
	}
	return time.Duration(math.Round(nanos))
}

// parseTagDuration decodes mkvmerge's "HH:MM:SS.nnnnnnnnn" duration statistic.
func parseTagDuration(raw string) time.Duration {
	parts := strings.Split(strings.TrimSpace(raw), ":")
	if len(parts) != 3 {
		return 0
	}
	hours, errH := strconv.Atoi(parts[0])
	minutes, errM := strconv.Atoi(parts[1])
	seconds, errS := strconv.ParseFloat(parts[2], 64)
	if errH != nil || errM != nil || errS != nil || hours < 0 || minutes < 0 || seconds < 0 {
		return 0
	}
	return time.Duration(hours)*time.Hour +
		time.Duration(minutes)*time.Minute +
		time.Duration(math.Round(seconds*float64(time.Second)))
}

// measurePacketSpans measures one ffprobe packet pass and returns, per
// container stream index, that stream's span: its last packet end minus its
// first packet start. Rows without parseable timing (N/A or malformed) are
// skipped, so a missing index means "no packet timing for this stream", not a
// failed measurement. The selector is ffprobe's: "a" for every audio stream,
// "a:0" for the first.
func (w *Worker) measurePacketSpans(ctx context.Context, path, selector string) (map[int]time.Duration, error) {
	bin, err := ffprobeBinary()
	if err != nil {
		return nil, err
	}
	outp, err := w.run(ctx, bin, "-v", "error", "-select_streams", selector,
		"-show_entries", "packet=stream_index,pts_time,duration_time", "-of", "csv=p=0", path)
	if err != nil {
		return nil, fmt.Errorf("ffprobe %s packets: %w: %s", path, err, firstLine(outp))
	}

	type span struct{ start, end float64 }
	spans := make(map[int]span)
	for _, line := range strings.Split(string(outp), "\n") {
		fields := strings.Split(strings.TrimSpace(line), ",")
		if len(fields) < 2 {
			continue
		}
		index, err := strconv.Atoi(strings.TrimSpace(fields[0]))
		if err != nil {
			continue
		}
		pts, err := strconv.ParseFloat(strings.TrimSpace(fields[1]), 64)
		if err != nil {
			// N/A or a malformed row: no timing on this packet.
			continue
		}
		packetEnd := pts
		if len(fields) > 2 {
			if dur, err := strconv.ParseFloat(strings.TrimSpace(fields[2]), 64); err == nil {
				packetEnd = pts + dur
			}
		}
		got, ok := spans[index]
		if !ok {
			spans[index] = span{start: pts, end: packetEnd}
			continue
		}
		got.start = math.Min(got.start, pts)
		got.end = math.Max(got.end, packetEnd)
		spans[index] = got
	}

	lengths := make(map[int]time.Duration, len(spans))
	for index, got := range spans {
		if got.end <= got.start {
			continue
		}
		lengths[index] = time.Duration(math.Round((got.end - got.start) * float64(time.Second)))
	}
	return lengths, nil
}

// measureAudioLength measures a file's audio timeline from its packets: the
// last packet end minus the first packet start. It is the honest length for
// every shape the extractor writes (a Matroska track) and for a legacy raw
// elementary stream (ADTS, AC-3, DTS), where ffprobe's format duration is only a
// bitrate estimate. ok is false when no packet timing parsed, so the caller can
// fall back; the error is a failed ffprobe invocation, not a measurement.
func (w *Worker) measureAudioLength(ctx context.Context, path string) (time.Duration, bool, error) {
	spans, err := w.measurePacketSpans(ctx, path, "a:0")
	if err != nil {
		return 0, false, err
	}
	// a:0 resolves to exactly one stream index; anything else is not a
	// measurement to fall back from, so the probe duration stays the answer.
	if len(spans) != 1 {
		return 0, false, nil
	}
	var length time.Duration
	for _, got := range spans {
		length = got
	}
	return length, true, nil
}

// donorAudioLengths measures every audio stream of the donor in one packet
// pass, keyed by the container stream index probe.AudioTrack.Index and the
// approval selection carry. A selected track missing from the map has no packet
// timing and falls back to the metadata tiers.
func (w *Worker) donorAudioLengths(ctx context.Context, donor string) (map[int]time.Duration, error) {
	return w.measurePacketSpans(ctx, donor, "a")
}

// donorDuration resolves the length to validate an extracted track against:
// the selected stream's packet span, else its own probe duration, else
// mkvmerge's per-track value (Matroska only). It returns 0 and "none" when none
// is present, so each branch applies its own last resort (direct measure or
// container) without this function guessing.
func donorDuration(packets map[int]time.Duration, track probe.AudioTrack, mkvDuration time.Duration) (time.Duration, string) {
	if length, ok := packets[track.Index]; ok && length > 0 {
		return length, "packets"
	}
	if track.Duration > 0 {
		return track.Duration, "stream"
	}
	if mkvDuration > 0 {
		return mkvDuration, "mkvmerge"
	}
	return 0, "none"
}

// extractionLength returns the length to validate against and the source it came
// from: the audio packet timeline when it is exposed, else the probe's duration
// (the pre-existing number, kept as a fallback so a degraded measurement never
// becomes a new row failure).
func (w *Worker) extractionLength(ctx context.Context, path string, info *probe.MediaInfo) (time.Duration, string) {
	measured, ok, err := w.measureAudioLength(ctx, path)
	if err != nil {
		w.logf("extract: measure %s from packets: %v; using the probe duration %v", path, err, info.Duration)
	}
	if ok {
		return measured, "packets"
	}
	return info.Duration, "probe"
}

// stagedTrackDuration is the length recorded for a staged track: the measured
// packet span when extractionLength measured one, else the probe's estimate. It
// is pure so the choice can be proven without an ffprobe estimate that happens
// to be materially wrong.
func stagedTrackDuration(length time.Duration, source string, info *probe.MediaInfo) time.Duration {
	if source == "packets" {
		return length
	}
	return info.Duration
}

// stagedTrackBitrate is the bitrate recorded for a staged track. ffprobe reports
// no stream bitrate for AAC copied out of a raw ADTS elementary stream into
// Matroska (`aac,N/A`), so a zero falls back to what the staged file itself
// proves: its own size over the measured span. A zero must not reach the vault,
// because Transcode Rules treat an unknown value as non-matching and a min/max
// bitrate rule would silently stop applying (ADR-0010).
func stagedTrackBitrate(info *probe.MediaInfo, probed int, length time.Duration) int {
	if probed > 0 || info.Size <= 0 || length <= 0 {
		return probed
	}
	return int(math.Round(float64(info.Size) * 8 / length.Seconds()))
}

// validateExtraction re-probes an extracted file and checks it against the
// donor track it came from.
func (w *Worker) validateExtraction(ctx context.Context, path string, donor probe.AudioTrack, donorDuration time.Duration) error {
	extracted, err := w.prober.Probe(ctx, path)
	if err != nil {
		return fmt.Errorf("extract: probe output %s: %w", path, err)
	}
	return w.validateProbedExtraction(ctx, path, extracted, donor, donorDuration)
}

// validateProbedExtraction applies the extraction checks to an already-probed
// output. It is the seam that lets a test supply the probe result, including a
// deliberately wrong Duration, so the duration check can be shown to read the
// packet timeline rather than that field; production always enters through
// validateExtraction's own probe.
func (w *Worker) validateProbedExtraction(ctx context.Context, path string, extracted *probe.MediaInfo, donor probe.AudioTrack, donorDuration time.Duration) error {
	if len(extracted.Tracks) != 1 {
		return fmt.Errorf("extract: output %s has %d audio tracks, want exactly 1", path, len(extracted.Tracks))
	}
	got := extracted.Tracks[0]
	if !strings.EqualFold(got.Codec, donor.Codec) {
		return fmt.Errorf("extract: output %s codec %q, donor %q", path, got.Codec, donor.Codec)
	}
	if got.Channels != donor.Channels {
		return fmt.Errorf("extract: output %s has %d channels, donor %d", path, got.Channels, donor.Channels)
	}
	length, source := w.extractionLength(ctx, path, extracted)
	// Log the inputs before the comparison: a mismatch fails the row and the
	// staging directory is wiped, so a line emitted afterwards is never seen.
	w.debugf("extract: output %s measured=%v from %s, extracted probe duration=%v, donor reference=%v",
		path, length, source, extracted.Duration, donorDuration)
	if delta := length - donorDuration; delta > DurationTolerance || delta < -DurationTolerance {
		return fmt.Errorf("extract: output %s duration %v differs from donor %v by more than %v (measured from %s)",
			path, length, donorDuration, DurationTolerance, source)
	}
	return nil
}

func (w *Worker) mkvmergeBinary() (string, error) {
	return resolveTool(w.mkvmerge, "mkvmerge")
}

func (w *Worker) mkvextractBinary() (string, error) {
	return resolveTool(w.mkvextract, "mkvextract")
}

func (w *Worker) ffmpegBinary() (string, error) {
	return resolveTool(w.ffmpeg, "ffmpeg")
}

// ffprobeBinary resolves ffprobe for the packet-timeline measurement. It is not
// pinnable: measurement uses the same binary the prober already uses.
func ffprobeBinary() (string, error) {
	return resolveTool("", "ffprobe")
}

func resolveTool(pinned, name string) (string, error) {
	if pinned != "" {
		return pinned, nil
	}
	path, err := exec.LookPath(name)
	if err != nil {
		return "", fmt.Errorf("extract: %s not found on PATH: %w", name, err)
	}
	return path, nil
}

// firstLine keeps command diagnostics to one bounded line for the stored
// failure reason and logs.
func firstLine(out []byte) string {
	text := strings.TrimSpace(string(out))
	if idx := strings.IndexByte(text, '\n'); idx >= 0 {
		text = text[:idx]
	}
	const limit = 500
	if len(text) > limit {
		text = text[:limit]
	}
	if text == "" {
		return "(no output)"
	}
	return text
}
