/**
 * 菜单缓存失效桥回归锁
 *
 * 缺陷：菜单管理端 CRUD 成功后 notifyMenusUpdated() 派发 MENUS_UPDATED_EVENT，
 * useInvalidateUserMenus() 定义了监听并 invalidate USER_MENUS_KEY 的逻辑，
 * 但全仓没有任何组件挂载它 —— 事件发出后无人接收，Sidebar/Header/AdminRouteGuard
 * 共享的 React Query 缓存（staleTime 5min + refetchOnWindowFocus:false）长期不刷新，
 * 管理员改完菜单后导航不更新，形成「页面/接口齐全但功能断链」的形式化功能。
 *
 * 本套件验证完整的「事件 → invalidate → refetch」链路：
 *   - 挂载桥 + 消费组件：派发事件后菜单被重新拉取并渲染新值（正向）
 *   - 不挂载桥：同样的事件不会触发重新拉取（反向，证明测试图可区分两条路径）
 */
import { act, render, screen, waitFor } from '@testing-library/react';
import React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MENUS_UPDATED_EVENT, getUserMenus } from '@/lib/api/menu-api';
import type { MenuItem, MenuTreeResponse } from '@/lib/api/menu-api';
import { useUserMenusQuery } from '../useUserMenusQuery';
import { MenuCacheInvalidationBridge } from '@/components/common/MenuCacheInvalidationBridge';

jest.mock('@/lib/api/menu-api', () => ({
  MENUS_UPDATED_EVENT: 'itsm:menus-updated',
  getUserMenus: jest.fn(),
}));

const mockGetUserMenus = getUserMenus as jest.MockedFunction<typeof getUserMenus>;

const menu = (id: number, name: string): MenuItem => ({
  id,
  name,
  path: `/menu-${id}`,
  sortOrder: id,
  tenantId: 1,
  isVisible: true,
  isEnabled: true,
});

const treeOf = (name: string): MenuTreeResponse => ({ main: [menu(1, name)], admin: [] });

/** 模拟任何消费 useUserMenusQuery 的组件（Sidebar / Header 面包屑 / AdminRouteGuard 共享同一缓存 key） */
function MenuConsumer() {
  const { data } = useUserMenusQuery();
  const names = data ? data.main.map(m => m.name).join(',') : 'none';
  return <div data-testid="menu-names">{names}</div>;
}

const makeClient = () =>
  new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 5 * 60 * 1000 } } });

describe('菜单缓存失效桥：事件 → invalidate → refetch 全链路', () => {
  beforeEach(() => {
    jest.clearAllMocks();
  });

  it('挂载桥后，菜单 CRUD 事件触发菜单缓存失效并重新拉取新值', async () => {
    mockGetUserMenus
      .mockResolvedValueOnce(treeOf('服务台'))
      .mockResolvedValueOnce(treeOf('服务台V2'));
    const qc = makeClient();

    render(
      <QueryClientProvider client={qc}>
        <MenuCacheInvalidationBridge />
        <MenuConsumer />
      </QueryClientProvider>
    );

    // findByTestId 只等元素挂载（元素立即渲染为占位符），数据需等 Promise resolve
    expect(screen.getByTestId('menu-names')).toBeInTheDocument();
    await waitFor(() => expect(screen.getByTestId('menu-names')).toHaveTextContent('服务台'));
    expect(mockGetUserMenus).toHaveBeenCalledTimes(1);

    // 模拟菜单管理页 CRUD 成功后 notifyMenusUpdated() 派发事件
    await act(async () => {
      window.dispatchEvent(new CustomEvent(MENUS_UPDATED_EVENT));
    });

    await waitFor(() => expect(mockGetUserMenus).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(screen.getByTestId('menu-names')).toHaveTextContent('服务台V2'));
  });

  it('反向验证：不挂载桥时，同样的事件不会触发重新拉取（证明测试可区分两条路径）', async () => {
    mockGetUserMenus.mockResolvedValue(treeOf('服务台'));
    const qc = makeClient();

    render(
      <QueryClientProvider client={qc}>
        <MenuConsumer />
      </QueryClientProvider>
    );

    await waitFor(() => expect(screen.getByTestId('menu-names')).toHaveTextContent('服务台'));
    expect(mockGetUserMenus).toHaveBeenCalledTimes(1);

    await act(async () => {
      window.dispatchEvent(new CustomEvent(MENUS_UPDATED_EVENT));
      await new Promise(resolve => setTimeout(resolve, 60));
    });

    expect(mockGetUserMenus).toHaveBeenCalledTimes(1);
  });

  it('卸载桥后不再响应事件（监听器随组件生命周期清理，无泄漏）', async () => {
    mockGetUserMenus.mockResolvedValue(treeOf('服务台'));
    const qc = makeClient();

    const { unmount } = render(
      <QueryClientProvider client={qc}>
        <MenuCacheInvalidationBridge />
        <MenuConsumer />
      </QueryClientProvider>
    );

    await waitFor(() => expect(screen.getByTestId('menu-names')).toHaveTextContent('服务台'));
    unmount();

    await act(async () => {
      window.dispatchEvent(new CustomEvent(MENUS_UPDATED_EVENT));
    });
    // 无 active observer 也无桥，缓存不应因事件产生任何请求
    expect(mockGetUserMenus).toHaveBeenCalledTimes(1);
  });
});
