# 09 — Deferred: optional MCP gateway for single-user servers

**Status: not on the roadmap.** Quiver has no MCP gateway (ADR-015). Machines and their agent tools talk to MCP
servers directly, in two modes: `local-stdio` and `direct-remote` ([06](06-agent-targets.md#mcp-servers)).

A gateway may come back later as an **optional feature for single-user self-hosted servers only**, where the
only person at risk is the operator. It would stay off on shared servers.

## What it would do

Sign in to remote MCP servers once on the server, and have every machine and tool reach them through
`https://<quiver>/mcp/<name>` with a narrow per-machine token (`qv_mcp_…`, prefix reserved). Optionally, run
stdio servers that only call web APIs on the server, so their keys never reach laptops. The earlier design is in
ADR-010 and in this file's git history (before ADR-015) and is the starting point if it's built.

## Why it's not built for shared servers

Recorded from the owner decision (2026-12-25):

- **Single point of failure.** With the server down, MCP tools would stop on every machine of every user.
- **A breach exposes live sign-ins.** The server would hold usable OAuth tokens for every user, not just
  encrypted data that it can't read.
- **Privacy.** All tool traffic and its data would pass through the operator's server.
- **SSRF.** Users would type in upstream URLs that the server then fetches, on a host next to internal services.
- **Limited coverage.** Vendors such as Figma only allow allowlisted OAuth clients, so those servers need
  per-tool sign-in anyway ([06](06-agent-targets.md#why-some-servers-cant-avoid-per-tool-sign-in-figma)).
- **Shared egress IP.** All users' calls come from one IP and hit vendor rate limits.
- **Upkeep.** The MCP authorization spec keeps changing (discovery, DCR, client metadata documents), and the
  gateway would have to follow it.

Load was not the problem.

## What we accept without it

- One sign-in per tool per machine for OAuth MCP servers. Servers that use API keys are unaffected: the keys sync
  as end-to-end encrypted secrets.
- Revoking a machine doesn't end its vendor sessions at once. The user signs it out at the vendor
  ([08](08-security.md#losing-a-machine)).
- No central log of MCP tool calls.

## If it's built for single-user servers

- Opt-in setting, refused when the server has more than one user.
- It would need the server to read the secrets it uses, which the end-to-end vault doesn't allow. Gateway
  sign-ins and keys would be a separate, server-readable store, clearly labelled as such.
- Outbound access to MCP upstreams would have to be allowed for that deployment, with private address ranges
  blocked.
- Existing gateways (**Obot**, **IBM ContextForge**) are the alternative to building it.
