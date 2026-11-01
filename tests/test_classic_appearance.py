"""Appearance commands return the browser payload through durable admission."""
from unittest.mock import AsyncMock

import pytest
from aiohttp import web
from aiohttp.test_utils import TestClient, TestServer

from vibes.routes import agents, classic


@pytest.mark.asyncio
@pytest.mark.parametrize('command,payload', [
    ('/theme ristretto', {'action': 'theme', 'theme': 'ristretto', 'tint': None}),
    ('/tint #abc', {'action': 'tint', 'theme': 'default', 'tint': '#aabbcc'}),
    ('/tint orange', {'action': 'tint', 'theme': 'default', 'tint': 'orange'}),
    ('/tint off', {'action': 'tint', 'theme': 'default', 'tint': None}),
])
async def test_appearance_payload_survives_receipt_recovery(db, monkeypatch, command, payload):
    for module in (classic, agents):
        monkeypatch.setattr(module, 'get_db', AsyncMock(return_value=db))
    monkeypatch.setattr(agents, 'broadcast_event', AsyncMock())
    enqueue = AsyncMock()
    monkeypatch.setattr(agents, 'enqueue', enqueue)
    app = web.Application()
    classic.setup_routes(app)
    async with TestClient(TestServer(app)) as client:
        request = {'prompt': command, 'client_request_id': 'appearance'}
        first = await client.post('/api/sessions/default/prompt', json=request)
        result = await first.json()
        assert first.status == 201 and result['ui_only'] is True
        assert result['command']['payload'] == payload
        assert (await (await client.post('/api/sessions/default/prompt', json=request)).json()) == result
    enqueue.assert_not_awaited()


@pytest.mark.asyncio
async def test_invalid_tint_is_error_without_visual_payload(db, monkeypatch):
    for module in (classic, agents):
        monkeypatch.setattr(module, 'get_db', AsyncMock(return_value=db))
    monkeypatch.setattr(agents, 'broadcast_event', AsyncMock())
    app = web.Application()
    classic.setup_routes(app)
    async with TestClient(TestServer(app)) as client:
        result = await (await client.post('/api/sessions/default/prompt', json={'prompt': '/tint $$notacolor'})).json()
    assert result['command']['status'] == 'error'
    assert 'Invalid tint' in result['command']['message']
    assert 'ui_only' not in result and 'payload' not in result['command']
