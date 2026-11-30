package vcs

import (
	"context"
	"errors"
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
//
// git worktree add copies the sparse-checkout settings of the tree it runs
// in, so in a sparse repository the new tree would start with skip-worktree
// entries, which regreen can neither stage nor discard around. The new tree
// is made a full checkout (MakeFullCheckout); if that fails, it is removed
// again and the error returned.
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
	wt := r.At(target)
	if err := wt.MakeFullCheckout(ctx); err != nil {
		// The tree was created a moment ago and holds nobody's work.
		if rerr := r.RemoveWorktree(context.WithoutCancel(ctx), target); rerr != nil {
			return nil, errors.Join(err, fmt.Errorf("remove the new worktree again: %w", rerr))
		}
		return nil, err
	}
	return wt, nil
}

// MakeFullCheckout makes this linked worktree a full checkout, for this
// worktree only: when sparse checkout is on here, it runs git sparse-checkout
// disable in it, which writes core.sparseCheckout=false to this worktree's
// own configuration (config.worktree) and checks every file out. It then
// requires that no index entry is marked assume-unchanged or skip-worktree
// (ErrIndexFlags otherwise).
//
// It never runs in the main working tree, and it refuses (changing nothing)
// when sparse checkout is switched on in the shared configuration without
// extensions.worktreeConfig: git would then turn that extension on in the
// developer's .git/config, and there is no way to switch sparse checkout off
// for one worktree without changing what the others see.
func (r *Repo) MakeFullCheckout(ctx context.Context) error {
	linked, err := r.isLinkedWorktree(ctx)
	if err != nil {
		return err
	}
	if !linked {
		return fmt.Errorf("%s is not a linked worktree; regreen never changes the sparse checkout of the main working tree", r.dir)
	}
	sparse, err := r.configBool(ctx, "core.sparseCheckout")
	if err != nil {
		return err
	}
	if sparse {
		perWorktree, err := r.configBool(ctx, "extensions.worktreeConfig")
		if err != nil {
			return err
		}
		if !perWorktree {
			return fmt.Errorf("sparse checkout is switched on for every working tree of this repository " +
				"(core.sparseCheckout in the shared configuration, without extensions.worktreeConfig), so regreen cannot " +
				"make its worktree a full checkout without changing the developer's configuration; the developer can make " +
				"the setting per worktree by running git sparse-checkout init --cone (or --no-cone, whichever mode the " +
				"repository already uses) in their own checkout; that is a step for the developer, not for the agent")
		}
		hooks, cleanup, err := noHooks()
		if err != nil {
			return err
		}
		defer cleanup()
		if _, err := r.git(ctx, append(slices.Clone(hooks), "sparse-checkout", "disable")...); err != nil {
			return fmt.Errorf("make the worktree %s a full checkout: %w", r.dir, err)
		}
		if still, err := r.configBool(ctx, "core.sparseCheckout"); err != nil {
			return err
		} else if still {
			return fmt.Errorf("the worktree %s is still a sparse checkout after git sparse-checkout disable", r.dir)
		}
	}
	flagged, err := r.IndexFlags(ctx)
	if err != nil {
		return fmt.Errorf("read the index flags of %s: %w", r.dir, err)
	}
	if flagged {
		return fmt.Errorf("%w in the worktree %s, which should be a full checkout", ErrIndexFlags, r.dir)
	}
	return nil
}

// isLinkedWorktree reports whether r is a linked worktree: its git
// directory is not the repository's common directory.
func (r *Repo) isLinkedWorktree(ctx context.Context) (bool, error) {
	out, err := r.git(ctx, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir")
	if err != nil {
		return false, err
	}
	lines := strings.Split(strings.TrimRight(string(out), "\r\n"), "\n")
	if len(lines) != 2 {
		return false, fmt.Errorf("git rev-parse: unexpected output %q", out)
	}
	gitDir := filepath.Clean(filepath.FromSlash(strings.TrimRight(lines[0], "\r")))
	common := filepath.Clean(filepath.FromSlash(strings.TrimRight(lines[1], "\r")))
	return gitDir != common, nil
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
