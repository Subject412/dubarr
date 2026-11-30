package arrsync

import (
	"context"
	"testing"
	"time"

	"github.com/Subject412/dubarr/backend/internal/arr"
)

// TestRunAfterPassContainsTheHook pins the post-pass contract: the hook runs
// once, a nil hook is a no-op, and a panicking hook is logged instead of
// unwinding the pass loop.
func TestRunAfterPassContainsTheHook(t *testing.T) {
	var logs int
	p := &Poller{
		logf: func(string, ...any) { logs++ },
	}

	// Nil hook: nothing to do, nothing logged.
	p.runAfterPass(context.Background())
	if logs != 0 {
		t.Fatalf("nil hook logged %d line(s)", logs)
	}

	calls := 0
	p.afterPass = func(context.Context) { calls++ }
	p.runAfterPass(context.Background())
	if calls != 1 {
		t.Fatalf("hook calls = %d, want 1", calls)
	}

	p.afterPass = func(context.Context) { panic("retry exploded") }
	p.runAfterPass(context.Background()) // must not propagate
	if logs != 1 {
		t.Errorf("panic log lines = %d, want 1", logs)
	}

	// A cancelled pass context is not a reason to start new work.
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	calls = 0
	p.afterPass = func(context.Context) { calls++ }
	p.runAfterPass(cancelled)
	if calls != 0 {
		t.Errorf("hook ran on a cancelled context")
	}
}

// TestAfterPassRunsWithThePassSlotReleased pins the resource contract: the
// after-pass retry is a separate piece of work, so by the time it runs the
// single pass slot is free. Otherwise the Library would read "Syncing" and
// every refresh would answer 409 busy for the whole bounded retry.
func TestAfterPassRunsWithThePassSlotReleased(t *testing.T) {
	r := newRig(t)

	var (
		p                 *Poller
		hookRan           bool
		syncingDuringHook bool
		slotAvailable     bool
	)
	poller, err := New(Deps{
		Store:    r.store,
		Settings: r.settings,
		Secrets:  r.secrets,
		Interval: time.Minute,
		Timeout:  testHTTPTimeout,
		Logf:     r.t.Logf,
		AfterPass: func(context.Context) {
			hookRan = true
			syncingDuringHook = p.Syncing()
			// Prove the slot is actually usable, not merely reported free: a
			// concurrent refresh would call beginPass exactly like this.
			slotAvailable = p.beginPass()
			if slotAvailable {
				p.endPass()
			}
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	p = poller

	if ran := p.syncPass(context.Background(), string(arr.KindRadarr)); !ran {
		t.Fatal("syncPass = false, want a completed pass")
	}
	if !hookRan {
		t.Fatal("after-pass hook did not run")
	}
	if syncingDuringHook {
		t.Error("Syncing() = true while the after-pass hook ran")
	}
	if !slotAvailable {
		t.Error("the pass slot was not free while the after-pass hook ran")
	}
	if p.Syncing() {
		t.Error("Syncing() = true after the pass returned")
	}
}
