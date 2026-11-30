package verify

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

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
	tr.Attempt("f1", 1)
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

func TestEditScopeAnyNeedsNoProvider(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, testConfig+"  edit_scope: any\n")
	tr.Failing("feature")
	tr.Write("README.md", "changed\n")
	fix := tr.Attempt("f1", 1)
	e := newTestEnv(tr)
	if res := e.mustRun(fix); !res.OK {
		t.Fatalf("result = %+v, want OK", res)
	}
	if e.factoryN != 0 {
		t.Errorf("provider factory called %d times, want 0", e.factoryN)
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

func TestEmptyAttemptAfterFixesThatCancelOutIsRejected(t *testing.T) {
	t.Parallel()
	// submit_fix judges the final tree against the failing commit, so an
	// attempt that leaves the tree as it was is an empty diff there too.
	tr := newTestRepo(t, testConfig)
	root := tr.Failing("feature")
	e := newTestEnv(tr)
	e.prov.fail(root)
	tr.Write("src/a.go", "package src\n\nfunc A() { _ = 1 }\n")
	tr.Autofix("f1")
	tr.Write("src/a.go", "package src\n\nfunc A() {}\n")
	back := tr.Autofix("f1")
	empty := tr.Attempt("f1", 1)
	res := e.mustRun(empty)
	if res.OK {
		t.Fatalf("result = %+v, want a rejection", res)
	}
	for _, c := range []string{back, empty} {
		if got := rules(verdict(t, res, c).Reasons); !slices.Equal(got, []string{policy.RuleEmptyDiff}) {
			t.Errorf("rules of %s = %v, want empty_diff", c, got)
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
