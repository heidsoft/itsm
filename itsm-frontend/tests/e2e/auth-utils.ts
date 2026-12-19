/**
 * Playwright 认证工具
 * 用于 E2E 测试中的登录状态管理
 */

import type { APIResponse, Cookie, Page } from '@playwright/test';
import { test as base, expect } from '@playwright/test';

// ---------------------------------------------------------------------------
// UI 会话缓存：登录限流是 10 次/分/IP，而 L1 里 smoke-test 10 个用例、
// navigation/happy-path 每个 beforeEach 都各登录一次——CI 首跑实测 11 例
// 死在 429。同一 worker 内按用户名缓存登录后的整罐 cookie，命中即跳过
// 登录 POST（经 /auth/session 自省确认会话仍有效，失效则丢缓存重登）。
// 缓存只在进程内存（每 worker 独立），不落盘、不跨栈复用。
// ---------------------------------------------------------------------------

const SESSION_CACHE_TTL_MS = 30 * 60_000;
const uiSessionCache = new Map<string, { cookies: Cookie[]; savedAt: number }>();

interface SessionMeta {
  user: Record<string, unknown>;
  tenantId: number;
}

/** 从 /auth/session 读当前会话身份；未登录/形状不符返回 null（调用方降级真登录）。 */
async function readSessionMeta(page: Page): Promise<SessionMeta | null> {
  const resp = await page.request.get('/api/v1/auth/session', {
    failOnStatusCode: false,
    timeout: 15_000,
  });
  if (!resp.ok()) return null;
  const json = (await resp.json().catch(() => null)) as
    | { code?: number; data?: { user?: Record<string, unknown> } }
    | null;
  if (!json || json.code !== 0 || !json.data?.user) return null;
  const user = json.data.user;
  const tenantId = Number((user.tenantId as number | undefined) || (user.tenant_id as number | undefined) || 1);
  return { user, tenantId };
}

/** 供依赖本地会话元数据的旧代码读取；token 字段留空，真源是 HttpOnly cookie。 */
async function writeSessionMetadata(page: Page, meta: SessionMeta): Promise<void> {
  const tenantId = meta.tenantId;
  await page.evaluate(
    ({ currentUser, currentTenant }) => {
      localStorage.setItem('current_tenant_id', String(currentTenant.id));
      localStorage.setItem('current_tenant_code', currentTenant.code);
      localStorage.setItem(
        'auth-storage',
        JSON.stringify({
          state: {
            user: currentUser,
            token: null,
            currentTenant,
            isAuthenticated: true,
          },
          version: 0,
        })
      );
    },
    {
      currentUser: { ...meta.user, tenantId },
      currentTenant: {
        id: tenantId,
        name: '默认租户',
        code: tenantId === 1 ? 'default' : `tenant-${tenantId}`,
        type: 'standard',
        status: 'active',
        createdAt: new Date().toISOString(),
        updatedAt: new Date().toISOString(),
      },
    }
  );
}

/**
 * 执行登录并返回认证后的页面
 *
 * 鉴权自令牌 Cookie 化（仅 HttpOnly cookie）后，登录响应不再返回 access_token：
 * 这里只依赖 page.request 与页面共享的 cookie 罐，不再手工种 cookie/localStorage。
 * 口令必须来自环境变量，禁止在仓库里硬编码凭据。
 *
 * 同一用户名 30 分钟内复用缓存 cookie（见文件头注释），真登录只在缓存
 * 缺失/失效时发生，且带 429 有界退避。
 */
export async function loginAndReturn(
  page: Page,
  username: string = 'admin',
  password?: string,
  landingPath: string = '/dashboard'
) {
  const secret = password || process.env.E2E_ADMIN_PASSWORD || process.env.ADMIN_PASSWORD;
  if (!secret) {
    throw new Error('缺少 E2E_ADMIN_PASSWORD（或 ADMIN_PASSWORD）：e2e 不接受硬编码口令');
  }
  await page.context().clearCookies();

  // 1) 缓存命中：恢复 cookie → /auth/session 自省 → 直接落地页。
  const cached = uiSessionCache.get(username);
  if (cached && Date.now() - cached.savedAt < SESSION_CACHE_TTL_MS) {
    await page.context().addCookies(cached.cookies);
    const meta = await readSessionMeta(page);
    if (meta) {
      await page.goto(landingPath, { waitUntil: 'networkidle' });
      if (!page.url().includes('/login')) {
        await writeSessionMetadata(page, meta);
        return page;
      }
    }
    // 会话已失效（登出/过期/栈重建）：丢缓存，走真登录。
    uiSessionCache.delete(username);
    await page.context().clearCookies();
  }

  // 2) 真登录。相对路径走页面同源；page.request 与浏览器上下文共享 cookie 罐。
  // 登录限流 10 次/分/IP（middleware.LoginRateLimiter，429 + code 4290）：
  // CI 首跑实测 11 个测试死在 429 上。按 Retry-After（缺省 10s）有界退避，
  // 最多 4 次重试；非 429 立即抛出——限流之外的失败不该被重试掩盖。
  let loginResponse: APIResponse | undefined;
  let lastStatus = 0;
  let lastBody = '';
  for (let attempt = 0; attempt <= 4; attempt++) {
    loginResponse = await page.request.post('/api/v1/auth/login', {
      data: { username, password: secret },
      timeout: 30_000,
      failOnStatusCode: false,
    });
    lastStatus = loginResponse.status();
    if (lastStatus !== 429) break;
    lastBody = await loginResponse.text().catch(() => '');
    if (attempt === 4) break;
    const retryAfter = Number(loginResponse.headers()['retry-after']);
    const waitSec = Number.isFinite(retryAfter) && retryAfter > 0 ? Math.min(retryAfter, 60) : 10;
    console.warn(`[auth-utils] 登录 429 限流，${waitSec}s 后重试（${attempt + 1}/4）`);
    await page.waitForTimeout(waitSec * 1000);
  }
  if (!loginResponse || !loginResponse.ok()) {
    throw new Error(
      `登录失败: HTTP ${lastStatus}${lastBody ? ` ${lastBody}` : ''}` +
        (lastStatus === 429 ? '（限流已重试 4 次仍失败：检查是否有测试绕过会话缓存直接登录）' : '')
    );
  }

  // 兼容仍返回令牌的旧形态（仅用于填充本地会话元数据，缺失不报错）。
  const loginJson = await loginResponse.json().catch(() => ({ data: {} }));
  const data = loginJson.data || {};
  const user = data.user || {};
  const tenantId = Number(user.tenantId || user.tenant_id || 1);

  await page.goto(landingPath, { waitUntil: 'networkidle' });
  if (page.url().includes('/login')) {
    throw new Error(`登录后被重定向到 ${page.url()}：会话未生效`);
  }
  await writeSessionMetadata(page, { user, tenantId });
  uiSessionCache.set(username, {
    cookies: await page.context().cookies(),
    savedAt: Date.now(),
  });

  return page;
}

/**
 * 创建带认证的测试配置
 */
export const test = base.extend<{
  authenticatedPage: Page;
}>({
  authenticatedPage: async ({ page }, use) => {
    await loginAndReturn(page);
    await use(page);
  },
});

/**
 * 导出 expect 来自 playwright
 */
export { expect };
