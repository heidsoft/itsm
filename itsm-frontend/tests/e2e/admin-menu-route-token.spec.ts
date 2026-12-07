import { test, expect } from '@playwright/test';
import { loginAndReturn } from './auth-utils';

/**
 * 菜单管理路由路径列回归：
 * 共享排版契约要求技术标识（路由、权限码、能力键）逐字符不断行，
 * 横向滚动必须留在表格容器内部，不能把整页撑宽。
 * 基线缺陷：/service-requests 在 1440/1024 视口被折成两行。
 */
test.describe('Admin menu - route path token', () => {
  for (const viewport of [
    { width: 1440, height: 900 },
    { width: 1024, height: 768 },
  ]) {
    test(`route path stays one line at ${viewport.width}x${viewport.height}`, async ({ page }) => {
      await page.setViewportSize(viewport);
      await loginAndReturn(page);
      await page.goto('/admin/menus');

      const token = page.locator('.ant-table-tbody code').filter({ hasText: '/service-requests' }).first();
      await expect(token).toBeVisible();

      const geometry = await token.evaluate((el) => {
        const cell = el.closest('td') as HTMLElement | null;
        const header = [...document.querySelectorAll('.ant-table-thead th')].find(
          (th) => th.textContent?.includes('路由路径'),
        ) as HTMLElement | undefined;
        const scroller = document.querySelector('.ant-table-content') as HTMLElement | null;
        const style = getComputedStyle(el);
        return {
          whiteSpace: style.whiteSpace,
          wordBreak: style.wordBreak,
          height: el.getBoundingClientRect().height,
          cellWidth: cell?.getBoundingClientRect().width ?? 0,
          columnWidth: header?.getBoundingClientRect().width ?? 0,
          overflowX: scroller ? getComputedStyle(scroller).overflowX : 'visible',
          scrollerRight: scroller?.getBoundingClientRect().right ?? Infinity,
        };
      });

      expect(geometry.whiteSpace).toBe('nowrap');
      expect(geometry.wordBreak).toBe('keep-all');
      // 折行后高度会从 ~22px 涨到 40px 以上。
      expect(geometry.height).toBeLessThan(30);
      expect(geometry.columnWidth).toBeGreaterThanOrEqual(190);
      expect(geometry.overflowX).toBe('auto');
      expect(geometry.scrollerRight).toBeLessThanOrEqual(viewport.width + 2);
    });
  }
});
