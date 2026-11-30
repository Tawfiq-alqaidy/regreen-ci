package fix

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Tawfiq-alqaidy/regreen-ci/internal/failure"
)

const (
	// maxCommandOutput is how much of a command's output is kept (the tail).
	maxCommandOutput = 1 << 20
	// commandWaitDelay bounds how long Wait lingers for a killed process or
	// for pipes a stray background process keeps open.
	commandWaitDelay = 5 * time.Second
)

// commandResult is the outcome of one check or fix command. A non-zero exit
// is a result, not an error.
type commandResult struct {
	ExitCode  int
	Output    string // stdout and stderr interleaved, sanitized by failure.TrimLog; untrusted
	Truncated bool
	TimedOut  bool
}

// runCommand runs a configured command through the platform shell in dir,
// with no stdin, the token variables removed and REGREEN=1 set. Output from
// both streams goes into one buffer that keeps the last maxCommandOutput
// bytes, so nothing reaches this process's own stdout (the MCP channel).
// The command and everything it started are killed when CommandTimeout
// passes or ctx ends (a timeout is reported in the result, the end of ctx
// as an error). On Unix, what it leaves running after a normal exit is
// killed as well (see killTree for Windows).
func (s *Service) runCommand(ctx context.Context, dir, command string) (commandResult, error) {
	if err := ctx.Err(); err != nil {
		return commandResult{}, err
	}
	cctx, cancel := context.WithTimeout(ctx, s.o.CommandTimeout)
	defer cancel()

	cmd := shellCommand(cctx, command)
	// killed records whether the timeout or the end of ctx killed the
	// command, so that a command that exits just before the deadline is not
	// reported as timed out.
	var killed atomic.Bool
	cmd.Cancel = func() error {
		killed.Store(true)
		return killTree(cmd, false)
	}
	cmd.Dir = dir
	cmd.Env = commandEnv(os.Environ())
	cmd.WaitDelay = commandWaitDelay
	out := &tailBuffer{limit: maxCommandOutput}
	// The same writer for both streams makes os/exec use one pipe, which
	// keeps their lines in the order the command wrote them.
	cmd.Stdout, cmd.Stderr = out, out

	if err := cmd.Start(); err != nil {
		return commandResult{}, fmt.Errorf("start command: %w", err)
	}
	waitErr := cmd.Wait()
	// Whatever the command started and left running is killed too (where
	// the platform can reach it); it would otherwise keep running,
	// unsupervised, after regreen moved on.
	if err := killTree(cmd, true); err != nil {
		s.log.WarnContext(ctx, "could not kill what the command left running", slog.String("error", strconv.Quote(err.Error())))
	}
	if err := ctx.Err(); err != nil {
		return commandResult{}, fmt.Errorf("command interrupted: %w", err)
	}
	res := commandResult{
		ExitCode: cmd.ProcessState.ExitCode(),
		TimedOut: killed.Load(),
	}
	var exitErr *exec.ExitError
	if waitErr != nil && !res.TimedOut && !errors.As(waitErr, &exitErr) && !errors.Is(waitErr, exec.ErrWaitDelay) {
		return commandResult{}, fmt.Errorf("wait for command: %w", waitErr)
	}
	text, cut := failure.TrimLog(string(out.Bytes()), failure.DefaultLimits())
	res.Output = text
	res.Truncated = cut || out.Dropped()
	return res, nil
}

// commandEnv returns environ without the GitHub token variables (the
// github.com ones and the GitHub Enterprise ones gh reads) and with
// REGREEN=1, so a check command cannot read a token the developer's
// environment holds and can tell that regreen runs it. Names are compared case-insensitively
// because Windows environment names are.
func commandEnv(environ []string) []string {
	out := make([]string, 0, len(environ)+1)
	for _, kv := range environ {
		key, _, _ := strings.Cut(kv, "=")
		switch strings.ToUpper(key) {
		case "GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN", "REGREEN":
			continue
		}
		out = append(out, kv)
	}
	return append(out, "REGREEN=1")
}

// tailBuffer keeps the last limit bytes written to it. Writes never fail, so
// a chatty command is never blocked or killed by a full pipe.
type tailBuffer struct {
	mu      sync.Mutex
	buf     []byte
	limit   int
	dropped bool
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf = append(b.buf, p...)
	// Compact only when twice the limit is reached, so copying stays linear
	// in the amount written.
	if len(b.buf) > 2*b.limit {
		b.buf = append(b.buf[:0], b.buf[len(b.buf)-b.limit:]...)
		b.dropped = true
	}
	return len(p), nil
}

// Bytes returns the last limit bytes written.
func (b *tailBuffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.buf) > b.limit {
		b.buf = append(b.buf[:0], b.buf[len(b.buf)-b.limit:]...)
		b.dropped = true
	}
	return b.buf
}

// Dropped reports whether anything was discarded.
func (b *tailBuffer) Dropped() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.dropped || len(b.buf) > b.limit
}
