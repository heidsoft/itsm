import { render, screen, waitFor } from '@testing-library/react';
import React from 'react';
import userEvent from '@testing-library/user-event';
import { SLAApi } from '@/lib/api/sla-api';
import SLAMonitorPage from '../page';

/**
 * 规范 §5.5：无样本的数据不得展示为 0% 达成率。
 * 后端 GET /sla/stats 用 hasData 区分「无样本」与「真实 0% 合规」，
 * 前端必须据此把「总体合规率」渲染为「暂无数据 / —」而非「0.0%」。
 */
jest.mock('@/lib/api/sla-api', () => ({
  SLAApi: {
    getSLAStats: jest.fn(),
    getSLAViolations: jest.fn(),
    getSLADefinitions: jest.fn(),
  },
}));

// 概览 tab 的图表组件依赖 canvas / ResizeObserver，本用例聚焦服务 SLA 卡，直接替身。
jest.mock('@/components/business/SLAMonitorDashboard', () => ({
  SLAMonitorDashboard: () => <div data-testid="dashboard-stub" />,
}));

const mockedApi = SLAApi as jest.Mocked<typeof SLAApi>;

const statsBase = {
  totalDefinitions: 0,
  activeDefinitions: 0,
  totalViolations: 0,
  openViolations: 0,
};

function mockBackend(hasData: boolean, overallComplianceRate = 0) {
  mockedApi.getSLAStats.mockResolvedValue({
    ...statsBase,
    hasData,
    overallComplianceRate,
  });
  mockedApi.getSLAViolations.mockResolvedValue({
    items: [],
    total: 0,
    page: 1,
    pageSize: 100,
  });
  mockedApi.getSLADefinitions.mockResolvedValue({
    items: [],
    total: 0,
    page: 1,
    pageSize: 100,
  });
}

async function openServiceTabAndWaitForRate() {
  await userEvent.setup().click(screen.getByRole('tab', { name: /服务SLA/ }));
  await waitFor(() => {
    expect(screen.getByText(/总体合规率/)).toBeInTheDocument();
  });
  // AntD Statistic 把 title/value/suffix 放在一个 .ant-statistic 容器，
  // 从容器 textContent 取完整文案，避免数字被拆成多个 text node 导致片段匹配失败。
  const cards = Array.from(document.querySelectorAll('.ant-statistic'));
  return cards.find((el) => (el.textContent || '').includes('总体合规率'))?.textContent || '';
}

describe('SLA 监控页 · 总体合规率无样本展示', () => {
  beforeEach(() => {
    jest.clearAllMocks();
  });

  it('首次 mount 即触发数据加载（loading 初值不得挡住 useEffect 首拉）', async () => {
    mockBackend(false, 0);
    render(<SLAMonitorPage />);

    await waitFor(() => {
      expect(mockedApi.getSLAStats).toHaveBeenCalledTimes(1);
    });
  });

  it('hasData=false 时不把 0 展示成 0.0% 达成率，而是标注暂无数据', async () => {
    mockBackend(false, 0);
    render(<SLAMonitorPage />);

    const rateText = await openServiceTabAndWaitForRate();

    expect(rateText).toContain('总体合规率（暂无数据）');
    expect(rateText).toContain('—');
    // 核心断言：不得出现误导性的 0.0 达成率
    expect(rateText).not.toContain('0.0%');
    expect(rateText).not.toMatch(/0\.0/);
  });

  it('hasData=true 时按真实合规率展示百分比', async () => {
    mockBackend(true, 95.0);
    render(<SLAMonitorPage />);

    const rateText = await openServiceTabAndWaitForRate();

    expect(rateText).toContain('95.0%');
    expect(rateText).not.toContain('暂无数据');
  });

  it('hasData=true 且合规率真实为 0 时仍展示 0.0%（真 0% 不能被吞掉）', async () => {
    mockBackend(true, 0);
    render(<SLAMonitorPage />);

    const rateText = await openServiceTabAndWaitForRate();

    expect(rateText).toContain('0.0%');
    expect(rateText).not.toContain('暂无数据');
  });
});
