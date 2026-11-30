package fix

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"

	"github.com/Tawfiq-alqaidy/regreen-ci/internal/config"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/policy"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/vcs"
)

// The values of AutofixResult.Status.
const (
	autofixFixed        = "fixed"
	autofixPartial      = "partially_fixed"
	autofixNoFixCommand = "no_fix_command"
	autofixUnchanged    = "unchanged"
)

// nextStepEditAndSubmit ends the message when the check still fails.
const nextStepEditAndSubmit = "Next: edit the remaining problems inside the workdir, then call submit_fix."

// AutofixResult is the outcome of running a check's fix command.
// RemainingErrors is the check's own output and is untrusted text.
type AutofixResult struct {
	Status          string // "fixed" | "partially_fixed" | "no_fix_command" | "unchanged"
	Check, Commit   string // Commit: the autofix commit, "" if none
	RemainingErrors string // trimmed output of the re-run check when it still fails
	Truncated       bool
	Workdir         string
	Message         string
}

// ApplyAutofix runs the fix command of the check failureID belongs to in
// the workdir, then the check itself. Changes that stay within the policy
// (judged as one diff from the failing commit, attempts aside) are committed
// with Regreen-Fix and Regreen-Autofix trailers; changes that break it are
// discarded. Nothing is pushed and no attempt is counted. It must run before
// any manual edit: a workdir with changes is refused, so that the agent's
// edits never end up in the autofix commit. Commits already above the
// failing commit must form a line of fix commits that each pass the policy;
// otherwise it is an error.
//
// The commands run in the agent-writable workdir. Edits the agent writes
// while the fix command runs end up in the autofix commit; they are still
// judged by the policy with everything else, and what is committed is
// exactly the tree the policy judged.
func (s *Service) ApplyAutofix(ctx context.Context, failureID string) (AutofixResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := checkTrailerValue(failureID); err != nil {
		return AutofixResult{}, err
	}
	fc, err := s.resolve(ctx, failureID)
	if err != nil {
		return AutofixResult{}, err
	}
	if err := fc.usable(); err != nil {
		return AutofixResult{}, err
	}
	res := AutofixResult{Check: fc.failure.Check, Workdir: fc.claim.Workdir}
	if !fc.failure.Fixable {
		res.Status = autofixNoFixCommand
		res.Message = "No check configured in regreen.yml matched this failed step, so there is no fix command, " +
			"and regreen will not fix this failure. Do not edit anything for it; report it to the developer."
		return res, nil
	}
	check, ok := findCheck(fc.cfg, fc.failure.Check)
	if !ok || check.Fix == "" {
		res.Status = autofixNoFixCommand
		res.Message = fmt.Sprintf("Check %q has no fix command in regreen.yml. Next: edit the files inside the workdir %s, then call submit_fix.",
			fc.failure.Check, res.Workdir)
		return res, nil
	}

	work := fc.work
	clean, err := work.IsClean(ctx)
	if err != nil {
		return AutofixResult{}, fmt.Errorf("check the workdir for changes: %w", err)
	}
	if !clean {
		return AutofixResult{}, fmt.Errorf("the workdir %s has uncommitted changes; apply_autofix runs before any manual edit, "+
			"so that your edits never end up in the autofix commit. Call submit_fix with your edits instead, or discard them and call apply_autofix again",
			res.Workdir)
	}
	// git status calls a file marked assume-unchanged or skip-worktree clean
	// whatever it holds; the commands' changes could then be neither staged
	// truthfully nor discarded without overwriting that file.
	if flagged, err := work.IndexFlags(ctx); err != nil {
		return AutofixResult{}, fmt.Errorf("read the index flags of the workdir: %w", err)
	} else if flagged {
		return AutofixResult{}, indexFlagsError(work.Dir(), vcs.ErrIndexFlags)
	}

	// The autofix commit is pushed later together with everything below it,
	// so it must not be built on history the policy has not judged.
	commits, linear, err := s.fixCommits(ctx, fc)
	if err != nil {
		return AutofixResult{}, err
	}
	if !linear {
		return AutofixResult{}, errors.New(unexpectedCommits(fc).Message)
	}
	if reasons, err := s.judgeCommits(ctx, fc, commits, 0, ""); err != nil {
		return AutofixResult{}, err
	} else if len(reasons) > 0 {
		return AutofixResult{}, fmt.Errorf("the commits above %s break the policy, so apply_autofix will not build on them:\n%s",
			fc.commit, formatReasons(reasons))
	}

	// From here on the workdir was clean, so discarding every change only
	// throws away what the commands did.
	s.progress(ctx, "running the fix command of check "+strconv.Quote(check.Name))
	fixRes, err := s.runCommand(ctx, work.Dir(), check.Fix)
	if err != nil {
		return AutofixResult{}, s.discarded(ctx, work, fmt.Errorf("run the fix command of check %q: %w", check.Name, err))
	}
	s.log.InfoContext(ctx, "fix command ran",
		slog.String("check", strconv.Quote(check.Name)),
		slog.Int("exit_code", fixRes.ExitCode),
		slog.Bool("timed_out", fixRes.TimedOut),
		slog.String("output", strconv.Quote(fixRes.Output)))
	if fixRes.TimedOut {
		return AutofixResult{}, s.discarded(ctx, work, fmt.Errorf("the fix command of check %q timed out after %v",
			check.Name, s.o.CommandTimeout))
	}
	s.progress(ctx, "re-running check "+strconv.Quote(check.Name))
	runRes, err := s.runCommand(ctx, work.Dir(), check.Run)
	if err != nil {
		return AutofixResult{}, s.discarded(ctx, work, fmt.Errorf("run check %q: %w", check.Name, err))
	}
	if runRes.TimedOut {
		return AutofixResult{}, s.discarded(ctx, work, fmt.Errorf("check %q timed out after %v", check.Name, s.o.CommandTimeout))
	}
	passes := runRes.ExitCode == 0
	if !passes {
		s.log.InfoContext(ctx, "check still fails after the fix command",
			slog.String("check", strconv.Quote(check.Name)),
			slog.String("output", strconv.Quote(runRes.Output)))
	}

	if unchanged, err := work.IsClean(ctx); err != nil {
		return AutofixResult{}, s.discarded(ctx, work, fmt.Errorf("check the workdir for changes: %w", err))
	} else if unchanged {
		res.Status = autofixUnchanged
		if passes {
			res.Message = fmt.Sprintf("The fix command of check %q changed nothing, and the check passes locally. Next: call submit_fix.", check.Name)
		} else {
			res.RemainingErrors, res.Truncated = runRes.Output, runRes.Truncated
			res.Message = fmt.Sprintf("The fix command of check %q changed nothing, and the check still fails locally (see remaining_errors). %s",
				check.Name, nextStepEditAndSubmit)
		}
		return res, nil
	}

	if err := work.StageAll(ctx); err != nil {
		if errors.Is(err, vcs.ErrIndexFlags) {
			// Set while the commands ran; discarding would overwrite the
			// flagged files, so the changes are left where they are.
			return AutofixResult{}, indexFlagsError(work.Dir(), err)
		}
		return AutofixResult{}, s.discarded(ctx, work, fmt.Errorf("stage the fix command's changes: %w", err))
	}
	tree, err := work.WriteTree(ctx)
	if err != nil {
		return AutofixResult{}, s.discarded(ctx, work, fmt.Errorf("write the tree: %w", err))
	}
	// Attempts are not judged here: an autofix is not an attempt.
	reasons, err := s.judge(ctx, fc, tree, 0)
	if err != nil {
		return AutofixResult{}, s.discarded(ctx, work, err)
	}
	if len(reasons) > 0 {
		if err := s.discard(ctx, work); err != nil {
			return AutofixResult{}, fmt.Errorf("the fix command's changes break the policy:\n%s\nand could not be discarded: %w",
				formatReasons(reasons), err)
		}
		res.Status = autofixUnchanged
		res.Message = fmt.Sprintf("The fix command's changes break the policy and were discarded:\n%s\nThis does not count as an attempt. "+
			"Next: edit the files inside the workdir %s yourself, then call submit_fix.", formatReasons(reasons), res.Workdir)
		return res, nil
	}
	hash, err := work.Commit(ctx, tree, vcs.CommitOptions{Message: autofixMessage(check.Name, failureID)})
	if err != nil {
		return AutofixResult{}, s.discarded(ctx, work, fmt.Errorf("commit the fix command's changes: %w", err))
	}
	s.log.InfoContext(ctx, "autofix committed",
		slog.String("check", strconv.Quote(check.Name)), slog.String("commit", hash), slog.Bool("check_passes", passes))
	res.Commit = hash
	if passes {
		res.Status = autofixFixed
		res.Message = fmt.Sprintf("The fix command of check %q fixed the check locally and its changes are committed as %s (not pushed). "+
			"Next: call submit_fix to validate and push.", check.Name, hash)
		return res, nil
	}
	res.Status = autofixPartial
	res.RemainingErrors, res.Truncated = runRes.Output, runRes.Truncated
	res.Message = fmt.Sprintf("The fix command of check %q changed files, committed as %s (not pushed), but the check still fails "+
		"locally (see remaining_errors). %s", check.Name, hash, nextStepEditAndSubmit)
	return res, nil
}

// findCheck returns the check called name.
func findCheck(cfg *config.Repo, name string) (config.Check, bool) {
	for _, c := range cfg.Checks {
		if c.Name == name {
			return c, true
		}
	}
	return config.Check{}, false
}

// discard throws away every change in a workdir that was clean before the
// commands ran. It runs even when ctx has ended, since leaving a command's
// half-done changes behind would mix them into the agent's edits. It returns
// an error when nothing was discarded: vcs refuses to discard while an index
// entry is marked assume-unchanged or skip-worktree, since reset --hard
// would overwrite that file.
func (s *Service) discard(ctx context.Context, work *vcs.Repo) error {
	err := work.RestoreClean(context.WithoutCancel(ctx))
	if err == nil {
		return nil
	}
	s.log.WarnContext(ctx, "could not discard the fix command's changes",
		slog.String("workdir", work.Dir()), slog.String("error", strconv.Quote(err.Error())))
	if errors.Is(err, vcs.ErrIndexFlags) {
		return indexFlagsError(work.Dir(), err)
	}
	return fmt.Errorf("discard the fix command's changes: %w", err)
}

// discarded discards the commands' changes and returns cause, saying
// whether they were discarded.
func (s *Service) discarded(ctx context.Context, work *vcs.Repo, cause error) error {
	if err := s.discard(ctx, work); err != nil {
		return fmt.Errorf("%w; the fix command's changes were not discarded and are still in the workdir: %w", cause, err)
	}
	return fmt.Errorf("%w; the fix command's changes were discarded", cause)
}

// judge applies the full policy to the cumulative diff from the failing
// commit to tree (decision M2) and returns every reason it is not allowed.
// A diff too large for git or one the parser cannot read is a reason, not an
// error.
func (s *Service) judge(ctx context.Context, fc *fixContext, tree string, attemptsUsed int) ([]Reason, error) {
	patch, err := fc.work.DiffTrees(ctx, fc.commit, tree)
	if errors.Is(err, vcs.ErrDiffTooLarge) {
		return []Reason{{Rule: policy.RuleInvalidDiff, Message: fmt.Sprintf("the diff is larger than %d bytes", vcs.MaxDiffBytes)}}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("diff the fix: %w", err)
	}
	diff, err := policy.ParseUnifiedDiff(patch)
	if err != nil {
		return []Reason{{Rule: policy.RuleInvalidDiff, Message: err.Error()}}, nil
	}
	v := policy.Evaluate(policy.Input{
		Diff:         diff,
		Rules:        fc.cfg.Policy,
		ErrorFiles:   fc.errorFiles,
		AttemptsUsed: attemptsUsed,
	})
	reasons := make([]Reason, 0, len(v.Reasons))
	for _, r := range v.Reasons {
		reasons = append(reasons, Reason(r))
	}
	return reasons, nil
}

// formatReasons lists reasons one per line for a message.
func formatReasons(reasons []Reason) string {
	lines := make([]string, len(reasons))
	for i, r := range reasons {
		where := ""
		switch {
		case r.File != "" && r.Line > 0:
			where = fmt.Sprintf(" (%s:%d)", strconv.Quote(r.File), r.Line)
		case r.File != "":
			where = " (" + strconv.Quote(r.File) + ")"
		}
		lines[i] = "- " + r.Rule + where + ": " + r.Message
	}
	return strings.Join(lines, "\n")
}
