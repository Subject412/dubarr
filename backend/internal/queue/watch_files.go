package queue

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Subject412/dubarr/backend/internal/donor"
	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
	"github.com/Subject412/dubarr/backend/internal/watch"
)

// WatchFileCandidate is the import_queue row attached to one watch-folder file.
// Its ID is the candidate the existing approve/reject/match routes act on.
//
// State/StateReason are the donor state projection. Phase 4 keeps this
// structural (status, identity, series, target); Phase 5 adds the probe and the
// per-track table to this same listing.
type WatchFileCandidate struct {
	ID     int64  `json:"id"`
	Status string `json:"status"`
	// Matched reports whether the row carries an arr library identity.
	Matched bool `json:"matched"`
	// State/StateReason are the donor state and its short human sentence.
	State       string `json:"state"`
	StateReason string `json:"state_reason"`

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

	items := make([]WatchFileItem, 0, len(files))
	for _, file := range files {
		item := WatchFileItem{
			Path:       file.Path,
			Filename:   file.Name,
			FileSize:   file.Size,
			ModifiedAt: file.ModTime.UTC().Format(time.RFC3339),
		}
		if row, ok := byPath[file.Path]; ok {
			item.Candidate = s.watchFileCandidate(row)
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

// watchFileCandidate projects one queue row onto the listing shape.
func (s *Service) watchFileCandidate(row store.ImportCandidateSummary) *WatchFileCandidate {
	state, reason := s.donorStateFor(row)
	candidate := &WatchFileCandidate{
		ID:              row.ID,
		Status:          row.Status,
		Matched:         row.Matched,
		State:           string(state),
		StateReason:     reason,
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
	return candidate
}

// donorStateFor projects the donor state of one row. It is the one shared
// projection handleMatch and the listing use, so the two can never disagree.
//
// Phase 4 answer: persisted status is terminal/approved, otherwise identity,
// series and target decide. The probe and the per-track table arrive with the
// Phase 5 listing; a matched movie with a target is approvable now because the
// donor is the dropped file.
func (s *Service) donorStateFor(row store.ImportCandidateSummary) (donor.State, string) {
	if row.Status != "pending_approval" {
		state := donor.Derive(donor.Observation{HasRow: true, Status: row.Status})
		return state, statusReason(state, row)
	}
	if !row.Matched {
		switch donor.IdentityOutcome(row.IdentityOutcome) {
		case donor.IdentityNotInLibrary:
			return donor.StateNotInLibrary, "Not in the synced library. Add it in Radarr/Sonarr and refresh the library, or pick a library item."
		case donor.IdentityExact:
			// Identity proved but the row lost its match; the next read shows it.
		default:
			return donor.StateNotIdentified, "arr has not proved a title; identify it or match it manually."
		}
	}
	parsedType := row.ParsedMediaType
	if parsedType == "" {
		parsedType = row.MediaType
	}
	if parsedType == "episode" || parsedType == "series" {
		return donor.StateSeriesUnsupported, "Series donors are not yet supported. This file stays in the queue; reject it to clear it."
	}
	if strings.TrimSpace(row.TargetPath) == "" {
		return donor.StateTargetMissing, "The matched target file is missing; refresh the library."
	}
	info, err := os.Stat(row.TargetPath)
	if err != nil || !info.Mode().IsRegular() {
		return donor.StateTargetMissing, "The matched target file is missing; refresh the library."
	}
	return donor.StateReady, "Ready to approve."
}

// statusReason is the short sentence for a post-approval or terminal state.
func statusReason(state donor.State, row store.ImportCandidateSummary) string {
	switch state {
	case donor.StateApproved:
		return "Approved; the extraction worker is acting on it."
	case donor.StateCompleted:
		return "Completed."
	case donor.StateFailed:
		if strings.TrimSpace(row.ErrorMessage) != "" {
			return row.ErrorMessage
		}
		return "Failed."
	case donor.StateRejected:
		return "Rejected."
	default:
		return "arr has not proved a title; identify it or match it manually."
	}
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
