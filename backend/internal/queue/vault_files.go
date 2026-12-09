package queue

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

// vaultFileMissing reports whether the file behind one reused vault track is
// gone from disk. It reads the track row, resolves its stored path against
// vaultDir (a legacy absolute path is used unchanged) and lstat's it.
//
// missing is true only for a file that does not exist or is not a regular file:
// a permission or I/O failure is returned as an error, so a caller refuses the
// operation instead of claiming the bytes are gone. The stat is Lstat, not Stat,
// so a symlink at the stored path is refused as missing — the same verdict as
// vaultapi's listing (vaultFileStat) and Organise. The returned path is the
// stored one — what the operator can match against the vault — not the resolved
// absolute path.
func (s *Service) vaultFileMissing(ctx context.Context, vaultDir string, trackID int64) (string, bool, error) {
	track, found, err := s.store.VaultTrackByID(ctx, trackID)
	if err != nil {
		return "", false, fmt.Errorf("queue: read vault track %d: %w", trackID, err)
	}
	if !found {
		// The row the decision named is gone. That is not a missing file with
		// an empty path: the track itself cannot back the reuse any more.
		return "", false, approveConflictf("the vault track is gone; refresh the vault")
	}
	stored := strings.TrimSpace(track.FilePath)
	if !filepath.IsAbs(stored) && vaultDir == "" {
		// A relative row with no configured vault_dir cannot be resolved: stat
		// would read the process working directory and claim a loss Dubarr
		// cannot prove. The upgrade preview names the same settings gap.
		return stored, false, nil
	}
	info, statErr := os.Lstat(resolveVaultTrackPath(vaultDir, stored))
	switch {
	case statErr == nil:
		return stored, !info.Mode().IsRegular(), nil
	case errors.Is(statErr, fs.ErrNotExist):
		return stored, true, nil
	default:
		return stored, false, fmt.Errorf("queue: stat vault track %d: %w", trackID, statErr)
	}
}

// vaultFileMissingRefusal is the one sentence for a reuse whose bytes are gone.
// It names the language and the stored path and points at the operator action
// that repairs the set, so the row is not consumed by a job that can only fail.
func vaultFileMissingRefusal(language, storedPath string) error {
	if storedPath == "" {
		return approveConflictf("the vault file for %s is missing from disk; use Replace audio to restore it", language)
	}
	return approveConflictf("the vault file for %s is missing from disk (%s); use Replace audio to restore it",
		language, storedPath)
}

// missingReuseVaultFiles lstats each distinct vault track the page could reuse
// exactly once, so a listing costs one batched stat per page rather than one
// per card. It reads storage.paths.vault_dir once; an unreadable settings row
// leaves every track unflagged, because the flag is advice while approve
// refuses the same file.
func (s *Service) missingReuseVaultFiles(ctx context.Context, vault map[int64]map[string]int64) map[int64]bool {
	trackIDs := make(map[int64]struct{})
	for _, languages := range vault {
		for _, trackID := range languages {
			if trackID > 0 {
				trackIDs[trackID] = struct{}{}
			}
		}
	}
	if len(trackIDs) == 0 {
		return nil
	}
	vaultDir, err := s.storageVaultDir(ctx)
	if err != nil {
		slog.Default().Debug("queue: vault file check skipped",
			"component", "queue", "error", err)
		return nil
	}
	missing := make(map[int64]bool, len(trackIDs))
	for trackID := range trackIDs {
		_, gone, err := s.vaultFileMissing(ctx, vaultDir, trackID)
		if err != nil {
			slog.Default().Debug("queue: vault file could not be checked",
				"component", "queue", "track_id", trackID, "error", err)
			continue
		}
		if gone {
			missing[trackID] = true
		}
	}
	return missing
}
