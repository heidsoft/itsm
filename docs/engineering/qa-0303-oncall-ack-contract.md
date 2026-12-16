# QA-0303 值班人员确认回执 — 三态状态机契约设计

> 状态：**契约已定（design-only），实现未开始**
> 目标缺陷：`docs/quality/defect-backlog.md` QA-0303（P0 能力缺口，登记于 r 早轮次）
> 本文只固化语义/幂等/审计/隔离契约，不含代码。实现切片见 §8。
> 定稿依据：`origin/main` 实际代码核验（2026-12-12），非推测。

---

## 1. 现状证据（代码锚点，非文档转述）

| 事实 | 证据 |
|:---|:---|
| `handlers/on_call/` 仅 3 文件 | `handler.go` / `service.go` / `service_test.go` |
| 只有排班 CRUD + 当前值班人解析 | `handler.go` 路由：schedules ×5、shifts ×4、current ×1，无 acknowledge |
| 无回执实体 / 无表 | `ent/schema/` 无 acknowledgement；迁移 `20260824/20260825` 仅 `on_call_schedules` / `on_call_shifts` |
| 无对应权限码 | `internal/authz/catalog.go:193-194` 仅 `on_call:read` / `on_call:write` |
| 派单是天然挂点 | `email_intake/orchestrator.go:315-330`：`CurrentResolver` → `assigneeID` → `incidentService.CreateFromEmail` |
| SLA 当前"创建即启动" | `incident/service.go` 经 `slaMonitor`（`sla_states`）绑定；`sla.Store` 成熟（Pause/Resume/Reopen/RecordResolution） |
| 通知只有投递侧 | `on_call` 无回执读取/写入；`notification` 域只负责消息投递 |

**结论**：QA-0303 的复现成立——"排班存在、回执不存在"，值班人被派单后无任何"我已知晓/我拒绝/超时升级"的正式动作，无法证明故障被受理，SLA 责任边界悬空。

---

## 2. 三态语义（核心契约）

回执对象绑定一个**派单事件**（当前首选 `incident` 创建时的 `assigneeID`）。状态集合为闭集，禁止扩展别名：

| 状态 | 含义 | 进入条件 | SLA 联动 |
|:---|:---|:---|:---|
| `pending` | 已通知值班人，待回执 | 派单成功即创建（同事务） | **计时暂停**（见 §5） |
| `acknowledged` | 值班人确认受理 | 被指派人显式确认 | **启动/恢复计时** |
| `declined` | 值班人拒绝 | 被指派人显式拒绝 | 保持暂停，触发升级 |
| `escalated` | 超时自动升级 | 超过 ack 时限未回执 | 保持暂停，改派上一级并重开 pending |

终态为 `acknowledged`；`declined` / `escalated` 通过"改派 → 新建 pending 回执"重入循环，不在原回执上做状态回退（避免一次回执多次确认的历史污染）。

### 2.1 合法转换（唯一事实源 = 状态机函数，不散落 if/switch）

```
pending --ack(actor=assignee)--> acknowledged
pending --decline(actor=assignee, reason)--> declined
pending --timeout(scheduler)--> escalated
```

任何其它组合（如 `acknowledged → declined`、`pending → pending`、非被指派人 ack）一律返回**业务错误 409 + 稳定错误码**，不得静默成功（fail-closed，对齐仓库状态机 CAS 语义）。

---

## 3. 幂等契约

1. **业务唯一键**：`(tenant_id, target_type, target_id)` 唯一。同一派单事件只能有一条回执行；重复派单不得产生第二条。
2. **乐观锁**：回执行带 `version`，ack/decline 必须携带 `expected_version`；并发双确认只有一个成功，另一个 409。
3. **超时与人工竞争**：`timeout` 与 `ack` 同时到达时，以数据库行锁 + version CAS 的先后为准；若 ack 先落库，scheduler 的 timeout 必须识别终态并跳过（迟到回调不得改写 `acknowledged`）。
4. **重复回调**：Webhook/通知回执重投，凭唯一键 + version 判重，返回当前状态而非报错（读幂等）。

---

## 4. 审计契约

每次状态转换写一条 `audit_logs`，`resource = on_call_acknowledgement`，并记录：

- `actor_id` / `actor_role`（人或 Agent 身份，区分自动升级与人工确认）
- `target_type` / `target_id` / `tenant_id`
- `from_status` / `to_status` / `expected_version` / `actual_version`
- `policy_version`（风险/升级策略版本）
- `decided_at`（RFC3339）、`reason`（decline 必填）、`trace_id`

**禁止**把审计日志当状态存储：状态以回执行为唯一事实源，审计只做证据链（对齐仓库 "sla_states 为权威、实时状态只收紧" 的既有范式）。

---

## 5. SLA 联动边界（需产品签字的关键决策）

> 🔴 这是 QA-0303 停滞 10+ 轮的根因：不是技术做不到，而是**改变 SLA 起算点会改变所有统计口径**。

- 现状：事件/工单创建时即绑定并启动 SLA（`slaMonitor` → `sla_states.first_response_at` 等相关字段）。
- QA-0303 要求"确认后计时"，意味着 `pending` 期间不应计入响应时长。这与报表、达成率、升级告警的现有口径直接冲突。

**两个方案，实现前必须选一（本契约不替代产品决策）：**

| 方案 | 语义 | 影响面 | 适用 |
|:---|:---|:---|:---|
| A（保守，推荐先落地） | 保持"创建即启动"；回执只做责任凭证 + 拒绝/超时升级，不改 SLA 起点 | 零报表口径变更，纯增量 | 先闭环"有人确认"能力，不碰统计 |
| B（完整） | `pending` 期间 SLA 暂停，确认后恢复；需定义暂停时长是否计入、跨工作日历如何处理 | 改 `sla.Store` 语义 + 全部 SLA 报表口径 + 回归基线 | 产品明确要求"未确认不计时"时 |

**默认按方案 A 实施**（能力缺口优先闭环，统计口径不变）；方案 B 单独立项并附口径变更公告。任何方案都不得"无样本展示 0% 达成率"。

---

## 6. 租户隔离与权限契约

1. **行级**：所有读写强制 `tenant_id` 谓词（回执行 + 关联的 incident/工单）。
2. **边级**：确认/拒绝仅允许 `target` 的当前 `assignee_id`，且该用户 `tenant_id` 匹配、`active=true`（复用 `validateShiftAssignment` 的成员语义）。
3. **跨租户**：不存在/跨租户统一返回 404（与不存在同形态，不泄漏存在性）。
4. **权限码**：新增 `on_call:acknowledge`（resource=`on_call`, action=`acknowledge`）；路由注册后必须跑 `go run ./cmd/authz-gen` 同步 `rbac_precheck_gen.go`，否则 `TestPrecheckMapIsFresh` 红；新增带 `@Router` 注解的 handler 必须跑 `make swagger-gen`。
5. **Agent 调用**：若由 Agent 触发确认，须走 HITL（高风险动作人工审批），不得因 Agent 有 `on_call:acknowledge` 就自动放行。

---

## 7. API 契约（草案）

| 方法 | 路径 | 权限 | 说明 |
|:---|:---|:---|:---|
| GET | `/api/v1/on-call/acknowledgements` | `on_call:read` | 列表（按 target/状态/时间过滤，租户内） |
| GET | `/api/v1/on-call/acknowledgements/:id` | `on_call:read` | 详情 |
| POST | `/api/v1/on-call/acknowledgements/:id/ack` | `on_call:acknowledge` | 确认（body: expectedVersion） |
| POST | `/api/v1/on-call/acknowledgements/:id/decline` | `on_call:acknowledge` | 拒绝（body: expectedVersion, reason 必填） |

`pending` 回执由派单服务在同事务内创建，不暴露对外创建接口（避免外部伪造回执）。

---

## 8. 实施切片与验收标准（下一轮可直接执行）

**Slice A — 领域内核（后端，不含 SLA 改口径）**
- schema + 手写迁移 SQL（遵循 "禁跑 generate、迁移一律 SQL"）；状态机函数 + 单测（三态 + 非法转换 + 幂等 + version CAS）。
- 验收：`go test ./handlers/on_call/` 全绿；中和状态机守卫后非法转换用例精确红（反向验证）。

**Slice B — API + 隔离**
- 4 条路由 + RBAC + authz-gen + swagger-gen；真实 SetupRoutes+JWT+ent 集成测试（本人 ack 200、他人 ack 409、跨租户 404、重复 ack 幂等、decline 缺 reason 400）。
- 验收：docs-gate 8/8、layering、error-leak ratchet 全绿。

**Slice C — 派单接线 + 超时升级**
- `orchestrator.Confirm` 同事务创建 pending 回执；定时器扫超时 → escalated → 改派。
- 验收：迟到 ack 不改写 escalated；多 worker 并发领取只有一个升级成功。

**Slice D — 前端 + 浏览器验收**
- 值班工作台回执入口；截图留档；不做"TS 编译通过即完成"。

> 未通过 Slice A–D 全部验收前，QA-0303 保持 P0 未闭合，不得在成熟度矩阵标 L4/L5。

---

## 9. 本轮为何不写实现代码

- 该缺口是 L0 能力建设，需新表 + 新权限码 + 状态机 + 派单接线 + 前端，非"最小安全修复"，单轮强行写半成品会让"接口存在"被误当成"功能完成"——违反 V4.0 §2/§21。
- SLA 起算点（§5）未获产品签字，擅自改口径会污染所有 SLA 报表。
- 并行协议：在途 5 个 PR 全卡人工审批（仓库禁自批），再加一个半成品 PR 只会放大交付瓶颈。

本轮交付的是**契约**（解除"需先定契约"这一停滞根因），实现待产品对 §5 拍板后按 §8 切片推进。

---

## 附录：QA-0333 — API 响应 JSON 契约（camelCase）

`Acknowledgement` 结构体是所有回执端点（列表 / 详情 / 确认 / 拒绝）的 HTTP 响应 DTO，其 json tag 属契约一部分：必须与前端 `OnCallAcknowledgement`（`itsm-frontend/src/lib/services/emailIntakeService.ts`）逐字段 camelCase 对齐。新增或修改字段时须同步三处：① 结构体 json tag；② 前端类型；③ `acknowledgement_json_contract_test.go` 的 `wantKeys` / `pascal` 断言。缺 tag 会让 Go 输出 PascalCase，前端读到 undefined，值班回执 UI 退化（V4.0 r102 / QA-0333，见审计报告 §21）。
