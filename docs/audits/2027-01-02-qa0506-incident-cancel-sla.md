# QA-0506 审计报告：事件取消终态与 SLA 生命周期同事务收口

- 日期：2027-01-02
- 基线：`origin/main` `c7bc8777c`（V2.3 起点）→ 开发基线 `abc91a64a`（PR #542 head，QA-0504，依赖叠加）
- 分支：`fix/qa0506-incident-cancel-sla`
- 隔离环境：本机 PostgreSQL 17（`/private/tmp/itsm-qa0504-pg`，端口 55433，独立库 `itsm_init_test_incident_cancel`）
- 关联：QA-0503（终态工单同事务收口，#539 已合）、QA-0504（三域违约落库，#542 OPEN 全绿）

## 1. 前置检查（V2.3）

- `origin/main` 最新 `c7bc8777c`（QA-0505 编号已被 PR #541「BPMN 历史实例按绑定定义版本展示」占用并合入，本任务候选缺陷改用 **QA-0506**）。
- 开放 PR：#544/#543/#542 CLEAN；#538/#535/#534/#533/#532/#529 DIRTY；#531/#493 BLOCKED。
- **PR #542（QA-0504）**：全部 30 项 CI SUCCESS（含 Real PostgreSQL integration guards），MERGEABLE/CLEAN，唯一评审为 Codex 自动回执无实质发现。仍未合并，等待合并授权（按协作口径由用户自行合并）。
- 认领冲突：近 2 天活跃会话（k12-*、c11-history-02、v17-automation-round7）无人认领 incident/SLA 后端路径。本会话认领 id `qa0506-incident-cancel-sla`。
- 本机资源：隔离 PG17 :55433 存活；Docker 29.6.1 可用；与并行会话（itsm-k13、v17-r7/r8 构建中）共享主机构建资源，本轮构建改用 `GOFLAGS=-p=2 GOMAXPROCS=2 GOMEMLIMIT=2GiB` + 独立 `GOCACHE=/private/tmp/qa0506-gocache` 避让。

## 2. PR #542 独立复核（A–E）

A. **数据库迁移**：全新安装由 `EnsureOperationalIndexes` 落新形态唯一索引；存量升级迁移删除单表外键并重建索引，对带旧外键+旧索引的真实 PG 库实测通过；down 迁移恢复旧索引、不盲目恢复外键（修复后事件/问题违约没有同 ID 工单行），迁移测试断言该行为。DDL 为索引重建（CREATE UNIQUE INDEX CONCURRENTLY 语义范围内的列级操作），锁窗口与工单可用性风险已在迁移测试与 C.6 门禁覆盖。Ent Schema 与运营索引一致（Ent generated code drift / Docs Gate CI 绿）。

B. **多态引用完整性**：移除外键后 `ticket_type + ticket_id + tenant_id` 共同确定资源身份（INV-07）。删除聚合根为软删（`DeletedAtIsNil` 全覆盖），历史违约保留为不可见记录而非孤儿——与「历史违约不得静默删除」（INV-05）一致；硬删除路径不产生新违约面。未发现 P0 阻断。

C. **幂等错误识别**：三处吞错已收窄为 `sqlgraph.IsUniqueConstraintError`；`sla_violations` 上的唯一约束仅有未解决部分唯一索引（(tenant_id, ticket_type, ticket_id, violation_type) WHERE is_resolved=false），其余约束为 id 主键（不参与业务插入），不存在「其他唯一冲突被误当重复扫描」的面。反向验证（#542 轮）已证非唯一约束错误会上抛。

D. **查询一致性**：#542 已把工单口径读取全部按 `ticket_type='ticket'` 隔离（SLA 扫描预加载/幂等查询、监控大屏合规率、SLA 策略合规率、分析摘要、SLA 仓储队列/统计/登记），事件指标限定 `ticket_type='incident'`；`ListViolations` 按 ticket_type 分表批量补齐聚合根信息。本轮复核未发现遗漏消费路径；导出/报表未见直接消费 `sla_violations` 的独立面。

E. **历史数据影响**：修复前事件/问题违约从未落库——**不存在可回填的真实历史违约数据**；未合并前已终态的事件/问题，其违约事实永久缺失（扫描端排除终态，不会再生成）。可行性结论：不可伪造、不可回填，只能接受该历史窗口缺失并记录于此。修复后新违约按真实 deadline 落库（`violation_time` 锚定 deadline 而非扫描时刻）。

## 3. QA-0506 缺陷本体

### 3.1 根因与完整生产调用路径

事件状态机（`common/constants.go` `incidentStatusTransitions`）允许 **8 个状态进入 cancelled**（new/acknowledged/assigned/in_progress/triaged/escalated/on_hold/resolved）。resolved/close/reopen 在 QA-0340 已收编为专用生命周期动作（同事务收口 SLA：`RecordResolutionInTx` / `ReopenInTx`），但 `rejectLifecycleStatusViaUpdate` 只拦 resolved/closed，**cancelled 不在名单**，两条生产入口裸写业务状态：

```
入口 1：PUT /incidents/:id 与 /:id/status（router/incident_routes.go:21,61）
  → IncidentHandler.Update（handler.go:1161，绑定 dto.UpdateIncidentRequest）
  → handlers/incident Service.updateIncident（service.go:671）   ← 旧：仅白名单校验 + repo.Update 裸写
  → EntRepository.Update（非事务单语句）                          ← 无 SLA 回写、无专用审计

入口 2：internal IncidentService.UpdateIncident（incident_service.go:680，dto 形态）
  → 生产调用方：incident_rule_engine StatusChangeAction（自动化规则可置任意状态含 cancelled，
    且构造 NewIncidentService(client, logger, nil) 传 nil slaSvc——连既有 resolve 收口也会被跳过）
  → alertpromotion promoter；incident_service 内部自动化动作
```

后果：`sla_states`（aggregate_type=incident）永久停留 `active`/`paused`——事件已终态而 SLA 仍在计时的半截事实。消费面：`GET /incidents/:id/sla` 与 IncidentResponse 的 SLA 读模型（sla_states 为权威源，内联字段仅降级 fallback）、`BatchGetSLAStates`、看板/合规分母、`resolutionStatus` 的到期判定。扫描端（QA-0503 已排除终态）不再产生新违约（INV-04 扫描侧成立），但 SLA 生命周期从未「收口」。

被破坏的不变量：**INV-01**（终态与 SLA 生命周期不一致）、**INV-02**（业务状态更新与 SLA 收口非原子）、**INV-08**（200 返回不代表 SLA 事实可靠持久化）；并发/失败路径还威胁 INV-03/06。

### 3.2 状态转换矩阵（真实代码提取，§4）

| 转换（from → to） | 入口 | SLA 启动/暂停/恢复/重算/终止 | 历史违约 | 审计 | 异步事件 | 事务原子 |
|---|---|---|---|---|---|---|
| new/acknowledged/assigned/in_progress/triaged/escalated/on_hold → **cancelled** | PUT /:id 与 /:id/status；internal UpdateIncident（规则引擎 StatusChangeAction / alertpromotion） | **终止（修复前：无任何处理，sla_states 留 active/paused ❌）** | 保留 | 修复前仅笼统 update 事件 ❌ / 修复后专用 cancellation 事件 ✅ | BPMN 桥接 advance("cancel")（actorID≤0 有防御） | 修复后与 SLA 收口同事务 ✅ |
| → resolved | 专用 POST /:id/resolve | 终止（RecordResolutionInTx，met/breached） | 保留 | resolution 事件 | BPMN advance("resolve") | ✅ 同事务 |
| resolved → closed | 专用 POST /:id/close | 不再动（resolve 已收口） | 保留 | closure 事件 | BPMN advance("close") | ✅ |
| resolved/closed → in_progress（reopen） | 专用 POST /:id/reopen | 恢复计时（ReopenInTx，deadline 不变） | 保留 | reopen 事件 | BPMN advance("reopen") | ✅ |
| → on_hold（pending 等价） | PUT /:id/status | **不自动暂停**；暂停是显式动作 PUT /:id/sla/pause（sla_states paused）——既有领域契约（QA-0340 系列）确立的产品决策，本轮不改动 | 保留 | update 事件 | — | 暂停动作独立事务 |
| 优先级升级/escalated | Escalate | 工单域有 EscalateRepriceTx 重算；事件域升级不改 SLA 定义与 deadline（既有决策，未改动） | 保留 | escalation 事件 | — | ✅ |
| closed / cancelled | — | 终态，白名单空，不允许转换 | 保留 | — | — | — |

既有业务规则保留：pending 自动暂停、优先级升级按原起算点重算、重算保留已累计暂停时长（工单域机制原样，未动）。事件域的暂停是显式动作而非状态联动——依据现有领域契约确认，非本轮引入。

### 3.3 修复（最小、同构复用）

1. **新增 `IncidentService.CancelIncident`**（internal/services/incident_service.go）：与 ResolveIncident 同构——Tx → 租户/软删过滤读取 → 重复取消幂等早退 → 白名单校验 → CAS 写 cancelled（VersionEQ + AddVersion(1)）→ **同事务** `RecordResolutionInTx(ctx, tx, tenantID, "incident", id, now)`（met/breached + resolved_at，paused 行按暂停时刻判定，无绑定行合法跳过）→ 专用 `cancellation` 审计事件（user/system 双来源）→ BPMN 桥接 advance("cancel") → Commit。
2. **入口 1（handlers/incident）**：`updateIncident` 的 cancelled 转换委托 `productionService.CancelIncident`（接口 `IncidentProductionService` 新增方法，contracts.go）；取消是纯状态动作，与其他字段编辑混合提交整单 409 拒绝（`incidentUpdateHasFieldEdits`）；`productionService` 缺失 fail closed。
3. **入口 2（internal UpdateIncident）**：cancelled 转换同样拒绝混合编辑（`updateIncidentRequestHasFieldEdits`）并委托 `CancelIncident`（system actor，userID=0，BPMN 桥接对 actorID≤0 已有防御）。
4. **规则引擎 SLA 装配**（incident_rule_engine.go + bootstrap/app.go）：`NewIncidentRuleEngine(client, logger, ticketSLAService)`，slaSvc 贯穿 5 个动作构造——此前动作内 `NewIncidentService(client, logger, nil)` 传 nil，规则驱动的事件取消（乃至 resolve）连既有 SLA 收口都会被静默跳过。
5. 无 schema/路由/权限码/API 契约变更（409 拒绝为消息级语义，响应字段集合不变）。

## 4. 验证证据（真实 PostgreSQL 17，隔离库 itsm_init_test_incident_cancel）

守卫：`itsm-backend/handlers/incident/incident_cancel_sla_postgres_test.go`（4 例，经真实 gin 路由 + `handlerctx.ResolveTenantID` 契约中间件键路，DSN=ITSM_INCIDENT_CANCEL_SLA_DSN）。

- **RED**（修复暂存，基线 origin/main `c7bc8777c`）：4/4 FAIL —— `sla_states 仍无 resolved_at（QA-0506 本体）`、`取消事件不得与其他字段编辑混合提交（期望 error 得 nil）`、`并发取消终局 sla_states 必须收口（INV-06）`、`SLA 收口被阻塞时取消必须失败（期望 error 得 nil）`。
- **反向验证（在最终基线 abc91a64a 上中和）**：两处委托分支 `if false &&`（可编译），4/4 FAIL，随后 `cp`+`cmp` 逐字恢复 BYTE_IDENTICAL、中和标记 0 处。
- **GREEN**（abc91a64a + 修复，带 vet）：4/4 PASS、零 SKIP。覆盖：T01–T03（HTTP 入口取消 + met/breached 双分支收口）、T04/T05（扫描零新增违约）、T06（历史违约保留）、T07（跨域同 ID 工单 SLA 不受影响，夹具强制 ticket.id==incident.id）、T08（跨租户不受影响）、重复取消幂等（首次时间戳不改写）、专用 cancellation 审计事件、SQL 直查双确认（incidents.status / sla_states.resolved_at）、规则引擎第二入口（混合编辑拒绝 + 纯取消收口）、并发取消×3 与扫描确定性屏障（终局收口恰好一次、违约不重复）、SLA 回写行锁阻塞→3s 超时→整单回滚（状态/版本不变）→锁释放重试成功。
- **回归**：`go build ./...` ✅；`handlers/incident` 全包 + `internal/layering` ✅；`internal/services`（Incident|SLA|Rule|Cancel|Problem|Ticket 过滤）✅；gofumpt v0.7.0 ✅；`git diff --check` ✅。

## 5. CI 接入

`.github/workflows/pg-integration-guard.yml`：新增独立库 `itsm_init_test_incident_cancel` + 环境变量 `ITSM_INCIDENT_CANCEL_SLA_DSN` + 守卫步骤（零 SKIP 哨兵，PASS=4）。与 #542 的 `itsm_init_test_sla_violation` 并列（本分支叠加于 #542 head 之上，冲突已合并）。

## 6. 前端验收（§9）

- 消费路径核实：`IncidentAPI.updateIncidentStatus` → `PUT /api/v1/incidents/:id/status`（`IncidentDetail.tsx:271` 现用于重开，status-only 载荷与新语义兼容）；事件列表 `cancelled` 状态渲染存在（IncidentList.tsx:94）；SLA 字段由后端 IncidentResponse / `/incidents/:id/sla` 供给（sla_states 权威，修复后取消即收口，不存在前端自行推导）。
- 真实浏览器验收：**NOT_RUN**（本轮未起完整前后端栈；后端契约已由真实 PG + 真实路由覆盖）。无前端代码改动。

## 7. V2.4 只读预研：SLA 违约通知链路（§10）

- `ProcessSLAViolationAlerts`（incident_alerting_service.go:846）：**全仓无生产调用方**（仅定义）；收件人硬编码（`manager@company.com` 等），不消费真实接收者。
- 真实通知链路：仅工单域 `createViolation` 在事务内 `NotifySLABreachedTx` 入箱（TxOutbox，幂等/回滚语义有测试）；**事件/问题违约落库后不入箱**——QA-0504 修复后违约可真实持久化，但通知仍缺位。
- V2.4 独立候选：统一三域违约通知入箱（复用 TxOutbox），移除/收编 `ProcessSLAViolationAlerts` 孤儿实现，补 Worker 恢复/重复投递/租户隔离/失败可观测性验证。

## 8. NOT_RUN 与残余风险

- 真实浏览器验收 NOT_RUN（见 §6）。
- `PUT /incidents/:id/status` 对「已取消事件再提交 cancelled」走普通字段更新路径（版本 +1、笼统 update 审计），SLA 收口幂等不受影响；后续可考虑收敛为显式幂等语义（低优先）。
- 事件内联 SLA 字段（`sla_status`/`sla_paused_at`）未随取消对齐——读模型权威源为 sla_states，内联仅为无行时降级；保留既有 resolve 路径同口径（不动）。
- mixed-edit 409 是行为收紧：状态变更到 cancelled 且同请求携带其他字段编辑的调用方（若存在）需拆分请求；前端未发现该形态调用。

## 9. 交付状态

- 修改文件（8）：`internal/services/incident_service.go`、`internal/services/incident_rule_engine.go`、`internal/bootstrap/app.go`、`handlers/incident/service.go`、`handlers/incident/contracts.go`、`handlers/incident/incident_cancel_sla_postgres_test.go`（新增）、`.github/workflows/pg-integration-guard.yml`、`internal/services/incident_automation_service_test.go`（构造器签名适配）。
- 分支叠加于 #542（abc91a64a）：**合并顺序依赖 —— #542 先合**。
- 未经授权未合并、未部署；worktree `/private/tmp/itsm-qa0506-incident-cancel` 与隔离 PG 保留供复验。
