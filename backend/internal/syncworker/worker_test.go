package syncworker

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Subject412/dubarr/backend/internal/analyze"
	"github.com/Subject412/dubarr/backend/internal/arrrescan"
	"github.com/Subject412/dubarr/backend/internal/mux"
	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
	"github.com/Subject412/dubarr/backend/internal/transcode"
)

type fakeExecutor struct {
	report   analyze.Report
	source   string
	fallback string
	err      error
	panic    any
	calls    []int64
}

func (f *fakeExecutor) Execute(_ context.Context, id int64) (analyze.Report, string, string, error) {
	f.calls = append(f.calls, id)
	if f.panic != nil {
		panic(f.panic)
	}
	return f.report, f.source, f.fallback, f.err
}

type fakeMuxer struct {
	result mux.Result
	err    error
	jobs   []mux.Job
	// filmMS/filmErr is the answer FilmDurationMS gives; zero (the default)
	// means "the file states no length", so every existing test keeps today's
	// no-trim path.
	filmMS    int64
	filmErr   error
	filmCalls []string
	// frameRate/frameRateErr is the answer VideoFrameRate gives; zero (the
	// default) means "no stated rate", which skips the #312 cross-check.
	frameRate    float64
	frameRateErr error
	// check observes a job at the muxer, for assertions about what the worker
	// staged or handed over.
	check func(job mux.Job)
	// after runs once the publish returns, simulating a seam that observes a
	// shutdown cancellation between mux and the terminal status write.
	after func()
}

func (f *fakeMuxer) Mux(_ context.Context, job mux.Job) (mux.Result, error) {
	f.jobs = append(f.jobs, job)
	if f.check != nil {
		f.check(job)
	}
	if f.after != nil {
		f.after()
	}
	return f.result, f.err
}

func (f *fakeMuxer) FilmDurationMS(_ context.Context, path string) (int64, error) {
	f.filmCalls = append(f.filmCalls, path)
	return f.filmMS, f.filmErr
}

func (f *fakeMuxer) VideoFrameRate(_ context.Context, _ string) (float64, error) {
	return f.frameRate, f.frameRateErr
}

type fakeRescanner struct {
	err  error
	rows []arrrescan.LibraryCacheRow
}

func (f *fakeRescanner) RescanAfterMux(_ context.Context, row arrrescan.LibraryCacheRow) error {
	f.rows = append(f.rows, row)
	return f.err
}

type rig struct {
	store    *store.Store
	settings *settings.Store
	workDir  string
	target   string
	libID    int64
	trackID  int64
	queueID  int64
}

// rigBase is the bootstrap every sync-job test shares: an isolated store with
// seeded settings, the work/vault/library roots, a vault media row, one
// eligible arr library row pointing at the target, and one import_queue row the
// jobs record as their (automatic) origin. The caller owns the target file and
// the vault track, because those are what its case is about.
type rigBase struct {
	dir      string
	store    *store.Store
	settings *settings.Store
	workDir  string
	vaultDir string
	mediaDir string
	target   string
	libID    int64
	mediaID  int64
	queueID  int64
}

func newRigBase(t *testing.T, targetName string) *rigBase {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "data"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ss := settings.New(st.DB)
	if err := ss.Seed(context.Background(), filepath.Join(dir, "data")); err != nil {
		t.Fatalf("seed settings: %v", err)
	}

	work := filepath.Join(dir, "work")
	vault := filepath.Join(dir, "vault")
	media := filepath.Join(dir, "library")
	for _, path := range []string{work, vault, media} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", path, err)
		}
	}
	setStoragePaths(t, ss, settings.StoragePaths{WorkDir: work, VaultDir: vault})

	mediaID, err := st.EnsureVaultMedia(context.Background(), store.VaultMediaRecord{
		MediaType: "movie", Title: "Movie", Year: 2020, FolderPath: media,
	})
	if err != nil {
		t.Fatalf("EnsureVaultMedia: %v", err)
	}

	target := filepath.Join(media, targetName)
	res, err := st.DB.Exec(`INSERT INTO arr_instances (name, type, base_url, api_key_enc, api_key_last4)
		VALUES ('test', 'radarr', 'http://localhost', X'00', '0000')`)
	if err != nil {
		t.Fatalf("insert arr instance: %v", err)
	}
	instanceID, _ := res.LastInsertId()
	res, err = st.DB.Exec(`INSERT INTO arr_library_cache
		(arr_instance_id, media_type, external_item_id, title, year, original_language_iso2,
		 target_file_path, eligibility_status, matches_target_tags, audio_languages_json)
		VALUES (?, 'movie', 7, 'Movie', 2020, 'eng', ?, 'eligible', 1, '["eng"]')`,
		instanceID, target)
	if err != nil {
		t.Fatalf("insert library: %v", err)
	}
	libID, _ := res.LastInsertId()

	res, err = st.DB.Exec(`INSERT INTO import_queue
		(source_file_path, filename, file_size, status)
		VALUES (?, 'Movie (2020).pl.mka', 1024, 'pending_approval')`,
		filepath.Join(dir, "Movie (2020).pl.mka"))
	if err != nil {
		t.Fatalf("insert import queue: %v", err)
	}
	queueID, _ := res.LastInsertId()

	return &rigBase{
		dir: dir, store: st, settings: ss,
		workDir: work, vaultDir: vault, mediaDir: media,
		target: target, libID: libID, mediaID: mediaID, queueID: queueID,
	}
}

func newRig(t *testing.T) *rig {
	t.Helper()
	base := newRigBase(t, "Movie (2020) [ArcA310].mkv")
	// These tests drive the analysis -> mux chain. Automatic starts the mux
	// without a click; Manual has its own tests (setManualMux).
	setMuxOptions(t, base.settings, settings.MuxOptions{
		OutputMode:  settings.MuxOutputReplace,
		ProcessMode: settings.MuxProcessAutomatic,
	})
	if err := os.WriteFile(base.target, []byte("target"), 0o600); err != nil {
		t.Fatalf("write target: %v", err)
	}
	trackPath := filepath.Join(base.mediaDir, "track.pl.mka")
	if err := os.WriteFile(trackPath, []byte("mka"), 0o600); err != nil {
		t.Fatalf("write track: %v", err)
	}
	trackID := insertTrack(t, base.store.DB, base.mediaID, trackPath)
	return &rig{
		store: base.store, settings: base.settings, workDir: base.workDir,
		target: base.target, libID: base.libID, trackID: trackID,
		queueID: base.queueID,
	}
}

func insertTrack(t *testing.T, db *sql.DB, mediaID int64, path string) int64 {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read track: %v", err)
	}
	sum := sha256.Sum256(data)
	res, err := db.Exec(`INSERT INTO audio_tracks
		(vault_media_id, group_uuid, lang_iso2, lang_iso3, variant, file_path, sha256,
		 codec, channels, channel_count)
		VALUES (?, 'group-1', 'pl', 'pol', 'dubbing', ?, ?, 'pcm_s16le', '2.0', 2)`,
		mediaID, path, hex.EncodeToString(sum[:]))
	if err != nil {
		t.Fatalf("insert track: %v", err)
	}
	id, _ := res.LastInsertId()
	return id
}

// newJob creates one queued job with the queue (automatic) origin. These tests
// drive the analysis -> mux chain, whose whole-run semantics belong to a queue
// job: a manual-origin (Studio) job parks after analysis and waits for Publish.
func (r *rig) newJob(t *testing.T) int64 {
	t.Helper()
	queueID := r.queueID
	rec, err := r.store.CreateSyncJob(context.Background(), store.SyncJobCreate{
		VaultTrackID:         r.trackID,
		TargetLibraryCacheID: r.libID,
		TargetVideoPath:      r.target,
		TargetLangISO2:       "pl",
		OriginQueueID:        &queueID,
	})
	if err != nil {
		t.Fatalf("CreateSyncJob: %v", err)
	}
	return rec.ID
}

// newManualJob creates one queued job with no import_queue origin: the Studio
// (manual) origin, whose approval says nothing about writing the library. Its
// mux is admitted only by a publish request, never by a start marker, a hint or
// an ungated Automatic pass.
func (r *rig) newManualJob(t *testing.T) int64 {
	t.Helper()
	rec, err := r.store.CreateSyncJob(context.Background(), store.SyncJobCreate{
		VaultTrackID:         r.trackID,
		TargetLibraryCacheID: r.libID,
		TargetVideoPath:      r.target,
		TargetLangISO2:       "pl",
	})
	if err != nil {
		t.Fatalf("CreateSyncJob (manual): %v", err)
	}
	return rec.ID
}

// stage makes the per-job directory look like a successful Execute left it.
func (r *rig) stage(t *testing.T, jobID int64) string {
	t.Helper()
	dir := filepath.Join(r.workDir, "jobs", strconv.FormatInt(jobID, 10))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir staging: %v", err)
	}
	path := filepath.Join(dir, fmt.Sprintf("target-%d-track.pl.mka", r.trackID))
	if err := os.WriteFile(path, []byte("mka"), 0o600); err != nil {
		t.Fatalf("write staged audio: %v", err)
	}
	return path
}

func newWorker(t *testing.T, r *rig, ex Executor, mx Muxer, rs Rescanner) *Worker {
	t.Helper()
	return newWorkerLogging(t, r, ex, mx, rs, t.Logf)
}

// newWorkerLogging is newWorker with a caller-supplied log sink, so a test can
// assert on the exact lines one job produces.
func newWorkerLogging(t *testing.T, r *rig, ex Executor, mx Muxer, rs Rescanner, logf func(string, ...any)) *Worker {
	t.Helper()
	w, err := New(Dependencies{
		Store:     r.store,
		Settings:  r.settings,
		Executor:  ex,
		Muxer:     mx,
		Rescanner: rs,
		WorkDir:   r.workDir,
		Interval:  time.Millisecond,
		Logf:      logf,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return w
}

// fakePreviewer records the two lifecycle hooks the worker drives. Delete runs
// in a goroutine, so the channel is how a test waits without sleeping.
type fakePreviewer struct {
	mu       sync.Mutex
	ensured  []int64
	deleted  []int64
	deletedC chan int64
}

func (f *fakePreviewer) Ensure(_ context.Context, jobID int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ensured = append(f.ensured, jobID)
}

func (f *fakePreviewer) Delete(jobID int64) error {
	f.mu.Lock()
	f.deleted = append(f.deleted, jobID)
	f.mu.Unlock()
	if f.deletedC != nil {
		f.deletedC <- jobID
	}
	return nil
}

func (f *fakePreviewer) waitDeleted(t *testing.T) int64 {
	t.Helper()
	select {
	case id := <-f.deletedC:
		return id
	case <-time.After(5 * time.Second):
		t.Fatal("preview Delete was not called")
		return 0
	}
}

// processPass runs one drain pass, the worker loop's unit between ticks. In
// Automatic mode it carries a queued job from analysis through mux; a job
// failure is recorded on the row rather than returned.
func processPass(t *testing.T, w *Worker) {
	t.Helper()
	w.drain(context.Background())
}

// processPassCtx is processPass with a caller-supplied context, so a shutdown
// cancellation can be observed mid-pass.
func processPassCtx(t *testing.T, w *Worker, ctx context.Context) {
	t.Helper()
	w.drain(ctx)
}

// setManualMux puts a rig back on the shipped Manual default: neither the
// analysis nor the mux runs until an operator start request (or a later switch
// to Automatic).
func setManualMux(t *testing.T, r *rig) {
	t.Helper()
	setMuxOptions(t, r.settings, settings.MuxOptions{
		OutputMode:  settings.MuxOutputReplace,
		ProcessMode: settings.MuxProcessManual,
	})
}

func stableReport() analyze.Report {
	return analyze.Report{
		Verdict:        analyze.VerdictOK,
		Classification: analyze.ClassificationStable,
		SyncMethod:     "same_lang_reference",
		OffsetsMS:      []float64{1200, 1210},
	}
}

func TestProcessOnceRunsExecuteMuxRescanChain(t *testing.T) {
	r := newRig(t)
	jobID := r.newJob(t)
	audio := r.stage(t, jobID)

	ex := &fakeExecutor{report: stableReport()}
	mx := &fakeMuxer{}
	rs := &fakeRescanner{}
	w := newWorker(t, r, ex, mx, rs)

	processPass(t, w)
	if len(ex.calls) != 1 || ex.calls[0] != jobID {
		t.Fatalf("Execute calls = %v, want [%d]", ex.calls, jobID)
	}
	if len(mx.jobs) != 1 {
		t.Fatalf("Mux calls = %d, want 1", len(mx.jobs))
	}
	got := mx.jobs[0]
	if got.ID != jobID || got.WorkDir != r.workDir || got.TargetPath != r.target {
		t.Fatalf("mux job identity = %+v", got)
	}
	if got.TargetLangISO2 != "pl" {
		t.Fatalf("mux language = %q, want pl", got.TargetLangISO2)
	}
	if got.AudioPath != audio {
		t.Fatalf("mux audio = %q, want %q", got.AudioPath, audio)
	}
	if got.SyncOffsetMS != 1205 {
		t.Fatalf("mux offset = %d, want median 1205", got.SyncOffsetMS)
	}
	if got.Report.Verdict != analyze.VerdictOK {
		t.Fatalf("mux report verdict = %q, want ok", got.Report.Verdict)
	}
	if len(rs.rows) != 1 || rs.rows[0].ExternalItemID != 7 || rs.rows[0].MediaType != "movie" {
		t.Fatalf("rescan rows = %+v", rs.rows)
	}

	rec, _, err := r.store.SyncJobByID(context.Background(), jobID)
	if err != nil {
		t.Fatalf("SyncJobByID: %v", err)
	}
	if rec.Status != store.SyncJobCompleted {
		t.Fatalf("status = %q, want completed", rec.Status)
	}
	// Issue #23: a completed job leaves no staging behind.
	if _, err := os.Stat(filepath.Dir(audio)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staging should be removed after a completed job, stat err = %v", err)
	}
}

// TestProcessOnceToleratesRetiredKeepBakRow: a mux.options row stored before
// keep_bak and the free-text track title were retired must still feed the
// muxer — the deleted keys are dropped on read rather than failing the decode —
// and the job carries no title, so the muxer names the track after its language
// (U10) instead of resurrecting the stored one. This replaces the old
// keep_bak -> mux.Job plumbing test.
func TestProcessOnceToleratesRetiredKeepBakRow(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	legacy := json.RawMessage(`{"keep_bak":true,"track_title_in_mkv":"Polski Dubbing","process_mode":"automatic"}`)
	if _, err := r.store.DB.Exec(
		`UPDATE settings SET value = ? WHERE key = ?`, string(legacy), settings.KeyMuxOptions,
	); err != nil {
		t.Fatalf("write legacy mux.options row: %v", err)
	}
	jobID := r.newJob(t)
	r.stage(t, jobID)

	mx := &fakeMuxer{}
	w := newWorker(t, r, &fakeExecutor{report: stableReport()}, mx, &fakeRescanner{})
	processPass(t, w)
	if len(mx.jobs) != 1 {
		t.Fatalf("Mux calls = %d, want 1", len(mx.jobs))
	}
	if got := mx.jobs[0].TrackTitle; got != "" {
		t.Errorf("mux track title = %q, want the stale stored title ignored", got)
	}
	if got := mx.jobs[0].OutputMode; got != settings.MuxOutputReplace {
		t.Errorf("mux output mode = %q, want %q", got, settings.MuxOutputReplace)
	}
	rec, ok, err := r.store.SyncJobByID(ctx, jobID)
	if err != nil || !ok {
		t.Fatalf("SyncJobByID = %v/%v", ok, err)
	}
	if rec.Status != store.SyncJobCompleted {
		t.Errorf("status = %q, want completed", rec.Status)
	}
}

// TestProcessOnceParksUnmuxableVerdictWithoutMux: a reviewable report with
// offsets is not a dead end. ADR-0030 parks it at needs_review so the operator
// can submit a hint; the report is recorded and error_message stays empty, and
// no mux is attempted.
func TestProcessOnceParksUnmuxableVerdictWithoutMux(t *testing.T) {
	r := newRig(t)
	jobID := r.newJob(t)
	audio := r.stage(t, jobID)

	report := stableReport()
	report.Verdict = analyze.VerdictDrifting
	report.Classification = analyze.ClassificationDrifting
	mx := &fakeMuxer{}
	w := newWorker(t, r, &fakeExecutor{report: report}, mx, &fakeRescanner{})

	processPass(t, w)
	if len(mx.jobs) != 0 {
		t.Fatalf("Mux called %d times for a drifting verdict, want 0", len(mx.jobs))
	}
	rec, _, _ := r.store.SyncJobByID(context.Background(), jobID)
	if rec.Status != store.SyncJobNeedsReview {
		t.Fatalf("status = %q, want needs_review", rec.Status)
	}
	if rec.ErrorMessage != "" {
		t.Fatalf("error_message = %q, want empty on a review park", rec.ErrorMessage)
	}
	if rec.CalculatedOffsetMS != medianOffsetMS(report.OffsetsMS) {
		t.Errorf("calculated_offset_ms = %d, want the median %d", rec.CalculatedOffsetMS, medianOffsetMS(report.OffsetsMS))
	}
	var stored analyze.Report
	if err := json.Unmarshal([]byte(rec.CheckpointsJSON), &stored); err != nil {
		t.Fatalf("unmarshal stored report: %v", err)
	}
	if stored.Verdict != analyze.VerdictDrifting {
		t.Errorf("stored verdict = %q, want drifting", stored.Verdict)
	}
	if _, err := os.Stat(filepath.Dir(audio)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staging should be cleaned on a review park, stat err = %v", err)
	}
}

// TestProcessOnceEnsuresPreviewOnPark: parking for review starts the disposable
// bench samples for that job, exactly once, without a mux.
func TestProcessOnceEnsuresPreviewOnPark(t *testing.T) {
	r := newRig(t)
	jobID := r.newJob(t)
	r.stage(t, jobID)

	report := stableReport()
	report.Verdict = analyze.VerdictDrifting
	report.Classification = analyze.ClassificationDrifting
	pv := &fakePreviewer{}
	w := newWorker(t, r, &fakeExecutor{report: report}, &fakeMuxer{}, &fakeRescanner{})
	w.previewer = pv

	processPass(t, w)
	pv.mu.Lock()
	ensured := append([]int64(nil), pv.ensured...)
	pv.mu.Unlock()
	if len(ensured) != 1 || ensured[0] != jobID {
		t.Fatalf("Ensure calls = %v, want [%d]", ensured, jobID)
	}
	if rec, _, _ := r.store.SyncJobByID(context.Background(), jobID); rec.Status != store.SyncJobNeedsReview {
		t.Fatalf("status = %q, want needs_review", rec.Status)
	}
}

// TestProcessOnceDropsPreviewAfterMux: a completed mux deletes the samples the
// review may have left behind, off the drain path.
func TestProcessOnceDropsPreviewAfterMux(t *testing.T) {
	r := newRig(t)
	jobID := r.newJob(t)
	r.stage(t, jobID)

	pv := &fakePreviewer{deletedC: make(chan int64, 1)}
	w := newWorker(t, r, &fakeExecutor{report: stableReport()}, &fakeMuxer{}, &fakeRescanner{})
	w.previewer = pv

	processPass(t, w)
	if got := pv.waitDeleted(t); got != jobID {
		t.Fatalf("Delete(%d), want %d", got, jobID)
	}
	if rec, _, _ := r.store.SyncJobByID(context.Background(), jobID); rec.Status != store.SyncJobCompleted {
		t.Fatalf("status = %q, want completed", rec.Status)
	}
}

// TestPreviewHooksAreNilSafe: the default worker has no previewer, and both
// hooks must stay no-ops on a parked job and a completed mux.
func TestPreviewHooksAreNilSafe(t *testing.T) {
	r := newRig(t)
	parked := r.newJob(t)
	report := stableReport()
	report.Verdict = analyze.VerdictDrifting
	report.Classification = analyze.ClassificationDrifting
	w := newWorker(t, r, &fakeExecutor{report: report}, &fakeMuxer{}, &fakeRescanner{})
	processPass(t, w)
	if rec, _, _ := r.store.SyncJobByID(context.Background(), parked); rec.Status != store.SyncJobNeedsReview {
		t.Fatalf("parked status = %q, want needs_review", rec.Status)
	}

	muxed := r.newJob(t)
	w = newWorker(t, r, &fakeExecutor{report: stableReport()}, &fakeMuxer{}, &fakeRescanner{})
	processPass(t, w)
	if rec, _, _ := r.store.SyncJobByID(context.Background(), muxed); rec.Status != store.SyncJobCompleted {
		t.Fatalf("muxed status = %q, want completed", rec.Status)
	}
}

// TestProcessOnceFailsUnmuxableWithoutOffsets: no checkpoint offset means no
// best-effort guess to refine, so the job is a hard failure, not a review row.
func TestProcessOnceFailsUnmuxableWithoutOffsets(t *testing.T) {
	r := newRig(t)
	jobID := r.newJob(t)
	r.stage(t, jobID)

	report := analyze.Report{
		Verdict:        analyze.VerdictUnreliable,
		Classification: analyze.ClassificationUnreliable,
		SyncMethod:     "same_lang_reference",
	}
	mx := &fakeMuxer{}
	w := newWorker(t, r, &fakeExecutor{report: report}, mx, &fakeRescanner{})

	processPass(t, w)
	if len(mx.jobs) != 0 {
		t.Fatalf("Mux called %d times for an offset-less report, want 0", len(mx.jobs))
	}
	rec, _, _ := r.store.SyncJobByID(context.Background(), jobID)
	if rec.Status != store.SyncJobFailed || !strings.Contains(rec.ErrorMessage, "not muxable") {
		t.Fatalf("status/message = %q/%q, want failed mentioning not muxable", rec.Status, rec.ErrorMessage)
	}
}

func TestProcessOnceMuxFailureFailsJobAndCleansStaging(t *testing.T) {
	r := newRig(t)
	jobID := r.newJob(t)
	audio := r.stage(t, jobID)
	w := newWorker(t, r, &fakeExecutor{report: stableReport()},
		&fakeMuxer{err: errors.New("mux: mkvmerge failed\nsecond line")}, &fakeRescanner{})

	processPass(t, w)
	rec, _, _ := r.store.SyncJobByID(context.Background(), jobID)
	// A short multi-line reason is flattened and kept whole (#496): the stored
	// text is no longer cut back to its first line.
	if rec.Status != store.SyncJobFailed || rec.ErrorMessage != "mux: mkvmerge failed second line" {
		t.Fatalf("status/message = %q/%q, want failed/flattened reason", rec.Status, rec.ErrorMessage)
	}
	if _, err := os.Stat(filepath.Dir(audio)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staging should be cleaned on failure, stat err = %v", err)
	}
}

func TestProcessOncePanicIsRecordedAsJobFailure(t *testing.T) {
	r := newRig(t)
	jobID := r.newJob(t)
	audio := r.stage(t, jobID)
	w := newWorker(t, r, &fakeExecutor{panic: "boom"}, &fakeMuxer{}, &fakeRescanner{})

	processPass(t, w)
	rec, _, _ := r.store.SyncJobByID(context.Background(), jobID)
	if rec.Status != store.SyncJobFailed || !strings.Contains(rec.ErrorMessage, "panic") {
		t.Fatalf("status/message = %q/%q, want failed mentioning panic", rec.Status, rec.ErrorMessage)
	}
	if _, err := os.Stat(filepath.Dir(audio)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staging should be cleaned after a panic, stat err = %v", err)
	}
}

func TestMuxableVerdict(t *testing.T) {
	for _, verdict := range []string{analyze.VerdictOK, analyze.ClassificationStable} {
		if !muxableVerdict(verdict) {
			t.Errorf("muxableVerdict(%q) = false, want true", verdict)
		}
	}
	for _, verdict := range []string{analyze.VerdictDrifting, analyze.VerdictUnreliable, analyze.VerdictOutOfRange, ""} {
		if muxableVerdict(verdict) {
			t.Errorf("muxableVerdict(%q) = true, want false", verdict)
		}
	}
}

func TestProcessOnceExecuteErrorMarksFailed(t *testing.T) {
	r := newRig(t)
	jobID := r.newJob(t)
	w := newWorker(t, r, &fakeExecutor{err: errors.New("engine missing\nstack")}, &fakeMuxer{}, &fakeRescanner{})

	processPass(t, w)
	rec, _, _ := r.store.SyncJobByID(context.Background(), jobID)
	if rec.Status != store.SyncJobFailed || rec.ErrorMessage != "engine missing stack" {
		t.Fatalf("status/message = %q/%q, want failed/flattened reason", rec.Status, rec.ErrorMessage)
	}
}

// M5-4 contract: an arr rescan is best-effort and must not undo a good mux.
func TestProcessOnceRescanFailureKeepsJobDone(t *testing.T) {
	r := newRig(t)
	jobID := r.newJob(t)
	r.stage(t, jobID)
	w := newWorker(t, r, &fakeExecutor{report: stableReport()},
		&fakeMuxer{}, &fakeRescanner{err: errors.New("arrrescan: connection refused")})

	processPass(t, w)
	rec, _, _ := r.store.SyncJobByID(context.Background(), jobID)
	if rec.Status != store.SyncJobCompleted {
		t.Fatalf("status = %q, want completed despite rescan failure", rec.Status)
	}
}

// A shutdown cancellation observed right after the mux returns must not turn an
// already-published job into a failure: the terminal status write is detached
// from the drain context. Staging is still removed for the finished job
// (issue #23).
func TestProcessOncePublishedJobSurvivesShutdownCancellation(t *testing.T) {
	r := newRig(t)
	jobID := r.newJob(t)
	audio := r.stage(t, jobID)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// Cancel as soon as the publish returns, mimicking a SIGTERM that lands in
	// the rescan window before the terminal write.
	mx := &fakeMuxer{after: cancel}
	w := newWorker(t, r, &fakeExecutor{report: stableReport()}, mx, &fakeRescanner{})

	processPassCtx(t, w, ctx)
	if len(mx.jobs) != 1 {
		t.Fatalf("Mux calls = %d, want 1", len(mx.jobs))
	}
	rec, _, err := r.store.SyncJobByID(context.Background(), jobID)
	if err != nil {
		t.Fatalf("SyncJobByID: %v", err)
	}
	if rec.Status != store.SyncJobCompleted {
		t.Fatalf("status = %q, want completed after a published mux", rec.Status)
	}
	if _, err := os.Stat(filepath.Dir(audio)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staging should be removed after a published job, stat err = %v", err)
	}
}

// Issue #23: staging left by an interrupted run must not survive boot. Start
// reaps it before the drain loop runs, mirroring the extraction worker.
func TestStartReapsStaleSyncStaging(t *testing.T) {
	r := newRig(t)
	stale := filepath.Join(r.workDir, "jobs", "999")
	if err := os.MkdirAll(stale, 0o700); err != nil {
		t.Fatalf("mkdir stale staging: %v", err)
	}
	if err := os.WriteFile(filepath.Join(stale, "target.wav"), []byte("wav"), 0o600); err != nil {
		t.Fatalf("write stale file: %v", err)
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatalf("age stale staging: %v", err)
	}

	w := newWorker(t, r, &fakeExecutor{}, &fakeMuxer{}, &fakeRescanner{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.Start(ctx)
	w.Stop()

	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale sync staging not reaped (stat err = %v)", err)
	}
}

func TestNewRejectsIncompleteDependencies(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "data"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ok := Dependencies{
		Store: st, Executor: &fakeExecutor{}, Muxer: &fakeMuxer{},
		Rescanner: &fakeRescanner{}, WorkDir: "/tmp/work",
	}
	cases := []struct {
		name string
		mut  func(*Dependencies)
		want error
	}{
		{"no work dir", func(d *Dependencies) { d.WorkDir = " " }, ErrNoWorkDir},
		{"no store", func(d *Dependencies) { d.Store = nil }, ErrNoStore},
		{"no executor", func(d *Dependencies) { d.Executor = nil }, ErrNoExecutor},
		{"no muxer", func(d *Dependencies) { d.Muxer = nil }, ErrNoMuxer},
		{"no rescanner", func(d *Dependencies) { d.Rescanner = nil }, ErrNoRescanner},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := ok
			tc.mut(&d)
			if _, err := New(d); !errors.Is(err, tc.want) {
				t.Fatalf("New err = %v, want %v", err, tc.want)
			}
		})
	}
}

func setStoragePaths(t *testing.T, s *settings.Store, paths settings.StoragePaths) {
	t.Helper()
	raw, err := json.Marshal(paths)
	if err != nil {
		t.Fatalf("marshal storage.paths: %v", err)
	}
	if err := s.Set(context.Background(), settings.KeyStoragePaths, raw); err != nil {
		t.Fatalf("set storage.paths: %v", err)
	}
}

func setMuxOptions(t *testing.T, s *settings.Store, opts settings.MuxOptions) {
	t.Helper()
	raw, err := json.Marshal(opts)
	if err != nil {
		t.Fatalf("marshal mux.options: %v", err)
	}
	if err := s.Set(context.Background(), settings.KeyMuxOptions, raw); err != nil {
		t.Fatalf("set mux.options: %v", err)
	}
}

// TestProcessOnceSeparateModeSkipsRescanAndRecordsOutputPath covers ADR-0011:
// the worker resolves storage.paths.output_dir, passes it to the muxer, skips
// the arr rescan (the library file is untouched) and stores the final path on
// the job so GET /api/sync/jobs can show it.
func TestProcessOnceSeparateModeSkipsRescanAndRecordsOutputPath(t *testing.T) {
	r := newRig(t)
	outDir := filepath.Join(t.TempDir(), "output")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatalf("mkdir output: %v", err)
	}
	resolvedOut, err := filepath.EvalSymlinks(outDir)
	if err != nil {
		t.Fatalf("resolve output: %v", err)
	}
	vaultDir := filepath.Join(filepath.Dir(outDir), "vault")
	if err := os.MkdirAll(vaultDir, 0o755); err != nil {
		t.Fatalf("mkdir vault: %v", err)
	}
	setStoragePaths(t, r.settings, settings.StoragePaths{
		WorkDir: r.workDir, VaultDir: vaultDir, OutputDir: outDir,
	})
	setMuxOptions(t, r.settings, settings.MuxOptions{
		OutputMode:  settings.MuxOutputSeparate,
		ProcessMode: settings.MuxProcessAutomatic,
	})

	jobID := r.newJob(t)
	r.stage(t, jobID)
	dest := filepath.Join(resolvedOut, "Movie (2020) [ArcA310].dubarr.mkv")
	mx := &fakeMuxer{result: mux.Result{OutputPath: dest}}
	rs := &fakeRescanner{}
	w := newWorker(t, r, &fakeExecutor{report: stableReport()}, mx, rs)

	processPass(t, w)
	if len(mx.jobs) != 1 {
		t.Fatalf("Mux calls = %d, want 1", len(mx.jobs))
	}
	if got := mx.jobs[0].OutputMode; got != settings.MuxOutputSeparate {
		t.Errorf("mux output mode = %q, want separate", got)
	}
	if got := mx.jobs[0].OutputDir; got != resolvedOut {
		t.Errorf("mux output dir = %q, want %q", got, resolvedOut)
	}
	if len(rs.rows) != 0 {
		t.Errorf("rescan ran in separate mode: %+v", rs.rows)
	}
	rec, ok, err := r.store.SyncJobByID(context.Background(), jobID)
	if err != nil || !ok {
		t.Fatalf("SyncJobByID = %v/%v", ok, err)
	}
	if rec.Status != store.SyncJobCompleted {
		t.Errorf("status = %q, want completed", rec.Status)
	}
	if rec.OutputPath != dest {
		t.Errorf("output_path = %q, want %q", rec.OutputPath, dest)
	}
}

// TestProcessOnceSeparateModeRejectsVaultOutputDir is the worker-side ADR-0002
// guard: a settings row edited straight in SQLite cannot make the muxer write
// into the Audio Vault.
func TestProcessOnceSeparateModeRejectsVaultOutputDir(t *testing.T) {
	r := newRig(t)
	setStoragePaths(t, r.settings, settings.StoragePaths{
		WorkDir: r.workDir, VaultDir: filepath.Join(t.TempDir(), "vault"), OutputDir: "",
	})
	// Bypass settings.Set so the worker's own guard is what rejects the row,
	// mimicking a settings row edited directly in SQLite.
	vaultDir := filepath.Join(t.TempDir(), "vault2")
	outDir := filepath.Join(vaultDir, "deliver")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	raw, err := json.Marshal(settings.StoragePaths{
		WorkDir: r.workDir, VaultDir: vaultDir, OutputDir: outDir,
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if _, err := r.store.DB.Exec(
		`UPDATE settings SET value = ? WHERE key = ?`, string(raw), settings.KeyStoragePaths,
	); err != nil {
		t.Fatalf("write storage.paths row: %v", err)
	}
	setMuxOptions(t, r.settings, settings.MuxOptions{
		OutputMode:  settings.MuxOutputSeparate,
		ProcessMode: settings.MuxProcessAutomatic,
	})

	jobID := r.newJob(t)
	r.stage(t, jobID)
	mx := &fakeMuxer{}
	w := newWorker(t, r, &fakeExecutor{report: stableReport()}, mx, &fakeRescanner{})

	processPass(t, w)
	if len(mx.jobs) != 0 {
		t.Fatalf("Mux ran with an output dir inside the vault: %+v", mx.jobs)
	}
	rec, _, _ := r.store.SyncJobByID(context.Background(), jobID)
	if rec.Status != store.SyncJobFailed || !strings.Contains(rec.ErrorMessage, "vault") {
		t.Errorf("status/message = %q/%q, want failed mentioning vault", rec.Status, rec.ErrorMessage)
	}
}

// TestProcessOnceSeparateModeRejectsWatchOutputDir is the worker-side #513
// guard: a settings row edited straight in SQLite cannot make the muxer write
// inside the watch tree, where the scanner would re-ingest dubarr's own output
// as a new source. Settings refuses this lexically on save; this is the
// canonical (EvalSymlinks) repeat at mux time, so a symlink on either side must
// not slip past the comparison.
func TestProcessOnceSeparateModeRejectsWatchOutputDir(t *testing.T) {
	cases := []struct {
		name string
		// paths returns the watch_dir and output_dir to store.
		paths func(t *testing.T) (string, string)
	}{
		{
			name: "output dir inside the watch tree",
			paths: func(t *testing.T) (string, string) {
				watchDir := t.TempDir()
				outDir := filepath.Join(watchDir, "deliver")
				if err := os.MkdirAll(outDir, 0o755); err != nil {
					t.Fatalf("mkdir: %v", err)
				}
				return watchDir, outDir
			},
		},
		{
			name: "watch_dir is a symlink to the real tree",
			paths: func(t *testing.T) (string, string) {
				realWatch := t.TempDir()
				outDir := filepath.Join(realWatch, "deliver")
				if err := os.MkdirAll(outDir, 0o755); err != nil {
					t.Fatalf("mkdir: %v", err)
				}
				link := filepath.Join(t.TempDir(), "watch-link")
				if err := os.Symlink(realWatch, link); err != nil {
					t.Fatalf("symlink: %v", err)
				}
				return link, outDir
			},
		},
		{
			name: "output_dir is a symlink into the real watch tree",
			paths: func(t *testing.T) (string, string) {
				watchDir := t.TempDir()
				realOut := filepath.Join(watchDir, "deliver")
				if err := os.MkdirAll(realOut, 0o755); err != nil {
					t.Fatalf("mkdir: %v", err)
				}
				link := filepath.Join(t.TempDir(), "output-link")
				if err := os.Symlink(realOut, link); err != nil {
					t.Fatalf("symlink: %v", err)
				}
				return watchDir, link
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			watchDir, outDir := tc.paths(t)
			// Bypass settings.Set so the worker's own guard is what rejects the
			// row, mimicking a settings row edited directly in SQLite.
			raw, err := json.Marshal(settings.StoragePaths{
				WatchDir: watchDir, WorkDir: r.workDir,
				VaultDir: filepath.Join(t.TempDir(), "vault"), OutputDir: outDir,
			})
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			if _, err := r.store.DB.Exec(
				`UPDATE settings SET value = ? WHERE key = ?`, string(raw), settings.KeyStoragePaths,
			); err != nil {
				t.Fatalf("write storage.paths row: %v", err)
			}
			setMuxOptions(t, r.settings, settings.MuxOptions{
				OutputMode:  settings.MuxOutputSeparate,
				ProcessMode: settings.MuxProcessAutomatic,
			})

			jobID := r.newJob(t)
			r.stage(t, jobID)
			mx := &fakeMuxer{}
			w := newWorker(t, r, &fakeExecutor{report: stableReport()}, mx, &fakeRescanner{})

			processPass(t, w)
			if len(mx.jobs) != 0 {
				t.Fatalf("Mux ran with an output dir inside the watch tree: %+v", mx.jobs)
			}
			rec, _, _ := r.store.SyncJobByID(context.Background(), jobID)
			if rec.Status != store.SyncJobFailed || !strings.Contains(rec.ErrorMessage, "watch") {
				t.Errorf("status/message = %q/%q, want failed mentioning the watch folder", rec.Status, rec.ErrorMessage)
			}
		})
	}
}

// TestProcessOnceSeparateModeRequiresExistingOutputDir fails before mux when
// the configured directory is missing or unset.
func TestProcessOnceSeparateModeRequiresExistingOutputDir(t *testing.T) {
	cases := []struct {
		name string
		dir  string
	}{
		{name: "missing directory", dir: "/definitely/not/here"},
		{name: "unset output dir", dir: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			setStoragePaths(t, r.settings, settings.StoragePaths{
				WorkDir: r.workDir, VaultDir: filepath.Join(t.TempDir(), "vault"), OutputDir: tc.dir,
			})
			setMuxOptions(t, r.settings, settings.MuxOptions{
				OutputMode:  settings.MuxOutputSeparate,
				ProcessMode: settings.MuxProcessAutomatic,
			})
			jobID := r.newJob(t)
			r.stage(t, jobID)
			mx := &fakeMuxer{}
			w := newWorker(t, r, &fakeExecutor{report: stableReport()}, mx, &fakeRescanner{})

			processPass(t, w)
			if len(mx.jobs) != 0 {
				t.Fatalf("Mux ran without a usable output dir: %+v", mx.jobs)
			}
			rec, _, _ := r.store.SyncJobByID(context.Background(), jobID)
			if rec.Status != store.SyncJobFailed {
				t.Errorf("status = %q, want failed", rec.Status)
			}
		})
	}
}

// fakeTranscoder records the pre-flight checks and encodes the worker asks for.
type fakeTranscoder struct {
	available map[string]bool
	probes    []string
	requests  []transcode.Request
	// segments is the Segments slice of each call, recorded separately so a
	// test reads "was this a segmented render?" without unpacking the request.
	segments [][]transcode.Segment
	err      error
	// trimmedMS is what Transcode reports as Result.TrimmedMS (the cut its
	// single pass folded in); durationMS is the measured length of the final
	// copy (#536).
	trimmedMS  int64
	durationMS int64
	// trimRequests records TrimCopy calls; trimResult (when set) is their
	// answer, otherwise TrimCopy returns the input untouched — today's path for
	// a dub that already fits.
	trimRequests []transcode.TrimRequest
	trimResult   *transcode.TrimResult
	trimErr      error
}

func (f *fakeTranscoder) EncoderAvailable(_ context.Context, encoder string) (bool, string) {
	f.probes = append(f.probes, encoder)
	if f.available == nil {
		return true, ""
	}
	ok := f.available[encoder]
	if !ok {
		return false, "encoder not found"
	}
	return true, ""
}

func (f *fakeTranscoder) Transcode(_ context.Context, req transcode.Request) (transcode.Result, error) {
	f.requests = append(f.requests, req)
	f.segments = append(f.segments, req.Segments)
	if f.err != nil {
		return transcode.Result{}, f.err
	}
	return transcode.Result{
		Path: req.Output, Codec: req.Plan.Codec,
		Channels: req.Plan.Channels, BitrateBPS: req.Plan.BitrateBPS,
		DurationMS: f.durationMS, TrimmedMS: f.trimmedMS,
	}, nil
}

func (f *fakeTranscoder) TrimCopy(_ context.Context, req transcode.TrimRequest) (transcode.TrimResult, error) {
	f.trimRequests = append(f.trimRequests, req)
	if f.trimErr != nil {
		return transcode.TrimResult{}, f.trimErr
	}
	if f.trimResult != nil {
		return *f.trimResult, nil
	}
	return transcode.TrimResult{Path: req.Input, Trimmed: false}, nil
}

func setAudioRules(t *testing.T, r *rig, body string) {
	t.Helper()
	if err := r.settings.Set(context.Background(), settings.KeyAudioOptions, json.RawMessage(body)); err != nil {
		t.Fatalf("set audio.options: %v", err)
	}
}

// TestProcessOnceAppliesTranscodeRule pins the ADR-0010 job path: the first
// matching rule encodes the copy in the temp folder (never the vault file), and
// the mux receives the encoded .mka instead of the staged original.
func TestProcessOnceAppliesTranscodeRule(t *testing.T) {
	r := newRig(t)
	setAudioRules(t, r, `{"rules":[
		{"enabled":false,"when":{},"then":{"codec":"flac"}},
		{"enabled":true,"when":{"source_codecs":["pcm_s16le"],"lang_iso2":"pl"},"then":{"codec":"opus","bitrate_bps":96000,"channels":2}}
	]}`)
	jobID := r.newJob(t)
	staged := r.stage(t, jobID)

	vaultPath := filepath.Join(filepath.Dir(r.target), "track.pl.mka")
	before, err := os.ReadFile(vaultPath)
	if err != nil {
		t.Fatalf("read vault track: %v", err)
	}

	mx := &fakeMuxer{}
	tr := &fakeTranscoder{}
	w := newWorker(t, r, &fakeExecutor{report: stableReport()}, mx, &fakeRescanner{})
	w.transcoder = tr

	processPass(t, w)
	// One probe per step: the analysis checks the rule's encoder before it
	// spends an analysis, and the mux step re-checks it because the plan is
	// rebuilt from the persisted report and the settings may have changed
	// while the job waited at ready_for_review.
	if len(tr.probes) != 2 || tr.probes[0] != "libopus" || tr.probes[1] != "libopus" {
		t.Fatalf("encoder probes = %v, want [libopus libopus]", tr.probes)
	}
	if len(tr.requests) != 1 {
		t.Fatalf("transcode requests = %d, want 1", len(tr.requests))
	}
	req := tr.requests[0]
	if req.Input != staged {
		t.Fatalf("transcode input = %q, want staged copy %q", req.Input, staged)
	}
	if req.Plan.RuleIndex != 1 || req.Plan.Codec != "opus" || req.Plan.Channels != 2 || req.Plan.BitrateBPS != 96000 {
		t.Fatalf("plan = %+v, want rule 1 opus stereo 96k", req.Plan)
	}
	if req.SourceChannels != 2 || req.SourceDurationMS != 0 || req.LangISO2 != "pl" {
		t.Fatalf("source metadata = %+v", req)
	}
	if got, want := req.Output, filepath.Join(filepath.Dir(staged), "audio.transcoded.mka"); got != want {
		t.Fatalf("transcode output = %q, want %q", got, want)
	}
	if len(mx.jobs) != 1 || mx.jobs[0].AudioPath != req.Output {
		t.Fatalf("mux audio = %+v, want the encoded track", mx.jobs)
	}
	// The vault row's file is not an input and must stay byte-identical.
	after, err := os.ReadFile(vaultPath)
	if err != nil {
		t.Fatalf("re-read vault track: %v", err)
	}
	if string(before) != string(after) {
		t.Fatal("vault track content changed during the job")
	}
	rec, _, _ := r.store.SyncJobByID(context.Background(), jobID)
	if rec.Status != store.SyncJobCompleted {
		t.Fatalf("status = %q (%s), want completed", rec.Status, rec.ErrorMessage)
	}
}

// TestProcessOnceWithoutRulesKeepsStagedCopy covers both legacy shapes: an
// absent section and an explicit empty list must mean "no transcode".
func TestProcessOnceWithoutRulesKeepsStagedCopy(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string // empty means: delete the row entirely
	}{
		{"absent section", ""},
		{"explicit empty rules", `{"rules":[]}`},
		{"legacy object without rules", `{}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			if tc.body == "" {
				if _, err := r.store.DB.Exec(`DELETE FROM settings WHERE key = ?`, settings.KeyAudioOptions); err != nil {
					t.Fatalf("delete audio.options: %v", err)
				}
			} else {
				setAudioRules(t, r, tc.body)
			}
			jobID := r.newJob(t)
			staged := r.stage(t, jobID)

			mx := &fakeMuxer{}
			tr := &fakeTranscoder{}
			w := newWorker(t, r, &fakeExecutor{report: stableReport()}, mx, &fakeRescanner{})
			w.transcoder = tr

			processPass(t, w)
			if len(tr.probes) != 0 || len(tr.requests) != 0 {
				t.Fatalf("transcoder used without rules: probes=%v requests=%d", tr.probes, len(tr.requests))
			}
			if len(mx.jobs) != 1 || mx.jobs[0].AudioPath != staged {
				t.Fatalf("mux audio = %+v, want the untouched staged copy", mx.jobs)
			}
		})
	}
}

// TestProcessOnceMissingEncoderFailsBeforeExecute proves a missing encoder is a
// pre-flight error: no analysis, no staging, no mux.
func TestProcessOnceMissingEncoderFailsBeforeExecute(t *testing.T) {
	r := newRig(t)
	setAudioRules(t, r, `{"rules":[{"enabled":true,"when":{},"then":{"codec":"opus","bitrate_bps":96000}}]}`)
	jobID := r.newJob(t)

	ex := &fakeExecutor{report: stableReport()}
	mx := &fakeMuxer{}
	tr := &fakeTranscoder{available: map[string]bool{"libopus": false}}
	w := newWorker(t, r, ex, mx, &fakeRescanner{})
	w.transcoder = tr

	processPass(t, w)
	if len(ex.calls) != 0 || len(mx.jobs) != 0 || len(tr.requests) != 0 {
		t.Fatalf("work happened without the encoder: exec=%v mux=%d transcode=%d", ex.calls, len(mx.jobs), len(tr.requests))
	}
	rec, _, _ := r.store.SyncJobByID(context.Background(), jobID)
	if rec.Status != store.SyncJobFailed {
		t.Fatalf("status = %q, want failed", rec.Status)
	}
	if !strings.Contains(rec.ErrorMessage, "libopus") {
		t.Fatalf("error message %q does not name the missing encoder", rec.ErrorMessage)
	}
}

// TestProcessOnceTranscodeVerificationFailureFailsJob proves a mismatch is a
// hard job failure and never reaches mux.
func TestProcessOnceTranscodeVerificationFailureFailsJob(t *testing.T) {
	r := newRig(t)
	setAudioRules(t, r, `{"rules":[{"enabled":true,"when":{"channel_count":2},"then":{"codec":"aac","bitrate_bps":128000}}]}`)
	jobID := r.newJob(t)
	r.stage(t, jobID)

	mx := &fakeMuxer{}
	tr := &fakeTranscoder{err: transcode.ErrVerify}
	w := newWorker(t, r, &fakeExecutor{report: stableReport()}, mx, &fakeRescanner{})
	w.transcoder = tr

	processPass(t, w)
	if len(mx.jobs) != 0 {
		t.Fatalf("mux ran after a failed encode: %+v", mx.jobs)
	}
	rec, _, _ := r.store.SyncJobByID(context.Background(), jobID)
	if rec.Status != store.SyncJobFailed || !strings.Contains(rec.ErrorMessage, "verification") {
		t.Fatalf("job = %q / %q, want a verification failure", rec.Status, rec.ErrorMessage)
	}
	if _, err := os.Stat(filepath.Join(r.workDir, "jobs", strconv.FormatInt(jobID, 10))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staging should be cleaned after a failure: %v", err)
	}
}

// TestProcessOnceContainerRefusalIsTerminalFailure pins the failure policy for
// mux.ErrUnsupportedContainer: a target or destination that is not Matroska is
// a terminal `failed` status whose message names the container, and the job is
// never retried (one executor call, one mux attempt, no queued row left).
func TestProcessOnceContainerRefusalIsTerminalFailure(t *testing.T) {
	r := newRig(t)
	jobID := r.newJob(t)
	audio := r.stage(t, jobID)

	ex := &fakeExecutor{report: stableReport()}
	mx := &fakeMuxer{err: fmt.Errorf("%w: %s is not a Matroska container (.mkv or .mka)",
		mux.ErrUnsupportedContainer, r.target)}
	w := newWorker(t, r, ex, mx, &fakeRescanner{})

	processPass(t, w)
	if len(ex.calls) != 1 {
		t.Fatalf("executor called %d times, want exactly 1 (no retry)", len(ex.calls))
	}
	if len(mx.jobs) != 1 {
		t.Fatalf("Mux called %d times, want exactly 1 (no retry)", len(mx.jobs))
	}
	rec, _, _ := r.store.SyncJobByID(context.Background(), jobID)
	if rec.Status != store.SyncJobFailed {
		t.Fatalf("status = %q, want %q", rec.Status, store.SyncJobFailed)
	}
	if !strings.Contains(rec.ErrorMessage, "container") {
		t.Fatalf("error_message = %q, want it to mention the container", rec.ErrorMessage)
	}
	if _, err := os.Stat(filepath.Dir(audio)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staging should be cleaned after a terminal failure: %v", err)
	}

	// Terminal means the row is not requeued: a second pass finds no work.
	processPass(t, w)
	if len(ex.calls) != 1 || len(mx.jobs) != 1 {
		t.Fatalf("job was retried: executor %d, mux %d calls", len(ex.calls), len(mx.jobs))
	}
}

// TestProcessOnceTargetChangedRequeuesJob pins the worker half of ADR-0018: a
// mux that refused to publish because the media manager replaced the target
// mid-run did not fail the job. The row goes back to queued, the requeue is
// reported exactly once and the row is claimed exactly once (a requeued job is
// not claimed twice in the same pass), the drain pass it ran in ends instead of
// immediately re-running it, and a later pass does run it again against the new
// file.
func TestProcessOnceTargetChangedRequeuesJob(t *testing.T) {
	r := newRig(t)
	jobID := r.newJob(t)
	audio := r.stage(t, jobID)

	var logs []string
	ex := &fakeExecutor{report: stableReport()}
	mx := &fakeMuxer{err: fmt.Errorf("%w: %s", mux.ErrTargetChanged, r.target)}
	w := newWorkerLogging(t, r, ex, mx, &fakeRescanner{}, func(format string, args ...any) {
		logs = append(logs, fmt.Sprintf(format, args...))
	})

	// One drain pass: the requeued job must not be picked up again inside it.
	w.drain(context.Background())

	if len(ex.calls) != 1 || len(mx.jobs) != 1 {
		t.Fatalf("executor %d, mux %d calls in one drain pass, want one each", len(ex.calls), len(mx.jobs))
	}
	rec, _, err := r.store.SyncJobByID(context.Background(), jobID)
	if err != nil {
		t.Fatalf("SyncJobByID: %v", err)
	}
	if rec.Status != store.SyncJobQueued {
		t.Fatalf("status = %q, want %q (a changed target must not fail the job)", rec.Status, store.SyncJobQueued)
	}
	if rec.ErrorMessage != "" {
		t.Fatalf("error_message = %q, want it cleared", rec.ErrorMessage)
	}
	// Count by message, not by total: the claim is an info line of its own
	// (U1.6), so the property here is that the requeue is reported exactly
	// once and the row was claimed exactly once — a requeued job must not be
	// claimed twice in the same pass.
	var claimed, requeued int
	for _, line := range logs {
		if strings.Contains(line, fmt.Sprintf("job %d claimed", jobID)) {
			claimed++
		}
		if strings.Contains(line, fmt.Sprintf("job %d target changed", jobID)) && strings.Contains(line, "requeued") {
			requeued++
		}
	}
	if requeued != 1 {
		t.Fatalf("requeue log lines = %d in %v, want exactly one explaining the changed target and the requeue", requeued, logs)
	}
	if claimed != 1 {
		t.Fatalf("claimed log lines = %d in %v, want exactly one (a requeued job must not be claimed twice)", claimed, logs)
	}
	// Issue #23: the staging goes with the pass; the next attempt re-stages.
	if _, err := os.Stat(filepath.Dir(audio)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staging should be cleaned after a requeue: %v", err)
	}

	// A later pass does run it again: the fake executor does not re-stage, so
	// recreate what Execute would have left behind. A one-shot ProcessOnce
	// reports the requeued job as processed: this call did run it, and the row
	// is simply queued again for a later pass.
	r.stage(t, jobID)
	processPass(t, w)
	if len(ex.calls) != 2 || len(mx.jobs) != 2 {
		t.Fatalf("executor %d, mux %d calls, want the job to run again in a later pass", len(ex.calls), len(mx.jobs))
	}
}

// scriptedMuxer fails the job ids in errs (mapping them to a mux sentinel) and
// publishes everything else, so one drain pass can cover a mixed queue.
type scriptedMuxer struct {
	jobs []mux.Job
	errs map[int64]error
}

func (f *scriptedMuxer) Mux(_ context.Context, job mux.Job) (mux.Result, error) {
	f.jobs = append(f.jobs, job)
	if err, ok := f.errs[job.ID]; ok {
		return mux.Result{}, err
	}
	return mux.Result{OutputPath: job.TargetPath}, nil
}

func (f *scriptedMuxer) FilmDurationMS(context.Context, string) (int64, error) {
	return 0, nil
}

func (f *scriptedMuxer) VideoFrameRate(context.Context, string) (float64, error) {
	return 0, nil
}

func (f *scriptedMuxer) count(id int64) int {
	n := 0
	for _, job := range f.jobs {
		if job.ID == id {
			n++
		}
	}
	return n
}

// TestDrainSkipsRequeuedJobAndRunsTheJobsBehindIt pins the head-of-line fix: a
// job put back on the queue keeps its low id, so the pass must remember it as
// visited and carry on with the next queued job. Without the exclusion the
// requeued row is selected first on every iteration and the job behind it
// waits a whole interval - and, with repeated churn, starves.
func TestDrainSkipsRequeuedJobAndRunsTheJobsBehindIt(t *testing.T) {
	r := newRig(t)
	requeuedID := r.newJob(t)
	r.stage(t, requeuedID)
	laterID := r.newJob(t)
	r.stage(t, laterID)

	ex := &fakeExecutor{report: stableReport()}
	mx := &scriptedMuxer{errs: map[int64]error{
		requeuedID: fmt.Errorf("%w: %s", mux.ErrTargetChanged, r.target),
	}}
	w := newWorker(t, r, ex, mx, &fakeRescanner{})

	w.drain(context.Background())

	if got := mx.count(requeuedID); got != 1 {
		t.Fatalf("requeued job muxed %d times in one pass, want exactly 1", got)
	}
	if got := mx.count(laterID); got != 1 {
		t.Fatalf("job behind the requeued one muxed %d times in one pass, want exactly 1 (it must not be starved)", got)
	}
	if len(ex.calls) != 2 {
		t.Fatalf("executor calls = %v, want both jobs", ex.calls)
	}

	rec, _, err := r.store.SyncJobByID(context.Background(), requeuedID)
	if err != nil {
		t.Fatalf("SyncJobByID(requeued): %v", err)
	}
	if rec.Status != store.SyncJobQueued {
		t.Fatalf("requeued job status = %q, want %q", rec.Status, store.SyncJobQueued)
	}
	rec, _, err = r.store.SyncJobByID(context.Background(), laterID)
	if err != nil {
		t.Fatalf("SyncJobByID(later): %v", err)
	}
	if rec.Status != store.SyncJobCompleted {
		t.Fatalf("later job status = %q, want %q", rec.Status, store.SyncJobCompleted)
	}

	// The pass ended on an empty unvisited set, not by re-running anything: a
	// fresh pass (visited starts empty) still selects the requeued row.
	r.stage(t, requeuedID)
	processPass(t, w)
	if got := mx.count(requeuedID); got != 2 {
		t.Fatalf("requeued job muxed %d times over two passes, want 2", got)
	}
}

// TestDrainDoesNotReanalyseAJobRequeuedFromAPreviousPass covers the case the
// head-of-line test cannot: the row was parked with a report in an earlier pass,
// so the pass that muxes it has only the mux step in visited. A target-changed
// requeue must spend its analysis too; otherwise the same drain re-analyses the
// job it just muxed.
func TestDrainDoesNotReanalyseAJobRequeuedFromAPreviousPass(t *testing.T) {
	r := newRig(t)
	setManualMux(t, r)
	jobID := r.newJob(t)
	parkForMux(t, r, jobID, stableReport())
	if rec := jobRec(t, r, jobID); rec.Status != store.SyncJobReadyForReview {
		t.Fatalf("status after the parking pass = %q, want ready_for_review", rec.Status)
	}

	if err := r.store.RequestSyncJobMux(context.Background(), jobID); err != nil {
		t.Fatalf("RequestSyncJobMux: %v", err)
	}
	ex := &fakeExecutor{report: stableReport()}
	mx := &scriptedMuxer{errs: map[int64]error{
		jobID: fmt.Errorf("%w: %s", mux.ErrTargetChanged, r.target),
	}}
	w := newWorker(t, r, ex, mx, &fakeRescanner{})
	w.drain(context.Background())

	if len(ex.calls) != 0 {
		t.Fatalf("executor calls = %v, want none in the mux pass", ex.calls)
	}
	if got := mx.count(jobID); got != 1 {
		t.Fatalf("requeued job muxed %d times in one pass, want 1", got)
	}
	if rec := jobRec(t, r, jobID); rec.Status != store.SyncJobQueued {
		t.Fatalf("requeued status = %q, want queued", rec.Status)
	}
}

// driftReport is the analysis of a clean frame-rate drift: the offsets ramp at
// 40.96 ms/s (a 25.000 fps dub against a 23.976 fps target) from an intercept of
// -340 ms, and the tempo factor that removes it is 1 - 40.96/1000 = 0.95904 —
// below 1, because the dub runs fast and has to be slowed. The median of the
// ramp is nowhere near the intercept, which is what makes the
// intercept-as-offset assertion bite.
func driftReport() analyze.Report {
	const (
		intercept = -340.0
		slope     = 40.96
	)
	positions := []float64{60, 150, 240, 330, 420, 510}
	offsets := make([]float64, len(positions))
	for i, p := range positions {
		offsets[i] = intercept + slope*p
	}
	return analyze.Report{
		Verdict:        analyze.VerdictDrifting,
		Classification: analyze.ClassificationDrifting,
		SyncMethod:     "same_lang_reference",
		OffsetsMS:      offsets,
		Fit: &analyze.LineFit{
			SlopeMSPerSec: slope,
			InterceptMS:   intercept,
			R2:            1,
			Points:        len(positions),
			Shape:         analyze.ShapeDrift,
			TempoFactor:   0.95904,
		},
	}
}

// TestMuxableReport pins what the worker may publish: ok/stable as before, and
// a drifting report only when the trend is a clean drift the worker has
// actually compensated. A cut, or a drift this worker did not fix, is review.
func TestMuxableReport(t *testing.T) {
	cases := []struct {
		name   string
		report analyze.Report
		want   bool
	}{
		{"ok", analyze.Report{Verdict: analyze.VerdictOK}, true},
		{"stable classification", analyze.Report{Verdict: analyze.ClassificationStable}, true},
		{"drifting without a fit", analyze.Report{Verdict: analyze.VerdictDrifting}, false},
		{"drifting with a cut", analyze.Report{
			Verdict: analyze.VerdictDrifting,
			Fit:     &analyze.LineFit{Shape: analyze.ShapeCut},
		}, false},
		{"drifting with a compensated drift", analyze.Report{
			Verdict: analyze.VerdictDrifting,
			Fit:     &analyze.LineFit{Shape: analyze.ShapeDrift, TempoFactor: 0.95904, TempoApplied: true},
		}, true},
		{"drifting with an uncompensated drift", analyze.Report{
			Verdict: analyze.VerdictDrifting,
			Fit:     &analyze.LineFit{Shape: analyze.ShapeDrift, TempoFactor: 0.95904},
		}, false},
		// #312: a rate the engine suspects but could not confirm is never
		// publishable, even when a stale report claims a tempo was applied.
		{"drifting with a rate suspect", analyze.Report{
			Verdict: analyze.VerdictDrifting,
			Fit: &analyze.LineFit{Shape: analyze.ShapeDrift, TempoFactor: 0.95904,
				TempoApplied: true, RateSuspect: true},
		}, false},
		{"unreliable with a compensated drift", analyze.Report{
			Verdict: analyze.VerdictUnreliable,
			Fit:     &analyze.LineFit{Shape: analyze.ShapeDrift, TempoApplied: true},
		}, false},
		// #84: an accepted cut is muxable because the worker renders it with
		// per-segment offsets — the ok verdict alone would already let it
		// through, and this case pins that the piecewise shape does not turn
		// it into a review.
		{"ok with an accepted two-segment cut", analyze.Report{
			Verdict:        analyze.VerdictOK,
			Classification: analyze.ClassificationPiecewise,
			Piecewise:      &analyze.Piecewise{Segments: twoSegments()},
		}, true},
		// An accepted plan with a single segment is the ordinary constant-offset
		// job (no render), so it is judged exactly as before.
		{"ok with an accepted one-segment plan", analyze.Report{
			Verdict:   analyze.VerdictOK,
			Piecewise: &analyze.Piecewise{Segments: []analyze.Segment{{StartSec: 0, EndSec: 2400, OffsetMS: 1205}}},
		}, true},
		// A rejection is never published, whatever the verdict says: the whole
		// point of the rejection is that a human looks at the cut instead of
		// trusting a boundary the analysis could not locate (D5).
		{"ok with a rejected piecewise plan", analyze.Report{
			Verdict: analyze.VerdictOK,
			Piecewise: &analyze.Piecewise{
				Segments:       []analyze.Segment{{StartSec: 0, EndSec: 2400, OffsetMS: 1205}},
				RejectedReason: "boundary at 1500 s is not confident enough",
			},
		}, false},
		{"drifting with a rejected piecewise plan", analyze.Report{
			Verdict: analyze.VerdictDrifting,
			Piecewise: &analyze.Piecewise{
				Segments:       []analyze.Segment{{StartSec: 0, EndSec: 2400, OffsetMS: 1205}},
				RejectedReason: "the timeline is a single offset",
			},
		}, false},
		// An accepted cut the worker did not render (the verdict is not ok, so
		// the switch never cut it) must not slip through on the piecewise shape.
		{"drifting with an accepted cut that was not rendered", analyze.Report{
			Verdict:   analyze.VerdictDrifting,
			Piecewise: &analyze.Piecewise{Segments: twoSegments()},
		}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := muxableReport(tc.report); got != tc.want {
				t.Fatalf("muxableReport(%q, fit %+v) = %v, want %v",
					tc.report.Verdict, tc.report.Fit, got, tc.want)
			}
		})
	}
}

// TestReviewableReport pins which unmuxable reports park for a human hint
// instead of failing (ADR-0030): a low-confidence verdict with at least one
// measured offset. A rejected piecewise plan and a report with no offsets are
// never reviewable, because a timing hint cannot fix either.
func TestReviewableReport(t *testing.T) {
	cases := []struct {
		name   string
		report analyze.Report
		want   bool
	}{
		{"drifting with offsets", analyze.Report{
			Verdict: analyze.VerdictDrifting, OffsetsMS: []float64{1200},
		}, true},
		{"unreliable with offsets", analyze.Report{
			Verdict: analyze.VerdictUnreliable, OffsetsMS: []float64{1200, 1210},
		}, true},
		{"out of range with offsets", analyze.Report{
			Verdict: analyze.VerdictOutOfRange, OffsetsMS: []float64{250000},
		}, true},
		{"ok is not reviewable", analyze.Report{
			Verdict: analyze.VerdictOK, OffsetsMS: []float64{1200},
		}, false},
		{"drifting with no offsets", analyze.Report{Verdict: analyze.VerdictDrifting}, false},
		{"unreliable with no offsets", analyze.Report{Verdict: analyze.VerdictUnreliable}, false},
		{"empty verdict with offsets", analyze.Report{OffsetsMS: []float64{1200}}, false},
		{"drifting with a rejected piecewise plan", analyze.Report{
			Verdict:   analyze.VerdictDrifting,
			OffsetsMS: []float64{1200},
			Piecewise: &analyze.Piecewise{
				Segments:       []analyze.Segment{{StartSec: 0, EndSec: 2400, OffsetMS: 1205}},
				RejectedReason: "boundary at 1500 s is not confident enough",
			},
		}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := reviewableReport(tc.report); got != tc.want {
				t.Fatalf("reviewableReport(%q, offsets %d) = %v, want %v",
					tc.report.Verdict, len(tc.report.OffsetsMS), got, tc.want)
			}
		})
	}
}

// TestHintedJobMuxesInManualModeAtTheReportedOffset is the durable-intent path
// (ADR-0030): a parked job with a hint muxes in Manual mode without a request
// marker, at the report's offset rather than the hint's, and manual_offset_ms
// stays unused. A parked job with no hint still waits.
func TestHintedJobMuxesInManualModeAtTheReportedOffset(t *testing.T) {
	r := newRig(t)
	setManualMux(t, r)

	hintedID := r.newJob(t)
	waitingID := r.newJob(t)

	report := stableReport()
	report.OffsetsMS = []float64{1234}
	// Both jobs carry a recorded, muxable report; Manual mode starts neither
	// mux without a marker or a hint.
	parkForMux(t, r, hintedID, report)
	parkForMux(t, r, waitingID, report)
	// parkForMux records its own probe offset; this test pins the report's
	// median instead, so put it on the row the mux reads.
	if _, err := r.store.DB.Exec(
		`UPDATE sync_mux_jobs SET calculated_offset_ms = 1234 WHERE id = ?`, hintedID); err != nil {
		t.Fatalf("set calculated offset: %v", err)
	}

	// The hint is durable intent: +9999 ms here, never the published offset.
	if _, err := r.store.DB.Exec(
		`INSERT INTO sync_hints (sync_job_id, film_time_ms, donor_shift_ms) VALUES (?, 10000, 9999)`,
		hintedID); err != nil {
		t.Fatalf("insert hint: %v", err)
	}

	mx := &fakeMuxer{}
	w := newWorker(t, r, &fakeExecutor{report: report}, mx, &fakeRescanner{})
	processPass(t, w)

	if len(mx.jobs) != 1 || mx.jobs[0].ID != hintedID {
		t.Fatalf("muxed jobs = %+v, want only hinted job %d", mx.jobs, hintedID)
	}
	if got := mx.jobs[0].SyncOffsetMS; got != 1234 {
		t.Fatalf("published offset = %d, want the report's 1234 (never the hint's 9999)", got)
	}
	var manual sql.NullInt64
	if err := r.store.DB.QueryRow(`SELECT manual_offset_ms FROM sync_mux_jobs WHERE id = ?`, hintedID).Scan(&manual); err != nil {
		t.Fatalf("read manual_offset_ms: %v", err)
	}
	if manual.Valid {
		t.Fatalf("manual_offset_ms = %d, want NULL", manual.Int64)
	}
	var donorShift int64
	if err := r.store.DB.QueryRow(`SELECT donor_shift_ms FROM sync_hints WHERE sync_job_id = ?`, hintedID).Scan(&donorShift); err != nil {
		t.Fatalf("read hint: %v", err)
	}
	if donorShift != 9999 {
		t.Fatalf("hint donor_shift_ms = %d, want 9999 (unchanged)", donorShift)
	}
	if _, err := os.Stat(filepath.Join(r.workDir, "jobs", strconv.FormatInt(hintedID, 10))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staging should be cleaned after the mux, stat err = %v", err)
	}
	if rec, _, _ := r.store.SyncJobByID(context.Background(), waitingID); rec.Status != store.SyncJobReadyForReview {
		t.Fatalf("un-hinted job status = %q, want ready_for_review (Manual still waits)", rec.Status)
	}
}

// TestProcessOnceAppliesDriftTempoInOneEncode is #86 end to end at the worker:
// a drifting report with a clean fit is compensated in ONE ffmpeg pass, muxed
// at the intercept scaled by the factor it was stretched with (not the median),
// and the persisted report says so.
func TestProcessOnceAppliesDriftTempoInOneEncode(t *testing.T) {
	r := newRig(t)
	jobID := r.newJob(t)
	staged := r.stage(t, jobID)

	mx := &fakeMuxer{}
	tr := &fakeTranscoder{}
	w := newWorker(t, r, &fakeExecutor{report: driftReport()}, mx, &fakeRescanner{})
	w.transcoder = tr

	processPass(t, w)
	if len(tr.requests) != 1 {
		t.Fatalf("Transcode calls = %d, want exactly 1 (tempo and codec in one pass)", len(tr.requests))
	}
	req := tr.requests[0]
	if req.Input != staged {
		t.Fatalf("transcode input = %q, want the staged copy %q", req.Input, staged)
	}
	if req.Plan.TempoFactor != 0.95904 {
		t.Fatalf("plan tempo factor = %v, want 0.95904", req.Plan.TempoFactor)
	}
	// Direction: the fixture's offsets ramp UP (+40.96 ms/s), so the dub runs
	// fast and the correction must slow it. A factor of 1 + slope/1000 (the
	// sign this slice shipped inverted) would stretch the fast dub further and
	// double the drift instead of removing it.
	fixture := driftReport()
	if fixture.Fit.SlopeMSPerSec <= 0 {
		t.Fatalf("fixture slope = %v, want a positive ramp", fixture.Fit.SlopeMSPerSec)
	}
	if req.Plan.TempoFactor >= 1 || req.Plan.TempoFactor <= 0 {
		t.Fatalf("plan tempo factor = %v for a positive offset slope, want 0 < factor < 1 (slow the fast dub)",
			req.Plan.TempoFactor)
	}
	// No rule is configured, so the tempo-only plan is materialised as FLAC:
	// lossless, so a feature the operator never asked for cannot degrade the
	// dub's audio.
	if req.Plan.Codec != transcode.CodecFLAC {
		t.Fatalf("plan codec = %q, want %q for a tempo-only encode", req.Plan.Codec, transcode.CodecFLAC)
	}
	if req.Plan.RuleIndex != transcode.NoRule {
		t.Fatalf("plan rule index = %d, want %d (no rule produced this encode)", req.Plan.RuleIndex, transcode.NoRule)
	}

	if len(mx.jobs) != 1 {
		t.Fatalf("Mux calls = %d, want 1", len(mx.jobs))
	}
	// The intercept is measured on the uncorrected timeline, and the tempo
	// encode has already stretched that timeline by the factor — so the
	// constant mkvmerge shifts by is intercept/factor, not the raw intercept.
	// A 30 s intercept at 5 ms/s would otherwise leave ~150 ms of shift, well
	// outside the 40 ms stable band.
	if want := int64(math.Round(-340 / 0.95904)); want != -355 {
		t.Fatalf("round(-340/0.95904) = %d, want the fixture's -355", want)
	}
	if got := mx.jobs[0].SyncOffsetMS; got != -355 {
		t.Fatalf("mux offset = %d ms, want round(intercept/tempo_factor) = -355, not the raw intercept -340",
			got)
	}
	if got := mx.jobs[0].AudioPath; got != req.Output {
		t.Fatalf("mux audio = %q, want the encoded track %q", got, req.Output)
	}
	if mx.jobs[0].Report.Fit == nil || !mx.jobs[0].Report.Fit.TempoApplied {
		t.Fatalf("mux report fit = %+v, want tempo_applied true", mx.jobs[0].Report.Fit)
	}

	rec, ok, err := r.store.SyncJobByID(context.Background(), jobID)
	if err != nil || !ok {
		t.Fatalf("SyncJobByID = %v/%v", ok, err)
	}
	if rec.Status != store.SyncJobCompleted {
		t.Fatalf("status = %q (%s), want completed", rec.Status, rec.ErrorMessage)
	}
	// The persisted offset is the one the job actually muxed with, so it is the
	// scaled residual too — the Sync page's "applied offset" badge reads it,
	// and reporting the raw intercept there would disagree with the mux.
	if rec.CalculatedOffsetMS != -355 {
		t.Fatalf("calculated_offset_ms = %d, want round(intercept/tempo_factor) = -355", rec.CalculatedOffsetMS)
	}
	var stored analyze.Report
	if err := json.Unmarshal([]byte(rec.CheckpointsJSON), &stored); err != nil {
		t.Fatalf("unmarshal stored report: %v", err)
	}
	if stored.Application == nil {
		t.Fatalf("stored report has no application block: %s", rec.CheckpointsJSON)
	}
	// %.5f, not %.4f: the factor is 0.95904 and four decimals would print
	// 0.9590 — a different number from the one the encode was given.
	if stored.Application.Mode != "re-encoded" || !strings.Contains(stored.Application.Note, "0.95904") {
		t.Fatalf("application = %+v, want a re-encoded note naming tempo 0.95904", stored.Application)
	}
	// #239 belongs to the cut arm only: a tempo report carries no residual
	// drift sentence, even when its global fit names one.
	if strings.Contains(stored.Application.Note, "residual drift") {
		t.Fatalf("tempo note = %q, want no residual-drift sentence", stored.Application.Note)
	}
	if stored.Fit == nil || !stored.Fit.TempoApplied {
		t.Fatalf("stored fit = %+v, want tempo_applied true", stored.Fit)
	}
}

// TestProcessOnceDriftingWithoutTempoStaysUnmuxable is the other half: a cut is
// a drifting verdict this worker cannot fix, so today's behaviour stands —
// failed, nothing encoded, nothing muxed.
// TestProcessOnceDriftingWithoutTempoParksForReview: a drifting report whose
// cut the worker will not correct is not muxable, but it carries offsets, so
// ADR-0030 parks it at needs_review with the report's own reason instead of
// failing it.
func TestProcessOnceDriftingWithoutTempoParksForReview(t *testing.T) {
	r := newRig(t)
	jobID := r.newJob(t)
	r.stage(t, jobID)

	report := driftReport()
	report.PrecisionMS = 1.25
	report.Fit.Shape = analyze.ShapeCut
	report.Fit.TempoFactor = 0
	report.Fit.CutAtSec = 712
	report.Fit.CutUncertaintySec = 100

	mx := &fakeMuxer{}
	tr := &fakeTranscoder{}
	w := newWorker(t, r, &fakeExecutor{report: report}, mx, &fakeRescanner{})
	w.transcoder = tr

	processPass(t, w)
	if len(tr.requests) != 0 || len(tr.probes) != 0 {
		t.Fatalf("transcoder used for a cut: probes=%v requests=%d", tr.probes, len(tr.requests))
	}
	if len(mx.jobs) != 0 {
		t.Fatalf("Mux called %d times for a cut, want 0", len(mx.jobs))
	}
	rec, _, _ := r.store.SyncJobByID(context.Background(), jobID)
	if rec.Status != store.SyncJobNeedsReview {
		t.Fatalf("status = %q, want needs_review", rec.Status)
	}
	if rec.ErrorMessage != "" {
		t.Fatalf("error_message = %q, want empty on a review park", rec.ErrorMessage)
	}
	// A review park keeps the report it produced: the row still shows why
	// (verdict), what it measured (precision) and the shift it would have
	// applied (median offset), not just the status.
	if rec.CalculatedOffsetMS != medianOffsetMS(report.OffsetsMS) {
		t.Errorf("calculated_offset_ms = %d, want the median %d", rec.CalculatedOffsetMS, medianOffsetMS(report.OffsetsMS))
	}
	var stored analyze.Report
	if err := json.Unmarshal([]byte(rec.CheckpointsJSON), &stored); err != nil {
		t.Fatalf("unmarshal stored report: %v", err)
	}
	if stored.Verdict != analyze.VerdictDrifting || stored.PrecisionMS != 1.25 {
		t.Errorf("stored report = %+v, want the drifting verdict with precision 1.25", stored)
	}
}

// TestProcessOnceTempoNeedsItsEncoder: the factor does not exist until the
// report does, so this encoder check is the deferred one — after Execute, and
// before any encode or mux.
func TestProcessOnceTempoNeedsItsEncoder(t *testing.T) {
	r := newRig(t)
	jobID := r.newJob(t)
	r.stage(t, jobID)

	ex := &fakeExecutor{report: driftReport()}
	mx := &fakeMuxer{}
	tr := &fakeTranscoder{available: map[string]bool{"flac": false}}
	w := newWorker(t, r, ex, mx, &fakeRescanner{})
	w.transcoder = tr

	processPass(t, w)
	if len(ex.calls) != 1 {
		t.Fatalf("executor calls = %d, want 1: the check can only run after the report exists", len(ex.calls))
	}
	if len(tr.probes) != 1 || tr.probes[0] != "flac" {
		t.Fatalf("encoder probes = %v, want [flac]", tr.probes)
	}
	if len(tr.requests) != 0 || len(mx.jobs) != 0 {
		t.Fatalf("work happened without the encoder: transcode=%d mux=%d", len(tr.requests), len(mx.jobs))
	}
	rec, _, _ := r.store.SyncJobByID(context.Background(), jobID)
	if rec.Status != store.SyncJobFailed {
		t.Fatalf("status = %q, want failed", rec.Status)
	}
	if !strings.Contains(rec.ErrorMessage, "flac") {
		t.Fatalf("error message %q does not name the missing encoder", rec.ErrorMessage)
	}
	// The deferred check runs only after the report exists, so the failure
	// keeps it: the row records the tempo-corrected offset and the report the
	// analysis produced, not just the encoder sentence.
	if rec.CalculatedOffsetMS != -355 {
		t.Errorf("calculated_offset_ms = %d, want round(-340/0.95904) = -355", rec.CalculatedOffsetMS)
	}
	var stored analyze.Report
	if err := json.Unmarshal([]byte(rec.CheckpointsJSON), &stored); err != nil {
		t.Fatalf("unmarshal stored report: %v", err)
	}
	if stored.Fit == nil || !stored.Fit.TempoApplied || stored.Verdict != analyze.VerdictDrifting {
		t.Errorf("stored report = %+v, want the tempo-corrected drifting report", stored)
	}
}

// twoSegments is the accepted cut the piecewise tests share: one boundary at
// 1500 s where the dub jumps by 2 s, on a 2400 s timeline — tiled from the film's
// first sample to its last, which is the only shape analyze stores (and the only
// one the renderer accepts).
func twoSegments() []analyze.Segment {
	return []analyze.Segment{
		{StartSec: 0, EndSec: 1500, OffsetMS: 800, Confidence: 0.91, Points: 60},
		{StartSec: 1500, EndSec: 2400, OffsetMS: 2800, Confidence: 0.86, Points: 40},
	}
}

// piecewiseCutReport is what analyze returns for a confident re-cut: verdict ok,
// classification piecewise, two accepted segments.
func piecewiseCutReport() analyze.Report {
	r := stableReport()
	r.Classification = analyze.ClassificationPiecewise
	r.OffsetsMS = []float64{800, 810, 2790, 2800}
	r.Piecewise = &analyze.Piecewise{
		Segments:         twoSegments(),
		Boundaries:       []analyze.Boundary{{AtSec: 1500, UncertaintySec: 22.5, StepMS: 2000}},
		DominantOffsetMS: 800,
		StepSec:          45,
	}
	return r
}

// setDubDuration records the dub's own length on the rig's track (#129). The
// fixture leaves duration_ms NULL, which is also the "unknown length" case the
// worker must tolerate. Raw SQL is enough here: the production write path is
// already asserted in backend/internal/store/vault_tracks_test.go, where
// RecordVaultTrack must persist DurationMS.
func setDubDuration(t *testing.T, r *rig, ms int64) {
	t.Helper()
	if _, err := r.store.DB.Exec(`UPDATE audio_tracks SET duration_ms = ? WHERE id = ?`, ms, r.trackID); err != nil {
		t.Fatalf("set track duration: %v", err)
	}
}

// TestProcessOncePiecewiseReencodesOnceWithZeroSync is #84 at the worker: an
// accepted cut is rendered ONCE with the segments, as FLAC when no rule
// matched, and muxed at offset 0 because the cut track is already aligned.
func TestProcessOncePiecewiseReencodesOnceWithZeroSync(t *testing.T) {
	r := newRig(t)
	jobID := r.newJob(t)
	staged := r.stage(t, jobID)

	mx := &fakeMuxer{}
	tr := &fakeTranscoder{}
	w := newWorker(t, r, &fakeExecutor{report: piecewiseCutReport()}, mx, &fakeRescanner{})
	w.transcoder = tr

	processPass(t, w)
	if len(tr.requests) != 1 {
		t.Fatalf("Transcode calls = %d, want exactly 1 for a 2-segment cut", len(tr.requests))
	}
	req := tr.requests[0]
	if req.Input != staged {
		t.Fatalf("transcode input = %q, want the staged copy %q", req.Input, staged)
	}
	if len(tr.segments) != 1 || len(tr.segments[0]) != 2 {
		t.Fatalf("recorded segments = %v, want the 2 segments of the plan", tr.segments)
	}
	for i, want := range twoSegments() {
		got := tr.segments[0][i]
		if got.StartSec != want.StartSec || got.EndSec != want.EndSec || got.OffsetMS != want.OffsetMS {
			t.Fatalf("segment %d = %+v, want %+v", i, got, want)
		}
	}
	// No rule matched, so the render is lossless: the operator switched this on
	// for timing, not to lose audio.
	if req.Plan.Codec != transcode.CodecFLAC || req.Plan.RuleIndex != transcode.NoRule {
		t.Fatalf("plan = %+v, want the FLAC no-rule plan", req.Plan)
	}
	if len(mx.jobs) != 1 {
		t.Fatalf("Mux calls = %d, want 1", len(mx.jobs))
	}
	if mx.jobs[0].SyncOffsetMS != 0 {
		t.Fatalf("mux offset = %d ms, want 0: every segment was placed absolutely", mx.jobs[0].SyncOffsetMS)
	}
	if mx.jobs[0].AudioPath != req.Output {
		t.Fatalf("mux audio = %q, want the rendered track %q", mx.jobs[0].AudioPath, req.Output)
	}

	rec, ok, err := r.store.SyncJobByID(context.Background(), jobID)
	if err != nil || !ok {
		t.Fatalf("SyncJobByID = %v/%v", ok, err)
	}
	if rec.Status != store.SyncJobCompleted {
		t.Fatalf("status = %q (%s), want completed", rec.Status, rec.ErrorMessage)
	}
	if rec.CalculatedOffsetMS != 0 {
		t.Fatalf("stored offset = %d, want 0 for a piecewise job", rec.CalculatedOffsetMS)
	}
	var stored analyze.Report
	if err := json.Unmarshal([]byte(rec.CheckpointsJSON), &stored); err != nil {
		t.Fatalf("unmarshal stored report: %v", err)
	}
	if stored.Application == nil {
		t.Fatalf("stored report has no application block: %s", rec.CheckpointsJSON)
	}
	if got, want := stored.Application.Note, "re-encoded (piecewise, 2 segments)"; got != want {
		t.Fatalf("application note = %q, want %q", got, want)
	}
	if stored.Application.Mode != "piecewise" {
		t.Fatalf("application mode = %q, want piecewise", stored.Application.Mode)
	}
	if stored.Application.SegmentCount != 2 || len(stored.Application.Segments) != 2 {
		t.Fatalf("application segments = %d/%v, want 2 of them",
			stored.Application.SegmentCount, stored.Application.Segments)
	}
	if stored.Application.Segments[1].OffsetMS != 2800 {
		t.Fatalf("stored second segment = %+v, want the plan's 2800 ms offset", stored.Application.Segments[1])
	}
}

// cutWithRunCheckpoints is piecewiseCutReport with evidence: five trusted
// checkpoints in the second run whose offsets ramp at slope ms/s. The global
// Fit is deliberately wrong — fitLine medians pairwise slopes over every
// trusted checkpoint, so pairs straddling the 2 s join dominate it, and on a cut
// timeline Fit.SlopeMSPerSec is not a residual. A zero slope is a flat run.
func cutWithRunCheckpoints(slope float64) analyze.Report {
	r := piecewiseCutReport()
	r.Thresholds = analyze.DefaultThresholds
	for i := 0; i < 5; i++ {
		start := 1580.0 + float64(i)*100
		centre := start + 20 // 1600..2000 s, all inside the second segment
		r.Checkpoints = append(r.Checkpoints, analyze.Checkpoint{
			SliceStartSec: start,
			SliceLenSec:   40,
			OffsetMS:      2800 + slope*(centre-1600),
			Quality:       0.55,
		})
	}
	r.Fit = &analyze.LineFit{SlopeMSPerSec: 900, Shape: analyze.ShapeMixed}
	return r
}

// TestProcessOncePiecewiseNotesResidualDrift is #239: an accepted cut does not
// cancel a real drift inside a run. The job still muxes at offset 0, but the
// note names the residual the plan leaves — measured from the run's own
// checkpoints, never from the contaminated global fit above.
func TestProcessOncePiecewiseNotesResidualDrift(t *testing.T) {
	r := newRig(t)
	jobID := r.newJob(t)
	r.stage(t, jobID)

	mx := &fakeMuxer{}
	tr := &fakeTranscoder{}
	w := newWorker(t, r, &fakeExecutor{report: cutWithRunCheckpoints(4.0)}, mx, &fakeRescanner{})
	w.transcoder = tr

	processPass(t, w)
	if len(mx.jobs) != 1 {
		t.Fatalf("Mux calls = %d, want 1: a residual drift is reported, not a review", len(mx.jobs))
	}
	if mx.jobs[0].SyncOffsetMS != 0 {
		t.Fatalf("mux offset = %d ms, want 0 for a tiled plan", mx.jobs[0].SyncOffsetMS)
	}
	rec, ok, err := r.store.SyncJobByID(context.Background(), jobID)
	if err != nil || !ok {
		t.Fatalf("SyncJobByID = %v/%v", ok, err)
	}
	if rec.Status != store.SyncJobCompleted {
		t.Fatalf("status = %q (%s), want completed", rec.Status, rec.ErrorMessage)
	}
	var stored analyze.Report
	if err := json.Unmarshal([]byte(rec.CheckpointsJSON), &stored); err != nil {
		t.Fatalf("unmarshal stored report: %v", err)
	}
	if stored.Application == nil {
		t.Fatalf("stored report has no application block: %s", rec.CheckpointsJSON)
	}
	if stored.Application.Mode != "piecewise" {
		t.Fatalf("application mode = %q, want piecewise", stored.Application.Mode)
	}
	// The 900 ms/s global fit is the contaminant: quoting it would print
	// "900.00", while the true within-run slope is 4.00.
	if got, want := stored.Application.Note,
		"re-encoded (piecewise, 2 segments); residual drift 4.00 ms/s in segment 2"; got != want {
		t.Fatalf("application note = %q, want %q", got, want)
	}
}

// TestProcessOncePiecewiseFlatRunsKeepTheBaseNote is the other half of #239: a
// cut whose runs are flat leaves no residual, so the note keeps its old shape
// byte for byte.
func TestProcessOncePiecewiseFlatRunsKeepTheBaseNote(t *testing.T) {
	r := newRig(t)
	jobID := r.newJob(t)
	r.stage(t, jobID)

	mx := &fakeMuxer{}
	w := newWorker(t, r, &fakeExecutor{report: cutWithRunCheckpoints(0)}, mx, &fakeRescanner{})
	w.transcoder = &fakeTranscoder{}

	processPass(t, w)
	if len(mx.jobs) != 1 {
		t.Fatalf("Mux calls = %d, want 1", len(mx.jobs))
	}
	rec, ok, err := r.store.SyncJobByID(context.Background(), jobID)
	if err != nil || !ok {
		t.Fatalf("SyncJobByID = %v/%v", ok, err)
	}
	if rec.Status != store.SyncJobCompleted {
		t.Fatalf("status = %q (%s), want completed", rec.Status, rec.ErrorMessage)
	}
	var stored analyze.Report
	if err := json.Unmarshal([]byte(rec.CheckpointsJSON), &stored); err != nil {
		t.Fatalf("unmarshal stored report: %v", err)
	}
	if stored.Application == nil {
		t.Fatalf("stored report has no application block: %s", rec.CheckpointsJSON)
	}
	if got, want := stored.Application.Note, "re-encoded (piecewise, 2 segments)"; got != want {
		t.Fatalf("application note = %q, want %q", got, want)
	}
}

// TestProcessOncePiecewiseReportsTailSilence is #129: a dub shorter than the
// film leaves the film's end silent, and the report must say how much instead
// of reading as a clean success.
//
// The derivation is the renderer's own sign convention. BuildSegmentedArgs
// trims a run at [StartSec - OffsetMS/1000, EndSec - OffsetMS/1000) of the dub,
// so a film position t is dub position t - offset/1000 and the dub's last
// sample sits at film time dubSec + offset/1000 — the dub is moved *forward* by
// a positive offset, not back. The reused cut is twoSegments' — film 0..2400 s,
// last run 1500..2400 s at +2.8 s — so the last run reads dub
// 1497.2..2397.2 s and the dub's audio ends at film 2390.6 s when the dub is
// 2387.8 s long:
//
//	tail = last.EndSec - (dubSec + OffsetMS/1000)
//
//	dubSec 2387.8 s at +2.8 s -> audio to 2390.6 s ->  9.4 s tail ->  9400 ms
//	dubSec 2397.2 s at +2.8 s -> audio to 2400.0 s -> no tail
//	dubSec 2500.0 s at +2.8 s -> audio past the film -> no tail
//	dubSec 2385.0 s at  0 s   -> audio to 2385.0 s -> 15.0 s tail -> 15000 ms
//	dubSec 2390.0 s at -1.0 s -> audio to 2389.0 s -> 11.0 s tail -> 11000 ms
//	unknown (0 ms)            -> nothing to measure  -> no tail
//
// The zero-offset case keeps the sign honest on its own: it never consults the
// offset's value, so it fails only if the constant in the formula moves. The
// negative-offset case pins the direction the other way.
//
// The duration is seeded with raw SQL (setDubDuration). That is deliberate and
// already covered on the production path: vault_tracks_test.go asserts that
// RecordVaultTrack persists DurationMS, so what is under test here is the
// arithmetic, not the write.
func TestProcessOncePiecewiseReportsTailSilence(t *testing.T) {
	cases := []struct {
		name       string
		durationMS int64
		segments   []analyze.Segment // nil keeps twoSegments
		want       int64
	}{
		{"short dub leaves a 9.4 s tail", 2387800, nil, 9400},
		{"dub ends exactly at the film's end", 2397200, nil, 0},
		{"dub covers the film", 2500000, nil, 0},
		{"unknown dub length", 0, nil, 0},
		{"zero offset leaves a 15 s tail", 2385000, []analyze.Segment{
			{StartSec: 0, EndSec: 1500, OffsetMS: 800, Confidence: 0.91, Points: 60},
			{StartSec: 1500, EndSec: 2400, OffsetMS: 0, Confidence: 0.86, Points: 40},
		}, 15000},
		{"negative offset leaves an 11 s tail", 2390000, []analyze.Segment{
			{StartSec: 0, EndSec: 1500, OffsetMS: 800, Confidence: 0.91, Points: 60},
			{StartSec: 1500, EndSec: 2400, OffsetMS: -1000, Confidence: 0.86, Points: 40},
		}, 11000},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			jobID := r.newJob(t)
			r.stage(t, jobID)
			setDubDuration(t, r, tc.durationMS)

			report := piecewiseCutReport()
			if tc.segments != nil {
				report.Piecewise.Segments = tc.segments
			}

			mx := &fakeMuxer{}
			tr := &fakeTranscoder{}
			w := newWorker(t, r, &fakeExecutor{report: report}, mx, &fakeRescanner{})
			w.transcoder = tr

			processPass(t, w)
			if len(mx.jobs) != 1 {
				t.Fatalf("Mux calls = %d, want 1", len(mx.jobs))
			}

			rec, ok, err := r.store.SyncJobByID(context.Background(), jobID)
			if err != nil || !ok {
				t.Fatalf("SyncJobByID = %v/%v", ok, err)
			}
			if rec.Status != store.SyncJobCompleted {
				t.Fatalf("status = %q (%s), want completed", rec.Status, rec.ErrorMessage)
			}
			var stored analyze.Report
			if err := json.Unmarshal([]byte(rec.CheckpointsJSON), &stored); err != nil {
				t.Fatalf("unmarshal stored report: %v", err)
			}
			if stored.Application == nil {
				t.Fatalf("stored report has no application block: %s", rec.CheckpointsJSON)
			}
			if got := stored.Application.TailSilenceMS; got != tc.want {
				t.Fatalf("tail_silence_ms = %d, want %d (%s)", got, tc.want, rec.CheckpointsJSON)
			}
			// Absence is the contract for "covers the film": a zero must not
			// survive into the stored JSON at all.
			if tc.want == 0 && strings.Contains(rec.CheckpointsJSON, "tail_silence_ms") {
				t.Fatalf("stored report carries a zero tail silence: %s", rec.CheckpointsJSON)
			}
		})
	}
}

// TestProcessOncePiecewiseStartsTheTrackAtZero is the shift defect seen where it
// would have been published. The analysis tiles an accepted plan from 0, so the
// first segment the worker hands the encoder starts at 0 even when the first
// checkpoint that could testify was the second one (a quiet or fade-in opening
// falls below the quality floor and is dropped). The mux then runs at offset 0,
// and the published track's implied start — the first run's position minus the
// sync offset, which is where mkvmerge puts the track — is 0 rather than the
// 45 s of the first kept window.
func TestProcessOncePiecewiseStartsTheTrackAtZero(t *testing.T) {
	r := newRig(t)
	jobID := r.newJob(t)
	r.stage(t, jobID)

	report := piecewiseCutReport()
	report.Piecewise.Segments = []analyze.Segment{
		// What analyze stores when window 0 was dropped: the plan still runs from
		// the film's first sample, so run 0 carries the offset measured from the
		// first kept window onwards.
		{StartSec: 0, EndSec: 1500, OffsetMS: 800, Confidence: 0.91, Points: 59},
		{StartSec: 1500, EndSec: 2400, OffsetMS: 2800, Confidence: 0.86, Points: 40},
	}

	mx := &fakeMuxer{}
	tr := &fakeTranscoder{}
	w := newWorker(t, r, &fakeExecutor{report: report}, mx, &fakeRescanner{})
	w.transcoder = tr

	processPass(t, w)
	if len(tr.segments) != 1 || len(tr.segments[0]) != 2 {
		t.Fatalf("recorded segments = %v, want the plan's 2", tr.segments)
	}
	segments := tr.segments[0]
	if got := segments[0].StartSec; got != 0 {
		t.Fatalf("first segment starts at %v s, want 0: the plan tiles the film", got)
	}
	if got := segments[len(segments)-1].EndSec; got != 2400 {
		t.Fatalf("last segment ends at %v s, want the film's 2400 s", got)
	}
	if len(mx.jobs) != 1 {
		t.Fatalf("Mux calls = %d, want 1", len(mx.jobs))
	}
	impliedStartMS := int64(math.Round(segments[0].StartSec*1000)) - mx.jobs[0].SyncOffsetMS
	if impliedStartMS != 0 {
		t.Fatalf("muxed track implies a start of %d ms, want 0 (offset %d ms, first segment %v s)",
			impliedStartMS, mx.jobs[0].SyncOffsetMS, segments[0].StartSec)
	}
	rec, _, _ := r.store.SyncJobByID(context.Background(), jobID)
	if rec.CalculatedOffsetMS != 0 {
		t.Fatalf("stored offset = %d ms, want 0: the tiled track needs no shift", rec.CalculatedOffsetMS)
	}
}

// TestProcessOncePiecewiseUsesTheRuleCodec: a segment render is still an encode
// the operator configured, so a matching rule's codec wins over FLAC.
func TestProcessOncePiecewiseUsesTheRuleCodec(t *testing.T) {
	r := newRig(t)
	setAudioRules(t, r, `{"rules":[{"enabled":true,"when":{"source_codecs":["pcm_s16le"],"lang_iso2":"pl"},
		"then":{"codec":"opus","bitrate_bps":96000,"channels":2}}]}`)
	jobID := r.newJob(t)
	r.stage(t, jobID)

	mx := &fakeMuxer{}
	tr := &fakeTranscoder{}
	w := newWorker(t, r, &fakeExecutor{report: piecewiseCutReport()}, mx, &fakeRescanner{})
	w.transcoder = tr

	processPass(t, w)
	if len(tr.requests) != 1 {
		t.Fatalf("Transcode calls = %d, want 1", len(tr.requests))
	}
	req := tr.requests[0]
	if req.Plan.Codec != "opus" || req.Plan.BitrateBPS != 96000 || req.Plan.RuleIndex != 0 {
		t.Fatalf("plan = %+v, want the matching rule's opus 96k", req.Plan)
	}
	if len(tr.segments[0]) != 2 {
		t.Fatalf("segments = %v, want the 2 segments", tr.segments[0])
	}
	if len(mx.jobs) != 1 || mx.jobs[0].SyncOffsetMS != 0 {
		t.Fatalf("mux jobs = %+v, want one at offset 0", mx.jobs)
	}
}

// TestProcessOncePiecewiseRejectionFallsBackToMedian is D5's safe half: an
// unconfident boundary is never guessed at, the job keeps the dominant single
// offset, and the reason a human must look travels with the failure.
func TestProcessOncePiecewiseRejectionFallsBackToMedian(t *testing.T) {
	r := newRig(t)
	jobID := r.newJob(t)
	r.stage(t, jobID)

	report := piecewiseCutReport()
	report.Verdict = analyze.VerdictDrifting
	report.Classification = analyze.ClassificationDrifting
	report.Piecewise = &analyze.Piecewise{
		Segments:         []analyze.Segment{{StartSec: 300, EndSec: 2400, OffsetMS: 800, Points: 100}},
		DominantOffsetMS: 800,
		RejectedReason:   "boundary at 1500 s is not confident enough",
	}
	report.ReviewReason = "cut not confident — applied the dominant offset (boundary at 1500 s is not confident enough)"

	mx := &fakeMuxer{}
	tr := &fakeTranscoder{}
	w := newWorker(t, r, &fakeExecutor{report: report}, mx, &fakeRescanner{})
	w.transcoder = tr

	processPass(t, w)
	if len(tr.requests) != 0 || len(tr.probes) != 0 {
		t.Fatalf("transcoder used for a rejected cut: probes=%v requests=%d", tr.probes, len(tr.requests))
	}
	if len(mx.jobs) != 0 {
		t.Fatalf("Mux called %d times for a rejected cut, want 0", len(mx.jobs))
	}
	rec, _, _ := r.store.SyncJobByID(context.Background(), jobID)
	if rec.Status != store.SyncJobFailed {
		t.Fatalf("status = %q, want failed", rec.Status)
	}
	if !strings.Contains(rec.ErrorMessage, "not muxable") || !strings.Contains(rec.ErrorMessage, "drifting") {
		t.Fatalf("error message = %q, want the unmuxable drifting verdict", rec.ErrorMessage)
	}
	// The review reason must reach the row: "not muxable" alone does not tell
	// the operator that a cut was found and refused.
	if !strings.Contains(rec.ErrorMessage, "cut not confident") {
		t.Fatalf("error message = %q, want it to carry report.review_reason", rec.ErrorMessage)
	}
}

// TestProcessOncePiecewiseNeedsAnEncoder: when no rule matched the render is
// materialised as FLAC, so that encoder has to exist before anything is cut.
func TestProcessOncePiecewiseNeedsAnEncoder(t *testing.T) {
	r := newRig(t)
	jobID := r.newJob(t)
	r.stage(t, jobID)

	mx := &fakeMuxer{}
	tr := &fakeTranscoder{available: map[string]bool{"flac": false}}
	w := newWorker(t, r, &fakeExecutor{report: piecewiseCutReport()}, mx, &fakeRescanner{})
	w.transcoder = tr

	processPass(t, w)
	if len(tr.probes) != 1 || tr.probes[0] != "flac" {
		t.Fatalf("encoder probes = %v, want [flac]", tr.probes)
	}
	if len(tr.requests) != 0 || len(mx.jobs) != 0 {
		t.Fatalf("work happened without the encoder: transcode=%d mux=%d", len(tr.requests), len(mx.jobs))
	}
	rec, _, _ := r.store.SyncJobByID(context.Background(), jobID)
	if rec.Status != store.SyncJobFailed {
		t.Fatalf("status = %q, want failed", rec.Status)
	}
	if !strings.Contains(rec.ErrorMessage, "flac") {
		t.Fatalf("error message %q does not name the missing encoder", rec.ErrorMessage)
	}
}

// TestProcessOncePiecewiseSingleSegmentTakesTheOrdinaryPath: a dense plan that
// found no boundary is not a cut. The job copies the track and applies the one
// offset it has — no segmented render — unless a rule already demands an encode.
func TestProcessOncePiecewiseSingleSegmentTakesTheOrdinaryPath(t *testing.T) {
	single := func() analyze.Report {
		r := stableReport()
		r.Piecewise = &analyze.Piecewise{
			Segments:         []analyze.Segment{{StartSec: 0, EndSec: 2400, OffsetMS: 1205, Confidence: 0.93, Points: 120}},
			DominantOffsetMS: 1205,
			StepSec:          45,
		}
		// analyze records the copy it means to make for a one-segment plan.
		r.Application = &analyze.Application{Mode: "copy", Note: "copied untouched"}
		return r
	}

	t.Run("no rule", func(t *testing.T) {
		r := newRig(t)
		jobID := r.newJob(t)
		staged := r.stage(t, jobID)

		mx := &fakeMuxer{}
		tr := &fakeTranscoder{}
		w := newWorker(t, r, &fakeExecutor{report: single()}, mx, &fakeRescanner{})
		w.transcoder = tr

		processPass(t, w)
		if len(tr.requests) != 0 || len(tr.probes) != 0 {
			t.Fatalf("one segment was rendered: probes=%v requests=%d", tr.probes, len(tr.requests))
		}
		if len(mx.jobs) != 1 {
			t.Fatalf("Mux calls = %d, want 1", len(mx.jobs))
		}
		if got := mx.jobs[0].SyncOffsetMS; got != 1205 {
			t.Fatalf("mux offset = %d ms, want the median 1205", got)
		}
		if mx.jobs[0].AudioPath != staged {
			t.Fatalf("mux audio = %q, want the untouched staged copy", mx.jobs[0].AudioPath)
		}

		rec, _, _ := r.store.SyncJobByID(context.Background(), jobID)
		var stored analyze.Report
		if err := json.Unmarshal([]byte(rec.CheckpointsJSON), &stored); err != nil {
			t.Fatalf("unmarshal stored report: %v", err)
		}
		if stored.Application == nil || stored.Application.Mode != "copy" {
			t.Fatalf("application = %+v, want the copy analyze recorded", stored.Application)
		}
		if stored.Application.SegmentCount != 0 {
			t.Fatalf("application segment count = %d, want 0: nothing was cut", stored.Application.SegmentCount)
		}
	})

	t.Run("rule matched", func(t *testing.T) {
		r := newRig(t)
		setAudioRules(t, r, `{"rules":[{"enabled":true,"when":{"source_codecs":["pcm_s16le"]},
			"then":{"codec":"opus","bitrate_bps":96000}}]}`)
		jobID := r.newJob(t)
		r.stage(t, jobID)

		mx := &fakeMuxer{}
		tr := &fakeTranscoder{}
		w := newWorker(t, r, &fakeExecutor{report: single()}, mx, &fakeRescanner{})
		w.transcoder = tr

		processPass(t, w)
		if len(tr.requests) != 1 {
			t.Fatalf("Transcode calls = %d, want the rule's single pass", len(tr.requests))
		}
		if len(tr.segments[0]) != 0 {
			t.Fatalf("segments = %v, want none on the ordinary rule path", tr.segments[0])
		}
		if tr.requests[0].Plan.Codec != "opus" {
			t.Fatalf("plan = %+v, want the rule's opus", tr.requests[0].Plan)
		}
		if len(mx.jobs) != 1 || mx.jobs[0].SyncOffsetMS != 1205 {
			t.Fatalf("mux jobs = %+v, want one at the median offset 1205", mx.jobs)
		}
	})
}

// offsetReport is stableReport with one constant offset (repeated so the median
// is exact), which is the ordinary constant-offset job the trim is for.
func offsetReport(offset float64) analyze.Report {
	r := stableReport()
	r.OffsetsMS = []float64{offset, offset, offset}
	return r
}

// TestProcessOnceTrimsOverlongDubAndReportsIt is #240's ordinary path: the film
// is 600 s, the dub runs 62.5 s past it at a +2500 ms offset, so the staged copy
// is cut at 597.5 s before the mux, the trimmed file is what mkvmerge receives,
// and the report says how much was removed (ADR-0027).
func TestProcessOnceTrimsOverlongDubAndReportsIt(t *testing.T) {
	r := newRig(t)
	jobID := r.newJob(t)
	staged := r.stage(t, jobID)

	trimmedPath := filepath.Join(r.workDir, "jobs", strconv.FormatInt(jobID, 10), "audio.trimmed.mka")
	mx := &fakeMuxer{filmMS: 600000}
	tr := &fakeTranscoder{trimResult: &transcode.TrimResult{
		Path: trimmedPath, BeforeMS: 660000, AfterMS: 597500, Trimmed: true,
	}}
	report := offsetReport(2500)
	report.Application = &analyze.Application{Mode: "copy", Note: "copied untouched"}

	var logs []string
	w := newWorkerLogging(t, r, &fakeExecutor{report: report}, mx, &fakeRescanner{},
		func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) })
	w.transcoder = tr

	processPass(t, w)

	if len(mx.filmCalls) != 1 || mx.filmCalls[0] != r.target {
		t.Fatalf("film probes = %v, want one for the target %q", mx.filmCalls, r.target)
	}
	if len(tr.trimRequests) != 1 {
		t.Fatalf("TrimCopy calls = %d, want exactly 1", len(tr.trimRequests))
	}
	req := tr.trimRequests[0]
	if req.Input != staged {
		t.Fatalf("TrimCopy input = %q, want the staged copy %q", req.Input, staged)
	}
	if req.Output != trimmedPath {
		t.Fatalf("TrimCopy output = %q, want %q", req.Output, trimmedPath)
	}
	if req.CutMS != 597500 {
		t.Fatalf("TrimCopy cut = %d ms, want film 600000 - offset 2500 = 597500", req.CutMS)
	}
	if req.LangISO2 != "pl" {
		t.Fatalf("TrimCopy language = %q, want pl", req.LangISO2)
	}
	if len(tr.requests) != 0 {
		t.Fatalf("Transcode ran for a no-rule job: %d requests", len(tr.requests))
	}

	if len(mx.jobs) != 1 {
		t.Fatalf("Mux calls = %d, want 1", len(mx.jobs))
	}
	job := mx.jobs[0]
	if job.AudioPath != trimmedPath {
		t.Fatalf("mux audio = %q, want the trimmed copy %q", job.AudioPath, trimmedPath)
	}
	if job.FilmDurationMS != 600000 {
		t.Fatalf("mux film duration = %d, want 600000", job.FilmDurationMS)
	}
	if job.Report.Application == nil || job.Report.Application.TrimmedMS != 62500 {
		t.Fatalf("mux report application = %+v, want trimmed_ms 62500", job.Report.Application)
	}

	rec := jobRec(t, r, jobID)
	if rec.Status != store.SyncJobCompleted {
		t.Fatalf("status = %q (%s), want completed", rec.Status, rec.ErrorMessage)
	}
	var stored analyze.Report
	if err := json.Unmarshal([]byte(rec.CheckpointsJSON), &stored); err != nil {
		t.Fatalf("unmarshal stored report: %v", err)
	}
	if stored.Application == nil {
		t.Fatalf("stored report has no application block: %s", rec.CheckpointsJSON)
	}
	if stored.Application.TrimmedMS != 62500 {
		t.Fatalf("stored trimmed_ms = %d, want 62500", stored.Application.TrimmedMS)
	}
	if stored.Application.Mode != "copy" {
		t.Fatalf("application mode = %q, want copy kept", stored.Application.Mode)
	}
	if !strings.Contains(stored.Application.Note, "copied untouched, trimmed 62.500 s past the film") {
		t.Fatalf("application note = %q, want the copy note plus the measured trim", stored.Application.Note)
	}
	// The trim lands the copy on the film's end, so there is no shortfall.
	if stored.Application.DubShortfallMS != 0 || strings.Contains(rec.CheckpointsJSON, "dub_shortfall_ms") {
		t.Fatalf("trimmed copy records a shortfall: %s", rec.CheckpointsJSON)
	}

	trimLines := 0
	for _, line := range logs {
		if strings.Contains(line, fmt.Sprintf("job %d trimmed 62500 ms past the film", jobID)) {
			trimLines++
		}
	}
	if trimLines != 1 {
		t.Fatalf("trim log lines = %d in %v, want exactly one", trimLines, logs)
	}
}

// TestProcessOnceReportsTheMeasuredTrimNotTheRequestedCut is #240's guard: the
// worker reports TrimCopy's own measured source-minus-output delta, not the
// overhang implied by the film length, offset and requested cut. Here the cut
// is 597500 ms (film 600000 - offset 2500), which would imply 62500 ms, while
// the copy measurably went from 657500 ms to 597500 ms: 60000 ms.
func TestProcessOnceReportsTheMeasuredTrimNotTheRequestedCut(t *testing.T) {
	r := newRig(t)
	jobID := r.newJob(t)
	r.stage(t, jobID)

	trimmedPath := filepath.Join(r.workDir, "jobs", strconv.FormatInt(jobID, 10), "audio.trimmed.mka")
	mx := &fakeMuxer{filmMS: 600000}
	tr := &fakeTranscoder{trimResult: &transcode.TrimResult{
		Path: trimmedPath, BeforeMS: 657500, AfterMS: 597500, Trimmed: true,
	}}
	w := newWorker(t, r, &fakeExecutor{report: offsetReport(2500)}, mx, &fakeRescanner{})
	w.transcoder = tr

	processPass(t, w)

	if len(tr.trimRequests) != 1 || tr.trimRequests[0].CutMS != 597500 {
		t.Fatalf("trim requests = %+v, want one cut at 597500", tr.trimRequests)
	}
	if len(mx.jobs) != 1 {
		t.Fatalf("Mux calls = %d, want 1", len(mx.jobs))
	}
	if got := mx.jobs[0].Report.Application; got == nil || got.TrimmedMS != 60000 {
		t.Fatalf("mux report application = %+v, want trimmed_ms 60000", got)
	}

	var stored analyze.Report
	rec := jobRec(t, r, jobID)
	if err := json.Unmarshal([]byte(rec.CheckpointsJSON), &stored); err != nil {
		t.Fatalf("unmarshal stored report: %v", err)
	}
	if stored.Application == nil || stored.Application.TrimmedMS != 60000 {
		t.Fatalf("stored application = %+v, want trimmed_ms 60000", stored.Application)
	}
}

// TestProcessOnceTrimSignFollowsTheOffset pins ADR-0027's sign at both
// directions: a dub that is early (positive offset) is cut earlier than the
// film's end, a late one (negative offset) later, by the same amount.
func TestProcessOnceTrimSignFollowsTheOffset(t *testing.T) {
	cases := []struct {
		name    string
		offset  float64
		cut     int64
		trimmed int64
	}{
		{"positive offset cuts before the film's end", 2500, 597500, 62500},
		{"negative offset cuts after the film's end", -2500, 602500, 57500},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			jobID := r.newJob(t)
			r.stage(t, jobID)

			trimmedPath := filepath.Join(r.workDir, "jobs", strconv.FormatInt(jobID, 10), "audio.trimmed.mka")
			mx := &fakeMuxer{filmMS: 600000}
			tr := &fakeTranscoder{trimResult: &transcode.TrimResult{
				Path: trimmedPath, BeforeMS: 660000, AfterMS: tc.cut, Trimmed: true,
			}}
			w := newWorker(t, r, &fakeExecutor{report: offsetReport(tc.offset)}, mx, &fakeRescanner{})
			w.transcoder = tr

			processPass(t, w)

			if len(tr.trimRequests) != 1 {
				t.Fatalf("TrimCopy calls = %d, want 1", len(tr.trimRequests))
			}
			if got := tr.trimRequests[0].CutMS; got != tc.cut {
				t.Fatalf("cut = %d ms, want %d", got, tc.cut)
			}
			if len(mx.jobs) != 1 {
				t.Fatalf("Mux calls = %d, want 1", len(mx.jobs))
			}
			if got := mx.jobs[0].SyncOffsetMS; got != int64(tc.offset) {
				t.Fatalf("mux offset = %d ms, want %d", got, int64(tc.offset))
			}
			if got := mx.jobs[0].AudioPath; got != trimmedPath {
				t.Fatalf("mux audio = %q, want the trimmed copy", got)
			}

			var stored analyze.Report
			rec := jobRec(t, r, jobID)
			if err := json.Unmarshal([]byte(rec.CheckpointsJSON), &stored); err != nil {
				t.Fatalf("unmarshal stored report: %v", err)
			}
			if stored.Application == nil || stored.Application.TrimmedMS != tc.trimmed {
				t.Fatalf("stored trimmed_ms = %+v, want %d", stored.Application, tc.trimmed)
			}
		})
	}
}

// TestProcessOnceLeavesAFittingDubAlone: TrimCopy reporting Trimmed false means
// the dub already fits. The mux keeps the staged path, the report carries no
// trimmed_ms and its note is unchanged (ADR-0027's floor/publish rule).
func TestProcessOnceLeavesAFittingDubAlone(t *testing.T) {
	r := newRig(t)
	jobID := r.newJob(t)
	staged := r.stage(t, jobID)

	mx := &fakeMuxer{filmMS: 600000}
	tr := &fakeTranscoder{} // default: nothing trimmed, input returned
	report := offsetReport(0)
	report.Application = &analyze.Application{Mode: "copy", Note: "copied untouched"}
	w := newWorker(t, r, &fakeExecutor{report: report}, mx, &fakeRescanner{})
	w.transcoder = tr

	processPass(t, w)

	if len(tr.trimRequests) != 1 {
		t.Fatalf("TrimCopy calls = %d, want the cut offered to the copy path", len(tr.trimRequests))
	}
	if len(mx.jobs) != 1 || mx.jobs[0].AudioPath != staged {
		t.Fatalf("mux audio = %+v, want the untouched staged copy", mx.jobs)
	}
	rec := jobRec(t, r, jobID)
	if rec.Status != store.SyncJobCompleted {
		t.Fatalf("status = %q (%s), want completed", rec.Status, rec.ErrorMessage)
	}
	var stored analyze.Report
	if err := json.Unmarshal([]byte(rec.CheckpointsJSON), &stored); err != nil {
		t.Fatalf("unmarshal stored report: %v", err)
	}
	if stored.Application == nil || stored.Application.TrimmedMS != 0 {
		t.Fatalf("application = %+v, want no trimmed_ms", stored.Application)
	}
	if stored.Application.Note != "copied untouched" {
		t.Fatalf("application note = %q, want it unchanged", stored.Application.Note)
	}
	if strings.Contains(rec.CheckpointsJSON, "trimmed_ms") {
		t.Fatalf("stored report carries trimmed_ms for a fitting dub: %s", rec.CheckpointsJSON)
	}
}

// shortDubReport is #536's lab fixture: a 1,425,000 ms film, a 748,256 ms dub
// and a -176,256 ms offset, so the published track's end lands at 572,000 ms —
// 853,000 ms before the film.
func shortDubReport() analyze.Report {
	r := offsetReport(-176256)
	r.Application = &analyze.Application{Mode: "copy", Note: "copied untouched"}
	return r
}

// TestProcessOnceConstantOffsetRecordsDubShortfall is #536's core case: the
// constant-offset path measures the staged copy, records how far its end falls
// short of the film in application.dub_shortfall_ms, and publishes anyway
// (owner decision: publish + warn, never refuse).
func TestProcessOnceConstantOffsetRecordsDubShortfall(t *testing.T) {
	r := newRig(t)
	jobID := r.newJob(t)
	r.stage(t, jobID)

	mx := &fakeMuxer{filmMS: 1425000}
	tr := &fakeTranscoder{trimResult: &transcode.TrimResult{BeforeMS: 748256, AfterMS: 748256}}
	w := newWorker(t, r, &fakeExecutor{report: shortDubReport()}, mx, &fakeRescanner{})
	w.transcoder = tr

	processPass(t, w)

	if len(mx.jobs) != 1 {
		t.Fatalf("Mux calls = %d, want the publish", len(mx.jobs))
	}
	rec := jobRec(t, r, jobID)
	if rec.Status != store.SyncJobCompleted {
		t.Fatalf("status = %q (%s), want completed", rec.Status, rec.ErrorMessage)
	}
	var stored analyze.Report
	if err := json.Unmarshal([]byte(rec.CheckpointsJSON), &stored); err != nil {
		t.Fatalf("unmarshal stored report: %v", err)
	}
	if stored.Application == nil || stored.Application.DubShortfallMS != 853000 {
		t.Fatalf("stored application = %+v, want dub_shortfall_ms 853000", stored.Application)
	}
	if strings.Contains(rec.CheckpointsJSON, "tail_silence_ms") {
		t.Fatalf("constant-offset report carries tail_silence_ms: %s", rec.CheckpointsJSON)
	}
}

// TestProcessOnceRecordsDubShortfallBeforePublish is the Queue contract: the
// Mux Queue never lists a completed row, so the shortfall must already be on
// the row (status still muxing) when the muxer is called.
func TestProcessOnceRecordsDubShortfallBeforePublish(t *testing.T) {
	r := newRig(t)
	jobID := r.newJob(t)
	r.stage(t, jobID)

	var liveStatus string
	var liveReport string
	mx := &fakeMuxer{filmMS: 1425000}
	mx.check = func(mux.Job) {
		rec := jobRec(t, r, jobID)
		liveStatus = string(rec.Status)
		liveReport = rec.CheckpointsJSON
	}
	tr := &fakeTranscoder{trimResult: &transcode.TrimResult{BeforeMS: 748256, AfterMS: 748256}}
	w := newWorker(t, r, &fakeExecutor{report: shortDubReport()}, mx, &fakeRescanner{})
	w.transcoder = tr

	processPass(t, w)

	if liveStatus != string(store.SyncJobMuxing) {
		t.Fatalf("status during Mux = %q, want muxing", liveStatus)
	}
	if !strings.Contains(liveReport, `"dub_shortfall_ms":853000`) {
		t.Fatalf("report during Mux = %s, want the shortfall already recorded", liveReport)
	}
}

// TestProcessOnceCoveringDubHasNoShortfall: a dub that reaches the film changes
// nothing — no key and the note untouched.
func TestProcessOnceCoveringDubHasNoShortfall(t *testing.T) {
	r := newRig(t)
	jobID := r.newJob(t)
	r.stage(t, jobID)

	mx := &fakeMuxer{filmMS: 600000}
	tr := &fakeTranscoder{trimResult: &transcode.TrimResult{BeforeMS: 600000, AfterMS: 600000}}
	report := offsetReport(0)
	report.Application = &analyze.Application{Mode: "copy", Note: "copied untouched"}
	w := newWorker(t, r, &fakeExecutor{report: report}, mx, &fakeRescanner{})
	w.transcoder = tr

	processPass(t, w)

	if len(mx.jobs) != 1 {
		t.Fatalf("Mux calls = %d, want 1", len(mx.jobs))
	}
	rec := jobRec(t, r, jobID)
	if rec.Status != store.SyncJobCompleted {
		t.Fatalf("status = %q (%s), want completed", rec.Status, rec.ErrorMessage)
	}
	if strings.Contains(rec.CheckpointsJSON, "dub_shortfall_ms") {
		t.Fatalf("covering dub carries a shortfall: %s", rec.CheckpointsJSON)
	}
	var stored analyze.Report
	if err := json.Unmarshal([]byte(rec.CheckpointsJSON), &stored); err != nil {
		t.Fatalf("unmarshal stored report: %v", err)
	}
	if stored.Application == nil || stored.Application.Note != "copied untouched" {
		t.Fatalf("stored application = %+v, want the note unchanged", stored.Application)
	}
}

// TestProcessOnceDubShortfallBothOutputModes: the finding is computed before
// the output-mode branch, so replace and separate record the same field.
func TestProcessOnceDubShortfallBothOutputModes(t *testing.T) {
	cases := []struct {
		name string
		mode string
	}{
		{"replace", settings.MuxOutputReplace},
		{"separate", settings.MuxOutputSeparate},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			if tc.mode == settings.MuxOutputSeparate {
				outDir := filepath.Join(t.TempDir(), "output")
				if err := os.MkdirAll(outDir, 0o755); err != nil {
					t.Fatalf("mkdir output: %v", err)
				}
				setStoragePaths(t, r.settings, settings.StoragePaths{
					WorkDir:   r.workDir,
					VaultDir:  filepath.Join(t.TempDir(), "vault"),
					OutputDir: outDir,
				})
				setMuxOptions(t, r.settings, settings.MuxOptions{
					OutputMode:  tc.mode,
					ProcessMode: settings.MuxProcessAutomatic,
				})
			}

			jobID := r.newJob(t)
			r.stage(t, jobID)
			mx := &fakeMuxer{filmMS: 1425000}
			tr := &fakeTranscoder{trimResult: &transcode.TrimResult{BeforeMS: 748256, AfterMS: 748256}}
			w := newWorker(t, r, &fakeExecutor{report: shortDubReport()}, mx, &fakeRescanner{})
			w.transcoder = tr

			processPass(t, w)

			if len(mx.jobs) != 1 {
				t.Fatalf("Mux calls = %d, want 1", len(mx.jobs))
			}
			if got := mx.jobs[0].OutputMode; got != tc.mode {
				t.Fatalf("mux output mode = %q, want %q", got, tc.mode)
			}
			var stored analyze.Report
			rec := jobRec(t, r, jobID)
			if err := json.Unmarshal([]byte(rec.CheckpointsJSON), &stored); err != nil {
				t.Fatalf("unmarshal stored report: %v", err)
			}
			if stored.Application == nil || stored.Application.DubShortfallMS != 853000 {
				t.Fatalf("stored application = %+v, want dub_shortfall_ms 853000", stored.Application)
			}
		})
	}
}

// TestProcessOnceRuleEncodeRecordsDubShortfall: the rule/tempo path compares
// Transcode's measured final copy (Result.DurationMS), in the same single
// encode, with no TrimCopy.
func TestProcessOnceRuleEncodeRecordsDubShortfall(t *testing.T) {
	r := newRig(t)
	setAudioRules(t, r, `{"rules":[{"enabled":true,"when":{"source_codecs":["pcm_s16le"],"lang_iso2":"pl"},
		"then":{"codec":"opus","bitrate_bps":96000,"channels":2}}]}`)
	jobID := r.newJob(t)
	r.stage(t, jobID)

	mx := &fakeMuxer{filmMS: 1425000}
	tr := &fakeTranscoder{durationMS: 748256}
	w := newWorker(t, r, &fakeExecutor{report: shortDubReport()}, mx, &fakeRescanner{})
	w.transcoder = tr

	processPass(t, w)

	if len(tr.requests) != 1 {
		t.Fatalf("Transcode calls = %d, want the one rule encode", len(tr.requests))
	}
	if len(tr.trimRequests) != 0 {
		t.Fatalf("TrimCopy ran beside the rule encode: %+v", tr.trimRequests)
	}
	if len(mx.jobs) != 1 {
		t.Fatalf("Mux calls = %d, want 1", len(mx.jobs))
	}
	var stored analyze.Report
	rec := jobRec(t, r, jobID)
	if err := json.Unmarshal([]byte(rec.CheckpointsJSON), &stored); err != nil {
		t.Fatalf("unmarshal stored report: %v", err)
	}
	if stored.Application == nil || stored.Application.DubShortfallMS != 853000 {
		t.Fatalf("stored application = %+v, want dub_shortfall_ms 853000", stored.Application)
	}
	if stored.Application.Mode != "re-encoded" {
		t.Fatalf("application mode = %q, want re-encoded for a rule encode", stored.Application.Mode)
	}
}

// TestProcessOnceFoldsTrimIntoARuleEncode: a matched rule already re-encodes the
// dub, so the cut rides in that same single pass (Request.TrimMS) instead of a
// second TrimCopy, and the amount comes from Result.TrimmedMS (ADR-0027).
func TestProcessOnceFoldsTrimIntoARuleEncode(t *testing.T) {
	r := newRig(t)
	setAudioRules(t, r, `{"rules":[{"enabled":true,"when":{"source_codecs":["pcm_s16le"],"lang_iso2":"pl"},
		"then":{"codec":"opus","bitrate_bps":96000,"channels":2}}]}`)
	jobID := r.newJob(t)
	r.stage(t, jobID)

	mx := &fakeMuxer{filmMS: 600000}
	tr := &fakeTranscoder{trimmedMS: 62500}
	w := newWorker(t, r, &fakeExecutor{report: offsetReport(2500)}, mx, &fakeRescanner{})
	w.transcoder = tr

	processPass(t, w)

	if len(tr.trimRequests) != 0 {
		t.Fatalf("TrimCopy ran for a rule job: %+v", tr.trimRequests)
	}
	if len(tr.requests) != 1 {
		t.Fatalf("Transcode calls = %d, want exactly one pass", len(tr.requests))
	}
	if got := tr.requests[0].TrimMS; got != 597500 {
		t.Fatalf("Transcode TrimMS = %d, want 597500", got)
	}
	if len(mx.jobs) != 1 || mx.jobs[0].AudioPath != tr.requests[0].Output {
		t.Fatalf("mux audio = %+v, want the single encoded output", mx.jobs)
	}
	if got := mx.jobs[0].FilmDurationMS; got != 600000 {
		t.Fatalf("mux film duration = %d, want 600000", got)
	}

	rec := jobRec(t, r, jobID)
	var stored analyze.Report
	if err := json.Unmarshal([]byte(rec.CheckpointsJSON), &stored); err != nil {
		t.Fatalf("unmarshal stored report: %v", err)
	}
	if stored.Application == nil || stored.Application.TrimmedMS != 62500 {
		t.Fatalf("stored application = %+v, want trimmed_ms 62500 from the encode", stored.Application)
	}
	if stored.Application.Mode != "re-encoded" || !strings.Contains(stored.Application.Note, "trimmed 62.500 s past the film") {
		t.Fatalf("stored application = %+v, want a re-encoded note naming the trim", stored.Application)
	}
}

// TestProcessOnceRuleEncodeTrimReplacesTheCopiedMode is the wrong-report case:
// the ordinary one-plateau analysis reports {Mode:"copy", Note:"copied
// untouched"} before a rule and a cut are applied, so a rule-encode + trim job
// must not publish that copy note. The encode rewrote the track, and the report
// must say so (ADR-0027).
func TestProcessOnceRuleEncodeTrimReplacesTheCopiedMode(t *testing.T) {
	r := newRig(t)
	setAudioRules(t, r, `{"rules":[{"enabled":true,"when":{"source_codecs":["pcm_s16le"],"lang_iso2":"pl"},
		"then":{"codec":"opus","bitrate_bps":96000,"channels":2}}]}`)
	jobID := r.newJob(t)
	r.stage(t, jobID)

	report := offsetReport(2500)
	report.Application = &analyze.Application{Mode: "copy", Note: "copied untouched"}

	mx := &fakeMuxer{filmMS: 600000}
	tr := &fakeTranscoder{trimmedMS: 62500}
	w := newWorker(t, r, &fakeExecutor{report: report}, mx, &fakeRescanner{})
	w.transcoder = tr

	processPass(t, w)

	if len(tr.requests) != 1 {
		t.Fatalf("Transcode calls = %d, want the rule's single pass", len(tr.requests))
	}
	rec := jobRec(t, r, jobID)
	if rec.Status != store.SyncJobCompleted {
		t.Fatalf("status = %q (%s), want completed", rec.Status, rec.ErrorMessage)
	}
	var stored analyze.Report
	if err := json.Unmarshal([]byte(rec.CheckpointsJSON), &stored); err != nil {
		t.Fatalf("unmarshal stored report: %v", err)
	}
	if stored.Application == nil {
		t.Fatalf("stored report has no application block: %s", rec.CheckpointsJSON)
	}
	if stored.Application.Mode != "re-encoded" {
		t.Fatalf("application mode = %q, want re-encoded: the rule rewrote the track", stored.Application.Mode)
	}
	if got, want := stored.Application.Note, "re-encoded, trimmed 62.500 s past the film"; got != want {
		t.Fatalf("application note = %q, want %q", got, want)
	}
	if strings.Contains(stored.Application.Note, "copied untouched") {
		t.Fatalf("application note still claims a copy after an encode: %q", stored.Application.Note)
	}
	if stored.Application.TrimmedMS != 62500 {
		t.Fatalf("trimmed_ms = %d, want 62500", stored.Application.TrimmedMS)
	}
}

// TestProcessOnceTrimFailureFailsAtTrimStage: a failed lossless cut is a job
// failure at stage trim, not a mux attempt. Nothing is published, the target
// and the vault track stay byte-identical, and the existing cleanup still
// removes the job staging (ADR-0027).
func TestProcessOnceTrimFailureFailsAtTrimStage(t *testing.T) {
	r := newRig(t)
	jobID := r.newJob(t)
	audio := r.stage(t, jobID)
	vaultPath := filepath.Join(filepath.Dir(r.target), "track.pl.mka")

	targetBefore, err := os.ReadFile(r.target)
	if err != nil {
		t.Fatalf("read target: %v", err)
	}
	vaultBefore, err := os.ReadFile(vaultPath)
	if err != nil {
		t.Fatalf("read vault track: %v", err)
	}

	var logs []string
	mx := &fakeMuxer{filmMS: 600000}
	tr := &fakeTranscoder{trimErr: errors.New("ffmpeg: trim copy failed")}
	w := newWorkerLogging(t, r, &fakeExecutor{report: offsetReport(2500)}, mx, &fakeRescanner{},
		func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) })
	w.transcoder = tr

	processPass(t, w)

	if len(mx.jobs) != 0 {
		t.Fatalf("Mux ran after a failed trim: %+v", mx.jobs)
	}
	if len(tr.requests) != 0 {
		t.Fatalf("Transcode ran after a failed trim: %d requests", len(tr.requests))
	}
	rec := jobRec(t, r, jobID)
	if rec.Status != store.SyncJobFailed || !strings.Contains(rec.ErrorMessage, "trim copy failed") {
		t.Fatalf("job = %q/%q, want failed with the trim error", rec.Status, rec.ErrorMessage)
	}
	failedAtTrim := 0
	for _, line := range logs {
		if strings.Contains(line, fmt.Sprintf("job %d failed at trim", jobID)) {
			failedAtTrim++
		}
	}
	if failedAtTrim != 1 {
		t.Fatalf("failure stage lines = %d in %v, want exactly one naming trim", failedAtTrim, logs)
	}

	targetAfter, err := os.ReadFile(r.target)
	if err != nil {
		t.Fatalf("re-read target: %v", err)
	}
	if string(targetBefore) != string(targetAfter) {
		t.Fatal("target changed after a failed trim")
	}
	vaultAfter, err := os.ReadFile(vaultPath)
	if err != nil {
		t.Fatalf("re-read vault track: %v", err)
	}
	if string(vaultBefore) != string(vaultAfter) {
		t.Fatal("vault track changed after a failed trim")
	}
	if _, err := os.Stat(filepath.Dir(audio)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("job staging should be cleaned after a trim failure, stat err = %v", err)
	}
}

// TestProcessOnceSkipsTrimForPiecewise: a segmented render already tiles the
// film (ADR-0020), so the worker neither probes the film nor offers a cut, and
// the one encode carries no TrimMS.
func TestProcessOnceSkipsTrimForPiecewise(t *testing.T) {
	r := newRig(t)
	jobID := r.newJob(t)
	r.stage(t, jobID)

	mx := &fakeMuxer{filmMS: 600000}
	tr := &fakeTranscoder{}
	w := newWorker(t, r, &fakeExecutor{report: piecewiseCutReport()}, mx, &fakeRescanner{})
	w.transcoder = tr

	processPass(t, w)

	if len(mx.filmCalls) != 0 {
		t.Fatalf("film probe ran for a piecewise job: %v", mx.filmCalls)
	}
	if len(tr.trimRequests) != 0 {
		t.Fatalf("TrimCopy ran for a piecewise job: %+v", tr.trimRequests)
	}
	if len(tr.requests) != 1 {
		t.Fatalf("Transcode calls = %d, want the one segmented render", len(tr.requests))
	}
	if got := tr.requests[0].TrimMS; got != 0 {
		t.Fatalf("segmented render TrimMS = %d, want 0", got)
	}
	if len(mx.jobs) != 1 || mx.jobs[0].FilmDurationMS != 0 {
		t.Fatalf("mux job = %+v, want no film length", mx.jobs)
	}
	rec := jobRec(t, r, jobID)
	if rec.Status != store.SyncJobCompleted {
		t.Fatalf("status = %q (%s), want completed", rec.Status, rec.ErrorMessage)
	}
	if strings.Contains(rec.CheckpointsJSON, "dub_shortfall_ms") {
		t.Fatalf("piecewise job carries a shortfall: %s", rec.CheckpointsJSON)
	}
}

// TestProcessOnceSkipsTrimWhenTheFilmLengthIsUnknown: a probe error or a file
// that states no length disables the trim only — no failure, no cut, no report
// field, and the job publishes exactly as today (ADR-0027). A tool error is
// distinct: it also costs the mux its drift guard, and says so in the log.
func TestProcessOnceSkipsTrimWhenTheFilmLengthIsUnknown(t *testing.T) {
	cases := []struct {
		name      string
		filmMS    int64
		filmErr   error
		wantGuard bool
	}{
		{"no stated length", 0, nil, false},
		{"probe error", 0, errors.New("ffprobe: packet read failed"), false},
		{"tool probe error", 0, fmt.Errorf("%w: packet read failed", mux.ErrTool), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			jobID := r.newJob(t)
			staged := r.stage(t, jobID)

			mx := &fakeMuxer{filmMS: tc.filmMS, filmErr: tc.filmErr}
			tr := &fakeTranscoder{}
			var logs []string
			w := newWorkerLogging(t, r, &fakeExecutor{report: offsetReport(2500)}, mx, &fakeRescanner{},
				func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) })
			w.transcoder = tr

			processPass(t, w)

			if len(mx.filmCalls) != 1 {
				t.Fatalf("film probes = %d, want one attempt", len(mx.filmCalls))
			}
			if len(tr.trimRequests) != 0 || len(tr.requests) != 0 {
				t.Fatalf("trim work happened without a film length: trims=%d encodes=%d",
					len(tr.trimRequests), len(tr.requests))
			}
			if len(mx.jobs) != 1 || mx.jobs[0].AudioPath != staged || mx.jobs[0].FilmDurationMS != 0 {
				t.Fatalf("mux job = %+v, want the staged copy and no film length", mx.jobs)
			}
			rec := jobRec(t, r, jobID)
			if rec.Status != store.SyncJobCompleted {
				t.Fatalf("status = %q (%s), want completed", rec.Status, rec.ErrorMessage)
			}
			if strings.Contains(rec.CheckpointsJSON, "trimmed_ms") {
				t.Fatalf("stored report carries trimmed_ms: %s", rec.CheckpointsJSON)
			}
			if strings.Contains(rec.CheckpointsJSON, "dub_shortfall_ms") {
				t.Fatalf("stored report carries a shortfall without a film length: %s", rec.CheckpointsJSON)
			}
			skipped := 0
			for _, line := range logs {
				if strings.Contains(line, fmt.Sprintf("job %d", jobID)) && strings.Contains(line, "skipping the trim") {
					skipped++
				}
			}
			if skipped != 1 {
				t.Fatalf("skip log lines = %d in %v, want exactly one", skipped, logs)
			}
			guard, generic := 0, 0
			for _, line := range logs {
				if !strings.Contains(line, fmt.Sprintf("job %d", jobID)) {
					continue
				}
				if strings.Contains(line, "drift guard is lost") {
					guard++
				}
				if strings.Contains(line, "film length unavailable") {
					generic++
				}
			}
			if tc.wantGuard {
				if guard != 1 {
					t.Fatalf("lost-guard log lines = %d in %v, want exactly one", guard, logs)
				}
				if generic != 0 {
					t.Fatalf("generic unavailable lines = %d in %v, want the tool-error branch instead", generic, logs)
				}
			} else if guard != 0 {
				t.Fatalf("lost-guard log lines = %d in %v, want none for a non-tool error", guard, logs)
			}
		})
	}
}

// TestProcessOnceSeparateModeMuxesTheTrimmedAudio: separate mode gets the same
// trim as replace mode; the library target is only read (ADR-0011, ADR-0027).
func TestProcessOnceSeparateModeMuxesTheTrimmedAudio(t *testing.T) {
	r := newRig(t)
	outDir := filepath.Join(t.TempDir(), "output")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatalf("mkdir output: %v", err)
	}
	resolvedOut, err := filepath.EvalSymlinks(outDir)
	if err != nil {
		t.Fatalf("resolve output: %v", err)
	}
	vaultDir := filepath.Join(filepath.Dir(outDir), "vault")
	if err := os.MkdirAll(vaultDir, 0o755); err != nil {
		t.Fatalf("mkdir vault: %v", err)
	}
	setStoragePaths(t, r.settings, settings.StoragePaths{
		WorkDir: r.workDir, VaultDir: vaultDir, OutputDir: outDir,
	})
	setMuxOptions(t, r.settings, settings.MuxOptions{
		OutputMode:  settings.MuxOutputSeparate,
		ProcessMode: settings.MuxProcessAutomatic,
	})

	jobID := r.newJob(t)
	r.stage(t, jobID)
	trimmedPath := filepath.Join(r.workDir, "jobs", strconv.FormatInt(jobID, 10), "audio.trimmed.mka")
	dest := filepath.Join(resolvedOut, "Movie (2020) [ArcA310].dubarr.mkv")
	mx := &fakeMuxer{filmMS: 600000, result: mux.Result{OutputPath: dest}}
	tr := &fakeTranscoder{trimResult: &transcode.TrimResult{
		Path: trimmedPath, BeforeMS: 660000, AfterMS: 597500, Trimmed: true,
	}}
	rs := &fakeRescanner{}
	w := newWorker(t, r, &fakeExecutor{report: offsetReport(2500)}, mx, rs)
	w.transcoder = tr

	processPass(t, w)

	if len(mx.jobs) != 1 {
		t.Fatalf("Mux calls = %d, want 1", len(mx.jobs))
	}
	if got := mx.jobs[0].OutputMode; got != settings.MuxOutputSeparate {
		t.Fatalf("mux output mode = %q, want separate", got)
	}
	if got := mx.jobs[0].AudioPath; got != trimmedPath {
		t.Fatalf("mux audio = %q, want the trimmed copy", got)
	}
	if len(rs.rows) != 0 {
		t.Fatalf("rescan ran in separate mode: %+v", rs.rows)
	}
	rec := jobRec(t, r, jobID)
	if rec.Status != store.SyncJobCompleted || rec.OutputPath != dest {
		t.Fatalf("job = %q/%q, want completed at %q", rec.Status, rec.OutputPath, dest)
	}
	var stored analyze.Report
	if err := json.Unmarshal([]byte(rec.CheckpointsJSON), &stored); err != nil {
		t.Fatalf("unmarshal stored report: %v", err)
	}
	if stored.Application == nil || stored.Application.TrimmedMS != 62500 {
		t.Fatalf("stored application = %+v, want trimmed_ms 62500", stored.Application)
	}
}

// TestProcessOncePersistsReportConfidenceScore pins the worker's hand-off: the
// analysed report's confidence scalar is persisted with the report, so a job
// that run to completion exposes 100 × the median checkpoint quality.
func TestProcessOncePersistsReportConfidenceScore(t *testing.T) {
	r := newRig(t)
	setManualMux(t, r)
	jobID := r.newJob(t)
	if err := r.store.RequestSyncJobMux(context.Background(), jobID); err != nil {
		t.Fatalf("RequestSyncJobMux: %v", err)
	}

	report := stableReport()
	report.Qualities = []float64{0.9, 0.7, 0.5}
	ex := &fakeExecutor{report: report}
	w := newWorker(t, r, ex, &fakeMuxer{}, &fakeRescanner{})
	processPass(t, w)

	rec := jobRec(t, r, jobID)
	if rec.Status != store.SyncJobCompleted {
		t.Fatalf("status = %q (%s), want completed", rec.Status, rec.ErrorMessage)
	}
	if rec.ConfidenceScore != 70 {
		t.Errorf("confidence_score = %v, want 70 (100 × median quality)", rec.ConfidenceScore)
	}
}

// setTrackSourceFPS gives the rig's vault track the frame rate the rate gate
// cross-checks against. The column is metadata the analysis reads, not timing.
func setTrackSourceFPS(t *testing.T, r *rig, fps float64) {
	t.Helper()
	if _, err := r.store.DB.Exec(`UPDATE audio_tracks SET source_fps = ? WHERE id = ?`, fps, r.trackID); err != nil {
		t.Fatalf("set source fps: %v", err)
	}
}

// palRateReport is the live shrek2/pal shape: a drifting report with the stored
// fit's slope and intercept and the measured (not yet snapped) tempo factor.
func palRateReport() analyze.Report {
	return analyze.Report{
		Verdict:        analyze.VerdictDrifting,
		Classification: analyze.ClassificationDrifting,
		SyncMethod:     "same_lang_reference",
		OffsetsMS:      []float64{-23680, -19100, -12860, -11100, -7720, -7720},
		Fit: &analyze.LineFit{
			SlopeMSPerSec: 41.4083,
			InterceptMS:   -23680,
			MaxResidualMS: 2885.69,
			Points:        6,
			Shape:         analyze.ShapeDrift,
			TempoFactor:   0.95859,
		},
	}
}

// livePALFit fits the six stored shrek2/pal checkpoints through the U3 gate. It
// lands on ShapeInsufficient with RateSuspect (three confident points, six
// monotonic trusted ones), never on a tempo factor.
func livePALFit(t *testing.T) analyze.LineFit {
	t.Helper()
	positions := []float64{0, 48.8575, 135.172, 221.486375, 307.800875, 385.429875}
	offsets := []float64{-23680, -19100, -12860, -11100, -7720, -7720}
	qualities := []float64{0.342, 0.206, 0.191, 0.203, 0.121, 0.132}
	windows := make([]analyze.Window, len(positions))
	for i, p := range positions {
		windows[i] = analyze.Window{FilmStartSec: p}
	}
	return analyze.FitTimeline(windows, offsets, qualities, nil, analyze.DefaultThresholds)
}

// TestConfirmRateSnapsAndFallsBack pins the target/donor cross-check: snap to
// the container ratio within 0.2 %, keep the measured factor between 0.2 % and
// 0.5 %, refuse anything further apart, and skip the check when a rate is
// unknown. The container ratio is targetFPS/donorFPS: the stored vault track
// (source_fps) is the donor side, the target file's probe is the target side
// (ADR-0032).
func TestConfirmRateSnapsAndFallsBack(t *testing.T) {
	cases := []struct {
		name      string
		measured  float64
		targetFPS float64
		donorFPS  float64
		want      float64
		wantMode  string
		wantErr   bool
	}{
		{"snaps to the container", 0.9586, 24000.0 / 1001.0, 25, 24000.0 / 1001.0 / 25, store.SpeedModePALPitchRestore, false},
		{"keeps a factor just outside the snap band", 0.9615, 24000.0 / 1001.0, 25, 0.9615, store.SpeedModePALPitchRestore, false},
		{"keeps a measured factor between the bands", 0.9625, 24000.0 / 1001.0, 25, 0.9625, store.SpeedModePALPitchRestore, false},
		{"refuses a factor just outside the keep band", 0.9645, 24000.0 / 1001.0, 25, 0, "", true},
		{"refuses a disagreement above 0.5 percent", 0.99, 24000.0 / 1001.0, 25, 0, "", true},
		{"uses the measured factor without frame rates", 0.97, 0, 0, 0.97, store.SpeedModePreservePitch, false},
		{"keeps the measured factor with an unknown donor rate", 0.9586, 24000.0 / 1001.0, 0, 0.9586, store.SpeedModePALPitchRestore, false},
		{"keeps the measured factor with an unknown target rate", 0.9586, 0, 25, 0.9586, store.SpeedModePALPitchRestore, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			mx := &fakeMuxer{frameRate: tc.targetFPS}
			w := newWorker(t, r, &fakeExecutor{}, mx, &fakeRescanner{})
			rec := store.SyncJobRecord{ID: 1, TargetVideoPath: r.target}
			track := store.VaultTrackRecord{SourceFPS: tc.donorFPS}
			fit := &analyze.LineFit{Shape: analyze.ShapeDrift, TempoFactor: tc.measured,
				SlopeMSPerSec: (1 - tc.measured) * 1000}

			err := w.confirmRate(context.Background(), rec, track, fit)
			if tc.wantErr {
				if !errors.Is(err, ErrRateUnconfirmed) {
					t.Fatalf("confirmRate error = %v, want ErrRateUnconfirmed", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("confirmRate: %v", err)
			}
			if math.Abs(fit.TempoFactor-tc.want) > 1e-9 {
				t.Errorf("TempoFactor = %.9f, want %.9f", fit.TempoFactor, tc.want)
			}
			if want := (1 - tc.want) * 1000; math.Abs(fit.SlopeMSPerSec-want) > 1e-9 {
				t.Errorf("SlopeMSPerSec = %.6f, want %.6f", fit.SlopeMSPerSec, want)
			}
			if fit.SpeedMode != tc.wantMode {
				t.Errorf("SpeedMode = %q, want %q", fit.SpeedMode, tc.wantMode)
			}
		})
	}
}

// TestConfirmRateLogsWhenARateIsUnknown pins the diagnostic the unknown path
// emits: the cross-check is skipped, not failed, and the measured factor is
// the one the encode will use.
func TestConfirmRateLogsWhenARateIsUnknown(t *testing.T) {
	cases := []struct {
		name      string
		targetFPS float64
		donorFPS  float64
	}{
		{"donor unknown", 24000.0 / 1001.0, 0},
		{"target unknown", 0, 25},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			var logs []string
			w := newWorkerLogging(t, r, &fakeExecutor{}, &fakeMuxer{frameRate: tc.targetFPS}, &fakeRescanner{},
				func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) })
			rec := store.SyncJobRecord{ID: 4, TargetVideoPath: r.target}
			track := store.VaultTrackRecord{SourceFPS: tc.donorFPS}
			fit := &analyze.LineFit{Shape: analyze.ShapeDrift, TempoFactor: 0.9586,
				SlopeMSPerSec: (1 - 0.9586) * 1000}

			if err := w.confirmRate(context.Background(), rec, track, fit); err != nil {
				t.Fatalf("confirmRate: %v", err)
			}
			if math.Abs(fit.TempoFactor-0.9586) > 1e-9 {
				t.Fatalf("TempoFactor = %.9f, want the measured 0.9586", fit.TempoFactor)
			}
			var found string
			for _, line := range logs {
				if strings.Contains(line, "frame-rate cross-check skipped") {
					found = line
					break
				}
			}
			if found == "" {
				t.Fatalf("logs = %q, want the cross-check skip line", logs)
			}
			for _, want := range []string{"job 4", fmt.Sprintf("target %.3f fps", tc.targetFPS),
				fmt.Sprintf("donor %.3f fps", tc.donorFPS), "using the measured tempo 0.95860"} {
				if !strings.Contains(found, want) {
					t.Errorf("log %q missing %q", found, want)
				}
			}
		})
	}
}

// TestSpeedModeFor pins the PAL distinction: 25 -> 23.976 is the PAL pitch
// restore, a 24 -> 23.976 correction is not, and a factor-only fallback still
// recognises the standard PAL factors.
func TestSpeedModeFor(t *testing.T) {
	cases := []struct {
		name                string
		donorFPS, targetFPS float64
		factor              float64
		want                string
	}{
		{"PAL 25 to 23.976", 25, 24000.0 / 1001.0, 24000.0 / 1001.0 / 25, store.SpeedModePALPitchRestore},
		{"film 24 to 23.976", 24, 24000.0 / 1001.0, 24000.0 / 1001.0 / 24, store.SpeedModePreservePitch},
		{"factor only 0.95904", 0, 0, 0.95904, store.SpeedModePALPitchRestore},
		{"factor only 0.96", 0, 0, 0.96, store.SpeedModePALPitchRestore},
		{"factor only 0.95", 0, 0, 0.95, store.SpeedModePreservePitch},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := speedModeFor(tc.donorFPS, tc.targetFPS, tc.factor); got != tc.want {
				t.Fatalf("speedModeFor(%v, %v, %v) = %q, want %q",
					tc.donorFPS, tc.targetFPS, tc.factor, got, tc.want)
			}
		})
	}
}

// TestProcessOnceAppliesPALSnapInOneEncode is #312 end to end: the measured
// 0.95859 is snapped to the container's 25 -> 23.976 ratio, one encode applies
// it, the mux shifts by intercept/factor, and the row records the factor and
// the PAL speed mode. The stored source_fps = 25 is the donor side and the
// probed target is 24000/1001; swapping them gives 1.0427, which is outside
// both bands, so this also pins ADR-0032's mapping.
func TestProcessOnceAppliesPALSnapInOneEncode(t *testing.T) {
	r := newRig(t)
	setTrackSourceFPS(t, r, 25)
	jobID := r.newJob(t)
	staged := r.stage(t, jobID)

	mx := &fakeMuxer{frameRate: 24000.0 / 1001.0}
	tr := &fakeTranscoder{}
	w := newWorker(t, r, &fakeExecutor{report: palRateReport()}, mx, &fakeRescanner{})
	w.transcoder = tr

	processPass(t, w)
	if len(tr.requests) != 1 {
		t.Fatalf("Transcode calls = %d, want exactly 1", len(tr.requests))
	}
	const snapped = 24000.0 / 1001.0 / 25 // 0.95904…
	if got := tr.requests[0].Input; got != staged {
		t.Fatalf("transcode input = %q, want the staged copy %q", got, staged)
	}
	if got := tr.requests[0].Plan.TempoFactor; math.Abs(got-snapped) > 1e-9 {
		t.Fatalf("plan tempo factor = %.9f, want the snapped container ratio %.9f", got, snapped)
	}
	if got := tr.requests[0].Plan.TempoFactor; math.Abs(got-0.95904) > 1e-5 {
		t.Fatalf("plan tempo factor = %.9f, want 0.95904 within 1e-5", got)
	}
	if len(mx.jobs) != 1 {
		t.Fatalf("Mux calls = %d, want 1", len(mx.jobs))
	}
	wantOffset := int64(math.Round(-23680 / snapped))
	if got := mx.jobs[0].SyncOffsetMS; got != wantOffset {
		t.Fatalf("mux offset = %d, want round(intercept/factor) = %d", got, wantOffset)
	}
	rec := jobRec(t, r, jobID)
	if rec.Status != store.SyncJobCompleted {
		t.Fatalf("status = %q (%s), want completed", rec.Status, rec.ErrorMessage)
	}
	if math.Abs(rec.DetectedFPSRatio-snapped) > 1e-9 {
		t.Errorf("detected_fps_ratio = %.9f, want %.9f", rec.DetectedFPSRatio, snapped)
	}
	if rec.SpeedMode != store.SpeedModePALPitchRestore {
		t.Errorf("speed_mode = %q, want %q", rec.SpeedMode, store.SpeedModePALPitchRestore)
	}
	if rec.CalculatedOffsetMS != wantOffset {
		t.Errorf("calculated_offset_ms = %d, want the mux offset %d", rec.CalculatedOffsetMS, wantOffset)
	}
	var stored analyze.Report
	if err := json.Unmarshal([]byte(rec.CheckpointsJSON), &stored); err != nil {
		t.Fatalf("unmarshal stored report: %v", err)
	}
	if stored.Fit == nil || math.Abs(stored.Fit.SlopeMSPerSec-40.9590410) > 1e-6 {
		t.Fatalf("stored slope = %+v, want (1-0.95904)*1000 = 40.96 ms/s", stored.Fit)
	}
}

// TestProcessOnceUnknownSourceFPSKeepsTheMeasuredFactor is the reused-row
// regression: a vault track stored before ingest carried the donor rate has
// source_fps = 0, so confirmRate has no donor side for targetFPS/donorFPS. The
// measured factor stands, the factor-only PAL recognition still names it, and
// the job completes instead of snapping to a fabricated container ratio.
func TestProcessOnceUnknownSourceFPSKeepsTheMeasuredFactor(t *testing.T) {
	r := newRig(t)
	// Deliberately no setTrackSourceFPS: the rig's track is a pre-change row.
	jobID := r.newJob(t)
	r.stage(t, jobID)

	mx := &fakeMuxer{frameRate: 24000.0 / 1001.0}
	tr := &fakeTranscoder{}
	w := newWorker(t, r, &fakeExecutor{report: palRateReport()}, mx, &fakeRescanner{})
	w.transcoder = tr

	processPass(t, w)
	if len(tr.requests) != 1 {
		t.Fatalf("Transcode calls = %d, want exactly 1", len(tr.requests))
	}
	const measured = 0.95859
	if got := tr.requests[0].Plan.TempoFactor; math.Abs(got-measured) > 1e-9 {
		t.Fatalf("plan tempo factor = %.9f, want the measured %.5f", got, measured)
	}
	if len(mx.jobs) != 1 {
		t.Fatalf("Mux calls = %d, want 1", len(mx.jobs))
	}
	rec := jobRec(t, r, jobID)
	if rec.Status != store.SyncJobCompleted {
		t.Fatalf("status = %q (%s), want completed", rec.Status, rec.ErrorMessage)
	}
	if math.Abs(rec.DetectedFPSRatio-measured) > 1e-9 {
		t.Errorf("detected_fps_ratio = %.9f, want the measured %.5f", rec.DetectedFPSRatio, measured)
	}
	if rec.SpeedMode != store.SpeedModePALPitchRestore {
		t.Errorf("speed_mode = %q, want %q (factor-only recognition)", rec.SpeedMode, store.SpeedModePALPitchRestore)
	}
}

// TestProcessOnceRateDisagreementFailsTerminally: a measured factor more than
// 0.5 % from the container ratio is a terminal refusal before any encode or
// mux, with no offset published.
func TestProcessOnceRateDisagreementFailsTerminally(t *testing.T) {
	r := newRig(t)
	setTrackSourceFPS(t, r, 25)
	jobID := r.newJob(t)
	r.stage(t, jobID)

	report := palRateReport()
	report.Fit.SlopeMSPerSec = 10
	report.Fit.TempoFactor = 0.99
	report.Fit.MaxResidualMS = 5
	mx := &fakeMuxer{frameRate: 24000.0 / 1001.0}
	tr := &fakeTranscoder{}
	w := newWorker(t, r, &fakeExecutor{report: report}, mx, &fakeRescanner{})
	w.transcoder = tr

	processPass(t, w)
	rec := jobRec(t, r, jobID)
	if rec.Status != store.SyncJobFailed {
		t.Fatalf("status = %q, want failed (not needs_review)", rec.Status)
	}
	for _, want := range []string{"rate difference could not be confirmed", "0.99000", "0.95904"} {
		if !strings.Contains(rec.ErrorMessage, want) {
			t.Errorf("error %q missing %q", rec.ErrorMessage, want)
		}
	}
	if len(tr.requests) != 0 || len(mx.jobs) != 0 {
		t.Fatalf("transcode/mux calls = %d/%d, want 0/0", len(tr.requests), len(mx.jobs))
	}
	if rec.CalculatedOffsetMS != 0 {
		t.Fatalf("calculated_offset_ms = %d, want 0 (never a ramp median)", rec.CalculatedOffsetMS)
	}
}

// TestProcessOnceUnconfirmedRampFailsTerminally is the live PAL row: the fit
// cannot confirm a rate (RateSuspect), so the job fails instead of publishing
// the median of a ramped checkpoint set.
func TestProcessOnceUnconfirmedRampFailsTerminally(t *testing.T) {
	r := newRig(t)
	jobID := r.newJob(t)
	r.stage(t, jobID)

	fit := livePALFit(t)
	if fit.RateSuspect != true || fit.TempoFactor != 0 {
		t.Fatalf("fit = %+v, want RateSuspect true and no tempo factor", fit)
	}
	report := palRateReport()
	report.Fit = &fit

	mx := &fakeMuxer{}
	tr := &fakeTranscoder{}
	w := newWorker(t, r, &fakeExecutor{report: report}, mx, &fakeRescanner{})
	w.transcoder = tr

	processPass(t, w)
	rec := jobRec(t, r, jobID)
	if rec.Status != store.SyncJobFailed {
		t.Fatalf("status = %q, want failed (not needs_review)", rec.Status)
	}
	if !strings.Contains(rec.ErrorMessage, "rate difference could not be confirmed") {
		t.Errorf("error = %q, want a rate refusal", rec.ErrorMessage)
	}
	if rec.CalculatedOffsetMS != 0 {
		t.Fatalf("calculated_offset_ms = %d, want 0", rec.CalculatedOffsetMS)
	}
	if len(tr.requests) != 0 || len(mx.jobs) != 0 {
		t.Fatalf("transcode/mux calls = %d/%d, want 0/0", len(tr.requests), len(mx.jobs))
	}
	var stored analyze.Report
	if err := json.Unmarshal([]byte(rec.CheckpointsJSON), &stored); err != nil {
		t.Fatalf("unmarshal stored report: %v", err)
	}
	if stored.Fit == nil || !stored.Fit.RateSuspect {
		t.Fatalf("stored fit = %+v, want rate_suspect true", stored.Fit)
	}
}

// TestProcessOnceTempoFactorOutOfRangeFailsTerminally: analyze can no longer
// emit a factor outside 0.5..2.0, so this hands the worker a stored-style
// report to prove its own validation still refuses one, terminally.
func TestProcessOnceTempoFactorOutOfRangeFailsTerminally(t *testing.T) {
	r := newRig(t)
	jobID := r.newJob(t)
	r.stage(t, jobID)

	report := analyze.Report{
		Verdict:   analyze.VerdictDrifting,
		OffsetsMS: []float64{0, 100, 200, 300},
		Fit: &analyze.LineFit{
			Shape:         analyze.ShapeDrift,
			SlopeMSPerSec: 600,
			InterceptMS:   -1000,
			TempoFactor:   0.4,
			MaxResidualMS: 10,
		},
	}
	mx := &fakeMuxer{}
	tr := &fakeTranscoder{}
	w := newWorker(t, r, &fakeExecutor{report: report}, mx, &fakeRescanner{})
	w.transcoder = tr

	processPass(t, w)
	rec := jobRec(t, r, jobID)
	if rec.Status != store.SyncJobFailed {
		t.Fatalf("status = %q, want failed", rec.Status)
	}
	for _, want := range []string{"rate difference could not be confirmed", "0.40000", "0.5", "2.0"} {
		if !strings.Contains(rec.ErrorMessage, want) {
			t.Errorf("error %q missing %q", rec.ErrorMessage, want)
		}
	}
	if rec.CalculatedOffsetMS != 0 {
		t.Fatalf("calculated_offset_ms = %d, want 0", rec.CalculatedOffsetMS)
	}
	if len(tr.requests) != 0 || len(mx.jobs) != 0 {
		t.Fatalf("transcode/mux calls = %d/%d, want 0/0", len(tr.requests), len(mx.jobs))
	}
}

// TestAppliedOffsetUnconfirmedRampIsZero pins the #312 rule that a refused ramp
// never records its median as the applied shift.
func TestAppliedOffsetUnconfirmedRampIsZero(t *testing.T) {
	report := analyze.Report{
		Verdict:   analyze.VerdictDrifting,
		OffsetsMS: []float64{-23680, -19100, -12860, -11100, -7720, -7720},
		Fit:       &analyze.LineFit{Shape: analyze.ShapeInsufficient, RateSuspect: true, SlopeMSPerSec: 41.4083},
	}
	if got := appliedOffset(report, nil); got != 0 {
		t.Fatalf("appliedOffset = %d, want 0 for an unconfirmed ramp", got)
	}
}

// TestRecordSpeedAfterParkAndAfterFailure pins the diagnostic columns the
// worker writes after each report: 1.0/none for an ordinary run and for a
// failed unconfirmed ramp, and the tempo values after a successful tempo run.
// In Manual mode one Start owns the whole sync (#311), so the successful cases
// end completed rather than parked — the columns are written at the park and
// again at the finish, and the row carries what the encode applied.
func TestRecordSpeedAfterParkAndAfterFailure(t *testing.T) {
	t.Run("normal park", func(t *testing.T) {
		r := newRig(t)
		setManualMux(t, r)
		jobID := r.newJob(t)
		r.stage(t, jobID)
		if err := r.store.RequestSyncJobMux(context.Background(), jobID); err != nil {
			t.Fatalf("RequestSyncJobMux: %v", err)
		}

		w := newWorker(t, r, &fakeExecutor{report: stableReport()}, &fakeMuxer{}, &fakeRescanner{})
		processPass(t, w)
		rec := jobRec(t, r, jobID)
		if rec.Status != store.SyncJobCompleted {
			t.Fatalf("status = %q (%s), want completed", rec.Status, rec.ErrorMessage)
		}
		if rec.DetectedFPSRatio != 1.0 || rec.SpeedMode != store.SpeedModeNone {
			t.Fatalf("speed columns = %v/%q, want 1.0/none", rec.DetectedFPSRatio, rec.SpeedMode)
		}
	})

	t.Run("tempo park", func(t *testing.T) {
		r := newRig(t)
		setManualMux(t, r)
		setTrackSourceFPS(t, r, 25)
		jobID := r.newJob(t)
		r.stage(t, jobID)
		if err := r.store.RequestSyncJobMux(context.Background(), jobID); err != nil {
			t.Fatalf("RequestSyncJobMux: %v", err)
		}

		mx := &fakeMuxer{frameRate: 24000.0 / 1001.0}
		w := newWorker(t, r, &fakeExecutor{report: palRateReport()}, mx, &fakeRescanner{})
		w.transcoder = &fakeTranscoder{}
		processPass(t, w)
		rec := jobRec(t, r, jobID)
		if rec.Status != store.SyncJobCompleted {
			t.Fatalf("status = %q (%s), want completed", rec.Status, rec.ErrorMessage)
		}
		if math.Abs(rec.DetectedFPSRatio-24000.0/1001.0/25) > 1e-9 {
			t.Fatalf("detected_fps_ratio = %.9f, want the snapped factor", rec.DetectedFPSRatio)
		}
		if rec.SpeedMode != store.SpeedModePALPitchRestore {
			t.Fatalf("speed_mode = %q, want pal_pitch_restore", rec.SpeedMode)
		}
	})

	t.Run("failed unconfirmed ramp", func(t *testing.T) {
		r := newRig(t)
		jobID := r.newJob(t)
		r.stage(t, jobID)

		fit := livePALFit(t)
		report := palRateReport()
		report.Fit = &fit
		w := newWorker(t, r, &fakeExecutor{report: report}, &fakeMuxer{}, &fakeRescanner{})
		w.transcoder = &fakeTranscoder{}
		processPass(t, w)
		rec := jobRec(t, r, jobID)
		if rec.Status != store.SyncJobFailed {
			t.Fatalf("status = %q, want failed", rec.Status)
		}
		if rec.DetectedFPSRatio != 1.0 || rec.SpeedMode != store.SpeedModeNone {
			t.Fatalf("speed columns = %v/%q, want 1.0/none on a refusal", rec.DetectedFPSRatio, rec.SpeedMode)
		}
	})
}

// TestProcessOnceUnreliableConfirmedDriftParks pins the boundary of the rate
// refusal: a confirmed drift fit beside an unreliable verdict is not a clock
// difference the worker may fail on. The verdict publishes nothing, so ADR-0030
// parks it for a hint; a terminal failure would sit outside ADR-0032's
// exception and contradict the fit's own residuals.
func TestProcessOnceUnreliableConfirmedDriftParks(t *testing.T) {
	r := newRig(t)
	jobID := r.newJob(t)
	r.stage(t, jobID)

	// One weak checkpoint among five confident inliers: the verdict is
	// unreliable, the rate gate could confirm the line.
	report := analyze.Report{
		Verdict:        analyze.VerdictUnreliable,
		Classification: analyze.ClassificationUnreliable,
		SyncMethod:     "same_lang_reference",
		OffsetsMS:      []float64{-23680, -21100, -18640, -16180, -13620, -11100},
		Qualities:      []float64{0.04, 0.9, 0.9, 0.9, 0.9, 0.9},
		Fit: &analyze.LineFit{
			SlopeMSPerSec: 40.96,
			InterceptMS:   -23680,
			MaxResidualMS: 12,
			Points:        5,
			Shape:         analyze.ShapeDrift,
			TempoFactor:   0.95904,
		},
	}
	mx := &fakeMuxer{frameRate: 24000.0 / 1001.0}
	tr := &fakeTranscoder{}
	w := newWorker(t, r, &fakeExecutor{report: report}, mx, &fakeRescanner{})
	w.transcoder = tr

	processPass(t, w)

	if len(tr.requests) != 0 || len(mx.jobs) != 0 {
		t.Fatalf("transcodes = %d, muxes = %d; want none for a parked unreliable report",
			len(tr.requests), len(mx.jobs))
	}
	rec := jobRec(t, r, jobID)
	if rec.Status != store.SyncJobNeedsReview {
		t.Fatalf("status = %q (%s), want needs_review: a reviewable verdict parks",
			rec.Status, rec.ErrorMessage)
	}
	if rec.ErrorMessage != "" {
		t.Fatalf("error_message = %q, want empty on a review park", rec.ErrorMessage)
	}
	// The parked row labels the fit's own line, not the ramp median: the median
	// of this set is -17410, which is half the drift, while the fitted intercept
	// is where the measured line crosses t = 0.
	if want := int64(math.Round(report.Fit.InterceptMS)); rec.CalculatedOffsetMS != want {
		t.Fatalf("calculated_offset_ms = %d, want the fit intercept %d (not the median %d)",
			rec.CalculatedOffsetMS, want, medianOffsetMS(report.OffsetsMS))
	}
}

// TestMuxJobReconfirmsTheOffsetWhenTheContainerRateMoves pins #312's mux
// hand-off: the analysis re-snaps a factor to the container rate it measured,
// and the mux re-confirms against the live container. When the target's rate
// moved inside the 0.2 % band while the job waited, the factor snaps to the new
// ratio and the offset must travel with it — never the stored offset computed
// for the old factor.
func TestMuxJobReconfirmsTheOffsetWhenTheContainerRateMoves(t *testing.T) {
	r := newRig(t)
	setManualMux(t, r)
	setTrackSourceFPS(t, r, 25)
	jobID := r.newJob(t)
	ctx := context.Background()

	// Park the row exactly as the analysis pass would: the factor snapped to
	// the 25 -> 23.976 container ratio, the offset that factor implies.
	const palRatio = 24000.0 / 1001.0 / 25
	report := palRateReport()
	report.Fit.TempoFactor = palRatio
	report.Fit.SlopeMSPerSec = (1 - palRatio) * 1000
	report.Fit.TempoApplied = true
	report.Fit.SpeedMode = store.SpeedModePALPitchRestore
	staleOffset := int64(math.Round(report.Fit.InterceptMS / palRatio))
	if ok, err := r.store.ClaimSyncJob(ctx, jobID, true); err != nil || !ok {
		t.Fatalf("ClaimSyncJob(%d) = %v/%v", jobID, ok, err)
	}
	if err := r.store.RecordSyncJobReport(ctx, jobID, string(report.SyncMethod), staleOffset,
		report.ConfidenceScore(), report, "", "", ""); err != nil {
		t.Fatalf("RecordSyncJobReport: %v", err)
	}
	if ok, err := r.store.ParkSyncJobForReview(ctx, jobID); err != nil || !ok {
		t.Fatalf("ParkSyncJobForReview(%d) = %v/%v", jobID, ok, err)
	}
	if err := r.store.RecordSyncJobSpeed(ctx, jobID, palRatio, store.SpeedModePALPitchRestore); err != nil {
		t.Fatalf("RecordSyncJobSpeed: %v", err)
	}
	if rec := jobRec(t, r, jobID); rec.Status != store.SyncJobReadyForReview {
		t.Fatalf("status before the mux = %q (%s), want ready_for_review", rec.Status, rec.ErrorMessage)
	}

	// The container now reports 24 fps. That is within 0.2 % of the stored
	// 0.95904, so the mux path snaps to 0.96 instead of refusing. #311: the
	// marker on a parked row is what starts its mux in Manual mode.
	const newRatio = 24.0 / 25
	mx := &fakeMuxer{frameRate: 24}
	w := newWorker(t, r, &fakeExecutor{report: report}, mx, &fakeRescanner{})
	w.transcoder = &fakeTranscoder{}
	if err := r.store.RequestSyncJobMux(ctx, jobID); err != nil {
		t.Fatalf("RequestSyncJobMux: %v", err)
	}
	processPass(t, w)

	if len(mx.jobs) != 1 {
		t.Fatalf("Mux calls = %d, want 1", len(mx.jobs))
	}
	wantOffset := int64(math.Round(palRateReport().Fit.InterceptMS / newRatio))
	if got := mx.jobs[0].SyncOffsetMS; got != wantOffset {
		t.Fatalf("mux offset = %d, want %d for the re-snapped factor %.5f (stale offset was %d)",
			got, wantOffset, newRatio, staleOffset)
	}
	rec := jobRec(t, r, jobID)
	if rec.Status != store.SyncJobCompleted {
		t.Fatalf("status = %q (%s), want completed", rec.Status, rec.ErrorMessage)
	}
	if rec.CalculatedOffsetMS != wantOffset {
		t.Errorf("calculated_offset_ms = %d, want the mux's %d", rec.CalculatedOffsetMS, wantOffset)
	}
	if math.Abs(rec.DetectedFPSRatio-newRatio) > 1e-9 {
		t.Errorf("detected_fps_ratio = %.9f, want the re-snapped %.9f", rec.DetectedFPSRatio, newRatio)
	}
}
