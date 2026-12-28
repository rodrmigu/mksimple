#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
VERSION_FILE="${ROOT_DIR}/VERSION"
PY_FILE="${ROOT_DIR}/indexer/mksimple.py"
HTML_FILE="${ROOT_DIR}/web/index.html"

usage() {
  cat <<'EOF'
Usage:
  scripts/set-version.sh <version>   Set project version (e.g. 0.1.0-alpha.1)
  scripts/set-version.sh --check     Verify VERSION, mksimple.py, and index.html match
EOF
}

validate_semver() {
  local ver="$1"
  if [[ ! "$ver" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]]; then
    echo "Error: invalid SemVer '$ver' (expected e.g. 0.1.0-alpha.1 or 1.0.0)" >&2
    exit 1
  fi
}

check_sync() {
  if [[ ! -f "$VERSION_FILE" ]]; then
    echo "Error: VERSION file not found at $VERSION_FILE" >&2
    exit 1
  fi

  local expected
  expected="$(tr -d '[:space:]' < "$VERSION_FILE")"
  validate_semver "$expected"

  python3 - "$expected" "$PY_FILE" "$HTML_FILE" <<'PY'
import re
import sys
from pathlib import Path

expected, py_path, html_path = sys.argv[1], Path(sys.argv[2]), Path(sys.argv[3])
errors = []

py_text = py_path.read_text(encoding="utf-8")
m = re.search(r'^APP_VERSION\s*=\s*"([^"]+)"', py_text, re.MULTILINE)
if not m or m.group(1) != expected:
    errors.append(f"{py_path.name}: APP_VERSION={m.group(1) if m else '<missing>'} (expected {expected})")

html_text = html_path.read_text(encoding="utf-8")
checks = [
    ("meta mksimple-version", r'<meta name="mksimple-version" content="([^"]+)">'),
    ("JS APP_VERSION", r"const APP_VERSION = '([^']+)';"),
    ("sidebar footer", r'id="app-version-label"[^>]*>mksimple v([^<]+)<'),
]
for label, pattern in checks:
    hm = re.search(pattern, html_text)
    if not hm or hm.group(1) != expected:
        errors.append(f"{html_path.name} ({label}): {hm.group(1) if hm else '<missing>'} (expected {expected})")

if errors:
    print("Version mismatch detected:", file=sys.stderr)
    for err in errors:
        print(f"  - {err}", file=sys.stderr)
    sys.exit(1)

print(f"OK: all files are in sync at v{expected}")
PY
}

set_version() {
  local raw="$1"
  local ver="${raw#v}" # Allow passing v0.1.0-alpha.1 or 0.1.0-alpha.1
  validate_semver "$ver"

  printf '%s\n' "$ver" > "$VERSION_FILE"

  python3 - "$ver" "$PY_FILE" "$HTML_FILE" <<'PY'
import re
import sys
from pathlib import Path

ver, py_path, html_path = sys.argv[1], Path(sys.argv[2]), Path(sys.argv[3])

py_text = py_path.read_text(encoding="utf-8")
new_py, n = re.subn(
    r'^(APP_VERSION\s*=\s*)"[^"]+"',
    rf'\g<1>"{ver}"',
    py_text,
    count=1,
    flags=re.MULTILINE,
)
if n != 1:
    sys.exit(f"Error: could not locate APP_VERSION in {py_path}")
py_path.write_text(new_py, encoding="utf-8")

html_text = html_path.read_text(encoding="utf-8")
replacements = [
    (r'(<meta name="mksimple-version" content=")[^"]+(">)', rf'\g<1>{ver}\g<2>', "meta tag"),
    (r"(const APP_VERSION = ')[^']+(';)", rf"\g<1>{ver}\g<2>", "JS APP_VERSION"),
    (r'(id="app-version-label"[^>]*>mksimple v)[^<]+(<)', rf'\g<1>{ver}\g<2>', "sidebar footer"),
]
for pattern, repl, label in replacements:
    html_text, count = re.subn(pattern, repl, html_text, count=1)
    if count != 1:
        sys.exit(f"Error: could not locate {label} in {html_path}")
html_path.write_text(html_text, encoding="utf-8")
PY

  echo "Updated project version to ${ver}:"
  echo "  - VERSION"
  echo "  - indexer/mksimple.py"
  echo "  - web/index.html"
  echo "  (cmd/mksimple/mksimple.go embeds VERSION automatically via version.go)"
}

if [[ $# -ne 1 ]]; then
  usage >&2
  exit 1
fi

case "$1" in
  -h|--help)
    usage
    ;;
  --check)
    check_sync
    ;;
  *)
    set_version "$1"
    check_sync
    ;;
esac
