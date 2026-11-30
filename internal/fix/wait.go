package fix

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Tawfiq-alqaidy/regreen-ci/internal/ci"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/state"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/vcs"
)

// maxEchoBytes bounds how much of a bad input an error message repeats.
const maxEchoBytes = 64

// FailedCheck is one failed step of a commit's CI. Workflow, Job and Step
// are copied from CI and are untrusted text.
type FailedCheck struct{ FailureID, Workflow, Job, Step string }

// WaitResult is the CI state of a commit and, for a failure, where to fix it.
type WaitResult struct {
	Status       string // ci.Status values
	Commit       string
	FailedChecks []FailedCheck
	Workdir      string // "" unless Status == failure and a fix can proceed
	Fixable      bool   // false when regreen refuses to fix (default branch, no branch found, …)
	Message      string
}

// WaitForCI polls the CI status of commit (HEAD when commit is "") for up to
// WaitBudget. success and failure return at once; pending and no_runs keep
// polling and the last one seen is returned when the budget ends. A provider
// error is logged and polling goes on; if no status at all was obtained, the
// last error is returned, so an error is never reported as green.
//
// On failure it sets up the directory the agent edits in (the main checkout
// or a worktree) and records it in the claim. On success it removes a clean
// worktree it made for the commit.
func (s *Service) WaitForCI(ctx context.Context, commit string) (WaitResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := s.callContext(ctx)
	defer cancel()

	if commit == "" {
		head, err := s.o.Repo.Head(ctx)
		if err != nil {
			return WaitResult{}, fmt.Errorf("read HEAD: %w", err)
		}
		commit = head
	} else if !ci.ValidCommit(commit) {
		return WaitResult{}, fmt.Errorf("commit %q is not a full lower-case hex commit hash", echo(commit))
	}
	t, err := s.target(ctx)
	if err != nil {
		return WaitResult{}, err
	}

	// Claim first, so a watcher started later knows the commit is handled.
	claim, _, err := s.o.State.Lookup(t.key, commit)
	if err != nil {
		return WaitResult{}, fmt.Errorf("read the claim: %w", err)
	}
	claim.Remote = t.remote
	if err := s.o.State.Claim(t.key, commit, claim); err != nil {
		return WaitResult{}, fmt.Errorf("record the claim: %w", err)
	}

	prov, err := s.provider(ctx)
	if err != nil {
		return WaitResult{}, err
	}
	st, err := s.poll(ctx, prov, t, commit)
	if err != nil {
		return WaitResult{}, err
	}

	res := WaitResult{Status: string(st.Status), Commit: commit}
	switch st.Status {
	case ci.StatusSuccess:
		s.cleanUpWorktree(ctx, t, claim, commit)
		res.Message = "CI passed on " + commit + ". Nothing to fix."
	case ci.StatusFailure:
		s.statuses[t.key+"\x00"+commit] = st
		for _, f := range st.Failed {
			s.failureCommits[t.key+"\x00"+f.ID] = commit
			res.FailedChecks = append(res.FailedChecks, FailedCheck{
				FailureID: f.ID, Workflow: f.Workflow, Job: f.Job, Step: f.Step,
			})
			s.log.InfoContext(ctx, "failed check",
				slog.String("commit", commit),
				slog.String("failure_id", strconv.Quote(f.ID)),
				slog.String("workflow", strconv.Quote(f.Workflow)),
				slog.String("job", strconv.Quote(f.Job)),
				slog.String("step", strconv.Quote(f.Step)),
				slog.String("url", strconv.Quote(f.URL)))
		}
		claim, refusal, err := s.setUpWorkdir(ctx, t, claim, commit)
		if err != nil {
			return WaitResult{}, err
		}
		if err := s.o.State.Claim(t.key, commit, claim); err != nil {
			return WaitResult{}, fmt.Errorf("record the claim: %w", err)
		}
		if refusal != "" {
			res.Message = "CI failed on " + commit + ". " + refusal +
				" Do not edit or push anything for this commit; report the failure to the developer."
			break
		}
		res.Fixable = true
		res.Workdir = claim.Workdir
		res.Message = "CI failed on " + commit + ". Call get_failure with each failure_id in failed_checks, " +
			"then make every edit inside the workdir " + claim.Workdir + " (nowhere else)."
	default: // pending, no_runs
		res.Message = "CI has not finished on " + commit + " (status " + string(st.Status) +
			"). Call wait_for_ci again with the same commit."
	}
	return res, nil
}

// poll asks the provider for the status of commit until it is final or the
// budget ends. Each call gets a context whose deadline is the end of the
// budget.
func (s *Service) poll(ctx context.Context, prov ci.Provider, t target, commit string) (ci.CommitStatus, error) {
	bctx, cancel := context.WithTimeout(ctx, s.o.WaitBudget)
	defer cancel()
	var (
		last    ci.CommitStatus
		haveAny bool
		lastErr error
	)
	for {
		st, err := prov.CommitStatus(bctx, t.ciRepo, commit)
		switch {
		case ctx.Err() != nil:
			return ci.CommitStatus{}, ctx.Err()
		case err != nil:
			lastErr = err
			s.log.WarnContext(ctx, "CI status lookup failed; still waiting",
				slog.String("commit", commit), slog.String("error", strconv.Quote(err.Error())))
		case st.Commit != commit:
			return ci.CommitStatus{}, fmt.Errorf("the provider answered for commit %q, not %s", echo(st.Commit), commit)
		case !knownStatus(st.Status):
			return ci.CommitStatus{}, fmt.Errorf("the provider returned an unknown status %q", echo(string(st.Status)))
		case st.Status == ci.StatusFailure && len(st.Failed) == 0:
			return ci.CommitStatus{}, errors.New("the provider reported a failure without failed steps")
		case st.Status == ci.StatusSuccess || st.Status == ci.StatusFailure:
			return st, nil
		default:
			last, haveAny = st, true
			s.progress(ctx, "CI on "+short(commit)+" is "+string(st.Status)+"; waiting")
		}

		timer := time.NewTimer(s.o.PollInterval)
		select {
		case <-bctx.Done():
			timer.Stop()
			if ctx.Err() != nil {
				return ci.CommitStatus{}, ctx.Err()
			}
			if haveAny {
				return last, nil
			}
			if lastErr == nil {
				lastErr = bctx.Err()
			}
			return ci.CommitStatus{}, fmt.Errorf("no CI status for %s within %v: %w", commit, s.o.WaitBudget, lastErr)
		case <-timer.C:
		}
	}
}

func knownStatus(s ci.Status) bool {
	switch s {
	case ci.StatusSuccess, ci.StatusFailure, ci.StatusPending, ci.StatusNoRuns:
		return true
	}
	return false
}

// setUpWorkdir decides where the agent fixes commit and records it in the
// returned claim. refusal is non-empty (and the claim has no workdir) when
// regreen will not fix the commit; it says why.
func (s *Service) setUpWorkdir(ctx context.Context, t target, claim state.Claim, commit string) (_ state.Claim, refusal string, _ error) {
	none := claim
	none.Branch, none.Workdir, none.Mode = "", "", ""

	// A workdir set up earlier is kept while it still holds commit or a fix
	// of it, so the agent's work in progress survives a repeated call.
	reusable := s.usableWorkdir(ctx, t, claim, commit)

	branch := claim.Branch
	if !reusable {
		var err error
		branch, refusal, err = s.targetBranch(ctx, t, commit)
		if err != nil || refusal != "" {
			return none, refusal, err
		}
	}
	base, _, err := s.o.Repo.RemoteDefault(ctx, t.remote)
	if err != nil {
		return none, "", fmt.Errorf("find the default branch of %q: %w", t.remote, err)
	}
	if branch == base {
		return none, fmt.Sprintf("The commit is on the default branch %q; regreen does not push to the default branch.", branch), nil
	}
	if reusable {
		return claim, "", nil
	}

	claim.Branch = branch
	if s.canFixInPlace(ctx, t.remote, branch, commit) {
		claim.Mode, claim.Workdir = modeInPlace, s.o.Repo.Dir()
		return claim, "", nil
	}
	path := s.worktreePath(t.key, branch)
	refusal, err = s.prepareWorktree(ctx, t, branch, path, commit)
	if err != nil || refusal != "" {
		return none, refusal, err
	}
	claim.Mode, claim.Workdir = modeWorktree, path
	return claim, "", nil
}

// targetBranch finds the remote branch a fix of commit is pushed to: the
// current branch's upstream if it points at commit, else the only branch of
// the remote that does. The branches and their tips come from the remote
// itself (t.heads), not from local remote-tracking refs, which the agent
// can rewrite to redirect the fix; only which upstream the developer's
// branch has is read locally, since that is about the checkout.
func (s *Service) targetBranch(ctx context.Context, t target, commit string) (branch, refusal string, _ error) {
	branches, err := t.heads.branchesAt(ctx, commit)
	if err != nil {
		return "", "", fmt.Errorf("list the branches at %s: %w", commit, err)
	}
	if cur, ok, err := s.o.Repo.CurrentBranch(ctx); err == nil && ok {
		if remote, up, ok, err := s.o.Repo.Upstream(ctx, cur); err == nil && ok && remote == t.remote {
			for _, b := range branches {
				if b == up {
					return b, "", nil
				}
			}
		}
	}
	switch len(branches) {
	case 1:
		return branches[0], "", nil
	case 0:
		return "", "The commit is not the tip of a pushed branch of " + strconv.Quote(t.remote) + ", so there is nowhere to push a fix.", nil
	default:
		quoted := make([]string, len(branches))
		for i, b := range branches {
			quoted[i] = strconv.Quote(b)
		}
		return "", "Several branches point at this commit (" + strings.Join(quoted, ", ") + "), so regreen cannot tell which one to fix.", nil
	}
}

// canFixInPlace reports whether the developer's own checkout can be the
// workdir: it is at commit, on a branch that tracks remote/branch, and has
// no changes of its own. An index entry marked assume-unchanged or
// skip-worktree counts as a change: git status calls such a file clean
// whatever it holds (typically a local override the developer keeps out of
// commits), and regreen can neither stage nor discard around it.
func (s *Service) canFixInPlace(ctx context.Context, remote, branch, commit string) bool {
	head, err := s.o.Repo.Head(ctx)
	if err != nil || head != commit {
		return false
	}
	if !s.checkoutTracks(ctx, remote, branch) {
		return false
	}
	clean, err := s.o.Repo.IsClean(ctx)
	if err != nil || !clean {
		return false
	}
	flagged, err := s.o.Repo.IndexFlags(ctx)
	return err == nil && !flagged
}

// prepareWorktree makes the worktree at path hold commit: it creates it, or
// moves an existing clean one to commit. An existing one with changes on
// another commit is left alone and refused, since those changes may be work
// in progress. Anything at the path that regreen did not create (a symlink,
// another repository, a plain directory) is refused and left alone.
func (s *Service) prepareWorktree(ctx context.Context, t target, branch, path, commit string) (refusal string, _ error) {
	if err := s.checkWorktreePath(path); err != nil {
		return unsafeWorktreePath(err), nil
	}
	if err := s.o.Repo.EnsureCommit(ctx, t.remote, branch, commit); err != nil {
		return "", fmt.Errorf("fetch %s: %w", commit, err)
	}
	_, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		// A worktree directory deleted by hand is still registered and
		// would make git refuse the path.
		wctx, done, err := writeContext(ctx, gitWriteTimeout)
		if err != nil {
			return "", err
		}
		err = s.o.Repo.PruneWorktrees(wctx)
		done()
		if err != nil {
			return "", fmt.Errorf("prune stale worktrees: %w", err)
		}
		// Checked again right before git creates the path: the fetch above
		// can take long enough for a symlink to be planted meanwhile.
		if err := s.checkWorktreePath(path); err != nil {
			return unsafeWorktreePath(err), nil
		}
		// AddWorktree also makes the new tree a full checkout, or removes
		// it again; all of it runs to the end.
		wctx, done, err = writeContext(ctx, gitWriteTimeout)
		if err != nil {
			return "", err
		}
		_, err = s.o.Repo.AddWorktree(wctx, path, commit)
		done()
		if err != nil {
			return "", fmt.Errorf("create a worktree at %s: %w", path, err)
		}
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("inspect %s: %w", path, err)
	}
	if err := s.checkExistingWorktree(ctx, path); err != nil {
		if errors.Is(err, errNotAWorktree) {
			return "The directory " + path + " is not a worktree regreen created for this repository, so regreen will not use it. " +
				"Do not remove or change it yourself; report this to the developer.", nil
		}
		return "", err
	}
	work := s.o.Repo.At(path)
	head, err := work.Head(ctx)
	if err != nil {
		return "", fmt.Errorf("read the HEAD of %s: %w", path, err)
	}
	clean, err := work.IsClean(ctx)
	if err != nil {
		return "", fmt.Errorf("check %s for changes: %w", path, err)
	}
	switch {
	case head == commit:
	case !clean:
		return "The worktree " + path + " has uncommitted changes on another commit; " +
			"commit, move or discard them, then call wait_for_ci again.", nil
	default:
		wctx, done, err := writeContext(ctx, gitWriteTimeout)
		if err != nil {
			return "", err
		}
		err = work.CheckoutDetached(wctx, commit)
		done()
		if err != nil {
			return "", fmt.Errorf("check out %s in %s: %w", commit, path, err)
		}
	}
	// A worktree found again may have been turned sparse since regreen made
	// it (the agent can write its configuration); its skip-worktree entries
	// would make every later tool fail. It is regreen's own tree, so it is
	// made a full checkout again.
	wctx, done, err := writeContext(ctx, gitWriteTimeout)
	if err != nil {
		return "", err
	}
	err = work.MakeFullCheckout(wctx)
	done()
	if err != nil {
		if errors.Is(err, vcs.ErrIndexFlags) {
			// Only the agent or a command can have set marks in regreen's
			// own worktree (indexFlagsError), so clearing them is safe.
			return "", fmt.Errorf("the worktree %s has index entries marked assume-unchanged or skip-worktree; clear the marks "+
				"(git update-index --no-assume-unchanged <path>, git update-index --no-skip-worktree <path>) or report this "+
				"to the developer, then call wait_for_ci again: %w", path, err)
		}
		return "", fmt.Errorf("make the worktree %s a full checkout: %w", path, err)
	}
	return "", nil
}

// unsafeWorktreePath is the refusal for a worktree path regreen will not
// use. Whatever is wrong there is for the developer to look at: the agent
// is never told to remove anything.
func unsafeWorktreePath(err error) string {
	return "The worktree path is unsafe (" + err.Error() + "), so regreen will not use it. " +
		"Do not remove or change anything there yourself; report this to the developer."
}

// cleanUpWorktree removes the worktree regreen made for commit once CI
// passed on it, if nothing is left in it. Failures are only logged: CI is
// green either way.
func (s *Service) cleanUpWorktree(ctx context.Context, t target, claim state.Claim, commit string) {
	if claim.Mode != modeWorktree || claim.Workdir == "" {
		return
	}
	dir, err := s.validWorkdir(ctx, t, claim)
	if err != nil {
		return
	}
	work := s.o.Repo.At(dir)
	head, err := work.Head(ctx)
	if err != nil || head != commit {
		return
	}
	if clean, err := work.IsClean(ctx); err != nil || !clean {
		return
	}
	// git status calls a flagged file clean whatever it holds, so removing
	// the worktree could delete content that is in no commit.
	if flagged, err := work.IndexFlags(ctx); err != nil || flagged {
		s.log.WarnContext(ctx, "keeping the worktree: its index has entries marked assume-unchanged or skip-worktree",
			slog.String("path", dir))
		return
	}
	wctx, done, err := writeContext(ctx, gitWriteTimeout)
	if err != nil {
		return
	}
	err = s.o.Repo.RemoveWorktree(wctx, dir)
	done()
	if err != nil {
		s.log.WarnContext(ctx, "could not remove the worktree",
			slog.String("path", dir), slog.String("error", strconv.Quote(err.Error())))
	}
}

// echo cuts untrusted input to maxEchoBytes for an error message.
func echo(s string) string {
	if len(s) <= maxEchoBytes {
		return s
	}
	return s[:maxEchoBytes] + "…"
}

// short abbreviates a commit hash for progress messages.
func short(commit string) string {
	if len(commit) > 12 {
		return commit[:12]
	}
	return commit
}
