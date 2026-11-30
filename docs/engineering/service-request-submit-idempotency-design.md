# 服务申请提交幂等设计（CloudMesh Product Hardening V3.0 · 第 15 轮）

> Status: current
> 基线：`origin/main@1c4c3b26f`；隔离分支 `fix/sr-submit-idempotency-v3`

## 1. 问题（真实缺口，已在基线取证）

`POST /api/v1/service-requests`（`service_request:write`）的完整写路径 Handler → Service → Repository
**没有任何幂等键或查重**：

- DTO `CreateServiceRequestRequest`、领域实体 `ServiceRequest`、Ent schema `service_requests`
  三层均无 `requestKey` 字段；schema 的 5 个索引全部非唯一。
- Service 每次调用都新建 `newReq` 与审批链；Repository 两次落库得到两个不同 ID。
- outbox 的 `IdempotencyKey = service_request:<saved.ID>:workflow:start` 依赖**新记录 ID**，
  每次提交必然不同；既有测试 `TestCreateWithWorkflowCommand_MultipleCreatesProduceDistinctCommands`
  明确锁定这一点。
- `middleware.RequestIDMiddleware` 的 `X-Request-Id` 只做追踪注入，不查重、不短路，handler 未消费。

危害链：同一用户重复提交 → 两条独立 SR → 各自审批到 `security_approved` →
各自 `POST /:id/provision` → `CreateTaskFromServiceRequest` 各自建 task → worker 调云 provider
**真实重复开机器、重复计费**。所有既有 CAS 守卫（`security_approved → provisioning`、
`ExecuteTask` 原子领取）都只在**单条 SR / 单个 task** 粒度生效，跨重复 SR 无效。
这是第 14 节第一优先级的「数据损坏 + 费用」问题，不是演示缺陷。

## 2. 目标与范围

目标：客户端显式提交幂等键 `requestId`，服务端在数据库层原子判重——
同一 `(tenant_id, requester_id, request_key)` 的重复提交只落一行，返回**同一条申请**，
不产生第二条审批链、第二个 outbox 命令、第二个交付任务。

范围（**一个可独立验收的任务**）：
- 仅 HTTP 创建入口 `POST /api/v1/service-requests`。
- 仅新增提交幂等；不改审批、撤回、交付、状态机、权限码、路由。
- BPMN `create_request` 内部入口（`service/bpmn/service_request_handler.go`）本轮不动：
  它由流程引擎按 task 驱动、非用户双击场景，且改它要跨 layering 域，单轮不贪多（见遗留）。

## 3. 设计方案

### 3.1 幂等键来源

- 请求体新增 `requestId string`（`binding:"omitempty,max=128"`），**兼容期可选**：
  未提交的旧客户端行为完全不变（仍每次新建）。
- 前端提交时生成稳定 UUID（一次提交会话内复用），重试/双击携带同一个 `requestId`。
- 不做内容指纹 / 时间窗去重：会误杀用户合法的重复申请（同服务、同标题可能确实要申请两次）。

### 3.2 数据库层唯一约束（单一真源）

`ServiceRequest` schema 新增：

```go
field.String("request_key").Optional().Nillable().MaxLen(128)
index.Fields("tenant_id", "requester_id", "request_key").Unique()
```

- `Optional+Nillable`：存量行 `request_key = NULL`。PostgreSQL/SQLite 的 UNIQUE 索引
  允许多个 NULL（NULL 互不相等），故加索引不会撞历史数据、不需要数据回填。
- 部分唯一键含 `tenant_id`：跨租户同名 `requestId` 互不冲突（租户隔离硬要求）。
- 含 `requester_id`：不同申请人的 `requestId` 互不冲突。
- 空串 `requestId` 在 normalize 阶段归一为 nil（不落唯一键），避免空串被当成一个全局键。

索引由 ent `Schema.Create` 的 diff 管理（与所有既有 schema 一致）：
- 空卷新装：ent 直接建带唯一索引的表；
- 存量安装：`Schema.Create` 加列加索引；因 NULL 不冲突，无需额外回填 migration。
**不新增手写 SQL migration**，避免与 ent 索引重复导致「空卷首装」门禁失败（历史 TD 教训）。

### 3.3 原子判重（关键：不用「先查后插」）

借鉴 `commandbus.EnqueueTxIdempotent` 已验证模式：事务内先查后插在并发下会双插，
输的一方撞唯一约束并让整事务进入 `25P02 aborted`（连坐回滚审批链）。
因此两条 Create 路径统一用**Ent 的 `OnConflictColumns(...).Ignore()`**（生成
`INSERT ... ON CONFLICT (tenant_id, requester_id, request_key) DO NOTHING`）原子判重：

1. 带 `request_key` 时：`create.OnConflictColumns(request_key 唯一索引列).Ignore().Save(ctx)`。
   - `RowsAffected`/返回行存在 → 本次真正插入，继续建审批链/outbox 并提交；
   - 冲突被忽略 → 该行已存在，回查既有 SR 并返回（**零审批链、零 outbox、零 task**）。
2. 不带 `request_key`（旧客户端）：走完全不变的既有路径。

> 实现落地时以 ent v0.14.6 实际生成的 `OnConflict` API 为准；若 ent 无法对 Nillable 唯一索引
> 稳定返回「是否插入」，退回事务内原生 SQL `INSERT ... ON CONFLICT DO NOTHING RETURNING id`
> 再回查，语义等价。DB 方言差异用真实 PG + SQLite 双测覆盖。

### 3.4 Handler 响应语义

- 命中幂等：返回**既有申请**的 DTO（与首次创建同形状），HTTP 200 + `code=0`；
  客户端拿到的 `id` 与首次一致，可对账。
- 不新增错误码、不改 `failServiceRequest` 映射。
- 不泄露「这是对他人的重复提交」：`recordId` 含 requester 维度，跨申请人不冲突。

### 3.5 不变式

- I1 幂等：同一 `(tenant, requester, requestId)` 连续/并发 N 次提交，DB 只 1 行、1 审批链、1 outbox 命令。
- I2 兼容：不带 `requestId` 的提交行为逐字不变（含既有 outbox 键测试）。
- I3 隔离：不同租户 / 不同 requester 的同名 `requestId` 各自独立创建。
- I4 无副作用扩散：命中幂等时不写 approvals、不入 outbox、不建交付任务。
- I5 稳定标识：`requestId` 仅作幂等键，不进入 `form_data` 展示、不改请求编号规则。

## 4. 权限安全分析

- 路由与权限码零变更（`service_request:write`），不扩大授权面。
- `tenant_id` 与 `requester_id` 均从认证上下文取（非请求体），客户端只能影响 `requestId`，
  无法借幂等键跨租户读写他人申请：唯一键含这两个服务端字段，命中只会返回**自己**的既有申请。
- 不引入提权、不自动批准、不创建虚假主体。

## 5. 兼容与回滚

- 兼容：`requestId` 可选，旧客户端零感知；存量 NULL 行不受唯一约束影响。
- 回滚：删除字段/索引的 ent schema 改动并重生成；无任何业务数据迁移需要逆向。
  已提交幂等键的行在回滚后仅失去去重保护，历史数据保持有效。

## 6. 遗留（本轮明确不做）

- BPMN 内部 `create_request` 入口的幂等（跨域，另轮）。
- 提交幂等键的过期清理策略（当前永久保留，按申请保留期自然归档）。
- 禁用审批组成员的运行时口径（历史登记的另一 P0，另轮）。
