// Package judge holds the one judgement of a fix that both submit_fix
// (locally) and regreen verify (in CI) make: which files a fix of a failing
// commit may edit, and whether a tree stays within the policy. Keeping it in
// one place is what makes the two reach the same verdict for the same
// commits.
package judge

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/Tawfiq-alqaidy/regreen-ci/internal/ci"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/config"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/failure"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/policy"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/vcs"
)

// Reason is one reason a tree is not allowed.
type Reason = policy.Reason

// Tree applies the full policy to the cumulative diff from base (a commit)
// to tree (a commit or a tree) and returns every reason it is not allowed.
// A diff too large for git (over vcs.MaxDiffBytes) or one the parser refuses
// is a reason (policy.RuleInvalidDiff), not an error: the agent controls the
// tree, so either is a property of its work, not a failure of regreen.
func Tree(ctx context.Context, repo *vcs.Repo, base, tree string, rules policy.Rules, errorFiles []string, attemptsUsed int) ([]Reason, error) {
	patch, err := repo.DiffTrees(ctx, base, tree)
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
		Rules:        rules,
		ErrorFiles:   errorFiles,
		AttemptsUsed: attemptsUsed,
	})
	// Never nil, so that "no reasons" reads the same whatever Evaluate does.
	return append(make([]Reason, 0, len(v.Reasons)), v.Reasons...), nil
}

// ErrorFiles returns the files a fix of root may edit (assumption A7): the
// union of the known files failure.Build finds in the log of every failed
// step of root's CI, sorted. root is the commit the developer pushed before
// any regreen fix; only its CI counts, so a later attempt's log cannot widen
// the edit scope.
//
// status is root's CI status when the caller already has it; the provider
// is then not asked for it. When status is nil the provider is asked. Either
// way a status for another commit is an error. A root whose CI is not a
// failure or names no failed step, any provider error, or a failed step that
// resolves to another commit is an error: the scope is never guessed.
func ErrorFiles(ctx context.Context, prov ci.Provider, repo ci.Repo, root string, status *ci.CommitStatus, checks []config.Check, known map[string]struct{}) ([]string, error) {
	var st ci.CommitStatus
	if status != nil {
		st = *status
	} else {
		var err error
		st, err = prov.CommitStatus(ctx, repo, root)
		if err != nil {
			return nil, fmt.Errorf("read the CI status of the original commit %s: %w", root, err)
		}
	}
	// A given status is checked too: the caller may have cached it from
	// anywhere, and the scope must come from root's own CI.
	if st.Commit != root {
		return nil, fmt.Errorf("the provider answered for commit %q, not %s", st.Commit, root)
	}
	if st.Status != ci.StatusFailure {
		return nil, fmt.Errorf("CI on the original commit %s is %q, not a failure; cannot tell which files a fix may edit", root, st.Status)
	}
	if len(st.Failed) == 0 {
		return nil, fmt.Errorf("CI on the original commit %s failed without naming a failed step; cannot tell which files a fix may edit", root)
	}
	set := map[string]struct{}{}
	for _, step := range st.Failed {
		sl, err := prov.FailureLog(ctx, repo, step.ID)
		if err != nil {
			return nil, fmt.Errorf("read a failed step of the original commit %s: %w", root, err)
		}
		if sl.Commit != "" && sl.Commit != root {
			return nil, fmt.Errorf("a failed step of %s resolves to commit %q", root, sl.Commit)
		}
		for _, f := range failure.Build(sl, checks, known, failure.DefaultLimits()).Files {
			set[f] = struct{}{}
		}
	}
	files := make([]string, 0, len(set))
	for f := range set {
		files = append(files, f)
	}
	slices.Sort(files)
	return files, nil
}
