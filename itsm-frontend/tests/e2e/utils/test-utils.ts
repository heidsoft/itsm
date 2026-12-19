/**
 * E2E Test Utilities
 * Provides helper functions for authentication, API calls, and test data management
 */

import type { Page} from '@playwright/test';
import { expect } from '@playwright/test';
import { loginAndReturn } from '../auth-utils';
import {
  adminPassword,
  cachedSession,
  dropFixtureUser,
  getFixtureUser,
  openSession,
  provisionRoleUser,
  storeFixtureUser,
} from '../harness';

// Test user credentials from seed data (see itsm-backend/pkg/seeder/seeder.go)
//
// admin 口令优先读环境：seeder 的 admin 口令来自 ADMIN_PASSWORD env
// （seeder.go:1046），E2E 栈（ga-gate / e2e-isolated-stack）注入的是
// E2E_ADMIN_PASSWORD。兜底值是恒无效占位——未配 env 时登录必然 401，
// 以 fail-closed 方式暴露配置缺失（历史教训：硬编码口令与栈口令不一致
// 曾致 9 个登录 401，且该字面量属于已泄露凭据，禁止回填）。
const ADMIN_PASSWORD_FALLBACK = 'e2e-admin-password-not-configured';

export const TEST_USERS = {
  admin: {
    username: 'admin',
    password: process.env.E2E_ADMIN_PASSWORD || process.env.ADMIN_PASSWORD || ADMIN_PASSWORD_FALLBACK,
    role: 'admin',
  },
  end_user: {
    username: 'user1',
    password: 'user123456',
    role: 'end_user',
  },
  security: {
    username: 'security1',
    password: 'security123',
    role: 'security_admin',
  },
  // Agent uses security1 user (has agent-like permissions)
  agent: {
    username: 'security1',
    password: 'security123',
    role: 'agent',
  },
} as const;

export type TestUserRole = keyof typeof TEST_USERS;

// ---------------------------------------------------------------------------
// 非 admin 账号的动态供给
//
// 后端基线 seed 禁止固定口令演示账号（pkg/seeder/seeder_test.go 明确断言
// user1/security1 等不被 seed），所以 TEST_USERS 里非 admin 的历史账号在
// 任何按 seeder 起的栈里都不存在——CI 首跑 security.spec 2 例 401 即此因。
// 与 fixtures/auth.ts 同一套 harness 供给：管理员经 POST /api/v1/users 建号
// （权限走 roleIds），口令随机，结果按同一缓存 key 落盘，跨 spec/worker 复用，
// 不重复堆用户。key 与 fixtures/auth.ts 的 ROLE_FIXTURES 对齐（user1/security1），
// 两个入口供给的是同一个账号。
// ---------------------------------------------------------------------------

const UI_ROLE_SPECS = {
  user1: { roleCode: 'end_user', prefix: 'e2e_user' },
  security1: { roleCode: 'security_admin', prefix: 'e2e_sec' },
} as const;
export type UiRoleKey = keyof typeof UI_ROLE_SPECS;

/** 取（必要时供给）一个可用于 UI 登录的非 admin 账号。 */
export async function uiCredentials(key: UiRoleKey): Promise<{ username: string; password: string }> {
  const stored = getFixtureUser(key);
  if (stored) return { username: stored.username, password: stored.password };

  const spec = UI_ROLE_SPECS[key];
  const admin = await cachedSession('admin', () => openSession('admin', adminPassword()));
  try {
    const provisioned = await provisionRoleUser(admin, spec.roleCode, spec.prefix);
    storeFixtureUser(key, {
      username: provisioned.username,
      password: provisioned.password,
      roleCode: provisioned.roleCode,
    });
    return { username: provisioned.username, password: provisioned.password };
  } catch (error) {
    // 供给失败不能把坏缓存留给下个用例；限流除外（丢弃只会下次再撞一次）。
    if (!(error instanceof Error && error.name === 'RateLimitedError')) dropFixtureUser(key);
    throw error;
  }
}

/** 角色 → 供给缓存 key（admin 不需要供给）。 */
const ROLE_SUPPLY_KEY: Partial<Record<TestUserRole, UiRoleKey>> = {
  end_user: 'user1',
  security: 'security1',
  agent: 'security1',
};

/**
 * Login as a specific role
 *
 * admin 走环境口令；其余角色用动态供给的真实账号（seeder 不 seed 固定口令
 * 账号，直接填 TEST_USERS 的历史口令必然 401）。
 */
export async function loginAs(page: Page, role: TestUserRole): Promise<void> {
  if (role === 'admin') {
    await loginAndReturn(page, 'admin', TEST_USERS.admin.password);
    return;
  }
  const key = ROLE_SUPPLY_KEY[role];
  if (!key) throw new Error(`角色 ${role} 没有供给映射`);
  const creds = await uiCredentials(key);
  await loginAndReturn(page, creds.username, creds.password);
}

/**
 * Login via API (more reliable for E2E tests)
 */
export async function loginViaApi(page: Page, role: TestUserRole): Promise<void> {
  await loginAs(page, role);
}

/**
 * Logout current user
 */
export async function logout(page: Page): Promise<void> {
  // Ensure page is valid
  const currentUrl = page.url();
  if (!currentUrl || currentUrl === 'about:blank') {
    await page.goto('/login');
  }

  // Click user menu or logout button
  const logoutButton = page.locator(
    'button:has-text("退出"), button:has-text("注销"), [class*="logout"], [data-testid="logout"]'
  );

  if (await logoutButton.isVisible().catch(() => false)) {
    await logoutButton.click();
  }

  // Clear auth storage with error handling
  await page.evaluate(() => {
    try {
      localStorage.clear();
      sessionStorage.clear();
      document.cookie.split(';').forEach(c => {
        document.cookie = c.replace(/^ +/, '').replace(/=.*/, '=;expires=' + new Date().toUTCString() + ';path=/');
      });
    } catch {
      // Ignore storage errors
    }
  }).catch(() => {});
}

/**
 * Navigate to a page and wait for it to load
 */
export async function navigateTo(page: Page, path: string): Promise<void> {
  await page.goto(path);
  await page.waitForLoadState('networkidle');
}

/**
 * Wait for a table to load with data
 */
export async function waitForTable(page: Page, timeout = 10000): Promise<void> {
  await page.waitForSelector('table, [class*="table"], [class*="list"]', { timeout });
}

/**
 * Create a ticket via API
 */
export async function createTicketViaApi(
  page: Page,
  ticketData: {
    title: string;
    description?: string;
    priority?: string;
    category?: string;
  }
): Promise<{ id: number }> {
  const apiUrl = process.env.NEXT_PUBLIC_API_URL || 'http://localhost';

  // Get current auth token
  const token = await page.evaluate(() => localStorage.getItem('access_token'));

  const response = await page.request.post(`${apiUrl}/api/v1/tickets`, {
    headers: {
      'Content-Type': 'application/json',
      Authorization: `Bearer ${token}`,
    },
    data: ticketData,
  });

  if (!response.ok()) {
    const error = await response.json();
    throw new Error(`Failed to create ticket: ${error.message}`);
  }

  const data = await response.json();
  return data.data;
}

/**
 * Get current user info
 */
export async function getCurrentUser(page: Page): Promise<{ username: string; role: string } | null> {
  return await page.evaluate(() => {
    const userStr = localStorage.getItem('user');
    if (userStr) {
      return JSON.parse(userStr);
    }
    return null;
  });
}

/**
 * Take a screenshot with name
 */
export async function takeScreenshot(page: Page, name: string): Promise<void> {
  await page.screenshot({ path: `test-results/screenshots/${name}-${Date.now()}.png`, fullPage: true });
}

/**
 * Fill and submit a form
 */
export async function fillForm(
  page: Page,
  fields: Record<string, string>
): Promise<void> {
  for (const [selector, value] of Object.entries(fields)) {
    const input = page.locator(selector);
    await input.fill(value);
  }
}

/**
 * Assert user is logged in
 */
export async function assertLoggedIn(page: Page): Promise<void> {
  // Check for user avatar/menu which indicates logged in state
  const userMenu = page.locator('[class*="user"], [class*="avatar"], button:has-text("admin")');
  await expect(userMenu.first()).toBeVisible({ timeout: 5000 });
}

/**
 * Assert user is on login page
 */
export async function assertOnLoginPage(page: Page): Promise<void> {
  await expect(page).toHaveURL(/login/);
  const loginButton = page.locator('button[type="submit"], button:has-text("登录")');
  await expect(loginButton).toBeVisible();
}

/**
 * Wait for notification/toast message
 */
export async function waitForNotification(page: Page, text?: string): Promise<void> {
  const notification = text
    ? page.locator(`.ant-message-success, .ant-message-error, [class*="notification"]:has-text("${text}")`)
    : page.locator('.ant-message-success, .ant-message-error, [class*="notification"]');
  await notification.first().waitFor({ timeout: 5000 });
}
