package extract

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
	"github.com/Subject412/dubarr/backend/internal/transcode"
)

// fakeTranscoder records reference-compression calls. With real set it
// delegates to the production transcoder; otherwise a Transcode call is a test
// failure the caller observes through the row's failed status.
type fakeTranscoder struct {
	available    bool
	detail       string
	real         *transcode.Transcoder
	encoderCalls int
	transcodes   []transcode.Request
	transcodeErr error
	onTranscode  func(transcode.Request)
}

func (f *fakeTranscoder) EncoderAvailable(ctx context.Context, encoder string) (bool, string) {
	f.encoderCalls++
	if f.real != nil {
		return f.real.EncoderAvailable(ctx, encoder)
	}
	return f.available, f.detail
}

func (f *fakeTranscoder) Transcode(ctx context.Context, req transcode.Request) (transcode.Result, error) {
	f.transcodes = append(f.transcodes, req)
	if f.onTranscode != nil {
		f.onTranscode(req)
	}
	if f.transcodeErr != nil {
		return transcode.Result{}, f.transcodeErr
	}
	if f.real != nil {
		return f.real.Transcode(ctx, req)
	}
	return transcode.Result{}, errors.New("fake transcoder: Transcode must not be called")
}

func (h *harness) setCompressReferences(t *testing.T) {
	t.Helper()
	raw, err := json.Marshal(settings.VaultOptions{CompressReferences: true})
	if err != nil {
		t.Fatalf("marshal vault.options: %v", err)
	}
	if err := h.settings.Set(h.ctx, settings.KeyVaultOptions, raw); err != nil {
		t.Fatalf("set vault.options: %v", err)
	}
}

func (h *harness) workerWithSettings(t *testing.T, reader SettingsReader, fake *fakeTranscoder, hook VaultHook) *Worker {
	t.Helper()
	w, err := New(Dependencies{
		Store:      h.db,
		Settings:   reader,
		DataDir:    h.data,
		Prober:     h.worker.prober,
		VaultHook:  hook,
		Transcoder: fake,
		Logf:       func(string, ...any) {},
	})
	if err != nil {
		t.Fatalf("extract.New: %v", err)
	}
	return w
}

func (h *harness) workerWithTranscoder(t *testing.T, fake *fakeTranscoder, hook VaultHook) *Worker {
	t.Helper()
	return h.workerWithSettings(t, h.worker.settings, fake, hook)
}

// countingSettings wraps the real settings store so a test can inject a
// vault.options failure and count how often extraction reads the key. Every
// other key (storage.paths) passes through unchanged: the worker resolves its
// staging directory before it ever looks at the compression setting.
type countingSettings struct {
	inner      SettingsReader
	vaultRaw   json.RawMessage
	vaultOK    bool
	vaultErr   error
	vaultReads int
}

func (s *countingSettings) Get(ctx context.Context, key string) (json.RawMessage, bool, error) {
	if key != settings.KeyVaultOptions {
		return s.inner.Get(ctx, key)
	}
	s.vaultReads++
	if s.vaultErr != nil {
		return nil, false, s.vaultErr
	}
	return s.vaultRaw, s.vaultOK, nil
}

// failRun makes any external extraction command a test failure; the two
// vault.options failure tests use it to prove the job stopped before extraction.
func (w *Worker) failRun(t *testing.T) {
	t.Helper()
	w.run = func(_ context.Context, name string, _ ...string) ([]byte, error) {
		t.Errorf("%s ran before the vault.options read settled", name)
		return nil, errors.New("unexpected external command")
	}
}

// TestVaultOptionsReadErrorFailsBeforeExtraction pins the fail-loud contract: a
// settings read failure fails the row before extraction and the vault hook, and
// the job reads vault.options exactly once.
func TestVaultOptionsReadErrorFailsBeforeExtraction(t *testing.T) {
	h := newHarness(t)
	readErr := errors.New("settings store is locked")
	reader := &countingSettings{inner: h.settings, vaultErr: readErr}
	fake := &fakeTranscoder{available: true}
	hookCalled := false
	w := h.workerWithSettings(t, reader, fake, func(context.Context, store.ImportExtractionJob, []StagedTrack) error {
		hookCalled = true
		return nil
	})
	w.failRun(t)

	donor := buildAudioDonor(t, t.TempDir(), "Movie Settings Read.mkv",
		testDonorTrack{lang: "pol", seconds: 0.1, channels: 1},
		testDonorTrack{lang: "eng", seconds: 0.1, channels: 1})
	id := h.seedApproved(donor, referenceSelections())
	job, ok, err := h.db.NextImportExtraction(h.ctx)
	if err != nil || !ok {
		t.Fatalf("NextImportExtraction = (%v, %v)", ok, err)
	}

	jobErr := w.processJob(h.ctx, job)
	if !errors.Is(jobErr, readErr) {
		t.Fatalf("processJob error = %v, want the settings read failure", jobErr)
	}
	if !strings.Contains(jobErr.Error(), settings.KeyVaultOptions) {
		t.Errorf("error %q does not name %s", jobErr, settings.KeyVaultOptions)
	}
	if reader.vaultReads != 1 {
		t.Errorf("%s reads = %d, want exactly 1", settings.KeyVaultOptions, reader.vaultReads)
	}
	if fake.encoderCalls != 0 || len(fake.transcodes) != 0 {
		t.Errorf("transcoder touched after a settings read failure: %d availability, %d encodes",
			fake.encoderCalls, len(fake.transcodes))
	}
	if hookCalled {
		t.Error("vault hook ran after a settings read failure")
	}
	if _, err := os.Stat(h.stagingDir(id)); !os.IsNotExist(err) {
		t.Errorf("staging dir present after the settings read failure (stat err = %v)", err)
	}
}

// TestVaultOptionsInvalidJSONFailsBeforeExtraction is the decode half of the
// same contract: a stored value that is not JSON fails the row rather than
// guessing a mode, with the same single read and no extraction.
func TestVaultOptionsInvalidJSONFailsBeforeExtraction(t *testing.T) {
	h := newHarness(t)
	reader := &countingSettings{
		inner:    h.settings,
		vaultOK:  true,
		vaultRaw: json.RawMessage(`{"compress_references":`),
	}
	fake := &fakeTranscoder{available: true}
	hookCalled := false
	w := h.workerWithSettings(t, reader, fake, func(context.Context, store.ImportExtractionJob, []StagedTrack) error {
		hookCalled = true
		return nil
	})
	w.failRun(t)

	donor := buildAudioDonor(t, t.TempDir(), "Movie Settings Decode.mkv",
		testDonorTrack{lang: "pol", seconds: 0.1, channels: 1},
		testDonorTrack{lang: "eng", seconds: 0.1, channels: 1})
	id := h.seedApproved(donor, referenceSelections())
	job, ok, err := h.db.NextImportExtraction(h.ctx)
	if err != nil || !ok {
		t.Fatalf("NextImportExtraction = (%v, %v)", ok, err)
	}

	jobErr := w.processJob(h.ctx, job)
	if jobErr == nil {
		t.Fatal("processJob succeeded on an undecodable vault.options")
	}
	if msg := jobErr.Error(); !strings.Contains(msg, "decode") || !strings.Contains(msg, settings.KeyVaultOptions) {
		t.Errorf("error %q must name the decode failure and %s", msg, settings.KeyVaultOptions)
	}
	if reader.vaultReads != 1 {
		t.Errorf("%s reads = %d, want exactly 1", settings.KeyVaultOptions, reader.vaultReads)
	}
	if fake.encoderCalls != 0 || len(fake.transcodes) != 0 {
		t.Errorf("transcoder touched after an undecodable setting: %d availability, %d encodes",
			fake.encoderCalls, len(fake.transcodes))
	}
	if hookCalled {
		t.Error("vault hook ran after an undecodable setting")
	}
	if _, err := os.Stat(h.stagingDir(id)); !os.IsNotExist(err) {
		t.Errorf("staging dir present after the decode failure (stat err = %v)", err)
	}
}

// TestNilSettingsKeepsReferenceLossless proves the nil-Settings default is off:
// the reference is archived as the unchanged lossless extraction, no provenance
// is recorded, and the transcoder is never consulted.
func TestNilSettingsKeepsReferenceLossless(t *testing.T) {
	h := newHarness(t)
	// Even with the setting seeded on, a worker without a settings reader must
	// read the shipped default (off) rather than fall through to compression.
	h.setCompressReferences(t)
	fake := &fakeTranscoder{available: true}
	vaultDir := t.TempDir()
	var captured []StagedTrack
	w := h.workerWithSettings(t, nil, fake, func(_ context.Context, _ store.ImportExtractionJob, tracks []StagedTrack) error {
		for _, track := range tracks {
			data, err := os.ReadFile(track.Path)
			if err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(vaultDir, filepath.Base(track.Path)), data, 0o600); err != nil {
				return err
			}
		}
		captured = tracks
		return nil
	})

	donor := buildAudioDonor(t, t.TempDir(), "Movie Nil Settings.mkv",
		testDonorTrack{lang: "pol", seconds: 0.1, channels: 1},
		testDonorTrack{lang: "eng", seconds: 0.1, channels: 1})
	id := h.seedApproved(donor, referenceSelections())
	if processed, err := w.ProcessOnce(h.ctx); err != nil || !processed {
		t.Fatalf("ProcessOnce = (%v, %v), want (true, nil)", processed, err)
	}
	if status, msg := h.status(id); status != "completed" || msg != "" {
		t.Fatalf("status = %q err %q, want completed", status, msg)
	}

	byLang := stagedByLang(t, captured)
	ref, ok := byLang["en"]
	if !ok {
		t.Fatalf("no staged reference track (got %v)", captured)
	}
	if ref.Codec != "pcm_s16le" {
		t.Errorf("reference codec = %q, want the lossless pcm_s16le extraction", ref.Codec)
	}
	if ref.SourceCodec != "" || ref.SourceChannelCount != 0 {
		t.Errorf("reference provenance = %q/%d, want zero with a nil settings reader",
			ref.SourceCodec, ref.SourceChannelCount)
	}
	if fake.encoderCalls != 0 || len(fake.transcodes) != 0 {
		t.Errorf("transcoder consulted with a nil settings reader: %d availability, %d encodes",
			fake.encoderCalls, len(fake.transcodes))
	}
	vaultRef := filepath.Join(vaultDir, filepath.Base(ref.Path))
	if fileSHA256(t, vaultRef) != fileSHA256(t, ref.Path) {
		t.Error("archived reference is not the byte-identical staged extraction")
	}
}

func fileSHA256(t *testing.T, path string) [32]byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return sha256.Sum256(data)
}

func stagedByLang(t *testing.T, tracks []StagedTrack) map[string]StagedTrack {
	t.Helper()
	out := make(map[string]StagedTrack, len(tracks))
	for _, track := range tracks {
		out[track.Language] = track
	}
	return out
}

// referenceSelections is one archival target and one reference-only track.
func referenceSelections() []store.ImportTrackSelection {
	return []store.ImportTrackSelection{
		{StreamIndex: 0, LangISO2: "pl", Mux: true, TrackRole: store.TrackRoleArchival},
		{StreamIndex: 1, LangISO2: "en", TrackRole: store.TrackRoleReference},
	}
}

// TestReferenceCompressionOffIsByteIdentical proves the shipped default never
// encodes: the reference track keeps the lossless extraction bytes and carries
// no provenance, and the transcoder is never asked to run.
func TestReferenceCompressionOffIsByteIdentical(t *testing.T) {
	h := newHarness(t)
	fake := &fakeTranscoder{available: true}
	var captured []StagedTrack
	w := h.workerWithTranscoder(t, fake, func(_ context.Context, _ store.ImportExtractionJob, tracks []StagedTrack) error {
		captured = tracks
		return nil
	})

	donor := buildAudioDonor(t, t.TempDir(), "Movie Off.mkv",
		testDonorTrack{lang: "pol", seconds: 0.1, channels: 1},
		testDonorTrack{lang: "eng", seconds: 0.1, channels: 1})
	id := h.seedApproved(donor, referenceSelections())
	if processed, err := w.ProcessOnce(h.ctx); err != nil || !processed {
		t.Fatalf("ProcessOnce = (%v, %v), want (true, nil)", processed, err)
	}
	if status, msg := h.status(id); status != "completed" || msg != "" {
		t.Fatalf("status = %q err %q, want completed", status, msg)
	}

	byLang := stagedByLang(t, captured)
	ref, ok := byLang["en"]
	if !ok {
		t.Fatalf("no staged reference track (got %v)", captured)
	}
	if ref.Role.Effective() != store.TrackRoleReference {
		t.Errorf("reference role = %q, want reference", ref.Role)
	}
	if ref.Codec == "opus" {
		t.Errorf("reference codec = opus with compression off; the byte copy must stay lossless")
	}
	if ref.SourceCodec != "" || ref.SourceChannelCount != 0 {
		t.Errorf("reference provenance = %q/%d, want zero with compression off", ref.SourceCodec, ref.SourceChannelCount)
	}
	if len(fake.transcodes) != 0 || fake.encoderCalls != 0 {
		t.Errorf("transcoder called with compression off: %d availability, %d encodes", fake.encoderCalls, len(fake.transcodes))
	}
	if _, err := os.Stat(filepath.Join(h.stagingDir(id), strings.TrimSuffix(filepath.Base(ref.Path), ".mka")+".reference.tmp")); !os.IsNotExist(err) {
		t.Errorf("reference temp left behind (stat err = %v)", err)
	}
}

// TestReferenceCompressionOnArchivesOpusAndLeavesArchivalCopy runs the real
// libopus encode: the reference track becomes Opus 96 kbps / 48 kHz / stereo
// with lossless provenance, while the archival track's bytes are never touched.
func TestReferenceCompressionOnArchivesOpusAndLeavesArchivalCopy(t *testing.T) {
	tool(t, "ffmpeg")
	tool(t, "ffprobe")
	tool(t, "mkvmerge")
	real := transcode.New(transcode.Dependencies{})
	if ok, detail := real.EncoderAvailable(context.Background(), "libopus"); !ok {
		t.Skipf("libopus unavailable: %s", detail)
	}

	h := newHarness(t)
	h.setCompressReferences(t)
	fake := &fakeTranscoder{real: real}

	// Snapshot the already-staged sibling tracks at the moment the reference is
	// encoded: they must be byte-for-byte what the vault later receives.
	snapshots := map[string][]byte{}
	fake.onTranscode = func(req transcode.Request) {
		entries, err := os.ReadDir(filepath.Dir(req.Input))
		if err != nil {
			return
		}
		for _, entry := range entries {
			path := filepath.Join(filepath.Dir(req.Input), entry.Name())
			if path == req.Input || !strings.HasSuffix(entry.Name(), ".mka") {
				continue
			}
			if data, err := os.ReadFile(path); err == nil {
				snapshots[path] = data
			}
		}
	}

	vaultDir := t.TempDir()
	var captured []StagedTrack
	w := h.workerWithTranscoder(t, fake, func(_ context.Context, _ store.ImportExtractionJob, tracks []StagedTrack) error {
		for _, track := range tracks {
			data, err := os.ReadFile(track.Path)
			if err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(vaultDir, filepath.Base(track.Path)), data, 0o600); err != nil {
				return err
			}
		}
		captured = tracks
		return nil
	})

	donor := buildAudioDonor(t, t.TempDir(), "Movie On.mkv",
		testDonorTrack{lang: "pol", seconds: 1, channels: 2},
		testDonorTrack{lang: "eng", seconds: 1, channels: 2})
	id := h.seedApproved(donor, referenceSelections())
	if processed, err := w.ProcessOnce(h.ctx); err != nil || !processed {
		t.Fatalf("ProcessOnce = (%v, %v), want (true, nil)", processed, err)
	}
	if status, msg := h.status(id); status != "completed" || msg != "" {
		t.Fatalf("status = %q err %q, want completed", status, msg)
	}
	if len(fake.transcodes) != 1 {
		t.Fatalf("transcode calls = %d, want exactly 1 (the reference)", len(fake.transcodes))
	}
	if plan := fake.transcodes[0].Plan; plan.Codec != transcode.CodecOpus || plan.BitrateBPS != 96000 ||
		plan.Channels != 2 || plan.ChannelLayout != "stereo" || plan.SampleRate != 48000 {
		t.Errorf("encode plan = %+v, want opus 96k/2ch/stereo/48k", plan)
	}

	byLang := stagedByLang(t, captured)
	archival, ok := byLang["pl"]
	if !ok {
		t.Fatalf("no staged archival track (got %v)", captured)
	}
	if archival.Role.Effective() != store.TrackRoleArchival {
		t.Errorf("archival role = %q, want archival", archival.Role)
	}
	if archival.Codec == "opus" || archival.SourceCodec != "" || archival.SourceChannelCount != 0 {
		t.Errorf("archival track was touched: codec=%q source=%q/%d", archival.Codec, archival.SourceCodec, archival.SourceChannelCount)
	}
	wantBytes, ok := snapshots[archival.Path]
	if !ok {
		t.Fatalf("no mid-job snapshot of the archival track %s", archival.Path)
	}
	vaultArchival := filepath.Join(vaultDir, filepath.Base(archival.Path))
	if got := fileSHA256(t, vaultArchival); got != sha256.Sum256(wantBytes) {
		t.Errorf("archival vault file differs from the staged extraction bytes")
	}

	ref, ok := byLang["en"]
	if !ok {
		t.Fatalf("no staged reference track (got %v)", captured)
	}
	if ref.Role.Effective() != store.TrackRoleReference {
		t.Errorf("reference role = %q, want reference", ref.Role)
	}
	if ref.Codec != "opus" || ref.ChannelCount != 2 || ref.SampleRate != 48000 {
		t.Errorf("reference = codec %q, %d channels, %d Hz; want opus/2/48000", ref.Codec, ref.ChannelCount, ref.SampleRate)
	}
	if ref.SourceCodec != "pcm_s16le" || ref.SourceChannelCount != 2 {
		t.Errorf("reference provenance = %q/%d, want pcm_s16le/2", ref.SourceCodec, ref.SourceChannelCount)
	}
	vaultRef := filepath.Join(vaultDir, filepath.Base(ref.Path))
	if fileSHA256(t, vaultRef) != fileSHA256(t, ref.Path) {
		t.Errorf("reference vault file is not the encoded bytes")
	}
	// #324: the encode is asked for the archived language code and title, and
	// the published reference still carries them.
	if req := fake.transcodes[0]; req.LangISO3 != "eng" || req.LangISO2 != "en" || req.Title != "English" {
		t.Errorf("reference encode metadata = (%q, %q, %q), want (eng, en, English)",
			req.LangISO3, req.LangISO2, req.Title)
	}
	info, err := h.worker.prober.Probe(h.ctx, vaultRef)
	if err != nil {
		t.Fatalf("probe archived reference: %v", err)
	}
	if len(info.Tracks) != 1 {
		t.Fatalf("archived reference has %d tracks, want 1", len(info.Tracks))
	}
	if got := info.Tracks[0]; got.LanguageISO2B != "eng" || got.Title != "English" {
		t.Errorf("archived reference tags = (language %q, title %q), want (eng, English)",
			got.LanguageISO2B, got.Title)
	}
}

// TestReferenceCompressionWithoutLibopusFailsBeforeExtraction proves the
// pre-flight: no extraction output is staged, no vault hook runs, and the error
// names the setting and the encoder.
func TestReferenceCompressionWithoutLibopusFailsBeforeExtraction(t *testing.T) {
	h := newHarness(t)
	h.setCompressReferences(t)
	fake := &fakeTranscoder{available: false, detail: "Codec 'libopus' is not recognized"}
	hookCalled := false
	w := h.workerWithTranscoder(t, fake, func(context.Context, store.ImportExtractionJob, []StagedTrack) error {
		hookCalled = true
		return nil
	})

	donor := buildAudioDonor(t, t.TempDir(), "Movie Missing Encoder.mkv",
		testDonorTrack{lang: "pol", seconds: 0.1, channels: 1},
		testDonorTrack{lang: "eng", seconds: 0.1, channels: 1})
	id := h.seedApproved(donor, referenceSelections())
	job, ok, err := h.db.NextImportExtraction(h.ctx)
	if err != nil || !ok {
		t.Fatalf("NextImportExtraction = (%v, %v)", ok, err)
	}

	jobErr := w.processJob(h.ctx, job)
	if !errors.Is(jobErr, ErrReferenceEncoder) {
		t.Fatalf("processJob error = %v, want ErrReferenceEncoder", jobErr)
	}
	msg := jobErr.Error()
	if !strings.Contains(msg, "compress_references") || !strings.Contains(msg, "libopus") {
		t.Errorf("error %q must name vault.options.compress_references and libopus", msg)
	}
	if len(fake.transcodes) != 0 {
		t.Errorf("transcode calls = %d, want 0", len(fake.transcodes))
	}
	if fake.encoderCalls != 1 {
		t.Errorf("encoder checks = %d, want 1", fake.encoderCalls)
	}
	if hookCalled {
		t.Error("vault hook ran despite the failed pre-flight")
	}
	if _, err := os.Stat(h.stagingDir(id)); !os.IsNotExist(err) {
		t.Errorf("staging dir present after pre-flight failure (stat err = %v)", err)
	}
}

// TestReferenceCompressionNeverTouchesTheVault proves ingestion only reads the
// donor and writes the staged extraction: a pre-existing vault file and the
// donor are unchanged, and only the new library file appears.
func TestReferenceCompressionNeverTouchesTheVault(t *testing.T) {
	tool(t, "ffmpeg")
	tool(t, "ffprobe")
	tool(t, "mkvmerge")
	real := transcode.New(transcode.Dependencies{})
	if ok, detail := real.EncoderAvailable(context.Background(), "libopus"); !ok {
		t.Skipf("libopus unavailable: %s", detail)
	}

	h := newHarness(t)
	h.setCompressReferences(t)
	vaultDir := t.TempDir()
	sentinel := filepath.Join(vaultDir, "already-archived.mka")
	if err := os.WriteFile(sentinel, []byte("vault bytes that must not move"), 0o600); err != nil {
		t.Fatalf("seed vault: %v", err)
	}
	before := fileSHA256(t, sentinel)

	w := h.workerWithTranscoder(t, &fakeTranscoder{real: real}, func(_ context.Context, _ store.ImportExtractionJob, tracks []StagedTrack) error {
		for _, track := range tracks {
			data, err := os.ReadFile(track.Path)
			if err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(vaultDir, filepath.Base(track.Path)), data, 0o600); err != nil {
				return err
			}
		}
		return nil
	})

	donorDir := t.TempDir()
	donor := buildAudioDonor(t, donorDir, "Movie Vault.mkv",
		testDonorTrack{lang: "pol", seconds: 1, channels: 2},
		testDonorTrack{lang: "eng", seconds: 1, channels: 2})
	donorBefore := fileSHA256(t, donor)
	id := h.seedApproved(donor, referenceSelections())
	if processed, err := w.ProcessOnce(h.ctx); err != nil || !processed {
		t.Fatalf("ProcessOnce = (%v, %v), want (true, nil)", processed, err)
	}
	if status, msg := h.status(id); status != "completed" || msg != "" {
		t.Fatalf("status = %q err %q, want completed", status, msg)
	}

	if after := fileSHA256(t, sentinel); after != before {
		t.Error("pre-existing vault file was modified")
	}
	if after := fileSHA256(t, donor); after != donorBefore {
		t.Error("donor file was modified")
	}
	entries, err := os.ReadDir(vaultDir)
	if err != nil {
		t.Fatalf("read vault dir: %v", err)
	}
	if len(entries) != 3 {
		t.Errorf("vault has %d entries, want the sentinel plus the two new tracks", len(entries))
	}
}

// TestReferenceCompressionFailureWipesStaging proves an encode failure leaves
// no half-published track: the row fails, the hook never runs, and the job
// staging directory is gone.
func TestReferenceCompressionFailureWipesStaging(t *testing.T) {
	h := newHarness(t)
	h.setCompressReferences(t)
	fake := &fakeTranscoder{available: true, transcodeErr: errors.New("ffmpeg exploded")}
	hookCalled := false
	w := h.workerWithTranscoder(t, fake, func(context.Context, store.ImportExtractionJob, []StagedTrack) error {
		hookCalled = true
		return nil
	})

	donor := buildAudioDonor(t, t.TempDir(), "Movie Encode Fail.mkv",
		testDonorTrack{lang: "pol", seconds: 0.1, channels: 1},
		testDonorTrack{lang: "eng", seconds: 0.1, channels: 1})
	id := h.seedApproved(donor, referenceSelections())
	if processed, err := w.ProcessOnce(h.ctx); err != nil || !processed {
		t.Fatalf("ProcessOnce = (%v, %v), want (true, nil)", processed, err)
	}
	if status, msg := h.status(id); status != "failed" || !strings.Contains(msg, "ffmpeg exploded") {
		t.Fatalf("status = %q err %q, want failed naming the encode error", status, msg)
	}
	if hookCalled {
		t.Error("vault hook ran after a failed encode")
	}
	if _, err := os.Stat(h.stagingDir(id)); !os.IsNotExist(err) {
		t.Errorf("staging dir present after failed encode (stat err = %v)", err)
	}
}

// TestArchivalTrackNeverInvokesTranscoder proves the setting alone does not
// trigger an encode: only a selected reference track does.
func TestArchivalTrackNeverInvokesTranscoder(t *testing.T) {
	h := newHarness(t)
	h.setCompressReferences(t)
	fake := &fakeTranscoder{available: true}
	var captured []StagedTrack
	w := h.workerWithTranscoder(t, fake, func(_ context.Context, _ store.ImportExtractionJob, tracks []StagedTrack) error {
		captured = tracks
		return nil
	})

	donor := buildAudioDonor(t, t.TempDir(), "Movie Archival.mkv",
		testDonorTrack{lang: "pol", seconds: 0.1, channels: 1})
	id := h.seedApproved(donor, []store.ImportTrackSelection{
		{StreamIndex: 0, LangISO2: "pl", Mux: true, TrackRole: store.TrackRoleArchival},
	})
	if processed, err := w.ProcessOnce(h.ctx); err != nil || !processed {
		t.Fatalf("ProcessOnce = (%v, %v), want (true, nil)", processed, err)
	}
	if status, msg := h.status(id); status != "completed" || msg != "" {
		t.Fatalf("status = %q err %q, want completed", status, msg)
	}
	if fake.encoderCalls != 0 || len(fake.transcodes) != 0 {
		t.Errorf("transcoder called for an archival track: %d availability, %d encodes", fake.encoderCalls, len(fake.transcodes))
	}
	if len(captured) != 1 || captured[0].SourceCodec != "" || captured[0].SourceChannelCount != 0 {
		t.Errorf("archival staged provenance = %+v, want zero", captured)
	}
}
