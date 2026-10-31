"""Native Pi compaction ownership, durable no-replay and stream settlement."""

import asyncio
from types import SimpleNamespace
from unittest.mock import AsyncMock, Mock

import pytest

from vibes import pi_client as pi
from vibes.pi_compaction import PiCompactions
from vibes.compaction import CompactionError


def native(monkeypatch):
    pi.reset_state()
    state = pi._runtimes.get('default')
    state.agent_proc = SimpleNamespace(returncode=None)
    state.agent_writer = Mock()
    state.session_selector.active = 'default'
    state.session_selector.paths['default'] = '/native/conversation'
    monkeypatch.setattr(pi, '_send_command', AsyncMock())
    return state


@pytest.mark.asyncio
async def test_success_duplicate_recovery_and_exact_lock(db, monkeypatch):
    state = native(monkeypatch)
    manager = PiCompactions()
    manager.emit = AsyncMock()
    manager.terminal_post = AsyncMock()
    gate = asyncio.Event()
    async def compact(turn, owner, same, cancelled):
        assert state.request_lock.locked() and same()
        await gate.wait()
        return {'tokensBefore': 9000, 'estimatedTokensAfter': 1000}
    monkeypatch.setattr(pi, 'compact_owned', compact)
    try:
        offer = await manager.capability(db, 'default')
        result = await manager.admit(db, 'default', offer['token'])
        duplicate = await manager.admit(db, 'default', offer['token'])
        assert duplicate['turn_id'] == result['turn_id'] and duplicate['recovered']
        assert state.request_lock.locked()
        assert not (await manager.capability(db, 'default'))['available']
        task = manager.tasks[result['turn_id']]
        gate.set()
        await task
        assert not state.request_lock.locked()
        again = await manager.admit(db, 'default', offer['token'])
        assert again['state'] == 'completed' and again['recovered']
        manager.terminal_post.assert_awaited_once()
    finally:
        await manager.close(db)
        pi.reset_state()


@pytest.mark.asyncio
async def test_cancellation_waits_for_readback_and_owner_mismatch(db, monkeypatch):
    state = native(monkeypatch)
    manager = PiCompactions()
    manager.emit = AsyncMock()
    manager.terminal_post = AsyncMock()
    entered = asyncio.Event()
    release = asyncio.Event()
    async def compact(turn, owner, same, cancelled):
        entered.set()
        await release.wait()
        assert cancelled()
        return {'aborted': True}
    monkeypatch.setattr(pi, 'compact_owned', compact)
    try:
        offer = await manager.capability(db, 'default')
        result = await manager.admit(db, 'default', offer['token'])
        task = manager.tasks[result['turn_id']]
        await entered.wait()
        with pytest.raises(CompactionError):
            await manager.cancel(db, 'foreign', result['turn_id'])
        await manager.cancel(db, 'default', result['turn_id'])
        assert state.request_lock.locked()
        state.agent_writer.write.assert_called_once()
        release.set()
        await task
        assert not state.request_lock.locked()
        assert (await manager.admit(db, 'default', offer['token']))['state'] == 'failed'
    finally:
        await manager.close(db)
        pi.reset_state()


@pytest.mark.asyncio
async def test_recovery_never_replays_attempt(db, monkeypatch):
    native(monkeypatch)
    await db._connection.execute("INSERT INTO compaction_operations(token,session_id,turn_id,state) VALUES('old','default','compact-old','running')")
    await db._connection.commit()
    manager = PiCompactions()
    await manager.recover(db)
    result = await manager.admit(db, 'default', 'old')
    assert result['state'] == 'uncertain' and result['recovered']
    assert not (await manager.capability(db, 'default'))['available']
    assert not manager.tasks
    pi.reset_state()


@pytest.mark.asyncio
async def test_native_abort_response_must_settle_before_return(monkeypatch):
    state = native(monkeypatch)
    owner = PiCompactions.identity('default')
    await state.request_lock.acquire()
    turn = 'compact-test'
    compact_id = 'compact-' + turn
    read = AsyncMock(side_effect=[
        {'type': 'compaction_end', 'reason': 'manual', 'aborted': True},
        {'type': 'response', 'id': compact_id, 'success': False},
        {'type': 'response', 'id': 'abort-' + turn, 'success': True},
    ])
    monkeypatch.setattr(pi, '_read_event', read)
    try:
        result = await pi.compact_owned(turn, owner, lambda: True, lambda: True)
        assert result == {'aborted': True} and read.await_count == 3
    finally:
        state.request_lock.release()
        pi.reset_state()
