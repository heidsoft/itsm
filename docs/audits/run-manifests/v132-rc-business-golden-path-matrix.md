# V13.2 Phase 5 — 真实浏览器四角色黄金路径 (RC-1 栈, 前端 :13083)

日期: 2026-12-26/27 (UTC)
基准: RC 基线 039b1d1e1, 镜像 backend 8b85fd07f047 / frontend 5bd213d43538
方式: chrome-devtools-mcp 真实浏览器, 每角色独立 isolatedContext(会话隔离), 截图存证 docs/audits/v132-rc-evidence/phase5/
账号: rc5emp(end_user)/rc5agt(agent)/rc5mgr(manager)/rc5ta(admin, tenantId=4) — 全部经 API 真实创建, 口令不入库(环境注入)

## 判定

| # | 角色 | 路径 | 判定 | 证据 |
|---|---|---|---|---|
| G1 | 员工 | 登录→仪表盘(角色=最终用户, 数据范围标注"仅本人创建或受理", 菜单裁剪)→提单页(12 类型卡片+动态表单渲染)→提交真实工单 | PASS | 01-employee-dashboard.png; TKT-202612-000008 落库(tickets id=7), SLA Incident-P2-中 + 响应/解决截止呈现, SoD 提示"申请人无法审批" |
| G2 | 服务台 | 独立会话登录(服务台坐席, 菜单按角色扩展)→打开 #7→UI 接单(新建→处理中, 处理人=rc5agt, BPMN 节点 任务分配→工单处理, 进度 1/3)→UI 解决(→已解决, 流程 2/4) | PASS | 03-agent-accepted.png, 04-agent-resolved.png; tickets 表 status=resolved |
| G3 | 审批/经理 | 独立会话登录(部门经理, 本租户数据视角: 6 工单/SLA 66.7%)→我的待办(/approvals)渲染完整(流程待办/业务待办/目录审批/工具调用审批 4 tab, 当前 0 待办=真实状态) | PASS(读取路径) | 06-manager-approvals.png; 待审批任务的完整动作路径由 CI 中 business-flows/approval-workflow.spec.ts 覆盖, 本轮未构造审批链数据 |
| G4 | 租户管理员 | 独立会话登录(Rc5TenantAdmin=系统管理员, tenantId=4)→系统管理中心→用户管理 | PASS | 05-tenantadmin-users-isolated.png; 用户列表仅 2 条(租户 4: rc5ta + system-baseline-4), 零租户 1 用户泄露; "活跃用户 1"租户级计数正确 |

## 观察项

- **O-11 工单 #7 双视角流程绑定信息不一致**: 员工视角显示"未绑定 BPMN 流程, 使用简化审批模式/流转进度未启动", 服务台视角同一工单显示"进行中, 任务分配→工单处理→审批网关 0/3"。同一时刻同一工单两套口径, 显示层缺陷候选(与 QA-0439 家族同属呈现层), 建议后续核实。
- **O-12 前端"系统版本"常量滞后**: 系统管理中心显示 1.6.74(RC 代码无版本常量更新), 纯展示层。
- 登录限流在四角色连续登录下未触发 429(预算 11/min/IP 内, 侧证 G1 会话隔离与限流共存)。

## 结论

Phase 5 判定: **PASS**(4 角色黄金读取+核心写路径全部真实走通; 审批写路径引用 CI 已覆盖的 business-flows 规格, 未在本轮重复构造)。
