package syncworker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Subject412/dubarr/backend/internal/analyze"
	"github.com/Subject412/dubarr/backend/internal/arrrescan"
	"github.com/Subject412/dubarr/backend/internal/mux"
	"github.com/Subject412/dubarr/backend/internal/probe"
	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
	syncengine "github.com/Subject412/dubarr/backend/internal/sync"
	"github.com/Subject412/dubarr/backend/internal/syncjob"
	"github.com/Subject412/dubarr/backend/internal/transcode"
)

// fakeDecrypter stands in for the AES secret store; arrrescan only needs a
// non-empty API key for the mock arr server.
type fakeDecrypter struct{}

func (fakeDecrypter) DecryptString([]byte) (string, error) { return "test-api-key", nil }

// seedLibraryRoot records a library root on an arr mirror row: the vault
// projection reads its roots from arr_library_cache.root_folder_path now that
// storage.paths.media_roots has retired (ADR-0025). A fixture that configured a
// root but wrote no cache row would project outside_media_roots. The fixture
// instance created when no instance of that kind exists is disabled, so nothing
// here reaches an arr through it.
func seedLibraryRoot(t *testing.T, st *store.Store, mediaType, root string) {
	t.Helper()
	ctx := context.Background()
	kind := "radarr"
	if mediaType == "episode" {
		kind = "sonarr"
	}
	var instanceID int64
	err := st.DB.QueryRowContext(ctx,
		`SELECT id FROM arr_instances WHERE type = ? ORDER BY id LIMIT 1`, kind).Scan(&instanceID)
	if errors.Is(err, sql.ErrNoRows) {
		res, ierr := st.DB.ExecContext(ctx,
			`INSERT INTO arr_instances (name, type, base_url, api_key_enc, api_key_last4, enabled)
			 VALUES ('fixture-roots', ?, 'http://fixture.invalid', X'00', '0000', 0)`, kind)
		if ierr != nil {
			t.Fatalf("insert fixture arr instance: %v", ierr)
		}
		if instanceID, ierr = res.LastInsertId(); ierr != nil {
			t.Fatalf("fixture arr instance id: %v", ierr)
		}
	} else if err != nil {
		t.Fatalf("read arr instance: %v", err)
	}
	// 0006 makes (instance, media type, external_item_id) unique. Arr ids are
	// positive, so one below the current minimum is a free fixture id.
	if _, err := st.DB.ExecContext(ctx,
		`INSERT INTO arr_library_cache
		 (arr_instance_id, media_type, external_item_id, title, media_folder_path,
		  root_folder_path, eligibility_status)
		 VALUES (?, ?,
		         (SELECT COALESCE(MIN(external_item_id), 0) - 1
		            FROM arr_library_cache WHERE arr_instance_id = ? AND media_type = ?),
		         'fixture root', ?, ?, 'missing_target')`,
		instanceID, mediaType, instanceID, mediaType, root, root); err != nil {
		t.Fatalf("seed library root %s: %v", root, err)
	}
}

type arrCapture struct {
	mu     sync.Mutex
	bodies []string
}

func (c *arrCapture) record(body string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.bodies = append(c.bodies, body)
}

func (c *arrCapture) snapshot() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.bodies...)
}

// TestProcessOnceRunsRealExecuteMuxRescanChain is the M5-3 acceptance path:
// the in-process engine analyses staged synthetic audio, mkvmerge publishes the
// track into the target, and the real arr client posts a Radarr rescan.
func TestProcessOnceRunsRealExecuteMuxRescanChain(t *testing.T) {
	for _, tool := range []string{"ffmpeg", "ffprobe", "mkvmerge"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not on PATH", tool)
		}
	}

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
	// The subject is the chain, not the shipped default: pin the balanced/off section.
	legacy, err := json.Marshal(settings.StrategyOptions(analyze.DefaultStrategy()))
	if err != nil {
		t.Fatalf("marshal legacy strategy: %v", err)
	}
	if err := ss.Set(context.Background(), settings.KeySyncStrategy, legacy); err != nil {
		t.Fatalf("pin legacy strategy: %v", err)
	}
	// One pass must carry the job from analysis through the mux, so this test
	// runs the Automatic mode the Mux Queue switch enables.
	muxRaw, err := json.Marshal(settings.MuxOptions{
		OutputMode:  settings.MuxOutputReplace,
		ProcessMode: settings.MuxProcessAutomatic,
	})
	if err != nil {
		t.Fatalf("marshal mux.options: %v", err)
	}
	if err := ss.Set(context.Background(), settings.KeyMuxOptions, muxRaw); err != nil {
		t.Fatalf("set mux.options: %v", err)
	}
	work := filepath.Join(dir, "work")
	media := filepath.Join(dir, "library")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(media, 0o700); err != nil {
		t.Fatal(err)
	}
	storageRaw, _ := json.Marshal(settings.StoragePaths{
		WorkDir: work, VaultDir: filepath.Join(dir, "vault"),
	})
	if err := ss.Set(context.Background(), settings.KeyStoragePaths, storageRaw); err != nil {
		t.Fatalf("set storage: %v", err)
	}
	seedLibraryRoot(t, st, "movie", media)

	const sampleRate = 8000
	base := noise16(30*sampleRate, 21)
	donor := shifted(base, 1200*sampleRate/1000)
	baseWAV := filepath.Join(dir, "base.wav")
	donorWAV := filepath.Join(dir, "donor.wav")
	writePCM16WAV(t, baseWAV, base, sampleRate)
	writePCM16WAV(t, donorWAV, donor, sampleRate)

	target := filepath.Join(media, "Movie (2020) [ArcA310].mkv")
	if out, err := exec.Command("mkvmerge", "-o", target, "--quiet", "--language", "0:eng", baseWAV).CombinedOutput(); err != nil {
		t.Fatalf("mkvmerge target: %v\n%s", err, out)
	}

	plPath := filepath.Join(dir, "track.pl.mka")
	engPath := filepath.Join(dir, "track.eng.mka")
	copyFileForTest(t, baseWAV, plPath)
	copyFileForTest(t, donorWAV, engPath)

	mediaID, err := st.EnsureVaultMedia(context.Background(), store.VaultMediaRecord{
		MediaType: "movie", Title: "Movie", Year: 2020, FolderPath: media,
	})
	if err != nil {
		t.Fatalf("EnsureVaultMedia: %v", err)
	}
	// P6 (#262): analysis anchors only on the target's own active set, so the
	// fixture archives both tracks as one member set.
	set, err := st.CreateVaultSet(context.Background(), store.VaultSetCreate{
		GroupUUID: "group-1", VaultMediaID: mediaID,
	})
	if err != nil {
		t.Fatalf("CreateVaultSet: %v", err)
	}
	plID := insertTrack(t, st.DB, mediaID, plPath)
	if _, err := st.DB.Exec(`UPDATE audio_tracks SET set_id = ? WHERE id = ?`, set.ID, plID); err != nil {
		t.Fatalf("attach pl track to set: %v", err)
	}
	// Sibling reference in the original language (eng), hashed like the vault
	// writer would.
	engData, err := os.ReadFile(engPath)
	if err != nil {
		t.Fatalf("read eng track: %v", err)
	}
	engSum := sha256.Sum256(engData)
	res, err := st.DB.Exec(`INSERT INTO audio_tracks
		(vault_media_id, group_uuid, lang_iso2, lang_iso3, variant, file_path, sha256,
		 codec, channels, channel_count, set_id)
		VALUES (?, 'group-1', 'en', 'eng', 'original', ?, ?, 'pcm_s16le', '2.0', 2, ?)`,
		mediaID, engPath, hex.EncodeToString(engSum[:]), set.ID)
	if err != nil {
		t.Fatalf("insert sibling: %v", err)
	}

	var capture arrCapture
	arrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := new(bytes.Buffer)
		_, _ = buf.ReadFrom(r.Body)
		capture.record(buf.String())
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer arrSrv.Close()

	res, err = st.DB.Exec(`INSERT INTO arr_instances (name, type, base_url, api_key_enc, api_key_last4)
		VALUES ('radarr', 'radarr', ?, X'00', '0000')`, arrSrv.URL)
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
		VALUES (?, 'Movie (2020) [ArcA310].pl.mka', 1024, 'pending_approval')`,
		filepath.Join(dir, "Movie (2020) [ArcA310].pl.mka"))
	if err != nil {
		t.Fatalf("insert import queue: %v", err)
	}
	queueID, _ := res.LastInsertId()

	rec, err := st.CreateSyncJob(context.Background(), store.SyncJobCreate{
		VaultTrackID:         plID,
		TargetLibraryCacheID: libID,
		TargetVideoPath:      target,
		TargetLangISO2:       "pl",
		OriginQueueID:        &queueID,
	})
	if err != nil {
		t.Fatalf("CreateSyncJob: %v", err)
	}

	engine := syncengine.New()
	jobSvc := syncjob.RegisterRoutes(http.NewServeMux(), syncjob.Dependencies{
		DB:       st.DB,
		Settings: ss,
		WorkDir:  work,
		Engine:   engine,
	})
	rescanner, err := arrrescan.New(arrrescan.Deps{DB: st.DB, Secrets: fakeDecrypter{}})
	if err != nil {
		t.Fatalf("arrrescan.New: %v", err)
	}
	w, err := New(Dependencies{
		Store:     st,
		Settings:  ss,
		Executor:  jobSvc,
		Muxer:     mux.New(mux.Dependencies{}),
		Rescanner: rescanner,
		WorkDir:   work,
		Interval:  time.Millisecond,
		Logf:      t.Logf,
	})
	if err != nil {
		t.Fatalf("syncworker.New: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	w.drain(ctx)

	final, _, err := st.SyncJobByID(context.Background(), rec.ID)
	if err != nil {
		t.Fatalf("SyncJobByID: %v", err)
	}
	if final.Status != "completed" {
		t.Fatalf("job status = %q (%s), want completed", final.Status, final.ErrorMessage)
	}
	var report struct {
		Verdict   string    `json:"verdict"`
		OffsetsMS []float64 `json:"offsets_ms"`
		// #240: this dub is 1.2 s longer than the 30 s film at a +~1200 ms
		// offset, so the copy trim removes about 1.2 s before the mux.
		Application *struct {
			TrimmedMS int64 `json:"trimmed_ms"`
		} `json:"application"`
	}
	if err := json.Unmarshal([]byte(final.CheckpointsJSON), &report); err != nil {
		t.Fatalf("decode report: %v", err)
	}
	if report.Verdict != "ok" {
		t.Fatalf("report verdict = %q, want ok", report.Verdict)
	}
	if final.CalculatedOffsetMS < 1100 || final.CalculatedOffsetMS > 1300 {
		t.Fatalf("offset = %d, want ~1200", final.CalculatedOffsetMS)
	}
	if report.Application == nil {
		t.Fatalf("report has no application block: %s", final.CheckpointsJSON)
	}
	// A stream copy re-times whole packets, so the cut can land up to
	// TrimToleranceMS short of the ideal 1200 ms overhang on a coarser ffmpeg.
	// The upper side stays at 1300: landing later would grow the container.
	trimFloor := 1200 - transcode.TrimToleranceMS
	if got := report.Application.TrimmedMS; got < trimFloor || got > 1300 {
		t.Fatalf("trimmed_ms = %d, want %d..1300 (a copy cannot land exactly on the cut; packet granularity is TrimToleranceMS %d)",
			got, trimFloor, transcode.TrimToleranceMS)
	}

	// The target now carries the target audio plus the appended pl track.
	out, err := exec.Command("ffprobe", "-v", "error", "-select_streams", "a",
		"-show_entries", "stream=index", "-of", "csv=p=0", target).Output()
	if err != nil {
		t.Fatalf("ffprobe published target: %v", err)
	}
	if n := len(strings.Fields(string(out))); n != 2 {
		t.Fatalf("published target audio streams = %d, want 2", n)
	}
	if _, err := os.Stat(target + ".bak"); !os.IsNotExist(err) {
		t.Fatalf("publish wrote a backup beside the target (stat err = %v)", err)
	}

	// Measure the published container itself: trimmed_ms alone cannot prove the
	// track fits, since a cut 0.9 s too long would still clear the mux's 1 s
	// growth guard. The fixture target is audio-only, so format=duration is the
	// container's own length, which is exactly what must stay on the 30 s film.
	durationOut, err := exec.Command("ffprobe", "-v", "error",
		"-show_entries", "format=duration", "-of", "default=nw=1:nk=1", target).Output()
	if err != nil {
		t.Fatalf("ffprobe published target duration: %v", err)
	}
	seconds, err := strconv.ParseFloat(strings.TrimSpace(string(durationOut)), 64)
	if err != nil {
		t.Fatalf("parse published duration %q: %v", strings.TrimSpace(string(durationOut)), err)
	}
	if ms := seconds * 1000; ms > 30250 {
		t.Fatalf("published container duration = %.0f ms, want at most 30250 ms (30 s film + 250 ms tolerance)", ms)
	}

	bodies := capture.snapshot()
	if len(bodies) != 1 || !strings.Contains(bodies[0], `"name":"RescanMovie"`) || !strings.Contains(bodies[0], `"movieId":7`) {
		t.Fatalf("arr rescan bodies = %v, want one Radarr RescanMovie movieId 7", bodies)
	}

	if _, err := os.Stat(filepath.Join(work, "jobs", fmt.Sprintf("%d", rec.ID))); !os.IsNotExist(err) {
		t.Fatalf("staging should be removed after a completed job, stat err = %v", err)
	}
}

// TestProcessOnceShortFilmRunsTheOrdinaryPlan is #391's acceptance path: a
// 30 s clip on the seeded Maximum-accuracy section (piecewise on) runs the
// ordinary six-checkpoint plan, records the dense-plan-short fallback and
// completes through the real worker and mux step. Before the fix the dense
// planner's refusal propagated as a failed job.
//
// The waveform engine is the rig's stub: the fixture's donor is 1.2 s shorter
// than its target, so a real correlation would trip the short-window tripwire
// and test the window fallback instead of this one. The planner, the window
// slicer with real ffmpeg decodes, syncjob and the worker are the production
// ones; the subject here is the plan fallback, not correlation quality.
func TestProcessOnceShortFilmRunsTheOrdinaryPlan(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not on PATH")
	}

	r := newHintLoopRig(t)
	// The rig pins balanced/off for its own subjects; this one is the shipped
	// Maximum-accuracy section, whose piecewise block is on.
	maxRaw, err := json.Marshal(settings.StrategyOptions(settings.Preset(analyze.PresetMaximumAccuracy)))
	if err != nil {
		t.Fatalf("marshal maximum-accuracy strategy: %v", err)
	}
	if err := r.settings.Set(context.Background(), settings.KeySyncStrategy, maxRaw); err != nil {
		t.Fatalf("set maximum-accuracy strategy: %v", err)
	}
	// One pass must carry the job from analysis through the mux.
	setMuxOptions(t, r.settings, settings.MuxOptions{
		OutputMode:  settings.MuxOutputReplace,
		ProcessMode: settings.MuxProcessAutomatic,
	})

	jobID := r.newJob(t)
	engine := &loopEngine{}
	engine.set(1200, 0, 0.9, 20)
	svc := r.newServiceWithProbe(t, engine, shortFilmProbeJSON)
	mx := &fakeMuxer{}
	w := r.newWorker(t, svc, mx)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	w.drain(ctx)

	rec, ok, err := r.store.SyncJobByID(ctx, jobID)
	if err != nil || !ok {
		t.Fatalf("SyncJobByID = %v/%v", ok, err)
	}
	if rec.Status != store.SyncJobCompleted {
		t.Fatalf("job status = %q (%s), want completed", rec.Status, rec.ErrorMessage)
	}
	if rec.AnalysisSource != analyze.AnalysisSourceWindows {
		t.Fatalf("analysis_source = %q, want %q", rec.AnalysisSource, analyze.AnalysisSourceWindows)
	}
	if rec.AnalysisFallback != analyze.PiecewiseFallbackDensePlanShort {
		t.Fatalf("analysis_fallback = %q, want %q", rec.AnalysisFallback, analyze.PiecewiseFallbackDensePlanShort)
	}
	if len(mx.jobs) != 1 {
		t.Fatalf("muxed %d jobs, want 1", len(mx.jobs))
	}

	var report analyze.Report
	if err := json.Unmarshal([]byte(rec.CheckpointsJSON), &report); err != nil {
		t.Fatalf("decode report: %v", err)
	}
	if report.Piecewise != nil {
		t.Fatalf("report.Piecewise = %+v, want nil: the dense plan was never placed", report.Piecewise)
	}
	if report.PiecewiseFallback != analyze.PiecewiseFallbackDensePlanShort {
		t.Fatalf("report.piecewise_fallback = %q, want %q",
			report.PiecewiseFallback, analyze.PiecewiseFallbackDensePlanShort)
	}
	if got, want := len(report.Checkpoints), len(analyze.DefaultCheckpointPositionsPct); got != want {
		t.Fatalf("checkpoints = %d, want the ordinary %d", got, want)
	}
	if report.Verdict != analyze.VerdictOK {
		t.Fatalf("verdict = %q, want %q", report.Verdict, analyze.VerdictOK)
	}
}

func copyFileForTest(t *testing.T, src, dst string) {
	t.Helper()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("read %s: %v", src, err)
	}
	if err := os.WriteFile(dst, data, 0o600); err != nil {
		t.Fatalf("write %s: %v", dst, err)
	}
}

func writePCM16WAV(t *testing.T, path string, samples []int16, sampleRate int) {
	t.Helper()
	var buf bytes.Buffer
	dataLen := len(samples) * 2
	buf.WriteString("RIFF")
	binary.Write(&buf, binary.LittleEndian, uint32(36+dataLen))
	buf.WriteString("WAVEfmt ")
	binary.Write(&buf, binary.LittleEndian, uint32(16))
	binary.Write(&buf, binary.LittleEndian, uint16(1))
	binary.Write(&buf, binary.LittleEndian, uint16(1))
	binary.Write(&buf, binary.LittleEndian, uint32(sampleRate))
	binary.Write(&buf, binary.LittleEndian, uint32(sampleRate*2))
	binary.Write(&buf, binary.LittleEndian, uint16(2))
	binary.Write(&buf, binary.LittleEndian, uint16(16))
	buf.WriteString("data")
	binary.Write(&buf, binary.LittleEndian, uint32(dataLen))
	for _, s := range samples {
		binary.Write(&buf, binary.LittleEndian, s)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatalf("write wav: %v", err)
	}
}

func noise16(n int, seed uint64) []int16 {
	out := make([]int16, n)
	x := seed | 1
	for i := range out {
		x = x*6364136223846793005 + 1442695040888963407
		out[i] = int16(int64(x>>33) >> 20)
	}
	return out
}

func shifted(samples []int16, lead int) []int16 {
	out := make([]int16, len(samples))
	copy(out, samples[lead:])
	return out
}

// loopEngine is the analyze.Engine fake for the hint loop. It records every
// checkpoint job so a test can assert the seed each run was given, and answers
// from fields the test sets between passes: one offset shape per pass.
type loopEngine struct {
	mu      sync.Mutex
	jobs    []syncengine.Job
	calls   int
	offset  float64
	step    float64
	quality float64
	matchZ  float64
}

func (e *loopEngine) set(offset, step, quality, matchZ float64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.offset, e.step, e.quality, e.matchZ = offset, step, quality, matchZ
}

func (e *loopEngine) Run(_ context.Context, job syncengine.Job) (syncengine.Result, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	offset := e.offset + e.step*float64(e.calls)
	e.calls++
	e.jobs = append(e.jobs, job)
	return syncengine.Result{
		OffsetMS:           offset,
		CorrelationQuality: e.quality,
		SampleRate:         8000,
		Analyzed:           syncengine.Analyzed{Start: job.SliceStartSec, Len: job.SliceLenSec},
		MatchZ:             e.matchZ,
		PrecisionMS:        1,
		Seeded:             job.Seed != nil,
	}, nil
}

func (e *loopEngine) snapshot() []syncengine.Job {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]syncengine.Job(nil), e.jobs...)
}

// loopProbeJSON is the fake ffprobe answer: one original-language audio stream
// per file and no duration or origin, so every run takes the full-file path
// and no window plan is involved.
const loopProbeJSON = `{
  "streams": [
    {"index": 0, "codec_type": "audio", "codec_name": "pcm_s16le",
     "channels": 1, "channel_layout": "mono", "sample_rate": "8000",
     "tags": {"language": "eng"}}
  ],
  "format": {"format_name": "wav"}
}`

// shortFilmProbeJSON is a duration-reporting fake answer: a 30 s clip whose
// stream and container both state their origin, so the window planner can size
// a plan from it. loopProbeJSON states neither, so every run takes the
// full-file path.
const shortFilmProbeJSON = `{
  "streams": [
    {"index": 0, "codec_type": "audio", "codec_name": "pcm_s16le",
     "channels": 1, "channel_layout": "mono", "sample_rate": "8000",
     "start_time": "0.000000", "duration": "30.000000",
     "tags": {"language": "eng"}}
  ],
  "format": {"format_name": "wav", "duration": "30.000000", "start_time": "0.000000"}
}`

// hintLoopRig is the smallest real job fixture the loop needs: a vault track
// and an original-language sibling in one active set, an eligible arr target,
// and the settings a Manual-mode worker reads.
type hintLoopRig struct {
	store    *store.Store
	settings *settings.Store
	workDir  string
	mediaDir string
	target   string
	libID    int64
	trackID  int64
	queueID  int64
}

func newHintLoopRig(t *testing.T) *hintLoopRig {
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
	setMuxOptions(t, ss, settings.MuxOptions{
		OutputMode:  settings.MuxOutputReplace,
		ProcessMode: settings.MuxProcessManual,
	})
	// The seeded section is now Maximum accuracy, which builds a real MFCC
	// engine beside the injected waveform one; its second opinion would answer
	// the low-confidence reports these tests script. Their subject is the hint
	// loop, not the shipped default, so pin the balanced/off section the fake
	// engine was written against (the same pin U2 gives the slicer harnesses).
	balanced, err := json.Marshal(settings.StrategyOptions(settings.Preset(analyze.PresetBalanced)))
	if err != nil {
		t.Fatalf("marshal balanced strategy: %v", err)
	}
	if err := ss.Set(context.Background(), settings.KeySyncStrategy, balanced); err != nil {
		t.Fatalf("set balanced strategy: %v", err)
	}

	work := filepath.Join(dir, "work")
	media := filepath.Join(dir, "library")
	vault := filepath.Join(dir, "vault")
	for _, path := range []string{work, media, vault} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", path, err)
		}
	}
	storageRaw, _ := json.Marshal(settings.StoragePaths{WorkDir: work, VaultDir: vault})
	if err := ss.Set(context.Background(), settings.KeyStoragePaths, storageRaw); err != nil {
		t.Fatalf("set storage: %v", err)
	}
	seedLibraryRoot(t, st, "movie", media)

	const sampleRate = 8000
	base := noise16(30*sampleRate, 51)
	donor := shifted(base, 1200*sampleRate/1000)
	baseWAV := filepath.Join(dir, "base.wav")
	donorWAV := filepath.Join(dir, "donor.wav")
	writePCM16WAV(t, baseWAV, base, sampleRate)
	writePCM16WAV(t, donorWAV, donor, sampleRate)

	// Full-file analysis decodes this with ffmpeg; the fake engine never reads
	// the samples, so a plain WAV is enough and no muxer sees it.
	target := filepath.Join(media, "Movie (2020) [ArcA310].wav")
	writePCM16WAV(t, target, base, sampleRate)

	mediaID, err := st.EnsureVaultMedia(context.Background(), store.VaultMediaRecord{
		MediaType: "movie", Title: "Movie", Year: 2020, FolderPath: media,
	})
	if err != nil {
		t.Fatalf("EnsureVaultMedia: %v", err)
	}
	set, err := st.CreateVaultSet(context.Background(), store.VaultSetCreate{
		GroupUUID: "group-loop", VaultMediaID: mediaID,
	})
	if err != nil {
		t.Fatalf("CreateVaultSet: %v", err)
	}

	plPath := filepath.Join(dir, "track.pl.mka")
	engPath := filepath.Join(dir, "track.eng.mka")
	copyFileForTest(t, baseWAV, plPath)
	copyFileForTest(t, donorWAV, engPath)
	plID := insertTrack(t, st.DB, mediaID, plPath)
	if _, err := st.DB.Exec(`UPDATE audio_tracks SET set_id = ? WHERE id = ?`, set.ID, plID); err != nil {
		t.Fatalf("attach pl track to set: %v", err)
	}
	engData, err := os.ReadFile(engPath)
	if err != nil {
		t.Fatalf("read eng track: %v", err)
	}
	engSum := sha256.Sum256(engData)
	if _, err := st.DB.Exec(`INSERT INTO audio_tracks
		(vault_media_id, group_uuid, lang_iso2, lang_iso3, variant, file_path, sha256,
		 codec, channels, channel_count, set_id)
		VALUES (?, 'group-loop', 'en', 'eng', 'original', ?, ?, 'pcm_s16le', '2.0', 2, ?)`,
		mediaID, engPath, hex.EncodeToString(engSum[:]), set.ID); err != nil {
		t.Fatalf("insert sibling: %v", err)
	}

	res, err := st.DB.Exec(`INSERT INTO arr_instances (name, type, base_url, api_key_enc, api_key_last4)
		VALUES ('fixture', 'radarr', 'http://fixture.invalid', X'00', '0000')`)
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
		VALUES (?, 'Movie (2020) [ArcA310].pl.mka', 1024, 'pending_approval')`,
		filepath.Join(dir, "Movie (2020) [ArcA310].pl.mka"))
	if err != nil {
		t.Fatalf("insert import queue: %v", err)
	}
	queueID, _ := res.LastInsertId()

	return &hintLoopRig{
		store: st, settings: ss, workDir: work, mediaDir: media,
		target: target, libID: libID, trackID: plID, queueID: queueID,
	}
}

// newJob creates one queued job with the queue (automatic) origin: the hint
// loop is whole-run behaviour, while a manual-origin Studio job parks after
// analysis and waits for Publish.
func (r *hintLoopRig) newJob(t *testing.T) int64 {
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

func (r *hintLoopRig) newService(t *testing.T, engine analyze.Engine) *syncjob.Service {
	t.Helper()
	return r.newServiceWithProbe(t, engine, loopProbeJSON)
}

// newServiceWithProbe builds the same service with a chosen fake ffprobe
// answer, so a test can state durations and origins the window planner needs.
func (r *hintLoopRig) newServiceWithProbe(t *testing.T, engine analyze.Engine, probeJSON string) *syncjob.Service {
	t.Helper()
	prober := probe.New(probe.Dependencies{
		FFprobePath: "fake-ffprobe",
		Run: func(context.Context, string, ...string) ([]byte, error) {
			return []byte(probeJSON), nil
		},
	})
	return syncjob.RegisterRoutes(http.NewServeMux(), syncjob.Dependencies{
		DB: r.store.DB, Settings: r.settings, WorkDir: r.workDir,
		Engine: engine, Prober: prober,
	})
}

func (r *hintLoopRig) newWorker(t *testing.T, ex Executor, mx Muxer) *Worker {
	t.Helper()
	w, err := New(Dependencies{
		Store: r.store, Settings: r.settings, Executor: ex, Muxer: mx,
		Rescanner: &fakeRescanner{}, WorkDir: r.workDir,
		Interval: time.Millisecond, Logf: t.Logf,
	})
	if err != nil {
		t.Fatalf("syncworker.New: %v", err)
	}
	return w
}

// TestHintLoopParksSeedsAndMuxesInManualMode is the whole P1 loop without HTTP
// or a player: an unreliable report parks at needs_review, a hint queues the
// job, the seeded re-run is confident and muxes with no click in Manual mode,
// and the published offset is the engine's.
func TestHintLoopParksSeedsAndMuxesInManualMode(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not on PATH")
	}
	r := newHintLoopRig(t)
	jobID := r.newJob(t)
	// Manual mode: one Start owns the run. This first report is unreliable, so
	// the start parks the job at needs_review; each hint then carries its own
	// run request for the seeded re-analysis.
	if err := r.store.RequestSyncJobMux(context.Background(), jobID); err != nil {
		t.Fatalf("RequestSyncJobMux: %v", err)
	}

	engine := &loopEngine{}
	engine.set(1000, 300, 0.05, 1) // low quality + dissenting z: unreliable
	svc := r.newService(t, engine)
	mx := &fakeMuxer{}
	w := r.newWorker(t, svc, mx)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	w.drain(ctx)

	first, _, err := r.store.SyncJobByID(ctx, jobID)
	if err != nil {
		t.Fatalf("SyncJobByID: %v", err)
	}
	if first.Status != store.SyncJobNeedsReview {
		t.Fatalf("first run status = %q (%s), want needs_review", first.Status, first.ErrorMessage)
	}
	if first.ErrorMessage != "" {
		t.Fatalf("first run error_message = %q, want empty", first.ErrorMessage)
	}
	if len(mx.jobs) != 0 {
		t.Fatalf("first run muxed %d jobs, want 0", len(mx.jobs))
	}
	if first.CalculatedOffsetMS == 0 {
		t.Fatalf("first run stored no best-effort offset: %+v", first)
	}
	if _, ok, _ := r.store.LatestSyncHint(ctx, jobID); ok {
		t.Fatal("a hint exists before the operator submitted one")
	}
	firstPass := len(engine.snapshot())
	if firstPass == 0 {
		t.Fatal("first run never reached the engine")
	}

	hint, submitted, err := r.store.RecordSyncHintAndQueue(ctx, jobID, store.SyncHint{
		FilmTimeMS: 10000, DonorShiftMS: 9999,
	})
	if err != nil || !submitted {
		t.Fatalf("RecordSyncHintAndQueue = %+v/%v/%v, want a recorded hint", hint, submitted, err)
	}

	engine.set(1234, 0, 0.9, 20) // confident and stable
	w.drain(ctx)

	final, _, err := r.store.SyncJobByID(ctx, jobID)
	if err != nil {
		t.Fatalf("SyncJobByID after hint: %v", err)
	}
	if final.Status != store.SyncJobCompleted {
		t.Fatalf("final status = %q (%s), want completed", final.Status, final.ErrorMessage)
	}
	if len(mx.jobs) != 1 {
		t.Fatalf("mux calls = %d, want exactly 1 (no Start click in Manual mode)", len(mx.jobs))
	}
	if got := mx.jobs[0].SyncOffsetMS; got != 1234 {
		t.Fatalf("published offset = %d, want the report's 1234, never the hint's 9999", got)
	}

	seeded := engine.snapshot()[firstPass:]
	if len(seeded) == 0 {
		t.Fatal("the hinted run never reached the engine")
	}
	wantSeed := analyze.SeedInfo{OffsetMS: 9999, FilmTimeMS: 10000, BandMS: analyze.DefaultSeedBandMS}
	for _, job := range seeded {
		if job.Seed == nil || job.Seed.OffsetMS != wantSeed.OffsetMS || job.Seed.BandMS != wantSeed.BandMS {
			t.Fatalf("hinted checkpoint seed = %+v, want offset %d band %d", job.Seed, wantSeed.OffsetMS, wantSeed.BandMS)
		}
	}

	var report analyze.Report
	if err := json.Unmarshal([]byte(final.CheckpointsJSON), &report); err != nil {
		t.Fatalf("decode final report: %v", err)
	}
	if report.Verdict != analyze.VerdictOK {
		t.Fatalf("final report verdict = %q, want ok", report.Verdict)
	}
	if report.Seed == nil || *report.Seed != wantSeed {
		t.Fatalf("report seed = %+v, want the hint %+v", report.Seed, wantSeed)
	}

	hints, err := r.store.ListSyncHints(ctx, jobID)
	if err != nil {
		t.Fatalf("ListSyncHints: %v", err)
	}
	if len(hints) != 1 || hints[0].DonorShiftMS != 9999 || hints[0].FilmTimeMS != 10000 {
		t.Fatalf("hints after the mux = %+v, want the one unchanged submission", hints)
	}
	var manual sql.NullInt64
	if err := r.store.DB.QueryRow(`SELECT manual_offset_ms FROM sync_mux_jobs WHERE id = ?`, jobID).Scan(&manual); err != nil {
		t.Fatalf("read manual_offset_ms: %v", err)
	}
	if manual.Valid {
		t.Fatalf("manual_offset_ms = %d, want NULL", manual.Int64)
	}
	if _, err := os.Stat(filepath.Join(r.workDir, "jobs", strconv.FormatInt(jobID, 10))); !os.IsNotExist(err) {
		t.Fatalf("staging should be gone after the mux, stat err = %v", err)
	}
}

// TestHintRoundStillUnmuxableReturnsToReview proves a hinted run that is still
// not muxable goes back to needs_review instead of failing or muxing, keeps the
// hint history, and gives the next run the latest hint as its seed.
func TestHintRoundStillUnmuxableReturnsToReview(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not on PATH")
	}
	r := newHintLoopRig(t)
	jobID := r.newJob(t)
	// Manual mode: one Start owns the run. This first report is unreliable, so
	// the start parks the job at needs_review; each hint then carries its own
	// run request for the seeded re-analysis.
	if err := r.store.RequestSyncJobMux(context.Background(), jobID); err != nil {
		t.Fatalf("RequestSyncJobMux: %v", err)
	}

	engine := &loopEngine{}
	engine.set(1000, 300, 0.05, 1) // unreliable on every run
	svc := r.newService(t, engine)
	mx := &fakeMuxer{}
	w := r.newWorker(t, svc, mx)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	w.drain(ctx)
	if rec, _, _ := r.store.SyncJobByID(ctx, jobID); rec.Status != store.SyncJobNeedsReview {
		t.Fatalf("first run status = %q, want needs_review", rec.Status)
	}

	if _, ok, err := r.store.RecordSyncHintAndQueue(ctx, jobID, store.SyncHint{
		FilmTimeMS: 5000, DonorShiftMS: 400,
	}); err != nil || !ok {
		t.Fatalf("first hint = %v/%v", ok, err)
	}
	afterFirst := len(engine.snapshot())
	w.drain(ctx)
	if rec, _, _ := r.store.SyncJobByID(ctx, jobID); rec.Status != store.SyncJobNeedsReview {
		t.Fatalf("hinted run status = %q, want needs_review", rec.Status)
	}
	if len(mx.jobs) != 0 {
		t.Fatalf("mux calls = %d after an unconvincing hinted run, want 0", len(mx.jobs))
	}
	for _, job := range engine.snapshot()[afterFirst:] {
		if job.Seed == nil || job.Seed.OffsetMS != 400 {
			t.Fatalf("second-run seed = %+v, want the first hint's 400", job.Seed)
		}
	}

	if _, ok, err := r.store.RecordSyncHintAndQueue(ctx, jobID, store.SyncHint{
		FilmTimeMS: 9000, DonorShiftMS: 800,
	}); err != nil || !ok {
		t.Fatalf("second hint = %v/%v", ok, err)
	}
	afterSecond := len(engine.snapshot())
	w.drain(ctx)

	rec, _, _ := r.store.SyncJobByID(ctx, jobID)
	if rec.Status != store.SyncJobNeedsReview {
		t.Fatalf("third run status = %q, want needs_review", rec.Status)
	}
	if rec.ErrorMessage != "" {
		t.Fatalf("error_message = %q, want empty in review", rec.ErrorMessage)
	}
	hints, err := r.store.ListSyncHints(ctx, jobID)
	if err != nil {
		t.Fatalf("ListSyncHints: %v", err)
	}
	if len(hints) != 2 {
		t.Fatalf("hint rows = %d, want 2 (history intact)", len(hints))
	}
	latest, ok, err := r.store.LatestSyncHint(ctx, jobID)
	if err != nil || !ok || latest.DonorShiftMS != 800 {
		t.Fatalf("latest hint = %+v/%v/%v, want the second submission", latest, ok, err)
	}
	for _, job := range engine.snapshot()[afterSecond:] {
		if job.Seed == nil || job.Seed.OffsetMS != 800 {
			t.Fatalf("third-run seed = %+v, want the latest hint's 800", job.Seed)
		}
	}
	if len(mx.jobs) != 0 {
		t.Fatalf("mux calls = %d, want 0 after two unconvincing rounds", len(mx.jobs))
	}
}
