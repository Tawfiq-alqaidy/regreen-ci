package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"

	"github.com/Tawfiq-alqaidy/regreen-ci/internal/ci"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/ci/github"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/fix"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/mcpserver"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/state"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/vcs"
)

const mcpUsage = `Usage:
  regreen mcp

Runs the regreen MCP server over stdio for the current git repository.
Stdout carries only the protocol; diagnostics go to stderr. A GitHub token is
read from GH_TOKEN, GITHUB_TOKEN or 'gh auth token' when CI is first queried.

Sample MCP client configuration:

  {
    "mcpServers": {
      "regreen": {
        "command": "regreen",
        "args": ["mcp"]
      }
    }
  }
`

// nopWriteCloser lets run's plain io.Writer serve as the transport's
// WriteCloser without closing the stream the caller handed in.
type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

// runMCP implements "regreen mcp": it serves the MCP tools for the git
// repository in the current directory until the client disconnects or the
// process gets SIGINT or SIGTERM.
func runMCP(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		if args[0] == "-h" || args[0] == "--help" {
			_, _ = fmt.Fprint(stdout, mcpUsage)
			return exitOK
		}
		_, _ = fmt.Fprintf(stderr, "regreen mcp: unexpected argument %q\n%s", args[0], mcpUsage)
		return exitUsage
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	logger := slog.New(slog.NewTextHandler(stderr, nil))
	svc, err := newFixService(ctx, logger)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "regreen mcp: %v\n", err)
		return exitError
	}
	in, ok := stdin.(io.ReadCloser)
	if !ok {
		in = io.NopCloser(stdin)
	}
	// On SIGINT or SIGTERM the SDK waits for a running tool call instead of
	// cancelling it, so the service is closed as soon as ctx ends: that
	// cancels the call (killing its command) and lets Run return.
	stopClose := context.AfterFunc(ctx, svc.Close)
	defer stopClose()
	// After SIGINT or SIGTERM, Run returns the cancellation as an error;
	// that is the normal way to stop, so it exits 0.
	err = mcpserver.Run(ctx, svc, resolveVersion(version, readBuildInfo), in, nopWriteCloser{stdout}, logger)
	stopped := ctx.Err() != nil
	// The client may have disconnected instead: cancel and wait for any call
	// still running, so that no check command outlives regreen.
	stop()
	svc.Close()
	if err != nil && !stopped {
		_, _ = fmt.Fprintf(stderr, "regreen mcp: %v\n", err)
		return exitError
	}
	return exitOK
}

// newFixService opens the repository in the current directory and the local
// state, and builds the fix service over them.
func newFixService(ctx context.Context, logger *slog.Logger) (*fix.Service, error) {
	wd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	repo, err := vcs.Open(ctx, wd)
	if err != nil {
		return nil, fmt.Errorf("open the git repository in the current directory: %w", err)
	}
	dir, err := state.Dir()
	if err != nil {
		return nil, fmt.Errorf("find the state directory: %w", err)
	}
	store, err := state.Open(dir)
	if err != nil {
		return nil, fmt.Errorf("open the state directory: %w", err)
	}
	return fix.New(fix.Options{
		Repo:         repo,
		Provider:     lazyProvider(),
		State:        store,
		WorktreeRoot: filepath.Join(dir, "worktrees"),
		Logger:       logger,
	})
}

// lazyProvider builds the GitHub provider on first use, so the server starts
// without a token and a missing one is reported by the tool that needs it.
// Only a success is kept; a failure is retried on the next call, because the
// developer may fix the token while the server runs.
func lazyProvider() func(context.Context) (ci.Provider, error) {
	var (
		mu sync.Mutex
		p  ci.Provider
	)
	return func(ctx context.Context) (ci.Provider, error) {
		mu.Lock()
		defer mu.Unlock()
		if p != nil {
			return p, nil
		}
		token, err := github.Token(ctx)
		if err != nil {
			return nil, err
		}
		gp, err := github.New(token)
		if err != nil {
			return nil, err
		}
		p = gp
		return p, nil
	}
}
