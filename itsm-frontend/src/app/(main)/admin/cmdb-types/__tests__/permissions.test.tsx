import React from 'react';
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { App } from 'antd';
import { CMDBApi } from '@/lib/api/cmdb-api';
import { useAuthStore } from '@/lib/store/auth-store';
import Page from '../page';

jest.mock('@/lib/api/cmdb-api', () => ({
  CMDBApi: { getCITypes: jest.fn(), deleteCITypes: jest.fn() },
}));

const types = jest.mocked(CMDBApi.getCITypes);
const remove = jest.mocked(CMDBApi.deleteCITypes);
const row = { id: 12, name: '服务器', isActive: true } as Awaited<ReturnType<typeof types>>[number];

function open(permissions: string[]) {
  useAuthStore.setState({
    user: {
      id: 9,
      tenantId: 3,
      username: 'operator',
      email: 'op@example.org',
      name: '操作员',
      role: 'user',
      permissions,
    },
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <App>
        <Page />
      </App>
    </QueryClientProvider>
  );
}

beforeEach(() => {
  jest.clearAllMocks();
  types.mockResolvedValue([row]);
});

afterEach(() => useAuthStore.setState({ user: null }));

it('没有读取权限时不请求列表', () => {
  open(['cmdb:write']);
  expect(screen.getByText('没有查看配置项类型的权限')).toBeInTheDocument();
  expect(types).not.toHaveBeenCalled();
});

it.each([false, true])('写权限为 %s 时独立控制创建和编辑，不能删除', async write => {
  open(write ? ['cmdb:read', 'cmdb:write'] : ['cmdb:read']);
  await screen.findByText(row.name);
  expect(Boolean(screen.queryByText('新建CI类型'))).toBe(write);
  expect(Boolean(screen.queryByLabelText('编辑'))).toBe(write);
  expect(screen.queryByLabelText('删除')).not.toBeInTheDocument();
});

it('删除需确认目标，成功后刷新列表', async () => {
  open(['cmdb:read', 'cmdb:delete']);
  fireEvent.click(await screen.findByLabelText('删除'));
  expect(await screen.findByText(/服务器.*#12/)).toBeInTheDocument();
  expect(remove).not.toHaveBeenCalled();
  expect(screen.queryByLabelText('编辑')).not.toBeInTheDocument();
  types.mockResolvedValue([]);
  fireEvent.click(screen.getByRole('button', { name: /确\s*定/ }));
  await waitFor(() => expect(screen.queryByText(row.name)).not.toBeInTheDocument());
  expect(remove).toHaveBeenCalledWith(12);
  expect(remove).toHaveBeenCalledTimes(1);
});

it('读取失败可原地重试', async () => {
  types.mockRejectedValueOnce(new Error('offline'));
  open(['cmdb:read']);
  fireEvent.click(await screen.findByRole('button', { name: /重\s*试/ }));
  expect(await screen.findByText(row.name)).toBeInTheDocument();
});

it('同一账号切换租户后清空旧类型列表并重新查询', async () => {
  open(['cmdb:read']);
  await screen.findByText(row.name);
  types.mockResolvedValue([{ ...row, name: '交换机' }]);
  act(() => {
    const user = useAuthStore.getState().user!;
    useAuthStore.setState({ user: { ...user, tenantId: 4 } });
  });
  expect(screen.queryByText(row.name)).not.toBeInTheDocument();
  expect(await screen.findByText('交换机')).toBeInTheDocument();
  expect(types).toHaveBeenCalledTimes(2);
});
