package fix

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Tawfiq-alqaidy/regreen-ci/internal/ci"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/policy"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/vcs"
)

// indexFlagBits are the two index bits developers set to keep a local
// override out of commits: the update-index flag that sets each and the
// tag git ls-files -v shows for a flagged entry.
var indexFlagBits = []struct{ name, flag, tag string }{
	{"assume-unchanged", "--assume-unchanged", "h"},
	{"skip-worktree", "--skip-worktree", "S"},
}

// overrideContent is what a developer keeps in a flagged file locally.
const overrideContent = "password = developer-local-override\n"

// developerState is everything about the developer's checkout that regreen
// must never change.
type developerState struct{ override, entries, head, branch string }

func snapshotDeveloper(t *testing.T, tr *testRepo, file string) developerState {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(tr.Dir, filepath.FromSlash(file)))
	if err != nil {
		t.Fatal(err)
	}
	return developerState{
		override: string(b),
		entries:  tr.Git("ls-files", "-s", "-v"),
		head:     tr.Git("rev-parse", "HEAD"),
		branch:   tr.Git("symbolic-ref", "HEAD"),
	}
}

// overrideEnv makes the developer's checkout sit on the failing commit of
// branch feature (brokenA in src/a.go, local.conf committed as a
// placeholder), clean as git status sees it, with local.conf flagged by
// flag and holding overrideContent. CI is scripted as failed lint.
func overrideEnv(t *testing.T, config, flag string) (*testEnv, string) {
	t.Helper()
	tr := newTestRepo(t, config)
	tr.Git("checkout", "-q", "-b", "feature")
	tr.Write("local.conf", "placeholder\n")
	tr.Write("src/a.go", brokenA)
	c := tr.Commit("feat: break the build")
	tr.Git("push", "-q", "-u", "origin", "feature")
	tr.Git("update-index", flag, "local.conf")
	tr.Write("local.conf", overrideContent)
	if s := tr.Git("status", "--porcelain"); s != "" {
		t.Fatalf("setup: the checkout is not clean as git status sees it: %q", s)
	}
	e := newTestEnv(t, tr)
	e.prov.fail(c, []ci.FailedStep{failedStep("lint-1", "lint", "Run lint")}, lintLog)
	return e, c
}

// checkDeveloperUntouched fails unless the developer's checkout is exactly
// as before, flag bit included.
func checkDeveloperUntouched(t *testing.T, tr *testRepo, before developerState, tag string) {
	t.Helper()
	if after := snapshotDeveloper(t, tr, "local.conf"); after != before {
		t.Fatalf("the developer's checkout changed:\nbefore %+v\nafter  %+v", before, after)
	}
	if v := tr.Git("ls-files", "-v", "local.conf"); v != tag+" local.conf" {
		t.Fatalf("local.conf is listed as %q, want tag %q", v, tag)
	}
}

// A developer checkout that git status calls clean but whose index has a
// flagged local override is not used in place: the fix is made and pushed
// from a worktree, the override never reaches the remote, and the checkout
// (file, bit, index, HEAD, branch) is left exactly as it was.
func TestSubmitFixLeavesAFlaggedOverrideAlone(t *testing.T) {
	t.Parallel()
	for _, bit := range indexFlagBits {
		t.Run(bit.name, func(t *testing.T) {
			t.Parallel()
			e, c := overrideEnv(t, lintOnlyConfig("3"), bit.flag)
			tr := e.tr
			before := snapshotDeveloper(t, tr, "local.conf")

			wait, err := e.svc.WaitForCI(context.Background(), c)
			if err != nil {
				t.Fatal(err)
			}
			if !wait.Fixable || sameDir(t, wait.Workdir, tr.Dir) || e.claim(c).Mode != modeWorktree {
				t.Fatalf("the developer's checkout was chosen: %+v, claim %+v", wait, e.claim(c))
			}
			fixed := strings.Replace(brokenA, "BAD", "1", 1)
			if err := os.WriteFile(filepath.Join(wait.Workdir, "src", "a.go"), []byte(fixed), 0o600); err != nil {
				t.Fatal(err)
			}
			res, err := e.svc.SubmitFix(context.Background(), "lint-1", "fix")
			if err != nil {
				t.Fatal(err)
			}
			if res.Status != "pushed" || remoteTip(t, tr) != res.Commit {
				t.Fatalf("result %+v", res)
			}
			if got := runGit(t, tr.Origin, "show", res.Commit+":local.conf"); got != "placeholder" {
				t.Fatalf("pushed local.conf = %q", got)
			}
			for _, f := range strings.Fields(runGit(t, tr.Origin, "ls-tree", "-r", "--name-only", res.Commit)) {
				if strings.Contains(runGit(t, tr.Origin, "show", res.Commit+":"+f), "developer-local-override") {
					t.Fatalf("the override reached the remote in %s", f)
				}
			}
			checkDeveloperUntouched(t, tr, before, bit.tag)
		})
	}
}

// ApplyAutofix from the same starting state, with a fix command that
// passes the policy and one whose changes are discarded, leaves the
// developer's override alone.
func TestApplyAutofixLeavesAFlaggedOverrideAlone(t *testing.T) {
	t.Parallel()
	violating := "checks:\n" + checkLine("lint", lintRun, markedHelperCommand("write", "secrets/key", "x\n")) + fixPolicy("3")
	for _, bit := range indexFlagBits {
		for _, tc := range []struct {
			name, config, status string
		}{
			{"legitimate", lintOnlyConfig("3"), "fixed"},
			{"policy-violating", violating, "unchanged"},
		} {
			t.Run(bit.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				e, c := overrideEnv(t, tc.config, bit.flag)
				tr := e.tr
				before := snapshotDeveloper(t, tr, "local.conf")
				wait, err := e.svc.WaitForCI(context.Background(), c)
				if err != nil {
					t.Fatal(err)
				}
				if !wait.Fixable || sameDir(t, wait.Workdir, tr.Dir) {
					t.Fatalf("the developer's checkout was chosen: %+v", wait)
				}
				res, err := e.svc.ApplyAutofix(context.Background(), "lint-1")
				if err != nil {
					t.Fatal(err)
				}
				if res.Status != tc.status {
					t.Fatalf("result %+v", res)
				}
				if tc.status == "unchanged" && (!strings.Contains(res.Message, policy.RuleProtectedFile) || !strings.Contains(res.Message, "discarded")) {
					t.Fatalf("message %q", res.Message)
				}
				checkDeveloperUntouched(t, tr, before, bit.tag)
				if remoteTip(t, tr) != c || e.rejections(c) != 0 {
					t.Fatal("pushed or counted")
				}
			})
		}
	}
}

// worktreeWithFlags makes the developer's checkout busy so that the fix
// happens in a worktree, then has the agent flag src/b.go there (with
// content of its own). It returns the worktree.
func worktreeWithFlags(t *testing.T, e *testEnv, c, flag string) string {
	t.Helper()
	e.tr.Write("README.md", "developer's own work\n")
	wait, err := e.svc.WaitForCI(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if !wait.Fixable || sameDir(t, wait.Workdir, e.tr.Dir) {
		t.Fatalf("setup: %+v", wait)
	}
	runGit(t, wait.Workdir, "update-index", flag, "src/b.go")
	if err := os.WriteFile(filepath.Join(wait.Workdir, "src", "b.go"), []byte("package src\n\n// agent\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return wait.Workdir
}

// checkIndexFlagsError fails unless err is the tool error for flag bits in
// the workdir, and nothing was counted, pushed, committed or discarded.
func checkIndexFlagsError(t *testing.T, e *testEnv, c, dir, tag string, err error) {
	t.Helper()
	if !errors.Is(err, vcs.ErrIndexFlags) || !strings.Contains(err.Error(), "assume-unchanged or skip-worktree") ||
		!strings.Contains(err.Error(), "--no-skip-worktree") || !strings.Contains(err.Error(), dir) {
		t.Fatalf("err = %v", err)
	}
	if e.rejections(c) != 0 || remoteTip(t, e.tr) != c || runGit(t, dir, "rev-parse", "HEAD") != c {
		t.Fatal("counted, pushed or committed")
	}
	if v := runGit(t, dir, "ls-files", "-v", "src/b.go"); v != tag+" src/b.go" {
		t.Fatalf("src/b.go is listed as %q", v)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "src", "b.go")); string(b) != "package src\n\n// agent\n" { //nolint:gosec // G304: a file of the test's own worktree
		t.Fatalf("src/b.go = %q", b)
	}
}

// Flag bits set inside a regreen worktree after it was chosen make
// SubmitFix and ApplyAutofix return an error, not a rejection: nothing is
// counted, staged around, committed or discarded.
func TestIndexFlagsInAWorktreeAreAnError(t *testing.T) {
	t.Parallel()
	for _, bit := range indexFlagBits {
		t.Run(bit.name+"/submit_fix", func(t *testing.T) {
			t.Parallel()
			e, c := overrideEnvWithoutFlags(t)
			dir := worktreeWithFlags(t, e, c, bit.flag)
			fixed := strings.Replace(brokenA, "BAD", "1", 1)
			if err := os.WriteFile(filepath.Join(dir, "src", "a.go"), []byte(fixed), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := e.svc.SubmitFix(context.Background(), "lint-1", "fix")
			checkIndexFlagsError(t, e, c, dir, bit.tag, err)
			if b, _ := os.ReadFile(filepath.Join(dir, "src", "a.go")); string(b) != fixed { //nolint:gosec // G304: a file of the test's own worktree
				t.Fatal("the agent's edit was lost")
			}
		})
		t.Run(bit.name+"/apply_autofix", func(t *testing.T) {
			t.Parallel()
			e, c := overrideEnvWithoutFlags(t)
			dir := worktreeWithFlags(t, e, c, bit.flag)
			_, err := e.svc.ApplyAutofix(context.Background(), "lint-1")
			checkIndexFlagsError(t, e, c, dir, bit.tag, err)
			if b, _ := os.ReadFile(filepath.Join(dir, "src", "a.go")); string(b) != brokenA { //nolint:gosec // G304: a file of the test's own worktree
				t.Fatal("the fix command ran")
			}
		})
	}
}

// overrideEnvWithoutFlags is the failing commit of overrideEnv with no flag
// bits in the developer's checkout.
func overrideEnvWithoutFlags(t *testing.T) (*testEnv, string) {
	t.Helper()
	tr := newTestRepo(t, lintOnlyConfig("3"))
	tr.Git("checkout", "-q", "-b", "feature")
	tr.Write("src/a.go", brokenA)
	c := tr.Commit("feat: break the build")
	tr.Git("push", "-q", "-u", "origin", "feature")
	e := newTestEnv(t, tr)
	e.prov.fail(c, []ci.FailedStep{failedStep("lint-1", "lint", "Run lint")}, lintLog)
	return e, c
}

// A stored in_place claim is checked again on every call: once the
// developer flags a file in their checkout, the tools refuse to work there
// (nothing staged, counted or discarded), and wait_for_ci moves the fix to
// a worktree.
func TestAnInPlaceClaimIsRefusedOnceTheIndexHasFlags(t *testing.T) {
	t.Parallel()
	for _, bit := range indexFlagBits {
		t.Run(bit.name, func(t *testing.T) {
			t.Parallel()
			e, c := fixEnv(t, lintOnlyConfig("3"))
			tr := e.tr
			tr.Git("update-index", bit.flag, "README.md")
			tr.Write("README.md", overrideContent)
			fixed := strings.Replace(brokenA, "BAD", "1", 1)
			tr.Write("src/a.go", fixed)
			entries := tr.Git("ls-files", "-s", "-v")

			for name, call := range map[string]func() error{
				"submit_fix":    func() error { _, err := e.svc.SubmitFix(context.Background(), "lint-1", "fix"); return err },
				"apply_autofix": func() error { _, err := e.svc.ApplyAutofix(context.Background(), "lint-1"); return err },
			} {
				err := call()
				if err == nil || !strings.Contains(err.Error(), "assume-unchanged or skip-worktree") || !strings.Contains(err.Error(), "wait_for_ci") {
					t.Fatalf("%s: err = %v", name, err)
				}
			}
			if b, _ := os.ReadFile(filepath.Join(tr.Dir, "README.md")); string(b) != overrideContent {
				t.Fatalf("README.md = %q", b)
			}
			if b, _ := os.ReadFile(filepath.Join(tr.Dir, "src", "a.go")); string(b) != fixed {
				t.Fatal("the agent's edit was lost")
			}
			if tr.Git("ls-files", "-s", "-v") != entries || tr.Git("rev-parse", "HEAD") != c ||
				e.rejections(c) != 0 || remoteTip(t, tr) != c {
				t.Fatal("index, HEAD, count or remote changed")
			}

			wait, err := e.svc.WaitForCI(context.Background(), c)
			if err != nil {
				t.Fatal(err)
			}
			if !wait.Fixable || sameDir(t, wait.Workdir, tr.Dir) || e.claim(c).Mode != modeWorktree {
				t.Fatalf("still in place: %+v", wait)
			}
		})
	}
}

// midRunOverride is what the developer writes to README.md when marking it
// mid-run: the flag-once helper writes its argument in upper case, so the
// content is not the command line committed in regreen.yml (and has no
// newline, which a YAML scalar would fold).
const midRunOverride = "MIDRUN-OVERRIDE"

// flagOnce is a command that marks README.md skip-worktree and writes
// midRunOverride to it the first time it runs (marker records that), and
// then hangs if sleep is set.
func flagOnce(t *testing.T, sleep bool) string {
	t.Helper()
	args := []string{filepath.Join(t.TempDir(), "flagged"), "--skip-worktree", "README.md", strings.ToLower(midRunOverride)}
	if sleep {
		args = append(args, "sleep")
	}
	return markedHelperCommand("flag-once", args...)
}

// checkInPlaceFlagsError fails unless err is the in_place tool error: it
// tells the agent not to touch the marks and to call wait_for_ci again,
// and gives no update-index advice.
func checkInPlaceFlagsError(t *testing.T, err error, c string) {
	t.Helper()
	if !errors.Is(err, vcs.ErrIndexFlags) {
		t.Fatalf("err = %v", err)
	}
	msg := err.Error()
	for _, want := range []string{"developer's own checkout", "Do NOT change those marks", "wait_for_ci again with commit " + c,
		"make them again in the new workdir", "Nothing was committed or pushed"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("message lacks %q: %s", want, msg)
		}
	}
	if strings.Contains(msg, "update-index") || strings.Contains(msg, "Clear the marks") || strings.Contains(msg, "Nothing was staged") {
		t.Fatalf("message gives the wrong advice: %s", msg)
	}
}

// checkMidRunOverrideKept fails unless README.md in the developer's
// checkout still holds the override with its skip-worktree bit, and nothing
// was committed there, pushed or counted.
func checkMidRunOverrideKept(t *testing.T, e *testEnv, c string) {
	t.Helper()
	tr := e.tr
	if b, _ := os.ReadFile(filepath.Join(tr.Dir, "README.md")); string(b) != midRunOverride {
		t.Fatalf("README.md = %q", b)
	}
	if v := tr.Git("ls-files", "-v", "README.md"); v != "S README.md" {
		t.Fatalf("README.md is listed as %q", v)
	}
	if tr.Git("rev-parse", "HEAD") != c || e.rejections(c) != 0 {
		t.Fatal("committed in the developer's checkout, or counted")
	}
}

// moveToAWorktree runs wait_for_ci again for c and checks that it replaced
// the in_place claim with a worktree.
func moveToAWorktree(t *testing.T, e *testEnv, c string) string {
	t.Helper()
	wait, err := e.svc.WaitForCI(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if !wait.Fixable || sameDir(t, wait.Workdir, e.tr.Dir) || e.claim(c).Mode != modeWorktree {
		t.Fatalf("not moved to a worktree: %+v, claim %+v", wait, e.claim(c))
	}
	return wait.Workdir
}

// checkPushedWithoutOverride fails unless commit is the remote tip and no
// file of it holds the override.
func checkPushedWithoutOverride(t *testing.T, tr *testRepo, commit string) {
	t.Helper()
	if remoteTip(t, tr) != commit {
		t.Fatalf("remote tip is not %s", commit)
	}
	for _, f := range strings.Fields(runGit(t, tr.Origin, "ls-tree", "-r", "--name-only", commit)) {
		if strings.Contains(runGit(t, tr.Origin, "show", commit+":"+f), midRunOverride) {
			t.Fatalf("the override reached the remote in %s", f)
		}
	}
}

// The developer marks a local override in their checkout while regreen
// works in it (in_place), during the checks of submit_fix or the fix command
// of apply_autofix. The tool returns an error that says to leave the marks
// alone and call wait_for_ci again; that call moves the fix to a worktree,
// the fix made there is pushed without the override, and the developer's
// file and bit are unchanged throughout.
func TestInPlaceFlagsSetMidRunMoveTheFixToAWorktree(t *testing.T) {
	t.Parallel()
	fixed := strings.Replace(brokenA, "BAD", "1", 1)
	t.Run("submit_fix", func(t *testing.T) {
		t.Parallel()
		run := flagOnce(t, false) + " && " + lintRun
		e, c := fixEnv(t, "checks:\n"+checkLine("lint", run, lintFix)+fixPolicy("3"))
		tr := e.tr
		tr.Write("src/a.go", fixed)
		_, err := e.svc.SubmitFix(context.Background(), "lint-1", "fix")
		checkInPlaceFlagsError(t, err, c)
		checkMidRunOverrideKept(t, e, c)
		if remoteTip(t, tr) != c {
			t.Fatal("pushed")
		}

		dir := moveToAWorktree(t, e, c)
		if err := os.WriteFile(filepath.Join(dir, "src", "a.go"), []byte(fixed), 0o600); err != nil {
			t.Fatal(err)
		}
		res, err := e.svc.SubmitFix(context.Background(), "lint-1", "fix")
		if err != nil || res.Status != "pushed" {
			t.Fatalf("from the worktree: %+v, %v", res, err)
		}
		checkPushedWithoutOverride(t, tr, res.Commit)
		checkMidRunOverrideKept(t, e, c)
		if b, _ := os.ReadFile(filepath.Join(tr.Dir, "src", "a.go")); string(b) != fixed {
			t.Fatal("the agent's edit in the developer's checkout was changed")
		}
	})
	t.Run("apply_autofix", func(t *testing.T) {
		t.Parallel()
		fix := lintFix + " && " + flagOnce(t, false)
		e, c := fixEnv(t, "checks:\n"+checkLine("lint", lintRun, fix)+fixPolicy("3"))
		tr := e.tr
		_, err := e.svc.ApplyAutofix(context.Background(), "lint-1")
		checkInPlaceFlagsError(t, err, c)
		checkMidRunOverrideKept(t, e, c)

		moveToAWorktree(t, e, c)
		auto, err := e.svc.ApplyAutofix(context.Background(), "lint-1")
		if err != nil || auto.Status != "fixed" {
			t.Fatalf("autofix in the worktree: %+v, %v", auto, err)
		}
		res, err := e.svc.SubmitFix(context.Background(), "lint-1", "fix")
		if err != nil || res.Status != "pushed" {
			t.Fatalf("from the worktree: %+v, %v", res, err)
		}
		checkPushedWithoutOverride(t, tr, res.Commit)
		checkMidRunOverrideKept(t, e, c)
	})
}

// A fix command that marks the override and then times out: the discard
// (reset --hard) is refused, so the override and its bit survive, and the
// error is the in_place one.
func TestApplyAutofixNeverDiscardsOverFlagsSetWhileItRuns(t *testing.T) {
	t.Parallel()
	fix := lintFix + " && " + flagOnce(t, true)
	e, c := fixEnv(t, "checks:\n"+checkLine("lint", lintRun, fix)+fixPolicy("3"),
		func(o *Options) { o.CommandTimeout = 1500 * time.Millisecond })
	_, err := e.svc.ApplyAutofix(context.Background(), "lint-1")
	if err == nil || !strings.Contains(err.Error(), "timed out") || !strings.Contains(err.Error(), "may not have been undone") {
		t.Fatalf("err = %v", err)
	}
	checkInPlaceFlagsError(t, err, c)
	checkMidRunOverrideKept(t, e, c)
	if remoteTip(t, e.tr) != c {
		t.Fatal("pushed")
	}
}

// A regreen worktree whose index has flags is kept when CI passes:
// git status calls the flagged file clean, but its content is in no commit.
func TestWaitForCISuccessKeepsAWorktreeWithIndexFlags(t *testing.T) {
	t.Parallel()
	for _, bit := range indexFlagBits {
		t.Run(bit.name, func(t *testing.T) {
			t.Parallel()
			e, c := overrideEnvWithoutFlags(t)
			dir := worktreeWithFlags(t, e, c, bit.flag)
			if s := runGit(t, dir, "status", "--porcelain"); s != "" {
				t.Fatalf("setup: the worktree is not clean as git status sees it: %q", s)
			}
			e.prov.script(c, replyStatus(ci.StatusSuccess, c))
			if _, err := e.svc.WaitForCI(context.Background(), c); err != nil {
				t.Fatal(err)
			}
			if b, err := os.ReadFile(filepath.Join(dir, "src", "b.go")); err != nil || string(b) != "package src\n\n// agent\n" { //nolint:gosec // G304: a file of the test's own worktree
				t.Fatalf("the worktree was removed or changed: %q, %v", b, err)
			}
			if !strings.Contains(e.logs.String(), "keeping the worktree") {
				t.Fatal("not logged")
			}
		})
	}
}
