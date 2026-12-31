# applish

applish is a general-purpose app update distribution platform: a small Go
publish service (static JSON pointers + installer files), a web management
console (`/admin`, built from `admin-web/`), a public download landing page
(editorial 「方向 B」 design), OpenResty configuration templates, a systemd unit,
a Docker Compose deployment, a reusable composite GitHub Action and a publish
script.

The read path (update checks, downloads, landing pages, uploaded icons) is
served by OpenResty as static files; the Go service handles authenticated
writes, the management API/console (`/admin`) and health checks on
`127.0.0.1:8081`.

## Repository layout

```
server/                     Go publish service (standard library + skip2/go-qrcode)
  cmd/dist-publisher/       main binary
  internal/config/          env configuration, token SHA-256 map, limits
  internal/manifest/        schemaVersion 1 schema, validation, URL paths, semver
  internal/auth/            constant-time bearer token auth, product binding
  internal/admin/           admin token hash verification, in-memory sessions, login rate limiting
  internal/profile/         product profile storage/validation (<data>/profiles/<product>.json)
  internal/atomicfile/      temp + fsync + rename atomic file writes
  internal/publish/         publish/rollback service, admin API (products/tokens/profile/icon/releases/publish/rollback/retention/storage/cleanup/sweep/analytics), product registry, retention cleanup, history index, static serving, telemetry, HTTP API
  internal/landing/         static landing page renderer (direction B) + embedded QR PNG
admin-web/                  management console SPA (React + TypeScript + Vite, base /admin/)
Dockerfile                  multi-stage image (Go 1.27.5 static binary + Node 24 admin-web build → Alpine 3.25, UID 10001)
.dockerignore               build context whitelist (server/ + admin-web build inputs)
deploy/
  dist-publisher.env.example   config template (hashes only, placeholders)
  dist-publisher.service       systemd unit (user appdist, sandboxed)
  docker-compose.yml           hardened Docker Compose service (loopback port, /srv/app-dist)
  openresty/app-dist.conf      OpenResty server block template
  README.md                    deployment / backup / rollback runbook (systemd + Docker)
actions/publish-dist/action.yml  composite GitHub Action
scripts/publish-dist.sh          curl-based publish script (used by the action)
docs/protocol.md             manifest schema, API, error codes, security model
docs/runbook.md              quick operations reference
.github/workflows/ci.yml     go vet + go test -race + govulncheck + script syntax + Docker smoke
.github/workflows/admin-ci.yml  admin-web audit + tests + build (Node 24)
.github/workflows/docker-publish.yml  multi-arch Docker Hub publish (v* tags / manual from main)
```

## Local quick start

```bash
cd server
go test ./...
go vet ./...
```

Run the service locally with a temporary data directory and a test token
(`DIST_SERVE_STATIC=true` also serves `/manifests/`, `/files/` and `/p/` so
the whole flow can be exercised with curl; whole-host Go reverse-proxy
production must also set it true, while option ① with the OpenResty static
alias keeps it false — see [`deploy/README.md`](deploy/README.md) section
4.1.4):

```bash
cd server
export DIST_DATA_DIR="$(mktemp -d)"
export DIST_BASE_URL="http://127.0.0.1:8081"
export DIST_TOKENS="mytoken=$(printf '%s' 'dev-token-mytoken' | sha256sum | awk '{print $1}')"
export DIST_PRODUCT_NAMES="mytoken=MyToken"
export DIST_SERVE_STATIC=true
# Optional management console + API (/admin, /api/v1/admin/*):
# Recommended Argon2id verifier (helper reads one line from stdin, needs >=12 chars):
#   printf 'Admin password (>=12 chars): '; read -rs ADMIN_PASSWORD; echo
#   printf '%s\n' "$ADMIN_PASSWORD" | go run ./internal/admin/genhash
# export DIST_ADMIN_PASSWORD_HASH='$argon2id$v=19$m=65536,t=3,p=4$...$...'
# Legacy SHA-256 remains supported (transparent Argon2id upgrade on first login):
export DIST_ADMIN_TOKEN_SHA256="$(printf '%s' 'dev-admin-password' | sha256sum | awk '{print $1}')"
export DIST_ADMIN_STATIC_DIR="$PWD/../admin-web/dist"   # built admin SPA
# Optional trusted proxy CIDRs/IPs for client IP resolution (default: loopback;
# setting replaces the default, so include 127.0.0.0/8,::1 explicitly):
# export DIST_TRUSTED_PROXIES="127.0.0.0/8,::1"
# Default request-body read deadline at the HTTP entry for all body-bearing
# requests (default 15s, range 1s-5m; early returns included; a declared body
# that is not sent/stopped waits for this deadline then closes, while a fully
# sent body responds immediately and keeps keep-alive reusable; login's 5s
# deadline applies only once the JSON body read begins, including up to its
# oversized 413 check; multipart upload error paths abort immediately with
# Connection: close even if the body was fully sent; uploads override with
# DIST_UPLOAD_TIMEOUT):
# export DIST_SMALL_BODY_READ_TIMEOUT="15s"
go run ./cmd/dist-publisher
```

Then publish with the script (in another terminal):

```bash
export DIST_BASE_URL="http://127.0.0.1:8081"
export DIST_TOKEN="dev-token-mytoken"
scripts/publish-dist.sh --product mytoken --platform mac --version 6.5.8 \
  --arch arm64 --file ./MyToken-6.5.8-arm64.dmg --notes "First test release"
curl -s http://127.0.0.1:8081/manifests/mytoken/mac/stable/latest.json
curl -s http://127.0.0.1:8081/manifests/mytoken/mac/stable/history.json
curl -s http://127.0.0.1:8081/p/mytoken/
```

On macOS use `shasum -a 256` instead of `sha256sum`.

The management API uses a separate admin password. Configure it with an
Argon2id PHC verifier in `DIST_ADMIN_PASSWORD_HASH` (recommended; generate it
with the `genhash` helper shown above, single-quote the value) or with the
legacy `DIST_ADMIN_TOKEN_SHA256` SHA-256 hash (still supported, transparently
upgraded to Argon2id at `<DataDir>/admin/password.json` on the first
successful login). Accepted PHC bounds are m 16384–262144 KiB, t 2–10, p 1–8
(defaults 65536/3/4); weak/oversized hashes are rejected. When neither env
var is set admin endpoints return `503 admin_not_configured`, except that the
public `login`/`logout` method checks run first: unconfigured non-POST
`login`/`logout` returns `405` + `Allow: POST`, while POST `login`/`logout`
returns `503`. `/admin` shows an installation hint page.

The session cookie is `__Host-dist_admin_session` (`Secure`, `HttpOnly`,
`SameSite=Strict`, `Path=/`, 12 h TTL). Browser login needs HTTPS because the
`__Host-` cookie is Secure-only; for plain-HTTP local scripts authenticate with
`Authorization: Bearer <admin password>` (exempt from Origin/CSRF, JSON
`Content-Type` still required, and shares the same per-IP/account/global login
limits/atomic reservations with password login; blocked attempts return
`429 rate_limited` + `Retry-After`) or terminate TLS locally for cookie flows.
Cookie-session writes require same-origin `Origin` (or same-origin `Referer`
fallback) and `X-CSRF-Token` from the login/`GET /session` JSON; JSON bodies
require `Content-Type: application/json` (`415` otherwise). All non-static
request and login logs use a hashed client id rather than plaintext IP, while
successful public static reads (`200`/`206`/`304` on `/p/`, `/files/`,
`/manifests/`) and successful exact `/api/v1/telemetry` (`204`) omit the client
address entirely; non-2xx static/telemetry responses (including
`/api/v1/telemetry/` unknown 404) and every other path keep the hashed client
(no path logs a plaintext `remote`). See
[`docs/runbook.md`](docs/runbook.md#management-console-admin-and-admin-api)
for the CSRF-aware HTTPS cookie curl examples.

Plain-HTTP local smoke with Bearer:

```bash
ADMIN='Authorization: Bearer dev-admin-password'
curl -fsS -H "$ADMIN" http://127.0.0.1:8081/api/v1/admin/products/mytoken/releases
# Add a new product (token is shown once; save it immediately):
curl -fsS -H "$ADMIN" -H 'Content-Type: application/json' \
  -d '{"product":"newapp","name":"New App"}' http://127.0.0.1:8081/api/v1/admin/products
# Rotate a registry product token (old token stops working immediately):
curl -fsS -H "$ADMIN" -X POST http://127.0.0.1:8081/api/v1/admin/products/newapp/token/rotate
```

See [`docs/protocol.md`](docs/protocol.md#5-management-api-apiv1admin) for the
full admin API (product creation/token rotation, profile/icon editing, release
patch/rename, manual publish, rollback, retention policy, storage usage,
cleanup, version deletion, sweep) and [`docs/runbook.md`](docs/runbook.md) for
curl examples.

## Products, publish tokens and storage cleanup

- **新增产品**：在管理后台「新增产品」（或 `POST /api/v1/admin/products`）生成发布令牌；也可继续用 `.env` 的 `DIST_TOKENS` 手动方式配置（改环境变量并重启）。
- **Product sources**: effective products are the union of `DIST_TOKENS`
  env-configured products (`source: "env"`, e.g. `mytoken`) and products added
  from the management console / `POST /api/v1/admin/products` (`source:
  "registry"`, stored at `<DataDir>/products/<product>.json`, mode `0600`).
  Adding a product generates a random publish token (64 lowercase hex) that is
  returned **once**; only its SHA-256 hash is stored. Registry products work
  with the public publish/rollback API, landing page and all admin endpoints
  immediately, without restarting the service.
- **Token rotation**: `POST /api/v1/admin/products/{product}/token/rotate`
  issues a new token (returned once) for registry products and invalidates the
  old token immediately. Env products are managed by `DIST_TOKENS` and return
  `409 env_managed_product` — edit the env file and restart instead.
- **Channel-isolated files**: new publishes write installers to
  `files/<product>/<platform>/<channel>/<version>/<filename>` and emit
  matching asset URLs, so the same version number can coexist on different
  channels with different content. Legacy shared-layout files and manifests
  (`files/<product>/<platform>/<version>/<filename>`) are never moved,
  rewritten or deleted automatically and old URLs keep returning `200`;
  republishing or renaming a legacy release updates the manifest to the
  channel path while leaving the legacy file intact (see
  [`docs/protocol.md`](docs/protocol.md) §2, §5.4, §5.11).
- **Retention policy** (`GET/PUT /api/v1/admin/products/{product}/retention`,
  stored at `<DataDir>/settings/<product>.json`): defaults are `keepVersions=5`,
  `keepDays=0` (0 disables the time rule), `autoCleanup=true`, ranges
  `keepVersions` 1–100 and `keepDays` 0–3650. Retention is evaluated per
  `(platform, channel)`: a version is kept in that channel when it is that
  channel's `latest.json`, or among the channel's newest `keepVersions`, or
  (when `keepDays > 0`) published within the last `keepDays` days; only the
  channel copies selected for cleanup are deleted. Automatic cleanup runs at
  startup, after each publish, and via `POST .../cleanup`; cleanup/sweep
  default to preview (`dryRun=true`) when the body is empty, `{}`, or `dryRun`
  is missing/null, so pass `{"dryRun":false}` explicitly to execute deletion
  (non-boolean `dryRun` → `400 invalid_request`); nothing referenced by a
  channel's `latest.json` is ever deleted, and legacy shared directories are
  never deleted or counted.
- **Storage & manual cleanup**: `GET .../storage` reports installer usage across
  both layouts (each channel-isolated copy counted separately, legacy shared
  files included; `disk` from `statfs`),
  `DELETE .../releases/{platform}/{version}` deletes a non-latest version
  across all channels, `DELETE .../releases/{platform}/{channel}/{version}`
  deletes only one channel's version (protected only by that channel's
  `latest.json`), both rebuild landing/history without touching legacy shared
  directories, and `POST .../sweep` removes only unreferenced channel-isolated
  `files/<product>/<platform>/<channel>/<version>/` directories (legacy
  `files/<product>/<platform>/<version>/` directories are never swept).
- **Backup tip**: installer files and version manifests older than the
  retention policy are cleaned automatically (on startup and after publishes).
  To keep more history, raise `keepVersions`/`keepDays` or disable
  `autoCleanup`; include `profiles/`, `products/`, `settings/`, `public/`,
  `analytics/` and `manifests/` in backups (plus `files/` if you archive
  installers).

## Usage analytics (anonymous telemetry + server-side counters)

- **Public heartbeat endpoint** `POST /api/v1/telemetry` (JSON, body ≤ 4 KiB,
  `Cache-Control: no-store`, `204` success, per-IP in-memory limit 120/min +
  6000/min global → `429` + `Retry-After`). It accepts strictly validated
  anonymous device snapshots (`schemaVersion`, effective `product`, `platform`,
  `installId`, `appVersion`, `versionCode`, `arch`, optional
  `osVersion`/`locale`) and stores only `hex(sha256(installId))[:32]`. Clients
  (MyToken) send it only after the user opts in; active/version/retention
  metrics are therefore an opt-in device sample. Repeated identical heartbeats
  are debounced (default 30s; debounced hits are ignored completely without
  updating `lastSeen` or dirtying files; `lastSeen` refreshes once the window
  elapses, but if the day's Active entry was evicted/trimmed at cap the same
  heartbeat is accepted again); update events coalesce and are capped;
  install/active maps and files have hard caps. Through OpenResty, edge
  429/413 responses are HTML without JSON error/`Retry-After`; telemetry
  edge errors use API-class security headers and no `Cache-Control`, while
  static edge cache/security headers follow the matched location (`/files/` +
  icon errors `no-store`, `/manifests/` + `/p/` `no-cache`). Go's own 429 JSON
  + `Retry-After` and 413 JSON apply when requests reach Go.
- **Server-side download and update-check counters** run only when Go serves
  the static paths (`DIST_SERVE_STATIC=true`, required for whole-host Go
  reverse-proxy production): successful GETs of `/files/...` (both legacy 4-segment
  `/files/<product>/<platform>/<version>/<filename>` and channel-isolated
  5-segment `/files/<product>/<platform>/<channel>/<version>/<filename>` count
  under the same `platform/version/filename/source` key) count downloads
  (`web` vs `app` by same-origin `Referer`, `HEAD`/`Range`/304/416 and
  Range/206 excluded — only actual 200 responses count; a defensive 206
  status branch remains but Range never attaches the counter hook) and
  successful GETs of `.../latest.json` count update checks (`User-Agent`
  `MyToken/<semver>` or `<product>/<semver>`, published version or the
  first-come-first-served 64-per-platform observed whitelist of valid semver,
  otherwise `unknown`; counter rate limits and dedupe run before UA parsing).
  Both are deduplicated in memory for 10 minutes by
  hashed fingerprints that exclude User-Agent (`IP+path+source` / `IP+path`),
  rate-limited per IP/global (Go's 120/min/IP + 6000/min global limit skips
  only the count; downloads/manifests are still served 200/206/304/HEAD, and
  only 200 responses are counted), key-
  capped and batched. Option ① (`DIST_SERVE_STATIC=false`, OpenResty static
  alias) is a separate supported mode: OpenResty serves these static paths
  directly and Go cannot see them, so download/check counts stay empty in that
  mode (heartbeat-driven metrics still work) and the template's static
  `limit_req`/`limit_conn`/security headers are the edge protection — over edge
  limits nginx returns 429/503 HTML (not JSON), see `deploy/README.md` 4.1.8
  item 9 for NAT/CGNAT/parallel Range/CDN `real_ip` tuning and location-specific
  error headers. Whole-host Go nginx configurations must remove or omit the
  template's option-① static alias and icon blocks (longer prefixes/regex win
  over `location /`). `DIST_ANALYTICS_COUNTS_ENABLED=false` turns the counters
  off.
- **Storage**: `<DataDir>/analytics/installs/<product>.json` (hashed install
  records, `lastSeen` older than **365 days** pruned at startup and on flush)
  and `<DataDir>/analytics/daily/<product>/<YYYY-MM-DD>.json` (UTC+8 daily
  aggregates, **400-day** retention, expired files removed at startup). Writes
  are applied in memory under a dedicated analytics lock (never the business
  product lock) and flushed in batches as atomic files (`0600`, dirs `0700`) —
  default every 10s or 256 dirty ops, flushed on graceful shutdown and before
  analytics queries, so a crash loses at most one flush window. Legacy
  over-cap files trim on load/startup cleanup (startup cleanup also rewrites
  when re-encoded size exceeds the byte cap) and oversized on-disk files move
  to a unique `<file>.oversized.<YYYYMMDDTHHMMSSZ>` quarantine name (excluded
  from 400-day cleanup; reserved atomically with `O_CREATE|O_EXCL`, raced
  valid replacement restored with no-replace `os.Link`+remove (requires
  same-directory hard links; FAT/exFAT/SMB/FUSE failure logs the error and
  keeps the valid file at `.oversized` for manual recovery while the live path
  stays absent/empty until flush), rename failure leaves the file unparsed in
  place until a bounded flush overwrites it);
  `DIST_ANALYTICS_*` overrides are bounds-validated. Analytics queries load
  only the daily files needed for the query window, fixed last 30 days, and
  stable-release adoption ranges through today; older/future files are skipped
  without read/parse/query-time quarantine, while response fields/values are
  unchanged.
  Active map eviction is LRU while running (ascending lexicographic key fallback
  after restart/load/trim). Analytics write failures only log and never affect
  downloads, update checks, publish or cleanup. `DIST_ANALYTICS_SYNC_WRITES=true`
  restores synchronous per-event writes for rollback/debug; see
  `deploy/dist-publisher.env.example` and `docs/protocol.md` §5.13/§6.1/§11.
- **Management API**: `GET /api/v1/admin/products/{product}/analytics?days=30`
  (`days` 1–365, admin auth, `Cache-Control: no-store`) returns totals, daily
  series, platform/arch/OS/locale segments, version distribution, adoption
  curves, stale versions, update events/frequency/latency percentiles, update
  funnel, retention cohorts, download/check rankings and telemetry summary.
  Admin routes authenticate before method/route checks (unauthenticated any
  method → `401 unauthorized`; authenticated wrong method → `405` + `Allow`;
  cookie unsafe methods still validate Origin/CSRF before `405`), with public
  login and public/idempotent logout as the two documented exceptions (logout
  POST no-session/Bearer → 204 without `Set-Cookie`; non-POST logout → `405` +
  `Allow: POST` before auth/CSRF). Release `minSupportedVersion` is strictly
  less than `version` on both public publish and `PATCH` (`400
  invalid_min_supported_version` otherwise; shared helper, `X.Y.Z` or
  `X.Y.Z-prerelease`, no `+build` metadata or leading `v`). Telemetry keeps
  `400 invalid_product` (malformed) vs `404 product_not_found` (valid but
  unconfigured) and exact `/api/v1/telemetry` routing.
  See [`docs/protocol.md` §5.13](docs/protocol.md#513-usage-analytics) and
  [§6.1](docs/protocol.md#61-anonymous-usage-telemetry-public) for fields and
  definitions.
- **Privacy & backups**: no plaintext IP, `User-Agent` or `installId` is
  written to disk; logs for successful static reads (200/206/304) and
  successful exact telemetry (204) omit the remote address, while non-2xx
  static/telemetry and other paths keep only the redacted client hash; management responses are aggregate-only. Back up
  `<DataDir>/analytics/` alongside `profiles/`, `products/`, `settings/` and
  `manifests/` (it is small and self-pruning; restore is optional and does not
  break other features).

## Release history index (`history.json`)

Every channel directory exposes a public read-only static history index at
`/manifests/<product>/<platform>/<channel>/history.json` (`application/json`,
`Cache-Control: no-cache`), rebuilt after every publish, rollback, release
PATCH, profile update and icon change. Upgrading to **0.2.1** automatically
generates `history.json` for existing data on startup — including versions
already synchronized before the upgrade — without re-publishing; a failure in
one directory is logged and does not block startup. The index lists only
versions synced to applish (semver descending, at most 100
entries, no assets); older GitHub-only versions remain on GitHub. Verify after
upgrading:

```bash
curl -fsS -o /dev/null -w '%{http_code}\n' \
  https://<domain>/manifests/mytoken/mac/stable/history.json   # 200
```

Schema and generation details: [`docs/protocol.md` §3.1](docs/protocol.md#31-release-history-index-historyjson).

## Docker Compose (alternative deployment)

A multi-stage root `Dockerfile` builds the static binary with
`golang:1.27.5-alpine3.25`, builds the management SPA with
`node:24.24-alpine3.25` (`admin-web/dist`, base `/admin/`) and copies it to
`/usr/local/share/dist-admin`; the final `alpine:3.25.1` image runs as non-root
UID/GID `10001` (`appdist`) and sets
`DIST_ADMIN_STATIC_DIR=/usr/local/share/dist-admin` by default. All three base
images are pinned by multi-arch manifest digests (listed in
[`deploy/README.md` §4.2.5](deploy/README.md#425-supply-chain-hardening-base-images-and-rollback-pr-5)).
`deploy/docker-compose.yml` runs it with a read-only root filesystem, dropped
capabilities, `no-new-privileges`, a loopback-only host port and the
`/srv/app-dist` data volume:

```bash
sudo install -d -m 755 -o 10001 -g 10001 /srv/app-dist
install -m 600 deploy/dist-publisher.env.example deploy/dist-publisher.env
# edit deploy/dist-publisher.env: DIST_BASE_URL, DIST_TOKENS, DIST_PRODUCT_NAMES
# optional admin console: DIST_ADMIN_PASSWORD_HASH='$argon2id$...' (recommended;
#   see genhash helper below) or legacy DIST_ADMIN_TOKEN_SHA256=<sha256>
docker compose -f deploy/docker-compose.yml up -d --build
curl -fsS http://127.0.0.1:8081/api/v1/health
```

Management console / admin API:

- Set `DIST_ADMIN_PASSWORD_HASH` in `deploy/dist-publisher.env` to a single-quoted
  Argon2id PHC verifier generated with the helper (recommended):
  `cd server && printf 'Admin password (>=12 chars): '; read -rs ADMIN_PASSWORD;
  echo; printf '%s\n' "$ADMIN_PASSWORD" | go run ./internal/admin/genhash; unset
  ADMIN_PASSWORD`. The legacy `DIST_ADMIN_TOKEN_SHA256` (64 lowercase hex =
  SHA-256 of the admin password, generated with
  `printf '%s' 'your-admin-password' | sha256sum | awk '{print $1}'`,
  `shasum -a 256` on macOS) is still supported and transparently upgraded to
  Argon2id at `<DataDir>/admin/password.json` (dir `0700`, file `0600`,
  fingerprinted to the legacy hash; changing the env hash invalidates it;
  corrupt/unwritable files fall back to SHA-256 with warnings). If both are
  set, the PHC hash wins. Put **only the verifier** in the env file; never
  commit, log or store the plaintext password. Leave both unset to keep the
  admin API disabled (`503 admin_not_configured`).
- `DIST_TRUSTED_PROXIES` (optional, default `127.0.0.0/8,::1`; setting it
  **replaces**, not appends to, the default loopback list) lists proxy
  CIDRs/IPs whose `X-Real-IP`/`X-Forwarded-For` headers are trusted for client
  IP extraction in login/Bearer and telemetry rate limits, fingerprints and
  admin logs. If OpenResty runs in a bridge-networked Docker container, include
  its network subnet plus `127.0.0.0/8,::1` explicitly; untrusted peers cannot
  spoof these headers. Multi-hop/CDN: trust only the innermost proxy and have
  it overwrite `X-Real-IP` with the real client address.
- `DIST_ADMIN_STATIC_DIR` defaults to `/usr/local/share/dist-admin`, where the
  image already contains the built `admin-web` SPA; override it only if you
  mount the files elsewhere.
- Running version: the desktop sidebar footer and the mobile settings sheet
  show the running container's build version, read at runtime from the
  authenticated `GET /api/v1/admin/session` `version` field (the server's
  `main.version`, stamped from the Dockerfile `VERSION` build-arg — the same
  value as `org.opencontainers.image.version`; default `dev`, hidden when
  omitted). Numeric semver-like versions are displayed with a `v` prefix (raw `0.2.4` is
  shown as `v0.2.4`) while the OCI label keeps the raw value without `v`;
  `dev` is shown verbatim. It is not hardcoded or baked into the SPA as a
  build constant, and `/api/v1/health` still returns only `{"status":"ok"}`.
- Compose loads the entire `env_file`, so `DIST_ADMIN_PASSWORD_HASH`,
  `DIST_ADMIN_TOKEN_SHA256`, `DIST_TRUSTED_PROXIES` and
  `DIST_ADMIN_STATIC_DIR` pass through without editing
  `deploy/docker-compose.yml`.
- Admin cookie sessions are named `__Host-dist_admin_session` (Secure always,
  `HttpOnly`, `SameSite=Strict`, `Path=/`, no `Domain`, 12 h TTL, in-memory);
  the old `dist_admin_session` cookie is ignored, so admins sign in once after
  upgrading. Cookie writes require same-origin `Origin`/`Referer` and
  `X-CSRF-Token`; `admin-web` handles this automatically. Browser login
  requires HTTPS because of the `Secure` `__Host-` cookie. Login and Bearer
  verification share atomic per-IP/account/global limits (failed Bearer
  credentials count and are logged redacted; Argon2 concurrency capped at 4);
  logout only clears the cookie for a valid cookie session, not for idempotent
  Bearer/no-session calls.
- Product profiles (`/srv/app-dist/profiles/`), the product registry and
  retention settings (`/srv/app-dist/products/` `0600`, `/srv/app-dist/settings/`),
  the optional Argon2id upgrade record (`/srv/app-dist/admin/password.json`,
  `0600`, no plaintext) and uploaded icons
  (`/srv/app-dist/public/p/<product>/assets/`) live in the data directory and
  must be included in backups. Older installers/manifests outside the
  retention policy are auto-cleaned (startup and after publish); raise
  `keepVersions`/`keepDays` or disable `autoCleanup` to retain more.

Upgrade from a published Docker Hub image: update `deploy/dist-publisher.env`
first, then pull and recreate the container so the new env file is loaded, and
sign in again at `https://<domain>/admin` (the `__Host-dist_admin_session`
cookie rename requires a one-time re-login):

```bash
DIST_IMAGE_REPO="<DOCKERHUB_USERNAME>/applish" DIST_IMAGE_TAG="<version>" \
  docker compose -f deploy/docker-compose.yml pull && \
DIST_IMAGE_REPO="<DOCKERHUB_USERNAME>/applish" DIST_IMAGE_TAG="<version>" \
  docker compose -f deploy/docker-compose.yml up -d --force-recreate
# verify: https://<domain>/admin (management console login) and /api/v1/health
```

See [`deploy/README.md`](deploy/README.md#41-docker-compose-deployment-alternative-to-sections-34)
for the full Docker runbook, including the two OpenResty integration modes
(option ① static `alias` + `/api/` proxy with `DIST_SERVE_STATIC=false`, or
option ② whole-host Go reverse proxy which **must** set
`DIST_SERVE_STATIC=true` and remove/omit the option-① static alias/icon blocks;
the online production form uses option ②), updates,
backup and rollback. The systemd binary deployment remains supported.

## Docker Hub image publishing

[`.github/workflows/docker-publish.yml`](.github/workflows/docker-publish.yml)
builds the root `Dockerfile` for `linux/amd64` and `linux/arm64` and publishes
`<DOCKERHUB_USERNAME>/applish` to Docker Hub:

- **Environment protection** (one-time, repository admin): create
  **Settings → Environments → `dockerhub-release`** and enable **Required
  reviewers** (at least one) plus a **Deployment branches and tags** policy
  limited to `main` and `v*` tags. The `build` and `merge` jobs run in this
  environment and require approval before they can read Docker Hub credentials
  or push. Approvals are evaluated per job (any one reviewer from the required
  list can approve each): two matrix `build` jobs (amd64, arm64) plus `merge`
  ⇒ **3 approvals in 2 waves** (both builds, then merge); with **Prevent
  self-review** enabled the triggerer cannot approve. The
  workflow `prepare` job now checks out full history (`fetch-depth: 0`) and
  rejects a `v*` tag whose commit is not an ancestor of `origin/main`
  (`git merge-base --is-ancestor` before build/publish); manual dispatch remains
  restricted to `main`. **Residual limit:** a `v*` tag pointing to an old
  commit/old-base branch without this workflow change runs the old workflow
  without the ancestry guard, so administrators must also configure **GitHub
  Rulesets/tag protection** restricting `v*` tag creation to release
  maintainers plus Environment required reviewers/Prevent self-review, and
  verify the first real `v*` tag push (including an annotated tag); do not
  re-tag old versions (e.g. `v999.0.0` on an old `main` commit can move
  `latest` backwards). Until an admin configures the rules, GitHub auto-creates
  an unprotected environment on first use and no approval is required (see
  [`deploy/README.md` §4.2.1](deploy/README.md#421-one-time-github-environment-and-secrets-configuration-owner)).
- **Secrets** (Settings → Secrets and variables → Actions; prefer **Environment
  secrets** on `dockerhub-release`): `DOCKERHUB_USERNAME` (Docker Hub username)
  and `DOCKERHUB_TOKEN` (Docker Hub Access Token with **Read & Write**
  permission). Repository secrets with the same names also work. Nothing is
  hardcoded in the repository; missing secrets fail the `build` job with a
  clear `::error::` before Docker Hub login/push (the check runs after the
  environment approval gate, so populate both secrets before the first
  publish).
- **Triggers**: push a `v*` tag (`git tag v0.1.0 && git push origin v0.1.0`,
  version = tag minus leading `v`), or GitHub → **Actions** → **Docker
  publish** → **Run workflow** from `main` with a `version` input (`X.Y.Z` or
  `X.Y.Z-prerelease`). Manual dispatch from any other ref is refused.
- **Tags**: `<version>` always; `latest` only for stable versions. Prerelease
  versions containing `-` (e.g. `1.2.3-rc.1`) never update `latest`.
- **Gate**: all workflow Actions are pinned to full commit SHAs; the `test` job
  runs `go vet ./...` and `go test -race -count=1 ./...` before `build`/`merge`;
  each architecture is pushed by digest and merged into a multi-arch manifest
  with `docker buildx imagetools create`.
- **Supply-chain checks**: `ci.yml` also runs `govulncheck ./...`
  (`golang.org/x/vuln/cmd/govulncheck@v1.11.0`); `admin-ci.yml` runs on Node
  24 with `npm audit --omit=dev` and `npm audit --audit-level=high` plus tests,
  build and `check:dist`. Base images, digests, action SHAs, dependency
  versions and the refresh/rollback procedure are in
  [`deploy/README.md` §4.2.5](deploy/README.md#425-supply-chain-hardening-base-images-and-rollback-pr-5).

Pull a published image and deploy it (local `--build` remains supported):

```bash
DIST_IMAGE_REPO="<DOCKERHUB_USERNAME>/applish" DIST_IMAGE_TAG="<version>" \
  docker compose -f deploy/docker-compose.yml pull
DIST_IMAGE_REPO="<DOCKERHUB_USERNAME>/applish" DIST_IMAGE_TAG="<version>" \
  docker compose -f deploy/docker-compose.yml up -d --no-build --force-recreate
```

`deploy/docker-compose.yml` resolves the image as
`${DIST_IMAGE_REPO:-applish/dist-publisher}:${DIST_IMAGE_TAG:-latest}`;
the default repository is a local-build placeholder. See
[`deploy/README.md`](deploy/README.md#42-docker-hub-image-publishing-and-pull-based-deployment)
for the full publish/pull runbook.

## Using the composite action (from a release workflow)

```yaml
- uses: dick86114/applish/actions/publish-dist@<ref>
  with:
    base-url: https://download.example.com
    token: ${{ secrets.DIST_PUBLISH_TOKEN }}
    product: mytoken
    platform: mac
    channel: stable
    version: 6.5.8
    arch: arm64
    file: build/dist/MyToken-6.5.8-arm64.dmg
    notes-file: release-notes.md
    release-page-url: https://github.com/dick86114/MyToken/releases/tag/v6.5.8
```

Inputs: `base-url`, `token`, `product`, `platform`, `channel`, `version`,
`version-code`, `arch`, `file`, `notes-file`, `mandatory`, `release-page-url`,
`timeout`, plus optional `historical` and `allow-replace`. Outputs:
`manifest-url`, `landing-url`, `http-status`. The token is passed via
environment/curl config only and is never logged. On the CLI prefer the
`DIST_TOKEN` environment variable: `--token` is deprecated and prints a warning
(it exposes the token in argv/shell history). `scripts/publish-dist.sh` refuses
plain `http://` for non-local hosts (only `localhost`, `127.0.0.1` and `[::1]`
with omitted/valid port 1–65535 are allowed; empty host ports are rejected);
remote base URLs must use `https://`. Missing value or an option-like value
beginning with `--` is a usage error (exit 2); notes preserve trailing newlines
(NUL bytes are dropped); the jq/python3-free JSON fallback works in a UTF-8
locale. PR-6 tests cover the no-jq/python3 full-script E2E, host/port policy,
all 16 options' missing/option-like values and no-UTF-8 locale warning;
`--help` documents env-only usage and the rejection of option-like `--*` values.

## Documentation

- [`docs/protocol.md`](docs/protocol.md) — URL contract, manifest schema
  (including optional `assets[].displayName`), publish/rollback API, management
  API, anonymous telemetry and analytics API, error codes, landing page rules,
  security model.
- [`docs/runbook.md`](docs/runbook.md) — day-to-day operations quick reference.
- [`deploy/README.md`](deploy/README.md) — ECS deployment, OpenResty/systemd
  setup, Docker Compose deployment (section 4.1), backup and rollback runbook.

## Security notes

- Supply chain (PR-5): every GitHub Actions reference is pinned to a full
  commit SHA, Docker base images (Go 1.27.5, Node 24.24, Alpine 3.25.1) are
  pinned by multi-arch manifest digest, `server/go.mod` requires Go 1.27.5 and
  `golang.org/x/crypto` v0.62.0, CI runs `govulncheck` and `npm audit` gates,
  and `docker-publish.yml` publishes through the protected `dockerhub-release`
  environment with required reviewers (must be configured by a repository
  admin). See [`deploy/README.md` §4.2.5](deploy/README.md#425-supply-chain-hardening-base-images-and-rollback-pr-5)
  for digests, SHAs, refresh and rollback.
- This repository contains **no real tokens, keys, passwords, domains or
  certificates** — only placeholders such as `download.example.com` and
  `0000…0000` hashes.
- The server stores only SHA-256 hashes of publish tokens (env `DIST_TOKENS`
  or `<DataDir>/products/<product>.json`, mode `0600`) and an admin password
  verifier: preferred Argon2id PHC (`DIST_ADMIN_PASSWORD_HASH`, defaults
  64 MiB/t=3/p=4; accepted m 16384–262144 KiB, t 2–10, p 1–8) or legacy
  SHA-256 (`DIST_ADMIN_TOKEN_SHA256`), compared in
  constant time; legacy deployments transparently upgrade to an Argon2id hash
  at `<DataDir>/admin/password.json` (dir `0700`, file `0600`, max 64 KiB
  read, fingerprinted to the legacy hash, no plaintext or legacy hash;
  corrupt/unwritable upgrade files log throttled warnings and fall back to
  SHA-256). If both env vars are set the PHC hash wins. Cross-product token use
  is rejected with `403`. New/rotated registry tokens are shown once in the
  create/rotate response and are never logged or returned again; env tokens
  cannot be rotated through the API.
- Admin sessions use the `__Host-dist_admin_session` cookie (`Secure`,
  `HttpOnly`, `SameSite=Strict`, `Path=/`, no `Domain`, 12 h TTL, in memory).
  Cookie-session unsafe writes require same-origin `Origin` (or `Referer`
  fallback) plus the session-bound `X-CSRF-Token`; missing/cross-origin headers
  return `403 csrf_origin_mismatch`, bad tokens `403 csrf_token_invalid`. JSON
  writes with a body require `Content-Type: application/json` (`415
  unsupported_media_type` otherwise); pure `Authorization: Bearer <admin
  password>` calls are exempt from Origin/CSRF but still enforce Content-Type
  and share the atomic login limits/backoff with password login.
  Login/Bearer verification is rate-limited per IP (10 failures/5 min), by
  exponential account backoff (after 10 consecutive failures: 30 s doubling to
  a 5 min cap; each lock is capped at 5 min but continued failures across
  expiry can maintain a 5 min lock indefinitely; auto-recovering, no permanent
  lockout; accepted external-DoS trade-off documented in protocol) and a
  global 30 failures/5 min ceiling; blocked attempts return `429` +
  `Retry-After`. Login JSON body reading (8 KiB cap) uses a 5 s per-request
  read deadline only once `readJSONBodyWithTimeout` begins (earlier returns
  such as wrong Content-Type 415 use the entry default) and is parsed before
  any LoginGuard reservation; concurrent bursts
  cannot overshoot limits (atomic in-flight reservations, max 2 in flight per
  IP) and Argon2id verification is capped at 4 concurrent evaluations;
  malformed/oversized/slow login bodies do not count as failures or hold
  in-flight capacity. Every body-bearing request gets a default
  `DIST_SMALL_BODY_READ_TIMEOUT` read deadline at the HTTP entry before
  routing (default 15s, range 1s-5m), so early 415/429/401/404/405 responses
  that never read the body are bounded too; the login JSON body read overrides
  it with the exact 5 s deadline only once `readJSONBodyWithTimeout` begins
  (including its oversized 413; earlier returns such as wrong Content-Type
  415 use the entry default), other small JSON endpoints reset the same
  default, and accepted multipart uploads override it with
  `DIST_UPLOAD_TIMEOUT` (default 10m). After the multipart closing boundary
  uploads keep a short drain deadline (not clear) so epilogue/extra bytes and
  missing_manifest required-field failures fail fast, and upload errors before
  completion expire the deadline immediately with `Connection: close`; bodyless
  GET/HEAD requests get no deadline; no global `ReadTimeout`. Early-return
  paths distinguish body arrival: when the declared body was never sent or was
  stopped, the response waits until the deadline expires (default up to ~15s;
  configurable 1s–5m) and is sent with `Connection: close`, while a fully sent
  body drains immediately, responds at once and keeps keep-alive reusable.
  Exception: multipart upload error paths (upload content-type 415, admin
  publish content-length 413, malformed multipart, etc.) expire the deadline
  immediately and set `Connection: close` even when the body was fully sent
  (not reusable). Oversized JSON bodies keep the fixed `413 payload_too_large`
  body/code with a ~100ms oversize-drain budget and a 256 KiB remaining-byte
  ceiling (`oversizeDrainMaxBytes`): complete declared or chunked bodies within
  budget return an immediate 413 and keep keep-alive reusable; complete bodies
  whose remaining bytes exceed 256 KiB get an immediate 413 with
  `Connection: close`; clients that stop after crossing the limit are closed
  promptly (immediately when remaining declared bytes exceed 256 KiB, else
  after ~100ms) instead of waiting for the full login/small-body deadline.
  Internal errors always return the
  fixed JSON `500 {"error":"internal_error","message":"internal server
  error"}` with details only in server logs, and an outermost panic recovery
  logs the stack and returns the same fixed JSON 500 when no response was
  committed; if headers/partial body were already written it aborts the
  connection (`http.ErrAbortHandler`) so a truncated response cannot look
  successful and logs access `status=500 panic=true`. A saturated in-flight budget returns `429 rate_limited`
  with distinct busy wording (`result=busy` log; no failure count), and
  blocked/busy warnings are throttled per event/result (10 s). Client IPs come
  from trusted proxies only (`DIST_TRUSTED_PROXIES`; setting it replaces the
  loopback default, include `127.0.0.0/8,::1` explicitly; `X-Real-IP` then
  right-to-left `X-Forwarded-For`), all non-static request and login logs use
  a hashed client tag instead of plaintext IP (successful static 200/206/304
  reads and successful exact telemetry 204 omit the client address; non-2xx
  static/telemetry responses, including `/api/v1/telemetry/` unknown 404, keep
  the hashed client; no path logs plaintext `remote`), and limiter key maps are
  bounded LRU lists with O(1) amortized cleanup/eviction. Proxies should
  buffer the login body (`proxy_request_buffering on;` on the exact login
  location; option ② / streaming proxies must sync this and the login
  throttle) as defense in depth.
  The old `dist_admin_session` cookie is ignored after upgrade, so admins sign
  in once; the `Secure`-only `__Host-` cookie also requires HTTPS for browser
  login. Profile/icon edits, release renames, retention changes, cleanup,
  sweep and version deletion are validated and run atomically under the
  per-product lock; old download URLs stay valid after a rename, and deletions
  never follow symlinks or remove any channel's latest version.
- All path segments are strictly validated (`^[a-z0-9][a-z0-9_-]{0,31}$`,
  semver, filename regex) and joined under the data root with traversal checks;
  cleanup/deletion additionally reject symbolic links in inspected paths.
  Static read paths (`/files/`, `/manifests/`, `/p/`, `/admin/`) hold
  `os.Root` directory handles and use Lstat + `os.SameFile` inode verification
  + `O_NONBLOCK` open/fstat on every component and final regular file
  (root/intermediate/final symlink and FIFO swap races cannot escape/block) —
  dot-prefixed segments, symlinks, directories, FIFOs/devices return 404, and
  the admin SPA also allowlists web asset extensions synced with `check-dist`
  and opens `index.html` once for `/admin/`/SPA fallback; the OpenResty
  option ① static aliases add `disable_symlinks on from=/srv/app-dist`.
  Symlinked `DIST_ADMIN_STATIC_DIR` or `<DataDir>/{files,manifests,public/p}`
  roots likewise return `/admin/` 503 / static 404 (a symlink at `DataDir`
  itself is unaffected). If `DIST_BASE_URL` is unset, URL/scheme/download-source
  derivation trusts `X-Forwarded-Proto`/`Host` only from
  `DIST_TRUSTED_PROXIES` (production must set `DIST_BASE_URL`; an empty value
  logs a startup warning). Direct TLS (`r.TLS != nil`) always wins over
  `X-Forwarded-Proto` for scheme/HSTS/CSRF/base URL/download source; a trusted
  proxy cannot downgrade direct TLS with `X-Forwarded-Proto: http`.
- Uploads are streamed to temp files with size limits; failures clean up;
  manifests, pointers and landing pages are written atomically.
- Analytics is anonymous and aggregate-only: `POST /api/v1/telemetry` accepts
  only the validated anonymous fields, persists only a 32-hex-character SHA-256
  install-key prefix, and never writes plaintext `installId`, IP addresses or
  `User-Agent` values to disk. Rate-limit and dedupe keys exist only in memory
  as hashes (10-minute dedupe TTL); management analytics responses contain no
  install keys. Install records expire after 365 days and daily files after 400
  days.
- Only `127.0.0.1:8081` is bound; expose only 443 through OpenResty.
