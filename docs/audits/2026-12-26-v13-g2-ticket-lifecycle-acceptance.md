# V13.0 G2 — 专项一「工单与服务台完整性」双账号全生命周期验收报告

> Status: current
> 轮次：V13.0 十项专项 G2（脊柱场景，串联 BPMN/SLA/权限/审计）
> 日期：2026-12-26
> 执行会话：claude-v13-g2-spine
> 基准：`origin/main@ee8ad9085`（PR #432 / QA-0434 已合并）
> 验证栈：`/private/tmp/itsm-v13-mainline`（镜像 `itsm-backend:main-qa0434-ee8ad908` / `itsm-frontend:main-qa0434-ee8ad908`，隔离卷，nginx :13080 / API :18093 / PG :15442）

## 0. 结论

**G2 验收判定：FAIL（有条件通过主链路，4 项检查不达标 + 1 项 P0 前端阻断已修复并主干复验 CLOSED_VERIFIED）**

> **2026-12-26 22:0x 更新（V13.2 轮）**：QA-0437 已随 PR #434 合并主干（`78662988f`），生产镜像 `main-qa0437-78662988` 独立栈（/private/tmp/itsm-v13-qa0437，qa0437- 前缀，:13081/:18094）真实浏览器复验 **10/10 PASS**，QA-0437 → **CLOSED_VERIFIED**。复验记录见 §8。

- 12 环节生命周期（提单→受理→分派→接单→处理→挂起/恢复→升级→解决→用户确认→关闭→评价→重开→知识沉淀）**在 API 层全链路走通**，核心状态机、SLA 权威计时器、BPMN 推进、并发防护、RBAC 均真实工作。
- 4 项 charter 检查项 FAIL（类型流程绑定死字段、历史操作者失真、批量操作假结果、SLA 升级/挂起联动缺陷群）。
- 1 项 **P0 前端提交死锁**（真实浏览器复现）→ 本轮 TDD 修复（RED→GREEN 10/10），待提交 PR。
- 浏览器双账号（isolatedContext 隔离）完成关键幕验证，截图存证 `g2-evidence/01~05`。

## 1. 验收环境与账号

| 项 | 值 |
|---|---|
| 账号 A（员工） | `employee01` id=2, role=end_user, 业务部 |
| 账号 B（服务台） | `agent01` id=3, role=agent, 服务台 |
| 管理账号 | admin id=1（环境配置与交叉评审用） |
| 认证方式 | Cookie（HttpOnly access_token 15min + refresh 30d）+ CSRF double-submit；API 侧用 Bearer（csrf.go:158 白名单） |
| 种子基线 | 12 工单类型（customFields 全空、sla/approval/autoAssign 全关）、20+ BPMN 定义、3 条 incident SLA 策略（P0/P1/P2）、分派规则 0 条 |

## 2. 十项检查判定

| # | charter 检查项 | 判定 | 关键证据 |
|---|---|---|---|
| 1 | 不同工单类型绑定正确流程 | **FAIL** → QA-0438（**2026-12-27 复核：真实根因=域守卫白名单回退，修复=PR #448**，见 §3 QA-0438） | 类型绑定 `service_request_flow` 落库成功，运行时仍启动 `ticket_general_flow`；UI 却显示绑定流程（双面误导）。复核：创建链 payload 正确读取绑定（自 `d80ae263f`），真实根因是 `ticketProcessCategories` 白名单缺 `service_request` 静默回落；#448 红→绿修复，镜像复验随 V13.5 §6 |
| 2 | 动态表单数据真实持久化 | PASS | `tickets.form_fields` jsonb 落库（`{"location":"3楼东区",...}`）；类型 customFields 定义→UI 渲染→提交校验→详情回显全链一致 |
| 3 | 分派规则真正参与运行时决策 | PASS* | 规则条件引擎正确（test 端点正负对照）；类型开启 `autoAssignEnabled` 后创建即自动分派 assigneeId=3；*缺陷：executionCount 恒 0、开关关闭时静默不生效 → QA-0444 |
| 4 | 工单状态与 BPMN 当前任务一致 | PASS | new=Activity_Assign(任务分配)→accept=Activity_Handle(工单处理)；availableActions 与状态联动；UI 流转进度同步（当前节点/下一步/网关 0/3） |
| 5 | 接单/转派/升级共用业务约束 | 部分 FAIL | 并发 accept 唯一赢家（CAS 生效）、重复 accept 干净 409 零副作用；但 escalate 不入任何历史 → QA-0439 |
| 6 | 工单历史记录真实操作者 | **FAIL** → QA-0439 | /history 全条目 userName=""、first_response userId=0；escalate/pending/resume 不入历史；UI 全部显示"系统"且排序乱序 |
| 7 | SLA 计时随生命周期正确推进 | 部分 FAIL | 创建绑定策略✅、受理记录 first_response✅、解决 sla_states→met✅、pause/resume 按暂停时长精确顺延（97s→deadlines+97s）✅；**pending 不联动暂停**（QA-0442）、**升级 urgent 不重算 SLA**（QA-0441）、显示层 paused 无感知（QA-0443） |
| 8 | 工单重开恢复 SLA | PASS | resolved→reopen：status=open、resolvedAt/closedAt 清空、**sla_states met→active、resolved_at 清空**（QA-0434 修复在主干栈复验通过）；closed→reopen 按设计 409（终态）；end_user reopen 403 → 观察项 O-1 |
| 9 | 重复请求和并发操作安全 | PASS | 双账号并发 accept：一 200 一 409，workflow_records 仅 1 条，version 一致；重复 accept 零副作用 |
| 10 | 批量操作返回真实逐项结果 | **FAIL** → QA-0440 | batch-delete [7,8,999]：**7/8 实际已软删但 API 报 409 整体失败**；无逐项结果协议；真实错误文案（"请求 3 条实际删除 2 条"）被"操作失败"吞掉 |

附加环节：
- **满意度评价 PASS**：rating=5/comment/rated_at/rated_by=2 落库，ratedByName 正确回显。
- **知识沉淀 PASS**：draft→review submit→**交叉评审**（"不能评审自己撰写的文章" 403 防护✅）→approve→publish，含 freshness(verdict/citable)/authorityLevel 元数据。观察项 O-3：工单→知识无结构化关联（schema 仅 source_problem_id）。

## 3. 缺陷登记（编号预留 QA-0437~QA-0445，待并入 defect-backlog.md —— 该文件本轮被 claude-v130-main-accept-20261226 认领）

### QA-0437（P0，前端阻断）— 创建工单表单校验失败后 submittingRef 永久锁死
- **复现**（真实浏览器三击复现）：带必填动态字段的类型（如账号申请）→ 漏填任一必填项点"创建工单" → AntD validateFields 抛 errorFields → 滚动到字段但 **submittingRef 不复位** → 补填后再点，line 299 闸门静默 return → **无网络请求、无校验错误、无全局提示，表单永久锁死**（仅刷新可逃逸）。
- **根因**：`itsm-frontend/src/app/(main)/tickets/create/page.tsx:392-397` 校验失败分支 `return` 未复位 `submittingRef.current`；line 402-403 注释明言"放行重试，否则用户被永久锁死"但只修了非校验错误分支。网络证据：两次点击 0 条 `POST /api/v1/tickets` 请求（browser network log）。
- **修复（本轮已做，TDD）**：errorFields 分支 return 前补 `submittingRef.current = false`。回归用例 `submit-guard.test.tsx::必填校验失败后补填再提交应成功`（修复前精确红：`toHaveBeenCalledTimes(1)` 实际 0；修复后绿）。`tickets/create` 3 suites / 10 tests 全绿，tsc 干净。
- **待办**：提交 PR（fix/v130-g2-submit-deadlock）；镜像重建后浏览器复验。

### QA-0438（P1）— 工单类型 workflow_definition_key 为死字段，运行时流程选择不读它 【2026-12-27 复核：原根因误诊，真实根因=域守卫白名单回退，已由 PR #448 修复】
- **复现**：admin `PUT /ticket-types/5 {workflowDefinitionKey:"service_request_flow"}` 落库成功（DB 确认）→ 员工建类型 5 工单 → workflow/state 显示 **ticket_general_flow**；同时创建页 UI 显示"审批流程: service_request_flow"。
- **根因（原判定）**：`itsm-backend/internal/services/process_resolver.go:27-50` 解析链 = 请求指定 → ProcessBinding 表（按 `tickets.type` 枚举）→ 兜底 `ticket_general_flow`；**完全不读 ticket_types.workflow_definition_key**。配置面与运行时引擎脱节。
- **修复建议（原）**：Resolver 增加优先级 1.5：按 TicketTypeID 读类型绑定；或移除类型配置面的绑定入口避免误导。禁止两处事实源（AGENTS.md 单一事实源）。
- **【2026-12-27 复核更新，以本节为准】**两阶段复核后完整结论：
  1. **原根因定位确实误诊**：`process_resolver.go` 仅为兜底链；创建主链路自 `d80ae263f`（2026-09）起已按「请求显式 > TicketType 绑定 > TicketCategory 分类绑定」读取 `ticket_types.workflow_definition_key` 并写入 workflow.start payload（`internal/services/ticket_service.go:322-335`）。
  2. **但「绑定不生效」的观察是真实缺陷，非展示面混淆**（修正本报告早先的复核表述）：真实根因 = `workflow_start_command_handler.ticketProcessCategories` 域白名单 `{""/default/ticket}` **缺 `service_request`**——域守卫把已部署、无跨域变量的 service_request_flow 静默回落通用流程。G2 原复现（绑 service_request_flow → 实例 general_flow）即此缺陷的准确表现。V10.4 轮测的 `ticket_assignment_flow` 在白名单内故 `fails=0`——**两组证据不矛盾，测的 key 域不同**。
  3. **修复 = PR #448**（`fix/v132-qa0438-type-flow-binding`，红→绿 `TestWorkflowStart_TicketTypeBinding_ServiceRequestFlow`，负向 `RejectsOtherDomainFlow` 保留）：白名单追加 `service_request` +6 行论证注释；证据 `docs/audits/2026-12-27-v132-qa0438-acceptance.md`（RC 栈命令 #69 payload 正确而 flow 回落的实证）。
  4. **状态：等 #448 合并后销账**；生产镜像复验（绑定→建单→flow=service_request_flow）随 V13.5 §6 独立容器验收执行。

### QA-0439（P1）— 工单历史操作者失真 + 动作缺失 + 排序乱序
- **证据**：ticket 2 /history：`created uid=2 userName=""`、`assigned uid=3 userName=""`、`first_response uid=0 userName=""`（真实操作者是 agent01）；escalate、pending、resume、rating、close 均不入 /history（DB `ticket_workflow_records` 亦无 escalate）；UI 历史 tab 所有操作者显示"系统"，顺序 18:10→18:10→18:05→18:10→18:03 非单调。
- **根因面**：`handlers/ticket/service.go:1086 GetTicketActivity` 合成逻辑：userName 不富化、first_response 不记操作者、仅覆盖五类动作；前端对空 userName fallback 显示"系统"。
- **关联**：QA-0366（关单不入历史，已修）同族——合成逻辑动作覆盖面缺口仍在扩大面（escalate/pending/resume/rating）。

### QA-0440（P1）— 批量删除无逐项结果且部分执行报整体失败
- **证据**：`POST /tickets/batch-delete {ticketIds:[7,8,999]}` → API 409"操作失败"，**DB 中 7/8 已软删**（deleted_at 落库，未回滚）；响应无逐项结果；`handlers/ticket/service.go:482-494` 计数不匹配即抛 StateConflictError，单语句 UPDATE 已生效不存在回滚。
- **charter 检查项 10 直接 FAIL**。调用方（前端/集成方）误判全败→重试语义混乱、审计失真。
- **修复建议**：返回逐项结果 `{succeeded:[7,8], failed:[{id:999, reason:"not_found"}]}`；或改真事务全有全无（回滚 7/8）；透出具体错误文案。
- **契约评审（2026-12-26 深夜补充，V13.2 执行约束）**：
  - **现状契约确认：非原子**。单条 UPDATE 本身原子执行，但批次语义允许「部分命中谓词的行提交、其余跳过」并返回 409——与权限预检的「全有或全无」语义（任一无权限整体拒绝，`handlers/ticket/service.go:479` 附近）分裂：同一入口，校验阶段全有或全无、执行阶段部分提交。
  - **P0 评审**：建议维持 **P1**、不升 P0。理由：①删除为软删（deleted_at 置空），可 SQL 恢复，无不可逆数据损坏；②非 admin 路径逐单 GetByID 天然零副作用，缺陷面仅 admin 快路径（`BatchDeleteWithCount` 直达）；③无越权（权限预检在先）；④重复提交幂等（谓词过滤已删行，不产生二次破坏）。但「409 假失败 + 数据已变」破坏操作可信性与重试语义，属数据完整性信号失真，P1 修复完成前不得关闭。
  - **修复方向（采纳原子语义）**：权限校验 + 可删除性校验 + UPDATE 全部纳入同一 Ent Tx（Tx Client 贯穿 Service 与 Repository，禁止事务内外 Client 混用）；任一成员不满足谓词 → 整批回滚 + 409 并列出具体成员；并发 TOCTOU 用真实 PostgreSQL 确定性屏障测试验证（Read Committed 下 UPDATE 谓词重评估 + 计数兜底）。**不允许事务外预检替代原子性保证**。
  - **QA-0322 断言调整记录（契约变更登记）**：`batch_delete_honesty_test.go` TestBatchDelete_RejectsSilentCrossTenantNoop 81-85 行断言「409 后本租户两张必须已被软删」——钉住的是 QA-0440 认定的缺陷行为本身（部分执行）。修复后将翻转为「409 后零副作用」。属业务契约变更（部分提交 → 全有或全无），变更原因：删除批次执行语义与同入口权限预检语义对齐 + 消除假失败；全部成功路径 200 的正向行为不变；非降低质量门禁。
  - **RED 证据**：TestBatchDelete_ConflictReportDeletesNothing 修复前红——409 后 own1.DeletedAt 非空（假失败=真丢失），断言行 `batch_delete_honesty_test.go:137`。

### QA-0441（P2）— escalate 提升优先级后 SLA 定义/截止不重算
- **证据**：ticket 2 high→urgent 后 `slaDefinitionId=2 (SLA-P1-高)`、deadlines 不变；urgent 应命中 P0（15/120min）。
- **约束**：红线 5——升级后 SLA 截止语义先确认产品规则再修改；本条只登记现象，修复需产品定义升级语义。

### QA-0442（P2，需产品确认）— pending 挂起不联动 SLA 暂停
- **证据**：status→pending 后 `tickets.sla_status=active`、`sla_states.status=active`、解决倒计时继续；独立端点 `PUT /:id/sla/pause` 工作正常（paused_at/reason 落库、resume 精确顺延）。
- **语义**：ITIL 惯例 pending（等用户）应暂停解决时钟；需产品确认后决定状态机联动或保持手动 pause。

### QA-0443（P3）— GET /:id/sla 对 paused 无感知
- **证据**：sla_states 已 paused（97s）期间，/sla 响应无 paused 标志、responseTimeLeft/resolutionTimeLeft 继续递减（27→26）；resume 后 deadlines 正确顺延。`handlers/ticket/service.go:998-1072 fillSLAComputedFields` 固定 deadline-vs-now 计算，无 paused 分支。显示层缺陷，权威计时正确。

### QA-0444（P3）— 分派规则 executionCount 恒 0 + autoAssignEnabled 静默依赖
- **证据**：规则真实执行（创建即分派）后 `executionCount=0, lastExecutedAt=null`；类型 autoAssignEnabled=false 时规则永不执行且无任何提示。
- **修复建议**：执行计数落库；规则保存时校验/提示「目标类型未开启自动分派」。

### QA-0445（P3）— WebSocket 通知握手 403，实时推送不可用
- **证据**：员工浏览器 console：`ws://127.0.0.1:13080/api/v1/ws/notifications?...` 握手 403，重试循环。轮询（/notifications）可用，功能降级非中断。

## 4. 观察项（不立缺陷，待产品/后续轮确认）

- **O-1** end_user 无法重开自己的单（workflow/reopen 挂 `ticket:close`，403）。用户确认关闭后复发只能重提单。需产品定义 requester reopen 语义。
- **O-2** closed→reopen 409 的对外文案退化为"操作失败"，真实语义"只有已解决的工单才能重开"被吞（与在册"文案退化"缺陷同族，评分接口文案退化在册）。
- **O-3** 知识沉淀无工单结构化关联字段（knowledge_article 仅 source_problem_id），工单号只能写入正文。
- **O-4** 类型无 customFields 定义时员工提单报"包含未定义字段"（400），员工无法自助修复（应提示联系管理员配置类型）；ticket 2 不带 ticketTypeId 时校验跳过，两口径不一致。
- **O-5** 后端日志出现历史遗留 `PUT /approval-chains/1` 参数错误（无 body 校验失败），与验收数据无关，记录备查。

## 5. 浏览器验证摘要（截图 docs/audits/g2-evidence/）

| 幕 | 账号 | 结果 |
|---|---|---|
| 01 员工登录+仪表盘 | employee01 | PASS：角色"最终用户"、菜单裁剪、数据范围标注"仅本人创建或受理"、SLA 达成率真实渲染 |
| 02 提单表单动态字段 | employee01 | PASS：类型卡片→customFields 渲染（text/select/required/可选）；*FAIL：提交死锁（QA-0437） |
| 03 死锁现场 | employee01 | 截图存证：表单已填完整但三次点击无请求无提示 |
| 04 工单详情 BPMN+SLA | employee01 | PASS：自动分派呈现、动态字段回显、SLA-服务请求、流转进度（任务分配→工单处理→审批网关 0/3）、申请人审批限制提示 |
| 05 服务台视角历史 tab | agent01 | FAIL 呈现：操作者全部"系统"、排序乱序（QA-0439） |

会话隔离：双 isolatedContext 各自登录，仪表盘/菜单/数据互不串号（G1 会话隔离项正面证据）。

## 6. 本轮产物与后续

**产物**：
- 双账号（employee01/agent01）+ 分派规则 + 类型 5 customFields + 类型绑定配置（验收环境数据，隔离栈内）
- 工单 2（VPN，全生命周期含升级/评价/关闭）、工单 3（账号申请，resolved→reopen SLA 复活验证）、工单 9（UI 提单）
- 知识文章 1（VPN 手册，published）、前端修复 page.tsx + 回归用例
- 截图 5 张（g2-evidence/）

**后续**：
1. QA-0437 提交 PR（改动已就绪：page.tsx 一处复位 + submit-guard.test.tsx 新用例，10/10 绿）
2. QA-0438/0439/0440 立项修复（P1×3，根因行号已定位）——**2026-12-27 更新：QA-0438 真实根因（域守卫白名单缺 service_request）由 PR #448 修复、销账标注 PR #449 待两者合并；QA-0439 复验 3/9 FAIL 残留缺口归 v134-qa0439-history 修复；QA-0440 归 v133-qa0440-batch-atomic**
3. 缺陷条目并入 defect-backlog.md（等台账会话释放）
4. QA-0441/0442 需产品确认 SLA 语义后修复
5. 章程 G2 状态：验收执行完毕，判定 FAIL（待 QA-0437 PR 合并 + P1 修复后复验）

## 7. 证据索引

- API/DB 交叉证据：本报告 §2/§3 各条（ticket id 2/3/4/5/9、sla_states、ticket_workflow_records、tickets.form_fields 查询输出）
- 浏览器 network/console：QA-0437（0 条 POST）、QA-0445（WS 403）
- 源码定位：page.tsx:299/392-403、process_resolver.go:27-50、ticket_workflow_service.go:1187-1257（reopen 同事务 SLA 复活）、handlers/ticket/service.go:470-496（batch）、:998-1072（SLA 计算）

## 8. QA-0437 主干复验（2026-12-26 22:0x，V13.2 轮）— CLOSED_VERIFIED

**基准**：origin/main `78662988f`（PR #434 合并）；镜像 `itsm-backend/frontend:main-qa0437-78662988`（从 clean worktree 重建）；独立栈 `/private/tmp/itsm-v13-qa0437`（qa0437- 容器前缀、隔离卷 itsm_qa0437_*、nginx :13081 / API :18094 / PG :15443、全新 DB itsm-init 种子）。

**复验 10 项全 PASS**（真实浏览器，employee01，isolatedContext=q43employee）：

| # | 复验项 | 结果 | 证据 |
|---|---|---|---|
| 1 | 员工登录+账号申请场景 | PASS | dashboard→tickets/create→类型「账号申请」动态字段渲染 |
| 2 | 漏填动态必填字段提交失败 | PASS | 红字「请填写目标数据库/权限级别」+ scrollToField 聚焦 |
| 3 | **补填后再次提交成功（核心断言）** | **PASS** | 修复前死锁点；修复后跳转 /tickets/1 详情页 |
| 4 | 真实 POST 请求 | PASS | browser network `POST /api/v1/tickets [200]`（reqid=896），恰好 1 条 |
| 5 | 工单落库 | PASS | tickets 表 id=1：`form_fields={"dbName":"crm_prod","accessLevel":"readonly"}`、requester_id=2、sla_definition_id=5 |
| 6 | 编号生成 | PASS | TKT-202612-000002 |
| 7 | 流程启动 | PASS | process_instances：PI-ticket_general_flow-…，running，任务分配 |
| 8 | 列表回读 | PASS | GET /tickets total=1 可见 |
| 9 | 详情回读 | PASS | 动态字段区/SLA-服务请求(+8h/+72h)/流转进度 0/3/申请人审批限制提示 |
| 10 | 快速双击不重复 | PASS | dblclick 提交 → 仅 1 张新单；DB `COUNT(*)=2, COUNT(DISTINCT ticket_number)=2` |

**回归护栏**：submit-guard.test.tsx 新用例（CI Frontend 17m PASS）；修复前后红绿证据见 §3 QA-0437。

**复验过程发现（流程观察项 O-6，QA-0436 同族）**：`scripts/build-images.sh` 从**当前工作区**构建——主树工作区被还原为无修复版本期间构建的 `main-qa0437-78662988` 前端镜像**tag 与内容不符**（首次复验死锁复现即此因）。已改从 clean worktree 重建镜像后复验通过。**建议**：镜像构建前强制 `git status --porcelain` 校验或改 CI 构建；该风险与本日 QA-0436（构建溯源不符）同根。

**环境注记**：共享栈 itsm-v13-mainline 本轮被并行会话改作他用（p0a/p0b 数据）；其 backend 当前因租户 7/8/9 权限目录不完整被 authz 启动门禁拒绝（fail-closed 按设计工作），归占用会话处理。

---

## 9. QA-0439 主干生产镜像复验（2026-12-27 00:3x–01:0x，V13.2 G2 收敛轮）— **FAIL（3/9），不满足 CLOSED_VERIFIED**

**环境**：主干 `55ba2bf78`（#440+#438 合并）；clean worktree `.worktrees/qa0439-image`（dirty=0）构建镜像 `main-qa0439-55ba2bf78`（backend ID `e335d1c00b3b` 271MB；frontend 命中构建缓存——frontend 源码自 QA-0437 轮未变，内容同源）；qa0437 隔离栈三容器（backend/worker/frontend）换镜像后 healthy，运行容器身份逐一核实为该 tag。复用前核实：旧镜像 `main-qa0437-78662988`（无 revision label）、tickets=2、workflow_records=0、账号 admin(1)/employee01(2)/agent01(3) 齐全；复验全部新建工单，不误用旧状态。

**场景**：employee01 创建 TKT-202612-000004（id=3，high，类型 12）→ agent01 `POST /tickets/workflow/accept` → `POST /tickets/3/escalate`（high→urgent 生效）→ `POST /tickets/3/resolve` → employee01 `POST /tickets/3/close` → `POST /tickets/3/rating`（5 分，ratedBy=2 落库）；SQL 注入脏 record（operator_id=99999 的 escalate + 租户 B 用户 uid=4 的 comment，经 admin API 建租户 qa0439-b 与 agentb01）；并发 6 路 accept（admin×3+agent01×3）于第二工单 TKT-202612-000005（id=4）。

### 9.1 九项判定

| # | 验证点 | 判定 | 证据 |
|---|---|---|---|
| 1 | 真实动作入 history | **FAIL** | 真实 HTTP escalate 后 `/history` 无 escalate 条目、DB `ticket_workflow_records` 无 escalate record（仅有注入的测试 record）。根因见 9.2-① |
| 2 | 操作者身份一致（DB=API=UI） | **FAIL** | created(uid=2 员工一号)/accept(uid=3 坐席一号)/assigned/first_response 三面一致 ✓；**resolved/closed 条目 uid=0、userName 空**→UI fallback 显示「系统」。根因见 9.2-② |
| 3 | 脏操作者 ID 容忍 | PASS | operator_id=99999 条目：uid=99999、userName 空、接口不报错、不影响其余条目 |
| 4 | 稳定排序 | PASS | 8 条目 createdAt 严格单调递减（含注入的 30/20 分钟前条目） |
| 5 | 跨租户操作者不泄漏 | PASS | uid=4（租户 qa0439-b 的 agentb01）条目 userName 空——租户谓词生效，API 与 UI 双面确认不回显他租户姓名 |
| 6 | 真实 record 与兜底合成可区分 | PASS | records 命中→富化（accept 坐席一号）；records 未覆盖→合成（created 申请人富化）；两条来源路径行为可辨 |
| 7 | 并发受理防重 | PASS | 6 并发 accept 恰 1 个 200（admin 赢家 assignee=1），5 个 409（1×版本冲突 4090 + 4×状态门禁 4090）；落库 version 1→2、status=in_progress |
| 8 | 浏览器与 DB/API 一致 | PASS | 员工视角 /tickets/3 历史 tab 8 条目与 API 响应、DB records 逐条一致（空名→「系统」fallback 行为三面一致） |
| 9 | rated 操作者富化 | **FAIL** | DB `rated_at/rated_by/rating/rating_comment` 全部落库（rated_by=2），但 `/history` **无 rated 条目**。根因见 9.2-③ |

### 9.2 三项 FAIL 根因（行号级）

1. **escalate 补写改错层**：QA-0439 将 `WorkflowActionEscalate` record 写入加在 `internal/services/ticket_service.go EscalateTicket`（约 :1890），但 HTTP 主链路 `POST /tickets/:id/escalate` → `handlers/ticket/service.go:530 Service.EscalateTicket` → 普通场景 `s.repo.EscalateTicket`（:553 附近）直达 repo，**不经 internal/services 版本**（该函数仅重开场景经 `EscalateTicketWithTxHook` 走 repo 钩子，亦无 record 写入）。PR #440 的单测（internal/services harness）验证了函数本身，未覆盖 HTTP 链路。
2. **resolved/closed 合成条目无操作者源**：`internal/services/ticket_service.go` GetTicketActivity 兜底合成段（约 :2113-2121）resolved/closed 条目仅写 action/details/ts，未写 userID/userName（QA-0439 修复声明「写侧 record 化留后续」——ResolveTicket/CloseTicket 至今不落 workflow_records，合成无源可用）。此为已知留待项，本轮复验按验收口径仍判 FAIL。
3. **internal repo 领域映射漏 rated 字段**：`repository/ticket/repository_impl.go toDomainModel`（:1145-1230）映射了 ResolvedAt/ClosedAt 但**未映射 RatedAt/RatedBy/Rating/RatingComment**（`model.go:75-76` 字段已定义）；GetTicketActivity 依赖 `tkt.RatedAt` 判定合成 rated 条目（:2129-2140，富化逻辑本身完整），恒 nil→条目永不出现。

### 9.3 判定与后续

- **QA-0439 判定 FAIL**：G2 主目标（userName 全空→富化、排序乱序→稳定倒序）已达成并三面验证，但「动作全量入历史+操作者完整富化」未闭环，**不满足 CLOSED_VERIFIED**。
- **修复路径（红前置→绿后置，下轮执行）**：①escalate record 写入下沉到 HTTP 实际链路（repo 层或 handlers 层事务钩子，与 EscalateTicketWithTxHook 同源）；②ResolveTicket/CloseTicket 落 `WorkflowActionResolve/WorkflowActionClose` records（QA-0366 同族收口）；③toDomainModel 补 4 个 rated 字段映射；每项配 RED 用例（HTTP 链路级，非 internal harness 级）。
- **复验数据**：qa0437 栈内工单 3/4 与注入脏 record 保留作审计样本；测试账号密码已统一为 admin 同款（.env ADMIN_PASSWORD；`PUT /users/:id` 的 password 字段被忽略，改密须 SQL 复制 hash——登记为观察项）。
