package fix

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// slowAutofixEnv is an in-place failure whose fix command writes marker and
// then hangs for a minute.
func slowAutofixEnv(t *testing.T) (*testEnv, string) {
	t.Helper()
	marker := filepath.Join(t.TempDir(), "started")
	fixCmd := markedHelperCommand("write-and-sleep", marker, "x")
	e, _ := fixEnv(t, "checks:\n"+checkLine("lint", lintRun, fixCmd)+fixPolicy("3"))
	return e, marker
}

// startSlowAutofix runs ApplyAutofix on ctx in the background and returns
// once the fix command is running; the channel is closed when the call
// returns.
func startSlowAutofix(ctx context.Context, t *testing.T, e *testEnv, marker string) <-chan struct{} {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, err := e.svc.ApplyAutofix(ctx, "lint-1"); err == nil {
			t.Error("the interrupted call returned no error")
		}
	}()
	deadline := time.Now().Add(20 * time.Second)
	for {
		if _, err := os.Stat(marker); err == nil {
			return done
		}
		if time.Now().After(deadline) {
			t.Fatal("the fix command did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// checkClose calls Close and fails unless it returns promptly and only
// after the call in flight returned; later calls fail at once.
func checkClose(t *testing.T, e *testEnv, done <-chan struct{}) {
	t.Helper()
	start := time.Now()
	e.svc.Close()
	select {
	case <-done:
	default:
		t.Fatal("Close returned while the call was still running")
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("Close took %v", d)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	start = time.Now()
	if _, err := e.svc.ApplyAutofix(ctx, "lint-1"); err == nil || time.Since(start) > 5*time.Second {
		t.Fatalf("a call after Close ran (%v, %v)", err, time.Since(start))
	}
}

// A call blocked in a slow command returns promptly once its context is
// cancelled, and Close returns after it.
func TestCloseAfterTheCallsContextIsCancelled(t *testing.T) {
	t.Parallel()
	e, marker := slowAutofixEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := startSlowAutofix(ctx, t, e, marker)
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the call did not return after its context was cancelled")
	}
	checkClose(t, e, done)
}

// The SDK does not cancel a running call's context when its own context
// ends (it waits for the call), so Close itself interrupts the call in
// flight and then waits for it.
func TestCloseInterruptsTheCallInFlight(t *testing.T) {
	t.Parallel()
	e, marker := slowAutofixEnv(t)
	done := startSlowAutofix(context.Background(), t, e, marker)
	checkClose(t, e, done)
	if e.tr.Git("status", "--porcelain", "-uall") != "" {
		t.Fatal("the checkout is not clean after the interrupted call")
	}
}

// Close with no call in flight returns at once, and twice is fine.
func TestCloseIdle(t *testing.T) {
	t.Parallel()
	e, _ := fixEnv(t, fixConfig())
	e.svc.Close()
	e.svc.Close()
}
