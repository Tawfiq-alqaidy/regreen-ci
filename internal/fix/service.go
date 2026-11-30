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
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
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

// closeWait bounds how long Close waits for the call in flight.
const closeWait = 15 * time.Second

// Timeouts of the git steps that write (see writeContext). They replace the
// call's cancellation, so they are generous: a slow disk, a large index or a
// pre-push hook must not be cut off half-way.
const (
	gitWriteTimeout = 2 * time.Minute
	pushTimeout     = 5 * time.Minute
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
	// life ends when Close is called; every call's context ends with it.
	life     context.Context
	stopLife context.CancelFunc

	prov ci.Provider
	// failureCommits maps repoKey+failure ID to the commit whose status
	// listed it, for run-level failures whose log has no commit.
	failureCommits map[string]string
	// statuses holds the failure statuses WaitForCI saw, by repoKey+commit.
	statuses map[string]ci.CommitStatus
	// rootFiles caches rootErrorFiles by repoKey+root.
	rootFiles map[string][]string
	// submitted holds the attempt commits SubmitFix made in this process,
	// by repoKey+hash. Only these are pushed again without being judged
	// again; an attempt commit found in a workdir but not made here may be
	// the agent's own forgery.
	submitted map[string]bool
	// lastRejected is the last rejected submission per repoKey+failing
	// commit, so that the same work submitted again (a lost reply) is not
	// counted twice.
	lastRejected map[string]rejectedSubmission
}

// New checks o, fills in defaults and returns a Service. It creates the
// worktree root (mode 0700) and keeps its path with symlinks resolved, so
// that any symlink found below it later can only have been planted.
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
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, fmt.Errorf("fix: create the worktree root: %w", err)
	}
	if root, err = filepath.EvalSymlinks(root); err != nil {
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
	life, stopLife := context.WithCancel(context.Background())
	return &Service{
		o:              o,
		log:            o.Logger,
		life:           life,
		stopLife:       stopLife,
		failureCommits: map[string]string{},
		statuses:       map[string]ci.CommitStatus{},
		rootFiles:      map[string][]string{},
		submitted:      map[string]bool{},
		lastRejected:   map[string]rejectedSubmission{},
	}, nil
}

// Close ends the service. It cancels the call in flight, which kills its
// command's process group, and makes every later call fail at once; then
// it waits for the call in flight to return by taking the mutex, so that
// nothing regreen started outlives the process. It gives up after 15
// seconds. It is safe to call more than once and from several goroutines.
//
// The cancellation is needed because the MCP SDK does not cancel a running
// tool call when the server's context ends: it waits for the call.
func (s *Service) Close() {
	s.closeWithin(closeWait)
}

// closeWithin is Close with its wait bounded by d. It reports whether the
// call in flight (if any) returned in time.
func (s *Service) closeWithin(d time.Duration) bool {
	s.stopLife()
	got := make(chan struct{})
	go func() {
		s.mu.Lock()
		s.mu.Unlock() //nolint:staticcheck // SA2001: taking the lock is the wait
		close(got)
	}()
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-got:
		return true
	case <-timer.C:
		s.log.Warn("a tool call was still running when regreen stopped waiting for it")
		return false
	}
}

// callContext returns ctx, also cancelled when Close is called. Every
// public method uses it for all its work.
func (s *Service) callContext(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)
	if s.life.Err() != nil {
		cancel() // closed already: fail before any work starts
	}
	stop := context.AfterFunc(s.life, cancel)
	return ctx, func() {
		stop()
		cancel()
	}
}

// uncancelled returns the context a git step that writes runs under: ctx
// without its cancellation, ended only by the timeout d. Cancelling a call
// (Close, or a client that disconnects) kills whatever runs under the call's
// context; git killed half-way through a write leaves .git/index.lock or a
// ref lock that the developer must remove by hand, or a half-made stash,
// commit or worktree. Such a step is short next to a check command, so it is
// let finish.
func uncancelled(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), d)
}

// writeContext is uncancelled for a step that starts a new write: once the
// call is cancelled, it starts nothing and returns the context's error, so
// that a cancelled call stops between writes instead of going on to commit
// or push.
func writeContext(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, fmt.Errorf("the call was cancelled: %w", err)
	}
	wctx, done := uncancelled(ctx, d)
	return wctx, done, nil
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
// successful lookup is cached (approved deviation from "called once"): after
// a failed token lookup the next call tries again, so a developer who logs
// in does not have to restart the server, and once a lookup succeeds the
// factory is never called again.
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
	// heads is the remote's branches, asked for at most once per call.
	heads *remoteHeads
}

// remoteHeads is the branches of a remote as the remote itself reports them
// (git ls-remote --heads), asked for on first use and kept for the rest of
// one tool call. Local remote-tracking refs are never read for this: the
// agent can rewrite them to point a fix at another branch, and they can be
// stale (D78). The answer is not kept across calls, because the remote
// changes between them.
type remoteHeads struct {
	repo   *vcs.Repo
	remote string
	asked  bool
	heads  map[string]string
	err    error
}

// get returns the remote's branches, asking the remote on the first call
// only. A failure is kept too, so that a call never asks twice.
func (h *remoteHeads) get(ctx context.Context) (map[string]string, error) {
	if !h.asked {
		h.asked = true
		h.heads, h.err = h.repo.RemoteHeads(ctx, h.remote)
		if h.err != nil {
			h.err = fmt.Errorf("list the branches of remote %q: %w", h.remote, h.err)
		}
	}
	return h.heads, h.err
}

// branchesAt returns the remote's branches whose tip is commit, sorted.
func (h *remoteHeads) branchesAt(ctx context.Context, commit string) ([]string, error) {
	heads, err := h.get(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for branch, tip := range heads {
		if tip == commit {
			out = append(out, branch)
		}
	}
	slices.Sort(out)
	return out, nil
}

// tipIs reports whether branch exists on the remote with commit as its tip.
func (h *remoteHeads) tipIs(ctx context.Context, branch, commit string) (bool, error) {
	heads, err := h.get(ctx)
	if err != nil {
		return false, err
	}
	tip, ok := heads[branch]
	return ok && tip == commit, nil
}

// forget drops the kept answer, so that the next use asks the remote again.
// It is called after this call pushed, since the answer no longer holds.
func (h *remoteHeads) forget() {
	h.asked, h.heads, h.err = false, nil, nil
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
	return target{
		remote: remote, ciRepo: repo, key: repo.String(),
		heads: &remoteHeads{repo: s.o.Repo, remote: remote},
	}, nil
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

// errNotAWorktree means a worktree path holds something regreen did not
// put there.
var errNotAWorktree = errors.New("is not a worktree regreen created for this repository")

// checkWorktreePath refuses a symlink anywhere below the (resolved)
// worktree root on the way to path, existing parts only, and a root that
// no longer resolves to itself (it, or a directory above it, was replaced
// by a symlink after New). Without it, a symlink planted at the path could
// point git at the developer's own checkout or at any other directory. A
// root that no longer exists is created again (createWorktreeRoot) and must
// then resolve to itself like any other.
func (s *Service) checkWorktreePath(path string) error {
	rel, err := filepath.Rel(s.o.WorktreeRoot, path)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("%s is not below the worktree root", path)
	}
	resolved, err := filepath.EvalSymlinks(s.o.WorktreeRoot)
	if errors.Is(err, fs.ErrNotExist) {
		// The state directory (and the root with it) can be deleted while
		// the server runs; the state store creates its own directory again
		// (D74), and the root is created again the same way.
		if err := createWorktreeRoot(s.o.WorktreeRoot); err != nil {
			return err
		}
		resolved, err = filepath.EvalSymlinks(s.o.WorktreeRoot)
	}
	if err != nil {
		return fmt.Errorf("resolve the worktree root: %w", err)
	} else if resolved != s.o.WorktreeRoot {
		return fmt.Errorf("the worktree root %s now resolves to %s", s.o.WorktreeRoot, resolved)
	}
	cur := s.o.WorktreeRoot
	for part := range strings.SplitSeq(rel, string(filepath.Separator)) {
		cur = filepath.Join(cur, part)
		st, err := os.Lstat(cur)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("inspect %s: %w", cur, err)
		}
		if st.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("%s is a symbolic link", cur)
		}
	}
	return nil
}

// createWorktreeRoot creates root again (mode 0700) after it was deleted,
// unless it would be inside a git working tree: the same rule the state
// store applies to its directory, so that worktrees never end up inside a
// repository. The caller checks that the new root resolves to itself.
func createWorktreeRoot(root string) error {
	if top, found := enclosingWorkTree(root); found {
		return fmt.Errorf("the worktree root %s no longer exists and would be created again inside the git working tree %s", root, top)
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return fmt.Errorf("create the worktree root again: %w", err)
	}
	return nil
}

// enclosingWorkTree looks for a .git entry (a directory, or a file for
// worktrees and submodules) in the nearest existing ancestor of p, resolved,
// and every directory above it.
func enclosingWorkTree(p string) (string, bool) {
	dir := p
	for {
		if resolved, err := filepath.EvalSymlinks(dir); err == nil {
			dir = resolved
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	for {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return dir, true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false
		}
		dir = parent
	}
}

// checkExistingWorktree checks that path, which exists, is a linked
// worktree registered to the developer's repository, reached without
// symlinks. A foreign repository or a plain directory there is refused.
func (s *Service) checkExistingWorktree(ctx context.Context, path string) error {
	if err := s.checkWorktreePath(path); err != nil {
		return err
	}
	if !isWorktreeRoot(ctx, path) {
		return fmt.Errorf("%s %w", path, errNotAWorktree)
	}
	trees, err := s.o.Repo.Worktrees(ctx)
	if err != nil {
		return fmt.Errorf("list the worktrees: %w", err)
	}
	pathInfo, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("inspect %s: %w", path, err)
	}
	// The first entry is the main working tree, never a regreen worktree.
	for _, w := range trees[1:] {
		if w == path {
			return nil
		}
		if wi, err := os.Stat(w); err == nil && os.SameFile(wi, pathInfo) {
			return nil
		}
	}
	return fmt.Errorf("%s %w", path, errNotAWorktree)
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

// validWorkdir checks everything about a claim's workdir that does not
// depend on the commit: it is where regreen puts workdirs; a worktree is a
// registered worktree of this repository reached without symlinks; the main
// checkout is on a branch whose upstream is the claim's remote and branch,
// so that a fix made there belongs to that branch, and its index has no
// entry marked assume-unchanged or skip-worktree (see canFixInPlace), so
// that nothing regreen stages or discards there can touch such a file.
func (s *Service) validWorkdir(ctx context.Context, t target, c state.Claim) (string, error) {
	dir, err := s.claimWorkdir(t, c)
	if err != nil {
		return "", err
	}
	if c.Mode == modeWorktree {
		if err := s.checkExistingWorktree(ctx, dir); err != nil {
			return "", err
		}
		return dir, nil
	}
	if !isWorktreeRoot(ctx, dir) {
		return "", fmt.Errorf("%s is not a git working tree", dir)
	}
	if !s.checkoutTracks(ctx, c.Remote, c.Branch) {
		return "", fmt.Errorf("the checkout %s is no longer on a branch that tracks %s/%s", dir, c.Remote, c.Branch)
	}
	flagged, err := s.o.Repo.At(dir).IndexFlags(ctx)
	if err != nil {
		return "", fmt.Errorf("read the index flags of %s: %w", dir, err)
	}
	if flagged {
		return "", fmt.Errorf("the developer's checkout %s now has index entries marked assume-unchanged or skip-worktree "+
			"(developers mark local overrides this way), so regreen no longer works in it; do NOT change those marks or "+
			"those files. Your uncommitted edits stay there untouched: make them again in the workdir the next wait_for_ci "+
			"sets up", dir)
	}
	return dir, nil
}

// checkoutTracks reports whether the developer's checkout is on a branch
// whose upstream is remote/branch.
func (s *Service) checkoutTracks(ctx context.Context, remote, branch string) bool {
	cur, ok, err := s.o.Repo.CurrentBranch(ctx)
	if err != nil || !ok {
		return false
	}
	upRemote, upBranch, ok, err := s.o.Repo.Upstream(ctx, cur)
	return err == nil && ok && upRemote == remote && upBranch == branch
}

// usableWorkdir reports whether a claim's workdir can be used again for
// commit: it passes validWorkdir, commit is still the tip of the claim's
// branch, and the workdir's HEAD is commit or a fix of it.
func (s *Service) usableWorkdir(ctx context.Context, t target, c state.Claim, commit string) bool {
	if c.Workdir == "" || c.Remote != t.remote {
		return false
	}
	dir, err := s.validWorkdir(ctx, t, c)
	if err != nil {
		return false
	}
	// c.Remote is t.remote, checked above, so t.heads is its branches.
	if at, err := t.heads.tipIs(ctx, c.Branch, commit); err != nil || !at {
		return false
	}
	work := s.o.Repo.At(dir)
	head, err := work.Head(ctx)
	if err != nil {
		return false
	}
	ok, err := descendsThroughFixes(ctx, work, commit, head)
	return err == nil && ok
}

// fixContext is everything the fix tools know about one failure.
type fixContext struct {
	repoKey      string
	ciRepo       ci.Repo
	heads        *remoteHeads // the claim's remote's branches, for this call
	commit       string       // the failing commit being fixed
	claim        state.Claim
	work         *vcs.Repo // the claim's workdir
	chain        vcs.Chain // Chain(commit)
	cfg          *config.Repo
	stepLog      ci.StepLog
	failure      failure.Failure
	errorFiles   []string // the files the fix may edit (A7)
	attemptsUsed int
	// alreadyPushed is the commit that already holds the pushed fix for
	// this failure (a retry after a lost submit_fix reply); "" otherwise.
	alreadyPushed string
	head          string // the workdir HEAD when resolve ran
	// historyErr is set when the workdir HEAD is neither commit nor reached
	// from it through Regreen-Fix commits only (A8): an agent's own commit or
	// another checkout. GetFailure and ApplyAutofix return it; SubmitFix
	// rejects the submission and counts it.
	historyErr error
}

// usable returns the error a tool that edits or describes the failure
// gives when the context is not one to work on: the fix was already pushed,
// or the workdir history is not a chain of fixes.
func (fc *fixContext) usable() error {
	if fc.alreadyPushed != "" {
		return fmt.Errorf("the fix for this failure was already pushed as commit %s; call wait_for_ci with commit %s",
			fc.alreadyPushed, fc.alreadyPushed)
	}
	return fc.historyErr
}

// resolve turns a failure ID from the agent into the context of the failure
// it names. The provider rebuilds the step and its commit from its own
// records; that commit must be claimed with a workdir. A workdir HEAD that
// is neither the commit nor a fix of it (Notes for M3 #1, A8) is reported
// in historyErr rather than as an error, so that SubmitFix can count it.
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
	dir, err := s.validWorkdir(ctx, t, claim)
	if err != nil {
		return nil, fmt.Errorf("commit %s: %w; call wait_for_ci with commit %s again", commit, err, commit)
	}
	work := s.o.Repo.At(dir)
	head, err := work.Head(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the workdir HEAD: %w", err)
	}
	historyOK, err := descendsThroughFixes(ctx, work, commit, head)
	if err != nil {
		return nil, fmt.Errorf("check the workdir history: %w", err)
	}
	var historyErr error
	tipHead := head
	if !historyOK {
		historyErr = fmt.Errorf("the workdir %s is at %s, which is neither commit %s nor a regreen fix of it; call wait_for_ci again", dir, head, commit)
		// A HEAD that is not a fix of commit is never the pushed fix.
		tipHead = commit
	}
	alreadyPushed, err := s.checkTip(ctx, t.heads, work, claim, failureID, commit, tipHead)
	if err != nil {
		return nil, err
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
		repoKey:       t.key,
		ciRepo:        t.ciRepo,
		heads:         t.heads,
		commit:        commit,
		claim:         claim,
		work:          work,
		chain:         chain,
		cfg:           cfg,
		stepLog:       sl,
		failure:       f,
		errorFiles:    errorFiles,
		attemptsUsed:  chain.Attempts + rejections,
		alreadyPushed: alreadyPushed,
		head:          head,
		historyErr:    historyErr,
	}, nil
}

// checkTip makes sure a failure of commit is still the one to fix: commit
// must be the tip of the claim's branch on the remote, as the remote itself
// reports it in heads (never a local remote-tracking ref). An unpushed fix
// commit in the workdir leaves the tip at commit and passes. Once a fix has
// been pushed, failures of commit are stale: fixing them again would count
// attempts from commit and miss the pushed fix. The one exception is the
// failure the pushed fix was for, when the workdir HEAD is that pushed
// attempt: its commit is returned, so that a submit_fix retried after a lost
// reply can report it instead of fixing again.
func (s *Service) checkTip(ctx context.Context, heads *remoteHeads, work *vcs.Repo, claim state.Claim, failureID, commit, head string) (alreadyPushed string, _ error) {
	at, err := heads.tipIs(ctx, claim.Branch, commit)
	if err != nil {
		return "", err
	}
	if at {
		return "", nil
	}
	if head != commit {
		atHead, err := heads.tipIs(ctx, claim.Branch, head)
		if err != nil {
			return "", err
		}
		if atHead {
			log, err := work.Log(ctx, head, 1)
			if err != nil {
				return "", fmt.Errorf("read the workdir HEAD: %w", err)
			}
			if len(log) == 1 && log[0].Attempt && log[0].HasFix && log[0].Fix == failureID {
				return head, nil
			}
		}
	}
	return "", fmt.Errorf("this failure belongs to commit %s, which is no longer the tip of branch %s/%s; call wait_for_ci again",
		commit, claim.Remote, claim.Branch)
}
