// Vault reorganisation: preview what arr-style naming would do, then apply it
// as one all-or-nothing operation.
//
// The invariant everything else depends on is that every vault file still ends
// in ".<iso2>.mka": internal/naming owns the stem, [naming.VaultPath] is the
// only place the suffix is appended, and no route here can write a file name
// any other way.
//
// The apply protocol is filesystem two-phase with SQL compensation:
//
//	preflight  rebuild the plan, hash it, check jobs, sources, destinations,
//	           containment, cycles and devices — no mutation at all
//	phase A    mkdir -p the destination parents, remembering what was created
//	phase B    os.Rename every file, in plan order
//	phase C    ONE transaction: guarded UPDATEs plus one audit row per file
//	           and the run row
//
// A file moves only when the whole plan preflights clean. A partial move is a
// bug, not a fallback: a phase B failure renames everything back and returns
// 500 apply_failed; a phase C failure renames everything back too. Only when a
// rename-back itself fails does the database get reconciled to whatever is
// actually on disk, the run is marked needs_attention, and the response lists
// the paths to inspect (code manual_attention, logged at error level).
//
// Nothing here deletes media: the only os.Remove calls are for directories this
// request created and only while they are empty. No re-encode, no re-hash, no
// content rewrite — paths only.
package vaultapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Subject412/dubarr/backend/internal/naming"
	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
	"github.com/Subject412/dubarr/backend/internal/vaultpath"
)

const (
	// PlanMaxFiles bounds one plan. A plan is bounded by the vault's track
	// count and the UI renders all of it; 50k rows is ~10 MB of JSON, so a
	// bigger vault has to be scoped by media type first.
	PlanMaxFiles = 20000

	// planTTL is how long a preview's plan_id can be applied. Apply rebuilds
	// the plan and refuses with stale_plan when anything moved on.
	planTTL = 10 * time.Minute
)

// Refusal codes. The UI translates these; the text is for the log and for a
// non-UI client.
const (
	codeInvalidRequest  = "invalid_request"
	codeInvalidTemplate = "invalid_template"
	codeNameInvalid     = "name_invalid"
	codePlanTooLarge    = "plan_too_large"
	codeJobsRunning     = "jobs_running"
	codeConflict        = "conflict"
	codeStalePlan       = "stale_plan"
	codePathCycle       = "path_cycle"
	codePathEscape      = "path_escape"
	codeCrossDevice     = "cross_device"
	codeVaultNotSetUp   = "vault_not_configured"
	codeApplyFailed     = "apply_failed"
	codeManualAttention = "manual_attention"
	codeInternal        = "internal"
	codeServiceUnavail  = "unavailable"
	conflictSourceGone  = "source_missing"
	conflictDestExists  = "destination_exists"
	conflictDestDup     = "destination_duplicate"
	conflictDestParent  = "destination_parent"
)

// The closed reason vocabulary of a plan row. A move says which half of the
// path changed; a row that is not a move says why it stays put. The UI
// translates these and never parses prose.
const (
	reasonFolderAndStem = "folder_and_stem"
	reasonFolderMoved   = "folder_moved"
	reasonStemChanged   = "stem_changed"
	reasonUnchanged     = "unchanged"
	reasonPathShape     = "path_shape"
	reasonNoArrTarget   = string(vaultpath.FailureNoTarget)
	reasonOutsideRoots  = string(vaultpath.FailureOutsideRoots)
	// reasonMissingFile is a proven loss: the row resolved to a path and the
	// stat found nothing (or a non-regular file) there. Same spelling as the
	// language-tag preview. A relative row with no vault dir cannot be
	// resolved, so it is never claimed missing.
	reasonMissingFile = "missing_file"
)

// warningSharedFolder names two titles that project into one folder. It is a
// warning, never a conflict: sharing a folder is legal and exact file
// collisions are caught separately.
const warningSharedFolder = "shared_folder"

// organiseScope selects which archived tracks a plan covers.
type organiseScope struct {
	MediaType string  `json:"media_type"`
	IDs       []int64 `json:"ids"`
}

type previewRequest struct {
	Scope organiseScope `json:"scope"`
}

type applyRequest struct {
	PlanID  string `json:"plan_id"`
	Confirm bool   `json:"confirm"`
}

// PlanConflict is one name a plan cannot produce, with every track involved.
type PlanConflict struct {
	Kind        string  `json:"kind"`
	Destination string  `json:"destination"`
	TrackIDs    []int64 `json:"track_ids"`
}

// PlanFile is one row of the preview table. Source and Destination are
// vault-relative. A skipped row (no arr target, outside the roots, already in
// place) carries no destination; a path-shape rewrite carries the relative
// spelling it will store without moving the file.
type PlanFile struct {
	TrackID     int64   `json:"track_id"`
	MediaID     int64   `json:"media_id"`
	Source      string  `json:"source"`
	Destination string  `json:"destination"`
	Changed     bool    `json:"changed"`
	Skip        bool    `json:"skip"`
	Reason      string  `json:"reason"`
	Conflict    *string `json:"conflict"`
}

// PlanTitle is one title-level folder move, rendered as a group but executed
// per file. It is cosmetic: a sibling track with no arr target can stay behind.
type PlanTitle struct {
	MediaID    int64   `json:"media_id"`
	Title      string  `json:"title"`
	MediaType  string  `json:"media_type"`
	FromFolder string  `json:"from_folder"`
	ToFolder   string  `json:"to_folder"`
	TrackIDs   []int64 `json:"track_ids"`
	State      string  `json:"state"`
}

// PlanWarning is a non-blocking observation about the plan.
type PlanWarning struct {
	Kind     string  `json:"kind"`
	Folder   string  `json:"folder"`
	MediaIDs []int64 `json:"media_ids"`
}

// PlanImpact is the operator-facing summary of what an apply would touch.
type PlanImpact struct {
	Renamed   int `json:"renamed"`
	Unchanged int `json:"unchanged"`
	Skipped   int `json:"skipped"`
	// Missing counts rows whose stored file is proven gone. Such a row is
	// also counted in Skipped: it stays where it is because there is nothing
	// to move.
	Missing               int `json:"missing"`
	RewrittenPaths        int `json:"rewritten_paths"`
	JobsReferencingTracks int `json:"jobs_referencing_tracks"`
	// JobsBlocked is non-zero exactly when apply would be refused for a job in
	// analyzing/muxing. A held/queued job references tracks but cannot be
	// mid-mux, so it never blocks (#48).
	JobsBlocked int `json:"jobs_blocked"`
	// LibraryRowsAffected is 0 by construction: arr_library_cache points at
	// target videos, never at vault audio.
	LibraryRowsAffected int `json:"library_rows_affected"`
}

// PlanResponse is the preview payload. plan_id is absent when the plan carries
// any conflict, and when nothing is movable or rewritable.
type PlanResponse struct {
	PlanID    string         `json:"plan_id,omitempty"`
	ExpiresAt string         `json:"expires_at,omitempty"`
	Files     []PlanFile     `json:"files"`
	Titles    []PlanTitle    `json:"titles"`
	Warnings  []PlanWarning  `json:"warnings"`
	Conflicts []PlanConflict `json:"conflicts"`
	Impact    PlanImpact     `json:"impact"`
}

// RunResponse is the result of a completed apply.
type RunResponse struct {
	RunID     int64  `json:"run_id"`
	Status    string `json:"status"`
	FileCount int    `json:"file_count"`
	Renamed   int    `json:"renamed"`
	Unchanged int    `json:"unchanged"`
}

// RunFileRow is one audited file of a needs_attention run: the paths involved
// and the machine name of what happened to it. Result is the closed vocabulary
// (reconciled, failed), so the UI translates it and never parses prose.
type RunFileRow struct {
	SourcePath      string `json:"source_path"`
	DestinationPath string `json:"destination_path"`
	Result          string `json:"result"`
}

// RunRow is one audit run as the history table renders it.
type RunRow struct {
	ID         int64  `json:"id"`
	StartedAt  string `json:"started_at"`
	FinishedAt string `json:"finished_at,omitempty"`
	Status     string `json:"status"`
	PlanHash   string `json:"plan_hash"`
	FileCount  int    `json:"file_count"`
	Actor      string `json:"actor,omitempty"`
	Detail     string `json:"detail,omitempty"`
	// Files is populated ONLY for a needs_attention run, and only with the
	// audited files a human has to look at (reconciled, failed). The payload is
	// only interesting when a run did not finish cleanly, so an applied run
	// stays one row with no list. file_count is present for every run (#127).
	Files []RunFileRow `json:"files,omitempty"`
}

type runsResponse struct {
	Items []RunRow `json:"items"`
}

// organiseError is the refusal body. Kind carries the conflict's machine name
// (source_missing, destination_exists, ...) so the UI never parses the text.
type organiseError struct {
	Code    string   `json:"code"`
	Kind    string   `json:"kind,omitempty"`
	Stage   string   `json:"stage,omitempty"`
	Undone  bool     `json:"undone,omitempty"`
	Files   []string `json:"files,omitempty"`
	Count   int      `json:"count,omitempty"`
	Message string   `json:"error"`
}

// organiseFailure is a refusal that already knows its HTTP status and code.
type organiseFailure struct {
	status  int
	code    string
	kind    string
	stage   string
	undone  bool
	files   []string
	count   int
	message string
}

func (f *organiseFailure) Error() string { return f.message }

func (f *organiseFailure) write(w http.ResponseWriter) {
	writeJSON(w, f.status, organiseError{
		Code:    f.code,
		Kind:    f.kind,
		Stage:   f.stage,
		Undone:  f.undone,
		Files:   f.files,
		Count:   f.count,
		Message: f.message,
	})
}

func internalFailure(err error) *organiseFailure {
	slog.Error("vault organise: internal failure", "error", err)
	return &organiseFailure{
		status:  http.StatusInternalServerError,
		code:    codeInternal,
		message: "the vault reorganisation could not be planned",
	}
}

// planFile is the internal, already-resolved form of one row. source is absolute
// for every filesystem operation; destination is vault-relative and empty when
// the row is not a move. stored is the value the database holds (absolute for a
// legacy row), which is both the guarded UPDATE key and part of the plan hash.
type planFile struct {
	trackID   int64
	mediaID   int64
	mediaType string
	title     string
	stored    string
	source    string
	// name is the vault-relative name of source, derived through the canonical
	// vault root. It is empty for a legacy row that lives outside the vault.
	name string
	// displaySource is the vault-relative spelling served to the client (the
	// absolute stored path when it lies outside the vault and has no relative
	// form).
	displaySource string
	destination   string
	changed       bool
	skip          bool
	rewrite       bool
	reason        string
	size          int64
	mtimeNS       int64
	// currentFolder and projectedFolder are vault-relative and exist for the
	// title grouping; the leaf folder of currentFolder is not compared.
	currentFolder   string
	projectedFolder string
	titleFolder     string
}

// organisePlan is a previewed plan. It is the only state apply consumes, and it
// is deliberately disposable: the database and the filesystem are the record.
type organisePlan struct {
	hash     string
	scope    organiseScope
	cfg      namingConfig
	files    []planFile
	moves    []move
	rewrites []rewrite
	impact   PlanImpact
	expires  time.Time
}

// move is one file rename. source is absolute; destination is vault-relative
// and is what the database records. stored is the defended file_path the plan
// read.
type move struct {
	trackID     int64
	stored      string
	source      string
	destination string
}

// rewrite is a database-only path-shape conversion: the file is already at its
// projected path, only the stored spelling becomes relative.
type rewrite struct {
	trackID  int64
	stored   string
	relative string
}

// namingConfig is the parsed form of vault.naming plus the vault root and the
// library roots the projection reads.
type namingConfig struct {
	movie     naming.Template
	episode   naming.Template
	vaultDir  string
	vaultRoot string
	roots     []string
}

// planCache holds previewed plans for planTTL. It is a cache, not state:
// restarting the process loses it and loses nothing else.
type planCache struct {
	mu      sync.Mutex
	entries map[string]*organisePlan
}

func newPlanCache() *planCache {
	return &planCache{entries: make(map[string]*organisePlan)}
}

func (c *planCache) put(p *organisePlan) {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	// Swept on write: a preview is rare enough that the map never grows past
	// the number of plans a busy operator can produce in ten minutes.
	for key, entry := range c.entries {
		if now.After(entry.expires) {
			delete(c.entries, key)
		}
	}
	c.entries[p.hash] = p
}

func (c *planCache) get(id string) (*organisePlan, bool) {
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

func (c *planCache) drop(id string) {
	c.mu.Lock()
	delete(c.entries, id)
	c.mu.Unlock()
}

// handleOrganisePreview plans a rename for the scope and returns every row.
// It writes nothing: no directories, no files, no rows.
func (s *Service) handleOrganisePreview(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.DB == nil {
		writeError(w, http.StatusServiceUnavailable, "vault store is not configured")
		return
	}
	req, ferr := decodePreviewRequest(r)
	if ferr != nil {
		ferr.write(w)
		return
	}
	plan, ferr := s.buildPlan(r.Context(), req.Scope)
	if ferr != nil {
		ferr.write(w)
		return
	}

	resp := PlanResponse{
		Files:     make([]PlanFile, 0, len(plan.files)),
		Titles:    plan.titles(),
		Warnings:  plan.warnings(),
		Conflicts: plan.conflicts(),
		Impact:    plan.impact,
	}
	if resp.Conflicts == nil {
		resp.Conflicts = []PlanConflict{}
	}
	if resp.Titles == nil {
		resp.Titles = []PlanTitle{}
	}
	if resp.Warnings == nil {
		resp.Warnings = []PlanWarning{}
	}
	byTrack := make(map[int64]string, len(resp.Conflicts))
	for _, c := range resp.Conflicts {
		for _, id := range c.TrackIDs {
			if _, seen := byTrack[id]; !seen {
				byTrack[id] = c.Kind
			}
		}
	}
	for _, f := range plan.files {
		row := PlanFile{
			TrackID:     f.trackID,
			MediaID:     f.mediaID,
			Source:      f.displaySource,
			Destination: f.destination,
			Changed:     f.changed,
			Skip:        f.skip,
			Reason:      f.reason,
		}
		if kind, ok := byTrack[f.trackID]; ok {
			k := kind
			row.Conflict = &k
		}
		resp.Files = append(resp.Files, row)
	}

	if len(resp.Conflicts) == 0 && plan.applicable() {
		s.plans.put(plan)
		resp.PlanID = plan.hash
		resp.ExpiresAt = plan.expires.UTC().Format(time.RFC3339)
	}
	writeJSON(w, http.StatusOK, resp)
}

// handleOrganiseApply re-plans, re-checks everything, and only then moves files.
func (s *Service) handleOrganiseApply(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.DB == nil {
		writeError(w, http.StatusServiceUnavailable, "vault store is not configured")
		return
	}
	req, ferr := decodeApplyRequest(r)
	if ferr != nil {
		ferr.write(w)
		return
	}
	if !req.Confirm {
		(&organiseFailure{
			status:  http.StatusBadRequest,
			code:    codeInvalidRequest,
			message: "confirm must be true: applying a rename plan is an explicit operator action",
		}).write(w)
		return
	}

	// One apply at a time. A second concurrent apply waits here and then finds
	// its plan gone (or its hash stale), which is the documented behaviour.
	s.applyMu.Lock()
	defer s.applyMu.Unlock()

	cached, ok := s.plans.get(req.PlanID)
	if !ok {
		writeStalePlan(w)
		return
	}

	plan, ferr := s.buildPlan(r.Context(), cached.scope)
	if ferr != nil {
		ferr.write(w)
		return
	}
	// The TOCTOU guard: the same tuples (track, source, destination, size,
	// mtime) must still hash to the plan the operator was shown.
	if plan.hash != req.PlanID {
		writeStalePlan(w)
		return
	}
	if conflicts := plan.conflicts(); len(conflicts) > 0 {
		(&organiseFailure{
			status:  http.StatusConflict,
			code:    codeConflict,
			kind:    conflicts[0].Kind,
			message: conflictMessage(conflicts[0]),
			files:   []string{conflicts[0].Destination},
		}).write(w)
		return
	}
	if plan.impact.JobsBlocked > 0 {
		(&organiseFailure{
			status:  http.StatusConflict,
			code:    codeJobsRunning,
			count:   plan.impact.JobsBlocked,
			message: "a sync job is analysing or muxing right now; nothing was changed",
		}).write(w)
		return
	}
	if ferr := preflightApply(plan); ferr != nil {
		ferr.write(w)
		return
	}

	resp, ferr := s.runApply(r.Context(), plan)
	if ferr != nil {
		ferr.write(w)
		return
	}
	// A successfully applied plan is spent: its hash no longer describes the
	// vault, and the cache is not state.
	s.plans.drop(req.PlanID)
	writeJSON(w, http.StatusOK, resp)
}

// handleOrganiseRuns serves the audit history, newest first. It reads only the
// database, so a restart (which empties the plan cache) loses nothing.
func (s *Service) handleOrganiseRuns(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.DB == nil {
		writeError(w, http.StatusServiceUnavailable, "vault store is not configured")
		return
	}
	limit := 50
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 500 {
			(&organiseFailure{
				status:  http.StatusBadRequest,
				code:    codeInvalidRequest,
				message: "limit must be 1..500",
			}).write(w)
			return
		}
		limit = n
	}
	rows, err := s.store.ListOrganiseRuns(r.Context(), limit)
	if err != nil {
		internalFailure(err).write(w)
		return
	}
	items := make([]RunRow, 0, len(rows))
	attentionIDs := make([]int64, 0, len(rows))
	attentionAt := make(map[int64]int, len(rows))
	for _, row := range rows {
		items = append(items, RunRow{
			ID:         row.ID,
			StartedAt:  row.StartedAt,
			FinishedAt: row.FinishedAt,
			Status:     row.Status,
			PlanHash:   row.PlanHash,
			FileCount:  row.FileCount,
			Actor:      row.Actor,
			Detail:     row.Detail,
		})
		// Only a run that did not finish cleanly carries a file list (#127):
		// the ordinary applied row stays exactly one row, with file_count.
		if row.Status == store.OrganiseStatusNeedsAttention {
			attentionAt[row.ID] = len(items) - 1
			attentionIDs = append(attentionIDs, row.ID)
		}
	}
	if len(attentionIDs) > 0 {
		filesByRun, err := s.store.ListOrganiseFilesForRuns(r.Context(), attentionIDs)
		if err != nil {
			internalFailure(err).write(w)
			return
		}
		for runID, files := range filesByRun {
			at, ok := attentionAt[runID]
			if !ok || len(files) == 0 {
				continue
			}
			runFiles := make([]RunFileRow, 0, len(files))
			for _, f := range files {
				runFiles = append(runFiles, RunFileRow{
					SourcePath:      f.SourcePath,
					DestinationPath: f.DestinationPath,
					Result:          f.Result,
				})
			}
			items[at].Files = runFiles
		}
	}
	writeJSON(w, http.StatusOK, runsResponse{Items: items})
}

func writeStalePlan(w http.ResponseWriter) {
	(&organiseFailure{
		status:  http.StatusConflict,
		code:    codeStalePlan,
		message: "the vault changed since the preview; preview again",
	}).write(w)
}

func conflictMessage(c PlanConflict) string {
	switch c.Kind {
	case conflictDestDup:
		return "two files would get the same name; nothing was changed"
	case conflictDestExists:
		return "a name is already taken; nothing was changed"
	case conflictSourceGone:
		return "a track's file is missing from the vault; nothing was changed"
	}
	return "the plan cannot be applied; nothing was changed"
}

// buildPlan renders every in-scope track and checks the filesystem invariants
// that can be checked without mutating anything. It returns a failure (never a
// partially built plan) for a template, scope or size problem.
func (s *Service) buildPlan(ctx context.Context, scope organiseScope) (*organisePlan, *organiseFailure) {
	cfg, ferr := s.namingConfig(ctx)
	if ferr != nil {
		return nil, ferr
	}
	if scope.MediaType == "" {
		scope.MediaType = "all"
	}
	switch scope.MediaType {
	case "all", "movie", "series":
	default:
		return nil, &organiseFailure{
			status:  http.StatusBadRequest,
			code:    codeInvalidRequest,
			message: fmt.Sprintf("scope.media_type must be movie, series or all, not %q", scope.MediaType),
		}
	}

	rows, err := s.store.VaultTrackPlanRows(ctx, scope.MediaType, scope.IDs)
	if err != nil {
		return nil, internalFailure(err)
	}
	if len(rows) > PlanMaxFiles {
		return nil, &organiseFailure{
			status: http.StatusConflict,
			code:   codePlanTooLarge,
			count:  len(rows),
			message: fmt.Sprintf(
				"%d files is above the %d-file plan limit; scope the preview by media type",
				len(rows), PlanMaxFiles),
		}
	}

	plan := &organisePlan{
		scope:   scope,
		cfg:     cfg,
		files:   make([]planFile, 0, len(rows)),
		expires: time.Now().Add(planTTL),
	}

	for _, row := range rows {
		projected, expected, failure, rerr := projectRow(cfg, row)
		source, contained := vaultpath.ResolveWithin(cfg.vaultDir, row.FilePath)
		if !contained {
			// A relative stored path that leaves the vault is never read or
			// moved: refuse the whole plan rather than let apply pull a file
			// from outside into the vault.
			return nil, &organiseFailure{
				status:  http.StatusConflict,
				code:    codePathEscape,
				files:   []string{row.FilePath},
				message: fmt.Sprintf("track %d: the stored path leaves %s; nothing was changed", row.TrackID, cfg.vaultDir),
			}
		}
		name, inside := vaultName(cfg.vaultRoot, source)
		displaySource := name
		if !inside {
			// A legacy absolute row outside the vault has no relative
			// spelling; it keeps its stored path in the response and is moved
			// in when the projection says so.
			displaySource = filepath.Clean(row.FilePath)
		}

		f := planFile{
			trackID:       row.TrackID,
			mediaID:       row.MediaID,
			mediaType:     row.MediaType,
			title:         row.Title,
			stored:        row.FilePath,
			name:          name,
			source:        filepath.Clean(source),
			displaySource: displaySource,
		}
		// Read the bytes once. An empty stored path has nothing to stat; a
		// permission error is not a proven loss. A symlink or a directory at
		// the stored path is not an archived track, so it counts as missing —
		// the same rule Organise's preflight applies.
		missingFile := false
		if row.FilePath != "" {
			info, statErr := os.Lstat(f.source)
			switch {
			case errors.Is(statErr, os.ErrNotExist), statErr == nil && !info.Mode().IsRegular():
				missingFile = true
			case statErr == nil:
				// One stat per row feeds both the missing proof and the
				// size/mtime the plan hash covers.
				f.size = info.Size()
				f.mtimeNS = info.ModTime().UnixNano()
			}
		}
		// The actionable refusal wins over the missing proof: a row with no
		// arr target, outside the roots, or an invalid name keeps the reason
		// the operator can act on, even when its file is also gone.
		switch {
		case rerr != nil:
			return nil, &organiseFailure{
				status:  http.StatusConflict,
				code:    codeNameInvalid,
				message: fmt.Sprintf("track %d (%s): %v", row.TrackID, filepath.Base(row.FilePath), rerr),
				files:   []string{row.FilePath},
			}
		case failure != vaultpath.FailureNone:
			f.skip = true
			f.reason = string(failure)
		case missingFile:
			// A row whose file is gone has no placement to classify: it is
			// reported as missing and never offered as a move, counted
			// unchanged, or given a destination.
			f.skip = true
			f.reason = reasonMissingFile
			f.changed = false
			f.rewrite = false
		default:
			f.projectedFolder = projected.Folder
			f.titleFolder = projected.TitleFolder
			if inside {
				f.currentFolder = filepath.Dir(displaySource)
				if f.currentFolder == "." {
					f.currentFolder = ""
				}
			}
			f.reason, f.changed, f.rewrite = classifyPlacement(name, inside, row.FilePath, source, expected)
			if f.changed {
				f.destination = filepath.Clean(expected)
			} else if f.rewrite {
				// A path-shape conversion is a real (database-only) action: it
				// carries the relative destination so the hash covers it and
				// the operator sees the spelling that will be stored.
				f.destination = filepath.Clean(expected)
				plan.rewrites = append(plan.rewrites, rewrite{
					trackID:  row.TrackID,
					stored:   row.FilePath,
					relative: filepath.Clean(expected),
				})
			} else {
				f.skip = true
			}
		}
		plan.files = append(plan.files, f)
	}

	impact := PlanImpact{}
	ids := make([]int64, 0, len(plan.files))
	for _, f := range plan.files {
		ids = append(ids, f.trackID)
		if f.changed {
			impact.Renamed++
		}
		if f.skip {
			impact.Skipped++
		}
		if f.reason == reasonMissingFile {
			impact.Missing++
		}
		if f.reason == reasonUnchanged {
			impact.Unchanged++
		}
		if f.rewrite {
			impact.RewrittenPaths++
		}
	}
	counts, err := s.store.JobsInFlight(ctx, ids)
	if err != nil {
		return nil, internalFailure(err)
	}
	impact.JobsReferencingTracks = counts.Referencing
	impact.JobsBlocked = counts.Blocking
	plan.impact = impact

	plan.hash = hashPlan(plan.files)
	for _, f := range plan.files {
		if f.changed {
			plan.moves = append(plan.moves, move{
				trackID:     f.trackID,
				stored:      f.stored,
				source:      f.source,
				destination: f.destination,
			})
		}
	}
	return plan, nil
}

// applicable reports whether the plan is worth an id: something would move, or
// a path-shape rewrite would convert a stored row. A plan of only unchanged or
// untargeted rows writes nothing.
func (p *organisePlan) applicable() bool {
	return len(p.moves) > 0 || p.impact.RewrittenPaths > 0
}

// conflicts re-derives the plan's conflicts from the filesystem. It is called
// twice on purpose (preview renders them, apply refuses on them) so a file that
// appeared between the two cannot slip through.
//
// A skipped row never creates a conflict: a track with no arr target (or one
// outside the roots) is reported, not treated as a broken plan. Only rows that
// would move are checked, and the destination's relative spelling is what the
// operator sees.
func (p *organisePlan) conflicts() []PlanConflict {
	sources := make(map[string]int64, len(p.files))
	for _, f := range p.files {
		if !f.changed || f.name == "" {
			continue
		}
		sources[f.name] = f.trackID
	}

	byDestination := make(map[string][]int64)
	for _, f := range p.files {
		if !f.changed || f.skip {
			continue
		}
		byDestination[f.destination] = append(byDestination[f.destination], f.trackID)
	}

	var out []PlanConflict
	for destination, ids := range byDestination {
		if len(ids) > 1 {
			sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
			out = append(out, PlanConflict{Kind: conflictDestDup, Destination: destination, TrackIDs: ids})
		}
	}
	for _, f := range p.files {
		if f.skip {
			continue
		}
		info, err := os.Lstat(f.source)
		if err != nil || !info.Mode().IsRegular() {
			out = append(out, PlanConflict{Kind: conflictSourceGone, Destination: f.displaySource, TrackIDs: []int64{f.trackID}})
			continue
		}
		if !f.changed {
			continue
		}
		// A destination that is another planned track's source is a swap: the
		// only safe answer is path_cycle at apply, not "the name is taken".
		absoluteDestination := filepath.Join(p.cfg.vaultRoot, f.destination)
		if owner, ok := sources[f.destination]; ok && owner != f.trackID {
			continue
		}
		if _, err := os.Lstat(absoluteDestination); err == nil {
			out = append(out, PlanConflict{Kind: conflictDestExists, Destination: f.destination, TrackIDs: []int64{f.trackID}})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Destination < out[j].Destination
	})
	return out
}

// trackProjection is one row's canonical placement: the plan row, the rendered
// expected path, the projection failure, and the listing's location decision.
// Every reader of "where does this row belong" goes through projectionsByTrack
// so the listing, the maintenance previews and the compression rename cannot
// drift.
type trackProjection struct {
	Row           store.VaultTrackPlanRow
	Expected      string
	Failure       vaultpath.Failure
	NeedsOrganise bool
}

// projectionsByTrack projects every archived track once.
func (s *Service) projectionsByTrack(ctx context.Context, cfg namingConfig) (map[int64]trackProjection, *organiseFailure) {
	rows, err := s.store.VaultTrackPlanRows(ctx, "all", nil)
	if err != nil {
		return nil, internalFailure(err)
	}
	out := make(map[int64]trackProjection, len(rows))
	for _, row := range rows {
		_, expected, failure, perr := projectRow(cfg, row)
		p := trackProjection{Row: row, Failure: failure}
		switch {
		case perr != nil:
			// The Vault page renders an unrenderable name as needs_organise.
			p.NeedsOrganise = true
		case failure != vaultpath.FailureNone:
			// A row the projection cannot place is not "needs organise" for a
			// maintenance action: only a row with a canonical path that is not
			// at it is.
		default:
			p.Expected = expected
			p.NeedsOrganise = vaultpath.Locate(cfg.vaultDir, row.FilePath, expected, failure) ==
				vaultpath.LocationNeedsOrganise
		}
		out[row.TrackID] = p
	}
	return out, nil
}

// projectRow derives one row's projection: the arr folder, its rendered stem,
// and the failure that stops the derivation. A failure is data (the row is
// reported), not an error; only an unusable template is an error.
func projectRow(cfg namingConfig, row store.VaultTrackPlanRow) (vaultpath.Projection, string, vaultpath.Failure, error) {
	tr := naming.Track{
		Title:        row.Title,
		Year:         row.Year,
		Variant:      row.Variant,
		Codec:        row.Codec,
		Channels:     row.Channels,
		LangISO2:     row.LangISO2,
		EpisodeTitle: row.EpisodeTitle,
		TMDBID:       row.TMDBID,
		TVDBID:       row.TVDBID,
		IMDBID:       row.IMDBID,
	}
	if row.Season != nil {
		tr.Season = *row.Season
	}
	if row.Episode != nil {
		tr.Episode = *row.Episode
	}

	projected, failure := vaultpath.Folder(cfg.vaultDir, row.ArrTargetPath, row.ArrMediaFolderPath, cfg.roots)
	if failure != vaultpath.FailureNone {
		return vaultpath.Projection{}, "", failure, nil
	}
	expected, err := vaultpath.Expected(tr, row.MediaType, projected, cfg.movie, cfg.episode)
	if err != nil {
		return projected, "", failure, err
	}
	return projected, expected, failure, nil
}

// vaultRelative maps an absolute path to its cleaned vault-relative spelling.
// ok is false when the path is not inside the vault (a legacy row pointing
// somewhere else).
func vaultRelative(vaultDir, path string) (string, bool) {
	rel, err := filepath.Rel(vaultDir, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return filepath.Clean(rel), true
}

// vaultName is the vault-relative name of abs, derived through the canonical
// root. ok is false for a legacy row that lives outside the vault.
func vaultName(root, abs string) (string, bool) {
	resolved, err := resolvePath(abs)
	if err != nil {
		return "", false
	}
	return vaultRelative(root, resolved)
}

// classifyPlacement decides whether the stored row is already at the projected
// path, and if not which half of the path differs. name is the vault-relative
// spelling of source (see vaultName) and inside says whether it has one. A
// legacy absolute row that is already in place is a path-shape rewrite: the
// file does not move, only its stored spelling changes.
func classifyPlacement(name string, inside bool, stored, source, expected string) (reason string, changed, rewrite bool) {
	if inside && filepath.Clean(name) == filepath.Clean(expected) {
		if filepath.IsAbs(stored) {
			return reasonPathShape, false, true
		}
		return reasonUnchanged, false, false
	}
	sameFolder := inside && filepath.Dir(name) == filepath.Dir(filepath.Clean(expected))
	sameStem := filepath.Base(source) == filepath.Base(expected)
	switch {
	case !sameFolder && !sameStem:
		return reasonFolderAndStem, true, false
	case !sameFolder:
		return reasonFolderMoved, true, false
	default:
		return reasonStemChanged, true, false
	}
}

// titles groups folder-level moves by title for display. A group is cosmetic:
// a sibling track with no arr target can stay behind, so the group is never
// atomic. A stem-only change is not a folder move and gets no group.
func (p *organisePlan) titles() []PlanTitle {
	type key struct {
		mediaID int64
		from    string
		to      string
	}
	order := make([]key, 0, len(p.files))
	groups := make(map[key]*PlanTitle, len(p.files))
	folderAndStem := make(map[key]bool, len(p.files))

	for _, f := range p.files {
		if !f.changed || (f.reason != reasonFolderMoved && f.reason != reasonFolderAndStem) {
			continue
		}
		k := key{mediaID: f.mediaID, from: f.currentFolder, to: f.projectedFolder}
		group, ok := groups[k]
		if !ok {
			order = append(order, k)
			group = &PlanTitle{
				MediaID:    f.mediaID,
				Title:      f.title,
				MediaType:  f.mediaType,
				FromFolder: f.currentFolder,
				ToFolder:   f.projectedFolder,
				State:      reasonFolderMoved,
			}
			groups[k] = group
		}
		group.TrackIDs = append(group.TrackIDs, f.trackID)
		if f.reason == reasonFolderAndStem {
			folderAndStem[k] = true
		}
	}

	out := make([]PlanTitle, 0, len(order))
	for _, k := range order {
		group := groups[k]
		if folderAndStem[k] {
			group.State = reasonFolderAndStem
		}
		out = append(out, *group)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].MediaID != out[j].MediaID {
			return out[i].MediaID < out[j].MediaID
		}
		if out[i].FromFolder != out[j].FromFolder {
			return out[i].FromFolder < out[j].FromFolder
		}
		return out[i].ToFolder < out[j].ToFolder
	})
	return out
}

// warnings reports the non-blocking observations a plan raises: right now only
// two distinct titles projecting into one folder (legal, but worth saying).
func (p *organisePlan) warnings() []PlanWarning {
	media := make(map[string]map[int64]struct{})
	for _, f := range p.files {
		if f.titleFolder == "" {
			continue
		}
		if media[f.titleFolder] == nil {
			media[f.titleFolder] = make(map[int64]struct{})
		}
		media[f.titleFolder][f.mediaID] = struct{}{}
	}

	folders := make([]string, 0, len(media))
	for folder, ids := range media {
		if len(ids) > 1 {
			folders = append(folders, folder)
		}
	}
	sort.Strings(folders)

	out := make([]PlanWarning, 0, len(folders))
	for _, folder := range folders {
		ids := make([]int64, 0, len(media[folder]))
		for id := range media[folder] {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
		out = append(out, PlanWarning{Kind: warningSharedFolder, Folder: folder, MediaIDs: ids})
	}
	return out
}

// hashPlan is sha256 over the sorted tuple list (track_id, stored source,
// relative destination, size, mtime_ns) — the TOCTOU guard apply re-derives.
// Every row is covered, skipped rows included, so a target that appears between
// preview and apply changes the hash instead of slipping past the plan.
func hashPlan(files []planFile) string {
	lines := make([]string, 0, len(files))
	for _, f := range files {
		lines = append(lines, fmt.Sprintf("%d\x00%s\x00%s\x00%d\x00%d",
			f.trackID, f.stored, f.destination, f.size, f.mtimeNS))
	}
	sort.Strings(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// namingConfig reads the templates, the vault root and the configured media
// roots. A template that no longer validates is refused here rather than
// half-applied: settings refuses such a write, but a hand-edited row is still
// possible.
func (s *Service) namingConfig(ctx context.Context) (namingConfig, *organiseFailure) {
	var cfg namingConfig
	if s.settings == nil {
		return cfg, &organiseFailure{
			status:  http.StatusServiceUnavailable,
			code:    codeServiceUnavail,
			message: "settings are not configured",
		}
	}

	section := settings.VaultNaming{
		MovieTemplate:   settings.DefaultMovieTemplate,
		EpisodeTemplate: settings.DefaultEpisodeTemplate,
	}
	if raw, ok, err := s.settings.Get(ctx, settings.KeyVaultNaming); err != nil {
		return cfg, internalFailure(err)
	} else if ok {
		if err := json.Unmarshal(raw, &section); err != nil {
			return cfg, &organiseFailure{
				status:  http.StatusConflict,
				code:    codeInvalidTemplate,
				message: fmt.Sprintf("%s is not readable: %v", settings.KeyVaultNaming, err),
			}
		}
	}

	for _, field := range []struct {
		name string
		raw  string
		dst  *naming.Template
	}{
		{"movie_template", section.MovieTemplate, &cfg.movie},
		{"episode_template", section.EpisodeTemplate, &cfg.episode},
	} {
		if strings.TrimSpace(field.raw) == "" {
			return cfg, &organiseFailure{
				status:  http.StatusConflict,
				code:    codeInvalidTemplate,
				message: fmt.Sprintf("%s.%s is empty", settings.KeyVaultNaming, field.name),
			}
		}
		tmpl, err := naming.Parse(field.raw)
		if err != nil {
			return cfg, &organiseFailure{
				status:  http.StatusConflict,
				code:    codeInvalidTemplate,
				message: fmt.Sprintf("%s.%s: %v", settings.KeyVaultNaming, field.name, err),
			}
		}
		*field.dst = tmpl
	}

	var paths settings.StoragePaths
	if raw, ok, err := s.settings.Get(ctx, settings.KeyStoragePaths); err != nil {
		return cfg, internalFailure(err)
	} else if ok {
		if err := json.Unmarshal(raw, &paths); err != nil {
			return cfg, &organiseFailure{
				status:  http.StatusConflict,
				code:    codeVaultNotSetUp,
				message: fmt.Sprintf("%s is not readable: %v", settings.KeyStoragePaths, err),
			}
		}
	}
	if strings.TrimSpace(paths.VaultDir) == "" {
		return cfg, &organiseFailure{
			status:  http.StatusConflict,
			code:    codeVaultNotSetUp,
			message: "storage.paths.vault_dir is not configured",
		}
	}
	cfg.vaultDir = paths.VaultDir
	root, err := filepath.EvalSymlinks(paths.VaultDir)
	if err != nil {
		return cfg, &organiseFailure{
			status:  http.StatusConflict,
			code:    codeVaultNotSetUp,
			message: fmt.Sprintf("the vault folder %s is not usable: %v", paths.VaultDir, err),
		}
	}
	cfg.vaultRoot = root
	// The projection's roots are the arr's, as the mirror recorded them
	// (ADR-0025): no network call in a job path. A failed read is a refusal —
	// planning moves against an unknown root list would project every row
	// outside the library.
	roots, err := s.store.DistinctLibraryRoots(ctx)
	if err != nil {
		return cfg, internalFailure(err)
	}
	cfg.roots = roots
	return cfg, nil
}

// preflightApply re-checks every invariant that needs the filesystem, before a
// single byte moves. Any failure means nothing was changed.
func preflightApply(plan *organisePlan) *organiseFailure {
	root := plan.cfg.vaultRoot
	sources := make(map[string]int64, len(plan.files))
	for _, f := range plan.files {
		if !f.changed || f.name == "" {
			continue
		}
		sources[f.name] = f.trackID
	}

	seenDestination := make(map[string]int64, len(plan.moves))
	for _, m := range plan.moves {
		destination := filepath.Join(root, m.destination)
		// Containment: the destination must stay inside the vault root, after
		// both sides are resolved, so neither a symlinked VAULT_DIR nor a
		// symlinked folder inside it can redirect a file out of the vault.
		resolved, err := resolvePath(destination)
		if err != nil {
			return &organiseFailure{
				status:  http.StatusConflict,
				code:    codeConflict,
				kind:    conflictDestParent,
				files:   []string{m.destination},
				message: fmt.Sprintf("the destination %s cannot be resolved: %v; nothing was changed", m.destination, err),
			}
		}
		rel, err := filepath.Rel(root, resolved)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return &organiseFailure{
				status:  http.StatusConflict,
				code:    codePathEscape,
				files:   []string{m.destination},
				message: fmt.Sprintf("%s is outside %s; nothing was changed", m.destination, plan.cfg.vaultDir),
			}
		}

		sourceInfo, err := os.Lstat(m.source)
		if err != nil || !sourceInfo.Mode().IsRegular() {
			return &organiseFailure{
				status:  http.StatusConflict,
				code:    codeConflict,
				kind:    conflictSourceGone,
				files:   []string{m.stored},
				message: "a track's file is missing from the vault; nothing was changed",
			}
		}

		if other, dup := seenDestination[destination]; dup {
			return &organiseFailure{
				status:  http.StatusConflict,
				code:    codeConflict,
				kind:    conflictDestDup,
				files:   []string{m.destination},
				message: fmt.Sprintf("tracks %d and %d would get the same name; nothing was changed", other, m.trackID),
			}
		}
		seenDestination[destination] = m.trackID

		// A destination that is another track's source is a swap. audio_tracks
		// .file_path is UNIQUE, so it cannot be done in one pass — refuse.
		if owner, ok := sources[m.destination]; ok && owner != m.trackID {
			return &organiseFailure{
				status:  http.StatusConflict,
				code:    codePathCycle,
				files:   []string{m.destination},
				message: "the new names would swap two files; nothing was changed — adjust the pattern",
			}
		}

		if _, err := os.Lstat(destination); err == nil {
			return &organiseFailure{
				status:  http.StatusConflict,
				code:    codeConflict,
				kind:    conflictDestExists,
				files:   []string{m.destination},
				message: "a name is already taken; nothing was changed",
			}
		}

		// Same device: a rename across filesystems would fail halfway (EXDEV is
		// only discoverable by trying, so the device numbers are compared).
		parent := filepath.Dir(destination)
		existingParent, err := nearestExistingDir(parent)
		if err != nil {
			return &organiseFailure{
				status:  http.StatusConflict,
				code:    codeConflict,
				kind:    conflictDestParent,
				files:   []string{m.destination},
				message: fmt.Sprintf("the destination folder %s is not usable: %v", parent, err),
			}
		}
		if !sameDevice(sourceInfo, existingParent) {
			return &organiseFailure{
				status:  http.StatusConflict,
				code:    codeCrossDevice,
				files:   []string{m.destination},
				message: "the destination is on a different filesystem; nothing was changed",
			}
		}
	}
	return nil
}

// resolvePath returns the canonical form of path, resolving every symlink in
// the deepest ancestor that exists. A plan's destination usually does not exist
// yet (phase A creates the destination parent), so EvalSymlinks on the whole
// path is not enough — and a VAULT_DIR that is itself a symlink must still
// compare equal against the paths built from it.
func resolvePath(path string) (string, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err == nil {
		return resolved, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	parent := filepath.Dir(path)
	if parent == path {
		return "", err
	}
	resolvedParent, err := resolvePath(parent)
	if err != nil {
		return "", err
	}
	return filepath.Join(resolvedParent, filepath.Base(path)), nil
}

// nearestExistingDir walks up from dir to the first path that exists, so the
// device and writability of a folder that has yet to be created can be checked
// before phase A.
func nearestExistingDir(dir string) (os.FileInfo, error) {
	for {
		info, err := os.Stat(dir)
		if err == nil {
			if !info.IsDir() {
				return nil, errors.New("not a directory")
			}
			return info, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return nil, err
		}
		dir = parent
	}
}

func sameDevice(a, b os.FileInfo) bool {
	sa, ok := a.Sys().(*syscall.Stat_t)
	if !ok {
		return true
	}
	sb, ok := b.Sys().(*syscall.Stat_t)
	if !ok {
		return true
	}
	return sa.Dev == sb.Dev
}

// runApply performs the two-phase apply and its compensation. Rewrites are
// database-only and need no phase A or B.
func (s *Service) runApply(ctx context.Context, plan *organisePlan) (RunResponse, *organiseFailure) {
	if len(plan.moves) == 0 && plan.impact.RewrittenPaths == 0 {
		runID, err := s.recordRun(ctx, plan, nil, store.OrganiseStatusApplied, "no changes")
		if err != nil {
			return RunResponse{}, internalFailure(err)
		}
		return RunResponse{
			RunID:     runID,
			Status:    store.OrganiseStatusApplied,
			FileCount: 0,
			Unchanged: plan.impact.Unchanged,
		}, nil
	}

	created, ferr := ensureDirs(plan.moves, plan.cfg.vaultRoot)
	if ferr != nil {
		removeEmptyDirs(created)
		return RunResponse{}, ferr
	}

	// Phase B — rename. Every rename is undone, in reverse, on the first error.
	renamed := make([]move, 0, len(plan.moves))
	for _, m := range plan.moves {
		if err := s.renamer()(m.source, filepath.Join(plan.cfg.vaultRoot, m.destination)); err != nil {
			undone, ok := s.undoRenames(renamed, plan.cfg.vaultRoot)
			if !ok {
				return s.reconcile(ctx, plan, renamed, plan.moves[len(renamed):], fmt.Sprintf("stage=rename: %v", err))
			}
			removeEmptyDirs(created)
			detail := fmt.Sprintf("stage=rename: %v", err)
			s.recordRolledBack(ctx, plan, renamed, detail)
			return RunResponse{}, &organiseFailure{
				status:  http.StatusInternalServerError,
				code:    codeApplyFailed,
				stage:   "rename",
				undone:  undone,
				files:   []string{m.stored},
				message: fmt.Sprintf("renaming %s failed and the earlier renames were undone: %v", filepath.Base(m.source), err),
			}
		}
		renamed = append(renamed, m)
	}

	// Phase C — SQL, one transaction. The WHERE file_path = source guard is what
	// makes a concurrent apply (or a changed row) abort instead of overwrite.
	runID, err := s.commitPaths(ctx, plan, renamed)
	if err != nil {
		undone, ok := s.undoRenames(renamed, plan.cfg.vaultRoot)
		if !ok {
			return s.reconcile(ctx, plan, renamed, nil, fmt.Sprintf("stage=sql: %v", err))
		}
		removeEmptyDirs(created)
		detail := fmt.Sprintf("stage=sql: %v", err)
		s.recordRolledBack(ctx, plan, renamed, detail)
		return RunResponse{}, &organiseFailure{
			status:  http.StatusInternalServerError,
			code:    codeApplyFailed,
			stage:   "sql",
			undone:  undone,
			message: fmt.Sprintf("recording the new paths failed and every rename was undone: %v", err),
		}
	}

	return RunResponse{
		RunID:     runID,
		Status:    store.OrganiseStatusApplied,
		FileCount: len(renamed),
		Renamed:   len(renamed),
		Unchanged: plan.impact.Unchanged,
	}, nil
}

// renamer returns the rename function (os.Rename unless a test swapped it).
func (s *Service) renamer() func(string, string) error {
	if s.renameFile != nil {
		return s.renameFile
	}
	return os.Rename
}

// ensureDirs creates every destination parent, recording only the directories
// this call created so an undo can remove exactly those.
func ensureDirs(moves []move, vaultRoot string) ([]string, *organiseFailure) {
	created := make([]string, 0, len(moves))
	for _, m := range moves {
		parent := filepath.Dir(filepath.Join(vaultRoot, m.destination))
		if err := mkdirAll(parent, &created); err != nil {
			return created, &organiseFailure{
				status:  http.StatusInternalServerError,
				code:    codeApplyFailed,
				stage:   "mkdir",
				undone:  true,
				files:   []string{m.destination},
				message: fmt.Sprintf("creating %s failed; nothing was changed: %v", parent, err),
			}
		}
	}
	return created, nil
}

// mkdirAll creates dir and any missing parents, appending every directory it
// actually created to created (outermost first).
func mkdirAll(dir string, created *[]string) error {
	var missing []string
	current := dir
	for {
		info, err := os.Stat(current)
		if err == nil {
			if !info.IsDir() {
				return fmt.Errorf("%s is not a directory", current)
			}
			break
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		missing = append(missing, current)
		parent := filepath.Dir(current)
		if parent == current {
			break
		}
		current = parent
	}
	for i := len(missing) - 1; i >= 0; i-- {
		if err := os.Mkdir(missing[i], 0o755); err != nil {
			if errors.Is(err, os.ErrExist) {
				continue
			}
			return err
		}
		*created = append(*created, missing[i])
	}
	return nil
}

// undoRenames renames the applied moves back, newest first. ok is false when at
// least one rename could not be undone, which is the only path to reconcile.
func (s *Service) undoRenames(done []move, vaultRoot string) (undone bool, ok bool) {
	ok = true
	for i := len(done) - 1; i >= 0; i-- {
		destination := filepath.Join(vaultRoot, done[i].destination)
		if err := s.renamer()(destination, done[i].source); err != nil {
			slog.Error("vault organise: rename-back failed",
				"track_id", done[i].trackID,
				"from", done[i].destination,
				"to", done[i].source,
				"error", err)
			ok = false
		}
	}
	return ok, ok
}

// removeEmptyDirs removes directories this request created, deepest first, and
// only when they are empty (os.Remove refuses a non-empty directory).
func removeEmptyDirs(created []string) {
	for i := len(created) - 1; i >= 0; i-- {
		if err := os.Remove(created[i]); err != nil && !errors.Is(err, os.ErrNotExist) {
			// A non-empty directory is not an error: another file landed there.
			continue
		}
	}
}

// commitPaths is phase C: guarded path updates, the media hint refresh and the
// audit rows, in one transaction. A zero-row UPDATE aborts it
// (store.ErrTrackPathChanged). A path-shape rewrite is a database-only change:
// it writes no vault_organise_files row, and the run's file_count stays a count
// of moved files.
func (s *Service) commitPaths(ctx context.Context, plan *organisePlan, moves []move) (int64, error) {
	tx, err := s.store.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op once committed

	// BEGIN IMMEDIATE equivalent: the first statement is the one that takes the
	// write lock, instead of upgrading a deferred read lock later (an upgrade
	// under a concurrent writer fails with SQLITE_BUSY instead of waiting).
	if _, err := tx.ExecContext(ctx, `UPDATE audio_tracks SET file_path = file_path WHERE id < 0`); err != nil {
		return 0, fmt.Errorf("acquire the write lock: %w", err)
	}

	updates := make([]store.TrackPathUpdate, 0, len(moves)+len(plan.rewrites))
	files := make([]store.OrganiseFileRecord, 0, len(moves))
	for _, m := range moves {
		updates = append(updates, store.TrackPathUpdate{
			TrackID: m.trackID,
			From:    m.stored,
			To:      m.destination,
		})
		files = append(files, store.OrganiseFileRecord{
			TrackID:         m.trackID,
			SourcePath:      m.stored,
			DestinationPath: m.destination,
			Result:          store.OrganiseResultRenamed,
		})
	}
	for _, r := range plan.rewrites {
		updates = append(updates, store.TrackPathUpdate{
			TrackID: r.trackID,
			From:    r.stored,
			To:      r.relative,
		})
	}
	// Deterministic order so two applies over the same plan take the same locks
	// in the same order.
	sort.Slice(updates, func(i, j int) bool { return updates[i].TrackID < updates[j].TrackID })
	if err := store.UpdateTrackPathsTx(ctx, tx, updates); err != nil {
		return 0, err
	}

	if err := store.UpdateVaultMediaFoldersTx(ctx, tx, plan.mediaHints()); err != nil {
		return 0, err
	}

	runID, err := store.InsertOrganiseRunTx(ctx, tx, store.OrganiseRunRecord{
		PlanHash:  plan.hash,
		FileCount: len(moves),
		Status:    store.OrganiseStatusApplied,
		Detail:    "template_change",
		Files:     files,
	})
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit: %w", err)
	}
	return runID, nil
}

// mediaHints is the relative title-folder hint per media, derived from the same
// projection the destinations came from. It is sorted by media id so the write
// order is deterministic. A media whose projection failed contributes nothing:
// the old hint is the best information there is.
func (p *organisePlan) mediaHints() []store.VaultMediaFolderUpdate {
	folderByMedia := make(map[int64]string, len(p.files))
	for _, f := range p.files {
		if f.titleFolder == "" {
			continue
		}
		if _, seen := folderByMedia[f.mediaID]; !seen {
			folderByMedia[f.mediaID] = f.titleFolder
		}
	}
	ids := make([]int64, 0, len(folderByMedia))
	for id := range folderByMedia {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	out := make([]store.VaultMediaFolderUpdate, 0, len(ids))
	for _, id := range ids {
		out = append(out, store.VaultMediaFolderUpdate{MediaID: id, Folder: folderByMedia[id]})
	}
	return out
}

// recordRun writes an audit run in its own transaction. A failure to audit is
// logged but must not hide the outcome from the operator.
func (s *Service) recordRun(ctx context.Context, plan *organisePlan, files []store.OrganiseFileRecord, status, detail string) (int64, error) {
	runID, err := s.store.InsertOrganiseRun(ctx, store.OrganiseRunRecord{
		PlanHash:  plan.hash,
		FileCount: len(files),
		Status:    status,
		Detail:    detail,
		Files:     files,
	})
	if err != nil {
		slog.Error("vault organise: could not write the audit run", "status", status, "error", err)
	}
	return runID, err
}

// recordRolledBack audits a failed apply whose renames were fully undone.
func (s *Service) recordRolledBack(ctx context.Context, plan *organisePlan, renamed []move, detail string) {
	files := make([]store.OrganiseFileRecord, 0, len(plan.moves))
	done := make(map[int64]bool, len(renamed))
	for _, m := range renamed {
		done[m.trackID] = true
	}
	for _, m := range plan.moves {
		result := store.OrganiseResultFailed
		if done[m.trackID] {
			result = store.OrganiseResultRenamedBack
		}
		files = append(files, store.OrganiseFileRecord{
			TrackID:         m.trackID,
			SourcePath:      m.stored,
			DestinationPath: m.destination,
			Result:          result,
		})
	}
	if _, err := s.recordRun(ctx, plan, files, store.OrganiseStatusRolledBack, detail); err != nil {
		slog.Error("vault organise: rolled_back run was not recorded", "error", err)
	}
}

// reconcile is the last resort: the renames could not be undone, so the
// database is pointed at whatever is actually on disk and the operator is told
// loudly which paths to inspect. It never deletes or rewrites a file.
//
// attempted are the moves this apply actually made; untouched are the planned
// moves that never started, which are audited as failed because nothing moved
// them and nothing is in doubt about them.
func (s *Service) reconcile(ctx context.Context, plan *organisePlan, attempted, untouched []move, detail string) (RunResponse, *organiseFailure) {
	files := make([]store.OrganiseFileRecord, 0, len(attempted)+len(untouched))
	inspect := make([]string, 0, len(attempted))

	for _, m := range attempted {
		result := store.OrganiseResultFailed
		absoluteDestination := filepath.Join(plan.cfg.vaultRoot, m.destination)
		actual := m.source
		if _, err := os.Lstat(absoluteDestination); err == nil {
			// The file is at its destination: the database follows the disk.
			// The stored value is vault-relative, the filesystem value is not.
			actual = absoluteDestination
			current, pathErr := s.store.TrackPath(ctx, m.trackID)
			switch {
			case pathErr != nil:
				slog.Error("vault organise: reconcile could not read the track path",
					"track_id", m.trackID, "error", pathErr)
			case current != m.destination:
				if err := s.updateTrackPath(ctx, m.trackID, current, m.destination); err != nil {
					slog.Error("vault organise: reconcile could not update the track path",
						"track_id", m.trackID, "error", err)
				} else {
					result = store.OrganiseResultReconciled
				}
			default:
				result = store.OrganiseResultReconciled
			}
		} else if _, err := os.Lstat(m.source); err == nil {
			// The rename-back worked for this file.
			result = store.OrganiseResultRenamedBack
		}
		if result != store.OrganiseResultRenamedBack {
			inspect = append(inspect, actual)
		}
		files = append(files, store.OrganiseFileRecord{
			TrackID:         m.trackID,
			SourcePath:      m.stored,
			DestinationPath: m.destination,
			Result:          result,
		})
	}

	for _, m := range untouched {
		if _, err := os.Lstat(filepath.Join(plan.cfg.vaultRoot, m.destination)); err == nil {
			// Nothing should be at the destination of a move never made.
			inspect = append(inspect, m.destination)
		}
		files = append(files, store.OrganiseFileRecord{
			TrackID:         m.trackID,
			SourcePath:      m.stored,
			DestinationPath: m.destination,
			Result:          store.OrganiseResultFailed,
		})
	}

	runID, runErr := s.recordRun(ctx, plan, files, store.OrganiseStatusNeedsAttention, detail)
	if runErr == nil {
		s.plans.drop(plan.hash)
	}
	slog.Error("vault organise: apply failed and could not be undone; the database now reflects the files on disk",
		"run_id", runID, "files", inspect)

	return RunResponse{RunID: runID, Status: store.OrganiseStatusNeedsAttention, FileCount: len(files)}, &organiseFailure{
		status:  http.StatusInternalServerError,
		code:    codeManualAttention,
		files:   inspect,
		message: "the rename partly failed and could not be undone; the library now reflects the files on disk — check these paths",
	}
}

// updateTrackPath writes one reconciled path, guarded on the value it read.
func (s *Service) updateTrackPath(ctx context.Context, trackID int64, from, to string) error {
	tx, err := s.store.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no-op once committed
	if err := store.UpdateTrackPathsTx(ctx, tx, []store.TrackPathUpdate{{TrackID: trackID, From: from, To: to}}); err != nil {
		return err
	}
	return tx.Commit()
}

func decodePreviewRequest(r *http.Request) (previewRequest, *organiseFailure) {
	var req previewRequest
	if err := decodeBody(r, &req); err != nil {
		return req, &organiseFailure{status: http.StatusBadRequest, code: codeInvalidRequest, message: err.Error()}
	}
	return req, nil
}

func decodeApplyRequest(r *http.Request) (applyRequest, *organiseFailure) {
	var req applyRequest
	if err := decodeBody(r, &req); err != nil {
		return req, &organiseFailure{status: http.StatusBadRequest, code: codeInvalidRequest, message: err.Error()}
	}
	if strings.TrimSpace(req.PlanID) == "" {
		return req, &organiseFailure{status: http.StatusBadRequest, code: codeInvalidRequest, message: "plan_id is required"}
	}
	return req, nil
}

// decodeBody reads one small JSON object. An empty body is an empty object, so
// a preview of everything needs no payload.
func decodeBody(r *http.Request, dst any) error {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("could not read the request body: %w", err)
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return nil
	}
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("invalid request body: %w", err)
	}
	return nil
}
