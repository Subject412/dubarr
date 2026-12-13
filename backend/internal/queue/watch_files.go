package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Subject412/dubarr/backend/internal/donor"
	"github.com/Subject412/dubarr/backend/internal/probe"
	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
	"github.com/Subject412/dubarr/backend/internal/watch"
)

// watchProbeTimeout bounds the one ffprobe read the listing performs per
// probed donor. The donor is a local watch-folder file, and a page load must
// still answer when one file makes ffprobe hang.
const watchProbeTimeout = 5 * time.Second

// WatchFileTrack is one probed audio track of the donor with the set-difference
// verdict for it. It mirrors donor.TrackDecision, flattened for the page.
type WatchFileTrack struct {
	// StreamIndex is ffprobe's container-wide stream index, which approve and
	// the extraction worker address.
	StreamIndex int `json:"stream_index"`
	// Language is the normalised ISO 639-1 code, "" when untagged;
	// LanguageRaw is the tag the file actually carries.
	Language    string `json:"language"`
	LanguageRaw string `json:"language_raw"`
	Title       string `json:"title"`
	Codec       string `json:"codec"`
	Channels    int    `json:"channels"`
	// ChannelLayout is ffprobe's layout ("5.1", "stereo"), not a channel count.
	ChannelLayout     string `json:"channel_layout"`
	Wanted            bool   `json:"wanted"`
	Mux               bool   `json:"mux"`
	ReuseVaultTrackID int64  `json:"reuse_vault_track_id"`
	// ReuseVaultFileMissing reports that the reused vault track's file is gone
	// from disk, so the reuse can only end in a refused approval. Approve
	// refuses the same file; the flag lets the page say so first (#512).
	ReuseVaultFileMissing bool `json:"reuse_vault_file_missing"`
	TargetHas             bool `json:"target_has"`
	VaultHas              bool `json:"vault_has"`
	// Reason is the closed donor.Reason vocabulary; the UI labels it and never
	// has to invent a sentence from track data.
	Reason string `json:"reason"`
}

// WatchFileLanguageAssignment is one effective language choice on a candidate:
// ffprobe's container-wide stream index and the normalised ISO 639-1 code the
// listing used. It is read-only presentation data.
type WatchFileLanguageAssignment struct {
	StreamIndex int    `json:"stream_index"`
	Language    string `json:"language"`
}

// WatchFileCandidate is the import_queue row attached to one watch-folder file.
// Its ID is the candidate the existing approve/reject/match routes act on.
type WatchFileCandidate struct {
	ID     int64  `json:"id"`
	Status string `json:"status"`
	// Stage is the in-flight extraction stage (store.ImportStage); empty
	// outside an extracting attempt and for a legacy row approved before the
	// column existed. It is progress only, never a state.
	Stage string `json:"stage,omitempty"`
	// StartedAt is when the current extraction claim started, RFC 3339 UTC;
	// empty when unknown, so the page can show elapsed time or omit it.
	StartedAt string `json:"started_at,omitempty"`
	// Matched reports whether the row carries an arr library identity.
	Matched bool `json:"matched"`
	// State/StateReason are the donor state and its short human sentence.
	State       string `json:"state"`
	StateReason string `json:"state_reason"`
	// Restorable reports that the row is a rejected candidate the operator may
	// put back into the approval queue. It is the one action a rejected donor
	// offers; the page reads it instead of inferring an action from State.
	Restorable bool `json:"restorable,omitempty"`
	// ArrStatus is the last recorded arr sync check for this row (may be stale
	// until the next poll): "reachable" | "unchecked" | "not_configured" |
	// "connection_failed" | "unknown". It is a read-time diagnostic, not a donor
	// state, and it gates the row's Identify control; an absent value means
	// "not diagnosed".
	ArrStatus string `json:"arr_status,omitempty"`
	// ArrKind names the one instance the sentence/link is about, "" when both
	// or neither apply.
	ArrKind string `json:"arr_kind,omitempty"`

	LibraryTitle  string `json:"library_title"`
	Year          int    `json:"year"`
	MediaType     string `json:"media_type"`
	SeasonNumber  *int   `json:"season_number"`
	EpisodeNumber *int   `json:"episode_number"`
	// ArrInstanceID, ArrInstanceName and RootFolder are the matched target's
	// arr context (#543). They are 0/"" for an unmatched row, which is what the
	// queue's explicit "no arr match" filters select.
	ArrInstanceID   int64  `json:"arr_instance_id"`
	ArrInstanceName string `json:"arr_instance_name"`
	RootFolder      string `json:"root_folder"`
	// TargetFilename is the basename of the matched target file. The mirror has
	// no separate target title, so this is the truthful display label.
	TargetFilename  string `json:"target_filename"`
	TargetPath      string `json:"target_path"`
	ParseConfidence string `json:"parse_confidence,omitempty"`
	// ParsedTitle/ParsedYear are what arr made of the dropped filename; they
	// are what a not-in-library row shows in place of a library title.
	ParsedTitle string `json:"parsed_title"`
	ParsedYear  int    `json:"parsed_year"`
	// OriginalLanguage is the arr-reported original language of the matched title
	// (ISO 639-1); empty for an unmatched row, where `org` expands to nothing.
	OriginalLanguage string `json:"original_language,omitempty"`
	// MatchedBy is the persisted evidence of an automatic match ("tmdb" |
	// "imdb" | "tvdb" | "title_year" | "lookup"); it is only meaningful while
	// ParseConfidence is exact. A manual pick leaves it empty.
	MatchedBy string `json:"matched_by,omitempty"`
	// ParsedSeasonNumbers/ParsedEpisodeNumbers/MultiEpisode are the persisted
	// parse coordinates, so a multi-episode donor can show every number
	// without a second arr call. MultiEpisode is only served true together
	// with at least one number: the flag alone is a legacy row, not a proof.
	ParsedSeasonNumbers  []int `json:"parsed_season_numbers,omitempty"`
	ParsedEpisodeNumbers []int `json:"parsed_episode_numbers,omitempty"`
	MultiEpisode         bool  `json:"multi_episode,omitempty"`
	// AutoAccepted reports that the gate approved this row without the
	// operator; a requeue clears it.
	AutoAccepted bool `json:"auto_accepted,omitempty"`
	// TargetLanguages are the target's audio languages from the arr mirror;
	// TargetLanguagesKnown is false when arr reported none (the selection then
	// assumes the target lacks every language).
	TargetLanguages      []string `json:"target_languages"`
	TargetLanguagesKnown bool     `json:"target_languages_known"`
	// VaultLanguages are the languages the vault already holds for the title.
	VaultLanguages []string `json:"vault_languages"`
	// Tracks is the per-track set difference. It is [] for a non-identified,
	// multi-episode, target-missing, unreadable or post-approval row.
	Tracks []WatchFileTrack `json:"tracks"`
	// LanguageAssignments is the effective pending assignment map (persisted
	// bulk language intent plus the request's `assign=` preview, query winning),
	// sorted by stream index. It is what the verdict above was derived from, so
	// the page can seed its picker without a second refetch.
	LanguageAssignments []WatchFileLanguageAssignment `json:"language_assignments"`
	// ErrorMessage is the recorded extraction error a failed row shows
	// verbatim; empty otherwise.
	ErrorMessage string `json:"error_message,omitempty"`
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

// WatchFilesResponse is the donor listing: the watch folder's disk walk plus the
// in-flight, undismissed-failed and restorable-rejected rows still owned by the
// queue. Configured is false when storage.paths.watch_dir is blank; ScanError is
// a human sentence for
// a configured-but-unreadable root or a per-file warning, PolicyError is a human
// sentence for an unreadable languages policy (the listing falls back to the
// shipped defaults). Neither ever makes the request fail.
type WatchFilesResponse struct {
	WatchDir    string          `json:"watch_dir"`
	Configured  bool            `json:"configured"`
	ScanError   string          `json:"scan_error"`
	PolicyError string          `json:"policy_error"`
	Items       []WatchFileItem `json:"items"`
}

// handleWatchFiles lists the work in the configured watch folder: every file
// with no recorded row yet, joined to its import_queue candidate when one
// exists, plus every row still in flight. A pending row is work the operator
// must decide on; a rejected row whose donor file is still on disk is work the
// operator may restore; a failed row is work until dismissed; an extracting row
// and a completed row within the grace window stay visible even after the
// source file is gone, because the row is the truth about a job the queue
// already owns (#196, #335, #503).
//
// The listing walks the disk once, issues one SELECT for the candidate map and
// one batched SELECT for the vault languages, and probes only a matched
// single-episode row whose target is a regular file. It never scans, records,
// updates or deletes a row. After the walk it synthesises one item for each
// visible row the walk did not find; a pending or rejected row is never
// synthesised, so a donor whose file is gone cannot be approved or restored.
//
// The optional, repeatable `assign=<queue_id>:<stream_index>:<language>` query
// recomputes the per-track decision with the operator's language assignments,
// through the same donor.DecideWithAssignment approve uses; it changes the
// rendered verdict, never a row. A track with no assignment keeps the donor's
// own tag, so an unassigned `und` track still reads "untagged".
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

	// One diagnosis for the whole listing, never one per row: a not_identified
	// row needs to know whether arr can even be asked, and that answer is
	// settings plus SQLite, not a network call.
	avail := s.arrAvailability(r.Context())

	// The selection needs a policy to mean anything; an unreadable one must
	// still render the list, so it falls back to the shipped defaults and says
	// so beside the list.
	policy, policyErr := s.languagesPolicyWithError(r.Context())
	resp.PolicyError = policyErr
	assignments := watchAssignments(r.URL.Query()["assign"])

	files, warnings, err := watch.ListFiles(r.Context(), watchDir)
	if err != nil {
		slog.Default().Debug("queue: watch listing could not read the watch folder",
			"component", "queue", "watch_dir", watchDir, "error", err)
		// A malformed or unreachable watch folder is a state the page explains,
		// not a broken API: 200 with the sentence and no items.
		resp.ScanError = scanErrorSentence(watchDir, err)
		writeJSON(w, http.StatusOK, resp)
		return
	}
	for _, warning := range warnings {
		slog.Default().Debug("queue: watch listing skipped an item",
			"component", "queue", "error", warning)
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
	// One batched vault read for the whole page, never one per file: the
	// selection only needs the languages the vault holds for each title.
	now := time.Now()
	vault, err := s.store.VaultTracksForLibraryIDs(r.Context(), vaultCacheIDs(rows, now))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read the vault tracks")
		return
	}
	// One batched stat for the whole page: the vault read above already names
	// every track a donor would reuse, so each distinct id is checked once and
	// the per-track flag is set from the result (#512).
	reuseMissing := s.missingReuseVaultFiles(r.Context(), vault)

	items := make([]WatchFileItem, 0, len(files))
	listed := make(map[string]struct{}, len(files))
	for _, file := range files {
		listed[file.Path] = struct{}{}
		row, recorded := byPath[file.Path]
		if recorded && !visibleImportRow(row, now) {
			// The queue has finished with this file: it is absent, not "not
			// picked up", so a completed or dismissed donor cannot read as work
			// the scanner has not reached yet.
			continue
		}
		item := WatchFileItem{
			Path:       file.Path,
			Filename:   file.Name,
			FileSize:   file.Size,
			ModifiedAt: file.ModTime.UTC().Format(time.RFC3339),
		}
		if recorded {
			item.Candidate = s.watchFileCandidate(r.Context(), row, policy, vault[row.MatchedLibraryCacheID], reuseMissing, assignments[row.ID], avail)
		}
		items = append(items, item)
	}
	// A row whose source file is gone is still work while the queue owns it:
	// synthesise the item from the row so an in-flight extraction, a recent
	// completion and an undismissed failure stay visible. A pending or rejected
	// row is never synthesised: approving or restoring a file that is no longer
	// there is not an action the page may offer.
	for _, row := range rows {
		if _, walked := listed[row.SourceFilePath]; walked {
			continue
		}
		status := store.ImportStatus(row.Status)
		if !visibleImportRow(row, now) || status == store.ImportPendingApproval || status == store.ImportIgnored {
			continue
		}
		items = append(items, WatchFileItem{
			Path:       row.SourceFilePath,
			Filename:   row.Filename,
			FileSize:   row.FileSize,
			ModifiedAt: store.FormatTimestampRFC3339(row.UpdatedAt),
			Candidate:  s.watchFileCandidate(r.Context(), row, policy, vault[row.MatchedLibraryCacheID], reuseMissing, assignments[row.ID], avail),
		})
	}
	resp.Items = items
	writeJSON(w, http.StatusOK, resp)
}

// completedImportGrace is how long a completed row stays in the donor listing
// after its last write, so the operator sees the job land before it moves to
// History. A named constant because the UI polling stops when it expires.
const completedImportGrace = 30 * time.Second

// visibleImportRow reports whether one queue row is work the donor listing
// shows: a pending row the operator must decide on, a rejected row they may
// restore (the walk decides whether its file is still there), an in-flight
// extraction, a failed row they have not acknowledged yet, or a completed row
// still inside the grace window. The unused scanning status is absent, as is a
// failed row that already carries dismissed_at. A completed row whose
// updated_at is empty or unparseable is not visible: the grace fails closed, so
// a legacy row can never resurrect.
func visibleImportRow(row store.ImportCandidateSummary, now time.Time) bool {
	switch store.ImportStatus(row.Status) {
	case store.ImportPendingApproval, store.ImportIgnored, store.ImportExtracting:
		return true
	case store.ImportFailed:
		return row.DismissedAt == ""
	case store.ImportCompleted:
		updated, ok := store.ParseTimestamp(row.UpdatedAt)
		if !ok {
			return false
		}
		age := now.Sub(updated)
		return age >= 0 && age <= completedImportGrace
	default:
		return false
	}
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

// vaultCacheIDs is the arr_library_cache id list the page's one batched vault
// read needs: one id per listed matched row, in first-seen order and without
// duplicates. Only a visible row contributes (#196), because a finished or
// dismissed row is not rendered and its title's languages would be read for
// nobody; an in-flight or grace row still contributes because it is rendered.
// The same now decides visibility here and in the handler, so the two cannot
// disagree about which rows are listed. Two donors of one title share an id,
// and binding it twice would spend a second SQL variable for an answer the map
// merges anyway.
func vaultCacheIDs(rows []store.ImportCandidateSummary, now time.Time) []int64 {
	ids := make([]int64, 0, len(rows))
	seen := make(map[int64]struct{}, len(rows))
	for _, row := range rows {
		if !row.Matched || row.MatchedLibraryCacheID <= 0 || !visibleImportRow(row, now) {
			continue
		}
		if _, duplicate := seen[row.MatchedLibraryCacheID]; duplicate {
			continue
		}
		seen[row.MatchedLibraryCacheID] = struct{}{}
		ids = append(ids, row.MatchedLibraryCacheID)
	}
	return ids
}

// watchAssignments parses the listing's repeatable, comma-separated
// `assign=<queue_id>:<stream_index>:<language>` values. The result is keyed by
// queue row and then by probed stream index; a malformed entry is skipped rather
// than failing the read, because this is a preview query and the page sends only
// well-formed ones. The language is kept raw: donor.DecideWithAssignment
// normalises it, and an unresolvable spelling leaves the track untagged exactly
// as approve would refuse it.
func watchAssignments(values []string) map[int64]map[int]string {
	var out map[int64]map[int]string
	for _, value := range values {
		for _, entry := range strings.Split(value, ",") {
			parts := strings.Split(strings.TrimSpace(entry), ":")
			if len(parts) != 3 {
				continue
			}
			queueID, err := strconv.ParseInt(strings.TrimSpace(parts[0]), 10, 64)
			if err != nil || queueID <= 0 {
				continue
			}
			streamIndex, err := strconv.Atoi(strings.TrimSpace(parts[1]))
			if err != nil || streamIndex < 0 {
				continue
			}
			language := strings.TrimSpace(parts[2])
			if language == "" {
				continue
			}
			if out == nil {
				out = make(map[int64]map[int]string)
			}
			row := out[queueID]
			if row == nil {
				row = make(map[int]string)
				out[queueID] = row
			}
			row[streamIndex] = language
		}
	}
	return out
}

// mergeAssignments combines the row's persisted bulk language intent with the
// request's `assign=` preview. The query wins per stream index: it is the
// single-row preview the operator is looking at right now, while the stored map
// is the durable bulk choice. A nil result means neither source named a track.
func mergeAssignments(stored map[int]string, query map[int]string) map[int]string {
	if len(stored) == 0 && len(query) == 0 {
		return nil
	}
	out := make(map[int]string, len(stored)+len(query))
	for streamIndex, lang := range stored {
		out[streamIndex] = lang
	}
	for streamIndex, lang := range query {
		out[streamIndex] = lang
	}
	return out
}

// languageAssignmentList renders the effective map in stream-index order, so
// the response is deterministic and the page can seed its picker directly. A
// parseable value is exposed as its canonical ISO 639-1 code; an unrecognised
// one is kept verbatim, exactly as donor.DecideWithAssignment reads it.
func languageAssignmentList(assignments map[int]string) []WatchFileLanguageAssignment {
	out := make([]WatchFileLanguageAssignment, 0, len(assignments))
	for streamIndex, raw := range assignments {
		lang := raw
		if parsed, ok := probe.ParseLanguage(raw); ok {
			lang = parsed.Code
		}
		out = append(out, WatchFileLanguageAssignment{StreamIndex: streamIndex, Language: lang})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].StreamIndex < out[j].StreamIndex })
	return out
}

// donorView is the shared projection of one queue row: the donor state, its
// sentence, the per-track set difference and the languages it was derived from.
// It is a value, not a second status: nothing here is written anywhere.
type donorView struct {
	State                donor.State
	Reason               string
	Tracks               []WatchFileTrack
	TargetLanguages      []string
	TargetLanguagesKnown bool
	VaultLanguages       []string
	// TargetExists reports whether the matched target path is a regular file.
	// The auto-accept gate reads the same projection as the listing, so the
	// target stat travels with it instead of being taken twice.
	TargetExists bool
	// Arr is the read-time arr diagnosis the not_identified sentence is worded
	// from. It is the zero value everywhere a diagnosis was not taken.
	Arr arrAvailability
}

// watchFileCandidate projects one queue row onto the listing shape. assigned is
// the operator's stream->language request for this row (empty when none was
// sent); it only changes the rendered decision. arr is the diagnosis the
// listing took once for the whole page. reuseMissing is the page's one batched
// stat of the vault tracks a donor could reuse, keyed by track id.
func (s *Service) watchFileCandidate(ctx context.Context, row store.ImportCandidateSummary, policy settings.LanguagesPolicy, vault map[string]int64, reuseMissing map[int64]bool, assigned map[int]string, arr arrAvailability) *WatchFileCandidate {
	// A persisted bulk assignment is pending intent like the request's preview:
	// merge them once, query winning, so the verdict below and the exposed map
	// are the same answer (#537).
	effective := mergeAssignments(row.LanguageAssignments, assigned)
	view := s.donorStateForAssigned(ctx, row, policy, vault, effective, arr)
	candidate := &WatchFileCandidate{
		ID:                   row.ID,
		Status:               row.Status,
		Stage:                row.Stage,
		StartedAt:            store.FormatTimestampRFC3339(row.StartedAt),
		Matched:              row.Matched,
		State:                string(view.State),
		StateReason:          view.Reason,
		Restorable:           view.State.Restorable(),
		LibraryTitle:         row.LibraryTitle,
		Year:                 row.Year,
		MediaType:            row.MediaType,
		SeasonNumber:         row.SeasonNumber,
		EpisodeNumber:        row.EpisodeNumber,
		ArrInstanceID:        row.MatchedArrInstanceID,
		ArrInstanceName:      row.MatchedArrInstanceName,
		RootFolder:           row.RootFolder,
		TargetPath:           row.TargetPath,
		ParseConfidence:      row.ParseConfidence,
		ParsedTitle:          row.ParsedTitle,
		ParsedYear:           row.ParsedYear,
		OriginalLanguage:     row.OriginalLanguage,
		MatchedBy:            row.MatchedBy,
		ParsedSeasonNumbers:  row.ParsedSeasonNumbers,
		ParsedEpisodeNumbers: row.ParsedEpisodeNumbers,
		MultiEpisode:         donor.ParksAsMulti(row.ParsedMultiEpisode, row.ParsedSeasonNumbers, row.ParsedEpisodeNumbers),
		AutoAccepted:         row.AutoAccepted,
		TargetLanguages:      view.TargetLanguages,
		TargetLanguagesKnown: view.TargetLanguagesKnown,
		VaultLanguages:       view.VaultLanguages,
		Tracks:               view.Tracks,
		LanguageAssignments:  languageAssignmentList(effective),
		ErrorMessage:         row.ErrorMessage,
	}
	if strings.TrimSpace(row.TargetPath) != "" {
		candidate.TargetFilename = filepath.Base(row.TargetPath)
	}
	if view.State == donor.StateNotIdentified {
		candidate.ArrStatus = string(view.Arr.Readiness)
		candidate.ArrKind = view.Arr.kind()
	}
	for i := range candidate.Tracks {
		if id := candidate.Tracks[i].ReuseVaultTrackID; id > 0 {
			candidate.Tracks[i].ReuseVaultFileMissing = reuseMissing[id]
		}
	}
	return candidate
}

// donorStateFor projects the donor state of one row with no language
// assignment, which is what identify and a plain listing ask for. arr is the
// read-time diagnosis the not_identified sentence is worded from.
func (s *Service) donorStateFor(ctx context.Context, row store.ImportCandidateSummary, policy settings.LanguagesPolicy, vault map[string]int64, arr arrAvailability) donorView {
	return s.donorStateForAssigned(ctx, row, policy, vault, nil, arr)
}

// donorStateForAssigned projects the donor state of one row. It is the one
// shared projection handleMatch, the listing and the auto-accept gate use, so
// they can never disagree. assigned maps a probed stream index to the operator's
// chosen language; nil keeps every track's own tag.
//
// It builds one donor.Observation, probes only when donor.NeedsProbe says the
// answer depends on the probe, and calls donor.DecideWithAssignment exactly once.
// vault is the languages the vault already holds for this row's title, keyed by
// language; it is empty for an unmatched row. arr is the diagnosis the caller
// took once for the whole listing (the zero value when it took none).
func (s *Service) donorStateForAssigned(ctx context.Context, row store.ImportCandidateSummary, policy settings.LanguagesPolicy, vault map[string]int64, assigned map[int]string, arr arrAvailability) donorView {
	observation := donorObservationFor(row)
	if !donor.NeedsProbe(observation) {
		return projectDonor(row, observation, policy, vault, assigned, arr, nil, nil)
	}
	probeCtx, cancel := context.WithTimeout(ctx, watchProbeTimeout)
	defer cancel()
	media, err := s.prober.Probe(probeCtx, row.SourceFilePath)
	return projectDonor(row, observation, policy, vault, assigned, arr, media, err)
}

// projectDonor is the pure half of the shared projection: the observation plus
// the one probe result (media, err) become the rendered view. A non-nil probeErr
// is a failed read; a nil media with a nil err is a row the observation already
// answered and is never read as "unreadable". The gate calls this with the probe
// it already performed, so one auto-accept costs one ffprobe.
func projectDonor(row store.ImportCandidateSummary, observation donor.Observation, policy settings.LanguagesPolicy, vault map[string]int64, assigned map[int]string, arr arrAvailability, media *probe.MediaInfo, probeErr error) donorView {
	view := donorView{
		Tracks:          []WatchFileTrack{},
		TargetLanguages: decodeLanguageList(row.AudioLanguages),
		VaultLanguages:  sortedLanguages(vault),
		TargetExists:    observation.TargetExists,
		Arr:             arr,
	}
	view.TargetLanguagesKnown = len(view.TargetLanguages) > 0

	var decisions []donor.TrackDecision
	if donor.NeedsProbe(observation) {
		if probeErr != nil {
			// The donor is the one input the read could not supply: the
			// projection says so and every track stays absent.
			slog.Default().Debug("queue: donor probe failed",
				"component", "queue", "queue_id", row.ID, "path", row.SourceFilePath, "error", probeErr)
			observation.DonorUnreadable = true
		} else {
			decisions = donor.DecideWithAssignment(media.Tracks, assigned, policy, row.OriginalLanguage,
				view.TargetLanguages, view.TargetLanguagesKnown, vault)
			observation.Tracks = decisions
			view.Tracks = watchTracks(decisions)
		}
	}

	view.State = donor.Derive(observation)
	view.Reason = donorReason(view.State, row, decisions, arr)
	return view
}

// donorObservationFor builds the one donor.Observation for a queue row: the
// persisted status, whether it carries a library identity, whether its parse
// named more than one episode, and whether the matched target is a real file.
// Everything the probe supplies (Tracks, DonorUnreadable) is left to the caller,
// so a test and the listing project the same row the same way.
func donorObservationFor(row store.ImportCandidateSummary) donor.Observation {
	return donor.Observation{
		HasRow:            true,
		Status:            store.ImportStatus(row.Status),
		Matched:           row.Matched,
		Identity:          donor.IdentityOutcome(row.IdentityOutcome),
		MultiEpisode:      row.ParsedMultiEpisode,
		ParsedCoordinates: donor.HasCoordinates(row.ParsedSeasonNumbers, row.ParsedEpisodeNumbers),
		TargetExists:      row.Matched && isRegularFile(row.TargetPath),
	}
}

// donorReason is the one sentence for a projected donor state. Every state the
// listing can produce is worded here, so a state can never be answered twice
// with two different sentences. The not_identified sentence depends on the
// read-time arr diagnosis: arrAvailability.notIdentifiedReason owns that closed
// set, and the zero value keeps the neutral "arr has not proved a title".
func donorReason(state donor.State, row store.ImportCandidateSummary, decisions []donor.TrackDecision, arr arrAvailability) string {
	switch state {
	case donor.StateReady:
		wanted := 0
		for _, decision := range decisions {
			if decision.Wanted {
				wanted++
			}
		}
		verb := "are"
		if wanted == 1 {
			verb = "is"
		}
		return fmt.Sprintf("%d of %d donor tracks %s wanted.", wanted, len(decisions), verb)
	case donor.StateNothingWanted:
		return "Nothing to take: " + nothingWantedDetail(decisions) + "."
	case donor.StateNotInLibrary:
		return notInLibraryReason(row)
	case donor.StateNeedsMatch:
		return needsMatchReason
	case donor.StateMultiEpisodeParked:
		return multiEpisodeRefusal(row.ParsedSeasonNumbers, row.ParsedEpisodeNumbers)
	case donor.StateTargetMissing:
		return "The matched target file is missing; refresh the library."
	case donor.StateDonorUnreadable:
		return "ffprobe could not read this donor file."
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
		return "Rejected; restore it to review the donor again."
	default:
		// not_identified, and the UI-only not_picked_up a row never reaches.
		return arr.notIdentifiedReason()
	}
}

// needsMatchReason is the one sentence for a row arr named a title for but no
// usable identity. It never advises adding the title: the parse is what failed,
// and the release may well be in the mirror under a title this parse could not
// produce. The way out is the library search and a manual pick.
const needsMatchReason = "The filename could not be read as a title. Search the library and pick the item by hand."

// notInLibraryReason words the not-in-library state from the persisted parse,
// never from the raw filename. When the identity carries a nearest mirrored row
// the sentence names it and never says "add it": the mirror already holds the
// title (at another year or coordinate), so adding it again is not the fix.
func notInLibraryReason(row store.ImportCandidateSummary) string {
	title := strings.TrimSpace(row.ParsedTitle)
	at := releaseCoordinateLabel(row)
	if nearest := strings.TrimSpace(row.ParsedNearestTitle); nearest != "" {
		held := `"` + nearest + `"`
		if row.ParsedNearestYear > 0 {
			held += fmt.Sprintf(" (%d)", row.ParsedNearestYear)
		}
		return fmt.Sprintf("The library holds %s, but not at this release's %s. Pick the library item by hand.", held, at)
	}
	matches := "this release"
	if title != "" {
		matches = `"` + title + `"`
		if row.ParsedYear > 0 {
			matches += fmt.Sprintf(" (%d)", row.ParsedYear)
		} else if at != "" {
			matches += " " + at
		}
	}
	return fmt.Sprintf("No mirrored title matches %s. Add it in Radarr/Sonarr and refresh the library, or pick the library item by hand.", matches)
}

// releaseCoordinateLabel is how a release's own coordinate reads in a sentence:
// the year for a movie, SxxExx for an episode. "release" is the fallback for a
// parse that named neither (a row that only reaches this sentence as an
// id-only miss).
func releaseCoordinateLabel(row store.ImportCandidateSummary) string {
	if row.ParsedMediaType == "episode" {
		if len(row.ParsedSeasonNumbers) > 0 && len(row.ParsedEpisodeNumbers) > 0 {
			return fmt.Sprintf("S%02dE%02d", row.ParsedSeasonNumbers[0], row.ParsedEpisodeNumbers[0])
		}
		return "release"
	}
	if row.ParsedYear > 0 {
		return fmt.Sprintf("%d", row.ParsedYear)
	}
	return "release"
}

// nothingWantedDetail is the human half of the nothing-wanted sentence: one
// clause per track that explained itself, so the row says why instead of just
// "nothing". A wanted track cannot appear here.
func nothingWantedDetail(decisions []donor.TrackDecision) string {
	parts := make([]string, 0, len(decisions))
	for _, decision := range decisions {
		if phrase := reasonPhrase(decision); phrase != "" {
			parts = append(parts, phrase)
		}
	}
	if len(parts) == 0 {
		return "the donor has no track the policy may take"
	}
	return strings.Join(parts, "; ")
}

// reasonPhrase words one not-wanted track reason. The wanted reasons return ""
// because a nothing-wanted sentence never carries one.
func reasonPhrase(decision donor.TrackDecision) string {
	name := probe.LanguageName(decision.Language)
	if name == "" {
		name = decision.Language
	}
	switch decision.Reason {
	case donor.ReasonTargetAndVaultHaveIt:
		return "the target and the vault already have " + name
	case donor.ReasonAlreadyInVaultNotTarget:
		return "the vault already has " + name + " and it is not a target language"
	case donor.ReasonNotInDonorLanguages:
		return name + " is not in donor languages"
	case donor.ReasonCommentary:
		if name == "" {
			return "a commentary track"
		}
		return "the " + name + " track is commentary"
	case donor.ReasonUntagged:
		return "an untagged track"
	case donor.ReasonDuplicateLanguage:
		return "a duplicate " + name + " track"
	default:
		return ""
	}
}

// watchTracks flattens the donor decisions into the listing's track table. The
// order is container order, so the page and approve address the same indexes.
//
// Exactly one track carries mux:true: the one approve would mux for the page's
// default selection (the wanted tracks in container order), chosen by the
// shared donor.MuxTrack rule. A second target-needing track would otherwise
// claim a mux approve never records, so it is demoted and labelled as muxed in
// a later run.
func watchTracks(decisions []donor.TrackDecision) []WatchFileTrack {
	order := make([]int, len(decisions))
	for i, decision := range decisions {
		order[i] = decision.Track.Index
	}
	winner, _ := donor.MuxTrack(order, decisions)

	out := make([]WatchFileTrack, 0, len(decisions))
	for _, decision := range decisions {
		mux := decision.Mux && decision.Track.Index == winner
		reason := decision.Reason
		if decision.Mux && !mux {
			reason = donor.ReasonWantedMuxLater
		}
		out = append(out, WatchFileTrack{
			StreamIndex:       decision.Track.Index,
			Language:          decision.Language,
			LanguageRaw:       decision.Track.Language,
			Title:             decision.Track.Title,
			Codec:             decision.Track.Codec,
			Channels:          decision.Track.Channels,
			ChannelLayout:     decision.Track.ChannelLayout,
			Wanted:            decision.Wanted,
			Mux:               mux,
			ReuseVaultTrackID: decision.ReuseVaultTrackID,
			TargetHas:         decision.TargetHas,
			VaultHas:          decision.VaultHas,
			Reason:            string(reason),
		})
	}
	return out
}

// isRegularFile reports whether path names a regular file. An empty path, a
// missing file and a directory all mean "no target to pair a donor with".
func isRegularFile(path string) bool {
	if strings.TrimSpace(path) == "" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// decodeLanguageList reads arr_library_cache.audio_languages_json into the
// normalised ISO 639-1 codes the selection compares. An empty, malformed or
// unknown-only column is an empty list, which the caller reports as "target
// languages unknown" rather than as "the target has nothing".
func decodeLanguageList(raw string) []string {
	out := []string{}
	if strings.TrimSpace(raw) == "" {
		return out
	}
	var codes []string
	if err := json.Unmarshal([]byte(raw), &codes); err != nil {
		return out
	}
	seen := make(map[string]struct{}, len(codes))
	for _, code := range codes {
		lang, ok := probe.ParseLanguage(code)
		if !ok {
			continue
		}
		normalised := lang.Code
		if _, duplicate := seen[normalised]; duplicate {
			continue
		}
		seen[normalised] = struct{}{}
		out = append(out, normalised)
	}
	return out
}

// sortedLanguages returns the vault map's languages in a stable order, so the
// response is deterministic.
func sortedLanguages(vault map[string]int64) []string {
	out := make([]string, 0, len(vault))
	for lang := range vault {
		out = append(out, lang)
	}
	sort.Strings(out)
	return out
}

// scanErrorSentence turns a failed watch-root read into one human sentence. It
// classifies the error instead of printing it: a Go error chain names packages
// and paths the operator cannot act on, while each case here names the one
// thing to fix. The raw error is logged at debug by the caller.
func scanErrorSentence(watchDir string, err error) string {
	switch {
	case errors.Is(err, watch.ErrWatchRootNotDir):
		return fmt.Sprintf("Watch folder %s is not a directory.", watchDir)
	case errors.Is(err, fs.ErrNotExist):
		return fmt.Sprintf("Watch folder %s does not exist.", watchDir)
	case errors.Is(err, fs.ErrPermission):
		return fmt.Sprintf("Watch folder %s is not readable.", watchDir)
	default:
		return fmt.Sprintf("Watch folder %s could not be read.", watchDir)
	}
}

// scanWarning renders per-file walk errors as one human sentence. The listing
// still returns every file it could see; the sentence only says something was
// skipped, and never carries the raw error chain.
func scanWarning(warnings []error) string {
	if len(warnings) == 1 {
		return "1 item in the Watch Folder could not be read."
	}
	return fmt.Sprintf("%d items in the Watch Folder could not be read.", len(warnings))
}
