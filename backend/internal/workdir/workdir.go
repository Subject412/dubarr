// Package workdir implements the Copy-on-Work contract (ADR-0002): a sync job
// never reads a vault track in place. Stage copies the tracks a job needs —
// the target track first, then any timing-reference tracks — into
// {WORK_DIR}/jobs/{job_id}/ and verifies every copied byte against the SHA-256
// recorded in audio_tracks. A mismatch marks the vault copy suspect: staging is
// wiped and the vault file is never rewritten, repaired or removed.
//
// All writes happen under WORK_DIR. The only operation performed against a
// vault path is a read-only open of the source file.
package workdir

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
	"github.com/Subject412/dubarr/backend/internal/vault"
)

// TrackReader is the store surface staging needs. *store.Store satisfies it.
type TrackReader interface {
	VaultTrackByID(ctx context.Context, id int64) (store.VaultTrackRecord, bool, error)
}

// SettingsReader reads storage.paths so a relative audio_tracks.file_path can
// be resolved against vault_dir. *settings.Store satisfies it.
type SettingsReader interface {
	Get(ctx context.Context, key string) (json.RawMessage, bool, error)
}

// Job identifies the vault tracks one job must stage.
type Job struct {
	// ID is the sync job id; it names the per-job directory.
	ID int64
	// TargetTrackID is the archived track that will be muxed.
	TargetTrackID int64
	// ReferenceTrackIDs are sibling archived tracks used as timing
	// references. It may be empty for the low-pass fallback.
	ReferenceTrackIDs []int64
}

// StagedTrack is one verified copy inside the job directory.
type StagedTrack struct {
	ID         int64
	SourcePath string
	Path       string
	SHA256     string
	Size       int64
}

// Staging is the outcome of a successful Stage call.
type Staging struct {
	JobID      int64
	Dir        string
	Target     StagedTrack
	References []StagedTrack
}

// Errors returned by Stage and Cleanup.
var (
	// ErrNoWorkDir reports that the constructor received an empty WORK_DIR.
	ErrNoWorkDir = errors.New("workdir: work directory is not configured")
	// ErrInvalidJob reports a job with a non-positive id or track id.
	ErrInvalidJob = errors.New("workdir: invalid job")
	// ErrTrackNotFound reports that a job references an unknown vault track.
	ErrTrackNotFound = errors.New("workdir: vault track not found")
	// ErrReferenceTrack reports a reference-only vault track used as the mux
	// target. Such a row is a legal timing reference but never a mux source.
	ErrReferenceTrack = errors.New("workdir: reference-only track cannot be the mux source")
	// ErrVaultFileMissing reports that the vault file recorded in the
	// database is absent from disk.
	ErrVaultFileMissing = errors.New("workdir: vault file is missing")
	// ErrVaultFileRead reports a vault file that exists but cannot be read.
	ErrVaultFileRead = errors.New("workdir: vault file is unreadable")
	// ErrChecksumMismatch reports that the copied bytes do not match the
	// audio_tracks.sha256 record. A *ChecksumError matches this sentinel.
	ErrChecksumMismatch = errors.New("workdir: vault track checksum mismatch")
	// ErrStagingExists reports that the job directory already exists. Stage
	// never overwrites a directory that may belong to an active job.
	ErrStagingExists = errors.New("workdir: job staging directory already exists")
	// ErrVaultNotConfigured reports a relative audio_tracks.file_path when
	// storage.paths.vault_dir is unset: the path cannot be resolved without it.
	ErrVaultNotConfigured = errors.New("workdir: vault directory is not configured")
	// ErrVaultPathEscape reports a relative audio_tracks.file_path that climbs
	// out of vault_dir, lexically or through a symlink. Staging never reads a
	// file outside the vault.
	ErrVaultPathEscape = errors.New("workdir: vault path escapes the vault directory")
)

// ChecksumError describes a failed integrity check on a staged copy.
type ChecksumError struct {
	TrackID int64
	Path    string
	Want    string
	Got     string
}

func (e *ChecksumError) Error() string {
	return fmt.Sprintf("workdir: checksum mismatch for track %d (%s): want %s, got %s",
		e.TrackID, e.Path, e.Want, e.Got)
}

// Is lets callers branch with errors.Is(err, ErrChecksumMismatch).
func (e *ChecksumError) Is(target error) bool { return target == ErrChecksumMismatch }

// Stager copies vault tracks into per-job temp folders.
type Stager struct {
	workDir  string
	tracks   TrackReader
	settings SettingsReader
}

// EnsureRoot creates the staging root with 0700 and proves it is usable: a path
// that exists as a regular file, an unwritable parent or a read-only mount is
// reported here — at boot — instead of mid-job. It never removes anything, so a
// mount that is missing right now stays a warning rather than a data-loss
// event, and a root that already exists keeps its mode. The per-job jobs/
// folder is still created by the first Stage.
func EnsureRoot(path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return ErrNoWorkDir
	}
	if err := os.MkdirAll(path, 0o700); err != nil {
		return fmt.Errorf("workdir: create work root %s: %w", path, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("workdir: stat work root %s: %w", path, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("workdir: work root %s is not a directory", path)
	}
	probe, err := os.CreateTemp(path, ".write-probe-*")
	if err != nil {
		return fmt.Errorf("workdir: work root %s is not writable: %w", path, err)
	}
	name := probe.Name()
	closeErr := probe.Close()
	removeErr := os.Remove(name)
	if closeErr != nil {
		return fmt.Errorf("workdir: close write probe %s: %w", name, closeErr)
	}
	if removeErr != nil {
		return fmt.Errorf("workdir: remove write probe %s: %w", name, removeErr)
	}
	return nil
}

// New validates deps and builds a Stager rooted at workDir. workDir is the
// storage.paths.work_dir setting; the package never guesses it. settings
// supplies vault_dir, against which a relative track path is resolved.
func New(workDir string, tracks TrackReader, settingsReader SettingsReader) (*Stager, error) {
	if strings.TrimSpace(workDir) == "" {
		return nil, ErrNoWorkDir
	}
	if tracks == nil {
		return nil, errors.New("workdir: vault track reader is required")
	}
	if settingsReader == nil {
		return nil, errors.New("workdir: settings reader is required")
	}
	abs, err := filepath.Abs(workDir)
	if err != nil {
		return nil, fmt.Errorf("workdir: resolve work dir %s: %w", workDir, err)
	}
	return &Stager{workDir: filepath.Clean(abs), tracks: tracks, settings: settingsReader}, nil
}

func (j Job) validate() error {
	if j.ID <= 0 {
		return fmt.Errorf("%w: job id %d", ErrInvalidJob, j.ID)
	}
	if j.TargetTrackID <= 0 {
		return fmt.Errorf("%w: target track id %d", ErrInvalidJob, j.TargetTrackID)
	}
	for _, id := range j.ReferenceTrackIDs {
		if id <= 0 {
			return fmt.Errorf("%w: reference track id %d", ErrInvalidJob, id)
		}
	}
	return nil
}

// Stage copies and verifies every track in job under
// {WORK_DIR}/jobs/{job.ID}/. Any failure removes the job directory before
// returning, so a failed stage leaves no partial copies behind. On success the
// caller owns the directory and must call Cleanup when the job finishes.
func (s *Stager) Stage(ctx context.Context, job Job) (*Staging, error) {
	if err := job.validate(); err != nil {
		return nil, err
	}
	jobsRoot := s.jobsRoot()
	if err := os.MkdirAll(jobsRoot, 0o700); err != nil {
		return nil, fmt.Errorf("workdir: create jobs root %s: %w", jobsRoot, err)
	}
	dir := filepath.Join(jobsRoot, strconv.FormatInt(job.ID, 10))
	if err := os.Mkdir(dir, 0o700); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return nil, fmt.Errorf("%w: %s", ErrStagingExists, dir)
		}
		return nil, fmt.Errorf("workdir: create staging dir %s: %w", dir, err)
	}

	vaultDir, err := s.vaultDir(ctx)
	if err != nil {
		if wipeErr := os.RemoveAll(dir); wipeErr != nil {
			return nil, errors.Join(err, fmt.Errorf("workdir: wipe staging %s: %w", dir, wipeErr))
		}
		return nil, err
	}

	staging, err := s.stageTracks(ctx, job, dir, vaultDir)
	if err != nil {
		if wipeErr := os.RemoveAll(dir); wipeErr != nil {
			return nil, errors.Join(err, fmt.Errorf("workdir: wipe staging %s: %w", dir, wipeErr))
		}
		return nil, err
	}
	return staging, nil
}

func (s *Stager) stageTracks(ctx context.Context, job Job, dir, vaultDir string) (*Staging, error) {
	target, err := s.stageOne(ctx, "target", job.TargetTrackID, dir, vaultDir)
	if err != nil {
		return nil, err
	}
	staging := &Staging{JobID: job.ID, Dir: dir, Target: target}

	seen := map[int64]bool{job.TargetTrackID: true}
	for _, id := range job.ReferenceTrackIDs {
		if seen[id] {
			continue
		}
		seen[id] = true
		ref, err := s.stageOne(ctx, "ref", id, dir, vaultDir)
		if err != nil {
			return nil, err
		}
		staging.References = append(staging.References, ref)
	}
	return staging, nil
}

// stageOne looks up one vault track, resolves its stored path (relative to
// vault_dir, or a legacy absolute path) and copies it into dir.
func (s *Stager) stageOne(ctx context.Context, kind string, id int64, dir, vaultDir string) (StagedTrack, error) {
	rec, found, err := s.tracks.VaultTrackByID(ctx, id)
	if err != nil {
		return StagedTrack{}, fmt.Errorf("workdir: read vault track %d: %w", id, err)
	}
	if !found {
		return StagedTrack{}, fmt.Errorf("%w: %d", ErrTrackNotFound, id)
	}
	// A reference-only row is kept for timing correlation only (ADR-0031). It
	// stages as a ref like any other sibling, but never as the mux target.
	if kind == "target" && rec.TrackRole.Effective() == store.TrackRoleReference {
		return StagedTrack{}, fmt.Errorf("%w: track %d (%s) is reference-only and cannot be staged as the mux source",
			ErrReferenceTrack, id, rec.LangISO2)
	}
	if strings.TrimSpace(rec.FilePath) == "" {
		return StagedTrack{}, fmt.Errorf("%w: track %d has no file path", ErrTrackNotFound, id)
	}
	source, err := resolveStoredPath(vaultDir, rec.FilePath)
	if err != nil {
		return StagedTrack{}, err
	}
	base := filepath.Base(source)
	if !strings.EqualFold(filepath.Ext(base), ".mka") {
		return StagedTrack{}, fmt.Errorf("%w: track %d is not a .mka file: %s", ErrInvalidJob, id, rec.FilePath)
	}
	dst := filepath.Join(dir, fmt.Sprintf("%s-%d-%s", kind, id, base))
	return copyVerified(id, source, dst, rec.SHA256)
}

// vaultDir reads storage.paths.vault_dir. A missing section or empty value is
// not an error here: a legacy absolute track path still stages without it, and
// resolveStoredPath refuses only the relative shape that needs it.
func (s *Stager) vaultDir(ctx context.Context) (string, error) {
	raw, ok, err := s.settings.Get(ctx, settings.KeyStoragePaths)
	if err != nil {
		return "", fmt.Errorf("workdir: read storage.paths: %w", err)
	}
	if !ok {
		return "", nil
	}
	var paths settings.StoragePaths
	if err := json.Unmarshal(raw, &paths); err != nil {
		return "", fmt.Errorf("workdir: decode storage.paths: %w", err)
	}
	return strings.TrimSpace(paths.VaultDir), nil
}

// resolveStoredPath maps a stored audio_tracks.file_path to the path to open.
// Both shapes are read until the Organise Run converts a legacy row; the rule
// itself lives in [vault.ResolvePath] so staging and every other reader agree,
// and only the package's typed errors are translated here.
func resolveStoredPath(vaultDir, stored string) (string, error) {
	resolved, err := vault.ResolvePath(vaultDir, stored)
	if err == nil {
		return resolved, nil
	}
	switch {
	case errors.Is(err, vault.ErrNotConfigured):
		return "", fmt.Errorf("%w: track path %q is relative", ErrVaultNotConfigured, stored)
	case errors.Is(err, vault.ErrVaultPathEscape):
		return "", fmt.Errorf("%w: track path %q leaves %s", ErrVaultPathEscape, stored, vaultDir)
	case errors.Is(err, vault.ErrInvalidRequest):
		return "", fmt.Errorf("%w: track path is empty", ErrInvalidJob)
	}
	return "", err
}

// copyVerified streams src into dst (which must not exist), hashing the bytes
// actually written to the temp folder. The source is only ever opened read-only.
// A digest mismatch removes the copy and returns a *ChecksumError; the caller
// wipes the whole staging directory.
func copyVerified(id int64, src, dst, want string) (StagedTrack, error) {
	in, err := os.Open(src)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return StagedTrack{}, fmt.Errorf("%w: track %d: %s: %w", ErrVaultFileMissing, id, src, err)
		}
		return StagedTrack{}, fmt.Errorf("%w: track %d: %s: %w", ErrVaultFileRead, id, src, err)
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return StagedTrack{}, fmt.Errorf("workdir: create staged copy %s: %w", dst, err)
	}
	hasher := sha256.New()
	size, copyErr := io.Copy(io.MultiWriter(out, hasher), in)
	if copyErr == nil {
		copyErr = out.Sync()
	}
	closeErr := out.Close()
	if copyErr != nil {
		_ = os.Remove(dst)
		return StagedTrack{}, fmt.Errorf("workdir: copy %s -> %s: %w", src, dst, copyErr)
	}
	if closeErr != nil {
		_ = os.Remove(dst)
		return StagedTrack{}, fmt.Errorf("workdir: close staged copy %s: %w", dst, closeErr)
	}

	got := hex.EncodeToString(hasher.Sum(nil))
	wantNorm := strings.ToLower(strings.TrimSpace(want))
	if wantNorm == "" || got != wantNorm {
		_ = os.Remove(dst)
		return StagedTrack{}, &ChecksumError{TrackID: id, Path: src, Want: wantNorm, Got: got}
	}
	return StagedTrack{ID: id, SourcePath: src, Path: dst, SHA256: got, Size: size}, nil
}

// Cleanup removes {WORK_DIR}/jobs/{jobID}/. A missing directory is not an
// error, so cleanup is safe to call on both success and failure paths.
func (s *Stager) Cleanup(jobID int64) error {
	if jobID <= 0 {
		return fmt.Errorf("%w: job id %d", ErrInvalidJob, jobID)
	}
	dir := filepath.Join(s.jobsRoot(), strconv.FormatInt(jobID, 10))
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("workdir: remove staging %s: %w", dir, err)
	}
	return nil
}

// ReapStale removes every job directory under {WORK_DIR}/jobs whose
// modification time is older than olderThan. It is the boot-time counterpart
// of the extraction worker's stale-staging reaper.
func (s *Stager) ReapStale(olderThan time.Time) error {
	entries, err := os.ReadDir(s.jobsRoot())
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("workdir: read jobs root: %w", err)
	}
	var errs []error
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !info.ModTime().Before(olderThan) {
			continue
		}
		path := filepath.Join(s.jobsRoot(), entry.Name())
		if err := os.RemoveAll(path); err != nil {
			errs = append(errs, fmt.Errorf("remove %s: %w", path, err))
		}
	}
	return errors.Join(errs...)
}

func (s *Stager) jobsRoot() string { return filepath.Join(s.workDir, "jobs") }
