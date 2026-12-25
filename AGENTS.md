# AGENTS.md — guidance for AI agents working on this repo

Read `README.md` and the relevant file in `docs/` before changing anything. The docs are the spec. If code and
docs disagree, flag it rather than silently picking one.

## Project

**Quiver** (code name `quiver`): a self-hosted console that keeps AI coding agents (OpenCode, Claude Code,
Codex, `~/.agents`) set up the same way on every machine: skills, instructions, MCP server definitions
and end-to-end encrypted secrets. Go server + React console + Postgres, and a Go CLI on each machine. The
server only stores (ADR-015).

**Status: phase 1 (library & sync).** The spec is accepted (QVR-1). Shared Go libraries come from
`github.com/zeyrie/gokit` (ADR-013): use them instead of writing your own, and propose changes there as PRs.

## Rules

- **The server only stores (ADR-015).** Never add server code that runs, proxies or fetches anything a user
  supplied (MCP servers, tool calls, sources, URLs). That work belongs in the CLI.
- **Sources (ADR-011) are designed in a private hub document (`doc:lm6yjkrk`).** Don't describe that design, or
  name the tools and products involved, in this repo (code, comments, docs, tests, commit messages). Describe
  sources only generically.
- **Layering:** `api` / `jobs` → `domain` → `store`. Only `domain` changes data. Every change writes
  `events` in the same transaction. `manifest`, `content`, `authkeys` (server-side auth keys) and `vault` (end-to-end formats, client-side) are pure libraries.
- **The CLI talks to the server only through the public API.** It never imports `domain` or `store`.
- **API parity:** never add a UI-only capability. New features ship as API first. The CLI and console follow.
- **OpenAPI is generated** from Huma definitions. Regenerate `api/openapi.yaml` and both clients after API changes.
- **SQL lives in `internal/store/queries/*.sql`** (sqlc). Migrations are goose files, forward-only.
- **Secrets:** never log, print, return or commit secret values. Secrets are end-to-end encrypted: only the CLI
  and the console in the browser ever see values or the vault key; the server stores ciphertext and must never
  receive plaintext. Tests use generated fake keys. Any new code path that handles secret material needs a test showing it
  doesn't leak into logs or errors.
- **Target adapters** follow `docs/06-agent-targets.md` exactly: only touch owned paths and keys, keep the
  user's formatting, write atomically, record everything in `state.json`. When a tool's format changes,
  update that doc first.
- **Skill content is stored byte-for-byte.** Don't rewrite SKILL.md or frontmatter on the server.
- **No new infrastructure dependencies** (Redis, queues, object storage) without an ADR in `docs/decisions.md`.
- Keep the code name confined: `quiver`, `quiver-server`, `QUIVER_` env prefix, `qv_dev_` / `qv_pat_`
  token prefixes (`qv_mcp_` is reserved for the deferred single-user gateway, not issued).
- Record significant design changes as a new ADR in `docs/decisions.md`.

## Tracking work

- **hub (https://hub.zeyrie.link) is the source of truth** for the roadmap: team **QVR**, project "Quiver",
  one milestone per phase. Use the `hub` MCP server: pick an issue, `start_work` it, and read `get_context`
  before coding.
- **QVR has no Triage state.** Issues you file go to **Backlog**, never Todo. Don't set their priority yourself;
  put suggestions in the description. Only start work on an issue that's in Todo, or that the owner explicitly
  asked you to do.
- Put issue identifiers in branches and commits (`zeyrie/<id>-short-name`, `<ID>: message`).
- When done, move the issue to **In Review** and comment with what changed, how it was verified, and what to look
  at. Move it to **Done** only once it's merged **and** an independent review by another agent (Opus) has approved
  it, with its findings fixed and verified (owner decision, 2026-12-25). Self-checks alone don't count.

## Local development (from phase 1)

- Local services use Apple containers (`container` CLI), not Docker. Postgres for dev and tests runs in a
  container. Integration tests connect through `QUIVER_TEST_DATABASE_URL` (a fresh database per test).
- JS tooling via the pinned pnpm (`packageManager` in `web/package.json`, run with `npx`).
- **Never run the CLI against this Mac's real agent config while developing.** Use a fake `HOME`, a temp
  `QUIVER_HOME`, and unset (or point into the temp dir) `XDG_CONFIG_HOME`, so tests and manual runs write into
  a temp directory. A fake `HOME` alone isn't enough: quiver's own files follow `XDG_CONFIG_HOME`,
  `XDG_DATA_HOME`, `XDG_STATE_HOME` and `XDG_CACHE_HOME` when they're set (ADR-016), `QUIVER_HOME` overrides
  those four for quiver's files, and the OpenCode adapter writes to `$XDG_CONFIG_HOME/opencode` whatever
  `QUIVER_HOME` says. Tests use `clienttest`, which sets or unsets all of them and fails a test that touches
  the real home, the real quiver directories or the real `$XDG_CONFIG_HOME/opencode`.
