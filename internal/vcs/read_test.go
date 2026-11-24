package vcs

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var bg = context.Background()

func TestHeadAndResolveCommit(t *testing.T) {
	tr := newTestRepo(t)
	r := tr.open()
	want := tr.Git("rev-parse", "HEAD")
	got, err := r.Head(bg)
	if err != nil || got != want {
		t.Fatalf("Head = %q, %v; want %q", got, err, want)
	}
	got, err = r.ResolveCommit(bg, want)
	if err != nil || got != want {
		t.Fatalf("ResolveCommit = %q, %v", got, err)
	}
	tree := tr.Git("rev-parse", "HEAD^{tree}")
	for name, in := range map[string]string{
		"revision syntax": "HEAD",
		"short":           want[:12],
		"upper case":      strings.ToUpper(want),
		"option":          "--all",
		"suffix":          want + "^{tree}",
		"empty":           "",
		"missing":         strings.Repeat("a", 40),
		"a tree":          tree,
	} {
		if _, err := r.ResolveCommit(bg, in); err == nil {
			t.Errorf("%s: ResolveCommit(%q) succeeded", name, in)
		}
	}
}

func TestResolveCommitRejectsBeforeRunningGit(t *testing.T) {
	// A repository whose directory does not exist makes any git call fail
	// with a different message than the validation error.
	r := &Repo{dir: filepath.Join(t.TempDir(), "missing")}
	_, err := r.ResolveCommit(bg, "HEAD")
	if err == nil || !strings.Contains(err.Error(), "full lower-case hex") {
		t.Fatalf("err = %v, want the validation error", err)
	}
}

func TestCurrentBranch(t *testing.T) {
	tr := newTestRepo(t)
	r := tr.open()
	name, ok, err := r.CurrentBranch(bg)
	if err != nil || !ok || name != "main" {
		t.Fatalf("got %q %v %v", name, ok, err)
	}
	tr.Git("checkout", "-q", "-b", "feature/x")
	if name, ok, _ = r.CurrentBranch(bg); !ok || name != "feature/x" {
		t.Fatalf("got %q %v", name, ok)
	}
	tr.Git("checkout", "-q", "--detach")
	name, ok, err = r.CurrentBranch(bg)
	if err != nil || ok || name != "" {
		t.Fatalf("detached: got %q %v %v", name, ok, err)
	}
}

func TestIsClean(t *testing.T) {
	tr := newTestRepo(t)
	r := tr.open()
	check := func(step string, want bool) {
		t.Helper()
		got, err := r.IsClean(bg)
		if err != nil || got != want {
			t.Fatalf("%s: IsClean = %v, %v; want %v", step, got, err, want)
		}
	}
	check("fresh", true)
	tr.Write(".gitignore", "ignored.txt\n")
	check("untracked .gitignore", false)
	tr.Commit("ignore")
	tr.Write("ignored.txt", "x")
	check("ignored file only", true)
	tr.Write("new.txt", "x")
	check("untracked file", false)
	tr.Git("add", "new.txt")
	check("staged", false)
	tr.Commit("add new")
	check("after commit", true)
	tr.Write("new.txt", "changed")
	check("unstaged", false)
	tr.Git("checkout", "--", "new.txt")
	tr.Write("dir/deep/file.txt", "x")
	check("untracked in a new directory", false)
	// A hostile status.showUntrackedFiles=no must not hide it.
	tr.Git("config", "status.showUntrackedFiles", "no")
	check("showUntrackedFiles=no", false)
}

func TestRemoteURL(t *testing.T) {
	tr := newTestRepo(t)
	r := tr.open()
	got, err := r.RemoteURL(bg, "origin")
	if err != nil || got != tr.Origin {
		t.Fatalf("RemoteURL = %q, %v; want %q", got, err, tr.Origin)
	}
	if _, err := r.RemoteURL(bg, "nope"); err == nil {
		t.Error("unknown remote succeeded")
	}
	if _, err := r.RemoteURL(bg, "--all"); err == nil {
		t.Error("option-like remote succeeded")
	}
}

func TestUpstream(t *testing.T) {
	tr := newTestRepo(t)
	r := tr.open()
	remote, branch, ok, err := r.Upstream(bg, "main")
	if err != nil || !ok || remote != "origin" || branch != "main" {
		t.Fatalf("got %q %q %v %v", remote, branch, ok, err)
	}
	tr.Git("checkout", "-q", "-b", "local-only")
	if _, _, ok, err = r.Upstream(bg, "local-only"); err != nil || ok {
		t.Fatalf("no upstream: ok=%v err=%v", ok, err)
	}
	if _, _, _, err = r.Upstream(bg, "-x"); err == nil {
		t.Error("option-like branch succeeded")
	}
}

func TestUpstreamHostileConfig(t *testing.T) {
	tr := newTestRepo(t)
	r := tr.open()
	tr.Git("config", "branch.main.merge", "refs/heads/main:refs/heads/hijack")
	if _, _, ok, err := r.Upstream(bg, "main"); err == nil || ok {
		t.Errorf("hostile merge value: ok=%v err=%v", ok, err)
	}
	tr.Git("config", "branch.main.merge", "refs/heads/main")
	tr.Git("config", "branch.main.remote", ".")
	if _, _, ok, err := r.Upstream(bg, "main"); err != nil || ok {
		t.Errorf("local upstream: ok=%v err=%v, want ok=false and no error", ok, err)
	}
}

func TestRemoteDefault(t *testing.T) {
	tr := newTestRepo(t)
	r := tr.open()
	branch, commit, err := r.RemoteDefault(bg, "origin")
	if err != nil || branch != "main" || commit != tr.Git("rev-parse", "HEAD") {
		t.Fatalf("got %q %q %v", branch, commit, err)
	}
	if _, _, err := r.RemoteDefault(bg, "-x"); err == nil {
		t.Error("option-like remote succeeded")
	}
	if _, _, err := r.RemoteDefault(bg, "nope"); err == nil {
		t.Error("unknown remote succeeded")
	}
}

func TestParseLsRemote(t *testing.T) {
	sha := strings.Repeat("ab", 20)
	b, c, err := parseLsRemote("ref: refs/heads/trunk\tHEAD\n" + sha + "\tHEAD\n")
	if err != nil || b != "trunk" || c != sha {
		t.Fatalf("got %q %q %v", b, c, err)
	}
	for name, in := range map[string]string{
		"empty":       "",
		"no symref":   sha + "\tHEAD\n",
		"no sha":      "ref: refs/heads/trunk\tHEAD\n",
		"bad sha":     "ref: refs/heads/trunk\tHEAD\nZZ\tHEAD\n",
		"not a head":  "ref: refs/tags/v1\tHEAD\n" + sha + "\tHEAD\n",
		"upper sha":   "ref: refs/heads/trunk\tHEAD\n" + strings.ToUpper(sha) + "\tHEAD\n",
		"dash branch": "ref: refs/heads/-x\tHEAD\n" + sha + "\tHEAD\n",
		"refspec":     "ref: refs/heads/a:refs/heads/b\tHEAD\n" + sha + "\tHEAD\n",
	} {
		if _, _, err := parseLsRemote(in); err == nil {
			t.Errorf("%s: parsed without error", name)
		}
	}
}

func TestEnsureCommit(t *testing.T) {
	tr := newTestRepo(t)
	// A second clone that has not seen the next commit.
	other := filepath.Join(t.TempDir(), "other")
	runGit(t, filepath.Dir(other), "clone", "-q", tr.Origin, other)
	r, err := Open(bg, other)
	if err != nil {
		t.Fatal(err)
	}
	have := tr.Git("rev-parse", "HEAD")
	if err := r.EnsureCommit(bg, "origin", "main", have); err != nil {
		t.Fatalf("present commit: %v", err)
	}

	tr.Write("new.txt", "x")
	next := tr.Commit("next")
	tr.Git("push", "-q", "origin", "main")
	refsBefore := runGit(t, other, "for-each-ref")
	if err := r.EnsureCommit(bg, "origin", "main", next); err != nil {
		t.Fatalf("missing commit: %v", err)
	}
	if got := runGit(t, other, "for-each-ref"); got != refsBefore {
		t.Errorf("refs changed:\nbefore:\n%s\nafter:\n%s", refsBefore, got)
	}
	if _, err := os.Stat(filepath.Join(other, ".git", "FETCH_HEAD")); err != nil {
		t.Errorf("FETCH_HEAD missing: %v", err)
	}

	// A commit the remote does not have is an error, after one fetch.
	if err := r.EnsureCommit(bg, "origin", "main", strings.Repeat("c", 40)); err == nil {
		t.Error("unknown commit succeeded")
	}
	for _, c := range []struct{ remote, branch, commit string }{
		{"-x", "main", next}, {"origin", "-x", next}, {"origin", "main:refs/heads/x", next}, {"origin", "main", "HEAD"}, {"origin", "", next},
	} {
		if err := r.EnsureCommit(bg, c.remote, c.branch, c.commit); err == nil {
			t.Errorf("EnsureCommit(%q, %q, %q) succeeded", c.remote, c.branch, c.commit)
		}
	}
}

func TestEnsureCommitIgnoresConfiguredRefspec(t *testing.T) {
	tr := newTestRepo(t)
	other := filepath.Join(t.TempDir(), "other")
	runGit(t, filepath.Dir(other), "clone", "-q", tr.Origin, other)
	r, err := Open(bg, other)
	if err != nil {
		t.Fatal(err)
	}
	// Hostile configuration: map the fetched branch onto a local branch.
	runGit(t, other, "config", "--add", "remote.origin.fetch", "+refs/heads/main:refs/heads/hijacked")
	tr.Write("new.txt", "x")
	next := tr.Commit("next")
	tr.Git("push", "-q", "origin", "main")
	before := runGit(t, other, "for-each-ref")
	if err := r.EnsureCommit(bg, "origin", "main", next); err != nil {
		t.Fatal(err)
	}
	if got := runGit(t, other, "for-each-ref"); got != before {
		t.Errorf("refs changed:\nbefore:\n%s\nafter:\n%s", before, got)
	}
}

func TestShowFile(t *testing.T) {
	tr := newTestRepo(t)
	tr.Write("dir/a.txt", "alpha\n")
	tr.Write("run.sh", "#!/bin/sh\n")
	tr.Write("big.txt", strings.Repeat("x", 100))
	tr.Git("add", "-A")
	tr.Git("update-index", "--chmod=+x", "run.sh")
	// A symlink entry made without touching the filesystem (works on Windows).
	target := runGitInput(t, tr.Dir, "dir/a.txt", "hash-object", "-w", "--stdin")
	tr.Git("update-index", "--add", "--cacheinfo", "120000,"+target+",link")
	// Commit without "add -A", which would drop the entry that has no file.
	tr.Git("commit", "-q", "-m", "files")
	commit := tr.Git("rev-parse", "HEAD")
	r := tr.open()

	data, found, err := r.ShowFile(bg, commit, "dir/a.txt", 1024)
	if err != nil || !found || string(data) != "alpha\n" {
		t.Fatalf("regular: %q %v %v", data, found, err)
	}
	if data, found, err = r.ShowFile(bg, commit, "run.sh", 1024); err != nil || !found || string(data) != "#!/bin/sh\n" {
		t.Fatalf("executable: %q %v %v", data, found, err)
	}
	if data, found, err = r.ShowFile(bg, commit, "nope.txt", 1024); err != nil || found || data != nil {
		t.Fatalf("missing: %q %v %v", data, found, err)
	}
	if _, found, err = r.ShowFile(bg, commit, "link", 1024); err == nil || found || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("symlink: found=%v err=%v", found, err)
	}
	if _, found, err = r.ShowFile(bg, commit, "dir", 1024); err == nil || found || !strings.Contains(err.Error(), "tree") {
		t.Fatalf("tree: found=%v err=%v", found, err)
	}
	if _, found, err = r.ShowFile(bg, commit, "big.txt", 99); err == nil || found {
		t.Fatalf("too big: found=%v err=%v", found, err)
	}
	if data, _, err = r.ShowFile(bg, commit, "big.txt", 100); err != nil || len(data) != 100 {
		t.Fatalf("exactly at the limit: %d %v", len(data), err)
	}
	if _, _, err = r.ShowFile(bg, "HEAD", "dir/a.txt", 1024); err == nil {
		t.Error("revision syntax accepted")
	}
	// Pathspec magic is plain text: ":(top)..." is not a way to name a file.
	if _, found, err = r.ShowFile(bg, commit, ":(top)dir/a.txt", 1024); found || err != nil {
		t.Fatalf("pathspec magic: found=%v err=%v", found, err)
	}
	// A path that looks like an option is only ever data after "--".
	tr.Write("-dash.txt", "d")
	commit = tr.Commit("dash")
	if data, found, err = r.ShowFile(bg, commit, "-dash.txt", 1024); err != nil || !found || string(data) != "d" {
		t.Fatalf("dash file: %q %v %v", data, found, err)
	}
}

func TestListFiles(t *testing.T) {
	tr := newTestRepo(t)
	tr.Write("a b.txt", "1")
	tr.Write("dir/ünï.txt", "2")
	tr.Write("dir/sub/c.txt", "3")
	commit := tr.Commit("files")
	got, err := tr.open().ListFiles(bg, commit)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"README.md", "a b.txt", "dir/ünï.txt", "dir/sub/c.txt"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for _, w := range want {
		if _, ok := got[w]; !ok {
			t.Errorf("%q missing from %v", w, got)
		}
	}
	if _, err := tr.open().ListFiles(bg, "HEAD"); err == nil {
		t.Error("revision syntax accepted")
	}
}

func TestIsAncestorAndTreeOf(t *testing.T) {
	tr := newTestRepo(t)
	first := tr.Git("rev-parse", "HEAD")
	tr.Write("x.txt", "x")
	second := tr.Commit("second")
	tr.Git("checkout", "-q", "-b", "side", first)
	tr.Write("y.txt", "y")
	side := tr.Commit("side")
	r := tr.open()
	for _, c := range []struct {
		a, d string
		want bool
	}{{first, second, true}, {second, first, false}, {first, first, true}, {second, side, false}} {
		got, err := r.IsAncestor(bg, c.a, c.d)
		if err != nil || got != c.want {
			t.Errorf("IsAncestor(%.7s, %.7s) = %v, %v; want %v", c.a, c.d, got, err, c.want)
		}
	}
	if _, err := r.IsAncestor(bg, strings.Repeat("a", 40), second); err == nil {
		t.Error("unknown commit: want an error, not false")
	}
	if _, err := r.IsAncestor(bg, "HEAD", second); err == nil {
		t.Error("revision syntax accepted")
	}
	tree, err := r.TreeOf(bg, second)
	if err != nil || tree != tr.Git("rev-parse", second+"^{tree}") {
		t.Fatalf("TreeOf = %q, %v", tree, err)
	}
	if _, err := r.TreeOf(bg, "HEAD"); err == nil {
		t.Error("revision syntax accepted")
	}
}

func TestEnsureCommitCannotWriteRefsThroughBranchName(t *testing.T) {
	tr := newTestRepo(t)
	other := filepath.Join(t.TempDir(), "other")
	runGit(t, filepath.Dir(other), "clone", "-q", tr.Origin, other)
	r, err := Open(bg, other)
	if err != nil {
		t.Fatal(err)
	}
	tr.Write("new.txt", "x")
	next := tr.Commit("next")
	tr.Git("push", "-q", "origin", "main")
	before := runGit(t, other, "for-each-ref")
	for _, branch := range []string{"main:refs/heads/x", "main:refs/heads/main", "*", "refs/heads/*:refs/heads/*"} {
		if err := r.EnsureCommit(bg, "origin", branch, next); err == nil {
			t.Errorf("branch %q accepted", branch)
		}
	}
	if got := runGit(t, other, "for-each-ref"); got != before {
		t.Errorf("refs changed:\nbefore:\n%s\nafter:\n%s", before, got)
	}
}
