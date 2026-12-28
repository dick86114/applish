#!/usr/bin/env bash
# Regression checks for scripts/publish-dist.sh:
#   * pure-bash JSON fallback (no jq/python3), run under every available
#     locale (C and UTF-8), covering C1 controls U+0080-U+009F, C0 controls
#     0x01-0x1f, DEL 0x7f, quotes/backslashes, newlines/tabs, CJK, emoji and
#     empty input;
#   * local http:// host/port policy (valid port allowed, malformed/non-local
#     rejected) using a stub curl so no network request is made;
#   * missing option-value usage errors (exit 2 with a message).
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
for candidate in en_US.UTF-8 C.UTF-8 C; do
  if [[ "$candidate" == "C" ]] || has_locale "$candidate"; then
    locales+=("$candidate")
  fi
done

for locale_name in "${locales[@]}"; do
  for case_name in all empty plain; do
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
  case "$1" in
    --output) out="$2"; shift 2 ;;
    *) shift ;;
  esac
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
done

# ---- missing option values --------------------------------------------------
for opt in --base-url --token --product --version; do
  set +e
  output="$(PATH="$stub_curl_bin:$PATH" DIST_TOKEN=test-token GITHUB_OUTPUT='' "$SCRIPT" "$opt" 2>&1)"
  rc=$?
  set -e
  [[ $rc -eq 2 ]] || fail "missing value for $opt: expected exit 2, got $rc: $output"
  [[ "$output" == *"$opt requires a value"* ]] || fail "missing value for $opt: expected message, got: $output"
done

printf 'test-publish-dist.sh: OK (locales: %s; JSON cases: all/empty/plain; URL accept: 7; URL reject: 13; missing-value options: 4)\n' "${locales[*]}"
