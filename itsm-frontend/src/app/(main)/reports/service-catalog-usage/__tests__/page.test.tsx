import React from 'react';
import { render, screen, fireEvent, waitFor } from '@testing-library/react';
import { ServiceCatalogApi } from '@/lib/api/service-catalog-api';
import { ServiceStatus, type ServiceItem } from '@/types/service-catalog';
import ServiceCatalogUsagePage from '../page';

jest.mock('@/lib/api/service-catalog-api', () => ({
  ServiceCatalogApi: {
    getServices: jest.fn(),
    getAllServices: jest.fn(),
  },
}));

jest.mock('recharts', () => {
  const R = require('react');
  const passthrough = ({ children }: { children?: React.ReactNode }) =>
    R.createElement(R.Fragment, null, children);
  return {
    __esModule: true,
    ResponsiveContainer: passthrough,
    PieChart: passthrough,
    BarChart: passthrough,
    Pie: () => null,
    Bar: () => null,
    Cell: () => null,
    XAxis: () => null,
    YAxis: () => null,
    CartesianGrid: () => null,
    Tooltip: () => null,
    Legend: () => null,
  };
});

const mockGetServices = ServiceCatalogApi.getServices as jest.Mock;
const mockGetAllServices = ServiceCatalogApi.getAllServices as jest.Mock;

function makeItems(count: number, disabledCount: number): ServiceItem[] {
  return Array.from({ length: count }, (_, i) => {
    const published = i >= disabledCount;
    return {
      id: String(i + 1),
      name: `服务-${i + 1}`,
      category: 'it_service',
      status: published ? ServiceStatus.PUBLISHED : ServiceStatus.RETIRED,
      shortDescription: '',
      fullDescription: '',
      tags: [],
      requiresApproval: true,
      createdBy: 1,
      createdByName: '',
      createdAt: new Date('2026-12-01T00:00:00Z'),
      updatedAt: new Date('2026-12-01T00:00:00Z'),
    } as ServiceItem;
  });
}

describe('服务目录使用报表数据口径', () => {
  beforeEach(() => {
    jest.clearAllMocks();
  });

  it('完整拉取目录（不止前 100 条）并展示真实启停状态，无永不命中的草稿项', async () => {
    const all = makeItems(105, 5);
    mockGetAllServices.mockResolvedValue({ services: all, total: 105, complete: true });
    // 修复前组件只调 getServices 第 1 页（100 条，全为 enabled → 全部映射成 published）
    mockGetServices.mockResolvedValue({
      services: all.slice(0, 100),
      total: 105,
      page: 1,
      pageSize: 100,
      totalPages: 2,
    });

    render(<ServiceCatalogUsagePage />);

    expect(await screen.findByTestId('usage-total-count')).toHaveTextContent('105');
    expect(screen.getByTestId('usage-published-count')).toHaveTextContent('100');
    expect(screen.getByTestId('usage-retired-count')).toHaveTextContent('5');
    expect(screen.queryByText('草稿服务')).not.toBeInTheDocument();

    fireEvent.mouseDown(screen.getByRole('combobox'));
    expect(await screen.findByText('已下线')).toBeInTheDocument();
    expect(screen.queryByText('草稿')).not.toBeInTheDocument();
  });

  it('结果超过载入上限截断时显式提示总数与已载入条数', async () => {
    mockGetAllServices.mockResolvedValue({
      services: makeItems(200, 0),
      total: 260,
      complete: false,
    });
    mockGetServices.mockResolvedValue({
      services: makeItems(100, 0),
      total: 260,
      page: 1,
      pageSize: 100,
      totalPages: 3,
    });

    render(<ServiceCatalogUsagePage />);

    expect(await screen.findByText('目录共 260 个服务，已载入 200 个')).toBeInTheDocument();
  });

  it('加载失败展示错误与重试入口，不把失败伪装成 0 条统计', async () => {
    mockGetServices.mockRejectedValueOnce(new Error('boom')).mockResolvedValue({
      services: makeItems(2, 1),
      total: 2,
      page: 1,
      pageSize: 100,
      totalPages: 1,
    });
    mockGetAllServices
      .mockRejectedValueOnce(new Error('boom'))
      .mockResolvedValue({ services: makeItems(2, 1), total: 2, complete: true });

    render(<ServiceCatalogUsagePage />);

    expect(await screen.findByText('服务目录报表加载失败', undefined, { timeout: 2000 })).toBeInTheDocument();
    expect(screen.queryByTestId('usage-total-count')).not.toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: '重新加载' }));
    await waitFor(() =>
      expect(screen.getByTestId('usage-total-count')).toHaveTextContent('2'),
    );
  });
});
