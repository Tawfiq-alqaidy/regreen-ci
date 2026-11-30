package vcs

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGitEnv(t *testing.T) {
	in := []string{
		"PATH=/bin", "GIT_DIR=/evil", "GIT_WORK_TREE=/evil", "GIT_INDEX_FILE=/evil",
		"GIT_EXTERNAL_DIFF=evil", "git_dir=/evil2",
		"GIT_SSH=ssh", "GIT_SSH_COMMAND=ssh -v", "GIT_ASKPASS=ask",
		"GIT_CONFIG_GLOBAL=/g", "GIT_CONFIG_SYSTEM=/s", "SSH_ASKPASS=sa",
		"GIT_TERMINAL_PROMPT=1", "LC_ALL=de_DE",
		"GIT_REPLACE_REF_BASE=refs/evil/", "GIT_NO_REPLACE_OBJECTS=", "GIT_GRAFT_FILE=/evil/grafts",
	}
	got := gitEnv(in)
	has := func(kv string) bool {
		for _, e := range got {
			if e == kv {
				return true
			}
		}
		return false
	}
	for _, k := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_EXTERNAL_DIFF", "git_dir", "GIT_REPLACE_REF_BASE"} {
		for _, e := range got {
			if strings.EqualFold(strings.SplitN(e, "=", 2)[0], k) {
				t.Errorf("%s survived: %q", k, e)
			}
		}
	}
	for _, kv := range []string{"PATH=/bin", "GIT_SSH=ssh", "GIT_SSH_COMMAND=ssh -v", "GIT_ASKPASS=ask",
		"GIT_CONFIG_GLOBAL=/g", "GIT_CONFIG_SYSTEM=/s", "SSH_ASKPASS=sa"} {
		if !has(kv) {
			t.Errorf("%s was removed", kv)
		}
	}
	// The fixed settings are last, so they win over earlier duplicates.
	want := []string{"GIT_TERMINAL_PROMPT=0", "LC_ALL=C", "GIT_OPTIONAL_LOCKS=0",
		"GIT_NO_REPLACE_OBJECTS=1", "GIT_GRAFT_FILE=" + os.DevNull}
	tail := got[len(got)-len(want):]
	// The caller's own values for these never survive, so they cannot undo
	// the fixed ones.
	for _, e := range got[:len(got)-len(want)] {
		if k, _, _ := strings.Cut(e, "="); k == "GIT_NO_REPLACE_OBJECTS" || k == "GIT_GRAFT_FILE" {
			t.Errorf("inherited %q survived", e)
		}
	}
	for i := range want {
		if tail[i] != want[i] {
			t.Errorf("tail[%d] = %q, want %q", i, tail[i], want[i])
		}
	}
}

func TestScrubURLs(t *testing.T) {
	cases := map[string]string{
		"unable to access 'https://user:secret@example.com/r.git/': x": "unable to access 'https://example.com/r.git/': x",
		"https://u:p@ss@host/x":                "https://host/x",
		"ssh://git@host:22/r":                  "ssh://host:22/r",
		"https://tok@h/a and https://u:p@h2/b": "https://h/a and https://h2/b",
		"no url here, a@b.example":             "no url here, a@b.example",
		"https://example.com/path@notuserinfo": "https://example.com/path@notuserinfo",
	}
	for in, want := range cases {
		if got := scrubURLs(in); got != want {
			t.Errorf("scrubURLs(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestErrorsHideUserinfoAndNameSubcommand(t *testing.T) {
	tr := newTestRepo(t)
	r := tr.open()
	tr.Git("remote", "add", "bad", "https://user:secret@127.0.0.1:1/r.git")
	_, _, err := r.RemoteDefault(context.Background(), "bad")
	if err == nil {
		t.Fatal("expected an error")
	}
	if strings.Contains(err.Error(), "secret") {
		t.Errorf("error leaks userinfo: %v", err)
	}
	if !strings.HasPrefix(err.Error(), "git ls-remote: ") {
		t.Errorf("error = %q, want prefix %q", err, "git ls-remote: ")
	}
}

func TestOutputCap(t *testing.T) {
	tr := newTestRepo(t)
	r := tr.open()
	out, over, err := r.gitLimit(context.Background(), 4, "cat-file", "-p", "HEAD:README.md")
	if err != nil || !over || len(out) != 4 {
		t.Fatalf("out=%q over=%v err=%v, want 4 bytes, over, no error", out, over, err)
	}
}

func TestContextCancelled(t *testing.T) {
	tr := newTestRepo(t)
	r := tr.open()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := r.Head(ctx); err == nil || !strings.Contains(err.Error(), "context canceled") {
		t.Fatalf("err = %v, want context canceled", err)
	}
}

func TestOpen(t *testing.T) {
	tr := newTestRepo(t)
	tr.Write("sub/dir/f.txt", "x")
	r, err := Open(context.Background(), filepath.Join(tr.Dir, "sub", "dir"))
	if err != nil {
		t.Fatal(err)
	}
	if !samePath(t, r.Dir(), tr.Dir) {
		t.Errorf("Dir() = %q, want %q", r.Dir(), tr.Dir)
	}
	other := r.At(t.TempDir())
	if other.Dir() == r.Dir() {
		t.Error("At did not change the directory")
	}
	if _, err := Open(context.Background(), t.TempDir()); err == nil {
		t.Error("Open of a non-repository succeeded")
	}
	if _, err := Open(context.Background(), tr.Origin); err == nil {
		t.Error("Open of a bare repository succeeded")
	}
}

func TestRequireBranch(t *testing.T) {
	for _, ok := range []string{"main", "feature/x", "release-1.2", "a@b", "ünï"} {
		if err := requireBranch("branch", ok); err != nil {
			t.Errorf("%q rejected: %v", ok, err)
		}
	}
	for _, bad := range []string{
		"", "-x", "main:refs/heads/x", "*", "a*b", "a?b", "a[b", "a\\b", "a^b", "a~1", "a b",
		"a..b", "a@{u}", "@", "/a", "a/", "a//b", "a.", ".a", "a/.b", "a.lock", "a/b.lock/c", "a\x7fb", "a\nb", "HEAD",
	} {
		if err := requireBranch("branch", bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestTestHelpersIgnoreInheritedGitEnv(t *testing.T) {
	t.Setenv("GIT_DIR", filepath.Join(t.TempDir(), "nonexistent"))
	t.Setenv("GIT_WORK_TREE", t.TempDir())
	tr := newTestRepo(t) // would fail or touch another repository if GIT_DIR leaked
	if got := tr.Git("rev-parse", "--show-toplevel"); !samePath(t, got, tr.Dir) {
		t.Errorf("toplevel = %q, want %q", got, tr.Dir)
	}
}
