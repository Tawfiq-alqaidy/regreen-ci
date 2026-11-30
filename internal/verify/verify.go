// Package verify is the engine behind regreen verify: it judges the regreen
// fix commits of a push against the policy read from the base branch, the
// same judgement submit_fix makes locally (internal/judge). It runs where the
// fixing agent cannot reach, in CI as a required check and in the pre-push
// hook, so it trusts nothing the push brings: not the trailers' values, not
// the shape of the history, not a regreen.yml inside the pushed commits.
package verify

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"

	"github.com/Tawfiq-alqaidy/regreen-ci/internal/ci"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/config"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/judge"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/policy"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/vcs"
)

// RuleNotLinear is the rule of a fix commit that is not part of a single
// line of one-parent commits down to the commit it fixes. It is the same
// string as fix.RuleUnexpectedCommits, so a verdict reads the same locally
// and in CI.
const RuleNotLinear = "unexpected_commits"

// Limits on what one run reads.
const (
	maxRangeCommits = 5000    // commits in base..head; more is an error, never a partial verdict
	maxConfigBytes  = 1 << 20 // regreen.yml on the base branch
)

// fullHistoryHint is added to every error that a shallow clone can cause.
const fullHistoryHint = "the repository is a shallow clone; fetch the full history " +
	"(fetch-depth: 0 for actions/checkout on GitHub Actions) and run regreen verify again"

// Options configures a run.
type Options struct {
	Repo *vcs.Repo
	// Provider returns the CI provider. It is called at most once, and only
	// when a fix commit needs the files named by its root's failure logs
	// (edit_scope files_in_errors).
	Provider func(context.Context) (ci.Provider, error)
	CIRepo   ci.Repo      // which repository the provider is asked about
	Remote   string       // default "origin"
	Logger   *slog.Logger // nil discards
}

// Request names the push to verify.
type Request struct {
	Head string // full hex; required
	Base string // full hex; "" = the tip of the remote's default branch
}

// CommitVerdict is the judgement of one fix commit.
type CommitVerdict struct {
	Commit  string
	Against string // the commit it was diffed against; "" when it was not diffed
	Attempt int    // 1-based number of this attempt in its chain, 0 for a non-attempt fix commit
	Reasons []judge.Reason
}

// Result is the verdict on a push.
type Result struct {
	OK         bool
	Base, Head string
	BaseBranch string          // "" when Request.Base was given
	FixCommits []CommitVerdict // oldest first; empty when the range holds no fix commit
	Message    string          // one line for humans; holds no text from commits or the remote
}

// Run judges every commit with a Regreen-Fix trailer that head brings over
// its merge base with base. Commits without the trailer are left to human
// review (maintainer decision M1). Each fix commit is judged on its own
// chain (vcs.Chain): against the nearest attempt commit below it, or the
// chain root, with the attempts below it counted, never read from trailer
// values. An error means verify could not decide; it is never a pass.
func Run(ctx context.Context, o Options, req Request) (Result, error) {
	if o.Repo == nil {
		return Result{}, errors.New("verify: no repository")
	}
	if o.Remote == "" {
		o.Remote = "origin"
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	r := &run{o: o, files: map[string][]string{}}
	return r.run(ctx, req)
}

// run holds the state of one Run.
type run struct {
	o       Options
	shallow bool
	prov    ci.Provider
	provErr error
	provSet bool
	files   map[string][]string // error files per chain root
}

func (r *run) run(ctx context.Context, req Request) (Result, error) {
	repo := r.o.Repo
	head, err := resolve(ctx, repo, "head", req.Head)
	if err != nil {
		return Result{}, err
	}
	res := Result{Head: head}
	if req.Base != "" {
		if res.Base, err = resolve(ctx, repo, "base", req.Base); err != nil {
			return Result{}, err
		}
	} else {
		branch, commit, err := repo.RemoteDefault(ctx, r.o.Remote)
		if err != nil {
			return Result{}, fmt.Errorf("find the default branch of remote %q: %w", r.o.Remote, err)
		}
		if err := repo.EnsureCommit(ctx, r.o.Remote, branch, commit); err != nil {
			return Result{}, fmt.Errorf("fetch the tip of the base branch %q: %w", branch, err)
		}
		res.Base, res.BaseBranch = commit, branch
	}
	if r.shallow, err = repo.IsShallow(ctx); err != nil {
		return Result{}, fmt.Errorf("check for a shallow clone: %w", err)
	}

	mb, err := repo.MergeBase(ctx, res.Base, head)
	if err != nil {
		return Result{}, r.historyErr(fmt.Errorf("find the merge base of %s and %s: %w", res.Base, head, err))
	}
	commits, err := repo.Range(ctx, mb, head, maxRangeCommits)
	if err != nil {
		return Result{}, r.historyErr(fmt.Errorf("list the commits of the push: %w", err))
	}
	// In a shallow clone a boundary commit looks parentless, and whatever
	// lies below it is missing from the range: a fix commit there would go
	// unjudged. A real root commit cannot be told apart, so any parentless
	// commit in the range of a shallow clone stops the run.
	if r.shallow && slices.ContainsFunc(commits, func(c vcs.Commit) bool { return len(c.Parents) == 0 }) {
		return Result{}, errors.New("the commits of the push reach a shallow boundary: " + fullHistoryHint)
	}

	// Range lists a child before its parents; judging goes oldest first.
	var fixes []vcs.Commit
	for _, c := range slices.Backward(commits) {
		if c.HasFix {
			fixes = append(fixes, c)
		}
	}
	if len(fixes) == 0 {
		res.OK, res.Message = true, "no regreen fix commits in this push"
		r.o.Logger.InfoContext(ctx, "no regreen fix commits", slog.String("base", res.Base), slog.String("head", head), slog.Int("commits", len(commits)))
		return res, nil
	}

	cfg, err := r.baseConfig(ctx, res.Base)
	if err != nil {
		return Result{}, fmt.Errorf("there are regreen fix commits but no valid regreen.yml on the base branch: %w", err)
	}

	failing := 0
	for _, c := range fixes {
		v, err := r.judgeCommit(ctx, cfg, c)
		if err != nil {
			return Result{}, err
		}
		if len(v.Reasons) > 0 {
			failing++
		}
		r.o.Logger.InfoContext(ctx, "fix commit judged", slog.String("commit", v.Commit), slog.String("against", v.Against),
			slog.Int("attempt", v.Attempt), slog.Int("reasons", len(v.Reasons)))
		res.FixCommits = append(res.FixCommits, v)
	}
	res.OK = failing == 0
	if res.OK {
		res.Message = fmt.Sprintf("%d regreen fix commit(s) pass the policy of the base branch", len(fixes))
	} else {
		res.Message = fmt.Sprintf("%d of %d regreen fix commit(s) break the policy of the base branch", failing, len(fixes))
	}
	return res, nil
}

// resolve checks that s is a full hex name of an existing commit.
func resolve(ctx context.Context, repo *vcs.Repo, what, s string) (string, error) {
	if !ci.ValidCommit(s) {
		return "", fmt.Errorf("the %s must be a full lower-case hex commit name, got %q", what, s)
	}
	c, err := repo.ResolveCommit(ctx, s)
	if err != nil {
		return "", fmt.Errorf("the %s %s: %w", what, s, err)
	}
	return c, nil
}

// historyErr adds the request for full history to err in a shallow clone.
func (r *run) historyErr(err error) error {
	if r.shallow {
		return fmt.Errorf("%w; %s", err, fullHistoryHint)
	}
	return err
}

// baseConfig reads regreen.yml from the base commit as a git object, never
// from the pushed commits or the working tree (D45).
func (r *run) baseConfig(ctx context.Context, base string) (*config.Repo, error) {
	data, found, err := r.o.Repo.ShowFile(ctx, base, config.RepoFileName, maxConfigBytes)
	if err != nil {
		return nil, fmt.Errorf("read %s from %s: %w", config.RepoFileName, base, err)
	}
	if !found {
		return nil, fmt.Errorf("%s has no %s", base, config.RepoFileName)
	}
	cfg, err := config.ParseRepo(data)
	if err != nil {
		return nil, fmt.Errorf("%s in %s: %w", config.RepoFileName, base, err)
	}
	return cfg, nil
}

// judgeCommit judges one fix commit on its own chain.
func (r *run) judgeCommit(ctx context.Context, cfg *config.Repo, c vcs.Commit) (CommitVerdict, error) {
	v := CommitVerdict{Commit: c.Hash, Reasons: []judge.Reason{}}
	chain, err := r.o.Repo.Chain(ctx, c.Hash)
	if err != nil {
		return CommitVerdict{}, r.historyErr(fmt.Errorf("walk the fix chain of %s: %w", c.Hash, err))
	}
	if len(chain.Commits) == 0 || chain.Commits[0].Hash != c.Hash {
		return CommitVerdict{}, fmt.Errorf("the fix chain of %s does not start at it", c.Hash)
	}
	// submit_fix pushes only a single line of one-parent fix commits on top
	// of the commit it fixes; anything else did not come from it, and a
	// diff along first parents would not show what a merge brings in.
	linear := len(c.Parents) == 1
	for _, cc := range chain.Commits {
		linear = linear && len(cc.Parents) == 1
	}
	if !linear {
		v.Reasons = append(v.Reasons, judge.Reason{
			Rule: RuleNotLinear,
			Message: fmt.Sprintf("commit %s is not on a line of regreen fix commits, each with one parent, down to commit %s",
				c.Hash, chain.Root),
		})
		return v, nil
	}

	// Attempts are counted from the commits, never read from the trailer
	// values (A3: a fix is judged against the previous attempt, else the
	// root, the way submit_fix judges against the commit whose CI failed).
	v.Against = chain.Root
	attemptsUsed := 0
	for _, below := range chain.Commits[1:] {
		if !below.Attempt {
			continue
		}
		if attemptsUsed == 0 {
			v.Against = below.Hash
		}
		attemptsUsed++
	}
	if c.Attempt {
		v.Attempt = attemptsUsed + 1
	}

	var errorFiles []string
	if cfg.Policy.EditScope != policy.ScopeAny {
		if errorFiles, err = r.errorFiles(ctx, cfg, chain.Root); err != nil {
			return CommitVerdict{}, err
		}
	}
	reasons, err := judge.Tree(ctx, r.o.Repo, v.Against, c.Hash, cfg.Policy, errorFiles, attemptsUsed)
	if err != nil {
		return CommitVerdict{}, fmt.Errorf("judge commit %s: %w", c.Hash, err)
	}
	// An empty diff stands as a reason for every commit: the empty attempt
	// commit submit_fix makes after an autofix is diffed against the root
	// (or the previous attempt), so it carries the autofix's changes, and an
	// attempt that leaves the tree as it was is rejected by submit_fix too.
	v.Reasons = append(v.Reasons, reasons...)
	return v, nil
}

// errorFiles returns the files a fix of root may edit, asking the provider
// once per root.
func (r *run) errorFiles(ctx context.Context, cfg *config.Repo, root string) ([]string, error) {
	if files, ok := r.files[root]; ok {
		return files, nil
	}
	prov, err := r.provider(ctx)
	if err != nil {
		return nil, err
	}
	known, err := r.o.Repo.ListFiles(ctx, root)
	if err != nil {
		return nil, fmt.Errorf("list the files of %s: %w", root, err)
	}
	files, err := judge.ErrorFiles(ctx, prov, r.o.CIRepo, root, nil, cfg.Checks, known)
	if err != nil {
		return nil, fmt.Errorf("find the files the fix of %s may edit: %w", root, err)
	}
	r.o.Logger.InfoContext(ctx, "error files read", slog.String("root", root), slog.String("files", strconv.Quote(fmt.Sprint(files))))
	r.files[root] = files
	return files, nil
}

// provider calls Options.Provider at most once.
func (r *run) provider(ctx context.Context) (ci.Provider, error) {
	if !r.provSet {
		r.provSet = true
		if r.o.Provider == nil {
			r.provErr = errors.New("no CI provider configured")
		} else {
			r.prov, r.provErr = r.o.Provider(ctx)
			if r.provErr == nil && r.prov == nil {
				r.provErr = errors.New("the CI provider is nil")
			}
		}
		if r.provErr != nil {
			r.provErr = fmt.Errorf("set up the CI provider to read the failure logs: %w", r.provErr)
		}
	}
	return r.prov, r.provErr
}
