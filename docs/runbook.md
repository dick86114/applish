# Operations Runbook (quick reference)

The full deployment, backup and rollback runbook lives in
[`deploy/README.md`](../deploy/README.md). This page is a quick reference for
day-to-day operations.

## Build & test locally

Go 1.27.5 is required (`server/go.mod`; CI's `setup-go` reads
`go-version-file: server/go.mod`). Node 24 LTS is used by CI and the Docker
image; local admin-web needs Node.js `^22.22.2 || ^24.15.0 || >=26.0.0`
(i.e. 22.22.2+, 24.15+, or 26+; Node 23/25 are not supported) and npm ≥ 10.

```bash
cd server
go test ./...          # unit + httptest integration tests
go test -race ./...    # CI gate
go vet ./...           # CI gate
go install golang.org/x/vuln/cmd/govulncheck@v1.11.0
"$(go env GOPATH)/bin/govulncheck" ./...   # CI gate (no vulnerabilities expected)
go build ./cmd/dist-publisher

cd ../admin-web
npm ci
npm audit --omit=dev          # CI gate: production deps must be clean
npm audit --audit-level=high  # CI gate: high/critical advisories (dev included)
npm test -- --run
npm run build
npm run check:dist
```

## Run locally (loopback only)

```bash
export DIST_DATA_DIR="$(mktemp -d)"
export DIST_BASE_URL="http://127.0.0.1:8081"
export DIST_TOKENS="mytoken=$(printf '%s' 'dev-token-mytoken' | sha256sum | awk '{print $1}')"
export DIST_PRODUCT_NAMES="mytoken=MyToken"
export DIST_SERVE_STATIC=true   # serve /manifests, /files, /p in-process (required for whole-host Go production too); option ① alias keeps false
# Optional management console (/admin + /api/v1/admin). Recommended Argon2id:
#   printf 'Admin password (>=12 chars): '; read -rs ADMIN_PASSWORD; echo
#   printf '%s\n' "$ADMIN_PASSWORD" | go run ./internal/admin/genhash
# export DIST_ADMIN_PASSWORD_HASH='$argon2id$v=19$m=65536,t=3,p=4$...$...'
#   (never put the plaintext in env/repo/logs; single-quote the PHC value)
# Legacy SHA-256 remains supported and transparently upgrades on first login:
export DIST_ADMIN_TOKEN_SHA256="$(printf '%s' 'dev-admin-password' | sha256sum | awk '{print $1}')"
export DIST_ADMIN_STATIC_DIR="$PWD/../admin-web/dist"   # built admin SPA (index.html + assets/)
# Optional trusted proxy CIDRs/IPs for client IP resolution (default loopback;
# setting this REPLACES the default, so include 127.0.0.0/8,::1 explicitly):
# export DIST_TRUSTED_PROXIES="127.0.0.0/8,::1"
# Default body-read deadline at the HTTP entry for all body-bearing requests
# (default 15s, accepted range 1s-5m; early returns included; login's 5s
# deadline applies only once JSON body read begins, including oversized 413;
# upload error paths abort immediately with Connection: close even for fully
# sent bodies; accepted uploads override with DIST_UPLOAD_TIMEOUT):
# export DIST_SMALL_BODY_READ_TIMEOUT="15s"
go run ./cmd/dist-publisher
```

Without `DIST_ADMIN_PASSWORD_HASH` or `DIST_ADMIN_TOKEN_SHA256`, admin API
calls return `503 admin_not_configured`, except that the public
`login`/`logout` method checks run first: unconfigured non-POST
`login`/`logout` returns `405` + `Allow: POST`, while POST `login`/`logout`
returns `503`. `/admin` shows an installation hint page; publishing and static
reads are unaffected. Browser cookie login
over plain HTTP does not work because the `__Host-` session cookie is
`Secure`-only — terminate TLS locally or use Bearer for local scripts.

On macOS use `shasum -a 256` instead of `sha256sum`.

## Docker Compose (deployment)

Full details:
[`deploy/README.md` section 4.1](../deploy/README.md#41-docker-compose-deployment-alternative-to-sections-34).

```bash
# one-time
sudo install -d -m 755 -o 10001 -g 10001 /srv/app-dist   # container runs as UID/GID 10001
install -m 600 deploy/dist-publisher.env.example deploy/dist-publisher.env
# edit deploy/dist-publisher.env: DIST_BASE_URL, DIST_TOKENS, DIST_PRODUCT_NAMES
# optional admin console: prefer DIST_ADMIN_PASSWORD_HASH (Argon2id PHC from
#   the genhash helper, single-quoted; see Management console below). Legacy
#   DIST_ADMIN_TOKEN_SHA256=<sha256> still works and upgrades on first login.
#   Only the verifier goes in the env file; never commit/log the plaintext.

# build / start / update (rebuilds image; host /srv/app-dist is preserved)
DIST_IMAGE_VERSION="$(git describe --tags --always --dirty)" \
  docker compose -f deploy/docker-compose.yml up -d --build
docker compose -f deploy/docker-compose.yml ps            # Up ... (healthy)
docker compose -f deploy/docker-compose.yml logs --tail=100 dist-publisher

# stop / remove container (keeps host data directory and env file)
docker compose -f deploy/docker-compose.yml down

# roll back to an image tag built earlier
DIST_IMAGE_TAG=v0.0.1 docker compose -f deploy/docker-compose.yml up -d --no-build
```

- The image builds `admin-web/` with Node 24.24 and bakes the SPA into
  `/usr/local/share/dist-admin` (`DIST_ADMIN_STATIC_DIR` default). The root
  `Dockerfile` base images (Go 1.27.5 / Node 24.24 / Alpine 3.25.1) are pinned
  by multi-arch manifest digest — see `deploy/README.md` §4.2.5. Compose
  loads `env_file` wholesale, so `DIST_ADMIN_PASSWORD_HASH`,
  `DIST_ADMIN_TOKEN_SHA256`, `DIST_TRUSTED_PROXIES` and
  `DIST_ADMIN_STATIC_DIR` pass through without editing
  `deploy/docker-compose.yml`.
- Upgrade from a published image: update `deploy/dist-publisher.env` first,
  then pull and recreate, and sign in at `https://<domain>/admin` (the
  `__Host-dist_admin_session` cookie rename invalidates old sessions once):

  ```bash
  DIST_IMAGE_REPO="<DOCKERHUB_USERNAME>/applish" DIST_IMAGE_TAG="<version>" \
    docker compose -f deploy/docker-compose.yml pull && \
  DIST_IMAGE_REPO="<DOCKERHUB_USERNAME>/applish" DIST_IMAGE_TAG="<version>" \
    docker compose -f deploy/docker-compose.yml up -d --force-recreate
  ```

- Backups: `/srv/app-dist/profiles/` (product profile JSON), uploaded icons in
  `/srv/app-dist/public/p/<product>/assets/` and optionally
  `/srv/app-dist/admin/password.json` (Argon2id upgrade record, 0600; no
  plaintext) live in the data directory — include them in the data-directory
  backup.

- Compose loads `deploy/dist-publisher.env` (600, gitignored) and overrides
  `DIST_LISTEN_ADDR=0.0.0.0:8081` and `DIST_DATA_DIR=/srv/app-dist` inside the
  container; the host port is published on `127.0.0.1:${DIST_HOST_PORT:-8081}`
  only. Optional overrides: `DIST_HOST_DATA_DIR`, `DIST_HOST_PORT`,
  `DIST_IMAGE_REPO`, `DIST_IMAGE_TAG`, `DIST_IMAGE_VERSION` (shell env or
  `deploy/.env`). `DIST_IMAGE_REPO` defaults to the local-build placeholder
  `applish/dist-publisher`; `DIST_IMAGE_TAG` defaults to `latest`.
- After editing `deploy/dist-publisher.env`, recreate the container:
  `docker compose -f deploy/docker-compose.yml up -d --force-recreate`
  (`restart` does not reload `env_file`).
- OpenResty: either (option ①) keep `deploy/openresty/app-dist.conf` with
  static aliases from `/srv/app-dist` + `/api/` proxy to `127.0.0.1:8081`, where
  `DIST_SERVE_STATIC=false` and Go static counting/rate limits do not run, or
  (online whole-host Go form / option ②) reverse-proxy the whole
  `download.<main-domain>` host to the container and **must** set
  `DIST_SERVE_STATIC=true` so Go serves/counts `/files/`, `/manifests/`, `/p/`
  (see `deploy/README.md` section 4.1.4 and 4.1.8).

## Docker Hub publish & pull

`.github/workflows/docker-publish.yml` publishes a multi-arch image
(`linux/amd64` + `linux/arm64`) to Docker Hub on `v*` tag pushes or manual
`workflow_dispatch` (input `version`). Image name:
`<DOCKERHUB_USERNAME>/applish:<version>` (+ `latest` for stable
versions only; prerelease `X.Y.Z-*` never updates `latest`).

- **Protected Environment (one-time, repository admin)**: create
  Settings → Environments → `dockerhub-release` with **Required reviewers**
  (at least one) and **Deployment branches and tags** limited to `main` and
  `v*` tags. The `build` and `merge` jobs run in this environment and wait for
  approval before reading Docker Hub credentials or pushing. Approvals are
  per job (any one reviewer from the required list can approve each): two
  `build` matrix jobs (amd64/arm64) plus `merge` ⇒ **3 approvals in 2 waves**
  (both builds, then merge); with **Prevent self-review** enabled the triggerer
  cannot approve. Only release maintainers should push `v*` tags;
  the workflow's `prepare` job now checks out full history and verifies the
  pushed `v*` tag commit is an ancestor of `origin/main`
  (`git merge-base --is-ancestor`), refusing tags that point to unmerged or
  side-branch commits before any build/publish (a tag for a commit not on
  `main` fails with an `::error::`; manual dispatch remains restricted to
  `main`). **Residual limit:** a `v*` tag pointing to an older commit/old-base
  side branch that does not contain this workflow change runs the old workflow
  without the ancestry guard (environment approval and tag permissions remain
  the gate); administrators should configure **GitHub Rulesets/tag protection**
  restricting `v*` tag creation to release maintainers plus Environment
  required reviewers/Prevent self-review, and verify the first real `v*` tag
  push including an annotated tag. Do not re-tag existing/old versions (for
  example `v999.0.0` on an old `main` commit passes ancestry and can move
  `latest` back to old code); a concurrent tag/main race may transiently
  reject once and can be retried. If the environment is not
  created/protected, GitHub auto-creates an unprotected one on first run (no
  approval) — see `deploy/README.md` §4.2.1.
- **Docker Hub credentials**: `DOCKERHUB_USERNAME` (Docker Hub username) and
  `DOCKERHUB_TOKEN` (Docker Hub Access Token with **Read & Write** permission),
  preferably as **Environment secrets** on `dockerhub-release`, or as
  repository secrets (Settings → Secrets and variables → Actions). The `build`
  job checks both and fails with a clear `::error::` annotation if missing (this
  check runs after the environment approval gate, so verify both secrets exist
  before the first publish); no username or token is hardcoded in the
  repository.
- Publish:
  ```bash
  git tag v0.1.0 && git push origin v0.1.0    # version = tag minus leading v
  ```
  or GitHub → Actions → **Docker publish** → **Run workflow** on `main` →
  `version` (e.g. `0.1.0` or `1.2.3-rc.1`; a leading `v` is stripped). Manual
  dispatch from other branches/tags is refused.
- **Gates**: all workflow Actions are pinned to full commit SHAs; the `test`
  job (`go vet ./...` + `go test -race -count=1 ./...`) gates the build; each
  architecture is pushed by digest and merged into a multi-arch manifest, then
  verified with `docker buildx imagetools inspect`. Base images, digests,
  action SHAs, dependency versions and rollback are in `deploy/README.md`
  §4.2.5.
- Pull and deploy on the ECS (compose keeps local `--build` too):

  ```bash
  DIST_IMAGE_REPO="<DOCKERHUB_USERNAME>/applish" DIST_IMAGE_TAG="<version>" \
    docker compose -f deploy/docker-compose.yml pull
  DIST_IMAGE_REPO="<DOCKERHUB_USERNAME>/applish" DIST_IMAGE_TAG="<version>" \
    docker compose -f deploy/docker-compose.yml up -d --no-build --force-recreate
  ```

  The `--force-recreate` reloads `deploy/dist-publisher.env` (for example a
  newly added `DIST_ADMIN_PASSWORD_HASH`/`DIST_ADMIN_TOKEN_SHA256` or
  `DIST_TRUSTED_PROXIES`); after upgrading, verify the
  `https://download.<main-domain>/admin` login (one-time re-login after the
  `__Host-dist_admin_session` cookie rename) and `/api/v1/health`.

  `DIST_IMAGE_REPO` defaults to the placeholder
  `applish/dist-publisher` (local build only); always set it to
  `<DOCKERHUB_USERNAME>/applish` when pulling from Docker Hub, and
  pin `DIST_IMAGE_TAG` to an explicit version. Full details:
  [`deploy/README.md` section 4.2](../deploy/README.md#42-docker-hub-image-publishing-and-pull-based-deployment).

## Publish

```bash
export DIST_BASE_URL="https://download.<main-domain>"
export DIST_TOKEN="<plaintext token>"          # preferred; --token is deprecated and warns

scripts/publish-dist.sh \
  --product mytoken --platform mac --channel stable --version 6.5.8 \
  --arch arm64 --file ./MyToken-6.5.8-arm64.dmg \
  --notes-file ./release-notes.md \
  --release-page-url "https://github.com/dick86114/MyToken/releases/tag/v6.5.8"
```

- Exit codes: `0` ok, `2` usage, `3` auth, `4` conflict, `5` rejected,
  `6` server error, `7` network.
- Re-running identical content is idempotent (`HTTP 200`); different content
  for an existing version in the same channel returns `409` — use
  `--allow-replace true` only when intentionally replacing a version. Files
  are channel-isolated (`files/<product>/<platform>/<channel>/<version>/`), so
  the same version number can coexist on different channels with different
  content; other channels' files never conflict. Replacing the content of the
  version currently referenced by this channel's `latest.json` requires a
  non-historical publish (so `latest.json` is updated atomically with the
  files); `--historical true` combined with `--allow-replace true` on a
  version referenced by this channel's `latest.json` returns
  `409 latest_version_conflict` and changes nothing. `--historical true` +
  `--allow-replace true` is allowed for versions no `latest.json` in this
  channel references (or when the content is identical).
- The script refuses plain `http://` for non-local hosts (only `localhost`,
  `127.0.0.1` and `[::1]` are allowed, with an omitted or valid numeric port
  1–65535; an empty port such as `http://localhost:` or `[::1]:` is rejected);
  use `https://` for remote hosts. `--token` still works but prints a
  deprecation warning on stderr.
- Option parsing rejects missing values **and** option-like values beginning
  with `--` (`need_value`) with exit code `2` without echoing secrets; use the
  `DIST_TOKEN` env var and a file path/filesystem path as values. The
  jq/python3-free JSON fallback preserves trailing newlines in notes
  (NUL bytes cannot be represented in bash strings and are dropped; invalid
  UTF-8 is passed through unchanged) and works in a UTF-8 locale; if no UTF-8
  locale is available the test script warns. `scripts/test-publish-dist.sh`
  covers the fallback (including a restricted-PATH full-script E2E without
  jq/python3), the local http host/port policy, all 16 options' missing/
  option-like values, and misordered option values.
- The same script is wrapped by the composite action
  `actions/publish-dist/action.yml`.

## Release history index (`history.json`)

Each channel directory also serves a public static history index at
`/manifests/<product>/<platform>/<channel>/history.json` (`application/json`,
`Cache-Control: no-cache`, no authentication; schema in
[`docs/protocol.md` §3.1](protocol.md#31-release-history-index-historyjson)).
It is rebuilt after every publish, rollback, release PATCH, profile update and
icon change, and contains releases sorted semver-descending (max 100, no
assets).

Upgrading to **0.2.1** automatically backfills `history.json` for existing
`manifests/<product>/<platform>/<channel>` directories on startup (for example
versions 6.5.8 and 6.5.9 already published), so no re-publish is needed. A
failure in one directory is logged (`failed to backfill history index`) and
never blocks startup. `history.json` only lists versions synchronized to
applish; older GitHub-only versions remain available on GitHub.

Verify after upgrading or publishing:

```bash
curl -fsS -o /dev/null -w '%{http_code} %{content_type}\n' \
  "$DIST_BASE_URL/manifests/mytoken/mac/stable/history.json"   # 200 application/json
curl -fsS -D - -o /dev/null \
  "$DIST_BASE_URL/manifests/mytoken/android/stable/history.json" | grep -i '^cache-control'   # no-cache
curl -fsS "$DIST_BASE_URL/manifests/mytoken/mac/stable/history.json" | head -c 400
```

## Rollback to a previous version

```bash
curl -fsS -H "Authorization: Bearer $DIST_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"product":"mytoken","platform":"mac","channel":"stable","version":"6.5.7"}' \
  "$DIST_BASE_URL/api/v1/rollback"
```

This atomically points `latest.json` at the existing
`versions/6.5.7.json` and regenerates `/p/mytoken/`.

## Management console (`/admin`) and admin API

Enable the management API by configuring an admin password verifier in the
600-mode env file (never store the plaintext in the env file, repository or
logs):

- **Recommended — Argon2id (`DIST_ADMIN_PASSWORD_HASH`)**: generate the PHC
  string from the repository with the helper (reads one line from stdin,
  rejects empty/multiline passwords shorter than 12 runes, prints only the PHC
  hash):

  ```bash
  cd server
  printf 'Admin password (>=12 chars): '; read -rs ADMIN_PASSWORD; echo
  printf '%s\n' "$ADMIN_PASSWORD" | go run ./internal/admin/genhash
  unset ADMIN_PASSWORD
  ```

  Put the printed value in the env file single-quoted so every `$` stays
  literal (Compose `env_file` single-quoted values are not interpolated):

  ```ini
  DIST_ADMIN_PASSWORD_HASH='$argon2id$v=19$m=65536,t=3,p=4$<base64-salt>$<base64-key>'
  ```

  Use a strong, unique password (>= 12 characters) stored only in a password
  manager; the helper never writes the plaintext anywhere. Accepted PHC bounds
  enforced at startup and for upgrade-file hashes: `m` 16384–262144 KiB
  (16–256 MiB), `t` 2–10, `p` 1–8, salt 8–64 bytes, key 16–64 bytes; weak or
  oversized parameters (e.g. `m=8,t=1` or `m=1048576,t=16,p=32`) are rejected.
- **Legacy compatibility (`DIST_ADMIN_TOKEN_SHA256`)**: 64 lowercase hex =
  SHA-256 of the admin password:

  ```bash
  printf '%s' 'your-admin-password' | sha256sum | awk '{print $1}'   # macOS: shasum -a 256
  ```

  Existing deployments keep working without a forced reset. The first
  successful login transparently upgrades verification to Argon2id at
  `<DIST_DATA_DIR>/admin/password.json` (dir 0700, file 0600, atomic write)
  recording `schemaVersion`, `algorithm: "argon2id"`, the PHC `hash`,
  `legacySHA256Fingerprint` and `updatedAt` — never the plaintext or legacy
  SHA-256. Later logins verify the Argon2id hash first; changing the env
  legacy hash changes its fingerprint so the old upgrade file is ignored and
  overwritten on the next successful login; a corrupt/unreadable file or
  unwritable `<DataDir>/admin` logs a warning and falls back to legacy
  SHA-256. Upgrade files over 64 KiB are rejected, and repeated corrupt/read-
  only warnings are throttled to once per 30 seconds. If both env vars are
  set, `DIST_ADMIN_PASSWORD_HASH` wins and the legacy hash is ignored. Use at
  least 12 characters; never reuse a weak password.

Restart the service after changing either env var (`systemctl restart
dist-publisher`, or `docker compose -f deploy/docker-compose.yml up -d
--force-recreate`). Serve the built admin SPA from `DIST_ADMIN_STATIC_DIR`
(default `/usr/local/share/dist-admin`; the integration image copies
`admin-web/dist` there) and proxy `/admin` to `127.0.0.1:8081` in OpenResty
(`deploy/openresty/app-dist.conf`). Sessions live in memory (12 h TTL, no
idle extension), so a restart logs everyone out.

The console shows the running container/build version at the bottom of the
desktop sidebar and in the mobile settings sheet. It is read from the `version`
field of the authenticated `GET /api/v1/admin/session` response — the server's
`main.version` stamped from the Dockerfile `VERSION` build-arg / `-ldflags "-X
main.version=..."` (the same value as the startup log and
`org.opencontainers.image.version`), not from the SPA build. Numeric
semver-like versions are displayed with a leading `v` (raw `0.2.4` is shown as
`v0.2.4`; `0.2.4-rc.1+build` as `v0.2.4-rc.1+build`) while the OCI label keeps
the raw value without `v`. A binary built without the flag reports `dev`
(shown verbatim); if the field is omitted the label is hidden. Refresh or sign
in again after upgrading to pick up the new running version.

Check the running version with the same authenticated session curl as the
"Quick curl smoke" below (reuse its `BASE`/`JAR` login cookie jar), and compare
the image label raw value (no leading `v`):

```bash
curl -fsS -b "$JAR" "$BASE/api/v1/admin/session"
# -> {"authenticated":true,"expiresAt":"...","csrfToken":"...","version":"0.2.4"}
docker inspect --format '{{ index .Config.Labels "org.opencontainers.image.version" }}' dist-publisher
# -> 0.2.4 (the console displays this as v0.2.4)
```

Session cookie, CSRF and login protection:

- Cookie is `__Host-dist_admin_session` (`Secure` always, `HttpOnly`,
  `SameSite=Strict`, `Path=/`, no `Domain`, `Max-Age=43200`). The old
  `dist_admin_session` cookie and all pre-upgrade sessions are ignored — admins
  must sign in once after deploying this change. Logout clears the same cookie
  only when a valid cookie session existed (no-session, invalid-session and
  Bearer logout return idempotent `204` without `Set-Cookie`).
  The `__Host-` cookie is Secure-only: browser console login requires HTTPS;
  for plain-HTTP local development terminate TLS locally or use Bearer for
  scripts.
- Login limits apply to both password login and Bearer verification and use
  atomic in-flight reservations: per-IP 10 failures / 5 minutes (success
  resets that IP); account-level exponential temporary lock after 10
  consecutive failures (30 s, 60 s, 120 s, 240 s, each lock capped at 5 min;
  continued failures across lock expiry can maintain a 5 min lock
  indefinitely; auto-expires, no permanent lockout; blocked attempts are not
  counted); global ceiling of 30 failures / rolling 5 min across clients.
  Failed Bearer credentials return `401 unauthorized` and share the same
  counters/logs. Every request carrying a body (known non-zero
  `Content-Length` or a transfer coding) gets a default
  `DIST_SMALL_BODY_READ_TIMEOUT` read deadline (default 15s, range 1s-5m) at
  the HTTP entry point before routing; this bounds early-return paths that
  never read the body (415/429/401/404/405, health GET with Content-Length,
  static GET with body, etc.) as well as keep-alive drains. When a declared
  body was never sent or stopped arriving, the early response waits until this
  deadline expires (default up to ~15s; configurable 1s–5m) and is then
  returned with `Connection: close`; if the complete body was sent, the drain
  finishes immediately, the response is immediate and keep-alive stays
  reusable. Exception: multipart upload error paths (upload content-type 415,
  admin publish content-length 413, malformed multipart, etc.) expire the
  deadline immediately and set `Connection: close` even when the body was
  fully sent, so they are not keep-alive reusable. Login bodies (8 KiB cap)
  override it with the exact 5 s Go read deadline only once
  `readJSONBodyWithTimeout` is entered (including its oversized 413; earlier
  returns such as wrong Content-Type 415 use the entry default) and are parsed
  before any LoginGuard reservation, so malformed/oversized/slow bodies never
  hold capacity or count as failures; the deadline is cleared only after a
  complete successful read and kept on error/timeout paths. Other small JSON
  endpoints (telemetry, public rollback, admin
  profile/create/PATCH/retention/cleanup/sweep/rollback) reset the same
  `DIST_SMALL_BODY_READ_TIMEOUT` while reading with the same success-only
  clearing; accepted multipart uploads override it with `DIST_UPLOAD_TIMEOUT`
  (default 10m). After the closing multipart boundary the handler sets a short
  `DIST_SMALL_BODY_READ_TIMEOUT` drain deadline (not an infinite clear) so
  epilogue/extra transport bytes and required-field failures after the closing
  boundary (for example `missing_manifest`) fail fast and close; upload errors
  before body completion expire the deadline immediately and set
  `Connection: close` so a stalled client cannot hold the remaining
  `UploadTimeout`. Oversized JSON bodies keep the same fixed
  `413 payload_too_large` body/error code with a ~100ms oversize-drain budget
  and a 256 KiB remaining-byte ceiling (`oversizeDrainMaxBytes`): complete
  declared or chunked bodies within budget return immediately with keep-alive
  reusable; complete bodies whose remaining bytes exceed 256 KiB get immediate
  413 with `Connection: close`; clients that stop after crossing the limit get
  a prompt `Connection: close` (immediately when remaining declared bytes
  exceed 256 KiB, otherwise after ~100ms) instead of waiting for the full
  login/small-body deadline. Bodyless
  GET/HEAD requests get no deadline. Internal errors return fixed
  `500 internal_error` / `internal server error` (details in logs only), and
  an outermost panic recovery logs the stack and returns the same fixed JSON
  500 when no response was committed; if headers/part of the body were already
  written it aborts the connection (`http.ErrAbortHandler`) instead of returning
  normally (so a truncated response cannot look like success) and the access
  log records `status=500` with `panic=true`. per-IP in-flight reservations are capped
  at 2 so one IP cannot occupy the shared account/global budget. In-flight
  saturation returns `429 rate_limited` with distinct busy wording, retry
  seconds and `result=busy` logs (no failure count); blocked/busy warnings are
  throttled per event/result (10 s) and Argon2id is bounded to 4 concurrent
  evaluations. Accepted trade-off (M-2): an external attacker can continue
  failures across lock expiry to maintain a 5-minute lock indefinitely (each
  lock is capped at 5 min; see `docs/protocol.md`). `429 rate_limited`
  includes `Retry-After`. Login outcome and Bearer failure/blocked logs include
  `result` (`success` only on password login; Bearer success produces the
  admin request access log), `consecutive_failures` (for rate-limited blocks),
  retry seconds and a hashed `client=<16 hex>` tag (never plaintext IP,
  password, hash or token); all non-static request access logs use the same
  hashed `client` field, while successful public static reads (`200`/`206`/
  `304` on `/p/`, `/files/`, `/manifests/`) and successful exact
  `/api/v1/telemetry` (`204`) omit the client address entirely (non-2xx static
  and telemetry responses, including `/api/v1/telemetry/` 404, keep the hashed
  client) and no path logs plaintext `remote`/socket peer. The OpenResty template adds
  `limit_req_zone zone=admin_login` (10r/m, burst 5, status 429) on exact
  `/api/v1/admin/login` in front of Go with explicit
  `proxy_request_buffering on;`; sync online config per
  [`deploy/README.md`](../deploy/README.md) section 4.1.8. Go has no global
  `ReadTimeout`: every body-bearing request gets the default
  `DIST_SMALL_BODY_READ_TIMEOUT` entry deadline before routing (early-reject
  paths and keep-alive drains bounded; early returns wait for the body or
  deadline, except multipart upload error paths which abort immediately with
  `Connection: close` even for fully sent bodies); the login JSON body read
  overrides with exact 5 s only once `readJSONBodyWithTimeout` begins
  (including oversized 413), and accepted uploads override with
  `DIST_UPLOAD_TIMEOUT` then use a short drain deadline (errors abort the drain
  with `Connection: close`). Keep the proxy
  buffering/read timeouts in front of `/api/v1/admin/login` as defense in
  depth. `DIST_BASE_URL` is required in production (empty logs an unconditional
  startup warning); without it, URL generation/scheme/download-source trust
  forwarded headers only from trusted proxies and untrusted direct requests
  fall back to `http://localhost` (or `https://localhost` for direct TLS),
  with no HSTS and `403 csrf_origin_mismatch` on cookie writes behind an
  unlisted TLS-terminating proxy.
- Client IP resolution trusts `X-Real-IP` / `X-Forwarded-For` only from peers
  listed in `DIST_TRUSTED_PROXIES` (default `127.0.0.0/8,::1`; setting this
  variable **replaces** the default list, so include `127.0.0.0/8,::1`
  explicitly if loopback is also trusted; invalid config fails startup).
  Trusted peer: valid `X-Real-IP` wins, else `X-Forwarded-For` is walked
  right-to-left skipping trusted proxies, else the socket peer. Untrusted peers
  cannot spoof headers. If OpenResty runs in a bridge-networked Docker
  container, set `DIST_TRUSTED_PROXIES` to include its proxy address/CIDR plus
  loopback as needed; otherwise all clients share the proxy IP and the same
  rate-limit bucket. In multi-hop/CDN deployments trust only the innermost
  proxy and have it overwrite `X-Real-IP` with the real client address.
- **Admin auth/method order:** `/api/v1/admin/*` has two documented public
  exceptions: `POST /api/v1/admin/login` and public/idempotent `POST
  /api/v1/admin/logout` (no-session/Bearer-only 204 without `Set-Cookie`,
  cookie sessions still need Origin/CSRF; non-POST logout hits the method
  check first and returns `405` + `Allow: POST` without 401/503/CSRF). All
  other admin routes check configuration/authentication before method or
  product-route checks. Unauthenticated any-method requests uniformly return
  `401 unauthorized` (no 405/Allow or route 404 fingerprinting; `503
  admin_not_configured` first when unconfigured); authenticated wrong methods
  still return `405 method_not_allowed` + `Allow` (cookie unsafe methods still
  validate Origin/CSRF before 405, Bearer remains exempt). Release
  `minSupportedVersion` is now strictly less than `version` in both manifest
  publish and `PATCH` (`400 invalid_min_supported_version` for equal/greater;
  shared helper, prerelease-aware semver `X.Y.Z[-prerelease]`, no `+build`
  metadata or leading `v` prefix).
- Direct TLS (`r.TLS != nil`) always takes precedence over
  `X-Forwarded-Proto` for scheme/HSTS/Secure/CSRF expected origin/base URL/
  download `source`: a trusted proxy cannot downgrade direct TLS with
  `X-Forwarded-Proto: http`; `https` from a trusted proxy is honored only from
  `DIST_TRUSTED_PROXIES`.
- Cookie-session writes (`POST`/`PUT`/`PATCH`/`DELETE`; not `GET`/`HEAD`/
  `OPTIONS`) require both a same-origin `Origin` header (or same-origin
  `Referer` fallback) matching `DIST_BASE_URL` or request scheme+Host (direct
  TLS wins over `X-Forwarded-Proto`), and the session-bound `X-CSRF-Token`
  from the login/`session` JSON response.
  Mismatch/missing Origin → `403 csrf_origin_mismatch`; missing/wrong token →
  `403 csrf_token_invalid`. Logout with a cookie session uses the same checks
  and keeps the session on rejection. `admin-web` attaches the token
  automatically and refreshes/retries once on `csrf_token_invalid`.
- JSON write endpoints with a body require `Content-Type: application/json`
  (missing/wrong → `415 unsupported_media_type`; `; charset=utf-8` allowed).
  Bodyless requests, GET reads and multipart endpoints (icon upload, manual
  publish) are exempt from the JSON rule; multipart cookie writes still need
  Origin+CSRF. Pure `Authorization: Bearer <admin password>` scripts (no
  session cookie) are exempt from Origin/CSRF but still enforce Content-Type,
  remain multipart-compatible, and share the same atomic LoginGuard limits and
  backoff with password login (`429 rate_limited` + `Retry-After` when
  blocked).

Docker Compose upgrade steps: update `deploy/dist-publisher.env` first (prefer
`DIST_ADMIN_PASSWORD_HASH`, or keep legacy `DIST_ADMIN_TOKEN_SHA256`), then
`docker compose -f deploy/docker-compose.yml pull && docker compose -f
deploy/docker-compose.yml up -d --force-recreate`, and verify by opening
`https://download.<main-domain>/admin` and signing in with the plaintext
password (one-time re-login after the cookie rename).

Quick curl smoke (cookie jar in a temp file; cookie flows need HTTPS because
the `__Host-` session cookie is Secure-only):

```bash
BASE="https://download.<main-domain>"
JAR="$(mktemp)"
LOGIN="$(curl -fsS -c "$JAR" -H 'Content-Type: application/json' \
  -d '{"token":"your-admin-password"}' "$BASE/api/v1/admin/login")"
CSRF="$(printf '%s' "$LOGIN" | python3 -c 'import json,sys; print(json.load(sys.stdin)["csrfToken"])')"
ORIGIN="$BASE"
WRITE=(-b "$JAR" -H "Origin: $ORIGIN" -H "X-CSRF-Token: $CSRF")
curl -fsS -b "$JAR" "$BASE/api/v1/admin/session"
curl -fsS -b "$JAR" "$BASE/api/v1/admin/products"
curl -fsS -b "$JAR" "$BASE/api/v1/admin/products/mytoken/releases"
# Edit product profile -> regenerates /p/<product>/ (cookie writes need Origin+CSRF)
curl -fsS "${WRITE[@]}" -X PUT -H 'Content-Type: application/json' \
  -d '{"name":"MyToken","tagline":"...","websiteURL":"https://github.com/dick86114/MyToken","releasesURL":"https://github.com/dick86114/MyToken/releases"}' \
  "$BASE/api/v1/admin/products/mytoken/profile"
# Upload icon (PNG/JPEG <= 512 KiB) / remove it
curl -fsS "${WRITE[@]}" -F 'file=@./icon.png' "$BASE/api/v1/admin/products/mytoken/icon"
curl -fsS "${WRITE[@]}" -X DELETE "$BASE/api/v1/admin/products/mytoken/icon"
# Edit notes / displayName / rename a file (old URL stays valid)
curl -fsS "${WRITE[@]}" -X PATCH -H 'Content-Type: application/json' \
  -d '{"notes":"new notes","assets":[{"arch":"arm64","filename":"MyToken-6.5.8-arm64.dmg","displayName":"macOS · Apple Silicon (arm64)"}]}' \
  "$BASE/api/v1/admin/products/mytoken/releases/mac/stable/6.5.8"
# Manual publish (multipart, same response as POST /api/v1/publish)
curl -fsS "${WRITE[@]}" -F platform=mac -F channel=stable -F version=6.5.8 -F arch=arm64 \
  -F notes='release notes' -F file=@./MyToken-6.5.8-arm64.dmg \
  "$BASE/api/v1/admin/products/mytoken/publish"
# Rollback / set current
curl -fsS "${WRITE[@]}" -H 'Content-Type: application/json' \
  -d '{"platform":"mac","channel":"stable","version":"6.5.7"}' \
  "$BASE/api/v1/admin/products/mytoken/rollback"
```

For plain `http://127.0.0.1:8081` loopback tests, browser handling of the
`Secure` `__Host-` cookie over HTTP varies (use HTTPS or terminate TLS locally
for browser cookie flows; recent curl may accept loopback cookies, but do not
rely on that across clients). For reliable scripted writes authenticate with
`Authorization: Bearer <admin password>` instead (no cookie/Origin/CSRF
needed, but JSON bodies still require `-H 'Content-Type: application/json'`;
multipart `-F` works too).
`/admin` is proxied to Go by `deploy/openresty/app-dist.conf`; `/api/` allows
all methods and Go validates each endpoint. Icons are served from
`/p/<product>/assets/icon-*` with immutable caching.

Products can come from `DIST_TOKENS` (`source: "env"`) or from the registry at
`/srv/app-dist/products/<product>.json` (`source: "registry"`, mode 0600,
hashes only). Registry tokens are shown once and take effect immediately:

```bash
# Add a product -> 201 {"product","token","profile"}; save the token now (shown only once)
curl -fsS "${WRITE[@]}" -H 'Content-Type: application/json' \
  -d '{"product":"newapp","name":"New App","tagline":"...","websiteURL":"https://example.com"}' \
  "$BASE/api/v1/admin/products"
# Rotate a registry product token -> old token stops working immediately
curl -fsS "${WRITE[@]}" -X POST "$BASE/api/v1/admin/products/newapp/token/rotate"
# Env-managed products cannot be rotated here: 409 env_managed_product (edit DIST_TOKENS + restart)

# Retention policy (defaults: keepVersions=5, keepDays=0=off, autoCleanup=true)
curl -fsS -b "$JAR" "$BASE/api/v1/admin/products/mytoken/retention"
curl -fsS "${WRITE[@]}" -X PUT -H 'Content-Type: application/json' \
  -d '{"keepVersions":10,"keepDays":30,"autoCleanup":true}' \
  "$BASE/api/v1/admin/products/mytoken/retention"
# Storage usage, cleanup preview/execute, version deletion and orphan sweep
# Cleanup/sweep default to dryRun=true (preview) when the body is empty, {} or
# dryRun is missing; destructive execution requires explicit {"dryRun":false}.
curl -fsS -b "$JAR" "$BASE/api/v1/admin/products/mytoken/storage"
curl -fsS "${WRITE[@]}" -H 'Content-Type: application/json' -d '{"dryRun":true}' \
  "$BASE/api/v1/admin/products/mytoken/cleanup"
curl -fsS "${WRITE[@]}" -H 'Content-Type: application/json' -d '{"dryRun":false}' \
  "$BASE/api/v1/admin/products/mytoken/cleanup"
curl -fsS "${WRITE[@]}" -X DELETE "$BASE/api/v1/admin/products/mytoken/releases/mac/6.5.7"
#   (all-channel delete: /releases/{platform}/{version}; refused with 409 version_is_latest if any channel's latest references it)
curl -fsS "${WRITE[@]}" -X DELETE "$BASE/api/v1/admin/products/mytoken/releases/mac/stable/6.5.7"
#   (per-channel delete: /releases/{platform}/{channel}/{version}; other channels and legacy shared directories untouched; refused only if that channel's latest references it)
curl -fsS "${WRITE[@]}" -H 'Content-Type: application/json' -d '{"dryRun":true}' \
  "$BASE/api/v1/admin/products/mytoken/sweep"
# Usage analytics (days 1-365, default 30): totals, daily, versions, adoption,
# retention, funnel, downloads/checks, telemetry summary (aggregates only)
curl -fsS -b "$JAR" "$BASE/api/v1/admin/products/mytoken/analytics?days=30"
# Simulate an anonymous heartbeat (public, JSON <= 4 KiB, 120/min/IP -> 429)
curl -fsS -o /dev/null -w '%{http_code}\n' -H 'Content-Type: application/json' \
  -d '{"schemaVersion":1,"product":"mytoken","platform":"mac","installId":"11111111-1111-4111-8111-111111111111","appVersion":"6.6.0","versionCode":0,"arch":"arm64","osVersion":"26.1","locale":"zh-CN"}' \
  "$BASE/api/v1/telemetry"   # 204
```

Analytics data lives under `/srv/app-dist/analytics/` (mode 0700, files 0600):

- `installs/<product>.json` — hashed install records (`installKey =
  sha256(installId)[:32]`); records whose `lastSeen` is older than **365 days**
  are pruned at startup and during batched flush snapshots.
- `daily/<product>/<YYYY-MM-DD>.json` — UTC+8 daily aggregates (active map,
  update events, download/check counters); files older than the **400-day**
  retention window (including today) are removed at startup.

No plaintext IP, `User-Agent` or `installId` is written to these files.
Status-aware access-log policy: only successful public static reads
(`200`/`206`/`304` on `/p/`, `/files/`, `/manifests/`) and a successful exact
`/api/v1/telemetry` 204 omit any client address; non-2xx static/telemetry
responses (including 400/404/405/413/429 and the unknown
`/api/v1/telemetry/` 404) and all other access logs use only the hashed
`client` id (no plaintext `remote`). Telemetry keeps its intentional product
enumeration semantics: malformed product ID → `400 invalid_product`,
syntactically valid but unconfigured product → `404 product_not_found`
(product IDs are public configuration names); the 120/min/IP + 6000/min global
limiter runs before body validation and remains unchanged.
Client IPs used for login/Bearer and telemetry limits, download/check
fingerprints and admin request/outcome logs are derived only from trusted
proxies (`DIST_TRUSTED_PROXIES`, default loopback and replaced when set) using
`X-Real-IP` or right-to-left `X-Forwarded-For`; untrusted peers cannot spoof
them. Go-side server download and update-check
counters are recorded **only when Go serves the static paths**
(`DIST_SERVE_STATIC=true`; required for whole-host Go production / option ②).
In option ① (`false`, OpenResty static alias serves static paths directly)
those two rankings stay empty, no OpenResty log-based counter is configured,
and the template static `limit_req`/`limit_conn`/security headers (plus the
status-gated `Cache-Control` map) are the edge protection. Go's static count
layer never rejects a read: above 120/min/IP + 6000/min global it skips only the
count and still serves 200/206/304/HEAD. Edge nginx limits are stricter: over
`appdist_static_read` (20r/s shared per client-IP bucket, bursts 60/120) nginx
returns 429 HTML, and over server `limit_conn appdist_public_conn 50` (default
status 503, connections not HTTP/2 streams) nginx returns 503 HTML. These edge
errors have no JSON body or `Retry-After`; cache/security headers follow the
matched location: `/files/` and icon errors get `Cache-Control: no-store` via
the status map (`/files/`: API-class headers; icon: landing-class),
`/manifests/` and `/p/` keep `Cache-Control: no-cache` (API vs landing security
headers), and API proxy edge errors (telemetry/login 413/429/503) have no
`Cache-Control` header with API/admin-class security headers. Tune for
NAT/CGNAT shared IPs, parallel Range downloads (one slot per request), and CDN
`set_real_ip_from`/`real_ip_header` (otherwise all users share the CDN IP
bucket and 50-connection budget; see `deploy/README.md` 4.1.8 item 9).
Heartbeat-driven metrics work in both modes. Analytics write failures only log
and never affect downloads, update checks, publish or cleanup.

**PR-2 write-path hardening (ops)**:

- Telemetry/counters are aggregated in memory under a dedicated analytics lock
  and flushed in batches as atomic writes; they never hold the business
  product lock. Defaults: flush every **10s** (`DIST_ANALYTICS_FLUSH_INTERVAL`,
  range 1s–5m) or early after **256** dirty ops (`DIST_ANALYTICS_FLUSH_BATCH`,
  range 1–100000), graceful `SIGINT`/`SIGTERM`/`Close` flush, and admin
  analytics queries flush first. A crash/restart loses at most one flush window
  (default ≤ 10s) of analytics updates; installs/daily schema stays
  `schemaVersion: 1` (old and new binaries can read each other's files).
  Malformed or out-of-range `DIST_ANALYTICS_*` overrides fail startup config
  validation (debounce range 5s–10m; cap ranges 1–1000000, key caps 1–100000;
  max file bytes 1024–1073741824).
- Per-install heartbeat debounce defaults to **30s**
  (`DIST_ANALYTICS_DEBOUNCE`, 5s–10m, 30–60s recommended): repeated identical
  heartbeats within the window are ignored completely — no write and **no
  `lastSeen` update**; after the window elapses `lastSeen` refreshes. Debounce
  also requires the day's Active entry for that install to still exist: if
  Active was evicted/trimmed at cap, the same heartbeat is accepted again (may
  re-add/refresh Active and dirty files). day/version/metadata changes always
  apply. Update events coalesce
  per (installKey, from, to, platform) for 10m and are capped at 4/install/day
  and `DIST_ANALYTICS_MAX_UPDATES` (2000)/day. Install map caps at
  `DIST_ANALYTICS_MAX_INSTALLS` (20000; oldest `lastSeen` evicted); daily Active
  map caps at `DIST_ANALYTICS_MAX_ACTIVE` (20000; LRU while running, ascending
  lexicographic key fallback after restart/load or trimmed-write convergence).
  Check/download key caps are 256/512, and files are hard-capped at
  `DIST_ANALYTICS_MAX_FILE_BYTES` (16 MiB; file-size trim drops oldest updates
  from the head/keeps newest, map keys without timestamps ascending
  lexicographic, and writes trimmed state back to memory). Legacy/preseeded
  over-cap files trim on first load and startup cleanup (startup cleanup also
  rewrites retained documents whose re-encoded size exceeds the byte cap even
  when entry caps are satisfied); any on-disk file above the byte cap is moved
  aside to a unique `<file>.oversized.<YYYYMMDDTHHMMSSZ>` quarantine name
  (reserved atomically with `O_CREATE|O_EXCL` so same-second backups are never
  overwritten) with a throttled WARN and starts from empty (quarantined files
  are excluded from the 400-day cleanup; inspect/archive/remove them per
  deploy README 4.1.8 item 10; check `analytics/installs/*.json` and
  `analytics/daily/*/*.json` sizes/entry counts). If the quarantine rename
  fails, the file is left in place unparsed (bounded memory) and a later
  bounded flush overwrites it; a path that vanished concurrently is not a
  failure; if a raced valid replacement was moved, it is restored with
  no-replace `os.Link`+remove semantics so a newer concurrent write is never
  overwritten; this restore requires same-directory hard-link support, so on
  FAT/exFAT/SMB/FUSE (EPERM/ENOTSUP) the WARN includes the error and the valid
  small file stays at `.oversized.<timestamp>` for manual recovery while the
  live day starts empty until the next flush; the WARN states this. Limit/eviction/trim/rate-skip
  warnings are throttled (10s, keys include product) and log only bounded
  metadata (`product`, `date`, `platform`, `limit`, `max_bytes`, `remaining`,
  `endpoint`, `limit_per_minute`, `kind`, `size`, `error`; never plaintext
  IP/UA/installId). Small precision loss from debounce/coalescing/caps is
  accepted.
- Go public-path limits: telemetry 120/min/IP sliding + 6000/min global
  (`429 rate_limited` JSON + `Retry-After`); static download/check counting
  120/min/IP + 6000/min global, over limit only the count is skipped and the
  file/manifest is still served (GET 200 / Range 206 / 304 / HEAD intact).
  Only actual 200 responses are counted; 304 conditional GETs, 416, HEAD,
  Range requests (including 206; Range never attaches the counter hook, a
  defensive 206 status branch remains) and other non-success responses are
  not counted.
  Check versions accept `MyToken/<semver>` and `<product>/<semver>` when
  published or in the bounded observed whitelist (first 64 arbitrary valid
  semver versions/platform, first-come-first-served), otherwise `unknown`;
  User-Agent strings >512 bytes are treated as `unknown` before parsing, and
  the counter rate limits plus 10-minute dedupe run before User-Agent parsing
  (throttled/deduped checks do no UA regex/whitelist work).
  Rotating User-Agent cannot bypass fingerprints (`IP+path[+source]`, UA
  excluded).
- Analytics queries (`GET .../analytics?days=N`) load only the daily files
  that can affect the response: the query window, the fixed last 30 calendar
  days for `activeInstalls`, and each stable release's adoption range from its
  publish day (clamped to the 400-day retention start) through today. Older or
  future files outside that union are skipped without read/parse/query-time
  quarantine; in-range corrupt files are logged and skipped, and response
  fields/values are unchanged (startup cleanup still scans all retained files).
- Rollback/debug switches (all optional in `deploy/dist-publisher.env.example`):
  `DIST_ANALYTICS_SYNC_WRITES=true` returns to immediate synchronous flushes
  (still debounced/normalized/capped); `DIST_ANALYTICS_COUNTS_ENABLED=false`
  disables Go download/check counting while still serving static reads and
  telemetry. Defaults are the hardened batched path. See
  [`deploy/README.md`](../deploy/README.md) section 4.1.8 for the PR-2 online
  OpenResty difference list and `docs/protocol.md` §5.13/§6.1/§11 for exact
  semantics.

Automatic cleanup runs once at startup and after every publish for products
with `autoCleanup=true`; retention is evaluated per `(platform, channel)`, so
only the channel copies outside that channel's policy (newest `keepVersions`,
within `keepDays` when enabled, or that channel's `latest.json`) are removed
from that channel's `manifests/` and its channel-isolated
`files/<product>/<platform>/<channel>/<version>/` directory. Cleanup/deletion
runs under the per-product lock, rejects symlinks/out-of-root paths, and never
deletes a version a selected channel's `latest.json` references; legacy shared
`files/<product>/<platform>/<version>/` directories are never deleted by
cleanup/sweep.

## Health & logs

```bash
curl -fsS http://127.0.0.1:8081/api/v1/health       # on the ECS host
sudo journalctl -u dist-publisher -n 100 --no-pager  # no tokens/passwords/query/UA; non-2xx/non-static logs use hashed client IDs; only successful static (200/206/304) and exact telemetry 204 logs omit the client (retention is host journald/log-rotation policy)
sudo systemctl restart dist-publisher                # after env changes

# Docker Compose
docker compose -f deploy/docker-compose.yml ps
docker compose -f deploy/docker-compose.yml logs -n 100 dist-publisher
docker compose -f deploy/docker-compose.yml up -d --force-recreate   # after env changes
```

Security response headers (CSP, `X-Frame-Options`, `Referrer-Policy`,
`Permissions-Policy`, HSTS on HTTPS, `nosniff`; no CORS) are emitted per path
class by the Go server and by `deploy/openresty/app-dist.conf`. Verify over
HTTPS with `curl -sSI` on `/admin/`, `/p/<product>/`, `/api/v1/health`,
`/files/...` and `/manifests/...`; plain HTTP must not carry
`Strict-Transport-Security`. When the online OpenResty config differs from the
repository template, sync it using the checklist in
[`deploy/README.md`](../deploy/README.md) section 4.1.8 (including the
`limit_req_zone zone=admin_login` + exact `/api/v1/admin/login` throttle, and
the PR-2 public-path zones `appdist_telemetry` / `appdist_static_read` /
`appdist_public_conn`, exact `/api/v1/telemetry` location, static
`limit_req`/`limit_conn`, tightened timeouts, and the PR-4 static
`disable_symlinks on from=/srv/app-dist` directive for option ① alias
locations — see the PR-2/PR-4 difference lists in 4.1.8); do not edit
production from the repository. In whole-host Go mode (`DIST_SERVE_STATIC=true`)
Go performs the Lstat/dotfile/symlink/regular-file checks itself with
`os.Root` handles, `os.SameFile` inode checks and `O_NONBLOCK` final opens
(root/intermediate/final symlink or FIFO swap races rejected); admin SPA
asset extensions stay synced with `check-dist` and `index.html` is opened once
for `/admin/`/SPA fallback. Set `DIST_BASE_URL` (empty logs an unconditional
startup warning, including for loopback development, with untrusted-proxy/
cookie consequences) and optionally
tune `DIST_SMALL_BODY_READ_TIMEOUT` (default 15s, range 1s-5m; entry default
for all body-bearing requests, including early returns and upload drain; keep
it ≤ the matching location's `proxy_read_timeout` — login/telemetry 30s,
`/api/` 180s — or raise the proxy timeouts together to avoid an nginx 504
before Go's deadline).
Deployment check: `DIST_ADMIN_STATIC_DIR` and
`<DataDir>/{files,manifests,public/p}` must not be symlinks — symlinked roots
yield `/admin/` 503 and static 404 under PR-4 L-03 defense; a symlink at
`DataDir` itself is unaffected.

**Analytics troubleshooting (sample logs/actions):**

- `analytics installs folder/daily file exceeds size limit` / `... limit
  reached; evicting/dropping ...` / `exceeded configured limits on load` —
  hard caps, legacy load/cleanup convergence, or the 16 MiB file safety net
  engaged; files stay bounded by design. Verify `DIST_ANALYTICS_MAX_*` within
  accepted ranges if legitimate traffic exceeds caps.
- `analytics file exceeds max file bytes; moved aside as .oversized quarantine
  file` — on-disk file was above `DIST_ANALYTICS_MAX_FILE_BYTES`; it was
  renamed to a unique `<file>.oversized.<YYYYMMDDTHHMMSSZ>` name (numeric
  suffix if needed) and that state started empty. Inspect sizes/entry counts
  (`analytics/installs/*.json`, `analytics/daily/*/*.json`), then archive or
  delete `.oversized.<timestamp>` files; they are excluded from the 400-day
  cleanup. See `deploy/README.md` 4.1.8 item 10. If the log says `could not be
  moved aside; left in place unparsed`, the original stays on disk and a later
  bounded flush overwrites it atomically.
- `... counting rate limited; skipping count` — the Go layer still served the
  request; only the counter was skipped for the per-IP/global window.
  Separately, edge nginx static `limit_req` 429 or `limit_conn` 503 rejects the
  request as HTML before Go (no `Retry-After`); tune NAT/CGNAT, parallel Range,
  CDN `real_ip` per `deploy/README.md` 4.1.8 item 9.
- `failed to record analytics download/check` or `failed to write analytics
  daily file` — analytics write failed (disk/permissions/blocker); public
  responses are unaffected. Check `<DataDir>/analytics` ownership/mode
  (0700/0600) and disk space; pending batches retry on the next flush.
- To return to immediate synchronous writes for diagnosis/config rollback,
  set `DIST_ANALYTICS_SYNC_WRITES=true` and restart; whole-host Go production
  and local dev use `DIST_SERVE_STATIC=true` (required online for Go-side
  protections to be effective), while `DIST_ANALYTICS_COUNTS_ENABLED=false` is
  the fastest way to stop counter writes without touching OpenResty.

## Token rotation

For registry products created in the console/API, rotate from the management
console or `POST /api/v1/admin/products/{product}/token/rotate`: the new token
is returned once, only its SHA-256 hash is stored in
`/srv/app-dist/products/<product>.json`, and the old token stops working
immediately (no restart needed). Update the CI secret (`DIST_PUBLISH_TOKEN`)
with the new plaintext token.

For env-managed products (`DIST_TOKENS`), the API returns
`409 env_managed_product`; rotate through the environment instead:

1. Generate new token + hash: `printf '%s' "$NEW_TOKEN" | sha256sum`.
2. Update `DIST_TOKENS` in `/etc/app-dist/dist-publisher.env` (mode 600).
   Docker Compose: `deploy/dist-publisher.env`.
3. `sudo systemctl restart dist-publisher`.
   Docker Compose: `docker compose -f deploy/docker-compose.yml up -d --force-recreate`.
4. Update the GitHub Actions secret (`DIST_PUBLISH_TOKEN`).
5. Confirm publish works and the old token gets `401`.

## Backup & rollback (summary)

- Back up `/srv/app-dist/manifests`, `/srv/app-dist/profiles`,
  `/srv/app-dist/products` (registry token hashes, mode 600),
  `/srv/app-dist/settings` (retention policies), `/srv/app-dist/analytics`
  (anonymous usage aggregates/hashed installs; 365/400-day self-pruning) and
  `/srv/app-dist/public` daily (profiles hold product names/taglines/links and
  icon references; uploaded icons live under `public/p/<product>/assets/`),
  `/srv/app-dist/files` periodically, and `/etc/app-dist/dist-publisher.env`
  root-only.
- **Analytics note**: `analytics/installs/` keeps install records for 365 days
  and `analytics/daily/` keeps UTC+8 daily files for 400 days; both are
  recreated automatically if missing. Download/update-check counters require Go
  to serve the static paths (`DIST_SERVE_STATIC=true`; required for whole-host
  Go production / option ②); option ① with `false` only populates
  heartbeat-based metrics and relies on OpenResty static edge protections
  (option ② whole-host Go nginx must remove/omit template static alias/icon
  blocks because they outrank `location /`).
  Batched analytics writes can lose at most one flush window (default 10s) on a
  crash; graceful shutdown/query flush first; repeated identical heartbeats
  inside the debounce window are ignored without updating `lastSeen` until the
  window elapses (unless the day's Active entry was evicted/trimmed at cap,
  in which case the heartbeat is accepted again). Analytics files stay schemaVersion 1 and are backward/forward
  readable; restoring an older backup is safe (legacy over-cap files trim on
  load/startup; files above the byte cap are moved to
  `.oversized.<timestamp>`). Backup
  failures or restoring `analytics/` never break publishing, downloads or
  update checks.
- **Retention warning**: automatic cleanup (default on: keep newest 5 versions
  per `(platform, channel)` plus that channel's latest; optional `keepDays`)
  deletes older version manifests and channel-isolated installers
  (`/srv/app-dist/files/<product>/<platform>/<channel>/<version>/`) at startup
  and after every publish. Legacy shared `files/<product>/<platform>/<version>/`
  directories are never deleted or counted. Archive older versions in your
  backup pipeline, or raise `keepVersions`/`keepDays` / set `autoCleanup=false`
  via `PUT /api/v1/admin/products/{product}/retention` before relying on old
  installers.
- PR-6 contract cleanup rollback: revert the PR-6 commit(s) with no data/
  schema migration. Behavior that reverts with the binary: `minSupportedVersion`
  equal-to-version becomes accepted again on public publish; cleanup/sweep
  empty/`{}`/missing `dryRun` defaults to preview (`true`) only in the new
  binary (old binary treats them as execute); unauthenticated admin wrong-method
  responses revert from uniform 401 to 405; telemetry `/api/v1/telemetry/`
  remains unknown 404; status-aware log client omission and TLS precedence
  revert; static resolution returns to Lstat-based checks and quarantine
  restore to plain rename. Reverting also restores `scripts/publish-dist.sh`
  pre-PR-6 behavior (trailing-newline loss, accepting option-like `--*` values
  and empty host ports) and `docker-publish.yml` to no tag-ancestry check; CI
  workflow comments revert with `.github/workflows/ci.yml`. Release
  `analytics` JSON/schema unchanged. No
  OpenResty template change is required for PR-6 (repository template
  unchanged; PR-2/PR-4 zones/`disable_symlinks` remain authoritative); do not
  roll back online OpenResty unless reverting those PRs together.
- Deployment rollback: remove `app-dist.conf` from the OpenResty include dir,
  `openresty -t && openresty -s reload`, then `systemctl disable --now
  dist-publisher`; keep `/srv/app-dist` for inspection. Docker Compose:
  `docker compose -f deploy/docker-compose.yml down` keeps `/srv/app-dist` and
  `deploy/dist-publisher.env`; roll back by starting a previous image tag
  (`DIST_IMAGE_TAG=... up -d --no-build`, pulling a previous published tag
  with `DIST_IMAGE_REPO=<DOCKERHUB_USERNAME>/applish` first, or
  rebuild from an older commit). To revert only the login throttle in a kept
  OpenResty config, delete the `limit_req_zone zone=admin_login` line **and**
  the exact `location = /api/v1/admin/login` block together (keep `/api/`),
  then `openresty -t && openresty -s reload`; reverting admin auth also needs
  the legacy env note from section 4.1.8 of `deploy/README.md` (no data/schema
  migration, admins re-login once). Rolling the Go binary back to pre-PR-3 is
  emergency-only: the old binary only has the per-IP 10/5-minute limiter (no
  account/global backoff, no atomic in-flight reservations, no Argon2
  concurrency bound, and Bearer verification bypasses login rate limiting), so
  H-1/H-2 weaknesses return.
- PR-2 analytics hardening rollback: first prefer configuration switches
  (`DIST_ANALYTICS_SYNC_WRITES=true` for immediate synchronous writes still
  debounced/capped, or `DIST_ANALYTICS_COUNTS_ENABLED=false` to disable
  download/check counting); schema/API are backward compatible so rolling back
  the binary needs no data migration (old binaries rewrite per request and
  reintroduce H-01/H-02 write amplification — emergency-only). Before rolling
  back, back up/inspect `<DataDir>/analytics/` and any
  `<file>.oversized.<timestamp>` files if needed (the hardened binary may have trimmed legacy over-cap files or
  quarantined oversized files, and rollback does not restore that state). Keep
  the new
  OpenResty config with an older backend if you are only rolling back the Go
  binary (exact telemetry/login locations still proxy to the same `/api/`
  backend; static aliases still serve the same paths). If reverting the
  OpenResty template as well, remove the PR-2 zones (`appdist_telemetry`,
  `appdist_static_read`, `appdist_public_conn`), exact telemetry location,
  static `limit_req`, status map `$appdist_static_immutable_cache_control` plus
  its two `add_header Cache-Control` references, and server `limit_conn`
  together, then `openresty -t && openresty -s reload` (a dangling zone/map/
  variable reference fails validation).
- See [`deploy/README.md`](../deploy/README.md) for exact commands.

## Related documents

- [`docs/protocol.md`](protocol.md) — manifest schema, public + management
  API, error codes, URL rules, landing page rules, security model.
- [`deploy/README.md`](../deploy/README.md) — reconnaissance, installation,
  OpenResty/systemd setup, backup, rollback.
