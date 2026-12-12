import { RoleAPI } from '@/lib/api/role-api';

// 角色选择器需要覆盖整份目录。沿用列表 API 的分页上限。
export async function loadRoleOptions() {
  const first = await RoleAPI.getRoles({ page: 1, pageSize: 100 });
  const roles = [...first.items];
  const pages = first.totalPages ?? Math.ceil(first.total / (first.pageSize || 100));
  for (let page = 2; page <= pages; page++) {
    const result = await RoleAPI.getRoles({ page, pageSize: 100 });
    roles.push(...result.items);
  }
  return [...new Map(roles.map(role => [role.id, role])).values()];
}
