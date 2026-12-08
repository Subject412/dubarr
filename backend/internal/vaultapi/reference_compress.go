package vaultapi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Subject412/dubarr/backend/internal/probe"
	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
	"github.com/Subject412/dubarr/backend/internal/transcode"
	"github.com/Subject412/dubarr/backend/internal/vault"
	"github.com/Subject412/dubarr/backend/internal/vaultpath"
)

// compressReasonNoSaving is the one apply-time skip this action adds to the
// shared file-state vocabulary: the encode was produced but did not clear the
// same saving floor the preview estimated (ADR-0031). The temp is discarded and
// the reference keeps its current bytes.
const compressReasonNoSaving = "no_saving"

// The reference-compression preview reuses the language backfill's file-state
// vocabulary (tagReasonMissingFile and friends): "missing file", "job in
// flight" and "set not active" mean the same thing on both rewritten previews,
// so a second spelling would only let the UI drift. The estimate's own codes
// (already_opus, unknown_duration, unknown_size, would_grow, saving_too_small)
// come from [transcode.ReferenceCompressionVerdict]; no policy is re-declared
// here.

// referenceCompressPlan is a previewed compression run. Like the tag backfill
// and the organise plan it is disposable: the database and the files are the
// record.
type referenceCompressPlan struct {
	// id keys the cache; hash is the tuple set the preview encoded, which apply
	// must echo. They stay separate so a cache id never doubles as the
	// integrity check.
	id         string
	hash       string
	rows       []referenceCompressRow
	candidates []referenceCompressCandidate
	expires    time.Time
	// cfg is the projection the plan was built from. Apply recomputes the
	// post-compression name with it so the rename matches the Vault listing.
	cfg namingConfig
}

// referenceCompressCandidate is one reference track the preview would encode.
// The tuple apply re-proves is the row's bytes and the numbers the estimate was
// drawn from; the completion metadata travels with it so apply writes the row
// the fresh preview described.
type referenceCompressCandidate struct {
	TrackID        int64
	Path           string
	StoredPath     string
	SHA256         string
	SizeBytes      int64
	Codec          string
	BitrateBPS     int
	ChannelCount   int
	DurationMS     int64
	Estimate       transcode.CompressionEstimate
	LangISO2       string
	LangISO3       string
	Title          string
	SourceFPS      float64
	SourceRelease  string
	Notes          string
	ImportQueueID  int64
	SourceCodec    string
	SourceChannels int
	// ExpectedAfter is the canonical vault-relative name the track will have
	// once its codec-derived tokens render as Opus stereo. Empty when the
	// template has no such token, the projection fails, or the folder changes.
	// It is what the pre-encode collision check and the post-publish rename
	// agree on.
	ExpectedAfter string
}

// referenceCompressRow is one preview/result row. Path is the vault-relative
// spelling; a legacy absolute row keeps the stored path.
type referenceCompressRow struct {
	TrackID        int64   `json:"track_id"`
	Path           string  `json:"path"`
	Codec          string  `json:"codec"`
	BitrateBPS     int     `json:"bitrate_bps"`
	ChannelCount   int     `json:"channel_count"`
	ChannelChange  string  `json:"channel_change"`
	DurationMS     int64   `json:"duration_ms"`
	SizeBytes      int64   `json:"size_bytes"`
	EstimatedBytes int64   `json:"estimated_bytes"`
	SavingBytes    int64   `json:"saving_bytes"`
	SavingPct      float64 `json:"saving_pct"`
	Changed        bool    `json:"changed"`
	Skip           bool    `json:"skip"`
	// Reason is the closed machine vocabulary; Message is the human sentence
	// behind it (numbers included) and is empty for a candidate.
	Reason  string `json:"reason"`
	Message string `json:"message"`
	// Detail carries the per-file apply error; a preview row leaves it empty.
	Detail string `json:"detail,omitempty"`
}

type referenceCompressPreviewResponse struct {
	Rows       []referenceCompressRow `json:"rows"`
	Candidates int                    `json:"candidates"`
	Skipped    int                    `json:"skipped"`
	PlanID     string                 `json:"plan_id,omitempty"`
	PlanHash   string                 `json:"plan_hash,omitempty"`
	ExpiresAt  string                 `json:"expires_at,omitempty"`
}

// referenceCompressApplyRequest is the preview the operator approved: the cache
// id, the tuple hash the dialog was shown, and the explicit confirmation.
type referenceCompressApplyRequest struct {
	PlanID   string `json:"plan_id"`
	PlanHash string `json:"plan_hash"`
	Confirm  bool   `json:"confirm"`
}

type referenceCompressApplyResponse struct {
	Changed []referenceCompressRow `json:"changed"`
	Failed  []referenceCompressRow `json:"failed"`
	Skipped []referenceCompressRow `json:"skipped"`
}

// referenceCompressPlanCache holds previewed compression runs for planTTL, in
// memory only; the same contract as the other disposable plans.
type referenceCompressPlanCache struct {
	mu      sync.Mutex
	entries map[string]*referenceCompressPlan
}

func newReferenceCompressPlanCache() *referenceCompressPlanCache {
	return &referenceCompressPlanCache{entries: make(map[string]*referenceCompressPlan)}
}

func (c *referenceCompressPlanCache) put(p *referenceCompressPlan) {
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

func (c *referenceCompressPlanCache) get(id string) (*referenceCompressPlan, bool) {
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

func (c *referenceCompressPlanCache) drop(id string) {
	c.mu.Lock()
	delete(c.entries, id)
	c.mu.Unlock()
}

// handleReferenceCompressPreview lists every reference-only track with what the
// encode would save and why a row is skipped. It writes nothing.
func (s *Service) handleReferenceCompressPreview(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.DB == nil {
		writeError(w, http.StatusServiceUnavailable, "vault store is not configured")
		return
	}
	if s.prober == nil {
		writeError(w, http.StatusServiceUnavailable, "the media prober is not configured")
		return
	}
	plan, ferr := s.buildReferenceCompressPlan(r.Context())
	if ferr != nil {
		ferr.write(w)
		return
	}
	resp := referenceCompressPreviewResponse{
		Rows:       plan.rows,
		Candidates: len(plan.candidates),
		Skipped:    len(plan.rows) - len(plan.candidates),
	}
	if resp.Rows == nil {
		resp.Rows = []referenceCompressRow{}
	}
	if len(plan.candidates) > 0 {
		s.compressPlans.put(plan)
		resp.PlanID = plan.id
		resp.PlanHash = plan.hash
		resp.ExpiresAt = plan.expires.UTC().Format(time.RFC3339)
	}
	writeJSON(w, http.StatusOK, resp)
}

// handleReferenceCompressApply re-plans under the apply lock, refuses a stale
// plan, and encodes each candidate. One failed file does not stop the rest.
func (s *Service) handleReferenceCompressApply(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.DB == nil {
		writeError(w, http.StatusServiceUnavailable, "vault store is not configured")
		return
	}
	var req referenceCompressApplyRequest
	if err := decodeBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !req.Confirm {
		(&organiseFailure{
			status:  http.StatusBadRequest,
			code:    codeInvalidRequest,
			message: "confirm must be true: re-encoding vault files is an explicit operator action",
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
	if s.rewriter == nil || s.prober == nil || s.transcoder == nil {
		writeError(w, http.StatusServiceUnavailable, "vault compression dependencies are not configured")
		return
	}

	// One apply at a time, shared with the organiser and the tag backfill: a
	// rewrite and a rename must never overlap.
	s.applyMu.Lock()
	defer s.applyMu.Unlock()

	cached, ok := s.compressPlans.get(req.PlanID)
	if !ok || cached.hash != req.PlanHash {
		writeStalePlan(w)
		return
	}
	fresh, ferr := s.buildReferenceCompressPlan(r.Context())
	if ferr != nil {
		ferr.write(w)
		return
	}
	freshByTrack := make(map[int64]referenceCompressCandidate, len(fresh.candidates))
	for _, cand := range fresh.candidates {
		freshByTrack[cand.TrackID] = cand
	}

	resp := referenceCompressApplyResponse{
		Changed: make([]referenceCompressRow, 0, len(cached.candidates)),
		Failed:  make([]referenceCompressRow, 0),
		Skipped: make([]referenceCompressRow, 0),
	}
	for _, row := range cached.rows {
		if row.Skip {
			resp.Skipped = append(resp.Skipped, row)
		}
	}
	for _, planned := range cached.candidates {
		// The bytes and numbers the operator approved must still describe the
		// row; anything else is refused for this file only, so apply never
		// encodes something the preview never showed.
		current, ok := freshByTrack[planned.TrackID]
		if !ok || !sameReferenceCompressTuple(planned, current) {
			row := planned.row()
			row.Changed = false
			row.Skip = true
			row.Reason = tagReasonPlanChanged
			row.Message = "changed since the preview; left untouched"
			resp.Skipped = append(resp.Skipped, row)
			continue
		}
		row, published, err := s.compressReference(r.Context(), fresh.cfg, current)
		switch {
		case err != nil && published:
			// The bytes were published; only adopting the canonical name
			// failed. That is a partial success, not a failed compression.
			slog.Warn("vault: reference compression published under its old name",
				"track_id", row.TrackID, "path", row.Path, "error", err)
			row.Detail = err.Error()
			resp.Changed = append(resp.Changed, row)
		case err != nil:
			row.Reason = "failed"
			row.Detail = err.Error()
			resp.Failed = append(resp.Failed, row)
		case !published:
			resp.Skipped = append(resp.Skipped, row)
		default:
			resp.Changed = append(resp.Changed, row)
		}
	}
	// A run is spent whether it completed or not: the preview no longer
	// describes the vault.
	s.compressPlans.drop(req.PlanID)
	writeJSON(w, http.StatusOK, resp)
}

// sameReferenceCompressTuple reports whether two candidates name the same work:
// the same bytes at the same path, judged from the same codec/bitrate/channels/
// duration. It is exactly the tuple the preview hash encodes.
func sameReferenceCompressTuple(a, b referenceCompressCandidate) bool {
	return a.TrackID == b.TrackID &&
		a.SHA256 == b.SHA256 &&
		a.StoredPath == b.StoredPath &&
		a.SizeBytes == b.SizeBytes &&
		a.Codec == b.Codec &&
		a.BitrateBPS == b.BitrateBPS &&
		a.ChannelCount == b.ChannelCount &&
		a.DurationMS == b.DurationMS
}

// row projects a candidate into the API shape (a planned, not yet applied row).
func (c referenceCompressCandidate) row() referenceCompressRow {
	return referenceCompressRow{
		TrackID:        c.TrackID,
		Path:           c.StoredPath,
		Codec:          c.Codec,
		BitrateBPS:     c.BitrateBPS,
		ChannelCount:   c.ChannelCount,
		ChannelChange:  transcode.ChannelChange(c.ChannelCount),
		DurationMS:     c.DurationMS,
		SizeBytes:      c.SizeBytes,
		EstimatedBytes: c.Estimate.EstimatedBytes,
		SavingBytes:    c.Estimate.SavingBytes,
		SavingPct:      c.Estimate.SavingPct,
		Changed:        true,
	}
}

// buildReferenceCompressPlan reads every archived track, keeps the reference
// ones, judges each file read-only and returns the rows plus the candidates
// apply would encode. An empty candidate set has an empty hash, so a
// zero-candidate preview can never be applied.
func (s *Service) buildReferenceCompressPlan(ctx context.Context) (*referenceCompressPlan, *organiseFailure) {
	cfg := s.listingConfig(ctx)
	vaultDir := cfg.vaultDir
	if strings.TrimSpace(vaultDir) == "" {
		return nil, &organiseFailure{
			status:  http.StatusConflict,
			code:    codeVaultNotSetUp,
			message: fmt.Sprintf("%s.vault_dir is not configured", settings.KeyStoragePaths),
		}
	}
	all, err := s.store.ListVaultTracksForMaintenance(ctx)
	if err != nil {
		return nil, internalFailure(err)
	}
	// Only reference-only rows are candidates: a dub or an archival track is
	// never re-encoded for size, and is not even listed by this action.
	rows := make([]store.VaultMaintenanceTrack, 0, len(all))
	for _, row := range all {
		if row.TrackRole == store.TrackRoleReference {
			rows = append(rows, row)
		}
	}
	if len(rows) > PlanMaxFiles {
		return nil, &organiseFailure{
			status:  http.StatusConflict,
			code:    codePlanTooLarge,
			count:   len(rows),
			message: fmt.Sprintf("%d files is above the %d-file plan limit", len(rows), PlanMaxFiles),
		}
	}
	projections, ferr := s.projectionsByTrack(ctx, cfg)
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

	plan := &referenceCompressPlan{
		id:         newReferenceCompressPlanID(),
		rows:       make([]referenceCompressRow, 0, len(rows)),
		candidates: make([]referenceCompressCandidate, 0, len(rows)),
		expires:    time.Now().Add(planTTL),
		cfg:        cfg,
	}
	tuples := make([]string, 0, len(rows))
	for _, row := range rows {
		projection, projected := projections[row.ID]
		needsOrganise := projected && projection.NeedsOrganise
		cand, out, ok := s.referenceCompressOutcome(ctx, vaultDir, row, blocked[row.ID], needsOrganise)
		plan.rows = append(plan.rows, out)
		if !ok {
			continue
		}
		if projected {
			cand.ExpectedAfter = referenceCompressExpectedAfter(cfg, projection.Row)
		}
		plan.candidates = append(plan.candidates, cand)
		tuples = append(tuples, fmt.Sprintf("%d|%s|%s|%d|%s|%d|%d|%d",
			cand.TrackID, cand.SHA256, cand.StoredPath, cand.SizeBytes,
			cand.Codec, cand.BitrateBPS, cand.ChannelCount, cand.DurationMS))
	}
	if len(plan.candidates) > 0 {
		sort.Strings(tuples)
		sum := sha256.Sum256([]byte(strings.Join(tuples, "\n")))
		plan.hash = "sha256:" + hex.EncodeToString(sum[:])
	}
	return plan, nil
}

// newReferenceCompressPlanID is the opaque cache key for one preview. It never
// doubles as the integrity hash: the client echoes both back on apply.
func newReferenceCompressPlanID() string {
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		// A failed random read is a process-level fault; the preview still works
		// with a time-derived key, and apply's hash check remains authoritative.
		return fmt.Sprintf("rc-%d", time.Now().UnixNano())
	}
	return "rc-" + hex.EncodeToString(raw[:])
}

// referenceCompressExpectedAfter renders the name a compressed row will adopt.
// The naming inputs are the plan row's stored metadata with the codec-derived
// tokens set to the compression target; the probe codec is never used, because
// the template renders the row. Empty means "do not rename": the template has
// no codec token (the path is unchanged), the projection fails, or the target
// moves folders (Organise owns folder moves).
func referenceCompressExpectedAfter(cfg namingConfig, row store.VaultTrackPlanRow) string {
	updated := row
	updated.Codec = transcode.CodecOpus
	updated.Channels = "2.0"
	_, expected, failure, err := projectRow(cfg, updated)
	if err != nil || failure != vaultpath.FailureNone || expected == "" {
		return ""
	}
	current := filepath.Clean(row.FilePath)
	expected = filepath.Clean(expected)
	if expected == current || filepath.Dir(expected) != filepath.Dir(current) {
		return ""
	}
	return expected
}

// referenceCompressOutcome decides one row, returning the candidate when it is
// work and the API row either way. Nothing here writes.
func (s *Service) referenceCompressOutcome(ctx context.Context, vaultDir string, row store.VaultMaintenanceTrack, jobInFlight, needsOrganise bool) (referenceCompressCandidate, referenceCompressRow, bool) {
	display := filepath.ToSlash(filepath.Clean(row.FilePath))
	base := referenceCompressRow{
		TrackID:       row.ID,
		Path:          display,
		Codec:         row.Codec,
		BitrateBPS:    row.BitrateBPS,
		ChannelCount:  row.ChannelCount,
		ChannelChange: transcode.ChannelChange(row.ChannelCount),
		DurationMS:    row.DurationMS,
	}
	skip := func(reason, message string) (referenceCompressCandidate, referenceCompressRow, bool) {
		out := base
		out.Skip = true
		out.Changed = false
		out.Reason = reason
		out.Message = message
		return referenceCompressCandidate{}, out, false
	}

	if filepath.IsAbs(row.FilePath) {
		return skip(tagReasonLegacyPath, "stored as a legacy absolute path; run Reorganise first")
	}
	source, contained := vaultpath.ResolveWithin(vaultDir, row.FilePath)
	if !contained {
		return skip(tagReasonPathOutside, "the path resolves outside the vault")
	}
	if needsOrganise {
		return skip(tagReasonNeedsOrganise, "not at its canonical vault path; run Reorganise first")
	}
	if row.SetID > 0 && row.SetState != store.VaultSetActive {
		return skip(tagReasonSetNotActive, "the Vault Set is not active")
	}
	if jobInFlight {
		return skip(tagReasonJobInFlight, "a sync job is analysing or muxing this track")
	}
	lang, langOK := probe.ParseLanguage(row.LangISO2)
	if !langOK && row.LangISO3 != "" {
		lang, langOK = probe.ParseLanguage(row.LangISO3)
	}
	// The encode writes the row's language tag and title onto the new stream.
	// A code the vocabulary cannot state would be dropped from the file, and
	// the archived track must never be silently untagged; the operator replaces
	// or re-extracts it instead.
	if !langOK {
		return skip(tagReasonUnmappable, "the Vault language is not in the vocabulary; replace or re-extract this track")
	}

	info, err := os.Stat(source)
	if errors.Is(err, os.ErrNotExist) {
		return skip(tagReasonMissingFile, "the file is missing from the vault")
	}
	if err != nil {
		return skip(tagReasonProbeFailed, "the file could not be read")
	}
	if !info.Mode().IsRegular() {
		return skip(tagReasonNotRegular, "the path is not a regular file")
	}
	digest, err := hashFile(source)
	if err != nil {
		return skip(tagReasonProbeFailed, "the file could not be read")
	}
	if digest != row.SHA256 {
		return skip(tagReasonFileChanged, "the file digest does not match the Vault row")
	}
	media, err := s.prober.Probe(ctx, source)
	if err != nil || len(media.Tracks) == 0 {
		return skip(tagReasonProbeFailed, "the file could not be probed")
	}
	track := media.Tracks[0]

	// The file is the truth for codec and layout; the row supplies the bitrate
	// and length it measured at ingest, which ffprobe often omits for an .mka.
	codec := track.Codec
	if codec == "" {
		codec = row.Codec
	}
	channels := track.Channels
	if channels == 0 {
		channels = row.ChannelCount
	}
	bitrate := row.BitrateBPS
	if bitrate == 0 {
		bitrate = track.BitrateBPS
	}
	durationMS := row.DurationMS
	if durationMS == 0 {
		durationMS = media.DurationMS
	}
	verdict := transcode.ReferenceCompressionVerdict(codec, bitrate, durationMS, info.Size(), channels)

	base.Codec = codec
	base.BitrateBPS = bitrate
	base.ChannelCount = channels
	base.ChannelChange = transcode.ChannelChange(channels)
	base.DurationMS = durationMS
	base.SizeBytes = info.Size()
	base.EstimatedBytes = verdict.EstimatedBytes
	base.SavingBytes = verdict.SavingBytes
	base.SavingPct = verdict.SavingPct
	if !verdict.Applicable {
		out := base
		out.Skip = true
		out.Changed = false
		out.Reason = verdict.ReasonCode
		out.Message = verdict.Reason
		return referenceCompressCandidate{}, out, false
	}
	out := base
	out.Changed = true
	return referenceCompressCandidate{
		TrackID:        row.ID,
		Path:           source,
		StoredPath:     display,
		SHA256:         row.SHA256,
		SizeBytes:      info.Size(),
		Codec:          codec,
		BitrateBPS:     bitrate,
		ChannelCount:   channels,
		DurationMS:     durationMS,
		Estimate:       verdict,
		LangISO2:       row.LangISO2,
		LangISO3:       lang.ISO2B,
		Title:          lang.Name,
		SourceFPS:      row.SourceFPS,
		SourceRelease:  row.SourceReleaseName,
		ImportQueueID:  row.ImportQueueID,
		SourceCodec:    row.SourceCodec,
		SourceChannels: row.SourceChannelCount,
	}, out, true
}

// compressReference encodes one candidate beside its destination, publishes it
// through RewriteVerified, and adopts the canonical codec name the naming
// template now renders. The vault file is only ever read; the destination
// changes by the writer's atomic rename. published is false when the encode did
// not clear the measured saving floor and the original was kept.
//
// A post-publication rename failure returns published=true and an error: the
// bytes are already the compressed ones, so the caller reports a changed row
// with the reason in detail rather than a failed compression.
func (s *Service) compressReference(ctx context.Context, cfg namingConfig, cand referenceCompressCandidate) (referenceCompressRow, bool, error) {
	row := cand.row()
	// Prove the bytes before reading them; the writer repeats this under its
	// lock.
	digest, err := hashFile(cand.Path)
	if err != nil {
		return row, false, fmt.Errorf("read %s: %w", filepath.Base(cand.Path), err)
	}
	if digest != cand.SHA256 {
		return row, false, fmt.Errorf("%s changed since the preview", filepath.Base(cand.Path))
	}

	// A canonical name that is already taken is a pre-encode refusal: nothing
	// is changed, so the row lands in failed[] with the original bytes, row,
	// trash and audit untouched.
	if err := checkReferenceCompressTarget(cfg, cand); err != nil {
		return row, false, err
	}

	dir := filepath.Dir(cand.Path)
	tmp, err := os.CreateTemp(dir, ".dubarr-ref-*.tmp")
	if err != nil {
		return row, false, fmt.Errorf("create a temp beside %s: %w", filepath.Base(cand.Path), err)
	}
	tempPath := tmp.Name()
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tempPath)
		return row, false, fmt.Errorf("close %s: %w", tempPath, err)
	}
	// RewriteVerified renames the temp on success; every other path leaves it
	// for this cleanup.
	defer os.Remove(tempPath) //nolint:errcheck // absent after a successful rename

	plan := transcode.Plan{
		Codec:         transcode.CodecOpus,
		BitrateBPS:    transcode.ReferenceBitrateBPS,
		Channels:      2,
		ChannelLayout: "stereo",
		SampleRate:    48000,
	}
	res, err := s.transcoder.Transcode(ctx, transcode.Request{
		Input:            cand.Path,
		Output:           tempPath,
		Plan:             plan,
		SourceChannels:   cand.ChannelCount,
		SourceDurationMS: cand.DurationMS,
		LangISO3:         cand.LangISO3,
		LangISO2:         cand.LangISO2,
		Title:            cand.Title,
	})
	if err != nil {
		return row, false, fmt.Errorf("encode %s: %w", filepath.Base(cand.Path), err)
	}
	// Transcode already ran its own codec/channel/duration verification; state
	// the target here so a result that is not the fixed reference target is a
	// hard failure rather than a quietly different archive.
	if !strings.EqualFold(res.Codec, transcode.CodecOpus) || res.Channels != 2 {
		return row, false, fmt.Errorf("encoded %s is %s/%d channels, want opus/2",
			filepath.Base(cand.Path), res.Codec, res.Channels)
	}
	encoded, err := os.Stat(tempPath)
	if err != nil {
		return row, false, fmt.Errorf("stat encoded %s: %w", filepath.Base(tempPath), err)
	}
	if !transcode.ReferenceSavingWorthwhile(cand.SizeBytes, encoded.Size()) {
		// The estimate ignored container overhead; the measured bytes are the
		// authority. The temp is dropped and the original stays, reported as a
		// skip rather than silently missing from the result.
		row.Skip = true
		row.Changed = false
		row.Reason = compressReasonNoSaving
		row.Message = fmt.Sprintf("the encode produced %d bytes from %d; the original stays",
			encoded.Size(), cand.SizeBytes)
		return row, false, nil
	}

	// A reference's source provenance is the lossless codec it was taken from.
	// It is recorded once: an already-compressed reference keeps the provenance
	// it has, so a second run cannot overwrite the original donor's identity.
	sourceCodec, sourceChannels := cand.SourceCodec, cand.SourceChannels
	if sourceCodec == "" {
		sourceCodec, sourceChannels = cand.Codec, cand.ChannelCount
	}
	bitrate := res.BitrateBPS
	if bitrate == 0 {
		// ffprobe stated no bitrate; the fixed target is the only honest number
		// the completion can record, and it is what the encode asked for.
		bitrate = transcode.ReferenceBitrateBPS
	}
	// A probe that states no output duration must not wipe the length the row
	// already knows: Verify accepts an unknown output duration, and completion
	// writes here unconditionally. The pre-encode value is the measured span
	// the preview judged, so it is the safe fallback.
	durationMS := res.DurationMS
	if durationMS <= 0 {
		durationMS = cand.DurationMS
	}
	update := store.VaultTrackUpdate{
		Codec:              res.Codec,
		Channels:           "2.0",
		ChannelCount:       res.Channels,
		BitrateBPS:         bitrate,
		SampleRate:         plan.SampleRate,
		SourceFPS:          cand.SourceFPS,
		DurationMS:         durationMS,
		SourceReleaseName:  cand.SourceRelease,
		Notes:              cand.Notes,
		ImportQueueID:      cand.ImportQueueID,
		TrackRole:          store.TrackRoleReference,
		SourceCodec:        sourceCodec,
		SourceChannelCount: sourceChannels,
	}
	rewrite, err := s.rewriter.RewriteVerified(ctx, vault.RewriteRequest{
		TrackID:   cand.TrackID,
		TempPath:  tempPath,
		OldSHA256: cand.SHA256,
		Kind:      "reference_compression",
		Update:    &update,
		Actor:     "operator",
		Reason:    fmt.Sprintf("compress reference to Opus %d bps", transcode.ReferenceBitrateBPS),
	})
	if err != nil {
		return row, false, err
	}
	// The file is new bytes; a cached probe of the old one must not survive.
	s.prober.Invalidate(cand.Path)

	// Adopt the name the template now renders for the updated row. A failure
	// here leaves the bytes published at the old name; the caller reports it as
	// a change with a detail, never as a lost compression.
	newRel, expectedErr := s.expectedPathAfterCompression(ctx, cfg, cand.TrackID)
	if expectedErr != nil {
		return row, true, expectedErr
	}
	if newRel != "" {
		if err := s.rewriter.RenameVerified(ctx, vault.RenameRequest{
			TrackID: cand.TrackID,
			ToPath:  newRel,
			SHA256:  rewrite.SHA256,
			Kind:    "reference_compression_rename",
			Actor:   "operator",
			Reason:  "adopt the canonical codec name after reference compression",
		}); err != nil {
			return row, true, err
		}
		row.Path = newRel
		s.prober.Invalidate(vaultpath.Resolve(cfg.vaultDir, newRel))
	}
	return row, true, nil
}

// checkReferenceCompressTarget refuses a run whose canonical name is already
// occupied, before a byte is encoded. A target outside the vault or in another
// folder is ignored: the post-publication rename skips it and Organise owns
// folder moves.
func checkReferenceCompressTarget(cfg namingConfig, cand referenceCompressCandidate) error {
	if cand.ExpectedAfter == "" || filepath.Clean(cand.ExpectedAfter) == filepath.Clean(cand.StoredPath) {
		return nil
	}
	dest, contained := vaultpath.ResolveWithin(cfg.vaultDir, cand.ExpectedAfter)
	if !contained || dest == "" {
		return nil
	}
	if filepath.Dir(dest) != filepath.Dir(cand.Path) {
		return nil
	}
	if _, err := os.Lstat(dest); err == nil {
		return fmt.Errorf("the canonical name %s is already taken; nothing was changed", filepath.Base(dest))
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("check the canonical name %s: %w", filepath.Base(dest), err)
	}
	return nil
}

// expectedPathAfterCompression re-reads the plan row the rewrite just updated
// and renders where it belongs now, with the same projection the plan used.
// Empty means "leave the name alone": the template has no codec-derived token,
// the projection fails, or the folder moved (Organise owns that move).
func (s *Service) expectedPathAfterCompression(ctx context.Context, cfg namingConfig, trackID int64) (string, error) {
	rows, err := s.store.VaultTrackPlanRows(ctx, "all", []int64{trackID})
	if err != nil {
		return "", fmt.Errorf("read track %d after compression: %w", trackID, err)
	}
	if len(rows) != 1 {
		return "", nil
	}
	row := rows[0]
	_, expected, failure, perr := projectRow(cfg, row)
	if perr != nil || failure != vaultpath.FailureNone || expected == "" {
		return "", nil
	}
	current := filepath.Clean(row.FilePath)
	expected = filepath.Clean(expected)
	if expected == current || filepath.Dir(expected) != filepath.Dir(current) {
		return "", nil
	}
	return expected, nil
}
