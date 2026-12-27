jest.unmock('dayjs');
import React from 'react';
import { fireEvent, render, screen, waitFor } from '@/lib/test-utils';
import DetailPage from '../detail/[id]/page';
import RequestPage from '../request/[id]/page';

const mockLoad = jest.fn();
const mockCreate = jest.fn();
const mockPush = jest.fn();
const user = { name: '王明', email: 'test@example.org' };
jest.mock('next/navigation', () => ({
  useParams: () => ({ id: '8' }),
  useRouter: () => ({ push: mockPush }),
}));
jest.mock('@/lib/store/auth-store', () => ({ useAuthStore: () => user }));
jest.mock('@/lib/api/service-catalog-api', () => ({
  ServiceCatalogApi: {
    getService: (id: string) => mockLoad(id),
    createServiceRequest: (data: unknown) => mockCreate(data),
  },
}));
jest.mock('antd', () => ({
  ...jest.requireActual('antd'),
  DatePicker: ({ id, onChange }: { id: string; onChange: (value: unknown) => void }) => (
    <input id={id} onChange={e => onChange(jest.requireActual('dayjs')(e.target.value))} />
  ),
}));

const service = { id: '8', name: '开发环境', status: 'published', requiresApproval: false };

it('加载失败允许重试，已停用的服务不能申请', async () => {
  mockLoad.mockRejectedValueOnce(new Error()).mockResolvedValueOnce({ ...service, status: 'retired' });
  render(<RequestPage />);
  fireEvent.click(await screen.findByText('重新加载'));
  expect(await screen.findByText(/当前不可申请/)).toBeVisible();
  expect(screen.getByRole('button', { name: '提交申请' }).closest('button')).toBeDisabled();
});

it('校验过期时间和公网来源，取消公网后不提交隐藏值，失败重试复用申请标识', async () => {
  mockLoad.mockResolvedValue(service);
  mockCreate.mockRejectedValueOnce(new Error('暂不可用')).mockResolvedValueOnce({});
  render(<RequestPage />);
  await screen.findByText('开发环境');
  const change = (label: string, value: string) =>
    fireEvent.change(screen.getByLabelText(label), { target: { value } });
  change('申请标题', '临时环境');
  change('申请理由', '版本验收');
  change('数量', '3');
  fireEvent.click(screen.getByText(/我已知悉/));
  const toggle = screen.getByText('需要公网 IP');
  fireEvent.click(toggle);
  const submit = screen.getByRole('button', { name: '提交申请' });
  fireEvent.submit(submit.closest('form')!);
  expect(await screen.findByText('请选择资源过期时间')).toBeVisible();
  expect(await screen.findByText('请填写至少一个来源 IP 或网段')).toBeVisible();
  change('资源过期时间', '2000-01-01');
  expect(await screen.findByText('过期时间必须晚于当前时间')).toBeVisible();
  expect(mockCreate).not.toHaveBeenCalled();
  change('资源过期时间', '2099-01-01');
  change('来源 IP 白名单', '192.0.2.1，192.0.2.2');
  fireEvent.click(toggle);
  fireEvent.submit(submit.closest('form')!);
  await waitFor(() => expect(mockCreate).toHaveBeenCalledTimes(1));
  const first = mockCreate.mock.calls[0][0];
  expect(first.formData.quantity).toBe(3);
  expect(first.formData.sourceIpWhitelist).toBeUndefined();
  expect(mockPush).not.toHaveBeenCalled();
  await waitFor(() => expect(submit.closest('button')).toBeEnabled());
  fireEvent.submit(submit.closest('form')!);
  await waitFor(() => expect(mockPush).toHaveBeenCalledWith('/my-requests'));
  expect(mockCreate.mock.calls[1][0].requestId).toEqual(first.requestId);
});

it('详情页明确展示审批要求，停用服务禁用申请入口', async () => {
  mockLoad.mockResolvedValueOnce({ ...service, status: 'retired' });
  render(<DetailPage />);
  expect(await screen.findByText('无需审批')).toBeVisible();
  expect(screen.getByText('已停用')).toBeVisible();
  expect(screen.getByRole('button', { name: '申请服务' })).toBeDisabled();
});

it('申请理由超过 2000 字时在提交前给出明确长度提示且不发起请求', async () => {
  mockLoad.mockResolvedValue(service);
  mockCreate.mockClear();
  render(<RequestPage />);
  await screen.findByText('开发环境');
  fireEvent.change(screen.getByLabelText('申请标题'), { target: { value: '临时环境' } });
  fireEvent.change(screen.getByLabelText('申请理由'), { target: { value: '字'.repeat(2001) } });
  fireEvent.change(screen.getByLabelText('资源过期时间'), { target: { value: '2099-01-01' } });
  fireEvent.click(screen.getByText(/我已知悉/));
  const submit = screen.getByRole('button', { name: '提交申请' });
  fireEvent.submit(submit.closest('form')!);
  expect(await screen.findByText('申请理由不能超过 2000 个字符')).toBeVisible();
  expect(mockCreate).not.toHaveBeenCalled();
});
