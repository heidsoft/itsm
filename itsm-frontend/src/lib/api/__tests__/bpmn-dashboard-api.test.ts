import { BPMNDashboardApi } from '@/lib/api/bpmn-dashboard-api';
import { httpClient } from '@/lib/api/http-client';

jest.mock('@/lib/api/http-client', () => ({
  httpClient: {
    get: jest.fn(),
    post: jest.fn(),
    put: jest.fn(),
    delete: jest.fn(),
    patch: jest.fn(),
  },
}));

const mockGet = httpClient.get as jest.Mock;

describe('BPMNDashboardApi', () => {
  beforeEach(() => { jest.clearAllMocks(); });

  describe('getDashboardMetrics', () => {
    it('should get metrics with tenantId', async () => {
      const expected = { totalProcesses: 10, activeInstances: 5 };
      mockGet.mockResolvedValue(expected);
      const res = await BPMNDashboardApi.getDashboardMetrics(1);
      expect(mockGet).toHaveBeenCalledWith(expect.stringContaining('/api/v1/bpmn/dashboard/metrics?tenantId=1'));
      expect(res).toEqual(expected);
    });

    it('should include time params', async () => {
      mockGet.mockResolvedValue({});
      await BPMNDashboardApi.getDashboardMetrics(1, '2024-01-01', '2024-01-31');
      // 后端 GetDashboardMetrics 只读 ctx.Query("startTime"/"endTime")，
      // 发送 snake_case 会被静默丢弃并回退为默认最近7天。
      expect(mockGet).toHaveBeenCalledWith(expect.stringContaining('startTime=2024-01-01'));
      expect(mockGet).toHaveBeenCalledWith(expect.stringContaining('endTime=2024-01-31'));
    });
  });

  describe('getProcessMetrics', () => {
    it('should get process metrics by key', async () => {
      const expected = { totalInstances: 100 };
      mockGet.mockResolvedValue(expected);
      const res = await BPMNDashboardApi.getProcessMetrics('proc1', 1);
      expect(mockGet).toHaveBeenCalledWith(expect.stringContaining('/api/v1/bpmn/dashboard/process/proc1/metrics'));
      expect(res).toEqual(expected);
    });
  });

  describe('queryAuditLogs', () => {
    it('should query audit logs with params and standard list envelope', async () => {
      // 契约固定为标准列表信封；tenantId 只能来自认证上下文，前端不得发送，
      // 断言查询串里不出现它，防止旧参数名回流。
      const expected = { items: [], total: 0, page: 1, pageSize: 20, totalPages: 0 };
      mockGet.mockResolvedValue(expected);
      const res = await BPMNDashboardApi.queryAuditLogs({ processDefinitionKey: 'flow_a', page: 1 });
      expect(mockGet).toHaveBeenCalledWith(expect.stringContaining('/api/v1/bpmn/dashboard/audit-logs'));
      expect(mockGet).toHaveBeenCalledWith(expect.not.stringContaining('tenantId='));
      expect(res).toEqual(expected);
    });
  });

  describe('getProcessTimeline', () => {
    it('should get timeline entries from the unwrapped API payload', async () => {
      const entries = [{ id: '1', eventType: 'PROCESS_STARTED' }];
      mockGet.mockResolvedValue({ processInstanceId: 'inst1', entries, total: 1 });
      const res = await BPMNDashboardApi.getProcessTimeline('inst1');
      expect(mockGet).toHaveBeenCalledWith('/api/v1/bpmn/monitoring/instances/inst1/timeline');
      expect(res).toEqual(entries);
    });

    it('should get timeline entries (wrapped response)', async () => {
      const entries = [{ id: '1', eventType: 'PROCESS_STARTED' }];
      mockGet.mockResolvedValue({ data: { entries } });
      const res = await BPMNDashboardApi.getProcessTimeline('inst1');
      expect(res).toEqual(entries);
    });
  });

  describe('getUserActivity', () => {
    it('should get user activity without client-sent tenantId', async () => {
      const expected = [{ id: 1 }];
      mockGet.mockResolvedValue(expected);
      const res = await BPMNDashboardApi.getUserActivity(5);
      expect(mockGet).toHaveBeenCalledWith(
        expect.stringContaining('/api/v1/bpmn/dashboard/audit-logs/user/5')
      );
      expect(mockGet).toHaveBeenCalledWith(expect.not.stringContaining('tenantId='));
      expect(res).toEqual(expected);
    });
  });

  describe('getSLAViolations', () => {
    it('should call the real sla route and unwrap the paginated items envelope', async () => {
      const items = [
        {
          id: 26,
          ticketId: 34,
          ticketNumber: 'TKT-202609-000035',
          slaName: 'SLA-P1-高',
          violationType: 'resolution_time',
          violationTime: '2026-09-12T12:20:53Z',
          severity: 'high',
          isResolved: false,
        },
      ];
      mockGet.mockResolvedValue({ items, total: 1, page: 1, pageSize: 100 });
      const res = await BPMNDashboardApi.getSLAViolations(1);
      expect(mockGet).toHaveBeenCalledWith(
        expect.stringContaining('/api/v1/sla/violations?tenantId=1')
      );
      expect(res).toEqual(items);
    });
  });

  describe('getSLACompliance', () => {
    it('should get SLA compliance', async () => {
      const expected = { complianceRate: 95, compliant: 19, total: 20 };
      mockGet.mockResolvedValue(expected);
      const res = await BPMNDashboardApi.getSLACompliance('proc1', 1);
      expect(mockGet).toHaveBeenCalledWith(expect.stringContaining('/api/v1/bpmn/dashboard/sla/compliance'));
      expect(res).toEqual(expected);
    });
  });

  describe('getTenantStats', () => {
    it('should get tenant stats', async () => {
      const expected = { totalDefinitions: 5 };
      mockGet.mockResolvedValue(expected);
      const res = await BPMNDashboardApi.getTenantStats(1);
      expect(mockGet).toHaveBeenCalledWith('/api/v1/bpmn/dashboard/tenant/stats?tenantId=1');
      expect(res).toEqual(expected);
    });
  });

  describe('getBottleneckAnalysis', () => {
    it('should get bottleneck analysis', async () => {
      const expected = [{ taskName: 'Approval', totalCount: 10 }];
      mockGet.mockResolvedValue(expected);
      const res = await BPMNDashboardApi.getBottleneckAnalysis('proc1', 1);
      expect(mockGet).toHaveBeenCalledWith('/api/v1/bpmn/dashboard/bottlenecks?key=proc1&tenantId=1');
      expect(res).toEqual(expected);
    });
  });
});
