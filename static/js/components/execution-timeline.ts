import { html, useCallback, useEffect, useMemo, useRef, useState } from '../vendor/preact-htm.js';
import { projectExecutionTurns, type ExecutionEvent, type TimingTurn } from '../features/execution/execution-model.ts';

// Adapted from rcarmo/ms-durable static/index.html at 016e8633e46ccb8201dd891c97f10e9d2de23eaf.
// Copyright (c) 2026 Rui Carmo. MIT; see static/js/features/execution/MS-DURABLE.LICENSE.
const ZOOMS = [6.25, 12.5, 25, 50, 100, 200];
const ROW = 28;
const HEAD = 24;
const svg = (tag: string, attrs: Record<string, unknown> = {}) => {
    const element = document.createElementNS('http://www.w3.org/2000/svg', tag);
    for (const [key, value] of Object.entries(attrs)) element.setAttribute(key, String(value));
    return element;
};
const finite = (value: unknown): value is number => typeof value === 'number' && Number.isFinite(value);
const duration = (seconds: number) => seconds < 1 ? `${Math.round(seconds * 1000)}ms` : `${seconds.toFixed(seconds < 10 ? 1 : 0)}s`;

export function timingIntervals(turn: TimingTurn, pxPerSecond = 25) {
    const start = turn.start;
    if (!finite(start)) return { width: 80, rows: [] as any[] };
    const end = finite(turn.end) ? turn.end : start;
    const span = Math.max(end - start, 0.12);
    const width = Math.max(80, Math.ceil(span * pxPerSecond) + 20);
    const rows = [
        ...turn.tools.map((tool) => ({ id: tool.id, name: tool.name, start: tool.start, end: tool.end, failed: tool.success === false })),
    ];
    return { width, rows };
}

export function ExecutionTimingChart({ turn, px = 25 }: { turn: TimingTurn; px?: number }) {
    const root = useRef(null);
    useEffect(() => {
        if (!root.current) return;
        const host = root.current;
        const model = timingIntervals(turn, px);
        if (!model.width || model.rows.length === 0) return;
        const height = HEAD + model.rows.length * ROW;
        const canvas = svg('svg', { viewBox: `0 0 ${model.width} ${height}`, width: String(model.width), height: String(height) });
        canvas.setAttribute('role', 'group');
        canvas.setAttribute('aria-label', `Timing chart for ${turn.id}`);
        const start = turn.start || 0;
        model.rows.forEach((row, index) => {
            const y = HEAD + index * ROW;
            const label = svg('text', { x: '4', y: String(y - 7), class: 'execution-timing-label' });
            label.textContent = row.name;
            canvas.append(label);
            if (finite(row.start)) {
                const x = 10 + (row.start - start) * px;
                const right = finite(row.end) ? 10 + (row.end - start) * px : x;
                const width = Math.max(3, right - x);
                const bar = svg('rect', { x: String(x), y: String(y), width: String(width), height: '10', rx: '2', class: row.failed ? 'execution-timing-bar failed' : 'execution-timing-bar' });
                bar.setAttribute('tabindex', '0');
                bar.setAttribute('aria-label', `${row.name}, ${finite(row.end) && finite(row.start) ? duration(row.end - row.start) : 'duration unknown'}`);
                canvas.append(bar);
            }
        });
        host.replaceChildren(canvas);
    }, [px, turn]);
    return html`<div ref=${root} class="execution-timing-svg" />`;
}

export function ExecutionTimeline({ sessionId, turnId, threadId, onClose }) {
    const [events, setEvents] = useState([] as ExecutionEvent[]);
    const [after, setAfter] = useState(0);
    const [more, setMore] = useState(false);
    const [loading, setLoading] = useState(false);
    const [error, setError] = useState('');
    const [zoom, setZoom] = useState(25);
    const requestRef = useRef(0);
    const afterRef = useRef(0);
    afterRef.current = after;

    const load = useCallback(async (cursor = 0, append = false) => {
        const request = ++requestRef.current;
        setLoading(true);
        const query = new URLSearchParams({ after: String(cursor), limit: '100' });
        if (turnId) query.set('turn_id', turnId);
        if (threadId) query.set('thread_id', String(threadId));
        try {
            const response = await fetch(`/api/sessions/${encodeURIComponent(sessionId)}/execution?${query}`);
            const page = await response.json();
            if (!response.ok) throw new Error(page?.error || 'Failed to load execution trace');
            if (request !== requestRef.current) return;
            setEvents((current) => append ? [...current, ...(page.events || [])].filter((event, index, all) => all.findIndex((other) => other.sequence === event.sequence) === index) : (page.events || []));
            setAfter(Number(page.next_after) || cursor);
            setMore(Boolean(page.has_more));
            setError('');
        } catch (caught) {
            if (request === requestRef.current) setError(caught instanceof Error ? caught.message : 'Failed to load execution trace');
        } finally {
            if (request === requestRef.current) setLoading(false);
        }
    }, [sessionId, threadId, turnId]);

    useEffect(() => {
        afterRef.current = 0;
        setEvents([]); setAfter(0); void load(0, false);
        const refresh = (event: Event) => {
            const detail = (event as CustomEvent)?.detail;
            if (!detail || detail.turn_id === turnId) void load(afterRef.current, true);
        };
        window.addEventListener('vibes:execution-updated', refresh);
        return () => { requestRef.current++; window.removeEventListener('vibes:execution-updated', refresh); };
    }, [load, turnId]);
    const turns = useMemo(() => projectExecutionTurns(events), [events]);
    return html`
        <section class="execution-timeline" role="dialog" aria-label="Execution timeline">
            <header>
                <div><strong>Execution</strong><span>${events.length} committed event${events.length === 1 ? '' : 's'}</span></div>
                <div><button type="button" onClick=${() => setZoom((value) => ZOOMS[Math.max(0, ZOOMS.indexOf(value) - 1)])} aria-label="Zoom out">−</button><span>${zoom} px/s</span><button type="button" onClick=${() => setZoom((value) => ZOOMS[Math.min(ZOOMS.length - 1, ZOOMS.indexOf(value) + 1)])} aria-label="Zoom in">+</button><button type="button" onClick=${onClose} aria-label="Close execution">×</button></div>
            </header>
            ${error && html`<p class="execution-error" role="alert">${error}</p>`}
            <div class="execution-scroll">
                ${turns.map((turn) => html`<article class="execution-turn"><h3>${turn.id}<small>${turn.status}</small></h3><${ExecutionTimingChart} turn=${turn} px=${zoom} /><ol class="execution-events">${events.filter((event) => `${event.thread_id}:${event.backend_generation}:${event.turn_id}` === turn.id).map((event) => html`<li><span>${event.sequence}</span><strong>${event.details?.title || event.details?.type || event.type}</strong><time>${event.at}</time></li>`)}</ol></article>`)}
                ${!loading && events.length === 0 && html`<p class="execution-empty">No committed execution events for this turn.</p>`}
                ${more && html`<button type="button" class="execution-more" disabled=${loading} onClick=${() => load(after, true)}>Load more</button>`}
            </div>
        </section>
    `;
}
