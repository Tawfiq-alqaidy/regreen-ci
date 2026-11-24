package fix

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"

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
// pushes the commit made before without making another.
func (s *Service) SubmitFix(ctx context.Context, failureID, summary string) (SubmitResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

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
	if hash, ok, err := s.unpushedAttempt(ctx, fc, failureID); err != nil {
		return SubmitResult{}, err
	} else if ok {
		return s.push(ctx, fc, hash)
	}

	if fc.historyErr != nil {
		return s.reject(ctx, fc, []Reason{{
			Rule: RuleUnexpectedCommits,
			Message: fmt.Sprintf("the workdir HEAD %s is not commit %s or a chain of regreen fix commits on top of it; "+
				"do not commit yourself: move HEAD back with git reset --soft %s, keeping your edits, then call submit_fix again",
				fc.head, fc.commit, fc.commit),
		}}), nil
	}
	if maxAttempts := fc.cfg.Policy.MaxAttempts; fc.attemptsUsed >= maxAttempts {
		s.log.InfoContext(ctx, "fix attempts used up", slog.String("commit", fc.commit), slog.Int("attempts_used", fc.attemptsUsed))
		return SubmitResult{
			Status: submitGaveUp,
			Message: fmt.Sprintf("All %d fix attempts for this failure are used up. Stop: do not edit, commit or push anything more for it, "+
				"and report the failure to the developer.", maxAttempts),
		}, nil
	}

	work := fc.work
	tree, err := s.stagedTree(ctx, work)
	if err != nil {
		return SubmitResult{}, err
	}
	reasons, err := s.judge(ctx, fc, tree, fc.attemptsUsed)
	if err != nil {
		return SubmitResult{}, err
	}
	if len(reasons) > 0 {
		return s.reject(ctx, fc, reasons), nil
	}

	reasons, err = s.runChecks(ctx, fc)
	if err != nil {
		return SubmitResult{}, err
	}
	// The checks ran on the files the policy judged; anything they changed
	// was not judged.
	after, err := s.stagedTree(ctx, work)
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
		return s.reject(ctx, fc, reasons), nil
	}

	headTree, err := work.TreeOf(ctx, head)
	if err != nil {
		return SubmitResult{}, fmt.Errorf("read the tree of the workdir HEAD: %w", err)
	}
	hash, err := work.Commit(ctx, tree, vcs.CommitOptions{
		Message: BuildMessage(summary, failureID, fc.chain.Attempts+1),
		// The autofix commits may already hold the whole fix.
		AllowEmpty: tree == headTree,
	})
	if err != nil {
		return SubmitResult{}, fmt.Errorf("commit the fix: %w", err)
	}
	if err := s.checkParent(ctx, work, hash, head); err != nil {
		return SubmitResult{}, err
	}
	s.submitted[fc.repoKey+"\x00"+hash] = true
	s.log.InfoContext(ctx, "fix committed", slog.String("commit", hash), slog.Int("attempt", fc.chain.Attempts+1))
	return s.push(ctx, fc, hash)
}

// unpushedAttempt reports whether the workdir holds, with nothing else, the
// attempt commit for failureID that this process made and could not push
// (a retry after a failed push). An attempt commit regreen did not make in
// this process is judged like any other work: the agent can write one.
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
func (s *Service) stagedTree(ctx context.Context, work *vcs.Repo) (string, error) {
	if err := work.StageAll(ctx); err != nil {
		return "", fmt.Errorf("stage the workdir: %w", err)
	}
	tree, err := work.WriteTree(ctx)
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
		return fmt.Errorf("the new commit %s is not on top of %s; HEAD moved while submit_fix ran. Call submit_fix again", hash, parent)
	}
	return nil
}

// push sends hash to the claim's branch. A failure is an error, not a
// rejection: the commit stays in the workdir and a repeated submit_fix
// pushes it again.
func (s *Service) push(ctx context.Context, fc *fixContext, hash string) (SubmitResult, error) {
	s.progress(ctx, "pushing "+short(hash)+" to "+fc.claim.Remote+"/"+fc.claim.Branch)
	if err := fc.work.Push(ctx, fc.claim.Remote, hash, fc.claim.Branch); err != nil {
		return SubmitResult{}, fmt.Errorf("push %s to %s/%s: %w; the fix stays committed in the workdir: call submit_fix again with the same failure_id to retry the push",
			hash, fc.claim.Remote, fc.claim.Branch, err)
	}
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
func (s *Service) reject(ctx context.Context, fc *fixContext, reasons []Reason) SubmitResult {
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
	return res
}
