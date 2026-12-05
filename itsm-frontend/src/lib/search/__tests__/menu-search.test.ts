/**
 * 全局搜索菜单页名索引的单元锁。
 *
 * 缺陷本体：全局搜索只覆盖工单/事件/问题/变更/知识五个业务域，
 * 不索引菜单页名——搜「版本管理」「SLA 监控」命中零结果。
 *
 * 判据（按「断言验值不验 key 存在」的纪律）：
 *   - 扁平化结果必须含具体菜单名与路径；
 *   - 父菜单（导航容器）不得出现在结果里；
 *   - 匹配必须大小写不敏感；
 *   - 空关键词不得返回全部菜单。
 */

import { flattenMenuItems, searchMenus } from '@/lib/search/menu-search';
import type { MenuItem } from '@/lib/api/menu-api';

const menuTree: MenuItem[] = [
  {
    id: 1,
    name: '工作流',
    path: '/workflow',
    sortOrder: 100,
    tenantId: 1,
    isVisible: true,
    isEnabled: true,
    children: [
      {
        id: 2,
        name: '版本管理',
        path: '/workflow/versions',
        sortOrder: 1,
        tenantId: 1,
        isVisible: true,
        isEnabled: true,
      },
      {
        id: 3,
        name: 'SLA 监控',
        path: '/workflow/sla',
        sortOrder: 2,
        tenantId: 1,
        isVisible: true,
        isEnabled: true,
      },
    ],
  },
  {
    id: 4,
    name: 'CMDB',
    path: '/cmdb',
    sortOrder: 200,
    tenantId: 1,
    isVisible: true,
    isEnabled: true,
  },
];

describe('全局搜索菜单索引', () => {
  describe('flattenMenuItems', () => {
    it('扁平化出叶子菜单并带上层级面包屑', () => {
      const hits = flattenMenuItems(menuTree);

      const versionHit = hits.find(h => h.title === '版本管理');
      expect(versionHit).toBeDefined();
      expect(versionHit?.path).toBe('/workflow/versions');
      expect(versionHit?.breadcrumb).toBe('工作流 / 版本管理');
    });

    it('父菜单不作为搜索结果（它只是导航容器）', () => {
      const hits = flattenMenuItems(menuTree);

      expect(hits.find(h => h.title === '工作流')).toBeUndefined();
      expect(hits.map(h => h.title)).toContain('版本管理');
      expect(hits.map(h => h.title)).toContain('CMDB');
    });

    it('空输入返回空列表', () => {
      expect(flattenMenuItems(null)).toEqual([]);
      expect(flattenMenuItems(undefined)).toEqual([]);
      expect(flattenMenuItems([])).toEqual([]);
    });

    it('缺 path 或缺 name 的菜单项被跳过（点了没反应的不给结果）', () => {
      const broken: MenuItem[] = [
        {
          id: 9, name: '无路径菜单', path: '', sortOrder: 1,
          tenantId: 1, isVisible: true, isEnabled: true,
        },
        {
          id: 10, name: '', path: '/no-name', sortOrder: 2,
          tenantId: 1, isVisible: true, isEnabled: true,
        },
      ];
      expect(flattenMenuItems(broken)).toEqual([]);
    });
  });

  describe('searchMenus', () => {
    const hits = flattenMenuItems(menuTree);

    it('按菜单名命中', () => {
      const result = searchMenus(hits, '版本管理');
      expect(result.length).toBeGreaterThan(0);
      expect(result[0].path).toBe('/workflow/versions');
    });

    it('按菜单路径命中', () => {
      const result = searchMenus(hits, '/cmdb');
      expect(result.length).toBeGreaterThan(0);
      expect(result[0].title).toBe('CMDB');
    });

    it('大小写不敏感', () => {
      expect(searchMenus(hits, 'cmdb').length).toBeGreaterThan(0);
      expect(searchMenus(hits, 'CMDB').length).toBeGreaterThan(0);
    });

    it('空关键词不返回任何菜单（不把整个菜单树倒给用户）', () => {
      expect(searchMenus(hits, '')).toEqual([]);
      expect(searchMenus(hits, '   ')).toEqual([]);
    });

    it('无命中返回空列表', () => {
      expect(searchMenus(hits, '不存在的页面名')).toEqual([]);
    });
  });
});
