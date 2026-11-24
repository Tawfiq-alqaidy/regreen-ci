package fix

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Tawfiq-alqaidy/regreen-ci/internal/ci"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/policy"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/state"
)

const lintLog = "src/a.go:3:6: func A is unused (unused)\n1 issue.\n"

// failedEnv is a repository whose commit on feature failed lint (log naming
// src/a.go) and test (log naming src/b.go), after WaitForCI ran.
func failedEnv(t *testing.T, tr *testRepo) (*testEnv, string, WaitResult) {
	t.Helper()
	c := tr.FailingCommit("feature")
	e := newTestEnv(t, tr)
	e.prov.fail(c, []ci.FailedStep{
		failedStep("lint-1", "lint", "Run golangci-lint run"),
		failedStep("test-2", "test", "Run go test ./..."),
	}, lintLog, "--- FAIL: TestB (0.00s)\n    src/b.go:9: wrong\n")
	res, err := e.svc.WaitForCI(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Fixable {
		t.Fatalf("setup: %+v", res)
	}
	return e, c, res
}

func TestGetFailure(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	e, c, wait := failedEnv(t, tr)
	before := tr.Git("rev-parse", "HEAD")

	got, err := e.svc.GetFailure(context.Background(), "lint-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.FailureID != "lint-1" || got.Commit != c || got.Check != "lint" || got.Command != "golangci-lint run" || !got.Fixable {
		t.Fatalf("result %+v", got)
	}
	if got.Workflow != "CI" || got.Job != "lint" || got.Step != "Run golangci-lint run" || got.URL == "" {
		t.Fatalf("names %+v", got)
	}
	if !strings.Contains(got.Errors, "func A is unused") || got.ErrorsTruncated {
		t.Fatalf("errors %q truncated=%v", got.Errors, got.ErrorsTruncated)
	}
	// The edit scope is every file the root's failed steps name.
	if !slices.Equal(got.Files, []string{"src/a.go", "src/b.go"}) {
		t.Fatalf("files %q", got.Files)
	}
	wantProtected := append(policy.AlwaysProtected(), "secrets/**")
	r := got.Rules
	if !slices.Equal(r.ProtectedFiles, wantProtected) || !slices.Equal(r.ForbiddenPatterns, []string{"nolint"}) ||
		r.MaxChangedLines != 120 || r.MaxDeletedLines != 30 || r.EditScope != "files_in_errors" || r.AttemptsRemaining != 3 {
		t.Fatalf("rules %+v", r)
	}
	if got.Workdir != wait.Workdir {
		t.Fatalf("workdir %q, want %q", got.Workdir, wait.Workdir)
	}
	for _, want := range []string{"apply_autofix", "submit_fix", "src/a.go", got.Workdir} {
		if !strings.Contains(got.Message, want) {
			t.Fatalf("message %q lacks %q", got.Message, want)
		}
	}
	// Read-only.
	if h := tr.Git("rev-parse", "HEAD"); h != before {
		t.Fatal("GetFailure moved HEAD")
	}
	if s := tr.Git("status", "--porcelain"); s != "" {
		t.Fatalf("GetFailure changed files: %q", s)
	}
}

// The rules come from regreen.yml on the base branch, even when the failing
// commit and the working tree both change it.
func TestGetFailureReadsRulesFromTheBaseBranch(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	tr.Git("checkout", "-q", "-b", "feature")
	relaxed := strings.ReplaceAll(defaultConfig, "max_changed_lines: 120", "max_changed_lines: 999")
	tr.Write("regreen.yml", relaxed)
	tr.Write("src/a.go", "package src\n\nfunc A() {}\n")
	c := tr.Commit("relax the rules")
	tr.Git("push", "-q", "-u", "origin", "feature")
	tr.Write("regreen.yml", strings.ReplaceAll(defaultConfig, "max_attempts: 3", "max_attempts: 50"))

	e := newTestEnv(t, tr)
	e.prov.fail(c, []ci.FailedStep{failedStep("lint-1", "lint", "Run golangci-lint run")}, lintLog)
	wait, err := e.svc.WaitForCI(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	// The dirty checkout pushed the fix into a worktree, which holds the
	// failing commit's regreen.yml; edit that one too.
	if err := os.WriteFile(filepath.Join(wait.Workdir, "regreen.yml"), []byte(strings.ReplaceAll(relaxed, "max_deleted_lines: 30", "max_deleted_lines: 900")), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := e.svc.GetFailure(context.Background(), "lint-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Rules.MaxChangedLines != 120 || got.Rules.MaxDeletedLines != 30 || got.Rules.AttemptsRemaining != 3 {
		t.Fatalf("rules %+v, want the base branch's", got.Rules)
	}
}

func TestGetFailureWithoutRegreenYmlOnTheBase(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, "")
	c := tr.FailingCommit("feature")
	tr.Write("regreen.yml", defaultConfig) // only in the working tree
	e := newTestEnv(t, tr)
	e.prov.fail(c, []ci.FailedStep{failedStep("lint-1", "lint", "Run golangci-lint run")}, lintLog)
	if _, err := e.svc.WaitForCI(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	_, err := e.svc.GetFailure(context.Background(), "lint-1")
	if err == nil || !strings.Contains(err.Error(), "no regreen.yml on the base branch main") {
		t.Fatalf("err = %v", err)
	}
}

func TestGetFailureUnmatchedCheck(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	c := tr.FailingCommit("feature")
	e := newTestEnv(t, tr)
	e.prov.fail(c, []ci.FailedStep{failedStep("deploy-1", "deploy", "Run ./deploy.sh")}, "deploy failed in src/a.go\n")
	if _, err := e.svc.WaitForCI(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	got, err := e.svc.GetFailure(context.Background(), "deploy-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Fixable || got.Check != "" || got.Command != "" {
		t.Fatalf("result %+v", got)
	}
	if !strings.Contains(got.Message, "No check configured") || !strings.Contains(got.Message, "developer") {
		t.Fatalf("message %q", got.Message)
	}
}

func TestGetFailureNeedsWaitForCI(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	c := tr.FailingCommit("feature")
	e := newTestEnv(t, tr)
	e.prov.fail(c, []ci.FailedStep{failedStep("lint-1", "lint", "Run golangci-lint run")}, lintLog)
	_, err := e.svc.GetFailure(context.Background(), "lint-1")
	if err == nil || !strings.Contains(err.Error(), "call wait_for_ci") {
		t.Fatalf("err = %v", err)
	}
}

func TestGetFailureUnknownID(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	e, _, _ := failedEnv(t, tr)
	for _, id := range []string{"", "nope", strings.Repeat("x", maxFailureIDBytes+1)} {
		if _, err := e.svc.GetFailure(context.Background(), id); err == nil {
			t.Fatalf("id %.20q accepted", id)
		}
	}
}

// A failure whose log names another commit than the workdir holds is
// refused, even if that commit is an ancestor of it.
func TestGetFailureBindsTheFailureToTheWorkdir(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	e, c, _ := failedEnv(t, tr)
	parent := tr.Git("rev-parse", c+"^")
	e.prov.setLog("old-9", ci.StepLog{Step: failedStep("old-9", "lint", "Run golangci-lint run"), Commit: parent, Log: lintLog})
	_, err := e.svc.GetFailure(context.Background(), "old-9")
	if err == nil || !strings.Contains(err.Error(), "call wait_for_ci") {
		t.Fatalf("err = %v", err)
	}
}

func TestGetFailureWorkdirHistory(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	e, _, wait := failedEnv(t, tr)

	// A regreen fix commit above the failing commit is fine.
	fixCommit(t, wait.Workdir, "lint-1")
	if _, err := e.svc.GetFailure(context.Background(), "lint-1"); err != nil {
		t.Fatal(err)
	}
	// The agent's own commit is not.
	runGit(t, wait.Workdir, "commit", "-q", "--allow-empty", "-m", "agent commit")
	_, err := e.svc.GetFailure(context.Background(), "lint-1")
	if err == nil || !strings.Contains(err.Error(), "neither commit") {
		t.Fatalf("err = %v", err)
	}
}

func TestGetFailureRunLevelFailure(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	c := tr.FailingCommit("feature")
	e := newTestEnv(t, tr)
	runLevel := ci.FailedStep{ID: "run-7", Workflow: "CI"}
	e.prov.script(c, replyStatus(ci.StatusFailure, c, failedStep("lint-1", "lint", "Run golangci-lint run"), runLevel))
	e.prov.setLog("lint-1", ci.StepLog{Step: failedStep("lint-1", "lint", "Run golangci-lint run"), Commit: c, Log: lintLog})
	e.prov.setLog("run-7", ci.StepLog{Step: ci.FailedStep{ID: "run-7"}})

	if _, err := e.svc.GetFailure(context.Background(), "run-7"); err == nil || !strings.Contains(err.Error(), "call wait_for_ci first") {
		t.Fatalf("before wait_for_ci: err = %v", err)
	}
	if _, err := e.svc.WaitForCI(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	got, err := e.svc.GetFailure(context.Background(), "run-7")
	if err != nil {
		t.Fatal(err)
	}
	if got.Commit != c || got.Errors != "" || got.Fixable {
		t.Fatalf("result %+v", got)
	}
	if !slices.Equal(got.Files, []string{"src/a.go"}) {
		t.Fatalf("files %q", got.Files)
	}
}

func TestGetFailureCachesTheRootFiles(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	e, c, _ := failedEnv(t, tr)
	for _, id := range []string{"lint-1", "test-2", "lint-1"} {
		if _, err := e.svc.GetFailure(context.Background(), id); err != nil {
			t.Fatal(err)
		}
	}
	// resolve reads each ID once per call; the root's steps are read once.
	if n, m := e.prov.LogCalls("lint-1"), e.prov.LogCalls("test-2"); n != 3 || m != 2 {
		t.Fatalf("FailureLog calls lint-1=%d test-2=%d, want 3 and 2", n, m)
	}
	// WaitForCI's status was reused.
	if n := e.prov.StatusCalls(c); n != 1 {
		t.Fatalf("CommitStatus called %d times", n)
	}
}

// secondAttempt pushes a regreen fix f1 of c on feature and makes CI fail on
// it with a log naming src/b.go only.
func secondAttempt(t *testing.T, tr *testRepo) string {
	t.Helper()
	tr.Git("checkout", "-q", "feature")
	f1 := fixCommit(t, tr.Dir, "lint-1")
	tr.Git("push", "-q", "origin", "feature")
	return f1
}

// On a second attempt the edit scope is the root's, not the files the new
// failure's log names, and the root's status is asked for when this process
// has not seen it.
func TestGetFailureSecondAttemptUsesTheRoot(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	c := tr.FailingCommit("feature")
	f1 := secondAttempt(t, tr)

	e := newTestEnv(t, tr)
	e.prov.fail(c, []ci.FailedStep{failedStep("lint-1", "lint", "Run golangci-lint run")}, lintLog)
	e.prov.fail(f1, []ci.FailedStep{failedStep("lint-5", "lint", "Run golangci-lint run")}, "src/b.go:1:1: also broken\nREADME.md\n")
	if _, err := e.svc.WaitForCI(context.Background(), f1); err != nil {
		t.Fatal(err)
	}
	got, err := e.svc.GetFailure(context.Background(), "lint-5")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Files, []string{"src/a.go"}) {
		t.Fatalf("files %q, want the root's", got.Files)
	}
	if !strings.Contains(got.Errors, "also broken") {
		t.Fatalf("errors %q", got.Errors)
	}
	if e.prov.StatusCalls(c) != 1 {
		t.Fatalf("root status asked %d times", e.prov.StatusCalls(c))
	}
	if got.Rules.AttemptsRemaining != 2 {
		t.Fatalf("attempts remaining %d, want 2 (one pushed attempt)", got.Rules.AttemptsRemaining)
	}

	// Rejections counted in the state file use up attempts too.
	if _, err := e.store.AddRejection(testRepoKey, c); err != nil {
		t.Fatal(err)
	}
	if _, err := e.store.AddRejection(testRepoKey, c); err != nil {
		t.Fatal(err)
	}
	got, err = e.svc.GetFailure(context.Background(), "lint-5")
	if err != nil {
		t.Fatal(err)
	}
	if got.Rules.AttemptsRemaining != 0 || !strings.Contains(got.Message, "No fix attempts remain") {
		t.Fatalf("result %+v", got)
	}
	if _, err := e.store.AddRejection(testRepoKey, c); err != nil { // over the limit
		t.Fatal(err)
	}
	got, err = e.svc.GetFailure(context.Background(), "lint-5")
	if err != nil || got.Rules.AttemptsRemaining != 0 {
		t.Fatalf("remaining %d, err %v; want 0, never negative", got.Rules.AttemptsRemaining, err)
	}
}

func TestGetFailureRootErrorsFailClosed(t *testing.T) {
	t.Parallel()
	cases := map[string]func(p *fakeProvider, root string){
		"root passed": func(p *fakeProvider, root string) {
			p.script(root, replyStatus(ci.StatusSuccess, root))
		},
		"root status error": func(p *fakeProvider, root string) {
			p.script(root, replyErr(errors.New("api down")))
		},
		"root log error": func(p *fakeProvider, root string) {
			p.fail(root, []ci.FailedStep{failedStep("lint-1", "lint", "Run golangci-lint run")})
			p.setLogErr("lint-1", errors.New("log gone"))
		},
		"root log for another commit": func(p *fakeProvider, root string) {
			p.script(root, replyStatus(ci.StatusFailure, root, failedStep("lint-1", "lint", "Run golangci-lint run")))
			p.setLog("lint-1", ci.StepLog{Step: failedStep("lint-1", "lint", "x"), Commit: strings.Repeat("b", 40)})
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tr := newTestRepo(t, defaultConfig)
			c := tr.FailingCommit("feature")
			f1 := secondAttempt(t, tr)
			e := newTestEnv(t, tr)
			setup(e.prov, c)
			e.prov.fail(f1, []ci.FailedStep{failedStep("lint-5", "lint", "Run golangci-lint run")}, lintLog)
			if _, err := e.svc.WaitForCI(context.Background(), f1); err != nil {
				t.Fatal(err)
			}
			if _, err := e.svc.GetFailure(context.Background(), "lint-5"); err == nil {
				t.Fatal("the edit scope was guessed")
			}
		})
	}
}

// The state file is writable by the agent: a claim pointing elsewhere is
// refused.
func TestGetFailureRefusesATamperedClaim(t *testing.T) {
	t.Parallel()
	type tamperFunc func(t *testing.T, tr *testRepo, c state.Claim, other string) state.Claim
	cases := map[string]tamperFunc{
		"workdir elsewhere": func(_ *testing.T, _ *testRepo, c state.Claim, other string) state.Claim {
			c.Workdir = other
			return c
		},
		"default branch": func(_ *testing.T, _ *testRepo, c state.Claim, _ string) state.Claim {
			c.Branch = "main"
			return c
		},
		"another branch": func(_ *testing.T, _ *testRepo, c state.Claim, _ string) state.Claim {
			c.Branch = "other"
			return c
		},
		// The tip check passes here; the in_place upstream check must not.
		"another branch at the same commit": func(_ *testing.T, tr *testRepo, c state.Claim, _ string) state.Claim {
			tr.Git("push", "-q", "origin", "feature:other")
			c.Branch = "other"
			return c
		},
		"unknown mode": func(_ *testing.T, _ *testRepo, c state.Claim, _ string) state.Claim {
			c.Mode = "anywhere"
			return c
		},
		"other remote": func(_ *testing.T, _ *testRepo, c state.Claim, _ string) state.Claim {
			c.Remote = "evil"
			return c
		},
	}
	for name, tamper := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tr := newTestRepo(t, defaultConfig)
			e, c, _ := failedEnv(t, tr)
			other := t.TempDir()
			runGit(t, other, "init", "-q")
			if err := e.store.Claim(testRepoKey, c, tamper(t, tr, e.claim(c), other)); err != nil {
				t.Fatal(err)
			}
			if _, err := e.svc.GetFailure(context.Background(), "lint-1"); err == nil {
				t.Fatal("tampered claim accepted")
			}
		})
	}
}

// A worktree replaced by a symlink to the developer's checkout (which is at
// the same commit) is refused.
func TestGetFailureRefusesASymlinkedWorkdir(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	c := tr.FailingCommit("feature")
	tr.Write("README.md", "dirty\n")
	e := newTestEnv(t, tr)
	e.prov.fail(c, []ci.FailedStep{failedStep("lint-1", "lint", "Run golangci-lint run")}, lintLog)
	wait, err := e.svc.WaitForCI(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(wait.Workdir); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(tr.Dir, wait.Workdir); err != nil {
		t.Skipf("cannot create symlinks here: %v", err)
	}
	if _, err := e.svc.GetFailure(context.Background(), "lint-1"); err == nil {
		t.Fatal("a symlinked workdir was accepted")
	}
}

// After a fix of c is pushed, failure IDs of c are stale: they would count
// attempts from c and miss the pushed fix.
func TestGetFailureRefusesAStaleFailureAfterAPushedFix(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	e, _, wait := failedEnv(t, tr)
	f1 := fixCommit(t, wait.Workdir, "lint-1")
	tr.Git("push", "-q", "origin", "feature")

	_, err := e.svc.GetFailure(context.Background(), "test-2")
	if err == nil || !strings.Contains(err.Error(), "no longer the tip") {
		t.Fatalf("stale failure: err = %v", err)
	}
	// The failure the pushed fix was for: resolve marks it already pushed
	// (SubmitFix's retry), GetFailure points at wait_for_ci.
	fc, err := e.svc.resolve(context.Background(), "lint-1")
	if err != nil {
		t.Fatal(err)
	}
	if fc.alreadyPushed != f1 {
		t.Fatalf("alreadyPushed %q, want %s", fc.alreadyPushed, f1)
	}
	_, err = e.svc.GetFailure(context.Background(), "lint-1")
	if err == nil || !strings.Contains(err.Error(), "already pushed") || !strings.Contains(err.Error(), f1) {
		t.Fatalf("pushed failure: err = %v", err)
	}
}

// An autofix commit not yet pushed leaves the remote tip at the failing
// commit, so the failure still resolves normally.
func TestGetFailureWithAnUnpushedFixCommit(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	e, _, wait := failedEnv(t, tr)
	runGit(t, wait.Workdir, "commit", "-q", "--allow-empty", "-m", "regreen: autofix lint\n\nRegreen-Fix: lint-1\nRegreen-Autofix: lint")
	fc, err := e.svc.resolve(context.Background(), "lint-1")
	if err != nil {
		t.Fatal(err)
	}
	if fc.alreadyPushed != "" {
		t.Fatalf("alreadyPushed %q", fc.alreadyPushed)
	}
	if _, err := e.svc.GetFailure(context.Background(), "test-2"); err != nil {
		t.Fatal(err)
	}
}

func TestFailureMessageQuotesFileNames(t *testing.T) {
	t.Parallel()
	msg := failureMessage(FailureResult{
		Fixable: true, Check: "lint", Command: "make lint", Workdir: "/w",
		Files: []string{"a.go", "evil\nname, b.go"},
		Rules: Rules{AttemptsRemaining: 1},
	})
	if strings.Contains(msg, "evil\n") || !strings.Contains(msg, `"evil\nname, b.go"`) || !strings.Contains(msg, `"a.go"`) {
		t.Fatalf("message %q", msg)
	}
}

func TestGetFailureLogsQuoteNames(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	c := tr.FailingCommit("feature")
	e := newTestEnv(t, tr)
	step := failedStep("lint-1", "lint\nINFO forged=1", "Run golangci-lint run")
	e.prov.fail(c, []ci.FailedStep{step}, lintLog)
	if _, err := e.svc.WaitForCI(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.GetFailure(context.Background(), "lint-1"); err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(e.logs.String(), "\n") {
		if strings.HasPrefix(line, "INFO forged") {
			t.Fatalf("log line forged through a job name:\n%s", e.logs.String())
		}
	}
}
