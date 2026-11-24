package fix

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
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
// passes or ctx ends; a timeout is reported in the result, the end of ctx
// as an error.
func (s *Service) runCommand(ctx context.Context, dir, command string) (commandResult, error) {
	if err := ctx.Err(); err != nil {
		return commandResult{}, err
	}
	cctx, cancel := context.WithTimeout(ctx, s.o.CommandTimeout)
	defer cancel()

	cmd := shellCommand(cctx, command)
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
	if err := ctx.Err(); err != nil {
		return commandResult{}, fmt.Errorf("command interrupted: %w", err)
	}
	res := commandResult{
		ExitCode: cmd.ProcessState.ExitCode(),
		TimedOut: errors.Is(cctx.Err(), context.DeadlineExceeded),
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

// commandEnv returns environ without the GitHub token variables and with
// REGREEN=1, so a check command cannot read the token regreen may hold and
// can tell that regreen runs it. Names are compared case-insensitively
// because Windows environment names are.
func commandEnv(environ []string) []string {
	out := make([]string, 0, len(environ)+1)
	for _, kv := range environ {
		key, _, _ := strings.Cut(kv, "=")
		switch strings.ToUpper(key) {
		case "GH_TOKEN", "GITHUB_TOKEN", "REGREEN":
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
