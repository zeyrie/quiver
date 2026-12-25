# 02 — Architecture

## Overview

```
                ┌──────────────────────── quiver-server (single Go binary): stores, never runs user things ───┐
 Browser (SPA) ─┤  HTTP router                                                                                │
 CLI (quiver) ──┤   ├─ /api/v1/*          Huma handlers ──────────────┐                                       │
                │   ├─ /api/v1/machines/me/manifest  (desired state)  │                                       │
                │   ├─ /api/v1/blobs/{sha256}        (content)        ├──► domain services ──► Postgres       │
                │   ├─ /api/v1/vault/*   ciphertext, wrapped keys     │     (one tx per     ├─ app tables     │
                │   ├─ /api/v1/events    SSE: "manifest changed"      │     mutation +      ├─ blobs          │
                │   ├─ /auth/*           magic link + TOTP, device ───┘     event + jobs)   ├─ events         │
                │   ├─ /catalog/{token}/ OpenCode HTTP skill catalog (optional)             └─ river_*        │
                │   └─ /*                embedded SPA (decrypts secrets in the browser after unlock)          │
                │  River workers: expiry and cleanup, blob GC, event trimming, mail (OpenShip)                │
                │  Outbound: the mail API only                                                                │
                └─────────────────────────────────────────────────────────────────────────────────────────────┘
                                              ▲ HTTPS, CLI uses qv_dev_…
             ┌────────────────────────────────┴───────────────────────────────────┐
             │ quiver (CLI + optional background agent) on each machine            │
             │  XDG dirs:   ~/.config/quiver (config.toml), ~/.local/share/quiver  │
             │              (skills, secrets 600), ~/.local/state/quiver (state,   │
             │              backups), ~/.cache/quiver (blobs by hash)              │
             │  Keychain:   machine private key, vault key, secrets                │
             │  Targets:    OpenCode │ Claude Code │ Codex │ ~/.agents             │
             │  Runs:       encrypt/decrypt secrets, fetches for sources           │
             └─────────────────────────────────────────────────────────────────────┘
  Agent tools on the machine talk to MCP servers directly: local stdio processes, or remote servers
  with static headers from the Keychain or the tool's own OAuth sign-in. Quiver is not in that path.
```

One process serves the console, the API and the background jobs. **The server only stores (ADR-015):** it
never executes or fetches anything a user supplied, never proxies MCP traffic, and can't read secret values.
It holds no per-process state that ties a user to one replica, but a single instance stays the reference
deployment.

## Core ideas

### Desired state → manifest → apply

The server resolves a machine's profile (and its base profiles) into a **manifest**: a versioned,
content-addressed description of everything that machine should have. The CLI fetches it, compares it with
`state.json` (what it applied last time, in `~/.local/state/quiver`) and the real files on disk, and applies the
difference through **target adapters**. The manifest names content by SHA-256. The CLI downloads blobs it doesn't have.
Details are in [05](05-cli-and-sync.md).

```jsonc
// GET /api/v1/machines/me/manifest  (abridged)
{
  "revision": 42,                       // increases whenever anything in the profile changes
  "profile": "personal",
  "targets": ["opencode", "claude-code", "codex", "agents"],
  "skills": [
    { "id": "swiftui-specialist", "origin": "own", "version": 7, "tree": "sha256:…" },
    { "id": "style-guide", "origin": "source", "source": "team-style" }   // sources arrive with phase 2
  ],
  "instructions": {                     // per target: fragment body hashes in render order
    "opencode": ["sha256:…", "sha256:…"],
    "claude-code": ["sha256:…", "sha256:…", "sha256:…"],
    "codex": ["sha256:…", "sha256:…"],
    "agents": ["sha256:…", "sha256:…"]
  },
  "mcp": [                              // empty in phase 1; servers arrive with phase 4
    { "name": "hub", "mode": "direct-remote", "url": "https://hub.example/mcp", "auth": "static",
      "headers": { "Authorization": { "secret": "hub-pat", "format": "Bearer {}" } } },
    { "name": "dokploy", "mode": "local-stdio", "command": ["npx", "-y", "@dokploy/mcp@1.4.2"],
      "env": { "DOKPLOY_API_KEY": { "secret": "dokploy-api-key" } } },
    { "name": "xcode", "mode": "local-stdio", "command": ["xcrun", "mcpbridge"], "platforms": ["darwin"] },
    { "name": "figma", "mode": "direct-remote", "url": "https://mcp.figma.com/mcp", "auth": "oauth" }  // each tool signs in
  ],
  "vault": { "generation": 2 },                                  // the vault key generation secrets are wrapped with
  "secrets": [ { "name": "dokploy-api-key", "version": 3 } ]   // empty in phase 1; names and versions only; ciphertext comes separately
}
```

- **`skills`**: own skills are `{ "id": slug, "origin": "own", "version": N, "tree": "sha256:…" }`,
  sorted by `id`. Source and local entries (`origin: "source" | "local"`) arrive with phase 2. Archived skills
  are left out.
- **`instructions`**: one key for each target in the profile's `targets`, even when its list is empty. Each list
  holds the `sha256:` hashes of the fragment body blobs selected for that target, in position order (then slug),
  after parent inheritance, `exclude` and pins are applied. The CLI fetches each body blob and renders the file
  as the generated header, a blank line, then the bodies separated by a blank line
  ([06](06-agent-targets.md#instructions)).
- **`mcp`** and **`secrets`** are always empty arrays in phase 1, so clients can rely on the fields being there.
  `vault` arrives with the vault, and sources add their fields in phase 2; phase 1 manifests leave them out.
- The parent's items come first: a child `include` adds an item (and replaces an inherited item of the same kind
  and ref, e.g. to change its pin), a child `exclude` removes it. A pin `{"version": N}` selects that version;
  otherwise the current version is used. A profile's parent never has a parent itself (one level).

### Target adapters

Each agent tool is an adapter in the CLI that knows its file layout. An adapter turns manifest entries into
files and config keys: skills into skill directories, instructions into an instructions file, MCP entries into
the tool's MCP config, secret references into the tool's syntax. The CLI decrypts secrets itself; the server
only ever hands it ciphertext. Adapters only touch what they own, and record
every path and key in `state.json`. The exact behaviour for each tool is in [06](06-agent-targets.md). Adding a
tool means adding an adapter. Nothing on the server changes.

### Content store

Skill trees and instruction documents are stored **by content**: each file is a blob keyed by its SHA-256, and
a tree is a small JSON list of `{path, mode, blob}`, also stored as a blob. Versions point to trees. This gives
history, deduplication and cheap rollback, and lets the CLI cache content across profiles. Blobs live in
Postgres (`bytea`). Skills are small (KBs to a few MB), so object storage isn't needed (ADR-004).

Blobs belong to one user: deduplication is per owner, every blob query filters by `owner_id`, and the same bytes
uploaded by two users are stored twice. Each user has a 1 GiB storage quota (a constant in the domain for now,
configuration later); uploads that would pass it are refused with HTTP 413 and code `quota_exceeded`. One
user's blob writes are serialized by a transaction-scoped advisory lock, so the quota check and the insert see
the same total. Storing a blob writes no event on its own; the event comes with the version that uses it.

**Canonical tree.** A tree's hash is the SHA-256 of its canonical JSON, so the CLI and the server must produce
the same bytes:

- A JSON array of objects with exactly the keys `path`, `mode`, `blob`, in that order.
- Sorted by `path` compared as raw bytes (UTF-8 byte order, Go string comparison), not by locale or Unicode
  collation.
- No whitespace anywhere (no spaces after `:` or `,`, no trailing newline).
- Strings escaped as Go's `encoding/json` does with HTML escaping off: `"` and `\` are escaped, control
  characters can't occur, `<`, `>` and `&` stay literal, and U+2028 / U+2029 are written as `\u2028` / `\u2029`.
- `mode` is `"0644"` or `"0755"`; `blob` is 64 lowercase hex characters.
- Paths are valid UTF-8, relative and clean (no leading `/` or `./`, no `.` or `..` segments, no empty segments,
  no trailing `/`), without backslashes, control characters (including NUL) or invisible format characters
  (Unicode category Cf, e.g. U+202E or zero-width spaces). Two paths may not be equal after Unicode NFC
  normalization and full case folding, because the CLI writes to case-insensitive file systems (APFS); a
  file may not also be a directory of another path under the same comparison. `SKILL.md` must be at the root.


### Events

Every mutation appends an `events` row in the same transaction (the outbox pattern used by CrossHit). Events
drive the audit log, the manifest revision bump and the SSE stream that wakes up background agents. Appending
an event also sends `pg_notify('quiver_events', <event id>)` in that transaction, so listeners hear about it
when it commits and never when it rolls back.

Background jobs are added the same way: `store.Tx.EnqueueJob` inserts a River job in the caller's transaction
(the store holds an insert-only River client, so `domain` never imports `jobs`). `internal/jobs` works them.

### What runs where

| Work | Where |
|---|---|
| Storing content, profiles, MCP definitions, ciphertext | Server |
| Sign-in (magic link mail, TOTP check), sessions, machine tokens | Server |
| Housekeeping: expiry, cleanup, blob GC, event trimming, mail | Server (River jobs) |
| Encrypting and decrypting secrets | Clients only: the CLI, or the console in the browser after unlocking ([08](08-security.md#secrets-vault)) |
| Fetching for sources, update checks | The CLI on machines |
| Running MCP servers and signing in to them | The machine and each agent tool ([06](06-agent-targets.md#mcp-servers)) |

There is no MCP gateway. An optional gateway for single-user self-hosted servers is deferred
([09](09-mcp-gateway.md)).

## Tech stack

The same stack as CrossHit, so code, tooling and deployment habits carry over.

### Server — Go

| Concern | Choice | Notes |
|---|---|---|
| Language | Go 1.27 | |
| HTTP | `net/http` + **chi** middleware | |
| API | **Huma v2** | OpenAPI 3.1 generated from code; problem+json errors |
| DB | **pgx v5**, **sqlc**, **goose** (embedded, run at startup under an advisory lock) | |
| Jobs | **River** | Expiry and cleanup, blob GC, event trimming, mail |
| Server push | SSE (`text/event-stream`) | Only for "manifest changed" and job progress |
| Crypto | `crypto/aes` GCM for server-side auth material (TOTP secrets) under per-user keys (ADR-014). The server never decrypts secrets | See [08](08-security.md) |
| Sign-in | **pquerna/otp** (TOTP), **skip2/go-qrcode** (setup QR) | Magic link + TOTP ([08](08-security.md#console-sign-in)) |
| Email | **gokit/mail** with its OpenShip driver (no SMTP, ADR-007) | Magic links and sign-in notifications. Without an API key, mail goes to the server log (development only) |
| Logging | `log/slog` JSON | |
| Testing | `testing` + real Postgres via `QUIVER_TEST_DATABASE_URL` (fresh database per test) | Same approach as CrossHit |

### CLI — Go

| Concern | Choice |
|---|---|
| Commands | **cobra** |
| API client | **oapi-codegen** from `api/openapi.yaml` |
| Vault crypto | `crypto/hpke` (RFC 9180: X25519, HKDF-SHA256, AES-256-GCM), `crypto/hkdf`, `crypto/aes` GCM, `golang.org/x/crypto/argon2` (argon2id). Shared test vectors with the console |
| Keychain | **keybase/go-keychain** on macOS (Security framework), Secret Service via **zalando/go-keyring** on Linux, file fallback with 600 permissions on headless boxes |
| Config editing | Each tool's own CLI first (`claude mcp add-json`). JSONC that keeps comments (**tailscale/hujson**). TOML: our own small table-level editor that keeps formatting for `[mcp_servers.*]` (Go has no `toml_edit` equivalent). See [06](06-agent-targets.md#editing-config-files) |
| Background agent | launchd user agent (macOS), systemd user unit (Linux), installed by `quiver agent install` |
| Distribution | GoReleaser → GitHub releases + own Homebrew tap (`zeyrie/tap/quiver`), curl install script |

### Console — React SPA

Same as CrossHit: Vite, React 19, TypeScript, TanStack Router/Query, shadcn/ui + Tailwind v4, cmdk. Markdown
editing for skills and instructions with CodeMirror 6 (raw Markdown is the right tool here: SKILL.md
frontmatter must stay exact). Embedded into `quiver-server` with `embed.FS`. Secret encryption in the browser
uses WebCrypto (X25519, HKDF, AES-GCM; HPKE built on them) and argon2id compiled to WASM, with the same test
vectors as the CLI.

## Repository layout

```
quiver/
├── cmd/
│   ├── quiver-server/      # serve, migrate, admin (create-owner, recovery, rotate-master-key, export)
│   └── quiver/             # CLI
├── internal/
│   ├── api/                # Huma handlers, one file per resource
│   ├── auth/               # magic links, TOTP, sessions, machine tokens, device approval, per-user server keys
│   ├── domain/             # business rules: profiles, skills, instructions, sources, vault and secrets (ciphertext), mcp definitions, machines
│   ├── manifest/           # resolve profile → manifest (pure functions, heavily tested)
│   ├── content/            # blobs and trees (hashing, tree building, tarball import and export)
│   ├── authkeys/           # server-side auth keys: master key → per-user key → DEK, for TOTP secrets only (ADR-014)
│   ├── vault/              # end-to-end formats: vault key, DEK wrap, HPKE seal, passphrase and recovery wraps (used by the CLI; the server only checks shapes)
│   ├── events/  jobs/  store/ (sqlc + migrations)  config/  apperr/  logging/
│   ├── server/             # composition root: wires everything, HTTP routes, /healthz, /readyz, embedded SPA
│   └── client/             # CLI-only packages
│       ├── apply/          # diff and apply engine, state.json, backups
│       ├── sources/        # sources: fetching and update checks
│       ├── targets/        # adapters: opencode, claudecode, codex, agents
│       ├── keychain/
│       └── agent/          # background agent, launchd/systemd units
├── api/openapi.yaml        # generated
├── web/                    # console SPA; web/embed.go embeds web/dist into quiver-server
├── deploy/                 # Dockerfile, Dokploy notes
└── docs/
```

Layering is the same as CrossHit: `api` / `jobs` → `domain` → `store`. `server` sits above all of
them and only assembles. Only `domain` changes data,
and every change writes `events` in the same transaction. `manifest`, `content`, `authkeys` and `vault` are pure libraries
used by `domain`. The CLI never imports `domain` or `store`. It talks to the server only through the API.
