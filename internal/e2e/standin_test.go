package e2e_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/Tawfiq-alqaidy/regreen-ci/internal/ci"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/vcs"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/verify"
)

// The pre-push hook scenarios need a program called regreen on PATH: the
// hook that setup.Run installs runs "regreen verify --pre-push <remote>
// <url>". The real binary cannot be used here, because it only talks to
// GitHub (it has no way to point it at a fake CI), and tests never touch the
// network. So TestMain puts a copy of this test binary on PATH under the
// name regreen, and when it is started under that name it acts as a
// stand-in for the CLI.
//
// What is real in those scenarios: git and its hook machinery, the hook
// script exactly as setup.Run writes it, and verify.PrePush, the whole
// pre-push flow cmd/regreen runs (parsing what git writes to the hook's
// stdin, the base from the remote's default branch, verify.Run, the
// reports). What is a stand-in: the thin CLI wrapper around it (flag parsing
// and exit codes, runStandIn below), the CI provider, which is the
// scenario's fakeCI handed over through a file in the repository's git
// directory, and the CI repository named to it.

// standInName is the name the hook looks up on PATH.
const standInName = "regreen"

// Files in the developer's git directory shared with the stand-in.
const (
	fakeCIFile  = "regreen-e2e-fake-ci.json" // the fake CI's answers
	hookLogFile = "regreen-e2e-hook.log"     // one line per stand-in run
)

// isStandIn reports whether this process was started as regreen.
func isStandIn() bool {
	return strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe") == standInName
}

// putStandInOnPath copies this test binary to dir/regreen and puts dir first
// on PATH, so git hooks of every scenario find it. It is skipped on Windows,
// where the hook scenarios are skipped (see skipHookOnWindows).
func putStandInOnPath(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o750); err != nil {
		return err
	}
	dst := filepath.Join(bin, standInName)
	// A hard link is instant; a copy works across file systems.
	if err := os.Link(self, dst); err != nil {
		if err := copyFile(self, dst); err != nil {
			return err
		}
	}
	return os.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func copyFile(src, dst string) error {
	in, err := os.Open(src) //nolint:gosec // G304: copies this test binary
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o700) //nolint:gosec // G302: an executable
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// fakeCIData is the fake CI's answers as a file: the status each commit
// reports (its current one) and the logs.
type fakeCIData struct {
	Status map[string]ci.CommitStatus `json:"status"`
	Logs   map[string]ci.StepLog      `json:"logs"`
}

// dump writes the fake CI's current answers into the developer's git
// directory, where the stand-in reads them. Call it after scripting the CI
// and before a push that runs the hook.
func (e *env) dumpCI() {
	e.t.Helper()
	e.ci.mu.Lock()
	d := fakeCIData{Status: map[string]ci.CommitStatus{}, Logs: e.ci.logs}
	for c, list := range e.ci.status {
		if len(list) > 0 {
			d.Status[c] = list[0]
		}
	}
	b, err := json.Marshal(d)
	e.ci.mu.Unlock()
	if err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.dev, ".git", fakeCIFile), b, 0o600); err != nil {
		e.t.Fatal(err)
	}
}

// hookRuns returns the lines the stand-in logged, one per run.
func (e *env) hookRuns() []string {
	e.t.Helper()
	b, err := os.ReadFile(filepath.Join(e.dev, ".git", hookLogFile))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		e.t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

// standInRepo is the CI repository the stand-in names to the fake CI.
var standInRepo = ci.Repo{Host: "example.invalid", Owner: "owner", Name: "repo"}

// runStandIn is the stand-in for "regreen verify --pre-push <remote> <url>".
// Only what must be fake lives here: the CI provider (the scenario's fakeCI,
// read from the file dumpCI wrote) and the CI repository it is asked about.
// The hook's whole flow is verify.PrePush, the function cmd/regreen calls.
// It logs one line per run: "pre-push <remote> PASS|FAIL|ERROR".
func runStandIn(args []string) int {
	if len(args) != 4 || args[0] != "verify" || args[1] != "--pre-push" {
		fmt.Fprintf(os.Stderr, "regreen stand-in: unexpected arguments %q\n", args)
		return 2
	}
	remote := args[2]
	ctx := context.Background()
	fail := func(err error) int {
		fmt.Fprintf(os.Stderr, "regreen verify: could not verify: %v\n", err)
		return 1
	}
	repo, err := vcs.Open(ctx, ".")
	if err != nil {
		return fail(err)
	}
	common, err := repo.GitCommonDir(ctx)
	if err != nil {
		return fail(err)
	}
	data, err := os.ReadFile(filepath.Join(common, fakeCIFile)) //nolint:gosec // G304: the test's own file
	if err != nil {
		return fail(fmt.Errorf("the scenario wrote no fake CI answers: %w", err))
	}
	var d fakeCIData
	if err := json.Unmarshal(data, &d); err != nil {
		return fail(err)
	}
	f := newFakeCI()
	for c, st := range d.Status {
		f.status[c] = []ci.CommitStatus{st}
	}
	f.logs = d.Logs

	o := verify.Options{
		Repo:     repo,
		Provider: func(context.Context) (ci.Provider, error) { return f, nil },
		CIRepo:   func(context.Context) (ci.Repo, error) { return standInRepo, nil },
	}
	ok, err := verify.PrePush(ctx, o, remote, os.Stdin, os.Stdout)
	verdict, code := "PASS", 0
	switch {
	case err != nil:
		verdict, code = "ERROR", fail(err)
	case !ok:
		verdict, code = "FAIL", 1
	}
	logLine := fmt.Sprintf("pre-push %s %s\n", remote, verdict)
	if lf, err := os.OpenFile(filepath.Join(common, hookLogFile), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil { //nolint:gosec // G304: the test's own file
		_, _ = lf.WriteString(logLine)
		_ = lf.Close()
	}
	return code
}
