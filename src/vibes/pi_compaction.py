"""Durable Pi compaction admission; native stream stays reserved through abort."""

import asyncio
import json
import time
from datetime import datetime, timezone
from uuid import uuid4

from aiohttp import web

from .compaction import Compactions, CompactionError
from . import pi_client as pi

KEY = web.AppKey('vibes.pi_compaction', object)


class PiCompactions(Compactions):
    @staticmethod
    def identity(session_id):
        state = pi._runtimes.existing(session_id)
        if state is None or state.agent_proc is None or state.agent_proc.returncode is not None:
            return None
        selector = state.session_selector
        if selector.active != session_id or selector.uncertain or session_id not in selector.paths:
            return None
        return state, state.agent_proc, state.agent_writer, selector.paths[session_id]

    @classmethod
    def same(cls, session_id, owner):
        current = cls.identity(session_id)
        return current is not None and all(a is b for a, b in zip(current[:3], owner[:3])) and current[3] == owner[3]

    async def capability(self, db, session_id):
        owner = self.identity(session_id)
        unavailable = {'session_id': session_id, 'available': False, 'token': None,
                       'reason': 'Pi conversation unavailable or busy'}
        if self.closing or owner is None or (owner[0].request_lock.locked() and not owner[0].model_inspecting) or await self._blocked(db, session_id):
            return unavailable
        async with db._connection.execute("SELECT 1 FROM active_turns t JOIN interactions i ON i.id=t.thread_id WHERE COALESCE(json_extract(i.data,'$.session_id'),'default')=? LIMIT 1", (session_id,)) as cursor:
            if await cursor.fetchone():
                return unavailable
        version = await self._version(db, session_id)
        if not version[1] or version[1][1] or not self.same(session_id, owner):
            return unavailable
        now = time.monotonic()
        self.offers = {key: offer for key, offer in self.offers.items() if offer[0] > now}
        for token, offer in self.offers.items():
            if offer[1] == session_id and offer[3] == version and self.same(session_id, offer[2]):
                return {'session_id': session_id, 'available': True, 'token': token}
        if len(self.offers) >= 128:
            return unavailable
        token = uuid4().hex
        self.offers[token] = (now + 30, session_id, owner, version)
        return {'session_id': session_id, 'available': True, 'token': token}

    async def admit(self, db, session_id, token):
        task = asyncio.current_task()
        self.admissions.add(task)
        locked_owner = None
        acquired = False
        try:
            offer = self.offers.get(token)
            if offer and offer[1] == session_id and self.same(session_id, offer[2]):
                locked_owner = offer[2]
                if locked_owner[0].request_lock.locked() and not locked_owner[0].model_inspecting:
                    raise CompactionError('Native owner active')
                await asyncio.wait_for(locked_owner[0].request_lock.acquire(), 5)
                acquired = True
            async with db.transaction() as connection:
                async with connection.execute('SELECT turn_id,state FROM compaction_operations WHERE token=? AND session_id=?', (token, session_id)) as cursor:
                    previous = await cursor.fetchone()
                if previous:
                    return {**dict(previous), 'recovered': True}
                offer = self.offers.get(token)
                if self.closing or not offer or offer[0] <= time.monotonic() or offer[1] != session_id:
                    raise CompactionError('Compaction snapshot expired')
                owner = offer[2]
                if not self.same(session_id, owner) or locked_owner is not owner or await self._blocked(db, session_id):
                    raise CompactionError('Native owner unavailable')
                try:
                    if offer[3] != await self._version(db, session_id) or not self.same(session_id, owner):
                        raise CompactionError('Conversation changed')
                    async with connection.execute("SELECT 1 FROM active_turns t JOIN interactions i ON i.id=t.thread_id WHERE COALESCE(json_extract(i.data,'$.session_id'),'default')=? LIMIT 1", (session_id,)) as cursor:
                        if await cursor.fetchone():
                            raise CompactionError('Conversation is active')
                    turn_id = 'compact-' + uuid4().hex
                    await connection.execute("INSERT INTO compaction_operations(token,session_id,turn_id,state) VALUES(?,?,?,'pending')", (token, session_id, turn_id))
                except BaseException:
                    raise
            self.offers.pop(token, None)
            self.owners[turn_id] = (session_id, owner)
            self.tasks[turn_id] = asyncio.create_task(self.run(db, session_id, token, turn_id, owner))
            locked_owner = None  # retained worker owns the reservation now
            return {'turn_id': turn_id, 'state': 'pending', 'recovered': False}
        finally:
            if acquired and locked_owner is not None:
                locked_owner[0].request_lock.release()
            self.admissions.discard(task)

    async def activity(self, db, session_id):
        async with db._connection.execute("SELECT turn_id,state,created_at,result FROM compaction_operations WHERE session_id=? ORDER BY rowid DESC LIMIT 1", (session_id,)) as cursor:
            row = await cursor.fetchone()
        if not row:
            return None
        active = row['state'] in {'pending', 'running', 'cancelling'}
        timestamp = str(row['created_at']).replace(' ', 'T') + 'Z'
        if not active:
            if row['state'] not in {'failed', 'uncertain'}:
                return None
            age = (datetime.now(timezone.utc) - datetime.fromisoformat(timestamp.replace('Z', '+00:00'))).total_seconds()
            if age > 10:
                return None
            async with db._connection.execute("SELECT 1 FROM active_turns t JOIN interactions i ON i.id=t.thread_id WHERE COALESCE(json_extract(i.data,'$.session_id'),'default')=? LIMIT 1", (session_id,)) as cursor:
                if await cursor.fetchone():
                    return None
        event = 'compaction.failed' if row['state'] in {'failed', 'uncertain'} else 'compaction.completed'
        return {'session_id': session_id, 'source_session_id': session_id, 'turn_id': row['turn_id'],
                'status': 'cancelling' if row['state'] == 'cancelling' else 'running' if active else 'idle',
                'compaction': {'turn_id': row['turn_id'], 'active': active, 'timestamp': timestamp,
                               'event_type': 'compaction.started' if active else event}}

    async def emit(self, session_id, event, turn_id):
        from .routes.sse import broadcast_session_event
        await broadcast_session_event(event, {'turn_id': turn_id, 'timestamp': datetime.now(timezone.utc).isoformat()}, session_id)

    async def terminal_post(self, db, session_id, turn_id, text):
        from .routes.sse import broadcast_session_event
        row_id = await db.create_interaction({'type': 'agent_response', 'content': text,
            'session_id': session_id, 'turn_id': turn_id, 'agent_id': 'default'})
        await broadcast_session_event('agent_response', await db.get_interaction(row_id), session_id)

    async def run(self, db, session_id, token, turn_id, owner):
        attempted = False
        outcome = None
        try:
            await self._state(db, token, 'running')
            if self.closing or not self.same(session_id, owner):
                raise CompactionError('Native identity replaced')
            await self.emit(session_id, 'compaction_started', turn_id)
            with pi._runtimes.bind(session_id):
                attempted = True
                outcome = await pi.compact_owned(turn_id, owner, lambda: self.same(session_id, owner),
                                                 lambda: turn_id in self.cancellations)
            if outcome.get('aborted'):
                await self._state(db, token, 'failed', {'aborted': True})
                await self.terminal_post(db, session_id, turn_id, 'Compaction cancelled; context retained.')
                await self.emit(session_id, 'compaction_cancelled', turn_id)
            elif not await self._state(db, token, 'completed', {**outcome, 'native_session_file': owner[3]}):
                raise CompactionError('Cancellation won completion')
            else:
                await self.terminal_post(db, session_id, turn_id, 'Compaction complete.')
                await self.emit(session_id, 'compaction_completed', turn_id)
        except BaseException as exc:
            import logging
            logging.getLogger(__name__).warning('Pi compaction %s ended without readback: %s', turn_id, type(exc).__name__)
            if attempted:
                owner[0].session_selector.uncertain = True
            task = asyncio.create_task(self._state(db, token, 'uncertain' if attempted else 'failed'))
            try:
                await asyncio.shield(task)
            except asyncio.CancelledError:
                await asyncio.shield(task)
            await self.emit(session_id, 'compaction_failed', turn_id)
        finally:
            self.tasks.pop(turn_id, None)
            self.owners.pop(turn_id, None)
            self.cancellations.pop(turn_id, None)
            owner[0].request_lock.release()

    async def cancel(self, db, session_id, turn_id):
        captured = self.owners.get(turn_id)
        if captured is None or captured[0] != session_id or not self.same(session_id, captured[1]):
            raise CompactionError('No matching compaction owner')
        if turn_id in self.cancellations:
            return {'status': 'cancelling', 'turn_id': turn_id}
        async with db.transaction() as connection:
            cursor = await connection.execute("UPDATE compaction_operations SET state='cancelling' WHERE turn_id=? AND session_id=? AND state='running'", (turn_id, session_id))
            if cursor.rowcount != 1:
                raise CompactionError('Compaction has not started')
        if not self.same(session_id, captured[1]):
            raise CompactionError('Native identity replaced')
        # No await between identity validation and the captured writer's abort.
        writer = captured[1][2]
        self.cancellations[turn_id] = True
        try:
            writer.write((json.dumps({'id': 'abort-' + turn_id, 'type': 'abort'}) + '\n').encode())
        except BaseException:
            captured[1][0].session_selector.uncertain = True
            raise
        return {'status': 'cancelling', 'turn_id': turn_id}

    async def close(self, db):
        self.closing = True
        self.offers.clear()
        await asyncio.gather(*list(self.admissions), return_exceptions=True)
        for turn_id, (session_id, _) in list(self.owners.items()):
            try:
                await self.cancel(db, session_id, turn_id)
            except Exception:
                pass
        pending = list(self.tasks.values())
        if pending:
            _, remaining = await asyncio.wait(pending, timeout=1)
            for task in remaining:
                task.cancel()
            await asyncio.gather(*pending, return_exceptions=True)
