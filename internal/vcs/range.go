package vcs

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

// MergeBase returns the best common ancestor of two commits. Both must be
// full hex names. Histories with nothing in common are an error: a caller
// judging a push needs a base to compare against and must not guess one.
func (r *Repo) MergeBase(ctx context.Context, a, b string) (string, error) {
	if err := requireHex("commit", a); err != nil {
		return "", err
	}
	if err := requireHex("commit", b); err != nil {
		return "", err
	}
	out, err := r.git(ctx, "merge-base", a, b)
	if err != nil {
		if exitCode(err) == 1 {
			return "", fmt.Errorf("commits %s and %s have no common ancestor", a, b)
		}
		return "", err
	}
	base := strings.TrimSpace(string(out))
	if err := requireHex("merge base", base); err != nil {
		return "", err
	}
	return base, nil
}

// Range returns the commits reachable from head and not from base, with every
// parent of each listed (it does not follow first parents
// only, so the commits of a merged side show up). The order is topological, a
// child always before its parents, never by commit date: dates are written by
// whoever made the commit. It uses the same format and
// parser as Log. More than limit commits is an error rather than a shortened
// list: a verdict over part of a push would be wrong. base and head must be
// full hex names.
func (r *Repo) Range(ctx context.Context, base, head string, limit int) ([]Commit, error) {
	if err := requireHex("base", base); err != nil {
		return nil, err
	}
	if err := requireHex("head", head); err != nil {
		return nil, err
	}
	if limit < 1 {
		return nil, fmt.Errorf("range: limit must be at least 1, got %d", limit)
	}
	// Both revisions are validated hex, so neither can be read as an option;
	// the closing "--" keeps a file named like a hash from making them
	// ambiguous. One more than limit is asked for to tell "exactly limit" from "more".
	out, err := r.git(ctx, "-c", "trailer.separators=:", "log", "-z", "--max-count="+strconv.Itoa(limit+1),
		"--topo-order", logFormat, head, "--not", base, "--")
	if err != nil {
		return nil, err
	}
	commits, err := parseLog(string(out))
	if err != nil {
		return nil, err
	}
	if len(commits) > limit {
		return nil, fmt.Errorf("range %s..%s has more than %d commits", base, head, limit)
	}
	return commits, nil
}

// IsShallow reports whether the repository is a shallow clone.
func (r *Repo) IsShallow(ctx context.Context) (bool, error) {
	out, err := r.git(ctx, "rev-parse", "--is-shallow-repository")
	if err != nil {
		return false, err
	}
	switch v := strings.TrimSpace(string(out)); v {
	case "true":
		return true, nil
	case "false":
		return false, nil
	default:
		return false, fmt.Errorf("git rev-parse --is-shallow-repository: unexpected output %q", v)
	}
}
