package mcpserver

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Tawfiq-alqaidy/regreen-ci/internal/ci"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/fix"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/state"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/vcs"
)

// helperArg, as the first argument, makes the test binary act as a check
// command instead of running tests, so no test needs sh or Unix tools.
const helperArg = "regreen-test-helper"

// serverEnv, when set, makes the test binary run as an MCP server process on
// its real stdin and stdout (see serveMain); the other serve* variables tell
// it which repository, commit and state directory to use.
const (
	serverEnv = "REGREEN_TEST_SERVER"
	commitEnv = "REGREEN_TEST_COMMIT"
	stateEnv  = "REGREEN_TEST_STATE"
)

// TestMain runs the helper modes and, for tests, points git at an empty
// global and system configuration so no test reads the developer's settings.
func TestMain(m *testing.M) {
	if len(os.Args) > 2 && os.Args[1] == helperArg {
		os.Exit(runHelper(os.Args[2], os.Args[3:]))
	}
	if os.Getenv(serverEnv) != "" {
		os.Exit(serveMain())
	}
	dir, err := os.MkdirTemp("", "mcpserver-gitconfig")
	if err != nil {
		panic(err)
	}
	empty := filepath.Join(dir, "empty")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		panic(err)
	}
	_ = os.Setenv("GIT_CONFIG_GLOBAL", empty)
	_ = os.Setenv("GIT_CONFIG_SYSTEM", empty)
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// runHelper is the body of a check command. Both modes are noisy on stdout
// and stderr on purpose: that noise must never reach the server's stdout.
func runHelper(mode string, args []string) int {
	fmt.Println("noise on stdout")
	fmt.Fprintln(os.Stderr, "noise on stderr")
	data, err := os.ReadFile(args[0]) //nolint:gosec // G703: test helper reads the file the test named
	if err != nil {
		fmt.Println(err)
		return 1
	}
	switch mode {
	case "check": // fails while the file holds BAD
		if strings.Contains(string(data), "BAD") {
			fmt.Printf("%s:3:1: still BAD\n", args[0])
			return 1
		}
	case "fix": // turns BAD into GOOD
		if err := os.WriteFile(args[0], bytes.ReplaceAll(data, []byte("BAD"), []byte("GOOD")), 0o600); err != nil { //nolint:gosec // G703: test helper
			fmt.Println(err)
			return 1
		}
	}
	return 0
}

func helperCommand(mode, file string) string {
	return `"` + os.Args[0] + `" ` + helperArg + " " + mode + ` "` + file + `"`
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	full := append([]string{
		"-c", "user.name=test", "-c", "user.email=test@example.invalid",
		"-c", "init.defaultBranch=main", "-c", "commit.gpgsign=false",
	}, args...)
	cmd := exec.Command("git", full...) //nolint:gosec // G204: test helper running git with test-chosen arguments
	cmd.Dir = dir
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, dir, rel, content string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// provider is a ci.Provider whose one commit failed one step.
type provider struct{ commit string }

func (provider) Name() string { return "fake" }

func (p provider) CommitStatus(_ context.Context, _ ci.Repo, commit string) (ci.CommitStatus, error) {
	return ci.CommitStatus{Status: ci.StatusFailure, Commit: commit, Failed: []ci.FailedStep{step()}}, nil
}

func (p provider) FailureLog(_ context.Context, _ ci.Repo, _ string) (ci.StepLog, error) {
	return ci.StepLog{Step: step(), Commit: p.commit, Log: "src/a.go:3: still BAD\n"}, nil
}

func step() ci.FailedStep {
	return ci.FailedStep{ID: "lint-1", Workflow: "CI", Job: "lint", Step: "Run lint", StepNumber: 3}
}

// newRepo creates a temp repository whose "feature" branch holds a failing
// commit, pushed to a local bare origin. It returns the working tree and the
// commit.
func newRepo(t *testing.T) (work, commit string) {
	t.Helper()
	root := t.TempDir()
	remotes := filepath.Join(root, "remotes")
	origin := filepath.Join(remotes, "owner", "repo.git")
	work = filepath.Join(root, "work")
	for _, d := range []string{origin, work} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	git(t, origin, "init", "--bare", "-q")
	git(t, origin, "symbolic-ref", "HEAD", "refs/heads/main")
	git(t, work, "init", "-q")
	// git runs core.sshCommand through its shell as
	// <command> <host> "git-upload-pack 'owner/repo.git'"; this one serves
	// the request from the local bare repository.
	sshCmd := `sh -c 'cd "$0" && eval "git ${2#git-}"' "` + filepath.ToSlash(remotes) + `"`
	for _, kv := range [][2]string{
		{"core.sshCommand", sshCmd}, {"ssh.variant", "simple"},
		{"user.name", "test"}, {"user.email", "test@example.invalid"}, {"commit.gpgsign", "false"},
	} {
		git(t, work, "config", kv[0], kv[1])
	}
	git(t, work, "remote", "add", "origin", "git@example.invalid:owner/repo.git")
	cfg := "checks:\n  - name: lint\n    run: '" + helperCommand("check", "src/a.go") + "'\n    fix: '" + helperCommand("fix", "src/a.go") + "'\n" +
		"policy:\n  protected_files: [\"secrets/**\"]\n  forbidden_patterns: [\"nolint\"]\n  max_changed_lines: 120\n  max_deleted_lines: 30\n  max_attempts: 3\n"
	write(t, work, "regreen.yml", cfg)
	write(t, work, "src/a.go", "package src\n")
	git(t, work, "add", "-A")
	git(t, work, "commit", "-q", "-m", "initial")
	git(t, work, "push", "-q", "-u", "origin", "main")
	git(t, work, "checkout", "-q", "-b", "feature")
	write(t, work, "src/a.go", "package src\n\nvar x = BAD\n")
	git(t, work, "add", "-A")
	git(t, work, "commit", "-q", "-m", "feat: break the build")
	git(t, work, "push", "-q", "-u", "origin", "feature")
	commit = git(t, work, "rev-parse", "HEAD")

	return work, commit
}

// newServiceAt builds a real fix.Service over work with a fake provider that
// reports commit as failed. Its logger writes to log.
func newServiceAt(work, commit, stateDir string, log io.Writer) (*fix.Service, error) {
	ctx := context.Background()
	repo, err := vcs.Open(ctx, work)
	if err != nil {
		return nil, err
	}
	store, err := state.Open(stateDir)
	if err != nil {
		return nil, err
	}
	return fix.New(fix.Options{
		Repo:         repo,
		Provider:     func(context.Context) (ci.Provider, error) { return provider{commit: commit}, nil },
		State:        store,
		WorktreeRoot: filepath.Join(stateDir, "worktrees"),
		Logger:       slog.New(slog.NewTextHandler(log, nil)),
		WaitBudget:   300 * time.Millisecond, PollInterval: 10 * time.Millisecond,
		CommandTimeout: time.Minute,
	})
}

// newService is newServiceAt over a fresh repository, logging nowhere.
func newService(t *testing.T) (*fix.Service, string) {
	t.Helper()
	work, commit := newRepo(t)
	svc, err := newServiceAt(work, commit, filepath.Join(t.TempDir(), "state"), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	return svc, commit
}

// serveMain is the body of the server process: mcpserver.Run on the real
// stdin and stdout, exactly as "regreen mcp" does it. The check commands it
// runs are children of this process, so any stdout they could inherit is the
// real one the parent test captures.
func serveMain() int {
	svc, err := newServiceAt(os.Getenv(serverEnv), os.Getenv(commitEnv), os.Getenv(stateEnv), os.Stderr)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := Run(context.Background(), svc, "test", os.Stdin, os.Stdout, logger); err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	return 0
}

// syncBuffer is a bytes.Buffer safe for concurrent use.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// Everything a real server process writes to its stdout is a JSON-RPC
// message, even while the check commands it runs print to stdout and stderr.
// The server runs in a child process (this test binary) on its real stdin and
// stdout, so a stray print or a child process that inherited stdout would
// show up in what the parent captures.
func TestStdoutCarriesOnlyProtocolMessages(t *testing.T) {
	work, commit := newRepo(t)
	cmd := exec.Command(os.Args[0]) //nolint:gosec // G204: re-executes this test binary
	cmd.Env = append(os.Environ(), serverEnv+"="+work, commitEnv+"="+commit, stateEnv+"="+filepath.Join(t.TempDir(), "state"))
	var stderr syncBuffer
	cmd.Stderr = &stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var seen syncBuffer
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).
		Connect(ctx, &mcp.IOTransport{Reader: io.NopCloser(io.TeeReader(out, &seen)), Writer: in}, nil)
	if err != nil {
		t.Fatalf("connect: %v\n%s", err, stderr.String())
	}
	if _, err := cs.ListTools(ctx, nil); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		tool string
		args map[string]any
	}{
		{"wait_for_ci", map[string]any{"commit": commit}},
		{"get_failure", map[string]any{"failure_id": "lint-1"}},
		{"apply_autofix", map[string]any{"failure_id": "lint-1"}},
		{"submit_fix", map[string]any{"failure_id": "lint-1", "summary": "apply the fix"}},
	} {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: c.tool, Arguments: c.args})
		if err != nil || res.IsError {
			t.Fatalf("%s: err=%v result=%+v\n%s", c.tool, err, res, stderr.String())
		}
		if c.tool == "submit_fix" {
			b, _ := json.Marshal(res.StructuredContent)
			if !strings.Contains(string(b), `"pushed"`) {
				t.Fatalf("submit_fix did not push: %s", b)
			}
		}
	}
	_ = cs.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("server process: %v\n%s", err, stderr.String())
	}

	lines := 0
	sc := bufio.NewScanner(strings.NewReader(seen.String()))
	sc.Buffer(nil, 1<<24)
	for sc.Scan() {
		lines++
		var msg struct {
			JSONRPC string `json:"jsonrpc"`
		}
		if err := json.Unmarshal(sc.Bytes(), &msg); err != nil || msg.JSONRPC != "2.0" {
			t.Fatalf("line %d is not a JSON-RPC message: %q", lines, sc.Text())
		}
	}
	if lines < 6 {
		t.Fatalf("only %d lines seen; the test did not exercise the server", lines)
	}
}

// The workflow's progress messages reach the client as MCP progress
// notifications when it sends a progress token, through a real fix.Service.
func TestProgressNotifications(t *testing.T) {
	svc, commit := newService(t)
	var mu sync.Mutex
	var msgs []string
	var last float64
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	st, ct := mcp.NewInMemoryTransports()
	ss, err := New(svc, "test", nil).Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ss.Close() }()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, &mcp.ClientOptions{
		ProgressNotificationHandler: func(_ context.Context, r *mcp.ProgressNotificationClientRequest) {
			mu.Lock()
			defer mu.Unlock()
			msgs = append(msgs, r.Params.Message)
			if r.Params.Progress <= last {
				t.Errorf("progress %v did not increase after %v", r.Params.Progress, last)
			}
			last = r.Params.Progress
		},
	}).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cs.Close() }()
	if _, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "wait_for_ci", Arguments: map[string]any{"commit": commit}}); err != nil {
		t.Fatal(err)
	}
	params := &mcp.CallToolParams{Name: "apply_autofix", Arguments: map[string]any{"failure_id": "lint-1"}}
	params.SetProgressToken("tok")
	if res, err := cs.CallTool(ctx, params); err != nil || res.IsError {
		t.Fatalf("apply_autofix: %v %+v", err, res)
	}
	// Notifications are delivered before the result; give the handler a moment anyway.
	time.Sleep(100 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if len(msgs) < 2 || !strings.Contains(msgs[0], "fix command") {
		t.Errorf("progress messages = %q", msgs)
	}
}
