import { serviceRequestAPI } from '@/lib/api/service-request-api';

jest.mock('@/lib/api/api-config', () => ({
  API_BASE_URL: 'http://localhost:8090',
}));

jest.mock('@/lib/auth/token-storage', () => ({
  getTenantCode: jest.fn().mockReturnValue('test-tenant'),
}));

// Mock global fetch
global.fetch = jest.fn();
const mockFetch = global.fetch as jest.Mock;

describe('ServiceRequestAPI', () => {
  beforeEach(() => { jest.clearAllMocks(); });

  const mockSuccessResponse = (data: unknown) => {
    mockFetch.mockResolvedValue({
      ok: true,
      json: async () => ({ code: 0, message: 'success', data }),
    });
  };

  describe('getUserServiceRequests', () => {
    it('解析五键信封并原样透传分页元数据', async () => {
      mockSuccessResponse({
        items: [{ id: 1, requestNumber: 'SR-202609-000001', status: 'submitted' }],
        total: 25,
        page: 2,
        pageSize: 10,
        totalPages: 3,
      });

      const result = await serviceRequestAPI.getUserServiceRequests({ page: 2, pageSize: 10 });

      expect(mockFetch).toHaveBeenCalledWith(
        'http://localhost:8090/api/v1/service-requests/me?page=2&pageSize=10',
        expect.any(Object)
      );
      expect(result.items).toHaveLength(1);
      expect(result.total).toBe(25);
      expect(result.page).toBe(2);
      expect(result.pageSize).toBe(10);
      expect(result.totalPages).toBe(3);
    });

    it('只发送 page/pageSize，不再发送 size、userId 等后端不识别的别名', async () => {
      mockSuccessResponse({ items: [], total: 0, page: 1, pageSize: 20, totalPages: 0 });

      await serviceRequestAPI.getUserServiceRequests({ page: 1, status: 'delivered' });

      const [url] = mockFetch.mock.calls[0] as [string];
      expect(url).toBe('http://localhost:8090/api/v1/service-requests/me?page=1&status=delivered');
      expect(url).not.toContain('size=');
      expect(url).not.toContain('userId=');
    });
  });

  describe('getServiceRequests', () => {
    it('待受理队列只发送可见范围子集参数，不伪造 userId 放宽权限', async () => {
      mockSuccessResponse({
        items: [{ id: 17, status: 'security_approved', processorId: null }],
        total: 1,
        page: 1,
        pageSize: 20,
        totalPages: 1,
      });

      const result = await serviceRequestAPI.getServiceRequests({
        page: 1,
        pageSize: 20,
        scope: 'queue',
      });

      expect(mockFetch).toHaveBeenCalledWith(
        'http://localhost:8090/api/v1/service-requests?page=1&pageSize=20&scope=queue',
        expect.any(Object)
      );
      expect(result.items).toHaveLength(1);
      expect(result.total).toBe(1);
      expect(result.totalPages).toBe(1);
    });

    it('状态/关键字/目录/时间等过滤参数按后端契约透传', async () => {
      mockSuccessResponse({ items: [], total: 0, page: 1, pageSize: 20, totalPages: 0 });

      await serviceRequestAPI.getServiceRequests({
        status: 'provisioning',
        keyword: ' VPN ',
        catalogId: 2,
        serviceType: 'custom',
        createdFrom: '2026-12-01T00:00:00Z',
        unclaimed: true,
      });

      const [url] = mockFetch.mock.calls[0] as [string];
      expect(url).toBe(
        'http://localhost:8090/api/v1/service-requests?status=provisioning&keyword=VPN&unclaimed=true&catalogId=2&serviceType=custom&createdFrom=2026-12-01T00%3A00%3A00Z'
      );
      expect(url).not.toContain('userId=');
    });
  });

  describe('getPendingApprovals', () => {
    it('待办收件箱同样按五键信封解析', async () => {
      mockSuccessResponse({
        items: [{ id: 7, requestNumber: 'SR-202609-000007', status: 'submitted' }],
        total: 1,
        page: 1,
        pageSize: 20,
        totalPages: 1,
      });

      const result = await serviceRequestAPI.getPendingApprovals({ page: 1 });

      expect(mockFetch).toHaveBeenCalledWith(
        'http://localhost:8090/api/v1/service-requests/approvals/pending?page=1',
        expect.any(Object)
      );
      expect(result.items).toHaveLength(1);
      expect(result.totalPages).toBe(1);
    });
  });

  describe('getServiceRequestDetails', () => {
    it('should get service request details', async () => {
      mockSuccessResponse({ id: 1, catalogId: 2, requesterId: 3, status: 'submitted', version: 1, createdAt: '' });
      const result = await serviceRequestAPI.getServiceRequestDetails(1);
      expect(mockFetch).toHaveBeenCalledWith(
        expect.stringContaining('/api/v1/service-requests/1'),
        expect.any(Object)
      );
      expect(result.id).toBe(1);
    });
  });

  describe('createServiceRequest', () => {
    it('should create a service request', async () => {
      const data = { catalogId: 1, complianceAck: true };
      mockSuccessResponse({ id: 10, ...data, status: 'submitted', version: 1, createdAt: '' });
      const result = await serviceRequestAPI.createServiceRequest(data);
      expect(mockFetch).toHaveBeenCalledWith(
        expect.stringContaining('/api/v1/service-requests'),
        expect.objectContaining({ method: 'POST' })
      );
    });
  });

  describe('updateServiceRequestStatus', () => {
    it('should update status', async () => {
      mockSuccessResponse({ id: 1, status: 'delivered' });
      await serviceRequestAPI.updateServiceRequestStatus(1, 'delivered', 'Done');
      expect(mockFetch).toHaveBeenCalledWith(
        expect.stringContaining('/api/v1/service-requests/1/status'),
        expect.objectContaining({ method: 'PUT' })
      );
    });
  });

  describe('applyApprovalAction', () => {
    it('should apply approval action', async () => {
      mockSuccessResponse({ id: 1, status: 'security_approved' });
      await serviceRequestAPI.applyApprovalAction(1, { action: 'approve', comment: 'OK' });
      expect(mockFetch).toHaveBeenCalledWith(
        expect.stringContaining('/api/v1/service-requests/1/approvals'),
        expect.objectContaining({ method: 'POST' })
      );
    });
  });

  describe('startProvisioning', () => {
    it('should start provisioning', async () => {
      mockSuccessResponse({ task: { id: 1, status: 'pending' } });
      const result = await serviceRequestAPI.startProvisioning(1);
      expect(mockFetch).toHaveBeenCalledWith(
        expect.stringContaining('/api/v1/service-requests/1/provision'),
        expect.objectContaining({ method: 'POST' })
      );
    });
  });

  describe('provisioning recovery', () => {
    it('retry hits the retry route with the reason in the body', async () => {
      mockSuccessResponse({ id: 7, status: 'pending', attemptCount: 1, maxAttempts: 5 });
      await serviceRequestAPI.retryProvisioningTask(7, '凭据已更新');
      expect(mockFetch).toHaveBeenCalledWith(
        expect.stringContaining('/api/v1/provisioning-tasks/7/retry'),
        expect.objectContaining({
          method: 'POST',
          body: JSON.stringify({ reason: '凭据已更新' }),
        })
      );
    });

    it('resolve sends outcome and note (note is mandatory server-side)', async () => {
      mockSuccessResponse({ id: 7, status: 'succeeded', resolvedByUserId: 3 });
      await serviceRequestAPI.resolveProvisioningTask(7, 'delivered', '资源已在控制台手工创建');
      expect(mockFetch).toHaveBeenCalledWith(
        expect.stringContaining('/api/v1/provisioning-tasks/7/resolve'),
        expect.objectContaining({
          method: 'POST',
          body: JSON.stringify({ outcome: 'delivered', note: '资源已在控制台手工创建' }),
        })
      );
    });
  });

  describe('assignServiceRequest', () => {
    it('分派/转派走后端 POST /:id/assign，并回传规范化后的责任人与可选原因', async () => {
      mockSuccessResponse({ id: 17, status: 'provisioning', processorId: 5, version: 4 });

      const result = await serviceRequestAPI.assignServiceRequest(17, {
        assigneeId: 5,
        reason: '转交执行人完成 VPN 开通',
      });

      expect(mockFetch).toHaveBeenCalledWith(
        'http://localhost:8090/api/v1/service-requests/17/assign',
        expect.objectContaining({
          method: 'POST',
          body: JSON.stringify({ assigneeId: 5, reason: '转交执行人完成 VPN 开通' }),
        })
      );
      expect(result.processorId).toBe(5);
      expect(result.status).toBe('provisioning');
    });

    it('不向后端发送客户端伪造的 tenantId 或 actorId', async () => {
      mockSuccessResponse({ id: 17, status: 'provisioning', processorId: 5 });
      await serviceRequestAPI.assignServiceRequest(17, { assigneeId: 5 });
      const assignCall = mockFetch.mock.calls.find(
        ([url, init]) =>
          url === 'http://localhost:8090/api/v1/service-requests/17/assign' &&
          (init as RequestInit).method === 'POST'
      ) as [string, RequestInit] | undefined;
      expect(assignCall).toBeDefined();
      const body = JSON.parse(String(assignCall?.[1].body)) as Record<string, unknown>;
      expect(body).toEqual({ assigneeId: 5 });
      expect(body).not.toHaveProperty('tenantId');
      expect(body).not.toHaveProperty('actorId');
    });
  });

  describe('healthCheck', () => {
    it('should check health', async () => {
      mockSuccessResponse({ status: 'ok' });
      const result = await serviceRequestAPI.healthCheck();
      expect(mockFetch).toHaveBeenCalledWith(
        expect.stringContaining('/api/v1/health'),
        expect.any(Object)
      );
    });
  });
});
