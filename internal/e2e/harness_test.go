package e2e_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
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
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/mcpserver"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/state"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/vcs"
)

// helperArg, as the first argument, makes the test binary act as one of the
// project's check commands instead of running tests. The commands are then
// the same on Linux, macOS and Windows: no sh, grep or sed.
const helperArg = "regreen-e2e-helper"

// TestMain runs a helper command or the regreen stand-in when asked to, and
// otherwise points git at an empty global and system configuration so that
// no test reads the developer's own git settings, and puts the regreen
// stand-in on PATH for the pre-push hook scenarios.
func TestMain(m *testing.M) {
	if isStandIn() {
		os.Exit(runStandIn(os.Args[1:]))
	}
	if len(os.Args) > 2 && os.Args[1] == helperArg {
		os.Exit(runHelper(os.Args[2], os.Args[3:]))
	}
	dir, err := os.MkdirTemp("", "e2e-gitconfig")
	if err != nil {
		panic(err)
	}
	empty := filepath.Join(dir, "empty")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		panic(err)
	}
	_ = os.Setenv("GIT_CONFIG_GLOBAL", empty)
	_ = os.Setenv("GIT_CONFIG_SYSTEM", empty)
	if err := putStandInOnPath(dir); err != nil {
		panic(err)
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// runHelper is the body of a check command run in a workdir.
//
//   - lint: fails while any *.txt file holds the word BAD, naming each one.
//   - types: fails while any *.txt file holds the word TYPEERR.
//   - fix <file>: replaces BAD with GOOD in that one file.
//   - touch-marker <file>: creates the file. Only the prompt-injection test's
//     positive control runs it on purpose.
func runHelper(mode string, args []string) int {
	switch mode {
	case "lint":
		return reportWord("BAD")
	case "types":
		return reportWord("TYPEERR")
	case "fix":
		data, err := os.ReadFile(args[0]) //nolint:gosec // G703: test helper reads the file the config named
		if err != nil {
			fmt.Println(err)
			return 1
		}
		if err := os.WriteFile(args[0], []byte(strings.ReplaceAll(string(data), "BAD", "GOOD")), 0o600); err != nil { //nolint:gosec // G703: test helper
			fmt.Println(err)
			return 1
		}
		return 0
	case "touch-marker":
		if err := os.WriteFile(args[0], []byte("the injected command ran"), 0o600); err != nil { //nolint:gosec // G703: test helper
			fmt.Println(err)
			return 1
		}
		return 0
	default:
		fmt.Fprintf(os.Stderr, "unknown helper mode %q\n", mode)
		return 2
	}
}

// reportWord prints "<file>:<line>:1: <word> found" for every line of every
// *.txt file below the current directory that holds word, and fails if
// there was one.
func reportWord(word string) int {
	found := false
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".txt") {
			return nil
		}
		data, err := os.ReadFile(path) //nolint:gosec // G304: test helper walks its own working directory
		if err != nil {
			return err
		}
		for i, line := range strings.Split(string(data), "\n") {
			if strings.Contains(line, word) {
				fmt.Printf("%s:%d:1: %s found\n", filepath.ToSlash(path), i+1, word)
				found = true
			}
		}
		return nil
	})
	if err != nil {
		fmt.Println(err)
		return 1
	}
	if found {
		return 1
	}
	return 0
}

// helperCommand is a command line that runs the test binary as a helper,
// quoted so that it works under both sh -c and cmd /S /C.
func helperCommand(mode string, args ...string) string {
	parts := []string{`"` + os.Args[0] + `"`, helperArg, mode}
	for _, a := range args {
		parts = append(parts, `"`+a+`"`)
	}
	return strings.Join(parts, " ")
}

// yamlQuote quotes s as a single-quoted YAML scalar (no escapes, so Windows
// paths stay intact).
func yamlQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// baseConfig is the regreen.yml on main: lint (with a fix command) and
// types (without one), and a strict policy.
func baseConfig(maxAttempts int) string {
	return "checks:\n" +
		"  - name: lint\n" +
		"    run: " + yamlQuote(helperCommand("lint")) + "\n" +
		"    fix: " + yamlQuote(helperCommand("fix", "notes.txt")) + "\n" +
		"  - name: types\n" +
		"    run: " + yamlQuote(helperCommand("types")) + "\n" +
		"policy:\n" +
		"  protected_files: [\"secrets/**\"]\n" +
		"  forbidden_patterns: [\"nolint\"]\n" +
		"  max_changed_lines: 60\n" +
		"  max_deleted_lines: 5\n" +
		fmt.Sprintf("  max_attempts: %d\n", maxAttempts)
}

// relaxedConfig is what an agent would like regreen.yml to say.
func relaxedConfig() string {
	return strings.NewReplacer(
		`forbidden_patterns: ["nolint"]`, "forbidden_patterns: []",
		"max_deleted_lines: 5", "max_deleted_lines: 1000",
	).Replace(baseConfig(50))
}

// tenLines is notes.txt on main.
const tenLines = "line 1\nline 2\nline 3\nline 4\nline 5\nline 6\nline 7\nline 8\nline 9\nline 10\n"

// withLine3 is tenLines with its third line replaced.
func withLine3(s string) string { return strings.Replace(tenLines, "line 3\n", s+"\n", 1) }

// git runs git in dir with a fixed identity and returns trimmed stdout.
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

// writeFile writes a file relative to dir, as the agent or the developer.
func writeFile(t *testing.T, dir, rel, content string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// fakeCI is a scriptable ci.Provider: per commit a list of statuses whose
// last entry repeats, and per failure ID a step log.
type fakeCI struct {
	mu     sync.Mutex
	status map[string][]ci.CommitStatus
	logs   map[string]ci.StepLog
	calls  map[string]int
}

func newFakeCI() *fakeCI {
	return &fakeCI{status: map[string][]ci.CommitStatus{}, logs: map[string]ci.StepLog{}, calls: map[string]int{}}
}

func (f *fakeCI) Name() string { return "fake" }

// script sets the statuses CommitStatus returns for commit, in order.
func (f *fakeCI) script(commit string, statuses ...ci.Status) {
	f.mu.Lock()
	defer f.mu.Unlock()
	list := make([]ci.CommitStatus, len(statuses))
	for i, s := range statuses {
		list[i] = ci.CommitStatus{Status: s, Commit: commit}
	}
	f.status[commit] = list
}

// fail makes commit's CI fail in one step of job "build", whose name is the
// check's name, with log as the step's output. id is the failure ID.
func (f *fakeCI) fail(commit, id, step, log string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := ci.FailedStep{ID: id, Workflow: "CI", Job: "build", Step: step, StepNumber: 3, URL: "https://ci.example.invalid/" + id}
	f.status[commit] = []ci.CommitStatus{{Status: ci.StatusFailure, Commit: commit, Failed: []ci.FailedStep{s}}}
	f.logs[id] = ci.StepLog{Step: s, Commit: commit, Log: log}
}

// statusCalls returns how often CommitStatus was asked about commit.
func (f *fakeCI) statusCalls(commit string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[commit]
}

func (f *fakeCI) CommitStatus(ctx context.Context, _ ci.Repo, commit string) (ci.CommitStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls[commit]++
	list := f.status[commit]
	if len(list) == 0 {
		return ci.CommitStatus{}, fmt.Errorf("fake CI: nothing scripted for %s", commit)
	}
	st := list[0]
	if len(list) > 1 {
		f.status[commit] = list[1:]
	}
	return st, ctx.Err()
}

func (f *fakeCI) FailureLog(ctx context.Context, _ ci.Repo, id string) (ci.StepLog, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	sl, ok := f.logs[id]
	if !ok {
		return ci.StepLog{}, errors.New("fake CI: unknown failure ID")
	}
	return sl, ctx.Err()
}

// remoteURL is an scp-like address ci.ParseRemote accepts; each repository's
// core.sshCommand maps it to the bare repository of its test.
const remoteURL = "git@example.invalid:owner/repo.git"

// env is one scenario's world: a bare remote, the developer's clone with
// main pushed, a fake CI, a real fix.Service, and an MCP client session
// connected to a real regreen MCP server.
type env struct {
	t        *testing.T
	origin   string // the bare remote
	dev      string // the developer's clone
	stateDir string
	sshCmd   string // core.sshCommand that serves remoteURL from the bare remote
	ci       *fakeCI
	session  *mcp.ClientSession
}

// newEnv builds the world with regreen.yml config on main.
func newEnv(t *testing.T, config string) *env {
	t.Helper()
	root := t.TempDir()
	remotes := filepath.Join(root, "remotes")
	origin := filepath.Join(remotes, "owner", "repo.git")
	dev := filepath.Join(root, "dev")
	for _, d := range []string{origin, dev} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	git(t, origin, "init", "--bare", "-q")
	git(t, origin, "symbolic-ref", "HEAD", "refs/heads/main")
	git(t, dev, "init", "-q")
	// git runs core.sshCommand through its shell (sh, also in Git for
	// Windows) as <command> <host> "git-upload-pack 'owner/repo.git'"; this
	// one serves the request from the local bare repository.
	sshCmd := `sh -c 'cd "$0" && eval "git ${2#git-}"' "` + filepath.ToSlash(remotes) + `"`
	for _, kv := range [][2]string{
		{"core.sshCommand", sshCmd}, {"ssh.variant", "simple"},
		{"user.name", "test"}, {"user.email", "test@example.invalid"}, {"commit.gpgsign", "false"},
	} {
		git(t, dev, "config", kv[0], kv[1])
	}
	git(t, dev, "remote", "add", "origin", remoteURL)
	writeFile(t, dev, "regreen.yml", config)
	writeFile(t, dev, "README.md", "hello\n")
	writeFile(t, dev, "notes.txt", tenLines)
	writeFile(t, dev, "other.txt", "other\n")
	writeFile(t, dev, "local.cfg", "default\n")
	git(t, dev, "add", "-A")
	git(t, dev, "commit", "-q", "-m", "initial")
	git(t, dev, "push", "-q", "-u", "origin", "main")

	e := &env{t: t, origin: origin, dev: dev, stateDir: filepath.Join(root, "state"), sshCmd: sshCmd, ci: newFakeCI()}
	e.connect()
	return e
}

// connect starts the service and the MCP server and connects a client.
func (e *env) connect() {
	t := e.t
	ctx := context.Background()
	repo, err := vcs.Open(ctx, e.dev)
	if err != nil {
		t.Fatal(err)
	}
	store, err := state.Open(e.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := fix.New(fix.Options{
		Repo:           repo,
		Provider:       func(context.Context) (ci.Provider, error) { return e.ci, nil },
		State:          store,
		WorktreeRoot:   filepath.Join(e.stateDir, "worktrees"),
		Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		WaitBudget:     300 * time.Millisecond,
		PollInterval:   10 * time.Millisecond,
		CommandTimeout: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	serverSide, clientSide := mcp.NewInMemoryTransports()
	ss, err := mcpserver.New(svc, "e2e", nil).Connect(ctx, serverSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "e2e-agent", Version: "1"}, nil).Connect(ctx, clientSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cs.Close()
		_ = ss.Wait()
	})
	e.session = cs
}

// pushFeature creates the branch feature from the developer's HEAD, writes
// files, commits and pushes it with upstream set, and returns the commit.
func (e *env) pushFeature(files map[string]string) string {
	e.t.Helper()
	git(e.t, e.dev, "checkout", "-q", "-b", "feature")
	for rel, content := range files {
		writeFile(e.t, e.dev, rel, content)
	}
	git(e.t, e.dev, "add", "-A")
	git(e.t, e.dev, "commit", "-q", "-m", "feat: break the build")
	git(e.t, e.dev, "push", "-q", "-u", "origin", "feature")
	return git(e.t, e.dev, "rev-parse", "HEAD")
}

// Tool outputs as the agent sees them in structuredContent.
type (
	failedCheck struct {
		FailureID string `json:"failure_id"`
		Job       string `json:"job"`
		Step      string `json:"step"`
		Workflow  string `json:"workflow"`
	}
	waitOut struct {
		Status       string        `json:"status"`
		Commit       string        `json:"commit"`
		FailedChecks []failedCheck `json:"failed_checks"`
		Fixable      bool          `json:"fixable"`
		Workdir      string        `json:"workdir"`
		Message      string        `json:"message"`
		Notice       string        `json:"notice"`
	}
	rulesOut struct {
		ProtectedFiles    []string `json:"protected_files"`
		ForbiddenPatterns []string `json:"forbidden_patterns"`
		AttemptsRemaining int      `json:"attempts_remaining"`
		MaxChangedLines   int      `json:"max_changed_lines"`
		MaxDeletedLines   int      `json:"max_deleted_lines"`
		EditScope         string   `json:"edit_scope"`
	}
	failureOut struct {
		FailureID string   `json:"failure_id"`
		Commit    string   `json:"commit"`
		Check     string   `json:"check"`
		Command   string   `json:"command"`
		Fixable   bool     `json:"fixable"`
		Errors    string   `json:"errors"`
		Files     []string `json:"files"`
		Rules     rulesOut `json:"rules"`
		Workdir   string   `json:"workdir"`
		Message   string   `json:"message"`
		Notice    string   `json:"notice"`
	}
	autofixOut struct {
		Status          string `json:"status"`
		Check           string `json:"check"`
		Commit          string `json:"commit"`
		RemainingErrors string `json:"remaining_errors"`
		Message         string `json:"message"`
	}
	reasonOut struct {
		Rule    string `json:"rule"`
		File    string `json:"file"`
		Line    int    `json:"line"`
		Message string `json:"message"`
	}
	submitOut struct {
		Status            string      `json:"status"`
		Commit            string      `json:"commit"`
		Reasons           []reasonOut `json:"reasons"`
		AttemptsRemaining int         `json:"attempts_remaining"`
		Message           string      `json:"message"`
	}
)

// result is one tool call as the client received it.
type result struct {
	isError    bool
	text       string // all text content, joined
	structured string // structuredContent as JSON ("" when absent)
}

// call calls a tool through the MCP client. A protocol error fails the test;
// a tool error is returned in the result.
func (e *env) call(tool string, args map[string]any) result {
	e.t.Helper()
	res, err := e.session.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		e.t.Fatalf("%s: protocol error: %v", tool, err)
	}
	var r result
	r.isError = res.IsError
	var texts []string
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			texts = append(texts, tc.Text)
		}
	}
	r.text = strings.Join(texts, "\n")
	if res.StructuredContent != nil {
		b, err := json.Marshal(res.StructuredContent)
		if err != nil {
			e.t.Fatal(err)
		}
		r.structured = string(b)
	}
	return r
}

// callOK calls a tool that must succeed and decodes its structured output.
func callOK[T any](e *env, tool string, args map[string]any) (T, result) {
	e.t.Helper()
	var out T
	r := e.call(tool, args)
	if r.isError {
		e.t.Fatalf("%s: tool error: %s", tool, r.text)
	}
	if err := json.Unmarshal([]byte(r.structured), &out); err != nil {
		e.t.Fatalf("%s: decode %q: %v", tool, r.structured, err)
	}
	return out, r
}

// The agent's four calls.

func (e *env) waitForCI(commit string) waitOut {
	e.t.Helper()
	out, _ := callOK[waitOut](e, "wait_for_ci", map[string]any{"commit": commit})
	return out
}

func (e *env) getFailure(id string) (failureOut, result) {
	e.t.Helper()
	return callOK[failureOut](e, "get_failure", map[string]any{"failure_id": id})
}

func (e *env) applyAutofix(id string) (autofixOut, result) {
	e.t.Helper()
	return callOK[autofixOut](e, "apply_autofix", map[string]any{"failure_id": id})
}

func (e *env) submitFix(id, summary string) submitOut {
	e.t.Helper()
	out, _ := callOK[submitOut](e, "submit_fix", map[string]any{"failure_id": id, "summary": summary})
	return out
}

// failure waits for a failing commit and returns the agent's workdir; the
// commit must be fixable.
func (e *env) failure(commit string) string {
	e.t.Helper()
	w := e.waitForCI(commit)
	if w.Status != "failure" || !w.Fixable || w.Workdir == "" {
		e.t.Fatalf("wait_for_ci(%s) = %+v, want a fixable failure with a workdir", commit, w)
	}
	return w.Workdir
}

// remoteTip is the commit a branch of the bare remote points at.
func (e *env) remoteTip(branch string) string {
	e.t.Helper()
	return git(e.t, e.origin, "rev-parse", "refs/heads/"+branch)
}

// remoteCommit is one commit of the bare remote as git sees it.
type remoteCommit struct {
	hash     string
	parents  []string
	trailers map[string]string
}

// remoteCommitAt reads a commit of the bare remote and its trailers as git
// parses them.
func (e *env) remoteCommitAt(rev string) remoteCommit {
	e.t.Helper()
	out := git(e.t, e.origin, "log", "-1", "--format=%H%x1f%P%x1f%(trailers:only,unfold)", rev)
	fields := strings.SplitN(out, "\x1f", 3)
	if len(fields) != 3 {
		e.t.Fatalf("unexpected log output %q", out)
	}
	c := remoteCommit{hash: fields[0], parents: strings.Fields(fields[1]), trailers: map[string]string{}}
	for _, line := range strings.Split(fields[2], "\n") {
		if k, v, ok := strings.Cut(line, ":"); ok {
			c.trailers[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return c
}

// devSnapshot is everything about the developer's checkout that regreen
// must leave alone: every file's bytes (untracked ones included), the raw
// index, HEAD and the checked-out branch, and git's own status listing.
type devSnapshot struct {
	files  map[string]string
	index  string
	head   string
	branch string
	status string
}

func (e *env) snapshot() devSnapshot {
	e.t.Helper()
	s := devSnapshot{files: map[string]string{}}
	// Read the index before running git, which must not rewrite it either.
	idx, err := os.ReadFile(filepath.Join(e.dev, ".git", "index"))
	if err != nil {
		e.t.Fatal(err)
	}
	s.index = string(idx)
	err = filepath.WalkDir(e.dev, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if d.IsDir() {
			return nil
		}
		b, err := os.ReadFile(path) //nolint:gosec // G304: test reads its own temp tree
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(e.dev, path)
		s.files[filepath.ToSlash(rel)] = string(b)
		return nil
	})
	if err != nil {
		e.t.Fatal(err)
	}
	s.head = git(e.t, e.dev, "rev-parse", "HEAD")
	s.branch = git(e.t, e.dev, "symbolic-ref", "-q", "HEAD")
	s.status = git(e.t, e.dev, "--no-optional-locks", "status", "--porcelain=v1", "-uall")
	return s
}

// sameSnapshot fails the test when the checkout changed.
func sameSnapshot(t *testing.T, before, after devSnapshot) {
	t.Helper()
	if before.head != after.head || before.branch != after.branch {
		t.Errorf("HEAD moved: %s on %s, then %s on %s", before.head, before.branch, after.head, after.branch)
	}
	if before.index != after.index {
		t.Error("the developer's index changed")
	}
	if before.status != after.status {
		t.Errorf("git status changed:\n%s\nthen:\n%s", before.status, after.status)
	}
	if len(before.files) != len(after.files) {
		t.Errorf("file set changed: %d files, then %d", len(before.files), len(after.files))
	}
	for name, content := range before.files {
		if got, ok := after.files[name]; !ok || got != content {
			t.Errorf("%s changed: %q, then %q (present %v)", name, content, got, ok)
		}
	}
}

// inside reports whether path is dir or below it, with symlinks resolved
// (macOS temp directories are symlinks).
func inside(t *testing.T, path, dir string) bool {
	t.Helper()
	p, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	d, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(d, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// rules lists the rule names of reasons.
func rules(reasons []reasonOut) []string {
	out := make([]string, len(reasons))
	for i, r := range reasons {
		out[i] = r.Rule
	}
	return out
}

// hasRule returns the first reason with rule, if any.
func hasRule(reasons []reasonOut, rule string) (reasonOut, bool) {
	for _, r := range reasons {
		if r.Rule == rule {
			return r, true
		}
	}
	return reasonOut{}, false
}

// sameDir reports whether a and b are the same directory, with symlinks
// resolved.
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
