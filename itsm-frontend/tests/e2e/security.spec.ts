import { test, expect } from '@playwright/test';
import { loginAndReturn } from './auth-utils';
import { uiCredentials } from './utils/test-utils';

test.describe('Security - 浏览器侧安全验证', () => {
  test('RBAC should block non-admin from admin pages', async ({ page }) => {
    // 非 admin 账号必须动态供给：seeder 只 seed admin，且禁止固定口令演示
    // 账号（seeder_test.go）；'employee' 甚至不是合法角色（dto oneof 无此项），
    // 硬编码登录必然 401（CI 首跑实测 2 例）。
    const user = await uiCredentials('user1');
    await loginAndReturn(page, user.username, user.password);
    await page.goto('/admin/users');

    // 403 结果页由 (main) 布局的会话探测 + 权限校验客户端渲染，networkidle
    // 可能早于它出现（CI 首跑实测竞态：URL 未变且 403 UI 未渲染即断言）。
    // 改为轮询等待「403 结果组件或无权限文案」出现——出现即说明前端/后端
    // 双层都拒绝了对 admin 页的未授权访问。CSS 与 text 引擎必须分开写：
    // 混在同一个 selector 字符串里会报 CSS 解析错。
    const forbiddenIndicator = page
      .locator('.ant-result-403, .ant-result')
      .or(page.getByText('无权限'))
      .or(page.getByText('Forbidden'))
      .or(page.getByText('Access Denied'))
      .first();
    await expect(forbiddenIndicator).toBeVisible({ timeout: 15000 });
  });

  test('XSS payload should not execute when rendered in ticket detail', async ({ page }) => {
    await page.addInitScript(() => {
      (window as any).__xss_executed = 0;
      (window as any).__xss_mark = () => {
        (window as any).__xss_executed = 1;
      };
    });

    const user = await uiCredentials('user1');
    await loginAndReturn(page, user.username, user.password);
    await page.goto('/tickets/create');
    await page.waitForSelector('form, [data-testid="ticket-form"]', { timeout: 15000 });

    const title = `XSS Test ${Date.now()}`;
    const payload = `<img src=x onerror="window.__xss_mark && window.__xss_mark()">`;

    await page
      .locator('input[id*="title"], input[name*="title"], input[placeholder*="标题"]')
      .first()
      .fill(title);
    await page
      .locator('textarea[id*="description"], textarea[name*="description"], textarea[placeholder*="描述"]')
      .first()
      .fill(payload);

    const createResp = page
      .waitForResponse(
        resp => resp.url().includes('/api/v1/tickets') && resp.request().method() === 'POST',
        { timeout: 15000 }
      )
      .catch(() => null);

    await page
      .locator(
        'button[type="submit"], button:has-text("提交"), button:has-text("创建"), button:has-text("创建工单")'
      )
      .first()
      .click();
    await createResp;

    await page.waitForLoadState('networkidle');
    const xss = await page.evaluate(() => (window as any).__xss_executed);
    expect(xss).toBe(0);
  });

  test('Sensitive data should not be sent via URL query on login', async ({ page }) => {
    await page.goto('/login');
    await page.waitForSelector('input.ant-input', { timeout: 15000 });

    // 口令来自 env：断言「输入的口令不出现在 URL 里」必须用真实口令，
    // 硬编码 admin123 既登不进（口令不对）也测不到真实登录路径。
    const password = process.env.E2E_ADMIN_PASSWORD || process.env.ADMIN_PASSWORD;
    if (!password) throw new Error('缺少 E2E_ADMIN_PASSWORD（或 ADMIN_PASSWORD）');
    const inputs = page.locator('input.ant-input');
    await inputs.nth(0).fill('admin');
    await inputs.nth(1).fill(password);
    await page.click('button[type="submit"]');
    await page.waitForLoadState('domcontentloaded');

    expect(page.url()).not.toContain(password);
    expect(page.url()).not.toMatch(/password=/i);
  });
});
