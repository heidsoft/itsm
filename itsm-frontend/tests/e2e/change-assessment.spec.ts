import { randomBytes } from 'node:crypto';
import { expect, test, type Page } from '@playwright/test';
import { loginAndReturn } from './auth-utils';

async function api(page: Page, method: string, path: string, data?: object, status = 200) {
  const csrf = method === 'GET' ? null : await page.request.get('/api/v1/csrf-token');
  const response = await page.request.fetch('/api/v1/' + path, {
    method,
    data,
    headers: csrf ? { 'X-CSRF-Token': (await csrf.json()).data.csrfToken } : {},
  });
  const result = await response.json();
  expect(response.status(), path + ' ' + result.message).toBe(status);
  if (status === 200) expect(result.code).toBe(0);
  if (status === 403) expect(result.message).not.toMatch(/^CSRF token/);
  return result.data;
}

test('普通变更由独立评估人领取，评估后才能审批', async ({ browser, page }) => {
  test.setTimeout(120_000);
  await loginAndReturn(page);
  const password = randomBytes(20).toString('hex') + 'Aa1!';
  const suffix = Date.now();
  async function createUser(name: string) {
    const username = name + suffix;
    const user = await api(page, 'POST', 'users', {
      username,
      password,
      email: username + '@example.invalid',
      name,
      role: 'admin',
    });
    const session = await browser.newPage();
    await loginAndReturn(session, username, password);
    return { session, id: user.id };
  }
  const reviewer = await createUser('reviewer');
  const approver = await createUser('approver');
  try {
    const item = await api(page, 'POST', 'changes', {
      title: '变更评估验收 ' + suffix,
      description: '评估设备巡检影响',
      justification: '业务需求',
      type: 'normal',
      priority: 'medium',
      impactScope: 'low',
      riskLevel: 'low',
    });
    const path = 'changes/' + item.id;
    await api(page, 'POST', path + '/submit', { approverIds: [approver.id] });
    await expect
      .poll(
        async () => {
          const tasks = await api(reviewer.session, 'GET', 'bpmn/tasks?pageSize=100');
          return tasks.items.find(
            (t: { businessKey: string }) => t.businessKey === 'change:' + item.id
          )?.taskDefinitionKey;
        },
        { timeout: 45000 }
      )
      .toBe('Activity_Assessment');
    const tasks = await api(reviewer.session, 'GET', 'bpmn/tasks?pageSize=100');
    const task = tasks.items.find(
      (t: { businessKey: string }) => t.businessKey === 'change:' + item.id
    );
    await api(page, 'PUT', 'bpmn/tasks/' + task.id + '/claim', {}, 403);
    await api(page, 'PUT', 'bpmn/tasks/' + task.id + '/complete', {}, 403);
    await api(approver.session, 'POST', path + '/approve', {}, 409);
    const ui = reviewer.session;
    await ui.goto('/approvals');
    const row = ui.locator('tr').filter({ has: ui.locator('a[href="/changes/' + item.id + '"]') });
    await expect(row).toContainText('变更评估');
    await row.getByRole('button', { name: /领\s*取/ }).click();
    await expect(row.getByRole('button', { name: /领\s*取/ })).toHaveCount(0);
    await row.getByRole('button', { name: /完\s*成/ }).click();
    await ui.getByRole('dialog').locator('textarea').fill('风险已评估，回滚方案可行');
    // The HTTP client refreshes a stale CSRF cookie once. Business denials must still fail.
    const decision = ui.waitForResponse(async r => {
      if (!r.url().endsWith('/tasks/' + task.id + '/decisions') || r.request().method() !== 'POST')
        return false;
      return r.status() !== 403 || !(await r.json()).message?.startsWith('CSRF token');
    });
    await ui.getByRole('button', { name: '确认完成' }).click();
    const response = await decision;
    expect(response.status()).toBe(200);
    expect((await response.json()).code).toBe(0);
    await expect(ui.getByRole('dialog')).toHaveCount(0);
    await api(page, 'POST', path + '/approve', {}, 403);
    await api(approver.session, 'POST', path + '/approve', { comment: '同意变更' });
    expect((await api(page, 'GET', path)).status).toBe('approved');
  } finally {
    await reviewer.session.context().close();
    await approver.session.context().close();
  }
});
