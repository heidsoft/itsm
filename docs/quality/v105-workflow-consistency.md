# V10.5 六域起流一致性缺陷台账与验收矩阵

基线为 V10.4 验收报告（f6103a902）及复核主干 a329cb185。以 PR #424 区分本缺陷和主台账已占用 QA-0422 的事件服务任务 #422。#426 已更新变更服务任务，#427、#428 分别处理服务请求和工单，均不在这里重复实现。

## P0 · QA-0430 · #424 · OPEN

READ COMMITTED 下，普通查询会看到并发终结事务写入前的版本。原必需 Test 作业 160164280876 未配置 ITSM_V104_CONSISTENCY_DSN，没有六域执行证据。原测试以三秒内未返回推测锁等待，且未校验拒绝原因。

执行契约见 .github/workflows/backend-ci.yml 的 Test 作业与 scripts/ci/v104-consistency.sh。使用独立 itsm_v104_pg 库，精确限定测试、禁用缓存，检查父测试与六域各三个子例及两个实例生命周期子例。缺 DSN、建库或建表失败、用例缺失、任何 SKIP 均失败。普通单测缺 DSN 仍能运行，跳过的集成测试记 BLOCKED。

## 锁依赖矩阵

以下路径相对 itsm-backend。箭头表示同事务中先后取得的行锁或写入，普通读取不算持锁。新实例 INSERT 与锁已有实例不同。不同事务之间不能依赖前一事务的锁。

| 路径 | 顺序及约束 |
|---|---|
| internal/services/workflow_start_command_handler.go:211 Handle | 业务行快速检查（独立语句结束即解锁），随后路由和调用引擎。不能靠快速检查封住竞争窗口 |
| 同文件 :71、:178 terminalBusinessStart / registerTerminalWorkflowStartGuard | 在引擎事务内，按租户和键锁业务行 → 插入新实例 → 按节点创建任务或命令。终结已提交时返回过期错误，Handle :462 消费该错误 |
| repository/ticket/process_guard.go:32 LockTicketProcessTx | 最新已有实例 FOR UPDATE → 工单写入。查无实例不会锁住未来插入的行，挂起时拒绝 |
| internal/services/ticket_workflow_service.go:2513 terminateTicketWorkflowTxWithPolicy | 在调用方事务中重查活动实例和待办 → 实例终止 → 任务取消。审批节点按策略阻断或取消，不等于更新审批决定。多实例时只预锁最新一行并不足够 |
| handlers/service_request/service.go:1331，repository_impl.go:438、:654 | 手工状态写请求版本 CAS，后续清理分开。审批桥接可先推进任务和实例，再写请求 → 审批行。不可假设审批总在业务写入之前 |
| handlers/problem/service.go:723 | CloseProblem 走问题更新和关闭证据校验，未见同事务锁定关联流程 |
| internal/services/incident_service.go:1744 | 事件写入 → 事件记录，未见同事务取消任务 |
| handlers/change/service.go:1236–1507 | 绑定审批路径经桥接完成任务、更新实例及记录决定后写业务状态，纯业务路径使用状态 CAS。审批链读取不等于行锁 |
| internal/services/release_service.go:486、:566 | 发布状态条件写，回滚走专用入口，未见同事务取消任务 |
| internal/services/bpmn_process_executor.go:363、:490、:552 | 修复前先写任务再写实例。修复后先锁同租户实例 → 任务 CAS → 实例变量版本 CAS → 按分支记录审批或继续推进。bpmn_approval_bridge_service.go:375 内置问题作业认领也在写任务前锁实例 |
| internal/services/bpmn_process_lifecycle.go:184，bpmn_task_service.go:690 | 人工终止实例条件写 → 取消未完成任务 → 取消相关命令。任务撤回路径也先写实例再取消任务。正常完成保留 completed |
| internal/services/bpmn_process_executor.go:919，bpmn_service_task_command_handler.go:87–204 | 流程事务内入队，消费时按命令键执行处理器，随后另开事务推进实例。处理器写业务行与推进实例没有共同的回滚边界 |

service/bpmn/notification_handler.go:295 通过 EnqueueTxIdempotent 登记通知。webhook_handler.go:203、:219 传递 Idempotency-Key 并发出 HTTP。命令重试可能重复调用，接收端仍需去重。外部已发生的发送不能通过回滚本地事务撤销。外部服务实际投递与失败重放 NOT_RUN。

## 业务状态与并发验收

| 域 | 起流守卫拒绝的状态 | 本组提交样本 |
|---|---|---|
| ticket | closed, cancelled | closed |
| service_request | delivered, cancelled, rejected | delivered |
| problem | closed | closed |
| incident | closed, cancelled | closed |
| change | rejected, cancelled, closed, completed, rolled_back | closed |
| release | completed, cancelled, rolled_back | completed |

表中是起流拒绝集合，其他状态仍受各域原有流转与重开规则限制。没有将节点名当作业务状态。每域使用独立租户、真实启动引擎与数据库业务写入夹具。

- commit 先持业务写锁，观察起流等待，提交后必须因业务终态拒绝，零实例、零待办。
- rollback 先持业务写锁，观察起流等待，回滚后保留原状态，一个运行实例和一个对应待办。
- start_first 先让守卫锁定业务行，观察业务写入等待，起流提交后业务写入回滚，核对实例和待办。此项不证明起流成功后业务再提交终结的清理能力。

五域终结后已存在实例的清理、审批与任务取消顺序、租约丢失重放和重开仍需独立验收。不能复制工单终止逻辑去覆盖正常完成、取消、拒绝或回滚。

## 隔离 PostgreSQL 17 证据

| 项目 | 判定 | 观测 |
|---|---|---|
| 六域三种顺序 | PASS | 18/18，pg_blocking_pids 观察到 18 次指定会话之间的等待，零 SKIP |
| 反向中和 | PASS | 仅以 Go overlay 移除工单行锁，ticket/commit 因缺少等待边失败 |
| 专用脚本缺 DSN、初始化失败、结果缺失或 SKIP | PASS | 缺 DSN 退出 1，不存在的库报 3D000，脚本自测拒绝缺项和 SKIP。普通 go test 缺 DSN 的集成结果为 BLOCKED |
| 完成任务与人工终止 | PASS | 修复前 terminate_first 复现 40P01。修复后两个方向均观察到等待，失败方返回冲突，最终分别为 terminated/cancelled 与 completed/completed。必需门禁共 20 项 |
| 合并后主干镜像与浏览器 | NOT_RUN | 等待合并后独立复验 |

修复前死锁复现步骤：使用独立工单产生的活动任务，在第一个引擎 TerminateProcess 更新实例后用 Ent mutation hook 暂停。第二个引擎 CompleteTask 写入任务，观察它等待第一连接持有的实例锁，再放行第一个引擎取消任务。PG17 报 deadlock detected，完成任务的变量更新事务回滚，终止成功。本项只验证直接引擎调用，不能推断所有业务域与审批组合均无死锁。
