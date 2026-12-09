package extract

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Subject412/dubarr/backend/internal/probe"
	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
)

// tool resolves a media binary, skipping the test when the host lacks it.
func tool(t *testing.T, name string) string {
	t.Helper()
	path, err := exec.LookPath(name)
	if err != nil {
		t.Skipf("%s not on PATH: %v", name, err)
	}
	return path
}

// writeTestWAV writes a 0.1 s mono 16-bit 8 kHz PCM WAV, a valid tiny Matroska
// payload source that needs no ffmpeg.
func writeTestWAV(t *testing.T, path string) {
	t.Helper()
	writeTestWAVTrack(t, path, 0.1, 1)
}

// writeTestWAVTrack writes a PCM WAV of the given length and channel count at
// 8 kHz, 16 bit.
func writeTestWAVTrack(t *testing.T, path string, seconds float64, channels int) {
	t.Helper()
	const sampleRate = 8000
	samples := int(math.Round(seconds * sampleRate))
	dataLen := samples * 2 * channels
	var buf bytes.Buffer
	buf.WriteString("RIFF")
	binary.Write(&buf, binary.LittleEndian, uint32(36+dataLen))
	buf.WriteString("WAVEfmt ")
	binary.Write(&buf, binary.LittleEndian, uint32(16))
	binary.Write(&buf, binary.LittleEndian, uint16(1))
	binary.Write(&buf, binary.LittleEndian, uint16(channels))
	binary.Write(&buf, binary.LittleEndian, uint32(sampleRate))
	binary.Write(&buf, binary.LittleEndian, uint32(sampleRate*2*channels))
	binary.Write(&buf, binary.LittleEndian, uint16(2*channels))
	binary.Write(&buf, binary.LittleEndian, uint16(16))
	buf.WriteString("data")
	binary.Write(&buf, binary.LittleEndian, uint32(dataLen))
	buf.Write(make([]byte, dataLen))
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatalf("write wav: %v", err)
	}
}

// buildDonor muxes one WAV audio track per language into a donor MKV.
func buildDonor(t *testing.T, dir, name string, langs ...string) string {
	t.Helper()
	mkvmerge := tool(t, "mkvmerge")
	out := filepath.Join(dir, name)
	args := []string{"-o", out, "--quiet"}
	for i, lang := range langs {
		wav := filepath.Join(dir, fmt.Sprintf("track-%d.wav", i))
		writeTestWAV(t, wav)
		args = append(args, "--language", "0:"+lang, wav)
	}
	if outp, err := exec.Command(mkvmerge, args...).CombinedOutput(); err != nil {
		t.Fatalf("mkvmerge: %v: %s", err, outp)
	}
	return out
}

// testDonorTrack is one audio track of a synthetic donor.
type testDonorTrack struct {
	lang     string
	seconds  float64
	channels int
}

// buildVideoDonor renders a tiny 25 fps MPEG-4 video track and muxes it in
// front of one PCM audio track per testDonorTrack with mkvmerge. This mirrors a
// real donor shape: the video stream occupies container index 0, so ffprobe's
// audio stream indices (1, 2, ...) no longer match mkvmerge's audio-only ids.
// The 25 fps rate is the donor operand the frame-rate ingest tests read.
func buildVideoDonor(t *testing.T, dir, name string, tracks ...testDonorTrack) string {
	t.Helper()
	return buildTracksDonor(t, dir, name, true, tracks...)
}

// buildAudioDonor muxes PCM audio tracks only, so container indices still line
// up with mkvmerge's audio ids.
func buildAudioDonor(t *testing.T, dir, name string, tracks ...testDonorTrack) string {
	t.Helper()
	return buildTracksDonor(t, dir, name, false, tracks...)
}

// buildUntaggedAudioDonor muxes PCM tracks like buildAudioDonor and then strips
// Matroska's per-track statistics tags. That is the remux shape #251 reported:
// neither ffprobe nor mkvmerge can state a per-track duration, so only the
// container and the packet timeline remain.
func buildUntaggedAudioDonor(t *testing.T, dir, name string, tracks ...testDonorTrack) string {
	t.Helper()
	donor := buildAudioDonor(t, dir, name, tracks...)
	propedit := tool(t, "mkvpropedit")
	if outp, err := exec.Command(propedit, donor, "--delete-track-statistics-tags").CombinedOutput(); err != nil {
		t.Fatalf("mkvpropedit: %v: %s", err, outp)
	}
	return donor
}

func buildTracksDonor(t *testing.T, dir, name string, withVideo bool, tracks ...testDonorTrack) string {
	t.Helper()
	mkvmerge := tool(t, "mkvmerge")

	args := []string{"-o", filepath.Join(dir, name), "--quiet"}
	if withVideo {
		ffmpeg := tool(t, "ffmpeg")
		video := filepath.Join(dir, "video.mkv")
		vid := exec.Command(ffmpeg, "-hide_banner", "-loglevel", "error", "-y",
			"-f", "lavfi", "-i", "testsrc=size=64x64:rate=25:duration=1",
			"-c:v", "mpeg4", "-an", video)
		if outp, err := vid.CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg video fixture: %v: %s", err, outp)
		}
		args = append(args, video)
	}
	for i, tr := range tracks {
		wav := filepath.Join(dir, fmt.Sprintf("track-%d.wav", i))
		writeTestWAVTrack(t, wav, tr.seconds, tr.channels)
		args = append(args, "--language", "0:"+tr.lang, wav)
	}
	if outp, err := exec.Command(mkvmerge, args...).CombinedOutput(); err != nil {
		t.Fatalf("mkvmerge donor: %v: %s", err, outp)
	}
	return filepath.Join(dir, name)
}

// buildMP4Donor renders an MP4 with one AAC audio track, the common WEB-DL
// donor shape issue #212 reported (no video needed to exercise extraction).
func buildMP4Donor(t *testing.T, dir, name, lang string, seconds float64, channels int) string {
	t.Helper()
	ffmpeg := tool(t, "ffmpeg")
	out := filepath.Join(dir, name)
	args := []string{
		"-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", fmt.Sprintf("sine=frequency=440:sample_rate=48000:duration=%g", seconds),
		"-ac", strconv.Itoa(channels),
		"-c:a", "aac", "-b:a", "128k",
		"-metadata:s:a:0", "language=" + lang,
		out,
	}
	if outp, err := exec.Command(ffmpeg, args...).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg mp4 donor: %v: %s", err, outp)
	}
	return out
}

// buildAACMatroskaDonor renders an AAC track and re-muxes it into Matroska, so
// the Matroska extraction branch sees the donor shape issue #212's follow-up
// reported: a lossless copy of an AAC stream.
func buildAACMatroskaDonor(t *testing.T, dir, name, lang string, seconds float64, channels int) string {
	t.Helper()
	src := buildMP4Donor(t, dir, "aac-source.mp4", lang, seconds, channels)
	mkvmerge := tool(t, "mkvmerge")
	out := filepath.Join(dir, name)
	if outp, err := exec.Command(mkvmerge, "-o", out, "--quiet",
		"--language", "0:"+lang, src).CombinedOutput(); err != nil {
		t.Fatalf("mkvmerge aac donor: %v: %s", err, outp)
	}
	return out
}

// buildFLACMatroskaDonor renders a FLAC track straight into Matroska, giving
// the raw-FLAC legacy shape (mkvextract writes FLAC header bytes) without a
// second container.
func buildFLACMatroskaDonor(t *testing.T, dir, name string, seconds float64, channels int) string {
	t.Helper()
	ffmpeg := tool(t, "ffmpeg")
	out := filepath.Join(dir, name)
	args := []string{
		"-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", fmt.Sprintf("sine=frequency=440:sample_rate=48000:duration=%g", seconds),
		"-ac", strconv.Itoa(channels),
		"-c:a", "flac",
		"-metadata:s:a:0", "language=pol",
		out,
	}
	if outp, err := exec.Command(ffmpeg, args...).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg flac donor: %v: %s", err, outp)
	}
	return out
}

// extractRawADTS extracts a donor's first audio track with mkvextract into path,
// producing the raw elementary stream the extraction worker stages. ffprobe can
// only estimate such a file's duration from the bitrate, which is the trap these
// tests exercise.
func extractRawADTS(t *testing.T, donor, path string) string {
	t.Helper()
	mkvextract := tool(t, "mkvextract")
	if outp, err := exec.Command(mkvextract, "tracks", donor, "0:"+path).CombinedOutput(); err != nil {
		t.Fatalf("mkvextract aac track: %v: %s", err, outp)
	}
	return path
}

// aacFixtureSeconds is the audio length the AAC fixtures are generated with.
// Their length is known by construction, so no test reads it back from the
// identification tool or from ffprobe's estimate.
const aacFixtureSeconds = 5

// aacFixtureLength is that length as a duration, the donor claim a complete
// extraction is expected to satisfy.
const aacFixtureLength = aacFixtureSeconds * time.Second

// injectedProbeDuration is the length live job 549's ffprobe reported for a
// 599.999 s raw ADTS track. Tests inject it into the probe result a validation
// sees; the duration check must not read it back.
const injectedProbeDuration = 9*time.Minute + 44*time.Second + 658*time.Millisecond

// probedAs reports what the validation sees for a raw extraction of path except
// for the Duration field, which is deliberately whatever the test says. It is
// the seam's input: the real file's packets supply the truth.
func probedAs(path string, duration time.Duration) *probe.MediaInfo {
	return &probe.MediaInfo{
		Path:     path,
		Duration: duration,
		Tracks:   []probe.AudioTrack{{Index: 0, Codec: "aac", Channels: 2}},
	}
}

type harness struct {
	t        *testing.T
	ctx      context.Context
	db       *store.Store
	settings *settings.Store
	data     string
	work     string
	worker   *Worker
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	tool(t, "ffprobe")
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	settingsStore := settings.New(st.DB)
	if err := settingsStore.Seed(context.Background(), dir); err != nil {
		t.Fatalf("seed settings: %v", err)
	}
	w, err := New(Dependencies{
		Store:    st,
		Settings: settingsStore,
		DataDir:  dir,
		Prober:   probe.New(probe.Dependencies{}),
		Logf:     func(string, ...any) {},
	})
	if err != nil {
		t.Fatalf("extract.New: %v", err)
	}
	// Seed writes the settled default WORK_DIR (<DATA_DIR>/temp); read it back
	// from the same Defaults table so this fixture cannot drift from it again.
	paths, _ := settings.Defaults(dir)[settings.KeyStoragePaths].(settings.StoragePaths)
	return &harness{
		t: t, ctx: context.Background(), db: st, settings: settingsStore,
		data: dir, work: paths.WorkDir, worker: w,
	}
}

// useEnglishReference pins the language policy these extraction tests exercise:
// the shipped default now holds the org token, which selects no reference
// without arr original-language metadata. Making en explicit keeps the tests
// proving that a policy-selected reference track is staged.
func (h *harness) useEnglishReference() {
	h.t.Helper()
	policy := settings.LanguagesPolicy{
		DonorLanguages:          []string{"pl", "en"},
		TargetLanguages:         []string{"pl"},
		ReferenceLanguages:      []string{"en"},
		OriginalLanguageFromArr: true,
		PreferOriginalLanguage:  true,
		ExportMode:              "rule_based",
	}
	raw, err := json.Marshal(policy)
	if err != nil {
		h.t.Fatalf("marshal languages policy: %v", err)
	}
	if err := h.settings.Set(h.ctx, settings.KeyLanguagesPolicy, raw); err != nil {
		h.t.Fatalf("set languages policy: %v", err)
	}
}

// seedExtracting registers a donor and approves every probed audio track, then
// returns its queue id. This mirrors the explicit approval Phase 4 requires: the
// extraction no longer derives a selection from languages.policy.
func (h *harness) seedExtracting(sourcePath string) int64 {
	h.t.Helper()
	return h.seedApproved(sourcePath, h.selectionFor(sourcePath))
}

// selectionFor probes sourcePath and selects every audio track (the first as
// mux). A file that cannot be probed still gets a non-empty synthetic selection,
// so a test can drive the extraction failure itself.
func (h *harness) selectionFor(sourcePath string) []store.ImportTrackSelection {
	h.t.Helper()
	media, err := h.worker.prober.Probe(h.ctx, sourcePath)
	if err != nil {
		return []store.ImportTrackSelection{{StreamIndex: 1, LangISO2: "pl", Mux: true}}
	}
	out := make([]store.ImportTrackSelection, 0, len(media.Tracks))
	for i, track := range media.Tracks {
		lang := track.LanguageISO1
		if lang == "" {
			lang = probe.ISO639_1(track.Language)
		}
		out = append(out, store.ImportTrackSelection{
			StreamIndex: track.Index,
			LangISO2:    lang,
			Mux:         i == 0,
		})
	}
	if len(out) == 0 {
		return []store.ImportTrackSelection{{StreamIndex: 1, LangISO2: "pl", Mux: true}}
	}
	return out
}

// seedApproved registers a candidate and records the explicit approval.
func (h *harness) seedApproved(sourcePath string, tracks []store.ImportTrackSelection) int64 {
	h.t.Helper()
	created, err := h.db.RecordImportCandidate(h.ctx, sourcePath, filepath.Base(sourcePath), 1)
	if err != nil || !created {
		h.t.Fatalf("RecordImportCandidate: created=%v err=%v", created, err)
	}
	var id int64
	if err := h.db.DB.QueryRowContext(h.ctx,
		`SELECT id FROM import_queue WHERE source_file_path = ?`, sourcePath).Scan(&id); err != nil {
		h.t.Fatalf("queue id: %v", err)
	}
	if err := h.db.ApproveImportCandidate(h.ctx, id, store.ImportApproval{Tracks: tracks}); err != nil {
		h.t.Fatalf("ApproveImportCandidate: %v", err)
	}
	return id
}

// seedExtractingEmpty marks a pending row extracting without recording any
// selection, the legacy/malformed shape extraction must fail clearly.
func (h *harness) seedExtractingEmpty(sourcePath string) int64 {
	h.t.Helper()
	created, err := h.db.RecordImportCandidate(h.ctx, sourcePath, filepath.Base(sourcePath), 1)
	if err != nil || !created {
		h.t.Fatalf("RecordImportCandidate: created=%v err=%v", created, err)
	}
	var id int64
	if err := h.db.DB.QueryRowContext(h.ctx,
		`SELECT id FROM import_queue WHERE source_file_path = ?`, sourcePath).Scan(&id); err != nil {
		h.t.Fatalf("queue id: %v", err)
	}
	if _, err := h.db.DB.ExecContext(h.ctx,
		`UPDATE import_queue SET status = 'extracting' WHERE id = ?`, id); err != nil {
		h.t.Fatalf("mark extracting: %v", err)
	}
	return id
}

func (h *harness) status(id int64) (status, errMsg string) {
	h.t.Helper()
	if err := h.db.DB.QueryRowContext(h.ctx,
		`SELECT status, COALESCE(error_message, '') FROM import_queue WHERE id = ?`, id).Scan(&status, &errMsg); err != nil {
		h.t.Fatalf("read status: %v", err)
	}
	return status, errMsg
}

func (h *harness) stagingDir(id int64) string {
	return filepath.Join(h.work, "extract", fmt.Sprintf("%d", id))
}

func TestExtractionSucceedsAndStagesLosslessTrack(t *testing.T) {
	h := newHarness(t)
	h.useEnglishReference()
	donor := buildDonor(t, t.TempDir(), "Movie 2021 PL.DUB.mkv", "pol", "eng")
	id := h.seedExtracting(donor)

	processed, err := h.worker.ProcessOnce(h.ctx)
	if err != nil {
		t.Fatalf("ProcessOnce: %v", err)
	}
	if !processed {
		t.Fatal("ProcessOnce processed = false, want true")
	}

	status, msg := h.status(id)
	if status != "completed" || msg != "" {
		t.Fatalf("status = %q err %q, want completed with no error", status, msg)
	}
	entries, err := os.ReadDir(h.stagingDir(id))
	if err != nil {
		t.Fatalf("staging dir: %v", err)
	}
	// The settled policy selects the Polish dub and the English reference.
	if len(entries) != 2 {
		t.Fatalf("staged files = %d, want 2 (pl dub + en reference)", len(entries))
	}
	for _, entry := range entries {
		if !strings.Contains(entry.Name(), ".pl.") && !strings.Contains(entry.Name(), ".en.") {
			t.Errorf("staging name = %q, want a language segment (.pl./.en.)", entry.Name())
		}
		out := filepath.Join(h.stagingDir(id), entry.Name())
		info, err := h.worker.prober.Probe(h.ctx, out)
		if err != nil {
			t.Fatalf("probe staged output: %v", err)
		}
		if len(info.Tracks) != 1 || info.Tracks[0].Codec != "pcm_s16le" || info.Tracks[0].Channels != 1 {
			t.Errorf("staged track %s = %+v, want one pcm_s16le mono track", entry.Name(), info.Tracks)
		}
	}

	// The queue is drained: a second pass has nothing to do.
	if processed, err := h.worker.ProcessOnce(h.ctx); err != nil || processed {
		t.Fatalf("second ProcessOnce = (%v, %v), want (false, nil)", processed, err)
	}
}

// TestVaultHookReceivesProbedBitrateAndSampleRate guards the metadata that
// Transcode Rules match on: an archived PCM track must carry the sample rate
// from its re-probe and a positive bitrate, not zeroes.
func TestVaultHookReceivesProbedBitrateAndSampleRate(t *testing.T) {
	h := newHarness(t)
	var captured []StagedTrack
	w, err := New(Dependencies{
		Store:    h.db,
		Settings: h.worker.settings,
		DataDir:  h.data,
		Prober:   h.worker.prober,
		VaultHook: func(_ context.Context, _ store.ImportExtractionJob, tracks []StagedTrack) error {
			captured = tracks
			return nil
		},
		Logf: func(string, ...any) {},
	})
	if err != nil {
		t.Fatalf("extract.New with vault hook: %v", err)
	}
	donor := buildAudioDonor(t, t.TempDir(), "Movie PL.mkv", testDonorTrack{lang: "pol", seconds: 0.1, channels: 1})
	id := h.seedExtracting(donor)
	if processed, err := w.ProcessOnce(h.ctx); err != nil || !processed {
		t.Fatalf("ProcessOnce = (%v, %v), want (true, nil)", processed, err)
	}
	if status, msg := h.status(id); status != "completed" || msg != "" {
		t.Fatalf("status = %q err %q, want completed", status, msg)
	}
	if len(captured) != 1 {
		t.Fatalf("vault hook got %d tracks, want 1", len(captured))
	}
	got := captured[0]
	if got.SampleRate != 8000 {
		t.Errorf("SampleRate = %d, want 8000", got.SampleRate)
	}
	if got.BitrateBPS <= 0 {
		t.Errorf("BitrateBPS = %d, want a positive probed bitrate", got.BitrateBPS)
	}
}

// TestVaultHookReceivesTheDonorFrameRate proves the ingest probe's video rate
// travels to every staged track of the donor: ADR-0032's container cross-check
// has no donor operand without it. buildVideoDonor renders at 25 fps.
func TestVaultHookReceivesTheDonorFrameRate(t *testing.T) {
	h := newHarness(t)
	var captured []StagedTrack
	w, err := New(Dependencies{
		Store:    h.db,
		Settings: h.worker.settings,
		DataDir:  h.data,
		Prober:   h.worker.prober,
		VaultHook: func(_ context.Context, _ store.ImportExtractionJob, tracks []StagedTrack) error {
			captured = tracks
			return nil
		},
		Logf: func(string, ...any) {},
	})
	if err != nil {
		t.Fatalf("extract.New with vault hook: %v", err)
	}
	donor := buildVideoDonor(t, t.TempDir(), "Frame Rate Donor.mkv",
		testDonorTrack{lang: "pol", seconds: 1, channels: 1},
		testDonorTrack{lang: "eng", seconds: 1, channels: 2},
	)
	id := h.seedExtracting(donor)
	if processed, err := w.ProcessOnce(h.ctx); err != nil || !processed {
		t.Fatalf("ProcessOnce = (%v, %v), want (true, nil)", processed, err)
	}
	if status, msg := h.status(id); status != "completed" || msg != "" {
		t.Fatalf("status = %q err %q, want completed", status, msg)
	}
	if len(captured) == 0 {
		t.Fatal("vault hook got no tracks")
	}
	for _, track := range captured {
		if track.SourceFPS != 25 {
			t.Errorf("%s: SourceFPS = %v, want 25", track.Language, track.SourceFPS)
		}
	}
}

// TestExtractionLogsWhenTheDonorHasNoFrameRate pins the non-fatal degradation:
// an audio-only donor still extracts, one debug line says the cross-check will
// fall back to the measured factor, and every staged track carries no donor
// rate — a guess here would silently feed the ADR-0032 cross-check.
func TestExtractionLogsWhenTheDonorHasNoFrameRate(t *testing.T) {
	h := newHarness(t)
	var lines []string
	var captured []StagedTrack
	w, err := New(Dependencies{
		Store:    h.db,
		Settings: h.worker.settings,
		DataDir:  h.data,
		Prober:   h.worker.prober,
		VaultHook: func(_ context.Context, _ store.ImportExtractionJob, tracks []StagedTrack) error {
			captured = tracks
			return nil
		},
		Logf: func(string, ...any) {},
		Debugf: func(format string, args ...any) {
			lines = append(lines, fmt.Sprintf(format, args...))
		},
	})
	if err != nil {
		t.Fatalf("extract.New with debug capture: %v", err)
	}
	donor := buildAudioDonor(t, t.TempDir(), "Audio Only Donor.mkv",
		testDonorTrack{lang: "pol", seconds: 0.1, channels: 1})
	id := h.seedExtracting(donor)
	if processed, err := w.ProcessOnce(h.ctx); err != nil || !processed {
		t.Fatalf("ProcessOnce = (%v, %v), want (true, nil)", processed, err)
	}
	if status, msg := h.status(id); status != "completed" || msg != "" {
		t.Fatalf("status = %q err %q, want completed", status, msg)
	}
	if len(captured) == 0 {
		t.Fatal("vault hook got no tracks")
	}
	for _, track := range captured {
		if track.SourceFPS != 0 {
			t.Errorf("%s: SourceFPS = %v, want 0 (no donor rate to guess)", track.Language, track.SourceFPS)
		}
	}
	for _, line := range lines {
		if strings.Contains(line, "states no usable video frame rate") {
			return
		}
	}
	t.Fatalf("no frame-rate fallback debug line in %v", lines)
}

// TestExtractionStagesTheConfirmedLanguage proves the approved language travels
// past the probe: an untagged donor track named Polish is staged as a .pl. file
// and handed to the vault as "pl", not as the probe's "und".
func TestExtractionStagesTheConfirmedLanguage(t *testing.T) {
	h := newHarness(t)
	var captured []StagedTrack
	w, err := New(Dependencies{
		Store:    h.db,
		Settings: h.worker.settings,
		DataDir:  h.data,
		Prober:   h.worker.prober,
		VaultHook: func(_ context.Context, _ store.ImportExtractionJob, tracks []StagedTrack) error {
			captured = tracks
			return nil
		},
		Logf: func(string, ...any) {},
	})
	if err != nil {
		t.Fatalf("extract.New with vault hook: %v", err)
	}
	donor := buildAudioDonor(t, t.TempDir(), "Movie UND.mkv", testDonorTrack{lang: "und", seconds: 0.1, channels: 1})
	id := h.seedApproved(donor, []store.ImportTrackSelection{{
		StreamIndex: 0, LangISO2: "pl", LanguageConfirmed: true, Mux: true,
	}})
	if processed, err := w.ProcessOnce(h.ctx); err != nil || !processed {
		t.Fatalf("ProcessOnce = (%v, %v), want (true, nil)", processed, err)
	}
	if status, msg := h.status(id); status != "completed" || msg != "" {
		t.Fatalf("status = %q err %q, want completed", status, msg)
	}
	if len(captured) != 1 {
		t.Fatalf("vault hook got %d tracks, want 1", len(captured))
	}
	if captured[0].Language != "pl" {
		t.Errorf("StagedTrack.Language = %q, want the confirmed pl", captured[0].Language)
	}
	if name := filepath.Base(captured[0].Path); !strings.Contains(name, ".pl.") {
		t.Errorf("staged file = %q, want it named for the chosen language", name)
	}
}

// stagedByLang returns the staged output whose name contains segment (".pl.",
// ".en."), or "" when none does.
func (h *harness) stagedByLang(id int64, segment string) string {
	h.t.Helper()
	entries, err := os.ReadDir(h.stagingDir(id))
	if err != nil {
		h.t.Fatalf("staging dir: %v", err)
	}
	for _, entry := range entries {
		if strings.Contains(entry.Name(), segment) {
			return filepath.Join(h.stagingDir(id), entry.Name())
		}
	}
	return ""
}

// assertStagedTrack re-probes one staged file and checks codec, channels and
// duration against the donor track it came from.
func (h *harness) assertStagedTrack(path, codec string, channels int, duration time.Duration) {
	h.t.Helper()
	if path == "" {
		h.t.Fatal("expected a staged output, found none")
	}
	info, err := h.worker.prober.Probe(h.ctx, path)
	if err != nil {
		h.t.Fatalf("probe staged %s: %v", path, err)
	}
	if len(info.Tracks) != 1 {
		h.t.Fatalf("%s has %d audio tracks, want 1", path, len(info.Tracks))
	}
	got := info.Tracks[0]
	if got.Codec != codec || got.Channels != channels {
		h.t.Errorf("%s = %s/%d channels, want %s/%d", path, got.Codec, got.Channels, codec, channels)
	}
	if delta := info.Duration - duration; delta > DurationTolerance || delta < -DurationTolerance {
		h.t.Errorf("%s duration %v, want %v (±%v)", path, info.Duration, duration, DurationTolerance)
	}
}

// The direct donor measurement is the fallback for mkvmerge versions that do
// not report per-track statistics in JSON identification.
func TestMeasureDonorTrackReportsOwnDuration(t *testing.T) {
	h := newHarness(t)
	donor := buildAudioDonor(t, t.TempDir(), "Unequal.mkv",
		testDonorTrack{lang: "pol", seconds: 3, channels: 1},
		testDonorTrack{lang: "eng", seconds: 10, channels: 1})
	mkvTracks, err := h.worker.audioTracks(h.ctx, donor)
	if err != nil {
		t.Fatalf("audioTracks: %v", err)
	}
	if len(mkvTracks) < 2 {
		t.Fatalf("audioTracks = %d tracks, want 2", len(mkvTracks))
	}
	first := mkvTracks[0]
	got, err := h.worker.measureDonorTrack(h.ctx, donor, first.ID)
	if err != nil {
		t.Fatalf("measureDonorTrack: %v", err)
	}
	if delta := got - 3*time.Second; delta > 100*time.Millisecond || delta < -100*time.Millisecond {
		t.Errorf("measured duration = %v, want about 3s", got)
	}
}

// TestExtractionPairsAudioTracksPositionallyWithVideoStream is the M3-1 review
// regression: a donor with a video stream shifts ffprobe's audio stream indices
// to 1..N while mkvmerge's audio-only id list starts at 0..N-1, so indexing the
// id list by the ffprobe stream index panicked.
func TestExtractionPairsAudioTracksPositionallyWithVideoStream(t *testing.T) {
	h := newHarness(t)
	h.useEnglishReference()
	donor := buildVideoDonor(t, t.TempDir(), "Video Donor.mkv",
		testDonorTrack{lang: "pol", seconds: 1, channels: 1},
		testDonorTrack{lang: "eng", seconds: 1, channels: 2},
	)
	id := h.seedExtracting(donor)

	processed, err := h.worker.ProcessOnce(h.ctx)
	if err != nil || !processed {
		t.Fatalf("ProcessOnce = (%v, %v), want (true, nil)", processed, err)
	}
	if status, msg := h.status(id); status != "completed" || msg != "" {
		t.Fatalf("status = %q err %q, want completed with no error", status, msg)
	}
	// Distinct channel counts prove the positional pairing is correct, not just
	// that extraction happened to survive.
	h.assertStagedTrack(h.stagedByLang(id, ".pl."), "pcm_s16le", 1, time.Second)
	h.assertStagedTrack(h.stagedByLang(id, ".en."), "pcm_s16le", 2, time.Second)
}

// TestExtractionValidatesPerTrackDonorDuration covers the review case where
// unequal-length donor audio tracks were validated against the container
// duration (here 10s) and falsely failed.
func TestExtractionValidatesPerTrackDonorDuration(t *testing.T) {
	h := newHarness(t)
	h.useEnglishReference()
	donor := buildAudioDonor(t, t.TempDir(), "Unequal Donor.mkv",
		testDonorTrack{lang: "pol", seconds: 3, channels: 1},
		testDonorTrack{lang: "eng", seconds: 10, channels: 1},
	)
	media, err := h.worker.prober.Probe(h.ctx, donor)
	if err != nil {
		t.Fatalf("probe donor: %v", err)
	}
	if media.Duration < 9*time.Second {
		t.Fatalf("donor container duration = %v, want the 10s track's length", media.Duration)
	}
	id := h.seedExtracting(donor)

	processed, err := h.worker.ProcessOnce(h.ctx)
	if err != nil || !processed {
		t.Fatalf("ProcessOnce = (%v, %v), want (true, nil)", processed, err)
	}
	if status, msg := h.status(id); status != "completed" || msg != "" {
		t.Fatalf("status = %q err %q, want completed with no error (probed pl track duration %v, container %v)",
			status, msg, media.Tracks[0].Duration, media.Duration)
	}
	// The 3s track must validate against 3s, not the 10s container duration.
	h.assertStagedTrack(h.stagedByLang(id, ".pl."), "pcm_s16le", 1, 3*time.Second)
	h.assertStagedTrack(h.stagedByLang(id, ".en."), "pcm_s16le", 1, 10*time.Second)
}

// TestExtractionOfShorterTrackInLongerContainer is #251 row A in miniature: a
// real remux shape with no per-track duration in either tool, so the container
// (the longer track) is the only metadata either tool can offer. Both tracks are
// PCM with the same channel count, so nothing but the packet timeline can tell
// the approved 3s Polish track from the 10s container. Approving only the short
// track must complete and stage it at its own length; falling back to the
// container would exceed DurationTolerance and fail the job.
func TestExtractionOfShorterTrackInLongerContainer(t *testing.T) {
	h := newHarness(t)
	donor := buildUntaggedAudioDonor(t, t.TempDir(), "Shorter Track Donor.mkv",
		testDonorTrack{lang: "pol", seconds: 3, channels: 1},
		testDonorTrack{lang: "eng", seconds: 10, channels: 1})

	media, err := h.worker.prober.Probe(h.ctx, donor)
	if err != nil {
		t.Fatalf("probe donor: %v", err)
	}
	if len(media.Tracks) != 2 {
		t.Fatalf("donor audio tracks = %d, want 2", len(media.Tracks))
	}
	if delta := media.Duration - 10*time.Second; delta > 200*time.Millisecond || delta < -200*time.Millisecond {
		t.Fatalf("donor container duration = %v, want the 10s track's length", media.Duration)
	}
	for _, track := range media.Tracks {
		if track.Duration != 0 {
			t.Fatalf("stream %d duration = %v, want 0 (statistics tags stripped)", track.Index, track.Duration)
		}
	}

	short := media.Tracks[0]
	if short.Index != 0 {
		t.Fatalf("short track index = %d, want 0; the fixture's track order drifted", short.Index)
	}
	if gap := media.Duration - 3*time.Second; gap <= DurationTolerance {
		t.Fatalf("container gap %v not greater than DurationTolerance %v; the fixture cannot catch a container fallback", gap, DurationTolerance)
	}
	id := h.seedApproved(donor, []store.ImportTrackSelection{{
		StreamIndex: short.Index, LangISO2: "pl", Mux: true,
	}})

	processed, err := h.worker.ProcessOnce(h.ctx)
	if err != nil || !processed {
		t.Fatalf("ProcessOnce = (%v, %v), want (true, nil)", processed, err)
	}
	if status, msg := h.status(id); status != "completed" || msg != "" {
		t.Fatalf("status = %q err %q, want completed with no error (probed pl track duration %v, container %v)",
			status, msg, short.Duration, media.Duration)
	}
	entries, err := os.ReadDir(h.stagingDir(id))
	if err != nil {
		t.Fatalf("staging dir: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("staged files = %d, want only the approved pl track", len(entries))
	}
	// 3s, not the 10s container the untagged donor advertises.
	h.assertStagedTrack(h.stagedByLang(id, ".pl."), "pcm_s16le", 1, 3*time.Second)
}

func TestExtractionFailsOnCorruptDonorAndWipesStaging(t *testing.T) {
	h := newHarness(t)
	dir := t.TempDir()
	donor := filepath.Join(dir, "broken.mkv")
	if err := os.WriteFile(donor, []byte("this is not matroska"), 0o600); err != nil {
		t.Fatalf("write corrupt donor: %v", err)
	}
	id := h.seedExtracting(donor)

	// Simulate debris from an interrupted run so cleanup is observable.
	if err := os.MkdirAll(h.stagingDir(id), 0o700); err != nil {
		t.Fatalf("seed staging: %v", err)
	}
	if err := os.WriteFile(filepath.Join(h.stagingDir(id), "junk.mka"), []byte("junk"), 0o600); err != nil {
		t.Fatalf("seed junk: %v", err)
	}

	processed, err := h.worker.ProcessOnce(h.ctx)
	if err != nil || !processed {
		t.Fatalf("ProcessOnce = (%v, %v), want (true, nil)", processed, err)
	}
	status, msg := h.status(id)
	if status != "failed" || msg == "" {
		t.Fatalf("status = %q err %q, want failed with a reason", status, msg)
	}
	if _, err := os.Stat(h.stagingDir(id)); !os.IsNotExist(err) {
		t.Fatalf("staging dir still present after failure (stat err = %v)", err)
	}
}

func TestExtractionFailsOnMissingDonor(t *testing.T) {
	h := newHarness(t)
	id := h.seedExtracting(filepath.Join(t.TempDir(), "gone.mkv"))

	processed, err := h.worker.ProcessOnce(h.ctx)
	if err != nil || !processed {
		t.Fatalf("ProcessOnce = (%v, %v), want (true, nil)", processed, err)
	}
	status, msg := h.status(id)
	if status != "failed" || !strings.Contains(msg, "no such file") {
		t.Fatalf("status = %q err %q, want failed mentioning the missing donor", status, msg)
	}
	if _, err := os.Stat(h.stagingDir(id)); !os.IsNotExist(err) {
		t.Fatalf("staging dir present after missing donor (stat err = %v)", err)
	}
}

func TestSelectTracksUsesRecordedStreamIndexes(t *testing.T) {
	media := &probe.MediaInfo{Tracks: []probe.AudioTrack{
		{Index: 0, LanguageISO1: "en"},
		{Index: 1, LanguageISO1: "pl", Title: "Director commentary"},
		{Index: 2, LanguageISO1: "en"},
	}}
	job := store.ImportExtractionJob{ID: 1, SourceFilePath: "/w/donor.mkv"}
	got, err := selectTracks(job, []store.ImportTrackSelection{{StreamIndex: 2, LangISO2: "en"}}, media)
	if err != nil {
		t.Fatalf("selectTracks: %v", err)
	}
	if len(got) != 1 || got[0].Track.Index != 2 {
		t.Fatalf("selected = %+v, want exactly stream index 2", got)
	}
}

// TestSelectTracksAcceptsAConfirmedUntaggedTrack pins the named-und path: an
// untagged probe is accepted when the operator named it, and the staged
// language is the approval's choice, not anything the probe could not supply.
func TestSelectTracksAcceptsAConfirmedUntaggedTrack(t *testing.T) {
	media := &probe.MediaInfo{Tracks: []probe.AudioTrack{{Index: 1, LanguageISO2B: "und"}}}
	job := store.ImportExtractionJob{ID: 1, SourceFilePath: "/w/donor.mkv"}

	got, err := selectTracks(job,
		[]store.ImportTrackSelection{{StreamIndex: 1, LangISO2: "pl", LanguageConfirmed: true}}, media)
	if err != nil {
		t.Fatalf("selectTracks: %v", err)
	}
	if len(got) != 1 || got[0].Track.Index != 1 || got[0].Language != "pl" {
		t.Fatalf("selected = %+v, want stream 1 staged as pl", got)
	}

	if _, err := selectTracks(job,
		[]store.ImportTrackSelection{{StreamIndex: 1, LangISO2: "pl"}}, media); err == nil {
		t.Fatal("an unconfirmed untagged track was accepted")
	}
}

// TestSelectTracksRefusesAChangedProbeEvenWhenConfirmed is the file-replaced
// guard: the confirmation was about the donor as approved, so a fresh probe that
// disagrees with the recorded probed language refuses the job even when the
// operator confirmed a language.
func TestSelectTracksRefusesAChangedProbeEvenWhenConfirmed(t *testing.T) {
	job := store.ImportExtractionJob{ID: 1, SourceFilePath: "/w/donor.mkv"}
	selection := store.ImportTrackSelection{
		StreamIndex: 1, LangISO2: "pl", ProbedLangISO2: "pl", LanguageConfirmed: true,
	}

	changed := &probe.MediaInfo{Tracks: []probe.AudioTrack{{Index: 1, LanguageISO1: "en", LanguageISO2B: "eng"}}}
	if _, err := selectTracks(job, []store.ImportTrackSelection{selection}, changed); err == nil {
		t.Fatal("a changed probe was accepted after confirmation")
	}

	untagged := &probe.MediaInfo{Tracks: []probe.AudioTrack{{Index: 1, LanguageISO2B: "und"}}}
	if _, err := selectTracks(job, []store.ImportTrackSelection{selection}, untagged); err == nil {
		t.Fatal("a probe that lost its tag was accepted after confirmation")
	}

	same := &probe.MediaInfo{Tracks: []probe.AudioTrack{{Index: 1, LanguageISO1: "pl", LanguageISO2B: "pol"}}}
	got, err := selectTracks(job, []store.ImportTrackSelection{selection}, same)
	if err != nil || len(got) != 1 || got[0].Language != "pl" {
		t.Fatalf("matching probe = (%+v, %v), want stream staged as pl", got, err)
	}
}

func TestExtractFailsWithNoRecordedTracks(t *testing.T) {
	media := &probe.MediaInfo{Tracks: []probe.AudioTrack{{Index: 0, LanguageISO1: "pl"}}}
	_, err := selectTracks(store.ImportExtractionJob{ID: 1}, nil, media)
	if err == nil || !strings.Contains(err.Error(), "no donor tracks were recorded") {
		t.Fatalf("error = %v, want a no-recorded-tracks refusal", err)
	}
}

func TestExtractFailsWhenLanguageChanged(t *testing.T) {
	media := &probe.MediaInfo{Tracks: []probe.AudioTrack{{Index: 1, LanguageISO1: "en"}}}
	_, err := selectTracks(store.ImportExtractionJob{ID: 1},
		[]store.ImportTrackSelection{{StreamIndex: 1, LangISO2: "pl"}}, media)
	if err == nil || !strings.Contains(err.Error(), "not the recorded") {
		t.Fatalf("error = %v, want a language-changed refusal", err)
	}
}

// TestSelectTracksDefaultsMissingRoleToArchival pins the legacy approval shape:
// a selection JSON written before track_role existed carries no field at all and
// must select as archival, never as a compressible reference.
func TestSelectTracksDefaultsMissingRoleToArchival(t *testing.T) {
	var selection store.ImportTrackSelection
	if err := json.Unmarshal([]byte(`{"stream_index":2,"lang_iso2":"en"}`), &selection); err != nil {
		t.Fatalf("decode legacy selection: %v", err)
	}
	if selection.TrackRole != "" {
		t.Fatalf("legacy TrackRole = %q, want the zero value", selection.TrackRole)
	}
	media := &probe.MediaInfo{Tracks: []probe.AudioTrack{{Index: 2, LanguageISO1: "en"}}}
	got, err := selectTracks(store.ImportExtractionJob{ID: 1}, []store.ImportTrackSelection{selection}, media)
	if err != nil {
		t.Fatalf("selectTracks: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("selected %d tracks, want 1", len(got))
	}
	if got[0].Role != store.TrackRoleArchival {
		t.Errorf("selected role = %q, want the normalised archival", got[0].Role)
	}
	if effective := got[0].Role.Effective(); effective != store.TrackRoleArchival {
		t.Errorf("selected role Effective() = %q, want archival", effective)
	}
}

// TestStagedTrackCarriesRoleFromSelection proves the role the approval recorded
// survives extraction: the target track is staged archival, the reference-only
// track reference, so the vault writer can persist it.
func TestStagedTrackCarriesRoleFromSelection(t *testing.T) {
	h := newHarness(t)
	var captured []StagedTrack
	w, err := New(Dependencies{
		Store:    h.db,
		Settings: h.worker.settings,
		DataDir:  h.data,
		Prober:   h.worker.prober,
		VaultHook: func(_ context.Context, _ store.ImportExtractionJob, tracks []StagedTrack) error {
			captured = tracks
			return nil
		},
		Logf: func(string, ...any) {},
	})
	if err != nil {
		t.Fatalf("extract.New with vault hook: %v", err)
	}
	donor := buildAudioDonor(t, t.TempDir(), "Movie Roles.mkv",
		testDonorTrack{lang: "pol", seconds: 0.1, channels: 1},
		testDonorTrack{lang: "eng", seconds: 0.1, channels: 1})
	id := h.seedApproved(donor, []store.ImportTrackSelection{
		{StreamIndex: 0, LangISO2: "pl", Mux: true, TrackRole: store.TrackRoleArchival},
		{StreamIndex: 1, LangISO2: "en", TrackRole: store.TrackRoleReference},
	})
	if processed, err := w.ProcessOnce(h.ctx); err != nil || !processed {
		t.Fatalf("ProcessOnce = (%v, %v), want (true, nil)", processed, err)
	}
	if status, msg := h.status(id); status != "completed" || msg != "" {
		t.Fatalf("status = %q err %q, want completed", status, msg)
	}
	if len(captured) != 2 {
		t.Fatalf("vault hook got %d tracks, want 2", len(captured))
	}
	byLang := make(map[string]StagedTrack, len(captured))
	for _, track := range captured {
		byLang[track.Language] = track
	}
	for _, want := range []struct {
		lang string
		role store.TrackRole
	}{
		{lang: "pl", role: store.TrackRoleArchival},
		{lang: "en", role: store.TrackRoleReference},
	} {
		got, ok := byLang[want.lang]
		if !ok {
			t.Fatalf("no staged track for %s (got %v)", want.lang, captured)
		}
		if effective := got.Role.Effective(); effective != want.role {
			t.Errorf("staged %s role = %q, want %q", want.lang, effective, want.role)
		}
		// P3 fills the provenance from the pre-encode probe; before that both
		// fields are the zero value for every byte-copied track.
		if got.SourceCodec != "" || got.SourceChannelCount != 0 {
			t.Errorf("staged %s provenance = %q/%d, want zero before P3",
				want.lang, got.SourceCodec, got.SourceChannelCount)
		}
	}
}

func TestExtractionFailsWithoutRecordedSelection(t *testing.T) {
	h := newHarness(t)
	donor := buildDonor(t, t.TempDir(), "Looks Like A Donor PL.DUB.mkv", "pol", "eng")
	id := h.seedExtractingEmpty(donor)

	processed, err := h.worker.ProcessOnce(h.ctx)
	if err != nil || !processed {
		t.Fatalf("ProcessOnce = (%v, %v), want (true, nil)", processed, err)
	}
	status, msg := h.status(id)
	if status != "failed" || !strings.Contains(msg, "no donor tracks were recorded") {
		t.Fatalf("status = %q err %q, want failed with a no-recorded-tracks reason", status, msg)
	}
	if _, err := os.Stat(h.stagingDir(id)); !os.IsNotExist(err) {
		t.Fatalf("staging dir present after missing selection (stat err = %v)", err)
	}
}

func TestStartReapsStaleStagingAndProcessesQueue(t *testing.T) {
	h := newHarness(t)
	stale := filepath.Join(h.work, "extract", "999")
	if err := os.MkdirAll(stale, 0o700); err != nil {
		t.Fatalf("mkdir stale: %v", err)
	}
	old := time.Now().Add(-24 * time.Hour)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatalf("chtimes: %v", err)
	}

	donor := buildDonor(t, t.TempDir(), "Reaped.mkv", "pol")
	id := h.seedExtracting(donor)

	h.worker.Start(h.ctx)
	defer h.worker.Stop()

	// Start reaps synchronously, before the loop goroutine is launched.
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale staging dir not reaped (stat err = %v)", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if status, _ := h.status(id); status == "completed" {
			break
		}
		if time.Now().After(deadline) {
			status, msg := h.status(id)
			t.Fatalf("queue row not processed: status = %q err %q", status, msg)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestValidateExtractionRejectsMismatch(t *testing.T) {
	h := newHarness(t)
	out := buildDonor(t, t.TempDir(), "probe.mka", "pol")
	donor := probe.AudioTrack{Index: 0, Codec: "pcm_s16le", Channels: 1}
	info, err := h.worker.prober.Probe(h.ctx, out)
	if err != nil {
		t.Fatalf("probe fixture: %v", err)
	}

	if err := h.worker.validateExtraction(h.ctx, out, donor, info.Duration); err != nil {
		t.Fatalf("matching track rejected: %v", err)
	}
	badCodec := donor
	badCodec.Codec = "aac"
	if err := h.worker.validateExtraction(h.ctx, out, badCodec, info.Duration); err == nil {
		t.Error("codec mismatch accepted")
	}
	badChannels := donor
	badChannels.Channels = 6
	if err := h.worker.validateExtraction(h.ctx, out, badChannels, info.Duration); err == nil {
		t.Error("channel mismatch accepted")
	}
	if err := h.worker.validateExtraction(h.ctx, out, donor, info.Duration+DurationTolerance+time.Second); err == nil {
		t.Error("duration mismatch accepted")
	}
}

// TestMeasureAudioLengthFromPacketTiming proves the primitive from fixed ffprobe
// output alone: the length is the last packet's end minus the first packet's
// start, never the format duration. No file and no real ffprobe are involved, so
// the assertion cannot be rescued by a toolchain whose ADTS estimate happens to
// be accurate.
func TestMeasureAudioLengthFromPacketTiming(t *testing.T) {
	cases := []struct {
		name string
		csv  string
		want time.Duration
	}{
		{
			// Two packets of 32 ms starting at 0: last end 5.032, first start 0.
			name: "zero start",
			csv:  "0,0.000000,0.032000\n0,5.000000,0.032000\n",
			want: 5*time.Second + 32*time.Millisecond,
		},
		{
			// The same span offset by 10 s: the first start is subtracted, and a
			// row without timing is skipped rather than aborting the parse.
			name: "non-zero start with a gap row",
			csv:  "0,10.000000,0.032000\n0,N/A,N/A\n0,15.000000,0.032000\n",
			want: 5*time.Second + 32*time.Millisecond,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			w, err := New(Dependencies{
				Store:  h.db,
				Prober: h.worker.prober,
				Logf:   func(string, ...any) {},
			})
			if err != nil {
				t.Fatalf("extract.New: %v", err)
			}
			var called []string
			w.run = func(_ context.Context, name string, args ...string) ([]byte, error) {
				called = append([]string{name}, args...)
				return []byte(tc.csv), nil
			}

			got, ok, err := w.measureAudioLength(h.ctx, "packets.mka")
			if err != nil {
				t.Fatalf("measureAudioLength: %v", err)
			}
			if !ok {
				t.Fatal("measureAudioLength reported no packet timing for a parseable CSV")
			}
			if delta := got - tc.want; delta > time.Millisecond || delta < -time.Millisecond {
				t.Errorf("measured length = %v, want %v", got, tc.want)
			}
			joined := strings.Join(called, " ")
			if !strings.Contains(joined, "-select_streams a:0") ||
				!strings.Contains(joined, "packet=stream_index,pts_time,duration_time") {
				t.Errorf("measurement command = %q, want an audio packet-timing query", joined)
			}
		})
	}
}

// TestMeasurePacketSpansGroupsByStreamIndex pins the shared parser: one pass
// returns a span per container stream index, non-zero starts are subtracted and
// an N/A row is skipped without losing the stream it belongs to.
func TestMeasurePacketSpansGroupsByStreamIndex(t *testing.T) {
	h := newHarness(t)
	w, err := New(Dependencies{
		Store:  h.db,
		Prober: h.worker.prober,
		Logf:   func(string, ...any) {},
	})
	if err != nil {
		t.Fatalf("extract.New: %v", err)
	}
	csv := strings.Join([]string{
		"1,10.000000,0.032000",
		"2,0.500000,0.032000",
		"1,N/A,N/A",
		"2,5.500000,0.032000",
		"1,15.000000,0.032000",
		"2,10.500000,0.032000",
	}, "\n") + "\n"
	var called []string
	w.run = func(_ context.Context, name string, args ...string) ([]byte, error) {
		called = append([]string{name}, args...)
		return []byte(csv), nil
	}

	spans, err := w.measurePacketSpans(h.ctx, "donor.mkv", "a")
	if err != nil {
		t.Fatalf("measurePacketSpans: %v", err)
	}
	if len(spans) != 2 {
		t.Fatalf("spans = %v, want two stream indexes", spans)
	}
	for index, want := range map[int]time.Duration{
		1: 5*time.Second + 32*time.Millisecond,
		2: 10*time.Second + 32*time.Millisecond,
	} {
		got, ok := spans[index]
		if !ok {
			t.Fatalf("stream index %d missing from spans %v", index, spans)
		}
		if delta := got - want; delta > time.Millisecond || delta < -time.Millisecond {
			t.Errorf("span[%d] = %v, want %v", index, got, want)
		}
	}
	joined := strings.Join(called, " ")
	if !strings.Contains(joined, "-select_streams a") ||
		!strings.Contains(joined, "packet=stream_index,pts_time,duration_time") {
		t.Errorf("measurement command = %q, want an audio packet-timing query keyed by stream index", joined)
	}
}

// TestDonorAudioLengthsMeasuresEachSelectedStream is the #251 shape: a two-track
// remux with no per-track duration anywhere. The container is the longer track's
// length, so only the packet spans can tell the selected short track its own.
func TestDonorAudioLengthsMeasuresEachSelectedStream(t *testing.T) {
	h := newHarness(t)
	donor := buildUntaggedAudioDonor(t, t.TempDir(), "Untagged Donor.mkv",
		testDonorTrack{lang: "pol", seconds: 3, channels: 1},
		testDonorTrack{lang: "eng", seconds: 10, channels: 1})

	media, err := h.worker.prober.Probe(h.ctx, donor)
	if err != nil {
		t.Fatalf("probe donor: %v", err)
	}
	if len(media.Tracks) != 2 {
		t.Fatalf("donor audio tracks = %d, want 2", len(media.Tracks))
	}
	if delta := media.Duration - 10*time.Second; delta > 200*time.Millisecond || delta < -200*time.Millisecond {
		t.Fatalf("donor container duration = %v, want the 10s track's length", media.Duration)
	}
	for _, track := range media.Tracks {
		if track.Duration != 0 {
			t.Fatalf("stream %d duration = %v, want 0 (statistics tags stripped)", track.Index, track.Duration)
		}
	}

	spans, err := h.worker.donorAudioLengths(h.ctx, donor)
	if err != nil {
		t.Fatalf("donorAudioLengths: %v", err)
	}
	if len(spans) != 2 {
		t.Fatalf("donor spans = %v, want both audio streams", spans)
	}
	for _, want := range []struct {
		index  int
		length time.Duration
	}{
		{media.Tracks[0].Index, 3 * time.Second},
		{media.Tracks[1].Index, 10 * time.Second},
	} {
		got, ok := spans[want.index]
		if !ok {
			t.Fatalf("stream index %d missing from spans %v", want.index, spans)
		}
		if delta := got - want.length; delta > 100*time.Millisecond || delta < -100*time.Millisecond {
			t.Errorf("span[%d] = %v, want about %v", want.index, got, want.length)
		}
	}
}

// TestExtractBranchesUseDonorPacketSpan pins the wiring, not just the resolver:
// both branches receive a donor packet map that contradicts the track's probe
// duration and must return the packet span as the reference.
func TestExtractBranchesUseDonorPacketSpan(t *testing.T) {
	h := newHarness(t)
	const packetSpan = 1500 * time.Millisecond

	for _, tc := range []struct {
		name    string
		donor   string
		extract func(ctx context.Context, donor, jobDir, base string, media *probe.MediaInfo, tracks []selectedTrack, packets map[int]time.Duration) ([]string, []time.Duration, error)
	}{
		{
			name:    "matroska",
			donor:   buildAudioDonor(t, t.TempDir(), "Wired Donor.mkv", testDonorTrack{lang: "pol", seconds: 2, channels: 1}),
			extract: h.worker.extractMatroska,
		},
		{
			name:    "ffmpeg",
			donor:   buildMP4Donor(t, t.TempDir(), "Wired Donor.mp4", "und", 2, 2),
			extract: h.worker.extractWithFFmpeg,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			media, err := h.worker.prober.Probe(h.ctx, tc.donor)
			if err != nil || len(media.Tracks) != 1 {
				t.Fatalf("probe donor = (%+v, %v), want one audio track", media, err)
			}
			track := media.Tracks[0]
			// A metadata duration the packet span must override.
			track.Duration = 9 * time.Second
			packets := map[int]time.Duration{track.Index: packetSpan}

			_, durations, err := tc.extract(h.ctx, tc.donor, t.TempDir(), "Wired", media,
				[]selectedTrack{{Track: track, Language: "pl"}}, packets)
			if err != nil {
				t.Fatalf("extract: %v", err)
			}
			if len(durations) != 1 || durations[0] != packetSpan {
				t.Fatalf("durations = %v, want [%v] from the donor packet map", durations, packetSpan)
			}
		})
	}
}

// TestDonorDurationPrecedence pins the reference tiers as one table, so a
// change to the order is a test failure rather than a bench surprise.
func TestDonorDurationPrecedence(t *testing.T) {
	cases := []struct {
		name       string
		packets    map[int]time.Duration
		track      probe.AudioTrack
		mkv        time.Duration
		want       time.Duration
		wantSource string
	}{
		{
			name:       "packets beat a longer stream duration and the tag",
			packets:    map[int]time.Duration{0: 600 * time.Second, 1: 573*time.Second + 440*time.Millisecond},
			track:      probe.AudioTrack{Index: 1, Duration: 600 * time.Second},
			mkv:        601 * time.Second,
			want:       573*time.Second + 440*time.Millisecond,
			wantSource: "packets",
		},
		{
			name:       "another stream's span is not substituted",
			packets:    map[int]time.Duration{0: 600 * time.Second},
			track:      probe.AudioTrack{Index: 1, Duration: 590 * time.Second},
			mkv:        601 * time.Second,
			want:       590 * time.Second,
			wantSource: "stream",
		},
		{
			name:       "stream duration without packet timing",
			track:      probe.AudioTrack{Index: 1, Duration: 590 * time.Second},
			mkv:        601 * time.Second,
			want:       590 * time.Second,
			wantSource: "stream",
		},
		{
			name:       "mkvmerge per-track value when packets and stream are absent",
			track:      probe.AudioTrack{Index: 1},
			mkv:        594 * time.Second,
			want:       594 * time.Second,
			wantSource: "mkvmerge",
		},
		{
			name:       "nothing left for the caller's last resort",
			track:      probe.AudioTrack{Index: 1},
			want:       0,
			wantSource: "none",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, source := donorDuration(tc.packets, tc.track, tc.mkv)
			if got != tc.want || source != tc.wantSource {
				t.Errorf("donorDuration = (%v, %q), want (%v, %q)", got, source, tc.want, tc.wantSource)
			}
		})
	}
}

// TestDonorAudioLengthsFallsBackWhenProbeFails keeps the degraded measurement a
// log line rather than a row failure: only the selector-"a" donor query fails,
// every other argv is the real tool.
func TestDonorAudioLengthsFallsBackWhenProbeFails(t *testing.T) {
	h := newHarness(t)
	h.useEnglishReference()
	donor := buildAudioDonor(t, t.TempDir(), "Tagged Donor.mkv",
		testDonorTrack{lang: "pol", seconds: 3, channels: 1},
		testDonorTrack{lang: "eng", seconds: 10, channels: 1})

	w := h.worker
	var logs []string
	w.logf = func(format string, args ...any) {
		logs = append(logs, fmt.Sprintf(format, args...))
	}
	w.run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		for i := 0; i+1 < len(args); i++ {
			if args[i] == "-select_streams" && args[i+1] == "a" {
				return []byte("ffprobe: simulated donor pass failure"), fmt.Errorf("exit status 1")
			}
		}
		return exec.CommandContext(ctx, name, args...).CombinedOutput()
	}

	if _, err := w.donorAudioLengths(h.ctx, donor); err == nil {
		t.Fatal("donorAudioLengths accepted a failed donor pass")
	}

	id := h.seedExtracting(donor)
	if processed, err := w.ProcessOnce(h.ctx); err != nil || !processed {
		t.Fatalf("ProcessOnce = (%v, %v), want (true, nil)", processed, err)
	}
	if status, msg := h.status(id); status != "completed" || msg != "" {
		t.Fatalf("status = %q err %q, want completed through the metadata tiers", status, msg)
	}
	h.assertStagedTrack(h.stagedByLang(id, ".pl."), "pcm_s16le", 1, 3*time.Second)
	h.assertStagedTrack(h.stagedByLang(id, ".en."), "pcm_s16le", 1, 10*time.Second)

	degraded := false
	for _, line := range logs {
		if strings.Contains(line, "donor") && strings.Contains(line, "packets") {
			degraded = true
			break
		}
	}
	if !degraded {
		t.Error("the failed donor pass was not logged")
	}
}

// TestMeasureAudioLengthRawADTSIsExact is the live job 549 shape: mkvextract
// writes a raw ADTS elementary stream. The measured length must come from the
// packet timeline and match the length the fixture was generated with; the
// probe's duration field is not consulted at all.
func TestMeasureAudioLengthRawADTSIsExact(t *testing.T) {
	h := newHarness(t)
	dir := t.TempDir()
	donor := buildAACMatroskaDonor(t, dir, "AAC Donor.mkv", "pol", aacFixtureSeconds, 2)
	raw := extractRawADTS(t, donor, filepath.Join(dir, "raw.mka"))

	info, err := h.worker.prober.Probe(h.ctx, raw)
	if err != nil {
		t.Fatalf("probe raw output: %v", err)
	}
	if !strings.Contains(info.Format, "aac") || isMatroskaFormat(info.Format) {
		t.Fatalf("raw output format = %q, want a raw ADTS elementary stream", info.Format)
	}

	got, ok, err := h.worker.measureAudioLength(h.ctx, raw)
	if err != nil {
		t.Fatalf("measureAudioLength: %v", err)
	}
	if !ok {
		t.Fatal("measureAudioLength found no packet timing in a raw ADTS stream")
	}
	if delta := got - aacFixtureLength; delta > 100*time.Millisecond || delta < -100*time.Millisecond {
		t.Errorf("measured length = %v, want the generated %v ±100ms", got, aacFixtureLength)
	}
}

// TestLegacyRawMKAIsStillReadAndMuxed holds the reader-tolerance half of
// ADR-0029: files written before the wrap existed are raw ADTS or FLAC bytes
// under a .mka name, and they must stay readable by both ffprobe and mkvmerge.
// The vault is not rewritten; this proves the old shape still flows through the
// mux path.
func TestLegacyRawMKAIsStillReadAndMuxed(t *testing.T) {
	h := newHarness(t)
	mkvmerge := tool(t, "mkvmerge")
	dir := t.TempDir()
	cases := []struct {
		name  string
		codec string
		donor string
	}{
		{"adts", "aac", buildAACMatroskaDonor(t, dir, "Legacy AAC.mkv", "pol", 1, 2)},
		{"flac", "flac", buildFLACMatroskaDonor(t, dir, "Legacy FLAC.mkv", 1, 2)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			legacy := extractRawADTS(t, tc.donor, filepath.Join(dir, tc.name+"-legacy.mka"))
			info, err := h.worker.prober.Probe(h.ctx, legacy)
			if err != nil {
				t.Fatalf("probe legacy .mka: %v", err)
			}
			if isMatroskaFormat(info.Format) {
				t.Fatalf("legacy fixture format = %q, want a raw elementary stream", info.Format)
			}
			if len(info.Tracks) != 1 || info.Tracks[0].Codec != tc.codec {
				t.Fatalf("legacy track = %+v, want one %s track", info.Tracks, tc.codec)
			}

			target := filepath.Join(dir, tc.name+"-muxed.mkv")
			if outp, err := exec.Command(mkvmerge, "-o", target, "--quiet", legacy).CombinedOutput(); err != nil {
				t.Fatalf("mkvmerge legacy .mka: %v: %s", err, outp)
			}
			muxed, err := h.worker.prober.Probe(h.ctx, target)
			if err != nil {
				t.Fatalf("probe muxed target: %v", err)
			}
			if len(muxed.Tracks) != 1 || muxed.Tracks[0].Codec != tc.codec {
				t.Errorf("muxed track = %+v, want the legacy %s track", muxed.Tracks, tc.codec)
			}
		})
	}
}

// TestStagedTrackDurationIsTheMeasuredLength is #242 part 1: the vault must
// record the extraction's measured packet span, not ffprobe's bitrate estimate.
// Whether the estimate happens to be wrong is ffprobe's business; the
// deterministic choice is proven by TestStagedTrackDurationPrefersTheMeasuredLength
// and this test always insists the recorded value is the packet span.
func TestStagedTrackDurationIsTheMeasuredLength(t *testing.T) {
	h := newHarness(t)
	var captured []StagedTrack
	w, err := New(Dependencies{
		Store:    h.db,
		Settings: h.worker.settings,
		DataDir:  h.data,
		Prober:   h.worker.prober,
		VaultHook: func(_ context.Context, _ store.ImportExtractionJob, tracks []StagedTrack) error {
			captured = tracks
			return nil
		},
		Logf: func(string, ...any) {},
	})
	if err != nil {
		t.Fatalf("extract.New with vault hook: %v", err)
	}
	donor := buildAACMatroskaDonor(t, t.TempDir(), "AAC PL.mkv", "pol", aacFixtureSeconds, 2)
	id := h.seedExtracting(donor)
	if processed, err := w.ProcessOnce(h.ctx); err != nil || !processed {
		t.Fatalf("ProcessOnce = (%v, %v), want (true, nil)", processed, err)
	}
	if status, msg := h.status(id); status != "completed" || msg != "" {
		t.Fatalf("status = %q err %q, want completed", status, msg)
	}
	if len(captured) != 1 {
		t.Fatalf("vault hook got %d tracks, want 1", len(captured))
	}

	// The hook keeps the staged file, so it is re-measured after the fact with
	// the same primitive the guard uses.
	measured, ok, err := w.measureAudioLength(h.ctx, captured[0].Path)
	if err != nil {
		t.Fatalf("measure staged output: %v", err)
	}
	if !ok {
		t.Fatal("no packet timing in the staged output")
	}
	info, err := w.prober.Probe(h.ctx, captured[0].Path)
	if err != nil {
		t.Fatalf("probe staged output: %v", err)
	}
	if delta := info.Duration - measured; delta <= 100*time.Millisecond && delta >= -100*time.Millisecond {
		t.Logf("fixture note: ffprobe's estimate %v is within 100ms of the measured %v; the deterministic unit test carries the distinction",
			info.Duration, measured)
	}
	if delta := measured - aacFixtureLength; delta > 100*time.Millisecond || delta < -100*time.Millisecond {
		t.Errorf("measured length = %v, want the generated %v ±100ms", measured, aacFixtureLength)
	}
	if delta := captured[0].Duration - measured; delta > time.Millisecond || delta < -time.Millisecond {
		t.Errorf("StagedTrack.Duration = %v, want the measured %v (ffprobe estimated %v)",
			captured[0].Duration, measured, info.Duration)
	}
}

// TestStagedTrackDurationPrefersTheMeasuredLength is the deterministic proof
// that the probe's estimate cannot leak into StagedTrack.Duration: the measured
// span and the estimate are a full second apart by construction, so no ffprobe
// inaccuracy is needed to tell them apart.
func TestStagedTrackDurationPrefersTheMeasuredLength(t *testing.T) {
	const measured = 5*time.Second + 34*time.Millisecond
	info := probedAs("staged.mka", measured+time.Second)

	if got := stagedTrackDuration(measured, "packets", info); got != measured {
		t.Errorf("StagedTrack.Duration = %v, want the measured %v (probe estimate %v)", got, measured, info.Duration)
	}
	// A degraded measurement keeps the pre-existing behaviour: the probe
	// estimate, exactly as extractionLength reports it.
	if got := stagedTrackDuration(info.Duration, "probe", info); got != info.Duration {
		t.Errorf("degraded StagedTrack.Duration = %v, want the probe estimate %v", got, info.Duration)
	}
}

// TestValidateExtractionAcceptsRawADTSLength is the acceptance live job 549
// failed: a complete raw ADTS extraction validates against its donor length even
// when the probe result it is handed reports a wildly wrong duration. The wrong
// number is injected, so no tool's estimate decides whether this runs.
func TestValidateExtractionAcceptsRawADTSLength(t *testing.T) {
	h := newHarness(t)
	dir := t.TempDir()
	donor := buildAACMatroskaDonor(t, dir, "Complete Donor.mkv", "pol", aacFixtureSeconds, 2)
	raw := extractRawADTS(t, donor, filepath.Join(dir, "raw.mka"))

	track := probe.AudioTrack{Index: 0, Codec: "aac", Channels: 2}
	err := h.worker.validateProbedExtraction(h.ctx, raw, probedAs(raw, injectedProbeDuration), track, aacFixtureLength)
	if err != nil {
		t.Fatalf("complete raw ADTS extraction rejected: %v", err)
	}
}

// TestValidateExtractionRejectsTruncatedRawStream is the teeth test: a raw
// stream far shorter than its donor claim must still fail, naming the measured
// length and the donor claim rather than the injected probe duration.
func TestValidateExtractionRejectsTruncatedRawStream(t *testing.T) {
	h := newHarness(t)
	dir := t.TempDir()
	donor := buildAACMatroskaDonor(t, dir, "Short Donor.mkv", "pol", aacFixtureSeconds, 2)
	raw := extractRawADTS(t, donor, filepath.Join(dir, "raw.mka"))

	measured, ok, err := h.worker.measureAudioLength(h.ctx, raw)
	if err != nil || !ok {
		t.Fatalf("measureAudioLength = (%v, %v, %v), want a packet timeline", measured, ok, err)
	}
	const donorClaim = 25 * time.Second
	track := probe.AudioTrack{Index: 0, Codec: "aac", Channels: 2}
	err = h.worker.validateProbedExtraction(h.ctx, raw, probedAs(raw, injectedProbeDuration), track, donorClaim)
	if err == nil {
		t.Fatal("a raw stream far shorter than its donor claim was accepted")
	}
	for _, want := range []string{donorClaim.String(), measured.String(), DurationTolerance.String()} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want it to name %q", err.Error(), want)
		}
	}
	// The injected probe duration must not appear: it is not the measured length.
	if strings.Contains(err.Error(), injectedProbeDuration.String()) {
		t.Errorf("error = %q, names the injected probe duration instead of the measurement", err.Error())
	}
}

// TestValidateExtractionFallsBackToProbeDuration pins the degraded measurement:
// with no packet timing exposed, the probe result's duration is used, so an
// exact match still passes and a 15 s gap still fails.
func TestValidateExtractionFallsBackToProbeDuration(t *testing.T) {
	h := newHarness(t)
	w, err := New(Dependencies{
		Store:  h.db,
		Prober: h.worker.prober,
		Logf:   func(string, ...any) {},
	})
	if err != nil {
		t.Fatalf("extract.New: %v", err)
	}
	// An ffprobe that prints nothing models a demuxer exposing no packet timing.
	w.run = func(context.Context, string, ...string) ([]byte, error) { return nil, nil }

	track := probe.AudioTrack{Index: 0, Codec: "aac", Channels: 2}
	info := probedAs("unmeasured.mka", injectedProbeDuration)
	if err := w.validateProbedExtraction(h.ctx, info.Path, info, track, injectedProbeDuration); err != nil {
		t.Fatalf("probe-duration match rejected: %v", err)
	}
	if err := w.validateProbedExtraction(h.ctx, info.Path, info, track, injectedProbeDuration+15*time.Second); err == nil {
		t.Fatal("a 15s gap against the fallback duration was accepted")
	}
}

// TestValidateExtractionNamesPacketSourceOnMismatch pins the diagnostic that
// discriminates row C's two candidates: a failed comparison over a real file
// says the output length came from the packet timeline, still names both
// durations and the tolerance, and logs the numbers before the check — a line
// emitted after a failing comparison would never be reached.
func TestValidateExtractionNamesPacketSourceOnMismatch(t *testing.T) {
	h := newHarness(t)
	var logs []string
	h.worker.debugf = func(format string, args ...any) {
		logs = append(logs, fmt.Sprintf(format, args...))
	}
	out := buildDonor(t, t.TempDir(), "probe.mka", "pol")
	measured, ok, err := h.worker.measureAudioLength(h.ctx, out)
	if err != nil || !ok {
		t.Fatalf("measureAudioLength = (%v, %v, %v), want a packet timeline", measured, ok, err)
	}

	donor := probe.AudioTrack{Index: 0, Codec: "pcm_s16le", Channels: 1}
	claim := measured + DurationTolerance + time.Second
	err = h.worker.validateExtraction(h.ctx, out, donor, claim)
	if err == nil {
		t.Fatal("a duration far beyond the tolerance was accepted")
	}
	for _, want := range []string{"from packets", measured.String(), claim.String(), DurationTolerance.String()} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want it to name %q", err.Error(), want)
		}
	}

	var diagnostic string
	for _, line := range logs {
		if strings.Contains(line, "donor reference") {
			diagnostic = line
		}
	}
	if diagnostic == "" {
		t.Fatalf("logs = %v, want a pre-comparison diagnostic carrying the donor reference", logs)
	}
	for _, want := range []string{measured.String(), "from packets", claim.String()} {
		if !strings.Contains(diagnostic, want) {
			t.Errorf("diagnostic = %q, want it to carry %q", diagnostic, want)
		}
	}
}

// TestValidateExtractionNamesProbeSourceOnFallback pins the degraded branch: an
// output exposing no packet timing is compared on the probe duration, and the
// failure says so rather than leaving the source ambiguous.
func TestValidateExtractionNamesProbeSourceOnFallback(t *testing.T) {
	h := newHarness(t)
	w, err := New(Dependencies{
		Store:  h.db,
		Prober: h.worker.prober,
		Logf:   func(string, ...any) {},
	})
	if err != nil {
		t.Fatalf("extract.New: %v", err)
	}
	// An ffprobe that prints nothing models a demuxer exposing no packet timing.
	w.run = func(context.Context, string, ...string) ([]byte, error) { return nil, nil }

	out := buildDonor(t, t.TempDir(), "fallback.mka", "pol")
	track := probe.AudioTrack{Index: 0, Codec: "aac", Channels: 2}
	claim := injectedProbeDuration + DurationTolerance + time.Second
	err = w.validateProbedExtraction(h.ctx, out, probedAs(out, injectedProbeDuration), track, claim)
	if err == nil {
		t.Fatal("a probe-duration gap beyond the tolerance was accepted")
	}
	for _, want := range []string{"from probe", injectedProbeDuration.String(), claim.String(), DurationTolerance.String()} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want it to name %q", err.Error(), want)
		}
	}
}

// TestExtractionOfAACDonorValidates is the end-to-end acceptance test for the
// happy path: an approved AAC track in a Matroska donor reaches completed, and
// the staged file is a real Matroska container, not the raw ADTS elementary
// stream mkvextract writes (ADR-0029).
func TestExtractionOfAACDonorValidates(t *testing.T) {
	h := newHarness(t)
	dir := t.TempDir()
	donor := buildAACMatroskaDonor(t, dir, "Series S01E01 720p PL.mkv", "pol", aacFixtureSeconds, 2)
	id := h.seedApproved(donor, []store.ImportTrackSelection{{
		StreamIndex: 0, LangISO2: "pl", Mux: true,
	}})

	processed, err := h.worker.ProcessOnce(h.ctx)
	if err != nil || !processed {
		t.Fatalf("ProcessOnce = (%v, %v), want (true, nil)", processed, err)
	}
	if status, msg := h.status(id); status != "completed" || msg != "" {
		t.Fatalf("status = %q err %q, want completed", status, msg)
	}
	staged := h.stagedByLang(id, ".pl.")
	if staged == "" {
		t.Fatal("no staged .pl. output")
	}
	info, err := h.worker.prober.Probe(h.ctx, staged)
	if err != nil {
		t.Fatalf("probe staged: %v", err)
	}
	if len(info.Tracks) != 1 || info.Tracks[0].Codec != "aac" || info.Tracks[0].Channels != 2 {
		t.Fatalf("staged track = %+v, want one aac/2ch track", info.Tracks)
	}
	if !isMatroskaFormat(info.Format) {
		t.Errorf("staged format = %q, want a real Matroska container", info.Format)
	}
}

// TestExtractionCopiesNonMatroskaDonorStream covers issue #212: an MP4 donor
// must never reach mkvextract. The selected stream is copied, not re-encoded,
// and the staged track carries the same shape the Matroska path produces. The
// language here is "und" because extraction stores the language the selection
// chose; approval normally names an und track before it reaches this point.
func TestExtractionCopiesNonMatroskaDonorStream(t *testing.T) {
	h := newHarness(t)
	donor := buildMP4Donor(t, t.TempDir(), "Movie 2026 PL.DUB.mp4", "und", 2, 2)
	media, err := h.worker.prober.Probe(h.ctx, donor)
	if err != nil {
		t.Fatalf("probe donor: %v", err)
	}
	if len(media.Tracks) != 1 {
		t.Fatalf("donor audio tracks = %d, want 1", len(media.Tracks))
	}
	if isMatroskaFormat(media.Format) {
		t.Fatalf("probe format = %q, want a non-Matroska container", media.Format)
	}
	want := media.Tracks[0]
	jobDir := t.TempDir()
	staged, err := h.worker.extractSelected(h.ctx,
		store.ImportExtractionJob{ID: 1, Filename: filepath.Base(donor), SourceFilePath: donor},
		donor, jobDir, media,
		[]selectedTrack{{Track: want, Language: "und"}})
	if err != nil {
		t.Fatalf("extractSelected: %v", err)
	}
	if len(staged) != 1 {
		t.Fatalf("staged tracks = %d, want 1", len(staged))
	}
	got := staged[0]
	if got.Language != "und" {
		t.Errorf("staged Language = %q, want und", got.Language)
	}
	if name := filepath.Base(got.Path); !strings.Contains(name, ".und.") {
		t.Errorf("staged file = %q, want the .und. staged name", name)
	}
	// Both extraction paths must reach the vault as real Matroska (ADR-0029):
	// the ffmpeg copy muxes straight into the container, it does not leave the
	// donor's MP4 box format in place.
	stagedInfo, err := h.worker.prober.Probe(h.ctx, got.Path)
	if err != nil {
		t.Fatalf("probe staged: %v", err)
	}
	if !isMatroskaFormat(stagedInfo.Format) {
		t.Errorf("staged format = %q, want a real Matroska container", stagedInfo.Format)
	}
	if got.Codec != want.Codec || got.ChannelCount != want.Channels {
		t.Errorf("staged codec/channels = %s/%d, want %s/%d", got.Codec, got.ChannelCount, want.Codec, want.Channels)
	}
	donorDuration := want.Duration
	if donorDuration <= 0 {
		donorDuration = media.Duration
	}
	if delta := got.Duration - donorDuration; delta > DurationTolerance || delta < -DurationTolerance {
		t.Errorf("staged duration = %v, want %v (±%v)", got.Duration, donorDuration, DurationTolerance)
	}
}

// TestExtractionKeepsMKVExtractForMatroskaDonor pins the branch: a Matroska
// donor is still extracted by mkvextract, so ffmpeg never reads the donor. It
// is invoked once per track, but only to wrap the extracted elementary stream
// in Matroska (ADR-0029).
func TestExtractionKeepsMKVExtractForMatroskaDonor(t *testing.T) {
	h := newHarness(t)
	realFFmpeg := tool(t, "ffmpeg")
	ffmpeg := filepath.Join(t.TempDir(), "ffmpeg-logging")
	// Record every invocation, then delegate so the wrap still runs.
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$0.called\"\nexec " + realFFmpeg + " \"$@\"\n"
	if err := os.WriteFile(ffmpeg, []byte(script), 0o700); err != nil {
		t.Fatalf("write logging ffmpeg: %v", err)
	}
	w, err := New(Dependencies{
		Store:      h.db,
		Settings:   h.worker.settings,
		DataDir:    h.data,
		Prober:     h.worker.prober,
		FFmpegPath: ffmpeg,
		Logf:       func(string, ...any) {},
	})
	if err != nil {
		t.Fatalf("extract.New: %v", err)
	}
	donor := buildAudioDonor(t, t.TempDir(), "Matroska Donor.mkv", testDonorTrack{lang: "pol", seconds: 1, channels: 1})
	id := h.seedExtracting(donor)
	if processed, err := w.ProcessOnce(h.ctx); err != nil || !processed {
		t.Fatalf("ProcessOnce = (%v, %v), want (true, nil)", processed, err)
	}
	if status, msg := h.status(id); status != "completed" || msg != "" {
		t.Fatalf("status = %q err %q, want completed through mkvextract", status, msg)
	}

	calls, err := os.ReadFile(ffmpeg + ".called")
	if err != nil {
		t.Fatalf("read ffmpeg calls: %v (expected one Matroska wrap)", err)
	}
	for _, call := range strings.Split(strings.TrimSpace(string(calls)), "\n") {
		if strings.Contains(call, donor) {
			t.Errorf("ffmpeg read the Matroska donor instead of mkvextract: %s", call)
		}
		if !strings.Contains(call, "-c copy") || !strings.Contains(call, "-f matroska") {
			t.Errorf("ffmpeg call is not a copy-only Matroska wrap: %s", call)
		}
	}

	for _, tc := range []struct {
		format string
		want   bool
	}{
		{"matroska,webm", true},
		{"matroska", true},
		{"webm", true},
		{"mov,mp4,m4a,3gp,3g2,mj2", false},
		{"", false},
	} {
		if got := isMatroskaFormat(tc.format); got != tc.want {
			t.Errorf("isMatroskaFormat(%q) = %v, want %v", tc.format, got, tc.want)
		}
	}
}

// TestExtractionFailsOnUnreadableDonorNamingTheFile keeps the failure sentence
// useful for a container neither tool can read: it must name the donor.
func TestExtractionFailsOnUnreadableDonorNamingTheFile(t *testing.T) {
	h := newHarness(t)
	donor := filepath.Join(t.TempDir(), "Unreadable Donor.mp4")
	if err := os.WriteFile(donor, []byte("this is neither Matroska nor MP4"), 0o600); err != nil {
		t.Fatalf("write unreadable donor: %v", err)
	}
	id := h.seedExtracting(donor)
	if processed, err := h.worker.ProcessOnce(h.ctx); err != nil || !processed {
		t.Fatalf("ProcessOnce = (%v, %v), want (true, nil)", processed, err)
	}
	status, msg := h.status(id)
	if status != "failed" {
		t.Fatalf("status = %q, want failed", status)
	}
	if !strings.Contains(msg, filepath.Base(donor)) {
		t.Fatalf("error = %q, want it to name %q", msg, filepath.Base(donor))
	}
}

// TestExtractionSkipsMKVTrackCountCheckForNonMatroska is the issue #212
// regression: mkvmerge identification is Matroska-only. Pinning both
// mkvtoolnix paths at /bin/false makes any call to them a failure, so a
// completed MP4 job proves the audio-count comparison never ran.
func TestExtractionSkipsMKVTrackCountCheckForNonMatroska(t *testing.T) {
	h := newHarness(t)
	w, err := New(Dependencies{
		Store:          h.db,
		Settings:       h.worker.settings,
		DataDir:        h.data,
		Prober:         h.worker.prober,
		MKVMergePath:   "/bin/false",
		MKVExtractPath: "/bin/false",
		Logf:           func(string, ...any) {},
	})
	if err != nil {
		t.Fatalf("extract.New: %v", err)
	}
	donor := buildMP4Donor(t, t.TempDir(), "Movie 2026 PL.DUB.mp4", "und", 2, 2)
	media, err := h.worker.prober.Probe(h.ctx, donor)
	if err != nil || len(media.Tracks) != 1 {
		t.Fatalf("probe donor = (%+v, %v), want one audio track", media, err)
	}
	want := media.Tracks[0]
	id := h.seedApproved(donor, []store.ImportTrackSelection{{
		StreamIndex: want.Index, LangISO2: "pl", LanguageConfirmed: true, Mux: true,
	}})
	if processed, err := w.ProcessOnce(h.ctx); err != nil || !processed {
		t.Fatalf("ProcessOnce = (%v, %v), want (true, nil)", processed, err)
	}
	if status, msg := h.status(id); status != "completed" || msg != "" {
		t.Fatalf("status = %q err %q, want completed without mkvmerge", status, msg)
	}
	staged := h.stagedByLang(id, ".pl.")
	if staged == "" {
		t.Fatal("no staged .pl. output")
	}
	info, err := h.worker.prober.Probe(h.ctx, staged)
	if err != nil {
		t.Fatalf("probe staged: %v", err)
	}
	if len(info.Tracks) != 1 || info.Tracks[0].Codec != want.Codec || info.Tracks[0].Channels != want.Channels {
		t.Fatalf("staged track = %+v, want %s/%d channels", info.Tracks, want.Codec, want.Channels)
	}
}

// TestStagedTrackBitrateFallsBackToFileSize is the deterministic half of the
// #242 wrap regression: ffprobe states no stream bitrate for AAC in Matroska, so
// a zero must be derived from the file the vault would archive. A positive probe
// value is never overridden.
func TestStagedTrackBitrateFallsBackToFileSize(t *testing.T) {
	cases := []struct {
		name   string
		info   *probe.MediaInfo
		probed int
		length time.Duration
		want   int
	}{
		{
			name:   "a probed bitrate wins",
			info:   &probe.MediaInfo{Size: 80000},
			probed: 128000,
			length: 5 * time.Second,
			want:   128000,
		},
		{
			name:   "an unstated bitrate is derived from the file",
			info:   &probe.MediaInfo{Size: 75000},
			length: 5 * time.Second,
			want:   120000,
		},
		{
			name:   "no size and no span stays unknown",
			info:   &probe.MediaInfo{},
			length: 0,
			want:   0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := stagedTrackBitrate(tc.info, tc.probed, tc.length); got != tc.want {
				t.Errorf("stagedTrackBitrate = %d, want %d", got, tc.want)
			}
		})
	}
}

// TestExtractionRecordsTheSourceBitrateThroughTheWrap guards the metadata a
// Transcode Rule matches on: wrapping the extracted AAC in Matroska loses the
// bitrate ffprobe could state for the raw ADTS stream, so the staged track must
// still carry a non-zero bitrate close to the source, not zero.
func TestExtractionRecordsTheSourceBitrateThroughTheWrap(t *testing.T) {
	h := newHarness(t)
	dir := t.TempDir()
	donor := buildAACMatroskaDonor(t, dir, "AAC Bitrate PL.mkv", "pol", aacFixtureSeconds, 2)

	// The source bitrate is measured from the same raw elementary stream the
	// extraction stages: its bytes over its packet span. ffprobe's own ADTS
	// estimate is derived from a duration it gets wrong, so it is not the
	// reference for "close to the source".
	raw := extractRawADTS(t, donor, filepath.Join(dir, "source-raw.aac"))
	rawInfo, err := h.worker.prober.Probe(h.ctx, raw)
	if err != nil {
		t.Fatalf("probe raw source: %v", err)
	}
	rawLength, ok, err := h.worker.measureAudioLength(h.ctx, raw)
	if err != nil || !ok {
		t.Fatalf("measure raw source = (%v, %v, %v), want a packet timeline", rawLength, ok, err)
	}
	source := float64(rawInfo.Size) * 8 / rawLength.Seconds()

	var captured []StagedTrack
	w, err := New(Dependencies{
		Store:    h.db,
		Settings: h.worker.settings,
		DataDir:  h.data,
		Prober:   h.worker.prober,
		VaultHook: func(_ context.Context, _ store.ImportExtractionJob, tracks []StagedTrack) error {
			captured = tracks
			return nil
		},
		Logf: func(string, ...any) {},
	})
	if err != nil {
		t.Fatalf("extract.New with vault hook: %v", err)
	}
	id := h.seedApproved(donor, []store.ImportTrackSelection{{
		StreamIndex: 0, LangISO2: "pl", Mux: true,
	}})
	if processed, err := w.ProcessOnce(h.ctx); err != nil || !processed {
		t.Fatalf("ProcessOnce = (%v, %v), want (true, nil)", processed, err)
	}
	if status, msg := h.status(id); status != "completed" || msg != "" {
		t.Fatalf("status = %q err %q, want completed", status, msg)
	}
	if len(captured) != 1 {
		t.Fatalf("vault hook got %d tracks, want 1", len(captured))
	}
	got := captured[0].BitrateBPS
	if got <= 0 {
		t.Fatalf("BitrateBPS = %d, want the source bitrate (ffprobe states none for AAC in Matroska)", got)
	}
	if delta := math.Abs(float64(got)-source) / source; delta > 0.05 {
		t.Errorf("BitrateBPS = %d, want within 5%% of the source %.0f", got, source)
	}
	if info, err := w.prober.Probe(h.ctx, captured[0].Path); err == nil && info.Tracks[0].BitrateBPS != 0 {
		t.Logf("fixture note: ffprobe now states %d for the wrapped track; the fallback was not exercised",
			info.Tracks[0].BitrateBPS)
	}
}

// TestExtractionFailsWhenMatroskaWrapFails pins the wrap's failure path: a
// failing ffmpeg must fail the job with the wrap's reason, wipe the job
// directory and leave no raw, partial or staged track behind.
func TestExtractionFailsWhenMatroskaWrapFails(t *testing.T) {
	h := newHarness(t)
	ffmpeg := filepath.Join(t.TempDir(), "ffmpeg-failing")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$0.called\"\nexit 1\n"
	if err := os.WriteFile(ffmpeg, []byte(script), 0o700); err != nil {
		t.Fatalf("write failing ffmpeg: %v", err)
	}
	w, err := New(Dependencies{
		Store:      h.db,
		Settings:   h.worker.settings,
		DataDir:    h.data,
		Prober:     h.worker.prober,
		FFmpegPath: ffmpeg,
		Logf:       func(string, ...any) {},
	})
	if err != nil {
		t.Fatalf("extract.New: %v", err)
	}
	donor := buildAudioDonor(t, t.TempDir(), "Wrap Fails.mkv",
		testDonorTrack{lang: "pol", seconds: 1, channels: 1})
	id := h.seedExtracting(donor)

	if processed, err := w.ProcessOnce(h.ctx); err != nil || !processed {
		t.Fatalf("ProcessOnce = (%v, %v), want (true, nil)", processed, err)
	}
	status, msg := h.status(id)
	if status != "failed" {
		t.Fatalf("status = %q, want failed", status)
	}
	if !strings.Contains(msg, "wrap") || !strings.Contains(msg, "in Matroska") {
		t.Errorf("error = %q, want the Matroska wrap's reason", msg)
	}
	if _, err := os.Stat(h.stagingDir(id)); !os.IsNotExist(err) {
		t.Fatalf("job staging dir present after a failed wrap (stat err = %v)", err)
	}
	// The wrapped call ran after mkvextract wrote the raw stream, so the raw
	// really existed and the cleanup removed it rather than never writing it.
	calls, err := os.ReadFile(ffmpeg + ".called")
	if err != nil {
		t.Fatalf("read ffmpeg calls: %v (expected the wrap to be attempted)", err)
	}
	for _, call := range strings.Split(strings.TrimSpace(string(calls)), "\n") {
		if !strings.Contains(call, ".extracted") || !strings.Contains(call, "-f matroska") {
			t.Errorf("ffmpeg call is not the wrap of the extracted stream: %s", call)
		}
	}
	assertNoStagingLeftovers(t, filepath.Join(h.work, "extract"))
}

// TestExtractionRejectsAStagedOutputThatIsNotMatroska covers the container guard
// ADR-0029 relies on: a "wrap" that leaves the elementary stream in place must
// fail the job rather than let raw audio reach the vault under a .mka name.
func TestExtractionRejectsAStagedOutputThatIsNotMatroska(t *testing.T) {
	h := newHarness(t)
	ffmpeg := filepath.Join(t.TempDir(), "ffmpeg-copy")
	// Copy the input to the output, modelling a wrap that did nothing.
	script := `#!/bin/sh
src=""
prev=""
last=""
for arg in "$@"; do
  if [ "$prev" = "-i" ]; then src="$arg"; fi
  prev="$arg"
  last="$arg"
done
cp "$src" "$last"
`
	if err := os.WriteFile(ffmpeg, []byte(script), 0o700); err != nil {
		t.Fatalf("write copying ffmpeg: %v", err)
	}
	w, err := New(Dependencies{
		Store:      h.db,
		Settings:   h.worker.settings,
		DataDir:    h.data,
		Prober:     h.worker.prober,
		FFmpegPath: ffmpeg,
		Logf:       func(string, ...any) {},
	})
	if err != nil {
		t.Fatalf("extract.New: %v", err)
	}
	donor := buildAACMatroskaDonor(t, t.TempDir(), "No Wrap PL.mkv", "pol", aacFixtureSeconds, 2)
	id := h.seedApproved(donor, []store.ImportTrackSelection{{
		StreamIndex: 0, LangISO2: "pl", Mux: true,
	}})

	if processed, err := w.ProcessOnce(h.ctx); err != nil || !processed {
		t.Fatalf("ProcessOnce = (%v, %v), want (true, nil)", processed, err)
	}
	status, msg := h.status(id)
	if status != "failed" || !strings.Contains(msg, "not a Matroska container") {
		t.Fatalf("status = %q err %q, want failed naming the container", status, msg)
	}
	if _, err := os.Stat(h.stagingDir(id)); !os.IsNotExist(err) {
		t.Fatalf("job staging dir present after a container refusal (stat err = %v)", err)
	}
	assertNoStagingLeftovers(t, filepath.Join(h.work, "extract"))
}

// assertNoStagingLeftovers proves a failed job left no partial extraction
// behind anywhere under the staging root.
func assertNoStagingLeftovers(t *testing.T, root string) {
	t.Helper()
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		for _, suffix := range []string{".mka", ".partial", ".extracted"} {
			if strings.HasSuffix(entry.Name(), suffix) {
				t.Errorf("staging leftover %s survives a failed job", path)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk staging root: %v", err)
	}
}

// stageRecorder wraps the store to observe the worker's progress writes. The
// embedded *store.Store supplies every other JobStore method; failStage makes
// the progress write fail without touching the row, to prove best-effort.
type stageRecorder struct {
	*store.Store
	stages    []store.ImportStage
	failStage bool
}

func (r *stageRecorder) SetImportStage(ctx context.Context, id int64, stage store.ImportStage) error {
	r.stages = append(r.stages, stage)
	if r.failStage {
		return errors.New("stage write refused")
	}
	return r.Store.SetImportStage(ctx, id, stage)
}

// TestExtractionRecordsStageBoundaries is #335's worker half: the three real
// boundaries report extracting, verifying and writing_vault in order, and the
// finished row has no stage left.
func TestExtractionRecordsStageBoundaries(t *testing.T) {
	h := newHarness(t)
	h.useEnglishReference()
	donor := buildDonor(t, t.TempDir(), "Movie 2021 PL.DUB.mkv", "pol", "eng")
	id := h.seedExtracting(donor)

	rec := &stageRecorder{Store: h.db}
	w, err := New(Dependencies{
		Store:    rec,
		Settings: h.settings,
		DataDir:  h.data,
		Prober:   probe.New(probe.Dependencies{}),
		VaultHook: func(context.Context, store.ImportExtractionJob, []StagedTrack) error {
			return nil
		},
		Logf: func(string, ...any) {},
	})
	if err != nil {
		t.Fatalf("extract.New: %v", err)
	}

	processed, err := w.ProcessOnce(h.ctx)
	if err != nil || !processed {
		t.Fatalf("ProcessOnce = (%v, %v), want (true, nil)", processed, err)
	}
	want := []store.ImportStage{store.ImportStageExtracting, store.ImportStageVerifying, store.ImportStageWritingVault}
	if !slices.Equal(rec.stages, want) {
		t.Errorf("stages = %v, want %v", rec.stages, want)
	}
	status, _ := h.status(id)
	if status != "completed" {
		t.Fatalf("status = %q, want completed", status)
	}
	var stage, startedAt string
	if err := h.db.DB.QueryRowContext(h.ctx,
		`SELECT COALESCE(stage, ''), COALESCE(started_at, '') FROM import_queue WHERE id = ?`, id).
		Scan(&stage, &startedAt); err != nil {
		t.Fatalf("read progress: %v", err)
	}
	if stage != "" {
		t.Errorf("stage = %q after completion, want empty", stage)
	}
	if startedAt == "" {
		t.Error("started_at is empty after the attempt")
	}
}

// TestExtractionStageWriteIsBestEffort proves a refused progress write can never
// turn a good extraction into a failed row: the job completes and the failure is
// only logged.
func TestExtractionStageWriteIsBestEffort(t *testing.T) {
	h := newHarness(t)
	h.useEnglishReference()
	donor := buildDonor(t, t.TempDir(), "Movie 2021 PL.DUB.mkv", "pol", "eng")
	id := h.seedExtracting(donor)

	rec := &stageRecorder{Store: h.db, failStage: true}
	w, err := New(Dependencies{
		Store:    rec,
		Settings: h.settings,
		DataDir:  h.data,
		Prober:   probe.New(probe.Dependencies{}),
		VaultHook: func(context.Context, store.ImportExtractionJob, []StagedTrack) error {
			return nil
		},
		Logf: func(string, ...any) {},
	})
	if err != nil {
		t.Fatalf("extract.New: %v", err)
	}

	processed, err := w.ProcessOnce(h.ctx)
	if err != nil || !processed {
		t.Fatalf("ProcessOnce = (%v, %v), want the job to succeed despite a refused stage write", processed, err)
	}
	if len(rec.stages) != 3 {
		t.Errorf("stage writes = %d, want three attempts", len(rec.stages))
	}
	if status, message := h.status(id); status != "completed" || message != "" {
		t.Errorf("row = %q/%q, want completed with no error", status, message)
	}
}
