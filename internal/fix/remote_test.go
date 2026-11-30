package fix

import (
	"context"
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
// branch away from it do not move the fix to that other branch.
func TestWaitForCIIgnoresRewrittenTrackingRefs(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, defaultConfig)
	c := tr.FailingCommit("feature")
	main := tr.Git("rev-parse", "main")
	// On main, the upstream is not at c, so the branch comes from the
	// remote's branches alone.
	tr.Git("checkout", "-q", "main")
	tr.Git("update-ref", "refs/remotes/origin/other", c)
	tr.Git("update-ref", "refs/remotes/origin/feature", main)

	e := newTestEnv(t, tr)
	e.prov.fail(c, []ci.FailedStep{failedStep("lint-1", "lint", "Run golangci-lint run")})
	res, err := e.svc.WaitForCI(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Fixable || e.claim(c).Branch != "feature" {
		t.Fatalf("result %+v, claim %+v", res, e.claim(c))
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
