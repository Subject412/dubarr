// Package preview generates the disposable media samples a sync bench plays
// (ADR-0030). It is presentation support, not analysis: the library file is
// opened read-only, the vault is never written, and every output lives under
// the preview cache.
//
// A Preview Sample is a six-minute window of the target chosen by an audio
// activity score, encoded as 360p H.264 video-only, plus one AAC track for
// every target audio stream and one for every Vault Set member. Donor samples
// carry a 190 s lead — the engine's existing search range — so a bench can
// shift the donor without running off the sample.
//
// Preview state is not a lifecycle status and is not persisted: it is derived
// from the cache, per scene. preview-<scene>.json means ready, a live lock that
// names the scene means generating, scene<N>/error.txt (error.txt for scene 0)
// means failed, and no trace means none. The job-level state is scene 0's, so a
// later scene can encode without hiding the default sample. Deletion is always
// safe; everything here is disposable.
package preview

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Subject412/dubarr/backend/internal/analyze"
	"github.com/Subject412/dubarr/backend/internal/probe"
	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
	"github.com/Subject412/dubarr/backend/internal/vault"
)

const (
	// SchemaVersion is the manifest shape the bench understands.
	SchemaVersion = 1
	// WindowSec is the target window length. A shorter film is its own window.
	WindowSec = 360
	// DonorMarginSec is the lead and tail a donor sample carries beyond the
	// target window, matching the analysis search range.
	DonorMarginSec = 190
	// ActivitySampleRate is the mono rate the activity score is measured at.
	ActivitySampleRate = 8000
	// previewAudioBitrate is the total bitrate of a preview audio track. It is
	// stereo, so one number keeps the target and donor builders in step.
	previewAudioBitrate = "192k"
	// DefaultTimeout bounds one ffmpeg invocation.
	DefaultTimeout = 10 * time.Minute
)

const (
	lockFile  = "lock"
	errorFile = "error.txt"
	videoName = "video.mp4"
)

// PreviewState is the cache-derived preview state. It is never stored in
// SQLite: deleting the cache is the reset.
type PreviewState string

const (
	StateNone       PreviewState = "none"
	StateGenerating PreviewState = "generating"
	StateReady      PreviewState = "ready"
	StateFailed     PreviewState = "failed"
)

var (
	// ErrNoCacheDir reports a missing preview cache root.
	ErrNoCacheDir = errors.New("preview: cache directory is required")
	// ErrNoStore reports a missing read-only store.
	ErrNoStore = errors.New("preview: store is required")
	// ErrJobNotFound reports a job row that is absent.
	ErrJobNotFound = errors.New("preview: job not found")
	// ErrNotReviewable reports a job that is not in needs_review. Generating
	// samples for any other state would outlive the surface that uses them.
	ErrNotReviewable = errors.New("preview: job is not in needs_review")
	// ErrSceneNotFound reports a scene index outside the ranked candidate list
	// the published manifest carries.
	ErrSceneNotFound = errors.New("preview: scene is not in the preview")
	// ErrNoAudio reports a target with no audio stream to sample or score.
	ErrNoAudio = errors.New("preview: target has no audio streams")
	// ErrNoVaultSet reports a target track whose set is absent, legacy or not
	// active: there is no reference group to preview.
	ErrNoVaultSet = errors.New("preview: target track has no active vault set")
)

// Store is the read-only slice of the store the manager needs: the job, its
// target track and active set, the set's siblings, and the library row that
// names the target file and its original language.
type Store interface {
	SyncJobByID(ctx context.Context, id int64) (store.SyncJobRecord, bool, error)
	VaultTrackByID(ctx context.Context, id int64) (store.VaultTrackRecord, bool, error)
	VaultSetByID(ctx context.Context, id int64) (store.VaultSetRecord, bool, error)
	SiblingVaultTracks(ctx context.Context, setID, excludeID int64) ([]store.VaultTrackRecord, error)
	LibraryCacheJobTargetByID(ctx context.Context, id int64) (store.LibraryCacheJobTarget, bool, error)
}

// Settings supplies storage.paths (the vault directory a relative track path
// is resolved against). A nil reader refuses every relative path.
type Settings interface {
	Get(ctx context.Context, key string) (json.RawMessage, bool, error)
}

// Dependencies configure a Manager.
type Dependencies struct {
	// CacheDir is the preview cache root (DATA_DIR/preview). Required.
	CacheDir string
	// Store is the read-only job/vault/library reader. Required.
	Store Store
	// Settings reads storage.paths.vault_dir. Optional: without it a relative
	// track path cannot be resolved, and that donor is recorded as an error.
	Settings Settings
	// Probe returns the target's audio streams and duration. Nil uses an
	// ffprobe-backed prober built from FFprobePath.
	Probe func(ctx context.Context, path string) (probe.MediaInfo, error)
	// FFmpegPath/FFprobePath pin the binaries; empty resolves them on PATH.
	FFmpegPath  string
	FFprobePath string
	// Run executes one ffmpeg encode and returns combined output. Tests
	// replace it to record argv and write dummy files. Nil uses
	// exec.CommandContext.
	Run func(ctx context.Context, name string, args ...string) ([]byte, error)
	// Stream starts a decode and returns its stdout, so the activity scan
	// reads s16le from the process instead of a WAV on disk. Nil uses
	// exec.CommandContext with StdoutPipe.
	Stream func(ctx context.Context, name string, args ...string) (io.ReadCloser, error)
	// Logger receives generation failures. Optional.
	Logger *slog.Logger
	// Timeout bounds one ffmpeg invocation; 0 selects DefaultTimeout.
	Timeout time.Duration
	// MaxTotalBytes caps the whole cache; Sweep evicts the oldest job dirs
	// first. 0 selects DefaultMaxTotalBytes.
	MaxTotalBytes int64
	// ManifestMaxAge is how old a manifest may be before Sweep removes its
	// job dir. 0 selects DefaultManifestMaxAge.
	ManifestMaxAge time.Duration
	// TmpMaxAge is how old a *.tmp must be before Sweep removes it. 0 selects
	// DefaultTmpMaxAge.
	TmpMaxAge time.Duration
	// LockMaxAge is how old a generation lock may be before it is treated as
	// a crash leftover. 0 selects DefaultLockMaxAge.
	LockMaxAge time.Duration
}

// Manager generates and describes preview samples. One generation runs at a
// time on Run's goroutine; Ensure only queues work.
type Manager struct {
	cacheDir string
	store    Store
	settings Settings
	probe    func(ctx context.Context, path string) (probe.MediaInfo, error)
	ffmpeg   string
	run      func(ctx context.Context, name string, args ...string) ([]byte, error)
	stream   func(ctx context.Context, name string, args ...string) (io.ReadCloser, error)
	logger   *slog.Logger
	timeout  time.Duration

	// Sweep limits; New applies the package defaults when unset.
	maxTotalBytes  int64
	maxManifestAge time.Duration
	tmpMaxAge      time.Duration
	lockMaxAge     time.Duration

	// jobLocks serialises one job's directory between Generate and Sweep, so
	// a generation is never removed mid-encode. Entries are reference-counted
	// and dropped when unused; jobLocks and each refs count are guarded by mu.
	jobLocks map[int64]*jobLock

	// genMu serialises Generate, so the sync test path and Run cannot both
	// write the same directory.
	genMu sync.Mutex

	mu      sync.Mutex
	pending map[queueKey]struct{}
	order   []queueKey
	wake    chan struct{}
}

// New builds a Manager. It never resolves a binary: a host without ffmpeg
// fails the affected generation, not startup.
func New(deps Dependencies) (*Manager, error) {
	if strings.TrimSpace(deps.CacheDir) == "" {
		return nil, ErrNoCacheDir
	}
	if deps.Store == nil {
		return nil, ErrNoStore
	}
	m := &Manager{
		cacheDir: filepath.Clean(deps.CacheDir),
		store:    deps.Store,
		settings: deps.Settings,
		probe:    deps.Probe,
		ffmpeg:   deps.FFmpegPath,
		run:      deps.Run,
		stream:   deps.Stream,
		logger:   deps.Logger,
		timeout:  deps.Timeout,
		pending:  make(map[queueKey]struct{}),
		wake:     make(chan struct{}, 1),

		maxTotalBytes:  deps.MaxTotalBytes,
		maxManifestAge: deps.ManifestMaxAge,
		tmpMaxAge:      deps.TmpMaxAge,
		lockMaxAge:     deps.LockMaxAge,
		jobLocks:       make(map[int64]*jobLock),
	}
	if m.ffmpeg == "" {
		m.ffmpeg = "ffmpeg"
	}
	if m.probe == nil {
		prober := probe.New(probe.Dependencies{FFprobePath: deps.FFprobePath})
		m.probe = func(ctx context.Context, path string) (probe.MediaInfo, error) {
			info, err := prober.Probe(ctx, path)
			if err != nil {
				return probe.MediaInfo{}, err
			}
			return *info, nil
		}
	}
	if m.run == nil {
		m.run = execRun
	}
	if m.stream == nil {
		m.stream = execStream
	}
	if m.timeout <= 0 {
		m.timeout = DefaultTimeout
	}
	if m.maxTotalBytes <= 0 {
		m.maxTotalBytes = DefaultMaxTotalBytes
	}
	if m.maxManifestAge <= 0 {
		m.maxManifestAge = DefaultManifestMaxAge
	}
	if m.tmpMaxAge <= 0 {
		m.tmpMaxAge = DefaultTmpMaxAge
	}
	if m.lockMaxAge <= 0 {
		m.lockMaxAge = DefaultLockMaxAge
	}
	return m, nil
}

// Video is the manifest's one video file.
type Video struct {
	URL string `json:"url"`
}

// TargetTrack is one target audio stream over the window. Its offset is always
// 0: target tracks are the reference the donor is moved against.
type TargetTrack struct {
	StreamIndex int    `json:"stream_index"`
	Language    string `json:"language"`
	URL         string `json:"url"`
	OffsetMS    int64  `json:"offset_ms"`
}

// DonorTrack is one Vault Set member over the window plus its lead.
type DonorTrack struct {
	TrackID  int64  `json:"track_id"`
	Language string `json:"language"`
	URL      string `json:"url"`
	// LenMS is the sample's own extent when it is known. It is shorter than
	// the manifest's donor_len_ms when the donor file ends before the requested
	// extent, and omitted (0) when the row's duration is unknown: an extent
	// that was never measured must not become a clamp.
	LenMS int64 `json:"len_ms,omitempty"`
}

// Checkpoint is one analysis checkpoint projected onto the film timeline, for
// the P4 markers.
type Checkpoint struct {
	PositionPct int     `json:"position_pct"`
	FilmTimeMS  int64   `json:"film_time_ms"`
	OffsetMS    int64   `json:"offset_ms"`
	Quality     float64 `json:"quality"`
}

// Manifest is preview-<scene>.json: everything the bench needs to play the
// sample without knowing how it was made.
type Manifest struct {
	SchemaVersion int   `json:"schema_version"`
	JobID         int64 `json:"job_id"`
	Scene         int   `json:"scene"`
	// WindowStartMS is the film position of the first sample frame.
	WindowStartMS int64 `json:"window_start_ms"`
	WindowLenMS   int64 `json:"window_len_ms"`
	// FilmDurationMS is the target's own duration, not the sample's.
	FilmDurationMS int64 `json:"film_duration_ms"`
	// LowActivity marks a film with no usable activity: the midpoint is
	// previewed and the bench may say so.
	LowActivity bool `json:"low_activity,omitempty"`
	// Scenes is the ranked candidate list; scene 0 is the one generated.
	Scenes []Scene `json:"scenes"`
	Video  Video   `json:"video"`
	// TargetTracks are every target audio stream, fixed at offset 0.
	TargetTracks []TargetTrack `json:"target_tracks"`
	// DonorTracks are the set members whose sample could be generated.
	DonorTracks []DonorTrack `json:"donor_tracks"`
	// DonorLeadMS is how far before the window a donor sample starts. Near the
	// film start it is smaller than the configured margin.
	DonorLeadMS int64 `json:"donor_lead_ms"`
	// DonorLenMS is the requested sample extent (window + both margins). A
	// donor that ends early reports its actual extent in its own len_ms; a
	// len_ms of 0 means the donor's duration is unknown, not that the sample
	// is empty.
	DonorLenMS int64 `json:"donor_len_ms"`
	// EngineOffsetMS is the report's best offset, the bench's initial shift.
	EngineOffsetMS int64        `json:"engine_offset_ms"`
	Checkpoints    []Checkpoint `json:"checkpoints"`
	// Errors lists set members that could not be sampled. The rest of the
	// preview is still usable.
	Errors []string `json:"errors,omitempty"`
}

// queueKey is one queued generation: a job and the scene of its preview. Scene
// 0 is the activity pick; every other scene is one of the manifest's candidates.
type queueKey struct {
	jobID int64
	scene int
}

// Generate produces scene 0 synchronously. It is idempotent: a ready job is a
// no-op. A failure leaves error.txt (and no manifest) and returns the error;
// a job that is not in needs_review gets no directory at all.
func (m *Manager) Generate(ctx context.Context, jobID int64) error {
	return m.generate(ctx, jobID, 0)
}

// GenerateScene produces one candidate window synchronously. Scene 0 is the
// activity pick; any larger index is the published manifest's scenes[index],
// re-encoded under scene<index>/ from its own start with the same video, audio
// and donor-lead rules. Per-donor extents, the report's checkpoints and donor
// errors are preserved. It is idempotent per (job, scene).
func (m *Manager) GenerateScene(ctx context.Context, jobID int64, scene int) error {
	return m.generate(ctx, jobID, scene)
}

func (m *Manager) generate(ctx context.Context, jobID int64, scene int) error {
	if jobID <= 0 {
		return fmt.Errorf("%w: %d", ErrJobNotFound, jobID)
	}
	if scene < 0 {
		return fmt.Errorf("%w: job %d scene %d", ErrSceneNotFound, jobID, scene)
	}
	if m.sceneReady(jobID, scene) {
		return nil
	}
	m.genMu.Lock()
	defer m.genMu.Unlock()
	if m.sceneReady(jobID, scene) {
		return nil
	}

	unlock := m.lockJob(jobID)
	defer unlock()

	rec, ok, err := m.store.SyncJobByID(ctx, jobID)
	if err != nil {
		return fmt.Errorf("preview: read job %d: %w", jobID, err)
	}
	if !ok {
		return fmt.Errorf("%w: %d", ErrJobNotFound, jobID)
	}
	if rec.Status != store.SyncJobNeedsReview {
		return fmt.Errorf("%w: job %d is %s", ErrNotReviewable, jobID, rec.Status)
	}
	if scene > 0 {
		// The ranking is published by scene 0. Reusing it means the window a
		// bench selected is exactly the one generated, at no extra decode.
		if first, err := m.Manifest(jobID, 0); err == nil && scene >= len(first.Scenes) {
			return fmt.Errorf("%w: job %d scene %d of %d", ErrSceneNotFound, jobID, scene, len(first.Scenes))
		}
	}

	dir := m.jobDir(jobID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("preview: create cache directory: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, lockFile), []byte(lockPayload(scene)), 0o600); err != nil {
		return fmt.Errorf("preview: write lock: %w", err)
	}
	defer func() { _ = os.Remove(filepath.Join(dir, lockFile)) }()

	mf, err := m.build(ctx, rec, scene)
	if err == nil {
		// The job may have left review while the sample encoded. Its preview
		// would be orphaned immediately, so it is not published.
		if current, ok, readErr := m.store.SyncJobByID(ctx, jobID); readErr != nil {
			err = fmt.Errorf("preview: re-read job %d: %w", jobID, readErr)
		} else if !ok || current.Status != store.SyncJobNeedsReview {
			_ = os.RemoveAll(dir)
			return fmt.Errorf("%w: job %d left review during generation", ErrNotReviewable, jobID)
		}
	}
	if err == nil {
		err = writeManifest(dir, mf)
	}
	if err != nil {
		_ = os.Remove(filepath.Join(dir, m.manifestName(scene)))
		// The failure belongs to this scene. Scene 0's sentence is the job's
		// own error.txt; a later scene records scene<N>/error.txt, so a retry
		// or a success of another scene cannot clear it.
		errorPath := m.errorPath(jobID, scene)
		if scene > 0 {
			_ = os.MkdirAll(filepath.Dir(errorPath), 0o700)
		}
		if writeErr := os.WriteFile(errorPath, []byte(err.Error()+"\n"), 0o600); writeErr != nil {
			m.logf("preview: job %d scene %d: write error: %v", jobID, scene, writeErr)
		}
		return err
	}
	_ = os.Remove(m.errorPath(jobID, scene))
	return nil
}

// lockPayload is what a generation writes to lockFile: the pid and the scene it
// is encoding, so a reader can attribute a live lock to a scene.
func lockPayload(scene int) string {
	return strconv.Itoa(os.Getpid()) + ":" + strconv.Itoa(scene)
}

// Ensure queues one asynchronous generation of scene 0. It is idempotent and
// never blocks: a ready job, a job already queued, and a job already being
// generated are all skipped. Run drains the queue.
func (m *Manager) Ensure(ctx context.Context, jobID int64) {
	m.EnsureScene(ctx, jobID, 0)
}

// EnsureScene queues one asynchronous generation of a scene on the same single
// worker as Ensure. It is idempotent per (job, scene): a scene already
// published, already queued, or still being generated is skipped, so the live
// generation holds the scene's work to one pass.
func (m *Manager) EnsureScene(ctx context.Context, jobID int64, scene int) {
	if jobID <= 0 || scene < 0 || ctx.Err() != nil {
		return
	}
	if m.sceneReady(jobID, scene) {
		return
	}
	key := queueKey{jobID: jobID, scene: scene}
	m.mu.Lock()
	if _, ok := m.pending[key]; ok {
		m.mu.Unlock()
		return
	}
	m.pending[key] = struct{}{}
	m.order = append(m.order, key)
	m.mu.Unlock()
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

// Run is the single generation worker. It returns when ctx is done.
func (m *Manager) Run(ctx context.Context) {
	for {
		key, ok := m.next()
		if !ok {
			select {
			case <-ctx.Done():
				return
			case <-m.wake:
				continue
			}
		}
		if ctx.Err() != nil {
			return
		}
		if err := m.generate(ctx, key.jobID, key.scene); err != nil && !errors.Is(err, ErrNotReviewable) {
			m.logf("preview: job %d scene %d: %v", key.jobID, key.scene, err)
		}
		m.mu.Lock()
		delete(m.pending, key)
		m.mu.Unlock()
	}
}

func (m *Manager) next() (queueKey, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.order) == 0 {
		return queueKey{}, false
	}
	key := m.order[0]
	m.order = m.order[1:]
	return key, true
}

// Delete removes a job's cache directory. It is idempotent and also drops every
// queued generation of the job, so a job that left review does not regenerate
// itself.
func (m *Manager) Delete(jobID int64) error {
	if jobID <= 0 {
		return nil
	}
	m.mu.Lock()
	for key := range m.pending {
		if key.jobID == jobID {
			delete(m.pending, key)
		}
	}
	kept := m.order[:0]
	for _, key := range m.order {
		if key.jobID != jobID {
			kept = append(kept, key)
		}
	}
	m.order = kept
	m.mu.Unlock()
	unlock := m.lockJob(jobID)
	defer unlock()
	// The hint that asked for this delete may have waited here for a whole
	// encode, and the job can re-park in review before the lock is released.
	// Its samples are then live again: keep them, mirroring the sweep's owner
	// check. A read error is not proof the preview is orphaned, so keep too.
	rec, ok, err := m.store.SyncJobByID(context.Background(), jobID)
	if err != nil {
		m.logf("preview: delete job %d: %v", jobID, err)
		return nil
	}
	if ok && rec.Status == store.SyncJobNeedsReview {
		return nil
	}
	if err := os.RemoveAll(m.jobDir(jobID)); err != nil {
		return fmt.Errorf("preview: delete job %d: %w", jobID, err)
	}
	return nil
}

// jobLock is one job's directory mutex. refs counts the goroutines holding or
// waiting for it, so the map entry disappears when the job is idle.
type jobLock struct {
	mu   sync.Mutex
	refs int
}

// lockJob returns the release for one job's directory. Generate holds it for
// the whole generation; Sweep and Delete hold it across a removal, so a
// generation that starts after a sweep's scan is never deleted mid-encode.
func (m *Manager) lockJob(jobID int64) func() {
	m.mu.Lock()
	lock, ok := m.jobLocks[jobID]
	if !ok {
		lock = &jobLock{}
		m.jobLocks[jobID] = lock
	}
	lock.refs++
	m.mu.Unlock()

	lock.mu.Lock()
	return func() {
		lock.mu.Unlock()
		m.mu.Lock()
		lock.refs--
		if lock.refs == 0 {
			delete(m.jobLocks, jobID)
		}
		m.mu.Unlock()
	}
}

// liveLock returns the scene a live generation lock names. ok is false when the
// lock is absent or older than the max age: a lock is written once at the start
// of generate, so an old one is a process that died mid-encode.
func (m *Manager) liveLock(dir string, now time.Time) (int, bool) {
	info, err := os.Stat(filepath.Join(dir, lockFile))
	if err != nil {
		return 0, false
	}
	if now.Sub(info.ModTime()) >= m.lockMaxAge {
		return 0, false
	}
	data, err := os.ReadFile(filepath.Join(dir, lockFile))
	if err != nil {
		return 0, false
	}
	return lockScene(data), true
}

// lockLive reports whether dir carries a live generation lock of any scene.
func (m *Manager) lockLive(dir string, now time.Time) bool {
	_, live := m.liveLock(dir, now)
	return live
}

// lockScene reads the scene out of a lock payload. A bare pid — the payload
// written before scenes had their own generations — was always scene 0.
func lockScene(data []byte) int {
	text := strings.TrimSpace(string(data))
	if i := strings.LastIndexByte(text, ':'); i >= 0 {
		if scene, err := strconv.Atoi(text[i+1:]); err == nil && scene >= 0 {
			return scene
		}
	}
	return 0
}

// State is the job-level preview state the queue row polls. It reports scene 0,
// the default bench sample: once preview-0.json exists the job is ready even
// while another scene encodes, because the default sample is still playable.
func (m *Manager) State(jobID int64) PreviewState {
	if jobID <= 0 {
		return StateNone
	}
	if m.sceneReady(jobID, 0) {
		return StateReady
	}
	if _, live := m.liveLock(m.jobDir(jobID), time.Now()); live {
		return StateGenerating
	}
	if fileExists(m.errorPath(jobID, 0)) {
		return StateFailed
	}
	return StateNone
}

// SceneState is one scene's cache state: ready when preview-<scene>.json
// exists, generating when the live lock names the scene or the scene is queued,
// failed when its own error file exists, and none otherwise. An older lock is a
// crash leftover, so the manifest or error file decides.
func (m *Manager) SceneState(jobID int64, scene int) PreviewState {
	if jobID <= 0 || scene < 0 {
		return StateNone
	}
	if m.sceneReady(jobID, scene) {
		return StateReady
	}
	if held, live := m.liveLock(m.jobDir(jobID), time.Now()); live && held == scene {
		return StateGenerating
	}
	if m.sceneQueued(jobID, scene) {
		return StateGenerating
	}
	if fileExists(m.errorPath(jobID, scene)) {
		return StateFailed
	}
	return StateNone
}

// sceneQueued reports whether a generation for (job, scene) is waiting on Run
// or is inside it: Run keeps the key pending until the encode returns.
func (m *Manager) sceneQueued(jobID int64, scene int) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.pending[queueKey{jobID: jobID, scene: scene}]
	return ok
}

// errorPath is where a scene's failure sentence is recorded. Scene 0's is the
// job's own error.txt; a later scene owns scene<N>/error.txt, so publishing it
// cannot clear or overwrite the default scene's failure.
func (m *Manager) errorPath(jobID int64, scene int) string {
	if scene <= 0 {
		return filepath.Join(m.jobDir(jobID), errorFile)
	}
	return filepath.Join(m.jobDir(jobID), "scene"+strconv.Itoa(scene), errorFile)
}

// sceneReady reports whether one scene's manifest has been published.
func (m *Manager) sceneReady(jobID int64, scene int) bool {
	return fileExists(m.manifestPath(jobID, scene))
}

// Manifest reads one scene's manifest.
func (m *Manager) Manifest(jobID int64, scene int) (*Manifest, error) {
	if jobID <= 0 || scene < 0 {
		return nil, fmt.Errorf("%w: job %d scene %d", ErrJobNotFound, jobID, scene)
	}
	data, err := os.ReadFile(m.manifestPath(jobID, scene))
	if err != nil {
		return nil, err
	}
	var mf Manifest
	if err := json.Unmarshal(data, &mf); err != nil {
		return nil, fmt.Errorf("preview: decode manifest for job %d scene %d: %w", jobID, scene, err)
	}
	return &mf, nil
}

// inputs is one job's resolved reference set: the target file, the target
// vault track and its active set's siblings, the target's probed streams, and
// the vault root a stored track path resolves against.
type inputs struct {
	targetPath string
	lib        store.LibraryCacheJobTarget
	track      store.VaultTrackRecord
	siblings   []store.VaultTrackRecord
	info       probe.MediaInfo
	vaultDir   string
}

// windowPlan is the ranked candidate list and timeline every generation of one
// job shares.
type windowPlan struct {
	scenes      []Scene
	windowMS    int64
	filmMS      int64
	lowActivity bool
}

// build renders one scene: resolve the reference set, obtain the window plan,
// and encode the requested candidate under scene<scene>/.
func (m *Manager) build(ctx context.Context, rec store.SyncJobRecord, scene int) (*Manifest, error) {
	in, err := m.resolveInputs(ctx, rec)
	if err != nil {
		return nil, err
	}
	plan, err := m.planFor(ctx, rec, in, scene)
	if err != nil {
		return nil, err
	}
	if scene >= len(plan.scenes) {
		return nil, fmt.Errorf("%w: job %d scene %d of %d", ErrSceneNotFound, rec.ID, scene, len(plan.scenes))
	}
	return m.render(ctx, rec, in, plan, scene, plan.scenes[scene].StartMS)
}

// resolveInputs reads the job row's target track, its active set and members,
// the arr target and the probed target streams. Both scene 0 and a later scene
// need it, and it never depends on which window was chosen.
func (m *Manager) resolveInputs(ctx context.Context, rec store.SyncJobRecord) (*inputs, error) {
	lib, ok, err := m.store.LibraryCacheJobTargetByID(ctx, rec.TargetLibraryCacheID)
	if err != nil {
		return nil, fmt.Errorf("preview: read library target: %w", err)
	}
	if !ok || strings.TrimSpace(lib.TargetFilePath) == "" {
		return nil, fmt.Errorf("preview: library target %d has no file", rec.TargetLibraryCacheID)
	}
	targetPath := strings.TrimSpace(rec.TargetVideoPath)
	if targetPath == "" {
		targetPath = lib.TargetFilePath
	}

	track, ok, err := m.store.VaultTrackByID(ctx, rec.TargetTrackID)
	if err != nil {
		return nil, fmt.Errorf("preview: read target track: %w", err)
	}
	if !ok {
		return nil, fmt.Errorf("preview: vault track %d not found", rec.TargetTrackID)
	}
	if track.SetID == 0 {
		return nil, fmt.Errorf("%w: track %d", ErrNoVaultSet, track.ID)
	}
	set, ok, err := m.store.VaultSetByID(ctx, track.SetID)
	if err != nil {
		return nil, fmt.Errorf("preview: read vault set: %w", err)
	}
	if !ok {
		return nil, fmt.Errorf("%w: track %d names set %d", ErrNoVaultSet, track.ID, track.SetID)
	}
	if set.State != store.VaultSetActive {
		return nil, fmt.Errorf("%w: track %d belongs to a %s set", ErrNoVaultSet, track.ID, set.State)
	}
	siblings, err := m.store.SiblingVaultTracks(ctx, set.ID, track.ID)
	if err != nil {
		return nil, fmt.Errorf("preview: read set members: %w", err)
	}

	info, err := m.probe(ctx, targetPath)
	if err != nil {
		return nil, fmt.Errorf("preview: probe %s: %w", targetPath, err)
	}
	if len(info.Tracks) == 0 {
		return nil, ErrNoAudio
	}

	return &inputs{
		targetPath: targetPath,
		lib:        lib,
		track:      track,
		siblings:   siblings,
		info:       info,
		vaultDir:   m.vaultDir(ctx),
	}, nil
}

// planFor returns the window plan for a scene. A later scene reuses the
// published scene 0 ranking, so the window the bench selected is exactly the
// one generated and the activity decode runs once. Scene 0 — and a later scene
// asked for before the first manifest exists — measures the film.
func (m *Manager) planFor(ctx context.Context, rec store.SyncJobRecord, in *inputs, scene int) (*windowPlan, error) {
	if scene > 0 {
		if first, err := m.Manifest(rec.ID, 0); err == nil {
			return &windowPlan{
				scenes:      first.Scenes,
				windowMS:    first.WindowLenMS,
				filmMS:      first.FilmDurationMS,
				lowActivity: first.LowActivity,
			}, nil
		}
	}
	return m.measurePlan(ctx, in)
}

// measurePlan scores the target's original-language audio and ranks the
// candidate windows.
func (m *Manager) measurePlan(ctx context.Context, in *inputs) (*windowPlan, error) {
	activity := chooseActivityTrack(in.info.Tracks, in.lib.OriginalLanguageISO2)
	rms, err := m.scanActivity(ctx, in.targetPath, activity)
	if err != nil {
		return nil, err
	}
	if len(rms) == 0 {
		return nil, ErrNoAudio
	}
	scenes, lowActivity := planScenes(rms, WindowSec)
	if len(scenes) == 0 {
		return nil, ErrNoAudio
	}
	windowSec := WindowSec
	if len(rms) < windowSec {
		windowSec = len(rms)
	}
	filmMS := in.info.Duration.Milliseconds()
	if filmMS <= 0 {
		filmMS = int64(len(rms)) * 1000
	}
	return &windowPlan{
		scenes:      scenes,
		windowMS:    int64(windowSec) * 1000,
		filmMS:      filmMS,
		lowActivity: lowActivity,
	}, nil
}

// render encodes one window under scene<scene>/ and returns its manifest. It
// owns every write under that directory; the video, every target stream and
// every donor sample share the same start and length rules as scene 0.
func (m *Manager) render(ctx context.Context, rec store.SyncJobRecord, in *inputs, plan *windowPlan, scene int, startMS int64) (*Manifest, error) {
	dir := m.jobDir(rec.ID)
	sceneDir := filepath.Join(dir, "scene"+strconv.Itoa(scene))
	if err := os.RemoveAll(sceneDir); err != nil {
		return nil, fmt.Errorf("preview: reset scene directory: %w", err)
	}
	if err := os.MkdirAll(sceneDir, 0o700); err != nil {
		return nil, fmt.Errorf("preview: create scene directory: %w", err)
	}

	startSec := float64(startMS) / 1000
	lenSec := float64(plan.windowMS) / 1000
	leadMS := startMS
	if leadMS > int64(DonorMarginSec)*1000 {
		leadMS = int64(DonorMarginSec) * 1000
	}
	sampleStartMS := startMS - leadMS
	sampleStartSec := float64(sampleStartMS) / 1000
	// The donor sample covers the window plus the margin on both sides.
	sampleLenSec := lenSec + float64(leadMS)/1000 + DonorMarginSec
	sampleLenMS := plan.windowMS + leadMS + int64(DonorMarginSec)*1000

	mf := &Manifest{
		SchemaVersion:  SchemaVersion,
		JobID:          rec.ID,
		Scene:          scene,
		WindowStartMS:  startMS,
		WindowLenMS:    plan.windowMS,
		FilmDurationMS: plan.filmMS,
		LowActivity:    plan.lowActivity,
		Scenes:         plan.scenes,
		Video:          Video{URL: m.sampleURL(rec.ID, scene, videoName)},
		TargetTracks:   make([]TargetTrack, 0, len(in.info.Tracks)),
		DonorTracks:    make([]DonorTrack, 0, 1+len(in.siblings)),
		DonorLeadMS:    leadMS,
		DonorLenMS:     sampleLenMS,
		EngineOffsetMS: rec.CalculatedOffsetMS,
		Checkpoints:    checkpointsFromReport(rec.CheckpointsJSON),
	}

	if err := m.runTool(ctx, videoArgs(in.targetPath, startSec, lenSec, filepath.Join(sceneDir, videoName))...); err != nil {
		return nil, err
	}
	for _, t := range in.info.Tracks {
		name := fmt.Sprintf("target-%d.m4a", t.Index)
		if err := m.runTool(ctx, audioArgs(in.targetPath, t.Index, startSec, lenSec, filepath.Join(sceneDir, name))...); err != nil {
			return nil, err
		}
		mf.TargetTracks = append(mf.TargetTracks, TargetTrack{
			StreamIndex: t.Index,
			Language:    trackLanguage(t),
			URL:         m.sampleURL(rec.ID, scene, name),
			OffsetMS:    0,
		})
	}

	donors := make([]store.VaultTrackRecord, 0, 1+len(in.siblings))
	donors = append(donors, in.track)
	donors = append(donors, in.siblings...)
	for _, donor := range donors {
		language := donorLanguage(donor)
		path, err := vault.ResolvePath(in.vaultDir, donor.FilePath)
		if err == nil {
			_, err = os.Stat(path)
		}
		if err != nil {
			mf.Errors = append(mf.Errors, fmt.Sprintf("donor track %d (%s): %v", donor.ID, language, err))
			continue
		}
		name := fmt.Sprintf("donor-%d.m4a", donor.ID)
		if err := m.runTool(ctx, donorAudioArgs(path, sampleStartSec, sampleLenSec, filepath.Join(sceneDir, name))...); err != nil {
			return nil, err
		}
		donorLenMS := int64(0)
		if donor.DurationMS > 0 {
			donorLenMS = donor.DurationMS - sampleStartMS
			if donorLenMS < 0 {
				donorLenMS = 0
			}
			if donorLenMS > sampleLenMS {
				donorLenMS = sampleLenMS
			}
		}
		mf.DonorTracks = append(mf.DonorTracks, DonorTrack{
			TrackID:  donor.ID,
			Language: language,
			URL:      m.sampleURL(rec.ID, scene, name),
			LenMS:    donorLenMS,
		})
	}
	return mf, nil
}

// scanActivity decodes one target stream to 8 kHz mono s16le and returns its
// per-second RMS.
func (m *Manager) scanActivity(ctx context.Context, path string, t probe.AudioTrack) ([]float64, error) {
	args := []string{
		"-nostdin", "-hide_banner", "-loglevel", "error",
		"-i", path,
		"-map", fmt.Sprintf("0:%d", t.Index),
		"-vn", "-ac", "1", "-ar", strconv.Itoa(ActivitySampleRate),
		"-f", "s16le", "-",
	}
	stream, err := m.openStream(ctx, args...)
	if err != nil {
		return nil, fmt.Errorf("preview: activity decode: %w", err)
	}
	rms, readErr := readRMS(stream, ActivitySampleRate)
	// Close before reading stderr: exec's stderr copier only finishes with the
	// process, and a failed decode's message is what the operator needs.
	_ = stream.Close()
	if readErr != nil {
		return nil, fmt.Errorf("preview: activity decode: %w", readErr)
	}
	if len(rms) == 0 {
		if tail := streamStderr(stream); tail != "" {
			return nil, fmt.Errorf("preview: activity decode produced no audio: %s", tail)
		}
		return nil, ErrNoAudio
	}
	return rms, nil
}

func (m *Manager) runTool(ctx context.Context, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, m.timeout)
	defer cancel()
	out, err := m.run(ctx, m.ffmpeg, args...)
	if err != nil {
		detail := strings.TrimSpace(string(out))
		if detail != "" {
			return fmt.Errorf("preview: ffmpeg: %w: %s", err, detail)
		}
		return fmt.Errorf("preview: ffmpeg: %w", err)
	}
	return nil
}

type cancelStream struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (s *cancelStream) Close() error {
	err := s.ReadCloser.Close()
	s.cancel()
	return err
}

// stderrTail forwards the command's captured stderr through the wrappers, so a
// decode failure keeps ffmpeg's own sentence.
func (s *cancelStream) stderrTail() string {
	return streamStderr(s.ReadCloser)
}

func streamStderr(stream io.ReadCloser) string {
	if t, ok := stream.(interface{ stderrTail() string }); ok {
		return t.stderrTail()
	}
	return ""
}

func (m *Manager) openStream(ctx context.Context, args ...string) (io.ReadCloser, error) {
	ctx, cancel := context.WithTimeout(ctx, m.timeout)
	stream, err := m.stream(ctx, m.ffmpeg, args...)
	if err != nil {
		cancel()
		return nil, err
	}
	return &cancelStream{ReadCloser: stream, cancel: cancel}, nil
}

func (m *Manager) vaultDir(ctx context.Context) string {
	if m.settings == nil {
		return ""
	}
	raw, ok, err := m.settings.Get(ctx, settings.KeyStoragePaths)
	if err != nil || !ok {
		return ""
	}
	var paths settings.StoragePaths
	if json.Unmarshal(raw, &paths) != nil {
		return ""
	}
	return strings.TrimSpace(paths.VaultDir)
}

func (m *Manager) jobDir(jobID int64) string {
	return filepath.Join(m.cacheDir, strconv.FormatInt(jobID, 10))
}

func (m *Manager) manifestName(scene int) string {
	return fmt.Sprintf("preview-%d.json", scene)
}

func (m *Manager) manifestPath(jobID int64, scene int) string {
	return filepath.Join(m.jobDir(jobID), m.manifestName(scene))
}

func (m *Manager) sampleURL(jobID int64, scene int, name string) string {
	return fmt.Sprintf("/api/sync/jobs/%d/preview/%d/%s", jobID, scene, name)
}

func (m *Manager) logf(format string, args ...any) {
	if m.logger != nil {
		m.logger.Warn(fmt.Sprintf(format, args...))
	}
}

func writeManifest(dir string, mf *Manifest) error {
	data, err := json.MarshalIndent(mf, "", "  ")
	if err != nil {
		return fmt.Errorf("preview: encode manifest: %w", err)
	}
	name := fmt.Sprintf("preview-%d.json", mf.Scene)
	tmp := filepath.Join(dir, name+".tmp")
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return fmt.Errorf("preview: write manifest: %w", err)
	}
	if err := os.Rename(tmp, filepath.Join(dir, name)); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("preview: publish manifest: %w", err)
	}
	return nil
}

func videoArgs(target string, startSec, lenSec float64, out string) []string {
	return []string{
		"-nostdin", "-hide_banner", "-loglevel", "error",
		"-ss", seconds(startSec), "-t", seconds(lenSec),
		"-i", target,
		"-map", "0:V:0", "-an",
		"-vf", "scale=-2:360",
		"-c:v", "libx264", "-preset", "veryfast", "-crf", "26",
		"-movflags", "+faststart",
		"-y", out,
	}
}

func audioArgs(target string, streamIndex int, startSec, lenSec float64, out string) []string {
	return []string{
		"-nostdin", "-hide_banner", "-loglevel", "error",
		"-ss", seconds(startSec), "-t", seconds(lenSec),
		"-i", target,
		"-map", fmt.Sprintf("0:%d", streamIndex), "-vn",
		"-c:a", "aac", "-b:a", previewAudioBitrate, "-ac", "2",
		"-movflags", "+faststart",
		"-y", out,
	}
}

func donorAudioArgs(donor string, startSec, lenSec float64, out string) []string {
	return []string{
		"-nostdin", "-hide_banner", "-loglevel", "error",
		"-ss", seconds(startSec), "-t", seconds(lenSec),
		"-i", donor,
		"-map", "0:a:0", "-vn",
		"-c:a", "aac", "-b:a", previewAudioBitrate, "-ac", "2",
		"-movflags", "+faststart",
		"-y", out,
	}
}

func seconds(v float64) string {
	return strconv.FormatFloat(v, 'f', 3, 64)
}

func trackLanguage(t probe.AudioTrack) string {
	switch {
	case strings.TrimSpace(t.LanguageISO2B) != "":
		return t.LanguageISO2B
	case strings.TrimSpace(t.LanguageISO1) != "":
		return t.LanguageISO1
	default:
		return t.Language
	}
}

func donorLanguage(t store.VaultTrackRecord) string {
	switch {
	case strings.TrimSpace(t.LangISO3) != "":
		return t.LangISO3
	case strings.TrimSpace(t.LangISO2) != "":
		return t.LangISO2
	default:
		return "und"
	}
}

// chooseActivityTrack is the original-language stream when the library states
// one, else the first audio stream: the score should hear the language the
// film was made in, not a dub.
func chooseActivityTrack(tracks []probe.AudioTrack, originalISO2 string) probe.AudioTrack {
	want := probe.ISO639_2B(originalISO2)
	if want != "" && want != "und" {
		for _, t := range tracks {
			if t.LanguageISO2B == want {
				return t
			}
		}
	}
	return tracks[0]
}

func checkpointsFromReport(raw string) []Checkpoint {
	out := []Checkpoint{}
	if strings.TrimSpace(raw) == "" {
		return out
	}
	var report analyze.Report
	if err := json.Unmarshal([]byte(raw), &report); err != nil {
		return out
	}
	for _, cp := range report.Checkpoints {
		out = append(out, Checkpoint{
			PositionPct: cp.PositionPct,
			FilmTimeMS:  int64(math.Round((cp.SliceStartSec + cp.SliceLenSec/2) * 1000)),
			OffsetMS:    int64(math.Round(cp.OffsetMS)),
			Quality:     cp.Quality,
		})
	}
	return out
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func execRun(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).CombinedOutput()
}

// maxStderrBytes caps the decode error text kept for one stream. It is a log
// tail, not a transcript.
const maxStderrBytes = 8 << 10

// stderrBuffer keeps the last maxStderrBytes of a child's stderr. A command's
// stderr copier runs until the process exits, so the buffer is read after
// Close.
type stderrBuffer struct {
	mu  sync.Mutex
	buf []byte
}

func (b *stderrBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf = append(b.buf, p...)
	if len(b.buf) > maxStderrBytes {
		b.buf = append(b.buf[:0], b.buf[len(b.buf)-maxStderrBytes:]...)
	}
	return len(p), nil
}

func (b *stderrBuffer) tail() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.TrimSpace(string(b.buf))
}

type commandStream struct {
	io.ReadCloser
	cmd    *exec.Cmd
	stderr *stderrBuffer
}

func (s *commandStream) Close() error {
	_ = s.ReadCloser.Close()
	if s.cmd.Process != nil {
		_ = s.cmd.Process.Kill()
	}
	_ = s.cmd.Wait()
	return nil
}

func (s *commandStream) stderrTail() string { return s.stderr.tail() }

func execStream(ctx context.Context, name string, args ...string) (io.ReadCloser, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr := &stderrBuffer{}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &commandStream{ReadCloser: stdout, cmd: cmd, stderr: stderr}, nil
}
