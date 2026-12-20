/**
 * FLOW-9: 多租户零跨租户泄露
 * Priority: P1
 *
 * 完整链路: 租户A 用户创建资源 → 租户B 用户无法访问 → 断言明确为 403/404
 *
 * QA-0365（PR #331 CI 首跑实测）：本 spec 原先共用同租户夹具（tenant1admin 与
 * user1 都由 default 租户的管理员供给），「跨租户必须被拒」的前提不成立——
 * 同租户访问返回 200 是合法行为，不是产品泄漏。现改用真跨租户夹具
 * `tenant2admin`（独立租户内的 super_admin，见 fixtures/auth.ts 与
 * harness.provisionCrossTenantAdmin），断言前提恢复成立，门禁语义不变。
 *
 * 凭证语义（见 fixtures/auth.ts 头注释）：登录后凭证只在 HttpOnly cookie 里，
 * `Authorization: Bearer <会话句柄>` 只会发出未认证请求（401），断言到的是
 * 「没登录」而不是「跨租户被拒」。因此跨租写路径（UPDATE/DELETE）同样走
 * 夹具的 cookie 会话（apiPut/apiDelete），与 GET/LIST 同一授权通道，断言的
 * 才是真正的权限边界。
 *
 * FIXED: 不再接受 [200, 403] 两种结果，明确断言跨租户访问必须返回 403 或 404，
 * 且响应体不得包含对方租户的数据。
 */
import { test, expect } from '../fixtures/auth';

test.describe('FLOW-9: 多租户隔离验证', () => {
  test('T074-FLOW9 - 租户隔离：跨租户 GET/LIST/UPDATE/DELETE 必须拒绝', async ({
    loginAs,
    apiGet,
    apiPost,
    apiPut,
    apiDelete,
  }) => {
    // tenant2admin 落在独立夹具租户（tenant-2），user1 在 default 租户——真跨租户。
    const tenant2Token = await loginAs('tenant2admin');
    const user1Token = await loginAs('user1'); // 不同租户的普通用户

    // ── Step 1: 租户2 管理员创建工单 ──────────────────────────────
    const createResp = await apiPost(tenant2Token, '/api/v1/tickets', {
      title: `FLOW-9-TENANT2-${Date.now()}`,
      description: '此工单属于租户2 管理员',
      priority: 'low',
      category: 'general',
    });
    expect(createResp.status, '租户2 管理员必须能创建工单').toBe(200);
    const ticket1Id = createResp.data?.data?.id;
    expect(ticket1Id, '返回的 ticket id 不能为空').toBeTruthy();

    // ── Step 2: user1 GET 租户2 的工单（按 ID）→ 必须 403 或 404 ──
    const crossGetResp = await apiGet(user1Token, `/api/v1/tickets/${ticket1Id}`);
    expect(
      [403, 404],
      `user1 GET 租户2 工单(${ticket1Id})必须被拒绝，实际状态: ${crossGetResp.status}`,
    ).toContain(crossGetResp.status);
    const crossGetBody = JSON.stringify(crossGetResp.data ?? '');
    expect(
      crossGetBody,
      '跨租户响应体不得泄露租户2 的工单标题',
    ).not.toContain('FLOW-9-TENANT2');

    // ── Step 3: user1 LIST 工单 → 列表中不得包含租户2 的工单 ──
    const listResp = await apiGet(user1Token, '/api/v1/tickets?page=1&size=50');
    expect(listResp.status, 'user1 LIST 工单应该成功').toBe(200);
    const ticketList: Array<{ id: number; title?: string }> =
      listResp.data?.data?.items ?? listResp.data?.data ?? [];
    const found = ticketList.find(item => item.id === ticket1Id);
    expect(
      found,
      `user1 工单列表中不应包含租户2 的工单(id=${ticket1Id})，实际列表: ${JSON.stringify(
        ticketList.map(i => i.id),
      )}`,
    ).toBeUndefined();

    // ── Step 4: user1 UPDATE 租户2 的工单 → 必须 403 或 404 ─────
    const crossPutResp = await apiPut(user1Token, `/api/v1/tickets/${ticket1Id}`, {
      title: '黑客修改',
    });
    expect(
      [403, 404],
      `user1 UPDATE 租户2 工单(${ticket1Id})必须被拒绝，实际状态: ${crossPutResp.status}`,
    ).toContain(crossPutResp.status);
    const crossPutBody = JSON.stringify(crossPutResp.data ?? '');
    expect(
      crossPutBody,
      '跨租户 UPDATE 响应体不得泄露租户2 的工单标题',
    ).not.toContain('FLOW-9-TENANT2');

    // ── Step 5: user1 DELETE 租户2 的工单 → 必须 403 或 404 ─────
    const crossDeleteResp = await apiDelete(user1Token, `/api/v1/tickets/${ticket1Id}`);
    expect(
      [403, 404],
      `user1 DELETE 租户2 工单(${ticket1Id})必须被拒绝，实际状态: ${crossDeleteResp.status}`,
    ).toContain(crossDeleteResp.status);
    const crossDeleteBody = JSON.stringify(crossDeleteResp.data ?? '');
    expect(
      crossDeleteBody,
      '跨租户 DELETE 响应体不得泄露租户2 的工单标题',
    ).not.toContain('FLOW-9-TENANT2');

    // ── Step 6: 访问不存在的资源 ID → 必须 403 或 404 ─────────────
    const nonExistentGet = await apiGet(tenant2Token, '/api/v1/tickets/999999');
    expect(
      [403, 404],
      `租户2 管理员 GET 不存在的工单应返回 403/404，实际: ${nonExistentGet.status}`,
    ).toContain(nonExistentGet.status);

    // ── Step 7: 清理（由资源属主执行）────────────────────────────
    await apiDelete(tenant2Token, `/api/v1/tickets/${ticket1Id}`);
  });

  test('T075-FLOW9 - 租户隔离：LIST 必须按 tenant 过滤，不得返回跨租户数据', async ({
    loginAs,
    apiGet,
    apiPost,
    apiDelete,
  }) => {
    // admin 与 tenant2admin 分属 default 租户与夹具租户——真跨租户对。
    const adminToken = await loginAs('admin');
    const tenant2Token = await loginAs('tenant2admin');

    // admin 创建工单
    const respAdmin = await apiPost(adminToken, '/api/v1/tickets', {
      title: `FLOW9-ADMIN-${Date.now()}`,
      description: 'admin 的工单',
      priority: 'low',
      category: 'general',
    });
    expect(respAdmin.status).toBe(200);
    const adminTicketId = respAdmin.data?.data?.id;

    // 租户2 管理员创建工单
    const respTenant2 = await apiPost(tenant2Token, '/api/v1/tickets', {
      title: `FLOW9-TENANT2-${Date.now()}`,
      description: '租户2 的工单',
      priority: 'low',
      category: 'general',
    });
    expect(respTenant2.status).toBe(200);
    const tenant2TicketId = respTenant2.data?.data?.id;

    // admin LIST：不得出现租户2 的工单标题
    const listAdmin = await apiGet(adminToken, '/api/v1/tickets?page=1&size=100');
    expect(listAdmin.status).toBe(200);
    const adminTitles: string[] =
      listAdmin.data?.data?.items?.map((i: { title?: string }) => i.title) ??
      listAdmin.data?.data?.map((i: { title?: string }) => i.title) ??
      [];
    expect(
      adminTitles.some(t => t?.includes('FLOW9-TENANT2')),
      `admin 列表不应包含租户2 的工单，实际标题: ${JSON.stringify(adminTitles)}`,
    ).toBe(false);
    // 必须包含自己的
    expect(
      adminTitles.some(t => t?.includes('FLOW9-ADMIN')),
      `admin 列表必须包含自己的工单`,
    ).toBe(true);

    // 租户2 管理员 LIST：不得出现 admin 的工单标题
    const listTenant2 = await apiGet(tenant2Token, '/api/v1/tickets?page=1&size=100');
    expect(listTenant2.status).toBe(200);
    const tenant2Titles: string[] =
      listTenant2.data?.data?.items?.map((i: { title?: string }) => i.title) ??
      listTenant2.data?.data?.map((i: { title?: string }) => i.title) ??
      [];
    expect(
      tenant2Titles.some(t => t?.includes('FLOW9-ADMIN')),
      `租户2 管理员列表不应包含 admin 的工单，实际标题: ${JSON.stringify(tenant2Titles)}`,
    ).toBe(false);
    expect(
      tenant2Titles.some(t => t?.includes('FLOW9-TENANT2')),
      `租户2 管理员列表必须包含自己的工单`,
    ).toBe(true);

    // 清理（各自删自己的）
    if (adminTicketId) await apiDelete(adminToken, `/api/v1/tickets/${adminTicketId}`);
    if (tenant2TicketId) await apiDelete(tenant2Token, `/api/v1/tickets/${tenant2TicketId}`);
  });
});
