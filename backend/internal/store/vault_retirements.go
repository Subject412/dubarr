package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

// ErrVaultRetirementReasonRequired reports a retirement without the operator
// decision that justifies it. The reason is the audit's only explanation of why
// a member left its set, so a blank one is refused before anything moves.
var ErrVaultRetirementReasonRequired = errors.New("store: retiring a vault track requires a reason")

// ErrVaultRetirementTrackChanged reports that the audio_tracks row no longer
// matches the retirement it was prepared for: its digest changed, or it moved
// to another set without the digest changing. The transaction rolls back, so
// the audit row is not written and the member stays where it now belongs.
var ErrVaultRetirementTrackChanged = errors.New("store: vault track changed since the retirement was prepared")

// VaultRetirementRecord is one audited move of a set member to the Vault Trash
// (migration 0017, ADR-0028). FilePath and TrashPath are vault-relative, like
// audio_tracks.file_path, so moving VAULT_DIR does not invalidate the audit.
//
// TrackID is the row the retirement deleted. Because vault_retirements.track_id
// is ON DELETE SET NULL, the persisted value becomes NULL in the same
// transaction that deletes the member; the identity fields and both paths carry
// the history after that. TrackID is therefore only useful on the way in.
type VaultRetirementRecord struct {
	ID            int64
	SetID         int64 // 0 when the retired row had no set (legacy)
	TrackID       int64
	VaultMediaID  int64
	SeasonNumber  *int
	EpisodeNumber *int
	LangISO2      string
	Variant       string
	FilePath      string
	TrashPath     string
	SHA256        string
	Reason        string
	Actor         string
	RetiredAt     time.Time
}

// RetireVaultTrack inserts the audit row and deletes the audio_tracks member in
// one transaction. The delete is guarded by the retired digest and the set the
// audit names, so a file that changed since the caller hashed it — or a member
// moved to another set without a digest change — is not recorded with a false
// audit. Both statements commit together: a refused delete removes the inserted
// audit row and leaves the member in place.
//
// The caller must have moved the file to TrashPath before calling. A DB failure
// is the caller's signal to remove that link; this function never touches the
// filesystem.
func (s *Store) RetireVaultTrack(ctx context.Context, rec VaultRetirementRecord) error {
	if rec.TrackID <= 0 {
		return errors.New("store: a vault retirement needs a track id")
	}
	if rec.VaultMediaID <= 0 {
		return errors.New("store: a vault retirement needs a vault media id")
	}
	if strings.TrimSpace(rec.LangISO2) == "" {
		return errors.New("store: a vault retirement needs a language")
	}
	if strings.TrimSpace(rec.SHA256) == "" {
		return errors.New("store: a vault retirement needs a digest")
	}
	if strings.TrimSpace(rec.Reason) == "" {
		return fmt.Errorf("%w: track %d", ErrVaultRetirementReasonRequired, rec.TrackID)
	}
	if err := validateRetirementPath("file", rec.FilePath); err != nil {
		return err
	}
	if err := validateRetirementPath("trash", rec.TrashPath); err != nil {
		return err
	}
	retiredAt := rec.RetiredAt
	if retiredAt.IsZero() {
		retiredAt = time.Now().UTC()
	}

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin vault retirement of track %d: %w", rec.TrackID, err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op once committed

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO vault_retirements
		    (set_id, track_id, vault_media_id, season_number, episode_number,
		     lang_iso2, variant, file_path, trash_path, sha256, reason, actor,
		     retired_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		nullableID(rec.SetID), rec.TrackID, rec.VaultMediaID,
		nullableOptionalInt(rec.SeasonNumber), nullableOptionalInt(rec.EpisodeNumber),
		rec.LangISO2, rec.Variant, rec.FilePath, rec.TrashPath, rec.SHA256,
		rec.Reason, nullableText(rec.Actor),
		retiredAt.UTC().Format(organiseTimeLayout)); err != nil {
		return fmt.Errorf("store: insert retirement audit for track %d: %w", rec.TrackID, err)
	}

	// set_id IS ? is NULL-safe: a legacy member with no set matches a record
	// with SetID 0, while a member that moved sets does not match its old one.
	res, err := tx.ExecContext(ctx,
		`DELETE FROM audio_tracks WHERE id = ? AND sha256 = ? AND set_id IS ?`,
		rec.TrackID, rec.SHA256, nullableID(rec.SetID))
	if err != nil {
		return fmt.Errorf("store: delete retired vault track %d: %w", rec.TrackID, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: delete retired vault track %d: %w", rec.TrackID, err)
	}
	if affected != 1 {
		return fmt.Errorf("%w: track %d", ErrVaultRetirementTrackChanged, rec.TrackID)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit vault retirement of track %d: %w", rec.TrackID, err)
	}
	return nil
}

// RetirementExistsByTrashPath reports whether an audit row already records a
// move to trashRel. The writer owns trashRel because checkDestinationFree and
// os.Link created it under the writer lock: a trash name is only
// second-granular, so its uniqueness is that check-and-link, not the name. This
// read therefore settles an ambiguous commit by the audit the transaction
// itself wrote, rather than by the member row it deleted: a concurrent
// retirement of the same track deletes the member without writing this
// caller's audit, so an absent member row alone cannot prove which retirement
// won.
func (s *Store) RetirementExistsByTrashPath(ctx context.Context, trashRel string) (bool, error) {
	if strings.TrimSpace(trashRel) == "" {
		return false, errors.New("store: a retirement lookup needs a trash path")
	}
	var exists bool
	if err := s.DB.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM vault_retirements WHERE trash_path = ?)`, trashRel).
		Scan(&exists); err != nil {
		return false, fmt.Errorf("store: look up retirement by trash path %q: %w", trashRel, err)
	}
	return exists, nil
}

// validateRetirementPath requires a vault-relative path that does not escape
// the vault. It mirrors validateReplacementPath rather than sharing it, so the
// two audit shapes can name their own field in the error.
func validateRetirementPath(label, path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return fmt.Errorf("store: the vault retirement %s path is required", label)
	}
	if filepath.IsAbs(path) {
		return fmt.Errorf("store: the vault retirement %s path %q must be vault-relative", label, path)
	}
	cleaned := filepath.Clean(path)
	if cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return fmt.Errorf("store: the vault retirement %s path %q escapes the vault", label, path)
	}
	return nil
}
