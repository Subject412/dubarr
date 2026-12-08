package vaultapi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Subject412/dubarr/backend/internal/probe"
	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
	"github.com/Subject412/dubarr/backend/internal/vault"
	"github.com/Subject412/dubarr/backend/internal/vaultpath"
)

// The closed reason vocabulary of a language-tag preview row. A row that is not
// a candidate says why it stays put; the UI translates these and never parses
// prose.
const (
	tagReasonAlreadyTagged = "already_tagged"
	tagReasonUnmappable    = "unmappable_language"
	tagReasonMissingFile   = "missing_file"
	tagReasonNotRegular    = "not_regular_file"
	tagReasonLegacyPath    = "legacy_path"
	tagReasonPathOutside   = "path_outside_vault"
	tagReasonSetNotActive  = "set_not_active"
	tagReasonJobInFlight   = "job_in_flight"
	tagReasonFileChanged   = "file_changed"
	tagReasonProbeFailed   = "probe_failed"
	tagReasonNeedsOrganise = "needs_organise"
	// tagReasonPlanChanged means the track no longer matches the tuple the
	// operator approved: it was rewritten on disk, moved, blocked by a job, or
	// its set changed between preview and apply. The file is left untouched.
	tagReasonPlanChanged = "plan_changed"
)

// languageTagPlan is a previewed backfill. It is disposable like the organise
// plan: the database and the files are the record.
type languageTagPlan struct {
	// id keys the in-memory cache; hash is the tuple set the preview encoded,
	// which the apply request must echo. They are separate so a cache id never
	// doubles as the integrity check.
	id         string
	hash       string
	rows       []languageTagRow
	candidates []languageTagCandidate
	expires    time.Time
}

// languageTagCandidate is one track the preview would retag. The tuple is what
// apply re-proves; the current tag/title are part of the hash so a file tagged
// in between invalidates the plan.
type languageTagCandidate struct {
	TrackID         int64
	Path            string
	StoredPath      string
	SHA256          string
	LangISO2        string
	LangISO3        string
	DesiredLanguage string
	DesiredTitle    string
	CurrentLanguage string
	CurrentTitle    string
	Codec           string
	ChannelCount    int
	DurationMS      int64
	Wrap            bool
	// FillISO3 says completion writes the parsed ISO 639-2/B code into the
	// row's lang_iso3: it was empty, or unparseable and so repaired.
	FillISO3 bool
}

// languageTagRow is one preview/result row. Path is the vault-relative
// spelling; a legacy absolute row keeps the stored path.
type languageTagRow struct {
	TrackID         int64  `json:"track_id"`
	Path            string `json:"path"`
	Language        string `json:"language"`
	LanguageISO3    string `json:"language_iso3"`
	CurrentLanguage string `json:"current_language"`
	CurrentTitle    string `json:"current_title"`
	DesiredLanguage string `json:"desired_language"`
	DesiredTitle    string `json:"desired_title"`
	Wrap            bool   `json:"wrap"`
	Changed         bool   `json:"changed"`
	Skip            bool   `json:"skip"`
	Reason          string `json:"reason"`
	// Detail carries the per-file apply error; a preview row leaves it empty.
	Detail string `json:"detail,omitempty"`
}

type languageTagPreviewResponse struct {
	Rows       []languageTagRow `json:"rows"`
	Candidates int              `json:"candidates"`
	Skipped    int              `json:"skipped"`
	PlanID     string           `json:"plan_id,omitempty"`
	PlanHash   string           `json:"plan_hash,omitempty"`
	ExpiresAt  string           `json:"expires_at,omitempty"`
}

// languageTagApplyRequest carries the preview the operator approved: the cache
// id, the tuple hash the dialog was shown, and the explicit confirmation.
type languageTagApplyRequest struct {
	PlanID   string `json:"plan_id"`
	PlanHash string `json:"plan_hash"`
	Confirm  bool   `json:"confirm"`
}

type languageTagApplyResponse struct {
	Changed []languageTagRow `json:"changed"`
	Failed  []languageTagRow `json:"failed"`
	Skipped []languageTagRow `json:"skipped"`
}

// languageTagPlanCache holds previewed backfills for planTTL, in memory only.
type languageTagPlanCache struct {
	mu      sync.Mutex
	entries map[string]*languageTagPlan
}

func newLanguageTagPlanCache() *languageTagPlanCache {
	return &languageTagPlanCache{entries: make(map[string]*languageTagPlan)}
}

func (c *languageTagPlanCache) put(p *languageTagPlan) {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, entry := range c.entries {
		if now.After(entry.expires) {
			delete(c.entries, key)
		}
	}
	c.entries[p.id] = p
}

func (c *languageTagPlanCache) get(id string) (*languageTagPlan, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[id]
	if !ok {
		return nil, false
	}
	if time.Now().After(entry.expires) {
		delete(c.entries, id)
		return nil, false
	}
	return entry, true
}

func (c *languageTagPlanCache) drop(id string) {
	c.mu.Lock()
	delete(c.entries, id)
	c.mu.Unlock()
}

// handleLanguageTagsPreview lists every archived track with what the backfill
// would change and why a row is skipped. It writes nothing.
func (s *Service) handleLanguageTagsPreview(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.DB == nil {
		writeError(w, http.StatusServiceUnavailable, "vault store is not configured")
		return
	}
	if s.prober == nil {
		writeError(w, http.StatusServiceUnavailable, "the media prober is not configured")
		return
	}
	plan, ferr := s.buildLanguageTagPlan(r.Context())
	if ferr != nil {
		ferr.write(w)
		return
	}
	resp := languageTagPreviewResponse{
		Rows:       plan.rows,
		Candidates: len(plan.candidates),
		Skipped:    len(plan.rows) - len(plan.candidates),
	}
	if resp.Rows == nil {
		resp.Rows = []languageTagRow{}
	}
	if len(plan.candidates) > 0 {
		s.tagPlans.put(plan)
		resp.PlanID = plan.id
		resp.PlanHash = plan.hash
		resp.ExpiresAt = plan.expires.UTC().Format(time.RFC3339)
	}
	writeJSON(w, http.StatusOK, resp)
}

// handleLanguageTagsApply re-plans under the apply lock, refuses a stale plan,
// and rewrites each candidate's tags. One failed file does not stop the rest.
func (s *Service) handleLanguageTagsApply(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.DB == nil {
		writeError(w, http.StatusServiceUnavailable, "vault store is not configured")
		return
	}
	var req languageTagApplyRequest
	if err := decodeBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !req.Confirm {
		(&organiseFailure{
			status:  http.StatusBadRequest,
			code:    codeInvalidRequest,
			message: "confirm must be true: rewriting vault files is an explicit operator action",
		}).write(w)
		return
	}
	if strings.TrimSpace(req.PlanID) == "" || strings.TrimSpace(req.PlanHash) == "" {
		(&organiseFailure{
			status:  http.StatusBadRequest,
			code:    codeInvalidRequest,
			message: "plan_id and plan_hash are required: apply takes the preview the operator saw",
		}).write(w)
		return
	}
	if s.rewriter == nil || s.prober == nil {
		writeError(w, http.StatusServiceUnavailable, "vault rewrite dependencies are not configured")
		return
	}

	// One apply at a time, shared with the organiser: a rewrite and a rename
	// must never overlap.
	s.applyMu.Lock()
	defer s.applyMu.Unlock()

	cached, ok := s.tagPlans.get(req.PlanID)
	if !ok || cached.hash != req.PlanHash {
		writeStalePlan(w)
		return
	}
	fresh, ferr := s.buildLanguageTagPlan(r.Context())
	if ferr != nil {
		ferr.write(w)
		return
	}
	freshByTrack := make(map[int64]languageTagCandidate, len(fresh.candidates))
	for _, cand := range fresh.candidates {
		freshByTrack[cand.TrackID] = cand
	}

	resp := languageTagApplyResponse{
		Changed: make([]languageTagRow, 0, len(cached.candidates)),
		Failed:  make([]languageTagRow, 0),
		Skipped: make([]languageTagRow, 0),
	}
	for _, row := range cached.rows {
		if row.Skip {
			resp.Skipped = append(resp.Skipped, row)
		}
	}
	for _, cand := range cached.candidates {
		row := newLanguageTagRow(cand.TrackID, cand.StoredPath, cand.LangISO2, cand.LangISO3,
			cand.CurrentLanguage, cand.CurrentTitle, cand.DesiredLanguage, cand.DesiredTitle, cand.Wrap)
		// The tuple the operator approved must still describe the row: a changed
		// digest, a moved path, an active job or a non-active set makes apply
		// refuse this file (and only this file) rather than rewrite something
		// the preview never showed.
		if current, ok := freshByTrack[cand.TrackID]; !ok || !sameLanguageTagTuple(cand, current) {
			row.Changed = false
			row.Skip = true
			row.Reason = tagReasonPlanChanged
			resp.Skipped = append(resp.Skipped, row)
			continue
		}
		if _, err := s.rewriteLanguageTag(r.Context(), cand); err != nil {
			row.Reason = "failed"
			row.Detail = err.Error()
			resp.Failed = append(resp.Failed, row)
			continue
		}
		resp.Changed = append(resp.Changed, row)
	}
	// A run is spent whether it completed or not: the preview no longer
	// describes the vault.
	s.tagPlans.drop(req.PlanID)
	writeJSON(w, http.StatusOK, resp)
}

// sameLanguageTagTuple reports whether two candidates name the same work: the
// same bytes, path and desired/current tag pair. It is exactly the tuple the
// preview hash encodes.
func sameLanguageTagTuple(a, b languageTagCandidate) bool {
	return a.TrackID == b.TrackID &&
		a.SHA256 == b.SHA256 &&
		a.StoredPath == b.StoredPath &&
		a.DesiredLanguage == b.DesiredLanguage &&
		a.DesiredTitle == b.DesiredTitle &&
		a.CurrentLanguage == b.CurrentLanguage &&
		a.CurrentTitle == b.CurrentTitle &&
		a.FillISO3 == b.FillISO3
}

// newLanguageTagRow builds one API row.
func newLanguageTagRow(trackID int64, path, langISO2, langISO3, currentLang, currentTitle, desiredLang, desiredTitle string, wrap bool) languageTagRow {
	return languageTagRow{
		TrackID:         trackID,
		Path:            path,
		Language:        langISO2,
		LanguageISO3:    langISO3,
		CurrentLanguage: currentLang,
		CurrentTitle:    currentTitle,
		DesiredLanguage: desiredLang,
		DesiredTitle:    desiredTitle,
		Wrap:            wrap,
		Changed:         true,
	}
}

// buildLanguageTagPlan reads every archived track, probes each file read-only
// and returns the rows plus the candidates apply would rewrite. An empty
// candidate set has an empty hash, so a zero-candidate preview can never be
// applied.
func (s *Service) buildLanguageTagPlan(ctx context.Context) (*languageTagPlan, *organiseFailure) {
	// The same naming projection the Vault page reads decides whether a file is
	// at its canonical path; a row the organiser would move is never retagged in
	// place (its path is about to change).
	cfg := s.listingConfig(ctx)
	vaultDir := cfg.vaultDir
	if strings.TrimSpace(vaultDir) == "" {
		return nil, &organiseFailure{
			status:  http.StatusConflict,
			code:    codeVaultNotSetUp,
			message: fmt.Sprintf("%s.vault_dir is not configured", settings.KeyStoragePaths),
		}
	}
	rows, err := s.store.ListVaultTracksForMaintenance(ctx)
	if err != nil {
		return nil, internalFailure(err)
	}
	if len(rows) > PlanMaxFiles {
		return nil, &organiseFailure{
			status:  http.StatusConflict,
			code:    codePlanTooLarge,
			count:   len(rows),
			message: fmt.Sprintf("%d files is above the %d-file plan limit", len(rows), PlanMaxFiles),
		}
	}
	needsOrganise, ferr := s.needsOrganiseByTrack(ctx, cfg)
	if ferr != nil {
		return nil, ferr
	}

	// One batched read; only when a blocking job exists do we ask which rows it
	// names. A job analysing or muxing a track must never have its file swapped.
	ids := make([]int64, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	blocked := map[int64]bool{}
	counts, err := s.store.JobsInFlight(ctx, ids)
	if err != nil {
		return nil, internalFailure(err)
	}
	if counts.Blocking > 0 {
		for _, id := range ids {
			per, err := s.store.JobsInFlight(ctx, []int64{id})
			if err != nil {
				return nil, internalFailure(err)
			}
			if per.Blocking > 0 {
				blocked[id] = true
			}
		}
	}

	plan := &languageTagPlan{
		id:         newLanguageTagPlanID(),
		rows:       make([]languageTagRow, 0, len(rows)),
		candidates: make([]languageTagCandidate, 0, len(rows)),
		expires:    time.Now().Add(planTTL),
	}
	tuples := make([]string, 0, len(rows))
	for _, row := range rows {
		cand, out, ok := s.languageTagOutcome(ctx, vaultDir, row, blocked[row.ID], needsOrganise[row.ID])
		plan.rows = append(plan.rows, out)
		if !ok {
			continue
		}
		plan.candidates = append(plan.candidates, cand)
		tuples = append(tuples, fmt.Sprintf("%d|%s|%s|%s|%s|%s|%s|%t",
			cand.TrackID, cand.SHA256, cand.DesiredLanguage, cand.DesiredTitle,
			cand.CurrentLanguage, cand.CurrentTitle, cand.StoredPath, cand.FillISO3))
	}
	if len(plan.candidates) > 0 {
		sort.Strings(tuples)
		sum := sha256.Sum256([]byte(strings.Join(tuples, "\n")))
		plan.hash = "sha256:" + hex.EncodeToString(sum[:])
	}
	return plan, nil
}

// newLanguageTagPlanID is the opaque cache key for one preview. It never
// doubles as the integrity hash: the client echoes both back on apply.
func newLanguageTagPlanID() string {
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		// A failed random read is a process-level fault; the preview still works
		// with a time-derived key, and apply's hash check remains authoritative.
		return fmt.Sprintf("lt-%d", time.Now().UnixNano())
	}
	return "lt-" + hex.EncodeToString(raw[:])
}

// needsOrganiseByTrack mirrors the Vault listing's location decision for every
// archived track: the row is at its canonical path only when the same naming
// projection places it there. A row the projection cannot place (no arr target,
// outside the roots, an unusable name) is not "needs organise" for this action
// — only a row that has a canonical path and is not at it is skipped.
func (s *Service) needsOrganiseByTrack(ctx context.Context, cfg namingConfig) (map[int64]bool, *organiseFailure) {
	rows, err := s.store.VaultTrackPlanRows(ctx, "all", nil)
	if err != nil {
		return nil, internalFailure(err)
	}
	out := make(map[int64]bool, len(rows))
	for _, row := range rows {
		_, expected, failure, perr := projectRow(cfg, row)
		switch {
		case perr != nil:
			// The Vault page renders an unrenderable name as needs_organise.
			out[row.TrackID] = true
		case failure != vaultpath.FailureNone:
			out[row.TrackID] = false
		default:
			out[row.TrackID] = vaultpath.Locate(cfg.vaultDir, row.FilePath, expected, failure) ==
				vaultpath.LocationNeedsOrganise
		}
	}
	return out, nil
}

// languageTagOutcome decides one row, returning the candidate when it is work
// and the API row either way. Nothing here writes.
func (s *Service) languageTagOutcome(ctx context.Context, vaultDir string, row store.VaultMaintenanceTrack, jobInFlight, needsOrganise bool) (languageTagCandidate, languageTagRow, bool) {
	display := filepath.ToSlash(filepath.Clean(row.FilePath))
	lang, langOK := probe.ParseLanguage(row.LangISO2)
	desiredLang, desiredTitle := "", ""
	if langOK {
		desiredLang, desiredTitle = lang.ISO2B, lang.Name
	}
	skip := func(reason string) (languageTagCandidate, languageTagRow, bool) {
		out := newLanguageTagRow(row.ID, display, row.LangISO2, row.LangISO3,
			"", "", desiredLang, desiredTitle, false)
		out.Skip = true
		out.Changed = false
		out.Reason = reason
		return languageTagCandidate{}, out, false
	}

	if filepath.IsAbs(row.FilePath) {
		return skip(tagReasonLegacyPath)
	}
	source, contained := vaultpath.ResolveWithin(vaultDir, row.FilePath)
	if !contained {
		return skip(tagReasonPathOutside)
	}
	if needsOrganise {
		return skip(tagReasonNeedsOrganise)
	}
	if row.SetID > 0 && row.SetState != store.VaultSetActive {
		return skip(tagReasonSetNotActive)
	}
	if jobInFlight {
		return skip(tagReasonJobInFlight)
	}
	if !langOK {
		return skip(tagReasonUnmappable)
	}
	// One language, parsed once. A non-empty lang_iso3 must name the same
	// language as lang_iso2; the row then provides both the tag and the title,
	// so they cannot diverge. A divergent row is never guessed at. A garbage
	// lang_iso3 is treated as empty: the column is repaired with the code the
	// file actually receives.
	desiredTag := lang.ISO2B
	fillISO3 := strings.TrimSpace(row.LangISO3) == ""
	if stored := strings.TrimSpace(row.LangISO3); stored != "" {
		parsed, ok := probe.ParseLanguage(stored)
		switch {
		case !ok:
			fillISO3 = true
		case parsed.ISO2B != lang.ISO2B:
			return skip(tagReasonUnmappable)
		}
	}

	info, err := os.Stat(source)
	if errors.Is(err, os.ErrNotExist) {
		return skip(tagReasonMissingFile)
	}
	if err != nil {
		return skip(tagReasonProbeFailed)
	}
	if !info.Mode().IsRegular() {
		return skip(tagReasonNotRegular)
	}
	digest, err := hashFile(source)
	if err != nil {
		return skip(tagReasonProbeFailed)
	}
	if digest != row.SHA256 {
		return skip(tagReasonFileChanged)
	}
	media, err := s.prober.Probe(ctx, source)
	if err != nil || len(media.Tracks) == 0 {
		return skip(tagReasonProbeFailed)
	}
	track := media.Tracks[0]
	currentLang := track.LanguageISO2B
	if currentLang == "" {
		currentLang = track.Language
	}
	wrap := !strings.Contains(strings.ToLower(media.Format), "matroska")
	if strings.EqualFold(currentLang, desiredTag) && track.Title == lang.Name {
		out := newLanguageTagRow(row.ID, display, row.LangISO2, row.LangISO3,
			currentLang, track.Title, desiredTag, lang.Name, wrap)
		out.Skip = true
		out.Changed = false
		out.Reason = tagReasonAlreadyTagged
		return languageTagCandidate{}, out, false
	}
	out := newLanguageTagRow(row.ID, display, row.LangISO2, row.LangISO3,
		currentLang, track.Title, desiredTag, lang.Name, wrap)
	return languageTagCandidate{
		TrackID:         row.ID,
		Path:            source,
		StoredPath:      display,
		SHA256:          row.SHA256,
		LangISO2:        row.LangISO2,
		LangISO3:        row.LangISO3,
		DesiredLanguage: desiredTag,
		DesiredTitle:    lang.Name,
		CurrentLanguage: currentLang,
		CurrentTitle:    track.Title,
		Codec:           track.Codec,
		ChannelCount:    track.Channels,
		DurationMS:      row.DurationMS,
		Wrap:            wrap,
		FillISO3:        fillISO3,
	}, out, true
}

// rewriteLanguageTag writes the tag pair into a temp beside the destination,
// probes it and hands it to RewriteVerified. The vault file is only ever read;
// the destination changes by the atomic rename inside the writer.
func (s *Service) rewriteLanguageTag(ctx context.Context, cand languageTagCandidate) (string, error) {
	// Prove the bytes before reading them. The writer repeats this under its
	// lock; this read is what the tag is derived from.
	digest, err := hashFile(cand.Path)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", filepath.Base(cand.Path), err)
	}
	if digest != cand.SHA256 {
		return "", fmt.Errorf("%s changed since the preview", filepath.Base(cand.Path))
	}

	dir := filepath.Dir(cand.Path)
	tmp, err := os.CreateTemp(dir, ".dubarr-lang-*.tmp")
	if err != nil {
		return "", fmt.Errorf("create a temp beside %s: %w", filepath.Base(cand.Path), err)
	}
	tempPath := tmp.Name()
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tempPath)
		return "", fmt.Errorf("close %s: %w", tempPath, err)
	}
	// RewriteVerified renames the temp on success; every failure path leaves it
	// for this cleanup.
	defer os.Remove(tempPath) //nolint:errcheck // absent after a successful rename

	if err := s.runFFmpegTags(ctx, cand.Path, tempPath, cand.DesiredLanguage, cand.DesiredTitle); err != nil {
		return "", err
	}
	if err := s.verifyRewrittenTags(ctx, tempPath, cand); err != nil {
		return "", err
	}

	// The column is filled only when the row's stored code was empty or
	// unparseable. A complete row keeps lang_iso3 exactly as stored.
	var fill *string
	if cand.FillISO3 {
		tag := cand.DesiredLanguage
		fill = &tag
	}
	if _, err := s.rewriter.RewriteVerified(ctx, vault.RewriteRequest{
		TrackID:   cand.TrackID,
		TempPath:  tempPath,
		OldSHA256: cand.SHA256,
		Kind:      "language_metadata",
		LangISO3:  fill,
		Actor:     "operator",
		Reason:    fmt.Sprintf("write %s language tags", cand.DesiredLanguage),
	}); err != nil {
		return "", err
	}
	// The file is new bytes; a cached probe of the old one must not survive.
	s.prober.Invalidate(cand.Path)
	return fmt.Sprintf("%s → %s", cand.CurrentLanguage, cand.DesiredLanguage), nil
}

// runFFmpegTags remuxes the one audio stream into Matroska with the tag pair the
// archive path writes (U3's metadata shape). The same ffmpeg ingestion already
// requires; no mkvpropedit dependency.
func (s *Service) runFFmpegTags(ctx context.Context, source, output, language, title string) error {
	bin, err := exec.LookPath("ffmpeg")
	if err != nil {
		return fmt.Errorf("ffmpeg is not available: %w", err)
	}
	args := []string{"-nostdin", "-y", "-i", source, "-map", "0:a:0", "-c", "copy",
		"-metadata:s:a:0", "language=" + language}
	if strings.TrimSpace(title) != "" {
		args = append(args, "-metadata:s:a:0", "title="+title)
	}
	args = append(args, "-f", "matroska", output)
	run := s.runTool
	if run == nil {
		run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
			return exec.CommandContext(ctx, name, args...).CombinedOutput()
		}
	}
	if out, err := run(ctx, bin, args...); err != nil {
		return fmt.Errorf("ffmpeg rewrite tags: %w: %s", err, firstOutputLine(out))
	}
	return nil
}

// verifyRewrittenTags proves the temp carries the desired tags and the same
// audio identity before it may replace the archive.
func (s *Service) verifyRewrittenTags(ctx context.Context, path string, cand languageTagCandidate) error {
	info, err := s.prober.Probe(ctx, path)
	if err != nil || len(info.Tracks) == 0 {
		return fmt.Errorf("probe the rewritten file: %v", err)
	}
	track := info.Tracks[0]
	gotLang := track.LanguageISO2B
	if gotLang == "" {
		gotLang = track.Language
	}
	if !strings.EqualFold(gotLang, cand.DesiredLanguage) {
		return fmt.Errorf("rewritten language = %q, want %q", gotLang, cand.DesiredLanguage)
	}
	if cand.DesiredTitle != "" && track.Title != cand.DesiredTitle {
		return fmt.Errorf("rewritten title = %q, want %q", track.Title, cand.DesiredTitle)
	}
	if !strings.EqualFold(track.Codec, cand.Codec) {
		return fmt.Errorf("rewritten codec = %q, want %q", track.Codec, cand.Codec)
	}
	if cand.ChannelCount > 0 && track.Channels != cand.ChannelCount {
		return fmt.Errorf("rewritten channels = %d, want %d", track.Channels, cand.ChannelCount)
	}
	if cand.DurationMS > 0 && info.DurationMS > 0 {
		tolerance := cand.DurationMS / 50
		if tolerance < 1000 {
			tolerance = 1000
		}
		diff := info.DurationMS - cand.DurationMS
		if diff < 0 {
			diff = -diff
		}
		if diff > tolerance {
			return fmt.Errorf("rewritten duration = %d ms, want %d ms", info.DurationMS, cand.DurationMS)
		}
	}
	return nil
}

// hashFile is the read-only SHA-256 of one file.
func hashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func firstOutputLine(out []byte) string {
	line := strings.TrimSpace(string(out))
	if i := strings.IndexByte(line, '\n'); i >= 0 {
		line = line[:i]
	}
	return line
}
