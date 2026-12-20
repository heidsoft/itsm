/**
 * Navigation E2E Tests
 * 测试导航功能和页面访问
 */

import { test, expect } from '@playwright/test';

import { loginAndReturn } from './auth-utils';

test.describe('公开页面 - 无需认证', () => {
  test('should show login page', async ({ page }) => {
    await page.goto('/login');
    await expect(page.locator('form')).toBeVisible();
  });

  test('should show public landing page at root', async ({ page }) => {
    // `/` 是公开项目介绍页（src/app/page.tsx），按产品设计不重定向到 /login；
    // 未认证访问受保护页的强制跳转由 login.spec「redirect to login when not
    // authenticated」在 /dashboard 上断言。这里断言公开着陆页真实可达。
    await page.goto('/');
    await expect(page).toHaveURL(/\/$/);
    await expect(page.getByText('快速开始').first()).toBeVisible({ timeout: 15000 });
  });
});

test.describe('导航测试 - 需要登录', () => {
  test.beforeEach(async ({ page }) => {
    // API 登录 + 会话缓存（表单 fill 硬编码 admin123 与栈口令不一致时整段超时）
    await loginAndReturn(page);
  });

  test('should have sidebar navigation menu', async ({ page }) => {
    await page.waitForLoadState('networkidle');

    // 查找侧边栏
    const sidebar = page.locator('.ant-layout-sider');
    await expect(sidebar).toBeVisible({ timeout: 10000 });
  });

  test('should navigate to tickets page', async ({ page }) => {
    // 直接通过 URL 导航到工单页面
    await page.goto('/tickets');
    await page.waitForURL(/\/tickets/);
    await expect(page.locator('h1, h2')).toBeVisible();
  });

  test('should navigate to dashboard', async ({ page }) => {
    // 直接通过 URL 导航到仪表盘页面
    await page.goto('/dashboard');
    await page.waitForURL(/\/dashboard/);
    await expect(page.getByRole('heading', { level: 1, name: /AI-Native ITSM 运营仪表盘/ })).toBeVisible();
  });

  test('should have proper page title', async ({ page }) => {
    await page.goto('/dashboard');
    await page.waitForLoadState('networkidle');

    // 检查页面有标题
    const title = page.locator('h1, h2, [class*="title"]');
    await expect(title.first()).toBeVisible();
  });
});

test.describe('响应式设计 - 需要登录', () => {
  test.beforeEach(async ({ page }) => {
    // 与上方「导航测试」同一约束：表单 fill 硬编码 admin123 与一次性栈随机口令
    // 必然不一致，整段超时（CI 首跑实测 2 例）——统一走 API 登录 + 会话缓存。
    await loginAndReturn(page);
  });

  test('should display correctly on desktop', async ({ page }) => {
    await page.setViewportSize({ width: 1920, height: 1080 });
    await page.goto('/dashboard');
    await page.waitForLoadState('networkidle');

    // 桌面端应该显示完整侧边栏
    const sidebar = page.locator('.ant-layout-sider');
    await expect(sidebar).toBeVisible();
  });

  test('should display correctly on tablet', async ({ page }) => {
    await page.setViewportSize({ width: 768, height: 1024 });
    await page.goto('/dashboard');
    await page.waitForLoadState('networkidle');

    // 平板端应该可以折叠侧边栏
    const content = page.locator('.ant-layout-content');
    await expect(content).toBeVisible();
  });
});
