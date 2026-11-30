package vcs

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// Head returns the full hash of the commit HEAD points at.
func (r *Repo) Head(ctx context.Context) (string, error) {
	return r.revParse(ctx, "HEAD^{commit}")
}

// ResolveCommit checks that sha names an existing commit and returns it. Only
// a full lower-case hex object name (40 or 64 digits) is accepted, and that
// is checked before git runs: nothing the agent passes in can be revision
// syntax such as a branch name, HEAD~3 or an option.
func (r *Repo) ResolveCommit(ctx context.Context, sha string) (string, error) {
	if err := requireHex("commit", sha); err != nil {
		return "", err
	}
	return r.revParse(ctx, sha+"^{commit}")
}

// TreeOf returns the hash of the root tree of a commit.
func (r *Repo) TreeOf(ctx context.Context, commit string) (string, error) {
	if err := requireHex("commit", commit); err != nil {
		return "", err
	}
	return r.revParse(ctx, commit+"^{tree}")
}

// revParse resolves one validated revision expression to a full object name.
func (r *Repo) revParse(ctx context.Context, rev string) (string, error) {
	out, err := r.git(ctx, "rev-parse", "--verify", "--quiet", "--end-of-options", rev)
	if err != nil {
		return "", err
	}
	got := strings.TrimSpace(string(out))
	if !isFullHex(got) {
		return "", fmt.Errorf("git rev-parse: unexpected output %q", got)
	}
	return got, nil
}

// CurrentBranch returns the checked-out branch. ok is false when HEAD is
// detached.
func (r *Repo) CurrentBranch(ctx context.Context) (name string, ok bool, err error) {
	out, err := r.git(ctx, "symbolic-ref", "--quiet", "HEAD")
	if err != nil {
		if exitCode(err) == 1 { // detached HEAD
			return "", false, nil
		}
		return "", false, err
	}
	ref := strings.TrimSpace(string(out))
	name, found := strings.CutPrefix(ref, "refs/heads/")
	if !found || name == "" {
		return "", false, fmt.Errorf("git symbolic-ref: HEAD points at %q, not a branch", ref)
	}
	return name, true, nil
}

// IsClean reports whether the working tree has no staged, unstaged or
// untracked (and not ignored) changes, submodules included.
func (r *Repo) IsClean(ctx context.Context) (bool, error) {
	out, err := r.git(ctx, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--ignore-submodules=none")
	if err != nil {
		return false, err
	}
	return len(out) == 0, nil
}

// RemoteURL returns the URL of a configured remote. Callers that print it
// should expect userinfo (it is removed from errors, not from this value).
func (r *Repo) RemoteURL(ctx context.Context, remote string) (string, error) {
	if err := requireName("remote", remote); err != nil {
		return "", err
	}
	out, err := r.git(ctx, "remote", "get-url", "--", remote)
	if err != nil {
		return "", err
	}
	return strings.TrimRight(string(out), "\r\n"), nil
}

// Upstream returns the remote and the remote branch a local branch tracks.
// ok is false when the branch has no upstream configured or when the upstream
// is a local branch (remote "."). A merge value that is not a valid branch
// name is an error.
func (r *Repo) Upstream(ctx context.Context, branch string) (remote, remoteBranch string, ok bool, err error) {
	if err := requireBranch("branch", branch); err != nil {
		return "", "", false, err
	}
	remote, ok, err = r.configValue(ctx, "branch."+branch+".remote")
	if err != nil || !ok {
		return "", "", false, err
	}
	merge, ok, err := r.configValue(ctx, "branch."+branch+".merge")
	if err != nil || !ok {
		return "", "", false, err
	}
	name, found := strings.CutPrefix(merge, "refs/heads/")
	if !found || name == "" {
		return "", "", false, fmt.Errorf("git config: branch.%s.merge is %q, not a branch", branch, merge)
	}
	// The value comes from agent-writable configuration and ends up in a
	// refspec, so it must be a real branch name.
	if err := requireBranch("upstream branch", name); err != nil {
		return "", "", false, err
	}
	if err := requireName("remote", remote); err != nil {
		return "", "", false, err
	}
	if remote == "." {
		// The upstream is a local branch, not a remote one.
		return "", "", false, nil
	}
	return remote, name, true, nil
}

// configValue reads one key; ok is false when it is not set.
func (r *Repo) configValue(ctx context.Context, key string) (string, bool, error) {
	out, err := r.git(ctx, "config", "--get", "--", key)
	if err != nil {
		if exitCode(err) == 1 {
			return "", false, nil
		}
		return "", false, err
	}
	return strings.TrimRight(string(out), "\r\n"), true, nil
}

// configBool reads one boolean key as git interprets it; an unset key is
// false.
func (r *Repo) configBool(ctx context.Context, key string) (bool, error) {
	out, err := r.git(ctx, "config", "--type=bool", "--get", "--", key)
	if err != nil {
		if exitCode(err) == 1 {
			return false, nil
		}
		return false, err
	}
	switch v := strings.TrimRight(string(out), "\r\n"); v {
	case "true":
		return true, nil
	case "false":
		return false, nil
	default:
		return false, fmt.Errorf("git config: %s is %q, not a boolean", key, v)
	}
}

// ErrNoDefaultBranch is wrapped by RemoteDefault's error when the remote
// answered but has no usable default branch: it is empty, its HEAD names a
// branch it does not have, or its HEAD is not a symbolic ref. An error that
// does not wrap it (the remote could not be reached, or answered with
// something malformed) says nothing about the remote's branches.
var ErrNoDefaultBranch = errors.New("the remote has no default branch")

// RemoteDefault returns the default branch of a remote and the commit it
// points at, from `git ls-remote --symref`.
func (r *Repo) RemoteDefault(ctx context.Context, remote string) (branch, commit string, err error) {
	if err := requireName("remote", remote); err != nil {
		return "", "", err
	}
	out, err := r.git(ctx, "ls-remote", "--symref", "--", remote, "HEAD")
	if err != nil {
		return "", "", err
	}
	return parseLsRemote(string(out))
}

func parseLsRemote(out string) (branch, commit string, err error) {
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		if ref, found := strings.CutPrefix(line, "ref: "); found {
			target, name, ok := strings.Cut(ref, "\t")
			if ok && name == "HEAD" && branch == "" {
				branch = strings.TrimPrefix(target, "refs/heads/")
				if branch == target { // not a branch
					return "", "", fmt.Errorf("git ls-remote: HEAD points at %q, not a branch", target)
				}
			}
			continue
		}
		if sha, name, ok := strings.Cut(line, "\t"); ok && name == "HEAD" && commit == "" {
			commit = sha
		}
	}
	if branch == "" {
		return "", "", fmt.Errorf("git ls-remote: HEAD is missing or not a symbolic ref: %w", ErrNoDefaultBranch)
	}
	if err := requireBranch("remote default branch", branch); err != nil {
		return "", "", err
	}
	if commit == "" {
		// An unborn HEAD: the branch it names has no commit.
		return "", "", fmt.Errorf("git ls-remote: default branch %q has no commit: %w", branch, ErrNoDefaultBranch)
	}
	if err := requireHex("remote HEAD", commit); err != nil {
		return "", "", err
	}
	return branch, commit, nil
}

// EnsureCommit makes sure the commit object exists locally, fetching the
// branch from the remote when it does not. The fetch has no destination
// refspec and ignores remote.<name>.fetch from the (agent-writable)
// configuration, so the only thing it writes besides objects is FETCH_HEAD.
func (r *Repo) EnsureCommit(ctx context.Context, remote, branch, commit string) error {
	if err := requireName("remote", remote); err != nil {
		return err
	}
	if err := requireBranch("branch", branch); err != nil {
		return err
	}
	if err := requireHex("commit", commit); err != nil {
		return err
	}
	has, err := r.hasCommit(ctx, commit)
	if err != nil || has {
		return err
	}
	if _, err := r.git(ctx, "-c", "gc.auto=0", "-c", "maintenance.auto=false",
		"fetch", "--no-tags", "--no-recurse-submodules", "--refmap=",
		"--", remote, "refs/heads/"+branch); err != nil {
		return err
	}
	has, err = r.hasCommit(ctx, commit)
	if err != nil {
		return err
	}
	if !has {
		return fmt.Errorf("commit %s is not on branch %s of %s", commit, branch, remote)
	}
	return nil
}

// hasCommit reports whether the object exists and is a commit.
func (r *Repo) hasCommit(ctx context.Context, commit string) (bool, error) {
	_, err := r.git(ctx, "cat-file", "-e", commit+"^{commit}")
	if err == nil {
		return true, nil
	}
	if exitCode(err) > 0 { // git says the object is not there
		return false, nil
	}
	return false, err
}

// ShowFile returns the contents of a regular file (mode 100644 or 100755) in
// a commit. A path that does not exist is found=false with no error; a
// symbolic link, a directory or a submodule is found=false with an error
// that says what it is, and a blob larger than maxBytes is an error.
func (r *Repo) ShowFile(ctx context.Context, commit, path string, maxBytes int64) (data []byte, found bool, err error) {
	if err := requireHex("commit", commit); err != nil {
		return nil, false, err
	}
	if path == "" || strings.HasSuffix(path, "/") || strings.ContainsRune(path, 0) {
		return nil, false, fmt.Errorf("path %q is not a file path", path)
	}
	out, err := r.git(ctx, "ls-tree", "-z", commit, "--", path)
	if err != nil {
		return nil, false, err
	}
	entries := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	if len(entries) == 1 && entries[0] == "" {
		return nil, false, nil
	}
	if len(entries) != 1 {
		return nil, false, fmt.Errorf("git ls-tree: %q matched %d entries", path, len(entries))
	}
	meta, name, ok := strings.Cut(entries[0], "\t")
	fields := strings.Fields(meta)
	if !ok || len(fields) != 3 || name != path {
		// A different name means git read the path as something other than
		// a literal file name; do not guess.
		return nil, false, nil
	}
	mode, typ, oid := fields[0], fields[1], fields[2]
	switch {
	case mode == "120000":
		return nil, false, fmt.Errorf("%s is a symbolic link, not a regular file", path)
	case typ == "tree":
		return nil, false, fmt.Errorf("%s is a directory (tree), not a regular file", path)
	case typ == "commit":
		return nil, false, fmt.Errorf("%s is a submodule, not a regular file", path)
	case typ != "blob" || (mode != "100644" && mode != "100755"):
		return nil, false, fmt.Errorf("%s has mode %s (%s), not a regular file", path, mode, typ)
	}
	if !isFullHex(oid) {
		return nil, false, fmt.Errorf("git ls-tree: unexpected object name %q", oid)
	}
	blob, over, err := r.gitLimit(ctx, maxBytes, "cat-file", "blob", oid)
	if err != nil {
		return nil, false, err
	}
	if over {
		return nil, false, fmt.Errorf("%s is larger than %d bytes", path, maxBytes)
	}
	return blob, true, nil
}

// ListFiles returns the path of every blob and submodule in a commit.
func (r *Repo) ListFiles(ctx context.Context, commit string) (map[string]struct{}, error) {
	if err := requireHex("commit", commit); err != nil {
		return nil, err
	}
	out, err := r.git(ctx, "ls-tree", "-r", "-z", "--name-only", commit)
	if err != nil {
		return nil, err
	}
	files := make(map[string]struct{})
	for _, p := range strings.Split(string(out), "\x00") {
		if p != "" {
			files[p] = struct{}{}
		}
	}
	return files, nil
}

// IsAncestor reports whether ancestor is reachable from descendant (a commit
// is its own ancestor). Both must be full hex names of existing commits.
func (r *Repo) IsAncestor(ctx context.Context, ancestor, descendant string) (bool, error) {
	if err := requireHex("ancestor", ancestor); err != nil {
		return false, err
	}
	if err := requireHex("descendant", descendant); err != nil {
		return false, err
	}
	_, err := r.git(ctx, "merge-base", "--is-ancestor", ancestor, descendant)
	if err == nil {
		return true, nil
	}
	if exitCode(err) == 1 {
		return false, nil
	}
	return false, err
}

// ErrIndexFlags means an index entry is marked assume-unchanged or
// skip-worktree. git add skips such entries and keeps whatever blob the index
// holds for them, and git reset --hard overwrites their files, so neither
// staging nor discarding can be done truthfully or safely. Developers set
// these bits to keep local overrides (local config, credentials) out of
// commits; regreen never clears them.
var ErrIndexFlags = errors.New("index entries are marked assume-unchanged or skip-worktree")

// IndexFlags reports whether any index entry has the assume-unchanged or
// skip-worktree bit. It reads git ls-files -v as a stream and keeps only the
// tag of each entry, so an index of any size is read to the end.
func (r *Repo) IndexFlags(ctx context.Context) (bool, error) {
	var scan indexFlagScanner
	if err := r.gitStream(ctx, &scan, "ls-files", "-v", "-z"); err != nil {
		return false, err
	}
	return scan.flagged, nil
}

// indexFlagScanner reads git ls-files -v -z output: entries of "<tag> <path>"
// ending in NUL. The tag is lower case for an assume-unchanged entry and S
// (s with both bits) for a skip-worktree one.
type indexFlagScanner struct {
	inEntry bool // past the first byte of the current entry
	flagged bool
}

func (s *indexFlagScanner) Write(p []byte) (int, error) {
	for _, b := range p {
		switch {
		case b == 0:
			s.inEntry = false
		case !s.inEntry:
			s.inEntry = true
			if (b >= 'a' && b <= 'z') || b == 'S' {
				s.flagged = true
			}
		}
	}
	return len(p), nil
}
