/**
 * 发布「排期」写面前后端一致性（回归锁）。
 *
 * 2026-12-15 codex 审计 T1-02：后端状态机只允许 draft → cancelled，
 * 排期（→ scheduled）是审批等效动作，唯一合法入口是 POST /releases/:id/approve
 * （release:approve + 审批人非创建人 + BPMN 待办）。前端却对
 * `draft && !requiresApproval` 渲染「提交计划」并调
 * `PUT /releases/:id/status { status: 'scheduled' }` → 必 409。
 *
 * requiresApproval 只是 DTO 数据标记，后端未据此开免审批捷径；两种按钮文案
 * 都必须指向同一个合法端点。本测试解析两侧源码，单边改动即红。
 */

import fs from 'node:fs';
import path from 'node:path';

const FRONTEND_ROOT = process.cwd();
const REPO_ROOT = path.resolve(FRONTEND_ROOT, '..');
const DETAIL = path.join(FRONTEND_ROOT, 'src/components/release/ReleaseDetail.tsx');
const SERVICE = path.join(REPO_ROOT, 'itsm-backend/internal/services/release_service.go');
const ROUTES = path.join(REPO_ROOT, 'itsm-backend/router/release_routes.go');

/** 有效代码行（去掉注释），避免注释里提到的反例误伤断言。 */
function codeLines(file: string): string[] {
  return fs
    .readFileSync(file, 'utf8')
    .split('\n')
    .filter(l => !/^\s*(\/\/|\*|\/\*)/.test(l));
}

/** 后端状态机中 draft 允许的目标状态集合。 */
function draftTransitions(): string[] {
  const src = fs.readFileSync(SERVICE, 'utf8');
  const m = /string\(dto\.ReleaseStatusDraft\):\s*\{([\s\S]*?)\},/.exec(src);
  if (!m) throw new Error('未找到 draft 状态迁移块，无法校验排期门禁');
  return [...m[1].matchAll(/string\(dto\.(ReleaseStatus\w+)\)/g)].map(x => x[1]);
}

describe('发布排期写面（前后端同契）', () => {
  it('后端状态机不允许 draft 直接流转到 scheduled', () => {
    expect(draftTransitions()).not.toContain('ReleaseStatusScheduled');
    expect(draftTransitions()).toContain('ReleaseStatusCancelled');
  });

  it('后端 /approve 端点挂 release:approve 权限', () => {
    const line = codeLines(ROUTES).find(l => l.includes('"/:id/approve"'));
    expect(line).toBeDefined();
    expect(line).toContain('RequirePermission("release", "approve")');
  });

  it('前端不再用通用 status 入口提交 scheduled', () => {
    const lines = codeLines(DETAIL);
    const bad = lines.filter(
      l => l.includes('updateReleaseStatus') && l.includes("'scheduled'")
    );
    expect(bad).toEqual([]);
  });

  it('两种 draft 按钮文案都指向 approveRelease（唯一合法排期入口）', () => {
    const lines = codeLines(DETAIL);
    expect(lines.some(l => l.includes('release.requiresApproval === true'))).toBe(true);
    expect(lines.some(l => l.includes('release.requiresApproval !== true'))).toBe(true);
    expect(lines.some(l => l.includes('提交计划'))).toBe(true);
    const approveCalls = lines.filter(l => l.includes('ReleaseApi.approveRelease(release.id)'));
    expect(approveCalls).toHaveLength(2);
  });
});
