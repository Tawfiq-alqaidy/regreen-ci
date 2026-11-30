package fix

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Tawfiq-alqaidy/regreen-ci/internal/ci"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/policy"
)

func TestApplyAutofixFixed(t *testing.T) {
	t.Parallel()
	e, c := fixEnv(t, fixConfig())
	tr := e.tr
	var prog progressRecorder
	res, err := e.svc.ApplyAutofix(prog.ctx(), "lint-1")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "fixed" || res.Check != "lint" || res.Commit == "" || res.RemainingErrors != "" || !sameDir(t, res.Workdir, tr.Dir) {
		t.Fatalf("result %+v", res)
	}
	if !strings.Contains(res.Message, "submit_fix") {
		t.Fatalf("message %q", res.Message)
	}
	if h := tr.Git("rev-parse", "HEAD"); h != res.Commit || tr.Git("rev-parse", "HEAD^") != c {
		t.Fatalf("HEAD %s", h)
	}
	log, err := e.svc.o.Repo.Log(context.Background(), res.Commit, 1)
	if err != nil {
		t.Fatal(err)
	}
	if l := log[0]; l.Fix != "lint-1" || l.Autofix != "lint" || l.Attempt {
		t.Fatalf("trailers %+v", l)
	}
	if subj := tr.Git("log", "-1", "--format=%s"); subj != "regreen: autofix lint" {
		t.Fatalf("subject %q", subj)
	}
	if !strings.Contains(tr.Git("show", "HEAD:src/a.go"), "var x = GOOD") {
		t.Fatal("the fix is not in the commit")
	}
	if s := tr.Git("status", "--porcelain"); s != "" || remoteTip(t, tr) != c {
		t.Fatalf("status %q, or pushed", s)
	}
	if prog.count("fix command") != 1 || prog.count("re-running check") != 1 {
		t.Fatalf("progress %q", prog.msgs)
	}
	if e.rejections(c) != 0 {
		t.Fatal("counted as an attempt")
	}
}

func TestApplyAutofixPartiallyFixed(t *testing.T) {
	t.Parallel()
	e, _ := fixEnv(t, fixConfig())
	e.tr.Write("src/a.go", strings.Replace(brokenA, "var x = BAD", "var x = BAD\nvar y = WORSE", 1))
	e.tr.Commit("more breakage")
	// The claim's HEAD must be the failing commit or a fix of it; start
	// over from the new commit.
	c := e.tr.Git("rev-parse", "HEAD")
	e.tr.Git("push", "-q", "origin", "feature")
	e.prov.fail(c, []ci.FailedStep{failedStep("lint-3", "lint", "Run lint")}, lintLog)
	if _, err := e.svc.WaitForCI(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	res, err := e.svc.ApplyAutofix(context.Background(), "lint-3")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "partially_fixed" || res.Commit == "" || !strings.Contains(res.RemainingErrors, "contains WORSE") ||
		strings.Contains(res.RemainingErrors, "contains BAD") {
		t.Fatalf("result %+v", res)
	}
	if !strings.Contains(res.Message, "edit") || !strings.Contains(res.Message, "submit_fix") {
		t.Fatalf("message %q", res.Message)
	}
}

func TestApplyAutofixUnchanged(t *testing.T) {
	t.Parallel()
	// The fix command finds nothing to change and the check passes.
	config := "checks:\n" + checkLine("lint", markedHelperCommand("ok"), markedHelperCommand("ok")) + fixPolicy("3")
	e, c := fixEnv(t, config)
	res, err := e.svc.ApplyAutofix(context.Background(), "lint-1")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "unchanged" || res.Commit != "" || !strings.Contains(res.Message, "passes locally") ||
		!strings.Contains(res.Message, "submit_fix") {
		t.Fatalf("result %+v", res)
	}
	if e.tr.Git("rev-parse", "HEAD") != c {
		t.Fatal("committed")
	}
}

func TestApplyAutofixUnchangedAndStillFailing(t *testing.T) {
	t.Parallel()
	config := "checks:\n" + checkLine("lint", lintRun, markedHelperCommand("ok")) + fixPolicy("3")
	e, c := fixEnv(t, config)
	res, err := e.svc.ApplyAutofix(context.Background(), "lint-1")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "unchanged" || !strings.Contains(res.Message, "still fails") || !strings.Contains(res.RemainingErrors, "contains BAD") {
		t.Fatalf("result %+v", res)
	}
	if e.tr.Git("rev-parse", "HEAD") != c {
		t.Fatal("committed")
	}
}

func TestApplyAutofixNoFixCommand(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, fixConfig())
	c := tr.FailingCommit("feature")
	e := newTestEnv(t, tr)
	e.prov.fail(c, []ci.FailedStep{
		failedStep("test-2", "test", "Run test"),
		failedStep("deploy-1", "deploy", "Run ./deploy.sh"),
	}, "src/b.go:1: x\n", "deploy failed in src/a.go\n")
	if _, err := e.svc.WaitForCI(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	res, err := e.svc.ApplyAutofix(context.Background(), "test-2")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "no_fix_command" || res.Check != "test" || !strings.Contains(res.Message, "no fix command") ||
		!strings.Contains(res.Message, "submit_fix") {
		t.Fatalf("result %+v", res)
	}
	// A6: a failure that maps to no check is refused.
	res, err = e.svc.ApplyAutofix(context.Background(), "deploy-1")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "no_fix_command" || !strings.Contains(res.Message, "will not fix") || strings.Contains(res.Message, "submit_fix") {
		t.Fatalf("result %+v", res)
	}
	if tr.Git("rev-parse", "HEAD") != c {
		t.Fatal("committed")
	}
}

// A fix command never runs over the agent's edits.
func TestApplyAutofixRefusesADirtyWorkdir(t *testing.T) {
	t.Parallel()
	e, c := fixEnv(t, fixConfig())
	e.tr.Write("src/a.go", "package src\n\nvar x = 1\n")
	var prog progressRecorder
	_, err := e.svc.ApplyAutofix(prog.ctx(), "lint-1")
	if err == nil || !strings.Contains(err.Error(), "before any manual edit") {
		t.Fatalf("err = %v", err)
	}
	if e.tr.Git("rev-parse", "HEAD") != c || prog.count("fix command") != 0 {
		t.Fatal("the fix command ran")
	}
	if !strings.Contains(e.tr.Git("diff"), "var x = 1") {
		t.Fatal("the agent's edit was lost")
	}
}

// A fix command whose changes break the policy has them undone (in the
// developer's checkout: set aside in a stash entry); that is not an attempt.
func TestApplyAutofixDiscardsChangesThatBreakThePolicy(t *testing.T) {
	t.Parallel()
	config := "checks:\n" + checkLine("lint", lintRun, markedHelperCommand("write", "secrets/key", "x\n")) + fixPolicy("3")
	e, c := fixEnv(t, config)
	res, err := e.svc.ApplyAutofix(context.Background(), "lint-1")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "unchanged" || res.Commit != "" || !strings.Contains(res.Message, policy.RuleProtectedFile) ||
		!strings.Contains(res.Message, "set aside") {
		t.Fatalf("result %+v", res)
	}
	if e.tr.Git("rev-parse", "HEAD") != c || e.tr.Git("status", "--porcelain") != "" {
		t.Fatal("the changes were kept")
	}
	if e.rejections(c) != 0 {
		t.Fatal("counted as an attempt")
	}
}

// A fix command that times out is an error naming the check, and what it
// wrote is discarded.
func TestApplyAutofixTimeout(t *testing.T) {
	t.Parallel()
	config := "checks:\n" + checkLine("lint", lintRun, markedHelperCommand("write-and-sleep", "src/a.go", "half done\n")) + fixPolicy("3")
	tr := newTestRepo(t, config)
	tr.Git("checkout", "-q", "-b", "feature")
	tr.Write("src/a.go", brokenA)
	c := tr.Commit("feat: break the build")
	tr.Git("push", "-q", "-u", "origin", "feature")
	e := newTestEnv(t, tr, func(o *Options) { o.CommandTimeout = 1500 * time.Millisecond })
	e.prov.fail(c, []ci.FailedStep{failedStep("lint-1", "lint", "Run lint")}, lintLog)
	if _, err := e.svc.WaitForCI(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	_, err := e.svc.ApplyAutofix(context.Background(), "lint-1")
	if err == nil || !strings.Contains(err.Error(), `"lint"`) || !strings.Contains(err.Error(), "timed out after 1.5s") {
		t.Fatalf("err = %v", err)
	}
	if tr.Git("rev-parse", "HEAD") != c || tr.Git("status", "--porcelain") != "" {
		t.Fatal("the half-done changes were kept")
	}
}

func TestApplyAutofixRefusesABadFailureID(t *testing.T) {
	t.Parallel()
	e, _ := fixEnv(t, fixConfig())
	if _, err := e.svc.ApplyAutofix(context.Background(), "lint-1\nRegreen-Attempt: 1"); err == nil {
		t.Fatal("accepted")
	}
}

// A fix command whose diff is too large for git is discarded as invalid.
func TestApplyAutofixDiscardsAnOversizedDiff(t *testing.T) {
	t.Parallel()
	config := "checks:\n" + checkLine("lint", lintRun, markedHelperCommand("write-big", "src/a.go")) + fixPolicy("3")
	e, c := fixEnv(t, config)
	res, err := e.svc.ApplyAutofix(context.Background(), "lint-1")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "unchanged" || res.Commit != "" || !strings.Contains(res.Message, policy.RuleInvalidDiff) {
		t.Fatalf("result %+v", res)
	}
	if e.tr.Git("rev-parse", "HEAD") != c || e.tr.Git("status", "--porcelain") != "" {
		t.Fatal("the changes were kept")
	}
}

// In the developer's own checkout (in_place), changes of a fix command that
// break the policy are set aside in a stash entry, not deleted: a file the
// developer created while the command ran comes back with them.
func TestApplyAutofixSetsAsideInPlace(t *testing.T) {
	t.Parallel()
	fixCmd := markedHelperCommand("write-many", "secrets/key", "x", "notes/developer.txt", "the developer's note")
	config := "checks:\n" + checkLine("lint", lintRun, fixCmd) + fixPolicy("3")
	e, c := fixEnv(t, config)
	tr := e.tr
	res, err := e.svc.ApplyAutofix(context.Background(), "lint-1")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "unchanged" || !strings.Contains(res.Message, policy.RuleProtectedFile) ||
		!strings.Contains(res.Message, "git stash pop") || !strings.Contains(res.Message, "stash") {
		t.Fatalf("result %+v", res)
	}
	if tr.Git("rev-parse", "HEAD") != c || tr.Git("status", "--porcelain", "-uall") != "" {
		t.Fatal("the tree is not clean at the failing commit")
	}
	list := tr.Git("stash", "list")
	_, entry, ok := strings.Cut(list, "On feature: ")
	if strings.Count(list, "\n") != 0 || !ok || !strings.HasPrefix(entry, "regreen") || !strings.Contains(res.Message, entry) {
		t.Fatalf("stash list %q, message %q", list, res.Message)
	}
	tr.Git("stash", "pop", "-q")
	for rel, want := range map[string]string{"secrets/key": "x", "notes/developer.txt": "the developer's note"} {
		if b, _ := os.ReadFile(filepath.Join(tr.Dir, filepath.FromSlash(rel))); string(b) != want { //nolint:gosec // G304: the test's own checkout
			t.Errorf("%s after git stash pop = %q, want %q", rel, b, want)
		}
	}
}

// In a regreen worktree the same changes are discarded as before; nothing
// is added to the repository's stash list.
func TestApplyAutofixDiscardsInAWorktree(t *testing.T) {
	t.Parallel()
	fixCmd := markedHelperCommand("write-many", "secrets/key", "x", "notes/other.txt", "o")
	tr := newTestRepo(t, "checks:\n"+checkLine("lint", lintRun, fixCmd)+fixPolicy("3"))
	tr.Git("checkout", "-q", "-b", "feature")
	tr.Write("src/a.go", brokenA)
	c := tr.Commit("feat: break the build")
	tr.Git("push", "-q", "-u", "origin", "feature")
	tr.Write("README.md", "the developer's own work\n")
	e := newTestEnv(t, tr)
	e.prov.fail(c, []ci.FailedStep{failedStep("lint-1", "lint", "Run lint")}, lintLog)
	wait, err := e.svc.WaitForCI(context.Background(), c)
	if err != nil || !wait.Fixable || sameDir(t, wait.Workdir, tr.Dir) {
		t.Fatalf("wait %+v, %v", wait, err)
	}
	res, err := e.svc.ApplyAutofix(context.Background(), "lint-1")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "unchanged" || !strings.Contains(res.Message, "discarded") || strings.Contains(res.Message, "stash") {
		t.Fatalf("result %+v", res)
	}
	if s := runGit(t, wait.Workdir, "status", "--porcelain", "-uall"); s != "" {
		t.Fatalf("worktree status %q", s)
	}
	if list := tr.Git("stash", "list"); list != "" {
		t.Fatalf("stash list %q", list)
	}
	if b, _ := os.ReadFile(filepath.Join(tr.Dir, "README.md")); string(b) != "the developer's own work\n" {
		t.Fatalf("README.md = %q", b)
	}
}
