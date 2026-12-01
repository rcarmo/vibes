import { html, useCallback, useEffect, useRef, useState } from '../vendor/preact-htm.js';

export function PlanSidebar({ sessionId, visible, onClose, onSubmit }) {
    const [markdown, setMarkdown] = useState('');
    const [saved, setSaved] = useState('');
    const [revision, setRevision] = useState(1);
    const [saving, setSaving] = useState(false);
    const [loaded, setLoaded] = useState(false);
    const editorRef = useRef(null);
    const dirty = markdown !== saved;
    const url = `/agent/plan?session_id=${encodeURIComponent(sessionId)}`;

    const load = useCallback(async () => {
        const response = await fetch(url);
        if (!response.ok) throw new Error('Failed to load plan');
        const data = await response.json();
        setMarkdown(String(data?.markdown || ''));
        setSaved(String(data?.markdown || ''));
        setRevision(Number(data?.revision) || 1);
        setLoaded(true);
    }, [url]);

    useEffect(() => { setLoaded(false); if (visible) load().catch(() => {}); }, [load, visible]);
    useEffect(() => {
        const editor = editorRef.current;
        if (editor && document.activeElement !== editor && editor.innerText !== markdown) editor.innerText = markdown;
    }, [markdown, visible]);
    useEffect(() => {
        if (!visible || dirty) return;
        const timer = setInterval(() => load().catch(() => {}), 2500);
        return () => clearInterval(timer);
    }, [dirty, load, visible]);

    const save = async () => {
        setSaving(true);
        try {
            const requestId = globalThis.crypto?.randomUUID?.() || `plan-${Date.now()}-${Math.random()}`;
            const response = await fetch(url, { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ markdown, expected_revision: revision, request_id: requestId }) });
            const data = await response.json();
            if (response.status === 409 && data?.code === 'revision_conflict') {
                setLoaded(false);
                setMarkdown(String(data?.plan?.markdown || ''));
                setSaved(String(data?.plan?.markdown || ''));
                setRevision(Number(data?.plan?.revision) || revision);
                setLoaded(true);
                throw new Error('Plan changed elsewhere. Refresh and retry.');
            }
            if (!response.ok) throw new Error(data?.error || 'Failed to save plan');
            setSaved(markdown);
            setRevision(Number(data?.revision) || revision + 1);
        } finally { setSaving(false); }
    };

    const completed = (markdown.match(/^- \[x\]/gmi) || []).length;
    const total = (markdown.match(/^- \[(?: |x|-)\]/gmi) || []).length;
    if (!visible) return null;
    return html`
        <aside class="plan-sidebar" aria-label="Plan sidebar">
            <header>
                <div><strong>Plan</strong><span>${completed}/${total}</span></div>
                <button type="button" aria-label="Close plan" onClick=${onClose}>×</button>
            </header>
            <section role="region" aria-label="Checklist editor">
                ${loaded && html`<div ref=${editorRef} role="textbox" contentEditable="true" onInput=${(event) => setMarkdown(event.currentTarget.innerText)}>${markdown}</div>`}
            </section>
            <footer>
                <button type="button" onClick=${() => load().catch(() => {})}>Refresh</button>
                <button type="button" disabled=${!dirty || saving} onClick=${save}>Save</button>
                <button type="button" disabled=${saving} onClick=${async () => { await save(); await onSubmit?.(markdown); }}>Submit to model</button>
            </footer>
        </aside>
    `;
}
