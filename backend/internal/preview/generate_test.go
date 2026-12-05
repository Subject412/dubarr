package preview

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Subject412/dubarr/backend/internal/probe"
	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
)

const testJobID int64 = 42

// fakeStore is the read-only surface the manager needs, so a unit test never
// opens SQLite or a real media file.
type fakeStore struct {
	job      store.SyncJobRecord
	track    store.VaultTrackRecord
	set      store.VaultSetRecord
	siblings []store.VaultTrackRecord
	lib      store.LibraryCacheJobTarget
}

func (f *fakeStore) SyncJobByID(_ context.Context, id int64) (store.SyncJobRecord, bool, error) {
	if id != f.job.ID {
		return store.SyncJobRecord{}, false, nil
	}
	return f.job, true, nil
}

func (f *fakeStore) VaultTrackByID(_ context.Context, id int64) (store.VaultTrackRecord, bool, error) {
	if id != f.track.ID {
		return store.VaultTrackRecord{}, false, nil
	}
	return f.track, true, nil
}

func (f *fakeStore) VaultSetByID(_ context.Context, id int64) (store.VaultSetRecord, bool, error) {
	if id != f.set.ID {
		return store.VaultSetRecord{}, false, nil
	}
	return f.set, true, nil
}

func (f *fakeStore) SiblingVaultTracks(_ context.Context, setID, excludeID int64) ([]store.VaultTrackRecord, error) {
	if setID != f.set.ID {
		return nil, nil
	}
	out := make([]store.VaultTrackRecord, 0, len(f.siblings))
	for _, s := range f.siblings {
		if s.ID != excludeID {
			out = append(out, s)
		}
	}
	return out, nil
}

func (f *fakeStore) LibraryCacheJobTargetByID(_ context.Context, id int64) (store.LibraryCacheJobTarget, bool, error) {
	if id != f.lib.ID {
		return store.LibraryCacheJobTarget{}, false, nil
	}
	return f.lib, true, nil
}

type fakeSettings struct {
	raw json.RawMessage
}

func (f fakeSettings) Get(_ context.Context, _ string) (json.RawMessage, bool, error) {
	return f.raw, true, nil
}

// tool records the argv of every ffmpeg call and writes a dummy output file,
// standing in for the real binary.
type tool struct {
	mu        sync.Mutex
	calls     []string
	streams   []string
	onRun     func()
	pcm       []byte
	streamErr string
}

func (f *tool) run(_ context.Context, name string, args ...string) ([]byte, error) {
	f.mu.Lock()
	f.calls = append(f.calls, name+" "+strings.Join(args, " "))
	hook := f.onRun
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	if len(args) == 0 {
		return nil, errors.New("ffmpeg called without arguments")
	}
	if err := os.WriteFile(args[len(args)-1], []byte("dummy"), 0o600); err != nil {
		return nil, err
	}
	return nil, nil
}

func (f *tool) stream(_ context.Context, name string, args ...string) (io.ReadCloser, error) {
	f.mu.Lock()
	f.streams = append(f.streams, name+" "+strings.Join(args, " "))
	pcm := f.pcm
	streamErr := f.streamErr
	f.mu.Unlock()
	if streamErr != "" {
		return &failingStream{msg: streamErr}, nil
	}
	return io.NopCloser(bytes.NewReader(pcm)), nil
}

// failingStream is a decode that produced nothing and explained why on stderr.
type failingStream struct {
	msg string
}

func (f *failingStream) Read([]byte) (int, error) { return 0, io.EOF }
func (f *failingStream) Close() error             { return nil }
func (f *failingStream) stderrTail() string       { return f.msg }

func (f *tool) snapshot() (calls, streams []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...), append([]string(nil), f.streams...)
}

type harness struct {
	t       *testing.T
	cache   string
	vault   string
	target  string
	seconds int
	st      *fakeStore
	tool    *tool
	manager *Manager
}

// newHarness builds a 1000 s film whose first 300 s are silent and whose tail
// alternates loud and silent seconds, so the activity picker is deterministic.
func newHarness(t *testing.T) *harness {
	t.Helper()
	dir := t.TempDir()
	h := &harness{
		t:       t,
		cache:   filepath.Join(dir, "preview"),
		vault:   filepath.Join(dir, "vault"),
		target:  filepath.Join(dir, "film.mkv"),
		seconds: 1000,
	}

	if err := os.MkdirAll(h.vault, 0o700); err != nil {
		t.Fatalf("mkdir vault: %v", err)
	}
	if err := os.WriteFile(h.target, []byte("target"), 0o600); err != nil {
		t.Fatalf("write target: %v", err)
	}
	for _, rel := range []string{"movies/Test/target.pol.mka", "movies/Test/donor.eng.mka"} {
		path := filepath.Join(h.vault, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(path, []byte("vault"), 0o600); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}

	h.st = &fakeStore{
		job: store.SyncJobRecord{
			ID:                   testJobID,
			TargetTrackID:        7,
			TargetLibraryCacheID: 9,
			TargetVideoPath:      h.target,
			Status:               store.SyncJobNeedsReview,
			CalculatedOffsetMS:   1234,
			CheckpointsJSON: `{"checkpoints":[{"position_pct":50,"slice_start_sec":100,` +
				`"slice_len_sec":20,"offset_ms":1234,"correlation_quality":0.6,"match_z":9}]}`,
		},
		track: store.VaultTrackRecord{
			ID: 7, SetID: 3, FilePath: "movies/Test/target.pol.mka",
			LangISO2: "pl", LangISO3: "pol",
		},
		set: store.VaultSetRecord{ID: 3, State: store.VaultSetActive},
		siblings: []store.VaultTrackRecord{{
			ID: 8, SetID: 3, FilePath: "movies/Test/donor.eng.mka",
			LangISO2: "en", LangISO3: "eng",
		}},
		lib: store.LibraryCacheJobTarget{
			ID: 9, TargetFilePath: h.target, OriginalLanguageISO2: "en",
		},
	}

	h.tool = &tool{pcm: pcmStream(h.seconds, ActivitySampleRate, func(s int) float64 {
		if s < 300 {
			return 0
		}
		if s%2 == 0 {
			return 0.3
		}
		return 0.002
	})}

	raw, err := json.Marshal(settings.StoragePaths{VaultDir: h.vault})
	if err != nil {
		t.Fatalf("marshal settings: %v", err)
	}
	tracks := []probe.AudioTrack{
		{Index: 1, Language: "pol", LanguageISO1: "pl", LanguageISO2B: "pol"},
		{Index: 3, Language: "eng", LanguageISO1: "en", LanguageISO2B: "eng"},
	}
	m, err := New(Dependencies{
		CacheDir:   h.cache,
		Store:      h.st,
		Settings:   fakeSettings{raw: raw},
		FFmpegPath: "/fake/ffmpeg",
		Probe: func(context.Context, string) (probe.MediaInfo, error) {
			return probe.MediaInfo{
				Duration: time.Duration(h.seconds) * time.Second,
				Tracks:   tracks,
			}, nil
		},
		Run:    h.tool.run,
		Stream: h.tool.stream,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	h.manager = m
	return h
}

func (h *harness) generate() *Manifest {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := h.manager.Generate(ctx, testJobID); err != nil {
		h.t.Fatalf("Generate: %v", err)
	}
	mf, err := h.manager.Manifest(testJobID, 0)
	if err != nil {
		h.t.Fatalf("Manifest: %v", err)
	}
	return mf
}

func findCall(calls []string, needle string) string {
	for _, c := range calls {
		if strings.Contains(c, needle) {
			return c
		}
	}
	return ""
}

// TestGenerateArgsUseTheWindowAndMargins is the generation contract: the video
// and every target track start at the scene window, and every donor track
// carries the 190 s lead.
func TestGenerateArgsUseTheWindowAndMargins(t *testing.T) {
	h := newHarness(t)
	mf := h.generate()

	if mf.WindowLenMS != 360_000 {
		t.Fatalf("window length = %d ms, want 360000", mf.WindowLenMS)
	}
	// The deterministic pick is the transient onset around 300 s; the test
	// only pins that it is in the active stretch and that every argv uses it.
	if mf.WindowStartMS < 290_000 || mf.WindowStartMS > 320_000 {
		t.Fatalf("window start = %d ms, want the active stretch", mf.WindowStartMS)
	}
	startSec := seconds(float64(mf.WindowStartMS) / 1000)
	calls, streams := h.tool.snapshot()

	video := findCall(calls, "libx264")
	if video == "" {
		t.Fatal("no video encode was run")
	}
	for _, want := range []string{
		"-ss " + startSec, "-t 360.000", "-i " + h.target, "-map 0:V:0", "-an",
		"-vf scale=-2:360", "-preset veryfast", "-crf 26", "+faststart", "scene0/video.mp4",
	} {
		if !strings.Contains(video, want) {
			t.Errorf("video argv missing %q:\n%s", want, video)
		}
	}

	for _, idx := range []int{1, 3} {
		call := findCall(calls, fmt.Sprintf("target-%d.m4a", idx))
		if call == "" {
			t.Fatalf("no target-%d.m4a encode", idx)
		}
		for _, want := range []string{
			"-ss " + startSec, "-t 360.000", "-map 0:" + strconv.Itoa(idx),
			"-vn", "-c:a aac", "-b:a 128k", "+faststart",
		} {
			if !strings.Contains(call, want) {
				t.Errorf("target-%d argv missing %q:\n%s", idx, want, call)
			}
		}
	}

	donor := findCall(calls, "donor-8.m4a")
	if donor == "" {
		t.Fatal("no donor-8.m4a encode")
	}
	// The lead is the 190 s margin; the sample covers the window plus the
	// margin on both sides.
	sampleStart := mf.WindowStartMS - mf.DonorLeadMS
	for _, want := range []string{
		"-ss " + seconds(float64(sampleStart)/1000), "-t 740.000",
		"-map 0:a:0", "-c:a aac", "-b:a 128k",
	} {
		if !strings.Contains(donor, want) {
			t.Errorf("donor argv missing %q:\n%s", want, donor)
		}
	}
	if findCall(calls, "donor-7.m4a") == "" {
		t.Error("the target's own vault track is a set member and needs a donor sample")
	}

	if len(streams) != 1 {
		t.Fatalf("activity decodes = %d, want 1", len(streams))
	}
	// The library original language is en, which is stream 3, not the first.
	if !strings.Contains(streams[0], "-map 0:3") {
		t.Errorf("activity decode did not take the original-language stream:\n%s", streams[0])
	}
	if !strings.Contains(streams[0], "-ac 1") || !strings.Contains(streams[0], "-ar 8000") ||
		!strings.Contains(streams[0], "-f s16le") {
		t.Errorf("activity decode is not 8 kHz mono s16le:\n%s", streams[0])
	}
}

// TestManifestShape pins the JSON the bench consumes.
func TestManifestShape(t *testing.T) {
	h := newHarness(t)
	mf := h.generate()

	if mf.SchemaVersion != SchemaVersion || mf.JobID != testJobID {
		t.Errorf("version/job = %d/%d", mf.SchemaVersion, mf.JobID)
	}
	if mf.FilmDurationMS != 1_000_000 {
		t.Errorf("film duration = %d, want 1000000", mf.FilmDurationMS)
	}
	if mf.LowActivity {
		t.Error("low_activity = true for an active film")
	}
	if got, want := mf.Video.URL, "/api/sync/jobs/42/preview/0/video.mp4"; got != want {
		t.Errorf("video url = %q, want %q", got, want)
	}
	if len(mf.TargetTracks) != 2 {
		t.Fatalf("target tracks = %d, want 2", len(mf.TargetTracks))
	}
	if got := mf.TargetTracks[0]; got.StreamIndex != 1 || got.Language != "pol" ||
		got.OffsetMS != 0 || got.URL != "/api/sync/jobs/42/preview/0/target-1.m4a" {
		t.Errorf("target track 0 = %+v", got)
	}
	if len(mf.DonorTracks) != 2 {
		t.Fatalf("donor tracks = %d, want 2", len(mf.DonorTracks))
	}
	if got := mf.DonorTracks[0]; got.TrackID != 7 || got.Language != "pol" ||
		got.URL != "/api/sync/jobs/42/preview/0/donor-7.m4a" {
		t.Errorf("donor track 0 = %+v", got)
	}
	if mf.DonorLeadMS != 190_000 {
		t.Errorf("donor lead = %d ms, want 190000", mf.DonorLeadMS)
	}
	if mf.DonorLenMS != 740_000 {
		t.Errorf("donor extent = %d ms, want 740000", mf.DonorLenMS)
	}
	if mf.DonorTracks[0].LenMS != 0 {
		t.Errorf("donor-7 extent = %d ms, want 0 (duration unknown, not measured)", mf.DonorTracks[0].LenMS)
	}
	if mf.EngineOffsetMS != 1234 {
		t.Errorf("engine offset = %d, want 1234", mf.EngineOffsetMS)
	}
	if len(mf.Checkpoints) != 1 {
		t.Fatalf("checkpoints = %d, want 1", len(mf.Checkpoints))
	}
	if got := mf.Checkpoints[0]; got.FilmTimeMS != 110_000 || got.OffsetMS != 1234 ||
		got.Quality != 0.6 || got.PositionPct != 50 {
		t.Errorf("checkpoint = %+v", got)
	}
	if len(mf.Scenes) == 0 || mf.Scenes[0].StartMS != mf.WindowStartMS {
		t.Errorf("scenes = %+v, want the chosen window first", mf.Scenes)
	}
	if len(mf.Errors) != 0 {
		t.Errorf("errors = %v, want none", mf.Errors)
	}
}

// TestGenerateIsIdempotent: a second Generate for a ready job does no work.
func TestGenerateIsIdempotent(t *testing.T) {
	h := newHarness(t)
	h.generate()
	if err := h.manager.Generate(context.Background(), testJobID); err != nil {
		t.Fatalf("second Generate: %v", err)
	}
	calls, _ := h.tool.snapshot()
	if n := len(strings.Join(calls, "\n")); n == 0 {
		t.Fatal("no calls recorded at all")
	}
	if got := strings.Count(strings.Join(calls, "\n"), "libx264"); got != 1 {
		t.Errorf("video encodes = %d, want 1", got)
	}
}

// TestMissingDonorMemberIsRecorded: one unreadable set member must not stop the
// rest of the preview; it is listed in the manifest.
func TestMissingDonorMemberIsRecorded(t *testing.T) {
	h := newHarness(t)
	h.st.siblings[0].FilePath = "movies/Test/missing.eng.mka"
	mf := h.generate()

	if len(mf.Errors) != 1 || !strings.Contains(mf.Errors[0], "missing") {
		t.Fatalf("errors = %v, want the missing donor path", mf.Errors)
	}
	calls, _ := h.tool.snapshot()
	if findCall(calls, "donor-8.m4a") != "" {
		t.Error("a missing donor member was still encoded")
	}
	if findCall(calls, "donor-7.m4a") == "" {
		t.Error("the readable donor member was skipped")
	}
	if len(mf.DonorTracks) != 1 || mf.DonorTracks[0].TrackID != 7 {
		t.Errorf("donor tracks = %+v, want only track 7", mf.DonorTracks)
	}
	if got := h.manager.State(testJobID); got != StateReady {
		t.Errorf("state = %q, want ready with a partial donor set", got)
	}
}

// TestConcurrentEnsureGeneratesOnce: two Ensure calls for one job produce one
// generation, and Ensure itself does not block on the encode.
func TestConcurrentEnsureGeneratesOnce(t *testing.T) {
	h := newHarness(t)
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	h.tool.onRun = func() {
		once.Do(func() { close(started) })
		<-release
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.manager.Ensure(ctx, testJobID)
	h.manager.Ensure(ctx, testJobID)

	done := make(chan struct{})
	go func() {
		defer close(done)
		h.manager.Run(ctx)
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("generation never started")
	}
	close(release)

	waitForState(t, h.manager, testJobID, StateReady)
	if got := h.manager.State(testJobID); got != StateReady {
		t.Fatalf("state = %q, want ready", got)
	}
	calls, _ := h.tool.snapshot()
	if got := strings.Count(strings.Join(calls, "\n"), "libx264"); got != 1 {
		t.Errorf("video encodes = %d, want 1", got)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not stop on context cancellation")
	}
}

func waitForState(t *testing.T, m *Manager, jobID int64, want PreviewState) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if m.State(jobID) == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("state = %q, want %q", m.State(jobID), want)
}

// TestGenerateRequiresNeedsReview: a job that left review gets no preview and
// no cache directory.
func TestGenerateRequiresNeedsReview(t *testing.T) {
	h := newHarness(t)
	h.st.job.Status = store.SyncJobQueued
	err := h.manager.Generate(context.Background(), testJobID)
	if !errors.Is(err, ErrNotReviewable) {
		t.Fatalf("Generate error = %v, want ErrNotReviewable", err)
	}
	if got := h.manager.State(testJobID); got != StateNone {
		t.Errorf("state = %q, want none", got)
	}
}

// TestStateAndDeleteAreIdempotent pins the derived cache state and the
// idempotent delete.
func TestStateAndDeleteAreIdempotent(t *testing.T) {
	h := newHarness(t)
	if got := h.manager.State(testJobID); got != StateNone {
		t.Fatalf("initial state = %q, want none", got)
	}
	h.generate()
	if got := h.manager.State(testJobID); got != StateReady {
		t.Fatalf("state = %q, want ready", got)
	}
	// Delete is the "left review" hook; a needs_review job keeps its samples.
	h.st.job.Status = store.SyncJobCompleted
	for i := 0; i < 2; i++ {
		if err := h.manager.Delete(testJobID); err != nil {
			t.Fatalf("Delete #%d: %v", i+1, err)
		}
	}
	if got := h.manager.State(testJobID); got != StateNone {
		t.Errorf("state after Delete = %q, want none", got)
	}
	if _, err := h.manager.Manifest(testJobID, 0); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Manifest after Delete error = %v, want fs.ErrNotExist", err)
	}
}

// TestDeleteKeepsAPreviewThatReparkedDuringTheWait: a hint's delete can block
// behind a generation holding the job lock. If the job re-parks in review
// before that encode ends, its samples are live again and must survive.
func TestDeleteKeepsAPreviewThatReparkedDuringTheWait(t *testing.T) {
	h := newHarness(t)
	h.generate()
	h.st.job.Status = store.SyncJobQueued

	unlock := h.manager.lockJob(testJobID)
	done := make(chan error, 1)
	go func() { done <- h.manager.Delete(testJobID) }()

	// The job returns to review while the delete waits for the encode's lock.
	h.st.job.Status = store.SyncJobNeedsReview
	unlock()

	if err := <-done; err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if got := h.manager.State(testJobID); got != StateReady {
		t.Errorf("state after re-park = %q, want ready", got)
	}
}

// TestDeleteRemovesAPreviewThatLeftReview pins the normal hint path: once the
// job is no longer in needs_review, Delete removes the directory.
func TestDeleteRemovesAPreviewThatLeftReview(t *testing.T) {
	h := newHarness(t)
	h.generate()
	h.st.job.Status = store.SyncJobCompleted
	if err := h.manager.Delete(testJobID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if got := h.manager.State(testJobID); got != StateNone {
		t.Errorf("state = %q, want none", got)
	}
}

// TestActivityDecodeFailureCarriesFFmpegStderr: a decode that produces no
// samples must report what ffmpeg said, not the generic "no audio" sentence.
func TestActivityDecodeFailureCarriesFFmpegStderr(t *testing.T) {
	h := newHarness(t)
	h.tool.streamErr = "film.mkv: Invalid data found when processing input"

	err := h.manager.Generate(context.Background(), testJobID)
	if err == nil || !strings.Contains(err.Error(), "Invalid data found") {
		t.Fatalf("Generate error = %v, want ffmpeg's stderr message", err)
	}
	if got := h.manager.State(testJobID); got != StateFailed {
		t.Errorf("state = %q, want failed", got)
	}
	data, readErr := os.ReadFile(filepath.Join(h.manager.jobDir(testJobID), errorFile))
	if readErr != nil || !strings.Contains(string(data), "Invalid data found") {
		t.Errorf("error.txt = %q (%v), want the ffmpeg message", data, readErr)
	}
}

// TestDonorLeadClampsAtTheFilmStart: a window inside the first 190 s has no
// room for the full lead, so the sample starts at 0 and donor_lead_ms is the
// real distance to the window.
func TestDonorLeadClampsAtTheFilmStart(t *testing.T) {
	h := newHarness(t)
	h.seconds = 500
	h.tool.pcm = pcmStream(500, ActivitySampleRate, func(s int) float64 {
		if s < 200 {
			if s%2 == 0 {
				return 0.3
			}
			return 0.002
		}
		return 0
	})

	mf := h.generate()
	if mf.WindowStartMS >= 190_000 {
		t.Fatalf("window start = %d ms, want a start inside the first 190 s", mf.WindowStartMS)
	}
	if mf.DonorLeadMS != mf.WindowStartMS {
		t.Errorf("donor lead = %d ms, want the clamped %d", mf.DonorLeadMS, mf.WindowStartMS)
	}
	if mf.DonorLenMS != 360_000+mf.DonorLeadMS+190_000 {
		t.Errorf("donor extent = %d ms, want window + lead + margin", mf.DonorLenMS)
	}
	calls, _ := h.tool.snapshot()
	donor := findCall(calls, "donor-8.m4a")
	if !strings.Contains(donor, "-ss 0.000") {
		t.Errorf("donor argv does not start at 0:\n%s", donor)
	}
	if want := seconds(float64(mf.DonorLenMS) / 1000); !strings.Contains(donor, "-t "+want) {
		t.Errorf("donor argv missing -t %s:\n%s", want, donor)
	}
}

// TestDonorExtentReflectsAShortFile: a donor that ends before the requested
// extent reports its real length, so the bench can clamp a shift at its end.
func TestDonorExtentReflectsAShortFile(t *testing.T) {
	h := newHarness(t)
	h.st.track.DurationMS = 250_000 // the target's own track, donor-7
	h.st.siblings[0].DurationMS = 250_000

	mf := h.generate()
	sampleStart := mf.WindowStartMS - mf.DonorLeadMS
	want := 250_000 - sampleStart
	for _, d := range mf.DonorTracks {
		if d.LenMS != want {
			t.Errorf("donor %d extent = %d ms, want %d (file ends at 250 s)", d.TrackID, d.LenMS, want)
		}
		if d.LenMS >= mf.DonorLenMS {
			t.Errorf("donor %d extent = %d, want shorter than the requested %d", d.TrackID, d.LenMS, mf.DonorLenMS)
		}
	}
}

// TestGenerationStopsWhenTheJobLeavesReview: the post-encode status re-read
// refuses to publish a preview for a job that was hinted or cancelled midway,
// and leaves no directory behind.
func TestGenerationStopsWhenTheJobLeavesReview(t *testing.T) {
	h := newHarness(t)
	h.tool.onRun = func() { h.st.job.Status = store.SyncJobQueued }

	err := h.manager.Generate(context.Background(), testJobID)
	if !errors.Is(err, ErrNotReviewable) {
		t.Fatalf("Generate error = %v, want ErrNotReviewable", err)
	}
	if _, statErr := os.Stat(h.manager.jobDir(testJobID)); !errors.Is(statErr, fs.ErrNotExist) {
		t.Errorf("job directory survived: %v", statErr)
	}
	if _, err := h.manager.Manifest(testJobID, 0); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("manifest exists after leaving review: %v", err)
	}
	if got := h.manager.State(testJobID); got != StateNone {
		t.Errorf("state = %q, want none", got)
	}
}
