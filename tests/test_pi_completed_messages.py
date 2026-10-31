"""Pi steering preserves separate completed assistant turns."""

from unittest.mock import AsyncMock

import pytest

from vibes import pi_client as pi


@pytest.mark.asyncio
async def test_multiple_completed_turns_preserved_without_tool_use(monkeypatch):
    pi.reset_state()
    monkeypatch.setattr(pi, 'start_pi_agent', AsyncMock())
    monkeypatch.setattr(pi, 'is_pi_running', lambda: True)
    monkeypatch.setattr(pi, '_send_command', AsyncMock())
    first = {'role': 'assistant', 'content': [{'type': 'text', 'text': 'first'}], 'stopReason': 'stop'}
    second = {'role': 'assistant', 'content': [{'type': 'text', 'text': 'second'}], 'stopReason': 'stop'}
    tool = {'role': 'assistant', 'content': [{'type': 'text', 'text': 'intermediate'}], 'stopReason': 'toolUse'}
    monkeypatch.setattr(pi, '_read_event', AsyncMock(side_effect=[
        {'type': 'turn_end', 'message': tool}, {'type': 'turn_end', 'message': first},
        {'type': 'turn_end', 'message': second}, {'type': 'agent_end', 'messages': [tool, first, second]}]))
    try:
        result = await pi.send_message_multimodal('hello')
        assert result['text'] == 'second'
        assert [item['text'] for item in result['prior_responses']] == ['first']
    finally:
        pi.reset_state()


@pytest.mark.asyncio
async def test_inspection_flag_clears_on_cancel(monkeypatch):
    import asyncio
    pi.reset_state()
    monkeypatch.setattr(pi, 'is_pi_running', lambda: True)
    monkeypatch.setattr(pi, '_select_idle_chat', AsyncMock(side_effect=asyncio.CancelledError()))
    try:
        with pytest.raises(asyncio.CancelledError):
            await pi.inspect_classic_model()
        assert not pi._state.model_inspecting and not pi._state.request_lock.locked()
    finally:
        pi.reset_state()
