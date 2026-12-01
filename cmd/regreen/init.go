package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/Tawfiq-alqaidy/regreen-ci/internal/config"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/setup"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/vcs"
)

const initUsage = `Usage:
  regreen init [--agent claude-code|codex|other]

Sets up the current git repository for regreen: a regreen.yml template, a
pre-push hook that runs 'regreen verify --pre-push', and (for --agent
claude-code or codex) a rule that makes the agent ask before a direct git push.
Existing files that regreen did not write are never overwritten.

Without --agent, the 'agent' of the per-user config is used, else no agent
files are written and the hints are printed.

These files are local hints that an agent can bypass. The required CI check is
the guarantee.
`

// runInit implements "regreen init".
func runInit(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {} // errors and usage are printed below, in one place
	agent := fs.String("agent", "", "agent to set up: claude-code, codex or other")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, _ = fmt.Fprint(stdout, initUsage)
			return exitOK
		}
		_, _ = fmt.Fprintf(stderr, "regreen init: %v\n%s", err, initUsage)
		return exitUsage
	}
	if fs.NArg() > 0 {
		_, _ = fmt.Fprintf(stderr, "regreen init: unexpected argument %q\n%s", fs.Arg(0), initUsage)
		return exitUsage
	}
	switch *agent {
	case "", "claude-code", "codex", "other":
	default:
		_, _ = fmt.Fprintf(stderr, "regreen init: unknown agent %q: want claude-code, codex or other\n%s", *agent, initUsage)
		return exitUsage
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if *agent == "" {
		*agent = userAgent(ctx, stderr)
	}
	repo, err := vcs.Open(ctx, ".")
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "regreen init: not in a git repository: %v\n", err)
		return exitError
	}
	res, err := setup.Run(ctx, setup.Options{Repo: repo, Agent: *agent})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "regreen init: %v\n", err)
		return exitError
	}
	for _, a := range res.Actions {
		switch {
		case a.Path == "":
			_, _ = fmt.Fprintf(stdout, "%s: %s\n", a.Status, a.Note)
		case a.Note == "":
			_, _ = fmt.Fprintf(stdout, "%s %s\n", a.Status, a.Path)
		default:
			_, _ = fmt.Fprintf(stdout, "%s %s: %s\n", a.Status, a.Path, a.Note)
		}
	}
	_, _ = fmt.Fprintln(stdout, "\nNext steps:")
	for i, s := range res.NextSteps {
		_, _ = fmt.Fprintf(stdout, "  %d. %s\n", i+1, s)
	}
	return exitOK
}

// userAgent returns the agent from the per-user config, or "" when there is
// none. A broken user config is a warning, not a reason to stop: init works
// without it. An agent name init does not know (perhaps one a later version
// added) is treated as "other": init writes no agent files and prints the
// hint for other agents.
func userAgent(ctx context.Context, stderr io.Writer) string {
	path, err := config.UserConfigPath()
	if err != nil {
		return ""
	}
	u, err := config.LoadUser(ctx, path)
	if err != nil {
		if ua, ok := errors.AsType[*config.UnknownAgentError](err); ok {
			_, _ = fmt.Fprintf(stderr, "regreen init: the user config names unknown agent %q; it is treated as \"other\"\n", ua.Agent)
			return "other"
		}
		_, _ = fmt.Fprintf(stderr, "regreen init: ignoring the user config: %v\n", err)
		return ""
	}
	return u.Agent
}
