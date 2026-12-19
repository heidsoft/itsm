import { render, screen, waitFor } from '@/lib/test-utils';
import userEvent from '@testing-library/user-event';
import ServiceQualityOverview from '../ServiceQualityOverview';
import { DashboardAPI } from '@/lib/api/dashboard-api';
import type { ServiceQualityReport } from '@/app/(main)/dashboard/types/dashboard.types';

jest.mock('@/lib/api/dashboard-api', () => ({
  DashboardAPI: {
    getServiceQuality: jest.fn(),
  },
}));

const mockGetServiceQuality = DashboardAPI.getServiceQuality as jest.Mock;

function buildReport(
  overrides: Partial<ServiceQualityReport> = {}
): ServiceQualityReport {
  return {
    metricVersion: '1.1',
    metricVersions: { kpi: '1.0', problemStats: '1.0', changeStats: '1.0' },
    generatedAt: '2026-11-07T08:00:00Z',
    window: { days: 30, from: '2026-10-08T08:00:00Z', to: '2026-11-07T08:00:00Z' },
    scope: 'tenant',
    kpi: [
      { id: 'total-tickets', title: '未关闭工单', value: 120, unit: '张', color: '', trend: 'up', change: 8 },
    ],
    sla: {
      complianceRate: 95.5,
      responseTimeCompliance: 97,
      resolutionTimeCompliance: 94,
      atRiskTickets: 2,
    } as ServiceQualityReport['sla'],
    incidentDistribution: [{ category: 'network', count: 3, color: '' }],
    satisfaction: [{ month: '2026-10', rating: 4.5, responses: 12 }],
    ticketTrend: [{ date: '2026-11-01', open: 2, inProgress: 0, resolved: 1, closed: 0 }],
    ticketStats: {
      total: 121,
      statusGroups: [{ status: 'open', count: 12 }],
      priorityGroups: [{ priority: 'high', count: 5 }],
      trend30d: [{ date: '2026-11-01', count: 3 }],
      generatedAt: '2026-11-07T08:00:00Z',
    },
    problemStats: {
      total: 8,
      open: 3,
      inProgress: 1,
      resolved: 2,
      closed: 2,
      highPriority: 1,
      byStatus: [{ status: 'open', count: 3 }],
      byPriority: [],
    },
    changeStats: {
      total: 5,
      draft: 1,
      pending: 1,
      approved: 0,
      scheduled: 0,
      inProgress: 1,
      completed: 2,
      failed: 0,
      rolledBack: 0,
      rejected: 0,
      cancelled: 0,
      closed: 0,
      byType: [{ type: 'normal', count: 5 }],
    },
    ...overrides,
  };
}

describe('ServiceQualityOverview', () => {
  beforeEach(() => {
    jest.clearAllMocks();
  });

  it('首次拉取未完成时显示加载骨架，不渲染空数字', async () => {
    mockGetServiceQuality.mockReturnValue(new Promise(() => {}));
    render(<ServiceQualityOverview />);

    await waitFor(() => {
      expect(screen.getByText('服务质量总览')).toBeInTheDocument();
    });
    expect(screen.queryByText('工单总数')).not.toBeInTheDocument();
    expect(mockGetServiceQuality).toHaveBeenCalledWith(30);
  });

  it('渲染 KPI、口径标签与问题/变更统计块', async () => {
    mockGetServiceQuality.mockResolvedValue(buildReport());
    render(<ServiceQualityOverview />);

    expect(await screen.findByText('未关闭工单')).toBeInTheDocument();
    expect(screen.getByText('120')).toBeInTheDocument();
    expect(screen.getByText('全租户口径')).toBeInTheDocument();
    expect(screen.getByText('问题统计')).toBeInTheDocument();
    expect(screen.getByText('变更统计')).toBeInTheDocument();
  });

  it('块缺省时如实标注未接入，不用全零冒充统计结果', async () => {
    mockGetServiceQuality.mockResolvedValue(
      buildReport({ problemStats: undefined, changeStats: undefined, ticketStats: undefined })
    );
    render(<ServiceQualityOverview />);

    await waitFor(() => {
      expect(screen.getAllByText('该统计块未接入')).toHaveLength(3);
    });
    // 缺省块不渲染任何统计数值
    expect(screen.queryByText('问题总数')).not.toBeInTheDocument();
    expect(screen.queryByText('变更总数')).not.toBeInTheDocument();
  });

  it('ticketStats 内部数组为 null 时降级为空表，不让报表中心白屏', async () => {
    // 🔴 真机缺陷回归：后端 analytics.GetTicketStats 曾用 var 声明分组切片，
    // 空数据时 Ent Scan 不写入 → JSON null。本组件直接消费后端 DTO（不经过
    // analytics-service.ts 的 ?? [] 适配层），statusGroups.map() 抛 TypeError
    // → 从侧边栏点「报表中心」整页崩溃，连带 CMDB 质量报表的菜单入口也断了。
    const report = buildReport();
    const malformed = {
      ...report,
      ticketStats: { ...report.ticketStats!, statusGroups: null },
    } as unknown as ServiceQualityReport;
    mockGetServiceQuality.mockResolvedValue(malformed);

    render(<ServiceQualityOverview />);

    // 块仍在，只是分布为空表——不得落到错误分支，也不得把「块未接入」误报出来
    expect(await screen.findByText('工单统计')).toBeInTheDocument();
    expect(screen.queryByText('服务质量总览加载失败')).not.toBeInTheDocument();
    expect(screen.queryByText('该统计块未接入')).not.toBeInTheDocument();
    // 该用例里 problem/change 块都有数据，不得因为 statusGroups 异常被误判成块缺省
    expect(screen.getByText('问题统计')).toBeInTheDocument();
    expect(screen.getByText('变更统计')).toBeInTheDocument();
  });

  it('工单/问题/变更统计的分类名翻译成中文，不直出后端状态码', async () => {
    // 历史缺陷：三张 StatusTable 直接 name: g.status / String(g.type)，
    // 报表中心出现 open / in_progress 这类英文状态码，与其它页面文案不一致。
    const report = buildReport();
    mockGetServiceQuality.mockResolvedValue(report);

    render(<ServiceQualityOverview />);

    // 'open' → 待处理（工单表与问题表都会出现，故用 findAllByText）
    expect((await screen.findAllByText('待处理')).length).toBeGreaterThan(0);
    expect(screen.queryByText('open')).not.toBeInTheDocument();
  });

  it('加载失败时显示错误与重试入口', async () => {
    mockGetServiceQuality.mockRejectedValue(new Error('service unavailable'));
    render(<ServiceQualityOverview />);

    expect(await screen.findByText('服务质量总览加载失败')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: /重试/ })).toBeInTheDocument();
  });

  it('切换窗口后按新天数重新请求', async () => {
    mockGetServiceQuality.mockResolvedValue(buildReport());
    render(<ServiceQualityOverview />);

    await screen.findByText('未关闭工单');
    await userEvent.click(screen.getByText('近 60 天'));
    await waitFor(() => {
      expect(mockGetServiceQuality).toHaveBeenLastCalledWith(60);
    });
  });
});

let mockTenantId = 1;
jest.mock('@/lib/store/auth-store', () => ({
  useAuthStore: () => ({ user: { id: 11 }, currentTenant: { id: mockTenantId } }),
}));

it('切换租户后服务质量总览不复用原租户统计', async () => {
  mockGetServiceQuality.mockReset().mockResolvedValue(buildReport());
  const { rerender } = render(<ServiceQualityOverview />);
  await waitFor(() => expect(mockGetServiceQuality).toHaveBeenCalledTimes(1));
  mockTenantId = 2;
  rerender(<ServiceQualityOverview />);
  await waitFor(() => expect(mockGetServiceQuality).toHaveBeenCalledTimes(2));
});
