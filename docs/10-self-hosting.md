# 10 — Self-hosting

## Shape

One container (`quiver-server`) + Postgres 18. The image contains only the server binary with the embedded
console: no `git`, Node or `uv`, because the server never fetches sources or runs MCP servers (ADR-015).

**Network:** the server needs no outbound access except the mail API (OpenShip) for magic links. It can run
behind an egress firewall that allows only that.

## Image

The `Dockerfile` at the repository root builds the image in three stages:

1. **Console:** pinned Node and pnpm (the `packageManager` version) build `web/dist` from the frozen lockfile.
2. **Server:** pinned Go builds a static `quiver-server` (`CGO_ENABLED=0`) with the console embedded and the
   version stamped from the build args `VERSION` and `COMMIT` (`.git` isn't in the build context, so without them
   `--version` says `dev (none)`). The build fails if the console is missing.
3. **Runtime:** distroless `static` (CA certificates for the mail API, time zone data, user `nonroot` 65532).
   No shell, package manager, `git`, Node or `uv`. About 7 MB compressed.

Base images are pinned by tag and digest. The build stages run on the build machine's platform and
cross-compile, so an arm64 Mac can build for an amd64 server without emulation.

```sh
task image                                       # quiver-server:dev for this machine
task image IMAGE=registry.example.com/quiver-server:0.1.0 VERSION=0.1.0 PLATFORM=linux/amd64
docker build --build-arg VERSION=0.1.0 --build-arg COMMIT=$(git rev-parse --short HEAD) -t quiver-server .
```

The container runs `quiver-server serve` and listens on `:8080`. **Migrations:** `serve` applies pending
migrations under a Postgres advisory lock before it starts listening, so no separate step is needed, and two
replicas starting at once don't race. `quiver-server migrate` exists for running them on their own (it doesn't
need the master key).

**Health:** `GET /healthz` answers `ok` while the process runs; `GET /readyz` also pings the database. The image
has no `HEALTHCHECK`: it has no HTTP client, so a container health check needs a `quiver-server` health check
command, which is planned. Until then, use the platform's HTTP health check where it has one; where it only runs
commands inside the container (as Docker Swarm does), leave the health check off.

**Admin commands:** there's no shell in the image, so a "terminal into the container" that starts `sh` doesn't
work. Run the binary directly in the running container instead, e.g.
`docker exec -it <container> /usr/local/bin/quiver-server admin create-owner --username <name> --email <address>`
from the host. It uses the container's environment (database URL, master key).

## Deployment (Dokploy)

The reference deployment uses Dokploy with separate build and deployment servers:

- **Build** on a dedicated build server and push to a private registry (the app's build server and build
  registry settings). The deployment server only pulls the image; it never builds. If the build server is
  unavailable, build elsewhere with `task image PLATFORM=…`, push to the registry, and deploy the app from that
  image instead of from git.
- **Source:** the app builds from this repository with build type Dockerfile (`Dockerfile`, context `.`). Pass
  `VERSION` and `COMMIT` as build args.
- **Instances:** `main` deploys production (`quiver.zeyrie.link`); `development` deploys a dev instance
  (`quiver-dev.zeyrie.link`) with its own database and master key, never real users or secrets. Each instance
  is one app and one Postgres service, with a single replica.
- **Domain and TLS:** a Dokploy domain on container port 8080 with HTTPS and a Let's Encrypt certificate
  (Traefik). The server sends HSTS itself ([Configuration](#configuration)), so Traefik needs no extra
  middleware. Changing the domain later means updating each machine's server URL (`~/.config/quiver/config.toml`).
- **Postgres:** a Dokploy-managed Postgres 18 service on the same server, reachable only on Dokploy's internal
  network (no published port). `QUIVER_DATABASE_URL` uses its internal host name, e.g.
  `postgres://quiver:<password>@<postgres-app-name>:5432/quiver?sslmode=disable` (traffic stays on the
  internal network).
- **Environment:** the variables in [Configuration](#configuration). `QUIVER_TRUSTED_PROXIES` is the subnet of
  the network Traefik reaches the app on (`docker network inspect dokploy-network`). `QUIVER_DEV` is never set,
  on the dev instance either: it uses OpenShip like production.
- **Secrets in the environment:** the master key and the OpenShip API key are set in Dokploy's environment by
  the owner, never committed or pasted into tickets or chat.
- **Stop grace period:** set the app's stop grace period to 15 s: Docker's default 10 s equals the server's whole
  shutdown budget, with no margin ([Shutdown](#shutdown)).
- **Backups:** Dokploy's scheduled Postgres backup to an off-server S3-compatible destination ([Backups](#backups)).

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
| `QUIVER_MASTER_KEY` or `QUIVER_MASTER_KEY_FILE` | yes | 32-byte key, base64. Wraps the per-user server-side keys that protect TOTP secrets ([08](08-security.md#two-key-systems)). It can't open users' secrets, which are end-to-end encrypted. Set exactly one. `migrate` runs without it. `serve` refuses to start if it can't unwrap the stored user keys (wrong key). A key file readable by other users (`mode & 0o004`) logs a warning at startup; restrict it to the server's user (`chmod 600`). In the image that user is `nonroot` (uid 65532): a mounted key file must be owned by, or at least readable by, uid 65532, or `serve` can't read it |
| `QUIVER_LISTEN` | no | Default `:8080` |
| `QUIVER_LOG_LEVEL` | no | `debug`, `info` (default), `warn` or `error` |
| `QUIVER_LOG_FORMAT` | no | `json` (default) or `text` |
| `QUIVER_DEV` | no | Developer conveniences. Never set it in production; see [Development mode](#development-mode-quiver_dev). Logs a warning at startup |

The master key is a Dokploy secret env var, set once. `quiver-server admin gen-master-key` prints a new one.

**HSTS:** when `QUIVER_PUBLIC_URL` is `https` and `QUIVER_DEV` is off, every response carries
`Strict-Transport-Security: max-age=31536000` (one year). It covers only the server's own host name: no
`includeSubDomains`, because other services may share the parent domain, and no `preload`. Don't add HSTS at the
reverse proxy as well. If the server ever moves off https, browsers that visited it keep refusing plain http for
up to a year.

### Development mode (`QUIVER_DEV`)

Setting `QUIVER_DEV=1` (or `true`) logs a warning at startup and changes:

- Magic links are written to the server log at info level when `QUIVER_OPENSHIP_API_KEY` is unset, so `serve` starts
  without an OpenShip key. `QUIVER_LOG_LEVEL` must then be `info` or `debug`.
- `QUIVER_OPENSHIP_BASE_URL` may use plain `http://` (e.g. a local test server).
- The session cookie is not marked `Secure`, so sign-in works over plain `http://` (`QUIVER_PUBLIC_URL` is http).

Never use it in production.

## Shutdown

On `SIGTERM` the server waits up to 6 s for in-flight HTTP requests, then up to 3 s for running background jobs, then
up to 1 s for emails still being sent: 10 s total. Emails still being sent after that are abandoned, with a warning
that logs only how many were in flight. Docker's default stop grace period is also 10 s, after which it kills the
process, so the budget has no margin: raise the service's stop grace period (`stop_grace_period`, or the platform's
equivalent) to about 15 s, and further if you raise these timeouts or run long jobs.

## First run

1. Deploy with a fresh master key, and **save the master key outside the server** (password manager or paper).
2. `quiver-server admin create-owner --username <name> --email <address>` (in the running container: see
   **Admin commands** under [Image](#image)) creates the first user, the server admin, and prints a one-time
   setup link (24 hours). It refuses if there is an owner already.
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
| Export | `quiver-server admin export` (or console → Settings → Export, with step-up). **Not built yet** | An encrypted archive of skills, instructions, profiles and source definitions (no secrets). Readable by hand: plain files inside the archive |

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
