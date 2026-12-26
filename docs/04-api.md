# 04 — API

REST/JSON under `/api/v1`, defined with Huma. `api/openapi.yaml` is generated from code and drives the Go client
the CLI uses and the TypeScript client the console uses. Errors are RFC 9457 problem+json. Lists return plain
arrays (wrapped per resource, see below) in phase 1; cursor pagination (`?cursor=&limit=`) is added when a list
can grow large.

Every library, blob and profile endpoint needs a signed-in actor. The API guard checks it before anything else
(and before any body is read): without a valid session the answer is 401 `sign_in_required`, with a sign-in still
at its TOTP step 401 `sign_in_incomplete`, and a state-changing request from another site 403 `cross_origin`
(see [Authentication](#authentication)). An actor that may not do something gets 403 `forbidden` (see the table below). Everything
is scoped to the caller's owner: another user's slug, ID or blob hash is reported exactly like something that
doesn't exist (404 `not_found`, or the same 422 a missing reference gets), with the same problem body.

Request bodies are bounded: 1 MiB by default, 8 MiB for `PUT /blobs/{sha256}` and 72 MiB for skill pushes
(enough for a 50 MB skill as base64 JSON); larger bodies are 413. Uploads (skill pushes and blob uploads) are
limited to two in flight per user and six for the whole server; one past either limit is **429
`too_many_requests`** with `Retry-After` (a different code from the sign-in limits' `rate_limited`). Like the
guard's refusals, it is answered before the body is read. If two changes collide in the database (a deadlock or serialization failure, which lock ordering should
prevent), the answer is **409 `conflict_retry`**: send the request again.

## Authentication

| Caller | Credential | Scope |
|---|---|---|
| Console (browser) | Session cookie `__Host-quiver_session` (`HttpOnly`, `Secure`, `SameSite=Lax`); state-changing requests must be same-origin (`Sec-Fetch-Site` / `Origin`, else `403 cross_origin`) | Everything that user can do |
| Machine (CLI, background agent) | `Authorization: Bearer qv_dev_…` | Only its own manifest, blobs, the ciphertext of secrets granted to it, its sealed vault key, the passphrase-wrapped vault key, sealing the vault key to another of the user's machines, reporting its own status, and revoking itself |
| Scripts / agents | `Authorization: Bearer qv_pat_…` with scopes | As scoped (e.g. `library:write` lets an agent push a skill) |
| Machine grant (`quiver import`) | `Authorization: Bearer qv_pat_…`, one hour, held in the CLI's memory | `library:import`: reading the library, adding to it (new versions only of skills no other profile uses), creating and filling the one profile its grant names, and moving the machine that asked to it ([machine grants](#machine-grants)) |

A machine token can never change the library, profiles or secrets. Pushing a skill from a machine (`quiver
skill push`) uses the owner's PAT, or a short-lived token issued to the CLI after the owner approves in the
console: a machine grant, which `quiver import` uses so far. Machine tokens are read-only towards the library ([08](08-security.md)). A machine may only use the
machine endpoints (`/machines/me…`) and `GET /blobs/{sha256}`; anything else answers 403 `forbidden`. It fetches
only blobs reachable from its own manifest (skill trees, their files, instruction bodies); any other hash, its
owner's or another user's, present or not, answers the same 404 `not_found`.

Bearer tokens: when a request carries `Authorization: Bearer` (scheme case-insensitive), the token decides and the
cookie is ignored. Any other scheme (e.g. `Basic` added by a reverse proxy) isn't a credential and is ignored, so the
request goes on with its cookie. A token
that isn't a well-formed `qv_dev_` token answers 401 `unauthorized`; a well-formed one that is unknown or revoked
answers 401 `machine_revoked` (the CLI then wipes its credentials). A machine endpoint without a bearer token
answers 401 `unauthorized`. Every authenticated machine request updates `last_seen_at` (at most every 5 minutes).
A `qv_pat_` token that is malformed, unknown, expired or revoked answers 401 `token_expired`, never `machine_revoked`
(which makes the CLI wipe itself). Personal access tokens may use the library, blob and profile endpoints and
`PATCH /machines/{id}`; anything else answers 403 `forbidden`, and so does a machine token on those.

Library scopes for personal access tokens: `library:read` allows every library, blob and profile read
(including the manifest preview); `library:write` allows those reads and every change (skills, blobs,
instructions, profiles). A token without either is 403 `forbidden` on these endpoints. `library:import` is a
machine grant's scope ([machine grants](#machine-grants)) and allows much less than `library:write`.

Every operation declares its access level; one that doesn't needs a full session (fail-closed). The guard
authenticates the request and hands the resulting actor to the handlers, which pass it to the domain; the domain
decides what that kind of actor may do. Access levels: public, user (a session), machine (a machine token), user or
token (a session or a personal access token: the library, blobs and profiles, and `PATCH /machines/{id}`), and user
or machine (`GET /blobs/{sha256}`, which takes a personal access token too). Machine tokens and personal access
tokens produce their actors in the same guard.

**The server never sees secret values** (ADR-015). Every secret value and key in the API below is ciphertext or a
wrapped key, produced and opened on a client. The server checks only shapes, sizes and generations.

API endpoints answer `401` problem+json without a valid session: `sign_in_required` (no or invalid session) or
`sign_in_incomplete` (a sign-in still at its TOTP step). `GET /api/v1/meta`, `/healthz` and `/readyz` are public.
Sensitive actions answer `403 step_up_required` without a TOTP code in the last 5 minutes ([08](08-security.md#console-sign-in)).

## Resources

### Sign-in and account

The console's `/auth/*` pages drive these. Every step answers with `{stage}`: `none`, `totp`, `totp_setup` or `active`.

```
POST   /api/v1/auth/magic-link             {email} → 202 always (no enumeration); rate-limited per network and per address
POST   /api/v1/auth/magic-link/confirm     {token} → sets the session cookie, {stage: totp | totp_setup}. Sign-in, setup and login links;
                                           only setup and login links lead to totp_setup (an emailed link of a user without TOTP: 401 sign_in_failed)
GET    /api/v1/auth/state                  {stage} of this browser
POST   /api/v1/auth/totp                   {code} → {stage: active}, new cookie. 401 invalid_code, 403 totp_locked
POST   /api/v1/auth/recovery-code          {code} → {stage: totp_setup}
POST   /api/v1/auth/totp/setup             → {otpauth_uri, secret, qr_code}  (a new secret on every call)
POST   /api/v1/auth/totp/setup/confirm     {code} → {stage: active, recovery_codes[10]}  (shown once), new cookie
POST   /api/v1/auth/step-up                {code} → {totp_verified_at, valid_until}
POST   /api/v1/auth/sign-out               → 204, cookie cleared (any stage)
GET    /api/v1/me                          the signed-in user and this session
GET    /api/v1/sessions                    your active sessions, newest first
DELETE /api/v1/sessions/{id}               revoke one of yours (another user's is 404)
```

A sign-in step that collides with another step of the same user at the same moment may answer `409 retry`; sending it
again works. Too many attempts answer `429 rate_limited` with `Retry-After`; state-changing requests from another
site answer `403 cross_origin`.

### Machines and enrollment

Enrollment is an OAuth-style device flow ([05](05-cli-and-sync.md#enrollment)). A request belongs to nobody until a
signed-in user enters its code (claim); from then on only that user sees, approves or denies it, and the machine
becomes theirs. Another user's request, an unknown or expired code all answer the same 404.

```
POST   /api/v1/enroll                      CLI, public: {public_key (X25519, base64), platform, hostname, label?, profile?}
                                           → {device_code, user_code (XXXX-XXXX), verification_uri (/auth/device),
                                              verification_uri_complete (…?code=XXXX-XXXX), expires_in: 600, interval: 5}
POST   /api/v1/enroll/poll                 CLI, public: {device_code} → 200 {machine_id, token, account:{username,
                                           display_name}} once, after approval. 409 conflict_retry → poll again.
                                           428 authorization_pending, 429 slow_down (+Retry-After; the interval grows
                                           by 5 s, at most 60), 410 expired_token, 403 access_denied (denied, or the
                                           approved profile was deleted), 400 invalid_grant (unknown or already used)
POST   /api/v1/enrollments/claim           console: {user_code} → the request (hostname, platform, IP, fingerprint,
                                           requested label and profile). Rate-limited per user and per network
GET    /api/v1/enrollments                 console: your claimed requests still pending
GET    /api/v1/enrollments/{id}            console: one of your requests
POST   /api/v1/enrollments/{id}/approve    console: {profile, label?} (needs TOTP step-up). The profile must be one of
                                           yours; the CLI's suggestion is only a default. 409 already_decided,
                                           409 enrollment_expired
POST   /api/v1/enrollments/{id}/deny       console
GET    /api/v1/machines                    list with status, last seen, revision, drift summary
GET    /api/v1/machines/{id}               one machine
PATCH  /api/v1/machines/{id}               {label?, profile?} (active machines only)
POST   /api/v1/machines/{id}/revoke        {reason?} (needs TOTP step-up) → the machine; idempotent; its open import
                                           grant ends with it (counted in machine.revoked's grants_revoked). Later
                                           (QVR-16) also deletes its vault seal and returns the secrets it received and
                                           its vault generation, for rotation
GET    /api/v1/machines/me                 machine: {machine, account:{username, display_name}}
GET    /api/v1/machines/me/manifest        machine: resolved manifest; supports If-None-Match (ETag = revision, 304)
POST   /api/v1/machines/me/report          machine: {applied_revision, cli_version, doctor:{drift, conflicts, skipped,
                                           errors, plain_text_secrets}, local_skills:[…]} → 204. At most 200 items per
                                           list, body ≤ 512 KiB. `quiver doctor` sends this too: `plain_text_secrets` is
                                           how many plain-text secrets it found in agent config files (a count only, never
                                           locations or values); a sync leaves it out (null)
DELETE /api/v1/machines/me                 machine: revoke itself (quiver unenroll) → 204; the token stops at once;
                                           machine.revoked with reason unenrolled; its open import grant ends with it
GET    /api/v1/machines/me/secrets         machine: ciphertext of the secrets granted to it and referenced by its manifest:
                                           [{name, version, ciphertext, wrapped_dek, vault_generation}]. Recorded in secret_deliveries
POST   /api/v1/machines/me/vault/request   machine: ask for the vault key (shows up in GET /vault/requests)
GET    /api/v1/machines/me/vault/seal      machine: {generation, sealed_key} sealed to this machine; 404 until approved
```

`PATCH /api/v1/machines/{id}` also takes a machine grant's token: it may only set `profile`, only for the machine
that asked for the grant and only to the profile the grant names (anything else is 403 `forbidden`).

`DELETE /api/v1/profiles/{slug}` answers 409 `profile_in_use` while active machines are on the profile. Rate limits
(per network unless noted): enroll 10/hour, poll 120/minute, claim 30 per 15 minutes and 20 per 15 minutes per user.
Machines unused for 90 days are revoked by a daily job (`machine.revoked` with reason `inactive`). A machine
revoking itself (`DELETE /api/v1/machines/me`, called by `quiver unenroll`) uses reason `unenrolled`, with the
machine as the event's actor. Any revoke ends the machine's open import grants; the event counts them in
`grants_revoked` (no separate `grant.revoked` events).

#### Machine grants

A machine token is read-only towards the library. When `quiver import` has something to upload
([05](05-cli-and-sync.md#import-first-run-on-an-existing-machine)), the machine asks for a **grant**: a short-lived
personal access token with the scope `library:import` that may also move this one machine to the one profile named
in the request. That profile must be new, or one an earlier grant of **the same machine** created (a re-import):
`profiles.created_by_machine` records the machine whose grant created a profile, and a request naming any other
existing profile is 409 `profile_exists` ("choose another name"). The owner approves it in the console with TOTP step-up, using the code the terminal shows (RFC 8628
style, like enrollment), so a stolen machine token alone can never write to the library.

The token can do only what import needs, enforced by the server in the guard (an allow-list of operations) and again
in the domain (the scope and the grant's profile are on the actor): every library read import needs (list and get skills, get blobs, list and get instruction fragments, get a profile and its items); `put-blob`, `create-skill`, `create-instruction`; `create-skill-version` only for a skill that no profile other than
its grant's own includes or excludes, directly or by inheriting from a profile that does (else 403 `skill_in_use`,
naming those profiles: skills can hold scripts, so one approved import must not change what other machines run);
`create-profile` for the profile its grant names only (without a parent), recording its machine as the creator;
`replace-profile-items` for that profile only, and only if a grant of the same machine created it; and
`PATCH /machines/{id}` to move the machine that asked to that profile, on the same condition. Everything else is
403 `forbidden`. So it can't rename, retarget, empty or delete any profile, fill a profile it didn't create (even
one created in the console under the grant's name after the request), change a skill another profile uses, archive
or restore skills, archive or restore fragments, edit or version existing fragments, or touch another machine. Machines the owner has put on the
import's own profile do get what a re-import from its machine sets there.

```
POST   /api/v1/machines/me/grants          machine: {purpose: import, profile (slug; new, or created by this
                                           machine's earlier grant; else 409 profile_exists)} → 201
                                           {grant, user_code (XXXX-XXXX), verification_uri (/auth/grant),
                                            verification_uri_complete (…?code=XXXX-XXXX), expires_in: 600, interval: 5}.
                                           The machine's earlier open grants end (grant.revoked)
POST   /api/v1/machines/me/grants/{id}/token  machine: 200 {token (qv_pat_…), expires_in: 3600, scopes: [library:import]}
                                           once, after approval. 428 authorization_pending, 410 expired_token,
                                           403 access_denied, 400 invalid_grant (already picked up or revoked);
                                           another machine's grant is 404
DELETE /api/v1/machines/me/grants/{id}     machine: end the grant; its token stops at once (idempotent) → 204
POST   /api/v1/grants/find                 console: {user_code} → {grant} (machine label, hostname, platform, profile,
                                           expiry). A wrong, expired, decided or another user's code is 404
POST   /api/v1/grants/approve              console: {user_code} (needs TOTP step-up) → {grant}
POST   /api/v1/grants/deny                 console: {user_code} → {grant}
```

Find, approve and deny each count against the claim rate limits, per network and per user (30 and 20 per 15
minutes), since each takes a user code.

A grant is `pending` → `approved` → `issued` (token picked up) → `revoked`, or `denied`; past `expires_at` a pending
or approved grant is `expired`, and an issued token stops working (one hour after pickup). Revoking the machine ends
its token too. Answers never carry the user code or the token except the one that hands it out. Events:
`grant.requested`, `grant.approved`, `grant.denied`, `grant.issued`, `grant.revoked`; changes made with the token are
recorded with actor `token` (the grant's ID). The console page is `/auth/grant`. Like `/auth/device`, it keeps a
code opened before signing in across the sign-in (in `localStorage`, for at most 10 minutes, removed as soon as the
page takes it), then sends the person back to it.

### Vault

```
GET    /api/v1/vault                       state: set up?, generation, machines holding which generation, pending requests (no key material)
POST   /api/v1/vault                       first client: {passphrase_wrapped, passphrase_kdf, recovery_wrapped, format} → generation 1; 409 if it exists
GET    /api/v1/vault/passphrase            {generation, passphrase_wrapped, passphrase_kdf}  — session with TOTP step-up, or a machine token
GET    /api/v1/vault/recovery              {generation, recovery_wrapped}                    — same rules
PUT    /api/v1/vault/passphrase            change passphrase: {generation, passphrase_wrapped, passphrase_kdf}
PUT    /api/v1/vault/recovery              new recovery key: {generation, recovery_wrapped}
GET    /api/v1/vault/requests              machines waiting for the vault key: {machine_id, label, hostname, public_key, fingerprint, requested_at}
PUT    /api/v1/vault/seals/{machine_id}    {generation, sealed_key} from an unlocked client: an active machine of the same user, or a session with step-up
DELETE /api/v1/vault/seals/{machine_id}    remove a seal (also done on revoke)
POST   /api/v1/vault/rotate                {base_generation, passphrase_wrapped, passphrase_kdf, recovery_wrapped,
                                            secrets:[{version_id, wrapped_dek}], seals:[{machine_id, sealed_key}]} → generation+1.
                                           Rewraps every stored secret version and seals to every active machine that holds the key.
                                           All or nothing; 409 if base_generation is stale or a version or such a machine is missing
```

Fetching a wrapped vault key (`passphrase`, `recovery`) is rate-limited per user and per IP and is an audited
event, because it's what an attacker would guess passphrases against. Seals are accepted only for active
machines of the same user that asked for the key, and only for the current generation.

### Library

#### Skills

```
GET    /api/v1/skills?include_archived=false
POST   /api/v1/skills                                      → 201
GET    /api/v1/skills/{slug}
PATCH  /api/v1/skills/{slug}                               {description}
DELETE /api/v1/skills/{slug}                               archives
POST   /api/v1/skills/{slug}/unarchive                     restores
GET    /api/v1/skills/{slug}/versions                      newest first
POST   /api/v1/skills/{slug}/versions                      → 201
POST   /api/v1/skills/{slug}/versions/{v}/restore          {message?} → 201
```

- `GET /skills` → `{skills: [Skill]}` sorted by slug (archived left out unless `include_archived=true`).
- A `Skill` is `{id, slug, origin, description, current_version, archived_at?, created_at, updated_at}`.
  `GET /skills/{slug}` → `{skill, current}` where `current` is a `SkillVersion`.
- A `SkillVersion` is `{id, version, tree_sha256, frontmatter, message, author_id?, created_from, created_at}`;
  `tree_sha256` is `sha256:<hex>`, `frontmatter` is the parsed YAML frontmatter object (for listing and
  warnings), and `created_from` is `console | cli-push | import | source-sync`.
- `POST /skills` takes `{slug, message?, files?, tar_gz_base64?, created_from?}` (JSON) or
  `multipart/form-data` with a `file` field holding a tar.gz (plus optional `message` and `created_from`,
  which defaults to `cli-push` for multipart and `console` for JSON). `files` is
  `[{path, content_base64, mode?}]` with `mode` `"0644"` or `"0755"` (default `"0644"`). Give either `files`
  or a tar.gz, not both. The answer is `{skill, version, warnings?}`.
- `POST /skills/{slug}/versions` takes the same content body without `slug`, optionally with `base_version`, and
  answers `{version, warnings?}`. `POST .../restore` creates a new version pointing at version `v`'s tree and answers
  `{version}`.
- `PATCH /skills/{slug}` takes `{description}` and answers `{skill}`. `DELETE` archives and answers `{skill}`
  with `archived_at` set; archiving twice is a no-op. An archived skill's versions stay readable, but pushing
  or restoring is 409 `skill_archived`. `POST .../unarchive` clears `archived_at` and brings the skill back
  into manifests and the default list, bumping the revision of profiles that include it; unarchiving one that
  isn't archived is a no-op.
- `POST /skills/{slug}/versions` is optimistic when `base_version` is sent: it must be the current version,
  otherwise the answer is **409 problem+json with code `stale_version`**. `base_version` is optional (0 or
  left out skips the check, which is what the CLI and imports do); the console always sends it. In a
  multipart upload it is a text field, and anything but a non-negative whole number is 422 `invalid`.
- `SKILL.md` at the root is required; SKILL.md and all files are stored byte-for-byte. Content is validated:
  **5 MB per file, 50 MB per skill, 1000 files**; relative UTF-8 paths only (no absolute paths, `..`,
  backslashes, control or format characters, links or devices; duplicates, paths equal after Unicode NFC
  normalization and case folding, or a file that is also a directory are rejected; see the canonical tree rules in
  [02](02-architecture.md#content-store)). A tar.gz may hold at most 2,000 entries (directories included) and
  expand to at most the skill limit plus header room; git archive's global header is ignored. These are 422 problem+json
  with codes `missing_skill_md`, `unsafe_path`, `duplicate_path`, `path_conflict`, `invalid_mode`,
  `file_too_large`, `skill_too_large`, `too_many_files`. A duplicate slug is 409 `slug_taken`.
- `warnings` are non-fatal: `missing_description`, `description_too_long` (`description` + `when_to_use` over
  1,536 characters), `frontmatter_invalid` (not YAML, not a map, or something JSON can't hold: NUL bytes, NaN or
  infinite numbers, non-string keys; `frontmatter` is then `{}`), `name_mismatch` (frontmatter `name` differs
  from the slug).
- Multipart uploads are parsed straight into the push (the archive isn't re-encoded); the form may only have
  `file` plus the text fields above.
- A push over the owner's storage quota is 413 problem+json with code `quota_exceeded`.

#### Blobs

```
POST /api/v1/blobs/missing                 {sha256: [<64 hex>]} → {missing: [<64 hex>]}
PUT  /api/v1/blobs/{sha256}                raw bytes (application/octet-stream) → 204
GET  /api/v1/blobs/{sha256}                raw bytes, application/octet-stream
```

- Blobs belong to one user: `missing`, upload and fetch only see the caller's owner's blobs. A hash that only
  another user has is reported as missing by `POST /blobs/missing`.
- `POST /blobs/missing` returns the hashes the owner doesn't have, in input order and deduplicated.
- `PUT /blobs/{sha256}` checks that the bytes hash to the path's SHA-256; a mismatch is 422 `hash_mismatch`,
  more than 5 MB is 422 `file_too_large`, and an upload that would take the owner past their storage quota
  (1 GiB for now) is **413 problem+json with code `quota_exceeded`**. Storing bytes the owner already has is a
  no-op and isn't charged again. The answer is 204. Uploading a blob writes no event (nothing visible changes
  until a version references it).
- `GET /blobs/{sha256}` returns raw bytes with `Cache-Control: private, max-age=31536000, immutable`,
  `X-Content-Type-Options: nosniff` and an `ETag` of the quoted hash. Blobs are private to one user, so shared
  caches must not keep them. `If-None-Match` with that ETag (or `*`) answers **304** with no body, but only after
  checking the caller's owner has the blob. A hash the caller's owner doesn't have returns **404 `not_found`**,
  exactly the same problem whether the hash doesn't exist at all or only belongs to another user.

#### Instructions

```
GET    /api/v1/instructions?include_archived=false           → {instructions: [Instruction]}
POST   /api/v1/instructions                                  {slug, title, targets?, position?, body, message?} → 201 {instruction, version}
GET    /api/v1/instructions/{slug}                           → {instruction, current, body}
PATCH  /api/v1/instructions/{slug}                           {title?, targets?, position?} → {instruction}
PUT    /api/v1/instructions/order                            {slugs: [slug]} → {instructions: [Instruction]}
DELETE /api/v1/instructions/{slug}                           archives → {instruction}
POST   /api/v1/instructions/{slug}/unarchive                 restores → {instruction}
GET    /api/v1/instructions/{slug}/versions                  newest first → {versions: [InstructionVersion]}
POST   /api/v1/instructions/{slug}/versions                 {body, message?, base_version} → 201 {version}
```

- An `Instruction` is `{id, slug, title, targets, position, current_version, archived_at?, size, body_sha256,
  created_at, updated_at}`. `targets` is `null` (all targets) or a subset of `opencode`, `claude-code`, `codex`,
  `agents`, in canonical order. `size` is the byte length of the current version's body; `body_sha256` is its
  content hash (`sha256:<hex>`). `archived_at` is present only on archived fragments. An `InstructionVersion` is `{id, version, body_sha256, message, author_id?, created_at}`.
- `position` is between -1,000,000 and 1,000,000 (otherwise 422).
- `GET /instructions` is in `position` order, then slug, with archived fragments left out unless
  `include_archived=true`. `GET /instructions/{slug}` includes the current version and its `body`.
- `GET /instructions/{slug}/versions` lists the fragment's versions newest first. Versions of an archived
  fragment stay readable.
- `PATCH` changes only the fields sent; send `"targets": []` to apply the fragment to all targets. Changing
  `targets` or `position` bumps the revision of profiles that include it; changing `title` doesn't.
- `PUT /instructions/order` reorders the fragments in one transaction. `slugs` is the new order of **all** the
  caller's active (non-archived) fragments, each exactly once (at most 10,000). A malformed or repeated slug, or
  a missing or non-array `slugs`, is 422 `invalid`. A list that isn't exactly the active set (a fragment left
  out, or an archived, unknown or another user's slug) is **409 problem+json with code `stale_order`**: the
  fragments changed since the list was read, so read it again. A list already in the current order changes
  nothing (no event, no revision). Otherwise the fragments take the positions they already have, sorted, in the
  new order, so only the moved ones change (when two active fragments share a position, all are renumbered 0,
  1000, 2000, …, or spread over the allowed range if that doesn't fit); one `instruction.reordered` event is
  written, and every profile whose rendered instructions change (for any of its targets) gets exactly one new
  revision. Profiles that render the moved fragments in the same relative order keep their revision. The answer
  is the active fragments in their new order. Clients should reorder with this rather than one `PATCH position`
  per fragment, which bumps revisions once per fragment; `PATCH position` stays for single changes.
- `DELETE` archives the fragment: it leaves manifests, rendered instructions and the default list, and
  profiles that include it get a new revision. Archiving twice is a no-op. `POST .../unarchive` clears
  `archived_at` and brings the fragment back into manifests, renders and the default list, bumping those
  revisions again; unarchiving one that isn't archived is a no-op.
- An archived fragment can't be edited or versioned: `PATCH` and `POST .../versions` answer **409
  problem+json with code `instruction_archived`**. Including an archived fragment in a profile's items is 422
  `invalid`; excluding one is allowed.
- `POST .../versions` is optimistic: `base_version` is required and must be the current version, otherwise the
  answer is **409 problem+json with code `stale_version`**. A new version bumps the revision of profiles that
  include the fragment.
- `GET /profiles/{slug}/instructions/{target}` previews the rendered file for a target that the profile has in `targets`
  (otherwise 422 `invalid`). Format: the generated header line
  `<!-- Managed by quiver (profile: <slug>, revision <N>). Edit it in the Quiver console. -->`
  followed, when there are fragments, by a blank line and the fragments' bodies in position order, each
  ending with a newline and separated by a blank line. `sha256` is the hash (`sha256:<hex>`) of `content`.

### Profiles

```
GET    /api/v1/profiles                         → {profiles: [Profile]}   sorted by slug
POST   /api/v1/profiles                         {slug, name, parent?, targets?} → 201 {profile}
GET    /api/v1/profiles/{slug}                  → {profile}
PATCH  /api/v1/profiles/{slug}                  {name?, targets?, parent?} → {profile}
DELETE /api/v1/profiles/{slug}                  → 204
GET    /api/v1/profiles/{slug}/items            → {revision, items}
PUT    /api/v1/profiles/{slug}/items            {base_revision, items: [...]} → {revision, items}
GET    /api/v1/profiles/{slug}/manifest         manifest preview (docs/02)
GET    /api/v1/profiles/{slug}/instructions/{target}   rendered instructions preview → {profile, target, revision, content, sha256}
```

- A `Profile` is `{id, slug, name, parent, targets, revision, created_at, updated_at}`; `parent` is the parent
  profile's slug or `null`.
- Every new account starts with an empty profile `main` (name Main, all four targets), created with the account
  (`profile.created` event with actor `system` and `"reason": "account_created"`).
- `targets` defaults to the parent's targets for a child, or all four (`opencode`, `claude-code`, `codex`,
  `agents`) for a root profile; an explicit list must be a subset. Inheritance is one level deep: a parent
  can't itself have a parent (422 `invalid`), and a profile with children can't take a parent.
- `PATCH` changes the fields sent; send `"parent": ""` to remove the parent. Any real change bumps `revision`;
  the revision also increases when the profile's parent's items change (every child profile bumps), when a
  skill or fragment it includes gets a new current version (or is archived / updated), and when its items are
  replaced.
- `DELETE` removes the profile and its items. A profile with child profiles is 409 `has_children`.
- Items are `{kind, ref_id, mode, pin?, settings?}`: `kind` is `skill` or `instruction_fragment`, `mode` is
  `include` or `exclude` (removes something inherited from the parent), `pin` is `{"version": N}` or omitted
  for the current version, `settings` is an object (empty for now). References must belong to the caller and
  exist; including an archived skill or pinning a missing version is 422 `invalid`.
- `GET /items` → `{revision, items}`; each item adds `id`, `ref_slug` and `ref_label`, plus timestamps.
- `PUT /items` is a full replace with optimistic concurrency: `base_revision` is required and must equal the
  current revision, otherwise **409 problem+json with code `stale_revision`**. On success the profile's
  revision increases, each child profile's revision increases, and the answer is the new `{revision, items}`.
- The revision bumps of other profiles (children when a parent's items change, includers when a skill or
  fragment changes) write no events of their own; the event of the change that caused them is the record.
- Concurrent changes take their locks in a fixed order (referenced skills and fragments first, then profiles in
  ID order), so a child attached while its parent's items change, or a new version published while a profile
  starts including it, still bumps every affected revision.
- `GET /profiles/{slug}/manifest` returns the resolved manifest (`docs/02-architecture.md`), including parent
  items, excludes and pins, current versions, and per-target instruction body hashes. It and the instructions
  preview read one consistent snapshot (a `REPEATABLE READ`, read-only transaction).

### Sources

Sources: see private design notes (QVR-15).

### Secrets

```
GET/POST           /api/v1/secrets                       names and metadata; POST takes the first version's ciphertext
GET/PATCH/DELETE   /api/v1/secrets/{name}
POST               /api/v1/secrets/{name}/versions       {ciphertext, wrapped_dek, vault_generation} (rotate); 409 on a stale generation
GET                /api/v1/secrets/{name}/versions/{v}   {ciphertext, wrapped_dek, vault_generation} for an unlocked console (session with step-up)
GET/PUT            /api/v1/secrets/{name}/grants
GET                /api/v1/secrets/{name}/holders        machines that downloaded the current or an old version
```

The console shows names, descriptions, delivery settings, grants, which profiles and MCP servers use each
secret, versions and holders without unlocking. To **show** or **set** a value, the browser unlocks the vault
with the passphrase or recovery key and decrypts locally ([08](08-security.md#in-the-console)). Writing secrets
needs a session or a PAT with `secrets:write`, as before.

### MCP

```
GET/POST           /api/v1/mcp/servers
GET/PATCH/DELETE   /api/v1/mcp/servers/{name}
```

Definitions only (`local-stdio`, `direct-remote`). There are no connect, status or test endpoints: the server
never contacts MCP servers (ADR-015). `quiver mcp test <name>` checks a server from the machine.

### Events

```
GET  /api/v1/events?subject=&kind=        audit log
GET  /api/v1/events/stream                SSE. Machines get {type:"manifest", revision}; the console also gets job progress
```

A streaming route must clear the per-request write deadline (see `writeDeadline` in `internal/server`).

## Non-API routes

```
/auth/*                 console pages (SPA routes): sign-in, check-email, confirm#token=, setup#token=, totp, recovery,
                        totp-setup; later the device approval page (/auth/device?code=…). Their API is /api/v1/auth/*
/catalog/{token}/…      optional OpenCode HTTP skill catalog (index.json + files) for machines that don't run the CLI
/healthz, /readyz
```

`/mcp/*` and `/oauth/*` stay reserved (they answer 404) for the deferred single-user gateway
([09](09-mcp-gateway.md)).
