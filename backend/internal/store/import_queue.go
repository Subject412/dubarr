package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

// Errors reported by the approval-queue transitions.
var (
	// ErrImportCandidateNotFound reports an unknown import_queue id.
	ErrImportCandidateNotFound = errors.New("store: import candidate not found")
	// ErrImportCandidateState reports a transition requested from a status
	// other than pending_approval.
	ErrImportCandidateState = errors.New("store: import candidate is not pending approval")
	// ErrImportExtractionState reports an extraction result recorded for a row
	// that is no longer extracting (already finished or never approved).
	ErrImportExtractionState = errors.New("store: import candidate is not extracting")
	// ErrLibraryCacheNotFound reports a manual library match naming an
	// arr_library_cache row that does not exist.
	ErrLibraryCacheNotFound = errors.New("store: library cache target not found")
	// ErrImportCandidateMatchMismatch reports an approve that supplies a
	// library id different from the one already matched on the row.
	ErrImportCandidateMatchMismatch = errors.New("store: import candidate is matched to a different library target")
	// ErrImportCandidateKindMismatch reports a manual match whose cache row
	// serves a different media kind than the queue row, e.g. a movie release
	// matched to a Sonarr episode.
	ErrImportCandidateKindMismatch = errors.New("store: import candidate media kind does not match the library target")
	// ErrImportCandidateInstanceMismatch reports a manual match whose cache row
	// belongs to a different arr instance than the queue row's resolved
	// instance, e.g. a release linked to the Sonarr instance matched to a row
	// the Radarr instance synced. It is defense in depth: one instance per kind
	// is a settings guarantee, not a schema UNIQUE, so the store never trusts
	// the kind test alone.
	ErrImportCandidateInstanceMismatch = errors.New("store: import candidate arr instance does not match the library target")
	// ErrImportCandidateReplaceSet reports a whole-set approval whose
	// replacement tracks do not all belong to the named Vault Set. Replacement
	// is a set operation: switching one member while its siblings stay behind
	// would produce exactly the mixed set ADR-0028 forbids.
	ErrImportCandidateReplaceSet = errors.New("store: replacement tracks do not belong to the replacement set")
)

// RecordImportCandidate inserts a newly discovered donor file into the
// approval queue (schema.sql) and reports whether the row was created.
//
// import_queue.source_file_path is UNIQUE, so the scanner can rescan the same
// tree every cycle: an already-known path is a no-op and created is false.
// Files start as pending_approval; probe results and user choices are filled in
// by later milestones.
func (s *Store) RecordImportCandidate(ctx context.Context, sourcePath, filename string, size int64) (created bool, err error) {
	res, err := s.DB.ExecContext(ctx,
		`INSERT OR IGNORE INTO import_queue (source_file_path, filename, file_size, status)
		 VALUES (?, ?, ?, ?)`,
		sourcePath, filename, size, string(ImportPendingApproval))
	if err != nil {
		return false, fmt.Errorf("store: record import candidate: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: record import candidate rows affected: %w", err)
	}
	return n == 1, nil
}

// forceJSONKey is the parsed_raw_json member holding the approval's "approve
// without waiting for tags" intent. import_queue has no column for it and its
// status CHECK is frozen, so the intent belongs to one approval, not to the
// queue state.
const forceJSONKey = "force_ignore_tag_filter"

// startGatedJSONKey is the parsed_raw_json member holding the approval's
// start-gated posture: true when mux.options.process_mode was Manual at
// approval, false when it was Automatic. An approval always writes the explicit
// boolean; a missing member is a pre-feature approval and reads as true, never
// as a silent automatic approval.
const startGatedJSONKey = "start_gated"

// languageAssignmentsJSONKey is the parsed_raw_json member holding the
// operator's bulk language choices: a JSON object mapping the ffprobe
// container-wide stream index to a normalised ISO 639-1 code. It is pending
// intent, not an approval: Approve and the two moves back into the queue clear
// it, so a reopened row cannot inherit a language the operator did not just
// choose. import_queue has no per-track column and the document is schemaless,
// so the assignment lives here.
const languageAssignmentsJSONKey = "language_assignments"

// ErrImportCandidateNoTracks reports an approval that selected no donor
// tracks. An approval is an explicit selection: there is no export-policy
// fallback, so an empty selection is refused and the row stays pending.
var ErrImportCandidateNoTracks = errors.New("store: import candidate approval has no selected tracks")

// ImportCandidateTarget returns the target path paired with a pending_approval
// candidate: the matched arr library row's target. An unknown id reports
// ErrImportCandidateNotFound and a row that already left pending_approval
// reports ErrImportCandidateState, so approve cannot pair against a stale row.
func (s *Store) ImportCandidateTarget(ctx context.Context, id int64) (string, error) {
	target, _, err := s.ImportCandidateMatchTarget(ctx, id)
	return target, err
}

// ImportCandidateMatchTarget is ImportCandidateTarget plus the candidate's
// matched_library_cache_id (0 when the row has no matched arr library row).
// Approve needs both: the path to pair the donor with and the identity the
// extraction→vault hand-off requires.
func (s *Store) ImportCandidateMatchTarget(ctx context.Context, id int64) (string, int64, error) {
	var (
		status      string
		cacheTarget sql.NullString
		cacheID     sql.NullInt64
	)
	err := s.DB.QueryRowContext(ctx, `
		SELECT iq.status, alc.target_file_path, iq.matched_library_cache_id
		FROM import_queue iq
		LEFT JOIN arr_library_cache alc ON alc.id = iq.matched_library_cache_id
		WHERE iq.id = ?`, id).Scan(&status, &cacheTarget, &cacheID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", 0, ErrImportCandidateNotFound
	}
	if err != nil {
		return "", 0, fmt.Errorf("store: read import candidate %d target: %w", id, err)
	}
	if status != string(ImportPendingApproval) {
		return "", 0, ErrImportCandidateState
	}
	return cacheTarget.String, cacheID.Int64, nil
}

// ImportTrackSelection is one donor track an approval records: ffprobe's
// container-wide audio stream index, the language to archive, what the donor
// file said at approval, whether it is the one track the sync job muxes, and the
// existing vault track to reuse instead of extracting a duplicate.
//
// LangISO2 is the operator's choice and is what extraction carries into the
// vault and the mux tag. ProbedLangISO2 is the track's own tag at approval time;
// extraction re-probes and refuses a donor whose tag changed, even when the
// operator confirmed the old one. LanguageConfirmed records that the operator
// named an untagged track or overrode a different tag; it is the JSON-only
// record of that intent (import_queue has no per-track column).
type ImportTrackSelection struct {
	StreamIndex       int    `json:"stream_index"`
	LangISO2          string `json:"lang_iso2"`
	ProbedLangISO2    string `json:"probed_lang_iso2"`
	LanguageConfirmed bool   `json:"language_confirmed"`
	Mux               bool   `json:"mux"`
	// TrackRole is the archived track's role decided at approval (ADR-0031):
	// "reference" is timing-only and may be compressed at ingest, "archival"
	// keeps the byte copy. It is JSON-only, like the fields above; an empty
	// value is a legacy approval and reads as archival through Effective().
	TrackRole TrackRole `json:"track_role"`
	// ReuseVaultTrackID is the audio_tracks.id the worker reuses when the
	// vault already holds this language; 0 means extract it.
	ReuseVaultTrackID int64 `json:"reuse_vault_track_id"`
	// ReplaceVaultTrackID is the audio_tracks.id an operator-initiated
	// upgrade replaces in place (ADR-0015). It is extracted like an ordinary
	// track, not reused: the vault hook swaps the archived bytes and keeps the
	// row's identity. 0 means no replacement. JSON-only, like the fields
	// above: import_queue has no per-track column.
	ReplaceVaultTrackID int64 `json:"replace_vault_track_id"`
}

// ImportApproval is the intent one approval records on a queue row. Approve no
// longer creates the sync job — its target track does not exist until the
// extraction writes it — so everything the birth needs travels here.
type ImportApproval struct {
	// Tracks is the explicit selection the operator made. It must be non-empty:
	// there is no export-policy fallback.
	Tracks []ImportTrackSelection
	// LibraryCacheID is the manual arr match the operator picked; 0 keeps the
	// row's existing match.
	LibraryCacheID int64
	// ForceIgnoreTagFilter records "approve without waiting for tags": the job
	// born from this row starts queued even when the gate refuses the target.
	ForceIgnoreTagFilter bool
	// RequireExactMatch makes the approval conditional on the row still
	// carrying an automatic exact match (parse_confidence = "exact"). The
	// auto-accept gate sets it: the gate decided on a snapshot of the row, and
	// a manual pick can replace that provenance (keeping the same cache id)
	// while the donor is being probed. A zero-row write is refused rather than
	// badging a manually-matched row as auto-accepted.
	RequireExactMatch bool
	// AutoAccepted records that the gate approved this row without the
	// operator. It is a badge on one approval, not a queue state: the row is
	// extracting like any other, and a requeue drops the member so the badge
	// cannot outlive the approval that earned it.
	AutoAccepted bool
	// ReplaceSetID names the old Vault Set a whole-set upgrade replaces
	// (migration 0017, ADR-0028). 0 is the per-track legacy shape: at most one
	// ReplaceVaultTrackID is then legal. With a set id, several replacement
	// tracks are legal only when every one belongs to it.
	ReplaceSetID int64
	// RetireUnsupplied records the operator's explicit choice to retire every
	// old member the donor does not supply. It is written to
	// import_queue.retire_unsupplied so the extraction hook does not have to
	// infer the decision from JSON.
	RetireUnsupplied bool
	// StartGated is the mode that was on at approval: true (Manual) means the
	// job born from this row starts only on an explicit start or a hint, false
	// (Automatic) lets the worker claim it. It is recorded on the approval's
	// JSON document, beside force_ignore_tag_filter and auto_accepted.
	StartGated bool
}

// ApproveImportCandidate records an approval's explicit track selection, the
// optional manual match and the force-tag override, and moves the candidate
// from pending_approval to extracting in one transaction. It never consults the
// gate and never creates a sync job: the job is born where its target track is,
// and that is after this row has been extracted and archived.
//
// The selection is persisted in selected_exports_json; the legacy `donor`
// member is removed, because the donor is always the row's source_file_path.
// An empty selection is ErrImportCandidateNoTracks and leaves the row pending.
func (s *Store) ApproveImportCandidate(ctx context.Context, id int64, approval ImportApproval) error {
	libraryCacheID := approval.LibraryCacheID
	if libraryCacheID < 0 {
		return fmt.Errorf("store: import candidate %d: library cache id must be positive", id)
	}
	if err := validateImportTrackSelection(approval.Tracks, approval.ReplaceSetID); err != nil {
		return fmt.Errorf("store: import candidate %d: %w", id, err)
	}
	selectionRaw, err := json.Marshal(approval.Tracks)
	if err != nil {
		return fmt.Errorf("store: encode import candidate selection: %w", err)
	}

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin import candidate donor: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op once committed

	var (
		raw       sql.NullString
		currentID sql.NullInt64
		status    string
	)
	err = tx.QueryRowContext(ctx,
		`SELECT parsed_raw_json, matched_library_cache_id, status FROM import_queue WHERE id = ?`,
		id).Scan(&raw, &currentID, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrImportCandidateNotFound
	}
	if err != nil {
		return fmt.Errorf("store: read import candidate %d: %w", id, err)
	}
	if status != string(ImportPendingApproval) {
		return ErrImportCandidateState
	}
	if err := validateImportReplaceMembership(ctx, tx, approval.Tracks, approval.ReplaceSetID); err != nil {
		return err
	}

	var match any
	if libraryCacheID > 0 {
		var exists int
		err = tx.QueryRowContext(ctx,
			`SELECT 1 FROM arr_library_cache WHERE id = ?`, libraryCacheID).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrLibraryCacheNotFound
		}
		if err != nil {
			return fmt.Errorf("store: read library cache %d: %w", libraryCacheID, err)
		}
		if currentID.Valid && currentID.Int64 != libraryCacheID {
			return ErrImportCandidateMatchMismatch
		}
		match = libraryCacheID
	}

	doc := map[string]json.RawMessage{}
	if payload := strings.TrimSpace(raw.String); raw.Valid && payload != "" && payload != "null" {
		if err := json.Unmarshal([]byte(payload), &doc); err != nil {
			return fmt.Errorf("store: import candidate %d: parsed_raw_json is not a JSON object: %w", id, err)
		}
		if doc == nil {
			doc = map[string]json.RawMessage{}
		}
	}
	// The donor is the row's source_file_path now; drop a legacy member so no
	// second donor path can survive an approval.
	delete(doc, "donor")
	// A pending bulk language intent belongs to the row before approval, not
	// to the approval it produced: the selection records the chosen language.
	delete(doc, languageAssignmentsJSONKey)
	if approval.ForceIgnoreTagFilter {
		doc[forceJSONKey] = json.RawMessage("true")
	}
	if approval.AutoAccepted {
		doc[autoAcceptedJSONKey] = json.RawMessage("true")
	}
	// Always explicit: a missing member is a pre-feature approval and reads as
	// gated, so an Automatic approval must write false rather than drop the key.
	if approval.StartGated {
		doc[startGatedJSONKey] = json.RawMessage("true")
	} else {
		doc[startGatedJSONKey] = json.RawMessage("false")
	}
	encoded, err := json.Marshal(doc)
	if err != nil {
		return fmt.Errorf("store: encode import candidate document: %w", err)
	}

	if err := markImportExtracting(ctx, tx, id, string(selectionRaw), string(encoded), match,
		approval.RequireExactMatch, approval.ReplaceSetID, approval.RetireUnsupplied); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit import candidate approval: %w", err)
	}
	return nil
}

// validateImportTrackSelection refuses an approval that names no usable track.
// A stream index is ffprobe's container-wide index and is non-negative; a
// language is the normalised ISO 639-1 code the route matched against a fresh
// probe.
//
// A track whose probed language differs from the chosen one is an override and
// must carry the operator's confirmation; without it the approval would archive
// a language the file did not claim. An empty probed language needs no
// confirmation: naming an untagged track is itself the operator's choice.
//
// The selection is also a set: a repeated stream index would stage and write the
// same track twice, and the second write would trash the first's bytes. A second
// replacement id is legal only for a whole-set upgrade (replaceSetID > 0), where
// every entry names a member of that one set; the membership itself is checked
// against the database by validateImportReplaceMembership.
func validateImportTrackSelection(tracks []ImportTrackSelection, replaceSetID int64) error {
	if len(tracks) == 0 {
		return ErrImportCandidateNoTracks
	}
	seen := make(map[int]struct{}, len(tracks))
	var replaceStream int
	replaces := false
	for _, track := range tracks {
		if track.StreamIndex < 0 {
			return fmt.Errorf("stream index must not be negative")
		}
		if _, duplicate := seen[track.StreamIndex]; duplicate {
			return fmt.Errorf("stream index %d is selected twice", track.StreamIndex)
		}
		seen[track.StreamIndex] = struct{}{}
		// The role travels in the approval JSON, so it is validated here
		// before it can reach extraction. An empty role is a legacy approval
		// and means archival; only the two persisted values are legal.
		if track.TrackRole != "" && !track.TrackRole.Valid() {
			return fmt.Errorf("track %d has an unknown track role %q", track.StreamIndex, track.TrackRole)
		}
		// Extraction skips a reuse entry but the vault hook replaces only what
		// was extracted, so an entry naming both would silently write nothing
		// and still birth a job from a track it never touched.
		if track.ReuseVaultTrackID > 0 && track.ReplaceVaultTrackID > 0 {
			return fmt.Errorf("track %d cannot both reuse and replace vault audio", track.StreamIndex)
		}
		if track.ReplaceVaultTrackID > 0 {
			if replaces && replaceSetID <= 0 {
				return fmt.Errorf("tracks %d and %d both replace vault audio; an upgrade replaces one track",
					replaceStream, track.StreamIndex)
			}
			replaces, replaceStream = true, track.StreamIndex
		}
		chosen := strings.TrimSpace(track.LangISO2)
		if chosen == "" {
			return fmt.Errorf("track %d has no language", track.StreamIndex)
		}
		probed := strings.TrimSpace(track.ProbedLangISO2)
		if probed != "" && !strings.EqualFold(chosen, probed) && !track.LanguageConfirmed {
			return fmt.Errorf("track %d changes the probed language %q to %q without confirmation",
				track.StreamIndex, probed, chosen)
		}
	}
	return nil
}

// validateImportReplaceMembership proves every replacement id belongs to the
// named replacement set. It runs inside the approval transaction, after the row
// is known to be pending, so a tampered selection is refused before any status
// moves. A legacy per-track replacement (replaceSetID 0) is left to the writer,
// which guards the row's own set.
func validateImportReplaceMembership(ctx context.Context, q importQueueQuerier, tracks []ImportTrackSelection, replaceSetID int64) error {
	if replaceSetID <= 0 {
		return nil
	}
	seen := make(map[int64]struct{}, len(tracks))
	for _, track := range tracks {
		id := track.ReplaceVaultTrackID
		if id <= 0 {
			continue
		}
		if _, duplicate := seen[id]; duplicate {
			return fmt.Errorf("%w: track %d is replaced twice", ErrImportCandidateReplaceSet, id)
		}
		seen[id] = struct{}{}
		var setID sql.NullInt64
		err := q.QueryRowContext(ctx, `SELECT set_id FROM audio_tracks WHERE id = ?`, id).Scan(&setID)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: track %d does not exist", ErrImportCandidateReplaceSet, id)
		}
		if err != nil {
			return fmt.Errorf("store: read replacement track %d set: %w", id, err)
		}
		if !setID.Valid || setID.Int64 != replaceSetID {
			return fmt.Errorf("%w: track %d belongs to set %d, not %d",
				ErrImportCandidateReplaceSet, id, setID.Int64, replaceSetID)
		}
	}
	return nil
}

// identityJSONKey is the parsed_raw_json member holding what arr made of the
// dropped filename: the parse outcome and, when the matcher proved one row, the
// match evidence and parsed coordinates that describe that row. A row can be
// not_in_library, ambiguous or unparsed and still be unmatched.
const identityJSONKey = "identity"

// matchedByJSONKey is the identity member naming the automatic match's
// evidence kind. The value vocabulary is owned by internal/queue; the store
// only clears this member when a manual pick replaces the automatic match.
const matchedByJSONKey = "matched_by"

// exactValue is the one spelling shared by parse_confidence and the exact
// identity outcome. They are distinct vocabularies whose values coincide;
// naming it once keeps the evidence gate and both match writers in step.
const exactValue = "exact"

const (
	// parseConfidenceExact is the provenance of an automatic match, written
	// only by SetImportCandidateExactMatch. RecordImportIdentity writes nothing
	// for an exact outcome, so the two writers never race on the column.
	parseConfidenceExact = exactValue
	// parseConfidenceManual is the provenance of an operator's pick, written
	// only by SetImportCandidateLibraryMatch.
	parseConfidenceManual = "manual"
	// parseConfidenceUnmatched is the explicit resting state of a ladder miss:
	// RecordImportIdentity writes it for every non-exact outcome
	// (not_in_library, ambiguous, unparsed). The frozen `ambiguous` literal
	// stays reserved and unwritten; the identity outcome in parsed_raw_json
	// keeps the tie's distinction.
	parseConfidenceUnmatched = "unmatched"
	// identityOutcomeExact is donor.IdentityExact's value. The store cannot
	// import internal/donor (donor imports store), so the summary reader names
	// it here as the one place the match-evidence gate compares the outcome.
	// The vocabulary stays donor's; this is a comparison, not a second
	// declaration of the set.
	identityOutcomeExact = exactValue
)

// autoAcceptedJSONKey is the parsed_raw_json member recording that the gate
// approved one row without the operator. Approve writes it; requeue deletes it,
// so the badge belongs to the live approval and never survives its withdrawal.
const autoAcceptedJSONKey = "auto_accepted"

// ImportIdentity is the persisted arr parse outcome for a dropped file.
//
// Outcome's vocabulary is owned by internal/donor; this package only stores and
// returns it, so the strings are not re-declared here. MediaType is the parsed
// kind ("movie", "episode"), persisted with the outcome so the queue projection
// and the approval boundary can tell a movie from an episode without a second
// arr call.
type ImportIdentity struct {
	Outcome   string `json:"outcome"`
	Title     string `json:"title,omitempty"`
	Year      int    `json:"year,omitempty"`
	MediaType string `json:"media_type,omitempty"`
	// MatchedBy is the evidence that produced the automatic match:
	// "tmdb" | "imdb" | "tvdb" | "title_year" | "lookup". Empty when no match was written
	// (not_in_library / ambiguous / unparsed) and on a manual pick. The
	// vocabulary is owned by internal/queue; this package only stores it.
	MatchedBy string `json:"matched_by,omitempty"`
	// SeasonNumbers and EpisodeNumbers are the parsed coordinates, kept so the
	// card can show every number of a multi-episode release without a second
	// arr call. MultiEpisode is the derived "not one plain episode" flag.
	SeasonNumbers  []int `json:"season_numbers,omitempty"`
	EpisodeNumbers []int `json:"episode_numbers,omitempty"`
	MultiEpisode   bool  `json:"multi_episode,omitempty"`
	// NearestTitle and NearestYear are the not-in-library advice: the mirrored
	// row with the same title closest in year, when the mirror holds the title
	// but not at this release's coordinate. They only word the card's sentence;
	// they are never a match and never served as a library candidate.
	NearestTitle string `json:"nearest_title,omitempty"`
	NearestYear  int    `json:"nearest_year,omitempty"`
}

// RecordImportIdentity persists what arr made of the dropped filename in the
// `identity` member of parsed_raw_json and reports whether it was written.
//
// The guard is the same one the automatic matcher relies on: only a
// pending_approval row with no match may be written, so a manual pick, an
// approval or a finished row is never reopened by a late parse. No status is
// written; a non-exact outcome also writes parse_confidence='unmatched', the
// explicit resting state, while an exact outcome leaves the column for
// SetImportCandidateExactMatch to own. Other document members (such as
// force_ignore_tag_filter) are preserved. A refused write returns false, nil.
func (s *Store) RecordImportIdentity(ctx context.Context, id int64, identity ImportIdentity) (bool, error) {
	encodedIdentity, err := json.Marshal(identity)
	if err != nil {
		return false, fmt.Errorf("store: encode import candidate %d identity: %w", id, err)
	}

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("store: begin import candidate %d identity: %w", id, err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op once committed

	var (
		raw       sql.NullString
		matchedID sql.NullInt64
		status    string
	)
	err = tx.QueryRowContext(ctx,
		`SELECT parsed_raw_json, matched_library_cache_id, status FROM import_queue WHERE id = ?`,
		id).Scan(&raw, &matchedID, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrImportCandidateNotFound
	}
	if err != nil {
		return false, fmt.Errorf("store: read import candidate %d: %w", id, err)
	}
	if status != string(ImportPendingApproval) || matchedID.Valid {
		// The row moved on: a late parse must not reopen or rewrite it.
		return false, nil
	}

	doc := map[string]json.RawMessage{}
	if payload := strings.TrimSpace(raw.String); raw.Valid && payload != "" && payload != "null" {
		if err := json.Unmarshal([]byte(payload), &doc); err != nil {
			return false, fmt.Errorf("store: import candidate %d: parsed_raw_json is not a JSON object: %w", id, err)
		}
		if doc == nil {
			doc = map[string]json.RawMessage{}
		}
	}
	doc[identityJSONKey] = encodedIdentity
	encoded, err := json.Marshal(doc)
	if err != nil {
		return false, fmt.Errorf("store: encode import candidate %d identity: %w", id, err)
	}

	statusClause, statusArgs := importStatusEquals("status", ImportPendingApproval)
	set := `parsed_raw_json = ?, updated_at = CURRENT_TIMESTAMP`
	args := []any{string(encoded)}
	if identity.Outcome != identityOutcomeExact {
		// A non-exact outcome is an explicit miss: the literal is written in
		// the same guarded UPDATE. An exact outcome leaves the column alone
		// because SetImportCandidateExactMatch follows and owns `exact`.
		set = `parsed_raw_json = ?, parse_confidence = ?, updated_at = CURRENT_TIMESTAMP`
		args = append(args, parseConfidenceUnmatched)
	}
	args = append(args, id)
	args = append(args, statusArgs...)
	res, err := tx.ExecContext(ctx,
		`UPDATE import_queue SET `+set+
			` WHERE id = ? AND `+statusClause+` AND matched_library_cache_id IS NULL`,
		args...)
	if err != nil {
		return false, fmt.Errorf("store: record import candidate %d identity: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: record import candidate %d identity rows: %w", id, err)
	}
	if n != 1 {
		return false, nil
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("store: commit import candidate %d identity: %w", id, err)
	}
	return true, nil
}

// sqliteTimestampLayout is how the schema's DATETIME defaults are written:
// CURRENT_TIMESTAMP produces "YYYY-MM-DD HH:MM:SS" in UTC.
const sqliteTimestampLayout = "2006-01-02 15:04:05"

// ParseTimestamp decodes a stored DATETIME value. ok is false for an empty or
// unrecognised value, so a caller can fail closed instead of guessing a time.
func ParseTimestamp(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{sqliteTimestampLayout, "2006-01-02 15:04:05.999999999", time.RFC3339Nano, time.RFC3339} {
		if parsed, err := time.ParseInLocation(layout, raw, time.UTC); err == nil {
			return parsed.UTC(), true
		}
	}
	return time.Time{}, false
}

// FormatTimestampRFC3339 renders a stored DATETIME as RFC 3339 UTC, or "" when
// it is empty or unparseable. Queue consumers compute elapsed time from it, so a
// bad timestamp must read as absent, never as now.
func FormatTimestampRFC3339(raw string) string {
	parsed, ok := ParseTimestamp(raw)
	if !ok {
		return ""
	}
	return parsed.Format(time.RFC3339)
}

// ImportCandidateSummary is one pending approval-queue row joined with the
// matched arr library target. Eligibility and TargetPath come from that target
// (arr_library_cache), never from the donor, so a legacy donor
// self-classification cannot surface through them.
type ImportCandidateSummary struct {
	ID               int64
	SourceFilePath   string
	Filename         string
	FileSize         int64
	Status           string
	Title            string
	MediaType        string
	Year             int
	SeasonNumber     *int
	EpisodeNumber    *int
	TargetPath       string
	OriginalLanguage string
	AudioLanguages   string
	Eligibility      string
	// MatchedLibraryCacheID is the arr_library_cache row this row is matched
	// to; 0 when unmatched. The donor selection and the shared state projection
	// both need the identity, not just the flag.
	MatchedLibraryCacheID int64
	// Matched reports whether the row is linked to an arr_library_cache row;
	// LibraryTitle is that row's title. An unmatched row needs a manual match
	// before approve can hand media identity to extraction.
	Matched      bool
	LibraryTitle string
	// MatchedArrInstanceID/MatchedArrInstanceName and RootFolder are the
	// matched target's arr context (its instance and the instance's root folder
	// the snapshot was taken from). They are read-only presentation data for the
	// queue filters: 0/"" when the row has no arr match, so the queue's "no arr
	// match" bucket can reach an unmatched row deliberately (#543).
	MatchedArrInstanceID   int64
	MatchedArrInstanceName string
	RootFolder             string
	// ParseConfidence is how the current match was made: "exact" when the
	// automatic matcher proved a single exact candidate, "manual" when an
	// operator picked it, "unmatched" when the ladder's non-exact outcome was
	// recorded. It is empty only for a legacy row (or a row whose match
	// predates the vocabulary). It is derived from the column, never inferred
	// from the presence of a match, because a manual pick and an automatic one
	// are the same persistence but different provenance.
	ParseConfidence string
	// IdentityOutcome, ParsedTitle, ParsedYear and ParsedMediaType are the
	// persisted arr parse result (the `identity` member of parsed_raw_json).
	// They answer "what did arr make of the dropped filename", which is what a
	// not-in-library row shows; they are empty for a row never parsed.
	IdentityOutcome string
	ParsedTitle     string
	ParsedYear      int
	ParsedMediaType string
	// MatchedBy is the persisted match evidence ("tmdb" | "imdb" | "tvdb" |
	// "title_year" | "lookup"). It is only meaningful when ParseConfidence is exact; a
	// manual pick leaves it empty and a legacy exact row may have none, in which
	// case the card shows "—" rather than guessing.
	MatchedBy string
	// ParsedSeasonNumbers, ParsedEpisodeNumbers and ParsedMultiEpisode are the
	// persisted parse coordinates, so a multi-episode donor shows every number
	// without a second arr call.
	ParsedSeasonNumbers  []int
	ParsedEpisodeNumbers []int
	ParsedMultiEpisode   bool
	// ParsedNearestTitle and ParsedNearestYear are the persisted nearest-match
	// advice for a not_in_library row: the mirrored title closest to the parse,
	// held server-side to word the sentence and never served as a candidate.
	ParsedNearestTitle string
	ParsedNearestYear  int
	// AutoAccepted reports that the gate approved this row without the
	// operator; it is cleared by a requeue.
	AutoAccepted bool
	// LanguageAssignments is the pending bulk language intent: stream index ->
	// normalised ISO 639-1 code. It is read from parsed_raw_json and cleared
	// when the row leaves pending_approval. The listing merges it with the
	// request's `assign=` preview, query winning, before deriving the verdict.
	LanguageAssignments map[int]string
	// ErrorMessage is the recorded extraction error for a failed row; empty
	// otherwise.
	ErrorMessage string
	// DismissedAt records the operator's acknowledgement of a failed row
	// (migration 0013). It is written only on a failed row and never cleared,
	// so the failed status and its error survive a dismissal; empty means the
	// row is still undismissed.
	DismissedAt string
	// Stage is the in-flight extraction stage (migration 0021; the ImportStage
	// vocabulary). Empty outside an extracting attempt, or for a row approved
	// before the column existed.
	Stage string
	// StartedAt is when the current claim started, stored as the schema's
	// DATETIME text; empty for a row that has never been claimed. It survives a
	// retry so elapsed time is honest.
	StartedAt string
	// UpdatedAt is the row's last write, stored as DATETIME text. The donor
	// listing uses it for the completed grace window and the page for elapsed
	// time.
	UpdatedAt string
	// CreatedAt is when the row entered the queue, stored as the schema's
	// DATETIME text. ADR-0026's boundary compares it with watch.options' last
	// write, so a row queued before automatic mode took effect stays the
	// operator's. It is gate evidence, not API data: no route serves it.
	CreatedAt string
}

// importCandidateSummarySelect is the column list and joins both summary reads
// use, so a single row and the pending list can never disagree about what a
// summary contains. The arr instance comes from the cache row, falling back to
// the queue row's own matched_arr_instance_id: that copy survives the cache row
// being deleted (the FK nulls only the cache link), and the instance name is
// joined through the same expression so a vanished cache still names its arr.
const importCandidateSummarySelect = `
		SELECT iq.id, iq.source_file_path, iq.filename, iq.file_size, iq.status,
		       iq.parsed_raw_json, iq.matched_library_cache_id,
		       alc.title, alc.media_type, alc.year, alc.season_number, alc.episode_number,
		       alc.target_file_path, alc.original_language_iso2,
		       alc.audio_languages_json, alc.eligibility_status,
		       COALESCE(iq.parse_confidence, ''), COALESCE(iq.error_message, ''),
		       COALESCE(iq.dismissed_at, ''), COALESCE(iq.stage, ''),
		       COALESCE(iq.started_at, ''), COALESCE(iq.updated_at, ''),
		       COALESCE(iq.created_at, ''),
		       COALESCE(alc.arr_instance_id, iq.matched_arr_instance_id, 0),
		       COALESCE(ai.name, ''),
		       COALESCE(alc.root_folder_path, '')
		FROM import_queue iq
		LEFT JOIN arr_library_cache alc ON alc.id = iq.matched_library_cache_id
		LEFT JOIN arr_instances ai
		       ON ai.id = COALESCE(alc.arr_instance_id, iq.matched_arr_instance_id)`

// scanImportCandidateSummary decodes one summary row. Target and eligibility
// are read from the arr_library_cache join; from parsed_raw_json this reader
// resolves the identity outcome.
func scanImportCandidateSummary(row rowScanner) (ImportCandidateSummary, error) {
	var (
		c                  ImportCandidateSummary
		raw                sql.NullString
		matchedID          sql.NullInt64
		title, mediaType   sql.NullString
		year               sql.NullInt64
		season, episode    sql.NullInt64
		target, origLang   sql.NullString
		audioLangs, eligib sql.NullString
		parseConfidence    string
		errorMessage       string
		dismissedAt        string
		stage              string
		startedAt          string
		updatedAt          string
		createdAt          string
		arrInstanceID      sql.NullInt64
		arrInstanceName    sql.NullString
		rootFolder         sql.NullString
	)
	if err := row.Scan(&c.ID, &c.SourceFilePath, &c.Filename, &c.FileSize, &c.Status,
		&raw, &matchedID, &title, &mediaType, &year, &season, &episode,
		&target, &origLang, &audioLangs, &eligib, &parseConfidence, &errorMessage,
		&dismissedAt, &stage, &startedAt, &updatedAt, &createdAt,
		&arrInstanceID, &arrInstanceName, &rootFolder); err != nil {
		return ImportCandidateSummary{}, err
	}
	c.ParseConfidence = parseConfidence
	c.ErrorMessage = errorMessage
	c.DismissedAt = dismissedAt
	c.Stage = stage
	c.StartedAt = startedAt
	c.UpdatedAt = updatedAt
	c.CreatedAt = createdAt
	c.Matched = matchedID.Valid
	c.MatchedLibraryCacheID = matchedID.Int64
	c.LibraryTitle = title.String
	c.Title = title.String
	c.MediaType = mediaType.String
	c.MatchedArrInstanceID = arrInstanceID.Int64
	c.MatchedArrInstanceName = arrInstanceName.String
	c.RootFolder = rootFolder.String
	c.Year = int(year.Int64)
	if season.Valid {
		v := int(season.Int64)
		c.SeasonNumber = &v
	}
	if episode.Valid {
		v := int(episode.Int64)
		c.EpisodeNumber = &v
	}
	c.TargetPath = target.String
	c.OriginalLanguage = origLang.String
	c.AudioLanguages = audioLangs.String
	c.Eligibility = eligib.String
	if raw.Valid && strings.TrimSpace(raw.String) != "" {
		var doc map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw.String), &doc); err != nil {
			return ImportCandidateSummary{}, fmt.Errorf("import candidate %d: parsed_raw_json is not an object: %w", c.ID, err)
		}
		if blob, ok := doc[identityJSONKey]; ok {
			var identity ImportIdentity
			if err := json.Unmarshal(blob, &identity); err != nil {
				return ImportCandidateSummary{}, fmt.Errorf("decode import candidate %d identity: %w", c.ID, err)
			}
			c.IdentityOutcome = identity.Outcome
			c.ParsedTitle = identity.Title
			c.ParsedYear = identity.Year
			c.ParsedMediaType = identity.MediaType
			// Match evidence is meaningful only when both the column and the
			// persisted outcome say exact. A manual pick, a legacy exact row
			// with no evidence, and a stale blob left by a losing race all read
			// as no evidence, so every consumer gets the same answer.
			if parseConfidence == parseConfidenceExact && identity.Outcome == identityOutcomeExact {
				c.MatchedBy = identity.MatchedBy
			}
			c.ParsedSeasonNumbers = identity.SeasonNumbers
			c.ParsedEpisodeNumbers = identity.EpisodeNumbers
			c.ParsedMultiEpisode = identity.MultiEpisode
			c.ParsedNearestTitle = identity.NearestTitle
			c.ParsedNearestYear = identity.NearestYear
		}
		if blob, ok := doc[autoAcceptedJSONKey]; ok {
			if err := json.Unmarshal(blob, &c.AutoAccepted); err != nil {
				return ImportCandidateSummary{}, fmt.Errorf("decode import candidate %d auto_accepted: %w", c.ID, err)
			}
		}
		if blob, ok := doc[languageAssignmentsJSONKey]; ok {
			assignments, err := decodeLanguageAssignments(c.ID, blob)
			if err != nil {
				return ImportCandidateSummary{}, err
			}
			c.LanguageAssignments = assignments
		}
	}
	if c.Eligibility == "" {
		c.Eligibility = "missing_target"
	}
	return c, nil
}

// ImportCandidateSummaryByID reads one queue row in the same shape the list
// serves, so a route that changed a row can report the match state the list
// would show for it without re-deriving it. ok is false for an unknown id.
func (s *Store) ImportCandidateSummaryByID(ctx context.Context, id int64) (ImportCandidateSummary, bool, error) {
	row := s.DB.QueryRowContext(ctx, importCandidateSummarySelect+`
		WHERE iq.id = ?`, id)
	summary, err := scanImportCandidateSummary(row)
	if errors.Is(err, sql.ErrNoRows) {
		return ImportCandidateSummary{}, false, nil
	}
	if err != nil {
		return ImportCandidateSummary{}, false, fmt.Errorf("store: read import candidate %d: %w", id, err)
	}
	return summary, true, nil
}

// ListPendingImportCandidates returns every donor awaiting approval, newest
// queue id last, with the matched target attached.
//
// TargetPath and Eligibility come from the matched arr_library_cache row;
// Eligibility falls back to "missing_target" when the row has no cache match.
// A legacy "gate" member inside parsed_raw_json is ignored: donor ingestion is
// never tag-gated (ADR-0005), so a serialized donor verdict is not evidence
// about the target.
func (s *Store) ListPendingImportCandidates(ctx context.Context) ([]ImportCandidateSummary, error) {
	statusClause, statusArgs := importStatusEquals("iq.status", ImportPendingApproval)
	return s.listImportCandidates(ctx, "pending import candidates",
		` WHERE `+statusClause+`
		ORDER BY iq.created_at, iq.id`, statusArgs...)
}

// ListImportCandidates returns every queue row in the same summary shape as
// ListPendingImportCandidates, whatever its status, newest queue id last.
//
// It is the donor listing's join source: import_queue.source_file_path is
// UNIQUE, so the caller can map rows by canonical path and attach at most one
// candidate to each file the watch folder actually holds. It is a SELECT only;
// no status is inspected or written.
func (s *Store) ListImportCandidates(ctx context.Context) ([]ImportCandidateSummary, error) {
	return s.listImportCandidates(ctx, "import candidates", `
		ORDER BY iq.created_at, iq.id`)
}

// listImportCandidates runs the shared summary select with whereOrder appended
// and args bound to it. Both reads scan the rows through the same decoder, so a
// single row, the pending list and the all-status list can never disagree about
// the shape.
func (s *Store) listImportCandidates(ctx context.Context, label, whereOrder string, args ...any) ([]ImportCandidateSummary, error) {
	rows, err := s.DB.QueryContext(ctx, importCandidateSummarySelect+whereOrder, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list %s: %w", label, err)
	}
	defer rows.Close()

	out := []ImportCandidateSummary{}
	for rows.Next() {
		c, err := scanImportCandidateSummary(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan %s: %w", label, err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate %s: %w", label, err)
	}
	return out, nil
}

// RejectImportCandidate withdraws a candidate awaiting approval:
// pending_approval -> ignored. A row in any other status is a state conflict,
// so a double click cannot rewrite a finished row, and an unknown id is not
// found.
func (s *Store) RejectImportCandidate(ctx context.Context, id int64) error {
	if err := assertImportMove(ImportPendingApproval, ImportIgnored); err != nil {
		return fmt.Errorf("store: reject import candidate %d: %w", id, err)
	}
	return s.transitionImport(ctx, id, ImportIgnored, fixedImportStateMiss(ErrImportCandidateState), "")
}

// RequeueImportCandidate withdraws an approved extraction before it finishes:
// extracting -> pending_approval. It is a move between non-terminal states, so
// it never revives failed (ADR-0021); the row becomes genuinely approvable
// again, and a later Approve overwrites the withdrawn selection.
//
// A refused requeue names the domain the row is stuck in rather than one fixed
// sentinel: a pending_approval row reports ErrImportCandidateState, an
// extracting or terminal row ErrImportExtractionState. A rejected row is not a
// requeue source at all — Restore is its own event — so this method's narrowed
// guard refuses it instead of reopening it.
//
// The requeue also drops the auto_accepted member: the badge records one
// approval, and a row back in the queue has no approval to show.
func (s *Store) RequeueImportCandidate(ctx context.Context, id int64) error {
	return s.reopenImportCandidate(ctx, id, ImportExtracting, importStateMissFromStatus)
}

// RestoreImportCandidate returns a rejected candidate to the approval queue:
// ignored -> pending_approval. Restore is the recovery from a rejection, so an
// ignored row is not terminal; the narrowed guard admits only an ignored row,
// and a pending, extracting or finished row reports ErrImportCandidateState
// rather than a silent success.
func (s *Store) RestoreImportCandidate(ctx context.Context, id int64) error {
	return s.reopenImportCandidate(ctx, id, ImportIgnored, fixedImportStateMiss(ErrImportCandidateState))
}

// reopenImportCandidate is the shared body of the two moves back into the
// approval queue. from names the one status the event may move, so the guarded
// UPDATE admits that source alone even though pending_approval has two sources
// in the transition table. The withdrawn approval's durable columns (replace
// set, retire choice and attempt progress) are cleared, and every JSON member
// that records one approval — the auto_accepted badge, the force override and
// the pending bulk language assignments — is dropped from the document. The
// force intent is per approval (#506): a reopened row has none, so a later
// unforced Approve cannot birth a forced job. The language assignments are the
// same kind of per-approval intent: a restored row must not inherit a language
// the operator did not just choose.
func (s *Store) reopenImportCandidate(ctx context.Context, id int64, from ImportStatus, miss importStateMiss) error {
	if err := assertImportMove(from, ImportPendingApproval); err != nil {
		return fmt.Errorf("store: reopen import candidate %d from %s: %w", id, from, err)
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin import candidate %d reopen from %s: %w", id, from, err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op once committed

	var raw sql.NullString
	err = tx.QueryRowContext(ctx,
		`SELECT parsed_raw_json FROM import_queue WHERE id = ?`, id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrImportCandidateNotFound
	}
	if err != nil {
		return fmt.Errorf("store: read import candidate %d: %w", id, err)
	}
	// A reopened row has no approval, so it also has no whole-set upgrade
	// intent: clear both durable approval columns as well as the badge and the
	// force override. Leaving them behind would make the next approval inherit a
	// set, a retire_missing choice or a tag-filter override the operator never
	// made. The withdrawn attempt's progress columns are cleared too:
	// stage/started_at describe one attempt, and a pending row must never be
	// served with an in-flight stage.
	set := "replace_set_id = NULL, retire_unsupplied = 0, stage = NULL, started_at = NULL"
	setArgs := []any(nil)
	docSet, docArgs, err := encodeWithoutJSONMembers(id, raw, autoAcceptedJSONKey, forceJSONKey, languageAssignmentsJSONKey)
	if err != nil {
		// A corrupt document must not wedge the queue: withdrawing the
		// approval is the operator's recovery, so the status move still runs
		// and only the badge removal is skipped.
		slog.Default().Warn("store: reopen leaving a malformed parsed_raw_json untouched",
			"component", "store", "queue_id", id, "from", string(from), "error", err)
	} else if docSet != "" {
		set += ", " + docSet
		setArgs = docArgs
	}
	if err := transitionImportRowFrom(ctx, tx, id, from, ImportPendingApproval, miss, set, setArgs...); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit import candidate %d reopen from %s: %w", id, from, err)
	}
	return nil
}

// clearIdentityMatchEvidence removes matched_by from the identity member and
// returns the SET fragment that writes the document back. A blank document, a
// missing identity, or no evidence yields an empty fragment; malformed JSON is
// an error the caller treats as non-fatal, because a corrupt document must not
// block an operator's pick.
func clearIdentityMatchEvidence(id int64, raw sql.NullString) (string, []any, error) {
	payload := strings.TrimSpace(raw.String)
	if !raw.Valid || payload == "" || payload == "null" {
		return "", nil, nil
	}
	doc := map[string]json.RawMessage{}
	if err := json.Unmarshal([]byte(payload), &doc); err != nil {
		return "", nil, fmt.Errorf("store: import candidate %d: parsed_raw_json is not a JSON object: %w", id, err)
	}
	blob, ok := doc[identityJSONKey]
	if !ok {
		return "", nil, nil
	}
	identity := map[string]json.RawMessage{}
	if err := json.Unmarshal(blob, &identity); err != nil {
		return "", nil, fmt.Errorf("store: import candidate %d: identity is not a JSON object: %w", id, err)
	}
	if _, ok := identity[matchedByJSONKey]; !ok {
		return "", nil, nil
	}
	delete(identity, matchedByJSONKey)
	encodedIdentity, err := json.Marshal(identity)
	if err != nil {
		return "", nil, fmt.Errorf("store: encode import candidate %d identity: %w", id, err)
	}
	doc[identityJSONKey] = encodedIdentity
	encoded, err := json.Marshal(doc)
	if err != nil {
		return "", nil, fmt.Errorf("store: encode import candidate %d document: %w", id, err)
	}
	return "parsed_raw_json = ?", []any{string(encoded)}, nil
}

// encodeWithoutJSONMembers removes every named member from parsed_raw_json and
// returns the SET fragment that writes the document back. A blank document or
// none of the members present yields an empty fragment, so the caller's UPDATE
// leaves the column untouched; malformed JSON is an error rather than a
// silently discarded document.
func encodeWithoutJSONMembers(id int64, raw sql.NullString, keys ...string) (string, []any, error) {
	payload := strings.TrimSpace(raw.String)
	if !raw.Valid || payload == "" || payload == "null" {
		return "", nil, nil
	}
	doc := map[string]json.RawMessage{}
	if err := json.Unmarshal([]byte(payload), &doc); err != nil {
		return "", nil, fmt.Errorf("store: import candidate %d: parsed_raw_json is not a JSON object: %w", id, err)
	}
	present := false
	for _, key := range keys {
		if _, ok := doc[key]; !ok {
			continue
		}
		delete(doc, key)
		present = true
	}
	if !present {
		return "", nil, nil
	}
	encoded, err := json.Marshal(doc)
	if err != nil {
		return "", nil, fmt.Errorf("store: encode import candidate %d document: %w", id, err)
	}
	return "parsed_raw_json = ?", []any{string(encoded)}, nil
}

// MarkImportCompleted records a successful extraction: extracting -> completed.
// completed is terminal, so a second finish is a state conflict.
func (s *Store) MarkImportCompleted(ctx context.Context, id int64) error {
	if err := assertImportMove(ImportExtracting, ImportCompleted); err != nil {
		return fmt.Errorf("store: complete import candidate %d: %w", id, err)
	}
	return s.transitionImport(ctx, id, ImportCompleted, fixedImportStateMiss(ErrImportExtractionState), "error_message = ?, stage = NULL", "")
}

// MarkImportFailed dead-letters an extracting row with errorMessage:
// extracting -> failed. failed is terminal, so a later finish is a state
// conflict and keeps the first recorded outcome.
func (s *Store) MarkImportFailed(ctx context.Context, id int64, errorMessage string) error {
	if err := assertImportMove(ImportExtracting, ImportFailed); err != nil {
		return fmt.Errorf("store: fail import candidate %d: %w", id, err)
	}
	return s.transitionImport(ctx, id, ImportFailed, fixedImportStateMiss(ErrImportExtractionState), "error_message = ?, stage = NULL", errorMessage)
}

// transitionImport runs one guarded status move on the pool connection.
func (s *Store) transitionImport(ctx context.Context, id int64, to ImportStatus, miss importStateMiss, set string, setArgs ...any) error {
	return transitionImportRow(ctx, s.DB, id, to, miss, set, setArgs...)
}

// importQueueQuerier is the subset of *sql.DB and *sql.Tx one guarded status
// move needs, so Approve can make its move inside the transaction that also
// writes the approval's columns.
type importQueueQuerier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// markImportExtracting is the only writer that enters ImportExtracting: Approve
// passes its selection, encoded document and optional match, so one table-guarded
// UPDATE records the intent and moves the row. The guard admits exactly the
// source statuses importTransitions declares, and a zero-row write is classified
// by re-reading the row.
func markImportExtracting(ctx context.Context, tx *sql.Tx, id int64, selectionRaw, document string, match any, requireExactMatch bool, replaceSetID int64, retireUnsupplied bool) error {
	if err := assertImportMove(ImportPendingApproval, ImportExtracting); err != nil {
		return fmt.Errorf("store: approve import candidate %d: %w", id, err)
	}
	extraWhere, extraArgs := "", []any(nil)
	if requireExactMatch {
		// The gate's evidence guard: the provenance is read in the same
		// UPDATE that writes the approval, so a manual pick cannot be
		// badged as automatic. parseConfidenceExact is the owner's spelling.
		extraWhere = "parse_confidence = ?"
		extraArgs = []any{parseConfidenceExact}
	}
	return transitionImportRowWhere(ctx, tx, id, ImportExtracting, fixedImportStateMiss(ErrImportCandidateState),
		extraWhere, extraArgs,
		`selected_exports_json = ?, parsed_raw_json = ?,
		     matched_library_cache_id = COALESCE(?, matched_library_cache_id),
		     replace_set_id = ?, retire_unsupplied = ?,
		     stage = NULL, started_at = NULL`,
		selectionRaw, document, match, nullableID(replaceSetID), retireUnsupplied)
}

// importStateMiss names the error a refused guarded move reports, given the
// status the row actually holds. Most moves have one legal source, so their
// sentinel is fixed; requeue can be refused from either side of the lifecycle
// and lets the row decide.
type importStateMiss func(current ImportStatus) error

// fixedImportStateMiss reports err whatever status the row holds.
func fixedImportStateMiss(err error) importStateMiss {
	return func(ImportStatus) error { return err }
}

// importStateMissFromStatus reports the sentinel of the lifecycle domain the row
// is stuck in. A row still on the approval side (pending_approval, or ignored,
// which is the withdrawal of an approval) failed an approval-side request; an
// extracting or terminal row failed an extraction-side one.
func importStateMissFromStatus(current ImportStatus) error {
	switch current {
	case ImportPendingApproval, ImportIgnored:
		return ErrImportCandidateState
	default:
		return ErrImportExtractionState
	}
}

// transitionImportRow performs one table-guarded move into to, optionally
// carrying extra SET assignments. A zero-row write is classified by re-reading
// the row on the same connection: a vanished row is ErrImportCandidateNotFound,
// otherwise miss wraps the current status.
func transitionImportRow(ctx context.Context, q importQueueQuerier, id int64, to ImportStatus, miss importStateMiss, set string, setArgs ...any) error {
	return transitionImportRowWhere(ctx, q, id, to, miss, "", nil, set, setArgs...)
}

// transitionImportRowFrom performs one move into to whose guard is narrowed to
// a single declared source. Two events share a target status (Requeue and
// Restore both land on pending_approval), so each named method admits only its
// own source rather than every source the table names.
func transitionImportRowFrom(ctx context.Context, q importQueueQuerier, id int64, from, to ImportStatus, miss importStateMiss, set string, setArgs ...any) error {
	clause, guardArgs := importMoveClause("status", []ImportStatus{from})
	return transitionImportRowGuarded(ctx, q, id, to, miss, clause, guardArgs, "", nil, set, setArgs...)
}

// transitionImportRowWhere is transitionImportRow with one extra WHERE
// predicate, for a move whose legality also depends on a row fact other than
// status (the gate's exact-match evidence). A zero-row write is classified
// exactly as the plain move's: a vanished row is ErrImportCandidateNotFound,
// otherwise miss wraps the current status.
func transitionImportRowWhere(ctx context.Context, q importQueueQuerier, id int64, to ImportStatus, miss importStateMiss, extraWhere string, extraArgs []any, set string, setArgs ...any) error {
	clause, guardArgs := importTransitionClause("status", to)
	return transitionImportRowGuarded(ctx, q, id, to, miss, clause, guardArgs, extraWhere, extraArgs, set, setArgs...)
}

// transitionImportRowGuarded runs one status UPDATE with the caller-supplied
// source predicate. The clause and its args are always derived from a named
// transition or an explicit source list, never from caller input.
func transitionImportRowGuarded(ctx context.Context, q importQueueQuerier, id int64, to ImportStatus, miss importStateMiss, clause string, guardArgs []any, extraWhere string, extraArgs []any, set string, setArgs ...any) error {
	assignments := "status = ?"
	args := []any{string(to)}
	if set != "" {
		assignments += ", " + set
		args = append(args, setArgs...)
	}
	args = append(args, id)
	args = append(args, guardArgs...)
	where := "id = ? AND " + clause
	if extraWhere != "" {
		where += " AND " + extraWhere
		args = append(args, extraArgs...)
	}
	res, err := q.ExecContext(ctx,
		`UPDATE import_queue SET `+assignments+`, updated_at = CURRENT_TIMESTAMP
		 WHERE `+where, args...)
	if err != nil {
		return fmt.Errorf("store: transition import candidate %d to %s: %w", id, to, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: transition import candidate %d to %s rows: %w", id, to, err)
	}
	if n == 1 {
		return nil
	}
	var current string
	qerr := q.QueryRowContext(ctx, `SELECT status FROM import_queue WHERE id = ?`, id).Scan(&current)
	if errors.Is(qerr, sql.ErrNoRows) {
		return ErrImportCandidateNotFound
	}
	if qerr != nil {
		return fmt.Errorf("store: read import candidate %d: %w", id, qerr)
	}
	return fmt.Errorf("%w (status %q)", miss(ImportStatus(current)), current)
}

// assertImportMove makes a named method state the move it claims to make. If a
// future table edit removes that move, the method fails loudly instead of
// silently doing nothing.
func assertImportMove(from, to ImportStatus) error {
	if CanTransitionImport(from, to) {
		return nil
	}
	return fmt.Errorf("import transition %q -> %q is not declared", from, to)
}

// DismissFailedImportCandidate records the operator's acknowledgement of a
// failed row: it sets dismissed_at and leaves the terminal status and its
// recorded error untouched. Dismissal is not a status move — importTransitions
// deliberately has no move out of failed — so it is a marker on the one state
// where it means anything.
//
// The UPDATE is guarded on failed and on an unset marker, so only a failed,
// undismissed row is written. A second dismiss (or a row in any other status)
// writes nothing and is reported as ErrImportCandidateState with the row's
// current status rather than as a silent success; an unknown id is
// ErrImportCandidateNotFound.
func (s *Store) DismissFailedImportCandidate(ctx context.Context, id int64) error {
	res, err := s.DB.ExecContext(ctx, `
		UPDATE import_queue
		SET dismissed_at = CURRENT_TIMESTAMP, updated_at = CURRENT_TIMESTAMP
		WHERE id = ? AND status = ? AND dismissed_at IS NULL`,
		id, string(ImportFailed))
	if err != nil {
		return fmt.Errorf("store: dismiss import candidate %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: dismiss import candidate %d rows: %w", id, err)
	}
	if n == 1 {
		return nil
	}
	var (
		current   string
		dismissed sql.NullString
	)
	qerr := s.DB.QueryRowContext(ctx,
		`SELECT status, dismissed_at FROM import_queue WHERE id = ?`, id).
		Scan(&current, &dismissed)
	if errors.Is(qerr, sql.ErrNoRows) {
		return ErrImportCandidateNotFound
	}
	if qerr != nil {
		return fmt.Errorf("store: read import candidate %d: %w", id, qerr)
	}
	if dismissed.Valid {
		return fmt.Errorf("%w (status %q, already dismissed)", ErrImportCandidateState, current)
	}
	return fmt.Errorf("%w (status %q)", ErrImportCandidateState, current)
}

// ImportExtractionJob is the extraction worker's view of an approved row: the
// donor file to extract from and the explicit track selection the approval
// recorded. SelectedTracks is decoded from selected_exports_json; malformed JSON
// yields an empty selection, which the worker fails the row for rather than
// stalls on.
//
// Match metadata is joined from arr_library_cache so the vault hand-off can
// name and catalogue the published track; those fields are empty/zero when the
// candidate is unmatched.
type ImportExtractionJob struct {
	ID               int64
	SourceFilePath   string
	Filename         string
	FileSize         int64
	SelectedTracks   []ImportTrackSelection
	OriginalLanguage string
	// MatchedLibraryCacheID is the arr_library_cache row this approval targets
	// (0 when the row has no match). The extraction→sync-job step needs it: the
	// job is keyed by the target track and the library identity together. The
	// archive hook also resolves the episode title from it, so the title is
	// never a second copy of a column this read joined.
	MatchedLibraryCacheID int64
	// TargetVideoPath is the file the extracted dub is destined for: the
	// matched arr_library_cache row's target.
	TargetVideoPath string
	// MediaFolderPath is the matched arr_library_cache row's folder: the movie
	// folder, or the show folder for an episode. The write path projects the
	// vault folder from TargetVideoPath and uses this only as the title-folder
	// hint. Empty when unmatched.
	MediaFolderPath string
	// IMDBID is the matched arr row's IMDb id, used by {ImdbId} in the archive
	// stem. The vault listing and the organiser fill the same token from
	// arr_library_cache, so the write path must too or every fresh archive
	// lands at a stem the projection calls needs_organise. Empty when the
	// mirror does not know it.
	IMDBID string
	// ForceIgnoreTagFilter is the operator's "approve without waiting for tags"
	// intent, recorded on the queue row at approval. It wins over the gate where
	// the sync job is born.
	ForceIgnoreTagFilter bool
	// StartGated is the mode that was on at approval, decoded from the same
	// document. A missing member means a pre-feature approval: its posture is
	// unknowable, so it reads as Manual (gated), never as a silent automatic
	// approval.
	StartGated bool
	// ReplaceSetID is the old Vault Set a whole-set upgrade replaces (0 for an
	// ordinary archive or a legacy per-track replacement). RetireUnsupplied
	// records the operator's explicit choice to retire every old member the
	// donor does not supply, so the hook never infers it from JSON.
	ReplaceSetID     int64
	RetireUnsupplied bool
	// Match metadata from arr_library_cache (media_type is "movie" or
	// "episode"; empty when the donor has no matched target).
	Title         string
	MediaType     string
	Year          int
	TMDBID        int64
	TVDBID        int64
	SeasonNumber  *int
	EpisodeNumber *int
}

// NextImportExtraction returns the oldest row awaiting extraction, or ok=false
// when no row is in the extracting state. The worker consumes rows one at a
// time (concurrency 1), so a single-row read is enough.
func (s *Store) NextImportExtraction(ctx context.Context) (ImportExtractionJob, bool, error) {
	var (
		job                               ImportExtractionJob
		orig, title, mediaType, raw       sql.NullString
		selection, cacheTarget            sql.NullString
		cacheFolder, cacheIMDB            sql.NullString
		cacheID                           sql.NullInt64
		year, tmdb, tvdb, season, episode sql.NullInt64
	)
	statusClause, statusArgs := importStatusEquals("iq.status", ImportExtracting)
	err := s.DB.QueryRowContext(ctx, `
		SELECT iq.id, iq.source_file_path, iq.filename, iq.file_size,
		       iq.selected_exports_json, iq.parsed_raw_json, alc.original_language_iso2,
		       alc.title, alc.media_type, alc.year, alc.tmdb_id, alc.tvdb_id,
		       alc.season_number, alc.episode_number, alc.target_file_path,
		       alc.media_folder_path, alc.imdb_id,
		       iq.matched_library_cache_id,
		       COALESCE(iq.replace_set_id, 0), iq.retire_unsupplied
		FROM import_queue iq
		LEFT JOIN arr_library_cache alc ON alc.id = iq.matched_library_cache_id
		WHERE `+statusClause+`
		ORDER BY iq.created_at, iq.id
		LIMIT 1`, statusArgs...).Scan(&job.ID, &job.SourceFilePath, &job.Filename, &job.FileSize,
		&selection, &raw, &orig, &title, &mediaType, &year, &tmdb, &tvdb,
		&season, &episode, &cacheTarget, &cacheFolder, &cacheIMDB, &cacheID,
		&job.ReplaceSetID, &job.RetireUnsupplied)
	if errors.Is(err, sql.ErrNoRows) {
		return ImportExtractionJob{}, false, nil
	}
	if err != nil {
		return ImportExtractionJob{}, false, fmt.Errorf("store: next import extraction: %w", err)
	}
	// A malformed selection is not fatal here: the worker fails that row with a
	// clear reason instead of the read stalling the queue forever.
	job.SelectedTracks = decodeImportTrackSelection(selection.String)
	job.TargetVideoPath = cacheTarget.String
	job.MediaFolderPath = cacheFolder.String
	job.IMDBID = cacheIMDB.String
	job.MatchedLibraryCacheID = cacheID.Int64
	job.StartGated = true // missing member = pre-feature approval: wait for a click
	if payload := strings.TrimSpace(raw.String); raw.Valid && payload != "" && payload != "null" {
		var doc map[string]json.RawMessage
		if err := json.Unmarshal([]byte(payload), &doc); err != nil {
			return ImportExtractionJob{}, false, fmt.Errorf("store: next import extraction %d: parsed_raw_json is not a JSON object: %w", job.ID, err)
		}
		if blob, ok := doc[forceJSONKey]; ok {
			if err := json.Unmarshal(blob, &job.ForceIgnoreTagFilter); err != nil {
				return ImportExtractionJob{}, false, fmt.Errorf("store: next import extraction %d: decode force override: %w", job.ID, err)
			}
		}
		if blob, ok := doc[startGatedJSONKey]; ok {
			if err := json.Unmarshal(blob, &job.StartGated); err != nil {
				return ImportExtractionJob{}, false, fmt.Errorf("store: next import extraction %d: decode start gate: %w", job.ID, err)
			}
		}
	}
	job.OriginalLanguage = orig.String
	job.Title = title.String
	job.MediaType = mediaType.String
	job.Year = int(year.Int64)
	job.TMDBID = tmdb.Int64
	job.TVDBID = tvdb.Int64
	if season.Valid {
		v := int(season.Int64)
		job.SeasonNumber = &v
	}
	if episode.Valid {
		v := int(episode.Int64)
		job.EpisodeNumber = &v
	}
	return job, true, nil
}

// decodeImportTrackSelection decodes selected_exports_json. A blank or
// malformed value yields an empty selection: the worker fails the row with a
// clear reason, and the read itself never blocks the queue.
func decodeImportTrackSelection(raw string) []ImportTrackSelection {
	payload := strings.TrimSpace(raw)
	if payload == "" || payload == "null" {
		return nil
	}
	var tracks []ImportTrackSelection
	if err := json.Unmarshal([]byte(payload), &tracks); err != nil {
		return nil
	}
	return tracks
}

// ClaimImportExtraction atomically claims an extracting row for this worker.
//
// M3-1 is additive and migration-free, and import_queue's status CHECK only
// permits the M1 status vocabulary, so no separate 'processing' state can be
// introduced. The claim is therefore a conditional touch of an extracting row:
// the UPDATE is guarded by importStatusEquals, so it only succeeds while the
// status is still ImportExtracting and gives one writer exclusive ownership for
// the lifetime of the claim. A crash leaves the row extracting, and the next
// boot re-processes it after reaping its staging directory — the desired
// crash-safe behaviour for concurrency 1.
func (s *Store) ClaimImportExtraction(ctx context.Context, id int64) (bool, error) {
	statusClause, statusArgs := importStatusEquals("status", ImportExtracting)
	res, err := s.DB.ExecContext(ctx,
		`UPDATE import_queue
		 SET stage = ?, started_at = COALESCE(started_at, CURRENT_TIMESTAMP),
		     updated_at = CURRENT_TIMESTAMP
		 WHERE id = ? AND `+statusClause,
		append([]any{string(ImportStageExtracting), id}, statusArgs...)...)
	if err != nil {
		return false, fmt.Errorf("store: claim import extraction %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: claim import extraction %d rows: %w", id, err)
	}
	return n == 1, nil
}

// SetImportStage records the worker's progress through one extraction. It is a
// status-preserving marker write, not a transition: the UPDATE is guarded on
// ImportExtracting, so a stage can never land on a row the lifecycle has moved
// on. A zero-row write is reported like every other guarded import write: an
// unknown id is ErrImportCandidateNotFound, a row in any other status is
// ErrImportExtractionState with the current status. Callers treat the error as
// progress-only and never fail a job for it.
func (s *Store) SetImportStage(ctx context.Context, id int64, stage ImportStage) error {
	statusClause, statusArgs := importStatusEquals("status", ImportExtracting)
	args := []any{string(stage), id}
	args = append(args, statusArgs...)
	res, err := s.DB.ExecContext(ctx,
		`UPDATE import_queue SET stage = ? WHERE id = ? AND `+statusClause, args...)
	if err != nil {
		return fmt.Errorf("store: set import stage %q for %d: %w", stage, id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: set import stage %q for %d rows: %w", stage, id, err)
	}
	if n == 1 {
		return nil
	}
	var current string
	qerr := s.DB.QueryRowContext(ctx, `SELECT status FROM import_queue WHERE id = ?`, id).Scan(&current)
	if errors.Is(qerr, sql.ErrNoRows) {
		return ErrImportCandidateNotFound
	}
	if qerr != nil {
		return fmt.Errorf("store: read import candidate %d: %w", id, qerr)
	}
	return fmt.Errorf("%w (status %q)", ErrImportExtractionState, current)
}
