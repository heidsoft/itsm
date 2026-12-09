# AI 审计日志读面收口设计（V4.0 r27）

## 1. 问题与证据

`GET /api/v1/ai/audit-logs` 的路由闸是 `RequirePermission("ai", "read")`。
`internal/authz/roles.go` 中 `end_user`（及 agent/manager 等一线角色）默认持有
`ai:read`。而 `AITelemetryService.ListAuditLogs` 原实现只按 `tenant_id` 过滤，
`dto.AIAuditEntry` 携带 `suggestionBody`（被审批的建议正文）、`decidedBy`/
`decidedAt`（决策者）、`notes`、`promptVersion` 等字段。

结论：**未见习的普通用户能读到整个租户的 AI 提示词与决策记录**。这与
2026-12-08 已修复的 `GET /agent/tools/invocations`（r18，多租户实测 #10）是
完全同类的「动作安全 ≠ 读面安全」缺陷：审批动作早已受 `ai:write` 门控，
但读面只要 `ai:read`——数据已经被看走了。

红前置实证（未修代码）：以只持 `ai:read` 的用户请求，响应含另一用户审计行的
`suggestionBody` 敏感正文；缺 `user_id` 仍返回全租户两行；响应无范围标识。

## 2. 修复口径

判定码选 `ai:write`——它与决策端点 `PATCH /ai/audit-logs/:id` 同源（r18 选
`ai:approve` 也是因那端的决策闸是 `ai:approve`）。`ai:write` 由 admin /
knowledge_manager 持有，`end_user` 已被明确移除该码（职责分立）。

| 条件 | 视图 | 行为 |
|---|---|---|
| 持 `ai:write` | 管理视图 | 全租户审计，原行为不变 |
| 不持 `ai:write` | 自查视图 | 只返回本人 `user_id` 的审计行 |
| `entClient == nil`（RBAC 真源不可读） | 自查视图 | fail-closed，绝不退化全量 |
| 缺 `user_id` | — | 401 / `2001`，零数据 |

**不引入 scope 响应键**：平台列表信封被 `TestListResponseEnvelopeKeysAreFixed` /
`TestAIAuditLogs_EnvelopeIsExactlyFiveKeys` 钉死为五键 `{items,total,page,pageSize,totalPages}`，
r18 的 tool invocations 能加 scope 是因为它走 `common.Success(gin.H{...})` 而非分页
信封。r27 保持五键不变；「管理审计」与「我的 AI 操作」是两个独立前端入口，
各自语义由入口决定，不需在响应体重复声明范围。任何在 body 加第六键的做法都会
破坏统一契约（本轮实现过程中曾被契约测试拦下，已回退）。

多角色判定走 `middleware.AuthorizeResource` + `GetContextRoles`，不用单角色
便捷入口——否则附加角色授予的 `ai:write` 会被静默忽略，管理员被误降级成
「只看自己」（表现为审计页莫名其妙空了，而非报错）。

## 3. 实现形态

- `internal/services/ai_evaluator.go`：原 `ListAuditLogs` **签名不变**（被
  `internal/layering` 契约锁钉死），委托内部 `listAuditLogs(ownerUserID=0)`；
  新增 `ListAuditLogsForUser(ownerUserID)` 供 HTTP 读面调用。两者共用一条
  查询骨架，owner 谓词写成参数化的 `AND ($3 = 0 OR user_id = $3)`（有 `kind`
  时为 `$4`）——`ownerUserID=0` 兼容管理/内部全量视图，`>0` 收窄本人。
  收窄在 SQL 层完成，`total` 与列表同步收窄，不在内存丢弃（后者会让分页
  口径分叉，且他人正文已越过 DB 边界进进程）。
- `handlers/ai/contracts.go`、`service.go`：facade 与委托层新增
  `ListAuditLogsForUser`，旧签名保留不动，契约锁零破坏。
- `handlers/ai/handler.go`：`GetAuditLogs` 加身份校验 + `ai:write` 分段，按结果
  决定 `ownerUserID`（0=管理视图 / 本人 ID=自查视图）。
- 响应信封不变：仍走 `common.SuccessWithPagination` 的平铺五键，前端
  `AIAuditLogsResponse` 类型与审计页均无改动。收窄语义由入口决定，不加响应键。

## 4. 兼容性与风险

- API：请求参数、响应五键信封、`items` 字段与排序全部不变，**零 API 契约变更**；
  唯一行为变化是"无 ai:write 者看到的记录集合收窄到本人"。低权限用户原本能看到的
  他人审计正文本就不该可见，属修复而非能力回退。
- 数据库：无 schema / 迁移变更；谓词参数化，无注入；`user_id` 为 NOT NULL，
  owner 比较语义明确。
- 权限码：无新增/删除；仅复用既有 `ai:write` 作读面分段判据。
- 回滚点：`836ef00a7`。回滚后读面重新开放全租户，属已知旧缺陷。

## 5. 测试与反向验证

回归（`handlers/ai/audit_read_scope_test.go`，真实 raw SQL + 真实 ent RBAC，
不用内存 mock 判定权限）：管理员见两条含他人敏感正文（管理视图未误伤）；普通
用户只见本人一条、他人敏感正文不以任何形式泄漏；`entClient=nil` 收窄到本人；
缺 `user_id` 返回 401 且零数据；信封恒为五键（不得借收口加键）。

既有契约测试 `tests/contract/ai_decision_binding_test.go` 的 router 原本没有
RBAC 真源却设 `role=admin`，按其"决策绑定落库/回显"测试意图应处于管理视图。
本轮给该夹具注入带 `ai:write` 的 entClient，使其语义自洽——不改任何断言，
只是让"admin 管理视图"这一前提真实成立（否则 fail-closed 降级自查视图后，
夹具的决策者 userID != seed 行作者，读面为空，测的就不是决策绑定了）。

三路反向验证均精确变红、`cmp` 逐字恢复后全绿：
1. handler 强制 `ownerUserID=0`（不收窄）→ 读面 / failclosed 两例红；
2. handler 强制 `canAuditAll=true`（用错权限入口）→ 普通用户被升管理视图、两例红；
3. service 的 SQL owner 谓词中和为恒真 → 收窄失效、读面红。
