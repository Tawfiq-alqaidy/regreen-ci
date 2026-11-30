package verify

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const zeroSHA = "0000000000000000000000000000000000000000"

// pushLine is the line git writes to a pre-push hook for pushing sha to ref.
func pushLine(ref, sha string) string {
	return "refs/heads/" + ref + " " + sha + " refs/heads/" + ref + " " + zeroSHA + "\n"
}

// prePush runs PrePush with remoteArg and the given stdin.
func (e *testEnv) prePush(remoteArg, stdin string) (ok bool, out string, err error) {
	var b bytes.Buffer
	ok, err = PrePush(context.Background(), e.options(e.tr.Repo), remoteArg, strings.NewReader(stdin), &b)
	return ok, b.String(), err
}

// addRemote adds a remote served by the ssh stand-in from
// remotes/owner/<repo>.git; with create the bare repository is made (empty).
func (tr *testRepo) addRemote(name, repo string, create bool) {
	tr.t.Helper()
	if create {
		dir := filepath.Join(tr.remotes, "owner", repo+".git")
		if err := os.MkdirAll(dir, 0o750); err != nil {
			tr.t.Fatal(err)
		}
		runGit(tr.t, dir, "", "init", "--bare", "-q")
	}
	tr.Git("remote", "add", name, "git@example.invalid:owner/"+repo+".git")
}

// noContact checks that neither the provider nor the CI repository was asked
// for.
func (e *testEnv) noContact(t *testing.T) {
	t.Helper()
	if e.factoryN != 0 || e.ciRepoN != 0 || e.prov.TotalCalls() != 0 {
		t.Errorf("provider factory %d, CI repository %d, provider calls %d; want none", e.factoryN, e.ciRepoN, e.prov.TotalCalls())
	}
}

// fixOnFeature makes a failing commit on feature and a passing fix commit on
// it; it returns the fix.
func fixOnFeature(e *testEnv) string {
	root := e.tr.Failing("feature")
	e.prov.fail(root)
	e.tr.Write("src/a.go", "package src\n\nfunc A() { _ = 1 }\n")
	return e.tr.Attempt("f1", 1)
}

// Zero refs and delete-only pushes pass without asking the remote, the
// provider or the CI repository: the remote here cannot be reached.
func TestPrePushNothingToCheck(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, testConfig)
	tr.addRemote("gone", "gone", false)
	e := newTestEnv(tr)
	del := "(delete) " + zeroSHA + " refs/heads/old " + strings.Repeat("b", 40) + "\n"
	for name, in := range map[string]string{"zero refs": "", "delete only": del, "two deletes": del + del} {
		ok, out, err := e.prePush("gone", in)
		if !ok || err != nil || out != "" {
			t.Errorf("%s: ok %v, out %q, err %v; want a silent pass", name, ok, out, err)
		}
	}
	e.noContact(t)
	// Malformed input is an error, not a pass.
	if ok, _, err := e.prePush("gone", "not a ref line\n"); ok || err == nil {
		t.Errorf("malformed input: ok %v, err %v", ok, err)
	}
}

// An ordinary push to a remote whose URL names no CI repository passes: the
// CI repository is only needed to judge a fix commit.
func TestPrePushOrdinaryPushNeedsNoCIRepo(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, testConfig)
	tr.Failing("feature")
	head := tr.Git("rev-parse", "HEAD")
	e := newTestEnv(tr)
	e.ciRepoErr = os.ErrInvalid
	ok, out, err := e.prePush("origin", pushLine("feature", head))
	if !ok || err != nil {
		t.Fatalf("ok %v, out %q, err %v", ok, out, err)
	}
	want := "regreen verify: ref \"refs/heads/feature\"\nregreen verify: PASS: no regreen fix commits in this push (base branch \"main\")\n"
	if out != want {
		t.Errorf("out = %q, want %q", out, want)
	}
	e.noContact(t)
}

// Pushes whose base cannot be determined: to a URL that is not a configured
// remote, to an empty remote, to a remote whose HEAD names a missing branch.
// Without fix commits in the pushed history they pass; with one they fail
// closed and say how to push them.
func TestPrePushWithoutABase(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		setup func(tr *testRepo) string // returns the hook's remote argument
		why   string
	}{
		{"url push", func(*testRepo) string { return "git@example.invalid:owner/elsewhere.git" }, "not to a configured remote"},
		{"path push", func(tr *testRepo) string { return filepath.Join(tr.remotes, "owner", "repo.git") }, "not to a configured remote"},
		{"empty remote", func(tr *testRepo) string { tr.addRemote("fresh", "fresh", true); return "fresh" }, "remote has no default branch"},
		{"HEAD on a missing branch", func(tr *testRepo) string {
			runGit(tr.t, tr.Origin, "", "symbolic-ref", "HEAD", "refs/heads/gone")
			return "origin"
		}, "remote has no default branch"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			tr := newTestRepo(t, testConfig)
			e := newTestEnv(tr)
			arg := c.setup(tr)
			plain := tr.Failing("feature")
			ok, out, err := e.prePush(arg, pushLine("feature", plain))
			if !ok || err != nil {
				t.Fatalf("no fix commits: ok %v, out %q, err %v; want a pass", ok, out, err)
			}
			for _, want := range []string{"PASS: no regreen fix commits in this push (", c.why, "checked the pushed history"} {
				if !strings.Contains(out, want) {
					t.Errorf("out = %q, want it to contain %q", out, want)
				}
			}
			e.noContact(t)

			e.prov.fail(plain)
			tr.Write("src/a.go", "package src\n\nfunc A() { _ = 1 }\n")
			fix := tr.Attempt("f1", 1)
			ok, out, err = e.prePush(arg, pushLine("feature", fix))
			if ok || err == nil {
				t.Fatalf("fix commit: ok %v, out %q, err %v; want a fail-closed error", ok, out, err)
			}
			for _, want := range []string{"regreen fix commits", c.why, "configured remote that has a default branch"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("err = %v, want it to contain %q", err, want)
				}
			}
			e.noContact(t)
		})
	}
}

// A fix commit anywhere in the pushed history counts, not only in what the
// push adds: without a base there is no telling what is new.
func TestPrePushWithoutABaseSeesOldFixCommits(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, testConfig)
	e := newTestEnv(tr)
	fixOnFeature(e)
	tr.Write("README.md", "later\n")
	head := tr.Commit("docs: later")
	if ok, out, err := e.prePush("git@example.invalid:owner/elsewhere.git", pushLine("feature", head)); ok || err == nil {
		t.Fatalf("ok %v, out %q, err %v; want a fail-closed error", ok, out, err)
	}
}

// Over the walk's bound, and in a shallow clone, a push without a base fails
// closed: neither can show that the history holds no fix commit.
func TestPrePushWithoutABaseFailsClosed(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, testConfig)
	e := newTestEnv(tr)
	plain := tr.Failing("feature")
	url := "git@example.invalid:owner/elsewhere.git"

	ok, err := prePush(context.Background(), e.options(tr.Repo), url, strings.NewReader(pushLine("feature", plain)), &bytes.Buffer{}, 1)
	if ok || err == nil || !strings.Contains(err.Error(), "more than 1 commits") {
		t.Errorf("over the bound: ok %v, err %v", ok, err)
	}

	gitDir := tr.Git("rev-parse", "--absolute-git-dir")
	if err := os.WriteFile(filepath.Join(gitDir, "shallow"), []byte(plain+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ok, _, err := e.prePush(url, pushLine("feature", plain)); ok || err == nil || !strings.Contains(err.Error(), "shallow") {
		t.Errorf("shallow: ok %v, err %v", ok, err)
	}
}

// A remote that cannot be reached is an error, never a pass, even for a
// push without fix commits.
func TestPrePushUnreachableRemoteIsAnError(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, testConfig)
	tr.addRemote("gone", "gone", false)
	plain := tr.Failing("feature")
	e := newTestEnv(tr)
	ok, out, err := e.prePush("gone", pushLine("feature", plain))
	if ok || err == nil {
		t.Fatalf("ok %v, out %q, err %v; want an error", ok, out, err)
	}
	if !strings.Contains(err.Error(), `ref "refs/heads/feature"`) {
		t.Errorf("err = %v, want it to name the ref", err)
	}
}

// Every ref is judged and labelled; one failing ref fails the push.
func TestPrePushSeveralRefsOneFailing(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, testConfig)
	e := newTestEnv(tr)
	good := fixOnFeature(e)
	e.prov.fail(good) // the second attempt is built on the first, whose CI failed
	tr.Write("secrets/key", "k\n")
	tr.Write("src/a.go", "package src\n\nfunc A() { _ = 2 }\n")
	bad := tr.Attempt("f1", 2)
	ok, out, err := e.prePush("origin", pushLine("good", good)+pushLine("bad", bad))
	if ok || err != nil {
		t.Fatalf("ok %v, err %v; want a failing verdict", ok, err)
	}
	gi, bi := strings.Index(out, `ref "refs/heads/good"`), strings.Index(out, `ref "refs/heads/bad"`)
	if gi < 0 || bi < gi || !strings.Contains(out[gi:bi], "PASS") || !strings.Contains(out[bi:], "FAIL") ||
		!strings.Contains(out[bi:], "protected_file") {
		t.Errorf("out = %q, want a PASS for good then a FAIL with protected_file for bad", out)
	}
}

// An engine error on one ref does not stop the others from being judged;
// the push fails and the error names the ref.
func TestPrePushEngineErrorOnOneRef(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, testConfig)
	e := newTestEnv(tr)
	good := fixOnFeature(e)
	unknown := strings.Repeat("e", 40) // not an object here
	ok, out, err := e.prePush("origin", pushLine("broken", unknown)+pushLine("good", good))
	if ok || err == nil || !strings.Contains(err.Error(), `ref "refs/heads/broken"`) {
		t.Fatalf("ok %v, err %v; want an error naming the broken ref", ok, err)
	}
	if !strings.Contains(out, `ref "refs/heads/good"`) || !strings.Contains(out, "PASS") {
		t.Errorf("out = %q, want the good ref judged", out)
	}
}

// Fix commits that are already on the base branch are not judged again.
func TestPrePushFixCommitsAlreadyOnTheBase(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, testConfig)
	e := newTestEnv(tr)
	fix := fixOnFeature(e)
	tr.Git("push", "-q", "origin", fix+":refs/heads/main")
	tr.Write("README.md", "after the fix\n")
	head := tr.Commit("docs: after the fix")
	ok, out, err := e.prePush("origin", pushLine("feature", head))
	if !ok || err != nil || !strings.Contains(out, "no regreen fix commits in this push") {
		t.Fatalf("ok %v, out %q, err %v; want a pass with no fix commits", ok, out, err)
	}
	e.noContact(t)
}

// A configured remote is used as the base, and the CI repository is asked
// for to judge the fix.
func TestPrePushJudgesAgainstTheRemote(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t, testConfig)
	e := newTestEnv(tr)
	fix := fixOnFeature(e)
	ok, out, err := e.prePush("origin", pushLine("feature", fix))
	if !ok || err != nil || !strings.Contains(out, "1 regreen fix commit(s) pass") {
		t.Fatalf("ok %v, out %q, err %v", ok, out, err)
	}
	if e.ciRepoN != 1 {
		t.Errorf("CI repository resolved %d times, want 1", e.ciRepoN)
	}
}
