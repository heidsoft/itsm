import { test, expect } from '@playwright/test';
import { loginAndReturn } from './auth-utils';

/**
 * 审批读面的过期态口径：后端复核结论会返回 approval_state=expired，
 * 前端必须把它作为一等状态展示与筛选，不能让运维看到裸英文 "expired"
 * 或根本无法把已过期记录从待办里筛出来。
 */
test('approval queue exposes localized expired filter and accepts it', async ({ page }) => {
  const pageErrors: string[] = [];
  page.on('pageerror', (e) => pageErrors.push(String(e).slice(0, 200)));
  await loginAndReturn(page);
  await page.goto('/ai/approval');
  await expect(page.getByText('AI 工具审批队列')).toBeVisible();

  // 状态筛选器的当前值是「待审批」，据此定位它而不是依赖 .ant-select 顺序。
  const filter = page.locator('.ant-select').filter({ hasText: '待审批' }).first();
  await expect(filter).toBeVisible();
  await filter.click();
  await expect(page.getByText('已过期', { exact: true })).toBeVisible();
  await page.getByText('已过期', { exact: true }).click();

  await expect(page.locator('.ant-table')).toBeVisible();
  expect(pageErrors).toEqual([]);
});
