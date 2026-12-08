# 多租户功能实测报告与产品工程经验（2026-12-05）

> Status: current · 实测对象：本地 prod 栈 v1.6.70（nginx:80 / backend:8090 / pg:5433）
> 方法：内置浏览器两租户 × admin/agent/end_user 全旅程 + API 级黑盒探测；全程未直接触碰数据库。
> 输入：QA 夹具（租户 `qa-tenant-b` + 6 个 `qa-*` 账号 + 工单 #6/#7，保留在本地库供回归）
> 修复批次：见 `CHANGELOG.md` [Unreleased] 2026-12-05 条目；本文聚焦**发现全量、经验沉淀、后续计划**。

---

## 1. 缺陷清单（实测全量）

### P0 — 已修（本批）

| # | 缺陷 | 根因位置 | 修复 |
|---|------|---------|------|
| 1 | 管理员分配工单恒 403「已被他人认领」，对外只见「操作失败」 | `resolveTaskAssignment` 非审批分支把 `requester_id` 回落成独占 assignee；assign 动作未接入接单路径已有的回收机制 | `advanceTicketWorkflowSteer` 泛化回收 + steerUserID 引导；`RespondError` 透出领域文案 |
| 2 | 通用工单流程在「工单处理↔升级处理」死循环，永远到不了解决/关闭 | 存量部署行是旧拓扑：升级网关两条出边均无条件（默认走第一条），`need_escalate` 条件错挂在驳回/回环线上；仓库内嵌文件已正确但从未触达存量租户 | 确认内嵌文件正确；重建镜像后启动期自动按补丁版本重部署（`resolveTemplateDeployVersion` 既有通道） |
| 3 | 待办「完成」假推进：流程节点前进 4 步，工单状态/处理人/更新时间全程不变，历史只记创建 | 工单状态单一所有者是工单域动作；待办完成只推进流程图（模板语义，非状态 bug） | 设计决策保留；流程动作效果与历史留痕列入后续计划 §4.3 |

### P1 — 已修（本批）

| # | 缺陷 | 修复 |
|---|------|------|
| 4 | 租户管理员可枚举他租户元数据（名称/计费/套餐），`GET /tenants`、`GET /tenants/:id` 均无收口 | 读路径补 `ensureTenantScope`；列表非 super_admin 只返回本租户 |
| 5 | super_admin 跨租户开户被写守卫拦成 5001「操作失败」（MSP/SaaS 开通主路径断裂） | 服务层对目标租户≠上下文租户注入审计型 `SystemContext`；非 super_admin 保持 403 |

### P2 — 已修（本批）

| # | 缺陷 | 修复 |
|---|------|------|
| 6 | 租户列表 `totalPages` 恒 0（响应构造漏赋值） | `computeTotalPages` ceil 口径对齐 users 域 |
| 7 | 用户导出路由缺失：`GET /users/export` 落入 `/users/:id` 报「用户ID格式错误」，导出按钮生产不可用 | 注册路由 + CSV 导出 handler（BOM+中文表头+5000 行封顶） |
| 8 | 工单流转类错误文案被 `FailWithErr` 吞成「操作失败」 | assign/withdraw/forward/cc 改 `RespondError`，与 accept/reject 同口径 |

### P2/P3 — 未修，列入计划（§4）

| # | 现象 | 关键证据 |
|---|------|---------|
| 9 | 菜单回填把无权父菜单当可点击容器：end_user（权限集实测 17 码、无 `audit:read`）仍见「审计日志」入口并落 403 页；agent（48 码、有 `user:read`）见整个「系统管理」组 | `handlers/rbac/menu_service_impl.go` `backfillParentMenus` 回填父项后未标记“容器”，前端照常渲染成可点路由。**已修（2026-12-08）**：`MenuDTO` 增 `isNavContainer`，由回填 ID 集合驱动打标（不按「有 children」反推）；前端容器项只展开不导航。两个症状同源，均已覆盖。父级迁移部分**有意未做**，见 §4.1 第 2 项 |
| 10 | end_user 可见租户级 AI 工具审批队列内容（工具名/风险/参数） | `GET /agent/tools/invocations` 仅 `ai:read` 闸（end_user 持有）；审批动作已正确拒绝（无 `ai:approve`） |
| 11 | end_user 待办页对 `changes`/`service-requests` 审批接口反复 403 噪声 | 页签对无权资源无条件发起请求 |
| 12 | 坐席无「待分配队列」：datascope `OwnedOrAssigned` 有意收窄，但未分配单在列表/流程待办/待领取三处均不可见 | agent 视角 total=0；叠加 #1 后坐席在标准流程中全程无单可接。**已修（2026-12-08）**：`GET /tickets` 增 `unassigned=true` + `DataScopeOwnedOrAssignedOrUnclaimed` 档，仅持 `ticket:assign` 且显式请求时放开；待办队列另见 §4.1 第 6 项 |
| 13 | 新评论立即显示「（已编辑）」 | 评论创建即置 edited 标记 |
| 14 | 跨租户共享全局自增 ID（租户 B 首单 id=7），可推断平台总单量 | tickets 全局 sequence |
| 15 | `switch-tenant` 响应 `user.tenantId` 返回旧租户（会话实际已切换） | 响应契约歧义，前端若依赖会显示错租户 |
| 16 | 错误文案中英混用（如 "Failed to fetch ticket details"） | 前端部分 toast 未走 i18n |

### 实测确认正常（无需动作）

登录/登出/CSRF、建单表单校验（必填+10字符）、SLA 绑定与截止时间计算、审批人自审批过滤、跨租户工单 404 fail-closed、用户列表与处理人候选租户隔离、AI 分诊建议、AI 工具审批授权路径（admin 有 `ai:approve`，实测通过一条挂起 2 小时的中风险调用）、租户初始化基线（7 组件 verified）。

---

## 2. 产品开发经验总结（架构视角）

### 2.1 五条根因模式（本次 8 个已修缺陷收敛成 5 类）

1. **双引擎同构不同步（模板漂移）**：内嵌 `.bpmn` 文件与存量部署行是两套拓扑。升级通道存在（内容 diff → 补丁版本重部署），但它只在镜像重建时生效——**“修复已合入主干”≠“修复已到达租户”**。任何嵌入资源（模板/清单/基线）都必须有“部署行与嵌入源一致性”的可观测信号（启动日志 digest 对比 + 初始化 readiness 组件校验），否则这类缺陷在测试环境全新安装永远复现不出来。
2. **业务动作与流程认领的耦合错位**：BPMN 任务归属（assignee）与工单归属（assignee_id）是两个维度；回退分配（requester 兜底）是引擎的合理默认，但业务动作（分配/接单）必须能**回收**这个默认，而不是被它锁死。回收必须 CAS（乐观并发），显式认领必须不可偷——这两个边界本次都已用测试锁死。
3. **守卫分层各自正确、组合后互相矛盾**：handler 允许 super_admin 跨租户开户、数据库守卫按上下文租户拦写入，两层规则都对，组合起来把产品主路径堵死。教训：**每条跨层业务路径（MSP 开户、平台代运维）都要有一条端到端回归测试穿过全部守卫层**，单元层全绿不等于路径通。
4. **错误分类的“最后一公里”丢失**：`classifyError` 已把领域文案分类好，`FailWithErr` 却只取码、丢文案。可行动的错误信息（“已被他人认领，请刷新”）是运维和用户排障的第一现场，错误映射规范必须写明“码与文案同源”。
5. **回填/兜底逻辑改变了权限语义**：`backfillParentMenus` 出发点是导航容器不丢子树，但它把“无权父菜单”变成了可点击入口。任何“为了 UX 完整性放宽展示”的逻辑，都必须同时携带语义标记并让消费方（前端）改变行为，否则等于静默放宽了权限边界。**已落地（2026-12-08，见 #9）**：标记最终命名为 `isNavContainer` 而非本条最初设想的 `backfilled`——`backfilled` 描述的是「这条曾被回填过」的历史，消费方真正需要判断的是「这条现在能不能导航」，用名字对齐语义才不会在部分过滤场景下判错。落地时还确认了一个反面教训：**“有 children 就是容器”这条推断规则不成立**，真实通过权限的父菜单同样带 children，二者只能靠回传的 ID 集合区分。

### 2.2 测试方法经验

- **细粒度 UI 旅程比 API 抽测有效得多**：本次 P0 链（分配死锁→假推进→网关死循环）在单元/集成测试里全是绿的（accept 路径有测试覆盖），只有真实点击“分配”按钮才暴露。
- **先建夹具再动手**：两租户 × 三角色的 qa-* 账号一次性建好（platform 账号须先 switch-tenant），全程可复用、可回归、可清理。
- **无副作用探测先行**：越权验证用“非法值让校验先失败”的 payload（如 `status:"bogus"`）区分“权限中间件拦了”还是“参数校验拦了”，避免为了探测而真实写坏数据。
- **API/UI 双通道取证**：UI 看体验（toast、菜单、按钮禁用原因），API 看契约（code/message/分页字段），后端日志看真实根因（RID 关联）——三层证据齐了再下结论，避免把自动化假象当产品缺陷（本次“退出登录点错菜单项”与“登录按钮 AX 点击未触发”都被这层过滤掉了）。

### 2.3 流程经验

- 文档同步纪律执行良好：本轮每个修复都在同一批次更新 CHANGELOG；`docs-gate` 的棘轮与表面基线机制让“顺手多改文件”有成本约束。
- 反向验证（改回旧代码让测试精确变红）是本项目已有纪律，本批新增 6 个测试全部按“修复前红、修复后绿”标准构造。

---

## 3. 本批修复清单与验证（含部署实测）

| 变更 | 文件 | 测试 |
|------|------|------|
| assign 回收回落任务 + steer 引导 | `internal/services/ticket_workflow_service.go` | `ticket_workflow_assign_steer_test.go`（正例：回收+引导；负例：显式认领不可偷）+ 生产日志实证（actor 16 → steer 11） |
| 错误文案透出 | `handlers/ticket/handler.go`、`handlers/ticket_workflow/routes.go` | 走既有 RespondError 分类链（classifyError 单一源） |
| 租户读收口 + totalPages | `handlers/tenant/handler.go` | `handler_test.go` +3 例；实测租户 B 列表仅本租户、totalPages=1、`GET /tenants/1` 403 |
| 跨租户开户系统上下文 | `internal/services/user_service.go` | `user_cross_tenant_ctx_test.go`；实测 super_admin 建号 tenantId=2 成功 |
| 用户导出路由 | `router/common_system_routes.go`、`handlers/user/handler.go` | 实测 `GET /users/export` 200 CSV（BOM+中文表头+本租户数据） |
| 模板拓扑升级 + 可观测性 | 内嵌 `.bpmn`（已正确）；`bpmn_template_service.go`（Nop→真实 logger） | `bpmn_template_upgrade_test.go`（补丁版本追加+旧行降级，未修改代码先红）；生产经 `PUT /bpmn/process-definitions/:key` 应急覆写后两租户条件挂回 Flow_4/Flow_Resolve |

部署实测（v1.6.73 镜像，2026-12-05）：
1. 新建工单（qa-user-a）→ 管理员分配（qa-admin-a → qa-agent-a）**200 成功**（修复前 403 死锁），日志确认 `action=assign, steer_user_id=11`。
2. 坐席列表可见该单（OwnedOrAssigned 生效）→ 解决（resolved）→ 关闭（closed）→ 流程实例终止、遗留待办 cancelled，无回环。
3. 存量死循环实例 #6 已由管理员终止。
4. 租户收口/导出/跨租户开户见上表实测列。

遗留观察项（升级通道为何在本轮重启时未自动触发，已由可观测性修复解锁下次定位）：bootstrap 模板升级协程本轮未产生变更，因模板服务 Nop 日志无法判定失败点；修复后任何失败将落 error 级日志。模板现已修复，下次内容漂移即可验证自动升级通道。

---

## 4. 后续开发计划（按优先级）

### 4.0 立即（随本批发布）
- [ ] 重建 backend/worker 镜像并升级本地 prod，按 §3 清单逐项验证；`.env.prod` VERSION 同步（防“容器静默跑旧镜像”）。
- [ ] 存量回环实例清理：管理员终止 QA 工单 #6 的流程实例；生产如有同类实例，按关闭收敛路径终止并通知处理人。

### 4.1 短期（下一个迭代切片）
1. **坐席待分配队列（#12）**：datascope 引入 `OwnedOrAssignedOrUnclaimed`——持 `ticket:assign` 的角色可见本租户未分配单；工单列表加 `unassigned=true` 过滤与“认领”动作入口。这是把 agent 从“旁观者”变成“一线接单角色”的最后一块，必须配跨租户拒绝测试。
   - **已落地（2026-12-08）**：`GET /api/v1/tickets?unassigned=true` + `datascope.ClaimableScope`；权限判定在 handler 层用全部生效角色（含 m2m 附加角色），默认列表口径不变以守住「统计同口径」不变量。认领动作复用既有 `POST /tickets/:id/assign`（已由 `ticket:assign` 闸，无需新端点）。回归 7 例 + 四路反向验证，见 `CHANGELOG.md` `[Unreleased]` V4.0 r19。
   - **仍未覆盖**：流程待办侧的「无主任务可见性」（`docs/product/workflow-domain-findings-2026-12-05.md` 第 62 行记载的「首个任务分配任务 assignee 为空 → 任何角色都看不到」）。该项与工单列表不同源（走 BPMN 任务读面），需单独切片。
2. **菜单回填容器语义（#9）**：`backfillParentMenus` 产物打 `isNavContainer` 标记透传 DTO，前端 Sidebar 对容器项只做分组不做导航（禁点+无路由跳转）。配断言：无权父菜单不可产生导航。
   - **已落地（2026-12-08）**：`dto.MenuDTO.isNavContainer` + `backfillParentMenus` 回传「因回填而加入的 ID 集合」+ `buildMenuTree` 根/子两处打标；前端 `MenuItems` 按该字段决定是否绑导航（含子项分支与 `children` 被清空后的普通分支两处兜底），`Sidebar.filterByCapability` 丢弃子项全被过滤的空容器。原方案写的「打 `backfilled` 标记」更名 `isNavContainer`：`backfilled` 读起来像「这条曾被回填过」的历史事实，而消费方需要的语义是「这条现在不可导航」——两者在部分过滤场景下会分开，用名字准确的那个。回归前后端共 7 例 + 四路反向验证（把判定退化为「有 children 即容器」会红**合法父菜单**用例，这是与推断方案的真正分野），见 `CHANGELOG.md` `[Unreleased]` V4.0 r20。
   - **有意未做：父级迁移**。原计划要求「把『AI 效果评估』从『审计日志』父级迁到 end_user 可达的父级」，**核查后判定不能按字面执行**：该页数据源是 `GET /api/v1/ai/audit-logs` 与 `GET /api/v1/ai/evaluation`，两者路由闸都只有 `ai:read`（end_user 默认持有），而 `AITelemetryService.ListAuditLogs` 的 SQL 只按 `tenant_id` 过滤、返回 `query`（原始 prompt 文本）、`decided_by`、`suggestion_body` 与指纹——**与 #10 是同一类读面缺陷**。若此时把它迁到 end_user 可达的父级，等于把「能看见」从「一个 403 入口」升级为「全租户 AI 提示词与决策底账」。正确顺序是先按 #10 的口径收窄该端点（持 `ai:approve` → 租户全量；否则只返回本人 `user_id` 的记录），迁移随后才有意义。当前容器不可导航后，end_user 已不会落到 403 页；#9 的交互层症状已消除，剩下的是独立的安全切片，不在本节闭合。
3. **AI 审批队列读面收口（#10）**：`GET /agent/tools/invocations` 无 `ai:approve` 时只返回“本人发起的 invocation”；审批动作维持 `ai:approve` 闸不变。
4. **待办页权限化请求（#11）**：前端按 auth store 的权限码条件发起 changes/service-requests 查询，无权页签显示“无权限查看”而非空态+报错。
5. **switch-tenant 响应契约（#15）**：响应增加 `activeTenantId` 显式字段（保留 `user.tenantId` 为成员关系），前端租户切换器改读新字段。

### 4.2 中期（v1.7 品质线）
6. **流程动作效果与历史留痕（#3 的后半）**：为 `ticket_task` 类用户任务补齐执行语义——完成待办时按任务 action 元数据落业务效果（或显式声明“纯流程节点”），工单详情「历史」聚合 BPMN 任务事件与流转记录，终结“假推进”观感。设计约束：工单状态机所有者仍是工单域，流程侧只消费不直写。
7. **租户级 ID 序列（#14）**：评估 per-tenant 发号器（前缀+租户内序列），消除单量侧信道；注意与既有工单号格式（TKT-YYYYMM-NNNNNN）及唯一约束迁移的兼容。
8. **评论/审计元数据落地**：评论编辑标记（#13）与知识库 online_version、audit_log metadata 同受“Ent codegen 本地不可用”阻塞——按既有“手编 migrate/schema.go + 测试锁源”约定排期，或先解 codegen 可用性（CI 内生成）。
9. **错误文案 i18n 收口（#16）**：前端 toast 全量走 i18n 资源，后端领域文案保持中文单一源；契约测试补“响应 message 必须命中资源键”抽检。

### 4.3 长期（架构债，与 ROADMAP v1.7 对齐）
10. **嵌入资源一致性门禁**：把 `internal/bpmntemplates/digest.go` 的摘要机制接入初始化 readiness（`GET /tenants/:id/initialization` 增加 `template_digest_match` 组件），启动日志输出逐租户 digest 对比结果；“部署行≠嵌入源”从静默漂移变成可告警状态。
11. **跨守卫路径回归矩阵**：为“平台开户→租户初始化→租户内业务全链路”建立一条 CI 级 E2E（真实 PG），覆盖 handler 校验/RBAC/租户写守卫/RLS 全部层次——本次 #5 证明单元绿 ≠ 路径通。
12. **测试资产沉淀**：qa-* 夹具账号与两租户旅程固化为可重复执行的 Playwright 套件（复用 `tests/playwright-four-domain-journey.cjs` 的 cookie 罐 + 表单登录配方），纳入发版前手动触发清单。

### 4.4 明确不做（本批否决项）
- 不改 `FailWithErr` 的全局语义（“领域文案可能是英文构造串”是既有决策）；需要领域文案的端点逐个切 `RespondError`。
- 不在引擎层硬编码“管理角色兜底接任务”——归属引导走业务动作（assign/accept），角色兜底属分配规则（assignment rules）的职责。
- 不为网关死循环做数据订正脚本——补丁版本重部署 + 实例终止已闭环，订正脚本会引入第二条模板真源。
