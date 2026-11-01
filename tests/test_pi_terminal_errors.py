"""Terminal Pi failures cannot fall back to successful drafts/tool results."""
from unittest.mock import AsyncMock

import pytest

from vibes import pi_client as pi


@pytest.mark.asyncio
@pytest.mark.parametrize('events', [
    [{'type': 'message_end', 'message': {'role': 'assistant', 'stopReason': 'error', 'errorMessage': 'provider failed'}},
     {'type': 'agent_end', 'messages': []}],
    [{'type': 'agent_end', 'messages': [{'role': 'assistant', 'stopReason': 'error', 'errorMessage': 'provider failed'}]}],
    [{'type': 'auto_retry_end', 'success': False, 'finalError': 'provider failed'}, {'type': 'agent_end', 'messages': []}],
])
async def test_terminal_error_discards_preview_and_tool_success(monkeypatch, events):
    pi.reset_state()
    monkeypatch.setattr(pi, 'start_pi_agent', AsyncMock())
    monkeypatch.setattr(pi, 'is_pi_running', lambda: True)
    monkeypatch.setattr(pi, '_send_command', AsyncMock())
    events = [{'type': 'message_update', 'assistantMessageEvent': {'type': 'text_delta', 'delta': 'preview'}}, *events]
    monkeypatch.setattr(pi, '_read_event', AsyncMock(side_effect=events))
    result = await pi.send_message_multimodal('hello')
    assert result == {'error': 'provider failed', 'text': '', 'content': [], 'cancelled': False}
    assert not pi._state.request_lock.locked() and pi._state.current_request_task is None
    pi.reset_state()


@pytest.mark.asyncio
@pytest.mark.parametrize('explicit_retry_events', [False, True])
async def test_retry_recovery_is_not_terminal(monkeypatch, explicit_retry_events):
    pi.reset_state()
    monkeypatch.setattr(pi, 'start_pi_agent', AsyncMock())
    monkeypatch.setattr(pi, 'is_pi_running', lambda: True)
    monkeypatch.setattr(pi, '_send_command', AsyncMock())
    success = {'role': 'assistant', 'stopReason': 'stop', 'content': [{'type': 'text', 'text': 'recovered'}]}
    events = [
        {'type': 'message_end', 'message': {'role': 'assistant', 'stopReason': 'error', 'errorMessage': 'transient'}},
        *([{'type': 'auto_retry_start', 'attempt': 1}, {'type': 'auto_retry_end', 'success': True}] if explicit_retry_events else []),
        {'type': 'turn_end', 'message': success}, {'type': 'agent_end', 'messages': [success]},
    ]
    monkeypatch.setattr(pi, '_read_event', AsyncMock(side_effect=events))
    result = await pi.send_message_multimodal('hello')
    assert result['text'] == 'recovered' and 'error' not in result
    pi.reset_state()
