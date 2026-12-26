import { expect, test } from '@playwright/test';
import { loginAndReturn } from './auth-utils';

test.describe('发布管理页面功能', () => {
  test.describe.configure({ timeout: 60_000 });

  test.beforeEach(async ({ page }) => {
    test.slow();
    await loginAndReturn(page, 'admin', undefined, '/releases');
  });

  test('发布经理可以创建发布并在刷新后查看记录', async ({ page }) => {
    test.setTimeout(90_000);
    await page.getByRole('button', { name: '创建发布' }).click();
    await expect(page).toHaveURL(/\/releases\/new$/);
    await expect(page.getByTestId('release-form')).toBeVisible();

    await page.getByTestId('release-submit-button').click();
    const numberField = page.getByTestId('release-number-input');
    await expect(numberField).not.toBeEditable();
    await expect(numberField).toHaveValue('创建后由系统自动生成');
    await expect(page.getByText('请输入发布标题')).toBeVisible();

    const suffix = Date.now();
    const title = `E2E 发布 ${suffix}`;
    await page.getByTestId('release-title-input').fill(title);

    const createResponse = page.waitForResponse(
      response =>
        response.url().endsWith('/api/v1/releases') &&
        response.request().method() === 'POST'
    );
    await page.getByTestId('release-submit-button').click();
    const created = await createResponse;
    expect(created.status()).toBe(200);
    expect(created.request().postDataJSON()).not.toHaveProperty('releaseNumber');
    const { code, data } = await created.json();
    expect(code).toBe(0);
    expect(data.title).toBe(title);
    const releaseNumber = data.releaseNumber;
    expect(releaseNumber).toMatch(/^REL-\d{8}-\d{6,}$/);
    expect(Number(releaseNumber.split('-')[2])).toBe(data.id);
    const row = page.getByRole('row').filter({ hasText: title });
    await expect(page).toHaveURL(/\/releases$/);
    await expect(row.getByText(releaseNumber, { exact: true })).toBeVisible({ timeout: 15_000 });

    const reloadResponse = page.waitForResponse(
      response =>
        response.url().includes('/api/v1/releases?') &&
        response.request().method() === 'GET'
    );
    await page.reload({ waitUntil: 'domcontentloaded' });
    expect((await reloadResponse).ok()).toBeTruthy();
    await expect(row.getByText(releaseNumber, { exact: true })).toBeVisible({ timeout: 15_000 });
    await row.getByRole('link', { name: /编辑发布/ }).click();
    await expect(page).toHaveURL(new RegExp(`/releases/${data.id}/edit$`));
    await expect(numberField).toHaveValue(releaseNumber);
    await expect(numberField).not.toBeEditable();
  });

  test('发布列表的查看与编辑操作进入各自页面', async ({ page }) => {
    test.setTimeout(90_000);
    await expect(page.getByRole('heading', { name: '发布管理' })).toBeVisible({
      timeout: 15_000,
    });
    await expect(page.getByText('加载发布列表失败')).toHaveCount(0);

    const viewLink = page.getByRole('link', { name: /查看发布/ }).first();
    await expect(viewLink).toBeVisible({ timeout: 15_000 });
    await viewLink.click({ noWaitAfter: true });
    await expect(page).toHaveURL(/\/releases\/\d+$/, { timeout: 20_000 });
    await page.goBack();

    const editLink = page.getByRole('link', { name: /编辑发布/ }).first();
    await expect(editLink).toBeVisible();
    await editLink.click({ noWaitAfter: true });
    await expect(page).toHaveURL(/\/releases\/\d+\/edit$/, { timeout: 20_000 });
    await expect(page.getByTestId('release-form')).toBeVisible({ timeout: 15_000 });
  });
});
