'use strict';

// K8s 升级 Job 的入口契约守卫。
//
// 背景（2026-12-04 审计）：deploy/k8s/22-migrate-job.yaml 曾用 `./main migrate` +
// ITSM_PROCESS_MODE=migrate。main.go 没有 migrate 子命令，ParseProcessMode 也不收
// "migrate"，因此 Job 实际从未执行迁移——K8s 升级链路是断的。真正的入口是
// docker-compose 的 itsm-init：`./main` + ITSM_BOOTSTRAP_ONLY=true +
// ITSM_AUTO_MIGRATE=true（+ AUTO_SEED），一次同时完成 ent Schema.Create 与版本化迁移。
//
// 本守卫直接读仓库里的清单，并在测试内做反向注入：旧写法必须 FAIL。
// 这是「守卫存在但从未执行」的反向证明——只写断言不算守卫。

const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const { resolve } = require('node:path');
const test = require('node:test');

const repoRoot = resolve(__dirname, '..', '..');
const manifestPath = resolve(repoRoot, 'deploy/k8s/22-migrate-job.yaml');
const composePath = resolve(repoRoot, 'docker-compose.prod.yml');

function stripComments(text) {
  return text
    .split('\n')
    .filter((line) => !line.trimStart().startsWith('#'))
    .join('\n');
}

// Job 的 env 形如 `- { name: KEY, value: "v" }`
function jobEnv(body, name) {
  const inline = new RegExp(
    `-\\s*\\{\\s*name:\\s*${name}\\s*,\\s*value:\\s*"([^"]*)"\\s*\\}`
  ).exec(body);
  if (inline) return inline[1];
  return null;
}

// Compose 的 env 形如 `- KEY=value`
function composeEnv(body, name) {
  const hit = new RegExp(`^\\s*-\\s*${name}=(\\S+)\\s*$`, 'm').exec(body);
  return hit ? hit[1].replace(/^["']|["']$/g, '') : null;
}

function assertContract(manifestText, composeText, label = 'manifest') {
  const body = stripComments(manifestText);
  const compose = stripComments(composeText);

  assert.match(
    body,
    /^\s*command:\s*\["\.\/main"\]\s*$/m,
    `${label}: 必须与 itsm-init 同入口 command: ["./main"]`
  );
  assert.doesNotMatch(
    body,
    /^\s*args:/m,
    `${label}: 后端没有子命令，禁止任意 args（旧写法 args: ["migrate"]）`
  );
  assert.equal(
    jobEnv(body, 'ITSM_PROCESS_MODE'),
    null,
    `${label}: ITSM_PROCESS_MODE 只接受 api/worker/all，不能用来选迁移`
  );

  for (const key of ['ITSM_BOOTSTRAP_ONLY', 'ITSM_AUTO_MIGRATE', 'ITSM_AUTO_SEED']) {
    const want = composeEnv(compose, key);
    assert.match(want || '', /^true$/i, `docker-compose.prod.yml 缺少 ${key}=true（契约基线）`);
    assert.match(
      jobEnv(body, key) || '',
      /^true$/i,
      `${label}: ${key} 必须与 itsm-init 一致为 true`
    );
  }

  // DDL/seed 是跨租户操作；compose 的 init 显式关 RLS，Job 漂移会静默失败。
  assert.match(
    jobEnv(body, 'RLS_MODE') || '',
    /^off$/i,
    `${label}: DDL/seed 必须显式 RLS_MODE=off（与 itsm-init 一致）`
  );
}

test('K8s migration Job uses the same bootstrap entrypoint as itsm-init', () => {
  const manifest = readFileSync(manifestPath, 'utf8');
  const compose = readFileSync(composePath, 'utf8');
  assertContract(manifest, compose);
});

test('contract rejects the old ./main migrate entrypoint (reverse injection)', () => {
  const manifest = readFileSync(manifestPath, 'utf8');
  const compose = readFileSync(composePath, 'utf8');

  const withArgs = manifest.replace(
    'command: ["./main"]',
    'command: ["./main"]\n          args: ["migrate"]'
  );
  assert.throws(() => assertContract(withArgs, compose), /禁止任意 args/);
});

test('contract rejects a non-bootstrap process mode (reverse injection)', () => {
  const manifest = readFileSync(manifestPath, 'utf8');
  const compose = readFileSync(composePath, 'utf8');

  const withMode = manifest.replace(
    'env:\n',
    'env:\n            - { name: ITSM_PROCESS_MODE, value: "migrate" }\n'
  );
  assert.throws(() => assertContract(withMode, compose), /ITSM_PROCESS_MODE/);
});

test('contract rejects a missing AUTO_MIGRATE flag (reverse injection)', () => {
  const manifest = readFileSync(manifestPath, 'utf8');
  const compose = readFileSync(composePath, 'utf8');

  const withoutMigrate = manifest.replace(
    '            - { name: ITSM_AUTO_MIGRATE, value: "true" }\n',
    ''
  );
  assert.throws(() => assertContract(withoutMigrate, compose), /ITSM_AUTO_MIGRATE/);
});

test('contract rejects a bootstrap flag turned off (reverse injection)', () => {
  const manifest = readFileSync(manifestPath, 'utf8');
  const compose = readFileSync(composePath, 'utf8');

  const disabled = manifest.replace(
    '{ name: ITSM_BOOTSTRAP_ONLY, value: "true" }',
    '{ name: ITSM_BOOTSTRAP_ONLY, value: "false" }'
  );
  assert.throws(() => assertContract(disabled, compose), /ITSM_BOOTSTRAP_ONLY/);
});

test('contract rejects compose baseline drift (reverse injection)', () => {
  const manifest = readFileSync(manifestPath, 'utf8');
  const compose = readFileSync(composePath, 'utf8');

  const driftedCompose = compose.replace('      - ITSM_AUTO_SEED=true\n', '');
  assert.throws(() => assertContract(manifest, driftedCompose), /ITSM_AUTO_SEED=true（契约基线）/);
});
