import { randomUUID } from 'node:crypto';
import { test, expect } from '../fixtures/auth';
import type { ApiResponse } from '../harness';

function success(response: ApiResponse) {
  expect(response.status).toBe(200);
  expect(response.data).toMatchObject({ code: 0 });
  if (typeof response.data === 'string') throw new Error('响应缺少业务信封');
  return response.data.data;
}

function responseObject(response: ApiResponse) {
  const data = success(response);
  if (typeof data !== 'object' || data === null || Array.isArray(data)) {
    throw new Error('业务数据应为对象');
  }
  return data as Record<string, unknown>;
}

function idOf(record: Record<string, unknown>) {
  const id = record.id;
  if (typeof id !== 'number' || !Number.isSafeInteger(id) || id <= 0) {
    throw new Error('响应缺少有效的业务 ID');
  }
  return id;
}

test('T072-FLOW4 - 员工申请、审批、管理员受理分派、经办人交付和员工回查', async ({
  loginAs,
  apiGet,
  apiPost,
  apiPut,
  apiDelete,
}) => {
  const admin = await loginAs('admin');
  const employee = await loginAs('user1');
  const manager = await loginAs('manager1');
  const engineer = await loginAs('engineer1');
  const adminId = idOf(responseObject(await apiGet(admin, '/api/v1/auth/me')));
  const requesterId = idOf(responseObject(await apiGet(employee, '/api/v1/auth/me')));
  const approverId = idOf(responseObject(await apiGet(manager, '/api/v1/auth/me')));
  const assigneeId = idOf(responseObject(await apiGet(engineer, '/api/v1/auth/me')));
  expect(new Set([adminId, requesterId, approverId, assigneeId]).size).toBe(4);

  const title = 'FLOW4-VPN-' + randomUUID();
  const catalogs = '/api/v1/service-catalogs';
  const requests = '/api/v1/service-requests';
  const chains = '/api/v1/approval-chains';
  const catalogId = idOf(
    responseObject(
      await apiPost(admin, catalogs, {
        name: title,
        category: 'network',
        serviceType: 'custom',
        deliveryTime: '1',
        status: 'enabled',
        requiresApproval: true,
        approvalLevel: 1,
        approvers: [approverId],
      })
    )
  );
  let chainId: number | undefined;
  try {
    chainId = idOf(
      responseObject(
        await apiPost(admin, chains, {
          name: title,
          entityType: 'service_request',
          status: 'active',
          chain: [
            {
              level: 1,
              name: 'VPN 审批',
              approverId,
              role: 'manager',
              isRequired: true,
              approvalType: 'serial',
              threshold: 1,
              fallbackAction: 'block',
            },
          ],
        })
      )
    );
    expect(responseObject(await apiGet(employee, catalogs + '/' + catalogId))).toMatchObject({
      id: catalogId,
      name: title,
      status: 'enabled',
      requiresApproval: true,
    });
    const created = responseObject(
      await apiPost(employee, requests, {
        title,
        catalogId,
        reason: '远程办公 VPN 申请',
        complianceAck: true,
        dataClassification: 'internal',
      })
    );
    const id = idOf(created);
    const path = requests + '/' + id;
    const identity = { id, title, requesterId, catalogId };
    expect(created).toMatchObject({ ...identity, status: 'submitted', totalLevels: 1 });

    const businessKey = 'service_request:' + id;
    const instances = async () => {
      const data = responseObject(
        await apiGet(
          admin,
          '/api/v1/bpmn/process-instances?businessKey=' + encodeURIComponent(businessKey)
        )
      );
      return data.items;
    };
    await expect.poll(instances, { timeout: 30000 }).toEqual([
      expect.objectContaining({
        businessKey,
        status: 'running',
        currentActivityId: 'Activity_Approval_L1',
      }),
    ]);
    expect(responseObject(await apiGet(manager, path))).toMatchObject({
      ...identity,
      canApprove: true,
    });
    const approved = responseObject(
      await apiPost(manager, path + '/approval', {
        action: 'approve',
        comment: '同意开通 VPN',
      })
    );
    expect(approved).toMatchObject({
      ...identity,
      status: 'security_approved',
      approvals: [{ approverId, action: 'approve', status: 'approved' }],
    });

    // 未绑定受理队列的目录由管理员办理。拒绝后重新读取申请，检查状态、经办人及审批记录。
    const read = async () => responseObject(await apiGet(employee, path));
    const before = await read();
    const denied = await apiPut(employee, path + '/status', { status: 'provisioning' });
    expect(denied.status).toBe(403);
    expect(denied.data).toMatchObject({ code: 2003 });
    expect(await read()).toEqual(before);

    const queue = responseObject(
      await apiGet(admin, requests + '?scope=queue&catalogId=' + catalogId)
    );
    expect(queue.items).toContainEqual(
      expect.objectContaining({ ...identity, status: 'security_approved' })
    );
    expect(
      responseObject(await apiPut(admin, path + '/status', { status: 'provisioning' }))
    ).toMatchObject({
      ...identity,
      status: 'provisioning',
      processorId: adminId,
      startedAt: expect.any(String),
    });
    const accepted = await read();
    const invalid = await apiPost(admin, path + '/assign', { assigneeId: requesterId });
    expect(invalid.status).toBe(400);
    expect(invalid.data).toMatchObject({ code: 1001 });
    expect(await read()).toEqual(accepted);
    expect(responseObject(await apiPost(admin, path + '/assign', { assigneeId }))).toMatchObject({
      ...identity,
      processorId: assigneeId,
      status: 'provisioning',
    });
    expect(responseObject(await apiGet(engineer, path))).toMatchObject({
      ...identity,
      manualDeliveryTarget: 'delivered',
    });
    const assigned = await read();
    expect(assigned).toMatchObject({ processorId: assigneeId, status: 'provisioning' });
    expect(assigned.version).toBeGreaterThan(Number(accepted.version));
    const delivered = responseObject(
      await apiPut(engineer, path + '/status', { status: 'delivered' })
    );
    expect(delivered).toMatchObject({
      ...identity,
      processorId: assigneeId,
      status: 'delivered',
      completedAt: expect.any(String),
    });
    await expect
      .poll(instances, { timeout: 30000 })
      .toEqual([expect.objectContaining({ businessKey, status: 'completed' })]);
    expect(await read()).toMatchObject({
      ...identity,
      status: 'delivered',
      processorId: assigneeId,
      completedAt: delivered.completedAt,
      approvals: approved.approvals,
    });
  } finally {
    if (chainId) success(await apiDelete(admin, chains + '/' + chainId));
    success(await apiDelete(admin, catalogs + '/' + catalogId));
  }
});
