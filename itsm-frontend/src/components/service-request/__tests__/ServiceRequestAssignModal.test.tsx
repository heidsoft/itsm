/**
 * 履约详情页分派操作完整性回归（V18.2 P1-B）。
 *
 * 复现的断点：履约队列列表页（#507）有分派/转派入口，但履约详情页既没有入口、
 * 也不显示当前负责人——用户从详情页接手单据时看不到「这单现在归谁管」，只能
 * 回列表页操作；列表与详情两处入口不一致本身就是操作断点。
 *
 * 本测试锁定：
 * 1. 分派入口的显示条件与后端 canOperateServiceRequest 同口径（权限码 +
 *    provisioning 状态 + 归属判定），不越权给入口；
 * 2. 当前负责人与履约状态在详情页真实展示；
 * 3. 分派/转派复用同一业务接口（POST /service-requests/:id/assign），不新建平行实现；
 * 4. 终态（delivered/cancelled/rejected）不再给分派入口；
 * 5. 重复提交只发一次请求（重入守卫）；
 * 6. 后端失败文案原样透出，不被兜底文案替换。
 */
import React from 'react';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { App } from 'antd';

import ServiceRequestDetail from '../ServiceRequestDetail';

const mockGetServiceRequest = jest.fn();
const mockAssignServiceRequest = jest.fn();
const mockGetUsers = jest.fn();

let mockId = '7';
let mockPermissions: string[] = [];
let mockUser: { id: number; role: string } = { id: 42, role: 'agent' };

jest.mock('next/navigation', () => ({
  useParams: () => ({ id: mockId }),
}));

jest.mock('@/lib/hooks/use-permissions', () => ({
  usePermissions: () => ({
    hasPermission: (code: string) => mockPermissions.includes(code),
  }),
}));

jest.mock('@/lib/store/auth-store', () => ({
  useAuthStore: (selector: (state: { user: { id: number; role: string } }) => unknown) =>
    selector({ user: mockUser }),
}));

jest.mock('@/lib/api/', () => ({
  ServiceRequestApi: {
    getServiceRequest: (...args: unknown[]) => mockGetServiceRequest(...args),
    applyApproval: jest.fn(),
    updateServiceRequestStatus: jest.fn(),
    assignServiceRequest: (...args: unknown[]) => mockAssignServiceRequest(...args),
  },
}));

jest.mock('@/lib/api/service-request-api', () => ({
  serviceRequestAPI: {
    listProvisioningTasks: jest.fn().mockResolvedValue([]),
  },
}));

jest.mock('@/lib/api/user-api', () => ({
  UserApi: {
    getUsers: (...args: unknown[]) => mockGetUsers(...args),
  },
}));

const provisioningRequest = {
  id: 7,
  title: 'VPN 权限申请',
  status: 'provisioning',
  currentLevel: 2,
  totalLevels: 2,
  processorId: 42,
  approvals: [],
  createdAt: '2026-12-30T10:00:00Z',
  catalog: { name: 'VPN 网关', category: 'network', serviceType: 'vpn' },
};

const renderDetail = () =>
  render(
    <App>
      <ServiceRequestDetail />
    </App>
  );

describe('ServiceRequestDetail 分派入口', () => {
  beforeEach(() => {
    mockId = '7';
    mockPermissions = ['service_request:provision'];
    mockUser = { id: 42, role: 'agent' };
    mockGetServiceRequest.mockReset();
    mockAssignServiceRequest.mockReset();
    mockGetUsers.mockReset();
    mockGetUsers.mockResolvedValue({
      items: [
        { id: 51, username: 'tech1', name: '技术员', role: 'technician', active: true },
        { id: 52, username: 'viewer', name: '普通员工', role: 'end_user', active: true },
      ],
      total: 2,
    });
    mockGetServiceRequest.mockResolvedValue(provisioningRequest);
  });

  it('履约中且本人受理时展示分派入口', async () => {
    renderDetail();

    const btn = await screen.findByRole('button', { name: /分派履约责任人/ });
    expect(btn).toBeInTheDocument();
  });

  it('详情页展示当前负责人与履约状态', async () => {
    renderDetail();

    expect(await screen.findByText('当前负责人')).toBeInTheDocument();
    expect(screen.getByText('用户 #42')).toBeInTheDocument();
    expect(screen.getByText('履约状态')).toBeInTheDocument();
  });

  it('无 provision 权限码时不展示分派入口', async () => {
    mockPermissions = [];
    renderDetail();

    await screen.findByText('当前负责人');
    expect(screen.queryByRole('button', { name: /分派履约责任人/ })).not.toBeInTheDocument();
  });

  it('已归属他人且非管理角色时不展示分派入口（后端会 403）', async () => {
    mockUser = { id: 99, role: 'agent' };
    mockGetServiceRequest.mockResolvedValue({ ...provisioningRequest, processorId: 42 });
    renderDetail();

    await screen.findByText('当前负责人');
    expect(screen.queryByRole('button', { name: /分派履约责任人/ })).not.toBeInTheDocument();
  });

  it('管理角色可对已归属他人的单据分派', async () => {
    mockUser = { id: 1, role: 'super_admin' };
    mockGetServiceRequest.mockResolvedValue({ ...provisioningRequest, processorId: 42 });
    renderDetail();

    expect(await screen.findByRole('button', { name: /分派履约责任人/ })).toBeInTheDocument();
  });

  it.each([
    ['delivered', '已交付'],
    ['cancelled', '已取消'],
    ['rejected', '已拒绝'],
    ['submitted', '待审批'],
  ])('终态/未受理状态 %s 不展示分派入口', async status => {
    mockGetServiceRequest.mockResolvedValue({ ...provisioningRequest, status });
    renderDetail();

    await screen.findByText('当前负责人');
    expect(screen.queryByRole('button', { name: /分派履约责任人/ })).not.toBeInTheDocument();
  });

  it('分派复用统一业务接口，候选只含具备履约角色的人', async () => {
    const { baseElement } = renderDetail();

    fireEvent.click(await screen.findByRole('button', { name: /分派履约责任人/ }));
    const confirm = await screen.findByRole('button', { name: '确认分派' });
    expect(confirm).toBeInTheDocument();

    // 打开弹窗会拉候选：普通员工（end_user）不应出现在执行人选项里。
    await waitFor(() => expect(mockGetUsers).toHaveBeenCalled());
    // antd Select 的下拉渲染在 portal 容器里，需在 baseElement 中查找并先展开下拉。
    fireEvent.mouseDown(screen.getByLabelText('执行人'));
    await waitFor(() => {
      expect(baseElement.textContent).toContain('tech1');
      expect(baseElement.textContent).not.toContain('viewer');
    });
  });

  it('重复点击确认分派只发一次请求', async () => {
    let resolveAssign: (v: unknown) => void = () => {};
    mockAssignServiceRequest.mockImplementation(
      () => new Promise(resolve => { resolveAssign = resolve; })
    );
    const { baseElement } = renderDetail();

    fireEvent.click(await screen.findByRole('button', { name: /分派履约责任人/ }));
    await screen.findByRole('button', { name: '确认分派' });

    // 展开下拉并选中候选。
    fireEvent.mouseDown(screen.getByLabelText('执行人'));
    await waitFor(() => expect(baseElement.textContent).toContain('tech1'));
    fireEvent.click(baseElement.querySelector('.ant-select-item-option') as HTMLElement);

    const confirm = screen.getByRole('button', { name: '确认分派' });
    fireEvent.click(confirm);
    fireEvent.click(confirm);

    await waitFor(() => expect(mockAssignServiceRequest).toHaveBeenCalledTimes(1));
    resolveAssign({ id: 7, processorId: 51 });
  });

  it('后端失败文案原样透出，不被兜底文案替换', async () => {
    mockAssignServiceRequest.mockRejectedValue(new Error('已归属他人的单据不可抢单'));
    const { baseElement } = renderDetail();

    fireEvent.click(await screen.findByRole('button', { name: /分派履约责任人/ }));
    await screen.findByRole('button', { name: '确认分派' });
    fireEvent.mouseDown(screen.getByLabelText('执行人'));
    await waitFor(() => expect(baseElement.textContent).toContain('tech1'));
    fireEvent.click(baseElement.querySelector('.ant-select-item-option') as HTMLElement);
    fireEvent.click(screen.getByRole('button', { name: '确认分派' }));

    expect(await screen.findByText('已归属他人的单据不可抢单')).toBeInTheDocument();
  });
});
