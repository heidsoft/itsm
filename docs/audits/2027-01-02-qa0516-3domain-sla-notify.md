# QA-0507 审计：三域 SLA 违约通知与可靠执行内核收敛

- 日期：2027-01-02
- 分支：`fix/qa0507-3domain-sla-notify`（基于 #547 head `a0399e8a5`，前置链：#542 → #547 → 本 PR）
- 状态：IMPLEMENTED / TESTED / REVIEWED（自查 + 反向验证）/ 未合并 / 未部署

## 1. 生产调用路径审计（实现前事实）

| 路径 | 修复前事实 |
|:--|:--|
| ticket 违约 | `ScanTickets` 事务内首次插入 violation 时即 enqueue 通知（`enqueueResourceNotificationCommandTx`，`sla_breached`） |
| incident 违约 | post-#542 违约行已可靠落库（outbox 事务性回滚保障），但 **通知为零** |
| problem 违约 | 同上，通知为零 |
| `NotificationDeliveryCommandHandler` | 仅 dispatch `ticket` / `change` / `service_request`；`resourceType: "incident"/"problem"` 落入 default 分支报错重试 |
| `enqueueResourceNotificationCommandTx` | 已存在的通用入队 helper（change/service_request 在用），可最小复用 |
| `ProcessSLAViolationAlerts` | 全仓零调用方的孤儿代码；硬编码 `manager@company.com` 收件人，违反收件人真实上下文要求 |

## 2. 不变量映射（INV-01 ~ INV-10）

| INV | 内容 | 保障机制 | 证据 |
|:--|:--|:--|:--|
| INV-01 | 违约发生 ⇔ 通知入队，同一事务 | 入队位于 violation insert 之后、commit 之前；outbox 失败整体回滚 | T06 |
| INV-02 | 违约行首次插入才入队（不重复） | 入队只出现在 create 路径；rescan 命中唯一索引走 conflict 路径不再入队 | T01（rescan 后命令数不变） |
| INV-03 | 同 ticket + violation_type 只有一条未解决违约 | 开放违约唯一索引 `(tenant_id, ticket_type, ticket_id, violation_type) WHERE is_resolved=false` | #542 既有 + T01 |
| INV-04 | 违约→通知 1:1（每收件人一条命令） | occurrenceKey `sla_breached:<type>:<id>:<violationType>` 不含时间漂移量 | T01（2 收件人 × 2 违约 = 4 命令） |
| INV-05 | 收件人来自真实业务上下文 | incident=reporter+assignee；problem=created_by+assignee；`uniquePositiveRecipients` 去重滤零 | T02/T03（payload 收件人断言） |
| INV-06 | 并发扫描不产生重复通知 | 唯一索引 + 同事务入队；`Insert → OnConflict` 语义 | T05（3 goroutine + 栅栏） |
| INV-07 | outbox 写失败 ⇒ 违约行不落库 | 事务回滚 | T06（DROP `operational_commands` → violations=0） |
| INV-08 | worker 跨域可达 | dispatch 增加 `incident`/`problem` case，同租户 + 软删过滤资源校验 | T12（incident 实际投递） |
| INV-09 | 投递幂等可重放 | 依赖既有 `Status=="sent"` 短路 + `notification_deliveries` 审计 | T12（replay 后 audit 仍 =1） |
| INV-10 | 租户隔离 | 命令带 `tenant_id`；资源查询带 `TenantIDEQ`；deliverInApp nil-tk 安全 | T08（零跨租命令） |

## 3. 测试矩阵（T01–T13）

守卫文件：`itsm-backend/internal/services/sla_violation_notify_postgres_test.go`
DSN：`ITSM_SLA_VIOLATION_NOTIFY_DSN`（库 `itsm_init_test_sla_violation_notify`）

| 用例 | 场景 | 结果 |
|:--|:--|:--|
| T01 | ticket/incident/problem 各 2 违约 × 2 收件人 = 各域 4 命令 | GREEN |
| T02/T03 | payload 断言：resourceType / 收件人 / content | GREEN |
| T04 | rescan 幂等：命令数不变、历史 violation 行不动 | GREEN |
| T05 | 并发扫描唯一性（3 goroutine + 栅栏 → 2 违约 4 命令） | GREEN |
| T06 | outbox 失败回滚（DROP 表 → violations=0） | GREEN |
| T07 | 三域 seed 隔离（RESTART IDENTITY 各域 id=1） | GREEN |
| T08 | 跨租户命令为零 | GREEN |
| T09/T10 | worker 重试/失败分类 | 引用既有 worker 测试（未重复覆盖） |
| T11 | `ActionURL == "/incidents/1"`、`actionText == "查看事件"` | GREEN |
| T12 | worker 实际投递 + 审计行 + replay 幂等 | GREEN |
| T13 | 停用收件人 → 报错含 "load notification recipient" | GREEN |

验证链：
- RED：#547 基线 4/4 FAIL
- GREEN：4/4 PASS，`--- SKIP:` = 0（含 vet）
- 中和：两处 enqueue `if false &&` → 4/4 FAIL
- 恢复：`cp`+`cmp` RESTORED_IDENTICAL

## 4. 明确 NOT_RUN / 未验证项

- **前端通知面板展示**：NOT_RUN。后端投递 in_app 已覆盖（T12），前端读取路径未做浏览器级验收。
- **change / service_request 通知回归**：worker 修改共享 dispatch，但仅新增 case 未改既有 case；既有 worker 测试 GREEN（含于回归 REG1）。
- **T09/T10 专项**：未新写，引用既有 worker 测试，未重复覆盖。
- **PR CI（pg-integration-guard）**：PR 创建后待跑，含新增 `PASS=4` 零 SKIP 哨兵。

## 5. 变更清单

| 文件 | 变更 |
|:--|:--|
| `internal/services/sla_monitor_service.go` | +70：`createIncidentViolation` / `createProblemViolation` 事务内入队通知；`enqueueAggregateSLABreachNotifyTx` + `slaViolationTypeName` + `uniquePositiveRecipients` |
| `internal/services/notification_delivery_command_handler.go` | +14：worker dispatch 增加 `incident` / `problem` case（同租户 + 软删校验，ActionURL `/incidents/:id`、`/problems/:id`） |
| `internal/services/incident_alerting_service.go` | -67：删除孤儿 `ProcessSLAViolationAlerts`（零调用方、硬编码收件人） |
| `internal/services/sla_violation_notify_postgres_test.go` | 新增 ~470 行守卫（4 tests） |
| `.github/workflows/pg-integration-guard.yml` | 新增 DSN env、建库条目、QA-0507 guard step（PASS=4 哨兵） |

## 6. 回归证据

```
REG1: go test ./internal/services/ -run 'TestSLAViolationNotify_Postgres|Notify|Notification|Outbox|Command' -count=1
  → ok itsm-backend/internal/services 13.470s   (SKIP=0, FAIL=0)
REG2: go test ./internal/commandbus/ ./internal/layering/ ./handlers/incident/ -count=1
  → ok × 3                                     (SKIP=0, FAIL=0)
```

## 7. V2.5 只读预研：SLA 统计内核

下一轮候选方向（只读调研结论，**不提前实施**）：

1. **取消工单在合规率中的语义**：`cancelled` 终态工单是否计入 SLA 达标率分母/分子，各域口径可能不一致（ticket 有 resolve/cancel 双终态，incident 自 #547 起有 cancel）。
2. **met/breached 统计与 violation 记录一致性**：统计视图（若走聚合查询）与 `sla_states` / `sla_violations` 行可能各算一套，重开/重接单回写后是否对得上。
3. **暂停时长计算**：SLA pause（等待中）期间是否扣减计时，三域是否共用同一计算。
4. **优先级升级重定价**：priority 变更后 SLA deadline 是否 reprice，已过期间的违约归属。
5. **业务日历 / 时区**：响应/解决时限是否支持工作时间日历，还是纯 24×7 wall clock。

**唯一优先候选**：**#1 取消工单的 SLA 合规率口径** —— 它直接承接 #547（cancelled 现在真实清理 `sla_states`），若统计侧把 cancelled 计入 breach 或漏算，会出现「违约率与违规行数对不上」的数据不一致；判据可用与 #542 相同的「统计查询 vs 落库行逐域对照」。
