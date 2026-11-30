import { html, useRef, useState, useEffect, useCallback } from '../vendor/preact-htm.js';
import { getAgentModels, sendAgentMessage, uploadMedia, getAgentCommands } from '../api.ts';
import { isPopupTypeaheadKey, updatePopupTypeaheadBuffer, resolvePopupTypeaheadMatch } from '../ui/popup-typeahead.ts';
import { ProviderPicker } from '../features/backends/provider-picker.ts';
import { canSetThinking, canSwitchModels, getAvailableProviders, getProviderById, selectableBackendId, type ProviderDescriptor } from '../features/backends/provider-utils.ts';
import { COMPOSE_HISTORY_MAX, loadComposeHistory, normaliseComposeHistory, saveComposeHistory } from '../features/compose/compose-history.ts';
import { DEFAULT_SLASH_COMMANDS, normalizeSlashCommands, type SlashCommand } from '../features/compose/slash-commands.ts';

type ContextUsage = { percent?: number; tokens?: number; contextWindow?: number };
type QueueItem = { row_id: string | number; content?: string; mode?: string };
type FileRef = { path?: string; name?: string } | string;
type MessageRef = { id?: string; label?: string; content?: string } | string;
type ModelOption = { id?: string; name?: string; label?: string; model?: string; provider?: string } | string;
type ModelStatePayload = { model?: string; current?: string; thinking_level?: string | null; supports_thinking?: boolean };

type ComposeBoxProps = {
    onPost?: (content?: string, mediaFiles?: File[], backendId?: string | null) => Promise<unknown> | unknown;
    onFocus?: () => void;
    searchMode?: boolean;
    onSearch?: (query: string) => void;
    onEnterSearch?: () => void;
    onExitSearch?: () => void;
    fileRefs?: FileRef[];
    onRemoveFileRef?: (path: FileRef) => void;
    onClearFileRefs?: () => void;
    messageRefs?: MessageRef[];
    onRemoveMessageRef?: (id: MessageRef) => void;
    onClearMessageRefs?: () => void;
    activeBackendId?: string | null;
    providers?: ProviderDescriptor[];
    onBackendChange?: (backendId: string) => void;
    activeModel?: string | null;
    thinkingLevel?: string | null;
    supportsThinking?: boolean;
    contextUsage?: ContextUsage | null;
    onCompact?: () => Promise<unknown> | unknown;
    compacting?: boolean;
    compactionElapsed?: string;
    queuedFollowups?: QueueItem[];
    onQueueRemove?: (rowId: string | number) => Promise<boolean> | boolean | void;
    onQueueSteer?: (rowId: string | number) => void;
    onQueueMoveUp?: (rowId: string | number) => Promise<unknown> | unknown;
    queueError?: string | null;
    onModelChange?: (model: string) => void;
    onModelStateChange?: (payload: ModelStatePayload) => void;
    onCommandResult?: (payload: any) => void;
    onSubmitIntercept?: (content: string) => Promise<boolean> | boolean;
    notificationsEnabled?: boolean;
    notificationPermission?: NotificationPermission | string;
    onToggleNotifications?: () => void;
    onOpenSettings?: () => void;
    agentActive?: boolean;
    onAbortTurn?: () => Promise<unknown> | unknown;
    sessionId?: string;
};

function modelOptionLabel(model: ModelOption | null | undefined): string {
    if (!model) return '';
    if (typeof model === 'string') return model.trim();
    const direct = String(model.model || model.label || model.name || '').trim();
    if (direct) return direct;
    const provider = String(model.provider || '').trim();
    const id = String(model.id || '').trim();
    return provider && id ? `${provider}/${id}` : id;
}

function formatK(n: number | null | undefined): string {
    if (n == null) return '?';
    if (n >= 1000000) return (n / 1000000).toFixed(1) + 'M';
    if (n >= 1000) return (n / 1000).toFixed(0) + 'K';
    return String(n);
}

/**
 * Tiny SVG pie chart showing context window usage.
 * Green below 75%, amber from 75%, red from 90%. The tooltip shows token counts.
 */
function ContextPie({ usage, onCompact, compacting, elapsed }: { usage: ContextUsage; onCompact?: () => void; compacting?: boolean; elapsed?: string }) {
    const pct = Math.max(0, usage.percent || 0);
    const tokens = usage.tokens;
    const ctxWindow = usage.contextWindow;
    const label = tokens != null
        ? `${compacting ? `Compacting context ${elapsed || '0:00'}. Context:` : 'Context. Compact context:'} ${formatK(tokens)} / ${formatK(ctxWindow)} tokens (${pct.toFixed(0)}%)`
        : `${compacting ? `Compacting context ${elapsed || '0:00'}` : 'Context'} (${pct.toFixed(0)}%)`;

    const r = 8;
    const circ = 2 * Math.PI * r;
    const filled = (Math.min(pct, 100) / 100) * circ;

    const color = pct >= 90 ? 'var(--context-red, #ef4444)'
        : pct >= 75 ? 'var(--context-amber, #f59e0b)'
            : 'var(--context-green, #22c55e)';

    return html`
        <button type="button" class="compose-context-pie icon-btn" title=${label} aria-label=${label} onClick=${onCompact}>
            ${compacting ? html`<span class="compose-context-elapsed">${elapsed}</span>` : null}
            <svg width="18" height="18" viewBox="0 0 20 20">
                <circle cx="10" cy="10" r=${r}
                    fill="none"
                    stroke="var(--context-track, rgba(128,128,128,0.2))"
                    stroke-width="3" />
                <circle cx="10" cy="10" r=${r}
                    fill="none"
                    stroke=${color}
                    stroke-width="3"
                    stroke-dasharray=${`${filled} ${circ}`}
                    stroke-linecap="round"
                    transform="rotate(-90 10 10)" />
            </svg>
        </button>
    `;
}

function FollowupQueue({ items, onRemove, onSteer, onMoveUp, onReturn }: { items?: QueueItem[]; onRemove?: (rowId: string | number) => void; onSteer?: (rowId: string | number) => void; onMoveUp?: (rowId: string | number) => void; onReturn?: (item: QueueItem) => void }) {
    if (!items || items.length === 0) return null;
    return html`
        <div class="compose-queue-stack" aria-label="Queued follow-ups" role="list">
            ${items.map((item: QueueItem, index) => {
                const content = String(item.content || '').trim();
                const preview = content.length > 140 ? `${content.slice(0, 140)}…` : content;
                const itemLabel = preview || 'Untitled follow-up';
                return html`
                    <div key=${item.row_id} class="compose-queue-item" role="listitem" data-testid="queue-item">
                        <div class="compose-queue-item-main">
                            <span class="compose-queue-badge">${item.mode === 'steer' ? 'Steer' : 'Queued'}</span>
                            <div class="compose-queue-text" title=${content}>${itemLabel}</div>
                        </div>
                        <div class="compose-queue-actions">
                            ${index > 0 && html`<button
                                type="button"
                                class="compose-queue-btn"
                                aria-label=${`Move up queued item: ${itemLabel}`}
                                onClick=${() => onMoveUp?.(item.row_id)}
                            >Move up</button>`}
                            <button
                                type="button"
                                class="compose-queue-btn"
                                aria-label=${`Promote queued item to steering: ${itemLabel}`}
                                onClick=${() => onSteer?.(item.row_id)}
                            >
                                Steer
                            </button>
                            <button
                                type="button"
                                class="compose-queue-btn"
                                aria-label=${`Return queued item to editor: ${itemLabel}`}
                                onClick=${() => onReturn?.(item)}
                            >
                                Return to editor
                            </button>
                            <button
                                type="button"
                                class="compose-queue-btn danger"
                                aria-label=${`Cancel queued item: ${itemLabel}`}
                                onClick=${() => onRemove?.(item.row_id)}
                            >
                                Cancel
                            </button>
                        </div>
                    </div>
                `;
            })}
        </div>
    `;
}

export function ComposeBox({
    onPost,
    onFocus,
    searchMode,
    onSearch,
    onEnterSearch,
    onExitSearch,
    fileRefs = [],
    onRemoveFileRef,
    onClearFileRefs,
    messageRefs = [],
    onRemoveMessageRef,
    onClearMessageRefs,
    activeBackendId = null,
    providers = [],
    onBackendChange,
    activeModel = null,
    thinkingLevel = null,
    supportsThinking = false,
    contextUsage = null,
    onCompact,
    compacting = false,
    compactionElapsed = '0:00',
    queuedFollowups = [],
    onQueueRemove,
    onQueueSteer,
    onQueueMoveUp,
    queueError,
    onModelChange,
    onModelStateChange,
    onCommandResult,
    onSubmitIntercept,
    notificationsEnabled = false,
    notificationPermission = 'default',
    onToggleNotifications,
    onOpenSettings,
    agentActive = false,
    onAbortTurn,
    sessionId = 'default',
}: ComposeBoxProps) {
    const [content, setContent] = useState('');
    const [searchText, setSearchText] = useState('');
    const [loading, setLoading] = useState(false);
    const [uploading, setUploading] = useState(false);
    const [uploadProgress, setUploadProgress] = useState(0);
    const [submitError, setSubmitError] = useState('');
    const [mediaFiles, setMediaFiles] = useState([] as File[]);
    const [isDragActive, setIsDragActive] = useState(false);
    const [slashMatches, setSlashMatches] = useState([] as SlashCommand[]);
    const [slashIndex, setSlashIndex] = useState(0);
    const [showSlash, setShowSlash] = useState(false);
    const [switchingModel, setSwitchingModel] = useState(false);
    const [showModelPopup, setShowModelPopup] = useState(false);
    const [modelOptions, setModelOptions] = useState([] as ModelOption[]);
    const [modelPopupIndex, setModelPopupIndex] = useState(0);
    const [loadingModels, setLoadingModels] = useState(false);
    const [slashCommands, setSlashCommands] = useState(DEFAULT_SLASH_COMMANDS as SlashCommand[]);
    const textareaRef = useRef(null);
    const modelPopupRef = useRef(null);
    const popupTypeaheadRef = useRef({ value: '', updatedAt: 0 });
    const slashRef = useRef(null);
    const modelHintRef = useRef(null);
    const dragCounterRef = useRef(0);
    const historyRef = useRef(loadComposeHistory());
    const [aborting, setAborting] = useState(false);
    const historyIndexRef = useRef(-1);
    const historyDraftRef = useRef('');

    useEffect(() => {
        const prefill = (event: Event) => {
            const command = String((event as CustomEvent)?.detail?.command || '').trim();
            if (!command) return;
            setSearchText('');
            setContent(command);
            setShowSlash(false);
            setSlashMatches([]);
            requestAnimationFrame(() => {
                const textarea = textareaRef.current;
                if (!textarea) return;
                const len = command.length;
                textarea.selectionStart = len;
                textarea.selectionEnd = len;
                textarea.focus();
                resizeTextarea();
            });
        };
        window.addEventListener('vibes:prefill-compose', prefill);
        return () => window.removeEventListener('vibes:prefill-compose', prefill);
    }, []);

    // Fetch dynamic slash commands on mount
    useEffect(() => {
        getAgentCommands()
            .then((data) => {
                const commands = normalizeSlashCommands(data);
                if (commands.length) setSlashCommands(commands);
            })
            .catch(() => {});
    }, []);

    const canSend = !loading && !uploading && (content.trim() || mediaFiles.length > 0 || fileRefs.length > 0 || messageRefs.length > 0);
    const canShareLocation = typeof window !== 'undefined'
        && typeof navigator !== 'undefined'
        && Boolean(navigator.geolocation)
        && Boolean(window.isSecureContext);
    const notificationsSupported = typeof window !== 'undefined' && typeof Notification !== 'undefined';
    const notificationsSecure = typeof window !== 'undefined' ? Boolean(window.isSecureContext) : false;
    const notificationDenied = notificationPermission === 'denied';
    const notificationsAvailable = notificationsSupported && notificationsSecure && !notificationDenied;
    const notificationActive = notificationPermission === 'granted' && notificationsEnabled;
    const notificationTitle = notificationActive ? 'Disable notifications' : 'Enable notifications';

    const providerOptions = getAvailableProviders(providers || []);
    const availableProviders = providerOptions;
    const selectedProvider = getProviderById(providerOptions, activeBackendId)
        || availableProviders[0]
        || providerOptions[0]
        || null;
    const selectedBackendId = selectableBackendId(selectedProvider, null);
    const canSwitchSelectedModels = canSwitchModels(selectedProvider);
    const canSetSelectedThinking = canSetThinking(selectedProvider);
    const modelHintLabel = activeModel ? `${activeModel}` : '';
    const thinkingLabel = (supportsThinking || canSetSelectedThinking)
        ? `Thinking: ${thinkingLevel || 'default'}`
        : '';

    const emitModelState = (payload: any) => {
        if (!payload || typeof payload !== 'object') return;
        const modelLabel = payload.model ?? payload.current;
        if (typeof onModelStateChange === 'function') {
            onModelStateChange({
                model: modelLabel ?? null,
                thinking_level: payload.thinking_level ?? null,
                supports_thinking: payload.supports_thinking,
            });
        }
        if (modelLabel && typeof onModelChange === 'function') {
            onModelChange(modelLabel);
        }
    };

    const resizeTextarea = () => {
        const textarea = textareaRef.current;
        if (!textarea) return;
        textarea.style.height = 'auto';
        textarea.style.height = Math.min(textarea.scrollHeight, 160) + 'px';
    };

    /** Update slash autocomplete matches based on current input. */
    const updateSlashAutocomplete = (value: any) => {
        if (!value.startsWith('/') || value.includes('\n')) {
            setShowSlash(false);
            setSlashMatches([]);
            return;
        }
        const prefix = value.toLowerCase().split(' ')[0];
        if (prefix.length < 1) {
            setShowSlash(false);
            setSlashMatches([]);
            return;
        }
        const matches = slashCommands.filter((cmd: any) =>
            cmd.name.startsWith(prefix) || cmd.name.replace(/-/g, '').startsWith(prefix.replace(/-/g, ''))
        );
        if (matches.length > 0 && !(matches.length === 1 && matches[0].name === prefix)) {
            setSlashMatches(matches);
            setSlashIndex(0);
            setShowSlash(true);
        } else {
            setShowSlash(false);
            setSlashMatches([]);
        }
    };

    /** Accept the currently highlighted slash command. */
    const acceptSlashCommand = (cmd: any) => {
        const current = content;
        const spaceIdx = current.indexOf(' ');
        const args = spaceIdx >= 0 ? current.slice(spaceIdx) : '';
        const newVal = cmd.name + args;
        setContent(newVal);
        setShowSlash(false);
        setSlashMatches([]);
        requestAnimationFrame(() => {
            const textarea = textareaRef.current;
            if (!textarea) return;
            const len = newVal.length;
            textarea.selectionStart = len;
            textarea.selectionEnd = len;
            textarea.focus();
            resizeTextarea();
        });
    };

    const updateValue = (value: any) => {
        setSubmitError('');
        if (searchMode) {
            setSearchText(value);
        } else {
            setContent(value);
            updateSlashAutocomplete(value);
        }
        requestAnimationFrame(resizeTextarea);
    };

    const appendToValue = (snippet: any) => {
        const current = searchMode ? searchText : content;
        const prefix = current && !current.endsWith('\n') ? '\n' : '';
        const next = `${current}${prefix}${snippet}`.trimStart();
        updateValue(next);
    };

    const extractCurrentModel = (response: any) => {
        const fromLabel = response?.command?.model_label;
        if (fromLabel) return fromLabel;
        const message = response?.command?.message;
        if (typeof message === 'string') {
            const currentMatch = message.match(/•\s+([^\n]+?)\s+\(current\)/);
            if (currentMatch?.[1]) return currentMatch[1].trim();
        }
        return null;
    };

    const runModelCommand = async (commandText: any) => {
        if (searchMode || loading || switchingModel) return;
        setSwitchingModel(true);
        try {
            const response = await sendAgentMessage('default', commandText, null, [], null, selectedBackendId || activeBackendId || null, sessionId);
            const nextModel = extractCurrentModel(response);
            emitModelState({
                model: nextModel ?? activeModel ?? null,
                thinking_level: response?.command?.thinking_level,
                supports_thinking: response?.command?.supports_thinking,
            });
            onPost?.();
            return true;
        } catch (error) {
            console.error('Failed to switch model:', error);
            alert('Failed to switch model: ' + error.message);
            return false;
        } finally {
            setSwitchingModel(false);
        }
    };

    const handleCycleModel = async () => {
        await runModelCommand('/cycle-model');
    };

    const handleCycleThinking = async () => {
        await runModelCommand('/cycle-thinking');
    };

    const handleSelectModel = async (modelLabel: any) => {
        if (!modelLabel || switchingModel) return;
        if (modelLabel !== activeModel && contextUsage?.tokens != null && contextUsage?.contextWindow != null && contextUsage.tokens > contextUsage.contextWindow) return;
        const ok = await runModelCommand(`/model ${modelLabel}`);
        if (ok) setShowModelPopup(false);
    };

    const toggleModelPopup = (event: any) => {
        event.preventDefault();
        event.stopPropagation();
        popupTypeaheadRef.current = { value: '', updatedAt: 0 };
        setShowModelPopup((prev: any) => {
            if (!prev) setModelPopupIndex(0);
            return !prev;
        });
    };

    // Typeahead keyboard handler for model popup (ported from piclaw)
    // Unified popup keyboard handler — matches piclaw's handlePopupKeyboardEvent exactly
    const handlePopupKeyboardEvent = useCallback((e: any) => {
        if (searchMode || !showModelPopup || e?.isComposing) return false;
        const consume = () => {
            e.preventDefault?.();
            e.stopPropagation?.();
        };
        const resetPopupTypeahead = () => {
            popupTypeaheadRef.current = { value: '', updatedAt: 0 };
        };
        if (e.key === 'Escape') {
            consume();
            resetPopupTypeahead();
            if (showModelPopup) setShowModelPopup(false);
            return true;
        }
        if (showModelPopup) {
            if (e.key === 'ArrowDown') {
                consume();
                resetPopupTypeahead();
                if (modelOptions.length > 0) setModelPopupIndex((idx: any) => (idx + 1) % modelOptions.length);
                return true;
            }
            if (e.key === 'ArrowUp') {
                consume();
                resetPopupTypeahead();
                if (modelOptions.length > 0) setModelPopupIndex((idx: any) => (idx - 1 + modelOptions.length) % modelOptions.length);
                return true;
            }
            if ((e.key === 'Enter' || e.key === 'Tab') && modelOptions.length > 0) {
                consume();
                resetPopupTypeahead();
                void handleSelectModel(modelOptions[Math.max(0, Math.min(modelPopupIndex, modelOptions.length - 1))]);
                return true;
            }
            if (isPopupTypeaheadKey(e) && modelOptions.length > 0) {
                consume();
                const nextBuffer = updatePopupTypeaheadBuffer(popupTypeaheadRef.current, e.key);
                popupTypeaheadRef.current = nextBuffer;
                const match = resolvePopupTypeaheadMatch(modelOptions, nextBuffer.value, modelPopupIndex);
                if (match >= 0) setModelPopupIndex(match);
                return true;
            }
        }
        return false;
    }, [
        searchMode,
        showModelPopup,
        modelOptions,
        modelPopupIndex,
        handleSelectModel,
    ]);

    const handleAbortTurn = async () => {
        if (aborting) return;
        setAborting(true);
        setSubmitError('');
        try {
            if (onAbortTurn) {
                await onAbortTurn();
            } else {
                await sendAgentMessage('default', '/abort', null, [], null, selectedBackendId || activeBackendId || null, sessionId);
            }
        } catch (error) {
            console.error('Failed to stop turn:', error);
            setSubmitError(error?.message || 'Failed to stop turn.');
        } finally {
            setAborting(false);
        }
    };

    const handleSubmit = async () => {
        if (!content.trim() && mediaFiles.length === 0 && fileRefs.length === 0 && messageRefs.length === 0) return;

        const submittedContent = content;
        setContent('');
        setLoading(true);
        setSubmitError('');
        try {
            const mediaIds: any[] = [];
            if (mediaFiles.length) {
                setUploading(true);
                setUploadProgress(0);
            }
            for (const [index, file] of mediaFiles.entries()) {
                const result = await uploadMedia(file);
                mediaIds.push(result.id);
                setUploadProgress(Math.round(((index + 1) / mediaFiles.length) * 100));
            }
            setUploading(false);
            const baseContent = submittedContent.trim();
            const fileBlock = fileRefs.length
                ? `Files:\n${fileRefs.map((path) => `- ${path}`).join('\n')}`
                : '';
            const messageBlock = messageRefs.length
                ? `Messages:\n${messageRefs.map((id) => `- ${id}`).join('\n')}`
                : '';
            const mediaBlock = mediaIds.length
                ? `Attachments:\n${mediaIds.map((id, index) => {
                    const file = mediaFiles[index];
                    const label = file?.name || `image-${index + 1}`;
                    return `- attachment:${id} (${label})`;
                }).join('\n')}`
                : '';
            const message = [baseContent, fileBlock, messageBlock, mediaBlock].filter(Boolean).join('\n\n');
            if (await onSubmitIntercept?.(message)) {
                setContent('');
                onClearFileRefs?.();
                onClearMessageRefs?.();
                setLoading(false);
                return;
            }

            const response = await sendAgentMessage('default', message, null, mediaIds, null, selectedBackendId || activeBackendId || null, sessionId);
            if (response?.error && /unknown skill/i.test(response.error)) {
                setSubmitError(response.error);
                setContent(submittedContent);
                return;
            }
            if (response?.command) {
                emitModelState({
                    model: response.command.model_label ?? activeModel ?? null,
                    thinking_level: response.command.thinking_level,
                    supports_thinking: response.command.supports_thinking,
                });
                onCommandResult?.(response.command);
            }

            if (baseContent) {
                const current = historyRef.current;
                const deduped = normaliseComposeHistory(current.filter((item: any) => item !== baseContent));
                deduped.push(baseContent);
                if (deduped.length > COMPOSE_HISTORY_MAX) {
                    deduped.splice(0, deduped.length - COMPOSE_HISTORY_MAX);
                }
                historyRef.current = deduped;
                saveComposeHistory(deduped);
                historyIndexRef.current = -1;
                historyDraftRef.current = '';
            }

            setMediaFiles([]);
            onClearFileRefs?.();
            onClearMessageRefs?.();
            if (response?.command?.action !== 'clear') {
                onPost?.();
            }
        } catch (error) {
            console.error('Failed to post:', error);
            const message = error?.message || 'Failed to send message.';
            setSubmitError(message);
            setContent((current) => current && current !== submittedContent ? `${submittedContent}\n\n${current}` : submittedContent);
        } finally {
            setLoading(false);
            setUploading(false);
        }
    };

    const handleKeyDown = (e: any) => {
        if (e.isComposing) return;
        // Popup typeahead intercepts first (model picker, etc.)
        if (handlePopupKeyboardEvent(e)) {
            return;
        }
        if (searchMode && e.key === 'Escape') {
            e.preventDefault();
            setSearchText('');
            onExitSearch?.();
            return;
        }
        // Slash autocomplete navigation
        if (showSlash && slashMatches.length > 0) {
            if (e.key === 'ArrowDown') {
                e.preventDefault();
                setSlashIndex((i: any) => (i + 1) % slashMatches.length);
                return;
            }
            if (e.key === 'ArrowUp') {
                e.preventDefault();
                setSlashIndex((i: any) => (i - 1 + slashMatches.length) % slashMatches.length);
                return;
            }
            if (e.key === 'Tab' || (e.key === 'Enter' && !e.shiftKey)) {
                e.preventDefault();
                acceptSlashCommand(slashMatches[slashIndex]);
                return;
            }
            if (e.key === 'Escape') {
                e.preventDefault();
                setShowSlash(false);
                setSlashMatches([]);
                return;
            }
        }
        if (!searchMode && (e.key === 'ArrowUp' || e.key === 'ArrowDown') && !e.metaKey && !e.ctrlKey && !e.altKey && !e.shiftKey) {
            const textarea = textareaRef.current;
            if (!textarea) return;
            const value = textarea.value || '';
            const atStart = textarea.selectionStart === 0 && textarea.selectionEnd === 0;
            const atEnd = textarea.selectionStart === value.length && textarea.selectionEnd === value.length;
            if ((e.key === 'ArrowUp' && atStart) || (e.key === 'ArrowDown' && atEnd)) {
                const history = historyRef.current;
                if (!history.length) return;
                e.preventDefault();
                let idx = historyIndexRef.current;
                if (e.key === 'ArrowUp') {
                    if (idx === -1) {
                        historyDraftRef.current = value;
                        idx = history.length - 1;
                    } else if (idx > 0) {
                        idx -= 1;
                    }
                    historyIndexRef.current = idx;
                    updateValue(history[idx] || '');
                } else {
                    if (idx === -1) return;
                    if (idx < history.length - 1) {
                        idx += 1;
                        historyIndexRef.current = idx;
                        updateValue(history[idx] || '');
                    } else {
                        historyIndexRef.current = -1;
                        updateValue(historyDraftRef.current || '');
                        historyDraftRef.current = '';
                    }
                }
                requestAnimationFrame(() => {
                    const target = textareaRef.current;
                    if (!target) return;
                    const len = target.value.length;
                    target.selectionStart = len;
                    target.selectionEnd = len;
                });
                return;
            }
        }
        if (e.key === 'Enter' && !e.shiftKey) {
            e.preventDefault();
            if (searchMode) {
                if (searchText.trim()) {
                    onSearch?.(searchText.trim());
                }
            } else {
                handleSubmit();
            }
        }
    };

    const addMediaFiles = (files: any) => {
        const list = Array.from(files || []).filter(Boolean) as File[];
        if (!list.length) return;
        setSubmitError('');
        setMediaFiles((current: any) => [...current, ...list]);
    };

    const handleFileChange = (e: any) => {
        addMediaFiles(e.target.files);
        e.target.value = '';
    };

    const removeMediaFile = (index: any) => {
        setSubmitError('');
        setMediaFiles((current: any) => current.filter((_: any, idx: any) => idx !== index));
    };

    const clearAllAttachmentRefs = () => {
        setMediaFiles([]);
        onClearFileRefs?.();
        onClearMessageRefs?.();
        setSubmitError('');
    };

    const handleDragEnter = (e: any) => {
        if (searchMode) return;
        e.preventDefault();
        e.stopPropagation();
        dragCounterRef.current += 1;
        setIsDragActive(true);
    };

    const handleDragLeave = (e: any) => {
        if (searchMode) return;
        e.preventDefault();
        e.stopPropagation();
        dragCounterRef.current = Math.max(0, dragCounterRef.current - 1);
        if (dragCounterRef.current === 0) setIsDragActive(false);
    };

    const handleDragOver = (e: any) => {
        if (searchMode) return;
        e.preventDefault();
        e.stopPropagation();
        if (e.dataTransfer) e.dataTransfer.dropEffect = 'copy';
        setIsDragActive(true);
    };

    const handleComposeDrop = (e: any) => {
        if (searchMode) return;
        e.preventDefault();
        e.stopPropagation();
        dragCounterRef.current = 0;
        setIsDragActive(false);
        addMediaFiles(e.dataTransfer?.files || []);
    };

    const handlePaste = (e: any) => {
        const items = e.clipboardData?.items;
        if (!items) return;
        const images: File[] = [];
        for (const item of items) {
            if (item.kind === 'file' && item.type.startsWith('image/')) {
                const file = item.getAsFile();
                if (file) images.push(file);
            }
        }
        if (images.length > 0) {
            e.preventDefault();
            addMediaFiles(images);
        }
    };

    const handleInput = (e: any) => {
        const value = e.target.value;
        updateValue(value);
    };

    const handleLocation = () => {
        if (!navigator.geolocation) {
            alert('Geolocation is not available in this browser.');
            return;
        }
        navigator.geolocation.getCurrentPosition(
            (pos) => {
                const { latitude, longitude, accuracy } = pos.coords;
                const coords = `${latitude.toFixed(5)}, ${longitude.toFixed(5)}`;
                const accuracyLabel = Number.isFinite(accuracy) ? ` ±${Math.round(accuracy)}m` : '';
                const mapLink = `https://maps.google.com/?q=${latitude},${longitude}`;
                const snippet = `Location: ${coords}${accuracyLabel} ${mapLink}`;
                appendToValue(snippet);
            },
            (err) => {
                const message = err?.message || 'Unable to retrieve location.';
                alert(`Location error: ${message}`);
            },
            { enableHighAccuracy: true, timeout: 10000, maximumAge: 0 }
        );
    };

    useEffect(() => {
        if (!showModelPopup) return;
        setLoadingModels(true);
        getAgentModels(sessionId)
            .then((payload: any) => {
                const models = Array.isArray(payload?.models)
                    ? payload.models
                        .map((model: any) => modelOptionLabel(model))
                        .filter((model: string, index: number, items: string[]) => model.length > 0 && items.indexOf(model) === index)
                    : [];
                setModelOptions(models);
                if (payload?.current && activeModel !== payload.current) emitModelState(payload);
            })
            .catch((error) => {
                console.warn('Failed to load model list:', error);
                setModelOptions([]);
            })
            .finally(() => setLoadingModels(false));
    }, [showModelPopup, activeModel, sessionId]);

    useEffect(() => {
        if (searchMode) setShowModelPopup(false);
    }, [searchMode]);

    // Focus model popup and scroll active item into view
    useEffect(() => {
        if (!showModelPopup) return;
        const focusActive = () => {
            const popup = modelPopupRef.current;
            const menu = popup?.querySelector?.('#vibes-model-list');
            const active = menu?.querySelector?.('.compose-model-popup-item.active');
            if (active) active.scrollIntoView({ block: 'nearest' });
            menu?.focus?.();
        };
        focusActive();
        requestAnimationFrame(focusActive);
    }, [showModelPopup, modelPopupIndex, modelOptions, loadingModels]);

    useEffect(() => {
        if (!showModelPopup) return;
        const onPointerDown = (event: any) => {
            const popup = modelPopupRef.current;
            const hint = modelHintRef.current;
            const target = event.target;
            if (popup && popup.contains(target)) return;
            if (hint && hint.contains(target)) return;
            setShowModelPopup(false);
        };
        document.addEventListener('pointerdown', onPointerDown);
        return () => document.removeEventListener('pointerdown', onPointerDown);
    }, [showModelPopup]);

    // Global keydown listener for popup typeahead (piclaw pattern)
    useEffect(() => {
        if (searchMode || !showModelPopup) return;
        const onKeyDown = (event: any) => {
            handlePopupKeyboardEvent(event);
        };
        document.addEventListener('keydown', onKeyDown, true);
        return () => document.removeEventListener('keydown', onKeyDown, true);
    }, [searchMode, showModelPopup, handlePopupKeyboardEvent]);

    return html`
        <div class="compose-box">
            ${submitError && html`
                <div class="compose-submit-error" role="alert" aria-live="assertive">${submitError}</div>
            `}
            ${uploading && html`<div role="status" aria-live="polite">${mediaFiles[mediaFiles.length - 1]?.name}<progress max="100" value=${uploadProgress}></progress></div>`}
            <div
                class=${`compose-input-wrapper${isDragActive ? ' drag-active' : ''}`}
                onDragEnter=${handleDragEnter}
                onDragOver=${handleDragOver}
                onDragLeave=${handleDragLeave}
                onDrop=${handleComposeDrop}
            >
                <div class="compose-input-main">
                    ${!searchMode && html`
                        ${queueError && html`<div role="alert" class="compose-submit-error">${queueError}</div>`}
                        <${FollowupQueue}
                            items=${queuedFollowups}
                            onRemove=${onQueueRemove}
                            onSteer=${onQueueSteer}
                            onMoveUp=${onQueueMoveUp}
                            onReturn=${async (item: QueueItem) => {
                                const removed = await onQueueRemove?.(item.row_id);
                                if (removed === false) return;
                                setContent(String(item.content || ''));
                                setSubmitError('');
                                setMediaFiles([]);
                                onClearFileRefs?.();
                                onClearMessageRefs?.();
                                requestAnimationFrame(() => {
                                    const input = textareaRef.current;
                                    input?.focus();
                                    input?.setSelectionRange?.(input.value.length, input.value.length);
                                });
                            }}
                        />
                    `}
                    ${(fileRefs.length > 0 || mediaFiles.length > 0 || messageRefs.length > 0) && html`
                        <div class="compose-file-refs">
                            ${messageRefs.map((id) => {
                                return html`
                                    <span class="compose-file-pill" title=${'Message ' + id}>
                                        <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
                                            <path d="M21 15a2 2 0 0 1-2 2H7l-4 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2z"/>
                                        </svg>
                                        <span class="compose-file-name">${'msg:' + id}</span>
                                        <button
                                            class="compose-file-remove"
                                            onClick=${(event: any) => {
                                                event.preventDefault();
                                                event.stopPropagation();
                                                onRemoveMessageRef?.(id);
                                            }}
                                            title="Remove message reference"
                                            type="button"
                                        >
                                            <svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
                                                <path d="M18 6L6 18M6 6l12 12"/>
                                            </svg>
                                        </button>
                                    </span>
                                `;
                            })}
                            ${fileRefs.map((path: FileRef) => {
                                const pathLabel = typeof path === 'string' ? path : (path.path || path.name || 'file');
                                const label = pathLabel.split('/').pop() || pathLabel;
                                return html`
                                    <span class="compose-file-pill" title=${pathLabel}>
                                        <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
                                            <path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8z"/>
                                            <polyline points="14 2 14 8 20 8"/>
                                        </svg>
                                        <span class="compose-file-name">${label}</span>
                                        <button
                                            class="compose-file-remove"
                                            onClick=${(event: any) => {
                                                event.preventDefault();
                                                event.stopPropagation();
                                                onRemoveFileRef?.(path);
                                            }}
                                            title="Remove file"
                                            type="button"
                                        >
                                            <svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
                                                <path d="M18 6L6 18M6 6l12 12"/>
                                            </svg>
                                        </button>
                                    </span>
                                `;
                            })}
                            ${mediaFiles.map((file: any, index: any) => {
                                const label = file?.name || `image-${index + 1}`;
                                return html`
                                    <span key=${label + index} class="compose-file-pill" title=${label}>
                                        <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
                                            <path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8z"/>
                                            <polyline points="14 2 14 8 20 8"/>
                                        </svg>
                                        <span class="compose-file-name">${label}</span>
                                        <button
                                            class="compose-file-remove"
                                            onClick=${(event: any) => {
                                                event.preventDefault();
                                                event.stopPropagation();
                                                removeMediaFile(index);
                                            }}
                                            title="Remove image"
                                            type="button"
                                        >
                                            <svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
                                                <path d="M18 6L6 18M6 6l12 12"/>
                                            </svg>
                                        </button>
                                    </span>
                                `;
                            })}
                            <button
                                type="button"
                                class="compose-clear-attachments-btn"
                                onClick=${clearAllAttachmentRefs}
                                title="Clear all attachments and references"
                                aria-label="Clear all attachments and references"
                            >
                                Clear all
                            </button>
                        </div>
                    `}
                    <textarea
                        ref=${textareaRef}
                        placeholder=${searchMode ? "Search (Enter to run)..." : "Message (Enter to send, Shift+Enter for newline)..."}
                        value=${searchMode ? searchText : content}
                        onInput=${handleInput}
                        onKeyDown=${handleKeyDown}
                        onPaste=${handlePaste}
                        onFocus=${onFocus}
                        onClick=${onFocus}
                        disabled=${uploading}
                        rows="1"
                    />
                    ${showSlash && slashMatches.length > 0 && html`
                        <div class="slash-autocomplete" ref=${slashRef}>
                            ${slashMatches.map((cmd: any, i: any) => html`
                                <div
                                    key=${cmd.name}
                                    class=${`slash-item${i === slashIndex ? ' active' : ''}`}
                                    onMouseDown=${(e: any) => { e.preventDefault(); acceptSlashCommand(cmd); }}
                                    onMouseEnter=${() => setSlashIndex(i)}
                                >
                                    <span class="slash-name">${cmd.name}</span>
                                    <span class="slash-desc">${cmd.description}</span>
                                </div>
                            `)}
                        </div>
                    `}
                    ${!searchMode && (providerOptions.length > 0 || activeModel || supportsThinking || canSetSelectedThinking || (contextUsage && contextUsage.percent != null)) && html`
                        <div class="compose-meta-row">
                            <${ProviderPicker}
                                providers=${providerOptions}
                                selectedProvider=${selectedProvider}
                                activeBackendId=${activeBackendId}
                                disabled=${loading || switchingModel}
                                onChange=${onBackendChange}
                            />
                            ${activeModel && canSwitchSelectedModels && html`
                                <button
                                    ref=${modelHintRef}
                                    type="button"
                                    class="compose-model-hint compose-model-hint-btn"
                                    title=${switchingModel ? 'Switching model…' : `Current model: ${modelHintLabel} (tap to open model picker)`}
                                    aria-label="Open model picker"
                                    aria-controls="vibes-model-list"
                                    onClick=${toggleModelPopup}
                                    disabled=${loading || switchingModel}
                                >
                                    ${switchingModel ? 'Switching…' : modelHintLabel}
                                </button>
                            `}
                            ${(supportsThinking || canSetSelectedThinking) && html`
                                <button
                                    type="button"
                                    class="compose-thinking-pill"
                                    title=${switchingModel ? 'Switching thinking level…' : `${thinkingLabel} (tap to cycle)`}
                                    onClick=${() => { void handleCycleThinking(); }}
                                    disabled=${loading || switchingModel}
                                >
                                    ${thinkingLevel || 'thinking'}
                                </button>
                            `}
                            ${contextUsage && contextUsage.percent != null && html`
                                <${ContextPie} usage=${contextUsage} onCompact=${onCompact} compacting=${compacting} elapsed=${compactionElapsed} />
                            `}
                        </div>
                    `}
                    ${showModelPopup && !searchMode && html`
                        <div class="compose-model-popup" ref=${modelPopupRef} tabIndex="-1" onKeyDown=${handlePopupKeyboardEvent}>
                            <div class="compose-model-popup-title">Select model</div>
                            <div id="vibes-model-list" class="compose-model-popup-menu" role="menu" aria-label="Models" tabIndex="-1">
                                ${loadingModels && html`
                                    <div class="compose-model-popup-empty">Loading models…</div>
                                `}
                                ${!loadingModels && modelOptions.length === 0 && html`
                                    <div class="compose-model-popup-empty">No models available.</div>
                                `}
                                ${!loadingModels && modelOptions.map((modelLabel: any, index: any) => html`
                                    <button
                                        key=${modelLabel}
                                        type="button"
                                        role="menuitem"
                                        tabindex=${modelPopupIndex === index ? 0 : -1}
                                        class=${`compose-model-popup-item${modelPopupIndex === index ? ' active' : ''}${activeModel === modelLabel ? ' current-model' : ''}`}
                                        onClick=${() => { void handleSelectModel(modelLabel); }}
                                        onMouseEnter=${() => setModelPopupIndex(index)}
                                        disabled=${switchingModel}
                                        aria-disabled=${modelLabel !== activeModel && contextUsage?.tokens != null && contextUsage?.contextWindow != null && contextUsage.tokens > contextUsage.contextWindow ? 'true' : undefined}
                                    >
                                        ${modelLabel}
                                    </button>
                                `)}
                            </div>
                            <div class="compose-model-popup-actions">
                                <button
                                    type="button"
                                    class="compose-model-popup-btn"
                                    onClick=${() => { void handleCycleModel(); }}
                                    disabled=${switchingModel}
                                >
                                    Next model
                                </button>
                            </div>
                        </div>
                    `}
                </div>
                <div class="compose-actions ${searchMode ? 'search-mode' : ''}">
                    <button
                        class="icon-btn search-toggle"
                        onClick=${searchMode ? onExitSearch : onEnterSearch}
                        title=${searchMode ? "Close search" : "Search"}
                    >
                        ${searchMode ? html`
                            <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2">
                                <path d="M18 6L6 18M6 6l12 12"/>
                            </svg>
                        ` : html`
                            <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2">
                                <circle cx="11" cy="11" r="8"/>
                                <path d="M21 21l-4.35-4.35"/>
                            </svg>
                        `}
                    </button>
                    ${canShareLocation && !searchMode && html`
                        <button
                            class="icon-btn location-btn"
                            onClick=${handleLocation}
                            title="Share location"
                            type="button"
                            disabled=${loading}
                        >
                            <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2">
                                <circle cx="12" cy="12" r="10" />
                                <path d="M12 2a14 14 0 0 1 0 20a14 14 0 0 1 0-20" />
                                <path d="M2 12h20" />
                            </svg>
                        </button>
                    `}
                    ${notificationsAvailable && !searchMode && html`
                        <button
                            class=${`icon-btn notification-btn${notificationActive ? ' active' : ''}`}
                            onClick=${onToggleNotifications}
                            title=${notificationTitle}
                            type="button"
                        >
                            <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2">
                                <path d="M18 8a6 6 0 1 0-12 0c0 7-3 9-3 9h18s-3-2-3-9" />
                                <path d="M13.73 21a2 2 0 0 1-3.46 0" />
                            </svg>
                        </button>
                    `}
                    ${!searchMode && onOpenSettings && html`
                        <button
                            class="icon-btn settings-btn"
                            onClick=${onOpenSettings}
                            title="Settings"
                            type="button"
                        >
                            <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2">
                                <circle cx="12" cy="12" r="3"/>
                                <path d="M19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 0 1-2.83 2.83l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 0 1-4 0v-.09A1.65 1.65 0 0 0 9 19.4a1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 0 1-2.83-2.83l.06-.06A1.65 1.65 0 0 0 4.68 15a1.65 1.65 0 0 0-1.51-1H3a2 2 0 0 1 0-4h.09A1.65 1.65 0 0 0 4.6 9a1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 0 1 2.83-2.83l.06.06A1.65 1.65 0 0 0 9 4.68a1.65 1.65 0 0 0 1-1.51V3a2 2 0 0 1 4 0v.09a1.65 1.65 0 0 0 1 1.51 1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 0 1 2.83 2.83l-.06.06A1.65 1.65 0 0 0 19.4 9a1.65 1.65 0 0 0 1.51 1H21a2 2 0 0 1 0 4h-.09a1.65 1.65 0 0 0-1.51 1z"/>
                            </svg>
                        </button>
                    `}
                    ${!searchMode && agentActive && html`
                        <button
                            class="icon-btn stop-btn"
                            onClick=${handleAbortTurn}
                            title="Stop current turn"
                            type="button"
                            disabled=${aborting}
                            aria-label="Stop current turn"
                        >
                            <svg width="18" height="18" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true">
                                <rect x="6" y="6" width="12" height="12" rx="2" />
                            </svg>
                        </button>
                    `}
                    ${!searchMode && html`
                        <label class="icon-btn" title="Attach image">
                            <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><rect x="3" y="3" width="18" height="18" rx="2" ry="2"/><circle cx="8.5" cy="8.5" r="1.5"/><polyline points="21 15 16 10 5 21"/></svg>
                            <input type="file" accept="*/*" multiple hidden onChange=${handleFileChange} />
                        </label>
                        <button
                            class="icon-btn send-btn"
                            data-testid="send-button"
                            onClick=${handleSubmit}
                            disabled=${!canSend}
                            aria-label=${uploading ? 'Uploading' : loading ? 'Sending' : 'Send (Ctrl+Enter)'}
                            title="Send (Ctrl+Enter)"
                        >
                            <svg width="18" height="18" viewBox="0 0 24 24" fill="currentColor"><path d="M2.01 21L23 12 2.01 3 2 10l15 2-15 2z"/></svg>
                        </button>
                    `}
                </div>
            </div>
        </div>
    `;
}
