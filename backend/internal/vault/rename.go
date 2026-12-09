package vault

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/Subject412/dubarr/backend/internal/store"
	"github.com/Subject412/dubarr/backend/internal/vaultpath"
)

// RenameRequest is one verified same-directory rename of an already published
// track. The caller has published the bytes (RewriteVerified) and now wants the
// name to match what the naming template renders for them; this method owns the
// move and its compensation, because the vault package owns containment,
// atomicity and durability.
type RenameRequest struct {
	TrackID int64
	// ToPath is the new vault-relative name. It must share a directory with the
	// stored path: a codec token changes only the stem. A folder move is refused
	// rather than half-done.
	ToPath string
	// SHA256 is the digest of the published bytes. The rename only moves a row
	// and a file that still carry it.
	SHA256 string
	// Kind names the maintenance action on the audit row.
	Kind  string
	Actor string
	// Reason is logged for the operator; it is never the audit detail.
	Reason string
}

// RenameVerified renames an archived track to its canonical vault-relative
// name, then records the path change and its audit row in one guarded
// transaction. Both paths are resolved and confined to VAULT_DIR, the source
// file is re-proved under the writer lock, the destination must be free (the
// existing file is never overwritten), and the directory is fsynced before the
// database records the new name.
//
// If the audit write fails the rename is undone immediately. If the undo also
// fails, both paths are named in the returned error and logged; no file is
// deleted and the failure is never reported as success.
func (w *Writer) RenameVerified(ctx context.Context, req RenameRequest) error {
	if req.TrackID <= 0 {
		return fmt.Errorf("%w: a rename needs a track id", ErrInvalidRequest)
	}
	toRel, err := cleanRenameTarget(req.ToPath)
	if err != nil {
		return err
	}
	if strings.TrimSpace(req.SHA256) == "" {
		return fmt.Errorf("%w: a rename needs the digest it moves", ErrInvalidRequest)
	}
	if strings.TrimSpace(req.Kind) == "" {
		return fmt.Errorf("%w: a rename needs a kind", ErrInvalidRequest)
	}

	vaultDir, _, err := w.storagePaths(ctx)
	if err != nil {
		return err
	}

	track, found, err := w.store.VaultTrackByID(ctx, req.TrackID)
	if err != nil {
		return fmt.Errorf("vault: read rename target %d: %w", req.TrackID, err)
	}
	if !found {
		return fmt.Errorf("%w: track %d does not exist", ErrIdentityMismatch, req.TrackID)
	}
	if track.SHA256 != req.SHA256 {
		return fmt.Errorf("%w: track %d carries sha256 %s, not the published %s",
			ErrIdentityMismatch, req.TrackID, track.SHA256, req.SHA256)
	}
	// A legacy absolute row is never reached by the compression candidate; this
	// method refuses it rather than guessing a relative spelling.
	if filepath.IsAbs(track.FilePath) {
		return fmt.Errorf("%w: track %d is stored as a legacy absolute path", ErrIdentityMismatch, req.TrackID)
	}
	if filepath.Clean(track.FilePath) == toRel {
		return nil
	}

	from, err := resolveStoredTrackPath(vaultDir, track.FilePath)
	if err != nil {
		return err
	}
	to, err := resolveExistingPath(filepath.Join(vaultDir, toRel))
	if err != nil {
		return fmt.Errorf("%w: rename target %q: %v", ErrInvalidRequest, req.ToPath, err)
	}
	if !within(vaultDir, to) {
		return fmt.Errorf("%w: rename target %q resolves to %s, outside %s",
			ErrInvalidRequest, req.ToPath, to, vaultDir)
	}
	if !vaultpath.SameDirectory(from, to) {
		return fmt.Errorf("%w: %q and %q are in different folders; a rename is same-directory only",
			ErrInvalidRequest, track.FilePath, req.ToPath)
	}

	info, err := os.Stat(from)
	if err != nil {
		return fmt.Errorf("%w: stored file %s: %v", ErrIdentityMismatch, from, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%w: stored path %s is not a regular file", ErrIdentityMismatch, from)
	}
	digest, err := fileSHA256(from)
	if err != nil {
		return fmt.Errorf("vault: hash rename source %s: %w", from, err)
	}
	if digest != req.SHA256 {
		return fmt.Errorf("%w: stored file %s is sha256 %s, not the recorded %s",
			ErrIdentityMismatch, from, digest, req.SHA256)
	}
	// The no-overwrite gate before the lock; it is repeated under it.
	if err := checkDestinationFree(to); err != nil {
		return err
	}

	// Prove the same file is still there, with the same bytes, under the lock:
	// only that file may be moved.
	w.mu.Lock()
	current, statErr := os.Stat(from)
	if statErr != nil || !os.SameFile(info, current) ||
		current.Size() != info.Size() || !current.ModTime().Equal(info.ModTime()) {
		w.mu.Unlock()
		if statErr != nil {
			return fmt.Errorf("%w: stored file %s changed before the rename: %v", ErrIdentityMismatch, from, statErr)
		}
		return fmt.Errorf("%w: stored file %s changed before the rename", ErrIdentityMismatch, from)
	}
	lockedDigest, digestErr := fileSHA256(from)
	if digestErr != nil || lockedDigest != req.SHA256 {
		w.mu.Unlock()
		if digestErr != nil {
			return fmt.Errorf("%w: stored file %s could not be re-read before the rename: %v", ErrIdentityMismatch, from, digestErr)
		}
		return fmt.Errorf("%w: stored file %s is sha256 %s, not the recorded %s",
			ErrIdentityMismatch, from, lockedDigest, req.SHA256)
	}
	if err := checkDestinationFree(to); err != nil {
		w.mu.Unlock()
		return err
	}
	err = w.renameFile(from, to)
	w.mu.Unlock()
	if err != nil {
		return fmt.Errorf("vault: rename %s to %s: %w", from, to, err)
	}

	dir := filepath.Dir(from)
	if err := w.syncDir(dir); err != nil {
		if backErr := w.renameFile(to, from); backErr != nil {
			slog.Error("vault: rename durability failed and the rename-back failed",
				"track_id", track.ID, "from", from, "to", to,
				"error", err, "rename_back_error", backErr)
			return fmt.Errorf("vault: fsync %s after renaming %s to %s failed (%v) and renaming it back failed (%v); both names must be inspected",
				dir, from, to, err, backErr)
		}
		_ = w.syncDir(dir) //nolint:errcheck // best effort: the old name is back
		return fmt.Errorf("vault: fsync %s after renaming %s to %s: %w", dir, from, to, err)
	}

	if err := w.store.RenameVaultTrackPath(ctx, store.VaultPathRename{
		TrackID: track.ID,
		From:    track.FilePath,
		To:      toRel,
		SHA256:  req.SHA256,
		Actor:   req.Actor,
		Detail:  req.Kind,
	}); err != nil {
		if backErr := w.renameFile(to, from); backErr != nil {
			slog.Error("vault: recording a rename failed and the rename-back failed",
				"track_id", track.ID, "from", from, "to", to,
				"error", err, "rename_back_error", backErr)
			return fmt.Errorf("vault: recording rename %s -> %s failed (%v) and renaming it back failed (%v); both names must be inspected",
				from, to, err, backErr)
		}
		if syncErr := w.syncDir(dir); syncErr != nil {
			return fmt.Errorf("vault: recording rename %s -> %s failed (%v) and the rename-back could not be made durable: %v",
				from, to, err, syncErr)
		}
		return fmt.Errorf("vault: record rename %s -> %s: %w", from, to, err)
	}
	if req.Reason != "" {
		slog.Info("vault: renamed a published track",
			"track_id", track.ID, "from", track.FilePath, "to", toRel, "reason", req.Reason)
	}
	return nil
}

// cleanRenameTarget validates a vault-relative target and returns its cleaned
// slash spelling. An absolute path or any ".." component is refused: the
// target must stay inside the vault.
func cleanRenameTarget(rel string) (string, error) {
	rel = strings.TrimSpace(rel)
	if rel == "" {
		return "", fmt.Errorf("%w: a rename needs a target path", ErrInvalidRequest)
	}
	if filepath.IsAbs(rel) {
		return "", fmt.Errorf("%w: rename target %q is absolute", ErrInvalidRequest, rel)
	}
	clean := filepath.Clean(filepath.FromSlash(rel))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%w: rename target %q escapes the vault", ErrInvalidRequest, rel)
	}
	return filepath.ToSlash(clean), nil
}
