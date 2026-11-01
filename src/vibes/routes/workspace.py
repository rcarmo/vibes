"""Workspace manager routes for tree browsing and file previews."""

from __future__ import annotations

import asyncio
import hashlib
import json
import mimetypes
from datetime import datetime, timezone
from pathlib import Path
from threading import Event

from aiohttp import web

from ..db import get_db
from ..file_view_requests import FileViewRequests
from .sse import broadcast_event

try:
    from watchfiles import awatch
except ImportError:  # pragma: no cover - fallback path for constrained installs
    awatch = None

def _file_revision(target: Path) -> str:
    """Content revision; unlike mtime/size it detects metadata-preserving edits."""
    digest = hashlib.sha256()
    with target.open('rb') as source:
        for block in iter(lambda: source.read(65536), b''):
            digest.update(block)
    return digest.hexdigest()


DEFAULT_TREE_DEPTH = 1
MAX_TREE_DEPTH = 20
DEFAULT_PREVIEW_BYTES = 20_000
MAX_PREVIEW_BYTES = 500_000
MAX_FILE_WRITE_BYTES = 5_000_000
MAX_TREE_ENTRIES = 50_000
TEXT_EXTENSIONS = {
    ".md", ".markdown", ".txt", ".py", ".js", ".ts", ".tsx", ".jsx", ".json",
    ".yaml", ".yml", ".toml", ".ini", ".cfg", ".html", ".css", ".xml", ".sh",
}
EXCLUDE_DIRS = {
    "node_modules", ".git", "dist", "build", "output", ".cache", ".venv", "tmp", "coverage",
}

_workspace_subscriptions: dict[str, bool] = {}
_workspace_visible = False
_workspace_show_hidden = False
_workspace_last_signature: str | None = None
_workspace_poll_task: asyncio.Task | None = None
_workspace_watch_stop_event: Event | None = None
_workspace_poll_lock = asyncio.Lock()
_workspace_poll_interval_s = 1.0
_workspace_watch_debounce_ms = 300
_workspace_watch_step_ms = 50
_workspace_update_throttle_s = 1.0
_workspace_pending_updates: dict[str, dict] = {}
_workspace_throttle_task: asyncio.Task | None = None
_workspace_last_emit_at = 0.0


def _workspace_root() -> Path:
    return Path.cwd().resolve()


def _is_within_workspace(path: Path) -> bool:
    root = _workspace_root()
    return path == root or root in path.parents


def _is_hidden_relative(rel_path: Path) -> bool:
    parts = [p for p in rel_path.parts if p not in ("", ".")]
    return any(part.startswith(".") for part in parts)


def _is_excluded_relative(rel_path: Path) -> bool:
    parts = [p for p in rel_path.parts if p not in ("", ".")]
    return any(part in EXCLUDE_DIRS for part in parts)


def _to_workspace_relative(path: Path) -> str:
    root = _workspace_root()
    if path == root:
        return "."
    return path.relative_to(root).as_posix()


def _resolve_workspace_path(path_value: str | None) -> Path:
    root = _workspace_root()
    candidate = root if not path_value or path_value in ("", ".") else (root / path_value).resolve()
    if candidate != root and root not in candidate.parents:
        raise web.HTTPForbidden(text=json.dumps({"error": "Path is outside workspace"}), content_type="application/json")
    return candidate


def _node_signature(node: dict) -> str:
    return json.dumps(node, sort_keys=True, separators=(",", ":"))


def _format_mtime(path: Path) -> str:
    stat = path.stat()
    return datetime.fromtimestamp(stat.st_mtime, timezone.utc).isoformat()


def _build_tree(path: Path, depth: int, show_hidden: bool, state: dict[str, int | bool]) -> dict:
    state["count"] = int(state["count"]) + 1
    if int(state["count"]) > MAX_TREE_ENTRIES:
        state["truncated"] = True
        return {
            "name": "." if path == _workspace_root() else path.name,
            "path": _to_workspace_relative(path),
            "type": "dir" if path.is_dir() else "file",
        }

    rel_path = _to_workspace_relative(path)
    node = {
        "name": "." if rel_path == "." else path.name,
        "path": rel_path,
        "type": "dir" if path.is_dir() else "file",
    }

    if not path.is_dir():
        try:
            node["size"] = path.stat().st_size
        except OSError:
            pass
        return node

    if depth <= 0:
        try:
            count = 0
            for entry in path.iterdir():
                try:
                    rel = entry.relative_to(_workspace_root())
                except ValueError:
                    continue
                if _is_excluded_relative(rel):
                    continue
                if not show_hidden and _is_hidden_relative(rel):
                    continue
                count += 1
            if count > 0:
                node["child_count"] = count
        except OSError:
            pass
        return node

    children: list[dict] = []
    try:
        entries = sorted(path.iterdir(), key=lambda p: (not p.is_dir(), p.name.lower()))
    except OSError:
        node["children"] = []
        return node

    for entry in entries:
        try:
            rel = entry.relative_to(_workspace_root())
        except ValueError:
            continue
        if _is_excluded_relative(rel):
            continue
        if not show_hidden and _is_hidden_relative(rel):
            continue
        if int(state["count"]) >= MAX_TREE_ENTRIES:
            state["truncated"] = True
            break
        children.append(_build_tree(entry, depth - 1, show_hidden, state))

    node["children"] = children
    return node


def _is_text_file(path: Path, content_type: str | None) -> bool:
    if content_type and content_type.startswith("text/"):
        return True
    return path.suffix.lower() in TEXT_EXTENSIONS


async def _broadcast_workspace_tree_if_changed(force: bool = False) -> None:
    global _workspace_last_signature, _workspace_last_emit_at
    root = _workspace_root()
    state: dict[str, int | bool] = {"count": 0, "truncated": False}
    tree = _build_tree(root, depth=2, show_hidden=_workspace_show_hidden, state=state)
    update = {
        "path": ".",
        "root": tree,
        "truncated": bool(state["truncated"]),
    }
    signature = _node_signature(update)
    if not force and _workspace_last_signature == signature:
        return
    _workspace_last_signature = signature
    _workspace_last_emit_at = asyncio.get_running_loop().time()
    await broadcast_event("workspace_update", {"updates": [update]})


async def _workspace_poll_loop() -> None:
    try:
        while _workspace_visible:
            await _broadcast_workspace_tree_if_changed()
            await asyncio.sleep(_workspace_poll_interval_s)
    except asyncio.CancelledError:
        raise


def _compress_paths(paths: list[str]) -> list[str]:
    normalized = sorted(set((p or ".").replace("\\", "/") for p in paths), key=len)
    if "." in normalized:
        return ["."]
    filtered: list[str] = []
    existing = set(normalized)
    for candidate in normalized:
        current = candidate
        keep = True
        while "/" in current:
            current = current.rsplit("/", 1)[0]
            if current in existing:
                keep = False
                break
        if keep:
            filtered.append(candidate)
    return filtered


def _build_workspace_update(path_value: str) -> dict | None:
    try:
        target = _resolve_workspace_path(path_value)
    except web.HTTPForbidden:
        return None
    if not target.exists():
        return None
    depth = 2 if path_value == "." else 2
    state: dict[str, int | bool] = {"count": 0, "truncated": False}
    tree = _build_tree(target, depth=depth, show_hidden=_workspace_show_hidden, state=state)
    return {
        "path": path_value,
        "root": tree,
        "truncated": bool(state["truncated"]),
    }


async def _emit_workspace_updates(updates: list[dict]) -> None:
    global _workspace_last_emit_at
    if not updates or not _workspace_visible:
        return
    _workspace_last_emit_at = asyncio.get_running_loop().time()
    await broadcast_event("workspace_update", {"updates": updates})


async def _flush_workspace_updates_after(delay_s: float) -> None:
    global _workspace_throttle_task, _workspace_pending_updates
    try:
        await asyncio.sleep(delay_s)
    except asyncio.CancelledError:
        return
    updates = list(_workspace_pending_updates.values())
    _workspace_pending_updates = {}
    _workspace_throttle_task = None
    await _emit_workspace_updates(updates)


async def _schedule_workspace_updates(updates: list[dict]) -> None:
    global _workspace_throttle_task, _workspace_pending_updates
    if not updates:
        return
    loop = asyncio.get_running_loop()
    elapsed = loop.time() - _workspace_last_emit_at
    if elapsed >= _workspace_update_throttle_s and _workspace_throttle_task is None and not _workspace_pending_updates:
        await _emit_workspace_updates(updates)
        return
    for update in updates:
        _workspace_pending_updates[update["path"]] = update
    if _workspace_throttle_task is None:
        delay = max(_workspace_update_throttle_s - elapsed, 0.0)
        _workspace_throttle_task = asyncio.create_task(_flush_workspace_updates_after(delay))


async def _workspace_watch_loop(stop_event: Event) -> None:
    if awatch is None:
        await _workspace_poll_loop()
        return
    root = _workspace_root()
    try:
        async for changes in awatch(
            root,
            recursive=True,
            stop_event=stop_event,
            debounce=_workspace_watch_debounce_ms,
            step=_workspace_watch_step_ms,
        ):
            if not _workspace_visible:
                continue
            targets: set[str] = set()
            for _, changed in changes:
                changed_path = Path(changed).resolve()
                if not _is_within_workspace(changed_path):
                    continue
                rel = _to_workspace_relative(changed_path)
                rel_path = Path(rel)
                if _is_excluded_relative(rel_path):
                    continue
                if not _workspace_show_hidden and _is_hidden_relative(rel_path):
                    continue
                target = "." if rel == "." else _to_workspace_relative(changed_path.parent)
                targets.add(target)
            if not targets:
                continue
            updates = []
            for target in _compress_paths(list(targets)):
                update = _build_workspace_update(target)
                if update:
                    updates.append(update)
            await _schedule_workspace_updates(updates)
    except asyncio.CancelledError:
        raise


async def _set_workspace_visibility(visible: bool, show_hidden: bool) -> None:
    global _workspace_visible
    global _workspace_show_hidden
    global _workspace_poll_task
    global _workspace_watch_stop_event
    global _workspace_pending_updates
    global _workspace_throttle_task
    async with _workspace_poll_lock:
        _workspace_visible = visible
        _workspace_show_hidden = show_hidden
        if not visible:
            if _workspace_watch_stop_event is not None:
                _workspace_watch_stop_event.set()
            if _workspace_poll_task and not _workspace_poll_task.done():
                _workspace_poll_task.cancel()
                try:
                    await _workspace_poll_task
                except asyncio.CancelledError:
                    pass
            _workspace_poll_task = None
            _workspace_watch_stop_event = None
            _workspace_pending_updates = {}
            if _workspace_throttle_task and not _workspace_throttle_task.done():
                _workspace_throttle_task.cancel()
                try:
                    await _workspace_throttle_task
                except asyncio.CancelledError:
                    pass
            _workspace_throttle_task = None
            return

        await _broadcast_workspace_tree_if_changed(force=True)
        if _workspace_poll_task is None or _workspace_poll_task.done():
            if awatch is None:
                _workspace_poll_task = asyncio.create_task(_workspace_poll_loop())
            else:
                _workspace_watch_stop_event = Event()
                _workspace_poll_task = asyncio.create_task(_workspace_watch_loop(_workspace_watch_stop_event))


async def get_workspace_tree(request: web.Request) -> web.Response:
    path_value = request.query.get("path", "")
    depth = int(request.query.get("depth", DEFAULT_TREE_DEPTH))
    depth = max(0, min(MAX_TREE_DEPTH, depth))
    show_hidden = request.query.get("show_hidden", "0") in {"1", "true", "yes"}

    target = _resolve_workspace_path(path_value)
    if not target.exists():
        return web.json_response({"error": "Path not found"}, status=404)

    state: dict[str, int | bool] = {"count": 0, "truncated": False}
    tree = _build_tree(target, depth=depth, show_hidden=show_hidden, state=state)
    return web.json_response({"root": tree, "truncated": bool(state["truncated"])})


async def get_workspace_file(request: web.Request) -> web.Response:
    path_value = request.query.get("path")
    if not path_value:
        return web.json_response({"error": "Missing path"}, status=400)

    max_bytes = int(request.query.get("max", DEFAULT_PREVIEW_BYTES))
    max_bytes = max(256, min(MAX_PREVIEW_BYTES, max_bytes))

    target = _resolve_workspace_path(path_value)
    if not target.exists():
        return web.json_response({"error": "Path not found"}, status=404)
    if target.is_dir():
        return web.json_response({"error": "Path is a directory"}, status=400)

    rel_path = _to_workspace_relative(target)
    content_type = mimetypes.guess_type(str(target))[0] or "application/octet-stream"
    stat = target.stat()
    base = {
        "path": rel_path,
        "size": stat.st_size,
        "mtime": _format_mtime(target),
        "content_type": content_type,
    }

    if content_type.startswith("image/"):
        return web.json_response({
            **base,
            "kind": "image",
            "url": f"/workspace/raw?path={rel_path}",
        })

    if _is_text_file(target, content_type):
        with target.open('rb') as source:
            data = source.read(max_bytes + 1)
        truncated = len(data) > max_bytes
        if truncated:
            data = data[:max_bytes]
        try:
            text = data.decode("utf-8")
            lossless = True
        except UnicodeDecodeError:
            text = data.decode("utf-8", errors="replace")
            lossless = False
        if request.query.get('mode') == 'edit' and (truncated or not lossless):
            return web.json_response({"error": "File is not a complete, lossless UTF-8 editor snapshot. Download it instead."}, status=413 if truncated else 415)
        return web.json_response({
            **base,
            "kind": "text",
            "text": text,
            "truncated": truncated,
            "lossless": lossless,
            "editable": not truncated and lossless,
            "revision": hashlib.sha256(data).hexdigest() if not truncated and lossless else None,
        })

    return web.json_response({
        **base,
        "kind": "binary",
        "truncated": stat.st_size > max_bytes,
    })


async def classic_update_file(request: web.Request) -> web.Response:
    try:
        data = await request.json()
    except ValueError:
        return web.json_response({'error': 'Invalid JSON', 'code': 'invalid_file_request'}, status=400)
    if isinstance(data, dict) and 'expected_revision' not in data:
        return web.json_response({'error': 'expected_revision required', 'code': 'revision_required'}, status=428)
    if not isinstance(data, dict) or set(data) != {'path', 'content', 'expected_revision'} or not isinstance(data['content'], str):
        return web.json_response({'error': 'path, text content and expected_revision required', 'code': 'invalid_file_request'}, status=400)
    class CapturedRequest:
        async def json(self):
            return {**data, 'editor_snapshot': True}
    response = await update_workspace_file(CapturedRequest())
    body = json.loads(response.body)
    if response.status >= 400:
        body.setdefault('code', 'revision_conflict' if response.status == 409 else 'invalid_file_request')
    else:
        body.update(text=data['content'], content=data['content'], truncated=False)
    return web.json_response(body, status=response.status)


async def update_workspace_file(request: web.Request) -> web.Response:
    """PUT /workspace/file – write content to a workspace file."""
    try:
        data = await request.json()
    except (json.JSONDecodeError, ValueError):
        return web.json_response({"error": "Invalid JSON"}, status=400)

    path_value = data.get("path")
    if not path_value:
        return web.json_response({"error": "Missing path"}, status=400)

    content = data.get("content")
    if content is None:
        return web.json_response({"error": "Missing content"}, status=400)

    content_str = str(content)
    if len(content_str.encode("utf-8")) > MAX_FILE_WRITE_BYTES:
        return web.json_response({"error": "Content too large"}, status=413)

    target = _resolve_workspace_path(path_value)
    if target.is_dir():
        return web.json_response({"error": "Path is a directory"}, status=400)

    expected_revision = data.get("expected_revision")
    if data.get("editor_snapshot"):
        if not isinstance(expected_revision, str):
            return web.json_response({"error": "Editor save requires a complete snapshot revision"}, status=400)
        if not target.exists():
            return web.json_response({"error": "Editor source file no longer exists"}, status=409)
        with target.open('rb') as source:
            snapshot = source.read(MAX_PREVIEW_BYTES + 1)
        if len(snapshot) > MAX_PREVIEW_BYTES:
            return web.json_response({"error": "Editor source snapshot is incomplete"}, status=413)
        try:
            snapshot.decode('utf-8')
        except UnicodeDecodeError:
            return web.json_response({"error": "Editor source snapshot is not lossless UTF-8"}, status=415)
    if expected_revision is not None:
        if not isinstance(expected_revision, str):
            return web.json_response({"error": "Invalid expected_revision"}, status=400)
        current = target.stat() if target.exists() else None
        revision = _file_revision(target) if current else None
        if revision != expected_revision:
            return web.json_response({"error": "File changed since it was opened. Refresh before saving."}, status=409)
    target.parent.mkdir(parents=True, exist_ok=True)
    if data.get('create_only'):
        try:
            with target.open('x', encoding='utf-8') as destination:
                destination.write(content_str)
        except FileExistsError:
            return web.json_response({'error': 'Save copy destination already exists'}, status=409)
    else:
        target.write_text(content_str, encoding="utf-8")

    stat = target.stat()
    return web.json_response({
        "path": _to_workspace_relative(target),
        "size": stat.st_size,
        "mtime": _format_mtime(target),
        "revision": _file_revision(target),
    })


async def delete_workspace_file(request: web.Request) -> web.Response:
    """DELETE /workspace/file – remove a file from the workspace."""
    path_value = request.query.get("path", "")
    if not path_value:
        return web.json_response({"error": "Missing path"}, status=400)

    try:
        target = _resolve_workspace_path(path_value)
    except web.HTTPForbidden:
        return web.json_response({"error": "Forbidden"}, status=403)

    if not target.exists():
        return web.json_response({"error": "File not found"}, status=404)
    if target.is_dir():
        return web.json_response({"error": "Path is a directory"}, status=400)

    rel_path = _to_workspace_relative(target)
    target.unlink()
    return web.json_response({
        "path": rel_path,
        "name": target.name,
        "deleted": True,
    })


def _normalize_entry_name(raw: str | None) -> str | None:
    """Validate and normalize a filename (no slashes, not '.' or '..')."""
    name = (raw or "").strip()
    if not name or name in (".", ".."):
        return None
    if "/" in name or "\\" in name:
        return None
    if Path(name).name != name:
        return None
    return name


async def create_workspace_file(request: web.Request) -> web.Response:
    """POST /workspace/create – create a new file in a workspace directory."""
    try:
        data = await request.json()
    except (json.JSONDecodeError, ValueError):
        return web.json_response({"error": "Invalid JSON"}, status=400)

    filename = _normalize_entry_name(data.get("name"))
    if not filename:
        return web.json_response({"error": "Invalid filename"}, status=400)

    content = data.get("content")
    if not isinstance(content, str):
        return web.json_response({"error": "Missing content"}, status=400)

    if len(content.encode("utf-8")) > MAX_FILE_WRITE_BYTES:
        return web.json_response({"error": "Content too large"}, status=413)

    try:
        target_dir = _resolve_workspace_path(data.get("path"))
    except web.HTTPForbidden:
        return web.json_response({"error": "Forbidden"}, status=403)

    if not target_dir.is_dir():
        return web.json_response({"error": "Directory not found"}, status=404)

    dest = target_dir / filename
    if dest.exists():
        return web.json_response(
            {"error": "File already exists", "code": "file_exists"}, status=409,
        )

    try:
        with dest.open("x", encoding="utf-8") as handle:
            handle.write(content)
    except FileExistsError:
        return web.json_response({"error": "File already exists", "code": "file_exists"}, status=409)
    stat = dest.stat()
    return web.json_response({
        "path": _to_workspace_relative(dest),
        "name": filename,
        "content": content,
        "truncated": False,
        "revision": _file_revision(dest),
        "size": stat.st_size,
        "mtime": _format_mtime(dest),
    })


async def rename_workspace_file(request: web.Request) -> web.Response:
    """POST /workspace/rename – rename a file or folder."""
    try:
        data = await request.json()
    except (json.JSONDecodeError, ValueError):
        return web.json_response({"error": "Invalid JSON"}, status=400)

    path_value = data.get("path")
    if not path_value:
        return web.json_response({"error": "Missing path"}, status=400)

    filename = _normalize_entry_name(data.get("name"))
    if not filename:
        return web.json_response({"error": "Invalid filename"}, status=400)

    try:
        target = _resolve_workspace_path(path_value)
    except web.HTTPForbidden:
        return web.json_response({"error": "Forbidden"}, status=403)

    rel_path = _to_workspace_relative(target)
    if rel_path == ".":
        return web.json_response({"error": "Cannot rename workspace root"}, status=400)

    if not target.exists():
        return web.json_response({"error": "File not found"}, status=404)

    next_path = target.parent / filename
    if next_path == target:
        return web.json_response({"path": rel_path, "name": filename})

    if next_path.exists():
        return web.json_response(
            {"error": "File already exists", "code": "file_exists"}, status=409,
        )

    target.rename(next_path)
    return web.json_response({
        "path": _to_workspace_relative(next_path),
        "name": filename,
        "old_path": rel_path,
    })


async def move_workspace_entry(request: web.Request) -> web.Response:
    """POST /workspace/move – move a file or folder to another directory."""
    try:
        data = await request.json()
    except (json.JSONDecodeError, ValueError):
        return web.json_response({"error": "Invalid JSON"}, status=400)

    path_value = data.get("path")
    if not path_value:
        return web.json_response({"error": "Missing path"}, status=400)

    target_value = data.get("target")
    if not target_value:
        return web.json_response({"error": "Missing target"}, status=400)

    try:
        source = _resolve_workspace_path(path_value)
    except web.HTTPForbidden:
        return web.json_response({"error": "Forbidden"}, status=403)

    rel_source = _to_workspace_relative(source)
    if rel_source == ".":
        return web.json_response({"error": "Cannot move workspace root"}, status=400)

    if not source.exists():
        return web.json_response({"error": "File not found"}, status=404)

    try:
        target_dir = _resolve_workspace_path(target_value)
    except web.HTTPForbidden:
        return web.json_response({"error": "Forbidden"}, status=403)

    if not target_dir.is_dir():
        return web.json_response({"error": "Target is not a directory"}, status=400)

    filename = source.name
    next_path = target_dir / filename

    if next_path == source:
        return web.json_response({"path": rel_source, "name": filename})

    if source.is_dir():
        rel_target = _to_workspace_relative(target_dir)
        if rel_target == rel_source or rel_target.startswith(f"{rel_source}/"):
            return web.json_response(
                {"error": "Cannot move a folder into itself"}, status=400,
            )

    if next_path.exists():
        return web.json_response(
            {"error": "Target already exists", "code": "file_exists"}, status=409,
        )

    source.rename(next_path)
    return web.json_response({
        "path": _to_workspace_relative(next_path),
        "name": filename,
        "old_path": rel_source,
        "target": _to_workspace_relative(target_dir),
    })


async def upload_workspace_file(request: web.Request) -> web.Response:
    """POST /workspace/upload – upload a file via multipart form data."""
    target_dir = request.query.get("path", "")
    overwrite = request.query.get("overwrite", "") == "1"
    try:
        reader = await request.multipart()
    except Exception:
        return web.json_response({"error": "Invalid form data"}, status=400)

    field = await reader.next()
    if field is None or field.name != "file":
        return web.json_response({"error": "Missing file"}, status=400)

    filename = field.filename or "upload"
    # Strip any directory components from filename for safety
    from urllib.parse import unquote
    filename = unquote(filename).replace("\\", "/").split("/")[-1]
    if not filename or filename in (".", ".."):
        return web.json_response({"error": "Invalid filename"}, status=400)
    # Resolve target directory
    dest_dir = _resolve_workspace_path(target_dir) if target_dir else _workspace_root()
    if not dest_dir.is_dir():
        dest_dir = dest_dir.parent
    dest_dir.mkdir(parents=True, exist_ok=True)

    dest = dest_dir / filename
    # Prevent overwriting outside workspace
    resolved = dest.resolve()
    root = _workspace_root()
    if resolved != root and root not in resolved.parents:
        return web.json_response({"error": "Path is outside workspace"}, status=403)

    # Conflict check: return 409 if file exists and overwrite not requested
    if resolved.exists() and not overwrite:
        return web.json_response(
            {"error": "File already exists", "code": "file_exists"},
            status=409,
        )

    from .instance_settings import upload_limit_mb
    max_upload_bytes = (await upload_limit_mb()) * 1024 * 1024
    total = 0
    with open(resolved, "wb") as f:
        while True:
            chunk = await field.read_chunk(8192)
            if not chunk:
                break
            total += len(chunk)
            if total > max_upload_bytes:
                f.close()
                resolved.unlink(missing_ok=True)
                return web.json_response({"error": "File too large"}, status=413)
            f.write(chunk)

    stat = resolved.stat()
    return web.json_response({
        "path": _to_workspace_relative(resolved),
        "size": stat.st_size,
        "mtime": _format_mtime(resolved),
    })


async def get_workspace_raw(request: web.Request) -> web.StreamResponse:
    path_value = request.query.get("path")
    if not path_value:
        return web.json_response({"error": "Missing path"}, status=400)
    target = _resolve_workspace_path(path_value)
    if not target.exists() or target.is_dir():
        return web.json_response({"error": "Path not found"}, status=404)
    content_type = mimetypes.guess_type(str(target))[0] or 'application/octet-stream'
    headers = {'X-Content-Type-Options': 'nosniff', 'Content-Security-Policy': "sandbox; default-src 'none'"}
    if content_type in {'text/html', 'application/xhtml+xml', 'image/svg+xml'} or content_type == 'application/octet-stream':
        headers['Content-Disposition'] = 'attachment'
    return web.FileResponse(target, headers=headers)


async def attach_workspace_file(request: web.Request) -> web.Response:
    try:
        data = await request.json()
    except json.JSONDecodeError:
        return web.json_response({"error": "Invalid JSON"}, status=400)

    path_value = (data or {}).get("path")
    if not path_value:
        return web.json_response({"error": "Missing path"}, status=400)

    target = _resolve_workspace_path(path_value)
    if not target.exists() or target.is_dir():
        return web.json_response({"error": "Path not found"}, status=404)

    blob = target.read_bytes()
    content_type = mimetypes.guess_type(str(target))[0] or "application/octet-stream"
    rel_path = _to_workspace_relative(target)

    db = await get_db()
    media_id = await db.create_media(
        filename=target.name,
        content_type=content_type,
        data=blob,
        thumbnail=None,
        metadata={
            "size": len(blob),
            "workspace_path": rel_path,
        },
    )
    return web.json_response({"media_id": media_id})


async def set_workspace_visibility_handler(request: web.Request) -> web.Response:
    try:
        data = await request.json()
    except json.JSONDecodeError:
        return web.json_response({"error": "Invalid JSON"}, status=400)

    visible = bool((data or {}).get("visible", False))
    show_hidden = bool((data or {}).get("show_hidden", False))
    subscription = data.get('subscription_id', 'legacy')
    if not isinstance(subscription, str) or not subscription or len(subscription) > 128:
        return web.json_response({'error': 'Invalid subscription_id'}, status=400)
    if visible:
        _workspace_subscriptions[subscription] = show_hidden
    else:
        _workspace_subscriptions.pop(subscription, None)
    await _set_workspace_visibility(bool(_workspace_subscriptions), any(_workspace_subscriptions.values()))
    return web.json_response({"ok": True, "visible": visible, "show_hidden": show_hidden})


async def release_workspace_subscription(subscription: str) -> None:
    _workspace_subscriptions.pop(subscription, None)
    await _set_workspace_visibility(bool(_workspace_subscriptions), any(_workspace_subscriptions.values()))


async def shutdown_workspace_manager() -> None:
    _workspace_subscriptions.clear()
    await _set_workspace_visibility(False, _workspace_show_hidden)


async def download_workspace_folder(request: web.Request) -> web.StreamResponse:
    """Stream a workspace folder as a ZIP archive."""
    import zipfile
    import io

    raw_path = request.query.get("path", ".")
    show_hidden = request.query.get("show_hidden", "0") == "1"
    root = _workspace_root()
    target = (root / raw_path).resolve()

    if not _is_within_workspace(target):
        return web.json_response({"error": "Path outside workspace"}, status=403)
    if not target.is_dir():
        return web.json_response({"error": "Not a directory"}, status=400)

    folder_name = target.name or "workspace"
    buf = io.BytesIO()
    with zipfile.ZipFile(buf, "w", zipfile.ZIP_DEFLATED) as zf:
        for entry in sorted(target.rglob("*")):
            if not entry.is_file():
                continue
            rel = entry.relative_to(target)
            if _is_excluded_relative(rel):
                continue
            if not show_hidden and _is_hidden_relative(rel):
                continue
            zf.write(entry, str(rel))

    buf.seek(0)
    return web.Response(
        body=buf.read(),
        content_type="application/zip",
        headers={
            "Content-Disposition": f'attachment; filename="{folder_name}.zip"',
        },
    )


_file_views = FileViewRequests()


async def request_file_view(request):
    from .. import agent_attachments
    from .pi_tools import _loopback
    if not _loopback(request) or request.headers.get('Origin'):
        return web.json_response({'error': 'Local tool connection required'}, status=403)
    try:
        mode, session = agent_attachments.resolve_token(request.headers.get('Authorization', '').removeprefix('Bearer '))
        owner = agent_attachments.active_for(session)
        def check():
            if not owner or agent_attachments.active_for(session) is not owner or owner['mode'] != mode or (session is not None and session != owner['session_id']):
                raise PermissionError('No matching active turn')
        check()
        payload = await request.json()
        if not isinstance(payload, dict) or not {'path'} <= set(payload) <= {'path', 'target'} or not isinstance(payload['path'], str) or payload.get('target', 'tab') != 'tab':
            raise ValueError('Expected a workspace path')
        target = _resolve_workspace_path(payload['path'])
        if not target.is_file():
            raise ValueError('Workspace file does not exist')
        async def publish(event, data):
            from .sse import broadcast_session_event
            await broadcast_session_event(event, data, owner['session_id'])
        result = await _file_views.request(owner['session_id'], _to_workspace_relative(target), check, publish)
        return web.json_response(result)
    except (PermissionError, web.HTTPForbidden):
        return web.json_response({'error': 'Forbidden file-view request'}, status=403)
    except (ValueError, TypeError) as exc:
        return web.json_response({'error': str(exc)}, status=400)


async def acknowledge_classic_file_view(payload):
    request_id = payload.get('request_id')
    if not isinstance(request_id, str) or request_id not in _file_views.pending:
        return None
    chat = payload.get('chat_jid')
    outcome = payload.get('outcome')
    if not isinstance(chat, str) or not chat.startswith('gi:') or not isinstance(outcome, dict):
        return web.json_response({'error': 'Scoped browser outcome required'}, status=400)
    if type(outcome.get('ok')) is not bool or type(outcome.get('opened')) is not bool:
        return web.json_response({'error': 'Invalid browser outcome'}, status=400)
    try:
        _file_views.acknowledge(request_id, chat[3:], 'opened' if outcome['ok'] and outcome['opened'] else 'rejected')
    except PermissionError:
        return web.json_response({'error': 'Turn no longer owns this request'}, status=403)
    except (ValueError, LookupError):
        return web.json_response({'error': 'No matching file-view request'}, status=404)
    return web.json_response({'ok': True})


async def acknowledge_file_view(request):
    try:
        payload = await request.json()
        if not isinstance(payload, dict) or set(payload) != {'session_id', 'status'}:
            raise ValueError('Expected session_id and status')
        _file_views.acknowledge(request.match_info['id'], payload['session_id'], payload['status'])
        return web.json_response({'ok': True})
    except PermissionError:
        return web.json_response({'error': 'Expired turn'}, status=403)
    except LookupError as exc:
        return web.json_response({'error': str(exc)}, status=404)
    except (ValueError, TypeError) as exc:
        return web.json_response({'error': str(exc)}, status=400)


async def classic_workspace_tree(request):
    response = await get_workspace_tree(request)
    if response.status != 200:
        return response
    payload = json.loads(response.body)
    return web.json_response({**payload['root'], 'truncated': payload['truncated']},
                             headers={'Cache-Control': 'no-store'})


async def workspace_index(request):
    if request.query.get('scope', 'all') not in {'all', 'workspace'}:
        return web.json_response({'error': 'Unsupported index scope'}, status=400)
    if request.method == 'POST':
        return web.json_response({'error': 'Workspace full-text indexing is unavailable',
                                  'code': 'workspace_index_unavailable'}, status=501)
    # The filesystem explorer works independently of full-text indexing.
    return web.json_response({'state': 'failed', 'available': False, 'roots': ['.'],
                              'last_error': 'Workspace full-text indexing is unavailable'},
                             headers={'Cache-Control': 'no-store'})


async def workspace_stat(request):
    path = request.query.get('path')
    if not path:
        return web.json_response({'error': 'Missing path'}, status=400)
    target = _resolve_workspace_path(path)
    if not target.exists():
        return web.json_response({'error': 'File not found'}, status=404)
    stat = target.stat()
    result = {'path': _to_workspace_relative(target), 'size': stat.st_size,
              'mtime': stat.st_mtime, 'type': 'directory' if target.is_dir() else 'file'}
    if target.is_file() and stat.st_size <= 256 * 1024:
        content = target.read_bytes()
        try:
            content.decode('utf-8', errors='strict')
        except UnicodeDecodeError:
            pass
        else:
            result['revision'] = hashlib.sha256(content).hexdigest()
    return web.json_response(result, headers={'Cache-Control': 'no-store'})


def setup_routes(app: web.Application) -> None:
    app.router.add_post('/internal/agent-tools/open-file', request_file_view)
    app.router.add_post('/workspace/view-requests/{id}/ack', acknowledge_file_view)
    app.router.add_get("/workspace/tree", get_workspace_tree)
    app.router.add_get('/api/workspace/tree', classic_workspace_tree)
    app.router.add_get('/api/workspace/stat', workspace_stat)
    app.router.add_get('/workspace/stat', workspace_stat)
    app.router.add_get('/api/workspace/raw', get_workspace_raw)
    app.router.add_get('/api/workspace/index', workspace_index)
    app.router.add_post('/api/workspace/index', workspace_index)
    app.router.add_delete('/api/workspace/file', delete_workspace_file)
    app.router.add_post('/api/workspace/rename', rename_workspace_file)
    app.router.add_post('/api/workspace/move', move_workspace_entry)
    app.router.add_post('/api/workspace/upload', upload_workspace_file)
    app.router.add_get("/api/workspace/file", get_workspace_file)
    app.router.add_put("/api/workspace/file", classic_update_file)
    app.router.add_post("/api/workspace/file", create_workspace_file)
    app.router.add_post("/api/workspace/create", create_workspace_file)
    app.router.add_get("/workspace/file", get_workspace_file)
    app.router.add_put("/workspace/file", update_workspace_file)
    app.router.add_delete("/workspace/file", delete_workspace_file)
    app.router.add_post("/workspace/create", create_workspace_file)
    app.router.add_post("/workspace/rename", rename_workspace_file)
    app.router.add_post("/workspace/move", move_workspace_entry)
    app.router.add_get("/workspace/raw", get_workspace_raw)
    app.router.add_get("/workspace/download", download_workspace_folder)
    app.router.add_post("/workspace/attach", attach_workspace_file)
    app.router.add_post("/workspace/upload", upload_workspace_file)
    app.router.add_post("/workspace/visibility", set_workspace_visibility_handler)
