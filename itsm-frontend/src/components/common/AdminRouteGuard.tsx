'use client';

import { Button, Result, Spin } from 'antd';
import { usePathname, useRouter } from 'next/navigation';
import type { MenuItem } from '@/lib/api/menu-api';
import { usePermissions } from '@/lib/hooks/use-permissions';
import { PERM, type PermissionCode } from '@/lib/permissions';
import { useUserMenusQuery } from '@/lib/hooks/useUserMenusQuery';

// /admin 页面准入与后端菜单口径一致：菜单可见性由服务端按权限码过滤
// （pkg/menubaseline 每个管理页一个 PermissionCode），这里只做同口径的展示拦截，
// 后端 RBAC 仍是唯一授权方。admin/super_admin 直通保持旧行为。
function menuContainsPath(nodes: MenuItem[] | undefined, pathname: string): boolean {
  if (!nodes?.length) return false;
  return nodes.some(node => (node.path === pathname && !node.isNavContainer) || menuContainsPath(node.children, pathname));
}

// 「系统管理」分组节点自 2026-10-26 起统一取 system_config:read（不再用 system:write），
// 但个别子页面的真实授权码与分组不同（如 /admin/cmdb-types 后端路由要求 cmdb:write）。
// 这类页面在此按后端路由同款权限码单独放行，避免为个别页面放宽整个菜单分组语义。
// 值类型是生成的权限码：引用码空间不存在的码会编译失败（幽灵码零容忍）。
const PAGE_PERMISSIONS: Record<string, PermissionCode> = {
  '/admin/cmdb-types': PERM.cmdb.write,
  '/admin/tickets/automation-rules': PERM.automation_rule.read,
  // 运维命令台独有的后端路由要求 system:write；菜单分组取 system_config:read，
  // 只持 system:write 的 sysadmin 会「菜单可见、页面 403」，直连 URL 也必须同口径放行。
  '/admin/operations': PERM.system.write,
  '/tickets/types': PERM.ticket_type.read,
  '/workflow/automation': PERM.automation_rule.read,
};

// 业务模块准入：这些页面不依赖菜单树兜底，直连 URL 时按后端路由同款读权限码
// 拦截，否则无该码的角色会看到一个「页面在、数据全 403」的空壳
// （如 end_user 直连 /changes、/incidents）。按最长前缀匹配，子页面沿用模块码；
// 未列出的路径（/dashboard、/workbench 等全员页面）不做拦截。
const MODULE_ROUTE_PERMISSIONS: Record<string, PermissionCode> = {
  '/tickets': PERM.ticket.read,
  '/my-requests': PERM.service_request.read,
  '/incidents': PERM.incident.read,
  '/noc': PERM.incident.read,
  '/problems': PERM.problem.read,
  '/improvements': PERM.problem.read,
  '/changes': PERM.change.read,
  '/standard-changes': PERM.change.read,
  '/releases': PERM.release.read,
  '/service-requests': PERM.service_request.read,
  // 目录审批读取的是服务请求待办，审批人不必拥有目录浏览权限。
  '/service-catalog/approvals': PERM.service_request.read,
  '/service-catalog': PERM.service_catalog.read,
  '/cmdb': PERM.cmdb.read,
  '/knowledge': PERM.knowledge.read,
  '/assets': PERM.asset.read,
  '/licenses': PERM.license.read,
  '/sla': PERM.sla.read,
  '/sla-monitor': PERM.sla.read,
  '/sla-dashboard': PERM.sla.read,
  '/workflow': PERM.bpmn.read,
  '/workflows': PERM.bpmn.read,
  '/approvals': PERM.task.read,
  '/audit-logs': PERM.audit.read,
  '/notifications': PERM.notification.read,
  '/marketplace': PERM.marketplace.read,
  '/installations': PERM.marketplace.read,
  '/projects': PERM.project.read,
  '/applications': PERM.application.read,
  '/on-call': PERM.on_call.read,
  '/msp': PERM.msp.read,
};

function modulePermissionFor(pathname: string): PermissionCode | undefined {
  let matchedRoot = '';
  for (const root of Object.keys(MODULE_ROUTE_PERMISSIONS)) {
    if ((pathname === root || pathname.startsWith(`${root}/`)) && root.length > matchedRoot.length) {
      matchedRoot = root;
    }
  }
  return matchedRoot ? MODULE_ROUTE_PERMISSIONS[matchedRoot] : undefined;
}

// 菜单准入面：除 /admin 外，还有少数「纯管理/分析面」顶级页面。它们没有独立
// 前端路由守卫，而菜单本身按权限码过滤（/reports → report:read）。直连 URL 时
// 必须做同口径拦截，否则 end_user 会看到一个「页面在、数据全 403」的空壳
// （审计遗留项：/reports 无路由守卫，2026-10-27 收口）。
// 值 = 该前缀对应的菜单路径；子页面（/reports/tickets 等）不单独建菜单，
// 统一按根路径判定。
const MENU_GATED_ROOTS: Record<string, string> = {
  '/reports': '/reports',
};

export function AdminRouteGuard({ children }: { children: React.ReactNode }) {
  const pathname = usePathname();
  const { isAdmin, hasPermission } = usePermissions();
  const router = useRouter();
  const { data: menus, isLoading } = useUserMenusQuery();

  if (isAdmin()) {
    return <>{children}</>;
  }

  const routePermission = PAGE_PERMISSIONS[pathname];
  if (routePermission) {
    return hasPermission(routePermission) ? <>{children}</> : <DeniedResult router={router} />;
  }

  if (pathname.startsWith('/admin')) {
    // 深链硬刷新时菜单请求在途，先等结果再判定，避免误闪 403
    if (isLoading) {
      return <MenuLoading />;
    }
    // 菜单桶按「根祖先」分桶，不按自身 path 前缀：配置项类型/SLA 模板/工单分类等
    // 一批 /admin/* 页面挂在「配置管理」「SLA 管理」「工单管理」等主桶父级下，
    // 只查 admin 桶会把持 sla:write 的 it_admin 挡在 /admin/sla-templates 之外。
    if (!menuContainsPath(menus?.admin, pathname) && !menuContainsPath(menus?.main, pathname)) {
      return <DeniedResult router={router} />;
    }
    return <>{children}</>;
  }

  const modulePermission = modulePermissionFor(pathname);
  if (modulePermission && !hasPermission(modulePermission)) {
    return <DeniedResult router={router} />;
  }

  const gatedRoot = Object.keys(MENU_GATED_ROOTS).find(
    root => pathname === root || pathname.startsWith(`${root}/`)
  );
  if (gatedRoot) {
    if (isLoading) {
      return <MenuLoading />;
    }
    const menuPath = MENU_GATED_ROOTS[gatedRoot];
    if (!menuContainsPath(menus?.admin, menuPath) && !menuContainsPath(menus?.main, menuPath)) {
      return <DeniedResult router={router} />;
    }
  }

  return <>{children}</>;
}

function MenuLoading() {
  return (
    <div className="flex min-h-[50vh] items-center justify-center">
      <Spin />
    </div>
  );
}

function DeniedResult({ router }: { router: ReturnType<typeof useRouter> }) {
  return (
    <Result
      status="403"
      title="403"
      subTitle="抱歉，您没有权限访问此页面。"
      extra={
        <Button type="primary" onClick={() => router.push('/')}>
          返回首页
        </Button>
      }
    />
  );
}
