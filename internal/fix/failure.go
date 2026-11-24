package fix

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"

	"github.com/Tawfiq-alqaidy/regreen-ci/internal/ci"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/config"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/failure"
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

	fc, err := s.resolve(ctx, failureID)
	if err != nil {
		return FailureResult{}, err
	}
	if fc.alreadyPushed != "" {
		return FailureResult{}, fmt.Errorf("the fix for this failure was already pushed as commit %s; call wait_for_ci with commit %s",
			fc.alreadyPushed, fc.alreadyPushed)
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
// guessed.
func (s *Service) rootErrorFiles(ctx context.Context, prov ci.Provider, t target, root string, cfg *config.Repo, known map[string]struct{}) ([]string, error) {
	cacheKey := t.key + "\x00" + root
	if files, ok := s.rootFiles[cacheKey]; ok {
		return files, nil
	}
	// A status WaitForCI saw in this process is reused; otherwise ask.
	st, ok := s.statuses[cacheKey]
	if !ok {
		sctx, cancel := context.WithTimeout(ctx, s.o.WaitBudget)
		var err error
		st, err = prov.CommitStatus(sctx, t.ciRepo, root)
		cancel()
		if err != nil {
			return nil, fmt.Errorf("read the CI status of the original commit %s: %w", root, err)
		}
		if st.Commit != root {
			return nil, fmt.Errorf("the provider answered for commit %s, not %s", st.Commit, root)
		}
	}
	if st.Status != ci.StatusFailure || len(st.Failed) == 0 {
		return nil, fmt.Errorf("CI on the original commit %s is %q, not a failure; cannot tell which files a fix may edit", root, st.Status)
	}
	set := map[string]struct{}{}
	for _, step := range st.Failed {
		sl, err := prov.FailureLog(ctx, t.ciRepo, step.ID)
		if err != nil {
			return nil, fmt.Errorf("read a failed step of the original commit %s: %w", root, err)
		}
		if sl.Commit != "" && sl.Commit != root {
			return nil, fmt.Errorf("a failed step of %s resolves to commit %s", root, sl.Commit)
		}
		for _, f := range failure.Build(sl, cfg.Checks, known, failure.DefaultLimits()).Files {
			set[f] = struct{}{}
		}
	}
	files := make([]string, 0, len(set))
	for f := range set {
		files = append(files, f)
	}
	slices.Sort(files)
	s.rootFiles[cacheKey] = files
	return files, nil
}
