# Quiver

> Code name `quiver`. Server binary: `quiver-server`; CLI: `quiver`; env prefix `QUIVER_`; token prefix `qv_`.

A self-hosted console that keeps your AI coding agents set up the same way on every machine. It holds your
skills, global instructions, MCP server definitions and end-to-end encrypted secrets on your own server. A
small CLI on each machine applies them to every agent tool you use (OpenCode, Claude Code, Codex and other
tools that read `~/.agents`).

Lose a laptop: revoke it in the console, rotate what it held, and enroll the new one with one command.

## The problem it solves

- Skills end up in several directories (`~/.config/opencode/skills`, `~/.claude/skills`, `~/.agents/skills`),
  duplicated and slightly different on each machine.
- Global instructions (`AGENTS.md`, `CLAUDE.md`) drift between machines and between tools.
- MCP servers have to be set up again on every machine and in every tool, with their keys pasted in by hand.
- Secrets (API keys, PATs) sit in plain text inside agent config files.
- Nothing is backed up.

## Principles

1. **The server is the source of truth.** Machines hold a copy that can be recreated at any time. Losing a
   machine loses nothing.
2. **One action, every agent tool.** A skill, instruction or MCP server is added once and shows up in every
   agent tool on every enrolled machine.
3. **Secrets never sit in synced config.** Config files only *reference* secrets. The secrets live in each
   machine's Keychain and, end-to-end encrypted, on the server, which can't read them.
4. **The server only stores.** It never runs MCP servers, proxies tool calls or fetches sources. Machines do
   that themselves (ADR-015).
5. **Hands off what quiver doesn't own.** The CLI only changes files and keys it manages, records everything
   it writes, backs up before overwriting, and always has a dry run.
6. **Self-hosted, small.** One Go binary + Postgres, deployed with Dokploy. No Redis, no queue service.
7. **API is the product.** The web console, the CLI and any agent use the same API. Nothing is UI-only.

## Documentation

| Doc | Contents |
|---|---|
| [docs/01-vision-scope.md](docs/01-vision-scope.md) | Goals, users, scope, non-goals, phases |
| [docs/02-architecture.md](docs/02-architecture.md) | System design, components, tech stack, repo layout |
| [docs/03-data-model.md](docs/03-data-model.md) | Postgres schema |
| [docs/04-api.md](docs/04-api.md) | REST API conventions and resources |
| [docs/05-cli-and-sync.md](docs/05-cli-and-sync.md) | CLI commands, enrollment, manifests, how sync applies changes |
| [docs/06-agent-targets.md](docs/06-agent-targets.md) | Exactly what quiver writes for OpenCode, Claude Code, Codex and `~/.agents` |
| [docs/08-security.md](docs/08-security.md) | Console sign-in, machine identity, end-to-end encrypted vault, revocation, threat model |
| [docs/09-mcp-gateway.md](docs/09-mcp-gateway.md) | Deferred: optional MCP gateway for single-user servers, and why it isn't built |
| [docs/10-self-hosting.md](docs/10-self-hosting.md) | Deployment on Dokploy, configuration, backups, master key |
| [docs/decisions.md](docs/decisions.md) | Architecture decision log |

## Development

Requirements: Go 1.27, [Task](https://taskfile.dev), golangci-lint **v2**, Node 22+ (pnpm is pinned in
`web/package.json` and run with `npx`, nothing to install globally), and Apple's `container` CLI for the dev
Postgres. sqlc is a Go tool dependency in `go.mod` (`go tool sqlc`, pinned to v1.31.1).

```
task setup       # .env from .env.example (with a dev master key), web deps, dev Postgres (127.0.0.1:54339), git hooks
task dev         # Go server on 127.0.0.1:8080 + Vite on http://localhost:5173 (proxies /api to the Go server)
task build       # builds the console, embeds it into bin/quiver-server; also bin/quiver
task test        # go test -race (a fresh database per test via QUIVER_TEST_DATABASE_URL) + web type check and vitest
task lint        # golangci-lint + web type check
task gen         # sqlc, api/openapi.yaml and the console's API types; check:gen fails if they are out of date
task db:psql     # psql into the dev database
```

`quiver-server` commands: `serve` (the default: migrate, then serve), `migrate`, `openapi` (prints the OpenAPI
document), and `admin`:

- `admin gen-master-key` — print a new random master key for `QUIVER_MASTER_KEY`.
- `admin create-owner --username <name> --email <address>` — create the owner (server admin) and print a 24-hour
  setup link.
- `admin create-user --username <name> --email <address>` — create a member and print their setup link.
- `admin login-link --username <name>` — print a 10-minute break-glass sign-in link (still asks for TOTP).
- `admin reset-totp --username <name>` — clear the user's TOTP and recovery codes, end their sessions, and print a
  new setup link.

The server answers `/healthz` (process up) and `/readyz` (database reachable) outside the API.

Without `task web:build`, the binary still builds and tests pass: the server then shows a page saying the console
isn't built.

Pushing runs `.githooks/pre-push` (lint, `check:gen` and tests). Skip it with `SKIP_PREPUSH=1` or
`git push --no-verify`. There is no CI: the hook is the gate.

Never point a development build of the CLI at this machine's real agent config: use a temporary `HOME` and a
temporary `QUIVER_HOME` (which also overrides any `XDG_*_HOME` in your shell; see AGENTS.md). On a real
machine quiver's files live in the XDG directories `~/.config/quiver`, `~/.local/share/quiver`,
`~/.local/state/quiver` and `~/.cache/quiver` ([docs/05](docs/05-cli-and-sync.md#files-on-the-machine)).

## Status

Phase 1 in progress. Work is tracked in hub (team QVR, project P-QVR-1). See
[docs/01-vision-scope.md](docs/01-vision-scope.md#phases) for the plan.
