package preview

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Subject412/dubarr/backend/internal/store"
)

const (
	// DefaultMaxTotalBytes caps the whole preview cache. When the cache
	// exceeds it, Sweep deletes the oldest job directories (by manifest mtime)
	// until the total is under the cap. It is a documented constant, not a
	// setting: a preview is disposable and regenerates on demand.
	DefaultMaxTotalBytes int64 = 4 << 30 // 4 GiB
	// DefaultManifestMaxAge is how old a manifest may be before its job
	// directory is swept. A preview older than this belongs to a review the
	// operator has abandoned in practice.
	DefaultManifestMaxAge = 6 * time.Hour
	// DefaultTmpMaxAge is how old a *.tmp file may be before it is removed.
	// Manifests are published temp+rename, so a surviving tmp is a crash
	// leftover, not work in progress.
	DefaultTmpMaxAge = time.Hour
	// DefaultLockMaxAge is how old a generation lock may be before it is a
	// crash leftover. Generate writes the lock once at the start, so a lock
	// this old belongs to a process that died mid-encode: Sweep ignores it and
	// State stops reporting generating, so the bench regenerates the samples.
	DefaultLockMaxAge = time.Hour

	// sweepInterval is how often SweepLoop runs after its initial sweep.
	sweepInterval = time.Hour
)

// sweepCandidate is a job directory that survived the owner, age and tmp
// rules; the cap pass may still evict it.
type sweepCandidate struct {
	path string
	id   int64
	size int64
	mod  time.Time
}

// Sweep removes stale and orphaned preview directories and enforces the total
// size cap. Reasons are applied in this order per job dir: missing/non-review
// owner, manifest older than the max age, stale *.tmp files, then the cap over
// the survivors. A directory with a live generation lock is skipped entirely.
// A missing or empty cache root is not an error, and a second run is a no-op.
func (m *Manager) Sweep(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	entries, err := os.ReadDir(m.cacheDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("preview: read cache: %w", err)
	}

	now := time.Now()
	dirs := make([]sweepCandidate, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		id, parseErr := strconv.ParseInt(entry.Name(), 10, 64)
		if parseErr != nil || id <= 0 {
			continue
		}
		path := filepath.Join(m.cacheDir, entry.Name())
		// Check without the job lock first: a live generation may run for
		// minutes and the sweep must not wait for it.
		if m.lockLive(path, now) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		dir, keep := m.sweepJobDir(ctx, id, path, now)
		if keep {
			dirs = append(dirs, dir)
		}
	}

	var total int64
	// Live-locked directories are skipped above, so they are absent from this
	// total: the cap never evicts a generation in progress.
	for _, dir := range dirs {
		total += dir.size
	}
	if total <= m.maxTotalBytes {
		return nil
	}
	// Oldest first: the operator is most likely to be using the newest review.
	sort.Slice(dirs, func(i, j int) bool { return dirs[i].mod.Before(dirs[j].mod) })
	for _, dir := range dirs {
		if total <= m.maxTotalBytes {
			break
		}
		if !m.evictDir(dir, now) {
			continue
		}
		total -= dir.size
	}
	return nil
}

// sweepJobDir applies the owner, age and tmp rules to one directory and
// reports whether it survives, with the size and age key the cap pass needs.
// The per-job lock is held for the whole decision, so a generation cannot
// start between the checks and a removal.
func (m *Manager) sweepJobDir(ctx context.Context, id int64, path string, now time.Time) (sweepCandidate, bool) {
	unlock := m.lockJob(id)
	defer unlock()

	if m.lockLive(path, now) {
		return sweepCandidate{}, false
	}
	rec, ok, err := m.store.SyncJobByID(ctx, id)
	if err != nil {
		// Best effort: an unreadable owner is not proof the samples are
		// orphaned, so the directory is kept.
		m.logf("preview: sweep job %d: %v", id, err)
		return sweepCandidate{}, false
	}
	if !ok || rec.Status != store.SyncJobNeedsReview {
		m.removeDir(path, id)
		return sweepCandidate{}, false
	}

	size, manifestMod, hasManifest, err := measureDir(path)
	if err != nil {
		m.logf("preview: sweep measure job %d: %v", id, err)
		return sweepCandidate{}, false
	}
	if !hasManifest {
		// A failed or interrupted generation leaves no manifest. Age it by
		// the directory so a partial dir is not immortal.
		if info, statErr := os.Stat(path); statErr == nil {
			manifestMod = info.ModTime()
		}
	}
	if manifestMod.IsZero() {
		return sweepCandidate{}, false
	}
	if now.Sub(manifestMod) >= m.maxManifestAge {
		m.removeDir(path, id)
		return sweepCandidate{}, false
	}

	size -= m.removeStaleTemps(path, now)
	return sweepCandidate{path: path, id: id, size: size, mod: manifestMod}, true
}

// evictDir removes one directory for the cap unless a generation has started
// since the candidate was collected.
func (m *Manager) evictDir(dir sweepCandidate, now time.Time) bool {
	unlock := m.lockJob(dir.id)
	defer unlock()
	if m.lockLive(dir.path, now) {
		return false
	}
	if err := os.RemoveAll(dir.path); err != nil {
		m.logf("preview: sweep evict %s: %v", dir.path, err)
		return false
	}
	return true
}

// SweepLoop sweeps once at start and then hourly until ctx is cancelled.
func (m *Manager) SweepLoop(ctx context.Context) {
	m.sweepOnce(ctx)
	ticker := time.NewTicker(sweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.sweepOnce(ctx)
		}
	}
}

func (m *Manager) sweepOnce(ctx context.Context) {
	if err := m.Sweep(ctx); err != nil && ctx.Err() == nil {
		m.logf("preview: sweep: %v", err)
	}
}

func (m *Manager) removeDir(path string, id int64) {
	if err := os.RemoveAll(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		m.logf("preview: sweep delete job %d: %v", id, err)
	}
}

// measureDir reports the directory's file bytes and the newest manifest
// mtime. Manifests are preview-<scene>.json at the job directory root.
func measureDir(root string) (size int64, manifestMod time.Time, hasManifest bool, err error) {
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if path == root {
				return walkErr
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		info, infoErr := d.Info()
		if infoErr != nil {
			return nil
		}
		size += info.Size()
		if isManifestName(d.Name()) && (!hasManifest || info.ModTime().After(manifestMod)) {
			manifestMod = info.ModTime()
			hasManifest = true
		}
		return nil
	})
	return size, manifestMod, hasManifest, err
}

func isManifestName(name string) bool {
	return strings.HasPrefix(name, "preview-") && strings.HasSuffix(name, ".json")
}

// removeStaleTemps deletes *.tmp files older than the tmp max age and returns
// the bytes freed, so the cap is measured on what survives.
func (m *Manager) removeStaleTemps(root string, now time.Time) int64 {
	var freed int64
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".tmp") {
			return nil
		}
		info, infoErr := d.Info()
		if infoErr != nil {
			return nil
		}
		if now.Sub(info.ModTime()) < m.tmpMaxAge {
			return nil
		}
		if os.Remove(path) == nil {
			freed += info.Size()
		}
		return nil
	})
	return freed
}
