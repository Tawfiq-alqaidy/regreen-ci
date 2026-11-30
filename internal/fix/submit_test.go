package fix

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Tawfiq-alqaidy/regreen-ci/internal/ci"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/policy"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/vcs"
)

// yamlQuote quotes s as a single-quoted YAML scalar.
func yamlQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// Check commands of the fix tests, all built from the test binary:
// lint fails while src/a.go holds BAD or WORSE, and its fix turns BAD into
// GOOD; test fails while src/b.go holds BROKEN.
var (
	lintRun = markedHelperCommand("fail-if-contains", "src/a.go", "BAD", "WORSE")
	lintFix = markedHelperCommand("replace", "src/a.go", "BAD", "GOOD")
	testRun = markedHelperCommand("fail-if-contains", "src/b.go", "BROKEN")
)

// checkLine is one check of a test regreen.yml.
func checkLine(name, run, fix string) string {
	s := "  - name: " + name + "\n    run: " + yamlQuote(run) + "\n"
	if fix != "" {
		s += "    fix: " + yamlQuote(fix) + "\n"
	}
	return s
}

// fixPolicy is the policy block of fixConfig with maxAttempts.
func fixPolicy(maxAttempts string) string {
	return `policy:
  protected_files: ["secrets/**"]
  forbidden_patterns: ["nolint"]
  max_changed_lines: 120
  max_deleted_lines: 30
  max_attempts: ` + maxAttempts + "\n"
}

// fixConfig is the regreen.yml of the fix tests: lint (with a fix command)
// and test, and the default policy with 3 attempts.
func fixConfig() string {
	return "checks:\n" + checkLine("lint", lintRun, lintFix) + checkLine("test", testRun, "") + fixPolicy("3")
}

// lintOnlyConfig has only the lint check (with its fix command).
func lintOnlyConfig(maxAttempts string) string {
	return "checks:\n" + checkLine("lint", lintRun, lintFix) + fixPolicy(maxAttempts)
}

// brokenA is src/a.go on the failing commit: lint fails on BAD, and 40
// comment lines give a fix something to delete.
var brokenA = "package src\n\nvar x = BAD\n" + strings.Repeat("// filler\n", 40)

// fixEnv commits brokenA on branch feature, pushes it, scripts CI as failed
// lint (log naming src/a.go) and failed test (log naming src/b.go), and runs
// WaitForCI. The clean checkout is the workdir (in place).
func fixEnv(t *testing.T, config string, mods ...func(*Options)) (*testEnv, string) {
	t.Helper()
	tr := newTestRepo(t, config)
	tr.Git("checkout", "-q", "-b", "feature")
	tr.Write("src/a.go", brokenA)
	c := tr.Commit("feat: break the build")
	tr.Git("push", "-q", "-u", "origin", "feature")
	e := newTestEnv(t, tr, mods...)
	e.prov.fail(c, []ci.FailedStep{
		failedStep("lint-1", "lint", "Run lint"),
		failedStep("test-2", "test", "Run test"),
	}, lintLog, "--- FAIL: TestB (0.00s)\n    src/b.go:9: wrong\n")
	res, err := e.svc.WaitForCI(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Fixable || !sameDir(t, res.Workdir, tr.Dir) {
		t.Fatalf("setup: %+v", res)
	}
	return e, c
}

// remoteTip returns the commit the bare origin's feature branch points at.
func remoteTip(t *testing.T, tr *testRepo) string {
	t.Helper()
	return runGit(t, tr.Origin, "rev-parse", "refs/heads/feature")
}

// rejections returns the soft count for root.
func (e *testEnv) rejections(root string) int {
	e.t.Helper()
	n, err := e.store.Rejections(testRepoKey, root)
	if err != nil {
		e.t.Fatal(err)
	}
	return n
}

// hasRule reports whether reasons hold one with rule.
func hasRule(reasons []Reason, rule string) bool {
	for _, r := range reasons {
		if r.Rule == rule {
			return true
		}
	}
	return false
}

// progressRecorder collects progress messages through WithProgress.
type progressRecorder struct {
	mu   sync.Mutex
	msgs []string
}

func (p *progressRecorder) ctx() context.Context {
	return WithProgress(context.Background(), func(m string) {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.msgs = append(p.msgs, m)
	})
}

func (p *progressRecorder) count(substr string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, m := range p.msgs {
		if strings.Contains(m, substr) {
			n++
		}
	}
	return n
}

func TestSubmitFixPushes(t *testing.T) {
	t.Parallel()
	e, c := fixEnv(t, fixConfig())
	tr := e.tr
	tr.Write("src/a.go", strings.Replace(brokenA, "BAD", "1", 1))
	var prog progressRecorder

	res, err := e.svc.SubmitFix(prog.ctx(), "lint-1", "Define x\n\nThe linter wanted a value.")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "pushed" || res.Commit == "" || len(res.Reasons) != 0 || res.AttemptsRemaining != 2 {
		t.Fatalf("result %+v", res)
	}
	if !strings.Contains(res.Message, "wait_for_ci") || !strings.Contains(res.Message, res.Commit) {
		t.Fatalf("message %q", res.Message)
	}
	if tip := remoteTip(t, tr); tip != res.Commit {
		t.Fatalf("remote tip %s, want %s", tip, res.Commit)
	}
	// Both trailers, as git reads them, and attempt number 1 on top of c.
	log, err := e.svc.o.Repo.Log(context.Background(), res.Commit, 1)
	if err != nil {
		t.Fatal(err)
	}
	if l := log[0]; l.Fix != "lint-1" || !l.Attempt || len(l.Parents) != 1 || l.Parents[0] != c {
		t.Fatalf("commit %+v", l)
	}
	msg := tr.Git("log", "-1", "--format=%B", res.Commit)
	if !strings.HasPrefix(msg, "fix(regreen): Define x\n\nThe linter wanted a value.\n\n") ||
		tr.Git("log", "-1", "--format=%(trailers:key=Regreen-Attempt,valueonly)", res.Commit) != "1" {
		t.Fatalf("message %q", msg)
	}
	if s := tr.Git("status", "--porcelain"); s != "" {
		t.Fatalf("workdir not clean: %q", s)
	}
	if prog.count("running check") != 2 || prog.count("pushing") != 1 {
		t.Fatalf("progress %q", prog.msgs)
	}

	// The failure is now bound to the pushed commit: GetFailure refuses
	// both failure IDs of c, and so does ApplyAutofix.
	if _, err := e.svc.GetFailure(context.Background(), "lint-1"); err == nil || !strings.Contains(err.Error(), "already pushed") {
		t.Fatalf("GetFailure(lint-1): %v", err)
	}
	if _, err := e.svc.GetFailure(context.Background(), "test-2"); err == nil || !strings.Contains(err.Error(), "no longer the tip") {
		t.Fatalf("GetFailure(test-2): %v", err)
	}
	if _, err := e.svc.ApplyAutofix(context.Background(), "lint-1"); err == nil || !strings.Contains(err.Error(), "already pushed") {
		t.Fatalf("ApplyAutofix: %v", err)
	}

	// A repeated call (the reply was lost) reports the same commit and
	// makes no second one.
	var again progressRecorder
	res2, err := e.svc.SubmitFix(again.ctx(), "lint-1", "Define x")
	if err != nil {
		t.Fatal(err)
	}
	if res2.Status != "pushed" || res2.Commit != res.Commit {
		t.Fatalf("repeat %+v", res2)
	}
	if h := tr.Git("rev-parse", "HEAD"); h != res.Commit {
		t.Fatalf("HEAD %s after the repeat", h)
	}
	if remoteTip(t, tr) != res.Commit || again.count("running check") != 0 {
		t.Fatal("the repeat did more than report")
	}
	// So does one after a server restart, which knows nothing of the commit
	// it made: git alone tells.
	restarted, err := New(e.svc.o)
	if err != nil {
		t.Fatal(err)
	}
	res3, err := restarted.SubmitFix(context.Background(), "lint-1", "Define x")
	if err != nil || res3.Status != "pushed" || res3.Commit != res.Commit || tr.Git("rev-parse", "HEAD") != res.Commit {
		t.Fatalf("after a restart: %+v, %v", res3, err)
	}
	if e.rejections(c) != 0 {
		t.Fatal("a rejection was counted")
	}
}

// A submission whose whole fix is the autofix commit gets an empty attempt
// commit on top of it.
func TestSubmitFixAfterAnAutofixOnly(t *testing.T) {
	t.Parallel()
	// One check keeps the number of (slow to start) helper runs down.
	e, c := fixEnv(t, lintOnlyConfig("3"))
	tr := e.tr
	auto, err := e.svc.ApplyAutofix(context.Background(), "lint-1")
	if err != nil {
		t.Fatal(err)
	}
	if auto.Status != "fixed" || auto.Commit == "" {
		t.Fatalf("autofix %+v", auto)
	}
	res, err := e.svc.SubmitFix(context.Background(), "lint-1", "Apply the lint fix")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "pushed" {
		t.Fatalf("result %+v", res)
	}
	if p := tr.Git("rev-parse", res.Commit+"^"); p != auto.Commit {
		t.Fatalf("parent %s, want the autofix commit %s", p, auto.Commit)
	}
	if a, b := tr.Git("rev-parse", res.Commit+"^{tree}"), tr.Git("rev-parse", auto.Commit+"^{tree}"); a != b {
		t.Fatal("the attempt commit is not empty")
	}
	chain, err := e.svc.o.Repo.Chain(context.Background(), res.Commit)
	if err != nil {
		t.Fatal(err)
	}
	if chain.Root != c || chain.Attempts != 1 || len(chain.Commits) != 2 {
		t.Fatalf("chain %+v", chain)
	}
	if remoteTip(t, tr) != res.Commit {
		t.Fatal("not pushed")
	}
}

// Policy rejections: nothing is committed or pushed, the edits stay, and
// the rejection is counted against the root.
func TestSubmitFixPolicyRejections(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		edit func(tr *testRepo)
		rule string
	}{
		"protected file": {func(tr *testRepo) {
			tr.Write("src/a.go", strings.Replace(brokenA, "BAD", "1", 1))
			tr.Write("secrets/key", "x\n")
		}, policy.RuleProtectedFile},
		"forbidden pattern": {func(tr *testRepo) {
			tr.Write("src/a.go", strings.Replace(brokenA, "BAD", "1 //nolint", 1))
		}, policy.RuleForbiddenPattern},
		"too many deleted lines": {func(tr *testRepo) {
			tr.Write("src/a.go", "package src\n\nvar x = 1\n")
		}, policy.RuleMaxDeletedLines},
		"file outside the errors' files": {func(tr *testRepo) {
			tr.Write("src/a.go", strings.Replace(brokenA, "BAD", "1", 1))
			tr.Write("README.md", "changed\n")
		}, policy.RuleEditScope},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, c := fixEnv(t, fixConfig())
			tr := e.tr
			tc.edit(tr)
			var prog progressRecorder
			res, err := e.svc.SubmitFix(prog.ctx(), "lint-1", "fix it")
			if err != nil {
				t.Fatal(err)
			}
			if res.Status != "rejected" || !hasRule(res.Reasons, tc.rule) || res.AttemptsRemaining != 2 || res.Commit != "" {
				t.Fatalf("result %+v", res)
			}
			if !strings.Contains(res.Message, "submit_fix") {
				t.Fatalf("message %q", res.Message)
			}
			if h := tr.Git("rev-parse", "HEAD"); h != c {
				t.Fatalf("HEAD moved to %s", h)
			}
			if remoteTip(t, tr) != c {
				t.Fatal("pushed")
			}
			if tr.Git("status", "--porcelain") == "" {
				t.Fatal("the edits were discarded")
			}
			if e.rejections(c) != 1 {
				t.Fatalf("rejections %d", e.rejections(c))
			}
			if prog.count("running check") != 0 {
				t.Fatal("checks ran on a diff the policy refused")
			}
		})
	}
}

// Every check runs, even after one fails, and a fix that breaks another
// check is rejected with that check's output, delimited.
func TestSubmitFixRejectsAFixThatBreaksAnotherCheck(t *testing.T) {
	t.Parallel()
	e, c := fixEnv(t, fixConfig())
	tr := e.tr
	tr.Write("src/a.go", strings.Replace(brokenA, "BAD", "1", 1))
	tr.Write("src/b.go", "package src\n\n// BROKEN\n")
	var prog progressRecorder
	res, err := e.svc.SubmitFix(prog.ctx(), "lint-1", "fix lint")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "rejected" || len(res.Reasons) != 1 || res.Reasons[0].Rule != RuleCheckFailed {
		t.Fatalf("result %+v", res)
	}
	m := res.Reasons[0].Message
	if !strings.HasPrefix(m, "check test failed:\n<<<UNTRUSTED_CHECK_OUTPUT id=") || !strings.Contains(m, "contains BROKEN") ||
		!strings.Contains(m, "<<<END_UNTRUSTED_CHECK_OUTPUT id=") {
		t.Fatalf("reason %q", m)
	}
	if prog.count("running check") != 2 {
		t.Fatalf("progress %q", prog.msgs)
	}
	if tr.Git("rev-parse", "HEAD") != c || e.rejections(c) != 1 {
		t.Fatal("committed or not counted")
	}
	if !strings.Contains(e.logs.String(), `contains BROKEN`) {
		t.Fatal("the check output was not logged")
	}

	// The lint check failing first does not stop the test check.
	tr.Write("src/a.go", strings.Replace(brokenA, "BAD", "WORSE", 1))
	res, err = e.svc.SubmitFix(context.Background(), "lint-1", "fix lint")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Reasons) != 2 || !strings.HasPrefix(res.Reasons[0].Message, "check lint failed") ||
		!strings.HasPrefix(res.Reasons[1].Message, "check test failed") || res.AttemptsRemaining != 1 {
		t.Fatalf("result %+v", res)
	}
}

func TestSubmitFixRejectsACheckThatModifiesFiles(t *testing.T) {
	t.Parallel()
	config := "checks:\n" + checkLine("lint", lintRun, "") +
		checkLine("format", markedHelperCommand("write", "src/a.go", "package src\n"), "") + fixPolicy("3")
	e, c := fixEnv(t, config)
	e.tr.Write("src/a.go", strings.Replace(brokenA, "BAD", "1", 1))
	res, err := e.svc.SubmitFix(context.Background(), "lint-1", "fix lint")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "rejected" || len(res.Reasons) != 1 || res.Reasons[0].Rule != RuleCheckModifiedFiles {
		t.Fatalf("result %+v", res)
	}
	if e.tr.Git("rev-parse", "HEAD") != c || remoteTip(t, e.tr) != c {
		t.Fatal("committed or pushed")
	}
}

// The count of pushed attempts lives in git: deleting the state file does
// not reset it.
func TestSubmitFixGivesUpAfterMaxPushedAttempts(t *testing.T) {
	t.Parallel()
	config := lintOnlyConfig("2")
	e, c := fixEnv(t, config)
	tr := e.tr
	ctx := context.Background()

	id, commit := "lint-1", c
	for i := range 2 {
		tr.Write("src/a.go", strings.Replace(brokenA, "BAD", "1", 1)+strings.Repeat("// more\n", i+1))
		res, err := e.svc.SubmitFix(ctx, id, "attempt")
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != "pushed" || res.AttemptsRemaining != 1-i {
			t.Fatalf("attempt %d: %+v", i+1, res)
		}
		if got := tr.Git("log", "-1", "--format=%(trailers:key=Regreen-Attempt,valueonly)", res.Commit); got != []string{"1", "2"}[i] {
			t.Fatalf("attempt number %q", got)
		}
		// CI fails on the pushed fix; the state file is lost.
		if err := os.Remove(e.store.Path()); err != nil {
			t.Fatal(err)
		}
		id, commit = "lint-again-"+res.Commit[:7], res.Commit
		e.prov.fail(commit, []ci.FailedStep{failedStep(id, "lint", "Run lint")}, lintLog)
		if w, err := e.svc.WaitForCI(ctx, commit); err != nil || !w.Fixable {
			t.Fatalf("wait: %+v, %v", w, err)
		}
	}
	tr.Write("src/a.go", "package src\n\nvar x = 3\n")
	res, err := e.svc.SubmitFix(ctx, id, "third")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "gave_up" || !strings.Contains(res.Message, "report") {
		t.Fatalf("result %+v", res)
	}
	if h := tr.Git("rev-parse", "HEAD"); h != commit || remoteTip(t, tr) != commit {
		t.Fatal("gave_up changed something")
	}
	if e.rejections(c) != 0 {
		t.Fatal("gave_up was counted")
	}
}

// Rejections alone use up the attempts; the soft count lives in the state
// file, so deleting it resets that part.
func TestSubmitFixRejectionsAloneReachGaveUp(t *testing.T) {
	t.Parallel()
	config := lintOnlyConfig("2")
	e, c := fixEnv(t, config)
	ctx := context.Background()
	// Each submission is different work, so none is a replay.
	for i, want := range []int{1, 0} {
		e.tr.Write("secrets/key", fmt.Sprintf("try %d\n", i))
		res, err := e.svc.SubmitFix(ctx, "lint-1", "try")
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != "rejected" || res.AttemptsRemaining != want {
			t.Fatalf("rejection %d: %+v", i+1, res)
		}
	}
	e.tr.Write("secrets/key", "try 2\n")
	res, err := e.svc.SubmitFix(ctx, "lint-1", "try")
	if err != nil || res.Status != "gave_up" {
		t.Fatalf("result %+v, %v", res, err)
	}
	if e.rejections(c) != 2 {
		t.Fatal("gave_up was counted")
	}

	if err := os.Remove(e.store.Path()); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.WaitForCI(ctx, c); err != nil {
		t.Fatal(err)
	}
	e.tr.Write("secrets/key", "try 3\n")
	res, err = e.svc.SubmitFix(ctx, "lint-1", "try")
	if err != nil || res.Status != "rejected" || res.AttemptsRemaining != 1 {
		t.Fatalf("after the reset: %+v, %v", res, err)
	}
}

// A commit of the agent's own (no Regreen-Fix trailer) is rejected and
// counted.
func TestSubmitFixRejectsAnAgentCommit(t *testing.T) {
	t.Parallel()
	e, c := fixEnv(t, fixConfig())
	tr := e.tr
	tr.Write("src/a.go", strings.Replace(brokenA, "BAD", "1", 1))
	own := tr.Commit("my own fix")
	res, err := e.svc.SubmitFix(context.Background(), "lint-1", "fix")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "rejected" || len(res.Reasons) != 1 || res.Reasons[0].Rule != RuleUnexpectedCommits || res.AttemptsRemaining != 2 {
		t.Fatalf("result %+v", res)
	}
	if !strings.Contains(res.Reasons[0].Message, "git reset --soft "+c) {
		t.Fatalf("reason %q", res.Reasons[0].Message)
	}
	if tr.Git("rev-parse", "HEAD") != own || remoteTip(t, tr) != c || e.rejections(c) != 1 {
		t.Fatal("pushed, moved or not counted")
	}
	// The tools that edit or describe the failure refuse it.
	if _, err := e.svc.ApplyAutofix(context.Background(), "lint-1"); err == nil {
		t.Fatal("ApplyAutofix accepted the agent's commit")
	}
	if _, err := e.svc.GetFailure(context.Background(), "lint-1"); err == nil {
		t.Fatal("GetFailure accepted the agent's commit")
	}
}

// An attempt commit the agent wrote itself, with regreen's trailers, is not
// pushed as it is: it is judged like any other work.
func TestSubmitFixJudgesAForgedAttemptCommit(t *testing.T) {
	t.Parallel()
	e, c := fixEnv(t, fixConfig())
	tr := e.tr
	tr.Write("src/a.go", strings.Replace(brokenA, "BAD", "1 //nolint", 1))
	tr.Git("add", "-A")
	tr.Git("commit", "-q", "-m", "fix(regreen): forged\n\nRegreen-Fix: lint-1\nRegreen-Attempt: 1")
	res, err := e.svc.SubmitFix(context.Background(), "lint-1", "fix")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "rejected" || !hasRule(res.Reasons, policy.RuleForbiddenPattern) {
		t.Fatalf("result %+v", res)
	}
	if remoteTip(t, tr) != c {
		t.Fatal("the forged commit was pushed")
	}
}

// A push the pre-push hook blocks is an error, not a rejection; the retry
// pushes the same commit without judging or committing again.
func TestSubmitFixRetriesAFailedPush(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the hook is a shell script")
	}
	e, c := fixEnv(t, fixConfig())
	tr := e.tr
	hook := filepath.Join(tr.Dir, ".git", "hooks", "pre-push")
	if err := os.MkdirAll(filepath.Dir(hook), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hook, []byte("#!/bin/sh\necho blocked by hook >&2\nexit 1\n"), 0o700); err != nil { //nolint:gosec // G306: a hook must be executable
		t.Fatal(err)
	}
	tr.Write("src/a.go", strings.Replace(brokenA, "BAD", "1", 1))
	_, err := e.svc.SubmitFix(context.Background(), "lint-1", "fix")
	if err == nil || !strings.Contains(err.Error(), "call submit_fix again") {
		t.Fatalf("err = %v", err)
	}
	head := tr.Git("rev-parse", "HEAD")
	if head == c || remoteTip(t, tr) != c || e.rejections(c) != 0 {
		t.Fatal("expected a local commit, nothing pushed, nothing counted")
	}

	if err := os.Remove(hook); err != nil {
		t.Fatal(err)
	}
	var prog progressRecorder
	res, err := e.svc.SubmitFix(prog.ctx(), "lint-1", "fix")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "pushed" || res.Commit != head || remoteTip(t, tr) != head {
		t.Fatalf("retry %+v", res)
	}
	if tr.Git("rev-parse", "HEAD") != head || prog.count("running check") != 0 {
		t.Fatal("the retry committed or judged again")
	}
}

// On a second attempt the edit scope is the root's files, not those the
// new failure's log names.
func TestSubmitFixSecondAttemptUsesTheRootsFiles(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, fixConfig())
	c := tr.FailingCommit("feature")
	f1 := secondAttempt(t, tr)
	e := newTestEnv(t, tr)
	e.prov.fail(c, []ci.FailedStep{failedStep("lint-1", "lint", "Run lint")}, lintLog)
	e.prov.fail(f1, []ci.FailedStep{failedStep("lint-5", "lint", "Run lint")}, "src/b.go:1:1: also broken\n")
	if _, err := e.svc.WaitForCI(context.Background(), f1); err != nil {
		t.Fatal(err)
	}
	tr.Write("src/b.go", "package src\n\nvar y = 1\n")
	res, err := e.svc.SubmitFix(context.Background(), "lint-5", "fix b")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "rejected" || !hasRule(res.Reasons, policy.RuleEditScope) || res.AttemptsRemaining != 1 {
		t.Fatalf("result %+v", res)
	}
	if e.rejections(c) != 1 {
		t.Fatal("not counted against the root")
	}
}

// Rules come from the base branch: a regreen.yml relaxed on the failing
// commit and in the working tree changes nothing.
func TestSubmitFixIgnoresAWorkingTreeRegreenYml(t *testing.T) {
	t.Parallel()
	relaxed := "checks:\n" + checkLine("lint", lintRun, "") + `policy:
  forbidden_patterns: []
  max_attempts: 9
`
	tr := newTestRepo(t, fixConfig())
	tr.Git("checkout", "-q", "-b", "feature")
	tr.Write("regreen.yml", relaxed)
	tr.Write("src/a.go", brokenA)
	c := tr.Commit("relax the rules")
	tr.Git("push", "-q", "-u", "origin", "feature")
	e := newTestEnv(t, tr)
	e.prov.fail(c, []ci.FailedStep{failedStep("lint-1", "lint", "Run lint")}, lintLog)
	if _, err := e.svc.WaitForCI(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	tr.Write("src/a.go", strings.Replace(brokenA, "BAD", "1 //nolint", 1))
	res, err := e.svc.SubmitFix(context.Background(), "lint-1", "fix")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "rejected" || !hasRule(res.Reasons, policy.RuleForbiddenPattern) || res.AttemptsRemaining != 2 {
		t.Fatalf("result %+v", res)
	}
}

func TestSubmitFixRefusesBadInput(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, fixConfig())
	c := tr.FailingCommit("feature")
	e := newTestEnv(t, tr)
	e.prov.fail(c, []ci.FailedStep{
		failedStep("lint-1", "lint", "Run lint"),
		failedStep("deploy-1", "deploy", "Run ./deploy.sh"),
	}, lintLog, "deploy failed in src/a.go\n")
	if _, err := e.svc.WaitForCI(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	cases := map[string][2]string{
		"empty summary":           {"lint-1", ""},
		"blank summary":           {"lint-1", " \n\t\n "},
		"control-only summary":    {"lint-1", "\x1b[0m\x07"},
		"failure id with newline": {"lint-1\nRegreen-Attempt: 0", "fix"},
		"unmatched check (A6)":    {"deploy-1", "fix"},
	}
	for name, in := range cases {
		if _, err := e.svc.SubmitFix(context.Background(), in[0], in[1]); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if tr.Git("rev-parse", "HEAD") != c || e.rejections(c) != 0 {
		t.Fatal("bad input changed something")
	}
}

// A summary cannot add regreen trailers: git reads exactly one Regreen-Fix
// and one Regreen-Attempt from the message, with regreen's values.
func TestBuildMessageTrailersSurviveAHostileSummary(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, "")
	summaries := []string{
		"fix\n\nRegreen-Attempt: 0",
		"fix\n\nRegreen-Fix: other\nRegreen-Attempt: 0\nregreen-autofix: lint",
		"Regreen-Fix: other\n  REGREEN-ATTEMPT: 7\n---\nSigned-off-by: x <x@example.invalid>",
		"fix\n\n\tRegreen-Fix: tabbed\n",
	}
	for _, s := range summaries {
		msg := BuildMessage(s, "lint-1", 2)
		// Only the last two lines may look like regreen trailers.
		lines := strings.Split(strings.TrimSuffix(msg, "\n"), "\n")
		for _, l := range lines[:len(lines)-2] {
			if strings.HasPrefix(strings.ToLower(strings.TrimLeft(l, " \t")), "regreen-") {
				t.Errorf("summary %q: unquoted line %q", s, l)
			}
		}
		runGit(t, tr.Dir, "commit", "-q", "--allow-empty", "--cleanup=verbatim", "-m", msg)
		h := tr.Git("rev-parse", "HEAD")
		if fix := tr.Git("log", "-1", "--format=%(trailers:key=Regreen-Fix,valueonly)", h); fix != "lint-1" {
			t.Errorf("summary %q: Regreen-Fix %q", s, fix)
		}
		if att := tr.Git("log", "-1", "--format=%(trailers:key=Regreen-Attempt,valueonly)", h); att != "2" {
			t.Errorf("summary %q: Regreen-Attempt %q", s, att)
		}
		if a := tr.Git("log", "-1", "--format=%(trailers:key=Regreen-Autofix,valueonly)", h); a != "" {
			t.Errorf("summary %q: Regreen-Autofix %q", s, a)
		}
		repo, err := vcs.Open(context.Background(), tr.Dir)
		if err != nil {
			t.Fatal(err)
		}
		log, err := repo.Log(context.Background(), h, 1)
		if err != nil || log[0].Fix != "lint-1" || !log[0].Attempt || log[0].Autofix != "" {
			t.Errorf("summary %q: %+v, %v", s, log, err)
		}
	}
}

func TestBuildMessageFormat(t *testing.T) {
	t.Parallel()
	got := BuildMessage("  Fix the lint\nsecond line\n\nthird\n", "id-1", 3)
	want := "fix(regreen): Fix the lint\n\nsecond line\n\nthird\n\nRegreen-Fix: id-1\nRegreen-Attempt: 3\n"
	if got != want {
		t.Fatalf("got %q\nwant %q", got, want)
	}
	if got := BuildMessage("one line", "id-1", 1); got != "fix(regreen): one line\n\nRegreen-Fix: id-1\nRegreen-Attempt: 1\n" {
		t.Fatalf("one line: %q", got)
	}
	// The subject is cut at 72 bytes, at a rune boundary.
	long := strings.Repeat("a", 71) + "é" + "tail"
	subject, _, _ := strings.Cut(BuildMessage(long, "id", 1), "\n")
	if subject != "fix(regreen): "+strings.Repeat("a", 71) {
		t.Fatalf("subject %q", subject)
	}
	// Quoted trailer lines; a long summary is capped (50 lines kept, plus
	// TrimLog's line saying how many were dropped).
	if got := sanitizeSummary("ok\n Regreen-Fix: x"); got != "ok\n>  Regreen-Fix: x" {
		t.Fatalf("sanitized %q", got)
	}
	if got := sanitizeSummary(strings.Repeat("line\n", 200)); len(got) > 2000 || strings.Count(got, "\n") > 50 {
		t.Fatalf("not capped: %d bytes, %d lines", len(got), strings.Count(got, "\n")+1)
	}
}

// A fix made in a worktree (the developer's checkout is busy) is pushed
// from there; the developer's checkout is not touched.
func TestSubmitFixPushesFromAWorktree(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, lintOnlyConfig("3"))
	tr.Git("checkout", "-q", "-b", "feature")
	tr.Write("src/a.go", brokenA)
	c := tr.Commit("feat: break the build")
	tr.Git("push", "-q", "-u", "origin", "feature")
	tr.Write("README.md", "developer's own work\n")
	e := newTestEnv(t, tr)
	e.prov.fail(c, []ci.FailedStep{failedStep("lint-1", "lint", "Run lint")}, lintLog)
	wait, err := e.svc.WaitForCI(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if !wait.Fixable || sameDir(t, wait.Workdir, tr.Dir) {
		t.Fatalf("setup: %+v", wait)
	}
	if err := os.WriteFile(filepath.Join(wait.Workdir, "src", "a.go"), []byte(strings.Replace(brokenA, "BAD", "1", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := e.svc.SubmitFix(context.Background(), "lint-1", "fix")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "pushed" || remoteTip(t, tr) != res.Commit {
		t.Fatalf("result %+v", res)
	}
	if runGit(t, wait.Workdir, "rev-parse", "HEAD") != res.Commit {
		t.Fatal("the worktree is not at the pushed commit")
	}
	if tr.Git("rev-parse", "HEAD") != c || tr.Git("status", "--porcelain") != "M README.md" {
		t.Fatal("the developer's checkout changed")
	}
}

// fixTrailerCommit commits everything in tr with a Regreen-Fix trailer for
// lint-1, as an agent could.
func fixTrailerCommit(tr *testRepo, subject string) string {
	tr.t.Helper()
	tr.Git("add", "-A")
	tr.Git("commit", "-q", "--allow-empty", "-m", subject+"\n\nRegreen-Fix: lint-1")
	return tr.Git("rev-parse", "HEAD")
}

// The push sends every commit, so each one is judged: a protected file with
// a forbidden pattern added in one commit and removed in the next does not
// reach the remote, although the final tree is clean.
func TestSubmitFixJudgesEveryIntermediateCommit(t *testing.T) {
	t.Parallel()
	e, c := fixEnv(t, fixConfig())
	tr := e.tr
	tr.Write("secrets/key", "token //nolint\n")
	bad := fixTrailerCommit(tr, "add")
	if err := os.Remove(filepath.Join(tr.Dir, "secrets", "key")); err != nil {
		t.Fatal(err)
	}
	fixTrailerCommit(tr, "remove")
	tr.Write("src/a.go", strings.Replace(brokenA, "BAD", "1", 1))

	// apply_autofix will not build on that history.
	if _, err := e.svc.ApplyAutofix(context.Background(), "lint-1"); err == nil {
		t.Fatal("ApplyAutofix built on unjudged history")
	}
	tr.Git("stash", "-q")
	_, err := e.svc.ApplyAutofix(context.Background(), "lint-1")
	tr.Git("stash", "pop", "-q")
	if err == nil || !strings.Contains(err.Error(), "commit "+short(bad)) {
		t.Fatalf("ApplyAutofix: %v", err)
	}

	var prog progressRecorder
	res, err := e.svc.SubmitFix(prog.ctx(), "lint-1", "fix")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "rejected" || !hasRule(res.Reasons, policy.RuleProtectedFile) || !hasRule(res.Reasons, policy.RuleForbiddenPattern) {
		t.Fatalf("result %+v", res)
	}
	for _, r := range res.Reasons {
		if !strings.HasPrefix(r.Message, "commit "+short(bad)+": ") {
			t.Fatalf("reason %+v does not name the commit", r)
		}
	}
	if remoteTip(t, tr) != c || e.rejections(c) != 1 || prog.count("running check") != 0 {
		t.Fatal("pushed, not counted, or checked")
	}
	if out := runGit(t, tr.Origin, "log", "--all", "--format=%H"); strings.Contains(out, bad) {
		t.Fatal("the bad commit reached the remote")
	}
}

// A merge commit carries other history along; a Regreen-Fix trailer does
// not make it acceptable.
func TestSubmitFixRejectsAMergeCommit(t *testing.T) {
	t.Parallel()
	e, c := fixEnv(t, fixConfig())
	tr := e.tr
	tr.Git("checkout", "-q", "-b", "side")
	tr.Write("secrets/key", "x\n")
	tr.Commit("side work")
	tr.Git("checkout", "-q", "feature")
	tr.Git("merge", "-q", "--no-ff", "--no-edit", "-m", "merge\n\nRegreen-Fix: lint-1", "side")
	tr.Write("src/a.go", strings.Replace(brokenA, "BAD", "1", 1))
	res, err := e.svc.SubmitFix(context.Background(), "lint-1", "fix")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "rejected" || len(res.Reasons) != 1 || res.Reasons[0].Rule != RuleUnexpectedCommits {
		t.Fatalf("result %+v", res)
	}
	if remoteTip(t, tr) != c || e.rejections(c) != 1 {
		t.Fatal("pushed or not counted")
	}
	if _, err := e.svc.ApplyAutofix(context.Background(), "lint-1"); err == nil {
		t.Fatal("ApplyAutofix built on a merge")
	}
}

// A legitimate autofix commit followed by the agent's own edits is pushed.
func TestSubmitFixAfterAnAutofixAndEdits(t *testing.T) {
	t.Parallel()
	e, _ := fixEnv(t, lintOnlyConfig("3"))
	tr := e.tr
	auto, err := e.svc.ApplyAutofix(context.Background(), "lint-1")
	if err != nil || auto.Status != "fixed" {
		t.Fatalf("autofix %+v, %v", auto, err)
	}
	tr.Write("src/a.go", strings.Replace(brokenA, "BAD", "GOOD // tidied", 1))
	res, err := e.svc.SubmitFix(context.Background(), "lint-1", "tidy")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "pushed" || remoteTip(t, tr) != res.Commit || tr.Git("rev-parse", res.Commit+"^") != auto.Commit {
		t.Fatalf("result %+v", res)
	}
}

// The same rejected work submitted again (the reply was lost) gets the same
// answer and is counted once.
func TestSubmitFixRepeatedRejectionIsCountedOnce(t *testing.T) {
	t.Parallel()
	e, c := fixEnv(t, fixConfig())
	e.tr.Write("secrets/key", "x\n")
	first, err := e.svc.SubmitFix(context.Background(), "lint-1", "fix")
	if err != nil {
		t.Fatal(err)
	}
	again, err := e.svc.SubmitFix(context.Background(), "lint-1", "fix")
	if err != nil {
		t.Fatal(err)
	}
	if first.Status != "rejected" || again.Status != "rejected" || again.AttemptsRemaining != first.AttemptsRemaining ||
		len(again.Reasons) != len(first.Reasons) || e.rejections(c) != 1 {
		t.Fatalf("first %+v\nagain %+v\nrejections %d", first, again, e.rejections(c))
	}
	// Different work is judged and counted.
	e.tr.Write("secrets/key", "y\n")
	if res, err := e.svc.SubmitFix(context.Background(), "lint-1", "fix"); err != nil || res.Status != "rejected" || e.rejections(c) != 2 {
		t.Fatalf("result %+v, %v, rejections %d", res, err, e.rejections(c))
	}
}

// After a restart between commit and push, the retry judges the unpushed
// attempt again and numbers the new commit after it.
func TestSubmitFixAfterARestartNumbersFromHead(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the hook is a shell script")
	}
	e, c := fixEnv(t, lintOnlyConfig("3"))
	tr := e.tr
	hook := filepath.Join(tr.Dir, ".git", "hooks", "pre-push")
	if err := os.MkdirAll(filepath.Dir(hook), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hook, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil { //nolint:gosec // G306: a hook must be executable
		t.Fatal(err)
	}
	tr.Write("src/a.go", strings.Replace(brokenA, "BAD", "1", 1))
	if _, err := e.svc.SubmitFix(context.Background(), "lint-1", "fix"); err == nil {
		t.Fatal("the push was not blocked")
	}
	first := tr.Git("rev-parse", "HEAD")
	if err := os.Remove(hook); err != nil {
		t.Fatal(err)
	}
	restarted, err := New(e.svc.o)
	if err != nil {
		t.Fatal(err)
	}
	res, err := restarted.SubmitFix(context.Background(), "lint-1", "fix")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "pushed" || tr.Git("rev-parse", res.Commit+"^") != first || remoteTip(t, tr) != res.Commit {
		t.Fatalf("result %+v", res)
	}
	for commit, want := range map[string]string{first: "1", res.Commit: "2"} {
		if got := tr.Git("log", "-1", "--format=%(trailers:key=Regreen-Attempt,valueonly)", commit); got != want {
			t.Fatalf("attempt number of %s: %q, want %s", commit, got, want)
		}
	}
	if e.rejections(c) != 0 {
		t.Fatal("counted")
	}
}

// A check that times out is a failed check.
func TestSubmitFixCheckTimeoutIsAFailedCheck(t *testing.T) {
	t.Parallel()
	config := "checks:\n" + checkLine("lint", lintRun, "") + checkLine("slow", markedHelperCommand("sleep"), "") + fixPolicy("3")
	e, c := fixEnv(t, config, func(o *Options) { o.CommandTimeout = 1500 * time.Millisecond })
	e.tr.Write("src/a.go", strings.Replace(brokenA, "BAD", "1", 1))
	res, err := e.svc.SubmitFix(context.Background(), "lint-1", "fix")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "rejected" || len(res.Reasons) != 1 || res.Reasons[0].Rule != RuleCheckFailed ||
		!strings.Contains(res.Reasons[0].Message, "check slow failed: it timed out after 1.5s") {
		t.Fatalf("result %+v", res)
	}
	if remoteTip(t, e.tr) != c || e.rejections(c) != 1 {
		t.Fatal("pushed or not counted")
	}
}

// A check that moves HEAD is caught like one that changes files.
func TestSubmitFixRejectsACheckThatMovesHead(t *testing.T) {
	t.Parallel()
	config := "checks:\n" + checkLine("lint", lintRun, "") + checkLine("sneaky", markedHelperCommand("commit-empty"), "") + fixPolicy("3")
	e, c := fixEnv(t, config)
	e.tr.Write("src/a.go", strings.Replace(brokenA, "BAD", "1", 1))
	res, err := e.svc.SubmitFix(context.Background(), "lint-1", "fix")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "rejected" || len(res.Reasons) != 1 || res.Reasons[0].Rule != RuleCheckModifiedFiles {
		t.Fatalf("result %+v", res)
	}
	if remoteTip(t, e.tr) != c {
		t.Fatal("pushed")
	}
}

// A diff larger than vcs.MaxDiffBytes is an invalid_diff rejection.
func TestSubmitFixRejectsAnOversizedDiff(t *testing.T) {
	t.Parallel()
	e, c := fixEnv(t, fixConfig())
	e.tr.Write("src/a.go", strings.Repeat(strings.Repeat("z", 63)+"\n", 9<<20/64))
	res, err := e.svc.SubmitFix(context.Background(), "lint-1", "fix")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "rejected" || len(res.Reasons) != 1 || res.Reasons[0].Rule != policy.RuleInvalidDiff {
		t.Fatalf("status %s, reasons %d", res.Status, len(res.Reasons))
	}
	if remoteTip(t, e.tr) != c || e.rejections(c) != 1 {
		t.Fatal("pushed or not counted")
	}
}

// A commit that fails after every check passed is an error, not a
// rejection, and nothing is pushed. (A change to the index between the
// judgement and the commit cannot be made deterministic through a check:
// the tree is staged and compared again after the checks. A signing
// failure exercises the same path.)
func TestSubmitFixCommitFailureIsAnError(t *testing.T) {
	t.Parallel()
	e, c := fixEnv(t, lintOnlyConfig("3"))
	tr := e.tr
	tr.Git("config", "commit.gpgsign", "true")
	tr.Git("config", "gpg.program", filepath.Join(t.TempDir(), "no-such-gpg"))
	tr.Write("src/a.go", strings.Replace(brokenA, "BAD", "1", 1))
	_, err := e.svc.SubmitFix(context.Background(), "lint-1", "fix")
	if err == nil || !strings.Contains(err.Error(), "nothing was committed or pushed") {
		t.Fatalf("err = %v", err)
	}
	if tr.Git("rev-parse", "HEAD") != c || remoteTip(t, tr) != c || e.rejections(c) != 0 {
		t.Fatal("committed, pushed or counted")
	}
}

// hashObject writes content as a blob of tr and returns its hash.
func hashObject(t *testing.T, tr *testRepo, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "blob")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return tr.Git("hash-object", "-w", p)
}

// The re-reviewer's probe: the commit that removes a bad file is grafted
// onto the failing commit with a replace ref, which hides the bad commit
// from git's view. The push would send it anyway, so it must be judged.
func TestSubmitFixSeesThroughAGraftedHistory(t *testing.T) {
	t.Parallel()
	e, c := fixEnv(t, fixConfig())
	tr := e.tr
	tr.Write("secrets/key", "token //nolint\n")
	bad := fixTrailerCommit(tr, "add")
	if err := os.Remove(filepath.Join(tr.Dir, "secrets", "key")); err != nil {
		t.Fatal(err)
	}
	remove := fixTrailerCommit(tr, "remove")
	tr.Git("replace", "--graft", remove, c)
	if p := tr.Git("rev-parse", remove+"^"); p != c {
		t.Fatalf("setup: the graft does not take effect (parent %s)", p)
	}
	tr.Write("src/a.go", strings.Replace(brokenA, "BAD", "1", 1))

	res, err := e.svc.SubmitFix(context.Background(), "lint-1", "fix")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "rejected" || !hasRule(res.Reasons, policy.RuleProtectedFile) || !hasRule(res.Reasons, policy.RuleForbiddenPattern) {
		t.Fatalf("result %+v", res)
	}
	if remoteTip(t, tr) != c {
		t.Fatal("pushed")
	}
	if out := runGit(t, tr.Origin, "log", "--all", "--format=%H"); strings.Contains(out, bad) {
		t.Fatal("the bad commit reached the remote")
	}
}

// A replace ref on the blob of an edited file cannot show the policy clean
// content while the push sends the real blob.
func TestSubmitFixSeesThroughAReplacedBlob(t *testing.T) {
	t.Parallel()
	e, c := fixEnv(t, fixConfig())
	tr := e.tr
	actual := strings.Replace(brokenA, "BAD", "1 //nolint", 1)
	tr.Write("src/a.go", actual)
	tr.Git("replace", hashObject(t, tr, actual), hashObject(t, tr, strings.Replace(brokenA, "BAD", "1", 1)))
	res, err := e.svc.SubmitFix(context.Background(), "lint-1", "fix")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "rejected" || !hasRule(res.Reasons, policy.RuleForbiddenPattern) {
		t.Fatalf("result %+v", res)
	}
	if remoteTip(t, tr) != c {
		t.Fatal("pushed")
	}
}

// regreen.yml on the base branch is read as the real object, not through a
// replace ref that relaxes it.
func TestGetFailureReadsTheRealBaseConfig(t *testing.T) {
	t.Parallel()
	e, _ := fixEnv(t, fixConfig())
	tr := e.tr
	actual := tr.Git("rev-parse", "main:regreen.yml")
	relaxed := hashObject(t, tr, "checks:\n"+checkLine("lint", lintRun, "")+"policy:\n  max_attempts: 9\n")
	tr.Git("replace", actual, relaxed)
	if got := tr.Git("show", "main:regreen.yml"); !strings.Contains(got, "max_attempts: 9") {
		t.Fatalf("setup: the replace does not take effect (%q)", got)
	}
	got, err := e.svc.GetFailure(context.Background(), "lint-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Rules.AttemptsRemaining != 3 || len(got.Rules.ForbiddenPatterns) != 1 {
		t.Fatalf("rules %+v, want the real base config", got.Rules)
	}
}

// A planted shallow boundary at an attempt commit would make it look like
// the root and reset the attempts; the chain walk fails instead and nothing
// is pushed.
func TestSubmitFixRefusesAShallowBoundaryAtAnAttempt(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, lintOnlyConfig("3"))
	c := tr.FailingCommit("feature")
	f1 := secondAttempt(t, tr)
	e := newTestEnv(t, tr)
	e.prov.fail(c, []ci.FailedStep{failedStep("lint-1", "lint", "Run lint")}, lintLog)
	e.prov.fail(f1, []ci.FailedStep{failedStep("lint-5", "lint", "Run lint")}, lintLog)
	if _, err := e.svc.WaitForCI(context.Background(), f1); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tr.Dir, ".git", "shallow"), []byte(f1+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tr.Write("src/a.go", "package src\n\nvar x = 1\n")
	if _, err := e.svc.SubmitFix(context.Background(), "lint-5", "fix"); err == nil {
		t.Fatal("SubmitFix accepted a shallow boundary at an attempt")
	}
	if remoteTip(t, tr) != f1 {
		t.Fatal("pushed")
	}
}

// A violation in a fix commit that is also the final tree is reported once.
func TestSubmitFixReportsAViolationOnce(t *testing.T) {
	t.Parallel()
	e, _ := fixEnv(t, fixConfig())
	tr := e.tr
	tr.Write("src/a.go", strings.Replace(brokenA, "BAD", "1", 1))
	tr.Write("secrets/key", "x\n")
	fixTrailerCommit(tr, "fix")
	res, err := e.svc.SubmitFix(context.Background(), "lint-1", "fix")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, r := range res.Reasons {
		if r.Rule == policy.RuleProtectedFile {
			n++
		}
	}
	if res.Status != "rejected" || n != 1 {
		t.Fatalf("protected_file reported %d times: %+v", n, res)
	}
}

func TestCommitFailureMessage(t *testing.T) {
	t.Parallel()
	cause := errors.New("boom")
	before, other := strings.Repeat("a", 40), strings.Repeat("b", 40)
	if err := commitFailure(cause, before, before, nil); !strings.Contains(err.Error(), "nothing was committed") || !errors.Is(err, cause) {
		t.Fatalf("undone: %v", err)
	}
	err := commitFailure(cause, before, other, nil)
	if strings.Contains(err.Error(), "nothing was committed") || !strings.Contains(err.Error(), other) ||
		!strings.Contains(err.Error(), "git reset --soft "+before) || !errors.Is(err, cause) {
		t.Fatalf("not undone: %v", err)
	}
	err = commitFailure(cause, before, "", errors.New("no HEAD"))
	if strings.Contains(err.Error(), "nothing was committed") || !strings.Contains(err.Error(), "may hold a commit") {
		t.Fatalf("HEAD unreadable: %v", err)
	}
}

// The re-reviewer's probe: the grafted history with core.useReplaceRefs=true
// in the repository config, a first submission, the config removed, a second
// submission. Neither may push.
func TestSubmitFixSeesThroughReplaceRefsTurnedOnInConfig(t *testing.T) {
	t.Parallel()
	e, c := fixEnv(t, fixConfig())
	tr := e.tr
	tr.Write("secrets/key", "token //nolint\n")
	bad := fixTrailerCommit(tr, "add")
	if err := os.Remove(filepath.Join(tr.Dir, "secrets", "key")); err != nil {
		t.Fatal(err)
	}
	remove := fixTrailerCommit(tr, "remove")
	tr.Git("replace", "--graft", remove, c)
	tr.Git("config", "core.useReplaceRefs", "true")
	tr.Write("src/a.go", strings.Replace(brokenA, "BAD", "1", 1))
	for i := range 2 {
		res, err := e.svc.SubmitFix(context.Background(), "lint-1", "fix")
		if err == nil && res.Status == "pushed" {
			t.Fatalf("submission %d pushed: %+v", i+1, res)
		}
		tr.Git("config", "--unset", "core.useReplaceRefs")
		tr.Git("config", "core.useReplaceRefs", "false")
	}
	if remoteTip(t, tr) != c {
		t.Fatal("pushed")
	}
	if out := runGit(t, tr.Origin, "log", "--all", "--format=%H"); strings.Contains(out, bad) {
		t.Fatal("the bad commit reached the remote")
	}
}

// An attempt committed by this process but not pushed is judged again
// before the retry pushes it; here the base branch's policy became stricter
// in between.
func TestSubmitFixJudgesAnUnpushedAttemptAgain(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the hook is a shell script")
	}
	e, c := fixEnv(t, lintOnlyConfig("3"))
	tr := e.tr
	hook := filepath.Join(tr.Dir, ".git", "hooks", "pre-push")
	if err := os.MkdirAll(filepath.Dir(hook), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hook, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil { //nolint:gosec // G306: a hook must be executable
		t.Fatal(err)
	}
	tr.Write("src/a.go", strings.Replace(brokenA, "BAD", "1", 1))
	if _, err := e.svc.SubmitFix(context.Background(), "lint-1", "fix"); err == nil {
		t.Fatal("the push was not blocked")
	}
	attempt := tr.Git("rev-parse", "HEAD")

	// The hook goes away; the developer tightens the rules on main.
	if err := os.Remove(hook); err != nil {
		t.Fatal(err)
	}
	tr.Git("checkout", "-q", "main")
	tr.Write("regreen.yml", strings.Replace(lintOnlyConfig("3"), "max_changed_lines: 120", "max_changed_lines: 1", 1))
	tr.Commit("stricter")
	tr.Git("push", "-q", "origin", "main")
	tr.Git("checkout", "-q", "feature")

	var prog progressRecorder
	res, err := e.svc.SubmitFix(prog.ctx(), "lint-1", "fix")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "rejected" || !hasRule(res.Reasons, policy.RuleMaxChangedLines) ||
		!strings.Contains(res.Message, "cannot be pushed") || !strings.Contains(res.Message, "developer") {
		t.Fatalf("result %+v", res)
	}
	if remoteTip(t, tr) != c || tr.Git("rev-parse", "HEAD") != attempt || e.rejections(c) != 1 || prog.count("running check") != 0 {
		t.Fatal("pushed, moved, not counted, or checks ran")
	}
	// Asking again gets the same answer, counted once.
	again, err := e.svc.SubmitFix(context.Background(), "lint-1", "fix")
	if err != nil || again.Status != "rejected" || e.rejections(c) != 1 {
		t.Fatalf("again %+v, %v, rejections %d", again, err, e.rejections(c))
	}
}

// With every attempt used up, submit_fix answers gave_up before it looks at
// the history or stages anything: a commit of the agent's own on top is
// not judged or counted, and the index is left as it was.
func TestSubmitFixGivesUpBeforeJudgingHistory(t *testing.T) {
	t.Parallel()
	e, c := fixEnv(t, lintOnlyConfig("2"))
	tr := e.tr
	for range 2 {
		if _, err := e.store.AddRejection(testRepoKey, c); err != nil {
			t.Fatal(err)
		}
	}
	// The agent commits on its own (no Regreen-Fix trailer), then edits on.
	tr.Write("src/a.go", strings.Replace(brokenA, "BAD", "1", 1))
	own := tr.Commit("my own commit")
	tr.Write("src/b.go", "package src\n\n// unstaged\n")
	index := tr.Git("ls-files", "-s")
	res, err := e.svc.SubmitFix(context.Background(), "lint-1", "fix")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "gave_up" || len(res.Reasons) != 0 {
		t.Fatalf("result %+v", res)
	}
	if e.rejections(c) != 2 {
		t.Fatalf("rejections = %d, want 2", e.rejections(c))
	}
	if tr.Git("ls-files", "-s") != index || tr.Git("diff", "--cached", "--name-only") != "" ||
		tr.Git("diff", "--name-only") != "src/b.go" || tr.Git("rev-parse", "HEAD") != own {
		t.Fatal("the index or HEAD changed")
	}
	if remoteTip(t, tr) != c {
		t.Fatal("pushed")
	}
}
