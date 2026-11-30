package fix

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Tawfiq-alqaidy/regreen-ci/internal/ci"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/config"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/judge"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/policy"
)

// Rules are the limits a fix must stay within, from regreen.yml on the base
// branch.
type Rules struct {
	ProtectedFiles, ForbiddenPatterns []string
	MaxChangedLines, MaxDeletedLines  int
	EditScope                         string
	AttemptsRemaining                 int
}

// FailureResult describes one failed check for the agent. Workflow, Job,
// Step, URL and Errors are copied from CI and are untrusted text.
type FailureResult struct {
	FailureID, Commit, Check, Command string
	Fixable                           bool
	Workflow, Job, Step, URL          string
	Errors                            string
	ErrorsTruncated                   bool
	Files                             []string // the files the fix may edit (assumption A7)
	Rules                             Rules
	Workdir, Message                  string
}

// GetFailure describes the failure failureID names: the check it maps to,
// the trimmed error lines, the files a fix may edit and the rules the fix is
// judged by. It is read-only: no commit, no file change.
func (s *Service) GetFailure(ctx context.Context, failureID string) (FailureResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := s.callContext(ctx)
	defer cancel()

	fc, err := s.resolve(ctx, failureID)
	if err != nil {
		return FailureResult{}, err
	}
	if err := fc.usable(); err != nil {
		return FailureResult{}, err
	}
	f := fc.failure
	pol := fc.cfg.Policy
	remaining := max(0, pol.MaxAttempts-fc.attemptsUsed)
	res := FailureResult{
		FailureID:       f.ID,
		Commit:          fc.commit,
		Check:           f.Check,
		Command:         f.Command,
		Fixable:         f.Fixable,
		Workflow:        f.Workflow,
		Job:             f.Job,
		Step:            f.Step,
		URL:             f.URL,
		Errors:          f.Errors,
		ErrorsTruncated: f.Truncated,
		Files:           slices.Clone(fc.errorFiles),
		Rules: Rules{
			ProtectedFiles:    append(policy.AlwaysProtected(), pol.ProtectedFiles...),
			ForbiddenPatterns: slices.Clone(pol.ForbiddenPatterns),
			MaxChangedLines:   pol.MaxChangedLines,
			MaxDeletedLines:   pol.MaxDeletedLines,
			EditScope:         string(pol.EditScope),
			AttemptsRemaining: remaining,
		},
		Workdir: fc.claim.Workdir,
	}
	res.Message = failureMessage(res)
	s.log.InfoContext(ctx, "failure described",
		slog.String("failure_id", strconv.Quote(f.ID)),
		slog.String("commit", fc.commit),
		slog.String("workflow", strconv.Quote(f.Workflow)),
		slog.String("job", strconv.Quote(f.Job)),
		slog.String("step", strconv.Quote(f.Step)),
		slog.Bool("fixable", f.Fixable),
		slog.Int("attempts_remaining", remaining))
	return res, nil
}

// failureMessage tells the agent what to do next with a failure.
func failureMessage(r FailureResult) string {
	switch {
	case !r.Fixable:
		return "No check configured in regreen.yml matched this failed step, or more than one did. " +
			"regreen will not fix it: do not edit anything for this failure, and report it to the developer instead."
	case r.Rules.AttemptsRemaining == 0:
		return "No fix attempts remain for this failure. Do not edit anything; report the failure to the developer."
	}
	files := "no files (the error lines name none)"
	if len(r.Files) > 0 {
		quoted := make([]string, len(r.Files))
		for i, f := range r.Files {
			// Tracked names can hold newlines and commas.
			quoted[i] = strconv.Quote(f)
		}
		files = "only these files: " + strings.Join(quoted, ", ")
	}
	return fmt.Sprintf("Check %q failed (command %q). Next: call apply_autofix with this failure_id, then edit %s "+
		"inside the workdir %s, then call submit_fix. Do not commit or push yourself. %d attempt(s) remain.",
		r.Check, r.Command, files, r.Workdir, r.Rules.AttemptsRemaining)
}

// rootErrorFiles returns the files named by the failed steps of the chain
// root, the commit the developer pushed before any regreen fix (A7): the
// union of failure.Build(...).Files over every failed step, sorted. A later
// attempt's log cannot widen the edit scope, because only the root counts.
// The result is cached per repository and root for the life of the process;
// the cache is not keyed by the base config (a regreen.yml change on the base
// branch can change only Fixable/Check there, not the files), so a restart is
// what picks up anything else. A root whose CI
// is not a failure, or any provider error, is an error: the scope is never
// guessed. The files themselves come from judge.ErrorFiles, shared with
// regreen verify; this method adds the caches and the WaitBudget bound.
func (s *Service) rootErrorFiles(ctx context.Context, prov ci.Provider, t target, root string, cfg *config.Repo, known map[string]struct{}) ([]string, error) {
	cacheKey := t.key + "\x00" + root
	if files, ok := s.rootFiles[cacheKey]; ok {
		return files, nil
	}
	// A status WaitForCI saw in this process is reused; otherwise
	// judge.ErrorFiles asks.
	var status *ci.CommitStatus
	if st, ok := s.statuses[cacheKey]; ok {
		status = &st
	}
	files, err := judge.ErrorFiles(ctx, budgetedStatus{prov, s.o.WaitBudget}, t.ciRepo, root, status, cfg.Checks, known)
	if err != nil {
		return nil, err
	}
	s.rootFiles[cacheKey] = files
	return files, nil
}

// budgetedStatus bounds each CommitStatus call by budget and passes every
// other call through unchanged. Only the status call has this bound: the
// failed steps' logs are read under the tool call's own context, as they were
// before the judgement moved to judge.ErrorFiles.
type budgetedStatus struct {
	ci.Provider
	budget time.Duration
}

// CommitStatus asks the provider with a context that ends after the budget.
func (b budgetedStatus) CommitStatus(ctx context.Context, repo ci.Repo, commit string) (ci.CommitStatus, error) {
	ctx, cancel := context.WithTimeout(ctx, b.budget)
	defer cancel()
	return b.Provider.CommitStatus(ctx, repo, commit)
}
