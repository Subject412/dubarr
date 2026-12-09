package vault

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Subject412/dubarr/backend/internal/naming"
	"github.com/Subject412/dubarr/backend/internal/store"
)

// RewriteRequest is one in-place metadata rewrite of an archived track. The
// caller has already built the replacement file beside the destination (from a
// read-only copy of the vault file) and proved the old digest; the writer
// repeats the proof under its lock and publishes it with the same durable
// sequence a donor replacement uses (ADR-0015).
type RewriteRequest struct {
	TrackID int64
	// TempPath is the new file, already written beside the destination so the
	// publish is a same-directory rename. It must live inside VAULT_DIR.
	// RewriteVerified renames it on success; removing it after a failed publish
	// is the caller's duty (the writer never deletes a file it did not create).
	TempPath string
	// OldSHA256 is the digest the caller planned against. RewriteVerified
	// refuses a row or file that no longer carries it.
	OldSHA256 string
	// Kind names the maintenance action on the audit row
	// ("language_metadata", "reference_compression").
	Kind string
	// Update carries the metadata completion writes when the rewrite changes
	// it (U6). Nil keeps the row's stored metadata unchanged; the writer always
	// fills TrackID, the digests and any LangISO3 fill.
	Update *store.VaultTrackUpdate
	// LangISO3 is an optional column fill; nil preserves the stored value.
	LangISO3 *string
	Actor    string
	Reason   string
}

// RewriteResult is the durable outcome of a completed rewrite.
type RewriteResult struct {
	TrackID int64
	Path    string
	SHA256  string
	Size    int64
}

// RewriteVerified publishes a metadata-rewritten copy of an archived track
// without touching its identity. It verifies the row and file digests, writes
// one prepared vault_replacements row with the before/after detail, hard-links
// the old bytes into the Vault Trash, renames the temp over the destination,
// fsyncs, chmods 0444 and completes the row in one transaction. A failure after
// the audit row exists is compensated by the same rollback/reconcile helpers a
// donor replacement uses.
func (w *Writer) RewriteVerified(ctx context.Context, req RewriteRequest) (*RewriteResult, error) {
	if req.TrackID <= 0 {
		return nil, fmt.Errorf("%w: a rewrite needs a track id", ErrInvalidRequest)
	}
	if strings.TrimSpace(req.Kind) == "" {
		return nil, fmt.Errorf("%w: a rewrite needs a kind", ErrInvalidRequest)
	}
	tempPath := strings.TrimSpace(req.TempPath)
	if tempPath == "" {
		return nil, fmt.Errorf("%w: a rewrite needs a replacement file", ErrInvalidRequest)
	}
	if strings.TrimSpace(req.OldSHA256) == "" {
		return nil, fmt.Errorf("%w: a rewrite needs the old digest", ErrInvalidRequest)
	}

	vaultDir, _, err := w.storagePaths(ctx)
	if err != nil {
		return nil, err
	}

	track, found, err := w.store.VaultTrackByID(ctx, req.TrackID)
	if err != nil {
		return nil, fmt.Errorf("vault: read rewrite target %d: %w", req.TrackID, err)
	}
	if !found {
		return nil, fmt.Errorf("%w: track %d does not exist", ErrIdentityMismatch, req.TrackID)
	}
	if track.SHA256 != req.OldSHA256 {
		return nil, fmt.Errorf("%w: track %d carries sha256 %s, not the planned %s",
			ErrIdentityMismatch, req.TrackID, track.SHA256, req.OldSHA256)
	}

	finalPath, err := resolveStoredTrackPath(vaultDir, track.FilePath)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(finalPath)
	if err != nil {
		return nil, fmt.Errorf("%w: stored file %s: %v", ErrIdentityMismatch, finalPath, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: stored path %s is not a regular file", ErrIdentityMismatch, finalPath)
	}
	oldDigest, err := fileSHA256(finalPath)
	if err != nil {
		return nil, fmt.Errorf("vault: hash rewrite target %s: %w", finalPath, err)
	}
	if oldDigest != req.OldSHA256 {
		return nil, fmt.Errorf("%w: stored file %s is sha256 %s, not the recorded %s",
			ErrIdentityMismatch, finalPath, oldDigest, req.OldSHA256)
	}

	archiveDir := filepath.Dir(finalPath)
	resolvedTemp, tempInfo, digest, err := resolveRewriteTemp(vaultDir, tempPath, archiveDir)
	if err != nil {
		return nil, err
	}
	if resolvedTemp == finalPath {
		return nil, fmt.Errorf("%w: the replacement file is the destination", ErrInvalidRequest)
	}

	trashRel, err := naming.TrashPath(track.ID, track.SHA256, filepath.Base(finalPath), w.nowUTC())
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	trashDir := filepath.Join(vaultDir, filepath.Dir(filepath.FromSlash(trashRel)))
	if err := os.MkdirAll(trashDir, 0o700); err != nil {
		return nil, fmt.Errorf("vault: create trash folder %s: %w", trashDir, err)
	}
	if err := os.Chmod(trashDir, 0o700); err != nil {
		return nil, fmt.Errorf("vault: secure trash folder %s: %w", trashDir, err)
	}
	resolvedTrashDir, err := filepath.EvalSymlinks(trashDir)
	if err != nil {
		return nil, fmt.Errorf("vault: resolve trash folder %s: %w", trashDir, err)
	}
	if !within(vaultDir, resolvedTrashDir) {
		return nil, fmt.Errorf("%w: trash folder %q resolves to %s, outside %s",
			ErrInvalidRequest, trashRel, resolvedTrashDir, vaultDir)
	}
	trashPath := filepath.Join(resolvedTrashDir, filepath.Base(filepath.FromSlash(trashRel)))

	storedFinal, err := filepath.Rel(vaultDir, finalPath)
	if err != nil {
		return nil, fmt.Errorf("%w: stored path %q: %v", ErrIdentityMismatch, track.FilePath, err)
	}

	// Completion writes the caller's metadata when it changes any (U6) and the
	// row's stored metadata otherwise; identity columns are never taken from the
	// request. The optional language fill is the caller's, and nil preserves the
	// column.
	update := trackUpdateFromRecord(track)
	if req.Update != nil {
		update = *req.Update
	}
	update.TrackID = track.ID
	update.OldSHA256 = track.SHA256
	update.SHA256 = digest
	update.LangISO3 = req.LangISO3

	detailRaw, err := json.Marshal(store.VaultReplacementDetail{
		Kind:               req.Kind,
		Codec:              update.Codec,
		Channels:           update.Channels,
		ChannelCount:       update.ChannelCount,
		BitrateBPS:         update.BitrateBPS,
		SampleRate:         update.SampleRate,
		OldCodec:           track.Codec,
		OldChannels:        track.Channels,
		OldChannelCount:    track.ChannelCount,
		OldBitrateBPS:      track.BitrateBPS,
		OldSampleRate:      track.SampleRate,
		OldBytes:           info.Size(),
		NewBytes:           tempInfo.Size(),
		SourceCodec:        update.SourceCodec,
		SourceChannelCount: update.SourceChannelCount,
		SourceFPS:          update.SourceFPS,
		DurationMS:         update.DurationMS,
		SourceReleaseName:  update.SourceReleaseName,
		Notes:              update.Notes,
		ImportQueueID:      update.ImportQueueID,
		TrackRole:          update.TrackRole,
		LangISO3:           update.LangISO3,
	})
	if err != nil {
		return nil, fmt.Errorf("vault: encode rewrite detail: %w", err)
	}

	now := w.nowUTC()
	replacementID, err := w.store.CreateVaultReplacement(ctx, store.VaultReplacementRecord{
		TrackID:       track.ID,
		ImportQueueID: track.ImportQueueID,
		VaultMediaID:  track.VaultMediaID,
		LangISO2:      track.LangISO2,
		FinalPath:     storedFinal,
		TrashPath:     trashRel,
		OldSHA256:     track.SHA256,
		NewSHA256:     digest,
		Status:        store.VaultReplacementPrepared,
		Actor:         req.Actor,
		Reason:        req.Reason,
		StartedAt:     now,
		Detail:        string(detailRaw),
	})
	if err != nil {
		return nil, fmt.Errorf("vault: record rewrite audit for %s: %w", finalPath, err)
	}

	if w.beforeSwap != nil {
		w.beforeSwap()
	}

	// The digest was proven before the lock; prove the same file is still there
	// under it, so the link captures exactly the bytes old_sha256 names. The
	// temp is ours and already inside the vault; only the destination is shared.
	linked := false
	w.mu.Lock()
	current, statErr := os.Stat(finalPath)
	if statErr != nil || !os.SameFile(info, current) ||
		current.Size() != info.Size() || !current.ModTime().Equal(info.ModTime()) {
		w.mu.Unlock()
		w.finishReplacement(ctx, replacementID, store.VaultReplacementRolledBack,
			"the stored file changed before the rewrite; nothing was touched", w.nowUTC())
		if statErr != nil {
			return nil, fmt.Errorf("%w: stored file %s changed before the rewrite: %v", ErrIdentityMismatch, finalPath, statErr)
		}
		return nil, fmt.Errorf("%w: stored file %s changed before the rewrite", ErrIdentityMismatch, finalPath)
	}
	// Prove the digest again under the lock: the link below must capture exactly
	// the bytes old_sha256 names, not merely a file with the same size and mtime.
	lockedDigest, digestErr := fileSHA256(finalPath)
	if digestErr != nil || lockedDigest != req.OldSHA256 {
		w.mu.Unlock()
		w.finishReplacement(ctx, replacementID, store.VaultReplacementRolledBack,
			"the stored file digest changed before the rewrite; nothing was touched", w.nowUTC())
		if digestErr != nil {
			return nil, fmt.Errorf("%w: stored file %s could not be re-read before the rewrite: %v", ErrIdentityMismatch, finalPath, digestErr)
		}
		return nil, fmt.Errorf("%w: stored file %s is sha256 %s, not the recorded %s",
			ErrIdentityMismatch, finalPath, lockedDigest, req.OldSHA256)
	}
	if err := checkDestinationFree(trashPath); err != nil {
		w.mu.Unlock()
		return nil, w.abortReplacement(ctx, replacementID, track.SHA256, digest, finalPath, trashPath, linked, false, err)
	}
	if err := w.linkFile(finalPath, trashPath); err != nil {
		w.mu.Unlock()
		return nil, w.abortReplacement(ctx, replacementID, track.SHA256, digest, finalPath, trashPath, linked, false, err)
	}
	linked = true
	if err := w.syncDir(resolvedTrashDir); err != nil {
		w.mu.Unlock()
		return nil, w.abortReplacement(ctx, replacementID, track.SHA256, digest, finalPath, trashPath, linked, false, err)
	}
	err = w.renameFile(resolvedTemp, finalPath)
	w.mu.Unlock()
	if err != nil {
		return nil, w.abortReplacement(ctx, replacementID, track.SHA256, digest, finalPath, trashPath, linked, false, err)
	}
	if err := w.syncDir(archiveDir); err != nil {
		return nil, w.abortReplacement(ctx, replacementID, track.SHA256, digest, finalPath, trashPath, linked, false, err)
	}
	if err := os.Chmod(finalPath, 0o444); err != nil {
		return nil, w.abortReplacement(ctx, replacementID, track.SHA256, digest, finalPath, trashPath, linked, false, err)
	}

	result := &RewriteResult{TrackID: track.ID, Path: finalPath, SHA256: digest, Size: tempInfo.Size()}
	if err := w.store.CompleteVaultReplacement(ctx, replacementID, update, w.nowUTC()); err != nil {
		// A guard refusal is permanent: no later boot can make the row describe
		// the file again, so it is needs_attention immediately rather than a
		// prepared row reconciliation would retry forever. A transient failure
		// stays prepared and is rolled forward at boot from the new digest.
		if errors.Is(err, store.ErrVaultTrackChanged) ||
			errors.Is(err, store.ErrVaultReplacementNotPrepared) ||
			errors.Is(err, store.ErrVaultReplacementTargetSet) {
			w.needsAttention(ctx, replacementID, err.Error(), w.nowUTC())
		}
		return result, fmt.Errorf("vault: complete rewrite %s (new bytes durable, sha256 %s; reconciliation will finish it): %w",
			finalPath, digest, err)
	}
	return result, nil
}

// resolveRewriteTemp proves the replacement file is a regular file inside the
// vault (same filesystem, never a path pulled in from outside), returning its
// resolved path, its stat and digest.
func resolveRewriteTemp(vaultDir, tempPath, archiveDir string) (string, os.FileInfo, string, error) {
	info, err := os.Stat(tempPath)
	if err != nil {
		return "", nil, "", fmt.Errorf("%w: replacement file %s: %v", ErrInvalidRequest, tempPath, err)
	}
	if !info.Mode().IsRegular() {
		return "", nil, "", fmt.Errorf("%w: replacement path %s is not a regular file", ErrInvalidRequest, tempPath)
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(tempPath))
	if err != nil {
		return "", nil, "", fmt.Errorf("%w: replacement folder: %v", ErrInvalidRequest, err)
	}
	if !within(vaultDir, parent) {
		return "", nil, "", fmt.Errorf("%w: replacement file %s is outside %s", ErrInvalidRequest, tempPath, vaultDir)
	}
	// A rename across filesystems is not atomic. The caller writes the temp
	// beside the destination; refuse anything else rather than degrade to a
	// copy that leaves a window where the destination is absent.
	resolvedArchive, err := filepath.EvalSymlinks(archiveDir)
	if err != nil {
		return "", nil, "", fmt.Errorf("vault: resolve archive folder %s: %w", archiveDir, err)
	}
	if parent != resolvedArchive {
		return "", nil, "", fmt.Errorf("%w: replacement file %s is not beside %s", ErrInvalidRequest, tempPath, archiveDir)
	}
	resolved := filepath.Join(parent, filepath.Base(tempPath))
	digest, err := fileSHA256(resolved)
	if err != nil {
		return "", nil, "", fmt.Errorf("vault: hash replacement file %s: %w", resolved, err)
	}
	return resolved, info, digest, nil
}

// trackUpdateFromRecord is the unchanged-metadata shape completion writes when
// a rewrite touches no column but the digest.
func trackUpdateFromRecord(track store.VaultTrackRecord) store.VaultTrackUpdate {
	return store.VaultTrackUpdate{
		Codec:              track.Codec,
		Channels:           track.Channels,
		ChannelCount:       track.ChannelCount,
		BitrateBPS:         track.BitrateBPS,
		SampleRate:         track.SampleRate,
		SourceFPS:          track.SourceFPS,
		DurationMS:         track.DurationMS,
		SourceReleaseName:  track.SourceReleaseName,
		Notes:              track.Notes,
		ImportQueueID:      track.ImportQueueID,
		TrackRole:          track.TrackRole,
		SourceCodec:        track.SourceCodec,
		SourceChannelCount: track.SourceChannelCount,
	}
}
