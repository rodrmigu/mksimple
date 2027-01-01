# mksimple

> **Zero-build, single-file HTML viewer** that turns any folder of Markdown, code, scripts, configs, diagrams, logs, PDFs, and plain text into a fast, searchable documentation portal.

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/desktop-markdown-dark.webp">
    <source media="(prefers-color-scheme: light)" srcset="docs/screenshots/desktop-markdown-light.webp">
    <img alt="mksimple Desktop Documentation Portal" src="docs/screenshots/desktop-markdown-dark.webp" width="900">
  </picture>
</p>

`mksimple` started as an MkDocs-inspired portal and evolved into a single self-contained `index.html` powered by JSON directory browsing, a unified `config.json` for extension configuration and full-text search, and a zero-dependency Python indexer/server (`mksimple.py`).

> **Note:** The **Docker image ships only with the static Go binary** (no Python runtime) on Alpine Linux to keep the container footprint as small as possible.

---

## Features

- **Zero build step:** Drop files into a folder and they appear immediately in the collapsible sidebar tree.
- **Multi-format rendering:**
  - **Markdown (`.md`)** with GitHub-flavored Markdown, DOMPurify sanitization, inline `[TOC]`, heading slugs, and right-hand table of contents.
  - **Code, Scripts & Configs (`.sql`, `.py`, `.sh`, `.bash`, `.ksh`, `.rs`, `.yaml`, `.yml`, `.json`, `.ini`, `.conf`)** with syntax highlighting, copy-to-clipboard, and download buttons.
  - **Diagrams (`.mmd`, `.mermaid` & fenced `mermaid` blocks)** rendered live with dark/light theme support.
  - **Documents & Logs (`.pdf`, `.html`, `.htm`, `.txt`, `.log`)** embedded or formatted cleanly.
- **Extensible via `config.json`:** Add any extra file extensions (such as `.go`, `.ts`, `.toml`, `.tf`, `.xml`, `.csv`) directly in `config.json` without editing `index.html` or the indexer. Extra Highlight.js languages load automatically on demand.
- **Full-text search:** Powered by `MiniSearch` against the atomically generated `documents` index inside `config.json` (`/` or `Ctrl+K` / `Cmd+K`), with automatic filename-filter fallback if no index exists.
- **Responsive 3-panel UI:** Docked sidebar on desktop, off-canvas drawer on mobile, readable typography, and automatic OS dark/light theme switching.
- **SPA navigation:** Deep links (`?doc=path/to/file.md#section`), relative doc links, and browser back/forward history.

### Mobile Experience

<p align="center">
  <table>
    <tr>
      <td align="center">
        <img src="docs/screenshots/mobile-doc.webp" width="195" alt="Mobile Document View"><br>
        <sub><b>Document View</b></sub>
      </td>
      <td align="center">
        <img src="docs/screenshots/mobile-drawer.webp" width="195" alt="Navigation Drawer"><br>
        <sub><b>Navigation Drawer</b></sub>
      </td>
      <td align="center">
        <img src="docs/screenshots/mobile-search.webp" width="195" alt="Full-Text Search"><br>
        <sub><b>Full-Text Search</b></sub>
      </td>
      <td align="center">
        <img src="docs/screenshots/mobile-code.webp" width="195" alt="Code & Scripts"><br>
        <sub><b>Code &amp; Scripts</b></sub>
      </td>
    </tr>
  </table>
</p>

<details>
<summary><b>More screenshots</b> (Light theme, Full-Text Search, Code &amp; Mermaid Diagrams)</summary>
<br>
<p align="center">
  <table>
    <tr>
      <td align="center">
        <img src="docs/screenshots/desktop-markdown-light.webp" width="420" alt="Desktop Light Theme"><br>
        <sub><b>Light Theme</b></sub>
      </td>
      <td align="center">
        <img src="docs/screenshots/desktop-search.webp" width="420" alt="Full-Text Search"><br>
        <sub><b>Full-Text Search</b></sub>
      </td>
    </tr>
    <tr>
      <td align="center">
        <img src="docs/screenshots/desktop-code.webp" width="420" alt="Syntax-Highlighted Code & Scripts"><br>
        <sub><b>Code &amp; Scripts</b></sub>
      </td>
      <td align="center">
        <img src="docs/screenshots/desktop-mermaid.webp" width="420" alt="Live Mermaid Diagrams"><br>
        <sub><b>Mermaid Diagrams</b></sub>
      </td>
    </tr>
  </table>
</p>
</details>

---

## Quick Start

### Option 1: Python (Zero External Dependencies)

Requires Python 3.10+ (standard library only). Copy `mksimple.py` and `index.html` into your docs folder and start serving:

```bash
cp indexer/mksimple.py /opt/docs
cp web/index.html /opt/docs
cd /opt/docs
./mksimple.py --serve
```

`--serve` starts the HTTP server on port `8080` **and** automatically runs the background file watcher to build and keep `config.json` updated.

Common flags:
```bash
./mksimple.py --serve -p 8000       # Use a custom port
./mksimple.py -d /opt/docs --serve  # Point to a docs directory from anywhere
./mksimple.py -d /opt/docs --watch  # Watcher only (no HTTP server)
./mksimple.py -d /opt/docs          # One-shot build of config.json
```

> `index.html` is mandatory in the target docs directory when running `--serve` (unless overridden with `--web <path>`).

---

### Option 2: Docker (Smallest Footprint — Go Binary Only)

The Docker image bundles **only** the static Go binary and `web/index.html` on `alpine:3.20` (no Python installed). By default, it runs both the HTTP server and the background watcher (`ENABLE_INDEX=true`) to keep `config.json` updated:

```bash
docker run -d \
  --name mksimple \
  -p 8080:8080 \
  -v /opt/docs:/opt/docs \
  rodrmigu/mksimple:alpha
```

If another watcher already updates `config.json` and you want to mount your docs read-only:

```bash
docker run -d \
  --name mksimple \
  -p 8080:8080 \
  -e ENABLE_INDEX=false \
  -v /opt/docs:/opt/docs:ro \
  rodrmigu/mksimple:alpha
```

Or using Docker Compose ([deploy/docker-compose.yml](deploy/docker-compose.yml)):

```bash
docker compose -f deploy/docker-compose.yml up -d
```

---

### Option 3: Caddy

Place `web/index.html` in your docs directory (e.g. `/opt/docs`) and configure Caddy for JSON directory browsing:

```caddyfile
docs.example.com {
    root * /opt/docs
    header Vary Accept

    @config_json path /config.json
    header @config_json Cache-Control "no-cache"

    @json_browse header Accept *application/json*
    handle @json_browse {
        file_server browse {
            index __no_index__
        }
    }

    handle {
        file_server browse
    }
}
```

**Important:** Caddy only serves static files and directory listings — it does not build the search index. To enable full-text search, run the Python indexer separately to populate and maintain `config.json`:

```bash
# One-shot initial build
python3 indexer/mksimple.py -d /opt/docs

# Or keep it running in the background to watch for new/edited files
python3 indexer/mksimple.py -d /opt/docs --watch
```

---

### Option 4: `systemd` (Python)

Two `systemd` unit files are provided in `deploy/` (both expect `mksimple.py` — and `index.html` for `--serve` — in `/opt/docs`, as in Option 1):

- [deploy/mksimple.service](deploy/mksimple.service) — runs `mksimple.py --serve` (HTTP server + live watcher on port `8080`).
- [deploy/mksimple-index.service](deploy/mksimple-index.service) — runs `mksimple.py --watch` (watcher only, for Caddy setups).

**Standalone server (`--serve`):**
```bash
sudo cp deploy/mksimple.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now mksimple
```

**Watcher only alongside Caddy (`--watch`):**
```bash
sudo cp deploy/mksimple-index.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now mksimple-index
```

Verify status and logs:
```bash
sudo systemctl status mksimple
journalctl -u mksimple -f
```

*(Edit `ExecStart` and `WorkingDirectory` in the installed `.service` file if your script or docs live in a different path.)*

---

## Configuring Extensions (`config.json`)

`config.json` lives in your docs root directory and stores **both** your configuration (`site`, `extensions`, `ignore_dirs`, `ignore_files`) and the generated search index (`documents`).

Whenever the indexer rebuilds `documents`, it preserves all existing configuration and refuses to overwrite `config.json` if it contains a JSON syntax error while being edited:

```json
{
  "site": {
    "title": "mksimple"
  },
  "extensions": {
    "sql":  { "lang": "sql",       "label": "SQL Script",    "copy": "Copy SQL" },
    "py":   { "lang": "python",    "label": "Python Script", "copy": "Copy Python" },
    "sh":   { "lang": "bash",      "label": "Shell Script",  "copy": "Copy Shell" },
    "bash": { "lang": "bash",      "label": "Shell Script",  "copy": "Copy Shell" },
    "rs":   { "lang": "rust",      "label": "Rust Source",   "copy": "Copy Rust" },
    "yaml": { "lang": "yaml",      "label": "YAML File",     "copy": "Copy YAML" },
    "yml":  { "lang": "yaml",      "label": "YAML File",     "copy": "Copy YAML" },
    "json": { "lang": "json",      "label": "JSON File",     "copy": "Copy JSON" },
    "ini":  { "lang": "ini",       "label": "Config File",   "copy": "Copy Config" },
    "conf": { "lang": "ini",       "label": "Config File",   "copy": "Copy Config" },
    "txt":  { "lang": "plaintext", "label": "Text File",     "copy": "Copy Text", "noHighlight": true },
    "log":  { "lang": "plaintext", "label": "Log File",      "copy": "Copy Log",  "noHighlight": true },
    "go":   {
      "lang": "go",
      "label": "Go Source",
      "copy": "Copy Go",
      "badge": { "bg": "rgba(0, 173, 216, 0.18)", "color": "#00add8" }
    }
  },
  "documents": []
}
```

- **Add an extension:** Add an entry under `extensions` with `lang` (Highlight.js language), `label`, `copy`, optional `noHighlight: true`, and optional `badge: { bg, color }`.
- **Disable a built-in extension:** Set it to `false` (e.g. `"log": false`).
- **Live reload:** In `--watch` / `--serve` mode, saving changes to `config.json` automatically reloads the updated extensions and re-indexes matching files.

---

## Building the Go Binary & Docker Image

The Go server ([cmd/mksimple/mksimple.go](cmd/mksimple/mksimple.go)) uses only the Go standard library and compiles to a single static binary for the Docker container:

```bash
# Compile static Linux binary (set GOARCH=arm64 if targeting ARM64)
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o mksimple ./cmd/mksimple
```

Package the precompiled binary into a minimal Docker image (no Go compilation on the Docker host):

```bash
docker build -f deploy/Dockerfile.prebuilt -t mksimple:latest .
```

Or run a full multi-stage Docker build from source:

```bash
docker build -f deploy/Dockerfile -t mksimple:latest .
```

---

## Repository Layout

```text
mksimple/
├── VERSION                          # Single source of truth for application version
├── version.go                       # Embeds VERSION into the Go binary
├── Makefile                         # Version bump, Buildah build, multi-arch, Docker Hub & tag helpers
├── scripts/
│   ├── set-version.sh               # Syncs VERSION across Python & HTML files
│   └── push-dockerhub-readme.sh     # Syncs README.md (with GitHub image URLs) to Docker Hub Overview
├── docs/screenshots/                # Desktop & mobile screenshots for GitHub and Docker Hub
├── web/index.html                   # Self-contained 3-panel UI
├── indexer/mksimple.py              # Zero-dependency Python indexer, watcher & dev server
├── cmd/mksimple/mksimple.go         # Tiny Go server & indexer (used in Docker)
├── config.json                      # Default configuration & search index template
├── deploy/                          # Multi-arch Dockerfiles, docker-compose.yml & systemd units
├── Caddyfile                        # Reference Caddy configuration
└── README.md
```

---

## License

MIT
