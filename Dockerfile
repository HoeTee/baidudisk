# syntax=docker/dockerfile:1.7
# OxiCloud server image — Go build (cmd/oxicloud).
#
# The Rust implementation's image is kept as Dockerfile.rust:
#   docker build -f Dockerfile.rust .
#
# Build-time identity, threaded through to the Go linker. The server REFUSES
# TO START unless main.version is non-empty and main.sourceSHA is a 40-character
# lowercase hex string (cmd/oxicloud/main.go, run()), so a build that omits
# them yields an image that fails loudly on first boot rather than one that
# misreports what it is:
#
#   docker build \
#     --build-arg OXICLOUD_VERSION=$(git describe --tags --always) \
#     --build-arg SOURCE_SHA=$(git rev-parse HEAD) \
#     -t oxicloud-go:local .

# ─── Stage 1: Build the SvelteKit frontend (Vite) ───────────────────────────
# Produces the SPA in /static-dist. `npm ci` is cached unless the lockfile
# changes. The post-build scripts read resources/themes/tokens.css, so the
# design tokens travel with the frontend sources.
FROM node:26.3.1-alpine3.24 AS frontend
WORKDIR /frontend
COPY frontend/package.json frontend/package-lock.json ./
RUN --mount=type=cache,target=/root/.npm npm ci
COPY frontend/ ./
COPY resources/themes/ /resources/themes/
RUN npm run build

# ─── Stage 2: Compile the server ────────────────────────────────────────────
# Runs on the build host's own architecture and cross-compiles when the target
# differs, so `--platform linux/arm64` needs no emulation. CGO is off: the
# result is a static binary with no libc dependency, which is why the runtime
# stage needs no musl or glibc compatibility layer. resources/themes is copied
# because the binary embeds its stylesheets (resources/themes/themes.go).
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS builder
WORKDIR /src
ENV CGO_ENABLED=0
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY cmd cmd
COPY internal internal
COPY resources/themes resources/themes
ARG TARGETARCH
ARG OXICLOUD_VERSION=""
ARG SOURCE_SHA=""
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    GOARCH=${TARGETARCH} go build -trimpath -buildvcs=false \
        -ldflags "-s -w -X main.version=${OXICLOUD_VERSION} -X main.sourceSHA=${SOURCE_SHA}" \
        -o /out/oxicloud ./cmd/oxicloud

# ─── Stage 3: Minimal runtime image ──────────────────────────────────────────
FROM alpine:3.24.0

# Version arg — re-declared because ARGs are scoped per stage. Consumed only by
# the `org.opencontainers.image.version` label; the binary already carries the
# version through the linker flags above.
ARG OXICLOUD_VERSION=""

# OCI image metadata, read by `docker inspect` and registry UIs (GHCR, Docker Hub).
LABEL org.opencontainers.image.title="OxiCloud" \
      org.opencontainers.image.description="Ultra-fast, secure & lightweight self-hosted cloud storage" \
      org.opencontainers.image.url="https://github.com/DioCrafts/OxiCloud" \
      org.opencontainers.image.source="https://github.com/DioCrafts/OxiCloud" \
      org.opencontainers.image.vendor="DioCrafts" \
      org.opencontainers.image.version="${OXICLOUD_VERSION}" \
      org.opencontainers.image.licenses="MIT"

# ca-certificates: TLS to OIDC providers, SMTP relays and the WOPI discovery
# endpoint. tzdata: honours TZ= for local timestamps in logs.
#
# The data directories are created here owned by the runtime user. The server
# requires disjoint object, staging and archive directories
# (internal/server/config.go); a fresh named volume inherits this ownership, so
# the server never needs root. Bind mounts must be writable by uid 1001 (or set
# `user:`).
RUN apk --no-cache upgrade && \
    apk add --no-cache ca-certificates tzdata && \
    addgroup -g 1001 -S oxicloud && \
    adduser -u 1001 -S oxicloud -G oxicloud && \
    install -d -m 700 -o oxicloud -g oxicloud \
        /app/static \
        /var/lib/oxicloud/objects /var/lib/oxicloud/staging /var/lib/oxicloud/archives

COPY --from=builder --chmod=755 /out/oxicloud /usr/local/bin/oxicloud
# The SPA is copied and pruned in one step so the result is one layer. The Go
# static server does not negotiate the .br/.gz siblings the frontend build
# emits; deleting them in a later layer would leave them in the image, and
# keeping them would let the raw compressed bytes be served under the asset's
# own name.
RUN --mount=type=bind,from=frontend,source=/static-dist,target=/spa \
    cp -r /spa/. /app/static/ && \
    find /app/static \( -name '*.br' -o -name '*.gz' \) -delete && \
    chown -R oxicloud:oxicloud /app/static

ENV OXICLOUD_STORAGE_PATH=/var/lib/oxicloud/objects \
    OXICLOUD_STAGING_PATH=/var/lib/oxicloud/staging \
    OXICLOUD_ARCHIVE_PATH=/var/lib/oxicloud/archives \
    OXICLOUD_STATIC_PATH=/app/static

WORKDIR /app
USER oxicloud

# Expose application port
EXPOSE 8086

# Readiness — the HTTP server is up and the database probe answers. Docker /
# Compose / Swarm mark the container unhealthy after 3 consecutive failures.
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD wget -qO- http://127.0.0.1:8086/ready || exit 1

# DATABASE_URL and OXICLOUD_JWT_SECRET are required at runtime; everything else
# has a default. See example.env.
ENTRYPOINT ["/usr/local/bin/oxicloud"]
