package vcs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// sparseState is everything about a sparse main working tree that making a
// regreen worktree must leave exactly as it was: the configuration files
// sparse checkout writes, its patterns, the index entries with their flag
// tags, the effective core.sparseCheckout* settings and the files on disk.
func sparseState(t *testing.T, tr *testRepo) string {
	t.Helper()
	var sb strings.Builder
	for _, rel := range []string{"config", "config.worktree", filepath.Join("info", "sparse-checkout")} {
		b, err := os.ReadFile(filepath.Join(tr.Dir, ".git", rel)) //nolint:gosec // G304: the test's own repository
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		sb.WriteString(rel + "=" + string(b) + "\n")
	}
	sb.WriteString(tr.Git("ls-files", "-v", "-s") + "\n")
	sb.WriteString(tr.Git("config", "--get-regexp", `^core\.sparse`) + "\n")
	sb.WriteString(snapshot(t, tr))
	return sb.String()
}

// newSparseRepo makes a main working tree with files inside and outside
// src/, then restricts it to src/ with git sparse-checkout in mode ("cone"
// or "no-cone").
func newSparseRepo(t *testing.T, mode string) (*testRepo, string) {
	t.Helper()
	tr := newTestRepo(t)
	tr.Write("src/a.go", "package src\n")
	tr.Write("docs/guide.md", "guide\n")
	c := tr.Commit("files inside and outside src")
	pattern := "src"
	if mode == "no-cone" {
		pattern = "/src/"
	}
	tr.Git("sparse-checkout", "set", "--"+mode, pattern)
	if !strings.Contains(tr.Git("ls-files", "-v"), "S docs/guide.md") {
		t.Fatalf("setup: the main tree is not sparse: %s", tr.Git("ls-files", "-v"))
	}
	return tr, c
}

// A worktree of a sparse-checkout repository is a full checkout with no
// flagged index entry, and the main tree's sparse settings, patterns, index
// and files are exactly as before.
func TestAddWorktreeOfASparseRepositoryIsAFullCheckout(t *testing.T) {
	for _, mode := range []string{"cone", "no-cone"} {
		t.Run(mode, func(t *testing.T) {
			tr, c := newSparseRepo(t, mode)
			r := tr.open()
			ctx := context.Background()
			before := sparseState(t, tr)
			wt, err := r.AddWorktree(ctx, filepath.Join(t.TempDir(), "wt"), c)
			if err != nil {
				t.Fatal(err)
			}
			for _, rel := range []string{"README.md", "src/a.go", "docs/guide.md"} {
				if _, err := os.Stat(filepath.Join(wt.Dir(), filepath.FromSlash(rel))); err != nil {
					t.Errorf("%s is missing from the worktree: %v", rel, err)
				}
			}
			if flagged, err := wt.IndexFlags(ctx); err != nil || flagged {
				t.Fatalf("worktree index flags = %v, %v:\n%s", flagged, err, runGit(t, wt.Dir(), "ls-files", "-v"))
			}
			if clean, err := wt.IsClean(ctx); err != nil || !clean {
				t.Fatalf("worktree clean = %v, %v", clean, err)
			}
			if after := sparseState(t, tr); after != before {
				t.Fatalf("main tree changed:\nbefore:\n%s\nafter:\n%s", before, after)
			}
		})
	}
}

// A worktree that git turned sparse after it was made (here by the agent)
// is made a full checkout again by MakeFullCheckout.
func TestMakeFullCheckoutRestoresAWorktree(t *testing.T) {
	tr, c := newSparseRepo(t, "cone")
	r := tr.open()
	ctx := context.Background()
	wt, err := r.AddWorktree(ctx, filepath.Join(t.TempDir(), "wt"), c)
	if err != nil {
		t.Fatal(err)
	}
	runGit(t, wt.Dir(), "sparse-checkout", "set", "--cone", "src")
	if flagged, _ := wt.IndexFlags(ctx); !flagged {
		t.Fatal("setup: the worktree is not sparse")
	}
	before := sparseState(t, tr)
	if err := wt.MakeFullCheckout(ctx); err != nil {
		t.Fatal(err)
	}
	if flagged, err := wt.IndexFlags(ctx); err != nil || flagged {
		t.Fatalf("index flags = %v, %v", flagged, err)
	}
	if _, err := os.Stat(filepath.Join(wt.Dir(), "docs", "guide.md")); err != nil {
		t.Fatal(err)
	}
	if after := sparseState(t, tr); after != before {
		t.Fatalf("main tree changed:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

// Sparse checkout switched on in the shared configuration (without
// per-worktree configuration) cannot be switched off for one worktree
// without changing the developer's configuration: AddWorktree fails,
// changes nothing in the main tree and leaves no worktree behind.
func TestAddWorktreeRefusesSharedSparseConfig(t *testing.T) {
	tr := newTestRepo(t)
	tr.Write("src/a.go", "package src\n")
	c := tr.Commit("src")
	tr.Git("config", "core.sparseCheckout", "true")
	if err := os.WriteFile(filepath.Join(tr.Dir, ".git", "info", "sparse-checkout"), []byte("/src/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tr.Git("read-tree", "-mu", "HEAD")
	r := tr.open()
	ctx := context.Background()
	before := sparseState(t, tr)
	p := filepath.Join(t.TempDir(), "wt")
	_, err := r.AddWorktree(ctx, p, c)
	if err == nil || !strings.Contains(err.Error(), "core.sparseCheckout") {
		t.Fatalf("err = %v", err)
	}
	if after := sparseState(t, tr); after != before {
		t.Fatalf("main tree changed:\nbefore:\n%s\nafter:\n%s", before, after)
	}
	if trees, err := r.Worktrees(ctx); err != nil || len(trees) != 1 {
		t.Fatalf("worktrees %q, %v", trees, err)
	}
	if _, err := os.Stat(p); err == nil {
		t.Fatal("the worktree directory was left behind")
	}
}

// MakeFullCheckout never runs in the main working tree.
func TestMakeFullCheckoutRefusesTheMainTree(t *testing.T) {
	tr, _ := newSparseRepo(t, "cone")
	before := sparseState(t, tr)
	if err := tr.open().MakeFullCheckout(context.Background()); err == nil {
		t.Fatal("want error")
	}
	if after := sparseState(t, tr); after != before {
		t.Fatal("main tree changed")
	}
}
