import importlib
from unittest.mock import AsyncMock
from aiohttp import web
from aiohttp.test_utils import TestClient, TestServer
import pytest

from vibes.routes import pi_tools
from vibes.agent_attachments import pi_token


@pytest.mark.asyncio
async def test_pi_messages_tool_uses_active_session_scope(db, aiohttp_client, monkeypatch):
    from vibes.sessions import SessionStore
    other = await SessionStore(db).create('Other')
    current_id = await db.create_interaction({'type': 'user_message', 'content': 'current secret', 'session_id': 'default'})
    other_id = await db.create_interaction({'type': 'user_message', 'content': 'other secret', 'session_id': other['id']})
    pi = importlib.import_module('vibes.pi_client')
    pi._state.session_selector.active = 'default'
    pi._state.session_selector.uncertain = False
    monkeypatch.setattr(pi_tools, 'get_db', AsyncMock(return_value=db))
    app = web.Application()
    pi_tools.setup_routes(app)
    client = await aiohttp_client(app)
    response = await client.post('/internal/pi-tools/messages', headers={'Authorization': 'Bearer ' + pi_token('default')}, json={'action': 'get', 'row_ids': [current_id, other_id]})
    assert response.status == 200
    result = await response.json()
    assert [item['row_id'] for item in result['messages']] == [current_id]
    assert result['missing_row_ids'] == [other_id]
    window = await client.post('/internal/pi-tools/messages', headers={'Authorization': 'Bearer ' + pi_token('default')}, json={
        'action': 'get', 'row_ids': [current_id], 'context_before': 1, 'context_after': 1,
    })
    assert window.status == 200
    assert all(item['row_id'] != other_id for item in (await window.json())['messages'])


@pytest.mark.asyncio
async def test_pi_messages_tool_rejects_uncertain_session(db, aiohttp_client, monkeypatch):
    pi = importlib.import_module('vibes.pi_client')
    pi._state.session_selector.active = 'default'
    pi._state.session_selector.uncertain = True
    monkeypatch.setattr(pi_tools, 'get_db', AsyncMock(return_value=db))
    app = web.Application()
    pi_tools.setup_routes(app)
    client = await aiohttp_client(app)
    assert (await client.post('/internal/pi-tools/messages', headers={'Authorization': 'Bearer ' + pi_token('default')}, json={'action': 'get', 'row_ids': [1]})).status == 409


@pytest.mark.asyncio
async def test_named_pi_token_cannot_read_other_chat(db, aiohttp_client, monkeypatch):
    from vibes import pi_client
    from vibes.sessions import SessionStore
    other = await SessionStore(db).create('Named')
    public = await db.create_interaction({'content': 'default secret'})
    private = await db.create_interaction({'content': 'named secret', 'session_id': other['id']})
    owner = pi_client._runtimes.get(other['id'])
    owner.session_selector.active = other['id']
    owner.session_selector.uncertain = False
    pi_client._runtimes.get('default').session_selector.active = 'default'
    monkeypatch.setattr(pi_tools, 'get_db', AsyncMock(return_value=db))
    app = web.Application()
    pi_tools.setup_routes(app)
    client = await aiohttp_client(app)
    payload = {'action': 'get', 'row_ids': [public, private]}
    assert (await client.post('/internal/pi-tools/messages', json=payload)).status == 403
    response = await client.post('/internal/pi-tools/messages', json=payload,
                                 headers={'Authorization': 'Bearer ' + pi_token(other['id'])})
    assert response.status == 200
    result = await response.json()
    assert [row['row_id'] for row in result['messages']] == [private]
    assert result['missing_row_ids'] == [public]
    assert (await client.post('/internal/pi-tools/messages', json=payload,
            headers={'Authorization': 'Bearer ' + pi_token(other['id']), 'Origin': 'http://localhost'})).status == 403

@pytest.mark.asyncio
@pytest.mark.parametrize('trusted', [True, False, None])
async def test_explicit_cross_chat_requires_trusted_application_policy(db, monkeypatch, trusted):
    from vibes import agent_attachments as attachments, pi_client
    from vibes.sessions import SessionStore
    monkeypatch.setattr(pi_tools, 'get_db', AsyncMock(return_value=db))
    current = await db.create_interaction({'type': 'user_message', 'content': 'needle current'})
    foreign = await SessionStore(db).create('foreign')
    other = await db.create_interaction({'type': 'user_message', 'content': 'needle other', 'session_id': foreign['id']})
    token = attachments.pi_token('default')
    owner = pi_client._runtimes.get('default')
    owner.session_selector.active = 'default'
    owner.session_selector.uncertain = False
    @web.middleware
    async def policy(request, handler):
        if trusted is not None:
            request['vibes.auth_configured'] = not trusted
        return await handler(request)
    app = web.Application(middlewares=[policy])
    pi_tools.setup_routes(app)
    async with TestClient(TestServer(app)) as client:
        headers = {'Authorization': 'Bearer ' + token}
        for selector in ['*', 'gi:' + foreign['id']]:
            response = await client.post('/internal/pi-tools/messages', headers=headers,
                json={'action': 'search', 'query': 'needle', 'chat_jid': selector})
            if trusted:
                assert response.status == 200
                expected = {current, other} if selector == '*' else {other}
                assert {row['row_id'] for row in (await response.json())['messages']} == expected
            else:
                assert response.status == 403
        own = await client.post('/internal/pi-tools/messages', headers=headers,
            json={'action': 'search', 'query': 'needle', 'chat_jid': 'gi:default'})
        assert own.status == 200 and [row['row_id'] for row in (await own.json())['messages']] == [current]
        for selector in ['all', '', 1, {}, 'gi:']:
            invalid = await client.post('/internal/pi-tools/messages', headers=headers,
                json={'action': 'search', 'query': 'needle', 'chat_jid': selector})
            assert invalid.status == 400
        claimed = await client.post('/internal/pi-tools/messages', headers=headers,
            json={'action': 'search', 'query': 'needle', 'workspace_access': True})
        assert claimed.status == 400
        origin = await client.post('/internal/pi-tools/messages', headers={**headers, 'Origin': 'http://localhost'},
            json={'action': 'search', 'query': 'needle', 'chat_jid': '*'})
        assert origin.status == 403
