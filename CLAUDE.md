# Project Instructions for AI Agents

This file provides instructions and context for AI coding agents working on this project.

<!-- BEGIN BEADS INTEGRATION v:1 profile:minimal hash:1105d646 -->
## Beads Issue Tracker

This project uses **bd (beads)** for issue tracking. Run `bd prime` to see full workflow context and commands.

### Quick Reference

```bash
bd ready              # Find available work
bd show <id>          # View issue details
bd update <id> --claim  # Claim work
bd close <id>         # Complete work
```

### Rules

- Use `bd` for ALL task tracking — do NOT use TodoWrite, TaskCreate, or markdown TODO lists
- Run `bd prime` for detailed command reference and session close protocol
- Use `bd remember` for persistent knowledge — do NOT use MEMORY.md files

**Architecture in one line:** issues live in a local Dolt DB; sync uses `refs/dolt/data` on your git remote; `.beads/issues.jsonl` is a passive export. See https://github.com/gastownhall/beads/blob/main/docs/core-concepts/sync-concepts.md for details and anti-patterns.

## Agent Context Profiles

The managed Beads block is task-tracking guidance, not permission to override repository, user, or orchestrator instructions.

- **Conservative (default)**: Use `bd` for task tracking. Do not run git commits, git pushes, or Dolt remote sync unless explicitly asked. At handoff, report changed files, validation, and suggested next commands.
- **Minimal**: Keep tool instruction files as pointers to `bd prime`; use the same conservative git policy unless active instructions say otherwise.
- **Team-maintainer**: Only when the repository explicitly opts in, agents may close beads, run quality gates, commit, and push as part of session close. A current "do not commit" or "do not push" instruction still wins.

## Session Completion

This protocol applies when ending a Beads implementation workflow. It is subordinate to explicit user, repository, and orchestrator instructions.

1. **File issues for remaining work** - Create beads for anything that needs follow-up
2. **Run quality gates** (if code changed) - Tests, linters, builds
3. **Update issue status** - Close finished work, update in-progress items
4. **Handle git/sync by active profile**:
   ```bash
   # Conservative/minimal/default: report status and proposed commands; wait for approval.
   git status

   # Team-maintainer opt-in only, unless current instructions forbid it:
   git pull --rebase
   git push
   git status
   ```
5. **Hand off** - Summarize changes, validation, issue status, and any blocked sync/commit/push step

**Critical rules:**
- Explicit user or orchestrator instructions override this Beads block.
- Do not commit or push without clear authority from the active profile or the current user request.
- If a required sync or push is blocked, stop and report the exact command and error.
<!-- END BEADS INTEGRATION -->


## Build & Test

Go 1.26+, no cgo (except `make race`, which needs it for the race detector). Lint needs `golangci-lint` v2.

```bash
make build   # bin/wayfindr, version and commit injected via -ldflags
make test    # go test ./...
make race    # go test -race ./...
make lint    # golangci-lint run (config: .golangci.yml)
make check   # lint + test + race + build; run before handing off
make test-postgres  # store tests on a throwaway pgvector container (needs Docker)
make conformance    # MCP conformance suite against /mcp at each protocol version (needs Node.js)
```

Run one package's tests with `go test ./internal/<pkg>`. Postgres store tests skip unless `WAYFINDR_TEST_PG_DSN` is a `postgres://` URL whose role can create databases; `make test-postgres` sets it, and `make check` does not need Docker.

`make conformance` is not part of `check`: it runs `scripts/conformance.sh`, which starts a throwaway daemon (temp config and data, env master key and token, one fake stdio connector) and runs `@modelcontextprotocol/conformance` against `/mcp` for 2025-06-18, 2025-11-25, and 2026-07-28. It fails on any result not in `scripts/conformance-baseline/<version>.yml`; results go to `bin/conformance/`. See `docs/compat.md`.

## Architecture Overview

Wayfindr is an MCP gateway: a single daemon that holds credentials for many upstream MCP servers and exposes them to clients through two meta-tools (`search_tools`, `call_tool`). It ships as one static Go binary. `cmd/wayfindr` only calls `internal/cli.Execute()`; everything lives under `internal/`, so there is no public Go API.

Dependencies point one way: `cli → daemon → {httpd, gateway, upstream, catalog, auth} → {store, secrets, embed, config}`. No package imports one above it; events travel upward through callbacks that `daemon` wires up. `internal/cli` parses flags and delegates, with no domain logic. Subcommands get the logger (zerolog, JSON on stderr, level from `--log-level`) with `zerolog.Ctx(cmd.Context())`.

The package map and the rest of the build plan are in `docs/design.md`; decisions are in `docs/adr/`; domain terms are in `GLOSSARY.md`.

## Conventions & Patterns

Read `CODING_STANDARDS.md` before writing Go code: errors, context, no package-level mutable state, logging and redaction, tests (stdlib `testing` + go-cmp, at seams only), and the commit format `<type>(<pkg>): <summary> (wayfindr-xxx)`.

## Agent skills

### Issue tracker

Issues are tracked in beads (`bd`), a local Dolt DB, not GitHub Issues. See `docs/agents/issue-tracker.md`.

### Triage labels

Default five-role vocabulary as bd labels (`needs-triage`, `needs-info`, `ready-for-agent`, `ready-for-human`, `wontfix`). See `docs/agents/triage-labels.md`.

### Domain docs

Single-context: `GLOSSARY.md` + `docs/adr/` at the repo root. See `docs/agents/domain.md`.
