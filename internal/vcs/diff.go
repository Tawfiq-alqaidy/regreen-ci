package vcs

import (
	"context"
	"errors"
	"fmt"
)

// MaxDiffBytes is the largest diff DiffTrees returns.
const MaxDiffBytes = 8 << 20

// ErrDiffTooLarge is returned by DiffTrees when git's output is longer than
// MaxDiffBytes.
var ErrDiffTooLarge = errors.New("diff is larger than the limit")

// DiffTrees returns the patch from base (a commit) to head (a commit or a
// tree) in the exact form policy.ParseUnifiedDiff reads. The plumbing command
// diff-tree is used because porcelain settings such as diff.renames do not
// affect it, and every setting that could still change or hide part of the
// output (prefixes, relative paths, ignored submodules, color, external diff
// drivers, text conversion) is overridden on the command line, because the
// repository configuration is writable by the agent whose work is judged.
func (r *Repo) DiffTrees(ctx context.Context, base, head string) (string, error) {
	if err := requireHex("base", base); err != nil {
		return "", err
	}
	if err := requireHex("head", head); err != nil {
		return "", err
	}
	out, over, err := r.gitLimit(ctx, MaxDiffBytes,
		"-c", "diff.suppressBlankEmpty=false", "-c", "diff.noprefix=false", "-c", "diff.mnemonicPrefix=false",
		"diff-tree", "-r", "-p", "--no-color", "--no-ext-diff", "--no-textconv", "--no-renames",
		"--no-relative", "--ignore-submodules=none", "--src-prefix=a/", "--dst-prefix=b/",
		"--full-index", "--end-of-options", base, head, "--")
	if err != nil {
		return "", err
	}
	if over {
		return "", fmt.Errorf("git diff-tree: %w (%d bytes)", ErrDiffTooLarge, int64(MaxDiffBytes))
	}
	return string(out), nil
}
