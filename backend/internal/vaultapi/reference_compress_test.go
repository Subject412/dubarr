package vaultapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Subject412/dubarr/backend/internal/probe"
	"github.com/Subject412/dubarr/backend/internal/store"
	"github.com/Subject412/dubarr/backend/internal/transcode"
)

// referenceFixtureSeconds is long enough that a 10 s PCM track clears the
// compression floor (>= 256 KiB and >= 5%) with room to spare, without making
// each fixture large.
const referenceFixtureSeconds = 10

// mkAudio renders one real audio file; extra is appended before the container
// flags (codec, bitrate, channel count).
func mkAudio(t *testing.T, path string, seconds int, extra ...string) {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg is not available")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe is not available")
	}
	args := []string{"-nostdin", "-y", "-f", "lavfi",
		"-i", fmt.Sprintf("sine=frequency=440:duration=%d", seconds)}
	args = append(args, extra...)
	args = append(args, "-f", "matroska", path)
	if out, err := exec.Command("ffmpeg", args...).CombinedOutput(); err != nil {
		t.Fatalf("build fixture: %v: %s", err, firstOutputLine(out))
	}
}

// recordReference inserts a reference-only row for an existing file.
func (h *languageTagHarness) recordReference(t *testing.T, storedPath, path, codec string, channels, bitrateBPS int, durationMS int64) int64 {
	t.Helper()
	digest, err := hashFile(path)
	if err != nil {
		t.Fatalf("hash fixture: %v", err)
	}
	layout := "1.0"
	switch channels {
	case 2:
		layout = "2.0"
	case 6:
		layout = "5.1"
	case 8:
		layout = "7.1"
	}
	id, err := h.st.RecordVaultTrack(h.ctx, store.VaultTrackRecord{
		VaultMediaID: h.mediaID,
		GroupUUID:    "group",
		LangISO2:     "pl",
		Variant:      "standard",
		FilePath:     storedPath,
		SHA256:       digest,
		Codec:        codec,
		Channels:     layout,
		ChannelCount: channels,
		BitrateBPS:   bitrateBPS,
		SampleRate:   44100,
		DurationMS:   durationMS,
		TrackRole:    store.TrackRoleReference,
	})
	if err != nil {
		t.Fatalf("RecordVaultTrack: %v", err)
	}
	return id
}

func (h *languageTagHarness) previewReferences(t *testing.T) referenceCompressPreviewResponse {
	t.Helper()
	rec := h.post(t, "/api/vault/references/compress/preview", map[string]any{})
	if rec.Code != http.StatusOK {
		t.Fatalf("preview status = %d: %s", rec.Code, rec.Body.String())
	}
	var resp referenceCompressPreviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode preview: %v", err)
	}
	return resp
}

func (h *languageTagHarness) applyReferences(t *testing.T, body map[string]any) (*httptest.ResponseRecorder, referenceCompressApplyResponse) {
	t.Helper()
	rec := h.post(t, "/api/vault/references/compress/apply", body)
	var resp referenceCompressApplyResponse
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode apply: %v", err)
		}
	}
	return rec, resp
}

// TestReferenceCompressPreviewWritesNothingAndNumbersTheCandidate pins the
// preview contract: every reference is listed with its identity, the estimate
// and the channel change, and nothing on disk moves.
func TestReferenceCompressPreviewWritesNothingAndNumbersTheCandidate(t *testing.T) {
	h := newLanguageTagHarness(t)
	path := filepath.Join(h.vaultDir, "Movie (2020).pl.mka")
	mkAudio(t, path, referenceFixtureSeconds, "-c:a", "pcm_s16le")
	trackID := h.recordReference(t, "Movie (2020).pl.mka", path, "pcm_s16le", 1, 705600, referenceFixtureSeconds*1000)
	before, err := hashFile(path)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}

	resp := h.previewReferences(t)
	if resp.Candidates != 1 || len(resp.Rows) != 1 || resp.PlanID == "" || resp.PlanHash == "" || resp.ExpiresAt == "" {
		t.Fatalf("preview = %+v, want one candidate with a plan", resp)
	}
	row := resp.Rows[0]
	if row.TrackID != trackID || row.Skip || !row.Changed || row.Codec != "pcm_s16le" {
		t.Fatalf("row = %+v", row)
	}
	if row.ChannelCount != 1 || row.ChannelChange != "mono → stereo" {
		t.Errorf("channel change = %d/%q, want 1/mono → stereo", row.ChannelCount, row.ChannelChange)
	}
	if row.EstimatedBytes <= 0 || row.SavingBytes <= 0 || row.SavingPct <= 0 {
		t.Errorf("row numbers = %+v, want a positive estimate and saving", row)
	}
	if row.SizeBytes <= 0 || row.DurationMS != referenceFixtureSeconds*1000 {
		t.Errorf("row size/duration = %d/%d", row.SizeBytes, row.DurationMS)
	}
	after, err := hashFile(path)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	if before != after {
		t.Error("the preview changed the vault file")
	}
}

// TestReferenceCompressPreviewOnlyListsReferences pins the scope: a dub or an
// archival row is never a candidate and is not listed at all.
func TestReferenceCompressPreviewOnlyListsReferences(t *testing.T) {
	h := newLanguageTagHarness(t)
	archivalPath := filepath.Join(h.vaultDir, "archival.pl.mka")
	mkAudio(t, archivalPath, referenceFixtureSeconds, "-c:a", "pcm_s16le")
	digest, err := hashFile(archivalPath)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	if _, err := h.st.RecordVaultTrack(h.ctx, store.VaultTrackRecord{
		VaultMediaID: h.mediaID, GroupUUID: "group", LangISO2: "pl", Variant: "standard",
		FilePath: "archival.pl.mka", SHA256: digest, Codec: "pcm_s16le", Channels: "1.0",
		ChannelCount: 1, BitrateBPS: 705600, SampleRate: 44100, DurationMS: 10000,
		TrackRole: store.TrackRoleArchival,
	}); err != nil {
		t.Fatalf("RecordVaultTrack: %v", err)
	}

	resp := h.previewReferences(t)
	if len(resp.Rows) != 0 || resp.Candidates != 0 {
		t.Fatalf("preview = %+v, want no rows for an archival-only vault", resp)
	}
}

// TestReferenceCompressPreviewReasons covers the closed skip vocabulary with
// numbers, not adjectives: each row carries the machine reason the UI maps.
func TestReferenceCompressPreviewReasons(t *testing.T) {
	h := newLanguageTagHarness(t)

	// Already Opus: nothing to gain.
	opusPath := filepath.Join(h.vaultDir, "opus.pl.mka")
	mkAudio(t, opusPath, referenceFixtureSeconds, "-c:a", "libopus", "-b:a", "96k")
	opusID := h.recordReference(t, "opus.pl.mka", opusPath, "opus", 1, 96000, 10000)

	// A low-bitrate AAC file would grow at the 96 kbps target.
	growPath := filepath.Join(h.vaultDir, "grow.pl.mka")
	mkAudio(t, growPath, referenceFixtureSeconds, "-c:a", "aac", "-b:a", "32k")
	growID := h.recordReference(t, "grow.pl.mka", growPath, "aac", 1, 32000, 10000)

	// A 128 kbps AAC saves under 256 KiB.
	smallPath := filepath.Join(h.vaultDir, "small.pl.mka")
	mkAudio(t, smallPath, referenceFixtureSeconds, "-c:a", "aac", "-b:a", "128k")
	smallID := h.recordReference(t, "small.pl.mka", smallPath, "aac", 1, 128000, 10000)

	// A row whose file is gone.
	missingID, err := h.st.RecordVaultTrack(h.ctx, store.VaultTrackRecord{
		VaultMediaID: h.mediaID, GroupUUID: "group", LangISO2: "pl", Variant: "standard",
		FilePath: "missing.pl.mka", SHA256: "sha-missing", Codec: "pcm_s16le", Channels: "1.0",
		ChannelCount: 1, BitrateBPS: 705600, SampleRate: 44100, DurationMS: 10000,
		TrackRole: store.TrackRoleReference,
	})
	if err != nil {
		t.Fatalf("RecordVaultTrack: %v", err)
	}

	// A row blocked by a live sync job.
	jobPath := filepath.Join(h.vaultDir, "job.pl.mka")
	mkAudio(t, jobPath, referenceFixtureSeconds, "-c:a", "pcm_s16le")
	jobID := h.recordReference(t, "job.pl.mka", jobPath, "pcm_s16le", 1, 705600, 10000)
	if _, err := h.st.DB.Exec(`INSERT INTO sync_mux_jobs
		(target_track_id, target_video_path, target_lang_iso2, status)
		VALUES (?, '/tmp/x.mkv', 'pl', 'analyzing')`, jobID); err != nil {
		t.Fatalf("insert sync job: %v", err)
	}

	// A reference member of a superseded set, and an unmappable language.
	set, err := h.st.CreateVaultSet(h.ctx, store.VaultSetCreate{
		GroupUUID: "superseded-group", VaultMediaID: h.mediaID,
	})
	if err != nil {
		t.Fatalf("CreateVaultSet: %v", err)
	}
	if _, err := h.st.TransitionVaultSet(h.ctx, set.ID, store.VaultSetSuperseded); err != nil {
		t.Fatalf("TransitionVaultSet: %v", err)
	}
	setPath := filepath.Join(h.vaultDir, "set.pl.mka")
	mkAudio(t, setPath, referenceFixtureSeconds, "-c:a", "pcm_s16le")
	setDigest, err := hashFile(setPath)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	setID, err := h.st.RecordVaultTrack(h.ctx, store.VaultTrackRecord{
		VaultMediaID: h.mediaID, GroupUUID: "superseded-group", LangISO2: "pl", Variant: "standard",
		FilePath: "set.pl.mka", SHA256: setDigest, Codec: "pcm_s16le", Channels: "1.0",
		ChannelCount: 1, BitrateBPS: 705600, SampleRate: 44100, DurationMS: 10000,
		TrackRole: store.TrackRoleReference, SetID: set.ID,
	})
	if err != nil {
		t.Fatalf("RecordVaultTrack: %v", err)
	}
	zzPath := filepath.Join(h.vaultDir, "zz.pl.mka")
	mkAudio(t, zzPath, referenceFixtureSeconds, "-c:a", "pcm_s16le")
	zzID := h.recordReference(t, "zz.pl.mka", zzPath, "pcm_s16le", 1, 705600, 10000)
	if _, err := h.st.DB.Exec(`UPDATE audio_tracks SET lang_iso2 = 'zz' WHERE id = ?`, zzID); err != nil {
		t.Fatalf("set zz language: %v", err)
	}

	resp := h.previewReferences(t)
	if resp.Candidates != 0 || resp.PlanID != "" {
		t.Fatalf("preview = %+v, want no candidates", resp)
	}
	reasons := map[int64]string{}
	messages := map[int64]string{}
	for _, row := range resp.Rows {
		reasons[row.TrackID] = row.Reason
		messages[row.TrackID] = row.Message
	}
	want := map[int64]string{
		opusID:    "already_opus",
		growID:    "would_grow",
		smallID:   "saving_too_small",
		missingID: tagReasonMissingFile,
		jobID:     tagReasonJobInFlight,
		setID:     tagReasonSetNotActive,
		zzID:      tagReasonUnmappable,
	}
	if len(reasons) != len(want) {
		t.Fatalf("rows = %+v, want %d", resp.Rows, len(want))
	}
	for id, code := range want {
		if reasons[id] != code {
			t.Errorf("track %d reason = %q, want %q (%s)", id, reasons[id], code, messages[id])
		}
		if messages[id] == "" {
			t.Errorf("track %d has no human message", id)
		}
	}
	// The savings reason states both floors, and the channel change is visible
	// on a row that is skipped for it.
	for _, row := range resp.Rows {
		if row.TrackID == smallID {
			if !strings.Contains(row.Message, "262144") || !strings.Contains(row.Message, "%") {
				t.Errorf("small-saving message = %q", row.Message)
			}
		}
	}
}

// TestReferenceCompressPreviewUnknownDuration injects a probe that states no
// duration: the estimate cannot be trusted, so the row is skipped rather than
// encoded blind.
func TestReferenceCompressPreviewUnknownDuration(t *testing.T) {
	h := newLanguageTagHarness(t)
	path := filepath.Join(h.vaultDir, "nodur.pl.mka")
	mkAudio(t, path, referenceFixtureSeconds, "-c:a", "pcm_s16le")
	trackID := h.recordReference(t, "nodur.pl.mka", path, "pcm_s16le", 1, 705600, 0)
	h.svc.prober = probe.New(probe.Dependencies{Run: func(context.Context, string, ...string) ([]byte, error) {
		return []byte(`{"streams":[{"codec_name":"pcm_s16le","codec_type":"audio","channels":1,"bit_rate":"705600"}],"format":{"format_name":"matroska"}}`), nil
	}})

	resp := h.previewReferences(t)
	if resp.Candidates != 0 || len(resp.Rows) != 1 || resp.Rows[0].Reason != "unknown_duration" {
		t.Fatalf("preview = %+v, want one unknown_duration skip", resp)
	}
	if resp.Rows[0].TrackID != trackID {
		t.Errorf("row track = %d, want %d", resp.Rows[0].TrackID, trackID)
	}
}

// TestReferenceCompressApplyRequiresConfirmAndALivePlan binds apply to an
// explicit confirmation and the plan the operator saw.
func TestReferenceCompressApplyRequiresConfirmAndALivePlan(t *testing.T) {
	h := newLanguageTagHarness(t)
	path := filepath.Join(h.vaultDir, "Movie (2020).pl.mka")
	mkAudio(t, path, referenceFixtureSeconds, "-c:a", "pcm_s16le")
	h.recordReference(t, "Movie (2020).pl.mka", path, "pcm_s16le", 1, 705600, 10000)
	plan := h.previewReferences(t)
	if plan.PlanID == "" {
		t.Fatal("preview produced no plan")
	}

	rec, _ := h.applyReferences(t, map[string]any{"plan_id": plan.PlanID, "plan_hash": plan.PlanHash})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("no-confirm status = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	rec, _ = h.applyReferences(t, map[string]any{"plan_id": "rc-stale", "plan_hash": "sha256:stale", "confirm": true})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), codeStalePlan) {
		t.Fatalf("stale status = %d: %s", rec.Code, rec.Body.String())
	}
}

// TestReferenceCompressApplyCompressesAuditsAndTrashes is the happy path: the
// file becomes Opus stereo, the row and audit carry the before/after numbers,
// identity is untouched and the old bytes are in the Vault Trash.
func TestReferenceCompressApplyCompressesAuditsAndTrashes(t *testing.T) {
	h := newLanguageTagHarness(t)
	path := filepath.Join(h.vaultDir, "Movie (2020).pl.mka")
	mkAudio(t, path, referenceFixtureSeconds, "-c:a", "pcm_s16le")
	trackID := h.recordReference(t, "Movie (2020).pl.mka", path, "pcm_s16le", 1, 705600, 10000)
	oldBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read old: %v", err)
	}
	before, found, err := h.st.VaultTrackByID(h.ctx, trackID)
	if err != nil || !found {
		t.Fatalf("VaultTrackByID = (found=%v, err=%v)", found, err)
	}
	plan := h.previewReferences(t)
	if plan.PlanID == "" || plan.Candidates != 1 {
		t.Fatalf("preview = %+v", plan)
	}

	rec, resp := h.applyReferences(t, map[string]any{
		"plan_id": plan.PlanID, "plan_hash": plan.PlanHash, "confirm": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("apply status = %d: %s", rec.Code, rec.Body.String())
	}
	if len(resp.Changed) != 1 || len(resp.Failed) != 0 || resp.Changed[0].TrackID != trackID {
		t.Fatalf("apply = %+v", resp)
	}

	info, err := probe.New(probe.Dependencies{}).Probe(h.ctx, path)
	if err != nil || len(info.Tracks) == 0 {
		t.Fatalf("probe rewritten file: %v", err)
	}
	track := info.Tracks[0]
	if !strings.EqualFold(track.Codec, "opus") || track.Channels != 2 {
		t.Fatalf("rewritten codec/channels = %q/%d, want opus/2", track.Codec, track.Channels)
	}
	if got := info.DurationMS; got < 9000 || got > 11000 {
		t.Errorf("rewritten duration = %d ms, want ~10000", got)
	}
	if track.LanguageISO2B != "pol" || track.Title != "Polish" {
		t.Errorf("rewritten tags = %q/%q, want pol/Polish", track.LanguageISO2B, track.Title)
	}

	got, _, err := h.st.VaultTrackByID(h.ctx, trackID)
	if err != nil {
		t.Fatalf("VaultTrackByID: %v", err)
	}
	digest, err := hashFile(path)
	if err != nil {
		t.Fatalf("hash rewritten: %v", err)
	}
	if got.SHA256 != digest {
		t.Errorf("row sha = %q, want %q", got.SHA256, digest)
	}
	if !strings.EqualFold(got.Codec, "opus") || got.ChannelCount != 2 || got.Channels != "2.0" {
		t.Errorf("row codec/channels = %q/%d/%q", got.Codec, got.ChannelCount, got.Channels)
	}
	if got.SampleRate != 48000 || got.BitrateBPS <= 0 {
		t.Errorf("row sample rate/bitrate = %d/%d", got.SampleRate, got.BitrateBPS)
	}
	if got.DurationMS < 9000 || got.DurationMS > 11000 {
		t.Errorf("row duration = %d, want ~10000", got.DurationMS)
	}
	if got.SourceCodec != "pcm_s16le" || got.SourceChannelCount != 1 {
		t.Errorf("source provenance = %q/%d, want pcm_s16le/1", got.SourceCodec, got.SourceChannelCount)
	}
	if got.TrackRole != store.TrackRoleReference {
		t.Errorf("role = %q, want reference", got.TrackRole)
	}
	// Identity is untouched.
	if got.VaultMediaID != before.VaultMediaID || got.LangISO2 != before.LangISO2 ||
		got.Variant != before.Variant || got.GroupUUID != before.GroupUUID {
		t.Errorf("identity changed: before %+v, after %+v", before, got)
	}

	var status, detail, trashPath, actor string
	if err := h.st.DB.QueryRow(`SELECT status, COALESCE(detail, ''), trash_path, actor
		FROM vault_replacements WHERE track_id = ?`, trackID).Scan(&status, &detail, &trashPath, &actor); err != nil {
		t.Fatalf("read audit: %v", err)
	}
	for _, want := range []string{
		`"kind":"reference_compression"`, `"old_codec":"pcm_s16le"`, `"codec":"opus"`,
		`"old_bytes":`, `"new_bytes":`,
	} {
		if !strings.Contains(detail, want) {
			t.Errorf("audit detail %q does not contain %s", detail, want)
		}
	}
	if status != "completed" || actor != "operator" {
		t.Errorf("audit = %s/%q", status, actor)
	}
	trash, err := os.ReadFile(filepath.Join(h.vaultDir, filepath.FromSlash(trashPath)))
	if err != nil {
		t.Fatalf("read trash: %v", err)
	}
	if !bytes.Equal(trash, oldBytes) {
		t.Error("trash does not hold the original bytes")
	}

	// The run is resumable: the now-Opus track is skipped, not re-encoded.
	if again := h.previewReferences(t); again.Candidates != 0 || again.PlanID != "" {
		t.Fatalf("second preview = %+v, want zero candidates", again)
	}
}

// TestReferenceCompressApplyDiscardsANonSavingEncode pins the measured rule: a
// previewed candidate whose encode did not actually save enough keeps its
// original bytes and is reported as a skip, not silently dropped.
// recordSevenOneReference writes an 8-channel fixture, records it as a
// truehd/7.1 reference and places it at the canonical name the default template
// renders. It returns the row id, the old vault-relative path and the old bytes.
func (h *languageTagHarness) recordSevenOneReference(t *testing.T) (int64, string, []byte) {
	t.Helper()
	h.seedMovieTarget(t)
	staging := filepath.Join(h.vaultDir, "staging.pl.mka")
	mkAudio(t, staging, referenceFixtureSeconds, "-c:a", "pcm_s16le", "-ac", "8")
	id := h.recordReference(t, "staging.pl.mka", staging, "truehd", 8,
		8*48000*16, referenceFixtureSeconds*1000)

	location, ok := h.vaultLocations(t)[id]
	if !ok || location.Expected == "" {
		t.Fatalf("vault listing has no projected path for track %d", id)
	}
	canonical := filepath.Join(h.vaultDir, filepath.FromSlash(location.Expected))
	h.moveTrack(t, id, staging, canonical)
	content, err := os.ReadFile(canonical)
	if err != nil {
		t.Fatalf("read the canonical fixture: %v", err)
	}
	return id, location.Expected, content
}

// TestReferenceCompressApplyRenamesToTheCodecExpectedPath is #458: a compressed
// reference adopts the name its updated codec renders, so path and expected_path
// agree again and the row no longer needs an organise. The replacement audit and
// its trash entry keep the old name.
func TestReferenceCompressApplyRenamesToTheCodecExpectedPath(t *testing.T) {
	h := newLanguageTagHarness(t)
	trackID, oldRel, oldBytes := h.recordSevenOneReference(t)
	oldAbs := filepath.Join(h.vaultDir, filepath.FromSlash(oldRel))
	wantRel := strings.Replace(oldRel, "[Standard TRUEHD 7.1]", "[Standard OPUS 2.0]", 1)
	if wantRel == oldRel {
		t.Fatalf("the fixture name %q has no codec tokens to rename", oldRel)
	}
	wantAbs := filepath.Join(h.vaultDir, filepath.FromSlash(wantRel))

	plan := h.previewReferences(t)
	if plan.Candidates != 1 || plan.PlanID == "" {
		t.Fatalf("preview = %+v, want one candidate", plan)
	}
	rec, resp := h.applyReferences(t, map[string]any{
		"plan_id": plan.PlanID, "plan_hash": plan.PlanHash, "confirm": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("apply status = %d: %s", rec.Code, rec.Body.String())
	}
	if len(resp.Changed) != 1 || len(resp.Failed) != 0 {
		t.Fatalf("apply = %+v, want one changed row", resp)
	}
	if resp.Changed[0].Path != wantRel {
		t.Errorf("changed path = %q, want the canonical name %q", resp.Changed[0].Path, wantRel)
	}

	if _, err := os.Stat(oldAbs); !os.IsNotExist(err) {
		t.Errorf("the old name still exists: %v", err)
	}
	if _, err := os.Stat(wantAbs); err != nil {
		t.Fatalf("the canonical name was not written: %v", err)
	}

	track, found, err := h.st.VaultTrackByID(h.ctx, trackID)
	if err != nil || !found {
		t.Fatalf("VaultTrackByID = (found=%v, err=%v)", found, err)
	}
	digest, err := hashFile(wantAbs)
	if err != nil {
		t.Fatalf("hash the renamed file: %v", err)
	}
	if track.FilePath != wantRel || track.SHA256 != digest {
		t.Errorf("row = path %q sha %q, want %q / %q", track.FilePath, track.SHA256, wantRel, digest)
	}
	if !strings.EqualFold(track.Codec, "opus") || track.Channels != "2.0" {
		t.Errorf("row codec = %q/%q, want opus/2.0", track.Codec, track.Channels)
	}

	location := h.vaultLocations(t)[trackID]
	if location.Expected != wantRel || location.State != "in_place" {
		t.Errorf("listing = expected %q state %q, want %q/in_place",
			location.Expected, location.State, wantRel)
	}

	var status, finalPath, trashPath string
	if err := h.st.DB.QueryRow(`SELECT status, final_path, trash_path FROM vault_replacements
		WHERE track_id = ?`, trackID).Scan(&status, &finalPath, &trashPath); err != nil {
		t.Fatalf("read the replacement audit: %v", err)
	}
	if status != "completed" || finalPath != oldRel {
		t.Errorf("replacement = %s/%q, want completed/%q", status, finalPath, oldRel)
	}
	if !strings.HasSuffix(trashPath, filepath.Base(oldRel)) {
		t.Errorf("trash path %q does not keep the old basename %q", trashPath, filepath.Base(oldRel))
	}
	trash, err := os.ReadFile(filepath.Join(h.vaultDir, filepath.FromSlash(trashPath)))
	if err != nil {
		t.Fatalf("read the trash entry: %v", err)
	}
	if !bytes.Equal(trash, oldBytes) {
		t.Error("the trash entry does not hold the pre-compression bytes")
	}

	// A second preview has nothing to compress and, crucially, no
	// needs_organise skip left behind.
	again := h.previewReferences(t)
	if again.Candidates != 0 || len(again.Rows) != 1 || again.Rows[0].Reason != "already_opus" {
		t.Fatalf("second preview = %+v, want zero candidates and already_opus", again)
	}
}

// TestReferenceCompressApplyRefusesACanonicalNameCollision pins the no-overwrite
// gate: an occupied canonical name fails the row before the encode and changes
// nothing.
func TestReferenceCompressApplyRefusesACanonicalNameCollision(t *testing.T) {
	h := newLanguageTagHarness(t)
	trackID, oldRel, oldBytes := h.recordSevenOneReference(t)
	oldAbs := filepath.Join(h.vaultDir, filepath.FromSlash(oldRel))
	wantRel := strings.Replace(oldRel, "[Standard TRUEHD 7.1]", "[Standard OPUS 2.0]", 1)
	wantAbs := filepath.Join(h.vaultDir, filepath.FromSlash(wantRel))
	collider := []byte("another track already owns this name")
	if err := os.WriteFile(wantAbs, collider, 0o444); err != nil {
		t.Fatalf("occupy the canonical name: %v", err)
	}
	before, found, err := h.st.VaultTrackByID(h.ctx, trackID)
	if err != nil || !found {
		t.Fatalf("VaultTrackByID = (found=%v, err=%v)", found, err)
	}

	plan := h.previewReferences(t)
	if plan.Candidates != 1 {
		t.Fatalf("preview = %+v, want one candidate", plan)
	}
	rec, resp := h.applyReferences(t, map[string]any{
		"plan_id": plan.PlanID, "plan_hash": plan.PlanHash, "confirm": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("apply status = %d: %s", rec.Code, rec.Body.String())
	}
	if len(resp.Failed) != 1 || len(resp.Changed) != 0 {
		t.Fatalf("apply = %+v, want one failed row", resp)
	}
	if !strings.Contains(resp.Failed[0].Detail, "already taken") {
		t.Errorf("detail = %q, want the collision", resp.Failed[0].Detail)
	}

	got, err := os.ReadFile(oldAbs)
	if err != nil || !bytes.Equal(got, oldBytes) {
		t.Errorf("the original file changed: %v", err)
	}
	got, err = os.ReadFile(wantAbs)
	if err != nil || !bytes.Equal(got, collider) {
		t.Errorf("the colliding file changed: %v", err)
	}
	after, found, err := h.st.VaultTrackByID(h.ctx, trackID)
	if err != nil || !found {
		t.Fatalf("VaultTrackByID = (found=%v, err=%v)", found, err)
	}
	if after.FilePath != before.FilePath || after.SHA256 != before.SHA256 ||
		after.Codec != before.Codec || after.ChannelCount != before.ChannelCount {
		t.Errorf("the row changed: before %+v, after %+v", before, after)
	}
	var replacements int
	if err := h.st.DB.QueryRow(`SELECT count(*) FROM vault_replacements WHERE track_id = ?`, trackID).
		Scan(&replacements); err != nil {
		t.Fatalf("count replacements: %v", err)
	}
	if replacements != 0 {
		t.Errorf("vault_replacements rows = %d, want none", replacements)
	}
	if n := len(h.previewReferences(t).Rows); n != 1 {
		t.Errorf("preview rows after the refusal = %d, want the row still listed", n)
	}
}

// TestReferenceCompressApplyReportsPublishedBytesWhenTheRenameFails is the
// partial-success branch: the compressed bytes are published and the row's
// digest/codec are updated, but a name that appears after the pre-encode check
// makes only the canonical rename fail. The result is a changed row with a
// detail, never a failed compression.
func TestReferenceCompressApplyReportsPublishedBytesWhenTheRenameFails(t *testing.T) {
	h := newLanguageTagHarness(t)
	trackID, oldRel, oldBytes := h.recordSevenOneReference(t)
	oldAbs := filepath.Join(h.vaultDir, filepath.FromSlash(oldRel))
	wantRel := strings.Replace(oldRel, "[Standard TRUEHD 7.1]", "[Standard OPUS 2.0]", 1)
	if wantRel == oldRel {
		t.Fatalf("the fixture name %q has no codec tokens to rename", oldRel)
	}
	wantAbs := filepath.Join(h.vaultDir, filepath.FromSlash(wantRel))

	plan := h.previewReferences(t)
	if plan.Candidates != 1 || plan.PlanID == "" {
		t.Fatalf("preview = %+v, want one candidate", plan)
	}

	// The real encode runs, then the sentinel appears at the canonical name:
	// the pre-encode check already passed, so only RenameVerified collides.
	sentinel := []byte("collision")
	h.svc.transcoder = transcode.New(transcode.Dependencies{
		LookPath: func(name string) (string, error) { return name, nil },
		Run: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
			if err != nil {
				return out, err
			}
			if name == "ffmpeg" {
				if werr := os.WriteFile(wantAbs, sentinel, 0o644); werr != nil {
					return nil, fmt.Errorf("write the rename collision: %w", werr)
				}
			}
			return out, nil
		}})

	rec, resp := h.applyReferences(t, map[string]any{
		"plan_id": plan.PlanID, "plan_hash": plan.PlanHash, "confirm": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("apply status = %d: %s", rec.Code, rec.Body.String())
	}
	if len(resp.Changed) != 1 || len(resp.Failed) != 0 {
		t.Fatalf("apply = changed %+v failed %+v, want one changed row", resp.Changed, resp.Failed)
	}
	row := resp.Changed[0]
	if row.TrackID != trackID || row.Path != oldRel || !row.Changed {
		t.Errorf("changed row = %+v, want track %d at the old path %q", row, trackID, oldRel)
	}
	if !strings.Contains(row.Detail, "exists") {
		t.Errorf("detail = %q, want the rename collision", row.Detail)
	}

	// The compressed bytes really were published at the old name.
	published, err := os.ReadFile(oldAbs)
	if err != nil {
		t.Fatalf("read the old name: %v", err)
	}
	if bytes.Equal(published, oldBytes) {
		t.Error("the old name still holds the pre-compression bytes")
	}
	digest, err := hashFile(oldAbs)
	if err != nil {
		t.Fatalf("hash the published file: %v", err)
	}
	track, found, err := h.st.VaultTrackByID(h.ctx, trackID)
	if err != nil || !found {
		t.Fatalf("VaultTrackByID = (found=%v, err=%v)", found, err)
	}
	if track.SHA256 != digest {
		t.Errorf("row sha = %q, want the published %q", track.SHA256, digest)
	}
	if track.FilePath != oldRel {
		t.Errorf("row path = %q, want the old name %q", track.FilePath, oldRel)
	}
	if !strings.EqualFold(track.Codec, "opus") || track.Channels != "2.0" {
		t.Errorf("row codec = %q/%q, want opus/2.0", track.Codec, track.Channels)
	}

	// The canonical name still holds the sentinel: nothing overwrote it.
	got, err := os.ReadFile(wantAbs)
	if err != nil {
		t.Fatalf("read the canonical name: %v", err)
	}
	if !bytes.Equal(got, sentinel) {
		t.Error("the canonical name was overwritten")
	}
}

// TestReferenceCompressApplyWithoutCodecTokensKeepsTheName is the no-op side:
// a template that renders no codec-derived token compresses in place.
func TestReferenceCompressApplyWithoutCodecTokensKeepsTheName(t *testing.T) {
	h := newLanguageTagHarness(t)
	h.setNaming("{Title} ({Year})", "{Title}")
	h.seedMovieTarget(t)
	path := filepath.Join(h.vaultDir, "Movie (2020).pl.mka")
	mkAudio(t, path, referenceFixtureSeconds, "-c:a", "pcm_s16le")
	trackID := h.recordReference(t, "Movie (2020).pl.mka", path, "pcm_s16le", 1,
		705600, referenceFixtureSeconds*1000)

	location, ok := h.vaultLocations(t)[trackID]
	if !ok || location.Expected == "" {
		t.Fatalf("vault listing has no projected path for track %d", trackID)
	}
	canonical := filepath.Join(h.vaultDir, filepath.FromSlash(location.Expected))
	h.moveTrack(t, trackID, path, canonical)

	plan := h.previewReferences(t)
	if plan.Candidates != 1 {
		t.Fatalf("preview = %+v, want one candidate", plan)
	}
	rec, resp := h.applyReferences(t, map[string]any{
		"plan_id": plan.PlanID, "plan_hash": plan.PlanHash, "confirm": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("apply status = %d: %s", rec.Code, rec.Body.String())
	}
	if len(resp.Changed) != 1 || resp.Changed[0].Path != location.Expected {
		t.Fatalf("apply = %+v, want one change at the unchanged name %q", resp, location.Expected)
	}
	if _, err := os.Stat(canonical); err != nil {
		t.Errorf("the file moved despite the template: %v", err)
	}
	track, found, err := h.st.VaultTrackByID(h.ctx, trackID)
	if err != nil || !found {
		t.Fatalf("VaultTrackByID = (found=%v, err=%v)", found, err)
	}
	if track.FilePath != location.Expected {
		t.Errorf("stored path = %q, want the unchanged %q", track.FilePath, location.Expected)
	}
	if after := h.vaultLocations(t)[trackID]; after.State != "in_place" {
		t.Errorf("listing state = %q, want in_place", after.State)
	}
}

func TestReferenceCompressApplyDiscardsANonSavingEncode(t *testing.T) {
	h := newLanguageTagHarness(t)
	path := filepath.Join(h.vaultDir, "grower.pl.mka")
	mkAudio(t, path, referenceFixtureSeconds, "-c:a", "pcm_s16le")
	trackID := h.recordReference(t, "grower.pl.mka", path, "pcm_s16le", 1, 705600, 10000)
	before, err := hashFile(path)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	plan := h.previewReferences(t)
	if plan.Candidates != 1 {
		t.Fatalf("preview = %+v, want one candidate", plan)
	}

	// A transcoder whose "encode" writes more bytes than the original while
	// claiming the target stream. The measured size must win over the claim.
	originalSize, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	h.svc.transcoder = transcode.New(transcode.Dependencies{
		LookPath: func(name string) (string, error) { return name, nil },
		Run: func(_ context.Context, name string, args ...string) ([]byte, error) {
			if name == "ffprobe" {
				return []byte(`{"streams":[{"codec_name":"opus","codec_type":"audio","channels":2,"bit_rate":"96000","duration":"10.0"}],"format":{"duration":"10.0","bit_rate":"96000"}}`), nil
			}
			out := args[len(args)-1]
			return nil, os.WriteFile(out, make([]byte, originalSize.Size()+1<<20), 0o644)
		},
	})

	rec, resp := h.applyReferences(t, map[string]any{
		"plan_id": plan.PlanID, "plan_hash": plan.PlanHash, "confirm": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("apply status = %d: %s", rec.Code, rec.Body.String())
	}
	if len(resp.Changed) != 0 || len(resp.Failed) != 0 || len(resp.Skipped) != 1 {
		t.Fatalf("apply = %+v, want one skip", resp)
	}
	if resp.Skipped[0].Reason != compressReasonNoSaving || resp.Skipped[0].Message == "" {
		t.Fatalf("skipped = %+v", resp.Skipped[0])
	}
	after, err := hashFile(path)
	if err != nil {
		t.Fatalf("hash after: %v", err)
	}
	if after != before {
		t.Error("a non-saving encode changed the original")
	}
	if got, _, _ := h.st.VaultTrackByID(h.ctx, trackID); got.SHA256 != before {
		t.Errorf("row sha changed to %q", got.SHA256)
	}
	var audits int
	if err := h.st.DB.QueryRow(`SELECT count(*) FROM vault_replacements WHERE track_id = ?`, trackID).
		Scan(&audits); err != nil {
		t.Fatalf("count audits: %v", err)
	}
	if audits != 0 {
		t.Errorf("vault_replacements rows = %d, want none", audits)
	}
}

// TestReferenceCompressApplyContinuesAfterOneFailure proves the per-file loop:
// one encode that fails is reported and the next reference is still compressed.
func TestReferenceCompressApplyContinuesAfterOneFailure(t *testing.T) {
	h := newLanguageTagHarness(t)
	failDir := filepath.Join(h.vaultDir, "a")
	okDir := filepath.Join(h.vaultDir, "b")
	for _, dir := range []string{failDir, okDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
	}
	failPath := filepath.Join(failDir, "A (2020).pl.mka")
	okPath := filepath.Join(okDir, "B (2020).pl.mka")
	mkAudio(t, failPath, referenceFixtureSeconds, "-c:a", "pcm_s16le")
	mkAudio(t, okPath, referenceFixtureSeconds, "-c:a", "pcm_s16le")
	failID := h.recordReference(t, "a/A (2020).pl.mka", failPath, "pcm_s16le", 1, 705600, 10000)
	okID := h.recordReference(t, "b/B (2020).pl.mka", okPath, "pcm_s16le", 1, 705600, 10000)
	plan := h.previewReferences(t)
	if plan.Candidates != 2 {
		t.Fatalf("preview = %d candidates, want 2", plan.Candidates)
	}

	var encodes atomic.Int64
	realRun := func(ctx context.Context, name string, args ...string) ([]byte, error) {
		return exec.CommandContext(ctx, name, args...).CombinedOutput()
	}
	h.svc.transcoder = transcode.New(transcode.Dependencies{Run: func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if name != "ffprobe" {
			for _, arg := range args {
				if arg == failPath {
					encodes.Add(1)
					return nil, os.ErrInvalid
				}
			}
		}
		return realRun(ctx, name, args...)
	}})

	rec, resp := h.applyReferences(t, map[string]any{
		"plan_id": plan.PlanID, "plan_hash": plan.PlanHash, "confirm": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("apply status = %d: %s", rec.Code, rec.Body.String())
	}
	if len(resp.Failed) != 1 || resp.Failed[0].TrackID != failID || len(resp.Changed) != 1 || resp.Changed[0].TrackID != okID {
		t.Fatalf("apply = changed %+v failed %+v", resp.Changed, resp.Failed)
	}
	if encodes.Load() != 1 {
		t.Errorf("failed encode attempts = %d, want 1", encodes.Load())
	}
	if got, _, _ := h.st.VaultTrackByID(h.ctx, okID); !strings.EqualFold(got.Codec, "opus") {
		t.Errorf("second reference codec = %q, want opus", got.Codec)
	}
	if got, _, _ := h.st.VaultTrackByID(h.ctx, failID); !strings.EqualFold(got.Codec, "pcm_s16le") {
		t.Errorf("failed reference codec = %q, want it untouched", got.Codec)
	}
}

// TestReferenceCompressApplyKeepsKnownDurationWhenProbeOmitsIt pins the
// completion fallback: Verify accepts an output probe with no duration, and
// completion writes the column unconditionally, so a missing output duration
// must not wipe the measured length the preview judged.
func TestReferenceCompressApplyKeepsKnownDurationWhenProbeOmitsIt(t *testing.T) {
	h := newLanguageTagHarness(t)
	path := filepath.Join(h.vaultDir, "nodur-encode.pl.mka")
	mkAudio(t, path, referenceFixtureSeconds, "-c:a", "pcm_s16le")
	trackID := h.recordReference(t, "nodur-encode.pl.mka", path, "pcm_s16le", 1, 705600, 10000)
	plan := h.previewReferences(t)
	if plan.Candidates != 1 {
		t.Fatalf("preview = %+v, want one candidate", plan)
	}

	// The encode produces a small temp, but every probe states no duration.
	h.svc.transcoder = transcode.New(transcode.Dependencies{
		LookPath: func(name string) (string, error) { return name, nil },
		Run: func(_ context.Context, name string, args ...string) ([]byte, error) {
			if name == "ffprobe" {
				return []byte(`{"streams":[{"codec_name":"opus","codec_type":"audio","channels":2,"bit_rate":"96000"}],"format":{"bit_rate":"96000"}}`), nil
			}
			return nil, os.WriteFile(args[len(args)-1], make([]byte, 4096), 0o644)
		},
	})

	rec, resp := h.applyReferences(t, map[string]any{
		"plan_id": plan.PlanID, "plan_hash": plan.PlanHash, "confirm": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("apply status = %d: %s", rec.Code, rec.Body.String())
	}
	if len(resp.Changed) != 1 || len(resp.Failed) != 0 {
		t.Fatalf("apply = %+v, want one changed row", resp)
	}
	got, _, err := h.st.VaultTrackByID(h.ctx, trackID)
	if err != nil {
		t.Fatalf("VaultTrackByID: %v", err)
	}
	if got.DurationMS != 10000 {
		t.Errorf("duration = %d ms, want the known 10000", got.DurationMS)
	}
	if !strings.EqualFold(got.Codec, "opus") {
		t.Errorf("codec = %q, want opus", got.Codec)
	}
}

// TestReferenceCompressApplyRefusesARowChangedSincePreview binds apply to the
// bytes the operator approved.
func TestReferenceCompressApplyRefusesARowChangedSincePreview(t *testing.T) {
	h := newLanguageTagHarness(t)
	path := filepath.Join(h.vaultDir, "changed.pl.mka")
	mkAudio(t, path, referenceFixtureSeconds, "-c:a", "pcm_s16le")
	trackID := h.recordReference(t, "changed.pl.mka", path, "pcm_s16le", 1, 705600, 10000)
	plan := h.previewReferences(t)
	if plan.Candidates != 1 {
		t.Fatalf("preview = %+v", plan)
	}
	mutated := []byte("rewritten by another process after the preview")
	if err := os.WriteFile(path, mutated, 0o644); err != nil {
		t.Fatalf("mutate file: %v", err)
	}

	rec, resp := h.applyReferences(t, map[string]any{
		"plan_id": plan.PlanID, "plan_hash": plan.PlanHash, "confirm": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("apply status = %d: %s", rec.Code, rec.Body.String())
	}
	if len(resp.Changed) != 0 || len(resp.Failed) != 0 || len(resp.Skipped) != 1 {
		t.Fatalf("apply = %+v", resp)
	}
	if resp.Skipped[0].TrackID != trackID || resp.Skipped[0].Reason != tagReasonPlanChanged {
		t.Fatalf("skipped = %+v, want plan_changed for %d", resp.Skipped[0], trackID)
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, mutated) {
		t.Errorf("apply rewrote a file whose plan was stale: %v", err)
	}
}
