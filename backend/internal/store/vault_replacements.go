package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

// VaultReplacementStatus is the persisted lifecycle of a vault_replacements
// row (migration 0016). It is the one owner of the vocabulary: the writer and
// boot reconciliation import these constants instead of retyping the schema
// strings, so the guard cannot drift from the table below.
//
// Creation is not a transition: CreateVaultReplacement inserts a row directly
// as VaultReplacementPrepared, which is also the only status with outgoing
// moves. The row exists only once the first durable step (the trash link) has
// been taken, so there is no "running" state.
type VaultReplacementStatus string

const (
	// VaultReplacementPrepared means the new file is staged (and possibly
	// swapped in); reconciliation resolves it from the file digests.
	VaultReplacementPrepared VaultReplacementStatus = "prepared"
	// VaultReplacementCompleted means the new bytes are at final_path and
	// audio_tracks was updated in the same transaction that closed the row.
	VaultReplacementCompleted VaultReplacementStatus = "completed"
	// VaultReplacementRolledBack means the old bytes are back at final_path
	// and the trash link was removed. The DB was never updated.
	VaultReplacementRolledBack VaultReplacementStatus = "rolled_back"
	// VaultReplacementNeedsAttention means reconciliation could not prove
	// either digest; an operator has to look. Nothing is deleted automatically.
	VaultReplacementNeedsAttention VaultReplacementStatus = "needs_attention"
)

// vaultReplacementStatusOrder is the declaration order. Every derivation walks
// it rather than the map so guards and args are deterministic.
var vaultReplacementStatusOrder = []VaultReplacementStatus{
	VaultReplacementPrepared,
	VaultReplacementCompleted,
	VaultReplacementRolledBack,
	VaultReplacementNeedsAttention,
}

// vaultReplacementTransitions is the single authority for the replacement
// lifecycle. Terminal statuses are present with no moves; self-moves are absent
// by construction. Anything not declared here is refused.
var vaultReplacementTransitions = map[VaultReplacementStatus][]VaultReplacementStatus{
	// The swap committed, it was compensated, or the files cannot be proven.
	VaultReplacementPrepared: {
		VaultReplacementCompleted,
		VaultReplacementRolledBack,
		VaultReplacementNeedsAttention,
	},
	// Terminal: a completed replacement is not retroactively rolled back.
	VaultReplacementCompleted: nil,
	// Terminal: compensation finished.
	VaultReplacementRolledBack: nil,
	// Terminal: an operator has to look; reconciliation never retries silently.
	VaultReplacementNeedsAttention: nil,
}

// CanTransitionVaultReplacement reports whether a row may move from -> to. A
// self-move, an unknown status and any undeclared pair are false.
func CanTransitionVaultReplacement(from, to VaultReplacementStatus) bool {
	if from == to {
		return false
	}
	for _, move := range vaultReplacementTransitions[from] {
		if move == to {
			return true
		}
	}
	return false
}

// vaultReplacementSources returns the statuses from which to is a legal target,
// in declaration order, so a guarded UPDATE admits exactly the rows the table
// allows.
func vaultReplacementSources(to VaultReplacementStatus) []VaultReplacementStatus {
	var sources []VaultReplacementStatus
	for _, from := range vaultReplacementStatusOrder {
		for _, move := range vaultReplacementTransitions[from] {
			if move == to {
				sources = append(sources, from)
				break
			}
		}
	}
	return sources
}

func vaultReplacementMoveClause(to VaultReplacementStatus) (string, []any) {
	sources := vaultReplacementSources(to)
	if len(sources) == 0 {
		return "1 = 0", nil
	}
	placeholders := make([]string, len(sources))
	args := make([]any, len(sources))
	for i, source := range sources {
		placeholders[i] = "?"
		args[i] = string(source)
	}
	return "status IN (" + strings.Join(placeholders, ", ") + ")", args
}

// ErrVaultReplacementNotPrepared reports that a row was already closed (or
// never existed) when a transition tried to move it. Terminal is terminal.
var ErrVaultReplacementNotPrepared = errors.New("store: vault replacement is not prepared")

// ErrVaultTrackChanged reports that the audio_tracks row no longer carries the
// old digest, so the replacement no longer describes the file it was planned
// against. The transaction rolls back.
var ErrVaultTrackChanged = errors.New("store: vault track changed since the replacement was prepared")

// VaultReplacementRecord is one audited vault audio replacement (migration
// 0016). FinalPath and TrashPath are vault-relative, like
// audio_tracks.file_path, so moving VAULT_DIR does not invalidate the audit.
type VaultReplacementRecord struct {
	ID            int64
	TrackID       int64 // 0 when the track row was deleted (ON DELETE SET NULL)
	ImportQueueID int64 // 0 when absent
	VaultMediaID  int64
	LangISO2      string
	FinalPath     string
	TrashPath     string
	OldSHA256     string
	NewSHA256     string
	Status        VaultReplacementStatus
	Actor         string
	Reason        string
	StartedAt     time.Time
	// FinishedAt is the zero time while the row is prepared.
	FinishedAt time.Time
	// Detail is the writer's JSON (VaultReplacementDetail) while prepared, and
	// an operator-facing sentence once the row is needs_attention.
	Detail string
}

// VaultReplacementDetail is the JSON the writer stores in
// vault_replacements.detail at prepare time: everything needed to finish the
// audio_tracks update if the process dies after the rename, since the audit
// table itself carries only the digest.
type VaultReplacementDetail struct {
	Codec             string  `json:"codec"`
	Channels          string  `json:"channels"`
	ChannelCount      int     `json:"channel_count"`
	BitrateBPS        int     `json:"bitrate_bps,omitempty"`
	SampleRate        int     `json:"sample_rate,omitempty"`
	SourceFPS         float64 `json:"source_fps,omitempty"`
	DurationMS        int64   `json:"duration_ms,omitempty"`
	SourceReleaseName string  `json:"source_release_name,omitempty"`
	Notes             string  `json:"notes,omitempty"`
	ImportQueueID     int64   `json:"import_queue_id,omitempty"`
}

// VaultTrackUpdate is the metadata written to audio_tracks when a replacement
// completes. OldSHA256 is the guard: the update applies only while the row
// still carries the digest the replacement was planned against.
type VaultTrackUpdate struct {
	TrackID           int64
	OldSHA256         string
	SHA256            string
	Codec             string
	Channels          string
	ChannelCount      int
	BitrateBPS        int
	SampleRate        int
	SourceFPS         float64
	DurationMS        int64
	SourceReleaseName string
	Notes             string
	ImportQueueID     int64
}

// CreateVaultReplacement inserts a prepared audit row and returns its id. The
// row is written before the filesystem swap; reconciliation resolves it from
// the digests if the process dies. Paths must be vault-relative.
func (s *Store) CreateVaultReplacement(ctx context.Context, rec VaultReplacementRecord) (int64, error) {
	status := rec.Status
	if status == "" {
		status = VaultReplacementPrepared
	}
	if status != VaultReplacementPrepared {
		return 0, fmt.Errorf("store: a new vault replacement must be prepared, not %q", status)
	}
	if rec.TrackID <= 0 || rec.VaultMediaID <= 0 {
		return 0, errors.New("store: a vault replacement needs a track and a media id")
	}
	if strings.TrimSpace(rec.LangISO2) == "" {
		return 0, errors.New("store: a vault replacement needs a language")
	}
	if err := validateReplacementPath("final", rec.FinalPath); err != nil {
		return 0, err
	}
	if err := validateReplacementPath("trash", rec.TrashPath); err != nil {
		return 0, err
	}
	if strings.TrimSpace(rec.OldSHA256) == "" || strings.TrimSpace(rec.NewSHA256) == "" {
		return 0, errors.New("store: a vault replacement needs both digests")
	}
	started := rec.StartedAt
	if started.IsZero() {
		started = time.Now().UTC()
	}

	res, err := s.DB.ExecContext(ctx,
		`INSERT INTO vault_replacements
		   (track_id, import_queue_id, vault_media_id, lang_iso2, final_path, trash_path,
		    old_sha256, new_sha256, status, actor, reason, started_at, detail)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		nullableID(rec.TrackID), nullableID(rec.ImportQueueID), rec.VaultMediaID,
		rec.LangISO2, rec.FinalPath, rec.TrashPath, rec.OldSHA256, rec.NewSHA256,
		string(status), nullableText(rec.Actor), nullableText(rec.Reason),
		started.UTC().Format(organiseTimeLayout), nullableText(rec.Detail))
	if err != nil {
		return 0, fmt.Errorf("store: create vault replacement: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("store: vault replacement id: %w", err)
	}
	return id, nil
}

func validateReplacementPath(label, path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return fmt.Errorf("store: the vault replacement %s path is required", label)
	}
	if filepath.IsAbs(path) {
		return fmt.Errorf("store: the vault replacement %s path %q must be vault-relative", label, path)
	}
	cleaned := filepath.Clean(path)
	if cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return fmt.Errorf("store: the vault replacement %s path %q escapes the vault", label, path)
	}
	return nil
}

const vaultReplacementColumns = `
	id, COALESCE(track_id, 0), COALESCE(import_queue_id, 0), vault_media_id, lang_iso2,
	final_path, trash_path, old_sha256, new_sha256, status,
	COALESCE(actor, ''), COALESCE(reason, ''), CAST(started_at AS TEXT),
	COALESCE(CAST(finished_at AS TEXT), ''), COALESCE(detail, '')`

func scanVaultReplacement(scanner rowScanner) (VaultReplacementRecord, error) {
	var (
		rec      VaultReplacementRecord
		status   string
		started  string
		finished string
	)
	if err := scanner.Scan(&rec.ID, &rec.TrackID, &rec.ImportQueueID, &rec.VaultMediaID,
		&rec.LangISO2, &rec.FinalPath, &rec.TrashPath, &rec.OldSHA256, &rec.NewSHA256,
		&status, &rec.Actor, &rec.Reason, &started, &finished, &rec.Detail); err != nil {
		return VaultReplacementRecord{}, err
	}
	rec.Status = VaultReplacementStatus(status)
	var err error
	if rec.StartedAt, err = parseReplacementTime(started); err != nil {
		return VaultReplacementRecord{}, err
	}
	if rec.FinishedAt, err = parseReplacementTime(finished); err != nil {
		return VaultReplacementRecord{}, err
	}
	return rec, nil
}

func parseReplacementTime(raw string) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, nil
	}
	for _, layout := range []string{organiseTimeLayout, time.RFC3339Nano, time.RFC3339} {
		if parsed, err := time.ParseInLocation(layout, raw, time.UTC); err == nil {
			return parsed, nil
		}
	}
	return time.Time{}, fmt.Errorf("store: vault replacement time %q is not a recognised timestamp", raw)
}

// VaultReplacementByID returns the audit row with id; found is false for an
// unknown id.
func (s *Store) VaultReplacementByID(ctx context.Context, id int64) (VaultReplacementRecord, bool, error) {
	rec, err := scanVaultReplacement(s.DB.QueryRowContext(ctx,
		`SELECT `+vaultReplacementColumns+` FROM vault_replacements WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return VaultReplacementRecord{}, false, nil
	}
	if err != nil {
		return VaultReplacementRecord{}, false, fmt.Errorf("store: read vault replacement %d: %w", id, err)
	}
	return rec, true, nil
}

// ListPreparedVaultReplacements returns every prepared row, oldest first, for
// boot reconciliation.
func (s *Store) ListPreparedVaultReplacements(ctx context.Context) ([]VaultReplacementRecord, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT `+vaultReplacementColumns+` FROM vault_replacements
		 WHERE status = ? ORDER BY id`, string(VaultReplacementPrepared))
	if err != nil {
		return nil, fmt.Errorf("store: list prepared vault replacements: %w", err)
	}
	defer rows.Close()

	out := []VaultReplacementRecord{}
	for rows.Next() {
		rec, err := scanVaultReplacement(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan vault replacement: %w", err)
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate vault replacements: %w", err)
	}
	return out, nil
}

// FinishVaultReplacement closes a row into a terminal status, guarded by the
// transition table (only prepared has outgoing moves). detail replaces the
// prepared metadata with an operator-facing sentence for needs_attention.
func (s *Store) FinishVaultReplacement(ctx context.Context, id int64, status VaultReplacementStatus, detail string, finishedAt time.Time) error {
	if len(vaultReplacementSources(status)) == 0 {
		return fmt.Errorf("store: vault replacement cannot move to %q", status)
	}
	if finishedAt.IsZero() {
		finishedAt = time.Now().UTC()
	}
	clause, args := vaultReplacementMoveClause(status)
	args = append([]any{string(status), finishedAt.UTC().Format(organiseTimeLayout), nullableText(detail), id}, args...)
	res, err := s.DB.ExecContext(ctx,
		`UPDATE vault_replacements SET status = ?, finished_at = ?, detail = ?
		 WHERE id = ? AND `+clause, args...)
	if err != nil {
		return fmt.Errorf("store: finish vault replacement %d: %w", id, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: finish vault replacement %d: %w", id, err)
	}
	if affected != 1 {
		return fmt.Errorf("%w: %d", ErrVaultReplacementNotPrepared, id)
	}
	return nil
}

// CompleteVaultReplacement applies the new track metadata and closes the audit
// row in one transaction. audio_tracks is guarded by the old digest; the audit
// row is guarded by its lifecycle table. If either guard refuses, neither
// statement commits and the prepared row is left for reconciliation.
func (s *Store) CompleteVaultReplacement(ctx context.Context, id int64, update VaultTrackUpdate, finishedAt time.Time) error {
	if update.TrackID <= 0 {
		return errors.New("store: complete vault replacement needs a track id")
	}
	if finishedAt.IsZero() {
		finishedAt = time.Now().UTC()
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin vault replacement completion: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op once committed

	res, err := tx.ExecContext(ctx, `
		UPDATE audio_tracks SET
		    sha256 = ?, codec = ?, channels = ?, channel_count = ?, bitrate_bps = ?,
		    sample_rate = ?, source_fps = ?, duration_ms = ?, source_release_name = ?,
		    notes = ?, import_queue_id = ?
		 WHERE id = ? AND sha256 = ?`,
		update.SHA256, update.Codec, update.Channels, update.ChannelCount,
		nullableInt(update.BitrateBPS), nullableInt(update.SampleRate), update.SourceFPS,
		update.DurationMS, nullableText(update.SourceReleaseName), nullableText(update.Notes),
		nullableID(update.ImportQueueID), update.TrackID, update.OldSHA256)
	if err != nil {
		return fmt.Errorf("store: update vault track %d: %w", update.TrackID, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: update vault track %d: %w", update.TrackID, err)
	}
	if affected != 1 {
		return fmt.Errorf("%w: track %d", ErrVaultTrackChanged, update.TrackID)
	}

	clause, args := vaultReplacementMoveClause(VaultReplacementCompleted)
	args = append([]any{
		string(VaultReplacementCompleted),
		finishedAt.UTC().Format(organiseTimeLayout),
		id,
	}, args...)
	res, err = tx.ExecContext(ctx,
		`UPDATE vault_replacements SET status = ?, finished_at = ?
		 WHERE id = ? AND `+clause, args...)
	if err != nil {
		return fmt.Errorf("store: complete vault replacement %d: %w", id, err)
	}
	affected, err = res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: complete vault replacement %d: %w", id, err)
	}
	if affected != 1 {
		return fmt.Errorf("%w: %d", ErrVaultReplacementNotPrepared, id)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit vault replacement %d: %w", id, err)
	}
	return nil
}
