/** Execution trace disclosure, bounded to the Go runtime's committed event model. */
import { test, expect } from '../fixtures';
import { gateName } from '../runtime';
import { randomUUID } from 'node:crypto';

test('@ux-original-027 Inspect committed execution timing after reload', async ({ page, runtime, sel }) => {
  const n = randomUUID().slice(0, 8);
  await page.goto((await runtime.newSession()).url);
  const input = page.locator(sel('composeInput'));
  const command = JSON.stringify({ command: `echo trace-${n}` });
  await input.fill(`[tool:${runtime.toolName('shell')} ${command}][after-tool:trace-done-${n}] inspect ${n}`);
  await input.press('Enter');
  await expect(page.locator(sel('agentPost')).filter({ hasText: `trace-done-${n}` })).toHaveCount(1, { timeout: 20_000 });
  await page.reload();
  const post = page.locator(sel('agentPost')).filter({ hasText: `trace-done-${n}` });
  await expect(post).toHaveCount(1);
  await post.locator('.post-menu-btn').focus();
  await post.getByRole('button', { name: 'Execution', exact: true }).click();
  const trace = page.getByRole('dialog', { name: 'Execution timeline' });
  await expect(trace).toBeVisible();
  await expect(trace.getByRole('group', { name: /Timing chart/ })).toBeAttached();
  await expect(trace.locator('.execution-events')).toContainText('done');
  await expect(trace.getByText(/committed event/)).toBeVisible();
  await trace.getByRole('button', { name: 'Zoom in' }).click();
  await expect(trace.getByText('50 px/s', { exact: true })).toBeVisible();
  await trace.getByRole('button', { name: 'Close execution' }).click();
  await expect(trace).toBeHidden();
  await expect(page.locator(sel('agentPost')).filter({ hasText: `trace-done-${n}` })).toHaveCount(1);
});
