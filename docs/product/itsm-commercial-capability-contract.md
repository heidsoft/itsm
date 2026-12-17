# ITSM 商业化整体能力契约

> Status: current

## CAPABILITY

面向企业 IT 管理员、服务台、二线运维、变更经理、审批人和业务员工，系统应提供一条可审计的端到端服务管理链路：用户通过服务目录或事件入口提出需求，工单按 SLA 和 BPMN 流转，处理人员以 CMDB 的 CI、关系和影响范围作为上下文，问题与已知错误沉淀复用知识，变更通过风险、审批、实施和复盘闭环执行，通知与企业连接器触达参与人，AI 只在有权限、可降级、可追踪的边界内提供建议。

商业化目标不是让每个菜单都有页面，而是让以下主链路可以由真实客户数据连续运行、失败可恢复、过程可审计、结果可验收。

## 当前能力结论

### 成熟度定义

- **GA 候选**：核心模型、服务规则、租户边界和主要接口已存在，可进入生产验收；
- **Pilot**：有真实实现，但跨模块闭环、运维、权限或测试仍不完整；
- **Disabled**：骨架、占位或不能安全形成真实业务结果，不应作为已交付能力展示。

成熟度不是文档口径，而是接口契约：`GET /api/v1/capabilities` 对每个条目下发 `maturity`，
并对 `pilot` 条目下发 `pilotReason`（**为什么还不是 GA + 晋升需要补哪块可验证证据**）。
2026-10-22 起该字段为强制项——`pilot` 缺理由或理由里没有「晋升条件」会让后端测试失败，
`ga` 条目带理由同样失败（过期理由与成熟度自相矛盾）。在此之前理由只写在 Go 注释里，
修完阻断项后没人回头改注释，矩阵会长期对外宣称一个已经不存在的问题。
运营侧可在 **管理 → 能力矩阵**（`/admin/capabilities`）核对同一份数据。

| 能力域 | 当前成熟度 | 已有业务证据 | 商业化缺口 |
|---|---|---|---|
| 工单/事件 | GA 候选 | 事件状态机、CI 多选关联、重大事件（`POST /api/v1/incidents/:id/major-incident`）、BPMN 触发、租户过滤；生产装配启用持久化 command/outbox | 仍需固化监控告警来源治理、积压恢复和目标容量验收；**优先级矩阵不是业务证据**（2026-10-02 实测：后端零 `/api/v1/priority*` 路由，`service/priority_matrix_service.go` 的 `SetPriorityMatrixService` 无任何调用点，因此 `incident_service.go:242,627` 的 impact×urgency 派生分支在生产里永不执行；前端 `priority-matrix-api.ts` 及其不可达组件链已在 E3-2 删除（2026-10-02），该能力现在既无 UI 也无客户端） |
| 问题/已知错误 | **GA** | 问题状态、工作流、从问题创建已知错误并建立 problem 关联、受影响 CI 字段；2026-10-21 起关闭必须有解决方案与根因结论（`4090`），「无法确定」也须写入根因字段；**2026-10-21 SLA 与评论 GA 阻断项落地**：问题创建即按 `service_type="problem"` 绑定 `sla_states`（与工单/事件同一 SLA 引擎与多态表），resolved/closed 打解决时间戳，`GET /problems/:id/sla` 从 503 桩重开 `200` 真实契约（`bound=false` 如实表示未绑定），SLA monitor 周期扫描与违规创建覆盖 problem；评论独立表 `problem_comments`，`GET/POST /problems/:id/comments` 从 503 桩转真实契约（跨租户 problem_id 统一 404 不暴露可枚举信号），前端详情页补 SLA 卡片与评论 Tab；**2026-10-22 矩阵晋升 GA**：四项阻断（关闭证据、KEDB 关联、SLA 读写、评论读面）均已在生产装配路径生效（`internal/bootstrap/app.go` 的 `SetSLAService` / `SetKnowledgeRepository` 有调用点），`GET /problems/:id/sla` 不再返回 503 | 重复事件聚类、根因 CI 仍缺；解决后知识**沉淀已通**（2026-10-22 `POST /problems/:id/knowledge`，见知识域行），但评审发布仍非强制闭环 |
| 变更 | **GA 候选** | 受影响 CI 校验、CMDB 影响摘要、关键 CI/高风险依赖/开放事件统计、风险与回滚建议、审批能力；**2026-10-21 门禁收口**：影响摘要被提交审批消费（关键 CI/开放事件 ⇒ 强制 high 风险等级 422 阻断），scheduled 转换复查窗口冲突；审批主链路（提交/审批通过/拒绝）已事务化并有专项测试背书，README「原子一致性待收敛」对主链路已过时；**2026-10-22 审批完整性与事务边收口**：会签/阈值/多级链求值收敛为唯一实现 `evaluateApprovalQuorum` 并接入生产路径 `/changes/:id/approve`（此前一票即批准，单票可推进会签单），未达阈值返回 `pending` 且该票入审计表、链上有驳回票返回 409；终态流转的 `change_approval_chains` 收口移入同一事务（`WorkflowTx`，收口失败整体回滚，含故障注入回归）；无路由的 legacy `ProcessApproval`/`UpdateApprovalRecord` 已删除；未绑定流程实例的回退路径改为**失败关闭**（会签/阈值/多级链未集齐直接 `409`，不再单票放行）；**2026-10-22 实施结果留痕**：新增 `POST /changes/:id/fail`（状态机一直允许 `failed` 却无入口，失败只能报成 completed 或直接回滚），`failed`/`rolled_back` 原因必填并写入新列 `outcome_note`（与状态同一条 UPDATE），PIR 创建收紧为仅 `completed`/`rolled_back`/`failed` | **2026-10-22 失败可回退落地（链路 C 最后一条上线门禁）**：回滚从「自由文本 + 一次状态翻转」升级为逐项确认的回滚清单（`change_rollback_steps` 一行一步，`GET/PUT /changes/:id/rollback-steps` + `POST .../rollback-steps/:stepId`），每步留 status/note/确认人/时间；清单存在且有 `pending` 步骤时`rolled_back` 被 `422` 拦下，清单读取失败按失败关闭；实施开始后清单锁定（否则「清空清单→点回滚」即可绕过门禁），skipped/failed 必须写依据。**刻意不做脚本自动执行**：回滚动作多在生产高危路径（数据库恢复、流量切换），由 ITSM 代跑脚本的风险远大于收益，本域承诺的是「可编排、可逐项确认、可审计」，执行仍由人或既定 runbook 完成。三处残留事务边已收敛（`ProcessApproval` 删除、降级路径随其消失、`CloseChangeApprovalChains` 收口进同一事务），**2026-10-23 第二写路径清零**：legacy 复核器 `checkAndTransitionChange` 整体删除（自带「读状态→独立 CAS」的无事务写路径，是唯一写路径原则的最后残骸），其上锁定的会签/阈值/并发守卫测试全部改走 `TransitionStatus` 生产入口（BPMN 桥接 fixture 驱动）；无事务退化路径（mock/legacy 装配才可达）的状态与结果说明合并为单条条件 UPDATE（`UpdateStatusCASWithNote`），审批链收口兜底失败重试一次后升级为人工收口告警，**未绑定 BPMN 流程时的纯业务回退路径仍不落审批决策**（`ProcessApprovalDecision` 的实例/任务/节点字段均为流程事实，伪造等于往不可变审计表写假账）——该路径已改为 fail-closed：当前这一票不够阈值即 `409` 并提示配置流程模板，不再静默单票批准；发布前需重新评估 GA 候选资格 |
| 服务目录/服务请求 | Pilot（交付失败恢复已收口） | 目录、请求、审批、CI ID、云资源引用与 CI 创建/复用；**2026-10-21 交付链路生产化**：执行权改为原子领取（`pending|failed|过期 running → running`），已完成任务重复执行返回 `4090` 而非二次交付；`attempt_count` 封顶 5 次；`POST /provisioning-tasks/:id/retry` 重新排队（每次尝试独立幂等键，避免入箱层判重导致「接口 200 但什么都没发生」）；`POST /provisioning-tasks/:id/resolve` 支持人工接管（必填依据说明 + 判定人留痕）；worker 崩溃留下的 `running` 由 10 分钟租约回收自愈；**2026-10-23 目录项绑定校验对称化**：`sla_id` 补存在性+租户归属校验（此前可指向不存在的 SLA），审批链/SLA 绑定校验 Create/Update 共用同一实现且 Update 按「请求 ∪ 现值」生效状态判定（此前 Update 可把绑定改成任意整数、`requires_approval` 置 true 可不携带审批链）；**2026-11-02 真实账号验收收口**：交付凭据支持 `secret://` 与 `env://ITSM_ALIYUN` 两种引用（后者经 compose 向 backend/worker 透传），失败审计带 `ClientToken`/`possibleCloudResource` 对账证据，人工判定事务内落 `provision.resolve.manual` 审计，永久性云错误（余额/配额/参数/权限）快速失败不再重投，创建阶段收敛审批计划并 fail-closed；真实账号端到端已跑到 `RunInstances`（云侧因账号余额不足拒绝，凭据/签名/账号/地域链路全部验证通过，非代码问题） | 目录项到 CI Type、交付模板、BPMN、SLA 的绑定不统一；交付仅覆盖 ECS 一种资源；缺自动释放/回滚动作（中途失败靠幂等键对账 + 人工判定兜底，不是「补偿整体未实现」）；账号充值后仍缺一次「真实创建并释放 ECS」的成功闭环验收 |
| CMDB | GA 核心 + Pilot 发现 | CI、类型、关系、拓扑、历史、影响分析可用；阿里云连通已验证；**2026-10-23 云发现 Job 闭环**：`POST /discovery/jobs` 转正（来源校验 + 同事务入队 `cmdb.cloud_discovery.run`，幂等键 409）；Job 级执行器（租约认领 → serviceCodes×regions 逐 scope 拉取 → identity_hash diff → discovery_results 落证据 → 资源写回 + first/last_seen/missing_count/stale 溯源 → 终态 summary）；任务读/操作面（列表/详情/取消/重试，parentJobId 溯源）；旧 Runner.RunAll（直写 CI 绕过三张表）删除；**2026-10-23 定时调度落地**：`discovery_sources.schedule` 此前全仓无消费者，现由后台每分钟按租户消费（锚点取上次入队时间而非 lastSuccessAt、在途守卫、按 `tenants.timezone` 解释 cron、幂等键由「来源+触发点」派生防多副本重复），来源读面新增 `nextRunAt`/`scheduleError`，写错的表达式在保存那一刻就可见；**2026-10-23 差异决策面落地**：`POST /discovery/results/:id/apply|reject` 把 manual 策略下的 pending 差异从「只能看」变成「可确认/驳回」（应用写 cloud_resources 并推进 sourceFingerprint，重复决策 409，资源消失 fail-closed）；**2026-10-25 发现结果回写配置项**：按 `serviceCode|resourceType` 映射（云主机→`cloud_vm`、k8s/pod→`kubernetes`）建账/刷新，动态属性只从云标签推断，凑不齐必填项记 `deferred` 不臆造，资源连续缺失只把已链接 CI 标 `stale` 不动生命周期；**2026-10-26 人工补全入口闭环**：`GET /api/v1/cmdb/discovery/pending-resources`（`cmdb:read`）列出已映射但因必填凑不齐而未建账的资源及属性缺口，`POST .../pending-resources/:id/register`（`cmdb:write`）按提交值补录建账（与标签合并、提交值优先），「必填」在缺口计算与建账校验共用 `CIAttributeValidator` 同一份有效属性定义查询，前端「服务图谱注册中心」新增「待建账资源」页签与补录弹窗；**2026-11-07 覆盖水位线落地**：每 scope 的 coverage start/end + 分页完成证明 + provider watermark，中断 scope 断点续扫、缺失判定按水位线窗口（同窗口补采不误判缺失/不触发退役）、连续失败自动重置自愈，调度按水位线增量推进（手动全量强制新窗） | 主流云 API 无 modified-since 过滤，发现仍是如实全量列举 + 指纹去重写（增量体现在覆盖进度推进，不是「只拉变化」）；真实云账号下的全量与增量发现均未验收（capability 仍标 Pilot）；已支持按发现源隔离缺失计数及人工退役复核（`TestReconciliationRetirementReview`），来源归属变更和实际云账号对账仍需验收 |
| BPMN/审批 | Pilot | 流程定义、绑定、实例、任务、变量、历史；工单与事件已使用持久化 command/outbox；旧审批提交停写，无 BPMN 待办时拒绝业务直批；**2026-10-23 工单审批桥接原子收敛**：BPMNFirst 与 legacy 两条路径的 approve/reject 桥接均收进业务同一事务（`CompleteBusinessApprovalTaskWithClient`），流程任务完成与审批写入原子提交/回滚，不再产生「流程已批、审批行 pending」的孤儿分叉（hook 注入失败回归锁）；建单 goroutine 兜底触发失败升 Error + 补跑指引；**2026-10-24 流程定义存在性闸门**：本地生产栈实测发现 high/urgent 工单与 emergency 变更「单据建了但永远没有流程」——代码兜底返回的 `ticket_urgent_flow` / `change_emergency_flow` 在 `service/bpmn/` 下从无模板，`workflow.start` 重试 8 次后进死信。现补齐 `change_emergency_flow.bpmn`（评估→实施→验证→关闭，与 `need_approval = type != emergency` 同语义），并在交给触发器前统一校验 + 回退内置流程，全部不可用时报可操作错误；**2026-10-24 ServiceTask action 链路打通**：实测 `workflow.service_task.execute` 36 条全部 dead_letter、0 条成功——模板里的 `<metaData name="action">` 在解析端（`BPMNServiceTask` 无 `Action` 字段、`enrichProcessElements` 只解析 service_task_type）与注入端（`mergeServiceTaskVariables` 不写 `variables["action"]`）双双断开，六个 handler 恒取空串走 default。现两端接通并支持 Camunda `inputParameter` 写法，节点声明优先于流程变量；lint 规则组 7 新增部署期 error（依赖 action 的 handler 漏配即拒绝部署） | 配置与历史查询继续保留；**2026-10-31 运行时能力矩阵同步降为 Pilot**（此前矩阵误报 GA）：问题域创建不落 `workflow.start`（`WorkflowStartCommandHandler` 的 problem 分支无生产者，生命周期仅在已有实例时桥接）、ServiceTask 外部副作用与流程完成仍分属两个事务、补偿只支持结束事件驱动且无内置模板、存量 pending 待办迁移盘点、跨域实例级 E2E 待补；发布创建已与 `workflow.start` 同事务入队，不再是缺口。**2026-11-08 四项阻断收口**：① ServiceTask 输出/完成凭据/receipt/审计/补偿登记/节点完成/流程推进并入同一个 ent.Tx，回滚后按凭据缺失重放且复用幂等键，不再是两套事务；② 新增内置 `compensation_recovery_flow.bpmn`（补偿结束事件 + 补偿边界事件 + 补偿处理器）与管理面 `TriggerCompensation`（dry-run/apply、逆序、幂等、触发留痕与审计同事务）及 `cmd/bpmn-compensation`；③ 存量 pending 待办从只读盘点升级为「计划 + 默认 dry-run 的可执行迁移」，只自动处理孤儿实例与显式指定目标用户的未指派待办，带幂等键与审计，`cmd/pending-task-migration`；④ 补跨租户跨业务域真实起流的实例级 E2E，并交付 `scripts/acceptance/workflow-cross-domain-acceptance.sh` 证据脚本与 `docs/acceptance/workflow-cross-domain-signoff.md` 逐项签字清单。**仍维持 Pilot**：真实租户跨域联调尚未由验收人执行并签字，签字栏为空，不得由脚本或 AI 代签；签字完成后才在独立批次评估晋升 |
| SLA | GA 候选 | 定义、截止时间、违规、预警、通知、指标、逐租户 watcher；**2026-10-21 统一绑定补齐**：ticket/incident/problem/service_request 四域全部写同一 `sla_states` 多态表（服务请求 2026-10-21 接入，`GET /service-requests/:id/sla` 真实契约），monitor 全表扫描自动覆盖新类型 | 日历/工作时间、暂停计时、升级动作需生产验收；服务请求无 priority 维度（定义仅按 service_type 匹配） |
| 知识/RAG | Pilot | 文章、关键词检索、向量检索降级、LLM 问答、租户过滤；向量删除已实现并经 outbox 接线（`service/vector_store.go:88`、`handlers/knowledge/outbox.go:75 deleteWithVectorOutbox`）；**2026-10-22 问题→知识沉淀闭环落地**：`POST/GET /problems/:id/knowledge`（现象/根因/方案模板化沉淀为草稿 + 反查，`source_problem_id` 来源追溯，无根因无方案 422 拒绝空壳沉淀，沉淀走既有评审流），调查摘要 `KnowledgeArticles` 字段接通真实数据；**2026-10-22 发布门禁收口**：`/publish` 强制 `review_status=approved`（未过评审 409/4090，堵住绕过防自审的旁路），评审通过即同事务入索引、驳回/撤回即出索引，重复发布幂等；「沉淀→评审→发布→RAG 可检索」端到端验收已自动化（`publish_gate_test.go`：草稿检索 0 条 → 审批通过 1 条 → 撤回 0 条）；**2026-10-31 分类可见性收口**：列表/详情/分类/统计/推荐/最近/检索与问题页反查统一按 RBAC 分类权限收窄，SQL 先过滤后分页（`total` 为访问者真实可见数），作者豁免，权限状态不可得时失败关闭，跨角色回归已覆盖 | 知识检索的人工验收口径仍未建立：典型问题集召回率、真实语料下的引用质量未验收；2026-10-31 已退役忽略 problemID 的重复读面 `/problem-knowledge-articles/problems/:id`，反查统一为 `GET /problems/:id/knowledge`，调查页沉淀补写 `source_problem_id` 并校验问题租户归属 |
| AI | Pilot | LLM Gateway、分诊、摘要、RAG、AI 审计和工具框架；**2026-10-23 置信度/反馈/溯源三契约落地**：分诊响应携带 `promptVersion`（`triage-v1`）+ 决策链路 `model`（guidance/llm/keyword）+ `auditId`（服务端自动落 `ai_audit` 底账，`accepted=NULL`，操作者经 PATCH 翻转，前端不再伪造 `model` 自报）；`POST /ai/audit` 的 confidence 统一 0-1 并入口校验（越界 400/1002，不再静默 clamp 污染 evaluator 分桶）；工单 RCA 补 `promptVersion`（`ticket-rca-v1`），RCA/事件分析的 `ai_analysis_results` 持久化携带真实置信度；分诊改用租户版 `SuggestForTenant`（修 `tenant=1` 硬编码）；**2026-10-31 评测接真实路径**：RAG 期望改按文章标题引用真实语料（`datasets/corpus/rag_corpus.jsonl`，与库主键解耦），检索走生产 `service.RAGService` 关键词路径（真实 SQL，实测召回率 0.80）；预测分数由生产 `SLABreachPredictor` 产出（排序层=预计解决时长/SLA 窗口，与人工标注独立，标注依据逐条留存）；摘要候选走 `SummarizeService` 真实降级路径并有退化敏感性守卫；`cmd/ai-eval` 提供由人执行、配置缺失报错不悄悄降级、指标与 CI 同口径的 LLM 档验收命令 | 分诊/RCA 已有版本与底账；LLM 调用自 2026-10-26 起带 tenant_id/request_id 归因（历史行归因不可回填）；摘要/预测/chat 已强制溯源并落 `ai_audit` 底账，深度分析只给口径版本与 `method=aggregate`、不伪造 model；租户 token 配额与成本口径已落地；CI 评测已接真实生产路径（RAG 期望按标题引用真实语料 + 生产 RAGService 关键词检索，召回率 0.80 为真实测得；预测分数由生产 SLABreachPredictor 产出并与人工标注独立），LLM 档验收命令 `cmd/ai-eval` 已就绪，但真实 LLM 与真实知识库语料的质量验收**尚未由人执行并归档**——指标达标与否没有签字记录；高风险动作不可自动执行 |
| 连接器/通知 | **通知 GA** / 连接器 **Pilot（飞书/企微/钉钉三家）** | 通知：偏好过滤、幂等键、outbox 重试、投递审计读面（`GET /notification-deliveries` + 失败重试）、渠道诊断（`GET /notifications/channels`：装配/健康/收件目标三合一）；连接器：**2026-10-21 企微/钉钉 Disabled→Pilot 转正**——三家 Send/HealthCheck/VerifySignature/ParseInbound 同层级实现（编译期接口断言），回调路由与审计注入全链路装配，部署就绪由 `ITSM_{FEISHU,WECOM,DINGTALK}_READY` 如实申报；**2026-10-22 健康面租户收口**：`GET /connectors/health` 与 `/connectors`、`/connectors/configs`、`/connectors/lifecycle`、Provision 响应统一改用 `connector.Manager.HealthCheckTenant`（此前调 `HealthCheckAll`：任一租户既可读到别家连接器的名字与状态，也可借一次请求探测别家端点可达性），健康响应改为 `{tenantId, items[{name, provider, ok, ...}]}`，前端健康列不再硬编码租户号（此前恒取不到值，状态列永远显示"已启用"）；**2026-10-22 密钥轮换接线**：`POST /connectors/configs/:name/rotate-secret` 从零路由引用的死代码接成可用端点（`connector:write` + `audit_log action=rotate_secret` 只记键名），语义为**立即生效**（旧凭据即刻失效，无并行宽限窗口——三家 IM 收发验签都只读一份凭据，历史 `gracePeriodHours` 从未被执行已移除），Init 失败保留原凭据、落库失败回滚运行态；**2026-10-22 市场安装闭环**：安装/配置/卸载三处不再把「记录成功」当成「运行态成功」——连接器起不来时安装记录置 `failed` 并写 `error_message`（此前 `provisionConnector` 的失败被 `Warn` 吞掉后照样置 `active`，市场页显示已安装而实际一条消息都发不出去），配置更新改为**先注册成功再落库**（失败 `409` 且库内保留上一份可用配置，运行态仍是旧实例），卸载校验实例确实注销（`Revoke` 键含 provider，历史数据 provider 不一致会残留，残留即 `409` 不标 `uninstalled`），卸载后重装与 `failed` 状态下重复安装都重新走注册，不再因「记录已存在」直接标 `active`；**2026-10-22 入站回调去重收口**：飞书 webhook 的持久化去重器 `SetInboundDedup` 注入后**从未被读过**（仍在用进程内 map，进程重启即清零、多副本各存一份，而 task_event 是唯一会真正改写飞书任务的入站路径），现改为 `connector_inbound_dedup` 表登记（`timestamp:nonce`，租户隔离在列里）；业务处理失败时释放该行，让平台重投能重新接管（否则一次瞬时失败就被判「重复」永久丢事件），去重存储不可用则 `500` fail-closed；`CleanupExpired` 补上每 10 分钟的后台清理（此前唯一调用点是单测，表只增不减），并让过期行在清理任务没跑过时也能被覆盖——schema 注释一直承诺「expires_at 后允许覆盖」，但唯一约束不会随时间自己消失 ；**2026-10-22 死信人工重放的产品面闭环**：命令总线重放（`POST /admin/operations/commands/{id}/replay`、`/bulk-replay`）与失败投递重试（`POST /notification-deliveries/{id}/retry`）此前**只有 HTTP 端点**——界面里唯一可点的「重放」藏在租户初始化抽屉里，只覆盖产品基线安装那一类命令，BPMN 服务任务死信、通知投递命令死信、失败投递全部只能 curl；现新增**管理 → 死信与重放**（`/admin/operations`），命令死信与失败投递两个 Tab 共用同一份 `summary`（`deadLetter`/`pending`/`processing`/`stuckLeases`），支持按命令类型过滤、单条重放与批量重放（保留原幂等键，worker 仍按原身份去重）；**投递重试此前不幂等**：同一条 `failed` 投递连点两次会入两条新命令、真实发送两条一样的通知（旧记录刻意保持 `failed` 作为失败证据，按钮永远可点，天然诱导重复点击），现按「重试命令谱系」拦截——已有 `pending`/`processing` 的重试 → `409`「已有在途重试」，上一次重试已 `succeeded` → `409`「已重试成功」，只有上一次重试 `dead_letter`/`cancelled`（确实没送出去）才放行；判定用幂等键前缀且必须再精确复核一次（SQL `LIKE` 会把幂等键里的 `_` 当通配符，把无关投递误判成在途，导致该投递永远重试不了）| 真实飞书/企微/钉钉租户联调验收（验签算法与事件字段以线上为准）仍需逐项验收；企微/钉钉的 OAuth/任务双向同步等飞书级深度集成未做 |
| 市场/扩展交付 | **GA** | 目录管理（商品、版本行、上下架）闭环；**交付类型只认「能不能装」一处判定**：`service/marketplace.IsDeliverableType` = {connector, skill}，plugin 刻意不交付（平台无宿主运行时）→ 安装/配置/升级返回 `501`，目录写入与上架直接 `400` 拒绝，历史 `jira-sync-plugin` 种子行置 `deprecated` 而非删除（安装记录与审计仍引用它）；**技能装载**：版本行 `manifest_path=skill://<技能码>` 必须命中本进程 `SkillRuntime`（`internal/bootstrap/app.go` 的 `SetSkillRuntime` 注入，与 `SetSkillEntitlements` 同一实例），定位符缺失或运行时不可用时安装如实置 `status=failed` + `errorMessage`（列出可用技能码）而非假成功，升级同场景返回 `409`；**版本升级与回滚**：`POST /items/:id/upgrade`（`targetVersion` 可省略即升 current latest、`v` 前缀归一化、目标更旧即回滚、同版本幂等且零写入、按**目标版本**声明复核依赖、运行态先行且失败保持原版本 `409`）；**auto_upgrade 真执行**：`PATCH /items/:id/auto-upgrade` 用 `*bool`（`false` 合法、缺字段 `400`）并落审计，执行者为 `RunAutoUpgradePass`（15 分钟轮、仅 `ITSM_PROCESS_MODE=worker|all`、单轮 5 分钟超时、逐商品失败隔离、扫描范围限可交付且已上架）；**存量依赖对齐**：`GET /marketplace/dependency-status` 逐条安装复核前置，三态 `ok`/`unsatisfied`/`declaration_missing`（缺版本行的存量商品不能并进「没问题」），只读不修数据；契约面：商品详情下发已发布 `versions[]`（列表省略该字段=未加载，非没有）、安装记录带商品边字段与 `upgradeAvailable`、配置脱敏、swagger 注解已从 Ent 模型改为 DTO；回归覆盖路由级 status/租户/权限与后台 pass 的执行者来源（`handlers/marketplace/handler_upgrade_test.go`、`service/marketplace/auto_upgrade_pass_test.go`、`internal/bootstrap/marketplace_delivery_assembly_test.go`） | **没有制品分发层**：技能「安装」是激活编译进后端的既有代码，`download_url` 无读取方——第三方技能仍需随后端版本发布，制品仓库、签名校验、沙箱执行属 roadmap（Plugin marketplace v2），不在本承诺内；plugin 域整体未交付；新版本配置与旧安装不兼容时缺配置迁移（当前沿用上一份配置）；真实租户的「上架→安装→升级→回滚」尚未由客户语料验收，种子只创建产品模板 |
| RBAC/多租户/审计 | GA 候选 | 角色权限、Endpoint ACL、租户过滤、AuditLog、多处跨租户测试 | 各域仍需能力级权限矩阵；后台任务/system actor、审计相关 ID、敏感字段脱敏必须统一 |
| 报表/运营 | Pilot | 管理者统一服务质量视图（`GET /reports/service-quality`：KPI/SLA/事件分布/满意度/趋势/工单统计一次聚合，`metricVersion` 口径版本随响应下发，行级口径与工作台同源）；SLA、事件等局部指标和 Dashboard | 工单分析和预测的 CSV、Excel 导出已记录行数、范围和文件摘要（`TestReportArtifact`）。剩余缺口为 MSP 跨租户汇总边界和其他导出入口的审计覆盖 |

## CONSTRAINTS

### 固定产品规则

1. **业务主线优先于模块数量**：首个商业版本只承诺能跑通并验收的链路，不承诺所有现有菜单。
2. **CMDB 是流程上下文，不是独立资产表**：事件、问题、变更、服务请求必须引用同一 CI 身份、关系和来源语义。
3. **BPMN 是唯一流程编排层**：不得在各业务域增加第二套审批或状态流引擎。
4. **业务落库与异步动作可靠衔接**：流程启动、通知、连接器投递、AI 调用、云发现不得依赖 HTTP 请求内 goroutine 保证交付；采用持久化 command/outbox、可重试 Worker 和幂等消费。
5. **后端状态机是权威**：事件、问题、变更、请求、知识发布、CI 生命周期均由服务层校验，前端不能独自改变状态。
6. **所有自动化都有来源和审计**：actor、tenant、request、业务对象、流程实例、连接器投递或 AI invocation 必须可关联。
7. **AI 默认是决策支持**：无模型时确定性降级；有模型时保留模型、prompt、输入来源、置信度、采纳/拒绝和反馈。
8. **密钥只存引用**：连接器和云账号使用 tenant-scoped SecretProvider，API、日志和审计不返回密钥。
9. **多租户失败关闭**：后台任务、搜索、RAG、导出、回调和拓扑查询必须显式携带 tenant；平台 bypass 要有原因和审计。
10. **能力状态由后端事实驱动**：build capability、deployment readiness、tenant readiness 和 actor permission 共同决定 UI，隐藏菜单不是授权。

### 核心业务不变量

- 一个业务动作失败不能留下虚假的成功状态，例如“工单已创建但流程永远没启动”。
- CI 被退役、合并或来源变化时，历史事件、问题、变更和请求引用仍可解释。
- 变更进入审批前必须完成受影响 CI 校验；关键 CI 命中、开放重大事件或缺少回滚计划时按策略阻断或升级审批。
- 问题关闭前必须明确根因、解决方案或无法确定原因；Known Error 需要 workaround 和受影响范围。
- 服务请求的审批完成不等于交付完成；交付失败必须进入可重试、人工接管或补偿状态。
- SLA 计时使用服务端权威时间和策略版本；暂停、恢复、节假日和策略变更均可追溯。
- 知识只有已发布、当前版本且当前 actor 可见的内容才能进入 RAG。
- 连接器投递至少一次，业务侧按幂等键去重；失败进入重试/死信并可人工重放。

## IMPLEMENTATION CONTRACT

### Actors

- 员工/申请人：提交服务请求、事件，查看进度和知识；
- 服务台：分诊、关联 CI、响应和升级；
- 二线/三线处理人：处理任务、问题、变更和知识；
- 变更经理/CAB：评估风险、审批、窗口和 PIR；
- CMDB 管理员：维护模型、来源、对账和数据质量；
- 平台/租户管理员：流程、SLA、权限、连接器、AI 和模板配置；
- System Worker：执行可恢复的流程命令、通知、同步和索引任务，使用明确 system actor。

### 商业 MVP 主链路

#### 链路 A：事件到恢复

`告警/人工报障 → 事件创建 → CI 关联 → 影响/优先级 → SLA → 分派/BPMN → 处理 → 恢复确认 → 关闭 → 审计/指标`

上线门禁：CI 关联跨租户失败；流程启动可恢复；SLA 预警/违规真实投递；重大事件升级；关闭码、时间线和审计完整。

#### 链路 B：重复事件到问题/知识

`重复事件 → 问题 → 根因 CI/关系 → workaround → Known Error → 解决 → 知识草稿 → 审核发布 → RAG 可检索`

上线门禁：事件关联问题；CI 使用强引用；Known Error 生命周期；知识版本与权限；向量索引/删除一致；无 LLM 时关键词检索可用。

#### 链路 C：受控变更

`变更创建 → 受影响 CI → CMDB 影响摘要 → 风险策略 → CAB/BPMN → 窗口 → 实施 → 验证/回滚 → PIR → 关闭`

上线门禁：影响分析进入提交门禁；审批与业务状态一致；高风险变更必须回滚计划；失败可回退；PIR 和审计不可跳过。

#### 链路 D：服务请求到交付

`目录项 → 表单校验 → SLA/流程绑定 → 审批 → 交付任务 → CI 创建/变更 → 验证 → 完成/补偿`

上线门禁：目录版本固定到请求；审批与交付分态；Provisioning 幂等；失败可人工接管；创建的 CI 保留请求和执行来源。

### 跨域接口

| 提供方 | 消费方 | 必须稳定的契约 |
|---|---|---|
| CMDB | 事件/问题/变更/请求 | CI identity、criticality、environment、lifecycle、关系、影响范围、source health |
| BPMN | 所有业务域 | definition/binding version、instance/task/status、business correlation、command result |
| SLA | 工单/事件/请求 | policy version、start/pause/resume/deadline/breach、calendar、escalation |
| 知识 | 服务台/AI/RAG | published version、visibility、tenant、source citation、index state |
| 连接器 | 通知/审批/告警 | tenant installation、secret ref、idempotency key、delivery status、callback signature |
| AI | ITIL 各域 | capability status、model/prompt version、confidence、evidence、decision feedback、audit ID |
| 审计 | 全域 | tenant、actor、request/correlation ID、object、action、before/after hash、result |

### 业务状态与可靠执行

建立统一但不混淆领域的可靠执行机制：

- 业务事务写入实体状态和 outbox command；
- Worker 按 tenant 和 command type 领取，使用 lease/fencing；
- BPMN 启动、连接器投递、AI 调用、索引、CMDB 同步各自幂等；
- command 保存 attempt、heartbeat、错误分类、next retry 和 dead-letter 状态；
- 业务页面可见“流程/通知/交付未启动或失败”，不能静默吞错；
- 重放动作受 RBAC 控制并写审计。

### 商业化能力状态接口

`GET /api/v1/capabilities` 已提供（`router/router.go:376` 注册，`handlers/capability/handler.go:27-36` 定义 DTO），每项返回：

- `key`、`maturity` (`ga|pilot|disabled`)；
- `buildAvailable`、`deploymentReady`、`tenantReady`；
- `allowedActions`（当前 actor 可执行动作；契约里原写的 `permissions` 字段尚未返回，属待补项）；
- `dependencies`、`degradedReason`、`lastHealthCheckAt`；
- `dependencyRisks`（仅当存在未达 GA 的依赖时下发）：列出该能力直接依赖、成熟度仍为 `pilot`/`disabled` （或 registry 中查不到）的能力键。`maturity` 只描述本能力自身，不替依赖背书——例如 `incident`/`problem`/`change` 标 GA 但依赖仍是 Pilot 的 `workflow`，发布判定不得据此认为整条链路已验收；空集时字段省略，旧消费方零破坏。
- `acceptanceVersion`：能力矩阵最近一次对账的日期（`YYYY.MM.DD`，当前 `2026.12.17`），核对 registry 成熟度、README/本契约口径、`pilotReason` 与对应回归证据。它是契约级基线，不是发布版本，也不代表全部能力已验收；各能力是否可承诺仍看 `maturity`、`deploymentReady` 与 `pilotReason`。该值不得早于 CHANGELOG 最新发布版本——发版未复核矩阵会让 `handlers/capability` 的守卫测试失败。

CMDB、AI、RAG、连接器和外部通知首先接入；基础 ITIL 页面不因能力接口故障而不可用。

### 运营与可观测性

商业版本至少持续度量：

- 事件量、首次响应、恢复时间、重开率、重大事件数；
- SLA 达成率、预警到响应时长、违规和升级成功率；
- 问题消除的重复事件数、Known Error/知识转化率；
- 变更成功率、紧急变更率、回滚率、变更引发事件数；
- 请求审批耗时、交付耗时、失败/人工接管率；
- CMDB 完整率、stale 比例、来源健康、同步覆盖和冲突；
- 流程命令、通知、连接器、AI、索引任务队列深度和失败率。

所有管理指标要有租户、时间范围、状态定义和版本化口径。

### 升级与发布安全

升级能力本身属于产品能力，而非运维附赠：

- 每个候选版本产出不可变证据包：`VERSION`（生产禁用 `latest`）、镜像 digest、Git SHA、迁移结果、E2E 结论、恢复演练记录；
- 升级前提供 Pre-upgrade Check：schema 漂移、未执行迁移与索引缺口、租户覆盖、兼容性与预估耗时，输出可评审报告；
- 库侧结构漂移必须在 ent 自动迁移之前由前置钩子自愈（`Schema.Create` 先于 ledger 迁移执行），迁移顺序契约不可依赖约定；
- 迁移必须可演练（脱敏副本 dry-run）且可回滚，回滚 RTO 需可度量；
- 部署自诊断（Doctor）与 `/api/v1/capabilities` 共用同一事实源，不得产生第二套健康真相；
- 多租户隔离提供客户可读的证据物（租户覆盖矩阵、越权用例结果、豁免理由），供企业安全评审使用。

详细设计见 [deployment-upgrade-safety-diagnosis-and-design.md](./deployment-upgrade-safety-diagnosis-and-design.md)。

## 产品化优先级

### P0：先形成可售卖闭环

1. 将剩余业务域的 BPMN/通知触发继续收敛为持久化 outbox/worker，并固化积压、重放和死信运维；
2. 固化“事件—CI—SLA—流程—恢复”和“变更—CI—风险—审批—PIR”验收旅程；
3. 完成 CMDB 阿里云 ECS Job/Worker/Diff/对账/审计闭环；
4. 统一后端 capability/readiness 与前端入口；
5. 为每条主链路补租户、RBAC、审计、失败恢复和 E2E 测试；
6. 建立升级与发布安全基线：预检脚本（环境/漂移/索引/legacy 重放）、发布证据包，并将「脚本已写未执行」纳入事故定义。

### P1：提高客户持续使用价值

1. 问题—Known Error—知识发布/RAG 闭环；
2. 服务目录—审批—交付—CI 变更闭环；
3. 飞书生产连接器，随后再扩企微和钉钉；
4. SLA 工作日历、暂停/恢复和升级治理；
5. CMDB 数据质量和管理者运营报表。

### P2：形成差异化

1. AI 影响分析、CAB 摘要、根因候选、SLA 预测的评测与反馈闭环；
2. 可声明 Skill、连接器市场和插件市场；
3. MSP 跨租户运营、商业套餐和容量治理；
4. 更多云厂商、Kubernetes 和自动关系发现。

## NON-GOALS

- 不在当前阶段复刻 ServiceNow 的全部 CSDM、Discovery、ITOM、HRSD 或 SecOps；
- 不把每个现有页面都升级为商业承诺；
- 不用 AI 替代审批、权限、状态机和高风险操作的人类责任；
- 不同时生产化飞书、企微、钉钉和所有云厂商；
- 不在业务 Controller 中新增临时 goroutine、直连第三方 SDK或第二套流程引擎；
- 不用演示数据或前端本地状态证明功能可用。

## OPEN QUESTIONS → 决策记录（DECISION LOG，2026-11-25）

> **本轮不做商业决策。** 下表 7 项全部为 `待决策`。“建议选项”是 AI 基于仓库证据的初筛建议，**不是已批准的决定**。
> 全仓没有客户名、LOI、签署 PoC 或付款凭证：任何一项都不得升格为 `Verified Demand`（当前 0 条）。
> 决策人填写真实姓名与日期后方可改为 `已决策`；AI 不得代填。

| ID | 问题（原文） | 状态 | 建议选项（未批准） | 证据等级 | 决策人角色 | 所需输入 | 影响模块 | 下一步 |
|:---|:---|:---|:---|:---|:---|:---|:---|:---|
| Q1 | 首个付费客户主要是内部 IT 服务台、运维中心，还是 MSP？ | **待决策** | 先以内部 IT 服务台/运维中心为首发 ICP，MSP 作为第二阶段 | Hypothesis | 商业负责人 | ≥3 家真实客户访谈纪要 | 首页、权限、报表 | 访谈后回填 ICP 文件，不得沿用占位符 |
| Q2 | 首个部署形态是私有化单租户、私有化多租户，还是 SaaS？ | **待决策** | 私有化单租户先行，SaaS 后置 | Hypothesis | 交付 + 架构负责人 | 客户 IT 政策、网络隔离要求 | `env://`、SecretProvider、升级与运维边界 | 在 SOW 中确认部署条款 |
| Q3 | 首个企业消息渠道是否确定为飞书？ | **待决策** | 飞书先行（已有入站→工单闭环代码），企微/钉钉后置 | Observed Problem | 产品负责人 | 客户实际使用的 IM 渠道 | `connector.feishu` / `wecom` / `dingtalk` | 真实租户收发 + 一次死信重放演练后人工签字 |
| Q4 | 商业 MVP 是否要求 SSO/LDAP/组织同步？ | **待决策** | 若首发客户为企业，则列为 EE 候选 P0 | Doc-only | 商业 + 架构负责人 | 客户身份源与目录同步要求 | `identity.oidc`、RBAC、租户创建 | 确认是否需要 LDAP（当前仅有 OIDC） |
| Q5 | 自动化交付首个真实场景：ECS、账号权限、软件安装，还是通用 Webhook？ | **待决策** | 通用 Webhook 先行（覆盖广、成本低），ECS 作行业 PoC | Observed Problem | 产品 + 交付负责人 | 客户已有自动化平台与权限模型 | `provisioning`、`automation_rule`、连接器 | 确认首发场景并写进 PoC SOW |
| Q6 | 开源版与商业版是同一核心加企业插件，还是统一功能、商业支持收费？ | **待决策** | 同一核心 + 企业能力矩阵；不锁死安全底线/租户隔离/基本审计 | Conflicting drafts | 商业负责人 | 交付成本、目标客单价验证 | capability registry、marketplace、打包 | 批准下方 CE/EE/Industry 矩阵后才可写报价 |
| Q7 | 是否按「自检/诊断（引流）」与「治理/编排/承诺（收费）」切分？ | **待决策** | 建议按此切分，但 Upgrade Guard / Doctor / Isolation Proof 需明确归 EE 或 CE 并经客户验证 | Proposal only | 商业 + 架构负责人 | 付费意愿验证 | 代码边界与能力门控 | 与 Q6 一并决策，决定是否需要 edition gate |

> Q3 与 Q5 存在证据冲突：行业分析与路线图倾向飞书先行，但 `POC_PLAYBOOK.md:8` 把 Email-to-Ticket 作为首个 PoC 场景。两者均未获客户确认，不得择一宣称已定。

## 版本边界建议矩阵（CE / EE / Industry）— 全部待批准

**代码现状（必须先看）**：仓库中**不存在** CE/EE/license 门控代码（无 `ITSM_EDITION`、`isEnterprise`、license enforcement）。
后端 28 个能力中 15 GA / 13 Pilot、0 disabled；`GET /api/v1/capabilities` 的 `maturity` / `deploymentReady` /
`readinessEnv` **全部是报告字段**，不拦截任何 action。前端另有静态 `PRODUCT_CAPABILITIES` 7 个 flag（5 个被契约测试当作
禁用白名单，只有 `mspAllocationHistory` 被页面消费）与运行时 `capability-api.ts` 两套并行系统。
因此下表 **Proposed Edition 一律是建议**：当前所有已 built 能力在 CE 默认可用，不得对外宣称“企业版限制已实现”。

| 能力（代码 key） | 代码现状 | 建议归属 | 依据与理由 | 代码门控现状 |
|:---|:---|:---|:---|:---|
| `ticket` / `incident` / `problem` / `change` / `cmdb` / `cmdb.*` / `sla` / `notification` / `project` / `application` / `template` | GA（built） | **CE** | ITIL 核心流程与基本审计是开源可用底线（§3.2/§6.2） | 无 edition gate；全量可用 |
| `marketplace` | GA（built） | **CE** | 目录/版本/连接器与技能交付；插件明确不交付 | 无 edition gate；技能 entitlement 是安装态而非版本态 |
| `serviceRequest` | Pilot | **CE（预览）** | 核心流程但仅 ECS、无自动回滚、无真实开通验收 | 无 edition gate；Pilot 仅报告 |
| `workflow`（BPMN + 审批） | Pilot | **EE 候选** | 跨域签字未完成；高级审批/编排是商业价值点 | 无 edition gate；签名仅报告 |
| `report` | Pilot | **EE 候选** | MSP 聚合与导出审计属于管理治理 | 无 edition gate |
| `knowledge` / `cmdbDiscovery` / `cmdbReconciliation` / `cmdb.certification` | Pilot | **CE（基础）+ EE 候选（高级）** | 基础知识与检索开源；周期认证已支持按租户、类型和重要性生成待办，见[排期规则与验收](../operations/cmdb-certification.md)。真实对账及周期认证仍需租户签字 | 静态 flag `knowledgeAdvancedActions=false` 仅做契约白名单，非真实门控 |
| `ai` | Pilot（`ITSM_AI_READY`） | **EE 候选** | 执行治理、评测与模型验收是治理/承诺范畴 | readinessEnv 报告-only；无 action 门控 |
| `connector.feishu` / `wecom` / `dingtalk` | Pilot（READY env） | **EE 候选（生产验收后）** | 入站→工单闭环已实现但无真实租户验收 | 无 edition gate；`feishu_inbound.mode` 是唯一真实开关（默认 observe_only） |
| `identity.oidc` | Pilot | **EE 候选** | 企业身份集成是 Enterprise 典型能力 | 无 edition gate |
| Agent Runtime / 声明式 ActionFlow / Agent Memory | Missing | **EE 候选（未实现）** | 不应写进可交付承诺 | 无代码 |
| 字段级基线三方合并 / 全量 RLS / K8s HA | Missing / Partial | **EE 候选（未实现）** | 私有化升级与合规治理的交付成本项 | 无代码 / 部分试点 |
| 行业包（物流 / 制造 / 电商 / MSP NOC） | Missing（产品化） | **Industry 候选（未实现）** | 仅有行业分析文档，无行业模板与真实客户 | 无代码 |

**门禁要求**：Q6/Q7 决策前，不得把任何“EE 候选”写成已交付；决策后若要真实分版，必须新增服务端 edition gate 与配套测试，
不能只改文档或用前端隐藏替代授权。

## HANDOFF

该能力合同已经足够支撑 P0 架构评审和实施拆分。下一步不应继续横向新增菜单，而应建立“商业验收旅程”执行计划：先实现可靠 command/outbox 基座，再并行固化事件/变更两条旅程和 CMDB 真实同步，最后以生产 E2E、故障恢复、租户隔离和审计报告作为发布门禁。
