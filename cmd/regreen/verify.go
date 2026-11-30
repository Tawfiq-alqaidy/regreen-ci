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
                     pull request head from the event file, else GITHUB_SHA,
                     else HEAD.
  --base <commit>    Full commit hash of the base branch to read the policy
                     from. Default: the tip of the remote's default branch.
  --repo <name>      CI repository as host/owner/name. Default: GITHUB_REPOSITORY
                     (on github.com), else the remote's URL.
  --remote <name>    Remote to ask for the default branch. Default: origin.
  --pre-push         Run as a git pre-push hook: the arguments are the two that
                     git passes (the remote's name and URL) and the pushed refs
                     are read from stdin. --head, --base and --remote do not
                     apply. The URL is not used and never printed.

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
	fs.SetOutput(stderr)
	fs.Usage = func() {} // errors and usage are printed below, in one place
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
	var ciRepo ci.Repo
	var haveRepo bool
	if set["repo"] {
		r, err := parseRepoFlag(*repoFlag)
		if err != nil {
			return usageErr("%v", err)
		}
		ciRepo, haveRepo = r, true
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
	if !haveRepo {
		ciRepo, err = ciRepoFor(ctx, repo, remoteName)
		if err != nil {
			return fail(err)
		}
	}
	inActions := getenv("GITHUB_ACTIONS") == "true"
	v := verifier{
		o: verify.Options{
			Repo:     repo,
			Provider: verifyProvider(),
			CIRepo:   ciRepo,
			Remote:   remoteName,
			Logger:   slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelWarn})),
		},
		stdout: stdout, stderr: stderr, annotate: inActions,
	}

	if *pre {
		return v.prePush(ctx, stdin)
	}
	if !set["head"] {
		*head, err = defaultHead(ctx, repo, inActions)
		if err != nil {
			return fail(err)
		}
	}
	if v.check(ctx, verify.Request{Head: *head, Base: *base}) {
		return exitOK
	}
	return exitError
}

// verifier runs the engine and prints each verdict.
type verifier struct {
	o              verify.Options
	stdout, stderr io.Writer
	annotate       bool
}

// check judges one request, prints the report or the error, and reports
// whether the push passed.
func (v verifier) check(ctx context.Context, req verify.Request) bool {
	res, err := verify.Run(ctx, v.o, req)
	if err != nil {
		_, _ = fmt.Fprintf(v.stderr, "regreen verify: could not verify: %v\n", err)
		return false
	}
	verify.Text(v.stdout, res)
	if v.annotate {
		verify.GitHubAnnotations(v.stdout, res)
	}
	return res.OK
}

// prePush judges every pushed ref that is not a delete. The base is left
// empty on purpose: the policy comes from the remote's default branch, never
// from the ref's old remote tip, which the pusher wrote with an earlier push.
// Every ref is judged, so one report names all the problems.
func (v verifier) prePush(ctx context.Context, stdin io.Reader) int {
	refs, err := verify.ParsePrePush(stdin)
	if err != nil {
		_, _ = fmt.Fprintf(v.stderr, "regreen verify: could not verify: read the pushed refs: %v\n", err)
		return exitError
	}
	if _, err := v.o.Repo.RemoteURL(ctx, v.o.Remote); err != nil {
		_, _ = fmt.Fprintf(v.stderr, "regreen verify: could not verify: remote %q is not configured: %v\n", v.o.Remote, err)
		return exitError
	}
	code := exitOK
	for _, ref := range refs {
		if ref.Deletes() {
			continue
		}
		if !v.check(ctx, verify.Request{Head: ref.LocalSHA}) {
			code = exitError
		}
	}
	return code
}

// parseRepoFlag parses host/owner/name.
func parseRepoFlag(s string) (ci.Repo, error) {
	parts := strings.Split(s, "/")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return ci.Repo{}, errors.New("--repo must be host/owner/name")
	}
	return ci.Repo{Host: parts[0], Owner: parts[1], Name: parts[2]}, nil
}

// ciRepoFor names the CI repository: GITHUB_REPOSITORY, else the URL of the
// configured remote (never a URL argument).
func ciRepoFor(ctx context.Context, repo *vcs.Repo, remote string) (ci.Repo, error) {
	if gr := getenv("GITHUB_REPOSITORY"); gr != "" {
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
