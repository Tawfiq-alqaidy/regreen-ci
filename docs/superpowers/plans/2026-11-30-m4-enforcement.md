# M4: Enforcement Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** `regreen verify` judges the regreen fix commits of a push against the base-branch policy (in CI and from a pre-push hook), `regreen init` sets up a repository (config template, pre-push hook, agent permission hints), and the docs tell maintainers how to make the check binding with branch protection and CODEOWNERS.

**Architecture:** The judgement `submit_fix` already makes (one tree against the policy; the edit-scope files of a chain root) moves into a small shared package `internal/judge`, so the local tool and `verify` cannot disagree. A new package `internal/verify` walks the commits of a push, finds the regreen fix commits and judges each one. `internal/setup` holds what `init` writes. `cmd/regreen` gains the `verify` and `init` subcommands.

**Tech Stack:** Go 1.27.4, existing packages (`vcs`, `policy`, `config`, `ci`, `ci/github`, `failure`, `fix`), git ≥ 2.39. No new dependency.

**Spec:** `docs/superpowers/specs/regreen-ci-brief.md` (sections 2, 3, 4, 6, 7; M4 in section 8). Also binding: `docs/ARCHITECTURE.md` "Notes for M4".

## Global Constraints

- Never trust the agent. In CI the checkout, its `.git/config`, and the pushed commits are whatever the pusher made them; locally the agent can write the working tree, `.git` and the state file. The only truth is git objects and the policy read from the base branch as a git object.
- `verify` reads policy from the base branch, never from the pushed commit, the working tree or the index.
- The always-protected paths are hardcoded in `internal/policy`; nothing in M4 may add a way to remove them.
- `verify` and `submit_fix` must give the same verdict for the same commits: one implementation of the judgement (`internal/judge`), the same `vcs.DiffTrees` flags and 8 MiB cap, the same parser, the same trailer reading (`vcs.Chain`, `vcs.Log`).
- Every git call goes through the single hardened helper in `internal/vcs/git.go` (pinned `-c` flags and environment). No other way to run git.
- Never log tokens, never write them to disk. Remote URLs in output have userinfo removed. Text that comes from commits, file names, CI logs or command output is untrusted: quote it (`%q`) in messages and escape it in GitHub workflow commands.
- `verify` prints its report to stdout and diagnostics to stderr. `regreen mcp` keeps stdout for the protocol only (unchanged).
- Pass `context.Context` through all I/O. Wrap errors with context.
- Unit tests do not touch the network: temp repositories with a local bare remote behind the ssh stand-in, the fake `ci.Provider`. Tests pass on Linux, macOS and Windows: no `sh`/`grep`/`sed` in test commands except git hooks (which git runs through its own shell), `filepath` for OS paths.
- regreen never merges, never force-pushes, never pushes to the default branch. `init` never overwrites a file it did not write and never edits `.git/config`.
- Every behavior has a test. `make check` passes at the end of every task.
- Small focused commits; each message ends with the Co-Authored-By line of the model that wrote it.

## Maintainer decisions (2026-11-30)

| # | Question | Answer |
|---|---|---|
| M1 | Which commits `verify` and the pre-push hook judge | **Fix commits only**: every commit with a `Regreen-Fix` trailer, judged the way `submit_fix` judges it. Ordinary commits are left to human review and CODEOWNERS. |
| M2 | Agent permission rule for `git push` | **Ask**: the agent needs the developer's approval for each direct push. Not deny, and `git commit` is not restricted. |
| M3 | `edit_scope` in `verify` | **Fetch the original failure's logs through the CI provider and fail closed** when they cannot be read. |

## Assumptions (not separately approved; listed in the milestone summary)

- A1. "Base branch" means the remote's default branch (as in M3, D45), also for a pull request stacked on another branch: the policy is read from `git ls-remote --symref <remote> HEAD`. `--base <commit>` overrides it for other CI systems.
- A2. The range of a push is `merge-base(base, head)..head`, all commits reachable (not only first parents). A range with no fix commit passes without needing a `regreen.yml`.
- A3. A fix commit is judged against the previous attempt commit of its chain (or the chain root when there is none), which is exactly the "failing commit" `submit_fix` diffs against. Its attempt budget is the number of `Regreen-Attempt` commits below it in the chain.
- A4. A fix commit must have exactly one parent, and its chain must reach a root (a commit without `Regreen-Fix`) inside available history; a shallow boundary inside a chain is a failure with a message to fetch full history.
- A5. `verify` exit codes: 0 pass, 1 the push breaks the policy **or** verify could not decide (both block), 2 usage error. The two cases print different first lines.
- A6. In GitHub Actions, `verify` finds the head from the `pull_request` event payload (`pull_request.head.sha`), else `GITHUB_SHA`; the repository from `GITHUB_REPOSITORY`. Other providers pass `--head` and `--repo`.
- A7. `init` writes the pre-push hook to `.git/hooks/pre-push` only when `core.hooksPath` is unset and no foreign hook exists; otherwise it prints the line to add. The hook calls `regreen` from `PATH` and blocks the push when it is missing.
- A8. `init` writes a `regreen.yml` template (one placeholder check, the default policy written out, the agent config files added to `protected_files`) only when none exists. Presets are M5.
- A9. `init` writes Claude Code's project settings (`.claude/settings.json`: ask for `git push`) and a Codex project rules file (`.codex/rules/regreen.rules`: prompt for `git push`); for other agents it prints the rule in words. It does not register the MCP server; it prints how.
- A10. This repository starts using regreen on itself: a `regreen.yml` and a `verify` job in CI that runs the pull request's own build of regreen. That is weaker than a pinned release (the pull request can change verify itself); it is stated in the docs.
- A11. `fix` asks the remote for branch tips (`git ls-remote --heads`) instead of reading local remote-tracking refs (D78, deferred from M3), and runs its mutating git steps without cancellation so a shutdown cannot leave a stale lock.

## File structure

```
internal/vcs/
  range.go        MergeBase, Range, IsShallow
  remote.go       RemoteHeads (ls-remote --heads)
  hooks.go        HooksDir (core.hooksPath aware), GitDir
internal/judge/
  judge.go        Reason, Tree (one tree against the policy), ErrorFiles (edit-scope files of a root)
internal/verify/
  verify.go       Options, Request, Result, Run
  report.go       text report and GitHub workflow commands (escaped)
  prepush.go      ParsePrePush (the hook's stdin lines)
internal/setup/
  setup.go        Options, Result, Run
  hook.go         the pre-push hook script and its installation
  agents.go       Claude Code settings merge, Codex rules file, printed hints
  template.go     the regreen.yml template
cmd/regreen/
  verify.go       `regreen verify`
  init.go         `regreen init`
internal/e2e/     hardening rows for M4
docs/ENFORCEMENT.md
```

Dependency direction: `cmd → {verify, setup, mcpserver}`; `verify → {judge, vcs, ci, config, policy}`; `fix → judge`; `judge → {vcs, ci, config, failure, policy}`; `setup → {vcs, config}`. `policy`, `ci`, `failure` stay pure.

---

### Task 1: `internal/vcs` additions

**Files:** Create `internal/vcs/{range.go,remote.go,hooks.go}` and tests.

**Interfaces (Produces):**

```go
func (r *Repo) MergeBase(ctx context.Context, a, b string) (string, error)      // full-hex inputs; error when there is none
func (r *Repo) Range(ctx context.Context, base, head string, limit int) ([]Commit, error) // commits reachable from head and not from base, newest first, every parent listed
func (r *Repo) IsShallow(ctx context.Context) (bool, error)                     // git rev-parse --is-shallow-repository
func (r *Repo) RemoteHeads(ctx context.Context, remote string) (map[string]string, error) // branch -> commit, from git ls-remote --heads
func (r *Repo) HooksDir(ctx context.Context) (dir string, custom bool, err error) // custom = core.hooksPath is set (any scope)
func (r *Repo) GitCommonDir(ctx context.Context) (string, error)                // absolute
```

**Requirements:**

- [ ] `Range`: `git log -z --format=<the same format Log uses> <head> --not <base>` through the helper, **without** `--first-parent`, parsed by the existing `parseLog`. `limit` caps the number of commits; more than `limit` is an error (not a truncated list). `Commit.Parents` lists every parent. Both arguments must be full hex.
- [ ] `RemoteHeads`: parse `<sha>\trefs/heads/<name>` lines of `git ls-remote --heads -- <remote>`; every sha must be full hex and every name must pass `requireBranch` (an invalid line is an error, not skipped); cap the output and the number of branches (10,000).
- [ ] `HooksDir`: when `git config --get core.hooksPath` has a value, return it resolved (relative values are relative to the working tree root) with `custom = true`; otherwise `<common dir>/hooks` with `custom = false`. Read the config with the hardened helper; do not use `rev-parse --git-path hooks` (the helper pins nothing there, but tests must show the answer is right in a linked worktree: the hooks directory of the main repository).
- [ ] Tests: merge base of diverged branches and of unrelated histories (error); `Range` over a merge commit lists both parents and the commits of the merged side; `Range` honours replace-ref pinning (a planted replace ref does not change it); the limit; `RemoteHeads` against the bare remote, including a hostile branch name on the remote (error); `IsShallow` on a shallow clone made with `git clone --depth 1 file://…`; `HooksDir` default, with `core.hooksPath` relative and absolute, and from a linked worktree.
- [ ] Commit.

### Task 2: `internal/judge` and the refactor of `fix`

**Files:** Create `internal/judge/{judge.go,judge_test.go}`; modify `internal/fix/{autofix.go,failure.go,submit.go}` minimally.

**Interfaces (Produces):**

```go
package judge

type Reason = policy.Reason // Rule, File, Line, Message

// Tree judges tree (a commit or tree) against base (a commit) with the policy.
// A diff over the size cap or one the parser refuses is a reason
// (policy.RuleInvalidDiff), not an error.
func Tree(ctx context.Context, repo *vcs.Repo, base, tree string, rules policy.Rules, errorFiles []string, attemptsUsed int) ([]Reason, error)

// ErrorFiles returns the files a fix of root may edit: the union of the known
// files named by every failed step of root's CI, sorted. status may be nil
// (then the provider is asked). A root whose CI is not a failure, a provider
// error, or a step that resolves to another commit is an error.
func ErrorFiles(ctx context.Context, prov ci.Provider, repo ci.Repo, root string, status *ci.CommitStatus, checks []config.Check, known map[string]struct{}) ([]string, error)
```

**Requirements:**

- [ ] Move the bodies of `fix.(*Service).judge` and `fix.(*Service).rootErrorFiles` into these two functions without changing behaviour or messages. `fix` keeps its own caches (`rootFiles`, `statuses`), its timeout on `CommitStatus` and its `Reason` type conversion, and calls `judge.Tree` / `judge.ErrorFiles`. Nothing else in `fix` changes.
- [ ] **No existing test in `internal/fix`, `internal/mcpserver` or `internal/e2e` may be edited to make it pass.** They are the proof the refactor changed nothing. Run them before and after and say so in the report.
- [ ] `judge` unit tests (temp repo, fake provider): a clean tree passes; each rule class produces its reason; oversized and unparsable diffs give `invalid_diff`; `ErrorFiles` unions several failed steps, refuses a passing root, a provider error, and a step log naming another commit; `status` non-nil skips `CommitStatus`.
- [ ] `judge` must not import `fix`, `state` or `mcpserver`.
- [ ] Commit.

### Task 3: `internal/verify`

**Files:** Create `internal/verify/{verify.go,report.go,prepush.go}` and tests, with a `helper_test.go` (temp repos, fake provider).

**Interfaces (Consumes):** Tasks 1–2; `vcs.Chain`, `vcs.Log`, `vcs.ShowFile`, `vcs.ListFiles`, `vcs.RemoteDefault`, `vcs.EnsureCommit`, `config.ParseRepo`.

**(Produces):**

```go
package verify

type Options struct {
    Repo     *vcs.Repo
    Provider func(context.Context) (ci.Provider, error) // called at most once, only when a fix commit needs edit-scope files
    CIRepo   ci.Repo                                     // which repository the provider is asked about
    Remote   string                                      // default "origin"
    Logger   *slog.Logger
}
type Request struct {
    Head string // full hex; required
    Base string // full hex; "" = the remote default branch tip (assumption A1)
}
type CommitVerdict struct {
    Commit  string
    Against string          // the commit it was diffed against
    Attempt int             // 1-based number of this attempt in its chain, 0 for a non-attempt fix commit
    Reasons []judge.Reason  // empty = passes
}
type Result struct {
    OK          bool
    Base, Head  string
    BaseBranch  string            // "" when Request.Base was given
    FixCommits  []CommitVerdict   // oldest first; empty when the range holds no fix commit
    Message     string            // one line for humans
}
const RuleNotLinear = "unexpected_commits" // same string as fix.RuleUnexpectedCommits
func Run(ctx context.Context, o Options, req Request) (Result, error)

type PushedRef struct{ LocalRef, LocalSHA, RemoteRef, RemoteSHA string }
func ParsePrePush(r io.Reader) ([]PushedRef, error) // git's pre-push stdin; strict
func (p PushedRef) Deletes() bool                    // LocalSHA is all zeros
```

**Requirements (`Run`), in this order:**

- [ ] 1. `Head` (and `Base` if given) must be full hex and exist. When `Base == ""`: `RemoteDefault(Remote)` then `EnsureCommit`; that commit is the base and its branch name goes into the result.
- [ ] 2. `mb = MergeBase(base, head)`; `commits = Range(mb, head, 5000)`. No commit with `HasFix` → `OK`, message "no regreen fix commits in this push", **without** reading `regreen.yml` or calling the provider.
- [ ] 3. Policy and checks: `ShowFile(base, "regreen.yml", 1<<20)` → `config.ParseRepo`. Missing or invalid → error (verify could not decide): "there are regreen fix commits but no valid regreen.yml on the base branch".
- [ ] 4. For every fix commit `c` in the range (oldest first): `chain = Chain(c)`. An error from `Chain` (walk cap, shallow boundary) is returned as an error; when `IsShallow` is true the message says to fetch full history (`fetch-depth: 0` for GitHub Actions). If `c` has other than one parent, or any chain commit has other than one parent → a `RuleNotLinear` reason for `c` and no further judgement of `c`.
- [ ] 5. For `c` with a linear chain: `against` = the nearest chain commit strictly below `c` that has `Attempt`, else `chain.Root`; `attemptsUsed` = the number of `Attempt` commits strictly below `c`; `errorFiles` = `judge.ErrorFiles(prov, CIRepo, chain.Root, nil, cfg.Checks, ListFiles(chain.Root))`, cached per root for the run; `reasons = judge.Tree(repo, against, c, cfg.Policy, errorFiles, attemptsUsed)`. A commit whose diff against `against` is empty (`policy.RuleEmptyDiff` as the only reason) passes **only** when it is an attempt commit directly on top of non-attempt fix commits (the empty attempt commit `submit_fix` makes after an autofix); otherwise the reason stands.
- [ ] 6. `OK` is true exactly when every verdict has no reasons. A provider or git error is an error, never a pass.
- [ ] `ParsePrePush`: each line is exactly four space-separated fields, shas are 40 or 64 hex (all zeros allowed), refs are non-empty without whitespace or control characters; at most 1000 lines; anything else is an error.
- [ ] `report.go`: `func Text(w io.Writer, r Result)` prints the verdict line, then per failing commit its short hash and each reason as `rule: file:line: message` with every commit-derived string quoted; `func GitHubAnnotations(w io.Writer, r Result)` prints one `::error file=…,line=…,title=regreen <rule>::<message>` per reason with data and property values escaped exactly as GitHub documents (`%` → `%25`, `\r` → `%0D`, `\n` → `%0A`; in properties also `:` → `%3A` and `,` → `%2C`). Test that a file name and a message containing `\n::error::` and `%0A` cannot start another command.
- [ ] **Tests (temp repos, fake provider):** a push with only ordinary commits passes with no config on the base and no provider call; the exact commits `fix.Service.SubmitFix` would make pass (build them in the test with the same message shape: an autofix commit, then an attempt commit; and the autofix-only shape with an empty attempt commit); a hand-made fix commit that touches a protected file, adds a forbidden pattern, exceeds `max_deleted_lines`, or edits a file outside the root's error files is rejected with the right rule, file and line; add-then-remove of a protected file across two fix commits is rejected (the first commit fails); a third attempt with `max_attempts: 2` is rejected with `max_attempts`; a second attempt is judged against the first attempt, not the root (150 + 150 changed lines pass under a 200 limit); a merge commit carrying `Regreen-Fix` is rejected; a relaxed `regreen.yml` in the pushed commits changes nothing (base rules apply) and a fix commit that edits `regreen.yml` is rejected; fix commits but no `regreen.yml` on the base → error; provider error → error; a shallow clone cut inside a chain → error mentioning full history; a stacked range (base far behind) judges every fix commit in it; a planted replace ref does not hide a fix commit.
- [ ] Commit.

### Task 4: `regreen verify`

**Files:** Create `cmd/regreen/verify.go`, `verify_test.go`; modify `cmd/regreen/app.go` (help text, `plannedCommands`).

**Requirements:**

- [ ] Usage: `regreen verify [--head <commit>] [--base <commit>] [--repo <host/owner/name>] [--remote <name>]` and `regreen verify --pre-push <remote-name> <remote-url>` (the two arguments git passes to the hook; the pushed refs come on stdin). `--help` prints usage and an example GitHub Actions job to stdout, exit 0. Flag parsing with the standard `flag` package (`flag.NewFlagSet` with `ContinueOnError`, output to stderr); unknown flags or extra arguments → exit 2.
- [ ] Head: `--head`, else in GitHub Actions (`GITHUB_ACTIONS=true`) `pull_request.head.sha` from the JSON at `GITHUB_EVENT_PATH` (read at most 4 MiB; only that one field is used and it must be full hex), else `GITHUB_SHA`, else `HEAD`. Abbreviated or symbolic `--head`/`--base` values are refused (full hex only), except that omitting them uses the defaults above.
- [ ] CI repository: `--repo`, else `GITHUB_REPOSITORY` with host `github.com`, else `ci.ParseRemote` of the remote's URL.
- [ ] Provider: lazily `github.Token` then `github.New` (the same wiring `regreen mcp` uses; share the helper).
- [ ] Output: `verify.Text` to stdout; when `GITHUB_ACTIONS=true` also `verify.GitHubAnnotations`. Exit 0 when `OK`; exit 1 with first line `regreen verify: FAILED` when the policy is broken; exit 1 with first line `regreen verify: could not verify` (on stderr, with the error) when `Run` returned an error; exit 2 on usage errors.
- [ ] `--pre-push`: `verify.ParsePrePush(stdin)`; for each ref that is not a delete, `Run` with `Head = LocalSHA`, `Base = ""`, `Remote = <remote-name>` (validated as a configured remote). All refs must pass. A push of zero refs passes. The remote URL argument is not used for anything but must not be printed unscrubbed.
- [ ] `mcp`'s neighbours in help: `verify` is no longer "(planned)".
- [ ] Tests (in-process `run(...)` with temp repos, a fake provider injected through a package-level variable the way `readBuildInfo` is): each exit code and first line; head taken from a fake event file, from `GITHUB_SHA`, from `HEAD`; a malformed event file is an error; `--pre-push` with a passing push, a failing fix commit, a deleted ref, and malformed stdin; GitHub annotations appear only under `GITHUB_ACTIONS=true`; nothing is written to stdout besides the report.
- [ ] Commit.

### Task 5: `internal/setup` and `regreen init`

**Files:** Create `internal/setup/{setup.go,hook.go,agents.go,template.go}` and tests; `cmd/regreen/init.go`, `init_test.go`; modify `cmd/regreen/app.go`.

Read first: `.superpowers/sdd/2026-11-30-m4-enforcement/agent-config-facts.md` (the verified, current formats of Claude Code settings and Codex rules; do not rely on memory for them).

**Interfaces (Produces):**

```go
package setup

type Options struct {
    Repo   *vcs.Repo
    Agent  string // "claude-code", "codex", "other", or "" (write nothing agent-specific; print all hints)
}
type Action struct {
    Path   string // repo-relative, slash-separated; "" for a printed hint
    Status string // "created", "updated", "unchanged", "skipped"
    Note   string // why skipped, or what the user must do
}
type Result struct {
    Actions   []Action
    NextSteps []string // printed in order after the actions
}
func Run(ctx context.Context, o Options) (Result, error)
```

**Requirements:**

- [ ] **`regreen.yml`** (working tree root): created only when neither `regreen.yml` nor `regreen.yaml` exists. The template is embedded with `go:embed`, is valid for `config.ParseRepo` (a test parses it), has one check named `lint` with `run: make lint` and a comment telling the user to replace it, every policy key written with its default value and a one-line comment, and `protected_files` containing `.claude/settings.json`, `.codex/rules/**` and `.mcp.json`. Existing file → `unchanged`, never rewritten.
- [ ] **Pre-push hook:** `dir, custom := HooksDir`. `custom` → `skipped`, with a note naming the hooks path and the exact line to add to the project's own pre-push hook. Otherwise write `<dir>/pre-push` (mode 0755) when it is absent, or when it exists and contains the marker line `# regreen pre-push hook v1` (then replace it → `updated`/`unchanged`); a different existing hook → `skipped` with the line to add. The script (LF endings, `#!/bin/sh`): the marker; if `regreen` is not on `PATH`, print to stderr that the push is blocked because regreen is not installed and how to remove the hook, exit 1; otherwise `exec regreen verify --pre-push "$1" "$2"`. Nothing in `.git/config` is changed.
- [ ] **Claude Code** (`Agent == "claude-code"`): `.claude/settings.json`: create it, or merge into it, so that the ask-rule for `git push` from agent-config-facts.md is present exactly once; every other key and rule in an existing file is preserved (decode into `map[string]json.RawMessage` layers; re-encode with two-space indentation and a final newline). A file that is not valid JSON, or whose `permissions` / `permissions.ask` has another type, is `skipped` with a note, never rewritten. Never touch `.claude/settings.local.json`.
- [ ] **Codex** (`Agent == "codex"`): `.codex/rules/regreen.rules` created with the prompt rule(s) for `git push` from agent-config-facts.md and a header comment; an existing file with the marker comment is replaced, any other existing file is `skipped`. The note says the project's `.codex/` layer must be trusted in Codex for the rules to load and that Codex's matching has documented gaps.
- [ ] **Other / unset:** a printed hint (no file): the agent must ask before `git push`; all fixes go through `submit_fix`.
- [ ] **Next steps** (always): commit the new files and get `regreen.yml` onto the default branch (it has no effect before that); register the MCP server (`regreen mcp`; see docs/MCP.md); add the `verify` job to CI and make it a required check; add CODEOWNERS entries (see docs/ENFORCEMENT.md). The text must say plainly that the agent settings and the hook are local hints an agent can bypass, and that the required CI check is the guarantee.
- [ ] `init` writes only inside the working tree and the hooks directory; every path is built with `filepath.Join` from the repository root and checked not to pass through a symlink (`Lstat` each existing component); a symlinked `.claude` or `.codex` is `skipped`.
- [ ] `regreen init [--agent claude-code|codex|other]`: when `--agent` is absent, use the user config's `agent` (`config.LoadUser`), else "". Prints one line per action (`created .claude/settings.json`) then the next steps, to stdout. Exit 0 unless an error occurred; a skipped item is not an error. `--help` prints usage. `init` leaves `plannedCommands`.
- [ ] Tests: fresh repository → every file created, the hook is executable (non-Windows) and has LF endings; running twice changes nothing (`unchanged`); existing foreign hook, `core.hooksPath` set, invalid `.claude/settings.json`, existing settings with other keys and an existing ask list (preserved, rule added once), existing `regreen.yaml`, symlinked `.claude` (non-Windows); **the installed hook works**: in a temp repo with the hook installed and a stub `regreen` script on `PATH`, `git push` runs it with the two arguments and stdin, and a non-zero exit blocks the push (skip on Windows); with no `regreen` on `PATH` the push is blocked with the message.
- [ ] Commit.

### Task 6: `fix` asks the remote for branch tips; mutating git steps survive cancellation

**Files:** Modify `internal/fix/{wait.go,service.go,submit.go,autofix.go}` and tests.

**Requirements:**

- [ ] `targetBranch` (which branch a failing commit belongs to) and `checkTip`/`branchAt` (is the failing commit still the tip; is HEAD the pushed tip) use `vcs.RemoteHeads(remote)` instead of local remote-tracking refs. One `ls-remote` per tool call at most (cache it in the call's context/`fixContext`). `checkoutTracks` (which upstream the developer's branch has) stays local: it is about the developer's checkout, not the remote.
- [ ] Behaviour to keep, now against the remote's real state: an unpushed autofix commit still resolves; `alreadyPushed` when the remote tip is the workdir HEAD carrying this failure's attempt; a stale failure ID is refused; the default branch is refused.
- [ ] New behaviour to test: local remote-tracking refs rewritten by the agent (pointing another branch at the commit, or moving the real one away) no longer change the target branch or let a stale ID resolve; a branch advanced on the remote by someone else is noticed without a local fetch.
- [ ] After a successful push, do not depend on the local remote-tracking ref being updated.
- [ ] Mutating git steps (`StageAll`, `Commit`, `Push`, `SetAside`, `RestoreClean`, worktree add/checkout) run under `context.WithoutCancel` of the call context with their own generous timeout (2 minutes; push 5 minutes), so a shutdown or client disconnect cannot kill git while it holds a lock. Check commands stay cancellable. Test: cancelling the call during a slow pre-push hook still completes or cleanly fails the push and leaves no `index.lock`.
- [ ] No existing e2e or fix test may be weakened; tests that planted local tracking refs to simulate remote state are rewritten to change the remote itself.
- [ ] Update D78 in `docs/DECISIONS.md` in this task (it is no longer deferred) and the trust-model bullet in `docs/ARCHITECTURE.md`.
- [ ] Commit.

### Task 7: end-to-end hardening rows, self-hosting, documentation

**Files:** Modify `internal/e2e/*_test.go`; create `regreen.yml`, `docs/ENFORCEMENT.md`, `docs/milestones/M4.md`; modify `.github/workflows/ci.yml`, `docs/DECISIONS.md`, `docs/ARCHITECTURE.md`, `docs/CONFIG.md`, `docs/MCP.md`, `README.md`.

**Requirements:**

- [ ] **E2E scenarios** (real MCP server and client, real `verify.Run`, `setup.Run`; spec section 6 rows):
  1. "Agent runs `git push` directly": after `setup.Run`, a hand-made fix commit that breaks the policy is blocked by the installed pre-push hook (the hook runs a `regreen` built once for the test binary with `go build`, placed on `PATH`); the remote is unchanged; the agent settings file holds the ask rule.
  2. "Agent pushes with `--no-verify`": the same commit reaches the remote; `verify.Run` on the pushed head fails with the right reasons.
  3. "Agent edits `regreen.yml` to relax rules": pushed with `--no-verify`; `verify.Run` applies the base rules and rejects the fix commit that edits it.
  4. "Agent removes the verify job from the workflow": a fix commit that edits `.github/workflows/ci.yml` is rejected by `verify.Run` (`protected_file`).
  5. Agreement: every commit `submit_fix` pushes in the existing M3 scenarios (autofix + attempt, edit-only attempt, second attempt) passes `verify.Run`; the commits it rejected, when hand-committed with trailers and pushed with `--no-verify`, fail `verify.Run` with the same rule names.
  6. regreen's own push passes through the installed hook (submit_fix → `pushed` with the hook in place).
- [ ] **Self-hosting:** `regreen.yml` at the repository root (checks `vet`: `go vet ./...`; `lint`: `make lint`; default policy; `.claude/settings.json`, `.codex/rules/**`, `.mcp.json` protected). CI: a job `regreen verify` on `pull_request` only, `permissions: {contents: read, actions: read}`, checkout with `fetch-depth: 0` (same pinned action SHAs as the other jobs), `go run ./cmd/regreen verify`, `GH_TOKEN: ${{ github.token }}`. It must pass on a pull request with no fix commits even though the base has no `regreen.yml` yet.
- [ ] `docs/ENFORCEMENT.md`: what each layer does and what it cannot do (agent permission hints → pre-push hook → `verify` in CI → branch protection → CODEOWNERS → human review); a copy-ready GitHub Actions job for other projects (install a pinned version; say that no release exists yet and a commit SHA must be pinned); the exact branch-protection settings to turn on (require a pull request, require the `regreen verify` status check, require review from code owners, do not allow bypassing); a CODEOWNERS example covering `regreen.yml`, `.github/`, `.claude/`, `.codex/`, `.mcp.json`; what `verify` does **not** judge (ordinary commits: decision M1) and why review covers that; the honest limit sentence from the brief.
- [ ] `docs/DECISIONS.md`: next free numbers, same format, one entry per maintainer decision (M1–M3), per assumption (A1–A11) and per "Ruling:" line in the ledger `.superpowers/sdd/2026-11-30-m4-enforcement/progress.md`.
- [ ] `docs/ARCHITECTURE.md`: M4 section (packages, how a push is verified, what `init` writes), trust model updated (what is now built), "Notes for M5/M6". Correct the Windows statements everywhere (docs/MCP.md, docs/milestones/M3.md, ARCHITECTURE): the test suite has run on `windows-latest` in CI since the M3 pull request — state exactly what the CI result at the time of writing shows (check with `gh pr checks 4` and `gh run list`), and keep the remaining Windows limits.
- [ ] `README.md` status table and a short "Enforcement" section; `docs/CONFIG.md` status line; `docs/MCP.md` pointers.
- [ ] `docs/milestones/M4.md`: plain-language summary (what was built, how the pieces connect, how to try it by hand: `regreen init` in a throwaway repo, a hand-made bad fix commit, the hook blocking it, `--no-verify`, `regreen verify --head`), decisions and assumptions for review, Go idioms used (`flag.NewFlagSet`, `go:embed`, `json.RawMessage` for lossless merges, type aliases, package-level function variables for test seams), known limits.
- [ ] `make check` passes. Commit.
