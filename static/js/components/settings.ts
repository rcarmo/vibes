import { html, useCallback, useEffect, useState } from '../vendor/preact-htm.js';

/**
 * Settings dialog — a tabbed modal for all app configuration.
 */

type SettingValue = string | number | boolean | null | undefined;
type SettingsMap = Record<string, SettingValue>;
type SettingsChangeHandler = (key: string, value: SettingValue) => void;
type TabId = 'general' | 'appearance' | 'models' | 'editor' | 'permissions' | 'keychain' | 'actions' | 'developer' | 'workspace';

interface TabDefinition {
    id: TabId;
    label: string;
}

interface SettingRowProps {
    label: string;
    description?: string;
    children?: unknown;
}

interface SettingsTabProps {
    settings: SettingsMap;
    onChange: SettingsChangeHandler;
}

interface SettingsDialogProps {
    open?: boolean;
    onClose: () => void;
}

interface WhitelistPayload {
    patterns?: string[];
}

interface AgentAction {
    id: string;
    label?: string;
}

interface AgentRecord {
    id: string;
    name?: string;
    actions?: AgentAction[];
}

interface AgentsPayload {
    agents?: AgentRecord[];
}

interface TestResult {
    ok: boolean;
    agent?: string;
    error?: string;
}

interface FirstRunWizardProps {
    onComplete?: () => void;
}

const TABS: TabDefinition[] = [
    { id: 'general', label: 'General' },
    { id: 'appearance', label: 'Appearance' },
    { id: 'models', label: 'Models' },
    { id: 'editor', label: 'Editor' },
    { id: 'permissions', label: 'Permissions' },
    { id: 'keychain', label: 'Keychain' },
    { id: 'actions', label: 'Quick Actions' },
    { id: 'developer', label: 'Developer' },
    { id: 'workspace', label: 'Workspace' },
];

function SettingsTabIcon({ id }: { id: TabId }) {
    const common = {
        width: 16,
        height: 16,
        viewBox: '0 0 24 24',
        fill: 'none',
        stroke: 'currentColor',
        'stroke-width': 2,
        'stroke-linecap': 'round',
        'stroke-linejoin': 'round',
        'aria-hidden': 'true',
        focusable: 'false',
    };
    switch (id) {
    case 'general':
        return html`<svg ...${common}><circle cx="12" cy="12" r="3"/><path d="M19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 0 1-2.83 2.83l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 0 1-4 0v-.09a1.65 1.65 0 0 0-1-1.51 1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 0 1-2.83-2.83l.06-.06A1.65 1.65 0 0 0 4.68 15a1.65 1.65 0 0 0-1.51-1H3a2 2 0 0 1 0-4h.09A1.65 1.65 0 0 0 4.6 9a1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 0 1 2.83-2.83l.06.06A1.65 1.65 0 0 0 9 4.68a1.65 1.65 0 0 0 1-1.51V3a2 2 0 0 1 4 0v.09a1.65 1.65 0 0 0 1 1.51 1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 0 1 2.83 2.83l-.06.06A1.65 1.65 0 0 0 19.4 9a1.65 1.65 0 0 0 1.51 1H21a2 2 0 0 1 0 4h-.09a1.65 1.65 0 0 0-1.51 1z"/></svg>`;
    case 'appearance':
        return html`<svg ...${common}><circle cx="13.5" cy="6.5" r=".5" fill="currentColor"/><circle cx="17.5" cy="10.5" r=".5" fill="currentColor"/><circle cx="8.5" cy="7.5" r=".5" fill="currentColor"/><circle cx="6.5" cy="12.5" r=".5" fill="currentColor"/><path d="M12 3a9 9 0 0 0 0 18h1.5a2.5 2.5 0 0 0 0-5H12a2 2 0 0 1 0-4h1a8 8 0 0 0 8-8.5C19.5 3.2 15.8 3 12 3z"/></svg>`;
    case 'models':
        return html`<svg ...${common}><rect x="4" y="8" width="16" height="11" rx="2"/><path d="M12 8V4"/><path d="M8 4h8"/><circle cx="9" cy="13" r="1" fill="currentColor"/><circle cx="15" cy="13" r="1" fill="currentColor"/><path d="M9 17h6"/></svg>`;
    case 'editor':
        return html`<svg ...${common}><path d="M12 20h9"/><path d="M16.5 3.5a2.12 2.12 0 0 1 3 3L7 19l-4 1 1-4Z"/></svg>`;
    case 'permissions':
        return html`<svg ...${common}><rect x="4" y="11" width="16" height="10" rx="2"/><path d="M8 11V7a4 4 0 0 1 8 0v4"/></svg>`;
    case 'actions':
        return html`<svg ...${common}><path d="m13 2-9 13h8l-1 7 9-13h-8z"/></svg>`;
    case 'developer':
        return html`<svg ...${common}><path d="m16 18 6-6-6-6"/><path d="m8 6-6 6 6 6"/><path d="m14.5 4-5 16"/></svg>`;
    case 'workspace':
        return html`<svg ...${common}><path d="M3 7a2 2 0 0 1 2-2h5l2 2h7a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z"/></svg>`;
    default:
        return null;
    }
}

function inputValue(event: Event): string {
    return (event.target as HTMLInputElement | HTMLSelectElement | null)?.value || '';
}

function inputChecked(event: Event): boolean {
    return Boolean((event.target as HTMLInputElement | null)?.checked);
}

function inputInt(event: Event, fallback = 0): number {
    const value = parseInt(inputValue(event), 10);
    return Number.isFinite(value) ? value : fallback;
}

function SettingRow({ label, description, children }: SettingRowProps) {
    return html`
        <div class="settings-row">
            <div class="settings-row-info">
                <div class="settings-row-label">${label}</div>
                ${description && html`<div class="settings-row-desc">${description}</div>`}
            </div>
            <div class="settings-row-control">${children}</div>
        </div>
    `;
}

function GeneralTab({ settings, onChange }: SettingsTabProps) {
    return html`
        <div class="settings-section">
            <h3>Agent</h3>
            <${SettingRow} label="Agent name" description="Display name for the AI assistant">
                <input type="text" value=${settings.agentName || 'Agent'}
                    onInput=${(event: Event) => onChange('agentName', inputValue(event))} />
            <//>
            <${SettingRow} label="User name" description="Your display name in the chat">
                <input type="text" value=${settings.userName || 'You'}
                    onInput=${(event: Event) => onChange('userName', inputValue(event))} />
            <//>
        </div>
        <div class="settings-section">
            <h3>Behavior</h3>
            <${SettingRow} label="Auto-scroll" description="Scroll to bottom on new messages">
                <input type="checkbox" checked=${settings.autoScroll !== false}
                    onChange=${(event: Event) => onChange('autoScroll', inputChecked(event))} />
            <//>
            <${SettingRow} label="Show timestamps" description="Display message timestamps">
                <input type="checkbox" checked=${settings.showTimestamps !== false}
                    onChange=${(event: Event) => onChange('showTimestamps', inputChecked(event))} />
            <//>
        </div>
    `;
}

function AppearanceTab({ settings, onChange }: SettingsTabProps) {
    return html`
        <div class="settings-section">
            <h3>Theme</h3>
            <${SettingRow} label="Color scheme" description="Light, dark, or system preference">
                <select value=${settings.colorScheme || 'system'}
                    onChange=${(event: Event) => onChange('colorScheme', inputValue(event))}>
                    <option value="system">System</option>
                    <option value="dark">Dark</option>
                    <option value="light">Light</option>
                </select>
            <//>
            <${SettingRow} label="Font size" description="Base font size in pixels">
                <input type="number" min="10" max="24" value=${settings.fontSize || 14}
                    onInput=${(event: Event) => onChange('fontSize', inputInt(event, 14))} />
            <//>
            <${SettingRow} label="Font family" description="Override the default system font">
                <input type="text" value=${settings.fontFamily || ''}
                    placeholder="system-ui, sans-serif"
                    onInput=${(event: Event) => onChange('fontFamily', inputValue(event))} />
            <//>
        </div>
    `;
}

function ModelsTab({ settings, onChange }: SettingsTabProps) {
    return html`
        <div class="settings-section">
            <h3>Backend Provider</h3>
            <${SettingRow} label="Default backend" description="Backend to use for new conversations">
                <input type="text" value=${settings.defaultAgent || ''}
                    placeholder="(auto-detect)"
                    onInput=${(event: Event) => onChange('defaultAgent', inputValue(event))} />
            <//>
            <${SettingRow} label="Default model" description="Model to request from the agent">
                <input type="text" value=${settings.defaultModel || ''}
                    placeholder="(agent default)"
                    onInput=${(event: Event) => onChange('defaultModel', inputValue(event))} />
            <//>
        </div>
    `;
}

function EditorTab({ settings, onChange }: SettingsTabProps) {
    return html`
        <div class="settings-section">
            <h3>Code Editor</h3>
            <${SettingRow} label="Tab size" description="Number of spaces per tab">
                <input type="number" min="1" max="8" value=${settings.tabSize || 4}
                    onInput=${(event: Event) => onChange('tabSize', inputInt(event, 4))} />
            <//>
            <${SettingRow} label="Word wrap" description="Wrap long lines in the editor">
                <input type="checkbox" checked=${settings.wordWrap !== false}
                    onChange=${(event: Event) => onChange('wordWrap', inputChecked(event))} />
            <//>
            <${SettingRow} label="Vim mode" description="Enable Vim keybindings in the editor">
                <input type="checkbox" checked=${settings.vimMode === true}
                    onChange=${(event: Event) => onChange('vimMode', inputChecked(event))} />
            <//>
        </div>
    `;
}

function DeveloperTab({ settings, onChange }: SettingsTabProps) {
    return html`
        <div class="settings-section">
            <h3>Debugging</h3>
            <${SettingRow} label="Debug mode" description="Show debug information in console">
                <input type="checkbox" checked=${settings.debugMode === true}
                    onChange=${(event: Event) => onChange('debugMode', inputChecked(event))} />
            <//>
            <${SettingRow} label="ACP wire logging" description="Log raw ACP JSON-RPC messages">
                <input type="checkbox" checked=${settings.acpWireLog === true}
                    onChange=${(event: Event) => onChange('acpWireLog', inputChecked(event))} />
            <//>
            <${SettingRow} label="Show SSE events" description="Log SSE events in browser console">
                <input type="checkbox" checked=${settings.showSSEEvents === true}
                    onChange=${(event: Event) => onChange('showSSEEvents', inputChecked(event))} />
            <//>
        </div>
    `;
}

function WorkspaceTab({ settings, onChange }: SettingsTabProps) {
    return html`
        <div class="settings-section">
            <h3>Workspace</h3>
            <${SettingRow} label="Workspace path" description="Root directory for file browsing">
                <input type="text" value=${settings.workspacePath || ''}
                    placeholder="/workspace"
                    onInput=${(event: Event) => onChange('workspacePath', inputValue(event))} />
            <//>
            <${SettingRow} label="Show hidden files" description="Display dotfiles in the explorer">
                <input type="checkbox" checked=${settings.showHidden === true}
                    onChange=${(event: Event) => onChange('showHidden', inputChecked(event))} />
            <//>
        </div>
    `;
}

function PermissionsTab() {
    const [patterns, setPatterns] = useState([] as string[]);
    const [newPattern, setNewPattern] = useState('');
    const [loading, setLoading] = useState(true);

    const loadWhitelist = useCallback(async () => {
        try {
            const resp = await fetch('/agent/whitelist');
            if (resp.ok) {
                const data = await resp.json() as WhitelistPayload;
                setPatterns(data.patterns || []);
            }
        } catch (error) { console.error('Failed to load whitelist', error); }
        setLoading(false);
    }, []);

    useEffect(() => { loadWhitelist(); }, [loadWhitelist]);

    const handleAdd = async () => {
        const pattern = newPattern.trim();
        if (!pattern) return;
        try {
            const resp = await fetch('/agent/whitelist', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ pattern }),
            });
            if (resp.ok) {
                setNewPattern('');
                loadWhitelist();
            }
        } catch (error) { console.error('Failed to add pattern', error); }
    };

    const handleRemove = async (pattern: string) => {
        try {
            await fetch('/agent/whitelist', {
                method: 'DELETE',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ pattern }),
            });
            loadWhitelist();
        } catch (error) { console.error('Failed to remove pattern', error); }
    };

    return html`
        <div class="settings-section">
            <h3>Tool Whitelist</h3>
            <p style="color: var(--text-secondary); font-size: var(--font-size-sm); margin-bottom: 12px;">
                Patterns that auto-approve agent tool requests without prompting.
            </p>
            <div style="display: flex; gap: 8px; margin-bottom: 12px;">
                <input type="text" value=${newPattern}
                    onInput=${(event: Event) => setNewPattern(inputValue(event))}
                    onKeyDown=${(event: KeyboardEvent) => event.key === 'Enter' && handleAdd()}
                    placeholder="e.g. tools/read_file, bash*"
                    style="flex: 1; padding: 6px 10px; border: 1px solid var(--border-color); border-radius: var(--radius-md); background: var(--bg-secondary); color: var(--text-primary); font-size: var(--font-size-sm);" />
                <button onClick=${handleAdd} style="padding: 6px 12px; border: 1px solid var(--border-color); border-radius: var(--radius-md); background: var(--accent-color); color: white; cursor: pointer; font-size: var(--font-size-sm);">Add</button>
            </div>
            ${loading && html`<div style="color: var(--text-secondary)">Loading...</div>`}
            ${!loading && patterns.length === 0 && html`<div style="color: var(--text-secondary); font-size: var(--font-size-sm)">No patterns configured. All tool requests will prompt.</div>`}
            ${(patterns as string[]).map((pattern: string) => html`
                <div class="settings-row">
                    <code style="font-size: var(--font-size-sm); color: var(--text-primary)">${pattern}</code>
                    <button onClick=${() => handleRemove(pattern)} style="border: none; background: none; color: var(--danger-color); cursor: pointer; font-size: 16px;" title="Remove">✕</button>
                </div>
            `)}
        </div>
    `;
}

function KeychainTab() {
    const [entries, setEntries] = useState([] as any[]);
    const [name, setName] = useState('');
    const [secret, setSecret] = useState('');
    const [username, setUsername] = useState('');
    const [type, setType] = useState('secret');
    const [revealEntry, setRevealEntry] = useState('');
    const [revealPassword, setRevealPassword] = useState('');
    const load = useCallback(async () => {
        const response = await fetch('/api/keychain');
        const data = await response.json(); setEntries(data.entries || []);
    }, []);
    useEffect(() => { void load(); }, [load]);
    const save = async () => {
        await fetch('/api/keychain', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ name, secret, username, type }) });
        setName(''); setSecret(''); setUsername(''); await load();
    };
    const remove = async (entry: string) => {
        if (!window.confirm(`Delete ${entry}?`)) return;
        const response = await fetch(`/api/keychain/${encodeURIComponent(entry)}`, { method: 'DELETE' });
        if (response.ok || response.status === 404) setEntries((prev) => prev.filter((item) => item.name !== entry));
        await load();
    };
    const reveal = async (entry: string) => {
        if (revealEntry !== entry) {
            setRevealEntry(entry);
            setRevealPassword('');
            return;
        }
        const response = await fetch(`/api/keychain/reveal?name=${encodeURIComponent(entry)}`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ password: revealPassword }) });
        const data = await response.json();
        if (!response.ok) return;
        setEntries((prev) => prev.map((item) => item.name === entry ? { ...item, secret: data.secret } : item));
        setRevealEntry(''); setRevealPassword('');
    };
    return html`<div class="settings-section"><h3>Keychain</h3>
        <${SettingRow} label="Name"><input aria-label="Entry name" value=${name} onInput=${(e: any) => setName(e.target.value)} /></${SettingRow}>
        <${SettingRow} label="Type"><select aria-label="Entry type" value=${type} onChange=${(e: any) => setType(e.target.value)}><option>secret</option><option>password</option><option>token</option><option>basic</option></select></${SettingRow}>
        <${SettingRow} label="Username"><input aria-label="Username" value=${username} onInput=${(e: any) => setUsername(e.target.value)} /></${SettingRow}>
        <${SettingRow} label="Secret"><input aria-label="Secret" type="password" value=${secret} onInput=${(e: any) => setSecret(e.target.value)} /></${SettingRow}>
        <button onClick=${save}>Add</button>
        ${(entries as any[]).map((entry) => html`<div class="settings-row"><span>${entry.name}</span>${entry.secret && html`<code>${entry.secret}</code>`}${revealEntry === entry.name && html`<input type="password" aria-label="Keychain password" value=${revealPassword} onInput=${(e: any) => setRevealPassword(e.target.value)} onKeyDown=${(e: any) => e.key === 'Enter' && reveal(entry.name)} />`}<button onClick=${() => reveal(entry.name)}>Show</button><button onClick=${() => remove(entry.name)}>Delete</button></div>`)}
    </div>`;
}

function QuickActionsTab() {
    const [agents, setAgents] = useState([] as AgentRecord[]);
    const [loading, setLoading] = useState(true);

    useEffect(() => {
        fetch('/agents')
            .then((response) => response.json())
            .then((data: AgentRecord[] | AgentsPayload) => {
                const list = Array.isArray(data) ? data : data.agents || [];
                setAgents(list);
            })
            .catch(() => {})
            .finally(() => setLoading(false));
    }, []);

    const triggerAction = async (agentId: string, actionId: string) => {
        try {
            await fetch(`/agent/${agentId}/action/${actionId}`, { method: 'POST' });
        } catch (error) { console.error('Action failed', error); }
    };

    return html`
        <div class="settings-section">
            <h3>Quick Actions</h3>
            <p style="color: var(--text-secondary); font-size: var(--font-size-sm); margin-bottom: 12px;">
                Custom endpoints configured in config/endpoints.json. Actions are triggered against the active agent.
            </p>
            ${loading && html`<div style="color: var(--text-secondary)">Loading...</div>`}
            ${!loading && agents.length === 0 && html`<div style="color: var(--text-secondary); font-size: var(--font-size-sm)">No agents configured.</div>`}
            ${(agents as AgentRecord[]).map((agent: AgentRecord) => html`
                <div style="margin-bottom: 12px">
                    <div style="font-weight: 600; color: var(--text-primary); margin-bottom: 4px">${agent.name || agent.id}</div>
                    ${(agent.actions || []).length === 0
                        ? html`<div style="color: var(--text-secondary); font-size: var(--font-size-xs)">No actions available</div>`
                        : (agent.actions || []).map((action: AgentAction) => html`
                            <button onClick=${() => triggerAction(agent.id, action.id)}
                                style="margin: 2px 4px 2px 0; padding: 4px 10px; border: 1px solid var(--border-color); border-radius: var(--radius-md); background: var(--bg-secondary); color: var(--text-primary); cursor: pointer; font-size: var(--font-size-sm);">
                                ${action.label || action.id}
                            </button>
                        `)
                    }
                </div>
            `)}
        </div>
    `;
}

const TAB_COMPONENTS: Record<TabId, (props: SettingsTabProps) => unknown> = {
    general: GeneralTab,
    appearance: AppearanceTab,
    models: ModelsTab,
    editor: EditorTab,
    permissions: PermissionsTab,
    keychain: KeychainTab,
    actions: QuickActionsTab,
    developer: DeveloperTab,
    workspace: WorkspaceTab,
};

const STORAGE_KEY = 'vibes-settings';

function loadSettings(): SettingsMap {
    try {
        const raw = localStorage.getItem(STORAGE_KEY);
        return raw ? JSON.parse(raw) as SettingsMap : {};
    } catch {
        return {};
    }
}

function saveSettings(settings: SettingsMap): void {
    localStorage.setItem(STORAGE_KEY, JSON.stringify(settings));
}

export function SettingsDialog({ open, onClose }: SettingsDialogProps) {
    const [activeTab, setActiveTab] = useState('general' as TabId);
    const [settings, setSettings] = useState(loadSettings);

    const handleChange = useCallback((key: string, value: SettingValue) => {
        setSettings((prev: SettingsMap) => {
            const next = { ...prev, [key]: value };
            saveSettings(next);
            // Apply immediate effects.
            if (key === 'colorScheme') {
                document.documentElement.setAttribute('data-theme', value === 'system' ? '' : String(value || ''));
            }
            if (key === 'fontSize') {
                document.documentElement.style.setProperty('--font-size-md', `${value}px`);
            }
            return next;
        });
    }, []);

    useEffect(() => {
        if (!open) return;
        const handleEsc = (event: KeyboardEvent) => { if (event.key === 'Escape') onClose(); };
        document.addEventListener('keydown', handleEsc);
        return () => document.removeEventListener('keydown', handleEsc);
    }, [open, onClose]);

    if (!open) return null;

    const TabComponent = TAB_COMPONENTS[activeTab as TabId] || GeneralTab;

    return html`
        <div class="settings-overlay" onClick=${onClose}>
            <div class="settings-dialog" data-testid="settings-dialog" onClick=${(event: MouseEvent) => event.stopPropagation()}>
                <div class="settings-sidebar">
                    <div class="settings-sidebar-title">Settings</div>
                    ${TABS.map((tab) => html`
                        <button
                            class="settings-tab-btn ${activeTab === tab.id ? 'active' : ''}"
                            onClick=${() => setActiveTab(tab.id)}
                        >
                            <span class="settings-tab-icon"><${SettingsTabIcon} id=${tab.id} /></span>
                            <span>${tab.label}</span>
                        </button>
                    `)}
                </div>
                <div class="settings-content">
                    <div class="settings-content-header">
                        <h2>${TABS.find((tab) => tab.id === activeTab)?.label || 'Settings'}</h2>
                        <button class="settings-close-btn" onClick=${onClose}>✕</button>
                    </div>
                    <div class="settings-content-body">
                        <${TabComponent} settings=${settings} onChange=${handleChange} />
                    </div>
                </div>
            </div>
        </div>
    `;
}

export function getSettings(): SettingsMap {
    return loadSettings();
}

const OOBE_KEY = 'vibes-oobe-done';

export function FirstRunWizard({ onComplete }: FirstRunWizardProps) {
    const [agentName, setAgentName] = useState('');
    const [testing, setTesting] = useState(false);
    const [testResult, setTestResult] = useState(null as TestResult | null);
    const [required, setRequired] = useState(!localStorage.getItem(OOBE_KEY));

    useEffect(() => {
        if (!required) return;
        const controller = new AbortController();
        fetch('/health', {signal: controller.signal})
            .then(response => response.ok ? response.json() : null)
            .then((data: any) => {
                if (data?.first_run_required === false) {
                    localStorage.setItem(OOBE_KEY, '1');
                    setRequired(false);
                }
            })
            .catch(() => {});
        return () => controller.abort();
    }, [required]);

    if (!required) return null;

    const handleTest = async () => {
        setTesting(true);
        setTestResult(null);
        try {
            const resp = await fetch('/health');
            if (resp.ok) {
                const data = await resp.json() as { agent?: string };
                setTestResult({ ok: true, agent: data.agent || 'connected' });
            } else {
                setTestResult({ ok: false, error: `Server returned ${resp.status}` });
            }
        } catch (error) {
            setTestResult({ ok: false, error: error instanceof Error ? error.message : String(error) });
        }
        setTesting(false);
    };

    const handleFinish = () => {
        if (agentName) {
            const settings = loadSettings();
            settings.agentName = agentName;
            saveSettings(settings);
        }
        localStorage.setItem(OOBE_KEY, '1');
        setRequired(false);
        onComplete?.();
    };

    return html`
        <div class="settings-overlay">
            <div class="settings-dialog" style="max-width: 480px; height: auto; max-height: 400px;" onClick=${(event: MouseEvent) => event.stopPropagation()}>
                <div class="settings-content" style="width: 100%">
                    <div class="settings-content-header">
                        <h2>Welcome to Vibes 🌟</h2>
                    </div>
                    <div class="settings-content-body">
                        <div class="settings-section">
                            <p style="color: var(--text-secondary); margin-bottom: 16px;">Let's make sure everything is connected.</p>
                            <${SettingRow} label="Agent name" description="Give your AI assistant a name">
                                <input type="text" value=${agentName} placeholder="Agent"
                                    onInput=${(event: Event) => setAgentName(inputValue(event))} />
                            <//>
                            <div style="margin-top: 16px; display: flex; gap: 8px; align-items: center;">
                                <button onClick=${handleTest} disabled=${testing}
                                    style="padding: 8px 16px; border: 1px solid var(--border-color); border-radius: var(--radius-md); background: var(--accent-color); color: white; cursor: pointer;">
                                    ${testing ? 'Testing...' : 'Test Connection'}
                                </button>
                                ${testResult?.ok && html`<span style="color: #4ec9b0;">✓ Connected (${testResult.agent})</span>`}
                                ${testResult && !testResult.ok && html`<span style="color: var(--danger-color);">✗ ${testResult.error}</span>`}
                            </div>
                        </div>
                        <div style="margin-top: 20px; display: flex; justify-content: flex-end; gap: 8px;">
                            <button onClick=${handleFinish}
                                style="padding: 8px 20px; border: none; border-radius: var(--radius-md); background: var(--accent-color); color: white; cursor: pointer; font-weight: 500;">
                                ${testResult?.ok ? 'Get Started' : 'Skip'}
                            </button>
                        </div>
                    </div>
                </div>
            </div>
        </div>
    `;
}
