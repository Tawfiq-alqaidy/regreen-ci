// Package fix is regreen's fix workflow: it waits for CI on a commit, sets up
// the directory a coding agent edits in, describes a failure, and (in later
// files) validates, commits and pushes the agent's fix. The agent is not
// trusted: every identifier it passes in is checked against git and the CI
// provider, and the rules come from the remote's default branch, never from a
// working tree.
package fix

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/Tawfiq-alqaidy/regreen-ci/internal/ci"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/config"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/failure"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/state"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/vcs"
)

// Defaults for the zero values of Options.
const (
	DefaultWaitBudget     = 45 * time.Second
	DefaultPollInterval   = 5 * time.Second
	DefaultCommandTimeout = 10 * time.Minute
)

const (
	// defaultRemote is used when the current branch has no upstream (A10).
	defaultRemote = "origin"
	// maxConfigBytes caps the regreen.yml read from the base branch.
	maxConfigBytes = 1 << 20
	// maxChainWalk matches the walk cap of vcs.Chain.
	maxChainWalk = 1000
	// maxFailureIDBytes bounds a failure ID before it reaches the provider.
	maxFailureIDBytes = 1024

	modeInPlace  = "in_place"
	modeWorktree = "worktree"
)

// Options configures a Service.
type Options struct {
	Repo     *vcs.Repo                                  // the developer's checkout (server working directory)
	Provider func(context.Context) (ci.Provider, error) // called lazily; a successful result is cached
	State    *state.Store
	// WorktreeRoot is where worktrees are created (<state dir>/worktrees).
	WorktreeRoot   string
	Logger         *slog.Logger  // stderr only; nil discards
	WaitBudget     time.Duration // default 45s
	PollInterval   time.Duration // default 5s
	CommandTimeout time.Duration // default 10m
	// Progress receives progress messages; WithProgress overrides it per
	// call. It may be nil.
	Progress func(ctx context.Context, message string)
}

// Service runs the fix workflow for one repository checkout. Its methods are
// safe for concurrent use; they run one at a time.
type Service struct {
	// mu is held for the whole of every public method, so a call repeated
	// after a client timeout waits for the first one instead of racing it
	// over the same working tree.
	mu  sync.Mutex
	o   Options
	log *slog.Logger

	prov ci.Provider
	// failureCommits maps repoKey+failure ID to the commit whose status
	// listed it, for run-level failures whose log has no commit.
	failureCommits map[string]string
	// statuses holds the failure statuses WaitForCI saw, by repoKey+commit.
	statuses map[string]ci.CommitStatus
	// rootFiles caches rootErrorFiles by repoKey+root.
	rootFiles map[string][]string
}

// New checks o, fills in defaults and returns a Service. It does no I/O.
func New(o Options) (*Service, error) {
	switch {
	case o.Repo == nil:
		return nil, errors.New("fix: Options.Repo is nil")
	case o.Provider == nil:
		return nil, errors.New("fix: Options.Provider is nil")
	case o.State == nil:
		return nil, errors.New("fix: Options.State is nil")
	case o.WorktreeRoot == "":
		return nil, errors.New("fix: Options.WorktreeRoot is empty")
	}
	root, err := filepath.Abs(o.WorktreeRoot)
	if err != nil {
		return nil, fmt.Errorf("fix: worktree root: %w", err)
	}
	o.WorktreeRoot = root
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.WaitBudget <= 0 {
		o.WaitBudget = DefaultWaitBudget
	}
	if o.PollInterval <= 0 {
		o.PollInterval = DefaultPollInterval
	}
	if o.CommandTimeout <= 0 {
		o.CommandTimeout = DefaultCommandTimeout
	}
	return &Service{
		o:              o,
		log:            o.Logger,
		failureCommits: map[string]string{},
		statuses:       map[string]ci.CommitStatus{},
		rootFiles:      map[string][]string{},
	}, nil
}

type progressKey struct{}

// WithProgress returns a context whose calls report progress to f instead of
// Options.Progress.
func WithProgress(ctx context.Context, f func(message string)) context.Context {
	return context.WithValue(ctx, progressKey{}, f)
}

// progress sends message to the context's progress function, else to
// Options.Progress.
func (s *Service) progress(ctx context.Context, message string) {
	if f, ok := ctx.Value(progressKey{}).(func(string)); ok && f != nil {
		f(message)
		return
	}
	if s.o.Progress != nil {
		s.o.Progress(ctx, message)
	}
}

// provider returns the CI provider, creating it on first use. Only a
// success is cached, so a developer who logs in after a failed token lookup
// does not have to restart the server.
func (s *Service) provider(ctx context.Context) (ci.Provider, error) {
	if s.prov != nil {
		return s.prov, nil
	}
	p, err := s.o.Provider(ctx)
	if err != nil {
		return nil, fmt.Errorf("set up the CI provider: %w", err)
	}
	if p == nil {
		return nil, errors.New("set up the CI provider: no provider")
	}
	s.prov = p
	return p, nil
}

// target is the remote regreen works against and the CI repository it maps
// to.
type target struct {
	remote string
	ciRepo ci.Repo
	key    string // ciRepo.String(); the key of the state file
}

// target finds the remote: the upstream remote of the current branch, else
// origin (A10). A hostile upstream configuration is an error, not a reason to
// fall back.
func (s *Service) target(ctx context.Context) (target, error) {
	remote := defaultRemote
	branch, onBranch, err := s.o.Repo.CurrentBranch(ctx)
	if err != nil {
		return target{}, fmt.Errorf("find the current branch: %w", err)
	}
	if onBranch {
		up, _, ok, err := s.o.Repo.Upstream(ctx, branch)
		if err != nil {
			return target{}, fmt.Errorf("find the upstream of the current branch: %w", err)
		}
		if ok {
			remote = up
		}
	}
	url, err := s.o.Repo.RemoteURL(ctx, remote)
	if err != nil {
		return target{}, fmt.Errorf("read the URL of remote %q: %w", remote, err)
	}
	repo, err := ci.ParseRemote(url)
	if err != nil {
		return target{}, fmt.Errorf("remote %q: %w", remote, err)
	}
	return target{remote: remote, ciRepo: repo, key: repo.String()}, nil
}

// baseConfig reads regreen.yml from the remote's default branch as a git
// object (decision M1). It never reads a working tree: the agent can edit
// those, and the failing commit itself may have changed the file. It returns
// the config and the name of the default branch.
func (s *Service) baseConfig(ctx context.Context, remote string) (*config.Repo, string, error) {
	branch, commit, err := s.o.Repo.RemoteDefault(ctx, remote)
	if err != nil {
		return nil, "", fmt.Errorf("find the default branch of %q: %w", remote, err)
	}
	if err := s.o.Repo.EnsureCommit(ctx, remote, branch, commit); err != nil {
		return nil, "", fmt.Errorf("fetch the base branch %s: %w", branch, err)
	}
	data, found, err := s.o.Repo.ShowFile(ctx, commit, config.RepoFileName, maxConfigBytes)
	if err != nil {
		return nil, "", fmt.Errorf("read %s on the base branch %s: %w", config.RepoFileName, branch, err)
	}
	if !found {
		return nil, "", fmt.Errorf("no %s on the base branch %s; regreen reads its rules from there", config.RepoFileName, branch)
	}
	cfg, err := config.ParseRepo(data)
	if err != nil {
		return nil, "", fmt.Errorf("%s on the base branch %s: %w", config.RepoFileName, branch, err)
	}
	return cfg, branch, nil
}

// descendsThroughFixes reports whether head is commit, or reaches commit
// along first parents through commits that all carry a Regreen-Fix trailer
// (A8). Anything else above commit (an agent's own commit, a rebase onto
// other work) means the directory no longer holds a fix of commit.
func descendsThroughFixes(ctx context.Context, r *vcs.Repo, commit, head string) (bool, error) {
	if head == commit {
		return true, nil
	}
	log, err := r.Log(ctx, head, maxChainWalk+1)
	if err != nil {
		return false, err
	}
	for _, c := range log {
		if c.Hash == commit {
			return true, nil
		}
		if !c.HasFix {
			return false, nil
		}
	}
	return false, nil
}

// worktreePath is where the worktree for a branch of a repository lives.
// Hashes keep untrusted names out of the path.
func (s *Service) worktreePath(repoKey, branch string) string {
	return filepath.Join(s.o.WorktreeRoot, shortHash(repoKey), shortHash(branch))
}

func shortHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:16]
}

// claimWorkdir checks a claim's Workdir against the only two places regreen
// ever puts one: the main checkout (in_place) or the worktree path for the
// claim's branch. The state file is writable by the agent, so a Workdir
// anywhere else is refused.
func (s *Service) claimWorkdir(t target, c state.Claim) (string, error) {
	var want string
	switch c.Mode {
	case modeInPlace:
		want = s.o.Repo.Dir()
	case modeWorktree:
		if c.Branch == "" {
			return "", errors.New("the claim names no branch")
		}
		want = s.worktreePath(t.key, c.Branch)
	default:
		return "", fmt.Errorf("the claim has an unknown mode %q", c.Mode)
	}
	if c.Workdir != want {
		return "", fmt.Errorf("the claim's workdir %q is not where regreen puts one", c.Workdir)
	}
	return want, nil
}

// isWorktreeRoot reports whether dir is the top of a git working tree, so
// that git run there does not silently find an enclosing repository.
func isWorktreeRoot(ctx context.Context, dir string) bool {
	r, err := vcs.Open(ctx, dir)
	if err != nil {
		return false
	}
	a, errA := filepath.EvalSymlinks(r.Dir())
	b, errB := filepath.EvalSymlinks(dir)
	return errA == nil && errB == nil && a == b
}

// usableWorkdir reports whether a claim's workdir can be used again for
// commit: it is where regreen puts workdirs, it exists as a working tree, and
// its HEAD is commit or a fix of it. It returns the Repo for it.
func (s *Service) usableWorkdir(ctx context.Context, t target, c state.Claim, commit string) (*vcs.Repo, bool) {
	if c.Workdir == "" {
		return nil, false
	}
	dir, err := s.claimWorkdir(t, c)
	if err != nil {
		return nil, false
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() || !isWorktreeRoot(ctx, dir) {
		return nil, false
	}
	work := s.o.Repo.At(dir)
	head, err := work.Head(ctx)
	if err != nil {
		return nil, false
	}
	ok, err := descendsThroughFixes(ctx, work, commit, head)
	return work, err == nil && ok
}

// fixContext is everything the fix tools know about one failure.
type fixContext struct {
	repoKey      string
	ciRepo       ci.Repo
	commit       string // the failing commit being fixed
	claim        state.Claim
	work         *vcs.Repo // the claim's workdir
	chain        vcs.Chain // Chain(commit)
	cfg          *config.Repo
	stepLog      ci.StepLog
	failure      failure.Failure
	errorFiles   []string // the files the fix may edit (A7)
	attemptsUsed int
}

// resolve turns a failure ID from the agent into the context of the failure
// it names. The provider rebuilds the step and its commit from its own
// records; that commit must be claimed with a workdir whose HEAD is the
// commit or a fix of it (Notes for M3 #1, A8).
func (s *Service) resolve(ctx context.Context, failureID string) (*fixContext, error) {
	if failureID == "" {
		return nil, errors.New("failure_id is empty")
	}
	if len(failureID) > maxFailureIDBytes {
		return nil, fmt.Errorf("failure_id is longer than %d bytes", maxFailureIDBytes)
	}
	t, err := s.target(ctx)
	if err != nil {
		return nil, err
	}
	prov, err := s.provider(ctx)
	if err != nil {
		return nil, err
	}
	sl, err := prov.FailureLog(ctx, t.ciRepo, failureID)
	if err != nil {
		return nil, fmt.Errorf("look up the failure: %w", err)
	}
	commit := sl.Commit
	known, seen := s.failureCommits[t.key+"\x00"+failureID]
	switch {
	case commit == "" && !seen:
		return nil, errors.New("this failure has no commit in its log; call wait_for_ci first")
	case commit == "":
		commit = known
	case seen && known != commit:
		return nil, fmt.Errorf("the failure resolves to commit %s, but wait_for_ci listed it for %s", commit, known)
	}
	if !ci.ValidCommit(commit) {
		return nil, errors.New("the provider returned an invalid commit for this failure")
	}

	claim, ok, err := s.o.State.Lookup(t.key, commit)
	if err != nil {
		return nil, fmt.Errorf("read the claim: %w", err)
	}
	if !ok || claim.Workdir == "" {
		return nil, fmt.Errorf("commit %s has no workdir; call wait_for_ci with commit %s first", commit, commit)
	}
	if claim.Remote != t.remote {
		return nil, fmt.Errorf("commit %s was claimed for remote %q, but the current remote is %q; call wait_for_ci again", commit, claim.Remote, t.remote)
	}
	dir, err := s.claimWorkdir(t, claim)
	if err != nil {
		return nil, fmt.Errorf("commit %s: %w; call wait_for_ci again", commit, err)
	}
	if !isWorktreeRoot(ctx, dir) {
		return nil, fmt.Errorf("the workdir %s is gone; call wait_for_ci with commit %s again", dir, commit)
	}
	work := s.o.Repo.At(dir)
	head, err := work.Head(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the workdir HEAD: %w", err)
	}
	if ok, err := descendsThroughFixes(ctx, work, commit, head); err != nil {
		return nil, fmt.Errorf("check the workdir history: %w", err)
	} else if !ok {
		return nil, fmt.Errorf("the workdir %s is at %s, which is neither commit %s nor a regreen fix of it; call wait_for_ci again", dir, head, commit)
	}

	chain, err := work.Chain(ctx, commit)
	if err != nil {
		return nil, fmt.Errorf("walk the fix chain: %w", err)
	}
	cfg, base, err := s.baseConfig(ctx, t.remote)
	if err != nil {
		return nil, err
	}
	if claim.Branch == base {
		// The claim is written only after this check in WaitForCI; meeting it
		// here means the state file was edited (decision M5).
		return nil, fmt.Errorf("regreen does not push to the default branch %s", base)
	}
	files, err := work.ListFiles(ctx, chain.Root)
	if err != nil {
		return nil, fmt.Errorf("list the files of %s: %w", chain.Root, err)
	}
	f := failure.Build(sl, cfg.Checks, files, failure.DefaultLimits())
	f.Commit = commit
	errorFiles, err := s.rootErrorFiles(ctx, prov, t, chain.Root, cfg, files)
	if err != nil {
		return nil, err
	}
	rejections, err := s.o.State.Rejections(t.key, chain.Root)
	if err != nil {
		return nil, fmt.Errorf("read the rejection count: %w", err)
	}
	return &fixContext{
		repoKey:      t.key,
		ciRepo:       t.ciRepo,
		commit:       commit,
		claim:        claim,
		work:         work,
		chain:        chain,
		cfg:          cfg,
		stepLog:      sl,
		failure:      f,
		errorFiles:   errorFiles,
		attemptsUsed: chain.Attempts + rejections,
	}, nil
}
