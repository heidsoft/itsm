'use strict';

/**
 * e2e-layer-run.js / e2e-layers.json / playwright.layer.config.ts 的守卫测试。
 *
 * 防假绿目标：
 *   1. 分级清单必须与磁盘文件集双向一致（新增 spec 忘登记 → 红）；
 *   2. 三层调度数钉死 13 / 48 / 76，层级链 l1 ⊆ l2 ⊆ l3；
 *   3. 「预期未执行」必须 BLOCKED（退出码 2），绝不 PASS；
 *   4. skip/fixme 不计 PASS；flaky（retries>0 的产物）按失败处理；
 *   5. 脚本自身契约：require.main 判定（CommonJS 假绿坑）、禁 `|| true`、
 *      layer 配置 retries=0（禁止自动重试掩盖不稳定）。
 */

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');
const { spawnSync } = require('node:child_process');

const root = path.resolve(__dirname, '..', '..');
const runner = require(path.join(root, 'scripts', 'e2e-layer-run.js'));

const INVENTORY_MD = path.join(root, 'docs', 'testing', 'e2e-suite-inventory.md');
const LAYERS_JSON = path.join(root, 'scripts', 'e2e-layers.json');
const RUNNER = path.join(root, 'scripts', 'e2e-layer-run.js');
const LAYER_CFG = path.join(root, 'itsm-frontend', 'playwright.layer.config.ts');

/**
 * 构造一份最小 playwright JSON 报告 —— 必须贴真实结构。
 *
 * 真实结构（2026-12-18 CI l1-ci-results.json，87 tests 实测）：
 *   suites → suites → specs:[{file, title, tests:[{status,...}]}]
 *   file/title 在 **spec 层**，test 层没有这两个字段。
 * 首版 fixture 把 file/title 挂在 test 层（与 runner 首版 bug 同构），
 * 11 例全绿却没拦住 87 个真实执行被误判 BLOCKED —— fixture 贴错结构
 * 等于给 bug 发通行证。任何改动必须先对照真实报告核结构。
 *
 * @param tests [{file, title, status}] — file 为相对 tests/e2e 的路径
 */
function makeReport(tests) {
  // 按 file 分组到 specs（真实报告里一个 spec = 一个测试标题）。
  const byFile = new Map();
  for (const t of tests) {
    if (!byFile.has(t.file)) byFile.set(t.file, []);
    byFile.get(t.file).push(t);
  }
  const specs = [...byFile.entries()].map(([file, ts]) => ({
    file,
    title: ts[0].title || 'example',
    tests: ts.map((t) => ({ status: t.status, results: [] })),
  }));
  return {
    suites: [
      {
        title: 'tests/e2e',
        suites: [{ title: '', specs }],
      },
    ],
  };
}

const L1 = ['a.spec.ts', 'b.spec.ts'];
const L2 = ['a.spec.ts', 'b.spec.ts', 'c.spec.ts'];

test('分级清单与磁盘双向一致且计数 9/29/28/10', () => {
  const v = runner.loadValidatedSpecs();
  assert.equal(v.total, 76);
  assert.equal(v.byLevel.Smoke.length, 9);
  assert.equal(v.byLevel.Critical.length, 29);
  assert.equal(v.byLevel.Security.length, 10);
  assert.equal(v.byLevel.Regression.length, 28);
});

test('三层调度数 13/48/76 且 l1 ⊆ l2 ⊆ l3', () => {
  const v = runner.loadValidatedSpecs();
  const l1 = runner.computeLayerSets(v, 'l1').scheduled;
  const l2 = runner.computeLayerSets(v, 'l2').scheduled;
  const l3 = runner.computeLayerSets(v, 'l3').scheduled;
  assert.equal(l1.length, 13, 'L1 = Smoke 9 + 高风险安全 4');
  assert.ok(l2.includes('change-assessment.spec.ts'));
  assert.equal(l2.length, 48, 'L2 = Smoke+Critical+Security');
  assert.equal(l3.length, 76, 'L3 = 全量');
  const s1 = new Set(l1);
  const s2 = new Set(l2);
  const s3 = new Set(l3);
  for (const f of l1) assert.ok(s2.has(f), `l1 ⊄ l2: ${f}`);
  for (const f of l2) assert.ok(s3.has(f), `l2 ⊄ l3: ${f}`);
});

test('L1 高风险安全子集全是 Security 级且含租户隔离两条', () => {
  const raw = JSON.parse(fs.readFileSync(LAYERS_JSON, 'utf8'));
  const extra = raw.layers.l1_extra_security;
  assert.equal(extra.length, 4);
  for (const f of extra) assert.equal(raw.specs[f], 'Security', f);
  assert.ok(extra.includes('multi-tenant/tenant-isolation.spec.ts'));
  assert.ok(extra.includes('flows/flow-9-tenant-isolation.spec.ts'));
});

test('与 e2e-suite-inventory.md 交叉校验（PR #330 合并后强制同源）', () => {
  if (!fs.existsSync(INVENTORY_MD)) {
    // 分级表由 PR #330 引入；未合并时本断言降级为显式记录（不伪装成已校验）。
    console.log(
      '  NOTE: docs/testing/e2e-suite-inventory.md 不存在（PR #330 未合并），交叉校验未执行'
    );
    return;
  }
  const md = fs.readFileSync(INVENTORY_MD, 'utf8');
  const rowRe = /^\|\s*`([^`]+\.spec\.ts)`\s*\|\s*(Smoke|Critical|Security|Regression)\s*\|/gm;
  const fromMd = {};
  for (const m of md.matchAll(rowRe)) fromMd[m[1]] = m[2];
  const raw = JSON.parse(fs.readFileSync(LAYERS_JSON, 'utf8'));
  assert.deepEqual(
    Object.keys(fromMd).sort(),
    Object.keys(raw.specs).sort(),
    '分级表文件集与 e2e-layers.json 不一致'
  );
  for (const [f, lv] of Object.entries(fromMd)) {
    assert.equal(raw.specs[f], lv, `分级不一致: ${f}`);
  }
});

test('全部通过 → PASS (exit 0)', () => {
  const rep = makeReport(L1.map((f) => ({ file: `tests/e2e/${f}`, status: 'expected' })));
  const res = runner.validateReport(rep, L1);
  assert.equal(res.exitCode, runner.EXIT.PASS);
  assert.equal(res.verdict, 'PASS');
  assert.equal(res.counts.passed, 2);
  assert.equal(res.counts.notExecuted, 0);
});

test('预期 spec 零测试 → BLOCKED (exit 2) 且点名', () => {
  const rep = makeReport([{ file: 'tests/e2e/a.spec.ts', status: 'expected' }]);
  const res = runner.validateReport(rep, L1);
  assert.equal(res.exitCode, runner.EXIT.BLOCKED);
  assert.equal(res.verdict, 'BLOCKED');
  assert.deepEqual(res.notExecuted, ['b.spec.ts']);
  assert.equal(res.counts.executed, 1);
  assert.equal(res.counts.notExecuted, 1);
});

test('失败测试 → FAIL (exit 1)', () => {
  const rep = makeReport([
    { file: 'tests/e2e/a.spec.ts', status: 'expected' },
    { file: 'tests/e2e/b.spec.ts', status: 'unexpected' },
    { file: 'tests/e2e/b.spec.ts', status: 'expected' },
  ]);
  const res = runner.validateReport(rep, L2.slice(0, 2)); // L1 set
  assert.equal(res.exitCode, runner.EXIT.FAIL);
  assert.equal(res.verdict, 'FAIL');
  assert.equal(res.counts.failed, 1);
  assert.equal(res.counts.passed, 2);
  assert.equal(res.failedDetail[0].spec, 'b.spec.ts');
});

test('skip/fixme 计 skipped 不计 PASS；flaky 按失败', () => {
  const repSkipped = makeReport([
    { file: 'tests/e2e/a.spec.ts', status: 'expected' },
    { file: 'tests/e2e/b.spec.ts', status: 'skipped' },
  ]);
  const res1 = runner.validateReport(repSkipped, L1);
  assert.equal(res1.verdict, 'PASS');
  assert.equal(res1.counts.passed, 1);
  assert.equal(res1.counts.skipped, 1);

  const repFlaky = makeReport([
    { file: 'tests/e2e/a.spec.ts', status: 'flaky' },
    { file: 'tests/e2e/b.spec.ts', status: 'expected' },
  ]);
  const res2 = runner.validateReport(repFlaky, L1);
  assert.equal(res2.verdict, 'FAIL', 'flaky 必须按失败（retries=0 纪律）');
  assert.equal(res2.counts.failed, 1);
});

test('报告五元组：未调度数 = 76 - 调度数', () => {
  const rep = makeReport(L1.map((f) => ({ file: `tests/e2e/${f}`, status: 'expected' })));
  const res = runner.validateReport(rep, L1);
  assert.equal(res.counts.inventoryTotal, 76);
  assert.equal(res.counts.scheduled, 2);
  assert.equal(res.counts.notScheduled, 74);
});

test('CLI 契约：--list 正常退出；未知 layer 退出码 3', () => {
  const list = spawnSync('node', [RUNNER, '--layer=l1', '--list'], { encoding: 'utf8' });
  assert.equal(list.status, 0, list.stderr);
  assert.match(list.stdout, /l1: 13\/76/);

  const bad = spawnSync('node', [RUNNER, '--layer=l9'], { encoding: 'utf8' });
  assert.equal(bad.status, 3, '未知 layer 必须 fail-closed 退出 3');
  assert.match(bad.stderr, /未知 --layer/);
});

test('脚本契约：require.main 判定、禁 || true；layer 配置 retries=0', () => {
  const src = fs.readFileSync(RUNNER, 'utf8');
  assert.match(src, /require\.main === module/, '必须用 require.main === module 判定入口');
  assert.doesNotMatch(
    src,
    /if \(module\.exports\)/,
    'CommonJS 模块永远有 module.exports——该写法会让 main 永不执行（假绿坑）'
  );
  const checkLines = src
    .split('\n')
    .filter((l) => /existsSync|status ===|\.tests\.length/.test(l) && /\|\|\s*true/.test(l));
  assert.equal(checkLines.length, 0, `检查行不得 || true: ${checkLines}`);

  const cfg = fs.readFileSync(LAYER_CFG, 'utf8');
  assert.match(cfg, /retries:\s*0/, '分层配置必须 retries=0（禁止自动重试）');
});

// ── CI 事故回归（2026-12-18 PR #331 L1 首跑）─────────────────────────────

test('回归：spec 层 file/title 结构必须被识别（否则执行被误判 BLOCKED）', () => {
  // 事故：flattenTests 读 test 层 t.file（恒 undefined）→ CI 实跑 87 tests
  // 全部归 notExecuted → verdict BLOCKED、executed=0。
  // 本用例用真实结构（file 在 spec 层）断言 executed 正确聚合。
  const rep = makeReport([
    { file: 'tests/e2e/a.spec.ts', title: 'login works', status: 'expected' },
    { file: 'tests/e2e/a.spec.ts', title: 'logout works', status: 'expected' },
    { file: 'tests/e2e/b.spec.ts', title: 'flow works', status: 'unexpected' },
  ]);
  // 显式按真实结构断言：file 只能出现在 spec 层，test 层无 file 字段。
  const spec = rep.suites[0].suites[0].specs[0];
  assert.equal(spec.file, 'tests/e2e/a.spec.ts');
  assert.ok(!('file' in spec.tests[0]), 'test 层不得有 file 字段（贴真实报告）');

  const res = runner.validateReport(rep, L1);
  assert.equal(res.counts.executed, 2, 'spec 层 file 必须被展平识别');
  assert.equal(res.counts.passed, 2);
  assert.equal(res.counts.failed, 1);
  assert.deepEqual(res.notExecuted, [], '有真实执行时不得判 BLOCKED');
  assert.equal(res.verdict, 'FAIL'); // 失败优先于空
});

test('回归：file 缺失（结构再次读错）必须 BLOCKED 而非静默 PASS', () => {
  // 若 flattenTests 再退回读 test 层，file 全 undefined → 全部 notExecuted
  // → 必须 exit 2 点名，绝不允许变成 PASS。
  const rep = {
    suites: [
      {
        suites: [{ tests: [{ status: 'expected' }, { status: 'expected' }] }],
      },
    ],
  };
  const res = runner.validateReport(rep, L1);
  assert.equal(res.exitCode, runner.EXIT.BLOCKED);
  assert.deepEqual(res.notExecuted, L1);
  assert.equal(res.counts.executed, 0);
});

test('回归：specArg 加 testDir 前缀且转义，不跨目录命中', () => {
  const a = runner.specArg('security.spec.ts');
  const b = runner.specArg('dashboard.spec.ts');
  assert.equal(a, 'tests/e2e/security\\.spec\\.ts');
  assert.equal(b, 'tests/e2e/dashboard\\.spec\\.ts');
  // 前缀后不再对裸路径做子串包含 → 不会命中 roles/security.spec.ts。
  assert.ok(!a.includes('roles/'));
  assert.ok(!a.includes('^(?:'));
  // 元字符转义：点号必须按字面匹配，不得吞掉任意字符。
  const re = new RegExp(a);
  assert.ok(re.test('tests/e2e/security.spec.ts'), '转义后仍匹配原路径');
  assert.ok(!re.test('tests/e2e/securityXspecXts'), '未转义的点号会误吞任意字符');
  assert.ok(!re.test('tests/e2e/roles/security.spec.ts'), '不得跨目录匹配');
  const reDash = new RegExp(runner.specArg('dashboard.spec.ts'));
  assert.ok(!reDash.test('tests/e2e/golden/dashboard.spec.ts'), '不得命中 golden/ 同名');
  assert.ok(reDash.test('tests/e2e/dashboard.spec.ts'));
});
