package vcs

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func TestHasRemote(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t)
	r := tr.open()
	tr.Git("remote", "add", "backup", filepath.Join(t.TempDir(), "backup.git"))
	for name, want := range map[string]bool{
		"origin":                          true,
		"backup":                          true,
		"nope":                            false,
		"orig":                            false,
		tr.Origin:                         false, // a URL or path is not a remote name
		"git@example.invalid:owner/r.git": false,
		"-origin":                         false,
		"origin\nbackup":                  false,
		"":                                false,
	} {
		got, err := r.HasRemote(bg, name)
		if err != nil || got != want {
			t.Errorf("HasRemote(%q) = %v, %v; want %v", name, got, err, want)
		}
	}
}

// A remote that answers but has no usable default branch is told apart from
// a remote that cannot be reached.
func TestRemoteDefaultNoDefaultBranch(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t)
	r := tr.open()

	empty := filepath.Join(t.TempDir(), "empty.git")
	runGit(t, t.TempDir(), "init", "--bare", "-q", empty)
	tr.Git("remote", "add", "empty", empty)
	if _, _, err := r.RemoteDefault(bg, "empty"); !errors.Is(err, ErrNoDefaultBranch) {
		t.Errorf("empty remote: err = %v, want ErrNoDefaultBranch", err)
	}

	// HEAD names a branch the remote does not have.
	runGit(t, tr.Origin, "symbolic-ref", "HEAD", "refs/heads/gone")
	if _, _, err := r.RemoteDefault(bg, "origin"); !errors.Is(err, ErrNoDefaultBranch) {
		t.Errorf("HEAD on a missing branch: err = %v, want ErrNoDefaultBranch", err)
	}

	tr.Git("remote", "add", "missing", filepath.Join(t.TempDir(), "missing.git"))
	if _, _, err := r.RemoteDefault(bg, "missing"); err == nil || errors.Is(err, ErrNoDefaultBranch) {
		t.Errorf("unreachable remote: err = %v, want an error that is not ErrNoDefaultBranch", err)
	}
}

func TestParseLsRemoteNoDefaultBranch(t *testing.T) {
	t.Parallel()
	sha := strings.Repeat("ab", 20)
	for name, c := range map[string]struct {
		in   string
		none bool
	}{
		"empty":       {"", true},
		"detached":    {sha + "\tHEAD\n", true},
		"unborn":      {"ref: refs/heads/trunk\tHEAD\n", true},
		"not a head":  {"ref: refs/tags/v1\tHEAD\n" + sha + "\tHEAD\n", false},
		"bad sha":     {"ref: refs/heads/trunk\tHEAD\nZZ\tHEAD\n", false},
		"dash branch": {"ref: refs/heads/-x\tHEAD\n" + sha + "\tHEAD\n", false},
	} {
		_, _, err := parseLsRemote(c.in)
		if err == nil || errors.Is(err, ErrNoDefaultBranch) != c.none {
			t.Errorf("%s: err = %v, want ErrNoDefaultBranch: %v", name, err, c.none)
		}
	}
}
