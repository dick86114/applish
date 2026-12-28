#!/usr/bin/env bash
# Regression checks for scripts/publish-dist.sh:
#   * pure-bash JSON fallback (no jq/python3), run under every available
#     locale (C and UTF-8), covering C1 controls U+0080-U+009F, C0 controls
#     0x01-0x1f, DEL 0x7f, quotes/backslashes, newlines/tabs, trailing newlines,
#     CJK, emoji and empty input;
#   * full-script E2E with jq/python3 absent from PATH and a stub curl;
#   * local http:// host/port policy (valid port allowed, malformed/non-local/
#     empty-port rejected) using a stub curl so no network request is made;
#   * missing option-value usage errors (exit 2 with a message) for all 16
#     value-taking options, including option-like next tokens.
#
# Run with bash 3.2 or 5: `bash scripts/test-publish-dist.sh` (CI's
# "Publish script checks" job; also part of local verification).
# Requires python3 for test input generation and JSON parsing.

set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
SCRIPT="$ROOT/scripts/publish-dist.sh"

command -v python3 >/dev/null 2>&1 || {
  echo "test-publish-dist.sh: python3 is required" >&2
  exit 2
}

tmpdir="$(mktemp -d "${TMPDIR:-/tmp}/test-publish-dist.XXXXXX")"
cleanup() { rm -rf "$tmpdir"; }
trap cleanup EXIT INT TERM

fail() {
  printf 'FAIL: %s\n' "$*" >&2
  exit 1
}

help_output="$("$SCRIPT" --help 2>&1)"
[[ "$help_output" == *"DIST_TOKEN"* ]] || fail "--help missing DIST_TOKEN env alternative: $help_output"
[[ "$help_output" == *"Values beginning with '--' are rejected"* ]] || fail "--help missing option-like value note: $help_output"
[[ "$help_output" == *"DIST_BASE_URL=https://download.example.com"* ]] || fail "--help missing env-only example: $help_output"
[[ "$help_output" == *"DIST_PLATFORM=mac DIST_ARCH=arm64"* ]] || fail "--help env-only example missing DIST_ARCH (required for mac): $help_output"

# Extract json_escape from publish-dist.sh for direct fallback testing.
json_escape_src="$(awk '/^# json_escape reads stdin/{flag=1} flag{print} /^json_string\(\)/{exit}' "$SCRIPT" | sed '$d')"
[[ -n "$json_escape_src" ]] || fail "could not extract json_escape from $SCRIPT"

# ---- pure-bash JSON fallback ------------------------------------------------
python3 - "$tmpdir" <<'PY'
import os
import sys

out = sys.argv[1]
cases = {
    # All byte classes the fallback handles: C0 controls (incl. \n \r \t),
    # DEL, every C1 control U+0080-U+009F (multi-byte in UTF-8), CJK, emoji,
    # quotes and backslashes.
    "all": (
        "start\n\r\t"
        + "".join(chr(c) for c in range(0x01, 0x20))
        + "\x7f"
        + "".join(chr(c) for c in range(0x80, 0xA0))
        + "\u4e2d\u6587\u6d4b\u8bd5"
        + "\U0001f600\U0001f680"
        + ' "quotes" \\backslash\\ end'
    ),
    "empty": "",
    "plain": "plain ASCII notes",
    "trailing": "line1\nline2\n\n",
}
for name, text in cases.items():
    with open(os.path.join(out, name + ".jsonin"), "wb") as fh:
        fh.write(text.encode("utf-8"))
PY

cat_bin="$(command -v cat)"
stub_json_bin="$tmpdir/json-stub"
mkdir -p "$stub_json_bin"
ln -s "$cat_bin" "$stub_json_bin/cat"

has_locale() {
  local want available
  want="$(printf '%s' "$1" | tr '[:upper:]' '[:lower:]' | tr -d '-')"
  available="$(LC_ALL=C locale -a 2>/dev/null | tr '[:upper:]' '[:lower:]' | tr -d '-')"
  grep -qx "$want" <<<"$available"
}

locales=()
utf8_found=false
for candidate in en_US.UTF-8 C.UTF-8 C; do
  if [[ "$candidate" == "C" ]] || has_locale "$candidate"; then
    locales+=("$candidate")
    if [[ "$candidate" != "C" ]]; then
      utf8_found=true
    fi
  fi
done
if [[ "$utf8_found" != true ]]; then
  printf 'test-publish-dist.sh: warning: no UTF-8 locale available (checked en_US.UTF-8, C.UTF-8); only the C locale fallback path is exercised (C1/multibyte UTF-8 pass-through not covered here)\n' >&2
fi

for locale_name in "${locales[@]}"; do
  for case_name in all empty plain trailing; do
    out_file="$tmpdir/$case_name.$locale_name.out"
    (
      export LC_ALL="$locale_name"
      PATH="$stub_json_bin"
      eval "$json_escape_src"
      json_escape < "$tmpdir/$case_name.jsonin" > "$out_file"
    ) || fail "json fallback failed (locale=$locale_name case=$case_name)"
    python3 - "$tmpdir/$case_name.jsonin" "$out_file" "$locale_name" "$case_name" <<'PY' || exit 1
import json
import sys

src = open(sys.argv[1], "rb").read().decode("utf-8")
raw = open(sys.argv[2], "rb").read()
try:
    data = json.loads(raw)
except Exception as exc:
    raise SystemExit(f"FAIL: invalid JSON (locale={sys.argv[3]} case={sys.argv[4]}): {exc}; raw={raw!r}")
if not isinstance(data, str) or data != src:
    raise SystemExit(
        f"FAIL: fallback mismatch (locale={sys.argv[3]} case={sys.argv[4]}): "
        f"got={data!r} want={src!r} raw={raw!r}"
    )
PY
  done
done

# ---- URL policy (stub curl; no network) -------------------------------------
dummy_file="$tmpdir/MyToken-0.0.1.dmg"
printf 'test payload\n' > "$dummy_file"
stub_curl_bin="$tmpdir/curl-stub"
mkdir -p "$stub_curl_bin"
cat > "$stub_curl_bin/curl" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
out=""
while [ "$#" -gt 0 ]; do
  if [ "$1" = "--output" ] && [ "$#" -ge 2 ]; then
    out="$2"; shift 2; continue
  fi
  if [ "$1" = "--form" ] && [ "$#" -ge 2 ]; then
    val="$2"
    case "$val" in
      manifest=*)
        src="${val#manifest=}"
        if [[ "$src" == \<* ]]; then
          src="${src#<}"
          if [ -n "${STUB_MANIFEST_CAPTURE:-}" ]; then
            cat "$src" > "$STUB_MANIFEST_CAPTURE"
          fi
        fi
        ;;
    esac
    shift 2; continue
  fi
  shift
done
if [ -n "$out" ]; then
  printf '%s' '{"manifestURL":"https://download.example.com/manifests/mytoken/mac/stable/latest.json","landingURL":"https://download.example.com/p/mytoken/"}' > "$out"
fi
printf '201'
STUB
chmod +x "$stub_curl_bin/curl"

run_publish() {
  local url="$1"
  PATH="$stub_curl_bin:$PATH" DIST_TOKEN=test-token GITHUB_OUTPUT='' \
    "$SCRIPT" --base-url "$url" --product mytoken --platform mac \
    --version 0.0.1 --arch arm64 --file "$dummy_file" 2>&1
}

# The --help env-only example must work verbatim from a directory containing
# ./app.dmg (mac requires DIST_ARCH).
env_example_dir="$tmpdir/env-example"
mkdir -p "$env_example_dir"
cp "$dummy_file" "$env_example_dir/app.dmg"
set +e
env_example_output="$(cd "$env_example_dir" && PATH="$stub_curl_bin:$PATH" \
  DIST_BASE_URL=https://download.example.com DIST_TOKEN=example-token \
  DIST_PRODUCT=mytoken DIST_PLATFORM=mac DIST_ARCH=arm64 \
  DIST_VERSION=6.5.8 DIST_FILE=./app.dmg "$SCRIPT" 2>&1)"
env_example_rc=$?
set -e
[[ $env_example_rc -eq 0 ]] || fail "--help env-only example exited $env_example_rc: $env_example_output"
[[ "$env_example_output" == *"Published mytoken/mac/stable 6.5.8"* ]] || fail "--help env-only example output missing Published line: $env_example_output"

url_accept=0
url_reject=0
for url in \
  "https://download.example.com" \
  "http://localhost" \
  "http://localhost:8080" \
  "http://LOCALHOST:8080" \
  "http://127.0.0.1:80" \
  "http://[::1]:443" \
  "http://[::1]"; do
  set +e
  output="$(run_publish "$url")"
  rc=$?
  set -e
  [[ $rc -eq 0 ]] || fail "expected accept for $url (rc=$rc): $output"
  [[ "$output" == *"Published mytoken/mac/stable 0.0.1"* ]] || fail "expected publish output for $url: $output"
  url_accept=$((url_accept + 1))
done

for url in \
  "http://example.com" \
  "http://localhost.evil.com" \
  "http://127.0.0.1.evil.com" \
  "http://localhost:8080.evil.com" \
  "http://127.0.0.1:80.evil.com" \
  "http://[::1]:443.evil.com" \
  "http://[::1].evil.com" \
  "http://localhost:65536" \
  "http://localhost:0" \
  "http://localhost:abc" \
  "http://localhost:" \
  "http://localhost:/x" \
  "http://127.0.0.1:" \
  "http://[::1]:" \
  "http://[::1]:/x" \
  "http://localhost@" \
  "http://localhost@evil.com" \
  "ftp://example.com"; do
  set +e
  output="$(run_publish "$url")"
  rc=$?
  set -e
  [[ $rc -eq 2 ]] || fail "expected exit 2 for $url (rc=$rc): $output"
  [[ "$output" == *"publish-dist.sh: error:"* ]] || fail "expected error message for $url: $output"
  [[ "$output" != *"Published "* ]] || fail "rejected URL $url reached publish: $output"
  [[ "$output" != *"test-token"* ]] || fail "rejected URL $url leaked the token in output: $output"
  url_reject=$((url_reject + 1))
done

# ---- full script E2E with no jq/python3 in PATH (stub curl) -----------------
nojson_bin="$tmpdir/nojson-bin"
mkdir -p "$nojson_bin"
for tool in bash cat basename mktemp rm tr wc awk sha256sum shasum openssl sed head chmod cp; do
  tool_path="$(command -v "$tool" 2>/dev/null || true)"
  if [[ -n "$tool_path" ]]; then
    ln -s "$tool_path" "$nojson_bin/$tool"
  fi
done
cp "$stub_curl_bin/curl" "$nojson_bin/curl"
chmod +x "$nojson_bin/curl"
[[ ! -e "$nojson_bin/jq" && ! -e "$nojson_bin/python3" ]] || fail "no-jq/python3 test PATH unexpectedly contains jq/python3"
bash_bin="$(command -v bash)"
nojson_tmp="$tmpdir/nojson-tmp"
mkdir -p "$nojson_tmp"
nojson_notes="$tmpdir/nojson-notes.txt"
python3 - "$nojson_notes" <<'PY'
import sys

text = "first line\nC1:\u0080\n\u4e2d\u6587 \U0001f600\n\n"
open(sys.argv[1], "wb").write(text.encode("utf-8"))
PY
nojson_capture="$tmpdir/nojson-manifest.json"
e2e_locale="${locales[0]}"
set +e
nojson_output="$(TMPDIR="$nojson_tmp" PATH="$nojson_bin" LC_ALL="$e2e_locale" \
  DIST_TOKEN=test-token GITHUB_OUTPUT='' STUB_MANIFEST_CAPTURE="$nojson_capture" \
  "$bash_bin" "$SCRIPT" --base-url "http://localhost:8080" --product mytoken \
  --platform mac --version 0.0.1 --arch arm64 --file "$dummy_file" \
  --notes-file "$nojson_notes" 2>&1)"
nojson_rc=$?
set -e
[[ $nojson_rc -eq 0 ]] || fail "no-jq/python3 full E2E exited $nojson_rc: $nojson_output"
[[ "$nojson_output" == *"Published mytoken/mac/stable 0.0.1"* ]] || fail "no-jq/python3 full E2E output missing Published line: $nojson_output"
[[ -s "$nojson_capture" ]] || fail "no-jq/python3 full E2E stub curl did not capture the manifest"
python3 - "$nojson_notes" "$nojson_capture" <<'PY' || exit 1
import json
import sys

expected = open(sys.argv[1], "r", encoding="utf-8").read()
manifest = json.load(open(sys.argv[2], "r", encoding="utf-8"))
if manifest.get("notes") != expected:
    raise SystemExit(f"FAIL: no-jq/python3 E2E notes mismatch: got={manifest.get('notes')!r} want={expected!r}")
for key in ("product", "platform", "channel", "version", "assets"):
    if key not in manifest:
        raise SystemExit(f"FAIL: no-jq/python3 E2E manifest missing {key!r}: {manifest!r}")
PY

# ---- missing option values --------------------------------------------------
value_opts=(
  --base-url --token --product --platform --channel --version --version-code
  --arch --file --notes-file --notes --mandatory --release-page-url --timeout
  --historical --allow-replace
)
[[ ${#value_opts[@]} -eq 16 ]] || fail "expected 16 value-taking options, got ${#value_opts[@]}"
missing_values_checked=0
for opt in "${value_opts[@]}"; do
  set +e
  output="$(PATH="$stub_curl_bin:$PATH" DIST_TOKEN=test-token GITHUB_OUTPUT='' "$SCRIPT" "$opt" 2>&1)"
  rc=$?
  set -e
  [[ $rc -eq 2 ]] || fail "missing value for $opt: expected exit 2, got $rc: $output"
  [[ "$output" == *"$opt requires a value"* ]] || fail "missing value for $opt: expected message, got: $output"

  # An option-like next token must be rejected as a missing value instead of
  # being consumed as the value (nit-6).
  set +e
  output="$(PATH="$stub_curl_bin:$PATH" DIST_TOKEN=test-token GITHUB_OUTPUT='' "$SCRIPT" "$opt" --next-option-secret 2>&1)"
  rc=$?
  set -e
  [[ $rc -eq 2 ]] || fail "option-like value for $opt: expected exit 2, got $rc: $output"
  [[ "$output" == *"$opt requires a value"* ]] || fail "option-like value for $opt: expected missing-value message, got: $output"
  missing_values_checked=$((missing_values_checked + 2))
done

# Mis-ordered --base-url --token SECRET must not echo the trailing secret.
set +e
output="$(PATH="$stub_curl_bin:$PATH" GITHUB_OUTPUT='' "$SCRIPT" --base-url --token top-secret-token-value 2>&1)"
rc=$?
set -e
[[ $rc -eq 2 ]] || fail "mis-ordered --base-url --token: expected exit 2, got $rc: $output"
[[ "$output" == *"--base-url requires a value"* ]] || fail "mis-ordered --base-url --token: expected missing-value message, got: $output"
[[ "$output" != *"top-secret-token-value"* ]] || fail "mis-ordered --base-url --token echoed the trailing secret: $output"

printf 'test-publish-dist.sh: OK (locales: %s; JSON cases: all/empty/plain/trailing; no-jq/python3 E2E: %s; URL accept: %d; URL reject: %d; missing-value options: 16 (checked %d cases))\n' \
  "${locales[*]}" "$e2e_locale" "$url_accept" "$url_reject" "$missing_values_checked"
