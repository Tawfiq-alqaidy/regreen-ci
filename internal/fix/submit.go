package fix

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"

	"github.com/Tawfiq-alqaidy/regreen-ci/internal/policy"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/vcs"
)

// Rules SubmitFix reports besides the policy's own (policy.Rule*).
const (
	RuleCheckFailed        = "check_failed"
	RuleCheckModifiedFiles = "check_modified_files"
	RuleUnexpectedCommits  = "unexpected_commits"
)

// The values of SubmitResult.Status.
const (
	submitPushed   = "pushed"
	submitRejected = "rejected"
	submitGaveUp   = "gave_up"
)

// Reason is one reason a submission was rejected. Message can hold a check's
// output, delimited with Delimit.
type Reason struct {
	Rule, File string
	Line       int
	Message    string
}

// SubmitResult is the outcome of SubmitFix.
type SubmitResult struct {
	Status            string // "pushed" | "rejected" | "gave_up"
	Commit            string // the pushed commit
	Reasons           []Reason
	AttemptsRemaining int
	Message           string
}

// SubmitFix validates the fix in the workdir and, when it passes, commits
// it as the next attempt and pushes it to the claim's branch. It is the only
// way a fix reaches the remote. The fix is judged as one diff from the
// failing commit to the workdir (autofix commits included) against the
// policy of the base branch, then every configured check runs; anything
// wrong is a rejection, which counts as an attempt. A call repeated after a
// lost reply returns the pushed commit, and one repeated after a failed push
// pushes the commit made before without making another. Every commit between
// the failing commit and the workdir HEAD is pushed too, so each must have
// exactly one parent and a Regreen-Fix trailer, and each one's cumulative
// diff must pass the policy as well. The same work submitted again after a
// rejection gets the same rejection and is not counted twice.
//
// The checks run in the agent-writable workdir. They show that the judged
// tree passes only if nothing swapped files while they ran; the tree is
// compared before and after them for that reason. What is committed and
// pushed is always exactly the tree the policy judged.
func (s *Service) SubmitFix(ctx context.Context, failureID, summary string) (SubmitResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := s.callContext(ctx)
	defer cancel()

	if sanitizeSummary(summary) == "" {
		return SubmitResult{}, errors.New("summary is empty: describe the fix in a sentence or two")
	}
	if err := checkTrailerValue(failureID); err != nil {
		return SubmitResult{}, err
	}
	fc, err := s.resolve(ctx, failureID)
	if err != nil {
		return SubmitResult{}, err
	}
	if !fc.failure.Fixable {
		return SubmitResult{}, errors.New("no check configured in regreen.yml matched this failed step, so regreen will not fix or push anything for it; report it to the developer")
	}
	if fc.alreadyPushed != "" {
		return s.pushedResult(fc, fc.alreadyPushed), nil
	}
	// An agent with no attempts left gets gave_up before anything is
	// staged, judged or counted.
	if maxAttempts := fc.cfg.Policy.MaxAttempts; fc.attemptsUsed >= maxAttempts {
		s.log.InfoContext(ctx, "fix attempts used up", slog.String("commit", fc.commit), slog.Int("attempts_used", fc.attemptsUsed))
		return SubmitResult{
			Status: submitGaveUp,
			Message: fmt.Sprintf("All %d fix attempts for this failure are used up. Stop: do not edit, commit or push anything more for it, "+
				"and report the failure to the developer.", maxAttempts),
		}, nil
	}
	if hash, ok, err := s.unpushedAttempt(ctx, fc, failureID); err != nil {
		return SubmitResult{}, err
	} else if ok {
		// The checks already passed on this commit's tree in this process,
		// but the policy is applied again: nothing is pushed on trust.
		return s.verifyAndPush(ctx, fc, hash)
	}

	work := fc.work
	tree, err := s.stagedTree(ctx, fc)
	if err != nil {
		return SubmitResult{}, err
	}
	sub := submission{root: fc.chain.Root, tree: tree, head: fc.head}
	// The same work submitted again (a reply lost after a rejection) gets
	// the same answer and is not counted twice. This also replays a
	// rejection caused by a flaky or timed-out check: to have the checks run
	// again, the agent must change the tree.
	if last, ok := s.lastRejected[fc.repoKey+"\x00"+fc.commit]; ok && last.submission == sub {
		s.log.InfoContext(ctx, "repeated submission; returning the earlier rejection", slog.String("commit", fc.commit))
		return last.result, nil
	}

	commits, linear, err := s.fixCommits(ctx, fc)
	if err != nil {
		return SubmitResult{}, err
	}
	if !linear {
		return s.reject(ctx, fc, sub, []Reason{unexpectedCommits(fc)}), nil
	}

	// Every commit above the failing commit is pushed too, so each is
	// judged, not only the final tree.
	reasons, err := s.judgeCommits(ctx, fc, commits, fc.attemptsUsed, tree)
	if err != nil {
		return SubmitResult{}, err
	}
	final, err := s.judge(ctx, fc, tree, fc.attemptsUsed)
	if err != nil {
		return SubmitResult{}, err
	}
	if reasons = append(reasons, final...); len(reasons) > 0 {
		return s.reject(ctx, fc, sub, reasons), nil
	}

	reasons, err = s.runChecks(ctx, fc)
	if err != nil {
		return SubmitResult{}, err
	}
	// The checks ran on the files the policy judged; anything they changed
	// was not judged.
	after, err := s.stagedTree(ctx, fc)
	if err != nil {
		return SubmitResult{}, err
	}
	head, err := work.Head(ctx)
	if err != nil {
		return SubmitResult{}, fmt.Errorf("read the workdir HEAD: %w", err)
	}
	if after != tree || head != fc.head {
		reasons = append(reasons, Reason{
			Rule:    RuleCheckModifiedFiles,
			Message: "the checks changed files (or HEAD) in the workdir after the policy judged them; make the fix so that every check leaves the files as they are",
		})
	}
	if len(reasons) > 0 {
		return s.reject(ctx, fc, sub, reasons), nil
	}

	headTree, err := work.TreeOf(ctx, head)
	if err != nil {
		return SubmitResult{}, fmt.Errorf("read the tree of the workdir HEAD: %w", err)
	}
	// Numbered from the workdir HEAD, so an attempt commit that was made
	// but never pushed is not given the same number again.
	headChain, err := work.Chain(ctx, head)
	if err != nil {
		return SubmitResult{}, fmt.Errorf("walk the fix chain: %w", err)
	}
	attempt := headChain.Attempts + 1
	wctx, done, err := writeContext(ctx, gitWriteTimeout)
	if err != nil {
		return SubmitResult{}, fmt.Errorf("nothing was committed or pushed and no attempt was counted: %w", err)
	}
	hash, err := work.Commit(wctx, tree, vcs.CommitOptions{
		Message: BuildMessage(summary, failureID, attempt),
		// The autofix commits may already hold the whole fix.
		AllowEmpty: tree == headTree,
	})
	done()
	if err != nil {
		now, headErr := work.Head(context.WithoutCancel(ctx))
		return SubmitResult{}, commitFailure(err, head, now, headErr)
	}
	if err := s.checkParent(ctx, work, hash, head); err != nil {
		return SubmitResult{}, err
	}
	s.submitted[fc.repoKey+"\x00"+hash] = true
	delete(s.lastRejected, fc.repoKey+"\x00"+fc.commit)
	s.log.InfoContext(ctx, "fix committed", slog.String("commit", hash), slog.Int("attempt", attempt))
	return s.verifyAndPush(ctx, fc, hash)
}

// verifyAndPush judges, with this call's own reading of git, the exact
// commit about to be pushed and everything between it and the failing
// commit, then pushes it. A judgement that fails is a counted rejection:
// the attempt stays committed in the workdir, unpushed, and has to be
// removed before anything else is submitted.
func (s *Service) verifyAndPush(ctx context.Context, fc *fixContext, hash string) (SubmitResult, error) {
	tree, err := fc.work.TreeOf(ctx, hash)
	if err != nil {
		return SubmitResult{}, fmt.Errorf("read the tree of %s: %w", hash, err)
	}
	sub := submission{root: fc.chain.Root, tree: tree, head: hash}
	if last, ok := s.lastRejected[fc.repoKey+"\x00"+fc.commit]; ok && last.submission == sub {
		return last.result, nil
	}
	reasons, err := s.judgePush(ctx, fc, hash, tree)
	if err != nil {
		return SubmitResult{}, err
	}
	if len(reasons) > 0 {
		res := s.reject(ctx, fc, sub, reasons)
		res.Message = fmt.Sprintf("The committed attempt %s cannot be pushed: judged again right before the push, it breaks the rules "+
			"(see reasons). It stays in the workdir, unpushed. Stop: do not submit again; ask the developer to remove it "+
			"(git reset --soft %s keeps the edits).", hash, fc.commit)
		s.lastRejected[fc.repoKey+"\x00"+fc.commit] = rejectedSubmission{submission: sub, result: res}
		return res, nil
	}
	return s.push(ctx, fc, hash)
}

// judgePush walks from hash to the failing commit (one parent and a
// Regreen-Fix trailer on every commit, ending on the failing commit) and
// applies the policy to each commit's cumulative diff and to hash's tree.
func (s *Service) judgePush(ctx context.Context, fc *fixContext, hash, tree string) ([]Reason, error) {
	log, err := fc.work.Log(ctx, hash, maxChainWalk+1)
	if err != nil {
		return nil, fmt.Errorf("read the history of %s: %w", hash, err)
	}
	var below []vcs.Commit // the commits under hash, down to the failing commit
	linear := false
	for i, c := range log {
		if c.Hash == fc.commit {
			linear = true
			break
		}
		if len(c.Parents) != 1 || !c.HasFix {
			break
		}
		if i > 0 {
			below = append(below, c)
		}
	}
	if !linear || hash == fc.commit {
		return []Reason{{
			Rule: RuleUnexpectedCommits,
			Message: fmt.Sprintf("commit %s is not a line of regreen fix commits (each with one parent) on top of commit %s",
				hash, fc.commit),
		}}, nil
	}
	reasons, err := s.judgeCommits(ctx, fc, below, fc.attemptsUsed, tree)
	if err != nil {
		return nil, err
	}
	final, err := s.judge(ctx, fc, hash, fc.attemptsUsed)
	if err != nil {
		return nil, err
	}
	return append(reasons, final...), nil
}

// submission identifies what a SubmitFix call judged.
type submission struct{ root, tree, head string }

// rejectedSubmission is the last rejection for a failing commit.
type rejectedSubmission struct {
	submission
	result SubmitResult
}

// unexpectedCommits is the reason for a workdir history SubmitFix does not
// accept.
func unexpectedCommits(fc *fixContext) Reason {
	return Reason{
		Rule: RuleUnexpectedCommits,
		Message: fmt.Sprintf("the workdir HEAD %s is not commit %s or a line of regreen fix commits (each with one parent) on top of it; "+
			"do not commit yourself: move HEAD back with git reset --soft %s, keeping your edits, then call submit_fix again",
			fc.head, fc.commit, fc.commit),
	}
}

// fixCommits returns the commits between the failing commit and the
// workdir HEAD, newest first. linear is false unless they form a single
// line of commits that each have exactly one parent and a Regreen-Fix
// trailer, ending on the failing commit. When that holds, the first-parent
// walk is the whole of commit..HEAD: no merge brings in other history.
func (s *Service) fixCommits(ctx context.Context, fc *fixContext) (commits []vcs.Commit, linear bool, _ error) {
	if fc.historyErr != nil {
		return nil, false, nil
	}
	if fc.head == fc.commit {
		return nil, true, nil
	}
	log, err := fc.work.Log(ctx, fc.head, maxChainWalk+1)
	if err != nil {
		return nil, false, fmt.Errorf("read the workdir history: %w", err)
	}
	for _, c := range log {
		if c.Hash == fc.commit {
			return commits, true, nil
		}
		if len(c.Parents) != 1 || !c.HasFix {
			return nil, false, nil
		}
		commits = append(commits, c)
	}
	return nil, false, nil
}

// commitFailure is the error for a commit that failed after every check
// passed. It claims that nothing was committed only when HEAD is still
// where it was: vcs.Commit undoes a commit that fails verification, but the
// undo itself can fail, and then the workdir holds a commit nobody
// verified.
func commitFailure(err error, before, now string, headErr error) error {
	switch {
	case headErr != nil:
		return fmt.Errorf("the fix passed every check, but committing it failed, and the workdir HEAD cannot be read (%v), "+
			"so it may hold a commit regreen did not verify; nothing was pushed and no attempt was counted. "+
			"Make sure HEAD is %s (git reset --soft %s), then call submit_fix again: %w", headErr, before, before, err)
	case now != before:
		return fmt.Errorf("the fix passed every check, but committing it failed and could not be undone: the workdir HEAD is now %s, "+
			"a commit regreen did not verify; nothing was pushed and no attempt was counted. "+
			"Move HEAD back with git reset --soft %s, then call submit_fix again: %w", now, before, err)
	}
	return fmt.Errorf("the fix passed every check, but committing it failed, so nothing was committed or pushed "+
		"and no attempt was counted (if the workdir changed while submit_fix ran, leave it alone during the call); "+
		"call submit_fix again: %w", err)
}

// judgeCommits applies the policy to each commit's cumulative diff from the
// failing commit, since the push sends every one of them. A commit that
// brings the tree back to the failing commit's is not a violation by itself.
// Each reason names the commit it is about. A commit whose tree is
// finalTree is skipped: the final tree is judged on its own, and its reasons
// would only be repeated.
func (s *Service) judgeCommits(ctx context.Context, fc *fixContext, commits []vcs.Commit, attemptsUsed int, finalTree string) ([]Reason, error) {
	var out []Reason
	for _, c := range commits {
		if finalTree != "" {
			tree, err := fc.work.TreeOf(ctx, c.Hash)
			if err != nil {
				return nil, fmt.Errorf("read the tree of %s: %w", c.Hash, err)
			}
			if tree == finalTree {
				continue
			}
		}
		reasons, err := s.judge(ctx, fc, c.Hash, attemptsUsed)
		if err != nil {
			return nil, err
		}
		for _, r := range reasons {
			if r.Rule == policy.RuleEmptyDiff {
				continue
			}
			r.Message = "commit " + short(c.Hash) + ": " + r.Message
			out = append(out, r)
		}
	}
	return out, nil
}

// unpushedAttempt reports whether the workdir holds, with nothing else, the
// attempt commit for failureID that this process made and could not push
// (a retry after a failed push). Such a commit skips the checks, which
// already passed on its tree, but not the policy: verifyAndPush judges it
// again. An attempt commit regreen did not make in this process is judged
// like any other work, checks included: the agent can write one.
func (s *Service) unpushedAttempt(ctx context.Context, fc *fixContext, failureID string) (string, bool, error) {
	if fc.historyErr != nil || fc.head == fc.commit || !s.submitted[fc.repoKey+"\x00"+fc.head] {
		return "", false, nil
	}
	log, err := fc.work.Log(ctx, fc.head, 1)
	if err != nil {
		return "", false, fmt.Errorf("read the workdir HEAD: %w", err)
	}
	if len(log) != 1 || !log[0].Attempt || !log[0].HasFix || log[0].Fix != failureID {
		return "", false, nil
	}
	clean, err := fc.work.IsClean(ctx)
	if err != nil {
		return "", false, fmt.Errorf("check the workdir for changes: %w", err)
	}
	return fc.head, clean, nil
}

// stagedTree stages everything in the workdir and returns the tree of the
// index.
func (s *Service) stagedTree(ctx context.Context, fc *fixContext) (string, error) {
	work := fc.work
	// The second staging runs after the checks: a call cancelled while they
	// ran stops here.
	wctx, done, err := writeContext(ctx, gitWriteTimeout)
	if err != nil {
		return "", err
	}
	defer done()
	if err := work.StageAll(wctx); err != nil {
		if errors.Is(err, vcs.ErrIndexFlags) {
			return "", indexFlagsError(fc, err)
		}
		return "", fmt.Errorf("stage the workdir: %w", err)
	}
	// git write-tree takes .git/index.lock to store the cache tree, so it
	// is a write like the staging before it.
	tree, err := work.WriteTree(wctx)
	if err != nil {
		return "", fmt.Errorf("write the tree: %w", err)
	}
	return tree, nil
}

// runChecks runs every configured check in the workdir, in order, all of
// them even after one fails, and returns a reason for each that failed or
// timed out.
func (s *Service) runChecks(ctx context.Context, fc *fixContext) ([]Reason, error) {
	var reasons []Reason
	checks := fc.cfg.Checks
	for i, c := range checks {
		s.progress(ctx, fmt.Sprintf("running check %s (%d of %d)", strconv.Quote(c.Name), i+1, len(checks)))
		r, err := s.runCommand(ctx, fc.work.Dir(), c.Run)
		if err != nil {
			return nil, fmt.Errorf("run check %q: %w", c.Name, err)
		}
		if r.ExitCode == 0 && !r.TimedOut {
			continue
		}
		s.log.InfoContext(ctx, "check failed",
			slog.String("check", strconv.Quote(c.Name)),
			slog.Int("exit_code", r.ExitCode),
			slog.Bool("timed_out", r.TimedOut),
			slog.String("output", strconv.Quote(r.Output)))
		head := "check " + c.Name + " failed:\n"
		if r.TimedOut {
			head = fmt.Sprintf("check %s failed: it timed out after %v:\n", c.Name, s.o.CommandTimeout)
		}
		reasons = append(reasons, Reason{Rule: RuleCheckFailed, Message: head + Delimit("CHECK_OUTPUT", r.Output)})
	}
	return reasons, nil
}

// checkParent makes sure the new commit sits directly on the HEAD the
// checks ran on, since the workdir is shared with the agent.
func (s *Service) checkParent(ctx context.Context, work *vcs.Repo, hash, parent string) error {
	log, err := work.Log(ctx, hash, 1)
	if err != nil {
		return fmt.Errorf("read the new commit: %w", err)
	}
	if len(log) != 1 || len(log[0].Parents) != 1 || log[0].Parents[0] != parent {
		return fmt.Errorf("the new commit %s is not directly on top of %s because HEAD moved while submit_fix ran; nothing was pushed "+
			"and no attempt was counted. Leave the workdir alone during the call, check its history, and call submit_fix again", hash, parent)
	}
	return nil
}

// push sends hash to the claim's branch. A failure is an error, not a
// rejection: the commit stays in the workdir and a repeated submit_fix
// pushes it again.
func (s *Service) push(ctx context.Context, fc *fixContext, hash string) (SubmitResult, error) {
	wctx, done, err := writeContext(ctx, pushTimeout)
	if err != nil {
		return SubmitResult{}, fmt.Errorf("%s was not pushed: %w; the fix stays committed in the workdir: call submit_fix again with the same failure_id to push it",
			hash, err)
	}
	s.progress(ctx, "pushing "+short(hash)+" to "+fc.claim.Remote+"/"+fc.claim.Branch)
	err = fc.work.Push(wctx, fc.claim.Remote, hash, fc.claim.Branch)
	done()
	if err != nil {
		return SubmitResult{}, fmt.Errorf("push %s to %s/%s: %w; the fix stays committed in the workdir: call submit_fix again with the same failure_id to retry the push",
			hash, fc.claim.Remote, fc.claim.Branch, err)
	}
	// The remote's branches read earlier in this call no longer hold for
	// this branch; nothing after the push may go by them.
	fc.heads.forget()
	s.log.InfoContext(ctx, "fix pushed", slog.String("commit", hash),
		slog.String("remote", strconv.Quote(fc.claim.Remote)), slog.String("branch", strconv.Quote(fc.claim.Branch)))
	return s.pushedResult(fc, hash), nil
}

// pushedResult is the result for a fix pushed as hash.
func (s *Service) pushedResult(fc *fixContext, hash string) SubmitResult {
	return SubmitResult{
		Status:            submitPushed,
		Commit:            hash,
		AttemptsRemaining: max(0, fc.cfg.Policy.MaxAttempts-fc.attemptsUsed-1),
		Message: fmt.Sprintf("The fix was pushed as commit %s to %s/%s. Next: call wait_for_ci with commit %s.",
			hash, fc.claim.Remote, fc.claim.Branch, hash),
	}
}

// reject counts a rejected submission and builds its result. The index is
// left staged and the edits stay in the workdir, so the agent can revise
// them.
func (s *Service) reject(ctx context.Context, fc *fixContext, sub submission, reasons []Reason) SubmitResult {
	if _, err := s.o.State.AddRejection(fc.repoKey, fc.chain.Root); err != nil {
		// The count is a soft limit the agent could reset anyway; the
		// rejection itself still stands.
		s.log.WarnContext(ctx, "could not record the rejection", slog.String("error", strconv.Quote(err.Error())))
	}
	remaining := max(0, fc.cfg.Policy.MaxAttempts-fc.attemptsUsed-1)
	rules := make([]string, len(reasons))
	for i, r := range reasons {
		rules[i] = r.Rule
	}
	s.log.InfoContext(ctx, "fix rejected", slog.String("commit", fc.commit),
		slog.String("rules", strings.Join(rules, ",")), slog.Int("attempts_remaining", remaining))
	res := SubmitResult{Status: submitRejected, Reasons: reasons, AttemptsRemaining: remaining}
	if remaining == 0 {
		res.Message = "The fix was rejected (see reasons) and no attempts remain. Stop: do not edit, commit or push anything more " +
			"for this failure, and report it to the developer."
	} else {
		res.Message = fmt.Sprintf("The fix was rejected (see reasons); nothing was committed or pushed. Next: revise your edits inside the "+
			"workdir %s, then call submit_fix again. %d attempt(s) remain.", fc.claim.Workdir, remaining)
	}
	s.lastRejected[fc.repoKey+"\x00"+fc.commit] = rejectedSubmission{submission: sub, result: res}
	return res
}

// indexFlagsError is the tool error for a workdir whose index has entries
// marked assume-unchanged or skip-worktree. The workdir was free of them
// when regreen chose it, so something set them since. regreen never clears
// them, and what the agent is told depends on whose workdir it is:
//   - in_place: the workdir is the developer's own checkout, and the marks
//     are most likely theirs, keeping a local override out of commits.
//     Clearing them would let the override be staged and pushed, so the
//     agent must leave them alone and move to a worktree: the flagged
//     index now makes the checkout ineligible (canFixInPlace, validWorkdir).
//   - worktree: regreen's own worktree, where only the agent or a command
//     can have set them, so clearing them is safe.
//
// Nothing was committed or pushed (staging may already have run on the
// path after the checks). err is the vcs.ErrIndexFlags it wraps.
func indexFlagsError(fc *fixContext, err error) error {
	dir := fc.work.Dir()
	if fc.claim.Mode == modeInPlace {
		return fmt.Errorf("index entries in the developer's own checkout %s are now marked assume-unchanged or skip-worktree "+
			"(developers mark local overrides this way), so regreen will not work in it any more. Do NOT change those marks "+
			"or those files. Nothing was committed or pushed, nothing was discarded, and no attempt was counted. "+
			"Next: call wait_for_ci again with commit %s; regreen will set up a separate worktree. Your uncommitted edits "+
			"stay in the checkout untouched: make them again in the new workdir: %w", dir, fc.commit, err)
	}
	return fmt.Errorf("index entries in the workdir %s are marked assume-unchanged or skip-worktree, so regreen cannot "+
		"stage what those files hold (git ls-files -v shows them with a lower-case or S tag). Nothing was committed, "+
		"pushed or discarded, and no attempt was counted. Clear the marks (git update-index --no-assume-unchanged <path>, "+
		"git update-index --no-skip-worktree <path>) or report this to the developer, then call the tool again: %w", dir, err)
}
