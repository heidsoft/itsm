'use strict';

/**
 * CI wiring contracts for the test stack.
 *
 * These are static contract locks, not re-implementations of CI. They exist
 * because the failure modes they guard are all silent-green failures:
 *   - `go test ... | tee` under GitHub Actions' default `bash -e` (no
 *     pipefail) hides a failing AI-evaluator gate behind tee's exit code.
 *   - A guard without a matching `paths:` entry never runs on the PR that
 *     changed the thing it guards.
 *   - A script test without a runner is not a test.
 *
 * Assertions lock semantics (exit-code capture, whole-directory runner,
 * trigger paths) rather than incidental line numbers or wording.
 */

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const root = path.resolve(__dirname, '..', '..');
const read = (rel) => fs.readFileSync(path.join(root, rel), 'utf8');

const backendCi = read('.github/workflows/backend-ci.yml');
const docsGate = read('.github/workflows/docs-gate.yml');
const docsYaml = read('.github/workflows/docs.yml');
const coverageGuard = read('.github/workflows/test-coverage-guard.yml');
const makefile = read('Makefile');

function section(yaml, start, end) {
  const re = new RegExp(`^  ${start}:[\\s\\S]*?(?=^  ${end}:)`, 'm');
  const m = yaml.match(re);
  assert.ok(m, `could not locate "${start}:" section in workflow YAML`);
  return m[0];
}

function assertExitCodeCapture(yaml) {
  // Strip YAML/run-block comment lines first: the explanatory comment itself
  // mentions PIPESTATUS and pipefail, and matching against the raw file would
  // let a comment keep the assertion green after the real code was removed.
  const code = yaml.split('\n').filter((line) => !/^\s*#/.test(line)).join('\n');
  // The pipeline must still tee its log (observability) AND explicitly read
  // PIPESTATUS[0] (or enable pipefail) so a failing go test cannot be masked.
  assert.match(code, /go test \.\/ai\/eval\/\.\.\.[^\n]*\| tee ai-eval\.log/);
  assert.match(
    code,
    /(?:PIPESTATUS\[0\]|set -o pipefail)/,
    'AI-eval pipeline needs pipefail or an explicit PIPESTATUS check in executable code'
  );
  assert.match(code, /AI_EVAL_STATUS[^\n]*-ne 0/);
}

test('backend-ci captures the real exit code of the AI-eval pipeline', () => {
  assertExitCodeCapture(backendCi);
});

test('backend-ci main go test has a timeout so a hung package fails instead of stalling the job', () => {
  assert.match(backendCi, /go test \$TESTABLE_PKGS[^\n]*-timeout\s+\d+m/);
});

test('the exit-code assertion actually distinguishes a swallowed failure', () => {
  // Reverse check: emulate the old implementation (plain `go test | tee`,
  // no capture) and re-run the SAME assertion function. If it still passes,
  // the contract test is a tautology and must be tightened.
  const broken = backendCi
    .split('\n')
    .filter((line) => !/PIPESTATUS|pipefail|AI_EVAL_STATUS/.test(line))
    .join('\n');
  assert.notEqual(broken, backendCi);
  assert.throws(() => assertExitCodeCapture(broken));
});

test('docs-gate runs the whole script test directory, not a single file', () => {
  assert.match(docsGate, /node --test scripts\/__tests__\/\*\.test\.js/);
  assert.doesNotMatch(docsGate, /node --test scripts\/__tests__\/docs-gate\.test\.js\s*$/m);
});

test('docs-gate triggers on every workflow and script the contract tests read', () => {
  const required = [
    '.github/workflows/backend-ci.yml',
    '.github/workflows/test-coverage-guard.yml',
    '.github/workflows/frontend-ci.yml',
    'scripts/test-coverage-guard.js',
    'scripts/__tests__/**',
    'itsm-backend/internal/services/**',
    'itsm-frontend/tests/e2e/**',
    '.gitignore',
    // github-ci-parity.test.js 的被测对象（2026-11-14 远端红灯复盘）
    '.github/workflows/star-history.yml',
    '.github/workflows/api-contract-check.yml',
    'itsm-backend/docs/**',
    'scripts/check-ci-parity.sh',
    // repo-go-quality.test.js 读取全仓 Go 质量门禁脚本；改它必须重跑守卫，
    // 否则「门禁改坏但守卫没跑」= 静默失配（QA-0363）。
    'scripts/static-gates/check-repo-go-quality.sh',
    'itsm-frontend/src/**/*.test.ts',
    'itsm-frontend/src/**/*.test.tsx',
    // docs.yml 是 docs-gate.yml 的复用方：改它会改变复用调用的形态
    // （with / uses / 命名）。不列进来则「改了复用方却不自触发」——
    // 例如复用方漏传 caller 时，只有本工作流自触发才能发现。
    '.github/workflows/docs.yml',
  ];
  for (const name of ['pull_request', 'push']) {
    const trigger = section(docsGate, name, name === 'pull_request' ? 'push' : 'workflow_call');
    for (const p of required) {
      assert.ok(
        trigger.includes(`- '${p}'`),
        `docs-gate ${name} trigger is missing ${p} — contract tests would never re-run`
      );
    }
  }
});

test('test-coverage-guard triggers on both legacy and post-migration service trees', () => {
  const required = [
    'itsm-backend/handlers/**',
    'itsm-backend/service/**',
    'itsm-backend/internal/services/**',
  ];
  const pushTrigger = section(coverageGuard, 'push', 'pull_request');
  const prTrigger = section(coverageGuard, 'pull_request', 'workflow_dispatch');
  for (const p of required) {
    assert.ok(pushTrigger.includes(`- '${p}'`), `guard push trigger missing ${p}`);
    assert.ok(prTrigger.includes(`- '${p}'`), `guard PR trigger missing ${p}`);
  }
});

function assertStrictDiffObservation(yaml) {
  // Strip comment lines: the explanatory comment itself mentions
  // --strict-diff and must not be able to keep this assertion green.
  const code = yaml.split('\n').filter((line) => !/^\s*#/.test(line)).join('\n');
  assert.match(code, /--strict-diff[^\n]*\|\| true/, 'observation must be explicitly non-fatal');
  assert.match(code, /if:\s*always\(\)/, 'observation must run even when the hard gate failed');
  assert.match(code, /GITHUB_STEP_SUMMARY/, 'observation data must be visible to reviewers');
}

test('coverage guard wires a non-blocking strict-diff observation', () => {
  assertStrictDiffObservation(coverageGuard);
  // Reverse check against a workflow with the observation removed.
  const broken = coverageGuard
    .split('\n')
    .filter((line) => !/--strict-diff|GITHUB_STEP_SUMMARY|if: always\(\)/.test(line))
    .join('\n');
  assert.notEqual(broken, coverageGuard);
  assert.throws(() => assertStrictDiffObservation(broken));
});

test('make test includes the script guard self-tests', () => {
  assert.match(makefile, /^test-scripts:/m);
  assert.match(makefile, /^test:\s+[^\n]*test-scripts/m);
  assert.match(
    makefile,
    /^test-scripts:[\s\S]*?node --test scripts\/__tests__\/\*\.test\.js/m
  );
});

// ---------------------------------------------------------------------------
// docs-gate 的并发组：自触发与复用调用必须落到不同的组
// ---------------------------------------------------------------------------
//
// 长期存在的结构性红（2026-12-11 根治）：docs-gate.yml 既被自己的
// `on.pull_request` 直接触发，又被 docs.yml 以 `uses:` 复用，两条路径共用
// 同一个 concurrency group + `cancel-in-progress: true` → 后启动者取消先
// 启动者。稳定产出两个 `cancelled` 的 check（`Docs Gate (C.6 hard)` 与
// `Script Guard Tests`，steps=[]、1-2 秒完成），其中裸名的
// `Docs Gate (C.6 hard)` 正是被取消的那一份——它冒充 required check，
// 于是「检查全绿却仍 BLOCKED」。
//
// 修法：把「谁在调用」编进 concurrency group。判据不是「group 里有没有
// 某个变量」，而是**两条路径算出的 group 字符串必须不同**——这才是
// 「不互撞」的真实含义。

/** 从 workflow YAML 里取出 concurrency.group 的表达式文本。 */
function concurrencyGroupExpression(yaml) {
  // 剥掉注释行：注释里也写了 group 的示例文本，不剥会让断言在代码被删后
  // 仍然绿（正是本文件头注释警告的那类假绿）。
  const code = yaml.split('\n').filter((line) => !/^\s*#/.test(line)).join('\n');
  const m = code.match(/^concurrency:\s*\n(?:[ \t]+.*\n)*?[ \t]+group:\s*(.+)$/m);
  assert.ok(m, 'could not locate concurrency.group in workflow YAML');
  return m[1].trim();
}

/**
 * 按 GitHub 表达式语义，渲染 concurrency group 的两个实际取值。
 *
 * `inputs` 上下文只在 reusable workflow（workflow_call）与 workflow_dispatch
 * 下可用（GitHub 官方 Context availability 表）。因此：
 *   - on.pull_request 自触发   → inputs 上下文不存在 → inputs.caller 为空串
 *   - workflow_call 复用调用   → inputs.caller = 复用方传入的值
 *   - workflow_dispatch 手动   → inputs.caller = 默认值
 * 本仓既有实践佐证这个语义不会让 workflow 失败：docs-gate.yml 的 gate job
 * 里本来就有 `${{ inputs.strict }}`，而该 job 在自触发时同样没有 inputs
 * 上下文，workflow 一直正常跑。
 */
function renderConcurrencyGroups(groupExpr, { caller, dispatchDefault }) {
  const rendered = (inputValue) =>
    groupExpr.replace(/\$\{\{\s*github\.ref\s*\}\}/g, 'refs/pull/1/merge')
             .replace(/\$\{\{\s*inputs\.caller\s*\}\}/g, inputValue);
  return {
    selfTriggered: rendered(''),
    reused: rendered(caller),
    dispatched: rendered(dispatchDefault),
  };
}

function assertDistinctConcurrencyGroups(docsGateYaml, docsYaml) {
  const expr = concurrencyGroupExpression(docsGateYaml);
  assert.match(
    expr,
    /inputs\.caller/,
    'docs-gate concurrency.group must encode the caller identity, otherwise the ' +
      'self-triggered run and the reused run share one group and cancel each other'
  );

  // 复用方必须真的传了这个 input：workflow_call 里声明了必填 input 而
  // 调用方没传，workflow 会在启动阶段直接失败（不是静默退化）。
  assert.match(
    docsGateYaml,
    /workflow_call:[\s\S]*?inputs:[\s\S]*?caller:[\s\S]*?required:\s*true/,
    'workflow_call must declare caller as required so callers cannot forget it'
  );
  assert.match(
    docsYaml,
    /uses:\s*\.\/\.github\/workflows\/docs-gate\.yml[\s\S]*?caller:\s*\S+/,
    'every caller of docs-gate.yml must pass caller explicitly'
  );

  const groups = renderConcurrencyGroups(expr, { caller: 'advisory', dispatchDefault: 'manual' });
  assert.notEqual(
    groups.selfTriggered,
    groups.reused,
    `self-triggered and reused runs must land in different concurrency groups ` +
      `(both resolved to "${groups.selfTriggered}")`
  );
  assert.notEqual(
    groups.selfTriggered,
    groups.dispatched,
    `self-triggered and manually dispatched runs must land in different concurrency groups ` +
      `(both resolved to "${groups.selfTriggered}")`
  );
}

test('docs-gate keeps self-triggered and reused runs in separate concurrency groups', () => {
  assertDistinctConcurrencyGroups(docsGate, docsYaml);

  // Reverse check: revert the group to the pre-fix form (no caller identity)
  // and the assertion must fire.
  const broken = docsGate.replace(
    /^concurrency:\s*\n(?:[ \t]+.*\n)*?[ \t]+group:.*$/m,
    'concurrency:\n  group: docs-gate-${{ github.ref }}\n  cancel-in-progress: true\n'
  );
  assert.notEqual(broken, docsGate, 'reverse check must actually mutate the group');
  assert.throws(() => assertDistinctConcurrencyGroups(broken, docsYaml));

  // Reverse check: a caller that omits `caller` must be rejected too.
  const callerless = docsYaml.replace(/^\s*caller:\s*\S+\s*$/m, '');
  assert.notEqual(callerless, docsYaml, 'reverse check must actually remove the caller input');
  assert.throws(() => assertDistinctConcurrencyGroups(docsGate, callerless));
});
