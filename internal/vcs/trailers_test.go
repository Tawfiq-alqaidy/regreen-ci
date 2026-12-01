package vcs

import (
	"fmt"
	"strings"
	"testing"
)

func TestLogTrailers(t *testing.T) {
	tr := newTestRepo(t)
	first := tr.Git("rev-parse", "HEAD")
	c1 := tr.Commit("fix one\n\nbody text\n\nRegreen-Fix: fix-1\nRegreen-Attempt: 1")
	c2 := tr.Commit("fix two\n\nregreen-fix: fix-1\nREGREEN-ATTEMPT: 2\nRegreen-Autofix: gofmt\nSigned-off-by: a <a@example.invalid>")
	c3 := tr.Commit("two fix trailers\n\nRegreen-Fix: first\nRegreen-Fix: last\nRegreen-Attempt:")
	// A trailer-looking line that is not in the last paragraph is no trailer.
	c4 := tr.Commit("body only\n\nRegreen-Attempt: 3\nRegreen-Fix: nope\n\nJust a closing paragraph.")
	// Same, directly under the subject (a one-paragraph message).
	c5 := tr.Commit("Regreen-Fix: in the subject")

	got, err := tr.open().Log(bg, c5, 100)
	if err != nil {
		t.Fatal(err)
	}
	want := []Commit{
		{Hash: c5, Parents: []string{c4}},
		{Hash: c4, Parents: []string{c3}},
		{Hash: c3, Parents: []string{c2}, Fix: "last", HasFix: true, Attempt: true},
		{Hash: c2, Parents: []string{c1}, Fix: "fix-1", HasFix: true, Attempt: true, Autofix: "gofmt"},
		{Hash: c1, Parents: []string{first}, Fix: "fix-1", HasFix: true, Attempt: true},
		{Hash: first, Parents: nil},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d commits, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		g, w := got[i], want[i]
		if g.Hash != w.Hash || strings.Join(g.Parents, ",") != strings.Join(w.Parents, ",") ||
			g.Fix != w.Fix || g.HasFix != w.HasFix || g.Attempt != w.Attempt || g.Autofix != w.Autofix {
			t.Errorf("commit %d:\n got  %+v\n want %+v", i, g, w)
		}
	}

	limited, err := tr.open().Log(bg, c5, 2)
	if err != nil || len(limited) != 2 {
		t.Fatalf("max=2: %d commits, %v", len(limited), err)
	}
	if _, err := tr.open().Log(bg, "HEAD", 5); err == nil {
		t.Error("revision syntax accepted")
	}
	if _, err := tr.open().Log(bg, c5, 0); err == nil {
		t.Error("max 0 accepted")
	}
}

func TestLogFollowsFirstParentOnly(t *testing.T) {
	tr := newTestRepo(t)
	base := tr.Git("rev-parse", "HEAD")
	tr.Git("checkout", "-q", "-b", "side")
	tr.Commit("side\n\nRegreen-Fix: side")
	tr.Git("checkout", "-q", "main")
	mainTip := tr.Commit("main work")
	tr.Git("merge", "-q", "--no-ff", "-m", "merge side", "side")
	merge := tr.Git("rev-parse", "HEAD")
	got, err := tr.open().Log(bg, merge, 100)
	if err != nil {
		t.Fatal(err)
	}
	var hashes []string
	for _, c := range got {
		hashes = append(hashes, c.Hash)
	}
	if strings.Join(hashes, ",") != strings.Join([]string{merge, mainTip, base}, ",") {
		t.Errorf("got %v", hashes)
	}
	if len(got[0].Parents) != 2 {
		t.Errorf("merge parents = %v", got[0].Parents)
	}
}

func TestChain(t *testing.T) {
	tr := newTestRepo(t)
	root := tr.Commit("feature work")
	r := tr.open()

	ch, err := r.Chain(bg, root)
	if err != nil || ch.Root != root || ch.Attempts != 0 || len(ch.Commits) != 0 {
		t.Fatalf("no trailer: %+v, %v", ch, err)
	}

	a1 := tr.Commit("attempt 1\n\nRegreen-Fix: f1\nRegreen-Attempt: 1")
	a2 := tr.Commit("autofix\n\nRegreen-Fix: f1\nRegreen-Autofix: gofmt")
	a3 := tr.Commit("attempt 2\n\nRegreen-Fix: f1\nRegreen-Attempt: 2")
	ch, err = r.Chain(bg, a3)
	if err != nil {
		t.Fatal(err)
	}
	if ch.Root != root || ch.Attempts != 2 {
		t.Errorf("Root=%s Attempts=%d, want %s and 2", ch.Root, ch.Attempts, root)
	}
	if len(ch.Commits) != 3 || ch.Commits[0].Hash != a3 || ch.Commits[1].Hash != a2 || ch.Commits[2].Hash != a1 {
		t.Errorf("Commits = %+v", ch.Commits)
	}

	// A Regreen-Attempt line in a body does not make a chain.
	body := tr.Commit("human\n\nRegreen-Attempt: 1\nRegreen-Fix: x\n\nthanks")
	ch, err = r.Chain(bg, body)
	if err != nil || ch.Root != body || ch.Attempts != 0 {
		t.Errorf("body-only trailers: %+v, %v", ch, err)
	}
}

func TestChainNoRoot(t *testing.T) {
	tr := newTestRepo(t)
	tr.Git("checkout", "-q", "--orphan", "orphan")
	tr.Git("rm", "-rfq", ".")
	tr.Commit("all fix\n\nRegreen-Fix: f")
	tip := tr.Commit("again\n\nRegreen-Fix: f")
	if _, err := tr.open().Chain(bg, tip); err == nil || !strings.Contains(err.Error(), "no root") {
		t.Fatalf("err = %v, want no root", err)
	}
}

func TestChainWalkCap(t *testing.T) {
	tr := newTestRepo(t)
	// Build 1001 fix commits with one fast-import run.
	parent := tr.Git("rev-parse", "HEAD")
	msg := "fix\n\nRegreen-Fix: f\n"
	var sb strings.Builder
	for i := 0; i < maxChainWalk+1; i++ {
		fmt.Fprintf(&sb, "commit refs/heads/chain\nmark :%d\ncommitter t <t@example.invalid> 0 +0000\ndata %d\n%s", i+1, len(msg), msg)
		if i == 0 {
			fmt.Fprintf(&sb, "from %s\n\n", parent)
		} else {
			fmt.Fprintf(&sb, "from :%d\n\n", i)
		}
	}
	runGitInput(t, tr.Dir, sb.String(), "fast-import", "--quiet")
	parent = tr.Git("rev-parse", "refs/heads/chain")
	_, err := tr.open().Chain(bg, parent)
	if err == nil || !strings.Contains(err.Error(), "longer than") {
		t.Fatalf("err = %v, want the cap error", err)
	}
}

func TestParseLogRejectsMalformed(t *testing.T) {
	if _, err := parseLog("abc\x00def\x00"); err == nil {
		t.Error("field count not a multiple accepted")
	}
	// Six fields (one record, with the trailing NUL git prints), so the
	// field count passes and the hash check is what refuses it.
	if _, err := parseLog("nothex\x00\x00\x00\x00\x00\x00"); err == nil || !strings.Contains(err.Error(), "unexpected commit name") {
		t.Errorf("bad hash: err = %v", err)
	}
	if c, err := parseLog(""); err != nil || c != nil {
		t.Errorf("empty = %v, %v", c, err)
	}
}

func TestChainEmptyFixTrailerIsInTheChain(t *testing.T) {
	tr := newTestRepo(t)
	root := tr.Commit("feature work")
	empty := tr.Commit("empty value\n\nRegreen-Fix:\nRegreen-Attempt: 1")
	r := tr.open()
	got, err := r.Log(bg, empty, 1)
	if err != nil || len(got) != 1 || !got[0].HasFix || got[0].Fix != "" || !got[0].Attempt {
		t.Fatalf("Log = %+v, %v", got, err)
	}
	ch, err := r.Chain(bg, empty)
	if err != nil || ch.Root != root || ch.Attempts != 1 || len(ch.Commits) != 1 {
		t.Fatalf("Chain = %+v, %v", ch, err)
	}
}

func TestLogAndChainIgnoreHostileTrailerConfig(t *testing.T) {
	tr := newTestRepo(t)
	root := tr.Commit("feature work")
	a1 := tr.Commit("attempt\n\nRegreen-Fix: f1\nRegreen-Attempt: 1")
	tr.Git("config", "trailer.separators", "=")
	ch, err := tr.open().Chain(bg, a1)
	if err != nil || ch.Root != root || ch.Attempts != 1 || len(ch.Commits) != 1 || ch.Commits[0].Fix != "f1" {
		t.Fatalf("Chain = %+v, %v", ch, err)
	}
}

func TestHistoryHasFix(t *testing.T) {
	t.Parallel()
	tr := newTestRepo(t)
	r := tr.open()
	plain := tr.Commit("plain")
	if has, err := r.HistoryHasFix(bg, plain, 10); err != nil || has {
		t.Fatalf("plain history: %v, %v", has, err)
	}
	// A fix commit on a merged side branch is found too: every parent is
	// walked, not only first parents.
	tr.Git("checkout", "-q", "-b", "side")
	tr.Commit("fix\n\n" + TrailerFix + ":")
	tr.Git("checkout", "-q", "main")
	tr.Commit("main moves on")
	tr.Git("merge", "-q", "--no-ff", "-m", "merge side", "side")
	merged := tr.Git("rev-parse", "HEAD")
	if has, err := r.HistoryHasFix(bg, merged, 10); err != nil || !has {
		t.Fatalf("fix on a merged side: %v, %v", has, err)
	}
	// The trailer key is matched without regard to case, as Log does.
	tr.Git("checkout", "-q", "-b", "lower", plain)
	lower := tr.Commit("fix\n\nregreen-fix: x")
	if has, err := r.HistoryHasFix(bg, lower, 10); err != nil || !has {
		t.Fatalf("lower-case trailer: %v, %v", has, err)
	}
	// More commits than the limit is an error, never a "no".
	if _, err := r.HistoryHasFix(bg, plain, 1); err == nil {
		t.Fatal("over the limit must be an error")
	}
	if has, err := r.HistoryHasFix(bg, plain, 2); err != nil || has {
		t.Fatalf("exactly the limit: %v, %v", has, err)
	}
	if _, err := r.HistoryHasFix(bg, "HEAD", 10); err == nil {
		t.Fatal("a non-hex head must be an error")
	}
	if _, err := r.HistoryHasFix(bg, plain, 0); err == nil {
		t.Fatal("limit 0 must be an error")
	}
}
