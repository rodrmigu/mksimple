#!/usr/bin/env bash
set -euo pipefail

# Sync README.md to Docker Hub repository Overview (full_description),
# rewriting relative screenshot and repo links to GitHub URLs so they render on Docker Hub.
#
# Usage:
#   ./scripts/push-dockerhub-readme.sh [--dry-run]
#
# Authentication (in order of precedence):
#   1. DOCKERHUB_TOKEN (or DOCKERHUB_PASSWORD) env var + DOCKERHUB_USER (default: rodrmigu)
#   2. Saved credentials from `buildah login -u rodrmigu docker.io` / `docker login`

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
README_FILE="${README_FILE:-$ROOT_DIR/README.md}"
DOCKERHUB_USER="${DOCKERHUB_USER:-rodrmigu}"
IMAGE_NAME="${IMAGE_NAME:-mksimple}"
GITHUB_REPO="${GITHUB_REPO:-rodrmigu/mksimple}"
GITHUB_BRANCH="${GITHUB_BRANCH:-main}"
DRY_RUN=0

for arg in "$@"; do
  case "$arg" in
    --dry-run|-n)
      DRY_RUN=1
      ;;
    --help|-h)
      sed -n '3,14p' "$0" | sed 's/^# \{0,1\}//'
      exit 0
      ;;
    *)
      echo "Unknown option: $arg" >&2
      exit 1
      ;;
  esac
done

if [ ! -f "$README_FILE" ]; then
  echo "Error: README file not found at $README_FILE" >&2
  exit 1
fi

exec python3 - "$README_FILE" "$DOCKERHUB_USER" "$IMAGE_NAME" "$GITHUB_REPO" "$GITHUB_BRANCH" "$DRY_RUN" <<'PYEOF'
import base64
import html
import json
import os
import re
import sys
import urllib.error
import urllib.request

readme_path, dh_user, image_name, gh_repo, gh_branch, dry_run_str = sys.argv[1:7]
dry_run = dry_run_str == "1"

raw_base = f"https://raw.githubusercontent.com/{gh_repo}/{gh_branch}"
blob_base = f"https://github.com/{gh_repo}/blob/{gh_branch}"


def transform_for_dockerhub(md: str) -> str:
    # 1. Replace GitHub-only <picture> blocks with pure Markdown image syntax
    def picture_to_md(match: re.Match) -> str:
        inner = match.group(1)
        img_match = re.search(r"<img\b([^>]*)>", inner, flags=re.IGNORECASE | re.DOTALL)
        if not img_match:
            return match.group(0)
        attrs = img_match.group(1)
        src_m = re.search(r'src=["\']([^"\']+)["\']', attrs)
        alt_m = re.search(r'alt=["\']([^"\']*)["\']', attrs)
        if not src_m:
            return match.group(0)
        alt = alt_m.group(1) if alt_m else "mksimple"
        return f"![{alt}]({src_m.group(1)})"

    md = re.sub(
        r"<p\b[^>]*>\s*<picture>\s*(.*?)\s*</picture>\s*</p>",
        picture_to_md,
        md,
        flags=re.IGNORECASE | re.DOTALL,
    )
    md = re.sub(
        r"<picture>\s*(.*?)\s*</picture>",
        picture_to_md,
        md,
        flags=re.IGNORECASE | re.DOTALL,
    )

    # 2. Convert <details><summary>...</summary>...</details> into a standard Markdown heading
    def unwrap_details(match: re.Match) -> str:
        summary_html = match.group(1)
        body = match.group(2).strip()
        summary_text = html.unescape(re.sub(r"<[^>]+>", "", summary_html)).strip()
        body = re.sub(r"^\s*<br\s*/?>\s*", "", body, flags=re.IGNORECASE)
        return f"### {summary_text}\n\n{body}"

    md = re.sub(
        r"<details>\s*<summary>(.*?)</summary>(.*?)</details>",
        unwrap_details,
        md,
        flags=re.IGNORECASE | re.DOTALL,
    )

    # 3. Convert screenshot HTML <p><table>...</table></p> blocks into standard GFM pipe tables
    def table_to_gfm(match: re.Match) -> str:
        table_html = match.group(1)
        rows = re.findall(r"<tr\b[^>]*>(.*?)</tr>", table_html, flags=re.IGNORECASE | re.DOTALL)
        if not rows:
            return match.group(0)

        parsed_rows = []
        for row_html in rows:
            cells = re.findall(r"<td\b[^>]*>(.*?)</td>", row_html, flags=re.IGNORECASE | re.DOTALL)
            row_items = []
            for cell_html in cells:
                img_m = re.search(r"<img\b([^>]*)>", cell_html, flags=re.IGNORECASE | re.DOTALL)
                sub_m = re.search(r"<sub\b[^>]*>(.*?)</sub>", cell_html, flags=re.IGNORECASE | re.DOTALL)
                if img_m:
                    attrs = img_m.group(1)
                    src_m = re.search(r'src=["\']([^"\']+)["\']', attrs)
                    alt_m = re.search(r'alt=["\']([^"\']*)["\']', attrs)
                    src = src_m.group(1) if src_m else ""
                    alt = alt_m.group(1) if alt_m else ""
                    label = html.unescape(re.sub(r"<[^>]+>", "", sub_m.group(1))).strip() if sub_m else alt
                    row_items.append((label, f"![{alt}]({src})"))
            if row_items:
                parsed_rows.append(row_items)

        if not parsed_rows:
            return match.group(0)

        # Render each row cleanly (supports variable column counts like 2-col + 1-col)
        blocks = []
        for row_items in parsed_rows:
            headers = "| " + " | ".join(f"**{label}**" for label, _ in row_items) + " |"
            align = "| " + " | ".join(":---:" for _ in row_items) + " |"
            imgs = "| " + " | ".join(img_md for _, img_md in row_items) + " |"
            blocks.append("\n".join([headers, align, imgs]))
        return "\n\n".join(blocks)

    md = re.sub(
        r"<p\b[^>]*>\s*<table\b[^>]*>(.*?)</table>\s*</p>",
        table_to_gfm,
        md,
        flags=re.IGNORECASE | re.DOTALL,
    )

    # 4. Rewrite relative HTML img src="docs/..." -> raw GitHub URL
    md = re.sub(
        r'(src=["\'])(?:\./)?(docs/[^"\']+)(["\'])',
        lambda m: f"{m.group(1)}{raw_base}/{m.group(2)}{m.group(3)}",
        md,
    )

    # 5. Rewrite relative Markdown image links ![...](docs/...) -> raw GitHub URL
    md = re.sub(
        r'(!\[[^\]]*\]\()(?:\./)?(docs/[^)\s]+)(\))',
        lambda m: f"{m.group(1)}{raw_base}/{m.group(2)}{m.group(3)}",
        md,
    )

    # 6. Rewrite relative local repo file links like [deploy/docker-compose.yml](deploy/docker-compose.yml) -> GitHub blob URL
    def rewrite_repo_link(match: re.Match) -> str:
        prefix, target, suffix = match.group(1), match.group(2), match.group(3)
        if re.match(r"^(?:https?://|mailto:|#)", target, flags=re.IGNORECASE):
            return match.group(0)
        clean_target = target[2:] if target.startswith("./") else target
        return f"{prefix}{blob_base}/{clean_target}{suffix}"

    md = re.sub(
        r'((?<!\!)\[[^\]]+\]\()([^)\s]+)(\))',
        rewrite_repo_link,
        md,
    )

    return md


def load_credentials(expected_user: str):
    env_token = os.environ.get("DOCKERHUB_TOKEN") or os.environ.get("DOCKERHUB_PASSWORD")
    if env_token:
        return expected_user, env_token

    candidates = []
    if os.environ.get("REGISTRY_AUTH_FILE"):
        candidates.append(os.environ["REGISTRY_AUTH_FILE"])
    if os.environ.get("XDG_RUNTIME_DIR"):
        candidates.append(os.path.join(os.environ["XDG_RUNTIME_DIR"], "containers", "auth.json"))
    candidates.extend([
        os.path.expanduser("~/.config/containers/auth.json"),
        os.path.expanduser("~/.docker/config.json"),
    ])

    registry_keys = (
        "docker.io",
        "https://index.docker.io/v1/",
        "index.docker.io",
        "registry-1.docker.io",
    )

    for path in candidates:
        if not path or not os.path.isfile(path):
            continue
        try:
            with open(path, "r", encoding="utf-8") as f:
                data = json.load(f)
        except Exception:
            continue
        auths = data.get("auths") or {}
        for key in registry_keys:
            entry = auths.get(key)
            if not isinstance(entry, dict):
                continue
            auth_b64 = entry.get("auth")
            if auth_b64:
                decoded = base64.b64decode(auth_b64).decode("utf-8", errors="replace")
                if ":" in decoded:
                    user, secret = decoded.split(":", 1)
                    if user and secret:
                        return user, secret

    return None, None


def http_json(url: str, method: str, payload: dict, headers: dict | None = None):
    req_headers = {
        "Content-Type": "application/json",
        "Accept": "application/json",
        "User-Agent": "mksimple-readme-sync/1.0",
    }
    if headers:
        req_headers.update(headers)
    req = urllib.request.Request(
        url,
        data=json.dumps(payload).encode("utf-8"),
        headers=req_headers,
        method=method,
    )
    try:
        with urllib.request.urlopen(req, timeout=20) as resp:
            body = resp.read().decode("utf-8", errors="replace")
            return resp.status, json.loads(body) if body.strip() else {}
    except urllib.error.HTTPError as exc:
        body = exc.read().decode("utf-8", errors="replace")
        raise RuntimeError(f"HTTP {exc.code} from {url}: {body}") from exc


with open(readme_path, "r", encoding="utf-8") as f:
    original_md = f.read()

rendered_md = transform_for_dockerhub(original_md)
byte_len = len(rendered_md.encode("utf-8"))

if byte_len > 25000:
    print(
        f"Error: rendered Docker Hub README is {byte_len} bytes (Docker Hub limit is 25,000 bytes).",
        file=sys.stderr,
    )
    sys.exit(1)

if dry_run:
    sys.stdout.write(rendered_md)
    print(f"\n--- Dry run OK ({byte_len} / 25000 bytes) ---", file=sys.stderr)
    sys.exit(0)

username, secret = load_credentials(dh_user)
if not username or not secret:
    print(
        f"Error: not logged in to docker.io.\n"
        f"Sign in first with:\n"
        f"  buildah login -u {dh_user} docker.io\n"
        f"or pass DOCKERHUB_TOKEN=<your-pat>.",
        file=sys.stderr,
    )
    sys.exit(1)

print(f"Authenticating to Docker Hub as '{username}'...")
_, login_resp = http_json(
    "https://hub.docker.com/v2/users/login/",
    "POST",
    {"username": username, "password": secret},
)
jwt = login_resp.get("token")
if not jwt:
    print(f"Error: Docker Hub login response did not include a JWT token: {login_resp}", file=sys.stderr)
    sys.exit(1)

repo_url = f"https://hub.docker.com/v2/repositories/{dh_user}/{image_name}/"
print(f"Updating Docker Hub overview for {dh_user}/{image_name} ({byte_len} bytes)...")
http_json(
    repo_url,
    "PATCH",
    {"full_description": rendered_md},
    headers={"Authorization": f"JWT {jwt}"},
)

print(f"Updated Docker Hub overview: https://hub.docker.com/r/{dh_user}/{image_name}")
PYEOF
