# syntax=docker/dockerfile:1
#
# Multi-stage image for dist-publisher (applish).
# Build from the repository root:
#   docker build -t applish/dist-publisher:latest .
# or let deploy/docker-compose.yml build it:
#   docker compose -f deploy/docker-compose.yml up -d --build
#
# Stages:
#   build       Go 1.27.5 static binary (CGO_ENABLED=0)
#   admin-build Node 24.24 (LTS) build of admin-web/ (Vite output, base /admin/)
#   runtime     Alpine 3.25 with the binary and /usr/local/share/dist-admin
#
# Base images are pinned by their multi-arch manifest-list digest
# (image:tag@sha256:...). Refresh them deliberately and record the new digest
# (see deploy/README.md); VERSION is validated in both stages before use.
#
# VERSION is stamped into the binary (main.version), the startup log line and
# the OCI image label:
#   docker build --build-arg VERSION="$(git describe --tags --always)" ...

# ---- build stage -----------------------------------------------------------
FROM golang:1.27.5-alpine3.25@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS build

WORKDIR /src/server

# Cache module downloads separately from the source tree.
COPY server/go.mod server/go.sum ./
RUN go mod download

COPY server/ ./

ARG VERSION=dev
# VERSION is injected into -ldflags. Validate it against a strict allowlist
# before it reaches the shell/ldflags so the build-arg cannot inject shell
# syntax, whitespace or extra linker flags (workflow-side validation remains
# in docker-publish.yml; this protects local builds too).
RUN set -eu; \
    version="${VERSION}"; \
    case "${version}" in \
      ''|*[!A-Za-z0-9._+-]*) \
        echo "invalid VERSION '${version}': only A-Z a-z 0-9 . _ + - are allowed" >&2; \
        exit 1 ;; \
    esac; \
    CGO_ENABLED=0 go build \
      -trimpath \
      -ldflags="-s -w -X main.version=${version}" \
      -o /out/dist-publisher ./cmd/dist-publisher

# ---- admin-web build stage -------------------------------------------------
# Builds the management SPA from source (admin-web/dist is never committed or
# sent in the build context). Output references hashed assets under
# /admin/assets/.
FROM node:24.24-alpine3.25@sha256:deb5d6677935319519001805859a80efb24b45a7e9e291f574809f3b938eba6f AS admin-build

WORKDIR /src/admin-web

# Cache npm dependencies separately from the source tree.
COPY admin-web/package.json admin-web/package-lock.json ./
RUN npm ci

COPY admin-web/ ./
RUN npm run build

# ---- runtime stage ---------------------------------------------------------
FROM alpine:3.25.1@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e

ARG VERSION=dev

# Validate VERSION before it is expanded into the OCI label or used below.
# Unprivileged runtime user (UID/GID 10001, matching the systemd "appdist"
# deployment). /srv/app-dist is the data root; it is created with this
# ownership so a fresh named volume inherits it. A host bind mount must be
# chowned to 10001:10001 on the host (see deploy/README.md section 4.1).
RUN set -eu; \
    case "${VERSION}" in \
      ''|*[!A-Za-z0-9._+-]*) \
        echo "invalid VERSION '${VERSION}': only A-Z a-z 0-9 . _ + - are allowed" >&2; \
        exit 1 ;; \
    esac; \
    addgroup -S -g 10001 appdist; \
    adduser -S -D -H -u 10001 -G appdist -h /srv/app-dist -s /sbin/nologin appdist; \
    mkdir -p /srv/app-dist; \
    chown 10001:10001 /srv/app-dist

LABEL org.opencontainers.image.title="applish" \
      org.opencontainers.image.description="applish — app update distribution platform publish API server" \
      org.opencontainers.image.source="https://github.com/dick86114/applish" \
      org.opencontainers.image.version="${VERSION}"

COPY --from=build /out/dist-publisher /usr/local/bin/dist-publisher

# Built management console (admin-web/dist), served by dist-publisher at
# /admin/. Owned by appdist so the unprivileged runtime user can read it; it
# is baked into the image and only ever read (compatible with read_only: true).
COPY --from=admin-build --chown=10001:10001 /src/admin-web/dist /usr/local/share/dist-admin

# Container default: listen on all interfaces so a published port reaches the
# server; deploy/docker-compose.yml also sets these explicitly. Exposure is
# limited by binding the host port to 127.0.0.1 only (or by OpenResty).
# DIST_ADMIN_STATIC_DIR points at the admin SPA baked into the image above; it
# can be overridden at runtime if the files are mounted elsewhere.
ENV DIST_LISTEN_ADDR=0.0.0.0:8081 \
    DIST_DATA_DIR=/srv/app-dist \
    DIST_ADMIN_STATIC_DIR=/usr/local/share/dist-admin

USER 10001:10001
EXPOSE 8081

HEALTHCHECK --interval=15s --timeout=5s --start-period=10s --retries=3 \
  CMD wget -qO- http://127.0.0.1:8081/api/v1/health >/dev/null || exit 1

ENTRYPOINT ["/usr/local/bin/dist-publisher"]
