package setup

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
)

// hookMarker identifies a pre-push hook that init wrote, so that init may
// replace it later and never replaces anyone else's hook.
const hookMarker = "# regreen pre-push hook v1"

// hookLine is what a project that keeps its own pre-push hook adds to it.
const hookLine = `regreen verify --pre-push "$1" "$2" || exit 1`

// hookScript is the hook. It must run under the POSIX sh that git uses on
// every platform (Git for Windows included), so it uses nothing but
// builtins and exec. It reads no standard input itself: exec hands the ref
// list git writes to the hook straight to regreen.
const hookScript = `#!/bin/sh
` + hookMarker + `
# Installed by "regreen init". This hook is a local safeguard that a person or
# an agent can bypass (git push --no-verify, removing this file); the required
# CI check is what actually enforces the policy.
if ! command -v regreen >/dev/null 2>&1; then
  echo "regreen: push blocked: regreen is not installed (not found on PATH)." >&2
  echo "regreen: install it, or remove this hook by deleting $0" >&2
  exit 1
fi
exec regreen verify --pre-push "$1" "$2"
`

// knownHooks lists every script init has ever written, current one first.
// init replaces an existing hook only when it equals one of them byte for
// byte: a marker line alone proves nothing, since a developer may have
// extended the hook or quoted the marker.
var knownHooks = []string{hookScript}

// stdinNote is appended to every "add this line yourself" note.
const stdinNote = " (it must run before anything else in the hook reads standard input: git passes the pushed refs on stdin)"

// installHook writes the pre-push hook into the repository's hooks directory.
func installHook(ctx context.Context, o Options) (Action, error) {
	dir, custom, err := o.Repo.HooksDir(ctx)
	if err != nil {
		return Action{}, fmt.Errorf("find the hooks directory: %w", err)
	}
	if custom {
		return Action{
			Status: "skipped",
			Note:   fmt.Sprintf("core.hooksPath is set (%q), so no hook was installed; add this line to your pre-push hook there: %s%s", dir, hookLine, stdinNote),
		}, nil
	}
	common, err := o.Repo.GitCommonDir(ctx)
	if err != nil {
		return Action{}, fmt.Errorf("find the git directory: %w", err)
	}
	if filepath.Clean(dir) != filepath.Join(filepath.Clean(common), "hooks") {
		return Action{
			Status: "skipped",
			Note:   fmt.Sprintf("the hooks directory %q is not the hooks directory of the git directory; add this line to your pre-push hook: %s%s", dir, hookLine, stdinNote),
		}, nil
	}
	path := filepath.Join(dir, "pre-push")
	act := Action{Path: displayPath(o.Repo.Dir(), path)}

	// A symlinked hooks directory (shared hook setups use them) would make
	// every write below land somewhere else, so it is never written through.
	if fi, err := os.Lstat(dir); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		act.Status = "skipped"
		act.Note = fmt.Sprintf("the hooks directory %q is a symlink; add this line to your pre-push hook: %s%s", dir, hookLine, stdinNote)
		return act, nil
	} else if err == nil && !fi.IsDir() {
		act.Status = "skipped"
		act.Note = fmt.Sprintf("%q is not a directory; add this line to your pre-push hook: %s%s", dir, hookLine, stdinNote)
		return act, nil
	} else if err != nil && !os.IsNotExist(err) {
		return Action{}, fmt.Errorf("check %q: %w", dir, err)
	}

	fi, err := os.Lstat(path)
	switch {
	case os.IsNotExist(err):
		return writeAction(act, path, []byte(hookScript), 0o755, "created")
	case err != nil:
		return Action{}, fmt.Errorf("check %q: %w", path, err)
	case !fi.Mode().IsRegular():
		act.Status = "skipped"
		act.Note = fmt.Sprintf("%q is not a regular file; add this line to your pre-push hook: %s%s", path, hookLine, stdinNote)
		return act, nil
	}
	old, ok, err := readSmall(path)
	if err != nil {
		return Action{}, err
	}
	if !ok || !slices.Contains(knownHooks, string(old)) {
		act.Status = "skipped"
		act.Note = "a pre-push hook already exists that regreen did not write as it is; add this line to it: " + hookLine + stdinNote
		return act, nil
	}
	// File modes mean nothing on Windows, so only compare them elsewhere.
	if string(old) == hookScript && (runtime.GOOS == "windows" || fi.Mode().Perm() == 0o755) {
		act.Status = "unchanged"
		return act, nil
	}
	return writeAction(act, path, []byte(hookScript), 0o755, "updated")
}
