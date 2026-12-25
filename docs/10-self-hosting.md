# 10 — Self-hosting

## Shape

One container (`quiver-server`) + Postgres 18. The image contains only the server binary with the embedded
console: no `git`, Node or `uv`, because the server never fetches sources or runs MCP servers (ADR-015).

**Network:** the server needs no outbound access except the mail API (OpenShip) for magic links. It can run
behind an egress firewall that allows only that.

## Deployment (Dokploy)

Follows the global rules for this setup:

- **Build** on **Debian-builder** with the build registry **registry.zeyrie.link**. The deployment server only
  pulls the image. Set `buildServerId` and `buildRegistryId` on the Dokploy app. If the builder is unavailable,
  build on the Mac with `container build`, push to the registry, and deploy the image.
- **Run** on an internal deployment server (**zeyrie-vs2** or **zeyrie-vks4**). Quiver is personal
  infrastructure, not a public app. To be confirmed ([01](01-vision-scope.md#open-questions)).
- **Domain:** `quiver.zeyrie.link` (decided on QVR-1), TLS by Dokploy/Traefik. Changing it later means
  updating each machine's server URL (`~/.config/quiver/config.toml`).
- **Postgres:** a Dokploy-managed Postgres service on the same server, not exposed publicly.
- **Branches:** like CrossHit. `development` deploys a dev instance (its own database and master key, never
  real secrets). `main` deploys production on release.

## Configuration

| Env var | Required | Meaning |
|---|---|---|
| `QUIVER_DATABASE_URL` | yes | Postgres connection string. Accepts pgx pool parameters, e.g. `?pool_max_conns=10`; migrations hold one connection for the advisory lock and need another for the work, so the pool needs at least 2 connections (the default is 4) |
| `QUIVER_PUBLIC_URL` | yes | e.g. `https://quiver.zeyrie.link`. Used for magic links and device approval URLs, and as the trusted origin for state-changing requests |
| `QUIVER_MAIL_FROM` | with an API key | Bare sender address of magic-link and notification emails (e.g. `noreply@example.com`). Chosen with the owner at deployment |
| `QUIVER_MAIL_FROM_NAME` | no | Sender name, default `Quiver` |
| `QUIVER_OPENSHIP_API_KEY` | yes (production) | OpenShip sending API key for magic-link emails. Without it, `serve` refuses to start unless `QUIVER_DEV=1`, where magic links are written to the server log at info level instead. No SMTP (ADR-007) |
| `QUIVER_OPENSHIP_BASE_URL` | no | OpenShip API, default `https://api.openship.io`. Must be https unless `QUIVER_DEV=1` |
| `QUIVER_TRUSTED_PROXIES` | **yes behind a reverse proxy** | Comma-separated networks of reverse proxies whose `X-Forwarded-For` is believed. Behind Traefik/Dokploy set it to the proxy's Docker network, e.g. `QUIVER_TRUSTED_PROXIES=10.0.1.0/24` (`docker network inspect dokploy-network`, the `Subnet`). Without it every request seems to come from the proxy: per-network rate limits then apply to everyone at once and the session list shows the proxy's address. The server logs a warning once when it sees `X-Forwarded-For` from a private address without this setting |
| `QUIVER_MASTER_KEY` or `QUIVER_MASTER_KEY_FILE` | yes | 32-byte key, base64. Wraps the per-user server-side keys that protect TOTP secrets ([08](08-security.md#two-key-systems)). It can't open users' secrets, which are end-to-end encrypted. Set exactly one. `migrate` runs without it. `serve` refuses to start if it can't unwrap the stored user keys (wrong key). A key file readable by other users (`mode & 0o004`) logs a warning at startup; restrict it to the server's user (`chmod 600`) |
| `QUIVER_LISTEN` | no | Default `:8080` |
| `QUIVER_LOG_LEVEL` | no | `debug`, `info` (default), `warn` or `error` |
| `QUIVER_LOG_FORMAT` | no | `json` (default) or `text` |
| `QUIVER_DEV` | no | Developer conveniences. Never set it in production; see [Development mode](#development-mode-quiver_dev). Logs a warning at startup |

The master key is a Dokploy secret env var, set once. `quiver-server admin gen-master-key` prints a new one.

**HSTS:** the server doesn't send `Strict-Transport-Security` itself; the reverse proxy (Traefik/Dokploy) is expected
to add it for TLS connections.

### Development mode (`QUIVER_DEV`)

Setting `QUIVER_DEV=1` (or `true`) logs a warning at startup and changes:

- Magic links are written to the server log at info level when `QUIVER_OPENSHIP_API_KEY` is unset, so `serve` starts
  without an OpenShip key. `QUIVER_LOG_LEVEL` must then be `info` or `debug`.
- `QUIVER_OPENSHIP_BASE_URL` may use plain `http://` (e.g. a local test server).
- The session cookie is not marked `Secure`, so sign-in works over plain `http://` (`QUIVER_PUBLIC_URL` is http).

Never use it in production.

## Shutdown

On `SIGTERM` the server waits up to 6 s for in-flight HTTP requests, then up to 3 s for running background jobs, then
up to 1 s for emails still being sent: 10 s total, matching Docker's default 10 s stop grace period. Emails still being
sent after that are abandoned, with a warning that logs only how many were in flight. Raise `stop_grace_period` on the
service for margin, or if you raise these timeouts or run long jobs.

## First run

1. Deploy with a fresh master key, and **save the master key outside the server** (password manager or paper).
2. `quiver-server admin create-owner --username <name> --email <address>` (Dokploy terminal) creates the first
   user, the server admin, and prints a one-time setup link (24 hours). It refuses if there is an owner already.
3. Open the link, add the TOTP to Bitwarden (QR code or `otpauth://` URI), confirm with a code, and save the
   recovery codes.
4. To add a friend until the console can invite people: `quiver-server admin create-user --username <name> --email
   <address>` prints their setup link, for the same flow.
5. On the Mac: `brew install zeyrie/tap/quiver && quiver enroll https://quiver.zeyrie.link`, approve in the
   console, then `quiver import` to adopt the current setup. Import offers `quiver vault init`: choose a vault
   passphrase and **save the recovery key** (separately from the passphrase). Each user does this for their own
   vault; the admin can't do it for them or recover it.

Break-glass on the server: `admin login-link --username <name>` (10-minute sign-in link, still asks for TOTP) and
`admin reset-totp --username <name>` (clears TOTP and prints a fresh setup link) ([08](08-security.md#console-sign-in)).

## Backups

| What | How | Where |
|---|---|---|
| Database | Dokploy scheduled Postgres backup, daily, 30-day retention | Off-server S3-compatible storage (same destination as other Dokploy backups) |
| Master key | Once, by hand, when the key is created or rotated | Password manager + offline copy. **Never** in the same place as the database backups |
| Vault passphrase and recovery key | Each user, at vault setup (and a new recovery key after each vault key rotation) | The user's own password manager and paper. The server operator never has them |
| Export | `quiver-server admin export` (or console → Settings → Export, with step-up) | An encrypted archive of skills, instructions, profiles and source definitions (no secrets). Readable by hand: plain files inside the archive |

Database backups contain only ciphertext for secrets, so they reveal no values.

**Restore drill** (phase 5, then every quarter): restore the latest backup into a scratch database, start a
dev instance with the master key, and check a machine can enroll, unlock the vault with the passphrase and sync.
A backup that hasn't been restored once is a hope, not a backup.

**Without the master key:** users set up TOTP again (`admin reset-totp`). Secrets are unaffected: they don't
depend on it.

**Without a backup:** the skills and instructions are also on every enrolled machine
(`~/.local/share/quiver/skills`, rendered files), so they can be imported again from any machine. Secret values are in each machine's Keychain
and can be put back into a new vault from there; otherwise issue them again at the source. This is the worst
case, and still not total loss.

**Without the vault key** (every trusted machine lost, passphrase forgotten, recovery key lost): that user's
secrets are gone. Nobody can recover them. Issue them again at each vendor and set up a new vault.

## Upgrades

Migrations run at startup under an advisory lock. Forward-only. The CLI and server negotiate versions: the
server announces the minimum supported CLI version in every manifest response. Older CLIs refuse to apply and
tell the user to run `quiver self-update`.
