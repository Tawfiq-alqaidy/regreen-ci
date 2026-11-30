// Package setup implements "regreen init": it writes the files that make a
// repository ready for regreen. A regreen.yml template, a pre-push hook and
// the agent's permission settings are local hints that an agent can bypass.
// The required CI check is the guarantee, and the text init prints says so.
package setup

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/Tawfiq-alqaidy/regreen-ci/internal/config"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/vcs"
)

// maxReadBytes is the largest existing file init reads. Anything bigger is
// not a settings file a person wrote.
const maxReadBytes = 1 << 20

// Options says what Run sets up.
type Options struct {
	Repo  *vcs.Repo
	Agent string // "claude-code", "codex", "other", or "" (write nothing agent-specific; print all hints)
}

// Action is one thing Run did or declined to do.
type Action struct {
	Path   string // repo-relative, slash-separated; "" for a printed hint
	Status string // "created", "updated", "unchanged", "skipped"
	Note   string // why skipped, or what the user must do
}

// Result is what Run did.
type Result struct {
	Actions   []Action
	NextSteps []string // printed in order after the actions
}

// nextSteps is printed after every run. The first line is the one that
// matters: nothing init writes locally binds an agent.
var nextSteps = []string{
	"Everything above is a local hint: the agent settings and the pre-push hook can be bypassed by an agent or a person (git push --no-verify, git -C . push, editing the files). The required CI check is the guarantee, so do the steps below.",
	"Commit the new files and get regreen.yml onto the default branch; it has no effect before that.",
	"Register the MCP server with your agent: regreen mcp (see docs/MCP.md).",
	"Add a CI job that runs regreen verify and make it a required status check on the default branch.",
	"Add CODEOWNERS entries so changes to regreen.yml, the CI workflow and the agent settings need a human review (see docs/ENFORCEMENT.md).",
}

const otherAgentHint = "Configure your agent to ask before a direct git push, and have it send every fix through the submit_fix tool."

// Run sets the repository up. A file it must not touch (one it did not write,
// invalid, or behind a symlink) is reported as skipped, not as an error; an
// error means the work itself failed.
func Run(ctx context.Context, o Options) (Result, error) {
	if o.Repo == nil {
		return Result{}, fmt.Errorf("no repository")
	}
	switch o.Agent {
	case "", "claude-code", "codex", "other":
	default:
		return Result{}, fmt.Errorf("unknown agent %q: want claude-code, codex or other", o.Agent)
	}
	var res Result
	add := func(a Action, err error) error {
		if err != nil {
			return err
		}
		res.Actions = append(res.Actions, a)
		return nil
	}
	root := o.Repo.Dir()
	if err := add(writeRegreenYML(root)); err != nil {
		return Result{}, err
	}
	if err := add(installHook(ctx, o)); err != nil {
		return Result{}, err
	}
	switch o.Agent {
	case "claude-code":
		if err := add(writeClaudeSettings(root)); err != nil {
			return Result{}, err
		}
	case "codex":
		if err := add(writeCodexRules(root)); err != nil {
			return Result{}, err
		}
	default:
		res.Actions = append(res.Actions, Action{Status: "skipped", Note: otherAgentHint})
	}
	res.NextSteps = nextSteps
	return res, nil
}

// writeRegreenYML creates regreen.yml unless a repo config of either name
// exists. An existing file is never read or rewritten.
func writeRegreenYML(root string) (Action, error) {
	act := Action{Path: config.RepoFileName}
	for _, name := range []string{config.RepoFileName, "regreen.yaml"} {
		_, err := os.Lstat(filepath.Join(root, name))
		if err == nil {
			act.Status = "unchanged"
			if name != config.RepoFileName {
				act.Note = name + " already exists"
			}
			return act, nil
		}
		if !os.IsNotExist(err) {
			return Action{}, fmt.Errorf("check %s: %w", name, err)
		}
	}
	return writeAction(act, filepath.Join(root, config.RepoFileName), []byte(regreenTemplate), 0o644, "created")
}

// guarded reports why init must not write rel (slash-separated) under root,
// or "" when it may. Every existing component below root is Lstat-ed, so a
// symlink anywhere on the path is refused instead of followed. A swap made
// between this check and the write is not prevented: init is run by the
// developer, and writeAction replaces the leaf by rename, never through it.
func guarded(root, rel string) (string, error) {
	parts := strings.Split(rel, "/")
	p := root
	for i, part := range parts {
		p = filepath.Join(p, part)
		fi, err := os.Lstat(p)
		if os.IsNotExist(err) {
			return "", nil
		}
		if err != nil {
			return "", fmt.Errorf("check %q: %w", p, err)
		}
		last := i == len(parts)-1
		switch {
		case fi.Mode()&os.ModeSymlink != 0:
			return fmt.Sprintf("%s is a symlink", strings.Join(parts[:i+1], "/")), nil
		case !last && !fi.IsDir():
			return fmt.Sprintf("%s is not a directory", strings.Join(parts[:i+1], "/")), nil
		case last && !fi.Mode().IsRegular():
			return fmt.Sprintf("%s is not a regular file", rel), nil
		}
	}
	return "", nil
}

// readSmall reads path, or reports ok=false when it is larger than
// maxReadBytes.
func readSmall(path string) (data []byte, ok bool, err error) {
	f, err := os.Open(path) //nolint:gosec // G304: callers pass paths built under the repository after the symlink check
	if err != nil {
		return nil, false, fmt.Errorf("read %q: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	data, err = io.ReadAll(io.LimitReader(f, maxReadBytes+1))
	if err != nil {
		return nil, false, fmt.Errorf("read %q: %w", path, err)
	}
	return data, len(data) <= maxReadBytes, nil
}

// writeAction writes data to path atomically and fills act's status. The file
// is written to a temporary name and renamed over path, so a symlink that
// appears at path is replaced, not followed. LF endings are the caller's
// business: data is written byte for byte.
func writeAction(act Action, path string, data []byte, mode os.FileMode, status string) (Action, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { //nolint:gosec // G301: .claude and .codex are committed, shared directories
		return Action{}, fmt.Errorf("create %q: %w", filepath.Dir(path), err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".regreen-init-*")
	if err != nil {
		return Action{}, fmt.Errorf("write %q: %w", path, err)
	}
	name := tmp.Name()
	_, werr := tmp.Write(data)
	cerr := tmp.Close()
	if err := firstErr(werr, cerr, os.Chmod(name, mode)); err != nil {
		_ = os.Remove(name)
		return Action{}, fmt.Errorf("write %q: %w", path, err)
	}
	if err := os.Rename(name, path); err != nil {
		_ = os.Remove(name)
		return Action{}, fmt.Errorf("write %q: %w", path, err)
	}
	act.Status = status
	return act, nil
}

func firstErr(errs ...error) error {
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}

// displayPath returns path relative to root with slashes, or the absolute
// path when it cannot be made relative.
func displayPath(root, path string) string {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return filepath.ToSlash(path)
	}
	return filepath.ToSlash(rel)
}
