package vcs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// indexFlagBits are the two index bits a developer sets to keep a local
// override out of commits, with the update-index flag that sets each.
var indexFlagBits = []struct{ name, flag string }{
	{"assume-unchanged", "--assume-unchanged"},
	{"skip-worktree", "--skip-worktree"},
}

func TestIndexFlags(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("none", func(t *testing.T) {
		t.Parallel()
		tr := newTestRepo(t)
		if got, err := tr.open().IndexFlags(ctx); err != nil || got {
			t.Fatalf("IndexFlags = %v, %v; want false", got, err)
		}
	})
	for _, bit := range indexFlagBits {
		t.Run(bit.name, func(t *testing.T) {
			t.Parallel()
			tr := newTestRepo(t)
			tr.Write("local.conf", "default\n")
			tr.Commit("local config")
			tr.Git("update-index", bit.flag, "local.conf")
			if got, err := tr.open().IndexFlags(ctx); err != nil || !got {
				t.Fatalf("IndexFlags = %v, %v; want true", got, err)
			}
		})
	}
}

// A repository with a few hundred thousand paths lists more than the
// default output cap; IndexFlags still reads it to the end and finds a bit
// on the last entry.
func TestIndexFlagsReadsALargeIndex(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t)
	blob := runGitInput(t, tr.Dir, "x\n", "hash-object", "-w", "--stdin")
	const n = 300000
	var info strings.Builder
	prefix := strings.Repeat("p", 50)
	for i := range n { // sorted, so update-index stays fast
		fmt.Fprintf(&info, "100644 %s\t%s-%06d.txt\n", blob, prefix, i)
	}
	runGitInput(t, tr.Dir, info.String(), "update-index", "--index-info")
	r := tr.open()
	ctx := context.Background()
	if got, err := r.IndexFlags(ctx); err != nil || got {
		t.Fatalf("IndexFlags = %v, %v; want false", got, err)
	}
	tr.Git("update-index", "--skip-worktree", fmt.Sprintf("%s-%06d.txt", prefix, n-1))
	if got, err := r.IndexFlags(ctx); err != nil || !got {
		t.Fatalf("IndexFlags = %v, %v; want true", got, err)
	}
}

// indexSnapshot is what StageAll and RestoreClean must leave alone in a
// repository whose index has flag bits.
type indexSnapshot struct{ index, entries, files string }

func snapshotIndex(t *testing.T, tr *testRepo, files ...string) indexSnapshot {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(tr.Dir, ".git", "index"))
	if err != nil {
		t.Fatal(err)
	}
	var contents strings.Builder
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join(tr.Dir, filepath.FromSlash(f)))
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&contents, "%s=%q\n", f, b)
	}
	return indexSnapshot{index: string(raw), entries: tr.Git("ls-files", "-s", "-v"), files: contents.String()}
}

// StageAll never stages around a flag bit and never clears one: it
// refuses, and leaves the index, the bits and the files byte-identical.
func TestStageAllRefusesIndexFlags(t *testing.T) {
	t.Parallel()
	for _, bit := range indexFlagBits {
		t.Run(bit.name, func(t *testing.T) {
			t.Parallel()
			tr := newTestRepo(t)
			tr.Write("local.conf", "default\n")
			tr.Commit("local config")
			tr.Git("update-index", bit.flag, "local.conf")
			tr.Write("local.conf", "developer's override\n")
			tr.Write("README.md", "an edit\n")
			tr.Write("new.txt", "untracked\n")
			before := snapshotIndex(t, tr, "local.conf", "README.md", "new.txt")
			err := tr.open().StageAll(context.Background())
			if !errors.Is(err, ErrIndexFlags) {
				t.Fatalf("err = %v, want ErrIndexFlags", err)
			}
			if after := snapshotIndex(t, tr, "local.conf", "README.md", "new.txt"); after != before {
				t.Fatalf("changed:\nbefore %+v\nafter  %+v", before, after)
			}
		})
	}
}

// RestoreClean (reset --hard and clean) would overwrite a flagged file
// with HEAD's content; it refuses instead and changes nothing.
func TestRestoreCleanRefusesIndexFlags(t *testing.T) {
	t.Parallel()
	for _, bit := range indexFlagBits {
		t.Run(bit.name, func(t *testing.T) {
			t.Parallel()
			tr := newTestRepo(t)
			tr.Write("local.conf", "default\n")
			tr.Commit("local config")
			tr.Git("update-index", bit.flag, "local.conf")
			tr.Write("local.conf", "developer's override\n")
			tr.Write("README.md", "an edit\n")
			tr.Write("new.txt", "untracked\n")
			before := snapshotIndex(t, tr, "local.conf", "README.md", "new.txt")
			err := tr.open().RestoreClean(context.Background())
			if !errors.Is(err, ErrIndexFlags) {
				t.Fatalf("err = %v, want ErrIndexFlags", err)
			}
			if after := snapshotIndex(t, tr, "local.conf", "README.md", "new.txt"); after != before {
				t.Fatalf("changed:\nbefore %+v\nafter  %+v", before, after)
			}
		})
	}
}
