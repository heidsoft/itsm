/**
 * 导航容器（isNavContainer）行为回归。
 *
 * 缺陷背景（2026-12-05 多租户实测 #9）：
 *  后端 backfillParentMenus 会把「权限码不满足、但子菜单满足」的父菜单补回结果集，
 *  只为保住层级。这类父项**不代表授权**，点进去必然 403。但侧栏此前按
 *  「有没有 children」决定渲染形态，凡是带 children 的自菜单都在 label 上绑了
 *  `onMenuClick(item.path)`，于是 end_user（持 ai:read，不持 audit:read）在侧栏
 *  看见可点的「审计日志」，点下去落到 403 页。
 *
 * 本套件的断言口径：
 *  - 直接渲染真实 `MenuItems`，用真实 onClick 计数，不做自制副本；
 *  - 反向判据是「把 isContainer 判定删掉」本套件必须转红。若改成
 *    「children.length > 0 即容器」，则 /tickets 这类**真实父菜单**用例必须转红
 *    ——这是本套件与「靠 children 推断」方案的分野所在。
 */

import React from 'react';
import { render, screen, fireEvent } from '@testing-library/react';

import { MenuItems } from '../MenuItems';
import type { MenuItem } from '../menu-config';
import { useSidebarOpenKeys } from '@/lib/store/sidebar-open-keys-store';

/** end_user 的真实菜单形状：回填容器 + 合法父菜单 + 容器自身也是子项。 */
const ITEMS: MenuItem[] = [
  {
    // 回填容器：自身权限码 audit:read 不满足，靠子项 ai:read 存活
    key: '/audit-logs',
    label: '审计日志',
    path: '/audit-logs',
    isNavContainer: true,
    children: [{ key: '/ai/audit', label: 'AI 效果评估', path: '/ai/audit' }],
  },
  {
    // 真实父菜单：audit_admin 视角，自身可进入
    key: '/reports',
    label: '报表中心',
    path: '/reports',
    children: [{ key: '/reports/usage', label: '服务使用', path: '/reports/usage' }],
  },
];

describe('导航容器不可导航', () => {
  beforeEach(() => {
    useSidebarOpenKeys.setState({ openKeys: [] });
  });

  it('🔴 容器父项的 label 点击不触发导航，合法父项照常导航', () => {
    const onClick = jest.fn();
    render(<MenuItems items={ITEMS} selectedKeys={['/ai/audit']} onMenuClick={onClick} />);

    // 容器项「审计日志」：点 label 必须静默 —— 这是本批修复的核心行为
    const container = screen.getByText('审计日志').closest('div[data-nav-container="true"]');
    expect(container).not.toBeNull();
    fireEvent.click(screen.getByText('审计日志'));
    expect(onClick).not.toHaveBeenCalledWith('/audit-logs');

    // 合法父菜单「报表中心」：没有容器标记，点 label 仍要导航
    const granted = screen.getByText('报表中心').closest('div');
    expect(granted?.getAttribute('data-nav-container')).toBeNull();
    fireEvent.click(screen.getByText('报表中心'));
    expect(onClick).toHaveBeenCalledWith('/reports');
  });

  it('🔴 子项是容器时同样不导航（祖父被过滤的中间层场景）', () => {
    const onClick = jest.fn();
    // 二级结构：/workflow（合法父）→ /approvals（回填容器，本身在子项循环里成 child）
    const nested: MenuItem[] = [
      {
        key: '/workflow',
        label: '工作流',
        path: '/workflow',
        children: [
          {
            key: '/approvals',
            label: '审批中心',
            path: '/approvals',
            isNavContainer: true,
          },
        ],
      },
    ];
    render(<MenuItems items={nested} selectedKeys={[]} onMenuClick={onClick} />);
    // 子项默认折叠，DOM 里取不到；先展开这个组再断言点击行为
    // （展开态由 store 驱动，直接置位等价于用户点过一次展开）
    fireEvent.click(screen.getByText('工作流'));
    fireEvent.click(screen.getByText('审批中心'));
    expect(onClick).not.toHaveBeenCalledWith('/approvals');
  });

  it('容器项仍可作为展开开关使用（不可点 ≠ 不能用）', () => {
    // 若把容器做成 disabled，父组的子项会整组无法展开——修缺陷不能把功能一起删掉
    render(<MenuItems items={ITEMS} selectedKeys={[]} onMenuClick={() => {}} />);
    const container = screen.getByText('审计日志').closest('div[data-nav-container="true"]');
    // antd SubMenu 的展开由 Menu 的 onOpenChange 驱动，容器自身只标记了不可导航，
    // 没有设成 disabled：这里断言它仍在正常的 SubMenu 结构里。
    expect(container?.closest('.ant-menu-submenu')).not.toBeNull();
  });

  it('无 children 的容器项也不导航（filterByCapability 清空子项后的兜底路径）', () => {
    const onClick = jest.fn();
    // 上游把子项全部过滤掉后，容器从「有 children」分支落到普通分支
    const orphan: MenuItem[] = [
      { key: '/audit-logs', label: '审计日志', path: '/audit-logs', isNavContainer: true },
    ];
    render(<MenuItems items={orphan} selectedKeys={[]} onMenuClick={onClick} />);
    fireEvent.click(screen.getByText('审计日志'));
    expect(onClick).not.toHaveBeenCalled();
  });
});
