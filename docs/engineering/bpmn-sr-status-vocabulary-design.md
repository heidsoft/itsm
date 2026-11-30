# BPMN 服务请求状态词表对齐设计（CloudMesh Product Hardening V3.0 第 13 轮）

## 1. 结论摘要

BPMN 服务任务处理器 `service/bpmn/service_request_handler.go` 在 5 个 action 中向 `service_requests.status` 写入**词表外状态值**：`approved`、`in_progress`、`completed`，以及 `update_request` 的任意透传值。而该列的 9 值合法词表由 `common/status_vocabulary.go` + Postgres CHECK `ck_service_requests_status_vocabulary` 锁定。结果是：内置/自定义 BPMN 流程走到这些 service task 时，写入在 Postgres 上触发 23514 约束错误 → ServiceTask 节点失败 → 流程卡死、SR 状态停在半途且无诊断。SQLite 测试环境无该 CHECK，写入"成功"，属典型假绿。

本轮把 5 个写入点全部对齐到 9 值词表，并把三级审批映射提升为 `domain/servicerequest` 的单一事实源（handlers 与 BPMN 共用），加任意值兜底校验与真实行为回归测试。零 schema / 零迁移 / 零权限码 / 零路由。

## 2. 根因与真实链路

SR 状态词表在 v1.6.x 从早期 6 值（submitted/approved/in_progress/completed/rejected/cancelled，见 ent schema 的错误注释 `ent/schema/servicerequest.go:20`）演进为 9 值（三级审批 + 交付链），但 BPMN handler 未同步。真实写入点（`service/bpmn/service_request_handler.go`）：

| action | 行号 | 当前写入 | 是否在词表 |
|:--|:--|:--|:--|
| `create_request` | 114 | `submitted` | ✓ |
| `update_request` | 151 | 变量透传 | ✗ 无校验 |
| `approve_request` | 183/189 | `approved`（末级）/ `in_progress`（中间级） | ✗✗ |
| `reject_request` | 221 | `rejected` | ✓ |
| `assign_request` | 252 | `in_progress` | ✗ |
| `provision_resource` | 281 | `in_progress` | ✗ |
| `complete_request` | 311 | `completed` | ✗ |
| `cancel_request` | 342 | `cancelled` | ✓ |

handler 在 `bpmn_callback_registry.go:144` 注册，`internal/services/bpmn_service_task_adapter.go:100` 有向后兼容入口，属真实可达面（自定义流程可通过 `service_request_task` + `action` 变量触发）。

危害：生产 Postgres 的 CHECK 约束拒绝写入 → BPMN ServiceTask 返回错误 → 流程实例卡在节点、SR 停在审批中态、SLA/通知/CMDB 收口全部不发生，且错误文案只说"更新服务请求失败"，无"非法状态值"诊断。属第一优先级数据损坏 / 流程不可用。

## 3. 修复设计

### 3.1 单一事实源

`domain/servicerequest/status.go` 提升三级审批映射：

```go
// LevelApprovedStatus 返回第 level 级审批通过后的请求状态。
func LevelApprovedStatus(level, total int) string {
    if level >= total { return StatusSecurityApproved }
    if level == 1 { return StatusManagerApproved }
    return StatusITApproved
}
```

`handlers/service_request/service.go` 的 `srLevelApprovedStatus` 改为委托该函数（保留函数名与调用点，函数体一行），消除两份口径漂移风险。

### 3.2 BPMN handler 写入点映射

| action | 修复后写入 | 依据 |
|:--|:--|:--|
| `update_request` | 词表内透传；词表外显式 error（含合法值清单） | `common.StatusValueAllowed("service_requests","status",v)` |
| `approve_request` | `servicerequest.LevelApprovedStatus(sr.CurrentLevel, sr.TotalLevels)`；`current_level` 推进对齐 handlers（`current<total` 才 +1） | 与 `service.go:746` 同口径 |
| `assign_request` | `provisioning`（指派进入履约） | 9 值词表 |
| `provision_resource` | `provisioning`（标记开始实施） | 9 值词表 |
| `complete_request` | `delivered` | 9 值词表 |

`create_request` / `reject_request` / `cancel_request` 本已合法，不动。

### 3.3 兜底校验

新增包内私有 helper `guardSRStatus(value string) error`，用 `common.StatusValueAllowed` 在写入前校验；5 个写入 action 全部经过它。即使将来新增 action 写错值，测试与运行时都能暴露，而非静默入库。

## 4. 验收标准

1. 8 个 action 经 `Execute` 真实执行后，落库 `status` 全部满足 `common.StatusValueAllowed("service_requests","status",v)==true`。
2. `approve_request` 多级映射：total=1 → `security_approved`；total=3 的 level=1/2/3 → `manager_approved` / `it_approved` / `security_approved`，与 `domain.LevelApprovedStatus` 逐值一致。
3. `update_request` 传入词表外值 → 返回 error、状态不变；传入合法值 → 写入成功。
4. `assign_request` → `provisioning`；`provision_resource` → `provisioning`；`complete_request` → `delivered`。
5. 跨租户：BPMN handler 的 `getRequestByIDWithTenant` 拒绝其他租户 ID，写入不发生。
6. **反向验证**：回退任一映射（如 `complete_request` 改回 `completed`）或去掉 `update_request` 校验，对应用例必须红；恢复后 `cmp` 逐字一致。
7. 兼容性：合法状态值不变；不改现有 `submitted`/`rejected`/`cancelled` 语义；`go test ./...` 全绿；`internal/layering` 0 failures；docs-gate 8/8。

## 5. 权限安全与兼容性

- 零 schema / 零迁移 / 零权限码 / 零路由 / 零新生产文件（映射落在已有 `domain/servicerequest/status.go` 与 BPMN handler）。
- 未自动创建用户、未自动授予角色、未自动通过审批。
- `update_request` 从"可写任意值"收紧为"仅词表内值"——这是收紧不是放宽；合法流程不受影响。
- 回滚 = 恢复 3 个文件的映射与校验，无数据迁移；已写入词表外值的历史 SR 需单独数据清理（本轮不处理，见遗留）。

## 6. 遗留（不在本轮范围）

1. 历史存量中已写入词表外值的 SR（SQLite 环境或 CHECK 之前）不在本轮清理范围。
2. `service_request_handler.go` 的 `updateRequest` 任意字段透传仍无字段白名单（title/reason/status 之外的变量被忽略，但 status 值域已锁）。
3. 手工 `UpdateStatus` 无交付证据校验（r12 遗留 #1，审计证明无条件守卫会破坏人工履约，需契约决策）。
4. r12 守卫（撤回复活）、r10/r11 rank 守卫、r6/r7/r9 审批链 token 守卫均在各自未合并 PR 分支，本轮不触碰。
