import { BACKEND_MAX_PAGE_SIZE } from '@/lib/api/pagination';

// 用于需要在本地筛选整份目录的页面。超过预算或分页不完整时，禁止展示伪全量结果。
export async function loadDirectory<T>(
  fetchPage: (page: number, pageSize: number) => Promise<{ items: T[]; total: number }>
): Promise<T[]> {
  const rows: T[] = [];
  for (let page = 1; page <= 50; page++) {
    const { items, total } = await fetchPage(page, BACKEND_MAX_PAGE_SIZE);
    rows.push(...items);
    if (rows.length === total) return rows;
    if (!items.length || rows.length > total) throw new Error('目录已变化，请重新加载');
  }
  throw new Error('目录超过 50 页，未能完整加载');
}
