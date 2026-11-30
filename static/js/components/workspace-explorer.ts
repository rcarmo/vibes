import { html, useCallback, useEffect, useMemo, useRef, useState } from '../vendor/preact-htm.js';
import {
    createWorkspaceFile,
    deleteWorkspaceFile,
    getWorkspaceDownloadUrl,
    getWorkspaceFile,
    getWorkspaceRawUrl,
    getWorkspaceTree,
    moveWorkspaceEntry,
    renameWorkspaceFile,
    setWorkspaceVisibility,
    uploadWorkspaceFile,
} from '../api.ts';
import { DiskUsageSunburst } from './sunburst.ts';
import {
    flattenTree,
    formatWorkspaceFileSize as formatFileSize,
    formatWorkspaceTimestamp as formatTimestamp,
    mergeTree,
    replaceNodeAtPath,
    rewriteRelativeUrls as rewriteWorkspaceRelativeUrls,
    treeSignature,
    type FlattenedWorkspaceRow,
} from '../features/workspace/explorer-utils.ts';

const INDENT = 16;
const REFRESH_INTERVAL_MS = 60_000;

type WorkspaceNode = import('../features/workspace/sunburst-utils.ts').WorkspaceTreeNode;

type WorkspacePreview = {
    path?: string;
    name?: string;
    type?: string;
    content?: string;
    html?: string;
    mime_type?: string;
    metadata?: Record<string, any>;
    size?: number;
    mtime?: string;
    image?: boolean;
    text?: string;
};

type WorkspaceExplorerProps = {
    onFileSelect?: (path: string, node?: WorkspaceNode | null) => void;
    visible?: boolean;
    active?: string;
    onOpenEditor?: (path: string, preview?: WorkspacePreview | null) => void;
    onRename?: (from: string, to: string) => void;
    renderMarkdown?: (content: string) => string;
};

type WorkspaceTreeResponse = { root?: WorkspaceNode; visible?: boolean; show_hidden?: boolean };
type WorkspaceFileResponse = WorkspacePreview;
type WorkspaceMutationResponse = { path?: string; root?: WorkspaceNode; node?: WorkspaceNode; status?: number; code?: string; name?: string; message?: string };

function getErrorMessage(error: unknown): string {
    return error instanceof Error ? error.message : String(error || 'Unknown error');
}

function rewriteRelativeUrls(htmlStr: string, filePath: string) {
    return rewriteWorkspaceRelativeUrls(htmlStr, filePath, getWorkspaceRawUrl);
}

export function WorkspaceExplorer({ onFileSelect, visible = true, active = undefined, onOpenEditor, onRename, renderMarkdown }: WorkspaceExplorerProps) {
    const [tree, setTree] = useState(null);
    const [expanded, setExpanded] = useState(new Set(['.']));
    const [selectedPath, setSelectedPath] = useState(null);
    const [renamingPath, setRenamingPath] = useState(null);
    const [renameValue, setRenameValue] = useState('');
    const [preview, setPreview] = useState(null);
    const [initialLoad, setInitialLoad] = useState(true);
    const [loadingPreview, setLoadingPreview] = useState(false);
    const [error, setError] = useState(null);
    const [dragActive, setDragActive] = useState(false);
    const [dragMode, setDragMode] = useState(null);
    const [dropTarget, setDropTarget] = useState(null);
    const [uploading, setUploading] = useState(false);
    const [showHidden, setShowHidden] = useState(() => {
        if (typeof window === 'undefined') return false;
        return localStorage.getItem('workspaceShowHidden') === 'true';
    });

    const expandedRef = useRef(expanded);
    const showHiddenRef = useRef(showHidden);
    const nodeMapRef = useRef(new Map());
    const sidebarRef = useRef(null);
    const previewHeightRef = useRef(280);
    const loadTreeRef = useRef(null);
    const loadPreviewRef = useRef(null);
    const loadSubtreeRef = useRef(null);
    const pendingSubtreeRef = useRef(new Set());
    const lastSigRef = useRef('');
    const pendingRootRef = useRef(null);
    const rafRef = useRef(0);
    const dragDepthRef = useRef(0);
    const dropTargetRef = useRef(dropTarget);
    const dragActiveRef = useRef(dragActive);
    const dragModeRef = useRef(dragMode);
    const visibleRef = useRef(visible);
    const activeRef = useRef(active ?? visible);
    const selectedPathRef = useRef(selectedPath);
    const renamingPathRef = useRef(renamingPath);
    const renameInputRef = useRef(null);
    const folderUploadRef = useRef(null);
    const folderUploadTargetRef = useRef('.');
    const treeListRef = useRef(null);
    const longPressTimerRef = useRef(null);
    const touchDragRef = useRef({ path: null, dragging: false, startX: 0, startY: 0 });
    const moveEntryToTargetRef = useRef(null);

    useEffect(() => { expandedRef.current = expanded; }, [expanded]);
    useEffect(() => { showHiddenRef.current = showHidden; }, [showHidden]);
    useEffect(() => { dropTargetRef.current = dropTarget; }, [dropTarget]);
    useEffect(() => { dragActiveRef.current = dragActive; }, [dragActive]);
    useEffect(() => { dragModeRef.current = dragMode; }, [dragMode]);
    useEffect(() => { visibleRef.current = visible; }, [visible]);
    useEffect(() => { activeRef.current = active ?? visible; }, [active, visible]);
    useEffect(() => { selectedPathRef.current = selectedPath; }, [selectedPath]);
    useEffect(() => { renamingPathRef.current = renamingPath; }, [renamingPath]);

    useEffect(() => {
        if (!renamingPath) return;
        const input = renameInputRef.current;
        if (!input) return;
        const timer = requestAnimationFrame(() => {
            try {
                input.focus();
                input.select();
            } catch (err) {
                console.debug('rename input focus skipped', err);
            }
        });
        return () => cancelAnimationFrame(timer);
    }, [renamingPath]);

    const resolveDropTargetFromElement = useCallback((element: any) => {
        const row = element?.closest?.('.workspace-row');
        if (!row) return null;
        const path = row.dataset.path;
        const type = row.dataset.type;
        if (!path) return null;
        if (type === 'dir') return path;
        if (path.includes('/')) {
            const parts = path.split('/');
            parts.pop();
            return parts.join('/') || '.';
        }
        return '.';
    }, []);

    const resolveDropTargetFromEvent = useCallback((event: any) => {
        return resolveDropTargetFromElement(event?.target || null);
    }, [resolveDropTargetFromElement]);

    const resolveCreateTargetPath = useCallback((path: any) => {
        if (!path) return '.';
        const node = nodeMapRef.current?.get(path);
        if (node && node.type === 'dir') return node.path;
        if (path === '.' || !path.includes('/')) return '.';
        const parts = path.split('/');
        parts.pop();
        return parts.join('/') || '.';
    }, []);

    const resolveDropTargetPath = useCallback(() => {
        const sel = selectedPathRef.current;
        if (!sel) return '.';
        const node = nodeMapRef.current?.get(sel);
        if (node && node.type === 'dir') return node.path;
        if (sel === '.' || !sel.includes('/')) return '.';
        const parts = sel.split('/');
        parts.pop();
        return parts.join('/') || '.';
    }, []);

    const cancelRename = useCallback(() => {
        setRenamingPath(null);
        setRenameValue('');
    }, []);

    const beginRename = useCallback((path: any) => {
        if (!path) return;
        const node = nodeMapRef.current?.get(path);
        const base = (node?.name || path.split('/').pop() || path).trim();
        if (!base || path === '.') return;
        setRenamingPath(path);
        setRenameValue(base);
    }, []);

    const commitRename = useCallback(async () => {
        const targetPath = renamingPathRef.current;
        if (!targetPath) return;
        const nextName = (renameValue || '').trim();
        if (!nextName) { cancelRename(); return; }

        const node = nodeMapRef.current?.get(targetPath);
        const currentName = (node?.name || targetPath.split('/').pop() || targetPath).trim();
        if (nextName === currentName) { cancelRename(); return; }
        cancelRename();

        try {
            const result = await renameWorkspaceFile(targetPath, nextName);
            const nextPath = result?.path || result?.to || targetPath;
            onRename?.(targetPath, nextPath);
            const parent = targetPath.includes('/')
                ? (targetPath.split('/').slice(0, -1).join('/') || '.') : '.';
            cancelRename();
            setError(null);
            if (node?.type === 'dir') {
                setExpanded((prev: any) => {
                    const next = new Set();
                    for (const entry of prev) {
                        if (entry === targetPath) next.add(nextPath);
                        else if (entry.startsWith(`${targetPath}/`)) next.add(`${nextPath}${entry.slice(targetPath.length)}`);
                        else next.add(entry);
                    }
                    return next;
                });
            }
            setSelectedPath(nextPath);
            selectedPathRef.current = nextPath;
            setPreview((prev: any) => ({ ...(prev || {}), path: nextPath }));
            const previousPreview = preview;
            if (node?.type === 'dir') { setPreview(null); setLoadingPreview(false); }
            else {
                setPreview((prev: any) => ({ ...(prev || previousPreview || {}), path: nextPath }));
                window.setTimeout(() => {
                    if (selectedPathRef.current === nextPath) loadPreviewRef.current?.(nextPath);
                }, 20);
            }
            lastSigRef.current = '';
            loadSubtreeRef.current?.(parent);
            window.setTimeout(() => loadTreeRef.current?.(), 0);
        } catch (err) {
            setError(err?.message || 'Failed to rename file');
        }
    }, [cancelRename, renameValue, preview, onRename]);

    const createUntitledFile = useCallback(async (targetPath: any) => {
        const folder = targetPath || '.';
        for (let i = 0; i < 50; i += 1) {
            const suffix = i === 0 ? '' : `-${i}`;
            const name = `untitled${suffix}.md`;
            try {
                const result = await createWorkspaceFile(folder, name, '');
                const nextPath = result?.path || (folder === '.' ? name : `${folder}/${name}`);
                if (folder && folder !== '.') setExpanded((prev: any) => new Set([...prev, folder]));
                setSelectedPath(nextPath);
                setError(null);
                lastSigRef.current = '';
                const previewData = { path: nextPath, kind: 'text', text: '', content: '', content_type: 'text/markdown', size: 0, mtime: Date.now() };
                setPreview(previewData);
                pendingRootRef.current = null;
                loadSubtreeRef.current?.(folder);
                loadPreviewRef.current?.(nextPath);
                window.setTimeout(() => loadTreeRef.current?.(), 0);
                return;
            } catch (err) {
                if (err?.message?.includes?.('already exists')) continue;
                setError(err?.message || 'Failed to create file');
                return;
            }
        }
        setError('Failed to create file (untitled name already in use).');
    }, []);

    const handleCreateFileClick = useCallback((event: any) => {
        event?.stopPropagation?.();
        if (uploading) return;
        const target = resolveCreateTargetPath(selectedPathRef.current);
        createUntitledFile(target);
    }, [uploading, resolveCreateTargetPath, createUntitledFile]);

    const moveEntryToTarget = useCallback(async (sourcePath: string, targetPath: string) => {
        if (!sourcePath) return;
        const node = nodeMapRef.current?.get(sourcePath);
        if (!node) return;
        const targetDir = targetPath && targetPath !== '' ? targetPath : '.';
        const sourceParent = sourcePath.includes('/')
            ? (sourcePath.split('/').slice(0, -1).join('/') || '.') : '.';
        if (targetDir === sourceParent) return;
        try {
            const result = await moveWorkspaceEntry(sourcePath, targetDir);
            const nextPath = result?.path || sourcePath;
            if (node.type === 'dir') {
                setExpanded((prev: any) => {
                    const next = new Set();
                    for (const entry of prev) {
                        if (entry === sourcePath) next.add(nextPath);
                        else if (entry.startsWith(`${sourcePath}/`)) next.add(`${nextPath}${entry.slice(sourcePath.length)}`);
                        else next.add(entry);
                    }
                    return next;
                });
            }
            setSelectedPath(nextPath);
            if (node.type === 'dir') { setPreview(null); setLoadingPreview(false); }
            else { loadPreviewRef.current?.(nextPath); }
            loadSubtreeRef.current?.(sourceParent);
            loadSubtreeRef.current?.(targetDir);
        } catch (err) {
            setError(err?.message || 'Failed to move entry');
        }
    }, []);
    moveEntryToTargetRef.current = moveEntryToTarget;

    const loadTree = async () => {
        try {
            const data = await getWorkspaceTree('', 2, showHiddenRef.current);
            const sig = treeSignature(data.root, expandedRef.current, showHiddenRef.current);
            if (sig === lastSigRef.current) {
                const current = pendingRootRef.current;
                if (!current) return setInitialLoad(false);
            }
            lastSigRef.current = sig;
            pendingRootRef.current = data.root;
            if (!rafRef.current) {
                rafRef.current = requestAnimationFrame(() => {
                    rafRef.current = 0;
                    setTree((prev: any) => mergeTree(prev, pendingRootRef.current));
                    setInitialLoad(false);
                });
            }
            setError(null);
        } catch (err) {
            setError(err?.message || 'Failed to load workspace');
            setInitialLoad(false);
        }
    };
    loadTreeRef.current = loadTree;

    const loadSubtree = async (path: any) => {
        if (!path) return;
        if (pendingSubtreeRef.current.has(path)) return;
        pendingSubtreeRef.current.add(path);
        try {
            const data = await getWorkspaceTree(path, 1, showHiddenRef.current);
            setTree((prev: any) => replaceNodeAtPath(prev, path, data.root));
        } catch (err) {
            setError(err?.message || 'Failed to load workspace');
        } finally {
            pendingSubtreeRef.current.delete(path);
        }
    };
    loadSubtreeRef.current = loadSubtree;

    const loadPreview = async (path: any) => {
        setLoadingPreview(true);
        setPreview(null);
        try {
            const data = await getWorkspaceFile(path, 20_000);
            if (selectedPathRef.current === path) setPreview(data);
        } catch (err) {
            if (selectedPathRef.current === path) setPreview({ path, error: err?.message || 'Failed to load preview' });
        } finally {
            if (selectedPathRef.current === path) setLoadingPreview(false);
        }
    };
    loadPreviewRef.current = loadPreview;

    useEffect(() => {
        if (typeof window === 'undefined') return;
        const handler = (event: any) => {
            const updates = event?.detail?.updates || [];
            if (!Array.isArray(updates) || updates.length === 0) return;
            setTree((prev: any) => {
                let next = prev;
                for (const update of updates) {
                    if (!update?.root) continue;
                    if (!next || !update.path || update.path === '.') next = mergeTree(next, update.root);
                    else next = replaceNodeAtPath(next, update.path, update.root);
                }
                if (next) {
                    lastSigRef.current = treeSignature(next, expandedRef.current, showHiddenRef.current);
                }
                setInitialLoad(false);
                return next;
            });
            // Re-fetch preview if the selected file's parent was updated.
            const sel = selectedPathRef.current;
            if (sel && loadPreviewRef.current) {
                const root = updates.find((update) => update?.root && (update?.path === '.' || !update?.path))?.root;
                if (root) {
                    const stack = [root];
                    let found = false;
                    while (stack.length) {
                        const candidate = stack.pop();
                        if (!candidate) continue;
                        if (candidate.path === sel) { found = true; break; }
                        if (Array.isArray(candidate.children)) stack.push(...candidate.children);
                    }
                    if (!found) return;
                }
                const selParent = sel.includes('/') ? sel.slice(0, sel.lastIndexOf('/')) : '.';
                const affected = updates.some(u =>
                    u?.path === '.' || u?.path === selParent || sel.startsWith((u?.path || '') + '/')
                );
                if (affected) loadPreviewRef.current(sel);
            }
        };
        window.addEventListener('workspace-update', handler);
        return () => window.removeEventListener('workspace-update', handler);
    }, []);

    const updateVisibility = useRef(() => {
        if (typeof window === 'undefined') return;
        const media = window.matchMedia('(min-width: 1024px) and (orientation: landscape)');
        const shouldBeActive = activeRef.current ?? visibleRef.current;
        const visible = media.matches && document.visibilityState !== 'hidden' && shouldBeActive;
        setWorkspaceVisibility(visible, showHiddenRef.current).catch(() => {});
    }).current;

    const visibilityTimerRef = useRef(0);
    const scheduleVisibilityUpdate = useRef(() => {
        if (visibilityTimerRef.current) clearTimeout(visibilityTimerRef.current);
        visibilityTimerRef.current = setTimeout(() => {
            visibilityTimerRef.current = 0;
            updateVisibility();
        }, 250);
    }).current;

    useEffect(() => {
        if (activeRef.current) {
            loadTreeRef.current?.();
        }
        scheduleVisibilityUpdate();
    }, [visible, active]);

    useEffect(() => {
        loadTreeRef.current?.();
        updateVisibility();
        const timer = setInterval(() => loadTreeRef.current?.(), REFRESH_INTERVAL_MS);

        const saved = parseInt(localStorage.getItem('previewHeight') || '', 10);
        const h = Number.isFinite(saved) ? Math.min(Math.max(saved, 80), 600) : 280;
        previewHeightRef.current = h;
        if (sidebarRef.current) {
            sidebarRef.current.style.setProperty('--preview-height', `${h}px`);
        }

        const media = window.matchMedia('(min-width: 1024px) and (orientation: landscape)');
        const onVisibilityChange = () => scheduleVisibilityUpdate();
        if (media.addEventListener) media.addEventListener('change', onVisibilityChange);
        else if (media.addListener) media.addListener(onVisibilityChange);
        document.addEventListener('visibilitychange', onVisibilityChange);

        return () => {
            clearInterval(timer);
            if (media.removeEventListener) media.removeEventListener('change', onVisibilityChange);
            else if (media.removeListener) media.removeListener(onVisibilityChange);
            document.removeEventListener('visibilitychange', onVisibilityChange);
            if (visibilityTimerRef.current) clearTimeout(visibilityTimerRef.current);
            setWorkspaceVisibility(false, showHiddenRef.current).catch(() => {});
        };
    }, []);

    const rows = useMemo(() => flattenTree(tree, expanded, showHidden), [tree, expanded, showHidden]) as FlattenedWorkspaceRow[];
    const nodeMap = useMemo(() => new Map(rows.map((row: any) => [row.node.path, row.node])), [rows]);
    nodeMapRef.current = nodeMap;
    const selectedNode = selectedPath ? nodeMapRef.current.get(selectedPath) : null;
    const selectedIsDir = selectedNode?.type === 'dir';

    const handleTreeClick = useRef((e: any) => {
        const rowEl = e.target.closest('[data-path]');
        if (!rowEl) return;
        const path = rowEl.dataset.path;
        const type = rowEl.dataset.type;
        const isCaretClick = Boolean(e.target.closest('.workspace-caret'));
        const isActionClick = Boolean(e.target.closest('button')) || Boolean(e.target.closest('a')) || Boolean(e.target.closest('input'));
        const isSelected = selectedPathRef.current === path;
        const renaming = renamingPathRef.current;

        if (renaming) {
            if (renaming === path) return;
            cancelRename();
        }



        if (type === 'dir') {
            setSelectedPath(path);
            setPreview(null);
            setLoadingPreview(false);
            const wasExpanded = expandedRef.current.has(path);
            if (!wasExpanded) loadSubtreeRef.current?.(path);
            if (isSelected && !isCaretClick) return;
            setExpanded((prev: any) => {
                const next = new Set(prev);
                if (next.has(path)) next.delete(path);
                else next.add(path);
                return next;
            });
            return;
        }
        setSelectedPath(path);
        const node = nodeMapRef.current.get(path);
        loadPreviewRef.current?.(path);
        onFileSelect?.(node?.path || path, node || null);
    }).current;

    const handleRefresh = useRef(() => {
        lastSigRef.current = '';
        loadTreeRef.current?.();
        const openPaths = Array.from(expandedRef.current || []).filter((p) => p && p !== '.');
        openPaths.forEach((p) => loadSubtreeRef.current?.(p));
    }).current;

    const clearSelection = useRef(() => {
        setSelectedPath(null);
        setPreview(null);
        setLoadingPreview(false);
    }).current;

    const handleToggleHidden = useRef(() => {
        setShowHidden((prev: any) => {
            const next = !prev;
            if (typeof window !== 'undefined') {
                localStorage.setItem('workspaceShowHidden', String(next));
            }
            showHiddenRef.current = next;
            setWorkspaceVisibility(true, next).catch(() => {});
            lastSigRef.current = '';
            loadTreeRef.current?.();
            const openPaths = Array.from(expandedRef.current || []).filter((p) => p && p !== '.');
            openPaths.forEach((p) => loadSubtreeRef.current?.(p));
            return next;
        });
    }).current;

    const handleBackgroundClick = useRef((e: any) => {
        if (e.target.closest('[data-path]')) return;
        clearSelection();
    }).current;

    const handleTreeKeyDown = useCallback((e: any) => {
        const currentRows = rows;
        if (!currentRows || currentRows.length === 0) return;
        const curIdx = selectedPath
            ? currentRows.findIndex((r: any) => r.node.path === selectedPath)
            : -1;

        if (e.key === 'ArrowDown') {
            e.preventDefault();
            const next = Math.min(curIdx + 1, currentRows.length - 1);
            const row = currentRows[next];
            setSelectedPath(row.node.path);
            if (row.node.type !== 'dir') loadPreviewRef.current?.(row.node.path);
            else { setPreview(null); setLoadingPreview(false); }
            scrollRowIntoView(row.node.path);
        } else if (e.key === 'ArrowUp') {
            e.preventDefault();
            const next = curIdx <= 0 ? 0 : curIdx - 1;
            const row = currentRows[next];
            setSelectedPath(row.node.path);
            if (row.node.type !== 'dir') loadPreviewRef.current?.(row.node.path);
            else { setPreview(null); setLoadingPreview(false); }
            scrollRowIntoView(row.node.path);
        } else if (e.key === 'ArrowRight' && curIdx >= 0) {
            const row = currentRows[curIdx];
            if (row.node.type === 'dir' && !expanded.has(row.node.path)) {
                e.preventDefault();
                loadSubtreeRef.current?.(row.node.path);
                setExpanded((prev: any) => new Set([...prev, row.node.path]));
            }
        } else if (e.key === 'ArrowLeft' && curIdx >= 0) {
            const row = currentRows[curIdx];
            if (row.node.type === 'dir' && expanded.has(row.node.path)) {
                e.preventDefault();
                setExpanded((prev: any) => { const next = new Set(prev); next.delete(row.node.path); return next; });
            }
        } else if (e.key === 'Enter' && curIdx >= 0) {
            e.preventDefault();
            const row = currentRows[curIdx];
            if (row.node.type === 'dir') {
                loadSubtreeRef.current?.(row.node.path);
                setExpanded((prev: any) => {
                    const next = new Set(prev);
                    if (next.has(row.node.path)) next.delete(row.node.path);
                    else next.add(row.node.path);
                    return next;
                });
            } else if (onOpenEditor && preview?.kind === 'text') {
                onOpenEditor(row.node.path || '');
            }
        } else if ((e.key === 'Delete' || e.key === 'Backspace') && curIdx >= 0) {
            const row = currentRows[curIdx];
            if (row.node.type !== 'dir') {
                e.preventDefault();
                handleDeleteFile();
            }
        } else if (e.key === 'Escape') {
            e.preventDefault();
            clearSelection();
        }
    }, [rows, selectedPath, expanded, preview, onOpenEditor]);

    const scrollRowIntoView = useCallback((path: any) => {
        const container = treeListRef.current;
        if (!container) return;
        const el = container.querySelector(`[data-path="${CSS.escape(path)}"]`);
        el?.scrollIntoView({ block: 'nearest' });
    }, []);

    const deleteFileAtPath = useCallback((path: any) => {
        const node = nodeMapRef.current.get(path);
        if (node && node.type !== 'dir') {
            const filename = path.split('/').pop() || path;
            if (confirm(`Delete "${filename}"? This cannot be undone.`)) {
                deleteWorkspaceFile(path).then(() => {
                    const parent = path.includes('/') ? (path.split('/').slice(0, -1).join('/') || '.') : '.';
                    clearSelection();
                    loadSubtreeRef.current?.(parent);
                }).catch((err) => {
                    setPreview((prev: any) => ({ ...(prev || {}), error: err?.message || 'Failed to delete file' }));
                });
            }
        }
    }, []);

    const handleRowTouchStart = useCallback((e: any) => {
        const rowEl = e.target.closest('[data-path]');
        if (!rowEl) return;
        const path = rowEl.dataset.path;
        const type = rowEl.dataset.type;
        if (!path || path === '.') return;
        if (renamingPathRef.current === path) return;
        const touch = e?.touches?.[0];
        if (!touch) return;

        touchDragRef.current = {
            path, dragging: false,
            startX: touch.clientX, startY: touch.clientY,
        };

        if (type !== 'file') return;
        if (longPressTimerRef.current) clearTimeout(longPressTimerRef.current);
        longPressTimerRef.current = setTimeout(() => {
            longPressTimerRef.current = null;
            if (touchDragRef.current?.dragging) return;
            deleteFileAtPath(path);
        }, 600);
    }, [deleteFileAtPath]);

    const handleRowTouchEnd = useCallback(() => {
        if (longPressTimerRef.current) {
            clearTimeout(longPressTimerRef.current);
            longPressTimerRef.current = null;
        }

        const dragState = touchDragRef.current;
        if (dragState?.dragging && dragState.path) {
            const target = dropTargetRef.current || resolveDropTargetPath();
            const mover = moveEntryToTargetRef.current;
            if (typeof mover === 'function') mover(dragState.path, target);
        }

        touchDragRef.current = { path: null, dragging: false, startX: 0, startY: 0 };
        dragDepthRef.current = 0;
        setDragActive(false);
        setDragMode(null);
        setDropTarget(null);
    }, [resolveDropTargetPath]);

    const handleRowTouchMove = useCallback((event: any) => {
        const dragState = touchDragRef.current;
        const touch = event?.touches?.[0];
        if (!touch || !dragState?.path) {
            if (longPressTimerRef.current) {
                clearTimeout(longPressTimerRef.current);
                longPressTimerRef.current = null;
            }
            return;
        }

        const dx = Math.abs(touch.clientX - dragState.startX);
        const dy = Math.abs(touch.clientY - dragState.startY);
        const moved = dx > 8 || dy > 8;

        if (moved && longPressTimerRef.current) {
            clearTimeout(longPressTimerRef.current);
            longPressTimerRef.current = null;
        }

        if (!dragState.dragging && moved) {
            dragState.dragging = true;
            setDragActive(true);
            setDragMode('move');
        }

        if (dragState.dragging) {
            event.preventDefault();
            const el = document.elementFromPoint(touch.clientX, touch.clientY);
            const target = resolveDropTargetFromElement(el) || resolveDropTargetPath();
            if (dropTargetRef.current !== target) setDropTarget(target);
        }
    }, [resolveDropTargetFromElement, resolveDropTargetPath]);

    const handlePreviewSplitterMouseDown = useRef((e: any) => {
        e.preventDefault();
        const sidebar = sidebarRef.current;
        if (!sidebar) return;
        const startY = e.clientY;
        const startH = previewHeightRef.current || 280;
        const splitter = e.currentTarget;
        splitter.classList.add('dragging');
        document.body.style.cursor = 'row-resize';
        document.body.style.userSelect = 'none';

        let lastY = startY;
        const onMove = (event: any) => {
            lastY = event.clientY;
            const maxH = sidebar.clientHeight - 80;
            const h = Math.min(Math.max(startH - (event.clientY - startY), 80), maxH);
            sidebar.style.setProperty('--preview-height', `${h}px`);
            previewHeightRef.current = h;
        };
        const onUp = () => {
            const maxH = sidebar.clientHeight - 80;
            const h = Math.min(Math.max(startH - (lastY - startY), 80), maxH);
            previewHeightRef.current = h;
            splitter.classList.remove('dragging');
            document.body.style.cursor = '';
            document.body.style.userSelect = '';
            localStorage.setItem('previewHeight', String(Math.round(h)));
            document.removeEventListener('mousemove', onMove);
            document.removeEventListener('mouseup', onUp);
        };
        document.addEventListener('mousemove', onMove);
        document.addEventListener('mouseup', onUp);
    }).current;

    const handlePreviewSplitterTouchStart = useRef((e: any) => {
        e.preventDefault();
        const sidebar = sidebarRef.current;
        if (!sidebar) return;
        const touch = e.touches[0];
        if (!touch) return;
        const startY = touch.clientY;
        const startH = previewHeightRef.current || 280;
        const splitter = e.currentTarget;
        splitter.classList.add('dragging');
        document.body.style.userSelect = 'none';

        const onMove = (event: any) => {
            const t = event.touches[0];
            if (!t) return;
            event.preventDefault();
            const maxH = sidebar.clientHeight - 80;
            const h = Math.min(Math.max(startH - (t.clientY - startY), 80), maxH);
            sidebar.style.setProperty('--preview-height', `${h}px`);
            previewHeightRef.current = h;
        };
        const onUp = () => {
            splitter.classList.remove('dragging');
            document.body.style.userSelect = '';
            localStorage.setItem('previewHeight', String(Math.round(previewHeightRef.current || startH)));
            document.removeEventListener('touchmove', onMove);
            document.removeEventListener('touchend', onUp);
            document.removeEventListener('touchcancel', onUp);
        };
        document.addEventListener('touchmove', onMove, { passive: false });
        document.addEventListener('touchend', onUp);
        document.addEventListener('touchcancel', onUp);
    }).current;

    const handleDeleteFile = async () => {
        if (!selectedPath || selectedIsDir) return;
        const filename = selectedPath.split('/').pop() || selectedPath;
        const confirmed = window.confirm(`Delete "${filename}"? This cannot be undone.`);
        if (!confirmed) return;
        try {
            await deleteWorkspaceFile(selectedPath);
            const parent = selectedPath.includes('/') ? (selectedPath.split('/').slice(0, -1).join('/') || '.') : '.';
            clearSelection();
            lastSigRef.current = '';
            const data = await getWorkspaceTree('', 2, showHiddenRef.current);
            setTree(data.root || null);
            setInitialLoad(false);
            setError(null);
        } catch (err) {
            setPreview((prev: any) => ({ ...(prev || {}), error: err?.message || 'Failed to delete file' }));
        }
    };

    const handleFolderUploadClick = useCallback((e: any) => {
        e.stopPropagation();
        const path = e.currentTarget.dataset.uploadTarget || '.';
        folderUploadTargetRef.current = path;
        folderUploadRef.current?.click();
    }, []);

    const handleFolderUploadChange = useCallback(async (e: any) => {
        const files = Array.from(e.target.files || []) as File[];
        e.target.value = '';
        if (files.length === 0) return;
        const target = folderUploadTargetRef.current;
        setUploading(true);
        try {
            let lastResult: WorkspaceMutationResponse | null = null;
            for (const file of files) {
                try {
                    lastResult = await uploadWorkspaceFile(file, target);
                } catch (err) {
                    if (err?.status === 409 || err?.code === 'file_exists') {
                        const name = file?.name || 'file';
                        const targetLabel = target === '.' ? 'workspace root' : target;
                        if (!confirm(`"${name}" already exists in ${targetLabel}. Overwrite?`)) continue;
                        lastResult = await uploadWorkspaceFile(file, target, { overwrite: true });
                    } else {
                        throw err;
                    }
                }
            }
            if (lastResult?.path) {
                setSelectedPath(lastResult.path);
                selectedPathRef.current = lastResult.path;
                window.setTimeout(() => loadPreviewRef.current?.(lastResult.path), 0);
            }
            lastSigRef.current = '';
            const data = await getWorkspaceTree('', 2, showHiddenRef.current);
            lastSigRef.current = treeSignature(data.root, expandedRef.current, showHiddenRef.current);
            setTree(data.root || null);
            setInitialLoad(false);
        } catch (err) {
            setError(err?.message || 'Failed to upload file');
        } finally {
            setUploading(false);
        }
    }, []);

    const renderPreviewMarkdown = renderMarkdown || ((value: any) => value || '');

    const isFileDrag = (event: any) => {
        const types = Array.from(event?.dataTransfer?.types || []);
        return types.includes('Files');
    };

    const isWorkspaceDrag = (event: any) => {
        const types = Array.from(event?.dataTransfer?.types || []);
        return types.includes('text/x-workspace-path');
    };

    const getWorkspaceDragPath = (event: any) => {
        const dt = event?.dataTransfer;
        if (!dt) return '';
        return dt.getData('text/x-workspace-path') || dt.getData('text/plain') || '';
    };

    const handleDragEnter = useCallback((event: any) => {
        const fileDrag = isFileDrag(event);
        const workspaceDrag = isWorkspaceDrag(event);
        if (!fileDrag && !workspaceDrag) return;
        event.preventDefault();
        dragDepthRef.current += 1;
        if (!dragActiveRef.current) setDragActive(true);
        setDragMode(fileDrag ? 'upload' : 'move');
        const target = resolveDropTargetFromEvent(event) || resolveDropTargetPath();
        setDropTarget(target);
    }, [resolveDropTargetPath, resolveDropTargetFromEvent]);

    const handleDragOver = useCallback((event: any) => {
        const fileDrag = isFileDrag(event);
        const workspaceDrag = isWorkspaceDrag(event);
        if (!fileDrag && !workspaceDrag) return;
        event.preventDefault();
        if (event.dataTransfer) event.dataTransfer.dropEffect = fileDrag ? 'copy' : 'move';
        if (!dragActiveRef.current) setDragActive(true);
        if (dragModeRef.current !== (fileDrag ? 'upload' : 'move')) {
            setDragMode(fileDrag ? 'upload' : 'move');
        }
        const target = resolveDropTargetFromEvent(event) || resolveDropTargetPath();
        if (dropTargetRef.current !== target) setDropTarget(target);
    }, [resolveDropTargetPath, resolveDropTargetFromEvent]);

    const handleDragLeave = useCallback((event: any) => {
        if (!isFileDrag(event) && !isWorkspaceDrag(event)) return;
        event.preventDefault();
        dragDepthRef.current = Math.max(0, dragDepthRef.current - 1);
        if (dragDepthRef.current === 0) {
            setDragActive(false);
            setDragMode(null);
            setDropTarget(null);
        }
    }, []);

    const uploadFilesToTarget = useCallback(async (files: File[], target: string) => {
        setUploading(true);
        try {
            let lastResult: WorkspaceMutationResponse | null = null;
            for (const file of files) {
                try {
                    lastResult = await uploadWorkspaceFile(file, target);
                } catch (err) {
                    if (err?.status === 409 || err?.code === 'file_exists') {
                        const name = file?.name || 'file';
                        const targetLabel = target === '.' ? 'workspace root' : target;
                        if (!confirm(`"${name}" already exists in ${targetLabel}. Overwrite?`)) continue;
                        lastResult = await uploadWorkspaceFile(file, target, { overwrite: true });
                    } else {
                        throw err;
                    }
                }
            }
            if (lastResult?.path) {
                setSelectedPath(lastResult.path);
                selectedPathRef.current = lastResult.path;
                window.setTimeout(() => loadPreviewRef.current?.(lastResult.path), 0);
            }
            lastSigRef.current = '';
            const data = await getWorkspaceTree('', 2, showHiddenRef.current);
            lastSigRef.current = treeSignature(data.root, expandedRef.current, showHiddenRef.current);
            setTree(data.root || null);
            setInitialLoad(false);
        } catch (err) {
            setError(err?.message || 'Failed to upload file');
        } finally {
            setUploading(false);
        }
    }, []);

    const handleDrop = useCallback(async (event: any) => {
        const fileDrag = isFileDrag(event);
        const workspaceDrag = isWorkspaceDrag(event);
        if (!fileDrag && !workspaceDrag) return;
        event.preventDefault();
        dragDepthRef.current = 0;
        setDragActive(false);
        setDragMode(null);
        setDropTarget(null);

        if (fileDrag) {
            const files = Array.from(event?.dataTransfer?.files || []) as File[];
            if (files.length === 0) return;
            const target = dropTargetRef.current || resolveDropTargetFromEvent(event) || resolveDropTargetPath();
            await uploadFilesToTarget(files, target);
            return;
        }

        const sourcePath = getWorkspaceDragPath(event);
        const target = dropTargetRef.current || resolveDropTargetFromEvent(event) || resolveDropTargetPath();
        if (!sourcePath || !target) return;
        await moveEntryToTarget(sourcePath, target);
    }, [resolveDropTargetPath, resolveDropTargetFromEvent, uploadFilesToTarget, moveEntryToTarget]);

    const handleRowDragStart = useCallback((event: any) => {
        const rowEl = event?.currentTarget;
        if (!rowEl || !rowEl.dataset) return;
        const path = rowEl.dataset.path;
        if (!path || path === '.') return;
        if (renamingPathRef.current === path) return;
        if (event.dataTransfer) {
            event.dataTransfer.setData('text/x-workspace-path', path);
            event.dataTransfer.setData('text/plain', path);
            event.dataTransfer.effectAllowed = 'move';
        }
        setDragMode('move');
        setDragActive(true);
        const target = resolveDropTargetPath();
        setDropTarget(target);
    }, [resolveDropTargetPath]);

    const handleRowDragEnd = useCallback(() => {
        dragDepthRef.current = 0;
        setDragActive(false);
        setDragMode(null);
        setDropTarget(null);
    }, []);

    return html`
        <aside
            class=${`workspace-sidebar${dragActive ? ' workspace-drop-active' : ''}`}
            id="workspace-pane"
            role="complementary"
            aria-label="Workspace"
            ref=${sidebarRef}
            onDragEnter=${handleDragEnter}
            onDragOver=${handleDragOver}
            onDragLeave=${handleDragLeave}
            onDrop=${handleDrop}
        >
            <div class="workspace-header">
                <span>Workspace</span>
                <div class="workspace-header-actions">
                    <button class="workspace-create" onClick=${handleCreateFileClick} title="New file" disabled=${uploading}>
                        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"
                            stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                            <line x1="12" y1="5" x2="12" y2="19" />
                            <line x1="5" y1="12" x2="19" y2="12" />
                        </svg>
                    </button>
                    <button class="workspace-refresh" onClick=${handleRefresh} title="Refresh tree" aria-label="Refresh tree">
                        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                            <circle cx="12" cy="12" r="8.5" stroke-dasharray="42 12" stroke-dashoffset="6" transform="rotate(75 12 12)" />
                            <polyline points="21 3 21 9 15 9" />
                        </svg>
                    </button>
                    <button
                        class=${`workspace-toggle-hidden${showHidden ? ' active' : ''}`}
                        onClick=${handleToggleHidden}
                        title=${showHidden ? 'Hide hidden files' : 'Show hidden files'}
                    >
                        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                            <path d="M1 12s4-7 11-7 11 7 11 7-4 7-11 7-11-7-11-7z" />
                            <circle cx="12" cy="12" r="3" />
                            ${!showHidden && html`<line x1="3" y1="3" x2="21" y2="21" />`}
                        </svg>
                    </button>
                </div>
            </div>
            <div class="workspace-tree" onClick=${handleBackgroundClick}>
                ${dragActive && dragMode === 'upload' && html`<div class="workspace-drop-hint">Drop to upload to ${dropTarget || '.'}</div>`}
                ${dragActive && dragMode === 'move' && html`<div class="workspace-drop-hint">Drop to move to ${dropTarget || '.'}</div>`}
                ${uploading && html`<div class="workspace-loading">Uploading…</div>`}
                ${initialLoad && html`<div class="workspace-loading">Loading…</div>`}
                ${error && html`<div class="workspace-error">${error}</div>`}
                ${tree && html`
                    <div class="workspace-tree-list" ref=${treeListRef} tabIndex="0"
                        onClick=${handleTreeClick} onKeyDown=${handleTreeKeyDown}
                        onTouchStart=${handleRowTouchStart} onTouchEnd=${handleRowTouchEnd}
                        onTouchMove=${handleRowTouchMove}>
                        ${rows.map(({ node, depth }: FlattenedWorkspaceRow) => {
                            const isDir = node.type === 'dir';
                            const isSelected = node.path === selectedPath;
                            const isRenaming = node.path === renamingPath;
                            const isOpen = isDir && expanded.has(node.path);
                            const isDropTarget = dropTarget && node.path === dropTarget;
                            return html`
                                <div
                                    key=${node.path}
                                    class=${`workspace-row${isSelected ? ' selected' : ''}${isDropTarget ? ' drop-target' : ''}`}
                                    style=${{ paddingLeft: `${8 + depth * INDENT}px` }}
                                    data-path=${node.path}
                                    data-type=${node.type}
                                    onDblClick=${() => { if (!isDir) beginRename(node.path); }}
                                    draggable=${!isRenaming && node.path !== '.'}
                                    onDragStart=${handleRowDragStart}
                                    onDragEnd=${handleRowDragEnd}
                                >
                                    <span class="workspace-caret" aria-hidden="true">
                                        ${isDir
                                            ? (isOpen
                                                ? html`<svg viewBox="0 0 12 12"><polygon points="1,2 11,2 6,11"/></svg>`
                                                : html`<svg viewBox="0 0 12 12"><polygon points="2,1 11,6 2,11"/></svg>`)
                                            : null}
                                    </span>
                                    <svg class=${`workspace-node-icon${isDir ? ' folder' : ''}`} viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                                        ${isDir
                                            ? html`<path d="M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z"/>`
                                            : html`<path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8z"/><polyline points="14 2 14 8 20 8"/>`}
                                    </svg>
                                    ${isRenaming
                                        ? html`
                                            <input
                                                class="workspace-rename-input"
                                                ref=${renameInputRef}
                                                value=${renameValue}
                                                onInput=${(e: any) => setRenameValue(e?.target?.value || '')}
                                                onKeyDown=${(e: any) => {
                                                    e.stopPropagation();
                                                    if (e.key === 'Enter') { e.preventDefault(); commitRename(); }
                                                    else if (e.key === 'Escape') { e.preventDefault(); cancelRename(); }
                                                }}
                                                onBlur=${cancelRename}
                                                onClick=${(e: any) => e.stopPropagation()}
                                            />
                                        `
                                        : html`<span class="workspace-label">${node.name}</span>`}
                                    ${isDir && !isOpen && ((Array.isArray(node.children) && node.children.length > 0) || (node.child_count ?? 0) > 0) && html`
                                        <span class="workspace-count">${Array.isArray(node.children) && node.children.length > 0 ? node.children.length : (node.child_count ?? 0)}</span>
                                    `}
                                    ${isDir && html`
                                        <button class="workspace-folder-hint" type="button" title=${`Add folder hint for ${node.path}`} aria-label=${`Add folder hint for ${node.path}`} onClick=${(e: any) => { e.stopPropagation(); onFileSelect?.(node.path || '.', node); }}>
                                            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="M12 5v14M5 12h14"/></svg>
                                        </button>
                                        <button class="workspace-folder-upload" data-upload-target=${node.path}
                                            onClick=${handleFolderUploadClick} title="Upload files to this folder"
                                            disabled=${uploading} aria-label="Upload files to this folder">
                                            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"
                                                stroke-linecap="round" stroke-linejoin="round">
                                                <path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4"/>
                                                <polyline points="17 8 12 3 7 8"/>
                                                <line x1="12" y1="3" x2="12" y2="15"/>
                                            </svg>
                                        </button>
                                    `}
                                </div>
                            `;
                        })}
                    </div>
                `}
            </div>
            ${selectedPath && html`
                <div class="workspace-preview-splitter-h" onMouseDown=${handlePreviewSplitterMouseDown} onTouchStart=${handlePreviewSplitterTouchStart}></div>
                <div class="workspace-preview">
                    <div class="workspace-preview-header">
                        <span class="workspace-preview-title">${selectedPath}</span>
                        <span class="workspace-preview-path">path: ${preview?.path || selectedPath}</span>
                        <div class="workspace-preview-actions">
                            <button class="workspace-create" onClick=${handleCreateFileClick} title="New file" disabled=${uploading}>
                                <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"
                                    stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                                    <line x1="12" y1="5" x2="12" y2="19" />
                                    <line x1="5" y1="12" x2="19" y2="12" />
                                </svg>
                            </button>
                            ${onOpenEditor && preview?.kind === 'text' && html`
                                <button class="workspace-edit" onClick=${() => onOpenEditor(selectedPath)} title="Edit file" aria-label="Open in editor">
                                    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                                        <path d="M11 4H4a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h14a2 2 0 0 0 2-2v-7"/>
                                        <path d="M18.5 2.5a2.121 2.121 0 0 1 3 3L12 15l-4 1 1-4 9.5-9.5z"/>
                                    </svg>
                                </button>
                            `}
                            ${!selectedIsDir && html`
                                <button class="workspace-download workspace-delete" onClick=${handleDeleteFile} title="Delete file" aria-label="Delete file">
                                    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"
                                        stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                                        <polyline points="3 6 5 6 21 6" />
                                        <path d="M8 6V4a2 2 0 0 1 2-2h4a2 2 0 0 1 2 2v2" />
                                        <path d="M19 6l-1 14a2 2 0 0 1-2 2H8a2 2 0 0 1-2-2L5 6" />
                                        <line x1="10" y1="11" x2="10" y2="17" />
                                        <line x1="14" y1="11" x2="14" y2="17" />
                                    </svg>
                                </button>
                            `}
                            ${nodeMapRef.current.get(selectedPath)?.type === 'dir'
                                ? html`
                                    <button class="workspace-edit" data-upload-target=${selectedPath}
                                        onClick=${handleFolderUploadClick} title="Upload files to this folder"
                                        disabled=${uploading}>
                                        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"
                                            stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                                            <path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4"/>
                                            <polyline points="17 8 12 3 7 8"/>
                                            <line x1="12" y1="3" x2="12" y2="15"/>
                                        </svg>
                                    </button>
                                    <a class="workspace-download" href=${getWorkspaceDownloadUrl(selectedPath, showHidden)}
                                    title="Download folder as zip" onClick=${(e: any) => e.stopPropagation()}>
                                    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"
                                        stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                                        <path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4"/>
                                        <polyline points="7 10 12 15 17 10"/>
                                        <line x1="12" y1="15" x2="12" y2="3"/>
                                    </svg>
                                </a>`
                                : html`<a class="workspace-download" href=${getWorkspaceDownloadUrl(selectedPath, showHidden)}
                                    title="Download file" onClick=${(e: any) => e.stopPropagation()}>
                                    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                                        <path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4"/>
                                        <polyline points="7 10 12 15 17 10"/>
                                        <line x1="12" y1="15" x2="12" y2="3"/>
                                    </svg>
                                </a>`}
                        </div>
                    </div>
                    ${loadingPreview && html`<div class="workspace-loading">Loading preview…</div>`}
                    ${preview?.error && html`<div class="workspace-error">${preview.error}</div>`}
                    ${nodeMapRef.current.get(selectedPath)?.type === 'dir' && html`
                        <${DiskUsageSunburst} node=${nodeMapRef.current.get(selectedPath)} showHidden=${showHidden} />
                    `}
                    ${preview && !preview.error && nodeMapRef.current.get(selectedPath)?.type !== 'dir' && html`
                        <div class="workspace-preview-meta">
                            <span>${formatFileSize(preview.size || 0)}</span>
                            <span>modified: ${preview.mtime ? formatTimestamp(preview.mtime) : 'just now'}</span>
                            <span>size: ${formatFileSize(preview.size || 0)}</span>
                            ${preview.truncated ? html`<span>truncated</span>` : ''}
                        </div>
                        ${preview.kind === 'image' && html`
                            <div class="workspace-preview-image">
                                <img src=${`${preview.url || getWorkspaceRawUrl(preview.path)}${preview.mtime ? '&t=' + encodeURIComponent(preview.mtime) : ''}`} alt="preview" />
                            </div>
                        `}
                        ${preview.kind === 'text' && html`
                            ${preview.content_type === 'text/markdown'
                                ? html`<div class="workspace-preview-text" dangerouslySetInnerHTML=${{ __html: rewriteRelativeUrls(renderPreviewMarkdown(preview.text || ''), preview.path) }} />`
                                : html`<pre class="workspace-preview-text"><code>${preview.text || ''}</code></pre>`}
                        `}
                        ${preview.kind === 'binary' && html`
                            <div class="workspace-preview-text">Binary file — download to view.</div>
                        `}
                    `}
                </div>
            `}
            <input type="file" multiple ref=${folderUploadRef} onChange=${handleFolderUploadChange}
                aria-label="Upload files to workspace" style="display:none" />
        </aside>
    `;
}
