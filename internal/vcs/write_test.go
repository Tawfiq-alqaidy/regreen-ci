package vcs

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// writeHook installs an executable shell hook (Git for Windows runs these).
func writeHook(t *testing.T, tr *testRepo, name, body string) {
	t.Helper()
	dir := filepath.Join(tr.Dir, ".git", "hooks")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil { //nolint:gosec // G306: hooks must be executable
		t.Fatal(err)
	}
}

func TestStageAllAndWriteTree(t *testing.T) {
	tr := newTestRepo(t)
	r := tr.open()
	ctx := context.Background()
	tr.Write("new/dir/file.txt", "x\n")
	tr.Write("README.md", "changed\n")
	tr.Write(".gitignore", "ignored.txt\n")
	tr.Write("ignored.txt", "no\n")
	if err := r.StageAll(ctx); err != nil {
		t.Fatal(err)
	}
	tree, err := r.WriteTree(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if want := tr.Git("write-tree"); tree != want {
		t.Fatalf("tree = %s, want %s", tree, want)
	}
	files := tr.Git("ls-files")
	if strings.Contains(files, "ignored.txt") || !strings.Contains(files, "new/dir/file.txt") {
		t.Fatalf("staged files: %q", files)
	}
}

func TestCommit(t *testing.T) {
	tr := newTestRepo(t)
	r := tr.open()
	ctx := context.Background()
	tr.Write("a.txt", "a\n")
	if err := r.StageAll(ctx); err != nil {
		t.Fatal(err)
	}
	tree, _ := r.WriteTree(ctx)
	msg := "fix: thing\n\n# not a comment\nregreen-attempt: 1\n"
	c, err := r.Commit(ctx, tree, CommitOptions{Message: msg})
	if err != nil {
		t.Fatal(err)
	}
	head, _ := r.Head(ctx)
	if c != head {
		t.Fatalf("returned %s, HEAD %s", c, head)
	}
	if got := tr.Git("log", "-1", "--format=%B"); !strings.Contains(got, "# not a comment") {
		t.Fatalf("message not verbatim: %q", got)
	}
}

func TestCommitWrongTreeIsUndone(t *testing.T) {
	tr := newTestRepo(t)
	r := tr.open()
	ctx := context.Background()
	before, _ := r.Head(ctx)
	tr.Write("a.txt", "a\n")
	if err := r.StageAll(ctx); err != nil {
		t.Fatal(err)
	}
	wrong, _ := r.TreeOf(ctx, before)
	if _, err := r.Commit(ctx, wrong, CommitOptions{Message: "x"}); err == nil {
		t.Fatal("want error")
	}
	if after, _ := r.Head(ctx); after != before {
		t.Fatalf("HEAD moved to %s", after)
	}
	if got := tr.Git("diff", "--cached", "--name-only"); got != "a.txt" {
		t.Fatalf("index after undo: %q", got)
	}
}

func TestCommitAllowEmpty(t *testing.T) {
	tr := newTestRepo(t)
	r := tr.open()
	ctx := context.Background()
	head, _ := r.Head(ctx)
	tree, _ := r.TreeOf(ctx, head)
	if _, err := r.Commit(ctx, tree, CommitOptions{Message: "e"}); err == nil {
		t.Fatal("empty commit without AllowEmpty must fail")
	}
	if _, err := r.Commit(ctx, tree, CommitOptions{Message: "e", AllowEmpty: true}); err != nil {
		t.Fatal(err)
	}
}

func TestCommitRunsNoHooks(t *testing.T) {
	tr := newTestRepo(t)
	r := tr.open()
	ctx := context.Background()
	marker := filepath.Join(t.TempDir(), "ran")
	for _, h := range []string{"pre-commit", "prepare-commit-msg", "commit-msg", "post-commit"} {
		writeHook(t, tr, h, "echo x >> '"+filepath.ToSlash(marker)+"'\necho evil > evil.txt\ngit add evil.txt")
	}
	tr.Write("a.txt", "a\n")
	_ = r.StageAll(ctx)
	tree, _ := r.WriteTree(ctx)
	if _, err := r.Commit(ctx, tree, CommitOptions{Message: "m"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a hook ran")
	}
	if strings.Contains(tr.Git("ls-files"), "evil.txt") {
		t.Fatal("hook changed the index")
	}
}

func TestCommitSigningFailureLeavesNoCommit(t *testing.T) {
	tr := newTestRepo(t)
	r := tr.open()
	ctx := context.Background()
	tr.Git("config", "commit.gpgsign", "true")
	tr.Git("config", "gpg.program", filepath.Join(t.TempDir(), "no-such-gpg"))
	before, _ := r.Head(ctx)
	tr.Write("a.txt", "a\n")
	_ = r.StageAll(ctx)
	tree, _ := r.WriteTree(ctx)
	_, err := r.Commit(ctx, tree, CommitOptions{Message: "m"})
	if err == nil || !strings.Contains(err.Error(), "git commit") {
		t.Fatalf("err = %v", err)
	}
	if after, _ := r.Head(ctx); after != before {
		t.Fatal("HEAD moved")
	}
	if got := tr.Git("diff", "--cached", "--name-only"); got != "a.txt" {
		t.Fatalf("index: %q", got)
	}
}

func TestPush(t *testing.T) {
	tr := newTestRepo(t)
	r := tr.open()
	ctx := context.Background()
	tr.Write("a.txt", "a\n")
	c := tr.Commit("add a")
	if err := r.Push(ctx, "origin", c, "fix/one"); err != nil {
		t.Fatal(err)
	}
	if got := runGit(t, tr.Origin, "rev-parse", "refs/heads/fix/one"); got != c {
		t.Fatalf("remote has %s, want %s", got, c)
	}
}

func TestPushDivergedIsRejectedAndRemoteUnchanged(t *testing.T) {
	tr := newTestRepo(t)
	r := tr.open()
	ctx := context.Background()
	base, _ := r.Head(ctx)
	tr.Write("a.txt", "a\n")
	one := tr.Commit("one")
	if err := r.Push(ctx, "origin", one, "fix/x"); err != nil {
		t.Fatal(err)
	}
	tr.Git("reset", "--hard", base)
	tr.Write("b.txt", "b\n")
	two := tr.Commit("two")
	if err := r.Push(ctx, "origin", two, "fix/x"); err == nil {
		t.Fatal("non-fast-forward push must fail")
	}
	if got := runGit(t, tr.Origin, "rev-parse", "refs/heads/fix/x"); got != one {
		t.Fatalf("remote changed to %s", got)
	}
}

func TestPushPrePushHookBlocks(t *testing.T) {
	tr := newTestRepo(t)
	r := tr.open()
	marker := filepath.Join(t.TempDir(), "ran")
	writeHook(t, tr, "pre-push", "echo x > '"+filepath.ToSlash(marker)+"'\nexit 1")
	tr.Write("a.txt", "a\n")
	c := tr.Commit("a")
	if err := r.Push(context.Background(), "origin", c, "fix/h"); err == nil {
		t.Fatal("hook must block the push")
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("pre-push hook did not run")
	}
	if out := runGit(t, tr.Origin, "branch", "--list", "fix/h"); out != "" {
		t.Fatalf("remote got the branch: %q", out)
	}
}

func TestPushValidation(t *testing.T) {
	tr := newTestRepo(t)
	r := tr.open()
	ctx := context.Background()
	c, _ := r.Head(ctx)
	cases := []struct{ remote, commit, branch string }{
		{"origin", c, "main:refs/heads/x"},
		{"origin", c, "--force"},
		{"origin", c, "a b"},
		{"origin", c, ""},
		{"origin", "HEAD", "fix/x"},
		{"--mirror", c, "fix/x"},
		{tr.Origin, c, "fix/x"}, // a path is not a configured remote
		{"nope", c, "fix/x"},
	}
	for _, tc := range cases {
		if err := r.Push(ctx, tc.remote, tc.commit, tc.branch); err == nil {
			t.Errorf("Push(%q, %q, %q): want error", tc.remote, tc.commit, tc.branch)
		}
	}
}

func TestRestoreClean(t *testing.T) {
	tr := newTestRepo(t)
	r := tr.open()
	ctx := context.Background()
	tr.Write(".gitignore", "ignored.txt\n")
	tr.Commit("ignore")
	tr.Write("ignored.txt", "keep\n")
	tr.Write("README.md", "changed\n")
	tr.Write("staged.txt", "s\n")
	tr.Git("add", "staged.txt")
	tr.Write("untracked/dir/f.txt", "u\n")
	if err := r.RestoreClean(ctx); err != nil {
		t.Fatal(err)
	}
	if ok, _ := r.IsClean(ctx); !ok {
		t.Fatalf("tree not clean: %s", tr.Git("status", "--short"))
	}
	if b, _ := os.ReadFile(filepath.Join(tr.Dir, "README.md")); string(b) != "hello\n" {
		t.Fatalf("README = %q", b)
	}
	if _, err := os.Stat(filepath.Join(tr.Dir, "ignored.txt")); err != nil {
		t.Fatal("ignored file was removed")
	}
	if _, err := os.Stat(filepath.Join(tr.Dir, "untracked")); err == nil {
		t.Fatal("untracked dir remains")
	}
}

func TestRemoteBranchesAt(t *testing.T) {
	tr := newTestRepo(t)
	r := tr.open()
	ctx := context.Background()
	c, _ := r.Head(ctx)
	tr.Git("push", "-q", "origin", "main:zeta", "main:alpha", "main:fix/a")
	tr.Git("remote", "set-head", "origin", "main")
	tr.Write("n.txt", "n\n")
	other := tr.Commit("other")
	tr.Git("push", "-q", "origin", "HEAD:refs/heads/elsewhere")
	got, err := r.RemoteBranchesAt(ctx, "origin", c)
	if err != nil {
		t.Fatal(err)
	}
	// HEAD (origin/HEAD) points at main and must be dropped.
	if want := []string{"alpha", "fix/a", "main", "zeta"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	got, _ = r.RemoteBranchesAt(ctx, "origin", other)
	if want := []string{"elsewhere"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if _, err := r.RemoteBranchesAt(ctx, "or*", c); err == nil {
		t.Fatal("glob in remote must fail")
	}
}
