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
// that regreen runs for itself (commit, checkout, worktree add) does not run
// them; that only keeps hooks from changing what was judged. It is not a
// security boundary: an agent-written .git/config can still run programs
// through filters, gpg.program or core.sshCommand. Push is the exception: the repository's pre-push hook is a control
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
//
// git add skips index entries marked assume-unchanged or skip-worktree and
// keeps whatever blob the index holds for them, so the staged tree would not
// be the files on disk. Those bits are how developers keep local overrides
// out of commits, so StageAll never clears them: when any entry has one, it
// returns ErrIndexFlags and leaves the index and the working tree alone.
func (r *Repo) StageAll(ctx context.Context) error {
	if err := r.refuseIndexFlags(ctx); err != nil {
		return err
	}
	_, err := r.git(ctx, "add", "-A", "--", ".")
	return err
}

// refuseIndexFlags returns ErrIndexFlags when an index entry has the
// assume-unchanged or skip-worktree bit.
func (r *Repo) refuseIndexFlags(ctx context.Context) error {
	flagged, err := r.IndexFlags(ctx)
	if err != nil {
		return fmt.Errorf("read the index flags: %w", err)
	}
	if flagged {
		return fmt.Errorf("%w in %s", ErrIndexFlags, r.dir)
	}
	return nil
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
	// The parent is pinned by reading HEAD first: sequencer state in .git
	// (MERGE_HEAD, CHERRY_PICK_HEAD) is agent-writable and would make git
	// record extra parents.
	oldHead, err := r.Head(ctx)
	if err != nil {
		return "", fmt.Errorf("read HEAD before commit: %w", err)
	}
	args := append(slices.Clone(hooks), "commit", "--no-verify", "--cleanup=verbatim", "--no-edit", "-F", "-")
	if o.AllowEmpty {
		args = append(args, "--allow-empty")
	}
	if err := r.gitInput(ctx, o.Message, args...); err != nil {
		return "", err
	}
	head, cause := r.verifyCommit(ctx, oldHead, wantTree)
	if cause == nil {
		return head, nil
	}
	// Undo even when ctx was cancelled, and always to the HEAD we read.
	if _, rerr := r.git(context.WithoutCancel(ctx), "reset", "--soft", "--no-recurse-submodules", oldHead); rerr != nil {
		return "", errors.Join(cause, fmt.Errorf("undo commit: %w", rerr))
	}
	return "", fmt.Errorf("%w; the commit was undone", cause)
}

// verifyCommit checks that HEAD is a commit whose only parent is oldHead and
// whose tree is wantTree, and returns it.
func (r *Repo) verifyCommit(ctx context.Context, oldHead, wantTree string) (string, error) {
	head, err := r.Head(ctx)
	if err != nil {
		return "", fmt.Errorf("read new commit: %w", err)
	}
	out, err := r.git(ctx, "rev-list", "--parents", "-n", "1", head)
	if err != nil {
		return "", fmt.Errorf("read parents of new commit: %w", err)
	}
	if fields := strings.Fields(string(out)); len(fields) != 2 || fields[0] != head || fields[1] != oldHead {
		return "", fmt.Errorf("new commit %s has unexpected parents %q, want only %s: a merge, cherry-pick or rebase may be in progress in this working tree", head, strings.Join(fields[min(1, len(fields)):], " "), oldHead)
	}
	tree, err := r.TreeOf(ctx, head)
	if err != nil {
		return "", fmt.Errorf("read tree of new commit: %w", err)
	}
	if tree != wantTree {
		return "", fmt.Errorf("commit has tree %s, want %s", tree, wantTree)
	}
	return head, nil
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
// (git clean -fd; ignored files are kept, including ones hidden by an
// untracked .gitignore or .git/info/exclude, so callers must not rely on it
// to remove everything). It is destructive: the caller
// must have verified that the tree was clean before the changes it is
// undoing were made, or work is lost for good.
//
// git status reports a file marked assume-unchanged or skip-worktree as
// clean whatever it holds, and git reset --hard overwrites it, so
// RestoreClean refuses with ErrIndexFlags when any entry has one of those
// bits, and changes nothing.
func (r *Repo) RestoreClean(ctx context.Context) error {
	if err := r.refuseIndexFlags(ctx); err != nil {
		return err
	}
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
