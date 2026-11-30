package fix

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Tawfiq-alqaidy/regreen-ci/internal/ci"
)

func TestWaitForCISuccess(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	c := tr.FailingCommit("feature")
	e := newTestEnv(t, tr)
	e.prov.script(c, replyStatus(ci.StatusPending, c), replyStatus(ci.StatusSuccess, c))

	res, err := e.svc.WaitForCI(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "success" || res.Commit != c || res.Fixable || res.Workdir != "" || len(res.FailedChecks) != 0 {
		t.Fatalf("result %+v", res)
	}
	if !strings.Contains(res.Message, "passed") {
		t.Fatalf("message %q", res.Message)
	}
	if n := e.prov.StatusCalls(c); n != 2 {
		t.Fatalf("CommitStatus called %d times, want 2", n)
	}
	want := ci.Repo{Host: "example.invalid", Owner: "owner", Name: "repo"}
	if e.prov.repos[0] != want {
		t.Fatalf("provider asked about %+v", e.prov.repos[0])
	}
	if cl := e.claim(c); cl.Remote != "origin" || cl.Workdir != "" {
		t.Fatalf("claim %+v", cl)
	}
}

func TestWaitForCIEmptyCommitMeansHead(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	c := tr.FailingCommit("feature")
	e := newTestEnv(t, tr)
	e.prov.script(c, replyStatus(ci.StatusSuccess, c))
	res, err := e.svc.WaitForCI(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if res.Commit != c {
		t.Fatalf("polled %s, want HEAD %s", res.Commit, c)
	}
}

func TestWaitForCIRejectsAnInvalidCommit(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	e := newTestEnv(t, tr)
	for _, in := range []string{"HEAD", "main", "abc123", strings.Repeat("A", 40), "--upload-pack=x" + strings.Repeat("y", 200)} {
		_, err := e.svc.WaitForCI(context.Background(), in)
		if err == nil {
			t.Fatalf("%q accepted", in)
		}
		// No run of more than maxEchoBytes bytes of the input appears.
		for i := 0; i+maxEchoBytes+1 <= len(in); i++ {
			if strings.Contains(err.Error(), in[i:i+maxEchoBytes+1]) {
				t.Fatalf("error echoes more than %d bytes of %.20q...: %v", maxEchoBytes, in, err)
			}
		}
	}
	if e.providerCalls != 0 {
		t.Fatal("the provider was set up for an invalid commit")
	}
}

func TestWaitForCIFailureInPlace(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	c := tr.FailingCommit("feature")
	e := newTestEnv(t, tr)
	steps := []ci.FailedStep{failedStep("lint-1", "lint", "Run golangci-lint run"), failedStep("test-2", "test", "Run go test ./...")}
	e.prov.script(c, replyStatus(ci.StatusNoRuns, c), replyStatus(ci.StatusFailure, c, steps...))

	res, err := e.svc.WaitForCI(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "failure" || !res.Fixable {
		t.Fatalf("result %+v", res)
	}
	want := []FailedCheck{
		{FailureID: "lint-1", Workflow: "CI", Job: "lint", Step: "Run golangci-lint run"},
		{FailureID: "test-2", Workflow: "CI", Job: "test", Step: "Run go test ./..."},
	}
	if len(res.FailedChecks) != 2 || res.FailedChecks[0] != want[0] || res.FailedChecks[1] != want[1] {
		t.Fatalf("failed checks %+v", res.FailedChecks)
	}
	if !sameDir(t, res.Workdir, tr.Dir) {
		t.Fatalf("workdir %q, want the main checkout %q", res.Workdir, tr.Dir)
	}
	if !strings.Contains(res.Message, "get_failure") || !strings.Contains(res.Message, res.Workdir) {
		t.Fatalf("message %q", res.Message)
	}
	cl := e.claim(c)
	if cl.Mode != modeInPlace || cl.Branch != "feature" || cl.Remote != "origin" || cl.Workdir != res.Workdir {
		t.Fatalf("claim %+v", cl)
	}
}

func TestWaitForCIFailureUsesAWorktreeWhenTheCheckoutIsDirty(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	c := tr.FailingCommit("feature")
	tr.Write("README.md", "developer's own edit\n")
	e := newTestEnv(t, tr)
	e.prov.fail(c, []ci.FailedStep{failedStep("lint-1", "lint", "Run golangci-lint run")})

	res, err := e.svc.WaitForCI(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	wantDir := e.svc.worktreePath(testRepoKey, "feature")
	if !res.Fixable || res.Workdir != wantDir {
		t.Fatalf("result %+v, want workdir %s", res, wantDir)
	}
	root, err := filepath.EvalSymlinks(filepath.Join(e.stateDir, "worktrees"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(wantDir, root+string(filepath.Separator)) {
		t.Fatalf("worktree %s is not under the worktree root", wantDir)
	}
	if h := runGit(t, wantDir, "rev-parse", "HEAD"); h != c {
		t.Fatalf("worktree HEAD %s, want %s", h, c)
	}
	if b := runGit(t, wantDir, "rev-parse", "--abbrev-ref", "HEAD"); b != "HEAD" {
		t.Fatalf("worktree is on branch %q, want detached", b)
	}
	// The developer's checkout is untouched.
	if b, _ := os.ReadFile(filepath.Join(tr.Dir, "README.md")); string(b) != "developer's own edit\n" {
		t.Fatalf("README in the main checkout = %q", b)
	}
	if cl := e.claim(c); cl.Mode != modeWorktree || cl.Workdir != wantDir || cl.Branch != "feature" {
		t.Fatalf("claim %+v", cl)
	}
}

func TestWaitForCIFailureUsesAWorktreeWhenHeadIsElsewhere(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	c := tr.FailingCommit("feature")
	tr.Git("checkout", "-q", "main")
	e := newTestEnv(t, tr)
	e.prov.fail(c, []ci.FailedStep{failedStep("lint-1", "lint", "Run golangci-lint run")})
	res, err := e.svc.WaitForCI(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Fixable || res.Workdir != e.svc.worktreePath(testRepoKey, "feature") {
		t.Fatalf("result %+v", res)
	}
}

func TestWaitForCIReusesTheWorkdir(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	c := tr.FailingCommit("feature")
	tr.Write("README.md", "dirty\n")
	e := newTestEnv(t, tr)
	e.prov.fail(c, []ci.FailedStep{failedStep("lint-1", "lint", "Run golangci-lint run")})
	first, err := e.svc.WaitForCI(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	// Work in progress: an autofix commit and an uncommitted edit.
	fix := fixCommit(t, first.Workdir, "autofix-of-lint-1")
	if err := os.WriteFile(filepath.Join(first.Workdir, "src", "a.go"), []byte("package src // wip\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	second, err := e.svc.WaitForCI(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if second.Workdir != first.Workdir || !second.Fixable {
		t.Fatalf("second result %+v", second)
	}
	if h := runGit(t, first.Workdir, "rev-parse", "HEAD"); h != fix {
		t.Fatalf("worktree HEAD moved to %s", h)
	}
	if b, _ := os.ReadFile(filepath.Join(first.Workdir, "src", "a.go")); string(b) != "package src // wip\n" {
		t.Fatalf("work in progress lost: %q", b)
	}
}

// After a fix is pushed and fails too, the new commit's claim gets the same
// worktree (same branch), moved to the new commit.
func TestWaitForCIMovesACleanWorktreeToTheCommit(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	c1 := tr.FailingCommit("feature")
	tr.Write("README.md", "dirty\n")
	e := newTestEnv(t, tr)
	e.prov.fail(c1, []ci.FailedStep{failedStep("lint-1", "lint", "Run golangci-lint run")})
	first, err := e.svc.WaitForCI(context.Background(), c1)
	if err != nil {
		t.Fatal(err)
	}
	tr.Write("src/b.go", "package src\n\nfunc B() {}\n")
	tr.Git("add", "src/b.go")
	tr.Git("commit", "-q", "-m", "more work")
	c2 := tr.Git("rev-parse", "HEAD")
	tr.Git("push", "-q", "origin", "feature")
	e.prov.fail(c2, []ci.FailedStep{failedStep("lint-3", "lint", "Run golangci-lint run")})

	second, err := e.svc.WaitForCI(context.Background(), c2)
	if err != nil {
		t.Fatal(err)
	}
	if !second.Fixable || second.Workdir != first.Workdir {
		t.Fatalf("second result %+v", second)
	}
	if h := runGit(t, second.Workdir, "rev-parse", "HEAD"); h != c2 {
		t.Fatalf("worktree HEAD %s, want %s", h, c2)
	}
}

func TestWaitForCIRefusesADirtyWorktreeOnAnotherCommit(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	c1 := tr.FailingCommit("feature")
	tr.Write("README.md", "dirty\n")
	e := newTestEnv(t, tr)
	e.prov.fail(c1, []ci.FailedStep{failedStep("lint-1", "lint", "Run golangci-lint run")})
	first, err := e.svc.WaitForCI(context.Background(), c1)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(first.Workdir, "src", "a.go"), []byte("wip\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c2 := tr.Commit("more work")
	tr.Git("push", "-q", "origin", "feature")
	tr.Write("README.md", "still dirty\n") // keeps the main checkout out of in_place mode
	e.prov.fail(c2, []ci.FailedStep{failedStep("lint-3", "lint", "Run golangci-lint run")})

	res, err := e.svc.WaitForCI(context.Background(), c2)
	if err != nil {
		t.Fatal(err)
	}
	if res.Fixable || res.Workdir != "" || !strings.Contains(res.Message, first.Workdir) {
		t.Fatalf("result %+v", res)
	}
	if cl := e.claim(c2); cl.Workdir != "" || cl.Mode != "" {
		t.Fatalf("claim %+v", cl)
	}
	if b, _ := os.ReadFile(filepath.Join(first.Workdir, "src", "a.go")); string(b) != "wip\n" {
		t.Fatal("the dirty worktree was touched")
	}
}

func TestWaitForCIRefusesTheDefaultBranch(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	tr.Write("src/a.go", "package src\n\nfunc A() {}\n")
	c := tr.Commit("broken on main")
	tr.Git("push", "-q", "origin", "main")
	e := newTestEnv(t, tr)
	e.prov.fail(c, []ci.FailedStep{failedStep("lint-1", "lint", "Run golangci-lint run")})

	res, err := e.svc.WaitForCI(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "failure" || res.Fixable || res.Workdir != "" || len(res.FailedChecks) != 1 {
		t.Fatalf("result %+v", res)
	}
	if !strings.Contains(res.Message, "default branch") || !strings.Contains(res.Message, "developer") {
		t.Fatalf("message %q", res.Message)
	}
}

func TestWaitForCIRefusesACommitThatIsNotABranchTip(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	c := tr.FailingCommit("feature")
	tr.Commit("newer work")
	tr.Git("push", "-q", "origin", "feature")
	e := newTestEnv(t, tr)
	e.prov.fail(c, []ci.FailedStep{failedStep("lint-1", "lint", "Run golangci-lint run")})
	res, err := e.svc.WaitForCI(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if res.Fixable || !strings.Contains(res.Message, "not the tip of a pushed branch") {
		t.Fatalf("result %+v", res)
	}
}

func TestWaitForCIBranchChoice(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	c := tr.FailingCommit("feature")
	tr.Git("push", "-q", "origin", "feature:other")

	// On feature (upstream origin/feature), the upstream wins.
	e := newTestEnv(t, tr)
	e.prov.fail(c, []ci.FailedStep{failedStep("lint-1", "lint", "Run golangci-lint run")})
	res, err := e.svc.WaitForCI(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Fixable || e.claim(c).Branch != "feature" {
		t.Fatalf("result %+v, claim %+v", res, e.claim(c))
	}

	// On main, two branches point at c and neither is the upstream.
	tr.Git("checkout", "-q", "main")
	e2 := newTestEnv(t, tr)
	e2.prov.fail(c, []ci.FailedStep{failedStep("lint-1", "lint", "Run golangci-lint run")})
	res, err = e2.svc.WaitForCI(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if res.Fixable || !strings.Contains(res.Message, "Several branches") || !strings.Contains(res.Message, `"other"`) {
		t.Fatalf("result %+v", res)
	}
}

func TestWaitForCIUsesTheUpstreamRemote(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	remotes := filepath.Dir(filepath.Dir(tr.Origin))
	fork := filepath.Join(remotes, "fork", "repo.git")
	if err := os.MkdirAll(fork, 0o750); err != nil {
		t.Fatal(err)
	}
	runGit(t, fork, "init", "--bare", "-q")
	tr.Git("remote", "add", "fork", "git@example.invalid:fork/repo.git")
	tr.Git("checkout", "-q", "-b", "feature")
	c := tr.Commit("work")
	tr.Git("push", "-q", "-u", "fork", "feature")
	e := newTestEnv(t, tr)
	e.prov.script(c, replyStatus(ci.StatusSuccess, c))
	if _, err := e.svc.WaitForCI(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if got := e.prov.repos[0]; got.Owner != "fork" {
		t.Fatalf("asked about %+v, want the fork", got)
	}
	cl, ok, _ := e.store.Lookup("example.invalid/fork/repo", c)
	if !ok || cl.Remote != "fork" {
		t.Fatalf("claim %+v ok=%v", cl, ok)
	}
}

func TestWaitForCIPendingUntilTheBudgetEnds(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	c := tr.FailingCommit("feature")
	e := newTestEnv(t, tr, func(o *Options) { o.WaitBudget = 500 * time.Millisecond })
	e.prov.script(c, replyStatus(ci.StatusNoRuns, c), replyStatus(ci.StatusPending, c))
	var progress []string
	ctx := WithProgress(context.Background(), func(m string) { progress = append(progress, m) })
	start := time.Now()
	res, err := e.svc.WaitForCI(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took < 500*time.Millisecond || took > 3*time.Second {
		t.Fatalf("returned after %v", took)
	}
	if res.Status != "pending" || res.Fixable || !strings.Contains(res.Message, "wait_for_ci again") {
		t.Fatalf("result %+v", res)
	}
	if e.prov.StatusCalls(c) < 3 {
		t.Fatalf("only %d polls", e.prov.StatusCalls(c))
	}
	if len(progress) == 0 || !strings.Contains(progress[0], c[:12]) {
		t.Fatalf("progress %q", progress)
	}
}

func TestWaitForCIOptionsProgress(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	c := tr.FailingCommit("feature")
	var got []string
	e := newTestEnv(t, tr, func(o *Options) {
		o.Progress = func(_ context.Context, m string) { got = append(got, m) }
	})
	e.prov.script(c, replyStatus(ci.StatusPending, c), replyStatus(ci.StatusSuccess, c))
	if _, err := e.svc.WaitForCI(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("progress %q", got)
	}
}

func TestWaitForCIProviderErrorsKeepPolling(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	c := tr.FailingCommit("feature")
	e := newTestEnv(t, tr)
	e.prov.script(c, replyErr(errors.New("rate limited\nfake")), replyErr(errors.New("again")), replyStatus(ci.StatusSuccess, c))
	res, err := e.svc.WaitForCI(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "success" {
		t.Fatalf("result %+v", res)
	}
	logs := e.logs.String()
	if !strings.Contains(logs, "CI status lookup failed") || strings.Contains(logs, "rate limited\nfake") {
		t.Fatalf("logs:\n%s", logs)
	}
}

// The budgets in these tests are generous because the suite also runs
// helper processes in parallel; a short budget can expire before the first
// poll under that load.
func TestWaitForCINeverReportsGreenOnError(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	c := tr.FailingCommit("feature")
	e := newTestEnv(t, tr, func(o *Options) { o.WaitBudget = 1500 * time.Millisecond })
	e.prov.script(c, replyErr(errors.New("api down")))
	_, err := e.svc.WaitForCI(context.Background(), c)
	if err == nil || !strings.Contains(err.Error(), "api down") {
		t.Fatalf("err = %v", err)
	}
}

func TestWaitForCIErrorAfterPendingReturnsPending(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	c := tr.FailingCommit("feature")
	e := newTestEnv(t, tr, func(o *Options) { o.WaitBudget = 500 * time.Millisecond })
	e.prov.script(c, replyStatus(ci.StatusPending, c), replyErr(errors.New("api down")))
	res, err := e.svc.WaitForCI(context.Background(), c)
	if err != nil || res.Status != "pending" {
		t.Fatalf("res %+v, err %v", res, err)
	}
}

func TestWaitForCIRejectsAStatusForAnotherCommit(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	c := tr.FailingCommit("feature")
	e := newTestEnv(t, tr)
	e.prov.script(c, replyStatus(ci.StatusSuccess, strings.Repeat("a", 40)))
	if _, err := e.svc.WaitForCI(context.Background(), c); err == nil {
		t.Fatal("a status for another commit was accepted")
	}
}

func TestWaitForCIRejectsAnUnknownStatus(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	c := tr.FailingCommit("feature")
	e := newTestEnv(t, tr)
	e.prov.script(c, replyStatus("green", c))
	if _, err := e.svc.WaitForCI(context.Background(), c); err == nil {
		t.Fatal("an unknown status was accepted")
	}
}

func TestWaitForCIContextCancelled(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	c := tr.FailingCommit("feature")
	e := newTestEnv(t, tr, func(o *Options) { o.WaitBudget = 5 * time.Second })
	e.prov.script(c, replyStatus(ci.StatusPending, c))
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	if _, err := e.svc.WaitForCI(ctx, c); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

func TestWaitForCISuccessRemovesACleanWorktree(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	c := tr.FailingCommit("feature")
	tr.Write("README.md", "dirty\n")
	e := newTestEnv(t, tr)
	e.prov.fail(c, []ci.FailedStep{failedStep("lint-1", "lint", "Run golangci-lint run")})
	res, err := e.svc.WaitForCI(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	// A re-run of CI passes.
	e.prov.script(c, replyStatus(ci.StatusSuccess, c))
	if _, err := e.svc.WaitForCI(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(res.Workdir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("worktree still there (stat: %v)", err)
	}
}

func TestWaitForCISuccessKeepsADirtyWorktree(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	c := tr.FailingCommit("feature")
	tr.Write("README.md", "dirty\n")
	e := newTestEnv(t, tr)
	e.prov.fail(c, []ci.FailedStep{failedStep("lint-1", "lint", "Run golangci-lint run")})
	res, err := e.svc.WaitForCI(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(res.Workdir, "notes.txt"), []byte("keep me\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.prov.script(c, replyStatus(ci.StatusSuccess, c))
	if _, err := e.svc.WaitForCI(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(res.Workdir, "notes.txt")); err != nil {
		t.Fatalf("dirty worktree removed: %v", err)
	}
}

func TestWaitForCICallsRunOneAtATime(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	c := tr.FailingCommit("feature")
	e := newTestEnv(t, tr)
	e.prov.statusDelay = 40 * time.Millisecond
	e.prov.script(c, replyStatus(ci.StatusSuccess, c))
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			if _, err := e.svc.WaitForCI(context.Background(), c); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n := e.prov.MaxInFlight(); n != 1 {
		t.Fatalf("%d CommitStatus calls overlapped", n)
	}
	if e.providerCalls != 1 {
		t.Fatalf("provider set up %d times, want once", e.providerCalls)
	}
}

func TestProviderErrorIsNotCached(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	c := tr.FailingCommit("feature")
	calls := 0
	prov := newFakeProvider()
	prov.script(c, replyStatus(ci.StatusSuccess, c))
	e := newTestEnv(t, tr, func(o *Options) {
		o.Provider = func(context.Context) (ci.Provider, error) {
			calls++
			if calls == 1 {
				return nil, errors.New("not logged in")
			}
			return prov, nil
		}
	})
	if _, err := e.svc.WaitForCI(context.Background(), c); err == nil || !strings.Contains(err.Error(), "not logged in") {
		t.Fatalf("err = %v", err)
	}
	if _, err := e.svc.WaitForCI(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.WaitForCI(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("provider set up %d times, want 2", calls)
	}
}

func TestWaitForCILogsQuoteStepNames(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	c := tr.FailingCommit("feature")
	e := newTestEnv(t, tr)
	e.prov.fail(c, []ci.FailedStep{failedStep("lint-1", "evil\njob", "step\x1b[31m")})
	if _, err := e.svc.WaitForCI(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	logs := e.logs.String()
	if strings.Contains(logs, "evil\njob") || strings.Contains(logs, "\x1b") {
		t.Fatalf("raw step names in logs:\n%s", logs)
	}
	if !strings.Contains(logs, `evil\\njob`) {
		t.Fatalf("job not logged quoted:\n%s", logs)
	}
}

// plantAtWorktreePath makes the worktree path for feature exist before
// regreen creates it, with what plant puts there.
func plantAtWorktreePath(t *testing.T, e *testEnv, plant func(path string)) string {
	t.Helper()
	path := e.svc.worktreePath(testRepoKey, "feature")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	plant(path)
	return path
}

func TestWaitForCIRefusesWhatIsPlantedAtTheWorktreePath(t *testing.T) {
	t.Parallel()
	cases := map[string]func(t *testing.T, tr *testRepo, path string){
		"symlink to the developer's checkout": func(t *testing.T, tr *testRepo, path string) {
			if err := os.Symlink(tr.Dir, path); err != nil {
				t.Skipf("cannot create symlinks here: %v", err)
			}
		},
		"foreign repository": func(t *testing.T, _ *testRepo, path string) {
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
			runGit(t, path, "init", "-q")
			runGit(t, path, "commit", "-q", "--allow-empty", "-m", "foreign")
		},
		"plain directory": func(t *testing.T, _ *testRepo, path string) {
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(path, "x"), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, plant := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tr := newTestRepo(t, defaultConfig)
			c := tr.FailingCommit("feature")
			tr.Git("checkout", "-q", "main") // clean, at another commit: worktree mode
			mainHead := tr.Git("rev-parse", "HEAD")
			e := newTestEnv(t, tr)
			path := plantAtWorktreePath(t, e, func(p string) { plant(t, tr, p) })
			e.prov.fail(c, []ci.FailedStep{failedStep("lint-1", "lint", "Run golangci-lint run")})

			res, err := e.svc.WaitForCI(context.Background(), c)
			if err != nil {
				t.Fatal(err)
			}
			if res.Fixable || res.Workdir != "" || !strings.Contains(res.Message, path) {
				t.Fatalf("result %+v", res)
			}
			if h, b := tr.Git("rev-parse", "HEAD"), tr.Git("rev-parse", "--abbrev-ref", "HEAD"); h != mainHead || b != "main" {
				t.Fatalf("developer's checkout moved to %s (%s)", h, b)
			}
		})
	}
}

func TestWaitForCIRefusesASymlinkAboveTheWorktree(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	c := tr.FailingCommit("feature")
	tr.Git("checkout", "-q", "main")
	e := newTestEnv(t, tr)
	path := e.svc.worktreePath(testRepoKey, "feature")
	elsewhere := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(filepath.Dir(path)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Dir(path)); err != nil {
		t.Skipf("cannot create symlinks here: %v", err)
	}
	e.prov.fail(c, []ci.FailedStep{failedStep("lint-1", "lint", "Run golangci-lint run")})
	res, err := e.svc.WaitForCI(context.Background(), c)
	if err == nil && res.Fixable {
		t.Fatalf("result %+v", res)
	}
	if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
		t.Fatal("a worktree was created through the symlink")
	}
}

// The worktree root itself replaced by a symlink after New is refused, and
// nothing is created where it points.
func TestWaitForCIRefusesAWorktreeRootReplacedByASymlink(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	c := tr.FailingCommit("feature")
	tr.Git("checkout", "-q", "main")
	e := newTestEnv(t, tr)
	root := e.svc.o.WorktreeRoot
	elsewhere := t.TempDir()
	if err := os.Remove(root); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, root); err != nil {
		t.Skipf("cannot create symlinks here: %v", err)
	}
	e.prov.fail(c, []ci.FailedStep{failedStep("lint-1", "lint", "Run golangci-lint run")})
	res, err := e.svc.WaitForCI(context.Background(), c)
	if err == nil && res.Fixable {
		t.Fatalf("result %+v", res)
	}
	if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
		t.Fatal("a worktree was created through the symlinked root")
	}
}

// A worktree directory deleted by hand (git still lists it) does not block
// a new one.
func TestWaitForCIRecreatesAHandDeletedWorktree(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	c := tr.FailingCommit("feature")
	tr.Write("README.md", "dirty\n")
	e := newTestEnv(t, tr)
	e.prov.fail(c, []ci.FailedStep{failedStep("lint-1", "lint", "Run golangci-lint run")})
	first, err := e.svc.WaitForCI(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(first.Workdir); err != nil {
		t.Fatal(err)
	}
	second, err := e.svc.WaitForCI(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if !second.Fixable || second.Workdir != first.Workdir {
		t.Fatalf("result %+v", second)
	}
	if h := runGit(t, second.Workdir, "rev-parse", "HEAD"); h != c {
		t.Fatalf("HEAD %s", h)
	}
}

// The state directory, worktree root included, is deleted while the
// server runs: a failure that needs a worktree still gets one, on this call
// and the next.
func TestWorktreeRootIsCreatedAgainAfterTheStateDirIsDeleted(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	c := tr.FailingCommit("feature")
	tr.Write("README.md", "dirty\n")
	e := newTestEnv(t, tr)
	e.prov.fail(c, []ci.FailedStep{failedStep("lint-1", "lint", "Run golangci-lint run")})
	if err := os.RemoveAll(e.stateDir); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		res, err := e.svc.WaitForCI(context.Background(), c)
		if err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
		if !res.Fixable || res.Workdir == "" || sameDir(t, res.Workdir, tr.Dir) {
			t.Fatalf("call %d: %+v", i, res)
		}
	}
	st, err := os.Stat(e.svc.o.WorktreeRoot)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && st.Mode().Perm() != 0o700 {
		t.Fatalf("worktree root mode %v", st.Mode().Perm())
	}
}

// A worktree root that would be created again inside a git working tree
// is refused, nothing is created, and the message sends the agent to the
// developer instead of telling it to remove anything.
func TestWorktreeRootIsNotCreatedAgainInsideARepository(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	c := tr.FailingCommit("feature")
	tr.Write("README.md", "dirty\n")
	// The state store refuses a directory inside a repository on its own,
	// so the worktree root here lives elsewhere.
	parent := filepath.Join(t.TempDir(), "parent")
	e := newTestEnv(t, tr, func(o *Options) { o.WorktreeRoot = filepath.Join(parent, "worktrees") })
	e.prov.fail(c, []ci.FailedStep{failedStep("lint-1", "lint", "Run golangci-lint run")})
	if err := os.RemoveAll(e.svc.o.WorktreeRoot); err != nil {
		t.Fatal(err)
	}
	runGit(t, parent, "init", "-q")
	res, err := e.svc.WaitForCI(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if res.Fixable || res.Workdir != "" || !strings.Contains(res.Message, "git working tree") ||
		!strings.Contains(res.Message, "report") || strings.Contains(res.Message, "remove it") {
		t.Fatalf("result %+v", res)
	}
	if _, err := os.Stat(e.svc.o.WorktreeRoot); err == nil {
		t.Fatal("the worktree root was created inside a repository")
	}
}
