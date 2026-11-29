export default function openFileExtension(pi: any) {
  pi.registerTool({
    name: 'open_file',
    label: 'View workspace file',
    description: 'Ask the current Vibes browser session to open a workspace text file.',
    parameters: {
      type: 'object',
      properties: { path: { type: 'string' }, target: { type: 'string', enum: ['tab'] } },
      required: ['path'],
      additionalProperties: false,
    },
    async execute(_id, params, signal) {
      const base = process.env.VIBES_PI_TOOLS_URL;
      if (!base) throw new Error('File viewing is not configured');
      const response = await fetch(new URL('/agent/open-file', base), {
        method: 'POST', signal, headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(params),
      });
      const result = await response.json();
      if (!response.ok) throw new Error(result.error || 'File viewing failed');
      return { content: [{ type: 'text', text: JSON.stringify(result) }], details: result };
    },
  });
}
