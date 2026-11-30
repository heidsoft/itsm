# CloudMesh 假成功专项审计

审计范围以 ITSM 仓库的生产入口为准。以下为 2026-11-28 首批整改和仍需验证的入口。

## 结果判定

| 阶段 | 允许的结论 | 证据 |
| --- | --- | --- |
| Execution Result | ACCEPTED、RUNNING、FAILED | 请求或命令 ID、执行开始时间、退出码或结构化错误 |
| Business Result | PARTIAL_SUCCESS、SUCCESS、FAILED | 租户、资源 ID、逐项结论、失败原因、批处理计数 |
| State Verification | VERIFIED | 提交后的权威状态回读，逐项断言通过，并能关联运行 ID |

同一操作可同时有执行结果和业务结果。CMDB Worker 已保存批处理结果时，可以确认命令执行，即使导入任务为 `partial_success` 或 `failed`。重投同一已结案命令读取既有结论。Webhook 的 HTTP ACK 使用接入层结论。流程发布、通知发送和工具调用各自需要定义业务状态的权威读源。

## 生产入口与整改

| 范围 | 入口与证据 |
| --- | --- |
| 初始化、Seed、菜单、权限 | `main → RunInitialization → InitializeStorage → Engine.Apply → productionComponentInitializer.Apply` 已在事务内核验基线。平台启动新增 `Engine.Verify`，在提交后重新读取所有组件。失败包含组件和运行编号。只读 CLI `initialize -action verify` 复用同一机制。 |
| CMDB 导入、后台任务、API | `POST /api/v1/cmdb/import → CMDB Handler → ProductionService → CreateImportTask → commandbus → HandleImportCommand`。任务与命令同事务入库。新增行级业务终态，读取旧记录时按行数纠正终态，Worker 回读结果才确认执行。当前回读对象是任务，CI 最终字段一致性尚缺独立回读。 |
| Agent Skill | `POST /api/v1/admin/skills/:code/invoke → Handler.Invoke → Registry.InvokeWithMetrics → CustomSkill.Execute`。缺失、无效执行器返回 `503/5003`，审计分类为 `executor_unavailable`。显式 echo、noop、static 的成功覆盖其声明的执行行为。 |
| Tool Execution | `commandbus → ToolExecutor.HandleCommand → ToolRegistry.Execute` 拒绝缺少任何变更字段的 `update_ticket`，防止只递增版本仍返回业务成功。 |
| 飞书数据同步、Webhook | `Webhook handler → HandleTaskEvent → markTaskDeleted`。无租户内映射时返回 HTTP ACK 和 `ignored`，并据此更新去重记录。映射存在的关闭路径仍按工单和流程事务的实际提交结果返回。 |
| Shell、部署及备份 | `deploy-prod.sh → full_deploy → backup_database / verify_deployment`。dump 与 gzip 均须成功，归档校验后才发布文件。readyz、必需容器及管理员登录均参与成功判定。独立验收检查必需容器存在且健康，API 读探测同时校验 HTTP 和业务码。README 的 Make 入口等待 Compose 健康状态，健康命令传播非 200。 |
| 前端下载 | 工单列表和深度分析的下载提示改为「已发起下载」。HTTP client 的文件路径拒绝 HTTP 200 携带标准 JSON 信封，保留业务错误消息，防止把失败响应保存为文件。 |
| 数据库恢复 | `restore.sh dry-run → pg_restore` 离线读取目录并渲染 schema，失败退出非零；实际恢复及数据一致性仍由灾备演练验证。 |
| GitHub Actions、Docker 构建 | `release.yml` 核验前端 standalone 入口，制品复制失败阻断上传。前端 Dockerfile 已强制检查 `server.js`，并通过必需的 COPY 构造运行镜像。`pg-disaster-recovery.yml` 通过成功执行的 SQL 查询确认演练表缺失。GA TicketType gate 额外检查 JUnit 中有用例且无跳过或失败。后端和前端工作流每个 PR 均触发，确保主分支保护所需的四个检查实际安排执行。 |

## 仍需取证或整改

| 范围 | 观察及验收条件 |
| --- | --- |
| 通知投递 | 连接器已受理，但本地确认未提交时，保留 `sending` 并以 `notification_outcome_unconfirmed` 进入死信；重放不会再次发送。仍需按各供应商对账确认实际到达结果。 |
| 部署回滚 | `deploy-prod.sh` 在验收后记录实际镜像 ID。回滚在变更前核对旧版镜像标签仍指向记录中的 ID，启动后复核后端、Worker、前端镜像及健康与登录。数据库迁移和外部配置另行验收。 |
| 数据同步与 Webhook | 需继续验证飞书其余事件、企微、钉钉及同步批处理的 ACK、下游失败、重复投递和最终资源状态。 |
| Workflow | BPMN 自动部署现在把定时器同步失败映射为 `503/5003`，响应包含已保存的部署标识。设计器发布和 ServiceTask 的副作用仍需逐项注入失败并回查状态。 |
| Tool Execution | 已有持久业务引用测试。需逐个写工具模拟无状态变化，按权威资源及版本验证执行结果。 |
| 其他 API / 前端成功提示 | 需沿真实 mutation 检查 HTTP 与业务码、事务失败、部分成功结果和任务轮询。 |
| 数据库迁移 | 首装入口会传播版本迁移错误。仍需用真实 PostgreSQL 验证中途错误、数据后置条件和存量升级场景。 |
| 必需 CI、Skip 和 Docker 实跑 | 主分支经典保护要求 `Lint`、`Build`、`Test`、`Frontend`。已移除对应 PR 路径过滤，保留 push 路径过滤。需要在应用本批改动的 PR 上取证，包括仅文档变更的 PR。生产 Docker/Compose 验收仍待执行。 |


## 现有远端基线

2026-11-28 通过 GitHub API 读取 `main` 分支的经典保护。必需检查为 `Lint`、`Build`、
`Test`、`Frontend`，且 `strict=false`。在远端提交 `00c79bd7b3` 的 push 上，
后端三项均成功，GA 的 smoke 和 TicketType 全链路步骤均报告成功。
这些记录对应远端基线提交，不能验证本工作树的改动。
[Backend CI 作业](https://github.com/heidsoft/itsm/actions/runs/46130642488) ·
[GA gate 作业](https://github.com/heidsoft/itsm/actions/runs/46130642513)

## 本地证据

- `go test ./internal/initialization -count=1` 通过，覆盖空基线和组件核验失败。
- `make docs-gate` 通过 8 项，`node scripts/check-engineering-contracts.js` 通过 8 项。
- Shell 负向探针覆盖 Docker 零容器及查询失败、HTTP 503 携带 `code:0`、dump 部分输出后失败和归档渲染失败。
- Actions 步骤的本地探针覆盖前端制品缺失、灾备 SQL 查询失败，以及 JUnit 缺失、空报告、跳过和失败用例。
- 下载响应本地探针验证两类 JSON 信封被拒绝且真实 CSV 可以返回，Ant Design API 基线检查通过。

### 2026-11-29 复测

- Go 窄测试覆盖初始化、CMDB 导入 Worker、Skill、飞书回调、空工单更新、通知 Worker 和 BPMN 时间表错误。BPMN 注册路由单测确认 HTTP 503 和业务码 5003 带已保存的部署标识。
- 通知测试注入供应商返回成功后、本地工单通知写入失败。断言投递审计与工单通知的状态更新一同回滚，命令首次进入死信，再处理时供应商调用次数仍为一次。
- Shell 模拟校验回滚目标在启动前和启动后不一致时均退出非零，匹配时才写入当前记录。
- 前端 HTTP 客户端 Jest 40 个用例和 TypeScript 检查通过。
- 文档门禁 C.6 报 Learning 批次的三个棘轮差异。当前提交树已有 71 个 handler 目录、142 个 Ent schema 文件及 2324 行组合根；工作树组合根 2327 行。该批专项未上调对应阈值。
