"""Compatibility bridges for current and pinned Classic Plan/file protocols."""

import asyncio
from types import SimpleNamespace
from unittest.mock import AsyncMock

import pytest
from aiohttp import web
from aiohttp.test_utils import TestClient, TestServer

from vibes.file_view_requests import FileViewRequests
from vibes.routes import agents, plans, sse, workspace


@pytest.mark.asyncio
async def test_plan_get_has_flat_and_wrapped_views_and_scoped_notice(db, monkeypatch):
    monkeypatch.setattr(plans, 'get_db', AsyncMock(return_value=db))
    monkeypatch.setattr(sse, 'get_db', AsyncMock(return_value=db))
    event = AsyncMock()
    monkeypatch.setattr(plans, 'broadcast_session_event', event)
    monkeypatch.setattr(plans, 'broadcast_event', AsyncMock())
    app = web.Application()
    plans.setup_routes(app)
    async with TestClient(TestServer(app)) as client:
        before = await (await client.get('/api/sessions/default/plan')).json()
        assert before['markdown'] == before['plan']['markdown']
        changed = await client.post('/api/sessions/default/plan', json={
            'markdown': '- [ ] bridge', 'expected_revision': before['revision']})
        data = await changed.json()
        assert changed.status == 200 and data['markdown'] == data['plan']['markdown'] == '- [ ] bridge'
        event.assert_awaited_once_with('extension_ui_status', {
            'key': 'plan.changes', 'chat_jid': 'gi:default', 'session_id': 'default', 'revision': data['revision']}, 'default')


@pytest.mark.asyncio
async def test_file_request_native_envelope_and_foreign_ack_rejection(monkeypatch):
    requests = FileViewRequests()
    monkeypatch.setattr(workspace, '_file_views', requests)
    events = []
    async def publish(kind, data):
        events.append((kind, data))
    task = asyncio.create_task(requests.request('selected', 'notes/a.md', lambda: None, publish))
    await asyncio.sleep(0)
    kind, data = events[0]
    assert kind == 'extension_ui_request' and data['chat_jid'] == 'gi:selected'
    assert data['options']['action'] == 'open_workspace_file' and data['options']['target'] == 'tab'
    request_id = data['request_id']
    bad = await workspace.acknowledge_classic_file_view({'request_id': request_id,
        'chat_jid': 'gi:foreign', 'outcome': {'ok': True, 'opened': True}})
    assert bad.status == 404 and not task.done()
    req = SimpleNamespace(json=AsyncMock(return_value={'request_id': request_id,
        'chat_jid': 'gi:selected', 'outcome': {'ok': True, 'opened': True}}))
    response = await agents.respond_to_agent_request(req)
    assert response.status == 200 and (await task)['status'] == 'opened'
    assert not requests.pending
