import { html, useCallback, useEffect, useMemo, useRef, useState } from '../vendor/preact-htm.js';
import { getAgentCommands } from '../api.ts';
import { DEFAULT_SLASH_COMMANDS, normalizeSlashCommands, type SlashCommand } from '../features/compose/slash-commands.ts';

type QuickAction = {
    key: string;
    kind: 'workspace' | 'slash';
    title: string;
    description: string;
};

type TimelineQuickActionsProps = {
    workspaceOpen?: boolean;
    onToggleWorkspace?: () => void;
    onPrefillCompose?: (command: string) => void;
    onOpenSettings?: () => void;
};

function isEditableOrInteractive(target: EventTarget | null): boolean {
    const element = target as Element | null;
    return Boolean(element?.closest?.([
        'input', 'textarea', 'select', 'button', 'a', '[contenteditable="true"]', '[role="button"]',
        '[role="menuitem"], [role="option"], [role="dialog"], [role="combobox"], [role="listbox"], .compose-box', '.settings-dialog', '.workspace-sidebar', '.workspace-explorer',
        '.editor-pane-container', '.agent-request-modal', '.attachment-preview-modal',
    ].join(', ')));
}

function score(query: string, item: QuickAction): number {
    const needle = query.toLowerCase().replace(/^[@/]+/, '').trim();
    if (!needle) return 0;
    const title = item.title.toLowerCase().replace(/^[@/]+/, '');
    if (title === needle) return 3;
    if (title.startsWith(needle)) return 2;
    if (title.includes(needle) || item.description.toLowerCase().includes(needle)) return 1;
    return -1;
}

export function TimelineQuickActions({
    workspaceOpen = false,
    onToggleWorkspace,
    onPrefillCompose,
    onOpenSettings,
}: TimelineQuickActionsProps) {
    const [open, setOpen] = useState(false);
    const [query, setQuery] = useState('');
    const [slashCommands, setSlashCommands] = useState(DEFAULT_SLASH_COMMANDS as SlashCommand[]);
    const [highlight, setHighlight] = useState(0);
    const rootRef = useRef(null);
    const inputRef = useRef(null);
    const openerRef = useRef(null);
    const typingOpenRef = useRef(false);

    useEffect(() => {
        getAgentCommands()
            .then((data) => {
                const commands = normalizeSlashCommands(data);
                if (commands.length) setSlashCommands(commands);
            })
            .catch(() => {});
    }, []);

    const items = useMemo(() => {
        const workspace: QuickAction[] = [{
            key: 'workspace:toggle',
            kind: 'workspace',
            title: 'Show workspace',
            description: 'Show the workspace sidebar',
        }];
        if (typeof onOpenSettings === 'function') {
            workspace.push({ key: 'workspace:settings', kind: 'workspace', title: 'Settings', description: 'Open settings' });
        }
        const all = [
            ...workspace,
            ...slashCommands.map((command) => ({
                key: `slash:${command.name}`,
                kind: 'slash' as const,
                title: command.name,
                description: command.description || 'Slash command',
            })),
        ];
        return all
            .filter((item) => score(query, item) >= 0)
            .sort((a, b) => score(query, b) - score(query, a));
    }, [onOpenSettings, query, slashCommands, workspaceOpen]);

    useEffect(() => {
        setHighlight((current) => items.length ? Math.min(current, items.length - 1) : -1);
    }, [items]);

    const close = useCallback(() => {
        typingOpenRef.current = false;
        setOpen(false);
        setQuery('');
        setHighlight(0);
        const opener = openerRef.current;
        requestAnimationFrame(() => opener?.isConnected && opener.focus?.({ preventScroll: true }));
    }, []);

    const run = useCallback((item: QuickAction) => {
        if (item.kind === 'workspace') {
            if (item.title === 'Settings') onOpenSettings?.();
            else onToggleWorkspace?.();
        } else {
            onPrefillCompose?.(item.title);
        }
        close();
    }, [close, onOpenSettings, onPrefillCompose, onToggleWorkspace]);

    useEffect(() => {
        const onKeyDown = (event: KeyboardEvent) => {
            if (typingOpenRef.current && event.key.length === 1 && !event.ctrlKey && !event.metaKey && !event.altKey) {
                event.preventDefault();
                setQuery((current) => current + event.key);
                return;
            }
            if (open) return;
            if (event.defaultPrevented || event.repeat || event.isComposing || event.ctrlKey || event.metaKey || event.altKey) return;
            if (event.key.length !== 1 || /\s/.test(event.key) || isEditableOrInteractive(event.target)) return;
            const target = event.target as HTMLElement | null;
            const eligible = !target || target === document.body || target === document.documentElement || Boolean(target.closest?.('.container, .timeline, .post, .agent-status-panel'));
            if (!eligible) return;
            event.preventDefault();
            openerRef.current = target === document.body || target === document.documentElement
                ? document.querySelector('.container[aria-label="Conversation"]')
                : target;
            typingOpenRef.current = true;
            setQuery(event.key);
            setHighlight(0);
            setOpen(true);
        };
        document.addEventListener('keydown', onKeyDown, true);
        return () => document.removeEventListener('keydown', onKeyDown, true);
    }, [open]);

    useEffect(() => {
        if (!open) return;
        const activeQuery = query;
        requestAnimationFrame(() => {
            if (query !== activeQuery) return;
            inputRef.current?.focus?.();
            inputRef.current?.setSelectionRange?.(query.length, query.length);
        });
        const outside = (event: PointerEvent) => {
            if (!rootRef.current?.contains(event.target)) close();
        };
        document.addEventListener('pointerdown', outside, true);
        return () => document.removeEventListener('pointerdown', outside, true);
    }, [close, open, query]);

    if (!open) return null;

    return html`
        <section class="timeline-quick-actions" ref=${rootRef} aria-label="Quick actions">
            <div class="timeline-quick-actions-head">
                <input
                    ref=${inputRef}
                    value=${query}
                    aria-label="Search slash commands and quick actions"
                    placeholder="Jump to a quick action or slash command"
                    onInput=${(event) => { setQuery(event.currentTarget.value); setHighlight(0); }}
                    onKeyDown=${(event) => {
                        if (event.key === 'Escape') { event.preventDefault(); event.stopPropagation(); close(); }
                        else if (event.key === 'ArrowDown') { event.preventDefault(); if (items.length) setHighlight((value) => (value + 1) % items.length); }
                        else if (event.key === 'ArrowUp') { event.preventDefault(); if (items.length) setHighlight((value) => (value - 1 + items.length) % items.length); }
                        else if (event.key === 'Enter' && items[highlight]) { event.preventDefault(); run(items[highlight]); }
                    }}
                />
                <button type="button" class="timeline-quick-actions-close" aria-label="Close quick actions" onClick=${close}>×</button>
            </div>
            <div class="timeline-quick-actions-list" role="listbox">
                ${items.map((item, index) => html`
                    ${index === 0 || items[index - 1].kind !== item.kind ? html`<div class="timeline-quick-actions-group">${item.kind === 'workspace' ? 'Workspace' : 'Slash commands'}</div>` : null}
                    <div key=${item.key} role="option" aria-selected=${index === highlight} class=${`timeline-quick-actions-row${index === highlight ? ' selected' : ''}`} onMouseEnter=${() => setHighlight(index)}>
                        <button type="button" aria-label=${`${item.title} ${item.kind === 'slash' ? 'Insert' : 'Run'} — ${item.description}`} onClick=${() => run(item)}>
                            <strong>${item.title}</strong>${' '}
                            <span>${item.description}</span>
                            <small>${item.kind === 'slash' ? 'Insert' : 'Run'}</small>
                        </button>
                    </div>
                `)}
                ${items.length === 0 && html`<div class="timeline-quick-actions-empty">No matching actions</div>`}
            </div>
        </section>
    `;
}
