import { html, useCallback, useEffect, useMemo, useRef, useState } from '../vendor/preact-htm.js';
import {
    EditorState,
    EditorView,
    Compartment,
    minimalSetup,
    lineNumbers,
    highlightActiveLine,
    highlightActiveLineGutter,
    highlightWhitespace,
    scrollPastEnd,
    showPanel,
    javascript,
    python,
    markdown,
    go,
    json,
    css,
    html as htmlLang,
    yaml,
    sql,
    xml,
    StreamLanguage,
    HighlightStyle,
    syntaxHighlighting,
    indentOnInput,
    indentUnit,
    tags,
    classHighlighter,
    shell,
    keymap,
    indentWithTab,
    search,
    searchKeymap,
    highlightSelectionMatches,
    autocompletion,
    completionKeymap,
    closeBrackets,
    closeBracketsKeymap,
    indentationMarkers,
    githubLight,
    githubDark,
} from '../vendor/codemirror.js';
import { MarkdownPreview } from './markdown-preview.ts';

const MONO_STACK = 'ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, "Liberation Mono", "Courier New", monospace';
const shellLanguage = StreamLanguage.define(shell);

type CodeMirrorExtension = unknown;

interface MutableRef<T> {
    current: T;
}

interface CodeMirrorDocLike {
    length: number;
    toString(): string;
    lineAt(pos: number): { from: number; number: number };
}

interface CodeMirrorViewLike {
    focus(): void;
    contentDOM: HTMLElement;
    state: {
        selection: { main: { head: number } };
        doc: CodeMirrorDocLike;
        facet(extension: unknown): string;
    };
    dom: HTMLElement;
    dispatch(spec: unknown): void;
    destroy(): void;
}

interface WorkspaceEditorProps {
    path?: string;
    content?: string;
    savedContent?: string;
    loading?: boolean;
    error?: string | null;
    saving?: boolean;
    saveError?: string | null;
    conflict?: boolean;
    savedAt?: unknown;
    onSave?: (content: string, expectedMtime?: number | null) => void;
    onClose?: () => void;
    onChange?: (content: string, dirty: boolean) => void;
    showPreview?: boolean;
    onClosePreview?: () => void;
    renderMarkdown?: (content: string) => string;
    renderMermaidDiagrams?: (root: HTMLElement) => Promise<unknown> | void;
}

interface CodeMirrorUpdateLike {
    docChanged?: boolean;
    selectionSet?: boolean;
    viewportChanged?: boolean;
}

const headingStyle = HighlightStyle.define([
    { tag: tags.heading1, fontWeight: 'bold', fontSize: '1.3em', textDecoration: 'none' },
    { tag: tags.heading2, fontWeight: 'bold', fontSize: '1.2em', textDecoration: 'none' },
    { tag: tags.heading3, fontWeight: 'bold', fontSize: '1.1em', textDecoration: 'none' },
    { tag: tags.heading4, fontWeight: 'bold', textDecoration: 'none' },
    { tag: tags.heading5, fontWeight: 'bold', textDecoration: 'none' },
    { tag: tags.heading6, fontWeight: 'bold', textDecoration: 'none' },
]);

const createStatusPanel = (vimEnabledRef: MutableRef<boolean>) => {
    return (view: CodeMirrorViewLike) => {
        const dom = document.createElement('div');
        dom.className = 'cm-statusbar';

        const left = document.createElement('div');
        left.className = 'cm-statusbar-left';

        const right = document.createElement('div');
        right.className = 'cm-statusbar-right';

        dom.append(left, right);

        const update = () => {
            const state = view.state;
            const pos = state.selection.main.head;
            const line = state.doc.lineAt(pos);
            const col = pos - line.from + 1;
            const unit = state.facet(indentUnit) || '  ';
            const indentLabel = unit === '\t' ? 'Tabs' : `Spaces:${unit.length}`;
            left.textContent = `Ln ${line.number}, Col ${col}`;
            const vimLabel = vimEnabledRef.current ? 'Vim' : 'Insert';
            right.textContent = `${indentLabel} • ${vimLabel}`;
        };

        update();

        return {
            dom,
            update: (updateEvent: CodeMirrorUpdateLike) => {
                if (updateEvent.docChanged || updateEvent.selectionSet || updateEvent.viewportChanged) {
                    update();
                }
            },
            destroy: () => {},
        };
    };
};

const languageForPath = (path: string | undefined): CodeMirrorExtension | null => {
    const lower = String(path || '').toLowerCase();
    if (lower.endsWith('.py')) return python();
    if (lower.endsWith('.ts') || lower.endsWith('.tsx')) return javascript({ typescript: true, jsx: lower.endsWith('.tsx') });
    if (lower.endsWith('.js') || lower.endsWith('.jsx')) return javascript({ jsx: lower.endsWith('.jsx') });
    if (lower.endsWith('.md') || lower.endsWith('.markdown')) return markdown();
    if (lower.endsWith('.go')) return go();
    if (lower.endsWith('.json') || lower.endsWith('.jsonl')) return json();
    if (lower.endsWith('.css') || lower.endsWith('.scss')) return css();
    if (lower.endsWith('.html') || lower.endsWith('.htm')) return htmlLang();
    if (lower.endsWith('.yaml') || lower.endsWith('.yml')) return yaml();
    if (lower.endsWith('.sql') || lower.endsWith('.sqlite')) return sql();
    if (lower.endsWith('.xml') || lower.endsWith('.svg') || lower.endsWith('.plist')) return xml();
    if (lower.endsWith('.sh') || lower.endsWith('.bash') || lower.endsWith('.zsh')) return shellLanguage;
    return null;
};

/**
 * Lightweight CodeMirror editor wrapper.
 */
export function WorkspaceEditor({
    path,
    content,
    savedContent,
    loading,
    error,
    saving,
    saveError,
    conflict,
    savedAt,
    onSave,
    onClose,
    onChange,
    showPreview,
    onClosePreview,
    renderMarkdown,
    renderMermaidDiagrams,
}: WorkspaceEditorProps) {
    const hostRef = useRef(null);
    const viewRef = useRef(null as CodeMirrorViewLike | null);
    const paneRef = useRef(null as HTMLElement | null);
    const initialContentRef = useRef(savedContent ?? content ?? '');
    const [dirty, setDirty] = useState(false);
    const resettingRef = useRef(false);
    const externalUpdateRef = useRef(false);

    const themeCompartment = useMemo(() => new Compartment(), []);
    const whitespaceCompartment = useMemo(() => new Compartment(), []);

    const [vimEnabled, setVimEnabled] = useState(false);
    const vimEnabledRef = useRef(vimEnabled);
    const vimModeRef = useRef('normal') as { current: 'normal' | 'insert' };
    const vimPrefixRef = useRef('');

    const [showWhitespace, setShowWhitespace] = useState(() => {
        try {
            const stored = localStorage.getItem('vibes_show_whitespace');
            if (stored === null) return true;
            return stored === 'true';
        } catch {
            return true;
        }
    });

    const [isDark, setIsDark] = useState(() => {
        try {
            return window.matchMedia && window.matchMedia('(prefers-color-scheme: dark)').matches;
        } catch {
            return false;
        }
    });

    useEffect(() => {
        if (!window.matchMedia) return;
        const media = window.matchMedia('(prefers-color-scheme: dark)');
        const onChange = () => setIsDark(media.matches);
        onChange();
        if (media.addEventListener) {
            media.addEventListener('change', onChange);
            return () => media.removeEventListener('change', onChange);
        }
        media.addListener(onChange);
        return () => media.removeListener(onChange);
    }, []);

    useEffect(() => {
        vimEnabledRef.current = vimEnabled;
        const view = viewRef.current;
        if (!view) return;
        vimModeRef.current = 'normal';
        vimPrefixRef.current = '';
        if (vimEnabled) setTimeout(() => view.focus(), 20);
    }, [vimEnabled]);

    useEffect(() => {
        try {
            localStorage.setItem('vibes_show_whitespace', showWhitespace ? 'true' : 'false');
        } catch {
            // ignore
        }
        const view = viewRef.current;
        if (!view) return;
        view.dispatch({
            effects: whitespaceCompartment.reconfigure(showWhitespace ? highlightWhitespace() : []),
        });
    }, [showWhitespace, whitespaceCompartment]);

    useEffect(() => {
        const view = viewRef.current;
        if (!view) return;
        view.dispatch({
            effects: themeCompartment.reconfigure(isDark ? githubDark : githubLight),
        });
    }, [isDark, themeCompartment]);

    const languageExtension = useMemo(() => languageForPath(path), [path]);

    const updateDirty = useCallback(() => {
        if (resettingRef.current) return;
        const view = viewRef.current;
        if (!view) return;
        const current = view.state.doc.toString();
        const nextDirty = current !== initialContentRef.current;
        setDirty(nextDirty);
        onChange?.(current, nextDirty);
    }, [onChange]);

    const resetContent = useCallback((nextContent: string) => {
        const view = viewRef.current;
        if (!view) return;
        const current = view.state.doc.toString();
        if (current === nextContent) {
            initialContentRef.current = nextContent;
            setDirty(false);
            return;
        }
        // Update ref before dispatch so the synchronous updateListener
        // sees the correct baseline (prevents spurious dirty/onChange).
        initialContentRef.current = nextContent;
        resettingRef.current = true;
        view.dispatch({
            changes: { from: 0, to: view.state.doc.length, insert: nextContent },
        });
        resettingRef.current = false;
        setDirty(false);
    }, []);

    const handleSave = useCallback(() => {
        if (saving || loading) return;
        const view = viewRef.current;
        if (!view) return;
        const value = view.state.doc.toString();
        onSave?.(value);
    }, [saving, loading, onSave]);

    const handleClose = useCallback(() => {
        onClose?.();
    }, [onClose]);

    // Keep stable refs for CodeMirror keymap (avoids stale closures)
    const handleSaveRef = useRef(handleSave);
    const handleCloseRef = useRef(handleClose);
    useEffect(() => { handleSaveRef.current = handleSave; }, [handleSave]);
    useEffect(() => { handleCloseRef.current = handleClose; }, [handleClose]);

    useEffect(() => {
        const host = hostRef.current as HTMLElement | null;
        if (!host) return;
        const initial = savedContent ?? content ?? '';

        const extensions: CodeMirrorExtension[] = [
            minimalSetup,
            lineNumbers(),
            highlightActiveLine(),
            highlightActiveLineGutter(),
            whitespaceCompartment.of(showWhitespace ? highlightWhitespace() : []),
            EditorView.lineWrapping,
            scrollPastEnd(),
            indentOnInput(),
            closeBrackets(),
            autocompletion(),
            highlightSelectionMatches(),
            indentationMarkers(),
            syntaxHighlighting(headingStyle),
            syntaxHighlighting(classHighlighter),
            search(),
            themeCompartment.of(isDark ? githubDark : githubLight),
            showPanel.of(createStatusPanel(vimEnabledRef)),
            keymap.of([

                ...searchKeymap,
                ...completionKeymap,
                ...closeBracketsKeymap,
                indentWithTab,
                { key: 'Mod-s', run: () => { handleSaveRef.current(); return true; } },
            ]),

            EditorView.updateListener.of((update: CodeMirrorUpdateLike) => {
                if (update.docChanged && !resettingRef.current && !externalUpdateRef.current) updateDirty();
            }),
            EditorView.theme({
                '&': { height: '100%', fontFamily: MONO_STACK },
                '.cm-scroller': { fontFamily: MONO_STACK },
                '.cm-content': { fontFamily: MONO_STACK, fontSize: '12px' },
                '.cm-gutters': { fontFamily: MONO_STACK },
            }),
        ];

        if (languageExtension) extensions.push(languageExtension);

        const state = EditorState.create({
            doc: initial,
            extensions,
        });

        const view = new EditorView({ state, parent: host }) as CodeMirrorViewLike;
        viewRef.current = view;
        requestAnimationFrame(() => view.focus());
        initialContentRef.current = savedContent ?? content ?? '';
        setDirty(false);

        const updateGutterWidth = () => {
            const pane = paneRef.current;
            const gutters = view.dom.querySelector('.cm-gutters');
            if (!pane || !gutters) return;
            const width = Math.max(32, Math.round(gutters.getBoundingClientRect().width));
            pane.style.setProperty('--cm-gutter-width', `${width}px`);
        };
        updateGutterWidth();
        window.addEventListener('resize', updateGutterWidth);

        return () => {
            window.removeEventListener('resize', updateGutterWidth);
            view.destroy();
            viewRef.current = null;
        };
    }, [path]);

    useEffect(() => {
        const next = savedContent ?? '';
        const view = viewRef.current;
        if (!view || dirty || next === view.state.doc.toString()) return;
        externalUpdateRef.current = true;
        view.dispatch({ changes: { from: 0, to: view.state.doc.length, insert: next } });
        initialContentRef.current = next;
        setDirty(false);
        externalUpdateRef.current = false;
    }, [savedContent]);

    const handleToggleVim = useCallback(() => {
        setVimEnabled((prev: boolean) => !prev);
        setTimeout(() => {
            const view = viewRef.current;
            if (!view) return;
            const input = view.contentDOM || view.dom?.querySelector?.('.cm-content');
            input?.focus?.({ preventScroll: true });
        }, 0);
    }, []);

    const handleToggleWhitespace = useCallback(() => {
        setShowWhitespace((prev: boolean) => !prev);
    }, []);

    // Escape to close when clean. Cmd/Ctrl+S to save (intercepts browser dialog).
    useEffect(() => {
        const onKeyDown = (e: KeyboardEvent) => {
            if (!(e.target as HTMLElement | null)?.closest?.('.cm-content')) return;
            if (vimEnabledRef.current) {
                const view: any = viewRef.current;
                if (!view) return;
                if (e.key === 'Escape') {
                    e.preventDefault(); e.stopPropagation();
                    vimModeRef.current = 'normal'; vimPrefixRef.current = '';
                    const cursor = view.state.selection.main.head;
                    if (cursor > 0) view.dispatch({ selection: { anchor: cursor - 1 } });
                    return;
                }
                if (vimModeRef.current === 'insert') return;
                e.preventDefault(); e.stopPropagation();
                const head = view.state.selection.main.head;
                if (e.key === 'i') { vimModeRef.current = 'insert'; return; }
                if (e.key === 'g') {
                    vimPrefixRef.current = vimPrefixRef.current === 'g' ? '' : 'g';
                    if (!vimPrefixRef.current) view.dispatch({ selection: { anchor: 0 } });
                    return;
                }
                if (e.key === 'd') {
                    if (vimPrefixRef.current === 'd') {
                        const line = view.state.doc.lineAt(head);
                        const end = line.to + (line.to < view.state.doc.length ? 1 : 0);
                        view.dispatch({ changes: { from: line.from, to: end } });
                        vimPrefixRef.current = '';
                    } else vimPrefixRef.current = 'd';
                    return;
                }
                vimPrefixRef.current = '';
                if (e.key === 'x') {
                    view.dispatch({ changes: { from: head, to: Math.min(head + 1, view.state.doc.length) } });
                    view.focus();
                }
                return;
            }
            if (vimEnabledRef.current) return;
            if ((e.metaKey || e.ctrlKey) && e.key === 's') {
                e.preventDefault();
                handleSaveRef.current();
                return;
            }
            const isAltOnly = e.altKey && !e.metaKey && !e.ctrlKey && !e.shiftKey;
            const code = e.code;
            const key = e.key;
            if (isAltOnly && (key === 'w' || key === 'W' || code === 'KeyW')) {
                e.preventDefault();
                e.stopPropagation();
                handleToggleWhitespace();
                return;
            }
            if (isAltOnly && (key === 'v' || key === 'V' || code === 'KeyV')) {
                e.preventDefault();
                e.stopPropagation();
                handleToggleVim();
                return;
            }
            if (isAltOnly && (key === 'q' || key === 'Q' || code === 'KeyQ')) {
                e.preventDefault();
                e.stopPropagation();
                handleCloseRef.current();
                return;
            }
            if (e.key === 'Escape' && !e.defaultPrevented && !dirty && !vimEnabledRef.current) {
                handleCloseRef.current();
            }
        };
        document.addEventListener('keydown', onKeyDown);
        return () => document.removeEventListener('keydown', onKeyDown);
    }, [dirty, handleToggleVim, handleToggleWhitespace]);

    return html`
        <div class="editor-pane" ref=${paneRef}>
            ${loading && html`<div class="editor-status">Loading…</div>`}
            ${error && html`<div class="editor-error">${error}</div>`}
            <div class="editor-body${loading || error ? ' disabled' : ''}">
                <div class="editor-codemirror" ref=${hostRef}></div>
            </div>
            ${saveError && html`<div class="editor-error">
                ${conflict ? 'File changed on disk' : `Save failed: ${saveError}`}
                ${conflict && html`<span class="editor-conflict-actions">
                    <button onClick=${async () => {
                        const remote = await fetch(`/workspace/file?path=${encodeURIComponent(path || '')}`).then((r) => r.json());
                        const next = remote.text || '';
                        viewRef.current?.dispatch({ changes: { from: 0, to: viewRef.current.state.doc.length, insert: next } });
                        initialContentRef.current = next;
                        setDirty(false);
                        onChange?.(next, false);
                        onSave?.(next, remote.mtime);
                    }}>Reload</button>
                    <button onClick=${() => onSave?.(viewRef.current?.state.doc.toString() || content || '', null)}>Overwrite</button>
                    <button onClick=${async () => {
                        const source = path || 'file';
                        const dot = source.lastIndexOf('.');
                        const copyPath = dot > source.lastIndexOf('/') ? `${source.slice(0, dot)}-copy${source.slice(dot)}` : `${source}-copy`;
                        await fetch('/workspace/file', {
                        method: 'PUT', headers: { 'Content-Type': 'application/json' },
                            body: JSON.stringify({ path: copyPath, content: viewRef.current?.state.doc.toString() || content || '' }),
                        });
                    }}>Save copy</button>
                </span>`}
            </div>`}
            ${!error && html`
                <div class="editor-status editor-status-row">
                    <span class="editor-status-text">
                        ${saving ? 'Saving…' : dirty ? 'Unsaved changes' : savedAt ? 'All changes saved' : 'Ready'}
                    </span>
                    <div class="editor-status-actions">
                        <button
                            type="button"
                            class="editor-status-button"
                            onClick=${() => handleSaveRef.current()}
                            disabled=${saving || loading}
                            aria-label="Save"
                        >Save</button>
                        <button
                            class=${`editor-status-button${showWhitespace ? ' active' : ''}`}
                            onClick=${handleToggleWhitespace}
                            title="Toggle whitespace (Alt+W)"
                            aria-pressed=${showWhitespace ? 'true' : 'false'}
                        >
                            Whitespace
                        </button>
                        <button
                            class=${`editor-status-button${vimEnabled ? ' active' : ''}`}
                            onClick=${handleToggleVim}
                            title="Toggle Vim mode (Alt+V)"
                            aria-pressed=${vimEnabled ? 'true' : 'false'}
                        >
                            Vim
                        </button>
                    </div>
                </div>
            `}
            ${showPreview && html`
                <${MarkdownPreview}
                    content=${content || ''}
                    onClose=${onClosePreview}
                    renderMarkdown=${renderMarkdown}
                    renderMermaidDiagrams=${renderMermaidDiagrams}
                />
            `}
        </div>
    `;
}
