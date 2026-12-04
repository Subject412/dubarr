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

// fakeMkvmergeWorker builds a Worker whose mkvmerge is pinned to a fake path
// and whose run is the supplied fake. No store, prober or media fixture is
// involved: audioTracks only needs the binary path and the command runner.
func fakeMkvmergeWorker(run func(ctx context.Context, name string, args ...string) ([]byte, error)) *Worker {
	return &Worker{
		mkvmerge: "/fake/mkvmerge",
		run:      run,
		debugf:   func(string, ...any) {},
	}
}

// mkvmergeCalls counts the invocations the fake run recorded, split by argv
// shape: the identification (-J) and the version banner (--version).
func mkvmergeCalls(calls [][]string) (identify, version int) {
	for _, args := range calls {
		if len(args) == 0 {
			continue
		}
		switch args[0] {
		case "-J":
			identify++
		case "--version":
			version++
		}
	}
	return identify, version
}

const validIdentification = `{"tracks":[{"id":3,"type":"audio","properties":{"duration":5000000000}}]}`

func TestAudioTracksRetriesOnceOnInvalidJSON(t *testing.T) {
	var calls [][]string
	identifyRuns := 0
	w := fakeMkvmergeWorker(func(_ context.Context, name string, args ...string) ([]byte, error) {
		calls = append(calls, append([]string{}, args...))
		if len(args) > 0 && args[0] == "--version" {
			return []byte(mkvmergeBanner + "\n"), nil
		}
		identifyRuns++
		if identifyRuns == 1 {
			return []byte(`{"tracks":[`), nil
		}
		return []byte(validIdentification), nil
	})

	tracks, err := w.audioTracks(context.Background(), "/donor/Film.mkv")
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
}

func TestAudioTracksNamesToolAndVersionWhenRetryAlsoFails(t *testing.T) {
	invalid := []byte(`{"tracks":[`)
	var calls [][]string
	w := fakeMkvmergeWorker(func(_ context.Context, name string, args ...string) ([]byte, error) {
		calls = append(calls, append([]string{}, args...))
		if len(args) > 0 && args[0] == "--version" {
			return []byte(mkvmergeBanner + "\n"), nil
		}
		return invalid, nil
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
}

func TestAudioTracksDoesNotRetryAToolFailure(t *testing.T) {
	firstLineOut := "mkvmerge: The file is truncated."
	var calls [][]string
	w := fakeMkvmergeWorker(func(_ context.Context, name string, args ...string) ([]byte, error) {
		calls = append(calls, append([]string{}, args...))
		if len(args) > 0 && args[0] == "--version" {
			return []byte(mkvmergeBanner + "\n"), nil
		}
		return []byte(firstLineOut + "\nsecond line"), errors.New("exit status 1")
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
	var calls [][]string
	w := fakeMkvmergeWorker(func(_ context.Context, name string, args ...string) ([]byte, error) {
		calls = append(calls, append([]string{}, args...))
		if len(args) > 0 && args[0] == "--version" {
			return []byte(mkvmergeBanner + "\n"), nil
		}
		return []byte(validIdentification), nil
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
