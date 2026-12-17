'use strict';

const assert = require('node:assert/strict');
const { mkdtempSync, mkdirSync, writeFileSync, rmSync, readFileSync } = require('node:fs');
const { tmpdir } = require('node:os');
const { join, resolve } = require('node:path');
const { spawnSync } = require('node:child_process');
const test = require('node:test');

const ROOT = resolve(__dirname, '..', '..');
const CHECKER = join(ROOT, 'scripts', 'check-release-completeness.js');
const VERSION_CHECKER = join(ROOT, 'scripts', 'check-version-consistency.js');

// 复刻一份「发版后应有的仓库状态」：版本表面全部对齐、能力矩阵已复核。
// tag 存在性由真实 git 决定，测试里用 --expect-tag-present=false 之类的开关
// 不好做——守卫本身必须用真实 git 判断（这是它的价值所在）。
// 因此这里只构造「文件状态」维度，tag 维度用真实的仓库 tag 来验证。
function fixture(overrides = {}) {
  const dir = mkdtempSync(join(tmpdir(), 'itsm-release-completeness-'));
  const files = {
    'CHANGELOG.md': '## [Unreleased]\n\n## [1.6.74] - 2026-12-17\n\n### 发布说明\n\n- 修复若干问题。\n\n## [1.6.73] - 2026-12-08\n\n### 发布说明\n\n- 更早的版本。\n',
    '.env.prod.example': 'VERSION=1.6.74\n',
    'itsm-backend/router/router.go': 'const defaultAppVersion = "1.6.74"\n',
    'itsm-backend/router/ga_readiness.go': 'Version: "1.6.74",\n',
    'itsm-frontend/package.json': '{ "version": "1.6.74" }\n',
    'docs/documentation-governance.md': '最新发布标签为 `v1.6.74`；工作树可能包含未发布变更\n',
    'itsm-backend/handlers/mcp/adapters.go': 'const defaultVersion = "1.6.74"\n',
    'itsm-backend/main.go': '// @version 1.6.74\n',
    'UPGRADE.md': '> 当前稳定版本：`1.6.74`（见 `CHANGELOG.md`）。\n',
    'deploy/k8s/20-backend.yaml': 'image: ghcr.io/heidsoft/itsm-backend:1.6.74\n',
    'deploy/k8s/30-frontend.yaml': 'image: ghcr.io/heidsoft/itsm-frontend:1.6.74\n',
    'itsm-backend/handlers/capability/handler.go': 'const acceptanceVersion = "2026.12.17"\n',
    'docs/product/itsm-commercial-capability-contract.md':
      '- `acceptanceVersion`：能力矩阵最近一次对账的日期（`YYYY.MM.DD`，当前 `2026.12.17`），它不是发布版本。\n',
    ...overrides,
  };
  for (const [name, content] of Object.entries(files)) {
    const target = join(dir, name);
    mkdirSync(resolve(target, '..'), { recursive: true });
    writeFileSync(target, content, 'utf8');
  }
  // 版本表面清单必须从**真实**守卫脚本读取——守卫自己也是「同一事实源」，
  // 这里复制一份会掩盖两者漂移。复制的副本在被 require 时同样导出
  // SURFACES/readSurface，因此夹具能加载到真实清单。
  mkdirSync(join(dir, 'scripts'), { recursive: true });
  writeFileSync(join(dir, 'scripts', 'check-version-consistency.js'), readFileSync(VERSION_CHECKER), 'utf8');
  return dir;
}

function run(root, ...args) {
  return spawnSync(process.execPath, [CHECKER, ...args], {
    cwd: root,
    env: { ...process.env, VERSION_GUARD_ROOT: root },
    encoding: 'utf8',
  });
}

test('release version is derived from the newest dated changelog entry', () => {
  const dir = fixture();
  try {
    const result = run(dir);
    // tag 维度必然失败（临时目录不是 git 仓），但版本判定必须落在 1.6.74，
    // 而不是更早的 1.6.73——否则守卫会去检查一个已发布的旧版本。
    assert.match(result.stdout + result.stderr, /版本 1\.6\.74/);
    assert.doesNotMatch(result.stdout + result.stderr, /版本 1\.6\.73/);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('acceptance baseline earlier than release date is reported', () => {
  const dir = fixture({
    'itsm-backend/handlers/capability/handler.go': 'const acceptanceVersion = "2026.12.08"\n',
    'docs/product/itsm-commercial-capability-contract.md':
      '- `acceptanceVersion`：能力矩阵最近一次对账的日期（`YYYY.MM.DD`，当前 `2026.12.08`），它不是发布版本。\n',
  });
  try {
    const result = run(dir);
    assert.equal(result.status, 1);
    assert.match(result.stdout + result.stderr, /能力矩阵验收基线 2026\.12\.08 早于本次发布日 2026-12-17/);
    assert.match(result.stdout + result.stderr, /发版必须复核能力矩阵/);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('acceptance baseline diverging between code and commercial contract is reported', () => {
  const dir = fixture({
    'docs/product/itsm-commercial-capability-contract.md':
      '- `acceptanceVersion`：能力矩阵最近一次对账的日期（`YYYY.MM.DD`，当前 `2026.12.08`），它不是发布版本。\n',
  });
  try {
    const result = run(dir);
    assert.equal(result.status, 1);
    assert.match(result.stdout + result.stderr, /三处不同源/);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('a version surface not aligned to the release version is reported', () => {
  const dir = fixture({ 'itsm-frontend/package.json': '{ "version": "1.6.73" }\n' });
  try {
    const result = run(dir);
    assert.equal(result.status, 1);
    assert.match(result.stdout + result.stderr, /frontend package version.*1\.6\.73 未对齐本次发布版本 1\.6\.74/);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('explicit --version pointing at a non-latest changelog entry is rejected', () => {
  const dir = fixture();
  try {
    const result = run(dir, '--version=1.6.73');
    assert.equal(result.status, 1);
    assert.match(result.stdout + result.stderr, /与 CHANGELOG\.md 最新发布条目 1\.6\.74 不一致/);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('missing changelog fails closed with exit 2', () => {
  const dir = fixture();
  try {
    const result = run(dir, '--changelog=does-not-exist.md');
    assert.equal(result.status, 2);
    assert.match(result.stdout + result.stderr, /不存在/);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('changelog without a dated release entry fails closed with exit 2', () => {
  const dir = fixture({ 'CHANGELOG.md': '## [Unreleased]\n\n- 只有未发布条目。\n' });
  try {
    const result = run(dir);
    assert.equal(result.status, 2);
    assert.match(result.stdout + result.stderr, /找不到 "## \[x\.y\.z\] - YYYY-MM-DD"/);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});
