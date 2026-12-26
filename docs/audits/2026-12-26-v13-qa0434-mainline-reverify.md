# QA-0434 主干复验证据（升级隐式重开同事务复活权威 SLA 计时）

> Status: historical
> 只证明当次运行（2026-12-26）。基准 `origin/main@ee8ad9085`（PR #432 合并后），复验栈 `itsm-v13-mainline`（本日全新构建镜像 `itsm-backend:main-qa0434-ee8ad908` + 全新 PG17 卷，backend `127.0.0.1:18093`，CSRF 启用，admin 账号 bootstrap 密码）。

## 结论：PASS

修复行为在 mainline 上逐字复现：对已解决工单执行 `POST /tickets/:id/escalate`，
工单隐式重开的同时，**同一事务**内 `sla_states` 由 `met`（含 `resolved_at`）复活为
`active`（`resolved_at` 清空、`resolution_deadline` 重算、权威计时恢复）。

## 执行步骤与证据

| 步骤 | 命令/请求 | 结果 |
|---|---|---|
| 1. 登录 | `POST /api/v1/auth/login`（admin） | 200，HttpOnly 会话 |
| 2. CSRF | `GET /api/v1/csrf-token` | 200，`data.csrfToken` + cookie 双提交 |
| 3. 建单 | `POST /api/v1/tickets` `{"title":"QA-0434-mainline-reverify","priority":"high"}` | 200，ticket id=1，status=new，type=incident |
| 4. 接单处理 | `PUT /tickets/1/status` `{"status":"in_progress"}` | 200 |
| 5. 解决 | `PUT /tickets/1/status` `{"status":"resolved"}` | 200 |
| 6. 前置断言 | DB `SELECT ... FROM sla_states WHERE aggregate_type='ticket' AND aggregate_id=1` | `status=met`，`resolved_at=2026-12-26 09:50:47Z`（缺陷前置：已解决工单 SLA 停在 met） |
| 7. 升级 | `POST /tickets/1/escalate` `{"reason":"QA-0434 mainline reverify"}` | 200，status=in_progress，priority 升为 urgent |
| 8. 后置断言-工单 | `GET /tickets/1` | `status=in_progress`，`resolvedAt=None` |
| 9. 后置断言-SLA | DB 同第 6 步 | **`status=active`，`resolved_at=空`，`resolution_deadline=2026-12-26 13:50:35Z`（重算），`paused_at=空`** |

第 6→9 步的状态迁移即 QA-0434 修复断言本身：升级入口现在与三条重开入口一致，
在重开事务内挂 `TicketSLAReopenRecorder.ReopenTx`，工单不再从逾期扫描分母中永久流失。

## 未验证层级

- workflow reopen 入口与 PUT /tickets/:id 生命周期分派入口的等价行为未在本轮复跑（修复提交已含单测）。
- 逾期扫描分母变化（工单回到 active 后进入统计）未做报表级核验。
- 并发升级/重开竞态未测（单测覆盖 CAS 与事务边界）。

## 关联

- 修复：PR #432（`38b9b8b9b`），合并 commit `ee8ad9085`，CI 全绿（GA Gate/Frontend/Test/Fresh-install/安全门禁）。
- 同栈顺带完成 G1 限流复测：见 `docs/audits/2026-12-26-v13-g1-rate-limit-runtime-evidence.md`（r2 修正版）。
