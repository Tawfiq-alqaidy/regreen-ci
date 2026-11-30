package verify

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/Tawfiq-alqaidy/regreen-ci/internal/ci"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/judge"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/vcs"
)

// TestMain points git at an empty global and system configuration so no
// test reads the developer's own git settings.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "verify-gitconfig")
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

// testRemoteURL is an scp-like address that the repository's
// core.sshCommand maps to a bare repository under the test's temp directory.
const testRemoteURL = "git@example.invalid:owner/repo.git"

// testConfig is the regreen.yml committed on main unless a test says
// otherwise.
const testConfig = `checks:
  - name: lint
    run: golangci-lint run
    fix: gofmt -w .
policy:
  protected_files: ["secrets/**"]
  forbidden_patterns: ["nolint"]
  max_changed_lines: 200
  max_deleted_lines: 3
  max_attempts: 2
`

// lintLog is a CI log that names src/a.go and src/b.go.
const lintLog = "src/a.go:3:1: undefined: x\nsrc/b.go:2:1: unused variable\n"

// testRepo is a working tree whose origin is a local bare repository
// reached through a stand-in for ssh.
type testRepo struct {
	t       *testing.T
	Dir     string // working tree
	Origin  string // bare repository
	remotes string // directory the ssh stand-in serves from
	Repo    *vcs.Repo
}

// sshCommand returns the core.sshCommand that serves requests from the
// bare repositories under remotes. git runs it through its shell (sh, also
// in Git for Windows) as: <command> <host> "git-upload-pack 'owner/repo.git'".
func sshCommand(remotes string) string {
	return `sh -c 'cd "$0" && eval "git ${2#git-}"' "` + filepath.ToSlash(remotes) + `"`
}

// runGit runs git in dir with stdin and returns trimmed stdout.
func runGit(t *testing.T, dir, stdin string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...) //nolint:gosec // G204: test helper running git with test-chosen arguments
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(stdin)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
	}
	return strings.TrimSpace(string(out))
}

// configureRepo gives the repository in dir its own identity and the ssh
// stand-in.
func configureRepo(t *testing.T, dir, remotes string) {
	t.Helper()
	for _, kv := range [][2]string{
		{"core.sshCommand", sshCommand(remotes)},
		{"ssh.variant", "simple"},
		{"user.name", "test"},
		{"user.email", "test@example.invalid"},
		{"commit.gpgsign", "false"},
	} {
		runGit(t, dir, "", "config", kv[0], kv[1])
	}
}

// newTestRepo creates the bare origin and a working tree with one commit on
// main (README.md, src/a.go, src/b.go and, unless config is empty,
// regreen.yml), pushed as the remote's default branch.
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
	runGit(t, origin, "", "init", "--bare", "-q")
	runGit(t, origin, "", "symbolic-ref", "HEAD", "refs/heads/main")
	runGit(t, work, "", "init", "-q", "-b", "main")
	configureRepo(t, work, remotes)
	runGit(t, work, "", "remote", "add", "origin", testRemoteURL)
	tr := &testRepo{t: t, Dir: work, Origin: origin, remotes: remotes}
	tr.Write("README.md", "hello\n")
	tr.Write("src/a.go", "package src\n")
	tr.Write("src/b.go", "package src\n\nvar one = 1\nvar two = 2\nvar three = 3\nvar four = 4\nvar five = 5\n")
	if config != "" {
		tr.Write("regreen.yml", config)
	}
	tr.Commit("initial")
	tr.Git("push", "-q", "origin", "main")
	tr.Repo = tr.open(work)
	return tr
}

// open returns a vcs.Repo for dir.
func (tr *testRepo) open(dir string) *vcs.Repo {
	tr.t.Helper()
	repo, err := vcs.Open(context.Background(), dir)
	if err != nil {
		tr.t.Fatal(err)
	}
	return repo
}

// Git runs git in the working tree.
func (tr *testRepo) Git(args ...string) string {
	tr.t.Helper()
	return runGit(tr.t, tr.Dir, "", args...)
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

// Remove deletes a file relative to the working tree.
func (tr *testRepo) Remove(rel string) {
	tr.t.Helper()
	if err := os.Remove(filepath.Join(tr.Dir, filepath.FromSlash(rel))); err != nil {
		tr.t.Fatal(err)
	}
}

// Commit stages everything and commits with msg (empty commits allowed);
// it returns the new hash.
func (tr *testRepo) Commit(msg string) string {
	tr.t.Helper()
	tr.Git("add", "-A")
	runGit(tr.t, tr.Dir, msg, "commit", "-q", "--allow-empty", "-F", "-")
	return tr.Git("rev-parse", "HEAD")
}

// Failing creates branch from the current HEAD and commits a change to
// src/a.go on it, the commit whose CI failed; it returns the commit.
func (tr *testRepo) Failing(branch string) string {
	tr.t.Helper()
	tr.Git("checkout", "-q", "-b", branch)
	tr.Write("src/a.go", "package src\n\nfunc A() {}\n")
	return tr.Commit("feat: break the build")
}

// Autofix commits the staged work the way apply_autofix does.
func (tr *testRepo) Autofix(failureID string) string {
	tr.t.Helper()
	return tr.Commit("regreen: autofix lint\n\n" + vcs.TrailerFix + ": " + failureID + "\n" + vcs.TrailerAutofix + ": lint\n")
}

// Attempt commits the staged work the way submit_fix does, with attempt
// number n in the trailer.
func (tr *testRepo) Attempt(failureID string, n int) string {
	tr.t.Helper()
	return tr.Commit("fix(regreen): fix the build\n\n" + vcs.TrailerFix + ": " + failureID + "\n" + vcs.TrailerAttempt + ": " + strconv.Itoa(n) + "\n")
}

// fakeProvider is a scriptable ci.Provider: CommitStatus answers from a map
// of commit to status or error, FailureLog from a map of step ID to log.
// It counts calls.
type fakeProvider struct {
	mu          sync.Mutex
	statuses    map[string]ci.CommitStatus
	statusErr   error
	logs        map[string]ci.StepLog
	statusCalls map[string]int
	logCalls    int
}

func newFakeProvider() *fakeProvider {
	return &fakeProvider{
		statuses:    map[string]ci.CommitStatus{},
		logs:        map[string]ci.StepLog{},
		statusCalls: map[string]int{},
	}
}

func (p *fakeProvider) Name() string { return "fake" }

// fail scripts commit as failed in one step whose log is lintLog.
func (p *fakeProvider) fail(commit string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	id := "step-" + commit[:8]
	step := ci.FailedStep{ID: id, Workflow: "CI", Job: "lint", Step: "Run lint", StepNumber: 3}
	p.statuses[commit] = ci.CommitStatus{Status: ci.StatusFailure, Commit: commit, Failed: []ci.FailedStep{step}}
	p.logs[id] = ci.StepLog{Step: step, Commit: commit, Log: lintLog}
}

// setStatus makes CommitStatus(commit) answer st.
func (p *fakeProvider) setStatus(commit string, st ci.CommitStatus) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.statuses[commit] = st
}

func (p *fakeProvider) StatusCalls(commit string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.statusCalls[commit]
}

func (p *fakeProvider) TotalCalls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := p.logCalls
	for _, c := range p.statusCalls {
		n += c
	}
	return n
}

func (p *fakeProvider) CommitStatus(ctx context.Context, _ ci.Repo, commit string) (ci.CommitStatus, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.statusCalls[commit]++
	if p.statusErr != nil {
		return ci.CommitStatus{}, p.statusErr
	}
	st, ok := p.statuses[commit]
	if !ok {
		return ci.CommitStatus{}, fmt.Errorf("fake: no status scripted for %s", commit)
	}
	return st, ctx.Err()
}

func (p *fakeProvider) FailureLog(ctx context.Context, _ ci.Repo, id string) (ci.StepLog, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.logCalls++
	sl, ok := p.logs[id]
	if !ok {
		return ci.StepLog{}, fmt.Errorf("fake: %q does not name a failed step", id)
	}
	return sl, ctx.Err()
}

// testEnv runs verify over a test repository with a fake provider and
// counts how often the provider factory and the CI repository are asked for.
type testEnv struct {
	tr        *testRepo
	prov      *fakeProvider
	factoryN  int
	factoryEr error
	ciRepoN   int
	ciRepoErr error
}

func newTestEnv(tr *testRepo) *testEnv {
	return &testEnv{tr: tr, prov: newFakeProvider()}
}

// options returns the Options verify runs with in repo.
func (e *testEnv) options(repo *vcs.Repo) Options {
	return Options{
		Repo: repo,
		Provider: func(context.Context) (ci.Provider, error) {
			e.factoryN++
			if e.factoryEr != nil {
				return nil, e.factoryEr
			}
			return e.prov, nil
		},
		CIRepo: func(context.Context) (ci.Repo, error) {
			e.ciRepoN++
			if e.ciRepoErr != nil {
				return ci.Repo{}, e.ciRepoErr
			}
			return ci.Repo{Host: "example.invalid", Owner: "owner", Name: "repo"}, nil
		},
		Logger: slog.New(slog.DiscardHandler),
	}
}

// run verifies head against the remote default branch.
func (e *testEnv) run(head string) (Result, error) {
	return Run(context.Background(), e.options(e.tr.Repo), Request{Head: head})
}

// mustRun is run that fails the test on an error.
func (e *testEnv) mustRun(head string) Result {
	e.tr.t.Helper()
	res, err := e.run(head)
	if err != nil {
		e.tr.t.Fatalf("Run: %v", err)
	}
	return res
}

// verdict returns the verdict for commit, failing the test when there is
// none.
func verdict(t *testing.T, res Result, commit string) CommitVerdict {
	t.Helper()
	for _, v := range res.FixCommits {
		if v.Commit == commit {
			return v
		}
	}
	t.Fatalf("no verdict for %s in %+v", commit, res.FixCommits)
	return CommitVerdict{}
}

// rules lists the Rule of each reason.
func rules(reasons []judge.Reason) []string {
	out := make([]string, len(reasons))
	for i, r := range reasons {
		out[i] = r.Rule
	}
	return out
}
