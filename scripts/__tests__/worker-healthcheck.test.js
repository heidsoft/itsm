'use strict';

// Worker 健康检查守卫。
//
// 背景（V20.0 P1-A，V19.2 QA-0488 验收暴露）：
//   1. itsm-backend/Dockerfile.prod 的 HEALTHCHECK 恒探测 8090 的 Web API，
//      而 worker 模式不监听 8090 —— worker 容器长期 unhealthy（误报）；
//   2. docker-compose.prod.yml / saas compose 为绕过误报改成 `kill -0 1`：
//      只证明 PID 还在，PostgreSQL/Redis 中断、消费循环卡死时仍报 healthy
//      （假健康，掩盖真实故障）；
//   3. deploy/k8s/21-worker.yaml 没有任何 liveness/readiness 探针（K8s 也不执行
//      Dockerfile HEALTHCHECK），worker 在集群里完全没有健康信号。
//
// 正确形态：worker 进程内提供只读健康面（默认 8091）：/healthz liveness、
// /readyz readiness（消费循环心跳 + 关键依赖）、/healthz/dependencies。
// 本守卫直接读仓库清单，并对旧写法做反向注入（旧写法必须 FAIL）。

const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const { resolve } = require('node:path');
const test = require('node:test');

const repoRoot = resolve(__dirname, '..', '..');
const dockerfilePath = resolve(repoRoot, 'itsm-backend/Dockerfile.prod');
const k8sWorkerPath = resolve(repoRoot, 'deploy/k8s/21-worker.yaml');
const composePaths = [
  resolve(repoRoot, 'docker-compose.prod.yml'),
  resolve(repoRoot, 'deploy/docker-compose.saas.yml'),
  resolve(repoRoot, 'deploy/docker-compose.saas-host.yml'),
];

function stripComments(text) {
  return text
    .split('\n')
    .filter((line) => !line.trimStart().startsWith('#'))
    .join('\n');
}

// 截取 compose 中某个顶层服务的块（缩进 2 空格的服务名，到下一个同级服务为止）。
function composeService(text, service) {
  const lines = text.split('\n');
  const start = lines.findIndex((line) => new RegExp(`^  ${service}:\\s*$`).test(line));
  assert.notEqual(start, -1, `compose 中缺少服务 ${service}`);
  let end = lines.length;
  for (let i = start + 1; i < lines.length; i += 1) {
    if (/^  [A-Za-z0-9_.-]+:\s*$/.test(lines[i]) || /^[A-Za-z0-9_.-]+:\s*$/.test(lines[i])) {
      end = i;
      break;
    }
  }
  return lines.slice(start, end).join('\n');
}

function assertDockerfileHealthcheck(text, label = 'Dockerfile.prod') {
  const body = stripComments(text);
  assert.match(body, /^HEALTHCHECK\b/m, `${label}: 必须保留 HEALTHCHECK`);
  // Dockerfile 的 HEALTHCHECK 只认 CMD / NONE；写成 compose 的 CMD-SHELL 会让
  // `docker build` 在解析阶段直接失败（本轮实测 `Unknown type "CMD-SHELL"`）。
  assert.doesNotMatch(
    body,
    /^HEALTHCHECK[\s\S]*?\bCMD-SHELL\b/m,
    `${label}: HEALTHCHECK 必须用 Dockerfile 支持的 CMD（shell 形式），不能写 CMD-SHELL`
  );
  assert.match(
    body,
    /^HEALTHCHECK[^\n]*\n(?:.*\\\n)*?\s*CMD\s/m,
    `${label}: HEALTHCHECK 必须使用 CMD 形式`
  );
  // 必须按进程模式分流：worker 探测进程内 8091 的 /readyz。
  assert.match(
    body,
    /ITSM_PROCESS_MODE[^\n]*=\s*["']?worker/,
    `${label}: HEALTHCHECK 必须识别 worker 模式`
  );
  assert.match(body, /ITSM_WORKER_HEALTH_PORT:-8091/, `${label}: worker 探针端口必须是 8091 可配置`);
  assert.match(body, /-8091\}\/readyz/, `${label}: worker 探针必须打 /readyz（含依赖健康）`);
  // worker 分支禁止再打 Web API 端口 8090。
  const healthcheck = body.slice(body.indexOf('HEALTHCHECK'));
  const workerBranch = /then([\s\S]*?)else/.exec(healthcheck);
  assert.ok(workerBranch, `${label}: HEALTHCHECK 必须显式区分 worker 分支`);
  assert.doesNotMatch(
    workerBranch[1],
    /8090/,
    `${label}: worker 分支不得探测不存在的 Web API 端口 8090`
  );
}

function assertComposeWorkerHealthcheck(text, label) {
  const worker = stripComments(composeService(text, 'itsm-worker'));
  assert.doesNotMatch(
    worker,
    /kill\s+-0/,
    `${label}: worker 健康检查不得使用 kill -0（恒成功，会伪装健康）`
  );
  assert.match(
    worker,
    /ITSM_WORKER_HEALTH_PORT:-8091\}\/readyz/,
    `${label}: worker 健康检查必须探测 /readyz（8091，含依赖健康）`
  );
  assert.match(worker, /healthcheck:/, `${label}: worker 必须定义 healthcheck`);
}

function assertK8sWorkerProbes(text, label = 'deploy/k8s/21-worker.yaml') {
  const body = stripComments(text);
  assert.match(body, /containerPort:\s*8091/, `${label}: worker 必须声明健康端口 8091`);
  assert.match(
    body,
    /livenessProbe:\s*\n\s*httpGet:\s*\{\s*path:\s*\/healthz,\s*port:\s*worker-health\s*\}/,
    `${label}: livenessProbe 必须指向 /healthz（worker-health）`
  );
  assert.match(
    body,
    /readinessProbe:\s*\n\s*httpGet:\s*\{\s*path:\s*\/readyz,\s*port:\s*worker-health\s*\}/,
    `${label}: readinessProbe 必须指向 /readyz（worker-health）`
  );
  assert.doesNotMatch(
    body,
    /path:\s*\/api\/v1\/health/,
    `${label}: worker 不得探测不存在的 Web API 健康端点`
  );
}

test('Dockerfile.prod probes worker health endpoint in worker mode', () => {
  assertDockerfileHealthcheck(readFileSync(dockerfilePath, 'utf8'));
});

test('Dockerfile HEALTHCHECK still rejects the old unconditional 8090 probe (reverse injection)', () => {
  const original = readFileSync(dockerfilePath, 'utf8');
  const broken = original.replace(
    /^HEALTHCHECK[\s\S]*?fi\n/m,
    'HEALTHCHECK --interval=30s --timeout=10s --start-period=5s --retries=3 \\\n    CMD curl -f http://localhost:8090/api/v1/health || exit 1\n'
  );
  assert.notEqual(broken, original, '反向注入未生效');
  assert.throws(() => assertDockerfileHealthcheck(broken), /worker 模式/);
});

test('Dockerfile HEALTHCHECK guard rejects the compose-only CMD-SHELL form (reverse injection)', () => {
  const original = readFileSync(dockerfilePath, 'utf8');
  const broken = original.replace('    CMD if [', '    CMD-SHELL if [');
  assert.notEqual(broken, original, '反向注入未生效');
  assert.throws(() => assertDockerfileHealthcheck(broken), /CMD-SHELL/);
});

test('compose worker healthchecks probe /readyz instead of kill -0', () => {
  for (const path of composePaths) {
    assertComposeWorkerHealthcheck(readFileSync(path, 'utf8'), path);
  }
});

test('compose worker healthcheck guard rejects the old kill -0 1 probe (reverse injection)', () => {
  for (const path of composePaths) {
    const original = readFileSync(path, 'utf8');
    const broken = original.replace(
      /test:\s*\["CMD-SHELL",\s*"curl -fsS \\"http:\/\/127\.0\.0\.1:\$\$\{ITSM_WORKER_HEALTH_PORT:-8091\}\/readyz\\" >\/dev\/null \|\| exit 1"\]/,
      'test: ["CMD", "sh", "-c", "kill -0 1"]'
    );
    assert.notEqual(broken, original, `${path}: 反向注入未生效`);
    assert.throws(() => assertComposeWorkerHealthcheck(broken, path), /kill -0/);
  }
});

test('k8s worker deployment declares liveness and readiness probes', () => {
  assertK8sWorkerProbes(readFileSync(k8sWorkerPath, 'utf8'));
});

test('k8s worker probe guard rejects missing readinessProbe (reverse injection)', () => {
  const original = readFileSync(k8sWorkerPath, 'utf8');
  const broken = original.replace(/ {10}readinessProbe:[\s\S]*?failureThreshold: 3\n/, '');
  assert.notEqual(broken, original, '反向注入未生效');
  assert.throws(() => assertK8sWorkerProbes(broken), /readinessProbe/);
});

test('k8s worker probe guard rejects the non-existent API health path (reverse injection)', () => {
  const original = readFileSync(k8sWorkerPath, 'utf8');
  const broken = original.replace('path: /readyz', 'path: /api/v1/health');
  assert.notEqual(broken, original, '反向注入未生效');
  assert.throws(() => assertK8sWorkerProbes(broken), /\/readyz/);
});
