/**
 * 全局搜索的菜单页名索引。
 *
 * 缺陷本体：全局搜索只覆盖工单/事件/问题/变更/知识五个业务域
 * （后端 handlers/global_search），**不索引菜单页名**。用户搜「版本管理」
 * 「SLA 监控」这类页面名时命中零结果，只能自己翻菜单找。
 *
 * 为什么放在前端做：
 *   - 菜单是**租户级配置**（每租户菜单不同），且必须按当前用户权限过滤；
 *   - 后端已有一份权限过滤后的菜单树（GET /api/v1/auth/menus，
 *     MenuController.GetUserMenus：权限码过滤 + MSP 门控 + 父项回填），
 *     前端用 useUserMenusQuery 直接复用这份缓存，避免在后端再造一套
 *     权限判定（两份判定必然漂移）；
 *   - handlers/global_search 若要依赖 handlers/rbac 的菜单服务，会破坏
 *     分层约束（跨域 handler 依赖）。
 *
 * 匹配规则：
 *   - 命中菜单名（title/name）或菜单路径（path）即算命中；
 *   - 大小写不敏感；
 *   - 只索引**叶子菜单**（有 path 且无可见子项）——父菜单只是导航容器，
 *     点了也是进子项，索引它会产生「点了没反应」的假结果；
 *   - 权限已由后端过滤，前端不再二次判定。
 */

import type { MenuItem } from '@/lib/api/menu-api';

/** 菜单搜索命中项。 */
export interface MenuSearchHit {
  /** 菜单名（用于展示）。 */
  title: string;
  /** 菜单路径（用于跳转）。 */
  path: string;
  /** 菜单所在层级路径，如「工作流 / 版本管理」。 */
  breadcrumb: string;
}

/**
 * 把菜单树扁平化为可搜索的叶子菜单列表。
 *
 * 面包屑由递归时的父级名累积而成，便于用户在多个同名子项中分辨。
 */
export function flattenMenuItems(
  items: MenuItem[] | null | undefined,
  parentTrail: string[] = []
): MenuSearchHit[] {
  if (!items || items.length === 0) return [];

  const hits: MenuSearchHit[] = [];

  for (const item of items) {
    const name = (item.name ?? '').trim();
    const path = (item.path ?? '').trim();
    const children = item.children ?? [];
    const trail = name ? [...parentTrail, name] : parentTrail;

    if (children.length > 0) {
      // 有子项：一律只递归子项，父项本身不作为搜索结果
      // （父项通常是「管理功能」这类纯导航容器，没有独立页面）。
      hits.push(...flattenMenuItems(children, trail));
      continue;
    }

    if (name && path) {
      hits.push({ title: name, path, breadcrumb: trail.join(' / ') });
    }
  }

  return hits;
}

/**
 * 在菜单列表中按关键词匹配。
 *
 * 命中条件：菜单名包含关键词，或菜单路径包含关键词。
 * 空关键词返回空列表（不该把整个菜单树倒给用户）。
 */
export function searchMenus(hits: MenuSearchHit[], keyword: string): MenuSearchHit[] {
  const kw = keyword.trim().toLowerCase();
  if (!kw) return [];

  return hits.filter(
    hit =>
      hit.title.toLowerCase().includes(kw) || hit.path.toLowerCase().includes(kw)
  );
}
