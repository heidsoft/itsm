/**
 * 服务请求详情遇到非数字 ID 不请求后端。
 *
 * 2026-10-31 生产实测：服务请求列表空态按钮曾跳 `/service-requests/new`，当时仓库
 * 没有这个页面，Next 把 `new` 当动态段，`Number("new")` 得到 NaN，随后发出
 * `GET /api/v1/service-requests/NaN`。创建页现已补上，但手输地址或旧书签仍可能
 * 落进 `[id]`，详情页必须自己兜住非数字 ID。
 */
import React from 'react';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { App } from 'antd';
import ServiceRequestDetail from '../ServiceRequestDetail';

const mockGetServiceRequest = jest.fn();
const mockUpdateServiceRequestStatus = jest.fn();
let mockId = 'new';

jest.mock('next/navigation', () => ({
  useParams: () => ({ id: mockId }),
}));

jest.mock('@/lib/api/', () => ({
  ServiceRequestApi: {
    getServiceRequest: (...args: unknown[]) => mockGetServiceRequest(...args),
    applyApproval: jest.fn(),
    updateServiceRequestStatus: (...args: unknown[]) => mockUpdateServiceRequestStatus(...args),
  },
}));

jest.mock('@/lib/api/service-request-api', () => ({
  serviceRequestAPI: {
    listProvisioningTasks: jest.fn().mockResolvedValue([]),
  },
}));

const renderDetail = () =>
  render(
    <App>
      <ServiceRequestDetail />
    </App>
  );

describe('ServiceRequestDetail', () => {
  beforeEach(() => {
    mockId = 'new';
    mockGetServiceRequest.mockReset();
    mockUpdateServiceRequestStatus.mockReset();
  });

  it('ID 不是正整数时直接显示未找到，不请求后端', async () => {
    renderDetail();

    expect(await screen.findByText('未找到请求')).toBeInTheDocument();
    expect(mockGetServiceRequest).not.toHaveBeenCalled();
  });

  it('正整数 ID 仍按数字请求详情', async () => {
    mockId = '3';
    mockGetServiceRequest.mockResolvedValue({
      id: 3,
      title: '测试服务请求',
      status: 'submitted',
      currentLevel: 1,
      totalLevels: 3,
      approvals: [],
      createdAt: '2026-10-31T10:00:00Z',
    });

    renderDetail();

    await waitFor(() => expect(mockGetServiceRequest).toHaveBeenCalledWith(3));
    expect(await screen.findByText('测试服务请求')).toBeInTheDocument();
  });

  it('待审批状态下可取消，交付中不可取消', async () => {
    mockId = '3';
    mockGetServiceRequest.mockResolvedValue({
      id: 3,
      title: '测试服务请求',
      status: 'submitted',
      currentLevel: 1,
      totalLevels: 3,
      approvals: [],
      createdAt: '2026-10-31T10:00:00Z',
    });
    mockUpdateServiceRequestStatus.mockResolvedValue({});

    renderDetail();

    fireEvent.click(await screen.findByRole('button', { name: /取消请求/ }));
    fireEvent.change(screen.getByPlaceholderText('取消原因（选填）'), {
      target: { value: '需求取消' },
    });
    fireEvent.click(screen.getByRole('button', { name: '确认取消' }));

    await waitFor(() =>
      expect(mockUpdateServiceRequestStatus).toHaveBeenCalledWith(3, 'cancelled', '需求取消')
    );
  });

  it('交付中不显示取消入口', async () => {
    mockId = '3';
    mockGetServiceRequest.mockResolvedValue({
      id: 3,
      title: '测试服务请求',
      status: 'provisioning',
      currentLevel: 3,
      totalLevels: 3,
      approvals: [],
      createdAt: '2026-10-31T10:00:00Z',
    });

    renderDetail();

    expect(await screen.findByText('测试服务请求')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /取消请求/ })).not.toBeInTheDocument();
  });
  /**
   * K1.3 P1-B：详情页必须回显申请时选择的优先级。
   *
   * priority 是审批求值上下文（QA-0499）：管理员配置的「紧急件加审」层按
   * 申请自身的 priority 决定是否适用。详情页看不到 priority，申请人无法
   * 确认自己提交的是哪一档，审批人也无法在审批界面判断该单为何命中加审层。
   *
   * 关键判别：critical 与 urgent 必须显示为不同标签 —— 两者在词表里相邻，
   * 若映射错位则「严重」被显示成「紧急」，审批解释直接失真。
   */
  it('回显申请时选择的优先级，critical 与 urgent 标签不混淆', async () => {
    mockId = '7';
    mockGetServiceRequest.mockResolvedValue({
      id: 7,
      requestNumber: 'SR-7',
      status: 'submitted',
      title: '紧急环境申请',
      priority: 'critical',
      totalLevels: 2,
      currentLevel: 1,
      version: 1,
      createdAt: '2027-01-01T00:00:00Z',
      updatedAt: '2027-01-01T00:00:00Z',
    });

    renderDetail();

    await waitFor(() => {
      expect(screen.getByText('紧急环境申请')).toBeInTheDocument();
    });
    expect(screen.getByText('优先级')).toBeInTheDocument();
    // critical → 「严重」，不得显示成 urgent 的「紧急」
    expect(screen.getByText('严重')).toBeInTheDocument();
    expect(screen.queryByText('紧急')).not.toBeInTheDocument();
  });
});
