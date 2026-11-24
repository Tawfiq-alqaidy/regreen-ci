package vcs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"
)

// noHooks returns a "-c core.hooksPath=<empty dir>" pair and a cleanup. The
// hooks in .git/hooks are files the supervised agent can write, so a write
// that regreen runs for itself (commit, checkout, worktree add) must not run
// them. Push is the exception: the repository's pre-push hook is a control
// the user installed, and it must run.
func noHooks() (args []string, cleanup func(), err error) {
	dir, err := os.MkdirTemp("", "regreen-nohooks")
	if err != nil {
		return nil, nil, fmt.Errorf("create empty hooks directory: %w", err)
	}
	return []string{"-c", "core.hooksPath=" + dir}, func() { _ = os.RemoveAll(dir) }, nil
}

// StageAll stages every change in the working tree (git add -A from the
// root). Ignored files stay out.
func (r *Repo) StageAll(ctx context.Context) error {
	_, err := r.git(ctx, "add", "-A", "--", ".")
	return err
}

// WriteTree writes the index as a tree object and returns its hash.
func (r *Repo) WriteTree(ctx context.Context) (string, error) {
	out, err := r.git(ctx, "write-tree")
	if err != nil {
		return "", err
	}
	tree := strings.TrimRight(string(out), "\r\n")
	if err := requireHex("tree", tree); err != nil {
		return "", fmt.Errorf("git write-tree: %w", err)
	}
	return tree, nil
}

// CommitOptions says how Commit records a commit.
type CommitOptions struct {
	Message    string // used verbatim
	AllowEmpty bool   // permit a commit with the same tree as its parent
}

// Commit commits the index with o.Message and returns the new commit. The
// caller says which tree it expects (the one it inspected); if the commit's
// tree differs, the commit is undone with a soft reset and an error returns.
//
// No hook runs (--no-verify only skips two of them, so hooksPath is also
// pointed at an empty directory), the message is taken verbatim from stdin,
// and signing follows the user's configuration, so a configured signing key
// that does not work makes the commit fail instead of being skipped.
func (r *Repo) Commit(ctx context.Context, wantTree string, o CommitOptions) (string, error) {
	if err := requireHex("tree", wantTree); err != nil {
		return "", err
	}
	hooks, cleanup, err := noHooks()
	if err != nil {
		return "", err
	}
	defer cleanup()
	args := append(slices.Clone(hooks), "commit", "--no-verify", "--cleanup=verbatim", "--no-edit", "-F", "-")
	if o.AllowEmpty {
		args = append(args, "--allow-empty")
	}
	if _, err := r.gitInput(ctx, o.Message, args...); err != nil {
		return "", err
	}
	head, err := r.Head(ctx)
	if err != nil {
		return "", fmt.Errorf("read new commit: %w", err)
	}
	tree, err := r.TreeOf(ctx, head)
	if err == nil && tree == wantTree {
		return head, nil
	}
	// Use a fresh context: undoing must happen even when ctx was cancelled.
	if _, rerr := r.git(context.WithoutCancel(ctx), "reset", "--soft", "--no-recurse-submodules", "HEAD~1"); rerr != nil {
		return "", errors.Join(fmt.Errorf("commit %s has tree %s, want %s", head, tree, wantTree), fmt.Errorf("undo commit: %w", rerr))
	}
	if err != nil {
		return "", fmt.Errorf("read tree of new commit: %w", err)
	}
	return "", fmt.Errorf("commit has tree %s, want %s; the commit was undone", tree, wantTree)
}

// Push sends commit to refs/heads/<branch> on a configured remote. It never
// forces, so a branch that has diverged is rejected, and it does not skip
// the repository's pre-push hook.
func (r *Repo) Push(ctx context.Context, remote, commit, branch string) error {
	if err := requireBranch("remote", remote); err != nil {
		return err
	}
	if err := requireHex("commit", commit); err != nil {
		return err
	}
	if err := requireBranch("branch", branch); err != nil {
		return err
	}
	// A remote must be one that is configured; a URL or path is not a name.
	if _, err := r.RemoteURL(ctx, remote); err != nil {
		return fmt.Errorf("remote %q: %w", remote, err)
	}
	// The refspec is explicit, so remote.<n>.push and push.default are not
	// consulted; tags and submodules are pinned off against push.followTags
	// and push.recurseSubmodules in a repository-local config.
	_, err := r.git(ctx, "push", "--porcelain", "--no-follow-tags", "--no-recurse-submodules",
		"--", remote, commit+":refs/heads/"+branch)
	return err
}

// RestoreClean throws away every change in the working tree and index
// (git reset --hard HEAD) and deletes untracked files and directories
// (git clean -fd; ignored files are kept). It is destructive: the caller
// must have verified that the tree was clean before the changes it is
// undoing were made, or work is lost for good.
func (r *Repo) RestoreClean(ctx context.Context) error {
	if _, err := r.git(ctx, "reset", "--hard", "--no-recurse-submodules", "HEAD"); err != nil {
		return err
	}
	_, err := r.git(ctx, "clean", "-f", "-d")
	return err
}

// RemoteBranchesAt lists the remote-tracking branches of remote whose tip is
// commit, without the refs/remotes/<remote>/ prefix and without HEAD,
// sorted.
func (r *Repo) RemoteBranchesAt(ctx context.Context, remote, commit string) ([]string, error) {
	// A remote name is a valid ref component, so it holds no glob characters.
	if err := requireBranch("remote", remote); err != nil {
		return nil, err
	}
	if err := requireHex("commit", commit); err != nil {
		return nil, err
	}
	prefix := "refs/remotes/" + remote + "/"
	out, err := r.git(ctx, "for-each-ref", "--format=%(refname)", "--points-at="+commit, prefix)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		name, ok := strings.CutPrefix(line, prefix)
		if !ok || name == "" || name == "HEAD" {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}
