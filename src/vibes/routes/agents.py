"""ACP agent route handlers."""

import base64
import json
import uuid
import logging
import re
from aiohttp import web
import asyncio
from ..db import get_db
from .. import agent_attachments
from ..config import get_config
from .. import acp_client
from ..copilot_host import backend as copilot_backend
from ..opengraph import queue_link_preview_fetch
from ..acp_client import (
    send_message_multimodal as send_acp_message_multimodal,
    is_agent_running as is_acp_running,
    set_request_callback as set_acp_request_callback,
    set_whitelist_checker,
    respond_to_request as respond_to_acp_request,
    prompt_from_action,
)
from ..pi_client import (
    send_message_multimodal as send_pi_message_multimodal,
    is_pi_running,
    inspect_session_stats,
    is_busy as is_pi_busy,
    send_rpc_fire_and_forget as send_pi_rpc_fire_and_forget,
    set_request_callback as set_pi_request_callback,
    respond_to_request as respond_to_pi_request,
)
from ..slash_commands import parse_command, execute_command
from ..tasks import enqueue
from .sse import broadcast_event

_DATA_URI_MARKDOWN_IMAGE_RE = re.compile(
    r"!\[(?P<alt>[^\]]*)\]\((?P<uri>data:(?P<mime>image/[^;\)]+);base64,(?P<b64>[A-Za-z0-9+/=\s]+))\)"
)


async def _extract_and_store_data_uri_images(db, text: str) -> str:
    """Replace markdown data: image URIs with /media/<id> URLs.

    Some browsers/DOM paths can become unhappy with very large data URIs.
    Converting them to first-class media keeps final rendering stable.
    """
    if not text or "data:image/" not in text:
        return text

    async def _replace(match: re.Match) -> str:
        alt = match.group("alt")
        mime = match.group("mime")
        b64 = (match.group("b64") or "").strip()
        # data URIs sometimes include newlines; remove whitespace for decode.
        b64 = "".join(b64.split())
        try:
            data = base64.b64decode(b64)
        except Exception:
            return match.group(0)

        ext = mime.split("/", 1)[-1] if mime else "png"
        media_id = await db.create_media(
            filename=f"inline.{ext}",
            content_type=mime or "image/png",
            data=data,
            thumbnail=None,
            metadata={"source": "agent", "inline": True},
        )
        return f"![{alt}](/media/{media_id})"

    # Python's re.sub doesn't support async replacement; do a manual scan.
    out = []
    last = 0
    for m in _DATA_URI_MARKDOWN_IMAGE_RE.finditer(text):
        out.append(text[last:m.start()])
        out.append(await _replace(m))
        last = m.end()
    out.append(text[last:])
    return "".join(out)

logger = logging.getLogger(__name__)
_PREVIEW_MAX_CHARS_PER_LINE = 160
_MAX_TURN_PREVIEWS = 128
_turn_previews: dict[str, dict] = {}


def _serialize_followup_event(item: dict) -> dict:
    return {
        "row_id": item["row_id"],
        "thread_id": item["thread_id"],
        "agent_id": item["agent_id"],
        "message_id": item["message_id"],
        "content": item["content"],
        "mode": item.get("mode", "queue"),
        "created_at": item.get("created_at"),
        "emulated": bool(item.get("emulated")),
    }


def _estimate_total_lines(text: str, max_chars_per_line: int = _PREVIEW_MAX_CHARS_PER_LINE) -> int:
    value = (text or "").replace("\r\n", "\n")
    if not value:
        return 0
    return sum(max(1, (len(line) + max_chars_per_line - 1) // max_chars_per_line) for line in value.split("\n"))


def _register_turn_preview(turn_id: str, thread_id: int, agent_id: str) -> None:
    _turn_previews[turn_id] = {
        "thread_id": thread_id,
        "agent_id": agent_id,
        "draft": "",
        "thought": "",
        "expanded": {"draft": False, "thought": False},
    }
    while get_config().default_agent.lower() != 'copilot-ffi' and len(_turn_previews) > _MAX_TURN_PREVIEWS:
        oldest = next(iter(_turn_previews))
        _turn_previews.pop(oldest, None)


def _update_turn_preview(turn_id: str, *, draft: str | None = None, thought: str | None = None) -> None:
    preview = _turn_previews.get(turn_id)
    if preview is None:
        return
    if draft is not None:
        preview["draft"] = draft
    if thought is not None:
        preview["thought"] = thought


def _classic_preview_requested(session_id: str) -> bool:
    from .sse import has_classic_subscription
    return has_classic_subscription(session_id)


def _is_panel_expanded(turn_id: str, panel: str) -> bool:
    preview = _turn_previews.get(turn_id)
    if preview is None:
        return False
    expanded = preview.get("expanded")
    if not isinstance(expanded, dict):
        return False
    return bool(expanded.get(panel))


def _set_panel_expanded(turn_id: str, panel: str, expanded: bool) -> bool:
    preview = _turn_previews.get(turn_id)
    if preview is None:
        return False
    state = preview.get("expanded")
    if not isinstance(state, dict):
        state = {"draft": False, "thought": False}
        preview["expanded"] = state
    state[panel] = bool(expanded)
    return True


def _extract_text_from_blocks(blocks) -> str:
    parts: list[str] = []

    def _walk(node) -> None:
        if isinstance(node, dict):
            if node.get("type") == "text" and isinstance(node.get("text"), str):
                parts.append(node["text"])
            if "content" in node:
                _walk(node.get("content"))
            return
        if isinstance(node, list):
            for item in node:
                _walk(item)

    _walk(blocks)
    return "".join(parts)


def _has_meaningful_response(text_content: str, content_blocks, media_ids) -> bool:
    if str(text_content or "").strip():
        return True
    if media_ids:
        return True

    def _walk(node) -> bool:
        if isinstance(node, dict):
            block_type = node.get("type")
            if block_type in {"image", "file"}:
                return True
            if block_type == "text":
                return bool(str(node.get("text", "")).strip())
            if "content" in node:
                return _walk(node.get("content"))
            return False
        if isinstance(node, list):
            return any(_walk(item) for item in node)
        return False

    return _walk(content_blocks)


# Set up callback for agent requests
async def _handle_agent_request(request_data):
    """Broadcast agent requests to UI."""
    from ..avatar import resolve_avatar_url

    config = get_config()
    payload = dict(request_data or {})
    payload["agent_name"] = config.agent_name
    payload["agent_avatar"] = resolve_avatar_url("agent", config.agent_avatar)
    await broadcast_event("agent_request", payload)

set_acp_request_callback(_handle_agent_request)
set_pi_request_callback(_handle_agent_request)
copilot_backend.request_callback = _handle_agent_request


async def _handle_ffi_request_closed(payload):
    await broadcast_event('agent_request_closed', payload)


copilot_backend.request_closed_callback = _handle_ffi_request_closed


# Set up whitelist checker
async def _check_whitelist(title: str) -> bool:
    """Check if a tool call title is whitelisted."""
    if get_config().permission_auto_approve:
        return True
    db = await get_db()
    return await db.is_whitelisted(title)

set_whitelist_checker(_check_whitelist)


async def list_agents(request: web.Request) -> web.Response:
    """List available agents and their capabilities."""
    from ..avatar import resolve_avatar_url
    from ..acp_client import get_reported_capabilities

    config = get_config()
    default_mode = config.default_agent.lower()
    agents = []
    pi_model = await _resolve_pi_model(config)
    agent_avatar = resolve_avatar_url("agent", config.agent_avatar)

    if default_mode == 'copilot-ffi':
        state = copilot_backend.status()
        return web.json_response({'agents': [{'id': 'default', 'name': config.agent_name,
            'description': 'Copilot native FFI', 'model': config.copilot_model,
            'status': 'running' if state['ready'] else 'stopped', 'actions': [],
            'reported_capabilities': {'loadSession': True}, 'backend_status': state}], 'user': None})
    if default_mode == "pi":
        agents.append({
            "id": "default",
            "name": config.agent_name,
            "avatar_url": agent_avatar,
            "description": f"Pi agent ({config.pi_agent})",
            "model": pi_model,
            "status": "running" if is_pi_running() else "stopped",
            "actions": []
        })
    else:
        agents.append({
            "id": "default",
            "name": config.agent_name,
            "avatar_url": agent_avatar,
            "description": f"ACP agent ({config.acp_agent})",
            "model": config.acp_agent,
            "status": "running" if is_acp_running() else "stopped",
            "actions": []
        })

    if config.pi_enabled and default_mode != "pi":
        agents.append({
            "id": "pi",
            "name": "Pi",
            "description": f"Pi agent ({config.pi_agent})",
            "model": pi_model,
            "status": "running" if is_pi_running() else "stopped",
            "actions": []
        })

    if default_mode != "acp":
        agents.append({
            "id": "acp",
            "name": config.agent_name,
            "description": f"ACP agent ({config.acp_agent})",
            "model": config.acp_agent,
            "status": "running" if is_acp_running() else "stopped",
            "actions": []
        })

    for agent in agents:
        if agent['id'] == 'acp' or (agent['id'] == 'default' and default_mode != 'pi'):
            agent['reported_capabilities'] = get_reported_capabilities()

    user = {}
    if config.user_name:
        user["name"] = config.user_name
    if config.user_avatar:
        user["avatar_url"] = resolve_avatar_url("user", config.user_avatar)
    if config.user_avatar_background:
        user["avatar_background"] = config.user_avatar_background

    return web.json_response({"agents": agents, "user": user or None})


async def get_agent_status(request: web.Request) -> web.Response:
    from .. import pi_client
    session_id = request.query.get('session_id', 'default')
    with pi_client._runtimes.bind(session_id), acp_client._runtimes.bind(session_id):
        return await _get_agent_status(request)


async def _get_agent_status(request: web.Request) -> web.Response:
    """Return current agent busy state and active turns for polling."""
    from ..pi_client import is_busy as is_pi_busy

    pi_busy = is_pi_busy()
    acp_busy = False
    try:
        from ..acp_client import _state as acp_state
        acp_busy = acp_state.request_lock.locked()
    except Exception:
        pass

    # Get active turns from DB (persisted) + in-memory previews
    active_turns = []
    try:
        db = await get_db()
        active_turns = await db.get_active_turns()
    except Exception:
        pass

    # Enrich with in-memory draft/thought state
    for turn in active_turns:
        preview = _turn_previews.get(turn["turn_id"])
        if preview:
            turn["has_draft"] = bool(preview.get("draft"))
            turn["has_thought"] = bool(preview.get("thought"))

    from ..followup_store import FollowupStore
    rows = [row for row in await FollowupStore(db).list() if row['state'] == 'pending']
    queued = [row for row in rows if row['mode'] == 'queue']
    steers = [row for row in rows if row['mode'] == 'steer']
    session_id = request.query.get('session_id')
    if session_id is not None:
        from ..sessions import SessionStore
        database = await get_db()
        if not await SessionStore(database).get(session_id):
            return web.json_response({'error': 'Session not found'}, status=404)
        owners = {}
        for item in active_turns + queued + steers:
            thread = item.get('thread_id')
            if thread not in owners:
                root = await database.get_interaction(thread)
                owners[thread] = root['data'].get('session_id', 'default') if root else None
        active_turns = [{**item, 'session_id': session_id} for item in active_turns if owners[item.get('thread_id')] == session_id]
        queued = [item for item in queued if owners[item.get('thread_id')] == session_id]
        steers = [item for item in steers if owners[item.get('thread_id')] == session_id]
        pi_busy = pi_busy and bool(active_turns)
        acp_busy = acp_busy and bool(active_turns)
    ffi_busy = _ffi_busy(session_id)
    return web.json_response({
        'copilot_busy': ffi_busy,
        **({'pending_requests': copilot_backend.pending_requests(session_id)}
           if get_config().default_agent.lower() == 'copilot-ffi' else {}),
        "busy": pi_busy or acp_busy or ffi_busy,
        "pi_busy": pi_busy,
        "acp_busy": acp_busy,
        "active_turns": active_turns,
        "queued_followups": queued,
        "pending_steers": steers,
    })


async def get_turn_preview(request: web.Request) -> web.Response:
    """Return full draft/thought text captured for a live agent turn."""
    turn_id = request.match_info.get("turn_id", "")
    preview = _turn_previews.get(turn_id)
    if not preview:
        return web.json_response({"error": "Turn not found"}, status=404)

    draft = str(preview.get("draft", "") or "")
    thought = str(preview.get("thought", "") or "")
    return web.json_response({
        "turn_id": turn_id,
        "draft": draft,
        "thought": thought,
        "draft_total_lines": _estimate_total_lines(draft),
        "thought_total_lines": _estimate_total_lines(thought),
    })


async def get_agent_queue(request: web.Request) -> web.Response:
    """Return queued follow-ups and pending steering items."""
    agent_id = request.query.get("agent_id") or None
    thread_id_raw = request.query.get("thread_id")
    try:
        thread_id = int(thread_id_raw) if thread_id_raw is not None else None
    except (TypeError, ValueError):
        return web.json_response({"error": "Invalid thread_id"}, status=400)

    from ..followup_store import FollowupStore
    rows = await FollowupStore(await get_db()).list(agent_id=agent_id, thread_id=thread_id)
    items = [row for row in rows if row['state'] == 'pending' and row['mode'] == 'queue']
    steers = [row for row in rows if row['state'] == 'pending' and row['mode'] == 'steer']
    uncertain = [row for row in rows if row['state'] == 'uncertain']
    session_id = request.query.get('session_id')
    if session_id is not None:
        from ..sessions import SessionStore
        database = await get_db()
        if not await SessionStore(database).get(session_id):
            return web.json_response({'error': 'Session not found'}, status=404)
        owners = {}
        for item in items + steers + uncertain:
            root_id = item.get('thread_id')
            if root_id not in owners:
                root = await database.get_interaction(root_id)
                owners[root_id] = root['data'].get('session_id', 'default') if root else None
        items = [item for item in items if owners[item.get('thread_id')] == session_id]
        steers = [item for item in steers if owners[item.get('thread_id')] == session_id]
        uncertain = [item for item in uncertain if owners[item.get('thread_id')] == session_id]
    return web.json_response({"items": items, "pending_steers": steers, "uncertain": uncertain})


async def _persisted_queue_target(row_id, data):
    from ..followup_store import FollowupStore
    db = await get_db()
    store = FollowupStore(db)
    item = next((row for row in await store.list() if row["row_id"] == row_id), None)
    if item is not None and data.get("session_id") is not None:
        root = await db.get_interaction(item["thread_id"])
        if root is None or root["data"].get("session_id", "default") != data["session_id"]:
            item = None
    return store, item


async def reorder_queue_item(request: web.Request) -> web.Response:
    try:
        data = await request.json()
        row_id = data.get('row_id')
        if type(row_id) is not int or row_id == 0:
            raise ValueError('Invalid row_id')
        store, item = await _persisted_queue_target(row_id, data)
        found = item is not None and await store.reorder(row_id, data.get("direction"), thread_id=item["thread_id"], agent_id=item["agent_id"])
    except (ValueError, TypeError, AttributeError):
        return web.json_response({'error': 'Invalid reorder request'}, status=400)
    if not found:
        return web.json_response({'error': 'Queue item not found'}, status=404)
    items = [row for row in await store.list(thread_id=item["thread_id"], agent_id=item["agent_id"]) if row["state"] == "pending" and row["mode"] == "queue"]
    await broadcast_event('agent_queue_reordered', {'items': items})
    return web.json_response({'items': items})


async def remove_queue_item(request: web.Request) -> web.Response:
    """Remove a queued follow-up item."""
    try:
        data = await request.json()
    except json.JSONDecodeError:
        return web.json_response({"error": "Invalid JSON"}, status=400)

    try:
        row_id = data.get("row_id")
        if type(row_id) is not int or row_id == 0:
            raise ValueError("Invalid row_id")
    except (TypeError, ValueError, AttributeError):
        return web.json_response({"error": "Invalid row_id"}, status=400)

    store, item = await _persisted_queue_target(row_id, data)
    removed = await store.remove(row_id, thread_id=item["thread_id"], agent_id=item["agent_id"]) if item else None
    if not removed:
        return web.json_response({"error": "Queue item not found"}, status=404)

    payload = _serialize_followup_event(removed)
    await broadcast_event("agent_followup_removed", payload)
    return web.json_response({"removed": True, "item": payload})


async def discard_uncertain_followup(request: web.Request) -> web.Response:
    """Explicitly discard ambiguous work without retrying it."""
    try:
        data = await request.json()
    except json.JSONDecodeError:
        return web.json_response({"error": "Invalid JSON"}, status=400)
    if (not isinstance(data, dict) or type(data.get("row_id")) is not int
            or data["row_id"] >= 0 or not isinstance(data.get("session_id"), str)
            or not data["session_id"].strip()):
        return web.json_response({"error": "Invalid review identity"}, status=400)
    store, item = await _persisted_queue_target(data["row_id"], data)
    if not item or not await store.discard_uncertain(
        data["row_id"], thread_id=item["thread_id"], agent_id=item["agent_id"]
    ):
        return web.json_response({"error": "Uncertain item not found"}, status=404)
    payload = _serialize_followup_event(item)
    await broadcast_event("agent_followup_removed", payload)
    return web.json_response({"discarded": True, "item": payload})


async def steer_queue_item(request: web.Request) -> web.Response:
    from .. import pi_client
    try:
        data = await request.json()
    except (json.JSONDecodeError, ValueError):
        return web.json_response({'error': 'Invalid JSON'}, status=400)
    session_id = data.get('session_id') if isinstance(data, dict) else None
    if session_id is not None and (not isinstance(session_id, str) or not session_id):
        return web.json_response({'error': 'Invalid session_id'}, status=400)
    if isinstance(data, dict) and type(data.get('row_id')) is int and data['row_id'] != 0:
        _, queued = await _persisted_queue_target(data['row_id'], data)
        if queued:
            database = await get_db()
            root = await database.get_interaction(queued['thread_id'])
            if not root:
                return web.json_response({'error': 'Queue source unavailable'}, status=404)
            session_id = root['data'].get('session_id', 'default')
    session_id = session_id or 'default'
    with pi_client._runtimes.bind(session_id), acp_client._runtimes.bind(session_id):
        return await _steer_queue_item(request)


async def _steer_queue_item(request: web.Request) -> web.Response:
    """Promote a queued item into steering for the active turn."""
    try:
        data = await request.json()
    except json.JSONDecodeError:
        return web.json_response({"error": "Invalid JSON"}, status=400)

    try:
        row_id = data.get("row_id")
        if type(row_id) is not int or row_id == 0:
            raise ValueError("Invalid row_id")
    except (TypeError, ValueError, AttributeError):
        return web.json_response({"error": "Invalid row_id"}, status=400)

    store, queued = await _persisted_queue_target(row_id, data)
    if queued and (queued['state'] != 'pending' or queued['mode'] != 'queue'):
        queued = None
    if not queued:
        return web.json_response({"error": "Queue item not found"}, status=404)

    agent_mode = _resolve_agent_mode(queued["agent_id"])
    from .. import pi_client
    queued_session = pi_client._runtimes.selected_chat()
    if agent_mode == 'copilot-ffi':
        return web.json_response({'error': 'Native Copilot steering is not enabled; queued item was preserved'}, status=409)
    active_turn = await _get_active_turn_for_agent(queued["agent_id"], **({'session_id': queued_session} if queued_session else {}))
    target_turn_id = active_turn.get("turn_id") if active_turn else None
    if active_turn:
        database = await get_db()
        queued_root = await database.get_interaction(queued['thread_id'])
        active_root = await database.get_interaction(active_turn['thread_id'])
        if not queued_root or not active_root or queued_root['data'].get('session_id', 'default') != active_root['data'].get('session_id', 'default'):
            return web.json_response({'error': 'Cannot steer a different active session'}, status=409)
    actual_steer = False
    emulated = agent_mode != "pi"

    removed = await store.claim_for_steer(row_id, thread_id=queued['thread_id'], agent_id=queued['agent_id'])
    if not removed:
        return web.json_response({"error": "Queue item not found"}, status=404)

    if agent_mode == "pi" and _is_agent_busy(agent_mode):
        try:
            actual_steer = bool(await send_pi_rpc_fire_and_forget({"type": "steer", "message": removed["content"]}, raise_on_send_error=True))
        except asyncio.CancelledError:
            await store.transition_claim(removed, admitted=True)
            await store.mark_uncertain(removed)
            raise
        except Exception:
            await store.transition_claim(removed, admitted=True)
            await store.mark_uncertain(removed)
            raise
        emulated = not actual_steer

    if not actual_steer:
        emulated = True
        await store.transition_claim(removed, defer_steer=True)
        steered = {**removed, 'mode': 'steer', 'emulated': True}
    else:
        await store.transition_claim(removed, admitted=True)
        # Fire-and-forget RPC has no per-item completion receipt. Do not infer
        # delivery from the enclosing turn or hide this item until restart.
        await store.mark_uncertain(removed)
        steered = {
            **removed,
            "mode": "steer",
            "emulated": False,
        }

    removed_payload = _serialize_followup_event(removed)
    steer_payload = {
        **_serialize_followup_event(steered),
        "turn_id": target_turn_id,
        "actual": actual_steer,
        "emulated": emulated,
    }
    await broadcast_event("agent_followup_removed", removed_payload)
    await broadcast_event("agent_steer_queued", steer_payload)
    return web.json_response({"queued": "steer", "item": steer_payload})


async def set_turn_panel_state(request: web.Request) -> web.Response:
    """Set expanded/collapsed state for draft/thought panel of a turn."""
    turn_id = request.match_info.get("turn_id", "")
    if turn_id not in _turn_previews:
        return web.json_response({"error": "Turn not found"}, status=404)
    try:
        data = await request.json()
    except json.JSONDecodeError:
        return web.json_response({"error": "Invalid JSON"}, status=400)

    panel = str(data.get("panel", "")).strip().lower()
    if panel not in {"draft", "thought"}:
        return web.json_response({"error": "Invalid panel"}, status=400)
    expanded = bool(data.get("expanded"))
    _set_panel_expanded(turn_id, panel, expanded)
    return web.json_response({"turn_id": turn_id, "panel": panel, "expanded": expanded})


def _format_model_identifier(model: dict) -> str:
    provider = str(model.get("provider", "") or "").strip()
    model_id = str(model.get("modelId") or model.get("id") or model.get("name") or "").strip()
    if provider and model_id:
        return f"{provider}/{model_id}"
    return model_id


def _get_configured_pi_model(config) -> str | None:
    model = getattr(config, "pi_model", None)
    if isinstance(model, str):
        model = model.strip()
        return model or None
    return None


async def _resolve_pi_model(config) -> str | None:
    configured = _get_configured_pi_model(config)
    if not is_pi_running():
        return configured
    try:
        from ..pi_client import inspect_model_state
        resp = await inspect_model_state('default')
        if resp and resp.get("success"):
            data = resp.get("data", {})
            model = data.get("model")
            if isinstance(model, dict):
                resolved = _format_model_identifier(model)
                if resolved:
                    return resolved
            elif isinstance(model, str):
                model = model.strip()
                if model:
                    return model
    except Exception:
        logger.debug("Failed to query Pi model state for /agents", exc_info=True)
    return configured


def _resolve_agent_mode(agent_id: str) -> str:
    config = get_config()
    default_mode = config.default_agent.lower()
    if default_mode == 'copilot-ffi':
        return default_mode  # Do not let explicit legacy IDs launch a fallback.
    if agent_id == "default":
        return default_mode
    if agent_id in ("pi", "acp"):
        return agent_id
    return default_mode


async def _get_active_turn_for_agent(agent_id: str, session_id=None) -> dict | None:
    """Return the most recently started active turn for an agent."""
    try:
        db = await get_db()
        turns = await db.get_active_turns()
    except Exception:
        return None

    matching = [turn for turn in turns if turn.get("agent_id") == agent_id]
    if session_id is not None:
        scoped = []
        for turn in matching:
            root = await db.get_interaction(turn['thread_id'])
            if root and root['data'].get('session_id', 'default') == session_id:
                scoped.append(turn)
        matching = scoped
    if not matching:
        return None
    matching.sort(key=lambda turn: str(turn.get("started_at") or ""), reverse=True)
    return matching[0]


def _is_agent_busy(agent_mode: str) -> bool:
    if agent_mode == 'copilot-ffi':
        return copilot_backend.busy()
    if agent_mode == "pi":
        return is_pi_busy()
    try:
        from ..acp_client import _state as acp_state
        return acp_state.request_lock.locked()
    except Exception:
        return False


async def _dispatch_acp_thread(content, thread_id, status_callback):
    """Resolve chat identity from persisted history, not global UI selection."""
    database = await get_db()
    root = await database.get_interaction(thread_id)
    chat_id = root['data'].get('session_id', 'default') if root else 'default'
    if chat_id == 'default':
        return await send_acp_message_multimodal(content, thread_id, status_callback)
    from ..sessions import SessionStore
    store = SessionStore(database)
    session = await store.get(chat_id)
    if not session or session['archived']:
        raise ValueError('Chat session unavailable')
    return await send_acp_message_multimodal(content, thread_id, status_callback, chat_id=chat_id, session_store=store)


async def _dispatch_pi_thread(content, thread_id, status_callback):
    """Resolve Pi chat identity from stored history before lock-held selection."""
    database = await get_db()
    root = await database.get_interaction(thread_id)
    chat_id = root['data'].get('session_id', 'default') if root else 'default'
    if chat_id == 'default':
        return await send_pi_message_multimodal(content, thread_id, status_callback)
    from ..sessions import SessionStore
    session = await SessionStore(database).get(chat_id)
    if not session or session['archived']:
        raise ValueError('Chat session unavailable')
    return await send_pi_message_multimodal(content, thread_id, status_callback, chat_id=chat_id,
        session_store=SessionStore(database))


_agent_dispatch_lock = asyncio.Lock()  # Legacy test compatibility; not dispatch ownership
_chat_dispatch_locks = {}
_ffi_admission_locks = {}
_ffi_dispatch_locks = {}
_ffi_tasks = {}
_ffi_threads = {}
_ffi_closing = False


def _ffi_lock(registry, chat_id):
    return registry.setdefault(chat_id, asyncio.Lock())


def _ffi_busy(chat_id=None):
    if chat_id is None:
        return bool(_ffi_tasks) or copilot_backend.busy()
    return chat_id in _ffi_tasks or copilot_backend.busy(chat_id)


def start_ffi_dispatch():
    global _ffi_closing
    _ffi_closing = False


def close_ffi_admission():
    global _ffi_closing
    _ffi_closing = True


async def stop_ffi_dispatch():
    close_ffi_admission()
    tasks = list(_ffi_tasks.values())
    for task in tasks:
        task.cancel()
    await asyncio.gather(*tasks, return_exceptions=True)


async def _run_claimed_followup(item, *, media_ids=None):
    """Persist ownership before worker execution; ambiguous outcomes never release."""
    from ..followup_store import FollowupStore
    store = FollowupStore(await get_db())
    await store.transition_claim(item, admitted=True)
    try:
        confirmed = await process_agent_response(item['thread_id'], item['content'], item['agent_id'], media_ids=media_ids)
    except BaseException:
        await store.mark_uncertain(item)
        raise
    if confirmed:
        await store.complete(item)
    else:
        await store.mark_uncertain(item)
    return confirmed


async def _queued_source_data(db, item: dict, chat_id: str, thread_id: int) -> dict:
    """Resolve attachments only from the queued item's owning conversation."""
    row = await db.get_interaction(item['message_id'])
    if row is None:
        raise RuntimeError('Queued follow-up source message unavailable')
    data = row.get('data', {})
    if data.get('session_id', 'default') != chat_id:
        raise RuntimeError('Queued follow-up source chat mismatch')
    if (data.get('thread_id') or row.get('id')) != thread_id:
        raise RuntimeError('Queued follow-up source thread mismatch')
    return data


def _enqueue_ffi(chat_id, thread_id, content, agent_id, media_ids, *, admitted_turn_id=None):
    if _ffi_closing or chat_id in _ffi_tasks:
        raise RuntimeError('Conversation dispatch unavailable')

    async def run():
        owner = None
        store = None
        try:
            from ..followup_store import FollowupStore
            store = FollowupStore(await get_db())
            prompt, inputs = content, media_ids
            owner = None
            while not _ffi_closing:
                if owner is None:
                    turn_options = {'admitted_turn_id': admitted_turn_id} if admitted_turn_id else {}
                    advance = await process_agent_response(thread_id, prompt, agent_id, media_ids=inputs, **turn_options)
                else:
                    executing, owner = owner, None
                    advance = await _run_claimed_followup(executing, media_ids=inputs)
                # Serialize queue admission against completion/promotion for this chat.
                async with _ffi_lock(_ffi_admission_locks, chat_id):
                    if not advance or _ffi_closing:
                        break
                    item = await store.claim(thread_id, agent_id)
                    if not item:
                        break
                    try:
                        source_data = await _queued_source_data(await get_db(), item, chat_id, thread_id)
                        prompt, inputs = item['content'], source_data.get('media_ids', [])
                        await broadcast_event('agent_followup_consumed', _serialize_followup_event(item))
                        owner = item
                    except BaseException:
                        await store.transition_claim(item)
                        raise
        except asyncio.CancelledError:
            raise
        except Exception as exc:
            logger.error('Conversation dispatch failed (%s)', type(exc).__name__)
        finally:
            try:
                if owner is not None:
                    await store.transition_claim(owner)
            finally:
                if _ffi_tasks.get(chat_id) is asyncio.current_task():
                    _ffi_tasks.pop(chat_id, None)
                    _ffi_threads.pop(chat_id, None)

    task = asyncio.create_task(run(), name='vibes-ffi-' + chat_id)
    _ffi_tasks[chat_id], _ffi_threads[chat_id] = task, thread_id


async def process_agent_response(thread_id: int, content: str, agent_id: str, *, media_ids=None, admitted_turn_id=None):
    """ACP/Pi share a lock; FFI turns serialize only within their own chat."""
    mode = _resolve_agent_mode(agent_id)
    database = await get_db()
    root = await database.get_interaction(thread_id)
    chat_id = root['data'].get('session_id', 'default') if root else 'default'
    from .. import pi_client
    from contextlib import nullcontext
    runtimes = pi_client._runtimes if mode == 'pi' else acp_client._runtimes
    binding = runtimes.bind(chat_id) if mode != 'copilot-ffi' else nullcontext()
    lock = _ffi_lock(_ffi_dispatch_locks if mode == 'copilot-ffi' else _chat_dispatch_locks, chat_id)
    with binding:
        async with lock:
            options = {}
            if media_ids is not None:
                options['media_ids'] = media_ids
            # Bind a worker identity independently of SQLite registration. A
            # stale persisted row cannot authorise cancellation of this turn.
            turn_id = admitted_turn_id or f'turn-{uuid.uuid4().hex}'
            options['admitted_turn_id'] = turn_id
            runtime = runtimes.existing(chat_id) if mode != 'copilot-ffi' else None
            if runtime is not None:
                runtime.active_turn_id = turn_id
            try:
                return await _process_agent_response_locked(thread_id, content, agent_id, **options)
            finally:
                if runtime is not None and runtime.active_turn_id == turn_id:
                    runtime.active_turn_id = None


async def _process_agent_response_locked(thread_id: int, content: str, agent_id: str, *, media_ids=None, admitted_turn_id=None):
    """Background task to get agent response and broadcast it."""
    import random
    import string
    import time

    from ..avatar import resolve_avatar_url

    turn_id = admitted_turn_id or f"turn-{int(time.time() * 1000)}-{''.join(random.choices(string.ascii_lowercase + string.digits, k=6))}"
    database = await get_db()
    root = await database.get_interaction(thread_id)
    chat_session_id = root["data"].get("session_id", "default") if root else "default"
    config = get_config()
    agent_profile = {"agent_name": config.agent_name, "agent_avatar": resolve_avatar_url("agent", config.agent_avatar)}
    latest_draft_text = ""
    latest_thought_text = ""
    turn_completed = False
    dispatch_next = False
    _register_turn_preview(turn_id, thread_id, agent_id)

    # Persist turn start in DB for crash recovery
    try:
        db = await get_db()
        await db.begin_turn(turn_id, thread_id, agent_id)
    except Exception:
        logger.warning("Failed to persist turn start for %s", turn_id, exc_info=True)

    from ..tool_output import ToolOutputState
    tool_output_state = ToolOutputState()

    async def _persist_and_broadcast_status(status_data: dict) -> None:
        """Broadcast an agent_status event and persist it for polling."""
        status_data = tool_output_state.update(status_data)
        try:
            db = await get_db()
            await db.update_turn_status(turn_id, status_data)
        except Exception:
            pass
        await broadcast_event("agent_status", {
            "thread_id": thread_id,
            "session_id": chat_session_id,
            "agent_id": agent_id,
            "turn_id": turn_id,
            **status_data,
            **agent_profile,
        })

    attachment_context = {'mode': _resolve_agent_mode(agent_id), 'agent_id': agent_id,
                          'session_id': chat_session_id, 'thread_id': thread_id, 'turn_id': turn_id, 'receipts': {}}
    if attachment_context['mode'] != 'copilot-ffi':
        agent_attachments.active = attachment_context
        agent_attachments.set_active(attachment_context)
    try:
        # Status callback to broadcast agent activity
        async def status_callback(status):
            nonlocal latest_draft_text, latest_thought_text
            if status.get("type") == "message_chunk":
                text = status.get("text", "")
                kind = status.get("kind", "draft")
                mode = status.get("mode", "append")
                if kind == "draft":
                    delta = status.get("delta")
                    delta_reset = bool(status.get("delta_reset"))
                    if isinstance(delta, str) and delta:
                        latest_draft_text = delta if delta_reset else f"{latest_draft_text}{delta}"
                    elif text:
                        latest_draft_text = text if mode == "replace" else f"{latest_draft_text}{text}"
                    _update_turn_preview(turn_id, draft=latest_draft_text)
                await broadcast_event("agent_draft", {
                    "thread_id": thread_id,
                "session_id": chat_session_id,
                    "agent_id": agent_id,
                    "turn_id": turn_id,
                    "text": text,
                    "total_lines": status.get("total_lines"),
                    "kind": kind,
                    "mode": mode,
                    **agent_profile,
                })
                if kind != "plan":
                    delta = status.get("delta")
                    if isinstance(delta, str):
                        delta_text = delta
                        delta_reset = bool(status.get("delta_reset"))
                    else:
                        delta_text = text
                        delta_reset = mode == "replace"
                    delta_payload = {
                        "thread_id": thread_id,
                "session_id": chat_session_id,
                        "agent_id": agent_id,
                        "turn_id": turn_id,
                        "delta": delta_text,
                        "reset": delta_reset,
                        **agent_profile,
                    }
                    if (_is_panel_expanded(turn_id, "draft") or _classic_preview_requested(chat_session_id)) and delta_text:
                        await broadcast_event("agent_draft_delta", delta_payload)
                return
            if status.get("type") == "thought_chunk":
                text = status.get("text", "")
                mode = status.get("mode", "append")
                delta = status.get("delta")
                delta_reset = bool(status.get("delta_reset"))
                if isinstance(delta, str) and delta:
                    latest_thought_text = delta if delta_reset else f"{latest_thought_text}{delta}"
                elif text:
                    latest_thought_text = text if mode == "replace" else f"{latest_thought_text}{text}"
                _update_turn_preview(turn_id, thought=latest_thought_text)
                await broadcast_event("agent_thought", {
                    "thread_id": thread_id,
                "session_id": chat_session_id,
                    "agent_id": agent_id,
                    "turn_id": turn_id,
                    "text": text,
                    "total_lines": status.get("total_lines"),
                    **agent_profile,
                })
                if isinstance(delta, str):
                    delta_text = delta
                else:
                    delta_text = text
                    delta_reset = mode == "replace"
                if (_is_panel_expanded(turn_id, "thought") or _classic_preview_requested(chat_session_id)) and (delta_text or delta_reset):
                    await broadcast_event("agent_thought_delta", {
                        "thread_id": thread_id,
                "session_id": chat_session_id,
                        "agent_id": agent_id,
                        "turn_id": turn_id,
                        "delta": delta_text,
                        "reset": delta_reset,
                        **agent_profile,
                    })
                return
            await _persist_and_broadcast_status(status)
        
        # Broadcast that agent is thinking
        await _persist_and_broadcast_status({
            "type": "thinking",
            "title": "Thinking...",
        })
        
        agent_mode = _resolve_agent_mode(agent_id)
        if agent_mode == 'copilot-ffi':
            from ..sessions import SessionStore
            response = await copilot_backend.send(content, thread_id, status_callback,
                chat_id=chat_session_id, store=SessionStore(database), media_ids=media_ids, attachment_context=attachment_context)
        elif agent_mode == "pi":
            response = await _dispatch_pi_thread(content, thread_id, status_callback)
        else:
            response = await _dispatch_acp_thread(content, thread_id, status_callback)

        if agent_mode == 'pi' and response.get('error'):
            raise RuntimeError(response['error'])

        # If a permission request timed out, stop and explain what happened.
        if response.get("cancelled") and response.get("cancel_reason") != "abort":
            await broadcast_event("agent_request_timeout", {
                "thread_id": thread_id,
                "session_id": chat_session_id,
                "agent_id": agent_id,
                "turn_id": turn_id,
                **agent_profile,
            })
            response = {
                "text": "[Cancelled: permission request timed out]",
                "content": [{"type": "text", "text": "[Cancelled: permission request timed out]"}],
                "cancelled": True,
            }
        
        if response.get("cancelled"):
            await _persist_and_broadcast_status({
                "type": "cancelled",
                "title": "Cancelled",
            })
            # Don't overwrite with generic message — keep the specific one from the client.

        # Process content blocks - store images/files in media table
        db = await get_db()
        # Steering can settle multiple assistant turns before native agent_end.
        for prior in response.get('prior_responses', []):
            if not isinstance(prior, dict) or not _has_meaningful_response(prior.get('text', ''), prior.get('content', []), []):
                continue
            prior_id = await db.create_interaction({'type': 'agent_response', 'content': prior.get('text', ''),
                'content_blocks': prior.get('content', []), 'agent_id': agent_id, 'thread_id': thread_id,
                'session_id': chat_session_id, 'turn_id': turn_id, 'media_ids': []})
            await broadcast_event('agent_response', {**await db.get_interaction(prior_id), **agent_profile})
        media_ids = []
        content_blocks = response.get("content", [])
        text_content = response.get("text", "") or _extract_text_from_blocks(content_blocks)

        # If the agent injected data-uri base64 images into markdown, convert them
        # to stored media and rewrite the markdown to /media/<id>.
        text_content = await _extract_and_store_data_uri_images(db, text_content)
        if not str(text_content or "").strip() and latest_draft_text.strip():
            text_content = latest_draft_text
        
        for block in content_blocks:
            block_type = block.get("type")
            
            if block_type == "image":
                # Store image in media table
                media_id = await _store_media_block(db, block)
                if media_id:
                    media_ids.append(media_id)
            elif block_type == "file":
                # Store file in media table
                media_id = await _store_media_block(db, block)
                if media_id:
                    media_ids.append(media_id)

        # Explicit numeric references can embed files previously attached in this
        # conversation, but never resolve media belonging only to another chat.
        for block in await agent_attachments.referenced_media(text_content, chat_session_id):
            if block['media_id'] not in media_ids:
                media_ids.append(block['media_id'])
                content_blocks.append(block)

        if _has_meaningful_response(text_content, content_blocks, media_ids):
            # Store agent response
            agent_response = {
                "type": "agent_response",
                "content": text_content,
                "content_blocks": content_blocks,
                "agent_id": agent_id,
                "thread_id": thread_id,
                "session_id": chat_session_id,
                "turn_id": turn_id,
                "media_ids": media_ids,
            }

            response_id = await db.create_interaction(agent_response)
            response_interaction = await db.get_interaction(response_id)

            # Don't fetch link previews for agent responses - they often contain
            # code snippets, documentation URLs, etc. that don't need previews

            # Broadcast agent response
            await broadcast_event("agent_response", {
                **response_interaction,
                **agent_profile,
            })
            logger.info(
                "Agent response posted for thread %s with %d media items",
                thread_id,
                len(media_ids),
            )
        else:
            logger.info("Skipping empty agent response for thread %s", thread_id)

        # Broadcast that agent is done (after response is available)
        await _persist_and_broadcast_status({"type": "done"})
        turn_completed = True
        
        dispatch_next = not response.get('cancelled') or response.get('cancel_reason') == 'abort'
        from ..followup_store import FollowupStore
        followup_store = FollowupStore(db)
        next_followup = None if not dispatch_next or agent_mode == 'copilot-ffi' else await followup_store.claim(thread_id, agent_id)
        if next_followup:
            logger.info(
                "Dispatching queued follow-up %s for thread %s (%s)",
                next_followup["row_id"],
                thread_id,
                next_followup.get("mode", "queue"),
            )
            try:
                source_data = await _queued_source_data(db, next_followup, chat_session_id, thread_id)
                if enqueue(_run_claimed_followup, next_followup,
                           media_ids=source_data.get('media_ids')) is False:
                    raise RuntimeError('Follow-up worker admission rejected')
            except BaseException:
                await followup_store.transition_claim(next_followup)
                raise
            await broadcast_event("agent_followup_consumed", _serialize_followup_event(next_followup))
        
    except Exception as e:
        if _resolve_agent_mode(agent_id) == 'copilot-ffi':
            logger.error('Copilot turn failed (%s); private runtime diagnostics may contain input data', type(e).__name__)
            e = RuntimeError('Copilot turn failed or ended without confirmed idle. Check backend readiness before retrying.')
        else:
            logger.error(f"Error processing agent response: {e}", exc_info=True)
        turn_completed = True
        
        # Broadcast error status
        await _persist_and_broadcast_status({
            "type": "error",
            "title": str(e),
        })
        
        # Post error message
        db = await get_db()
        error_response = {
            "type": "agent_response",
            "content": f"[Error: {e}]",
            "agent_id": agent_id,
            "thread_id": thread_id,
                "session_id": chat_session_id,
        }
        response_id = await db.create_interaction(error_response)
        response_interaction = await db.get_interaction(response_id)
        await broadcast_event("agent_response", response_interaction)
    finally:
        agent_attachments.clear_active(attachment_context)
        if agent_attachments.active is attachment_context:
            agent_attachments.active = None
        # Always clean up turn state
        _turn_previews.pop(turn_id, None)

        # Remove turn from DB
        try:
            db = await get_db()
            await db.end_turn(turn_id)
        except Exception:
            logger.warning("Failed to clean up turn %s from DB", turn_id, exc_info=True)

        # If neither success nor error handler ran, broadcast an error so the
        # frontend never gets stuck in a "thinking" state.
        if not turn_completed:
            try:
                await _persist_and_broadcast_status({
                    "type": "error",
                    "title": "Turn ended unexpectedly",
                })
            except Exception:
                pass
    return dispatch_next


async def _store_media_block(db, block: dict) -> int | None:
    """Store an image or file block in the media table, return media_id."""
    try:
        existing_media_id = block.get("media_id") or block.get("mediaId")
        if existing_media_id:
            return int(existing_media_id)

        block_type = block.get("type")
        mime_type = block.get("mime_type", "application/octet-stream")
        name = block.get("name", f"agent_{block_type}")
        
        # Get the data
        data = None
        if "data" in block:
            encoding = block.get("encoding", "base64")
            if encoding == "base64":
                data = base64.b64decode(block["data"])
            else:
                data = block["data"].encode() if isinstance(block["data"], str) else block["data"]
        elif "url" in block:
            from ..opengraph import download_and_cache_image
            logger.info(f"Media block has URL: {block['url']}")
            if mime_type.startswith("image/"):
                return await download_and_cache_image(block["url"])
            return None
        
        if not data:
            return None
        
        # Generate thumbnail for images
        thumbnail = None
        if mime_type.startswith("image/"):
            from .media import generate_thumbnail
            thumbnail = generate_thumbnail(data, mime_type)
        
        # Store in database
        media_id = await db.create_media(
            filename=name,
            content_type=mime_type,
            data=data,
            thumbnail=thumbnail,
            metadata={"source": "agent", "original_type": block_type}
        )
        
        logger.info(f"Stored agent media: {name} ({mime_type}) as media_id={media_id}")
        return media_id
        
    except Exception as e:
        logger.error(f"Failed to store media block: {e}", exc_info=True)
        return None


async def get_agent_context(request: web.Request) -> web.Response:
    from .. import pi_client
    session_id = request.query.get('session_id', 'default')
    with pi_client._runtimes.bind(session_id), acp_client._runtimes.bind(session_id):
        return await _get_agent_context(request)


async def _get_agent_context(request: web.Request) -> web.Response:
    """GET /agent/context — return only usage reported for the selected agent chat."""
    if _resolve_agent_mode('default') == 'copilot-ffi':
        return web.json_response({'tokens': None, 'contextWindow': None, 'percent': None,
                                  'source': 'copilot-ffi', 'available': False})
    if _resolve_agent_mode('default') == 'acp':
        return web.json_response(acp_client.get_session_usage(request.query.get('session_id', 'default')))
    null_resp = {"tokens": None, "contextWindow": None, "percent": None}
    if not is_pi_running():
        return web.json_response(null_resp)
    if is_pi_busy():
        return web.json_response({**null_resp, "busy": True})
    try:
        resp = await inspect_session_stats(request.query.get('session_id', 'default'))
        if not resp or not resp.get("success"):
            return web.json_response({**null_resp, "busy": is_pi_busy()})
        data = resp.get("data", {})
        # Try extracting context usage from state — Pi may include it.
        context = data.get("contextUsage") or {}
        tokens = context.get("tokens")
        context_window = context.get("contextWindow") or context.get("context_window")
        # Also try model-level contextWindow
        if not context_window:
            model = data.get("model")
            if isinstance(model, dict):
                context_window = model.get("contextWindow") or model.get("context_window")
        percent = None
        if tokens is not None and context_window:
            try:
                percent = round(100.0 * tokens / context_window, 1)
            except (TypeError, ZeroDivisionError):
                pass
        return web.json_response({
            "tokens": tokens,
            "contextWindow": context_window,
            "percent": percent,
        })
    except Exception:
        logger.debug("Failed to get agent context usage", exc_info=True)
        return web.json_response(null_resp)


def _format_model_label(model) -> str | None:
    """Format a model dict or string into a 'provider/id' label."""
    if isinstance(model, str):
        return model if model.strip() else None
    if isinstance(model, dict):
        provider = str(model.get("provider", "") or "").strip()
        model_id = str(model.get("modelId") or model.get("id") or model.get("name") or "").strip()
        if provider and model_id:
            return f"{provider}/{model_id}"
        return model_id or None
    return None


async def get_agent_models(request: web.Request) -> web.Response:
    from .. import pi_client
    session_id = request.query.get('session_id', 'default')
    with pi_client._runtimes.bind(session_id):
        return await _get_agent_models(request)


async def _get_agent_models(request: web.Request) -> web.Response:
    """GET /agent/models — return available models and current selection."""
    empty = {"current": None, "models": []}
    if _resolve_agent_mode('default') == 'copilot-ffi':
        return web.json_response({**empty, 'current': get_config().copilot_model, 'available': False})
    if not is_pi_running():
        return web.json_response(empty)
    try:
        from ..pi_client import inspect_model_state, inspect_model_catalog
        current = None
        state_resp = await inspect_model_state(request.query.get('session_id', 'default'))
        if state_resp is None:
            return web.json_response(empty)
        if state_resp and state_resp.get("success"):
            current = _format_model_label(state_resp.get("data", {}).get("model"))

        # Get available models via dedicated RPC command
        models = []
        catalog = await inspect_model_catalog(request.query.get('session_id', 'default'))
        if catalog is None:
            return web.json_response(empty)
        if catalog:
            raw_models = catalog.get("models", [])
            if isinstance(raw_models, list):
                for m in raw_models[:500]:
                    label = _format_model_label(m)
                    if label:
                        models.append(label)
                models.sort()

        return web.json_response({"current": current, "models": models})
    except Exception:
        logger.debug("Failed to get agent models", exc_info=True)
        return web.json_response(empty)


async def abort_turn(request: web.Request) -> web.Response:
    """Cancel a known turn, not a command routed to whichever session is active."""
    try:
        data = await request.json()
    except (json.JSONDecodeError, ValueError):
        return web.json_response({'error': 'Invalid JSON'}, status=400)
    return await _abort_turn(request.match_info['agent_id'], data)


async def _abort_turn(agent_id: str, data: dict) -> web.Response:
    """Shared cancellation with persisted and exact runtime ownership checks."""
    from .. import pi_client
    from ..sessions import SessionStore
    if not isinstance(data, dict) or any(not isinstance(data.get(key), str) or not data[key]
                                         for key in ('session_id', 'turn_id')):
        return web.json_response({'error': 'session_id and turn_id are required'}, status=400)
    mode = _resolve_agent_mode(agent_id)
    owner = (copilot_backend.active_for(data['session_id']) if mode == 'copilot-ffi' else
             (pi_client._runtimes.existing(data['session_id']).current_request_task
              if pi_client._runtimes.existing(data['session_id']) else None) if mode == 'pi' else
             (acp_client._runtimes.existing(data['session_id']).cancel_event
              if acp_client._runtimes.existing(data['session_id']) else None))
    database = await get_db()
    session_id = data['session_id']
    session = await SessionStore(database).get(session_id)
    if not session or session['archived']:
        return web.json_response({'error': 'Session unavailable'}, status=404)
    turn = await _get_active_turn_for_agent(agent_id, session_id=session_id)
    if not turn or turn['turn_id'] != data['turn_id']:
        return web.json_response({'error': 'Turn is no longer active'}, status=409)
    root = await database.get_interaction(turn['thread_id'])
    if not root or root['data'].get('session_id', 'default') != session_id:
        return web.json_response({'error': 'Turn belongs to another session'}, status=409)
    # Re-check after DB awaits; runtime helpers additionally validate ownership
    # and signal without yielding, so a stale click cannot abort a promoted turn.
    current = await _get_active_turn_for_agent(agent_id, session_id=session_id)
    if not current or current['turn_id'] != data['turn_id']:
        return web.json_response({'error': 'Turn is no longer active'}, status=409)
    if mode == 'copilot-ffi':
        runtime_turn = owner.get('turn_id') if isinstance(owner, dict) else None
    else:
        module = pi_client if mode == 'pi' else acp_client
        runtime = module._runtimes.existing(session_id)
        runtime_turn = runtime.active_turn_id if runtime else None
    if runtime_turn != data['turn_id']:
        return web.json_response({'error': 'Active runtime turn identity could not be confirmed'}, status=409)
    accepted = await (copilot_backend.abort(session_id, owner) if mode == 'copilot-ffi' else
                      pi_client.abort_chat_turn(session_id, owner) if mode == 'pi'
                      else acp_client.abort_chat_turn(session_id, owner))
    if not accepted:
        return web.json_response({'error': 'Active runtime ownership could not be confirmed'}, status=409)
    # Completion may already have removed this row; never recreate state or
    # mark a subsequently promoted turn as cancelling.
    await database.update_turn_status(turn['turn_id'], {'status': 'cancelling'})
    return web.json_response({'status': 'cancelling', 'session_id': session_id, 'turn_id': turn['turn_id']}, status=202)


async def send_message(request: web.Request) -> web.Response:
    """Send a message to an agent."""
    agent_id = request.match_info["agent_id"]
    
    try:
        data = await request.json()
    except json.JSONDecodeError:
        return web.json_response({"error": "Invalid JSON"}, status=400)

    if not isinstance(data, dict) or "content" not in data:
        return web.json_response({"error": "Missing 'content' field"}, status=400)
    if _resolve_agent_mode(agent_id) == 'copilot-ffi':
        session_id = data.get('session_id', 'default')
        if not isinstance(session_id, str) or not session_id:
            return web.json_response({'error': 'Invalid session_id'}, status=400)
        async with _ffi_lock(_ffi_admission_locks, session_id):
            if _ffi_closing:
                return web.json_response({'error': 'Server shutting down'}, status=503)
            return await _send_message(request, data)
    session_id = data.get('session_id', 'default')
    if not isinstance(session_id, str) or not session_id:
        return web.json_response({'error': 'Invalid session_id'}, status=400)
    from .. import pi_client
    runtimes = pi_client._runtimes if _resolve_agent_mode(agent_id) == 'pi' else acp_client._runtimes
    with runtimes.bind(session_id):
        return await _send_message(request, data)


async def _send_message(request, data, *, send_receipt=None):
    agent_id = request.match_info['agent_id']

    if _resolve_agent_mode(agent_id) == 'copilot-ffi':
        if not isinstance(data['content'], str) or not data['content'].strip():
            return web.json_response({'error': 'Nonempty text required'}, status=400)
        if data['content'].lstrip().startswith('/'):
            return web.json_response({'error': 'Slash commands are not implemented for Copilot FFI; use natural-language skills and the Cancel button'}, status=409)
    thread_id = data.get("thread_id")
    requested_mode = str(data.get("mode") or "").strip().lower() or None
    if requested_mode not in {None, "auto", "queue", "steer"}:
        return web.json_response({"error": "Invalid mode"}, status=400)
    if requested_mode == 'steer' and _resolve_agent_mode(agent_id) == 'copilot-ffi':
        return web.json_response({'error': 'Native Copilot steering is not enabled; queue the message instead'}, status=409)
    
    # Store user message as interaction
    db = await get_db()
    session_id = data.get('session_id', 'default')
    if not isinstance(session_id, str) or not session_id:
        return web.json_response({'error': 'Invalid session_id'}, status=400)
    blocked = getattr(db, 'compaction_blocked', None)
    if blocked is not None and await blocked(session_id):
        return web.json_response({'error': 'Compaction active or uncertain; inspect before sending', 'admitted': False}, status=409)
    if _resolve_agent_mode(agent_id) == 'copilot-ffi':
        blocked = getattr(db, 'compaction_blocked', None)
        if blocked is not None and await blocked(session_id):
            return web.json_response({'error': 'Compaction active or uncertain; inspect before sending', 'admitted': False}, status=409)
        from ..copilot_media import validate_media
        try:
            await validate_media(db, data.get('media_ids', []), session_id)
        except (ValueError, OSError):
            return web.json_response({'error': 'Attachment invalid, unsupported or outside this conversation'}, status=400)
    compact_action = data.get('intent') == 'compact'
    if compact_action:
        command = acp_client.get_session_usage(session_id).get('compactCommand')
        if _resolve_agent_mode(agent_id) != 'acp' or command != '/compact':
            return web.json_response({'error': 'Compaction is not advertised by this agent session'}, status=409)
        if _ffi_lock(_chat_dispatch_locks, session_id).locked() or _is_agent_busy('acp'):
            return web.json_response({'error': 'Wait for the active turn before compacting'}, status=409)
        data['content'] = command
    if session_id != 'default':
        from ..sessions import SessionStore
        session = await SessionStore(db).get(session_id)
        if not session or session['archived']:
            return web.json_response({'error': 'Session unavailable'}, status=404)
        parsed = parse_command(data['content'])
        if data['content'].lstrip().startswith('/') and not compact_action and (not parsed or parsed.name not in {'theme', 'tint', 'model', 'models'}):
            return web.json_response({'error': 'Session-specific commands are not enabled yet'}, status=409)
    if thread_id:
        parent = await db.get_interaction(thread_id)
        if parent and parent['data'].get('session_id', 'default') != session_id:
            return web.json_response({'error': 'Thread belongs to another session'}, status=409)
    user_msg = {
        "type": "user_message",
        "content": data["content"],
        "agent_id": agent_id,
        "media_ids": data.get("media_ids", []),
    }
    if session_id != 'default':
        user_msg['session_id'] = session_id
    if thread_id:
        user_msg["thread_id"] = thread_id
    
    if send_receipt is None:
        msg_id = await db.create_interaction(user_msg)
    else:
        msg_id = await db.create_interaction(user_msg, send_receipt=send_receipt)

    # Default new user messages to be their own thread root
    if not thread_id:
        thread_id = msg_id
        await db.set_interaction_thread_id(msg_id, msg_id)

    user_interaction = await db.get_interaction(msg_id)
    
    # Queue background task to fetch link previews
    queue_link_preview_fetch(msg_id, data["content"])
    
    # Broadcast user message
    await broadcast_event("new_post" if not data.get("thread_id") else "new_reply", user_interaction)

    # Intercept slash commands before sending to agent
    command = None if compact_action else parse_command(data["content"])
    if command:
        agent_mode = _resolve_agent_mode(agent_id)
        if command.name in {'model', 'models'} and agent_mode == 'pi':
            from .classic_model import inspect
            from .. import pi_client
            from ..slash_commands import SlashCommandResult
            observed = await inspect(session_id)
            model = command.args.strip() if command.args else ''
            if not observed['available']:
                return web.json_response({'error': 'Model controls unavailable'}, status=409)
            if model:
                if model not in {choice['id'] for choice in observed['model_options']}:
                    return web.json_response({'error': f'Unknown model: {model}'}, status=400)
                provider, model_id = model.split('/', 1)
                try:
                    state = await pi_client.change_chat_model(session_id, provider=provider, model_id=model_id)
                    readback = state['data']['model']
                    if (readback.get('provider'), readback.get('id')) != (provider, model_id):
                        raise RuntimeError('Unconfirmed model readback')
                except (ValueError, RuntimeError, asyncio.TimeoutError):
                    return web.json_response({'error': 'Model change unconfirmed; inspect before retrying'}, status=409)
            current = model or observed['current']
            result = SlashCommandResult(handled=True, status='ok', message=f'Model: {current}', model_label=current)
        else:
            result = await execute_command(command, agent_mode)
        if result.handled:
            # Built-in command — post result as agent response
            agent_response = {
                "type": "agent_response",
                "content": result.message,
                "agent_id": agent_id,
                "thread_id": thread_id,
                "session_id": session_id,
            }
            response_id = await db.create_interaction(agent_response)
            response_interaction = await db.get_interaction(response_id)
            await broadcast_event("agent_response", response_interaction)
            if result.refresh_agents:
                await broadcast_event("agents_changed", {})
            # Broadcast model state changes to all clients
            if result.model_label is not None or result.thinking_level is not None:
                model_event = {}
                if result.model_label is not None:
                    model_event["model"] = result.model_label
                if result.thinking_level is not None:
                    model_event["thinking_level"] = result.thinking_level
                if result.supports_thinking is not None:
                    model_event["supports_thinking"] = result.supports_thinking
                from .sse import broadcast_session_event
                await broadcast_session_event('model_changed', {**model_event, 'session_id': session_id}, session_id)
            cmd_response = {"status": result.status, "message": result.message}
            if result.model_label is not None:
                cmd_response["model_label"] = result.model_label
            if result.thinking_level is not None:
                cmd_response["thinking_level"] = result.thinking_level
            if result.supports_thinking is not None:
                cmd_response["supports_thinking"] = result.supports_thinking
            if result.payload is not None:
                cmd_response['payload'] = result.payload
            return web.json_response({
                "user_message": user_interaction,
                "thread_id": thread_id,
                "command": cmd_response,
                **({'ui_only': True} if result.payload is not None else {}),
            }, status=201)
        # Not a built-in command — fall through to forward to agent

    agent_mode = _resolve_agent_mode(agent_id)
    busy = _ffi_busy(session_id) if agent_mode == 'copilot-ffi' else _is_agent_busy(agent_mode)
    # Model inspection is not a turn; don't strand a message in the follow-up
    # queue merely because this chat's control API briefly owns the lane lock.
    if agent_mode == 'copilot-ffi':
        busy = session_id in _ffi_tasks
    elif agent_mode == 'pi':
        from .. import pi_client
        if pi_client._state.model_inspecting:
            busy = _ffi_lock(_chat_dispatch_locks, session_id).locked()
    submit_mode = requested_mode or "auto"
    active_turn = await _get_active_turn_for_agent(agent_id, session_id=session_id) if busy else None
    inflight_thread = active_turn.get("thread_id") if active_turn else (_ffi_threads.get(session_id) if agent_mode == 'copilot-ffi' else None)

    if busy and inflight_thread:
        await db.set_interaction_thread_id(msg_id, inflight_thread)
        updated = await db.get_interaction(msg_id)
        await broadcast_event("interaction_updated", updated)
        thread_id = inflight_thread
        user_interaction = updated

    if busy:
        effective_mode = submit_mode if submit_mode != "auto" else "queue"

        if effective_mode == "steer":
            from ..followup_store import FollowupStore
            store = FollowupStore(db)
            queued_item = await store.enqueue(
                thread_id=thread_id, agent_id=agent_id,
                message_id=msg_id, content=data["content"],
            )
            owner = await store.claim_for_steer(
                queued_item['row_id'], thread_id=thread_id, agent_id=agent_id,
            )
            if not owner:
                return web.json_response({"error": "Steering ownership unavailable"}, status=409)
            actual_steer = False
            if agent_mode == "pi":
                try:
                    actual_steer = bool(await send_pi_rpc_fire_and_forget({"type": "steer", "message": data["content"]}, raise_on_send_error=True))
                except BaseException:
                    # RPC interruption cannot prove that the steer was not sent.
                    await store.transition_claim(owner, admitted=True)
                    await store.mark_uncertain(owner)
                    raise

            if actual_steer:
                await store.transition_claim(owner, admitted=True)
                await store.mark_uncertain(owner)
                steer_payload = {
                    **_serialize_followup_event(queued_item),
                    "turn_id": active_turn.get("turn_id") if active_turn else None,
                    "actual": True,
                    "emulated": False,
                }
                await broadcast_event("agent_steer_queued", steer_payload)
                return web.json_response({
                    "user_message": user_interaction,
                    "thread_id": thread_id,
                    "queued": "steer",
                    "steered": True,
                    "emulated": False,
                    "item": steer_payload,
                    "status": "Steering sent; completion unverified",
                }, status=201)

            await store.transition_claim(owner, defer_steer=True)
            queued_item = {**queued_item, 'mode': 'steer', 'emulated': True}
            steer_payload = {
                **_serialize_followup_event(queued_item),
                "turn_id": active_turn.get("turn_id") if active_turn else None,
                "actual": False,
                "emulated": True,
            }
            await broadcast_event("agent_steer_queued", steer_payload)
            return web.json_response({
                "user_message": user_interaction,
                "thread_id": thread_id,
                "queued": "steer",
                "steered": False,
                "emulated": True,
                "item": steer_payload,
                "status": "Steering queued for the next turn",
            }, status=201)

        from ..followup_store import FollowupStore
        queued_item = await FollowupStore(db).enqueue(
            thread_id=thread_id,
            agent_id=agent_id,
            message_id=msg_id,
            content=data["content"],
        )
        queued_payload = _serialize_followup_event(queued_item)
        await broadcast_event("agent_followup_queued", queued_payload)
        return web.json_response({
            "user_message": user_interaction,
            "thread_id": thread_id,
            "queued": "followup",
            "item": queued_payload,
            "status": "Queued for after the current turn",
        }, status=201)

    # Canonical receipt recovery reserves the worker's actual turn identity.
    turn_id = ('turn-' + uuid.uuid4().hex) if send_receipt else None
    turn_options = {'admitted_turn_id': turn_id} if turn_id else {}
    if _resolve_agent_mode(agent_id) == 'copilot-ffi':
        _enqueue_ffi(session_id, thread_id, data["content"], agent_id, data.get('media_ids', []), **turn_options)
    else:
        try:
            admitted = enqueue(process_agent_response, thread_id, data["content"], agent_id, **turn_options)
        except Exception:
            logger.exception('Agent worker admission failed')
            admitted = False
        if admitted is False:
            return web.json_response({'error': 'Agent worker admission unavailable',
                                      'user_message': user_interaction, 'thread_id': thread_id,
                                      'admitted': False}, status=503)
    
    return web.json_response({
        "user_message": user_interaction,
        "thread_id": thread_id,
        **({'turn_id': turn_id, 'admitted': True} if turn_id else {}),
    }, status=201)


async def trigger_action(request: web.Request) -> web.Response:
    """Trigger a predefined agent action."""
    agent_id = request.match_info["agent_id"]
    action_id = request.match_info["action_id"]
    if _resolve_agent_mode(agent_id) == 'copilot-ffi':
        return web.json_response({'error': 'Predefined actions unsupported by native dispatch', 'admitted': False}, status=409)
    
    try:
        data = await request.json()
    except json.JSONDecodeError:
        data = {}

    if not isinstance(data, dict):
        return web.json_response({'error': 'Expected JSON object'}, status=400)
    prompt = prompt_from_action(action_id, data.get("params"))
    if not prompt:
        return web.json_response({"error": "Unknown action"}, status=404)
    thread_id = data.get("thread_id")
    if type(thread_id) is not int or thread_id < 1:
        return web.json_response({"error": "Invalid thread_id"}, status=400)
    root = await (await get_db()).get_interaction(thread_id)
    if root is None:
        return web.json_response({'error': 'Thread not found'}, status=404)
    if root.get('thread_id') not in (None, thread_id) or root.get('data', {}).get('thread_id') not in (None, thread_id):
        return web.json_response({'error': 'Expected root thread_id'}, status=400)
    try:
        admitted = enqueue(process_agent_response, thread_id, prompt, agent_id)
    except Exception:
        logger.exception('Action worker admission failed')
        admitted = False
    if admitted is False:
        return web.json_response({'error': 'Agent worker admission unavailable', 'admitted': False}, status=503)
    return web.json_response({
        "status": "queued",
        "agent_id": agent_id,
        "action_id": action_id
    })


async def respond_to_agent_request(request: web.Request) -> web.Response:
    """Respond to a pending agent request (permission, choice, etc.)."""
    try:
        data = await request.json()
    except json.JSONDecodeError:
        return web.json_response({"error": "Invalid JSON"}, status=400)
    
    if not isinstance(data, dict):
        return web.json_response({'error': 'Expected an object'}, status=400)
    from .workspace import acknowledge_classic_file_view
    file_response = await acknowledge_classic_file_view(data)
    if file_response is not None:
        return file_response
    request_id = data.get("request_id")
    outcome = data.get("outcome", "denied")
    
    if request_id is None:
        return web.json_response({"error": "Missing request_id"}, status=400)
    
    if _resolve_agent_mode('default') == 'copilot-ffi':
        success = copilot_backend.respond(request_id, outcome, data.get('answer'))
        return web.json_response({'status': 'ok'} if success else {'error': 'Request expired or invalid'}, status=200 if success else 409)
    success = respond_to_acp_request(request_id, outcome)
    if not success:
        success = respond_to_pi_request(request_id, outcome)
    
    if success:
        logger.info(f"Responded to agent request {request_id}: {outcome}")
        return web.json_response({"status": "ok", "request_id": request_id, "outcome": outcome})
    else:
        return web.json_response({"error": "Request not found or already responded"}, status=404)


async def get_whitelist(request: web.Request) -> web.Response:
    """Get the permission whitelist."""
    db = await get_db()
    whitelist = await db.get_whitelist()
    return web.json_response({"whitelist": whitelist})


async def add_to_whitelist(request: web.Request) -> web.Response:
    """Add a pattern to the permission whitelist."""
    try:
        data = await request.json()
    except json.JSONDecodeError:
        return web.json_response({"error": "Invalid JSON"}, status=400)
    
    pattern = data.get("pattern")
    description = data.get("description")
    
    if not pattern:
        return web.json_response({"error": "Missing pattern"}, status=400)
    
    db = await get_db()
    entry_id = await db.add_to_whitelist(pattern, description)
    logger.info(f"Added to whitelist: {pattern}")
    
    return web.json_response({
        "status": "ok",
        "id": entry_id,
        "pattern": pattern,
        "description": description
    }, status=201)


async def remove_from_whitelist(request: web.Request) -> web.Response:
    """Remove a pattern from the permission whitelist."""
    try:
        data = await request.json()
    except json.JSONDecodeError:
        return web.json_response({"error": "Invalid JSON"}, status=400)
    
    pattern = data.get("pattern")
    
    if not pattern:
        return web.json_response({"error": "Missing pattern"}, status=400)
    
    db = await get_db()
    success = await db.remove_from_whitelist(pattern)
    
    if success:
        logger.info(f"Removed from whitelist: {pattern}")
        return web.json_response({"status": "ok", "pattern": pattern})
    else:
        return web.json_response({"error": "Pattern not found"}, status=404)


async def get_agent_commands(request: web.Request) -> web.Response:
    """GET /agent/commands — return slash commands for the selected session."""
    from ..slash_commands import AVAILABLE_THEMES
    from ..sessions import SessionStore
    from .. import pi_client

    session_id = request.query.get('session_id', 'default')
    if not await SessionStore(await get_db()).get(session_id):
        return web.json_response({'error': 'Session not found'}, status=404)

    if _resolve_agent_mode('default') == 'copilot-ffi':
        catalogue = await copilot_backend.command_catalogue(session_id, SessionStore(await get_db()))
        return web.json_response({'commands': [], 'authoritative': True,
                                  'native_catalogue': catalogue, 'native_execution_supported': False})

    # Non-default chats currently reject generic slash commands. Do not offer
    # actions that the send route cannot execute (turn abort has its own route).
    if session_id != 'default':
        commands = [] if _resolve_agent_mode('default') == 'copilot-ffi' else [
            {'name': '/theme', 'description': 'Show or set the global appearance theme'},
            {'name': '/tint', 'description': 'Show or set the global appearance tint'},
        ]
        return web.json_response({'commands': commands, 'authoritative': True})

    # Base commands that are always available
    commands = [
        {"name": "/model", "description": "Show or set the model"},
        {"name": "/models", "description": "Alias for /model"},
        {"name": "/cycle-model", "description": "Cycle to the next available model"},
        {"name": "/thinking", "description": "Show or set thinking level"},
        {"name": "/cycle-thinking", "description": "Cycle to the next thinking level"},
        {"name": "/context", "description": "Show context window usage"},
        {"name": "/ctx", "description": "Alias for /context"},
        {"name": "/state", "description": "Show current agent/session state"},
        {"name": "/prompt", "description": "Show or set the user system prompt"},
        {"name": "/theme", "description": "Show or set the UI theme", "options": AVAILABLE_THEMES},
        {"name": "/tint", "description": "Set or clear a UI colour tint"},
        {"name": "/name", "description": "Show or set the agent display name"},
        {"name": "/agent-name", "description": "Show or set the agent display name"},
        {"name": "/agent-avatar", "description": "Set or show the agent avatar URL"},
        {"name": "/user-name", "description": "Set or show your display name"},
        {"name": "/user-avatar", "description": "Set or show your avatar URL"},
        {"name": "/user-github", "description": "Set name/avatar from GitHub profile"},
        {"name": "/queue", "description": "Queue a message for after the current turn"},
        {"name": "/abort", "description": "Cancel the current agent operation"},
        {"name": "/restart", "description": "Restart the active agent"},
        {"name": "/shell", "description": "Run a shell command"},
        {"name": "/bash", "description": "Run a shell command and return output inline"},
        {"name": "/commands", "description": "List available commands"},
    ]

    # Try to query agent-specific commands from the running agent
    config = get_config()
    if config.pi_enabled and config.default_agent.lower() == 'pi':
        try:
            # Do not read another session or steal events from an active turn.
            resp = await pi_client.inspect_model_state(session_id)
            if resp and resp.get("success"):
                data = resp.get("data", {})
                agent_cmds = data.get("commands") or data.get("available_commands") or []
                existing = {c["name"] for c in commands}
                for cmd in agent_cmds:
                    if isinstance(cmd, dict):
                        name = cmd.get("name", "")
                        if name and name not in existing:
                            commands.append({"name": name, "description": cmd.get("description", "")})
                    elif isinstance(cmd, str) and cmd not in existing:
                        commands.append({"name": cmd, "description": ""})
        except Exception:
            logger.debug("Failed to query agent commands", exc_info=True)

    return web.json_response({"commands": commands})


def setup_routes(app: web.Application) -> None:
    """Set up agent routes."""
    app.router.add_get("/agents", list_agents)
    app.router.add_get("/agents/status", get_agent_status)
    app.router.add_get("/agent/context", get_agent_context)
    app.router.add_get("/agent/models", get_agent_models)
    app.router.add_get("/agent/commands", get_agent_commands)
    app.router.add_get("/agent/queue", get_agent_queue)
    app.router.add_get("/agent/turn/{turn_id}", get_turn_preview)
    app.router.add_post("/agent/turn/{turn_id}/panel", set_turn_panel_state)
    app.router.add_post("/agent/{agent_id}/message", send_message)
    app.router.add_post("/agent/{agent_id}/abort", abort_turn)
    app.router.add_post("/agent/{agent_id}/action/{action_id}", trigger_action)
    app.router.add_post("/agent/queue-remove", remove_queue_item)
    app.router.add_post("/agent/queue-discard-uncertain", discard_uncertain_followup)
    app.router.add_post("/agent/queue-reorder", reorder_queue_item)
    app.router.add_post("/agent/queue-steer", steer_queue_item)
    app.router.add_post("/agent/respond", respond_to_agent_request)
    app.router.add_get("/agent/whitelist", get_whitelist)
    app.router.add_post("/agent/whitelist", add_to_whitelist)
    app.router.add_delete("/agent/whitelist", remove_from_whitelist)
