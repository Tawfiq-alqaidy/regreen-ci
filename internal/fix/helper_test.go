package fix

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Tawfiq-alqaidy/regreen-ci/internal/ci"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/state"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/vcs"
)

// helperEnv marks a run of the test binary as a helper process instead of a
// test run.
const helperEnv = "REGREEN_TEST_HELPER"

// helperArg, as the first argument, also marks a helper process. Commands
// built with markedHelperCommand need no environment variable, so the tests
// that use them can run in parallel (t.Setenv rules that out).
const helperArg = "regreen-test-helper"

// TestMain runs the test binary as a helper command when helperEnv is set,
// and otherwise points git at an empty global and system configuration so no
// test reads the developer's own git settings.
func TestMain(m *testing.M) {
	if len(os.Args) > 2 && os.Args[1] == helperArg {
		os.Exit(runHelper(os.Args[2], os.Args[3:]))
	}
	if os.Getenv(helperEnv) == "1" && len(os.Args) > 1 {
		os.Exit(runHelper(os.Args[1], os.Args[2:]))
	}
	dir, err := os.MkdirTemp("", "fix-gitconfig")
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

// runHelper is the body of a helper process. Tests build commands that run
// the test binary with one of these modes, so no test depends on sh, cmd.exe
// built-ins or Unix tools.
func runHelper(mode string, args []string) int {
	switch mode {
	case "ok":
		fmt.Println("helper ok")
		return 0
	case "fail":
		fmt.Println("helper stdout line")
		fmt.Fprintln(os.Stderr, "helper stderr line")
		return 1
	case "sleep":
		time.Sleep(time.Minute)
		return 0
	case "print-env":
		for _, kv := range os.Environ() {
			fmt.Println(kv)
		}
		return 0
	case "cwd":
		wd, _ := os.Getwd()
		fmt.Println(wd)
		return 0
	case "read-stdin":
		b := make([]byte, 64)
		n, _ := os.Stdin.Read(b)
		fmt.Printf("stdin bytes: %d\n", n)
		return 0
	case "flood":
		line := strings.Repeat("x", 1023) + "\n"
		for range 2048 { // 2 MiB
			_, _ = os.Stdout.WriteString(line)
		}
		fmt.Println("last line")
		return 0
	case "spawn-child-and-sleep":
		// args[0] is the marker file the child writes after a delay.
		child := exec.Command(os.Args[0], "write-file-later", args[0]) //nolint:gosec // G204: test helper
		child.Env = os.Environ()
		if err := child.Start(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		time.Sleep(time.Minute)
		return 0
	case "spawn-child-and-exit":
		// The child's stdio is the null device, so the command's pipes close
		// when this process exits.
		child := exec.Command(os.Args[0], "write-file-later", args[0]) //nolint:gosec // G204: test helper
		child.Env = os.Environ()
		if err := child.Start(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		return 0
	case "fail-if-contains":
		// args: file, words... Fails, naming the file, while it holds a word.
		data, err := os.ReadFile(args[0]) //nolint:gosec // G703: test helper reads the file the test named
		if err != nil {
			fmt.Println(err)
			return 1
		}
		failed := false
		for _, w := range args[1:] {
			if strings.Contains(string(data), w) {
				fmt.Printf("%s:1:1: contains %s\n", args[0], w)
				failed = true
			}
		}
		if failed {
			return 1
		}
		return 0
	case "replace":
		// args: file, old, new. Rewrites every old to new.
		data, err := os.ReadFile(args[0]) //nolint:gosec // G703: test helper reads the file the test named
		if err != nil {
			fmt.Println(err)
			return 1
		}
		if err := os.WriteFile(args[0], []byte(strings.ReplaceAll(string(data), args[1], args[2])), 0o600); err != nil { //nolint:gosec // G703: test helper
			fmt.Println(err)
			return 1
		}
		return 0
	case "write":
		// args: file, content. Writes the file, creating its directory.
		_ = os.MkdirAll(filepath.Dir(args[0]), 0o750)                         //nolint:gosec // G703: test helper
		if err := os.WriteFile(args[0], []byte(args[1]), 0o600); err != nil { //nolint:gosec // G703: test helper
			fmt.Println(err)
			return 1
		}
		return 0
	case "write-many":
		// args: file, content, file, content, ... Writes each file, creating
		// its directory. Plays a command and a developer writing at once.
		for i := 0; i+1 < len(args); i += 2 {
			_ = os.MkdirAll(filepath.Dir(args[i]), 0o750)                           //nolint:gosec // G703: test helper
			if err := os.WriteFile(args[i], []byte(args[i+1]), 0o600); err != nil { //nolint:gosec // G703: test helper
				fmt.Println(err)
				return 1
			}
		}
		return 0
	case "write-and-sleep":
		// args: file, content. Writes the file, then hangs.
		_ = os.WriteFile(args[0], []byte(args[1]), 0o600) //nolint:gosec // G703: test helper
		time.Sleep(time.Minute)
		return 0
	case "write-big":
		// args: file. Writes 9 MiB of short lines, more than vcs.MaxDiffBytes.
		line := strings.Repeat("y", 63) + "\n"
		if err := os.WriteFile(args[0], []byte(strings.Repeat(line, 9<<20/64)), 0o600); err != nil { //nolint:gosec // G703: test helper
			fmt.Println(err)
			return 1
		}
		return 0
	case "commit-empty":
		// Moves HEAD of the working tree it runs in.
		cmd := exec.Command("git", "-c", "user.name=check", "-c", "user.email=check@example.invalid", //nolint:gosec // G204: test helper
			"-c", "commit.gpgsign=false", "commit", "-q", "--allow-empty", "--no-verify", "-m", "a check committed")
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			return 1
		}
		return 0
	case "flag-once":
		// args: marker, update-index flag, file, content[, "sleep"]. The
		// first run (no marker yet) creates the marker, marks file in the
		// index of the working tree it runs in, writes content (upper case)
		// to it, and
		// hangs when asked to; later runs do nothing. This plays a developer
		// marking a local override once, while a command runs.
		if _, err := os.Stat(args[0]); err == nil { //nolint:gosec // G703: test helper checks the marker the test named
			return 0
		}
		if err := os.WriteFile(args[0], nil, 0o600); err != nil { //nolint:gosec // G703: test helper writes the marker the test named
			fmt.Println(err)
			return 1
		}
		cmd := exec.Command("git", "update-index", args[1], "--", args[2]) //nolint:gosec // G204: test helper
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			return 1
		}
		// Upper case, so the content differs from the command line (which
		// sits in the committed regreen.yml).
		if err := os.WriteFile(args[2], []byte(strings.ToUpper(args[3])), 0o600); err != nil { //nolint:gosec // G703: test helper writes the file the test named
			fmt.Println(err)
			return 1
		}
		if len(args) > 4 && args[4] == "sleep" {
			time.Sleep(time.Minute)
		}
		return 0
	case "write-file-later":
		time.Sleep(1500 * time.Millisecond)
		_ = os.WriteFile(args[0], []byte("too late"), 0o600) //nolint:gosec // G703: test helper writes the marker the test named
		return 0
	default:
		fmt.Fprintf(os.Stderr, "unknown helper mode %q\n", mode)
		return 2
	}
}

// helperCommand returns a shell command line that runs the test binary in
// mode, quoted so that it works under both sh -c and cmd /S /C. The caller
// must set helperEnv=1 with t.Setenv.
func helperCommand(mode string, args ...string) string {
	parts := []string{`"` + os.Args[0] + `"`, mode}
	for _, a := range args {
		parts = append(parts, `"`+a+`"`)
	}
	return strings.Join(parts, " ")
}

// markedHelperCommand is helperCommand with helperArg first, so it runs the
// helper without helperEnv.
func markedHelperCommand(mode string, args ...string) string {
	return helperCommand(helperArg, append([]string{mode}, args...)...)
}

// testRemoteURL is the remote every test repository uses: an scp-like
// address ci.ParseRemote accepts, which the repository's core.sshCommand
// maps to a bare repository under the test's temp directory.
const (
	testRemoteURL = "git@example.invalid:owner/repo.git"
	testRepoKey   = "example.invalid/owner/repo"
)

// defaultConfig is the regreen.yml committed on main unless a test says
// otherwise.
const defaultConfig = `checks:
  - name: lint
    run: golangci-lint run
  - name: test
    run: go test ./...
policy:
  protected_files: ["secrets/**"]
  forbidden_patterns: ["nolint"]
  max_changed_lines: 120
  max_deleted_lines: 30
  max_attempts: 3
`

// testRepo is a working tree whose origin is a local bare repository
// reached through a stand-in for ssh.
type testRepo struct {
	t      *testing.T
	Dir    string // working tree
	Origin string // bare repository
}

// runGit runs git in dir with a fixed identity and returns trimmed stdout.
func runGit(t *testing.T, dir string, args ...string) string {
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

// newTestRepo creates the bare origin and a working tree with one commit on
// main (README.md, src/a.go, src/b.go and regreen.yml with config, if not
// empty), pushed with main as upstream and as the remote's default branch.
func newTestRepo(t *testing.T, config string) *testRepo {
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
	runGit(t, origin, "init", "--bare", "-q")
	runGit(t, origin, "symbolic-ref", "HEAD", "refs/heads/main")
	runGit(t, work, "init", "-q")
	// git runs core.sshCommand through its shell (sh, also in Git for
	// Windows) as: <command> <host> "git-upload-pack 'owner/repo.git'".
	// This one serves the request from the local bare repository instead.
	sshCmd := `sh -c 'cd "$0" && eval "git ${2#git-}"' "` + filepath.ToSlash(remotes) + `"`
	for _, kv := range [][2]string{
		{"core.sshCommand", sshCmd},
		{"ssh.variant", "simple"},
		{"user.name", "test"},
		{"user.email", "test@example.invalid"},
		{"commit.gpgsign", "false"},
	} {
		runGit(t, work, "config", kv[0], kv[1])
	}
	runGit(t, work, "remote", "add", "origin", testRemoteURL)
	tr := &testRepo{t: t, Dir: work, Origin: origin}
	tr.Write("README.md", "hello\n")
	tr.Write("src/a.go", "package src\n")
	tr.Write("src/b.go", "package src\n")
	if config != "" {
		tr.Write("regreen.yml", config)
	}
	tr.Commit("initial")
	tr.Git("push", "-q", "-u", "origin", "main")
	return tr
}

// Git runs git in the working tree.
func (tr *testRepo) Git(args ...string) string {
	tr.t.Helper()
	return runGit(tr.t, tr.Dir, args...)
}

// Write writes a file relative to the working tree.
func (tr *testRepo) Write(rel, content string) {
	tr.t.Helper()
	p := filepath.Join(tr.Dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		tr.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		tr.t.Fatal(err)
	}
}

// Commit stages everything and commits with msg; it returns the new hash.
func (tr *testRepo) Commit(msg string) string {
	tr.t.Helper()
	tr.Git("add", "-A")
	tr.Git("commit", "-q", "--allow-empty", "-m", msg)
	return tr.Git("rev-parse", "HEAD")
}

// FailingCommit creates branch from the current HEAD, commits a change to
// src/a.go on it and pushes it with upstream set; it returns the commit.
func (tr *testRepo) FailingCommit(branch string) string {
	tr.t.Helper()
	tr.Git("checkout", "-q", "-b", branch)
	tr.Write("src/a.go", "package src\n\nfunc A() {}\n")
	c := tr.Commit("feat: break the build")
	tr.Git("push", "-q", "-u", "origin", branch)
	return c
}

// fixCommit commits an empty commit carrying a Regreen-Fix trailer in dir.
func fixCommit(t *testing.T, dir, failureID string) string {
	t.Helper()
	runGit(t, dir, "commit", "-q", "--allow-empty", "-m", "fix(regreen): test\n\nRegreen-Fix: "+failureID+"\nRegreen-Attempt: 1")
	return runGit(t, dir, "rev-parse", "HEAD")
}

// statusReply is one scripted answer of fakeProvider.CommitStatus.
type statusReply struct {
	status ci.CommitStatus
	err    error
}

// replyStatus answers with st for commit; failed steps make it a failure.
func replyStatus(st ci.Status, commit string, failed ...ci.FailedStep) statusReply {
	return statusReply{status: ci.CommitStatus{Status: st, Commit: commit, Failed: failed}}
}

// replyErr answers with an error.
func replyErr(err error) statusReply { return statusReply{err: err} }

// failedStep is a failed step of the "CI" workflow.
func failedStep(id, job, step string) ci.FailedStep {
	return ci.FailedStep{ID: id, Workflow: "CI", Job: job, Step: step, StepNumber: 3, URL: "https://example.invalid/run/" + id}
}

// fakeProvider is a scriptable ci.Provider. CommitStatus replies come from a
// per-commit script whose last entry repeats; FailureLog answers from a map
// of failure ID to step log or error. It counts calls and records the
// highest number of concurrent CommitStatus calls.
type fakeProvider struct {
	mu          sync.Mutex
	scripts     map[string][]statusReply
	logs        map[string]ci.StepLog
	logErrs     map[string]error
	statusCalls map[string]int
	logCalls    map[string]int
	repos       []ci.Repo
	inFlight    int
	maxInFlight int
	// statusDelay, if set, makes each CommitStatus call take that long (or
	// until its context ends).
	statusDelay time.Duration
}

func newFakeProvider() *fakeProvider {
	return &fakeProvider{
		scripts:     map[string][]statusReply{},
		logs:        map[string]ci.StepLog{},
		logErrs:     map[string]error{},
		statusCalls: map[string]int{},
		logCalls:    map[string]int{},
	}
}

func (p *fakeProvider) Name() string { return "fake" }

// script sets the replies for commit.
func (p *fakeProvider) script(commit string, replies ...statusReply) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.scripts[commit] = replies
}

// setLog makes FailureLog(id) return sl.
func (p *fakeProvider) setLog(id string, sl ci.StepLog) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.logs[id] = sl
}

// setLogErr makes FailureLog(id) fail with err.
func (p *fakeProvider) setLogErr(id string, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.logErrs[id] = err
}

// fail scripts commit as failed with the given steps and registers a log
// for each (log text logs[i], or "" when missing).
func (p *fakeProvider) fail(commit string, steps []ci.FailedStep, logs ...string) {
	p.script(commit, replyStatus(ci.StatusFailure, commit, steps...))
	for i, s := range steps {
		text := ""
		if i < len(logs) {
			text = logs[i]
		}
		p.setLog(s.ID, ci.StepLog{Step: s, Commit: commit, Log: text})
	}
}

func (p *fakeProvider) StatusCalls(commit string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.statusCalls[commit]
}

func (p *fakeProvider) LogCalls(id string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.logCalls[id]
}

func (p *fakeProvider) MaxInFlight() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.maxInFlight
}

func (p *fakeProvider) CommitStatus(ctx context.Context, repo ci.Repo, commit string) (ci.CommitStatus, error) {
	p.mu.Lock()
	p.statusCalls[commit]++
	p.repos = append(p.repos, repo)
	p.inFlight++
	p.maxInFlight = max(p.maxInFlight, p.inFlight)
	replies := p.scripts[commit]
	var r statusReply
	if len(replies) == 0 {
		r = replyErr(fmt.Errorf("fake: no status scripted for %s", commit))
	} else {
		r = replies[0]
		if len(replies) > 1 {
			p.scripts[commit] = replies[1:]
		}
	}
	delay := p.statusDelay
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.inFlight--
		p.mu.Unlock()
	}()
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return ci.CommitStatus{}, ctx.Err()
		}
	}
	if err := ctx.Err(); err != nil {
		return ci.CommitStatus{}, err
	}
	return r.status, r.err
}

func (p *fakeProvider) FailureLog(ctx context.Context, repo ci.Repo, id string) (ci.StepLog, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.logCalls[id]++
	p.repos = append(p.repos, repo)
	if err := p.logErrs[id]; err != nil {
		return ci.StepLog{}, err
	}
	sl, ok := p.logs[id]
	if !ok {
		return ci.StepLog{}, fmt.Errorf("fake: %q does not name a failed step", id)
	}
	return sl, ctx.Err()
}

// syncBuffer is a bytes.Buffer safe for the logger's concurrent writes.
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

// testEnv is a Service over a test repository and a fake provider.
type testEnv struct {
	t             *testing.T
	tr            *testRepo
	prov          *fakeProvider
	svc           *Service
	store         *state.Store
	stateDir      string
	logs          *syncBuffer
	providerCalls int
}

// newTestEnv builds a Service for tr with short timings. Options can be
// adjusted with mod before New runs.
func newTestEnv(t *testing.T, tr *testRepo, mod ...func(*Options)) *testEnv {
	t.Helper()
	ctx := context.Background()
	repo, err := vcs.Open(ctx, tr.Dir)
	if err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(t.TempDir(), "state")
	store, err := state.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	e := &testEnv{t: t, tr: tr, prov: newFakeProvider(), store: store, stateDir: stateDir, logs: &syncBuffer{}}
	o := Options{
		Repo: repo,
		Provider: func(context.Context) (ci.Provider, error) {
			e.providerCalls++
			return e.prov, nil
		},
		State:          store,
		WorktreeRoot:   filepath.Join(stateDir, "worktrees"),
		Logger:         slog.New(slog.NewTextHandler(e.logs, nil)),
		WaitBudget:     300 * time.Millisecond,
		PollInterval:   10 * time.Millisecond,
		CommandTimeout: time.Minute,
	}
	for _, m := range mod {
		m(&o)
	}
	e.svc, err = New(o)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// claim returns the stored claim for commit.
func (e *testEnv) claim(commit string) state.Claim {
	e.t.Helper()
	c, ok, err := e.store.Lookup(testRepoKey, commit)
	if err != nil || !ok {
		e.t.Fatalf("no claim for %s (ok=%v, err=%v)", commit, ok, err)
	}
	return c
}

// sameDir reports whether a and b are the same directory (macOS temp
// directories are symlinks).
func sameDir(t *testing.T, a, b string) bool {
	t.Helper()
	ra, err := filepath.EvalSymlinks(a)
	if err != nil {
		t.Fatal(err)
	}
	rb, err := filepath.EvalSymlinks(b)
	if err != nil {
		t.Fatal(err)
	}
	return ra == rb
}
