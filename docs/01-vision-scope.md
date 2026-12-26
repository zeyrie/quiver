# 01 — Vision & scope

## Vision

Every machine I use gets the same agent setup, without me thinking about it, and losing a machine costs me
nothing. The setup lives on my server. Machines enroll, get exactly the skills, instructions, MCP servers and
secrets their profile says, and stay in sync.

The server **only stores** (ADR-015). It keeps content and encrypted secrets for machines to fetch. It never runs
MCP servers, never proxies tool calls, never fetches sources, and can't read secret values.

## Users

- **Primary:** a developer with several Macs, possibly Linux boxes and short-lived VMs/containers.
- **Many users per server (ADR-014):** the admin invites friends, each with their own private space. Not open to
  the public, but built as if it were: strict isolation, a key per user, quotas, export and account deletion.
  Self-hosting for one person stays the smallest case.
- **Later:** sharing skills between users (a small team). No sharing UI in v1.

## What quiver manages

| Thing | Examples | Owned by quiver? |
|---|---|---|
| **Own skills** | skills written by the user | Yes, stored on the server (content and history) |
| **Skills from sources** | skills that come from somewhere other than the user | Yes, pinned (phase 2) |
| **Skills installed by other tools** | skills another tool or app puts on the machine | Partly. Quiver links and checks them |
| **Global instructions** | `AGENTS.md`, `CLAUDE.md`, per-tool extras | Yes, one canonical document with overlays for each tool |
| **Custom agents and commands** | subagent definitions, slash commands | Yes (phase 5) |
| **MCP servers** | Figma, Mobbin, hub, Dokploy, `xcrun mcpbridge` | Yes: definitions and the secrets for their headers and env. Stdio servers run on the machine; each tool signs in to OAuth servers itself ([06](06-agent-targets.md#mcp-servers)) |
| **Secrets** | Dokploy API key, hub PAT | Yes, end-to-end encrypted: the server stores only ciphertext, machines decrypt into the Keychain ([08](08-security.md#secrets-vault)) |
| **Tool settings** | model choice, permissions, keybinds | Partly: only the keys the user chooses to manage (phase 5) |

## Profiles

A **profile** is a named desired state, for example `personal` and `work`. Each machine has one profile.
Profiles can inherit from a base profile, so shared things are defined once. Profiles decide which skills,
which instruction fragments, which MCP servers, which secrets and which agent tools apply to a machine.

## Goals

1. **New machine in minutes:** `brew install` (or a curl install), `quiver enroll <url>`, approve in the
   console, then approve the vault key from another machine (or type the vault passphrase), done. Secrets come
   with it. OAuth MCP servers need one sign-in per tool on the new machine.
2. **No drift:** `quiver doctor` reports any difference between a machine and its profile. The background
   agent fixes drift automatically, unless it's a local edit, which it asks about.
3. **Lost machine:** one click revokes the machine's token and its access to encrypted secrets. The console
   lists exactly which secrets it received, so they can be rotated, and offers to rotate the vault key.
4. **Backups:** the server database is backed up on a schedule. All history (skill versions, instruction
   versions, profile changes) is kept and can be rolled back.
5. **Works with every agent tool I use:** OpenCode, Claude Code, Codex, and anything that reads `~/.agents`.
   Adding a new tool means adding one target adapter ([06](06-agent-targets.md)).

## Non-goals

- Not a public skill marketplace and not a registry for other people.
- Not a general dotfiles manager (shell, editor, git config). Only agent setup.
- Not a password manager. The vault holds secrets that agents and MCP servers need. It does not do browser
  autofill, passkeys or sharing.
- Not per-project config. Project rules stay in each project's repo (`AGENTS.md`, `.opencode/`, `.claude/`).
  Quiver may later install a skill into one project, but it doesn't own project files.
- No offline-first sync engine. Machines apply the last manifest they fetched while offline, and sync again
  when they're back online.

## Phases

| Phase | Delivers | Done when |
|---|---|---|
| **0 — Spec** | This repo's docs and ADRs, hub project and issues | Owner has accepted the spec |
| **1 — Library & sync** | Server skeleton, console sign-in, machine enrollment, own skills + instructions (with history), profiles, CLI `enroll`/`sync`/`status`/`doctor`/`import`, targets for OpenCode, Claude Code, Codex, `~/.agents` | This Mac's existing skills and AGENTS.md are imported, and a second machine reproduces them exactly |
| **2 — Sources** | Sources (where skills come from besides the user), fetched by the CLI, pinning, update checks on sync, skills installed by other tools tracked | Every skill on this Mac is managed or tracked, with nothing set up by hand |
| **3 — Secrets** | End-to-end encrypted vault (vault key, passphrase, recovery key, approval from a trusted machine), unlocking in the console, grants to profiles or machines, delivery to the Keychain + files with 600 permissions, references in agent configs, revocation, vault key and secret rotation helpers | No plain-text secret remains in any agent config on enrolled machines |
| **4 — MCP** | MCP registry, config written for each agent tool: `local-stdio` with secret refs, `direct-remote` with static headers from secrets or the tool's own OAuth sign-in, `quiver mcp login` helper | hub and Dokploy work on a fresh machine with no sign-in there (their keys sync). OAuth servers (Mobbin, Figma) need one sign-in per tool on each machine ([06](06-agent-targets.md#mcp-servers)) |
| **5 — Comfort** | Background agent (launchd/systemd) with push updates, snapshots and rollback, managed agent settings, custom agents and commands, scheduled backups with a restore drill | Owner hasn't run `quiver sync` by hand for a week |

## Related work

**Capsule** (hub P-CAP-1, `~/Production/capsule/PRD.md`) plans a git + chezmoi repo for dotfiles, agent setup,
runbooks and server bootstrap. The two projects are **kept separate for now**. Learnings may be combined
later, e.g. Capsule's credential policy (allowed / ask-first / never) could become an instruction fragment in
quiver.

## Open questions

1. **Owner email address** (the first account). Asked at deployment. Quiver never picks an address by itself.

Decided on QVR-1 (2026-12-25): domain `quiver.zeyrie.link`; sign-in with magic link + TOTP (ADR-007); skills
from other sources (ADR-011). The server only stores; no MCP gateway on shared servers; machines fetch sources;
secrets are end-to-end encrypted (ADR-015).

Decided on QVR-13 (2026-12-26): hosted on the owner's shared production server (Dokploy; ADR-014).
Production `quiver.zeyrie.link` from `main`, a dev instance `quiver-dev.zeyrie.link` from `development`. Mail
sender `quiver@zeyrie.link` through OpenShip ([10](10-self-hosting.md)).
