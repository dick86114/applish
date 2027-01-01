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
  single reverse-proxy mode (whole-host Go deployment with
  `DIST_SERVE_STATIC=true`). The same image can also be pulled from Docker Hub
  instead of built locally (section 4.2).

The two OpenResty integration modes are described in section 4.1.4: **whole-host
Go reverse proxy (the online production form)** MUST set
`DIST_SERVE_STATIC=true` so Go serves `/manifests/`, `/files/` and `/p/` and
Go-side download/check counting and rate limits apply; **option ① (OpenResty
static alias)** keeps `DIST_SERVE_STATIC=false`, where Go does not serve or
count static reads and the template's static `limit_req`/`limit_conn`/security
headers are the edge protection.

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

The diagram shows option ① (OpenResty static alias). In the online whole-host Go
reverse-proxy form, every path above including `/manifests/`, `/files/` and
`/p/` is proxied to dist-publisher with `DIST_SERVE_STATIC=true`, and Go emits
the static cache/security headers and counts downloads/checks itself.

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
versions else `unknown`; UA-less fingerprints) are only counted when Go serves
`/files/` and `/manifests/`: whole-host Go reverse-proxy deployments (the
online production form) MUST set `DIST_SERVE_STATIC=true` (option ②; local dev
also uses true). Without it Go returns 404 for these paths and the Go-side
download/check counters and count-side rate limits do not run. Option ①
(OpenResty static alias, `DIST_SERVE_STATIC=false`) is a separate supported
mode: OpenResty serves reads directly; those two counters remain empty, no
OpenResty log-based counter is configured, and the template's static
`limit_req`/`limit_conn`/security headers carry edge protection while
heartbeat-based active/version/retention metrics keep working through Go.

Go's static counting layer never rejects reads: over its own limit it skips
only the count and still serves 200/206/304/HEAD. OpenResty edge limits are a
separate layer: if static `limit_req` (20r/s burst 60/120 per shared client-IP
bucket) or `limit_conn` (50 concurrent connections, default status 503) trips,
nginx itself returns a 429/503 HTML page (no JSON body or `Retry-After`) before
the request reaches Go. Edge error headers depend on the matched location:
`/files/` and icon regex use the status-gated cache map, so their 403/404/429/
503 errors get `Cache-Control: no-store` (`/files/`: API-class security
headers; icon: landing-class); `/manifests/` and `/p/` static locations keep
`Cache-Control: no-cache always` on errors with API-class vs landing-class
security headers; API proxy edge errors (e.g. telemetry/login 413/429/503)
carry the location's API/admin-class security headers with no `Cache-Control`
header. See section 4.1.8 for NAT/CGNAT, parallel Range downloads, CDN
`real_ip` and HTTP/2 tuning.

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

The same `main.version` value is reported by the authenticated
`GET /api/v1/admin/session` response (`version` field) and displayed in the
management console sidebar footer (desktop) / settings sheet (mobile); the
image build uses the same `VERSION` build-arg for the binary, the startup log
and the `org.opencontainers.image.version` label. The console prepends `v` for
numeric versions (`0.2.4` is shown as `v0.2.4`), whereas the OCI label keeps
the raw value without `v` (`0.2.4`). A local `go build` without
`-X main.version` reports `dev` (shown verbatim, not as a release version).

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
- `DIST_SERVE_STATIC`: whole-host Go reverse-proxy deployments (the online
  production form) MUST set `true` so Go serves `/manifests/`, `/files/` and
  `/p/` and Go-side counting/rate limits apply. Keep unset/`false` only for
  option ① (OpenResty static alias; see 4.1.4 and the full mode comparison in
  the Docker section).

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
(multi-stage `golang:1.27.5-alpine3.25` static binary with `CGO_ENABLED=0` +
`node:24.24-alpine3.25` build of `admin-web/` → `alpine:3.25.1` runtime, all
pinned by multi-arch manifest digest; non-root user `appdist` UID/GID `10001`; the built SPA is copied to
`/usr/local/share/dist-admin` and `DIST_ADMIN_STATIC_DIR` defaults there; see
section 4.2.5 for the exact digests).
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
- Set `DIST_SERVE_STATIC=true` for the whole-host Go / option ② deployment
  (required for online whole-host Go: Go serves `/manifests/`, `/files/`,
  `/p/` and Go-side download/check counting + count-side rate limits apply);
  keep it unset/false only for option ① (OpenResty static alias, where Go does
  not serve/count static reads).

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

Startup logs show `addr`, `data_dir`, `base_url`, `products`, `serve_static`
and `version`; request logs show method/path/status (no query string) — never
tokens or `Authorization` headers. Access-log policy is unified and
status-aware: only successful static reads (`200`/`206`/`304` on `/p/`,
`/files/`, `/manifests/`) and a successful exact `/api/v1/telemetry` response
(`204`) omit the client identifier; non-2xx static/telemetry responses
(including `404`/`405`/`413`/`429` and the unknown `/api/v1/telemetry/` 404),
APIs, `/admin`, health and fallbacks log only a hashed `client` id derived from
the trusted-proxy client IP, never plaintext IP or socket peer. An empty `DIST_BASE_URL` logs a startup
warning; production must set `DIST_BASE_URL`.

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

The OpenResty template `deploy/openresty/app-dist.conf` contains shared
API/admin blocks and, for option ①, static alias locations for `/manifests/`
`/files/` `/p/` plus the icon regex location. **Whole-host Go mode (option
②) MUST remove or omit those static alias/icon blocks** (or use the simplified
whole-host snippet below / a separate whole-host template): nginx selects the
longest prefix or matching regex before `location /`, so adding a catch-all
`location / { proxy_pass ... }` does NOT override `/manifests/`, `/files/`,
`/p/` or the icon regex. If those alias blocks stay and `/srv/app-dist` is not
mounted in OpenResty, those paths return 404; if it is mounted, they keep
serving from disk and bypass Go's counting, count-side rate limits, and static
cache/error headers. Choose the option that matches where OpenResty runs.

The modes are not equivalent for analytics: Go-side download/check counting and
count-side rate limiting only run when Go serves the static paths
(`DIST_SERVE_STATIC=true`, option ② — required for the whole-host Go online
deployment). In option ① (`false`) those Go protections are inactive and the
template's static `limit_req`/`limit_conn`/security headers are the edge
protection instead. Telemetry and heartbeat-based analytics are handled by Go
in both modes.

#### Option ① (static alias mode — use when OpenResty can read /srv/app-dist): static `alias` + `/api/` reverse proxy

Keep `DIST_SERVE_STATIC=false` (default) and use `deploy/openresty/app-dist.conf`
as described in section 5:

- OpenResty serves `/manifests/`, `/files/` and `/p/` directly from
  `/srv/app-dist/...` on the host — it must be able to read the directory
  (directories 0755, files 0644; dist-publisher sets these modes itself). The
  template also sets the security headers and static edge limits
  (`appdist_static_read` 20r/s per client IP, `appdist_public_conn` 50) for
  those static locations; if the online config was hand-edited, follow the
  sync checklist in section 4.1.8;
- Go does not see static read requests, so `downloads`/`checks` stay empty and
  Go's count-side 120/min + 6000/min limit does not apply here; the edge
  static `limit_req`/`limit_conn` are the read protection (over edge limits
  nginx returns 429/503 HTML; see section 4.1.8 for tuning);
- OpenResty proxies `/api/` (including `/api/v1/health` and
  `/api/v1/admin/*`) and `/admin` to `http://127.0.0.1:8081`, where compose
  publishes the container port on host loopback (the management SPA is baked
  into the image at `/usr/local/share/dist-admin`, so OpenResty does not need
  the data directory to serve `/admin`);
- if OpenResty itself runs in a container, mount the same host directory into
  it read-only at the same path
  (`-v /srv/app-dist:/srv/app-dist:ro`), and see the networking note below for
  the `/api/` proxy target.

#### Option ②: whole-host Go reverse proxy — container serves the read paths (`DIST_SERVE_STATIC=true`)

**Required for online whole-host Go reverse-proxy deployments.** Use this when
OpenResty runs in a container and/or you do not want to mount `/srv/app-dist`
into OpenResty, or when the online nginx proxies the whole host to Go. Set in
`deploy/dist-publisher.env`:

```ini
DIST_SERVE_STATIC=true
```

Setting `true` is mandatory here: with `false` Go returns 404/does not serve
`/manifests/`, `/files/`, `/p/` and the Go-side download/check counters and
count-side rate limits disappear.

and recreate the container so the env change takes effect:

```bash
docker compose -f deploy/docker-compose.yml up -d --force-recreate
```

dist-publisher now serves `GET`/`HEAD` for `/manifests/`, `/files/` and `/p/`
itself:

- static `Cache-Control` is status-gated by Go: `/files/` and uploaded icons
  send `Cache-Control: public, max-age=31536000, immutable` only on successful
  200/206/304 responses; `/manifests/` and `/p/` send `no-cache` on
  200/206/304; non-success static responses such as 416 (unsatisfiable Range),
  404 and 405, and JSON errors use `Cache-Control: no-store`. `/admin/assets/*`
  follows the same rule. All include `X-Content-Type-Options: nosniff` and the
  same CSP / X-Frame-Options / Referrer-Policy / Permissions-Policy headers as
  the OpenResty template, plus HSTS over HTTPS (see section 4.1.8);
- `http.ServeContent` adds `Content-Length`, `Last-Modified`, conditional
  requests (`If-Modified-Since`) and `Range` / `206 Partial Content`, so
  large installer downloads and resume work;
- read paths are strictly read-only: any method other than `GET`/`HEAD`
  returns `405`, directory listings are never generated, unknown paths return
  `404`, and path traversal is rejected;
- because Go serves `/files/` and `/manifests/`, Go-side download/check
  counters and their 120/min/IP + 6000/min global count-side limits are
  effective; over those limits Go skips only the count and still returns the
  file/manifest (200/206/304/HEAD). OpenResty edge limits on the proxy
  catch-all are optional defense in depth and are stricter: if enabled and
  tripped they reject with nginx 429/503 HTML (see 4.1.8 item 9);
- `/api/v1/health` is unaffected.

When OpenResty runs in a container and/or you do not want to mount
`/srv/app-dist` into OpenResty, it reverse-proxies the whole
`download.<main-domain>` host to the container, letting Go validate `/api/`
methods per endpoint and keeping read paths GET/HEAD-only. In this whole-host
Go mode you **must remove or omit** the template's static alias blocks
(`location /manifests/`, `/files/`, `/p/` and the icon regex location) — nginx
longest-prefix/regex matching would otherwise select them over `location /`
(404 without a mounted `/srv/app-dist`, or disk-served aliases bypassing Go
counting/rate limits/cache headers when mounted). Use the whole-host snippet
below (which has no static alias blocks) or a separate whole-host template;
the shared rules that still apply/need to be synced online are the exact
`/api/v1/telemetry` and `/api/v1/admin/login` locations, the `/api/` timeouts,
server `limit_conn`, the proxy `location /` (and optional shared
`appdist_static_read` `limit_req` on it), forwarded `X-Real-IP` /
`X-Forwarded-Proto` headers with `proxy_hide_header` + API-class/security
`add_header ... always`, and the status-gated static Cache-Control map. See
section 4.1.8 items 1–11 for the exact online sync checklist:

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
    # matching deploy/openresty/app-dist.conf (section 4.1.8 item 9). Keep
    # client_max_body_size slightly above Go's 4 KiB limit so 4-8 KiB bodies
    # still reach Go and get its JSON 413 error; proxy_request_buffering buffers
    # the tiny JSON body. nginx-generated 429/413 for >=8 KiB or limit_req
    # bursts are HTML (API-class security headers, no JSON error/Retry-After/
    # no-store); clients should tolerate both.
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
    # Template matches exact /admin and prefix /admin/ (never bare
    # "location /admin", which would also match /adminfoo).
    location = /admin {
        proxy_http_version 1.1;
        proxy_pass http://127.0.0.1:8081;             # see networking note
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    }
    location /admin/ {
        proxy_http_version 1.1;
        proxy_pass http://127.0.0.1:8081;             # see networking note
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    }

    location = / { return 302 /p/mytoken/; }          # placeholder product

    # Read paths served by dist-publisher (GET/HEAD only), including
    # /manifests/, /files/ and /p/. Go's counters never reject reads (over
    # their limit they skip counting only); this optional edge limit_req is a
    # stricter defense-in-depth layer: over its limit nginx returns 429 HTML
    # and the request never reaches Go. The appdist_static_read bucket is
    # shared per client IP across / and the static alias locations; tune for
    # NAT/CGNAT, parallel Range downloads and CDN real_ip (section 4.1.8).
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

> **Security-header note for this simplified whole-host snippet:** Go responses
> already carry the security headers, but nginx-generated responses in this
> snippet (the `location = /` 302, `limit_except` 403s, `limit_req` 429s,
> `client_max_body_size` 413s, and 502/504 proxy errors) do not. Add the
> section 4.1.8 `add_header ... always` set and matching `proxy_hide_header`
> directives to these locations (including the exact telemetry and login
> locations). Use this snippet (or a separate whole-host template) for option
> ②; do NOT add a catch-all proxy `location /` to `deploy/openresty/app-dist.conf`
> without removing its option-① static alias/icon blocks, which would win
> over `location /` by nginx matching priority.
>
> **Login/telemetry-throttle note for this simplified example:** the snippet
> includes exact `location = /api/v1/admin/login` (`proxy_request_buffering
> on;`, zone `admin_login`, burst 5) and `location = /api/v1/telemetry` (zone
> `appdist_telemetry`, burst 20, 4-8 KiB buffered body, tight timeouts), plus
> zone definitions at the top. Keep these in sync with section 4.1.8 when
> using option ②. Go still parses the login body before reserving any
> in-flight capacity, enforces a 5 s login JSON body read deadline only once
> JSON body reading begins (earlier returns use the entry default), caps in-flight
> reservations at 2 per IP and enforces per-IP/account/global limits
> (including Bearer auth); telemetry retains Go's 4 KiB JSON validation
> (including JSON `413` for 4–8 KiB bodies), 120/min/IP + 6000/min global
> ceiling (`429 rate_limited` JSON with `Retry-After`). nginx-generated
> telemetry `429` (edge limit_req burst) and `413` (>8 KiB body) are HTML
> pages with the API-class security headers but without JSON error body,
> `Retry-After` or no-store; clients should tolerate both. Note that probing
> `/api/v1/admin/login` or `/api/v1/telemetry` (even GET/HEAD 405 checks)
> also consumes the corresponding `limit_req` slots.

Caching note for option ②: dist-publisher sets the same cache headers as the
template (immutable only for successful 200/206/304 static reads; JSON errors
and non-success static responses use `no-store`), but has no gzip or
`sendfile`/`aio` tuning. Option ① keeps nginx's static-serving tuning when
OpenResty can read `/srv/app-dist`; option ② is required for whole-host Go
deployment. Choose per deployment mode. Both options keep the container port
published only on `127.0.0.1`.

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

**Running version in the console:** the desktop sidebar footer and the mobile
«产品与设置» settings sheet show the running container's build version, read
from the authenticated `GET /api/v1/admin/session` `version` field. That value
is the server's `main.version`, stamped in the Dockerfile from the same
`VERSION` build-arg as `org.opencontainers.image.version` and the startup log
— it is not hardcoded in the SPA or injected at admin-web build time, so it
always reflects the running process. Numeric semver-like versions are displayed
with a leading `v` (raw `0.2.4` is shown as `v0.2.4`; `0.2.4-rc.1+build` as
`v0.2.4-rc.1+build`) while the OCI label keeps the raw value without `v`.
`VERSION` defaults to `dev` when unset (shown verbatim without a prefix), and
the label is hidden if the server omits the field. `GET /api/v1/health` still
returns only `{"status":"ok"}`.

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
  unaffected. Exception: the public `login`/`logout` method checks run before
  configuration/auth, so an unconfigured non-POST `login`/`logout` returns
  `405` + `Allow: POST` (not `503`), while POST `login`/`logout` returns `503`.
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
  Go deliberately has no global `ReadTimeout`, so keep the proxy login body
  buffering (`proxy_request_buffering on;`) and edge throttle synced as
  defense in depth. Every request carrying a body (known non-zero
  `Content-Length` or a transfer coding such as chunked) receives a default
  `DIST_SMALL_BODY_READ_TIMEOUT` read deadline (`15s` default, accepted range
  `1s`–`5m`) at the HTTP entry point before routing, so early-rejection paths
  that never read the body (415/429/401/404/405, health GET with
  `Content-Length`, static GET with a body, unknown `/api/`, etc.) are
  bounded too. Early-return paths distinguish body arrival: when the declared
  body was never sent or was stopped, the response waits until the read
  deadline expires (default up to ~15s; configurable 1s–5m) and is then
  returned with `Connection: close`; if the complete body was already sent,
  the drain finishes immediately, the response is returned at once and
  keep-alive stays reusable. Exception: multipart upload error paths (public/
  admin publish or icon multipart content type 415, admin publish
  `Content-Length` 413, malformed multipart and other upload errors) expire
  the deadline immediately and set `Connection: close` even when the body was
  fully sent, so they are not keep-alive reusable. The login JSON body read
  overrides the default with the exact 5 s deadline only once
  `readJSONBodyWithTimeout` is entered (including its oversized 413); earlier
  returns such as wrong Content-Type 415 or method errors use the entry
  `DIST_SMALL_BODY_READ_TIMEOUT`. Accepted multipart uploads override the
  entry deadline with `UploadTimeout`. Successful JSON reads clear the
  deadline; JSON error/timeout paths keep the short/expired deadline. After
  the closing multipart boundary the handler sets a short
  `DIST_SMALL_BODY_READ_TIMEOUT` drain deadline (not an infinite clear) so
  epilogue or declared-but-unsent extra transport bytes fail fast and close
  the connection; upload errors before the body completes expire the deadline
  immediately and set `Connection: close`, so a stalled client cannot occupy
  the remaining `UploadTimeout`. Required-field failures after the closing
  multipart boundary (for example `missing_manifest`) also use this short
  drain deadline instead of the remaining `UploadTimeout`. Bodyless GET/HEAD
  requests get no read deadline. Oversized JSON bodies (`MaxBytesReader`) keep
  the same fixed `413 payload_too_large` body/error code with a ~100ms
  oversize-drain budget and a 256 KiB remaining-byte ceiling
  (`oversizeDrainMaxBytes`): complete declared bodies within budget (and
  unknown-length chunked bodies within budget) return immediately and keep
  keep-alive reusable; complete bodies whose remaining bytes exceed 256 KiB
  get an immediate 413 with `Connection: close`; clients that cross the limit
  and stop sending are closed promptly (immediately when remaining declared
  bytes exceed 256 KiB, otherwise after ~100ms, `Connection: close`) instead
  of waiting for the full login/small-body deadline. 500 responses are always fixed
  `internal_error` / `internal server error` with details logged server-side
  only. The client IP is resolved only from trusted
  proxies in `DIST_TRUSTED_PROXIES` (default loopback `127.0.0.0/8,::1`;
  setting the variable replaces, not appends to, the default list): a valid
  `X-Real-IP` wins, else `X-Forwarded-For` is walked right-to-left skipping
  trusted proxies, else the socket peer; untrusted peers cannot spoof headers.
  If OpenResty runs in a bridge-networked container, set
  `DIST_TRUSTED_PROXIES` to include its network subnet/address plus
  `127.0.0.0/8,::1` if loopback is also used (see section 4.1.4), or every
  client will share the proxy IP and the same rate-limit bucket. Login outcome
  and Bearer failure/blocked logs and all non-static request access logs are
  redacted (hashed `client` id, `result`, failure/in-flight count — never
  plaintext IP, password, hash, cookie or CSRF token; Bearer success produces
  only the access log); status-aware access-log policy: only successful
  public static reads (`200`/`206`/`304` on `/p/`, `/files/`, `/manifests/`)
  and a successful exact `/api/v1/telemetry` response (`204`) omit the client
  address, while non-2xx static/telemetry responses (`404`/`405`/`413`/`429`,
  including `/api/v1/telemetry/` unknown 404) and every other path log only
  the hashed `client`; no path logs a plaintext `remote`. The 16-hex client
  hash is for correlation/redaction, not cryptographic anonymization of IPv4
  space. If `DIST_BASE_URL` is empty, URL generation, HSTS/Secure scheme
  detection and download source classification trust `X-Forwarded-Proto`/
  `Host` only from `DIST_TRUSTED_PROXIES` (untrusted direct requests fall back
  to `http://localhost`, or `https://localhost` for direct TLS). Direct TLS
  (`r.TLS != nil`) always wins over `X-Forwarded-Proto` for all scheme
  derivation (HSTS/Secure, CSRF expected origin, base URL, download `source`):
  a trusted proxy's `X-Forwarded-Proto: http` cannot downgrade direct TLS.
  OpenResty adds its own login `limit_req`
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
  immutable caching on successful 200/206/304 responses only (416/404/405/500
  and JSON errors use `no-store`).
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
- `Strict-Transport-Security: max-age=31536000` — **only over HTTPS** (direct
  TLS, which always takes precedence over `X-Forwarded-Proto`, or
  `X-Forwarded-Proto: https` from a trusted OpenResty peer; never on plain
  HTTP, even when `DIST_BASE_URL` is `https://…`), and intentionally **without**
  `includeSubDomains` / `preload`. The Go service trusts
  `X-Forwarded-Proto` (and, when `DIST_BASE_URL` is empty, `Host` for URL
  derivation) only when the direct TCP peer is in `DIST_TRUSTED_PROXIES`
  (default loopback and replaced when set): keep port 8081 loopback-only and
  have OpenResty overwrite the header with `$scheme`; untrusted direct clients
  cannot trigger HSTS or pollute URLs (`http://localhost` fallback, or
  `https://localhost` for direct TLS). The same `DIST_TRUSTED_PROXIES` list
  controls `X-Real-IP`/`X-Forwarded-For` trust for client-IP extraction in
  login/Bearer and telemetry limits, fingerprints, download source and access
  logs. Port 80 → 443 redirects belong in the proxy layer and are unchanged by
  this policy.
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
   - Whole host reverse-proxied to Go (the online production form; equivalent
     to option ②, and it **must** use `DIST_SERVE_STATIC=true`): the redeployed
     Go binary serves `/manifests/`, `/files/`, `/p/` and emits all headers +
     Go-side download/check counters automatically. Still check online
     OpenResty does not strip, override or duplicate them (`proxy_hide_header` /
     `add_header` for CSP, XFO, Referrer-Policy, Permissions-Policy, HSTS,
     X-Content-Type-Options) and that `proxy_set_header X-Forwarded-Proto
     $scheme;` is set (and any client-supplied `X-Forwarded-Proto` is
     overwritten). Rebuild/redeploy the image so
     `/usr/local/share/dist-admin/theme-init.js` exists. **Remove or omit the
     template's static alias/icon blocks in this mode** (nginx longer
     prefix/regex locations win over `location /`: 404 if `/srv/app-dist` is
     unmounted, or disk-served aliases bypassing Go counting/rate limits/cache
     headers if mounted); use the whole-host snippet or a separate template.
     See item 9 for the shared rules (telemetry/login exact locations, `/api/`
     timeouts, server `limit_conn`, optional catch-all `limit_req`, headers) to
     sync.
   - Static `alias` locations + `/api/`/`/admin` proxy (option ①,
     `DIST_SERVE_STATIC=false`): update the online server block from
     `deploy/openresty/app-dist.conf`. At minimum add the matching headers
     with `always` to `/manifests/`, `/files/`, `/p/`, the icon regex
     `location ~ ^/p/…/assets/icon-…`, `/api/v1/health`, `/api/`, the exact
     `/api/v1/admin/login` location (item 8), `location = /admin` +
     `location /admin/` (not bare `location /admin`), the hidden-file deny
     location, root redirect `location = /` and fallback `location /`.
     Add `disable_symlinks on from=/srv/app-dist;` to `/manifests/`, `/files/`,
     `/p/` and the icon regex static alias locations (option ① only; whole-host
     Go mode omits those aliases and Go enforces Lstat/symlink/regular-file
     checks itself).
     The template now has 13 location blocks including the exact login and
     telemetry throttles and the status-gated cache map; `security_headers_test.go`
     guards drift. Go-side static counting/rate limits are inactive in this
     mode; the template static limits/headers are the edge protection.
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
   immutable on successful 200/206/304 only. In the template `/files/` and icon
   regex use the status map `$appdist_static_immutable_cache_control`
   (`default "no-store"`) so nginx-generated 403/404/429/503 errors are never
   cached as immutable; index/landing/manifests stay revalidated (the
   `/manifests/` and `/p/` static blocks keep `no-cache` on errors, `/p/` +
   icon use landing-class security headers). Go's static error responses
   (416/404/405/500 and JSON errors) use `Cache-Control: no-store`. For
   rollback, remove the status `map` block and its two `add_header
   Cache-Control` references together (a dangling variable fails `openresty
   -t`).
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
   capacity, sets a 5 s login JSON body read deadline only once JSON body
   reading begins (earlier returns use the entry default), caps per-IP in-flight
   reservations at 2 and enforces per-IP/account/global limits when the online
   proxy has not been updated, but sync this layer (including explicit
   `proxy_request_buffering on;`; do not inherit `/api/`'s streaming `off`) to
   absorb floods and slow bodies at the edge as defense in depth. Keep
   rate/burst tuned for expected admin traffic (e.g. a NATed office), never
   remove the zone from the `http {}` context during normal operation, and
   check the anchored definition count reports exactly 1:
   `openresty -T | grep -cE '^[[:space:]]*limit_req_zone[[:space:]][^;]*zone=admin_login:'`.
   (An unanchored `grep -c 'zone=admin_login'` also matches each `limit_req`
   reference and over-counts.) For
   rollback, the zone line and the exact login location must be removed
   together (see the rollback note below). The template has 13 location blocks
   including this exact login block, the exact `/api/v1/telemetry` block
   (item 9), and the status-gated cache map; drift is checked in
   `server/internal/publish/security_headers_test.go`.
9. **Public write/read path throttling, status-gated cache headers and
   connection limits (PR-2).** The `http {}` context must also define the
   public zones and the static Cache-Control status map exactly once across the
   whole config (next to `admin_login`, before the first `server {`):
   ```nginx
   limit_req_zone $binary_remote_addr zone=appdist_telemetry:10m rate=2r/s;
   limit_req_zone $binary_remote_addr zone=appdist_static_read:10m rate=20r/s;
   limit_conn_zone $binary_remote_addr zone=appdist_public_conn:10m;
   map $status $appdist_static_immutable_cache_control {
       200 "public, max-age=31536000, immutable";
       206 "public, max-age=31536000, immutable";
       304 "public, max-age=31536000, immutable";
       default "no-store";
   }
   ```
   The `/files/` and icon-regex locations use
   `add_header Cache-Control $appdist_static_immutable_cache_control always;`
   (not a literal `immutable ... always;`): only 200/206/304 get the year-long
   immutable value, while nginx-generated errors (403/404/429/503) get
   `no-store`, so a transient edge rejection cannot be cached for a year. Keep
   the six security headers `... always` on all locations. Apply the limits as
   in the template:
   - server context: `limit_conn appdist_public_conn 50;` (nginx's default
     `limit_conn` status is **503**; it is inherited by every location;
     HTTP/2 multiplexes many streams over one connection, so `limit_conn`
     counts connections rather than requests/streams);
   - exact `location = /api/v1/telemetry` (near `/api/`):
     `limit_req zone=appdist_telemetry burst=20 nodelay; limit_req_status 429;`
     `client_max_body_size 8k; client_body_timeout 10s;
     proxy_request_buffering on; proxy_read_timeout 30s;
     proxy_send_timeout 30s;` plus the same `proxy_set_header`/`proxy_hide_header`
     + API-class `add_header` set as item 3. `client_max_body_size 8k` keeps
     4–8 KiB bodies reaching Go (so Go returns its JSON `413
     payload_too_large`), while bodies > 8 KiB get an nginx **HTML 413** and
     `limit_req` bursts get an nginx **HTML 429**; those nginx pages carry the
     API-class security headers but **no JSON error body, `Retry-After` or
     `Cache-Control: no-store`** (documented boundary; clients should handle
     both forms);
   - static `alias` locations `/manifests/`, `/files/`, `/p/` and the icon
     regex location: `limit_req zone=appdist_static_read burst=60 nodelay;`
     (icon burst 120) and `limit_req_status 429;`, with the status-gated
     `Cache-Control` map above on `/files/` and icon regex. Actual edge error
     headers by location: `/files/` and icon errors (403/404/429/503) get
     `Cache-Control: no-store` via the map (`/files/`: API-class security
     headers; icon: landing-class); `/manifests/` and `/p/` static blocks keep
     `Cache-Control: no-cache always` on errors with API-class vs landing-class
     security headers; API proxy locations (telemetry/login/health/api/admin)
     have no nginx `Cache-Control` header on nginx-generated errors;
   - **layered semantics (do not conflate Go and edge limits):** Go's static
     download/check counting layer (120/min/IP + 6000/min global) **never
     rejects a read**: over Go's limit it skips only the count and still returns
     200/206/304/HEAD. The nginx `limit_req`/`limit_conn` layer is stricter
     defense in depth for the template's static locations (option ①) or an
     optional catch-all limit (option ②): over an edge limit nginx returns
     **429** (`limit_req`, HTML, no `Retry-After`) or **503** (`limit_conn`,
     HTML, no `Retry-After`) and the request never reaches Go; cache/security
     headers follow the matched location rules above. False-positive tuning matters:
     NAT/CGNAT/office users share one client IP; parallel Range downloaders
     consume a slot per request; the `appdist_static_read` zone is a single
     per-IP bucket shared across `/manifests/`, `/files/`, `/p/`, icons (and
     `location /` in option ②), 20r/s with per-location burst 60/120; and if a
     CDN/WAF fronts OpenResty without `set_real_ip_from`/`real_ip_header`
     pointing at the CDN and overwriting `X-Real-IP`, every user shares the
     CDN origin IP's bucket and the 50-connection `limit_conn` budget (a
     global-failure risk). Configure nginx real-IP from trusted CDN ranges
     before enabling edge static limits in front of a CDN; otherwise raise /
     relax burst and `limit_req` for expected shared-IP traffic (or omit the
     optional catch-all `limit_req` in option ② while retaining Go's
     count-side limits), and monitor 429/503 during rollout;
   - **whole-host Go mode (online form, `DIST_SERVE_STATIC=true` / option ②):**
     **remove or omit the template's static alias/icon blocks** (`/manifests/`,
     `/files/`, `/p/`, icon regex) — nginx longest-prefix/regex matching would
     otherwise select them over `location /` (404 without a mounted
     `/srv/app-dist`, or disk aliases bypassing Go counting/rate limits/cache
     headers); use the whole-host snippet or a separate template. Go then
     emits the static cache headers (only 200/206/304 keep the configured
     policy; 416/404/405/500 and other non-success statuses get `no-store`),
     performs its own Lstat/dotfile/symlink/regular-file checks (so the
     template `disable_symlinks` directive is not needed here) and counts
     downloads/checks only for actual 200 responses (Range/206, 304 and HEAD
     are not counted; a defensive 206 status branch remains). Confirm
     `DIST_ADMIN_STATIC_DIR` and `<DataDir>/{files,manifests,public/p}` are not
     symlinks: symlinked roots yield `/admin/` 503 and static 404 (a symlink at
     `DataDir` itself is unaffected). Rules that actually need syncing online in this
     mode are: zones + status cache map, server `limit_conn`, the exact
     `/api/v1/telemetry` location (item 9), exact
     `/api/v1/admin/login` (item 8), `/api/` timeouts, the whole-host proxy
     `location /` with forwarded headers + `proxy_hide_header` + security
     `add_header ... always`, and optionally the static-read `limit_req` on
     `location /` (edge rejection applies only if you add it). In option ①
     (`DIST_SERVE_STATIC=false`) the static alias locations and their edge
     limits are the active edge protection, but Go-side static counting/rate
     limits are inactive (heartbeats/telemetry still work);
   - tighten timeouts on per-request exact locations: login keeps its existing
     `limit_req zone=admin_login burst=5 nodelay;` and
     `proxy_request_buffering on;` and adds `client_body_timeout 10s;
     proxy_read_timeout 30s; proxy_send_timeout 30s;`; `/api/` keeps long
     upload limits (`client_max_body_size 1024m; proxy_send_timeout 600s;`)
     with `client_body_timeout 300s; proxy_read_timeout 180s;`. These are
     per-request I/O timeouts, not a total upload deadline; verify a 10m-scale
     publish upload against the real gateway before syncing, since
     `proxy_read_timeout 180s` can matter when waiting for upstream responses
     on slow publishes.
   The Go binary independently enforces its own public-path limits
   (telemetry 120/min/IP sliding + 6000/min global -> `429 rate_limited` JSON
   with `Retry-After` + `no-store`; static download/check counting 120/min/IP +
   6000/min global, which skips only the count above the limit and still
   serves the file/manifest), plus version normalization/key caps/size caps and
   batched analytics writes. The nginx layer is defense in depth; sync it when
   the online config is being updated.
10. **Legacy analytics file check (PR-2 M-2).** Before/after deploying the
    hardened binary, inspect the existing analytics files (read-only):
    ```bash
    ls -lh /srv/app-dist/analytics/installs/
    du -h /srv/app-dist/analytics/daily/* 2>/dev/null
    # optional entry counts: jq '.installs | length' .../analytics/installs/<product>.json
    # jq '{active:(.active|length),updates:(.updates|length),checks:(.checks|length),downloads:(.downloads|length)}' \
    #   /srv/app-dist/analytics/daily/<product>/<YYYY-MM-DD>.json
    ```
    Normal caps are installs 20000, active 20000, updates 2000, check keys 256,
    download keys 512, file 16 MiB (or the current `DIST_ANALYTICS_MAX_*` env).
    Legacy/preseeded files over caps are trimmed on first load and at startup
    cleanup (installs by oldest `lastSeen`; updates from the head keeping the
    newest events; Active/Downloads/Checks in ascending lexicographic key order
    because they have no per-key timestamp; the file-size safety net applies
    the same order), then rewritten on flush/cleanup. Startup cleanup also
    rewrites retained files whose re-encoded size exceeds
    `DIST_ANALYTICS_MAX_FILE_BYTES` even when entry caps are satisfied. Files
    larger than `DIST_ANALYTICS_MAX_FILE_BYTES` on disk are moved aside to a
    unique `<file>.oversized.<YYYYMMDDTHHMMSSZ>` name (atomically reserved
    with `O_CREATE|O_EXCL` plus numeric suffix so earlier backups are never
    overwritten) with a throttled WARN and that file starts from empty —
    quarantined files are excluded from the 400-day cleanup and must be
    inspected/archived/deleted deliberately; if the rename fails the oversized
    file is left in place unparsed (a later bounded flush overwrites it) and
    the WARN states this, a vanished path is not reported as rename failure,
    and a raced valid small replacement is restored with no-replace
    `os.Link`+remove semantics (never overwriting a newer concurrent write;
    restore requires a same-directory hard link, so on filesystems without
    hard-link support such as FAT/exFAT/SMB/FUSE the WARN includes the error,
    the valid small file stays at `.oversized.<timestamp>` for manual
    recovery, and that day starts empty until the next flush). Watch
    memory/disk during the first requests after upgrade.
11. **Validate before reload.**
   ```bash
   openresty -t && openresty -s reload
   ```

Verify from outside (HTTPS) — each class must return its CSP/XFO/Referrer/
Permissions-Policy/nosniff plus HSTS, with no `Access-Control-*` and no
duplicate headers:

```bash
BASE="https://download.<main-domain>"
openresty -T | grep -cE '^[[:space:]]*limit_req_zone[[:space:]][^;]*zone=admin_login:'            # expect exactly 1 definition
openresty -T | grep -cE '^[[:space:]]*limit_req_zone[[:space:]][^;]*zone=appdist_telemetry:'      # expect exactly 1 definition
openresty -T | grep -cE '^[[:space:]]*limit_req_zone[[:space:]][^;]*zone=appdist_static_read:'    # expect exactly 1 definition
openresty -T | grep -cE '^[[:space:]]*limit_conn_zone[[:space:]][^;]*zone=appdist_public_conn:'   # expect exactly 1 definition
openresty -T | grep -c 'map $status $appdist_static_immutable_cache_control' # expect 1
for p in /api/v1/health /api/v1/admin/login /p/<product>/ /admin/ /manifests/<product>/mac/stable/latest.json; do
  echo "== $p"
  curl -sSI "$BASE$p" | grep -iE '^(HTTP/|content-security-policy:|x-frame-options:|referrer-policy:|permissions-policy:|strict-transport-security:|x-content-type-options:|access-control-)'
done
# Plain HTTP (e.g. loopback) must not carry HSTS:
curl -sSI "http://127.0.0.1:8081/api/v1/health" | grep -i '^strict-transport-security:' && echo BAD || true
# Static cache headers: 200/206/304 keep immutable policy; invalid Range 416 is no-store.
ASSET="$BASE/files/<product>/<platform>/<channel>/<version>/<filename>"
curl -sSI "$ASSET" | grep -iE '^(HTTP/|cache-control:)'
curl -sSI -H 'Range: bytes=0-3' "$ASSET" | grep -iE '^(HTTP/|cache-control:)'
curl -sSI -H 'Range: bytes=999999999-' "$ASSET" | grep -iE '^(HTTP/|cache-control:)'  # expect 416 + no-store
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
`location = /api/v1/telemetry` block / static `limit_req` lines, remove
`appdist_public_conn` with the server `limit_conn` line, and remove the
`map $status $appdist_static_immutable_cache_control` block together with both
static `add_header Cache-Control $appdist_static_immutable_cache_control`
references (a dangling zone/variable/map reference fails `openresty -t`). Run
`openresty -t && openresty -s reload` afterwards. If only the Go binary is
rolled back while the new OpenResty config stays, the exact login and telemetry
locations still proxy to the same backend and can remain (the token/telemetry
JSON contracts are unchanged); the PR-2 edge static rejections remain stricter
than Go's count-only skip. Rolling the Go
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
`dist_admin_session`, so admins re-login once). The exact OpenResty login and
telemetry throttle locations can stay with the previous binary (they proxy to
the same `/api/` backend); remove them only as part of the paired OpenResty
rollback above. Before rolling back, make sure
`DIST_ADMIN_TOKEN_SHA256` is still configured in the env file if you switched
to a PHC-only `DIST_ADMIN_PASSWORD_HASH`; after rolling forward again, legacy
logins transparently upgrade to Argon2id. Revert `DIST_TRUSTED_PROXIES` only
with its default loopback behavior in mind; older binaries ignore it.

#### PR-2 public write-surface hardening: config, behavior and online OpenResty difference list

The Go service now batches analytics writes under a dedicated analytics lock
and hardened debounce/version/key/file caps (see `deploy/dist-publisher.env.example`
and `docs/protocol.md` §5.13/§6.1/§11). New optional env vars (defaults are the
hardened path):

| Env var | Default | Accepted range / purpose |
| --- | --- | --- |
| `DIST_ANALYTICS_SYNC_WRITES` | `false` | `true` flushes immediately on every accepted heartbeat/count (still debounced/capped); rollback/debug switch from batched writes |
| `DIST_ANALYTICS_COUNTS_ENABLED` | `true` | `false` disables Go-side download/check counters while keeping static reads and telemetry normal |
| `DIST_ANALYTICS_FLUSH_INTERVAL` | `10s` | `1s`–`5m`: periodic batch flush interval and max crash data-loss window |
| `DIST_ANALYTICS_FLUSH_BATCH` | `256` | `1`–`100000`: dirty-operation count that triggers an early flush |
| `DIST_ANALYTICS_DEBOUNCE` | `30s` | `5s`–`10m` (30–60s recommended): per-install heartbeat debounce window; debounced hits are ignored without updating `lastSeen` or dirtying files (requires the day's Active entry to still exist — if Active was evicted/trimmed at cap, the heartbeat is accepted again and can re-add/refresh Active) |
| `DIST_ANALYTICS_MAX_INSTALLS` / `_MAX_ACTIVE` | `20000` | `1`–`1000000`: per-product install map / per-day active map caps (installs oldest by `lastSeen`; Active is LRU while running and falls back to ascending lexicographic key order after restart/load/trim; legacy over-cap files trimmed on load/startup) |
| `DIST_ANALYTICS_MAX_UPDATES` | `2000` | `1`–`1000000`: per-day update events cap (plus 4/install/day, 10m same-transition coalesce; oldest events trimmed from head on file-size trim) |
| `DIST_ANALYTICS_MAX_CHECK_KEYS` / `_MAX_DOWNLOAD_KEYS` | `256` / `512` | `1`–`100000`: per-day counter key caps |
| `DIST_ANALYTICS_MAX_FILE_BYTES` | `16777216` | `1024`–`1073741824` (default 16 MiB): hard per-file size cap (safety-net trimming); on-disk files above this are moved to a unique `<file>.oversized.<YYYYMMDDTHHMMSSZ>` quarantine name before parse |

Out-of-range or non-numeric `DIST_ANALYTICS_*` values fail startup config
validation (see item 10 for the legacy analytics file/ops check).

**Online OpenResty differences to sync for PR-2** (repository template
`deploy/openresty/app-dist.conf` is authoritative; this repository does not
edit production config — confirm and apply online separately):

1. `http {}` zones (unique names, defined once before the first `server {}`):
   `appdist_telemetry` (2r/s), `appdist_static_read` (20r/s),
   `appdist_public_conn`, and the status map
   `map $status $appdist_static_immutable_cache_control` (200/206/304 immutable,
   default `no-store`); keep `admin_login` from PR-3.
2. Server-level `limit_conn appdist_public_conn 50;` (default status **503**;
   inherited everywhere; counts connections, not HTTP/2 streams).
3. New exact `location = /api/v1/telemetry` (13th block): telemetry
   `limit_req` burst 20 status 429, `client_max_body_size 8k`,
   `client_body_timeout 10s`, `proxy_request_buffering on`,
   `proxy_read_timeout 30s`, `proxy_send_timeout 30s`, plus the same
   `proxy_hide_header` + API-class `add_header` set as other proxy locations.
   nginx-generated telemetry 429/413 (>8 KiB or edge limit) are HTML with
   security headers but no JSON/`Retry-After`/`no-store`.
4. Static locations `/manifests/`, `/files/`, `/p/` and icon regex:
   `limit_req zone=appdist_static_read burst=60 nodelay;` (icon burst 120) and
   `limit_req_status 429;`; `/files/` and icon regex use the status-gated
   `add_header Cache-Control $appdist_static_immutable_cache_control always;`
   (never literal immutable `always`, so 403/404/429/503 become `no-store`).
5. Timeouts: login exact location adds `client_body_timeout 10s;
   proxy_read_timeout 30s; proxy_send_timeout 30s;` (keep PR-3's
   `proxy_request_buffering on;` and `limit_req zone=admin_login`); `/api/`
   changes to `client_body_timeout 300s; proxy_read_timeout 180s;` while
   keeping `client_max_body_size 1024m; proxy_send_timeout 600s;` and
   `proxy_request_buffering off;` for uploads. These are per-request I/O
   timeouts, not a total upload deadline; verify a 10m-scale upload against the
   real gateway before syncing online (`proxy_read_timeout 180s` can affect slow
   publishes). All PR-1/PR-3 headers and login throttling must remain as in the
   template.
6. **Mode and layered limits:** Go-side protections (telemetry 120/min/IP
   sliding + 6000/min global -> JSON 429 + `Retry-After`; static count
   120/min/IP + 6000/min global with count-only skip and 200/206/304/HEAD still
   served; version normalization; cap/debounce/batch) are effective in the
   mandatory whole-host Go deployment (`DIST_SERVE_STATIC=true` / option ②).
   If the online deployment is option ① (`DIST_SERVE_STATIC=false`, OpenResty
   static alias), Go static count/rate limits are inactive and the template
   static `limit_req`/`limit_conn`/headers are the edge protection. In both
   modes the OpenResty edge limits are stricter than Go: over edge limit nginx
   returns 429 (`limit_req`) or 503 (`limit_conn`) HTML and rejects the request
   before Go (cache/security headers follow the matched location as in item 9:
   `/files/` + icon errors `no-store`, `/manifests/` + `/p/` `no-cache`, API
   proxy edges no `Cache-Control`); tune for NAT/CGNAT, parallel Range downloads
   (one slot/request), shared `appdist_static_read` bucket across static paths,
   and CDN `set_real_ip_from`/`real_ip_header` (without real_ip all users share
   the CDN origin IP bucket and 50-connection budget). In whole-host Go mode
   the template static alias/icon blocks must be removed/omitted
   (they outrank `location /`; see item 9); sync the exact telemetry/login
   locations, `/api/` timeouts, server `limit_conn`, whole-host proxy
   headers/`proxy_hide_header`/security headers, and optional catch-all
   `limit_req` on `location /`.
7. **Legacy analytics files:** run the item 10 check for
   `analytics/installs/*.json` and `analytics/daily/*/*.json` sizes/entry
   counts; legacy over-cap files converge on load/startup and oversized files
   move to a unique `.oversized.<YYYYMMDDTHHMMSSZ>` quarantine name (excluded
   from 400-day cleanup; rename failure leaves the file unparsed in place;
   raced restore uses no-replace `os.Link`+remove); archive/back up
   `.oversized.<timestamp>` files as needed before rollback/cleanup. Analytics
   queries load only the daily files needed for the query window, fixed last
   30 days, and stable-release adoption range through today; older/future
   files are skipped without read/parse/query-time quarantine.
8. **Go static Cache-Control and error headers:** the redeployed Go binary gates
   `/files/`, `/p/` icon, `/manifests/`, `/p/` and `/admin/assets/*`
   `Cache-Control` by final status: only 200/206/304 keep the configured
   immutable/`no-cache` value; 416 Range errors, 404/405/500 and JSON errors
   use `no-store`; `/p/<product>` and `/admin` redirects use `no-store`. Edge
   nginx error headers remain location-specific: `/files/` + icon errors get
   `no-store` via the status map, `/manifests/` and `/p/` keep `no-cache`, API
   proxy edge errors have no `Cache-Control`; security headers stay unchanged
   via `always`. Verify with a valid GET, Range 206, conditional/IMS 304 and an
   unsatisfiable Range 416 on a static URL.
9. **Online rollout checklist for whole-host Go (option ②):** remove or omit
   the template's static alias/icon blocks (they outrank `location /`; item 9),
   set `DIST_SERVE_STATIC=true`, inspect/back up legacy analytics and any
   `.oversized.<timestamp>` files (item 10), run `openresty -t && openresty -s reload` and
   anchored zone-definition checks (item 8/11), then smoke-check static
   200/206/304/416 cache headers and edge 429/503 HTML behavior.

Rollback of PR-2: configuration-only first — set
`DIST_ANALYTICS_SYNC_WRITES=true` to return to synchronous per-event writes
(still hardened with debounce/caps), or `DIST_ANALYTICS_COUNTS_ENABLED=false`
to stop download/check counting; analytics JSON schema is unchanged
(`schemaVersion: 1`, same fields; old binaries read the new files and new
binaries read old files). A code rollback to a pre-PR-2 binary is
schema-compatible but restores the old per-request write amplification. Before
rolling back, back up/inspect `<DataDir>/analytics/` if needed: the hardened
binary may have trimmed legacy over-cap files and moved oversized files to
`<file>.oversized.<timestamp>` quarantine names, and rolling back does not
restore that state. Keep
the new OpenResty config with the older backend if you are only rolling back the
Go binary: the exact telemetry/login locations still proxy to the same `/api/`
backend, static aliases still serve the same paths, and the status-gated cache
headers remain valid (if the older binary does not emit `Cache-Control` no-store
on error JSON, the OpenResty map still prevents immutable caching of static
alias errors; Go-served static errors in option ② should be verified). If you
also roll back the OpenResty template, remove the PR-2 zones, exact telemetry
location, static `limit_req`, status map + its two `add_header` references,
and server `limit_conn` **together** so `openresty -t` passes; see the PR-3
rollback note above.


#### PR-4 reliability hardening: config, behavior and online differences

The Go service now separates internal error details from client responses
(`500` is always fixed `{"error":"internal_error","message":"internal server
error"}`; details only in logs), wraps every route in panic recovery (logs
stack server-side, returns the same fixed JSON 500 when no response has been
committed; when headers/partial body were already written it aborts the
connection via `http.ErrAbortHandler` and logs access status 500 + `panic=true`
instead of returning normally; PR-6 adds the abort behavior), adds static file
depth defense (PR-6 strengthens this to `os.Root` handles + `os.SameFile`
inode checks + `O_NONBLOCK` final open; dotfiles, symlinks, directories,
FIFOs/devices and non-allowlisted admin asset extensions return 404; admin
index symlinks yield the friendly 503 hint), unifies access-log redaction
(PR-6 makes this status-aware: only successful public static 200/206/304 and
exact telemetry 204 omit the client address; non-2xx static/telemetry,
`/api/v1/telemetry/` unknown 404, and all other paths log only the hashed
trusted-proxy `client`, never plaintext `remote`), gates
`X-Forwarded-Proto`/`Host` derivation (empty `DIST_BASE_URL`, HSTS/Secure
scheme, download source) to trusted proxies with `http://localhost` fallback
(PR-6 makes direct TLS always win over `X-Forwarded-Proto`), and counts
download/check analytics only for actual `200` responses (Range/206,
304/416/HEAD and other responses are not counted; the server retains a
defensive `206` status branch in the counter hook, but Range requests never
attach the hook). New env override:

| Env var | Default | Accepted range / purpose |
| --- | --- | --- |
| `DIST_SMALL_BODY_READ_TIMEOUT` | `15s` | `1s`–`5m`: default request-body read deadline installed at the HTTP entry point for every body-bearing request (known non-zero `Content-Length` or transfer coding), including early 415/429/401/404/405/health/static responses that never read the body, so keep-alive drains are bounded. When the declared body was never sent or was stopped, the response waits until this deadline (default up to ~15s) then returns with `Connection: close`; a fully sent body drains immediately and keeps keep-alive reusable — except multipart upload error paths, which expire the deadline immediately and set `Connection: close` even when the body was fully sent (not reusable). Small JSON endpoints (public telemetry/rollback, admin profile/create/PATCH/retention/cleanup/sweep/rollback) reset the same deadline while reading; admin login's exact 5 s deadline applies only once `readJSONBodyWithTimeout` begins (including oversized 413), while earlier login returns such as wrong Content-Type 415 use this entry default; accepted multipart uploads override it with `DIST_UPLOAD_TIMEOUT` (default `10m`). Successful JSON reads clear the deadline; JSON error/timeout paths keep/expire it. After a complete multipart closing boundary the handler sets this short drain deadline instead of clearing it (extra/epilogue transport bytes and missing_manifest required-field failures time out and close); upload errors before body completion expire the deadline immediately and set `Connection: close`. Oversized JSON bodies keep the fixed 413 `payload_too_large` body/code with a ~100ms oversize-drain budget and a 256 KiB remaining-byte ceiling: complete declared/chunked bodies within budget return immediately and stay reusable; complete bodies whose remaining bytes exceed 256 KiB get an immediate 413 with `Connection: close`; clients that stop after crossing the limit get a prompt `Connection: close` (immediately when remaining declared bytes exceed 256 KiB, otherwise after ~100ms) instead of waiting for the full login/small-body deadline. Bodyless GET/HEAD requests get no deadline. Keep this value ≤ the matching location's `proxy_read_timeout` (login/telemetry 30s, `/api/` 180s) or raise the proxy timeouts together. No global `http.Server.ReadTimeout`. |

Online OpenResty differences to sync for PR-4 (repository template
`deploy/openresty/app-dist.conf` is authoritative; production config is not
touched by this repository):

1. In option ① (`DIST_SERVE_STATIC=false`), add `disable_symlinks on
   from=/srv/app-dist;` to the static alias locations `/manifests/`, `/files/`,
   `/p/` and the icon regex (defense in depth matching Go's Lstat checks). In
   whole-host Go mode (`DIST_SERVE_STATIC=true`) those alias/icon blocks must be
   removed/omitted as in item 9; Go enforces symlink/dotfile/regular-file
   checks directly.
2. Confirm `DIST_BASE_URL` is non-empty in production (the service logs an
   unconditional startup warning whenever it is unset, including local
   loopback development, and the warning text calls out the untrusted-proxy
   consequences). If a legacy environment intentionally leaves it empty,
   URLs/scheme/download-source trust forwarded headers only from
   `DIST_TRUSTED_PROXIES`; untrusted direct requests get `http://localhost`
   (or `https://localhost` for direct TLS), HSTS is not sent, and
   cookie-session writes through a TLS-terminating proxy that is not listed in
   `DIST_TRUSTED_PROXIES` return `403 csrf_origin_mismatch`. Setting
   `DIST_BASE_URL` and including the proxy address/subnet in
   `DIST_TRUSTED_PROXIES` is the supported production configuration.
3. Optionally set `DIST_SMALL_BODY_READ_TIMEOUT` if the default 15s entry
   deadline for all body-bearing requests (including early returns and the
   upload drain window) is not appropriate; keep the exact login location's
   5 s Go deadline and `proxy_request_buffering on;` unchanged, and keep
   `DIST_SMALL_BODY_READ_TIMEOUT` ≤ the corresponding location's
   `proxy_read_timeout` (login/telemetry 30s, `/api/` 180s) or raise the proxy
   timeouts together, otherwise nginx may return 504 before Go's deadline.
4. Rollback of PR-4 is code/config only with no data-format change:
   `analytics` JSON schema stays `schemaVersion: 1`; `.oversized.<timestamp>`
   quarantine files are ignored by older binaries and the 400-day cleanup, so
   archive/remove them deliberately; `DIST_SMALL_BODY_READ_TIMEOUT` is optional
   and ignored by older binaries. Rolling back Go does not remove
   `disable_symlinks` from the new OpenResty template: keeping the new
   template keeps the 4 `disable_symlinks` directives active in the option ①
   static alias/icon locations; only a full OpenResty template rollback
   removes those 4 lines together with their static alias/icon blocks (validate
   `openresty -t` first). Go-side Lstat checks roll back with the old binary;
   whole-host Go snippets are unaffected.
5. Deployment filesystem note (L-B3): `DIST_ADMIN_STATIC_DIR` or
   `<DataDir>/{files,manifests,public/p}` being a symlink is rejected by Go's
   static depth defense (`/admin/` returns the friendly 503 install hint;
   static paths return 404). Confirm none of those roots is a symlink before
   upgrading; a symlink at `DataDir` itself is unaffected (children under the
   symlinked parent resolve normally).

#### PR-6 contract/quality cleanup: behavior changes and rollback

No new env vars or data-format changes. Behavior changes to announce/roll back
with the binary:

- `minSupportedVersion` is now strictly less than `version` (`<`) for both
  public/manual publishes and the admin `PATCH` (admin-web validates the same
  shared rule); manifests with equal or greater values are rejected with `400
  invalid_min_supported_version` (old clients relying on `==` must change).
  `X.Y.Z` or `X.Y.Z-prerelease` only: no `+build` metadata and no leading `v`
  prefix are accepted.
- Cleanup and sweep default to preview: `POST .../cleanup` and `.../sweep`
  with an empty body, `{}`, or missing/null `dryRun` default to `dryRun=true`;
  destructive runs explicitly send `{"dryRun":false}`; non-object JSON bodies
  return `400 invalid_request` (`request body must be a JSON object`) and
  non-boolean `dryRun` values return `400 invalid_request` (`dryRun must be a
  boolean`). admin-web already sends explicit `true`/`false`.
- Admin auth runs before method/route checks on `/api/v1/admin/*` with two
  documented exceptions—public `POST /api/v1/admin/login` and public/idempotent
  `POST /api/v1/admin/logout` (no-session/Bearer-only 204 without
  `Set-Cookie`, cookie sessions still require Origin/CSRF; non-POST logout
  methods return `405` + `Allow: POST` first, without 401/503/CSRF). All other
  admin routes return uniform `401 unauthorized` for unauthenticated any-method
  requests (admin not configured → `503` first); authenticated wrong methods
  still get `405` + `Allow` (cookie unsafe methods still validate Origin/CSRF
  before `405`). Bearer login limits/backoff unchanged.
- Telemetry enumeration semantics are intentionally kept and documented:
  malformed product → `400 invalid_product`; valid unconfigured product →
  `404 product_not_found`; 120/min/IP + 6000/min global limiter unchanged;
  exact `/api/v1/telemetry` only (`/api/v1/telemetry/` = unknown 404).
- Access logging is status-aware: only successful static 200/206/304 and exact
  telemetry 204 omit the client hash; non-2xx static/telemetry and all other
  paths keep it; no plaintext IP/UA/installId.
- Direct TLS always wins over `X-Forwarded-Proto` for scheme/HSTS/CSRF/base
  URL/download source.
- Analytics queries load only the needed daily date union (query window ∪
  fixed last 30 days ∪ stable adoption ranges from publish day clamped to
  400-day retention); response fields/values unchanged, out-of-range files
  skipped without read/parse/query-time quarantine.
- Panic recovery after headers/partial body aborts the connection
  (`http.ErrAbortHandler`) and logs `status=500 panic=true`; pre-commit panics
  still return fixed JSON 500. Static paths use held `os.Root` handles +
  `os.SameFile` + `O_NONBLOCK` (symlink/root/intermediate/FIFO swap races);
  admin SPA opens `index.html` once and whitelist stays synced with
  `check-dist`; oversized quarantine reservation uses `O_CREATE|O_EXCL` and
  raced restore uses no-replace `os.Link`+remove (requires same-directory hard
  links; unsupported filesystems log the error and keep the valid small file
  at `.oversized` for manual recovery with the live path absent until flush).
- publish-dist script preserves trailing newlines (NUL still dropped), rejects
  option-like values beginning with `--` and empty host ports, and tests cover
  no-jq/python3 full E2E, URL policy, all 16 missing/option-like value options
  and no-UTF-8-locale warning; `publish-dist.sh --help` documents the `--*`
  value rejection and env-only invocation example; `docker-publish.yml`
  `prepare` verifies `v*` tag commit is an ancestor of `origin/main`
  (`fetch-depth: 0`, `git merge-base --is-ancestor`) before build/publish
  (residual limit: tags pointing to an old commit/old-base branch that does not
  contain this workflow change run the old workflow without the ancestry
  guard, so administrators must also configure **GitHub Rulesets/tag
  protection** restricting `v*` creation to release maintainers plus the
  Environment required reviewers/Prevent self-review, and verify the first
  real `v*` tag push including an annotated tag); `ci.yml` documents the
  negative VERSION build maintenance assumption.

Rollback: revert the PR-6 commit(s) — no schema/data migration. Behavior
reverts with the binary as listed above (empty cleanup/sweep body becomes
execute again; unauthenticated admin wrong method becomes 405; equal
`minSupportedVersion` accepted again). Reverting also restores
`scripts/publish-dist.sh` to its pre-PR-6 behavior (trailing-newline loss,
accepting option-like `--*` values and empty host ports) and
`docker-publish.yml` to no tag-ancestry check; CI workflow maintenance comments
are reverted with `.github/workflows/ci.yml`. No OpenResty template change is needed:
`deploy/openresty/app-dist.conf` is unchanged by PR-6, and existing PR-2/PR-4
zones, exact telemetry/login locations, status cache map, `disable_symlinks`
and headers remain authoritative (online differences list is unchanged).
Old binaries ignore new quarantine behavior and remain compatible with
`analytics` schemaVersion 1; no production OpenResty edit is performed by the
repository.

## 4.2 Docker Hub image publishing and pull-based deployment

The GitHub Actions workflow
[`.github/workflows/docker-publish.yml`](../.github/workflows/docker-publish.yml)
builds the root `Dockerfile` for `linux/amd64` and `linux/arm64` and publishes
the image to Docker Hub as:

```
<DOCKERHUB_USERNAME>/applish:<version>
<DOCKERHUB_USERNAME>/applish:latest    # stable versions only
```

`<DOCKERHUB_USERNAME>` is supplied by a secret (preferred: an Environment
secret on `dockerhub-release`; a repository secret also works) — no Docker
Hub username is hardcoded in the repository. The image is the same root
`Dockerfile` used by section 4.1 (with the `VERSION` build-arg set to the
published version), so runtime user, hardening, healthcheck and labels are
identical; the admin console also reports that same version at runtime via
`GET /api/v1/admin/session`, so the displayed value matches the image label
(the console adds a leading `v` for numeric versions — raw `0.2.4` is shown as
`v0.2.4` — while the label keeps the raw `0.2.4`). On the ECS you can then
pull a published image instead of building locally.

### 4.2.1 One-time GitHub Environment and Secrets configuration (owner)

The publishing jobs (`build`, `merge`) run in the GitHub Environment
`dockerhub-release`. Before the first publish, a repository admin must create
and protect it:

1. **Settings → Environments → New environment**, named `dockerhub-release`.
2. **Deployment protection rules**: enable **Required reviewers** and add at
   least one reviewer (for example the repository owner or release approver).
   Every publishing job waits for approval before it can read Docker Hub
   credentials or push; the `test` and `prepare` jobs hold no secrets and run
   first. Required reviewers are evaluated **per job** that references the
   environment: a release has two `build` matrix jobs (`linux/amd64`,
   `linux/arm64`) plus one `merge` job, so expect **three approvals in two
   waves** — any one reviewer from the required list can approve each job;
   approve both `build` jobs first, then the `merge` job once both builds
   finish. If **Prevent self-review** is enabled, the user who triggered the
   tag push/manual dispatch cannot approve that run. If multiple approval
   rounds are undesirable, evaluate combining jobs or accept the current
   per-job gate (least privilege).
3. **Deployment branches and tags**: choose **Selected branches and tags** and
   allow only `main` and `v*` tags (for example a branch rule `main` and a tag
   rule `v*`). This matches the in-workflow restriction (tag pushes, or manual
   dispatch from `main` only; see section 4.2.2).
4. **Secrets**: **preferred** — add `DOCKERHUB_USERNAME` and
   `DOCKERHUB_TOKEN` as **Environment secrets** on `dockerhub-release`
   (Settings → Environments → `dockerhub-release` → Environment secrets).
   Repository secrets with the same names also work (Environment secrets
   override repository secrets when both exist). The `build` and `merge` jobs
   reference the environment, so either form resolves there.

| Secret | Value | Notes |
| --- | --- | --- |
| `DOCKERHUB_USERNAME` | Docker Hub username (the namespace that owns the image) | Also forms the image repository prefix: `<username>/applish` |
| `DOCKERHUB_TOKEN` | Docker Hub **Access Token** with **Read & Write** permission | Docker Hub → Account Settings → Security → New Access Token → Access permissions: **Read & Write**. Do not use the account password. |

Environment protection rules are repository settings, not code: if the
environment does not exist yet, GitHub auto-creates an unprotected
`dockerhub-release` environment on the first run and no approval is required
until an admin adds the rules above. Confirm in **Settings → Environments** that
required reviewers and the branch/tag policy are active before relying on the
gate.

No other secrets are needed. The workflow uses `permissions: contents: read`
and never echoes secret values. The image name is built from
`secrets.DOCKERHUB_USERNAME` in job-level `env` inside the `build` and `merge`
jobs (it is never passed through job outputs, which GitHub skips for values
containing secrets). If either secret is missing, the `build` job fails with
a clear `::error::` annotation before any Docker Hub login or push starts.
Because that credential check runs at the start of `build`, **after** the
environment approval gate, a run with Environment secrets not yet populated
may pause for approval before reporting the missing-secret `::error::` —
confirm both secrets exist before the first publish.

**Tag source**: the workflow's `prepare` job checks out full history
(`fetch-depth: 0`) and, for `v*` tag pushes, resolves the tag commit and
requires `git merge-base --is-ancestor <tag-commit> refs/remotes/origin/main`
(fetching `main` if absent) before build/publish; a tag pointing to an unmerged
or side-branch commit fails with an `::error::`. **Residual design limit:**
the ancestry guard lives in the workflow file at the tagged commit, so pushing
a `v*` tag to an older commit or an old-base side branch that predates this
change runs the old workflow without the guard (environment approval and tag
permission remain the gate). Administrators should therefore configure
**GitHub Rulesets/tag protection** restricting creation of `v*` tags to
release maintainers (for example a tag ruleset targeting `refs/tags/v*` with
bypass disabled), configure the Environment required reviewers and consider
**Prevent self-review**, and validate the first real `v*` tag push (including
an annotated tag) before relying on it. Only release maintainers should push
`v*` tags. Manual dispatch remains limited to `refs/heads/main`.

### 4.2.2 Publish a release

Two triggers are supported:

- **Tag push** (preferred): push a `v*` tag; the version is the tag with the
  leading `v` removed:

  ```bash
  git tag v0.1.0
  git push origin v0.1.0
  # or push all local tags: git push --tags
  ```

- **Manual dispatch** (from `main` only): GitHub → **Actions** → **Docker
  publish** → **Run workflow** (select the `main` branch) → enter `version`
  (for example `0.1.0` or `1.2.3-rc.1`; a leading `v` is accepted and
  stripped) → **Run workflow**. Dispatching from any other branch or tag is
  refused by `prepare`, and the `build`/`merge` jobs are skipped.

Version and tag rules:

- `version` must match `X.Y.Z` or `X.Y.Z-<prerelease>` (for example `0.1.0`,
  `1.2.3-rc.1`, `2.0.0-beta.2`); anything else fails in `prepare`.
- **Prerelease versions (containing `-`) push only `<version>`** — they never
  update `latest`.
- Stable versions (`X.Y.Z`) push both `<version>` and `latest`.
- **Do not re-tag existing/old versions**: a synthetic tag such as
  `v999.0.0` pointing at an older `main` commit still passes the ancestry
  check and can move `latest` back to old code. Also, if `main` advances while
  a tag push is being processed, the ancestry check may transiently reject
  once; retry after confirming the tag commit is on `main`. Verify the first
  real tag push (including annotated tags) end-to-end.

Pipeline:

1. `test` (gate) — runs `go vet ./...` and `go test -race -count=1 ./...` in
   `server/`. `build` and `merge` require it.
2. `prepare` — validates the ref (`workflow_dispatch` only from
   `refs/heads/main`; tag pushes require the tag commit to be an ancestor of
   `origin/main`), the version/tag and exports only non-secret values
   (`version`, `latest`, `prerelease`). It checks out the repository with full
   history for the ancestry check but reads no Docker Hub secrets.
3. `build` (protected environment `dockerhub-release`) — matrix:
   `linux/amd64` on `ubuntu-latest`, `linux/arm64` on `ubuntu-24.04-arm`
   (`prepare` rejects non-main manual runs; `build`/`merge` also have a
   job-level `if` skip guard); checks both Docker Hub credentials, then
   runs `docker/setup-buildx-action` + `docker/login-action` (registry
   `docker.io`) + `docker/build-push-action` (context: repository root, file:
   `Dockerfile`, build-arg `VERSION=<version>`, `push: true`) pushing each
   architecture by digest (`push-by-digest=true`, `name-canonical=true`) and
   uploading the digest artifact.
4. `merge` (protected environment `dockerhub-release`) — downloads both
   digests, validates the `sha256:<64 hex>` format, logs in to Docker Hub,
   creates the multi-arch manifest with `docker buildx imagetools create -t
   ...:<version> [-t ...:latest]`, and verifies it with `docker buildx
   imagetools inspect` (both `linux/amd64` and `linux/arm64` present).

With required reviewers configured (section 4.2.1), approvals are counted per
publishing job: the two `build` matrix jobs (`linux/amd64`, `linux/arm64`)
each require approval, and `merge` requires another approval after both builds
succeed — expect **three approvals in two waves**. When **Prevent
self-review** is enabled, the user who triggered the publish cannot approve
it. All `uses:` references in this workflow and `ci.yml` are pinned to full
commit SHAs (list in section 4.2.5).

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
`DOCKERHUB_TOKEN` secret in GitHub (preferred: the `dockerhub-release`
Environment secret; a repository secret also works), re-run
`docker login docker.io` on the ECS if it was logged in, then revoke the old
token. The dist-publisher publish token (`DIST_PUBLISH_TOKEN`) is unrelated —
see section 9.

### 4.2.5 Supply-chain hardening, base images and rollback (PR-5)

All workflow `uses:` references are pinned to their latest release commit SHA
within the current major (verify with
`git ls-remote --tags https://github.com/<owner>/<repo> refs/tags/<tag> refs/tags/<tag>^{}`;
use the peeled `^{}` commit for annotated tags):

| Action | Version | Commit SHA | Used in |
| --- | --- | --- | --- |
| `actions/checkout` | v4.4.0 | `11d5960a326750d5838078e36cf38b85af677262` | `ci.yml`, `docker-publish.yml` |
| `actions/checkout` | v4.2.2 | `11bd71901bbe5b1630ceea73d27597364c9af683` | `admin-ci.yml` (unchanged pin) |
| `actions/setup-go` | v5.6.0 | `40f1582b2485089dde7abd97c1529aa768e1baff` | `ci.yml`, `docker-publish.yml` |
| `actions/setup-node` | v4.4.0 | `49933ea5288caeca8642d1e84afbd3f7d6820020` | `admin-ci.yml` |
| `docker/setup-buildx-action` | v3.12.0 | `8d2750c68a42422c14e847fe6c8ac0403b4cbd6f` | `docker-publish.yml` |
| `docker/login-action` | v3.7.0 | `c94ce9fb468520275223c153574b00df6fe4bcc9` | `docker-publish.yml` |
| `docker/build-push-action` | v6.19.2 | `10e90e3645eae34f1e60eeb005ba3a3d33f178e8` | `docker-publish.yml` |
| `actions/upload-artifact` | v4.6.2 | `ea165f8d65b6e75b540449e92b4886f43607fa02` | `docker-publish.yml` |
| `actions/download-artifact` | v4.3.0 | `d3f86a106a0bac45b974a628896c90dbdf5c8093` | `docker-publish.yml` |

`actions/publish-dist/action.yml` is a composite action with no `uses:`
references (only a shell step), so there is nothing to pin there. When
refreshing an action pin, resolve the tag to a 40-character commit SHA, update
the `# vX.Y.Z` comment, and let CI validate the workflow. `admin-ci.yml`
keeps its previously pinned `actions/checkout` v4.2.2 commit; `setup-node`
v4.4.0 is the existing `admin-ci.yml` pin (that is the only workflow using
`setup-node`).

**Base images** (multi-arch manifest-list digests for linux/amd64 + linux/arm64):

| Stage | Image (Dockerfile) | Digest |
| --- | --- | --- |
| `build` | `golang:1.27.5-alpine3.25` | `sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa` |
| `admin-build` | `node:24.24-alpine3.25` | `sha256:deb5d6677935319519001805859a80efb24b45a7e9e291f574809f3b938eba6f` |
| `runtime` | `alpine:3.25.1` | `sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e` |

- **Go**: `server/go.mod` requires `go 1.27.5` (current supported 1.27 patch,
  matching the `golang:1.27.5-alpine3.25` image); `ci.yml` and
  `docker-publish.yml` read `go-version-file: server/go.mod`, so setup-go
  follows automatically. `golang.org/x/crypto` was updated v0.31.0 → v0.62.0
  and `golang.org/x/sys` v0.28.0 → v0.51.0 to clear the module advisories
  reported by `govulncheck` (only `x/crypto/argon2` is imported; behaviour is
  unchanged and the existing tests pass). `govulncheck ./...` reports no
  vulnerabilities (zero symbol-level and zero module-level findings).
- **Node/Alpine**: Node 24.24 (LTS "Krypton", supported alongside 26) replaces
  Node 22 in the Docker `admin-build` stage and in `admin-ci.yml`; Alpine
  3.25.1 replaces the end-of-life 3.20 base.
- **Refresh procedure**: inspect a candidate image with
  `docker buildx imagetools inspect <image>:<newtag>` (or the Docker Hub tag
  API) for the manifest-list digest, update the `FROM` line and this table,
  then run the Docker build & smoke job (CI `docker` job) and record the new
  digest in the PR. Never revert to a floating tag without a digest.
- **Dockerfile `VERSION` injection surface**: both the `build` and `runtime`
  stages validate `VERSION` against `^[A-Za-z0-9._+-]+$` (non-empty) before use
  — in `build` before `-X main.version=...` and in `runtime` in a `RUN` before
  the OCI `version` label is evaluated; invalid build-args fail the build.
  `docker-publish.yml` keeps its `X.Y.Z[-prerelease]` regex whitelist.
- **Dependency audit gates**: `admin-web` dev dependencies are upgraded to
  `vitest` 5.1.2 and `jsdom` 31.3.0 (`parse5` 8.1.1, `@vitest/mocker` 5.1.2;
  `tinypool` is removed; `vite` stays 6.4.6), and `npm audit` reports 0
  vulnerabilities (prod and dev). `admin-ci.yml` runs `npm audit --omit=dev`
  (production must be clean) and `npm audit --audit-level=high` (all
  dependencies; high/critical must be clean while dev-only low/moderate
  advisories do not block CI). `ci.yml` runs
  `go install golang.org/x/vuln/cmd/govulncheck@v1.11.0` and
  `govulncheck ./...` in the Go server job (needs network access to
  `vuln.go.dev`; exits non-zero when reachable code is affected).
- **Publish script hardening** (`scripts/publish-dist.sh`): plain `http://` is
  refused for non-local hosts (only `localhost`, `127.0.0.1` and `[::1]` with
  no port or a valid numeric port 1–65535 are allowed; an empty port such as
  `http://localhost:` or `[::1]:` is rejected; remote hosts must use
  `https://`); `--token` is deprecated and prints a warning on stderr (use the
  `DIST_TOKEN` environment variable); missing option values **and** option-like
  values beginning with `--` fail with a clear usage error (exit 2) without
  echoing secrets. The jq/python3-free JSON fallback works byte-by-byte in the
  C locale, escapes quotes, backslashes and ASCII control bytes `0x01–0x1f`
  and `0x7f` (`\n`/`\r`/`\t` shortcuts or `\u00XX`), and passes UTF-8
  characters (CJK, emoji, C1 U+0080–U+009F encoded as multibyte sequences)
  through unchanged, so valid UTF-8 input yields a valid JSON string literal.
  **PR-6:** trailing newlines are preserved (sentinel trick); known fallback
  limitations: NUL bytes cannot be held in bash strings and are dropped, and
  invalid UTF-8 bytes are passed through unchanged. `scripts/test-publish-dist.sh`
  covers the JSON fallback (including trailing-newline case and a restricted-
  PATH full-script E2E without jq/python3), the local http host/port policy
  (7 accepted, 18 rejected including empty ports), all 16 options' bare and
  `--next-option` missing-value cases, misordered option values, and warns
  when no UTF-8 locale is available; it runs in the CI `Publish script checks`
  job. The composite action already passes the token via `DIST_TOKEN`. CI's
  negative VERSION `--target build` case carries a maintenance note in
  `ci.yml`: keep the target or tighten the assertion to the runtime error
  suffix so BuildKit's echoed command cannot false-pass.
- **Rollback**: these changes affect only build/CI/tooling — runtime business
  logic, API and data formats are unchanged. To roll back, revert the PR-5
  commit(s) (workflows, `Dockerfile`, `go.mod`/`go.sum`,
  `admin-web/package.json`/`package-lock.json`, `scripts/publish-dist.sh`,
  `scripts/test-publish-dist.sh`, `actions/publish-dist/action.yml` and docs)
  and rebuild; or keep the
  previous published image tag (`DIST_IMAGE_TAG`) / re-pin the previous
  base-image digests. `package-lock.json` rollback restores the old dev
  toolchain (the old dev advisories return). Reverting `server/go.mod`/`go.sum`
  restores `golang.org/x/crypto` v0.31.0, so the default `govulncheck ./...`
  summary again reports 20 vulnerabilities in required modules (unreachable
  from current code; `-show verbose` lists each one); the default symbol-level
  gate still exits 0 for current code, but the noisy findings come back —
  re-upgrade or document them explicitly. No runtime data migration is needed.
  After a revert, run the CI Docker build & smoke job and `go test -race ./...`
  / `npm test -- --run` to verify the rebuilt image and bundle.
  `git revert` does **not** remove the GitHub `dockerhub-release` Environment
  or its protection rules/secrets (including any Environment secrets); a
  repository admin must remove or reconcile those manually in
  Settings → Environments. If the Environment is misconfigured, publishes
  pause at the approval gate; fix/remove the protection rule — no image is
  published without approval once configured.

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

`publish-dist.sh` refuses plain `http://` for non-local hosts (only
`localhost`, `127.0.0.1` and `[::1]` are allowed) and warns on stderr when the
deprecated `--token` flag is used; pass the token via `DIST_TOKEN` (as above)
and use `https://` for remote hosts.

Or with curl directly:

```bash
curl -fsS -H "Authorization: Bearer $DIST_TOKEN" \
  -F "manifest=<manifest.json" -F "asset-0=@./test.dmg" \
  https://download.<main-domain>/api/v1/publish
```

Then verify the read path and rollback:

```bash
curl -fsS https://download.<main-domain>/manifests/mytoken/mac/stable/latest.json
curl -fsS -o /tmp/test.dmg https://download.<main-domain>/files/mytoken/mac/stable/0.0.1/test.dmg
sha256sum /tmp/test.dmg    # must equal the manifest sha256
curl -fsS https://download.<main-domain>/p/mytoken/ | grep -E 'MyToken|Apple Silicon|Intel'
curl -fsS -H "Authorization: Bearer $DIST_TOKEN" -H 'Content-Type: application/json' \
  -d '{"product":"mytoken","platform":"mac","channel":"stable","version":"0.0.1"}' \
  https://download.<main-domain>/api/v1/rollback
```

Check cache headers and method restrictions:

```bash
curl -fsSI https://download.<main-domain>/manifests/mytoken/mac/stable/latest.json | grep -i cache-control   # no-cache
curl -fsSI https://download.<main-domain>/files/mytoken/mac/stable/0.0.1/test.dmg | grep -i cache-control   # immutable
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
| `/srv/app-dist/files/` | Installer artifacts under channel-isolated `files/<product>/<platform>/<channel>/<version>/` (plus any legacy shared `files/<product>/<platform>/<version>/` files, which are never deleted by cleanup/sweep; large, auto-cleaned per retention policy) | periodic `rsync -a` to object storage / another disk |
| `/etc/app-dist/dist-publisher.env` | Token hashes + config (contains no plaintext tokens) | root-only backup, mode 600 |
| `/etc/systemd/system/dist-publisher.service` | Unit file | config backup |
| OpenResty conf dir (or `app-dist.conf`) | Proxy/static config | config backup |

> **Retention warning:** automatic cleanup is on by default (`keepVersions=5`,
> `keepDays=0`, `autoCleanup=true`) and runs at service startup and after every
> publish. Retention is evaluated per `(platform, channel)`: versions beyond the
> channel's newest N (or outside `keepDays`, and never any channel's
> `latest.json`) are removed from that channel's `manifests/` and
> channel-isolated `files/<product>/<platform>/<channel>/<version>/` copy.
> Legacy shared-layout `files/<product>/<platform>/<version>/` directories are
> never deleted or counted by cleanup/sweep and old legacy URLs remain served.
> If you need older installers for rollback/archive, raise
> `keepVersions`/`keepDays` or set `autoCleanup=false` via
> `PUT /api/v1/admin/products/{product}/retention` (stored in
> `/srv/app-dist/settings/`), and archive `/srv/app-dist/files/` on a schedule.
> `POST /api/v1/admin/products/{product}/sweep` can remove unreferenced
> channel-isolated installer directories (legacy directories are never swept);
> cleanup/sweep default to preview (`dryRun=true`) for an empty body, `{}`, or
> missing/null `dryRun`, so pass `{"dryRun":false}` explicitly to execute
> deletion (non-boolean `dryRun` returns `400`). Manual deletion supports both
> `DELETE .../releases/{platform}/{version}` (all channels, refused if any
> channel latest references it) and
> `DELETE .../releases/{platform}/{channel}/{version}` (one channel only,
> refused only if that channel's latest references it).
>
> **Analytics retention:** `/srv/app-dist/analytics/installs/` keeps install
> records for 365 days and `/srv/app-dist/analytics/daily/` keeps UTC+8 daily
> files for 400 days (pruned at startup and batched-flush snapshots, not on
> every upsert). Back them up with the small
> daily tar (including any `<file>.oversized.<timestamp>` files if present); restoring them
> is optional and never breaks publishing or downloads. Download/update-check
> counters only accumulate when `DIST_SERVE_STATIC=true`.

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

Supply-chain changes (workflows, `Dockerfile` base images, Go/dev dependency
locks, `scripts/publish-dist.sh`, `scripts/test-publish-dist.sh` and
`actions/publish-dist/action.yml`) roll back by reverting the PR-5 commit(s)
and rebuilding; no runtime data is touched. `git revert` does not clean up the
GitHub `dockerhub-release` Environment, protection rules or secrets —
reconcile them manually — and reverting `server/go.mod`/`go.sum` brings back
the `x/crypto` module-level `govulncheck` findings (default summary reports
20; `-show verbose` lists each; see section 4.2.5).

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
  root, never delete a version referenced by a channel's `latest.json` (all
  channels for the 4-segment delete, only the named channel for the 5-segment
  per-channel delete), never delete legacy shared-layout
  `files/<product>/<platform>/<version>/` directories, and run under the
  per-product lock; keep `/srv/app-dist` writable only by the service user.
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
  anonymization of IPv4); only successful public static reads (200/206/304)
  and successful exact telemetry 204 omit the client address while non-2xx
  static/telemetry and other paths keep the hashed client, and no path logs
  plaintext `remote`. PHC bounds are m 16384–262144 KiB, t 2–10,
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
  / `appdist_public_conn` zones, status map
  `$appdist_static_immutable_cache_control` for static Cache-Control, exact
  `/api/v1/telemetry` block, static `limit_req` and server `limit_conn`,
  tightened timeouts) and sync them per section 4.1.8 — defense in depth for
  supported edge paths (remove only as part of the paired rollback procedure).
  Go independently enforces telemetry 120/min/IP + 6000/min global (JSON 429
  `rate_limited` + `Retry-After`), static count 120/min/IP + 6000/min global
  (count-only skip, files still served 200/206/304/HEAD), UA-less fingerprints
  and version/key/file caps even when the online OpenResty config has not yet
  been synced — but Go-side static counting/rate limits only run when
  `DIST_SERVE_STATIC=true` (required for whole-host Go / option ②; inactive in
  option ① where template static limits/headers carry edge protection).
  Edge static `limit_req`/`limit_conn` over-limit responses are nginx 429/503
  HTML (no JSON/`Retry-After`; cache and security headers follow the matched
  location as detailed in item 9: `/files/` + icon errors `no-store`,
  `/manifests/` and `/p/` errors `no-cache`, API proxy edge errors no
  `Cache-Control`); see section 4.1.8 item 9 for NAT/CGNAT,
  parallel Range, CDN `real_ip` and HTTP/2 notes. Optionally add
  `limit_req_zone` + `limit_req` on the general `/api/` location to throttle
  publish attempts (do not throttle the exact login/telemetry locations away);
  restrict `/api/` by source IP if publishes only come from GitHub Actions (not
  required — tokens are required for every write). Never include untrusted
  networks in `DIST_TRUSTED_PROXIES`.

## 11. Troubleshooting

| Symptom | Check |
| --- | --- |
| `502` from `/api/` | `systemctl status dist-publisher`; `curl 127.0.0.1:8081/api/v1/health`; env file syntax |
| `413` from OpenResty before reaching Go | `client_max_body_size 1024m` in `/api/` location |
| `401` with correct token | Hash in env must be SHA-256 of the exact token (`printf '%s' "$TOKEN" \| sha256sum`); restart after editing env |
| `403` on GET of `/files/` | OpenResty `limit_except GET HEAD`; or wrong file path/product |
| Landing page 404 | No publish yet, or `public/p/<product>/index.html` missing; republish or rollback / save the product profile |
| `/admin` shows 「管理后台尚未启用」 (503) | Neither `DIST_ADMIN_PASSWORD_HASH` nor `DIST_ADMIN_TOKEN_SHA256` is set, or a configured verifier is invalid (malformed PHC / non-64-hex legacy hash) — see dist-publisher logs and restart / `up -d --force-recreate`; generate a PHC hash with the `genhash` helper or set the 64-hex SHA-256 |
| `/admin` shows 「管理后台尚未安装」 (503) | `DIST_ADMIN_STATIC_DIR` (default `/usr/local/share/dist-admin`) has no `index.html`; copy the built `admin-web/dist` there or set the env var. Since PR-4 the install hint is also shown when `DIST_ADMIN_STATIC_DIR` itself is a symlink, and symlinked `<DataDir>/{files,manifests,public/p}` roots return static 404: confirm these roots are real directories (a symlink at `DataDir` itself is unaffected); static depth defense (L-03) rejects symlink roots |
| Telemetry returns 429/413 | Go direct (`DIST_SERVE_STATIC` irrelevant): 429 `rate_limited` JSON + `Retry-After` for per-IP 120/min sliding, global 6000/min fixed window or capacity; 413 `payload_too_large` JSON above 4 KiB. Through OpenResty: 4–8 KiB bodies still reach Go and get the JSON 413; bodies >8 KiB get nginx HTML 413, and nginx telemetry `limit_req` burst 20 returns HTML 429 — both carry API-class security headers but no JSON error/`Retry-After`/`no-store`, and are not counted as Go rate-limit buckets. Check logs/response form and back off; invalid JSON/fields remain JSON 400 and unknown product 404 |
| Downloads/manifests return edge 429 or 503 | Optional OpenResty edge limits (absent only if not synced): static `limit_req` shared `appdist_static_read` 20r/s + burst 60/120 per client IP -> nginx HTML 429 (no `Retry-After`), or server `limit_conn appdist_public_conn 50` -> nginx HTML 503 (counts connections; HTTP/2 streams share one connection). Headers follow the matched location: `/files/` + icon errors get `Cache-Control: no-store` (API vs landing security headers), `/manifests/` and `/p/` keep `Cache-Control: no-cache` (API vs landing security headers), API proxy edge errors have API-class security headers and no `Cache-Control`. Go's static count layer never rejects reads. Common causes: NAT/CGNAT/office shared IP, parallel Range downloader (one slot per request), CDN/WAF without nginx `set_real_ip_from`/`real_ip_header` (all users share the CDN origin IP bucket/50 connections), or static alias/CGNAT tuning too tight. Tune rate/burst/conn or omit optional catch-all `limit_req`; see 4.1.8 item 9 and confirm mode (`DIST_SERVE_STATIC=true` required for whole-host Go) |
| Downloads/manifests return 200/206/304 but counters stop increasing | Expected under Go counter-side rate limits (120/min/IP + 6000/min global) or `DIST_ANALYTICS_COUNTS_ENABLED=false`; files/manifests are still served unless an edge limit above also triggers. Check throttled WARN `public analytics counting rate limited; skipping count`, and `DIST_SERVE_STATIC=true` (Go must see `/files/` and `/manifests/` to count; option ① with `false` leaves these counters empty by design) |
| Analytics files hit caps, are trimmed, or updates are missing | Expected hardening (H-01/H-02): installs map evicts oldest by `lastSeen` and Active is LRU while running (ascending lexicographic key fallback after restart/load/trim) at `DIST_ANALYTICS_MAX_INSTALLS`/`_MAX_ACTIVE`; update events are 10m-coalesced and capped 4/install/day and `DIST_ANALYTICS_MAX_UPDATES`/day (file-size trim drops oldest updates first, keeping newest); check/download keys capped at `DIST_ANALYTICS_MAX_CHECK_KEYS`/`_MAX_DOWNLOAD_KEYS`; file safety net `DIST_ANALYTICS_MAX_FILE_BYTES` (legacy over-cap files also trim on load/startup cleanup; startup cleanup also rewrites when re-encoded size exceeds the cap; any file larger than the byte cap on disk is moved aside as `<file>.oversized.<timestamp>` with a WARN and that path starts empty — inspect/archive/delete `.oversized.<timestamp>` files per 4.1.8 item 10; quarantined files are not removed by the 400-day cleanup); repeated heartbeats debounced by `DIST_ANALYTICS_DEBOUNCE` (debounced hits do not update `lastSeen` or dirty files until the window elapses, and require the day's Active entry to exist — if Active was evicted/trimmed, the same heartbeat is accepted again); a crash can lose one flush window. Check throttled WARN logs (bounded metadata only: `product`, `date`, `platform`, `limit`, `max_bytes`, `remaining`, `endpoint`, `limit_per_minute`, `kind`, `size`, `error`; never IP/UA/installId) and raise caps within accepted ranges if legitimate traffic needs it. `DIST_ANALYTICS_SYNC_WRITES=true` restores immediate synchronous writes for diagnosis/rollback |
| Admin login or wrong Bearer returns 401 | Login wrong password returns `invalid_token`; wrong admin Bearer credentials return `unauthorized` and count toward the shared per-IP/account limits. If `DIST_ADMIN_PASSWORD_HASH` is set it wins: verify the PHC was generated from the exact password, uses accepted bounds (m 16384–262144 KiB, t 2–10, p 1–8), and is single-quoted in env; otherwise verify the password hashes to `DIST_ADMIN_TOKEN_SHA256` (`printf '%s' "$PASS" \| sha256sum`). Changing the legacy hash ignores the old `admin/password.json` upgrade record; restart after env changes |
| Admin login/Bearer returns 429 `rate_limited` | Blocked by per-IP limit (10 failures/5 min), account exponential backoff after 10 consecutive failures (each lock 30 s→5 min, auto-recovers; sustained failures across expiry can maintain 5 min), global 30 failures/5 min ceiling, capacity busy (per-IP in-flight cap 2 / 4 Argon2id slots; distinct "concurrent" message, `result=busy`, no failure count), or OpenResty login `limit_req` (10r/m burst 5); check `Retry-After`, fix the credentials, and wait for slots/lock/window to clear. Blocked/busy warnings are throttled per event/result (10 s); slow login JSON bodies are bounded by a 5 s Go read deadline once JSON body reading begins (earlier returns such as wrong Content-Type 415 use the `DIST_SMALL_BODY_READ_TIMEOUT` entry default), plus proxy `proxy_request_buffering on;` |
| Admin cookie write returns 403 `csrf_origin_mismatch` | Cookie-session unsafe requests need `Origin` (or same-origin `Referer`) matching `DIST_BASE_URL` or request scheme+Host; curl scripts must add `-H "Origin: $BASE"` (the `admin-web` console does this automatically) |
| Admin cookie write returns 403 `csrf_token_invalid` | Send `X-CSRF-Token` from login/`GET /session` JSON (`csrfToken`); it is bound to the session, so re-login or refresh `/session` after 401; `admin-web` retries once automatically |
| Admin JSON write returns 415 `unsupported_media_type` | JSON endpoints with a body require `-H 'Content-Type: application/json'` (`; charset=utf-8` allowed); bodyless calls and multipart icon/publish uploads are exempt |
| `/admin` login succeeds but session does not stick over plain HTTP | Expected: `__Host-dist_admin_session` is always `Secure` (required by `__Host-`); use HTTPS through OpenResty, or terminate TLS locally / use Bearer for local scripts |
| After upgrade, old browser session is logged out | Expected: cookie renamed to `__Host-dist_admin_session`; old `dist_admin_session` and in-memory sessions are ignored — sign in once |
| Logs warn about admin password upgrade file / fallback to legacy SHA-256 | Check `/srv/app-dist/admin` is owned by the service user (0700) and writable; corrupt/oversized (>64 KiB) `password.json` is ignored and repaired on a later successful legacy login when writable; repeated corrupt/read-only warnings are throttled to once per 30 s. `DIST_ADMIN_PASSWORD_HASH` mode does not use the upgrade file |
| All clients share one login/telemetry rate-limit bucket or client IP looks like the proxy | Direct peer is in `DIST_TRUSTED_PROXIES` and `X-Real-IP`/`X-Forwarded-For` are set correctly; default trusts loopback only and setting `DIST_TRUSTED_PROXIES` replaces (not appends to) that default, so include `127.0.0.0/8,::1` explicitly if loopback is also used. For a bridge-networked OpenResty container include its network subnet/address plus loopback as needed (section 4.1.4); trust only the innermost proxy in multi-hop/CDN setups (it should overwrite `X-Real-IP`) and never trust untrusted networks. Separately, OpenResty's own `$binary_remote_addr` zones (`admin_login`, `appdist_telemetry`, `appdist_static_read`, `appdist_public_conn`) need nginx `set_real_ip_from`/`real_ip_header` for CDN/WAF source addresses and the CDN-rewritten client header; without it all CDN users share the origin IP's buckets and connection budget (section 4.1.8 item 9) |
| Admin logs show `client=<16 hex>` instead of an IP | Expected: login outcome and Bearer failure/blocked logs and every non-static/non-2xx request access log (APIs, `/admin`, health, fallbacks, static 404/405/416, telemetry 400/404/405/413/429 and `/api/v1/telemetry/` 404) use `sha256("applish-admin-client:"+ip)[:16]`, plus `result`/failure-or-in-flight counts; only successful static reads (200/206/304 on `/p/`, `/files/`, `/manifests/`) and successful exact `/api/v1/telemetry` 204 omit the client field entirely and plaintext IPs/passwords/tokens are never logged |
| Startup log warns `DIST_BASE_URL is not set` | Set `DIST_BASE_URL` in production; without it URLs/scheme/download source trust `X-Forwarded-Proto`/`Host` only from `DIST_TRUSTED_PROXIES` and direct untrusted requests fall back to `http://localhost` |
| 500 response body is always generic | Expected: `500` is fixed `internal_error` / `internal server error`; inspect server logs (`internal error` / `panic recovered` with stack) for the detail (paths, OS/IO or parse errors) |
| `/admin` dotfile/symlink/FIFO returns 404 | Expected static depth defense (Lstat regular-file checks, dot prefix and extension allowlist); route 500s are generic JSON errors |
| Old installer URL after renaming an asset | Expected: the old path is kept as a compatibility alias (hardlink/copy), so both old and new URLs return 200 |
| Admin icon upload rejected (413/400) | PNG/JPEG only, ≤ 512 KiB, width/height ≤ 4096 px; see `docs/protocol.md` section 5.3 |
| Permission denied writing `/srv/app-dist` | Ownership `appdist:appdist`; `ReadWritePaths=/srv/app-dist` in unit; `ProtectSystem=strict`. Docker: `sudo chown -R 10001:10001 /srv/app-dist` |
| Publish times out on large files | Align `DIST_UPLOAD_TIMEOUT` (server), `client_body_timeout` / `proxy_send_timeout` (OpenResty), and the action `timeout` input |
| Docker: container restarting / unhealthy | `docker compose -f deploy/docker-compose.yml logs dist-publisher`; check `/srv/app-dist` is owned by `10001:10001` and `deploy/dist-publisher.env` exists with valid hashes |
| Docker: `env file .../dist-publisher.env not found` | `install -m 600 deploy/dist-publisher.env.example deploy/dist-publisher.env` and edit it (it lives next to `docker-compose.yml`) |
| Docker: `/api/` 502 from OpenResty in a container | `127.0.0.1:8081` there is the OpenResty container; use a shared Docker network and proxy to `http://dist-publisher:8081` (section 4.1.4) or `network_mode: host` |
| Docker option ②: `/manifests/` 404 on 8081 | Set `DIST_SERVE_STATIC=true` in `deploy/dist-publisher.env` and `docker compose -f deploy/docker-compose.yml up -d --force-recreate` |
| Docker: token change has no effect | `up -d --force-recreate` (or `up -d`) after editing env; `restart` does not reload `env_file` |
| Docker Hub publish: `build` fails with `::error::Docker Hub credential ... is not configured` | Add `DOCKERHUB_USERNAME` and `DOCKERHUB_TOKEN` (Read & Write) as Environment secrets on `dockerhub-release` (preferred) or as repository secrets (section 4.2.1) |
| Docker Hub publish: run waits for approval | Approve each pending job in the Actions run (approvals are per job: approve both `build` jobs, then `merge`; 3 approvals in 2 waves — section 4.2.1). A repository admin must create `dockerhub-release` with required reviewers (consider Prevent self-review). |
| Docker Hub publish: `Manual Docker publishes are allowed only from main` | Run `workflow_dispatch` on `main`, or push a `v*` tag (section 4.2.2) |
| Docker Hub publish: `Tag '<tag>' points to commit …, which is not an ancestor of main` | The `v*` tag commit is not on `origin/main` (old commit/old-base branch); move the tag onto a merged commit or retry if `main` advanced during the push (section 4.2.1/4.2.2) |
| Docker Hub publish: `Invalid version` in `prepare` | Version must be `X.Y.Z` or `X.Y.Z-prerelease`; for tag pushes the tag must start with `v` (e.g. `v0.1.0`) |
| Docker Hub publish: arm64 build queued/failed on `ubuntu-24.04-arm` | `ubuntu-24.04-arm` requires a public repository; for a private repo switch the arm64 matrix entry to `ubuntu-latest` and add `docker/setup-qemu-action` |
| Docker Hub pull: `pull access denied` / `manifest unknown` | Check `DIST_IMAGE_REPO=<DOCKERHUB_USERNAME>/applish` and `DIST_IMAGE_TAG` matches a published tag (`latest` only exists after a stable publish); for a private Docker Hub repo run `docker login docker.io` first |
| Docker Hub pull: `up` tries to build instead of using the pulled image | Use `up -d --no-build` (the compose file keeps the `build:` block for local builds) and pass the same `DIST_IMAGE_REPO`/`DIST_IMAGE_TAG` to both `pull` and `up` |
