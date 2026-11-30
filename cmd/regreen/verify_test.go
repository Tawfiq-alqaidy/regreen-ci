package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Tawfiq-alqaidy/regreen-ci/internal/ci"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/vcs"
)

const verifyTestConfig = `checks:
  - name: lint
    run: golangci-lint run
    fix: gofmt -w .
policy:
  forbidden_patterns: ["nolint"]
  max_changed_lines: 200
  max_deleted_lines: 3
  max_attempts: 2
`

const zeroSHA = "0000000000000000000000000000000000000000"

// fakeCI answers CommitStatus from a set of commits whose CI failed.
type fakeCI struct {
	commit string // the commit FailureLog says its log belongs to
	failed map[string]bool
	repos  []ci.Repo
}

func (f *fakeCI) Name() string { return "fake" }

func (f *fakeCI) CommitStatus(_ context.Context, repo ci.Repo, commit string) (ci.CommitStatus, error) {
	f.repos = append(f.repos, repo)
	if f.failed[commit] {
		step := ci.FailedStep{ID: "step-1", Workflow: "CI", Job: "lint", Step: "Run lint", StepNumber: 1}
		return ci.CommitStatus{Status: ci.StatusFailure, Commit: commit, Failed: []ci.FailedStep{step}}, nil
	}
	return ci.CommitStatus{Status: ci.StatusSuccess, Commit: commit}, nil
}

// FailureLog returns a log that names src/a.go, the file the fix may edit.
func (f *fakeCI) FailureLog(_ context.Context, _ ci.Repo, id string) (ci.StepLog, error) {
	if id != "step-1" {
		return ci.StepLog{}, fmt.Errorf("fake: %q does not name a failed step", id)
	}
	step := ci.FailedStep{ID: id, Workflow: "CI", Job: "lint", Step: "Run lint", StepNumber: 1}
	return ci.StepLog{Step: step, Commit: f.commit, Log: "src/a.go:3:1: undefined: x\n"}, nil
}

// vrepo is a working tree whose origin is a local bare repository reached
// through a stand-in for ssh.
type vrepo struct {
	t    *testing.T
	dir  string
	prov *fakeCI
	// main is the tip of main, failing the commit CI failed on, fix the
	// regreen fix commit built on it.
	main, failing, fix string
}

func vgit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...) //nolint:gosec // G204: test runs git with test-chosen arguments
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func (v *vrepo) write(rel, content string) {
	v.t.Helper()
	p := filepath.Join(v.dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		v.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		v.t.Fatal(err)
	}
}

func (v *vrepo) commit(msg string) string {
	v.t.Helper()
	vgit(v.t, v.dir, "add", "-A")
	vgit(v.t, v.dir, "commit", "-q", "--allow-empty", "-m", msg)
	return vgit(v.t, v.dir, "rev-parse", "HEAD")
}

// newVerifyRepo builds main (with regreen.yml, pushed to origin), a failing
// commit on branch feat, and a fix commit on top of it. The working tree is
// the current directory, the fake provider is installed, and the environment
// is empty (not GitHub Actions).
func newVerifyRepo(t *testing.T, fixContent string) *vrepo {
	t.Helper()
	empty := filepath.Join(t.TempDir(), "empty")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", empty)
	t.Setenv("GIT_CONFIG_SYSTEM", empty)
	root := t.TempDir()
	remotes := filepath.Join(root, "remotes")
	origin := filepath.Join(remotes, "owner", "repo.git")
	work := filepath.Join(root, "work")
	for _, d := range []string{origin, work} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	vgit(t, origin, "init", "--bare", "-q")
	vgit(t, origin, "symbolic-ref", "HEAD", "refs/heads/main")
	vgit(t, work, "init", "-q", "-b", "main")
	for _, kv := range [][2]string{
		// git runs this through its shell: <command> <host> "git-upload-pack 'owner/repo.git'".
		{"core.sshCommand", `sh -c 'cd "$0" && eval "git ${2#git-}"' "` + filepath.ToSlash(remotes) + `"`},
		{"ssh.variant", "simple"},
		{"user.name", "test"},
		{"user.email", "test@example.invalid"},
		{"commit.gpgsign", "false"},
	} {
		vgit(t, work, "config", kv[0], kv[1])
	}
	vgit(t, work, "remote", "add", "origin", "git@example.invalid:owner/repo.git")
	v := &vrepo{t: t, dir: work, prov: &fakeCI{failed: map[string]bool{}}}
	v.write("src/a.go", "package src\n")
	v.write("regreen.yml", verifyTestConfig)
	v.main = v.commit("initial")
	vgit(t, work, "push", "-q", "origin", "main")
	vgit(t, work, "checkout", "-q", "-b", "feat")
	v.write("src/a.go", "package src\n\nfunc A() {}\n")
	v.failing = v.commit("feat: break the build")
	v.prov.failed[v.failing] = true
	v.prov.commit = v.failing
	v.write("src/a.go", fixContent)
	v.fix = v.commit("fix(regreen): fix the build\n\n" + vcs.TrailerFix + ": step-1\n" + vcs.TrailerAttempt + ": 1\n")

	t.Chdir(work)
	origProv := verifyProvider
	verifyProvider = func() func(context.Context) (ci.Provider, error) {
		return func(context.Context) (ci.Provider, error) { return v.prov, nil }
	}
	t.Cleanup(func() { verifyProvider = origProv })
	setEnv(t, nil)
	return v
}

const goodFix = "package src\n\nfunc A() {}\n\nfunc B() {}\n"
const badFix = "package src\n\nfunc A() {} //nolint\n"

// setEnv replaces the environment verify reads with env.
func setEnv(t *testing.T, env map[string]string) {
	t.Helper()
	orig := getenv
	getenv = func(k string) string { return env[k] }
	t.Cleanup(func() { getenv = orig })
}

func execVerify(stdin string, args ...string) (code int, stdout, stderr string) {
	var o, e bytes.Buffer
	code = run(append([]string{"verify"}, args...), strings.NewReader(stdin), &o, &e)
	return code, o.String(), e.String()
}

func TestVerifyHelp(t *testing.T) {
	for _, flag := range []string{"-h", "--help"} {
		code, stdout, stderr := execVerify("", flag)
		if code != exitOK || stdout != verifyUsage || stderr != "" {
			t.Errorf("%s: code %d, stdout %q, stderr %q", flag, code, stdout, stderr)
		}
	}
	for _, want := range []string{"regreen verify --pre-push", "fetch-depth: 0", "contents: read", "actions: read", "GH_TOKEN: ${{ github.token }}", "pin"} {
		if !strings.Contains(verifyUsage, want) {
			t.Errorf("usage lacks %q", want)
		}
	}
	if strings.Contains(usage, "(planned)\n  init") || strings.Contains(usage, "for CI) (planned)") {
		t.Error("verify is still listed as planned")
	}
}

func TestVerifyUsageErrors(t *testing.T) {
	sha := strings.Repeat("a", 40)
	for _, args := range [][]string{
		{"--bogus"},
		{"extra"},
		{"--head", "HEAD"},
		{"--head", "abc123"},
		{"--head", strings.ToUpper(sha)},
		{"--head", ""},
		{"--base", "main"},
		{"--repo", "owner/name"},
		{"--repo", "github.com/owner"},
		{"--remote", "-x"},
		{"--pre-push"},
		{"--pre-push", "origin"},
		{"--pre-push", "origin", "url", "extra"},
		{"--pre-push", "--head", sha, "origin", "url"},
		{"--pre-push", "--base", sha, "origin", "url"},
		{"--pre-push", "--remote", "origin", "origin", "url"},
	} {
		code, stdout, stderr := execVerify("", args...)
		if code != exitUsage || stdout != "" || stderr == "" {
			t.Errorf("%v: code %d, stdout %q, stderr %q", args, code, stdout, stderr)
		}
	}
}

func TestVerifyPassAndFail(t *testing.T) {
	v := newVerifyRepo(t, goodFix)
	code, stdout, stderr := execVerify("")
	if code != exitOK || !strings.HasPrefix(stdout, "regreen verify: PASS") || stderr != "" {
		t.Fatalf("pass: code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	// The repository is read from the remote's URL.
	if len(v.prov.repos) == 0 || v.prov.repos[0] != (ci.Repo{Host: "example.invalid", Owner: "owner", Name: "repo"}) {
		t.Errorf("provider repos = %v", v.prov.repos)
	}

	newVerifyRepo(t, badFix)
	code, stdout, stderr = execVerify("")
	if code != exitError || !strings.HasPrefix(stdout, "regreen verify: FAIL: ") || stderr != "" {
		t.Fatalf("fail: code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "forbidden") || strings.Contains(stdout, "::error") {
		t.Errorf("stdout = %q", stdout)
	}
}

func TestVerifyCouldNotVerify(t *testing.T) {
	v := newVerifyRepo(t, goodFix)
	// A head that is not an object of this repository.
	code, stdout, stderr := execVerify("", "--head", strings.Repeat("a", 40))
	if code != exitError || stdout != "" || !strings.HasPrefix(stderr, "regreen verify: could not verify") {
		t.Errorf("unknown head: code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	// The provider cannot be built (no token).
	verifyProvider = func() func(context.Context) (ci.Provider, error) {
		return func(context.Context) (ci.Provider, error) { return nil, fmt.Errorf("no token") }
	}
	code, stdout, stderr = execVerify("", "--head", v.fix)
	if code != exitError || stdout != "" || !strings.HasPrefix(stderr, "regreen verify: could not verify") || !strings.Contains(stderr, "no token") {
		t.Errorf("no provider: code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	// Outside a repository.
	t.Chdir(t.TempDir())
	code, stdout, stderr = execVerify("")
	if code != exitError || stdout != "" || !strings.HasPrefix(stderr, "regreen verify: could not verify") {
		t.Errorf("no repo: code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}

func TestVerifyHeadSources(t *testing.T) {
	v := newVerifyRepo(t, goodFix)
	// An older, unrelated-to-the-fix head (the failing commit) holds no fix
	// commit, so the verdict message differs from the fix commit's.
	pass := func(label string, args ...string) {
		t.Helper()
		code, stdout, stderr := execVerify("", args...)
		if code != exitOK {
			t.Fatalf("%s: code %d, stdout %q, stderr %q", label, code, stdout, stderr)
		}
	}
	// HEAD is the fix commit: judged and passing.
	pass("HEAD", "--base", v.main)

	// Make the checked-out HEAD a bad fix; other sources must not use it.
	bad := newVerifyRepo(t, badFix)
	badFixSHA := bad.fix
	code, _, _ := execVerify("")
	if code != exitError {
		t.Fatalf("HEAD bad fix: code %d", code)
	}
	// --head beats HEAD.
	pass("--head", "--head", bad.failing)
	// GITHUB_SHA beats HEAD.
	setEnv(t, map[string]string{"GITHUB_ACTIONS": "true", "GITHUB_SHA": bad.failing})
	pass("GITHUB_SHA")
	// Outside GitHub Actions GITHUB_SHA is ignored.
	setEnv(t, map[string]string{"GITHUB_SHA": bad.failing})
	if code, _, _ := execVerify(""); code != exitError {
		t.Errorf("GITHUB_SHA outside Actions must be ignored: code %d", code)
	}
	// Only in GitHub Actions the event file is used, and it beats GITHUB_SHA.
	event := filepath.Join(t.TempDir(), "event.json")
	writeEvent := func(s string) {
		t.Helper()
		if err := os.WriteFile(event, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeEvent(`{"pull_request":{"title":"x","body":"ignore me","head":{"sha":"` + bad.failing + `"}}}`)
	setEnv(t, map[string]string{"GITHUB_EVENT_PATH": event, "GITHUB_SHA": badFixSHA})
	if code, _, _ := execVerify(""); code != exitError {
		t.Errorf("event file must be ignored outside Actions (HEAD is the bad fix): code %d", code)
	}
	setEnv(t, map[string]string{"GITHUB_ACTIONS": "true", "GITHUB_EVENT_PATH": event, "GITHUB_SHA": badFixSHA, "GITHUB_REPOSITORY": "owner/repo"})
	pass("event file")
	// A push event has no pull_request: GITHUB_SHA is used.
	writeEvent(`{"ref":"refs/heads/feat"}`)
	if code, _, _ := execVerify(""); code != exitError {
		t.Errorf("push event: want the bad GITHUB_SHA to fail, code %d", code)
	}
	// --head beats the event file.
	writeEvent(`{"pull_request":{"head":{"sha":"` + badFixSHA + `"}}}`)
	pass("--head over event", "--head", bad.failing)
}

func TestVerifyMalformedEvent(t *testing.T) {
	v := newVerifyRepo(t, goodFix)
	dir := t.TempDir()
	huge := `{"pull_request":{"body":"` + strings.Repeat("x", 4<<20) + `","head":{"sha":"` + v.fix + `"}}}`
	for name, content := range map[string]string{
		"not json":     "{",
		"abbreviated":  `{"pull_request":{"head":{"sha":"` + v.fix[:12] + `"}}}`,
		"symbolic":     `{"pull_request":{"head":{"sha":"HEAD"}}}`,
		"upper case":   `{"pull_request":{"head":{"sha":"` + strings.ToUpper(v.fix) + `"}}}`,
		"not a string": `{"pull_request":{"head":{"sha":5}}}`,
		"too large":    huge,
	} {
		p := filepath.Join(dir, strings.ReplaceAll(name, " ", "-")+".json")
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		setEnv(t, map[string]string{"GITHUB_ACTIONS": "true", "GITHUB_EVENT_PATH": p, "GITHUB_REPOSITORY": "owner/repo"})
		code, stdout, stderr := execVerify("")
		if code != exitError || stdout != "" || !strings.HasPrefix(stderr, "regreen verify: could not verify") {
			t.Errorf("%s: code %d, stdout %q, stderr %q", name, code, stdout, stderr)
		}
		if strings.Contains(stderr, "ignore") || strings.Contains(stderr, "HEAD") {
			t.Errorf("%s: stderr echoes the event: %q", name, stderr)
		}
	}
	// A missing file is an error too.
	setEnv(t, map[string]string{"GITHUB_ACTIONS": "true", "GITHUB_EVENT_PATH": filepath.Join(dir, "missing.json")})
	if code, _, _ := execVerify(""); code != exitError {
		t.Errorf("missing event file: code %d", code)
	}
	// An invalid GITHUB_SHA is an error, not a fallback to HEAD.
	setEnv(t, map[string]string{"GITHUB_ACTIONS": "true", "GITHUB_SHA": "main"})
	if code, _, _ := execVerify(""); code != exitError {
		t.Errorf("bad GITHUB_SHA: code %d", code)
	}
}

func TestVerifyRepoSources(t *testing.T) {
	v := newVerifyRepo(t, goodFix)
	want := func(r ci.Repo) {
		t.Helper()
		if len(v.prov.repos) == 0 || v.prov.repos[0] != r {
			t.Errorf("provider repos = %v, want %v", v.prov.repos, r)
		}
		v.prov.repos = nil
	}
	setEnv(t, map[string]string{"GITHUB_ACTIONS": "true", "GITHUB_REPOSITORY": "acme/widgets"})
	if code, _, stderr := execVerify(""); code != exitOK {
		t.Fatalf("code %d: %s", code, stderr)
	}
	want(ci.Repo{Host: "github.com", Owner: "acme", Name: "widgets"})
	if code, _, stderr := execVerify("", "--repo", "ghe.example.com/o/n"); code != exitOK {
		t.Fatalf("code %d: %s", code, stderr)
	}
	want(ci.Repo{Host: "ghe.example.com", Owner: "o", Name: "n"})
	setEnv(t, map[string]string{"GITHUB_ACTIONS": "true", "GITHUB_REPOSITORY": "bad"})
	if code, _, stderr := execVerify(""); code != exitError || !strings.HasPrefix(stderr, "regreen verify: could not verify") {
		t.Errorf("bad GITHUB_REPOSITORY: code %d, stderr %q", code, stderr)
	}
}

func TestVerifyAnnotationsOnlyInActions(t *testing.T) {
	newVerifyRepo(t, badFix)
	code, stdout, _ := execVerify("")
	if code != exitError || strings.Contains(stdout, "::error") {
		t.Errorf("outside Actions: code %d, stdout %q", code, stdout)
	}
	setEnv(t, map[string]string{"GITHUB_ACTIONS": "true"})
	code, stdout, _ = execVerify("")
	if code != exitError || !strings.Contains(stdout, "::error ") || !strings.HasPrefix(stdout, "regreen verify: FAIL") {
		t.Errorf("in Actions: code %d, stdout %q", code, stdout)
	}
}

func prePush(sha string) string {
	return "refs/heads/feat " + sha + " refs/heads/feat " + zeroSHA + "\n"
}

func TestVerifyPrePush(t *testing.T) {
	url := "https://user:" + "s3cret@example.invalid/owner/repo.git" // credentials the output must never show
	v := newVerifyRepo(t, goodFix)

	code, stdout, stderr := execVerify(prePush(v.fix), "--pre-push", "origin", url)
	if code != exitOK || stdout != "regreen verify: ref \"refs/heads/feat\"\nregreen verify: PASS: 1 regreen fix commit(s) pass the policy of the base branch (base branch \"main\")\n" || stderr != "" {
		t.Errorf("passing push: code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	// Zero refs pass; so does a delete.
	if code, _, stderr := execVerify("", "--pre-push", "origin", url); code != exitOK {
		t.Errorf("empty push: code %d, stderr %q", code, stderr)
	}
	del := "(delete) " + zeroSHA + " refs/heads/old " + strings.Repeat("b", 40) + "\n"
	if code, stdout, stderr := execVerify(del, "--pre-push", "origin", url); code != exitOK || stdout != "" {
		t.Errorf("delete: code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	// Malformed stdin is an error, not a pass.
	code, stdout, stderr = execVerify("not a ref line\n", "--pre-push", "origin", url)
	if code != exitError || stdout != "" || !strings.HasPrefix(stderr, "regreen verify: could not verify") {
		t.Errorf("malformed: code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	// An unknown remote is an error.
	if code, _, stderr := execVerify(prePush(v.fix), "--pre-push", "nowhere", url); code != exitError || !strings.HasPrefix(stderr, "regreen verify: could not verify") {
		t.Errorf("unknown remote: code %d, stderr %q", code, stderr)
	}

	// A failing fix commit fails the push, even next to a passing ref, and the
	// URL (with its credentials) is printed nowhere.
	bad := newVerifyRepo(t, badFix)
	in := "refs/heads/feat " + bad.failing + " refs/heads/feat " + zeroSHA + "\n" + prePush(bad.fix)
	code, stdout, stderr = execVerify(in, "--pre-push", "origin", url)
	if code != exitError || !strings.Contains(stdout, "regreen verify: FAIL") || !strings.Contains(stdout, "regreen verify: PASS") {
		t.Errorf("failing push: code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if strings.Contains(stdout+stderr, "s3cret") || strings.Contains(stdout+stderr, "example.invalid/owner") {
		t.Errorf("output leaks the remote URL: %q %q", stdout, stderr)
	}
}

func TestVerifyPrePushNeverUsesRemoteSHAAsBase(t *testing.T) {
	// A push whose old remote tip is the (bad) fix commit itself: using it as
	// the base would hide the commit from judgement.
	v := newVerifyRepo(t, badFix)
	in := "refs/heads/feat " + v.fix + " refs/heads/feat " + v.fix + "\n"
	if code, stdout, _ := execVerify(in, "--pre-push", "origin", "url"); code != exitError || !strings.Contains(stdout, "FAIL") {
		t.Errorf("code %d, stdout %q", code, stdout)
	}
}

// Ordinary pushes that hold no fix commit pass the hook, whatever the
// remote: one whose URL is a path (no CI repository in it), a push to a URL
// rather than a remote name, the first push to an empty remote, a remote
// whose HEAD names a missing branch. (Regressions from the M4 review.)
func TestVerifyPrePushOrdinaryPushes(t *testing.T) {
	t.Run("path remote", func(t *testing.T) {
		v := newVerifyRepo(t, goodFix)
		backup := filepath.Join(t.TempDir(), "backup.git")
		vgit(t, v.dir, "init", "--bare", "-q", backup)
		vgit(t, backup, "symbolic-ref", "HEAD", "refs/heads/main")
		vgit(t, v.dir, "push", "-q", backup, "main")
		vgit(t, v.dir, "remote", "add", "backup", backup)
		code, stdout, stderr := execVerify(prePush(v.main), "--pre-push", "backup", backup)
		if code != exitOK || !strings.Contains(stdout, "PASS: no regreen fix commits") || stderr != "" {
			t.Errorf("code %d, stdout %q, stderr %q", code, stdout, stderr)
		}
	})
	t.Run("file url", func(t *testing.T) {
		v := newVerifyRepo(t, goodFix)
		url := "file://" + filepath.ToSlash(filepath.Join(t.TempDir(), "x.git"))
		code, stdout, stderr := execVerify(prePush(v.main), "--pre-push", url, url)
		if code != exitOK || !strings.Contains(stdout, "not to a configured remote; checked the pushed history") || stderr != "" {
			t.Errorf("code %d, stdout %q, stderr %q", code, stdout, stderr)
		}
	})
	t.Run("url instead of a remote name", func(t *testing.T) {
		v := newVerifyRepo(t, goodFix)
		url := "git@example.invalid:owner/repo.git"
		code, stdout, stderr := execVerify(prePush(v.main), "--pre-push", url, url)
		if code != exitOK || !strings.Contains(stdout, "PASS: no regreen fix commits") || stderr != "" {
			t.Errorf("code %d, stdout %q, stderr %q", code, stdout, stderr)
		}
		// The same push with the fix commit in it fails closed and says why.
		code, stdout, stderr = execVerify(prePush(v.fix), "--pre-push", url, url)
		if code != exitError || stdout != "" || !strings.Contains(stderr, "configured remote that has a default branch") {
			t.Errorf("with a fix: code %d, stdout %q, stderr %q", code, stdout, stderr)
		}
	})
	t.Run("empty remote", func(t *testing.T) {
		v := newVerifyRepo(t, goodFix)
		empty := filepath.Join(filepath.Dir(v.dir), "remotes", "owner", "new.git")
		vgit(t, v.dir, "init", "--bare", "-q", empty)
		vgit(t, v.dir, "remote", "add", "fresh", "git@example.invalid:owner/new.git")
		code, stdout, stderr := execVerify(prePush(v.main), "--pre-push", "fresh", "git@example.invalid:owner/new.git")
		if code != exitOK || !strings.Contains(stdout, "remote has no default branch; checked the pushed history") || stderr != "" {
			t.Errorf("code %d, stdout %q, stderr %q", code, stdout, stderr)
		}
	})
	t.Run("HEAD on a missing branch", func(t *testing.T) {
		v := newVerifyRepo(t, goodFix)
		origin := filepath.Join(filepath.Dir(v.dir), "remotes", "owner", "repo.git")
		vgit(t, origin, "symbolic-ref", "HEAD", "refs/heads/gone")
		code, stdout, stderr := execVerify(prePush(v.failing), "--pre-push", "origin", "url")
		if code != exitOK || !strings.Contains(stdout, "PASS") || stderr != "" {
			t.Errorf("code %d, stdout %q, stderr %q", code, stdout, stderr)
		}
	})
}

// GITHUB_REPOSITORY is read only in GitHub Actions, like GITHUB_SHA.
func TestVerifyGitHubRepositoryOnlyInActions(t *testing.T) {
	v := newVerifyRepo(t, goodFix)
	setEnv(t, map[string]string{"GITHUB_REPOSITORY": "acme/widgets"})
	if code, _, stderr := execVerify(""); code != exitOK {
		t.Fatalf("code %d: %s", code, stderr)
	}
	if len(v.prov.repos) == 0 || v.prov.repos[0] != (ci.Repo{Host: "example.invalid", Owner: "owner", Name: "repo"}) {
		t.Errorf("outside Actions: provider repos = %v, want the remote's", v.prov.repos)
	}
	// Outside Actions a malformed value is ignored too, also in the hook.
	setEnv(t, map[string]string{"GITHUB_REPOSITORY": "bad"})
	if code, _, stderr := execVerify(prePush(v.fix), "--pre-push", "origin", "url"); code != exitOK {
		t.Errorf("hook with a stray GITHUB_REPOSITORY: code %d, stderr %q", code, stderr)
	}
}

// A flag error is printed once.
func TestVerifyFlagErrorPrintedOnce(t *testing.T) {
	code, _, stderr := execVerify("", "--bogus")
	if code != exitUsage || strings.Count(stderr, "bogus") != 1 {
		t.Errorf("code %d, stderr %q", code, stderr)
	}
	flat := strings.Join(strings.Fields(verifyUsage), " ")
	for _, want := range []string{"GITHUB_SHA", "GITHUB_REPOSITORY"} {
		i := strings.Index(flat, want)
		if i < 0 || !strings.Contains(flat[i:min(len(flat), i+60)], "only in GitHub Actions") {
			t.Errorf("usage does not say %s is used only in GitHub Actions", want)
		}
	}
}

// --base names the commit whose regreen.yml is the policy, even when it is
// not the remote's default branch.
func TestVerifyBaseOtherThanTheDefault(t *testing.T) {
	v := newVerifyRepo(t, goodFix)
	vgit(t, v.dir, "checkout", "-q", "-b", "strict", v.main)
	v.write("regreen.yml", strings.Replace(verifyTestConfig, `["nolint"]`, `["nolint", "func B"]`, 1))
	strict := v.commit("chore: stricter policy")
	vgit(t, v.dir, "checkout", "-q", "feat")
	if code, stdout, _ := execVerify("", "--head", v.fix); code != exitOK || !strings.Contains(stdout, "PASS") {
		t.Fatalf("default base: code %d, stdout %q", code, stdout)
	}
	code, stdout, _ := execVerify("", "--head", v.fix, "--base", strict)
	if code != exitError || !strings.Contains(stdout, "forbidden_pattern") || strings.Contains(stdout, `(base branch "`) {
		t.Errorf("--base strict: code %d, stdout %q; want the stricter policy to fail the fix", code, stdout)
	}
}

// Event files of other triggers: merge_group has no pull_request, so the
// head is GITHUB_SHA (the merge group's commit); pull_request_target has
// one, so the head is the pull request's head, not GITHUB_SHA (which is the
// base branch's tip there).
func TestVerifyOtherEventShapes(t *testing.T) {
	v := newVerifyRepo(t, badFix)
	event := filepath.Join(t.TempDir(), "event.json")
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(event, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	env := func(sha string) {
		setEnv(t, map[string]string{"GITHUB_ACTIONS": "true", "GITHUB_EVENT_PATH": event, "GITHUB_SHA": sha, "GITHUB_REPOSITORY": "owner/repo"})
	}
	// merge_group: GITHUB_SHA decides. The bad fix fails, the failing commit passes.
	write(`{"action":"checks_requested","merge_group":{"head_sha":"` + v.failing + `","head_ref":"refs/heads/gh-readonly-queue/main/pr-1","base_sha":"` + v.main + `"}}`)
	env(v.fix)
	if code, stdout, _ := execVerify(""); code != exitError || !strings.Contains(stdout, "FAIL") {
		t.Errorf("merge_group with GITHUB_SHA on the bad fix: code %d, stdout %q", code, stdout)
	}
	env(v.failing)
	if code, _, stderr := execVerify(""); code != exitOK {
		t.Errorf("merge_group with GITHUB_SHA on the failing commit: code %d, stderr %q", code, stderr)
	}
	// pull_request_target: the pull request's head decides, GITHUB_SHA (the base tip) does not.
	write(`{"action":"synchronize","pull_request":{"head":{"sha":"` + v.fix + `"},"base":{"sha":"` + v.main + `"}}}`)
	env(v.main)
	if code, stdout, _ := execVerify(""); code != exitError || !strings.Contains(stdout, "FAIL") {
		t.Errorf("pull_request_target: code %d, stdout %q; want the head's bad fix judged", code, stdout)
	}
}
