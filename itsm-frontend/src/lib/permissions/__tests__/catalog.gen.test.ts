/**
 * catalog.gen.ts 的权限码契约锁（QA-0303 / r81 CI 修复）。
 *
 * r79 新增 on_call:acknowledge 权限码时只改了生成物，未补生成物的专用测试，
 * 触发 Source/Test Coverage Guard 红。本文件锁定两个真实不变量：
 *  1. PERMISSION_CATALOG 含 on_call:acknowledge 且满足 code===resource:action；
 *  2. PERM.on_call.acknowledge 常量解析到同一码。
 * 若生成时漏掉该码（或有人手改生成物造成漂移），下面两例精确红。
 */
import { PERMISSION_CATALOG, PERM } from '../catalog.gen';

describe('catalog.gen.ts 权限码契约（on_call:acknowledge）', () => {
  it('PERMISSION_CATALOG 含 on_call:acknowledge 且 code===resource:action', () => {
    const entry = PERMISSION_CATALOG.find((e) => e.code === 'on_call:acknowledge');
    expect(entry).toBeDefined();
    expect(entry!.resource).toBe('on_call');
    expect(entry!.action).toBe('acknowledge');
  });

  it('PERM.on_call.acknowledge 解析到生成码', () => {
    expect(PERM.on_call.acknowledge).toBe('on_call:acknowledge');
  });
});
