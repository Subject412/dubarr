package syncjob

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Subject412/dubarr/backend/internal/analyze"
	"github.com/Subject412/dubarr/backend/internal/probe"
	"github.com/Subject412/dubarr/backend/internal/store"
	syncpkg "github.com/Subject412/dubarr/backend/internal/sync"
)

// hintHarness is one job fixture wired for the hint path: a real target file, a
// pl target track and an en sibling (the reference), and the two seams the
// refine needs — a decode stub and a scripted engine. No media is decoded.
type hintHarness struct {
	t         *testing.T
	f         *fixture
	target    string
	plID      int64
	siblingID int64
	libID     int64
	engine    *hintEngine
	// The two inputs' timeline origins, as ffprobe would state them: the
	// container's start_time and the analysed stream's own start_time. Their
	// difference is the seek correction the full run applies and the refine
	// must mirror.
	targetContainerStart time.Duration
	targetTrackStart     time.Duration
	donorContainerStart  time.Duration
	donorTrackStart      time.Duration

	mu      sync.Mutex
	decodes []hintDecode
}

type hintDecode struct {
	input   string
	stream  int
	filter  string
	window  analyze.Window
	side    Side
	preroll float64
}

// hintEngine answers the local refine and, optionally, runs a side effect at
// the moment the correlation happens — which is where a test can race the
// store's guarded hint write.
type hintEngine struct {
	mu     sync.Mutex
	result syncpkg.Result
	err    error
	onRun  func()
	jobs   []syncpkg.Job
}

func (e *hintEngine) Run(_ context.Context, job syncpkg.Job) (syncpkg.Result, error) {
	e.mu.Lock()
	e.jobs = append(e.jobs, job)
	onRun := e.onRun
	result, err := e.result, e.err
	e.mu.Unlock()
	if onRun != nil {
		onRun()
	}
	return result, err
}

func (e *hintEngine) calls() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.jobs)
}

func newHintHarness(t *testing.T) *hintHarness {
	t.Helper()
	f := newFixture(t)
	dir := t.TempDir()
	target := filepath.Join(dir, "Movie.mkv")
	plPath := filepath.Join(dir, "track.pl.mka")
	enPath := filepath.Join(dir, "track.en.mka")
	for path, body := range map[string]string{
		target: "matroska",
		plPath: "pl",
		enPath: "en",
	} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	mediaID := insertMedia(t, f.db)
	h := &hintHarness{
		t:         t,
		f:         f,
		target:    target,
		plID:      insertTrack(t, f.db.DB, mediaID, "group-hint", "pl", plPath),
		siblingID: insertTrack(t, f.db.DB, mediaID, "group-hint", "en", enPath),
		engine:    &hintEngine{},
	}
	h.libID = insertLibrary(t, f.db.DB, target, "eligible", "eng")
	f.svc.probeTarget = h.probe
	f.svc.probeTimings = h.probe
	f.svc.windowDecode = h.decode
	// Not a real binary: every refine decode is stubbed above.
	f.svc.ffmpegPath = "/nonexistent/ffmpeg"
	f.svc.engine = h.engine
	return h
}

func (h *hintHarness) probe(_ context.Context, path string) (probe.MediaInfo, error) {
	containerStart, trackStart := h.donorContainerStart, h.donorTrackStart
	if path == h.target {
		containerStart, trackStart = h.targetContainerStart, h.targetTrackStart
	}
	return probe.MediaInfo{
		Path: path, Duration: 10 * time.Minute,
		StartTime: containerStart, StartTimeKnown: true,
		Tracks: []probe.AudioTrack{{
			Index: 0, Channels: 2, Codec: "pcm_s16le", Language: "eng",
			LanguageISO1: "en", LanguageISO2B: "eng",
			Duration:  10 * time.Minute,
			StartTime: trackStart, StartTimeKnown: true,
		}},
	}, nil
}

func (h *hintHarness) decode(_ context.Context, _, input string, stream int, filter string,
	window analyze.Window, side Side, preroll float64, _ string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.decodes = append(h.decodes, hintDecode{
		input: input, stream: stream, filter: filter,
		window: window, side: side, preroll: preroll,
	})
	return nil
}

func (h *hintHarness) decodeCalls() []hintDecode {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]hintDecode(nil), h.decodes...)
}

// newJob creates one job against the fixture and, when status is not the birth
// status, rewrites it directly: a review fixture must not depend on the
// worker's park path to exist.
func (h *hintHarness) newJob(status store.SyncJobStatus) int64 {
	h.t.Helper()
	rec, err := h.f.db.CreateSyncJob(context.Background(), store.SyncJobCreate{
		VaultTrackID:         h.plID,
		TargetLibraryCacheID: h.libID,
		TargetVideoPath:      h.target,
		TargetLangISO2:       "pl",
	})
	if err != nil {
		h.t.Fatalf("create job: %v", err)
	}
	if status != store.SyncJobQueued {
		if _, err := h.f.db.DB.Exec(
			`UPDATE sync_mux_jobs SET status = ? WHERE id = ?`, status, rec.ID); err != nil {
			h.t.Fatalf("set job %d status %q: %v", rec.ID, status, err)
		}
	}
	return rec.ID
}

func (h *hintHarness) job(id int64) store.SyncJobRecord {
	h.t.Helper()
	rec, ok, err := h.f.db.SyncJobByID(context.Background(), id)
	if err != nil || !ok {
		h.t.Fatalf("SyncJobByID(%d) = %v/%v", id, ok, err)
	}
	return rec
}

func (h *hintHarness) postHint(id int64, body string) *httptest.ResponseRecorder {
	h.t.Helper()
	req := httptest.NewRequest(http.MethodPost,
		fmt.Sprintf("/api/sync/jobs/%d/hint", id), strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.f.mux.ServeHTTP(rec, req)
	return rec
}

func (h *hintHarness) getHints(id int64) *httptest.ResponseRecorder {
	h.t.Helper()
	rec := httptest.NewRecorder()
	h.f.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet,
		fmt.Sprintf("/api/sync/jobs/%d/hints", id), nil))
	return rec
}

func (h *hintHarness) cancel(id int64) *httptest.ResponseRecorder {
	h.t.Helper()
	rec := httptest.NewRecorder()
	h.f.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost,
		fmt.Sprintf("/api/sync/jobs/%d/cancel", id), nil))
	return rec
}

func (h *hintHarness) requestMux(id int64) *httptest.ResponseRecorder {
	h.t.Helper()
	rec := httptest.NewRecorder()
	h.f.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost,
		fmt.Sprintf("/api/sync/jobs/%d/mux", id), nil))
	return rec
}

type hintPayload struct {
	HintID int64     `json:"hint_id"`
	State  string    `json:"state"`
	Local  HintLocal `json:"local"`
}

func decodeHintPayload(t *testing.T, rec *httptest.ResponseRecorder) hintPayload {
	t.Helper()
	var payload hintPayload
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode hint response %q: %v", rec.Body, err)
	}
	return payload
}

type hintListPayload struct {
	Items []HintInfo `json:"items"`
}

// TestHintRouteGuards is the status matrix: 404 unknown, 409 outside review, 400
// a non-strict body, 422 an out-of-range playhead or shift. A refusal leaves
// the job and the hint table untouched and never reaches a decode.
func TestHintRouteGuards(t *testing.T) {
	h := newHintHarness(t)
	valid := `{"film_time_ms":1000,"donor_shift_ms":0}`

	if rec := h.postHint(9999, valid); rec.Code != http.StatusNotFound {
		t.Errorf("hint on unknown job = %d, want 404", rec.Code)
	}
	if rec := h.getHints(9999); rec.Code != http.StatusNotFound {
		t.Errorf("hints of unknown job = %d, want 404", rec.Code)
	}
	if rec := h.cancel(9999); rec.Code != http.StatusNotFound {
		t.Errorf("cancel of unknown job = %d, want 404", rec.Code)
	}

	queued := h.newJob(store.SyncJobQueued)
	if rec := h.postHint(queued, valid); rec.Code != http.StatusConflict {
		t.Errorf("hint on queued job = %d, want 409", rec.Code)
	}
	listed := h.getHints(queued)
	if listed.Code != http.StatusOK {
		t.Fatalf("hints of a queued job = %d, want 200", listed.Code)
	}
	var list hintListPayload
	if err := json.Unmarshal(listed.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode hints: %v", err)
	}
	if len(list.Items) != 0 {
		t.Errorf("queued job lists %d hints, want none", len(list.Items))
	}

	review := h.newJob(store.SyncJobNeedsReview)
	cases := []struct {
		name string
		body string
	}{
		{"unknown field", `{"film_time_ms":1000,"donor_shift_ms":0,"extra":true}`},
		{"negative film time", `{"film_time_ms":-1,"donor_shift_ms":0}`},
		{"film time at the duration", `{"film_time_ms":600000,"donor_shift_ms":0}`},
		{"film time after the duration", `{"film_time_ms":600001,"donor_shift_ms":0}`},
		{"shift above the bound", `{"film_time_ms":1000,"donor_shift_ms":180001}`},
		{"shift below the bound", `{"film_time_ms":1000,"donor_shift_ms":-180001}`},
		{"shift is MinInt64", `{"film_time_ms":1000,"donor_shift_ms":-9223372036854775808}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			want := http.StatusUnprocessableEntity
			if tc.name == "unknown field" {
				want = http.StatusBadRequest
			}
			if rec := h.postHint(review, tc.body); rec.Code != want {
				t.Fatalf("hint = %d %s, want %d", rec.Code, rec.Body, want)
			}
		})
	}
	if got := h.job(review).Status; got != store.SyncJobNeedsReview {
		t.Errorf("job status = %q, want needs_review after refusals", got)
	}
	hints, err := h.f.db.ListSyncHints(context.Background(), review)
	if err != nil {
		t.Fatalf("ListSyncHints: %v", err)
	}
	if len(hints) != 0 {
		t.Errorf("refused requests wrote %d hints, want none", len(hints))
	}
	if got := h.engine.calls(); got != 0 {
		t.Errorf("refused requests ran %d local refines, want 0", got)
	}
}

// TestHintAcceptedRefinesAndQueues is the happy path: the local refine decodes
// the pair's two references at the hinted geometry, reports shift + residual,
// and the hint is stored with the job moved to queued.
func TestHintAcceptedRefinesAndQueues(t *testing.T) {
	h := newHintHarness(t)
	h.engine.result = syncpkg.Result{
		OffsetMS:           37,
		CorrelationQuality: 0.62,
		MatchZ:             12.3,
		PrecisionMS:        0.125,
	}
	review := h.newJob(store.SyncJobNeedsReview)

	rec := h.postHint(review, `{"film_time_ms":120000,"donor_shift_ms":1234}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("hint = %d %s, want 202", rec.Code, rec.Body)
	}
	payload := decodeHintPayload(t, rec)
	if payload.HintID <= 0 || payload.State != StatusQueued {
		t.Fatalf("response = %+v, want a hint id and queued", payload)
	}
	if payload.Local.OffsetMS != 1271 {
		t.Errorf("local offset = %d, want 1234 + 37", payload.Local.OffsetMS)
	}
	if !payload.Local.Locked || payload.Local.Error != "" {
		t.Errorf("local = %+v, want a lock with no error", payload.Local)
	}
	if payload.Local.Quality != 0.62 || payload.Local.MatchZ != 12.3 ||
		payload.Local.PrecisionMS != 0.125 {
		t.Errorf("local diagnostics = %+v, want the engine's", payload.Local)
	}

	decodes := h.decodeCalls()
	if len(decodes) != 2 {
		t.Fatalf("refine decodes = %d, want one per side", len(decodes))
	}
	target, donor := decodes[0], decodes[1]
	if target.side != SideTarget || target.input != h.target || target.stream != 0 {
		t.Errorf("target decode = %+v, want the target's reference stream", target)
	}
	if donor.side != SideDonor || donor.input == h.target || donor.stream != 0 {
		t.Errorf("donor decode = %+v, want the pair's donor, stream 0", donor)
	}
	const wantFilter = "highpass=f=80,lowpass=f=3500"
	if target.filter != wantFilter || donor.filter != wantFilter {
		t.Errorf("filters = %q/%q, want the same-language band", target.filter, donor.filter)
	}
	if target.preroll != 0 || donor.preroll != 0 {
		t.Errorf("prerolls = %v/%v, want none", target.preroll, donor.preroll)
	}
	if target.window.TargetSeekSec != 120 || donor.window.DonorSeekSec != 118.766 {
		t.Errorf("seeks = %v/%v, want 120 / 118.766",
			target.window.TargetSeekSec, donor.window.DonorSeekSec)
	}
	if target.window.LenSec != 10 || donor.window.LenSec != 10 {
		t.Errorf("window lengths = %v/%v, want 10 s", target.window.LenSec, donor.window.LenSec)
	}

	jobs := h.engine.jobs
	if len(jobs) != 1 {
		t.Fatalf("engine jobs = %d, want one", len(jobs))
	}
	job := jobs[0]
	if job.SliceStartSec != 0 || job.SliceLenSec != 10 ||
		job.WindowSec == nil || *job.WindowSec != 10 || job.Seed != nil {
		t.Errorf("engine job = %+v, want 10 s at 0 with a ±10 s search and no seed", job)
	}

	row := h.job(review)
	if row.Status != store.SyncJobQueued {
		t.Errorf("job status = %q, want queued", row.Status)
	}
	hints, err := h.f.db.ListSyncHints(context.Background(), review)
	if err != nil || len(hints) != 1 {
		t.Fatalf("ListSyncHints = %d/%v, want one row", len(hints), err)
	}
	hint := hints[0]
	if hint.ID != payload.HintID || hint.FilmTimeMS != 120000 || hint.DonorShiftMS != 1234 {
		t.Errorf("stored hint = %+v", hint)
	}
	if hint.LocalOffsetMS == nil || *hint.LocalOffsetMS != 1271 ||
		hint.LocalQuality == nil || *hint.LocalQuality != 0.62 || hint.LocalError != "" {
		t.Errorf("stored local = %+v, want the refine's numbers", hint)
	}
}

// TestHintsListsNewestFirst pins the history order across a second review
// round, including the nullable local fields on the wire.
func TestHintsListsNewestFirst(t *testing.T) {
	h := newHintHarness(t)
	h.engine.result = syncpkg.Result{OffsetMS: 5, CorrelationQuality: 0.5, MatchZ: 9, PrecisionMS: 0.125}
	review := h.newJob(store.SyncJobNeedsReview)

	first := h.postHint(review, `{"film_time_ms":10000,"donor_shift_ms":500}`)
	if first.Code != http.StatusAccepted {
		t.Fatalf("first hint = %d %s", first.Code, first.Body)
	}
	if _, err := h.f.db.DB.Exec(
		`UPDATE sync_mux_jobs SET status = ? WHERE id = ?`, store.SyncJobNeedsReview, review); err != nil {
		t.Fatalf("reopen review: %v", err)
	}
	second := h.postHint(review, `{"film_time_ms":20000,"donor_shift_ms":-500}`)
	if second.Code != http.StatusAccepted {
		t.Fatalf("second hint = %d %s", second.Code, second.Body)
	}
	firstPayload, secondPayload := decodeHintPayload(t, first), decodeHintPayload(t, second)

	get := h.getHints(review)
	if get.Code != http.StatusOK {
		t.Fatalf("hints = %d %s", get.Code, get.Body)
	}
	var list hintListPayload
	if err := json.Unmarshal(get.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode hints: %v", err)
	}
	if len(list.Items) != 2 {
		t.Fatalf("hints = %d, want 2", len(list.Items))
	}
	if list.Items[0].ID != secondPayload.HintID || list.Items[1].ID != firstPayload.HintID {
		t.Errorf("hint order = %d,%d, want newest %d first",
			list.Items[0].ID, list.Items[1].ID, secondPayload.HintID)
	}
	if list.Items[0].FilmTimeMS != 20000 || list.Items[0].DonorShiftMS != -500 {
		t.Errorf("newest hint = %+v", list.Items[0])
	}
	if list.Items[0].LocalOffsetMS == nil || list.Items[0].LocalQuality == nil ||
		list.Items[0].LocalMatchZ == nil {
		t.Errorf("measured hint lost its local fields: %+v", list.Items[0])
	}
}

// TestHintRacedMoveLeavesNoRow races the store's guarded write: the job leaves
// review while the refine runs, so RecordSyncHintAndQueue refuses and the
// request is a 409 with nothing written.
func TestHintRacedMoveLeavesNoRow(t *testing.T) {
	h := newHintHarness(t)
	review := h.newJob(store.SyncJobNeedsReview)
	h.engine.onRun = func() {
		if _, err := h.f.db.DB.Exec(
			`UPDATE sync_mux_jobs SET status = ? WHERE id = ?`,
			store.SyncJobCancelled, review); err != nil {
			t.Errorf("race the status: %v", err)
		}
	}

	rec := h.postHint(review, `{"film_time_ms":10000,"donor_shift_ms":100}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("raced hint = %d %s, want 409", rec.Code, rec.Body)
	}
	hints, err := h.f.db.ListSyncHints(context.Background(), review)
	if err != nil {
		t.Fatalf("ListSyncHints: %v", err)
	}
	if len(hints) != 0 {
		t.Errorf("raced hint left %d rows, want none", len(hints))
	}
	if got := h.job(review).Status; got != store.SyncJobCancelled {
		t.Errorf("job status = %q, want the raced cancellation", got)
	}
}

// TestRefineHintClampsNegativeDonorSeek pins the head-of-film geometry: a shift
// larger than the playhead cannot ask ffmpeg for a negative position, so the
// donor seek is clamped to 0 and the clamp is the local error sentence — the
// hint still queues.
func TestRefineHintClampsNegativeDonorSeek(t *testing.T) {
	h := newHintHarness(t)
	h.engine.result = syncpkg.Result{OffsetMS: 37, CorrelationQuality: 0.7, MatchZ: 11, PrecisionMS: 0.125}
	review := h.newJob(store.SyncJobNeedsReview)

	local, err := h.f.svc.RefineHint(context.Background(), h.job(review), 5000, 8000)
	if err != nil {
		t.Fatalf("RefineHint: %v", err)
	}
	if local.Error != hintClampError {
		t.Errorf("local error = %q, want the clamp sentence", local.Error)
	}
	if local.Locked || local.OffsetMS != 0 {
		t.Errorf("clamped local = %+v, want no offset and no lock (the composed offset is wrong)", local)
	}
	if got := h.engine.calls(); got != 0 {
		t.Errorf("clamped refine ran %d correlations, want none", got)
	}

	// The route keeps the hint: the clamp is feedback, not a refusal.
	rec := h.postHint(review, `{"film_time_ms":5000,"donor_shift_ms":8000}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("clamped hint = %d %s, want 202", rec.Code, rec.Body)
	}
	payload := decodeHintPayload(t, rec)
	if payload.Local.Locked || payload.Local.OffsetMS != 0 || payload.Local.Error != hintClampError {
		t.Errorf("clamped response local = %+v", payload.Local)
	}
	hints, err := h.f.db.ListSyncHints(context.Background(), review)
	if err != nil || len(hints) != 1 {
		t.Fatalf("ListSyncHints = %d/%v, want the queued hint", len(hints), err)
	}
	if hints[0].LocalError != hintClampError || hints[0].LocalOffsetMS != nil ||
		hints[0].LocalQuality != nil || hints[0].LocalMatchZ != nil {
		t.Errorf("stored clamp = %+v, want only the error sentence", hints[0])
	}
	if got := h.job(review).Status; got != store.SyncJobQueued {
		t.Errorf("job status = %q, want queued", got)
	}
}

// TestRefineHintClampsANegativeTargetSeek is the donor clamp's twin: a
// TrackStart−ContainerStart more negative than the playhead would start the
// target WAV before the film position, so a lock built on it is biased and the
// refine reports the clamp instead — the hint still queues.
func TestRefineHintClampsANegativeTargetSeek(t *testing.T) {
	h := newHintHarness(t)
	// The reference stream starts 500 ms before the container's origin, and
	// the playhead is only 300 ms in: the corrected seek is negative.
	h.targetContainerStart = 700 * time.Millisecond
	h.targetTrackStart = 200 * time.Millisecond
	h.engine.result = syncpkg.Result{OffsetMS: 37, CorrelationQuality: 0.7, MatchZ: 11, PrecisionMS: 0.125}
	review := h.newJob(store.SyncJobNeedsReview)

	local, err := h.f.svc.RefineHint(context.Background(), h.job(review), 300, 100)
	if err != nil {
		t.Fatalf("RefineHint: %v", err)
	}
	if local.Error != hintClampError || local.Locked || local.OffsetMS != 0 {
		t.Errorf("target-clamped local = %+v, want the clamp and no measurement", local)
	}
	if got := h.engine.calls(); got != 0 {
		t.Errorf("target-clamped refine ran %d correlations, want none", got)
	}

	rec := h.postHint(review, `{"film_time_ms":300,"donor_shift_ms":100}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("target-clamped hint = %d %s, want 202", rec.Code, rec.Body)
	}
	payload := decodeHintPayload(t, rec)
	if payload.Local.Error != hintClampError || payload.Local.Locked || payload.Local.OffsetMS != 0 {
		t.Errorf("target-clamped response local = %+v", payload.Local)
	}
	hints, err := h.f.db.ListSyncHints(context.Background(), review)
	if err != nil || len(hints) != 1 {
		t.Fatalf("ListSyncHints = %d/%v, want the queued hint", len(hints), err)
	}
	if hints[0].LocalError != hintClampError || hints[0].LocalOffsetMS != nil ||
		hints[0].LocalQuality != nil || hints[0].LocalMatchZ != nil {
		t.Errorf("stored target clamp = %+v, want only the error sentence", hints[0])
	}
	if got := h.job(review).Status; got != store.SyncJobQueued {
		t.Errorf("job status = %q, want queued", got)
	}
}

// TestHintUnknownTimingIsNoLocalMeasurement: without both timeline origins the
// refine cannot map the film position to the pair's audio, so it reports no
// measurement rather than a biased one — and the hint still queues.
func TestHintUnknownTimingIsNoLocalMeasurement(t *testing.T) {
	cases := []struct {
		name  string
		probe func(context.Context, string) (probe.MediaInfo, error)
	}{
		{
			name: "probe fails",
			probe: func(context.Context, string) (probe.MediaInfo, error) {
				return probe.MediaInfo{}, errors.New("ffprobe failed")
			},
		},
		{
			name: "origins unstated",
			probe: func(_ context.Context, path string) (probe.MediaInfo, error) {
				return probe.MediaInfo{
					Path: path, Duration: 10 * time.Minute,
					Tracks: []probe.AudioTrack{{Index: 0, Duration: 10 * time.Minute}},
				}, nil
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHintHarness(t)
			h.engine.result = syncpkg.Result{OffsetMS: 37, CorrelationQuality: 0.7, MatchZ: 11, PrecisionMS: 0.125}
			h.f.svc.probeTimings = tc.probe
			review := h.newJob(store.SyncJobNeedsReview)

			rec := h.postHint(review, `{"film_time_ms":30000,"donor_shift_ms":100}`)
			if rec.Code != http.StatusAccepted {
				t.Fatalf("hint = %d %s, want 202", rec.Code, rec.Body)
			}
			payload := decodeHintPayload(t, rec)
			if payload.Local.Error != hintTimingError || payload.Local.Locked || payload.Local.OffsetMS != 0 {
				t.Errorf("local = %+v, want the timing sentence and no measurement", payload.Local)
			}
			if got := h.engine.calls(); got != 0 {
				t.Errorf("unknown timing ran %d correlations, want none", got)
			}
			hints, err := h.f.db.ListSyncHints(context.Background(), review)
			if err != nil || len(hints) != 1 {
				t.Fatalf("ListSyncHints = %d/%v, want the queued hint", len(hints), err)
			}
			if hints[0].LocalError != hintTimingError || hints[0].LocalOffsetMS != nil {
				t.Errorf("stored local = %+v, want only the timing sentence", hints[0])
			}
			if got := h.job(review).Status; got != store.SyncJobQueued {
				t.Errorf("job status = %q, want queued", got)
			}
		})
	}
}

// TestHintRefineFailureStillQueues: a decode or correlation failure is feedback,
// not a refusal. The hint is stored with local.error and no local offset.
func TestHintRefineFailureStillQueues(t *testing.T) {
	h := newHintHarness(t)
	h.engine.err = errors.New("correlation exploded")
	review := h.newJob(store.SyncJobNeedsReview)

	rec := h.postHint(review, `{"film_time_ms":30000,"donor_shift_ms":100}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("failed refine = %d %s, want 202", rec.Code, rec.Body)
	}
	payload := decodeHintPayload(t, rec)
	if payload.Local.Error == "" || payload.Local.Locked || payload.Local.OffsetMS != 0 {
		t.Errorf("local = %+v, want the error and no measurement", payload.Local)
	}
	if got := h.job(review).Status; got != store.SyncJobQueued {
		t.Errorf("job status = %q, want queued", got)
	}
	hints, err := h.f.db.ListSyncHints(context.Background(), review)
	if err != nil || len(hints) != 1 {
		t.Fatalf("ListSyncHints = %d/%v, want the queued hint", len(hints), err)
	}
	if hints[0].LocalOffsetMS != nil || hints[0].LocalQuality != nil ||
		hints[0].LocalMatchZ != nil || !strings.Contains(hints[0].LocalError, "correlation exploded") {
		t.Errorf("stored refine failure = %+v", hints[0])
	}
}

// TestRefineHintMirrorsTheRunSeekCorrection pins the mapping: the hint's film
// time is a target-timeline position, so both of the refine's decodes must carry
// the same TrackStart−ContainerStart correction the full run applies. A nonzero
// stream start therefore lands on the same audio a checkpoint would.
func TestRefineHintMirrorsTheRunSeekCorrection(t *testing.T) {
	h := newHintHarness(t)
	// The same shape the window fixtures use: the reference stream starts half
	// a second into the target container, and the donor's own origin differs
	// too, so a missing correction cannot cancel out by accident.
	h.targetContainerStart = 200 * time.Millisecond
	h.targetTrackStart = 700 * time.Millisecond
	h.donorContainerStart = 20 * time.Millisecond
	h.donorTrackStart = 120 * time.Millisecond
	h.engine.result = syncpkg.Result{OffsetMS: 37, CorrelationQuality: 0.6, MatchZ: 9, PrecisionMS: 0.125}
	review := h.newJob(store.SyncJobNeedsReview)
	rec := h.job(review)
	const filmMS, shiftMS = 120000, 1234

	if _, err := h.f.svc.RefineHint(context.Background(), rec, filmMS, shiftMS); err != nil {
		t.Fatalf("RefineHint: %v", err)
	}
	var target, donor hintDecode
	for _, decodeCall := range h.decodeCalls() {
		switch decodeCall.side {
		case SideTarget:
			target = decodeCall
		case SideDonor:
			donor = decodeCall
		}
	}
	if target.side != SideTarget || donor.side != SideDonor {
		t.Fatalf("refine decodes = %+v, want both sides", h.decodeCalls())
	}

	// The full run's own mapping for the same film position. The hint's donor
	// is pre-aligned by the operator's shift, so its expected seek is the run's
	// donor seek minus that shift.
	in, err := h.f.svc.analysisInputs(context.Background(), rec, false)
	if err != nil {
		t.Fatalf("analysisInputs: %v", err)
	}
	timings, err := h.f.svc.sourceTimings(context.Background(), h.f.svc.proberOrDefault(),
		in.library.TargetFilePath, in.pair.Target.Index, in.donorPath)
	if err != nil {
		t.Fatalf("sourceTimings: %v", err)
	}
	slicer := h.f.svc.newRunSlicer(jobRun{
		decode: analysisDecode{
			targetPath:   in.library.TargetFilePath,
			targetStream: in.pair.Target.Index,
			donorPath:    in.donorPath,
			filter:       in.filter,
		},
		timings: timings,
	})
	runWindow := slicer.corrected(analyze.Window{FilmStartSec: float64(filmMS) / 1000})

	if diff := math.Abs(target.window.TargetSeekSec - runWindow.TargetSeekSec); diff > 1e-9 {
		t.Errorf("hint target seek = %v, run's = %v: a nonzero stream start must land on the same audio",
			target.window.TargetSeekSec, runWindow.TargetSeekSec)
	}
	wantDonor := runWindow.DonorSeekSec - float64(shiftMS)/1000
	if diff := math.Abs(donor.window.DonorSeekSec - wantDonor); diff > 1e-9 {
		t.Errorf("hint donor seek = %v, run's shifted = %v", donor.window.DonorSeekSec, wantDonor)
	}
	if target.window.TargetSeekSec != 120.5 || math.Abs(donor.window.DonorSeekSec-118.866) > 1e-9 {
		t.Errorf("seeks = %v/%v, want 120.5/118.866 (film and donor positions plus the corrections)",
			target.window.TargetSeekSec, donor.window.DonorSeekSec)
	}
	if runWindow.TargetSeekSec == runWindow.FilmStartSec {
		t.Error("fixture's target correction is zero; the pin would not detect a dropped correction")
	}
}

// TestWeakLockStillQueuesTheHint: a local peak under the quality floor records
// only the error sentence and still moves the job out of review.
func TestWeakLockStillQueuesTheHint(t *testing.T) {
	h := newHintHarness(t)
	h.engine.result = syncpkg.Result{OffsetMS: 400, CorrelationQuality: 0.01, MatchZ: 0, PrecisionMS: 0.125}
	review := h.newJob(store.SyncJobNeedsReview)

	rec := h.postHint(review, `{"film_time_ms":30000,"donor_shift_ms":0}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("weak hint = %d %s, want 202", rec.Code, rec.Body)
	}
	payload := decodeHintPayload(t, rec)
	if payload.Local.Locked || payload.Local.Error != hintNoLockError {
		t.Errorf("local = %+v, want the no-lock sentence", payload.Local)
	}
	if got := h.job(review).Status; got != store.SyncJobQueued {
		t.Errorf("job status = %q, want queued", got)
	}
	hints, err := h.f.db.ListSyncHints(context.Background(), review)
	if err != nil || len(hints) != 1 {
		t.Fatalf("ListSyncHints = %d/%v, want one row", len(hints), err)
	}
	if hints[0].LocalOffsetMS != nil || hints[0].LocalQuality != nil ||
		hints[0].LocalMatchZ != nil || hints[0].LocalError != hintNoLockError {
		t.Errorf("stored weak local = %+v, want only the error", hints[0])
	}
}

// TestAnalysisInputsShareTheRunReference is the parity guard: a hint and a full
// run resolve the same track, set, target, pair and donor, and differ only in
// which copy of that donor they open (the vault source vs the staged one).
func TestAnalysisInputsShareTheRunReference(t *testing.T) {
	h := newHintHarness(t)
	review := h.newJob(store.SyncJobNeedsReview)
	rec := h.job(review)
	ctx := context.Background()

	hintInputs, err := h.f.svc.analysisInputs(ctx, rec, false)
	if err != nil {
		t.Fatalf("analysisInputs (hint): %v", err)
	}
	if hintInputs.staging != nil || hintInputs.stager != nil {
		t.Error("a hint resolved a staging copy")
	}
	if hintInputs.donorTrackID != h.siblingID {
		t.Errorf("hint donor = %d, want the en sibling %d", hintInputs.donorTrackID, h.siblingID)
	}
	if hintInputs.donorPath != filepath.Join(filepath.Dir(h.target), "track.en.mka") {
		t.Errorf("hint donor path = %q, want the vault source", hintInputs.donorPath)
	}
	if hintInputs.pair.Vault.Index != 1 || hintInputs.pair.Target.Index != 0 {
		t.Errorf("hint pair = %+v, want vault 1 / target 0", hintInputs.pair)
	}
	if hintInputs.filter != "highpass=f=80,lowpass=f=3500" {
		t.Errorf("hint filter = %q", hintInputs.filter)
	}
	if hintInputs.targetDuration != 10*time.Minute {
		t.Errorf("target duration = %v, want the probe's 10m", hintInputs.targetDuration)
	}
	if len(hintInputs.targetTracks) != 1 || len(hintInputs.vaultTracks) != 2 {
		t.Errorf("tracks = %d target / %d vault, want 1/2",
			len(hintInputs.targetTracks), len(hintInputs.vaultTracks))
	}

	runInputs, err := h.f.svc.analysisInputs(ctx, rec, true)
	if err != nil {
		t.Fatalf("analysisInputs (run): %v", err)
	}
	t.Cleanup(func() { _ = runInputs.stager.Cleanup(rec.ID) })
	if runInputs.staging == nil {
		t.Fatal("a run resolved no staging copy")
	}
	if runInputs.donorTrackID != hintInputs.donorTrackID ||
		runInputs.pair != hintInputs.pair || runInputs.filter != hintInputs.filter {
		t.Errorf("run inputs = %+v, want the hint's reference %+v", runInputs, hintInputs)
	}
	if runInputs.donorPath == hintInputs.donorPath {
		t.Error("the run decoded the vault source instead of its staged copy")
	}
	base := filepath.Base(runInputs.donorPath)
	if !strings.Contains(base, fmt.Sprintf("ref-%d-", h.siblingID)) {
		t.Errorf("run donor copy = %q, want the sibling's staged reference", base)
	}
}

// TestCancelRouteDismissesReview: needs_review → cancelled, and the hint
// history survives the dismissal (the rows go only when the job row does).
func TestCancelRouteDismissesReview(t *testing.T) {
	h := newHintHarness(t)
	review := h.newJob(store.SyncJobNeedsReview)
	if _, err := h.f.db.DB.Exec(
		`INSERT INTO sync_hints (sync_job_id, film_time_ms, donor_shift_ms) VALUES (?, 1000, 50)`,
		review); err != nil {
		t.Fatalf("insert hint: %v", err)
	}

	rec := h.cancel(review)
	if rec.Code != http.StatusOK {
		t.Fatalf("cancel = %d %s, want 200", rec.Code, rec.Body)
	}
	var payload struct {
		ID    int64  `json:"id"`
		State string `json:"state"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode cancel: %v", err)
	}
	if payload.ID != review || payload.State != string(store.SyncJobCancelled) {
		t.Errorf("cancel response = %+v", payload)
	}
	if got := h.job(review).Status; got != store.SyncJobCancelled {
		t.Errorf("job status = %q, want cancelled", got)
	}
	hints, err := h.f.db.ListSyncHints(context.Background(), review)
	if err != nil || len(hints) != 1 {
		t.Errorf("hints after cancel = %d/%v, want the history kept", len(hints), err)
	}
}

// TestCancelRouteKeepsReadSentence: extracting cancelOne must answer a failed
// job read with the read sentence, not the cancel write fallback.
func TestCancelRouteKeepsReadSentence(t *testing.T) {
	h := newHintHarness(t)
	id := h.newJob(store.SyncJobQueued)
	if _, err := h.f.db.DB.Exec(`ALTER TABLE sync_mux_jobs RENAME TO sync_mux_jobs_unreadable`); err != nil {
		t.Fatalf("hide sync_mux_jobs: %v", err)
	}

	rec := h.cancel(id)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("cancel read failure = %d %s, want 500", rec.Code, rec.Body)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode cancel error: %v", err)
	}
	if body["error"] != "could not read the sync job" {
		t.Errorf("cancel read failure message = %q, want the read sentence", body["error"])
	}
}

// TestRequestMuxRouteKeepsReadSentence: requestMuxOne must answer a failed job
// read with the read sentence, not the mux write fallback.
func TestRequestMuxRouteKeepsReadSentence(t *testing.T) {
	h := newHintHarness(t)
	h.f.presence.running.Store(true)
	id := h.newJob(store.SyncJobQueued)
	if _, err := h.f.db.DB.Exec(`ALTER TABLE sync_mux_jobs RENAME TO sync_mux_jobs_unreadable`); err != nil {
		t.Fatalf("hide sync_mux_jobs: %v", err)
	}

	rec := h.requestMux(id)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("mux read failure = %d %s, want 500", rec.Code, rec.Body)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode mux error: %v", err)
	}
	if body["error"] != "could not read the sync job" {
		t.Errorf("mux read failure message = %q, want the read sentence", body["error"])
	}
}

// TestCancelRouteWithdrawsCancellableJobs is the route's status matrix: the
// three sources the transition table declares for cancelled are withdrawn with
// a 200 and the row read back, every other status is a 409 that names the
// cancel verb (never dismiss) and writes nothing. Legality is
// store.CanTransitionSyncJob, not a second list in the handler.
func TestCancelRouteWithdrawsCancellableJobs(t *testing.T) {
	h := newHintHarness(t)

	for _, status := range []store.SyncJobStatus{
		store.SyncJobQueued, store.SyncJobHeld, store.SyncJobNeedsReview,
	} {
		id := h.newJob(status)
		rec := h.cancel(id)
		if rec.Code != http.StatusOK {
			t.Errorf("cancel(%s) = %d %s, want 200", status, rec.Code, rec.Body)
			continue
		}
		var payload struct {
			ID    int64  `json:"id"`
			State string `json:"state"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode cancel(%s): %v", status, err)
		}
		if payload.ID != id || payload.State != string(store.SyncJobCancelled) {
			t.Errorf("cancel(%s) response = %+v, want id %d state cancelled", status, payload, id)
		}
		if got := h.job(id).Status; got != store.SyncJobCancelled {
			t.Errorf("cancel(%s) left status %q, want cancelled", status, got)
		}
		// The route records the operator's withdrawal, never the queue
		// rejection code, so History does not blame the arrival row.
		if got := h.job(id).HeldReason; got != store.CancelReasonOperator {
			t.Errorf("cancel(%s) reason = %q, want %q", status, got, store.CancelReasonOperator)
		}
	}

	for _, status := range []store.SyncJobStatus{
		store.SyncJobAnalyzing, store.SyncJobReadyForReview, store.SyncJobMuxing,
		store.SyncJobCompleted, store.SyncJobFailed, store.SyncJobCancelled,
	} {
		id := h.newJob(status)
		rec := h.cancel(id)
		if rec.Code != http.StatusConflict {
			t.Errorf("cancel(%s) = %d %s, want 409", status, rec.Code, rec.Body)
		}
		body := strings.ToLower(rec.Body.String())
		if !strings.Contains(body, "cancelled") {
			t.Errorf("cancel(%s) body %q does not name the cancel verb", status, rec.Body)
		}
		if strings.Contains(body, "dismiss") {
			t.Errorf("cancel(%s) body %q says dismiss", status, rec.Body)
		}
		if got := h.job(id).Status; got != status {
			t.Errorf("refused cancel(%s) changed status to %q", status, got)
		}
	}
}

// TestLeavingReviewDropsPreviewSamples: a hint and a dismissal each delete the
// job's disposable samples once the guarded move commits, off the response path.
func TestLeavingReviewDropsPreviewSamples(t *testing.T) {
	h := newHintHarness(t)
	pv := &fakePreviewer{deleted: make(chan int64, 2)}
	h.f.svc.previewer = pv

	hinted := h.newJob(store.SyncJobNeedsReview)
	rec := h.postHint(hinted, `{"film_time_ms":120000,"donor_shift_ms":1234}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("hint = %d %s, want 202", rec.Code, rec.Body)
	}
	if got := pv.waitDeleted(t); got != hinted {
		t.Errorf("Delete after hint = %d, want %d", got, hinted)
	}

	dismissed := h.newJob(store.SyncJobNeedsReview)
	if rec := h.cancel(dismissed); rec.Code != http.StatusOK {
		t.Fatalf("cancel = %d %s, want 200", rec.Code, rec.Body)
	}
	if got := pv.waitDeleted(t); got != dismissed {
		t.Errorf("Delete after cancel = %d, want %d", got, dismissed)
	}
}
