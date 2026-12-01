package vcs

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
)

// GitCommonDir returns the absolute path of the repository's common git
// directory: the main repository's .git, also from a linked worktree (whose
// own git directory is a subdirectory of it).
func (r *Repo) GitCommonDir(ctx context.Context) (string, error) {
	out, err := r.git(ctx, "rev-parse", "--git-common-dir")
	if err != nil {
		return "", err
	}
	dir := strings.TrimRight(string(out), "\r\n")
	if dir == "" {
		return "", fmt.Errorf("git rev-parse --git-common-dir: empty output")
	}
	dir = filepath.FromSlash(dir) // git prints forward slashes on Windows
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(r.dir, dir) // relative to where git ran
	}
	return filepath.Clean(dir), nil
}

// HooksDir returns the directory git runs hooks from. custom is true when
// core.hooksPath is set in any scope; the directory is then that value, with
// "~" and "~user" expanded the way git does it and a relative value taken
// relative to the working tree root (of the working tree this Repo is, which
// for a linked worktree is its own root). A value with a control character is
// an error. Otherwise it is <common dir>/hooks and
// custom is false.
//
// core.hooksPath lives in configuration the agent can write, so the value is
// data: nothing in it is ever run here, and it must be quoted when printed
// (it is untrusted text). Callers must treat any custom path
// as "do not install a hook there". The path is returned for display and for
// deciding that; it is not checked to exist.
func (r *Repo) HooksDir(ctx context.Context) (dir string, custom bool, err error) {
	out, err := r.git(ctx, "config", "--type=path", "--get", "--", "core.hooksPath")
	if err != nil && exitCode(err) != 1 {
		return "", false, err
	}
	isSet := err == nil
	if isSet {
		if v := strings.TrimRight(string(out), "\r\n"); v != "" {
			if strings.ContainsFunc(v, func(c rune) bool { return c < 0x20 || c == 0x7f }) {
				return "", true, fmt.Errorf("core.hooksPath contains a control character: %q", v)
			}
			p := filepath.FromSlash(v)
			if !filepath.IsAbs(p) {
				p = filepath.Join(r.dir, p)
			}
			return filepath.Clean(p), true, nil
		}
	}
	common, err := r.GitCommonDir(ctx)
	if err != nil {
		return "", false, err
	}
	// An empty core.hooksPath is still "set": custom stays true so the
	// caller refuses, and the directory is the default one.
	return filepath.Join(common, "hooks"), isSet, nil
}
