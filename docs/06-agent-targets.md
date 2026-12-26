# 06 — Agent targets

A **target** is one agent tool on a machine. Each target is an adapter in the CLI
(`internal/client/targets/<name>`) that turns manifest entries into that tool's files and config keys. This doc
is the contract for each adapter. Facts were checked against each tool's docs and this Mac in December 2026
([research notes](#research-notes)). Re-check them when a tool changes its format.

## Rules for every adapter

1. **Prefer additive hooks over editing the user's files.** Where a tool can read an extra file or directory
   (OpenCode `instructions`, Claude Code `~/.claude/rules/`), quiver writes its own file and leaves the
   user's file alone.
2. **Prefer the tool's own CLI for config it owns** (`claude mcp add-json`, `opencode mcp add`), and fall back
   to direct editing only when the CLI can't express the change.
3. **When editing a config file:** re-read it immediately before writing, change only quiver's keys, keep
   comments, order and formatting, write atomically, and record every key path in `state.json`. These files
   are also rewritten by the tools themselves ([editing config files](#editing-config-files)).
4. **No secret values in config files.** Use the tool's helper command, env var or file-reference mechanism
   ([secrets in configs](#secrets-in-configs)).
5. **One copy of each skill per tool.** Never place a skill where a tool would see it twice with different
   content. Codex in particular **shows duplicates instead of merging them**.
6. Never touch reserved paths: `~/.claude/skills/synced/` (claude.ai synced skills), `anthropic-skills*`,
   `~/.codex/skills/.system`. A skill with a reserved ID (`synced`, `.system`, or starting with
   `anthropic-skills`) is skipped by the skill-linking targets rather than overwritten.

## Summary

| | OpenCode (V2) | Claude Code | Codex | `~/.agents` |
|---|---|---|---|---|
| **Skills placed in** | `~/.agents/skills` (shared) | `~/.claude/skills/<id>` → symlink | `~/.agents/skills` (shared) | `~/.agents/skills/<id>` → symlink to `~/.local/share/quiver/skills/<id>` |
| **Instructions** | `~/.local/share/quiver/rendered/opencode.md`, added to the global config's `instructions` array | `~/.claude/rules/quiver.md` (user-level rule file) | Marked block in `~/.codex/AGENTS.md` (32 KiB total cap) | — (no tool reads `~/.agents/AGENTS.md`) |
| **MCP config** | `~/.config/opencode/opencode.json(c)` → `mcp.servers.<name>` | `~/.claude.json` → `mcpServers` (via `claude mcp add-json --scope user`) | `~/.codex/config.toml` → `[mcp_servers.<name>]` | — |
| **Static headers** (remote, `auth: static`) | `headers: {"Authorization": "Bearer {file:~/.local/share/quiver/secrets/<name>}"}`, `oauth: false` | `headersHelper: "quiver mcp headers <name>"` (values read from the Keychain on each connect) | `http_headers_helper = "quiver mcp headers <name>"` | — |
| **OAuth** (remote, `auth: oauth`) | The tool's own sign-in (`/mcps`) | The tool's own sign-in (`claude mcp login`) | The tool's own sign-in (`codex mcp login`) | — |
| **Stdio secrets** | `environment: {"KEY": "{file:~/.local/share/quiver/secrets/<name>}"}` | `command: quiver`, `args: ["run", "--secrets", "<names>", "--", …]` | `command = "quiver"`, `args = ["run", …]` | — |
| **Reloads** | Config and instructions live | Skills live. MCP: new session | Skills live. MCP: restart | — |

The `~/.agents` target is implied whenever OpenCode or Codex runs, because both read skills from there.

**OpenCode's config directory follows XDG, as OpenCode does:** `$XDG_CONFIG_HOME/opencode` when
`XDG_CONFIG_HOME` is set to an absolute path, otherwise `~/.config/opencode`. Every `~/.config/opencode` in this
document means that directory: the adapter's paths, its installed check and its write root all use it. The CLI
reads `XDG_CONFIG_HOME` once, with the rest of its layout (`internal/client/paths`); the adapter never reads the
environment itself. `QUIVER_HOME` doesn't change it: it moves only quiver's own files. When the directory
resolves outside `$HOME`, `quiver status` notes it and `sync` warns on stderr
([05](05-cli-and-sync.md#files-on-the-machine)).

## Which targets run

A machine writes only to targets that are in the profile's `targets` **and** installed on the machine. A tool
is detected as installed when (checked in this order, any one is enough):

| Target | Installed when |
|---|---|
| `opencode` | `~/.config/opencode/` (or `$XDG_CONFIG_HOME/opencode/`) is a directory, `opencode.json` or `opencode.jsonc` exists, or `opencode` is on `PATH` |
| `claude-code` | `~/.claude/` is a directory, `~/.claude.json` exists, or `claude` is on `PATH` |
| `codex` | `~/.codex/` is a directory, or `codex` is on `PATH` |
| `agents` | `~/.agents/` is a directory, or OpenCode or Codex is installed |
| `store` | always (quiver's own skill store) |

`~/.agents` runs when it's in the profile and installed, or whenever OpenCode or Codex runs (even when the
profile doesn't list `agents`). The `[targets]` override in `~/.config/quiver/config.toml` wins over detection
([05](05-cli-and-sync.md#which-targets-run)): `disable = ["opencode"]` never runs a target even when installed
and in the profile; `enable = ["codex"]` runs one even when it isn't detected (it still has to be in the
profile's `targets`). `quiver status` lists every target with whether it runs and why.

## Skills

```
~/.local/share/quiver/skills/<id>/   real directory (the store, built from the manifest tree)
~/.agents/skills/<id>      ──►       symlink  (read by OpenCode and Codex)
~/.claude/skills/<id>      ──►       symlink  (read by Claude Code)
```

- **OpenCode** also reads `~/.claude/skills`, so it sees each skill twice under the same ID. Both symlinks point
  to the same directory, and OpenCode keeps one copy (the later source wins). That's harmless. Quiver **doesn't**
  write to `~/.config/opencode/skills`, so there's no third copy. `doctor` flags a skill ID that is in two or more
  of OpenCode's directories at different real paths with different content, since OpenCode uses only one.
- **Codex** reads `~/.agents/skills`. It also still has a legacy `~/.codex/skills`. Quiver doesn't write there, and
  `doctor` flags any skill ID present in both, because Codex would list it twice.
- All three tools follow symlinked skill directories. Claude Code loads a skill once when several locations
  point to the same target.
- **Skill ID** is the directory name in every tool. Quiver enforces `^[a-z0-9]+(-[a-z0-9]+)*$`, ≤ 64 characters.
  The frontmatter `name` is a label (Claude Code uses it as the command name, so quiver keeps it equal to the
  ID for own skills).
- **Frontmatter:** quiver stores SKILL.md byte-for-byte and doesn't rewrite it. The server rejects an ID that
  doesn't match the pattern. On push it warns (without blocking) about: a missing `description` (OpenCode won't
  advertise the skill), a `description` + `when_to_use` longer than 1,536 characters (Claude Code cuts it off),
  frontmatter that isn't valid YAML, and a `name` that differs from the ID.
- **Skills installed by other tools or apps** stay where those tools put them. Quiver links them into the same
  two directories unless they're already there, and records the links. (Not implemented yet: the adapters
  link only skills with a tree in the store.)
- **Ownership of the links:** the `agents` target owns `~/.agents/skills/<id>` (OpenCode and Codex both read it
  there) and the `claude-code` target owns `~/.claude/skills/<id>`. The `opencode` adapter writes no skill links
  of its own (OpenCode reads `~/.agents/skills` and `~/.claude/skills`).
- A link that already points where quiver wants it is recorded without rewriting it. A different file, link or
  directory at that path is an **adopt**: left alone unless the user confirms replacing it (backed up first).

## Instructions

Quiver renders, for each target, the profile's fragments selected for that target ([03](03-data-model.md#instructions))
behind a generated header:

```markdown
<!-- Managed by quiver (profile: personal, revision 42). Edit it in the Quiver console. -->
```

The header is one line. When fragments exist, a blank line follows, then each fragment's body in position
order (then slug), separated by a blank line and ending with a newline. With no fragments the file is just the
header line. The manifest lists the fragment body hashes per target in that order; the CLI fetches the bodies
from `/api/v1/blobs/{sha256}`.

| Target | Where | How |
|---|---|---|
| OpenCode | `~/.local/share/quiver/rendered/opencode.md` | Added once to `instructions` in `~/.config/opencode/opencode.json(c)`. OpenCode reloads it live. The user's own `~/.config/opencode/AGENTS.md` stays theirs; `quiver import` retires it once its content is in fragments (see below) |
| Claude Code | `~/.claude/rules/quiver.md` | User-level rule files apply in every project. No edit to `~/.claude/CLAUDE.md` is needed |
| Codex | `~/.codex/AGENTS.md`, between `<!-- quiver:begin -->` and `<!-- quiver:end -->` | Codex has no include mechanism. If `~/.codex/AGENTS.override.md` exists, Codex ignores `AGENTS.md`, and `doctor` warns. Rendered size must stay under 32 KiB including project files. The console shows the size for each target |

The manifest has an `instructions` key for each target in the profile (an empty list is allowed). A target
writes no instructions when its key is absent from the manifest; when the list is empty the file (or block)
is the header line alone.

- **OpenCode:** the rendered path is written as an **absolute path** in `instructions` (JSON array). Only the
  entry quiver added is quiver's: the user's own entries in the same array are kept, don't count as drift and
  are left when quiver's entry is removed. Quiver's entries are the rendered file's current path and the exact
  strings `state.json` records quiver adding (`entries`, [05](05-cli-and-sync.md#applying-how-sync-works)); a user's
  entry that only looks like one (written with `~`, another data directory) is never quiver's. When the
  rendered path moves (`QUIVER_HOME` or `XDG_DATA_HOME` changed, the state staying or moving along), the
  recorded entry is stale: `diff` and `doctor` show it as an update, sync replaces it **in place** (its
  position and comment stay) and records the new one, and unenroll removes it. The old rendered file, recorded
  in `state.json` as this target's `<dir>/rendered/opencode.md`, is removed too (backed up first, like any
  removal): that exact file becomes writable for the target, never the rest of its directory, and not when the
  `rendered` directory itself is a symlink (the removal is then an error and the file stays; symlinked
  directories above it, such as `/var` on macOS or a linked `~/.local/share`, are fine). A symlink where the
  file was is let go of, never deleted. State
  written before entries were recorded knows only the current path: an entry that moved before the upgrade is
  left in the config. The config file edited is `opencode.jsonc` when it exists,
  otherwise `opencode.json` (created with the one key if neither exists); when both exist the `.jsonc` one is
  edited. When quiver's entry goes, the whole `instructions` member goes only if the array held nothing but
  quiver's entries (no user entries, no comments); otherwise just the entry goes. Comments on
  its line (before or after its comma) are the user's: they stay, in order, on a line of their own when the entry
  was alone on its line, inline otherwise.
  The file is removed if quiver created it and nothing at all is left in it (no keys, no comments); otherwise
  `{}` stays.
- **Claude Code:** `~/.claude/rules/quiver.md` is a whole file quiver owns; the user's other rule files and
  `~/.claude/CLAUDE.md` are never touched by the adapter (`quiver import` retires `CLAUDE.md`, see below).
- **Codex:** the block is replaced between the markers; the user's text before and after stays as it is. A
  body that contains a marker line, or a marker without its partner, is an error for the item (nothing is
  written). If the result would be **32 KiB or more** (including the user's text in the file), the item is
  planned as an error with a message saying so, and the sync's revision isn't recorded as applied. Files
  created by quiver go when the block is removed and the file has nothing else in it; a file the user wrote
  stays with the block removed.
- **`~/.agents`:** no tool reads instructions there, so the target has none.

**Watch out for OpenCode's fallback:** OpenCode reads `~/.claude/CLAUDE.md` only when there's no global
`~/.config/opencode/AGENTS.md`. After import, if `~/.config/opencode/AGENTS.md` is gone and
`~/.claude/CLAUDE.md` exists, OpenCode would load the Claude file too. To make this predictable the OpenCode
adapter keeps a placeholder `~/.config/opencode/AGENTS.md`: one fixed comment line saying quiver manages it,
with no profile or revision in it, so its content never changes.

- It's wanted only while `~/.claude/CLAUDE.md` exists, and only when `AGENTS.md` is missing or already
  quiver's (recorded in `state.json`, or exactly the placeholder's content).
- The user's own `AGENTS.md` (including a symlink) is never part of the plan: it's no adopt prompt, and
  `--adopt` never replaces it.
- Edits to the placeholder are local drift and are kept. Since its content never changes, they never turn
  into a conflict.

**After `quiver import`** ([05](05-cli-and-sync.md#import-first-run-on-an-existing-machine)): import splits each
tool's global instructions file into fragments, and the switch-over then **retires** (backs up and removes) the
files it imported: `~/.claude/CLAUDE.md`, the user's own `~/.config/opencode/AGENTS.md` and `~/.codex/AGENTS.md`
(which is left holding only quiver's block). Each tool then reads exactly its old file under quiver's header (in
`~/.claude/rules/quiver.md`, the rendered OpenCode file, and the Codex block), and nothing twice. With `CLAUDE.md`
gone, OpenCode has nothing to fall back to, so no placeholder is needed (the switch-over plans it only after the
retirement, and writes it only if `CLAUDE.md` was kept). The adapters' adopt never replaces these files; a pending
import's switch-over retires them. This is the one place quiver removes a file the adapters don't own; it happens
only for files import took over, only after quiver's replacement applied without errors, only if they're unchanged
since and quiver's rendering for that tool is exactly the file, and only with the adopt confirmation. The originals
are kept in a restore record that `quiver unenroll --restore` puts back.

## MCP servers

Every MCP server in the manifest has a **mode**. The machine talks to MCP servers directly; quiver is never in
the path and the server holds no MCP sign-ins (ADR-015).

| Mode | Meaning | What adapters write |
|---|---|---|
| `local-stdio` | Runs on the machine (e.g. `xcrun mcpbridge`, `npx -y @dokploy/mcp@1.4.2`) | A stdio entry. If it needs secrets, they come from the Keychain: OpenCode `{file:}` refs, otherwise wrapped in `quiver run` |
| `direct-remote` | Remote server each tool connects to itself | A remote entry. `auth: none`: just the URL. `auth: static`: headers whose values come from synced secrets (helper or file). `auth: oauth`: the tool signs in itself; `quiver mcp login <name>` starts each tool's login |

**OAuth sign-ins** are made once per tool on each machine (`quiver mcp login <name>` runs `claude mcp login`,
`codex mcp login` and shows OpenCode's `/mcps` steps) and stay in each tool's own storage. Quiver never reads,
copies or syncs them. API-key servers need no sign-in: their keys sync as secrets.

### Why some servers can't avoid per-tool sign-in: Figma

Figma's remote MCP server only accepts clients in its catalog. Its registration endpoint checks the client name
against an allowlist and returns `403` for others; personal access tokens are rejected. Claude Code and Codex
are on the allowlist, so each signs in itself. This applies to any upstream with a client allowlist, and is one
of the reasons for not building a gateway ([09](09-mcp-gateway.md)).

### Modes for the current setup

| Server | Today | Mode | Notes |
|---|---|---|---|
| `xcode-native` (`xcrun mcpbridge`) | local stdio | `local-stdio` | macOS only (`platforms: ["darwin"]`) |
| `dokploy-mcp` (`npx -y @dokploy/mcp`, key inline) | local stdio, unpinned | `local-stdio` | Key moves to the vault and reaches the process through `{file:}` or `quiver run`. Pin the version |
| `Astro docs` | remote, no auth | `direct-remote` (`auth: none`) | |
| `mobbin` | remote, OAuth | `direct-remote` (`auth: oauth`) | One sign-in per tool per machine |
| `hub` | remote, static PAT inline | `direct-remote` (`auth: static`) | PAT moves to the vault; header from a helper or file |
| `figma` | remote, OAuth | `direct-remote` (`auth: oauth`) | Only approved clients |
| `sketch` (`localhost:31126`) | remote on localhost | `direct-remote` to localhost | Must run on the machine with Sketch. macOS only |

### OpenCode — `~/.config/opencode/opencode.json(c)`

Quiver writes only under `mcp.servers` (the V2 shape) and never edits older top-level `mcp.<name>` entries,
other than removing duplicates of servers it now manages (after confirmation, during import).

```jsonc
"mcp": { "servers": {
  "hub":    { "type": "remote", "url": "https://hub.example/mcp", "oauth": false,
              "headers": { "Authorization": "Bearer {file:~/.local/share/quiver/secrets/hub-pat}" } },
  "dokploy": { "type": "local", "command": ["npx", "-y", "@dokploy/mcp@1.4.2"],
              "environment": { "DOKPLOY_API_KEY": "{file:~/.local/share/quiver/secrets/dokploy-api-key}" } },
  "xcode":  { "type": "local", "command": ["xcrun", "mcpbridge"] },
  "figma":  { "type": "remote", "url": "https://mcp.figma.com/mcp" }
} }
```

`{file:}` returns an empty string if the file is missing, so `doctor` checks that the file exists. A server
with the same name in a project config replaces the whole entry. That's expected behaviour, and `doctor`
reports it.

### Claude Code — `~/.claude.json`

`~/.claude.json` is mutable app state (about 80 top-level keys, rewritten often, with its own backups in
`~/.claude/backups/`). The adapter uses `claude mcp add-json <name> '<json>' --scope user` and
`claude mcp remove <name> --scope user`. It edits `mcpServers` directly (re-read, change, atomic write) only if
the `claude` CLI isn't installed.

```json
"hub":   { "type": "http", "url": "https://hub.example/mcp", "headersHelper": "quiver mcp headers hub" },
"figma": { "type": "http", "url": "https://mcp.figma.com/mcp" },
"xcode": { "type": "stdio", "command": "xcrun", "args": ["mcpbridge"] },
"local-tool": { "type": "stdio", "command": "quiver", "args": ["run", "--secrets", "local-tool-key", "--", "npx", "-y", "some-mcp@1.2.3"] }
```

- `headersHelper` runs on every connect, prints the server's static headers (e.g. `{"Authorization": "Bearer …"}`)
  with values read from the Keychain. No token on disk.
- Claude Code ignores `${ANTHROPIC_*}`-style variables in remote headers. Quiver doesn't rely on env expansion here.
- If a header is set and rejected, Claude Code reports a failure and doesn't fall back to OAuth. That's good:
  a revoked machine fails loudly.
- Order when the same name exists in several places: local > project > user > plugin > claude.ai connector.
  Connectors and plugin servers are matched by endpoint, so `doctor` warns when a claude.ai connector points
  at the same upstream as a quiver-managed entry.

### Codex — `~/.codex/config.toml`

Codex writes this file itself (projects' trust levels, marketplaces, plugins), and it's mode 600. The adapter
edits only `[mcp_servers.<name>]` tables it owns, with a format-preserving TOML editor. It doesn't use a
library that rewrites the whole file. Quiver marks owned tables with a trailing comment `# managed by quiver`.

```toml
[mcp_servers.hub] # managed by quiver
url = "https://hub.example/mcp"
http_headers_helper = "quiver mcp headers hub"

[mcp_servers.figma] # managed by quiver
url = "https://mcp.figma.com/mcp"

[mcp_servers.xcode] # managed by quiver
command = "xcrun"
args = ["mcpbridge"]
```

Codex doesn't document `${VAR}` substitution in MCP fields. Secrets reach it only through
`http_headers_helper`, `bearer_token_env_var`, `env_vars` (passed through from the environment) or `quiver run`
wrapping. Changing MCP config requires restarting Codex. `quiver sync` says so when an MCP entry changed.

## Secrets in configs

| Need | OpenCode | Claude Code | Codex |
|---|---|---|---|
| Secret env var for a local stdio server | `{file:~/.local/share/quiver/secrets/<name>}` in `environment` | `quiver run --secrets …` wrapper | `quiver run --secrets …` wrapper |
| Static header for a direct remote server | `{file:~/.local/share/quiver/secrets/<name>}` in `headers` | `headersHelper` → Keychain | `http_headers_helper` → Keychain |

OpenCode is the only target that needs secret **files** (it has no helper command). Everything else reads from
the Keychain at the moment it's needed. The machine token is never written to a file.

## Editing config files

| File | Format | Written by the tool too? | Quiver's approach |
|---|---|---|---|
| `~/.config/opencode/opencode.json(c)` | JSONC | Yes (`opencode mcp add`, settings UI) | hujson: parse, patch quiver's paths (comments, order and formatting of everything else stay byte-for-byte), atomic write. Additions splice the text in the file's layout; removals edit the syntax tree, taking the item's comma and, when it's alone on its line, the line. Comments around a removed item are never removed (quiver writes none, so they're the user's): comments between the item and its comma and after it on its line stay, in order, on a line of their own when the whole line goes, inline otherwise. Comments inside a removed member's value go with it. Every result must parse before it's written. A file with a byte order mark isn't valid JSONC and is refused. Key paths: `instructions[]` is the `instructions` array (merges quiver's entries, keeps the user's; quiver's entries that aren't wanted any more take the place of missing ones, the rest and repeats of a wanted one are removed); `a.#1.b` addresses key `b` of the second element of array `a`; `mcp.servers.hub` adds missing objects on the way. A value of the wrong kind (a string where an array belongs) is an error, never replaced |
| `~/.claude.json` | JSON | Constantly | `claude mcp add-json/remove`. Direct patch only as a fallback |
| `~/.claude/settings.json` | strict JSON | Yes | Phase 5 only (managed settings), JSON patch of owned keys |
| `~/.codex/config.toml` | TOML | Yes | Format-preserving table edits, owned tables marked |

Before each write the adapter checks the file's hash against the one it just read. If the tool changed the
file in between, it retries (up to three times) instead of overwriting.

## Later targets

Each is one adapter. Order by need: **Gemini CLI** (`~/.gemini/skills`, `GEMINI.md`, `settings.json`),
**Cursor**, **Amp**, **Pi**. Claude Code **plugins** (a private marketplace served by quiver, enabled through
`extraKnownMarketplaces`) are a possible alternative channel for Claude Code skills and MCP. Revisit if
symlinks prove fragile.

## Research notes

Checked 2026-12-25. Sources:

- OpenCode V2: [skills](https://opencode.ai/docs/skills/), [instructions](https://opencode.ai/docs/instructions/),
  [config](https://opencode.ai/docs/config/), [mcp-servers](https://opencode.ai/docs/mcp-servers/),
  [migrate-v1](https://opencode.ai/docs/migrate-v1/). This Mac's `opencode.json` mixes V1-style `mcp.<name>`
  entries with a V2 `mcp.servers` block. V2 accepts both.
- Claude Code: [memory](https://code.claude.com/docs/en/memory), [skills](https://code.claude.com/docs/en/skills),
  [mcp](https://code.claude.com/docs/en/mcp), [settings](https://code.claude.com/docs/en/settings). Claude Code
  reads nothing under `.agents/`. OAuth tokens are kept in the macOS Keychain.
- Codex: [agents-md](https://learn.chatgpt.com/docs/agent-configuration/agents-md),
  [mcp](https://learn.chatgpt.com/docs/extend/mcp), [build-skills](https://learn.chatgpt.com/docs/build-skills),
  [config-reference](https://learn.chatgpt.com/docs/config-file/config-reference) (formerly developers.openai.com/codex).
- Unverified, check in phase 1: whether OpenCode V2 reloads MCP changes in a running session, and where V2
  stores MCP OAuth state (`mcp-auth.json` from V1 still exists on this Mac).
