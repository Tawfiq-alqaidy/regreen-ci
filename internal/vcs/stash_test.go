package vcs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// SetAside puts tracked edits, staged files and untracked files into a
// stash entry with the given message, leaves ignored files where they are
// and the tree clean at HEAD; popping the entry gives the bytes back.
func TestSetAside(t *testing.T) {
	tr := newTestRepo(t)
	r := tr.open()
	ctx := context.Background()
	tr.Write(".gitignore", "ignored.txt\n")
	tr.Write("gone.txt", "g\n")
	head := tr.Commit("ignore")
	if err := os.Remove(filepath.Join(tr.Dir, "gone.txt")); err != nil {
		t.Fatal(err)
	}
	tr.Write("ignored.txt", "keep\n")
	tr.Write("README.md", "changed\n")
	tr.Write("staged.txt", "s\n")
	tr.Git("add", "staged.txt")
	tr.Write("untracked/dir/f.txt", "u\n")

	hash, err := r.SetAside(ctx, "regreen: set aside for a test")
	if err != nil {
		t.Fatal(err)
	}
	if !isFullHex(hash) || tr.Git("rev-parse", "refs/stash") != hash {
		t.Fatalf("hash %q, refs/stash %q", hash, tr.Git("rev-parse", "refs/stash"))
	}
	if clean, err := r.IsClean(ctx); err != nil || !clean {
		t.Fatalf("not clean: %s", tr.Git("status", "--short"))
	}
	if mustHead(t, r) != head {
		t.Fatal("HEAD moved")
	}
	if b, _ := os.ReadFile(filepath.Join(tr.Dir, "ignored.txt")); string(b) != "keep\n" {
		t.Fatalf("ignored file = %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(tr.Dir, "gone.txt")); string(b) != "g\n" {
		t.Fatalf("deleted file not restored to HEAD: %q", b)
	}
	if list := tr.Git("stash", "list"); !strings.Contains(list, "regreen: set aside for a test") {
		t.Fatalf("stash list %q", list)
	}
	tr.Git("stash", "pop", "-q", "--index")
	for rel, want := range map[string]string{"README.md": "changed\n", "staged.txt": "s\n", "untracked/dir/f.txt": "u\n", "ignored.txt": "keep\n"} {
		if b, _ := os.ReadFile(filepath.Join(tr.Dir, filepath.FromSlash(rel))); string(b) != want { //nolint:gosec // G304: the test's own repository
			t.Errorf("%s after pop = %q, want %q", rel, b, want)
		}
	}
	if _, err := os.Stat(filepath.Join(tr.Dir, "gone.txt")); err == nil {
		t.Error("gone.txt came back after pop")
	}
	if got := tr.Git("diff", "--cached", "--name-only"); got != "staged.txt" {
		t.Errorf("index after pop: %q", got)
	}
}

// With nothing to set aside, SetAside makes no entry and returns "".
func TestSetAsideNothing(t *testing.T) {
	tr := newTestRepo(t)
	hash, err := tr.open().SetAside(context.Background(), "nothing")
	if err != nil || hash != "" {
		t.Fatalf("hash %q, err %v", hash, err)
	}
	if list := tr.Git("stash", "list"); list != "" {
		t.Fatalf("stash list %q", list)
	}
}

// Like RestoreClean, SetAside refuses around flagged entries and changes
// nothing.
func TestSetAsideRefusesIndexFlags(t *testing.T) {
	for _, flag := range []string{"--assume-unchanged", "--skip-worktree"} {
		t.Run(flag, func(t *testing.T) {
			tr := newTestRepo(t)
			tr.Git("update-index", flag, "README.md")
			tr.Write("README.md", "override\n")
			tr.Write("new.txt", "n\n")
			before := snapshot(t, tr)
			_, err := tr.open().SetAside(context.Background(), "m")
			if !errors.Is(err, ErrIndexFlags) {
				t.Fatalf("err = %v", err)
			}
			if after := snapshot(t, tr); after != before {
				t.Fatalf("changed:\n%s\n%s", before, after)
			}
			if list := tr.Git("stash", "list"); list != "" {
				t.Fatalf("stash list %q", list)
			}
		})
	}
}

// A message with a line break is refused.
func TestSetAsideRejectsABadMessage(t *testing.T) {
	tr := newTestRepo(t)
	tr.Write("README.md", "changed\n")
	for _, m := range []string{"", "two\nlines"} {
		if _, err := tr.open().SetAside(context.Background(), m); err == nil {
			t.Errorf("message %q accepted", m)
		}
	}
}
