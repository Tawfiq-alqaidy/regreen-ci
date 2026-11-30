package verify

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Tawfiq-alqaidy/regreen-ci/internal/ci"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/judge"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/policy"
)

func TestOrdinaryCommitsPassWithoutConfigOrProvider(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, "") // no regreen.yml on the base branch
	tr.Failing("feature")
	tr.Write("README.md", "more\n")
	head := tr.Commit("docs: more")
	e := newTestEnv(tr)
	res := e.mustRun(head)
	if !res.OK || len(res.FixCommits) != 0 {
		t.Fatalf("result = %+v, want OK with no fix commits", res)
	}
	if res.Message != "no regreen fix commits in this push" {
		t.Errorf("message = %q", res.Message)
	}
	if res.BaseBranch != "main" || res.Head != head || res.Base != tr.Git("rev-parse", "main") {
		t.Errorf("base/head = %q %q %q", res.BaseBranch, res.Base, res.Head)
	}
	if e.factoryN != 0 {
		t.Errorf("provider factory called %d times, want 0", e.factoryN)
	}
}

func TestSubmitFixShapesPass(t *testing.T) {
	t.Parallel()
	for _, emptyAttempt := range []bool{false, true} {
		tr := newTestRepo(t, testConfig)
		root := tr.Failing("feature")
		e := newTestEnv(tr)
		e.prov.fail(root)
		tr.Write("src/b.go", "package src\n\nvar one = 1\nvar two = 2\nvar three = 3\nvar four = 4\nvar five = 5 // fixed\n")
		autofix := tr.Autofix("f1")
		if !emptyAttempt {
			tr.Write("src/a.go", "package src\n\nfunc A() { _ = 1 }\n")
		}
		attempt := tr.Attempt("f1", 1)
		res := e.mustRun(attempt)
		if !res.OK {
			t.Fatalf("empty=%v: result = %+v, want OK", emptyAttempt, res)
		}
		if len(res.FixCommits) != 2 || res.FixCommits[0].Commit != autofix || res.FixCommits[1].Commit != attempt {
			t.Fatalf("fix commits = %+v, want autofix then attempt", res.FixCommits)
		}
		if v := res.FixCommits[0]; v.Against != root || v.Attempt != 0 {
			t.Errorf("autofix verdict = %+v", v)
		}
		if v := res.FixCommits[1]; v.Against != root || v.Attempt != 1 {
			t.Errorf("attempt verdict = %+v", v)
		}
		// One root, so the provider is set up once and asked once.
		if e.factoryN != 1 || e.prov.StatusCalls(root) != 1 {
			t.Errorf("factory calls %d, status calls %d; want 1 and 1", e.factoryN, e.prov.StatusCalls(root))
		}
	}
}

func TestHandMadeFixCommitsAreRejected(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		edit       func(tr *testRepo)
		rule, file string
		line       int
	}{
		{"protected file", func(tr *testRepo) { tr.Write("secrets/key", "k\n") }, policy.RuleProtectedFile, "secrets/key", 0},
		{"forbidden pattern", func(tr *testRepo) { tr.Write("src/a.go", "package src\n\nfunc A() {} // nolint\n") }, policy.RuleForbiddenPattern, "src/a.go", 3},
		{"deleted lines", func(tr *testRepo) { tr.Write("src/b.go", "package src\n") }, policy.RuleMaxDeletedLines, "", 0},
		{"edit scope", func(tr *testRepo) { tr.Write("README.md", "changed\n") }, policy.RuleEditScope, "README.md", 0},
		{"base rules file", func(tr *testRepo) { tr.Write("regreen.yml", testConfig+"# more\n") }, policy.RuleProtectedFile, "regreen.yml", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			tr := newTestRepo(t, testConfig)
			root := tr.Failing("feature")
			e := newTestEnv(tr)
			e.prov.fail(root)
			c.edit(tr)
			fix := tr.Attempt("f1", 1)
			res := e.mustRun(fix)
			if res.OK {
				t.Fatalf("result = %+v, want a rejection", res)
			}
			v := verdict(t, res, fix)
			i := slices.IndexFunc(v.Reasons, func(r judge.Reason) bool { return r.Rule == c.rule })
			if i < 0 {
				t.Fatalf("reasons = %+v, want %s", v.Reasons, c.rule)
			}
			if r := v.Reasons[i]; r.File != c.file || r.Line != c.line {
				t.Errorf("reason = %+v, want file %q line %d", r, c.file, c.line)
			}
		})
	}
}

func TestAddThenRemoveProtectedFileFailsTheFirstCommit(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, testConfig)
	root := tr.Failing("feature")
	e := newTestEnv(tr)
	e.prov.fail(root)
	tr.Write("secrets/key", "k\n")
	tr.Write("src/a.go", "package src\n\nfunc A() { _ = 1 }\n")
	first := tr.Autofix("f1")
	tr.Remove("secrets/key")
	second := tr.Attempt("f1", 1)
	res := e.mustRun(second)
	if res.OK {
		t.Fatalf("result = %+v, want a rejection", res)
	}
	if got := rules(verdict(t, res, first).Reasons); !slices.Contains(got, policy.RuleProtectedFile) {
		t.Errorf("first commit rules = %v, want protected_file", got)
	}
	if got := verdict(t, res, second).Reasons; len(got) != 0 {
		t.Errorf("second commit reasons = %+v, want none", got)
	}
}

func TestAttemptsAreCountedNotRead(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, testConfig) // max_attempts: 2
	root := tr.Failing("feature")
	e := newTestEnv(tr)
	e.prov.fail(root)
	var attempts []string
	for i := range 3 {
		tr.Write("src/a.go", "package src\n\nfunc A() { _ = "+string(rune('1'+i))+" }\n")
		// Every trailer claims attempt 1: only the count may decide.
		attempts = append(attempts, tr.Attempt("f1", 1))
		// Each attempt was pushed and failed CI before the next.
		e.prov.fail(attempts[i])
	}
	res := e.mustRun(attempts[2])
	if res.OK {
		t.Fatalf("result = %+v, want the third attempt rejected", res)
	}
	for i, c := range attempts {
		v := verdict(t, res, c)
		if v.Attempt != i+1 {
			t.Errorf("attempt %d numbered %d", i+1, v.Attempt)
		}
		want := root
		if i > 0 {
			want = attempts[i-1]
		}
		if v.Against != want {
			t.Errorf("attempt %d judged against %s, want %s", i+1, v.Against, want)
		}
		if i < 2 && len(v.Reasons) != 0 {
			t.Errorf("attempt %d reasons = %+v", i+1, v.Reasons)
		}
	}
	if got := rules(verdict(t, res, attempts[2]).Reasons); !slices.Equal(got, []string{policy.RuleMaxAttempts}) {
		t.Errorf("third attempt rules = %v, want max_attempts", got)
	}
}

func TestCommitThatIsAutofixAndAttemptCountsAsAttempt(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, testConfig)
	root := tr.Failing("feature")
	e := newTestEnv(tr)
	e.prov.fail(root)
	tr.Write("src/a.go", "package src\n\nfunc A() { _ = 1 }\n")
	both := tr.Commit("x\n\nRegreen-Fix: f1\nRegreen-Autofix: lint\nRegreen-Attempt: 1\n")
	e.prov.fail(both)
	tr.Write("src/a.go", "package src\n\nfunc A() { _ = 2 }\n")
	next := tr.Attempt("f1", 1)
	res := e.mustRun(next)
	if v := verdict(t, res, both); v.Attempt != 1 {
		t.Errorf("both verdict = %+v, want attempt 1", v)
	}
	if v := verdict(t, res, next); v.Attempt != 2 || v.Against != both {
		t.Errorf("next verdict = %+v, want attempt 2 against %s", v, both)
	}
}

func TestSecondAttemptIsJudgedAgainstTheFirst(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, testConfig) // max_changed_lines: 200
	root := tr.Failing("feature")
	e := newTestEnv(tr)
	e.prov.fail(root)
	body := "package src\n\nfunc A() {}\n"
	for range 150 {
		body += "var _ = 1\n"
	}
	tr.Write("src/a.go", body)
	e.prov.fail(tr.Attempt("f1", 1)) // the first attempt failed CI
	for range 150 {
		body += "var _ = 2\n"
	}
	tr.Write("src/a.go", body)
	second := tr.Attempt("f1", 2)
	res := e.mustRun(second)
	if !res.OK {
		t.Fatalf("result = %+v, want OK (150 + 150 lines, each attempt under 200)", res)
	}
}

func TestMergeCarryingFixTrailerIsRejected(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, testConfig)
	root := tr.Failing("feature")
	e := newTestEnv(tr)
	e.prov.fail(root)
	tr.Git("checkout", "-q", "-b", "side", "main")
	tr.Write("src/b.go", "package src\n")
	side := tr.Commit("side")
	tr.Git("checkout", "-q", "feature")
	tr.Git("merge", "-q", "--no-ff", "--no-commit", side)
	merge := tr.Attempt("f1", 1)
	tr.Write("src/a.go", "package src\n\nfunc A() { _ = 1 }\n")
	above := tr.Attempt("f1", 2)
	res := e.mustRun(above)
	if res.OK {
		t.Fatalf("result = %+v, want a rejection", res)
	}
	for _, c := range []string{merge, above} {
		if got := rules(verdict(t, res, c).Reasons); !slices.Equal(got, []string{RuleNotLinear}) {
			t.Errorf("rules of %s = %v, want %s", c, got, RuleNotLinear)
		}
	}
}

func TestFixCommitBehindAMergeIsJudged(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, testConfig)
	root := tr.Failing("feature")
	e := newTestEnv(tr)
	e.prov.fail(root)
	tr.Git("checkout", "-q", "-b", "side")
	tr.Write("secrets/key", "k\n")
	bad := tr.Attempt("f1", 1)
	tr.Git("checkout", "-q", "feature")
	tr.Write("README.md", "other\n")
	tr.Commit("docs")
	tr.Git("merge", "-q", "--no-ff", "-m", "merge side", bad)
	head := tr.Git("rev-parse", "HEAD")
	res := e.mustRun(head)
	if res.OK {
		t.Fatalf("result = %+v, want the fix commit behind the merge rejected", res)
	}
	if got := rules(verdict(t, res, bad).Reasons); !slices.Contains(got, policy.RuleProtectedFile) {
		t.Errorf("rules = %v, want protected_file", got)
	}
}

func TestPushedRulesAreIgnored(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, testConfig) // max_deleted_lines: 3
	tr.Git("checkout", "-q", "-b", "feature")
	tr.Write("regreen.yml", strings.Replace(testConfig, "max_deleted_lines: 3", "max_deleted_lines: 500", 1))
	tr.Write("src/a.go", "package src\n\nfunc A() {}\n")
	root := tr.Commit("feat: relax the rules")
	e := newTestEnv(tr)
	e.prov.fail(root)
	tr.Write("src/b.go", "package src\n")
	fix := tr.Attempt("f1", 1)
	res := e.mustRun(fix)
	if got := rules(verdict(t, res, fix).Reasons); !slices.Contains(got, policy.RuleMaxDeletedLines) {
		t.Errorf("rules = %v, want max_deleted_lines from the base rules", got)
	}
}

func TestFixCommitsWithoutBaseConfigIsAnError(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, "")
	tr.Failing("feature")
	tr.Write("src/a.go", "package src\n\nfunc A() { _ = 1 }\n")
	fix := tr.Attempt("f1", 1)
	e := newTestEnv(tr)
	_, err := e.run(fix)
	if err == nil || !strings.Contains(err.Error(), "there are regreen fix commits but no valid regreen.yml on the base branch") {
		t.Fatalf("err = %v", err)
	}
	if e.factoryN != 0 {
		t.Errorf("provider factory called %d times", e.factoryN)
	}
}

func TestInvalidBaseConfigIsAnError(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, "policy: [not a map\n")
	tr.Failing("feature")
	fix := tr.Attempt("f1", 1)
	_, err := newTestEnv(tr).run(fix)
	if err == nil || !strings.Contains(err.Error(), "no valid regreen.yml on the base branch") {
		t.Fatalf("err = %v", err)
	}
}

func TestProviderErrorsAreErrors(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	for _, mode := range []string{"factory", "status", "unscripted"} {
		tr := newTestRepo(t, testConfig)
		root := tr.Failing("feature")
		tr.Write("src/a.go", "package src\n\nfunc A() { _ = 1 }\n")
		fix := tr.Attempt("f1", 1)
		e := newTestEnv(tr)
		switch mode {
		case "factory":
			e.factoryEr = boom
		case "status":
			e.prov.fail(root)
			e.prov.statusErr = boom
		}
		res, err := e.run(fix)
		if err == nil {
			t.Fatalf("%s: result = %+v, want an error", mode, res)
		}
		if mode != "unscripted" && !errors.Is(err, boom) {
			t.Errorf("%s: err = %v, want boom", mode, err)
		}
	}
}

func TestEditScopeAnyStillNeedsAFailedRoot(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, testConfig+"  edit_scope: any\n")
	root := tr.Failing("feature")
	tr.Write("README.md", "changed\n")
	fix := tr.Attempt("f1", 1)
	e := newTestEnv(tr)
	e.prov.fail(root)
	if res := e.mustRun(fix); !res.OK {
		t.Fatalf("result = %+v, want OK", res)
	}
	// The status is asked; no failure log is read for the edit scope.
	if e.factoryN != 1 || e.prov.StatusCalls(root) != 1 || e.prov.logCalls != 0 {
		t.Errorf("factory %d, status calls %d, log calls %d", e.factoryN, e.prov.StatusCalls(root), e.prov.logCalls)
	}
}

func TestFixOnACommitThatDidNotFailIsRejected(t *testing.T) {
	t.Parallel()
	for _, scope := range []string{"", "  edit_scope: any\n"} {
		for _, st := range []ci.Status{ci.StatusSuccess, ci.StatusPending, ci.StatusNoRuns} {
			tr := newTestRepo(t, testConfig+scope)
			root := tr.Failing("feature")
			tr.Write("src/a.go", "package src\n\nfunc A() { _ = 1 }\n")
			fix := tr.Attempt("f1", 1)
			e := newTestEnv(tr)
			e.prov.setStatus(root, ci.CommitStatus{Status: st, Commit: root})
			res := e.mustRun(fix)
			v := verdict(t, res, fix)
			if res.OK || !slices.Equal(rules(v.Reasons), []string{RuleNotAFailure}) || v.Against != root {
				t.Errorf("scope %q, status %s: result = %+v", scope, st, res)
			}
			if e.prov.logCalls != 0 {
				t.Errorf("scope %q, status %s: %d log calls", scope, st, e.prov.logCalls)
			}
		}
	}
}

func TestStackedAttemptsWithoutFailedCIAreRejected(t *testing.T) {
	t.Parallel()
	// Three attempts of 180 lines each under a 200 limit: only the first
	// is built on a commit whose CI failed.
	tr := newTestRepo(t, strings.Replace(testConfig, "max_attempts: 2", "max_attempts: 3", 1))
	root := tr.Failing("feature")
	e := newTestEnv(tr)
	e.prov.fail(root)
	body := "package src\n\nfunc A() {}\n"
	var attempts []string
	for i := range 3 {
		for range 180 {
			body += "var _ = " + string(rune('1'+i)) + "\n"
		}
		tr.Write("src/a.go", body)
		attempts = append(attempts, tr.Attempt("f1", i+1))
	}
	e.prov.setStatus(attempts[0], ci.CommitStatus{Status: ci.StatusPending, Commit: attempts[0]})
	e.prov.setStatus(attempts[1], ci.CommitStatus{Status: ci.StatusNoRuns, Commit: attempts[1]})
	res := e.mustRun(attempts[2])
	if res.OK {
		t.Fatalf("result = %+v, want a rejection", res)
	}
	if got := verdict(t, res, attempts[0]).Reasons; len(got) != 0 {
		t.Errorf("first attempt reasons = %+v", got)
	}
	for _, c := range attempts[1:] {
		if got := rules(verdict(t, res, c).Reasons); !slices.Equal(got, []string{RuleNotAFailure}) {
			t.Errorf("rules of %s = %v, want %s", c, got, RuleNotAFailure)
		}
	}
}

func TestProviderAnsweringForAnotherCommitIsAnError(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, testConfig)
	root := tr.Failing("feature")
	tr.Write("src/a.go", "package src\n\nfunc A() { _ = 1 }\n")
	fix := tr.Attempt("f1", 1)
	e := newTestEnv(tr)
	e.prov.fail(root)
	st := e.prov.statuses[root]
	st.Commit = fix
	e.prov.setStatus(root, st)
	if res, err := e.run(fix); err == nil || !strings.Contains(err.Error(), "answered for commit") {
		t.Fatalf("result = %+v, err = %v; want an error", res, err)
	}
}

func TestEmptyAttemptOnItsOwnIsRejected(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, testConfig)
	root := tr.Failing("feature")
	e := newTestEnv(tr)
	e.prov.fail(root)
	empty := tr.Attempt("f1", 1)
	res := e.mustRun(empty)
	if got := rules(verdict(t, res, empty).Reasons); !slices.Equal(got, []string{policy.RuleEmptyDiff}) {
		t.Errorf("rules = %v, want empty_diff", got)
	}
}

func TestEmptyDiffCountsOnlyForAttempts(t *testing.T) {
	t.Parallel()
	// submit_fix judges the commits below its attempt without empty_diff
	// and the attempt's tree with it.
	for _, realAttempt := range []bool{false, true} {
		tr := newTestRepo(t, testConfig)
		root := tr.Failing("feature")
		e := newTestEnv(tr)
		e.prov.fail(root)
		tr.Write("src/a.go", "package src\n\nfunc A() { _ = 1 }\n")
		tr.Autofix("f1")
		tr.Write("src/a.go", "package src\n\nfunc A() {}\n")
		back := tr.Autofix("f1") // back to the root's tree
		if realAttempt {
			tr.Write("src/b.go", "package src\n\nvar one = 1\nvar two = 2\nvar three = 3\nvar four = 4\nvar five = 5 // x\n")
		}
		attempt := tr.Attempt("f1", 1)
		res := e.mustRun(attempt)
		if got := verdict(t, res, back).Reasons; len(got) != 0 {
			t.Errorf("real=%v: intermediate reasons = %+v, want none", realAttempt, got)
		}
		got := rules(verdict(t, res, attempt).Reasons)
		if realAttempt && (len(got) != 0 || !res.OK) {
			t.Errorf("real attempt: rules = %v, result %+v; want OK", got, res)
		}
		if !realAttempt && (!slices.Equal(got, []string{policy.RuleEmptyDiff}) || res.OK) {
			t.Errorf("empty attempt: rules = %v, want empty_diff", got)
		}
	}
}

func TestShallowCloneCutInsideChainIsAnError(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, testConfig)
	root := tr.Failing("feature")
	tr.Write("src/a.go", "package src\n\nfunc A() { _ = 1 }\n")
	first := tr.Attempt("f1", 1)
	// The first attempt reaches main, so the base branch ends inside the chain.
	tr.Git("push", "-q", "origin", first+":refs/heads/main")
	tr.Write("src/a.go", "package src\n\nfunc A() { _ = 2 }\n")
	second := tr.Attempt("f1", 2)
	tr.Git("push", "-q", "origin", second+":refs/heads/feature")

	clone := filepath.Join(t.TempDir(), "clone")
	runGit(t, tr.Dir, "", "-c", "core.sshCommand="+sshCommand(tr.remotes), "-c", "ssh.variant=simple",
		"clone", "-q", "--depth", "1", "--branch", "main", testRemoteURL, clone)
	configureRepo(t, clone, tr.remotes)
	runGit(t, clone, "", "fetch", "-q", "origin", "feature")
	e := newTestEnv(tr)
	e.prov.fail(root)
	_, err := Run(context.Background(), e.options(tr.open(clone)), Request{Head: second})
	if err == nil || !strings.Contains(err.Error(), "fetch-depth: 0") {
		t.Fatalf("err = %v, want a request for full history", err)
	}
}

func TestShallowCutInsideTheRangeIsAnError(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, testConfig)
	root := tr.Failing("feature")
	tr.Git("checkout", "-q", "-b", "side")
	tr.Write("secrets/key", "k\n")
	tr.Attempt("f1", 1) // hidden below the cut
	tr.Write("README.md", "side\n")
	cut := tr.Commit("docs: side")
	tr.Git("checkout", "-q", "feature")
	tr.Git("merge", "-q", "--no-ff", "-m", "merge side", "side")
	head := tr.Git("rev-parse", "HEAD")
	// A shallow boundary at cut hides the fix commit below it.
	gitDir := tr.Git("rev-parse", "--absolute-git-dir")
	if err := os.WriteFile(filepath.Join(gitDir, "shallow"), []byte(cut+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e := newTestEnv(tr)
	e.prov.fail(root)
	_, err := e.run(head)
	if err == nil || !strings.Contains(err.Error(), "fetch-depth: 0") {
		t.Fatalf("err = %v, want a request for full history", err)
	}
}

func TestStackedRangeJudgesEveryFixCommit(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, testConfig)
	root1 := tr.Failing("feature")
	e := newTestEnv(tr)
	e.prov.fail(root1)
	tr.Write("src/a.go", "package src\n\nfunc A() { _ = 1 }\n")
	a1 := tr.Attempt("f1", 1)
	tr.Write("src/a.go", "package src\n\nfunc A() { _ = 1 }\n\nfunc B() {}\n")
	// An ordinary commit on top of fix commits starts a new chain.
	root2 := tr.Commit("feat: more")
	e.prov.fail(root2)
	tr.Write("secrets/key", "k\n")
	a2 := tr.Attempt("f2", 1)
	e.prov.fail(a2)
	tr.Remove("secrets/key")
	tr.Write("src/a.go", "package src\n\nfunc A() { _ = 1 }\n\nfunc B() { _ = 2 }\n")
	a3 := tr.Attempt("f2", 2)
	// main moves on, so the merge base is far below its tip.
	tr.Git("checkout", "-q", "main")
	tr.Write("README.md", "main moved\n")
	tr.Commit("docs: main")
	tr.Git("push", "-q", "origin", "main")

	res := e.mustRun(a3)
	if res.OK {
		t.Fatalf("result = %+v, want a rejection of %s", res, a2)
	}
	var got []string
	for _, v := range res.FixCommits {
		got = append(got, v.Commit)
	}
	if !slices.Equal(got, []string{a1, a2, a3}) {
		t.Fatalf("fix commits = %v, want %v", got, []string{a1, a2, a3})
	}
	if v := verdict(t, res, a2); v.Against != root2 || v.Attempt != 1 || !slices.Contains(rules(v.Reasons), policy.RuleProtectedFile) {
		t.Errorf("a2 verdict = %+v", v)
	}
	if v := verdict(t, res, a3); v.Against != a2 || v.Attempt != 2 {
		t.Errorf("a3 verdict = %+v", v)
	}
	if len(verdict(t, res, a1).Reasons) != 0 {
		t.Errorf("a1 verdict = %+v", verdict(t, res, a1))
	}
	if e.factoryN != 1 || e.prov.StatusCalls(root1) != 1 || e.prov.StatusCalls(root2) != 1 {
		t.Errorf("factory %d, status calls %d %d", e.factoryN, e.prov.StatusCalls(root1), e.prov.StatusCalls(root2))
	}
	// The CI repository is resolved once, however many roots are asked about.
	if e.ciRepoN != 1 {
		t.Errorf("CI repository resolved %d times, want 1", e.ciRepoN)
	}
}

// The CI repository is resolved only when a fix commit has to be judged, so
// a remote whose URL names no CI repository (a path, file://) does not stop
// an ordinary push.
func TestCIRepoIsResolvedLazily(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, testConfig)
	tr.Failing("feature")
	e := newTestEnv(tr)
	e.ciRepoErr = errors.New("no CI repository in this URL")
	if res := e.mustRun(tr.Git("rev-parse", "HEAD")); !res.OK || e.ciRepoN != 0 {
		t.Fatalf("ordinary push: result %+v, CI repository resolved %d times; want a pass without it", res, e.ciRepoN)
	}

	root := tr.Git("rev-parse", "HEAD")
	e.prov.fail(root)
	tr.Write("src/a.go", "package src\n\nfunc A() { _ = 1 }\n")
	fix := tr.Attempt("f1", 1)
	if res, err := e.run(fix); !errors.Is(err, e.ciRepoErr) {
		t.Fatalf("fix commit: result %+v, err %v; want the CI repository error", res, err)
	}

	// No way to name the CI repository at all is an error too, never a pass.
	o := e.options(tr.Repo)
	o.CIRepo = nil
	if res, err := Run(context.Background(), o, Request{Head: fix}); err == nil {
		t.Fatalf("no CIRepo: result %+v, want an error", res)
	}
}

func TestReplaceRefDoesNotHideAFixCommit(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, testConfig)
	root := tr.Failing("feature")
	e := newTestEnv(tr)
	e.prov.fail(root)
	tr.Write("secrets/key", "k\n")
	bad := tr.Attempt("f1", 1)
	// An ordinary commit with the clean tree stands in for bad.
	innocent := tr.Git("commit-tree", root+"^{tree}", "-p", root, "-m", "innocent")
	tr.Git("replace", bad, innocent)
	tr.Git("config", "core.useReplaceRefs", "true")
	res := e.mustRun(bad)
	if res.OK || !slices.Contains(rules(verdict(t, res, bad).Reasons), policy.RuleProtectedFile) {
		t.Fatalf("result = %+v, want %s rejected", res, bad)
	}
}

func TestRequestValidation(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, testConfig)
	head := tr.Git("rev-parse", "HEAD")
	e := newTestEnv(tr)
	for _, req := range []Request{
		{Head: "HEAD"},
		{Head: ""},
		{Head: strings.Repeat("a", 40)},
		{Head: head, Base: "main"},
		{Head: head, Base: strings.Repeat("b", 40)},
	} {
		if _, err := Run(context.Background(), e.options(tr.Repo), req); err == nil {
			t.Errorf("Run(%+v) = nil error", req)
		}
	}
	// An explicit base is used as given, with no branch name.
	res, err := Run(context.Background(), e.options(tr.Repo), Request{Head: head, Base: head})
	if err != nil || !res.OK || res.BaseBranch != "" || res.Base != head {
		t.Errorf("explicit base: %+v, %v", res, err)
	}
}

func TestCrissCrossDoesNotJudgeFixCommitsOnTheBase(t *testing.T) {
	t.Parallel()
	// main and feature each merged the other, so they have two merge bases.
	// The fix chain is already on main; nothing about it is scripted.
	tr := newTestRepo(t, testConfig)
	tr.Failing("feature")
	tr.Write("src/a.go", "package src\n\nfunc A() { _ = 1 }\n")
	a1 := tr.Attempt("f1", 1)
	tr.Git("checkout", "-q", "main")
	// x is dated after a1, so git merge-base prefers x over a1 and a range
	// from it would bring the fix chain back in.
	cmd := exec.Command("git", "commit", "-q", "--allow-empty", "-m", "docs: main side")
	cmd.Dir = tr.Dir
	cmd.Env = append(os.Environ(), "GIT_COMMITTER_DATE=2099-01-01 00:00:00 +0000")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("commit x: %v\n%s", err, out)
	}
	x := tr.Git("rev-parse", "HEAD")
	tr.Git("merge", "-q", "--no-ff", "-m", "merge feature", a1)
	tr.Git("push", "-q", "origin", "main")
	tr.Git("checkout", "-q", "feature")
	tr.Git("merge", "-q", "--no-ff", "-m", "merge main side", x)
	tr.Write("src/b.go", "package src\n")
	head := tr.Commit("feat: y")
	if bases := strings.Fields(tr.Git("merge-base", "--all", "main", head)); len(bases) != 2 {
		t.Fatalf("merge bases = %v, want two", bases)
	}
	if mb := tr.Git("merge-base", "main", head); mb != x {
		t.Fatalf("merge-base = %s, want x %s (the case where it matters)", mb, x)
	}
	e := newTestEnv(tr)
	res := e.mustRun(head)
	if !res.OK || len(res.FixCommits) != 0 || e.factoryN != 0 {
		t.Fatalf("result = %+v, factory %d; want OK with no fix commits", res, e.factoryN)
	}
}

func TestRangeOverTheCapIsAnError(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, testConfig)
	var in strings.Builder
	for i := range maxRangeCommits + 1 {
		in.WriteString("commit refs/heads/big\ncommitter t <t@example.invalid> 0 +0000\ndata 1\nx\n")
		if i == 0 {
			in.WriteString("from " + tr.Git("rev-parse", "main") + "\n")
		}
		in.WriteString("\n")
	}
	runGit(t, tr.Dir, in.String(), "fast-import", "--quiet")
	head := tr.Git("rev-parse", "big")
	e := newTestEnv(tr)
	if res, err := e.run(head); err == nil {
		t.Fatalf("result = %+v, want an error", res)
	}
	// One commit fewer is fine.
	if res, err := e.run(tr.Git("rev-parse", "big~1")); err != nil || !res.OK {
		t.Fatalf("at the cap: %+v, %v", res, err)
	}
}

func TestUnrelatedHistoryIsAnError(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, testConfig)
	orphan := tr.Git("commit-tree", "main^{tree}", "-m", "orphan")
	if res, err := newTestEnv(tr).run(orphan); err == nil || !strings.Contains(err.Error(), "merge base") {
		t.Fatalf("result = %+v, err = %v; want a merge base error", res, err)
	}
}

func TestInvalidBaseConfigIsNotReadWithoutFixCommits(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, "policy: [not a map\n")
	head := tr.Failing("feature")
	e := newTestEnv(tr)
	if res := e.mustRun(head); !res.OK || e.factoryN != 0 {
		t.Fatalf("result = %+v, factory %d; want OK", res, e.factoryN)
	}
}
