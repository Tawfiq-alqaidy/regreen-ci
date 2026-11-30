// Package vcs runs git through os/exec. It treats the repository's local
// configuration, its working tree and every argument that came from the
// supervised agent as hostile: each call pins the settings that change what
// git prints, caps what it reads back, and never lets an outside value be
// parsed as an option or as revision syntax.
//
// The package imports no other package of this module.
package vcs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	// defaultStdoutCap is how much stdout a git call may produce unless the
	// caller asks for a different cap.
	defaultStdoutCap = 16 << 20
	// stderrCap bounds the stderr kept for error messages.
	stderrCap = 64 << 10
	// waitDelay is how long exec waits for git's pipes after the process
	// ended or was killed, so a grandchild holding a pipe cannot hang us.
	waitDelay = 5 * time.Second
)

// Repo is one git working tree. It is safe for concurrent use: it holds only
// its directory.
type Repo struct {
	dir string // absolute root of a working tree
}

// Open returns the repository whose working tree contains dir. It fails when
// dir is not inside a work tree (a bare repository included).
func Open(ctx context.Context, dir string) (*Repo, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("resolve %q: %w", dir, err)
	}
	probe := &Repo{dir: abs}
	out, err := probe.git(ctx, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, err
	}
	top := strings.TrimRight(string(out), "\r\n")
	if top == "" {
		return nil, fmt.Errorf("git rev-parse: %q is not inside a work tree", dir)
	}
	// git prints forward slashes on Windows.
	return &Repo{dir: filepath.Clean(filepath.FromSlash(top))}, nil
}

// Dir returns the absolute root of the working tree.
func (r *Repo) Dir() string { return r.dir }

// At returns a Repo with the same settings for another working tree, such as
// a linked worktree of the same repository.
func (r *Repo) At(dir string) *Repo {
	abs, err := filepath.Abs(dir)
	if err != nil {
		abs = dir
	}
	return &Repo{dir: abs}
}

// keptGitEnv lists the GIT_* variables that survive. The first three are how
// a user reaches their remotes; GIT_CONFIG_GLOBAL and GIT_CONFIG_SYSTEM stay
// so that tests can point git at an empty configuration and be hermetic.
var keptGitEnv = map[string]bool{
	"GIT_SSH":           true,
	"GIT_SSH_COMMAND":   true,
	"GIT_ASKPASS":       true,
	"GIT_CONFIG_GLOBAL": true,
	"GIT_CONFIG_SYSTEM": true,
}

// gitEnv returns the environment for a git child: the process environment
// without the GIT_* variables that redirect git (GIT_DIR, GIT_WORK_TREE,
// GIT_INDEX_FILE, GIT_EXTERNAL_DIFF, GIT_REPLACE_REF_BASE, ...), then the
// fixed settings. SSH_ASKPASS does not start with GIT_ and so is kept as it
// is.
//
// Two of the fixed settings make git read the objects as they are, which is
// what a push sends. refs/replace/* and .git/info/grafts are both
// agent-writable and would otherwise make log, diff and cat-file report other
// parents or other content than the real objects: GIT_NO_REPLACE_OBJECTS
// turns replace refs off (git checks only that it is set; a repository
// core.useReplaceRefs=true turns them back on, so gitRun also pins that on
// the command line), and
// GIT_GRAFT_FILE points the grafts file at the null device, an empty file
// (gitRun silences the deprecation hint reading it would print). A planted
// .git/shallow cannot be turned off this way without breaking real shallow
// clones; Chain fails closed on it instead.
func gitEnv(environ []string) []string {
	out := make([]string, 0, len(environ)+5)
	for _, kv := range environ {
		key, _, _ := strings.Cut(kv, "=")
		up := strings.ToUpper(key)
		if strings.HasPrefix(up, "GIT_") && !keptGitEnv[up] {
			continue
		}
		out = append(out, kv)
	}
	return append(out, "GIT_TERMINAL_PROMPT=0", "LC_ALL=C", "GIT_OPTIONAL_LOCKS=0",
		"GIT_NO_REPLACE_OBJECTS=1", "GIT_GRAFT_FILE="+os.DevNull)
}

// capBuf keeps at most limit bytes and records whether more arrived. It
// always reports the full write as consumed, so the child never blocks or
// fails on a full pipe; onOver (if set) is how the caller stops the child.
type capBuf struct {
	buf    bytes.Buffer
	limit  int64
	over   bool
	onOver func()
}

func (c *capBuf) Write(p []byte) (int, error) {
	room := c.limit - int64(c.buf.Len())
	if int64(len(p)) > room {
		if room > 0 {
			c.buf.Write(p[:room])
		}
		if !c.over {
			c.over = true
			if c.onOver != nil {
				c.onOver()
			}
		}
		return len(p), nil
	}
	c.buf.Write(p)
	return len(p), nil
}

// git runs one git command and returns its stdout. Output past the default
// cap is an error.
func (r *Repo) git(ctx context.Context, args ...string) ([]byte, error) {
	out, over, err := r.gitLimit(ctx, defaultStdoutCap, args...)
	if err != nil {
		return nil, err
	}
	if over {
		return nil, fmt.Errorf("git %s: output is larger than %d bytes", subcommand(args), int64(defaultStdoutCap))
	}
	return out, nil
}

// gitLimit is the one place that starts git. It returns the first limit
// bytes of stdout and whether the output was longer (git is killed as soon
// as that is known, and a kill caused by the cap is not an error).
func (r *Repo) gitLimit(ctx context.Context, limit int64, args ...string) (out []byte, over bool, err error) {
	return r.gitRun(ctx, nil, nil, limit, args...)
}

// gitStream runs one git command and hands its stdout to w as it arrives,
// with no cap: w keeps only what it needs, so output of any size is read.
func (r *Repo) gitStream(ctx context.Context, w io.Writer, args ...string) error {
	_, _, err := r.gitRun(ctx, nil, w, 0, args...)
	return err
}

// gitInput runs one git command with stdin as its standard input. Its
// stdout is read under the default cap and discarded: no caller needs it.
func (r *Repo) gitInput(ctx context.Context, stdin string, args ...string) error {
	_, over, err := r.gitRun(ctx, strings.NewReader(stdin), nil, defaultStdoutCap, args...)
	if err != nil {
		return err
	}
	if over {
		return fmt.Errorf("git %s: output is larger than %d bytes", subcommand(args), int64(defaultStdoutCap))
	}
	return nil
}

// gitRun is the code that starts git; stdin is nil for every call that has
// nothing to send, so git never inherits ours. stdout is read into a buffer
// capped at limit, or, when sink is set, handed to sink with no cap (out is
// then nil).
func (r *Repo) gitRun(ctx context.Context, stdin io.Reader, sink io.Writer, limit int64, args ...string) (out []byte, over bool, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	// --literal-pathspecs makes a path that starts with ":" plain text. The
	// other settings are pinned on the command line, the only place that
	// wins over the (agent-writable) repository configuration:
	//   - core.useReplaceRefs: a repository value of true turns replace refs
	//     back on after GIT_NO_REPLACE_OBJECTS (see gitEnv).
	//   - core.commitGraph, core.multiPackIndex, pack.useBitmaps: caches of
	//     parents, object locations and reachability kept in agent-writable
	//     files that git does not check against the objects themselves.
	//   - core.ignoreStat, core.untrackedCache, core.fsmonitor: ways to make
	//     git add miss changes or untracked files in the working tree.
	full := append([]string{"--literal-pathspecs", "-c", "core.quotepath=off",
		"-c", "core.useReplaceRefs=false",
		"-c", "core.commitGraph=false", "-c", "core.multiPackIndex=false", "-c", "pack.useBitmaps=false",
		"-c", "core.fsmonitor=false", "-c", "core.ignoreStat=false", "-c", "core.untrackedCache=false",
		"-c", "advice.graftFileDeprecated=false"}, args...)
	// The arguments are built by this package from validated values; the
	// program name is fixed.
	cmd := exec.CommandContext(ctx, "git", full...) //nolint:gosec // G204: fixed program, arguments validated by callers
	cmd.Dir = r.dir
	cmd.Stdin = stdin
	cmd.Env = gitEnv(os.Environ())
	cmd.WaitDelay = waitDelay
	stdout := &capBuf{limit: limit, onOver: cancel}
	stderr := &capBuf{limit: stderrCap}
	cmd.Stdout = stdout
	if sink != nil {
		cmd.Stdout = sink
	}
	cmd.Stderr = stderr

	runErr := cmd.Run()
	if stdout.over {
		return stdout.buf.Bytes(), true, nil
	}
	if runErr == nil {
		if sink != nil {
			return nil, false, nil
		}
		return stdout.buf.Bytes(), false, nil
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		runErr = ctxErr
	}
	return nil, false, gitError(subcommand(args), runErr, stderr.buf.String())
}

// subcommand returns the git subcommand in args, skipping "-c key=value"
// pairs.
func subcommand(args []string) string {
	for i := 0; i < len(args); i++ {
		if args[i] == "-c" {
			i++
			continue
		}
		return args[i]
	}
	return ""
}

func gitError(sub string, err error, stderr string) error {
	msg := scrubURLs(firstLine(stderr))
	if msg == "" {
		return fmt.Errorf("git %s: %w", sub, err)
	}
	return fmt.Errorf("git %s: %w: %s", sub, err, msg)
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	line, _, _ := strings.Cut(s, "\n")
	return strings.TrimSpace(line)
}

var urlUserinfo = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)[^/\s]*@`)

// scrubURLs removes userinfo from anything that looks like a URL:
// scheme://user:pass@host becomes scheme://host. The match runs to the last
// "@" before the first "/", because a password may itself contain "@".
func scrubURLs(s string) string {
	return urlUserinfo.ReplaceAllString(s, "$1")
}

// exitCode returns the exit status when err (or something it wraps) is a
// normal non-zero exit of git, and -1 otherwise.
func exitCode(err error) int {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return -1
}

// isFullHex reports whether s is a full object name: 40 or 64 lower-case hex
// digits. It is deliberately strict so that no revision syntax from outside
// reaches git.
func isFullHex(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func requireHex(what, s string) error {
	if !isFullHex(s) {
		return fmt.Errorf("%s %q is not a full lower-case hex object name", what, s)
	}
	return nil
}

// requireName rejects empty values, values git would read as an option, and
// control characters (which have no place in a remote or branch name).
func requireName(what, s string) error {
	if s == "" {
		return fmt.Errorf("%s is empty", what)
	}
	if strings.HasPrefix(s, "-") {
		return fmt.Errorf("%s %q starts with '-'", what, s)
	}
	for _, c := range s {
		if c < 0x20 || c == 0x7f {
			return fmt.Errorf("%s contains a control character", what)
		}
	}
	return nil
}

// requireBranch accepts only a valid branch name under the rules of
// git check-ref-format. A branch name is placed into a refspec, so a value
// such as "main:refs/heads/x" (a destination) or "*" (a pattern) must never
// get through.
func requireBranch(what, s string) error {
	if err := requireName(what, s); err != nil {
		return err
	}
	bad := func() error { return fmt.Errorf("%s %q is not a valid branch name", what, s) }
	if s == "@" || s == "HEAD" || strings.ContainsAny(s, " ~^:?*[\\") || strings.Contains(s, "..") ||
		strings.Contains(s, "@{") || strings.Contains(s, "//") ||
		strings.HasPrefix(s, "/") || strings.HasSuffix(s, "/") ||
		strings.HasSuffix(s, ".") || strings.ContainsRune(s, 0x7f) {
		return bad()
	}
	for _, part := range strings.Split(s, "/") {
		if strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return bad()
		}
	}
	return nil
}
