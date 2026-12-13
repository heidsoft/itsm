import { render, screen } from '@testing-library/react';
import { QuickActions } from '../QuickActions';
import type { MenuItem } from '@/lib/api/menu-api';

const mockMenu = (path: string, name: string): MenuItem => ({
  id: 1, path, name, sortOrder: 1, tenantId: 1, isVisible: true, isEnabled: true,
});

jest.mock('@/lib/hooks/useUserMenusQuery', () => ({
  useUserMenusQuery: () => ({
    data: {
      main: [mockMenu('/notifications', '通知中心')],
      admin: [{
        ...mockMenu('/admin', '系统管理'),
        isNavContainer: true,
        children: [
          mockMenu('/admin/users', '租户用户'),
          { ...mockMenu('/admin/permissions', '角色权限'), isNavContainer: true },
        ],
      }],
    },
  }),
}));
jest.mock('@/lib/hooks/use-permissions', () => ({
  usePermissions: () => ({ hasPermission: () => false }),
}));

it('沿用用户菜单名称并隐藏未授权的入口和导航容器', () => {
  render(<QuickActions />);

  expect(screen.getByRole('link', { name: /租户用户/ })).toHaveAttribute('href', '/admin/users');
  expect(screen.getByRole('link', { name: /通知中心/ })).toHaveAttribute('href', '/notifications');
  expect(screen.queryByRole('link', { name: /角色权限|角色管理|死信与重放/ })).not.toBeInTheDocument();
});
