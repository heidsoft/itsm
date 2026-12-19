/**
 * Playwright 测试配置和辅助函数
 * 统一登录管理和选择器
 */

import type { Page } from '@playwright/test';
import { test as base } from '@playwright/test';

import { loginAndReturn } from './auth-utils';

/**
 * 统一的登录辅助函数
 * 在多个测试文件中使用
 *
 * 走 loginAndReturn（API 登录 + 会话缓存 + 429 退避），不再手填表单：
 * 原实现硬编码 admin123，与 seeder 的 ADMIN_PASSWORD env 不一致时整段
 * waitForURL 超时（CI 首跑 happy-path/navigation 的登录超时即此因）。
 */
export async function loginAsAdmin(page: Page) {
  await loginAndReturn(page, 'admin');
}

/**
 * 等待页面加载完成
 */
export async function waitForPageLoad(page: Page) {
  await page.waitForLoadState('domcontentloaded');
  await page.waitForLoadState('networkidle');
}

/**
 * 扩展的 test 类型
 */
export const test = base.extend<{
  authenticatedPage: Page;
}>({
  authenticatedPage: async ({ page }, use) => {
    await loginAsAdmin(page);
    await use(page);
  },
});

export { expect } from '@playwright/test';
