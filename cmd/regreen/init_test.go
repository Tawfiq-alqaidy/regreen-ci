package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// initRepo makes a hermetic repository, enters it and gives init an empty
// user configuration directory.
func initRepo(t *testing.T) string {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	cfgHome := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfgHome)
	t.Setenv("HOME", cfgHome)
	t.Setenv("AppData", cfgHome)
	dir := t.TempDir()
	if out, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput(); err != nil { //nolint:gosec // G204: test runs git in its own temp directory
		t.Fatalf("git init: %v\n%s", err, out)
	}
	t.Chdir(dir)
	return dir
}

func runInitCmd(args ...string) (code int, stdout, stderr string) {
	var o, e bytes.Buffer
	code = run(append([]string{"init"}, args...), strings.NewReader(""), &o, &e)
	return code, o.String(), e.String()
}

func TestInitHelp(t *testing.T) {
	code, stdout, stderr := runInitCmd("--help")
	if code != exitOK || stdout != initUsage || stderr != "" {
		t.Errorf("code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}

func TestInitUsageErrors(t *testing.T) {
	for _, args := range [][]string{{"--agent", "gemini"}, {"extra"}, {"--bogus"}} {
		code, stdout, stderr := runInitCmd(args...)
		if code != exitUsage || stdout != "" || !strings.Contains(stderr, "regreen init:") {
			t.Errorf("%v: code %d, stdout %q, stderr %q", args, code, stdout, stderr)
		}
	}
}

func TestInitOutsideARepository(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Chdir(t.TempDir())
	code, stdout, stderr := runInitCmd()
	if code != exitError || stdout != "" || !strings.Contains(stderr, "git repository") {
		t.Errorf("code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}

func TestInitWritesAndPrints(t *testing.T) {
	dir := initRepo(t)
	code, stdout, stderr := runInitCmd("--agent", "claude-code")
	if code != exitOK || stderr != "" {
		t.Fatalf("code %d, stderr %q", code, stderr)
	}
	for _, want := range []string{
		"created regreen.yml\n", "created .git/hooks/pre-push\n", "created .claude/settings.json\n",
		"Next steps:", "guarantee",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, ".claude", "settings.json")); err != nil {
		t.Error(err)
	}
	// Again: nothing changes, still exit 0.
	code, stdout, _ = runInitCmd("--agent", "claude-code")
	if code != exitOK || strings.Contains(stdout, "created") || !strings.Contains(stdout, "unchanged regreen.yml\n") {
		t.Errorf("second run: code %d\n%s", code, stdout)
	}
}

func TestInitUsesUserConfigAgent(t *testing.T) {
	dir := initRepo(t)
	path, err := userConfigPathForTest()
	if err != nil {
		t.Skip(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("agent: codex\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := runInitCmd(); code != exitOK {
		t.Fatalf("code %d, stderr %q", code, stderr)
	}
	if _, err := os.Stat(filepath.Join(dir, ".codex", "rules", "regreen.rules")); err != nil {
		t.Error(err)
	}
}

func TestInitFlagBeatsUserConfig(t *testing.T) {
	dir := initRepo(t)
	code, stdout, _ := runInitCmd("--agent", "other")
	if code != exitOK || !strings.Contains(stdout, "submit_fix") {
		t.Errorf("code %d\n%s", code, stdout)
	}
	if _, err := os.Stat(filepath.Join(dir, ".claude")); err == nil {
		t.Error("wrote agent files for --agent other")
	}
}

func TestInitBrokenUserConfigIsWarning(t *testing.T) {
	initRepo(t)
	want, err := userConfigPathForTest()
	if err != nil {
		t.Skip(err)
	}
	if err := os.MkdirAll(filepath.Dir(want), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(want, []byte("agent: gemini\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// An agent name init does not know is treated as "other", with a
	// warning: init goes on and gives the hint for other agents.
	code, stdout, stderr := runInitCmd()
	if code != exitOK || !strings.Contains(stderr, `unknown agent "gemini"`) || !strings.Contains(stderr, `treated as "other"`) ||
		!strings.Contains(stdout, "created regreen.yml") || !strings.Contains(stdout, "skipped: Configure your agent") {
		t.Errorf("unknown agent: code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	// A user config that is broken in another way is ignored with a warning.
	if err := os.WriteFile(want, []byte("agent: [x]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr = runInitCmd()
	if code != exitOK || !strings.Contains(stderr, "ignoring the user config") || !strings.Contains(stdout, "regreen.yml") {
		t.Errorf("broken config: code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}

// userConfigPathForTest returns where init will look for the user config.
func userConfigPathForTest() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "regreen", "config.yml"), nil
}

// Every skipped item says so, including the ones that name no file.
func TestInitPrintsSkipped(t *testing.T) {
	dir := initRepo(t)
	if out, err := exec.Command("git", "-C", dir, "config", "core.hooksPath", ".githooks").CombinedOutput(); err != nil { //nolint:gosec // G204: test runs git in its own temp directory
		t.Fatalf("git config: %v\n%s", err, out)
	}
	code, stdout, stderr := runInitCmd("--agent", "other")
	if code != exitOK || stderr != "" {
		t.Fatalf("code %d, stderr %q", code, stderr)
	}
	for _, line := range strings.Split(stdout, "\n") {
		if (strings.Contains(line, "core.hooksPath") || strings.Contains(line, "submit_fix")) && !strings.HasPrefix(line, "skipped: ") {
			t.Errorf("line does not start with skipped: %q", line)
		}
	}
	if !strings.Contains(stdout, "standard input") {
		t.Errorf("stdout lacks the stdin warning:\n%s", stdout)
	}
}
