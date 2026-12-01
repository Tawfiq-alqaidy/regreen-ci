package setup

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Tawfiq-alqaidy/regreen-ci/internal/config"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/policy"
	"github.com/Tawfiq-alqaidy/regreen-ci/internal/vcs"
)

// gitIn runs git in dir with an empty global configuration.
func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...) //nolint:gosec // G204: test helper with test-chosen arguments
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// newRepo makes a hermetic repository with one commit.
func newRepo(t *testing.T) *vcs.Repo {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	dir := t.TempDir()
	gitIn(t, dir, "init", "-q")
	gitIn(t, dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "init")
	repo, err := vcs.Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	return repo
}

func mustRun(t *testing.T, o Options) Result {
	t.Helper()
	res, err := Run(context.Background(), o)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	return res
}

// action returns the action for path, failing when there is none.
func action(t *testing.T, res Result, path string) Action {
	t.Helper()
	for _, a := range res.Actions {
		if a.Path == path {
			return a
		}
	}
	t.Fatalf("no action for %q in %+v", path, res.Actions)
	return Action{}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path) //nolint:gosec // G304: test helper
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestTemplateIsValidConfig(t *testing.T) {
	cfg, err := config.ParseRepo([]byte(regreenTemplate))
	if err != nil {
		t.Fatalf("template does not parse: %v", err)
	}
	if len(cfg.Checks) != 1 || cfg.Checks[0].Name != "lint" || cfg.Checks[0].Run != "make lint" {
		t.Errorf("checks = %+v", cfg.Checks)
	}
	p := cfg.Policy
	if p.MaxChangedLines != 200 || p.MaxDeletedLines != 50 || p.MaxAttempts != 2 || p.EditScope != "files_in_errors" {
		t.Errorf("policy = %+v", p)
	}
	want := []string{".claude/**", ".codex/**", ".mcp.json"}
	if strings.Join(p.ProtectedFiles, ",") != strings.Join(want, ",") {
		t.Errorf("protected_files = %v", p.ProtectedFiles)
	}
	// Hooks, commands and other files under the agents' directories can run
	// or steer the agent, not only the settings files.
	for _, f := range []string{".claude/settings.json", ".claude/settings.local.json", ".claude/hooks/pre.sh",
		".claude/commands/fix.md", ".codex/rules/regreen.rules", ".codex/config.toml", ".mcp.json"} {
		if _, ok := policy.IsProtected(f, p.ProtectedFiles); !ok {
			t.Errorf("%s is not protected by the template", f)
		}
	}
	if !strings.Contains(regreenTemplate, "Replace") {
		t.Error("template does not tell the user to replace the check")
	}
}

func TestFreshRepositoryCreatesEverything(t *testing.T) {
	repo := newRepo(t)
	root := repo.Dir()
	res := mustRun(t, Options{Repo: repo, Agent: "claude-code"})

	for _, p := range []string{"regreen.yml", ".git/hooks/pre-push", ".claude/settings.json"} {
		if a := action(t, res, p); a.Status != "created" {
			t.Errorf("%s: status %q", p, a.Status)
		}
	}
	hook := read(t, filepath.Join(root, ".git", "hooks", "pre-push"))
	if strings.Contains(hook, "\r") {
		t.Error("hook has CR characters")
	}
	if !strings.HasPrefix(hook, "#!/bin/sh\n") || !strings.Contains(hook, "\n# regreen pre-push hook v1\n") {
		t.Errorf("hook = %q", hook)
	}
	if !strings.Contains(hook, `exec regreen verify --pre-push "$1" "$2"`) {
		t.Errorf("hook does not call verify: %q", hook)
	}
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(filepath.Join(root, ".git", "hooks", "pre-push"))
		if err != nil || fi.Mode().Perm() != 0o755 {
			t.Errorf("hook mode = %v, err %v", fi.Mode(), err)
		}
	}
	settings := read(t, filepath.Join(root, ".claude", "settings.json"))
	want := "{\n  \"permissions\": {\n    \"ask\": [\n      \"Bash(git push *)\"\n    ]\n  }\n}\n"
	if settings != want {
		t.Errorf("settings = %q, want %q", settings, want)
	}
	if len(res.NextSteps) == 0 {
		t.Fatal("no next steps")
	}
	steps := strings.Join(res.NextSteps, "\n")
	for _, s := range []string{"bypass", "required", "CODEOWNERS", "regreen mcp", "default branch"} {
		if !strings.Contains(steps, s) {
			t.Errorf("next steps lack %q:\n%s", s, steps)
		}
	}
	// Nothing in .git/config changed.
	if cfg := read(t, filepath.Join(root, ".git", "config")); strings.Contains(cfg, "hooksPath") {
		t.Errorf(".git/config = %q", cfg)
	}
}

func TestRunTwiceChangesNothing(t *testing.T) {
	for _, agent := range []string{"claude-code", "codex"} {
		t.Run(agent, func(t *testing.T) {
			repo := newRepo(t)
			mustRun(t, Options{Repo: repo, Agent: agent})
			snap := snapshot(t, repo.Dir())
			res := mustRun(t, Options{Repo: repo, Agent: agent})
			for _, a := range res.Actions {
				if a.Path != "" && a.Status != "unchanged" {
					t.Errorf("%s: status %q on second run", a.Path, a.Status)
				}
			}
			if got := snapshot(t, repo.Dir()); got != snap {
				t.Errorf("files changed on second run:\n%s\n---\n%s", snap, got)
			}
		})
	}
}

// snapshot returns the contents of the files init writes.
func snapshot(t *testing.T, root string) string {
	t.Helper()
	var b strings.Builder
	for _, p := range []string{"regreen.yml", ".git/hooks/pre-push", ".claude/settings.json", ".codex/rules/regreen.rules"} {
		c, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(p))) //nolint:gosec // G304: test helper
		b.WriteString(p + ":" + string(c) + ":" + errString(err) + "\n")
	}
	return b.String()
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return "missing"
}

func TestExistingForeignHookIsKept(t *testing.T) {
	repo := newRepo(t)
	hook := filepath.Join(repo.Dir(), ".git", "hooks", "pre-push")
	write(t, hook, "#!/bin/sh\necho mine\n")
	res := mustRun(t, Options{Repo: repo})
	a := action(t, res, ".git/hooks/pre-push")
	if a.Status != "skipped" || !strings.Contains(a.Note, "regreen verify --pre-push") {
		t.Errorf("action = %+v", a)
	}
	if got := read(t, hook); got != "#!/bin/sh\necho mine\n" {
		t.Errorf("hook rewritten: %q", got)
	}
}

func TestOwnKnownHookIsReplaced(t *testing.T) {
	old := "#!/bin/sh\n# regreen pre-push hook v1\necho old\n"
	knownHooks = append(knownHooks, old)
	t.Cleanup(func() { knownHooks = knownHooks[:len(knownHooks)-1] })
	repo := newRepo(t)
	hook := filepath.Join(repo.Dir(), ".git", "hooks", "pre-push")
	write(t, hook, old)
	res := mustRun(t, Options{Repo: repo})
	if a := action(t, res, ".git/hooks/pre-push"); a.Status != "updated" {
		t.Errorf("action = %+v", a)
	}
	if read(t, hook) != hookScript {
		t.Error("hook not replaced")
	}
}

// A marker line proves nothing: an extended hook or a foreign hook that
// quotes the marker must be left byte for byte as it is.
func TestHookWithMarkerButNotOursIsKept(t *testing.T) {
	for name, content := range map[string]string{
		"extended":  hookScript + "echo extra\n",
		"quoted":    "#!/bin/sh\n# mine, see \"# regreen pre-push hook v1\"\n",
		"marker":    "#!/bin/sh\n# regreen pre-push hook v1\necho old\n",
		"crlf copy": strings.ReplaceAll(hookScript, "\n", "\r\n"),
	} {
		t.Run(name, func(t *testing.T) {
			repo := newRepo(t)
			hook := filepath.Join(repo.Dir(), ".git", "hooks", "pre-push")
			write(t, hook, content)
			res := mustRun(t, Options{Repo: repo})
			a := action(t, res, ".git/hooks/pre-push")
			if a.Status != "skipped" || !strings.Contains(a.Note, "standard input") {
				t.Errorf("action = %+v", a)
			}
			if read(t, hook) != content {
				t.Error("hook rewritten")
			}
		})
	}
}

func TestSymlinkedHooksDirectoryIsSkipped(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	repo := newRepo(t)
	target := t.TempDir()
	hooks := filepath.Join(repo.Dir(), ".git", "hooks")
	if err := os.RemoveAll(hooks); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, hooks); err != nil {
		t.Fatal(err)
	}
	res := mustRun(t, Options{Repo: repo})
	a := action(t, res, ".git/hooks/pre-push")
	if a.Status != "skipped" || !strings.Contains(a.Note, "symlink") || !strings.Contains(a.Note, "regreen verify --pre-push") {
		t.Errorf("action = %+v", a)
	}
	if entries, _ := os.ReadDir(target); len(entries) != 0 {
		t.Errorf("wrote through the symlink: %v", entries)
	}
}

func TestCustomHooksPathIsSkipped(t *testing.T) {
	repo := newRepo(t)
	custom := filepath.Join(repo.Dir(), ".githooks")
	gitIn(t, repo.Dir(), "config", "core.hooksPath", custom)
	res := mustRun(t, Options{Repo: repo})
	var hook Action
	for _, a := range res.Actions {
		if strings.Contains(a.Note, "core.hooksPath") {
			hook = a
		}
	}
	if hook.Status != "skipped" || !strings.Contains(hook.Note, "regreen verify --pre-push") || !strings.Contains(hook.Note, "standard input") {
		t.Fatalf("actions = %+v", res.Actions)
	}
	if !strings.Contains(hook.Note, `"`) {
		t.Errorf("hooks path is not quoted: %q", hook.Note)
	}
	if _, err := os.Stat(custom); err == nil {
		t.Error("custom hooks directory was written to")
	}
	if _, err := os.Stat(filepath.Join(repo.Dir(), ".git", "hooks", "pre-push")); err == nil {
		t.Error("default hooks directory was written to")
	}
}

func TestExistingRegreenYamlIsRespected(t *testing.T) {
	repo := newRepo(t)
	write(t, filepath.Join(repo.Dir(), "regreen.yaml"), "checks: []\n")
	res := mustRun(t, Options{Repo: repo})
	if a := action(t, res, "regreen.yml"); a.Status != "unchanged" {
		t.Errorf("action = %+v", a)
	}
	if _, err := os.Stat(filepath.Join(repo.Dir(), "regreen.yml")); err == nil {
		t.Error("regreen.yml was created next to regreen.yaml")
	}
	if got := read(t, filepath.Join(repo.Dir(), "regreen.yaml")); got != "checks: []\n" {
		t.Errorf("regreen.yaml rewritten: %q", got)
	}
}

func TestExistingRegreenYmlNeverRewritten(t *testing.T) {
	repo := newRepo(t)
	write(t, filepath.Join(repo.Dir(), "regreen.yml"), "mine\n")
	res := mustRun(t, Options{Repo: repo})
	if a := action(t, res, "regreen.yml"); a.Status != "unchanged" {
		t.Errorf("action = %+v", a)
	}
	if got := read(t, filepath.Join(repo.Dir(), "regreen.yml")); got != "mine\n" {
		t.Errorf("rewritten: %q", got)
	}
}

func TestClaudeSettingsMerge(t *testing.T) {
	repo := newRepo(t)
	path := filepath.Join(repo.Dir(), ".claude", "settings.json")
	write(t, path, `{
  "zeta": {"b": 1, "a": [3, 2]},
  "permissions": {
    "allow": ["Bash(ls)"],
    "ask": ["Bash(rm *)", 7],
    "extra": true
  },
  "alpha": "x"
}`)
	res := mustRun(t, Options{Repo: repo, Agent: "claude-code"})
	if a := action(t, res, ".claude/settings.json"); a.Status != "updated" {
		t.Fatalf("action = %+v", a)
	}
	got := read(t, path)
	want := `{
  "zeta": {
    "b": 1,
    "a": [
      3,
      2
    ]
  },
  "permissions": {
    "allow": [
      "Bash(ls)"
    ],
    "ask": [
      "Bash(rm *)",
      7,
      "Bash(git push *)"
    ],
    "extra": true
  },
  "alpha": "x"
}
`
	if got != want {
		t.Errorf("merged settings:\n%s\nwant:\n%s", got, want)
	}
	var v map[string]any
	if err := json.Unmarshal([]byte(got), &v); err != nil {
		t.Fatal(err)
	}
	// A second run adds nothing.
	res = mustRun(t, Options{Repo: repo, Agent: "claude-code"})
	if a := action(t, res, ".claude/settings.json"); a.Status != "unchanged" {
		t.Errorf("second run: %+v", a)
	}
	if read(t, path) != want {
		t.Error("second run rewrote the file")
	}
	if strings.Count(read(t, path), "git push") != 1 {
		t.Error("rule not present exactly once")
	}
}

func TestClaudeSettingsAddsMissingParts(t *testing.T) {
	repo := newRepo(t)
	path := filepath.Join(repo.Dir(), ".claude", "settings.json")
	write(t, path, `{"model": "x"}`)
	mustRun(t, Options{Repo: repo, Agent: "claude-code"})
	want := "{\n  \"model\": \"x\",\n  \"permissions\": {\n    \"ask\": [\n      \"Bash(git push *)\"\n    ]\n  }\n}\n"
	if got := read(t, path); got != want {
		t.Errorf("got %q", got)
	}
}

func TestClaudeSettingsExistingCoverage(t *testing.T) {
	for name, content := range map[string]string{
		"ask colon form":  `{"permissions":{"ask":["Bash(git push:*)"]}}`,
		"deny space form": `{"permissions":{"deny":["Bash(git push *)"]}}`,
		"deny colon form": `{"permissions":{"deny":["Bash(git push:*)"]}}`,
	} {
		t.Run(name, func(t *testing.T) {
			repo := newRepo(t)
			path := filepath.Join(repo.Dir(), ".claude", "settings.json")
			write(t, path, content)
			res := mustRun(t, Options{Repo: repo, Agent: "claude-code"})
			a := action(t, res, ".claude/settings.json")
			if a.Status != "unchanged" || (strings.Contains(content, "deny") && a.Note == "") {
				t.Errorf("action = %+v", a)
			}
			if read(t, path) != content {
				t.Error("file rewritten")
			}
		})
	}
}

func TestClaudeSettingsInvalidIsSkipped(t *testing.T) {
	for name, content := range map[string]string{
		"not json":           "{not json",
		"empty":              "",
		"array":              "[]",
		"trailing":           `{} {}`,
		"duplicate key":      `{"a":1,"a":2}`,
		"permissions string": `{"permissions":"x"}`,
		"permissions null":   `{"permissions":null}`,
		"ask object":         `{"permissions":{"ask":{}}}`,
		"ask null":           `{"permissions":{"ask":null}}`,
		"deny object":        `{"permissions":{"deny":{}}}`,
		"allow string":       `{"permissions":{"allow":"x"}}`,
		"invalid utf8":       "{\"a\":\"\xff\"}",
		"invalid utf8 key":   "{\"\xff\":1}",
	} {
		t.Run(name, func(t *testing.T) {
			repo := newRepo(t)
			path := filepath.Join(repo.Dir(), ".claude", "settings.json")
			write(t, path, content)
			res := mustRun(t, Options{Repo: repo, Agent: "claude-code"})
			a := action(t, res, ".claude/settings.json")
			if a.Status != "skipped" || a.Note == "" {
				t.Errorf("action = %+v", a)
			}
			if read(t, path) != content {
				t.Error("file rewritten")
			}
		})
	}
}

func TestClaudeLocalSettingsUntouched(t *testing.T) {
	repo := newRepo(t)
	local := filepath.Join(repo.Dir(), ".claude", "settings.local.json")
	write(t, local, "{}")
	mustRun(t, Options{Repo: repo, Agent: "claude-code"})
	if read(t, local) != "{}" {
		t.Error("settings.local.json changed")
	}
}

func TestCodexRules(t *testing.T) {
	repo := newRepo(t)
	path := filepath.Join(repo.Dir(), ".codex", "rules", "regreen.rules")
	res := mustRun(t, Options{Repo: repo, Agent: "codex"})
	a := action(t, res, ".codex/rules/regreen.rules")
	if a.Status != "created" || !strings.Contains(a.Note, "trusted") || !strings.Contains(a.Note, "gaps") {
		t.Errorf("action = %+v", a)
	}
	got := read(t, path)
	for _, s := range []string{`pattern = ["git", "push"]`, `decision = "prompt"`, "# regreen codex rules v1"} {
		if !strings.Contains(got, s) {
			t.Errorf("rules lack %q:\n%s", s, got)
		}
	}
	if strings.Contains(got, "forbidden") && strings.Contains(got, `decision = "forbidden"`) {
		t.Error("rule forbids instead of prompting")
	}
	if _, err := os.Stat(filepath.Join(repo.Dir(), ".claude")); err == nil {
		t.Error("codex run wrote .claude")
	}

	// Own file with the marker is replaced; a foreign file is kept.
	oldRules := "# regreen codex rules v1\nold\n"
	knownCodexRules = append(knownCodexRules, oldRules)
	t.Cleanup(func() { knownCodexRules = knownCodexRules[:len(knownCodexRules)-1] })
	write(t, path, oldRules)
	res = mustRun(t, Options{Repo: repo, Agent: "codex"})
	if a := action(t, res, ".codex/rules/regreen.rules"); a.Status != "updated" {
		t.Errorf("action = %+v", a)
	}
	// The marker alone does not make a file ours.
	extended := codexRules + "# mine\n"
	write(t, path, extended)
	res = mustRun(t, Options{Repo: repo, Agent: "codex"})
	if a := action(t, res, ".codex/rules/regreen.rules"); a.Status != "skipped" {
		t.Errorf("extended: %+v", a)
	}
	if read(t, path) != extended {
		t.Error("extended rules file rewritten")
	}
	write(t, path, "# mine\n")
	res = mustRun(t, Options{Repo: repo, Agent: "codex"})
	if a := action(t, res, ".codex/rules/regreen.rules"); a.Status != "skipped" {
		t.Errorf("action = %+v", a)
	}
	if read(t, path) != "# mine\n" {
		t.Error("foreign rules file rewritten")
	}
}

func TestOtherAndUnsetAgentPrintHint(t *testing.T) {
	for _, agent := range []string{"", "other"} {
		repo := newRepo(t)
		res := mustRun(t, Options{Repo: repo, Agent: agent})
		var hint Action
		for _, a := range res.Actions {
			if a.Path == "" {
				hint = a
			}
		}
		if !strings.Contains(hint.Note, "git push") || !strings.Contains(hint.Note, "submit_fix") {
			t.Errorf("agent %q: hint = %+v", agent, hint)
		}
		for _, d := range []string{".claude", ".codex"} {
			if _, err := os.Stat(filepath.Join(repo.Dir(), d)); err == nil {
				t.Errorf("agent %q wrote %s", agent, d)
			}
		}
	}
}

func TestUnknownAgentIsAnError(t *testing.T) {
	repo := newRepo(t)
	if _, err := Run(context.Background(), Options{Repo: repo, Agent: "gemini"}); err == nil {
		t.Error("want an error")
	}
}

func TestSymlinkedAgentDirectoryIsSkipped(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	for _, c := range []struct{ agent, dir, path string }{
		{"claude-code", ".claude", ".claude/settings.json"},
		{"codex", ".codex", ".codex/rules/regreen.rules"},
	} {
		t.Run(c.agent, func(t *testing.T) {
			repo := newRepo(t)
			outside := t.TempDir()
			if err := os.Symlink(outside, filepath.Join(repo.Dir(), c.dir)); err != nil {
				t.Fatal(err)
			}
			res := mustRun(t, Options{Repo: repo, Agent: c.agent})
			a := action(t, res, c.path)
			if a.Status != "skipped" || !strings.Contains(a.Note, "symlink") {
				t.Errorf("action = %+v", a)
			}
			entries, _ := os.ReadDir(outside)
			if len(entries) != 0 {
				t.Errorf("wrote through the symlink: %v", entries)
			}
		})
	}
}

func TestSymlinkedLeafIsSkipped(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	repo := newRepo(t)
	outside := filepath.Join(t.TempDir(), "target.json")
	write(t, outside, "{}")
	write(t, filepath.Join(repo.Dir(), ".claude", "keep"), "")
	if err := os.Symlink(outside, filepath.Join(repo.Dir(), ".claude", "settings.json")); err != nil {
		t.Fatal(err)
	}
	res := mustRun(t, Options{Repo: repo, Agent: "claude-code"})
	if a := action(t, res, ".claude/settings.json"); a.Status != "skipped" {
		t.Errorf("action = %+v", a)
	}
	if read(t, outside) != "{}" {
		t.Error("wrote through the symlink")
	}
}

func TestSymlinkedHookIsSkipped(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	repo := newRepo(t)
	outside := filepath.Join(t.TempDir(), "hook")
	write(t, outside, "# regreen pre-push hook v1\n")
	hook := filepath.Join(repo.Dir(), ".git", "hooks", "pre-push")
	if err := os.MkdirAll(filepath.Dir(hook), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, hook); err != nil {
		t.Fatal(err)
	}
	res := mustRun(t, Options{Repo: repo})
	if a := action(t, res, ".git/hooks/pre-push"); a.Status != "skipped" {
		t.Errorf("action = %+v", a)
	}
	if read(t, outside) != "# regreen pre-push hook v1\n" {
		t.Error("wrote through the symlink")
	}
}

// stubRegreen puts a fake regreen on PATH that records its arguments and
// standard input and exits with REGREEN_STUB_EXIT.
func stubRegreen(t *testing.T) (out string) {
	t.Helper()
	bin := t.TempDir()
	out = filepath.Join(t.TempDir(), "out")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$REGREEN_STUB_OUT.args\"\ncat > \"$REGREEN_STUB_OUT.stdin\"\nexit \"${REGREEN_STUB_EXIT:-0}\"\n"
	if err := os.WriteFile(filepath.Join(bin, "regreen"), []byte(script), 0o750); err != nil { //nolint:gosec // G306: a test stub must be executable
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("REGREEN_STUB_OUT", out)
	return out
}

// pushSetup returns a repository with the hook installed and a bare remote.
func pushSetup(t *testing.T) (repo *vcs.Repo, remote string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the stub regreen is a sh script")
	}
	repo = newRepo(t)
	mustRun(t, Options{Repo: repo})
	remote = t.TempDir()
	gitIn(t, remote, "init", "-q", "--bare")
	return repo, remote
}

func TestInstalledHookRunsVerify(t *testing.T) {
	repo, remote := pushSetup(t)
	out := stubRegreen(t)
	gitIn(t, repo.Dir(), "push", remote, "HEAD:refs/heads/main")
	args := strings.Fields(read(t, out+".args"))
	if len(args) != 4 || args[0] != "verify" || args[1] != "--pre-push" || args[2] != remote || args[3] != remote {
		// Git passes the remote name, which is the path here, and its URL.
		t.Errorf("args = %q", args)
	}
	stdin := read(t, out+".stdin")
	if !strings.HasPrefix(stdin, "HEAD ") && !strings.HasPrefix(stdin, "refs/heads/") {
		t.Errorf("stdin = %q", stdin)
	}
	if !strings.Contains(stdin, "refs/heads/main") {
		t.Errorf("stdin lacks the pushed ref: %q", stdin)
	}
}

func TestInstalledHookBlocksOnFailure(t *testing.T) {
	repo, remote := pushSetup(t)
	stubRegreen(t)
	t.Setenv("REGREEN_STUB_EXIT", "1")
	cmd := exec.Command("git", "push", remote, "HEAD:refs/heads/main") //nolint:gosec // G204: test arguments
	cmd.Dir = repo.Dir()
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Errorf("push succeeded despite a failing hook:\n%s", out)
	}
	if got := gitIn(t, remote, "for-each-ref"); got != "" {
		t.Errorf("remote received refs: %q", got)
	}
}

func TestInstalledHookBlocksWithoutRegreen(t *testing.T) {
	repo, remote := pushSetup(t)
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Dir(gitPath))
	if _, err := exec.LookPath("regreen"); err == nil {
		t.Skip("a real regreen is next to git")
	}
	cmd := exec.Command("git", "push", remote, "HEAD:refs/heads/main") //nolint:gosec // G204: test arguments
	cmd.Dir = repo.Dir()
	var buf bytes.Buffer
	cmd.Stderr = &buf
	if err := cmd.Run(); err == nil {
		t.Errorf("push succeeded without regreen:\n%s", buf.String())
	}
	if !strings.Contains(buf.String(), "regreen is not installed") {
		t.Errorf("stderr = %q", buf.String())
	}
	if got := gitIn(t, remote, "for-each-ref"); got != "" {
		t.Errorf("remote received refs: %q", got)
	}
}

// Everything the merge does not understand comes through byte for byte
// (only re-indented), including numbers and strings that json.Marshal would
// rewrite.
func TestClaudeSettingsPreservesValues(t *testing.T) {
	repo := newRepo(t)
	path := filepath.Join(repo.Dir(), ".claude", "settings.json")
	write(t, path, `{"big":12345678901234567890123,"f":1.50e+10,"u":"caf\u00e9 \u2028 é","esc":"a\"b\\c\/d","html":"<a>&</a>",`+
		`"permissions":{"allow":["Bash(ls)"],"deny":["Bash(rm *)"],"ask":["Bash(a<b>&c)","x\u2028y"]}}`)
	mustRun(t, Options{Repo: repo, Agent: "claude-code"})
	got := read(t, path)
	for _, want := range []string{
		"12345678901234567890123", "1.50e+10", `"caf\u00e9 \u2028 é"`, `"a\"b\\c\/d"`, `"<a>&</a>"`,
		`"Bash(a<b>&c)"`, `"x\u2028y"`, `"Bash(ls)"`, `"Bash(rm *)"`, `"Bash(git push *)"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("merged file lacks %s:\n%s", want, got)
		}
	}
	var v struct {
		Permissions struct{ Allow, Deny, Ask []string }
	}
	if err := json.Unmarshal([]byte(got), &v); err != nil {
		t.Fatal(err)
	}
	if len(v.Permissions.Allow) != 1 || len(v.Permissions.Deny) != 1 || len(v.Permissions.Ask) != 3 {
		t.Errorf("permissions = %+v", v.Permissions)
	}
}

func TestClaudeSettingsKeepsFileMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("file modes mean nothing on Windows")
	}
	repo := newRepo(t)
	path := filepath.Join(repo.Dir(), ".claude", "settings.json")
	write(t, path, `{}`)
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	mustRun(t, Options{Repo: repo, Agent: "claude-code"})
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, err %v", fi.Mode(), err)
	}
	if !strings.Contains(read(t, path), "git push") {
		t.Error("rule not added")
	}
}
