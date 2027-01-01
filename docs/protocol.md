# Distribution Protocol (schemaVersion 1)

This document defines the URL contract, manifest schema, publish/rollback API,
error codes and security model of applish.

## 1. Architecture

- **Read path** (update check, downloads, landing pages) has two supported
  modes: the online whole-host Go deployment (`DIST_SERVE_STATIC=true`) proxies
  the whole host to the loopback Go service, which serves
  `/srv/app-dist/{manifests,files,public}` itself (with Lstat/symlink checks and
  download/check counters); option ① (`DIST_SERVE_STATIC=false`) lets OpenResty
  serve those paths directly with static `alias` locations, edge limits and
  `disable_symlinks on from=/srv/app-dist`. There is no database.
- **Write path** (`POST /api/v1/publish`, `POST /api/v1/rollback`) is handled by
  the Go binary `dist-publisher`, bound to `127.0.0.1:8081` and reverse-proxied
  by OpenResty under `/api/`.
- **Management API** (`/api/v1/admin/*`) and the **management SPA** (`/admin/`,
  static files from `DIST_ADMIN_STATIC_DIR`) are served by the same loopback Go
  service; OpenResty proxies `/api/` and `/admin`.
- **Health check** (`GET /api/v1/health`) is proxied to the same loopback
  service.

The Go service writes every file atomically (temp file in the same directory,
`fsync`, `rename`) and regenerates the product landing page and channel
history indexes (`history.json`) after each publish or rollback, release edit,
profile update, icon change, version deletion or cleanup that removes a
version. Operations for the same product (publishes, cleanup, sweep, version
deletion, retention/profile/icon/release edits) are serialised with an
in-process per-product mutex; run a single `dist-publisher` instance per data
directory.

Data directory layout:

```
<DataDir>/
  files/       installers: files/<product>/<platform>/<channel>/<version>/<filename>
               (legacy shared layout files/<product>/<platform>/<version>/<filename>
                is still served and recognized, but never written or deleted)
  manifests/   latest.json, versions/<version>.json, history.json per channel
  profiles/    profiles/<product>.json (public product profile)
  products/    products/<product>.json (registry-managed product + token hash, 0600)
  settings/    settings/<product>.json (retention policy)
  admin/       admin/password.json (transparent argon2id upgrade record, 0600)
  analytics/   anonymous usage analytics (0700; no plaintext IP/UA/installId)
    installs/    installs/<product>.json (hashed install records, 365-day retention)
    daily/       daily/<product>/<YYYY-MM-DD>.json (UTC+8 daily aggregates, 400-day retention)
  public/p/    public/p/<product>/index.html + assets/icon-*
  tmp/         streamed upload staging (0700)
```

## 2. URL contract

Base URL: configured `DIST_BASE_URL`, e.g. `https://download.example.com`
(placeholder — the real host is `download.<main-domain>` and is set at deploy
time). Production **must** set `DIST_BASE_URL`; the service logs a startup
warning when it is empty. If `DIST_BASE_URL` is empty, the server derives the
base URL from each request but trusts `X-Forwarded-Proto` and `Host` only when
the direct TCP peer is in `DIST_TRUSTED_PROXIES` (default loopback). An
untrusted direct client gets only `http://localhost` (or `https://localhost`
for direct TLS); forged `Host`/`X-Forwarded-Proto` headers cannot poison
manifest/landing/QR URLs. The same trusted-proxy gate applies to HSTS/Secure
scheme detection and download `source` classification (`web` vs `app`).
Direct TLS (`r.TLS != nil`) always takes precedence over `X-Forwarded-Proto`
everywhere scheme is derived (HSTS/Secure, CSRF expected origin, base URL and
download `source`): a direct TLS connection cannot be downgraded by a trusted
proxy sending `X-Forwarded-Proto: http`, and `X-Forwarded-Proto: https` is
honored only from a trusted proxy.

| Purpose | URL path |
| --- | --- |
| Update pointer (latest) | `/manifests/<product>/<platform>/<channel>/latest.json` |
| Version metadata | `/manifests/<product>/<platform>/<channel>/versions/<version>.json` |
| Release history index | `/manifests/<product>/<platform>/<channel>/history.json` (public GET, `Cache-Control: no-cache`) |
| Installer file | `/files/<product>/<platform>/<channel>/<version>/<filename>` (legacy `/files/<product>/<platform>/<version>/<filename>` remains readable when the file exists) |
| Download landing page | `/p/<product>/` |
| Uploaded product icon | `/p/<product>/assets/icon-<sha256 first 12 hex>.<png\|jpg>` |
| Product profile (on disk) | `<DataDir>/profiles/<product>.json` |
| Product registry (on disk) | `<DataDir>/products/<product>.json` (0600; token SHA-256 only) |
| Retention policy (on disk) | `<DataDir>/settings/<product>.json` |
| Analytics install records (on disk) | `<DataDir>/analytics/installs/<product>.json` (0600) |
| Analytics daily aggregates (on disk) | `<DataDir>/analytics/daily/<product>/<YYYY-MM-DD>.json` (0600, UTC+8 day) |
| Publish API | `POST /api/v1/publish` |
| Rollback API | `POST /api/v1/rollback` |
| Anonymous usage telemetry | `POST /api/v1/telemetry` (public, JSON, ≤ 4 KiB) |
| Usage analytics API | `GET /api/v1/admin/products/{product}/analytics?days=30` |
| Health check | `GET /api/v1/health` |
| Management SPA | `GET /admin/` (files from `DIST_ADMIN_STATIC_DIR`) |
| Management API | `/api/v1/admin/*` (see section 5) |

Examples:

- `https://download.example.com/manifests/mytoken/mac/stable/latest.json`
- `https://download.example.com/manifests/mytoken/android/stable/latest.json`
- `https://download.example.com/manifests/mytoken/mac/stable/history.json`
- `https://download.example.com/files/mytoken/mac/stable/6.5.8/MyToken-6.5.8-arm64.dmg`
- `https://download.example.com/files/mytoken/mac/6.5.8/MyToken-6.5.8-arm64.dmg` (legacy URL; still served if the old file exists)
- `https://download.example.com/p/mytoken/`

Channel-isolated files: new publishes write only
`files/<product>/<platform>/<channel>/<version>/<filename>` and emit asset URLs
with the same channel segment. Different channels may therefore publish the
same version and filename with different content without conflicting (for
example `stable` 6.7.1 and `preview` 6.7.1). Legacy shared-layout files and
manifests (`/files/<product>/<platform>/<version>/<filename>`) are kept
untouched: existing old URLs keep returning `200`, and old manifests remain
valid until that release is explicitly republished or renamed.

Path segment rules (enforced before anything touches the filesystem):

| Segment | Rule |
| --- | --- |
| `product` | `^[a-z0-9][a-z0-9_-]{0,31}$`, must be effective (configured in `DIST_TOKENS` or registered in `<DataDir>/products/`) |
| `platform` | `mac` or `android` |
| `channel` | `^[a-z0-9][a-z0-9_-]{0,31}$`; default `stable`; `beta`/`preview` supported |
| `version` | `^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z][0-9A-Za-z.-]{0,31})?$`, max 64 chars |
| `filename` | `^[A-Za-z0-9._-]+$`, max 200 chars, must not start with `.` or contain `..`; extension must be `.dmg`/`.zip` (mac) or `.apk` (android) |
| `arch` | mac: `arm64` or `x86_64` (required); android: `universal` (default when omitted) |

## 3. Manifest schema (schemaVersion 1)

`latest.json` and `versions/<version>.json` are identical JSON documents:

```json
{
  "schemaVersion": 1,
  "product": "mytoken",
  "platform": "mac",
  "channel": "stable",
  "version": "6.5.8",
  "versionCode": 0,
  "publishedAt": "2026-12-23T12:00:00Z",
  "notes": "release notes markdown",
  "mandatory": false,
  "minSupportedVersion": null,
  "releasePageURL": "https://github.com/dick86114/MyToken/releases/tag/v6.5.8",
  "assets": [
    {
      "arch": "arm64",
      "filename": "MyToken-6.5.8-arm64.dmg",
      "displayName": "macOS · Apple Silicon (arm64)",
      "url": "https://download.example.com/files/mytoken/mac/stable/6.5.8/MyToken-6.5.8-arm64.dmg",
      "sha256": "<64 lowercase hex>",
      "size": 12345678
    }
  ]
}
```

| Field | Type | Notes |
| --- | --- | --- |
| `schemaVersion` | int | Always `1`. Clients must reject other values. |
| `product`, `platform`, `channel` | string | Must match the URL and the client's expectations. |
| `version` | string | Semantic version `X.Y.Z` optionally `-prerelease` (for Android this is the `versionName`); no leading `v` prefix and no `+build` metadata (`ValidVersion` rejects them). |
| `versionCode` | int | Android `versionCode` (required, > 0). `0` for mac when omitted. |
| `publishedAt` | string | RFC 3339 UTC timestamp; preserved on idempotent re-publish. |
| `notes` | string | Plain text / Markdown. Landing pages HTML-escape it. Max 100,000 bytes. |
| `mandatory` | bool | Whether the update is mandatory. |
| `minSupportedVersion` | string \| null | Optional minimum supported version: valid semver strictly less than `version` (`minSupportedVersion < version`; equal or greater is rejected with `400 invalid_min_supported_version`, prerelease ordering per semver, e.g. `6.5.8-rc.1 < 6.5.8`; no `+build` metadata or leading `v` prefix). |
| `releasePageURL` | string | Optional `http(s)` release page link; empty string when not provided. |
| `assets` | array | 1–8 entries; `sha256` always 64 lowercase hex; `size` is the actual uploaded byte count; `url` is an absolute URL on the distribution base URL. Optional `displayName` (≤ 80 bytes, single line) is a human-friendly installer label used on the landing page; when omitted the client falls back to the architecture label. Existing manifests without `displayName` remain valid. |

Client-side validation requirements (all clients):

- Verify `schemaVersion == 1`, `product`/`platform`/`channel` match the request.
- Verify semver / `versionCode` are valid and newer than the installed version.
- Require `sha256` to be present and well formed; verify the downloaded file's
  SHA-256 before installing; reject on mismatch.
- Require every asset URL to be HTTPS and its host to equal the configured
  distribution host (prevents pointer tampering from redirecting downloads).
- Ignore unknown fields for forward compatibility.

### 3.1 Release history index (`history.json`)

Each existing `manifests/<product>/<platform>/<channel>/` directory also has a
public, read-only static release history index at
`/manifests/<product>/<platform>/<channel>/history.json`. It is served by the
existing OpenResty `/manifests/` alias in option ① (and by Go whenever
`DIST_SERVE_STATIC=true`, required for whole-host Go production and local dev)
as `application/json` with `Cache-Control: no-cache`; no authentication
is required.

Schema (`schemaVersion` 1):

```json
{
  "schemaVersion": 1,
  "product": "mytoken",
  "platform": "mac",
  "channel": "stable",
  "generatedAt": "2026-12-24T02:00:00Z",
  "releases": [
    {
      "version": "6.5.9",
      "versionCode": 0,
      "publishedAt": "2026-12-23T17:33:22Z",
      "notes": "release notes plain text / Markdown",
      "mandatory": false,
      "minSupportedVersion": null,
      "releasePageURL": "https://github.com/dick86114/MyToken/releases/tag/v6.5.9"
    }
  ]
}
```

| Field | Type | Notes |
| --- | --- | --- |
| `schemaVersion` | int | Always `1`. Clients must reject other values. |
| `product`, `platform`, `channel` | string | Match the URL path and the requested channel. |
| `generatedAt` | string | RFC 3339 UTC timestamp when the index was generated. |
| `releases` | array | Release entries sorted by semantic version descending, at most **100**; `[]` when the channel has no valid releases. |
| `releases[].version` | string | Semantic version; the path segment in `versions/<version>.json`. |
| `releases[].versionCode` | int | Android `versionCode`; `0` for mac when omitted. |
| `releases[].publishedAt` | string | RFC 3339 timestamp copied from the version manifest. |
| `releases[].notes` | string | Plain text / Markdown copied from the manifest (JSON HTML escaping disabled; clients escape when rendering). |
| `releases[].mandatory` | bool | Copied from the manifest. |
| `releases[].minSupportedVersion` | string \| null | Copied from the manifest; `null` when unset. |
| `releases[].releasePageURL` | string | Copied from the manifest; empty string `""` when unset. |

History entries intentionally contain **no `assets`** to keep the document
small; clients fetch `latest.json` or `versions/<version>.json` for download
URLs, checksums and sizes. Unknown fields should be ignored for forward
compatibility.

Generation and coverage:

- **When written**: `history.json` is rebuilt for every existing
  `platform/channel` directory of the product whenever the landing page is
  regenerated — publish (new version, idempotent re-publish, `allowReplace`,
  `historical=true`), rollback, release `PATCH` (metadata edits and asset
  renames), profile updates and icon upload/removal. It is written atomically
  (mode `0644`) in the same JSON style as manifests (2-space indent, trailing
  newline).
- **Startup backfill**: on service start (`NewService`), after the data
  layout is prepared, every existing product/platform/channel directory is
  scanned and its `history.json` is generated. Upgrading to 0.2.1 therefore
  makes existing manifests (for example versions 6.5.8 and 6.5.9 published
  before the index existed) available without re-publishing. A failure in one
  directory is logged and never blocks startup or the remaining directories.
- **Source of entries**: `versions/*.json` files whose filename is a valid
  semantic version and whose manifest parses and matches the path's
  `product`/`platform`/`channel`/`version`. Unreadable, corrupt or
  identity-mismatched files are skipped and logged with a server-side warning
  (the same rules the landing page uses for its history list).
- **Coverage**: only versions synchronized to applish appear
  in `history.json`. Older GitHub-only releases are not included; clients may
  fall back to the GitHub release list when the distribution origin fails.
- **Ordering and limit**: semantic-version descending (`6.5.10` before
  `6.5.9`), capped at the 100 newest releases. An existing channel directory
  with no valid versions still gets a `history.json` with `"releases": []`.
  The public landing page keeps its own separate history list (stable channel,
  current version excluded, up to 50 entries).

## 4. Authentication

- Header: `Authorization: Bearer <token>`.
- Effective products are the union of `DIST_TOKENS` env products
  (`source: "env"`) and products registered through the management API
  (`source: "registry"`, stored at `<DataDir>/products/<product>.json`).
- Only `SHA-256(token)` is stored for each product (in the env file or the
  0600 registry file). The server compares the token hash in constant time
  against every effective product (branch-free accumulation) and succeeds only
  when exactly one product matches.
- Registry token changes (create/rotate) take effect for authentication
  immediately without restarting the service; creating or rotating a token
  rejects a hash that is already bound to any env or registry product.
- The plaintext publish token is returned exactly once in the create/rotate
  response; it is never written to disk, logged, or exposed by any other
  endpoint (token hashes are never returned either).
- Each token is bound to exactly one product. A valid token used for a different
  `product` returns `403 forbidden_product`.
- Missing/malformed header or unknown token returns `401 unauthorized` with
  `WWW-Authenticate: Bearer realm="app-dist"`.
- Tokens are never logged and never written to disk by the server. Env-managed
  products keep their token in `DIST_TOKENS`; rotating them through the API is
  rejected with `409 env_managed_product`.

### 4.1 Management authentication

The management API uses a separate admin password configured in one of two
ways. When neither is set, `/api/v1/admin/*` endpoints return
`503 admin_not_configured` and `/admin` shows an installation hint page;
publish and static reads are unaffected (the public login/logout method-first
exceptions are documented in section 5.1).

- `DIST_ADMIN_PASSWORD_HASH` (recommended): an Argon2id PHC hash string
  (`$argon2id$v=19$m=65536,t=3,p=4$<salt>$<key>`, 16-byte salt, 32-byte key)
  generated with the stdin-driven helper (`cd server && go run
  ./internal/admin/genhash`). Plaintext passwords are never written to env or
  disk.
- `DIST_ADMIN_TOKEN_SHA256` (legacy compatibility): 64 lowercase hex =
  SHA-256 of the admin password. Existing deployments keep working; the first
  successful login transparently upgrades the verifier to Argon2id at
  `<DataDir>/admin/password.json`.

If both variables are set, `DIST_ADMIN_PASSWORD_HASH` takes precedence and
the legacy hash is ignored. Restart the service after changing either value.
See section 5.1 for password verification/upgrade, session cookie, CSRF,
Origin/Content-Type rules and login backoff details.

## 5. Management API (`/api/v1/admin`)

The management API powers the web console at `/admin/`. It requires either
`DIST_ADMIN_PASSWORD_HASH` (Argon2id PHC, recommended) or the legacy
`DIST_ADMIN_TOKEN_SHA256` (64 lowercase hex = SHA-256 of the admin password).
When it is not configured `/api/v1/admin/*` requests return
`503 admin_not_configured` and `/admin` shows an installation hint page;
publishing and static reads are unaffected (with the login/logout method-first
exceptions described below).

**Authentication before method/route checks:** `/api/v1/admin/*` has two
documented public/auth-lifecycle exceptions: `POST /api/v1/admin/login` and
`POST /api/v1/admin/logout`. Every other admin route checks admin
configuration and authenticates the caller before evaluating the HTTP method
or route/product target. An unauthenticated request with any method therefore
returns the same `401 unauthorized` (no `405`/`Allow` or product-route `404`
fingerprinting); when admin is not configured, `503 admin_not_configured`
applies first. An authenticated caller using a wrong method still gets `405
method_not_allowed` with `Allow`; cookie sessions on unsafe methods still run
Origin/Referer and CSRF validation before `405`, while Bearer callers remain
exempt from Origin/CSRF. Product resolution (`400 invalid_product` / `404
product_not_found`) happens after authentication and method checks for known
routes. `/api/v1/admin/login` keeps its own method, configuration,
Content-Type and limiter behavior. `/api/v1/admin/logout` preserves its PR-3
public/idempotent design: `POST` with no session or Bearer-only returns `204`
without `Set-Cookie` (cookie sessions still require Origin/Referer plus
`X-CSRF-Token`), while non-`POST` methods hit the method check first and return
`405 method_not_allowed` with `Allow: POST` (never `401`/`503`/CSRF, even when
unauthenticated or admin is unconfigured).

### 5.1 Login, sessions, CSRF and logout

| Endpoint | Description |
| --- | --- |
| `POST /api/v1/admin/login` | JSON `{"token":"<admin password>"}` → `200 {"ok":true,"csrfToken":"<64 hex>"}` and sets the session cookie; wrong password → `401 invalid_token`; body with missing/wrong `Content-Type` → `415 unsupported_media_type`; not configured → `503 admin_not_configured`; rate-limited/backoff → `429 rate_limited` + `Retry-After` |
| `POST /api/v1/admin/logout` | Cookie session: requires same-origin `Origin` (or same-origin `Referer` fallback) and a valid `X-CSRF-Token`; deletes the server-side session, expires the cookie (`Max-Age=0`), `204`. A rejected cookie logout leaves the session intact. Bearer-only or no-session calls remain idempotent `204`; `GET` reads do not require CSRF |
| `GET /api/v1/admin/session` | `200 {"authenticated":true,"expiresAt":"<RFC3339 UTC>","csrfToken":"<64 hex>"}` plus optional `"version":"<build version>"`, with `Cache-Control: no-store` for a cookie session (`csrfToken` is omitted for bearer-only auth) or `401 unauthorized`. Optional `version` is the running server build version: `main.version` stamped via `-ldflags "-X main.version=..."` (default `dev`), using the same `VERSION` build-arg as the OCI image label `org.opencontainers.image.version`. It is omitted when unset/invalid; values must match `[A-Za-z0-9._+-]{1,64}` (the 64-byte cap is an admin-session bound added by the server/console; the image build only enforces the character set). The public `GET /api/v1/health` response remains `{"status":"ok"}` only |

The management console displays this optional `version` at the bottom of the
desktop sidebar and in the mobile settings sheet (formatted `0.2.4` as
`v0.2.4`; the OCI label keeps the raw `0.2.4` value; `dev` is shown verbatim;
hidden when absent). This is a management-console-only field: it does not
change the client App, manifest or telemetry contract. No extra admin route or
cache/CSRF behavior is added: the field is returned by the existing
authenticated `GET /session` read, and unauthenticated/wrong-method responses
never include it.

#### Password verification and transparent upgrade

- `DIST_ADMIN_PASSWORD_HASH`, when set, must be a valid Argon2id PHC string
  (`$argon2id$v=19$m=<KiB>,t=<iterations>,p=<parallelism>$<base64 salt>$<base64 key>`).
  Defaults: `m=65536` (64 MiB), `t=3`, `p=4`, 16-byte salt, 32-byte key.
  Accepted bounds: `m` 16384–262144 KiB (16–256 MiB), `t` 2–10, `p` 1–8,
  salt 8–64 bytes, key 16–64 bytes. Malformed PHC fields, weak parameters
  (for example `m=8,t=1,p=1`), oversized parameters (for example
  `m=1048576,t=16,p=32`) and invalid upgrade-file hashes are rejected during
  configuration/load validation; errors never echo hash contents. Verification
  uses constant-time comparison.
  Generate a hash without leaving the password in shell history:
  ```bash
  cd server
  printf 'Admin password (>=12 chars): '; read -rs ADMIN_PASSWORD; echo
  printf '%s\n' "$ADMIN_PASSWORD" | go run ./internal/admin/genhash
  unset ADMIN_PASSWORD
  ```
  The helper reads one line from stdin, rejects empty/multiline passwords
  shorter than 12 runes, and prints only the PHC string; put it in the env
  file (single-quoted in shell; never store the plaintext).
- Legacy mode (`DIST_ADMIN_TOKEN_SHA256` only, 64 lowercase hex) keeps
  SHA-256 verification working. On the first successful login the server
  hashes the verified password with Argon2id and atomically writes
  `<DataDir>/admin/password.json` (directory `0700`, file `0600`):
  `{"schemaVersion":1,"algorithm":"argon2id","hash":"<PHC>","legacySHA256Fingerprint":"<64 hex>","updatedAt":"<RFC3339>"}`.
  The record contains no plaintext and no legacy SHA-256 value; the
  fingerprint is `sha256("applish-admin-legacy-sha256:" + normalizedHex)`.
  Subsequent logins verify the stored Argon2id hash first, falling back to the
  legacy hash only if the file is absent/invalid. Wrong passwords never write
  the file; no forced password reset is required.
- Changing `DIST_ADMIN_TOKEN_SHA256` changes the fingerprint: the old upgrade
  file is ignored (info log) and overwritten on the next successful legacy
  login. If the upgrade file is corrupt/unreadable, its schema/algorithm is
  invalid, the fingerprint is missing, or `<DataDir>/admin` is unwritable, the
  server logs a warning and still verifies with legacy SHA-256; a corrupt file
  is repaired on a later successful legacy login when writable. Upgrade files
  larger than 64 KiB are rejected before decoding; repeated corrupt-file or
  read-only warnings are throttled to once per 30 seconds while SHA-256
  fallback continues. When `DIST_ADMIN_PASSWORD_HASH` is set, the upgrade file
  is not read or written.

#### Sessions and cookies

- Cookie: `__Host-dist_admin_session=<32 random bytes hex>; Path=/; HttpOnly;
  SameSite=Strict; Secure; Max-Age=43200`. `Secure` is always emitted and
  `Domain` is never set, as required by the `__Host-` prefix. TTL remains 12 h
  with no idle extension; the max is 100 in-memory sessions (expired entries
  pruned lazily, earliest-expiring evicted at capacity). Restarting the
  service invalidates all sessions. Logout clears this exact cookie.
- The old cookie name `dist_admin_session` and all existing sessions are
  ignored after upgrade, so admins must sign in once again.
- **Plain-HTTP local development caveat:** browsers only store/send `Secure`
  cookies over HTTPS (and the `__Host-` prefix requires `Secure`, `Path=/` and
  no `Domain`). A browser sign-in against plain `http://127.0.0.1:8081` will
  not retain the session; terminate TLS (local HTTPS proxy/tunnel) for
  browser cookie flows, or use `Authorization: Bearer <admin password>` for
  local scripts (Bearer calls are exempt from Origin/CSRF but still enforce
  JSON `Content-Type` on bodies).

#### Login rate limiting and backoff

- **Per-IP (unchanged):** 10 failed password checks (login or Bearer
  verification) within a 5-minute sliding window → subsequent attempts from
  that IP, including the correct password, return `429 rate_limited` with
  `Retry-After`; a successful verification resets that IP's counter.
- **Account-level exponential backoff:** after 10 consecutive failed checks
  (login or Bearer) across all clients, the single admin account is
  temporarily locked for 30 s; each further failure doubles the lock (60 s,
  120 s, 240 s) up to 5 minutes. Each lock expires after at most 5 minutes and
  blocked attempts are not counted as failures; a successful verification
  clears the streak and lock. There is no single permanent lock, but continued
  failures across lock expiry can maintain a 5-minute lock indefinitely (see
  the accepted trade-off below).
- **Global ceiling:** once 30 failed checks (login or Bearer) are recorded in
  any rolling 5-minute window across all clients, further attempts return `429`
  until enough failures age out; a successful verification does not erase this
  global window.
- **Atomic reservations and bounded verification:** every credential check
  (`POST /login` and Bearer auth on any admin endpoint) uses the same
  `LoginGuard` Begin/Finish path: under one lock it checks the per-IP, account
  and global limits and registers an in-flight reservation counted against
  those same failure budgets immediately before Argon2id runs; `Finish`
  releases the reservation and records success/failure. `Authenticator.Verify`
  is also bounded by a semaphore of 4 concurrent Argon2id evaluations, and
  concurrent reservations are capped at **2 per client IP**
  (`MaxInFlightPerIP`) so one IP cannot occupy the shared account/global
  budget. Concurrent bursts therefore cannot exceed the per-IP/account/global
  limits or push account backoff past its threshold. In-flight capacity
  saturation returns an immediate `429 rate_limited` + `Retry-After` (1 s) with
  distinct busy wording (e.g. `too many concurrent login attempts`) and
  `result=busy` logs, without running Argon2id or recording a failure.
- **Body-read deadlines and proxy boundary:** every request carrying a body
  (known non-zero `Content-Length` or a transfer coding such as chunked)
  receives a default per-request Go read deadline from
  `DIST_SMALL_BODY_READ_TIMEOUT` (default `15s`, accepted range `1s`–`5m`) at
  the HTTP entry point before routing; bodyless GET/HEAD requests get no
  deadline. This bounds early-return paths that never read the body
  (telemetry 415/429, rollback/publish 401, admin login 415, unknown `/api/`
  404/405, health GET with `Content-Length`, static GET with a body, etc.;
  multipart upload error paths such as upload content type 415 or admin
  publish 413 take the immediate-abort exception below): when `net/http` drains
  the unread body for keep-alive reuse, the deadline expires, the response is
  sent and the connection closes. Precisely, if the client declared a body but
  never sent it or stopped sending, the early response is held until the read
  deadline expires (default up to ~15s; configurable 1s–5m) and then returned
  with `Connection: close`; if the complete body was already sent, the drain
  finishes immediately, the response is returned at once and keep-alive stays
  reusable. Exception: multipart upload error paths (public/admin publish or
  icon multipart content type 415, admin publish `Content-Length` 413,
  malformed multipart and other upload errors) expire the deadline immediately
  and set `Connection: close` even if the body was fully sent, so those
  responses are never keep-alive reusable. The admin login JSON body is
  limited to 8 KiB and overrides the default with its **5 s per-request Go
  read deadline**
  (`http.ResponseController.SetReadDeadline`), cleared **only after the body
  has been read completely (success)**; on error/timeout the short deadline is
  kept so `finishRequest` draining cannot hang. This 5 s deadline applies only
  once the JSON body reader is entered (including its oversized 413); early
  returns before that (for example wrong Content-Type 415) use the entry
  `DIST_SMALL_BODY_READ_TIMEOUT`. The body is parsed before
  `LoginGuard.Begin`; malformed/oversized/slow bodies return `400`/`413`
  without touching the guard or holding in-flight capacity. All other small
  JSON endpoints (`POST /api/v1/telemetry`, public `POST /api/v1/rollback`,
  and admin profile/create/PATCH/retention/cleanup/sweep/rollback JSON writes)
  reset the same `DIST_SMALL_BODY_READ_TIMEOUT` deadline while reading and
  clear it only on successful complete reads, with the same error-path
  retention. Oversized JSON bodies (`http.MaxBytesReader`) keep the same fixed
  `413 payload_too_large` body/error code. The oversize drain has a ~100ms
  budget and a 256 KiB remaining-byte ceiling (`oversizeDrainMaxBytes`): if the
  complete declared or chunked body fits within that remaining-byte budget and
  was already sent, the 413 is immediate and keep-alive stays reusable; a
  complete body whose remaining bytes exceed 256 KiB (or unknown-length chunked
  exceeding the budget) is still answered immediately but with
  `Connection: close`; a client that crosses the limit and stops sending is
  aborted promptly with `Connection: close` (immediately when the remaining
  declared bytes exceed 256 KiB, otherwise after the ~100ms drain) instead of
  waiting for the full login/small-body deadline. Accepted multipart uploads
  override the entry deadline with the longer `DIST_UPLOAD_TIMEOUT` (default
  `10m`); after the closing multipart boundary is reached the handler switches
  to a short `DIST_SMALL_BODY_READ_TIMEOUT` drain deadline (not an infinite
  clear) so epilogue or declared-but-unsent extra transport bytes (for example
  `Content-Length` one byte above the multipart body or an unterminated
  chunked body) and required-field failures after the closing boundary (for
  example `missing_manifest`) fail the drain quickly and close the connection.
  Upload errors before the body is complete (including early content-type 415,
  `Content-Length` 413 and malformed multipart errors, even if the client
  already sent the full declared body) expire the deadline immediately and set
  `Connection: close`, so a client that stops sending cannot occupy the
  remaining `UploadTimeout`. Successful complete keep-alive uploads remain
  reusable after idling longer than the short drain deadline (the server
  resets the connection deadline to `IdleTimeout` before the next request).
  Read errors return fixed messages (`request body read timed out` /
  `failed to read request body` / `malformed multipart body`) and never echo
  network addresses or ports. Keep `DIST_SMALL_BODY_READ_TIMEOUT` ≤ the
  corresponding location's `proxy_read_timeout` (login/telemetry 30s, `/api/`
  180s) or raise the proxy timeouts together, otherwise nginx may return 504
  before Go's deadline.
  Bearer `Begin` is already immediately adjacent to `Verify`. The Go server
  deliberately has **no global `ReadTimeout`** (the entry default, login
  JSON-read 5 s deadline, upload override and drain deadlines above replace it), so reverse proxies
  should buffer the tiny login body with `proxy_request_buffering on;` on the exact
  `location = /api/v1/admin/login` (the OpenResty template does; option ② /
  streaming `/api/` configurations must sync it and the login throttle per
  `deploy/README.md` 4.1.8) as defense in depth. Missing/malformed
  `Authorization` without a Bearer credential does not run verification.
- **Known DoS trade-off (accepted, M-2):** a distributed attacker can keep
  failing across lock expiry and cause availability DoS (even the correct
  password/Bearer receives `429`); each lock is capped at 5 minutes, but
  sustained failures across expiry can maintain a 5-minute lock indefinitely.
  This is accepted in exchange for brute-force resistance; locks never lock
  permanently on their own, and atomic reservations plus the per-IP in-flight
  cap prevent concurrent requests from overshooting thresholds/backoff steps.
  Limiter/account state is single-instance in memory; multi-replica deployments
  would need shared state.
- **Bounded memory:** the per-IP login limiter holds at most 4096 keys
  (`LoginLimiterMaxKeys`) in an LRU list ordered by last-seen time: expired
  keys are pruned from the head, then least-recently-seen keys are evicted
  when the cap would be exceeded (O(1) amortized, no full-map scan). The
  telemetry sliding-window limiter uses the same bounded LRU/list cleanup and
  oldest-key eviction.
- **Trusted-proxy client IP resolution:** forwarding headers are honored only
  when the direct TCP peer (`RemoteAddr`) is a trusted proxy. Trusted proxies
  come from `DIST_TRUSTED_PROXIES` (comma-separated CIDR list or bare IPs
  normalized to `/32` or `/128`; invalid entries fail config validation).
  Setting this variable **replaces** (does not append to) the default
  `127.0.0.0/8, ::1/128` loopback list — explicitly include
  `127.0.0.0/8,::1` when loopback OpenResty remains trusted. For a trusted
  peer, a valid `X-Real-IP` address is preferred; otherwise
  `X-Forwarded-For` is parsed right-to-left, skipping trusted-proxy addresses,
  and the first non-trusted address is used; if neither yields a valid address,
  the socket peer is used. Packets from untrusted peers cannot spoof forwarding
  headers. The same resolver feeds login/Bearer limiting, telemetry limiting,
  download/check fingerprints and admin logging. OpenResty's template
  overwrites `X-Real-IP` and `X-Forwarded-Proto` and appends
  `X-Forwarded-For`; for multi-hop/CDN deployments trust only the innermost
  proxy and have it overwrite `X-Real-IP` with the real client address (do not
  add outer proxies to the trusted list unless they are the direct peer to
  dist-publisher). If OpenResty runs in a non-loopback Docker network, add its
  proxy address/CIDR to `DIST_TRUSTED_PROXIES` (replacing the default).
- **Redacted logs:** password login outcome logs include `result`
  (`success`/`invalid_token`/`rate_limited`/`busy`), `consecutive_failures`
  (rate-limited blocks), `retry_after_seconds` where applicable, and a short
  client tag `client=<16 hex>` = first 16 hex chars of
  `sha256("applish-admin-client:" + clientIP)` — never the plaintext IP,
  password, password hash, cookie, session token or CSRF token. Bearer
  failure/blocked/busy logs use `result` (`invalid_token`/`rate_limited`/
  `busy`) and the same tag; successful Bearer verification produces only the
  admin request access log. Repeated blocked/busy warnings are throttled per
  event/result (one per 10 s) to avoid log flooding. Unified status-aware
  access-log policy: only **successful** public static reads (`200`/`206`/`304`
  on `/p/*`, `/files/*`, `/manifests/*`) and a successful exact-route
  `/api/v1/telemetry` response (`204`) omit the client address; every non-2xx
  static response (`404`/`405`/`416`/etc.), telemetry error or wrong-method/body
  response (`400`/`404`/`405`/`413`/`429`), the unknown trailing-slash path
  `/api/v1/telemetry/` (`404`), and every other request path (APIs including
  `/api/v1/admin*`, `/admin`, health, fallbacks) logs only the hashed `client`
  field instead of `remote`; plaintext IP/socket-peer addresses are never
  logged. The 64-bit unsalted hash is for correlation and
  log redaction, not cryptographic anonymization of the IPv4 space.
- The OpenResty template adds an nginx-level login throttle
  (`limit_req_zone $binary_remote_addr zone=admin_login:10m rate=10r/m;` in
  the `http {}` context and an exact `location = /api/v1/admin/login` with
  `limit_req zone=admin_login burst=5 nodelay; limit_req_status 429;` and
  `proxy_request_buffering on;`) in front of the Go limiter. It covers the
  login endpoint only; Bearer verification is protected by the shared Go
  `LoginGuard`. Keep online config in sync per `deploy/README.md` section
  4.1.8.

#### CSRF, Origin and Content-Type rules

Every other admin endpoint accepts either the session cookie or
`Authorization: Bearer <admin password>` (constant-time comparison against
the configured verifier; product publish tokens are never accepted). If both
a valid session cookie and a Bearer header are present, cookie-session rules
apply.

- **Cookie-authenticated unsafe methods** (anything other than `GET`, `HEAD`,
  `OPTIONS`) must pass both checks; failures return JSON
  `{"error":...,"message":...}`:
  1. **Origin/Referer** → `403 csrf_origin_mismatch`. If `Origin` is present,
     it must be a canonical `http(s)` origin (no userinfo, `Origin: null`,
     path, query or fragment) matching the expected origin after lowercasing
     and stripping default `:80`/`:443` ports. The expected origin is
     `DIST_BASE_URL` scheme+host when configured, else request scheme
     (`https` for direct TLS, which always wins over `X-Forwarded-Proto`;
     otherwise trusted-proxy `X-Forwarded-Proto`) + `Host`. If `Origin` is absent, `Referer` is parsed
     and its scheme+host must match (its path is allowed). Cross-origin,
     lookalike-suffix, scheme-mismatched, missing-both or malformed values are
     rejected. Origin is checked before the CSRF token.
  2. **CSRF token** → `403 csrf_token_invalid`. Each session has a random
     32-byte hex token (`csrfToken` in the login and session responses). The
     request must send the identical value in `X-CSRF-Token`; comparison is
     constant-time and missing, wrong or another session's token is rejected.
     Tokens are not stored in cookies. `admin-web` keeps the token in module
     memory, attaches `X-CSRF-Token` on fetch/XHR writes, and on
     `csrf_token_invalid` refreshes it from `GET /session` and retries once.
     `POST /logout` with a valid cookie session requires the same Origin and
     CSRF checks.
- **Pure Bearer scripts** (`Authorization: Bearer <admin password>` without a
  session cookie) are exempt from Origin/CSRF for compatibility. They still
  enforce Content-Type, use the same per-IP/account/global login limits with
  atomic reservations (blocked attempts return `429 rate_limited` +
  `Retry-After`; wrong credentials return `401 unauthorized`), and log
  redacted failures. Bearer logout without a session is idempotent `204` and
  does not emit a cookie-clearing `Set-Cookie` header (likewise no-session and
  invalid-session logout).
- **JSON Content-Type:** any JSON write endpoint (admin login/CRUD,
  rollback/cleanup/sweep bodies, public telemetry) requires
  `Content-Type: application/json` whenever the request carries a body
  (media type parsed; optional parameters like `; charset=utf-8` allowed).
  Missing or different media type → `415 unsupported_media_type`. Bodyless
  requests (`Content-Length: 0` and no chunked transfer), GET/HEAD reads, and
  multipart endpoints (icon upload, manual publish) are exempt from the JSON
  rule. Multipart endpoints still require their multipart body and, for cookie
  sessions, Origin+CSRF; Bearer multipart calls work without Origin/CSRF.
- The admin password, hashes, session tokens and CSRF tokens are never logged.

### 5.2 Products and profile

Product sources (both are administered identically by every product endpoint):

- **`env`**: products configured in `DIST_TOKENS` (with optional display names
  from `DIST_PRODUCT_NAMES`). Their publish tokens are managed only through the
  environment file + restart; `POST .../token/rotate` returns
  `409 env_managed_product`.
- **`registry`**: products created through the management API and stored at
  `<DataDir>/products/<product>.json` (atomic writes, mode `0600`) with
  `{schemaVersion:1, product, publishTokenSHA256, createdAt, updatedAt}`. Only
  the token hash is stored; the plaintext token is returned once at creation or
  rotation and is never included in profiles, list responses or logs.

`GET /api/v1/admin/products` → `{"products":[ProductSummary]}` (sorted by
product ID), where each summary contains:

```json
{
  "product": "mytoken",
  "profile": {"schemaVersion": 1, "product": "mytoken", "name": "MyToken", "...": "..."},
  "releaseCount": 3,
  "source": "env",
  "createdAt": "2026-12-24T09:00:00Z",
  "updatedAt": "2026-12-24T09:00:00Z",
  "canRotateToken": false
}
```

`releaseCount` is the number of valid release manifests across all platforms
and channels. `source` is `"env"` or `"registry"`; `createdAt`/`updatedAt` are
present only for registry products; `canRotateToken` is `true` for registry
products and `false` for env products. Token hashes are never returned.
Unknown/invalid product segments on any `/api/v1/admin/products/{product}/...`
endpoint return `404 product_not_found` / `400 invalid_product`; registry
products are treated as valid for releases, profile, icon, publish, rollback,
retention, storage, cleanup and sweep. Every management API response carries
`Cache-Control: no-store`.

`POST /api/v1/admin/products` — JSON
`{"product":"newapp","name?":"New App","tagline?":"...","websiteURL?":"https://...","releasesURL?":"https://..."}`:

- `product` must match `^[a-z0-9][a-z0-9_-]{0,31}$` (`400 invalid_product`) and
  must not already exist in `DIST_TOKENS` or the registry
  (`409 product_exists`).
- Profile fields reuse the profile validation rules below (`400 invalid_name`,
  `invalid_tagline`, `invalid_website_url`, `invalid_releases_url`). When
  `name` is omitted or whitespace-only it defaults to the
  `DIST_PRODUCT_NAMES` entry for the product or the product ID.
- Generates a publish token from 32 `crypto/rand` bytes rendered as 64
  lowercase hex characters, stores only its SHA-256 hash in the registry,
  saves the initial profile and renders an empty-state landing page.
- Response `201` (the plaintext token appears only here):

```json
{"product":"newapp","token":"<64 lowercase hex, shown once>","profile":{...}}
```

`POST /api/v1/admin/products/{product}/token/rotate` — registry products get
a fresh token, their registry hash and `updatedAt` are overwritten and the old
token stops working immediately; response `200 {"product":"...","token":"<shown once>"}`.
Env products return `409 env_managed_product` (edit `DIST_TOKENS` in the
environment and restart instead); unknown products return
`404 product_not_found`. Creation and rotation reject any token hash already
bound to an env or registry product; registry changes take effect for
authentication without a restart.

Profile storage: `<DataDir>/profiles/<product>.json` (atomic writes, mode 0644):

```json
{
  "schemaVersion": 1,
  "product": "mytoken",
  "name": "MyToken",
  "tagline": "把多个大模型服务的用量、余额和重置时间，收进 macOS 菜单栏。",
  "websiteURL": "https://github.com/dick86114/MyToken",
  "releasesURL": "https://github.com/dick86114/MyToken/releases",
  "iconURL": "/p/mytoken/assets/icon-<sha12>.png",
  "updatedAt": "2026-12-24T09:00:00Z"
}
```

Default profile (when no file exists): `name` from `DIST_PRODUCT_NAMES` or the
product ID; tagline/URLs/iconURL empty. Validation:

- `name`: required, 1–64 bytes, single line (no control characters).
- `tagline`: optional, ≤ 160 bytes, single line.
- `websiteURL` / `releasesURL`: optional; when non-empty an absolute `http`/
  `https` URL with a host, no userinfo and no control characters (≤ 2048 bytes).
- `iconURL`: server-generated only (see below); ignored in requests.

`PUT /api/v1/admin/products/{product}/profile` — JSON
`{"name","tagline","websiteURL","releasesURL"}` (unknown fields ignored):
validates and saves the profile, regenerates the landing page and returns
`200 {"profile":{...},"landingURL":"/p/<product>/"}`.

### 5.3 Product icon

`POST /api/v1/admin/products/{product}/icon` — `multipart/form-data` field
`file` (single file):

- PNG or JPEG only, 1 byte – 512 KiB, validated with `image.DecodeConfig`
  (width and height 1–4096 px). Errors: `413 icon_too_large`,
  `400 empty_icon`, `400 invalid_image`, `400 unsupported_icon_type`,
  `400 invalid_icon` (missing file or dimensions out of range), `415
  unsupported_media_type`.
- Stored content-addressed at
  `<DataDir>/public/p/<product>/assets/icon-<sha256 first 12 hex>.<png|jpg>`
  (0644; identical content reuses the same path). `profile.iconURL` becomes
  the public path `/p/<product>/assets/icon-<sha12>.<png|jpg>`, the old icon
  file is removed when no longer referenced and the landing page is
  regenerated.
- Response: `200 {"profile":{...},"landingURL":"/p/<product>/"}`.

`DELETE /api/v1/admin/products/{product}/icon` — clears `profile.iconURL`
(landing page falls back to the monogram), removes the old icon file and
returns `200 {"profile":{...},"landingURL":"/p/<product>/"}` (idempotent).

Icon files are served with `Cache-Control: public, max-age=31536000, immutable`
on successful 200/206/304 responses only (Go non-success responses such as 416
unsatisfiable Range, 404/405/500 and JSON errors use `no-store`; the OpenResty
template's status map emits `default "no-store"` for nginx-generated
403/404/429/503 errors), `Content-Type: image/png|image/jpeg` and
`X-Content-Type-Options: nosniff`.

### 5.4 Releases

`GET /api/v1/admin/products/{product}/releases` → `{"product":"...","profile":{...},"releases":[Release]}`.
A `Release` is the full manifest object (`schemaVersion`, `product`,
`platform`, `channel`, `version`, `versionCode`, `publishedAt`, `notes`,
`mandatory`, `minSupportedVersion`, `releasePageURL`, `assets[]`) plus
`"isLatest": bool` (whether the channel's `latest.json` currently points at
this version). Ordering: platform `mac`, `android`, then others; channel
`stable`, `beta`, `preview`, then others; version semver descending. Corrupt
or identity-mismatched manifests are skipped with a server-side warning.

`GET /api/v1/admin/products/{product}/releases/{platform}/{channel}/{version}`
→ `200 {"release":Release}` (404 `version_not_found` when absent).

`PATCH /api/v1/admin/products/{product}/releases/{platform}/{channel}/{version}`
— JSON; all fields optional, only supplied fields are changed:

```json
{
  "notes": "plain text notes",
  "mandatory": true,
  "minSupportedVersion": "6.1.0 或空串清空",
  "releasePageURL": "https://... 或空串清空",
  "assets": [{"arch":"arm64","filename":"MyToken-6.5.8-arm64.dmg","displayName":"macOS · Apple Silicon (arm64)"}]
}
```

Rules:

- `notes` ≤ `MaxNotesBytes` (default 100,000 bytes); `mandatory` boolean.
- `minSupportedVersion`: empty string (or whitespace-only) clears it to
  `null`; otherwise a valid semver strictly less than the release `version`
  (`400 invalid_min_supported_version`). The shared validation helper
  (`ValidateMinSupportedVersion`) is used by both `PATCH` and publish;
  `X.Y.Z` or `X.Y.Z-prerelease` only (no `+build` metadata or leading `v`).
- `releasePageURL`: empty string clears it; otherwise an absolute `http(s)`
  URL with a host and no userinfo (`400 invalid_release_page_url`).
- `assets`, when supplied, must contain exactly one entry per existing
  `arch` (no additions/removals; `400 invalid_assets` / `invalid_arch`).
  `filename` must match the filename rules (`ValidFilename`) and keep the
  existing extension (`400 invalid_filename`), and new filenames must be
  unique (`400 duplicate_filename`). `displayName` is optional, ≤ 80 bytes,
  single line (`400 invalid_display_name`); empty clears it.
- Renaming: under the product lock all inputs are validated first, then each
  renamed file is hardlinked (falling back to an atomic copy) from the old
  path to the new path in the release's files directory:
  - Channel-isolated release (`files/<product>/<platform>/<channel>/<version>/`):
    the old filename stays as a compatibility alias so old URLs keep
    returning `200`; only this channel's version manifest and `latest.json`
    (when it points at this version) are rewritten, and other channels' files
    and manifests are never touched.
  - Legacy shared release (`files/<product>/<platform>/<version>/`): the old
    filename stays as a compatibility alias; the version manifest and latest
    pointer (if this channel's latest) are rewritten with legacy URLs, and
    other channels' legacy-layout manifests/latest pointers that reference the
    same legacy path/filename/SHA-256 are updated as a compatibility
    follow-up. Channel-isolated manifests in other channels are not touched.
  An existing target with identical SHA-256/size is reused, while a target
  with different content is rejected with `409 file_conflict` and a missing
  source file with `409 file_missing`. All manifest writes are atomic and the
  landing page is regenerated.
- Metadata (`notes`, `mandatory`, `minSupportedVersion`, `releasePageURL`,
  `displayName`) is per channel/version. Files are channel-isolated for new
  releases; legacy shared-layout files remain read-only compatibility data.
  Renames no longer propagate across channels' channel-isolated manifests.
- Response: `200 {"release":Release,"landingURL":"/p/<product>/"}`;
  `404 version_not_found` if the release does not exist.

### 5.5 Manual publish

`POST /api/v1/admin/products/{product}/publish` — `multipart/form-data`,
session cookie or admin bearer auth; the product comes from the URL (a
`product` form field is ignored). Fields (order-independent):

| Field | Description |
| --- | --- |
| `platform` | `mac` or `android` |
| `channel` | channel name; defaults to `stable` |
| `version` | semver |
| `versionCode` | required (> 0) for android; optional for mac |
| `arch` | mac: `arm64` or `x86_64`; android: `universal` (default when omitted) |
| `file` | installer file (streamed to `<data>/tmp`, max `DIST_MAX_FILE_BYTES`, non-empty); its filename must satisfy the filename rules for the platform |
| `notes` | release notes (≤ `MaxNotesBytes`) |
| `mandatory` | optional `true`/`false` |
| `minSupportedVersion` | optional semver strictly less than `version` (`minSupportedVersion < version`; equal/greater → `400 invalid_min_supported_version`; same shared rule as `PATCH` and public publish manifest validation; no `+build` metadata or leading `v` prefix) |
| `releasePageURL` | optional `http(s)` URL |
| `displayName` | optional asset display name (≤ 80 bytes single line) |
| `allowReplace` | optional `true`/`false` — allow replacing an existing version with different content |

Unknown multipart fields are ignored and never written; duplicate fields are
rejected (`400 invalid_field`). The uploaded file's SHA-256/size are computed
while streaming and wrapped into a `PublishRequest` validated and committed by
the same pipeline as `POST /api/v1/publish` (same status codes, `201`/`200`
and response body, same conflict/idempotency/allowReplace rules and landing
regeneration). Error codes match the public API plus `missing_asset`,
`empty_asset`, `duplicate_asset`.

### 5.6 Rollback

`POST /api/v1/admin/products/{product}/rollback` — JSON
`{"platform":"mac","channel":"stable","version":"6.5.8"}` (an optional
`product` field must match the URL product or yields `403 forbidden_product`).
Calls the same rollback logic as `POST /api/v1/rollback`, regenerates the
landing page and returns `200` with the manifest fields plus
`"landingURL":"/p/<product>/"`; `404 version_not_found` when the target does
not exist.

### 5.7 Management static files (`/admin`)

`/admin` and `/admin/*` are always served by dist-publisher (independent of
`DIST_SERVE_STATIC`):

- `/admin` → `302 /admin/` (when the console is available).
- `index.html` is served with `Cache-Control: no-cache`; files under
  `assets/` (hashed Vite output) are served with
  `Cache-Control: public, max-age=31536000, immutable`; other root files use
  `no-cache` — on successful 200/206/304 only; 416 Range errors, 404/405 and
  other non-success/admin error responses get `Cache-Control: no-store`
  (`/admin` redirect is `no-store`); explicit `Content-Type` for
  html/js/css/json/svg/png/jpg/webp/ico/woff(2)/map;
  `X-Content-Type-Options: nosniff`.
- Non-asset paths without a matching file fall back to `index.html` (SPA
  routes); missing asset-looking paths (under `assets/` or with a file
  extension) return `404`; directories are never listed; traversal is
  rejected.
- Static depth defense: every path segment starting with `.` is rejected
  (dotfiles, `.env`, `.vite`, ...); every path component and the final file
  are checked with `Lstat` and must be a regular file under the admin root —
  symbolic links, directories, FIFOs/devices/sockets and non-allowlisted
  extensions (allowlist matches `adminStaticExtensions` and
  `admin-web/scripts/check-dist.mjs`: html/htm/js/mjs/css/json/map/
  webmanifest/svg/png/jpg/jpeg/webp/gif/avif/ico/woff/woff2/txt) return `404`
  without falling back to the SPA shell. A symlinked `index.html` yields the
  friendly `503` install hint.
- Only `GET`/`HEAD` are allowed (`405` otherwise).
- When neither `DIST_ADMIN_PASSWORD_HASH` nor `DIST_ADMIN_TOKEN_SHA256` is
  configured, or `DIST_ADMIN_STATIC_DIR` (default
  `/usr/local/share/dist-admin`) has no `index.html`, a friendly `503` HTML
  installation hint page is returned without leaking filesystem paths.

### 5.8 Retention policy

`GET /api/v1/admin/products/{product}/retention` → current
`RetentionSettings`; `PUT` — JSON `{"keepVersions":N,"keepDays":D,"autoCleanup":bool}`
(all fields optional; omitted fields keep the current value, or the default
when no settings file exists yet — an old client that omits `keepDays` keeps
the saved value or defaults to `0`). Both return `200` with the effective
settings:

```json
{
  "schemaVersion": 1,
  "product": "mytoken",
  "keepVersions": 5,
  "keepDays": 0,
  "autoCleanup": true,
  "updatedAt": "2026-12-24T09:00:00Z"
}
```

- Stored at `<DataDir>/settings/<product>.json` (atomic write, mode `0644`).
- Defaults: `keepVersions=5`, `keepDays=0` (time rule disabled),
  `autoCleanup=true`. Valid ranges: `keepVersions` 1–100, `keepDays` 0–3650
  days. Out-of-range or wrongly typed values return `400 invalid_retention`;
  malformed JSON returns `400 invalid_request`. Changes apply to subsequent
  automatic and manual cleanup runs immediately.
- **Retention rule** (union, evaluated per `(product, platform, channel)` with
  that channel's `versions/` sorted semver-descending and indexed `i` from 0):
  a version is kept iff any of:
  1. it is the channel's `latest.json` target (always kept); or
  2. `i < keepVersions` (newest N versions); or
  3. `keepDays > 0` and the manifest's `publishedAt` is at most `keepDays` days
     old (versions published within the last D days; if `publishedAt` is
     missing or unparseable the version is conservatively kept and recorded as
     skipped with `missing_published_at` / `invalid_published_at`).
- Versions that fail all three conditions become cleanup candidates for the
  channel(s) whose evaluation selected them (reason `exceeds_keep_versions`
  when `keepDays=0`, or `exceeds_keep_versions_and_days` when `keepDays>0` and
  both the count and time checks fail). Deletion is per evaluated channel: a
  candidate lists only the channels whose version manifest and
  channel-isolated installer directory are removed. If a selected channel's
  `latest.json` references the version, that channel's copy is protected and
  kept; if all selected channels are protected the version is skipped with
  reason `referenced_by_latest`. A version that is conservative in any
  channel (missing/invalid `publishedAt`) is skipped. Legacy shared-layout
  directories `files/<product>/<platform>/<version>/` are never deleted by
  cleanup and are not counted in `bytes`/`freedBytes`.
- Automatic cleanup runs once at service startup (`NewService`, after layout
  and history backfill) for every effective product with `autoCleanup=true`,
  after every successful publish of that product (including admin publish;
  rollback does not change the version set), and on demand via `POST .../cleanup`.
  **Note for backups:** versions outside the retention policy are deleted from
  `files/` and `manifests/` automatically; increase `keepVersions` or disable
  `autoCleanup` if you need to retain older installers.

### 5.9 Storage usage

`GET /api/v1/admin/products/{product}/storage` → `200`:

```json
{
  "product": "mytoken",
  "totalBytes": 123456,
  "filesBytes": 123456,
  "disk": {"totalBytes": 107374182400, "freeBytes": 53687091200},
  "platforms": [
    {
      "platform": "mac",
      "totalBytes": 100000,
      "versions": [
        {
          "version": "6.5.9",
          "versionCode": 0,
          "bytes": 60000,
          "files": [{"filename": "MyToken-6.5.9-arm64.dmg", "size": 60000, "channel": "stable"}],
          "channels": [{"channel": "stable", "isLatest": true, "inHistory": true}],
          "isLatestAnyChannel": true,
          "deletable": false
        }
      ]
    }
  ]
}
```

- Counts regular files under `<DataDir>/files/<product>/` in both layouts:
  channel-isolated directories `files/<product>/<platform>/<channel>/<version>/`
  and legacy shared directories `files/<product>/<platform>/<version>/`.
  Channel-isolated copies of the same version in different channels are
  physically separate and counted separately (each entry in
  `versions[].files` carries `channel`, omitted for legacy shared files).
  `totalBytes` and `filesBytes` both reflect those installer files.
- `disk` reports the filesystem hosting the data directory via `statfs`
  (`freeBytes` = available bytes); it is `null` when `statfs` fails.
- `channels[].isLatest` says whether that channel's `latest.json` points at the
  version; `channels[].inHistory` says whether the version is listed in that
  channel's `history.json`. `isLatestAnyChannel` is true when any channel's
  `latest.json` references the version; `deletable` (for the all-channel
  delete) is false for any latest version and true otherwise. Per-channel
  deletion is governed by `channels[].isLatest`.
- Missing files/directories are tolerated (reported as 0 bytes / empty file
  lists, never an error). `platforms` and `files`/`channels` arrays are `[]`
  when empty.
- Only retrieval of metadata; no cleanup is performed by this endpoint.

### 5.10 Cleanup (preview and execute)

`POST /api/v1/admin/products/{product}/cleanup` — JSON `{"dryRun":bool}`.
**Default is preview:** an empty body, `{}`, or a missing/null `dryRun` field
all mean `dryRun=true`; destructive execution requires explicitly sending
`{"dryRun":false}`. A non-boolean `dryRun` value returns `400 invalid_request`
(`dryRun must be a boolean`); a body with wrong/missing `Content-Type` returns
`415 unsupported_media_type` (bodyless requests are exempt). Computes the
retention rule and, unless `dryRun=true`, deletes candidates under the product
lock, then rebuilds the landing page and all channel history indexes:

```json
{
  "dryRun": false,
  "keepVersions": 5,
  "keepDays": 0,
  "candidates": [
    {"platform":"mac","version":"6.4.0","bytes":12345,"channels":["stable"],
     "publishedAt":"2026-11-01T00:00:00Z","reason":"exceeds_keep_versions"}
  ],
  "skipped": [
    {"platform":"mac","version":"6.4.1","reason":"referenced_by_latest"}
  ],
  "deleted": [
    {"platform":"mac","version":"6.4.0","bytes":12345,"channels":["stable"],
     "publishedAt":"2026-11-01T00:00:00Z","reason":"exceeds_keep_versions"}
  ],
  "freedBytes": 12345
}
```

- `candidates[].bytes` / `freedBytes` are installer bytes in the selected
  channel-isolated directories `files/<product>/<platform>/<channel>/<version>/`
  (manifest JSON sizes and legacy shared-layout directories are not included);
  `channels` lists the flagged channels whose version manifest and
  channel-isolated directory are deleted. Channels that keep the version
  (latest, within their keep window, or conservative) are not listed and are
  not deleted.
- `skipped[].reason`: `referenced_by_latest` (all flagged channels' latest),
  `missing_published_at` / `invalid_published_at` (conservative keep),
  `latest_check_failed`, or `unsafe_path` failures reported as errors.
- `dryRun=true` (the default for an empty/`{}`/missing `dryRun` request)
  performs no writes at all (no manifest/file deletion, no landing/history
  rewrite, `deleted=[]`, `freedBytes=0`). Actual runs (explicit
  `{"dryRun":false}` only) log the deleted versions and `freedBytes`; skipped
  versions are logged with their reason. A non-object JSON body returns `400
  invalid_request` (`request body must be a JSON object`); a non-boolean
  `dryRun` field returns `400 invalid_request` (`dryRun must be a boolean`).

### 5.11 Manual version deletion

Two deletion endpoints are available:

**All-channel delete (Option A, preserved):**
`DELETE /api/v1/admin/products/{product}/releases/{platform}/{version}` →
`200 {"deleted":true,"platform":"mac","version":"6.5.8","freedBytes":12345}`.
Deletes the `(product, platform, version)` object across all channels:

1. Any channel's `latest.json` referencing the version → `409 version_is_latest`
   (listing the protecting channels); the request is rejected before anything
   is modified.
2. Removes `manifests/<product>/<platform>/<channel>/versions/<version>.json`
   from valid channels whose manifests reference the version.
3. Removes channel-isolated directories
   `files/<product>/<platform>/<channel>/<version>/` that were referenced by
   the deleted manifests and are not referenced by any remaining manifest.
   Legacy shared-layout `files/<product>/<platform>/<version>/` directories
   are never removed and their bytes are not counted in `freedBytes`
   (`freedBytes` may be 0 for a legacy-only release). A legacy-only directory
   with no channel manifest/directory is reported as `404 version_not_found`.
4. Rebuilds the landing page and every channel's `history.json`.

**Per-channel delete (Option B):**
`DELETE /api/v1/admin/products/{product}/releases/{platform}/{channel}/{version}`
→ `200 {"deleted":true,"platform":"mac","channel":"preview","version":"6.7.1","freedBytes":12345}`.
Deletes only one channel's release:

1. Only that channel's `latest.json` referencing the version →
   `409 version_is_latest` naming that channel; other channels' latest pointers
   do not block deletion.
2. Removes `manifests/<product>/<platform>/<channel>/versions/<version>.json`.
3. Removes that channel's `files/<product>/<platform>/<channel>/<version>/`
   directory when it exists and is not referenced by any remaining manifest.
   Other channels' same-numbered manifests/files and all legacy shared
   directories remain untouched.
4. Rebuilds the landing page and every channel's `history.json`.

- Symlinks and paths escaping the data root are refused (`409 unsafe_path`);
  safety checks run before any removal so a rejected request leaves manifests
  and installers untouched. `freedBytes` is the installer bytes removed.
- A second request for an already removed version returns
  `404 version_not_found`; invalid platform/channel/version segments return
  `400 invalid_platform` / `invalid_channel` / `invalid_version`.
- `DELETE` is advertised in the `Allow` header for both 4-segment and
  5-segment release routes (the 5-segment route also allows `GET`/`PATCH`).

### 5.12 Unreferenced installer sweep

`POST /api/v1/admin/products/{product}/sweep` — JSON `{"dryRun":bool}`. Like
cleanup, an empty body, `{}`, or a missing/null `dryRun` defaults to
**`dryRun=true`** (preview only); explicit `{"dryRun":false}` executes deletion,
and non-object JSON bodies or non-boolean `dryRun` values return `400
invalid_request` (JSON Content-Type rules apply when a body is sent). Scans
channel-isolated directories
`files/<product>/<platform>/<channel>/<version>/` (valid channel names only)
and selects those whose `(channel, version)` has no valid version manifest
and is not referenced by any channel's `latest.json` or any remaining manifest
asset URL (for example orphaned uploads or directories left after a corrupt
manifest). Legacy shared-layout directories
`files/<product>/<platform>/<version>/` and unknown entries are never listed
or deleted. Returns:

```json
{
  "dryRun": false,
  "candidates": [{"platform":"mac","channel":"stable","version":"6.4.0","bytes":12345}],
  "deleted": [{"platform":"mac","channel":"stable","version":"6.4.0","bytes":12345}],
  "freedBytes": 12345
}
```

- Valid channel/version manifests and versions referenced by any `latest.json`
  or remaining manifest are always kept; sweep candidates include `channel`.
- Symbolic links (version directories or entries inside them) are never
  followed or deleted; such candidates are skipped with a warning.
- `dryRun=true` (default for empty/`{}`/missing `dryRun`) lists candidates
  without modifying anything. Actual runs (explicit `{"dryRun":false}` only)
  delete candidates under the product lock, log the freed bytes and rebuild
  landing/history indexes.
- Only `files/` installer directories are swept; `profiles/`, icons,
  `latest.json`, `manifests/` and staged uploads in `tmp/` are not removed by
  this endpoint.

### 5.13 Usage analytics

`GET /api/v1/admin/products/{product}/analytics?days=30` — management
authentication (session cookie or admin Bearer token), `Cache-Control:
no-store`. `days` must be an integer 1–365 (default 30; invalid → `400
invalid_days`). Unknown product → `404 product_not_found`; malformed product
ID → `400 invalid_product`.

Response (top-level fields are stable; missing values are `0` / `null` / empty
arrays and maps, and no analytics data at all still returns the complete
zero-value structure with `telemetry.lastHeartbeatAt = null`):

```json
{
  "product": "mytoken",
  "generatedAt": "2026-06-15T04:00:00Z",
  "days": 30,
  "latestVersions": {"mac": "6.6.0", "android": "7.0.0"},
  "sampleNote": "活跃/版本/留存数据仅来自开启匿名使用统计的设备样本；下载与检查为服务端请求计数",
  "totals": {
    "activeInstalls": {"1d": 5, "7d": 5, "30d": 5},
    "stickinessDauMau": 1.0,
    "knownInstalls": 6,
    "newInstalls": 4,
    "returningInstalls": 1,
    "inactiveInstalls30d": 1,
    "updates": 3,
    "downloads": 2,
    "checks": 4,
    "updatesPerActive": 0.6
  },
  "daily": [{"date": "2026-06-15", "active": 5, "byPlatform": {"mac": 4, "android": 1},
             "newInstalls": 0, "updates": 0, "downloads": 1, "checks": 4}],
  "platforms": [{"platform": "mac", "activeInstalls": 4, "share": 0.8}],
  "segments": {
    "archs": [{"platform": "mac", "arch": "arm64", "installs": 3, "share": 0.75}],
    "osVersions": [{"platform": "mac", "osVersion": "26.1", "installs": 4, "share": 1}],
    "locales": [{"locale": "zh-CN", "installs": 3, "share": 0.6}]
  },
  "versionDistribution": [{"version": "6.6.0", "platform": "mac", "installs": 3,
                           "share": 0.75, "isLatest": true, "outdated": false}],
  "adoption": [{"version": "6.6.0", "platform": "mac",
                "publishedAt": "2026-06-05T02:00:00Z", "daysSinceRelease": 10,
                "installs": 3, "shareOfActive": 0.75, "share24h": 1, "share7d": 1,
                "dailyInstalls": [{"date": "2026-06-05", "installs": 3, "share": 1}]}],
  "stale": [{"version": "6.5.8", "platform": "mac", "installs": 1, "share": 0.25,
             "versionsBehind": 1, "releasedAt": "2026-05-10T02:00:00Z",
             "daysSinceRelease": 36}],
  "updateEvents": [{"from": "6.5.8", "to": "6.6.0", "platform": "mac", "count": 2}],
  "updateFrequency": [{"date": "2026-06-15", "updates": 0, "updatesPerActive": 0}],
  "releaseAdoption": {"p50Hours": 2, "p75Hours": 26, "p90Hours": 26},
  "updateFunnel": {"checks": 4, "downloads": 2, "updatedDevices": 3,
                   "firstLaunchNewVersion": 1},
  "retention": {
    "cohorts": [{"cohortDate": "2026-06-01", "newInstalls": 1,
                 "d1": {"eligible": 1, "retained": 1, "rate": 1},
                 "d7": {"eligible": 1, "retained": 1, "rate": 1},
                 "d14": {"eligible": 1, "retained": 1, "rate": 1},
                 "d30": {"eligible": 0, "retained": 0, "rate": 0}}],
    "d1Rate": 0.75, "d7Rate": 0.66, "d14Rate": 0.5, "d30Rate": 0
  },
  "downloads": [{"version": "6.6.0", "platform": "mac",
                 "filename": "MyToken-6.6.0-arm64.dmg", "count": 2,
                 "web": 1, "app": 1, "lastDownloadedAt": "2026-06-15T02:00:00Z"}],
  "checks": [{"version": "6.6.0", "platform": "mac", "count": 1}],
  "telemetry": {"installsKnown": 6, "lastHeartbeatAt": "2026-06-15T04:00:00Z"}
}
```

**Windowed loading (performance):** `ComputeAnalytics` computes the exact set
of daily files that can affect the response: the query window, the fixed last
30 calendar days used by `totals.activeInstalls` (`1d`/`7d`/`30d` are
independent of `days`), and each stable release's adoption range from its
publish day (clamped to the 400-day retention start) through today. Only daily
files in `[earliest needed date, today]` (UTC+8 `YYYY-MM-DD`) are stat/read/
parsed; older or future daily files outside that union are skipped without
read/parse/query-time oversized quarantine (startup cleanup still scans and
quarantines all retained daily files). In-range corrupt/mismatched files are
logged and skipped as before; in-range oversized files are quarantined as
described in section 6.1. Every response field and value is unchanged
(including adoption clamping and the complete zero-value empty state).
`ComputeAnalytics` still flushes pending batched writes before taking the
business per-product lock.

Definitions (all day boundaries are **UTC+8**; the query window is the last
`days` calendar days including today, ordered ascending in `daily` and
`updateFrequency`):

- `latestVersions`: each platform's **stable** channel `latest.json` version.
  Version lists (`adoption`, `stale.versionsBehind`, release times) come from
  the stable channel's `versions/` manifests using the existing semver
  comparison.
- `totals.activeInstalls`: `1d` = today, `7d` / `30d` = union of active
  install keys over the last 7 / 30 calendar days ending today (independent of
  `days`); `stickinessDauMau = 1d / 30d` (0 when 30d is 0).
  `newInstalls` = devices whose `firstSeen` falls in the query window;
  `returningInstalls` = window-active devices whose `firstSeen` is before the
  window start; `inactiveInstalls30d` = known installs with `lastSeen` older
  than 30×24h (approximation); `updatesPerActive = updates / window-active`.
- `daily`: one entry per day in the window. `active` is distinct active
  install keys; `byPlatform` always carries `mac` and `android` (other observed
  platforms are added); `newInstalls`, `updates`, `downloads`, `checks` are
  day totals.
- `platforms` / `versionDistribution` / `segments`: window-active devices
  grouped by their current install record. `share` is over total window-active
  for `platforms` and `locales`, and over that platform's window-active count
  for `archs`, `osVersions`, `versionDistribution` and `stale`.
  `versionDistribution.isLatest` is true only for the exact `latestVersions`
  version; `outdated` is true only when `latestVersions` exists and the
  version is semantically lower (`CompareVersions(version, latest) < 0`), so
  versions ahead of latest (e.g. preview/future builds) are neither latest nor
  outdated. Empty `osVersion`/`locale` values are omitted from segments.
- `adoption`: one entry per stable version manifest and platform, ordered
  platform (mac, android, others) then semver descending. `daysSinceRelease`
  is the UTC+8 calendar-day difference from `publishedAt` to today;
  `dailyInstalls` spans the publish day (clamped to the 400-day retention
  bound) through today with each day's active devices on that version and
  share of that platform's active devices; `installs` / `shareOfActive` are
  the latest day's (today) count and platform share; `share24h` / `share7d`
  are the D+1 / D+7 day snapshot shares (0 when that day has not occurred or
  has no data).
- `stale`: window-active devices whose `lastVersion` is below the platform's
  `latestVersions`; `versionsBehind` counts stable versions strictly newer
  than the device version up to and including latest (minimum 1);
  `releasedAt` is the device version's manifest `publishedAt` (empty if the
  manifest is no longer retained).
- `updateEvents`: window update events aggregated by `(from, to, platform)`,
  count descending. `updateFrequency`: per-day update count and updates per
  active device that day.
- `releaseAdoption`: percentiles (nearest-rank) of `event.at −
  targetVersion.publishedAt` in hours over window update events whose target
  version has a manifest; `null` when no event matches.
- `updateFunnel`: `checks` / `downloads` are server-side request counts in the
  window; `updatedDevices` is the number of distinct install keys with a
  version-migration event in the window; `firstLaunchNewVersion` counts new
  installs in the window whose `firstVersion` equals the platform's latest
  version. These have different denominators and must not be divided directly.
- `retention`: cohorts are `firstSeen` UTC+8 dates within the window that have
  new installs. For D1/D7/D14/D30, `eligible` is the cohort size when today ≥
  cohort date + N days (otherwise 0); `retained` is the number of cohort
  devices active on that exact cohort+N day; `rate = retained / eligible` (0
  when eligible is 0). Aggregate `d*Rate` are summed retained / summed
  eligible across cohorts. (`d14` / `d14Rate` are additive fields alongside
  the D1/D7/D30 contract.)
- `downloads`: window download counts aggregated by `(version, platform,
  filename)` with `web` (same-origin `Referer`) vs `app` (missing or
  cross-origin `Referer`) split and the latest counted download timestamp.
  `checks`: window update-check counts by `(version, platform)`; a
  `User-Agent` containing `MyToken/<semver>` or `<product>/<semver>` (token
  case-insensitive, valid bounded semver) records that version when it is a
  published manifest version for the product/platform or within a bounded
  observed whitelist (64 versions/platform), otherwise `unknown`; non-matching
  or invalid User-Agents record `unknown`. The observed whitelist is
  first-come-first-served: the first 64 arbitrary valid semver versions per
  platform seen on checks (including versions never published by the product)
  occupy it until restart; already-published manifest versions always pass
  separately via the published-version scan. Per-day `Checks` keys are capped at
  `DIST_ANALYTICS_MAX_CHECK_KEYS` (256; excess new keys fold into
  `platform/unknown`, evicting one existing key if the unknown bucket is
  absent); `Downloads` keys are capped at
  `DIST_ANALYTICS_MAX_DOWNLOAD_KEYS` (512; excess new keys are dropped).
- `telemetry`: `installsKnown` = retained install records (365 days);
  `lastHeartbeatAt` = latest `lastSeen` or `null`.

**Privacy and data retention**: telemetry is anonymous and aggregate-only. The
server stores `installKey = hex(sha256(installId))[:32]`; plaintext `installId`,
IP addresses and `User-Agent` values are never written to disk. Client IPs and
fingerprints exist only in memory as SHA-256 hashes: rate-limit keys (1-minute
window; telemetry per-IP hashed key plus a global counter), and
download/check dedupe TTL 10 minutes keyed by `(IP, path, source)` for
downloads and `(IP, path)` for checks (User-Agent is deliberately excluded so
rotating UA cannot bypass dedupe or amplify writes/counts). Install records
expire when `lastSeen` is older than 365 days (pruned at startup and on
batched flush/snapshot); daily aggregates older than the 400-day retention
window (UTC+8, including today) are removed at startup. The management API
returns only aggregated/count data, never install keys. `sampleNote` reminds
viewers that active/version/retention metrics are an opt-in device sample,
while download/check counters are server-side request counts.

**Analytics write-path hardening (H-01/H-02)**: analytics writes are applied
in memory under a dedicated analytics lock and batched flush lock (never the
business per-product lock used by publish/rollback/admin/cleanup), then
flushed as atomic file replacements. `POST /api/v1/telemetry` and the Go
static download/check counters only mutate bounded in-memory state; a flush is
triggered every `DIST_ANALYTICS_FLUSH_INTERVAL` (default `10s`) or early after
`DIST_ANALYTICS_FLUSH_BATCH` (default `256`) dirty operations. Each flush writes
each dirty file once (same-file updates coalesced into one atomic write);
`SIGINT`/`SIGTERM` and `Service.Close` flush all pending data, and the admin
analytics REST query flushes the product's pending state before reading so
queries always observe accepted heartbeats/counters. An abrupt crash/restart
can lose at most one flush window (default ≤ 10s) of recent analytics updates.
Per-install heartbeat debounce (`DIST_ANALYTICS_DEBOUNCE`, default `30s`,
accepted range `5s`–`10m`, 30–60s recommended) makes repeated identical
heartbeats (same install/platform/arch/osVersion/locale/version and UTC+8 day)
a complete no-op within the window: no write is scheduled and `lastSeen` is
**not** updated; only after the window elapses is `lastSeen` refreshed. This
requires the day's `Active[installKey]` entry to still exist: if Active was
evicted/trimmed at its cap, the same heartbeat no longer hits debounce and is
accepted again (re-adding/refreshing Active and dirtying files).
Cross-day boundaries, version changes, platform/metadata changes and new
installs are never debounced, and Active membership/update events stay correct.
`Updates` events are coalesced by (same installKey, from, to, platform) within
10 minutes and capped at 4 per install per day and `DIST_ANALYTICS_MAX_UPDATES`
(2000) per day. Hard caps: `DIST_ANALYTICS_MAX_INSTALLS` (20000) per product
installs map evicts the oldest `lastSeen` entries on overflow;
`DIST_ANALYTICS_MAX_ACTIVE` (20000) per-day Active map is LRU (most recently
seen active entry moved to back) while the process is running, and after a
restart/load or trimmed-write convergence rebuilds order from ascending
lexicographic keys, so full-cap eviction falls back to the lexicographically
smallest key; check/download key caps as above;
`DIST_ANALYTICS_MAX_FILE_BYTES` (16 MiB) trims entries/events if an encoded file
would still exceed the cap. File-size trimming order: installs drop oldest
`lastSeen` first; daily `Updates` drop from the head (oldest first, keeping the
newest events); `Active`/`Downloads`/`Checks` have no per-key timestamp and are
dropped in ascending lexicographic key order (largest keys kept); the trimmed
state is written back to in-memory state after a trimmed flush so queries and
later flushes match disk. Legacy/preseeded files above caps are trimmed on
first load and at startup cleanup and marked dirty for rewrite; startup
cleanup also rewrites retained documents whose re-encoded size exceeds
`DIST_ANALYTICS_MAX_FILE_BYTES` even when entry caps are satisfied. An on-disk
file larger than `DIST_ANALYTICS_MAX_FILE_BYTES` is moved aside to a unique
`<file>.oversized.<YYYYMMDDTHHMMSSZ>` quarantine file (numeric suffix avoids
overwriting earlier backups; excluded from the 400-day cleanup; throttled WARN
with product/kind/date/size/quarantine file, no IP/UA/installId) and that file
starts from an empty state; if the rename fails the oversized file is left in
place unparsed and a later bounded flush overwrites it. Achieved limits emit
throttled WARN logs with bounded metadata only (`product`, `date`, `platform`,
`limit`, `max_bytes`, `remaining`, `endpoint`, `limit_per_minute`, `kind`,
`size`, `error`; no plaintext IP/UA/installId).
The accepted trade-off is the debounce no-op (ignored heartbeats do not refresh
`lastSeen` until the window elapses),
coalesced/dropped update events above caps, bounded trim loss, and loss of at
most one flush window on crash; device/version/active semantics are otherwise
unchanged and the JSON schema remains `schemaVersion: 1` with the same fields
(`DownloadLastAt` remains optional), so old and new binaries read each other's
files. New `DIST_ANALYTICS_*` env overrides are validated at startup: flush
interval `1s`–`5m`, debounce `5s`–`10m`, flush batch `1`–`100000`, cap limits
`1`–`1000000` (key caps `1`–`100000`), max file bytes `1024`–`1073741824`;
out-of-range or malformed values fail configuration load. Rollback/debug
switches: `DIST_ANALYTICS_SYNC_WRITES=true` flushes each
accepted event/count immediately (still debounced/normalized/capped) and
`DIST_ANALYTICS_COUNTS_ENABLED=false` disables Go-side download/check counters
(public static reads and telemetry remain available); defaults are the
hardened batched path.

## 6. Publish API

`POST /api/v1/publish` — `Content-Type: multipart/form-data`, Bearer auth.

Multipart parts (order-independent; `manifest` must appear exactly once):

| Part | Description |
| --- | --- |
| `manifest` | JSON object described below (max 1 MiB) |
| `asset-0` … `asset-N` | Installer file streams, matching `manifest.assets` by index |
| `historical` | Optional form field `true`/`false` — do not move `latest.json` |
| `allowReplace` | Optional form field `true`/`false` — allow replacing an existing version with different content |

`historical` and `allowReplace` may also be set as boolean fields inside the
`manifest` JSON; the form field and manifest field are OR-ed.

Manifest JSON (unknown fields and trailing data are rejected):

```json
{
  "product": "mytoken",
  "platform": "mac",
  "channel": "stable",
  "version": "6.5.8",
  "versionCode": 0,
  "notes": "release notes",
  "mandatory": false,
  "minSupportedVersion": null,
  "releasePageURL": "https://github.com/dick86114/MyToken/releases/tag/v6.5.8",
  "assets": [
    {
      "arch": "arm64",
      "filename": "MyToken-6.5.8-arm64.dmg",
      "displayName": "macOS · Apple Silicon (arm64)",
      "sha256": "<64 hex>",
      "size": 12345678
    }
  ]
}
```

- `channel` defaults to `stable`; `arch` defaults to `universal` for android;
  `versionCode` is required (> 0) for android; `size` is optional per asset
  (when omitted the server records the actual uploaded size; when provided it
  must match the upload); `sha256` is required and must match the upload
  (uppercase hex is accepted and normalised to lowercase).
- Limits: total request body ≤ 1 GiB (`DIST_MAX_BODY_BYTES`), each file
  ≤ 512 MiB (`DIST_MAX_FILE_BYTES`), ≤ 8 assets per version, manifest ≤ 1 MiB,
  notes ≤ 100,000 bytes, upload read deadline 10 minutes
  (`DIST_UPLOAD_TIMEOUT`).

Processing semantics:

1. Authenticate, then stream each asset to `<data>/tmp` while computing SHA-256
   and size (never buffered in memory). Any error removes all temp files.
2. Validate manifest fields, cross-product ownership, and verify declared
   `sha256`/`size` against the uploaded bytes.
3. Under a per-product lock:
   - If `versions/<version>.json` does not exist (for this channel): move temp
     files into `files/<product>/<platform>/<channel>/<version>/<filename>`,
     write the version manifest with channel-isolated asset URLs, and (unless
     `historical=true`) atomically replace `latest.json`.
   - If it exists and the semantic content is identical (metadata plus asset
     `arch`/`filename`/`sha256`/`size`, ignoring `publishedAt` and derived
     URLs): **idempotent success** `200`; original `publishedAt` is preserved,
     missing files are repaired, and `latest.json` is refreshed unless
     `historical=true`.
   - If it exists with different content and `allowReplace` is not set:
     `409 version_conflict`, nothing is modified.
   - If `allowReplace` is set: this channel's files are overwritten, the
     version manifest is rewritten with a new `publishedAt`, and `latest.json`
     is refreshed unless `historical=true`. To preserve the invariant that
     every `latest.json` matches the bytes on disk:
     - `historical=true` + `allowReplace=true` targeting a version currently
       referenced by **this same channel's** `latest.json` is rejected with
       `409 latest_version_conflict`; nothing is modified. Publish without
       `historical=true` on that channel (so `latest.json` is updated
       atomically) or roll back first. Another channel's `latest.json` never
       blocks this channel because files are isolated per channel.
     - A non-historical publish on the same channel is allowed: it atomically
       updates that channel's `latest.json` together with the files.
     - Replacing a version that no latest pointer in this channel references
       (e.g. an older historical version) is allowed with `historical=true` +
       `allowReplace`.
     - A replacement whose content is identical to what the referencing
       `latest.json` already declares is allowed (no byte change).
   - Pre-existing files are checked only in the target channel directory
     `files/<product>/<platform>/<channel>/<version>/`; a differing file there
     yields `409 file_conflict` unless `allowReplace` applies. Other channels'
     same-version files never conflict.
   - Legacy releases: when the existing same-channel manifest still uses the
     legacy shared URL (and its file lives under
     `files/<product>/<platform>/<version>/`), an idempotent republish or an
     `allowReplace` republish writes the new channel-isolated file and updates
     the manifest (and latest) to channel-isolated URLs, while the legacy file
     remains untouched and its old URL keeps returning `200`. Publishing the
     same version to a *different* channel never modifies legacy files or
     manifests.
4. Regenerate `public/p/<product>/index.html` atomically.
5. Respond `201` (created or replaced) or `200` (idempotent no-op):

```json
{
  "product": "mytoken",
  "platform": "mac",
  "channel": "stable",
  "version": "6.5.8",
  "manifestURL": "https://download.example.com/manifests/mytoken/mac/stable/latest.json",
  "versionManifestURL": "https://download.example.com/manifests/mytoken/mac/stable/versions/6.5.8.json",
  "landingURL": "https://download.example.com/p/mytoken/",
  "assets": [
    {
      "arch": "arm64",
      "filename": "MyToken-6.5.8-arm64.dmg",
      "url": "https://download.example.com/files/mytoken/mac/stable/6.5.8/MyToken-6.5.8-arm64.dmg",
      "sha256": "<64 hex>",
      "size": 12345678
    }
  ]
}
```

For `historical=true`, `manifestURL` points at `versions/<version>.json` because
`latest.json` is intentionally left untouched. `versionManifestURL` is always
the version manifest URL.

Invariant: after every successful publish or rollback, every `latest.json` and
the channel-isolated files under `files/...` it points at have matching
`sha256`/`size` values (legacy manifests continue to point at immutable legacy
files). `historical=true` never moves `latest.json`, so it cannot change the
content of a version that channel's `latest.json` references; such a request
returns `409 latest_version_conflict` before any file or pointer is modified.

### 6.1 Anonymous usage telemetry (public)

`POST /api/v1/telemetry` — public JSON endpoint (no auth), `Content-Type:
application/json`, body ≤ **4 KiB** (`413 payload_too_large` above), response
`204 No Content` with `Cache-Control: no-store`. When access goes through the
OpenResty template, bodies 4–8 KiB still reach Go and get the JSON 413, while
bodies > 8 KiB (`client_max_body_size 8k`) and nginx telemetry `limit_req`
bursts return nginx HTML 413/429 pages with the API-class security headers and
no `Cache-Control` header (no `no-store`), without JSON error body or
`Retry-After`; Go's JSON 413 and JSON
`429 rate_limited` + `Retry-After` apply when the request reaches Go.

```json
{"schemaVersion":1,"product":"mytoken","platform":"mac",
 "installId":"11111111-1111-4111-8111-111111111111","appVersion":"6.6.0",
 "versionCode":0,"arch":"arm64","osVersion":"26.1","locale":"zh-CN"}
```

Validation (invalid → `400`; unknown fields are ignored):

**Product enumeration policy (intentional):** a malformed product ID returns
`400 invalid_product`, while a syntactically valid but unconfigured product
returns `404 product_not_found`; the distinction is kept and documented because
product IDs are public configuration names. The per-IP 120/min + global
6000/min limiter (and body-size/Content-Type checks) order is unchanged. The
telemetry route is exact-match `POST /api/v1/telemetry`; `/api/v1/telemetry/`
is an unknown `404` response.

| Field | Rule |
| --- | --- |
| `schemaVersion` | must equal `1` |
| `product` | valid product ID and effective (env ∪ registry); malformed → `400 invalid_product`, unknown → `404 product_not_found` |
| `platform` | `^[a-z0-9][a-z0-9_-]{0,31}$` (mac/android are the primary dashboard platforms; other valid platform IDs are accepted) |
| `installId` | UUID or 16–64 characters of `[A-Za-z0-9_-]`; stored only as `installKey = hex(sha256(installId))[:32]` |
| `appVersion` | semver per `/manifests/...` rules, including `-preview.N` prereleases |
| `versionCode` | non-negative integer (may be sent as a JSON number or numeric string); defaults to 0 |
| `arch` | mac: `arm64` or `x86_64`; android/other: `^[A-Za-z0-9_-]{1,32}$` (e.g. `arm64-v8a`, `armeabi-v7a`, `x86`, `x86_64`, `universal`) |
| `osVersion`, `locale` | optional strings ≤ 32 characters; control characters rejected (trimmed or omitted = empty) |

- **In-memory rate limits**: per-IP sliding window 120 requests/minute plus a
  global fixed-window ceiling of 6000 requests/minute across all clients; over
  either limit → `429 rate_limited` with `Retry-After` (seconds) and
  `Cache-Control: no-store`. Per-IP limiter keys are SHA-256 hashes of the
  client IP (no plaintext IP stored); the global limiter stores only a counter
  and window start.
- A successful heartbeat updates the in-memory analytics state for
  `<DataDir>/analytics/installs/<product>.json` and sets
  `active[installKey] = appVersion` in the UTC+8 daily file; writes are
  coalesced and flushed in batches (see section 5.13 write-path hardening,
  default 10s / 256 ops, graceful shutdown flush, query flush; at most one
  flush window can be lost on crash). Repeated identical heartbeats
  (same install/platform/arch/osVersion/locale/version and UTC+8 day) within
  `DIST_ANALYTICS_DEBOUNCE` (default 30s; accepted range 5s–10m, 30–60s
  recommended) are ignored completely and do **not** update `lastSeen` or dirty
  files; once the window elapses `lastSeen` refreshes. Debounce also requires
  the day's Active entry for that install to still exist: if Active was
  evicted/trimmed at cap, the same heartbeat is accepted again (may re-add/
  refresh Active and dirty files). Cross-day/version/
  platform/metadata changes and new installs always apply. If the same install key
  already has a different `lastVersion`, an update event
  `{from,to,platform,arch,at,versionCode?,installKey}` (hashed key) is
  appended, subject to 10-minute same-transition coalescing, 4 events/install/
  day and `DIST_ANALYTICS_MAX_UPDATES` (2000)/day (excess events are dropped
  with throttled WARN logs). Installs map overflow evicts the oldest `lastSeen`
  entries at `DIST_ANALYTICS_MAX_INSTALLS` (20000); daily Active map overflow is
  LRU at `DIST_ANALYTICS_MAX_ACTIVE` (20000) while running (ascending
  lexicographic key fallback after restart/load or trimmed-write convergence);
  legacy files over caps trim on first
  load/startup cleanup and rewrite; a `DIST_ANALYTICS_MAX_FILE_BYTES` (16 MiB)
  safety net trims entries (oldest updates first, keeping newest; map keys
  without timestamps in ascending lexicographic order) and writes the trimmed
  state back to memory; on-disk files above the byte cap are moved aside to a
  unique `<file>.oversized.<YYYYMMDDTHHMMSSZ>` quarantine name (reserved
  atomically with `O_CREATE|O_EXCL`, numeric suffix avoids overwriting earlier
  backups; quarantined files are excluded from the 400-day cleanup and stay
  for operator inspection) and start empty. If the rename fails the oversized
  file is left in place unparsed (bounded memory) and a later bounded flush
  overwrites it atomically; a path that vanished concurrently is not reported
  as a rename failure; if a raced valid small replacement was moved, it is
  restored with no-replace `os.Link`+remove semantics so a newer concurrent
  write at the live path is never overwritten; restore depends on a
  same-directory hard link, so filesystems without hard-link support
  (FAT/exFAT/SMB/FUSE etc. returning EPERM/ENOTSUP) log the error and keep the
  valid small file at the `.oversized` quarantine name for manual recovery
  while the live path starts absent/empty until the next flush; throttled WARN
  logs state this explicitly. Unknown fields are still ignored and invalid
  inputs still return the same 400/404/413 statuses.
- The request body is bounded by the entry default per-request read deadline
  (`DIST_SMALL_BODY_READ_TIMEOUT`, default 15s, range 1s–5m) set for every
  body-bearing request before routing (including telemetry wrong-CT 415 and
  rate-limit 429 early returns; multipart uploads override it with
  `DIST_UPLOAD_TIMEOUT`; the login JSON body read keeps its exact 5 s deadline
  only after entering `readJSONBodyWithTimeout`, including oversized 413,
  while earlier returns such as wrong Content-Type 415 use the entry default).
  A stalled keep-alive body read gets `400 invalid_request` (`request body read
  timed out`). On early-return paths, when the declared body was not sent or
  was stopped, the drain deadline expires so the response is sent with
  `Connection: close`; if the complete body was sent, the response is
  immediate and keep-alive stays reusable. Exception: multipart upload error
  paths (upload content-type 415, admin publish content-length 413, malformed
  multipart, etc.) abort immediately with `Connection: close` even when the
  body was fully sent, so they are not reusable. Successful JSON reads clear
  the deadline; successful multipart reads keep a short drain deadline
  (extra/epilogue bytes and post-boundary required-field failures time out and
  close); upload errors before body completion expire the deadline immediately
  with `Connection: close`. Oversized JSON bodies keep the same fixed
  `413 payload_too_large` body/error code with the shared ~100ms and 256 KiB
  oversize-drain budget: complete-within-budget bodies return immediate 413
  and keep-alive reusable; complete bodies over 256 KiB get immediate 413 with
  `Connection: close`; clients that stop after crossing the limit abort
  promptly (immediately when remaining declared bytes exceed 256 KiB, else
  after ~100ms). Keep `DIST_SMALL_BODY_READ_TIMEOUT` ≤ the corresponding
  location's `proxy_read_timeout` (login/telemetry 30s, `/api/` 180s) or raise
  the proxy timeouts together, otherwise nginx may return 504 before Go's
  deadline.
- Logs record only `product`, `platform` and `version` (the request log omits
  the client address only for successful exact `/api/v1/telemetry` 204
  responses and successful 200/206/304 static reads; telemetry error responses
  and `/api/v1/telemetry/` unknown 404 keep the hashed `client`); the plaintext
  `installId`, IP and User-Agent are never written to disk or included in
  limit warnings. Analytics write failures are logged and never fail the 204
  response.

**Server-side download & update-check counters** (only when Go serves the
static paths, i.e. `DIST_SERVE_STATIC=true`; required for whole-host Go
production and local dev, see section 12):

- Downloads: successful `GET` of either the legacy path
  `/files/<product>/<platform>/<version>/<filename>` (4 segments after
  `files/`) or the channel-isolated path
  `/files/<product>/<platform>/<channel>/<version>/<filename>` (5 segments
  with a valid channel) increments
  `downloads["<platform>/<version>/<filename>/<source>"]` in the day's file.
  The channel segment is intentionally omitted from the key so legacy and new
  URLs for the same platform/version/filename aggregate under one key and
  existing analytics data remains compatible. Only responses actually served as `200` without a `Range` header
  are counted; `HEAD`, requests with a `Range` header (resume/partial,
  including `206 Partial Content`), conditional `304 Not Modified`, `416` and
  all other non-2xx/304 responses are not counted (the counter runs only after
  the final response status is determined; the server retains a defensive
  `206` status branch, but Range requests never attach the counter hook). `source` is `web` when `Referer` is
  same-origin with the distribution site (configured `DIST_BASE_URL` or the
  request origin), otherwise `app`. Fingerprint `sha256(IP + path + source)`
  (User-Agent excluded) is deduplicated in memory for 10 minutes, so rotating
  UA cannot bypass dedupe or amplify counts/writes. Per-day `Downloads` keys
  are capped at `DIST_ANALYTICS_MAX_DOWNLOAD_KEYS` (512); new keys beyond the
  cap are dropped (existing keys still increment) with a throttled WARN.
- Update checks: successful `GET
  /manifests/<product>/<platform>/<channel>/latest.json` increments
  `checks["<platform>/<version>"]`; a `User-Agent` with `MyToken/<semver>` or
  `<product>/<semver>` (token case-insensitive, valid semver ≤ 64 chars;
  User-Agent strings longer than 512 bytes are treated as `unknown` before
  regex/whitelist work)
  records that version when it is a published manifest version for the
  product/platform (any channel) or within the bounded observed whitelist
  (first 64 arbitrary valid semver versions per platform seen on checks,
  first-come-first-served; published versions always pass separately),
  anything else records `unknown`. Only `200` responses are counted; `HEAD`,
  Range requests (including `206`; Range never attaches the counter hook),
  conditional `304 Not Modified`, `416` and all other non-success responses
  are not counted. Fingerprint `sha256(IP + path)`
  (User-Agent excluded) is deduplicated in memory for 10 minutes. Per-IP and
  global counter rate limits and the fingerprint dedupe run before
  `User-Agent` parsing, so rejected/throttled/deduplicated update-check
  requests perform no UA regex/whitelist work. Per-day
  `Checks` keys are capped at `DIST_ANALYTICS_MAX_CHECK_KEYS` (256); excess
  new keys fold into `platform/unknown` (evicting one existing key if the
  unknown bucket is absent).
- **Counter-side rate limits and degradation (two layers):** Go limits each of
  download/check counting to 120 requests/minute/IP (sliding window, hashed IP
  key) plus a global fixed-window ceiling of 6000/minute. Over either Go limit
  the **count is skipped** with a throttled WARN log; the file/manifest is
  still served normally (GET 200, Range 206, conditional 304 and HEAD are
  unaffected). Go’s static count layer never rejects a read. Download/check
  counters are batched/flushed in memory exactly like telemetry (section 5.13):
  write failures are logged only, and file responses, update checks, downloads,
  publish and cleanup are never affected. `DIST_ANALYTICS_COUNTS_ENABLED=false`
  disables Go-side download/check counters while still serving all static paths
  and telemetry. Separately, the OpenResty template adds an **edge layer**:
  static `limit_req` (`appdist_static_read`, shared per-client-IP bucket 20r/s
  with bursts 60/120; also available on the whole-host Go catch-all) and server
  `limit_conn appdist_public_conn 50` concurrent connections (default status
  **503**; counts connections, HTTP/2 streams share a connection). Over an
  edge limit nginx itself returns **429/503 HTML** (no JSON error body or
  `Retry-After`) and the request does not reach Go. Edge error cache/security
  headers follow the matched template location: `/files/` and icon regex use
  the status-gated cache map, so their 403/404/429/503 errors get
  `Cache-Control: no-store` (`/files/`: API-class security headers; icon:
  landing-class); `/manifests/` and `/p/` static blocks keep
  `Cache-Control: no-cache` on errors with API-class vs landing-class security
  headers; API proxy edge errors (e.g. telemetry/login 429/413/503) carry the
  location's API/admin-class security headers and no `Cache-Control` header.
  Option ① static-alias deployments rely on this edge layer for read
  protection; for whole-host Go (option ②) the edge catch-all `limit_req` is
  optional defense in depth alongside Go’s count-side limits. Tune for
  NAT/CGNAT/office shared IPs, parallel Range downloaders (each Range request
  consumes a slot) and CDN/WAF fronting without nginx
  `set_real_ip_from`/`real_ip_header` (otherwise all users share the CDN origin
  IP bucket and 50-connection budget); see deploy/README.md section 4.1.8
  item 9. Because fingerprints and limiter keys are in-memory hashes only and
  expire (10 minutes / 1 minute), no plaintext IP/UA is persisted. When
  `DIST_SERVE_STATIC=false` (option ①: OpenResty serves static paths directly),
  Go does not see these requests and cannot count them; this build does not add
  OpenResty log-based counting. Whole-host Go production must set
  `DIST_SERVE_STATIC=true` so Go sees these paths.

## 7. Rollback API

`POST /api/v1/rollback` — `Content-Type: application/json` (charset allowed),
Bearer auth. The small JSON body (≤ 64 KiB) is read with the per-request
`DIST_SMALL_BODY_READ_TIMEOUT` deadline (default 15s), cleared only after a
successful complete read; auth/content-type failures before the body is read
are still bounded by the same deadline set at the HTTP entry point. Stalled or
aborted reads return `400 invalid_request` with fixed text (`request body read
timed out` / `failed to read request body`), never raw network errors/addresses.

```json
{"product":"mytoken","platform":"mac","channel":"stable","version":"6.5.7"}
```

- `channel` defaults to `stable`.
- Requires `manifests/<product>/<platform>/<channel>/versions/<version>.json`
  to exist (otherwise `404 version_not_found`).
- Atomically copies that manifest to `latest.json` and regenerates the landing
  page.
- Returns `200` with the full manifest JSON that is now latest.

## 8. Health API

`GET /api/v1/health` (HEAD also allowed) → `200`:

```json
{"status":"ok"}
```

No other information is exposed. Other methods return `405`.

## 9. Error responses

Go API errors return JSON:

```json
{"error":"invalid_filename","message":"assets[0].filename: ..."}
```

When requests pass through the OpenResty template, nginx-generated edge errors
are HTML instead of this JSON contract: the telemetry exact location returns
nginx HTML `413` for bodies > 8 KiB (4–8 KiB bodies still reach Go for JSON
413) and HTML `429` when its `limit_req` trips; `limit_conn` returns HTML
`503`; static edge `limit_req` returns HTML `429`. Those edge pages carry the
matched location's `add_header ... always` security headers; cache headers
follow the location (`/files/` and icon errors get `Cache-Control: no-store`
via the status map; `/manifests/` and `/p/` keep `no-cache`; API proxy edge
errors have no `Cache-Control`), and they have no JSON error body or
`Retry-After`.

| HTTP | `error` codes | Meaning |
| --- | --- | --- |
| 400 | `invalid_manifest`, `invalid_request`, `invalid_product`, `invalid_platform`, `invalid_channel`, `invalid_version`, `invalid_version_code`, `invalid_notes`, `invalid_min_supported_version`, `invalid_release_page_url`, `invalid_assets`, `too_many_assets`, `invalid_arch`, `invalid_filename`, `invalid_sha256`, `invalid_size`, `duplicate_arch`, `duplicate_filename`, `checksum_mismatch`, `size_mismatch`, `missing_manifest`, `duplicate_manifest`, `missing_asset`, `unexpected_asset`, `duplicate_asset`, `invalid_asset_field`, `empty_asset`, `unexpected_field`, `invalid_field`, `malformed_multipart`; admin: `invalid_name`, `invalid_tagline`, `invalid_website_url`, `invalid_releases_url`, `invalid_display_name`, `invalid_icon`, `invalid_image`, `unsupported_icon_type`, `empty_icon`, `invalid_retention`, `missing_asset`, `empty_asset`, `duplicate_asset`, `invalid_days`; telemetry: `invalid_install_id`, `invalid_app_version`, `invalid_os_version`, `invalid_locale` | Validation / integrity / malformed upload |
| 401 | `unauthorized`, `invalid_token` | Missing/malformed/unknown bearer token or session; `invalid_token` is returned for a wrong admin login password; wrong admin Bearer credentials return `unauthorized` (and are counted by the shared login limits) |
| 403 | `forbidden_product`, `csrf_origin_mismatch`, `csrf_token_invalid` | Token is valid but bound to a different product, or admin rollback body product does not match the URL; `csrf_origin_mismatch` = cookie-session write with cross-origin/missing Origin/Referer; `csrf_token_invalid` = missing/wrong `X-CSRF-Token` for cookie-session write |
| 404 | `not_found`, `version_not_found`, `product_not_found` | Unknown endpoint, rollback/patch/delete target missing, or product not configured |
| 405 | `method_not_allowed` | Wrong HTTP method for an authenticated admin request (see `Allow` header; unauthenticated admin requests return `401 unauthorized` first, cookie unsafe methods still require Origin/CSRF before this response) |
| 409 | `version_conflict`, `file_conflict`, `latest_version_conflict`, `file_missing`, `product_exists`, `env_managed_product`, `version_is_latest`, `unsafe_path` | Same channel/version already exists with different content or target file in that channel conflicts; inconsistent same-channel `latest.json` under `historical=true`; missing rename source; duplicate product ID; trying to rotate an env-managed product token; deleting a version referenced by a channel's `latest.json` (all channels for the 4-segment delete, the named channel for the 5-segment delete); refusing to follow a symbolic link / unsafe path |
| 413 | `payload_too_large`, `file_too_large`, `manifest_too_large`, `icon_too_large` | Size limit exceeded (Go JSON; through OpenResty the telemetry exact location returns nginx HTML 413 for bodies > 8 KiB, while 4–8 KiB bodies still reach Go and get JSON 413) |
| 415 | `unsupported_media_type` | JSON write endpoint has a body but `Content-Type` is missing or not `application/json` (media type parsed; `; charset=utf-8` allowed); bodyless requests, GET/HEAD and multipart endpoints are exempt from the JSON rule |
| 429 | `rate_limited` | Admin login or Bearer management verification blocked by per-IP limit (10 failures/5 min), account exponential backoff (30 s–5 min), global failure ceiling (30/5 min), capacity busy/in-flight saturation (per-IP cap 2, 4 Argon2id slots; distinct "concurrent" message and `result=busy`); Go telemetry over 120/min/IP **or 6000/min global** (JSON `rate_limited` with `Retry-After`); or OpenResty edge `limit_req` (login/telemetry/static), which returns nginx HTML 429 without JSON error/`Retry-After`: cache/security headers follow the matched location (`/files/` + icon errors `no-store`, `/manifests/` + `/p/` `no-cache`, API proxy edge errors have API/admin-class security headers and no `Cache-Control`) |
| 500 | `internal_error` | Server-side failure. The client body is always fixed `{"error":"internal_error","message":"internal server error"}`; internal details (paths, OS/IO/parse errors, corrupt manifest diagnostics) are logged server-side only. Fixed `400` read-error and multipart messages never echo raw network errors/addresses. |
| 503 | `admin_not_configured` | Management API requested without `DIST_ADMIN_PASSWORD_HASH` or `DIST_ADMIN_TOKEN_SHA256` configured; OpenResty `limit_conn appdist_public_conn` over-limit returns nginx HTML 503 without JSON error/`Retry-After` (cache/security headers follow the matched location as above) |

Authentication is checked before Origin/CSRF (for cookie-session writes) and
before the request body is read; `Origin` is validated before `X-CSRF-Token`.
Product ownership (`403`) is checked before full manifest validation. Clients
map errors by the `error` code (not the 500 `message`, which is always the
fixed generic text); the legacy `corrupt_manifest` client mapping is harmless
since corrupt manifests now return `500 internal_error` with details only in
server logs.

## 10. Landing page

Generated statically at `public/p/<product>/index.html` on every publish,
rollback, release patch, profile update, icon change, version deletion or
cleanup/sweep that removes data for that product:

- **Direction B editorial light design**: white / `#f5f5f7` surfaces, link blue
  `#0066cc` / button blue `#0071e3`, macOS blue / Android green platform cards,
  large hero title, sticky anchor navigation, two-column release notes,
  collapsible checksum/history accordion, responsive mobile layout, light/dark
  via `prefers-color-scheme`, visible focus, ≥ 4.5:1 contrast, and
  reduced-motion / reduced-transparency / high-contrast media queries. Zero
  JavaScript, no external resources: inline CSS, system fonts, inline SVG and
  the uploaded product icon only. No fabricated/demo data is ever rendered.
- **Profile**: product name, tagline, icon, website and release links come from
  `<DataDir>/profiles/<product>.json` (defaults: `DIST_PRODUCT_NAMES` or the
  product ID). Without an icon the page shows a generated monogram; invalid
  icon URLs are dropped. `websiteURL`, `releasesURL` and platform
  `releasePageURL` are rendered only when they pass the absolute `http(s)` URL
  check (host present, no userinfo/control characters); invalid/unsafe values
  are hidden. All text and attributes are escaped via `html/template`. The
  page's single `<link rel="icon">` uses the uploaded product icon with its
  MIME type (`image/png` / `image/jpeg`); without an icon it falls back to an
  inline base64 SVG monogram data URI, still with zero external resources.
- **Only the `stable` channel is shown.** For each platform the page shows the
  `stable` channel's `latest.json` and the `stable` versions directory. Other
  channels (`beta`, `preview`, ...) are still published and readable through
  the manifest API, but are never displayed on the public landing page — not
  even as a fallback when stable is absent. Platforms without a stable
  `latest.json` are omitted; when no platform has a stable release the page
  renders an empty state (profile name/tagline/icon + 「暂无正式版本」). Platforms
  are ordered mac, android, then others. Landing generation is triggered by
  every publish/rollback/release edit/profile/icon change and always reflects
  the current stable state.
- **Hero**: the version chip shows each platform's real version, e.g.
  「正式版 · macOS v6.5.9 · Android v6.5.8」 (or 「正式版 v6.5.9」 for one
  platform); the right-hand stage shows the uploaded icon (or monogram), brand
  bar and a latest-release summary built from the real stable manifests.
- **Platform cards**: real version, filename, human-readable size, architecture
  / display name, release notes (plain text, HTML-escaped, newlines preserved
  in a `pre-wrap` panel), download buttons (an asset `displayName` takes
  priority over the default Apple Silicon / Intel / Android APK label), the
  optional release page link, the Android QR code (embedded PNG data URI
  generated at 256px and displayed at 176px, encoding the APK's static URL)
  and a SHA-256 prefix link.
- **Checksum & history**: a `<details>` accordion lists every asset's full
  SHA-256 (selectable) and the `stable` history versions sorted
  semver-descending (current excluded, up to 50), each with direct asset links
  and a link to its version manifest JSON.

## 11. Security model

- Product publish tokens are stored only as SHA-256 hashes: env products in
  `/etc/app-dist/dist-publisher.env` (mode 600) and registry products in
  `<DataDir>/products/<product>.json` (mode 0600). Plaintext tokens exist only
  in CI secrets and the one-time create/rotate response; they are never stored
  on disk or logged.
- Constant-time token hash comparison across every effective (env + registry)
  product; branch-free accumulation; product binding; cross-product `403`.
  Registry create/rotate updates the in-memory token snapshot immediately and
  rejects hashes already bound to another product.
- Strict regex validation of every path segment plus a `safeJoin` check that
  rejects `.`, `..`, path separators and NUL, preventing path traversal.
- Uploads stream to `<data>/tmp` (same filesystem) with a hard size cap; failed
  or rejected requests delete all temp files; nothing is written into
  `files/`, `manifests/` or `public/` until validation passes.
- Atomic writes (temp + fsync + rename) for manifests, landing pages, assets,
  product registry records and retention settings; per-product lock for
  concurrent publishes, cleanup, sweep, version deletion and admin edits so
  manifests, latest pointers and installer directories cannot be interleaved
  destructively.
- Static read paths are read-only (OpenResty `limit_except GET HEAD`, directory
  listing disabled, hidden files denied, and `disable_symlinks on
  from=/srv/app-dist` on the option ① alias locations). In Go static serving
  (`/files/`, `/manifests/`, `/p/`, `/admin/`) every path component and the
  final file are checked with `Lstat`: dot-prefixed segments, symbolic links,
  directories, FIFOs/devices and other non-regular files return `404` (the
  admin SPA additionally allowlists web asset extensions, kept in sync with
  `admin-web/scripts/check-dist.mjs` by a Go test; SPA fallback opens
  `index.html` once and reuses the handle); normal Range/206, 304, HEAD and
  cache headers are preserved. Static resolution holds an `os.Root` handle
  per directory, verifies `os.SameFile` inode identity against each `Lstat`
  result (root and intermediate components), and opens the final file relative
  to that handle with `O_NONBLOCK` plus regular-file/`SameFile` fstat
  verification, so a root/intermediate/final symlink swap race cannot escape
  the static root or block on a FIFO. A symlinked `DIST_ADMIN_STATIC_DIR`
  or `<DataDir>/{files,manifests,public/p}` root is likewise rejected (`/admin/`
  returns the friendly 503 install hint; static paths return 404); a symlink at
  `DataDir` itself is unaffected. The API listens on loopback only.
- Management API: the admin password is verified with Argon2id
  (`DIST_ADMIN_PASSWORD_HASH`, defaults 64 MiB / t=3 / p=4; accepted bounds
  m 16384–262144 KiB, t 2–10, p 1–8) or the legacy
  `DIST_ADMIN_TOKEN_SHA256`; legacy deployments transparently upgrade to an
  Argon2id hash in `<DataDir>/admin/password.json` (dir 0700, file 0600,
  max 64 KiB read, fingerprinted to the legacy SHA-256, no plaintext or legacy
  hash stored). Verification is constant-time with a semaphore of 4 concurrent
  Argon2id evaluations; corrupt/unwritable upgrade files or a changed legacy
  hash fall back to SHA-256 with throttled warnings. Sessions are random
  32-byte tokens in an in-memory map (12 h TTL, cap 100) sent as
  `__Host-dist_admin_session` cookies (`Secure; HttpOnly; SameSite=Strict;
  Path=/`, no `Domain`) and bound to a random 32-byte CSRF token delivered in
  login/session JSON and required in `X-CSRF-Token` on unsafe cookie writes.
  Cookies require same-origin `Origin` (or `Referer` fallback against
  `DIST_BASE_URL`/request origin); missing/cross-origin headers return
  `403 csrf_origin_mismatch`, bad/missing CSRF returns `403 csrf_token_invalid`.
  Pure Bearer admin calls are exempt from Origin/CSRF but all JSON writes
  require `Content-Type: application/json` (`415 unsupported_media_type`).
  Password login and Bearer verification share atomic Begin/Finish
  reservations and limits: per IP (10 / 5 min, 4096-key LRU cap; max 2
  in-flight reservations per IP), global ceiling (30 / 5 min) and exponential
  account backoff (30 s → 5 min per lock, auto-expiring; sustained failures
  across expiry can maintain a 5-minute lock indefinitely; the accepted
  external-DoS trade-off is documented above). The 8 KiB login body is parsed
  with a 5 s read deadline before reservation; capacity saturation returns
  distinct busy `429`/`result=busy` semantics without failure counts, and
  blocked/busy warnings are throttled per event/result (10 s). Concurrent
  bursts cannot exceed these limits; all non-static request access logs and
  login/Bearer failure/blocked logs carry a hashed client identifier instead
  of plaintext IP, while successful public static reads and successful exact
  `/api/v1/telemetry` responses omit the client address; non-2xx static/
  telemetry responses and `/api/v1/telemetry/` keep the hashed client;
  passwords/hashes/tokens are never logged. Session TTL,
  admin password, hashes, session tokens and CSRF tokens are never logged.
- Management writes: profile and icon uploads are validated (name/tagline
  length and single-line rules, absolute http(s) URLs with no userinfo, PNG/
  JPEG decoding with max 512 KiB and 4096 px dimensions) and written
  atomically under `<DataDir>/profiles/` and
  `<DataDir>/public/p/<product>/assets/`; every path segment and filename is
  regex/safeJoin validated; release edits run under the per-product lock and
  rename files with hardlinks/copies while keeping old URLs valid.
- Registry/settings writes use atomic replacement with explicit modes (`0600`
  for product records, `0644` for retention settings). `GET /api/v1/admin/products`
  never returns token hashes. Cleanup/version deletion/sweep refuse symbolic
  links in the paths they inspect or remove, reject path segments escaping the
  data root, never delete a channel copy referenced by that channel's
  `latest.json` (cleanup and the 5-segment per-channel delete), never delete a
  version referenced by any channel's `latest.json` (the 4-segment all-channel
  delete), never delete legacy shared-layout
  `files/<product>/<platform>/<version>/` directories, and check safety across
  all targets before removing anything.
- Requests are logged without Authorization headers or bodies and without
  query strings; product publish tokens (plaintext and hashes), the admin
  password and session tokens never appear in logs or stored files; the
  plaintext publish token appears only once in the create/rotate response body.
  Access-log policy is unified and status-aware: successful static reads
  (`200`/`206`/`304` on `/p/`, `/files/`, `/manifests/`) and successful exact
  `/api/v1/telemetry` (`204`) omit any client address, while every non-2xx
  static/telemetry response, `/api/v1/telemetry/` unknown 404, and every other
  path (APIs, `/admin`, health, fallbacks) logs only the redacted
  `client=<16 hex>` hash of the trusted-proxy client IP; the plaintext
  IP/socket peer (`remote`) is never logged. Access logs contain only
  method/path/status/duration_ms and the redacted client hash (or nothing for
  successful public static/telemetry paths) — no query strings, headers, bodies,
  passwords, tokens, User-Agent or installId. Logs go to stderr (systemd
  journal / container log rotation; retention is controlled by the host, e.g.
  Docker Compose rotates json-file at 10 MiB × 5). All handlers are wrapped in an outermost panic recovery
  middleware that logs the panic value plus stack server-side. When no response
  has been committed yet, it returns the fixed generic JSON `500 internal_error`.
  When headers or part of the body were already written, it does not return
  normally (which could make a truncated body look like a successful 200): it
  aborts the connection (`http.ErrAbortHandler`) so the client sees a failed/
  incomplete transfer, and the access log records `status=500` with
  `panic=true` (no stack or details reach the client or access log line).
- Anonymous analytics: `POST /api/v1/telemetry` is public but strictly
  validated (≤ 4 KiB, JSON Content-Type required when a body is present,
  per-IP 120/min sliding **plus 6000/min global** in-memory limit, product must
  be effective; over limit JSON `429 rate_limited` + `Retry-After`, while
  telemetry exact-location nginx-generated edge 429/413 are HTML without
  JSON/`Retry-After` and without a `Cache-Control` header as documented in
  section 6.1). Client IPs for
  login/Bearer limiting, telemetry limiting, download/check fingerprints and
  admin request/outcome logs are derived only from forwarding headers sent by
  peers in `DIST_TRUSTED_PROXIES` (default loopback; setting it replaces the
  loopback default); untrusted peers cannot spoof `X-Real-IP`/
  `X-Forwarded-For`. Only `hex(sha256(installId))[:32]` is persisted;
  plaintext `installId`, IP and User-Agent are never written to disk. Request
  logs for successful public static/landing reads (`200`/`206`/`304` on `/p/`,
  `/files/`, `/manifests/`) and successful exact `/api/v1/telemetry` (`204`)
  omit any client address; non-2xx static/telemetry responses (including
  `/api/v1/telemetry/` unknown 404) and every other request path (APIs,
  `/admin`, health, fallbacks) use the hashed `client` id derived from the
  trusted-proxy client IP, and plaintext `remote` is never logged.
  Download/check fingerprints
  and rate-limit keys exist only as in-memory hashes with short TTLs and
  bounded LRU key maps (O(1) amortized cleanup/eviction at capacity).
  Analytics writes are best-effort (failures only log) and now apply in
  memory under a dedicated analytics lock with batched atomic file flushes
  (default every 10s / 256 dirty ops, graceful-shutdown and query-triggered
  flush, ≤ one flush window lost on crash); they never take the business
  per-product lock used by publish/rollback/admin/cleanup. First/legacy
  analytics file reads, JSON parsing and bounded trimming/convergence
  encoding run outside the global analytics mutex (per-product load lock), the
  manifest-derived check-version whitelist scan runs outside
  `knownVersionsMu` (60s TTL cache with generation-checked invalidation), and
  `ComputeAnalytics` flushes pending writes before taking the business product
  lock, so slow disk I/O does not block unrelated analytics writes or
  publish/rollback/admin operations. Public telemetry is
  rate-limited per-IP 120/min plus a 6000/min global fixed window; Go static
  download/check counting is rate-limited 120/min/IP plus 6000/min global and
  degrades by skipping the count (still serving the file/manifest 200/206/304/
  HEAD) rather than returning errors. A separate OpenResty edge layer (template
  static `limit_req` 20r/s burst 60/120 shared per IP + `limit_conn 50`) is
  stricter: over an edge limit nginx rejects with 429/503 HTML without JSON/
  `Retry-After`; cache/security headers follow the matched location (`/files/`
  + icon errors `no-store`, `/manifests/` + `/p/` `no-cache`, API proxy edge
  errors no `Cache-Control`) as documented in section 6.1/9. Edge static limits
  are the protection in option ① (`DIST_SERVE_STATIC=false`), while whole-host Go
  production must use `DIST_SERVE_STATIC=true` and optionally applies the
  catch-all `limit_req`. Check versions are normalized against published
  manifest versions plus a bounded observed whitelist (first 64 arbitrary valid
  semver versions/platform, first-come-first-served) and everything else
  maps to `unknown`; per-day check/download key caps, installs/active map
  caps, update-event coalescing/limits, legacy load/startup cap trimming, and
  a 16 MiB per-file cap (with oversized on-disk files moved to a unique
  `.oversized.<timestamp>` quarantine file excluded from 400-day cleanup)
  bound memory and disk writes under single-IP or distributed abuse; startup
  cleanup also rewrites retained documents whose re-encoded size exceeds the
  file byte cap even when entry caps are satisfied. `DIST_ANALYTICS_*`
  switches provide rollback (`SYNC_WRITES=true`, `COUNTS_ENABLED=false`) with
  default hardened batching; bound the limit/cap WARN logs to bounded metadata
  fields (product/date/platform/limit/max_bytes/remaining/endpoint/
  limit_per_minute/kind/size/error) and never plaintext IP/UA/installId. The analytics API is authenticated
  like every other admin endpoint and returns aggregates only.

## 12. Serving modes and local development

`DIST_SERVE_STATIC=true` makes the Go server serve `/manifests/`, `/files/`
and `/p/` from the data directory with the same cache headers as the OpenResty
template. It is **required for whole-host Go reverse-proxy production
deployments** (the online production form / option ②, where nginx proxies the
entire host to Go): without it Go does not serve these static paths (404) and
Go-side download/check counting and count-side rate limits are inactive.
Local dev/testing also uses `true`. `DIST_SERVE_STATIC=false` is a separate
supported mode (option ①: OpenResty static `alias` locations serve
`/manifests/`, `/files/`, `/p/` directly and only `/api/` + `/admin/` are
proxied to Go): Go-side static counting/count-side limits do not run there
(`downloads`/`checks` remain empty until either `DIST_SERVE_STATIC=true` is
used or a reverse-proxy-side counter is added in a future change), and the
OpenResty template's static `limit_req`/`limit_conn` (`disable_symlinks on
from=/srv/app-dist` on static aliases), status-gated
`Cache-Control` map (`$appdist_static_immutable_cache_control`; immutable only
on 200/206/304, `default "no-store"` for nginx errors) and security headers
carry edge protection. The management API and `/admin` are always served by the Go process; so are
`POST /api/v1/telemetry` and the analytics management API (regardless of
`DIST_SERVE_STATIC`). Enable them with an Argon2id hash generated by the
helper (recommended), or with the legacy SHA-256 hash:

```bash
cd server
printf 'Admin password (>=12 chars): '; read -rs ADMIN_PASSWORD; echo
printf '%s\n' "$ADMIN_PASSWORD" | go run ./internal/admin/genhash
# export DIST_ADMIN_PASSWORD_HASH='$argon2id$v=19$m=65536,t=3,p=4$...$...'
unset ADMIN_PASSWORD
# Legacy compatibility (transparently upgraded on first login):
# export DIST_ADMIN_TOKEN_SHA256="$(printf '%s' 'dev-admin-password' | shasum -a 256 | awk '{print $1}')"
```

Point `DIST_ADMIN_STATIC_DIR` at a built admin console (for example
`admin-web/dist`) to serve it at `/admin/`. Without either admin env var,
admin API requests return `503 admin_not_configured`, except that the public
`login`/`logout` method checks run first: unconfigured non-POST
`login`/`logout` returns `405` + `Allow: POST`, while POST `login`/`logout`
returns `503`. `/admin` shows an installation hint page. Local admin scripts
calling writes over plain `http://127.0.0.1:8081` can use `Authorization:
Bearer <admin password>` (exempt from Origin/CSRF; JSON `Content-Type` still
required). Browser cookie
login locally requires HTTPS because the `__Host-` session cookie is
`Secure`-only; cookie writes additionally need `Origin` (or same-origin
`Referer`) and `X-CSRF-Token` from the login/`session` JSON response.

Server-side download/update-check counting only runs when Go itself serves
`/files/` and `/manifests/` (`DIST_SERVE_STATIC=true`; required in whole-host
Go production). In option ① (`DIST_SERVE_STATIC=false`), OpenResty serves
those static paths directly, so `downloads`/`checks` remain empty and the
template's static edge limits/headers carry edge protection. When
`DIST_SERVE_STATIC=true` (including whole-host Go reverse-proxy deployments and
local dev), the Go counter-side rate limits, version normalization, key/file
caps, legacy convergence/quarantine and batched flushes from section 5.13/6.1
apply; `DIST_ANALYTICS_COUNTS_ENABLED=false`
disables the counters while keeping static reads. Heartbeat metrics (active
devices, versions, retention, update events/funnel steps derived from them)
work in both modes. Go static read responses gate `Cache-Control` by final
status: only successful 200/206/304 keep the configured immutable/`no-cache`
value, while 416/404/405/500 and JSON errors use `no-store`. In the edge
template only `/files/` and icon regex use the status map (`no-store` on
errors); `/manifests/` and `/p/` keep `no-cache` on errors, and API proxy edge
errors have no `Cache-Control` (security headers follow each class).
