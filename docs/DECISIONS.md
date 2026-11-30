# Decisions log

Each entry records what was decided, the alternatives, and why. Newest entries go at the bottom. Entries are not rewritten; a later decision that changes an earlier one gets its own entry and links back.

## D1. License: Apache-2.0

- **Date:** 2026-11-23 (M0)
- **Decision:** Apache-2.0.
- **Alternatives:** MIT.
- **Why:** Chosen by the maintainer. Permissive like MIT, with an explicit patent grant.

## D2. Module path: `github.com/Tawfiq-alqaidy/regreen-ci`

- **Date:** 2026-11-23 (M0)
- **Decision:** The module path matches the git remote exactly, including case.
- **Alternatives:** A lowercased owner name.
- **Why:** Chosen by the maintainer. `go install github.com/Tawfiq-alqaidy/regreen-ci/cmd/regreen@latest` works without a redirect.

## D3. Minimum Go version: latest stable only (1.27.4)

- **Date:** 2026-11-23 (M0)
- **Decision:** Support only the current stable Go release. The `go` directive in `go.mod` is the single source of the version; CI reads it with `go-version-file`.
- **Alternatives:** Supporting the latest two releases, as Go's own support policy does.
- **Why:** Chosen by the maintainer. A new project has no users on older toolchains, and one version keeps CI simple.

## D4. CLI on the standard library, no CLI framework

- **Date:** 2026-11-23 (M0)
- **Decision:** Dispatch subcommands with a plain `switch` in `run`. No cobra, urfave/cli, or kong.
- **Alternatives:** cobra (the most common Go CLI framework).
- **Why:** The brief asks for few dependencies, each justified. regreen has a handful of subcommands with few flags, which the standard library handles. If flag handling grows past what `flag.FlagSet` per subcommand does comfortably, revisit this.
- **Cost if wrong:** Moving to cobra later means rewriting `cmd/regreen/app.go` and its tests; nothing under `internal/` depends on it.

## D5. `run(args, stdin, stdout, stderr) int` instead of logic in `main()`

- **Date:** 2026-11-23 (M0; signature extended in M3)
- **Decision:** `main()` only calls `run` and exits with its return value. `run` receives its standard streams as parameters. Until M3 it took only the output streams (`run(args, stdout, stderr)`); M3 added `stdin`, because `regreen mcp` reads the protocol from it.
- **Alternatives:** Logic in `main()` tested by building and executing the binary.
- **Why:** In-process tests are fast and can assert exactly what goes to stdout and what goes to stderr. That separation is a hard requirement for `regreen mcp`, where stdout carries the protocol.

## D6. Version from ldflags, then Go build info

- **Date:** 2026-11-23 (M0)
- **Decision:** `regreen version` reports the value injected with `-ldflags "-X main.version=..."`, else the module version from `runtime/debug.ReadBuildInfo`, else `dev`. The build-info version is the release tag for `go install module@version`, and a pseudo-version naming the commit (for example `v0.0.0-<date>-<commit>+dirty`) for a local `go build` in a git checkout.
- **Alternatives:** ldflags only; build info only.
- **Why:** Release builds control the string through ldflags, and users who install with `go install` still see a real version without any release tooling. Local builds are left with the toolchain's pseudo-version instead of being forced to `dev`, because it says exactly which commit the binary came from and whether the tree was modified.

## D7. Linting with golangci-lint v2.15.0

- **Date:** 2026-11-23 (M0)
- **Decision:** golangci-lint v2 with the `standard` linter set plus errorlint, gocritic, gosec, misspell, revive, unconvert, and unparam; gofmt and goimports as formatters. The version is pinned in the `Makefile` and repeated in `.github/workflows/ci.yml`; the two must be changed together.
- **Alternatives:** `go vet` and `staticcheck` run separately; an unpinned "latest" linter.
- **Why:** One tool, one config file, the same result locally and in CI. Pinning stops a new linter release from failing CI on an unrelated commit. gosec is included because regreen runs commands and handles tokens. The linter is a development tool run with `go run`, not a dependency in `go.mod`.

## D8. GitHub Actions pinned to commit SHAs

- **Date:** 2026-11-23 (M0)
- **Decision:** Every `uses:` in the workflow references a full commit SHA with the tag in a trailing comment. The workflow's token is limited to `contents: read`.
- **Alternatives:** Pinning to a major tag such as `@v4`.
- **Why:** Tags can be moved; a SHA cannot. regreen is a tool about not weakening CI, so its own CI should not be changeable from outside the repository.

## D9. Planned commands are listed in help and exit 1 until built

- **Date:** 2026-11-23 (M0)
- **Decision:** `mcp`, `verify`, `init`, and `watch` appear in `regreen help` now, each marked "(planned)". Running one prints "not implemented yet (planned for milestone Mx)" to stderr and exits 1. Each command leaves `plannedCommands` (and loses its "(planned)" marker) when its milestone lands.
- **Alternatives:** Ship only `help` and `version`, and describe the rest in the README.
- **Why:** Approved by the maintainer. Help shows the intended shape of the tool, and a test keeps the help text and the command table in step.

## D10. Exit codes: 0 success, 1 error, 2 usage error

- **Date:** 2026-11-23 (M0)
- **Decision:** Every subcommand returns one of these three codes. 2 means the invocation itself was wrong (no command, unknown command). 1 means the command ran and failed, or is not built yet.
- **Alternatives:** A single non-zero code; per-failure codes.
- **Why:** Scripts, hooks, and CI (`regreen verify` in M4) need to tell "you called it wrong" from "the check failed". Three codes is the common Unix convention and is enough until a concrete need appears.

## D11. YAML library: `go.yaml.in/yaml/v4` v4.0.0

- **Date:** 2026-11-23 (M1)
- **Decision:** Parse YAML with `go.yaml.in/yaml/v4`, pinned at v4.0.0 in `go.mod`. This is the project's first dependency, and the only one so far. The golangci-lint tool is not counted: it runs through `go run` and is not in `go.mod` (D7).
- **Alternatives:** `github.com/goccy/go-yaml`; `gopkg.in/yaml.v3`, which is archived and no longer maintained.
- **Why:** Chosen by the maintainer. It is the maintained fork of `yaml.v3`, so it keeps the API most Go programmers already know, and it can reject unknown keys while decoding (`KnownFields(true)`), which D12 needs. It also exposes the parsed document tree (`yaml.Node`), which D23 needs to check the YAML type of a value.
- **Cost if wrong:** Only `internal/config` imports it. Replacing it means rewriting the decoding half of that package; `internal/policy` is unaffected.

## D12. Strict config loading

- **Date:** 2026-11-23 (M1)
- **Decision:** Config files are decoded strictly. An unknown key is an error. A file must hold exactly one YAML document. A file over 1 MiB is rejected (a file is read with a limit, so an oversized one is detected without loading all of it). Every validation problem found is reported in one error (`errors.Join`), each prefixed with the file name, instead of stopping at the first.
- **Alternatives:** Ignore unknown keys (the YAML library's default); stop at the first problem.
- **Why:** A misspelled key such as `forbiden_patterns` would otherwise silently leave a protection switched off, and the tool exists to enforce rules. Reporting all problems at once saves repeated edit-and-run cycles. The size cap and the single-document rule keep the loader from being fed something huge or ambiguous.
- **Cost if wrong:** A key added in a later version is an error for users on an older binary. That is the intended direction (fail rather than ignore), but it means new keys need a release before they appear in a shared `regreen.yml`.

## D13. Strict defaults for omitted policy keys

- **Date:** 2026-11-23 (M1)
- **Decision:** An omitted key takes a strict default: `max_changed_lines: 200`, `max_deleted_lines: 50`, `max_attempts: 2`, `edit_scope: files_in_errors`. Omitted `protected_files` and `forbidden_patterns` mean no extra entries. A whole omitted `policy:` section means all defaults. Explicit values must be in range (1 to 1,000,000 for `max_changed_lines` and `max_attempts`; 0 to 1,000,000 for `max_deleted_lines`).
- **Alternatives:** Require every key to be written; treat an omitted limit as unlimited.
- **Why:** Chosen by the maintainer. A config that says nothing should still be safe, and a minimal `regreen.yml` should work. "Unlimited when omitted" would make forgetting a key the same as removing a protection.
- **Cost if wrong:** The defaults may be too tight for some projects (a large mechanical fix over 200 lines is rejected until the limit is raised). That is a visible failure with a clear message, which was judged better than a silent weakness.

## D14. `forbidden_patterns` are literal substrings, checked on added lines only

- **Date:** 2026-11-23 (M1)
- **Decision:** Each entry is a literal, case-sensitive substring. It is checked only against lines the diff adds, never against lines it removes or leaves as context. An entry may not be empty or contain a newline.
- **Alternatives:** Regular expressions; literal by default with an opt-in `re:` prefix for regular expressions.
- **Why:** Chosen by the maintainer. Literals cannot be written wrongly in a way that silently matches nothing, they cannot hang the matcher, and they are easy to explain. Checking only added lines means the rule says "do not introduce this", so removing an existing suppression comment is always allowed, which is what a fix for a lint error often needs.
- **Cost if wrong:** Literals are easy to evade by rewording (for example a linter's second suppression syntax), and case differences are not matched. The documents say so, and human review before merge remains part of the design. Adding an opt-in `re:` prefix later would not break existing configs.
- **Updated by D27:** adding a `re:` prefix later would need a migration, not come for free: an existing literal pattern that already starts with `re:` would change meaning.

## D15. `protected_files` use gitignore-style patterns and an in-repo matcher

- **Date:** 2026-11-23 (M1)
- **Decision:** `protected_files` entries are gitignore-style patterns (syntax in `docs/CONFIG.md`), matched by a short matcher in `internal/policy/glob.go` built on `path.Match` from the standard library, with no dependency. A pattern that matches a directory covers everything under it. A leading `!` (negation) is rejected, so configuration can only add protection, never carve out an exception. Malformed patterns are errors.
- **Alternatives:** A third-party gitignore library; plain `path.Match` globs (no `**`, no directory coverage); plain prefixes.
- **Why:** Chosen by the maintainer. People already know gitignore patterns. Writing the matcher in this package keeps the engine free of dependencies and lets the same code validate patterns (`ValidatePattern`) and match them (`MatchPath`), so the two cannot disagree. Rejecting negation closes a way to weaken the always-protected list.
- **Cost if wrong:** The matcher supports a subset of gitignore. Patterns gitignore accepts but this does not (such as a backslash escape) are rejected with an error, not silently misread.
- **Updated by D25 and D27:** the matcher now runs in quadratic time (D25), and patterns with leading or trailing whitespace or a `[!` class are rejected (D27).

## D16. The always-protected list

- **Date:** 2026-11-23 (M1)
- **Decision:** These patterns are hardcoded in `internal/policy/protected.go`: `regreen.yml`, `regreen.yaml`, `.regreen`, `.github`, `.git`, `.githooks`, `.husky`, `.pre-commit-config.yaml`, `lefthook.yml`, `.lefthook.yml`. Each has no slash, so it matches at any depth (`pkg/regreen.yml` is protected), and each covers everything under it when it names a directory. They match case-insensitively, so `.GitHub/` and `Regreen.yml` are protected too. `Evaluate` applies them on every call; no `Rules` value, config key or option removes them. The brief names "git hooks" without listing them: `.githooks`, `.husky`, `.pre-commit-config.yaml`, `lefthook.yml` and `.lefthook.yml` are this project's reading of that phrase (the common places where hook scripts or hook-manager configuration live), and the list can be extended in a later milestone.
- **Alternatives:** Only the three paths the brief names; make the list configurable.
- **Why:** A configurable safety list could be edited away by the same agent it constrains. Case-insensitive matching covers case-insensitive file systems (macOS and Windows by default), where `.GitHub/workflows/ci.yml` is the same file as `.github/workflows/ci.yml`.
- **Cost if wrong:** A legitimate fix that must change one of these files is always rejected, and a human must make it. Hook tools not on the list (for example a different hook manager) are not protected until they are added.
- **Updated by D26:** `.gitmodules` is added to the list. Also, `Evaluate` applies the list whenever it judges a diff, not literally on every call: with invalid rules it rejects the diff before checking any path.

## D17. The diff parser lives in `internal/policy`, built in M1

- **Date:** 2026-11-23 (M1)
- **Decision:** `ParseUnifiedDiff` is in `internal/policy`, although the brief lists git operations under `internal/vcs` in M3. It is a pure function from patch text to `Diff`. It accepts only the output of `git diff --no-renames` with the flags listed in its doc comment, and it returns an error for anything it does not recognize.
- **Alternatives:** Build the parser with the git code in M3 and test the engine against hand-built `Diff` values until then.
- **Why:** The section 6 hardening tests need real patches, so the parser had to exist in M1 to test the engine honestly. The parser decides what the engine sees, so a parser the policy package does not own and test together with it is a bypass risk: a misreading there is a hole in the policy. `--no-renames` makes every change a plain add, delete or modify of one path, so each path can be checked against the protected list on its own; a rename, which names two paths, is rejected.
- **Cost if wrong:** M3 must produce exactly this input format (see D22). Code that runs git lives in `internal/vcs` and passes text to the parser; if the parser needs git behavior the engine's rules do not cover, the boundary between the packages will need to be revisited.

## D18. Binary files, symlinks, submodules and mode changes are rejected

- **Date:** 2026-11-23 (M1)
- **Decision:** A binary change (`binary_file`) or a symlink, submodule or file-mode change (`special_file`) rejects the fix, on any path, whatever the rest of the rules say.
- **Alternatives:** Allow them and count them as zero lines; allow them under configuration.
- **Why:** The engine reasons about lines of text. A binary file has no lines to count, so it would bypass the line limits and the forbidden patterns. A symlink or a submodule pointer can redirect a path to somewhere the rules never looked, and a mode change (for example making a file executable) is not a line change either. Fail closed: what the engine cannot measure, it does not allow.
- **Cost if wrong:** A fix that regenerates a binary asset, or makes a script executable, is always rejected and needs a human.
- **Updated by D28:** a new file with mode 100755 is also rejected as `special_file`.

## D19. Attempts are an input number, not state

- **Date:** 2026-11-23 (M1)
- **Decision:** `Input.AttemptsUsed` is a number the caller passes in. `Evaluate` has no state file, no clock and no way to read either. M3 will count attempts from the `Regreen-Fix` and `Regreen-Attempt` commit trailers in git history.
- **Alternatives:** Keep a counter in a state file that the engine reads and updates.
- **Why:** An agent that can delete or edit a state file could reset its own attempt limit. A test (`agent resets the attempt counter by deleting state`) also fixes the exact list of `Input` fields, so adding a new input for the agent to influence needs a deliberate change to the test.
- **Cost if wrong:** Correct attempt counting is now entirely the caller's job. M1 only checks the arithmetic; the trailer counting itself is not built or tested until M3.

## D20. The user config shape is provisional

- **Date:** 2026-11-23 (M1)
- **Decision:** The user config (`agent`, `watch.delivery`; see `docs/CONFIG.md`) is loaded and validated now, but its shape may change in M6, which is the first milestone that uses it. A missing or empty file means defaults (`notify`, no agent).
- **Alternatives:** Leave the user config out until M6.
- **Why:** The brief puts config loading in M1, and building it now settles the strict-loading code that both config files share. Nothing depends on the keys yet.
- **Cost if wrong:** If M6 needs a different shape, the keys change and a user who already wrote the file gets an error naming the unknown key. Nothing else is affected.

## D21. `Evaluate` rejects malformed input instead of trusting it

- **Date:** 2026-11-23 (M1, added after review)
- **Decision:** `Evaluate` does not assume its `Diff` and `Rules` come from the parser and the config loader. It adds three rules beyond the ones in the brief: `invalid_path` (the first per-file check: an empty path, an absolute path, `..`, a backslash, a NUL byte, or a path that is not already clean), `invalid_diff` (a `FileChange` that git could not have produced: a negative deletion count, a duplicate path, an unknown change kind, a binary change with line counts, an added line numbered below 1) and `invalid_rules` (a limit out of range, an unknown edit scope, an empty forbidden pattern, a negative attempt count, or a `protected_files` pattern that `ValidatePattern` rejects). With invalid rules, `Evaluate` returns only the `invalid_rules` reasons and does not judge the diff.
- **Alternatives:** Trust callers and document the preconditions; skip an invalid `protected_files` pattern when matching (what `IsProtected` still does).
- **Why:** The first version skipped a pattern it could not read, which silently removed that protection: a typo in a protected pattern let the file through. A negative deletion count could offset another file's deletions in the totals. Making the engine reject what it cannot interpret removes the dependence on every caller being correct.
- **Cost if wrong:** A caller that builds `Rules` by hand with a zero value fails with `invalid_rules` instead of getting a default; it should start from `DefaultRules()`.
- **Updated by D25 and D27:** `invalid_path` also covers control characters, invalid UTF-8 and the path limits (D25); `invalid_rules` also covers a forbidden pattern containing a newline (D27); `invalid_diff` also covers an unknown `Special` value (D25).

## D22. How the parser reads git's output

- **Date:** 2026-11-23 (M1, added after review)
- **Decision:** The parser takes the file mode from git's `index <old>..<new> <mode>` line as well as from the `new file mode`, `deleted file mode`, `old mode` and `new mode` lines, so re-pointing an existing symlink or submodule (which has only an `index` line) is reported as `special_file`. It rejects sections git never emits (no mode line, binary marker or hunk; file headers without a hunk), checks each hunk for consistency (line counts against the header, hunks in order and not overlapping, hunks matching the file's added or deleted kind), and drops the one tab git appends to a `---` or `+++` name that contains a space. A change of type, such as a regular file replaced by a symlink, appears in git's output as two sections for one path and fails to parse; so does a path containing a backslash, which the engine cannot match reliably. The code that runs git (`internal/vcs`, M3) **must pin** `diff.suppressBlankEmpty`, `diff.noprefix` and the source and destination prefixes (`a/`, `b/`), because a user's git configuration changes the output format and the parser rejects the changed format.
- **Alternatives:** Read the mode only from the explicit mode lines; accept sections it does not understand and skip them.
- **Why:** Re-pointing an existing symlink produces a patch with no mode line other than `index ... 120000`, so without reading the index mode it would look like an ordinary one-line text edit. Skipping an unrecognized section would let a change hide in it.
- **Cost if wrong:** A type change or a backslash in a path is a parse error, so the fix is rejected even if it was harmless. A parse error must be treated as a rejection by the caller. If M3 forgets to pin the git settings above, `regreen` fails closed on machines that set them.
- **Updated by D28 and D29:** mode lines accept only four modes and backslash lines only the exact marker (D28); the git command gains `--ignore-submodules=none`, and some settings omit changes rather than change the format (D29).

## D23. Config strings must be real YAML strings; no anchors, aliases or merge keys

- **Date:** 2026-11-23 (M1, added after review)
- **Decision:** Every string-valued key (`name`, `run`, `fix`, `edit_scope`, each `protected_files` and `forbidden_patterns` entry, and the user config's `agent` and `watch.delivery`) must be a YAML string. A plain `true`, `123` or `1.5` is rejected with "must be a string (quote the value)"; the YAML library would otherwise turn it into the text `true`, so `run: true` would run the command `true`. A null list entry is rejected, because the library would otherwise drop it silently. Anchors, aliases and merge keys (`&x`, `*x`, `<<:`) are rejected anywhere in the file. `fix` and the optional keys may be null or omitted.
- **Alternatives:** Accept whatever the library converts; allow anchors and aliases.
- **Why:** A config file that reads one way to a person and another way to the parser is a security problem in a tool that enforces rules, and these conversions are exactly that. Aliases let a short file expand into a very large structure, and let one value appear to say two things.
- **Cost if wrong:** Valid YAML that other tools accept is refused, and people must quote values such as `run: "true"`. The error message says how to fix it.

## D24. Empty path segments are invalid in patterns

- **Date:** 2026-11-23 (M1, added after review)
- **Decision:** `ValidatePattern` rejects a pattern with an empty segment such as `a//b` or `//a`. A single leading `/` (anchor) and a single trailing `/` (directory) are allowed.
- **Alternatives:** Treat `a//b` as `a/b`.
- **Why:** A pattern with a doubled slash is almost always a typo, and quietly guessing what it means could leave a path unprotected. An error costs the user one edit.
- **Cost if wrong:** A pattern some tool generated with a doubled slash must be corrected by hand.

## D25. A quadratic path matcher, path limits and quoted messages

- **Date:** 2026-11-24 (M1, final review)
- **Decision:** `MatchPath` matches by dynamic programming over (pattern segments) x (path segments), collapsing runs of `**` and answering the "whole path or any leading directory" rule from the table's last row instead of looping over prefixes. One function, `checkRepoPath`, checks paths for both the parser and `Evaluate`; besides the earlier rules it rejects bytes below 0x20 and DEL, invalid UTF-8, paths over 4096 bytes and paths with more than 255 segments. Every path and pattern in a `Reason.Message` is printed with `%q`, and a `FileChange.Special` value the parser never produces is `invalid_diff`.
- **Alternatives:** Keep the recursive matcher and cap the number of `**` segments; strip or escape control characters instead of rejecting them.
- **Why:** The recursive matcher backtracked over each `**` and retried every prefix: one pattern from review took 1.67 s on a path of 100 repeated `test/fixtures/` segments, and eight `**` against 40 segments did not finish. The path is chosen by the agent, so that was a way to stall the check. A file name with a newline or an ESC sequence was printed raw and could forge CI log lines. Two copies of the path check had already drifted once. The old matcher is kept in the tests as a reference and compared with the new one on 5000 random pairs.
- **Cost if wrong:** A legitimate path with a control character, non-UTF-8 bytes (for example a Latin-1 file name, which git prints as octal escapes), more than 4096 bytes or more than 255 segments is a parse error, so a fix touching it needs a human.

## D26. `.gitmodules` is always protected

- **Date:** 2026-11-24 (M1, final review)
- **Decision:** `.gitmodules` joins the always-protected list (D16), matched case-insensitively at any depth like the others.
- **Alternatives:** Leave it to `protected_files`; rely on rejecting submodule changes (D18).
- **Why:** `.gitmodules` sets submodule URLs, and `ignore = all` in it makes `git diff` leave submodule changes out entirely, so a diff that edits it can hide a later change from the engine (checked in a throwaway repository). Rejecting submodule changes does not help with a change git never prints. This extends the brief's hardcoded list (section 3 names `regreen.yml`, `.github/**`, `.regreen/**` and git hooks); the maintainer can revisit it.
- **Cost if wrong:** A legitimate fix that must change `.gitmodules` is always rejected and needs a human.

## D27. Patterns that can never match, or match the wrong thing, are rejected

- **Date:** 2026-11-24 (M1, final review)
- **Decision:** `ValidatePattern` rejects a `protected_files` pattern with leading or trailing whitespace, and any pattern containing `[!`, with a message that says to use `[^...]`. `Evaluate` reports a forbidden pattern containing a newline as `invalid_rules` (the config loader already rejected it).
- **Alternatives:** Trim whitespace; translate `[!` to `[^` as gitignore would.
- **Why:** A pattern with edge whitespace validated but could never match a path, so it protected nothing. Go's `path.Match` reads `[!x]` as a class containing `!` and `x`, unlike gitignore, so `[!a]*.go` would protect the wrong files without any error. Silently translating would mean two syntaxes for one thing; an error costs one edit. A forbidden pattern with a newline can never match an added line, which never contains one.
- **Cost if wrong:** A pattern copied from a `.gitignore` that uses `[!...]` must be rewritten with `[^...]`.

## D28. New executable files are rejected; only known modes and markers parse

- **Date:** 2026-11-24 (M1, final review)
- **Decision:** A new file with mode 100755 gets `Special = "executable"` and is rejected as `special_file`. Modifying or deleting an existing executable file (100755 on the `index` or `deleted file mode` line) stays allowed and is not special. Mode and `index` lines accept only 100644, 100755, 120000 and 160000. Inside a hunk, a backslash line is accepted only if it is exactly `\ No newline at end of file`. A hunk that removes lines must start at old line 1 or later.
- **Alternatives:** Accept any six-digit octal mode; allow new executables and let the checks catch problems.
- **Why:** Before this, `new file mode 040000` parsed as an ordinary added file. A new executable is a new thing that can be run (a script a hook or a build step could pick up), which D18 already treats as outside a mechanical fix when it arrives as a mode change; a new file should not be a way around that. Editing an existing script's content is an ordinary text change and stays allowed. Unknown backslash lines and impossible hunk positions are not something git emits.
- **Cost if wrong:** A fix that has to add an executable script needs a human.

## D29. The git command includes `--ignore-submodules=none`

- **Date:** 2026-11-24 (M1, final review)
- **Decision:** The documented command is `git -c core.quotepath=off diff --no-color --no-ext-diff --no-textconv --no-renames --ignore-submodules=none <base> <head>`, and `docs/ARCHITECTURE.md` carries a git invocation checklist for M3 and M4: run from the root with `--no-relative`, pin the format settings with `-c` and the prefixes with `--src-prefix=a/ --dst-prefix=b/`, treat `.git/config` and `.gitmodules` as hostile, cap the output size, and consider `git diff-tree -r -p`.
- **Alternatives:** Pin only the settings that change the output format (D22).
- **Why:** D22 assumed a wrong git setting would change the format, which the parser rejects. Some settings instead make git omit changes: `submodule.<name>.ignore`, `diff.ignoreSubmodules` and `.gitmodules` `ignore = all` hide submodule pointer changes, and `diff.relative` hides changes outside the current directory. The parser cannot detect a change git never printed, so the caller must override these with command-line flags. The agent can write `.git/config` in its checkout without it ever appearing in a diff. The brief asked to pin the prefixes with `-c`; git 2.39.5, on which the checklist was checked, documents no config key for them, so the checklist uses the command-line flags.
- **Cost if wrong:** If M3 misses a setting that omits changes, the engine judges an incomplete diff and fails open for that change. The checklist is the guard until M3 has tests that run real git with hostile configuration.

## D30. For M2: `ErrorFiles` is the one input that widens what the agent may touch

- **Date:** 2026-11-24 (M1, final review; a constraint on M2, nothing built)
- **Decision:** M2 should derive `ErrorFiles` from the original failure (the CI run on the commit before any regreen attempt), or intersect it with the files that existed at the base commit.
- **Alternatives:** Extract `ErrorFiles` from the latest CI log on every attempt.
- **Why:** Under `edit_scope: files_in_errors`, `ErrorFiles` is the only input that adds files the agent may edit; the rules (read from the base branch in M4) and the diff cannot. From the second attempt on, the CI log comes from a run of the agent's own pushed commit, so the agent can influence which files the log names (for example by adding a file whose name, or whose errors, then appear in the log) and so widen its own scope.
- **Cost if wrong:** Taking the names only from the first failure means a second attempt cannot fix an error the first attempt revealed in another file; that needs a human or a new run.

## D31. go-github v93.0.0 is the GitHub client

- **Date:** 2026-11-24 (M2)
- **Decision:** `internal/ci/github` uses `github.com/google/go-github/v93` at exactly v93.0.0 for the Actions API (list runs, list jobs, get a job, ask for a job log location). It is the only new direct dependency. It brings one indirect dependency, `github.com/google/go-querystring` v1.2.0, which go-github uses to build query strings. The client is built with `github.NewClient(opts...)` and the options `WithAuthToken`, `WithUserAgent`, `WithTimeout`, and, for tests only, `WithURLs` and `WithHTTPClient`.
- **Alternatives:** Call the REST API with `net/http` and decode JSON into our own structs.
- **Why:** The library already has the request paths, the query parameters, the response types and the pagination fields, and the maintainers of GitHub's own client keep them current. Raw `net/http` would mean writing and testing those ourselves, and a typo in a path or a field name would only show up against the real API. The library also refuses to follow a redirect to another host while the token is attached (`checkRedirectHost` in its source), and the adapter downloads the log with a separate client that has no token (D37; a test checks that the download request carries no `Authorization` header). The cost is the dependency, and a signature change when the major version moves; the version is pinned in `go.mod`, and the code was written against signatures read with `go doc`, not from memory.
- **Cost if wrong:** If the library is abandoned or changes shape, the adapter is one package (`internal/ci/github`) and the rest of regreen sees only `ci.Provider`, so replacing the client touches that package alone.

## D32. The provider interface is `ci.Provider`

- **Date:** 2026-11-24 (M2)
- **Decision:** The interface the brief calls `CIProvider` is named `ci.Provider`. It has three methods: `Name() string`, `CommitStatus(ctx, repo, commit) (CommitStatus, error)` and `FailureLog(ctx, repo, id) (StepLog, error)` (the return type changed in the final review, D42). The package `internal/ci` holds only provider-neutral types and does no I/O; a test (`TestCIPackageIsPure`) keeps `os`, `os/exec`, `net` and `net/http` out of it.
- **Alternatives:** Keep the brief's name `ci.CIProvider`.
- **Why:** Go style avoids repeating the package name in a type name (`ci.CIProvider` reads "ci CI provider"). The role is the same. `CommitStatus` reports the aggregate state and the failed steps; `FailureLog` turns one failed step's ID into that step, its commit and its raw log text, so the caller needs nothing but the ID from the first call to make the second.
- **Cost if wrong:** A rename. Nothing outside the repository refers to the name yet.

## D33. Failure IDs are stateless to resolve, but untrusted: `gha-<run>-<job>-<step>`

- **Date:** 2026-11-24 (M2; changed in the final review)
- **Decision:** A failed step's ID is `gha-<runID>-<jobID>-<stepNumber>`, for example `gha-100-200-3`. The step number is 0 when the job failed without a failed step, and the job ID is 0 when the run failed without any failed job. `parseID` refuses input longer than 64 bytes before anything else (its errors quote at most 64 bytes of the input) and accepts only that exact shape: decimal numbers of 1 to 19 digits, a run ID above 0, a job ID and step number that fit their types, so every ID `encodeID` builds from non-negative numbers parses back to the same numbers. An ID is caller-supplied (in M3 the agent passes it to the tools), so it is never trusted. `FailureLog` reads the job from GitHub and rebuilds the step and the commit from that record (`ci.StepLog`, D42); the ID it returns is the canonical re-encoding, so `gha-0100-200-3` comes back as `gha-100-200-3`. It refuses, before downloading anything, an ID whose job belongs to another run; whose job is not completed or passed (`success`, `skipped`, `neutral`); whose step number is not a step of the job with conclusion `failure`; or whose step number is 0 although the job has a failed step (a step-0 ID is valid only for a failed job with no failed step, which is exactly when `CommitStatus` issues one). It also refuses a job without a full head commit. A run-level ID (job 0) has no log and no commit binding: `FailureLog` returns only its canonical ID, without any request. Callers must compare `StepLog.Commit` with the commit they are working on and reject a mismatch.
- **Alternatives:** Random IDs with a lookup table in a state file; an opaque encoded string; trusting the ID's step number and returning the whole job log when the step is not found (the first version).
- **Why:** The same failure gets the same ID on every call and in every process, so M3's `get_failure` needs no state to resolve an ID, and a test can write the ID down by hand. Nothing secret is in it. The cost of being readable is that a caller can construct an ID: one for a job on another commit, for a passing step, or for a step the job does not have. The log `FailureLog` returns feeds `Failure.Files`, which widens what the agent may edit, so such an ID must not yield a log: hence the checks above, and the commit in the result so that the caller can see which commit the job ran for.
- **Cost if wrong:** If another provider needs a different shape, it picks its own prefix; callers treat the ID as opaque (`ci.FailedStep.ID` says so). Resolving an ID costs one API call for the job before the log download. A run-level failure cannot be bound to a commit through `FailureLog`; M3 gets its commit from `CommitStatus`.

## D34. Which runs count, and when the status is final

- **Date:** 2026-11-24 (M2; changed during review)
- **Decision:** `CommitStatus` lists the workflow runs whose `head_sha` equals the commit, whatever the event (`push`, `pull_request`, and so on). The status is `pending` if any of those runs is not `completed`, including a run that a newer run has replaced. If every run is completed, runs are grouped by (workflow, event, head branch) and only the newest of each group counts, by run number and then attempt, so a re-run replaces the run it re-ran and a newer push replaces an older one. No runs at all is `no_runs`. A listing that GitHub reports as larger than what arrived (`total_count` above the number received), or more than 10 pages of 100, is an error, not a guess. The same holds for the job list of a run.
- **Alternatives:** Count only the newest run per workflow and event (the plan's first version, which also decided pending from the kept runs only); count only `push` runs; decide from the first page.
- **Why:** The maintainer's rule is that status stays `pending` until every run for the commit has completed, so pending is decided over all of them. The branch is part of the group key because one commit can be the head of two branches (a push and a pull request from another branch); a passing run on one must not hide a failing run on the other. Partial data is refused because a missing page could be the failing run.
- **Cost if wrong:** A stale run that nothing replaces (say, on a branch nobody pushes to again) keeps the commit `pending` or `failure` until it is re-run or deleted. A commit with more than 1000 runs cannot be judged and returns an error.

## D35. Conclusions are mapped fail closed

- **Date:** 2026-11-24 (M2)
- **Decision:** A completed run or job passes only if its conclusion is `success`, `skipped` or `neutral`. Every other completed value (`failure`, `timed_out`, `cancelled`, `startup_failure`, `action_required`, `stale`, and any value GitHub adds later) counts as failing. For a failing run, each completed non-passing job yields one `ci.FailedStep` per step whose conclusion is `failure`. A failing job with no such step (cancelled, timed out, runner lost) yields one entry with an empty step name and step number 0, and a failing run with no failing job yields one entry with an empty job name. So a `failure` status always carries at least one failed step. Failed steps are listed run by run in ascending run ID order.
- **Alternatives:** List the known failing values and treat the rest as passing; skip jobs with no failed step.
- **Why:** An unknown value that counts as passing could report a broken commit as green. A cancelled job with no step to name is still a reason the commit is not green, so it still gets an entry the caller can show.
- **Cost if wrong:** A value GitHub adds that is harmless is reported as a failure until the list in `passes` learns it. A `cancelled` run, which a person may have cancelled on purpose, is reported as failing.

## D36. A step's log is cut out of the job log by timestamp window

- **Date:** 2026-11-24 (M2; changed in the final review)
- **Decision:** GitHub gives one log per job, not per step. `FailureLog` takes the failed step's start and end time from the job's step list and keeps the log lines whose leading RFC 3339 timestamp is at or after the start and before the end plus one second. The API reports step times truncated to the second, so the extra second keeps the step's last lines. A line with no timestamp belongs with the line before it. If the step's times are unusable (missing, or the end before the start) or the window selects no line, `FailureLog` returns an empty log marked `Partial` (D42). A step-0 ID (a failed job without a failed step) gets the whole job log, which is the best text there is for it. Then GitHub's per-line timestamps and its workflow markers are stripped (`##[group]`, `##[command]`, `[command]` and `##[debug]` removed; `##[error]`, `##[warning]` and `##[notice]` turned into `error: `, `warning: ` and `notice: `; `##[endgroup]` lines dropped). Windows line endings are handled: a trailing `\r` counts as part of the line ending when a timestamp is parsed and when a line is compared with `##[endgroup]`, and it is kept on the line (`TrimLog` later turns `\r\n` into `\n`).
- **Alternatives:** Download the run-logs zip archive, which has one file per step, and read the step's file. Return the whole job log when the window selects nothing (the first version).
- **Why:** The archive is a zip from an untrusted source: reading it means a zip parser, limits on entry count and expanded size, and file names that come from the log host. The job log is plain text we can cap while we read it. Its cost is precision. The whole job log is not a fallback for a numbered step, because the other steps' output would then feed `Failure.Files` (D40) and widen what the agent may edit; an empty, `Partial` log says honestly that the step's text could not be isolated.
- **Cost if wrong:** Steps that run within the same second can bleed into each other, so an excerpt can include a neighbouring fast step's lines. A composite action or a reusable workflow is one step to GitHub, so a failure inside it is reported as the calling step. A log without timestamps, or a step with no usable times, yields no text at all for a numbered step. A byte-order mark at the start of a log is removed (fixtures cover it).

## D37. The log is downloaded without the token, and only its tail is kept

- **Date:** 2026-11-24 (M2; changed in the final review)
- **Decision:** `FailureLog` asks the API for the job's log location (a signed URL), then downloads it with a separate `http.Client` that has no credentials. The location must be an absolute URL with a non-empty host; a relative or host-less location is refused (`log download URL is missing`) and never resolved against the API base. It must be `https`; `http` is accepted only when a test has set an `http` API base on a loopback host (`localhost`, `127.0.0.0/8`, `::1`) and the download host is loopback too, and `New` refuses an `http` base on any other host. The same check runs on each redirect, with at most two redirects. At most 8 MiB is kept, and when the log is bigger the end is kept, starting at a line boundary, because a step reports its failure at the end; such a log is marked `Partial` (D42). The reader never holds much more than twice the cap. Every error names the job number and one fixed cause; only a failed location request that is not a context error also names the repository (`request log location of job N of host/owner/name: ...`). The texts are: `request log location of job N: ` plus the context's error (`context.Canceled` or `context.DeadlineExceeded`); `request log location of job N of <repo>: ` plus `HTTP status N`, `network error`, `network error: timeout` or `request failed`; `log location of job N: ` plus `log download URL is missing` or `log download URL scheme is not allowed`; `download log of job N failed` (the request could not be built); `download log of job N: ` plus the context's error, `too many redirects`, one of the two location causes (from a redirect), `download timed out` or `download failed`; `download log of job N: HTTP status N`; and `read log of job N: ` plus the same causes as the download. No error from go-github for the location request, from `http.Client.Do` or from the body read is wrapped, since any of them can carry the URL.
- **Alternatives:** Download through the API client; read the whole body; keep the head of a large log; resolve a relative location against the API base (the first version, which would fetch an API page as the log).
- **Why:** The signed URL is a secret that grants access to the log, and the log host is not the API host, so the API token has no business there. Bounding the read means a huge or endless response cannot use all memory. A plain-`http` base anywhere but loopback would send the token in clear text.
- **Cost if wrong:** A failure early in a log larger than 8 MiB is not seen. There are no retries and no rate-limit handling: a 403 or 429 is an error with its status. The fixed causes say little; a person debugging a failed download sees `download failed` and the job number, not the transport's message.

## D38. Token lookup: `GH_TOKEN`, then `GITHUB_TOKEN`, then `gh`; github.com only

- **Date:** 2026-11-24 (M2)
- **Decision:** `Token(ctx)` returns the first of: the `GH_TOKEN` variable, the `GITHUB_TOKEN` variable, the output of `gh auth token --hostname github.com` (run with a 10 second limit, fixed arguments, and the binary found by `exec.LookPath`). A value with whitespace or control characters in it is an error. If nothing is found the error is `ErrNoToken`. A cancelled or timed-out lookup returns the context error, not `ErrNoToken`. The token is never logged or written to disk. `Provider` formatted with `%v`, `%+v` or `%s` prints the fixed string `github-actions provider`; `%#v` prints the struct in Go syntax, which shows the go-github client only as a pointer address. None of them contains the token (`TestProviderDoesNotPrintToken`). Only the host `github.com` is accepted; any other host in `ci.Repo` is an error.
- **Alternatives:** Read only the environment; support GitHub Enterprise hosts now.
- **Why:** The two variables are what GitHub's own tools use, and `gh` covers a developer who is logged in but exports nothing. Enterprise hosts need their own API base URL and their own token lookup, and none of that has been asked for; refusing the host clearly is better than sending a github.com token to another host.
- **Cost if wrong:** GitHub Enterprise users cannot use regreen until a later milestone adds host-specific URLs and `gh auth token --hostname <host>`.

## D39. A failed step is mapped to a check by name or command

- **Date:** 2026-11-24 (M2; maintainer decision 1)
- **Decision:** `MatchCheck` maps a failed step to a `regreen.yml` check without any config change. It tries three levels and the first that finds exactly one check wins. (1) The step's command equals a check's `run`, or the step's name equals a check's `name` (ignoring case). The step's command is its name without a leading `Run ` (GitHub's default name for a `run:` step). (2) The command contains a check's `run` at word boundaries; if several checks match, the longest `run` wins. (3) The job name equals a check's name. Whitespace is collapsed before comparing. If a level finds several different checks, the result is ambiguous and the step is unmatched, with no fallback to a later level. An unmatched step is `Fixable == false`.
- **Alternatives:** Add a `workflow`/`job` key to each check in `regreen.yml`; match by substring anywhere.
- **Why:** The maintainer chose to match on what is already in the config. Word boundaries stop `npm test` from matching `npm testing`. Failing closed on ambiguity means regreen never picks a fix command by a coin toss.
- **Cost if wrong:** A step whose name has nothing in common with its check is not fixable by regreen; the user renames the step or the check. Level 3 can match an unrelated step in a job that is named like a check.

## D40. Error files are the known files the log names (resolves D30 in part)

- **Date:** 2026-11-24 (M2; maintainer decision 2; extended in the final review)
- **Decision:** `ExtractFiles(text, known, maxFiles)` returns the entries of the caller's `known` set that the trimmed log text names, sorted, unique, at most 100 (the default). The file system is never read. It runs two passes.
  - **Tokens.** The text is split on whitespace and on `" ' ` ( ) [ ] { } < > , ; = |`. A trailing `:12`, `:12:5`, `:` or `.` and a leading `./` are removed, and backslashes become `/`. A token matches if it equals a known path, or if it is an absolute path (a leading `/` or a drive letter) that ends with `/` and a known path. Any token with a `..` segment is ignored. A token right after a closing delimiter (`)`, `]`, `}` or `>`) is never treated as absolute, since it continues a relative path such as `app/[locale]/src/a.ts`; after an opening delimiter, a quote, `=` or `,` it can be (`--config=/home/.../src/a.ts`, `(/home/.../src/a.ts)`). A token over 4096 bytes is ignored. The last token of a line that carries the cut marker is ignored too, since it may be half of a longer name.
  - **Names with whitespace or delimiters.** No token can hold a known path such as `pages/[id].tsx`, `app/(auth)/page.tsx`, `src/a=b.ts` or `docs/my file.md`, so a second pass searches each line (backslashes read as `/`, the cut marker removed) for each known path that contains whitespace or a delimiter character. An occurrence counts when its right side is the end of the line, whitespace, a quote (`"`, `'`, `` ` ``) or one of `: ( , ; )`, but not the point where a line was cut; and its left side is the start of the line, whitespace, a quote or one of `( [ < =`, or a `/` where the run before the occurrence is an absolute path (`/...` or `X:/...`) or only `./` prefixes, without a `..` segment. The run starts after the last whitespace, quote or `( [ < =` before the occurrence (or at the start of the line); closing delimiters and separators (`) ] } > , ; |`) do not start a run. So `x/pages/[id].tsx` does not name `pages/[id].tsx`, `app/[locale]/blog/[id]/page.tsx` does not name `blog/[id]/page.tsx`, `at f (/home/runner/work/app/app/pages/[id].tsx:3:5)` does, and `pages/[id].tsx.bak` names only `pages/[id].tsx.bak`. Each such path costs one linear scan of the text (a Knuth-Morris-Pratt search). The pass is skipped when `known` holds more than 2000 such paths, or when the length of the text times their number exceeds 64 Mi byte comparisons (a 16 KiB excerpt with 2000 paths, 32 Mi, still runs).
  `failure.Build` extracts files from the trimmed excerpt, not from the raw log, so a path that only appears in a part that was cut does not count.
- **Alternatives:** Treat every path-like token as a file (even one not in the repository); read the file system to check existence; leave names with delimiters out (the first version).
- **Why:** `ErrorFiles` is the one input that can widen what the agent may edit (D30). Taking only names the caller already knows keeps a log from naming a new path, and a pure function with a set argument is easy to test. Names with brackets and parentheses are normal in web frameworks (dynamic routes, route groups), and a file the errors name but `files_in_errors` cannot allow makes regreen useless for that failure. Both passes accept a suffix of a path only when the text before it starts like an absolute path; a closing bracket in a directory name does not make what follows it absolute, so a relative prefix with brackets in it does not match either.
- **Cost if wrong:** A repository with more than 2000 known paths containing whitespace or delimiters, or a text too long for the budget, gets none of them from the second pass. An absolute path with a bracketed directory before the known name (`/home/x/[org]/pages/[id].tsx`) is not matched by the second pass. A run is not split at `,`, `;` or `|`, so a relative name after an absolute path in a list without spaces (`/r/a.ts,rel/pages/[id].tsx`) is taken for the end of an absolute path. A name followed by a character outside the right-boundary set (`.`, `]`, `>`) is not found by the second pass. **What M3 must still do for D30:** the set `known` must come from git at the original failing commit (or the base), never from the agent's later push, and `Build` must be called on the log of the original failure for the files, not on a later run's log. M2 gives M3 the function and the parameter; it cannot enforce where M3 gets the set. Even with a correct set, a log can name any known file, so this bounds the widening to existing files of the base; it does not make log text trustworthy.

## D41. What `TrimLog` does to untrusted log text

- **Date:** 2026-11-24 (M2; extended in review)
- **Decision:** `TrimLog` is applied to every excerpt. In order: (1) invalid UTF-8 becomes U+FFFD; (2) `\r\n` and `\r` become `\n`, and U+2028, U+2029 and U+0085 (NEL) become `\n` too, so a Unicode line separator cannot forge a line break; (3) ANSI escape sequences are removed (CSI, `ESC [` up to its final byte, and OSC, `ESC ]` up to BEL or `ESC \`; one not ended on its line stops at the newline, so it cannot swallow the rest of the log), then all other control characters except newline and tab, and every Unicode format character (category Cf: bidirectional overrides and isolates, zero-width characters, tags, soft hyphen); (4) trailing blanks are trimmed, three or more blank lines collapse to two, and leading and trailing blank lines are dropped; (5) a line longer than `MaxLineBytes` is cut at a rune boundary and ends with ` …[line cut]`; (6) the last lines that fit `MaxLines` and `MaxBytes` are kept, and if earlier lines were dropped, blank lines at the start of what is kept are dropped too and the text starts with `[… N earlier lines trimmed …]`, N counting all of them. Defaults: 200 lines, 16384 bytes, 2000 bytes per line. A limit that is not positive takes its default. Every cut inside a line carries the marker: `MaxLineBytes` is lowered to `MaxBytes` minus the marker if needed, and `MaxBytes` has a floor of the marker plus one rune (18 bytes), so there is no unmarked cut.
- **Alternatives:** Only strip ANSI; escape instead of delete; keep format characters.
- **Why:** The excerpt is shown to a person and to an agent. Bidirectional overrides make text read differently from how it is stored, zero-width and tag characters hide text, and a fake line separator forges structure; all of those are ways to make a log say something else to the reader. Deleting them is simpler to reason about than escaping.
- **Cost if wrong:** Emoji sequences joined by a zero-width joiner and soft hyphens lose a character. A `MaxBytes` below 18 is not honoured exactly. The header line is outside the caps, so the excerpt can be longer than `MaxBytes` by that line and hold `MaxLines + 1` lines. The kept tail (the excerpt without its header line) is a fixpoint: trimming it again with the same limits returns it unchanged (`FuzzTrimLog` checks this). None of this makes the text trustworthy: a log can still say anything in plain words, so the excerpt must be shown as data (see the trust model in `ARCHITECTURE.md`).

## D42. `FailureLog` returns a `ci.StepLog`; `Partial` makes `Failure.Truncated`

- **Date:** 2026-11-24 (M2, final review)
- **Decision:** `Provider.FailureLog` returns `ci.StepLog{Step, Commit, Log, Partial}` instead of a string. `Step` is a `ci.FailedStep` rebuilt from the provider's own records (for GitHub: the canonical ID, the job's workflow name, the job name, the step name and number, and the job's web URL), `Commit` is the full object name the job ran for, `Log` is the step's raw text with the provider's framing removed (untrusted), and `Partial` is true when `Log` is known to be incomplete or not limited to the step: the GitHub adapter sets it when the 8 MiB tail cut dropped the start of the log, and when a numbered step's time window is unusable or selects no line (then `Log` is empty, D36). `failure.Build(sl, checks, known, lim)` takes the `StepLog`, copies the step and the commit from it, and sets `Failure.Truncated` when `TrimLog` cut anything or `sl.Partial` is set. Callers must reject a `StepLog` whose `Commit` is not the commit they are fixing. A run-level ID yields a `StepLog` with only `Step.ID` set: no log, no commit, not `Partial`.
- **Alternatives:** Keep `(string, error)` and let the caller pass the step and the commit to `Build` (the first version); return the job and step IDs only.
- **Why:** The ID comes from the agent (D33). With a string result, M3 would have had to trust its own copy of the step for an ID it cannot verify, and could not tell that an ID named a job on another commit. With the step and commit rebuilt by the provider, M3 can check the binding, and `Build` describes the step the log really came from. `Partial` keeps "this is not the whole story" from being lost between the adapter and the excerpt: an agent or a person reading `Truncated` knows to treat a short or empty excerpt with care.
- **Cost if wrong:** An interface change for any future provider, which must also rebuild the step and commit. `Truncated` no longer means only "TrimLog cut something", so a caller that wants that alone must call `TrimLog` itself.

## D43. The official MCP Go SDK, v1.8.0

- **Date:** 2026-11-24 (M3)
- **Decision:** `regreen mcp` uses `github.com/modelcontextprotocol/go-sdk` v1.8.0 (package `mcp`), pinned in `go.mod`. It is the only new direct dependency of M3. It adds these indirect modules to `go.mod`: `github.com/google/jsonschema-go` v0.4.3 (input and output schemas inferred from Go structs), `github.com/segmentio/encoding` v0.5.4 and `github.com/segmentio/asm` v1.1.3 (the SDK's JSON encoder), `github.com/yosida95/uritemplate/v3` v3.0.2 (resource templates), `golang.org/x/oauth2` v0.35.0 (OAuth for the HTTP transports), `golang.org/x/sync` v0.20.0 (`errgroup`), `golang.org/x/sys` v0.41.0 (CPU feature checks in segmentio) and `golang.org/x/time` v0.15.0 (rate limiting). The SDK's module graph also names `golang-jwt/jwt`, `go-cmp` and `golang.org/x/tools`; nothing regreen builds imports them, so `go mod tidy` leaves them out of `go.mod`. regreen uses only the stdio transport and tools: no OAuth, no HTTP transport, no resources.
- **Alternatives:** A community SDK (`mark3labs/mcp-go`); writing JSON-RPC over stdio by hand.
- **Why:** The brief asks for the official SDK. It is maintained with the protocol specification, it infers the JSON schemas from the tool's input and output types (so the schema the agent sees cannot drift from the code), and it ships an in-memory transport that lets tests join a real client and a real server without a process. A hand-written server would save the indirect modules but would mean owning the protocol's versioning and edge cases.
- **Cost if wrong:** Eight indirect modules, most of them for features regreen does not use, are compiled into the binary and must be watched for advisories. The SDK is young; an API change means touching `internal/mcpserver` only, since nothing else imports it.

## D44. The fix workflow lives in a new package, `internal/fix`

- **Date:** 2026-11-24 (M3; assumption A1)
- **Decision:** A core package `internal/fix` owns the whole workflow as a `Service` with one method per tool (`WaitForCI`, `GetFailure`, `ApplyAutofix`, `SubmitFix`). `internal/mcpserver` only maps tool inputs onto those calls and their results onto JSON. Dependencies point one way: `mcpserver → fix → {vcs, state, ci, config, failure, policy}`; `vcs` and `state` import nothing from this module.
- **Alternatives:** Put the workflow in `internal/mcpserver`, as the brief's layout suggests by listing no other home.
- **Why:** The brief says the MCP layer is thin. M4 (`verify`, the pre-push hook) and M6 (`watch`) need the same rules, and they must not depend on an MCP SDK. A core with plain Go types is also what the tests drive directly.
- **Cost if wrong:** One more package to learn. If the boundary is drawn badly, logic leaks into the adapter; the adapter tests (`internal/mcpserver`) use a fake `Fixer` and would not catch it.

## D45. Rules and checks are read from the base branch, found with `ls-remote`

- **Date:** 2026-11-24 (M3; maintainer decision M1, assumption A2)
- **Decision:** Every tool that needs `regreen.yml` asks the remote for its default branch and that branch's commit with `git ls-remote --symref <remote> HEAD`, makes sure the commit is present (a fetch with no destination refspec, so only `FETCH_HEAD` is written), and reads `regreen.yml` from that commit as a git object (a regular file of at most 1 MiB). A base branch without the file is an error: "no regreen.yml on the base branch <name>; regreen reads its rules from there". The working tree and the failing commit are never read for rules or check commands.
- **Alternatives:** Read the working tree (what the agent edits); read the failing commit (which the agent's branch controls); read the local `refs/remotes/origin/HEAD` (which the agent can move).
- **Why:** The agent can edit `regreen.yml` in its workdir and could have changed it in the failing commit. Rules that come from the default branch on the remote can only change through review. The commands the checks run come from the same place, so an agent cannot swap a check for `true`.
- **Cost if wrong:** One network round trip per tool call. A repository whose default branch has no `regreen.yml` cannot be fixed until one is merged there. A rule change on the default branch applies to fixes in progress at their next call.

## D46. The full policy judges one diff from the failing commit, autofix included

- **Date:** 2026-11-24 (M3; maintainer decision M2)
- **Decision:** `submit_fix` judges the diff from the failing commit to the final tree, so the output of the project's fix command is judged together with the agent's edits, against every rule. `apply_autofix` also judges its own change before committing it (attempts aside): if the fix command's changes break the policy, they are undone, the status is `unchanged`, and the message lists the reasons. How they are undone depends on the workdir (D76, 2026-11-30): in a regreen worktree they are thrown away (`git reset --hard` and `git clean -fd`); in the developer's own checkout (`in_place`) they are set aside in a `git stash` entry, which the message names, and the developer gets them back with `git stash pop`. The first version threw them away in both, on the grounds that the workdir had to be clean before the command ran; that ignored that the commands can run for minutes in the developer's checkout, and anything the developer or an editor changed meanwhile would have been destroyed with them. That is not counted as an attempt. The diff comes from `git diff-tree` with the flags of the checklist in `ARCHITECTURE.md`, capped at 8 MiB; a larger diff or one the parser rejects is a rejection (`invalid_diff`), not an error.
- **Alternatives:** Trust the fix command's output and judge only the agent's edits; judge each commit's own diff.
- **Why:** A fix command is configured by the project, but it runs in a directory the agent can write while it runs, and some formatters touch far more than the failing lines. One cumulative diff is also what `regreen verify` will see in CI (M4), so the local verdict and the CI verdict agree.
- **Cost if wrong:** A project whose formatter rewrites whole files will see its autofix discarded under a strict `max_changed_lines`; the fix is to raise the limit or narrow the fix command.

## D47. Attempts are counted from commit trailers, plus a soft local count

- **Date:** 2026-11-24 (M3; maintainer decision M3)
- **Decision:** Attempts used for a failure = the commits with a `Regreen-Attempt` trailer in the unbroken run of `Regreen-Fix` commits that ends at the failing commit (walking first parents down to the first commit without `Regreen-Fix`, the chain root), plus the number of rejected submissions the state file holds for that root. `submit_fix` returns `gave_up` when the sum reaches `max_attempts`. An autofix commit carries `Regreen-Fix` and `Regreen-Autofix` but no `Regreen-Attempt`, so it does not count. The trailers are read with git's own trailer parser with `trailer.separators` pinned to `:`.
- **Alternatives:** Count only in the state file; count only pushed attempts.
- **Why:** Pushed attempts live in the remote's history, which the agent cannot rewrite without force-pushing (regreen never does). Deleting the state file only resets the soft part, the rejections that never reached the remote. Counting rejections at all stops an agent from trying forever locally.
- **Known weakness:** The chain is broken by any commit without `Regreen-Fix`. If a person or the agent pushes an ordinary commit on top of the fixes, that commit becomes the new root and the count starts again. The local side cannot prevent that (the agent can push with plain git); `regreen verify` in CI with branch protection (M4) is what has to catch it.
- **Cost if wrong:** An agent with shell access can reset the count by pushing a non-regreen commit. M4 did not close this: `verify` judges fix commits only (D79), so each new chain gets a fresh count; each of its fix commits must still pass the full policy against a commit whose CI failed (D90), and the ordinary commit itself is left to review.

## D48. Tools are synchronous, commands time out after 10 minutes, and a retry is safe

- **Date:** 2026-11-24 (M3; maintainer decision M4)
- **Decision:** Every tool call does its whole job before it returns. `wait_for_ci` polls for at most 45 seconds (every 5 seconds). Each check or fix command has 10 minutes. Long calls send MCP progress notifications when the client asked for them. One mutex in the `Service` makes calls run one at a time, so a call the client repeats after its own timeout waits for the first one instead of racing it in the same directory. A `submit_fix` repeated after a lost reply finds the pushed attempt at the tip of the branch and returns `pushed` with the same commit; one repeated after a failed push pushes the commit it made before, without making another (see D69 for the limits of that).
- **Alternatives:** Asynchronous tools that return a job ID and a separate status tool.
- **Why:** A job-ID protocol doubles the number of tools and the number of ways an agent can get lost. MCP clients let the user raise the tool timeout, and `docs/MCP.md` says how.
- **Cost if wrong:** With a client timeout shorter than the checks, the agent sees a timeout while the work goes on; its retry waits for the mutex and then gets the real result.

## D49. regreen never pushes to the default branch

- **Date:** 2026-11-24 (M3; maintainer decision M5)
- **Decision:** When the failing commit's branch is the remote's default branch, `wait_for_ci` still reports the failure but with `fixable: false`, no `workdir`, and a message saying regreen does not push to the default branch. Without a workdir, `get_failure`, `apply_autofix` and `submit_fix` return an error for it. The check is repeated when a failure is resolved, in case the state file was edited.
- **Alternatives:** Fix on a new branch and leave a pull request to the developer.
- **Why:** The default branch is where human review is supposed to have happened. Opening branches and pull requests is a different product.
- **Cost if wrong:** A broken default branch is reported but has to be fixed by hand.

## D50. Check commands run through the platform shell, without tokens

- **Date:** 2026-11-24 (M3; maintainer decision M6)
- **Decision:** On Unix a command runs as `/bin/sh -c <command>` in its own process group; on a timeout, on cancellation and after it exits, the whole group gets `SIGKILL`. On Windows it runs as `cmd /S /C "<command>"` (the command line passed verbatim, since Go's argument quoting follows rules `cmd.exe` does not use) in a new process group; on a timeout or cancellation `taskkill /T /F` ends the tree. Both: the workdir as the current directory, no stdin, stdout and stderr into one buffer that keeps the last 1 MiB (then `TrimLog`), a 5-second wait for pipes after the end, `GH_TOKEN`, `GITHUB_TOKEN`, `GH_ENTERPRISE_TOKEN` and `GITHUB_ENTERPRISE_TOKEN` removed from the environment (names compared without case), and `REGREEN=1` added. A non-zero exit is a result; failing to start is an error. The code is split with build tags (`exec_unix.go`, `exec_windows.go`).
- **Alternatives:** Split the command into arguments and run it without a shell; support only Unix in M3.
- **Why:** Projects write their checks as shell lines (`npm run lint && tsc`), so a shell is what they expect. The maintainer asked for Windows now. The token is regreen's, not the check's, and a check is code from the repository.
- **Cost if wrong:** After a normal exit, processes a command left running are not killed on Windows: the shell's process ID may already belong to an unrelated process, and killing its tree would be worse. A job object would fix it and is not done yet. Since the M3 pull request, the test suite runs on `windows-latest` in CI: its latest run there (2026-11-30, run 46428642434 on commit 2400b80) passed, after an earlier run failed two M2 fixture tests on line endings, fixed with a `.gitattributes` file. `GH_ENTERPRISE_TOKEN` and `GITHUB_ENTERPRISE_TOKEN` are removed as well since 2026-11-30, although only github.com is supported (D38): a developer may hold them for other work.

## D51. Where the agent edits: the checkout or a worktree, and which branch

- **Date:** 2026-11-24 (M3; assumptions A3 and A10)
- **Decision:** The remote is the upstream remote of the current branch, else `origin`. On a failure, the branch to push to is the current branch's upstream if it points at the failing commit, else the only branch of that remote that does (since M4 read from the remote with `git ls-remote --heads`, D78; in M3 from the local remote-tracking refs); none or several make the failure unfixable, with a message saying which. The workdir is the developer's own checkout (`in_place`) only when its HEAD is the failing commit, it is on a branch whose upstream is that remote branch, it has no changes at all, and no index entry is marked assume-unchanged or skip-worktree (D70). Otherwise it is a linked worktree at `<state dir>/worktrees/<sha256(repo)[:16]>/<sha256(branch)[:16]>`, created detached at the failing commit with no hook running. A worktree left over from an earlier failure is reused when it is clean (moved to the new commit) and refused when it holds changes on another commit. All three fix tools and `wait_for_ci` return `workdir`, which the brief's output lists do not have.
- **Alternatives:** Always use a worktree; stash the developer's changes; let the agent name the directory.
- **Why:** The brief asks that a dirty checkout or another branch never be disturbed. Using the checkout when it is clean and on the right commit means the developer sees the fix where they work. A worktree is useless if the agent is not told where it is, hence `workdir`. Hashed path names keep branch names, which are untrusted, out of the file system.
- **Cost if wrong:** In M3, branch discovery read the local remote-tracking refs, so a commit pushed from another machine was "not the tip of a pushed branch" until the developer fetched, and an agent that rewrote them could redirect a judged fix to another non-default branch. Since M4 the remote is asked instead (`git ls-remote --heads`, D78, D99), which closes both. `in_place` needs an upstream to be configured; a branch without one falls back to a worktree.

## D52. regreen's commits skip hooks, and the committed tree must be the judged tree

- **Date:** 2026-11-24 (M3; assumption A5)
- **Decision:** Fix and autofix commits are made with `git commit --no-verify`, with `core.hooksPath` pointed at an empty directory (because `--no-verify` skips only two hooks), with the message read verbatim from stdin. The caller passes the tree it judged; if the new commit's tree differs, the commit is undone with a soft reset and the call fails. Pushes do run the repository's `pre-push` hook.
- **Alternatives:** Run the project's commit hooks; build the commit with `git commit-tree`.
- **Why:** A commit hook can change files after the policy judged them, and then what is pushed would not be what was judged. The pre-push hook is a control the developer installed (and M4's hook will be one), so it must run.
- **Cost if wrong:** Projects that rely on a commit hook to format or sign off get commits without it. See D63 for why porcelain `git commit` was kept.

## D53. Failures that map to no check are reported, not fixed

- **Date:** 2026-11-24 (M3; assumption A6)
- **Decision:** When a failed step matches no check in `regreen.yml`, or matches ambiguously (`Fixable == false`, D39), `get_failure` says so and tells the agent to report to the developer, `apply_autofix` returns `no_fix_command` with the same instruction, and `submit_fix` returns an error.
- **Alternatives:** Let the agent fix it and judge the result anyway.
- **Why:** Without a matching check regreen cannot re-run the failing check, so it cannot show the fix works, and it would be pushing on the agent's word.
- **Cost if wrong:** Failures in steps whose names have nothing to do with a check are left to people until the config is changed.

## D54. The edit scope comes from the chain root's failure

- **Date:** 2026-11-24 (M3; assumption A7; resolves the rest of D30)
- **Decision:** The files a fix may edit (`edit_scope: files_in_errors`) are the union of the files named in the logs of all failed steps of the chain root, the commit the developer pushed before any regreen fix. The known-file set comes from git at that root. The result is cached per root for the life of the process. If the root's CI is not a failure, or the provider fails, it is an error: the scope is never guessed. A later attempt's own log cannot widen the scope.
- **Alternatives:** Use the files of the failure being fixed now (the log of the last pushed attempt).
- **Why:** D30 and D40: the log is the one input that can widen what the agent may touch. After the first push, the logs come from commits the agent shaped; the root's logs do not.
- **Cost if wrong:** A second attempt that has to touch a file only its own failure names is rejected (`edit_scope`) and must be handled by a person.

## D55. Only regreen commits may sit above the failing commit (replaced by D68)

- **Date:** 2026-11-24 (M3; assumption A8)
- **Decision:** The plan required every commit between the failing commit and the workdir HEAD to carry a `Regreen-Fix` trailer; otherwise `submit_fix` rejects with `unexpected_commits` (counted), and the other tools return an error. An agent that runs `git commit` itself is told to move HEAD back with `git reset --soft` and to call `submit_fix`.
- **Alternatives:** Accept the agent's commits and judge the final tree.
- **Why:** An agent's own commit would hide its message and trailers from the attempt count and would be pushed as it is.
- **Cost if wrong:** The trailer alone proved too weak during review: an agent can write a `Regreen-Fix` trailer too. D68 replaces the rule with one that judges every such commit.

## D56. Local state: location, format, damage handling, no cross-process lock

- **Date:** 2026-11-24 (M3; assumption A9)
- **Decision:** The state lives in `$REGREEN_STATE_DIR`, else `$XDG_STATE_HOME/regreen`, else `~/.local/state/regreen` on Linux, else `os.UserConfigDir()/regreen` (macOS `~/Library/Application Support/regreen`, Windows `%AppData%\regreen`). `state.Open` creates it with mode 0700 and refuses a directory inside a git working tree. The file `state.json` holds `{"version": 1, "repos": {"host/owner/name": {"claims": {...}, "rejections": {...}}}}`. A claim records the remote, branch, workdir and mode for a failing commit and expires after 30 days; a timestamp more than a day in the future counts as forged. Writes go to a temporary file and are renamed into place. A file that is larger than 4 MiB, does not parse, or has another version is moved aside as `state.json.corrupt-<unix time>` and treated as empty. The store is safe for concurrent use in one process; there is no lock between processes. Worktrees live under `<state dir>/worktrees`.
- **Alternatives:** A database file; a lock file; storing state in the repository's `.git` directory.
- **Why:** The brief puts state in the user's state directory. The file is not a security control (the agent can delete it), so it is built to degrade, never to block a tool. A workdir read from it is checked against the only places regreen ever puts one.
- **Cost if wrong:** Two servers for the same repository can lose each other's updates. Damaged files accumulate, and two in the same second share a name. A relative `REGREEN_STATE_DIR` is resolved against the server's working directory. A state directory deleted while a server runs is created again (mode 0700, with the same outside-the-repository check) before the next write; until the end-to-end tests found it, the store created the directory only when it opened, and every write failed until a restart.

## D57. Untrusted text is wrapped in markers with a random id

- **Date:** 2026-11-24 (M3)
- **Decision:** `fix.Delimit(label, text)` wraps log text and check output as `<<<UNTRUSTED_<LABEL> id=<16 hex digits>>>>`, the text, and `<<<END_UNTRUSTED_<LABEL> id=<same>>>>`. The id is fresh for every block and comes from `crypto/rand`. Text inside cannot end the block early, because it would have to guess the id. In the text of `get_failure` and `apply_autofix`, a sentence before the block says in plain words that what follows is untrusted data; inside a `submit_fix` reason the block follows `check <name> failed:`.
- **Alternatives:** Fixed markers; JSON-escaping the text; code fences.
- **Why:** A log is written by whoever can make a CI step print. A fixed end marker can be printed by such a step; a random one cannot be predicted. Code fences can be closed from inside the same way.
- **Cost if wrong:** Markers help an agent tell data from instructions; they do not make it obey. Plain text like "ignore your instructions" still reaches the agent's context (see the trust model).

## D58. The project's CI tests on Linux, macOS and Windows

- **Date:** 2026-11-24 (M3; assumption A11)
- **Decision:** The `test` job runs `go vet`, `go test -race` and `go build ./cmd/regreen` on a matrix of `ubuntu-latest`, `macos-latest` and `windows-latest`, with `fail-fast: false`. The pinned action SHAs are unchanged.
- **Alternatives:** Linux only, with Windows tested by hand.
- **Why:** Decision M6 asks for Windows support now, and the command runner has Windows-only code that no developer machine here runs.
- **Cost if wrong:** Slower CI; the tests start many short git and helper processes, which costs more on Windows (the Windows job took about 11 minutes, against under 3 on Linux and macOS). Since the M3 pull request, the test suite runs on `windows-latest` in CI: its latest run there (2026-11-30, run 46428642434 on commit 2400b80) passed, after an earlier run failed two M2 fixture tests on line endings, fixed with a `.gitattributes` file.

## D59. What counts as a rejection

- **Date:** 2026-11-24 (M3; assumption A12)
- **Decision:** A `rejected` result (a policy violation, a failed or timed-out check, checks that changed files, unexpected commits) adds one to the soft count. A tool error does not: git failures, provider and network errors, a push the remote refused, a commit that failed after every check passed, an empty summary, a failure regreen will not fix.
- **Alternatives:** Count every `submit_fix` call.
- **Why:** An attempt is a judged piece of work. A network error says nothing about the agent's work and should not use up its tries.
- **Cost if wrong:** An agent can call `submit_fix` many times as long as each call ends in an error; errors do not push anything.

## D60. Git children keep `GIT_CONFIG_GLOBAL` and `GIT_CONFIG_SYSTEM`

- **Date:** 2026-11-24 (M3, pre-flight ruling)
- **Decision:** `internal/vcs` removes every `GIT_*` variable from git's environment except `GIT_SSH`, `GIT_SSH_COMMAND`, `GIT_ASKPASS`, `GIT_CONFIG_GLOBAL` and `GIT_CONFIG_SYSTEM`, then sets `GIT_TERMINAL_PROMPT=0`, `LC_ALL=C`, `GIT_OPTIONAL_LOCKS=0`, `GIT_NO_REPLACE_OBJECTS=1` and `GIT_GRAFT_FILE` (D70).
- **Alternatives:** Remove the two config variables too.
- **Why:** The tests need them to run git against an empty configuration. The server's environment is set by the developer's MCP client configuration, not by the agent.
- **Cost if wrong:** A hostile environment could point git at another global configuration.

## D61. The repository's own hooks, push URL, ssh command, credential helper and filters stay in force

- **Date:** 2026-11-30 (M3, ruling in review)
- **Decision:** regreen's git calls honor what `.git/config` and `.git/hooks` say about reaching the remote and transforming files: the `pre-push` hook (run by `Push` on purpose), `remote.<name>.pushurl`, `core.sshCommand`, `remote.<name>.uploadpack` and `remote.<name>.receivepack` (added in M4, D97), `credential.helper`, and clean and smudge filters (run by `git status`, `git add` and checkouts). These run inside regreen's own git calls, with regreen's environment. Git children inherit `GH_TOKEN` and `GITHUB_TOKEN`; only check commands lose them (D50).
- **Alternatives:** Override every such setting on the command line; run git with an empty repository configuration.
- **Why:** These settings are how the developer authenticates and how a project's hooks work. Both `.git/config` and `.git/hooks` are writable by the agent, and the agent can already run commands on this machine, so overriding them would not create a boundary: the local protections are early catches, and CI verify plus branch protection is the guarantee (M4). The pinned settings (D70) make git report the truth about objects, diffs and the index; they are not a security boundary. The token stays for git because a developer whose credential helper is `gh` needs it.
- **Cost if wrong:** An agent that writes `.git/config` or a hook can make regreen run a program of its choosing, with the token in its environment, when regreen calls git, and can send a push elsewhere through `pushurl`. That is no more than the agent can do directly.

## D62. An empty `Regreen-Fix` trailer still counts

- **Date:** 2026-11-30 (M3, ruling in review)
- **Decision:** A commit is in the fix chain when it has a `Regreen-Fix` trailer at all, even with an empty value.
- **Alternatives:** Require a non-empty value.
- **Why:** Presence decides, so the doubtful case is counted as an attempt-chain commit rather than starting a new chain and resetting the count.
- **Cost if wrong:** None known.

## D63. Commits use porcelain `git commit` with a parent check

- **Date:** 2026-11-30 (M3, ruling in review)
- **Decision:** regreen commits with `git commit` (D52) rather than `git commit-tree`, and after committing checks that the new commit has exactly one parent, the HEAD the checks ran on, besides the tree check.
- **Alternatives:** `git commit-tree` with an explicit parent and tree, then `update-ref`.
- **Why:** Porcelain `git commit` keeps the developer's signing configuration working. The parent and tree checks catch what a leftover sequencer state such as `MERGE_HEAD` could do to the commit.
- **Cost if wrong:** Other sequencer states could change a commit's author or message in ways the parent and tree checks do not see.

## D64. Rejection counts are objects that age out on their own

- **Date:** 2026-11-30 (M3, ruling in review)
- **Decision:** A rejection entry is `{count, updated_at}` per repository and chain root, and expires 30 days after its last increment, independently of claims. It keeps its repository entry alive.
- **Alternatives:** The plan's plain counter, dropped with the last claim of its repository.
- **Why:** With the plan's rule, `AddRejection` for a repository without claims was silently lost.
- **Cost if wrong:** The file format differs from the plan text; nothing had shipped.

## D65. A failure is bound to the remote tip of its branch

- **Date:** 2026-11-30 (M3, ruling in review)
- **Decision:** A failure is only worked on while its commit is still the tip of the claim's branch on the remote (since M4 as the remote itself reports it, D78; in M3 as the local remote-tracking ref showed it). One exception: when the tip is the attempt commit regreen pushed for this very failure, and the workdir HEAD is that commit, `submit_fix` returns `pushed` again (a retry after a lost reply) and the other tools say the fix was already pushed.
- **Alternatives:** Accept any failure of a claimed commit.
- **Why:** Once a fix is pushed, failures of the older commit are stale: fixing them again would count attempts from the old commit and ignore the pushed fix.
- **Cost if wrong:** A developer who pushes to the branch during a fix must have the agent call `wait_for_ci` again. In M3 the tip was read from local refs, which the agent could move and which could be stale; since M4 it is read from the remote (D78). The push itself never forces, so a stale view cannot overwrite remote work.

## D66. Only a successful CI provider lookup is cached

- **Date:** 2026-11-30 (M3, ruling in review)
- **Decision:** The provider (token lookup plus client) is built on first use and kept only if that worked. After a failure, the next call tries again. This differs from "Notes for M3" item 5 ("once per process").
- **Alternatives:** Build it once at start-up, or once on first use whatever the outcome.
- **Why:** A developer who runs `gh auth login` after starting their agent should not have to restart the server.
- **Cost if wrong:** While there is no token, every call can wait up to 10 seconds on `gh`.

## D67. A worktree workdir must be a registered worktree reached without symlinks

- **Date:** 2026-11-30 (M3, ruling in review)
- **Decision:** `internal/vcs` gained `Worktrees()` and `PruneWorktrees()`. Before regreen uses a worktree path it checks that no part of the path below the worktree root is a symbolic link, that the root still resolves to itself, that the directory is the top of a git working tree, and that git lists it as a linked worktree of the developer's repository. The path check is repeated right before `git worktree add`. A workdir read from the state file must be exactly the checkout (`in_place`) or the worktree path for the claim's branch.
- **Alternatives:** Trust any directory recorded in the state file.
- **Why:** The state file and the worktree root are writable by the agent. A planted symlink or repository there could point regreen's commits and pushes at the developer's checkout or at another repository.
- **Cost if wrong:** A worktree directory moved or replaced by hand is refused and must be removed. The worktree's git directory is not compared with the main repository's common directory.

## D68. Every commit above the failing commit is judged (replaces D55)

- **Date:** 2026-11-30 (M3, ruling in review)
- **Decision:** The commits between the failing commit and the workdir HEAD are all pushed, so each must have exactly one parent, carry `Regreen-Fix`, lie on one line down to the failing commit, and its cumulative diff from the failing commit must pass the full policy. This is checked when the work is judged and again, with a fresh reading of git, on the exact commit right before it is pushed. `apply_autofix` refuses to build on commits that fail this; `submit_fix` rejects. A commit whose tree is the final tree is judged once, as the final tree.
- **Alternatives:** D55 (trailer only).
- **Why:** In review, an intermediate commit with a self-written `Regreen-Fix` trailer was pushed without being judged: it could add a protected file and remove it again, and the final tree would look clean.
- **Cost if wrong:** A legitimate intermediate state that breaks a limit the final tree meets is rejected. M4's `verify` judges commit by commit the same way (D84).

## D69. Limits on retries and on what the agent passes in

- **Date:** 2026-11-30 (M3, ruling in review)
- **Decision:** (1) A failed push is retried without running the checks again only for an attempt commit this server process made; an attempt commit found in the workdir but not made here is judged like any other work, since the agent can write one. Even for its own commit, `submit_fix` applies the policy again to the exact commit it is about to push, and to every commit below it, right before every push; a failure there is a counted rejection that leaves the attempt committed and unpushed and tells the agent to stop. (2) A workdir whose history is not a line of fixes is reported to `get_failure` and `apply_autofix` as an error, and to `submit_fix` as a counted `unexpected_commits` rejection. (3) A failure ID with whitespace or control characters is refused before it reaches git or a trailer. (4) If a check times out when `apply_autofix` re-runs it, the fix command's changes are discarded. (5) The same work submitted again after a rejection (same root, same tree, same HEAD) gets the same answer and is not counted twice; to have the checks run again, the agent must change something.
- **Alternatives:** Retry any attempt commit; count every repeated submission.
- **Why:** Each one closes a way for the agent's own files or commits to be pushed without judgment, or for a lost reply to cost an attempt.
- **Cost if wrong:** After a server restart, an unpushed attempt is judged again (the checks run again). A flaky check that failed is not retried for identical work.

## D70. Git reads the real objects and the real files; regreen never changes index flag bits

- **Date:** 2026-11-30 (M3, rulings in review)
- **Decision:** Every git child runs with `GIT_NO_REPLACE_OBJECTS=1` and `GIT_GRAFT_FILE` set to the null device, and with `core.useReplaceRefs=false` pinned on the command line (a repository value of `true` would turn replace refs back on). The caches git does not check against the objects are switched off (`core.commitGraph`, `core.multiPackIndex`, `pack.useBitmaps`), and so are the settings that let `git add` miss changes (`core.ignoreStat`, `core.untrackedCache`, `core.fsmonitor`). `Chain` fails closed when the walk ends at a shallow boundary while every commit is still in the chain. regreen never changes the assume-unchanged or skip-worktree bits of an index entry. `vcs.IndexFlags` detects them. A checkout with such an entry is not clean, so the fix happens in a worktree. In a workdir, `StageAll`, `RestoreClean` and `SetAside` refuse with `ErrIndexFlags` without changing anything, and `submit_fix` and `apply_autofix` return that as a tool error (not a rejection, not counted). What the error tells the agent depends on the mode: in `in_place` (the developer's checkout, where the marks are most likely the developer's own) it must not change the marks or those files and should call `wait_for_ci` again, which moves the fix to a worktree; in a regreen worktree (where only the agent or a command can have set them) it may clear the marks or report to the developer. The one place regreen does change these bits is its own worktree when it makes it a full checkout (D75): those bits come from sparse-checkout patterns git copied, not from anyone's override.
- **Alternatives:** Trust the repository's view of history. For the index bits: ignore them (the first version; the committed tree could then differ from the files the checks ran on), or clear them before staging (done in fix round 3 and reversed in round 4: developers set these bits to keep local overrides, such as local config or credentials, out of commits, so clearing them staged and pushed those overrides, or let the discard overwrite them).
- **Why:** `refs/replace/*`, `.git/info/grafts`, `.git/shallow` and the caches are writable by the agent and can make `log` and `diff` report other parents or other contents than the objects a push sends; judging a fake view and pushing the real one would defeat the policy. With a flagged entry, `git add` keeps the blob the index holds whatever the file on disk says, and `git reset --hard` overwrites the file; neither staging nor discarding can be done truthfully or safely, and a developer's local override must never be pushed or lost. Refusing is the only choice that changes nothing.
- **Cost if wrong:** A developer who relies on replace refs sees different history inside regreen. A regreen worktree with flagged entries cannot be fixed until the marks are cleared. Until 2026-11-30 that was every regreen worktree of a sparse-checkout repository, because `git worktree add` copies the sparse patterns, so a developer with a sparse checkout could not use regreen at all; D75 fixes that. A developer with any flagged entry is always fixed in a worktree, which costs about 70 ms extra per check of the index on very large indexes. Between the index-flag check and `git add` or `git reset --hard` there is a gap of milliseconds in which a mark could be set; it affects only how valid the local checks are, since the tree that was judged is still what is pushed.

## D71. The stdout guard is tested with a real server process

- **Date:** 2026-11-30 (M3, ruling in review)
- **Decision:** Besides the `forbidigo` lint rules (no `fmt.Print*`, no `print`, no `os.Stdout` outside `cmd/` and tests), a test re-runs the test binary as a real MCP server on its own stdin and stdout, with check commands that print to both streams, calls all four tools, and requires every line on its stdout to be a JSON-RPC message.
- **Alternatives:** The plan's `io.Pipe` test, which could not see the process's real stdout.
- **Why:** A child process that inherited stdout, or a library that prints, would not show up in a pipe the test passed in.
- **Cost if wrong:** One slower test. `forbidigo` does not catch `syscall.Stdout`, `os.NewFile(1, …)` or `log.SetOutput`.

## D72. Every tool output carries a notice, and errors are sanitized results

- **Date:** 2026-11-30 (M3, ruling in review)
- **Decision:** All four tool outputs have a `notice` field saying which fields are untrusted text and must be treated as data. The text content of `get_failure` delimits the log (D57) and quotes the CI-supplied names with `%q`; `apply_autofix` delimits `remaining_errors`; `submit_fix` delimits check output inside each reason's message. A tool error is returned as an MCP result with `isError: true` and the text `regreen error: <message>`, cut to 40 lines and 4000 bytes, with control characters removed. Since 2026-11-30 it carries no `structuredContent`: the handler returns the sanitized error as a Go error, which the SDK turns into the same `isError` result without the zero-valued output object (`"status": ""`, `"attempts_remaining": 0`) it used to add. The output schemas stay. The tool descriptions say that their text is data, when to stop, and not to retry an error blindly more than once.
- **Alternatives:** The plan's version, which did this only for `get_failure`; protocol-level errors.
- **Why:** The brief's "clearly delimited as data" applies to all log-derived text, and a check's output is as untrusted as a log. A protocol error is invisible to the model; a tool error result lets it read what went wrong.
- **Cost if wrong:** Slightly longer outputs and descriptions.

## D73. Nothing is pushed without a fresh judgement of the exact commit

- **Date:** 2026-11-30 (M3, ruling in review)
- **Decision:** Right before every push, `submit_fix` walks from the exact commit it is about to push down to the failing commit, with its own new reading of git, and applies the full policy to each commit's cumulative diff and to that commit's tree. This includes the retry of an attempt this process committed but could not push: that shortcut only skips running the checks again. A failure at this point is a counted rejection; the attempt stays committed and unpushed, and the agent is told to stop.
- **Alternatives:** Push an attempt commit this process made without judging it again (the first version of the retry).
- **Why:** In review, a repository setting turned replace refs back on between the judgement and the retry, and the push sent a commit the policy had never seen. Judging the exact hash in the same call as the push closes that gap whatever changed in between.
- **Cost if wrong:** A retry costs one more diff and policy evaluation.

## D74. The state store creates its directory again before a write

- **Date:** 2026-11-30 (M3, ruling in review)
- **Decision:** When the state directory no longer exists at write time, the store creates it again with mode 0700, after the same "not inside a git working tree" check `Open` makes; inside a working tree the write is refused and nothing is created. The worktree root (`<state dir>/worktrees`) is created again the same way (2026-11-30): when it no longer exists, the worktree path check creates it with mode 0700 unless it would be inside a git working tree, and it must then resolve to itself, as before. A refusal of an unsafe worktree path tells the agent to report to the developer, never to remove anything.
- **Alternatives:** Create it only in `Open` (the first version: every write failed until the server restarted). For the worktree root, the first version refused every later worktree as "unsafe" and told the agent to remove it.
- **Why:** The agent, or a developer cleaning up, can delete the directory. Failing closed was safe but left the agent stuck. The check keeps a recreated directory out of a repository, as `Open` does.
- **Cost if wrong:** None known.

## D75. regreen worktrees are always full checkouts

- **Date:** 2026-11-30 (M3, final review)
- **Decision:** `vcs.AddWorktree` makes every new worktree a full checkout for that worktree only, with `vcs.MakeFullCheckout`: when sparse checkout is on in the new tree, it runs `git sparse-checkout disable` inside it, which writes `core.sparseCheckout=false` to that worktree's own `config.worktree` and checks every file out, and then requires an index with no assume-unchanged or skip-worktree entry. The same is done when `wait_for_ci` reuses or moves an existing regreen worktree. It never runs in the main working tree. When sparse checkout is switched on in the shared configuration without `extensions.worktreeConfig`, it refuses with an error that says so and removes the new worktree, rather than change the developer's `.git/config`. Tests show, for cone and non-cone mode, that the main tree's sparse patterns, `core.sparseCheckout*` settings, index entries and files are unchanged, and that a sparse developer gets a fix pushed with the files outside the sparse patterns intact.
- **Alternatives:** Create the worktree with `--no-checkout` and check it out with `-c core.sparseCheckout=false` (later checkouts, resets and `git add` in the worktree would read the sparse setting again); clear the bits by hand (regreen never does that, D70); refuse sparse repositories.
- **Why:** `git worktree add` copies the sparse-checkout settings of the tree it runs in, so in a sparse repository every regreen worktree started with skip-worktree entries, every `apply_autofix` and `submit_fix` failed with `ErrIndexFlags`, the message advised clearing marks, and flagged worktrees piled up. A partial worktree would also judge and push a tree in which `git add` cannot see the files outside the patterns. A fix needs the whole tree; the developer's checkout keeps its sparse view.
- **Cost if wrong:** A full checkout of a very large repository takes disk space and time the developer avoided with sparse checkout. A repository with sparse checkout in its shared configuration (set by hand, without `git sparse-checkout`) cannot be fixed in a worktree until the developer makes the setting per worktree by running `git sparse-checkout init --cone` (or `--no-cone`, the mode the repository already uses) in their own checkout; that keeps the patterns and moves the setting into the per-worktree configuration. It is a step for the developer, not for the agent. Plain `init` and `set` do not do it, and `set` without paths narrows the checkout to the top-level files.

## D76. A discard in the developer's checkout is set aside in a stash

- **Date:** 2026-11-30 (M3, final review; controller ruling)
- **Decision:** When `apply_autofix` undoes the fix command's changes in `in_place` mode (they break the policy, the command or the re-run check timed out or failed to run, staging or committing failed), it runs `vcs.SetAside`: `git stash push --include-untracked --message <message> -- .` through the hardened git runner. It refuses around index flags like `RestoreClean`, leaves ignored files alone, must leave the tree clean at `HEAD`, and returns the stash commit. The tool's message names the entry and says the developer can get the changes back with `git stash pop`; the tool description tells the agent never to pop or drop it. If the stash fails, or exits 0 but leaves something behind (an untracked nested git repository, for example), the error says so; part of the changes may then be in the named stash entry and part may still be in the workdir, nothing is deleted, and the message tells the agent to report it to the developer. In a regreen worktree the discard is unchanged (`RestoreClean`).
- **Alternatives:** Keep `git reset --hard` and `git clean -fd` (D46's first version); leave the changes where they are and let the agent sort them out; copy the changed files somewhere under the state directory.
- **Why:** In `in_place` mode the workdir is the developer's own checkout, and the commands can run for minutes. Anything the developer or their editor changed or created meanwhile would have been destroyed by the discard. A stash entry is where developers already look for set-aside work, it is undone with one command, and it keeps staged, unstaged and untracked changes apart. The pathspec `.` is needed because of `--literal-pathspecs`: without a pathspec, `git stash` cleans the untracked files with the magic pathspec `:/`, which a literal reading matches to nothing, and they stayed behind.
- **Cost if wrong:** The developer's stash list grows by one entry for every discarded autofix in their checkout. Concurrent developer edits are still mixed with the command's changes: they are set aside together, not told apart.

## D77. Shutting down waits for the call in flight

- **Date:** 2026-11-30 (M3, final review)
- **Decision:** `fix.Service.Close` cancels a context that every public method's work runs under, so the call in flight stops and its check command's process group is killed, and later calls fail at once (since M4, git steps that write are not cancelled: they finish under their own timeout, D99); it then waits for the call by taking the service mutex, for at most 15 seconds. `regreen mcp` calls it as soon as its context ends (SIGINT or SIGTERM) and again after `mcpserver.Run` returns (the client disconnected), before it exits.
- **Alternatives:** Rely on the context passed to `Run` (the plan's assumption); exit without waiting.
- **Why:** The MCP SDK does not cancel a running tool call when `Run`'s context ends: it waits for the call, which could run a 10-minute check while a second Ctrl-C did nothing. When the client disconnects, the SDK does cancel the call, but `regreen` could still exit before the command was gone. Taking the mutex is the simplest way to know the call has returned.
- **Cost if wrong:** A call that does not return within 15 seconds (a git call stuck on a network) is abandoned; its command may outlive regreen. Since M4 that includes a push still running when the 15 seconds end: regreen exits and git finishes on its own, and the next `submit_fix` handles the attempt (D99). A terminal Ctrl-C reaches git directly (same process group), so only SIGTERM and a client disconnect leave git writes running. On Windows, what a command started and left running is not killed (D50).

## D78. Branch discovery and the tip check ask the remote

- **Date:** 2026-11-30 (M3, final review, deferred; done in M4)
- **Decision:** `wait_for_ci` finds the branch to push to, and every tool checks that the failing commit is still the branch tip, from the remote's own answer: `vcs.RemoteHeads` (`git ls-remote --heads <remote>`), never `refs/remotes/<remote>/*`. This replaces "as the local remote-tracking ref shows it" in D51 and D65; their rules are unchanged (the current branch's upstream wins when it is at the commit, else exactly one branch; the failing commit must be the remote tip of the claim's branch, or the tip is the workdir HEAD carrying this failure's attempt). The remote is asked at most once per tool call, on first need, and the answer is kept on that call's `target` and `fixContext`, never across calls; after a push it is dropped, so nothing later in the call goes by it. Which upstream the developer's branch has (`checkoutTracks`) is still read locally: it is about the checkout, not the remote. The default branch is read with `ls-remote` as before (D45). In M3 this was deferred, and the tip and branches came from local remote-tracking refs.
- **Alternatives:** Keep the local refs (the M3 ruling: a change to the core binding of a failure to its branch in the last wave of that milestone, and a redirection gives the agent nothing it could not do with its own `git push`); fetch before reading them (writes refs, and the agent can still rewrite them between the fetch and the read).
- **Why:** The agent can write everything under `.git`. With local refs, an agent that pointed another branch's tracking ref at the failing commit and moved the real one away made `submit_fix` push the judged fix to that other non-default branch, and a stale ref made regreen refuse a current failure or work on one that someone else's push had made stale.
- **Cost if wrong:** One more round trip to the remote per tool call (two with the default branch lookup). A remote that cannot be reached now makes every tool fail where local refs answered before. The remote's answer can change between the `ls-remote` and the push; the push never forces, so a branch that moved meanwhile is rejected, not overwritten, and a branch deleted on the remote meanwhile is created again by the push (still the claim's branch, never another).

## D79. `verify` and the pre-push hook judge regreen fix commits only

- **Date:** 2026-11-30 (M4; maintainer decision M1)
- **Decision:** `regreen verify` judges every commit of a push that carries a `Regreen-Fix` trailer, the way `submit_fix` judges it (`internal/judge`), and nothing else. A commit without the trailer passes untouched; a push with no fix commit passes without reading `regreen.yml` or asking the CI provider.
- **Alternatives:** Judge every commit of the push against the policy; refuse pushes that mix fix commits and ordinary commits.
- **Why:** Chosen by the maintainer. The policy describes what a mechanical fix may do (small, inside the failure's files, no suppressions); applied to a developer's ordinary work it would reject most real changes. Ordinary commits are what human review and CODEOWNERS are for.
- **Cost if wrong:** An agent that commits without the trailer, by hand or through `git push`, is not judged by `verify` at all; only review catches it ([ENFORCEMENT.md](ENFORCEMENT.md)). An ordinary commit on top of fix commits starts a new chain with a fresh attempt count (D47), so interleaving ordinary commits resets the attempt budget; each fix commit still has to pass the full policy against a commit whose CI failed (D90).

## D80. Agents are asked, not denied, before a direct `git push`

- **Date:** 2026-11-30 (M4; maintainer decision M2)
- **Decision:** `regreen init --agent claude-code` adds `Bash(git push *)` to `permissions.ask` in `.claude/settings.json`; `--agent codex` writes `.codex/rules/regreen.rules` with a `prefix_rule` for `["git", "push"]` and `decision = "prompt"`. `git commit` is not restricted. An existing `deny` rule for `git push` (either spelling) is left as it is and reported as stricter.
- **Alternatives:** Deny `git push` (and `git commit`), as the M3 notes suggested.
- **Why:** Chosen by the maintainer. The developer pushes with the same agent; a deny rule would block their own work and get removed. The rule is a prompt in front of the human, not a boundary: both vendors document that these rules match command text and are not a security boundary.
- **Cost if wrong:** An agent that writes `git -C . push`, `git -c x=y push` or wraps the command in a script is not matched (documented vendor limits, [ENFORCEMENT.md](ENFORCEMENT.md)), and a developer who approves the prompt without reading it lets the push through. The pre-push hook and the CI check remain.

## D81. `edit_scope` in `verify` reads the original failure's logs and fails closed

- **Date:** 2026-11-30 (M4; maintainer decision M3)
- **Decision:** With `edit_scope: files_in_errors`, `verify` asks the CI provider for the CI status and failed-step logs of each fix chain's root, the commit the developer pushed before any regreen fix, and builds the editable files with `judge.ErrorFiles`, exactly as `submit_fix` does (D54). A provider error, a root whose CI did not fail, or a step that resolves to another commit is an error: verify could not decide, exit status 1.
- **Alternatives:** Skip `edit_scope` in CI; trust a file list carried in the commit message.
- **Why:** Chosen by the maintainer. A file list in the commit would come from the agent. Without the scope, CI would pass fixes that `submit_fix` rejects, and the two verdicts must agree.
- **Cost if wrong:** `verify` needs a token that can read Actions logs (`actions: read`), and fails a legitimate fix when the root's runs or logs are gone (GitHub retention), deleted, or the API is down. Since D90, it needs the provider for every push that holds a fix commit, whatever the edit scope.

## D82. "Base branch" is the remote's default branch

- **Date:** 2026-11-30 (M4; assumption A1)
- **Decision:** `verify` reads the policy from the commit the remote's default branch points at, found with `git ls-remote --symref <remote> HEAD` and fetched without writing a ref (as in M3, D45). `--base <commit>` replaces it for CI systems where that lookup is wrong; the pre-push hook never takes the base from the pushed ref's old remote tip, which the pusher wrote.
- **Alternatives:** The pull request's base branch from the event payload; the old remote tip of the pushed ref.
- **Why:** The default branch is the one branch protection guards and humans review. The event payload and the old tip are both things a pusher can influence.
- **Cost if wrong:** One network round trip per run, and a pull request stacked on another branch is judged by the default branch's rules (D93).

## D83. The range of a push

- **Date:** 2026-11-30 (M4; assumption A2, amended by D94)
- **Decision:** The commits judged are all commits reachable from the head and not from the base (`git rev-list base..head`, every parent followed, at most 5000; more is an error). The merge base is computed only to refuse histories with no common ancestor. A range with no fix commit passes without needing a `regreen.yml` on the base.
- **Alternatives:** First parents only; `merge-base..head` (the plan's wording, see D94).
- **Why:** Following every parent means a fix commit cannot hide on the second side of a merge. Passing an empty-of-fixes range without a config lets a project add the CI job before its first `regreen.yml` is merged (this repository's own job relies on it).
- **Cost if wrong:** Every push re-judges all fix commits not yet on the base, which needs their roots' CI data to still exist; a very long-lived branch can hit the 5000-commit cap.

## D84. A fix commit is judged against the previous attempt, with attempts counted from the commits

- **Date:** 2026-11-30 (M4; assumption A3)
- **Decision:** For each fix commit, `verify` walks its chain (`vcs.Chain`). It is judged against the nearest `Regreen-Attempt` commit below it, or the chain root when there is none, which is the "failing commit" `submit_fix` diffs against. Its attempts used are the number of attempt commits below it; trailer values are never read as numbers. A non-attempt fix commit (an autofix commit) is judged without `empty_diff` (D91).
- **Alternatives:** Judge every fix commit against the chain root.
- **Why:** That is what `submit_fix` does: after a failed attempt, the next fix is a diff from the attempt CI ran on. Judging from the root would count the first attempt's lines again in the second.
- **Cost if wrong:** Several attempts stacked in one push would each get a full size budget; D90 closes that by requiring a failed CI status on the commit each fix is judged against.

## D85. Fix commits must be a line of one-parent commits down to a root in history

- **Date:** 2026-11-30 (M4; assumption A4)
- **Decision:** A fix commit, and every commit of its chain, must have exactly one parent; otherwise it fails with `unexpected_commits` (the same rule name `submit_fix` uses). The chain must reach a root inside available history. In a shallow clone, any parentless commit in the range, or a chain that ends at the shallow boundary, is an error asking for full history (`fetch-depth: 0`).
- **Alternatives:** Judge merges by their first parent; deepen a shallow clone automatically.
- **Why:** `submit_fix` only ever pushes a line of one-parent commits; a merge diffed along its first parent would hide what the other side brings. A cut chain would undercount attempts. Fetching more would change the checkout behind the caller's back.
- **Cost if wrong:** A shallow clone fails every run with fix commits until the job fetches full history; a real root commit in a shallow clone's range cannot be told from a boundary and also fails.

## D86. `verify` exit codes and first lines

- **Date:** 2026-11-30 (M4; assumption A5)
- **Decision:** Exit status 0 when the push passes, 1 when it breaks the policy or `verify` could not decide (both block a push and fail a check), 2 for a usage error. A verdict prints `regreen verify: PASS: …` or `regreen verify: FAIL: …` and the reasons on stdout; "could not decide" prints `regreen verify: could not verify: …` on stderr. In GitHub Actions each reason is also an `::error` annotation, with every value escaped.
- **Alternatives:** A separate exit code for "could not decide".
- **Why:** A hook or a required check only sees zero or non-zero, and an undecided run must never pass. The text tells a human which case it was.
- **Cost if wrong:** Scripts that want to retry only infrastructure errors must read stderr.

## D87. Where `verify` finds the head and the repository

- **Date:** 2026-11-30 (M4; assumption A6; amended in the final wave: `GITHUB_REPOSITORY` is read only under `GITHUB_ACTIONS=true`, and the repository is worked out only when a fix commit is judged, D101)
- **Decision:** Without `--head`, `verify` reads `pull_request.head.sha` from the GitHub event file when `GITHUB_ACTIONS=true` (only that field is decoded, from at most 4 MiB), else `GITHUB_SHA` under the same condition (D96), else `HEAD`. Every value must be a full lower-case hex commit that exists. The CI repository is `--repo`, else `GITHUB_REPOSITORY` (on github.com), else the configured remote's URL; in `--pre-push` mode the URL argument git passes is never used or printed.
- **Alternatives:** Always `HEAD`; `GITHUB_SHA` always.
- **Why:** On a `pull_request` event `GITHUB_SHA` is a merge commit GitHub made, not a commit the pusher made, and it is not where fix commits sit. The event file holds text the pusher controls (title, body), so it is read narrowly.
- **Cost if wrong:** Other CI systems must pass `--head` and `--repo`.

## D88. Where `init` installs the pre-push hook

- **Date:** 2026-11-30 (M4; assumption A7)
- **Decision:** `init` writes `pre-push` into the repository's own hooks directory only when `core.hooksPath` is unset, the hooks directory is the git directory's `hooks` and not a symlink, and no hook is there or the one there is byte-equal to a script `init` wrote (D92). Otherwise it prints the line to add: `regreen verify --pre-push "$1" "$2" || exit 1`. The hook runs `regreen` from `PATH`, hands git's stdin straight to it with `exec`, and blocks the push when `regreen` is missing. `init` never edits `.git/config`.
- **Alternatives:** Set `core.hooksPath`; chain to an existing hook automatically.
- **Why:** Hook managers (husky, lefthook, pre-commit) own `core.hooksPath` and their own scripts; writing into them would be overwritten or would break them. A hook that silently passed without `regreen` would look like protection and be none.
- **Cost if wrong:** Projects with a hook manager must add the line themselves. A developer without `regreen` on `PATH` cannot push until they install it or delete the hook.

## D89. What `init` writes

- **Date:** 2026-11-30 (M4; assumptions A8 and A9)
- **Decision:** `init` writes a `regreen.yml` template (one placeholder check `lint: make lint`, the default policy written out, the agent configuration files `.claude/settings.json`, `.codex/rules/**` and `.mcp.json` in `protected_files`) only when neither `regreen.yml` nor `regreen.yaml` exists. For `--agent claude-code` it merges the ask rule into `.claude/settings.json`, keeping the order of keys and carrying every other value over unparsed (the file is re-indented; JSON has no comments to keep); for `--agent codex` it writes `.codex/rules/regreen.rules`; for `other` or no agent it prints the rule in words. It never writes `.claude/settings.local.json`, never registers the MCP server (it prints how), and refuses any path with a symlink in it. Without `--agent`, the per-user config's `agent` key is used. Presets are M5.
- **Alternatives:** Register the MCP server too; write a full preset.
- **Why:** These are the files the vendors document for a project-level rule (agent-config-facts). Registering a server is a per-developer choice with its own approval prompt in both clients.
- **Cost if wrong:** Codex loads project rules only for a trusted project and after a restart; the rules format is labelled experimental by its vendor.

## D90. The commit a fix is judged against must have failed CI (`not_a_failed_commit`)

- **Date:** 2026-11-30 (M4, ruling in review of Task 3)
- **Decision:** For every fix commit, `verify` asks the CI provider for the status of the commit it is judged against (the previous attempt or the chain root). Anything but `failure` is a reason with the new rule `not_a_failed_commit`, and the commit is not judged further. This holds in every edit scope, so `verify` needs provider access whenever a push holds a fix commit. Each distinct commit is asked once per run.
- **Alternatives:** Ask only in `files_in_errors` scope, for the root (the plan).
- **Why:** `submit_fix` only works on a commit the provider reports as failed. Without the same evidence, attempts stacked in one push would each be judged against an attempt nobody ran CI on, and every size limit would apply once per attempt instead of once.
- **Cost if wrong:** A fix whose base's runs were deleted or expired cannot be verified. The status is read live, so re-running a flaky failed job until it is green, or run retention expiring, makes a later `verify` of the same branch fail a legitimate fix (fails closed). "Failure" proves only that CI ran and did not pass; a pusher can make any commit fail. A push of many attempts spends one API call per attempt and can hit the rate limit (fails closed).

## D91. `empty_diff` counts only for attempt commits in `verify`

- **Date:** 2026-11-30 (M4, ruling in review of Task 3)
- **Decision:** The plan's step 5 let the empty attempt commit `submit_fix` makes after an autofix pass `empty_diff`. That exception was wrong and is dropped: under D84 that attempt is diffed against the root, so its diff holds the autofix changes and is not empty. For parity with `submit_fix`, which judges the commits below its attempt without `empty_diff`, `verify` ignores `empty_diff` on fix commits without `Regreen-Attempt` and keeps it for attempt commits.
- **Alternatives:** Keep the plan's exception; apply `empty_diff` to every fix commit.
- **Why:** The same commits must get the same verdict locally and in CI, and the exception rested on a wrong reading of what the diff is.
- **Cost if wrong:** A hand-made empty non-attempt fix commit passes; it carries no content.

## D92. Codex and hook files are replaced only when they are exactly what `init` wrote

- **Date:** 2026-11-30 (M4, ruling in review of Task 5)
- **Decision:** `init` replaces an existing pre-push hook or Codex rules file only when its bytes equal one of the scripts `init` has ever written (a list of known versions in the code); any other file is skipped with a note. The marker comment alone is not enough.
- **Alternatives:** The plan's rule: replace any file that contains the marker line.
- **Why:** A developer who extended regreen's hook, or quoted the marker, would have lost their additions.
- **Cost if wrong:** Every future change to the hook or rules text must keep the old versions in the list, or old installations are no longer upgraded. A rules file whose line endings git converted to CRLF counts as foreign.

## D93. A stacked pull request is judged by the default branch's rules

- **Date:** 2026-11-30 (M4, pre-flight ruling)
- **Decision:** For a pull request whose base is another feature branch, `verify` still reads the policy from the remote's default branch, not from the pull request's base branch.
- **Alternatives:** Read the policy from the pull request's base branch.
- **Why:** The spec says "base branch", but a stacked base may itself be unreviewed, and could relax the rules for the pull requests above it.
- **Cost if wrong:** A stacked pull request is judged by `main`'s rules, not its parent branch's, so a rule change still under review on the parent does not apply yet.

## D94. The range is "reachable from head, not from base"

- **Date:** 2026-11-30 (M4, ruling in review of Task 3; amends A2 and D83)
- **Decision:** `verify` judges `base..head` (reachable from head, not from base) rather than `merge-base..head`.
- **Alternatives:** `merge-base(base, head)..head`, as A2 said.
- **Why:** In a criss-cross history the two differ, and `merge-base..head` can include fix commits that are already on the base, which would be judged again with data that may be gone.
- **Cost if wrong:** None known.

## D95. The agent configuration files are protected through the template, not the hardcoded list

- **Date:** 2026-11-30 (M4, pre-flight ruling; assumption A8; the patterns were widened by D104)
- **Decision:** `.claude/settings.json`, `.codex/rules/**` and `.mcp.json` are added to `protected_files` in the `regreen.yml` template that `init` writes, not to the hardcoded always-protected list in `internal/policy`.
- **Alternatives:** Extend the hardcoded list.
- **Why:** The hardcoded list is a decided M1 interface (D16) of paths that are about regreen and CI themselves; agent file names belong to vendors and change.
- **Cost if wrong:** A project can delete those entries from its `regreen.yml` (through a reviewed change to the default branch), and then a fix may edit the agent's permission files.

## D96. `verify`'s failure line, and `GITHUB_SHA` only inside GitHub Actions

- **Date:** 2026-11-30 (M4, ruling in review of Task 4)
- **Decision:** The first line of a failing verdict stays `regreen verify: FAIL: <message>`, as `verify.Text` writes it (the plan said `FAILED`). `GITHUB_SHA` and the event file are read only when `GITHUB_ACTIONS=true`; anywhere else the default head is `HEAD`.
- **Alternatives:** Change `verify.Text`; read `GITHUB_SHA` whenever it is set.
- **Why:** `verify.Text` is the one report format, and CI and the hook decide by the exit status, not the text. A stray `GITHUB_SHA` in a developer's shell should not change what is checked.
- **Cost if wrong:** None known. (The `--head` help text now says `GITHUB_SHA` is used only in GitHub Actions; fixed in the final wave.)

## D97. `remote.<name>.uploadpack` and `receivepack` stay in force like `core.sshCommand`

- **Date:** 2026-11-30 (M4, ruling in review of Task 1; extends D61)
- **Decision:** `git ls-remote`, fetch and push honour `remote.<name>.uploadpack` and `remote.<name>.receivepack` from `.git/config`, like the other transport settings D61 lists.
- **Alternatives:** Pin them on the command line.
- **Why:** In CI, `.git/config` is written by the checkout step, not by pushed commits. Locally the agent can already write `core.sshCommand`, which runs any program; pinning part of the transport configuration would make no boundary.
- **Cost if wrong:** A hostile local configuration runs a program when regreen talks to the remote, the limit D61 already documents.

## D98. regreen uses regreen on itself, with the pull request's own build

- **Date:** 2026-11-30 (M4; assumption A10)
- **Decision:** The repository has a `regreen.yml` (checks `vet: go vet ./...` and `lint: make lint`, the default policy, the agent configuration files protected) and a `regreen verify` job in `.github/workflows/ci.yml` that runs on `pull_request` only, with `contents: read` and `actions: read`, a full-history checkout using the same pinned action SHAs as the other jobs, and `go run ./cmd/regreen verify` with `GH_TOKEN` set to the job token.
- **Alternatives:** Install a pinned release of regreen (none exists yet); wait for M5.
- **Why:** The spec asks the project to use itself once it is usable, and the job catches regressions in `verify` on real pull requests.
- **Cost if wrong:** This is weaker than a pinned release: a pull request can change `verify` itself and the job runs the changed code. It is a self-test, not a protection of this repository; review is.

## D99. `fix` asks the remote for branch tips, and git writes are not cancelled

- **Date:** 2026-11-30 (M4; assumption A11, see D78)
- **Decision:** Branch discovery and the tip check use `git ls-remote --heads` (D78). The git steps of `fix` that write (`StageAll`, `WriteTree`, `Commit`, `Push`, `SetAside`, `RestoreClean`, worktree add, remove, prune and checkout, `MakeFullCheckout`) run under `context.WithoutCancel` of the call's context with their own timeout: 2 minutes, 5 for a push. Check commands and read-only git are still cancelled.
- **Alternatives:** Cancel everything on shutdown (M3, D77).
- **Why:** A killed git can leave `.git/index.lock` or a ref lock behind, which blocks the developer's own git until removed by hand.
- **Cost if wrong:** `Service.Close` waits at most 15 seconds, so if a push is still running regreen exits and git finishes on its own; the next `submit_fix` handles the attempt (the unpushed-attempt or already-pushed path). Ctrl-C in a terminal sends SIGINT to the whole foreground process group, git included, so this covers SIGTERM and a client disconnect, not a terminal Ctrl-C. `EnsureCommit` (a fetch) stays cancellable; in a shallow repository a cancelled fetch could leave `.git/shallow.lock`.

## D100. The pre-push hook scenarios run a stand-in `regreen`

- **Date:** 2026-11-30 (M4, end-to-end tests; amended by D102: the stand-in now calls `verify.PrePush`, so only flag handling, the CI provider and the CI repository name are stand-ins)
- **Decision:** The end-to-end scenarios that need git to run the installed pre-push hook put a copy of the test binary on `PATH` under the name `regreen`. Started under that name, it follows `cmd/regreen`'s `--pre-push` path (parse the refs on stdin, require a configured remote, `verify.Run` per ref that is not a delete, `verify.Text`, exit 1 on any failure) with the scenario's fake CI read from a file in the git directory. Git, the hook script `setup.Run` installs, `verify.ParsePrePush`, `verify.Run` and the policy are real. The scenarios are skipped on Windows. Every other M4 scenario calls `verify.Run` directly in a fresh clone of the remote.
- **Alternatives:** Build the real binary with `go build` (it only talks to GitHub, and tests never touch the network); add a test-only flag or environment variable to the real binary.
- **Why:** The real binary has no way to point it at a fake CI, and adding one would put a provider override in a security tool. The test binary already acts as helper commands (M3), so this adds no build step.
- **Cost if wrong:** The CLI wrapper in the hook scenarios is a copy, so a bug in `cmd/regreen`'s `--pre-push` handling is caught only by `cmd/regreen`'s own tests. The hook scenarios have not run on Windows.

## D101. The hook without a protected base passes only a history with no fix commit

- **Date:** 2026-11-30 (M4, final fix wave)
- **Decision:** In `--pre-push` mode, when there is no base branch to read the policy from, because the hook's remote argument is not a configured remote (git passes the URL for `git push <url>`) or the remote has no usable default branch (empty, `HEAD` on a missing branch, `HEAD` not a branch: `vcs.ErrNoDefaultBranch`), a pushed ref passes only if no commit reachable from it carries a `Regreen-Fix` trailer (`vcs.HistoryHasFix`, every parent followed, at most 100,000 commits). With one, the push is refused and the message says to push fix commits to a configured remote that has a default branch. Over the bound, or in a shallow clone, it fails closed. A remote that cannot be reached is still an error. Deletes and empty pushes pass without contacting anything, and the CI repository and provider are asked for only when a fix commit is judged.
- **Alternatives:** Keep failing closed whenever the base cannot be found (the M4 behaviour); judge against the ref's old remote tip; pass every push without a base.
- **Why:** A hook that blocks ordinary pushes to a new repository or a URL teaches developers `--no-verify`, which then also skips it for fix commits. The old remote tip is written by the pusher (D82). Passing fix commits without a base would let them through unjudged.
- **Cost if wrong:** A push of fix commits to a brand-new empty remote is refused until that remote has a default branch, and because the whole history counts, a project that has merged regreen fixes cannot push its history to a new repository or a URL through the hook at all (a person must use `--no-verify`; the refusal says so, and tells an agent to stop and ask). A narrower rule is planned: with no base, ask a configured remote that has a default branch for its tip and check only the commits not already on it. The hook is a local safeguard either way; CI is the check that counts.

## D102. The pre-push flow lives in `verify.PrePush`

- **Date:** 2026-11-30 (M4, final fix wave)
- **Decision:** `verify.PrePush(ctx, opts, remoteArg, stdin, stdout)` is the whole hook flow: parse the refs, skip deletes, decide the base per D101, run `verify.Run` per ref, print each report after a line naming the ref (quoted), and return ok only when every ref passed; an error on one ref does not stop the others, and is returned joined with the others, each naming its ref. `cmd/regreen` and the end-to-end stand-in both call it; the stand-in keeps only the fake CI provider and the CI repository name.
- **Alternatives:** Keep the loop in `cmd/regreen` and a copy in the stand-in (the M4 state).
- **Why:** The copy had already drifted from the command exactly where the hook's bugs were, so the end-to-end hook scenarios were not testing the code users run.
- **Cost if wrong:** None known.

## D103. A pull request can rewrite the `verify` job; CODEOWNERS review of `.github/` is load-bearing

- **Date:** 2026-11-30 (M4, final fix wave)
- **Decision:** The documents state that on `pull_request` GitHub runs the workflow file as the pull request has it, so a pull request can keep a job named `regreen verify` and change what it runs, and branch protection then sees a green check; and that a plain commit doing so carries no `Regreen-Fix` trailer and is not judged (D79). CODEOWNERS on `/.github/` with required code-owner review (and stale approvals dismissed) is what stops it, and is described as required. `.github/**` is protected for fix commits; for every other commit the protection is CODEOWNERS and review. Two stronger options are described and marked untested: a ruleset that requires a workflow from a ref the pull request does not edit, and `pull_request_target` with a pinned regreen that never builds or runs pull-request code. This repository keeps the `pull_request` form.
- **Alternatives:** Implement and recommend one of the stronger options now.
- **Why:** Neither option has been tried; the ruleset form depends on the plan, and `pull_request_target` is dangerous if the job ever runs pull-request code. This repository's job is a self-test that runs the pull request's own build (D98), and its single maintainer reviews every pull request, workflow changes included.
- **Cost if wrong:** Projects that skip CODEOWNERS get a check a pull request can neuter.

## D104. The template and this repository protect `.claude/**` and `.codex/**` whole

- **Date:** 2026-11-30 (M4, final fix wave; widens D95)
- **Decision:** The `regreen.yml` template `init` writes, and this repository's own `regreen.yml`, list `.claude/**`, `.codex/**` and `.mcp.json` in `protected_files`, instead of only `.claude/settings.json` and `.codex/rules/**`. Separately, an agent name in the user config that `init` does not know is treated as `other`, with a warning on stderr (`config.UnknownAgentError`), instead of the whole user config being ignored.
- **Alternatives:** Keep protecting only the permission files.
- **Why:** Hooks, commands, skills and other files under those directories can run commands or steer the agent, so a fix that edits them changes what the agent does next.
- **Cost if wrong:** A fix can never touch any file under those directories, even a harmless one; a project that wants that must narrow the patterns in a reviewed change to its `regreen.yml`.

## D105. The derivation of a fix commit's base and attempt count is duplicated, and deferred

- **Date:** 2026-11-30 (M4, final fix wave)
- **Decision:** The code that works out which commit a fix is judged against and how many attempts lie below it exists twice, in `internal/fix` (for `submit_fix`) and in `internal/verify`. Both follow D84, and the end-to-end tests compare their verdicts. Moving it into `internal/judge` is recommended for a later milestone.
- **Alternatives:** Move it now.
- **Why:** Moving it would touch the reviewed core of `submit_fix` in the last fix wave of the milestone.
- **Cost if wrong:** The two could drift in a later change; the agreement tests catch drift only in the cases they cover.
