package queue

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Subject412/dubarr/backend/internal/probe"
)

// previewProbeJSON is a donor with a 10-minute TrueHD track (1) and a Polish
// AC-3 track (2), so the preview has room to exercise the 30 s default and the
// 60 s cap without clamping.
const previewProbeJSON = `{"format":{"format_name":"matroska","duration":"600.0"},"streams":[
 {"index":0,"codec_type":"video","codec_name":"h264"},
 {"index":1,"codec_type":"audio","codec_name":"truehd","channels":8,"channel_layout":"7.1","duration":"600.0","bit_rate":"4000000","tags":{"language":"eng","title":"TrueHD Atmos"}},
 {"index":2,"codec_type":"audio","codec_name":"ac3","channels":6,"channel_layout":"5.1","duration":"600.0","bit_rate":"640000","tags":{"language":"pol","title":"Polski"}}
]}`

// previewOtherProbeJSON is a second donor whose only audio stream is index 5,
// so a stream index that exists only in another row can be refused.
const previewOtherProbeJSON = `{"format":{"format_name":"matroska","duration":"60.0"},"streams":[
 {"index":0,"codec_type":"video","codec_name":"h264"},
 {"index":5,"codec_type":"audio","codec_name":"dts","channels":6,"channel_layout":"5.1","duration":"60.0","tags":{"language":"jpn"}}
]}`

// fakeFFmpeg is a shell script standing in for the real binary. It records its
// argv and pid before running body, so a test can prove which file the handler
// asked for and that the process is reaped.
type fakeFFmpeg struct {
	path string
	args string
	pid  string
}

func newFakeFFmpeg(t *testing.T, body string) *fakeFFmpeg {
	t.Helper()
	dir := t.TempDir()
	f := &fakeFFmpeg{
		path: filepath.Join(dir, "ffmpeg"),
		args: filepath.Join(dir, "args"),
		pid:  filepath.Join(dir, "pid"),
	}
	script := "#!/bin/sh\n" +
		fmt.Sprintf("printf '%%s\\n' \"$@\" > %q\n", f.args) +
		fmt.Sprintf("printf '%%s\\n' \"$$\" > %q\n", f.pid) +
		body + "\n"
	if err := os.WriteFile(f.path, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake ffmpeg: %v", err)
	}
	return f
}

// argv returns the recorded fake-ffmpeg arguments, failing if the script never
// ran (which is itself the assertion for a route that must not spawn).
func (f *fakeFFmpeg) argv(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(f.args)
	if err != nil {
		t.Fatalf("fake ffmpeg did not run: %v", err)
	}
	return strings.Split(strings.TrimRight(string(data), "\n"), "\n")
}

// pidOf returns the pid the fake recorded, failing when it never started.
func (f *fakeFFmpeg) pidOf(t *testing.T) int {
	t.Helper()
	data, err := os.ReadFile(f.pid)
	if err != nil {
		t.Fatalf("fake ffmpeg recorded no pid: %v", err)
	}
	var pid int
	if _, err := fmt.Sscanf(strings.TrimSpace(string(data)), "%d", &pid); err != nil {
		t.Fatalf("parse fake pid %q: %v", data, err)
	}
	return pid
}

// didRun reports whether the fake was executed at all.
func (f *fakeFFmpeg) didRun() bool {
	_, err := os.Stat(f.args)
	return err == nil
}

// newPreviewHarness pins both preview dependencies through Dependencies, the
// way production wires them, so the copy lines in RegisterRoutes are exercised.
func newPreviewHarness(t *testing.T, ffmpeg *fakeFFmpeg) *harness {
	t.Helper()
	return newPreviewHarnessWithTimeout(t, ffmpeg, 2*time.Second)
}

// newPreviewHarnessWithTimeout is newPreviewHarness with a deterministic
// no-bytes timeout for the hang-guard test.
func newPreviewHarnessWithTimeout(t *testing.T, ffmpeg *fakeFFmpeg, d time.Duration) *harness {
	t.Helper()
	h := newHarnessWithDeps(t, func(deps *Dependencies) {
		if ffmpeg != nil {
			deps.FFmpegPath = ffmpeg.path
		}
		deps.PreviewFirstByteTimeout = d
	})
	h.probeJSON = previewProbeJSON
	return h
}

// TestPreviewDependenciesAreCopied proves RegisterRoutes carries the preview
// dependencies into the Service, so a preview cannot silently fall back to a
// PATH lookup or the 10 s default in a test that pinned neither.
func TestPreviewDependenciesAreCopied(t *testing.T) {
	fake := newFakeFFmpeg(t, "echo FAKEAUDIO")
	h := newPreviewHarnessWithTimeout(t, fake, 300*time.Millisecond)
	if h.svc.ffmpegPath != fake.path {
		t.Errorf("svc.ffmpegPath = %q, want %q", h.svc.ffmpegPath, fake.path)
	}
	if h.svc.previewFirstByte != 300*time.Millisecond {
		t.Errorf("svc.previewFirstByte = %v, want 300ms", h.svc.previewFirstByte)
	}

	// A zero dependency keeps the shipped default rather than a zero timer.
	def := newHarness(t)
	if def.svc.previewFirstByte != previewFirstByteTimeout {
		t.Errorf("default svc.previewFirstByte = %v, want %v", def.svc.previewFirstByte, previewFirstByteTimeout)
	}
}

func previewURL(id int64, stream int) string {
	return fmt.Sprintf("/api/queue/%d/tracks/%d/audio", id, stream)
}

// firstByteRecorder records a response and closes started on the first body
// write, so a cancellation test can wait for audio instead of racing the
// handler's first read.
type firstByteRecorder struct {
	*httptest.ResponseRecorder
	started chan struct{}
	once    sync.Once
}

func newFirstByteRecorder() *firstByteRecorder {
	return &firstByteRecorder{ResponseRecorder: httptest.NewRecorder(), started: make(chan struct{})}
}

func (r *firstByteRecorder) Write(p []byte) (int, error) {
	r.once.Do(func() { close(r.started) })
	return r.ResponseRecorder.Write(p)
}

// doPreview runs the request and returns the finished recorder.
func doPreview(h *harness, method, path string, ctx context.Context, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	if ctx != nil {
		req = req.WithContext(ctx)
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	rec := httptest.NewRecorder()
	h.mux.ServeHTTP(rec, req)
	return rec
}

func decodePreviewJSON(t *testing.T, rec *httptest.ResponseRecorder) donorPreviewDescriptor {
	t.Helper()
	var body donorPreviewDescriptor
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode preview descriptor: %v (%s)", err, rec.Body.String())
	}
	return body
}

func wantSequence(t *testing.T, argv []string, sequence ...string) {
	t.Helper()
	for i := 0; i+len(sequence) <= len(argv); i++ {
		match := true
		for j, want := range sequence {
			if argv[i+j] != want {
				match = false
				break
			}
		}
		if match {
			return
		}
	}
	t.Fatalf("argv %v does not contain %v", argv, sequence)
}

func wantNotContains(t *testing.T, argv []string, value string) {
	t.Helper()
	for _, arg := range argv {
		if arg == value {
			t.Fatalf("argv %v contains %q", argv, value)
		}
	}
}

// insertCandidateBypassingCheck writes a row with a status the schema CHECK
// would refuse, so the handler's defence against a corrupt or legacy value is
// exercised. One connection is held for the PRAGMA and the INSERT.
func (h *harness) insertCandidateBypassingCheck(t *testing.T, source, status string) int64 {
	t.Helper()
	ctx := context.Background()
	conn, err := h.db.Conn(ctx)
	if err != nil {
		t.Fatalf("db conn: %v", err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(ctx, `PRAGMA ignore_check_constraints = 1`); err != nil {
		t.Fatalf("ignore check constraints: %v", err)
	}
	defer func() { _, _ = conn.ExecContext(ctx, `PRAGMA ignore_check_constraints = 0`) }()
	res, err := conn.ExecContext(ctx,
		`INSERT INTO import_queue (source_file_path, filename, file_size, status)
		 VALUES (?, ?, 1, ?)`,
		source, filepath.Base(source), status)
	if err != nil {
		t.Fatalf("insert import_queue status %q: %v", status, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("candidate id: %v", err)
	}
	return id
}

// previewRowState is the slice of the queue row a preview must never write.
type previewRowState struct {
	status       string
	stage        string
	stageNull    bool
	updatedAt    string
	selected     string
	selectedNull bool
}

func readPreviewRowState(t *testing.T, db *sql.DB, id int64) previewRowState {
	t.Helper()
	var (
		state    previewRowState
		stage    sql.NullString
		selected sql.NullString
	)
	err := db.QueryRow(
		`SELECT status, stage, updated_at, selected_exports_json
		 FROM import_queue WHERE id = ?`, id).
		Scan(&state.status, &stage, &state.updatedAt, &selected)
	if err != nil {
		t.Fatalf("read queue row %d: %v", id, err)
	}
	state.stage, state.stageNull = stage.String, !stage.Valid
	state.selected, state.selectedNull = selected.String, !selected.Valid
	return state
}

func fileDigest(t *testing.T, path string) (string, int64, int64) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	sum := sha256.Sum256(data)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	return hex.EncodeToString(sum[:]), info.Size(), info.ModTime().UnixNano()
}

// TestDonorPreviewDescribe proves the preflight representation: the same guard,
// no process, and the effective window named in the URL.
func TestDonorPreviewDescribe(t *testing.T) {
	fake := newFakeFFmpeg(t, "echo FAKEAUDIO")
	h := newPreviewHarness(t, fake)
	watchDir := t.TempDir()
	h.setWatchDir(t, watchDir)
	_, id := h.seedWatchCandidate(t, watchDir, "Madagascar.2005.TrueHD.Atmos.mkv", 1)

	rec := doPreview(h, http.MethodGet, previewURL(id, 1)+"?describe=1", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("describe status = %d: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
		t.Errorf("describe Content-Type = %q, want application/json", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("describe Cache-Control = %q, want no-store", got)
	}
	body := decodePreviewJSON(t, rec)
	wantURL := fmt.Sprintf("/api/queue/%d/tracks/1/audio?from_ms=0&to_ms=30000", id)
	if body.QueueID != id || body.StreamIndex != 1 {
		t.Errorf("descriptor ids = (%d, %d), want (%d, 1)", body.QueueID, body.StreamIndex, id)
	}
	if body.URL != wantURL {
		t.Errorf("descriptor url = %q, want %q", body.URL, wantURL)
	}
	if body.Mime != "audio/webm" {
		t.Errorf("descriptor mime = %q, want audio/webm", body.Mime)
	}
	if body.FromMS != 0 || body.ExcerptMS != 30000 || body.TrackMS != 600000 {
		t.Errorf("descriptor window = from %d excerpt %d track %d, want 0/30000/600000",
			body.FromMS, body.ExcerptMS, body.TrackMS)
	}
	if fake.didRun() {
		t.Errorf("describe spawned ffmpeg")
	}

	// An explicit window is echoed in the descriptor URL.
	rec = doPreview(h, http.MethodGet, previewURL(id, 1)+"?describe=1&from_ms=120000&to_ms=150000", nil, nil)
	body = decodePreviewJSON(t, rec)
	wantURL = fmt.Sprintf("/api/queue/%d/tracks/1/audio?from_ms=120000&to_ms=150000", id)
	if body.URL != wantURL || body.FromMS != 120000 || body.ExcerptMS != 30000 {
		t.Errorf("descriptor = %+v, want url %q from 120000 excerpt 30000", body, wantURL)
	}
}

// TestDonorPreviewStreamsExcerpt is the main path: one bounded Opus/WebM stream
// built from the row's own stored path and mapped stream.
func TestDonorPreviewStreamsExcerpt(t *testing.T) {
	fake := newFakeFFmpeg(t, "echo FAKEAUDIO")
	h := newPreviewHarness(t, fake)
	watchDir := t.TempDir()
	h.setWatchDir(t, watchDir)
	path, id := h.seedWatchCandidate(t, watchDir, "Madagascar.2005.TrueHD.Atmos.mkv", 1)

	rec := doPreview(h, http.MethodGet, previewURL(id, 1), nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("stream status = %d: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Body.String(); got != "FAKEAUDIO\n" {
		t.Errorf("stream body = %q, want FAKEAUDIO", got)
	}
	headers := map[string]string{
		"Content-Type":           "audio/webm",
		"Cache-Control":          "no-store",
		"X-Content-Type-Options": "nosniff",
	}
	for key, want := range headers {
		if got := rec.Header().Get(key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	for _, absent := range []string{"Accept-Ranges", "Content-Range", "Content-Disposition"} {
		if got := rec.Header().Get(absent); got != "" {
			t.Errorf("%s = %q, want absent", absent, got)
		}
	}

	argv := fake.argv(t)
	wantSequence(t, argv, "-i", path)
	wantSequence(t, argv, "-map", "0:1")
	wantSequence(t, argv, "-ss", "0.000")
	wantSequence(t, argv, "-t", "30.000")
	wantSequence(t, argv, "-c:a", "libopus")
	wantSequence(t, argv, "-f", "webm", "pipe:1")
}

// TestDonorPreviewUsesStoredPathAndOwnStreams proves the input and stream come
// from the row, never from a query parameter, and that a stream index present
// only in another row is refused.
func TestDonorPreviewUsesStoredPathAndOwnStreams(t *testing.T) {
	fake := newFakeFFmpeg(t, "echo FAKEAUDIO")
	h := newPreviewHarness(t, fake)
	watchDir := t.TempDir()
	h.setWatchDir(t, watchDir)
	mainPath, mainID := h.seedWatchCandidate(t, watchDir, "Madagascar.2005.TrueHD.Atmos.mkv", 1)
	otherPath, otherID := h.seedWatchCandidate(t, watchDir, "Shrek.the.Third.DTS-X.mkv", 1)

	h.prober = probe.New(probe.Dependencies{
		FFprobePath: "ffprobe",
		LookPath:    func(string) (string, error) { return "ffprobe", nil },
		Run: func(_ context.Context, _ string, args ...string) ([]byte, error) {
			h.probeCalls++
			switch filepath.Base(args[len(args)-1]) {
			case filepath.Base(otherPath):
				return []byte(previewOtherProbeJSON), nil
			default:
				return []byte(previewProbeJSON), nil
			}
		},
		CacheSize: -1,
	})
	h.svc.prober = h.prober

	rec := doPreview(h, http.MethodGet, previewURL(mainID, 1)+"?path="+otherPath+"&path=/etc/passwd", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("stream status = %d: %s", rec.Code, rec.Body.String())
	}
	argv := fake.argv(t)
	wantSequence(t, argv, "-i", mainPath)
	wantNotContains(t, argv, otherPath)
	wantNotContains(t, argv, "/etc/passwd")

	// Stream 5 belongs to the other row only.
	rec = doPreview(h, http.MethodGet, previewURL(mainID, 5), nil, nil)
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "donor track not found") {
		t.Fatalf("other row's stream = %d %s, want 404 donor track not found", rec.Code, rec.Body.String())
	}
	// The other row's own stream is legal.
	rec = doPreview(h, http.MethodGet, previewURL(otherID, 5), nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("other row stream 5 = %d: %s", rec.Code, rec.Body.String())
	}
	// Stream 5 is that row's only audio track: its audio position is 0 but its
	// container index is 5, so a position/index confusion mapped the wrong one.
	argv = fake.argv(t)
	wantSequence(t, argv, "-map", "0:5")
}

// TestDonorPreviewUnknownIDsAndStreams pins the parse and lookup refusals.
func TestDonorPreviewUnknownIDsAndStreams(t *testing.T) {
	fake := newFakeFFmpeg(t, "echo FAKEAUDIO")
	h := newPreviewHarness(t, fake)
	watchDir := t.TempDir()
	h.setWatchDir(t, watchDir)
	_, id := h.seedWatchCandidate(t, watchDir, "Madagascar.2005.TrueHD.Atmos.mkv", 1)

	cases := []struct {
		name string
		path string
		code int
		body string
	}{
		{"non-numeric id", "/api/queue/abc/tracks/1/audio", http.StatusBadRequest, "invalid queue id"},
		{"zero id", "/api/queue/0/tracks/1/audio", http.StatusBadRequest, "invalid queue id"},
		{"negative id", "/api/queue/-3/tracks/1/audio", http.StatusBadRequest, "invalid queue id"},
		{"unknown id", "/api/queue/99999/tracks/1/audio", http.StatusNotFound, "queue item not found"},
		{"non-numeric stream", fmt.Sprintf("/api/queue/%d/tracks/abc/audio", id), http.StatusBadRequest, "invalid stream index"},
		{"negative stream", "/api/queue/" + fmt.Sprint(id) + "/tracks/-1/audio", http.StatusBadRequest, "invalid stream index"},
		{"video index", previewURL(id, 0), http.StatusNotFound, "donor track not found"},
		{"absent audio index", previewURL(id, 9), http.StatusNotFound, "donor track not found"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := doPreview(h, http.MethodGet, tc.path, nil, nil)
			if rec.Code != tc.code || !strings.Contains(rec.Body.String(), tc.body) {
				t.Fatalf("%s = %d %s, want %d %q", tc.path, rec.Code, rec.Body.String(), tc.code, tc.body)
			}
		})
	}
	if fake.didRun() {
		t.Errorf("a refused request spawned ffmpeg")
	}
}

// TestDonorPreviewRefusesNonPreviewableStatuses pins the lifecycle predicate at
// the route: only pending_approval is readable, and extracting gets its own
// sentence.
func TestDonorPreviewRefusesNonPreviewableStatuses(t *testing.T) {
	fake := newFakeFFmpeg(t, "echo FAKEAUDIO")
	h := newPreviewHarness(t, fake)
	watchDir := t.TempDir()
	h.setWatchDir(t, watchDir)

	bypass := map[string]bool{"": true, "bogus": true}
	cases := []struct {
		status string
		code   int
		body   string
	}{
		{"scanning", http.StatusConflict, "the queue item is no longer pending approval"},
		{"extracting", http.StatusConflict, "the donor is being extracted; the preview is unavailable"},
		{"completed", http.StatusConflict, "the queue item is no longer pending approval"},
		{"ignored", http.StatusConflict, "the queue item is no longer pending approval"},
		{"failed", http.StatusConflict, "the queue item is no longer pending approval"},
		{"", http.StatusConflict, "the queue item is no longer pending approval"},
		{"bogus", http.StatusConflict, "the queue item is no longer pending approval"},
	}
	for i, tc := range cases {
		t.Run(fmt.Sprintf("%q", tc.status), func(t *testing.T) {
			name := fmt.Sprintf("donor-%d.mkv", i)
			path := filepath.Join(watchDir, name)
			if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
				t.Fatalf("write %s: %v", path, err)
			}
			var id int64
			if bypass[tc.status] {
				id = h.insertCandidateBypassingCheck(t, path, tc.status)
			} else {
				id = h.insertCandidate(t, path, tc.status, 1)
			}
			rec := doPreview(h, http.MethodGet, previewURL(id, 1), nil, nil)
			if rec.Code != tc.code || !strings.Contains(rec.Body.String(), tc.body) {
				t.Fatalf("status %q = %d %s, want %d %q", tc.status, rec.Code, rec.Body.String(), tc.code, tc.body)
			}
		})
	}
	if fake.didRun() {
		t.Errorf("a non-previewable row spawned ffmpeg")
	}
}

// TestDonorPreviewConfinement pins D6: a stored path that resolves outside the
// watch root is a 500 invariant breach that never leaks the path; a missing
// donor file is a 404; a bad root is a 500.
func TestDonorPreviewConfinement(t *testing.T) {
	fake := newFakeFFmpeg(t, "echo FAKEAUDIO")

	t.Run("outside file", func(t *testing.T) {
		h := newPreviewHarness(t, fake)
		watchDir := t.TempDir()
		h.setWatchDir(t, watchDir)
		outsideDir := t.TempDir()
		outside := filepath.Join(outsideDir, "elsewhere.mkv")
		if err := os.WriteFile(outside, []byte("x"), 0o600); err != nil {
			t.Fatalf("write outside: %v", err)
		}
		id := h.insertCandidate(t, outside, "pending_approval", 1)
		rec := doPreview(h, http.MethodGet, previewURL(id, 1), nil, nil)
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("outside path = %d: %s", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "could not be resolved inside the watch folder") {
			t.Errorf("body = %s", rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), outsideDir) || strings.Contains(rec.Body.String(), outside) {
			t.Errorf("body leaked the resolved path: %s", rec.Body.String())
		}
	})

	t.Run("symlink escape", func(t *testing.T) {
		h := newPreviewHarness(t, fake)
		watchDir := t.TempDir()
		h.setWatchDir(t, watchDir)
		outside := filepath.Join(t.TempDir(), "elsewhere.mkv")
		if err := os.WriteFile(outside, []byte("x"), 0o600); err != nil {
			t.Fatalf("write outside: %v", err)
		}
		link := filepath.Join(watchDir, "escape.mkv")
		if err := os.Symlink(outside, link); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		id := h.insertCandidate(t, link, "pending_approval", 1)
		rec := doPreview(h, http.MethodGet, previewURL(id, 1), nil, nil)
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("symlink escape = %d: %s", rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), outside) {
			t.Errorf("body leaked the resolved path: %s", rec.Body.String())
		}
	})

	t.Run("missing root", func(t *testing.T) {
		h := newPreviewHarness(t, fake)
		missing := filepath.Join(t.TempDir(), "gone")
		h.setWatchDir(t, missing)
		id := h.insertCandidate(t, filepath.Join(missing, "donor.mkv"), "pending_approval", 1)
		rec := doPreview(h, http.MethodGet, previewURL(id, 1), nil, nil)
		if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "the watch folder is unavailable") {
			t.Fatalf("missing root = %d %s, want 500 watch folder", rec.Code, rec.Body.String())
		}
	})

	t.Run("root is a file", func(t *testing.T) {
		h := newPreviewHarness(t, fake)
		rootFile := filepath.Join(t.TempDir(), "root.mkv")
		if err := os.WriteFile(rootFile, []byte("x"), 0o600); err != nil {
			t.Fatalf("write root file: %v", err)
		}
		h.setWatchDir(t, rootFile)
		id := h.insertCandidate(t, filepath.Join(filepath.Dir(rootFile), "donor.mkv"), "pending_approval", 1)
		rec := doPreview(h, http.MethodGet, previewURL(id, 1), nil, nil)
		if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "the watch folder is unavailable") {
			t.Fatalf("root-is-file = %d %s, want 500 watch folder", rec.Code, rec.Body.String())
		}
	})

	t.Run("missing donor file", func(t *testing.T) {
		h := newPreviewHarness(t, fake)
		watchDir := t.TempDir()
		h.setWatchDir(t, watchDir)
		path, id := h.seedWatchCandidate(t, watchDir, "gone.mkv", 1)
		if err := os.Remove(path); err != nil {
			t.Fatalf("remove donor: %v", err)
		}
		rec := doPreview(h, http.MethodGet, previewURL(id, 1), nil, nil)
		if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "the donor file is missing or unreadable") {
			t.Fatalf("missing donor = %d %s, want 404", rec.Code, rec.Body.String())
		}
	})

	if fake.didRun() {
		t.Errorf("a refused path spawned ffmpeg")
	}
}

// TestDonorPreviewWindow pins D3: the default, the cap, the track clamp and the
// refusals.
func TestDonorPreviewWindow(t *testing.T) {
	fake := newFakeFFmpeg(t, "echo FAKEAUDIO")
	h := newPreviewHarness(t, fake)
	watchDir := t.TempDir()
	h.setWatchDir(t, watchDir)
	_, id := h.seedWatchCandidate(t, watchDir, "Madagascar.2005.TrueHD.Atmos.mkv", 1)

	bad := []struct {
		query string
		body  string
	}{
		{"from_ms=-1", "invalid preview window"},
		{"from_ms=abc", "invalid preview window"},
		{"to_ms=0", "invalid preview window"},
		{"from_ms=0&to_ms=61000", "invalid preview window"},
		{"from_ms=600000", "the preview window is outside the track"},
	}
	for _, tc := range bad {
		t.Run(tc.query, func(t *testing.T) {
			rec := doPreview(h, http.MethodGet, previewURL(id, 1)+"?"+tc.query, nil, nil)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), tc.body) {
				t.Fatalf("?%s = %d %s, want 400 %q", tc.query, rec.Code, rec.Body.String(), tc.body)
			}
		})
	}

	rec := doPreview(h, http.MethodGet, previewURL(id, 1)+"?from_ms=120000&to_ms=150000", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("explicit window = %d: %s", rec.Code, rec.Body.String())
	}
	argv := fake.argv(t)
	wantSequence(t, argv, "-ss", "120.000")
	wantSequence(t, argv, "-t", "30.000")

	// A 10 s track clamps a default 30 s window to a 1 s minimum.
	h.probeJSON = harnessProbeJSON
	rec = doPreview(h, http.MethodGet, previewURL(id, 1)+"?describe=1&from_ms=9000", nil, nil)
	body := decodePreviewJSON(t, rec)
	if body.TrackMS != 10000 || body.ExcerptMS != 1000 || body.FromMS != 9000 {
		t.Fatalf("clamped descriptor = %+v, want from 9000 excerpt 1000 track 10000", body)
	}
}

// TestDonorPreviewRangeAndHead pins D4 and the HEAD preflight.
func TestDonorPreviewRangeAndHead(t *testing.T) {
	fake := newFakeFFmpeg(t, "echo FAKEAUDIO")
	h := newPreviewHarness(t, fake)
	watchDir := t.TempDir()
	h.setWatchDir(t, watchDir)
	_, id := h.seedWatchCandidate(t, watchDir, "Madagascar.2005.TrueHD.Atmos.mkv", 1)

	rec := doPreview(h, http.MethodGet, previewURL(id, 1), nil, map[string]string{"Range": "bytes=0-9"})
	if rec.Code != http.StatusOK || rec.Body.String() != "FAKEAUDIO\n" {
		t.Fatalf("range request = %d %q, want 200 with the whole body", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Range"); got != "" {
		t.Errorf("Content-Range = %q, want absent", got)
	}
	if got := rec.Header().Get("Accept-Ranges"); got != "" {
		t.Errorf("Accept-Ranges = %q, want absent", got)
	}

	// A second fake, so the HEAD below cannot be satisfied by the GET's spawn.
	headFake := newFakeFFmpeg(t, "echo FAKEAUDIO")
	h.svc.ffmpegPath = headFake.path
	rec = doPreview(h, http.MethodHead, previewURL(id, 2), nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("HEAD = %d: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "audio/webm" {
		t.Errorf("HEAD Content-Type = %q, want audio/webm", got)
	}
	if rec.Body.Len() != 0 {
		t.Errorf("HEAD body = %q, want empty", rec.Body.String())
	}
	if headFake.didRun() {
		t.Errorf("HEAD spawned ffmpeg")
	}
}

// TestDonorPreviewFFmpegUnavailable pins the 503 preflight for both
// representations.
func TestDonorPreviewFFmpegUnavailable(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	h := newPreviewHarness(t, nil)
	watchDir := t.TempDir()
	h.setWatchDir(t, watchDir)
	_, id := h.seedWatchCandidate(t, watchDir, "Madagascar.2005.TrueHD.Atmos.mkv", 1)

	for _, path := range []string{previewURL(id, 1), previewURL(id, 1) + "?describe=1"} {
		rec := doPreview(h, http.MethodGet, path, nil, nil)
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "ffmpeg is not available") {
			t.Fatalf("%s = %d %s, want 503 ffmpeg", path, rec.Code, rec.Body.String())
		}
	}
}

// TestDonorPreviewFFmpegFailure pins the failure shapes: JSON before the first
// byte, no truncated 200, and a 503 that names a missing encoder.
func TestDonorPreviewFFmpegFailure(t *testing.T) {
	t.Run("generic failure", func(t *testing.T) {
		fake := newFakeFFmpeg(t, "echo boom >&2\nexit 1")
		h := newPreviewHarness(t, fake)
		watchDir := t.TempDir()
		h.setWatchDir(t, watchDir)
		_, id := h.seedWatchCandidate(t, watchDir, "donor.mkv", 1)
		rec := doPreview(h, http.MethodGet, previewURL(id, 1), nil, nil)
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("failure = %d: %s", rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
			t.Errorf("failure Content-Type = %q, want JSON, not a truncated stream", got)
		}
		if !strings.Contains(rec.Body.String(), "the preview could not be transcoded") {
			t.Errorf("failure body = %s", rec.Body.String())
		}
	})

	t.Run("stderr does not leak the donor path", func(t *testing.T) {
		var logs bytes.Buffer
		previous := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
		t.Cleanup(func() { slog.SetDefault(previous) })

		h := newPreviewHarness(t, nil)
		watchDir := t.TempDir()
		h.setWatchDir(t, watchDir)
		path, id := h.seedWatchCandidate(t, watchDir, "donor.mkv", 1)
		donor, err := filepath.EvalSymlinks(path)
		if err != nil {
			t.Fatalf("EvalSymlinks %s: %v", path, err)
		}
		// Real ffmpeg prefixes its errors with the input filename, so the fake
		// writes the resolved donor path to stderr and exits before any audio.
		fake := newFakeFFmpeg(t, fmt.Sprintf("echo %q >&2\nexit 1", "boom: "+donor))
		h.svc.ffmpegPath = fake.path

		rec := doPreview(h, http.MethodGet, previewURL(id, 1), nil, nil)
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("failure = %d: %s", rec.Code, rec.Body.String())
		}
		logged := logs.String()
		if !strings.Contains(logged, "donor preview failed before the first byte") || !strings.Contains(logged, "boom") {
			t.Fatalf("logs = %q, want the failure with its scrubbed stderr", logged)
		}
		if strings.Contains(logged, donor) {
			t.Errorf("logs leaked the donor path: %q", logged)
		}
		if root := filepath.Dir(donor); strings.Contains(logged, root) {
			t.Errorf("logs leaked the canonical root %q: %q", root, logged)
		}
		if !strings.Contains(logged, "<donor>") {
			t.Errorf("logs = %q, want the path elided as <donor>", logged)
		}
	})

	t.Run("missing encoder", func(t *testing.T) {
		fake := newFakeFFmpeg(t, `echo "Unknown encoder 'libopus'" >&2`+"\nexit 1")
		h := newPreviewHarness(t, fake)
		watchDir := t.TempDir()
		h.setWatchDir(t, watchDir)
		_, id := h.seedWatchCandidate(t, watchDir, "donor.mkv", 1)
		rec := doPreview(h, http.MethodGet, previewURL(id, 1), nil, nil)
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "libopus") {
			t.Fatalf("missing encoder = %d %s, want 503 naming libopus", rec.Code, rec.Body.String())
		}
	})

	t.Run("failure after first byte", func(t *testing.T) {
		fake := newFakeFFmpeg(t, "echo MIDFAIL\nexit 1")
		h := newPreviewHarness(t, fake)
		watchDir := t.TempDir()
		h.setWatchDir(t, watchDir)
		_, id := h.seedWatchCandidate(t, watchDir, "donor.mkv", 1)
		rec := doPreview(h, http.MethodGet, previewURL(id, 1), nil, nil)
		if rec.Code != http.StatusOK || rec.Body.String() != "MIDFAIL\n" {
			t.Fatalf("mid-stream failure = %d %q, want the already-started 200", rec.Code, rec.Body.String())
		}
	})
}

// waitPreview polls until check is true, failing on a deadline.
func waitPreview(t *testing.T, what string, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if check() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// previewOpen reports the limiter's process-wide count.
func (h *harness) previewOpen() int {
	h.svc.previewMu.Lock()
	defer h.svc.previewMu.Unlock()
	return h.svc.previewOpen
}

func previewProcessAlive(pid int) bool {
	return syscall.Kill(pid, 0) == nil
}

// TestDonorPreviewFirstByteTimeout proves a silent ffmpeg is killed, reaped and
// answered with an error before any headers.
func TestDonorPreviewFirstByteTimeout(t *testing.T) {
	fake := newFakeFFmpeg(t, "exec sleep 30")
	h := newPreviewHarnessWithTimeout(t, fake, 300*time.Millisecond)
	watchDir := t.TempDir()
	h.setWatchDir(t, watchDir)
	_, id := h.seedWatchCandidate(t, watchDir, "donor.mkv", 1)

	rec := doPreview(h, http.MethodGet, previewURL(id, 1), nil, nil)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("timeout = %d: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
		t.Errorf("timeout Content-Type = %q, want JSON", got)
	}
	pid := fake.pidOf(t)
	if previewProcessAlive(pid) {
		t.Errorf("timed-out preview process %d is still alive", pid)
	}
	if got := h.previewOpen(); got != 0 {
		t.Errorf("previewOpen after timeout = %d, want 0", got)
	}
}

// TestPreviewFirstChunkServesInHandBytes proves a stop serves the chunk the
// process already wrote instead of killing a live transcode. The chunk is in
// the reader's channel before the wait, so the deadline branch's pre-kill look
// (and the cancellation branch's) must take it and leave the process alone. A
// none stop is the handler's 200-with-chunk path; a deadline/cancelled stop
// would have been the 500.
func TestPreviewFirstChunkServesInHandBytes(t *testing.T) {
	const audio = "PREVIEWONE\n"

	t.Run("cancelled request", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		first := make(chan previewChunk, 1)
		first <- previewChunk{data: []byte(audio)}
		kills := 0
		head, stop := awaitPreviewFirstChunk(ctx, make(chan time.Time), first, time.Second, func() { kills++ })
		if stop != previewStopNone {
			t.Fatalf("stop = %v, want none: an in-hand chunk must be served, not failed", stop)
		}
		if string(head.data) != audio {
			t.Fatalf("served %q, want the in-hand chunk %q", head.data, audio)
		}
		if kills != 0 {
			t.Errorf("kill calls = %d, want the in-hand chunk served without killing", kills)
		}
	})

	t.Run("deadline expired", func(t *testing.T) {
		deadline := make(chan time.Time, 1)
		deadline <- time.Now()
		first := make(chan previewChunk, 1)
		first <- previewChunk{data: []byte(audio)}
		kills := 0
		head, stop := awaitPreviewFirstChunk(context.Background(), deadline, first, time.Second, func() { kills++ })
		if stop != previewStopNone {
			t.Fatalf("stop = %v, want none: an in-hand chunk must be served, not truncated", stop)
		}
		if string(head.data) != audio {
			t.Fatalf("served %q, want the in-hand chunk %q", head.data, audio)
		}
		if kills != 0 {
			t.Errorf("kill calls = %d, want the in-hand chunk served without killing", kills)
		}
	})
	t.Run("chunk delivered by the kill", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		first := make(chan previewChunk, 1)
		kills := 0
		// The reader's pending read returns the bytes the process wrote before
		// the kill: select may pick the cancellation first, and the drain must
		// still find the chunk and serve it.
		kill := func() { kills++; first <- previewChunk{data: []byte(audio)} }
		head, stop := awaitPreviewFirstChunk(ctx, make(chan time.Time), first, time.Second, kill)
		if stop != previewStopNone {
			t.Fatalf("stop = %v, want none: a drained chunk must be served, not failed", stop)
		}
		if string(head.data) != audio {
			t.Fatalf("served %q, want the drained chunk %q", head.data, audio)
		}
		if kills != 1 {
			t.Errorf("kill calls = %d, want the process killed once", kills)
		}
	})
}

// TestPreviewFirstChunkDrainBoundExpires proves a drain that never gets its
// chunk gives up after the bound and takes the stop's failure answer, so a
// stuck child cannot pin the handler and its preview slot.
func TestPreviewFirstChunkDrainBoundExpires(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	first := make(chan previewChunk, 1)
	start := time.Now()
	head, stop := awaitPreviewFirstChunk(ctx, make(chan time.Time), first, 5*time.Millisecond, func() {})
	if stop != previewStopCancelled {
		t.Fatalf("stop = %v, want cancelled when the drain never yields", stop)
	}
	if len(head.data) != 0 {
		t.Fatalf("served %q bytes from a drain that never yielded", head.data)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("drain took %v, want it bounded by the configured 5ms", elapsed)
	}
	code, _ := previewStopFailure(stop)
	if code != http.StatusInternalServerError {
		t.Errorf("answer = %d, want 500", code)
	}
	if code, _ := previewStopFailure(previewStop(99)); code != http.StatusInternalServerError {
		t.Errorf("unknown stop answer = %d, want 500 rather than a zero status", code)
	}
}

// TestPreviewFirstChunkFailsWithoutBytes proves the stop answer the fix
// preserves: a wait that finds no chunk answers 500, not an empty 200. The EOF
// is fed through kill, modelling the reader returning as the process dies.
func TestPreviewFirstChunkFailsWithoutBytes(t *testing.T) {
	feedEOF := func(first chan previewChunk) func() {
		return func() { first <- previewChunk{err: io.EOF} }
	}
	wantFailure := func(t *testing.T, stop previewStop, head previewChunk) {
		t.Helper()
		code, message := previewStopFailure(stop)
		if code != http.StatusInternalServerError || message != "the preview could not be transcoded" {
			t.Errorf("answer = %d %q, want 500 naming the failed transcode", code, message)
		}
		if len(head.data) != 0 {
			t.Errorf("served %q bytes after a failed wait", head.data)
		}
		if !errors.Is(head.err, io.EOF) {
			t.Errorf("drained err = %v, want io.EOF", head.err)
		}
	}

	t.Run("deadline expired", func(t *testing.T) {
		deadline := make(chan time.Time, 1)
		deadline <- time.Now()
		first := make(chan previewChunk, 1)
		kills := 0
		kill := feedEOF(first)
		head, stop := awaitPreviewFirstChunk(context.Background(), deadline, first, time.Second, func() { kills++; kill() })
		if stop != previewStopDeadline {
			t.Fatalf("stop = %v, want deadline", stop)
		}
		if kills != 1 {
			t.Errorf("kill calls = %d, want the process killed once", kills)
		}
		wantFailure(t, stop, head)
	})

	t.Run("cancelled request", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		first := make(chan previewChunk, 1)
		kills := 0
		kill := feedEOF(first)
		head, stop := awaitPreviewFirstChunk(ctx, make(chan time.Time), first, time.Second, func() { kills++; kill() })
		if stop != previewStopCancelled {
			t.Fatalf("stop = %v, want cancelled", stop)
		}
		if kills != 1 {
			t.Errorf("kill calls = %d, want the process killed once", kills)
		}
		wantFailure(t, stop, head)
	})
}

// TestWaitPreviewProcessBoundsAStuckChild proves the reap is bounded even when
// Wait itself cannot return: the background child inherits stderr, so a plain
// Wait waits for it to close the pipe. The bound must free the slot first.
func TestWaitPreviewProcessBoundsAStuckChild(t *testing.T) {
	svc := &Service{previewDrain: 50 * time.Millisecond}
	cmd := exec.Command("sh", "-c", "sleep 5 & exit 0")
	cmd.Stderr = &bytes.Buffer{}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	start := time.Now()
	err := svc.waitPreviewProcess(cmd)
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("bounded wait took %v, want it to give up after the 50ms bound", elapsed)
	}
	if err != nil {
		t.Fatalf("bounded wait = %v, want nil when the bound ends the wait", err)
	}
}

// TestDonorPreviewStalledStreamReturns proves the post-200 copy is bounded too:
// a fake that writes one chunk then holds its pipe open without closing must
// not pin the handler, so the request ends near the drain bound.
func TestDonorPreviewStalledStreamReturns(t *testing.T) {
	fake := newFakeFFmpeg(t, "printf PREVIEWONE\nexec sleep 30")
	h := newPreviewHarness(t, fake)
	h.svc.previewDrain = 100 * time.Millisecond
	watchDir := t.TempDir()
	h.setWatchDir(t, watchDir)
	_, id := h.seedWatchCandidate(t, watchDir, "donor.mkv", 1)

	start := time.Now()
	rec := doPreview(h, http.MethodGet, previewURL(id, 1), nil, nil)
	if rec.Code != http.StatusOK || rec.Body.String() != "PREVIEWONE" {
		t.Fatalf("stalled stream = %d %q, want the already-started 200 with its chunk",
			rec.Code, rec.Body.String())
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("stalled stream took %v, want it ended by the 100ms drain bound", elapsed)
	}
	if got := h.previewOpen(); got != 0 {
		t.Errorf("previewOpen after the stalled stream = %d, want the slot released", got)
	}
}

// TestDonorPreviewCancellationKillsProcess proves a cancelled request kills the
// preview process, Wait reaps it, and the slot is released.
func TestDonorPreviewCancellationKillsProcess(t *testing.T) {
	fake := newFakeFFmpeg(t, "echo PREVIEWONE\nexec sleep 30")
	h := newPreviewHarness(t, fake)
	watchDir := t.TempDir()
	h.setWatchDir(t, watchDir)
	_, id := h.seedWatchCandidate(t, watchDir, "donor.mkv", 1)

	ctx, cancel := context.WithCancel(context.Background())
	rec := newFirstByteRecorder()
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		req := httptest.NewRequest(http.MethodGet, previewURL(id, 1), nil).WithContext(ctx)
		h.mux.ServeHTTP(rec, req)
		done <- rec.ResponseRecorder
	}()
	waitPreview(t, "the preview to take its slot", func() bool { return h.previewOpen() == 1 })
	// The pid exists before the fake echoes its first byte, so cancelling on it
	// races the handler's first read. Wait for the byte the assertion is about.
	select {
	case <-rec.started:
	case <-time.After(5 * time.Second):
		t.Fatal("preview never wrote its first byte")
	}
	cancel()
	select {
	case got := <-done:
		if got.Code != http.StatusOK {
			t.Errorf("cancelled stream code = %d, want the already-sent 200", got.Code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("cancelled preview handler did not return")
	}
	if pid := fake.pidOf(t); previewProcessAlive(pid) {
		t.Errorf("cancelled preview process %d is still alive", pid)
	}
	waitPreview(t, "the limiter to release", func() bool { return h.previewOpen() == 0 })
}

// TestDonorPreviewConcurrencyCaps proves one per row and three per process, and
// that both release when the request ends.
func TestDonorPreviewConcurrencyCaps(t *testing.T) {
	fake := newFakeFFmpeg(t, "echo PREVIEWONE\nexec sleep 30")

	t.Run("per row", func(t *testing.T) {
		h := newPreviewHarness(t, fake)
		watchDir := t.TempDir()
		h.setWatchDir(t, watchDir)
		_, id := h.seedWatchCandidate(t, watchDir, "donor.mkv", 1)

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() { done <- doPreview(h, http.MethodGet, previewURL(id, 1), ctx, nil) }()
		waitPreview(t, "the first preview to take its slot", func() bool { return h.previewOpen() == 1 })

		rec := doPreview(h, http.MethodGet, previewURL(id, 2), nil, nil)
		if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "1" {
			t.Fatalf("second stream of a held row = %d Retry-After %q, want 429/1",
				rec.Code, rec.Header().Get("Retry-After"))
		}

		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("held preview handler did not return after cancel")
		}
		waitPreview(t, "the per-row slot to release", func() bool { return h.previewOpen() == 0 })
	})

	t.Run("process wide", func(t *testing.T) {
		h := newPreviewHarness(t, fake)
		watchDir := t.TempDir()
		h.setWatchDir(t, watchDir)
		ids := make([]int64, 4)
		for i := range ids {
			_, ids[i] = h.seedWatchCandidate(t, watchDir, fmt.Sprintf("donor-%d.mkv", i), 1)
		}

		ctx, cancel := context.WithCancel(context.Background())
		var held []chan *httptest.ResponseRecorder
		for _, id := range ids[:3] {
			done := make(chan *httptest.ResponseRecorder, 1)
			held = append(held, done)
			go func(id int64) { done <- doPreview(h, http.MethodGet, previewURL(id, 1), ctx, nil) }(id)
		}
		waitPreview(t, "three previews to occupy the process cap", func() bool { return h.previewOpen() == 3 })

		rec := doPreview(h, http.MethodGet, previewURL(ids[3], 1), nil, nil)
		if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "1" {
			t.Fatalf("fourth row = %d Retry-After %q, want 429/1", rec.Code, rec.Header().Get("Retry-After"))
		}

		cancel()
		for _, done := range held {
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("held preview handler did not return after cancel")
			}
		}
		waitPreview(t, "the process cap to release", func() bool { return h.previewOpen() == 0 })

		fast := newFakeFFmpeg(t, "echo FAKEAUDIO")
		h.svc.ffmpegPath = fast.path
		rec = doPreview(h, http.MethodGet, previewURL(ids[3], 1), nil, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("preview after release = %d: %s", rec.Code, rec.Body.String())
		}
	})
}

// TestDonorPreviewIsReadOnly proves a stream writes neither the queue row nor
// the donor file.
func TestDonorPreviewIsReadOnly(t *testing.T) {
	fake := newFakeFFmpeg(t, "echo FAKEAUDIO")
	h := newPreviewHarness(t, fake)
	watchDir := t.TempDir()
	h.setWatchDir(t, watchDir)
	path, id := h.seedWatchCandidate(t, watchDir, "Madagascar.2005.TrueHD.Atmos.mkv", 1)

	before := readPreviewRowState(t, h.db, id)
	beforeSum, beforeSize, beforeMTime := fileDigest(t, path)

	rec := doPreview(h, http.MethodGet, previewURL(id, 1), nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("stream = %d: %s", rec.Code, rec.Body.String())
	}

	after := readPreviewRowState(t, h.db, id)
	if after != before {
		t.Errorf("queue row changed: before %+v after %+v", before, after)
	}
	afterSum, afterSize, afterMTime := fileDigest(t, path)
	if afterSum != beforeSum || afterSize != beforeSize || afterMTime != beforeMTime {
		t.Errorf("donor file changed: before %s/%d/%d after %s/%d/%d",
			beforeSum, beforeSize, beforeMTime, afterSum, afterSize, afterMTime)
	}
}

// TestDonorPreviewMissingTrackListedOnce keeps the 404 honest when the probe
// reports no audio at all.
func TestDonorPreviewNoAudioTracks(t *testing.T) {
	fake := newFakeFFmpeg(t, "echo FAKEAUDIO")
	h := newPreviewHarness(t, fake)
	h.probeJSON = `{"format":{"format_name":"matroska","duration":"10.0"},"streams":[
	 {"index":0,"codec_type":"video","codec_name":"h264"}]}`
	watchDir := t.TempDir()
	h.setWatchDir(t, watchDir)
	_, id := h.seedWatchCandidate(t, watchDir, "video-only.mkv", 1)

	rec := doPreview(h, http.MethodGet, previewURL(id, 1), nil, nil)
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "donor track not found") {
		t.Fatalf("video-only = %d %s, want 404", rec.Code, rec.Body.String())
	}
}

// TestDonorPreviewRejectsCrossSite pins #489 at the route, HEAD included: the
// gate runs before auth and before ffmpeg, so a cross-site <audio>/<video> src
// gets 403 and spawns nothing. Same-origin, no-header and Bearer callers keep
// the old behaviour.
func TestDonorPreviewRejectsCrossSite(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		t.Run(method, func(t *testing.T) {
			fake := newFakeFFmpeg(t, "echo FAKEAUDIO")
			h := newPreviewHarness(t, fake)
			watchDir := t.TempDir()
			h.setWatchDir(t, watchDir)
			_, id := h.seedWatchCandidate(t, watchDir, "Madagascar.2005.TrueHD.Atmos.mkv", 1)

			blocked := []map[string]string{
				{"Sec-Fetch-Site": "cross-site"},
				{"Sec-Fetch-Site": "same-site"},
				{"Origin": "https://evil.test"},
			}
			for _, headers := range blocked {
				rec := doPreview(h, method, previewURL(id, 1), nil, headers)
				if rec.Code != http.StatusForbidden {
					t.Fatalf("%v: status = %d, body %s, want 403", headers, rec.Code, rec.Body.String())
				}
				if got := strings.TrimSpace(rec.Body.String()); got != `{"error":"cross-origin request blocked"}` {
					t.Fatalf("%v: 403 body = %q", headers, got)
				}
			}
			if fake.didRun() {
				t.Fatal("cross-site preview spawned ffmpeg")
			}

			allowed := []map[string]string{
				nil,
				{"Sec-Fetch-Site": "same-origin"},
				{"Authorization": "Bearer token", "Sec-Fetch-Site": "cross-site"},
			}
			for _, headers := range allowed {
				rec := doPreview(h, method, previewURL(id, 1), nil, headers)
				if rec.Code != http.StatusOK {
					t.Fatalf("%v: status = %d, body %s, want 200", headers, rec.Code, rec.Body.String())
				}
			}
		})
	}
}
