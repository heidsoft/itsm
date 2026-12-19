// playwright.layer.config.ts — E2E 三层执行体系（L1/L2/L3）专用配置。
//
// 与根 playwright.config.ts 的差别（为什么不直接用默认配置跑分层）：
//   1. 单一 project（layer）：默认配置的 projects 会让 business-flows/ 下的
//      spec 同时命中 chromium 与 business-flows 两个 project 而被重复执行，
//      分层计数（调度数/执行数五元组）会因此翻倍失真；
//   2. json + junit 双报告落盘：结构化质量报告是分层门禁的输入，
//      默认配置只有 list + html（html 无法做「预期清单 vs 实际执行」校验）；
//   3. retries=0：任务书禁止自动重试掩盖不稳定测试——flaky 必须以失败露出；
//   4. 统一 1440x900 / 120s：与 business-flows project 的既定视口对齐；
//      超时从 60s 提到 120s——CI 实测 23 例死在 waitForURL 20–30s 上，
//      根因是 dev 模式 Turbopack 按需首编译（/login 实测 15–77s），
//      与断言逻辑无关。预热由 e2e-isolated-stack.sh prove 打掉 /login
//      与 /dashboard 的首编译；120s 是预热后仍偶发慢编译的余量，
//      不是放宽失败判定——超时仍计 failed（retries=0）。
//
// 根配置的隔离栈守卫（ITSM_E2E_ISOLATED_STACK=1 必须显式 PLAYWRIGHT_BASE_URL）
// 继承自根配置的 import 副作用，本地跑分层必须走 scripts/e2e-isolated-stack.sh。
import base from './playwright.config';

const jsonReport =
  process.env.E2E_LAYER_JSON || '/tmp/itsm-e2e-layer-results.json';
const junitReport =
  process.env.E2E_LAYER_JUNIT || '/tmp/itsm-e2e-layer-results.xml';

export default {
  ...base,
  // 任务书：禁止自动重试掩盖不稳定测试。flaky 必须以 failed 露出。
  retries: 0,
  reporter: [
    ['json', { outputFile: jsonReport }],
    ['junit', { outputFile: junitReport }],
    ['list'],
  ] as const,
  // 本机资源护栏：默认 2 workers（CI runner 4 核、本机负载高时都稳）。
  workers: Number(process.env.E2E_LAYER_WORKERS || 2),
  projects: [
    {
      name: 'layer',
      use: {
        browserName: 'chromium' as const,
        viewport: { width: 1440, height: 900 },
      },
      timeout: 120_000,
    },
  ],
};
