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

// ErrVaultReplacementTargetSet reports that a replacement cannot move its
// audio_tracks row into the named set because the set is missing, is not
// active/installing, or already owns the row's member key. A stranded member
// would sit under a terminal set and lock its member key forever, since the
// unique index cannot read set state (ADR-0028). The transaction rolls back and
// the row stays prepared.
var ErrVaultReplacementTargetSet = errors.New("store: vault replacement target set is not writable")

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
	// Kind names the maintenance action that prepared this replacement:
	// "language_metadata" for the tag backfill, "reference_compression" for the
	// reference squeeze. Empty is an ordinary donor replacement.
	Kind string `json:"kind,omitempty"`
	// Codec/Channels/ChannelCount/BitrateBPS/SampleRate are the values
	// completion writes (the new bytes). Old* and NewBytes record what the
	// swap replaced, so one audit row carries the before/after identity.
	Codec        string `json:"codec"`
	Channels     string `json:"channels"`
	ChannelCount int    `json:"channel_count"`
	BitrateBPS   int    `json:"bitrate_bps,omitempty"`
	SampleRate   int    `json:"sample_rate,omitempty"`
	OldCodec     string `json:"old_codec,omitempty"`
	OldChannels  string `json:"old_channels,omitempty"`

	OldChannelCount int   `json:"old_channel_count,omitempty"`
	OldBitrateBPS   int   `json:"old_bitrate_bps,omitempty"`
	OldSampleRate   int   `json:"old_sample_rate,omitempty"`
	OldBytes        int64 `json:"old_bytes,omitempty"`
	NewBytes        int64 `json:"new_bytes,omitempty"`
	// LangISO3 is the column fill the language-tag backfill writes when the row
	// had none. Nil preserves the stored value.
	LangISO3 *string `json:"lang_iso3,omitempty"`
	// SourceCodec/SourceChannelCount are the lossless values the new donor's
	// reference track was encoded from (migration 0019), so reconciliation
	// writes the provenance the writer recorded before the swap.
	SourceCodec        string  `json:"source_codec,omitempty"`
	SourceChannelCount int     `json:"source_channel_count,omitempty"`
	SourceFPS          float64 `json:"source_fps,omitempty"`
	DurationMS         int64   `json:"duration_ms,omitempty"`
	SourceReleaseName  string  `json:"source_release_name,omitempty"`
	Notes              string  `json:"notes,omitempty"`
	ImportQueueID      int64   `json:"import_queue_id,omitempty"`
	// TrackRole is the new donor's role (migration 0019). An absent field is a
	// pre-0019 prepared row and preserves the row's current role.
	TrackRole TrackRole `json:"track_role,omitempty"`
	// OldSetID is the set the member belonged to when the replacement was
	// prepared. It is the old-set guard completion re-proves.
	OldSetID int64 `json:"old_set_id,omitempty"`
	// NewSetID/NewGroupUUID are the target a whole-set replacement moves the row
	// into. Zero preserves the row's current set/group, which is the pre-0017
	// prepared-row shape.
	NewSetID     int64  `json:"new_set_id,omitempty"`
	NewGroupUUID string `json:"new_group_uuid,omitempty"`
	// OldFileMissing records a restore over a destination that was already
	// absent when the replacement was prepared: there were no old bytes to move
	// to the Vault Trash, so a missing destination is a clean rollback rather
	// than needs_attention (ADR-0015, #512). It is detail-only: the audit table
	// carries the digests, not this fact.
	OldFileMissing bool `json:"old_file_missing,omitempty"`
}

// VaultTrackUpdate is the metadata written to audio_tracks when a replacement
// completes. OldSHA256 is the guard: the update applies only while the row
// still carries the digest the replacement was planned against. OldSetID
// guards the same way for the set membership; zero skips that guard for legacy
// rows. NewSetID/NewGroupUUID move the row into a whole-set replacement's
// target; zero preserves the current membership.
//
// TrackRole, SourceCodec and SourceChannelCount carry the new donor's role and
// provenance (migration 0019). An empty TrackRole preserves the row's current
// role and source columns, which is the pre-0019 caller shape; a supplied role
// overwrites all three (a new donor, a new ingest).
type VaultTrackUpdate struct {
	TrackID            int64
	OldSHA256          string
	SHA256             string
	Codec              string
	Channels           string
	ChannelCount       int
	BitrateBPS         int
	SampleRate         int
	SourceFPS          float64
	DurationMS         int64
	SourceReleaseName  string
	Notes              string
	ImportQueueID      int64
	OldSetID           int64
	NewSetID           int64
	NewGroupUUID       string
	TrackRole          TrackRole
	SourceCodec        string
	SourceChannelCount int
	// LangISO3 is an optional column fill, written only when non-nil and only
	// while the row still carries OldSHA256. Nil preserves the stored value, so
	// a caller that only rewrites bytes never blanks the language.
	LangISO3 *string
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

// CountPreparedVaultReplacementsForQueue counts the prepared rows one queue row
// wrote. A prepared row whose swap already published the new bytes is durable
// evidence of a write even when the writer returned no entry.
func (s *Store) CountPreparedVaultReplacementsForQueue(ctx context.Context, queueID int64) (int, error) {
	if queueID <= 0 {
		return 0, nil
	}
	var count int
	if err := s.DB.QueryRowContext(ctx,
		`SELECT count(*) FROM vault_replacements WHERE import_queue_id = ? AND status = ?`,
		queueID, string(VaultReplacementPrepared)).Scan(&count); err != nil {
		return 0, fmt.Errorf("store: count prepared vault replacements for queue row %d: %w", queueID, err)
	}
	return count, nil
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
	if update.TrackRole != "" && !update.TrackRole.Valid() {
		return fmt.Errorf("store: vault track role %q is not %q or %q",
			update.TrackRole, TrackRoleArchival, TrackRoleReference)
	}
	if finishedAt.IsZero() {
		finishedAt = time.Now().UTC()
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin vault replacement completion: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op once committed

	// A whole-set replacement moves the row into the new set/group in the same
	// statement as the digest. NewSetID 0 preserves the membership, which is
	// the pre-0017 prepared-row shape.
	//
	// NewGroupUUID is an assertion, not the source of truth: the set owns its
	// group, so the SET derives group_uuid from vault_sets. A stale caller
	// cannot split a set's group from its members.
	setClause := ""
	var setArgs []any
	if update.NewSetID > 0 {
		if asserted := strings.TrimSpace(update.NewGroupUUID); asserted != "" {
			var group string
			err := tx.QueryRowContext(ctx,
				`SELECT group_uuid FROM vault_sets WHERE id = ?`, update.NewSetID).Scan(&group)
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("%w: set %d does not exist", ErrVaultReplacementTargetSet, update.NewSetID)
			}
			if err != nil {
				return fmt.Errorf("store: read target vault set %d: %w", update.NewSetID, err)
			}
			if group != asserted {
				return fmt.Errorf("%w: set %d carries group %q, not %q",
					ErrVaultReplacementTargetSet, update.NewSetID, group, asserted)
			}
		}
		setClause = ", set_id = ?, group_uuid = (SELECT group_uuid FROM vault_sets WHERE id = ?)"
		setArgs = append(setArgs, update.NewSetID, update.NewSetID)
	}

	writableStates := vaultSetWritableStates()
	writablePlaceholders := make([]string, len(writableStates))
	writableArgs := make([]any, len(writableStates))
	for i, state := range writableStates {
		writablePlaceholders[i] = "?"
		writableArgs[i] = string(state)
	}

	// The old-set guard proves the row is still the one the replacement was
	// planned against. The target guard is part of the same UPDATE: the set
	// must be writable and share the row's media/season/episode scope. A set
	// that is missing, terminal (superseded), in flight (retiring,
	// needs_attention) or scoped to another episode matches zero rows, so no
	// member is stranded under a set whose state the unique member index cannot
	// read.
	where := "id = ? AND sha256 = ?"
	whereArgs := []any{update.TrackID, update.OldSHA256}
	if update.OldSetID > 0 {
		where += " AND set_id = ?"
		whereArgs = append(whereArgs, update.OldSetID)
	}
	if update.NewSetID > 0 {
		where += ` AND EXISTS (
			SELECT 1 FROM vault_sets s
			 WHERE s.id = ? AND s.state IN (` + strings.Join(writablePlaceholders, ", ") + `)
			   AND s.vault_media_id = audio_tracks.vault_media_id
			   AND COALESCE(s.season_number, -1) = COALESCE(audio_tracks.season_number, -1)
			   AND COALESCE(s.episode_number, -1) = COALESCE(audio_tracks.episode_number, -1))`
		whereArgs = append(whereArgs, update.NewSetID)
		whereArgs = append(whereArgs, writableArgs...)
	}

	// A supplied role overwrites the stored role and provenance; an unset role
	// (the legacy caller shape) leaves all three columns untouched rather than
	// silently resetting a reference row to archival.
	roleClause := ""
	var roleArgs []any
	if update.TrackRole != "" {
		roleClause = ", track_role = ?, source_codec = ?, source_channel_count = ?"
		roleArgs = []any{string(update.TrackRole),
			nullableText(update.SourceCodec), nullableInt(update.SourceChannelCount)}
	}

	// The language fill is optional and guarded by the same old-digest WHERE:
	// a nil pointer leaves the stored column exactly as it was.
	langClause := ""
	var langArgs []any
	if update.LangISO3 != nil {
		langClause = ", lang_iso3 = ?"
		langArgs = []any{nullableText(*update.LangISO3)}
	}

	args := append([]any{
		update.SHA256, update.Codec, update.Channels, update.ChannelCount,
		nullableInt(update.BitrateBPS), nullableInt(update.SampleRate), update.SourceFPS,
		update.DurationMS, nullableText(update.SourceReleaseName), nullableText(update.Notes),
		nullableID(update.ImportQueueID),
	}, roleArgs...)
	args = append(args, langArgs...)
	args = append(args, setArgs...)
	args = append(args, whereArgs...)
	res, err := tx.ExecContext(ctx, `
		UPDATE audio_tracks SET
		    sha256 = ?, codec = ?, channels = ?, channel_count = ?, bitrate_bps = ?,
		    sample_rate = ?, source_fps = ?, duration_ms = ?, source_release_name = ?,
		    notes = ?, import_queue_id = ?`+roleClause+langClause+setClause+`
		 WHERE `+where, args...)
	if err != nil {
		// A concurrent RecordVaultTrack can claim the member key between the
		// caller's pre-check and this UPDATE. Re-read the owner so the caller
		// gets ErrVaultSetMemberExists instead of the partial unique index's
		// raw error, which reconciliation cannot classify.
		if update.NewSetID > 0 {
			if collision := vaultMemberCollisionInTx(ctx, tx, update.TrackID); collision != nil {
				return collision
			}
		}
		return fmt.Errorf("store: update vault track %d: %w", update.TrackID, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: update vault track %d: %w", update.TrackID, err)
	}
	if affected != 1 {
		if update.NewSetID > 0 {
			// Re-read the target's scope as well as its state: a set for the
			// right media but another episode matched zero rows through the
			// SQL guard, and calling that a changed track would hide the real
			// refusal from reconciliation.
			var (
				state    string
				mismatch int
			)
			err := tx.QueryRowContext(ctx, `
				SELECT s.state,
				       (s.vault_media_id <> t.vault_media_id
				        OR COALESCE(s.season_number, -1) <> COALESCE(t.season_number, -1)
				        OR COALESCE(s.episode_number, -1) <> COALESCE(t.episode_number, -1))
				  FROM vault_sets s
				  JOIN audio_tracks t ON t.id = ?
				 WHERE s.id = ?`, update.TrackID, update.NewSetID).
				Scan(&state, &mismatch)
			if errors.Is(err, sql.ErrNoRows) {
				var exists int
				switch qerr := tx.QueryRowContext(ctx,
					`SELECT 1 FROM vault_sets WHERE id = ?`, update.NewSetID).Scan(&exists); {
				case errors.Is(qerr, sql.ErrNoRows):
					return fmt.Errorf("%w: set %d does not exist", ErrVaultReplacementTargetSet, update.NewSetID)
				case qerr != nil:
					return fmt.Errorf("store: read target vault set %d: %w", update.NewSetID, qerr)
				}
				return fmt.Errorf("%w: track %d", ErrVaultTrackChanged, update.TrackID)
			}
			if err != nil {
				return fmt.Errorf("store: read target vault set %d: %w", update.NewSetID, err)
			}
			if !VaultSetAcceptsMembers(VaultSetState(state)) {
				return fmt.Errorf("%w: set %d is %s", ErrVaultReplacementTargetSet, update.NewSetID, state)
			}
			if mismatch != 0 {
				return fmt.Errorf("%w: set %d is scoped to another title or episode",
					ErrVaultReplacementTargetSet, update.NewSetID)
			}
		}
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

// vaultMemberCollisionInTx reports the typed duplicate-member error when
// another row already owns trackID's member key, and nil otherwise. It runs
// only after a failed UPDATE so an unrelated failure keeps its original error.
// The error also carries ErrVaultReplacementTargetSet, because the target set is
// what cannot accept the row: boot reconciliation already classifies that error
// as needs_attention instead of retrying the row forever.
func vaultMemberCollisionInTx(ctx context.Context, tx *sql.Tx, trackID int64) error {
	var (
		mediaID  int64
		season   sql.NullInt64
		episode  sql.NullInt64
		langISO2 string
		variant  string
	)
	err := tx.QueryRowContext(ctx, `
		SELECT vault_media_id, season_number, episode_number, lang_iso2, variant
		  FROM audio_tracks WHERE id = ?`, trackID).
		Scan(&mediaID, &season, &episode, &langISO2, &variant)
	if err != nil {
		return nil
	}
	var ownerSetID int64
	err = tx.QueryRowContext(ctx, `
		SELECT t.set_id
		  FROM audio_tracks t
		  JOIN vault_sets s ON s.id = t.set_id
		 WHERE t.vault_media_id = ?
		   AND COALESCE(t.season_number, -1) = COALESCE(?, -1)
		   AND COALESCE(t.episode_number, -1) = COALESCE(?, -1)
		   AND t.lang_iso2 = ? AND t.variant = ?
		   AND t.id <> ?
		 ORDER BY s.id LIMIT 1`,
		mediaID, season, episode, langISO2, variant, trackID).Scan(&ownerSetID)
	if err != nil {
		return nil
	}
	return fmt.Errorf("%w (the target set cannot accept it: %w)",
		VaultSetMemberExistsError(VaultSetMemberKey{
			VaultMediaID:  mediaID,
			SeasonNumber:  optionalInt(season),
			EpisodeNumber: optionalInt(episode),
			LangISO2:      langISO2,
			Variant:       variant,
		}, ownerSetID), ErrVaultReplacementTargetSet)
}

// optionalInt converts a scanned nullable integer to the *int used by
// VaultSetMemberKey, where NULL (a movie) is nil.
func optionalInt(v sql.NullInt64) *int {
	if !v.Valid {
		return nil
	}
	n := int(v.Int64)
	return &n
}
