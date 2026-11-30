export type ExecutionEvent = {
    sequence: number;
    thread_id: number;
    turn_id: string;
    backend_id: string;
    backend_generation: number;
    type: string;
    at: string;
    details?: Record<string, unknown>;
};

export type TimingTool = {
    id: string;
    name: string;
    start?: number;
    end?: number;
    success?: boolean;
    call?: number;
    returns_to?: number;
    requested?: number;
};

export type TimingTurn = {
    id: string;
    number?: number;
    threadId: number;
    generation: number;
    start?: number;
    end?: number;
    status: string;
    prompt?: string;
    calls: Array<{ index: number; start?: number; end?: number; request?: { start: number; end: number }; usage?: Record<string, unknown> }>;
    tools: TimingTool[];
    approvals: Array<{ index: number; requested: number; resolved?: number; status: string; tool?: string }>;
    notes: string[];
};

const ms = (value: unknown): number | undefined => {
    if (typeof value !== 'string') return undefined;
    const parsed = Date.parse(value);
    return Number.isFinite(parsed) ? parsed / 1000 : undefined;
};
const duration = (value: unknown): number | undefined => typeof value === 'number' && Number.isFinite(value) ? value / 1000 : undefined;
const detailString = (event: ExecutionEvent, key: string): string => typeof event.details?.[key] === 'string' ? event.details[key] as string : '';
const toolName = (event: ExecutionEvent): string => detailString(event, 'title') || detailString(event, 'tool_call_id') || 'Tool';

export function projectExecutionTurns(events: ExecutionEvent[]): TimingTurn[] {
    const turns = new Map<string, TimingTurn>();
    for (const event of [...events].sort((a, b) => a.sequence - b.sequence)) {
        const generation = Number(event.backend_generation) || 0;
        const key = `${event.thread_id}:${generation}:${event.turn_id}`;
        let turn = turns.get(key);
        if (!turn) {
            turn = { id: key, threadId: event.thread_id, generation, status: 'running', calls: [], tools: [], approvals: [], notes: [] };
            turns.set(key, turn);
        }
        const at = ms(event.at);
        if (Number.isFinite(at)) {
            if (!Number.isFinite(turn.start)) turn.start = at;
            turn.end = at;
        }
        const kind = detailString(event, 'type') || detailString(event, 'kind');
        const id = detailString(event, 'tool_call_id');
        let tool = id ? turn.tools.find((candidate) => candidate.id === id) : undefined;
        if (kind === 'tool_call' && id && !tool) {
            tool = { id, name: toolName(event), start: at, call: turn.calls.length - 1, requested: at };
            turn.tools.push(tool);
        }
        if (kind === 'tool_status' && id && !tool) {
            tool = { id, name: toolName(event), start: at, call: turn.calls.length - 1, requested: at };
            turn.tools.push(tool);
        }
        if (tool && kind === 'tool_result') {
            tool.end = at;
            tool.success = event.details?.is_error !== true;
            if (!Number.isFinite(tool.start) && Number.isFinite(at)) {
                const elapsed = duration(event.details?.duration_ms);
                if (Number.isFinite(elapsed)) tool.start = Math.max(0, (at as number) - (elapsed as number));
            }
        }
        if (event.type === 'agent_status' && kind === 'done') turn.status = 'done';
        if (event.type === 'agent_status' && kind === 'cancelled') turn.status = 'cancelled';
        if (event.type === 'agent_error') turn.status = 'failed';
        if (event.type === 'agent_response') turn.status = 'done';
        if (event.type === 'agent_request') {
            const requestId = detailString(event, 'request_id') || id || `approval-${event.sequence}`;
            if (detailString(event, 'type') === 'resolved') {
                const approval = [...turn.approvals].reverse().find((candidate) => candidate.status === 'pending' && candidate.tool === requestId);
                if (approval) { approval.resolved = at; approval.status = detailString(event, 'status') === 'cancelled' ? 'denied' : 'approved'; }
            } else {
                turn.approvals.push({ index: event.sequence, requested: at as number, status: 'pending', tool: requestId });
            }
        }
        if (event.type === 'agent_request_timeout') {
            const requestId = detailString(event, 'request_id') || detailString(event, 'id');
            const approval = [...turn.approvals].reverse().find((candidate) => candidate.status === 'pending' && (!requestId || candidate.tool === requestId));
            if (approval) { approval.resolved = at; approval.status = 'expired'; }
        }
    }
    return [...turns.values()].sort((a, b) => (a.start ?? Infinity) - (b.start ?? Infinity));
}
