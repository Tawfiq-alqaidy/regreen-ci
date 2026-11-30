package fix

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// runnerService returns a Service with only what runCommand needs.
func runnerService(timeout time.Duration) *Service {
	return &Service{o: Options{CommandTimeout: timeout}, log: slog.New(slog.DiscardHandler)}
}

func TestRunCommandSuccess(t *testing.T) {
	t.Setenv(helperEnv, "1")
	res, err := runnerService(time.Minute).runCommand(context.Background(), t.TempDir(), helperCommand("ok"))
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 0 || res.TimedOut || res.Truncated {
		t.Fatalf("result %+v", res)
	}
	if res.Output != "helper ok" {
		t.Fatalf("output %q", res.Output)
	}
}

func TestRunCommandNonZeroExitIsAResult(t *testing.T) {
	t.Setenv(helperEnv, "1")
	res, err := runnerService(time.Minute).runCommand(context.Background(), t.TempDir(), helperCommand("fail"))
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 1 {
		t.Fatalf("exit code %d", res.ExitCode)
	}
	// stdout and stderr share one buffer.
	if !strings.Contains(res.Output, "helper stdout line") || !strings.Contains(res.Output, "helper stderr line") {
		t.Fatalf("output %q", res.Output)
	}
}

func TestRunCommandRunsInDir(t *testing.T) {
	t.Setenv(helperEnv, "1")
	dir := t.TempDir()
	res, err := runnerService(time.Minute).runCommand(context.Background(), dir, helperCommand("cwd"))
	if err != nil {
		t.Fatal(err)
	}
	want, _ := filepath.EvalSymlinks(dir)
	got, _ := filepath.EvalSymlinks(res.Output)
	if got != want {
		t.Fatalf("cwd %q, want %q", res.Output, dir)
	}
}

func TestRunCommandStartFailureIsAnError(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	if _, err := runnerService(time.Minute).runCommand(context.Background(), missing, "true"); err == nil {
		t.Fatal("want an error for a missing directory")
	}
}

func TestRunCommandEnvironment(t *testing.T) {
	t.Setenv(helperEnv, "1")
	t.Setenv("GH_TOKEN", "secret-gh")
	t.Setenv("GITHUB_TOKEN", "secret-github")
	t.Setenv("GH_ENTERPRISE_TOKEN", "secret-gh-enterprise")
	t.Setenv("GITHUB_ENTERPRISE_TOKEN", "secret-github-enterprise")
	t.Setenv("REGREEN", "0")
	res, err := runnerService(time.Minute).runCommand(context.Background(), t.TempDir(), helperCommand("print-env"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(res.Output, "\n")
	var regreen []string
	for _, l := range lines {
		key, _, _ := strings.Cut(l, "=")
		switch strings.ToUpper(key) {
		case "GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN":
			t.Fatalf("token variable reached the command: %q", key)
		case "REGREEN":
			regreen = append(regreen, l)
		}
	}
	if strings.Contains(res.Output, "secret-") {
		t.Fatal("token value reached the command")
	}
	if len(regreen) != 1 || regreen[0] != "REGREEN=1" {
		t.Fatalf("REGREEN entries %q", regreen)
	}
}

func TestRunCommandStdinIsEmpty(t *testing.T) {
	t.Setenv(helperEnv, "1")
	res, err := runnerService(time.Minute).runCommand(context.Background(), t.TempDir(), helperCommand("read-stdin"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Output != "stdin bytes: 0" {
		t.Fatalf("output %q", res.Output)
	}
}

func TestRunCommandKeepsTheTail(t *testing.T) {
	t.Setenv(helperEnv, "1")
	res, err := runnerService(time.Minute).runCommand(context.Background(), t.TempDir(), helperCommand("flood"))
	if err != nil {
		t.Fatal(err)
	}
	if !res.Truncated {
		t.Fatal("want Truncated")
	}
	if !strings.HasSuffix(res.Output, "last line") {
		t.Fatalf("output does not end with the last line: %q", res.Output[max(0, len(res.Output)-80):])
	}
	if len(res.Output) > 20000 {
		t.Fatalf("output is %d bytes, not trimmed", len(res.Output))
	}
}

func TestTailBuffer(t *testing.T) {
	b := &tailBuffer{limit: 8}
	for _, s := range []string{"abc", "defgh", "ijklmnopqrstu", "vw"} {
		if n, err := b.Write([]byte(s)); err != nil || n != len(s) {
			t.Fatalf("Write(%q) = %d, %v", s, n, err)
		}
	}
	if got := string(b.Bytes()); got != "pqrstuvw" {
		t.Fatalf("tail %q", got)
	}
	if !b.dropped {
		t.Fatal("want dropped")
	}
	small := &tailBuffer{limit: 8}
	_, _ = small.Write([]byte("12345678"))
	if string(small.Bytes()) != "12345678" || small.dropped {
		t.Fatalf("exact fit: %q dropped=%v", small.Bytes(), small.dropped)
	}
}

func TestRunCommandTimeoutKillsTheProcessTree(t *testing.T) {
	t.Setenv(helperEnv, "1")
	marker := filepath.Join(t.TempDir(), "grandchild-was-here")
	start := time.Now()
	res, err := runnerService(300*time.Millisecond).runCommand(context.Background(), t.TempDir(),
		helperCommand("spawn-child-and-sleep", marker))
	if err != nil {
		t.Fatal(err)
	}
	if !res.TimedOut {
		t.Fatalf("want TimedOut, got %+v", res)
	}
	if took := time.Since(start); took > 4*time.Second {
		t.Fatalf("runCommand took %v after the timeout", took)
	}
	// The grandchild writes the marker 1.5 s after it starts; wait past that.
	time.Sleep(2 * time.Second)
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("grandchild survived the timeout (stat: %v)", err)
	}
}

func TestRunCommandContextCancelIsAnError(t *testing.T) {
	t.Setenv(helperEnv, "1")
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	_, err := runnerService(time.Minute).runCommand(ctx, t.TempDir(), helperCommand("sleep"))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

// TestRunCommandWritesNothingToOurStdout swaps the process's stdout and
// stderr for pipes while commands run: a command whose output was inherited
// instead of captured would show up there.
func TestRunCommandWritesNothingToOurStdout(t *testing.T) {
	t.Setenv(helperEnv, "1")
	oldOut, oldErr := os.Stdout, os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout, os.Stderr = w, w
	s := runnerService(time.Minute)
	for _, mode := range []string{"ok", "fail", "print-env"} {
		if _, err := s.runCommand(context.Background(), t.TempDir(), helperCommand(mode)); err != nil {
			os.Stdout, os.Stderr = oldOut, oldErr
			t.Fatal(err)
		}
	}
	os.Stdout, os.Stderr = oldOut, oldErr
	_ = w.Close()
	leaked, _ := io.ReadAll(r)
	_ = r.Close()
	if len(leaked) != 0 {
		t.Fatalf("commands wrote to the process's own stdout/stderr: %q", leaked)
	}
}

// A process the command leaves behind after a normal exit is killed too.
// Windows cannot do this with taskkill once the shell has exited (it finds
// the tree by parent pid), so the test runs on Unix only.
func TestRunCommandKillsWhatANormalExitLeavesBehind(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("taskkill cannot find the children of an exited process")
	}
	t.Setenv(helperEnv, "1")
	marker := filepath.Join(t.TempDir(), "left-behind")
	res, err := runnerService(time.Minute).runCommand(context.Background(), t.TempDir(),
		helperCommand("spawn-child-and-exit", marker))
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 0 || res.TimedOut {
		t.Fatalf("result %+v", res)
	}
	time.Sleep(2 * time.Second)
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("background child survived (stat: %v)", err)
	}
}
