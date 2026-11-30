package vcs

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// plainGit runs git in dir the way a user's shell would: with the process
// environment as it is, so replace refs and grafts take effect. Tests use it
// to show that what they plant does fool git without this package's
// settings.
func plainGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...) //nolint:gosec // G204: test helper running git with test-chosen arguments
	cmd.Dir = dir
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
	}
	return strings.TrimSpace(string(out))
}

// hiddenHistory makes base, bad (adds bad.txt with a forbidden word) and
// clean (removes it) on main, and returns their hashes.
func hiddenHistory(tr *testRepo) (base, bad, clean string) {
	tr.t.Helper()
	base = tr.Git("rev-parse", "HEAD")
	tr.Write("bad.txt", "FORBIDDEN\n")
	bad = tr.Commit("add")
	if err := os.Remove(filepath.Join(tr.Dir, "bad.txt")); err != nil {
		tr.t.Fatal(err)
	}
	clean = tr.Commit("remove")
	return base, bad, clean
}

// The agent can write refs/replace: Log must report the real parents and
// DiffTrees the real changes, which are what a push sends.
func TestCommitReplaceRefsAreIgnored(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t)
	base, bad, clean := hiddenHistory(tr)
	tr.Git("replace", "--graft", clean, base)
	if got := plainGit(t, tr.Dir, "rev-parse", clean+"^"); got != base {
		t.Fatalf("setup: the graft does not take effect for plain git (parent %s)", got)
	}
	r := tr.open()
	log, err := r.Log(context.Background(), clean, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(log) < 2 || !slices.Equal(log[0].Parents, []string{bad}) || log[1].Hash != bad {
		t.Fatalf("log %+v, want %s on top of %s", log, clean, bad)
	}
	patch, err := r.DiffTrees(context.Background(), base, bad)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(patch, "+FORBIDDEN") {
		t.Fatalf("patch %q", patch)
	}
}

// A replaced blob must not hide the real content from DiffTrees or
// ShowFile.
func TestBlobReplaceRefsAreIgnored(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t)
	base := tr.Git("rev-parse", "HEAD")
	tr.Write("g.txt", "FORBIDDEN\n")
	c := tr.Commit("add g")
	actual := tr.Git("rev-parse", c+":g.txt")
	fake := runGitInput(t, tr.Dir, "clean\n", "hash-object", "-w", "--stdin")
	tr.Git("replace", actual, fake)
	if got := plainGit(t, tr.Dir, "show", c+":g.txt"); got != "clean" {
		t.Fatalf("setup: the replace does not take effect for plain git (%q)", got)
	}
	r := tr.open()
	patch, err := r.DiffTrees(context.Background(), base, c)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(patch, "+FORBIDDEN") || strings.Contains(patch, "+clean") {
		t.Fatalf("patch %q", patch)
	}
	data, found, err := r.ShowFile(context.Background(), c, "g.txt", 1024)
	if err != nil || !found || string(data) != "FORBIDDEN\n" {
		t.Fatalf("ShowFile = %q, %v, %v", data, found, err)
	}
}

// A planted info/grafts file is ignored as well.
func TestGraftsFileIsIgnored(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t)
	base, bad, clean := hiddenHistory(tr)
	grafts := filepath.Join(tr.Dir, ".git", "info", "grafts")
	if err := os.MkdirAll(filepath.Dir(grafts), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(grafts, []byte(clean+" "+base+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := plainGit(t, tr.Dir, "-c", "advice.graftFileDeprecated=false", "rev-parse", clean+"^"); got != base {
		t.Fatalf("setup: the grafts file does not take effect for plain git (parent %s)", got)
	}
	log, err := tr.open().Log(context.Background(), clean, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(log) < 2 || !slices.Equal(log[0].Parents, []string{bad}) {
		t.Fatalf("log %+v", log)
	}
}

// A planted shallow file makes an attempt commit look parentless; Chain
// fails instead of reporting a chain without its earlier attempts.
func TestChainFailsAtAPlantedShallowBoundary(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t)
	tr.Git("commit", "-q", "--allow-empty", "-m", "fix 1\n\nRegreen-Fix: a\nRegreen-Attempt: 1")
	tr.Git("commit", "-q", "--allow-empty", "-m", "fix 2\n\nRegreen-Fix: b\nRegreen-Attempt: 2")
	head := tr.Git("rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(tr.Dir, ".git", "shallow"), []byte(head+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ch, err := tr.open().Chain(context.Background(), head)
	if err == nil {
		t.Fatalf("chain %+v from a shallow boundary", ch)
	}
}

// core.useReplaceRefs=true in the repository's own configuration turns
// replace refs back on after GIT_NO_REPLACE_OBJECTS; the command line must
// win over it.
func TestReplaceRefsStayOffDespiteRepoConfig(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t)
	base, bad, clean := hiddenHistory(tr)
	tr.Write("g.txt", "FORBIDDEN\n")
	withBlob := tr.Commit("add g")
	actual := tr.Git("rev-parse", withBlob+":g.txt")
	tr.Git("replace", "--graft", clean, base)
	tr.Git("replace", actual, runGitInput(t, tr.Dir, "clean\n", "hash-object", "-w", "--stdin"))
	tr.Git("config", "core.useReplaceRefs", "true")
	if got := plainGit(t, tr.Dir, "rev-parse", clean+"^"); got != base {
		t.Fatalf("setup: the graft does not take effect (parent %s)", got)
	}
	r := tr.open()
	ctx := context.Background()
	log, err := r.Log(ctx, clean, 5)
	if err != nil || len(log) < 2 || !slices.Equal(log[0].Parents, []string{bad}) {
		t.Fatalf("log %+v, %v", log, err)
	}
	if patch, err := r.DiffTrees(ctx, base, bad); err != nil || !strings.Contains(patch, "+FORBIDDEN") {
		t.Fatalf("patch %q, %v", patch, err)
	}
	if data, _, err := r.ShowFile(ctx, withBlob, "g.txt", 1024); err != nil || string(data) != "FORBIDDEN\n" {
		t.Fatalf("ShowFile = %q, %v", data, err)
	}
}

// StageAll stages what the working tree holds, whatever assume-unchanged
// and skip-worktree bits say.
func TestStageAllClearsIndexBits(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t)
	tr.Write("a.txt", "one\n")
	tr.Write("b.txt", "two\n")
	tr.Commit("files")
	tr.Git("update-index", "--assume-unchanged", "a.txt")
	tr.Git("update-index", "--skip-worktree", "b.txt")
	tr.Write("a.txt", "A changed\n")
	tr.Write("b.txt", "B changed\n")
	r := tr.open()
	if err := r.StageAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	tree, err := r.WriteTree(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if a, b := tr.Git("cat-file", "-p", tree+":a.txt"), tr.Git("cat-file", "-p", tree+":b.txt"); a != "A changed" || b != "B changed" {
		t.Fatalf("staged a=%q b=%q", a, b)
	}
	if v := tr.Git("ls-files", "-v", "a.txt", "b.txt"); v != "H a.txt\nH b.txt" {
		t.Fatalf("bits left: %q", v)
	}
}

// A skip-worktree entry whose file is absent (a sparse checkout) cannot be
// staged truthfully: StageAll refuses rather than staging a deletion.
func TestStageAllRefusesAnAbsentSkipWorktreeFile(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t)
	tr.Write("b.txt", "two\n")
	tr.Commit("file")
	tr.Git("update-index", "--skip-worktree", "b.txt")
	if err := os.Remove(filepath.Join(tr.Dir, "b.txt")); err != nil {
		t.Fatal(err)
	}
	err := tr.open().StageAll(context.Background())
	if err == nil || !strings.Contains(err.Error(), "skip-worktree") {
		t.Fatalf("err = %v", err)
	}
}
