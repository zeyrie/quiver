# 08 — Security

Quiver holds the keys to everything an agent can touch: API keys and PATs for MCP servers and tools. The design
goals: **losing a machine does not lose secrets**, **a copy of the database (or the whole server) does not
reveal them**, and one place shows what a lost machine had.

The server only stores (ADR-015). Secrets are end-to-end encrypted: the server keeps ciphertext and can't read
it. MCP OAuth sign-ins never reach the server at all; each tool on each machine keeps its own.

## Console sign-in

Two steps, no passwords (ADR-007). Every user signs in the same way, owner (server admin) or member: links, TOTP,
recovery codes, sessions, rate limits and lockouts are all per user, and nothing assumes a single user.

1. **Magic link.** Enter your email address. Quiver emails a single-use link, valid for 15 minutes, stored
   hashed. The answer is the same whether or not the address has an account (no enumeration), and the email goes
   out in the background so timing doesn't tell either. Opening the link shows a confirm button (POST), so link
   scanners in mail clients can't use it up, the same approach as CrossHit. The token is in the link's fragment
   (`/auth/confirm#token=…`), so browsers never send it to the server or in a `Referer`. Using one link uses up all
   of that user's open links.
2. **TOTP code** (RFC 6238: 6 digits, 30-second step, SHA-1 for authenticator compatibility, ±1 step of clock
   drift). The user keeps it in their password manager (Bitwarden). Each step can be used only once, because
   the last accepted step is stored. Five wrong codes (TOTP or recovery codes, at sign-in or step-up) lock that
   user's TOTP for 15 minutes.

Confirming a link starts a session that is **pending** (`totp`, or `totp_setup` for a setup or admin login link of a
user without TOTP). A pending session can do nothing but finish its step and expires after 15 minutes (30 for
setup). Completing sign-in gives the session a **new token** (the pending one stops working) and the full lifetime.

- **TOTP setup** happens through the setup link that `quiver-server admin create-owner` (the first user, server
  admin), `admin create-user` (a member) or `admin reset-totp` prints, valid for 24 hours: quiver shows a QR code and
  the `otpauth://` URI (issuer `Quiver`, account = email). The user adds it to their password manager and confirms
  with a first code. Until then the new secret is held for that session only (`totp_enrollments`). The TOTP secret
  is stored **encrypted with the user's server-side key** (wrapped by the master key, ADR-014), so a database dump
  doesn't reveal it. This key system is separate from the vault ([below](#two-key-systems)).
- **An emailed link alone never sets up TOTP.** Asking for a sign-in link for a user without TOTP issues no link;
  the address gets a short notice instead ("your account isn't set up yet; ask your admin for a setup link", no
  link), and the API answers the same `202`, in the same minimum time, as for anyone else. A `sign_in` link of a user
  who has no TOTP any more fails like any bad link (`sign_in_failed`). Only setup links and admin login links, which
  reach the user outside their inbox, may lead to TOTP setup.
- **10 recovery codes** for losing the TOTP (`xxxxx-xxxxx`, about 49 bits each): generated at every TOTP setup,
  shown once, argon2id-hashed (19 MiB, 2 passes), single use. A recovery code replaces the TOTP step once and moves
  the session to `totp_setup`: a new TOTP must be confirmed before the session is signed in, and that setup replaces
  all recovery codes. Until then the old TOTP and the other codes keep working, so giving up half-way doesn't lock
  the user out.
- **Known trade-off: inbox + one recovery code = takeover.** Whoever has both can replace the TOTP. Quiver emails the
  address on file whenever a recovery code is used and whenever TOTP is replaced (never with codes or links), so the
  user notices. "Replaced" means any setup after the first, recorded in `users.totp_first_set_up_at` rather than
  derived from events; they should keep recovery codes apart from their email credentials.
- **Break-glass:** `quiver-server admin login-link --username <u>` (run on the server, e.g. through Dokploy's
  terminal) prints a one-time sign-in link that's valid for 10 minutes and still asks for TOTP (or leads to TOTP
  setup if the user has none). `admin reset-totp --username <u>` clears the user's TOTP and recovery codes, ends
  their sessions, uses up their open links and prints a fresh setup link. Shell access to the server already means
  full control, so neither adds new risk.
- **Sessions:** opaque random tokens (32 bytes, base32), stored as SHA-256 hashes, 30-day sliding expiry (use is
  recorded at most hourly), listed and revocable in the console. Cookie `__Host-quiver_session` (`quiver_session`
  over plain http, development only): `HttpOnly`, `Secure`, `SameSite=Lax`, `Path=/`, no `Domain`. A session only
  ever acts as its own user: `actor.Actor{Kind: user, ID: u, OwnerID: u}`. Listing and revoking sessions only reach
  the caller's own; another user's session is `not_found`.
- **CSRF:** every state-changing API request must be same-origin: Go's `http.CrossOriginProtection` checks
  `Sec-Fetch-Site`, or `Origin` against the host and `QUIVER_PUBLIC_URL`, and refuses others with `403 cross_origin`.
  Signing in is checked too, so another site can't sign its visitors in to someone else's account. The console is
  served with a Content-Security-Policy that allows only its own scripts.
- **Response headers:** every response carries the Content-Security-Policy, `X-Content-Type-Options: nosniff`,
  `X-Frame-Options: DENY` and `Referrer-Policy: same-origin`. Over https outside development it also carries
  `Strict-Transport-Security: max-age=31536000` (this host only, no preload), sent by the server rather than the
  proxy ([10](10-self-hosting.md#configuration)).
- **Rate limits** (in memory, per process): magic-link requests per client network (IPv4 address or IPv6 /64) and
  per email address; confirming links and entering codes per client network. Refusals are `429 rate_limited` with
  `Retry-After`. Trade-off: anyone can use up a victim's per-address quota (5 links an hour), delaying their sign-in
  by up to an hour; they can't learn or do anything else with it. `QUIVER_TRUSTED_PROXIES` says whose
  `X-Forwarded-For` to believe; it is required behind a reverse proxy ([10](10-self-hosting.md#configuration)).
- **Lockout:** five wrong codes lock TOTP for 15 minutes; each further lockout in a row doubles the wait (up to
  24 hours) until the next successful sign-in. Each lockout emails the user (no codes): someone with their inbox or a
  session entered wrong codes, sign-in is locked until a given time, and to ask the admin for `admin reset-totp` if
  it wasn't them.
- **Step-up:** approving a machine, fetching the wrapped vault key or secret ciphertext into the console,
  sealing the vault key from the console, changing grants and exporting a backup all need a **TOTP code within
  the last 5 minutes** (signing in counts). Otherwise the API answers `403 step_up_required`; the console asks for a
  code and sends it to `POST /api/v1/auth/step-up`.
- **Why both factors:** the magic link proves you control the inbox, and the TOTP proves you have your password
  manager. A stolen inbox alone can't sign in, and neither can a leaked TOTP secret alone.
- **Known trade-off:** unlike passkeys, a TOTP code can be phished by a fake site in real time. That's acceptable
  for an invite-only console. Passkeys (which Bitwarden can also store) can be added later as an alternative second
  factor without changing the rest.
- **Audit:** user created, links issued and confirmed, sign-in succeeded and failed, TOTP locked, recovery code used,
  TOTP setup completed and reset, step-up, sessions revoked and signed out are events (`user.*`, `auth.*`,
  `session.*`). None carries a token, code or secret.

## Tokens

| Token | Prefix | Holder | Can |
|---|---|---|---|
| Session | (cookie) | Browser | Everything its user can do |
| Machine | `qv_dev_` | One enrolled machine (Keychain) | Read its manifest and blobs, fetch the ciphertext granted to it, its sealed vault key and the passphrase-wrapped vault key, seal the vault key to another of the user's machines, report status. **Can't change** the library, profiles, grants or other machines |
| Personal access token | `qv_pat_` | Scripts and agents | Scoped (`library:read`, `library:write`, `secrets:write`, …), expiring |
| Machine grant | `qv_pat_` | The CLI's memory during `quiver import` | `library:import`: library reads; adding blobs, skills, skill versions and instruction fragments; creating the profile its grant names and replacing that profile's items; moving the machine that asked to it. Nothing else. One hour; the CLI revokes it when import ends |

`qv_mcp_` is reserved for the deferred single-user gateway ([09](09-mcp-gateway.md)) and isn't issued.

Tokens are 32 random bytes, base32-encoded after the prefix (`qv_dev_` + 52 characters `A-Z2-7`), stored as
SHA-256 hashes. The prefixes let secret scanners (and `quiver doctor`) recognise leaked tokens.

Machine tokens are valid until the machine is revoked: in the console (step-up), or by the daily job once the
machine has been unused for 90 days (`last_seen_at`, updated by any authenticated request at most every 5
minutes). A revoked or unknown token answers `401 machine_revoked`; the CLI then deletes its keychain items.
Enrollment device codes are 32 random bytes and user codes 8 consonants (about 34 bits); both are stored only as
hashes, never logged or written to events.

**Machine grants** ([04](04-api.md#machine-grants)) are how a machine gets write access for `quiver import`: the
machine asks with its own token, the owner approves in the console with TOTP step-up after checking the code, the
machine and the profile, and the machine picks up a `qv_pat_` token once. The token is held only in the CLI's
memory (never the Keychain, a file or a log), works for one hour at most, and is revoked by the CLI when import
ends. Its scope is `library:import`, enforced by the server twice: the guard allows only its operations (the reads
import needs, `put-blob`, `create-skill`, `create-skill-version`, `create-instruction`, `create-profile`,
`replace-profile-items` and `PATCH /machines/{id}`), and the domain allows profile creation (without a parent)
only for the profile the grant names, replacing items and the machine move only for that profile and only if a grant
of the same machine created it (`profiles.created_by_machine`), the move only for its own machine, and a new skill
version only for a skill no other profile uses, directly or by inheritance (skills can hold scripts: one approved
grant must not change what other machines run). A grant naming an existing profile that this machine's grants
didn't create is refused when it's requested (409 `profile_exists`). It can't change or remove anything that
exists: no other profile, no profile settings, targets or deletion, no skill another profile uses, no archiving or
restoring skills, no editing fragments, no other machine, no sign-in or console endpoint. Machines the owner put on
the import's own profile do get what a re-import from its machine sets there; the approval page says so.
A test calls every API operation with a grant token and expects exactly this set. An expired, revoked or unknown
token answers `401 token_expired`. A machine has at
most one open grant. Grant user codes and tokens are stored only as hashes, never logged or written to events;
finished grants are deleted after 30 days (their events stay). The token can't do more than its owner could in the
console, and nothing a stolen machine token couldn't already read, without the owner's TOTP. Guessing user codes is
bounded by the claim rate limits, per user and per network, which every call taking a grant's code counts against
(find, approve and deny), and by the 10-minute lifetime; the enroll and poll endpoints are rate-limited per network.
An approve counts against those limits before its step-up check, so a refused step-up still uses up an attempt.

## Secrets vault

### Two key systems

| | Server-side auth keys (ADR-014) | The vault (ADR-015) |
|---|---|---|
| Protects | Sign-in material the server must use itself: TOTP secrets (recovery codes and session tokens are only stored as hashes) | The user's secrets: API keys, tokens for MCP headers, env values |
| Key held by | The server: master key (`QUIVER_MASTER_KEY`) → per-user key → DEK per value | Only the user's clients: trusted machines and an unlocked console tab |
| Server can read | Yes, while it runs | **No** |
| Lose the key | Users set up TOTP again (`admin reset-totp`) | Secrets are lost unless a trusted machine, the passphrase or the recovery key remains |

The two never mix: the master key can't open the vault, and the vault key never reaches the server.

### Server-side auth keys

`internal/authkeys` (ADR-014). They protect only sign-in material the server must use itself, today the TOTP
secret; never vault secrets.

```
master key (KEK, 32 bytes)  ── QUIVER_MASTER_KEY or QUIVER_MASTER_KEY_FILE; never in the database
   └─ wraps ─► user key (random, one per user)  ── AES-256-GCM, stored in user_keys (wrapped_key, nonce, kek_version),
                  │                               AAD = "user-key:" ‖ user_id ‖ kek_version
                  └─ wraps ─► data key (DEK, random per value)  ── AES-256-GCM, stored next to the value as wrapped_dek
                                 └─ encrypts ─► the value       ── AES-256-GCM, random nonce, AAD names the row,
                                                                   e.g. "totp:" ‖ user_id
```

- A value sealed for one user doesn't open with another user's key, and a wrapped key copied into another user's
  row doesn't unwrap (the AAD names the user).
- The user key is created together with the user. **Crypto-shredding:** deleting the `user_keys` row makes that
  user's TOTP secret unrecoverable; decrypting then fails with a clear error ("the user's key doesn't exist"), never
  with secret material.
- **Master key rotation** rewraps only the user keys (`keyring.RewrapAll`): one row per user, values and DEKs
  unchanged. `serve` unwraps one user key at start-up and refuses to run with a wrong master key.

### Key hierarchy

```
vault key VK (32 random bytes, one per user, "generation" n)          only on clients, never sent in plaintext
 │  K_wrap = HKDF-SHA256(VK, salt = none, info = "quiver/v1/dek-wrap")
 ├─ wraps ─► DEK (32 random bytes per secret version)                  AES-256-GCM, random 96-bit nonce,
 │             │                                                         AAD = "quiver/v1/dek" ‖ user_id ‖ secret_id ‖ version ‖ n
 │             └─ encrypts ─► secret value                              AES-256-GCM, random 96-bit nonce,
 │                                                                      AAD = "quiver/v1/value" ‖ user_id ‖ secret_id ‖ version
 ├─ sealed to each trusted machine's X25519 public key                  HPKE base mode (RFC 9180): DHKEM(X25519, HKDF-SHA256),
 │                                                                       HKDF-SHA256, AES-256-GCM; info = "quiver/v1/seal" ‖ user_id ‖ machine_id ‖ n
 ├─ wrapped by the passphrase key                                       argon2id(passphrase, 16-byte random salt) → 32 bytes → AES-256-GCM,
 │                                                                       AAD = "quiver/v1/passphrase" ‖ user_id ‖ n
 └─ wrapped by the recovery key (32 random bytes, printed)              HKDF-SHA256(recovery key, info "quiver/v1/recovery") → AES-256-GCM,
                                                                         AAD = "quiver/v1/recovery" ‖ user_id ‖ n
```

- **Why these primitives:** AES-256-GCM, HKDF-SHA256 and X25519 are in both Go's standard library and the
  browser's WebCrypto, so the CLI and the console share one design without extra crypto code. HPKE (RFC 9180,
  Go's `crypto/hpke`) is the standard way to encrypt to an X25519 key. In the browser it is built from the same
  WebCrypto primitives. argon2id is the one extra: `golang.org/x/crypto/argon2` in Go, a WASM build in the
  console. Random nonces are safe here: each DEK encrypts one value, and `K_wrap` wraps a few thousand DEKs at
  most.
- **Why a DEK per secret version:** rotating the vault key only rewraps the DEKs (small), not every value.
- **AAD** binds each ciphertext to its user, secret, version and generation, so the server can't swap blobs
  between secrets or users without decryption failing.
- **argon2id parameters:** 128 MiB memory, 3 passes, 1 lane to start; stored with the salt so they can be raised
  later (final values after measuring in browsers, ADR-015 open question 1). Clients refuse parameters below
  64 MiB / 3 passes, so a server can't weaken them.
- **Recovery key** format: 32 bytes as base32 in groups (e.g. `QVRK-7M2D-…`), with a checksum to catch typos.

### Setting up (first client)

`quiver vault init` (also offered by `quiver import`) or Console → Vault → **Set up**:

1. The client generates VK and a recovery key.
2. The user picks a passphrase. The client checks its strength (policy: ADR-015 open question 1).
3. The client shows the recovery key once and asks the user to save it (print it, or keep it in a password
   manager separate from the passphrase) and to type back one group to confirm.
4. It uploads only the passphrase-wrapped and recovery-wrapped VK (`POST /api/v1/vault`). A CLI keeps VK in the
   Keychain (`account=vault-key`).

**Say it plainly, in the UI too:** if every trusted machine is lost, the passphrase is forgotten and the recovery
key is lost, the secrets are gone. The server admin can't recover them. The vendor keys can still be issued again
at each vendor.

### A new machine gets the vault key

After enrollment ([05](05-cli-and-sync.md#enrollment)), the machine has a token but no vault key. Two ways:

**(a) Approval from a trusted client.**

1. The new machine asks for the key (`POST /machines/me/vault/request`) and prints its **fingerprint**: the first
   80 bits of SHA-256 of its X25519 public key, in Crockford base32, groups of 4 (e.g. `KQ7M-D2XR-9TBF-4WNA`).
   The console also shows it on the enrollment approval page and the machines list.
2. On a trusted machine, `quiver vault approve` lists the waiting machines with label, hostname and the
   fingerprint computed from the public key the server returned. The user checks it matches what the new machine
   printed, then confirms. In the console, the same list appears after unlocking (Vault → Requests), and the
   enrollment approval page offers it directly when the console is unlocked.
3. The approving client seals VK to the new machine's public key with HPKE and uploads the seal
   (`PUT /vault/seals/{machine_id}`).
4. The new machine fetches the seal, opens it with its private key, checks the generation and stores VK in the
   Keychain.

The fingerprint check is what stops a malicious server from presenting its own key as the "new machine".

**(b) Passphrase** (or the recovery key): `quiver vault unlock` fetches the wrapped VK, asks for the passphrase,
derives the key with argon2id and unwraps VK locally. With the recovery key (`--recovery-key`), the CLI then asks
for a new passphrase and prints a new recovery key, as TOTP recovery codes do.

Either way, the machine reports the generation it holds (`vault_generation`), so the console shows which
machines hold the key.

### In the console

- **Without unlocking**, the console shows everything except values: secret names, descriptions, delivery
  settings, grants, which profiles and MCP servers use each secret, versions, timestamps, sizes and which machines
  downloaded which version. It can rename, delete, and change grants.
- **To show or set a value**, the user unlocks in the browser with the passphrase or the recovery key
  (step-up required to fetch the wrapped key). argon2id and all decryption run in the browser. VK lives only in
  that tab's memory: never in `localStorage`, cookies or the server. The tab locks after 15 minutes idle, on
  sign-out, and when closed.
- An unlocked console can also approve machines (a), change the passphrase, issue a new recovery key and rotate
  the vault key.
- **Limit:** the console's code comes from the server. An operator who changes the server could serve code that
  captures the passphrase. Using only the CLI avoids that path ([threat model](#threat-model-summary)).

### Writing and rotating secrets

- A client encrypts the value with a new DEK, wraps the DEK with `K_wrap`, and uploads ciphertext, wrapped DEK
  and generation (`POST /secrets/{name}/versions`). The server rejects a stale generation.
- `quiver import` moves inline secrets from agent configs into the vault this way, after setting up the vault if
  needed.
- Values are capped (64 KiB) and count toward the user's quota.

### Rotating the vault key

`quiver vault rotate` or the unlocked console:

1. Generates VK′, downloads every wrapped DEK, unwraps it with VK and rewraps it with VK′.
2. Rewraps VK′ with the passphrase (asked again) and a **new recovery key** (shown once; the old one stops
   working).
3. Seals VK′ to every active machine that holds the key.
4. Uploads it all in one request (`POST /vault/rotate`), all or nothing, at generation n+1. Machines pick up their
   new seal on the next sync.

Rotation protects everything stored **after** it. It can't take back values a machine already decrypted.

### On the machine

- **Keychain is the copy that counts** (macOS: login keychain, `service=quiver`, accounts `vault-key` and
  `secret/<name>`, accessible after first unlock, `kSecAttrSynchronizable=false` so it's not in iCloud
  Keychain). Linux: Secret Service. Headless Linux: a file with 600 permissions, protected by a key derived from
  the machine key.
- The CLI fetches ciphertext (`GET /machines/me/secrets`), decrypts with VK, and stores values in the Keychain.
  Every download is recorded in `secret_deliveries`.
- **Files** at `~/.local/share/quiver/secrets/<name>` (quiver's data directory; directory 700, files 600) are
  written **only for secrets that a target needs as a file**. For example, OpenCode's
  `{file:~/.local/share/quiver/secrets/dokploy-api-key}`. This is the weakest point: any process running as
  the user can read these files. That's the same exposure as today's plain-text config, but limited to the
  secrets each machine actually needs, never inside synced files (nor in `~/.config`, which people keep in
  dotfiles repositories), and removed on revoke or unenroll.
- **Better than files where the tool allows it:** `quiver run -- <cmd>` puts secrets into the environment of one
  process only, and helper commands (`quiver mcp headers`) read the Keychain at the moment a tool connects.
- `quiver unenroll` also revokes the machine's own token on the server (`DELETE /api/v1/machines/me`, reason
  `unenrolled`) when the server can be reached, so the token stops working without anyone opening the console;
  offline or on an error it says to revoke the machine in the console instead.

### Grants

A secret's ciphertext reaches a machine only if it's granted to that machine's profile or to the machine itself,
**and** the manifest references it (an MCP server or target needs it). Secrets that are granted but unused aren't
sent. The console shows the reason a secret is on each machine.

Grants are enforced by the server, not by cryptography: every trusted machine holds the whole vault key, so a
machine that obtained other ciphertext (for example from a leaked database) could decrypt it. A narrower scope
per machine is ADR-015 open question 6.

### What the server still sees

Secret names and descriptions, delivery settings (e.g. the env var name), ciphertext sizes, versions and
timestamps, grants and which profiles and MCP servers reference each secret, which machine downloaded which
version, which machines hold which vault generation, and when a wrapped vault key was fetched. Not values, not
the vault key, not the passphrase or recovery key.

## Losing a machine

1. Console → Machines → **Revoke**. Its token stops working immediately (API, blobs, ciphertext, seals), and
   its seal is deleted.
2. The console lists **the secrets that machine downloaded** (from `secret_deliveries`) with a **Rotate**
   button for each and a link to where the value is issued (e.g. Dokploy → API keys). Rotate those at the vendor:
   the machine had them in plain text.
3. The machine also held the **vault key**. The console offers **Rotate vault key** (unlock needed). Do it, so
   the old key can't open anything stored later, even together with a future database leak. Secrets the machine
   never downloaded are exposed only if the attacker also gets the ciphertext; rotate them too if in doubt.
4. **Vendor sessions:** OAuth sign-ins that tools on that machine made to MCP servers (Figma, Mobbin…) live in
   those tools, not in quiver. Revoking the machine doesn't end them: sign the machine out at each vendor
   (revoke the app or session in the vendor's settings). The console lists the OAuth MCP servers in that
   machine's profile as a checklist.
5. If the machine comes back online with its old token, the CLI receives `401 machine_revoked` and **wipes**
   quiver's Keychain items (vault key included), `~/.local/share/quiver/secrets/` and the managed MCP
   entries. `quiver unenroll` on a machine that can reach the server revokes its own token the same way, with
   reason `unenrolled` (`DELETE /api/v1/machines/me`). That can't be relied on (a thief won't reconnect), which
   is why steps 2–4 exist.
6. The new machine runs `quiver enroll`, gets the vault key (approval or passphrase), and everything comes back.

## Threat model (summary)

| Threat | Mitigation |
|---|---|
| Laptop stolen (locked, encrypted disk) | FileVault + Keychain locked. Revoke, rotate the secrets it downloaded, rotate the vault key, sign out vendor sessions (above) |
| Laptop stolen while unlocked, or malware running as the user | Can read the secret files, Keychain items (possibly after a prompt), the vault key, and use the machine token and the tools' own MCP sign-ins. Revoke + rotate as above |
| Database dump or backup leaked | Secret values: **unreadable**, only ciphertext. The wrapped vault keys can be attacked offline only through the passphrase (argon2id, strong passphrase) or the recovery key (256-bit, not guessable). TOTP secrets: useless without the master key. Token hashes only. **Readable:** skill content, instructions, profiles, MCP definitions, source definitions and secret metadata ([above](#what-the-server-still-sees)), so don't put secrets in skills (`doctor` and pushes scan for them) |
| Server compromised (root), passive | Same as a dump plus the master key: TOTP secrets readable, sessions can be forged. Secret values still unreadable. No live MCP sign-ins on the server to steal |
| Server compromised (root), active operator or attacker | Could serve a console that captures the passphrase when a user unlocks in the browser, or present its own key as a new machine to receive a seal. Mitigations: compare fingerprints when approving; users who don't trust the operator use only the CLI (no server-served code touches the vault key). Stated in the privacy notice |
| Curious operator (multi-user) | Can see metadata and content above, not secret values or MCP traffic (there is no gateway) |
| Malicious skill from a source | Pinning + review before pin. Skills never get secrets from quiver |
| Server used to reach internal services (SSRF) | The server never fetches user-supplied URLs; its only outbound connection is the mail API |
| Rogue enrollment | Device code approval needs TOTP step-up. The console shows IP, hostname and platform. Requests expire after 10 min. A rogue machine still has no vault key until a trusted client approves its fingerprint or someone types the passphrase on it |
| Email account taken over | Magic link alone isn't enough: TOTP is required to sign in and for every sensitive action. Even signed in, secrets need the passphrase |
| Passphrase guessing through the API | Fetching a wrapped vault key needs a machine token or a step-up session, is rate-limited and audited |

## Audit

Every security-relevant action is an event that's never trimmed: all `user.*`, `auth.*` and `session.*` events
(sign-ins, links, codes, lockouts, TOTP setup and reset), enrollments, approvals,
revocations, secret creation and rotation, grant changes, deliveries, vault setup, seals, vault key rotation,
passphrase and recovery key changes, fetches of a wrapped vault key, token creation.
