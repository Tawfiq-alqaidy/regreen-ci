# Enforcement: making the rules binding

regreen's MCP tools judge a fix before they push it, but they run on the developer's machine, next to an agent that can run `git push` itself. This guide sets up the layers that make the rules hold anyway, says what each one stops, and says plainly what none of them stops.

**The limit, plainly:** these controls guarantee that a fix follows the rules in `regreen.yml`, not that it is logically correct. A human reviews before merge; regreen never merges.

## The layers

From the one closest to the agent to the one furthest away. The CI check, branch protection and CODEOWNERS run on GitHub, not on the developer's machine, so nothing the agent does locally skips them. They are not out of reach of a pull request, though: the workflow that runs the check is a file in the repository, and on `pull_request` GitHub runs the pull request's own copy of it. What stops a pull request from rewriting the check is a code owner's review of `.github/`. That review is load-bearing, not optional (see [What binds the check](#what-binds-the-check)).

| Layer | Set up by | What it stops | What it does not stop |
|---|---|---|---|
| Agent permission rules | `regreen init --agent …` | An agent typing `git push` without the developer approving it | Anything the rule's text match misses (below); a developer who approves without reading |
| Pre-push hook | `regreen init` | A regreen fix commit that breaks the policy, before it leaves the machine | `git push --no-verify`, a deleted hook, a changed `core.hooksPath`, commits without the `Regreen-Fix` trailer |
| `regreen verify` in CI | a CI job you add | A pull request with a regreen fix commit that breaks the base branch's policy, however it was pushed | Commits without the `Regreen-Fix` trailer (including a plain commit that edits the workflow); a pull request that edits the workflow so the job named `regreen verify` runs something else (`run: "true"`, a `--base` of its choosing, another binary); whether a fix is correct |
| Branch protection | a repository setting | Merging while `regreen verify` fails or never ran (for example after a pull request removed or renamed the job) | A pull request that keeps the job's name and changes what it runs: the check reports green. Anything when it is off, or when someone may bypass it |
| CODEOWNERS | a file plus a repository setting | Changing `regreen.yml`, **the workflows** or the agent settings without a named owner's review. This is what stops an edited `verify` job | What the owners approve |
| Human review | your team | Wrong or unwanted changes, including every commit `verify` does not judge | What reviewers miss |

### 1. Agent permission rules

`regreen init --agent claude-code` adds `Bash(git push *)` to `permissions.ask` in `.claude/settings.json`; `--agent codex` writes `.codex/rules/regreen.rules` with a `prefix_rule` for `["git", "push"]` and `decision = "prompt"`. The agent then has to ask before a direct push. regreen asks rather than denies (decision D80): you push with the same agent, and a deny rule would be removed the first day. `git commit` is not restricted. With any other agent, or without `--agent`, `init` prints the rule in words for you to configure.

Both vendors say these rules are not a security boundary. They match the command text the agent writes:

- **Claude Code** ([permissions docs](https://code.claude.com/docs/en/permissions)): the rule matches `git push …`, including inside compound commands (`&&`, `;`, pipes, subshells) and wrappers such as `timeout`. It does not match `git -C . push …`, `git -c key=value push …` or `sh -c 'git push'`. Anthropic's documentation says such a rule "isn't a security boundary around the program". The rules in `.claude/settings.json` apply as soon as the file is in the repository.
- **Codex** ([rules docs](https://developers.openai.com/codex/rules); labelled experimental by OpenAI): the pattern is an exact argument prefix, so `git -C dir push` and `git -c x=y push` do not match. `bash -lc "git push"` is split and does match, but a script with redirections, substitutions, variable assignments or wildcards is one opaque command and does not. Codex loads project rules only when the project's `.codex/` layer is trusted, and only after a restart.

`init`'s `regreen.yml` template also lists `.claude/**`, `.codex/**` and `.mcp.json` in `protected_files`, so a regreen fix may not edit anything under the agents' directories (D95, D104): settings, hooks and commands there can run or steer the agent. Nothing stops an agent from editing them directly on the machine. These `protected_files` entries match case-sensitively, unlike the always-protected list: on a case-insensitive filesystem a fix commit that adds `.Claude/hooks/x` is not caught by `.claude/**`, yet its file lands in the same directory when checked out.

### 2. The pre-push hook

`regreen init` writes `.git/hooks/pre-push`, which runs `regreen verify --pre-push "$1" "$2"`. git passes the refs being pushed on the hook's stdin; for each ref that is not a delete, `verify` judges the regreen fix commits that are on the pushed commit and not on the remote's default branch, against the `regreen.yml` of that default branch, and prints one report per ref, after a line that names the ref. One failing ref blocks the whole push. The hook blocks the push too when `regreen` is not on `PATH`, or when `verify` cannot decide (the remote cannot be reached, no token, CI data missing): it fails closed.

Some pushes have no default branch to read the policy from (D101):

- **A push to a URL or a path** (`git push git@host:owner/repo.git main`, `git push ../backup.git main`): git then gives the hook the URL, not a remote's name, and the hook does not contact it.
- **A remote with no default branch**: the first push to a new, empty repository, or a remote whose `HEAD` names a branch it does not have.

For these the hook checks the whole pushed history instead (every commit reachable from the pushed commit, up to 100,000). With no `Regreen-Fix` commit in it, the push passes, and the report says what was checked: `no regreen fix commits in this push (the remote has no default branch; checked the pushed history)`. With one, the push is refused (exit 1): there is no protected base to judge it against. The refusal says that if those fix commits are already merged on the project's main remote they were judged there, and the developer may push once with `git push --no-verify`; an agent must not use `--no-verify` and must stop and ask the developer. Fix commits that are not merged yet belong on a configured remote that has a default branch. A remote that cannot be reached is an error, never a pass. A push that only deletes refs, or pushes nothing, passes without contacting the remote or GitHub.

regreen's own pushes from `submit_fix` run this hook too (decision D52), and pass it, since `submit_fix` already applied the same judgement. The end-to-end tests check both; in those tests the command-line wrapper around the hook's flow is a stand-in that supplies a fake CI, while git, the hook script and `verify.PrePush` (the flow `regreen verify --pre-push` runs) are real (D100, D102).

The hook needs what `verify` needs: network access to the remote, and, when the push holds a fix commit, a GitHub token (`GH_TOKEN`, `GITHUB_TOKEN` or `gh auth token`) that can read Actions runs and logs. A push with no fix commit needs no token, and the CI repository is worked out from the remote's URL only when a fix commit has to be judged, so a remote whose URL is a path or `file://` does not stop an ordinary push.

`init` installs the hook only into the repository's own hooks directory, only when `core.hooksPath` is not set, and never over a hook it did not write (D88, D92). If you use a hook manager (husky, lefthook, pre-commit) or have your own `pre-push`, add this line to it, before anything else in the hook reads standard input:

```sh
regreen verify --pre-push "$1" "$2" || exit 1
```

The hook is a local safeguard. Anyone on the machine, agent included, can skip it with `git push --no-verify`, delete it, or point `core.hooksPath` elsewhere.

### 3. `regreen verify` in CI

It runs on GitHub's runner, not on the developer's machine, so the agent cannot skip it with a local trick. It runs on a checkout the CI runner made, reads `regreen.yml` from the remote's default branch as a git object, and judges every commit of the pull request that carries a `Regreen-Fix` trailer with the same code `submit_fix` uses (`internal/judge`):

- each fix commit must be part of a line of one-parent regreen commits down to the commit it fixes (`unexpected_commits`);
- the commit it is judged against (the previous attempt, else the commit the developer pushed) must have failed CI, according to GitHub (`not_a_failed_commit`);
- the full policy applies to the cumulative diff: protected files, edit scope (the files named in the original failure's logs, fetched from GitHub), binary and special files, forbidden patterns, line limits and the attempt count (counted from the commits, never from trailer values).

A pull request with no regreen fix commit passes at once, without reading `regreen.yml` or calling GitHub, so you can add the job before your first `regreen.yml` is merged.

Exit status 0 is a pass; 1 is a failure or "could not verify" (both fail the check); 2 is a usage error. In GitHub Actions each reason is also shown as an error annotation on the file and line.

#### A job for your project

There is no regreen release yet, so install it from a commit you have reviewed, pinned by its full hash (a branch name or `@latest` would run whatever is pushed there next). The action versions below are the commit hashes this repository pins.

```yaml
# .github/workflows/regreen.yml
name: regreen

on:
  pull_request:

permissions:
  contents: read

jobs:
  verify:
    name: regreen verify          # the name you make a required check
    runs-on: ubuntu-latest
    timeout-minutes: 10
    permissions:
      contents: read
      actions: read               # read the CI runs and logs of the commits a fix is built on
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1
        with:
          fetch-depth: 0          # verify needs the full history; a shallow clone fails
          persist-credentials: false   # public repositories; see the note on private ones below
      - uses: actions/setup-go@d8cbb8045d7f43706b9177cceb36c1f91a6644d5 # v7.1.0
        with:
          go-version: stable
      # Replace <commit> with the full 40-character hash of a regreen-ci commit you trust.
      - run: go install github.com/Tawfiq-alqaidy/regreen-ci/cmd/regreen@<commit>
      - run: regreen verify
        env:
          GH_TOKEN: ${{ github.token }}
```

Notes:

- `persist-credentials: false` keeps the job token out of the checkout's git configuration. `verify` runs `git ls-remote origin` to find the default branch; for a public repository that needs no credentials (checked for this repository, anonymously, from outside Actions). In a **private repository** it does, so remove that line there. The trade-off is acceptable in this job because it runs a pinned regreen and builds or runs no code from the pull request; it is not acceptable in a job that does. regreen has not been run against a private repository.
- The job above uses `pull_request`, so GitHub runs the workflow file as the pull request has it. That is why CODEOWNERS on `/.github/` is required (see [What binds the check](#what-binds-the-check)). For `pull_request_target`, see the same section; regreen has not tested it. `merge_group` (merge queues) has not been run either: `verify` reads no pull request from that event and checks `GITHUB_SHA`, the merge group's commit (a unit test covers the event's shape, not a real merge queue).
- `verify` takes the pull request's head commit from the event, not `GITHUB_SHA` (which is a merge commit GitHub made). `GITHUB_SHA`, the event file and `GITHUB_REPOSITORY` are read only when `GITHUB_ACTIONS` is `true`. On other CI systems, pass `--head <commit>` and `--repo github.com/<owner>/<name>`; `--base <commit>` names the commit to read the policy from when the default branch lookup does not fit.
- The job must not be skippable by a path filter: a required check that never reports blocks merging, which is what you want when someone removes it, and not what you want on every documentation change.

This repository runs the same job on itself (`.github/workflows/ci.yml`, job `regreen verify`), but with `go run ./cmd/regreen verify`: the pull request's own build of regreen, with `persist-credentials: false` since that job builds pull-request code. That is weaker than a pinned release, because a pull request can change `verify` itself and the job then runs the changed code (D98). It shows that `verify` works on real pull requests; it does not protect this repository the way a pinned version protects yours.

#### What binds the check

A required check is a name. Branch protection makes sure a check called `regreen verify` reported success; it does not know what that job ran. On `pull_request`, GitHub runs the workflow as the pull request has it, so a pull request can keep a job named `regreen verify` and change its steps to `run: "true"`, to a `--base` of its choosing, or to another binary, and the required check turns green. A plain commit that does this carries no `Regreen-Fix` trailer, so `verify` does not judge it at all (D79). `.github/**` is always protected for regreen fix commits; for every other commit the protection is CODEOWNERS and review.

So, with the `pull_request` form above:

- **CODEOWNERS on `/.github/` with "Require review from Code Owners" is required**, together with "Dismiss stale pull request approvals when new commits are pushed" (so a workflow edit pushed after an approval needs a new one). A code owner who approves a pull request that edits the workflow is approving what the check runs.

Stronger options exist. regreen has not tested either of them, and each has costs:

- **A ruleset that requires a workflow.** GitHub's repository rules can require a workflow to pass before merging, with the workflow file taken from a branch, tag or commit you choose, in a repository the pull request does not edit. The pull request then cannot change what the check runs. GitHub announced this for organization rulesets on GitHub Enterprise Cloud; regreen has not verified this option's availability; check GitHub's current documentation for your plan.
- **`pull_request_target` with a pinned regreen.** This event runs the workflow from the base repository's default branch, not from the pull request, so the pull request cannot edit the job. It also runs with the base repository's permissions and secrets, and GitHub warns against building or running pull-request code from it. A `verify` job could use it only if it installs a pinned regreen, checks out the pull request's commits as data, and never builds, installs or runs anything from them (no `go run ./...`, no project scripts, no actions from the pull request). Getting that wrong hands the pull request the base repository's token.

This repository uses the weaker `pull_request` form for now, because its job is a self-test of `verify` (it runs the pull request's own build, D98) and its single maintainer reviews every pull request, workflow changes included (D103).

### 4. Branch protection

Without it, `verify` is advisory. In the repository's **Settings → Branches**, add a branch protection rule for your default branch (or a ruleset with the same rules) and turn on:

- **Require a pull request before merging**, with **Require approvals** (at least 1).
- **Dismiss stale pull request approvals when new commits are pushed**, so a fix regreen pushes after an approval needs a new one.
- **Require review from Code Owners** (see the next section). This is what stops a pull request from editing the `regreen verify` job; do not leave it off.
- **Require status checks to pass before merging**, and add **`regreen verify`** to the required checks. GitHub lists a check only after it has run once, so open a pull request first.
- **Do not allow bypassing the above settings**, so administrators are held to them too.

Leave **Allow force pushes** and **Allow deletions** off. These are the names GitHub uses at the time of writing (November 2026); see GitHub's documentation on protected branches and rulesets if they have changed.

With the check required, a pull request that removes or renames the `verify` job cannot merge: the required check never reports. A pull request that keeps the job and changes what it runs is not stopped by branch protection; with the `pull_request` form, only a code owner's review of `.github/` stops it ([What binds the check](#what-binds-the-check)). A regreen fix commit that touches the workflow is a `protected_file` violation, since `.github` is always protected; an ordinary commit is not judged.

### 5. CODEOWNERS

`.github/CODEOWNERS` names who must review changes to the files that decide what agents may do and what the CI check runs. With **Require review from Code Owners** on, a pull request that touches them cannot merge without that review. For the `/.github/` line this is load-bearing: it is the layer that stops a pull request from rewriting the `regreen verify` job.

```
# .github/CODEOWNERS
# The rules regreen applies, and the CI that applies them.
/regreen.yml            @your-org/maintainers
/regreen.yaml           @your-org/maintainers
/.github/               @your-org/maintainers
# What coding agents are allowed to run in this repository.
/.claude/               @your-org/maintainers
/.codex/                @your-org/maintainers
/.mcp.json              @your-org/maintainers
```

Replace `@your-org/maintainers` with a team or user that has write access. The last matching line wins, so keep these lines after any broader `*` rule.

### 6. Human review

Review is part of the design, not a fallback. It is the only layer that judges whether a fix is right, and the only layer that judges commits without a `Regreen-Fix` trailer at all.

## What `verify` does not judge

By maintainer decision, `verify` judges **only commits with a `Regreen-Fix` trailer** (D79). The policy describes what a mechanical fix may do: a few lines, only in the files the failure names, no suppressions, nothing protected. Applied to a developer's ordinary work, it would reject most real changes.

That means:

- An ordinary commit passes `verify` untouched, whoever made it. **An agent that makes a plain commit, without the trailer, and pushes it with `--no-verify` or `git -C . push` is caught only by review and CODEOWNERS.** This is why branch protection must require reviews, and why the files above need owners.
- An ordinary commit on top of regreen's fix commits starts a new chain with a fresh attempt count (D47). Each fix commit of the new chain still has to pass the full policy against a commit whose CI failed.

## Known limits

- **"Failed CI" is evidence a pusher can produce.** `verify` requires the commit a fix is built on to have failed CI (`not_a_failed_commit`, D90), the same evidence `submit_fix` relies on. Anyone who can push can make a commit fail CI on purpose. The rule stops stacked attempts from multiplying the size limits; it does not prove the failure was real.
- **Re-running a flaky failure fails later verifies closed.** `verify` reads CI status live. If a failed job is re-run and turns green, the commit a fix was built on no longer "failed", and every later `verify` of that branch fails the fix with `not_a_failed_commit` until the fix is redone. The same happens when GitHub's run retention deletes the runs or logs. The check fails; it never passes wrongly.
- **Every push re-judges every fix commit not yet on the default branch**, so the CI data of their bases must still exist, and a push with many attempts makes one GitHub API call per attempt (plus the log calls), which can hit the rate limit (it fails closed).
- **Stacked pull requests use the default branch's rules** (D93), not their parent branch's: a parent's rule change under review does not apply yet.
- **Shallow clones fail.** Use `fetch-depth: 0`. In a shallow clone any parentless commit in the range is an error.
- **The policy comes from the default branch, through the remote.** In CI the runner made the checkout. Locally, the hook asks the remote named by git, and `.git/config` (the remote's URL, `core.sshCommand`, transport settings) is writable by the agent (D61, D97); the hook is a safeguard, not a boundary.
- **The hook without a default branch checks the whole history.** For a push to a URL or path, or to a remote with no default branch, any `Regreen-Fix` commit reachable from the pushed commit refuses the push (D101), even one merged long ago. Three cases are blocked this way: mirroring a repository that has merged regreen fixes to a new remote, pushing it to a URL, and pushing to a remote whose `HEAD` names a branch it does not have. The developer can make that push once with `git push --no-verify` (the refusal says so, and tells an agent to stop and ask); this is the cost of the ruling, since the alternative was a hook that let fix commits through unjudged. A narrower rule is planned: when there is no base, ask a configured remote that has a default branch for its tip and check only the commits not already on it. The history walk runs once per pushed ref and refuses a history of more than 100,000 commits. In a shallow clone this check fails closed too.
- **Fork pull requests.** The CI runs of a contributor's commits may exist only in the fork, not in the base repository, so `verify` in the base repository can fail a legitimate fix with `not_a_failed_commit`. In the fork, the pre-push hook reads the policy from the fork's default branch, which the contributor controls; the base repository's CI check is what counts.
- **The edit scope comes from the root commit's CI log, and the pusher made the root.** With `files_in_errors`, the files a fix may edit are the ones named in the failure log of the commit the fix chain starts on. A crafted root commit can make its CI fail with a log that names any existing file; a fix may then edit that file. Protected files stay protected whatever the log says.
- **Windows.** The hook script is written for the `sh` that Git for Windows ships, but the tests that run it are skipped on Windows, so it is untested there.

## Checklist

1. `regreen init --agent claude-code` (or `codex`, or `other`) in your repository.
2. Replace the placeholder check in `regreen.yml`, commit it with the agent files, and merge it into the default branch.
3. Add the `regreen verify` job above, with regreen pinned to a commit hash.
4. Add `.github/CODEOWNERS`, with an owner for `/.github/`.
5. Open a pull request so the check runs once, then make it required in branch protection, with code-owner reviews (required: they are what stops an edited `verify` job), stale-approval dismissal and no bypassing.
6. Register the MCP server with your agent ([MCP.md](MCP.md)).
