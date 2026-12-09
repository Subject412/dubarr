package vault

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Subject412/dubarr/backend/internal/store"
)

// ReconcileReplacements resolves every prepared vault_replacements row from the
// files on disk. It is called once after the writer is built and before
// workers start, is idempotent, and never deletes an audio_tracks row.
//
// The destination digest decides: new bytes are rolled forward (chmod, update
// the track, complete), old bytes are rolled back (remove the trash link), a
// missing destination is restored from the trash and rolled back, and anything
// else becomes needs_attention so no later boot keeps guessing. Per-row failures
// are logged and returned together; one bad row does not stop the others.
func (w *Writer) ReconcileReplacements(ctx context.Context) error {
	vaultDir, _, err := w.storagePaths(ctx)
	if err != nil {
		return fmt.Errorf("vault: reconcile replacements: %w", err)
	}
	rows, err := w.store.ListPreparedVaultReplacements(ctx)
	if err != nil {
		return fmt.Errorf("vault: reconcile replacements: %w", err)
	}
	var failures []error
	for _, row := range rows {
		if err := w.reconcileReplacement(ctx, vaultDir, row); err != nil {
			failures = append(failures, fmt.Errorf("vault replacement %d: %w", row.ID, err))
		}
	}
	return errors.Join(failures...)
}

func (w *Writer) reconcileReplacement(ctx context.Context, vaultDir string, row store.VaultReplacementRecord) error {
	now := w.nowUTC()
	// The prepared detail carries what the audit table does not. It may be
	// unreadable, which only matters when a roll-forward needs it; the
	// missing-destination branch only reads OldFileMissing.
	var detail store.VaultReplacementDetail
	_ = json.Unmarshal([]byte(row.Detail), &detail)
	finalPath, err := reconcilePath(vaultDir, row.FinalPath)
	if err != nil {
		w.needsAttention(ctx, row.ID, fmt.Sprintf("the final path is unusable: %v", err), now)
		return nil
	}
	trashPath, err := reconcilePath(vaultDir, row.TrashPath)
	if err != nil {
		w.needsAttention(ctx, row.ID, fmt.Sprintf("the trash path is unusable: %v", err), now)
		return nil
	}

	digest, statErr := fileSHA256(finalPath)
	switch {
	case statErr == nil && digest == row.NewSHA256:
		return w.finishForwardReplacement(ctx, row, finalPath, now)
	case statErr == nil && digest == row.OldSHA256:
		removed := false
		if err := os.Remove(trashPath); err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				w.needsAttention(ctx, row.ID, fmt.Sprintf("could not remove the trash link: %v", err), now)
				return nil
			}
		} else {
			removed = true
		}
		// Remove and its directory fsync must both land before the row turns
		// terminal, or a crash can resurrect a link the audit says is gone.
		if removed {
			if err := syncDir(filepath.Dir(trashPath)); err != nil {
				w.needsAttention(ctx, row.ID, fmt.Sprintf("could not fsync the trash folder: %v", err), now)
				return nil
			}
		}
		w.finishReplacement(ctx, row.ID, store.VaultReplacementRolledBack,
			"the old bytes are still at the destination", now)
		return nil
	case errors.Is(statErr, fs.ErrNotExist):
		if detail.OldFileMissing {
			// The old file was already gone when this replacement was
			// prepared, so there is no trash link to restore. Nothing at the
			// destination was touched: a clean rollback, never an operator
			// problem (#512).
			w.finishReplacement(ctx, row.ID, store.VaultReplacementRolledBack,
				"the previous file was already missing; nothing was touched", now)
			return nil
		}
		if _, err := os.Lstat(trashPath); err != nil {
			w.needsAttention(ctx, row.ID, "the destination is missing and there is no trash link", now)
			return nil
		}
		if err := os.Rename(trashPath, finalPath); err != nil {
			w.needsAttention(ctx, row.ID, fmt.Sprintf("could not restore the trash link: %v", err), now)
			return nil
		}
		if err := syncDir(filepath.Dir(trashPath)); err != nil {
			w.needsAttention(ctx, row.ID, fmt.Sprintf("could not fsync the trash folder: %v", err), now)
			return nil
		}
		if err := syncDir(filepath.Dir(finalPath)); err != nil {
			w.needsAttention(ctx, row.ID, fmt.Sprintf("could not fsync the restored destination: %v", err), now)
			return nil
		}
		w.finishReplacement(ctx, row.ID, store.VaultReplacementRolledBack,
			"restored from the trash because the destination was missing", now)
		return nil
	default:
		detail := "the destination digest does not match either recorded digest"
		if statErr != nil {
			detail = fmt.Sprintf("the destination could not be read: %v", statErr)
		}
		w.needsAttention(ctx, row.ID, detail, now)
		return nil
	}
}

// finishForwardReplacement completes the swap recorded as prepared: the new
// bytes are already at the destination, so only the metadata and the audit row
// remain. The prepared detail carries what the audit table does not.
func (w *Writer) finishForwardReplacement(ctx context.Context, row store.VaultReplacementRecord, finalPath string, now time.Time) error {
	if row.TrackID <= 0 {
		w.needsAttention(ctx, row.ID, "the audio_tracks row is gone; the audit cannot be completed", now)
		return nil
	}
	var detail store.VaultReplacementDetail
	if err := json.Unmarshal([]byte(row.Detail), &detail); err != nil {
		w.needsAttention(ctx, row.ID, fmt.Sprintf("the prepared replacement detail is unreadable: %v", err), now)
		return nil
	}
	// Valid JSON is not enough: writing an empty codec/channels or a zero
	// channel count into audio_tracks would turn a crash into corrupted
	// metadata. The writer always records these, so their absence is a
	// contradiction, not a value to trust.
	if strings.TrimSpace(detail.Codec) == "" || strings.TrimSpace(detail.Channels) == "" || detail.ChannelCount <= 0 {
		w.needsAttention(ctx, row.ID, "the prepared replacement detail is missing required track metadata", now)
		return nil
	}
	if err := os.Chmod(finalPath, 0o444); err != nil {
		w.needsAttention(ctx, row.ID, fmt.Sprintf("could not make the new file read-only: %v", err), now)
		return nil
	}
	err := w.store.CompleteVaultReplacement(ctx, row.ID, store.VaultTrackUpdate{
		TrackID:            row.TrackID,
		OldSHA256:          row.OldSHA256,
		SHA256:             row.NewSHA256,
		Codec:              detail.Codec,
		Channels:           detail.Channels,
		ChannelCount:       detail.ChannelCount,
		BitrateBPS:         detail.BitrateBPS,
		SampleRate:         detail.SampleRate,
		SourceFPS:          detail.SourceFPS,
		DurationMS:         detail.DurationMS,
		SourceReleaseName:  detail.SourceReleaseName,
		Notes:              detail.Notes,
		ImportQueueID:      detail.ImportQueueID,
		OldSetID:           detail.OldSetID,
		NewSetID:           detail.NewSetID,
		NewGroupUUID:       detail.NewGroupUUID,
		TrackRole:          detail.TrackRole,
		SourceCodec:        detail.SourceCodec,
		SourceChannelCount: detail.SourceChannelCount,
		LangISO3:           detail.LangISO3,
	}, now)
	if err == nil {
		return nil
	}
	if errors.Is(err, store.ErrVaultTrackChanged) ||
		errors.Is(err, store.ErrVaultReplacementNotPrepared) ||
		errors.Is(err, store.ErrVaultReplacementTargetSet) {
		w.needsAttention(ctx, row.ID, err.Error(), now)
		return nil
	}
	slog.Warn("vault: reconciliation could not complete a replacement; it stays prepared",
		"replacement", row.ID, "error", err)
	return err
}

// reconcilePath turns a vault-relative audit path into its absolute form and
// refuses anything that resolves outside VAULT_DIR, whether lexically or
// through a symlinked ancestor. The destination may not exist yet.
func reconcilePath(vaultDir, stored string) (string, error) {
	stored = strings.TrimSpace(stored)
	if stored == "" {
		return "", errors.New("empty stored path")
	}
	if filepath.IsAbs(stored) {
		return "", fmt.Errorf("stored path %q is not vault-relative", stored)
	}
	resolved, err := resolveExistingPath(filepath.Join(vaultDir, filepath.FromSlash(stored)))
	if err != nil {
		return "", err
	}
	if !within(vaultDir, resolved) {
		return "", fmt.Errorf("stored path %q resolves to %s, outside %s", stored, resolved, vaultDir)
	}
	return resolved, nil
}
