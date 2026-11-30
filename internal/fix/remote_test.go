package fix

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Tawfiq-alqaidy/regreen-ci/internal/ci"
)

// The agent can write everything under .git, local remote-tracking refs
// included, and those refs can be stale. These tests change the remote
// itself (from a second clone, as another developer would) or only the
// local refs (as the agent would), and check that regreen goes by the
// remote.

// otherClone clones the bare origin into a new directory, as a second
// developer's checkout, and returns its path. It has no ssh stand-in: it
// reaches the bare repository by its path.
func otherClone(t *testing.T, tr *testRepo) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "other")
	runGit(t, filepath.Dir(dir), "clone", "-q", tr.Origin, dir)
	return dir
}

// advanceRemote pushes a new commit onto branch of the bare origin from a
// second clone, without touching the test repository's refs.
func advanceRemote(t *testing.T, tr *testRepo, branch string) {
	t.Helper()
	dir := otherClone(t, tr)
	runGit(t, dir, "checkout", "-q", branch)
	runGit(t, dir, "commit", "-q", "--allow-empty", "-m", "someone else's work")
	runGit(t, dir, "push", "-q", "origin", branch)
}

// Local refs pointing another branch at the failing commit and the real
// branch away from it do not move the fix to that other branch, though a
// push there would fast-forward: the fix lands on the remote's feature and
// other is left alone, whether the fix is made in place or in a worktree.
func TestRewrittenTrackingRefsDoNotRedirectTheFix(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{modeInPlace, modeWorktree} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			tr := newTestRepo(t, fixConfig())
			main := tr.Git("rev-parse", "main")
			// A real branch other at an ancestor of the failing commit.
			tr.Git("push", "-q", "origin", "main:refs/heads/other")
			tr.Git("checkout", "-q", "-b", "feature")
			tr.Write("src/a.go", brokenA)
			c := tr.Commit("feat: break the build")
			tr.Git("push", "-q", "-u", "origin", "feature")
			if mode == modeWorktree {
				// On main, the upstream is not at c, so the branch comes
				// from the remote's branches alone.
				tr.Git("checkout", "-q", "main")
			}
			// The agent's tampering.
			tr.Git("update-ref", "refs/remotes/origin/other", c)
			tr.Git("update-ref", "refs/remotes/origin/feature", main)

			e := newTestEnv(t, tr)
			e.prov.fail(c, []ci.FailedStep{failedStep("lint-1", "lint", "Run lint")}, lintLog)
			res, err := e.svc.WaitForCI(context.Background(), c)
			if err != nil {
				t.Fatal(err)
			}
			if cl := e.claim(c); !res.Fixable || cl.Branch != "feature" || cl.Mode != mode {
				t.Fatalf("result %+v, claim %+v", res, cl)
			}
			fixed := strings.Replace(brokenA, "BAD", "GOOD", 1)
			if err := os.WriteFile(filepath.Join(res.Workdir, "src", "a.go"), []byte(fixed), 0o600); err != nil {
				t.Fatal(err)
			}
			sub, err := e.svc.SubmitFix(context.Background(), "lint-1", "fix lint")
			if err != nil || sub.Status != "pushed" {
				t.Fatalf("submit: %+v, %v", sub, err)
			}
			if got := remoteTip(t, tr); got != sub.Commit {
				t.Fatalf("remote feature is %s, want the fix %s", got, sub.Commit)
			}
			if got := runGit(t, tr.Origin, "rev-parse", "refs/heads/other"); got != main {
				t.Fatalf("remote other moved to %s", got)
			}
		})
	}
}

// A branch someone else pushed at the failing commit is seen without a
// local fetch, so regreen cannot tell which branch to fix.
func TestWaitForCISeesBranchesPushedElsewhere(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	c := tr.FailingCommit("feature")
	tr.Git("checkout", "-q", "main")
	dir := otherClone(t, tr)
	runGit(t, dir, "push", "-q", "origin", c+":refs/heads/other")
	if out := tr.Git("for-each-ref", "refs/remotes/origin/other"); out != "" {
		t.Fatalf("setup: the test repository already knows other: %s", out)
	}

	e := newTestEnv(t, tr)
	e.prov.fail(c, []ci.FailedStep{failedStep("lint-1", "lint", "Run golangci-lint run")})
	res, err := e.svc.WaitForCI(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if res.Fixable || !strings.Contains(res.Message, "Several branches") || !strings.Contains(res.Message, `"other"`) {
		t.Fatalf("result %+v", res)
	}
}

// A branch someone else advanced on the remote makes the failure stale,
// although the local tracking ref still points at the failing commit.
func TestGetFailureNoticesABranchAdvancedElsewhere(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	e, c, _ := failedEnv(t, tr)
	advanceRemote(t, tr, "feature")
	if got := tr.Git("rev-parse", "refs/remotes/origin/feature"); got != c {
		t.Fatalf("setup: the local ref moved to %s", got)
	}
	_, err := e.svc.GetFailure(context.Background(), "lint-1")
	if err == nil || !strings.Contains(err.Error(), "no longer the tip") {
		t.Fatalf("err = %v", err)
	}
}

// Moving the local tracking ref away does not make a current failure stale.
func TestGetFailureIgnoresAMovedTrackingRef(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	e, _, _ := failedEnv(t, tr)
	tr.Git("update-ref", "refs/remotes/origin/feature", tr.Git("rev-parse", "main"))
	if _, err := e.svc.GetFailure(context.Background(), "lint-1"); err != nil {
		t.Fatal(err)
	}
}

// After a fix is pushed, a local tracking ref moved back to the failing
// commit does not let a stale failure ID resolve, and the failure the fix
// was for is still reported as pushed.
func TestStaleFailureWithATrackingRefMovedBack(t *testing.T) {
	t.Parallel()
	e, c := fixEnv(t, fixConfig())
	tr := e.tr
	tr.Write("src/a.go", strings.Replace(brokenA, "BAD", "GOOD", 1))
	res, err := e.svc.SubmitFix(context.Background(), "lint-1", "fix lint")
	if err != nil || res.Status != "pushed" {
		t.Fatalf("submit: %+v, %v", res, err)
	}
	tr.Git("update-ref", "refs/remotes/origin/feature", c)

	_, err = e.svc.GetFailure(context.Background(), "test-2")
	if err == nil || !strings.Contains(err.Error(), "no longer the tip") {
		t.Fatalf("stale failure: err = %v", err)
	}
	_, err = e.svc.GetFailure(context.Background(), "lint-1")
	if err == nil || !strings.Contains(err.Error(), "already pushed") {
		t.Fatalf("pushed failure: err = %v", err)
	}
	again, err := e.svc.SubmitFix(context.Background(), "lint-1", "fix lint")
	if err != nil || again.Status != "pushed" || again.Commit != res.Commit {
		t.Fatalf("retry: %+v, %v", again, err)
	}
}

// remoteHeads asks the remote once and keeps the answer for the rest of
// the call, even when the remote changes meanwhile.
func TestRemoteHeadsAsksOnce(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	c := tr.FailingCommit("feature")
	e := newTestEnv(t, tr)
	h := &remoteHeads{repo: e.svc.o.Repo, remote: "origin"}
	ctx := context.Background()
	at, err := h.branchesAt(ctx, c)
	if err != nil || len(at) != 1 || at[0] != "feature" {
		t.Fatalf("branchesAt = %v, %v", at, err)
	}
	advanceRemote(t, tr, "feature")
	if ok, err := h.tipIs(ctx, "feature", c); err != nil || !ok {
		t.Fatalf("tipIs = %v, %v: the remote was asked again", ok, err)
	}
	h.forget()
	if ok, err := h.tipIs(ctx, "feature", c); err != nil || ok {
		t.Fatalf("after forget, tipIs = %v, %v", ok, err)
	}
}
