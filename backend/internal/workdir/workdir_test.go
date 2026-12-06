package workdir

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
	"github.com/Subject412/dubarr/backend/internal/vault"
)

type vaultFileSig struct {
	data  string
	mode  fs.FileMode
	mtime time.Time
	size  int64
}

// snapshotVault records every entry under dir, keyed by its path relative to
// dir, so a test can prove the vault was not created in, written to, deleted
// from or touched. The vault is a tree (the arr projection nests folders), so
// the walk is recursive and directories are recorded too: creating one is a
// vault write like any other.
func snapshotVault(t *testing.T, dir string) map[string]vaultFileSig {
	t.Helper()
	out := map[string]vaultFileSig{}
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == dir {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		sig := vaultFileSig{mode: info.Mode(), mtime: info.ModTime(), size: info.Size()}
		if !entry.IsDir() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			sig.data = string(data)
		}
		out[rel] = sig
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot vault %s: %v", dir, err)
	}
	return out
}

func assertVaultUnchanged(t *testing.T, before, after map[string]vaultFileSig) {
	t.Helper()
	if len(before) != len(after) {
		t.Fatalf("vault entry count changed: before %d, after %d", len(before), len(after))
	}
	for name, want := range before {
		got, ok := after[name]
		if !ok {
			t.Fatalf("vault entry %s disappeared", name)
		}
		if got.data != want.data {
			t.Fatalf("vault file %s bytes changed", name)
		}
		if !got.mtime.Equal(want.mtime) {
			t.Fatalf("vault file %s mtime changed: %v -> %v", name, want.mtime, got.mtime)
		}
		if got.mode != want.mode || got.size != want.size {
			t.Fatalf("vault file %s metadata changed", name)
		}
	}
}

func sha256Hex(data string) string {
	sum := sha256.Sum256([]byte(data))
	return hex.EncodeToString(sum[:])
}

// vaultFixture creates a vault file with a fixed mtime and returns its path and
// digest.
func writeVaultFile(t *testing.T, vaultDir, name, data string) (string, string) {
	t.Helper()
	path := filepath.Join(vaultDir, name)
	if err := os.WriteFile(path, []byte(data), 0o444); err != nil {
		t.Fatalf("write vault file: %v", err)
	}
	stamp := time.Unix(1_700_000_000, 0).UTC()
	if err := os.Chtimes(path, stamp, stamp); err != nil {
		t.Fatalf("chtimes vault file: %v", err)
	}
	return path, sha256Hex(data)
}

// recordTrack seeds a vault_media row and returns the audio_tracks id.
func recordTrack(t *testing.T, s *store.Store, ctx context.Context, path, digest string) int64 {
	t.Helper()
	return recordTrackRole(t, s, ctx, path, digest, "")
}

// recordTrackRole is recordTrack with an explicit role; the zero role archives
// as archival.
func recordTrackRole(t *testing.T, s *store.Store, ctx context.Context, path, digest string, role store.TrackRole) int64 {
	t.Helper()
	mediaID, err := s.EnsureVaultMedia(ctx, store.VaultMediaRecord{
		MediaType:  "movie",
		Title:      "Fixture",
		Year:       2001,
		FolderPath: filepath.Dir(path),
	})
	if err != nil {
		t.Fatalf("EnsureVaultMedia: %v", err)
	}
	id, err := s.RecordVaultTrack(ctx, store.VaultTrackRecord{
		VaultMediaID: mediaID,
		GroupUUID:    "group-fixture",
		LangISO2:     "pl",
		LangISO3:     "pol",
		Variant:      "dubbing",
		FilePath:     path,
		SHA256:       digest,
		Codec:        "eac3",
		Channels:     "5.1",
		ChannelCount: 6,
		TrackRole:    role,
	})
	if err != nil {
		t.Fatalf("RecordVaultTrack: %v", err)
	}
	return id
}

type fixture struct {
	store    *store.Store
	settings *settings.Store
	ctx      context.Context
	stager   *Stager
	vaultDir string
	workDir  string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	root := t.TempDir()
	vaultDir := filepath.Join(root, "vault")
	workDir := filepath.Join(root, "work")
	if err := os.MkdirAll(vaultDir, 0o755); err != nil {
		t.Fatalf("create vault dir: %v", err)
	}
	s, err := store.Open(filepath.Join(root, "data"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	settingsStore := settings.New(s.DB)
	if err := settingsStore.Seed(context.Background(), root); err != nil {
		t.Fatalf("seed settings: %v", err)
	}
	raw, err := json.Marshal(settings.StoragePaths{VaultDir: vaultDir, WorkDir: workDir})
	if err != nil {
		t.Fatalf("marshal storage.paths: %v", err)
	}
	if err := settingsStore.Set(context.Background(), settings.KeyStoragePaths, raw); err != nil {
		t.Fatalf("set storage.paths: %v", err)
	}
	stager, err := New(workDir, s, settingsStore)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return &fixture{store: s, settings: settingsStore, ctx: context.Background(), stager: stager, vaultDir: vaultDir, workDir: workDir}
}

func jobDir(workDir string, id int64) string {
	return filepath.Join(workDir, "jobs", strconv.FormatInt(id, 10))
}

func TestStageCopiesAndVerifiesTracks(t *testing.T) {
	f := newFixture(t)
	targetPath, targetSHA := writeVaultFile(t, f.vaultDir, "Movie (2001).pl.mka", "target-audio-bytes")
	refPath, refSHA := writeVaultFile(t, f.vaultDir, "Movie (2001).en.mka", "reference-bytes")
	targetID := recordTrack(t, f.store, f.ctx, targetPath, targetSHA)
	refID := recordTrack(t, f.store, f.ctx, refPath, refSHA)

	before := snapshotVault(t, f.vaultDir)
	staging, err := f.stager.Stage(f.ctx, Job{ID: 42, TargetTrackID: targetID, ReferenceTrackIDs: []int64{refID}})
	if err != nil {
		t.Fatalf("Stage: %v", err)
	}
	if staging.JobID != 42 || staging.Dir != jobDir(f.workDir, 42) {
		t.Fatalf("staging dir = %q (job %d), want %q", staging.Dir, staging.JobID, jobDir(f.workDir, 42))
	}
	for _, tc := range []struct {
		name string
		got  StagedTrack
		src  string
		sha  string
		data string
	}{
		{"target", staging.Target, targetPath, targetSHA, "target-audio-bytes"},
		{"reference", staging.References[0], refPath, refSHA, "reference-bytes"},
	} {
		if tc.got.SourcePath != tc.src {
			t.Errorf("%s source = %q, want %q", tc.name, tc.got.SourcePath, tc.src)
		}
		if tc.got.SHA256 != tc.sha {
			t.Errorf("%s sha = %q, want %q", tc.name, tc.got.SHA256, tc.sha)
		}
		data, err := os.ReadFile(tc.got.Path)
		if err != nil {
			t.Fatalf("read staged %s: %v", tc.name, err)
		}
		if string(data) != tc.data {
			t.Errorf("%s staged bytes = %q, want %q", tc.name, data, tc.data)
		}
		if tc.got.Size != int64(len(tc.data)) {
			t.Errorf("%s size = %d, want %d", tc.name, tc.got.Size, len(tc.data))
		}
		info, err := os.Stat(tc.got.Path)
		if err != nil {
			t.Fatalf("stat staged %s: %v", tc.name, err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("%s mode = %o, want 600", tc.name, info.Mode().Perm())
		}
	}
	assertVaultUnchanged(t, before, snapshotVault(t, f.vaultDir))

	if err := f.stager.Cleanup(42); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if _, err := os.Stat(staging.Dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("job dir still present after Cleanup: %v", err)
	}
	if err := f.stager.Cleanup(42); err != nil {
		t.Fatalf("second Cleanup = %v, want nil", err)
	}
	assertVaultUnchanged(t, before, snapshotVault(t, f.vaultDir))
}

// TestStageRefusesReferenceAsTarget is P4 at staging: a job already queued with
// a reference-only row as its mux source fails here, as a failed job, instead of
// reaching the mux. The job directory is wiped like every other stage failure.
func TestStageRefusesReferenceAsTarget(t *testing.T) {
	f := newFixture(t)
	path, digest := writeVaultFile(t, f.vaultDir, "Movie (2001).en.mka", "reference-bytes")
	id := recordTrackRole(t, f.store, f.ctx, path, digest, store.TrackRoleReference)

	before := snapshotVault(t, f.vaultDir)
	_, err := f.stager.Stage(f.ctx, Job{ID: 13, TargetTrackID: id})
	if !errors.Is(err, ErrReferenceTrack) {
		t.Fatalf("Stage error = %v, want ErrReferenceTrack", err)
	}
	for _, want := range []string{strconv.FormatInt(id, 10), "en"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %q", err, want)
		}
	}
	if _, err := os.Stat(jobDir(f.workDir, 13)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("failed staging was not wiped: %v", err)
	}
	assertVaultUnchanged(t, before, snapshotVault(t, f.vaultDir))
}

// TestStageAcceptsReferenceAsRef is the required twin: correlation is exactly
// what a reference-only row is kept for, so it stages as a ref with today's
// checksum, .mka and path checks.
func TestStageAcceptsReferenceAsRef(t *testing.T) {
	f := newFixture(t)
	targetPath, targetSHA := writeVaultFile(t, f.vaultDir, "Movie (2001).pl.mka", "target-audio-bytes")
	refPath, refSHA := writeVaultFile(t, f.vaultDir, "Movie (2001).en.mka", "reference-bytes")
	targetID := recordTrack(t, f.store, f.ctx, targetPath, targetSHA)
	refID := recordTrackRole(t, f.store, f.ctx, refPath, refSHA, store.TrackRoleReference)

	before := snapshotVault(t, f.vaultDir)
	staging, err := f.stager.Stage(f.ctx, Job{ID: 14, TargetTrackID: targetID, ReferenceTrackIDs: []int64{refID}})
	if err != nil {
		t.Fatalf("Stage: %v", err)
	}
	if len(staging.References) != 1 {
		t.Fatalf("references = %d, want 1", len(staging.References))
	}
	for _, tc := range []struct {
		name string
		got  StagedTrack
		sha  string
		data string
	}{
		{"target", staging.Target, targetSHA, "target-audio-bytes"},
		{"reference", staging.References[0], refSHA, "reference-bytes"},
	} {
		if tc.got.SHA256 != tc.sha {
			t.Errorf("%s sha = %q, want %q", tc.name, tc.got.SHA256, tc.sha)
		}
		data, err := os.ReadFile(tc.got.Path)
		if err != nil {
			t.Fatalf("read staged %s: %v", tc.name, err)
		}
		if string(data) != tc.data {
			t.Errorf("%s staged bytes = %q, want %q", tc.name, data, tc.data)
		}
	}
	assertVaultUnchanged(t, before, snapshotVault(t, f.vaultDir))
}

func TestStageChecksumMismatchWipesStagingAndLeavesVaultAlone(t *testing.T) {
	f := newFixture(t)
	path, _ := writeVaultFile(t, f.vaultDir, "Movie (2001).pl.mka", "corrupt-me")
	id := recordTrack(t, f.store, f.ctx, path, sha256Hex("different-bytes"))

	before := snapshotVault(t, f.vaultDir)
	_, err := f.stager.Stage(f.ctx, Job{ID: 7, TargetTrackID: id})
	if !errors.Is(err, ErrChecksumMismatch) {
		t.Fatalf("Stage error = %v, want ErrChecksumMismatch", err)
	}
	var checksum *ChecksumError
	if !errors.As(err, &checksum) {
		t.Fatalf("error %v is not *ChecksumError", err)
	}
	if checksum.TrackID != id || checksum.Want != sha256Hex("different-bytes") || checksum.Got != sha256Hex("corrupt-me") {
		t.Errorf("ChecksumError = %+v", checksum)
	}
	if _, err := os.Stat(jobDir(f.workDir, 7)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("failed staging was not wiped: %v", err)
	}
	assertVaultUnchanged(t, before, snapshotVault(t, f.vaultDir))
}

func TestStageMissingVaultFileWipesStaging(t *testing.T) {
	f := newFixture(t)
	missing := filepath.Join(f.vaultDir, "Absent.pl.mka")
	id := recordTrack(t, f.store, f.ctx, missing, sha256Hex("whatever"))

	before := snapshotVault(t, f.vaultDir)
	_, err := f.stager.Stage(f.ctx, Job{ID: 9, TargetTrackID: id})
	if !errors.Is(err, ErrVaultFileMissing) {
		t.Fatalf("Stage error = %v, want ErrVaultFileMissing", err)
	}
	if _, err := os.Stat(jobDir(f.workDir, 9)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("failed staging was not wiped: %v", err)
	}
	assertVaultUnchanged(t, before, snapshotVault(t, f.vaultDir))
}

func TestStageRejectsUnknownTrack(t *testing.T) {
	f := newFixture(t)
	_, err := f.stager.Stage(f.ctx, Job{ID: 11, TargetTrackID: 4242})
	if !errors.Is(err, ErrTrackNotFound) {
		t.Fatalf("Stage error = %v, want ErrTrackNotFound", err)
	}
	if _, err := os.Stat(jobDir(f.workDir, 11)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("failed staging was not wiped: %v", err)
	}
}

func TestStageValidatesJob(t *testing.T) {
	f := newFixture(t)
	for _, job := range []Job{
		{ID: 0, TargetTrackID: 1},
		{ID: -1, TargetTrackID: 1},
		{ID: 1, TargetTrackID: 0},
		{ID: 1, TargetTrackID: 1, ReferenceTrackIDs: []int64{-2}},
	} {
		if _, err := f.stager.Stage(f.ctx, job); !errors.Is(err, ErrInvalidJob) {
			t.Errorf("Stage(%+v) error = %v, want ErrInvalidJob", job, err)
		}
	}
	if err := f.stager.Cleanup(0); !errors.Is(err, ErrInvalidJob) {
		t.Errorf("Cleanup(0) = %v, want ErrInvalidJob", err)
	}
}

type stubReader struct{}

func (stubReader) VaultTrackByID(context.Context, int64) (store.VaultTrackRecord, bool, error) {
	return store.VaultTrackRecord{}, false, nil
}

// TestNewWithATypedNilSettingsStoreFailsStaging pins #191.1's real seam: the
// workers pass a plain *settings.Store that happens to be nil, which is not the
// nil interface New rejects but a typed nil that satisfies SettingsReader. New
// must accept it (nothing to inspect at construction), and Stage must fail with
// the store's sentinel instead of panicking, wiping its staging directory on the
// way out.
func TestNewWithATypedNilSettingsStoreFailsStaging(t *testing.T) {
	workDir := t.TempDir()
	var nilSettings *settings.Store
	stager, err := New(workDir, stubReader{}, nilSettings)
	if err != nil {
		t.Fatalf("New with a typed-nil settings store = %v, want nil", err)
	}

	_, err = stager.Stage(context.Background(), Job{ID: 21, TargetTrackID: 1})
	if !errors.Is(err, settings.ErrStoreUnavailable) {
		t.Fatalf("Stage error = %v, want settings.ErrStoreUnavailable", err)
	}
	if _, statErr := os.Stat(jobDir(workDir, 21)); !errors.Is(statErr, fs.ErrNotExist) {
		t.Fatalf("failed stage left a staging dir: %v", statErr)
	}
}

func TestNewValidatesWorkDirAndStore(t *testing.T) {
	if _, err := New("   ", nil, nil); !errors.Is(err, ErrNoWorkDir) {
		t.Fatalf("New(empty) = %v, want ErrNoWorkDir", err)
	}
	if _, err := New(t.TempDir(), nil, nil); err == nil {
		t.Fatal("New with nil track reader succeeded")
	}
	if _, err := New(t.TempDir(), stubReader{}, nil); err == nil {
		t.Fatal("New with nil settings reader succeeded")
	}
}

// TestEnsureRootCreates0700 pins the boot contract: a missing staging root is
// created with 0700, a second call is a no-op that keeps the mode, and the
// write probe leaves nothing behind.
func TestEnsureRootCreates0700(t *testing.T) {
	root := filepath.Join(t.TempDir(), "temp")
	if err := EnsureRoot(root); err != nil {
		t.Fatalf("EnsureRoot(%s): %v", root, err)
	}
	info, err := os.Stat(root)
	if err != nil {
		t.Fatalf("stat root: %v", err)
	}
	if !info.IsDir() {
		t.Fatalf("root mode = %v, want a directory", info.Mode())
	}
	if perm := info.Mode().Perm(); perm != 0o700 {
		t.Fatalf("root mode = %o, want 700", perm)
	}

	if err := EnsureRoot(root); err != nil {
		t.Fatalf("second EnsureRoot(%s): %v", root, err)
	}
	again, err := os.Stat(root)
	if err != nil {
		t.Fatalf("stat root after second call: %v", err)
	}
	if again.Mode().Perm() != 0o700 {
		t.Fatalf("root mode after second call = %o, want 700", again.Mode().Perm())
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("read root: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("EnsureRoot left %d entries in the root, want none", len(entries))
	}
}

// TestEnsureRootRefusesAFile pins that a path that exists as a regular file is
// reported with the path in the error and left untouched.
func TestEnsureRootRefusesAFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "temp")
	if err := os.WriteFile(path, []byte("not a folder"), 0o600); err != nil {
		t.Fatalf("seed file: %v", err)
	}
	err := EnsureRoot(path)
	if err == nil {
		t.Fatalf("EnsureRoot(%s) succeeded over a regular file", path)
	}
	if !strings.Contains(err.Error(), path) {
		t.Fatalf("error %q does not name the path %s", err, path)
	}
	data, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatalf("file was disturbed: %v", readErr)
	}
	if string(data) != "not a folder" {
		t.Fatalf("file contents changed to %q", data)
	}
}

// TestEnsureRootReportsAnUnwritableParent pins that an unusable parent is an
// error, not a panic: boot turns it into a warning.
func TestEnsureRootReportsAnUnwritableParent(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	parent := t.TempDir()
	if err := os.Chmod(parent, 0o500); err != nil {
		t.Fatalf("chmod parent: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o700) })

	if err := EnsureRoot(filepath.Join(parent, "temp")); err == nil {
		t.Fatal("EnsureRoot created a root under a 0500 parent")
	}
}

// TestEnsureRootReportsAnUnwritableExistingRoot pins the write probe itself: a
// root that already exists but refuses writes is still an error at boot.
// MkdirAll succeeds on an existing directory, so this case is only caught by
// the CreateTemp probe — deleting the probe must fail this test.
func TestEnsureRootReportsAnUnwritableExistingRoot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	root := filepath.Join(t.TempDir(), "temp")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatalf("seed root: %v", err)
	}
	if err := os.Chmod(root, 0o500); err != nil {
		t.Fatalf("chmod root: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o700) })

	err := EnsureRoot(root)
	if err == nil {
		t.Fatal("EnsureRoot accepted an existing 0500 root, want a not-writable error")
	}
	if !strings.Contains(err.Error(), root) || !strings.Contains(err.Error(), "not writable") {
		t.Fatalf("error %q does not report %s as not writable", err, root)
	}
	info, statErr := os.Stat(root)
	if statErr != nil {
		t.Fatalf("existing root disappeared: %v", statErr)
	}
	if perm := info.Mode().Perm(); perm != 0o500 {
		t.Fatalf("root mode = %o, want 500 (an existing root keeps its mode)", perm)
	}
}

// TestEnsureRootRefusesAnEmptyPath pins the shared sentinel: an empty temp
// folder is ErrNoWorkDir, so boot and the workers report the same condition.
func TestEnsureRootRefusesAnEmptyPath(t *testing.T) {
	if err := EnsureRoot("   "); !errors.Is(err, ErrNoWorkDir) {
		t.Fatalf("EnsureRoot(blank) = %v, want ErrNoWorkDir", err)
	}
}

func TestStageRefusesExistingJobDir(t *testing.T) {
	f := newFixture(t)
	path, digest := writeVaultFile(t, f.vaultDir, "Movie (2001).pl.mka", "target")
	id := recordTrack(t, f.store, f.ctx, path, digest)
	dir := jobDir(f.workDir, 5)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("seed job dir: %v", err)
	}
	marker := filepath.Join(dir, "active-job")
	if err := os.WriteFile(marker, []byte("keep"), 0o600); err != nil {
		t.Fatalf("seed marker: %v", err)
	}

	if _, err := f.stager.Stage(f.ctx, Job{ID: 5, TargetTrackID: id}); !errors.Is(err, ErrStagingExists) {
		t.Fatalf("Stage error = %v, want ErrStagingExists", err)
	}
	if data, err := os.ReadFile(marker); err != nil || string(data) != "keep" {
		t.Fatalf("existing job dir was disturbed: data=%q err=%v", data, err)
	}
}

// TestStageResolvesRelativeAndLegacyAbsoluteSources pins the P5 path contract:
// audio_tracks.file_path may be relative to vault_dir or a legacy absolute path,
// and both must stage the same way without touching the vault.
func TestStageResolvesRelativeAndLegacyAbsoluteSources(t *testing.T) {
	f := newFixture(t)

	relAbs := filepath.Join(f.vaultDir, "movies", "Shrek (2001)", "Shrek.pl.mka")
	if err := os.MkdirAll(filepath.Dir(relAbs), 0o755); err != nil {
		t.Fatalf("mkdir relative source: %v", err)
	}
	if err := os.WriteFile(relAbs, []byte("relative payload"), 0o444); err != nil {
		t.Fatalf("write relative source: %v", err)
	}
	sum := sha256.Sum256([]byte("relative payload"))
	relID := recordTrack(t, f.store, f.ctx, "movies/Shrek (2001)/Shrek.pl.mka", hex.EncodeToString(sum[:]))

	absPath, absSHA := writeVaultFile(t, f.vaultDir, "Legacy.pl.mka", "legacy payload")
	absID := recordTrack(t, f.store, f.ctx, absPath, absSHA)
	before := snapshotVault(t, f.vaultDir)

	staging, err := f.stager.Stage(f.ctx, Job{
		ID: 11, TargetTrackID: relID, ReferenceTrackIDs: []int64{absID},
	})
	if err != nil {
		t.Fatalf("Stage: %v", err)
	}
	if staging.Target.SourcePath != relAbs {
		t.Errorf("relative source = %q, want the resolved %q", staging.Target.SourcePath, relAbs)
	}
	if staging.References[0].SourcePath != absPath {
		t.Errorf("legacy source = %q, want the stored absolute %q", staging.References[0].SourcePath, absPath)
	}
	for _, tc := range []struct {
		name string
		got  StagedTrack
		want string
	}{
		{"relative", staging.Target, "relative payload"},
		{"legacy", staging.References[0], "legacy payload"},
	} {
		data, err := os.ReadFile(tc.got.Path)
		if err != nil {
			t.Fatalf("read staged %s copy: %v", tc.name, err)
		}
		if string(data) != tc.want {
			t.Errorf("%s copy = %q, want %q", tc.name, string(data), tc.want)
		}
	}
	assertVaultUnchanged(t, before, snapshotVault(t, f.vaultDir))
}

// TestStageRefusesARelativeSourceThatEscapesTheVault pins the containment side
// of the path contract: a relative audio_tracks.file_path that climbs out of
// vault_dir is never opened, even though the file exists and its digest matches.
func TestStageRefusesARelativeSourceThatEscapesTheVault(t *testing.T) {
	f := newFixture(t)
	outside := t.TempDir()
	outsidePath := filepath.Join(outside, "Outside.pl.mka")
	if err := os.WriteFile(outsidePath, []byte("outside payload"), 0o444); err != nil {
		t.Fatalf("write outside file: %v", err)
	}
	stored, err := filepath.Rel(f.vaultDir, outsidePath)
	if err != nil {
		t.Fatalf("rel: %v", err)
	}
	if !strings.HasPrefix(stored, "..") {
		t.Fatalf("fixture path %q does not escape %s", stored, f.vaultDir)
	}
	id := recordTrack(t, f.store, f.ctx, stored, sha256Hex("outside payload"))

	_, err = f.stager.Stage(f.ctx, Job{ID: 12, TargetTrackID: id})
	if !errors.Is(err, ErrVaultPathEscape) {
		t.Fatalf("Stage error = %v, want ErrVaultPathEscape", err)
	}
	if _, statErr := os.Stat(jobDir(f.workDir, 12)); !errors.Is(statErr, fs.ErrNotExist) {
		t.Fatalf("refused staging left a job directory: %v", statErr)
	}
}

// TestStageRefusesARelativeSourceWithoutAVaultDir covers the one shape that
// cannot be resolved: a relative row on a fresh install whose vault_dir is not
// configured. Guessing the process CWD would stage the wrong file.
func TestStageRefusesARelativeSourceWithoutAVaultDir(t *testing.T) {
	f := newFixture(t)
	relAbs := filepath.Join(f.vaultDir, "movies", "Shrek.pl.mka")
	if err := os.MkdirAll(filepath.Dir(relAbs), 0o755); err != nil {
		t.Fatalf("mkdir relative source: %v", err)
	}
	if err := os.WriteFile(relAbs, []byte("payload"), 0o444); err != nil {
		t.Fatalf("write relative source: %v", err)
	}
	sum := sha256.Sum256([]byte("payload"))
	relID := recordTrack(t, f.store, f.ctx, "movies/Shrek.pl.mka", hex.EncodeToString(sum[:]))

	raw, err := json.Marshal(settings.StoragePaths{WorkDir: f.workDir})
	if err != nil {
		t.Fatalf("marshal storage.paths: %v", err)
	}
	if err := f.settings.Set(f.ctx, settings.KeyStoragePaths, raw); err != nil {
		t.Fatalf("set storage.paths: %v", err)
	}

	if _, err := f.stager.Stage(f.ctx, Job{ID: 12, TargetTrackID: relID}); !errors.Is(err, ErrVaultNotConfigured) {
		t.Fatalf("Stage error = %v, want ErrVaultNotConfigured", err)
	}
	if _, err := os.Stat(jobDir(f.workDir, 12)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("failed stage left a staging dir: %v", err)
	}
}

func TestReapStaleRemovesOldJobsOnly(t *testing.T) {
	f := newFixture(t)
	path, digest := writeVaultFile(t, f.vaultDir, "Movie (2001).pl.mka", "target")
	id := recordTrack(t, f.store, f.ctx, path, digest)

	for _, jobID := range []int64{1, 2} {
		if _, err := f.stager.Stage(f.ctx, Job{ID: jobID, TargetTrackID: id}); err != nil {
			t.Fatalf("Stage(%d): %v", jobID, err)
		}
	}
	now := time.Now()
	old := now.Add(-2 * time.Hour)
	if err := os.Chtimes(jobDir(f.workDir, 1), old, old); err != nil {
		t.Fatalf("age job 1: %v", err)
	}

	if err := f.stager.ReapStale(now.Add(-time.Hour)); err != nil {
		t.Fatalf("ReapStale: %v", err)
	}
	if _, err := os.Stat(jobDir(f.workDir, 1)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("stale job 1 remains: %v", err)
	}
	if _, err := os.Stat(jobDir(f.workDir, 2)); err != nil {
		t.Fatalf("recent job 2 was removed: %v", err)
	}
}

// TestResolveStoredPathMatchesTheVaultRule: staging's error translation must
// not drift from the one containment rule it delegates to. Every stored shape
// resolves to the same path (or the same success/failure), and each typed
// failure keeps its package-local sentinel.
func TestResolveStoredPathMatchesTheVaultRule(t *testing.T) {
	dir := t.TempDir()
	vaultDir := filepath.Join(dir, "vault")
	if err := os.MkdirAll(vaultDir, 0o700); err != nil {
		t.Fatalf("mkdir vault: %v", err)
	}
	cases := []struct {
		name     string
		vaultDir string
		stored   string
	}{
		{"relative", vaultDir, filepath.Join("movies", "a.mka")},
		{"absolute", vaultDir, filepath.Join(dir, "abs.mka")},
		{"escape", vaultDir, "../outside.mka"},
		{"empty", vaultDir, "  "},
		{"no_vault_dir", "", filepath.Join("movies", "a.mka")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, gotErr := resolveStoredPath(tc.vaultDir, tc.stored)
			want, wantErr := vault.ResolvePath(tc.vaultDir, tc.stored)
			if (gotErr == nil) != (wantErr == nil) {
				t.Fatalf("errors disagree: workdir %v, vault %v", gotErr, wantErr)
			}
			if got != want {
				t.Errorf("path = %q, want %q", got, want)
			}
			switch tc.name {
			case "escape":
				if !errors.Is(gotErr, ErrVaultPathEscape) {
					t.Errorf("escape error = %v, want ErrVaultPathEscape", gotErr)
				}
			case "no_vault_dir":
				if !errors.Is(gotErr, ErrVaultNotConfigured) {
					t.Errorf("no-vault error = %v, want ErrVaultNotConfigured", gotErr)
				}
			case "empty":
				if !errors.Is(gotErr, ErrInvalidJob) {
					t.Errorf("empty error = %v, want ErrInvalidJob", gotErr)
				}
			}
		})
	}
}
