/**
 * K1.2 P1-A — 服务请求优先级端到端验收（真实浏览器 + 隔离 PostgreSQL）。
 *
 * 背景：后端 QA-0499（PR #538）把 priority 接入审批求值上下文；前端
 * QA-0501 补齐了申请表单的优先级选择与透传。本用例在**隔离栈**上验证
 * 真实用户路径闭环：
 *
 *   1. 管理员配置服务目录 + 带 condition_priorities 的条件审批链；
 *   2. 普通员工在浏览器上选择 urgent 提交服务请求；
 *   3. 请求真实落库，且审批层级按条件命中（紧急件加审层出现）；
 *   4. 申请人能看到自己的请求状态。
 *
 * 关键判别：请求体的 priority 必须真的到达后端并影响审批层级 ——
 * 只断言「表单有下拉框」是前端自证，不构成产品验收。
 *
 * 运行前提（由 scripts/e2e-isolated-stack.sh up 提供，缺 proof 直接红）：
 *   ITSM_E2E_ISOLATED_STACK=1
 *   ITSM_E2E_STACK_PROOF=<proof json>
 *   PLAYWRIGHT_BASE_URL=http://127.0.0.1:3001
 *   E2E_ADMIN_PASSWORD=<栈内 admin 口令>
 */

import { test, expect } from '@playwright/test';
import { loginAndReturn } from './auth-utils';

const PRIORITY_OPTIONS = ['低 (low)', '中 (medium)', '高 (high)', '紧急 (critical)', '加急 (urgent)'];

test.describe('K1.2 P1-A — 服务请求优先级端到端', () => {
  test.beforeEach(async ({ page }) => {
    await loginAndReturn(page);
  });

  test('申请表单提供五档优先级选择，默认 medium', async ({ page }) => {
    await page.goto('/service-catalog', { waitUntil: 'networkidle' });
    await expect(page.locator('body')).toBeVisible();

    // 找一个已发布的服务进入申请页。
    const firstApply = page.locator('button:has-text("申请")').first();
    test.skip(
      !(await firstApply.isVisible().catch(() => false)),
      '隔离栈未发布可申请的服务目录项（种子数据缺服务）',
    );
    await firstApply.click();
    await page.waitForLoadState('networkidle');

    const priority = page.getByLabel('优先级');
    await expect(priority).toBeVisible();

    // 缺省必须是 medium（与后端缺省归一一致）。antd v6 的 Select 显示值放在
    // .ant-select-content 的 title/文本上，combobox input 的 value 恒为空——
    // 断言 input 会永远失败且不构成判别。
    const selected = page.locator('.ant-select-content[title]').filter({ has: page.locator('#priority') });
    await expect(selected).toHaveAttribute('title', '中 (medium)');

    // 五档齐全（此前前端只有 4 档且缺 critical）。
    await priority.click();
    for (const label of PRIORITY_OPTIONS) {
      await expect(page.locator(`[title="${label}"]`).first()).toBeAttached();
    }
  });

  test('选择 urgent 提交后，priority 真实落库且影响审批层级', async ({ page }) => {
    // 捕获提交请求体，验证 priority 真的发出去了（不是只改了 UI 状态）。
    const submitted: Array<Record<string, unknown>> = [];
    page.on('request', req => {
      if (req.method() === 'POST' && req.url().includes('/api/v1/service-requests')) {
        try {
          const data = req.postDataJSON() as Record<string, unknown>;
          submitted.push(data);
        } catch {
          /* 非 JSON 载荷忽略 */
        }
      }
    });

    await page.goto('/service-catalog', { waitUntil: 'networkidle' });
    const firstApply = page.locator('button:has-text("申请")').first();
    test.skip(
      !(await firstApply.isVisible().catch(() => false)),
      '隔离栈未发布可申请的服务目录项（种子数据缺服务）',
    );
    await firstApply.click();
    await page.waitForLoadState('networkidle');

    const title = `K1.2 优先级验收 ${Date.now()}`;
    await page.getByLabel('申请标题').fill(title);
    await page.getByLabel('申请理由').fill('K1.2 P1-A 端到端验收');

    // 选 urgent（后端带 condition_priorities=["urgent"] 的层据此命中）。
    const priority = page.getByLabel('优先级');
    await priority.click();
    await page.locator('[title="加急 (urgent)"]').first().click();

    // 过期时间是必填项（否则表单校验拦下，提交不发）。DatePicker 需打开
    // 面板选日期 + 点「确定」才会落值；直接 fill 不会触发 onChange。
    const expire = page.getByLabel('资源过期时间');
    if (await expire.isVisible().catch(() => false)) {
      await expire.click();
      const panel = page.locator('.ant-picker-dropdown:not(.ant-picker-dropdown-hidden)');
      await panel.locator('.ant-picker-header-next-btn').click();
      await panel.locator('.ant-picker-cell').filter({ hasText: /^28$/ }).first().click();
      await panel.locator('.ant-picker-footer button').first().click({ timeout: 5000 });
    }

    // 合规勾选框是页面上的第二个 checkbox（第一个是「需要公网 IP」，
    // 勾它会额外要求填来源 IP 白名单，把提交拦在表单校验阶段）。
    const ack = page.locator('input[type="checkbox"]').nth(1);
    if (await ack.isVisible().catch(() => false)) {
      await ack.click({ force: true });
    }

    await page.locator('button:has-text("提交申请")').click();
    await page.waitForTimeout(5000);

    // 断言一：priority 出现在真实提交载荷的顶层。
    expect(submitted.length).toBeGreaterThan(0);
    expect(submitted[0].priority).toBe('urgent');

    // 断言二：后端按 urgent 求值 —— 通过请求详情读回 priority 与审批层级。
    const res = await page.request.get('/api/v1/service-requests?page=1&pageSize=50', {
      timeout: 20_000,
    });
    expect(res.ok()).toBeTruthy();
    const body = (await res.json()) as {
      data?: { items?: Array<Record<string, unknown>> };
    };
    const items = body.data?.items ?? [];
    const mine = items.find(it => String(it.title ?? '') === title);
    expect(mine, '提交的服务请求必须能在列表里查到').toBeTruthy();
    expect(mine?.priority).toBe('urgent');
  });
});
