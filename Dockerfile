# syntax=docker/dockerfile:1
# Production image for quiver-server (docs/10-self-hosting.md#image): the console is built first and embedded
# into a static Go binary. The final image holds only that binary, CA certificates (for the mail API) and
# time zone data: no shell, git, Node or uv (ADR-015).
#
# Build: `task image` (Apple container) or `docker build .`. Version info comes from build args, because .git is
# not part of the build context:
#   --build-arg VERSION=0.1.0 --build-arg COMMIT=$(git rev-parse --short HEAD)
#
# The console and Go stages run on the build machine's platform and cross-compile, so building for another
# architecture (`--platform linux/amd64` on an arm64 Mac) needs no emulation.
#
# No BuildKit cache mounts: layer caching already reuses the module download and pnpm install while the lockfiles
# don't change, and a cache mount would keep a Go build cache on the shared build server that only grows.
#
# Bases are pinned by tag and digest. To update one, change both (the digest of the multi-arch index).

# --- console ------------------------------------------------------------------------------------------------
FROM --platform=$BUILDPLATFORM node:24.24.0-alpine@sha256:deb5d6677935319519001805859a80efb24b45a7e9e291f574809f3b938eba6f AS web
# Same pnpm as packageManager in web/package.json and PNPM in Taskfile.yml.
ARG PNPM_VERSION=12.29.0
ENV CI=true
WORKDIR /src/web
COPY web/package.json web/pnpm-lock.yaml ./
RUN npx -y pnpm@${PNPM_VERSION} install --frozen-lockfile
# dist/ arrives empty (.dockerignore). api/openapi.yaml isn't needed: the console's API types
# (src/api/schema.d.ts) are generated and committed.
COPY web/ ./
RUN npx -y pnpm@${PNPM_VERSION} build

# --- server -------------------------------------------------------------------------------------------------
FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS server
ARG VERSION=dev
ARG COMMIT=none
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ cmd/
COPY internal/ internal/
COPY web/embed.go web/
COPY --from=web /src/web/dist web/dist
# Fail the build if the console didn't make it into dist (the binary would serve "console not built").
RUN test -f web/dist/index.html
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath \
      -ldflags="-s -w -X github.com/zeyrie/quiver/internal/version.Version=${VERSION} -X github.com/zeyrie/quiver/internal/version.Commit=${COMMIT}" \
      -o /out/quiver-server ./cmd/quiver-server

# --- runtime ------------------------------------------------------------------------------------------------
# distroless static: CA certificates, tzdata and a nonroot user (65532), nothing else.
FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
COPY --from=server /out/quiver-server /usr/local/bin/quiver-server
ENV QUIVER_LISTEN=:8080
EXPOSE 8080
USER nonroot:nonroot
# `serve` applies pending migrations under an advisory lock before it listens, so no separate migrate step is
# needed. No HEALTHCHECK yet: the image has no HTTP client, and a `quiver-server` health check command is planned.
# Until then, use the platform's HTTP check on GET /healthz (liveness) or GET /readyz (database) where it has one.
ENTRYPOINT ["/usr/local/bin/quiver-server"]
CMD ["serve"]
