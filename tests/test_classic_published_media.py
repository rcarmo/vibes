"""Classic bare read links require unambiguous durable timeline publication."""
from unittest.mock import AsyncMock

import pytest
from aiohttp import web
from aiohttp.test_utils import TestClient, TestServer

from vibes.routes import classic_media
from vibes.sessions import SessionStore


@pytest.mark.asyncio
async def test_bare_media_link_only_for_published_owner(db, monkeypatch):
    monkeypatch.setattr(classic_media, 'get_db', AsyncMock(return_value=db))
    store = SessionStore(db)
    other = await store.create('other')
    media_id = await db.create_media('notes.txt', 'text/plain', b'owned', metadata={'session_id': 'default'})
    app = web.Application()
    classic_media.setup_routes(app)
    async with TestClient(TestServer(app)) as client:
        assert (await client.get(f'/api/media/{media_id}/raw')).status == 400
        ref = await db.create_interaction({'type': 'user_message', 'content': 'file', 'media_ids': [media_id]})
        raw = await client.get(f'/api/media/{media_id}/raw')
        assert raw.status == 200 and await raw.read() == b'owned'
        assert raw.headers['Cache-Control'] == 'no-store'
        assert 'sandbox' in raw.headers['Content-Security-Policy']
        assert (await client.get(f'/api/media/{media_id}/raw?session_id={other["id"]}')).status == 404
        assert (await client.get(f'/api/media/{media_id}?unknown=1')).status == 400
        foreign = await db.create_interaction({'type': 'user_message', 'content': 'foreign', 'session_id': other['id'], 'media_ids': [media_id]})
        assert (await client.get(f'/api/media/{media_id}/raw')).status == 400
        await db.delete_interactions([foreign])
        assert (await client.get(f'/api/media/{media_id}/raw')).status == 200
        await db.delete_interactions([ref])
        assert (await client.get(f'/api/media/{media_id}/raw')).status == 400
        await db.create_interaction({'type': 'system', 'kind': 'tool_result', 'content': 'hidden', 'media_ids': [media_id]})
        assert (await client.get(f'/api/media/{media_id}/raw')).status == 400
