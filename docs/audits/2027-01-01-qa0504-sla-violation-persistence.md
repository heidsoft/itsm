# QA-0504 — SLA 违约记录多态身份持久化（ticket / incident / problem）

基线：`origin/main@33c8df02fa5d1d030eaf090684e090654f35b6c3`，
隔离 worktree `/private/tmp/itsm-qa0504-sla-violation`，分支 `fix/qa0504-sla-violation-persistence`。
认领账本会话：`qa0504-sla-violation`。

| 编号 | 严重程度 | 内核 | 主题 | 状态 |
|:--|:--|:--|:--|:--|
| QA-0504 | P0（业务一致性） | K08 SLA | 事件/问题 SLA 违约记录在 PostgreSQL 永不落库：`sla_violations.ticket_id` 挂单表必填外键、未解决唯一索引不含 `ticket_type`，约束错误又被一律当「重复跳过」静默吞掉 | **FIXED（真实 PostgreSQL 17 实证）** |

编号说明：`QA-0493`–`QA-0503` 已被在办 PR / 账本占用，本轮取 `QA-0504`。

## 1. 缺陷事实（真实 PostgreSQL 复现）

`sla_violations` 是多态表：`ticket_type`（`ticket` / `incident` / `problem`）+ `ticket_id`
定位聚合根。生产库 DDL（`output/v20-production-delivery-acceptance-2026-12-30/v20-backup.sql`）
与修复前 ent schema（`ent/migrate/schema.go`）同时存在：

- `ticket_id bigint NOT NULL` + 外键 `sla_violations_tickets_sla_violations FOREIGN KEY (ticket_id) REFERENCES tickets(id)`；
- 未解决唯一索引 `sla_violation_unique_open_idx ON sla_violations (ticket_id, violation_type) WHERE is_resolved = false`（不含 `tenant_id` / `ticket_type`）；
- `sla_violations` 另有从未被写入的 `incident_sla_violations` 可空外键列，问题域没有任何外键列。

写入侧 `SLAMonitorService.createIncidentViolation` / `createProblemViolation` 以
`SetTicketID(inc.ID / pr.ID)` + `SetTicketType("incident" / "problem")` 写入同一列，
并把 `ent.IsConstraintError(err)` 一律返回 `(false, nil)`：

1. **外键失效面**：事件/问题违约写入 `ticket_id=<incident/problem id>`，若没有同 ID 工单
   → PostgreSQL 外键校验失败 → 被吞成 `(false, nil)` → 违约记录永不落库，扫描统计把它
   计入 `ExistingViolations`（伪报「已存在违约」），通知/升级/报表全部拿不到事件/问题违约事实。
2. **跨表同 ID 失效面**：`tickets` / `incidents` / `problems` 各自从 1 起编，首个记录 ID 都是 1；
   即便存在同 ID 工单让外键通过，旧唯一索引 `(ticket_id, violation_type)` 也会把事件/问题违约
   判成与工单违约重复 → 同样落不了库。
3. **串域读取面**：修复前因事件/问题违约落不了库，多处工单口径查询（SLA 扫描预加载、
   监控大屏合规率、SLA 策略合规率、分析摘要、SLA 仓储队列/合规统计/工单统计/合规违规登记）
   都没有按 `ticket_type='ticket'` 过滤；违约真实落库后，跨类型同号记录会被算进工单指标。

修复前 RED（真实 PG 17.10，隔离实例端口 55433，库 `itsm_init_test_sla_violation`）：

```
--- FAIL: TestSLAViolationPersistence_Postgres_IncidentWithoutTicket
    事件逾期必须持久化响应/解决两条违约记录（当前实现外键失败被静默吞掉）
    "[]" should have 2 item(s), but has 0
--- FAIL: TestSLAViolationPersistence_Postgres_TicketIncidentProblemSameID
    incident 违约记录必须真实持久化且不被跨表同 ID 挤占
--- FAIL: TestSLAViolationPersistence_Postgres_UniqueIndexScopedByType
    indexdef ... (ticket_id, violation_type) ... does not contain "ticket_type"
    sla_violations.ticket_id 是多态聚合根 ID，不得保留指向 tickets(id) 的外键
FAIL	itsm-backend/internal/services	2.357s
```

另在独立库 `itsm_qa0504_mig` 模拟存量库直接验证 SQL：

```
PRE  incident violation ticket_id=2 (无同 ID 工单):
     ERROR: violates foreign key constraint "sla_violations_tickets_sla_violations"
PRE  incident violation ticket_id=1 (与工单同 ID):
     ERROR: duplicate key value violates unique constraint "sla_violation_unique_open_idx"
```

## 2. 修复（最小兼容）

- **ent schema**（`ent/schema/slaviolation.go`、`ent/schema/ticket.go`）：删除 `SLAViolation.ticket`
  与 `Ticket.sla_violations` 双向 edge；`ticket_id` 保留为必填整型字段（多态聚合根 ID），
  不再生成指向 `tickets(id)` 的外键。`ent/` 由 `make entgen`（`ENTGEN_MIN_FREE_MB=3500`，
  `schemas=142 staged_files=1012`，15 个文件差分，`go.sum` 未变）重新生成，无手改。
- **SQL 迁移**（`migrations/20270101_sla_violations_polymorphic_identity.sql` + `_down.sql`）：
  `DROP CONSTRAINT IF EXISTS sla_violations_tickets_sla_violations`；
  重建 `sla_violation_unique_open_idx ON sla_violations (tenant_id, ticket_type, ticket_id, violation_type) WHERE is_resolved = false`。
  存量数据：旧唯一索引是新键的超集约束，存量行不可能在新键上重复；若某库从未建过旧索引且已有
  重复，`CREATE UNIQUE INDEX` 显式失败（fail closed），不做静默丢弃。回滚恢复旧索引；不恢复外键
  （修复后事件/问题违约没有同 ID 工单行，恢复外键必然失败，且该外键正是根因）。
- **运营性索引**（`database/database.go`）：`EnsureOperationalIndexes` 的新装定义同步为新键；
  存量库由上述迁移原地重建（`IF NOT EXISTS` 不会改变已有索引定义）。
- **约束错误语义**（`internal/services/sla_monitor_service.go`）：三处
  `ent.IsConstraintError(err) → (false, nil)` 收窄为 `sqlgraph.IsUniqueConstraintError(err)`；
  只有未解决唯一索引的并发重复可幂等跳过，外键/非空等其它约束错误显式返回（扫描循环记 Errorw）。
- **工单口径读取按 `ticket_type='ticket'` 隔离**（违约真实落库后的防串域）：
  - `sla_monitor_service.go`：工单扫描预加载与 `createViolation` 事务内幂等查询加 `TicketTypeEQ("ticket")`；
  - `handlers/sla/repository_impl.go`：`loadSLACohort` 违约队列、合规扫描、`GetTicketStats`、
    `PersistComplianceViolations` 幂等查询加 `TicketTypeEQ("ticket")`；`CreateViolation` 显式写 `ticket_type="ticket"`；
  - `ListViolations`：`WithTicket` edge 随 schema 移除，改为按 `ticket_type` 分表批量补齐
    标题/编号/优先级（tickets / incidents / problems，均限定同租户）；
  - `internal/services/dashboard_service.go`、`sla_policy_service.go`：`HasTicketWith` 改为先取
    同口径工单 ID 集合，再按 `ticket_type='ticket'` 查违约；
  - `internal/services/analytics_service.go`：分析摘要违约查询加 `TicketTypeEQ("ticket")`；
  - `handlers/incident/repository_impl.go`：`CountTenantSLAViolations` 限定 `ticket_type='incident'`，
    避免工单违约计入事件指标。
- **CI 持续门禁**（`.github/workflows/pg-integration-guard.yml`）：新增独立库
  `itsm_init_test_sla_violation` + `ITSM_SLA_VIOLATION_DSN`，独立步骤
  `Verify SLA violation persistence across ticket/incident/problem (QA-0504)`，
  `-run '^TestSLAViolationPersistence_Postgres'` 且零 SKIP 哨兵要求 `PASS=4`。

契约影响：无出站 DTO 字段变化、无权限码变化；新增/变更 schema 对象需启动时执行一次迁移
（ent `Schema.Create` 在升级时也会清理已移除的外键，迁移对跳过 auto-migrate 的库同样生效）。

## 3. 修复后 GREEN（真实 PostgreSQL 17.10）

本机隔离 PG17 实例（Homebrew `postgresql@17`，`/private/tmp/itsm-qa0504-pg`，端口 55433）：
先用修复前 schema 跑出 RED（库中留下旧外键与旧唯一索引），再对同库执行
`migrations/20270101_sla_violations_polymorphic_identity.sql`（**存量升级路径**：
外键 1→0，索引重建为新键），随后跑修复后代码：

```
=== RUN   TestSLAViolationPersistence_Postgres_IncidentWithoutTicket
--- PASS: TestSLAViolationPersistence_Postgres_IncidentWithoutTicket (0.65s)
=== RUN   TestSLAViolationPersistence_Postgres_TicketIncidentProblemSameID
--- PASS: TestSLAViolationPersistence_Postgres_TicketIncidentProblemSameID (0.66s)
=== RUN   TestSLAViolationPersistence_Postgres_NonUniqueConstraintErrorNotSwallowed
--- PASS: TestSLAViolationPersistence_Postgres_NonUniqueConstraintErrorNotSwallowed (0.69s)
=== RUN   TestSLAViolationPersistence_Postgres_UniqueIndexScopedByType
--- PASS: TestSLAViolationPersistence_Postgres_UniqueIndexScopedByType (0.63s)
ok  	itsm-backend/internal/services	2.702s
```

覆盖不变量：

- 事件（无任何工单行）逾期 → 响应/解决 2 条违约真实落库，`NewViolations=2`、`ExistingViolations=0`；
- 工单/事件/问题同 ID=1 且同类型逾期 → 三域各 2 条共 6 条并存；重复扫描 `NewViolations=0`、总数仍 6、`ExistingViolations=6`（严格幂等，不再伪报已存在）；
- 非唯一约束错误（`sla_definition_id` 外键缺失）→ 事件/问题/工单三条写入路径都必须返回错误，不得返回 `(false, nil)`；
- 数据库对象形态：唯一索引含 `ticket_type` 与 `tenant_id`，`ticket_id` 上无指向 `tickets` 的外键。

## 4. 反向验证（中和后必须变红）

| 中和点 | 结果 |
|:--|:--|
| 恢复旧唯一索引 `(ticket_id, violation_type)`（真实 PG `DROP/CREATE INDEX`） | `TestSLAViolationPersistence_Postgres_TicketIncidentProblemSameID` FAIL（incident 违约记录必须真实持久化且不被跨表同 ID 挤占），还原新索引 |
| 代码中和：`sqlgraph.IsUniqueConstraintError(err)` → `\|\| ent.IsConstraintError(err)`（恢复「任何约束错误都当重复跳过」） | `TestSLAViolationPersistence_Postgres_NonUniqueConstraintErrorNotSwallowed` FAIL（`An error is expected but got nil`），`cmp` 还原 `RESTORED_IDENTICAL` |
| 外键面 | 修复前 RED（旧 ent schema）已实证 `IncidentWithoutTicket` 0 条 FAIL；修复后树中手工 `ADD CONSTRAINT` 会被 `enttest.Open` 的 `Schema.Create` 自动清除（同时证明升级时 ent 会清理已移除外键），故不再单独构造 |

## 5. 关联读取面核查（通知 / 升级 / 报表）

- **工单违约通知**：`createViolation` 成功提交前经 `NotifySLABreachedTx` 入箱（仅 `ticket_type='ticket'` 路径）；本次未改变其语义。
- **事件/问题违约通知**：`createIncidentViolation` / `createProblemViolation` 目前**不**入箱通知；`IncidentAlertingService.ProcessSLAViolationAlerts` 在全仓无生产调用方。属于独立能力缺口（非本轮回归），列为后续候选。
- **报表/看板**：`handlers/sla` 监控大屏（`GetSLAMonitoring` 的 `TotalViolations`/`ResolvedViolations` 为租户级全类型计数，符合「违约记录数」口径）；工单合规率/队列/工单统计/分析摘要均改为 `ticket_type='ticket'`，避免事件/问题同号违约串入工单口径；`ListViolations` 分类型补齐聚合根标题/编号/优先级。
- **事件指标**：`CountTenantSLAViolations` 改为 `ticket_type='incident'`，修复前因事件违约落不了库该值只统计到工单违约（语义错误），修复后如实统计事件域违约。

## 6. 残余风险 / 独立发现（未在本轮修复）

1. **事件 `cancelled` 终态不收口 `sla_states`**（同 QA-0503 同构缺口）：`handlers/incident` 的通用更新入口
   允许 `in_progress → cancelled`（`rejectLifecycleStatusViaUpdate` 只拦 `resolved/closed`），
   只写业务状态不写 `sla_states`；PR #539 的扫描过滤只是不再对终态判违约，表里仍留 `active` 半截事实，
   `/incidents/:id/sla` 与逾期视图口径失真。问题域 `resolved/closed` 已收口、无 `cancelled` 状态。
   列为下一轮唯一最高优先级候选（建议 QA-0505，与 PR #539 的 `SettleTerminalTx` 同模式补齐）。
2. 事件/问题违约通知入箱未接线（见 §5），属于能力缺口，不是本轮缺陷。
3. `docs/quality/defect-backlog.md`、`docs/quality/test-coverage-matrix.md` 被并行会话认领
   （`qa0502-cmdb-reltype` / `v25-rule-cond`），本轮未写入台账，本文件即等价证据记录。

## 7. 验证命令与结果

| 检查 | 命令 | 结果 |
|:--|:--|:--|
| 真实 PG 守卫 | `ITSM_SLA_VIOLATION_DSN=... go test ./internal/services/ -run 'TestSLAViolationPersistence_Postgres' -count=1 -v` | **PASS**（4/4，PG 17.10） |
| SLA 仓储/处理器回归 | `go test ./handlers/sla/ -count=1` | **PASS** |
| 迁移守卫 | `go test ./migration/ -count=1` | **PASS** |
| 分层棘轮 | `go test ./internal/layering/ -count=1` | **PASS** |
| 事件处理器回归 | `go test ./handlers/incident/ -count=1` | **PASS** |
| 服务层相关回归 | `go test ./internal/services/ -run 'SLA\|Violation\|Dashboard\|Analytics\|Policy\|Incident\|Problem\|Compliance' -count=1` | 见交付报告 |
| 全仓构建 | `go build ./...` | **PASS** |
| ent 生成一致性 | `make entgen`（隔离暂存 + SHA-256 同步） | 15 文件差分，`go.sum` 未变 |
| 格式 | `gofmt -l <改动文件>`、`git diff --check` | 无输出 |
