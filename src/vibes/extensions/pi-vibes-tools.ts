import type { ExtensionAPI } from "@mariozechner/pi-coding-agent";
import { Type } from "@sinclair/typebox";
export default function (pi: ExtensionAPI) {
  // Execute through the owner-scoped Python runner. No prepared credentials cross
  // the bridge; fetch abort closes the request and cancels its server-side process.
  pi.registerTool({
    name: 'bash', label: 'Bash',
    description: 'Run a shell command in the workspace with Settings overrides. Keychain secrets are injected only for literal variable references ($NAME, ${NAME}, $env:NAME, %NAME%) or keychain:name placeholders. Prefer variable references; placeholders are literal shell-source substitution.',
    parameters: Type.Object({ command: Type.String(), timeout: Type.Optional(Type.Number()) }),
    async execute(toolCallId, params, signal, onUpdate) {
      const base = process.env.VIBES_PI_TOOLS_URL;
      const token = process.env.VIBES_ATTACHMENT_TOKEN;
      if (!base || !token) throw new Error('Vibes shell bridge is not configured');
      const body: { command: string; tool_call_id: string; timeout?: number } = { command: params.command, tool_call_id: toolCallId };
      if (params.timeout != null) body.timeout = params.timeout;
      const response = await fetch(new URL('/internal/agent-tools/shell', base), {
        method: 'POST', signal,
        headers: { 'Content-Type': 'application/json', 'Authorization': 'Bearer ' + token },
        body: JSON.stringify(body),
      });
      if (!response.ok) throw new Error('Vibes shell execution failed');
      const result = await response.json();
      if (signal?.aborted) throw new Error('Shell command cancelled');
      const failed = result.exit_code !== 0;
      return {
        content: [{ type: 'text', text: result.stdout || (failed ? `Command exited with code ${result.exit_code}` : '(no output)') }],
        details: { exit_code: result.exit_code },
        isError: failed,
      };
    },
  });
  pi.registerTool({
    name: 'send_dashboard_widget', label: 'Dashboard widget',
    description: 'Post a self-contained HTML dashboard to this conversation. The shared UI renders it in a sandboxed iframe; use window.piclawWidget for host interactions.',
    parameters: Type.Object({ html: Type.String(), title: Type.Optional(Type.String()),
      description: Type.Optional(Type.String()), interactive: Type.Optional(Type.Boolean()) }),
    async execute(toolCallId, params, signal) {
      const base = process.env.VIBES_PI_TOOLS_URL;
      const token = process.env.VIBES_ATTACHMENT_TOKEN;
      if (!base || !token) throw new Error('Vibes widget bridge is not configured');
      const body = Object.fromEntries(Object.entries(params).filter(([, value]) => value != null));
      const response = await fetch(new URL('/internal/agent-tools/dashboard-widget', base), {
        method: 'POST', signal,
        headers: { 'Content-Type': 'application/json', 'Authorization': 'Bearer ' + token },
        body: JSON.stringify({ ...body, request_id: toolCallId }),
      });
      if (!response.ok) throw new Error('Widget delivery failed');
      const result = await response.json();
      return { content: [{ type: 'text', text: JSON.stringify(result) }], details: { widget: result } };
    },
  });
  pi.registerTool({
    name: "plan",
    label: "Session Plan",
    description: "Read or update the current session's persistent Plan sidebar. Actions read/write/update/patch/edit share the browser's revision-safe store. Supply expected_revision to guard a previously read snapshot. If omitted, this tool reads the current revision once and makes one conditional write; conflicts are never retried. Never choose a session. At most one item is in_progress; max 128 KiB. Patch indexes are 1-based; use index OR a unique match. Edit anchors must occur exactly once.",
    parameters: Type.Object({
      action: Type.String({ enum: ["read", "write", "update", "patch", "edit"] }),
      expected_revision: Type.Optional(Type.Integer({ minimum: 0 })),
      markdown: Type.Optional(Type.String()),
      plan: Type.Optional(Type.Array(Type.Object({ step: Type.String(), status: Type.String({ enum: ["pending", "in_progress", "completed"] }) }))),
      patches: Type.Optional(Type.Array(Type.Object({
        operation: Type.String({ enum: ["add", "update", "remove"] }),
        index: Type.Optional(Type.Integer({ minimum: 1 })), match: Type.Optional(Type.String()),
        step: Type.Optional(Type.String()), status: Type.Optional(Type.String({ enum: ["pending", "in_progress", "completed"] })),
        position: Type.Optional(Type.String({ enum: ["start", "end"] })),
      }))),
      edits: Type.Optional(Type.Array(Type.Object({
        operation: Type.Optional(Type.String({ enum: ["replace", "delete", "insert_before", "insert_after", "append", "prepend"] })),
        oldText: Type.Optional(Type.String()), newText: Type.Optional(Type.String()),
        anchorText: Type.Optional(Type.String()), text: Type.Optional(Type.String()),
      }))),
    }),
    async execute(_toolCallId, params, signal) {
      const base = process.env.VIBES_PI_TOOLS_URL;
      const token = process.env.VIBES_ATTACHMENT_TOKEN;
      if (!base || !token) throw new Error("Vibes Plan service is not configured");
      // Providers may materialise every optional property as an empty value.
      // Serialize only this action's schema fields; scope is never accepted here.
      const fields = { read: [], write: ['markdown'], update: ['plan'], patch: ['patches'], edit: ['edits'] };
      const allowed = new Set(['action', 'expected_revision', ...(fields[params.action] || [])]);
      const payload: Record<string, unknown> = Object.fromEntries(Object.entries(params).filter(([key, value]) => allowed.has(key) && value !== null && value !== undefined));
      if (params.action !== 'read' && payload.expected_revision === undefined) {
        const read = await fetch(new URL('/internal/agent-tools/plan', base), {
          method: 'POST', signal,
          headers: { 'Content-Type': 'application/json', 'Authorization': 'Bearer ' + token },
          body: JSON.stringify({ action: 'read' }),
        });
        const snapshot = await read.json();
        if (!read.ok || !Number.isSafeInteger(snapshot.revision) || snapshot.revision < 0) throw new Error('Plan revision unavailable');
        payload.expected_revision = snapshot.revision;
      }
      const response = await fetch(new URL('/internal/agent-tools/plan', base), {
        method: 'POST', signal,
        headers: { 'Content-Type': 'application/json', 'Authorization': 'Bearer ' + token },
        body: JSON.stringify(payload),
      });
      const result = await response.json();
      if (!response.ok) throw new Error(result.error || 'Plan operation failed');
      return { content: [{ type: 'text', text: JSON.stringify(result) }], details: result };
    },
  });
  pi.registerTool({
    name: "open_file",
    label: "View workspace file",
    description: "Ask the browser in the current chat to open a workspace text file. Success requires browser acknowledgement; disconnected or inactive chats may remain unacknowledged.",
    parameters: Type.Object({ path: Type.String(), target: Type.Optional(Type.Literal('tab')) }),
    async execute(_id, params, signal) {
      const base = process.env.VIBES_PI_TOOLS_URL;
      const token = process.env.VIBES_ATTACHMENT_TOKEN;
      if (!base || !token) throw new Error('File viewing is not configured');
      const response = await fetch(new URL('/internal/agent-tools/open-file', base), {
        method: 'POST', signal, headers: { 'Content-Type': 'application/json', Authorization: 'Bearer ' + token },
        body: JSON.stringify(params),
      });
      const result = await response.json();
      if (!response.ok) throw new Error(result.error || 'File viewing failed');
      return { content: [{ type: 'text', text: JSON.stringify(result) }], details: result };
    },
  });
  pi.registerTool({
    name: "messages",
    label: "Vibes Messages",
    description: "Retrieve referenced Vibes messages by row ID or search message text in the current Vibes session. Use this whenever the prompt contains a Messages section or msg:<id> reference.",
    parameters: Type.Object({
      action: Type.Union([Type.Literal("get"), Type.Literal("search")]),
      row_ids: Type.Optional(Type.Array(Type.Integer({ minimum: 1 }), { minItems: 1, maxItems: 50 })),
      query: Type.Optional(Type.String({ minLength: 1, maxLength: 500 })),
      limit: Type.Optional(Type.Integer({ minimum: 1, maximum: 50 })),
      before_row: Type.Optional(Type.Integer({ minimum: 1 })),
      after_row: Type.Optional(Type.Integer({ minimum: 1 })),
      context_before: Type.Optional(Type.Integer({ minimum: 0, maximum: 20 })),
      context_after: Type.Optional(Type.Integer({ minimum: 0, maximum: 20 })),
      chat_jid: Type.Optional(Type.String({ description: 'Default is the current chat. Explicit gi:<session> or * requires the trusted single-user read policy.' })),
    }),
    async execute(_toolCallId, params, signal) {
      const base = process.env.VIBES_PI_TOOLS_URL;
      const token = process.env.VIBES_ATTACHMENT_TOKEN;
      if (!base || !token) throw new Error('Vibes message access is not configured');
      const response = await fetch(new URL("/internal/pi-tools/messages", base), {
        method: "POST", signal,
        headers: { "content-type": "application/json", Authorization: 'Bearer ' + token },
        body: JSON.stringify(Object.fromEntries(Object.entries(params).filter(([, value]) => value !== null && value !== undefined))),
      });
      if (!response.ok) throw new Error(`Vibes message access failed (${response.status})`);
      const result = await response.json();
      const rows = result.messages || [];
      const transcript = [`Found ${rows.length} messages`, ...rows.map(row => `[${row.row_id}] ${row.sender || row.type || 'Unknown'}: ${row.content}${row.content_truncated ? '\n[content truncated]' : ''}`), result.has_more ? `More messages available; next_before_row=${result.next_before_row}` : 'End of bounded results'].join('\n');
      return { content: [{ type: "text", text: transcript }], details: result };
    },
  });

  pi.registerTool({
    name: "vibes_attach_file",
    label: "Attach file to timeline",
    description: "Attach a workspace image or file (up to 10 MB) to the current chat. Stores and posts it immediately, returning a media ID and attachment: reference. Do not return base64 or copy the tool result into the final response. Raster images display inline; SVG and other files are downloads.",
    parameters: Type.Object({
      path: Type.String({ description: "Workspace-relative or absolute path inside the workspace" }),
      name: Type.Optional(Type.String()),
      content_type: Type.Optional(Type.String()),
      mimeType: Type.Optional(Type.String({ description: "Legacy alias for content_type" })),
      kind: Type.Optional(Type.String({ enum: ["image", "file"] })),
      maxBytes: Type.Optional(Type.Integer({ minimum: 1, maximum: 10485760 })),
    }),
    async execute(toolCallId, params, signal) {
      const base = process.env.VIBES_PI_TOOLS_URL;
      const token = process.env.VIBES_ATTACHMENT_TOKEN;
      if (!base || !token) throw new Error("Vibes attachment service is not configured");
      const { mimeType, maxBytes, ...fields } = params;
      const response = await fetch(new URL('/internal/agent-tools/attach-file', base), {
        method: "POST", signal,
        headers: { "Content-Type": "application/json", "Authorization": 'Bearer ' + token },
        body: JSON.stringify({ ...fields, content_type: fields.content_type || mimeType, max_bytes: maxBytes, request_id: toolCallId }),
      });
      const data = await response.json();
      if (!response.ok) throw new Error(data.error || "Attachment delivery failed");
      return { content: [{ type: "text", text: JSON.stringify(data) }], details: { attachment: data } };
    },
  });
}
