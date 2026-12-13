package queue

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
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Subject412/dubarr/backend/internal/probe"
	"github.com/Subject412/dubarr/backend/internal/store"
)

// The closed verdict vocabulary of a bulk language preview row. A row that is
// not applicable says why in code; the page renders the detail sentence and
// never parses prose.
const (
	bulkLanguageCodeAlreadyTagged     = "already_tagged"
	bulkLanguageCodeTaggedDifferently = "tagged_differently"
	bulkLanguageCodeAlreadySet        = "already_set"
	bulkLanguageCodeTrackMissing      = "track_missing"
	bulkLanguageCodeNotPending        = "not_pending"
	bulkLanguageCodeGone              = "gone"
	bulkLanguageCodeProbeFailed       = "probe_failed"
	// bulkLanguageCodePlanChanged means the row no longer matches the tuple the
	// preview encoded; nothing is written for it (the vault backfill's shape).
	bulkLanguageCodePlanChanged = "plan_changed"
)

// bulkLanguageProbeConcurrency bounds the preview's fresh ffprobe reads. A
// bulk selection can name hundreds of rows; the plan is a read, so it fans out
// but never unbounded.
const bulkLanguageProbeConcurrency = 4

// bulkLanguagePlanTTL is how long a preview's plan_id can be applied.
const bulkLanguagePlanTTL = 10 * time.Minute

// bulkLanguagePlanChangedReason is the one sentence a changed row reads on
// apply, whether its status, track or tag moved since the preview.
const bulkLanguagePlanChangedReason = "The row changed since the preview; nothing was written for it."

// bulkLanguagePreviewRequest is the preview body: one track index and one
// desired language for every selected row.
type bulkLanguagePreviewRequest struct {
	IDs         []int64 `json:"ids"`
	StreamIndex int     `json:"stream_index"`
	Language    string  `json:"language"`
}

// bulkLanguagePreviewRow is one preview verdict.
type bulkLanguagePreviewRow struct {
	ID              int64  `json:"id"`
	Title           string `json:"title"`
	Filename        string `json:"filename"`
	StreamIndex     int    `json:"stream_index"`
	CurrentLanguage string `json:"current_language"`
	Language        string `json:"language"`
	Apply           bool   `json:"apply"`
	Code            string `json:"code,omitempty"`
	Detail          string `json:"detail,omitempty"`
}

type bulkLanguagePreviewResponse struct {
	Rows      []bulkLanguagePreviewRow `json:"rows"`
	Apply     int                      `json:"apply"`
	Skip      int                      `json:"skip"`
	PlanID    string                   `json:"plan_id,omitempty"`
	PlanHash  string                   `json:"plan_hash,omitempty"`
	ExpiresAt string                   `json:"expires_at,omitempty"`
}

// bulkLanguageApplyRequest carries the preview the operator approved: the
// cache id, the tuple hash the dialog was shown, and the explicit confirmation.
type bulkLanguageApplyRequest struct {
	PlanID   string `json:"plan_id"`
	PlanHash string `json:"plan_hash"`
	Confirm  bool   `json:"confirm"`
}

// bulkLanguagePlannedRow is one row the preview said it would set. The tuple
// apply re-proves is (id, status, stream index, current tag, desired language);
// the hash covers exactly those fields.
type bulkLanguagePlannedRow struct {
	ID              int64
	Status          string
	StreamIndex     int
	CurrentLanguage string
	Language        string
}

// bulkLanguagePlan is a previewed bulk language set. It is disposable: the
// queue rows and their documents are the record.
type bulkLanguagePlan struct {
	id      string
	hash    string
	rows    []bulkLanguagePlannedRow
	expires time.Time
}

// bulkLanguagePlanCache holds previewed plans for bulkLanguagePlanTTL, in
// memory only. It is the vault backfill's plan cache shape.
type bulkLanguagePlanCache struct {
	mu      sync.Mutex
	entries map[string]*bulkLanguagePlan
}

func newBulkLanguagePlanCache() *bulkLanguagePlanCache {
	return &bulkLanguagePlanCache{entries: make(map[string]*bulkLanguagePlan)}
}

func (c *bulkLanguagePlanCache) put(p *bulkLanguagePlan) {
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

func (c *bulkLanguagePlanCache) get(id string) (*bulkLanguagePlan, bool) {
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

func (c *bulkLanguagePlanCache) drop(id string) {
	c.mu.Lock()
	delete(c.entries, id)
	c.mu.Unlock()
}

// handleBulkLanguagePreview answers POST /api/queue/bulk/language/preview: one
// verdict per requested row, after probing each donor as it is now. It writes
// nothing; the plan it caches is what apply must echo back.
func (s *Service) handleBulkLanguagePreview(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.DB == nil {
		writeError(w, http.StatusServiceUnavailable, "queue store is not configured")
		return
	}
	var req bulkLanguagePreviewRequest
	if err := decodeBulkBody(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	desired, ok := probe.ParseLanguage(req.Language)
	if !ok {
		writeError(w, http.StatusBadRequest,
			fmt.Sprintf("language %q is not recognised; choose a language from the list", req.Language))
		return
	}
	if len(req.IDs) == 0 {
		writeError(w, http.StatusBadRequest, "select at least one queue item")
		return
	}
	if req.StreamIndex < 0 {
		writeError(w, http.StatusBadRequest, "invalid stream index")
		return
	}
	for _, id := range req.IDs {
		if id <= 0 {
			writeError(w, http.StatusBadRequest, "invalid queue id")
			return
		}
	}
	ids := dedupeIDs(req.IDs)

	rows := make([]bulkLanguagePreviewRow, len(ids))
	errs := make([]error, len(ids))
	sem := make(chan struct{}, bulkLanguageProbeConcurrency)
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Add(1)
		go func(i int, id int64) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			rows[i], errs[i] = s.bulkLanguagePreviewRow(r.Context(), id, req.StreamIndex, desired)
		}(i, id)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			slog.Default().Warn("queue bulk language preview: row read failed",
				"component", "queue", "error", err)
			writeError(w, http.StatusInternalServerError, "could not read the donor queue")
			return
		}
	}

	resp := bulkLanguagePreviewResponse{Rows: rows}
	plan := &bulkLanguagePlan{
		id:      newBulkLanguagePlanID(),
		expires: time.Now().Add(bulkLanguagePlanTTL),
	}
	tuples := make([]string, 0, len(rows))
	for _, row := range rows {
		if !row.Apply {
			resp.Skip++
			continue
		}
		resp.Apply++
		planned := bulkLanguagePlannedRow{
			ID:              row.ID,
			Status:          string(store.ImportPendingApproval),
			StreamIndex:     row.StreamIndex,
			CurrentLanguage: row.CurrentLanguage,
			Language:        row.Language,
		}
		plan.rows = append(plan.rows, planned)
		tuples = append(tuples, bulkLanguageTuple(planned))
	}
	if resp.Apply > 0 {
		sort.Strings(tuples)
		sum := sha256.Sum256([]byte(strings.Join(tuples, "\n")))
		plan.hash = "sha256:" + hex.EncodeToString(sum[:])
		s.bulkPlans.put(plan)
		resp.PlanID = plan.id
		resp.PlanHash = plan.hash
		resp.ExpiresAt = plan.expires.UTC().Format(time.RFC3339)
	}
	writeJSON(w, http.StatusOK, resp)
}

// bulkLanguagePreviewRow decides one row from a fresh stat and probe: what the
// file is now, not a stored probe the approval could later contradict.
func (s *Service) bulkLanguagePreviewRow(ctx context.Context, id int64, streamIndex int, desired probe.Language) (bulkLanguagePreviewRow, error) {
	row := bulkLanguagePreviewRow{ID: id, StreamIndex: streamIndex, Language: desired.Code}
	summary, found, err := s.store.ImportCandidateSummaryByID(ctx, id)
	if err != nil {
		return row, fmt.Errorf("queue: read import candidate %d: %w", id, err)
	}
	if !found {
		return bulkLanguageSkip(row, bulkLanguageCodeNotPending, "this row is no longer pending approval"), nil
	}
	row.Title = strings.TrimSpace(summary.LibraryTitle)
	if row.Title == "" {
		row.Title = summary.ParsedTitle
	}
	row.Filename = summary.Filename
	if summary.Status != string(store.ImportPendingApproval) {
		return bulkLanguageSkip(row, bulkLanguageCodeNotPending, "this row is no longer pending approval"), nil
	}
	track, code, detail := s.bulkLanguageTrack(ctx, summary, streamIndex)
	if code != "" {
		return bulkLanguageSkip(row, code, detail), nil
	}
	current := probe.ISO639_1(track.Language)
	row.CurrentLanguage = current
	switch {
	case current != "" && current == desired.Code:
		return bulkLanguageSkip(row, bulkLanguageCodeAlreadyTagged,
			fmt.Sprintf("track %d is already tagged %s", streamIndex, current)), nil
	case current != "":
		return bulkLanguageSkip(row, bulkLanguageCodeTaggedDifferently,
			fmt.Sprintf("track %d is tagged %s; a bulk set never overwrites a tag", streamIndex, current)), nil
	case summary.LanguageAssignments[streamIndex] == desired.Code:
		return bulkLanguageSkip(row, bulkLanguageCodeAlreadySet,
			fmt.Sprintf("track %d is already set to %s", streamIndex, desired.Code)), nil
	default:
		row.Apply = true
		return row, nil
	}
}

// bulkLanguageTrack performs the fresh stat/probe both preview and apply need
// and returns the audio track at streamIndex. A non-empty code is the skip
// verdict; the caller words it.
func (s *Service) bulkLanguageTrack(ctx context.Context, summary store.ImportCandidateSummary, streamIndex int) (probe.AudioTrack, string, string) {
	donorPath := strings.TrimSpace(summary.SourceFilePath)
	if donorPath == "" {
		return probe.AudioTrack{}, bulkLanguageCodeGone, "the donor file is missing or unreadable"
	}
	info, err := os.Stat(donorPath)
	if err != nil || !info.Mode().IsRegular() {
		return probe.AudioTrack{}, bulkLanguageCodeGone, "the donor file is missing or unreadable"
	}
	probeCtx, cancel := context.WithTimeout(ctx, watchProbeTimeout)
	defer cancel()
	media, err := s.prober.Probe(probeCtx, donorPath)
	if err != nil {
		return probe.AudioTrack{}, bulkLanguageCodeProbeFailed, "ffprobe could not read this donor file"
	}
	for _, track := range media.Tracks {
		if track.Index == streamIndex {
			return track, "", ""
		}
	}
	return probe.AudioTrack{}, bulkLanguageCodeTrackMissing, fmt.Sprintf("the file has no track %d", streamIndex)
}

func bulkLanguageSkip(row bulkLanguagePreviewRow, code, detail string) bulkLanguagePreviewRow {
	row.Apply = false
	row.Code = code
	row.Detail = detail
	return row
}

// handleBulkLanguageApply answers POST /api/queue/bulk/language/apply: it
// re-proves every previewed tuple under one global lock and records the pending
// assignment on each unchanged row. It never approves, never overwrites a tag
// and never stops the batch on one row.
func (s *Service) handleBulkLanguageApply(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.DB == nil {
		writeError(w, http.StatusServiceUnavailable, "queue store is not configured")
		return
	}
	var req bulkLanguageApplyRequest
	if err := decodeBulkBody(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if strings.TrimSpace(req.PlanID) == "" || strings.TrimSpace(req.PlanHash) == "" {
		writeError(w, http.StatusBadRequest,
			"plan_id and plan_hash are required: apply takes the preview the operator saw")
		return
	}
	if !req.Confirm {
		writeError(w, http.StatusBadRequest,
			"confirm must be true: setting a language is an explicit operator action")
		return
	}

	s.bulkApplyMu.Lock()
	defer s.bulkApplyMu.Unlock()

	plan, ok := s.bulkPlans.get(req.PlanID)
	if !ok || plan.hash != req.PlanHash {
		writeAPIError(w, http.StatusConflict,
			"the queue changed since the preview; preview again", "stale_plan", "")
		return
	}
	// A run spends the preview whether it completed or not: the plan no longer
	// describes the queue.
	defer s.bulkPlans.drop(req.PlanID)

	results := make([]bulkResult, 0, len(plan.rows))
	for _, planned := range plan.rows {
		status, changed, err := s.bulkLanguageApplyCheck(r.Context(), planned)
		if err != nil {
			slog.Default().Warn("queue bulk language apply: row check failed",
				"component", "queue", "queue_id", planned.ID, "error", err)
			results = append(results, bulkResult{
				ID:      planned.ID,
				Outcome: bulkFailed,
				Reason:  "could not update the queue item",
			})
			continue
		}
		if changed {
			results = append(results, bulkResult{
				ID:      planned.ID,
				Outcome: bulkSkipped,
				Status:  status,
				Reason:  bulkLanguagePlanChangedReason,
				Code:    bulkLanguageCodePlanChanged,
			})
			continue
		}
		err = s.store.SetImportLanguageAssignments(r.Context(), planned.ID, planned.StreamIndex, planned.Language)
		switch {
		case err == nil:
			results = append(results, bulkResult{
				ID:      planned.ID,
				Outcome: bulkApplied,
				Status:  string(store.ImportPendingApproval),
			})
		case errors.Is(err, store.ErrImportCandidateState), errors.Is(err, store.ErrImportCandidateNotFound):
			// The row moved between the check and the guarded write; the
			// write was refused, which is exactly a changed row.
			results = append(results, bulkResult{
				ID:      planned.ID,
				Outcome: bulkSkipped,
				Status:  status,
				Reason:  bulkLanguagePlanChangedReason,
				Code:    bulkLanguageCodePlanChanged,
			})
		default:
			slog.Default().Warn("queue bulk language apply: row write failed",
				"component", "queue", "queue_id", planned.ID, "error", err)
			results = append(results, bulkResult{
				ID:      planned.ID,
				Outcome: bulkFailed,
				Status:  status,
				Reason:  "could not update the queue item",
			})
		}
	}
	writeJSON(w, http.StatusOK, bulkResponse{Results: results})
}

// bulkLanguageApplyCheck re-reads and re-probes one planned row. changed is
// true when the tuple the preview encoded no longer describes the row: its
// status moved, its donor is gone or unreadable, the track vanished, or the
// tag on that track differs. status is the row's current lifecycle status when
// it could be read.
func (s *Service) bulkLanguageApplyCheck(ctx context.Context, planned bulkLanguagePlannedRow) (string, bool, error) {
	summary, found, err := s.store.ImportCandidateSummaryByID(ctx, planned.ID)
	if err != nil {
		return "", false, fmt.Errorf("queue: read import candidate %d: %w", planned.ID, err)
	}
	if !found {
		return "", true, nil
	}
	if summary.Status != string(store.ImportPendingApproval) {
		return summary.Status, true, nil
	}
	track, code, _ := s.bulkLanguageTrack(ctx, summary, planned.StreamIndex)
	if code != "" {
		return summary.Status, true, nil
	}
	if probe.ISO639_1(track.Language) != planned.CurrentLanguage {
		return summary.Status, true, nil
	}
	return summary.Status, false, nil
}

// bulkLanguageTuple is the one row identity the preview hash covers: the id,
// status, stream index, tag the file carried, and the language to set.
func bulkLanguageTuple(row bulkLanguagePlannedRow) string {
	return fmt.Sprintf("%d|%s|%d|%s|%s", row.ID, row.Status, row.StreamIndex, row.CurrentLanguage, row.Language)
}

// newBulkLanguagePlanID is the opaque cache key for one preview. It never
// doubles as the integrity hash: the client echoes both back on apply.
func newBulkLanguagePlanID() string {
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return fmt.Sprintf("bl-%d", time.Now().UnixNano())
	}
	return "bl-" + hex.EncodeToString(raw[:])
}
