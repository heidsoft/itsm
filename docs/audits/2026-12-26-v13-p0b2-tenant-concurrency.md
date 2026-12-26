# V13.3 P0-B2 租户生命周期并发一致性 — 审计、RED、修复与验收（进行中）

- 日期：2026-12-26
- 章程：CloudMesh ITSM V13.3 — P0-B2 租户生命周期并发一致性专项
- 基线：origin/main `039b1d1e1`（含 #437 QA-0447、#439 QA-0435）
- 分支：`fix/v131-p0b2-tenant-tx`（worktree `.worktrees/p0b2-tenant-tx`，干净隔离）
- 认领：`claude-v13-p0b2-20261226`（tenant_service.go / user_service.go / handlers/tenant/handler.go / 新增 PG 守卫 / pg-integration-guard.yml）
- 前置核实：P0-B2 目标文件在共享认领板**无人认领**（g2-spine 认领 ticket 域四文件，零交集）；QA-0447 已合并（56f56baa9）+ CLOSED_VERIFIED；#442 证据归档 PR 开放中（CI 跑动，绿后请求人工授权合并）

---

## Phase 1 审计（真实代码，全部文件位置可复核）

### 1.1 DeleteTenant 调用链（internal/services/tenant_service.go:425）

```
HTTP DELETE /api/v1/tenants/:id
  → handlers/tenant/handler.go DeleteTenant
      ensureTenantScope（跨租户 403，QA-0447 验证保持）
      blockIfLockingSystemTenant（default 租户 409）
      → TenantService.DeleteTenant
          ① s.client.Tenant.Query().Where(ID).First            —— 状态读取（自动提交快照）
          ② deleted 终态复检 → 409（QA-0447 引入）
          ③ s.client.User.Query().Where(tenant_id=X, Not username hasPrefix system-baseline-).Count
                                                              —— 用户守卫（自动提交快照）
          ④ s.client.Tenant.UpdateOneID(X).SetStatus("deleted") —— 终写（自动提交）
      → h.recordAudit（handler 层，事务提交后，与事务结果一致）
```

- **事务边界：无**。①②③④是四条独立自动提交语句，全走全局 `s.client`，无 Tx Client。
- **数据库约束/Ent Hook**：tenants 无状态相关约束；`database/security.go RegisterTenantWriteGuard` 为 ent Hook（跨租户写守卫，Tx Client 继承父 Hook，事务化不受影响）；`database/softdelete.go` 读拦截器使 ③ 的 Count 自动排除 `users.deleted_at` 软删行（口径保持）。
- **后台任务/工作流/外部副作用**：DeleteTenant 不入队命令、不发通知；审计在 handler 层提交后写。CreateTenant 的 outbox 基线安装（commandbus）不在删除路径。

### 1.2 竞争窗口（TOCTOU）

守卫 ③ 与终写 ④ 之间：并发用户创建提交 → 租户带真实用户被软删除（孤儿数据）。

用户创建路径（`internal/services/user_service.go:97 createUser`）：
- 无事务（用户名/邮箱 Exist 检查 → INSERT → SyncUserRoles 多条自动提交）
- **无租户状态检查**——对 deleted/suspended 租户当前可直接开户
- 无租户行锁——与删除路径无并发协议

其它用户写入路径（审计记录，按章程不扩大处理）：
- `handlers/auth/service.go:150 Register`：选取活跃租户时带 `StatusEQ("active")`（选点检查，存在微小 TOCTOU，注册面非本簇守卫资源）
- `handlers/auth/sso_service.go:481`：SSO JIT 开通（无 IdP 环境 NOT_RUN，登记观察）
- 产品基线安装 `system-baseline-*` 账号：被 ③ 的守卫口径显式排除，不参与竞争裁决

### 1.3 并发删除与恢复窗口

`UpdateTenantStatus`（tenant_service.go:176）：First 读当前态 → 状态机校验 → SetStatus。三段自动提交：恢复的 First 快照先于删除提交时，恢复 UPDATE 可落在 deleted 之后 → **复活已删除租户**（章程 Phase 2 场景 3）。`UpdateTenant`（:336）同理（deleted 拒改守卫同型 TOCTOU）。

### 1.4 协议结论（Phase 3 依据）

统一并发控制协议 = **租户行锁（Postgres FOR UPDATE）+ 锁内复检 + 同事务贯穿**，锁顺序统一「先租户行」，各路径单锁无环 → 无死锁。参与方（守卫裁决面）：
1. `DeleteTenant`：Tx{ 锁租户行 → 复检终态/用户数 → SetStatus deleted }
2. `UpdateTenantStatus`：Tx{ 锁租户行 → 复检状态机 → SetStatus }
3. `UpdateTenant`：Tx{ 锁租户行 → 复检终态/状态机 → 全字段更新 }
4. `UserService.createUser`：Tx{ 锁租户行 → 复检 status==active（新增 fail-closed 契约：非 active 拒绝开户）→ INSERT user → role 边 }

不引入全局锁；不改删除/恢复业务规则（终态不可恢复、空租户才可删、系统租户保护均保持）；SQLite（单元测试）路径 Dialect 门控跳过 FOR UPDATE（与既有 process_guard.go 同款）。

## Phase 2 RED（真实 PostgreSQL + 确定性同步屏障）— 已完成

harness：`internal/services/tenant_lifecycle_concurrency_postgres_test.go`（DSN `ITSM_TENANT_LIFECYCLE_PG_DSN`，库名前缀 `itsm_init_test_` 白名单校验 + 一次性 schema CASCADE 清理 + 与生产同构的软删拦截器/租户写守卫 Hook；缺 DSN 整文件 Skip）

**确定性屏障实现（无 sleep）**：竞争方在**专用连接**的未提交事务里 `UPDATE tenants SET updated_at=updated_at WHERE id=$1` 取租户行行锁并预插竞争用户（未提交）；被测路径的真实服务函数在 goroutine 里执行；主测以 `pg_locks` 中「存在非自身后端的未授予锁」为屏障条件（`require.Eventually` 条件轮询，非定时等待）——该条件成立当且仅当被测路径已越过守卫、停在终写上等待行锁；此时提交竞争事务释放锁，竞争交错**必然**发生。首版屏障查询按 `relation='tenants'` 过滤漏掉了行级锁等待（pg_locks 中行锁等待是 locktype=transactionid/tuple、relation=NULL），已修正为「任一未授予锁」口径（本库独占，唯一等待方即被测路径）。

**RED 实测（修复前代码 `039b1d1e1`，一次性 PG 17 容器 itsm_init_test_tenant_lifecycle）**：

| 用例 | 修复前结果 | 证据 |
|---|---|---|
| T1 空租户删除（控制组） | PASS | 合法路径保持 |
| T2 删除守卫后并发建用户 | **FAIL** | 服务日志 `tenant soft-deleted`——删除成功，竞争用户已提交落库 → **带真实用户的已删除租户（孤儿）坐实** |
| T3 删除后并发恢复 | **FAIL** | 服务日志 `成功更新租户状态: 1 -> active`——**已删租户被恢复覆盖复活坐实** |
| T4 重复删除（控制组） | PASS | 409 保持 |
| T7 开户角色边失败 | **FAIL** | 用户行已自动提交落库，角色边缺失 → **部分状态坐实** |
| T8 非 active 租户直接开户 | **FAIL** | deleted/suspended/expired 三态均开户成功 → **守卫资源漏面坐实** |

（系统租户保护/跨租户为 handler 层既有防线，由 QA-0447 单元测试锁定，不重造。）

## Phase 3 修复（最小协议，已完成）

统一并发控制协议 = **租户行锁（SELECT … FOR UPDATE，Postgres 门控）+ 锁内复检 + Tx Client 贯穿**，锁顺序统一「先租户行」，参与方单锁无环 → 无死锁：

1. `TenantService.DeleteTenant`（tenant_service.go）：Tx{ `lockTenantRowTx`（FOR UPDATE）→ 终态/用户数复检 → SetStatus deleted → commit }
2. `TenantService.UpdateTenantStatus`：Tx{ 锁行 → 状态机复检（含终态不可恢复）→ SetStatus → commit }
3. `TenantService.UpdateTenant`：Tx{ 锁行 → deleted 拒改 + 状态机复检 → 全字段更新 → commit }
4. `UserService.createUser`：Tx{ 锁行 → **status==active 复检（非 active 409 fail-closed）** → 用户名/邮箱查重（Tx 读）→ INSERT → 角色边（Tx）→ commit }
   - `resolveRoleID`/`SyncUserRoles` 提取 `*WithClient` 变体贯穿 Tx Client，公开签名不变（其余调用方零改动）
   - SQLite 单测路径按 Dialect 门控跳过 FOR UPDATE（与 process_guard.go 同款）

契约保持：空租户才可删、deleted 终态不可恢复/不可改/不可重复删、系统租户保护、跨租户 403、HTTP 信封全部不变；无全局锁；外部副作用（审计在 handler 层提交后写，删除路径无 outbox/通知）与事务结果一致。

## Phase 4 GREEN 与质量门禁 — 部分完成，进行中

**GREEN（同一套测试，修复后）**：6/6 PASS（30.7s；T2 14.8s→6.4s、T3 7.4s→4.1s——锁协议下无谓等待消失）

- [x] 原始 RED 用例全绿
- [x] 真实 PG 并发测试通过（T2/T3 竞争交错被锁闭合：T2 拒删 409 + 租户保持 active + 用户保留；T3 拒恢复 409 + 终态保持）
- [x] handlers/tenant、handlers/common、internal/services、internal/layering 回归 ok
- [x] gofmt / go vet
- [ ] 全量后端测试（执行中）
- [x] CI `pg-integration-guard.yml` 注入 `ITSM_TENANT_LIFECYCLE_PG_DSN` + 建库清单 + `-run` 行（CI 上不得因缺 DSN Skip）

## Phase 5-7：进行中
