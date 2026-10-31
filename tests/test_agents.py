"""Tests for agent route handlers — steering, queue, resolve mode."""

import importlib
import json
from types import SimpleNamespace
from unittest.mock import AsyncMock, MagicMock, patch

import pytest
from aiohttp.test_utils import make_mocked_request

from vibes.routes import agents as agents_mod
from vibes import followups as followups_mod


# ── _resolve_agent_mode ──────────────────────────────────


def test_resolve_default_returns_config_default():
    with patch.object(agents_mod, "get_config") as mock:
        mock.return_value.default_agent = "pi"
        assert agents_mod._resolve_agent_mode("default") == "pi"


def test_resolve_explicit_pi():
    with patch.object(agents_mod, "get_config") as mock:
        mock.return_value.default_agent = "acp"
        assert agents_mod._resolve_agent_mode("pi") == "pi"


def test_resolve_explicit_acp():
    with patch.object(agents_mod, "get_config") as mock:
        mock.return_value.default_agent = "pi"
        assert agents_mod._resolve_agent_mode("acp") == "acp"


def test_resolve_unknown_falls_back():
    with patch.object(agents_mod, "get_config") as mock:
        mock.return_value.default_agent = "acp"
        assert agents_mod._resolve_agent_mode("unknown-agent") == "acp"


@pytest.mark.asyncio
async def test_list_agents_includes_default_model_for_acp():
    req = make_mocked_request("GET", "/agents")
    cfg = SimpleNamespace(
        default_agent="acp",
        pi_enabled=False,
        acp_agent="claude-sonnet",
        pi_agent="pi-rpc",
        agent_name="Agent",
        agent_avatar="",
        user_name="",
        user_avatar="",
        user_avatar_background="",
    )
    with patch.object(agents_mod, "get_config", return_value=cfg), \
         patch.object(agents_mod, "is_acp_running", return_value=True):
        resp = await agents_mod.list_agents(req)
    body = json.loads(resp.body)
    default_agent = body["agents"][0]
    assert default_agent["id"] == "default"
    assert default_agent["model"] == "claude-sonnet"


@pytest.mark.asyncio
async def test_list_agents_includes_default_model_for_pi():
    req = make_mocked_request("GET", "/agents")
    cfg = SimpleNamespace(
        default_agent="pi",
        pi_enabled=False,
        acp_agent="claude-sonnet",
        pi_agent="pi-rpc",
        pi_model="anthropic/claude-sonnet",
        agent_name="Agent",
        agent_avatar="",
        user_name="",
        user_avatar="",
        user_avatar_background="",
    )
    with patch.object(agents_mod, "get_config", return_value=cfg), \
         patch.object(agents_mod, "is_pi_running", return_value=True), \
         patch("vibes.pi_client.send_rpc_command", new_callable=AsyncMock, return_value=None):
        resp = await agents_mod.list_agents(req)
    body = json.loads(resp.body)
    default_agent = body["agents"][0]
    assert default_agent["id"] == "default"
    assert default_agent["model"] == "anthropic/claude-sonnet"


@pytest.mark.asyncio
async def test_list_agents_prefers_runtime_pi_model():
    req = make_mocked_request("GET", "/agents")
    cfg = SimpleNamespace(
        default_agent="pi",
        pi_enabled=False,
        acp_agent="claude-sonnet",
        pi_agent="pi-rpc",
        pi_model="anthropic/claude-sonnet",
        agent_name="Agent",
        agent_avatar="",
        user_name="",
        user_avatar="",
        user_avatar_background="",
    )
    with patch.object(agents_mod, "get_config", return_value=cfg), \
         patch.object(agents_mod, "is_pi_running", return_value=True), \
         patch("vibes.pi_client.inspect_model_state", new_callable=AsyncMock, return_value={
             "success": True,
             "data": {"model": {"provider": "openai", "modelId": "gpt-5.2"}},
         }):
        resp = await agents_mod.list_agents(req)
    body = json.loads(resp.body)
    default_agent = body["agents"][0]
    assert default_agent["model"] == "openai/gpt-5.2"


@pytest.mark.asyncio
async def test_get_turn_preview_returns_full_draft_and_thought():
    turn_id = "turn-test"
    agents_mod._turn_previews[turn_id] = {
        "thread_id": 1,
        "agent_id": "default",
        "draft": "line1\nline2",
        "thought": "thinking line",
    }
    req = make_mocked_request("GET", f"/agent/turn/{turn_id}", match_info={"turn_id": turn_id})
    resp = await agents_mod.get_turn_preview(req)
    body = json.loads(resp.body)
    assert resp.status == 200
    assert body["turn_id"] == turn_id
    assert body["draft"] == "line1\nline2"
    assert body["thought"] == "thinking line"
    assert body["draft_total_lines"] == agents_mod._estimate_total_lines("line1\nline2")
    assert body["thought_total_lines"] == agents_mod._estimate_total_lines("thinking line")
    agents_mod._turn_previews.pop(turn_id, None)


@pytest.mark.asyncio
async def test_get_turn_preview_not_found():
    req = make_mocked_request("GET", "/agent/turn/unknown", match_info={"turn_id": "unknown"})
    resp = await agents_mod.get_turn_preview(req)
    body = json.loads(resp.body)
    assert resp.status == 404
    assert body["error"] == "Turn not found"


@pytest.mark.asyncio
async def test_set_turn_panel_state_updates_expanded_flag():
    turn_id = "turn-panel"
    agents_mod._turn_previews[turn_id] = {
        "thread_id": 1,
        "agent_id": "default",
        "draft": "",
        "thought": "",
        "expanded": {"draft": False, "thought": False},
    }
    req = make_mocked_request("POST", f"/agent/turn/{turn_id}/panel", match_info={"turn_id": turn_id})
    req.json = AsyncMock(return_value={"panel": "thought", "expanded": True})
    resp = await agents_mod.set_turn_panel_state(req)
    body = json.loads(resp.body)
    assert resp.status == 200
    assert body["panel"] == "thought"
    assert body["expanded"] is True
    assert agents_mod._is_panel_expanded(turn_id, "thought") is True
    agents_mod._turn_previews.pop(turn_id, None)


@pytest.mark.asyncio
async def test_set_turn_panel_state_invalid_panel():
    turn_id = "turn-panel-invalid"
    agents_mod._turn_previews[turn_id] = {
        "thread_id": 1,
        "agent_id": "default",
        "draft": "",
        "thought": "",
        "expanded": {"draft": False, "thought": False},
    }
    req = make_mocked_request("POST", f"/agent/turn/{turn_id}/panel", match_info={"turn_id": turn_id})
    req.json = AsyncMock(return_value={"panel": "plan", "expanded": True})
    resp = await agents_mod.set_turn_panel_state(req)
    assert resp.status == 400
    agents_mod._turn_previews.pop(turn_id, None)


@pytest.mark.asyncio
async def test_set_turn_panel_state_not_found():
    req = make_mocked_request("POST", "/agent/turn/missing/panel", match_info={"turn_id": "missing"})
    req.json = AsyncMock(return_value={"panel": "draft", "expanded": True})
    resp = await agents_mod.set_turn_panel_state(req)
    assert resp.status == 404


# ── _extract_text_from_blocks ─────────────────────────────


def test_extract_text_from_blocks():
    blocks = [
        {"type": "text", "text": "Hello"},
        {"type": "image", "data": "..."},
        {"type": "text", "text": " World"},
    ]
    result = agents_mod._extract_text_from_blocks(blocks)
    assert result == "Hello World"


def test_extract_text_empty_blocks():
    assert agents_mod._extract_text_from_blocks([]) == ""


def test_extract_text_no_text_blocks():
    blocks = [{"type": "image", "data": "..."}]
    assert agents_mod._extract_text_from_blocks(blocks) == ""


def test_has_meaningful_response_with_text():
    assert agents_mod._has_meaningful_response("hello", [], []) is True


def test_has_meaningful_response_with_media_or_file_block():
    assert agents_mod._has_meaningful_response("", [], [1]) is True
    assert agents_mod._has_meaningful_response("", [{"type": "file", "name": "x.txt"}], []) is True


def test_has_meaningful_response_empty():
    assert agents_mod._has_meaningful_response("", [], []) is False
    assert agents_mod._has_meaningful_response("", [{"type": "text", "text": "   "}], []) is False


# ── send_message steering logic ──────────────────────────
# These tests mock the database, SSE, and agent clients.


class FakeDB:
    """Minimal mock for the database."""
    def __init__(self):
        self._counter = 0
        self._interactions = {}

    async def create_interaction(self, data):
        self._counter += 1
        self._interactions[self._counter] = {
            "id": self._counter,
            "timestamp": "2026-01-01T00:00:00Z",
            "data": data,
        }
        return self._counter

    async def get_interaction(self, msg_id):
        return self._interactions.get(msg_id)

    async def set_interaction_thread_id(self, interaction_id, thread_id):
        if interaction_id in self._interactions:
            self._interactions[interaction_id]["data"]["thread_id"] = thread_id
            return True
        return False

    async def get_inflight_thread_id(self):
        return None

    async def get_active_turns(self):
        return []


def _make_send_request(content, agent_id="default", mode=None):
    """Create a mock aiohttp request for send_message."""
    req = make_mocked_request("POST", f"/agents/{agent_id}/message",
                               match_info={"agent_id": agent_id})
    payload = {"content": content}
    if mode is not None:
        payload["mode"] = mode
    req.json = AsyncMock(return_value=payload)
    return req


@pytest.fixture
def mock_deps():
    """Patch all external dependencies of send_message."""
    followups_mod.reset_state()
    fake_db = FakeDB()
    with patch.object(agents_mod, "get_db", new_callable=AsyncMock, return_value=fake_db), \
         patch.object(agents_mod, "broadcast_event", new_callable=AsyncMock) as mock_broadcast, \
         patch.object(agents_mod, "queue_link_preview_fetch"), \
         patch.object(agents_mod, "enqueue") as mock_enqueue:
        yield {
            "db": fake_db,
            "broadcast": mock_broadcast,
            "enqueue": mock_enqueue,
        }


@pytest.mark.asyncio
async def test_send_message_normal_path(mock_deps):
    """Normal message when agent is idle goes to enqueue."""
    with patch.object(agents_mod, "get_config") as mc:
        mc.return_value.default_agent = "pi"
        with patch.object(agents_mod, "is_pi_busy", return_value=False):
            req = _make_send_request("hello world")
            resp = await agents_mod.send_message(req)
            assert resp.status == 201
            body = json.loads(resp.body)
            assert "user_message" in body
            mock_deps["enqueue"].assert_called_once()


@pytest.mark.asyncio
async def test_send_message_busy_defaults_to_queue(mock_deps, db, monkeypatch):
    """Busy submissions should default to queued follow-up behavior."""
    with patch.object(agents_mod, "get_config") as mc:
        mc.return_value.default_agent = "pi"
        root = await db.create_interaction({"type": "user", "content": "root"})
        monkeypatch.setattr(agents_mod, "get_db", AsyncMock(return_value=db))
        fake_turn = {"turn_id": "turn-1", "thread_id": root, "agent_id": "default", "started_at": "2026-01-01T00:00:00Z"}
        with patch.object(agents_mod, "is_pi_busy", return_value=True), \
             patch.object(db, "get_active_turns", new_callable=AsyncMock, return_value=[fake_turn]):
            req = _make_send_request("focus on tests")
            resp = await agents_mod.send_message(req)
            assert resp.status == 201
            body = json.loads(resp.body)
            assert body["queued"] == "followup"
            assert body["thread_id"] == root
            assert "queued" in body["status"].lower()
            mock_deps["enqueue"].assert_not_called()


@pytest.mark.asyncio
async def test_send_message_explicit_pi_steer_when_busy(mock_deps, db, monkeypatch):
    """Explicit steer mode uses real Pi steering when available."""
    with patch.object(agents_mod, "get_config") as mc:
        mc.return_value.default_agent = "pi"
        root = await db.create_interaction({"type": "user", "content": "root"})
        monkeypatch.setattr(agents_mod, "get_db", AsyncMock(return_value=db))
        fake_turn = {"turn_id": "turn-1", "thread_id": root, "agent_id": "default", "started_at": "2026-01-01T00:00:00Z"}
        with patch.object(agents_mod, "is_pi_busy", return_value=True), \
             patch.object(db, "get_active_turns", new_callable=AsyncMock, return_value=[fake_turn]), \
             patch.object(agents_mod, "send_pi_rpc_fire_and_forget",
                          new_callable=AsyncMock, return_value=True) as mock_steer:
            req = _make_send_request("steer me", mode="steer")
            resp = await agents_mod.send_message(req)
            body = json.loads(resp.body)
            assert body["steered"] is True
            assert body["emulated"] is False
            mock_steer.assert_called_once_with({"type": "steer", "message": "steer me"}, raise_on_send_error=True)


@pytest.mark.asyncio
async def test_send_message_slash_command(mock_deps):
    """Slash commands are handled and not forwarded."""
    with patch.object(agents_mod, "get_config") as mc:
        mc.return_value.default_agent = "pi"
        req = _make_send_request("/commands")
        resp = await agents_mod.send_message(req)
        body = json.loads(resp.body)
        assert "command" in body
        assert body["command"]["status"] == "success"
        mock_deps["enqueue"].assert_not_called()


@pytest.mark.asyncio
async def test_send_message_explicit_acp_steer_is_emulated(mock_deps, db, monkeypatch):
    """ACP steer mode should queue a prioritized steer item."""
    with patch.object(agents_mod, "get_config") as mc:
        mc.return_value.default_agent = "acp"
        root = await db.create_interaction({'type': 'user', 'content': 'root'})
        monkeypatch.setattr(agents_mod, 'get_db', AsyncMock(return_value=db))
        fake_turn = {"turn_id": "turn-2", "thread_id": root, "agent_id": "default", "started_at": "2026-01-01T00:00:00Z"}
        with patch.object(agents_mod, "_is_agent_busy", return_value=True), \
             patch.object(db, "get_active_turns", new_callable=AsyncMock, return_value=[fake_turn]):
            req = _make_send_request("hello", mode="steer")
            resp = await agents_mod.send_message(req)
        body = json.loads(resp.body)
        assert resp.status == 201
        assert body["queued"] == "steer"
        assert body["emulated"] is True
        mock_deps["enqueue"].assert_not_called()


@pytest.mark.asyncio
async def test_send_message_acp_idle_enqueues_turn(mock_deps):
    """ACP mode still starts a normal turn while idle."""
    with patch.object(agents_mod, "get_config") as mc:
        mc.return_value.default_agent = "acp"
        with patch.object(agents_mod, "_is_agent_busy", return_value=False):
            req = _make_send_request("hello")
            resp = await agents_mod.send_message(req)
        assert resp.status == 201
        mock_deps["enqueue"].assert_called_once()


@pytest.mark.asyncio
async def test_queue_remove_route(mock_deps, db, monkeypatch):
    """Queued items can be removed via route."""
    from vibes.followup_store import FollowupStore
    monkeypatch.setattr(agents_mod, 'get_db', AsyncMock(return_value=db))
    store = FollowupStore(db)
    item = await store.enqueue(thread_id=1, agent_id="default", message_id=5, content="hello")
    req = make_mocked_request("POST", "/agent/queue-remove")
    req.json = AsyncMock(return_value={"row_id": item["row_id"]})
    resp = await agents_mod.remove_queue_item(req)
    body = json.loads(resp.body)
    assert resp.status == 200
    assert body["removed"] is True
    assert await store.list() == []


@pytest.mark.asyncio
async def test_queue_steer_route_emulates_for_acp(mock_deps, db, monkeypatch):
    """Queued ACP items can be promoted into deferred steering."""
    from vibes.followup_store import FollowupStore
    monkeypatch.setattr(agents_mod, 'get_db', AsyncMock(return_value=db))
    root = await db.create_interaction({'type': 'user', 'content': 'root'})
    store = FollowupStore(db)
    item = await store.enqueue(thread_id=root, agent_id="default", message_id=root, content="nudge")
    fake_turn = {"turn_id": "turn-3", "thread_id": root, "agent_id": "default", "started_at": "2026-01-01T00:00:00Z"}
    req = make_mocked_request("POST", "/agent/queue-steer")
    req.json = AsyncMock(return_value={"row_id": item["row_id"]})
    with patch.object(agents_mod, "get_config") as mc:
        mc.return_value.default_agent = "acp"
        with patch.object(db, "get_active_turns", new_callable=AsyncMock, return_value=[fake_turn]):
            resp = await agents_mod.steer_queue_item(req)
    body = json.loads(resp.body)
    assert resp.status == 200
    assert body["queued"] == "steer"
    assert body["item"]["emulated"] is True


@pytest.mark.asyncio
async def test_send_message_invalid_mode(mock_deps):
    """Unknown submit mode is rejected."""
    req = _make_send_request("hello", mode="bogus")
    resp = await agents_mod.send_message(req)
    assert resp.status == 400


@pytest.mark.asyncio
async def test_send_message_missing_content():
    """Missing content field returns 400."""
    req = make_mocked_request("POST", "/agents/default/message",
                               match_info={"agent_id": "default"})
    req.json = AsyncMock(return_value={"not_content": "x"})
    resp = await agents_mod.send_message(req)
    assert resp.status == 400


@pytest.mark.asyncio
async def test_send_message_invalid_json():
    """Invalid JSON body returns 400."""
    req = make_mocked_request("POST", "/agents/default/message",
                               match_info={"agent_id": "default"})
    req.json = AsyncMock(side_effect=json.JSONDecodeError("bad", "", 0))
    resp = await agents_mod.send_message(req)
    assert resp.status == 400


@pytest.mark.asyncio
async def test_get_agent_queue_lists_items(mock_deps, db, monkeypatch):
    """Queue endpoint returns queued follow-ups."""
    from vibes.followup_store import FollowupStore
    monkeypatch.setattr(agents_mod, 'get_db', AsyncMock(return_value=db))
    item = await FollowupStore(db).enqueue(thread_id=9, agent_id="default", message_id=12, content="later")
    req = make_mocked_request("GET", "/agent/queue")
    resp = await agents_mod.get_agent_queue(req)
    body = json.loads(resp.body)
    assert resp.status == 200
    assert len(body["items"]) == 1
    assert body['items'][0]['row_id'] == item['row_id']
    assert 'claim_token' not in resp.text


# ── list_agents ───────────────────────────────────────────


@pytest.mark.asyncio
async def test_list_agents_pi_default():
    with patch.object(agents_mod, "get_config") as mc, \
         patch.object(agents_mod, "is_pi_running", return_value=True), \
         patch.object(agents_mod, "is_acp_running", return_value=False), \
         patch("vibes.pi_client.send_rpc_command", new_callable=AsyncMock, return_value=None):
        mc.return_value.default_agent = "pi"
        mc.return_value.pi_agent = "pi-binary"
        mc.return_value.pi_model = "anthropic/claude-sonnet"
        mc.return_value.pi_enabled = True
        mc.return_value.acp_agent = "copilot --acp"
        mc.return_value.agent_name = "TestBot"
        mc.return_value.agent_avatar = ""
        mc.return_value.user_name = ""
        mc.return_value.user_avatar = ""
        mc.return_value.user_avatar_background = ""
        req = make_mocked_request("GET", "/agents")
        resp = await agents_mod.list_agents(req)
        body = json.loads(resp.body)
        agents = body["agents"]
        assert any(a["id"] == "default" and a["name"] == "TestBot" for a in agents)
        assert any(a["id"] == "acp" for a in agents)


@pytest.mark.asyncio
async def test_list_agents_acp_default():
    with patch.object(agents_mod, "get_config") as mc, \
         patch.object(agents_mod, "is_pi_running", return_value=False), \
         patch.object(agents_mod, "is_acp_running", return_value=True):
        mc.return_value.default_agent = "acp"
        mc.return_value.pi_agent = "pi-binary"
        mc.return_value.pi_enabled = True
        mc.return_value.acp_agent = "copilot --acp"
        mc.return_value.agent_name = "TestBot"
        mc.return_value.agent_avatar = ""
        mc.return_value.user_name = ""
        mc.return_value.user_avatar = ""
        mc.return_value.user_avatar_background = ""
        req = make_mocked_request("GET", "/agents")
        resp = await agents_mod.list_agents(req)
        body = json.loads(resp.body)
        agents = body["agents"]
        default_agent = next(a for a in agents if a["id"] == "default")
        assert default_agent["name"] == "TestBot"
        assert default_agent["status"] == "running"
        assert any(a["id"] == "pi" for a in agents)


# ── _extract_and_store_data_uri_images ────────────────────


@pytest.mark.asyncio
async def test_extract_data_uri_no_images():
    db = AsyncMock()
    result = await agents_mod._extract_and_store_data_uri_images(db, "plain text")
    assert result == "plain text"
    db.create_media.assert_not_called()


@pytest.mark.asyncio
async def test_extract_data_uri_none():
    db = AsyncMock()
    result = await agents_mod._extract_and_store_data_uri_images(db, None)
    assert result is None


@pytest.mark.asyncio
async def test_extract_data_uri_replaces_image():
    db = AsyncMock()
    db.create_media = AsyncMock(return_value=42)
    # A minimal valid base64 PNG data URI in markdown
    import base64
    pixel = base64.b64encode(b"\x89PNG\r\n\x1a\n").decode()
    text = f"![chart](data:image/png;base64,{pixel})"
    result = await agents_mod._extract_and_store_data_uri_images(db, text)
    assert "/media/42" in result
    assert "data:image" not in result
    db.create_media.assert_called_once()


# ── _check_whitelist ──────────────────────────────────────


@pytest.mark.asyncio
async def test_check_whitelist_auto_approve():
    with patch.object(agents_mod, "get_config") as mc, \
         patch.object(agents_mod, "get_db", new_callable=AsyncMock) as mock_db:
        mc.return_value.permission_auto_approve = True
        result = await agents_mod._check_whitelist("dangerous_tool")
        assert result is True
        mock_db.assert_not_called()


@pytest.mark.asyncio
async def test_check_whitelist_delegates_to_db():
    mock_db = AsyncMock()
    mock_db.is_whitelisted = AsyncMock(return_value=False)
    with patch.object(agents_mod, "get_config") as mc, \
         patch.object(agents_mod, "get_db", new_callable=AsyncMock, return_value=mock_db):
        mc.return_value.permission_auto_approve = False
        result = await agents_mod._check_whitelist("some_tool")
        assert result is False
        mock_db.is_whitelisted.assert_called_once_with("some_tool")


# --- Context endpoint tests ---

@pytest.mark.asyncio
async def test_get_agent_context_pi_not_running():
    """Returns null usage when Pi is not running."""
    req = make_mocked_request("GET", "/agent/context")
    with patch.object(agents_mod, "_resolve_agent_mode", return_value="pi"), patch.object(agents_mod, "is_pi_running", return_value=False):
        resp = await agents_mod.get_agent_context(req)
    body = json.loads(resp.body)
    assert body == {"tokens": None, "contextWindow": None, "percent": None}


@pytest.mark.asyncio
async def test_get_agent_context_marks_active_prompt_as_transient_busy():
    req = make_mocked_request("GET", "/agent/context")
    inspect = AsyncMock()
    with patch.object(agents_mod, "_resolve_agent_mode", return_value="pi"), \
         patch.object(agents_mod, "is_pi_running", return_value=True), \
         patch.object(agents_mod, "is_pi_busy", return_value=True), \
         patch.object(agents_mod, "inspect_session_stats", inspect):
        resp = await agents_mod.get_agent_context(req)
    assert json.loads(resp.body) == {"tokens": None, "contextWindow": None, "percent": None, "busy": True}
    inspect.assert_not_awaited()


@pytest.mark.asyncio
async def test_get_agent_context_with_usage():
    """Returns context usage from Pi state."""
    req = make_mocked_request("GET", "/agent/context")
    state_resp = {
        "success": True,
        "data": {
            "contextUsage": {"tokens": 15000, "contextWindow": 200000},
        },
    }
    with patch.object(agents_mod, "_resolve_agent_mode", return_value="pi"), patch.object(agents_mod, "is_pi_running", return_value=True), \
         patch.object(agents_mod, "inspect_session_stats", new_callable=AsyncMock, return_value=state_resp):
        resp = await agents_mod.get_agent_context(req)
    body = json.loads(resp.body)
    assert body["tokens"] == 15000
    assert body["contextWindow"] == 200000
    assert body["percent"] == 7.5


@pytest.mark.asyncio
async def test_get_agent_context_rpc_failure():
    """Returns null usage when RPC fails."""
    req = make_mocked_request("GET", "/agent/context")
    with patch.object(agents_mod, "_resolve_agent_mode", return_value="pi"), patch.object(agents_mod, "is_pi_running", return_value=True), \
         patch.object(agents_mod, "inspect_session_stats", new_callable=AsyncMock, side_effect=Exception("timeout")):
        resp = await agents_mod.get_agent_context(req)
    body = json.loads(resp.body)
    assert body == {"tokens": None, "contextWindow": None, "percent": None}


# --- Models endpoint tests ---

@pytest.mark.asyncio
async def test_get_agent_models_pi_not_running():
    """Returns empty when Pi is not running."""
    req = make_mocked_request("GET", "/agent/models")
    with patch.object(agents_mod, "is_pi_running", return_value=False):
        resp = await agents_mod.get_agent_models(req)
    body = json.loads(resp.body)
    assert body == {"current": None, "models": []}


@pytest.mark.asyncio
async def test_get_agent_models_with_data():
    """Returns current model and available models from Pi state."""
    req = make_mocked_request("GET", "/agent/models")
    state_resp = {
        "success": True,
        "data": {
            "model": {"provider": "anthropic", "id": "claude-sonnet-4"},
        },
    }
    models_resp = {
        "success": True,
        "data": {
            "models": [
                {"provider": "anthropic", "modelId": "claude-sonnet-4"},
                {"provider": "anthropic", "modelId": "claude-opus-4"},
            ],
        },
    }

    with patch.object(agents_mod, "is_pi_running", return_value=True), \
         patch('vibes.pi_client.inspect_model_state', new_callable=AsyncMock, return_value=state_resp) as state, \
         patch('vibes.pi_client.inspect_model_catalog', new_callable=AsyncMock, return_value=models_resp['data']) as catalog:
        resp = await agents_mod.get_agent_models(req)
        state.assert_awaited_once_with('default')
        catalog.assert_awaited_once_with('default')
    body = json.loads(resp.body)
    assert body["current"] == "anthropic/claude-sonnet-4"
    assert "anthropic/claude-sonnet-4" in body["models"]
    assert "anthropic/claude-opus-4" in body["models"]


@pytest.mark.asyncio
async def test_get_agent_models_rpc_failure():
    """Returns empty when RPC fails."""
    req = make_mocked_request("GET", "/agent/models")
    with patch.object(agents_mod, "is_pi_running", return_value=True), \
         patch('vibes.pi_client.inspect_model_state', new_callable=AsyncMock, side_effect=Exception("timeout")):
        resp = await agents_mod.get_agent_models(req)
    body = json.loads(resp.body)
    assert body == {"current": None, "models": []}


@pytest.mark.asyncio
async def test_queue_promotion_cancel_preserves_uncertain_identity(mock_deps, db, monkeypatch):
    import asyncio
    from vibes.followup_store import FollowupStore
    monkeypatch.setattr(agents_mod, 'get_db', AsyncMock(return_value=db))
    store = FollowupStore(db)
    root = await db.create_interaction({'type': 'user_message'})
    item = await store.enqueue(thread_id=root, agent_id='default', message_id=8, content='keep')
    req = MagicMock()
    req.json = AsyncMock(return_value={'row_id': item['row_id']})
    with patch.object(agents_mod, '_resolve_agent_mode', return_value='pi'), \
         patch.object(agents_mod, '_is_agent_busy', return_value=True), \
         patch.object(agents_mod, 'send_pi_rpc_fire_and_forget', AsyncMock(side_effect=asyncio.CancelledError)):
        with pytest.raises(asyncio.CancelledError):
            await agents_mod.steer_queue_item(req)
    rows = await store.list()
    assert rows[0]['row_id'] == item['row_id']
    assert rows[0]['state'] == 'uncertain'
    assert await store.claim(1, 'default') is None


@pytest.mark.asyncio
async def test_queue_promotion_idle_pi_is_emulated_and_keeps_id(mock_deps, db, monkeypatch):
    from vibes.followup_store import FollowupStore
    monkeypatch.setattr(agents_mod, 'get_db', AsyncMock(return_value=db))
    store = FollowupStore(db)
    root = await db.create_interaction({'type': 'user_message'})
    item = await store.enqueue(thread_id=root, agent_id='default', message_id=8, content='keep')
    req = MagicMock()
    req.json = AsyncMock(return_value={'row_id': item['row_id']})
    with patch.object(agents_mod, '_resolve_agent_mode', return_value='pi'), \
         patch.object(agents_mod, '_is_agent_busy', return_value=False):
        response = await agents_mod.steer_queue_item(req)
    data = json.loads(response.body)
    assert data['item']['emulated'] is True
    assert data['item']['row_id'] == item['row_id']


@pytest.mark.asyncio
async def test_concurrent_queue_promotion_sends_once(mock_deps, db, monkeypatch):
    import asyncio
    from vibes.followup_store import FollowupStore
    monkeypatch.setattr(agents_mod, 'get_db', AsyncMock(return_value=db))
    store = FollowupStore(db)
    root = await db.create_interaction({'type': 'user_message'})
    item = await store.enqueue(thread_id=root, agent_id='default', message_id=8, content='once')
    entered, release = asyncio.Event(), asyncio.Event()
    async def send(_, **kwargs):
        assert kwargs == {'raise_on_send_error': True}
        entered.set()
        await release.wait()
        return True
    def request():
        req = MagicMock()
        req.json = AsyncMock(return_value={'row_id': item['row_id']})
        return req
    with patch.object(agents_mod, '_resolve_agent_mode', return_value='pi'), \
         patch.object(agents_mod, '_is_agent_busy', return_value=True), \
         patch.object(agents_mod, 'send_pi_rpc_fire_and_forget', AsyncMock(side_effect=send)) as sender:
        first = asyncio.create_task(agents_mod.steer_queue_item(request()))
        await asyncio.wait_for(entered.wait(), 2)
        second = await agents_mod.steer_queue_item(request())
        release.set()
        response = await first
        assert second.status == 404
        assert response.status == 200
        assert sender.await_count == 1
        rows = await store.list()
        assert rows[0]['row_id'] == item['row_id']
        assert rows[0]['state'] == 'uncertain'
        assert await store.claim(1, 'default') is None


@pytest.mark.asyncio
async def test_nondefault_missing_session_rejected(mock_deps):
    from vibes.sessions import SessionStore
    req = _make_send_request('private')
    req.json = AsyncMock(return_value={'content': 'private', 'session_id': 'other'})
    with patch.object(SessionStore, 'get', AsyncMock(return_value=None)):
        response = await agents_mod.send_message(req)
    assert response.status == 404
    mock_deps['enqueue'].assert_not_called()


@pytest.mark.asyncio
async def test_invalid_session_identity_rejected(mock_deps):
    req = _make_send_request('private')
    req.json = AsyncMock(return_value={'content': 'private', 'session_id': []})
    response = await agents_mod.send_message(req)
    assert response.status == 400
    mock_deps['enqueue'].assert_not_called()


@pytest.mark.asyncio
async def test_background_agent_dispatch_serializes_worker_turns():
    import asyncio
    entered, release = asyncio.Event(), asyncio.Event()
    running = 0
    peak = 0
    order = []
    async def run(thread_id, content, agent_id, *, admitted_turn_id):
        nonlocal running, peak
        assert admitted_turn_id.startswith('turn-')
        running += 1
        peak = max(peak, running)
        order.append(thread_id)
        if thread_id == 1:
            entered.set()
            await release.wait()
        running -= 1
    database = MagicMock()
    database.get_interaction = AsyncMock(return_value={'data': {'session_id': 'default'}})
    with patch.object(agents_mod, '_chat_dispatch_locks', {}), \
         patch.object(agents_mod, 'get_db', AsyncMock(return_value=database)), \
         patch.object(agents_mod, '_process_agent_response_locked', AsyncMock(side_effect=run)):
        first = asyncio.create_task(agents_mod.process_agent_response(1, 'one', 'default'))
        await entered.wait()
        second = asyncio.create_task(agents_mod.process_agent_response(2, 'two', 'default'))
        await asyncio.sleep(0)
        assert order == [1]
        release.set()
        await asyncio.gather(first, second)
    assert order == [1, 2]
    assert peak == 1


@pytest.mark.asyncio
async def test_nondefault_idle_submission_persists_session(mock_deps):
    from vibes.sessions import SessionStore
    req = _make_send_request('private')
    req.json = AsyncMock(return_value={'content': 'private', 'session_id': 'other'})
    with patch.object(SessionStore, 'get', AsyncMock(return_value={'id': 'other', 'archived': 0})), \
         patch.object(agents_mod, '_is_agent_busy', return_value=False):
        response = await agents_mod.send_message(req)
    assert response.status == 201
    assert mock_deps['db']._interactions[1]['data']['session_id'] == 'other'
    assert mock_deps['enqueue'].called


@pytest.mark.asyncio
async def test_other_chat_busy_does_not_reject_idle_submission(mock_deps):
    from vibes.sessions import SessionStore
    mock_deps['db']._interactions[42] = {'id': 42, 'data': {'session_id': 'default'}}
    req = _make_send_request('private')
    req.json = AsyncMock(return_value={'content': 'private', 'session_id': 'other', 'mode': 'steer'})
    with patch.object(SessionStore, 'get', AsyncMock(return_value={'id': 'other', 'archived': 0})), \
         patch.object(agents_mod, '_is_agent_busy', return_value=False):
        response = await agents_mod.send_message(req)
    assert response.status == 201
    assert mock_deps['db']._counter == 1
    mock_deps['enqueue'].assert_called_once()


@pytest.mark.asyncio
async def test_legacy_model_catalog_hides_uninspectable_default_context():
    req = make_mocked_request('GET', '/agent/models')
    with patch.object(agents_mod, 'is_pi_running', return_value=True), \
         patch('vibes.pi_client.inspect_model_state', new_callable=AsyncMock, return_value=None), \
         patch('vibes.pi_client.send_rpc_command', new_callable=AsyncMock) as raw:
        response = await agents_mod.get_agent_models(req)
        assert json.loads(response.body) == {'current': None, 'models': []}
        raw.assert_not_awaited()


@pytest.mark.asyncio
@pytest.mark.parametrize('default_mode', ['acp', 'pi'])
@pytest.mark.parametrize('reported', [None, {'loadSession': True, 'promptCapabilities': {'image': False}}])
async def test_agent_list_exposes_declared_capabilities_only_for_acp(default_mode, reported):
    req = make_mocked_request('GET', '/agents')
    config = SimpleNamespace(default_agent=default_mode, pi_enabled=True, pi_model='test',
        pi_agent='pi', acp_agent='acp', agent_name='Agent', agent_avatar=None,
        user_name=None, user_avatar=None, user_avatar_background=None)
    with patch.object(agents_mod, 'get_config', return_value=config), \
         patch.object(agents_mod, '_resolve_pi_model', new_callable=AsyncMock, return_value='test'), \
         patch.object(agents_mod, 'is_pi_running', return_value=False), \
         patch.object(agents_mod, 'is_acp_running', return_value=reported is not None), \
         patch('vibes.acp_client.get_reported_capabilities', return_value=reported):
        body = json.loads((await agents_mod.list_agents(req)).body)
    for agent in body['agents']:
        if agent['id'] == 'acp' or (agent['id'] == 'default' and default_mode == 'acp'):
            assert agent['reported_capabilities'] == reported
        else:
            assert 'reported_capabilities' not in agent


@pytest.mark.asyncio
async def test_registry_model_resolution_uses_guarded_default_inspection():
    config = SimpleNamespace(pi_model='p/configured')
    with patch.object(agents_mod, 'is_pi_running', return_value=True), \
         patch('vibes.pi_client.inspect_model_state', new_callable=AsyncMock, return_value=None) as inspect, \
         patch('vibes.pi_client.send_rpc_command', new_callable=AsyncMock) as raw:
        assert await agents_mod._resolve_pi_model(config) == 'p/configured'
        inspect.assert_awaited_once_with('default')
        raw.assert_not_awaited()

@pytest.mark.asyncio
async def test_context_routes_acp_by_chat_without_pi_fallback():
    req = make_mocked_request('GET', '/agent/context?session_id=other')
    usage = {'tokens': None, 'contextWindow': None, 'percent': None, 'cost': {'amount': 0, 'currency': 'USD'}}
    with patch.object(agents_mod, '_resolve_agent_mode', return_value='acp'), \
         patch.object(agents_mod.acp_client, 'get_session_usage', return_value=usage) as inspect, \
         patch.object(agents_mod, 'inspect_session_stats', new_callable=AsyncMock) as pi:
        response = await agents_mod.get_agent_context(req)
    assert json.loads(response.body) == usage
    inspect.assert_called_once_with('other')
    pi.assert_not_awaited()

@pytest.mark.asyncio
@pytest.mark.parametrize('advertised,busy,status', [(False, False, 409), (True, True, 409), (True, False, 201)])
async def test_compact_action_validates_capability_before_dispatch(advertised, busy, status):
    req = make_mocked_request('POST', '/agent/default/message', match_info={'agent_id': 'default'})
    req.json = AsyncMock(return_value={'content': '/untrusted', 'intent': 'compact', 'session_id': 'default'})
    db = AsyncMock()
    db.compaction_blocked.return_value = False
    db.create_interaction.return_value = 1
    db.get_interaction.return_value = {'id': 1, 'data': {'content': '/compact'}}
    with patch.object(agents_mod, 'get_db', return_value=db), \
         patch.object(agents_mod, '_resolve_agent_mode', return_value='acp'), \
         patch.object(agents_mod, '_is_agent_busy', return_value=busy), \
         patch.object(agents_mod.acp_client, 'get_session_usage', return_value={'compactCommand': '/compact' if advertised else None}), \
         patch.object(agents_mod, 'parse_command') as parse, \
         patch.object(agents_mod, 'queue_link_preview_fetch'), \
         patch.object(agents_mod, 'broadcast_event', new_callable=AsyncMock), \
         patch.object(agents_mod, 'enqueue') as enqueue:
        response = await agents_mod.send_message(req)
    assert response.status == status
    if status == 201:
        assert db.create_interaction.call_args.args[0]['content'] == '/compact'
        parse.assert_not_called()  # Forward the advertised ACP command, not Pi's built-in.
        enqueue.assert_called_once()
        assert enqueue.call_args.args[0] is agents_mod.process_agent_response
        assert '/compact' in enqueue.call_args.args
    else:
        db.create_interaction.assert_not_awaited()
        enqueue.assert_not_called()


@pytest.mark.asyncio
@pytest.mark.parametrize('mode', ['pi', 'acp'])
@pytest.mark.parametrize('raises', [False, True])
async def test_send_message_worker_rejection_reports_not_admitted(mock_deps, mode, raises):
    mock_deps['enqueue'].return_value = False
    if raises:
        mock_deps['enqueue'].side_effect = RuntimeError('private-worker-detail')
    with patch.object(agents_mod, 'get_config', return_value=SimpleNamespace(default_agent=mode)):
        with patch.object(agents_mod, 'is_pi_busy', return_value=False):
            request = _make_send_request('Keep my message')
            response = await agents_mod.send_message(request)
    assert response.status == 503
    payload = json.loads(response.body)
    assert payload['admitted'] is False
    assert 'private-worker-detail' not in response.text
    assert payload['user_message']['data']['content'] == 'Keep my message'
    mock_deps['enqueue'].assert_called_once()
    assert [call.args[0] for call in mock_deps['broadcast'].await_args_list] == ['new_post']


@pytest.mark.asyncio
@pytest.mark.parametrize('admitted, raises', [(False, False), (True, False), (False, True)])
async def test_predefined_action_reports_actual_worker_admission(mock_deps, admitted, raises):
    await mock_deps['db'].create_interaction({'content': 'root'})
    mock_deps['enqueue'].return_value = admitted
    if raises:
        mock_deps['enqueue'].side_effect = RuntimeError('private-action-detail')
    request = make_mocked_request('POST', '/agent/default/action/test', match_info={'agent_id': 'default', 'action_id': 'test'})
    request.json = AsyncMock(return_value={'thread_id': 1})
    with patch.object(agents_mod, 'prompt_from_action', return_value='action prompt'):
        response = await agents_mod.trigger_action(request)
    assert response.status == (200 if admitted else 503)
    body = json.loads(response.body)
    if admitted:
        assert body['status'] == 'queued'
    else:
        assert body['admitted'] is False
        assert 'private-action-detail' not in response.text


@pytest.mark.asyncio
@pytest.mark.parametrize('body', [[], None, {'thread_id': True}, {'thread_id': '1'}, {'thread_id': 0}, {'thread_id': -1}])
async def test_action_rejects_invalid_admission_body(mock_deps, body):
    request = make_mocked_request('POST', '/agent/default/action/test', match_info={'agent_id': 'default', 'action_id': 'test'})
    request.json = AsyncMock(return_value=body)
    with patch.object(agents_mod, 'prompt_from_action', return_value='action prompt'):
        response = await agents_mod.trigger_action(request)
    assert response.status == 400
    mock_deps['enqueue'].assert_not_called()


@pytest.mark.asyncio
@pytest.mark.parametrize('reply', [False, True])
async def test_action_requires_existing_root_before_admission(mock_deps, reply):
    if reply:
        await mock_deps['db'].create_interaction({'content': 'reply', 'thread_id': 99})
    request = make_mocked_request('POST', '/agent/default/action/test', match_info={'agent_id': 'default', 'action_id': 'test'})
    request.json = AsyncMock(return_value={'thread_id': 1})
    with patch.object(agents_mod, 'prompt_from_action', return_value='action prompt'):
        response = await agents_mod.trigger_action(request)
    assert response.status == (400 if reply else 404)
    mock_deps['enqueue'].assert_not_called()

@pytest.mark.asyncio
async def test_status_reconnect_reads_persisted_tools_and_scopes_chat(tmp_path):
    from vibes.routes import agents
    from vibes.db import Database
    from vibes.sessions import SessionStore
    from vibes.tool_output import ToolOutputState

    path = str(tmp_path / 'status-reconnect.db')
    db = Database(path)
    await db.connect()
    selected = await SessionStore(db).create('Selected')
    other = await SessionStore(db).create('Other')
    root = await db.create_interaction({'role': 'user', 'content': 'work', 'session_id': selected['id']})
    foreign = await db.create_interaction({'role': 'user', 'content': 'private', 'session_id': other['id']})
    await db.begin_turn('selected-turn', root, 'pi')
    await db.begin_turn('foreign-turn', foreign, 'pi')
    state = ToolOutputState()
    state.update({'type': 'tool', 'tool_call_id': 'a', 'tool_name': 'read'})
    state.update({'type': 'tool_output', 'tool_call_id': 'a', 'content': '<literal>'})
    state.update({'type': 'tool_status', 'tool_call_id': 'a', 'status': 'completed'})
    state.update({'type': 'tool', 'tool_call_id': 'b', 'tool_name': 'shell'})
    snapshot = state.update({'type': 'tool_output', 'tool_call_id': 'b', 'content': 'still working'})
    await db.update_turn_status('selected-turn', snapshot)
    await db.update_turn_status('foreign-turn', {'output': 'private'})
    await db.close()
    reopened = Database(path)
    await reopened.connect()
    try:
        request = MagicMock()
        request.query = {'session_id': selected['id']}
        with patch.object(agents, 'get_db', AsyncMock(return_value=reopened)), \
             patch('vibes.pi_client.is_busy', return_value=False), \
             patch.object(agents, '_ffi_busy', return_value=False):
            response = await agents.get_agent_status(request)
        payload = json.loads(response.text)
        assert response.status == 200
        assert len(payload['active_turns']) == 1
        turn = payload['active_turns'][0]
        assert turn['turn_id'] == 'selected-turn'
        assert turn['session_id'] == selected['id']
        calls = turn['last_status']['tool_calls']
        assert [call['tool_call_id'] for call in calls] == ['a', 'b']
        assert calls[0]['output'] == '<literal>'
        assert calls[0]['ended_at'] is not None
        assert calls[1]['output'] == 'still working'
        assert 'private' not in response.text
    finally:
        await reopened.close()

@pytest.mark.asyncio
@pytest.mark.parametrize('handler_name', ['remove_queue_item', 'steer_queue_item', 'reorder_queue_item'])
@pytest.mark.parametrize('row_id', [True, False, '1', '-1', 1.5, 0, None])
async def test_queue_mutations_reject_coerced_identity(handler_name, row_id):
    from vibes.routes import agents
    request = MagicMock()
    request.json = AsyncMock(return_value={'row_id': row_id, 'direction': 'up'})
    with patch.object(agents, 'get_db', AsyncMock()) as database:
        response = await getattr(agents, handler_name)(request)
    assert response.status == 400
    database.assert_not_awaited()

@pytest.mark.asyncio
@pytest.mark.parametrize('handler_name', ['remove_queue_item', 'steer_queue_item', 'reorder_queue_item'])
@pytest.mark.parametrize('body', [None, [], 'row', 1, True])
async def test_queue_mutations_reject_nonobject_json(handler_name, body):
    from vibes.routes import agents
    request = MagicMock()
    request.json = AsyncMock(return_value=body)
    with patch.object(agents, 'get_db', AsyncMock()) as database:
        response = await getattr(agents, handler_name)(request)
    assert response.status == 400
    database.assert_not_awaited()

@pytest.mark.asyncio
@pytest.mark.parametrize('mutation', ['none', 'reorder', 'remove'])
async def test_persisted_steering_validation_races(db, monkeypatch, mutation):
    import asyncio
    from vibes.followup_store import FollowupStore
    store = FollowupStore(db)
    root = await db.create_interaction({"type": "user", "content": "root"})
    rows = [await store.enqueue(thread_id=root, agent_id='pi', message_id=i, content=str(i)) for i in [8, 9, 10]]
    item = rows[1]
    async def lookup(*args, **kwargs):
        if mutation == 'reorder':
            await store.reorder(item['row_id'], 'down', thread_id=root, agent_id='pi')
        elif mutation == 'remove':
            await store.remove(item['row_id'], thread_id=root, agent_id='pi')
        return {'thread_id': root}
    monkeypatch.setattr(agents_mod, 'get_db', AsyncMock(return_value=db))
    monkeypatch.setattr(agents_mod, '_resolve_agent_mode', lambda _: 'pi')
    monkeypatch.setattr(agents_mod, '_is_agent_busy', lambda _: True)
    monkeypatch.setattr(agents_mod, '_get_active_turn_for_agent', lookup)
    send = AsyncMock(side_effect=asyncio.CancelledError())
    broadcast = AsyncMock()
    monkeypatch.setattr(agents_mod, 'send_pi_rpc_fire_and_forget', send)
    monkeypatch.setattr(agents_mod, 'broadcast_event', broadcast)
    request = MagicMock()
    request.json = AsyncMock(return_value={'row_id': item['row_id']})
    if mutation == 'remove':
        assert (await agents_mod.steer_queue_item(request)).status == 404
        send.assert_not_awaited()
    else:
        with pytest.raises(asyncio.CancelledError):
            await agents_mod.steer_queue_item(request)
        send.assert_awaited_once()
    listed = await store.list(thread_id=root, agent_id='pi')
    expected = [8, 10] if mutation == 'remove' else [8, 10, 9] if mutation == 'reorder' else [8, 9, 10]
    assert [row['message_id'] for row in listed] == expected
    for row in listed:
        assert row['state'] == ('uncertain' if row['row_id'] == item['row_id'] else 'pending')
    broadcast.assert_not_awaited()


@pytest.mark.asyncio
@pytest.mark.parametrize('mode', ['pi', 'acp'])
async def test_production_dispatch_enters_two_chat_turns_simultaneously(mode):
    import asyncio
    from vibes import pi_client, acp_client
    runtimes = (pi_client if mode == 'pi' else acp_client)._runtimes
    entered = {chat: asyncio.Event() for chat in ('a', 'b')}
    release = asyncio.Event()
    database = MagicMock()
    database.get_interaction = AsyncMock(side_effect=lambda thread: {'data': {'session_id': thread}})

    async def run(thread, content, agent_id, *, admitted_turn_id):
        assert runtimes.existing(thread).active_turn_id == admitted_turn_id
        assert runtimes.selected_chat() == thread
        entered[thread].set()
        await release.wait()
        assert runtimes.selected_chat() == thread
        return True

    with patch.object(agents_mod, 'get_db', AsyncMock(return_value=database)), \
         patch.object(agents_mod, '_resolve_agent_mode', return_value=mode), \
         patch.object(agents_mod, '_chat_dispatch_locks', {}), \
         patch.object(agents_mod, '_process_agent_response_locked', side_effect=run):
        tasks = [asyncio.create_task(agents_mod.process_agent_response(chat, 'prompt', mode))
                 for chat in entered]
        try:
            await asyncio.wait_for(asyncio.gather(*(event.wait() for event in entered.values())), 1)
            assert all(lock.locked() for lock in agents_mod._chat_dispatch_locks.values())
        finally:
            release.set()
            assert await asyncio.gather(*tasks) == [True, True]
