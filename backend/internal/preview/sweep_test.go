package preview

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/Subject412/dubarr/backend/internal/store"
)

// sweepStore answers SyncJobByID from a map. The other store methods are never
// used by the sweep and return zero values.
type sweepStore struct {
	jobs map[int64]store.SyncJobRecord
	errs map[int64]error
}

func (s *sweepStore) SyncJobByID(_ context.Context, id int64) (store.SyncJobRecord, bool, error) {
	if err := s.errs[id]; err != nil {
		return store.SyncJobRecord{}, false, err
	}
	rec, ok := s.jobs[id]
	return rec, ok, nil
}

func (s *sweepStore) VaultTrackByID(context.Context, int64) (store.VaultTrackRecord, bool, error) {
	return store.VaultTrackRecord{}, false, nil
}

func (s *sweepStore) VaultSetByID(context.Context, int64) (store.VaultSetRecord, bool, error) {
	return store.VaultSetRecord{}, false, nil
}

func (s *sweepStore) SiblingVaultTracks(context.Context, int64, int64) ([]store.VaultTrackRecord, error) {
	return nil, nil
}

func (s *sweepStore) LibraryCacheJobTargetByID(context.Context, int64) (store.LibraryCacheJobTarget, bool, error) {
	return store.LibraryCacheJobTarget{}, false, nil
}

func newSweepManager(t *testing.T, cache string, st Store, tweak func(*Dependencies)) *Manager {
	t.Helper()
	deps := Dependencies{CacheDir: cache, Store: st}
	if tweak != nil {
		tweak(&deps)
	}
	m, err := New(deps)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return m
}

func reviewJobs(ids ...int64) *sweepStore {
	jobs := make(map[int64]store.SyncJobRecord, len(ids))
	for _, id := range ids {
		jobs[id] = store.SyncJobRecord{ID: id, Status: store.SyncJobNeedsReview}
	}
	return &sweepStore{jobs: jobs}
}

// writePreviewDir creates <cache>/<id> with one scene directory and, when age
// is non-negative, a preview-0.json of size bytes whose mtime is age old.
func writePreviewDir(t *testing.T, cache string, id int64, age time.Duration, size int) string {
	t.Helper()
	dir := filepath.Join(cache, strconv.FormatInt(id, 10))
	if err := os.MkdirAll(filepath.Join(dir, "scene0"), 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	if age < 0 {
		return dir
	}
	body := make([]byte, size)
	for i := range body {
		body[i] = 'x'
	}
	path := filepath.Join(dir, "preview-0.json")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatalf("write manifest %s: %v", path, err)
	}
	if age > 0 {
		setAge(t, path, age)
	}
	return dir
}

func setAge(t *testing.T, path string, age time.Duration) {
	t.Helper()
	when := time.Now().Add(-age)
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatalf("chtimes %s: %v", path, err)
	}
}

func mustExist(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("%s should exist: %v", path, err)
	}
}

func mustNotExist(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("%s should be gone, stat err = %v", path, err)
	}
}

func TestSweepRemovesStaleManifest(t *testing.T) {
	cache := t.TempDir()
	stale := writePreviewDir(t, cache, 1, 8*time.Hour, 32)
	fresh := writePreviewDir(t, cache, 2, time.Hour, 32)
	m := newSweepManager(t, cache, reviewJobs(1, 2), nil)

	if err := m.Sweep(context.Background()); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	mustNotExist(t, stale)
	mustExist(t, fresh)
}

func TestSweepRemovesMissingAndNonReviewOwners(t *testing.T) {
	cache := t.TempDir()
	orphan := writePreviewDir(t, cache, 1, time.Hour, 32)
	done := writePreviewDir(t, cache, 2, time.Hour, 32)
	live := writePreviewDir(t, cache, 3, time.Hour, 32)
	st := reviewJobs(3)
	st.jobs[2] = store.SyncJobRecord{ID: 2, Status: store.SyncJobCompleted}
	m := newSweepManager(t, cache, st, nil)

	if err := m.Sweep(context.Background()); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	mustNotExist(t, orphan)
	mustNotExist(t, done)
	mustExist(t, live)
}

func TestSweepEvictsOldestJobDirsOverCap(t *testing.T) {
	cache := t.TempDir()
	oldest := writePreviewDir(t, cache, 1, 3*time.Hour, 64)
	middle := writePreviewDir(t, cache, 2, 2*time.Hour, 64)
	newest := writePreviewDir(t, cache, 3, time.Hour, 64)
	m := newSweepManager(t, cache, reviewJobs(1, 2, 3), func(d *Dependencies) {
		d.MaxTotalBytes = 100
	})

	if err := m.Sweep(context.Background()); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	mustNotExist(t, oldest)
	mustNotExist(t, middle)
	mustExist(t, newest)
}

func TestSweepKeepsLiveGenerationLock(t *testing.T) {
	cache := t.TempDir()
	locked := writePreviewDir(t, cache, 1, 8*time.Hour, 64)
	// A live lock naming scene 1, while scene 0's manifest stays published.
	if err := os.WriteFile(filepath.Join(locked, lockFile), []byte(lockPayload(1)), 0o600); err != nil {
		t.Fatalf("write lock: %v", err)
	}
	// The owner is missing, the manifest is stale and the cap is tiny: every
	// deletion reason applies, and none may touch a dir being generated.
	m := newSweepManager(t, cache, reviewJobs(2), func(d *Dependencies) {
		d.MaxTotalBytes = 1
	})
	other := writePreviewDir(t, cache, 2, time.Minute, 64)
	if got := m.SceneState(1, 1); got != StateGenerating {
		t.Fatalf("SceneState(1, 1) = %q, want %q", got, StateGenerating)
	}
	if got := m.State(1); got != StateReady {
		t.Fatalf("State(1) = %q, want %q: a scene-1 lock must not hide scene 0", got, StateReady)
	}

	if err := m.Sweep(context.Background()); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	mustExist(t, locked)
	mustExist(t, filepath.Join(locked, lockFile))
	mustExist(t, filepath.Join(locked, "preview-0.json"))
	// The cap still applies to the unlocked survivor.
	mustNotExist(t, other)
}

func TestSweepClearsStaleLock(t *testing.T) {
	cache := t.TempDir()
	orphan := writePreviewDir(t, cache, 1, time.Minute, 32)
	stale := writePreviewDir(t, cache, 2, 8*time.Hour, 32)
	for _, dir := range []string{orphan, stale} {
		lock := filepath.Join(dir, lockFile)
		if err := os.WriteFile(lock, []byte("1234"), 0o600); err != nil {
			t.Fatalf("write lock: %v", err)
		}
		setAge(t, lock, 2*time.Hour)
	}
	m := newSweepManager(t, cache, reviewJobs(2), nil)
	// A stale lock is not a running generation: the manifest decides.
	if got := m.State(2); got != StateReady {
		t.Fatalf("State(2) = %q, want %q", got, StateReady)
	}

	if err := m.Sweep(context.Background()); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	// The stale lock protects nothing: the owner and age reasons still apply.
	mustNotExist(t, orphan)
	mustNotExist(t, stale)
}

func TestSweepKeepsDirWhenOwnerUnreadable(t *testing.T) {
	cache := t.TempDir()
	dir := writePreviewDir(t, cache, 1, time.Hour, 32)
	st := reviewJobs()
	st.errs = map[int64]error{1: errors.New("store unavailable")}
	m := newSweepManager(t, cache, st, func(d *Dependencies) {
		d.MaxTotalBytes = 1
	})

	if err := m.Sweep(context.Background()); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	mustExist(t, dir)
}

func TestSweepRemovesStaleTempsOnly(t *testing.T) {
	cache := t.TempDir()
	dir := writePreviewDir(t, cache, 1, 10*time.Minute, 32)
	stale := filepath.Join(dir, "preview-0.json.tmp")
	fresh := filepath.Join(dir, "other.tmp")
	nested := filepath.Join(dir, "scene0", "video.mp4.tmp")
	for path, age := range map[string]time.Duration{stale: 2 * time.Hour, fresh: 10 * time.Minute, nested: 2 * time.Hour} {
		if err := os.WriteFile(path, []byte("tmp"), 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
		setAge(t, path, age)
	}
	m := newSweepManager(t, cache, reviewJobs(1), nil)

	if err := m.Sweep(context.Background()); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	mustNotExist(t, stale)
	mustNotExist(t, nested)
	mustExist(t, fresh)
	mustExist(t, filepath.Join(dir, "preview-0.json"))
}

func TestSweepWithoutCacheIsSafe(t *testing.T) {
	ctx := context.Background()
	missing := filepath.Join(t.TempDir(), "preview")
	m := newSweepManager(t, missing, reviewJobs(), nil)
	if err := m.Sweep(ctx); err != nil {
		t.Fatalf("Sweep missing cache: %v", err)
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("Sweep created the cache root: %v", err)
	}

	empty := t.TempDir()
	m = newSweepManager(t, empty, reviewJobs(), nil)
	if err := m.Sweep(ctx); err != nil {
		t.Fatalf("Sweep empty cache: %v", err)
	}
}

func TestSweepIsIdempotent(t *testing.T) {
	cache := t.TempDir()
	stale := writePreviewDir(t, cache, 1, 8*time.Hour, 32)
	orphan := writePreviewDir(t, cache, 2, time.Hour, 32)
	fresh := writePreviewDir(t, cache, 3, time.Hour, 32)
	m := newSweepManager(t, cache, reviewJobs(3), nil)

	for run := 1; run <= 2; run++ {
		if err := m.Sweep(context.Background()); err != nil {
			t.Fatalf("Sweep run %d: %v", run, err)
		}
		mustNotExist(t, stale)
		mustNotExist(t, orphan)
		mustExist(t, fresh)
	}
}

func TestSweepLoopSweepsAtStartAndStops(t *testing.T) {
	cache := t.TempDir()
	orphan := writePreviewDir(t, cache, 1, 8*time.Hour, 32)
	m := newSweepManager(t, cache, reviewJobs(), nil)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		m.SweepLoop(ctx)
	}()

	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(orphan); os.IsNotExist(err) {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("SweepLoop did not sweep at start")
		}
		time.Sleep(5 * time.Millisecond)
	}

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("SweepLoop did not return after cancel")
	}
}

func TestSweepDefaults(t *testing.T) {
	if DefaultMaxTotalBytes != 4<<30 {
		t.Fatalf("DefaultMaxTotalBytes = %d, want 4 GiB", DefaultMaxTotalBytes)
	}
	if DefaultManifestMaxAge != 6*time.Hour {
		t.Fatalf("DefaultManifestMaxAge = %v, want 6h", DefaultManifestMaxAge)
	}
	if DefaultTmpMaxAge != time.Hour {
		t.Fatalf("DefaultTmpMaxAge = %v, want 1h", DefaultTmpMaxAge)
	}
	if DefaultLockMaxAge != time.Hour {
		t.Fatalf("DefaultLockMaxAge = %v, want 1h", DefaultLockMaxAge)
	}
	m := newSweepManager(t, t.TempDir(), reviewJobs(), nil)
	if m.maxTotalBytes != DefaultMaxTotalBytes ||
		m.maxManifestAge != DefaultManifestMaxAge ||
		m.tmpMaxAge != DefaultTmpMaxAge ||
		m.lockMaxAge != DefaultLockMaxAge {
		t.Fatalf("defaults not applied: %+v", m)
	}
}
