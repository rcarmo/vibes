"""Bounded live shell output uses the captured session/turn and dies with its owner."""

import asyncio
from unittest.mock import AsyncMock

import pytest
from aiohttp import web
from aiohttp.test_utils import TestClient, TestServer

from vibes import agent_attachments
from vibes.config import get_config
from vibes.db import Database
from vibes.routes import shell_tools, sse


@pytest.mark.asyncio
async def test_live_shell_snapshot_is_owner_scoped(tmp_path, monkeypatch):
    database = Database(str(tmp_path / 'db'))
    await database.connect()
    monkeypatch.setattr(shell_tools, 'get_db', AsyncMock(return_value=database))
    monkeypatch.setattr(get_config(), 'shell_path', '/bin/sh')
    owner = {'mode': 'pi', 'session_id': 'default', 'turn_id': 'owned-turn', 'thread_id': 1, 'agent_id': 'default'}
    monkeypatch.setattr(agent_attachments, 'active', owner)
    monkeypatch.setattr(agent_attachments, 'active_for', lambda _: owner)
    monkeypatch.setattr(agent_attachments, 'resolve_token', lambda _: ('pi', 'default'))
    events = []
    async def record(event, data, session_id):
        events.append((event, data, session_id))
    monkeypatch.setattr(sse, 'broadcast_session_event', record)
    app = web.Application()
    shell_tools.setup_routes(app)
    try:
        async with TestClient(TestServer(app)) as client:
            task = asyncio.create_task(client.post('/internal/agent-tools/shell', json={
                'command': 'echo partial; sleep .3; echo final', 'tool_call_id': 'native-call'},
                headers={'Authorization': 'Bearer fixture'}))
            for _ in range(100):
                if events:
                    break
                await asyncio.sleep(.01)
            assert events and not task.done()
            event, data, session_id = events[0]
            assert event == 'agent_status' and session_id == 'default'
            assert data['turn_id'] == 'owned-turn' and data['tool_call_id'] == 'native-call'
            assert data['output'].startswith('partial')
            result = await (await task).json()
            assert result['exit_code'] == 0 and result['stdout'] == 'partial\nfinal\n'
    finally:
        await database.close()
