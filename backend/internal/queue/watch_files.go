package queue

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/Subject412/dubarr/backend/internal/gate"
	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
	"github.com/Subject412/dubarr/backend/internal/watch"
)

// WatchFileCandidate is the import_queue row attached to one watch-folder file.
// Its ID is the candidate the existing approve/reject/match routes act on.
//
// MatchState/MatchReason/MatchBlocker are populated only for a pending_approval
// row, using the same projection and derivation as GET /api/queue, so they
// answer "would approve accept this row". For every other status they stay
// empty: that row is not approvable and its match is not being re-derived.
type WatchFileCandidate struct {
	ID     int64  `json:"id"`
	Status string `json:"status"`
	// Matched reports whether the row carries an arr library identity.
	Matched bool `json:"matched"`
	// MatchState/MatchReason/MatchBlocker are the approve-readiness verdict,
	// pending rows only.
	MatchState   string `json:"match_state"`
	MatchReason  string `json:"match_reason"`
	MatchBlocker string `json:"match_blocker"`

	LibraryTitle  string `json:"library_title"`
	Year          int    `json:"year"`
	MediaType     string `json:"media_type"`
	SeasonNumber  *int   `json:"season_number"`
	EpisodeNumber *int   `json:"episode_number"`
	// TargetFilename is the basename of the matched target file. The mirror has
	// no separate target title, so this is the truthful display label.
	TargetFilename  string `json:"target_filename"`
	TargetPath      string `json:"target_path"`
	ParseConfidence string `json:"parse_confidence,omitempty"`
}

// WatchFileItem is one file currently in the Watch Folder. Candidate is nil
// when the scanner has not recorded the file yet (the stability gate has not
// settled it), or when no row exists for it.
type WatchFileItem struct {
	Path       string              `json:"path"`
	Filename   string              `json:"filename"`
	FileSize   int64               `json:"file_size"`
	ModifiedAt string              `json:"modified_at"`
	Candidate  *WatchFileCandidate `json:"candidate"`
}

// WatchFilesResponse is the disk-driven donor listing. Configured is false when
// storage.paths.watch_dir is blank; ScanError is a human sentence for a
// configured-but-unreadable root or a per-file warning, and never makes the
// request fail.
type WatchFilesResponse struct {
	WatchDir   string          `json:"watch_dir"`
	Configured bool            `json:"configured"`
	ScanError  string          `json:"scan_error"`
	Items      []WatchFileItem `json:"items"`
}

// handleWatchFiles lists every supported media file currently under the
// configured watch folder and attaches its import_queue candidate when one
// exists.
//
// The listing is a read: it walks the disk once and issues one SELECT for the
// candidate map. It never scans, records, updates or deletes a row, so a file
// whose row is gone still appears (as not picked up) and a ghost row whose file
// is gone is absent by construction (rendering is keyed by the walk).
func (s *Service) handleWatchFiles(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.DB == nil {
		writeError(w, http.StatusServiceUnavailable, "queue store is not configured")
		return
	}

	watchDir, err := s.watchDir(r)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read the watch folder setting")
		return
	}
	resp := WatchFilesResponse{WatchDir: watchDir, Items: []WatchFileItem{}}
	if watchDir == "" {
		writeJSON(w, http.StatusOK, resp)
		return
	}
	resp.Configured = true

	files, warnings, err := watch.ListFiles(r.Context(), watchDir)
	if err != nil {
		// A malformed or unreachable watch folder is a state the page explains,
		// not a broken API: 200 with the sentence and no items.
		resp.ScanError = fmt.Sprintf("could not read the watch folder: %v", err)
		writeJSON(w, http.StatusOK, resp)
		return
	}
	if len(warnings) > 0 {
		resp.ScanError = scanWarning(warnings)
	}

	rows, err := s.store.ListImportCandidates(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read the donor queue")
		return
	}
	// import_queue.source_file_path is UNIQUE, so at most one row can key a
	// canonical path. Rows for paths that no longer exist are simply never
	// looked up: the walk decides what is rendered.
	byPath := make(map[string]store.ImportCandidateSummary, len(rows))
	for _, row := range rows {
		byPath[row.SourceFilePath] = row
	}

	// The gate rule is read once for the whole response, exactly like
	// GET /api/queue: one settings snapshot, no per-file settings read.
	patterns := DonorPatterns()
	gateRule := s.currentGateRule(r.Context())

	items := make([]WatchFileItem, 0, len(files))
	for _, file := range files {
		item := WatchFileItem{
			Path:       file.Path,
			Filename:   file.Name,
			FileSize:   file.Size,
			ModifiedAt: file.ModTime.UTC().Format(time.RFC3339),
		}
		if row, ok := byPath[file.Path]; ok {
			item.Candidate = s.watchFileCandidate(gateRule, patterns, row)
		}
		items = append(items, item)
	}
	resp.Items = items
	writeJSON(w, http.StatusOK, resp)
}

// watchDir reads storage.paths.watch_dir, trimmed. A missing section is blank
// (unconfigured); a read or decode failure is returned so the handler can name
// it instead of silently listing nothing.
func (s *Service) watchDir(r *http.Request) (string, error) {
	if s.settings == nil {
		return "", nil
	}
	raw, ok, err := s.settings.Get(r.Context(), settings.KeyStoragePaths)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", nil
	}
	var paths settings.StoragePaths
	if err := json.Unmarshal(raw, &paths); err != nil {
		return "", err
	}
	return strings.TrimSpace(paths.WatchDir), nil
}

// watchFileCandidate projects one queue row onto the listing shape. Only a
// pending_approval row runs the gate/donor derivation; every other status shows
// its own status without a match verdict, because approve would refuse it.
func (s *Service) watchFileCandidate(rule *gate.Rule, patterns []string, row store.ImportCandidateSummary) *WatchFileCandidate {
	candidate := &WatchFileCandidate{
		ID:              row.ID,
		Status:          row.Status,
		Matched:         row.Matched,
		LibraryTitle:    row.LibraryTitle,
		Year:            row.Year,
		MediaType:       row.MediaType,
		SeasonNumber:    row.SeasonNumber,
		EpisodeNumber:   row.EpisodeNumber,
		TargetPath:      row.TargetPath,
		ParseConfidence: row.ParseConfidence,
	}
	if strings.TrimSpace(row.TargetPath) != "" {
		candidate.TargetFilename = filepath.Base(row.TargetPath)
	}
	if row.Status == "pending_approval" {
		projected := s.projectTargetEligibility(rule, row)
		donors, donorErr := pairDonors(projected.TargetPath, patterns)
		candidate.MatchState, candidate.MatchReason, candidate.MatchBlocker =
			deriveMatchState(projected, donors, donorErr, patterns)
	}
	return candidate
}

// scanWarning renders per-file walk errors as one human sentence. The listing
// still returns every file it could see; the sentence only says something was
// skipped.
func scanWarning(warnings []error) string {
	parts := make([]string, 0, len(warnings))
	for _, warning := range warnings {
		parts = append(parts, warning.Error())
	}
	return fmt.Sprintf("%d watch-folder item(s) could not be listed: %s",
		len(warnings), strings.Join(parts, "; "))
}
