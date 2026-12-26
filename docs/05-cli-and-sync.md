# 05 — CLI and sync

The `quiver` CLI is one Go binary for macOS (arm64, amd64) and Linux (amd64, arm64). It is the only thing that
writes to a machine. The background agent is the same binary running `quiver agent run`.

## Commands

```
quiver enroll <server-url> [--label L] [--profile P]   enroll this machine (device approval in the console)
quiver sync [--dry-run] [--target T] [--yes] [--adopt] fetch the manifest and apply it
quiver status                                          server, account, profile, revision, last sync, pending changes
quiver doctor [--json] [--fix] [--no-report]           check the machine and report (see below); exit code 0 = clean
                                                       (warnings allowed), 1 = problems found, 2 = couldn't check
quiver diff                                            what sync would change, as a unified diff (a file sync
                                                       creates shows as --- /dev/null, one it removes as
                                                       +++ /dev/null)
quiver import [--dry-run] [--profile P] [--prefer D]… [--yes] [--no-sync] [--no-browser]
                                                       first run: adopt what's already on this machine (see below)

quiver skill list | show <id> | edit <id> | push <dir> [--message M] | pull <id> <dir>
quiver instructions edit [<fragment>] | render [--target T]   (planned, not built yet)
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
quiver unenroll [--keep-files] [--restore|--no-restore]  revoke the machine on the server, remove the machine token, the Keychain items, (by default)
                                                       everything quiver wrote, and quiver's directories left empty;
                                                       --restore puts back the originals quiver import replaced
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
   and approve or deny. A new account starts with one empty profile, `main`. Approval needs a TOTP code (step-up).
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
7. If the machine already has skills or global instructions that import would take, the CLI prints import's
   dry run and suggests `quiver import`; otherwise it suggests `quiver sync --dry-run`. On the user's first
   machine, import will offer `quiver vault init` (once the vault exists, QVR-16).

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
  path; for a config array shared with the user, such as OpenCode's `instructions`, the exact entries quiver
  added, in `entries`). The entries keep quiver's entry recognised after the path it came from moves (a new
  `QUIVER_HOME` or `XDG_DATA_HOME`), so the next sync replaces it and unenroll removes it. The field is optional
  (format 1 unchanged): state from a CLI without it still works, and the next sync records the entries.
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
  original is touched. Every copied file is 600 and every directory 700, whatever the original's permissions
  (backups hold users' own config, with secrets in it); the index records each original's permissions
  (`perms`, octal, by path inside the entry), and a restore puts them back. Backup directories are named by UTC time with a zero-padded suffix when two land in the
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
list of `{target, kind, path, key_path, message}` with paths shortened to `~/…`. `local_skills` lists the skill
IDs found in the tools' skill directories that quiver doesn't manage; both `sync` and `doctor` fill it (a scan
error sends `[]`), so a sync after a doctor doesn't wipe them.

`quiver doctor` sends the same report with its checks mapped: managed `drift` → `drift`, managed `conflict` →
`conflicts`, managed `adopt` → `skipped`, and every other `problem` finding except `plain_text_secret`
(managed `missing` and `error`, duplicates, pending switch-over, retire leftovers, permissions) → `errors`. For
plan items `kind` is the item kind (as sync sends); for the others the finding kind. `plain_text_secrets` is
the number of plain-text secrets doctor found in agent config files: a count only, never a path, key path or
value. `sync` never sends it (null on the server: not checked). The CLI caps the report to what the server
accepts: at most 200 items per list (the first 200 in order), 500 local skills, byte limits on the fields on a
rune boundary, and control and format characters replaced in the fields that must be printable.

**Revoked machine.** When any machine request gets `401` with code `machine_revoked`, the CLI deletes every
keychain item under service `quiver`, the secrets directory, the cached manifest and the machine ID in
`config.toml` (so the machine counts as not enrolled), runs the revocation hooks (for later cleanup such as managed MCP entries),
and tells the user. Files written for agent tools stay; they hold no secrets.

**Unenroll** goes in this order: it backs up and removes everything in `state.json` (unless `--keep-files`),
then tells the server to revoke this machine's token (`DELETE /api/v1/machines/me`, [04](04-api.md)), so the
token stops working at once; then deletes the keychain items, `secrets/`, `config.toml` and the cached manifest;
then offers to put back the originals `quiver import` replaced (`--restore` / `--no-restore`); and finally
removes what is left empty in quiver's own directories: only empty directories, and an empty `state.json`,
`originals.json` with no items and `sync.lock`; never a directory that holds anything (backups, logs, kept
originals and cached blobs stay when they hold files), never a symlink (a top-level quiver directory that is a
symlink stays with everything inside it, and so does what it points to), and never the XDG base directories
(`~/.config`, `~/.local/share`, …); with `QUIVER_HOME`, its directory and `.quiver-home` marker stay. Offline,
or when the server answers an error, the local unenroll still goes through (exit 0) and the output says to
revoke the machine in the console too; a machine the server had revoked already says so and exits 0; a machine
that was never enrolled says there was nothing to revoke on the server. `--dry-run` calls nothing on the server
and changes nothing; on a machine that isn't enrolled it doesn't offer to revoke a token on the server either.
With the machine revoked, an open import grant of it stops working too (the server ends it with the machine).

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

`quiver doctor` checks the machine and reports. It never writes any of the user's files or changes a permission
unless `--fix` is given (the fetch's own cache files, `manifest.json` and the blob cache, are the only writes).
Exit code: **0** clean (warnings and notes allowed), **1** at least one problem, **2** it couldn't check (not
enrolled, server unreachable with no cached manifest, revoked, a damaged `state.json`, a lock that can't be
taken). Every error prints like other commands' errors (`{"error": …}` with `--json`, `Error: …` on stderr) and
exits 2.

Phase 1 checks, in this order:

1. **`server`** — the server answered and accepted the machine token (200 or 304). Offline with a cached manifest:
   a warning and the checks run against the cached manifest, revision and time named, with nothing reported.
   Offline with no cached manifest: exit 2. A revoked machine is wiped and exits 2. The CLI version is noted as
   not checked: the server doesn't announce a minimum CLI version yet (QVR-14).
2. **`managed`** — the plan for the manifest (the same read-only plan `sync` uses): drift (problem; the fix text
   says how to discard the edit for each item kind: remove the file, delete quiver's block, delete the key), a
   conflict (problem, `quiver sync` backs up and replaces), a missing item deleted outside quiver (problem;
   `quiver doctor --fix` puts back exactly what quiver wrote, otherwise `quiver sync`), an adopt not managed yet
   (problem, `quiver sync --adopt`), a target error (problem), pending changes `sync` would make (warning), and
   items recorded for a target this CLI doesn't know (note, left alone). Items that match the manifest are
   counted in the summary. Pushing or ignoring a local edit comes in a later phase; phase 1 lists the discard and
   keep steps.
3. **`duplicate_skills`** — for each tool detected as installed: Codex lists a skill ID twice when it is in both
   `~/.agents/skills` and `~/.codex/skills` (problem); OpenCode reads a skill ID from two or more of
   `~/.agents/skills`, `~/.claude/skills` and its own `skills/` at different real paths with different content
   (problem; identical copies are fine). Claude Code reads one directory. The summary names the tools: `Codex
   lists N skill IDs twice` and/or `OpenCode sees N skill IDs more than once, with different content`, joined
   with `; ` (Codex first).
4. **`unmanaged_skills`** — info per skill ID in the tools' skill directories that quiver doesn't manage. Only a
   copy in a tool's skill directory gets the fix `quiver import`: `~/.agents/skills/x (a copy)`. Ones import
   leaves alone say so and have no fix: a link from another tool's directory (`linked from another tool's
   directory; managed by another tool; left alone`), a link from elsewhere (`linked from outside the tools' skill
   directories; your own copy; left alone`) and the user's own `.git` checkout (`your own checkout, with a .git
   directory; left alone`). The summary counts the two groups separately, e.g. `1 unmanaged skill quiver import
   can take; 2 unmanaged skills left alone (another tool's or your own)`. These IDs are the report's
   `local_skills`. Matching them to a known source comes later.
5. **`codex_override`** — `~/.codex/AGENTS.override.md` exists: warning, since Codex reads it instead of
   `~/.codex/AGENTS.md` (and ignores quiver's block there when the codex target runs).
6. **`import`** — leftovers of `quiver import` (see step 6 below): a journal of another enrollment (warning,
   `--fix` removes it), a pending switch-over (problem per path, `quiver sync --adopt`), kept retirements whose
   path still exists (warning; the file still duplicate-read or a skill copy still there), retire leftovers
   `.<name>.quiver-retire-*` (problem; `--fix` finishes one that belongs to a pending takeover whose replacing
   target has nothing left to write in the plan, otherwise the fix says how to put it back or delete it), and
   originals kept in the restore record (info, `quiver unenroll --restore`).
7. **`permissions`** — quiver's own files and directories are private: the state directory, `secrets/`,
   `backups/`, `logs/`, `keyring/`, `originals/` and `QUIVER_HOME` at 0700; `state.json`, `import.json`,
   `originals.json`, `sync.lock` and the `QUIVER_HOME` marker with no group or other bits; everything under
   `backups/`, `originals/`, `keyring/` and `secrets/` recursively (symlinks skipped, never followed). Problem
   per offending entry, fixed by `--fix` (directories 0700, files keep only their owner bits). Not checked, by
   design: `config.toml` and `manifest.json` (0644; they hold no secrets), the skill store, `rendered/`, `work/`
   and the cache.
8. **`secrets`** — a plain-text secret scan of the agent config files ([06](06-agent-targets.md#editing-config-files)):
   OpenCode's `opencode.json` and `opencode.jsonc`, `~/.claude.json`, `~/.claude/settings.json` and
   `~/.codex/config.toml`. References are never secrets (`{file:…}`, `{env:…}`, `${…}`, `$NAME`, also inside a
   bearer token); known token shapes are matched generically (quiver tokens, common provider key prefixes,
   common token prefixes, cloud access key IDs, private key headers, a bearer or basic-auth header value, a
   password in a URL, a signed web token (JWT), a secret in a URL query parameter) and placeholders are skipped
   (`your`, `example`, `changeme`, `placeholder`, `replace`, `xxxx`, `<…>`, fewer than 6 distinct characters).
   A high-entropy value (20+ characters, no whitespace, at least two of lower/upper/digit, entropy ≥ 3.5
   bits/character) is reported in a secret-looking field: a key named like a token, secret, password, API key,
   authorization or credential, or whose words include `key`. A key whose last word names a hash, id or
   revision (`hash`, `digest`, `commit`, `checksum`, `sha*`, `id`, `uuid`, `etag`, `rev`, `revision`), or a
   public key, is not a secret-looking field; a UUID or lower-case-hex value is a finding only under a
   secret-looking key (a UUID directly, hex with entropy ≥ 2.5: random hex measures about 3.66). A
   command-line argument array is checked too, whatever its element types: the value after `--token`,
   `--api-key`, `--password`, `--key`, … or `--token=VALUE` is a secret when it is at least 8 characters and isn't a reference, an environment variable
   name or a placeholder (a non-string there yields nothing). Each finding is a problem naming the file and key
   path and the kind of value, never the value, a prefix, a suffix or its length; a key path segment that is
   itself a secret or a high-entropy value becomes `<redacted>`; the fix says to remove it and rotate it. A file
   that can't be read or parsed (not a regular file, invalid, too deeply nested, or over 16 MiB) is a warning
   with a fixed message and never the parser's error (which can quote the line). "Too deeply nested" means more
   than 1,000 open brackets, a key with more than 100 dots, or nested inline tables whose keys have more than 150
   dots in total; those files are refused before parsing. Within those limits a hostile file can still slow the
   TOML parser down: the worst case for a 16 MiB agent config (keys of 99 dots each under a dotted table header
   of 99 dots) is a minute or two. Only the user's own file can do this, and it ends with a result, never a hang.
   quiver's own `config.toml` is capped at 1 MiB (worst case about 3 s). An all-caps value (an environment variable name to the
   reference rules) counts as a name only when it has an underscore or is shorter than 24 characters, so a long
   all-caps random value is still checked. The summary counts secrets and
   files; only the count (`plain_text_secrets`) goes to the server, never a path or key path. `--fix` never
   touches config files with secrets. **Known gaps:** secrets in comments, in key names (beyond a redacted key
   path), split across several fields, in files not listed above, values that are base32-only random text
   under the entropy rule (fewer than two character classes) or shorter than 20 characters in a secret-looking
   field, credential-named arguments outside an array, and a real token that happens to contain a placeholder
   word (`xxxx`, `your`, … in any case: about 1 in 40,000 random tokens), which is taken for a placeholder,
   and a short (about 32-character) random value that happens to measure under 3.5 bits per character (a few
   in a million for mostly upper-case base32 text).
9. **`lock`** — a sync holds `sync.lock` now: warning ("a sync is running now; results may change"). Without a
   sync running it's ok. The lock is an `flock`, which goes away with its process, so there is never a stale lock
   to remove; doctor without `--fix` doesn't create `sync.lock`. Checking it takes the lock for an instant
   (`LockHeld`), so a sync starting at that exact moment may report "another quiver sync is running".

**`--fix`** takes the sync lock (without `Ensure`, so it doesn't hide a permission finding), then: plans again;
puts back items deleted outside quiver that quiver wrote exactly as they are now (`Repair`: files, symlinks and
directories, never drift, conflicts, adopts, updates, removals, blocks or config keys); tightens the permissions
of quiver's own files and directories; finishes an interrupted retire of a pending import whose replacing target
has nothing left to write in the plan; drops kept retirements whose path is gone; removes a journal of another
enrollment. Then it runs every check again and reports the second result, with the list of what it fixed (and
what failed). If a sync holds the lock it changes nothing and says to run it again when the sync is done. `--fix`
never touches drift, conflicts, adopts, user files, keys and blocks in user files, duplicate skills, unmanaged
skills, `AGENTS.override.md` or config files with secrets.

**Later phases** (not in phase 1): secrets present in the Keychain and referenced files existing, the vault key
at the current generation and every needed secret decrypting (QVR-16), MCP servers on PATH and remote servers
answering with OAuth signed in (QVR-17), sources' last checks (QVR-15), and tool versions with compatibility
notes from the manifest.

**`--json`** prints one object (stable):

```json
{
  "version": 1,
  "status": "problem",            // ok | warn | problem (the worst finding; info never raises it)
  "exit_code": 1,                 // 0 | 1 (errors print {"error": "…"} and exit 2)
  "source": "server",             // server | not-modified | cache
  "profile": "personal",
  "revision": 7,                  // the manifest checked against
  "applied_revision": 7,          // from state.json
  "checks": [
    {"name": "managed", "status": "problem", "summary": "…",
     "findings": [{"status": "problem", "kind": "drift", "target": "claude-code", "item_kind": "file",
                   "path": "~/.claude/rules/quiver.md", "message": "…", "fix": "…", "fixable": false}]}
  ],
  "fixed": [{"path": "~/.agents/skills/demo", "message": "recreated"}],
  "fix_errors": [],
  "reported": true,
  "report_error": ""
}
```

`findings`, `fixed` and `fix_errors` are `[]`, never null. Empty `target`, `item_kind`, `path`, `key_path` and
`fix` are omitted; `fixable` is omitted when false; `report_error` is omitted when empty. Check names are
`server`, `managed`, `duplicate_skills`, `unmanaged_skills`, `codex_override`, `import`, `permissions`,
`secrets`, `lock`. Finding kinds: `cli_version_unchecked`, `drift`, `conflict`, `missing`, `adopt`, `error`,
`pending`, `left_alone`, `duplicate_id`, `different_content`, `local_skill`, `codex_override`, `stale_journal`,
`pending_switch_over`, `kept_retirement`, `retire_leftover`, `originals`, `permissions`, `plain_text_secret`,
`unreadable_config`, `sync_running`, `offline`.

## Import (first run on an existing machine)

`quiver import` adopts an existing setup so nothing gets lost: it uploads the machine's skills and global
instructions to the library, puts them in a **new profile**, moves the machine to it, and then lets `sync`
replace the originals with quiver's managed files (backed up first). It runs on an enrolled machine; the dry run
needs no server.

```
quiver import --dry-run [--json]      what would be imported and switched over; nothing is uploaded or changed
quiver import                         asks the questions below, then uploads and offers the switch-over
quiver import --yes --profile P [--prefer D]…   the same without questions (scripts, no terminal)
```

### 1. Scan

- **Skills:** every skill directory a tool reads: `~/.agents/skills`, `~/.claude/skills`, OpenCode's
  `skills/` (in `$XDG_CONFIG_HOME/opencode` when that's absolute, else `~/.config/opencode`) and
  `~/.codex/skills`. Each entry with a `SKILL.md` is a skill whose ID is its directory name.
  - Skipped, with the reason: reserved IDs and paths (`synced`, `.system`, `anthropic-skills*`), names that
    aren't valid skill IDs, directories without `SKILL.md`, symlinks inside a skill, files or skills over the
    size limits, and anything else the library's content rules refuse ([03](03-data-model.md#content)).
    `.DS_Store` is left out of a skill.
  - A skill with a `.git` directory (or a `.git` file, a worktree) anywhere in it is the user's own checkout:
    it's listed as **kept** ("kept: has a .git directory") and treated like a `local` skill: never uploaded,
    adopted or retired. Every other copy of the same ID is kept too ("kept: another copy … has a .git
    directory"), so quiver never puts another version next to the checkout.
  - A symlink to a skill outside the scanned directories was put there by another tool or app: it's reported
    as `installer` (into a hidden directory, an app or a package manager's tree) or `local` (anywhere else,
    e.g. the user's own checkout) and **left where it is, not uploaded** (see deviations below). A symlink
    between two scanned directories is the same skill seen twice. Links into quiver's own store are already
    managed.
  - Executable files keep the executable bit (mode `0755`); everything else is `0644`.
- **Instructions:** what each tool reads today as its global instructions ([06](06-agent-targets.md#instructions)):
  `~/.claude/CLAUDE.md` for Claude Code; OpenCode's own `AGENTS.md`, or `~/.claude/CLAUDE.md` when it has none
  (OpenCode falls back to it); `~/.codex/AGENTS.md` for Codex. Skipped: an empty file, one quiver wrote, a
  file that isn't valid UTF-8 ("not UTF-8; save it as UTF-8 and run import again": the library stores text, so
  another encoding wouldn't come back byte for byte), a Codex `AGENTS.md` that `AGENTS.override.md` shadows,
  and a Codex file that has quiver's block plus text of the user's (that text is moved into the console by
  hand).
- **MCP servers:** counted only, see step 4.

### 2. Group the skills

Copies with the same ID and identical content (the same tree hash) are **one skill**. The same ID with
different content is a **conflict**. Nothing is uploaded until every conflict is answered:

- In a terminal, import shows each version (paths, file count, size) and the `SKILL.md` diff, and asks which
  one to keep, or `s` to skip the skill (its copies stay as they are and nothing is uploaded for it).
- `--prefer D` (repeatable, or comma-separated) settles conflicts without asking: the first of `agents`,
  `claude-code`, `opencode`, `codex` or `library` (the version already in the library) that has a version wins.
- Without a terminal (or with `--yes` or `--json`), a conflict `--prefer` doesn't settle is an error that lists
  the skills; it's checked before anything is asked of the console, and again once the library is known.

The dry run lists every conflict found on the machine. After the upload is approved, import also compares with
the library: a skill whose ID the library already has with the same content is reused; with other content it's
one more version to choose from (`library`); choosing a local one adds a version to the library's skill. An
archived skill is skipped (restore it in the console first).

### 3. Split the instructions

Each instructions file is split into fragments at its **top-level headings**: the shallowest ATX heading level
(`#`…`######`) that occurs at least twice outside fenced code blocks (so one `# Title` with several `## Sections`
splits at the sections). Text before the first such heading is a fragment of its own (titled "Preamble"). A
fragment's title is its heading's text; its slug comes from the title (tool names are appended for a fragment
limited to some tools, and `-2`, `-3`, … make it unique in the library).

Fragments that are byte-identical in several tools' files (in the same relative order) are **shared**; the
others are **limited to their tools** (the fragment's `targets`). A fragment every instruction tool has gets no
targets (all of them). Positions are 10, 20, 30, … in one order that keeps every file's sections in their order.
Finding shared fragments compares each file with the ones before it (a longest common subsequence), so:

- A tool that reads the same file as another (OpenCode falling back to `~/.claude/CLAUDE.md`) shares all of
  that file's fragments; the file isn't compared with itself.
- Above **2000 sections** in a file (or in the merged list so far), its sections aren't compared: they stay that
  tool's own fragments, and the plan says so in a note. The comparison's time and memory grow with the product
  of the two lengths.

**Byte-identical rule.** After the switch-over, each tool reads quiver's header line, a blank line and then
exactly today's file:

```
<!-- Managed by quiver (profile: P, revision N). Edit it in the Quiver console. -->
                                                         ← the blank line
…today's file, byte for byte…
```

- The header is the only addition. A file without a final newline gets one (the renderer always ends with
  one); the plan notes it.
- For Codex this text sits between the `<!-- quiver:begin -->` and `<!-- quiver:end -->` lines, in a file that
  holds nothing else (import retired the original, see step 6).
- A cut is made only where the renderer gives back exactly the file: the text before the heading must end with
  a blank line (`\n\n`), whose last newline becomes the renderer's separator. Where it doesn't (no blank line
  before a heading, CRLF line endings), the two pieces stay one fragment. A fragment's body is its piece without
  that last newline; the last piece gets the final newline it lacked, so it matches the same section in another
  tool's file.
- Tests prove it through the real renderer (`targetkit.RenderInstructions`) for every split and every tool,
  including thousands of generated documents.

The owner can merge, rename or edit the fragments in the console later; from then on the rendered files follow
the library, not the original files.

### 4. MCP servers (phase 1: counted, not imported)

MCP servers need the vault for their secrets, which arrives later (QVR-16), so phase 1 doesn't import them and
leaves every MCP config untouched. Import counts the servers in OpenCode's config (`mcp.<name>` and
`mcp.servers.<name>`), `~/.claude.json` (`mcpServers`) and `~/.codex/config.toml` (`[mcp_servers.<name>]`), and
which of them hold at least one plain-text secret, deciding by the same rule as `quiver doctor`'s secret scan
(step 8 of [Doctor](#doctor)): values are looked at in memory only, and are never printed, logged, stored or
sent. References (`${VAR}`, `{env:VAR}`, `{file:…}`, `$NAME`) and placeholders don't count, whatever the key is
called; known token shapes, secret URL query parameters, credential flags in arguments and high-entropy values
under secret-looking keys do. It prints:

```
MCP: found N MCP servers, M with plain-text secrets (by quiver doctor's rule); they'll be imported once the vault exists. Their config stays as it is.
```

(`--json`: `mcp.servers`, `mcp.with_plain_text_secrets`, and per file `servers` and `with_plain_text_secrets`.)

When the vault exists, import will encrypt inline secrets on the machine, move them into the vault, rewrite the
config to use a reference, and tell the user which secrets were in plain text, so they can rotate them; each
server becomes `local-stdio` or `direct-remote`.

### 5. Profile and upload

Import asks for the **name of the new profile** (lowercase letters, digits and single hyphens), suggesting this
machine's hostname (`Ann's MacBook.local` → `anns-macbook`), or `imported-` and four random characters
(`a-z2-7`) when the hostname gives nothing usable (so two such machines don't collide on one name).
`--profile P` answers it; with `--yes` and no `--profile` the suggestion is used. Every imported skill and
fragment goes into that profile, and the machine moves to it. It can't be `main` or any other existing profile:
every account starts with an empty `main` (QVR-12), and a grant only creates a new profile or refills one an
earlier import from this machine created (ADR-017). Move other machines to the new profile in the console, or
rename profiles there.

A machine token is read-only towards the library ([08](08-security.md#tokens)), so the upload needs the owner's
approval, the same way enrollment does: a **machine grant** ([04](04-api.md#machine-grants)).

1. The CLI asks with its machine token (`POST /machines/me/grants {purpose: import, profile: P}`) and prints a
   code, opening `https://<server>/auth/grant?code=XXXX-XXXX` in a terminal (never with `--no-browser`, only on
   the server's own origin).
2. The owner checks the code, the machine and the profile on that page and allows it with a TOTP code
   (step-up), or denies it.
3. The CLI's next pickup returns a short-lived token (`qv_pat_…`, scope `library:import`, one hour) that it
   keeps **in memory only**. The server lets it do only what import needs ([04](04-api.md#machine-grants)):
   read the library, add blobs, skills and instruction fragments, add versions **only to skills no other profile
   uses**, create **that one profile** and replace its items, and move **only this machine to only that
   profile**. The profile must be new, or one an earlier import from this machine created (a re-import); a grant
   for any other existing profile is refused (409 `profile_exists`). Everything else answers 403. The CLI revokes
   the token as soon as import ends, whatever happened.

The upload uses only the public API and is **idempotent**, so running import again after an interruption
continues where it stopped and creates no duplicates:

- A skill the library has with the same content is reused; a new skill is created with `created_from: import`.
- A local skill with the ID of a library skill that another profile uses, with other content, is **not uploaded**
  (the server refuses the new version, `skill_in_use`). Import lists it: "skill X already exists in your library
  with different content; it's used by profile(s) …; update it in the console, or rename the local copy and import
  again". It isn't in the new profile, and its local copy isn't retired.
- A fragment the library has with the same body, targets and position is reused. For every fragment it
  creates, import compares the `body_sha256` the server stored with the file's own hash and stops on a
  mismatch, before anything on the machine changes.
- The profile is created once. Import records the profiles it created, with the server's ID for each, in
  `import.json` in the state directory. A profile with that name that import didn't create for this enrollment
  (another slug owner, or the same slug with another ID) is refused ("choose another name"), so import never
  takes over a profile the owner made.
- `import.json` belongs to one enrollment: it records the server URL, the account and the machine ID, and a
  journal written for another one is ignored and deleted. `quiver unenroll` and the wipe after
  `machine_revoked` delete it too. So a same-named profile in another account is never taken for import's own.
- Skills are **added** to the profile (a union): nothing the profile already holds is removed.
- **Importing again into a profile import created** replaces, for each tool whose file it imports this time,
  the fragments an earlier run put there (also recorded in `import.json`), instead of adding to them: each
  tool's fragments in the profile are exactly its file's sections again. An earlier fragment that's also shared
  with a tool whose file isn't imported this time (Codex, say, whose `AGENTS.md` was already switched over) is
  replaced by a copy limited to that tool, with the same body and position, so that tool reads the same text.
  Replaced fragments leave the profile but stay in the library. Fragments the owner added in the console are
  kept. Running it again with the same files changes nothing.

If anything fails before the machine moves, nothing on the machine has changed.

### 6. Switch-over (the sync after import)

Import then shows the sync plan for the new profile, what it will **retire**, and where the backups go
(`backups/<timestamp>/` in the state directory), and asks once ("Switch over now?"; `--yes` answers yes).

- **Yes:** the switch-over runs with the adopt confirmation given **only for the paths import took over**: the
  imported skill copies in `~/.agents/skills` and `~/.claude/skills` (replaced by links to quiver's store).
  Anything else the plan would adopt still needs the usual confirmation.
- **No** (or `--no-sync`): local files stay as they are. The takeover is kept in `import.json`, and the next
  `quiver sync` lists the retirements with its plan and does the switch-over only with the adopt confirmation
  (the question in a terminal, or `--adopt`). Until then the tools may read the same instructions twice (the
  old file and quiver's), and `sync` says so. `sync --target T` leaves the switch-over for a full sync.

The switch-over runs in this order, all backups going into one backup directory:

1. **Apply** the plan that was shown: quiver's managed files are written first (instructions, skill links,
   adopts). The OpenCode `AGENTS.md` placeholder is left out when `~/.claude/CLAUDE.md` is about to be retired
   (it only keeps OpenCode from also reading that file), and the preview doesn't list it either.
2. **Retire** (check, back up, rename aside, check again, then remove) what import took over: the imported instructions
   files (`~/.claude/CLAUDE.md`, OpenCode's own `AGENTS.md`, `~/.codex/AGENTS.md`) and the imported skill
   copies in OpenCode's and Codex's skill directories (those tools read the skills quiver links into
   `~/.agents/skills`, and Codex shows duplicates). Codex's `AGENTS.md` isn't removed: it's left holding only
   quiver's block. Only entries whose replacing target (the tool's own, or `agents` for skill copies) applied
   **without an error** in step 1 are retired; the others stay in place, are reported as errors and stay pending.
   A failed apply therefore leaves every original it would have replaced where it was.
3. **Plan and apply again**, for what depends on the retirements: the OpenCode placeholder, written only if
   `~/.claude/CLAUDE.md` was kept.

A path is retired only if all of these hold, checked first on the path and then again on the copy renamed aside in
its own directory (so nothing can change it between the check and the removal). Before the rename, the original is
copied into the backup directory and the restore record (the copy checked against what was imported), so a crash at
any point loses nothing. On a mismatch after the rename it's renamed back; if something new appeared at the path
meanwhile, the renamed copy goes into the backup directory under its own name instead, and the error says so. A
retirement looks for renamed copies an interrupted switch-over left (`.<name>.quiver-retire-*`) first, whatever is
at the path now (the next sync's apply runs before the retire, so Codex's `AGENTS.md` may already hold only quiver's
block). A copy that still holds what was imported is kept again (backups and restore record, once) and finished:
retired as usual when the path is free, or just removed when the path already holds only quiver's part, which is
then reported as retired, without the duplicates warning. Any other copy is renamed back when the path is free, or
stashed in the backups; none is left behind unreported. A Codex `AGENTS.md` that already holds only quiver's block
is retired.

- it still holds what was imported (same bytes, same tree, same link target; for Codex's `AGENTS.md`, ignoring
  quiver's block);
- for an instructions file, **quiver's rendering for its tool, from the manifest being applied, is exactly that
  file** below the header and blank line (with a final newline added if it had none): what the tool reads after
  the switch-over is the same text;
- its replacing target is enabled on this machine and applied in step 1;
- it's inside the target's own directories (nothing outside them is ever removed).

**Kept retirements.** A retirement that fails a check (an edit since the import, a rendering that differs, a
tool quiver doesn't sync here) is reported once, with a warning when it's an instructions file: "Claude Code
now reads these instructions twice: quiver's and ~/.claude/CLAUDE.md. Delete ~/.claude/CLAUDE.md, or run quiver
import again after undoing your edit." It then leaves the pending takeover, so later syncs don't ask about it
again or fail; only real errors stay pending for the next sync. Kept retirements are recorded in `import.json`
(`kept`), and `quiver doctor` warns about each whose path still exists until the file is gone; `doctor --fix`
drops the entries whose path is gone. Running `quiver import` again picks the kept file up: its new content
replaces the earlier fragments (step 5), and that switch-over retires it once the rendering matches.

**Restore record.** Every original the switch-over retired or replaced with a managed file (adopts included) is
also copied to `originals/` in the state directory and listed in `originals.json` (path, kind, what it held,
time). Unlike backups, the record is never pruned and outlives `import.json`. For Codex's `AGENTS.md` the
record keeps the file as imported, without quiver's block. `quiver status` says when originals are kept.
`quiver unenroll` offers to put them back after removing quiver's files (a question in a terminal; `--restore`
or `--no-restore` without one, where it's required). An original goes back only where the path is free (nothing
there, or an empty file) or holds exactly a file or link quiver wrote (state.json); anything else is left alone
and reported, and its copy stays in the record; a path that already holds exactly the original's content counts as
restored ("it was already there"). Copies are stored like backups, 600 in 700 directories, with each original's
permissions recorded in `originals.json` and given back on restore. Each copy's digest (its content with the
recorded permissions) is taken when it's kept, after checking the original against the imported hash and the copy
against the original, and checked again before it goes back: a copy or a permission record that changed is
refused, with its location.

### Output and exit codes

The plan lists each skill as `new`, `merged` (identical copies) or `conflict` (with its versions), the links
left to other tools, the skipped paths with their reasons, each instructions file with its fragment count, every
fragment with its targets, the MCP count and the switch-over. `--json` prints the same as one object
(`dry_run`, `import` with `skills`, `external_skills`, `local_skills`, `instructions` (with `notes`), `mcp`
(with `servers`, `with_plain_text_secrets` and `files`), `skipped`, `switch_over`; after an upload also
`uploaded`, `retired`, `sync`, `duplicates`, `pending`). `quiver unenroll --json` prints `unenrolled`,
`server_revoked`, `server_already_revoked`, `not_enrolled` (and `server_revoke_error` when the server couldn't be told),
`removed`, `restored` and `tidied` (the absolute paths tidy removed); `--dry-run --json` adds `revoke_on_server`.
Exit code
0 means everything went through, including kept retirements (reported with their warning); 1 means an error, an
unanswered conflict, or items that failed to switch over (the message says which).

### Deviations from earlier drafts

- **Retiring files the adapters never touch.** The adapters still never write `~/.claude/CLAUDE.md` or the
  user's own OpenCode `AGENTS.md` ([06](06-agent-targets.md#instructions)): the adapters' adopt never replaces
  them; a pending import's switch-over retires them. Their content now lives in fragments, so keeping them
  would make each tool read its instructions twice. Import does so only for files it imported, after a backup
  and the checks of step 6, with the confirmation above, and keeps them in the restore record.
- **Skills installed by other tools stay local in phase 1.** `installer` and `local` entries need the
  machine-reported local skills of phase 2 ([02](02-architecture.md)); phase 1 reports them and leaves them in
  place. They keep working: they're links the tools already read.
- **MCP servers wait for the vault** (step 4) instead of being imported in phase 1.

## Files on the machine

Quiver's files follow the XDG base directories ([ADR-016](decisions.md)), **on macOS too** (not
`~/Library/Application Support`). People keep `~/.config` in dotfiles repositories, so only `config.toml` lives
there: machine state, backups, credentials and secrets never do.

| Kind | Default | Override | Contents |
|---|---|---|---|
| config | `~/.config/quiver` | `XDG_CONFIG_HOME` | `config.toml` |
| data | `~/.local/share/quiver` | `XDG_DATA_HOME` | `skills/<id>/` (the store agent tools link to), `rendered/`, `secrets/`, `work/` |
| state | `~/.local/state/quiver` | `XDG_STATE_HOME` | `state.json`, `manifest.json`, `sync.lock`, `import.json`, `originals.json`, `originals/`, `backups/<timestamp>/`, `keyring/`, `logs/` |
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
