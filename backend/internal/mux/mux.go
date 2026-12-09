package mux

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Subject412/dubarr/backend/internal/analyze"
	"github.com/Subject412/dubarr/backend/internal/gate"
	"github.com/Subject412/dubarr/backend/internal/probe"
)

// DefaultTimeout bounds one mkvmerge remux. Unlike probe/gate this is a bulk
// operation, so the hang guard is generous rather than a performance budget.
const DefaultTimeout = 30 * time.Minute

// filmDriftToleranceMS bounds how far the picture's length may move between
// the worker's probe of the live target and the muxer's probe of its
// Copy-on-Work copy before the job requeues instead of publishing a trim
// computed against an old release (ADR-0027).
const filmDriftToleranceMS int64 = 1000

// containerGrowthToleranceMS is the largest container growth a publish may
// accept (ADR-0027): one audio block plus mkvmerge rounding. It is a backstop
// against a real overhang, not the trim's precision, and a publish that exceeds
// it fails with [ErrOverlong] before the rename.
const containerGrowthToleranceMS int64 = 1000

// Mux output destination modes (ADR-0011). The zero value means replace, so a
// caller that does not know about modes keeps the historical behaviour.
const (
	OutputModeReplace  = "replace"
	OutputModeSeparate = "separate"
)

// SeparateSuffix is appended to the source Target basename in separate mode:
// "Movie (2021) [TDARR].mkv" becomes "Movie (2021) [TDARR].dubarr.mkv".
const SeparateSuffix = ".dubarr.mkv"

// Candidate is one queued vault track that may be muxed into the target. M5-3
// supplies the queue; Mux only resolves it.
type Candidate struct {
	TrackID int64
	// LangISO2 is the archived track language (ISO 639-1 or any spelling
	// probe.ISO639_1 understands).
	LangISO2 string
	// Variant is the audio_tracks.variant (dubbing, lektor, original, ...).
	Variant string
	// TargetFilename is the target file the track is queued against. An empty
	// value means the job's own target.
	TargetFilename string
}

// Job is a completed sync job ready to be muxed into its target.
type Job struct {
	// ID names {WORK_DIR}/jobs/{id}/ and is the sync_mux_jobs row id.
	ID int64
	// WorkDir is storage.paths.work_dir (the temp folder root), not the job dir.
	WorkDir string
	// TargetPath is the library MKV to publish into. Only the Processing Gate and
	// the copy read it; it is never edited in place.
	TargetPath string
	// TargetLangISO2 is the language of the incoming track (audio_tracks
	// lang_iso2), written as the Matroska track language. A code that cannot
	// be resolved to an ISO 639-2 language is written as "und" (see
	// [Muxer.Mux]); mkvmerge rejects such a code outright.
	TargetLangISO2 string
	// AudioPath is the synced .mka already staged by Copy-on-Work under
	// {WORK_DIR}/jobs/{id}/.
	AudioPath string
	// SyncOffsetMS is final_offset_ms: offset = t_target - t_donor, positive
	// delays the donor (mkvmerge --sync 0:+N), negative advances it
	// (GLOSSARY "Sync Offset").
	SyncOffsetMS int64
	// FilmDurationMS is the film's length (the picture, not the container) as
	// probed by the worker before the mux, in milliseconds. 0 means unknown and
	// disables only the stale-length check: the post-mux growth guard runs
	// regardless (ADR-0027).
	FilmDurationMS int64
	// TrackTitle is the Matroska track name. It is an explicit override for a
	// caller that knows better (tests, the mux re-check path); empty selects
	// [DefaultTrackTitle], which names the track after its language.
	TrackTitle string
	// SetDefault marks the appended track as the container default.
	SetDefault bool
	// Gate is the target.tag_filter rule re-checked against the base filename
	// and, when the arr source is active, Arr.
	Gate gate.Rule
	// Arr is the target's arr_library_cache metadata (tag labels and canonical
	// root folder, ADR-0009) used by the gate's arr source. Zero value means no
	// arr row, which fails closed while that source is active.
	Arr gate.ArrMetadata
	// OutputMode is "" or "replace" (atomic replace of TargetPath) or
	// "separate" (write <basename>.dubarr.mkv into OutputDir and leave the
	// Target untouched, ADR-0011).
	OutputMode string
	// OutputDir is storage.paths.output_dir, used only in separate mode. It
	// must already exist; Mux canonicalizes it with EvalSymlinks and confines
	// the destination to it.
	OutputDir string
	// Force bypasses the filename gate only when security.options
	// allow_force_tag_override is on; the caller owns that switch.
	Force bool
	// Report is the completed analysis; Verdict must be ok or stable.
	Report analyze.Report
	// Candidates are the queued vault tracks for this target, used to
	// loud-fail ambiguous pairings. An empty slice means the job itself is the
	// only mapping and there is nothing to disambiguate.
	Candidates []Candidate
}

// Result describes a successful publish.
type Result struct {
	OutputPath string
	// WorkCopy is the Copy-on-Work target copy mkvmerge read. With AudioPath
	// it names an input of this call, not an artifact: the job staging
	// directory is removed before Mux returns, so both paths are already gone
	// and serve only as log and job-record identifiers. A caller that needs
	// the bytes must copy or record them before calling Mux.
	WorkCopy string
	// AudioPath is the staged .mka that was appended; see WorkCopy.
	AudioPath string
	// Language and TrackTitle are what were written onto the new track;
	// Language is "und" when the job's language could not be resolved.
	Language   string
	TrackTitle string
	// Command is the exact mkvmerge argv (including argv[0]) for job logs.
	Command []string
}

// Dependencies configure a Muxer. All fields are optional.
type Dependencies struct {
	// MKVMergePath pins the binary; empty resolves mkvmerge on PATH.
	MKVMergePath string
	// FfprobePath pins the validation binary; empty resolves ffprobe on PATH.
	FfprobePath string
	// LookPath overrides binary discovery (tests).
	LookPath func(string) (string, error)
	// Run executes the tool and returns combined output; nil uses
	// exec.CommandContext.
	Run func(ctx context.Context, name string, args ...string) ([]byte, error)
	// Timeout bounds one invocation; 0 selects DefaultTimeout.
	Timeout time.Duration
	// Warnf receives non-fatal diagnostics such as a failed staging removal;
	// nil uses log.Printf with a "WARN" prefix.
	Warnf func(format string, args ...any)
}

// Muxer performs tag-gated, atomic muxing.
type Muxer struct {
	mkvmergePath string
	ffprobePath  string
	lookPath     func(string) (string, error)
	run          func(ctx context.Context, name string, args ...string) ([]byte, error)
	timeout      time.Duration
	// rename publishes the validated temp. It is os.Rename in production,
	// same-directory on both sides, and overridable so tests can prove a
	// cross-device failure aborts instead of falling back to copy+delete.
	rename func(oldpath, newpath string) error
	warnf  func(string, ...any)
}

// New builds a Muxer. A missing tool is reported from Mux, not here.
func New(deps Dependencies) *Muxer {
	m := &Muxer{
		mkvmergePath: deps.MKVMergePath,
		ffprobePath:  deps.FfprobePath,
		lookPath:     deps.LookPath,
		run:          deps.Run,
		timeout:      deps.Timeout,
		rename:       os.Rename,
		warnf:        deps.Warnf,
	}
	if m.warnf == nil {
		m.warnf = func(format string, args ...any) {
			log.Printf("WARN "+format, args...)
		}
	}
	if m.lookPath == nil {
		m.lookPath = exec.LookPath
	}
	if m.run == nil {
		m.run = execRun
	}
	if m.timeout <= 0 {
		m.timeout = DefaultTimeout
	}
	return m
}

// Mux publishes one synchronized track into its target.
//
// Order is deliberate: verdict, ambiguity and the Processing Gate are all resolved
// read-only before the first write, so an abort leaves the target directory and
// the temp folder untouched. The destination (ADR-0011) is resolved next: replace
// mode publishes over the Target, separate mode publishes
// <basename>.dubarr.mkv in Job.OutputDir and refuses to overwrite an existing
// file. The target is then copied into {WORK_DIR}/jobs/{id}/, mkvmerge writes a
// uniquely named hidden temp in the destination directory (same filesystem),
// ffprobe validates the result, and only then is the temp renamed into place
// (ADR-0018). No .bak sidecar is ever written. Any failure removes only
// the temp this call created and leaves the original bytes in place. In replace
// mode the target is re-identified immediately before the swap: if the media
// manager replaced it while mkvmerge ran, the temp is discarded and the call
// fails with [ErrTargetChanged] (ADR-0018). Staging is owned by this call: once
// {WORK_DIR}/jobs/{id} has been created, every return path removes it again, so
// no caller has to. That removal is idempotent, which keeps a second cleanup by
// the sync worker a no-op.
func (m *Muxer) Mux(ctx context.Context, job Job) (Result, error) {
	target, _, jobDir, lang, err := job.normalize()
	if err != nil {
		return Result{}, err
	}

	info, err := os.Stat(target)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Result{}, fmt.Errorf("%w: %s", ErrTargetMissing, target)
		}
		return Result{}, fmt.Errorf("%w: stat %s: %v", ErrTargetMissing, target, err)
	}
	if !info.Mode().IsRegular() {
		return Result{}, fmt.Errorf("%w: %s is not a regular file", ErrTargetMissing, target)
	}

	if err := checkVerdict(job.Report); err != nil {
		return Result{}, err
	}
	if err := checkAmbiguity(job, target, lang); err != nil {
		return Result{}, err
	}
	if !job.Force {
		res := job.Gate.Classify(filepath.Base(target), job.Arr)
		if res.Status != gate.StatusEligible {
			return Result{}, fmt.Errorf("%w: %s is %s (matched %v, missing %v; arr matched %v, missing %v)",
				ErrIneligible, filepath.Base(target), res.Status, res.Matched, res.Missing, res.ArrMatched, res.ArrMissing)
		}
	}
	audio, err := resolveAudio(job.AudioPath, jobDir)
	if err != nil {
		return Result{}, err
	}
	audioInfo, err := os.Stat(audio)
	if err != nil || !audioInfo.Mode().IsRegular() {
		return Result{}, fmt.Errorf("%w: %s", ErrAudioMissing, audio)
	}

	title := strings.TrimSpace(job.TrackTitle)
	if title == "" {
		title = DefaultTrackTitle(lang)
	}
	// A legacy stored value the table cannot resolve reaches here as its raw
	// token (see Job.normalize), and mkvmerge refuses exactly those with exit 2
	// ("'zz' is not a valid ISO 639-2 language code") — which would kill the
	// job here, after the Copy-on-Work copy and before any publish, leaving the
	// "ZZ DUB" title fallback above unreachable for the languages that need it.
	// Resolve the code once, before mkvmerge, and write und when the table
	// cannot: an unlabelled track in a published file beats a failed job.
	containerLang := muxLanguage(lang)
	if containerLang != lang {
		m.warnf("mux: target language %q is not a resolvable ISO 639-2 language; writing und on the appended track of %s",
			lang, filepath.Base(target))
	}

	// Resolve (and in separate mode validate and reserve) the publish
	// destination before any write, so an unusable destination cannot leave a
	// work copy or a temp behind.
	mode, dest, err := resolveDestination(target, job)
	if err != nil {
		return Result{}, err
	}

	if err := os.MkdirAll(jobDir, 0o755); err != nil {
		return Result{}, fmt.Errorf("%w: create job dir: %v", ErrPublish, err)
	}
	// Issue #23: this call owns the staging it creates. From here on, every
	// return path — the published success and every failure below — removes
	// {WORK_DIR}/jobs/{id}, so a standalone Mux leaves no directory behind.
	// os.RemoveAll treats an already absent directory as success, which keeps
	// the sync worker's own cleanup of the same job harmless. Aborts above
	// return before this point and therefore never touch a caller's staging.
	defer func() {
		if err := os.RemoveAll(jobDir); err != nil {
			m.warnf("mux: remove job staging %s: %v", jobDir, err)
		}
	}()
	workCopy := filepath.Join(jobDir, "target"+filepath.Ext(target))
	if err := copyFile(target, workCopy, 0o644); err != nil {
		return Result{}, fmt.Errorf("%w: work copy: %v", ErrPublish, err)
	}
	// ADR-0018: record what mkvmerge is about to read, taken after the copy
	// so the identity describes the bytes actually copied rather than a file
	// that was already replaced before the copy started.
	identity, err := captureTargetIdentity(target)
	if err != nil {
		return Result{}, fmt.Errorf("%w: stat target after copy: %v", ErrTargetMissing, err)
	}

	bin := m.mkvmergePath
	if bin == "" {
		if bin, err = m.lookPath("mkvmerge"); err != nil {
			return Result{}, fmt.Errorf("%w: mkvmerge not found on PATH: %v", ErrTool, err)
		}
	}
	probeBin := m.ffprobePath
	if probeBin == "" {
		if probeBin, err = m.lookPath("ffprobe"); err != nil {
			return Result{}, fmt.Errorf("%w: ffprobe not found on PATH: %v", ErrTool, err)
		}
	}
	// ADR-0027: the worker probed the live target, then muxes minutes later.
	// When it supplied a film length, re-probe the copy this call actually
	// works from and requeue rather than publish a trim computed against an old
	// release. A probe that states no duration (0) is not a mismatch — there is
	// nothing to compare — so it warns and continues; the growth guard below
	// still protects the file.
	if job.FilmDurationMS > 0 {
		got, probeErr := m.FilmDurationMS(ctx, workCopy)
		if probeErr != nil {
			// FilmDurationMS already wraps ErrTool; add the job context once.
			return Result{}, fmt.Errorf("mux: film duration of %s: %w", filepath.Base(workCopy), probeErr)
		}
		switch {
		case got == 0:
			m.warnf("mux: %s states no film duration; skipping the stale-length check for job %d",
				filepath.Base(workCopy), job.ID)
		case got-job.FilmDurationMS > filmDriftToleranceMS, job.FilmDurationMS-got > filmDriftToleranceMS:
			return Result{}, fmt.Errorf("%w: %s is %d ms long, the job expected %d ms",
				ErrTargetChanged, target, got, job.FilmDurationMS)
		}
	}
	// Baseline for the pre-rename validation: the Copy-on-Work bytes carry the
	// target's own audio tracks. The same probe reports their languages, so a
	// target that already carries the job's language is refused here — before
	// mkvmerge runs and before the temp is created (#501). Probing the copy
	// rather than the library file keeps the verdict about the bytes this call
	// actually works from; the caller's mirror may lag behind the container.
	beforeAudio, langs, err := m.probeAudio(ctx, probeBin, workCopy)
	if err != nil {
		return Result{}, fmt.Errorf("%w: pre-mux probe of %s: %v", ErrTool, filepath.Base(workCopy), err)
	}
	if probe.HasLanguage(langs, job.TargetLangISO2) {
		return Result{}, fmt.Errorf("%w: %s already carries %s",
			ErrDuplicateLanguage, filepath.Base(target), job.TargetLangISO2)
	}

	// The temp is unique per job and reserved with O_EXCL, so two concurrent
	// Mux calls never share (or delete) each other's work. It is created in
	// the destination directory so the later rename stays on one filesystem.
	// Only the file this call created is removed on failure.
	temp, tempOut, err := createTempBeside(dest, "dubarr", 0o644)
	if err != nil {
		return Result{}, err
	}
	_ = tempOut.Close()
	published := false
	defer func() {
		if !published {
			_ = os.Remove(temp)
		}
	}()

	// ADR-0004: the target is input 0 and is copied as-is; per-input
	// options bind to the appended .mka (input 0 of that file).
	args := []string{
		"-o", temp,
		"--quiet",
		workCopy,
		"--language", "0:" + containerLang,
		"--track-name", "0:" + title,
		"--sync", "0:" + strconv.FormatInt(job.SyncOffsetMS, 10),
		"--default-track-flag", "0:" + yesNo(job.SetDefault),
		audio,
	}
	if _, err := m.invoke(ctx, bin, args...); err != nil {
		return Result{}, err
	}
	if err := syncFile(temp); err != nil {
		return Result{}, fmt.Errorf("%w: sync temp: %v", ErrPublish, err)
	}
	if fi, err := os.Stat(temp); err != nil || fi.Size() == 0 {
		return Result{}, fmt.Errorf("%w: mkvmerge produced no output", ErrTool)
	}

	// ADR-0004: validate the muxed file before it replaces the original.
	// A probe failure or a missing track aborts with the original intact.
	if err := m.validatePublished(ctx, probeBin, temp, beforeAudio); err != nil {
		return Result{}, err
	}
	// ADR-0027: a publish never grows the container it replaces. Separate mode
	// replaces nothing (ADR-0011), so this bound applies to replace mode only;
	// there it runs even when Job.FilmDurationMS is 0, because the guard must
	// not depend on the worker's arithmetic. Growth is a property of the
	// container, so the comparison uses format.duration on both sides rather
	// than the picture's clock. When either side states no duration the
	// comparison has no operand and is skipped. A refusal is a hard failure:
	// the temp and the staging go, the target is untouched.
	if mode == OutputModeReplace {
		if err := m.checkContainerGrowth(ctx, probeBin, workCopy, temp); err != nil {
			return Result{}, err
		}
	}

	// ADR-0018: publish only over the file this call actually copied. A mux
	// takes minutes and the media manager does not wait, so arr may have
	// replaced the target meanwhile; renaming this temp would then destroy a
	// brand-new release and still look like a successful mux. The check is as
	// late as it can be — mkvmerge has finished and the temp has validated —
	// and a mismatch publishes nothing: the temp and the staging go and the
	// target and every other file beside it stay exactly as they are.
	//
	// Separate mode reads the target but never replaces it (ADR-0011), so a
	// target that moved underneath is harmless there and must not abort the
	// job. That asymmetry is deliberate.
	if mode == OutputModeReplace {
		same, err := identity.matches(target)
		if err != nil {
			return Result{}, fmt.Errorf("%w: re-stat target %s: %v", ErrTargetMissing, target, err)
		}
		if !same {
			return Result{}, fmt.Errorf("%w: %s", ErrTargetChanged, target)
		}
	}

	// Same directory as the destination, so this rename is atomic on one
	// filesystem. The temp is flushed above; in replace mode the original is
	// still intact until this succeeds. A cross-device rename is a hard error:
	// there is no copy+delete fallback (ADR-0011).
	//
	// No sidecar is written: safety comes from validating the temp before the
	// swap (ADR-0018), not from a copy beside the target. A pre-existing
	// <target>.bak — created by an older dubarr or by the operator — is never
	// touched: this call only ever renames the temp it created.
	if err := m.publish(temp, dest); err != nil {
		return Result{}, err
	}
	published = true

	return Result{
		OutputPath: dest,
		WorkCopy:   workCopy,
		AudioPath:  audio,
		Language:   containerLang,
		TrackTitle: title,
		Command:    append([]string{bin}, args...),
	}, nil
}

// publish renames the validated temp into place. EXDEV means the destination
// and the temp ended up on different filesystems; that is a configuration
// error to report, never a reason to copy and delete (which would lose the
// atomic publish guarantee, ADR-0011).
func (m *Muxer) publish(temp, dest string) error {
	if err := m.rename(temp, dest); err != nil {
		if errors.Is(err, syscall.EXDEV) {
			return fmt.Errorf("%w: %s and %s are on different filesystems: %v", ErrCrossDevice, temp, dest, err)
		}
		return fmt.Errorf("%w: rename output: %v", ErrPublish, err)
	}
	return nil
}

// targetIdentity is the identity of the target bytes a mux copied: inode, size
// and mtime (ADR-0018).
type targetIdentity struct {
	info  os.FileInfo
	size  int64
	mtime time.Time
}

// captureTargetIdentity stats path and records what was copied. It is called
// immediately after the Copy-on-Work copy, so the identity describes the bytes
// mkvmerge actually reads.
func captureTargetIdentity(path string) (targetIdentity, error) {
	info, err := os.Stat(path)
	if err != nil {
		return targetIdentity{}, err
	}
	return targetIdentity{info: info, size: info.Size(), mtime: info.ModTime()}, nil
}

// matches reports whether path is still the file this identity was captured
// from: the same inode (os.SameFile) with the same size and mtime. A replaced
// file, a rewrite in place and a vanished target are all mismatches, so the
// caller must not publish over it. A stat failure is reported as an error
// rather than being taken as "unchanged". Linux only, like the rest
// (ADR-0016).
func (t targetIdentity) matches(path string) (bool, error) {
	info, err := os.Stat(path)
	if err != nil {
		return false, err
	}
	if !os.SameFile(t.info, info) {
		return false, nil
	}
	return t.size == info.Size() && t.mtime.Equal(info.ModTime()), nil
}

// requireMatroska refuses a path whose extension cannot hold Matroska output.
//
// mkvmerge only ever writes Matroska, so publishing its bytes under any other
// extension (an .mp4 target in replace mode, for instance) would silently
// corrupt the file. Only .mkv and .mka are accepted, case-insensitively. The
// check runs with destination resolution, before any write.
func requireMatroska(path string) error {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".mkv", ".mka":
		return nil
	}
	return fmt.Errorf("%w: %s is not a Matroska container (.mkv or .mka)", ErrUnsupportedContainer, path)
}

// resolveDestination maps Job.OutputMode onto a publish path.
//
// replace (the zero value) publishes over the Target. separate canonicalizes
// Job.OutputDir with EvalSymlinks, requires it to be an existing directory,
// derives "<basename>.dubarr.mkv" from the Target and fails when that file
// already exists: no silent overwrite, no auto-suffixing (ADR-0011). Both
// modes first refuse a target or destination that is not Matroska, so a
// refusal happens before any write.
func resolveDestination(target string, job Job) (mode, dest string, err error) {
	if err := requireMatroska(target); err != nil {
		return "", "", err
	}
	switch strings.ToLower(strings.TrimSpace(job.OutputMode)) {
	case "", OutputModeReplace:
		return OutputModeReplace, target, nil
	case OutputModeSeparate:
	default:
		return "", "", fmt.Errorf("%w: output mode %q", ErrInvalidJob, job.OutputMode)
	}
	if strings.TrimSpace(job.OutputDir) == "" {
		return "", "", fmt.Errorf("%w: separate output mode requires storage.paths.output_dir", ErrInvalidJob)
	}
	abs, err := filepath.Abs(job.OutputDir)
	if err != nil {
		return "", "", fmt.Errorf("%w: resolve output dir: %v", ErrInvalidJob, err)
	}
	dir, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", "", fmt.Errorf("%w: output dir %s: %v", ErrOutputDir, job.OutputDir, err)
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return "", "", fmt.Errorf("%w: %s is not a directory", ErrOutputDir, dir)
	}
	base := strings.TrimSuffix(filepath.Base(target), filepath.Ext(target))
	dest = filepath.Join(dir, base+SeparateSuffix)
	// The naming rule already yields a .mkv, but the resolved destination is
	// what this call publishes into, so it is the path the guard vouches for.
	if err := requireMatroska(dest); err != nil {
		return "", "", err
	}
	if _, err := os.Lstat(dest); err == nil {
		return "", "", fmt.Errorf("%w: %s", ErrOutputExists, dest)
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", "", fmt.Errorf("%w: stat %s: %v", ErrPublish, dest, err)
	}
	return OutputModeSeparate, dest, nil
}

// normalize validates the job shape and returns canonical paths. Symlinks are
// resolved so a rename replaces the real target, never a link pointing at it.
func (j Job) normalize() (target, workDir, jobDir, lang string, err error) {
	if j.ID <= 0 {
		return "", "", "", "", fmt.Errorf("%w: job id must be positive", ErrInvalidJob)
	}
	if strings.TrimSpace(j.WorkDir) == "" {
		return "", "", "", "", ErrNoWorkDir
	}
	if strings.TrimSpace(j.TargetPath) == "" || strings.TrimSpace(j.AudioPath) == "" {
		return "", "", "", "", fmt.Errorf("%w: target path and staged audio are required", ErrInvalidJob)
	}
	lang = probe.ISO639_1(j.TargetLangISO2)
	if lang == "" {
		// A value already stored before the vocabulary was strict is kept as
		// its raw token: muxLanguage writes "und" and DefaultTrackTitle keeps
		// the dub marker, so an unlabelled track in a published file beats
		// failing a job over a legacy row. Absent and undetermined values have
		// no language at all and still abort. The mux never stores a value.
		legacy, ok := probe.LegacyToken(j.TargetLangISO2)
		if !ok {
			return "", "", "", "", fmt.Errorf("%w: target language %q has no ISO 639-1 mapping", ErrAmbiguous, j.TargetLangISO2)
		}
		lang = legacy
	}
	absWork, err := filepath.Abs(j.WorkDir)
	if err != nil {
		return "", "", "", "", fmt.Errorf("%w: resolve work dir: %v", ErrInvalidJob, err)
	}
	workDir = filepath.Clean(absWork)
	jobDir = filepath.Join(workDir, "jobs", strconv.FormatInt(j.ID, 10))

	absTarget, err := filepath.Abs(j.TargetPath)
	if err != nil {
		return "", "", "", "", fmt.Errorf("%w: resolve target: %v", ErrInvalidJob, err)
	}
	if target, err = filepath.EvalSymlinks(absTarget); err != nil {
		return "", "", "", "", fmt.Errorf("%w: %s: %v", ErrTargetMissing, j.TargetPath, err)
	}
	return target, workDir, jobDir, lang, nil
}

// checkVerdict accepts the settled ok/stable reports, and a drifting report
// the fitter classified as a clean drift whose tempo factor the worker has
// already folded into the job's single encode: that track is aligned, so the
// guard has nothing to refuse (#86). Every other drifting report — a cut, an
// uncorrected drift, a missing application record — plus unreliable,
// out-of-range and missing verdicts fail loudly (PLAN.md M5-1).
func checkVerdict(r analyze.Report) error {
	switch strings.ToLower(strings.TrimSpace(r.Verdict)) {
	case analyze.VerdictOK, analyze.ClassificationStable:
		return nil
	case analyze.VerdictDrifting:
		if r.Fit != nil && r.Fit.Shape == analyze.ShapeDrift && r.Fit.TempoApplied && r.Application != nil {
			return nil
		}
	}
	return fmt.Errorf("%w: verdict %q (classification %q)", ErrVerdict, r.Verdict, r.Classification)
}

// checkAmbiguity enforces the loud-fail rule before any write.
//
// A candidate applies when its target filename matches this target's base name
// (empty means "this target"). Every applicable candidate must carry a
// normalizable language, and exactly one of them must carry the job's target
// language: two queued tracks for the same target/language (e.g. a dubbing and
// a lektor) make the pairing ambiguous, and a candidate set with no member for
// the report's language means the language mapping is broken.
func checkAmbiguity(job Job, target, lang string) error {
	if len(job.Candidates) == 0 {
		return nil
	}
	base := filepath.Base(target)
	seen := map[int64]Candidate{}
	anonymous := 0
	for _, c := range job.Candidates {
		if c.TargetFilename != "" && !strings.EqualFold(filepath.Base(c.TargetFilename), base) {
			continue
		}
		candLang := probe.ISO639_1(c.LangISO2)
		if candLang == "" {
			// Candidates are read from stored rows too, so the same legacy
			// tolerance Job.normalize applies to the job's own language applies
			// here: the self-candidate of a legacy "zz" target must pair with
			// the job before muxLanguage turns it into "und". Only a value with
			// no language at all is refused.
			legacy, ok := probe.LegacyToken(c.LangISO2)
			if !ok {
				return fmt.Errorf("%w: queued track %d has no ISO 639-1 language (%q)",
					ErrAmbiguous, c.TrackID, c.LangISO2)
			}
			candLang = legacy
		}
		if candLang != lang {
			continue
		}
		if c.TrackID > 0 {
			seen[c.TrackID] = c
			continue
		}
		anonymous++
		seen[-int64(anonymous)] = c
	}
	switch {
	case len(seen) == 0:
		return fmt.Errorf("%w: no queued vault track maps to %s for %s", ErrAmbiguous, lang, base)
	case len(seen) > 1:
		return fmt.Errorf("%w: %d queued vault tracks map to %s for %s", ErrAmbiguous, len(seen), lang, base)
	}
	return nil
}

// resolveAudio canonicalizes the staged audio and confines it to the job
// directory: ADR-0002 forbids reading a vault file during mux.
func resolveAudio(audioPath, jobDir string) (string, error) {
	abs, err := filepath.Abs(audioPath)
	if err != nil {
		return "", fmt.Errorf("%w: resolve audio: %v", ErrInvalidJob, err)
	}
	audio, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("%w: %s: %v", ErrAudioMissing, audioPath, err)
	}
	root, err := filepath.EvalSymlinks(jobDir)
	if err != nil {
		return "", fmt.Errorf("%w: job dir %s: %v", ErrInvalidJob, jobDir, err)
	}
	rel, err := filepath.Rel(root, audio)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%w: staged audio %s is outside %s", ErrInvalidJob, audio, root)
	}
	return audio, nil
}

// createTempBeside reserves a unique hidden temp path in the target's own
// directory, so the later rename stays on one filesystem. The name is random
// and created O_EXCL: concurrent Mux calls on the same target can neither
// collide with nor remove each other's work (vault/pipeline.go createTemp).
// The returned file is owned by the caller and is removed by it on failure.
func createTempBeside(target, tag string, perm os.FileMode) (string, *os.File, error) {
	dir, base := filepath.Dir(target), filepath.Base(target)
	for attempt := 0; attempt < 4; attempt++ {
		var raw [8]byte
		if _, err := rand.Read(raw[:]); err != nil {
			return "", nil, fmt.Errorf("%w: random temp name: %v", ErrPublish, err)
		}
		path := filepath.Join(dir, base+"."+tag+"-"+hex.EncodeToString(raw[:])+".tmp")
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return "", nil, fmt.Errorf("%w: create temp in %s: %v", ErrPublish, dir, err)
		}
		return path, f, nil
	}
	return "", nil, fmt.Errorf("%w: create temp in %s: no unique name after retries", ErrPublish, dir)
}

// probeAudio runs ffprobe and reports how many audio streams path carries and
// the language tag of each of them. Any non-zero exit is a failure: unlike
// mkvmerge there is no warning exit worth accepting here. A stream with no
// language tag contributes nothing to languages, so an unlabelled track never
// matches a wanted language.
func (m *Muxer) probeAudio(ctx context.Context, bin, path string) (int, []string, error) {
	ctx, cancel := context.WithTimeout(ctx, m.timeout)
	defer cancel()
	out, err := m.run(ctx, bin, "-v", "error",
		"-show_entries", "stream=codec_type:stream_tags=language", "-of", "json", path)
	if err != nil {
		if ctx.Err() != nil {
			return 0, nil, fmt.Errorf("timed out after %s", m.timeout)
		}
		return 0, nil, fmt.Errorf("%v: %s", err, tail(out))
	}
	var doc struct {
		Streams []struct {
			CodecType string `json:"codec_type"`
			Tags      struct {
				Language string `json:"language"`
			} `json:"tags"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(out, &doc); err != nil {
		return 0, nil, fmt.Errorf("decode ffprobe output: %v", err)
	}
	count := 0
	var languages []string
	for _, s := range doc.Streams {
		if s.CodecType != "audio" {
			continue
		}
		count++
		if s.Tags.Language != "" {
			languages = append(languages, s.Tags.Language)
		}
	}
	return count, languages, nil
}

// validatePublished re-probes the muxed temp before the atomic rename
// (ADR-0004): ffprobe must succeed and exactly one audio track must have been
// appended. A failure returns ErrPublish and leaves the original untouched.
// The probe's languages are not consulted here: the append count is the
// invariant, and the duplicate-language refusal ran before mkvmerge.
func (m *Muxer) validatePublished(ctx context.Context, bin, path string, beforeAudio int) error {
	got, _, err := m.probeAudio(ctx, bin, path)
	if err != nil {
		return fmt.Errorf("%w: post-mux probe of %s: %v", ErrPublish, filepath.Base(path), err)
	}
	if want := beforeAudio + 1; got != want {
		return fmt.Errorf("%w: post-mux probe of %s found %d audio tracks, want %d",
			ErrPublish, filepath.Base(path), got, want)
	}
	return nil
}

// FilmDurationMS returns the length of the picture in path, in milliseconds,
// in the order ADR-0027 settles:
//
//  1. the first video stream's own duration, when ffprobe states it;
//  2. the video stream's packet timeline, demux only (no decode):
//     max(pts + duration) - min(pts), with the previous packet's duration as
//     the fallback for a packet that states none;
//  3. the container duration, only when there is no video stream or no video
//     packet at all.
//
// The picture is the clock, not the container: a target that already carries
// an overlong audio track reports an inflated format.duration, while its video
// stream duration and its video packets still describe the film. Audio packets
// are excluded by -select_streams v:0, so legacy overhang cannot move the
// result. 0 with a nil error means none of the three stated a length. A probe
// invocation or decode failure wraps [ErrTool], so a caller probing a file
// directly (the sync worker, before it muxes) can classify a tool quirk
// without inspecting strings. The packet pass reads the file sequentially
// without decoding, the same order of I/O as the Copy-on-Work copy the mux
// already makes.
func (m *Muxer) FilmDurationMS(ctx context.Context, path string) (int64, error) {
	bin := m.ffprobePath
	if bin == "" {
		var err error
		if bin, err = m.lookPath("ffprobe"); err != nil {
			return 0, fmt.Errorf("%w: ffprobe not found on PATH: %v", ErrTool, err)
		}
	}

	out, err := m.probe(ctx, bin, "-v", "error",
		"-show_entries", "stream=codec_type,duration:format=duration", "-of", "json", path)
	if err != nil {
		return 0, fmt.Errorf("%w: film duration of %s: %v", ErrTool, path, err)
	}
	var meta struct {
		Streams []struct {
			CodecType string `json:"codec_type"`
			Duration  string `json:"duration"`
		} `json:"streams"`
		Format struct {
			Duration string `json:"duration"`
		} `json:"format"`
	}
	if err := json.Unmarshal(out, &meta); err != nil {
		return 0, fmt.Errorf("%w: decode film duration of %s: %v", ErrTool, path, err)
	}
	containerMS, containerOK := parseSeconds(meta.Format.Duration)

	hasVideo := false
	for _, s := range meta.Streams {
		if s.CodecType != "video" {
			continue
		}
		hasVideo = true
		if ms, ok := parseSeconds(s.Duration); ok {
			return ms, nil
		}
		break
	}
	if !hasVideo {
		if containerOK {
			return containerMS, nil
		}
		return 0, nil
	}

	out, err = m.probe(ctx, bin, "-v", "error", "-select_streams", "v:0",
		"-show_entries", "packet=pts_time,duration_time", "-of", "csv=p=0", path)
	if err != nil {
		return 0, fmt.Errorf("%w: video packet timeline of %s: %v", ErrTool, path, err)
	}
	if ms, ok := packetSpanMS(out); ok {
		return ms, nil
	}
	if containerOK {
		return containerMS, nil
	}
	return 0, nil
}

// VideoFrameRate reports the target's picture rate from one ffprobe call:
// avg_frame_rate first (the rate the container states it played at), then
// r_frame_rate (the nominal rate). 0 with a nil error means the file has no
// video stream or states no rate; the worker then skips its container
// cross-check rather than failing a correction it measured itself. A probe or
// decode failure wraps [ErrTool], the same classification as
// [Muxer.FilmDurationMS].
func (m *Muxer) VideoFrameRate(ctx context.Context, path string) (float64, error) {
	bin := m.ffprobePath
	if bin == "" {
		var err error
		if bin, err = m.lookPath("ffprobe"); err != nil {
			return 0, fmt.Errorf("%w: ffprobe not found on PATH: %v", ErrTool, err)
		}
	}

	out, err := m.probe(ctx, bin, "-v", "error", "-select_streams", "v:0",
		"-show_entries", "stream=avg_frame_rate,r_frame_rate", "-of", "json", path)
	if err != nil {
		return 0, fmt.Errorf("%w: frame rate of %s: %v", ErrTool, path, err)
	}
	var meta struct {
		Streams []struct {
			AvgFrameRate string `json:"avg_frame_rate"`
			RFrameRate   string `json:"r_frame_rate"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(out, &meta); err != nil {
		return 0, fmt.Errorf("%w: decode frame rate of %s: %v", ErrTool, path, err)
	}
	if len(meta.Streams) == 0 {
		return 0, nil
	}
	if fps, ok := parseRational(meta.Streams[0].AvgFrameRate); ok && fps > 0 {
		return fps, nil
	}
	if fps, ok := parseRational(meta.Streams[0].RFrameRate); ok && fps > 0 {
		return fps, nil
	}
	return 0, nil
}

// parseRational reads an ffprobe rational such as "24000/1001". A plain number
// is accepted too, and "N/A", empty, a zero denominator and non-finite values
// are unknown rather than a rate.
func parseRational(raw string) (float64, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.EqualFold(raw, "N/A") {
		return 0, false
	}
	num, den, ok := strings.Cut(raw, "/")
	if !ok {
		return parseFFprobeFloat(raw)
	}
	n, err := strconv.ParseFloat(strings.TrimSpace(num), 64)
	if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
		return 0, false
	}
	d, err := strconv.ParseFloat(strings.TrimSpace(den), 64)
	if err != nil || d == 0 || math.IsNaN(d) || math.IsInf(d, 0) {
		return 0, false
	}
	return n / d, true
}

// probe runs one ffprobe invocation under the mux hang guard. A non-zero exit
// is an error with the output tail; unlike mkvmerge there is no warning exit
// worth accepting.
func (m *Muxer) probe(ctx context.Context, bin string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, m.timeout)
	defer cancel()
	out, err := m.run(ctx, bin, args...)
	if err != nil {
		if ctx.Err() != nil {
			return out, fmt.Errorf("timed out after %s", m.timeout)
		}
		return out, fmt.Errorf("%v: %s", err, tail(out))
	}
	return out, nil
}

// containerDurationMS returns ffprobe's format.duration in milliseconds. 0
// means the container states no duration, which is a first-class answer: the
// growth comparison has no operand and is skipped.
func (m *Muxer) containerDurationMS(ctx context.Context, bin, path string) (int64, error) {
	out, err := m.probe(ctx, bin, "-v", "error",
		"-show_entries", "format=duration", "-of", "json", path)
	if err != nil {
		return 0, err
	}
	var doc struct {
		Format struct {
			Duration string `json:"duration"`
		} `json:"format"`
	}
	if err := json.Unmarshal(out, &doc); err != nil {
		return 0, fmt.Errorf("decode ffprobe output: %v", err)
	}
	ms, _ := parseSeconds(doc.Format.Duration)
	return ms, nil
}

// checkContainerGrowth enforces the invariant that a publish never grows the
// container it replaces (ADR-0027). It is called for replace mode only:
// separate mode publishes beside the target and replaces nothing, so there is
// no invariant to enforce (ADR-0011). It compares container durations, because
// growth is a property of the container rather than of the picture, and fails
// with [ErrOverlong] when after is more than containerGrowthToleranceMS longer
// than before. A container that states no duration on either side leaves the
// comparison without an operand and skips it.
func (m *Muxer) checkContainerGrowth(ctx context.Context, bin, workCopy, temp string) error {
	before, err := m.containerDurationMS(ctx, bin, workCopy)
	if err != nil {
		return fmt.Errorf("%w: duration probe of %s: %v", ErrPublish, filepath.Base(workCopy), err)
	}
	after, err := m.containerDurationMS(ctx, bin, temp)
	if err != nil {
		return fmt.Errorf("%w: duration probe of %s: %v", ErrPublish, filepath.Base(temp), err)
	}
	if before == 0 || after == 0 {
		return nil
	}
	if growth := after - before; growth > containerGrowthToleranceMS {
		return fmt.Errorf("%w: %s is %d ms long, the replaced container %d ms (+%d ms, tolerance %d ms)",
			ErrOverlong, filepath.Base(temp), after, before, growth, containerGrowthToleranceMS)
	}
	return nil
}

// parseSeconds converts an ffprobe seconds field to milliseconds. "N/A",
// absent and unparseable values are unknown (false), never 0: a malformed
// value must not pass for a stated duration.
func parseSeconds(raw string) (int64, bool) {
	v, ok := parseFFprobeFloat(raw)
	if !ok || v <= 0 {
		return 0, false
	}
	return int64(math.Round(v * 1000)), true
}

// parseFFprobeFloat reads one ffprobe numeric field. "N/A", empty and
// unparseable values are unknown; NaN and infinities are rejected so they never
// become a duration.
func parseFFprobeFloat(raw string) (float64, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.EqualFold(raw, "N/A") {
		return 0, false
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	return v, true
}

// packetSpanMS returns the video packet timeline's span in milliseconds:
// max(pts + duration) - min(pts). Each csv line is "pts_time,duration_time"; a
// packet that states no duration borrows the previous packet's, and an
// unparseable or N/A line is skipped rather than counted as zero. No frame is
// decoded. false means there was no usable packet.
func packetSpanMS(out []byte) (int64, bool) {
	var (
		have           bool
		minPts, maxEnd float64
		prevDuration   float64
	)
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Split(strings.TrimSpace(line), ",")
		if len(fields) == 0 {
			continue
		}
		pts, ok := parseFFprobeFloat(fields[0])
		if !ok {
			continue
		}
		duration := prevDuration
		if len(fields) > 1 {
			if stated, ok := parseFFprobeFloat(fields[1]); ok && stated >= 0 {
				duration = stated
			}
		}
		end := pts + duration
		if !have {
			minPts, maxEnd, have = pts, end, true
		} else {
			if pts < minPts {
				minPts = pts
			}
			if end > maxEnd {
				maxEnd = end
			}
		}
		prevDuration = duration
	}
	if !have {
		return 0, false
	}
	span := maxEnd - minPts
	if span <= 0 {
		return 0, false
	}
	return int64(math.Round(span * 1000)), true
}

// muxLanguage is the track language handed to mkvmerge as
// `--language 0:<code>`.
//
// [probe.ISO639_2B] resolves a table-only vocabulary, so a legacy stored code
// the table does not know ("zz") becomes "und" rather than reaching mkvmerge,
// which rejects it: exit 2, "'zz' is not a valid ISO 639-2 language code".
// Reaching the argument list meant the job died after the work copy and
// published nothing. A language [probe.ISO639_2B] cannot resolve to an ISO
// 639-2 code is therefore written as "und", Matroska's own "undetermined"
// value: an unlabelled track in a published file beats a failed job. A guessed
// language is never substituted — the caller logs the unresolvable code instead.
func muxLanguage(lang string) string {
	if probe.ISO639_2B(lang) == "und" {
		return "und"
	}
	return lang
}

// DefaultTrackTitle is the Matroska track name for an empty [Job.TrackTitle]:
// the language's own name, "Polish" or "French", so a player shows a name the
// operator recognises instead of a bare code.
//
// A language the table cannot resolve ("zz", "und", "") keeps the historical
// dub marker fallback ("ZZ DUB"), because --track-name must never be empty.
func DefaultTrackTitle(iso2 string) string {
	if name := probe.LanguageName(iso2); name != "" {
		return name
	}
	return strings.ToUpper(iso2) + " DUB"
}

func yesNo(v bool) string {
	if v {
		return "yes"
	}
	return "no"
}

// copyFile copies src to dst, creating dst with perm. The source is opened
// read-only, which is the only access Mux ever makes to a target or vault file.
func copyFile(src, dst string, perm os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// syncFile flushes the muxed temp before it is renamed into place.
func syncFile(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// invoke runs mkvmerge under the hang guard. Exit code 1 is a warning exit
// with a valid output file, so it is accepted (mirroring internal/gate).
func (m *Muxer) invoke(ctx context.Context, bin string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, m.timeout)
	defer cancel()
	out, err := m.run(ctx, bin, args...)
	if err == nil {
		return out, nil
	}
	if ctx.Err() != nil {
		return out, fmt.Errorf("%w: timed out after %s", ErrTool, m.timeout)
	}
	return out, fmt.Errorf("%w: %v: %s", ErrTool, err, tail(out))
}

func execRun(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	out, err := cmd.CombinedOutput()
	if err == nil {
		return out, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 && len(bytes.TrimSpace(out)) > 0 {
		return out, nil
	}
	return out, err
}

func tail(out []byte) string {
	msg := strings.TrimSpace(string(out))
	if len(msg) > 500 {
		msg = msg[len(msg)-500:]
	}
	return msg
}
