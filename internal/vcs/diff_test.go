package vcs

import (
	"errors"
	"strings"
	"testing"

	"github.com/Tawfiq-alqaidy/regreen-ci/internal/policy"
)

// diffFixture builds a base commit and a head commit that modify, add and
// delete files, including names with spaces and non-ASCII letters.
func diffFixture(t *testing.T) (tr *testRepo, base, head string) {
	t.Helper()
	tr = newTestRepo(t)
	tr.Write("mod.txt", "one\ntwo\nthree\n")
	tr.Write("gone.txt", "a\nb\n")
	tr.Write("with space.txt", "x\n")
	tr.Write("naïve-ü.txt", "y\n")
	tr.Write("dir/keep.txt", "k\n")
	base = tr.Commit("base")

	tr.Write("mod.txt", "one\nTWO\nthree\nfour\n") // +2 -1
	tr.Write("added.txt", "n1\nn2\nn3\n")          // +3
	tr.Git("rm", "-q", "gone.txt")                 // -2
	tr.Write("with space.txt", "x\nmore\n")        // +1
	tr.Write("naïve-ü.txt", "z\n")                 // +1 -1
	head = tr.Commit("head")
	return tr, base, head
}

func TestDiffTreesParses(t *testing.T) {
	tr, base, head := diffFixture(t)
	patch, err := tr.open().DiffTrees(bg, base, head)
	if err != nil {
		t.Fatal(err)
	}
	d, err := policy.ParseUnifiedDiff(patch)
	if err != nil {
		t.Fatalf("ParseUnifiedDiff: %v\n%s", err, patch)
	}
	type want struct {
		kind    policy.ChangeKind
		added   int
		deleted int
	}
	wants := map[string]want{
		"mod.txt":        {policy.Modified, 2, 1},
		"added.txt":      {policy.Added, 3, 0},
		"gone.txt":       {policy.Deleted, 0, 2},
		"with space.txt": {policy.Modified, 1, 0},
		"naïve-ü.txt":    {policy.Modified, 1, 1},
	}
	if len(d.Files) != len(wants) {
		t.Fatalf("got %d files, want %d:\n%s", len(d.Files), len(wants), patch)
	}
	for _, f := range d.Files {
		w, ok := wants[f.Path]
		if !ok {
			t.Errorf("unexpected path %q", f.Path)
			continue
		}
		if f.Kind != w.kind || len(f.Added) != w.added || f.Deleted != w.deleted {
			t.Errorf("%q: kind=%v added=%d deleted=%d; want %+v", f.Path, f.Kind, len(f.Added), f.Deleted, w)
		}
	}
}

func TestDiffTreesHeadMayBeATree(t *testing.T) {
	tr, base, head := diffFixture(t)
	r := tr.open()
	tree, err := r.TreeOf(bg, head)
	if err != nil {
		t.Fatal(err)
	}
	fromCommit, err := r.DiffTrees(bg, base, head)
	if err != nil {
		t.Fatal(err)
	}
	fromTree, err := r.DiffTrees(bg, base, tree)
	if err != nil {
		t.Fatal(err)
	}
	if fromCommit != fromTree {
		t.Errorf("tree and commit give different patches")
	}
}

func TestDiffTreesIgnoresHostileConfig(t *testing.T) {
	tr, base, head := diffFixture(t)
	r := tr.open()
	clean, err := r.DiffTrees(bg, base, head)
	if err != nil {
		t.Fatal(err)
	}
	for _, kv := range [][2]string{
		{"diff.noprefix", "true"},
		{"diff.mnemonicPrefix", "true"},
		{"diff.renames", "true"},
		{"diff.relative", "true"},
		{"color.diff", "always"},
		{"color.ui", "always"},
		{"diff.external", "false-cmd"},
		{"diff.suppressBlankEmpty", "true"},
		{"diff.ignoreSubmodules", "all"},
		{"core.quotepath", "true"},
	} {
		tr.Git("config", kv[0], kv[1])
	}
	// Run from the repository root even though the process-level directory
	// of git is the root: diff.relative would otherwise matter in a subdir.
	got, err := r.DiffTrees(bg, base, head)
	if err != nil {
		t.Fatal(err)
	}
	if got != clean {
		t.Errorf("hostile config changed the diff:\nclean:\n%s\nhostile:\n%s", clean, got)
	}
	if _, err := policy.ParseUnifiedDiff(got); err != nil {
		t.Errorf("ParseUnifiedDiff: %v", err)
	}
}

func TestDiffTreesSubmoduleChangeIsShown(t *testing.T) {
	tr := newTestRepo(t)
	// A gitlink entry added without a real submodule checkout.
	oid := strings.Repeat("1", 40)
	tr.Git("update-index", "--add", "--cacheinfo", "160000,"+oid+",sub")
	tr.Git("commit", "-q", "-m", "add submodule")
	base := tr.Git("rev-parse", "HEAD")
	tr.Git("update-index", "--cacheinfo", "160000,"+strings.Repeat("2", 40)+",sub")
	tr.Git("commit", "-q", "-m", "bump submodule")
	head := tr.Git("rev-parse", "HEAD")
	tr.Git("config", "diff.ignoreSubmodules", "all")
	tr.Git("config", "submodule.sub.ignore", "all")
	// ignore = all in .gitmodules is read from the working tree, which the
	// agent controls, and is honored by diff-tree unless overridden.
	tr.Write(".gitmodules", "[submodule \"sub\"]\n\tpath = sub\n\turl = ./nowhere\n\tignore = all\n")
	patch, err := tr.open().DiffTrees(bg, base, head)
	if err != nil {
		t.Fatal(err)
	}
	d, err := policy.ParseUnifiedDiff(patch)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Files) != 1 || d.Files[0].Path != "sub" || d.Files[0].Special != "submodule" {
		t.Fatalf("got %+v from\n%s", d.Files, patch)
	}
}

func TestDiffTreesTooLarge(t *testing.T) {
	tr := newTestRepo(t)
	base := tr.Git("rev-parse", "HEAD")
	tr.Write("big.txt", strings.Repeat("0123456789abcdef\n", (MaxDiffBytes/17)+10))
	head := tr.Commit("big")
	_, err := tr.open().DiffTrees(bg, base, head)
	if !errors.Is(err, ErrDiffTooLarge) {
		t.Fatalf("err = %v, want ErrDiffTooLarge", err)
	}
}

func TestDiffTreesRejectsRevisionSyntax(t *testing.T) {
	tr, base, _ := diffFixture(t)
	r := tr.open()
	for _, c := range [][2]string{{"HEAD", base}, {base, "HEAD"}, {"--output=x", base}, {base, "--stat"}} {
		if _, err := r.DiffTrees(bg, c[0], c[1]); err == nil {
			t.Errorf("DiffTrees(%q, %q) succeeded", c[0], c[1])
		}
	}
}
