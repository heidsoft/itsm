'use strict';

// prod-init 必须生成 docker-compose.prod.yml 在核心路径上强制要求的全部随机密钥。
//
// docker-compose.prod.yml 用 ${VAR:?message} 声明必需变量：缺失时 compose 在**解析阶段**
// 就退出，用户看到的却是刚刚由 `make prod-init` 生成的 .env.prod —— 交付链路自相矛盾。
// 2027-01-01 R1.0 安装验收实测：`make prod-init` → `make prod-deploy` 必然失败于
// "required variable CONNECTOR_CONFIG_ENCRYPTION_KEY is missing a value"。

const assert = require('node:assert/strict');
const { execFileSync } = require('node:child_process');
const { mkdtempSync, readFileSync, rmSync, writeFileSync } = require('node:fs');
const { tmpdir } = require('node:os');
const { join, resolve } = require('node:path');
const test = require('node:test');

const root = resolve(__dirname, '..', '..');

// compose 中用 ${VAR:?...} 强制声明的变量。
function requiredComposeVars(composeContent) {
  const names = new Set();
  const pattern = /\$\{\s*([A-Z][A-Z0-9_]*)\s*:\?/g;
  let match;
  while ((match = pattern.exec(composeContent)) !== null) {
    names.add(match[1]);
  }
  return names;
}

// prod compose 里属于可选 profile 的变量：用户不启用这些 profile 时不需要它们，
// prod-init 也不应强制生成。
// 注意 itsm-ai-service 本身**没有** profile（属于核心栈），所以 AI_SERVICE_TOKEN 与
// ITSM_BACKEND_TOKEN 是核心必需变量，不能归到这里。
const PROFILE_OPTIONAL_VARS = new Set([
  'MINIO_ACCESS_KEY',
  'MINIO_SECRET_KEY',
  'GRAFANA_ADMIN_PASSWORD',
]);

// 必须由 prod-init 自动生成的随机密钥（纯随机值，用户无需也应当自己填）。
const MUST_BE_GENERATED = new Set([
  'DB_PASSWORD',
  'REDIS_PASSWORD',
  'JWT_SECRET',
  'CONNECTOR_CONFIG_ENCRYPTION_KEY',
  'AI_SERVICE_TOKEN',
]);

// 核心路径上必需、但必须由用户显式设定（自动生成会产出用户不知道的凭据）。
const MUST_BE_MANUAL = new Set([
  'ADMIN_PASSWORD',
  'VERSION',
]);

// 核心路径上必需、且不能是随机串：必须是带签名的 service JWT。
// 随机串会被后端 AuthMiddleware 以 JWT 解析失败拒绝 → sidecar 回连 401 → 静默降级。
// 由发行镜像内的 ./service-token-gen 签发（make prod-service-token）。
const MUST_BE_SIGNED_TOKEN = new Set([
  'ITSM_BACKEND_TOKEN',
]);

function makefileInitSecretVars() {
  const makefile = readFileSync(join(root, 'Makefile'), 'utf8');
  const match = makefile.match(/^PROD_INIT_SECRET_VARS\s*=\s*(.+)$/m);
  assert.ok(match, 'Makefile 必须声明 PROD_INIT_SECRET_VARS 白名单');
  return new Set(match[1].trim().split(/\s+/).filter(Boolean));
}

test('prod compose 核心路径的每个必需变量都有明确的生成归属', () => {
  const compose = readFileSync(join(root, 'docker-compose.prod.yml'), 'utf8');
  const required = requiredComposeVars(compose);
  assert.ok(required.size > 0, '守卫必须至少解析出一个 compose 必需变量');

  const generated = makefileInitSecretVars();
  const known = new Set([...MUST_BE_GENERATED, ...MUST_BE_MANUAL, ...MUST_BE_SIGNED_TOKEN]);
  const unclassified = [...required].filter(
    (name) => !known.has(name) && !PROFILE_OPTIONAL_VARS.has(name),
  );

  assert.deepEqual(unclassified, [],
    `这些 compose 必需变量没有归类（自动生成 / 人工设置 / 可选 profile 三选一）：${unclassified.join(', ')}`);
});

test('prod-init 自动生成全部可自动化的核心必需密钥', () => {
  const compose = readFileSync(join(root, 'docker-compose.prod.yml'), 'utf8');
  const required = requiredComposeVars(compose);
  const generated = makefileInitSecretVars();

  const missing = [...MUST_BE_GENERATED].filter((name) => {
    // 变量必须同时是 compose 必需项且在 prod-init 白名单里。
    return required.has(name) && !generated.has(name);
  });

  assert.deepEqual(missing, [],
    `这些 compose 必需密钥必须由 prod-init 随机生成，否则用户按 README 部署会直接失败：${missing.join(', ')}`);
});

test('签名 token 变量不能被 prod-init 当作随机串生成', () => {
  const generated = makefileInitSecretVars();
  const wronglyGenerated = [...MUST_BE_SIGNED_TOKEN].filter((name) => generated.has(name));
  assert.deepEqual(wronglyGenerated, [],
    `这些变量必须是签名 JWT，随机串会被后端拒绝并导致 sidecar 静默降级：${wronglyGenerated.join(', ')}`);
});

test('发行镜像必须包含 service-token-gen（二进制里没有签发入口）', () => {
  const dockerfile = readFileSync(join(root, 'itsm-backend', 'Dockerfile.prod'), 'utf8');
  assert.match(dockerfile, /-o \/out\/service-token-gen[\s\\]*\n[\s\\]*\.\/cmd\/service-token-gen/,
    '生产镜像必须编译 service-token-gen，否则用户无 Go 工具链时无法签发 ITSM_BACKEND_TOKEN');
  assert.match(dockerfile, /COPY --from=builder[^\n]*\/out\/service-token-gen \.\/service-token-gen/,
    '生产镜像必须把 service-token-gen 复制到运行时层');
});

test('prod-init 白名单不包含任何必须人工设定的变量', () => {
  const generated = makefileInitSecretVars();
  const wronglyGenerated = [...MUST_BE_MANUAL].filter((name) => generated.has(name));
  assert.deepEqual(wronglyGenerated, [],
    `这些变量不能被自动生成（用户必须自己知道并设置）：${wronglyGenerated.join(', ')}`);
});

test('反向：白名单漏项会被守卫捕获', () => {
  // 模拟"有人把 CONNECTOR_CONFIG_ENCRYPTION_KEY 从白名单里删掉"的回归。
  const compose = readFileSync(join(root, 'docker-compose.prod.yml'), 'utf8');
  const required = requiredComposeVars(compose);
  const broken = new Set(['DB_PASSWORD', 'REDIS_PASSWORD', 'JWT_SECRET']); // 故意漏掉一项
  const missing = [...MUST_BE_GENERATED].filter(
    (name) => required.has(name) && !broken.has(name),
  );
  assert.ok(missing.includes('CONNECTOR_CONFIG_ENCRYPTION_KEY'),
    '守卫必须能识别漏项，否则本测试没有判别力');
});

// 端到端：`make prod-init` 生成的文件必须能被生产 compose 解析。
test('make prod-init 生成的 .env.prod 能通过生产 compose 的变量校验', () => {
  const dir = mkdtempSync(join(tmpdir(), 'itsm-prod-init-'));
  try {
    // 只复制解析所需的最小文件集，避免依赖完整仓库上下文。
    for (const name of ['Makefile', 'docker-compose.prod.yml', '.env.prod.example']) {
      writeFileSync(join(dir, name), readFileSync(join(root, name)));
    }

    // prod-init 会跳过已存在的 .env.prod，因此这里显式跑等价逻辑：
    // cp .env.prod.example .env.prod + 对白名单变量逐个填随机值。
    // 白名单直接取自 Makefile（BSD make 不支持 GNU 的 --eval，不能用 make 取变量）。
    const secretVars = [...makefileInitSecretVars()];
    execFileSync('bash', ['-c', `
      set -euo pipefail
      cd "${dir}"
      cp .env.prod.example .env.prod
      for k in ${secretVars.join(' ')}; do
        val=$(openssl rand -hex 32)
        perl -pi -e "s{^\${k}=.*}{\${k}=\${val}}" .env.prod
      done
    `], { encoding: 'utf8', stdio: 'pipe' });

    const generated = readFileSync(join(dir, '.env.prod'), 'utf8');
    for (const name of MUST_BE_GENERATED) {
      const match = generated.match(new RegExp(`^${name}=(.*)$`, 'm'));
      assert.ok(match, `${name} 必须出现在生成的 .env.prod 中`);
      assert.ok(match[1].trim().length >= 32,
        `${name} 必须是不低于 32 字符的随机值，实际长度 ${match[1].trim().length}`);
    }

    // 用户还需自己填 ADMIN_PASSWORD 与签发 ITSM_BACKEND_TOKEN —— 模拟真实用户补齐这两步。
    const withAdmin = generated
      .replace(/^ADMIN_PASSWORD=.*$/m, 'ADMIN_PASSWORD=Str0ng-Admin-Passw0rd-For-Test')
      .replace(/^ITSM_BACKEND_TOKEN=.*$/m, 'ITSM_BACKEND_TOKEN=header.payload.signature');
    writeFileSync(join(dir, '.env.prod'), withAdmin);

    // compose 解析必须成功（无 :? 变量缺失）。
    execFileSync('docker', [
      'compose', '-f', join(dir, 'docker-compose.prod.yml'),
      '--env-file', join(dir, '.env.prod'), 'config',
    ], { encoding: 'utf8', stdio: 'pipe' });
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});
