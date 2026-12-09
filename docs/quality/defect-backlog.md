# 商业化缺陷 Backlog

> 每项必须有：ID / 级别 / 影响范围 / 复现 / 根因 / 涉及代码 / 修复 / 回归 / 验收证据。
> 未验证的修复写「待回填」，不得预写「已通过」。

## QA-0301 — 事务内二次借连接缺少静态防线（P1）

- **影响范围**：任何「已开启 `*sql.Tx`/`*ent.Tx` 后调用 `database.WithTenantSQL`」的代码路径。
  池=1 时请求静默挂死（无 error/无日志/无超时）；池=N 时并发占满池，退化为偶发慢。
- **复现步骤**：r25 原缺陷在 `handlers/change.TransitionStatus`：单连接池下点「通过/驳回」，请求永不返回。
  本轮缺陷形态是**防线缺失**：构造任意持有 tx 的函数调用 `WithTenantSQL`，现有门禁不会失败。
- **根因**：r25 只修了已发现的两处调用点；没有静态守卫，后续把池读包进事务会重新引入同类挂死。
- **涉及代码**：`itsm-backend/database/tenant_sql.go`、`itsm-backend/handlers/change/service.go`（已修）；
  守卫落在 `itsm-backend/internal/layering/tx_connection_scope_guard_test.go`。
- **修复**：新增 AST 守卫——函数持有事务句柄（`*sql.Tx`/`*ent.Tx`，或 `BeginTx`/`Begin`/`Tx`/`RawTx` 赋值）
  且同一函数体出现精确命名 `WithTenantSQL` 调用 → FAIL。`WithTenantSQLTx` 不算；注释文本不算。
- **回归**：`TestTxScopeGuardAnalyzerFixtures`（5 阳性 / 5 阴性夹具自证分析器）+
  `TestProductionCodeHasNoTxScopePoolBorrow`（全仓生产文件零违规 + 扫描数下限防假绿）。
- **验收证据**：11 夹具 + 全仓扫描 PASS；反向注入精确命中 `database/zzz_guard_probe_tmp.go:10`
  并 EXIT=1，删除后复绿。命令与结果见 `test-coverage-matrix.md`，PR body 记录注入过程。

## QA-0302 — 潜伏的 22 处池读未纳入事务感知（P2，潜伏）

- **影响范围**：`internal/services/dashboard_repository.go`（3 处）、
  `handlers/cloudsignal/repository_impl.go`/`bridge_repository.go`（19 处）等。
- **复现步骤**：当前均为独立请求路径，**不构成现网缺陷**；把它们包进 `WorkflowTx` 即变成 QA-0301。
- **根因**：`WithTenantSQL` 的契约前提是「调用方没有事务」，无类型系统约束。
- **涉及代码**：上述 22 处调用点；`database.WithTenantSQLTx` 是既有正确形态。
- **修复方案**：不批量改写（避免无关重构）；由 QA-0301 守卫在包事务时阻断，按需逐个迁移。
- **回归**：守卫的阳性夹具覆盖「BeginTx 局部 + 池读」与「RawTx 包装 + 池读」。
- **验收证据**：`grep -rn 'WithTenantSQL(' itsm-backend --include='*.go'` 静态清单。

## QA-0303 — 值班人员确认机制缺失（P0，能力缺口）

- **影响范围**：事件受理到 SLA 计时之间的责任边界。无确认动作即无法证明「故障已被正式受理」。
- **复现步骤**：`handlers/on_call` 存在排班 CRUD，但工作区成熟度矩阵登记「人员确认机制 = L0」，
  未找到确认/拒绝/超时升级入口。本轮仅静态核对，未做浏览器复现。
- **根因**：值班通知只有投递侧，缺人员回执状态机与 SLA 计时联动。
- **涉及代码**：`handlers/on_call/`、`internal/services/notification*`、SLA 计时入口（待定位）。
- **修复方案**：作为独立业务闭环切片实施，需先定审批语义与幂等/审计契约，不并入本轮。
- **回归**：待实现时补「确认→SLA 启动 / 拒绝→退回 / 超时→升级」三态判别用例。
- **验收证据**：本轮**未通过**；`SELECTED_LOOP.md`（工作区未跟踪文件）仅说明已选该闭环，非实现证据。

## QA-0304 — 主工作树并行 WIP 污染提交快照（P1，流程）

- **影响范围**：主工作树 `/Users/heidsoft/Downloads/research/itsm` 当前有 12 个未提交文件
  （`ticket_comment/*`、`datascope.go`、`router/*`、`middleware/ticket_read_scope*` 等）。
- **复现步骤**：在该树提交任一 tracked Go 文件，若其依赖未跟踪的 `ticket_read_scope.go`，
  快照在 CI 全新检出后会编译失败。
- **根因**：多会话共享工作树；没有每轮隔离。
- **涉及代码**：`git status --short` 输出所列文件。
- **修复**：本轮改用独立 worktree（`fix/v4-r30-tx-scope-guard`），从 `origin/main` 拉出；
  不动主工作树任何文件。
- **回归**：PR diff 文件清单核对（`gh pr diff --name-only`）。
- **验收证据**：`git worktree list` 与 PR 文件清单。

## QA-0305 — 场景 A–G 端到端证据缺失（P1，交付）

- **影响范围**：Gate 3 / Gate 6；客户验收无法签字。
- **复现步骤**：`tests/e2e/` 有 74 个 spec，但本轮未执行任何浏览器用例；
  无截图、Trace、Network Log、关键 DB 状态与审计记录的同场景串联证据。
- **根因**：自动化金字塔已有骨架，缺「按场景组织的可重复执行证据包」。
- **修复方案**：后续轮次逐个场景跑真实浏览器并落证据包；禁止直接改数据库代替用户操作。
- **验收证据**：本轮**未通过**，不得标记 E2E Passed。

## 已关闭的历史问题（仅列与本轮相关者）

| ID | 原级别 | 关闭依据 |
|:---|:---|:---|
| r25 变更审批事务内自锁 | P1 | 单连接池判别用例 + 三路反向注入；已并入 main（#224） |
| r23 CMDB↔工单关联跨租户写 | P1 | 写语句自身带租户谓词 + 真实 PG 判别用例；PR #218 OPEN |
| r27 AI 审计日志读面泄露 | P1 | 按 `ai:write` 分段 + 五键信封守卫；已并入 main（#225） |
