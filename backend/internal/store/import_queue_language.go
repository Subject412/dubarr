package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// SetImportLanguageAssignments records one pending bulk language choice on a
// queue row: stream index -> normalised ISO 639-1 code, merged into the
// `language_assignments` member of parsed_raw_json.
//
// It is a status-preserving write, not a transition: the row stays
// pending_approval and the guard is importStatusEquals, the declared helper for
// writes that must not move a row. The UPDATE compares the document it read, so
// a concurrent match, identity write or approval that rewrote parsed_raw_json
// between the read and the write is not silently overwritten; a zero-row write
// is classified by one re-read so a vanished row and a row that left pending
// approval answer different sentinels.
func (s *Store) SetImportLanguageAssignments(ctx context.Context, id int64, streamIndex int, lang string) error {
	lang = strings.ToLower(strings.TrimSpace(lang))
	if streamIndex < 0 {
		return fmt.Errorf("store: import candidate %d: stream index must not be negative", id)
	}
	if lang == "" {
		return fmt.Errorf("store: import candidate %d: language must not be empty", id)
	}

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin import candidate %d language assignment: %w", id, err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op once committed

	var (
		raw    sql.NullString
		status string
	)
	err = tx.QueryRowContext(ctx,
		`SELECT parsed_raw_json, status FROM import_queue WHERE id = ?`, id).Scan(&raw, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrImportCandidateNotFound
	}
	if err != nil {
		return fmt.Errorf("store: read import candidate %d: %w", id, err)
	}
	if status != string(ImportPendingApproval) {
		return ErrImportCandidateState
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
	assignments := map[string]string{}
	if blob, ok := doc[languageAssignmentsJSONKey]; ok {
		if err := json.Unmarshal(blob, &assignments); err != nil {
			return fmt.Errorf("store: import candidate %d: language_assignments is not a JSON object: %w", id, err)
		}
		if assignments == nil {
			assignments = map[string]string{}
		}
	}
	assignments[strconv.Itoa(streamIndex)] = lang
	encodedAssignments, err := json.Marshal(assignments)
	if err != nil {
		return fmt.Errorf("store: encode import candidate %d language assignments: %w", id, err)
	}
	doc[languageAssignmentsJSONKey] = encodedAssignments
	encoded, err := json.Marshal(doc)
	if err != nil {
		return fmt.Errorf("store: encode import candidate %d document: %w", id, err)
	}

	// The compare value is the document exactly as it was read; COALESCE makes
	// a NULL document match the encoded `{}` shape the first assignment writes.
	existing := ""
	if raw.Valid {
		existing = raw.String
	}
	statusClause, statusArgs := importStatusEquals("status", ImportPendingApproval)
	args := []any{string(encoded), id}
	args = append(args, statusArgs...)
	args = append(args, existing)
	res, err := tx.ExecContext(ctx,
		`UPDATE import_queue SET parsed_raw_json = ?, updated_at = CURRENT_TIMESTAMP
		 WHERE id = ? AND `+statusClause+` AND COALESCE(parsed_raw_json, '') = ?`,
		args...)
	if err != nil {
		return fmt.Errorf("store: set import candidate %d language assignment: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: set import candidate %d language assignment rows: %w", id, err)
	}
	if n != 1 {
		// The document or the status changed under us. Re-read once to name
		// the refusal: a vanished row is not a state conflict.
		var actual string
		err := tx.QueryRowContext(ctx, `SELECT status FROM import_queue WHERE id = ?`, id).Scan(&actual)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrImportCandidateNotFound
		}
		if err != nil {
			return fmt.Errorf("store: re-read import candidate %d: %w", id, err)
		}
		return ErrImportCandidateState
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit import candidate %d language assignment: %w", id, err)
	}
	return nil
}

// decodeLanguageAssignments reads the language_assignments member into the
// stream-index keyed map the summary exposes. A malformed member is an error:
// it is the row's own document fault, not "no assignments". A key that is not a
// non-negative integer and an empty value are skipped, because they name no
// track and no language a later write could use.
func decodeLanguageAssignments(id int64, blob json.RawMessage) (map[int]string, error) {
	var raw map[string]string
	if err := json.Unmarshal(blob, &raw); err != nil {
		return nil, fmt.Errorf("decode import candidate %d language_assignments: %w", id, err)
	}
	if len(raw) == 0 {
		return nil, nil
	}
	out := make(map[int]string, len(raw))
	for key, value := range raw {
		streamIndex, err := strconv.Atoi(strings.TrimSpace(key))
		if err != nil || streamIndex < 0 {
			continue
		}
		lang := strings.ToLower(strings.TrimSpace(value))
		if lang == "" {
			continue
		}
		out[streamIndex] = lang
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}
