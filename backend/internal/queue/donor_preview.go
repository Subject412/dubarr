package queue

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Subject412/dubarr/backend/internal/probe"
	"github.com/Subject412/dubarr/backend/internal/store"
	"github.com/Subject412/dubarr/backend/internal/watch"
)

// The donor preview is a read-only, bounded transcode of one stored donor
// stream, served to the browser as Opus/WebM. It never writes the donor or the
// queue row, never caches to disk and never touches the vault.
const (
	// previewDefaultExcerpt is the excerpt a click plays without a window.
	previewDefaultExcerpt = 30 * time.Second
	// previewMaxExcerpt is the largest window an operator may request.
	previewMaxExcerpt = 60 * time.Second
	// previewMinExcerpt keeps an excerpt audible when a window is clamped to
	// the end of a short track.
	previewMinExcerpt = time.Second
	// previewPerRow allows one preview per queue row: the UI plays one at a
	// time, and a second request on the same row is almost always a double
	// click whose old connection is still closing.
	previewPerRow = 1
	// previewProcessCap bounds the ffmpeg processes a small appliance runs for
	// previews at once.
	previewProcessCap = 3
	// previewFirstByteTimeout is the default hang guard: a preview that has
	// produced no bytes by then is killed rather than pinning a request.
	previewFirstByteTimeout = 10 * time.Second
	// previewFirstChunk is the buffer the first read fills. The first chunk is
	// not written until the process has proved it can produce audio, so a
	// pre-first-byte failure is an honest JSON error instead of a truncated
	// 200.
	previewFirstChunk = 32 * 1024
	// previewStderrLimit is how much stderr is kept for the failure sentence;
	// the rest is consumed and discarded so a chatty ffmpeg can never block on
	// a full pipe.
	previewStderrLimit = 2048
)

// donorPreviewDescriptor is the `?describe=1` representation: the guard's
// verdict plus the effective window, so the UI can name a refusal and show a
// total without trusting a live WebM's duration.
type donorPreviewDescriptor struct {
	QueueID     int64  `json:"queue_id"`
	StreamIndex int    `json:"stream_index"`
	URL         string `json:"url"`
	Mime        string `json:"mime"`
	FromMS      int64  `json:"from_ms"`
	ExcerptMS   int64  `json:"excerpt_ms"`
	TrackMS     int64  `json:"track_ms"`
}

// previewPlan is the resolved request: the stored donor path, the stream and
// the clamped window. Nothing here came from a query parameter except the
// window; the path and stream index come from the row and the probe.
type previewPlan struct {
	queueID int64
	stream  int
	path    string
	fromMS  int64
	toMS    int64
	trackMS int64
}

func (p previewPlan) excerptMS() int64 { return p.toMS - p.fromMS }

func (p previewPlan) descriptor(r *http.Request) donorPreviewDescriptor {
	query := url.Values{}
	query.Set("from_ms", strconv.FormatInt(p.fromMS, 10))
	query.Set("to_ms", strconv.FormatInt(p.toMS, 10))
	return donorPreviewDescriptor{
		QueueID:     p.queueID,
		StreamIndex: p.stream,
		URL:         r.URL.Path + "?" + query.Encode(),
		Mime:        "audio/webm",
		FromMS:      p.fromMS,
		ExcerptMS:   p.toMS - p.fromMS,
		TrackMS:     p.trackMS,
	}
}

// handleDonorPreview serves one donor track: `?describe=1` is the JSON
// preflight, HEAD the guard without a process, and everything else the live
// excerpt. Main's method pattern answers 405 for other verbs.
func (s *Service) handleDonorPreview(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.DB == nil {
		writeError(w, http.StatusServiceUnavailable, "queue store is not configured")
		return
	}
	plan, ok := s.resolvePreview(w, r)
	if !ok {
		return
	}
	ffmpeg, err := s.resolvePreviewFFmpeg()
	if err != nil {
		// A missing tool is a preflight failure for every representation, not
		// a silent success that only fails once the browser asks for bytes.
		writeError(w, http.StatusServiceUnavailable, "ffmpeg is not available, so the preview cannot be transcoded")
		return
	}
	if strings.TrimSpace(r.URL.Query().Get("describe")) == "1" {
		writeJSON(w, http.StatusOK, plan.descriptor(r))
		return
	}
	if r.Method == http.MethodHead {
		writePreviewHeaders(w)
		w.WriteHeader(http.StatusOK)
		return
	}
	s.streamPreview(w, r, plan, ffmpeg)
}

// resolvePreview runs the one guard shared by the descriptor, HEAD and the
// stream. It reads only the row and the row's file, and writes only an error
// response; the returned plan is legal to stream.
func (s *Service) resolvePreview(w http.ResponseWriter, r *http.Request) (previewPlan, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid queue id")
		return previewPlan{}, false
	}
	stream, err := strconv.Atoi(r.PathValue("stream"))
	if err != nil || stream < 0 {
		writeError(w, http.StatusBadRequest, "invalid stream index")
		return previewPlan{}, false
	}

	row, found, err := s.store.ImportCandidateSummaryByID(r.Context(), id)
	if err != nil {
		slog.Default().Debug("queue: donor preview could not read the queue item",
			"component", "queue", "queue_id", id, "error", err)
		writeError(w, http.StatusInternalServerError, "could not read the queue item")
		return previewPlan{}, false
	}
	if !found {
		writeError(w, http.StatusNotFound, "queue item not found")
		return previewPlan{}, false
	}
	status := store.ImportStatus(row.Status)
	if !status.AllowsPreview() {
		if status == store.ImportExtracting {
			writeError(w, http.StatusConflict, "the donor is being extracted; the preview is unavailable")
		} else {
			writeError(w, http.StatusConflict, "the queue item is no longer pending approval")
		}
		return previewPlan{}, false
	}

	watchDir, err := s.watchDir(r)
	if err != nil {
		slog.Default().Debug("queue: donor preview could not read the watch folder",
			"component", "queue", "queue_id", id, "error", err)
		writeError(w, http.StatusInternalServerError, "the watch folder is unavailable")
		return previewPlan{}, false
	}
	if strings.TrimSpace(watchDir) == "" {
		writeError(w, http.StatusInternalServerError, "the watch folder is unavailable")
		return previewPlan{}, false
	}

	resolved, err := watch.ResolveInside(watchDir, row.SourceFilePath)
	if err != nil {
		// The stored path is the only input; an escape is a server invariant
		// breach, never a client permission problem.
		switch {
		case errors.Is(err, watch.ErrRootUnavailable):
			slog.Default().Debug("queue: donor preview watch root is unavailable",
				"component", "queue", "queue_id", id, "error", err)
			writeError(w, http.StatusInternalServerError, "the watch folder is unavailable")
		case errors.Is(err, watch.ErrOutsideRoot):
			slog.Default().Warn("queue: donor preview path escaped the watch root",
				"component", "queue", "queue_id", id, "error", err)
			writeError(w, http.StatusInternalServerError, "the donor file could not be resolved inside the watch folder")
		case errors.Is(err, fs.ErrNotExist):
			writeError(w, http.StatusNotFound, "the donor file is missing or unreadable")
		default:
			slog.Default().Debug("queue: donor preview could not resolve the donor",
				"component", "queue", "queue_id", id, "error", err)
			writeError(w, http.StatusInternalServerError, "the donor file could not be resolved inside the watch folder")
		}
		return previewPlan{}, false
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() {
		writeError(w, http.StatusNotFound, "the donor file is missing or unreadable")
		return previewPlan{}, false
	}

	probeCtx, cancel := context.WithTimeout(r.Context(), watchProbeTimeout)
	media, err := s.prober.Probe(probeCtx, resolved)
	cancel()
	if err != nil || media == nil {
		slog.Default().Debug("queue: donor preview could not probe the donor",
			"component", "queue", "queue_id", id, "error", err)
		writeError(w, http.StatusInternalServerError, "the donor file could not be probed")
		return previewPlan{}, false
	}
	if !previewHasTrack(media, stream) {
		writeError(w, http.StatusNotFound, "donor track not found")
		return previewPlan{}, false
	}

	var trackMS int64
	if duration, known := media.TrackDuration(stream); known {
		trackMS = duration.Milliseconds()
	}
	fromMS, toMS, message := parsePreviewWindow(r.URL.Query(), trackMS)
	if message != "" {
		writeError(w, http.StatusBadRequest, message)
		return previewPlan{}, false
	}
	return previewPlan{
		queueID: id,
		stream:  stream,
		path:    resolved,
		fromMS:  fromMS,
		toMS:    toMS,
		trackMS: trackMS,
	}, true
}

// previewHasTrack reports whether the probed file really carries that audio
// stream. It is the probe's audio-only list, so index 0 (video) and subtitle
// indices cannot pass.
func previewHasTrack(media *probe.MediaInfo, stream int) bool {
	for _, track := range media.Tracks {
		if track.Index == stream {
			return true
		}
	}
	return false
}

// parsePreviewWindow turns from_ms/to_ms into the effective window. The empty
// message means the window is legal. An explicit window wider than the cap is
// a refusal rather than a silent clamp, because the caller asked for something
// the contract does not offer; a window the track cannot fit is a refusal too.
// Only the minimum length is clamped, so a track ending inside the window still
// plays its last audible second.
func parsePreviewWindow(query url.Values, trackMS int64) (int64, int64, string) {
	fromMS := int64(0)
	if raw := strings.TrimSpace(query.Get("from_ms")); raw != "" {
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || parsed < 0 {
			return 0, 0, "invalid preview window"
		}
		fromMS = parsed
	}
	toMS := fromMS + int64(previewDefaultExcerpt/time.Millisecond)
	if raw := strings.TrimSpace(query.Get("to_ms")); raw != "" {
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return 0, 0, "invalid preview window"
		}
		toMS = parsed
	}
	if toMS <= fromMS {
		return 0, 0, "invalid preview window"
	}
	if toMS-fromMS > int64(previewMaxExcerpt/time.Millisecond) {
		return 0, 0, "invalid preview window"
	}
	if trackMS > 0 {
		if fromMS >= trackMS {
			return 0, 0, "the preview window is outside the track"
		}
		if toMS > trackMS {
			toMS = trackMS
		}
	}
	if minimum := int64(previewMinExcerpt / time.Millisecond); toMS-fromMS < minimum {
		toMS = fromMS + minimum
	}
	return fromMS, toMS, ""
}

// resolvePreviewFFmpeg pins the binary from the test seam or resolves it on
// PATH. A pinned path is trusted; the empty path is the shipped default.
func (s *Service) resolvePreviewFFmpeg() (string, error) {
	if s.ffmpegPath != "" {
		return s.ffmpegPath, nil
	}
	return exec.LookPath("ffmpeg")
}

// previewArgs is the one argv the preview runs: an input-side seek, the stored
// row's stream, a bounded excerpt, and a browser-native Opus/WebM pipe.
func previewArgs(plan previewPlan) []string {
	return []string{
		"-hide_banner", "-nostdin", "-loglevel", "error",
		"-ss", previewSeconds(plan.fromMS),
		"-i", plan.path,
		"-map", "0:" + strconv.Itoa(plan.stream),
		"-vn", "-sn", "-dn",
		"-t", previewSeconds(plan.excerptMS()),
		"-c:a", "libopus", "-b:a", "96k", "-ac", "2", "-ar", "48000",
		"-f", "webm", "pipe:1",
	}
}

// previewSeconds formats a millisecond offset for ffmpeg's argv.
func previewSeconds(ms int64) string {
	return strconv.FormatFloat(float64(ms)/1000, 'f', 3, 64)
}

// acquirePreview claims one of the per-row and process-wide slots. It returns
// false when either cap is full; the caller answers 429.
func (s *Service) acquirePreview(id int64) bool {
	s.previewMu.Lock()
	defer s.previewMu.Unlock()
	if s.previewOpen >= previewProcessCap {
		return false
	}
	if s.previewRows == nil {
		s.previewRows = make(map[int64]int)
	}
	if s.previewRows[id] >= previewPerRow {
		return false
	}
	s.previewOpen++
	s.previewRows[id]++
	return true
}

// releasePreview returns the slots claimed by acquirePreview.
func (s *Service) releasePreview(id int64) {
	s.previewMu.Lock()
	defer s.previewMu.Unlock()
	if s.previewOpen > 0 {
		s.previewOpen--
	}
	if held := s.previewRows[id]; held <= 1 {
		delete(s.previewRows, id)
	} else {
		s.previewRows[id] = held - 1
	}
}

// previewChunk is one read of the preview's stdout. A chunk with no bytes and
// an error is the process ending without audio.
type previewChunk struct {
	data []byte
	err  error
}

// previewStop names why the first-chunk wait ended. None means a chunk is
// served, whatever else happened first.
type previewStop int

const (
	previewStopNone previewStop = iota
	previewStopDeadline
	previewStopCancelled
)

// previewDrainTimeout bounds both the post-kill drain of the reader's single
// send and the wait for the child to be reaped. A child in uninterruptible
// sleep never closes its pipe and never exits, and the handler's preview slot
// must not stay pinned on that.
const previewDrainTimeout = 2 * time.Second

// awaitPreviewFirstChunk waits for the first stdout chunk, the deadline, or the
// request ending. Both stop paths look at the reader once more before killing:
// a chunk that has already arrived is audio that exists, and killing first
// would answer 500 for a live transcode. On the deadline that look is the only
// rescue, because a chunk found after the kill is discarded rather than written
// as a truncated 200; on cancellation a post-kill chunk is still served, since
// the stream has already proved it produces audio. Otherwise the caller's stop
// answer applies, after a bounded drain so a child stuck in uninterruptible
// sleep cannot pin the preview slot.
func awaitPreviewFirstChunk(ctx context.Context, deadline <-chan time.Time, first <-chan previewChunk, drain time.Duration, kill func()) (previewChunk, previewStop) {
	select {
	case head := <-first:
		return head, previewStopNone
	case <-deadline:
		if head, ok := takePreviewChunk(first); ok {
			return head, previewStopNone
		}
		kill()
		head, _ := awaitPreviewDrain(first, drain)
		return head, previewStopDeadline
	case <-ctx.Done():
		if head, ok := takePreviewChunk(first); ok {
			return head, previewStopNone
		}
		kill()
		head, ok := awaitPreviewDrain(first, drain)
		if ok && len(head.data) > 0 {
			return head, previewStopNone
		}
		return head, previewStopCancelled
	}
}

// takePreviewChunk reports the reader's chunk if it has already been sent.
func takePreviewChunk(first <-chan previewChunk) (previewChunk, bool) {
	select {
	case head := <-first:
		return head, true
	default:
		return previewChunk{}, false
	}
}

// awaitPreviewDrain takes the reader's send after a kill, bounded so a stuck
// child cannot hold the handler. Ok is false when the bound expires. The caller
// decides whether the chunk is still usable; a chunk found after a kill cannot
// be written on the deadline without truncating it.
func awaitPreviewDrain(first <-chan previewChunk, drain time.Duration) (previewChunk, bool) {
	timer := time.NewTimer(drain)
	defer timer.Stop()
	select {
	case head := <-first:
		return head, true
	case <-timer.C:
		return previewChunk{}, false
	}
}

// previewStopFailure is the operator-visible answer for a wait that ended
// without a chunk. Only none is not a failure; every other stop, including one
// added later without its own answer, is a 500 rather than a zero status
// WriteHeader would panic on.
func previewStopFailure(stop previewStop) (int, string) {
	if stop == previewStopNone {
		return http.StatusOK, ""
	}
	return http.StatusInternalServerError, "the preview could not be transcoded"
}

// waitPreviewProcess reaps the preview's child without letting it pin the
// handler. cmd.Wait blocks in wait4 until the child exits, so a child in
// uninterruptible sleep would hold the handler goroutine and its preview slot
// no matter what WaitDelay says; waiting in a goroutine and bounding the wait
// is what actually frees the slot. That goroutine leaks in the pathological
// case, which is the accepted price. The returned error is nil when the bound
// expired before the child was reaped.
func (s *Service) waitPreviewProcess(cmd *exec.Cmd) error {
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	timer := time.NewTimer(s.previewDrain)
	defer timer.Stop()
	select {
	case err := <-done:
		return err
	case <-timer.C:
		slog.Default().Debug("queue: donor preview process did not exit within the drain bound",
			"component", "queue")
		return nil
	}
}

// streamPreview transcodes and writes the excerpt. The headers are written only
// after the first chunk arrives, so a failure before audio is a JSON error
// rather than a truncated 200.
func (s *Service) streamPreview(w http.ResponseWriter, r *http.Request, plan previewPlan, ffmpeg string) {
	if !s.acquirePreview(plan.queueID) {
		w.Header().Set("Retry-After", "1")
		writeError(w, http.StatusTooManyRequests, "too many previews are playing; stop one and try again")
		return
	}
	defer s.releasePreview(plan.queueID)

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	cmd := exec.CommandContext(ctx, ffmpeg, previewArgs(plan)...)
	stderr := &boundedStderr{limit: previewStderrLimit, redact: plan.path}
	cmd.Stderr = stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "the preview could not be transcoded")
		return
	}
	if err := cmd.Start(); err != nil {
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
			writeError(w, http.StatusServiceUnavailable, "ffmpeg is not available, so the preview cannot be transcoded")
			return
		}
		slog.Default().Debug("queue: donor preview could not start ffmpeg",
			"component", "queue", "queue_id", plan.queueID, "stream", plan.stream, "error", err)
		writeError(w, http.StatusInternalServerError, "the preview could not be transcoded")
		return
	}

	first := make(chan previewChunk, 1)
	go func() {
		buffer := make([]byte, previewFirstChunk)
		n, readErr := stdout.Read(buffer)
		first <- previewChunk{data: buffer[:n], err: readErr}
	}()

	timer := time.NewTimer(s.previewFirstByte)
	defer timer.Stop()
	head, stop := awaitPreviewFirstChunk(ctx, timer.C, first, s.previewDrain, func() { _ = cmd.Process.Kill() })
	switch stop {
	case previewStopDeadline:
		cancel()
		_ = s.waitPreviewProcess(cmd)
		slog.Default().Debug("queue: donor preview timed out before the first byte",
			"component", "queue", "queue_id", plan.queueID, "stream", plan.stream,
			"stderr", stderr.String())
		code, message := previewStopFailure(stop)
		writeError(w, code, message)
		return
	case previewStopCancelled:
		_ = s.waitPreviewProcess(cmd)
		slog.Default().Debug("queue: donor preview cancelled before the first byte",
			"component", "queue", "queue_id", plan.queueID, "stream", plan.stream)
		code, message := previewStopFailure(stop)
		writeError(w, code, message)
		return
	}

	if len(head.data) == 0 {
		cancel()
		_ = s.waitPreviewProcess(cmd)
		code, message := previewFailure(stderr.String())
		slog.Default().Debug("queue: donor preview failed before the first byte",
			"component", "queue", "queue_id", plan.queueID, "stream", plan.stream,
			"stderr", stderr.String())
		writeError(w, code, message)
		return
	}

	writePreviewHeaders(w)
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(head.data); err != nil {
		cancel()
		_ = s.waitPreviewProcess(cmd)
		slog.Default().Debug("queue: donor preview client went away",
			"component", "queue", "queue_id", plan.queueID, "stream", plan.stream)
		return
	}
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
	if head.err == nil {
		if s.copyPreviewStream(w, stdout) {
			slog.Default().Debug("queue: donor preview stopped producing bytes",
				"component", "queue", "queue_id", plan.queueID, "stream", plan.stream,
				"stderr", stderr.String())
		}
	}
	cancel()
	waitErr := s.waitPreviewProcess(cmd)
	if waitErr != nil {
		slog.Default().Debug("queue: donor preview ended early",
			"component", "queue", "queue_id", plan.queueID, "stream", plan.stream,
			"stderr", stderr.String())
	}
}

// copyPreviewStream streams the transcode to w, ending at EOF, a write error,
// or a read that makes no progress within the drain bound. The bound matters
// after the 200 as much as before it: a child that holds its pipe open without
// writing (or sits in uninterruptible sleep) never delivers the EOF the context
// kill was supposed to cause, and the handler and its preview slot would stay
// pinned. Stalled reports that the bound, not EOF, ended the copy.
func (s *Service) copyPreviewStream(w io.Writer, stdout io.Reader) (stalled bool) {
	type readResult struct {
		data []byte
		err  error
	}
	buffer := make([]byte, previewFirstChunk)
	for {
		done := make(chan readResult, 1)
		go func() {
			n, err := stdout.Read(buffer)
			done <- readResult{data: buffer[:n], err: err}
		}()
		timer := time.NewTimer(s.previewDrain)
		var result readResult
		select {
		case result = <-done:
			timer.Stop()
		case <-timer.C:
			return true
		}
		if len(result.data) > 0 {
			if _, err := w.Write(result.data); err != nil {
				return false
			}
		}
		if result.err != nil {
			return false
		}
	}
}

// writePreviewHeaders sets the stream's fixed headers. There is deliberately no
// Content-Length, Accept-Ranges or Content-Disposition: the bytes are generated
// live and have no stable identity.
func writePreviewHeaders(w http.ResponseWriter) {
	header := w.Header()
	header.Set("Content-Type", "audio/webm")
	header.Set("Cache-Control", "no-store")
	header.Set("X-Content-Type-Options", "nosniff")
}

// previewFailure maps ffmpeg's captured stderr to the failure sentence. An
// encoder-less build is named, because "the preview could not be transcoded"
// would send an operator hunting the wrong problem.
func previewFailure(stderr string) (int, string) {
	lower := strings.ToLower(stderr)
	if strings.Contains(lower, "unknown encoder") && strings.Contains(lower, "libopus") {
		return http.StatusServiceUnavailable, "ffmpeg was built without the libopus encoder, so the preview cannot be transcoded"
	}
	return http.StatusInternalServerError, "the preview could not be transcoded"
}

// boundedStderr keeps the first limit bytes of ffmpeg's stderr and discards the
// rest. Discarding matters: an unread stderr pipe eventually blocks ffmpeg and
// wedges the preview. String elides redact, so the resolved donor path (and
// therefore its canonical root) never reaches a log line.
type boundedStderr struct {
	mu     sync.Mutex
	buf    bytes.Buffer
	limit  int
	redact string
}

func (b *boundedStderr) Write(p []byte) (int, error) {
	written := len(p)
	b.mu.Lock()
	defer b.mu.Unlock()
	if room := b.limit - b.buf.Len(); room > 0 {
		if len(p) > room {
			p = p[:room]
		}
		_, _ = b.buf.Write(p)
	}
	return written, nil
}

func (b *boundedStderr) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := strings.TrimSpace(b.buf.String())
	if b.redact != "" {
		out = strings.ReplaceAll(out, b.redact, "<donor>")
	}
	return out
}
