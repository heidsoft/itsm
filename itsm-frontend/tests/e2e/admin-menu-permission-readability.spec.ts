import { test, expect } from '@playwright/test';
import { loginAndReturn } from './auth-utils';

/**
 * 权限码可读性：菜单表与编辑选择器必须同时给出中文名称和代码。
 * 裸 `incident:read` 无法让管理员判断它对应哪个功能，配置时只能靠猜。
 */
test('menu permission code shows localized name and raw code', async ({ page }) => {
  const pageErrors: string[] = [];
  page.on('pageerror', (e) => pageErrors.push(String(e).slice(0, 200)));
  await loginAndReturn(page);
  await page.goto('/admin/menus');

  // 使用提示只描述当前真实行为，不再给与新菜单默认值不符的 10/20/30 数字示例。
  const tip = page.locator('.ant-alert').filter({ hasText: '使用提示' });
  await expect(tip).toContainText('同级菜单按排序号从小到大排列。');
  await expect(tip).toContainText('关闭父菜单前，需先关闭或隐藏其启用中的子菜单。');
  await expect(tip).not.toContainText('10、20、30');

  const row = page.locator('.ant-table-tbody tr:not(.ant-table-measure-row)')
    .filter({ hasText: 'incident:read' }).first();
  await expect(row).toBeVisible();
  await expect(row).toContainText('查看事件');
  await expect(row).toContainText('incident:read');
  await page.screenshot({ path: '/tmp/itsm-v4-r13-menu-table.png' });

  await row.getByRole('button', { name: /编辑/ }).first().click();
  await expect(page.locator('.ant-modal')).toBeVisible();
  // antd 会在相邻 CJK 字符间插入排版空格，用去空白后的包含判断。
  const selectLabels = await page.locator('.ant-modal .ant-select').allInnerTexts();
  expect(selectLabels.some((label) => label.replace(/\s/g, '').includes('查看事件(incident:read)')
    || label.replace(/\s/g, '').includes('查看事件（incident:read）'))).toBe(true);
  await page.screenshot({ path: '/tmp/itsm-v4-r13-menu-permission-select.png' });
  expect(pageErrors).toEqual([]);
});
