package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/Tawfiq-alqaidy/regreen-ci/internal/ci"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/vcs"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/verify"
)

const verifyUsage = `Usage:
  regreen verify [--head <commit>] [--base <commit>] [--repo <host/owner/name>] [--remote <name>]
  regreen verify --pre-push <remote-name> <remote-url>

Checks the regreen fix commits of a push against the policy read from the base
branch (the remote's default branch tip unless --base names a commit). Commits
without a Regreen-Fix trailer are left to human review. Exit status: 0 when
the push passes, 1 when it breaks the policy or could not be verified, 2 on a
usage error. The report goes to stdout, diagnostics to stderr.

Flags:
  --head <commit>    Full commit hash to check. Default: in GitHub Actions the
                     pull request head from the event file, else GITHUB_SHA
                     (both only in GitHub Actions), else HEAD.
  --base <commit>    Full commit hash of the base branch to read the policy
                     from. Default: the tip of the remote's default branch.
  --repo <name>      CI repository as host/owner/name, needed only when there
                     are fix commits to judge. Default: GITHUB_REPOSITORY (only
                     in GitHub Actions; on github.com), else the remote's URL.
  --remote <name>    Remote to ask for the default branch. Default: origin.
  --pre-push         Run as a git pre-push hook: the arguments are the two that
                     git passes (the remote's name, or the URL for a push to a
                     URL, and the URL) and the pushed refs are read from stdin.
                     --head, --base and --remote do not apply. The URL is not
                     used and never printed. A push to a URL, or to a remote
                     with no default branch, passes only when no commit in the
                     pushed history is a regreen fix commit.

GITHUB_SHA, GITHUB_EVENT_PATH and GITHUB_REPOSITORY are read only in GitHub
Actions (when GITHUB_ACTIONS is "true"); elsewhere they are ignored.

Commit hashes must be given in full, in lower case; names such as HEAD or
abbreviations are refused.

A GitHub token is read from GH_TOKEN, GITHUB_TOKEN or 'gh auth token'.

Example GitHub Actions job (pin the action versions to a commit hash or a
release you trust; full history is required, so fetch-depth must be 0):

  name: regreen
  on: pull_request
  permissions:
    contents: read
    actions: read
  jobs:
    verify:
      runs-on: ubuntu-latest
      steps:
        - uses: actions/checkout@v4   # pin this version
          with:
            fetch-depth: 0
        - uses: actions/setup-go@v5   # pin this version
          with:
            go-version: stable
        - run: go install github.com/Tawfiq-alqaidy/regreen-ci/cmd/regreen@latest   # pin a version
        - run: regreen verify
          env:
            GH_TOKEN: ${{ github.token }}
`

// Variables so tests can replace the environment and the CI provider.
var (
	getenv = os.Getenv
	// verifyProvider returns the lazy provider factory for one verify run.
	verifyProvider = lazyProvider
)

// maxEventBytes caps the GitHub event file read. The file holds the pull
// request's title and body, which the pusher controls.
const maxEventBytes = 4 << 20

// runVerify implements "regreen verify".
func runVerify(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	// The flag package would print a parse error itself; it is printed below,
	// once, with the usage.
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	head := fs.String("head", "", "commit to check")
	base := fs.String("base", "", "commit of the base branch")
	repoFlag := fs.String("repo", "", "CI repository as host/owner/name")
	remote := fs.String("remote", "", "remote name")
	pre := fs.Bool("pre-push", false, "run as a pre-push hook")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, _ = fmt.Fprint(stdout, verifyUsage)
			return exitOK
		}
		_, _ = fmt.Fprintf(stderr, "regreen verify: %v\n%s", err, verifyUsage)
		return exitUsage
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	usageErr := func(format string, a ...any) int {
		_, _ = fmt.Fprintf(stderr, "regreen verify: "+format+"\n%s", append(a, verifyUsage)...)
		return exitUsage
	}

	var hookRemote string
	if *pre {
		if fs.NArg() != 2 {
			return usageErr("--pre-push takes the remote name and the remote URL")
		}
		if set["head"] || set["base"] || set["remote"] {
			return usageErr("--head, --base and --remote do not apply to --pre-push")
		}
		hookRemote = fs.Arg(0)
	} else if fs.NArg() > 0 {
		return usageErr("unexpected argument %q", fs.Arg(0))
	}
	for _, c := range []struct {
		flag, value string
	}{{"head", *head}, {"base", *base}} {
		if set[c.flag] && !ci.ValidCommit(c.value) {
			return usageErr("--%s must be a full lower-case commit hash", c.flag)
		}
	}
	if set["remote"] && (*remote == "" || strings.HasPrefix(*remote, "-")) {
		return usageErr("--remote must be a remote name")
	}
	var fixedRepo *ci.Repo
	if set["repo"] {
		r, err := parseRepoFlag(*repoFlag)
		if err != nil {
			return usageErr("%v", err)
		}
		fixedRepo = &r
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	fail := func(err error) int {
		_, _ = fmt.Fprintf(stderr, "regreen verify: could not verify: %v\n", err)
		return exitError
	}
	repo, err := vcs.Open(ctx, ".")
	if err != nil {
		return fail(fmt.Errorf("open the git repository in the current directory: %w", err))
	}
	remoteName := *remote
	if *pre {
		remoteName = hookRemote
	}
	if remoteName == "" {
		remoteName = "origin"
	}
	inActions := getenv("GITHUB_ACTIONS") == "true"
	o := verify.Options{
		Repo:     repo,
		Provider: verifyProvider(),
		// The CI repository is named only when a fix commit is judged, so a
		// remote whose URL names none (a path, file://) does not stop an
		// ordinary push.
		CIRepo: func(ctx context.Context) (ci.Repo, error) {
			if fixedRepo != nil {
				return *fixedRepo, nil
			}
			return ciRepoFor(ctx, repo, remoteName, inActions)
		},
		Remote: remoteName,
		Logger: slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelWarn})),
	}

	if *pre {
		ok, err := verify.PrePush(ctx, o, hookRemote, stdin, stdout)
		if err != nil {
			return fail(err)
		}
		if !ok {
			return exitError
		}
		return exitOK
	}
	if !set["head"] {
		*head, err = defaultHead(ctx, repo, inActions)
		if err != nil {
			return fail(err)
		}
	}
	res, err := verify.Run(ctx, o, verify.Request{Head: *head, Base: *base})
	if err != nil {
		return fail(err)
	}
	verify.Text(stdout, res)
	if inActions {
		verify.GitHubAnnotations(stdout, res)
	}
	if !res.OK {
		return exitError
	}
	return exitOK
}

// parseRepoFlag parses host/owner/name.
func parseRepoFlag(s string) (ci.Repo, error) {
	parts := strings.Split(s, "/")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return ci.Repo{}, errors.New("--repo must be host/owner/name")
	}
	return ci.Repo{Host: parts[0], Owner: parts[1], Name: parts[2]}, nil
}

// ciRepoFor names the CI repository: in GitHub Actions GITHUB_REPOSITORY,
// else the URL of the configured remote (never a URL argument). Outside
// Actions GITHUB_REPOSITORY is ignored, as GITHUB_SHA is: a stray value in a
// developer's shell must not redirect the hook to another repository's CI.
func ciRepoFor(ctx context.Context, repo *vcs.Repo, remote string, inActions bool) (ci.Repo, error) {
	if gr := getenv("GITHUB_REPOSITORY"); inActions && gr != "" {
		parts := strings.Split(gr, "/")
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
			return ci.Repo{}, errors.New("GITHUB_REPOSITORY is not owner/name")
		}
		return ci.Repo{Host: "github.com", Owner: parts[0], Name: parts[1]}, nil
	}
	url, err := repo.RemoteURL(ctx, remote)
	if err != nil {
		return ci.Repo{}, fmt.Errorf("find the URL of remote %q (use --repo or --remote): %w", remote, err)
	}
	r, err := ci.ParseRemote(url)
	if err != nil {
		return ci.Repo{}, fmt.Errorf("read the repository from the URL of remote %q (use --repo): %w", remote, err)
	}
	return r, nil
}

// defaultHead picks the commit to verify when --head is not given: in GitHub
// Actions the pull request head from the event file (GITHUB_SHA is the merge
// commit there), else GITHUB_SHA, else HEAD. Values from the environment are
// held to the same rule as the flag: a full hash that exists.
func defaultHead(ctx context.Context, repo *vcs.Repo, inActions bool) (string, error) {
	if inActions {
		sha, found, err := eventHead(getenv("GITHUB_EVENT_PATH"))
		if err != nil {
			return "", err
		}
		if found {
			return repo.ResolveCommit(ctx, sha)
		}
		if sha := getenv("GITHUB_SHA"); sha != "" {
			if !ci.ValidCommit(sha) {
				return "", errors.New("GITHUB_SHA is not a full lower-case commit hash")
			}
			return repo.ResolveCommit(ctx, sha)
		}
	}
	return repo.Head(ctx)
}

// eventHead reads pull_request.head.sha from the event file. It decodes that
// one field only, from at most maxEventBytes, because the file holds text the
// pusher controls. found is false when there is no path or no such field (a
// push event); a value that is not a full hash is an error, and the error
// never repeats what the file said.
func eventHead(path string) (sha string, found bool, err error) {
	if path == "" {
		return "", false, nil
	}
	f, err := os.Open(path) //nolint:gosec // G304: the path is GITHUB_EVENT_PATH, set by the runner
	if err != nil {
		return "", false, fmt.Errorf("read the GitHub event file: %w", err)
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxEventBytes+1))
	if err != nil {
		return "", false, fmt.Errorf("read the GitHub event file: %w", err)
	}
	if len(data) > maxEventBytes {
		return "", false, fmt.Errorf("the GitHub event file is larger than %d bytes", maxEventBytes)
	}
	var ev struct {
		PullRequest *struct {
			Head *struct {
				SHA *string `json:"sha"`
			} `json:"head"`
		} `json:"pull_request"`
	}
	if err := json.Unmarshal(data, &ev); err != nil {
		return "", false, errors.New("the GitHub event file is not valid JSON of the expected shape")
	}
	if ev.PullRequest == nil || ev.PullRequest.Head == nil || ev.PullRequest.Head.SHA == nil {
		return "", false, nil
	}
	if !ci.ValidCommit(*ev.PullRequest.Head.SHA) {
		return "", false, errors.New("pull_request.head.sha in the GitHub event file is not a full lower-case commit hash")
	}
	return *ev.PullRequest.Head.SHA, true, nil
}
