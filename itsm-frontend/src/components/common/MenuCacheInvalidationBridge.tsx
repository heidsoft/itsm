'use client';

import { useInvalidateUserMenus } from '@/lib/hooks/useUserMenusQuery';

/**
 * 菜单缓存失效桥（不渲染任何 UI）。
 *
 * 菜单管理端 CRUD 成功后会 notifyMenusUpdated() 派发 MENUS_UPDATED_EVENT，
 * 但事件必须有监听者才有意义。useInvalidateUserMenus() 定义了「监听事件 →
 * invalidate USER_MENUS_KEY」的逻辑，此前全仓无任何组件挂载它，导致事件发出后
 * 无人接收：Sidebar / Header 面包屑 / AdminRouteGuard / RecentVisitTracker 共享的
 * 菜单缓存（staleTime 5min + refetchOnWindowFocus:false）长期不刷新——管理员新增、
 * 改名、删除、隐藏或禁用菜单后导航不更新，形成「接口齐全但功能断链」的形式化功能。
 *
 * 将监听收敛到这一个对象，挂在认证后的 (main) 布局 ready 态子树（QueryProvider 内）：
 *   - 只在登录态注册监听，未登录页无副作用；
 *   - 全局单一监听器，避免在每个菜单消费组件里重复注册。
 * invalidate 后，所有挂载 useUserMenusQuery 的组件会按 React Query 语义自动 refetch。
 */
export function MenuCacheInvalidationBridge(): null {
  useInvalidateUserMenus();
  return null;
}
