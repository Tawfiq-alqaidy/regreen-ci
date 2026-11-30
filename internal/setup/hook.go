package setup

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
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

// installHook writes the pre-push hook into the repository's hooks directory.
func installHook(ctx context.Context, o Options) (Action, error) {
	dir, custom, err := o.Repo.HooksDir(ctx)
	if err != nil {
		return Action{}, fmt.Errorf("find the hooks directory: %w", err)
	}
	if custom {
		return Action{
			Path:   "",
			Status: "skipped",
			Note:   fmt.Sprintf("core.hooksPath is set (%q), so no hook was installed; add this line to your pre-push hook there: %s", dir, hookLine),
		}, nil
	}
	path := filepath.Join(dir, "pre-push")
	act := Action{Path: displayPath(o.Repo.Dir(), path)}

	fi, err := os.Lstat(path)
	switch {
	case os.IsNotExist(err):
		return writeAction(act, path, []byte(hookScript), 0o755, "created")
	case err != nil:
		return Action{}, fmt.Errorf("check %q: %w", path, err)
	case !fi.Mode().IsRegular():
		act.Status = "skipped"
		act.Note = fmt.Sprintf("%q is not a regular file; add this line to your pre-push hook: %s", path, hookLine)
		return act, nil
	}
	old, ok, err := readSmall(path)
	if err != nil {
		return Action{}, err
	}
	if !ok || !hasLine(old, hookMarker) {
		act.Status = "skipped"
		act.Note = "a pre-push hook already exists; add this line to it: " + hookLine
		return act, nil
	}
	// File modes mean nothing on Windows, so only compare them elsewhere.
	if string(old) == hookScript && (runtime.GOOS == "windows" || fi.Mode().Perm() == 0o755) {
		act.Status = "unchanged"
		return act, nil
	}
	return writeAction(act, path, []byte(hookScript), 0o755, "updated")
}

// hasLine reports whether data has a line equal to want (CR ignored).
func hasLine(data []byte, want string) bool {
	for _, l := range strings.Split(string(data), "\n") {
		if strings.TrimRight(l, "\r") == want {
			return true
		}
	}
	return false
}
