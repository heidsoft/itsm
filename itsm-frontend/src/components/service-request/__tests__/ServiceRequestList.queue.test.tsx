/**
 * 服务台履约队列回归（V17 P0-A）：
 * #474 修复写面受理资格后，服务台仍无法在真实页面发现未受理请求——
 * 列表页只有「我的请求」和「待办审批」，二者都不会返回未分配单据。
 * 本测试锁定队列入口、后端过滤参数与受理写路径的契约。
 */
import React from 'react';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { App } from 'antd';

import ServiceRequestList from '../ServiceRequestList';

const mockPush = jest.fn();
const mockGetUserServiceRequests = jest.fn();
const mockGetPendingApprovals = jest.fn();
const mockGetServiceRequests = jest.fn();
const mockUpdateServiceRequestStatus = jest.fn();

let mockPermissions: string[] = [];
let mockUserId = 42;

jest.mock('next/navigation', () => ({
  useRouter: () => ({ push: mockPush }),
}));

jest.mock('@/lib/hooks/use-permissions', () => ({
  usePermissions: () => ({
    hasPermission: (code: string) => mockPermissions.includes(code),
  }),
}));

jest.mock('@/lib/store/auth-store', () => ({
  useAuthStore: (selector: (state: { user: { id: number } }) => unknown) =>
    selector({ user: { id: mockUserId } }),
}));

jest.mock('@/lib/api/', () => ({
  ServiceRequestApi: {
    getUserServiceRequests: (...args: unknown[]) => mockGetUserServiceRequests(...args),
    getPendingApprovals: (...args: unknown[]) => mockGetPendingApprovals(...args),
    getServiceRequests: (...args: unknown[]) => mockGetServiceRequests(...args),
    updateServiceRequestStatus: (...args: unknown[]) => mockUpdateServiceRequestStatus(...args),
  },
}));

const emptyPage = { items: [], total: 0, page: 1, pageSize: 10, totalPages: 0 };
const unclaimedRequest = {
  id: 17,
  title: 'VPN 权限申请',
  status: 'security_approved',
  currentLevel: 1,
  totalLevels: 1,
  requesterId: 7,
  processorId: null,
  version: 3,
  createdAt: '2026-12-28T10:00:00Z',
  updatedAt: '2026-12-28T10:00:00Z',
  catalog: { id: 2, name: 'VPN 访问服务', category: '访问', description: '', deliveryTime: '' },
  requester: { id: 7, username: 'employee', name: '普通员工', email: '', department: '' },
};

function renderList() {
  return render(
    <App>
      <ServiceRequestList />
    </App>
  );
}

beforeEach(() => {
  jest.clearAllMocks();
  mockPermissions = [];
  mockUserId = 42;
  mockGetUserServiceRequests.mockResolvedValue(emptyPage);
  mockGetPendingApprovals.mockResolvedValue(emptyPage);
  mockGetServiceRequests.mockResolvedValue(emptyPage);
  mockUpdateServiceRequestStatus.mockResolvedValue({});
});

describe('ServiceRequestList 服务台履约队列', () => {
  it('普通员工无 provision 权限时不出现履约队列入口，只查 /me', async () => {
    mockPermissions = ['service_request:read', 'service_request:write'];

    renderList();

    await waitFor(() => expect(mockGetUserServiceRequests).toHaveBeenCalled());
    expect(screen.queryByRole('tab', { name: '待受理队列' })).not.toBeInTheDocument();
    expect(screen.queryByRole('tab', { name: '履约队列' })).not.toBeInTheDocument();
    expect(screen.queryByRole('tab', { name: '已交付' })).not.toBeInTheDocument();
    expect(mockGetServiceRequests).not.toHaveBeenCalled();
  });

  it('服务台可从待受理队列发现未分配请求并受理（scope=queue + PUT provisioning）', async () => {
    mockPermissions = ['service_request:read', 'service_request:provision'];
    mockGetServiceRequests.mockResolvedValue({
      items: [unclaimedRequest],
      total: 1,
      page: 1,
      pageSize: 10,
      totalPages: 1,
    });

    renderList();

    fireEvent.click(await screen.findByRole('tab', { name: '待受理队列' }));

    await waitFor(() =>
      expect(mockGetServiceRequests).toHaveBeenCalledWith({
        page: 1,
        pageSize: 10,
        scope: 'queue',
      })
    );
    expect(await screen.findByText('VPN 权限申请')).toBeInTheDocument();
    expect(screen.getByText('待受理')).toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: '受理服务请求 17' }));
    fireEvent.click(await screen.findByRole('button', { name: '确认受理' }));

    await waitFor(() =>
      expect(mockUpdateServiceRequestStatus).toHaveBeenCalledWith(
        17,
        'provisioning',
        '服务台已受理'
      )
    );
  });

  it('履约队列与已交付分别按后端 status 参数请求，不靠前端放宽可见性', async () => {
    mockPermissions = ['service_request:read', 'service_request:provision'];

    renderList();

    fireEvent.click(await screen.findByRole('tab', { name: '履约队列' }));
    await waitFor(() =>
      expect(mockGetServiceRequests).toHaveBeenCalledWith({
        page: 1,
        pageSize: 10,
        status: 'provisioning',
      })
    );

    fireEvent.click(screen.getByRole('tab', { name: '已交付' }));
    await waitFor(() =>
      expect(mockGetServiceRequests).toHaveBeenCalledWith({
        page: 1,
        pageSize: 10,
        status: 'delivered',
      })
    );
  });
});
