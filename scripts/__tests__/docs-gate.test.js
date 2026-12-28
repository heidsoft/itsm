'use strict';

const assert = require('node:assert/strict');
const { execFileSync, spawnSync } = require('node:child_process');
const { mkdtempSync, mkdirSync, writeFileSync, rmSync } = require('node:fs');
const { tmpdir } = require('node:os');
const { join, resolve } = require('node:path');
const test = require('node:test');

const gateDir = resolve(__dirname, '..', 'docs-gate');

function fixture(files) {
  const root = mkdtempSync(join(tmpdir(), 'itsm-docs-gate-'));
  for (const [name, content] of Object.entries(files)) {
    const path = join(root, name);
    mkdirSync(resolve(path, '..'), { recursive: true });
    writeFileSync(path, content);
  }
  execFileSync('git', ['init', '-q'], { cwd: root });
  execFileSync('git', ['add', '.'], { cwd: root });
  return root;
}

function run(root, script) {
  return spawnSync('bash', [join(gateDir, script), '--strict'], {
    cwd: root,
    env: { ...process.env, DOCS_GATE_ROOT: root },
    encoding: 'utf8',
  });
}

test('C.1 only blocks hardcoded credentials in production release surfaces', (t) => {
  const root = fixture({
    'docker-compose.dev.yml': 'ADMIN_PASSWORD=admin123\n',
    'docker-compose.prod.yml': 'ADMIN_PASSWORD=admin123\n',
  });
  t.after(() => rmSync(root, { recursive: true, force: true }));

  const result = run(root, 'check-hardcoded-passwords.sh');
  assert.equal(result.status, 1);
  assert.match(result.stdout, /docker-compose\.prod\.yml:1/);
  assert.doesNotMatch(result.stdout, /docker-compose\.dev\.yml:1/);
});

test('C.2 handles tracked markdown filenames containing spaces', (t) => {
  const root = fixture({
    'ROADMAP.md': '# canonical\n',
    'docs/release plan.md': '## Release Timeline\nv1.0 v1.1 v2.0\n',
  });
  t.after(() => rmSync(root, { recursive: true, force: true }));

  const result = run(root, 'check-duplicate-roadmap.sh');
  assert.equal(result.status, 1);
  assert.match(result.stdout, /docs\/release plan\.md/);
  assert.doesNotMatch(result.stderr, /cannot open/);
});

test('C.3 resolves links relative to each markdown file', (t) => {
  const root = fixture({
    'README.md': '# root\n',
    'docs/guide with spaces.md': '[root](../README.md)\n',
  });
  t.after(() => rmSync(root, { recursive: true, force: true }));

  const result = run(root, 'check-broken-links.sh');
  assert.equal(result.status, 0, result.stdout + result.stderr);
});

test('C.3 keeps root-relative links in frozen archive and Changie fragments out of scope', (t) => {
  const root = fixture({
    'UPGRADE.md': '# upgrade\n',
    'CHANGELOG.md': '[upgrade](./UPGRADE.md)\n',
    'docs/changelog/archive/1.0.0.md': '[upgrade](./UPGRADE.md)\n',
    '.changes/1.6.74.md': '## [1.6.74] - 2026-12-17\n[upgrade](./UPGRADE.md)\n',
    '.changes/header.tpl.md': '规则见 [readme](./docs/changelog/README.md)\n',
  });
  t.after(() => rmSync(root, { recursive: true, force: true }));

  const result = run(root, 'check-broken-links.sh');
  assert.equal(result.status, 0, result.stdout + result.stderr);

  // 反向验证：根 CHANGELOG.md 的断链仍必须被拦截，豁免不能扩大成「整个目录不管」。
  writeFileSync(join(root, 'CHANGELOG.md'), '[upgrade](./MISSING.md)\n');
  execFileSync('git', ['add', 'CHANGELOG.md'], { cwd: root });
  const broken = run(root, 'check-broken-links.sh');
  assert.equal(broken.status, 1, broken.stdout + broken.stderr);
  assert.match(broken.stdout, /CHANGELOG\.md/);
});

test('C.4 accepts an evidence anchor after a release claim', (t) => {
  const root = fixture({
    'docs/delivery/report.md': '## Result\n全部通过\ncontext\n证据日期：2026-09-05\n',
  });
  t.after(() => rmSync(root, { recursive: true, force: true }));

  const result = run(root, 'check-release-claims.sh');
  assert.equal(result.status, 0, result.stdout + result.stderr);
});

// ---------------------------------------------------------------------------
// Gate C.4b — 已交付能力的验收真值一致性（r87）
//
// 2026-12-14 审计发现：QA-0303（值班确认回执）代码已合并 main（权限码
// on_call:acknowledge 在 catalog.go，迁移 20261213_* 在），但客户验收清单
// customer-acceptance.md 仍写"尚未实现/未关闭"，直接误导商业验收签字。
// 真值来源是代码锚点本身，不是文档自述；清单腐烂或文档漂移都必须 FAIL。
// ---------------------------------------------------------------------------

const ACCEPTANCE_TRUTH = 'QA-TEST|itsm-backend/internal/authz/catalog.go|on_call:acknowledge\n';
const ACCEPTANCE_ANCHOR = 'package authz\n// on_call:acknowledge\n';

test('C.4b blocks a delivered capability still marked not-implemented in acceptance', (t) => {
  const root = fixture({
    'scripts/docs-gate/delivered-capabilities.txt': ACCEPTANCE_TRUTH,
    'itsm-backend/internal/authz/catalog.go': ACCEPTANCE_ANCHOR,
    'docs/quality/customer-acceptance.md': '| 判据 | 未满足 | QA-TEST 尚未实现 |\n',
  });
  t.after(() => rmSync(root, { recursive: true, force: true }));

  const result = run(root, 'check-release-claims.sh');
  assert.equal(result.status, 1, result.stdout + result.stderr);
  assert.match(result.stdout, /QA-TEST.*marked not-implemented/);
});

test('C.4b passes once the acceptance doc reflects the delivered state', (t) => {
  const root = fixture({
    'scripts/docs-gate/delivered-capabilities.txt': ACCEPTANCE_TRUTH,
    'itsm-backend/internal/authz/catalog.go': ACCEPTANCE_ANCHOR,
    'docs/quality/customer-acceptance.md':
      '| 判据 | 通过 | QA-TEST 已实现并合并 main（commit 9ee209fb6） |\n',
  });
  t.after(() => rmSync(root, { recursive: true, force: true }));

  const result = run(root, 'check-release-claims.sh');
  assert.equal(result.status, 0, result.stdout + result.stderr);
});

test('C.4b fails closed when a delivered-capability anchor no longer exists', (t) => {
  const root = fixture({
    'scripts/docs-gate/delivered-capabilities.txt':
      'QA-GHOST|itsm-backend/internal/authz/missing.go|some_symbol\n',
    'docs/quality/customer-acceptance.md': '| 判据 | 通过 | 无 |\n',
  });
  t.after(() => rmSync(root, { recursive: true, force: true }));

  const result = run(root, 'check-release-claims.sh');
  assert.equal(result.status, 1, result.stdout + result.stderr);
  assert.match(result.stdout, /QA-GHOST.*anchor missing/);
});

// r88: C.4b 第 4 列显式登记待扫文档——同一个 QA-ID 可能在多份商业状态文档中
// 被标未实现；守卫必须扫描清单声明的每一份文档，而不是只盯 customer-acceptance.md。
const ACCEPTANCE_TRUTH_MULTIDOC =
  'QA-TEST|itsm-backend/internal/authz/catalog.go|on_call:acknowledge|docs/quality/customer-acceptance.md,docs/quality/commercial-readiness.md\n';

test('C.4b scans every document declared in the 4th column (readiness drift caught)', (t) => {
  const root = fixture({
    'scripts/docs-gate/delivered-capabilities.txt': ACCEPTANCE_TRUTH_MULTIDOC,
    'itsm-backend/internal/authz/catalog.go': ACCEPTANCE_ANCHOR,
    'docs/quality/customer-acceptance.md': '| 判据 | 通过 | QA-TEST 已实现 |\n',
    'docs/quality/commercial-readiness.md': '| QA-TEST | P0 | 未实现 | 值班确认闭环 |\n',
  });
  t.after(() => rmSync(root, { recursive: true, force: true }));

  const result = run(root, 'check-release-claims.sh');
  assert.equal(result.status, 1, result.stdout + result.stderr);
  assert.match(result.stdout, /commercial-readiness\.md:1 :: QA-TEST marked not-implemented/);
});

test('C.4b multi-doc scan passes when all declared docs reflect delivered state', (t) => {
  const root = fixture({
    'scripts/docs-gate/delivered-capabilities.txt': ACCEPTANCE_TRUTH_MULTIDOC,
    'itsm-backend/internal/authz/catalog.go': ACCEPTANCE_ANCHOR,
    'docs/quality/customer-acceptance.md': '| 判据 | 通过 | QA-TEST 已实现 |\n',
    'docs/quality/commercial-readiness.md': '| QA-TEST | P0 | 已实现 | 已合入 main |\n',
  });
  t.after(() => rmSync(root, { recursive: true, force: true }));

  const result = run(root, 'check-release-claims.sh');
  assert.equal(result.status, 0, result.stdout + result.stderr);
});

test('C.4b fails closed when a declared scan document is missing', (t) => {
  const root = fixture({
    'scripts/docs-gate/delivered-capabilities.txt':
      'QA-TEST|itsm-backend/internal/authz/catalog.go|on_call:acknowledge|docs/quality/ghost-doc.md\n',
    'itsm-backend/internal/authz/catalog.go': ACCEPTANCE_ANCHOR,
    'docs/quality/customer-acceptance.md': '| 判据 | 通过 | QA-TEST 已实现 |\n',
  });
  t.after(() => rmSync(root, { recursive: true, force: true }));

  const result = run(root, 'check-release-claims.sh');
  assert.equal(result.status, 1, result.stdout + result.stderr);
  assert.match(result.stdout, /ghost-doc\.md: scan doc missing for QA-TEST/);
});

// ---------------------------------------------------------------------------
// Gate C.5 — 文档同步新鲜度守卫
//
// 2026-12-12 实测：守卫用 `date -j -f`（BSD/macOS 专有）解析日期。
// GitHub Actions 的 ubuntu-latest 是 GNU coreutils，`date -j` 直接失败 →
// 旧代码用 `if [ -n "$ts" ]` 包裹判定 → 两项新鲜度检查被**静默跳过**
// （既不 PASS 也不 FAIL）→ 治理文档 91 天未复审而 CI 全绿。
//
// 因此这里的测试必须在**模拟 GNU 环境**下跑，否则在 macOS 上永远是绿的，
// 抓不到这个缺陷。fakeDateBin 造一个只支持 `date -d` 的 date 放进 PATH 首位。
// ---------------------------------------------------------------------------

// 只支持 GNU 语义的 date：`-d` 可用，`-j` 报错（还原 CI 的真实行为）。
function fakeGnuDateBin(root) {
  const bin = join(root, '.fake-gnu-bin');
  mkdirSync(bin, { recursive: true });
  writeFileSync(
    join(bin, 'date'),
    [
      '#!/usr/bin/env bash',
      'if [ "$1" = "-j" ]; then',
      '  echo "date: invalid option -- \'j\'" >&2',
      '  exit 1',
      'fi',
      'if [ "$1" = "-d" ]; then',
      '  d="$2"',
      '  if [[ "$d" =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}$ ]]; then',
      '    /usr/bin/python3 -c "',
      'import datetime,sys',
      'print(int(datetime.datetime.strptime(sys.argv[1], \'%Y-%m-%d\')',
      '.replace(tzinfo=datetime.timezone.utc).timestamp()))" "$d"',
      '    exit $?',
      '  fi',
      '  echo "date: invalid date \'$d\'" >&2',
      '  exit 1',
      'fi',
      'exec /bin/date "$@"',
      '',
    ].join('\n'),
    { mode: 0o755 },
  );
  return bin;
}

// C.5 需要的最小合规仓库：README 不引用任何 make 目标、ROADMAP 新鲜、
// CHANGELOG 有 [Unreleased]、治理文档新鲜、swagger 含核心路径。
//
// 必须有真实 commit：ROADMAP 新鲜度是拿「最近一次提交日期」做基准的，
// 没有 commit 时基准为空 → 该项检查无从执行。
function docSyncFixture({ reviewed, synced, swagger = true }) {
  const files = {
    'README.md': '# root\n',
    'CHANGELOG.md': '## [Unreleased]\n\n## [v1.0.0]\n',
    'ROADMAP.md': `# roadmap\n\nLast synced: ${synced}\n`,
    'docs/documentation-governance.md': `# 治理\n\n> 最后审查：${reviewed}\n`,
  };
  if (swagger) {
    files['itsm-backend/docs/swagger.json'] =
      JSON.stringify({ paths: { '/api/v1/incidents': {}, '/api/v1/problems': {}, '/api/v1/changes': {}, '/api/v1/users': {} } });
  }
  const root = fixture(files);
  execFileSync('git', ['commit', '-q', '-m', 'fixture'], {
    cwd: root,
    env: {
      ...process.env,
      GIT_AUTHOR_NAME: 'fixture',
      GIT_AUTHOR_EMAIL: 'fixture@example.com',
      GIT_COMMITTER_NAME: 'fixture',
      GIT_COMMITTER_EMAIL: 'fixture@example.com',
    },
  });
  return root;
}

function runDocSync(root, extraPath = '') {
  const env = { ...process.env, DOCS_GATE_ROOT: root };
  if (extraPath) {
    env.PATH = `${extraPath}:${process.env.PATH}`;
  }
  return spawnSync('bash', [join(gateDir, 'check-doc-sync.sh'), '--strict'], {
    cwd: root,
    env,
    encoding: 'utf8',
  });
}

test('C.5 blocks a governance document that has not been reviewed in over 90 days', (t) => {
  const root = docSyncFixture({
    reviewed: '2020-01-01',
    synced: '2099-01-01',
  });
  t.after(() => rmSync(root, { recursive: true, force: true }));

  const result = runDocSync(root);
  assert.equal(result.status, 1, result.stdout + result.stderr);
  assert.match(result.stdout, /最后审查.*超过 90 天阈值/);
});

test('C.5 still evaluates date freshness under GNU date (CI environment)', (t) => {
  // 这是 2026-12-12 的真实缺陷：BSD `date -j -f` 在 ubuntu runner 上失败，
  // 旧实现把整段判定静默跳过 → 本该红的用例在 CI 上是绿的。
  const root = docSyncFixture({
    reviewed: '2020-01-01',
    synced: '2099-01-01',
  });
  t.after(() => rmSync(root, { recursive: true, force: true }));

  const bin = fakeGnuDateBin(root);
  const result = runDocSync(root, bin);
  assert.equal(result.status, 1, result.stdout + result.stderr);
  assert.match(result.stdout, /最后审查.*超过 90 天阈值/);
  // 两项新鲜度都必须真的被执行，不能是「没输出所以没检查」
  assert.match(result.stdout, /ROADMAP Last synced/);
});

test('C.5 fails closed when no date implementation can parse the timestamp', (t) => {
  // 守卫自己失效时必须让守卫红，而不是安静地不检查。
  const root = docSyncFixture({
    reviewed: '2020-01-01',
    synced: '2099-01-01',
  });
  t.after(() => rmSync(root, { recursive: true, force: true }));

  // 一个什么都不支持的 date：既不认 -d 也不认 -j
  const bin = join(root, '.fake-dead-bin');
  mkdirSync(bin, { recursive: true });
  writeFileSync(join(bin, 'date'), '#!/usr/bin/env bash\nexit 1\n', { mode: 0o755 });

  const result = runDocSync(root, bin);
  assert.equal(result.status, 1, result.stdout + result.stderr);
  assert.match(result.stdout, /无法解析为时间戳/);
});

test('C.5 fails closed on a governance date that is not in YYYY-MM-DD form', (t) => {
  // 声明写错格式时必须红。旧实现靠 grep 的严格正则兜底（取不到日期就报
  // 「缺少声明」），修复后又加了一道显式格式校验 —— 两条路径都必须 FAIL。
  const root = docSyncFixture({
    reviewed: 'last tuesday',
    synced: '2099-01-01',
  });
  t.after(() => rmSync(root, { recursive: true, force: true }));

  const result = runDocSync(root);
  assert.equal(result.status, 1, result.stdout + result.stderr);
  assert.match(result.stdout, /最后审查/);
});

test('C.5 rejects a malformed Last synced declaration instead of skipping it', (t) => {
  // GNU `date -d` 会把任意字符串解释成相对日期；不校验格式的话，
  // 写错的声明会被静默当成合法日期。修复后的显式格式校验在这里生效。
  const root = docSyncFixture({
    reviewed: new Date().toISOString().slice(0, 10),
    synced: '2099-01-01',
  });
  t.after(() => rmSync(root, { recursive: true, force: true }));

  // 手工改坏 ROADMAP 的声明：grep 仍能取到日期串，但取到的不是合法日期
  writeFileSync(join(root, 'ROADMAP.md'), '# roadmap\n\nLast synced: 2026-13-45\n');
  execFileSync('git', ['add', '.'], { cwd: root });
  execFileSync('git', ['commit', '-q', '-m', 'break roadmap date'], {
    cwd: root,
    env: {
      ...process.env,
      GIT_AUTHOR_NAME: 'fixture',
      GIT_AUTHOR_EMAIL: 'fixture@example.com',
      GIT_COMMITTER_NAME: 'fixture',
      GIT_COMMITTER_EMAIL: 'fixture@example.com',
    },
  });

  const result = runDocSync(root);
  assert.equal(result.status, 1, result.stdout + result.stderr);
  assert.match(result.stdout, /ROADMAP/);
});

test('C.5 passes when the governance document is fresh', (t) => {
  const root = docSyncFixture({
    reviewed: new Date().toISOString().slice(0, 10),
    synced: '2099-01-01',
  });
  t.after(() => rmSync(root, { recursive: true, force: true }));

  const result = runDocSync(root);
  assert.equal(result.status, 0, result.stdout + result.stderr);
  assert.match(result.stdout, /最后审查.*新鲜度正常/);
});

test('C.5 passes when the governance document is fresh under GNU date', (t) => {
  const root = docSyncFixture({
    reviewed: new Date().toISOString().slice(0, 10),
    synced: '2099-01-01',
  });
  t.after(() => rmSync(root, { recursive: true, force: true }));

  const bin = fakeGnuDateBin(root);
  const result = runDocSync(root, bin);
  assert.equal(result.status, 0, result.stdout + result.stderr);
  assert.match(result.stdout, /最后审查.*新鲜度正常/);
});

test('C.5 blocks a ROADMAP that has fallen out of sync with the latest commit', (t) => {
  const root = docSyncFixture({
    reviewed: new Date().toISOString().slice(0, 10),
    synced: '2020-01-01',
  });
  t.after(() => rmSync(root, { recursive: true, force: true }));

  const bin = fakeGnuDateBin(root);
  const result = runDocSync(root, bin);
  assert.equal(result.status, 1, result.stdout + result.stderr);
  assert.match(result.stdout, /ROADMAP Last synced.*超过 14 天阈值/);
});

// ---------------------------------------------------------------------------
// Gate C.6 — 产品口径漂移守卫
//
// C.6 是"口径不一致 = 构建失败"的守卫。它的价值完全取决于能否真的 FAIL，
// 所以每个断言都成对出现：先证明违规会阻断，再证明合规会放行。
// ---------------------------------------------------------------------------

function runDrift(root, env = {}) {
  return spawnSync('bash', [join(gateDir, 'check-product-drift.sh'), '--strict'], {
    cwd: root,
    env: { ...process.env, DOCS_GATE_ROOT: root, ...env },
    encoding: 'utf8',
  });
}

// 最小合规仓库：一张 README 成熟度表 + 对应能力契约表 + 一个已接线域包
function driftFixture(extra = {}) {
  return fixture({
    'README.md': [
      '# readme',
      '',
      '## 能力与成熟度',
      '',
      '| 能力域 | 状态 | 说明 |',
      '|:---|:---:|:---|',
      '| 工单与事件 | 可用 | ok |',
      '| 变更管理 | 预览 | ok |',
      '',
      '## 快速开始',
      '',
    ].join('\n'),
    'docs/product/itsm-commercial-capability-contract.md': [
      '# contract',
      '',
      '| 能力域 | 当前成熟度 | 已有业务证据 | 商业化缺口 |',
      '|---|---|---|---|',
      '| 工单/事件 | GA 候选 | e | g |',
      '| 变更 | Pilot | e | g |',
      '',
    ].join('\n'),
    'itsm-backend/handlers/incident/handler.go': 'package incident\n',
    'itsm-backend/router/router.go':
      'package router\n\nimport _ "itsm-backend/handlers/incident"\n',
    'baseline.txt': 'handlers_dirs=10\nfrontend_pages=10\n',
    'waivers.txt': '# no waivers\n',
    ...extra,
  });
}

function driftEnv(root, overrides = {}) {
  return {
    PRODUCT_DRIFT_BASELINE: join(root, 'baseline.txt'),
    PRODUCT_DRIFT_WAIVERS: join(root, 'waivers.txt'),
    PRODUCT_DRIFT_TODAY: '2026-09-22',
    ...overrides,
  };
}

test('C.6.1 blocks a README/contract maturity conflict', (t) => {
  // README 说"可用"，能力契约说"Pilot" —— 二者不可能同时为真
  const root = driftFixture({
    'README.md': [
      '## 能力与成熟度',
      '',
      '| 能力域 | 状态 | 说明 |',
      '|:---|:---:|:---|',
      '| 工单与事件 | 可用 | ok |',
      '| 变更管理 | 可用 | ok |',
      '',
      '## 快速开始',
      '',
    ].join('\n'),
  });
  t.after(() => rmSync(root, { recursive: true, force: true }));

  const result = runDrift(root, driftEnv(root));
  assert.equal(result.status, 1, result.stdout + result.stderr);
  assert.match(result.stdout, /口径冲突/);
  assert.match(result.stdout, /变更管理/);
});

test('C.6.1 blocks a contract domain missing from the README table', (t) => {
  const root = driftFixture({
    'README.md': [
      '## 能力与成熟度',
      '',
      '| 能力域 | 状态 | 说明 |',
      '|:---|:---:|:---|',
      '| 工单与事件 | 可用 | ok |',
      '',
      '## 快速开始',
      '',
    ].join('\n'),
  });
  t.after(() => rmSync(root, { recursive: true, force: true }));

  const result = runDrift(root, driftEnv(root));
  assert.equal(result.status, 1, result.stdout + result.stderr);
  assert.match(result.stdout, /对外承诺漏报/);
  assert.match(result.stdout, /变更/);
});

test('C.6.1 lets a registered waiver absorb the known conflict', (t) => {
  const root = driftFixture({
    'README.md': [
      '## 能力与成熟度',
      '',
      '| 能力域 | 状态 | 说明 |',
      '|:---|:---:|:---|',
      '| 工单与事件 | 可用 | ok |',
      '| 变更管理 | 可用 | ok |',
      '',
      '## 快速开始',
      '',
    ].join('\n'),
    'waivers.txt': 'C.6.1|变更管理|owner|2099-01-01|pending product decision\n',
  });
  t.after(() => rmSync(root, { recursive: true, force: true }));

  const result = runDrift(root, driftEnv(root));
  assert.equal(result.status, 0, result.stdout + result.stderr);
  assert.match(result.stdout, /WAIVED: C\.6\.1\/变更管理/);
});

test('C.6.1 re-blocks once a waiver expires', (t) => {
  const root = driftFixture({
    'README.md': [
      '## 能力与成熟度',
      '',
      '| 能力域 | 状态 | 说明 |',
      '|:---|:---:|:---|',
      '| 工单与事件 | 可用 | ok |',
      '| 变更管理 | 可用 | ok |',
      '',
      '## 快速开始',
      '',
    ].join('\n'),
    'waivers.txt': 'C.6.1|变更管理|owner|2020-01-01|expired\n',
  });
  t.after(() => rmSync(root, { recursive: true, force: true }));

  const result = runDrift(root, driftEnv(root));
  assert.equal(result.status, 1, result.stdout + result.stderr);
  assert.match(result.stdout, /豁免已过期/);
});

test('C.6.2 blocks a ghost domain in the AGENTS.md list', (t) => {
  const root = driftFixture({
    'AGENTS.md': '- **handlers/<domain>/** Existing domains: incident, cab.\n',
  });
  t.after(() => rmSync(root, { recursive: true, force: true }));

  const result = runDrift(root, driftEnv(root));
  assert.equal(result.status, 1, result.stdout + result.stderr);
  assert.match(result.stdout, /cab/);
  assert.match(result.stdout, /不存在于/);
});

test('C.6.3 blocks a handler package no production code imports', (t) => {
  const root = driftFixture({
    'itsm-backend/handlers/orphan/handler.go': 'package orphan\n',
  });
  t.after(() => rmSync(root, { recursive: true, force: true }));

  const result = runDrift(root, driftEnv(root));
  assert.equal(result.status, 1, result.stdout + result.stderr);
  assert.match(result.stdout, /零路由域包 handlers\/orphan/);
  // 已接线的 incident 不应被误判
  assert.doesNotMatch(result.stdout, /零路由域包 handlers\/incident/);
});

test('C.6.3 rejects a handler imported only by tests', (t) => {
  const root = driftFixture({
    'itsm-backend/handlers/orphan/handler.go': 'package orphan\n',
    'itsm-backend/router/orphan_test.go':
      'package router\n\nimport _ "itsm-backend/handlers/orphan"\n',
  });
  t.after(() => rmSync(root, { recursive: true, force: true }));

  const result = runDrift(root, driftEnv(root));
  assert.equal(result.status, 1, result.stdout + result.stderr);
  assert.match(result.stdout, /零路由域包 handlers\/orphan/);
});

test('C.6.3 blocks an empty handler directory', (t) => {
  const root = driftFixture({
    'itsm-backend/handlers/ghost/.keep': '',
  });
  t.after(() => rmSync(root, { recursive: true, force: true }));

  const result = runDrift(root, driftEnv(root));
  assert.equal(result.status, 1, result.stdout + result.stderr);
  assert.match(result.stdout, /空域包 handlers\/ghost/);
});

test('C.6.4 blocks surface growth past the ratchet baseline', (t) => {
  const root = driftFixture({
    'baseline.txt': 'handlers_dirs=0\n',
  });
  t.after(() => rmSync(root, { recursive: true, force: true }));

  const result = runDrift(root, driftEnv(root));
  assert.equal(result.status, 1, result.stdout + result.stderr);
  assert.match(result.stdout, /表面增长：handlers_dirs/);
});

test('C.6.4 passes when the surface shrinks below baseline', (t) => {
  const root = driftFixture({
    'baseline.txt': 'handlers_dirs=99\n',
  });
  t.after(() => rmSync(root, { recursive: true, force: true }));

  const result = runDrift(root, driftEnv(root));
  assert.equal(result.status, 0, result.stdout + result.stderr);
  assert.match(result.stdout, /已下降/);
});

test('C.6.5 blocks an undisclosed frontend coverage scope', (t) => {
  const root = driftFixture({
    'itsm-frontend/jest.config.js': [
      'module.exports = {',
      "  collectCoverageFrom: ['src/lib/**/*.{ts,tsx}'],",
      '};',
      '',
    ].join('\n'),
    'ROADMAP.md': '## 📊 Key Metrics\n\n| Metric | v2.0 target |\n|:---|---:|\n| Frontend coverage | 60% |\n',
  });
  t.after(() => rmSync(root, { recursive: true, force: true }));

  const result = runDrift(root, driftEnv(root));
  assert.equal(result.status, 1, result.stdout + result.stderr);
  assert.match(result.stdout, /未披露该口径/);
});

test('C.6.5 passes once the scope is disclosed', (t) => {
  const root = driftFixture({
    'itsm-frontend/jest.config.js': [
      'module.exports = {',
      "  collectCoverageFrom: ['src/lib/**/*.{ts,tsx}'],",
      '};',
      '',
    ].join('\n'),
    'ROADMAP.md':
      '## 📊 Key Metrics\n\n仅统计 `src/lib/**`，不代表产品覆盖率。\n\n| Metric | v2.0 target |\n|:---|---:|\n',
  });
  t.after(() => rmSync(root, { recursive: true, force: true }));

  const result = runDrift(root, driftEnv(root));
  assert.equal(result.status, 0, result.stdout + result.stderr);
  // 2026-10-17 双口径改造后，pass 文案区分为「门槛口径 / 产品口径」两条，
  // 单口径场景命中前者。
  assert.match(result.stdout, /已披露门槛口径/);
});

// 双口径：package.json 一旦提供 test:coverage:product，ROADMAP 就必须同时披露 src/**，
// 否则只报 src/lib 的 80% 会把「产品覆盖率」误报成整体覆盖率。
test('C.6.5 blocks a product-scope script without src/** disclosure', (t) => {
  const root = driftFixture({
    'itsm-frontend/jest.config.js': [
      'module.exports = {',
      "  collectCoverageFrom: ['src/lib/**/*.{ts,tsx}'],",
      '};',
      '',
    ].join('\n'),
    'itsm-frontend/package.json':
      '{\n  "scripts": {\n    "test:coverage:product": "jest --coverage"\n  }\n}\n',
    'ROADMAP.md':
      '## 📊 Key Metrics\n\n仅统计 `src/lib/**`，不代表产品覆盖率。\n\n| Metric | v2.0 target |\n|:---|---:|\n',
  });
  t.after(() => rmSync(root, { recursive: true, force: true }));

  const result = runDrift(root, driftEnv(root));
  assert.equal(result.status, 1, result.stdout + result.stderr);
  assert.match(result.stdout, /未披露 src\/\*\* 产品口径/);
});

test('C.6.5 passes when both scopes are disclosed', (t) => {
  const root = driftFixture({
    'itsm-frontend/jest.config.js': [
      'module.exports = {',
      "  collectCoverageFrom: ['src/lib/**/*.{ts,tsx}'],",
      '};',
      '',
    ].join('\n'),
    'itsm-frontend/package.json':
      '{\n  "scripts": {\n    "test:coverage:product": "jest --coverage"\n  }\n}\n',
    'ROADMAP.md': [
      '## 📊 Key Metrics',
      '',
      '| Metric | v2.0 target |',
      '|:---|---:|',
      '| Frontend coverage（门槛口径 `src/lib/**`） | ≥80% |',
      '| Frontend coverage（产品口径 `src/**`） | 30% |',
      '',
    ].join('\n'),
  });
  t.after(() => rmSync(root, { recursive: true, force: true }));

  const result = runDrift(root, driftEnv(root));
  assert.equal(result.status, 0, result.stdout + result.stderr);
  assert.match(result.stdout, /同时披露产品口径/);
});

// ---------------------------------------------------------------------------
// C.10 — README 双语事实一致性守卫自测
//
// 守卫若无自测覆盖就是「假绿许可」：脚本存在但判别力无人验证，坏了也不会红。
// 本组用例用 fixture 注入三类漂移，逐一断言守卫能抓到；再断言干净仓库不误报。
// ---------------------------------------------------------------------------

function readmeFixture(overrides = {}) {
  const files = {
    'itsm-backend/go.mod': 'module itsm-backend\n\ngo 1.26.12\n',
    'itsm-frontend/package.json': [
      '{',
      '  "dependencies": {',
      '    "next": "^15.5.28",',
      '    "react": "^19.2.8"',
      '  },',
      '  "devDependencies": {',
      '    "typescript": "6.0.3",',
      '    "antd": "^6.2.2"',
      '  }',
      '}',
      '',
    ].join('\n'),
    'README.md': [
      '# ITSM',
      '',
      '| 层 | 技术 |',
      '|:---|:---|',
      '| 后端 | Go 1.26.12、Gin |',
      '| 前端 | Next.js 15.5、React 19、TypeScript 6、Ant Design 6 |',
      '',
      '![仪表盘](docs/images/01-dashboard.png)',
      '',
      '| 能力域 | 状态 | 说明 |',
      '|:---|:---|:---|',
      '| 工单与事件 | 可用 | 状态流转 |',
      '| 报表与运营 | 可用 | 看板 |',
      '',
    ].join('\n'),
    'README.en.md': [
      '# ITSM',
      '',
      '| Layer | Tech |',
      '|:---|:---|',
      '| Backend | Go 1.26.12, Gin |',
      '| Frontend | Next.js 15.5, React 19, TypeScript 6, Ant Design 6 |',
      '',
      '![Dashboard](docs/images/01-dashboard.png)',
      '',
      '| Capability | Status | Description |',
      '|:---|:---|:---|',
      '| Tickets & Incidents | Available | Transitions |',
      '| Reporting & Operations | Available | Dashboards |',
      '',
    ].join('\n'),
    'docs/images/01-dashboard.png': 'png',
  };
  return { ...files, ...overrides };
}

test('C.10 passes on a consistent README pair', (t) => {
  const root = fixture(readmeFixture());
  t.after(() => rmSync(root, { recursive: true, force: true }));

  const result = run(root, 'check-readme-consistency.sh');
  assert.equal(result.status, 0, result.stdout + result.stderr);
  assert.match(result.stdout, /PASS: README 双语事实一致性检查通过/);
});

test('C.10 blocks a Go version that drifted from go.mod', (t) => {
  const files = readmeFixture();
  files['README.md'] = files['README.md'].replace('Go 1.26.12', 'Go 1.25.13');
  const root = fixture(files);
  t.after(() => rmSync(root, { recursive: true, force: true }));

  const result = run(root, 'check-readme-consistency.sh');
  assert.equal(result.status, 1);
  assert.match(result.stdout, /Go 版本与真相源不一致/);
});

test('C.10 blocks a README image reference that does not exist', (t) => {
  const files = readmeFixture();
  files['README.en.md'] = files['README.en.md'].replace(
    'docs/images/01-dashboard.png',
    'docs/images/99-missing.png'
  );
  const root = fixture(files);
  t.after(() => rmSync(root, { recursive: true, force: true }));

  const result = run(root, 'check-readme-consistency.sh');
  assert.equal(result.status, 1);
  assert.match(result.stdout, /不存在的图片|失效本地链接/);
});

test('C.10 blocks a broken local README link', (t) => {
  const files = readmeFixture();
  files['README.md'] += '\n[快速开始](./docs/quickstart-missing.md)\n';
  const root = fixture(files);
  t.after(() => rmSync(root, { recursive: true, force: true }));

  const result = run(root, 'check-readme-consistency.sh');
  assert.equal(result.status, 1);
  assert.match(result.stdout, /失效本地链接/);
});

test('C.10 blocks mismatched Chinese and English capability row counts', (t) => {
  const files = readmeFixture();
  files['README.en.md'] = files['README.en.md'].replace(
    '| Reporting & Operations | Available | Dashboards |',
    ''
  );
  const root = fixture(files);
  t.after(() => rmSync(root, { recursive: true, force: true }));

  const result = run(root, 'check-readme-consistency.sh');
  assert.equal(result.status, 1);
  assert.match(result.stdout, /中英文能力表条目数不一致/);
});

test('C.10 fails closed when the version source of truth cannot be read', (t) => {
  const files = readmeFixture();
  delete files['itsm-backend/go.mod'];
  const root = fixture(files);
  t.after(() => rmSync(root, { recursive: true, force: true }));

  const result = run(root, 'check-readme-consistency.sh');
  assert.equal(result.status, 1);
  assert.match(result.stdout, /go\.mod 版本真相源读取失败/);
});
