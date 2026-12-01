import { test, expect } from '../fixtures';
import { randomUUID } from 'node:crypto';

async function editor(page: any) {
  const plan = page.getByRole('region', { name: /checklist editor/i }).getByRole('textbox');
  await expect(async () => {
    if (!(await plan.isVisible())) await page.getByRole('button', { name: /^Show plan/i }).click();
    await expect(plan).toBeVisible({ timeout: 1000 });
  }).toPass({ timeout: 10000 });
  return plan;
}

test('@ux-shared-010 Reject stale Plan revisions and preserve local text', async ({ page, runtime }) => {
  const n = randomUUID().slice(0, 8);
  const session = await runtime.newSession();
  await page.goto(session.url);
  const plan = await editor(page);
  await plan.click();
  await page.keyboard.type(`- [ ] first ${n}`);
  await page.getByRole('button', { name: 'Save', exact: true }).click();
  const url = `${runtime.baseUrl}/agent/plan?session_id=${encodeURIComponent(session.id)}`;
  const first = await (await page.request.get(url)).json();
  const conflict = await page.request.put(url, { data: { markdown: `- [ ] stale ${n}`, expected_revision: first.revision - 1, request_id: `stale-${n}` } });
  expect(conflict.status()).toBe(409);
  const body = await conflict.json();
  expect(body.code).toBe('revision_conflict');
  expect(body.plan.markdown).toContain(`first ${n}`);
  const replay = await page.request.put(url, { data: { markdown: `- [x] first ${n}`, expected_revision: first.revision, request_id: `same-${n}` } });
  expect(replay.ok()).toBe(true);
  const replay2 = await page.request.put(url, { data: { markdown: `- [x] first ${n}`, expected_revision: first.revision, request_id: `same-${n}` } });
  expect(replay2.ok()).toBe(true);
  const stored = await (await page.request.get(url)).json();
  expect(stored.revision).toBe(first.revision + 1);
  await expect.poll(async () => (await plan.innerText()).trim()).toContain(`first ${n}`);
});
