export default function planExtension(pi: any) {
  pi.registerTool({
    name: 'plan',
    label: 'Plan',
    description: 'Read or write the current session Plan Markdown.',
    parameters: {
      type: 'object',
      properties: {
        action: { type: 'string', enum: ['read', 'write'] },
        markdown: { type: 'string' },
      },
      required: ['action'],
      additionalProperties: false,
    },
    async execute(_id: string, params: { action: 'read' | 'write'; markdown?: string }, signal: AbortSignal) {
      const base = process.env.VIBES_PI_TOOLS_URL;
      if (!base) throw new Error('Plan storage is not configured');
      const response = await fetch(new URL('/agent/plan', base), {
        method: params.action === 'read' ? 'GET' : 'PUT', signal,
        headers: { 'Content-Type': 'application/json' },
        ...(params.action === 'write' ? { body: JSON.stringify({ markdown: params.markdown || '' }) } : {}),
      });
      const result = await response.json();
      if (!response.ok) throw new Error(result.error || 'Plan failed');
      return { content: [{ type: 'text', text: params.action === 'read' ? String(result.markdown || '') : 'Plan updated' }], details: result };
    },
  });
}
