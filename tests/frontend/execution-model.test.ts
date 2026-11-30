import { describe, expect, test } from 'bun:test';
import { projectExecutionTurns } from '../../static/js/features/execution/execution-model.ts';

const base = {
  sequence: 1,
  thread_id: 7,
  turn_id: 'turn-1',
  backend_id: 'codex',
  backend_generation: 3,
  at: '2026-11-30T20:00:00.000Z',
};

describe('execution projection', () => {
  test('groups generations, orders events and preserves unknown tool ends as points', () => {
    const turns = projectExecutionTurns([
      { ...base, sequence: 3, type: 'agent_status', details: { type: 'tool_result', tool_call_id: 'tool-1', title: 'shell', duration_ms: 2500, is_error: false }, at: '2026-11-30T20:00:03.000Z' },
      { ...base, sequence: 1, type: 'agent_status', details: { type: 'tool_call', tool_call_id: 'tool-1', title: 'shell' } },
      { ...base, sequence: 2, backend_generation: 4, turn_id: 'turn-2', type: 'agent_status', details: { type: 'tool_call', tool_call_id: 'tool-2', title: 'read' }, at: '2026-11-30T20:00:01.000Z' },
      { ...base, sequence: 4, type: 'agent_status', details: { type: 'cancelled' }, at: '2026-11-30T20:00:04.000Z' },
    ]);
    expect(turns).toHaveLength(2);
    expect(turns[0].id).toBe('7:3:turn-1');
    expect(turns[0].tools[0]).toMatchObject({ id: 'tool-1', name: 'shell', success: true });
    expect(turns[0].tools[0].end! - turns[0].tools[0].start!).toBeCloseTo(3, 6);
    expect(turns[0].status).toBe('cancelled');
    expect(turns[1].tools[0].end).toBeUndefined();
  });

  test('closes approval bands from committed request and resolution events', () => {
    const turns = projectExecutionTurns([
      { ...base, sequence: 1, type: 'agent_request', details: { type: 'requested', request_id: 'approval-1' } },
      { ...base, sequence: 2, type: 'agent_request', details: { type: 'resolved', request_id: 'approval-1', status: 'allow_once' }, at: '2026-11-30T20:00:01.250Z' },
    ]);
    expect(turns[0].approvals).toHaveLength(1);
    expect(turns[0].approvals[0].status).toBe('approved');
    expect(turns[0].approvals[0].resolved! - turns[0].approvals[0].requested).toBeCloseTo(1.25, 6);
  });

  test('deduplicates tool lifecycle by stable id without changing sequence order', () => {
    const turns = projectExecutionTurns([
      { ...base, sequence: 1, type: 'agent_status', details: { type: 'tool_call', tool_call_id: 'same', title: 'bash' } },
      { ...base, sequence: 2, type: 'agent_status', details: { type: 'tool_status', tool_call_id: 'same', title: 'bash', status: 'running' } },
      { ...base, sequence: 3, type: 'agent_status', details: { type: 'tool_result', tool_call_id: 'same', title: 'bash', is_error: true } },
    ]);
    expect(turns[0].tools).toHaveLength(1);
    expect(turns[0].tools[0].success).toBe(false);
  });
});
