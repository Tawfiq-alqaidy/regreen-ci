package verify

import (
	"strings"
	"testing"

	"github.com/Tawfiq-alqaidy/regreen-ci/internal/judge"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/policy"
)

const (
	passHash = "1111111111111111111111111111111111111111"
	failHash = "2222222222222222222222222222222222222222"
)

// hostile is a file name and message that try to start another workflow
// command, both literally and through an already-escaped newline.
const hostile = "a\n::error::pwned%0A::warning::x\r,b:c"

func failingResult() Result {
	return Result{
		OK: false, Base: passHash, Head: failHash, BaseBranch: "main\n::error::branch",
		Message: "1 of 2 regreen fix commit(s) break the policy of the base branch",
		FixCommits: []CommitVerdict{
			{Commit: passHash, Against: passHash, Reasons: []judge.Reason{}},
			{Commit: failHash, Against: passHash, Attempt: 1, Reasons: []judge.Reason{
				{Rule: policy.RuleProtectedFile, File: hostile, Line: 0, Message: hostile},
				{Rule: policy.RuleForbiddenPattern, File: "src/a.go", Line: 3, Message: "adds a forbidden pattern"},
				{Rule: RuleNotLinear, Message: "not linear"},
			}},
		},
	}
}

func TestTextQuotesUntrustedStrings(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	Text(&b, failingResult())
	out := b.String()
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) != 5 {
		t.Fatalf("got %d lines:\n%s", len(lines), out)
	}
	if !strings.HasPrefix(lines[0], "regreen verify: FAIL: 1 of 2") || !strings.Contains(lines[0], `"main\n::error::branch"`) {
		t.Errorf("verdict line = %q", lines[0])
	}
	if lines[1] != "commit 222222222222 (attempt 1):" {
		t.Errorf("commit line = %q", lines[1])
	}
	if want := "  protected_file: " + `"a\n::error::pwned%0A::warning::x\r,b:c": "a\n::error::pwned%0A::warning::x\r,b:c"`; lines[2] != want {
		t.Errorf("reason line = %q\nwant         %q", lines[2], want)
	}
	if want := `  forbidden_pattern: "src/a.go":3: "adds a forbidden pattern"`; lines[3] != want {
		t.Errorf("reason line = %q", lines[3])
	}
	if want := `  unexpected_commits: "not linear"`; lines[4] != want {
		t.Errorf("reason line = %q", lines[4])
	}

	b.Reset()
	Text(&b, Result{OK: true, Message: "no regreen fix commits in this push"})
	if got := b.String(); got != "regreen verify: PASS: no regreen fix commits in this push\n" {
		t.Errorf("pass = %q", got)
	}
}

func TestGitHubAnnotationsCannotStartAnotherCommand(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	GitHubAnnotations(&b, failingResult())
	lines := strings.Split(strings.TrimRight(b.String(), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("got %d lines:\n%s", len(lines), b.String())
	}
	for _, l := range lines {
		if !strings.HasPrefix(l, "::error ") || strings.ContainsAny(l, "\r") {
			t.Errorf("line %q is not exactly one command", l)
		}
	}
	wantFirst := "::error file=a%0A%3A%3Aerror%3A%3Apwned%250A%3A%3Awarning%3A%3Ax%0D%2Cb%3Ac,title=regreen protected_file" +
		"::commit 222222222222: a%0A::error::pwned%250A::warning::x%0D,b:c"
	if lines[0] != wantFirst {
		t.Errorf("first = %q\nwant    %q", lines[0], wantFirst)
	}
	if want := "::error file=src/a.go,line=3,title=regreen forbidden_pattern::commit 222222222222: adds a forbidden pattern"; lines[1] != want {
		t.Errorf("second = %q", lines[1])
	}
	if want := "::error title=regreen unexpected_commits::commit 222222222222: not linear"; lines[2] != want {
		t.Errorf("third = %q", lines[2])
	}

	b.Reset()
	GitHubAnnotations(&b, Result{OK: true})
	if b.Len() != 0 {
		t.Errorf("pass printed %q", b.String())
	}
}
