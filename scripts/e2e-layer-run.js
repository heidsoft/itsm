'use strict';

/**
 * e2e-layer-run.js — E2E 三层执行体系（L1/L2/L3）的调度器与质量报告生成器。
 *
 * 三层定义（真相源 scripts/e2e-layers.json，与磁盘文件集、
 * docs/testing/e2e-suite-inventory.md 三方交叉校验）：
 *   L1 PR Smoke  = Smoke(9) + 高风险关键安全(4) = 13
 *   L2 Main Critical = Smoke + Critical + Security = 48
 *   L3 定时全量 = 76
 *
 * 防假绿纪律（任务书）：
 *   - 禁止自动重试掩盖不稳定测试（playwright.layer.config.ts retries=0，
 *     本脚本再断言 flaky>0 时按失败处理）；
 *   - 禁止未执行 / skip / fixme 计入 PASS：PASS 只认 status==='expected'；
 *   - 预期清单 vs 实际执行清单校验：分层内 spec 在报告中零测试 = 未执行
 *     → 退出码 2（BLOCKED），绝不静默通过；
 *   - 报告五元组：总数 / 调度数 / 执行数 / 通过 / 失败 / 跳过 / 未执行
 *     逐层给出。
 *
 * 用法：
 *   node scripts/e2e-layer-run.js --layer=l1 [--base-url=URL] [--isolated]
 *   node scripts/e2e-layer-run.js --layer=l1 --list          # 只列调度清单
 *   node scripts/e2e-layer-run.js --layer=l1 --report-only=<json>  # 只校验报告
 *
 * 退出码：0=PASS  1=FAIL（有失败）  2=BLOCKED（有未执行）  3=设置/报告损坏
 */

const { spawnSync } = require('node:child_process');
const fs = require('node:fs');
const path = require('node:path');

const ROOT = path.resolve(__dirname, '..');
const FRONTEND = path.join(ROOT, 'itsm-frontend');
const E2E_DIR = path.join(FRONTEND, 'tests', 'e2e');
const LAYERS_FILE = path.join(__dirname, 'e2e-layers.json');
const INVENTORY_MD = path.join(ROOT, 'docs', 'testing', 'e2e-suite-inventory.md');

const EXIT = { PASS: 0, FAIL: 1, BLOCKED: 2, SETUP: 3 };

function die(msg) {
  process.stderr.write(`[e2e-layer] FAIL: ${msg}\n`);
  process.exit(EXIT.SETUP);
}

function loadLayers() {
  if (!fs.existsSync(LAYERS_FILE)) die(`缺少 ${LAYERS_FILE}`);
  let raw;
  try {
    raw = JSON.parse(fs.readFileSync(LAYERS_FILE, 'utf8'));
  } catch (e) {
    die(`e2e-layers.json 解析失败: ${e.message}`);
  }
  if (!raw.specs || typeof raw.specs !== 'object') {
    die('e2e-layers.json 缺少 specs 映射');
  }
  return raw;
}

/** 磁盘上的全部 spec（相对 tests/e2e，正斜杠）。 */
function diskSpecs(dir = E2E_DIR, out = []) {
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    const abs = path.join(dir, entry.name);
    if (entry.isDirectory()) diskSpecs(abs, out);
    else if (entry.name.endsWith('.spec.ts')) {
      out.push(path.relative(E2E_DIR, abs).split(path.sep).join('/'));
    }
  }
  return out.sort();
}

/**
 * 校验 e2e-layers.json 与磁盘一致（双向集合相等 + 层级合法 + 计数 9/29/28/10）。
 * 返回 { specs, byLevel }；不一致直接 die（退出码 3）。
 */
function loadValidatedSpecs() {
  const raw = loadLayers();
  const specs = raw.specs;
  const disk = diskSpecs();
  const declared = Object.keys(specs).sort();

  const missingOnDisk = declared.filter((f) => !disk.includes(f));
  const missingInMap = disk.filter((f) => !declared.includes(f));
  if (missingOnDisk.length) {
    die(`e2e-layers.json 声明但磁盘不存在: ${missingOnDisk.join(', ')}`);
  }
  if (missingInMap.length) {
    die(`磁盘存在但 e2e-layers.json 未登记: ${missingInMap.join(', ')}`);
  }

  const levels = ['Smoke', 'Critical', 'Security', 'Regression'];
  const byLevel = Object.fromEntries(levels.map((l) => [l, []]));
  for (const [f, lv] of Object.entries(specs)) {
    if (!levels.includes(lv)) die(`非法分级 ${lv} @ ${f}`);
    byLevel[lv].push(f);
  }
  for (const l of levels) byLevel[l].sort();

  const expect = { Smoke: 9, Critical: 29, Security: 10, Regression: 28 };
  for (const l of levels) {
    if (byLevel[l].length !== expect[l]) {
      die(`分级计数漂移: ${l} 期望 ${expect[l]} 实得 ${byLevel[l].length}`);
    }
  }
  if (declared.length !== 76) die(`总数期望 76 实得 ${declared.length}`);

  return { specs, byLevel, total: declared.length };
}

/** 由分级计算三层调度清单。 */
function computeLayerSets(validated, layer) {
  const { byLevel, total } = validated;
  const raw = loadLayers();
  const extraSec = (raw.layers && raw.layers.l1_extra_security) || [];
  const all = Object.keys(validated.specs).sort();

  let set;
  if (layer === 'l1') {
    const smoke = byLevel.Smoke;
    for (const f of extraSec) {
      if (validated.specs[f] !== 'Security') {
        die(`l1_extra_security 成员不是 Security 级: ${f}`);
      }
    }
    set = [...new Set([...smoke, ...extraSec])].sort();
  } else if (layer === 'l2') {
    set = [...byLevel.Smoke, ...byLevel.Critical, ...byLevel.Security].sort();
  } else if (layer === 'l3') {
    set = all;
  } else {
    die(`未知 --layer=${layer}（应为 l1|l2|l3）`);
  }

  // 层级链：l1 ⊆ l2 ⊆ l3；l2=48；l3=76。
  if (layer !== 'l3') {
    const l3 = new Set(all);
    for (const f of set) if (!l3.has(f)) die(`${layer} 含非全量成员 ${f}`);
  }
  if (layer === 'l1' && set.length !== 9 + extraSec.length) {
    die(`l1 调度数异常: ${set.length}`);
  }
  if (layer === 'l2' && set.length !== 48) {
    die(`l2 调度数期望 48 实得 ${set.length}`);
  }
  if (layer === 'l3' && set.length !== 76) die(`l3 调度数期望 76 实得 ${set.length}`);

  return { scheduled: set, total };
}

/**
 * 展平 playwright JSON 报告的 suites 树 → 测试条目数组。
 *
 * 真实结构（2026-12-18 CI l1-ci-results.json 实测，87 tests）：
 *   suite(file?) → suite(file?) → specs:[{file, title, tests:[{status,...}]}]
 *   —— file/title 在 **spec 层**，test 层只有 status/results/annotations。
 * 首版把 file/title 读在 test 层（t.file 恒 undefined），全部 spec 被判
 * 「未执行」→ 87 个真实执行被报成 BLOCKED（执行数 0）。单测 fixture 当时
 * 按错误结构构造，11 例全绿也没拦住——fixture 必须贴真实报告结构。
 *
 * @param node suite/spec 节点或数组
 * @param out  收集结果（元素带 file/title/status，供 validateReport 聚合）
 * @param inherited 从祖先 suite 继承的 {file, title}
 */
function flattenTests(node, out = [], inherited = {}) {
  if (!node) return out;
  if (Array.isArray(node)) {
    for (const n of node) flattenTests(n, out, inherited);
    return out;
  }
  const ctx = { file: node.file || inherited.file, title: node.title || inherited.title };
  if (Array.isArray(node.specs)) {
    for (const sp of node.specs) {
      const file = sp.file || ctx.file;
      const title = sp.title || ctx.title;
      for (const t of sp.tests || []) {
        out.push({ ...t, file, title });
      }
    }
  }
  if (Array.isArray(node.tests)) {
    // 兼容把 tests 直接挂在 suite 上的形态（旧报告/其它 reporter）。
    for (const t of node.tests) out.push({ ...t, file: ctx.file, title: ctx.title || t.title });
  }
  if (Array.isArray(node.suites)) {
    for (const s of node.suites) flattenTests(s, out, ctx);
  }
  return out;
}

function normFile(f) {
  if (!f) return null;
  const p = f.split(path.sep).join('/');
  const marker = 'tests/e2e/';
  const i = p.lastIndexOf(marker);
  return i >= 0 ? p.slice(i + marker.length) : p;
}

/**
 * 校验一份 playwright JSON 报告 vs 分层调度清单。
 * 返回 { exitCode, verdict, counts, notExecuted, failedDetail, skippedDetail, passedDetail }
 */
function validateReport(reportJson, scheduled) {
  const expected = new Set(scheduled);
  const tests = flattenTests(reportJson && reportJson.suites);

  const bySpec = new Map(); // spec -> {passed, failed, skipped, flaky, tests:[]}
  for (const t of tests) {
    const spec = normFile(t.file);
    if (!spec) continue;
    if (!bySpec.has(spec)) {
      bySpec.set(spec, { passed: 0, failed: 0, skipped: 0, flaky: 0, tests: [] });
    }
    const agg = bySpec.get(spec);
    const st = t.status;
    if (st === 'expected') agg.passed += 1;
    else if (st === 'skipped') agg.skipped += 1;
    else if (st === 'flaky') {
      // retries=0 下 flaky 不应出现；出现即按失败处理（禁止重试掩盖不稳定）。
      agg.flaky += 1;
      agg.failed += 1;
    } else agg.failed += 1; // unexpected / interrupted / 其它
    agg.tests.push({ title: t.title, status: st });
  }

  const notExecuted = [];
  const failedDetail = [];
  const skippedDetail = [];
  let passed = 0;
  let failed = 0;
  let skipped = 0;
  let executed = 0;

  for (const spec of scheduled) {
    const agg = bySpec.get(spec);
    if (!agg || agg.tests.length === 0) {
      notExecuted.push(spec);
      continue;
    }
    executed += 1;
    passed += agg.passed;
    failed += agg.failed;
    skipped += agg.skipped;
    if (agg.failed > 0) {
      failedDetail.push({
        spec,
        tests: agg.tests.filter((x) => x.status !== 'expected' && x.status !== 'skipped'),
      });
    }
    if (agg.skipped > 0) {
      skippedDetail.push({ spec, skipped: agg.skipped });
    }
  }

  const counts = {
    inventoryTotal: 76,
    scheduled: scheduled.length,
    executed,
    passed,
    failed,
    skipped,
    notExecuted: notExecuted.length,
    notScheduled: 76 - scheduled.length,
  };

  let verdict;
  let exitCode;
  if (notExecuted.length > 0) {
    verdict = 'BLOCKED'; // 预期未执行 → 门禁失败（任务书）
    exitCode = EXIT.BLOCKED;
  } else if (failed > 0) {
    verdict = 'FAIL';
    exitCode = EXIT.FAIL;
  } else {
    verdict = 'PASS';
    exitCode = EXIT.PASS;
  }

  return {
    exitCode,
    verdict,
    counts,
    notExecuted,
    failedDetail,
    skippedDetail,
    passed,
  };
}

function renderMarkdown(res, layer, meta) {
  const c = res.counts;
  const lines = [
    `# E2E 分层执行报告 — ${layer.toUpperCase()}`,
    '',
    `- 生成时间: ${meta.generatedAt}`,
    `- git: ${meta.gitCommit || 'n/a'}`,
    `- base URL: ${meta.baseUrl || 'n/a'}`,
    `- 判定: **${res.verdict}**（exit ${res.exitCode}）`,
    '',
    '| 指标 | 数量 |',
    '|---|---:|',
    `| 总数（清单） | ${c.inventoryTotal} |`,
    `| 调度数（本层） | ${c.scheduled} |`,
    `| 执行数 | ${c.executed} |`,
    `| 通过数 | ${c.passed} |`,
    `| 失败数 | ${c.failed} |`,
    `| 跳过数 | ${c.skipped} |`,
    `| 未执行数 | ${c.notExecuted} |`,
    `| 未调度数 | ${c.notScheduled} |`,
    '',
  ];
  if (res.notExecuted.length) {
    lines.push('## 未执行（BLOCKED，不得计入 PASS）', '');
    for (const s of res.notExecuted) lines.push(`- \`${s}\``);
    lines.push('');
  }
  if (res.failedDetail.length) {
    lines.push('## 失败明细', '');
    for (const f of res.failedDetail) {
      lines.push(`- \`${f.spec}\``);
      for (const t of f.tests) lines.push(`  - [${t.status}] ${t.title}`);
    }
    lines.push('');
  }
  if (res.skippedDetail.length) {
    lines.push('## 跳过明细（skip/fixme，不计 PASS）', '');
    for (const s of res.skippedDetail) lines.push(`- \`${s.spec}\`: ${s.skipped}`);
    lines.push('');
  }
  return lines.join('\n');
}

function gitCommit() {
  const r = spawnSync('git', ['rev-parse', 'HEAD'], { cwd: ROOT, encoding: 'utf8' });
  return r.status === 0 ? r.stdout.trim() : null;
}

/**
 * 调度清单条目 → playwright 位置参数。
 *
 * playwright 把位置参数当「对文件路径的正则包含匹配」：裸 `security.spec.ts`
 * 会连带命中 `roles/security.spec.ts`，`dashboard.spec.ts` 会连带命中
 * `golden/dashboard.spec.ts`（2026-12-18 CI 实测：调度 13 却跑了 15 个文件，
 * 多跑的 2 个既污染五元组又加剧登录限流）。加 testDir 前缀后子串包含不再
 * 跨目录命中；正则元字符（主要是 `.`）必须转义，否则 `a.spec.ts` 还能匹配
 * `axspecxts`。spawnSync 不经 shell，反斜杠原样传递。
 */
function specArg(relPath) {
  return ('tests/e2e/' + relPath).replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
}

function parseArgs(argv) {
  const args = { layer: null, list: false, isolated: false, baseUrl: null, reportOnly: null };
  for (const a of argv) {
    if (a.startsWith('--layer=')) args.layer = a.slice('--layer='.length);
    else if (a === '--list') args.list = true;
    else if (a === '--isolated') args.isolated = true;
    else if (a.startsWith('--base-url=')) args.baseUrl = a.slice('--base-url='.length);
    else if (a.startsWith('--report-only=')) args.reportOnly = a.slice('--report-only='.length);
    else die(`未知参数: ${a}`);
  }
  return args;
}

function main() {
  const args = parseArgs(process.argv.slice(2));
  if (!args.layer) die('缺少 --layer=l1|l2|l3');

  const validated = loadValidatedSpecs();
  const { scheduled, total } = computeLayerSets(validated, args.layer);

  if (args.list) {
    process.stdout.write(
      `${args.layer}: ${scheduled.length}/${total}\n` + scheduled.map((f) => `  ${f}`).join('\n') + '\n'
    );
    return;
  }

  const jsonPath =
    args.reportOnly ||
    process.env.E2E_LAYER_JSON ||
    '/tmp/itsm-e2e-layer-results.json';

  if (!args.reportOnly) {
    // 执行模式：跑 playwright，然后用同一套校验逻辑验收。
    const env = { ...process.env };
    if (args.baseUrl) env.PLAYWRIGHT_BASE_URL = args.baseUrl;
    if (args.isolated) {
      if (!args.baseUrl) die('--isolated 必须配合 --base-url（隔离栈地址）');
      env.ITSM_E2E_ISOLATED_STACK = '1';
    }
    env.E2E_LAYER_JSON = jsonPath;
    env.E2E_LAYER_JUNIT =
      process.env.E2E_LAYER_JUNIT || jsonPath.replace(/\.json$/, '.xml');

    const pw = spawnSync(
      'npx',
      ['playwright', 'test', '--config=playwright.layer.config.ts', ...scheduled.map(specArg)],
      { cwd: FRONTEND, stdio: 'inherit', env }
    );
    if (pw.error) die(`无法启动 playwright: ${pw.error.message}`);
    if (!fs.existsSync(jsonPath)) {
      die(`playwright 未产出 JSON 报告（exit=${pw.status}）: ${jsonPath}`);
    }
    // playwright 自身退出码不直接定案：以报告内容的校验结果为准，
    // 但「报告缺失」已上面 fail-closed；exit=2（无测试命中）同样按报告校验。
  }

  let report;
  try {
    report = JSON.parse(fs.readFileSync(jsonPath, 'utf8'));
  } catch (e) {
    die(`JSON 报告不可解析: ${jsonPath}: ${e.message}`);
  }

  const res = validateReport(report, scheduled);
  const meta = {
    generatedAt: new Date().toISOString(),
    gitCommit: gitCommit(),
    baseUrl: args.baseUrl || process.env.PLAYWRIGHT_BASE_URL || null,
  };
  const md = renderMarkdown(res, args.layer, meta);

  const outDir = path.join(ROOT, 'output', 'e2e-reports');
  fs.mkdirSync(outDir, { recursive: true });
  const stamp = meta.generatedAt.replace(/[:.]/g, '-');
  const mdPath = path.join(outDir, `${args.layer}-${stamp}.md`);
  const jsonOut = path.join(outDir, `${args.layer}-${stamp}.json`);
  fs.writeFileSync(mdPath, md);
  fs.writeFileSync(
    jsonOut,
    JSON.stringify(
      {
        layer: args.layer,
        ...meta,
        verdict: res.verdict,
        counts: res.counts,
        notExecuted: res.notExecuted,
        failedDetail: res.failedDetail,
        skippedDetail: res.skippedDetail,
        reportSource: jsonPath,
      },
      null,
      2
    ) + '\n'
  );

  process.stdout.write(md + '\n');
  process.stdout.write(`[e2e-layer] 报告: ${mdPath}\n`);
  process.exit(res.exitCode);
}

if (require.main === module) {
  main();
}

module.exports = {
  EXIT,
  loadLayers,
  loadValidatedSpecs,
  computeLayerSets,
  flattenTests,
  normFile,
  specArg,
  validateReport,
  renderMarkdown,
};
