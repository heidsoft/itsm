import React from 'react';
import { render, fireEvent, screen, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { App } from 'antd';
import { CMDBApi } from '@/lib/api/cmdb-api';
import Page from '../page';

const mockReplace = jest.fn();
let mockCanWrite = false;
jest.mock('next/navigation', () => ({
  useRouter: () => ({ replace: mockReplace }),
  usePathname: () => '/cmdb/certification',
  useSearchParams: () => new URLSearchParams('page=2&status=overdue'),
}));
jest.mock('@/components/cmdb/CISearchSelect', () => () => null);
jest.mock('@/components/ui/ManagementPageHeader', () => ({
  ManagementPageHeader: ({ actions }: { actions: React.ReactNode }) => <>{actions}</>,
}));
jest.mock('@/lib/api/cmdb-api', () => ({
  CMDBApi: { listCICertificationTasks: jest.fn(), confirmCICertificationTask: jest.fn() },
}));
jest.mock('@/lib/hooks/use-permissions', () => ({
  usePermissions: () => ({ hasPermission: (code: string) => code === 'cmdb:read' || mockCanWrite }),
}));
jest.mock('@/lib/store/auth-store', () => ({
  useAuthStore: () => ({ user: { id: 7, tenantId: 1 } }),
}));
const list = jest.mocked(CMDBApi.listCICertificationTasks);
const row = {
  id: 12,
  ciId: 3,
  ciName: '核心数据库',
  assigneeId: 7,
  status: 'pending',
  isOverdue: true,
  source: 'schedule',
  createdAt: '2026-10-01',
  updatedAt: '2026-10-01',
  dueAt: '2099-12-01',
};
const result = {
  items: [row],
  allTotal: 52,
  total: 21,
  page: 2,
  pageSize: 20,
  totalPages: 2,
  overdue: 21,
  pending: 30,
  confirmed: 22,
};
function open() {
  const client = new QueryClient();
  render(
    <QueryClientProvider client={client}>
      <App>
        <Page />
      </App>
    </QueryClientProvider>
  );
  return client;
}
beforeEach(() => {
  jest.clearAllMocks();
  mockCanWrite = false;
  list.mockResolvedValue(result);
});

it('从 URL 恢复逾期筛选和分页，按服务端状态展示来源与责任人，读者没有写入口', async () => {
  open();
  await screen.findByText('核心数据库');
  expect(list).toHaveBeenCalledWith({ page: 2, pageSize: 20, status: 'overdue' });
  expect(screen.getByText('周期排期')).toBeInTheDocument();
  expect(screen.getByText('用户 #7')).toBeInTheDocument();
  expect(screen.getByText('52')).toBeInTheDocument();
  expect(screen.getAllByText('已逾期').length).toBeGreaterThanOrEqual(3);
  expect(screen.queryByText('发起认证')).not.toBeInTheDocument();
  expect(screen.queryByText('完成认证')).not.toBeInTheDocument();
  fireEvent.click(screen.getByRole('button', { name: '待确认' }));
  expect(mockReplace).toHaveBeenCalledWith('/cmdb/certification?page=1&status=pending', {
    scroll: false,
  });
});
it('末页最后一项确认后回到有效页', async () => {
  mockCanWrite = true;
  const client = open();
  const detail = ['cmdb', 'cis', 'detail', '3', 1, 7];
  client.setQueryData(detail, { id: 3 });
  fireEvent.click(await screen.findByText('完成认证'));
  await screen.findByText(/完成数据认证.*核心数据库/);
  list.mockResolvedValue({ ...result, total: 20, totalPages: 1, items: [] });
  fireEvent.click(screen.getByRole('button', { name: /确\s*定|OK/i }));
  await waitFor(() =>
    expect(mockReplace).toHaveBeenCalledWith('/cmdb/certification?page=1&status=overdue', {
      scroll: false,
    })
  );
  expect(CMDBApi.confirmCICertificationTask).toHaveBeenCalledTimes(1);
  expect(client.getQueryState(detail)?.isInvalidated).toBe(true);
});
it('失败后允许重试，不显示虚假的空队列', async () => {
  list.mockRejectedValueOnce(new Error('offline'));
  open();
  fireEvent.click(await screen.findByRole('button', { name: /重\s*试/ }));
  expect(await screen.findByText('核心数据库')).toBeInTheDocument();
});
