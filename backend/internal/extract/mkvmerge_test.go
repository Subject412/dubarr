package extract

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"
)

// mkvmergeBanner is the real first line of `mkvmerge --version`.
const mkvmergeBanner = "mkvmerge v74.0.0 ('Nice Try') 64-bit"

// mkvCall records the argv of one faked tool invocation.
type mkvCall struct {
	args []string
}

// fakeMkvmergeWorker builds a Worker whose mkvmerge is pinned to a fake path
// and whose identification runner is the supplied fake. No store, prober or
// media fixture is involved: audioTracks only needs the binary path and the
// command runner.
func fakeMkvmergeWorker(run func(ctx context.Context, name string, args ...string) ([]byte, []byte, error)) *Worker {
	return &Worker{
		mkvmerge: "/fake/mkvmerge",
		identify: run,
		debugf:   func(string, ...any) {},
	}
}

// mkvmergeCalls counts the invocations the fake run recorded, split by argv
// shape: the identification (-J) and the version banner (--version).
func mkvmergeCalls(calls []mkvCall) (identify, version int) {
	for _, call := range calls {
		if len(call.args) == 0 {
			continue
		}
		switch call.args[0] {
		case "-J":
			identify++
		case "--version":
			version++
		}
	}
	return identify, version
}

// assertIdentifyArgv pins the retry to the same argv as the first attempt.
func assertIdentifyArgv(t *testing.T, calls []mkvCall, donor string) {
	t.Helper()
	for _, call := range calls {
		if len(call.args) == 0 || call.args[0] != "-J" {
			continue
		}
		if len(call.args) != 2 || call.args[1] != donor {
			t.Errorf("mkvmerge -J argv = %q, want [-J %s]", call.args, donor)
		}
	}
}

const validIdentification = `{"tracks":[{"id":3,"type":"audio","properties":{"duration":5000000000}}]}`

func TestAudioTracksRetriesOnceOnInvalidJSON(t *testing.T) {
	donor := "/donor/Film.mkv"
	var calls []mkvCall
	identifyRuns := 0
	w := fakeMkvmergeWorker(func(_ context.Context, name string, args ...string) ([]byte, []byte, error) {
		calls = append(calls, mkvCall{args: append([]string{}, args...)})
		if len(args) > 0 && args[0] == "--version" {
			return []byte(mkvmergeBanner + "\n"), nil, nil
		}
		identifyRuns++
		if identifyRuns == 1 {
			// stderr noise must not count towards the document or its decode.
			return []byte(`{"tracks":[`), []byte("Warning: truncated stream\n"), nil
		}
		return []byte(validIdentification), nil, nil
	})

	tracks, err := w.audioTracks(context.Background(), donor)
	if err != nil {
		t.Fatalf("audioTracks: %v", err)
	}
	if len(tracks) != 1 || tracks[0].ID != 3 {
		t.Fatalf("tracks = %+v, want one track with id 3", tracks)
	}
	if delta := tracks[0].Duration - 5*time.Second; delta > time.Millisecond || delta < -time.Millisecond {
		t.Errorf("duration = %v, want 5s", tracks[0].Duration)
	}
	identify, version := mkvmergeCalls(calls)
	if identify != 2 {
		t.Errorf("mkvmerge -J ran %d times, want exactly 2 (one retry)", identify)
	}
	if version != 0 {
		t.Errorf("mkvmerge --version ran %d times, want 0: a successful retry is not an error", version)
	}
	assertIdentifyArgv(t, calls, donor)
}

func TestAudioTracksNamesToolAndVersionWhenRetryAlsoFails(t *testing.T) {
	invalid := []byte(`{"tracks":[`)
	var calls []mkvCall
	w := fakeMkvmergeWorker(func(_ context.Context, name string, args ...string) ([]byte, []byte, error) {
		calls = append(calls, mkvCall{args: append([]string{}, args...)})
		if len(args) > 0 && args[0] == "--version" {
			return []byte(mkvmergeBanner + "\n"), nil, nil
		}
		return invalid, []byte("Warning: something on stderr\n"), nil
	})

	donor := "/donor/Truncated.mkv"
	_, err := w.audioTracks(context.Background(), donor)
	if err == nil {
		t.Fatal("audioTracks accepted invalid identification JSON")
	}
	identify, _ := mkvmergeCalls(calls)
	if identify != 2 {
		t.Errorf("mkvmerge -J ran %d times, want exactly 2", identify)
	}
	assertIdentifyArgv(t, calls, donor)
	msg := err.Error()
	for _, want := range []string{
		"mkvmerge",
		"v74.0.0",
		donor,
		"not valid JSON",
		"(" + strconv.Itoa(len(invalid)) + " bytes)",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("error %q does not contain %q", msg, want)
		}
	}
	if strings.Contains(msg, "Warning") {
		t.Errorf("error %q leaked stderr into the decode evidence", msg)
	}
}

func TestAudioTracksDoesNotRetryAToolFailure(t *testing.T) {
	firstLineOut := "mkvmerge: The file is truncated."
	var calls []mkvCall
	w := fakeMkvmergeWorker(func(_ context.Context, name string, args ...string) ([]byte, []byte, error) {
		calls = append(calls, mkvCall{args: append([]string{}, args...)})
		if len(args) > 0 && args[0] == "--version" {
			return []byte(mkvmergeBanner + "\n"), nil, nil
		}
		return nil, []byte(firstLineOut + "\nsecond line"), errors.New("exit status 1")
	})

	_, err := w.audioTracks(context.Background(), "/donor/Corrupt.mkv")
	if err == nil {
		t.Fatal("audioTracks accepted a failed mkvmerge run")
	}
	identify, _ := mkvmergeCalls(calls)
	if identify != 1 {
		t.Errorf("mkvmerge -J ran %d times, want exactly 1: a tool failure is not retried", identify)
	}
	for _, want := range []string{"mkvmerge v74.0.0", firstLineOut} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
}

func TestAudioTracksHappyPathRunsOnce(t *testing.T) {
	var calls []mkvCall
	w := fakeMkvmergeWorker(func(_ context.Context, name string, args ...string) ([]byte, []byte, error) {
		calls = append(calls, mkvCall{args: append([]string{}, args...)})
		if len(args) > 0 && args[0] == "--version" {
			return []byte(mkvmergeBanner + "\n"), nil, nil
		}
		// stderr warnings are common and do not invalidate a complete document.
		return []byte(validIdentification), []byte("Warning: non-fatal\n"), nil
	})

	tracks, err := w.audioTracks(context.Background(), "/donor/Film.mkv")
	if err != nil {
		t.Fatalf("audioTracks: %v", err)
	}
	if len(tracks) != 1 || tracks[0].ID != 3 {
		t.Fatalf("tracks = %+v, want one track with id 3", tracks)
	}
	identify, version := mkvmergeCalls(calls)
	if identify != 1 {
		t.Errorf("mkvmerge -J ran %d times, want exactly 1", identify)
	}
	if version != 0 {
		t.Errorf("mkvmerge --version ran %d times, want 0 on the happy path", version)
	}
}

func TestAudioTracksDoesNotRetryOnCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var calls []mkvCall
	w := fakeMkvmergeWorker(func(_ context.Context, name string, args ...string) ([]byte, []byte, error) {
		calls = append(calls, mkvCall{args: append([]string{}, args...)})
		if len(args) > 0 && args[0] == "--version" {
			return nil, nil, context.Canceled
		}
		// Simulate cancellation after the first run produced a partial document.
		cancel()
		return []byte(`{"tracks":[`), nil, nil
	})

	_, err := w.audioTracks(ctx, "/donor/Cancelled.mkv")
	if err == nil {
		t.Fatal("audioTracks accepted invalid JSON from a cancelled job")
	}
	identify, version := mkvmergeCalls(calls)
	if identify != 1 {
		t.Errorf("mkvmerge -J ran %d times, want exactly 1: a cancelled context stops the retry", identify)
	}
	if version != 0 {
		t.Errorf("mkvmerge --version ran %d times, want 0 after cancellation", version)
	}
	for _, want := range []string{"mkvmerge (version unavailable)", "not valid JSON"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
}

func TestAudioTracksNamesVersionUnavailableWhenBannerFails(t *testing.T) {
	var calls []mkvCall
	w := fakeMkvmergeWorker(func(_ context.Context, name string, args ...string) ([]byte, []byte, error) {
		calls = append(calls, mkvCall{args: append([]string{}, args...)})
		if len(args) > 0 && args[0] == "--version" {
			return nil, []byte("exec: \"mkvmerge\": executable file not found"), errors.New("exec: not found")
		}
		return []byte(`{"tracks":[`), nil, nil
	})

	_, err := w.audioTracks(context.Background(), "/donor/NoBanner.mkv")
	if err == nil {
		t.Fatal("audioTracks accepted invalid identification JSON")
	}
	identify, _ := mkvmergeCalls(calls)
	if identify != 2 {
		t.Errorf("mkvmerge -J ran %d times, want exactly 2 before the banner failure", identify)
	}
	for _, want := range []string{"mkvmerge (version unavailable)", "not valid JSON", "/donor/NoBanner.mkv"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
}

func TestAudioTracksCapsUnexpectedVersionBanner(t *testing.T) {
	longBanner := "mkvmerge " + strings.Repeat("x", 200)
	w := fakeMkvmergeWorker(func(_ context.Context, _ string, args ...string) ([]byte, []byte, error) {
		if len(args) > 0 && args[0] == "--version" {
			return []byte(longBanner + "\n"), nil, nil
		}
		return []byte(`{"tracks":[`), nil, nil
	})

	_, err := w.audioTracks(context.Background(), "/donor/OddBanner.mkv")
	if err == nil {
		t.Fatal("audioTracks accepted invalid identification JSON")
	}
	msg := err.Error()
	if !strings.Contains(msg, "mkvmerge (version unavailable)") {
		t.Errorf("error %q does not fall back to the bounded label", msg)
	}
	if strings.Contains(msg, "mkvmerge mkvmerge") {
		t.Errorf("error %q doubled the tool name", msg)
	}
	if strings.Contains(msg, strings.Repeat("x", 40)) {
		t.Errorf("error %q copied an unbounded banner into the label", msg)
	}
}
