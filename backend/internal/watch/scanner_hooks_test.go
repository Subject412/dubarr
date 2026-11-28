package watch

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

// TestAddCandidateHookKeepsTheGateHook is the U5 wiring contract: the gate's
// single-slot SetCandidateHook must keep running when a second concern is
// appended with AddCandidateHook, in installation order.
func TestAddCandidateHookKeepsTheGateHook(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "tagged [ArcA310].mkv"))

	sc, err := New(newFakeStore(), []string{root}, testProvider(time.Second))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	var calls []string
	sc.SetCandidateHook(func(context.Context, string, string, int64) error {
		calls = append(calls, "gate")
		return nil
	})
	sc.AddCandidateHook(func(context.Context, string, string, int64) error {
		calls = append(calls, "auto-match")
		return nil
	})

	res, err := settleScan(t, sc)
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if res.Added != 1 {
		t.Fatalf("Added = %d, want 1", res.Added)
	}
	if len(calls) != 2 || calls[0] != "gate" || calls[1] != "auto-match" {
		t.Fatalf("hook calls = %v, want [gate auto-match]", calls)
	}

	// SetCandidateHook still replaces the whole list: the gate installation
	// itself is unchanged, and a later replacement must not leave the appended
	// concern attached to the old gate hook.
	writeFile(t, filepath.Join(root, "second.mkv"))
	calls = nil
	sc.SetCandidateHook(func(context.Context, string, string, int64) error {
		calls = append(calls, "replacement")
		return nil
	})
	if _, err := settleScan(t, sc); err != nil {
		t.Fatalf("second Scan: %v", err)
	}
	if len(calls) != 1 || calls[0] != "replacement" {
		t.Fatalf("hook calls after replacement = %v, want [replacement]", calls)
	}
}

// TestAddCandidateHookJoinsErrors proves one failing concern does not stop the
// others: the scan reports the aggregate and both hooks still ran.
func TestAddCandidateHookJoinsErrors(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "tagged [ArcA310].mkv"))
	sc, err := New(newFakeStore(), []string{root}, testProvider(time.Second))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	var ran int
	sc.AddCandidateHook(func(context.Context, string, string, int64) error {
		ran++
		return errors.New("auto-match is down")
	})
	sc.AddCandidateHook(func(context.Context, string, string, int64) error {
		ran++
		return nil
	})

	res, err := settleScan(t, sc)
	if err == nil || len(res.Errors) != 1 {
		t.Fatalf("Scan: err=%v errors=%v, want one aggregated error", err, res.Errors)
	}
	if ran != 2 {
		t.Errorf("hooks run = %d, want both", ran)
	}
}
