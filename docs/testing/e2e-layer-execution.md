# E2E 三层执行体系（V5.2 r119）

> Status: current
> 分级真相源：`scripts/e2e-layers.json`（与磁盘文件集、`docs/testing/e2e-suite-inventory.md` 三方交叉校验）
> 执行器：`scripts/e2e-layer-run.js` ｜ 分层配置：`itsm-frontend/playwright.layer.config.ts`
> 守卫：`scripts/__tests__/e2e-layer-run.test.js`（11 例，随 docs-gate Script Guard Tests 执行）

## 1. 三层定义

| 层 | 内容 | 调度数 | 触发目标 |
|:---|:---|---:|:---|
| **L1 PR Smoke** | Smoke 全量（9）+ 高风险关键安全（4） | **13** | 每个 pull_request（ga-gate） |
| **L2 Main Critical** | Smoke + Critical + Security | **47** | push main 关键回归 |
| **L3 定时全量** | 全部 75 spec | **75** | 定时全量（schedule）+ 发布前完整回归 |

L1 高风险安全子集（`l1_extra_security`，4 条，全部 Security 级）：

- `security.spec.ts` — 通用安全面
- `multi-tenant/tenant-isolation.spec.ts` — 跨租户隔离（泄漏风险最高）
- `flows/flow-9-tenant-isolation.spec.ts` — 流程内租户隔离
- `flows/flow-ai-tool-rbac.spec.ts` — AI 工具 RBAC（AI-Native 权限面）

分级明细（75 spec 逐文件级别、skip 数）见 `docs/testing/e2e-suite-inventory.md`
——该文件由 PR #330 引入，本分支尚未包含，故此处为纯文本引用而非链接
（避免 docs-gate C.3 断链；#330 合并后由守卫测试
`scripts/__tests__/e2e-layer-run.test.js` 的交叉校验用例自动接管）。

## 2. 执行方式

```bash
# 本地（必须用隔离栈，见 scripts/e2e-isolated-stack.sh 头注释）：
eval "$(scripts/e2e-isolated-stack.sh up --print-env)"
node scripts/e2e-layer-run.js --layer=l1 --isolated --base-url="$PLAYWRIGHT_BASE_URL"
scripts/e2e-isolated-stack.sh down

# 只看调度清单 / 只校验一份已有报告：
node scripts/e2e-layer-run.js --layer=l2 --list
node scripts/e2e-layer-run.js --layer=l1 --report-only=/path/to/results.json
```

CI（ga-gate，dev 栈已在 `:3000`）：

```yaml
- name: Run L1 PR Smoke (E2E layer gate)
  working-directory: itsm-frontend
  run: node ../scripts/e2e-layer-run.js --layer=l1 --base-url=http://localhost:3000
```

## 3. 分层配置与默认配置的差别

`playwright.layer.config.ts`（继承根配置的隔离栈守卫）：

1. **单一 `layer` project**——根配置下 `business-flows/` 的 spec 会同时命中
   chromium 与 business-flows 两个 project 被重复执行，分层计数会翻倍失真；
2. **json + junit 双报告落盘**——「预期清单 vs 实际执行」校验的输入；
3. **`retries: 0`**——禁止自动重试掩盖不稳定测试，flaky 必须以失败露出；
4. 统一 1440×900 / 60s / 2 workers（与 business-flows 既定视口超时对齐，
   本机资源护栏）。

## 4. 防假绿纪律（报告口径）

- **PASS 只认 `status==='expected'`**；skip / fixme 一律计 skipped，绝不计 PASS；
- **预期未执行 = BLOCKED（退出码 2）**：分层内 spec 在报告中零测试条目，
  门禁必失败，绝不静默通过；
- **flaky 按失败处理**（retries=0 下本不应出现，出现即异常）；
- 退出码：`0=PASS` / `1=FAIL` / `2=BLOCKED` / `3=设置或报告损坏`；
- 报告五元组逐层给出：**总数 75 / 调度数 / 执行数 / 通过数 / 失败数 /
  跳过数 / 未执行数 / 未调度数**；
- 报告落盘 `output/e2e-reports/<layer>-<时间戳>.{md,json}`（gitignore 内，
  证据写入 daily-report / 发布就绪文档）；
- playwright 自身退出码**不直接定案**，以报告内容校验结果为准；报告缺失则
  fail-closed（退出码 3）。

## 5. 接线与执行现状（2026-12-18 实测）

| 层 | 设计接线 | 当前状态 |
|:---|:---|:---|
| L1 | ga-gate（PR 触发，dev 栈） | 本轮接入 ga-gate；本地隔离栈实测见 daily-report |
| L2 | push main 关键回归 | **未接线**（下轮） |
| L3 | schedule 定时全量 | **未接线**（下轮） |
| 现状对照 | — | 接线前 CI 常态执行 1/75（仅 ga-gate 的 ticket-type-full-chain） |

> 任务书纪律：发布前必须完整回归（L3 全量 75）；任何层的「未执行」都不得
> 计入 PASS；禁止用自动重试把不稳定测试洗成通过。

## 6. 已知约束

- **依赖 PR #330**：`e2e-suite-inventory.md` 交叉校验在 #330 合并后自动生效
  （守卫测试在文件缺失时显式打印 NOTE，主断言——75 / 计数 / 磁盘双向一致——
  始终执行）；
- 未调度 stray：`itsm-frontend/prod-button-test.spec.ts`（仓库根，位于
  `testDir: ./tests/e2e` 之外，**从未被任何运行调度**，内容与
  `tests/e2e/prod-button-test.spec.ts` 不同）——登记为存量债，待处置（见
  daily-report）；
- 隔离栈 canary proof 是跑前硬门禁（`isolatedBaseURL()` 只认 proof 文件），
  禁止指向 dev/accept/prod 栈跑夹具写入。
