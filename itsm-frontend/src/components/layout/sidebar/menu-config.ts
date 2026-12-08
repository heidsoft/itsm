/**
 * 菜单类型定义
 *
 * 菜单数据完全由后端提供（GET /api/v1/auth/menus → itsm-backend/pkg/seeder seedMenus），
 * 前端不再维护静态菜单配置。本文件仅保留 Sidebar 渲染所需的 MenuItem 类型，
 * 以及 capability 与 path 的对应关系（用于能力治理矩阵）。
 *
 * 如需在运行时获取菜单，请使用：
 *   import { useUserMenusQuery } from '@/lib/hooks/useUserMenusQuery';
 *   const { data: menus } = useUserMenusQuery();
 */

import type { ReactNode } from 'react';

// Sidebar 内部使用的菜单项接口，与 lib/api/menu-api.MenuItem 对应但允许 ReactNode
// 形式的 icon/label，便于 AntD Menu 渲染。
export interface MenuItem {
  key: string;
  icon?: ReactNode;
  label: string | ReactNode;
  path?: string;
  permission?: string;
  description?: string;
  badge?: string;
  capabilityKey?: string;
  children?: MenuItem[];
  /**
   * 纯导航容器：只用于展开子项，自身不可导航。
   *
   * 与「有 children」是两个独立事实——真实通过权限的父菜单同样有 children，
   * 但它是合法可进入的页面。渲染层必须按本字段而不是 children 推断。
   */
  isNavContainer?: boolean;
}

// Capability 与菜单路径的映射：用于 capability 治理（disabled / unready 屏蔽入口）
// 与菜单的实际 list/children 解耦，新增菜单只需补充路径规则即可，无需触碰后端。
export const capabilityPathRules: Array<[string, string]> = [
  ['/service-requests', 'serviceRequest'],
  ['/incidents', 'incident'],
  ['/problems', 'problem'],
  ['/changes', 'change'],
  ['/knowledge', 'knowledge'],
  ['/cmdb', 'cmdb'],
  ['/sla', 'sla'],
  ['/workflow', 'workflow'],
  ['/ai', 'ai'],
  ['/marketplace', 'marketplace'],
  ['/installations', 'marketplace'],
  ['/admin/connectors', 'marketplace'],
  ['/projects', 'project'],
  ['/applications', 'application'],
  ['/admin/tags', 'tag'],
  ['/tickets/templates', 'template'],
  // AI 建单虽按业务归位到工单域，仍是 AI 能力：与顶栏「AI 助手」、
  // /ai/approval、/ai/audit 同受 ai capability 门控，避免 AI 未申报就绪时
  // 只有这一个入口还亮着（统一可见性，方案 A）。
  ['/tickets/ai-create', 'ai'],
];

export function capabilityForPath(path?: string): string | undefined {
  if (!path) return undefined;
  return capabilityPathRules.find(([prefix]) => path === prefix || path.startsWith(`${prefix}/`))?.[1];
}
