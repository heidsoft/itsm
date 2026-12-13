import { render, screen, waitFor } from '@testing-library/react';
import React from 'react';
import userEvent from '@testing-library/user-event';
import '@testing-library/jest-dom';

// jest.setup.js 全局 mock 的 dayjs 实例方法会被 rc-picker 链式调用，jsdom 下
// RangePicker 直接抛 TypeError。本页含 RangePicker，按文件粒度换回真实 dayjs。
jest.mock('dayjs', () => jest.requireActual('dayjs'));

/**
 * 规范 §5.5：无样本的数据不得展示为 0% 达成率。
 *
 * `/workflow/sla` 的「流程 SLA 指标」此前直接渲染 `slaComplianceRate`，
 * 而该值在零样本（所选时间窗内没有已完成/已终止实例）时如实为 0 ——
 * 与「真实 0% 合规」在界面上完全一样，但管理动作方向相反：
 * 前者该去配 SLA / 等流程跑完，后者该去查超时。
 *
 * 后端 `GET /bpmn/dashboard/process/:key/metrics` 现已带出
 * `slaCompliantSamples` / `slaTotalSamples`（口径与 DashboardMetrics 同源），
 * 本用例锁住前端确实据此分流，而不是继续画红色 0%。
 */

jest.mock('@/lib/i18n', () => ({
  useI18n: () => ({ t: (key: string) => key }),
}));

jest.mock('@/lib/store/auth-store', () => ({
  // 页面同时用 selector 读 currentTenant、用无参调用读 user.permissions；
  // 只实现 selector 形态会让 usePermissions 解构 undefined 直接抛错。
  useAuthStore: (selector?: (s: { currentTenant: { id: number } }) => unknown) =>
    selector
      ? selector({ currentTenant: { id: 1 } })
      : { currentTenant: { id: 1 }, user: { permissions: [] } },
}));

jest.mock('@/lib/api/workflow-api', () => ({
  WorkflowApi: {
    getWorkflows: jest.fn().mockResolvedValue({
      workflows: [{ code: 'flow_a', name: '流程 A' }],
    }),
  },
}));

jest.mock('@/lib/api/bpmn-dashboard-api', () => ({
  __esModule: true,
  default: {
    getSLAViolations: jest.fn(),
    getProcessMetrics: jest.fn(),
  },
}));

import SLAMonitoringPage from '../page';
import BPMNDashboardApi from '@/lib/api/bpmn-dashboard-api';

const mockedApi = BPMNDashboardApi as jest.Mocked<typeof BPMNDashboardApi>;

function mockBackend(metrics: Record<string, unknown>) {
  (mockedApi.getSLAViolations as jest.Mock).mockResolvedValue([]);
  (mockedApi.getProcessMetrics as jest.Mock).mockResolvedValue(metrics);
}

const baseMetrics = {
  totalInstances: 3,
  runningInstances: 3,
  completedInstances: 0,
  terminatedInstances: 0,
  completionRate: 0,
  slaComplianceRate: 0,
  slaCompliantSamples: 0,
  slaTotalSamples: 0,
  avgCompletionTimeMinutes: 0,
};

/** 选中流程后等待指标卡渲染，返回「SLA合规率」那张卡的完整文案。 */
async function selectProcessAndReadRateCard() {
  const user = userEvent.setup();
  // AntD Select 的选项在打开后才挂到 portal，先展开再点选项。
  await waitFor(() => {
    expect(screen.getByRole('combobox')).toBeInTheDocument();
  });
  await user.click(screen.getByRole('combobox'));
  // 页面会自动选中第一个流程，选中值与下拉项都带同一个 title，需要取下拉项。
  const option = await waitFor(() => {
    const candidates = screen.getAllByTitle('流程 A（flow_a）');
    const dropdownOption = candidates.find(el => el.classList.contains('ant-select-item-option'));
    expect(dropdownOption).toBeTruthy();
    return dropdownOption!;
  });
  await user.click(option);
  await waitFor(() => {
    expect(mockedApi.getProcessMetrics).toHaveBeenCalled();
  });
  await waitFor(() => {
    expect(document.querySelectorAll('.ant-statistic').length).toBeGreaterThan(0);
  });
  const cards = Array.from(document.querySelectorAll('.ant-statistic'));
  const card = cards.find(el => (el.textContent || '').includes('slaComplianceRate'));
  // 样本量说明是 Statistic 的兄弟节点（同一 Col 内），取 Col 的 textContent 才完整。
  return card?.closest('.ant-col')?.textContent || card?.textContent || '';
}

describe('流程 SLA 监控页 · 合规率无样本展示', () => {
  beforeEach(() => {
    jest.clearAllMocks();
  });

  it('零样本时不把 0 展示成 0% 合规率，而是标注暂无数据', async () => {
    mockBackend(baseMetrics);
    render(<SLAMonitoringPage />);

    const card = await selectProcessAndReadRateCard();

    expect(card).toContain('暂无数据');
    expect(card).toContain('—');
    // 核心断言：不得出现误导性的 0% 达成率
    expect(card).not.toContain('0%');
    expect(card).not.toMatch(/0\.0/);
  });

  it('有样本且合规率真实为 0 时仍展示 0%（真 0% 不能被吞掉）', async () => {
    mockBackend({
      ...baseMetrics,
      completedInstances: 2,
      slaComplianceRate: 0,
      slaCompliantSamples: 0,
      slaTotalSamples: 2,
    });
    render(<SLAMonitoringPage />);

    const card = await selectProcessAndReadRateCard();

    expect(card).not.toContain('暂无数据');
    expect(card).toContain('0.0%');
    expect(card).toContain('0/2');
  });

  it('有样本且合规率达标时展示真实百分比与样本量', async () => {
    mockBackend({
      ...baseMetrics,
      completedInstances: 4,
      slaComplianceRate: 75,
      slaCompliantSamples: 3,
      slaTotalSamples: 4,
    });
    render(<SLAMonitoringPage />);

    const card = await selectProcessAndReadRateCard();

    expect(card).toContain('75.0%');
    expect(card).toContain('3/4');
    expect(card).not.toContain('暂无数据');
  });

  it('后端未回填样本量字段时不误判为暂无数据（向后兼容）', async () => {
    // 旧后端/字段缺失时 slaTotalSamples 为 undefined：此时不能把真实合规率
    // 也显示成占位符，否则是另一种失真。
    const { slaCompliantSamples: _c, slaTotalSamples: _t, ...withoutSamples } = baseMetrics;
    mockBackend({ ...withoutSamples, completedInstances: 2, slaComplianceRate: 100 });
    render(<SLAMonitoringPage />);

    const card = await selectProcessAndReadRateCard();

    expect(card).not.toContain('暂无数据');
    expect(card).toContain('100.0%');
  });
});
