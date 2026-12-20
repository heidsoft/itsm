import { expect, test } from '@playwright/test';

test.use({ trace: 'off', video: 'off', screenshot: 'off' });

test('空库初始化后，管理员可登录、建单、接单、解决并关闭工单', async ({ page }) => {
  test.skip(process.env.ITSM_E2E_ISOLATED_STACK !== '1', '仅允许在一次性隔离栈写入工单');
  test.setTimeout(120_000);
  const password = process.env.E2E_ADMIN_PASSWORD;
  if (!password) throw new Error('缺少隔离栈 E2E_ADMIN_PASSWORD');

  const post = async (path: string) => {
    // 观察 httpClient 自身的一次令牌刷新。测试不重发请求，权限拒绝和二次失败必须立即报错。
    let original: string | null | undefined;
    const response = await page.waitForResponse(async res => {
      const request = res.request();
      if (request.method() !== 'POST' || new URL(res.url()).pathname !== '/api/v1' + path) {
        return false;
      }
      if (original !== undefined || !path.startsWith('/tickets/workflow/') || res.status() !== 403) {
        return true;
      }
      const error = await res.json().catch(() => null);
      if (error?.code !== 403 || error?.message !== 'CSRF token mismatch') return true;
      original = request.postData();
      return false;
    });
    if (original !== undefined && response.request().postData() !== original) {
      throw new Error(`${path} 刷新令牌后请求体发生变化`);
    }
    expect(response.status(), path).toBe(200);
    expect((await response.json()).code, path).toBe(0);
  };

  await page.goto('/login?redirect=/tickets/create');
  await page.locator('input.ant-input').first().fill('admin');
  await page.locator('input[type=password]').fill(password);
  await Promise.all([post('/auth/login'), page.locator('button[type=submit]').click()]);
  await page.getByTestId('ticket-title-input').fill('隔离环境工单流转验收', { timeout: 45000 });
  await page.getByTestId('ticket-description-input').fill('验证初始化后工单可正常处理');
  await Promise.all([post('/tickets'), page.getByTestId('ticket-submit-button').click()]);
  await page.waitForURL(/\/tickets\/\d+$/);
  const ticketPath = new URL(page.url()).pathname;
  const accept = page.getByRole('button', { name: /^接\s*单$/ });
  await expect(accept).toBeEnabled({ timeout: 30000 });
  await Promise.all([post('/tickets/workflow/accept'), accept.click()]);

  for (const [name, action] of [[/^解\s*决$/, 'resolve'], [/^关\s*闭$/, 'close']] as const) {
    await page.locator('button').filter({ hasText: name }).click();
    const dialog = page.getByRole('dialog');
    await dialog.locator('textarea').fill('处理完成，确认结果');
    await Promise.all([
      post('/tickets/workflow/' + action),
      dialog.getByRole('button', { name: /确\s*认/ }).click(),
    ]);
    await expect(dialog).toBeHidden();
  }

  await page.reload();
  const response = await page.request.get('/api/v1' + ticketPath + '/workflow/state-v2');
  expect(response.status()).toBe(200);
  expect(await response.json()).toMatchObject({ code: 0, data: { currentStatus: 'closed' } });
});
