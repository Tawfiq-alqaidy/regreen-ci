package vcs

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// snapshot captures what must not change in the main tree.
func snapshot(t *testing.T, tr *testRepo) string {
	t.Helper()
	var sb strings.Builder
	sb.WriteString(tr.Git("rev-parse", "HEAD") + "\n")
	sb.WriteString(tr.Git("symbolic-ref", "-q", "HEAD") + "\n")
	sb.WriteString(tr.Git("ls-files", "-s") + "\n")
	sb.WriteString(tr.Git("status", "--porcelain=v1", "-uall") + "\n")
	_ = filepath.WalkDir(tr.Dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			if d != nil && d.IsDir() && d.Name() == ".git" {
				return filepath.SkipDir
			}
			return err
		}
		b, _ := os.ReadFile(p) //nolint:gosec // G304: test walks its own temp dir
		sb.WriteString(p + "=" + string(b) + "\n")
		return nil
	})
	return sb.String()
}

func TestWorktreeIsolation(t *testing.T) {
	tr := newTestRepo(t)
	r := tr.open()
	ctx := context.Background()
	base, _ := r.Head(ctx)
	tr.Write("README.md", "dirty\n")
	tr.Write("untracked.txt", "u\n")
	tr.Write("staged.txt", "s\n")
	tr.Git("add", "staged.txt")
	before := snapshot(t, tr)

	wtPath := filepath.Join(t.TempDir(), "deep", "wt")
	wt, err := r.AddWorktree(ctx, wtPath, base)
	if err != nil {
		t.Fatal(err)
	}
	if !samePath(t, wt.Dir(), wtPath) {
		t.Fatalf("worktree dir %q, want %q", wt.Dir(), wtPath)
	}
	if h, _ := wt.Head(ctx); h != base {
		t.Fatalf("worktree HEAD %s", h)
	}
	if _, ok, _ := wt.CurrentBranch(ctx); ok {
		t.Fatal("worktree must be detached")
	}
	if b, _ := os.ReadFile(filepath.Join(wt.Dir(), "README.md")); string(b) != "hello\n" {
		t.Fatalf("worktree README = %q", b)
	}
	if err := os.WriteFile(filepath.Join(wt.Dir(), "w.txt"), []byte("w\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := wt.StageAll(ctx); err != nil {
		t.Fatal(err)
	}
	tree, _ := wt.WriteTree(ctx)
	if _, err := wt.Commit(ctx, tree, CommitOptions{Message: "in worktree"}); err != nil {
		t.Fatal(err)
	}
	if after := snapshot(t, tr); after != before {
		t.Fatalf("main tree changed:\nbefore:\n%s\nafter:\n%s", before, after)
	}
	if err := r.RemoveWorktree(ctx, wtPath); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(wtPath); err == nil {
		t.Fatal("worktree directory remains")
	}
	if got := tr.Git("worktree", "list", "--porcelain"); strings.Count(got, "worktree ") != 1 {
		t.Fatalf("worktree list: %s", got)
	}
}

func TestAddWorktreeRefusesInsideRepo(t *testing.T) {
	tr := newTestRepo(t)
	r := tr.open()
	base, _ := r.Head(context.Background())
	for _, p := range []string{
		filepath.Join(tr.Dir, "sub", "wt"),
		tr.Dir,
		filepath.Join(tr.Dir, "..", filepath.Base(tr.Dir), "x"),
	} {
		if _, err := r.AddWorktree(context.Background(), p, base); err == nil {
			t.Errorf("AddWorktree(%q): want error", p)
		}
	}
	if _, err := os.Stat(filepath.Join(tr.Dir, "sub")); err == nil {
		t.Error("refused path left a directory behind")
	}
}

func TestAddWorktreeRefusesSymlinkIntoRepo(t *testing.T) {
	tr := newTestRepo(t)
	r := tr.open()
	base, _ := r.Head(context.Background())
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(tr.Dir, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := r.AddWorktree(context.Background(), filepath.Join(link, "wt"), base); err == nil {
		t.Fatal("want error for a path that reaches the repo through a symlink")
	}
}

func TestAddWorktreeRejectsBadCommit(t *testing.T) {
	tr := newTestRepo(t)
	r := tr.open()
	if _, err := r.AddWorktree(context.Background(), filepath.Join(t.TempDir(), "wt"), "HEAD"); err == nil {
		t.Fatal("want error")
	}
}

func TestAddWorktreeRunsNoHooks(t *testing.T) {
	tr := newTestRepo(t)
	r := tr.open()
	base, _ := r.Head(context.Background())
	marker := filepath.Join(t.TempDir(), "ran")
	writeHook(t, tr, "post-checkout", "echo x > '"+filepath.ToSlash(marker)+"'")
	if _, err := r.AddWorktree(context.Background(), filepath.Join(t.TempDir(), "wt"), base); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("post-checkout hook ran")
	}
}

func TestCheckoutDetached(t *testing.T) {
	tr := newTestRepo(t)
	r := tr.open()
	ctx := context.Background()
	first, _ := r.Head(ctx)
	tr.Write("two.txt", "2\n")
	tr.Commit("two")
	if err := r.CheckoutDetached(ctx, first); err != nil {
		t.Fatal(err)
	}
	if h, _ := r.Head(ctx); h != first {
		t.Fatalf("HEAD %s", h)
	}
	if _, ok, _ := r.CurrentBranch(ctx); ok {
		t.Fatal("must be detached")
	}
	if _, err := os.Stat(filepath.Join(tr.Dir, "two.txt")); err == nil {
		t.Fatal("two.txt remains")
	}
	if err := r.CheckoutDetached(ctx, "main"); err == nil {
		t.Fatal("non-hex revision must fail")
	}
}

func TestRemoveWorktreeNotForced(t *testing.T) {
	tr := newTestRepo(t)
	r := tr.open()
	ctx := context.Background()
	base, _ := r.Head(ctx)
	p := filepath.Join(t.TempDir(), "wt")
	wt, err := r.AddWorktree(ctx, p, base)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt.Dir(), "dirty.txt"), []byte("d\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.RemoveWorktree(ctx, p); err == nil {
		t.Fatal("a worktree with untracked files must not be removed without force")
	}
	if _, err := os.Stat(filepath.Join(wt.Dir(), "dirty.txt")); err != nil {
		t.Fatal("dirty file lost")
	}
}
