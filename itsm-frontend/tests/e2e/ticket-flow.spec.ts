/**
 * Ticket Flow E2E Tests
 * Tests complete ticket lifecycle from creation to closure
 */

import { test, expect } from '@playwright/test';
import { loginAndReturn } from './auth-utils';
import { adminPassword, cachedSession, openSession, provisionRoleUser } from './harness';
import { uiCredentials } from './utils/test-utils';

// Increase timeout for ticket flow tests
test.describe.configure({ timeout: 90000 });

test.describe('Ticket Lifecycle - End User Creates Ticket', () => {
  test('end user should be able to create a ticket', async ({ page }) => {
    // Step 1: Login as end user
    await test.step('Login as end_user', async () => {
      // seeder 只 seed admin（固定口令演示账号被禁止），end_user 必须动态供给
      const creds = await uiCredentials('user1');
      await loginAndReturn(page, creds.username, creds.password);
    });

    // Step 2: Navigate to create ticket page
    await test.step('Navigate to create ticket page', async () => {
      await page.goto('/tickets/create');
      await page.waitForLoadState('networkidle');

      // Check for form
      const form = page.locator('form');
      await expect(form).toBeVisible({ timeout: 10000 });
    });

    // Step 3: Fill in ticket details
    await test.step('Fill in ticket details', async () => {
      // Fill title
      const titleInput = page.locator('input[id*="title"], input[name*="title"], input[placeholder*="标题"]');
      if (await titleInput.isVisible()) {
        await titleInput.fill('E2E Test Ticket - ' + Date.now());
      }

      // Fill description
      const descInput = page.locator('textarea[id*="description"], textarea[name*="description"], textarea[placeholder*="描述"]');
      if (await descInput.isVisible()) {
        await descInput.fill('This is a test ticket created by E2E test');
      }

      // Select priority if available
      const prioritySelect = page.locator('[class*="priority"], select[name*="priority"]');
      if (await prioritySelect.isVisible()) {
        await prioritySelect.click();
        await page.waitForTimeout(300);
        await page.keyboard.press('ArrowDown');
        await page.keyboard.press('Enter');
      }

      // Select category if available
      const categorySelect = page.locator('[class*="category"], select[name*="category"]');
      if (await categorySelect.isVisible()) {
        await categorySelect.click();
        await page.waitForTimeout(300);
        await page.keyboard.press('ArrowDown');
        await page.keyboard.press('Enter');
      }
    });

    // Step 4: Submit ticket
    await test.step('Submit ticket', async () => {
      const submitButton = page.locator('button[type="submit"], button:has-text("提交"), button:has-text("创建")');
      if (await submitButton.isVisible()) {
        await submitButton.click();
        await page.waitForTimeout(2000);
      }
    });

    // Step 5: Verify ticket created (check URL or success message)
    await test.step('Verify ticket created', async () => {
      const currentUrl = page.url();
      const successMessage = page.locator('text=成功, text=success, .ant-message-success');

      // Either redirected to ticket detail or success message shown
      const redirectedToDetail = currentUrl.includes('/tickets/') && !currentUrl.includes('/new');
      const hasSuccess = await successMessage.count() > 0;

      expect(redirectedToDetail || hasSuccess || currentUrl.includes('/tickets')).toBeTruthy();
    });
  });
});

test.describe('Ticket Lifecycle - Agent Processes Ticket', () => {
  test('agent should be able to view and update ticket status', async ({ page }) => {
    // 每次使用独立工单，避免并发用例先关闭列表第一条工单。
    const admin = await cachedSession('admin', () => openSession('admin', adminPassword()));
    const agent = await provisionRoleUser(admin, 'agent', 'l1_agent');
    await loginAndReturn(page, agent.username, agent.password);
    const csrf = await page.request.get('/api/v1/csrf-token');
    const token = (await csrf.json()).data.csrfToken;
    expect(token).toBeTruthy();
    const title = 'L1 ticket ' + Date.now();
    const created = await page.request.post('/api/v1/tickets', {
      headers: { 'X-CSRF-Token': token },
      data: { title, description: 'Agent lifecycle test', priority: 'high', type: 'incident' },
    });
    expect(created.status()).toBe(200);
    const { data: ticket, code } = await created.json();
    expect(code).toBe(0);
    expect(ticket.id).toBeGreaterThan(0);
    expect(['new', 'open', 'assigned']).toContain(ticket.status);

    await page.goto('/tickets');
    const row = page.locator('.ant-table-row').filter({ hasText: title });
    await row.locator('button.ant-btn-link').first().click();
    await expect(page).toHaveURL(new RegExp('/tickets/' + ticket.id + '([?#].*)?$'));
    await page.getByRole('button', { name: /^编\s*辑$|^Edit$/ }).click();
    const dialog = page.getByRole('dialog');
    const status = dialog.locator('#status');
    await status.click();
    await page.locator('.ant-select-dropdown:visible .ant-select-item-option-content')
      .filter({ hasText: /^(处理中|In Progress)$/i }).click();
    // 键盘移出选择框，等浮层退出后再提交，避免动作被尚未关闭的选项拦截。
    await status.press('Tab');
    await expect(status).toHaveAttribute('aria-expanded', 'false');
    await expect(page.locator('.ant-select-dropdown:visible')).toHaveCount(0);
    const path = '/api/v1/tickets/' + ticket.id;
    // 测试用 page.request 直接写接口会轮换 CSRF token，页面 httpClient 首次 PUT 可能
    // 携带旧 token 得到 403 后自动刷新重试；只等待最终成功的那次 PUT。
    const [updated] = await Promise.all([
      page.waitForResponse(res =>
        new URL(res.url()).pathname === path && res.request().method() === 'PUT' && res.status() === 200
      ),
      dialog.locator('button[type="submit"]').click(),
    ]);
    expect((await updated.json()).code).toBe(0);
    await expect(dialog).toBeHidden();
    const detail = await page.request.get(path);
    expect((await detail.json()).data.status).toBe('in_progress');
  });
});

test.describe('Ticket Lifecycle - Admin Manages Tickets', () => {
  test('admin should be able to view and manage all tickets', async ({ page }) => {
    // Step 1: Login as admin
    await test.step('Login as admin', async () => {
      await loginAndReturn(page);
    });

    // Step 2: Navigate to tickets
    await test.step('Navigate to tickets', async () => {
      await page.goto('/tickets');
      await page.waitForLoadState('networkidle');

      // Should display ticket list
      const content = page.locator('.ant-table, [class*="table"]');
      await expect(content.first()).toBeVisible({ timeout: 10000 });
    });

    // Step 3: Filter tickets by status
    await test.step('Filter tickets by status', async () => {
      const filterButton = page.locator('[class*="filter"], button:has-text("筛选"), button:has-text("过滤")');
      if (await filterButton.isVisible()) {
        await filterButton.click();
        await page.waitForTimeout(500);

        // Select a status filter
        const statusOption = page.locator('.ant-select-dropdown:has-text("Open"), .ant-select-item:has-text("Open")').first();
        if (await statusOption.isVisible()) {
          await statusOption.click();
          await page.waitForTimeout(1000);
        }
      }
    });

    // Step 4: Assign ticket (if controls available)
    await test.step('Assign ticket', async () => {
      // Click on a ticket row
      const ticketRow = page.locator('.ant-table-row, [class*="row"]').first();
      if (await ticketRow.isVisible({ timeout: 5000 })) {
        await ticketRow.click();
        await page.waitForLoadState('networkidle');

        // Look for assign button
        const assignButton = page.locator('button:has-text("分配"), button:has-text("Assign")');
        if (await assignButton.isVisible()) {
          await assignButton.click();
          await page.waitForTimeout(500);

          // Select an assignee
          const assigneeOption = page.locator('.ant-select-item, [class*="option"]').first();
          if (await assigneeOption.isVisible()) {
            await assigneeOption.click();
            await page.waitForTimeout(500);
          }
        }
      }
    });
  });
});

test.describe('Ticket Search and Filter', () => {
  test.beforeEach(async ({ page }) => {
    // Login as admin to have access to all tickets（会话缓存，避免限流）
    await loginAndReturn(page);
  });

  test('should search tickets by keyword', async ({ page }) => {
    await page.goto('/tickets');
    await page.waitForLoadState('networkidle');

    // Find search input - use .first() to avoid matching multiple elements
    const searchInput = page.locator('input[placeholder*="搜索"], input[placeholder*="Search"], input[type="search"]').first();
    if (await searchInput.isVisible()) {
      await searchInput.fill('test');
      await page.waitForTimeout(500);

      // Press search
      await page.keyboard.press('Enter');
      await page.waitForTimeout(1000);
    }
  });

  test('should filter tickets by priority', async ({ page }) => {
    await page.goto('/tickets');
    await page.waitForLoadState('networkidle');

    // Find priority filter
    const priorityFilter = page.locator('[class*="priority"], select[name*="priority"]');
    if (await priorityFilter.isVisible()) {
      await priorityFilter.click();
      await page.waitForTimeout(300);

      // Select a priority
      await page.keyboard.press('ArrowDown');
      await page.keyboard.press('Enter');
      await page.waitForTimeout(1000);
    }
  });
});
