# 05 — CLI and sync

The `quiver` CLI is one Go binary for macOS (arm64, amd64) and Linux (amd64, arm64). It is the only thing that
writes to a machine. The background agent is the same binary running `quiver agent run`.

## Commands

```
quiver enroll <server-url> [--label L] [--profile P]   enroll this machine (device approval in the console)
quiver sync [--dry-run] [--target T] [--yes] [--adopt] fetch the manifest and apply it
quiver status                                          server, account, profile, revision, last sync, pending changes
quiver doctor [--json] [--fix]                         find drift and problems (see below); exit code 0 = clean, 1 = drift, 2 = error
quiver diff                                            what sync would change, as a unified diff
quiver import [--dry-run]                              first run: adopt what's already on this machine (see below)

quiver skill list | show <id> | edit <id> | push <dir> [--message M] | pull <id> <dir>
quiver instructions edit [<fragment>] | render [--target T]
quiver vault init                                      first client: create the vault key, choose a passphrase, print the recovery key
quiver vault status                                    generation, this machine's fingerprint, whether it holds the key, waiting machines
quiver vault unlock [--recovery-key]                   get the vault key on this machine with the passphrase (or the recovery key)
quiver vault approve [<machine>]                       seal the vault key to a waiting machine after comparing its fingerprint
quiver vault rotate                                    new vault key: rewrap every DEK, reseal to all machines, new recovery key
quiver vault passphrase | recovery-key                 change the passphrase / issue a new recovery key
quiver secret list | get <name> | set <name> [--from-stdin] | env [--profile]   (encrypted on this machine; writing needs owner approval)
quiver run [--] <command…>                             run a command with the granted secrets as env vars (no files)
quiver mcp list | test <name> | login <name>           test: check the server from this machine; login: start each tool's own OAuth login
quiver mcp headers <name>                              helper for Claude Code / Codex: prints a server's static headers, values from the Keychain
quiver source list | check [<slug>] | pin <slug> <rev>  sources (phase 2)

quiver agent install | uninstall | run | status        background agent (launchd / systemd user unit)
quiver backup list | restore <id>                      restore files quiver replaced (local backups)
quiver unenroll [--keep-files]                         remove the machine token, the Keychain items and (by default) everything quiver wrote
quiver self-update
```

Every command that changes files supports `--dry-run`. Commands print what they do in plain sentences. `--json`
is there for scripts and agents.

`sync` shows the plan and asks before applying; `--yes` skips the question (and is required when there's no
terminal). Replacing a file that exists but that quiver doesn't manage yet (*adopt*, below) needs its own
confirmation: a second question in a terminal, or `--adopt`. `--yes` alone never adopts; those items are
skipped and reported. `--target T` limits the plan to one target: other targets' items are neither written
nor removed.

## Enrollment

Device flow, modelled on OAuth 2.0 Device Authorization (RFC 8628):

1. The CLI generates an X25519 key pair and stores the private key in the Keychain (`service=quiver`,
   `account=machine-key`, accessible only after first unlock, not synced to iCloud).
2. `POST /api/v1/enroll` with the public key, platform and hostname → `user_code` (8 consonants, e.g. `KXQM-BTRD`) and a URL.
3. The CLI prints the code and opens `https://<server>/auth/device?code=KXQM-BTRD` in the browser if it can.
4. The user signs in to the console (magic link + TOTP) and the page claims the code (or they type it in), so
   the request becomes theirs. The page drops `?code=` from the address bar at once; if they weren't signed in, it
   keeps the code in the browser's local storage for at most 10 minutes and returns to it after sign-in. It shows
   the code large, with "Only approve if you ran `quiver enroll` yourself just now, and the code matches your
   terminal" (RFC 8628 §5.4). They check the code, the hostname, the platform, the IP and the key fingerprint,
   pick one of their profiles (the CLI's `--profile` is only preselected when it is one of theirs) and a label,
   and approve or deny. Approval needs a TOTP code (step-up).
5. The CLI's next poll returns the machine token (`qv_dev_…`), once; the server keeps only its hash. The answer also
   names the account, and the CLI prints "Enrolled into <user>'s account on <server>." (`config.toml` keeps the
   username as `account`, so `quiver status` shows it without asking the server). The token goes into the
   Keychain. `config.toml` (`~/.config/quiver/config.toml`) gets the server URL and machine ID, never the token.
6. **Vault key** (if the user has a vault): the CLI asks for it and prints its fingerprint, then offers both
   ways ([08](08-security.md#a-new-machine-gets-the-vault-key)):
   ```
   This machine needs your vault key to use secrets. Fingerprint: KQ7M-D2XR-9TBF-4WNA
   On a trusted machine run `quiver vault approve` (or approve in the unlocked console), or
   press Enter to type your vault passphrase here instead.
   ```
   It waits for the seal (SSE wake-up, polling as a fallback) or takes the passphrase. Skipping is fine:
   everything except secrets syncs, and `doctor` reports the missing key. If the console was unlocked while
   approving the enrollment, the seal is already there and this step is silent.
7. The CLI runs `quiver import --dry-run` if the machine already has agent config, otherwise `quiver sync`. On
   the user's first machine, import offers `quiver vault init`.
   (Until `import` exists, it prints the next step, `quiver sync --dry-run`, instead.)

Requests expire after 10 minutes (approval leaves at least one more minute to pick up the token). The console
shows the requesting IP and hostname, so a stray enrollment is easy to spot.

What the CLI expects from the enrollment endpoints ([04](04-api.md#machines-and-enrollment)), RFC 8628 style:
`public_key` is standard base64 of the 32 raw bytes. The enroll answer may add `expires_in` (seconds, default
600) and `verification_uri_complete`; without the latter the CLI opens `verification_uri?code=<user_code>`.
It opens the browser only in a terminal, only for a page on the server's own origin, and never with
`--no-browser`. Polls wait `interval` seconds (default 5). Poll answers: `428` or problem code
`authorization_pending` → keep polling; `slow_down` (or `429`) → poll 5 s less often; `expired_token` (or
`410`) → expired; `access_denied` → denied; `conflict_retry` (409) → keep polling. If the key pair can't be enrolled, it's deleted again. The server
URL must be `https` (plain `http` only for loopback addresses, for development).

## The manifest

`GET /api/v1/machines/me/manifest` returns the resolved desired state for the machine's profile
([02](02-architecture.md#desired-state--manifest--apply)). The response has an `ETag` (the profile revision).
The background agent polls with `If-None-Match` every 15 minutes and also listens on the SSE stream, so a
change in the console reaches machines within seconds when they're online.

The CLI keeps the last manifest with its ETag in `manifest.json` (in the state directory) and sends
`If-None-Match` on every sync. When the server can't be reached at all, `sync` applies the cached manifest (with
the blobs already in `~/.cache/quiver/store/`), says so, and skips the report. Blob downloads are checked against their SHA-256 before
they're stored, and cached blobs are checked again when read.

## Which targets run

A target runs when the profile lists it in `targets` and the tool is installed on the machine. Installation is
detected from the tool's files or binary on `PATH` (the exact rule for each tool is in
[06](06-agent-targets.md#which-targets-run)). `~/.agents` also runs whenever OpenCode or Codex runs; the skill
store always runs.

`config.toml` can override detection:

```toml
[targets]
enable  = ["codex"]    # run even when not detected (still has to be in the profile's targets)
disable = ["opencode"] # never run, even when installed and in the profile
```

`disable` wins over `enable`. A target that stops running has what quiver wrote for it removed like any item
no longer desired (backed up first). `quiver status` lists each target with whether it runs and why (installed
and in the profile, implied by OpenCode/Codex, enabled or disabled in `config.toml`, not installed).

## Applying: how `sync` works

```
fetch manifest ─► check due sources ─► fetch missing blobs ─► fetch ciphertext (if changed),
decrypt locally ─► plan ─► show plan ─► apply ─► report
```

**Sources.** Each source that is due for a check (or "check now" was requested in the console) is checked by
the CLI on this machine. A failed check is reported and never blocks the rest of the sync.

**Secrets.** If the manifest's secret versions or vault generation changed, the CLI downloads the ciphertext
granted to it, decrypts it with the vault key from the Keychain, and stores the values in the Keychain. If the
generation is newer than the key it holds, it first fetches its new seal. Without a vault key, secret items are
skipped and reported.

**Plan.** For every target that runs (in the profile and installed, or overridden in `config.toml`; see
above), the adapter produces a list of *desired items*: a file with content, a symlink, a key in a config
file, a Keychain item. The engine compares each one with two things:

- `state.json` (in `~/.local/state/quiver`): what quiver wrote last time (path, kind, content hash, config key
  path).
- The real disk: what's there now.

| Disk vs last applied | Desired vs last applied | Action |
|---|---|---|
| disk already equals desired | any | nothing on disk; record it in `state.json` if it isn't recorded yet (this is what makes a re-run after an interrupted sync safe) |
| same | same | nothing |
| same | changed | update |
| missing | any | create (log that it was deleted outside quiver) |
| **changed** (local edit) | same | **local drift**: keep the local edit and report it. `doctor` offers *push it* (it becomes a new version), *discard it* (restore the managed content), or *ignore it* |
| **changed** | changed | **conflict**: back up the local file, apply the desired content, report it |
| not managed yet, file exists | new item | **adopt**: back it up, replace it, record it (first sync only after `import`, otherwise ask) |
| managed, no longer desired | — | remove (back up first). If something else replaced it (a real directory where quiver's symlink was, or a link pointing somewhere else), quiver lets go of it instead. A directory is removed only when empty |

**Apply.** The engine writes atomically (temp file + rename) and edits config files by key, keeping the
user's other keys, comments and formatting ([06](06-agent-targets.md#editing-config-files)). Every replaced
or removed file goes to `~/.local/state/quiver/backups/<timestamp>/` first. Backups are kept for 30 days or the
last 20 syncs, whichever is more. `state.json` is updated only after an item is applied, so an interrupted sync can safely run again.

Engine details (`internal/client/apply`):

- **Item kinds** adapters return: `File` (content + permissions), `Symlink`, `Dir`, `ManagedBlock` (the
  lines between a begin and an end marker; the rest of the file is the user's; a missing block is appended, a
  missing file created; a body that contains a marker line is refused) and `ConfigEdit` (one key, edited by a
  pluggable editor per format). A file's hash covers its permissions, so a permission change is an update. A
  file's content can be named by a cached blob instead of held in memory; it's read when the file is written.
- **Directories:** a `Dir` that already exists is used as it is: quiver records that it didn't create it,
  never changes its permissions and never removes it. Directories quiver created get their permissions set
  at the end of the apply (so a read-only skill directory is filled first) and are removed only when empty.
  Directories in the skill store `~/.local/share/quiver/skills/` always count as quiver's, even if they were
  there before (a lost `state.json`, a crash between creating and recording them). Parent directories the
  engine creates implicitly for other items, without a `Dir` item, are never recorded and are left behind when those items
  are removed; an adapter that wants a directory cleaned up must emit a `Dir` item for it.
- **Changing kind:** when an item changes kind (a file becomes a directory), "disk vs last applied" compares
  the disk with what quiver wrote before, so an untouched file becomes an update (backed up), not a conflict.
- **Unknown targets:** items in `state.json` from a target this CLI doesn't know (an older or newer version
  wrote them) are reported as left alone and stay recorded; nothing is removed.
- **Where it may write:** each target declares root directories. Items outside them are refused, and so is
  any existing symlinked directory under a root that leads outside it. The item's own path is never followed:
  a symlink there is replaced (backed up), not written through. Managed blocks and config keys are never
  edited through a symlinked file.
- **Re-read before write:** every item is looked at again just before it's written (for blocks and config
  keys, the whole file). If it changed since planning (say, while the confirmation prompt was open), the item
  is planned again, up to 3 times, then given up. So an edit made meanwhile becomes drift (kept) or a conflict
  (backed up), and a file that appeared meanwhile becomes an adopt, which needs confirmation. Confirming
  adopts covers only the items that were listed when the user confirmed; one that becomes an adopt during
  the apply is skipped and reported.
- **Backups:** everything that's modified, replaced or removed (updates included) is copied first, under its
  path relative to home (symlinks stay symlinks), with an `index.json`, and flushed to disk before the
  original is touched. Backup directories are named by UTC time with a zero-padded suffix when two land in the
  same second (`20261225T120000Z`, `20261225T120000Z-002`), so they sort in time order. Quiver's own
  rebuildable areas, the skill store (`~/.local/share/quiver/skills/`) and the blob cache
  (`~/.cache/quiver/store/`), aren't backed up and need no adopt confirmation; nothing else in quiver's
  directories gets those exemptions.
- **state.json** is written (rename, no fsync) after every item and flushed at the end. The revision counts as
  applied only when no item failed. A lock file (`sync.lock` in the state directory) keeps a manual sync and the
  background agent from running at once.
- **Skill store:** a built-in `store` target turns each skill tree into `Dir`/`File` items under
  `~/.local/share/quiver/skills/<id>/`, so the store gets the same planning, drift detection and removal as
  everything else. The agent adapters link to it: `agents` owns `~/.agents/skills/<id>`, `claude-code` owns
  `~/.claude/skills/<id>`.
- **Config files:** each file format has a config editor, found by name; two targets offering editors with
  the same name are refused. Every edit is checked to still parse before it's written; one that doesn't is an
  error for the item and nothing is written. When quiver's last key goes, a file quiver created is removed
  only if nothing at all is left in it (no keys, no comments); otherwise the format's empty document (`{}`)
  stays. A file quiver didn't create is never emptied to zero bytes.
- **Target errors:** an adapter can mark an item as an error when its desired state can't be applied (Codex's
  32 KiB `AGENTS.md` limit, say). The item is shown with the error, nothing is written for it, and the
  revision isn't recorded as applied.

**Report.** `POST /api/v1/machines/me/report` sends the applied revision, a drift summary and the list of
skills found on disk that quiver doesn't manage. The console uses it for the machine view and for "unmanaged
skills on this machine: import?".

The report's `doctor` object carries `drift`, `conflicts`, `skipped` (adopt not confirmed) and `errors`, each a
list of `{target, kind, path, key_path, message}` with paths shortened to `~/…`. `local_skills` stays empty until
the agent adapters (QVR-9) scan for unmanaged skills.

**Revoked machine.** When any machine request gets `401` with code `machine_revoked`, the CLI deletes every
keychain item under service `quiver`, the secrets directory, the cached manifest and the machine ID in
`config.toml` (so the machine counts as not enrolled), runs the revocation hooks (for later cleanup such as managed MCP entries),
and tells the user. Files written for agent tools stay; they hold no secrets.

**Unenroll** backs up and removes everything in `state.json` (unless `--keep-files`), then deletes the keychain
items, `secrets/`, `config.toml` and the cached manifest. It doesn't contact the server (there's no endpoint
for that), so it tells the user to revoke the machine in the console too.

**Talking to the server.** The CLI never follows redirects (the request carries the machine token); a 3xx is
reported as a wrong server URL. `429 too_many_requests` is retried: after `Retry-After` (capped at 30 s) or
with exponential backoff and jitter, at most 5 attempts in all (enrollment polls excepted: there 429 means
"slow down"). A sync waits at most 2 minutes on retries in total, across all its requests; after that, a 429
fails at once with a message to try again in a few minutes. At most 2 uploads run at once, matching the server's per-user limit. A single blob larger than
5 MiB, the server's limit for one file, is refused.

**Where quiver lives.** In the XDG directories or one `QUIVER_HOME` ([Files on the
machine](#files-on-the-machine)); none of them can be the home directory or contain it.
`enroll` refuses when the machine is enrolled (even with the token missing) or a machine key is already in
the keychain; `unenroll` first. A macOS build without cgo can't reach the Keychain and refuses to start unless
`QUIVER_KEYCHAIN=file` is set explicitly.

## Skills on disk

Quiver keeps every skill it installs in its own store: `~/.local/share/quiver/skills/<id>/` (a real directory
built from the manifest tree, read-only by default). Agent tools get a **symlink** to it, not a copy: `~/.agents/skills/<id>`
(read by OpenCode and Codex) and `~/.claude/skills/<id>` (Claude Code). So all tools on the machine share one copy
([06](06-agent-targets.md#skills)). A target that doesn't follow symlinks would get a copy instead. None of the
current ones need that.

Skills that another tool or app installs are never copied into the store. Quiver links to wherever they live,
and `doctor` checks that the target exists.

**Editing a skill locally.** The store copy is read-only, so agents and editors fail loudly instead of drifting
quietly. To edit, run `quiver skill edit <id>`: it opens a working copy in `~/.local/share/quiver/work/<id>/`, and
`quiver skill push` publishes it as a new version (then every machine gets it). Optionally, a profile setting
`editable: true` makes the store copies writable and treats edits as local drift (see the table above), for
people who let agents improve skills in place.

## Doctor

`quiver doctor` checks, and with `--fix` repairs where it safely can:

- Server reachable, machine token valid, machine not revoked, CLI version supported.
- Every managed file and link matches the manifest. Lists local drift and conflicts.
- No **duplicate skill IDs** across the directories each tool reads (e.g. the same ID both in
  `~/.claude/skills` and `~/.config/opencode/skills`, with different content).
- Unmanaged skills, and whether they match a known source (then suggests adopting them).
- Secrets: present in the Keychain, files at 600 permissions, the referenced files exist, and no plain-text
  secret found in any agent config file (pattern scan for known token prefixes and high-entropy values in key
  or token fields).
- Vault: this machine holds the vault key at the current generation, and every secret its manifest needs
  decrypts.
- MCP: local stdio commands exist on PATH; remote servers answer (no credentials are sent for the check);
  OAuth servers are signed in, where the tool can tell us (e.g. `claude mcp list`).
- Sources: the last check for each source in the profile succeeded.
- Tool versions (OpenCode, Claude Code, Codex) and known compatibility notes from the manifest.

## Import (first run on an existing machine)

`quiver import` adopts an existing setup so nothing gets lost:

1. Scans every known skill directory, the global instructions files and the agent configs.
2. Groups the skills: identical copies across directories → one skill; same ID with different content → asks
   which one is canonical (shows a diff). Symlinks to skills that another tool or app installed become
   `installer` or `local` entries, not copies.
3. Splits the global instructions into fragments at top-level headings (the owner can merge or rename them in the
   console later). When `CLAUDE.md` and `AGENTS.md` differ, it keeps both as fragments limited to their tool.
4. Finds MCP server definitions. Inline secrets (API keys, bearer headers) are encrypted on this machine and
   moved into the vault (set up first if needed), and the config is rewritten to use a reference. The user is
   told which secrets were found in plain text, so they can rotate them. Each server becomes `local-stdio` or
   `direct-remote`.
5. Shows the full plan and uploads it after confirmation. Then `sync` replaces the local files with the
   managed ones (backups kept).

## Files on the machine

Quiver's files follow the XDG base directories ([ADR-016](decisions.md)), **on macOS too** (not
`~/Library/Application Support`). People keep `~/.config` in dotfiles repositories, so only `config.toml` lives
there: machine state, backups, credentials and secrets never do.

| Kind | Default | Override | Contents |
|---|---|---|---|
| config | `~/.config/quiver` | `XDG_CONFIG_HOME` | `config.toml` |
| data | `~/.local/share/quiver` | `XDG_DATA_HOME` | `skills/<id>/` (the store agent tools link to), `rendered/`, `secrets/`, `work/` |
| state | `~/.local/state/quiver` | `XDG_STATE_HOME` | `state.json`, `manifest.json`, `sync.lock`, `backups/<timestamp>/`, `keyring/`, `logs/` |
| cache | `~/.cache/quiver` | `XDG_CACHE_HOME` | `store/` (blob cache), `sources/`: anything safe to delete |

- An XDG variable set to an absolute path moves that kind to `$XDG_…_HOME/quiver`. Empty or relative values
  (including a `~` the shell didn't expand) are ignored, as the XDG spec says; the CLI prints a one-line
  warning on stderr for each ignored value, once per run (never in `--json` output).
- **`QUIVER_HOME` overrides all four:** everything then lives in that one directory, with the same names
  (`$QUIVER_HOME/config.toml`, `$QUIVER_HOME/skills/`, `$QUIVER_HOME/state.json`, …). It's for tests and
  trials. It must be absolute and, like every quiver directory, can't be the home directory or contain it.
  That check compares real directories, not path text: a symlink to the home, a different letter case on a
  case-insensitive file system, or `/var` vs `/private/var` is still the home.
- **`QUIVER_HOME` carries a marker file, `.quiver-home`** (600): one complete line, `quiver-home N: …` with
  a format version `N > 0`, ending in a newline. Before anything else is created in it, quiver writes the
  marker when it creates `QUIVER_HOME` or finds it empty. The write is atomic: the full content goes to
  `.quiver-home.tmp-<random>` (600, fsynced), which is hard-linked to `.quiver-home`; the link fails if a marker
  exists, so concurrent runs agree (one links it, the others find it complete), and the temp file is always
  removed. `.quiver-home.tmp-*` entries don't make a directory non-empty, and stale ones (regular files) are
  removed once a claim succeeds.
- From then on quiver uses (and makes 700) only a `QUIVER_HOME` that is empty or holds a complete marker as a
  regular file. Everything else is refused with an error asking for a new or empty directory, and nothing in
  it is created, changed or removed: a directory with files named like quiver's (`config.toml`, `secrets/`,
  `state.json`), a marker that's a symlink, and an empty, partial or foreign marker ("the .quiver-home marker
  is incomplete or not quiver's; if quiver made this directory, delete the marker or the directory"). There's
  no recovery of partial markers: quiver never leaves one. The XDG directories always end in `/quiver` and
  need no marker.
- A file (or a dangling symlink) where one of quiver's directories should be is an error, never replaced. A
  symlink to a directory is fine (e.g. `~/.config/quiver` linked into a dotfiles repository).
- `quiver status` prints the four directories and whether `QUIVER_HOME` is in effect (`--json`: `locations`
  and `quiver_home`).
- When OpenCode's config directory ([06](06-agent-targets.md#summary)) resolves outside `$HOME`, `status` adds a
  note and `sync` prints a one-line warning on stderr (not in `--json`; `status --json` has
  `opencode_config_dir` and `opencode_config_outside_home`); `unenroll` warns the same way as `sync`. A fake
  `HOME` with the real `XDG_CONFIG_HOME` looks like this, and would make quiver write the real OpenCode config.
- Permissions: quiver creates the config and state directories 700, and `secrets/`, `backups/`, `keyring/` and
  `logs/` 700 (the state directory, `secrets/`, `backups/` and `logs/` are tightened when they exist with looser
  permissions); private files are 600. With `QUIVER_HOME`, that one directory is 700. XDG base directories
  quiver has to create (`~/.local/state`, …) are made 700, as the XDG spec asks; existing ones are never
  changed.
- The directories may be on different filesystems: atomic writes stage their temp file in the destination's
  own directory, and backups are copies, never renames across directories.
- There is no migration from an older single `~/.quiver` directory: no release ever used it.

```
~/.config/quiver/
└── config.toml          server URL, machine id, preferences, [targets] enable/disable (no secrets)

~/.local/share/quiver/
├── skills/<id>/         skill store (read-only by default); agent tools symlink here
├── rendered/            rendered instructions (opencode.md)
├── secrets/<name>       secret files with 600 permissions, only for OpenCode {file:} refs (directory is 700)
└── work/<id>/           working copies for `skill edit` (may hold unpublished edits, so not cache)

~/.local/state/quiver/   (700)
├── state.json           everything quiver wrote: path, kind, hash, target, config key paths
├── manifest.json        last fetched manifest and its ETag (used offline)
├── sync.lock
├── backups/<timestamp>/ replaced files (with index.json)
├── keyring/             file fallback for the Keychain (QUIVER_KEYCHAIN=file, or no OS keychain): files 600
└── logs/

~/.cache/quiver/
├── store/<ab>/<sha256>  blob cache: skill files, trees, instruction documents (content-addressed)
└── sources/<slug>/      working copies for source checks

$QUIVER_HOME/            only with QUIVER_HOME: every entry above in this one directory (700), plus
└── .quiver-home         the marker saying quiver owns it (600)

Keychain (service "quiver"): machine-key (X25519 private key), machine-token, vault-key, secret/<name>
```

The keychain's file fallback lives in **state**, not config or data: the machine key and token belong to this
machine only, so they must never end up in a dotfiles repository or be copied to another machine.
