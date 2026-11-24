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

// TestMain runs the helper modes and, for tests, points git at an empty
// global and system configuration so no test reads the developer's settings.
func TestMain(m *testing.M) {
	if len(os.Args) > 2 && os.Args[1] == helperArg {
		os.Exit(runHelper(os.Args[2], os.Args[3:]))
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

// newService builds a real fix.Service over a temp repository whose
// "feature" branch holds a failing commit. It returns the service and commit.
func newService(t *testing.T) (*fix.Service, string) {
	t.Helper()
	root := t.TempDir()
	remotes := filepath.Join(root, "remotes")
	origin := filepath.Join(remotes, "owner", "repo.git")
	work := filepath.Join(root, "work")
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
	commit := git(t, work, "rev-parse", "HEAD")

	ctx := context.Background()
	repo, err := vcs.Open(ctx, work)
	if err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(t.TempDir(), "state")
	store, err := state.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := fix.New(fix.Options{
		Repo:         repo,
		Provider:     func(context.Context) (ci.Provider, error) { return provider{commit: commit}, nil },
		State:        store,
		WorktreeRoot: filepath.Join(stateDir, "worktrees"),
		Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		WaitBudget:   300 * time.Millisecond, PollInterval: 10 * time.Millisecond,
		CommandTimeout: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	return svc, commit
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

// Everything the server writes to its stdout is a JSON-RPC message, even
// while the check commands it runs print to stdout and stderr.
func TestStdoutCarriesOnlyProtocolMessages(t *testing.T) {
	svc, commit := newService(t)
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	var seen syncBuffer
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, svc, "test", inR, outW, slog.New(slog.NewTextHandler(io.Discard, nil)))
		_ = outW.Close()
	}()

	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).
		Connect(ctx, &mcp.IOTransport{Reader: io.NopCloser(io.TeeReader(outR, &seen)), Writer: inW}, nil)
	if err != nil {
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
			t.Fatalf("%s: err=%v result=%+v", c.tool, err, res)
		}
		if c.tool == "submit_fix" {
			b, _ := json.Marshal(res.StructuredContent)
			if !strings.Contains(string(b), `"pushed"`) {
				t.Fatalf("submit_fix did not push: %s", b)
			}
		}
	}
	_ = cs.Close()
	if err := <-done; err != nil {
		t.Logf("server ended with: %v", err) // the client closing ends it; not what is tested
	}

	sc := bufio.NewScanner(strings.NewReader(seen.String()))
	sc.Buffer(nil, 1<<24)
	lines := 0
	for sc.Scan() {
		lines++
		var msg struct {
			JSONRPC string `json:"jsonrpc"`
		}
		if err := json.Unmarshal(sc.Bytes(), &msg); err != nil || msg.JSONRPC != "2.0" {
			t.Fatalf("line %d is not a JSON-RPC message: %q", lines, sc.Text())
		}
	}
	if lines < 5 {
		t.Fatalf("only %d lines seen; the test did not exercise the server", lines)
	}
}
