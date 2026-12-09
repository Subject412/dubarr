package syncworker

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Subject412/dubarr/backend/internal/store"
	"github.com/Subject412/dubarr/backend/internal/toolout"
	"github.com/Subject412/dubarr/backend/internal/transcode"
)

// TestErrorSummary pins the storage shaping #496 relies on: one line for the
// column, redacted, and a head+tail window so the stage prefix and the tool's
// cause both survive the 1000-byte cap.
func TestErrorSummary(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{
			name: "short message is unchanged",
			err:  errors.New("boom"),
			want: "boom",
		},
		{
			name: "multi-line output is flattened",
			err:  errors.New("syncworker: job 7 transcode (rule 1)\n\n  Could not open encoder before EOF\n"),
			want: "syncworker: job 7 transcode (rule 1) Could not open encoder before EOF",
		},
		{
			name: "secrets are redacted",
			err:  errors.New("tool failed: password=hunter2 token=abc123"),
			want: "tool failed: password=*** token=***",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := errorSummary(tc.err); got != tc.want {
				t.Fatalf("errorSummary() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestErrorSummaryCapsAtAHeadAndTailWindow(t *testing.T) {
	cause := "Could not open encoder before EOF / Invalid argument / Conversion failed!"
	msg := "syncworker: job 12345 transcode (rule 1): " + strings.Repeat("filler ", 300) + cause
	got := errorSummary(errors.New(msg))

	if len(got) > 1000 {
		t.Fatalf("errorSummary() is %d bytes, want at most 1000", len(got))
	}
	if !utf8.ValidString(got) {
		t.Fatalf("errorSummary() = %q, not valid UTF-8", got)
	}
	if !strings.HasPrefix(got, "syncworker: job 12345 transcode (rule 1)") {
		t.Errorf("errorSummary() = %q, want the stage prefix kept as the head", got)
	}
	if !strings.Contains(got, "…") {
		t.Errorf("errorSummary() = %q, want a truncated marker", got)
	}
	if !strings.HasSuffix(got, "Conversion failed!") {
		t.Errorf("errorSummary() = %q, want the tool cause kept as the tail", got)
	}
}

// TestProcessOnceTranscodeFailureStoresTheToolTail is the #496 acceptance shape
// without the lab: a failed encode stores what the tool said, not the input
// banner, and the stored row is what GET /api/sync/queue reports.
func TestProcessOnceTranscodeFailureStoresTheToolTail(t *testing.T) {
	r := newRig(t)
	setAudioRules(t, r, `{"rules":[{"enabled":true,"when":{"channel_count":2},"then":{"codec":"aac","bitrate_bps":128000}}]}`)
	jobID := r.newJob(t)
	r.stage(t, jobID)

	ffmpegErr := strings.Join([]string{
		"Input #0, matroska,webm, from 'dub.mka':",
		"  Duration: 01:00:00.00, start: 0.000000, bitrate: 1536 kb/s",
		"  Stream #0:0(pol): Audio: pcm_s24le, 48000 Hz, 5.1(side), s32 (24 bit)",
		"Stream mapping:",
		"  Stream #0:0 -> #0:0 (pcm_s24le (native) -> opus (libopus))",
		"Press [q] to stop, [?] for help",
		"[aost#0:0/libopus] [enc:libopus] Could not open encoder before EOF",
		"[aost#0:0/libopus] Task finished with error code: -22 (Invalid argument)",
		"[aost#0:0/libopus] Terminating thread with return code -22 (Invalid argument)",
		"Conversion failed!",
	}, "\n")

	tr := &fakeTranscoder{err: fmt.Errorf("%w: ffmpeg: exit status 234: %s; password=hunter2",
		transcode.ErrTool, toolout.Tail([]byte(ffmpegErr)))}
	w := newWorker(t, r, &fakeExecutor{report: stableReport()}, &fakeMuxer{}, &fakeRescanner{})
	w.transcoder = tr

	processPass(t, w)
	rec, _, _ := r.store.SyncJobByID(context.Background(), jobID)
	if rec.Status != store.SyncJobFailed {
		t.Fatalf("status = %q (%s), want failed", rec.Status, rec.ErrorMessage)
	}
	for _, want := range []string{"Could not open encoder before EOF", "Conversion failed!", "syncworker: job"} {
		if !strings.Contains(rec.ErrorMessage, want) {
			t.Errorf("error_message %q should carry %q", rec.ErrorMessage, want)
		}
	}
	if strings.Contains(rec.ErrorMessage, "Input #0") {
		t.Errorf("error_message %q should not lead with the banner", rec.ErrorMessage)
	}
	if strings.Contains(rec.ErrorMessage, "hunter2") {
		t.Errorf("error_message %q should be redacted", rec.ErrorMessage)
	}
	if len(rec.ErrorMessage) > 1000 {
		t.Errorf("error_message is %d bytes, want at most 1000", len(rec.ErrorMessage))
	}
}
