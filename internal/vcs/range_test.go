package vcs

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestMergeBase(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t)
	base := tr.Git("rev-parse", "HEAD")
	tr.Git("checkout", "-q", "-b", "side")
	side := tr.Commit("side")
	tr.Git("checkout", "-q", "main")
	mainTip := tr.Commit("main")
	r := tr.open()
	got, err := r.MergeBase(context.Background(), side, mainTip)
	if err != nil || got != base {
		t.Fatalf("MergeBase = %q, %v; want %s", got, err, base)
	}
	if _, err := r.MergeBase(context.Background(), "main", mainTip); err == nil {
		t.Fatal("a branch name is not full hex")
	}
}

func TestMergeBaseUnrelatedHistories(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t)
	main := tr.Git("rev-parse", "HEAD")
	tr.Git("checkout", "-q", "--orphan", "other")
	other := tr.Commit("unrelated")
	if _, err := tr.open().MergeBase(context.Background(), main, other); err == nil {
		t.Fatal("unrelated histories must be an error")
	}
}

func TestRangeListsMergedSide(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t)
	base := tr.Git("rev-parse", "HEAD")
	tr.Git("checkout", "-q", "-b", "side")
	side := tr.Commit("side\n\nRegreen-Fix: s")
	tr.Git("checkout", "-q", "main")
	mainTip := tr.Commit("main")
	tr.Git("merge", "-q", "--no-ff", "-m", "merge", "side")
	merge := tr.Git("rev-parse", "HEAD")
	got, err := tr.open().Range(context.Background(), base, merge, 10)
	if err != nil {
		t.Fatal(err)
	}
	var hashes []string
	for _, c := range got {
		hashes = append(hashes, c.Hash)
	}
	for _, want := range []string{merge, side, mainTip} {
		if !slices.Contains(hashes, want) {
			t.Fatalf("range %v lacks %s", hashes, want)
		}
	}
	if len(got) != 3 || got[0].Hash != merge {
		t.Fatalf("range %v, want 3 commits, merge first", hashes)
	}
	if len(got[0].Parents) != 2 || !slices.Contains(got[0].Parents, side) || !slices.Contains(got[0].Parents, mainTip) {
		t.Fatalf("merge parents %v", got[0].Parents)
	}
	for _, c := range got {
		if c.Hash == side && (!c.HasFix || c.Fix != "s") {
			t.Fatalf("side trailers not parsed: %+v", c)
		}
	}
}

func TestRangeLimit(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t)
	base := tr.Git("rev-parse", "HEAD")
	tr.Commit("one")
	head := tr.Commit("two")
	r := tr.open()
	if got, err := r.Range(context.Background(), base, head, 2); err != nil || len(got) != 2 {
		t.Fatalf("limit equal to size: %d commits, %v", len(got), err)
	}
	if _, err := r.Range(context.Background(), base, head, 1); err == nil {
		t.Fatal("more than limit must be an error")
	}
	if _, err := r.Range(context.Background(), base, head, 0); err == nil {
		t.Fatal("limit 0 must be an error")
	}
	if _, err := r.Range(context.Background(), "HEAD", head, 5); err == nil {
		t.Fatal("non-hex base must be an error")
	}
	if got, err := r.Range(context.Background(), head, head, 5); err != nil || len(got) != 0 {
		t.Fatalf("empty range: %v, %v", got, err)
	}
}

func TestRangeIgnoresReplaceRefs(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t)
	base, bad, clean := hiddenHistory(tr)
	tr.Git("replace", "--graft", clean, base)
	if got := plainGit(t, tr.Dir, "rev-list", "--count", clean+"^.."+clean); got == "" {
		t.Fatal("setup")
	}
	got, err := tr.open().Range(context.Background(), base, clean, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Hash != clean || got[1].Hash != bad || !slices.Equal(got[0].Parents, []string{bad}) {
		t.Fatalf("range %+v, want %s on top of %s", got, clean, bad)
	}
}

func TestIsShallow(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("file:// URLs from Windows paths need drive-letter handling; shallow detection is the same git call on every OS")
	}
	tr := newTestRepo(t)
	tr.Commit("second")
	tr.Git("push", "-q", "origin", "main")
	ctx := context.Background()
	if shallow, err := tr.open().IsShallow(ctx); err != nil || shallow {
		t.Fatalf("full repo: %v, %v", shallow, err)
	}
	dst := t.TempDir() + "/clone"
	runGit(t, t.TempDir(), "clone", "-q", "--depth", "1", "file://"+tr.Origin, dst)
	r, err := Open(ctx, dst)
	if err != nil {
		t.Fatal(err)
	}
	if shallow, err := r.IsShallow(ctx); err != nil || !shallow {
		t.Fatalf("shallow clone: %v, %v", shallow, err)
	}
}

func TestRemoteHeads(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t)
	tr.Git("push", "-q", "origin", "HEAD:refs/heads/feature/x")
	head := tr.Git("rev-parse", "HEAD")
	got, err := tr.open().RemoteHeads(context.Background(), "origin")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got["main"] != head || got["feature/x"] != head {
		t.Fatalf("heads %v", got)
	}
	if _, err := tr.open().RemoteHeads(context.Background(), "-origin"); err == nil {
		t.Fatal("option-like remote must be rejected")
	}
}

func TestRemoteHeadsHostileBranchName(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t)
	head := tr.Git("rev-parse", "HEAD")
	// update-ref accepts a name that is a valid ref but not a branch name
	// regreen would put in a refspec.
	runGit(t, tr.Origin, "update-ref", "refs/heads/-evil", head)
	_, err := tr.open().RemoteHeads(context.Background(), "origin")
	if err == nil || !strings.Contains(err.Error(), "-evil") {
		t.Fatalf("err = %v, want a rejection naming the branch", err)
	}
}

func TestHooksDirDefaultAndCustom(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t)
	r := tr.open()
	ctx := context.Background()
	dir, custom, err := r.HooksDir(ctx)
	if err != nil || custom || !samePath(t, dir, filepath.Join(tr.Dir, ".git", "hooks")) {
		t.Fatalf("default: %q, %v, %v", dir, custom, err)
	}

	tr.Git("config", "core.hooksPath", "tools/hooks")
	dir, custom, err = r.HooksDir(ctx)
	if err != nil || !custom || dir != filepath.Join(r.Dir(), "tools", "hooks") {
		t.Fatalf("relative: %q, %v, %v", dir, custom, err)
	}

	abs := filepath.Join(t.TempDir(), "h")
	tr.Git("config", "core.hooksPath", abs)
	dir, custom, err = r.HooksDir(ctx)
	if err != nil || !custom || dir != filepath.Clean(abs) {
		t.Fatalf("absolute: %q, %v, %v", dir, custom, err)
	}

	tr.Git("config", "core.hooksPath", "")
	if _, custom, err = r.HooksDir(ctx); err != nil || !custom {
		t.Fatalf("empty value: custom=%v, %v", custom, err)
	}
}

func TestHooksDirTilde(t *testing.T) {
	tr := newTestRepo(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	tr.Git("config", "core.hooksPath", "~/hooks")
	dir, custom, err := tr.open().HooksDir(context.Background())
	if err != nil || !custom || dir != filepath.Join(home, "hooks") {
		t.Fatalf("tilde: %q, %v, %v (home %s)", dir, custom, err, home)
	}
}

func TestHooksDirAndCommonDirFromLinkedWorktree(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t)
	wtPath := filepath.Join(t.TempDir(), "wt")
	tr.Git("worktree", "add", "-q", "--detach", wtPath)
	wt := tr.open().At(wtPath)
	ctx := context.Background()
	wantCommon := filepath.Join(tr.Dir, ".git")
	common, err := wt.GitCommonDir(ctx)
	if err != nil || !filepath.IsAbs(common) || !samePath(t, common, wantCommon) {
		t.Fatalf("common dir %q, %v; want %s", common, err, wantCommon)
	}
	dir, custom, err := wt.HooksDir(ctx)
	if err != nil || custom || !samePath(t, dir, filepath.Join(wantCommon, "hooks")) {
		t.Fatalf("worktree hooks dir %q, %v, %v", dir, custom, err)
	}
	// And from the main working tree, git reports a relative ".git".
	if c, err := tr.open().GitCommonDir(ctx); err != nil || !filepath.IsAbs(c) || !samePath(t, c, wantCommon) {
		t.Fatalf("main common dir %q, %v", c, err)
	}
}

// A tracked file named exactly like a commit hash must not make git read a
// revision as an ambiguous path.
func TestRevisionsSurviveFilesNamedLikeHashes(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t)
	base := tr.Git("rev-parse", "HEAD")
	tr.Write("f.txt", "x\n")
	mid := tr.Commit("mid\n\nRegreen-Fix: a")
	head := tr.Commit("head\n\nRegreen-Fix: b")
	tr.Write(base, "x\n")
	tr.Write(head, "y\n")
	tr.Write(mid, "z\n")
	r := tr.open()
	ctx := context.Background()
	if got, err := r.Range(ctx, base, head, 5); err != nil || len(got) != 2 {
		t.Fatalf("Range: %d, %v", len(got), err)
	}
	if got, err := r.Log(ctx, head, 5); err != nil || len(got) != 3 {
		t.Fatalf("Log: %d, %v", len(got), err)
	}
	if ch, err := r.Chain(ctx, head); err != nil || ch.Root != base {
		t.Fatalf("Chain: %+v, %v", ch, err)
	}
	if got, err := r.MergeBase(ctx, base, head); err != nil || got != base {
		t.Fatalf("MergeBase: %q, %v", got, err)
	}
	if _, err := r.DiffTrees(ctx, base, head); err != nil {
		t.Fatalf("DiffTrees: %v", err)
	}
	if _, err := r.TreeOf(ctx, head); err != nil {
		t.Fatalf("TreeOf: %v", err)
	}
	if ok, err := r.IsAncestor(ctx, base, head); err != nil || !ok {
		t.Fatalf("IsAncestor: %v, %v", ok, err)
	}
	if _, err := r.ResolveCommit(ctx, head); err != nil {
		t.Fatalf("ResolveCommit: %v", err)
	}
	if _, err := r.hasCommit(ctx, head); err != nil {
		t.Fatalf("hasCommit: %v", err)
	}
	if _, err := r.ListFiles(ctx, head); err != nil {
		t.Fatalf("ListFiles: %v", err)
	}
}

// commitAt makes an empty commit with a chosen committer date. The test
// helpers strip GIT_* variables, so this runs git directly.
func commitAt(t *testing.T, tr *testRepo, msg, date string) string {
	t.Helper()
	cmd := exec.Command("git", "commit", "-q", "--allow-empty", "-m", msg) //nolint:gosec // G204: test helper
	cmd.Dir = tr.Dir
	cmd.Env = append(os.Environ(), "GIT_COMMITTER_DATE="+date, "GIT_AUTHOR_DATE="+date)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("commit: %v\n%s", err, out)
	}
	return tr.Git("rev-parse", "HEAD")
}

// Commit dates are chosen by the pusher: a child must still come before its
// parents when its date is older.
func TestRangeIsTopologicalDespiteDates(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t)
	base := tr.Git("rev-parse", "HEAD")
	x := commitAt(t, tr, "x", "2030-01-01T00:00:00Z")
	tr.Git("checkout", "-q", "-b", "side")
	y := commitAt(t, tr, "y", "2001-01-01T00:00:00Z")
	tr.Git("checkout", "-q", "main")
	tr.Git("merge", "-q", "--no-ff", "-m", "merge", "side")
	merge := tr.Git("rev-parse", "HEAD")
	if got := strings.Fields(plainGit(t, tr.Dir, "rev-list", merge, "^"+base)); slices.Index(got, x) > slices.Index(got, y) {
		t.Skipf("setup: plain git already lists the child first: %v", got)
	}
	got, err := tr.open().Range(context.Background(), base, merge, 10)
	if err != nil {
		t.Fatal(err)
	}
	var hashes []string
	for _, c := range got {
		hashes = append(hashes, c.Hash)
	}
	if want := []string{merge, y, x}; !slices.Equal(hashes, want) {
		t.Fatalf("range %v, want %v", hashes, want)
	}
}

func TestHooksDirRejectsControlCharacters(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t)
	tr.Git("config", "core.hooksPath", "a\x1b[31mb")
	if _, _, err := tr.open().HooksDir(context.Background()); err == nil {
		t.Fatal("a control character in core.hooksPath must be an error")
	}
}
