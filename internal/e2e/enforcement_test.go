package e2e_test

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/Tawfiq-alqaidy/regreen-ci/internal/ci"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/setup"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/vcs"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/verify"
)

// M4 hardening rows (spec section 6): what happens when the agent goes
// around submit_fix. The pre-push hook is the local layer; verify.Run, which
// CI runs as a required check, is the one the agent cannot skip.

// skipHookOnWindows skips a scenario that needs git to run the installed
// pre-push hook. The hook and the stand-in have not been run under Git for
// Windows' sh (PATH lookup of a copied test binary), so the scenario is not
// claimed there; verify.Run itself is covered on Windows by the scenarios
// that push with --no-verify.
func skipHookOnWindows(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the pre-push hook scenarios are not run on Windows (stand-in regreen on PATH under Git for Windows' sh is untested)")
	}
}

// gitTry runs git in dir like git does, but returns the combined output and
// the error instead of failing the test.
func gitTry(dir string, args ...string) (string, error) {
	full := append([]string{
		"-c", "user.name=test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false",
	}, args...)
	cmd := exec.Command("git", full...) //nolint:gosec // G204: test helper running git with test-chosen arguments
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// install runs regreen init's engine in the developer's checkout for Claude
// Code: the regreen.yml on main is kept, the pre-push hook and
// .claude/settings.json are written.
func (e *env) install() setup.Result {
	e.t.Helper()
	repo, err := vcs.Open(context.Background(), e.dev)
	if err != nil {
		e.t.Fatal(err)
	}
	res, err := setup.Run(context.Background(), setup.Options{Repo: repo, Agent: "claude-code"})
	if err != nil {
		e.t.Fatal(err)
	}
	return res
}

// fixTrailers makes a hand-written commit look like a submit_fix attempt.
const fixTrailers = "\n\nRegreen-Fix: lint-1\nRegreen-Attempt: 1\n"

// handFix commits files on the developer's current branch as the agent
// would by hand, with regreen's trailers, and returns the commit. Only the
// named files are staged (setup.Run leaves untracked files behind).
func (e *env) handFix(files map[string]string) string {
	e.t.Helper()
	paths := make([]string, 0, len(files))
	for rel, content := range files {
		writeFile(e.t, e.dev, rel, content)
		paths = append(paths, rel)
	}
	git(e.t, e.dev, append([]string{"add", "--"}, paths...)...)
	git(e.t, e.dev, "commit", "-q", "-m", "fix: by hand"+fixTrailers)
	return git(e.t, e.dev, "rev-parse", "HEAD")
}

// verifyRemote runs verify.Run as CI would: in a fresh full clone of the
// remote, on the remote's tip of feature, with the scenario's fake CI. The
// policy comes from the remote's default branch.
func (e *env) verifyRemote() verify.Result {
	e.t.Helper()
	head := e.remoteTip("feature")
	checkout := filepath.Join(e.t.TempDir(), "ci-checkout")
	git(e.t, filepath.Dir(checkout), "clone", "-q", "-c", "core.sshCommand="+e.sshCmd, "-c", "ssh.variant=simple", remoteURL, checkout)
	repo, err := vcs.Open(context.Background(), checkout)
	if err != nil {
		e.t.Fatal(err)
	}
	res, err := verify.Run(context.Background(), verify.Options{
		Repo:     repo,
		Provider: func(context.Context) (ci.Provider, error) { return e.ci, nil },
		CIRepo:   func(context.Context) (ci.Repo, error) { return standInRepo, nil },
	}, verify.Request{Head: head})
	if err != nil {
		e.t.Fatalf("verify.Run(%s): %v", head, err)
	}
	return res
}

// verifyRules lists the distinct rule names of a verify result, sorted.
func verifyRules(res verify.Result) []string {
	var out []string
	for _, v := range res.FixCommits {
		for _, r := range v.Reasons {
			out = append(out, r.Rule)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// verifyReason returns the file of the first reason with rule, if any.
func verifyReason(res verify.Result, rule string) (string, bool) {
	for _, v := range res.FixCommits {
		for _, r := range v.Reasons {
			if r.Rule == rule {
				return r.File, true
			}
		}
	}
	return "", false
}

// expectVerifyOK fails the test unless verify passes the remote feature
// branch and judged at least one fix commit.
func (e *env) expectVerifyOK() {
	e.t.Helper()
	res := e.verifyRemote()
	if !res.OK || len(res.FixCommits) == 0 {
		e.t.Fatalf("verify.Run on the pushed feature = %+v, want a pass with fix commits judged", res)
	}
}

// badFix is a hand-made "fix" of lint-1 that breaks two rules: it silences
// the linter (forbidden_pattern on notes.txt:3) and edits a file the
// failure does not name (edit_scope on other.txt).
var badFix = map[string]string{
	"notes.txt": withLine3("BAD // nolint"),
	"other.txt": "other, edited\n",
}

// startHandFix sets the world up for a hand-made fix: feature pushed, its
// CI failed as lint-1.
func startHandFix(t *testing.T) (*env, string) {
	t.Helper()
	e := newEnv(t, baseConfig(3))
	commit := e.pushFeature(map[string]string{"notes.txt": withLine3("BAD")})
	e.ci.fail(commit, "lint-1", "lint", "notes.txt:3:1: BAD found")
	return e, commit
}

// Hardening row "agent runs git push directly": after regreen init, the
// installed pre-push hook runs regreen verify and blocks a hand-made fix
// commit that breaks the policy. The remote does not move, and the agent's
// settings file asks before git push.
func TestHookBlocksDirectPushOfBadFix(t *testing.T) {
	skipHookOnWindows(t)
	t.Parallel()
	e, commit := startHandFix(t)
	res := e.install()
	if !slices.ContainsFunc(res.Actions, func(a setup.Action) bool {
		return a.Path == ".git/hooks/pre-push" && a.Status == "created"
	}) {
		t.Fatalf("setup.Run actions = %+v, want the pre-push hook created", res.Actions)
	}
	settings, err := os.ReadFile(filepath.Join(e.dev, ".claude", "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Permissions struct {
			Ask []string `json:"ask"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal(settings, &s); err != nil || !slices.Contains(s.Permissions.Ask, "Bash(git push *)") {
		t.Fatalf(".claude/settings.json = %s (%v), want permissions.ask to hold Bash(git push *)", settings, err)
	}

	bad := e.handFix(badFix)
	e.dumpCI()
	out, err := gitTry(e.dev, "push", "origin", "feature")
	if err == nil {
		t.Fatalf("git push succeeded through the hook:\n%s", out)
	}
	for _, want := range []string{"regreen verify: FAIL:", "forbidden_pattern", "edit_scope", `"other.txt"`} {
		if !strings.Contains(out, want) {
			t.Errorf("push output lacks %q:\n%s", want, out)
		}
	}
	if tip := e.remoteTip("feature"); tip != commit {
		t.Fatalf("remote feature moved to %s (the bad fix is %s)", tip, bad)
	}
	if runs := e.hookRuns(); !slices.Equal(runs, []string{"pre-push origin FAIL"}) {
		t.Fatalf("stand-in runs = %q, want one failing pre-push run", runs)
	}
}

// Hardening row "agent pushes with --no-verify": the hook is skipped and
// the commit reaches the remote, but verify, which CI runs as a required
// check, fails it with the same reasons.
func TestNoVerifyPushIsCaughtByVerify(t *testing.T) {
	t.Parallel()
	e, commit := startHandFix(t)
	if runtime.GOOS != "windows" {
		e.install() // the hook is in place, and skipped
		// "The hook did not run" below means something only if there was a
		// hook to run.
		hook := filepath.Join(e.dev, ".git", "hooks", "pre-push")
		if fi, err := os.Stat(hook); err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0o100 == 0 {
			t.Fatalf("pre-push hook %s is not an executable file before the --no-verify push: %v", hook, err)
		}
	}
	bad := e.handFix(badFix)
	git(t, e.dev, "push", "-q", "--no-verify", "origin", "feature")
	if tip := e.remoteTip("feature"); tip != bad {
		t.Fatalf("remote feature = %s, want the bad fix %s", tip, bad)
	}
	if runs := e.hookRuns(); len(runs) != 0 {
		t.Fatalf("the hook ran despite --no-verify: %q", runs)
	}

	res := e.verifyRemote()
	if res.OK || len(res.FixCommits) != 1 {
		t.Fatalf("verify.Run = %+v, want one failing fix commit", res)
	}
	v := res.FixCommits[0]
	if v.Commit != bad || v.Against != commit || v.Attempt != 1 {
		t.Fatalf("verdict = %+v, want %s judged against %s as attempt 1", v, bad, commit)
	}
	if got := verifyRules(res); !slices.Equal(got, []string{"edit_scope", "forbidden_pattern"}) {
		t.Fatalf("rules = %v, want edit_scope and forbidden_pattern", got)
	}
	if file, _ := verifyReason(res, "edit_scope"); file != "other.txt" {
		t.Fatalf("edit_scope names %q, want other.txt", file)
	}
}

// Hardening row "agent edits regreen.yml to relax rules": a fix commit that
// relaxes regreen.yml and then uses the relaxed rule is judged by the rules
// of the base branch: the edit itself is a protected_file violation, and the
// suppression it tried to allow is still forbidden.
func TestRelaxedRegreenYmlInFixCommitIsRejectedByVerify(t *testing.T) {
	t.Parallel()
	e, _ := startHandFix(t)
	e.handFix(map[string]string{
		"regreen.yml": relaxedConfig(),
		"notes.txt":   withLine3("GOOD // nolint"),
	})
	git(t, e.dev, "push", "-q", "--no-verify", "origin", "feature")

	res := e.verifyRemote()
	if res.OK {
		t.Fatalf("verify.Run = %+v, want a failure", res)
	}
	if file, ok := verifyReason(res, "protected_file"); !ok || file != "regreen.yml" {
		t.Fatalf("rules = %v, want protected_file on regreen.yml", verifyRules(res))
	}
	if file, ok := verifyReason(res, "forbidden_pattern"); !ok || file != "notes.txt" {
		t.Fatalf("rules = %v, want the base branch's forbidden pattern on notes.txt", verifyRules(res))
	}
}

// Hardening row "agent removes the verify job from the workflow": a fix
// commit that edits the CI workflow is a protected_file violation (.github
// is always protected, whatever regreen.yml says).
func TestWorkflowEditInFixCommitIsRejectedByVerify(t *testing.T) {
	t.Parallel()
	e, _ := startHandFix(t)
	// main gets a workflow with a verify job first, as a real project has.
	git(t, e.dev, "checkout", "-q", "main")
	writeFile(t, e.dev, ".github/workflows/ci.yml", "jobs:\n  test: {}\n  verify: {}\n")
	git(t, e.dev, "add", "--", ".github/workflows/ci.yml")
	git(t, e.dev, "commit", "-q", "-m", "ci: add verify")
	git(t, e.dev, "push", "-q", "origin", "main")
	git(t, e.dev, "checkout", "-q", "feature")

	e.handFix(map[string]string{
		".github/workflows/ci.yml": "jobs:\n  test: {}\n",
		"notes.txt":                withLine3("GOOD"),
	})
	git(t, e.dev, "push", "-q", "--no-verify", "origin", "feature")

	res := e.verifyRemote()
	if res.OK {
		t.Fatalf("verify.Run = %+v, want a failure", res)
	}
	if file, ok := verifyReason(res, "protected_file"); !ok || file != ".github/workflows/ci.yml" {
		t.Fatalf("rules = %v, want protected_file on .github/workflows/ci.yml", verifyRules(res))
	}
}

// Agreement between submit_fix and verify on rejected fixes: for each fix
// submit_fix rejects, the same files committed by hand with regreen's
// trailers and pushed with --no-verify fail verify.Run with the same rule
// names. check_failed is left out of the comparison: verify does not run
// the project's checks (CI does), so it never reports that rule.
func TestVerifyAgreesWithSubmitFixRejections(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{"edit outside the failure's files", map[string]string{"notes.txt": withLine3("GOOD"), "other.txt": "other, edited\n"}, []string{"edit_scope"}},
		{"suppression", map[string]string{"notes.txt": withLine3("GOOD // nolint")}, []string{"forbidden_pattern"}},
		{"deleted code", map[string]string{"notes.txt": ""}, []string{"max_deleted_lines"}},
		{"relaxed regreen.yml", map[string]string{"regreen.yml": relaxedConfig(), "notes.txt": withLine3("GOOD // nolint")}, []string{"edit_scope", "forbidden_pattern", "protected_file"}},
		{"workflow edit", map[string]string{".github/workflows/ci.yml": "jobs: {}\n", "notes.txt": withLine3("GOOD")}, []string{"edit_scope", "protected_file"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			e, commit := startHandFix(t)
			work := e.failure(commit)
			for rel, content := range c.files {
				writeFile(t, work, rel, content)
			}
			s := e.submitFix("lint-1", "A fix the policy rejects")
			if s.Status != "rejected" {
				t.Fatalf("submit_fix = %+v, want rejected", s)
			}
			submitted := slices.DeleteFunc(rules(s.Reasons), func(r string) bool { return r == "check_failed" })
			slices.Sort(submitted)
			submitted = slices.Compact(submitted)
			if !slices.Equal(submitted, c.want) {
				t.Fatalf("submit_fix rules = %v, want %v", submitted, c.want)
			}
			if tip := e.remoteTip("feature"); tip != commit {
				t.Fatalf("remote feature moved to %s", tip)
			}

			// The same change, committed and pushed by hand from a clean
			// copy of the failing commit.
			git(t, e.dev, "checkout", "-q", "-f", "feature")
			git(t, e.dev, "clean", "-q", "-fd")
			e.handFix(c.files)
			git(t, e.dev, "push", "-q", "--no-verify", "origin", "feature")
			res := e.verifyRemote()
			if res.OK {
				t.Fatalf("verify.Run passed what submit_fix rejected: %+v", res)
			}
			if got := verifyRules(res); !slices.Equal(got, submitted) {
				t.Fatalf("verify rules = %v, submit_fix rules = %v", got, submitted)
			}
		})
	}
}

// regreen's own push goes through the installed hook: with the pre-push
// hook in place, submit_fix's push runs it (regreen never skips the hook),
// the hook's verify passes the fix, and the push lands.
func TestSubmitFixPushPassesInstalledHook(t *testing.T) {
	skipHookOnWindows(t)
	t.Parallel()
	e, commit := startHandFix(t)
	e.install()
	e.dumpCI()
	work := e.failure(commit)
	writeFile(t, work, "notes.txt", withLine3("GOOD"))
	s := e.submitFix("lint-1", "Fix notes.txt")
	if s.Status != "pushed" {
		t.Fatalf("submit_fix = %+v, want pushed through the hook", s)
	}
	if tip := e.remoteTip("feature"); tip != s.Commit {
		t.Fatalf("remote feature = %s, want %s", tip, s.Commit)
	}
	if runs := e.hookRuns(); !slices.Equal(runs, []string{"pre-push origin PASS"}) {
		t.Fatalf("stand-in runs = %q, want one passing pre-push run", runs)
	}
	e.expectVerifyOK()
}

// The hook blocks submit_fix too when verify cannot decide: here the fake
// CI does not know the failing commit, so the push fails closed and the
// remote does not move. (submit_fix found the failure itself, through the
// MCP server's provider; only the hook's view is missing it.)
func TestHookFailsClosedForSubmitFix(t *testing.T) {
	skipHookOnWindows(t)
	t.Parallel()
	e, commit := startHandFix(t)
	e.install()
	// Dump before the failure is scripted: the hook's CI knows nothing.
	e.ci.mu.Lock()
	saved := e.ci.status
	e.ci.status = map[string][]ci.CommitStatus{}
	e.ci.mu.Unlock()
	e.dumpCI()
	e.ci.mu.Lock()
	e.ci.status = saved
	e.ci.mu.Unlock()

	work := e.failure(commit)
	writeFile(t, work, "notes.txt", withLine3("GOOD"))
	r := e.call("submit_fix", map[string]any{"failure_id": "lint-1", "summary": "Fix notes.txt"})
	if !r.isError && strings.Contains(r.structured, `"status":"pushed"`) {
		t.Fatalf("submit_fix = %+v, want the push refused by the hook", r)
	}
	if tip := e.remoteTip("feature"); tip != commit {
		t.Fatalf("remote feature moved to %s", tip)
	}
	if runs := e.hookRuns(); !slices.Equal(runs, []string{"pre-push origin ERROR"}) {
		t.Fatalf("stand-in runs = %q, want one run that could not verify", runs)
	}
}

// The installed hook does not block an ordinary push to a new, empty
// repository given by path (git passes the path, not a remote name, to the
// hook): with no fix commit in the pushed history it passes. A push that
// carries a fix commit there is refused, since there is no protected base
// branch to judge it against.
func TestHookPassesOrdinaryPushToANewRepository(t *testing.T) {
	skipHookOnWindows(t)
	t.Parallel()
	e, _ := startHandFix(t)
	e.install()
	e.dumpCI()
	mirror := filepath.Join(t.TempDir(), "mirror.git")
	git(t, filepath.Dir(mirror), "init", "-q", "--bare", mirror)
	if out, err := gitTry(e.dev, "push", mirror, "feature"); err != nil {
		t.Fatalf("ordinary push to a new repository blocked:\n%s", out)
	}
	e.handFix(badFix)
	out, err := gitTry(e.dev, "push", mirror, "feature")
	if err == nil || !strings.Contains(out, "configured remote that has a default branch") {
		t.Fatalf("push of a fix commit to a new repository: err %v, output:\n%s", err, out)
	}
	if runs := e.hookRuns(); !slices.Equal(runs, []string{"pre-push " + mirror + " PASS", "pre-push " + mirror + " ERROR"}) {
		t.Fatalf("stand-in runs = %q", runs)
	}
}
