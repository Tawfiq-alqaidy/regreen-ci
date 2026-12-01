package vcs

import (
	"context"
	"fmt"
	"strings"
)

const (
	// maxRemoteHeads is how many branches RemoteHeads accepts.
	maxRemoteHeads = 10000
	// remoteHeadsCap bounds the ls-remote output read: a sha and a branch
	// name per line, with room for long names.
	remoteHeadsCap = 4 << 20
)

// RemoteHeads returns the branches of a remote as branch name -> commit, from
// git ls-remote --heads. The remote answers with whatever it likes, so every
// commit must be a full hex name and every branch a valid branch name; one bad
// line fails the whole call instead of being skipped, since a skipped branch
// could be the one that matters. More than 10,000 branches is an error. An
// empty map means the remote has no branches; it is not a verdict on
// anything. Configuration such as remote.<name>.uploadpack, core.sshCommand
// and url.*.insteadOf is honored on purpose: it is how the developer reaches
// the remote (decision D61).
func (r *Repo) RemoteHeads(ctx context.Context, remote string) (map[string]string, error) {
	if err := requireName("remote", remote); err != nil {
		return nil, err
	}
	out, over, err := r.gitLimit(ctx, remoteHeadsCap, "ls-remote", "--heads", "--", remote)
	if err != nil {
		return nil, err
	}
	if over {
		return nil, fmt.Errorf("git ls-remote: output is larger than %d bytes", int64(remoteHeadsCap))
	}
	heads := make(map[string]string)
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			continue
		}
		sha, ref, ok := strings.Cut(line, "\t")
		name, isHead := strings.CutPrefix(ref, "refs/heads/")
		if !ok || !isHead {
			return nil, fmt.Errorf("git ls-remote: unexpected line %q", line)
		}
		if err := requireHex("remote branch commit", sha); err != nil {
			return nil, err
		}
		if err := requireBranch("remote branch", name); err != nil {
			return nil, err
		}
		if _, dup := heads[name]; dup {
			return nil, fmt.Errorf("git ls-remote: branch %q listed twice", name)
		}
		if len(heads) >= maxRemoteHeads {
			return nil, fmt.Errorf("git ls-remote: more than %d branches (regreen limit)", maxRemoteHeads)
		}
		heads[name] = sha
	}
	return heads, nil
}

// HasRemote reports whether name is the name of a configured remote. git
// gives a pre-push hook either a remote's name or, for `git push <url>`, the
// URL itself, and only a configured remote can be asked for its default
// branch. The names come from `git remote` and are compared exactly, so the
// value is never handed to git: a URL, a path or anything else that is not
// a remote's name is false, not an error.
func (r *Repo) HasRemote(ctx context.Context, name string) (bool, error) {
	out, over, err := r.gitLimit(ctx, remoteHeadsCap, "remote")
	if err != nil {
		return false, err
	}
	if over {
		return false, fmt.Errorf("git remote: output is larger than %d bytes", int64(remoteHeadsCap))
	}
	for _, line := range strings.Split(string(out), "\n") {
		if name != "" && strings.TrimRight(line, "\r") == name {
			return true, nil
		}
	}
	return false, nil
}
