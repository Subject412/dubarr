package vaultapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Subject412/dubarr/backend/internal/probe"
	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
	"github.com/Subject412/dubarr/backend/internal/vault"
)

// languageTagHarness is one vault API service over a temporary database and
// vault, with a real writer and prober. Real-media tests skip when ffmpeg or
// ffprobe is unavailable.
type languageTagHarness struct {
	t        *testing.T
	ctx      context.Context
	st       *store.Store
	svc      *Service
	mux      *http.ServeMux
	vaultDir string
	mediaID  int64
}

func newLanguageTagHarness(t *testing.T) *languageTagHarness {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()

	ss := settings.New(st.DB)
	if err := ss.Seed(ctx, dir); err != nil {
		t.Fatalf("settings.Seed: %v", err)
	}
	vaultDir := filepath.Join(dir, "vault")
	workDir := filepath.Join(dir, "work")
	for _, d := range []string{vaultDir, workDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	raw, err := json.Marshal(settings.StoragePaths{VaultDir: vaultDir, WorkDir: workDir})
	if err != nil {
		t.Fatalf("marshal storage.paths: %v", err)
	}
	if err := ss.Set(ctx, settings.KeyStoragePaths, raw); err != nil {
		t.Fatalf("set storage.paths: %v", err)
	}
	writer, err := vault.New(vault.Dependencies{Store: st, Settings: ss, DataDir: dir})
	if err != nil {
		t.Fatalf("vault.New: %v", err)
	}

	h := &languageTagHarness{t: t, ctx: ctx, st: st, vaultDir: vaultDir}
	h.mediaID, err = st.EnsureVaultMedia(ctx, store.VaultMediaRecord{
		MediaType: "movie", Title: "Movie", Year: 2020, TMDBID: 4242,
	})
	if err != nil {
		t.Fatalf("EnsureVaultMedia: %v", err)
	}
	h.mux = http.NewServeMux()
	h.svc = RegisterRoutes(h.mux, Dependencies{
		DB:           st.DB,
		RequireAdmin: func(next http.Handler) http.Handler { return next },
		Rewriter:     writer,
		Prober:       probe.New(probe.Dependencies{}),
	})
	return h
}

// writeArchive writes one real audio file into the vault and records the row.
func (h *languageTagHarness) writeArchive(t *testing.T, name, lang, title string) (int64, string) {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg is not available")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe is not available")
	}
	path := filepath.Join(h.vaultDir, name)
	args := []string{"-nostdin", "-y", "-f", "lavfi", "-i", "sine=frequency=440:duration=1",
		"-c:a", "pcm_s16le"}
	if lang != "" {
		args = append(args, "-metadata:s:a:0", "language="+lang)
	}
	if title != "" {
		args = append(args, "-metadata:s:a:0", "title="+title)
	}
	args = append(args, "-f", "matroska", path)
	if out, err := exec.Command("ffmpeg", args...).CombinedOutput(); err != nil {
		t.Fatalf("build fixture: %v: %s", err, firstOutputLine(out))
	}
	digest, err := hashFile(path)
	if err != nil {
		t.Fatalf("hash fixture: %v", err)
	}
	return h.record(t, filepath.ToSlash(name), digest, "pl"), path
}

// record inserts the audio_tracks row for a file (no set: the legacy shape).
func (h *languageTagHarness) record(t *testing.T, storedPath, digest, langISO2 string) int64 {
	t.Helper()
	id, err := h.st.RecordVaultTrack(h.ctx, store.VaultTrackRecord{
		VaultMediaID: h.mediaID,
		GroupUUID:    "group",
		LangISO2:     langISO2,
		Variant:      "standard",
		FilePath:     storedPath,
		SHA256:       digest,
		Codec:        "pcm_s16le",
		Channels:     "1.0",
		ChannelCount: 1,
		SampleRate:   44100,
		DurationMS:   1000,
	})
	if err != nil {
		t.Fatalf("RecordVaultTrack: %v", err)
	}
	return id
}

func (h *languageTagHarness) post(t *testing.T, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.mux.ServeHTTP(rec, req)
	return rec
}

func (h *languageTagHarness) preview(t *testing.T) languageTagPreviewResponse {
	t.Helper()
	rec := h.post(t, "/api/vault/language-tags/preview", map[string]any{})
	if rec.Code != http.StatusOK {
		t.Fatalf("preview status = %d: %s", rec.Code, rec.Body.String())
	}
	var resp languageTagPreviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode preview: %v", err)
	}
	return resp
}

func TestLanguageTagsPreviewWritesNothingAndPlansTheBackfill(t *testing.T) {
	h := newLanguageTagHarness(t)
	trackID, path := h.writeArchive(t, "Movie (2020).pl.mka", "", "")
	before, err := hashFile(path)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}

	resp := h.preview(t)
	if resp.Candidates != 1 || len(resp.Rows) != 1 || resp.PlanID == "" || resp.ExpiresAt == "" {
		t.Fatalf("preview = %+v, want one candidate with a plan", resp)
	}
	row := resp.Rows[0]
	if row.TrackID != trackID || row.DesiredLanguage != "pol" || row.DesiredTitle != "Polish" ||
		row.Skip || !row.Changed || row.LanguageISO3 != "" {
		t.Fatalf("row = %+v", row)
	}
	after, err := hashFile(path)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	if before != after {
		t.Error("the preview changed the vault file")
	}
}

func TestLanguageTagsPreviewSkipsAlreadyTaggedZeroCandidates(t *testing.T) {
	h := newLanguageTagHarness(t)
	h.writeArchive(t, "Movie (2020).pl.mka", "pol", "Polish")

	resp := h.preview(t)
	if resp.Candidates != 0 || resp.PlanID != "" {
		t.Fatalf("preview = %+v, want no plan for zero candidates", resp)
	}
	if len(resp.Rows) != 1 || !resp.Rows[0].Skip || resp.Rows[0].Reason != tagReasonAlreadyTagged {
		t.Fatalf("rows = %+v, want one already_tagged skip", resp.Rows)
	}
}

func TestLanguageTagsPreviewSkipsUnmappableAndLegacyPath(t *testing.T) {
	h := newLanguageTagHarness(t)
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg is not available")
	}
	// An unmappable DB language: the row is listed but never rewritten.
	path := filepath.Join(h.vaultDir, "Movie (2020).zz.mka")
	writeSine(t, path)
	digest, err := hashFile(path)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	h.record(t, "Movie (2020).zz.mka", digest, "zz")
	// A legacy absolute row is skipped before the filesystem is read.
	h.record(t, "/legacy/Movie (2020).pl.mka", "sha-legacy", "pl")

	resp := h.preview(t)
	if resp.Candidates != 0 || resp.PlanID != "" {
		t.Fatalf("preview = %+v, want no candidates", resp)
	}
	reasons := map[int64]string{}
	for _, row := range resp.Rows {
		reasons[row.TrackID] = row.Reason
	}
	if len(reasons) != 2 {
		t.Fatalf("rows = %+v", resp.Rows)
	}
	for id, reason := range reasons {
		if reason != tagReasonUnmappable && reason != tagReasonLegacyPath {
			t.Errorf("track %d reason = %q", id, reason)
		}
	}
}

func TestLanguageTagsPreviewSkipsJobInFlight(t *testing.T) {
	h := newLanguageTagHarness(t)
	trackID, _ := h.writeArchive(t, "Movie (2020).pl.mka", "", "")
	if _, err := h.st.DB.Exec(`INSERT INTO sync_mux_jobs
		(target_track_id, target_video_path, target_lang_iso2, status)
		VALUES (?, '/tmp/x.mkv', 'pl', 'analyzing')`, trackID); err != nil {
		t.Fatalf("insert sync job: %v", err)
	}
	resp := h.preview(t)
	if resp.Candidates != 0 || len(resp.Rows) != 1 || resp.Rows[0].Reason != tagReasonJobInFlight {
		t.Fatalf("preview = %+v, want one job_in_flight skip", resp)
	}
}

func TestLanguageTagsApplyRequiresConfirmAndALivePlan(t *testing.T) {
	h := newLanguageTagHarness(t)
	h.writeArchive(t, "Movie (2020).pl.mka", "", "")
	plan := h.preview(t)
	if plan.PlanID == "" {
		t.Fatal("preview produced no plan")
	}

	rec := h.post(t, "/api/vault/language-tags/apply", map[string]any{"plan_id": plan.PlanID})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("no-confirm status = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	rec = h.post(t, "/api/vault/language-tags/apply", map[string]any{"plan_id": "sha256:stale", "plan_hash": "sha256:stale", "confirm": true})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), codeStalePlan) {
		t.Fatalf("stale status = %d: %s", rec.Code, rec.Body.String())
	}
}

func TestLanguageTagsApplyRetagsAndAudits(t *testing.T) {
	h := newLanguageTagHarness(t)
	trackID, path := h.writeArchive(t, "Movie (2020).pl.mka", "", "")
	oldBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read old: %v", err)
	}
	plan := h.preview(t)
	if plan.PlanID == "" {
		t.Fatal("preview produced no plan")
	}

	rec := h.post(t, "/api/vault/language-tags/apply", map[string]any{"plan_id": plan.PlanID, "plan_hash": plan.PlanHash, "confirm": true})
	if rec.Code != http.StatusOK {
		t.Fatalf("apply status = %d: %s", rec.Code, rec.Body.String())
	}
	var resp languageTagApplyResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode apply: %v", err)
	}
	if len(resp.Changed) != 1 || len(resp.Failed) != 0 {
		t.Fatalf("apply = %+v", resp)
	}

	info, err := probe.New(probe.Dependencies{}).Probe(h.ctx, path)
	if err != nil || len(info.Tracks) == 0 {
		t.Fatalf("probe rewritten file: %v", err)
	}
	if info.Tracks[0].LanguageISO2B != "pol" || info.Tracks[0].Title != "Polish" {
		t.Fatalf("rewritten tags = %q/%q, want pol/Polish", info.Tracks[0].LanguageISO2B, info.Tracks[0].Title)
	}

	got, found, err := h.st.VaultTrackByID(h.ctx, trackID)
	if err != nil || !found {
		t.Fatalf("VaultTrackByID = (found=%v, err=%v)", found, err)
	}
	digest, err := hashFile(path)
	if err != nil {
		t.Fatalf("hash rewritten: %v", err)
	}
	if got.SHA256 != digest || got.LangISO3 != "pol" {
		t.Fatalf("track = sha %q iso3 %q, want %q/pol", got.SHA256, got.LangISO3, digest)
	}

	var status, detail, trashPath string
	if err := h.st.DB.QueryRow(`SELECT status, COALESCE(detail, ''), trash_path
		FROM vault_replacements WHERE track_id = ?`, trackID).Scan(&status, &detail, &trashPath); err != nil {
		t.Fatalf("read audit: %v", err)
	}
	if status != "completed" || !strings.Contains(detail, `"kind":"language_metadata"`) {
		t.Fatalf("audit = %s %q", status, detail)
	}
	trash, err := os.ReadFile(filepath.Join(h.vaultDir, filepath.FromSlash(trashPath)))
	if err != nil {
		t.Fatalf("read trash: %v", err)
	}
	if !bytes.Equal(trash, oldBytes) {
		t.Error("trash does not hold the original bytes")
	}

	// Re-running previews zero candidates: the row is tagged and the digest moved.
	if again := h.preview(t); again.Candidates != 0 || again.PlanID != "" {
		t.Fatalf("second preview = %+v, want zero candidates", again)
	}
}

func TestLanguageTagsApplyContinuesAfterOneFailure(t *testing.T) {
	h := newLanguageTagHarness(t)
	h.writeArchive(t, "A (2020).pl.mka", "", "")
	h.writeArchive(t, "B (2020).pl.mka", "", "")
	plan := h.preview(t)
	if plan.Candidates != 2 {
		t.Fatalf("candidates = %d, want 2", plan.Candidates)
	}

	var calls atomic.Int64
	h.svc.runTool = func(_ context.Context, _ string, _ ...string) ([]byte, error) {
		if calls.Add(1) == 1 {
			return nil, os.ErrInvalid
		}
		return nil, nil
	}
	// The first call's fake success writes nothing, so the follow-up probe
	// fails; the second call fails at the tool. Either way each row is reported
	// and the loop reaches both.
	rec := h.post(t, "/api/vault/language-tags/apply", map[string]any{"plan_id": plan.PlanID, "plan_hash": plan.PlanHash, "confirm": true})
	if rec.Code != http.StatusOK {
		t.Fatalf("apply status = %d: %s", rec.Code, rec.Body.String())
	}
	var resp languageTagApplyResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode apply: %v", err)
	}
	if len(resp.Failed) != 2 || len(resp.Changed) != 0 {
		t.Fatalf("apply = changed %d failed %d, want 0/2", len(resp.Changed), len(resp.Failed))
	}
	if calls.Load() != 2 {
		t.Fatalf("tool calls = %d, want one per file", calls.Load())
	}
}

func writeSine(t *testing.T, path string) {
	t.Helper()
	args := []string{"-nostdin", "-y", "-f", "lavfi", "-i", "sine=frequency=440:duration=1",
		"-c:a", "pcm_s16le", "-f", "matroska", path}
	if out, err := exec.Command("ffmpeg", args...).CombinedOutput(); err != nil {
		t.Fatalf("build fixture: %v: %s", err, firstOutputLine(out))
	}
}

// seedMovieTarget records the arr mirror row the vault naming projection reads,
// plus a movie library root. Without it every row projects no_arr_target and
// there is no canonical path to compare against.
func (h *languageTagHarness) seedMovieTarget(t *testing.T) {
	t.Helper()
	root := t.TempDir()
	seedLibraryRoot(t, h.st, "movie", root)
	var instanceID int64
	if err := h.st.DB.QueryRow(`SELECT id FROM arr_instances WHERE type = 'radarr' ORDER BY id LIMIT 1`).
		Scan(&instanceID); err != nil {
		t.Fatalf("read fixture arr instance: %v", err)
	}
	folder := filepath.Join(root, "Movie (2020)")
	if _, err := h.st.DB.Exec(`INSERT INTO arr_library_cache
		(arr_instance_id, media_type, external_item_id, tmdb_id, title, year,
		 media_folder_path, target_file_path, eligibility_status, last_seen_at)
		VALUES (?, 'movie', 9001, 4242, 'Movie', 2020, ?, ?, 'eligible', CURRENT_TIMESTAMP)`,
		instanceID, folder, filepath.Join(folder, "Movie (2020).mkv")); err != nil {
		t.Fatalf("insert arr target: %v", err)
	}
}

// setNaming writes the vault.naming section through the settings validator, so
// a test pattern is exactly one an operator could have saved.
func (h *languageTagHarness) setNaming(movie, episode string) {
	h.t.Helper()
	body, err := json.Marshal(settings.VaultNaming{
		MovieTemplate:   movie,
		EpisodeTemplate: episode,
	})
	if err != nil {
		h.t.Fatalf("marshal vault.naming: %v", err)
	}
	if err := settings.New(h.st.DB).Set(h.ctx, settings.KeyVaultNaming, body); err != nil {
		h.t.Fatalf("set vault.naming: %v", err)
	}
}

// vaultLocations returns each listed track's projected path and location state.
func (h *languageTagHarness) vaultLocations(t *testing.T) map[int64]struct{ Expected, State string } {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/vault", nil)
	rec := httptest.NewRecorder()
	h.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("vault listing status = %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Items []struct {
			ID            int64  `json:"id"`
			ExpectedPath  string `json:"expected_path"`
			LocationState string `json:"location_state"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode vault listing: %v", err)
	}
	out := make(map[int64]struct{ Expected, State string }, len(resp.Items))
	for _, item := range resp.Items {
		out[item.ID] = struct{ Expected, State string }{item.ExpectedPath, item.LocationState}
	}
	return out
}

// moveTrack moves a fixture file and rewrites the row's path and digest.
func (h *languageTagHarness) moveTrack(t *testing.T, id int64, from, to string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(to), err)
	}
	if err := os.Rename(from, to); err != nil {
		t.Fatalf("move %s: %v", from, err)
	}
	digest, err := hashFile(to)
	if err != nil {
		t.Fatalf("hash %s: %v", to, err)
	}
	if _, err := h.st.DB.Exec(`UPDATE audio_tracks SET file_path = ?, sha256 = ? WHERE id = ?`,
		filepath.ToSlash(strings.TrimPrefix(to, h.vaultDir+string(filepath.Separator))), digest, id); err != nil {
		t.Fatalf("update track %d path: %v", id, err)
	}
}

// TestLanguageTagsPreviewSkipsRowsThatNeedOrganising pins the projection rule:
// a row that is not at its canonical vault path is skipped, while an identical
// row at the canonical path is still a candidate.
func TestLanguageTagsPreviewSkipsRowsThatNeedOrganising(t *testing.T) {
	h := newLanguageTagHarness(t)
	h.seedMovieTarget(t)
	canonicalID, canonicalFile := h.writeArchive(t, "a.pl.mka", "", "")
	movedID, movedFile := h.writeArchive(t, "b.pl.mka", "", "")

	location, ok := h.vaultLocations(t)[canonicalID]
	if !ok || location.Expected == "" {
		t.Fatalf("vault listing has no projected path for track %d", canonicalID)
	}
	canonicalPath := filepath.Join(h.vaultDir, filepath.FromSlash(location.Expected))
	h.moveTrack(t, canonicalID, canonicalFile, canonicalPath)
	h.moveTrack(t, movedID, movedFile, filepath.Join(h.vaultDir, "elsewhere", "b.pl.mka"))

	states := h.vaultLocations(t)
	if got := states[canonicalID].State; got != "in_place" {
		t.Fatalf("canonical row state = %q, want in_place", got)
	}
	if got := states[movedID].State; got != "needs_organise" {
		t.Fatalf("moved row state = %q, want needs_organise", got)
	}

	plan := h.preview(t)
	if plan.Candidates != 1 || len(plan.Rows) != 2 {
		t.Fatalf("preview = %d candidates / %d rows, want 1/2: %+v", plan.Candidates, len(plan.Rows), plan)
	}
	var sawCandidate, sawSkip bool
	for _, row := range plan.Rows {
		switch row.TrackID {
		case canonicalID:
			sawCandidate = !row.Skip && row.Reason == ""
		case movedID:
			sawSkip = row.Skip && row.Reason == tagReasonNeedsOrganise
			if _, err := os.Stat(filepath.Join(h.vaultDir, "elsewhere", "b.pl.mka")); err != nil {
				t.Errorf("a skipped row's file was touched: %v", err)
			}
		}
	}
	if !sawCandidate || !sawSkip {
		t.Fatalf("rows = %+v, want one candidate and one needs_organise skip", plan.Rows)
	}

	// Apply must never reach the row: the plan carries only the canonical file.
	rec := h.post(t, "/api/vault/language-tags/apply", map[string]any{"plan_id": plan.PlanID, "plan_hash": plan.PlanHash, "confirm": true})
	if rec.Code != http.StatusOK {
		t.Fatalf("apply status = %d: %s", rec.Code, rec.Body.String())
	}
	var resp languageTagApplyResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode apply: %v", err)
	}
	if len(resp.Changed) != 1 || resp.Changed[0].TrackID != canonicalID {
		t.Fatalf("apply changed = %+v, want only track %d", resp.Changed, canonicalID)
	}
	var audits int
	if err := h.st.DB.QueryRow(`SELECT count(*) FROM vault_replacements WHERE track_id = ?`, movedID).
		Scan(&audits); err != nil {
		t.Fatalf("count audits: %v", err)
	}
	if audits != 0 {
		t.Errorf("vault_replacements rows for the skipped track = %d, want 0", audits)
	}
}

// TestLanguageTagsApplyRefusesARowChangedSincePreview binds apply to the plan
// the operator approved: a file rewritten after the preview is skipped with
// plan_changed, and neither the file nor the row is touched.
func TestLanguageTagsApplyRefusesARowChangedSincePreview(t *testing.T) {
	h := newLanguageTagHarness(t)
	trackID, path := h.writeArchive(t, "Movie (2020).pl.mka", "", "")
	before, found, err := h.st.VaultTrackByID(h.ctx, trackID)
	if err != nil || !found {
		t.Fatalf("VaultTrackByID = (found=%v, err=%v)", found, err)
	}

	plan := h.preview(t)
	if plan.PlanID == "" || plan.PlanHash == "" || plan.Candidates != 1 {
		t.Fatalf("preview = %+v, want one candidate with an id and a hash", plan)
	}

	// Something rewrote the file behind the preview: the row's digest no longer
	// describes the bytes on disk.
	mutated := []byte("rewritten by another process after the preview")
	if err := os.WriteFile(path, mutated, 0o644); err != nil {
		t.Fatalf("mutate file: %v", err)
	}

	rec := h.post(t, "/api/vault/language-tags/apply", map[string]any{
		"plan_id": plan.PlanID, "plan_hash": plan.PlanHash, "confirm": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("apply status = %d: %s", rec.Code, rec.Body.String())
	}
	var resp languageTagApplyResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode apply: %v", err)
	}
	if len(resp.Changed) != 0 || len(resp.Failed) != 0 {
		t.Fatalf("apply = changed %d failed %d, want none", len(resp.Changed), len(resp.Failed))
	}
	var skipped *languageTagRow
	for i := range resp.Skipped {
		if resp.Skipped[i].TrackID == trackID {
			skipped = &resp.Skipped[i]
		}
	}
	if skipped == nil || skipped.Reason != tagReasonPlanChanged || !skipped.Skip {
		t.Fatalf("skipped = %+v, want track %d with plan_changed", resp.Skipped, trackID)
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read file: %v", err)
	}
	if !bytes.Equal(got, mutated) {
		t.Error("apply rewrote a file whose plan was stale")
	}
	after, found, err := h.st.VaultTrackByID(h.ctx, trackID)
	if err != nil || !found {
		t.Fatalf("VaultTrackByID = (found=%v, err=%v)", found, err)
	}
	if after.SHA256 != before.SHA256 || after.LangISO3 != before.LangISO3 {
		t.Errorf("row changed despite plan_changed: before %+v, after %+v", before, after)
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

// TestLanguageTagsResolvesLangISO3Once covers the row's two language columns:
// a divergent lang_iso3 skips the row (no guess), and a garbage one is treated
// as empty so the column is repaired with the code the file receives.
func TestLanguageTagsResolvesLangISO3Once(t *testing.T) {
	h := newLanguageTagHarness(t)
	divergentID, _ := h.writeArchive(t, "divergent.pl.mka", "", "")
	garbageID, garbagePath := h.writeArchive(t, "garbage.pl.mka", "", "")
	if _, err := h.st.DB.Exec(`UPDATE audio_tracks SET lang_iso3 = 'eng' WHERE id = ?`, divergentID); err != nil {
		t.Fatalf("set divergent iso3: %v", err)
	}
	if _, err := h.st.DB.Exec(`UPDATE audio_tracks SET lang_iso3 = 'not-a-language' WHERE id = ?`, garbageID); err != nil {
		t.Fatalf("set garbage iso3: %v", err)
	}

	plan := h.preview(t)
	if plan.Candidates != 1 || plan.PlanID == "" {
		t.Fatalf("preview = %d candidates, want only the repairable row: %+v", plan.Candidates, plan.Rows)
	}
	for _, row := range plan.Rows {
		if row.TrackID == divergentID && (!row.Skip || row.Reason != tagReasonUnmappable) {
			t.Fatalf("divergent row = %+v, want unmappable_language", row)
		}
	}

	rec := h.post(t, "/api/vault/language-tags/apply", map[string]any{
		"plan_id": plan.PlanID, "plan_hash": plan.PlanHash, "confirm": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("apply status = %d: %s", rec.Code, rec.Body.String())
	}
	var resp languageTagApplyResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode apply: %v", err)
	}
	if len(resp.Changed) != 1 || resp.Changed[0].TrackID != garbageID {
		t.Fatalf("changed = %+v, want only the garbage row", resp.Changed)
	}
	got, _, err := h.st.VaultTrackByID(h.ctx, garbageID)
	if err != nil {
		t.Fatalf("VaultTrackByID: %v", err)
	}
	if got.LangISO3 != "pol" {
		t.Errorf("repaired lang_iso3 = %q, want pol", got.LangISO3)
	}
	if _, err := os.Stat(garbagePath); err != nil {
		t.Errorf("rewritten file missing: %v", err)
	}
	if diverged, _, _ := h.st.VaultTrackByID(h.ctx, divergentID); diverged.LangISO3 != "eng" {
		t.Errorf("divergent row's lang_iso3 = %q, want it untouched", diverged.LangISO3)
	}
}

// TestLanguageTagsSkipsRowsInANonActiveSet pins the set guard: a member of a
// superseded set is skipped, never planned, and apply writes no audit row.
func TestLanguageTagsSkipsRowsInANonActiveSet(t *testing.T) {
	h := newLanguageTagHarness(t)
	path := filepath.Join(h.vaultDir, "superseded.pl.mka")
	writeSine(t, path)
	digest, err := hashFile(path)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	set, err := h.st.CreateVaultSet(h.ctx, store.VaultSetCreate{
		GroupUUID: "superseded-group", VaultMediaID: h.mediaID,
	})
	if err != nil {
		t.Fatalf("CreateVaultSet: %v", err)
	}
	// A drained set can be retired; a member recorded afterwards carries the
	// terminal state into the preview (the legacy/stranded shape the guard is for).
	if _, err := h.st.TransitionVaultSet(h.ctx, set.ID, store.VaultSetSuperseded); err != nil {
		t.Fatalf("TransitionVaultSet: %v", err)
	}
	trackID, err := h.st.RecordVaultTrack(h.ctx, store.VaultTrackRecord{
		VaultMediaID: h.mediaID,
		GroupUUID:    "superseded-group",
		LangISO2:     "pl",
		Variant:      "standard",
		FilePath:     "superseded.pl.mka",
		SHA256:       digest,
		Codec:        "pcm_s16le",
		Channels:     "1.0",
		ChannelCount: 1,
		DurationMS:   1000,
		SetID:        set.ID,
	})
	if err != nil {
		t.Fatalf("RecordVaultTrack: %v", err)
	}
	plan := h.preview(t)
	if plan.Candidates != 0 || plan.PlanID != "" {
		t.Fatalf("preview = %+v, want no candidates", plan)
	}
	if len(plan.Rows) != 1 || !plan.Rows[0].Skip || plan.Rows[0].Reason != tagReasonSetNotActive {
		t.Fatalf("rows = %+v, want one set_not_active skip", plan.Rows)
	}

	rec := h.post(t, "/api/vault/language-tags/apply", map[string]any{
		"plan_id": "lt-none", "plan_hash": "sha256:none", "confirm": true,
	})
	if rec.Code != http.StatusConflict {
		t.Fatalf("apply status = %d, want 409 stale plan: %s", rec.Code, rec.Body.String())
	}
	var audits int
	if err := h.st.DB.QueryRow(`SELECT count(*) FROM vault_replacements WHERE track_id = ?`, trackID).
		Scan(&audits); err != nil {
		t.Fatalf("count audits: %v", err)
	}
	if audits != 0 {
		t.Errorf("vault_replacements rows = %d, want 0", audits)
	}
}
