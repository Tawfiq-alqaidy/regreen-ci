package fix

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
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

// Cancelling a call, or closing the service, while git pushes does not kill
// git: the push runs to the end, the result says so, and no lock file is
// left behind.
func TestCancelDuringASlowPrePushHook(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the hook relies on sh and sleep timing; Git for Windows runs hooks slowly enough to make this flaky")
	}
	for _, how := range []string{"cancel", "close"} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			e, _ := fixEnv(t, fixConfig())
			tr := e.tr
			marker := filepath.Join(t.TempDir(), "pushing")
			hook := filepath.Join(tr.Dir, ".git", "hooks", "pre-push")
			script := "#!/bin/sh\n: > '" + filepath.ToSlash(marker) + "'\nsleep 3\nexit 0\n"
			if err := os.WriteFile(hook, []byte(script), 0o700); err != nil { //nolint:gosec // G306: a hook must be executable
				t.Fatal(err)
			}
			tr.Write("src/a.go", strings.Replace(brokenA, "BAD", "GOOD", 1))

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			type outcome struct {
				res SubmitResult
				err error
			}
			got := make(chan outcome, 1)
			go func() {
				res, err := e.svc.SubmitFix(ctx, "lint-1", "fix lint")
				got <- outcome{res, err}
			}()
			deadline := time.Now().Add(30 * time.Second)
			for {
				if _, err := os.Stat(marker); err == nil {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("the pre-push hook did not run")
				}
				time.Sleep(10 * time.Millisecond)
			}
			if how == "cancel" {
				cancel()
			} else {
				e.svc.Close()
			}
			var o outcome
			select {
			case o = <-got:
			case <-time.After(30 * time.Second):
				t.Fatal("the call did not return")
			}
			if o.err != nil || o.res.Status != "pushed" || remoteTip(t, tr) != o.res.Commit {
				t.Fatalf("result %+v, err %v, remote tip %s", o.res, o.err, remoteTip(t, tr))
			}
			// A push takes ref locks, not index.lock: no lock of any kind
			// may be left anywhere under .git.
			if locks := lockFiles(t, filepath.Join(tr.Dir, ".git")); len(locks) > 0 {
				t.Fatalf("lock files left behind: %v", locks)
			}
			if s := tr.Git("status", "--porcelain"); s != "" {
				t.Fatalf("status %q", s)
			}
		})
	}
}

// A call cancelled while its checks run stops there: nothing is committed
// or pushed, and no lock file is left behind.
func TestCancelDuringTheChecksCommitsNothing(t *testing.T) {
	t.Parallel()
	marker := filepath.Join(t.TempDir(), "checking")
	slow := markedHelperCommand("write-and-sleep", marker, "x")
	e, c := fixEnv(t, "checks:\n"+checkLine("lint", slow, "")+fixPolicy("3"))
	tr := e.tr
	tr.Write("src/a.go", strings.Replace(brokenA, "BAD", "GOOD", 1))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got := make(chan error, 1)
	go func() {
		_, err := e.svc.SubmitFix(ctx, "lint-1", "fix lint")
		got <- err
	}()
	deadline := time.Now().Add(30 * time.Second)
	for {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the check did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-got:
		if err == nil {
			t.Fatal("the cancelled call returned no error")
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the call did not return")
	}
	if tr.Git("rev-parse", "HEAD") != c || remoteTip(t, tr) != c || e.rejections(c) != 0 {
		t.Fatal("committed, pushed or counted")
	}
	if locks := lockFiles(t, filepath.Join(tr.Dir, ".git")); len(locks) > 0 {
		t.Fatalf("lock files left behind: %v", locks)
	}
}

// lockFiles returns every *.lock file below dir.
func lockFiles(t *testing.T, dir string) []string {
	t.Helper()
	var locks []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasSuffix(d.Name(), ".lock") {
			locks = append(locks, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return locks
}
