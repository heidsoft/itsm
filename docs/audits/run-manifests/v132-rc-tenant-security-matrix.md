# V13.2 RC 租户与安全矩阵 (Phase 2 交叉证据)

> 基准: RC 基线 `039b1d1e1`, 镜像 `itsm-backend:rc-v132-039b1d1e1`
> 栈: itsm-v132-rc (空卷 PG17+Redis7, API :18083)
> 方法: HTTP 行为 + DB 前后快照交叉验证(红线"未授权操作无数据库副作用"逐项快照对比)

## 租户隔离

| 场景 | 请求 | 期望 | 实测 | 判定 |
|---|---|---|---|---|
| 跨租户读工单 | 租户B用户 GET 租户A工单#5 | 403/404 且无内容泄露 | 404, 响应体无工单标题 | PASS |
| 跨租户列表 | 租户B用户 GET /tickets?pageSize=100 | 不含租户A工单 | 列表零泄露 | PASS |
| 跨租户写 | 租户B用户 POST /tickets/5/resolve | 拒绝且状态零变化 | 404, 状态/版本 closed\|6 前后一致 | PASS |
| 跨租户读 CMDB | 租户B用户 GET /cmdb/cis/1(租户A) | 拒绝 | 404 无泄露 | PASS |
| 租户B列表隔离(UI) | 租户管理员浏览器 /admin/users | 仅本租户用户 | 仅 2 条(租户4), 无租户1用户 | PASS |

## RBAC 越权(零副作用红线)

| 场景 | 请求 | 期望 | 实测 | 判定 |
|---|---|---|---|---|
| end_user 受理 | POST /tickets/workflow/accept | 403 且零副作用 | 403, status/version/workflow_records 全部不变 (new\|1→new\|1) | PASS |
| end_user 解决他人单 | POST /tickets/:id/resolve | 拒绝且零副作用 | 409 状态机拦截(RBAC 放行 ticket:update 待复核→观察项 O-8), status 保持 new, 零副作用 | PASS(零副作用), O-8 |

## 租户生命周期 fail-closed (#437 / QA-0447 行为在 RC 实证)

| 场景 | 实测 | 判定 |
|---|---|---|
| suspend → 成员登录 | HTTP 403 拒绝 (fail-closed) | PASS |
| 恢复 active → 登录 | 200 正常 | PASS |

## 认证与会话

| 场景 | 实测 | 判定 |
|---|---|---|
| CSRF 双提交 | csrf-token 单次轮换语义核实; 缺 token→403 CSRF mismatch | PASS |
| 会话跨重启 | 新鲜登录→backend restart→profile 200→200 | PASS |
| 登录限流 | 11×401+3×429 (budget=limit+1), 429 body code=4290 + Retry-After | PASS |

## AI fail-closed

| 场景 | 实测 | 判定 |
|---|---|---|
| 无 LLM key 调 /ai/chat | HTTP 400 拒绝, 服务存活 (health 200) | PASS |

## 恢复演练安全行为

| 场景 | 实测 | 判定 |
|---|---|---|
| 恢复库目录不完整时启动 | authz 门禁 strict 拒启 (fail-closed, 174 缺码明细透出) | PASS(按设计) |
| report 模式首启 | 命令队列重放 tenant.bootstrap.install → 目录补全 → strict 重启成功 | PASS(runbook 实证) |
