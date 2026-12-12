import React from 'react';
import { App } from 'antd';
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react';
import Permissions from '../permissions/page';
import Roles from '../roles/page';
import { RoleAPI } from '@/lib/api/role-api';

jest.mock('@/lib/hooks/use-permissions', () => ({
  usePermissions: () => ({ hasPermission: () => true }),
}));
jest.mock('@/lib/api/user-api', () => ({ UserApi: { getUserStats: async () => ({ total: 2 }) } }));
jest.mock('@/lib/api/role-api', () => ({
  RoleAPI: {
    getRoles: jest.fn(), getRole: jest.fn(), getPermissionCatalog: jest.fn(),
    getPermissionCatalogMeta: async () => ({}), assignPermissions: jest.fn(), updateRole: jest.fn(),
  },
}));
const api = jest.mocked(RoleAPI);
const roles = ['一线处理', '二线处理'].map((name, index) => ({
  name, id: index + 1, code: 'agent' + index, description: '处理服务请求',
  status: 'active', permissions: ['ticket:read'],
}));

beforeEach(() => {
  jest.clearAllMocks();
  api.getRoles.mockResolvedValue({ items: roles, total: 2 } as never);
  api.getPermissionCatalog.mockResolvedValue(['ticket', 'incident'].map((resource, i) => ({
    id: i + 1, resource, action: 'read', code: resource + ':read', name: resource,
  })) as never);
});
async function selectRole(name: string) {
  fireEvent.mouseDown(screen.getByLabelText('选择权限角色'));
  fireEvent.click(await screen.findByTitle(name));
}
it('切换角色时忽略迟到的权限，加载失败不沿用之前的授权', async () => {
  let finish!: (data: never) => void;
  api.getRole.mockImplementationOnce(() => new Promise(resolve => { finish = resolve; }))
    .mockRejectedValueOnce(new Error('unavailable'))
    .mockResolvedValueOnce({ ...roles[1], permissions: [] } as never);
  render(<App><Permissions /></App>);
  await selectRole('一线处理');
  await waitFor(() => expect(api.getRole).toHaveBeenCalledWith(1));
  await selectRole('二线处理');
  expect(await screen.findByText(/无法加载「二线处理」/)).toBeInTheDocument();
  fireEvent.click(screen.getByText(/重\s*试/));
  await screen.findAllByLabelText(/^启用模块/);
  await act(async () => finish(roles[0] as never));
  expect(screen.getAllByLabelText(/^启用模块/).every(el => el.getAttribute('aria-checked') === 'false')).toBe(true);
});
it('搜索后的批量启用只更改匹配模块，确认后提交给选中的角色', async () => {
  api.getRole.mockResolvedValue({ ...roles[0], permissions: [] } as never);
  render(<App><Permissions /></App>);
  await selectRole('一线处理');
  await screen.findAllByLabelText(/^启用模块/);
  fireEvent.change(screen.getByPlaceholderText('搜索模块或权限...'), { target: { value: 'ticket:read' } });
  fireEvent.click(screen.getByText('全部启用'));
  fireEvent.click(screen.getByText('保存配置'));
  expect(await screen.findByText(/新增 1 项.*ticket:read/)).toBeInTheDocument();
  expect(api.assignPermissions).not.toHaveBeenCalled();
  fireEvent.click(screen.getByText('确认保存'));
  await waitFor(() => expect(api.assignPermissions).toHaveBeenCalledWith(1, [1]));
});
it('角色编辑明确撤销最后一项权限，只提交一次', async () => {
  render(<App><Roles /></App>);
  fireEvent.click((await screen.findAllByLabelText('编辑'))[0]);
  fireEvent.click(await screen.findByText('权限配置'));
  const checkbox = (await screen.findAllByRole('checkbox')).find(el => (el as HTMLInputElement).checked);
  expect(checkbox).toBeDefined();
  fireEvent.click(checkbox!);
  fireEvent.click(screen.getByText(/^保\s*存$/));
  expect(await screen.findByText(/清空此角色/)).toBeInTheDocument();
  fireEvent.click(screen.getByText('确认保存'));
  await waitFor(() => expect(api.updateRole).toHaveBeenCalledWith(1, expect.objectContaining({ permissions: [] })));
  expect(api.assignPermissions).not.toHaveBeenCalled();
});
