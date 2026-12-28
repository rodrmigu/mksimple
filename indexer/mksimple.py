#!/usr/bin/env python3
import os
import sys
import json
import time
import re
import copy
import errno
import signal
import socket
import threading
import argparse
from pathlib import Path
from html.parser import HTMLParser
from urllib.parse import unquote, urlparse
from http.server import ThreadingHTTPServer, SimpleHTTPRequestHandler

APP_VERSION = "0.1.0-alpha.1"

DEFAULT_SITE = {
    "title": "mksimple"
}

DEFAULT_IGNORE_DIRS = [
    '.git', '__pycache__', '.vscode', 'node_modules'
]

DEFAULT_IGNORE_FILES = [
    'index.html', 'mksimple.py', 'docs_manager.py',
    'catalog.json', 'config.json', 'search_index.json',
    'Caddyfile'
]

LEGACY_IGNORE_FILES = {
    'index_2.html', 'index_3.html', 'index_4.html', 'index_5.html',
    'index_6.html', 'index_7.html', 'index_8.html', 'index_9.html',
    'build_index.py', 'build_search_index.py',
    'docs_manager_2.py', 'docs_manager_3.py',
    'markdown-viewer.html', 'test_server.py'
}

SPECIAL_EXTS = {'.md', '.mmd', '.mermaid', '.pdf', '.html', '.htm'}
SPECIAL_TEXT_EXTS = {'.md', '.mmd', '.mermaid', '.html', '.htm'}

DEFAULT_CODE_LANG_MAP = {
    'sql':  {'lang': 'sql',       'label': 'SQL Script',       'copy': 'Copy SQL'},
    'py':   {'lang': 'python',    'label': 'Python Script',    'copy': 'Copy Python'},
    'sh':   {'lang': 'bash',      'label': 'Shell Script',     'copy': 'Copy Shell'},
    'bash': {'lang': 'bash',      'label': 'Shell Script',     'copy': 'Copy Shell'},
    'ksh':  {'lang': 'bash',      'label': 'KornShell Script', 'copy': 'Copy Shell'},
    'rs':   {'lang': 'rust',      'label': 'Rust Source',      'copy': 'Copy Rust'},
    'yaml': {'lang': 'yaml',      'label': 'YAML File',        'copy': 'Copy YAML'},
    'yml':  {'lang': 'yaml',      'label': 'YAML File',        'copy': 'Copy YAML'},
    'json': {'lang': 'json',      'label': 'JSON File',        'copy': 'Copy JSON'},
    'ini':  {'lang': 'ini',       'label': 'Config File',      'copy': 'Copy Config'},
    'conf': {'lang': 'ini',       'label': 'Config File',      'copy': 'Copy Config'},
    'txt':  {'lang': 'plaintext', 'label': 'Text File',        'copy': 'Copy Text', 'noHighlight': True},
    'log':  {'lang': 'plaintext', 'label': 'Log File',         'copy': 'Copy Log',  'noHighlight': True},
}

# Cap per-file indexed text at 100 KB so massive SQL/log dumps don't bloat config.json
MAX_BODY_CHARS = 100_000


class MkSimpleError(Exception):
    """User-facing operational error reported cleanly without a Python traceback."""


class ReusableThreadingHTTPServer(ThreadingHTTPServer):
    allow_reuse_address = True
    daemon_threads = True


def _sanitize_ext(raw_ext: str) -> str:
    ext = str(raw_ext or '').strip().lstrip('.').lower()
    if ext and re.fullmatch(r'[a-z0-9_+-]+', ext):
        return ext
    return ''


def load_config(config_file: Path, strict_existing: bool = False) -> tuple[dict, dict]:
    """
    Load config.json if present and merge user settings with built-in defaults.
    When strict_existing=True and config_file already exists with invalid JSON,
    raises MkSimpleError instead of falling back to defaults so user edits are
    never overwritten.
    Returns (persisted_config, runtime_rules).
    """
    user_data = {}
    if config_file.is_file():
        try:
            text = config_file.read_text(encoding='utf-8')
            if text.strip():
                raw = json.loads(text)
                if isinstance(raw, dict):
                    user_data = raw
                elif not isinstance(raw, list) and strict_existing:
                    raise MkSimpleError(
                        f"Refusing to overwrite {config_file}: expected a JSON object at top level."
                    )
        except json.JSONDecodeError as e:
            msg = f"Invalid JSON in existing {config_file} (line {e.lineno}, col {e.colno}): {e.msg}"
            if strict_existing:
                raise MkSimpleError(f"{msg}. Refusing to overwrite so your custom settings are preserved.") from e
            print(f"[WARN] {msg}, using defaults", file=sys.stderr)
        except OSError as e:
            if strict_existing:
                raise MkSimpleError(f"Could not read existing {config_file}: {e.strerror or e}") from e
            print(f"[WARN] Could not read existing {config_file.name}, using defaults: {e}", file=sys.stderr)

    # Site config
    site = copy.deepcopy(DEFAULT_SITE)
    if isinstance(user_data.get('site'), dict):
        site.update(user_data['site'])

    # Extensions config (preserve user-defined extensions and merge defaults)
    persisted_extensions = copy.deepcopy(DEFAULT_CODE_LANG_MAP)
    user_exts = user_data.get('extensions')
    if isinstance(user_exts, dict):
        for raw_key, val in user_exts.items():
            ext = _sanitize_ext(raw_key)
            if not ext:
                continue
            if val is False or val is None:
                persisted_extensions[ext] = False
            elif isinstance(val, str):
                lang = val.strip() or 'plaintext'
                entry = {
                    'lang': lang,
                    'label': f'{ext.upper()} File',
                    'copy': f'Copy {ext.upper()}',
                }
                if lang == 'plaintext':
                    entry['noHighlight'] = True
                persisted_extensions[ext] = entry
            elif isinstance(val, dict):
                base = persisted_extensions.get(ext)
                merged = copy.deepcopy(base) if isinstance(base, dict) else {}
                merged.update(val)
                merged.setdefault('lang', 'plaintext')
                merged.setdefault('label', f'{ext.upper()} File')
                merged.setdefault('copy', f'Copy {ext.upper()}')
                persisted_extensions[ext] = merged

    # Ignore lists (preserve user entries while ensuring defaults remain)
    ignore_dirs_list = list(DEFAULT_IGNORE_DIRS)
    if isinstance(user_data.get('ignore_dirs'), list):
        for d in user_data['ignore_dirs']:
            if isinstance(d, str) and d.strip() and d.strip() not in ignore_dirs_list:
                ignore_dirs_list.append(d.strip())

    ignore_files_list = list(DEFAULT_IGNORE_FILES)
    if isinstance(user_data.get('ignore_files'), list):
        for f in user_data['ignore_files']:
            if isinstance(f, str) and f.strip() and f.strip() not in ignore_files_list:
                ignore_files_list.append(f.strip())

    # Compute runtime sets for scanning and indexing
    allowed_exts = set(SPECIAL_EXTS)
    text_exts = set(SPECIAL_TEXT_EXTS)
    for ext, val in persisted_extensions.items():
        if val is False or val is None:
            continue
        dot_ext = f'.{ext}'
        allowed_exts.add(dot_ext)
        if not (isinstance(val, dict) and val.get('indexText') is False):
            text_exts.add(dot_ext)

    persisted_config = {
        'site': site,
        'extensions': persisted_extensions,
        'ignore_dirs': ignore_dirs_list,
        'ignore_files': ignore_files_list,
    }
    # Preserve any additional top-level custom keys the user placed in config.json
    for key, val in user_data.items():
        if key not in persisted_config and key != 'documents':
            persisted_config[key] = val

    runtime_rules = {
        'ignore_dirs': set(ignore_dirs_list),
        'ignore_files': set(ignore_files_list) | LEGACY_IGNORE_FILES | {config_file.name},
        'allowed_exts': allowed_exts,
        'text_exts': text_exts,
    }
    return persisted_config, runtime_rules


def write_config_atomic(output_file: Path, persisted_config: dict, documents: list[dict]) -> None:
    """
    Atomically write config.json with pretty-printed config fields at the top
    and compact one-object-per-line entries for `documents`.
    """
    lines = ['{']
    keys = list(persisted_config.keys())
    for key in keys:
        rendered_val = json.dumps(persisted_config[key], ensure_ascii=False, indent=2)
        indented_val = rendered_val.replace('\n', '\n  ')
        lines.append(f'  {json.dumps(key)}: {indented_val},')

    if documents:
        lines.append('  "documents": [')
        for idx, doc in enumerate(documents):
            comma = ',' if idx < len(documents) - 1 else ''
            lines.append(f'    {json.dumps(doc, ensure_ascii=False, separators=(",", ":"))}{comma}')
        lines.append('  ]')
    else:
        lines.append('  "documents": []')
    lines.append('}\n')

    tmp_file = output_file.with_suffix('.json.tmp')
    try:
        with open(tmp_file, 'w', encoding='utf-8') as f:
            f.write('\n'.join(lines))
        os.replace(tmp_file, output_file)
    except OSError as e:
        try:
            if tmp_file.exists():
                tmp_file.unlink()
        except OSError:
            pass
        if isinstance(e, PermissionError):
            raise MkSimpleError(f"Permission denied writing {output_file}: {e.strerror or e}") from e
        raise MkSimpleError(f"Failed to write {output_file}: {e.strerror or e}") from e


class HTMLTextExtractor(HTMLParser):
    """Extract visible text from HTML while ignoring <script> and <style> blocks."""
    def __init__(self):
        super().__init__()
        self._chunks = []
        self._skip = False

    def handle_starttag(self, tag, attrs):
        if tag.lower() in {'script', 'style', 'noscript'}:
            self._skip = True

    def handle_endtag(self, tag):
        if tag.lower() in {'script', 'style', 'noscript'}:
            self._skip = False

    def handle_data(self, data):
        if not self._skip:
            self._chunks.append(data)

    def get_text(self) -> str:
        return re.sub(r'\s+', ' ', ' '.join(self._chunks)).strip()


def clean_html(text: str) -> str:
    parser = HTMLTextExtractor()
    parser.feed(text)
    return parser.get_text()


def clean_markdown(text: str) -> str:
    """Strip noisy Markdown syntax while preserving headings, code, and terms."""
    text = re.sub(r'[#*`~>|]+', ' ', text)
    text = re.sub(r'\[([^\]]+)\]\([^)]+\)', r'\1', text)
    text = re.sub(r'\s+', ' ', text).strip()
    return text


def clean_plain_text(text: str) -> str:
    """Normalize whitespace in code, config, Mermaid, and text files while keeping identifiers."""
    return re.sub(r'\s+', ' ', text).strip()


def extract_headings(text: str) -> list[str]:
    """Extract H1-H3 headings from Markdown for boosted search relevance."""
    return [m.group(1).strip() for m in re.finditer(r'^#{1,3}\s+(.+)$', text, re.MULTILINE)]


def build_index(root_dir: Path, output_file: Path, max_chars: int = MAX_BODY_CHARS) -> tuple[int, dict]:
    """Scan root_dir, preserve config in config.json, and atomically write updated config.json."""
    start_time = time.perf_counter()
    initial_sig = _file_sig(output_file)
    persisted_config, rules = load_config(output_file, strict_existing=True)
    ignore_dirs = rules['ignore_dirs']
    ignore_files = rules['ignore_files']
    allowed_exts = rules['allowed_exts']
    text_exts = rules['text_exts']

    documents = []
    doc_id = 0

    for dirpath, dirnames, filenames in os.walk(root_dir):
        dirnames[:] = sorted([
            d for d in dirnames
            if d not in ignore_dirs and not d.startswith('.')
        ])

        rel_dir = os.path.relpath(dirpath, root_dir)
        folder_label = "" if rel_dir == "." else rel_dir.replace(os.sep, "/")

        for fname in sorted(filenames):
            if fname.startswith('.') or fname in ignore_files:
                continue

            ext = os.path.splitext(fname)[1].lower()
            if ext not in allowed_exts:
                continue

            full_path = Path(dirpath) / fname
            rel_path = fname if rel_dir == "." else f"{folder_label}/{fname}"
            title = os.path.splitext(fname)[0]

            body = ""
            headings = []

            if ext in text_exts:
                try:
                    raw = full_path.read_text(encoding='utf-8', errors='ignore')[:max_chars]
                    if ext == '.md':
                        headings = extract_headings(raw)
                        body = clean_markdown(raw)
                    elif ext in {'.html', '.htm'}:
                        headings = [
                            re.sub(r'<[^>]+>', '', m.group(1)).strip()
                            for m in re.finditer(
                                r'<(?:title|h[1-3])[^>]*>(.*?)</(?:title|h[1-3])>',
                                raw,
                                re.IGNORECASE | re.DOTALL
                            )
                        ]
                        body = clean_html(raw)
                    else:
                        body = clean_plain_text(raw)
                except OSError as e:
                    print(f"[WARN] Could not read {rel_path}: {e}", file=sys.stderr)

            documents.append({
                "id": doc_id,
                "title": title,
                "filename": fname,
                "path": rel_path,
                "folder": folder_label or "Root",
                "type": ext.lstrip('.'),
                "headings": " | ".join(headings),
                "body": body
            })
            doc_id += 1

    # If config.json was edited while we were scanning, reload its config section
    # right before writing so concurrent user edits are never clobbered.
    if _file_sig(output_file) != initial_sig:
        persisted_config, rules = load_config(output_file, strict_existing=True)

    write_config_atomic(output_file, persisted_config, documents)

    elapsed = (time.perf_counter() - start_time) * 1000
    size_kb = output_file.stat().st_size / 1024
    print(f"[{time.strftime('%Y-%m-%d %H:%M:%S')}] Indexed {len(documents)} files "
          f"({size_kb:.1f} KB) in {elapsed:.1f} ms -> {output_file.name}")
    return len(documents), rules


def get_dir_snapshot(root_dir: Path, rules: dict) -> dict[str, tuple[float, int]]:
    """Return {full_path: (mtime, size)} for all tracked files."""
    ignore_dirs = rules['ignore_dirs']
    ignore_files = rules['ignore_files']
    allowed_exts = rules['allowed_exts']
    snapshot = {}

    for dirpath, dirnames, filenames in os.walk(root_dir):
        dirnames[:] = [d for d in dirnames if d not in ignore_dirs and not d.startswith('.')]
        for fname in filenames:
            if fname.startswith('.') or fname in ignore_files:
                continue
            if os.path.splitext(fname)[1].lower() not in allowed_exts:
                continue
            full_path = Path(dirpath) / fname
            try:
                st = full_path.stat()
                snapshot[str(full_path)] = (st.st_mtime, st.st_size)
            except OSError:
                pass
    return snapshot


def _file_sig(path: Path) -> tuple[int, int] | None:
    try:
        st = path.stat()
        return (st.st_mtime_ns, st.st_size)
    except OSError:
        return None


def watch_loop(
    root_dir: Path,
    output_file: Path,
    interval: float = 2.0,
    debounce: float = 1.5,
    max_chars: int = MAX_BODY_CHARS,
    stop_event: threading.Event | None = None
):
    """Continuously monitor directory and config.json for changes."""
    print(f"[WATCHER] Monitoring {root_dir} (poll={interval}s, debounce={debounce}s)...")
    try:
        _, rules = build_index(root_dir, output_file, max_chars=max_chars)
    except (MkSimpleError, OSError) as e:
        print(f"[WARN] Initial index build failed: {e}", file=sys.stderr)
        _, rules = load_config(output_file)

    last_config_sig = _file_sig(output_file)
    last_snapshot = get_dir_snapshot(root_dir, rules)
    pending_since = None

    while not (stop_event and stop_event.is_set()):
        if stop_event:
            if stop_event.wait(interval):
                break
        else:
            time.sleep(interval)

        try:
            # Detect external edits to config.json (e.g., user added a new extension)
            current_config_sig = _file_sig(output_file)
            if current_config_sig != last_config_sig:
                _, rules = load_config(output_file)
                last_config_sig = current_config_sig
                last_snapshot = get_dir_snapshot(root_dir, rules)
                pending_since = time.monotonic()

            current_snapshot = get_dir_snapshot(root_dir, rules)
            if current_snapshot != last_snapshot:
                last_snapshot = current_snapshot
                pending_since = time.monotonic()

            if pending_since is not None and (time.monotonic() - pending_since) >= debounce:
                _, rules = build_index(root_dir, output_file, max_chars=max_chars)
                last_config_sig = _file_sig(output_file)
                last_snapshot = get_dir_snapshot(root_dir, rules)
                pending_since = None
        except (MkSimpleError, OSError) as e:
            print(f"[WARN] Watcher cycle error (will retry): {e}", file=sys.stderr)
            pending_since = None


def make_handler(root_dir: Path, web_index: Path | None, config_file: Path):
    class CaddySimHandler(SimpleHTTPRequestHandler):
        """HTTP handler emulating Caddy's `file_server browse` JSON behavior alongside static files."""

        def __init__(self, *args, **kwargs):
            super().__init__(*args, directory=str(root_dir), **kwargs)

        def end_headers(self):
            self.send_header("Vary", "Accept")
            self.send_header("X-MkSimple-Version", APP_VERSION)
            super().end_headers()

        def do_GET(self):
            parsed = urlparse(self.path)
            clean_url_path = unquote(parsed.path)
            wants_json = "application/json" in self.headers.get("Accept", "")

            # Emulate Caddy's JSON directory listing when `Accept: application/json` is sent
            if wants_json:
                fs_path = self.translate_path(clean_url_path)
                if os.path.isdir(fs_path):
                    _, rules = load_config(config_file)
                    entries = []
                    try:
                        for name in sorted(os.listdir(fs_path)):
                            if name.startswith('.'):
                                continue
                            full = os.path.join(fs_path, name)
                            is_dir = os.path.isdir(full)
                            if is_dir and name in rules['ignore_dirs']:
                                continue
                            if not is_dir and name in rules['ignore_files']:
                                continue
                            entries.append({
                                "name": name,
                                "is_dir": is_dir
                            })
                    except OSError:
                        self.send_error(403, "Directory access denied")
                        return

                    payload = json.dumps(entries).encode("utf-8")
                    self.send_response(200)
                    self.send_header("Content-Type", "application/json; charset=utf-8")
                    self.send_header("Content-Length", str(len(payload)))
                    self.send_header("Cache-Control", "no-cache")
                    self.end_headers()
                    self.wfile.write(payload)
                    return

            # Serve web_index for root GET / when Accept does not request JSON
            if not wants_json and clean_url_path in ("/", "/index.html") and web_index and web_index.is_file():
                try:
                    payload = web_index.read_bytes()
                    self.send_response(200)
                    self.send_header("Content-Type", "text/html; charset=utf-8")
                    self.send_header("Content-Length", str(len(payload)))
                    self.send_header("Cache-Control", "no-cache")
                    self.end_headers()
                    self.wfile.write(payload)
                    return
                except OSError:
                    self.send_error(500, "Could not read web index")
                    return

            # Serve config.json with no-cache so browsers always pick up updates
            if clean_url_path.lstrip('/') == config_file.name and config_file.is_file():
                try:
                    payload = config_file.read_bytes()
                    self.send_response(200)
                    self.send_header("Content-Type", "application/json; charset=utf-8")
                    self.send_header("Content-Length", str(len(payload)))
                    self.send_header("Cache-Control", "no-cache")
                    self.end_headers()
                    self.wfile.write(payload)
                    return
                except OSError:
                    self.send_error(500, "Could not read config.json")
                    return

            super().do_GET()

        def handle(self):
            try:
                super().handle()
            except (BrokenPipeError, ConnectionResetError):
                pass

        def log_message(self, format, *args):
            # Suppress noisy per-asset request logs unless an error occurs
            if args and str(args[1]).startswith(('4', '5')):
                super().log_message(format, *args)

    return CaddySimHandler


def resolve_web_index(root_dir: Path, explicit_web: str | None) -> Path:
    web_override = (explicit_web or os.environ.get("WEB_INDEX") or "").strip()
    if web_override:
        web_path = Path(web_override).resolve()
        if not web_path.is_file():
            raise MkSimpleError(f"Web UI file not found: {web_path}")
        return web_path

    local_index = root_dir / "index.html"
    if not local_index.is_file():
        raise MkSimpleError(
            f"Mandatory index.html not found in docs directory: {local_index}. "
            f"Copy web/index.html into {root_dir} or specify --web <path>."
        )
    return local_index


def create_server(root_dir: Path, host: str, port: int, web_index: Path | None, config_file: Path) -> ReusableThreadingHTTPServer:
    """Create and bind the HTTP server with clear, actionable error messages."""
    handler_cls = make_handler(root_dir, web_index, config_file)
    try:
        return ReusableThreadingHTTPServer((host, port), handler_cls)
    except socket.gaierror as e:
        raise MkSimpleError(
            f'Invalid bind address "{host}": {e.strerror or e}. Try --host 0.0.0.0 or --host 127.0.0.1.'
        ) from e
    except OSError as e:
        if e.errno == errno.EADDRINUSE:
            raise MkSimpleError(
                f"Cannot bind to {host}:{port} — address already in use. "
                f"Stop the process using port {port} or choose another port with -p <port>."
            ) from e
        if e.errno == errno.EACCES:
            raise MkSimpleError(
                f"Permission denied binding to {host}:{port}. "
                f"Ports below 1024 require elevated privileges, or use a port >= 1024 (e.g., -p 8080)."
            ) from e
        if e.errno == errno.EADDRNOTAVAIL:
            raise MkSimpleError(
                f'Bind address "{host}" is not available on this machine. Try --host 0.0.0.0 or --host 127.0.0.1.'
            ) from e
        raise MkSimpleError(f"Failed to start HTTP server on {host}:{port}: {e.strerror or e}") from e


def run_server(server: ReusableThreadingHTTPServer, root_dir: Path, web_index: Path):
    """Run an already-bound HTTP server until interrupted."""
    bound_host, bound_port = server.server_address[:2]
    print(f"[SERVER] Serving mksimple v{APP_VERSION} at http://{bound_host}:{bound_port} (root: {root_dir})")
    print(f"[SERVER] Using web UI: {web_index}")
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        pass
    finally:
        server.server_close()


def env_bool(key: str, default: bool) -> bool:
    val = os.environ.get(key, "").strip().lower()
    if not val:
        return default
    return val in ("1", "true", "yes", "on")


def parse_args(argv: list[str] | None = None) -> argparse.Namespace:
    raw_argv = list(sys.argv[1:] if argv is None else argv)
    # Accept Go-style single-dash aliases (-dir, -root, -index=false) alongside standard POSIX flags
    normalized_argv = []
    for token in raw_argv:
        if token == "-root":
            normalized_argv.append("--root")
        elif token.startswith("-root="):
            normalized_argv.append("--root=" + token[len("-root="):])
        elif token == "-dir":
            normalized_argv.append("--dir")
        elif token.startswith("-dir="):
            normalized_argv.append("--dir=" + token[len("-dir="):])
        elif token in ("-index=false", "--index=false", "-index=0", "--index=0"):
            normalized_argv.append("--no-index")
        elif token in ("-index", "-index=true", "--index=true", "-index=1", "--index=1"):
            normalized_argv.append("--index")
        else:
            normalized_argv.append(token)

    parser = argparse.ArgumentParser(
        prog="mksimple.py",
        description="mksimple Manager: On-demand config & search indexer, background file watcher, and local Caddy-compatible web server.",
        formatter_class=argparse.RawDescriptionHelpFormatter,
        epilog="""examples:
  python3 mksimple.py                           # One-shot build of config.json in current dir
  python3 mksimple.py /opt/docs                 # One-shot build for a specific directory
  python3 mksimple.py -d /opt/docs --watch      # Background watcher only (for Caddy production)
  python3 mksimple.py -d /opt/docs --serve -p 8080 # Local Caddy-compatible server + live watcher"""
    )

    parser.add_argument(
        "-V", "--version",
        action="version",
        version=f"mksimple v{APP_VERSION}"
    )

    mode_group = parser.add_mutually_exclusive_group()
    mode_group.add_argument(
        "-b", "--build",
        action="store_true",
        help="Build config.json once and exit (default mode if no flag is given)"
    )
    mode_group.add_argument(
        "-w", "--watch",
        action="store_true",
        help="Run file watcher continuously in the background without starting the web server"
    )
    mode_group.add_argument(
        "-s", "--serve",
        action="store_true",
        help="Start the Caddy-compatible web server AND run the background file watcher"
    )

    parser.add_argument(
        "directory",
        nargs="?",
        default=None,
        help="Optional root documentation directory (overrides DOCS_ROOT, overridden by -d/--dir/--root)"
    )
    parser.add_argument(
        "-d", "--dir", "--root",
        dest="dir",
        default=None,
        help="Root documentation directory (default: positional directory, DOCS_ROOT env var, or current directory)"
    )
    parser.add_argument(
        "-o", "--output",
        default=None,
        help="Output config/index JSON file path (default: <dir>/config.json)"
    )
    parser.add_argument(
        "--web",
        default=None,
        help="Path to index.html for --serve (default: WEB_INDEX env var or mandatory <dir>/index.html)"
    )
    parser.add_argument(
        "--host",
        default="0.0.0.0",
        help="Bind address when using --serve (default: 0.0.0.0)"
    )
    parser.add_argument(
        "-p", "--port",
        type=int,
        default=8080,
        help="HTTP port when using --serve (default: 8080)"
    )
    parser.add_argument(
        "--index",
        action=argparse.BooleanOptionalAction,
        default=env_bool("ENABLE_INDEX", True),
        help="Run background file watcher alongside --serve (default: enabled; pass --no-index or ENABLE_INDEX=false for read-only docs)"
    )
    parser.add_argument(
        "--interval",
        type=float,
        default=2.0,
        help="Polling interval in seconds for file watcher (default: 2.0)"
    )
    parser.add_argument(
        "--debounce",
        type=float,
        default=1.5,
        help="Delay in seconds after last file change before rebuilding index (default: 1.5)"
    )
    parser.add_argument(
        "--max-chars",
        type=int,
        default=MAX_BODY_CHARS,
        help=f"Maximum characters indexed per file (default: {MAX_BODY_CHARS})"
    )

    args = parser.parse_args(normalized_argv)
    args.dir = args.dir or args.directory or os.environ.get("DOCS_ROOT") or "."
    return args


def validate_args(args: argparse.Namespace) -> None:
    if not (0 <= args.port <= 65535):
        raise MkSimpleError(f"Invalid port {args.port}: must be between 0 and 65535.")
    if args.interval <= 0:
        raise MkSimpleError(f"Invalid --interval {args.interval}: must be greater than 0.")
    if args.debounce < 0:
        raise MkSimpleError(f"Invalid --debounce {args.debounce}: must be 0 or greater.")
    if args.max_chars <= 0:
        raise MkSimpleError(f"Invalid --max-chars {args.max_chars}: must be greater than 0.")


def main() -> int:
    args = parse_args()
    validate_args(args)

    root = Path(args.dir).resolve()
    if not root.is_dir():
        raise MkSimpleError(f"Directory not found: {root}")

    out = Path(args.output).resolve() if args.output else (root / "config.json")
    if not out.parent.is_dir():
        raise MkSimpleError(f"Output directory not found: {out.parent}")

    web_idx = resolve_web_index(root, args.web) if args.serve else None

    def _handle_sigterm(_signum, _frame):
        raise KeyboardInterrupt

    signal.signal(signal.SIGTERM, _handle_sigterm)

    if args.serve:
        # Bind socket before starting watcher thread so port errors fail cleanly and immediately
        server = create_server(root, args.host, args.port, web_idx, out)
        stop_evt = threading.Event()
        if args.index:
            watcher_thread = threading.Thread(
                target=watch_loop,
                args=(root, out, args.interval, args.debounce, args.max_chars, stop_evt),
                daemon=True
            )
            watcher_thread.start()
        try:
            run_server(server, root, web_idx)
        finally:
            stop_evt.set()
            if args.index:
                print("\nStopped server and background watcher.")
            else:
                print("\nStopped server.")
    elif args.watch:
        try:
            watch_loop(root, out, interval=args.interval, debounce=args.debounce, max_chars=args.max_chars)
        except KeyboardInterrupt:
            print("\nWatcher stopped.")
    else:
        build_index(root, out, max_chars=args.max_chars)

    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except MkSimpleError as e:
        print(f"[ERROR] {e}", file=sys.stderr)
        sys.exit(1)
    except KeyboardInterrupt:
        print("\nInterrupted.")
        sys.exit(130)
    except OSError as e:
        print(f"[ERROR] System error: {e.strerror or e}", file=sys.stderr)
        sys.exit(1)
