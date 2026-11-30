package fix

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Tawfiq-alqaidy/regreen-ci/internal/ci"
)

// sparseEnv makes the developer's checkout a sparse checkout (mode "cone"
// or "no-cone") of branch feature, whose failing commit has brokenA in
// src/a.go and a docs/guide.md outside the sparse patterns. CI is scripted
// as failed lint.
func sparseEnv(t *testing.T, mode string) (*testEnv, string) {
	t.Helper()
	tr := newTestRepo(t, lintOnlyConfig("3"))
	tr.Git("checkout", "-q", "-b", "feature")
	tr.Write("src/a.go", brokenA)
	tr.Write("docs/guide.md", "guide\n")
	c := tr.Commit("feat: break the build")
	tr.Git("push", "-q", "-u", "origin", "feature")
	if mode == "cone" {
		tr.Git("sparse-checkout", "set", "--cone", "src")
	} else {
		tr.Git("sparse-checkout", "set", "--no-cone", "/src/", "/regreen.yml")
	}
	if !strings.Contains(tr.Git("ls-files", "-v"), "S docs/guide.md") {
		t.Fatalf("setup: not sparse: %s", tr.Git("ls-files", "-v"))
	}
	e := newTestEnv(t, tr)
	e.prov.fail(c, []ci.FailedStep{failedStep("lint-1", "lint", "Run lint")}, lintLog)
	return e, c
}

// sparseDeveloperState is what regreen must leave alone in a sparse
// checkout: index entries with their tags, sparse configuration and
// patterns, HEAD and branch.
func sparseDeveloperState(t *testing.T, tr *testRepo) string {
	t.Helper()
	var sb strings.Builder
	for _, rel := range []string{"config", "config.worktree", filepath.Join("info", "sparse-checkout")} {
		b, _ := os.ReadFile(filepath.Join(tr.Dir, ".git", rel)) //nolint:gosec // G304: the test's own repository
		sb.WriteString(rel + "=" + string(b) + "\n")
	}
	sb.WriteString(tr.Git("ls-files", "-v", "-s") + "\n")
	sb.WriteString(tr.Git("status", "--porcelain=v1", "-uall") + "\n")
	sb.WriteString(tr.Git("rev-parse", "HEAD") + " " + tr.Git("symbolic-ref", "HEAD") + "\n")
	return sb.String()
}

// pushFixFromWorkdir writes the lint fix into dir, submits it and checks
// that it was pushed with every file of the failing commit still in the
// pushed tree.
func pushFixFromWorkdir(t *testing.T, e *testEnv, dir string) {
	t.Helper()
	if _, err := e.svc.GetFailure(context.Background(), "lint-1"); err != nil {
		t.Fatal(err)
	}
	fixed := strings.Replace(brokenA, "BAD", "1", 1)
	if err := os.WriteFile(filepath.Join(dir, "src", "a.go"), []byte(fixed), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := e.svc.SubmitFix(context.Background(), "lint-1", "Define x")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "pushed" || remoteTip(t, e.tr) != res.Commit {
		t.Fatalf("result %+v", res)
	}
	files := runGit(t, e.tr.Origin, "ls-tree", "-r", "--name-only", res.Commit)
	for _, f := range []string{"README.md", "docs/guide.md", "regreen.yml", "src/a.go", "src/b.go"} {
		if !strings.Contains("\n"+files+"\n", "\n"+f+"\n") {
			t.Fatalf("the pushed tree lost %s:\n%s", f, files)
		}
	}
}

// A developer with a sparse checkout gets a fix made in a full worktree:
// wait_for_ci, get_failure and submit_fix reach pushed, the pushed tree
// keeps the files outside the sparse patterns, and the developer's
// checkout (sparse settings, flags, files) is untouched.
func TestSparseCheckoutDeveloperIsFixedInAFullWorktree(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"cone", "no-cone"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			e, c := sparseEnv(t, mode)
			before := sparseDeveloperState(t, e.tr)
			wait, err := e.svc.WaitForCI(context.Background(), c)
			if err != nil {
				t.Fatal(err)
			}
			if !wait.Fixable || sameDir(t, wait.Workdir, e.tr.Dir) {
				t.Fatalf("wait %+v", wait)
			}
			if v := runGit(t, wait.Workdir, "ls-files", "-v"); strings.Contains(v, "S ") {
				t.Fatalf("the worktree has skip-worktree entries:\n%s", v)
			}
			if _, err := e.svc.ApplyAutofix(context.Background(), "lint-1"); err != nil {
				t.Fatalf("apply_autofix: %v", err)
			}
			// The autofix committed the fix already; undo it so that
			// submit_fix judges the agent's own edit too.
			runGit(t, wait.Workdir, "reset", "-q", "--hard", c)
			pushFixFromWorkdir(t, e, wait.Workdir)
			if after := sparseDeveloperState(t, e.tr); after != before {
				t.Fatalf("the developer's checkout changed:\nbefore:\n%s\nafter:\n%s", before, after)
			}
		})
	}
}

// A regreen worktree found again (here after the state file was lost) that
// has turned sparse is made a full checkout again before it is used.
func TestAReusedSparseWorktreeIsMadeFull(t *testing.T) {
	t.Parallel()
	e, c := sparseEnv(t, "cone")
	wait, err := e.svc.WaitForCI(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	runGit(t, wait.Workdir, "sparse-checkout", "set", "--cone", "src")
	if err := os.Remove(e.store.Path()); err != nil {
		t.Fatal(err)
	}
	again, err := e.svc.WaitForCI(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if !again.Fixable || again.Workdir != wait.Workdir {
		t.Fatalf("wait %+v", again)
	}
	if v := runGit(t, again.Workdir, "ls-files", "-v"); strings.Contains(v, "S ") {
		t.Fatalf("the worktree has skip-worktree entries:\n%s", v)
	}
	pushFixFromWorkdir(t, e, again.Workdir)
}
