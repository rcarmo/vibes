import { html, useCallback, useEffect, useRef, useState } from '../vendor/preact-htm.js';
import { request } from '../api.ts';

type Session = {
    id: string;
    title?: string;
    name?: string;
    archived?: boolean;
    pinned?: boolean;
    running?: boolean;
};

type Props = { sessionId: string };

export function SessionPicker({ sessionId }: Props) {
    const touchStart = useRef({ x: 0, y: 0, active: false });
    const [open, setOpen] = useState(false);
    const [sessions, setSessions] = useState([] as Session[]);
    const [query, setQuery] = useState('');
    const [highlight, setHighlight] = useState(0);
    const [busy, setBusy] = useState(false);
    const [error, setError] = useState('');
    const root = useRef(null) as { current: HTMLDivElement | null };
    const search = useRef(null) as { current: HTMLInputElement | null };
    const current = sessions.find((session) => session.id === sessionId);
    const currentTitle = current?.title || current?.name || (sessionId === 'default' ? 'Default' : sessionId);

    const load = useCallback(async () => {
        const payload = await request<{ sessions?: Session[] }>('/api/sessions?include_archived=true');
        setSessions(Array.isArray(payload.sessions) ? payload.sessions : []);
    }, []);

    const close = useCallback(() => {
        setOpen(false);
        setQuery('');
        setHighlight(0);
        setError('');
        requestAnimationFrame(() => (root.current?.querySelector('[data-session-trigger]') as HTMLButtonElement | null)?.focus());
    }, []);

    useEffect(() => {
        load().catch(() => {});
    }, [load]);

    useEffect(() => {
        if (!open) return;
        setError('');
        load().catch((failure) => setError(failure instanceof Error ? failure.message : String(failure)));
        requestAnimationFrame(() => search.current?.focus());
    }, [open, load]);

    const filtered = sessions.filter((session) => {
        const value = `${session.id} ${session.title || ''} ${session.name || ''}`.toLocaleLowerCase();
        return !query || value.includes(query.toLocaleLowerCase());
    });
    const ordered = [...filtered].sort((a, b) => {
        if (a.id === sessionId) return -1;
        if (b.id === sessionId) return 1;
        if (Boolean(a.pinned) !== Boolean(b.pinned)) return a.pinned ? -1 : 1;
        return (a.title || a.name || a.id).localeCompare(b.title || b.name || b.id);
    });

    useEffect(() => {
        setHighlight((value) => Math.min(value, Math.max(0, ordered.length - 1)));
    }, [ordered.length]);
    const mutate = useCallback(async (session: Session, action: 'pin' | 'archive' | 'restore') => {
        setBusy(true);
        setError('');
        try {
            const body = action === 'pin' ? { action, pinned: !session.pinned } : { action };
            await request(`/api/sessions/${encodeURIComponent(session.id)}`, { method: 'PATCH', body: JSON.stringify(body) });
            await load();
            return true;
        } catch (failure) {
            setError(failure instanceof Error ? failure.message : String(failure));
            return false;
        } finally {
            setBusy(false);
        }
    }, [load]);

    const navigate = useCallback(async (session: Session) => {
        if (busy) return;
        if (session.archived && !(await mutate(session, 'restore'))) return;
        window.dispatchEvent(new CustomEvent('vibes:session-navigating', { detail: { session } }));
        setOpen(false);
        return;
    }, [busy, mutate]);

    const archiveCurrent = async () => {
        if (!current || busy) return;
        if (!window.confirm(`Archive ${current.title || current.name || current.id}?`)) return;
        if (await mutate(current, 'archive')) {
            const fallback = sessions.find((session) => session.id !== current.id && !session.archived) || sessions.find((session) => session.id === 'default');
            if (fallback) await navigate(fallback);
        }
    };

    const createSession = async () => {
        const title = window.prompt('Session name');
        if (!title?.trim()) return;
        setBusy(true);
        setError('');
        try {
            const result = await request<{ session: Session }>('/api/sessions', {
                method: 'POST', body: JSON.stringify({ title: title.trim(), agent_id: 'web' }),
            });
            await navigate(result.session);
        } catch (failure) {
            setError(failure instanceof Error ? failure.message : String(failure));
            setBusy(false);
        }
    };

    const keydown = (event: KeyboardEvent) => {
        if ((event.target as HTMLElement | null)?.closest('[data-session-trigger]')) return;
        if (event.key === 'Escape') { event.preventDefault(); close(); return; }
        if (event.key === 'ArrowDown') { event.preventDefault(); setHighlight((value) => (value + 1) % Math.max(1, ordered.length)); }
        if (event.key === 'ArrowUp') { event.preventDefault(); setHighlight((value) => (value - 1 + ordered.length) % Math.max(1, ordered.length)); }
        if (event.key === 'Enter' && ordered[highlight]) {
            event.preventDefault();
            void navigate(ordered[highlight]);
        }
    };

    useEffect(() => {
        let movedX = 0;
        const onStart = (event: TouchEvent) => {
            const target = event.target as HTMLElement | null;
            if (!target?.closest('.timeline')) return;
            if (target.closest('button,input,textarea,select,a,[role="listbox"],[role="menu"]')) return;
            const touch = event.touches[0] || event.changedTouches[0];
            if (!touch) return;
            touchStart.current = { x: touch.clientX, y: touch.clientY, active: true };
            movedX = touch.clientX;
        };
        const onMove = (event: TouchEvent) => {
            if (!touchStart.current.active) return;
            const touch = event.changedTouches[0] || event.touches[0];
            if (touch) movedX = touch.clientX;
        };
        const onEnd = (event: TouchEvent) => {
            if (!touchStart.current.active) return;
            touchStart.current.active = false;
            const touch = event.changedTouches[0] || event.touches[0];
            if (!touch) return;
            const dx = movedX - touchStart.current.x;
            const dy = touch.clientY - touchStart.current.y;
            if (Math.abs(dx) < 80 || Math.abs(dx) < Math.abs(dy) * 1.5) return;
            const eligible = sessions.filter((session) => !session.archived).sort((a, b) => (a.title || a.name || a.id).localeCompare(b.title || b.name || b.id));
            const index = eligible.findIndex((session) => session.id === sessionId);
            const direction = dx < 0 ? 1 : -1;
            const next = index >= 0 ? eligible[(index + direction + eligible.length) % eligible.length] : undefined;
            if (next && next.id !== sessionId) void navigate(next);
        };
        document.addEventListener('touchstart', onStart, { passive: true, capture: true });
        document.addEventListener('touchmove', onMove, { passive: true, capture: true });
        document.addEventListener('touchend', onEnd, { passive: true, capture: true });
        return () => { document.removeEventListener('touchstart', onStart, true); document.removeEventListener('touchmove', onMove, true); document.removeEventListener('touchend', onEnd, true); };
    }, [sessions, sessionId, navigate]);

    return html`<div class="session-picker-host" ref=${root} onKeyDown=${keydown}>
        <button data-session-trigger aria-haspopup="listbox" aria-expanded=${open}
            aria-label=${`Manage sessions: ${currentTitle}`} onClick=${() => setOpen((value) => !value)}>
            ${currentTitle}
        </button>
        ${open && html`<div class="session-picker-popover">
            <div class="session-picker-toolbar">
                <input ref=${search} type="search" aria-label="Search sessions" value=${query}
                    aria-controls="vibes-session-list" onInput=${(event: Event) => { setQuery((event.target as HTMLInputElement).value); setHighlight(0); }} />
                <button onClick=${createSession} disabled=${busy}>New session</button>
            </div>
            ${error && html`<p role="alert" class="session-picker-error">${error}</p>`}
            <div id="vibes-session-list" role="listbox" aria-label="Sessions" aria-busy=${busy} class="session-picker-list">
                ${ordered.map((session, index) => html`<div role="option" aria-selected=${index === highlight}
                    tabindex=${index === highlight ? 0 : -1}
                    class="session-picker-entry ${index === highlight ? 'picker-highlight' : ''} ${session.archived ? 'archived' : ''}"
                    onMouseEnter=${() => setHighlight(index)} onClick=${() => void navigate(session)}
                    aria-label=${`${session.id} ${session.title || session.name || ''}${session.id === sessionId ? ' current' : ''}${session.archived ? ' archived' : ''}`}>
                    <span class="session-picker-title">${session.title || session.name || session.id}${session.archived ? ' · archived' : ''}</span>
                    ${!session.archived && html`<button aria-label=${`${session.pinned ? 'Unpin' : 'Pin'} ${session.title || session.name || session.id}`}
                        disabled=${busy} onClick=${(event: MouseEvent) => { event.stopPropagation(); void mutate(session, 'pin'); }}>${session.pinned ? 'Unpin' : 'Pin'}</button>`}
                </div>`)}
            </div>
            ${current && current.id !== 'default' && html`<div class="session-picker-footer">
                <button aria-label="Archive current session" disabled=${busy || current.running} onClick=${archiveCurrent}>Archive current</button>
            </div>`}
        </div>`}
    </div>`;
}
