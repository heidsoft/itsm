/**
 * ITSM 核心模块 Happy Path E2E 测试
 *
 * 目的：快速验证核心业务闭环可测性
 * 覆盖：工单、事件、问题、变更、服务请求、SLA、CMDB
 *
 * 运行方式：
 *   npx playwright test tests/e2e/happy-path.spec.ts
 */

import type { Page, APIResponse } from '@playwright/test';
import { test, expect } from '@playwright/test';
import { loginAsAdmin } from './test-utils';

// API 走相对路径：page.request 以 playwright baseURL（一次性栈代理，如
// http://127.0.0.1:3016）为前缀。此前硬编码 `http://localhost:8090` 直连后端，
// 本机多栈并存时 8090 被 dev 栈占用 → 打错栈（实测 401，幸好口令不同未写脏数据）。
// 写请求 403 的真因与代理无关：cookie 会话缺 X-CSRF-Token → 后端返
// 403 {"code":4031,"message":"CSRF token missing"}（curl 经代理实测取证），
// 见下方 csrfHeaders。
const API = '';

/**
 * 写请求的 CSRF 头（Double Submit Cookie）。
 * 后端 middleware/csrf.go：cookie 会话的 POST/PUT/DELETE 必须带 X-CSRF-Token，
 * 且每次验证通过后 rotate cookie —— 每个写请求前必须重新取，不能复用
 * （复用会在下一个写请求起 mismatch → 403）。GET 是安全方法，不需要。
 * 先例：tenant-provisioning.spec.ts、ticket-type-full-chain.support.ts。
 */
async function csrfHeaders(page: Page): Promise<Record<string, string>> {
  const resp = await page.request.get(`${API}/api/v1/csrf-token`);
  const json = (await resp.json().catch(() => ({}))) as { data?: { csrfToken?: string } };
  const token = json?.data?.csrfToken;
  if (!token) {
    throw new Error(`取 CSRF token 失败：HTTP ${resp.status()}`);
  }
  return { 'X-CSRF-Token': token };
}

/**
 * 辅助函数：验证 API 响应结构
 */
async function verifySuccessResponse(response: APIResponse, minDataFields: number = 1) {
  if (response.status() === 403) {
    const payload = await response.json();
    const reason = payload.message === 'CSRF token mismatch' ? 'CSRF mismatch' : 'forbidden';
    throw new Error(`${new URL(response.url()).pathname} HTTP 403 (${reason})`);
  }
  expect(response.status()).toBe(200);
  const json = await response.json();
  expect(json.code).toBe(0);
  expect(json).toHaveProperty('data');
  if (minDataFields > 0 && json.data) {
    expect(Object.keys(json.data).length).toBeGreaterThanOrEqual(minDataFields);
  }
  return json;
}

/**
 * 宽松成功断言：只校验 HTTP 200 + code 0，不查 data 键。
 * 用于 Success(c, nil) 且 Response.Data 带 omitempty 的端点
 * （实测 incidents acknowledge/resolve/close 返回体无 data 键）。
 */
async function verifySuccessOnly(response: APIResponse) {
  expect(response.status()).toBe(200);
  const json = await response.json();
  expect(json.code).toBe(0);
  return json;
}

test.describe('ITSM 核心模块 Happy Path E2E', () => {

  test.beforeEach(async ({ page }) => {
    await loginAsAdmin(page);
    // 以下用例只走 API。离开仪表盘，避免后台请求在取令牌和写入之间轮换共享 Cookie。
    await page.goto('about:blank');
  });

  // ===== 1. 工单 (Ticket) Happy Path =====
  test('1. 工单：创建 → 接受 → 解决 → 关闭', async ({ page }) => {
    // 1.1 创建工单
    const createResp = await page.request.post(`${API}/api/v1/tickets`, {
      headers: await csrfHeaders(page),
      data: {
        title: `Happy Path Ticket ${Date.now()}`,
        description: '核心模块 E2E 测试工单',
        priority: 'high',
        type: 'incident',
      },
    });
    const createJson = await verifySuccessResponse(createResp);
    const ticketId = createJson.data.id;
    expect(createJson.data.status).toBe('new');

    // 1.2 接受工单
    const acceptResp = await page.request.post(`${API}/api/v1/tickets/workflow/accept`, {
      headers: await csrfHeaders(page),
      data: { ticketId: ticketId },
    });
    await verifySuccessResponse(acceptResp);

    // 1.3 解决工单
    const resolveResp = await page.request.post(`${API}/api/v1/tickets/workflow/resolve`, {
      headers: await csrfHeaders(page),
      data: {
        ticketId: ticketId,
        resolution: '问题已修复',
        resolutionCategory: 'code_defect'
      },
    });
    await verifySuccessResponse(resolveResp);

    // 1.4 关闭工单
    const closeResp = await page.request.post(`${API}/api/v1/tickets/workflow/close`, {
      headers: await csrfHeaders(page),
      data: { ticketId: ticketId, closeNotes: '测试关闭', closeReason: '完成' },
    });
    await verifySuccessResponse(closeResp);

    // 1.5 验证工单状态
    const detailResp = await page.request.get(`${API}/api/v1/tickets/${ticketId}`);
    const detailJson = await verifySuccessResponse(detailResp, 5);
    expect(detailJson.data.status).toBe('closed');

    console.log(`✅ 工单 Happy Path 完成: ticketId=${ticketId}`);
  });

  // ===== 2. 事件 (Incident) Happy Path =====
  test('2. 事件：创建 → 确认 → 评论 → 解决 → 关闭', async ({ page }) => {
    // 2.1 创建事件
    const createResp = await page.request.post(`${API}/api/v1/incidents`, {
      headers: await csrfHeaders(page),
      data: {
        title: `Happy Path Incident ${Date.now()}`,
        description: '核心模块 E2E 测试事件',
        severity: 'high',
        priority: 'high',
        type: 'incident',
        source: 'monitoring',
      },
    });
    const createJson = await verifySuccessResponse(createResp);
    const incidentId = createJson.data.id;
    expect(createJson.data.status).toBe('new');

    // 2.2 确认事件（acknowledge 设计上 Success(c, nil)：响应无 data 键，
    // 只校验 200 + code 0，不能用 verifySuccessResponse 的 data 断言）
    const ackResp = await page.request.post(`${API}/api/v1/incidents/${incidentId}/acknowledge`, {
      headers: await csrfHeaders(page),
      data: { comment: '已确认' },
    });
    await verifySuccessOnly(ackResp);

    // 2.3 添加评论
    const commentResp = await page.request.post(`${API}/api/v1/incidents/${incidentId}/comments`, {
      headers: await csrfHeaders(page),
      data: { content: '处理中', isInternal: false },
    });
    await verifySuccessResponse(commentResp);

    // 2.4 推进到 in_progress：状态机 acknowledged → {in_progress, on_hold,
    // cancelled}，不允许 acknowledged 直接 resolve（实测 409）；无专用端点，
    // 走通用更新入口透传 status（common/constants.go incidentStatusTransitions）。
    const startResp = await page.request.put(`${API}/api/v1/incidents/${incidentId}`, {
      headers: await csrfHeaders(page),
      data: { status: 'in_progress' },
    });
    await verifySuccessResponse(startResp);

    // 2.5 解决事件（in_progress → resolved 合法）
    const resolveResp = await page.request.post(`${API}/api/v1/incidents/${incidentId}/resolve`, {
      headers: await csrfHeaders(page),
      data: { resolution: '已恢复', resolutionCategory: 'environment' },
    });
    await verifySuccessOnly(resolveResp);

    // 2.6 关闭事件（resolved → closed；必填字段是 closeNotes 不是 comment）
    const closeResp = await page.request.post(`${API}/api/v1/incidents/${incidentId}/close`, {
      headers: await csrfHeaders(page),
      data: { closeNotes: '已关闭' },
    });
    await verifySuccessOnly(closeResp);

    console.log(`✅ 事件 Happy Path 完成: incidentId=${incidentId}`);
  });

  // ===== 3. 问题 (Problem) Happy Path =====
  test('3. 问题：创建 → 调查 → 根因 → 关闭', async ({ page }) => {
    // 3.1 创建问题
    const createResp = await page.request.post(`${API}/api/v1/problems`, {
      headers: await csrfHeaders(page),
      data: {
        title: `Happy Path Problem ${Date.now()}`,
        description: '核心模块 E2E 测试问题',
        priority: 'high',
        impactScope: 'high',
        riskLevel: 'medium',
      },
    });
    const createJson = await verifySuccessResponse(createResp);
    const problemId = createJson.data.id;

    // 3.2 开始调查
    const investigateResp = await page.request.post(`${API}/api/v1/problems/${problemId}/investigate`, {
      headers: await csrfHeaders(page),
      data: { comment: '开始调查' },
    });
    await verifySuccessResponse(investigateResp);

    // 3.3 添加根因分析
    const rcaResp = await page.request.put(`${API}/api/v1/problems/${problemId}/root-cause`, {
      headers: await csrfHeaders(page),
      data: { rootCause: '资源泄漏', causeCategory: 'resource_leak' },
    });
    await verifySuccessResponse(rcaResp);

    // 3.4 推进到 resolved：状态机 investigating → {identified, resolved}，
    // 不允许 investigating 直接 close（实测 409）；无专用 resolve 端点，
    // 走通用更新入口透传 status（handlers/problem/service.go problemStatusTransitions）。
    const resolveStep = await page.request.put(`${API}/api/v1/problems/${problemId}`, {
      headers: await csrfHeaders(page),
      data: { status: 'resolved' },
    });
    await verifySuccessResponse(resolveStep);

    // 3.5 关闭问题（resolved → closed；关闭前必须有 rootCause + resolution
    // —— validateCloseEvidence 商业不变量，二者本序列均已提供）
    const closeResp = await page.request.post(`${API}/api/v1/problems/${problemId}/close`, {
      headers: await csrfHeaders(page),
      data: { resolution: '已修复', comment: '问题已解决' },
    });
    await verifySuccessResponse(closeResp);

    console.log(`✅ 问题 Happy Path 完成: problemId=${problemId}`);
  });

  // ===== 4. 变更 (Change) Happy Path =====
  test('4. 变更：创建 → 提交 → 审批摘要与影响评估', async ({ page }) => {
    // 4.1 创建变更
    const createResp = await page.request.post(`${API}/api/v1/changes`, {
      headers: await csrfHeaders(page),
      data: {
        title: `Happy Path Change ${Date.now()}`,
        description: '核心模块 E2E 测试变更',
        justification: '业务需求',
        type: 'normal',
        priority: 'medium',
        impactScope: 'low',
        riskLevel: 'low',
      },
    });
    const createJson = await verifySuccessResponse(createResp);
    const changeId = createJson.data.id;
    expect(createJson.data.status).toBe('draft');

    // 普通变更链需要技术负责人和变更经理。实践角色只能通过 roleIds 分配。
    const rolesResp = await page.request.get(`${API}/api/v1/roles?page=1&pageSize=100`);
    const rolesJson = await verifySuccessResponse(rolesResp);
    const changeManager = ((rolesJson.data.items ?? []) as Array<{ id: number; code: string }>).find(
      r => r.code === 'change_manager'
    );
    expect(changeManager, '内置角色 change_manager 不在 roles 表中').toBeTruthy();
    const ts = Date.now();
    const approverResp = await page.request.post(`${API}/api/v1/users`, {
      headers: await csrfHeaders(page),
      data: {
        username: `hp_approver_${ts}`,
        email: `hp_approver_${ts}@e2e.invalid`,
        name: 'E2E 变更审批人',
        password: `E2e!Chg${ts}x7`,
        role: 'it_admin',
        roleIds: [changeManager!.id],
      },
    });
    const approverJson = await verifySuccessResponse(approverResp);
    const approverId = approverJson.data.id as number;
    expect(approverId).toBeTruthy();

    // 4.2 提交变更（审批人必须 ≠ 创建人，否则被反自审守卫拒成 409）
    const submitResp = await page.request.post(`${API}/api/v1/changes/${changeId}/submit`, {
      headers: await csrfHeaders(page),
      data: {
        comment: '请审批',
        approverIds: [approverId],
      },
    });
    const submitted = await verifySuccessResponse(submitResp);
    expect(submitted.data.status).not.toBe('draft');

    // 4.3 获取审批摘要
    const summaryResp = await page.request.get(`${API}/api/v1/changes/${changeId}/approval-summary`);
    await verifySuccessResponse(summaryResp);

    // 4.4 获取风险评估
    const riskResp = await page.request.get(`${API}/api/v1/changes/${changeId}/risk-assessment`);
    await verifySuccessResponse(riskResp);

    // 4.5 获取 CMDB 影响摘要
    const cmdbResp = await page.request.get(`${API}/api/v1/changes/${changeId}/cmdb-impact`);
    await verifySuccessResponse(cmdbResp);

    console.log(`✅ 变更 Happy Path 完成: changeId=${changeId}`);
  });

  // ===== 5. 服务请求 (Service Request) Happy Path =====
  // 审批链语义由 business-flows/approval-workflow.spec.ts（L2 场景 C）覆盖：
  // 本用例走免审批目录——e2e 栈只 seed admin 一个账号，而审批链有自审批禁令
  // （发起人被剔除候选池，manager/it_admin/security_admin 均无他人可批），
  // 「admin 发起 + 三级审批」在单账号栈上必然 400 fail-closed（实测取证）。
  test('5. 服务请求：创建目录 → 申请 → 免审批直达履约门禁', async ({ page }) => {
    // 5.1 创建免审批服务目录
    const catalogResp = await page.request.post(`${API}/api/v1/service-catalogs`, {
      headers: await csrfHeaders(page),
      data: {
        name: `Happy Path Catalog ${Date.now()}`,
        description: '核心模块 E2E 测试服务目录',
        category: '软件',
        deliveryTime: '3',
        status: 'enabled',
        requiresApproval: false,
      },
    });
    const catalogJson = await verifySuccessResponse(catalogResp);
    const catalogId = catalogJson.data.id;

    // 5.2 创建服务请求（complianceAck 为必填业务确认）
    const requestResp = await page.request.post(`${API}/api/v1/service-requests`, {
      headers: await csrfHeaders(page),
      data: {
        catalogId: catalogId,
        title: `Happy Path Request ${Date.now()}`,
        reason: '工作需要',
        complianceAck: true,
        expireAt: new Date(Date.now() + 7 * 24 * 60 * 60 * 1000).toISOString(),
      },
    });
    const requestJson = await verifySuccessResponse(requestResp);
    const requestId = requestJson.data.id;

    // 5.3 免审批目录不生成审批行，直接进入履约门禁 security_approved
    //（handlers/service_request/service.go：!cat.RequiresApproval 分支）
    expect(requestJson.data.status).toBe('security_approved');
    expect(requestJson.data.totalLevels).toBe(0);

    console.log(`✅ 服务请求 Happy Path 完成: catalogId=${catalogId}, requestId=${requestId}`);
  });

  // ===== 6. SLA Happy Path =====
  test('6. SLA：统计 → 监控 → 合规报告', async ({ page }) => {
    // 6.1 获取 SLA 统计
    const statsResp = await page.request.get(`${API}/api/v1/sla/stats`);
    const statsJson = await verifySuccessResponse(statsResp);

    // 6.2 触发 SLA 监控
    const monitorResp = await page.request.post(`${API}/api/v1/sla/monitoring`, { headers: await csrfHeaders(page), data: {} });
    const monitorJson = await verifySuccessResponse(monitorResp, 2);

    // 6.3 获取合规报告
    const complianceResp = await page.request.get(
      `${API}/api/v1/sla/compliance-report?startDate=2026-01-01&endDate=2026-12-31`
    );
    await verifySuccessResponse(complianceResp);

    console.log(`✅ SLA Happy Path 完成: stats=${JSON.stringify(statsJson.data)}`);
  });

  // ===== 7. CMDB Happy Path =====
  test('7. CMDB：创建 CI 类型 → 创建 CI 实例 → 查询', async ({ page }) => {
    // 7.1 创建 CI 类型
    const typeResp = await page.request.post(`${API}/api/v1/cmdb/ci-types`, {
      headers: await csrfHeaders(page),
      data: {
        name: `Server ${Date.now()}`,
        description: '核心模块 E2E 测试 CI 类型',
        category: 'hardware',
        attributes: [
          { name: 'ip_address', type: 'string', required: true },
          { name: 'os_version', type: 'string', required: false },
        ],
      },
    });
    const typeJson = await verifySuccessResponse(typeResp);
    const ciTypeId = typeJson.data.id;

    // 7.2 创建 CI 实例
	const ciResp = await page.request.post(`${API}/api/v1/configuration-items`, {
      headers: await csrfHeaders(page),
      data: {
        ciTypeId: ciTypeId,
        name: `Test Server ${Date.now()}`,
        status: 'active',
        serialNumber: `SN-${Date.now()}`,
      },
    });
    const ciJson = await verifySuccessResponse(ciResp);
    const ciId = ciJson.data.id;

    // 7.3 查询 CI 详情
	const detailResp = await page.request.get(`${API}/api/v1/configuration-items/${ciId}`);
    await verifySuccessResponse(detailResp, 3);

    // 7.4 列出 CI 实例
	const listResp = await page.request.get(`${API}/api/v1/configuration-items?ciTypeId=${ciTypeId}&page=1&size=10`);
    await verifySuccessResponse(listResp);

    console.log(`✅ CMDB Happy Path 完成: ciTypeId=${ciTypeId}, ciId=${ciId}`);
  });

  // ===== 8. Dashboard Happy Path =====
  test('8. Dashboard：总览 → KPI 指标', async ({ page }) => {
    // 8.1 获取总览
    const overviewResp = await page.request.get(`${API}/api/v1/dashboard/overview`);
    const overviewJson = await verifySuccessResponse(overviewResp, 2);

    // 8.2 验证 KPI 指标
    if (overviewJson.data.kpiMetrics) {
      expect(Array.isArray(overviewJson.data.kpiMetrics)).toBeTruthy();
    }

    console.log(`✅ Dashboard Happy Path 完成`);
  });

});
