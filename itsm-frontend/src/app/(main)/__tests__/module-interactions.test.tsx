jest.unmock('dayjs');
import React from 'react';
import { render, screen, fireEvent, waitFor } from '@/lib/test-utils';
import { ServiceCatalogFilters } from '../service-catalog/components/ServiceCatalogFilters';
import TopologyPage from '../cmdb/topology/page';
import SLAPage from '../sla/page';
import { SLAApi } from '@/lib/api/sla-api';

jest.mock('@/components/business/sla/SLATrendPredictionCard', () => () => null);
jest.mock('@/lib/api/sla-api', () => ({
  SLAApi: { getSLAStats: jest.fn(), getSLAComplianceReport: jest.fn(), getSLAAlerts: jest.fn() },
}));
jest.mock('@/components/layout/PageContainer', () => ({
  PageContainer: ({ children }: React.PropsWithChildren) => <div>{children}</div>,
}));
const mockRefetch = jest.fn();
const mockGraph = { nodes: [], edges: [] };
const mockItems = { items: [{ id: 9, name: '网关' }] };
jest.mock('@/lib/hooks/useCMDB', () => ({
  useCIsQuery: () => ({ data: mockItems }),
  useTopologyGraphQuery: (id: number) => ({ isError: !!id, data: mockGraph, refetch: mockRefetch }),
}));

it('普通用户可以刷新服务目录，不显示无权执行的新建操作', () => {
  const refresh = jest.fn();
  render(<ServiceCatalogFilters onRefresh={refresh} onSearch={jest.fn()} ciTypes={[]} cloudServices={[]}
    onCITypeFilterChange={jest.fn()} onCloudServiceFilterChange={jest.fn()} />);
  expect(screen.queryByText(/新建服务/)).toBeNull();
  fireEvent.click(screen.getByRole('button', { name: '刷新服务目录' }));
  expect(refresh).toHaveBeenCalledTimes(1);
});

it('拓扑加载失败可原地重试，不误报没有关系', async () => {
  render(<TopologyPage />);
  fireEvent.mouseDown(screen.getAllByRole('combobox')[0]);
  fireEvent.click(await screen.findByText('网关'));
  fireEvent.click(await screen.findByRole('button', { name: '重新加载拓扑' }));
  expect(mockRefetch).toHaveBeenCalledTimes(1);
});

it('SLA 刷新时报告与告警失败，隐藏旧指标，禁用导出并保留可用统计', async () => {
  (SLAApi.getSLAStats as jest.Mock).mockResolvedValue({ activeDefinitions: 17, totalViolations: 2, openViolations: 0 });
  (SLAApi.getSLAComplianceReport as jest.Mock).mockResolvedValueOnce({
    complianceRate: 93.5, avgResponseTime: 11, avgResolutionTime: 23, totalTickets: 100,
  }).mockRejectedValue(new Error('offline'));
  (SLAApi.getSLAAlerts as jest.Mock).mockResolvedValueOnce([]).mockRejectedValue(new Error('offline'));
  render(<SLAPage />);
  await waitFor(() => expect(document.body).toHaveTextContent('93.5'));
  fireEvent.click(screen.getByRole('button', { name: /刷\s*新/ }));
  await waitFor(() => expect(document.body).not.toHaveTextContent('93.5'));
  expect(screen.getByRole('button', { name: /导出/ })).toBeDisabled();
  expect(screen.queryByText('当前没有 SLA 风险告警')).toBeNull();
  expect(screen.getByText('17')).toBeInTheDocument();
});
