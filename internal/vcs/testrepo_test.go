package vcs

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestMain points git at an empty global and system configuration, so no test
// reads the developer's own git settings. The production helper keeps these
// two variables when they are set.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "vcs-gitconfig")
	if err != nil {
		panic(err)
	}
	empty := filepath.Join(dir, "empty")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		panic(err)
	}
	_ = os.Setenv("GIT_CONFIG_GLOBAL", empty)
	_ = os.Setenv("GIT_CONFIG_SYSTEM", empty)
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// testRepo is a working tree with a bare repository as origin.
type testRepo struct {
	t      *testing.T
	Dir    string // working tree
	Origin string // bare repository
}

// runGit runs git in dir with a fixed identity and returns trimmed stdout.
func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	full := append([]string{
		"-c", "user.name=test", "-c", "user.email=test@example.invalid",
		"-c", "init.defaultBranch=main", "-c", "commit.gpgsign=false",
		"-c", "protocol.file.allow=always",
	}, args...)
	cmd := exec.Command("git", full...) //nolint:gosec // G204: test helper running git with test-chosen arguments
	cmd.Dir = dir
	cmd.Env = gitEnv(os.Environ())
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
	}
	return strings.TrimSpace(string(out))
}

// newTestRepo creates origin (bare) and a working tree with one commit on
// main, pushed to origin with main as upstream.
func newTestRepo(t *testing.T) *testRepo {
	t.Helper()
	root := t.TempDir()
	origin := filepath.Join(root, "origin.git")
	work := filepath.Join(root, "work")
	for _, d := range []string{origin, work} {
		if err := os.Mkdir(d, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	runGit(t, origin, "init", "--bare", "-q")
	runGit(t, work, "init", "-q")
	runGit(t, work, "remote", "add", "origin", origin)
	// The production Commit uses the repository's own identity. The global
	// config is empty in tests, and git only guesses an identity from the
	// account on some machines (it does on macOS, not on a CI runner), so the
	// test repository carries one.
	runGit(t, work, "config", "user.name", "test")
	runGit(t, work, "config", "user.email", "test@example.invalid")
	tr := &testRepo{t: t, Dir: work, Origin: origin}
	tr.Write("README.md", "hello\n")
	tr.Commit("initial")
	runGit(t, work, "push", "-q", "-u", "origin", "main")
	runGit(t, origin, "symbolic-ref", "HEAD", "refs/heads/main")
	return tr
}

func (tr *testRepo) Git(args ...string) string {
	tr.t.Helper()
	return runGit(tr.t, tr.Dir, args...)
}

// Write writes a file relative to the working tree.
func (tr *testRepo) Write(rel, content string) {
	tr.t.Helper()
	p := filepath.Join(tr.Dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		tr.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		tr.t.Fatal(err)
	}
}

// Commit stages everything and commits with msg; it returns the new hash.
func (tr *testRepo) Commit(msg string) string {
	tr.t.Helper()
	tr.Git("add", "-A")
	tr.Git("commit", "-q", "--allow-empty", "-m", msg)
	return tr.Git("rev-parse", "HEAD")
}

// open opens the working tree as a Repo.
func (tr *testRepo) open() *Repo {
	tr.t.Helper()
	r, err := Open(context.Background(), tr.Dir)
	if err != nil {
		tr.t.Fatal(err)
	}
	return r
}

// samePath reports whether a and b are the same directory (macOS temp
// directories are symlinks).
func samePath(t *testing.T, a, b string) bool {
	t.Helper()
	ra, err := filepath.EvalSymlinks(a)
	if err != nil {
		t.Fatal(err)
	}
	rb, err := filepath.EvalSymlinks(b)
	if err != nil {
		t.Fatal(err)
	}
	return ra == rb
}

// runGitInput runs git in dir with input on stdin and returns trimmed stdout.
func runGitInput(t *testing.T, dir, input string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...) //nolint:gosec // G204: test helper running git with test-chosen arguments
	cmd.Dir = dir
	cmd.Env = gitEnv(os.Environ())
	cmd.Stdin = strings.NewReader(input)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %s: %v", strings.Join(args, " "), err)
	}
	return strings.TrimSpace(string(out))
}
