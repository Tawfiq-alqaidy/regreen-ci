package fix

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"

	"github.com/Tawfiq-alqaidy/regreen-ci/internal/config"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/judge"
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
	ctx, cancel := s.callContext(ctx)
	defer cancel()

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
		return AutofixResult{}, indexFlagsError(fc, vcs.ErrIndexFlags)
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

	// From here on the workdir was clean, so every change is the commands'
	// (or, in the developer's checkout, made while they ran; see discard).
	s.progress(ctx, "running the fix command of check "+strconv.Quote(check.Name))
	fixRes, err := s.runCommand(ctx, work.Dir(), check.Fix)
	if err != nil {
		return AutofixResult{}, s.discarded(ctx, fc, fmt.Errorf("run the fix command of check %q: %w", check.Name, err))
	}
	s.log.InfoContext(ctx, "fix command ran",
		slog.String("check", strconv.Quote(check.Name)),
		slog.Int("exit_code", fixRes.ExitCode),
		slog.Bool("timed_out", fixRes.TimedOut),
		slog.String("output", strconv.Quote(fixRes.Output)))
	if fixRes.TimedOut {
		return AutofixResult{}, s.discarded(ctx, fc, fmt.Errorf("the fix command of check %q timed out after %v",
			check.Name, s.o.CommandTimeout))
	}
	s.progress(ctx, "re-running check "+strconv.Quote(check.Name))
	runRes, err := s.runCommand(ctx, work.Dir(), check.Run)
	if err != nil {
		return AutofixResult{}, s.discarded(ctx, fc, fmt.Errorf("run check %q: %w", check.Name, err))
	}
	if runRes.TimedOut {
		return AutofixResult{}, s.discarded(ctx, fc, fmt.Errorf("check %q timed out after %v", check.Name, s.o.CommandTimeout))
	}
	passes := runRes.ExitCode == 0
	if !passes {
		s.log.InfoContext(ctx, "check still fails after the fix command",
			slog.String("check", strconv.Quote(check.Name)),
			slog.String("output", strconv.Quote(runRes.Output)))
	}

	if unchanged, err := work.IsClean(ctx); err != nil {
		return AutofixResult{}, s.discarded(ctx, fc, fmt.Errorf("check the workdir for changes: %w", err))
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

	// A call cancelled while the commands ran stops here and undoes their
	// changes.
	wctx, done, err := writeContext(ctx, gitWriteTimeout)
	if err != nil {
		return AutofixResult{}, s.discarded(ctx, fc, err)
	}
	err = work.StageAll(wctx)
	if err != nil {
		done()
		if errors.Is(err, vcs.ErrIndexFlags) {
			// Set while the commands ran; discarding would overwrite the
			// flagged files, so the changes are left where they are.
			return AutofixResult{}, indexFlagsError(fc, err)
		}
		return AutofixResult{}, s.discarded(ctx, fc, fmt.Errorf("stage the fix command's changes: %w", err))
	}
	// git write-tree takes .git/index.lock to store the cache tree, so it
	// is a write like the staging before it.
	tree, err := work.WriteTree(wctx)
	done()
	if err != nil {
		return AutofixResult{}, s.discarded(ctx, fc, fmt.Errorf("write the tree: %w", err))
	}
	// Attempts are not judged here: an autofix is not an attempt.
	reasons, err := s.judge(ctx, fc, tree, 0)
	if err != nil {
		return AutofixResult{}, s.discarded(ctx, fc, err)
	}
	if len(reasons) > 0 {
		note, err := s.discard(ctx, fc)
		if err != nil {
			return AutofixResult{}, fmt.Errorf("the fix command's changes break the policy:\n%s\nand could not be undone: %w",
				formatReasons(reasons), err)
		}
		res.Status = autofixUnchanged
		res.Message = fmt.Sprintf("The fix command's changes break the policy:\n%s\nThe changes %s. This does not count as an attempt. "+
			"Next: edit the files inside the workdir %s yourself, then call submit_fix.", formatReasons(reasons), note, res.Workdir)
		return res, nil
	}
	wctx, done, err = writeContext(ctx, gitWriteTimeout)
	if err != nil {
		return AutofixResult{}, s.discarded(ctx, fc, err)
	}
	hash, err := work.Commit(wctx, tree, vcs.CommitOptions{Message: autofixMessage(check.Name, failureID)})
	done()
	if err != nil {
		return AutofixResult{}, s.discarded(ctx, fc, fmt.Errorf("commit the fix command's changes: %w", err))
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

// discard undoes every change in a workdir that was clean before the
// commands ran, and says in a sentence what became of the changes. It runs
// even when ctx has ended, since leaving a command's half-done changes
// behind would mix them into the agent's edits. It returns an error when
// nothing was undone: vcs refuses while an index entry is marked
// assume-unchanged or skip-worktree.
//
// How depends on whose directory it is:
//   - in_place: the workdir is the developer's own checkout, and the
//     commands can run for minutes; anything the developer or their editor
//     changed or created meanwhile is mixed in. Nothing is deleted there:
//     the changes are set aside in a git stash entry the developer can pop.
//     If that fails, nothing is undone.
//   - worktree: regreen's own worktree holds nobody else's work, so the
//     changes are thrown away (RestoreClean).
func (s *Service) discard(ctx context.Context, fc *fixContext) (string, error) {
	work := fc.work
	ctx2, done := uncancelled(ctx, gitWriteTimeout)
	defer done()
	var (
		note string
		err  error
	)
	if fc.claim.Mode == modeInPlace {
		message := fmt.Sprintf("regreen: changes set aside after apply_autofix for failure %s on %s", fc.failure.ID, short(fc.commit))
		var hash string
		hash, err = work.SetAside(ctx2, message)
		switch {
		case err != nil:
		case hash == "":
			note = "left nothing to set aside"
		default:
			note = fmt.Sprintf("were set aside, not deleted, in a git stash entry of the developer's checkout named %q (stash commit %s); "+
				"tell the developer they can get them back with git stash pop. Do not pop it yourself", message, hash)
		}
	} else {
		err = work.RestoreClean(ctx2)
		note = "were discarded"
	}
	if err == nil {
		return note, nil
	}
	s.log.WarnContext(ctx, "could not undo the fix command's changes",
		slog.String("workdir", work.Dir()), slog.String("error", strconv.Quote(err.Error())))
	if errors.Is(err, vcs.ErrIndexFlags) {
		return "", indexFlagsError(fc, err)
	}
	return "", fmt.Errorf("undo the fix command's changes: %w", err)
}

// discarded undoes the commands' changes and returns cause, saying what
// became of them.
func (s *Service) discarded(ctx context.Context, fc *fixContext, cause error) error {
	note, err := s.discard(ctx, fc)
	if err != nil {
		return fmt.Errorf("%w; the fix command's changes may not have been undone completely: some or all may still be in the workdir, and part may already be in the stash entry the error below names, if it names one; nothing was deleted, so report this to the developer: %w", cause, err)
	}
	return fmt.Errorf("%w; the fix command's changes %s", cause, note)
}

// judge applies the full policy to the cumulative diff from the failing
// commit to tree (decision M2) and returns every reason it is not allowed.
// A diff too large for git or one the parser cannot read is a reason, not an
// error. The judgement itself is judge.Tree, shared with regreen verify.
func (s *Service) judge(ctx context.Context, fc *fixContext, tree string, attemptsUsed int) ([]Reason, error) {
	verdict, err := judge.Tree(ctx, fc.work, fc.commit, tree, fc.cfg.Policy, fc.errorFiles, attemptsUsed)
	if err != nil {
		return nil, err
	}
	reasons := make([]Reason, 0, len(verdict))
	for _, r := range verdict {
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
