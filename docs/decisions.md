# Architecture Decision Log

Short records of decisions and why. Newest at the bottom. New decisions start as **Proposed** and become
**Accepted** when the owner agrees.

---

### ADR-001 — Build all of it ourselves, in phases; single Go binary + Postgres
**Status:** Accepted (QVR-1, 2026-12-25)
**Context:** Existing tools each cover part of the problem: skill sync (agentsync, agentx, bjk95/agents),
secrets (Infisical), MCP gateways (Obot, ContextForge, MetaMCP). Combining them means three logins, three
places to back up, and gaps between them (e.g. MCP secrets end up in plain text anyway).
**Decision:** One `quiver-server` binary (API, console, MCP gateway, jobs) + Postgres, and one `quiver` CLI.
Delivered in phases: library and sync → sources → secrets → MCP → comfort ([01](01-vision-scope.md#phases)).
**Trade-off:** More to build, and the gateway is the hardest part. A single replica is the reference deployment
because the gateway supervises child processes.
**Rejected:** Gluing existing tools together. Infisical for secrets (another service and login for a handful of
secrets). Obot/ContextForge as the gateway (multi-tenant platforms, far larger than needed). Kept as fallbacks.
**Changed by ADR-015 (2026-12-25):** the binary no longer contains an MCP gateway or runs child processes. It
serves the API, console and housekeeping jobs only. Phases are now library and sync → sources → secrets → MCP
config → comfort.

### ADR-002 — Same stack as CrossHit
**Status:** Accepted (QVR-1, 2026-12-25)
**Decision:** Go + Huma v2 + sqlc + pgx + goose + River on the server. React SPA (Vite, TanStack, shadcn/ui)
embedded. Cobra CLI with an oapi-codegen client. Deployed with Dokploy like the other services.
**Why:** Known tooling, shared habits and code patterns, one way to deploy.

### ADR-003 — Server-resolved manifest, client-side apply through target adapters
**Status:** Accepted (QVR-1, 2026-12-25)
**Decision:** The server resolves a machine's profile into a content-addressed manifest. The CLI diffs it
against its own record of what it wrote (`state.json`) and the disk, and applies through one adapter per agent
tool.
**Why:** The server stays agnostic of tool formats, and adding a tool is a CLI-only change. A record of
everything written makes drift detection, clean removal and safe re-runs possible.
**Rejected:** Server-rendered files per tool (the server would need every tool's format and the machine's
existing config). Symlinking whole config directories to a synced folder (tools rewrite their own config files,
so this breaks).

### ADR-004 — Content-addressed blobs in Postgres
**Status:** Accepted (QVR-1, 2026-12-25)
**Decision:** Files are stored as SHA-256-keyed blobs in Postgres, trees as JSON blobs, versions point to trees.
**Why:** History and rollback come for free, identical content is stored once, and the CLI can cache by hash.
Skills are small, so Postgres is enough and backups stay a single database dump.
**Revisit if:** total blob size passes ~1 GB. Move blobs to S3-compatible storage then.

### ADR-005 — Skills placed once in `~/.agents/skills` plus a Claude Code symlink
**Status:** Accepted (QVR-1, 2026-12-25)
**Context:** OpenCode reads `~/.config/opencode/skills`, `~/.claude/skills` and `~/.agents/skills`. Codex reads
`~/.agents/skills` and lists duplicates instead of merging them. Claude Code reads only `~/.claude/skills`.
**Decision:** Each skill lives once in quiver's skill store (`~/.local/share/quiver/skills/<id>` since
ADR-016), symlinked into `~/.agents/skills` and
`~/.claude/skills`. Quiver doesn't write `~/.config/opencode/skills` or `~/.codex/skills`.
**Why:** Each tool sees each skill exactly once (OpenCode sees the same target twice and deduplicates by ID).
One copy on disk.

### ADR-006 — Additive instruction hooks instead of owning the user's instruction files
**Status:** Accepted (QVR-1, 2026-12-25)
**Decision:** OpenCode: a rendered file listed in the config's `instructions` array. Claude Code:
`~/.claude/rules/quiver.md`. Codex (no include mechanism): a marked block in `~/.codex/AGENTS.md`.
Instructions are stored as fragments that can be limited to particular tools.
**Why:** Quiver doesn't fight the user or the tools over files they own, and removing quiver leaves the user's
files intact.

### ADR-007 — Console sign-in with a magic link and a TOTP code
**Status:** Accepted (owner decision on QVR-1, 2026-12-25)
**Decision:** Sign in with an emailed magic link (confirm-button POST, 15 minutes, single use) followed by a
TOTP code from the user's password manager (Bitwarden). Every user of the server (many, ADR-014) signs in this way.
10 recovery codes for a lost TOTP, a server-side `admin login-link` and `admin reset-totp` as a last resort. Step-up
(a TOTP code within 5 minutes) for sensitive actions. The TOTP secret is encrypted with the user's server-side key
(ADR-014).
**Why:** Easy everyday sign-in with tools people already use. Two independent factors (inbox + password
manager), so a stolen inbox alone can't sign in.
**Trade-off:** Needs outgoing mail (OpenShip, as in CrossHit). TOTP can be phished in real time, unlike
passkeys. Acceptable for an invite-only console of a few users.
**Rejected:** Magic links alone (email becomes the only key to the vault). Passkeys only (owner preference for
TOTP in Bitwarden). Passwords. SMTP (OpenShip only).
**Later:** passkeys as an alternative second factor (QVR-21).

### ADR-008 — Device-approval enrollment with a key pair per machine
**Status:** Accepted (QVR-1, 2026-12-25)
**Decision:** The CLI generates an X25519 key pair (private key in the Keychain) and enrolls through a device
flow approved in the console with step-up. The machine gets a machine token (`qv_dev_`) and a separate
gateway-only token (`qv_mcp_`).
**Why:** No copying of tokens by hand. The key pair makes secret delivery end-to-end encrypted. The narrow
gateway token can sit in a file for OpenCode without exposing secrets or manifests.
**Changed by ADR-015 (2026-12-25):** no gateway token. Machines get only `qv_dev_`; the `qv_mcp_` prefix stays
reserved for the deferred single-user gateway ([09](09-mcp-gateway.md)). The key pair is now used to seal the
user's vault key to the machine ([08](08-security.md#secrets-vault)).

### ADR-009 — Envelope-encrypted vault, age-encrypted delivery, Keychain on machines
**Status:** Superseded by ADR-015 (2026-12-25), except "Keychain on machines", which stays. Kept for history.
**Changed by ADR-015 (2026-12-25):** secrets are now encrypted on clients with the user's vault key. The server
stores only ciphertext and never decrypts, so there's no server-side delivery step and no master key involved in
secrets. The Keychain (and files with 600 permissions only for OpenCode) remain the copy that counts on machines.
**Decision:** AES-256-GCM data keys for each secret version, wrapped by a master key held outside the database.
Delivery to machines as an age file encrypted to the machine's public key. On machines, the Keychain is the
copy that counts, and files with 600 permissions are written only for tools that need file references (OpenCode).
**Why:** A database dump alone reveals nothing. A stolen machine token alone reveals nothing. Revoking a
machine produces a precise list of secrets to rotate.
**Rejected:** Storing secrets in plain text in the database. Fetching secrets at runtime from every tool (the tools
don't support it). An external vault service (see ADR-001).

### ADR-010 — Own MCP gateway: per-server endpoints, upstream OAuth on the server, four server modes
**Status:** Superseded by ADR-015 (2026-12-25). Kept for history and as the starting point if the optional
single-user gateway is built ([09](09-mcp-gateway.md)).
**Changed by ADR-015 (2026-12-25):** no gateway on shared servers. MCP modes are `local-stdio` and
`direct-remote`. Each tool on each machine signs in to OAuth servers itself; static headers and env values come
from synced secrets.
**Decision:** `/mcp/<name>` per server over Streamable HTTP with the gateway token. Quiver is the OAuth client
to upstreams (manual registration → CIMD → DCR, PKCE, `resource`, `iss` checks, refresh). It also runs
stdio servers on the server. Modes: `gateway-remote`, `gateway-stdio`, `local-stdio`, `direct-remote`.
**Why:** Sign in once. Upstream tokens and MCP-only secrets never reach machines.
**Constraint:** Upstreams with client allowlists (Figma) can't go through a self-hosted gateway without
pretending to be an approved client, which we won't do. They stay `direct-remote`, with one sign-in per tool.
**Rejected:** Forwarding client tokens upstream (forbidden by the MCP security guidance). One combined
endpoint (loses per-server control in tools; may come later).

### ADR-011 — Skills from other sources
**Status:** Accepted. Kept in the project's private design notes.

### ADR-012 — Code name `quiver`
**Status:** Accepted (QVR-1, 2026-12-25)
**Decision:** Repo `quiver`, binaries `quiver-server` and `quiver`, env prefix `QUIVER_`, token prefixes
`qv_dev_`, `qv_mcp_`, `qv_pat_`. Homebrew tap formula `zeyrie/tap/quiver`.
**Why:** Short, not taken in Homebrew core or casks (checked 2026-12-25), and fits "a quiver of skills".
**Rejected:** `leech` (taken by a Homebrew cask, and sounds negative).
**Changed by ADR-015 (2026-12-25):** `qv_mcp_` is reserved for the deferred single-user gateway and not issued.

### ADR-013 — Shared Go packages come from `github.com/zeyrie/gokit`
**Status:** Accepted (owner decision, 2026-12-25)
**Context:** Crowzex grew a `pkg/` of standalone, tested libraries (ids, clock, secret, mail with OpenShip, pgtest,
clientip, ratelimit, page, humamcp, objectstore). Quiver needs most of them. Copying them would duplicate code.
**Decision:** Move them into their own public repo and module, `github.com/zeyrie/gokit`, with semver tags.
Quiver and Crowzex both import it. Changes go through PRs to gokit, reviewed by another agent, then a new tag.
Quiver-specific code (config, logging, error types, events outbox) stays in quiver. Generic pieces written for
quiver (e.g. migration running, the embedded console handler) are offered to gokit as PRs.
**Why:** One copy of each library, no app code or app dependencies pulled into other projects, and public, so
image builds need no GitHub token.
**Rejected:** Copying from CrossHit (duplication). Importing `github.com/zeyrie/crowzex/pkg/*` directly (private,
tied to Crowzex commits, pulls Crowzex's module graph). A nested module inside the Crowzex repo (still private).

### ADR-014 — Multi-user, built to public-product standards
**Status:** Accepted (owner decision, 2026-12-25)
**Context:** The owner wants to let friends use their own instance. It stays invite-only (not public), but it
must be safe as if strangers used it. This replaces "v1 has a single owner account" (01-vision-scope.md).
**Decision:**
- **Users:** many users on one server. `owner` = server admin, `member` = regular user. Accounts come from
  invites (until the invite UI exists, `admin create-user` prints a setup link). No open sign-up.
- **Isolation:** every user-owned row, including blobs, belongs to one user. Blobs are deduplicated only within
  one user, and another user's hash looks exactly like a missing one (no cross-user existence check).
- **Keys — two separate systems** *(changed by ADR-015)*:
  - **Server-side auth keys** (`internal/authkeys`, `internal/keyring`): master key (KEK) → a random 32-byte key
    per user, made with the user and stored in `user_keys` wrapped by the KEK (AES-256-GCM, with `kek_version`,
    AAD `"user-key:" + user_id` and the KEK version) → a random DEK per value, wrapped by the user key and stored
    next to the value; the value is AES-256-GCM with AAD naming its row (e.g. `"totp:" + user_id`), so nothing
    opens for another user or row. They protect only material the server must use itself: TOTP secrets and similar
    sign-in data (recovery codes and session tokens are stored as hashes), never vault secrets. Deleting a user's
    `user_keys` row makes that data unrecoverable (crypto-shredding). Rotating the KEK only rewraps user keys
    (`keyring.RewrapAll`). The KEK should move to a KMS-style file or service later.
  - **The user's vault (end-to-end):** secrets are encrypted on the user's clients with a vault key the server
    never sees ([08](08-security.md#secrets-vault)). The server stores only ciphertext and can't read secrets.
    Deleting the account deletes the ciphertext too.
  - ~~The gateway decrypts MCP sign-ins only while it uses them; the server operator can technically read
    them.~~ There are no MCP sign-ins on the server. The privacy notice says plainly what the operator **can**
    see: account details, skill content, instructions, profiles, MCP definitions, and secret metadata (names,
    sizes, which profiles use them, timestamps), but not secret values.
- **Gateway:** ~~in multi-user mode the gateway runs remote MCP servers only~~ *(changed by ADR-015)*: **no
  gateway on shared servers.** Users run stdio servers on their own machines (`local-stdio`) and each tool
  signs in to remote servers itself (`direct-remote`). A gateway may return later only as an optional feature
  of single-user self-hosted servers ([09](09-mcp-gateway.md)).
- **Limits:** per-user storage quota (1 GB to start), per-user and per-IP rate limits, per-user caps on
  machines, tokens and MCP servers.
- **Account lifecycle:** a user can export all their data and delete their account (rows deleted, user key
  destroyed, backups age out). Admins can suspend a user.
- **Self-hosting stays:** same binary, open source (licence to be chosen; AGPL-3.0 suggested). One user is just
  the smallest case.
**Why:** The data model was already multi-user (every row has an owner). Doing isolation, keys and quotas now
costs little; adding them after friends have data would mean migrating secrets and blobs.
**Rejected:** ~~Zero-knowledge vault (the gateway must act for machines that are offline, so it needs the
sign-ins).~~ *(Reversed by ADR-015: with no gateway, nothing on the server needs secrets, so the vault is now
end-to-end encrypted.)* Running strangers' stdio servers on the server. Cross-user blob deduplication (leaks
whether someone has a file, and complicates quotas and deletion).
**Changed by ADR-015 (2026-12-25):** the keys, gateway and privacy points above.

### ADR-015 — The server only stores
**Status:** Accepted (owner decision, 2026-12-25)
**Context:** With many users (ADR-014), the gateway design would have the server hold every user's live MCP
sign-ins, carry all their tool traffic, run their processes and fetch URLs they typed in. That makes one server
a high-value target and a single point of failure for every machine, and lets its operator see what friends'
agents do. Load was not the problem.
**Decision:**
- **The server only stores.** It keeps skill content, instructions, profiles, MCP definitions and encrypted
  secrets for machines to fetch. What runs on it: the API and console, sign-in (magic link mail
  via OpenShip, TOTP check) and housekeeping jobs (expiry, cleanup, blob GC, event trimming, mail). It never
  executes or fetches anything a user supplied. Its only outbound connection is the mail API.
- **No MCP gateway on shared servers.** MCP modes are `local-stdio` and `direct-remote`. Static headers and env
  values come from synced secrets on the machine. Each tool on each machine signs in to OAuth MCP servers itself
  (`quiver mcp login` starts each tool's own login). No `/mcp/*` or `/oauth/*` routes and no `qv_mcp_` tokens
  (the prefix is reserved). A gateway may return later as an **optional feature for single-user self-hosted
  servers only**, where the only person at risk is the operator ([09](09-mcp-gateway.md)).
- **Machines fetch for sources.** The CLI does any fetching; the server never fetches anything a user
  supplied. Update checks happen when a machine syncs.
- **End-to-end encrypted secrets.** Secrets are encrypted and decrypted only on the user's clients (the CLI, or
  the console in the browser after unlocking). The server stores ciphertext and wrapped keys. Scheme
  ([08](08-security.md#secrets-vault)):
  - A random 32-byte **vault key** per user, made on their first machine or in the console's browser.
  - Each secret version has a random **DEK**; the value is encrypted with AES-256-GCM, and the DEK is wrapped
    with a key derived from the vault key (HKDF-SHA256, AES-256-GCM).
  - The vault key reaches a new machine **both** ways: (a) a trusted, unlocked client **seals** it to the new
    machine's X25519 public key (HPKE, RFC 9180) after the user compares key fingerprints; (b) the user enters
    the **passphrase**: the vault key is also stored wrapped by an argon2id-derived key. A printed **recovery
    key** wraps it a third way. Losing all trusted machines, the passphrase and the recovery key loses the
    secrets. Nobody, including the server admin, can get them back.
- **Two key systems, kept apart.** The server-side per-user key (ADR-014, under the master key) protects only
  sign-in material the server must use itself (TOTP secrets). The vault key protects secrets and never reaches
  the server.
**Why (no gateway):**
- Single point of failure: with the server down, MCP tools would stop on every machine of every user.
- A breach would expose live, usable sign-ins for every user, not just encrypted data.
- All tool traffic and its data would pass through the operator's server, which is a privacy problem once friends
  use it.
- Upstream URLs typed in by users make the server fetch arbitrary addresses (SSRF) on a host that sits next to
  internal services.
- Limited coverage anyway: vendors such as Figma only allow allowlisted OAuth clients, so they stay
  `direct-remote`.
- One shared egress IP for everyone hits vendor rate limits.
- Ongoing upkeep as the MCP authorization spec keeps changing.
**Why (sources on machines):** the same SSRF and execution concerns, no `git` in the server image, and
credentials for private repositories never reach the server.
**Why (end-to-end secrets):** with no gateway, nothing on the server needs secret values, so it shouldn't be able
to read them. A database or backup leak, read access to the host, or a curious operator reveals no secret
values, and losing the master key no longer loses secrets.
**Cost accepted:**
- More sign-ins: once per tool per machine for OAuth MCP servers. API-key servers are unaffected, since keys sync.
- Revoking a machine doesn't end its vendor sessions at once; the user signs it out at the vendor.
- No central log of MCP tool calls.
- Forgetting the passphrase and losing the recovery key and every trusted machine loses the secrets.
- Source updates are noticed only when a machine syncs.
- Every trusted machine holds the whole vault key, so grants limit what the server **sends** a machine, not what
  it could decrypt.
- End-to-end encryption protects against a passive breach (database, backups, read access, the operator reading
  the database). It doesn't protect against an operator who changes the server: they could serve a console that
  captures the passphrase, or present their own key as a "new machine". Fingerprint checks on approval and
  CLI-only use reduce this. The privacy notice says it plainly.
**Rejected:**
- Keeping the gateway for remote servers only: it still holds live sign-ins and sees all traffic.
- A server-readable vault with stricter operations: the operator could still read every secret.
- The server fetching git behind an egress allowlist: still a fetcher of user input on the server.
- Vault key only on machines (no passphrase): losing your machines would lose your secrets. Passphrase only (no
  machine approval): every new machine would depend on one passphrase that a leaked database lets attackers guess
  offline. The owner chose both.
- `age` for sealing: its ChaCha20-Poly1305 and scrypt aren't in WebCrypto, so the console couldn't use it without
  extra crypto code. HPKE with X25519, HKDF-SHA256 and AES-256-GCM is a standard that both Go and the browser
  support.
**Settled (owner, 2026-12-25), formerly open questions:**
1. Passphrase: generated, six diceware words. Final argon2id parameters are set after measuring the console's
   WASM implementation in Safari, Chrome and Firefox (QVR-16).
2. and 3. Sources: settled in the project's private design notes.
4. A per-user "CLI-only vault" switch (no unlocking in the browser) comes later; not in v1.
5. Account export includes the encrypted vault (ciphertext and the passphrase-wrapped key), so an export can
   restore secrets; it reveals nothing without the passphrase or recovery key.
6. Every trusted machine holds the whole vault key for now; a narrower per-machine scope may come later.
7. The single-user gateway stays deferred ([09](09-mcp-gateway.md)).
8. Skills and instructions are not end-to-end encrypted in v1: the server (and its storage provider) can read
   them, so it can validate them and show names and descriptions. The privacy notice says so (QVR-27).

### ADR-016 — XDG base directories for the CLI's files instead of `~/.quiver`
**Status:** Accepted (owner decision, 2026-12-25; QVR-35)
**Context:** The CLI kept everything in one `~/.quiver` directory: config, the skill store, state, backups of
the user's files, the keychain's file fallback, secret files and caches. People keep `~/.config` (and sometimes
all of their home) in dotfiles repositories, and tools that sync config expect to find config there and
nothing else. Machine state, backups and secrets in a synced or committed directory would leak or clash
between machines.
**Decision:** Quiver's files follow the XDG base directories, on macOS too (not `~/Library/Application
Support`, so not Go's `os.UserConfigDir`) ([05](05-cli-and-sync.md#files-on-the-machine)):
- **config** `$XDG_CONFIG_HOME/quiver` (default `~/.config/quiver`): `config.toml` only.
- **data** `$XDG_DATA_HOME/quiver` (default `~/.local/share/quiver`): `skills/<id>/` (the store agent tools
  symlink to), `rendered/`, `secrets/` (700), `work/` (`skill edit` working copies: they can hold unpublished
  edits, so they aren't cache; owner decision after review).
- **state** `$XDG_STATE_HOME/quiver` (default `~/.local/state/quiver`, 700): `state.json`, `manifest.json`,
  `sync.lock`, `backups/<timestamp>/`, `keyring/` (the keychain's file fallback: machine-specific, so never in
  config or data), `logs/`.
- **cache** `$XDG_CACHE_HOME/quiver` (default `~/.cache/quiver`): the blob store and source working copies;
  anything safe to delete.
- XDG values that are empty or relative are ignored (XDG spec), with a warning on stderr. **`QUIVER_HOME`
  overrides all four**: one directory with the same relative layout, for tests and trials. Quiver writes a
  `.quiver-home` marker (600) into a `QUIVER_HOME` it creates or finds empty, before anything else, and from
  then on uses only an empty `QUIVER_HOME` or one holding a complete marker (`quiver-home N: …\n`, `N > 0`) as
  a regular file. The marker is written atomically (temp file, fsync, hard link, which fails if one exists),
  so it's never seen partial and concurrent runs agree; an empty or partial marker is refused, never recovered.
  Names that look like quiver's (`config.toml`, `secrets/`, `state.json`) prove nothing, so they're never
  accepted (review findings: quiver would have deleted or overwritten the user's files, also behind an empty
  or one-byte marker). The XDG directories end in `/quiver`
  and need no marker.
- None of the directories may be the home or contain it, compared as real directories (symlinks, letter case,
  `/var` vs `/private/var`).
- When OpenCode's config resolves outside `$HOME`, `status` notes it and `sync` and `unenroll` warn on stderr: a fake `HOME`
  with the real `XDG_CONFIG_HOME` would otherwise write the real OpenCode config.
- Agent tools that follow XDG keep following it: the OpenCode adapter uses `$XDG_CONFIG_HOME/opencode` when
  `XDG_CONFIG_HOME` is absolute ([06](06-agent-targets.md)), read from the same environment as quiver's layout.
- `internal/client/paths` is the only place these paths are built; `quiver status` prints them.
- No migration from `~/.quiver`: no release ever used it.
- The test sandbox (`clienttest`) sets or unsets `QUIVER_HOME` and every `XDG_*_HOME`, and its guard refuses
  writes to, and checks for changes in, the real home and the real quiver directories wherever the
  developer's own XDG variables point.
**Why:** config can be shared through dotfiles without carrying a machine's credentials, state or backups;
caches can be deleted without losing anything; and it's where users of Linux, and of most CLI tools on macOS,
look first.
**Trade-off:** four directories to find instead of one (`quiver status` lists them), and they may be on
different filesystems, so nothing may rename across them (atomic writes stage in the destination directory;
backups are copies).

### ADR-017 — `quiver import` writes through a machine grant and retires what it imported

**Status:** accepted (QVR-10, owner decisions of 2026-12-25).
**Context:** `quiver import` uploads a machine's skills and instructions to the library and moves the machine to a
new profile. Machine tokens are read-only towards the library ([08](08-security.md#tokens)), and personal access
tokens didn't exist yet. After the upload, the original instruction files (`~/.claude/CLAUDE.md`, OpenCode's own
`AGENTS.md`, Codex's `AGENTS.md`) would be read next to quiver's rendered copies, so each tool would see its
instructions twice; the adapters never touch those files.
**Decision:**
- **Machine grants** ([04](04-api.md#machine-grants)): the machine asks with its own token; the owner approves in
  the console with TOTP step-up after checking the code, machine and profile (as with enrollment); the machine picks
  up a `qv_pat_` token once. Scope `library:import` (import-only, enforced in the guard and the domain): library
  reads; adding blobs, skills and instruction fragments; new versions only of skills no other profile uses (directly
  or by inheritance); creating the named profile (no parent) and replacing **its** items; moving **only that machine
  to only that profile**. The profile must be new or created by an earlier grant of the same machine
  (`profiles.created_by_machine`, migration 00007; a grant for any other existing profile is 409 `profile_exists`).
  Nothing that changes or removes what exists, or what machines on other profiles get (owner decisions after review,
  2026-12-25: `library:write` let a grant rename or empty other profiles; then a grant naming an existing profile
  could empty it, and a new version of a shared skill reached every machine using it). One
  hour; held in the CLI's memory only; revoked by the CLI when import ends; `401 token_expired` afterwards (never
  `machine_revoked`). A machine has at most one open grant. This is the "short-lived token issued to the CLI after
  the owner approves" docs/04 anticipated, and the first personal access token the guard accepts.
- **ADR-015 holds:** the server only stores. The CLI reads the machine, splits and compares locally and sends
  content through the public library API; the grant adds no server-side fetching or running. Moving the machine is
  the existing `PATCH /machines/{id}`, narrowed for the token (QVR-5's machine endpoints stay read-only: a machine
  token still can't move itself).
- **Retirement** (kept after review, owner decision 2026-12-25, over a one-line pointer file): the switch-over after
  import backs up and removes the instruction files and skill copies (in directories quiver doesn't link into)
  that import took over (Codex's `AGENTS.md` keeps only quiver's block). Order: apply quiver's files first; retire
  only entries whose replacing target applied without errors; then plan and apply again (the OpenCode
  placeholder). Each path is checked (unchanged since the import, and for instructions, **quiver's rendering for
  that tool is exactly the file** below the header), copied into the backups and the restore record, then renamed
  aside, checked again and removed; otherwise it's put back. A crash after the rename is finished (or undone) by the
  next sync, which looks for renamed copies whatever is at the path (its apply may already have written Codex's
  block-only `AGENTS.md`). Backups and restore-record copies are private (600, directories 700), with the
  originals' permissions recorded and restored. Only with the
  adopt confirmation, which import gives only for its own paths. Kept ones are reported once with a duplicates
  warning and leave the pending takeover. Every original retired or adopted is kept in a lasting **restore
  record** (`originals.json` in the state directory) that `quiver unenroll --restore` puts back. The adapters
  themselves still never touch those files.
- **Re-import** into a profile import created replaces the fragments an earlier run put there for the tools it
  imports again (copies limited to the other tools keep their text), so each tool's fragments are its file again.
  The journal (`import.json`) is bound to the server, account and machine.
- **Byte-identical instructions:** each tool reads quiver's header line, a blank line and exactly its old file
  ([05](05-cli-and-sync.md#import-first-run-on-an-existing-machine)); splits are made only where the renderer can
  reproduce the file.
**Why:** a stolen machine token alone still can't write; the owner sees exactly what's asked; import loses nothing
(every original is backed up) and changes nothing a tool reads beyond the header.
**Trade-off:** one more approval step during import; one more table (`machine_grants`); the switch-over removes files
the adapters don't own, which the docs call out ([06](06-agent-targets.md#instructions)).
