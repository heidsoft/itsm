import React from 'react';
import { render, screen, fireEvent, waitFor, within } from '@/lib/test-utils';
import { ServiceCatalogApi } from '@/lib/api/service-catalog-api';
import { ApiRequestError } from '@/lib/api/http-client';
import { ServiceRequestStatus } from '@/types/service-catalog';
import ServiceApprovalsPage from '../page';

jest.mock('next/navigation', () => ({
  useSearchParams: () => new URLSearchParams(window.location.search),
}));
jest.mock('@/lib/store/auth-store', () => ({
  useAuthStore: () => ({ currentTenant: { id: 7 }, user: { id: 3 } }),
}));
jest.mock('@/lib/i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }));
const mockWrite = jest.fn();
jest.mock('@/lib/hooks/use-permissions', () => ({
  usePermissions: () => ({ hasPermission: mockWrite }),
}));
jest.mock('@/lib/api/service-catalog-api', () => ({
  ServiceCatalogApi: {
    getServiceRequests: jest.fn(),
    approveServiceRequest: jest.fn(),
    rejectServiceRequest: jest.fn(),
  },
}));
const list = ServiceCatalogApi.getServiceRequests as jest.Mock;
const approve = ServiceCatalogApi.approveServiceRequest as jest.Mock;
const reject = ServiceCatalogApi.rejectServiceRequest as jest.Mock;
const request = {
  id: 11,
  serviceName: '开通邮箱',
  requesterName: '申请人甲',
  reason: '新员工入职',
};

beforeEach(() => {
  window.history.replaceState(null, '', '/service-catalog/approvals?page=2&pageSize=10');
  list.mockReset().mockResolvedValue({ items: [request], total: 11 });
  mockWrite.mockReturnValue(true);
  approve.mockReset();
  reject.mockReset();
});

it('从概览页直达第二页，批准前核对请求并防止重复提交，末页清空后回退', async () => {
  approve.mockResolvedValue(undefined);
  list
    .mockResolvedValueOnce({ items: [request], total: 11 })
    .mockResolvedValueOnce({ items: [], total: 10 })
    .mockResolvedValue({ items: [{ ...request, id: 10, serviceName: '申请设备' }], total: 10 });
  const { rerender } = render(<ServiceApprovalsPage />);
  await screen.findByText('共 11 条记录');
  expect(list).toHaveBeenCalledWith({
    page: 2,
    pageSize: 10,
    status: ServiceRequestStatus.PENDING_APPROVAL,
  });
  fireEvent.click(screen.getByText('service.approve'));
  expect(approve).not.toHaveBeenCalled();
  const dialog = within(await screen.findByRole('dialog'));
  expect(dialog.getByText(/新员工入职/)).toBeInTheDocument();
  const submit = dialog.getByText('service.approve');
  fireEvent.click(submit);
  fireEvent.click(submit);
  await waitFor(() => expect(new URLSearchParams(window.location.search).get('page')).toBe('1'));
  expect(approve).toHaveBeenCalledTimes(1);
  expect(approve).toHaveBeenCalledWith(11);
  rerender(<ServiceApprovalsPage />);
  expect(await screen.findByText('申请设备')).toBeVisible();
});

it('无权限只读，加载失败可重试', async () => {
  mockWrite.mockReturnValue(false);
  list.mockRejectedValueOnce(new ApiRequestError('不可用', 503));
  render(<ServiceApprovalsPage />);
  await screen.findByText('无法读取服务请求审批队列');
  fireEvent.click(screen.getByRole('button', { name: /重\s*试/ }));
  expect(await screen.findByText(request.serviceName)).toBeVisible();
  expect(screen.queryByText('service.approve')).toBeNull();
  expect(screen.queryByText('service.reject')).toBeNull();
});

it('驳回要求填写理由，过期请求刷新待办', async () => {
  reject.mockRejectedValue(new ApiRequestError('状态冲突', 409));
  render(<ServiceApprovalsPage />);
  fireEvent.click(await screen.findByText('service.reject'));
  const dialog = within(await screen.findByRole('dialog'));
  const submit = dialog.getByText('service.reject');
  fireEvent.click(submit);
  expect(reject).not.toHaveBeenCalled();
  fireEvent.change(dialog.getByRole('textbox'), { target: { value: ' 补充部门 ' } });
  fireEvent.click(submit);
  await waitFor(() => expect(list).toHaveBeenCalledTimes(2));
  expect(reject).toHaveBeenCalledWith(11, '补充部门');
});
