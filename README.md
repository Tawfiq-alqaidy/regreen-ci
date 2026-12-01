# regreen-ci

regreen-ci hands mechanical CI failures (lint, formatting, type errors) to your own coding agent on your own machine, and validates the fix against strict rules before anything is pushed. The CLI binary is named `regreen`.

A failing CI is CI doing its job. regreen does not try to make the pipeline green at any cost. It removes the wasted human time on failures that need no human judgment, without weakening the checks.

## Status

Early development. Milestones M0 to M2 are done; M3 and M4 are built, pending review. M0 is the scaffold: the binary builds and prints help and its version. M1 loads `regreen.yml` and the user config and decides whether a diff follows the rules. M2 adds a GitHub Actions adapter (the CI result for a commit, and the log of a failed step) and a failure model (a trimmed, sanitized excerpt, the known files it names, and the configured check it maps to). M3 adds `regreen mcp`, an MCP server your coding agent calls when CI fails: it hands over the failure, runs the project's own fix command, and validates the agent's edits against the rules and every configured check before it commits and pushes. M4 adds the enforcement: `regreen verify`, which judges regreen's fix commits in CI and from a pre-push hook, and `regreen init`, which sets a repository up.

| Milestone | Delivers | State |
|---|---|---|
| M0 | Scaffold: module, CLI skeleton, lint, CI, docs | done |
| M1 | Config loading and the policy engine | done |
| M2 | GitHub Actions adapter and the failure model | done |
| M3 | MCP server (`regreen mcp`): the fix loop over git, worktrees and local state | built, pending review |
| M4 | Enforcement: `regreen verify`, `regreen init`, pre-push hook | built, pending review |
| M5 | Presets: JavaScript/TypeScript, Laravel, Flutter | planned |
| M6 | Watcher (`regreen watch`) | planned |

## Principles

- **Never trust the agent.** The only truth is the git diff and the result of re-running the check.
- **Deterministic first, agent second.** If the project's own autofix command resolves the failure, no agent is involved.
- **Language-agnostic core.** Projects declare check and fix commands in config. Languages are supported through presets, not Go code.
- **The final guarantee lives off the developer's machine:** a CI check plus branch protection, and a code owner's review of `.github/`, because a pull request can edit the workflow that runs the check.
- **A human approves what reaches the main branch.** regreen never merges.

These controls guarantee that a fix follows the rules, not that it is logically correct. Human review before merge is part of the design.

## Build from source

Requires the Go version in the `go` directive of `go.mod`.

```sh
make build          # writes bin/regreen
./bin/regreen --help
./bin/regreen version
make check          # vet, lint, tests
```

## Try it

Build `regreen`, put it on your `PATH`, merge a `regreen.yml` into your default branch ([CONFIG.md](docs/CONFIG.md)), and register the server with your coding agent:

```sh
claude mcp add regreen -- regreen mcp     # Claude Code
```

[docs/MCP.md](docs/MCP.md) covers Codex, client timeouts, the four tools with examples, and the limits. [The M3 summary](docs/milestones/M3.md) walks through a test on a throwaway repository.

## Enforcement

The MCP tools run next to an agent that can also run `git push` itself, so they are early catches. What makes the rules binding:

```sh
regreen init --agent claude-code     # or codex, or other
```

writes a `regreen.yml` template, a pre-push hook that runs `regreen verify`, and a rule that makes the agent ask before a direct push. Those are local and can be bypassed. The guarantee is `regreen verify` as a required CI check, with branch protection and CODEOWNERS; it judges every regreen fix commit of a pull request against the default branch's `regreen.yml`. Ordinary commits are left to human review. The CODEOWNERS review of `.github/` is not optional: on `pull_request` GitHub runs the workflow as the pull request has it, so a pull request could keep a job named `regreen verify` and change what it runs. [docs/ENFORCEMENT.md](docs/ENFORCEMENT.md) has the CI job, the exact branch-protection settings, a CODEOWNERS example, and what each layer does not stop. This repository runs `regreen verify` on its own pull requests.

## Documentation

- [Architecture](docs/ARCHITECTURE.md)
- [Configuration reference](docs/CONFIG.md)
- [Using regreen with a coding agent (MCP)](docs/MCP.md)
- [Enforcement: verify, the pre-push hook, branch protection](docs/ENFORCEMENT.md)
- [Decisions log](docs/DECISIONS.md)
- [Milestone M0 summary](docs/milestones/M0.md)
- [Milestone M1 summary](docs/milestones/M1.md)
- [Milestone M2 summary](docs/milestones/M2.md)
- [Milestone M3 summary](docs/milestones/M3.md)
- [Milestone M4 summary](docs/milestones/M4.md)

## License

[Apache-2.0](LICENSE)
