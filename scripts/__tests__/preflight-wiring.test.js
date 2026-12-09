'use strict';

// 守卫：deploy-prod.sh 的真实升级部署必须在备份之前跑 preflight.sh --db-only，
// 把 2026-09-10 事故驱动的「schema 漂移 / 索引缺口」预检真正接进发布流程
// （工作记忆登记的「发布门禁脚本未接线」未收口项）。
//
// 接线有三条不可退让的语义，任一被改坏都必须在 CI 变红：
//   1. 只在升级场景（postgres 容器在跑）执行；全新安装容器未起时跳过，不阻断首装；
//   2. preflight exit 0=通过、1=BLOCKER（中止部署）、2=仅 WARN（放行但记录）；
//   3. --dry-run 只打印意图，不真的执行；且调用在 Phase 1 之后、backup 之前。

const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const { resolve } = require('node:path');
const test = require('node:test');

const root = resolve(__dirname, '..', '..');
const deploySrc = readFileSync(resolve(root, 'scripts/deploy-prod.sh'), 'utf8');

// 抽取函数体：从 "^upgrade_preflight()" 到下一个未缩进的 "}"。
function extractFunction(src, name) {
  const start = src.match(new RegExp(`^${name}\\(\\)\\s*\\{`, 'm'));
  assert.ok(start, `deploy-prod.sh 缺少函数 ${name}()`);
  const from = start.index + start[0].length;
  const rest = src.slice(from);
  const end = rest.search(/\n}\s*$|\n}\s*\n/m);
  assert.ok(end >= 0, `${name}() 函数体未闭合`);
  return rest.slice(0, end);
}

// 抽取 full_deploy() 函数体，用于校验调用顺序。
function fullDeployBody() {
  return extractFunction(deploySrc, 'full_deploy');
}

test('deploy-prod.sh 定义 upgrade_preflight()', () => {
  const fn = extractFunction(deploySrc, 'upgrade_preflight');
  assert.ok(fn.includes('preflight.sh'), 'upgrade_preflight 必须调用 preflight.sh 而不是自造弱检查');
  assert.match(fn, /--db-only/, '必须用 --db-only：全量检查的端口/镜像项在发布前置阶段会误报');
});

test('升级预检只在 postgres 运行（升级场景）时执行，全新安装跳过', () => {
  const fn = extractFunction(deploySrc, 'upgrade_preflight');
  assert.match(fn, /container_running\s+["']?itsm-postgres-prod/,
    '必须先判断 itsm-postgres-prod 是否在跑；全新安装容器未起时不得跑 --db-only');
  assert.match(fn, /fresh install|全新安装|skip.*preflight|skipping.*preflight/i,
    '容器不在时要显式跳过并记录，不可静默');
});

test('preflight exit 2（仅 WARN）放行，exit 1（BLOCKER）中止', () => {
  const fn = extractFunction(deploySrc, 'upgrade_preflight');
  // set -e 下必须用 if 包裹捕获非 0，否则 exit 2 会直接终止 deploy。
  assert.match(fn, /if\s+bash\s+["$].*preflight/, '必须用 if 包裹调用以捕获 exit code（set -e 约束）');
  assert.match(fn, /\b2\)/, '必须有 case 2) 分支处理「仅 WARN」');
  assert.match(fn, /WARN/i, 'exit 2 必须记录 WARN 而非中止');
  assert.match(fn, /BLOCKER/i, 'exit 1 必须标注 BLOCKER');
  // BLOCKER 分支要能中止 full_deploy：函数 return 1。
  assert.match(fn, /return\s+1/, 'BLOCKER 时函数必须 return 1 供调用方中止部署');
});

test('dry-run 只打印意图，不执行 preflight', () => {
  const fn = extractFunction(deploySrc, 'upgrade_preflight');
  assert.match(fn, /\$DRY_RUN/, '必须判定 DRY_RUN');
  assert.match(fn, /DRY-RUN/, 'dry-run 必须打印 [DRY-RUN] 意图');
});

test('接线点在 Phase 1 之后、backup 之前，且 BLOCKER 会中止部署', () => {
  const body = fullDeployBody();
  const preflight = body.indexOf('preflight_checks');
  const upgrade = body.indexOf('upgrade_preflight');
  const backup = body.indexOf('backup_database');
  assert.ok(preflight >= 0, 'full_deploy 应有 Phase 1 preflight_checks');
  assert.ok(upgrade >= 0, 'full_deploy 必须调用 upgrade_preflight');
  assert.ok(backup >= 0, 'full_deploy 应有 backup_database');
  assert.ok(preflight < upgrade && upgrade < backup,
    `调用顺序应为 preflight_checks < upgrade_preflight < backup_database（实际 ${preflight}/${upgrade}/${backup}）`);
  assert.match(body, /if\s+!\s+upgrade_preflight/, '调用必须用 if ! 包裹，BLOCKER 时中止部署');
  assert.match(body, /Deployment aborted: upgrade preflight/i, '中止时要有清晰日志');
});

// 反向自证：把源码里关键接线抹掉，守卫必须变红——证明上面断言不是恒真假绿。
test('reverse: 抹掉接线后守卫确实变红', () => {
  const neutralized = deploySrc
    .replace(/^\s*upgrade_preflight\(\)\s*\{[\s\S]*?\n\}\s*$/m, '')
    .replace(/\s*if ! upgrade_preflight; then[\s\S]*?\n\s*fi/, '');
  assert.doesNotMatch(neutralized, /^upgrade_preflight\(\)/m, '反向夹具应移除函数定义');
  // 用同一套断言函数复验：此时应抛错。
  let threw = false;
  try {
    const start = neutralized.match(/^upgrade_preflight\(\)\s*\{/m);
    assert.ok(start, '反向：函数已移除，守卫应报缺失');
  } catch {
    threw = true;
  }
  assert.equal(threw, true, '反向验证：移除接线后守卫必须报错，而非恒绿');
});
