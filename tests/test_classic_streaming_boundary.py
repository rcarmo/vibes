"""Classic previews and terminal events stay bound to persisted turn occurrences."""

import asyncio
from unittest.mock import AsyncMock

import pytest

from vibes.routes import agents, sse


@pytest.mark.asyncio
async def test_classic_completion_uses_persisted_turn_and_status_title(db, monkeypatch):
    monkeypatch.setattr(sse, 'get_db', AsyncMock(return_value=db))
    root = await db.create_interaction({'type': 'user_message', 'content': 'hello'})
    reply = await db.create_interaction({'type': 'agent_response', 'content': 'done',
        'thread_id': root, 'turn_id': 'persisted-owner'})
    persisted = await db.get_interaction(reply)
    envelope = await sse._classic_event('agent_response', {**persisted, 'turn_id': 'forged'}, 'default')
    assert envelope['turn_id'] == 'persisted-owner'
    status = await sse._classic_event('agent_status', {'type': 'thinking', 'turn_id': 'persisted-owner'}, 'default')
    assert status['status'] == 'running' and status['title'] == 'Writing response'
    done = await sse._classic_event('agent_status', {'type': 'done', 'turn_id': 'persisted-owner'}, 'default')
    assert done['status'] == 'idle'
    tool = await sse._classic_event('agent_status', {'type': 'tool_output', 'tool_call_id': 'call',
        'tool_name': 'bash', 'title': 'bash: sleep 6; echo example', 'started_at': 1793490031.5174363,
        'status': 'running', 'output': 'partial\n'}, 'default')
    assert tool['status'] == 'running'
    assert tool['tool']['name'] == 'bash: sleep 6; echo example'
    assert tool['tool']['started_at'] == '2026-10-31T23:40:31.517436+00:00'
    assert tool['tool']['state'] == 'running' and tool['tool']['output_preview'] == 'partial\n'


def test_classic_preview_subscription_is_session_owned():
    queue = asyncio.Queue()
    sse._classic_clients.add(queue)
    sse._session_clients[queue] = 'selected'
    try:
        assert agents._classic_preview_requested('selected')
        assert not agents._classic_preview_requested('foreign')
    finally:
        sse._classic_clients.discard(queue)
        sse._session_clients.pop(queue, None)
