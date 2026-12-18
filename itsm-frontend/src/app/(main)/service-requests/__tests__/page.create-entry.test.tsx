import React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
jest.mock('@/lib/store/auth-store', () => ({
  useAuthStore: () => ({ user: { id: 5, tenantId: 7 } }),
}));
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { App } from 'antd';
import '@testing-library/jest-dom';

/**
 * 服务请求列表页的创建入口。
 *
 * 此前列表非空时页面没有任何新建入口，用户只能从服务目录绕行；
 * 头部按钮必须指向真实存在的 `/service-requests/new`，且无写权限时不得出现。
 */

const mockPush = jest.fn();
jest.mock('next/navigation', () => ({
  useRouter: () => ({ push: mockPush }),
}));

jest.mock('@/components/service-request/ServiceRequestList', () => ({
  __esModule: true,
  default: () => null,
}));

jest.mock('@/lib/api/service-request-api', () => ({
  serviceRequestAPI: {
    getPendingApprovals: jest.fn().mockResolvedValue({
      items: [],
      total: 0,
      page: 1,
      pageSize: 20,
      totalPages: 0,
    }),
    getUserServiceRequests: jest.fn().mockResolvedValue({
      items: [],
      total: 0,
      page: 1,
      pageSize: 100,
      totalPages: 0,
    }),
  },
}));

let mockPermissions: Record<string, boolean> = {};
jest.mock('@/lib/hooks/use-permissions', () => ({
  usePermissions: () => ({
    hasPermission: (code: string) => Boolean(mockPermissions[code]),
  }),
}));

import ServiceRequestsPage from '../page';
import { serviceRequestAPI } from '@/lib/api/service-request-api';

async function renderPage() {
  render(
    <App>
      <QueryClientProvider client={new QueryClient()}><ServiceRequestsPage /></QueryClientProvider>
    </App>
  );
  await waitFor(() => expect(serviceRequestAPI.getUserServiceRequests).toHaveBeenCalled());
}

describe('服务请求列表创建入口', () => {
  beforeEach(() => {
    jest.clearAllMocks();
    mockPermissions = {};
  });

  it('有写权限时展示新建按钮并跳转到选服务页', async () => {
    mockPermissions = { 'service_request:write': true };
    await renderPage();

    const button = screen.getByRole('button', { name: /新建服务请求/ });
    await userEvent.click(button);

    expect(mockPush).toHaveBeenCalledWith('/service-requests/new');
  });

  it('无写权限时不展示新建按钮', async () => {
    await renderPage();

    expect(screen.queryByRole('button', { name: /新建服务请求/ })).not.toBeInTheDocument();
  });
});

it('审批收件箱可以翻到第二页，统计读取服务器总数', async () => {
  const pending = serviceRequestAPI.getPendingApprovals as jest.Mock;
  pending.mockResolvedValue({ items: [{ id: 22, requestNumber: 'SR22' }], total: 21 });
  await renderPage();
  await userEvent.click(await screen.findByRole('tab', { name: /待我审批.*21/ }));
  await userEvent.click(await screen.findByTitle('2'));
  await waitFor(() => expect(pending).toHaveBeenCalledWith({ page: 2, pageSize: 20 }));
  expect(serviceRequestAPI.getUserServiceRequests).toHaveBeenCalledWith(
    { page: 1, pageSize: 1, status: 'delivered' });
});

it('审批失败不显示零待办且能重试', async () => {
  const pending = serviceRequestAPI.getPendingApprovals as jest.Mock;
  pending.mockRejectedValueOnce(new Error('offline'));
  await renderPage();
  await userEvent.click(await screen.findByText('重试审批'));
  await waitFor(() => expect(screen.queryByText('审批收件箱加载失败')).toBeNull());
});
