# BPMN 变更服务任务状态词表对齐设计（V4.0 r2）

## 背景

V4.0 Phase 2「变更与发布管理」回归审计发现：`service/bpmn/change_handler.go` 中三个 action 写入的变更状态不在数据库 CHECK 词表内，属于「流程定义与接口齐全、运行时必失败」的确定性断链。

## 问题证据

`ent/schema/change.go` 的 `status` 是 `field.Enum`，`common.StatusValueAllowed("changes","status",…)` 词表为 12 个规范值：

```
draft, pending, submitted, approved, rejected, scheduled,
in_progress, completed, failed, rolled_back, cancelled, closed
```

旧代码写入：

| action | 写入值 | 词表内？ | 实测结果 |
|---|---|---|---|
| `approve_change` | `pending_approval` | ❌ | SQLite/PG CHECK 约束失败，服务任务报错 |
| `verify_change`（passed） | `verification_passed` | ❌ | 同上 |
| `verify_change`（failed） | `verification_failed` | ❌ | 同上 |

Ent 的 Enum 字段在 SQLite 与 PostgreSQL 迁移时都会创建 CHECK 约束，因此不是「只在生产 PG 才失败」——SQLite enttest 上旧代码就返回 `constraint failed`，生产 PG 对应 23514 `check_violation`。BPMN 服务任务失败后进入死信，变更流程卡死。

## 根因

状态字面量在 handler 内散落硬编码，未复用 `dto.ChangeStatus` / `common` 单一源。项目已有同构先例：`service_request_status_vocabulary_test.go` 用 `common.StatusValueAllowed` 把 CHECK 约束前置到测试层，防止 SQLite 假绿；本次变更 handler 缺少同类守卫。

## 修复（最小）

1. `approve_change`：`SetStatus(change.Status(dto.ChangeStatusPending))` —— `pending` 与 `submitted` 同义（待审批），状态机入口已归一。
2. `verify_change`：`verification_result=="failed"` → `dto.ChangeStatusFailed`，否则 `dto.ChangeStatusCompleted` —— 验证通过即「完成」，验证失败即「失败」。
3. `update_change`：变量透传 `status` 原已被数据库 CHECK fail-closed，本次补回归守卫锁定该行为（词表外值拒绝且状态不变）。

零 schema / 零迁移 / 零权限码 / 零路由 / 零 API 契约改动。

## 测试策略

新增 `change_status_vocabulary_test.go`（14 例），复用项目既有的 SR 词表守卫范式：

- `TestBPMNChangeStatusAlwaysInVocabulary`（7 例）：7 个写状态的 action 真实执行后，落库 status 必须全部落在词表内；用 `common.StatusValueAllowed` 直接断言，把生产约束前置到测试层，避免 SQLite 假绿。
- `TestBPMNChangeActionStatusMapping`（3 例）：锁死 approve→pending、verify(passed)→completed、verify(failed)→failed 的语义映射，防止「全部改成同一个合法值」的假修复。
- `TestBPMNUpdateChangeRejectsOutOfVocabularyStatus`（4 例）：词表外透传被拒绝且状态不变。

**反向验证**：把修复值还原为词表外字面量后，语义映射的 approve/verify(passed) 两例精确变红（其余例仍绿），`cp` 备份 + `cmp` 逐字恢复，证明测试能区分「词表内/词表外」两条路径。

## 门禁与验收

- `go test ./service/bpmn/ -count=1`：PASS
- `go test ./internal/layering/ -count=1`：PASS
- gofumpt v0.7.0（CI pin 版本）：改动文件零差异
- 无 UI 改动，无浏览器端到端需求

## 边界

- 本轮未接入状态机 `IsValidChangeStatusTransition` 校验（词表对齐 ≠ 转换合法性），handler 仍可跨状态写入合法值——这是独立的 P1 议题，需与变更审批链契约一并设计，不在本轮最小修复范围。
- 未做真实浏览器验收（纯后端服务任务，无 UI 表面）。
