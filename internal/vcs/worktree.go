package vcs

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// resolvePath makes p absolute and resolves symlinks in the part that
// exists; the rest (which git is about to create) is appended unchanged.
func resolvePath(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	rest := ""
	cur := abs
	for {
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Join(resolved, rest), nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs, nil
		}
		rest = filepath.Join(filepath.Base(cur), rest)
		cur = parent
	}
}

// within reports whether p is dir or below it (both resolved and cleaned).
func within(dir, p string) bool {
	rel, err := filepath.Rel(dir, p)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// AddWorktree checks commit out, detached, into a new linked worktree at
// path and returns a Repo for it. The path must not be inside this working
// tree (judged with symlinks resolved), so that the new tree is never
// treated as part of the files being fixed. Missing parents are created
// with mode 0700. No hook runs.
func (r *Repo) AddWorktree(ctx context.Context, path, commit string) (*Repo, error) {
	if err := requireHex("commit", commit); err != nil {
		return nil, err
	}
	if path == "" {
		return nil, fmt.Errorf("worktree path is empty")
	}
	target, err := resolvePath(path)
	if err != nil {
		return nil, fmt.Errorf("resolve worktree path %q: %w", path, err)
	}
	root, err := resolvePath(r.dir)
	if err != nil {
		return nil, fmt.Errorf("resolve %q: %w", r.dir, err)
	}
	if within(root, target) {
		return nil, fmt.Errorf("worktree path %q is inside the repository %q", path, r.dir)
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return nil, fmt.Errorf("create worktree parent: %w", err)
	}
	hooks, cleanup, err := noHooks()
	if err != nil {
		return nil, err
	}
	defer cleanup()
	args := append(slices.Clone(hooks), "worktree", "add", "--detach", "--", target, commit)
	if _, err := r.git(ctx, args...); err != nil {
		return nil, err
	}
	return r.At(target), nil
}

// CheckoutDetached moves HEAD and the working tree to commit, detached. It
// does not force: local changes that would be overwritten make it fail. No
// hook runs.
func (r *Repo) CheckoutDetached(ctx context.Context, commit string) error {
	if err := requireHex("commit", commit); err != nil {
		return err
	}
	hooks, cleanup, err := noHooks()
	if err != nil {
		return err
	}
	defer cleanup()
	// The trailing "--" makes git read commit as a revision, never a path.
	args := append(slices.Clone(hooks), "checkout", "--detach", "--quiet", "--no-recurse-submodules", commit, "--")
	_, err = r.git(ctx, args...)
	return err
}

// RemoveWorktree removes a linked worktree without forcing (a worktree with
// changes is kept and an error returns) and then prunes stale records.
func (r *Repo) RemoveWorktree(ctx context.Context, path string) error {
	if path == "" {
		return fmt.Errorf("worktree path is empty")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("resolve worktree path %q: %w", path, err)
	}
	if _, err := r.git(ctx, "worktree", "remove", "--", abs); err != nil {
		return err
	}
	_, err = r.git(ctx, "worktree", "prune")
	return err
}

// Worktrees returns the absolute paths of the repository's working trees as
// git records them: the main working tree first, then every linked worktree,
// whether or not its directory still exists.
func (r *Repo) Worktrees(ctx context.Context) ([]string, error) {
	out, err := r.git(ctx, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return nil, err
	}
	var paths []string
	for field := range strings.SplitSeq(string(out), "\x00") {
		p, ok := strings.CutPrefix(field, "worktree ")
		if !ok {
			continue
		}
		p = filepath.Clean(filepath.FromSlash(p))
		if !filepath.IsAbs(p) {
			return nil, fmt.Errorf("git worktree list: path %q is not absolute", p)
		}
		paths = append(paths, p)
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("git worktree list: no working tree listed")
	}
	return paths, nil
}

// PruneWorktrees drops git's records of linked worktrees whose directories
// are gone, so that a new worktree can be added at such a path.
func (r *Repo) PruneWorktrees(ctx context.Context) error {
	_, err := r.git(ctx, "worktree", "prune")
	return err
}
