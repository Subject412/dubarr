package extract

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Subject412/dubarr/backend/internal/mkvident"
	"github.com/Subject412/dubarr/backend/internal/probe"
	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
	"github.com/Subject412/dubarr/backend/internal/transcode"
)

// DefaultInterval is the idle poll cadence between extraction passes. The
// worker also drains every ready row back-to-back before sleeping.
const DefaultInterval = 2 * time.Second

// DurationTolerance is how far the extracted track's duration may differ from
// the donor's before validation rejects it. Lossless extraction of one stream
// can trim container padding by a frame or two; anything larger means the
// wrong stream or a damaged donor.
const DurationTolerance = 2 * time.Second

// ErrNoStagingRoot reports that WORK_DIR could not be resolved (no setting and
// no DATA_DIR to fall back on).
var ErrNoStagingRoot = errors.New("extract: work directory is not configured")

// ErrReferenceEncoder reports that vault.options.compress_references asked for a
// reference-only track to be encoded, but the libopus encoder is unavailable.
// The row fails before extraction rather than silently archiving lossless.
var ErrReferenceEncoder = errors.New("extract: vault.options.compress_references needs the libopus encoder")

// extractTranscoder is the narrow transcode surface reference compression
// needs. *transcode.Transcoder satisfies it.
type extractTranscoder interface {
	EncoderAvailable(ctx context.Context, encoder string) (bool, string)
	Transcode(ctx context.Context, req transcode.Request) (transcode.Result, error)
}

// JobStore is the import_queue surface the worker needs. *store.Store
// satisfies it.
type JobStore interface {
	NextImportExtraction(ctx context.Context) (store.ImportExtractionJob, bool, error)
	ClaimImportExtraction(ctx context.Context, id int64) (bool, error)
	SetImportStage(ctx context.Context, id int64, stage store.ImportStage) error
	MarkImportCompleted(ctx context.Context, id int64) error
	MarkImportFailed(ctx context.Context, id int64, errorMessage string) error
}

// SettingsReader reads the storage/language sections. *settings.Store
// satisfies it.
type SettingsReader interface {
	Get(ctx context.Context, key string) (json.RawMessage, bool, error)
}

// StagedTrack is one validated extraction output handed to the vault hook.
// StreamIndex is the donor container index the approval recorded, so the hook
// can map it to the selection entry. Language is the donor track's language
// token (ISO 639-1 when known), and Codec/Channels describe the staged file that
// was just re-probed.
type StagedTrack struct {
	StreamIndex int
	Path        string
	Language    string
	Variant     string
	// Role is the role the approval recorded (ADR-0031), normalised by
	// extraction: "archival" keeps the byte copy, "reference" is timing-only.
	Role store.TrackRole
	// SourceCodec and SourceChannelCount describe the lossless staged track a
	// reference-only track was encoded from. They stay zero for a byte-copied
	// archival track and for a reference kept lossless because compression was
	// off.
	SourceCodec        string
	SourceChannelCount int
	// SourceFPS is the donor video's frame rate, the same value on every track
	// of one donor (0 = unknown). ADR-0032's cross-check compares the measured
	// tempo against target_fps / source_fps; it is donor-level metadata, not a
	// property of the staged audio.
	SourceFPS    float64
	Codec        string
	Channels     string
	ChannelCount int
	BitrateBPS   int
	SampleRate   int
	// Duration is the measured packet span when available, else the probe
	// estimate.
	Duration time.Duration
}

// VaultHook archives a successful extraction. It is called after every staged
// track validated, with the queue job and its staging outputs; the worker then
// marks the row completed when it returns nil. A non-nil error fails the row
// with the hook's reason and wipes the staging directory. The hook owns the
// staged files: on success it must remove them (the vault writer does).
type VaultHook func(ctx context.Context, job store.ImportExtractionJob, tracks []StagedTrack) error

// Dependencies configures a Worker.
type Dependencies struct {
	// Store persists queue transitions. Required.
	Store JobStore
	// Settings supplies storage.paths, languages.policy and vault.options.
	// Optional: without it, WORK_DIR falls back to DATA_DIR/temp, the default
	// policy is used, and reference compression reads as off.
	Settings SettingsReader
	// DataDir is the fallback base for WORK_DIR when storage.paths.work_dir is
	// unset.
	DataDir string
	// Prober inspects donor and extracted files. Nil builds a default Prober.
	Prober *probe.Prober
	// MKVMergePath / MKVExtractPath pin the mkvtoolnix binaries; empty resolves
	// them on PATH per run.
	MKVMergePath   string
	MKVExtractPath string
	// FFmpegPath pins the ffmpeg binary used to copy tracks out of non-Matroska
	// donors; empty resolves it on PATH per run.
	FFmpegPath string
	// Interval is the idle cadence; 0 selects DefaultInterval, negative is an
	// error.
	Interval time.Duration
	// VaultHook archives a successful extraction (M3-4). Optional: nil leaves
	// the validated output staged under WORK_DIR for a later consumer.
	VaultHook VaultHook
	// Transcoder encodes reference-only tracks when
	// vault.options.compress_references is on. Nil builds a default Transcoder.
	Transcoder extractTranscoder
	// Logf receives worker diagnostics at info: job claimed, job finished.
	// Nil uses the standard logger.
	Logf func(format string, args ...any)
	// Debugf receives per-item detail (one line per probe). Nil discards; it
	// must never carry a decision, only the evidence behind one.
	Debugf func(format string, args ...any)
}

// Worker consumes extracting rows serially. Lifecycle mirrors the watch
// scanner: Start launches one loop, Stop waits for it.
type Worker struct {
	store      JobStore
	settings   SettingsReader
	dataDir    string
	prober     *probe.Prober
	mkvmerge   string
	mkvextract string
	ffmpeg     string
	interval   time.Duration
	vaultHook  VaultHook
	transcoder extractTranscoder
	logf       func(string, ...any)
	debugf     func(string, ...any)

	// run executes mkvtoolnix commands; overridable for unit tests.
	run func(ctx context.Context, name string, args ...string) ([]byte, error)
	// identify runs mkvmerge -J with stdout and stderr separated; overridable
	// for unit tests. It shares its retry boundary through internal/mkvident.
	identify mkvident.Exec

	mu      sync.Mutex
	started bool
	stopped bool
	cancel  context.CancelFunc
	wg      sync.WaitGroup
}

// New validates deps and builds a Worker. Binaries are resolved lazily per
// job, so a missing mkvtoolnix degrades to per-row failures instead of
// preventing startup.
func New(deps Dependencies) (*Worker, error) {
	if deps.Store == nil {
		return nil, errors.New("extract: job store is required")
	}
	if deps.Interval < 0 {
		return nil, fmt.Errorf("extract: interval must not be negative, got %v", deps.Interval)
	}
	interval := deps.Interval
	if interval == 0 {
		interval = DefaultInterval
	}
	prober := deps.Prober
	if prober == nil {
		prober = probe.New(probe.Dependencies{})
	}
	logf := deps.Logf
	if logf == nil {
		logf = log.Printf
	}
	debugf := deps.Debugf
	if debugf == nil {
		debugf = func(string, ...any) {}
	}
	transcoder := deps.Transcoder
	if transcoder == nil {
		transcoder = transcode.New(transcode.Dependencies{})
	}
	return &Worker{
		store:      deps.Store,
		settings:   deps.Settings,
		dataDir:    deps.DataDir,
		prober:     prober,
		mkvmerge:   deps.MKVMergePath,
		mkvextract: deps.MKVExtractPath,
		ffmpeg:     deps.FFmpegPath,
		interval:   interval,
		vaultHook:  deps.VaultHook,
		transcoder: transcoder,
		logf:       logf,
		debugf:     debugf,
		run:        execRun,
		identify:   mkvident.Command,
	}, nil
}

func execRun(ctx context.Context, name string, args ...string) ([]byte, error) {
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	return out, err
}

// Start reaps staging directories left from before boot, then launches the
// serialized processing loop. Start is idempotent and a no-op after Stop.
func (w *Worker) Start(ctx context.Context) {
	w.mu.Lock()
	if w.started || w.stopped {
		w.mu.Unlock()
		return
	}
	w.started = true
	ctx, cancel := context.WithCancel(ctx)
	w.cancel = cancel
	w.mu.Unlock()

	// Reap synchronously: any staging directory older than this boot belongs to
	// a crashed/aborted run and must not be mistaken for current work.
	if root, err := w.stagingRoot(ctx); err != nil {
		w.logf("extract: startup reap skipped: %v", err)
	} else if err := reapStale(root, time.Now()); err != nil {
		w.logf("extract: startup reap: %v", err)
	}

	w.mu.Lock()
	w.wg.Add(1)
	w.mu.Unlock()

	go func() {
		defer w.wg.Done()
		w.runLoop(ctx)
	}()
}

// Stop cancels the loop and waits for the in-flight job to wind down. Stop is
// permanent; Start afterwards is a no-op.
func (w *Worker) Stop() {
	w.mu.Lock()
	w.stopped = true
	cancel := w.cancel
	w.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	w.wg.Wait()
}

// Interval reports the effective idle cadence.
func (w *Worker) Interval() time.Duration { return w.interval }

func (w *Worker) runLoop(ctx context.Context) {
	// Drain once immediately so an approval before Start is not delayed.
	w.drain(ctx)

	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.drain(ctx)
		}
	}
}

// drain processes every currently ready row, one at a time, until the queue is
// empty or the context is cancelled. A row failure is recorded on the row and
// never stops the loop.
func (w *Worker) drain(ctx context.Context) {
	for {
		if ctx.Err() != nil {
			return
		}
		processed, err := w.ProcessOnce(ctx)
		if err != nil {
			w.logf("extract: pass: %v", err)
			return
		}
		if !processed {
			return
		}
	}
}

// ProcessOnce claims and processes at most one extracting row. processed is
// false when there was nothing (claimable) to do. A job-level failure is
// recorded on the row and reported as processed with a nil error; only store
// failures are returned.
func (w *Worker) ProcessOnce(ctx context.Context) (processed bool, err error) {
	job, ok, err := w.store.NextImportExtraction(ctx)
	if err != nil {
		return false, err
	}
	if !ok {
		return false, nil
	}
	claimed, err := w.store.ClaimImportExtraction(ctx, job.ID)
	if err != nil {
		return false, err
	}
	if !claimed {
		// Another actor finished the row between the read and the claim.
		return true, nil
	}
	w.logf("extract: job %d claimed: donor %s", job.ID, job.SourceFilePath)

	// A panic in extraction must not kill the loop; record it as a failure.
	func() {
		defer func() {
			if r := recover(); r != nil {
				err = fmt.Errorf("extract: job %d panic: %v", job.ID, r)
			}
		}()
		err = w.processJob(ctx, job)
	}()

	outcome := string(store.ImportCompleted)
	if err != nil {
		outcome = string(store.ImportFailed)
		w.logf("extract: job %d failed: %v", job.ID, err)
	}
	var ferr error
	if err != nil {
		ferr = w.store.MarkImportFailed(ctx, job.ID, errorSummary(err))
	} else {
		ferr = w.store.MarkImportCompleted(ctx, job.ID)
	}
	if ferr != nil {
		w.logf("extract: job %d: record %s: %v", job.ID, outcome, ferr)
		return true, ferr
	}
	w.logf("extract: job %d finished: %s", job.ID, outcome)
	return true, nil
}

// setImportStage reports extraction progress without ever failing the job: the
// stage is a display hint, so a write that misses (the row already finished, or
// the store refused it) is logged and the extraction continues.
func (w *Worker) setImportStage(ctx context.Context, id int64, stage store.ImportStage) {
	if w.store == nil {
		return
	}
	if err := w.store.SetImportStage(ctx, id, stage); err != nil {
		w.logf("extract: job %d: record stage %s: %v", id, stage, err)
	}
}

// errorSummary trims an error to a single storable line.
func errorSummary(err error) string {
	msg := strings.Join(strings.Fields(err.Error()), " ")
	const limit = 1000
	if len(msg) > limit {
		msg = msg[:limit]
	}
	return msg
}

// stagingRoot resolves {WORK_DIR}/extract, creating it when needed.
func (w *Worker) stagingRoot(ctx context.Context) (string, error) {
	workDir, err := w.workDir(ctx)
	if err != nil {
		return "", err
	}
	root := filepath.Join(workDir, "extract")
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", fmt.Errorf("extract: create staging root %s: %w", root, err)
	}
	return root, nil
}

// workDir reads storage.paths.work_dir, falling back to DATA_DIR/temp — the
// same path the seeded default names, so a degraded read cannot make the worker
// stage into a folder boot never created.
func (w *Worker) workDir(ctx context.Context) (string, error) {
	if w.settings != nil {
		raw, ok, err := w.settings.Get(ctx, settings.KeyStoragePaths)
		if err == nil && ok {
			var paths settings.StoragePaths
			if json.Unmarshal(raw, &paths) == nil && strings.TrimSpace(paths.WorkDir) != "" {
				return paths.WorkDir, nil
			}
		}
	}
	if strings.TrimSpace(w.dataDir) != "" {
		return filepath.Join(w.dataDir, "temp"), nil
	}
	return "", ErrNoStagingRoot
}

// reapStale removes every entry under stagingRoot whose modification time is
// before boot. Entries are removed wholesale; failures are collected so one
// locked directory does not block the rest.
func reapStale(stagingRoot string, boot time.Time) error {
	entries, err := os.ReadDir(stagingRoot)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("extract: read staging root: %w", err)
	}
	var errs []error
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !info.ModTime().Before(boot) {
			continue
		}
		path := filepath.Join(stagingRoot, entry.Name())
		if err := os.RemoveAll(path); err != nil {
			errs = append(errs, fmt.Errorf("remove %s: %w", path, err))
		}
	}
	return errors.Join(errs...)
}
