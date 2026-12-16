import { App } from 'antd';
import { render, fireEvent, screen, waitFor } from '@testing-library/react';
import Config from '../system-config/page';
import Permissions from '../permissions/page';
import { SystemConfigAPI } from '@/lib/api/system-config-api';
import { RoleAPI } from '@/lib/api/role-api';

const mockAllowed = new Set<string>();
jest.mock('@/lib/hooks/use-permissions', () => ({
  usePermissions: () => ({ hasPermission: (code: string) => mockAllowed.has(code) }),
}));
jest.mock('@/lib/api/system-config-api', () => ({
  SystemConfigAPI: {
    getConfigs: jest.fn(),
    getSystemStatus: async () => null,
    updateConfigs: jest.fn(),
  },
}));
jest.mock('@/lib/api/role-api', () => ({
  RoleAPI: {
    getRoles: jest.fn(),
    getPermissionCatalog: async () => [
      { id: 3, code: 'ticket:read', resource: 'ticket', action: 'read', name: '读取工单' },
    ],
    getPermissionCatalogMeta: async () => ({}),
  },
}));

beforeEach(() => {
  mockAllowed.clear();
  jest.clearAllMocks();
  jest.mocked(SystemConfigAPI.getConfigs).mockResolvedValue({
    items: [
      { key: 'systemName', value: '测试系统' },
      { key: 'smtpPassword', value: '' },
    ],
    total: 2,
  } as never);
});

it('配置读取失败后允许重试，只读账号不能保存', async () => {
  jest.mocked(SystemConfigAPI.getConfigs).mockRejectedValueOnce(new Error('unavailable'));
  render(
    <App>
      <Config />
    </App>
  );
  fireEvent.click(await screen.findByText(/重\s*试/));
  expect(await screen.findByDisplayValue('测试系统')).toBeDisabled();
  expect(screen.getByText('保存配置').closest('button')).toBeDisabled();
});

it('保存失败保留修改，重试时仅提交已修改项，避免用空值覆盖 SMTP 密码', async () => {
  mockAllowed.add('system_config:write');
  jest
    .mocked(SystemConfigAPI.updateConfigs)
    .mockRejectedValueOnce(new Error('unavailable'))
    .mockResolvedValue([]);
  render(
    <App>
      <Config />
    </App>
  );
  const name = await screen.findByDisplayValue('测试系统');
  fireEvent.change(name, { target: { value: '新名称' } });
  fireEvent.click(screen.getByText('保存配置'));
  await screen.findByText('保存配置失败，已保留修改，请重试');
  expect(screen.getByDisplayValue('新名称')).toBeInTheDocument();
  fireEvent.click(screen.getByText('保存配置'));
  await waitFor(() => expect(SystemConfigAPI.updateConfigs).toHaveBeenCalledTimes(2));
  expect(SystemConfigAPI.updateConfigs).toHaveBeenLastCalledWith([
    { key: 'systemName', value: '新名称' },
  ]);
  await screen.findByText('配置保存成功');
});

it('只拥有权限目录读取权时可以查码，不请求无权访问的角色接口', async () => {
  mockAllowed.add('permission:read');
  render(
    <App>
      <Permissions />
    </App>
  );
  expect(await screen.findByText('ticket:read')).toBeInTheDocument();
  expect(RoleAPI.getRoles).not.toHaveBeenCalled();
});
