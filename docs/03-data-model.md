# 03 — Data model

Postgres 18. IDs are UUIDv7 (`uuid`) unless noted. Every user-owned table has `owner_id`, and every query filters
by it (many users per server, ADR-014).
`created_at`/`updated_at` are omitted below for brevity. Every table has them.

## Accounts and access

```sql
users            (id, username unique, display_name, email unique, role,  -- role: owner (server admin, at most one) | member (the default)
                  totp_first_set_up_at)  -- first confirmed TOTP setup; any later setup is a replacement and emails the user
user_keys        (user_id primary key, wrapped_key bytea, nonce bytea, kek_version int)
                 -- server-side per-user key (ADR-014), wrapped by the master key. Protects sign-in material only
                 -- (users_totp, totp_enrollments). Not related to the vault key, which the server never has (see Secrets).
                 -- Deleting the row shreds that material; master key rotation rewraps these rows only
users_totp       (user_id primary key, secret_ciphertext bytea, nonce bytea, wrapped_dek bytea,  -- DEK wrapped by user_keys
                  confirmed_at, last_used_step bigint,           -- replay protection: each 30 s step accepted once
                  failed_attempts int, locked_until)
totp_enrollments (session_id primary key, user_id, secret_ciphertext, nonce, wrapped_dek)
                 -- a TOTP secret being set up in one session, until confirmed with a first code
magic_links      (id, user_id, purpose, token_hash unique, expires_at, used_at, requested_ip, user_agent)
                 -- purpose: sign_in (emailed, 15 min) | setup (create-owner/create-user, 24 h) | login_link (admin, 10 min)
recovery_codes   (id, user_id, code_hash, used_at)                 -- 10 single-use codes, argon2id (PHC string)
sessions         (id, user_id, token_hash unique, stage, expires_at, last_seen_at, user_agent, ip,
                  totp_verified_at, revoked_at)  -- stage: totp | totp_setup | active (signed in);
                                                 -- step-up: sensitive actions need totp_verified_at within 5 minutes
api_tokens       (id, user_id, name, token_hash unique, scopes text[], expires_at, last_used_at, revoked_at)
                 -- personal tokens: qv_pat_…
```

## Machines

```sql
machines (
  id, owner_id, label,                    -- "zeyrie-mbp-16"
  platform,                               -- darwin-arm64 | linux-amd64 | … (the CLI's darwin/arm64 is stored with a dash)
  hostname, os_version, cli_version,      -- cli_version from the latest report
  profile_id,                             -- exactly one profile while active; NULL only for a revoked machine
                                          -- whose profile was deleted (a profile active machines are on can't be)
  public_key bytea,                       -- X25519 public key; the private key never leaves the machine (Keychain).
                                          -- The vault key is sealed to it (vault_seals)
  token_hash unique,                      -- SHA-256 of the machine token qv_dev_…; a new machine row on every enrollment
  status,                                 -- active | revoked (pending requests live in enrollment_requests)
  vault_requested_at null,                -- the machine asked for the vault key and waits for approval (QVR-16)
  vault_generation null,                  -- vault key generation the machine reports holding (QVR-16)
  enrollment_id, enrolled_ip,             -- the request it came from, and where that came from
  approved_at, revoked_at,
  revoke_reason,                          -- user (in the console) | inactive (unused for 90 days) | unenrolled (the machine revoked itself: quiver unenroll)
  revoke_note,                            -- what the user wrote when revoking
  last_seen_at,                           -- any request with the token; written at most every 5 minutes
  last_report_at, last_applied_revision,  -- reported by the CLI after each sync
  last_doctor jsonb                       -- latest drift summary: drift, conflicts, skipped, errors, local_skills
)
enrollment_requests (
  id, device_code_hash unique,            -- SHA-256 of the device code the CLI polls with
  user_code_hash,                         -- SHA-256 of the normalized user code (8 letters, shown as XXXX-XXXX);
                                          -- unique among pending requests
  public_key bytea, platform, hostname, requested_label, requested_profile, requested_ip, user_agent,
  status,                                 -- pending → approved → completed (token picked up) | denied | expired
  claimed_by null, claimed_at,            -- the user who entered the code; only they see, approve or deny it,
                                          -- and the machine becomes theirs
  poll_interval, last_polled_at,          -- seconds; every slow_down adds 5
  expires_at,                             -- 10 minutes; approval leaves at least 1 more minute to pick up the token
  decided_at, approved_label, approved_profile_id, machine_id
)
```

The machine row and its token are made by the CLI's first poll after approval, so the token is never stored in
plain text, not even briefly. Finished requests are deleted after 30 days by the daily job (their events stay).

```sql
machine_grants (                          -- docs/04-api.md#machine-grants: `quiver import`'s short-lived write token
  id, owner_id, machine_id,
  purpose,                                -- import
  profile,                                -- slug the machine may move itself to with the token (need not exist yet)
  user_code_hash,                         -- SHA-256 of the normalized user code; unique among the owner's pending grants
  status,                                 -- pending → approved → issued → revoked | denied (expiry read from expires_at)
  token_hash null unique,                 -- SHA-256 of the qv_pat_ token, once issued
  expires_at,                             -- the request's (10 minutes); once issued, the token's (1 hour)
  decided_at, issued_at, revoked_at, created_at, updated_at
)
```

Finished grants are deleted after 30 days by the daily job (their events stay).

## Profiles

```sql
profiles (id, owner_id, slug unique per owner, name, parent_id null,   -- one level of inheritance in v1
          targets text[],                 -- which agent tools this profile writes: opencode, claude-code, codex, agents
          revision bigint,                -- increases whenever anything resolved into this profile changes
          created_by_machine null)        -- the machine whose import grant created it (re-import, grant limits); FK
                                          -- to machines, set null if that row goes
profile_items (
  id, owner_id, profile_id,
  kind,                                   -- skill | source | instruction_fragment | mcp_server | secret
  skill_id null, fragment_id null,        -- one reference column per kind; exactly one is set and matches kind
                                          -- (sources, MCP servers and secrets add their columns with their phases)
  mode,                                   -- include | exclude   (exclude removes something inherited from the parent)
  pin jsonb null,                         -- optional pin: {"version": 7} / {"commit": "…"}; null = latest
  settings jsonb                          -- per-kind options, e.g. which targets a skill goes to
)
```

**Owner isolation in the database.** Every user-owned table has `UNIQUE (owner_id, id)`, and every reference
between user-owned rows is a composite foreign key `(owner_id, x) REFERENCES t (owner_id, id)`:
`skill_versions.skill_id`, `skills.current_version_id`, `instruction_versions.fragment_id`,
`instruction_fragments.current_version_id`, `profiles.parent_id`, `profile_items.profile_id`, `skill_id` and
`fragment_id`. A row can't point at another user's row even if application code tried. `current_version_id`
goes further: `(owner_id, id, current_version_id)` references `(owner_id, skill_id, id)` of `skill_versions`
(and `(owner_id, fragment_id, id)` of `instruction_versions`), so it can only name a version of that same skill
or fragment. That's why
`profile_items` has one column per kind instead of a generic `ref_id`.

**One level of inheritance** is enforced by the domain: changing a parent locks the profile and the new parent
(in ID order) and checks after locking that the parent has no parent and the profile has no children; creating a
child locks the parent.

## Content

```sql
blobs (owner_id, sha256 bytea, size int, data bytea, primary key (owner_id, sha256))  -- files and trees; immutable
-- a tree is a blob containing canonical JSON: [{"path":"SKILL.md","mode":"0644","blob":"<sha256 hex>"}, …]
```

Blobs belong to one user: deduplication and every lookup are per `owner_id`, so the same bytes uploaded by two
users are stored twice (files are never shared between users). A user's total blob bytes may not pass 1 GiB
(a constant in the domain for now; configuration comes later). Uploads that would pass it are refused with
HTTP 413 and code `quota_exceeded`. `skill_versions.tree_sha256` and `instruction_versions.body_sha256`
reference `(owner_id, sha256)`. Blobs with no references are deleted by a weekly job, after a grace period.

## Skills

```sql
skills (
  id, owner_id,
  slug,                                   -- the skill ID agents see; ^[a-z0-9]+(-[a-z0-9]+)*$, ≤64; unique per owner
  origin,                                 -- own | source | local
  source_id null,                         -- for origin=source
  source_path null,                       -- path inside the source, e.g. "skills/pdf"
  description,                            -- copied from frontmatter, for listing
  current_version_id null,
  archived_at null
)
skill_versions (id, skill_id, version int, tree_sha256, frontmatter jsonb, message, author_id,
                created_from)             -- console | cli-push | import | source-sync
```

## Sources

Sources: see private design notes (QVR-15).

## Instructions

```sql
instruction_fragments (
  id, owner_id, slug, title,
  current_version_id,
  targets text[] null,                    -- null = all tools; or a subset (e.g. only claude-code)
  position int,                           -- order within the rendered document
  archived_at null                        -- archived fragments leave manifests and renders; their versions stay
)
instruction_versions (id, fragment_id, version, body_sha256, message, author_id)
```

The CLI renders a tool's global instructions file as: generated header + the fragments selected by the profile
for that tool, in `position` order. Keeping fragments separate (rather than one big document) lets profiles mix
"Xcode rules" or "Dokploy rules" in and out, and lets a fragment apply to one tool only.

## Secrets (end-to-end encrypted vault)

The server stores only ciphertext and wrapped keys. It never has the vault key or any secret value
([08](08-security.md#secrets-vault), ADR-015).

```sql
vaults (                                  -- one per user, created by their first client
  owner_id primary key,
  generation int,                         -- increases on every vault key rotation
  passphrase_wrapped bytea,               -- vault key, AES-256-GCM under argon2id(passphrase); nonce ‖ ciphertext ‖ tag
  passphrase_kdf jsonb,                   -- {"alg":"argon2id","m_kib":131072,"t":3,"p":1,"salt":"<base64, 16 bytes>"}
  recovery_wrapped bytea,                 -- vault key, AES-256-GCM under HKDF(recovery key)
  format int,                             -- version of the blob formats
  rotated_at
)
vault_seals (                             -- the vault key sealed to one machine's X25519 key (HPKE)
  machine_id primary key, owner_id,
  generation int,
  sealed_key bytea,                       -- HPKE enc ‖ ciphertext
  sealed_by_type, sealed_by_id            -- machine or session (console) that approved it
)
secrets (
  id, owner_id, name,                     -- kebab-case, unique per owner; e.g. dokploy-api-key. Visible to the server
  description, current_version_id,
  delivery jsonb                          -- {"env":"DOKPLOY_API_KEY"} / {"file":true} … how machines expose it
)
secret_versions (
  id, secret_id, version,
  ciphertext bytea,                       -- value, AES-256-GCM with a random per-version DEK; nonce ‖ ciphertext ‖ tag
  wrapped_dek bytea,                      -- DEK, AES-256-GCM under a key derived from the vault key
  vault_generation int,                   -- which vault key generation wrapped the DEK
  size int,                               -- ciphertext length (the server sees it anyway)
  created_by, rotated_reason
)
secret_grants (id, secret_id, profile_id null, machine_id null)   -- profile grants (all its machines) or one machine
secret_deliveries (id, secret_version_id, machine_id, delivered_at)  -- which ciphertext each machine downloaded (for revocation reports)
```

Grants decide which ciphertext the server **sends** to a machine. They aren't cryptographic: every trusted
machine holds the whole vault key ([08](08-security.md#grants)). There's no `kek_version`: the master key has
nothing to do with secrets.

## MCP

```sql
mcp_servers (
  id, owner_id, name,                     -- the name agents see, e.g. figma
  mode,                                   -- local-stdio | direct-remote
  config jsonb,                           -- remote: {url, headers{name: secret-ref}}; stdio: {command[], env{NAME: secret-ref|literal}, platforms[]}
  auth,                                   -- none | static (headers from secrets) | oauth (each tool signs in itself)
  enabled bool
)
```

Definitions only. The server never connects to these URLs or runs these commands, and holds no MCP sign-ins
(ADR-015). Tools keep their own OAuth state on each machine.

## Events and audit

```sql
events (id bigserial, owner_id, actor_type, actor_id, kind, subject_type, subject_id, data jsonb, created_at)
-- kinds: skill.version_created, instruction.reordered, profile.changed, enrollment.requested,
--        enrollment.claimed, enrollment.approved, enrollment.denied, enrollment.expired, machine.enrolled,
--        machine.renamed, machine.profile_changed,
--        machine.reported, machine.revoked (data.reason: user | inactive | unenrolled), secret.rotated,
--        secret.delivered, vault.created, vault.sealed, vault.rotated, vault.passphrase_changed,
--        vault.wrapped_key_fetched, source.updated, …
```

Events are kept for a year (a job trims older ones). Changes to secrets, the vault and machines, and all `user.*`,
`auth.*` and `session.*` events (sign-in, [08](08-security.md#audit)), are kept forever. Nothing may depend on an
event still existing: state that code reads lives in its own column (e.g. `users.totp_first_set_up_at`).
