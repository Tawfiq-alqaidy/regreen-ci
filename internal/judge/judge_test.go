package judge

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Tawfiq-alqaidy/regreen-ci/internal/ci"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/config"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/policy"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/vcs"
)

// TestMain points git at an empty global and system configuration so no
// test reads the developer's own git settings.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "judge-gitconfig")
	if err != nil {
		panic(err)
	}
	empty := filepath.Join(dir, "empty")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		panic(err)
	}
	_ = os.Setenv("GIT_CONFIG_GLOBAL", empty)
	_ = os.Setenv("GIT_CONFIG_SYSTEM", empty)
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// testRepo is a working tree with one commit on main.
type testRepo struct {
	t    *testing.T
	Dir  string
	Repo *vcs.Repo
	Base string // the first commit
}

// git runs git in the working tree with stdin and returns trimmed stdout.
func (tr *testRepo) git(stdin string, args ...string) string {
	tr.t.Helper()
	cmd := exec.Command("git", args...) //nolint:gosec // G204: test helper running git with test-chosen arguments
	cmd.Dir = tr.Dir
	cmd.Stdin = strings.NewReader(stdin)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		tr.t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
	}
	return strings.TrimSpace(string(out))
}

// newTestRepo creates a repository whose first commit holds src/a.go,
// src/b.go and README.md, with a repository-local identity.
func newTestRepo(t *testing.T) *testRepo {
	t.Helper()
	tr := &testRepo{t: t, Dir: t.TempDir()}
	tr.git("", "init", "-q", "-b", "main")
	for _, kv := range [][2]string{
		{"user.name", "test"},
		{"user.email", "test@example.invalid"},
		{"commit.gpgsign", "false"},
	} {
		tr.git("", "config", kv[0], kv[1])
	}
	tr.write("README.md", "hello\n")
	tr.write("src/a.go", "package src\n")
	tr.write("src/b.go", "package src\n\nvar one = 1\nvar two = 2\nvar three = 3\n")
	tr.Base = tr.commit("initial")
	repo, err := vcs.Open(context.Background(), tr.Dir)
	if err != nil {
		t.Fatal(err)
	}
	tr.Repo = repo
	return tr
}

// write writes a file relative to the working tree.
func (tr *testRepo) write(rel, content string) {
	tr.t.Helper()
	p := filepath.Join(tr.Dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		tr.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		tr.t.Fatal(err)
	}
}

// commit stages everything and commits it; it returns the new hash.
func (tr *testRepo) commit(msg string) string {
	tr.t.Helper()
	tr.git("", "add", "-A")
	tr.git("", "commit", "-q", "--allow-empty", "-m", msg)
	return tr.git("", "rev-parse", "HEAD")
}

// treeWith returns a tree holding the base tree's entries plus entries, each
// a line of git mktree input without the object ("<mode> <path>"); every
// added entry points at a blob holding "x\n". mktree builds trees git's
// porcelain cannot, such as a symlink on any OS or a path given twice.
func (tr *testRepo) treeWith(entries ...string) string {
	tr.t.Helper()
	blob := tr.git("x\n", "hash-object", "-w", "--stdin")
	var in strings.Builder
	in.WriteString(tr.git("", "ls-tree", tr.Base) + "\n")
	for _, e := range entries {
		mode, path, _ := strings.Cut(e, " ")
		fmt.Fprintf(&in, "%s blob %s\t%s\n", mode, blob, path)
	}
	// ls-tree without -r lists src as one subtree entry, which mktree takes
	// as it is.
	return tr.git(in.String(), "mktree")
}

// rules returns the default rules with edit_scope any, so a test sees only
// the rule it is about.
func rules() policy.Rules {
	r := policy.DefaultRules()
	r.EditScope = policy.ScopeAny
	return r
}

// ruleNames lists the Rule of each reason.
func ruleNames(reasons []Reason) []string {
	out := make([]string, len(reasons))
	for i, r := range reasons {
		out[i] = r.Rule
	}
	return out
}

func TestTreeAllowsACleanFix(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t)
	tr.write("src/a.go", "package src\n\nfunc A() {}\n")
	fix := tr.commit("fix")
	r := policy.DefaultRules() // files_in_errors: src/a.go is named
	reasons, err := Tree(context.Background(), tr.Repo, tr.Base, fix, r, []string{"src/a.go"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if reasons == nil || len(reasons) != 0 {
		t.Fatalf("reasons = %#v, want an empty, non-nil list", reasons)
	}
}

// Each rule class the policy has, reached through a real git diff, comes
// back as its reason.
func TestTreeReportsEachRule(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("line\n", 201)
	cases := []struct {
		name       string
		change     func(tr *testRepo) string // returns the tree or commit to judge
		rules      func(r *policy.Rules)
		errorFiles []string
		attempts   int
		want       string
	}{
		{name: "empty diff", change: func(tr *testRepo) string { return tr.commit("nothing") }, want: policy.RuleEmptyDiff},
		{name: "always protected", change: func(tr *testRepo) string {
			tr.write(".github/workflows/ci.yml", "on: push\n")
			return tr.commit("ci")
		}, want: policy.RuleProtectedFile},
		{name: "protected by the config", change: func(tr *testRepo) string {
			tr.write("README.md", "changed\n")
			return tr.commit("readme")
		}, rules: func(r *policy.Rules) { r.ProtectedFiles = []string{"README.md"} }, want: policy.RuleProtectedFile},
		{name: "edit scope", change: func(tr *testRepo) string {
			tr.write("src/b.go", "package src\n\nvar one = 1\nvar two = 2\nvar three = 3\nvar four = 4\n")
			return tr.commit("b")
		}, rules: func(r *policy.Rules) { r.EditScope = policy.ScopeFilesInErrors }, errorFiles: []string{"src/a.go"}, want: policy.RuleEditScope},
		{name: "binary", change: func(tr *testRepo) string {
			tr.write("src/a.bin", "\x00\x01\x02")
			return tr.commit("bin")
		}, want: policy.RuleBinaryFile},
		{name: "symlink", change: func(tr *testRepo) string { return tr.treeWith("120000 link") }, want: policy.RuleSpecialFile},
		{name: "executable", change: func(tr *testRepo) string { return tr.treeWith("100755 run.sh") }, want: policy.RuleSpecialFile},
		{name: "forbidden pattern", change: func(tr *testRepo) string {
			tr.write("src/a.go", "package src\n\n//nolint\n")
			return tr.commit("nolint")
		}, rules: func(r *policy.Rules) { r.ForbiddenPatterns = []string{"//nolint"} }, want: policy.RuleForbiddenPattern},
		{name: "max changed lines", change: func(tr *testRepo) string {
			tr.write("src/a.go", "package src\n"+long)
			return tr.commit("long")
		}, want: policy.RuleMaxChangedLines},
		{name: "max deleted lines", change: func(tr *testRepo) string {
			tr.write("src/b.go", "package src\n")
			return tr.commit("delete")
		}, rules: func(r *policy.Rules) { r.MaxDeletedLines = 1 }, want: policy.RuleMaxDeletedLines},
		{name: "max attempts", change: func(tr *testRepo) string {
			tr.write("src/a.go", "package src\n\nfunc A() {}\n")
			return tr.commit("fix")
		}, attempts: 2, want: policy.RuleMaxAttempts},
		{name: "invalid rules", change: func(tr *testRepo) string {
			tr.write("src/a.go", "package src\n\nfunc A() {}\n")
			return tr.commit("fix")
		}, rules: func(r *policy.Rules) { r.EditScope = "everything" }, want: policy.RuleInvalidRules},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tr := newTestRepo(t)
			head := tc.change(tr)
			r := rules()
			if tc.rules != nil {
				tc.rules(&r)
			}
			reasons, err := Tree(context.Background(), tr.Repo, tr.Base, head, r, tc.errorFiles, tc.attempts)
			if err != nil {
				t.Fatal(err)
			}
			if got := ruleNames(reasons); !slices.Equal(got, []string{tc.want}) {
				t.Fatalf("rules = %q, want [%q]; reasons %+v", got, tc.want, reasons)
			}
		})
	}
}

// A diff over vcs.MaxDiffBytes is an invalid_diff reason, not an error.
func TestTreeOversizedDiffIsInvalid(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t)
	tr.write("big.txt", strings.Repeat("0123456789abcdef\n", vcs.MaxDiffBytes/17+10))
	big := tr.commit("big")
	reasons, err := Tree(context.Background(), tr.Repo, tr.Base, big, rules(), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := []Reason{{Rule: policy.RuleInvalidDiff, Message: fmt.Sprintf("the diff is larger than %d bytes", vcs.MaxDiffBytes)}}
	if !slices.Equal(reasons, want) {
		t.Fatalf("reasons = %+v, want %+v", reasons, want)
	}
}

// A diff the parser refuses is an invalid_diff reason carrying the parser's
// error. A tree naming one path twice makes git print two sections for it,
// which the parser refuses.
func TestTreeUnparsableDiffIsInvalid(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t)
	tree := tr.treeWith("100644 twice.txt", "100644 twice.txt")
	reasons, err := Tree(context.Background(), tr.Repo, tr.Base, tree, rules(), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(reasons) != 1 || reasons[0].Rule != policy.RuleInvalidDiff || !strings.HasPrefix(reasons[0].Message, "parse diff: ") {
		t.Fatalf("reasons = %+v, want one invalid_diff from the parser", reasons)
	}
}

// An object that is not there is an error, not a reason: regreen could not
// judge at all.
func TestTreeDiffErrorIsAnError(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t)
	missing := strings.Repeat("0", len(tr.Base))
	if _, err := Tree(context.Background(), tr.Repo, tr.Base, missing, rules(), nil, 0); err == nil || !strings.HasPrefix(err.Error(), "diff the fix: ") {
		t.Fatalf("err = %v", err)
	}
}

// fakeProvider answers CommitStatus with status (or statusErr) and
// FailureLog from logs (or logErrs); it counts the CommitStatus calls.
type fakeProvider struct {
	status      ci.CommitStatus
	statusErr   error
	logs        map[string]ci.StepLog
	logErrs     map[string]error
	statusCalls int
}

func (p *fakeProvider) Name() string { return "fake" }

func (p *fakeProvider) CommitStatus(_ context.Context, _ ci.Repo, _ string) (ci.CommitStatus, error) {
	p.statusCalls++
	return p.status, p.statusErr
}

func (p *fakeProvider) FailureLog(_ context.Context, _ ci.Repo, id string) (ci.StepLog, error) {
	if err := p.logErrs[id]; err != nil {
		return ci.StepLog{}, err
	}
	sl, ok := p.logs[id]
	if !ok {
		return ci.StepLog{}, fmt.Errorf("fake: %q does not name a failed step", id)
	}
	return sl, nil
}

const root = "1111111111111111111111111111111111111111"

var (
	ciRepo = ci.Repo{Host: "github.com", Owner: "owner", Name: "repo"}
	known  = map[string]struct{}{"src/a.go": {}, "src/b.go": {}, "src/c.go": {}}
	checks = []config.Check{{Name: "lint", Run: "lint"}}
)

// failingProvider fails root with one step per log, each log naming files.
func failingProvider(logs ...string) *fakeProvider {
	p := &fakeProvider{
		status:  ci.CommitStatus{Status: ci.StatusFailure, Commit: root},
		logs:    map[string]ci.StepLog{},
		logErrs: map[string]error{},
	}
	for i, text := range logs {
		step := ci.FailedStep{ID: fmt.Sprintf("step-%d", i), Job: "lint", Step: "lint"}
		p.status.Failed = append(p.status.Failed, step)
		p.logs[step.ID] = ci.StepLog{Step: step, Commit: root, Log: text}
	}
	return p
}

func TestErrorFilesUnionsEveryFailedStep(t *testing.T) {
	t.Parallel()
	p := failingProvider("src/b.go:1:1: bad\nsrc/a.go:2:1: bad\n", "src/a.go:3:1: bad\nsrc/c.go:1:1: bad\nnot/known.go:1:1: bad\n")
	files, err := ErrorFiles(context.Background(), p, ciRepo, root, nil, checks, known)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"src/a.go", "src/b.go", "src/c.go"}; !slices.Equal(files, want) {
		t.Fatalf("files = %q, want %q", files, want)
	}
	if p.statusCalls != 1 {
		t.Fatalf("CommitStatus called %d times, want 1", p.statusCalls)
	}
}

// A status the caller already has is used as given: the provider is not
// asked, so a cached status of a commit WaitForCI saw costs no call.
func TestErrorFilesUsesTheGivenStatus(t *testing.T) {
	t.Parallel()
	p := failingProvider("src/a.go:1:1: bad\n")
	given := p.status
	p.status, p.statusErr = ci.CommitStatus{}, errors.New("must not be called")
	files, err := ErrorFiles(context.Background(), p, ciRepo, root, &given, checks, known)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(files, []string{"src/a.go"}) || p.statusCalls != 0 {
		t.Fatalf("files = %q, CommitStatus calls = %d", files, p.statusCalls)
	}
}

func TestErrorFilesRefuses(t *testing.T) {
	t.Parallel()
	other := "2222222222222222222222222222222222222222"
	cases := []struct {
		name   string
		setup  func(p *fakeProvider)
		status func(p *fakeProvider) *ci.CommitStatus
		want   string
	}{
		{name: "passing root", setup: func(p *fakeProvider) {
			p.status = ci.CommitStatus{Status: ci.StatusSuccess, Commit: root}
		}, want: `CI on the original commit ` + root + ` is "success", not a failure; cannot tell which files a fix may edit`},
		{name: "given passing status", status: func(*fakeProvider) *ci.CommitStatus {
			return &ci.CommitStatus{Status: ci.StatusSuccess, Commit: root}
		}, want: `CI on the original commit ` + root + ` is "success", not a failure; cannot tell which files a fix may edit`},
		{name: "failure without steps", setup: func(p *fakeProvider) { p.status.Failed = nil },
			want: "CI on the original commit " + root + " failed without naming a failed step; cannot tell which files a fix may edit"},
		{name: "status error", setup: func(p *fakeProvider) { p.statusErr = errors.New("boom") },
			want: "read the CI status of the original commit " + root + ": boom"},
		{name: "status of another commit", setup: func(p *fakeProvider) { p.status.Commit = other },
			want: `the provider answered for commit "` + other + `", not ` + root},
		{name: "given status of another commit", status: func(p *fakeProvider) *ci.CommitStatus {
			st := p.status
			st.Commit = other
			return &st
		}, want: `the provider answered for commit "` + other + `", not ` + root},
		{name: "log error", setup: func(p *fakeProvider) { p.logErrs["step-1"] = errors.New("boom") },
			want: "read a failed step of the original commit " + root + ": boom"},
		{name: "step of another commit", setup: func(p *fakeProvider) {
			sl := p.logs["step-1"]
			sl.Commit = other
			p.logs["step-1"] = sl
		}, want: "a failed step of " + root + ` resolves to commit "` + other + `"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := failingProvider("src/a.go:1:1: bad\n", "src/b.go:1:1: bad\n")
			if tc.setup != nil {
				tc.setup(p)
			}
			var st *ci.CommitStatus
			if tc.status != nil {
				st = tc.status(p)
			}
			files, err := ErrorFiles(context.Background(), p, ciRepo, root, st, checks, known)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("files %q, err = %v, want %q", files, err, tc.want)
			}
		})
	}
}

// A step log with no commit is the provider not knowing it, not a mismatch.
func TestErrorFilesAcceptsAStepWithoutCommit(t *testing.T) {
	t.Parallel()
	p := failingProvider("src/a.go:1:1: bad\n")
	sl := p.logs["step-0"]
	sl.Commit = ""
	p.logs["step-0"] = sl
	files, err := ErrorFiles(context.Background(), p, ciRepo, root, nil, checks, known)
	if err != nil || !slices.Equal(files, []string{"src/a.go"}) {
		t.Fatalf("files = %q, err = %v", files, err)
	}
}
