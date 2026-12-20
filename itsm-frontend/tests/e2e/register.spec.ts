import { test, expect } from '@playwright/test';

/**
 * Register + Login Flow - 注册登录流程
 *
 * 两个真实产品契约，按响应分支断言（并行 worker 会在运行中改变活跃租户数，
 * 先数租户再分支有竞态；以注册响应为准是确定性的）：
 * 1. 单活跃租户（一次性栈初始态）：自助注册开放——注册成功后跳 /login 并能用
 *    新账号完成登录。
 * 2. 多活跃租户：自助注册按后端契约 fail-closed（AuthService.Register：多活跃
 *    租户无法从请求推断归属，绝不接受请求体指定租户）——返回 503/5003 与
 *    「暂未开放」文案，且不创建账号；此时登录半程用 seed 管理员完成覆盖。
 *
 * 表单对齐真实结构（(auth)/register/page.tsx）：两步表单，step2 无角色下拉
 * （自助注册一律 end_user），旧版 spec 的 .ant-select-selector 步骤已不存在。
 */
test.describe('Register + Login Flow - 注册登录流程', () => {
  test('should register a new user and then login', async ({ page }) => {
    // 用户名校验规则 ^[A-Za-z0-9]+$ 且 ≤20：只能字母数字（旧版带 _ 和 - 必然
    // 校验失败、卡在第一步，submit 永不可见）。
    const username = `e2e${Date.now().toString().slice(-10)}${Math.floor(Math.random() * 90 + 10)}`;
    const email = `e2e${Date.now().toString().slice(-10)}@example.com`;
    const password = `E2ePass${Date.now().toString().slice(-10)}Ab`;

    await page.goto('/register');
    await page.waitForLoadState('domcontentloaded');

    // 两步表单的两步输入都挂载在同一 Form 里（step2 用 hidden 属性切换），
    // 按 Form.Item 生成的字段 id 定位，禁止用 nth 序号——序号会数到另一条的输入框。
    await expect(page.locator('#username')).toBeVisible({ timeout: 15000 });
    await page.locator('#username').fill(username);
    await page.locator('#email').fill(email);
    await page.locator('#password').fill(password);
    await page.locator('#confirmPassword').fill(password);

    await page.getByRole('button', { name: /下一步/i }).click();
    // handleNextStep 校验失败会停留在第一步；注册主按钮只在 step2 可见。
    const registerButton = page.locator('button[type="submit"]');
    await expect(registerButton).toBeVisible({ timeout: 15000 });

    const stamp = Date.now().toString().slice(-8);
    await page.locator('#fullName').fill(`E2E User ${stamp}`);
    await page.locator('#phone').fill(`138${stamp}`);
    await page.locator('#company').fill('E2E Company');

    const registerResponsePromise = page
      .waitForResponse(
        resp => resp.url().includes('/api/v1/auth/register') && resp.request().method() === 'POST',
        { timeout: 30000 }
      )
      .catch(() => null);

    await registerButton.click();

    const registerResponse = await registerResponsePromise;
    expect(registerResponse, '注册请求必须发出').toBeTruthy();
    // 200/201=注册受理；503=多活跃租户 fail-closed（本 spec 断言的真实契约之一）；
    // 其余 4xx/5xx 才是异常。下面的分支断言会分别钉死两种合法形态。
    expect([200, 201, 503]).toContain(registerResponse!.status());

    const registerBody = (await registerResponse!
      .json()
      .catch(() => null)) as { code?: number; message?: string } | null;

    const selfRegistrationClosed =
      registerBody?.code === 5003 &&
      typeof registerBody.message === 'string' &&
      registerBody.message.includes('暂未开放');

    if (!selfRegistrationClosed) {
      // ── 分支 1：自助注册开放，完整走「注册 → 登录」旅程 ──
      const failedAlert = page.locator('.ant-alert-error, .ant-message-error, text=注册失败');
      await expect(failedAlert).toHaveCount(0, { timeout: 10000 });
      await expect(page).toHaveURL(/\/login/, { timeout: 30000 });

      await expect(page.locator('#username')).toBeVisible({ timeout: 15000 });
      await page.locator('#username').fill(username);
      await page.locator('#password').fill(password);

      const loginResponsePromise = page
        .waitForResponse(
          resp => resp.url().includes('/api/v1/auth/login') && resp.request().method() === 'POST',
          { timeout: 30000 }
        )
        .catch(() => null);

      await page.click('button[type="submit"]');

      const loginResponse = await loginResponsePromise;
      if (loginResponse) {
        expect(loginResponse.status()).toBeGreaterThanOrEqual(200);
        expect(loginResponse.status()).toBeLessThan(500);
      }

      await page.waitForURL(/\/(dashboard|tickets|incidents|problems|changes|service-catalog)/, {
        timeout: 30000,
      });
      return;
    }

    // ── 分支 2：多活跃租户，自助注册按契约 fail-closed ──
    // 503 + 明确文案是「部署状态而非用户输入错误」的诚实表达（不能伪装成注册
    // 成功，也不能 500 掩盖）；账号不得被创建。失败后页面停留在 /register 展示原因。
    const failureShown = page
      .getByText('暂未开放')
      .or(page.locator('.ant-alert-error, .ant-message-error'))
      .first();
    await expect(failureShown).toBeVisible({ timeout: 10000 });

    // 登录半程：注册页也有 #username/#password 字段（两步表单），必须显式
    // 导航到 /login 再登录，否则会误点注册页的提交按钮。
    const adminPassword = process.env.E2E_ADMIN_PASSWORD || process.env.ADMIN_PASSWORD;
    expect(adminPassword, '缺少 E2E_ADMIN_PASSWORD（或 ADMIN_PASSWORD）').toBeTruthy();

    await page.goto('/login');
    await expect(page.locator('#username')).toBeVisible({ timeout: 15000 });
    await page.locator('#username').fill('admin');
    await page.locator('#password').fill(adminPassword!);

    const loginResponsePromise = page
      .waitForResponse(
        resp => resp.url().includes('/api/v1/auth/login') && resp.request().method() === 'POST',
        { timeout: 30000 }
      )
      .catch(() => null);

    await page.click('button[type="submit"]');

    const loginResponse = await loginResponsePromise;
    expect(loginResponse, '登录请求必须发出').toBeTruthy();
    expect(loginResponse!.status()).toBe(200);

    await page.waitForURL(/\/(dashboard|tickets|incidents|problems|changes|service-catalog)/, {
      timeout: 30000,
    });
  });
});
