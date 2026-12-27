# dist-publisher Deployment & Rollback Runbook

This runbook installs applish on an Alibaba Cloud ECS instance that already
runs OpenResty. It contains **templates and placeholders only** — replace
`download.example.com`, certificate paths and token hashes before running
anything. No real secrets belong in this repository.

The deployment itself is a separate step (P5) and requires explicit owner
confirmation and access. The commands below are written to be safe to run in
the order shown:

1. Read-only reconnaissance (changes nothing).
2. Backups.
3. Additive installation (new files only; existing sites untouched).
4. Validation (`openresty -t`) and reload.
5. Verification and rollback plan.

Two deployment flavours are supported for the same Go service and the same
`/srv/app-dist` data directory:

- **systemd binary** (sections 3–4 + 5) — the original setup;
- **Docker Compose** (section 4.1) — hardened container built from the
  repository's root `Dockerfile`, with the same OpenResty template or a
  single reverse-proxy mode (`DIST_SERVE_STATIC=true`). The same image can
  also be pulled from Docker Hub instead of built locally (section 4.2).

Pick one per host; do not run both against the same `/srv/app-dist` and port
at the same time.

## 1. Architecture recap

```
Internet ──HTTPS──▶ OpenResty (443, server_name download.<main-domain>)
                     ├─ /manifests/  → static /srv/app-dist/manifests/   (no-cache, GET/HEAD)
                     ├─ /files/      → static /srv/app-dist/files/       (immutable, GET/HEAD)
                     ├─ /p/          → static /srv/app-dist/public/p/    (landing pages + /assets/icon-*)
                     ├─ /api/        → proxy_pass http://127.0.0.1:8081  (publish/rollback + /api/v1/admin/*, streamed)
                     ├─ /admin       → proxy_pass http://127.0.0.1:8081  (management SPA, DIST_ADMIN_STATIC_DIR)
                     └─ /            → 302 /p/<first-product>/
                                    dist-publisher (127.0.0.1:8081, user appdist)
                                      └─ writes /srv/app-dist/{files,manifests,profiles,products,settings,analytics,public,tmp}
```

The Go service is only reachable on loopback. Only 80/443 are exposed in the
security group; never open 8081.

Anonymous usage analytics adds `/srv/app-dist/analytics/` (mode 0700, files
0600): `installs/<product>.json` holds hashed install records (365-day
retention) and `daily/<product>/<YYYY-MM-DD>.json` holds UTC+8 daily aggregates
(400-day retention); writes are applied in memory under a dedicated analytics
lock, batched/debounced and hard-capped (see `deploy/dist-publisher.env.example`
`DIST_ANALYTICS_*` and section 4.1.8), logged-only on write failure, and never
block downloads, update checks, publish or cleanup. Server-side download and
update-check counters (web/app download ranking; `MyToken/<semver>` or
`<product>/<semver>` update checks normalized against published/whitelisted
versions else `unknown`; UA-less fingerprints; count-side rate limits that
still serve files/manifests) are only counted when Go serves `/files/` and
`/manifests/`, i.e. `DIST_SERVE_STATIC=true` (Docker Compose OpenResty option
2 / local dev; the online whole-host Go deployment exercises these Go-side
protections). With the default `false` (OpenResty serves static paths
directly) these two counters remain empty; heartbeat-based
active/version/retention metrics still work, and no OpenResty-side counter is
configured.

With Docker Compose (section 4.1) the same picture holds: the container runs
as UID/GID `10001`, the host directory `/srv/app-dist` is bind-mounted as the
data root, and the container port `8081` is published only on host loopback
(`127.0.0.1:${DIST_HOST_PORT:-8081}`).

## 2. Read-only reconnaissance

Run these first and save the output to the change record. They do not modify
anything. Do **not** print private keys.

```bash
# OpenResty build, prefix and include directories
openresty -V 2>&1
openresty -T 2>/dev/null | grep -nE '^\s*(include|server_name|listen|ssl_certificate)' | head -80

# Where site configs live (common include dirs)
ls -la /usr/local/openresty/nginx/conf/ /usr/local/openresty/nginx/conf/conf.d/ 2>/dev/null

# Existing listeners and who owns 80/443
ss -ltnp | grep -E ':(80|443|8081)\b' || true

# Service manager and current state
systemctl status openresty --no-pager 2>/dev/null || systemctl status nginx --no-pager 2>/dev/null || true

# Disk space and data root state
df -h /srv / 2>/dev/null
ls -la /srv /srv/app-dist 2>/dev/null || true

# Existing certificate files (paths only, never cat the private key)
openresty -T 2>/dev/null | grep -E 'ssl_certificate(_key)?\s' | sed 's/^[[:space:]]*//'

# Firewall / security group hint (host firewall)
(iptables -S 2>/dev/null || nft list ruleset 2>/dev/null) | head -40 || true

# Go toolchain availability for building the binary (or build on a workstation)
go version 2>/dev/null || true
```

Decide and record:

- Which include directory is loaded by the `http {}` block (for `app-dist.conf`).
- Whether to reuse an existing wildcard/host certificate for
  `download.<main-domain>` or issue a new one with the existing ACME tooling.
- The exact `openresty` binary path and reload command (`openresty -s reload`
  or `systemctl reload openresty`).
- Free space under `/srv` (installers can be hundreds of MiB each).

## 3. Build the binary

Build on a workstation or CI (Linux amd64 or arm64 as appropriate):

```bash
cd server
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
  go build -trimpath -ldflags "-s -w -X main.version=$(git describe --tags --always --dirty)" \
  -o dist-publisher ./cmd/dist-publisher
# arm64 hosts: GOARCH=arm64
sha256sum dist-publisher
```

Copy the binary to the ECS (e.g. `scp dist-publisher <user>@<ecs>:/tmp/`).

## 4. Prepare user, directories and configuration (ECS)

```bash
# Dedicated unprivileged system user
sudo useradd --system --home-dir /srv/app-dist --shell /usr/sbin/nologin appdist 2>/dev/null || true

# Data root: world-readable static output, writable only by appdist
sudo install -d -m 755 -o appdist -g appdist /srv/app-dist
sudo install -d -m 755 -o appdist -g appdist /srv/app-dist/files /srv/app-dist/manifests /srv/app-dist/profiles /srv/app-dist/public /srv/app-dist/public/p
sudo install -d -m 700 -o appdist -g appdist /srv/app-dist/tmp /srv/app-dist/products /srv/app-dist/settings /srv/app-dist/analytics

# Config directory and env file (root-owned, mode 600; systemd reads it as root)
sudo install -d -m 755 /etc/app-dist
sudo install -m 600 -o root -g root deploy/dist-publisher.env.example /etc/app-dist/dist-publisher.env
```

Generate a per-product token and its hash. Keep the plaintext token only in the
GitHub Actions secret (`DIST_PUBLISH_TOKEN`); put only the hash in the env file.

```bash
TOKEN="$(openssl rand -hex 32)"
printf '%s' "$TOKEN" | sha256sum | awk '{print $1}'   # -> paste into DIST_TOKENS
# Store $TOKEN in the GitHub repository secret now; do not write it to a file.
```

Edit `/etc/app-dist/dist-publisher.env`:

- `DIST_BASE_URL=https://download.<main-domain>`
- `DIST_TOKENS=mytoken=<sha256-of-token>` (one entry per product, comma separated)
- `DIST_PRODUCT_NAMES=mytoken=MyToken` (optional initial display name)
- `DIST_ADMIN_PASSWORD_HASH='$argon2id$...'` (recommended Argon2id PHC admin
  verifier; generate with the `genhash` helper in section 4.1.7, single-quote
  it) **or** legacy `DIST_ADMIN_TOKEN_SHA256=<sha256-of-admin-password>`
  (optional; enables `/admin` and `/api/v1/admin/*`; legacy hash generated
  with `printf '%s' 'your-admin-password' | sha256sum | awk '{print $1}'` —
  `shasum -a 256` on macOS — and transparently upgraded on first login; only
  the verifier goes in the env file, never the plaintext in the repository or
  logs; leave both unset to keep the management API disabled)
- `DIST_TRUSTED_PROXIES` (optional, default `127.0.0.0/8,::1`; trusted proxy
  CIDRs/IPs whose forwarding headers are honored for client IP extraction).
  Setting this variable **replaces** (does not append to) the default loopback
  list: include `127.0.0.0/8,::1` explicitly if loopback OpenResty remains
  trusted, and add the OpenResty bridge-container subnet/address if applicable.
  Multi-hop/CDN deployments should trust only the innermost proxy and have it
  overwrite `X-Real-IP` with the real client address.
- `DIST_ADMIN_STATIC_DIR` (optional, default `/usr/local/share/dist-admin`;
  directory with the built admin SPA `index.html` + `assets/`)
- Leave `DIST_SERVE_STATIC` unset/false in production.

Install the binary and systemd unit:

```bash
sudo install -m 755 -o root -g root dist-publisher /usr/local/bin/dist-publisher
sudo install -m 644 deploy/dist-publisher.service /etc/systemd/system/dist-publisher.service
sudo systemctl daemon-reload
sudo systemctl enable --now dist-publisher
```

Verify the service:

```bash
systemctl status dist-publisher --no-pager
journalctl -u dist-publisher -n 50 --no-pager
ss -ltnp | grep 8081            # must show 127.0.0.1:8081 only
curl -fsS http://127.0.0.1:8081/api/v1/health   # {"status":"ok"}
```

If it fails to start, check: env file permissions/syntax, `/srv/app-dist`
ownership (`appdist:appdist`), hash length (64 hex), and `journalctl`.

## 4.1 Docker Compose deployment (alternative to sections 3–4)

Instead of installing the binary and systemd unit (sections 3–4), run
dist-publisher as a hardened container with Docker Compose. This requires
Docker Engine with the Compose v2 plugin (`docker compose`) on the host; the
image is built locally from this repository's root `Dockerfile`
(multi-stage `golang:1.22-alpine` static binary with `CGO_ENABLED=0` +
`node:22-alpine` build of `admin-web/` → `alpine:3.20` runtime, non-root user
`appdist` UID/GID `10001`; the built SPA is copied to
`/usr/local/share/dist-admin` and `DIST_ADMIN_STATIC_DIR` defaults there).
The systemd deployment remains supported; pick one or the other per host.

### 4.1.1 Prepare directories and configuration

The container runs as UID/GID `10001` and writes under `/srv/app-dist`
(`admin/`, `files/`, `manifests/`, `profiles/`, `products/`, `settings/`,
`analytics/`, `public/`, `tmp/`). `deploy/docker-compose.yml`
bind-mounts host `/srv/app-dist` there by default; override the host path with
`DIST_HOST_DATA_DIR=/path` (shell environment or `deploy/.env`).

```bash
# Data root owned by the container user. dist-publisher creates and chmods
# the subdirectories on startup (dirs 0755; tmp/products/settings/analytics/
# admin 0700; output files are written with explicit 0644, product registry,
# analytics and admin/password.json files 0600), so pre-creating them is
# optional but makes ownership explicit and is required if you want OpenResty
# to read them right away.
sudo install -d -m 755 -o 10001 -g 10001 \
  /srv/app-dist /srv/app-dist/files /srv/app-dist/manifests \
  /srv/app-dist/profiles /srv/app-dist/public /srv/app-dist/public/p
sudo install -d -m 700 -o 10001 -g 10001 /srv/app-dist/tmp /srv/app-dist/products /srv/app-dist/settings /srv/app-dist/analytics /srv/app-dist/admin
# Equivalent, if the directory already exists (e.g. migrating from systemd):
#   sudo chown -R 10001:10001 /srv/app-dist

# Env file loaded by compose (gitignored, mode 600). Verifiers only.
install -m 600 deploy/dist-publisher.env.example deploy/dist-publisher.env
```

Edit `deploy/dist-publisher.env`:

- `DIST_BASE_URL=https://download.<main-domain>`
- `DIST_TOKENS=mytoken=<sha256-of-token>` (one entry per product)
- `DIST_PRODUCT_NAMES=mytoken=MyToken` (optional initial display name)
- `DIST_ADMIN_PASSWORD_HASH='$argon2id$...'` (recommended Argon2id PHC verifier;
  see section 4.1.7 for generation) **or** legacy
  `DIST_ADMIN_TOKEN_SHA256=<sha256-of-admin-password>` (optional; enables the
  management console and `/api/v1/admin/*`; when both are set the PHC hash
  wins)
- `DIST_TRUSTED_PROXIES` (optional, default `127.0.0.0/8,::1`; trusted proxy
  CIDRs/IPs whose `X-Real-IP`/`X-Forwarded-For` headers are honored for client
  IP extraction). Setting it **replaces** the default list: explicitly include
  `127.0.0.0/8,::1` when loopback OpenResty is also trusted, and add the
  OpenResty container/network subnet when OpenResty runs in a
  bridge-networked Docker container. Trust only the innermost proxy in
  multi-hop/CDN deployments and have it overwrite `X-Real-IP`.
- `DIST_ADMIN_STATIC_DIR` (optional, default `/usr/local/share/dist-admin`,
  where the image already bakes in the built `admin-web` SPA)
- Compose loads the whole `env_file` into the container, so
  `DIST_ADMIN_PASSWORD_HASH`, `DIST_ADMIN_TOKEN_SHA256`,
  `DIST_TRUSTED_PROXIES` and `DIST_ADMIN_STATIC_DIR` need no edit to
  `deploy/docker-compose.yml`.
- Keep `DIST_LISTEN_ADDR=127.0.0.1:8081` and `DIST_DATA_DIR=/srv/app-dist`
  unchanged. Compose's `environment:` overrides `DIST_LISTEN_ADDR` to
  `0.0.0.0:8081` inside the container and pins `DIST_DATA_DIR=/srv/app-dist`
  (the container-side mount point).
- Keep `DIST_SERVE_STATIC` unset/false for OpenResty option ① below, or set
  `DIST_SERVE_STATIC=true` for option ②.

The file must live at `deploy/dist-publisher.env` because compose resolves
`env_file: ./dist-publisher.env` relative to `deploy/docker-compose.yml`.
Never commit it — `*.env` is gitignored (only `*.env.example` is tracked).

### 4.1.2 Build and start

To run a prebuilt image published to Docker Hub instead of building locally,
see section 4.2. To build locally, from the repository root:

```bash
# Optional: stamp the binary, startup log and OCI label with a version
DIST_IMAGE_VERSION="$(git describe --tags --always --dirty)" \
  docker compose -f deploy/docker-compose.yml up -d --build
# or simply:
docker compose -f deploy/docker-compose.yml up -d --build
```

The compose file provides:

- build context: repository root (`..`) with `Dockerfile` at the root (the
  root `.dockerignore` whitelists `server/` plus the `admin-web/` build inputs
  — `package.json`, `package-lock.json`, `index.html`, `tsconfig.json`,
  `vite.config.ts` and `src/` — and excludes `admin-web/node_modules`,
  `admin-web/dist` and local artifacts);
- container listens on `0.0.0.0:8081`; host port is published only on
  loopback: `127.0.0.1:${DIST_HOST_PORT:-8081}:8081` (override with
  `DIST_HOST_PORT=...`);
- data volume `${DIST_HOST_DATA_DIR:-/srv/app-dist}:/srv/app-dist`;
- `restart: unless-stopped`, `stop_grace_period: 30s`;
- `read_only: true` root filesystem + a 16 MiB `tmpfs` on `/tmp`
  (uploads stream to `/srv/app-dist/tmp` and atomic writes land beside their
  targets under `/srv/app-dist`, so the tmpfs is only a safety net);
- `cap_drop: [ALL]` and `security_opt: [no-new-privileges:true]`;
- healthcheck `wget -qO- http://127.0.0.1:8081/api/v1/health` every 15 s
  (same as the image's `HEALTHCHECK` and the systemd setup's health probe);
- `json-file` log rotation (10 MiB × 5 files).

### 4.1.3 Verify

```bash
docker compose -f deploy/docker-compose.yml ps             # Up ... (healthy)
docker inspect --format '{{.State.Health.Status}}' dist-publisher   # healthy
curl -fsS http://127.0.0.1:8081/api/v1/health              # {"status":"ok"}
ss -ltnp | grep 8081                                       # 127.0.0.1:8081 only
docker compose -f deploy/docker-compose.yml logs --tail=50 dist-publisher
```

Startup logs show `addr`, `data_dir`, `products`, `serve_static` and
`version`; request logs show method/path/status — never tokens or
`Authorization` headers; `/api/v1/admin/*` access logs use a hashed client
id instead of the remote address.

Optional publish smoke against the loopback port (works in either OpenResty
mode; it writes into `/srv/app-dist`):

```bash
export DIST_BASE_URL="http://127.0.0.1:8081"
export DIST_TOKEN="<plaintext token>"
printf 'test release notes\n' > /tmp/notes.md
scripts/publish-dist.sh \
  --product mytoken --platform mac --channel stable --version 0.0.1 \
  --arch arm64 --file ./test.dmg --notes-file /tmp/notes.md

# With DIST_SERVE_STATIC=false the read paths are served by OpenResty (not on
# 8081); with DIST_SERVE_STATIC=true they answer on 8081 as well:
curl -fsS http://127.0.0.1:8081/manifests/mytoken/mac/stable/latest.json
curl -fsS http://127.0.0.1:8081/p/mytoken/
# In both modes the files are in the host data directory:
ls -la /srv/app-dist/manifests/mytoken/mac/stable/
```

### 4.1.4 OpenResty integration — two options

The OpenResty template `deploy/openresty/app-dist.conf` works for both
options (it proxies `/admin` and all `/api/` methods to Go, which validates
methods per endpoint, and serves `/manifests/` `/files/` `/p/` as static
aliases). Choose the option that matches where OpenResty runs.

#### Option ① (recommended): static `alias` + `/api/` reverse proxy

Keep `DIST_SERVE_STATIC=false` (default) and use `deploy/openresty/app-dist.conf`
as described in section 5:

- OpenResty serves `/manifests/`, `/files/` and `/p/` directly from
  `/srv/app-dist/...` on the host — it must be able to read the directory
  (directories 0755, files 0644; dist-publisher sets these modes itself). The
  template also sets the security headers for those static locations; if the
  online config was hand-edited, follow the sync checklist in section 4.1.8;
- OpenResty proxies `/api/` (including `/api/v1/health` and
  `/api/v1/admin/*`) and `/admin` to `http://127.0.0.1:8081`, where compose
  publishes the container port on host loopback (the management SPA is baked
  into the image at `/usr/local/share/dist-admin`, so OpenResty does not need
  the data directory to serve `/admin`);
- if OpenResty itself runs in a container, mount the same host directory into
  it read-only at the same path
  (`-v /srv/app-dist:/srv/app-dist:ro`), and see the networking note below for
  the `/api/` proxy target.

#### Option ②: container serves the read paths (`DIST_SERVE_STATIC=true`)

Use this when OpenResty runs in a container and/or you do not want to mount
`/srv/app-dist` into OpenResty. Set in `deploy/dist-publisher.env`:

```ini
DIST_SERVE_STATIC=true
```

and recreate the container so the env change takes effect:

```bash
docker compose -f deploy/docker-compose.yml up -d --force-recreate
```

dist-publisher now serves `GET`/`HEAD` for `/manifests/`, `/files/` and `/p/`
itself:

- `/files/` responses carry `Cache-Control: public, max-age=31536000,
  immutable`; `/manifests/` and `/p/` carry `Cache-Control: no-cache`; all
  include `X-Content-Type-Options: nosniff` and the same CSP /
  X-Frame-Options / Referrer-Policy / Permissions-Policy headers as the
  OpenResty template, plus HSTS over HTTPS (see section 4.1.8);
- `http.ServeContent` adds `Content-Length`, `Last-Modified`, conditional
  requests (`If-Modified-Since`) and `Range` / `206 Partial Content`, so
  large installer downloads and resume work;
- read paths are strictly read-only: any method other than `GET`/`HEAD`
  returns `405`, directory listings are never generated, unknown paths return
  `404`, and path traversal is rejected;
- `/api/v1/health` is unaffected.

OpenResty then reverse-proxies the whole `download.<main-domain>` host to the
container, letting Go validate `/api/` methods per endpoint and keeping read paths GET/HEAD-only:

```nginx
# http {} context: define each zone exactly once across the whole config.
limit_req_zone $binary_remote_addr zone=admin_login:10m rate=10r/m;
limit_req_zone $binary_remote_addr zone=appdist_telemetry:10m rate=2r/s;
limit_req_zone $binary_remote_addr zone=appdist_static_read:10m rate=20r/s;
limit_conn_zone $binary_remote_addr zone=appdist_public_conn:10m;

server {
    listen 443 ssl http2;
    server_name download.example.com;                 # placeholder
    ssl_certificate     /etc/openresty/ssl/download.example.com.fullchain.pem;
    ssl_certificate_key /etc/openresty/ssl/download.example.com.key;
    # ... remaining TLS settings as in deploy/openresty/app-dist.conf ...

    client_max_body_size 1024m;        # matches the publish body limit
    autoindex off;
    limit_conn appdist_public_conn 50; # connections per client address

    location = /api/v1/health {
        limit_except GET HEAD { deny all; }
        proxy_pass http://127.0.0.1:8081;             # see networking note
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    }

    # Management login: buffer the tiny JSON body before proxying so slow
    # bodies never reach Go's login body-read deadline; sync limit_req_zone +
    # limit_req from section 4.1.8 (http {} + this exact location).
    location = /api/v1/admin/login {
        limit_req zone=admin_login burst=5 nodelay;
        limit_req_status 429;
        client_max_body_size 16k;
        proxy_request_buffering on;
        client_body_timeout 10s;
        proxy_read_timeout 30s;
        proxy_send_timeout 30s;
        proxy_pass http://127.0.0.1:8081;             # see networking note
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    }

    # Public telemetry: exact-match edge throttle + tight body/read timeouts
    # matching deploy/openresty/app-dist.conf (section 4.1.8 item 10). Keep
    # client_max_body_size slightly above Go's 4 KiB limit so Go returns its
    # JSON 413 error; proxy_request_buffering buffers the tiny JSON body.
    location = /api/v1/telemetry {
        limit_req zone=appdist_telemetry burst=20 nodelay;
        limit_req_status 429;
        client_max_body_size 8k;
        client_body_timeout 10s;
        proxy_request_buffering on;
        proxy_read_timeout 30s;
        proxy_send_timeout 30s;
        proxy_pass http://127.0.0.1:8081;             # see networking note
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    }

    # Publish/rollback + management API: Go validates methods per endpoint
    # (GET/HEAD/POST/PUT/PATCH/DELETE); uploads are streamed, aligned timeouts
    # (client_body_timeout/proxy_send_timeout stay long for large uploads).
    location /api/ {
        client_body_timeout 300s;
        proxy_request_buffering off;
        proxy_buffering off;
        proxy_read_timeout 180s;
        proxy_send_timeout 600s;
        proxy_http_version 1.1;
        proxy_pass http://127.0.0.1:8081;             # see networking note
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    }

    # Management SPA served by dist-publisher from DIST_ADMIN_STATIC_DIR.
    location /admin {
        proxy_http_version 1.1;
        proxy_pass http://127.0.0.1:8081;             # see networking note
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    }

    location = / { return 302 /p/mytoken/; }          # placeholder product

    # Read paths served by dist-publisher (GET/HEAD only), including
    # /manifests/, /files/ and /p/; throttle at the edge alongside Go's
    # counters (over limit Go still serves files and only skips counting).
    location / {
        limit_except GET HEAD { deny all; }
        limit_req zone=appdist_static_read burst=60 nodelay;
        limit_req_status 429;
        proxy_http_version 1.1;
        proxy_pass http://127.0.0.1:8081;             # see networking note
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    }
}
```

> **Security-header note for this simplified example:** Go responses already
> carry the security headers, but nginx-generated responses in this snippet
> (the `location = /` 302, `limit_except` 403s, `limit_req` 429s,
> `client_max_body_size` 413s, and 502/504 proxy errors) do not. Add the
> section 4.1.8 `add_header ... always` set and matching `proxy_hide_header`
> directives to these locations (including the exact telemetry and login
> locations), or use `deploy/openresty/app-dist.conf` directly.
>
> **Login/telemetry-throttle note for this simplified example:** the snippet
> includes exact `location = /api/v1/admin/login` (`proxy_request_buffering
> on;`, zone `admin_login`, burst 5) and `location = /api/v1/telemetry` (zone
> `appdist_telemetry`, burst 20, 4-8 KiB buffered body, tight timeouts), plus
> zone definitions at the top. Keep these in sync with section 4.1.8 when
> using option ②. Go still parses the login body before reserving any
> in-flight capacity, enforces a 5 s login body read deadline, caps in-flight
> reservations at 2 per IP and enforces per-IP/account/global limits
> (including Bearer auth); telemetry retains Go's 4 KiB JSON validation
> (including JSON `413`), 120/min/IP + global ceiling. Note that probing
> `/api/v1/admin/login` or `/api/v1/telemetry` (even GET/HEAD 405 checks)
> also consumes the corresponding `limit_req` slots.

Caching note for option ②: dist-publisher sets the same cache headers as the
template, but has no gzip or `sendfile`/`aio` tuning; for very busy download
hosts option ① remains the better choice. Both options keep the container
port published only on `127.0.0.1`.

**OpenResty/container networking note.** `127.0.0.1:8081` is the host loopback
where compose publishes the port. That works directly when OpenResty runs on
the host (or in a container with `network_mode: host` on Linux). If OpenResty
runs in a bridge-networked container, `127.0.0.1` there is the OpenResty
container itself — instead put both containers on a shared Docker network and
proxy to the compose service name `http://dist-publisher:8081`:

```yaml
# deploy/docker-compose.yml (or a compose override)
networks:
  default:
    name: app-dist
```

```bash
docker network connect app-dist <openresty-container>
# in the OpenResty container's own compose file:
#   networks: { app-dist: { external: true } }
```

Inside that user-defined network dist-publisher listens on `0.0.0.0:8081` and
is reachable as `dist-publisher:8081`; the host publish stays loopback-only,
so the container port is not exposed publicly. (Using the Docker bridge
gateway/host IP does not work for a port published on `127.0.0.1` only.)

With the OpenResty bridge container, the TCP peer seen by dist-publisher is the
OpenResty container address (not loopback), so forwarding headers are ignored
unless that address is trusted: set `DIST_TRUSTED_PROXIES` to include the
shared network's fixed subnet (see `docker network inspect app-dist` →
`IPAM.Config.Subnet`) or the container IP. Setting the variable replaces the
loopback default, so explicitly keep `127.0.0.0/8,::1` if loopback OpenResty
or local tools are also trusted (for example
`DIST_TRUSTED_PROXIES=172.18.0.0/16,127.0.0.0/8,::1`). Otherwise
`X-Real-IP`/`X-Forwarded-For` are not used and login/telemetry rate limits and
fingerprints key on the proxy IP. Untrusted clients still cannot spoof those
headers; in multi-hop/CDN deployments trust only the innermost proxy and have
it overwrite `X-Real-IP` with the real client address.

### 4.1.5 Updating the image

```bash
git pull --ff-only
DIST_IMAGE_VERSION="$(git describe --tags --always --dirty)" \
  docker compose -f deploy/docker-compose.yml up -d --build
docker compose -f deploy/docker-compose.yml ps
curl -fsS http://127.0.0.1:8081/api/v1/health
```

To update from a published Docker Hub image instead of rebuilding locally, see
section 4.2.3 (`pull` + `up -d --no-build --force-recreate` with an explicit
`DIST_IMAGE_TAG`); `--force-recreate` reloads `deploy/dist-publisher.env` when
you add or change variables such as `DIST_ADMIN_PASSWORD_HASH`,
`DIST_ADMIN_TOKEN_SHA256` or `DIST_TRUSTED_PROXIES`.

`up -d --build` rebuilds the image and recreates the changed container; the
bind-mounted `/srv/app-dist` and `deploy/dist-publisher.env` are untouched, so
manifests, installers, landing pages and token hashes are preserved. Downtime
is a few seconds (the host port is loopback-only anyway).

Tag images before updating so you can roll back:

```bash
docker tag applish/dist-publisher:latest \
  applish/dist-publisher:v0.0.1
```

### 4.1.6 Backup and rollback (Docker Compose)

Backups back up the same host paths as section 7:

```bash
STAMP="$(date +%Y%m%d-%H%M%S)"
sudo install -d -m 700 /var/backups/app-dist
sudo tar -czf "/var/backups/app-dist/manifests-$STAMP.tar.gz" -C /srv/app-dist manifests profiles analytics public admin
sudo tar -czf "/var/backups/app-dist/config-$STAMP.tar.gz" -C deploy dist-publisher.env
# admin/ holds only password.json (Argon2id hash + legacy fingerprint, 0600);
# restoring it is optional — a legacy login/upgrade regenerates it when writable.
# Optional off-box copy of the large artifacts:
# rsync -a /srv/app-dist/files/ backup-host:/backups/app-dist/files/
```

Restore `manifests/`/`public/` from a backup:

```bash
docker compose -f deploy/docker-compose.yml stop
sudo tar -xzf /var/backups/app-dist/manifests-<stamp>.tar.gz -C /srv/app-dist
sudo chown -R 10001:10001 /srv/app-dist
docker compose -f deploy/docker-compose.yml up -d --no-build
```

- **Stop without losing data**:
  `docker compose -f deploy/docker-compose.yml down` removes the container
  and compose network but keeps the host data directory `/srv/app-dist` (or
  `DIST_HOST_DATA_DIR`) and `deploy/dist-publisher.env`. Never pass `-v`
  (`down -v` is not needed; the data volume is a bind mount, and `-v` would
  drop any named volumes you add later).
- **Roll back the service image** to a previous revision or tag:

  ```bash
  git checkout <previous-tag-or-commit>
  DIST_IMAGE_TAG="v0.0.1" DIST_IMAGE_VERSION="v0.0.1" \
    docker compose -f deploy/docker-compose.yml up -d --build
  # or, with an image you tagged earlier:
  DIST_IMAGE_TAG="v0.0.1" docker compose -f deploy/docker-compose.yml up -d --no-build
  # or, with a published Docker Hub image (section 4.2.3):
  DIST_IMAGE_REPO="<DOCKERHUB_USERNAME>/applish" DIST_IMAGE_TAG="0.1.0" \
    docker compose -f deploy/docker-compose.yml pull && \
  DIST_IMAGE_REPO="<DOCKERHUB_USERNAME>/applish" DIST_IMAGE_TAG="0.1.0" \
    docker compose -f deploy/docker-compose.yml up -d --no-build
  ```

  Then verify `curl -fsS http://127.0.0.1:8081/api/v1/health`. Manifests are
  plain JSON, so a bad publish can also be reverted with
  `POST /api/v1/rollback` (section 6) or by restoring `manifests/` from backup.
- **Remove the Docker deployment entirely (keep data)**:

  ```bash
  docker compose -f deploy/docker-compose.yml down
  docker image rm applish/dist-publisher:latest   # optional
  ```

  `/srv/app-dist` and `deploy/dist-publisher.env` remain for inspection or a
  later re-enable; remove the OpenResty config per section 8 if it was added.

### 4.1.7 Management console (`/admin`) and admin API

The management console is an optional, separately built SPA served by
dist-publisher from `DIST_ADMIN_STATIC_DIR` (default
`/usr/local/share/dist-admin`; the integration image 0.2.0+ copies the
built `admin-web/dist` there). Enable the API by configuring an admin password
verifier in the env file (never the plaintext), preferably Argon2id:

```bash
# Recommended: Argon2id PHC hash (reads one line from stdin; requires >= 12 chars)
cd server
printf 'Admin password (>=12 chars): '; read -rs ADMIN_PASSWORD; echo
printf '%s\n' "$ADMIN_PASSWORD" | go run ./internal/admin/genhash
unset ADMIN_PASSWORD
```

```ini
# Copy the printed PHC value single-quoted so '$' stays literal:
DIST_ADMIN_PASSWORD_HASH='$argon2id$v=19$m=65536,t=3,p=4$<base64-salt>$<base64-key>'
# optional: DIST_ADMIN_STATIC_DIR=/usr/local/share/dist-admin
# optional: DIST_TRUSTED_PROXIES=127.0.0.0/8,::1
```

The helper trims one line, rejects empty/multiline passwords shorter than 12
runes and prints only the PHC string (defaults: 64 MiB memory, t=3, p=4,
16-byte salt, 32-byte key). Accepted PHC bounds enforced at startup and for
upgrade-file hashes: `m` 16384–262144 KiB (16–256 MiB), `t` 2–10, `p` 1–8,
salt 8–64 bytes, key 16–64 bytes; weak or oversized parameters are rejected.
Use a strong unique password; never put plaintext in the env file, repository
or logs. Keep single quotes in `env_file`/shell so `$argon2id$...` is not
interpreted as variable expansion.

**Legacy compatibility (`DIST_ADMIN_TOKEN_SHA256`, 64 lowercase hex =
SHA-256 of the admin password)** remains fully supported; existing deployments
need no password reset:

```bash
printf '%s' 'your-admin-password' | sha256sum | awk '{print $1}'   # macOS: shasum -a 256
```

```ini
DIST_ADMIN_TOKEN_SHA256=<64 lowercase hex>
```

On the first successful legacy login the server derives an Argon2id hash from
the verified password and atomically writes `<DataDir>/admin/password.json`
(directory `0700`, file `0600`):
`{"schemaVersion":1,"algorithm":"argon2id","hash":"$argon2id$...","legacySHA256Fingerprint":"<hex>","updatedAt":"..."}`
where the fingerprint is
`sha256("applish-admin-legacy-sha256:" + normalizedHex)`; no plaintext and no
legacy SHA-256 is stored in the file. Subsequent logins verify the Argon2id
hash first. Changing `DIST_ADMIN_TOKEN_SHA256` changes the fingerprint, so the
old upgrade file is ignored and overwritten on the next successful legacy
login. A corrupt/unreadable upgrade file or an unwritable
`<DataDir>/admin` logs a warning and falls back to legacy SHA-256 verification
(login still succeeds; a corrupt file is repaired on a later successful login
when writable; upgrade files larger than 64 KiB are rejected and repeated
corrupt/read-only warnings are throttled to once per 30 seconds). If
`DIST_ADMIN_PASSWORD_HASH` is set it takes precedence and
the upgrade file is neither read nor written; when both env vars are set the
PHC hash wins and the legacy hash is ignored.

Restart / recreate the container so the env change takes effect:

```bash
# After editing deploy/dist-publisher.env (e.g. adding DIST_ADMIN_PASSWORD_HASH):
docker compose -f deploy/docker-compose.yml up -d --force-recreate
# Verify /admin in a browser: https://download.<main-domain>/admin
```

For a systemd binary install, place the built `admin-web/dist` files in
`/usr/local/share/dist-admin` (readable by `appdist`) or point
`DIST_ADMIN_STATIC_DIR` elsewhere, and make sure the OpenResty template's
`/admin`, `/api/` and exact `/api/v1/admin/login` locations are present
(`deploy/openresty/app-dist.conf`). The Docker image already contains the
built SPA at the default path, so `DIST_ADMIN_STATIC_DIR` normally needs no
change.

To upgrade an existing Docker Compose deployment from a published image,
update `deploy/dist-publisher.env` first (add `DIST_ADMIN_PASSWORD_HASH` or
keep `DIST_ADMIN_TOKEN_SHA256`), then pull and recreate the container, and sign
in again at `https://download.<main-domain>/admin` (the session cookie was
renamed to `__Host-dist_admin_session`, so all admins must re-authenticate
once):

```bash
DIST_IMAGE_REPO="<DOCKERHUB_USERNAME>/applish" DIST_IMAGE_TAG="<version>" \
  docker compose -f deploy/docker-compose.yml pull && \
DIST_IMAGE_REPO="<DOCKERHUB_USERNAME>/applish" DIST_IMAGE_TAG="<version>" \
  docker compose -f deploy/docker-compose.yml up -d --force-recreate
curl -fsS https://download.<main-domain>/api/v1/health   # {"status":"ok"}
```

Put only the verifier in `deploy/dist-publisher.env`; never commit, log or
store the plaintext admin password.

- Without `DIST_ADMIN_PASSWORD_HASH` or `DIST_ADMIN_TOKEN_SHA256`,
  `/api/v1/admin/*` returns `503 admin_not_configured` and `/admin` shows a
  friendly installation hint page; publishing, rollback and static reads are
  unaffected.
- Without built static files, `/admin` returns a friendly
  `503 管理后台尚未安装` hint page (no filesystem paths are exposed).
- Sessions are held in memory (12 h TTL, no idle extension, max 100);
  restarting the service logs everyone out. Cookie:
  `__Host-dist_admin_session=<hex>; Path=/; HttpOnly; SameSite=Strict; Secure;
  Max-Age=43200` with no `Domain` (`Secure` is always sent as required by the
  `__Host-` prefix). The old `dist_admin_session` cookie is ignored; logout
  clears the new cookie only when a valid cookie session existed (no-session,
  invalid-session and Bearer logout remain idempotent `204` without
  `Set-Cookie`). Browser login requires HTTPS (the `Secure` cookie is not sent
  over plain HTTP; for local development terminate TLS or use Bearer scripts).
- Login limits apply to both password login and Bearer verification and use
  atomic in-flight reservations immediately before Argon2id runs: per-IP 10
  failures / 5 min (success resets that IP), account exponential backoff after
  10 consecutive failures (30 s, 60 s, 120 s, 240 s, each lock capped at 5 min;
  continued failures across lock expiry can maintain a 5 min lock
  indefinitely; locked attempts return `429` + `Retry-After`, are not counted,
  and each lock auto-expires — no permanent lockout), and a global ceiling of
  30 failures / rolling 5 min across all clients. Login bodies (8 KiB cap) are
  read with a 5 s per-request Go read deadline and parsed before any `Begin`
  reservation, so malformed/oversized/slow bodies return 400/413 without
  holding capacity or counting as failures. Per-IP in-flight reservations are
  capped at 2 so one IP cannot occupy the shared account/global budget; in-flight
  saturation returns `429 rate_limited` with distinct concurrent/busy wording,
  `Retry-After: 1` and `result=busy` logs (no failure count). Failed Bearer
  credentials return `401 unauthorized` and share the same counters/logs;
  Argon2id verification is bounded to 4 concurrent evaluations. Blocked/busy
  warnings are throttled per event/result (one per 10 s — `consecutive_failures`
  is logged for rate-limited blocks, `in_flight` for busy blocks). Accepted
  trade-off (M-2): an external attacker can keep failing across lock expiry
  and cause availability DoS; each lock is ≤5 min, but sustained occasional
  failures can maintain a 5-minute lock indefinitely (see `docs/protocol.md`).
  Go deliberately has no global `ReadTimeout` (uploads set per-request
  `UploadTimeout` deadlines; login uses the 5 s deadline above), so keep the
  proxy login body buffering (`proxy_request_buffering on;`) and edge throttle
  synced as defense in depth. The client IP is resolved only from trusted
  proxies in `DIST_TRUSTED_PROXIES` (default loopback `127.0.0.0/8,::1`;
  setting the variable replaces, not appends to, the default list): a valid
  `X-Real-IP` wins, else `X-Forwarded-For` is walked right-to-left skipping
  trusted proxies, else the socket peer; untrusted peers cannot spoof headers.
  If OpenResty runs in a bridge-networked container, set
  `DIST_TRUSTED_PROXIES` to include its network subnet/address plus
  `127.0.0.0/8,::1` if loopback is also used (see section 4.1.4), or every
  client will share the proxy IP and the same rate-limit bucket. Login outcome
  and Bearer failure/blocked logs and `/api/v1/admin/*` access logs are
  redacted (hashed `client` id, `result`, failure/in-flight count — never
  plaintext IP, password, hash, cookie or CSRF token; Bearer success produces
  only the access log); `/admin` static pages and other request paths keep the
  legacy socket-peer `remote` field except telemetry/static paths which omit
  it. The 16-hex client hash is for correlation/redaction, not cryptographic
  anonymization of IPv4 space. OpenResty adds its own login `limit_req`
  (10 req/min + burst 5, status 429) with explicit `proxy_request_buffering
  on;`; keep it in sync per section 4.1.8.
- Cookie-authenticated writes (`POST`/`PUT`/`PATCH`/`DELETE`) require same-origin
  `Origin` (or same-origin `Referer` fallback) matching `DIST_BASE_URL` or the
  request scheme+Host, plus the session-bound `X-CSRF-Token` returned as
  `csrfToken` by login/`GET /session`. Failures return `403
  csrf_origin_mismatch` / `403 csrf_token_invalid`; rejected cookie logout
  keeps the session. `admin-web` stores the token in memory, sends it on
  fetch/XHR writes and refreshes/retries once on `csrf_token_invalid`. JSON
  write endpoints with a body require `Content-Type: application/json`
  (`415 unsupported_media_type` otherwise); bodyless requests, GET reads and
  multipart icon/publish uploads are exempt from the JSON rule but multipart
  cookie writes still need Origin+CSRF. Pure `Authorization: Bearer <admin
  password>` calls (no session cookie) are exempt from Origin/CSRF and remain
  multipart-compatible; they still enforce Content-Type and share the atomic
  LoginGuard limits/reservations with password login (`429 rate_limited` +
  `Retry-After` when blocked).
- OpenResty proxies `/admin`, all `/api/` methods, and the exact
  `/api/v1/admin/login` throttle; Go validates methods per endpoint. Uploaded
  icons are served from `/p/<product>/assets/icon-<sha12>.<png|jpg>` with
  immutable caching.
- Product profiles (`/srv/app-dist/profiles/<product>.json`), uploaded icons
  (`/srv/app-dist/public/p/<product>/assets/`) and the optional Argon2id
  upgrade record (`/srv/app-dist/admin/password.json`, 0600, no plaintext)
  live in the data directory — include `profiles/`,
  `public/p/<product>/assets/` (and optionally `admin/`) in backups (section 7).
  `admin/password.json` can be regenerated by a successful legacy login, but
  preserving it avoids an extra SHA-256 verification.

Role of the console: edit product name/tagline/website/releases links and
upload/remove the icon; edit release notes, mandatory flag, minimum supported
version, release page URL, asset display names and filenames (old URLs stay
valid after a rename); upload an installer to publish manually (stable updates
the public page, beta/preview do not); roll back / set the current version.

### 4.1.8 Security response headers and online OpenResty sync checklist

Every response now carries a path-specific security header policy, emitted by
the Go middleware (`server/internal/publish/security_headers.go`) for both
direct (`DIST_SERVE_STATIC=true` / option ②) and proxied responses, and by the
OpenResty template `deploy/openresty/app-dist.conf` for statically served
locations and nginx-generated errors. Both layers use the same values so a
request gets a single copy of each header.

| Path class | Paths | Content-Security-Policy | X-Frame-Options | Referrer-Policy |
| --- | --- | --- | --- | --- |
| Admin console | `/admin`, `/admin/*` (index, assets, manifest, hint pages, errors) | `default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; connect-src 'self'; font-src 'self'; manifest-src 'self'; base-uri 'self'; form-action 'self'; frame-ancestors 'none'; object-src 'none'` | `DENY` | `no-referrer` |
| Landing pages + icons | `/p/*` | `default-src 'none'; style-src 'unsafe-inline'; img-src 'self' data:; script-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'self'; object-src 'none'` | `SAMEORIGIN` | `strict-origin-when-cross-origin` |
| APIs, files, manifests, fallbacks | `/api/*`, `/files/*`, `/manifests/*`, other 404s | `default-src 'none'; frame-ancestors 'none'` | `DENY` | `no-referrer` |

All classes also send:

- `X-Content-Type-Options: nosniff`
- `Permissions-Policy: accelerometer=(), camera=(), geolocation=(), gyroscope=(), magnetometer=(), microphone=(), midi=(), payment=(), usb=(), interest-cohort=()` (clipboard stays available for the console copy-token buttons)
- `Strict-Transport-Security: max-age=31536000` — **only over HTTPS** (TLS or
  `X-Forwarded-Proto: https` from OpenResty; never on plain HTTP, even when
  `DIST_BASE_URL` is `https://…`), and intentionally **without**
  `includeSubDomains` / `preload`. The Go service trusts `X-Forwarded-Proto`
  like its existing `BaseURLForRequest` logic: keep port 8081 loopback-only
  and have OpenResty overwrite the header with `$scheme`. Port 80 → 443
  redirects belong in the proxy layer and are unchanged by this policy.
  (`DIST_TRUSTED_PROXIES`, default loopback and replaced when set, separately
  controls whether `X-Real-IP`/`X-Forwarded-For` are trusted for client-IP
  extraction in login/Bearer and telemetry limits, fingerprints and admin
  logs.)
- No `Access-Control-*` headers (CORS stays disabled).

Compatibility notes:

- `/admin/` now loads its theme bootstrap from the external same-origin
  `/admin/theme-init.js` (built from `admin-web/public/theme-init.js`) instead
  of an inline `<script>`, so `script-src 'self'` works; the hint pages /
  landing pages keep inline `<style>`, landing QR/favicon keep `data:` images,
  and console icon previews keep `blob:`. `npm run build` / `npm run check:dist`
  assert there are no inline scripts/handlers and that the external theme
  script still applies stored themes.
- **Deployment order and symptom:** rebuild/sync the admin `dist/` containing
  `/admin/theme-init.js` before enabling the new Go binary/OpenResty headers.
  If the new service or CSP is enabled while an old `dist/` (inline theme
  script) is still deployed, `script-src 'self'` blocks the inline script:
  the React console still works, but users with a stored light/dark theme may
  see a brief theme FOUC (flash of unstyled/wrong theme) on first paint.
- The landing page's `strict-origin-when-cross-origin` policy still sends the
  full `Referer` for same-origin links to `/files/*`, so download source
  attribution (`web` vs `app`) keeps working.
- Error responses (400/401/403/404/405/413/415/429/500/502/503/504),
  redirects, HEAD and 206 Range responses all carry their path class's
  headers.

#### Online OpenResty sync checklist (for operations; this repository does
not change production)

Online deployments may differ from this template (earlier checks suspected
whole-host proxying to Go is in use). Before or after deploying the new
image/config, confirm the online OpenResty (`openresty -T`) matches the
repository template:

1. **Determine the online mode.**
   - Whole host reverse-proxied to Go (equivalent to option ② /
     `DIST_SERVE_STATIC=true`): the redeployed Go binary emits all headers
     automatically. Still check online OpenResty does not strip, override or
     duplicate them (`proxy_hide_header` / `add_header` for CSP, XFO,
     Referrer-Policy, Permissions-Policy, HSTS, X-Content-Type-Options) and
     that `proxy_set_header X-Forwarded-Proto $scheme;` is set (and any
     client-supplied `X-Forwarded-Proto` is overwritten). Rebuild/redeploy the
     image so `/usr/local/share/dist-admin/theme-init.js` exists.
   - Static `alias` locations + `/api/`/`/admin` proxy (option ①): update the
     online server block from `deploy/openresty/app-dist.conf`. At minimum add
     the matching headers with `always` to `/manifests/`, `/files/`, `/p/`,
     the icon regex `location ~ ^/p/…/assets/icon-…`, `/api/v1/health`,
     `/api/`, the exact `/api/v1/admin/login` location (item 8), `location =
     /admin` + `location /admin/` (not bare `location /admin`), the hidden-file
     deny location, root redirect `location = /` and fallback `location /`.
     The template now has 13 location blocks including the exact login
     throttle; `security_headers_test.go` guards drift.
2. **Respect nginx `add_header` inheritance.** Any `location` that defines an
   `add_header` no longer inherits server-level `add_header` directives, so
   each location must repeat every header it needs (the template already
   does).
3. **Avoid duplicate proxy headers.** On `/api/`, `/api/v1/health`, and the
   `/admin` proxy locations, Go already sets the security headers. If the
   online location also sets them, add `proxy_hide_header` for all six headers
   (`Content-Security-Policy`, `X-Frame-Options`, `Referrer-Policy`,
   `Permissions-Policy`, `Strict-Transport-Security`,
   `X-Content-Type-Options`) and use the exact same values as the table/template
   (also keeps nginx-generated 403/413/502/504 responses covered).
4. **HSTS only on TLS.** Keep `Strict-Transport-Security: max-age=31536000` in
   the 443 server block only; do not add it to a port-80 server block. Keep it
   free of `includeSubDomains`/`preload`.
5. **Keep static cache headers and nosniff.** Do not drop the existing
   `Cache-Control` values; `/admin/assets/*` and `/p/*/assets/icon-*` stay
   immutable, index/landing/manifests stay revalidated.
6. **No CORS.** Do not add any `Access-Control-*` header.
7. **Admin files and rollout order.** If the admin SPA is mounted from a host
   directory rather than the image, rebuild `admin-web` (`npm run build`) and
   copy the new `dist/` (including `theme-init.js`) to
   `DIST_ADMIN_STATIC_DIR` **before** enabling the new Go/OpenResty service;
   otherwise see the deployment-order note above (stored-theme FOUC symptom).
8. **Login throttle (`limit_req_zone` + exact login location).** Ensure the
   `http {}` context (outside `server {}`) defines the login zone exactly once
   across the whole nginx config:
   ```nginx
   limit_req_zone $binary_remote_addr zone=admin_login:10m rate=10r/m;
   ```
   and that an exact-match location precedes `/api/` (nginx picks the exact
   match regardless of order, but keep it near `/api/` for readability):
   ```nginx
   location = /api/v1/admin/login {
       limit_req zone=admin_login burst=5 nodelay;
       limit_req_status 429;
       client_max_body_size 16k;
       proxy_request_buffering on;   # must not inherit /api/'s streaming off
       proxy_pass http://127.0.0.1:8081;
       proxy_http_version 1.1;
       proxy_set_header Host $host;
       proxy_set_header X-Forwarded-Proto $scheme;
       proxy_set_header X-Real-IP $remote_addr;
       proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
       # Repeat proxy_hide_header + the API-class add_header set from item 3
       # so nginx-generated 429/413 responses stay hardened too.
   }
   ```
   The Go service still parses the login body before reserving in-flight
   capacity, sets a 5 s login body read deadline, caps per-IP in-flight
   reservations at 2 and enforces per-IP/account/global limits when the online
   proxy has not been updated, but sync this layer (including explicit
   `proxy_request_buffering on;`; do not inherit `/api/`'s streaming `off`) to
   absorb floods and slow bodies at the edge as defense in depth. Keep
   rate/burst tuned for expected admin traffic (e.g. a NATed office), never
   remove the zone from the `http {}` context during normal operation, and
   check `openresty -T | grep -c 'zone=admin_login'` reports exactly 1. For
   rollback, the zone line and the exact login location must be removed
   together (see the rollback note below). The template has 13 location blocks
   including this exact login block and the exact `/api/v1/telemetry` block
   (item 9); drift is checked in
   `server/internal/publish/security_headers_test.go`.
9. **Public write/read path throttling and connection limits (PR-2).** The
   `http {}` context must also define the public zones exactly once across the
   whole config (next to `admin_login`):
   ```nginx
   limit_req_zone $binary_remote_addr zone=appdist_telemetry:10m rate=2r/s;
   limit_req_zone $binary_remote_addr zone=appdist_static_read:10m rate=20r/s;
   limit_conn_zone $binary_remote_addr zone=appdist_public_conn:10m;
   ```
   Apply the limits as in the template:
   - server context: `limit_conn appdist_public_conn 50;`;
   - exact `location = /api/v1/telemetry` (near `/api/`):
     `limit_req zone=appdist_telemetry burst=20 nodelay; limit_req_status 429;`
     `client_max_body_size 8k; client_body_timeout 10s;
     proxy_request_buffering on; proxy_read_timeout 30s;
     proxy_send_timeout 30s;` plus the same `proxy_set_header`/`proxy_hide_header`
     + API-class `add_header` set as item 3. Keep `client_max_body_size 8k`
     (slightly above Go's 4 KiB limit) so Go still returns its JSON
     `413 payload_too_large` error instead of an nginx HTML page;
   - static `alias` locations `/manifests/`, `/files/`, `/p/` and the icon
     regex location: `limit_req zone=appdist_static_read burst=60 nodelay;`
     (icon burst 120) and `limit_req_status 429;`. For option ② (whole host
     proxied to Go), add the same static-read `limit_req` to `location /`;
   - tighten timeouts on per-request exact locations: login keeps its existing
     `limit_req zone=admin_login burst=5 nodelay;` and
     `proxy_request_buffering on;` and adds `client_body_timeout 10s;
     proxy_read_timeout 30s; proxy_send_timeout 30s;`; `/api/` keeps long
     upload limits (`client_max_body_size 1024m; proxy_send_timeout 600s;`)
     with `client_body_timeout 300s; proxy_read_timeout 180s;`.
   The Go binary independently enforces its own public-path limits
   (telemetry 120/min/IP sliding + 6000/min global -> `429 rate_limited`;
   static download/check counting 120/min/IP + 6000/min global, which skips
   only the count above the limit and still serves the file/manifest), plus
   version normalization/key caps/size caps and batched analytics writes. The
   nginx layer is defense in depth for both deployment modes; sync it when the
   online config is being updated.
10. **Validate before reload.**
   ```bash
   openresty -t && openresty -s reload
   ```

Verify from outside (HTTPS) — each class must return its CSP/XFO/Referrer/
Permissions-Policy/nosniff plus HSTS, with no `Access-Control-*` and no
duplicate headers:

```bash
BASE="https://download.<main-domain>"
openresty -T | grep -c 'zone=admin_login'            # expect exactly 1
openresty -T | grep -c 'zone=appdist_telemetry'      # expect exactly 1
openresty -T | grep -c 'zone=appdist_static_read'    # expect exactly 1
openresty -T | grep -c 'zone=appdist_public_conn'    # expect exactly 1
for p in /api/v1/health /api/v1/admin/login /p/<product>/ /admin/ /manifests/<product>/mac/stable/latest.json; do
  echo "== $p"
  curl -sSI "$BASE$p" | grep -iE '^(HTTP/|content-security-policy:|x-frame-options:|referrer-policy:|permissions-policy:|strict-transport-security:|x-content-type-options:|access-control-)'
done
# Plain HTTP (e.g. loopback) must not carry HSTS:
curl -sSI "http://127.0.0.1:8081/api/v1/health" | grep -i '^strict-transport-security:' && echo BAD || true
# Admin theme bootstrap must be served by the same origin:
curl -fsS "$BASE/admin/theme-init.js" >/dev/null
```

`GET /api/v1/admin/login` returns `405` JSON with the API-class headers (no
failed-login attempt is sent); note that the probe still consumes an nginx
`limit_req` slot (`burst=5`), so do not loop the probe within a minute or it
will turn into an nginx 429 HTML response.

Rollback of this header/login-throttle hardening is configuration-only: revert
the Go middleware and the OpenResty location headers/login `limit_req`
(no data or API format changes). For OpenResty, remove the pair **together**
and validate before reload: delete the
`limit_req_zone $binary_remote_addr zone=admin_login:10m rate=10r/m;` line
from the `http {}` context **and** the exact
`location = /api/v1/admin/login { ... }` block (keep `/api/`). Deleting the
`limit_req_zone` while leaving the exact location that references
`zone=admin_login` fails `openresty -t`; deleting only the location leaves an
unused zone. The same pairing rule applies to the PR-2 zones: remove
`appdist_telemetry`/`appdist_static_read` with the exact
`location = /api/v1/telemetry` block / static `limit_req` lines, and remove
`appdist_public_conn` with the server `limit_conn` line, together. Run
`openresty -t && openresty -s reload` afterwards. If only the
Go binary is rolled back while the new OpenResty config stays, the exact login
location still proxies to the same backend and can remain. Rolling the Go
binary back to a pre-PR-3 build is emergency-only: the old binary only restores
the per-IP 10/5-minute limiter (no account exponential backoff, no global
failure ceiling, no atomic in-flight reservations, no Argon2 concurrency
bound, and Bearer verification bypasses login rate limiting), so the H-1/H-2
weaknesses return until rolling forward.

Rollback of the PR-3 admin auth hardening (session cookie rename, CSRF/Origin,
Content-Type, Argon2id env, trusted proxies) also needs no data migration:
`<DataDir>/admin/password.json` is ignored by older binaries (remove it only
if desired), manifests/profiles/analytics are untouched, and the previous
binary uses `DIST_ADMIN_TOKEN_SHA256` (its session cookie reverts to
`dist_admin_session`, so admins re-login once). Before rolling back, make sure
`DIST_ADMIN_TOKEN_SHA256` is still configured in the env file if you switched
to a PHC-only `DIST_ADMIN_PASSWORD_HASH`; after rolling forward again, legacy
logins transparently upgrade to Argon2id. Revert `DIST_TRUSTED_PROXIES` only
with its default loopback behavior in mind; older binaries ignore it.

#### PR-2 public write-surface hardening: config, behavior and online OpenResty difference list

The Go service now batches analytics writes under a dedicated analytics lock
and hardened debounce/version/key/file caps (see `deploy/dist-publisher.env.example`
and `docs/protocol.md` §5.13/§6.1/§11). New optional env vars (defaults are the
hardened path):

| Env var | Default | Purpose / rollback use |
| --- | --- | --- |
| `DIST_ANALYTICS_SYNC_WRITES` | `false` | `true` flushes immediately on every accepted heartbeat/count (still debounced/capped); rollback/debug switch from batched writes |
| `DIST_ANALYTICS_COUNTS_ENABLED` | `true` | `false` disables Go-side download/check counters while keeping static reads and telemetry normal |
| `DIST_ANALYTICS_FLUSH_INTERVAL` | `10s` | Periodic batch flush interval and max crash data-loss window |
| `DIST_ANALYTICS_FLUSH_BATCH` | `256` | Dirty-operation count that triggers an early flush |
| `DIST_ANALYTICS_DEBOUNCE` | `30s` | Per-install heartbeat debounce window (30–60s recommended) |
| `DIST_ANALYTICS_MAX_INSTALLS` / `_MAX_ACTIVE` | `20000` | Per-product install map / per-day active map caps (oldest evicted) |
| `DIST_ANALYTICS_MAX_UPDATES` | `2000` | Per-day update events cap (plus 4/install/day, 10m same-transition coalesce) |
| `DIST_ANALYTICS_MAX_CHECK_KEYS` / `_MAX_DOWNLOAD_KEYS` | `256` / `512` | Per-day counter key caps |
| `DIST_ANALYTICS_MAX_FILE_BYTES` | `16777216` | Hard per-file size cap (safety-net trimming) |

**Online OpenResty differences to sync for PR-2** (repository template
`deploy/openresty/app-dist.conf` is authoritative; this repository does not
edit production config — confirm and apply online separately):

1. `http {}` zones (unique names, defined once): `appdist_telemetry`
   (2r/s), `appdist_static_read` (20r/s), `appdist_public_conn`; keep
   `admin_login` from PR-3.
2. Server-level `limit_conn appdist_public_conn 50;`.
3. New exact `location = /api/v1/telemetry` (13th block): telemetry
   `limit_req` burst 20 status 429, `client_max_body_size 8k`,
   `client_body_timeout 10s`, `proxy_request_buffering on`,
   `proxy_read_timeout 30s`, `proxy_send_timeout 30s`, plus the same
   `proxy_hide_header` + API-class `add_header` set as other proxy locations.
4. Static locations `/manifests/`, `/files/`, `/p/` and icon regex:
   `limit_req zone=appdist_static_read burst=60 nodelay;` (icon burst 120) and
   `limit_req_status 429;`. For option ② (whole host proxied to Go), add the
   static-read `limit_req` on `location /` and keep the exact telemetry
   location.
5. Timeouts: login exact location adds `client_body_timeout 10s;
   proxy_read_timeout 30s; proxy_send_timeout 30s;` (keep PR-3's
   `proxy_request_buffering on;` and `limit_req zone=admin_login`); `/api/`
   changes to `client_body_timeout 300s; proxy_read_timeout 180s;` while
   keeping `client_max_body_size 1024m; proxy_send_timeout 600s;` and
   `proxy_request_buffering off;` for uploads. All PR-1/PR-3 headers and
   login throttling must remain as in the template.
6. Go-side protections (telemetry 120/min/IP sliding + 6000/min global; static
   count 120/min/IP + 6000/min global with count-only skip; version
   normalization; cap/debounce/batch) are effective even in the online
   `DIST_SERVE_STATIC=true` (whole-host Go) deployment; the OpenResty items
   above are defense in depth and can be synced without changing Go behavior.

Rollback of PR-2: configuration-only first — set
`DIST_ANALYTICS_SYNC_WRITES=true` to return to synchronous per-event writes
(still hardened with debounce/caps), or `DIST_ANALYTICS_COUNTS_ENABLED=false`
to stop download/check counting; analytics JSON schema is unchanged
(`schemaVersion: 1`, same fields; old binaries read the new files and new
binaries read old files). A code rollback to a pre-PR-2 binary is
schema-compatible but restores the old per-request write amplification; if
rolling back the binary, also remove the new OpenResty zones/telemetry block
and static `limit_req`/`limit_conn` together (or keep the OpenResty config with
the older backend — exact telemetry/login locations still proxy to the same
`/api/` backend).

## 4.2 Docker Hub image publishing and pull-based deployment

The GitHub Actions workflow
[`.github/workflows/docker-publish.yml`](../.github/workflows/docker-publish.yml)
builds the root `Dockerfile` for `linux/amd64` and `linux/arm64` and publishes
the image to Docker Hub as:

```
<DOCKERHUB_USERNAME>/applish:<version>
<DOCKERHUB_USERNAME>/applish:latest    # stable versions only
```

`<DOCKERHUB_USERNAME>` is supplied by a repository secret — no Docker Hub
username is hardcoded in the repository. The image is the same root
`Dockerfile` used by section 4.1 (with the `VERSION` build-arg set to the
published version), so runtime user, hardening, healthcheck and labels are
identical. On the ECS you can then pull a published image instead of building
locally.

### 4.2.1 One-time GitHub Secrets configuration (owner)

In the GitHub repository go to **Settings → Secrets and variables → Actions →
New repository secret** and add:

| Secret | Value | Notes |
| --- | --- | --- |
| `DOCKERHUB_USERNAME` | Docker Hub username (the namespace that owns the image) | Also forms the image repository prefix: `<username>/applish` |
| `DOCKERHUB_TOKEN` | Docker Hub **Access Token** with **Read & Write** permission | Docker Hub → Account Settings → Security → New Access Token → Access permissions: **Read & Write**. Do not use the account password. |

No other secrets are needed. The workflow uses `permissions: contents: read`
and never echoes secret values. The image name is built from
`secrets.DOCKERHUB_USERNAME` in job-level `env` inside the `build` and `merge`
jobs (it is never passed through job outputs, which GitHub skips for values
containing secrets). If either secret is missing, the `prepare` job fails with
a clear `::error::` annotation before any build starts.

### 4.2.2 Publish a release

Two triggers are supported:

- **Tag push** (preferred): push a `v*` tag; the version is the tag with the
  leading `v` removed:

  ```bash
  git tag v0.1.0
  git push origin v0.1.0
  # or push all local tags: git push --tags
  ```

- **Manual dispatch**: GitHub → **Actions** → **Docker publish** → **Run
  workflow** → enter `version` (for example `0.1.0` or `1.2.3-rc.1`; a leading
  `v` is accepted and stripped) → **Run workflow**.

Version and tag rules:

- `version` must match `X.Y.Z` or `X.Y.Z-<prerelease>` (for example `0.1.0`,
  `1.2.3-rc.1`, `2.0.0-beta.2`); anything else fails in `prepare`.
- **Prerelease versions (containing `-`) push only `<version>`** — they never
  update `latest`.
- Stable versions (`X.Y.Z`) push both `<version>` and `latest`.

Pipeline:

1. `test` (gate) — runs `go vet ./...` and `go test -race -count=1 ./...` in
   `server/`. `build` and `merge` require it.
2. `prepare` — validates the version/tag and both secrets; exports only
   non-secret values (`version`, `latest`, `prerelease`).
3. `build` — matrix: `linux/amd64` on `ubuntu-latest`, `linux/arm64` on
   `ubuntu-24.04-arm`; `docker/setup-buildx-action` + `docker/login-action`
   (registry `docker.io`) + `docker/build-push-action` (context: repository
   root, file: `Dockerfile`, build-arg `VERSION=<version>`, `push: true`)
   pushing each architecture by digest (`push-by-digest=true`,
   `name-canonical=true`) and uploading the digest artifact.
4. `merge` — downloads both digests, validates the `sha256:<64 hex>` format,
   creates the multi-arch manifest with `docker buildx imagetools create -t
   ...:<version> [-t ...:latest]`, and verifies it with `docker buildx
   imagetools inspect` (both `linux/amd64` and `linux/arm64` present).

`concurrency` serialises runs in the `docker-publish` group without cancelling
an in-flight publish (`cancel-in-progress: false`).

### 4.2.3 Pull and deploy on the ECS (no local build)

`deploy/docker-compose.yml` resolves the image as:

```yaml
image: ${DIST_IMAGE_REPO:-applish/dist-publisher}:${DIST_IMAGE_TAG:-latest}
```

- `DIST_IMAGE_REPO` defaults to `applish/dist-publisher`, a
  placeholder that only matches the local `--build` flow; it is **not** the
  Docker Hub image name. Set it to `<DOCKERHUB_USERNAME>/applish`
  to use a published image.
- `DIST_IMAGE_TAG` defaults to `latest`; pin an explicit published version
  (`0.1.0`, `1.2.3-rc.1`, …) for production so upgrades are deliberate.
- The `build:` block stays in the compose file for the local build workflow;
  `--no-build` (after a `pull`) ensures compose uses the pulled image.

From the repository checkout on the ECS (with `deploy/dist-publisher.env`
prepared as in 4.1.1):

```bash
DIST_IMAGE_REPO="<DOCKERHUB_USERNAME>/applish" DIST_IMAGE_TAG="<version>" \
  docker compose -f deploy/docker-compose.yml pull
DIST_IMAGE_REPO="<DOCKERHUB_USERNAME>/applish" DIST_IMAGE_TAG="<version>" \
  docker compose -f deploy/docker-compose.yml up -d --no-build

docker compose -f deploy/docker-compose.yml ps
curl -fsS http://127.0.0.1:8081/api/v1/health
docker logs dist-publisher 2>&1 | grep 'version='
```

One-liner form:

```bash
DIST_IMAGE_REPO="<DOCKERHUB_USERNAME>/applish" DIST_IMAGE_TAG="<version>" \
  docker compose -f deploy/docker-compose.yml pull && \
DIST_IMAGE_REPO="<DOCKERHUB_USERNAME>/applish" DIST_IMAGE_TAG="<version>" \
  docker compose -f deploy/docker-compose.yml up -d --no-build
```

Notes:

- Public Docker Hub repositories pull anonymously. If you make the Docker Hub
  repository private or hit anonymous pull rate limits, run
  `docker login docker.io` on the ECS first (username `DOCKERHUB_USERNAME`,
  password `DOCKERHUB_TOKEN`).
- To avoid retyping the variables, put `DIST_IMAGE_REPO=...` and
  `DIST_IMAGE_TAG=...` in `deploy/.env` (gitignored).
- `pull` and `up -d --no-build` leave the bind-mounted `/srv/app-dist` and
  `deploy/dist-publisher.env` untouched, so manifests, installers, landing
  pages and token hashes are preserved.
- **Upgrade with new env vars** (for example
  `DIST_ADMIN_PASSWORD_HASH`/`DIST_ADMIN_TOKEN_SHA256`,
  `DIST_TRUSTED_PROXIES` or `DIST_ADMIN_STATIC_DIR`): edit
  `deploy/dist-publisher.env` first, then
  `docker compose -f deploy/docker-compose.yml pull && docker compose -f
  deploy/docker-compose.yml up -d --force-recreate` (recreate is required for
  `env_file` changes), and verify by signing in again at
  `https://download.<main-domain>/admin` (the `__Host-dist_admin_session`
  cookie rename requires a one-time re-login; the image serves the admin SPA
  from `/usr/local/share/dist-admin` via `DIST_ADMIN_STATIC_DIR`).
- **Local build remains supported**: `docker compose -f
  deploy/docker-compose.yml up -d --build` (section 4.1.2) still builds the
  root `Dockerfile` locally and tags it as
  `${DIST_IMAGE_REPO:-applish/dist-publisher}:${DIST_IMAGE_TAG:-latest}`.
- **Rollback**: set `DIST_IMAGE_TAG` to a previously published version and
  repeat `pull` + `up -d --no-build`; a locally built/tagged image still works
  with `up -d --no-build` (4.1.6).
- **Prerelease tags** (`1.2.3-rc.1`) never move `latest`; deploy them only by
  explicit `DIST_IMAGE_TAG=1.2.3-rc.1`.

### 4.2.4 Rotating the Docker Hub token

Create a new Read & Write access token in Docker Hub, update the
`DOCKERHUB_TOKEN` repository secret in GitHub, re-run `docker login docker.io`
on the ECS if it was logged in, then revoke the old token. The dist-publisher
publish token (`DIST_PUBLISH_TOKEN`) is unrelated — see section 9.

## 5. OpenResty (additive, with backup)

Back up the existing configuration **before** adding anything:

```bash
BACKUP="/root/backup/openresty-$(date +%Y%m%d-%H%M%S)"
sudo mkdir -p "$BACKUP"
sudo cp -a /usr/local/openresty/nginx/conf "$BACKUP/conf"
ls -la "$BACKUP/conf"
```

Copy the template into the include directory discovered during reconnaissance
(do not edit existing site files):

```bash
sudo install -m 644 deploy/openresty/app-dist.conf \
  /usr/local/openresty/nginx/conf/conf.d/app-dist.conf
```

Edit `app-dist.conf` and replace the placeholders:

- `server_name download.example.com;` → real `download.<main-domain>`.
- `ssl_certificate` / `ssl_certificate_key` → existing or newly issued paths.
- `location = / { return 302 /p/mytoken/; }` → first product (or remove).
- Confirm `alias` paths point to `/srv/app-dist/...`.

Validate, then reload (never restart blindly):

```bash
sudo openresty -t
# Only if the test passes:
sudo openresty -s reload
```

Verify that existing sites are unaffected and the new host works:

```bash
# Existing sites still respond as before
curl -fsSI https://<existing-site>/ | head -n 1

# New host
curl -fsS  https://download.<main-domain>/api/v1/health
curl -fsSI https://download.<main-domain>/manifests/mytoken/mac/stable/latest.json   # before first publish: 404
curl -fsSI https://download.<main-domain>/p/mytoken/                                # before first publish: 404
curl -s -o /dev/null -w '%{http_code}\n' -X PUT https://download.<main-domain>/files/x   # 403
curl -s -o /dev/null -w '%{http_code}\n' -X POST https://download.<main-domain>/api/v1/publish  # 401
```

### DNS and TLS

- Add/confirm the `A` record for `download.<main-domain>` pointing at the ECS
  public IP.
- Reuse an existing wildcard/host certificate if present; otherwise issue one
  with the same tooling used for the existing sites (e.g. `acme.sh`/`certbot`),
  install the full chain and key at the paths referenced in `app-dist.conf`,
  then reload OpenResty. Verify with `openssl s_client -connect
  download.<main-domain>:443 -servername download.<main-domain> </dev/null`.
- Certificate renewal hooks should reload OpenResty as the existing setup does.

## 6. Publish verification (from a workstation or CI)

Using the reusable script (token via environment, never argv/logs):

```bash
export DIST_BASE_URL="https://download.<main-domain>"
export DIST_TOKEN="<plaintext token>"
printf 'test release notes\n' > /tmp/notes.md

scripts/publish-dist.sh \
  --product mytoken --platform mac --channel stable --version 0.0.1 \
  --arch arm64 --file ./test.dmg --notes-file /tmp/notes.md \
  --release-page-url https://example.com/releases/v0.0.1

# Idempotent repeat: prints "idempotent, HTTP 200"
scripts/publish-dist.sh ... (same arguments)
```

Or with curl directly:

```bash
curl -fsS -H "Authorization: Bearer $DIST_TOKEN" \
  -F "manifest=<manifest.json" -F "asset-0=@./test.dmg" \
  https://download.<main-domain>/api/v1/publish
```

Then verify the read path and rollback:

```bash
curl -fsS https://download.<main-domain>/manifests/mytoken/mac/stable/latest.json
curl -fsS -o /tmp/test.dmg https://download.<main-domain>/files/mytoken/mac/0.0.1/test.dmg
sha256sum /tmp/test.dmg    # must equal the manifest sha256
curl -fsS https://download.<main-domain>/p/mytoken/ | grep -E 'MyToken|Apple Silicon|Intel'
curl -fsS -H "Authorization: Bearer $DIST_TOKEN" -H 'Content-Type: application/json' \
  -d '{"product":"mytoken","platform":"mac","channel":"stable","version":"0.0.1"}' \
  https://download.<main-domain>/api/v1/rollback
```

Check cache headers and method restrictions:

```bash
curl -fsSI https://download.<main-domain>/manifests/mytoken/mac/stable/latest.json | grep -i cache-control   # no-cache
curl -fsSI https://download.<main-domain>/files/mytoken/mac/0.0.1/test.dmg | grep -i cache-control         # immutable
curl -s -o /dev/null -w '%{http_code}\n' -X DELETE https://download.<main-domain>/manifests/mytoken/mac/stable/latest.json  # 403
curl -s -o /dev/null -w '%{http_code}\n' https://download.<main-domain>/manifests/  # 403/404, never a listing
```

Negative checks (should all fail):

```bash
# Wrong token -> 401
curl -s -o /dev/null -w '%{http_code}\n' -H 'Authorization: Bearer wrong' \
  -F 'manifest=<manifest.json' -F 'asset-0=@./test.dmg' \
  https://download.<main-domain>/api/v1/publish
# Wrong declared sha256 -> 400 checksum_mismatch
# Invalid filename (../evil.dmg) -> 400 invalid_filename
# Cross-product token -> 403 forbidden_product
```

## 7. Backups

Back up these paths regularly (suggested location `/var/backups/app-dist/`):

| Path | Why | Suggested method |
| --- | --- | --- |
| `/srv/app-dist/manifests/` | Pointers + version metadata (small, critical; older versions beyond retention are auto-cleaned) | daily `tar -czf` |
| `/srv/app-dist/profiles/` | Product profile (name, tagline, links, icon URL) | daily `tar -czf` |
| `/srv/app-dist/products/` | Product registry for products added in the admin console/API (token hashes only, mode 600) | daily `tar -czf` |
| `/srv/app-dist/settings/` | Retention policy per product (`keepVersions`, `keepDays`, `autoCleanup`) | daily `tar -czf` |
| `/srv/app-dist/admin/` | Optional transparent Argon2id password upgrade record (`password.json`, mode 600; Argon2id hash + legacy fingerprint only, no plaintext/legacy hash; regenerated on a later legacy login if missing) | daily `tar -czf` (optional) |
| `/srv/app-dist/analytics/` | Anonymous usage analytics: hashed install records (`installs/`, 365-day retention) and UTC+8 daily aggregates (`daily/`, 400-day retention). Contains no plaintext IP/UA/installId; optional to restore (self-pruning, recreated if missing) | daily `tar -czf` (small) |
| `/srv/app-dist/public/` | Landing pages + uploaded icons under `public/p/<product>/assets/` (landing pages are regenerated on changes; icons are content-addressed uploads) | daily `tar -czf` |
| `/srv/app-dist/files/` | Installer artifacts (large; auto-cleaned per retention policy) | periodic `rsync -a` to object storage / another disk |
| `/etc/app-dist/dist-publisher.env` | Token hashes + config (contains no plaintext tokens) | root-only backup, mode 600 |
| `/etc/systemd/system/dist-publisher.service` | Unit file | config backup |
| OpenResty conf dir (or `app-dist.conf`) | Proxy/static config | config backup |

> **Retention warning:** automatic cleanup is on by default (`keepVersions=5`,
> `keepDays=0`, `autoCleanup=true`) and runs at service startup and after every
> publish. Versions beyond the newest N (or outside `keepDays`, and never any
> channel's `latest.json`) are removed from `manifests/` and `files/`. If you
> need older installers for rollback/archive, raise `keepVersions`/`keepDays` or
> set `autoCleanup=false` via `PUT /api/v1/admin/products/{product}/retention`
> (stored in `/srv/app-dist/settings/`), and archive `/srv/app-dist/files/` on a
> schedule. `POST /api/v1/admin/products/{product}/sweep` can remove
> unreferenced installer directories; preview it with `{"dryRun":true}` first.
>
> **Analytics retention:** `/srv/app-dist/analytics/installs/` keeps install
> records for 365 days and `/srv/app-dist/analytics/daily/` keeps UTC+8 daily
> files for 400 days (pruned at startup/upsert). Back them up with the small
> daily tar; restoring them is optional and never breaks publishing or
> downloads. Download/update-check counters only accumulate when
> `DIST_SERVE_STATIC=true`.

Example (adjust paths/retention):

```bash
sudo install -d -m 700 /var/backups/app-dist
STAMP="$(date +%Y%m%d-%H%M%S)"
sudo tar -czf "/var/backups/app-dist/manifests-$STAMP.tar.gz" -C /srv/app-dist manifests profiles products settings analytics public
sudo tar -czf "/var/backups/app-dist/config-$STAMP.tar.gz" -C /etc/app-dist dist-publisher.env /etc/systemd/system/dist-publisher.service
# Large artifacts (optional, off-box preferred):
# rsync -a /srv/app-dist/files/ backup-host:/backups/app-dist/files/
```

Restore:

```bash
sudo systemctl stop dist-publisher
sudo tar -xzf /var/backups/app-dist/manifests-<stamp>.tar.gz -C /srv/app-dist
sudo chown -R appdist:appdist /srv/app-dist
sudo systemctl start dist-publisher
```

To roll back the service version, install the previous binary at
`/usr/local/bin/dist-publisher`, `systemctl restart dist-publisher`, and verify
`/api/v1/health`. Manifests are plain JSON so a bad publish can be reverted
with `POST /api/v1/rollback` (or by restoring `manifests/` from backup).

## 8. Rollback plan (deployment-level)

All changes are additive; nothing in existing sites is edited.

1. **OpenResty**: remove the new config file and reload:
   ```bash
   sudo rm /usr/local/openresty/nginx/conf/conf.d/app-dist.conf
   sudo openresty -t && sudo openresty -s reload
   ```
   Or restore the whole backed-up conf directory (`cp -a "$BACKUP/conf/.
   /usr/local/openresty/nginx/conf/`) and reload.
2. **Service**: `sudo systemctl disable --now dist-publisher` (optionally
   remove `/etc/systemd/system/dist-publisher.service`, `daemon-reload`, and
   `/usr/local/bin/dist-publisher`).
3. **Data**: keep `/srv/app-dist` intact so a later re-enable or inspection is
   possible; delete only if explicitly requested.
4. Verify existing sites still respond and no listener remains on 8081.

For a Docker Compose deployment the service step is
`docker compose -f deploy/docker-compose.yml down` (section 4.1.6); keep
`/srv/app-dist` and `deploy/dist-publisher.env`.

## 9. Token rotation

- **Registry products** (created in the admin console / `POST
  /api/v1/admin/products`): call `POST
  /api/v1/admin/products/{product}/token/rotate` (console or curl). The new
  plaintext token is returned once, `/srv/app-dist/products/<product>.json` is
  atomically updated with its SHA-256 hash, and the old token stops working
  immediately without a restart. Update the GitHub secret
  (`DIST_PUBLISH_TOKEN`) and verify a publish succeeds while the old token gets
  `401`.
- **Env-managed products** (`DIST_TOKENS`): rotation through the API returns
  `409 env_managed_product`. Rotate through the environment instead:

1. Generate a new token and SHA-256 hash (section 4).
2. Update `DIST_TOKENS` in `/etc/app-dist/dist-publisher.env` (root-only, 600).
3. `sudo systemctl restart dist-publisher` (brief loopback-only interruption).
   Docker Compose: update `DIST_TOKENS` in `deploy/dist-publisher.env`, then
   `docker compose -f deploy/docker-compose.yml up -d --force-recreate`
   (`restart` alone does not reload an edited env file).
4. Update the GitHub secret (`DIST_PUBLISH_TOKEN`) to the new plaintext token.
5. Verify a publish succeeds and the old token returns 401.

## 10. Firewall / security notes

- Security group: allow inbound 443 (and 80 only if needed for redirects);
  never expose 8081. `dist-publisher` binds `127.0.0.1:8081`.
- Docker Compose: the host port is published only on `127.0.0.1`; the
  container runs as UID/GID `10001` with a read-only root filesystem,
  `cap_drop: [ALL]` and `no-new-privileges`. Keep `deploy/dist-publisher.env`
  mode 600 (owner root or the deploy user) and `/srv/app-dist` owned by
  `10001:10001`. If OpenResty runs in a bridge-networked container on a shared
  Docker network, reach `dist-publisher:8081` via that network only — never
  publish 8081 on `0.0.0.0`.
- Keep `/etc/app-dist/dist-publisher.env` mode 600, owner root.
- Keep `/srv/app-dist/tmp` mode 700 and owned by `appdist`;
  `/srv/app-dist/products` (token hashes, 0600 files) and
  `/srv/app-dist/settings` should also be mode 700 owned by `appdist`/`10001`
  (the service creates them 0700 on startup).
- `/srv/app-dist/{files,manifests,public}` must be readable by the OpenResty
  worker user (dirs 755, files 644 — the service sets file modes explicitly and
  the unit uses `UMask=0022`).
- Cleanup/deletion endpoints refuse symbolic links and paths escaping the data
  root, never delete a version referenced by any channel's `latest.json`, and
  run under the per-product lock; keep `/srv/app-dist` writable only by the
  service user.
- Management console: keep only the admin verifier in the 600-mode env file —
  Argon2id `DIST_ADMIN_PASSWORD_HASH` (PHC, single-quoted) recommended, or
  legacy `DIST_ADMIN_TOKEN_SHA256` (64-hex SHA-256, transparently upgraded on
  first login to `<DataDir>/admin/password.json`); never put the plaintext
  admin password in the repository or env file. Keep
  `/srv/app-dist/admin` mode 700 owned by the service user and
  `password.json` 0600. Admin sessions use the `__Host-dist_admin_session`
  cookie (`Secure; HttpOnly; SameSite=Strict; Path=/`, no `Domain`, 12 h TTL)
  and session-bound CSRF tokens; cookie writes require same-origin
  Origin/Referer plus `X-CSRF-Token`, JSON bodies require
  `Content-Type: application/json`, and pure Bearer calls are exempt from
  Origin/CSRF only (they share the same atomic login limits/backoff and
  redacted failure logs). Login and Bearer verification are protected by
  per-IP limits, exponential account backoff (accepted external-DoS trade-off),
  a global failure ceiling, atomic in-flight reservations, a 4-concurrent
  Argon2id bound and the OpenResty login `limit_req` (template; sync section
  4.1.8). Login outcome logs and `/api/v1/admin/*` access logs hash the client
  IP (`client=<16 hex>`, correlation/redaction only — not cryptographic
  anonymization of IPv4); `/admin` static pages and other paths keep the legacy
  socket peer `remote` except telemetry/static omission. PHC bounds are m 16384–262144 KiB, t 2–10,
  p 1–8. Trust forwarding headers only from `DIST_TRUSTED_PROXIES` (default
  loopback; setting the variable replaces the default, so include
  `127.0.0.0/8,::1` explicitly when loopback is also trusted): keep port 8081
  loopback-only, overwrite `X-Forwarded-Proto`/`X-Real-IP` and append
  `X-Forwarded-For` in OpenResty, and include only the real OpenResty
  container/network CIDR when it runs in a bridge network; for multi-hop/CDN
  deployments trust only the innermost proxy and have it overwrite
  `X-Real-IP`. Keep `/admin` reachable only over HTTPS through
  OpenResty (the Secure-only `__Host-` cookie requires HTTPS). The console is
  served with a restrictive CSP (no inline scripts; `theme-init.js` is
  external), `X-Frame-Options: DENY`, `Referrer-Policy: no-referrer` and
  `frame-ancestors 'none'`; keep the online OpenResty config in sync as
  described in section 4.1.8.
- Keep the template's `limit_req_zone zone=admin_login` + exact
  `/api/v1/admin/login` throttle (including `proxy_request_buffering on;`) and
  the PR-2 public-path protections (`appdist_telemetry` / `appdist_static_read`
  / `appdist_public_conn` zones, exact `/api/v1/telemetry` block, static
  `limit_req` and server `limit_conn`, tightened timeouts) and sync them per
  section 4.1.8 — recommended/expected defense in depth (remove only as part
  of the paired rollback procedure). Go independently enforces telemetry
  120/min/IP + 6000/min global (429 `rate_limited`), static count 120/min/IP +
  6000/min global (count-only skip, files still served), UA-less fingerprints
  and version/key/file caps even when the online OpenResty config has not yet
  been synced. Optionally add `limit_req_zone` + `limit_req` on the general
  `/api/` location to throttle publish attempts (do not throttle the exact
  login/telemetry locations away); restrict `/api/` by source IP if publishes
  only come from GitHub Actions (not required — tokens are required for every
  write). Never include untrusted networks in `DIST_TRUSTED_PROXIES`.

## 11. Troubleshooting

| Symptom | Check |
| --- | --- |
| `502` from `/api/` | `systemctl status dist-publisher`; `curl 127.0.0.1:8081/api/v1/health`; env file syntax |
| `413` from OpenResty before reaching Go | `client_max_body_size 1024m` in `/api/` location |
| `401` with correct token | Hash in env must be SHA-256 of the exact token (`printf '%s' "$TOKEN" \| sha256sum`); restart after editing env |
| `403` on GET of `/files/` | OpenResty `limit_except GET HEAD`; or wrong file path/product |
| Landing page 404 | No publish yet, or `public/p/<product>/index.html` missing; republish or rollback / save the product profile |
| `/admin` shows 「管理后台尚未启用」 (503) | Neither `DIST_ADMIN_PASSWORD_HASH` nor `DIST_ADMIN_TOKEN_SHA256` is set, or a configured verifier is invalid (malformed PHC / non-64-hex legacy hash) — see dist-publisher logs and restart / `up -d --force-recreate`; generate a PHC hash with the `genhash` helper or set the 64-hex SHA-256 |
| `/admin` shows 「管理后台尚未安装」 (503) | `DIST_ADMIN_STATIC_DIR` (default `/usr/local/share/dist-admin`) has no `index.html`; copy the built `admin-web/dist` there or set the env var |
| Telemetry returns 429 `rate_limited` | Per-IP 120/min sliding window, global 6000/min fixed window, or OpenResty `limit_req` telemetry burst 20. Check `Retry-After` and wait for the window; `/api/v1/telemetry` is public so clients should back off. Body > 4 KiB still returns 413 `payload_too_large`; invalid JSON/fields remain 400 and unknown product 404 |
| Downloads/manifests return 200/206/304 but counters stop increasing | Expected under counter-side rate limits (120/min/IP + 6000/min global) or `DIST_ANALYTICS_COUNTS_ENABLED=false`; files/manifests are still served. Check throttled WARN `public analytics counting rate limited; skipping count`, and `DIST_SERVE_STATIC=true` (Go must see `/files/` and `/manifests/` to count) |
| Analytics files hit caps, are trimmed, or updates are missing | Expected hardening (H-01/H-02): installs/Active maps evict oldest at `DIST_ANALYTICS_MAX_INSTALLS`/`_MAX_ACTIVE`; update events are 10m-coalesced and capped 4/install/day and `DIST_ANALYTICS_MAX_UPDATES`/day; check/download keys capped at `DIST_ANALYTICS_MAX_CHECK_KEYS`/`_MAX_DOWNLOAD_KEYS`; file safety net `DIST_ANALYTICS_MAX_FILE_BYTES`; repeated heartbeats debounced by `DIST_ANALYTICS_DEBOUNCE`; a crash can lose one flush window. Check throttled WARN logs (`product`, `date`, `limit` only, never IP/UA/installId) and raise caps if legitimate traffic needs it. `DIST_ANALYTICS_SYNC_WRITES=true` restores immediate synchronous writes for diagnosis/rollback |
| Admin login or wrong Bearer returns 401 | Login wrong password returns `invalid_token`; wrong admin Bearer credentials return `unauthorized` and count toward the shared per-IP/account limits. If `DIST_ADMIN_PASSWORD_HASH` is set it wins: verify the PHC was generated from the exact password, uses accepted bounds (m 16384–262144 KiB, t 2–10, p 1–8), and is single-quoted in env; otherwise verify the password hashes to `DIST_ADMIN_TOKEN_SHA256` (`printf '%s' "$PASS" \| sha256sum`). Changing the legacy hash ignores the old `admin/password.json` upgrade record; restart after env changes |
| Admin login/Bearer returns 429 `rate_limited` | Blocked by per-IP limit (10 failures/5 min), account exponential backoff after 10 consecutive failures (each lock 30 s→5 min, auto-recovers; sustained failures across expiry can maintain 5 min), global 30 failures/5 min ceiling, capacity busy (per-IP in-flight cap 2 / 4 Argon2id slots; distinct "concurrent" message, `result=busy`, no failure count), or OpenResty login `limit_req` (10r/m burst 5); check `Retry-After`, fix the credentials, and wait for slots/lock/window to clear. Blocked/busy warnings are throttled per event/result (10 s); slow login bodies are bounded by a 5 s Go read deadline and proxy `proxy_request_buffering on;` |
| Admin cookie write returns 403 `csrf_origin_mismatch` | Cookie-session unsafe requests need `Origin` (or same-origin `Referer`) matching `DIST_BASE_URL` or request scheme+Host; curl scripts must add `-H "Origin: $BASE"` (the `admin-web` console does this automatically) |
| Admin cookie write returns 403 `csrf_token_invalid` | Send `X-CSRF-Token` from login/`GET /session` JSON (`csrfToken`); it is bound to the session, so re-login or refresh `/session` after 401; `admin-web` retries once automatically |
| Admin JSON write returns 415 `unsupported_media_type` | JSON endpoints with a body require `-H 'Content-Type: application/json'` (`; charset=utf-8` allowed); bodyless calls and multipart icon/publish uploads are exempt |
| `/admin` login succeeds but session does not stick over plain HTTP | Expected: `__Host-dist_admin_session` is always `Secure` (required by `__Host-`); use HTTPS through OpenResty, or terminate TLS locally / use Bearer for local scripts |
| After upgrade, old browser session is logged out | Expected: cookie renamed to `__Host-dist_admin_session`; old `dist_admin_session` and in-memory sessions are ignored — sign in once |
| Logs warn about admin password upgrade file / fallback to legacy SHA-256 | Check `/srv/app-dist/admin` is owned by the service user (0700) and writable; corrupt/oversized (>64 KiB) `password.json` is ignored and repaired on a later successful legacy login when writable; repeated corrupt/read-only warnings are throttled to once per 30 s. `DIST_ADMIN_PASSWORD_HASH` mode does not use the upgrade file |
| All clients share one login/telemetry rate-limit bucket or client IP looks like the proxy | Direct peer is in `DIST_TRUSTED_PROXIES` and `X-Real-IP`/`X-Forwarded-For` are set correctly; default trusts loopback only and setting `DIST_TRUSTED_PROXIES` replaces (not appends to) that default, so include `127.0.0.0/8,::1` explicitly if loopback is also used. For a bridge-networked OpenResty container include its network subnet/address plus loopback as needed (section 4.1.4); trust only the innermost proxy in multi-hop/CDN setups (it should overwrite `X-Real-IP`) and never trust untrusted networks |
| Admin logs show `client=<16 hex>` instead of an IP | Expected: login outcome and Bearer failure/blocked logs and `/api/v1/admin/*` request access logs are redacted with `sha256("applish-admin-client:"+ip)[:16]`, plus `result`/failure-or-in-flight counts; plaintext IPs/passwords/tokens are never logged on admin API paths. `/admin` static pages and other request paths keep the legacy socket-peer `remote` field (telemetry and `/files/`/`/manifests/` omit it) |
| Old installer URL after renaming an asset | Expected: the old path is kept as a compatibility alias (hardlink/copy), so both old and new URLs return 200 |
| Admin icon upload rejected (413/400) | PNG/JPEG only, ≤ 512 KiB, width/height ≤ 4096 px; see `docs/protocol.md` section 5.3 |
| Permission denied writing `/srv/app-dist` | Ownership `appdist:appdist`; `ReadWritePaths=/srv/app-dist` in unit; `ProtectSystem=strict`. Docker: `sudo chown -R 10001:10001 /srv/app-dist` |
| Publish times out on large files | Align `DIST_UPLOAD_TIMEOUT` (server), `client_body_timeout` / `proxy_send_timeout` (OpenResty), and the action `timeout` input |
| Docker: container restarting / unhealthy | `docker compose -f deploy/docker-compose.yml logs dist-publisher`; check `/srv/app-dist` is owned by `10001:10001` and `deploy/dist-publisher.env` exists with valid hashes |
| Docker: `env file .../dist-publisher.env not found` | `install -m 600 deploy/dist-publisher.env.example deploy/dist-publisher.env` and edit it (it lives next to `docker-compose.yml`) |
| Docker: `/api/` 502 from OpenResty in a container | `127.0.0.1:8081` there is the OpenResty container; use a shared Docker network and proxy to `http://dist-publisher:8081` (section 4.1.4) or `network_mode: host` |
| Docker option ②: `/manifests/` 404 on 8081 | Set `DIST_SERVE_STATIC=true` in `deploy/dist-publisher.env` and `docker compose -f deploy/docker-compose.yml up -d --force-recreate` |
| Docker: token change has no effect | `up -d --force-recreate` (or `up -d`) after editing env; `restart` does not reload `env_file` |
| Docker Hub publish: `prepare` fails with `::error::Repository secret ... is not configured` | Add `DOCKERHUB_USERNAME` and `DOCKERHUB_TOKEN` (Read & Write) under Settings → Secrets and variables → Actions (section 4.2.1) |
| Docker Hub publish: `Invalid version` in `prepare` | Version must be `X.Y.Z` or `X.Y.Z-prerelease`; for tag pushes the tag must start with `v` (e.g. `v0.1.0`) |
| Docker Hub publish: arm64 build queued/failed on `ubuntu-24.04-arm` | `ubuntu-24.04-arm` requires a public repository; for a private repo switch the arm64 matrix entry to `ubuntu-latest` and add `docker/setup-qemu-action` |
| Docker Hub pull: `pull access denied` / `manifest unknown` | Check `DIST_IMAGE_REPO=<DOCKERHUB_USERNAME>/applish` and `DIST_IMAGE_TAG` matches a published tag (`latest` only exists after a stable publish); for a private Docker Hub repo run `docker login docker.io` first |
| Docker Hub pull: `up` tries to build instead of using the pulled image | Use `up -d --no-build` (the compose file keeps the `build:` block for local builds) and pass the same `DIST_IMAGE_REPO`/`DIST_IMAGE_TAG` to both `pull` and `up` |
