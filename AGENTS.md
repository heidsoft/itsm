# CloudMesh ITSM · Engineering Harness V3.0

企业开源 AI-Native ITSM，以可恢复、可审计为目标。

- MUST（含禁令与门禁）保护租户、授权、数据一致性和他人工作。
  禁造假、弱化断言、跳测、绕过 CI、泄露凭据/密钥/业务数据及越权生产操作。
- SHOULD（默认）复用架构、组件、测试和脚本，最小改动消除根因；偏离时说明理由。
- MAY（按需）隔离树、Skill、MCP、子任务、独立模型、浏览器、故障注入或变异测试。
  风险级别要求的隔离、审核与验证不可省。

## 1. Kernel First 与架构

优先保障十项内核不变量，按源码接线定位，勿按清单拆包。

- 身份与租户可信，授权限定对象与动作。
- 工单非法转换无副作用，审批仅有效人工节点产生待办，SLA 暂停不重复扣时。
- 事务失败回滚、并发不丢更新，履约可恢复且不重复。
- CMDB 关联有效同租，事件通知重投幂等，审计可还原操作者、对象、动作与结果。

- Go/Gin + Ent 负责业务、权限、流程与审计。由 itsm-backend/router/ 或 Worker 注册点追到写入及副作用。
  新代码归 `handlers/<domain>/`，单域逻辑随改动评估迁入，service/ 只留跨域共享。禁止恢复 controller/ 或双实现。
  分离机制与策略，统一状态转换、接口和错误语义。
- Next.js App Router + TypeScript + Ant Design v6 呈现后端决定。按影响从 schema、领域、租户与 RBAC
  核对到请求/响应、客户端类型、页面入口、表单、状态、错误、刷新与最终操作结果。
  路由变更同步注册、Mock、契约测试和文档。隐藏按钮不能授权，模拟数据不能证明可用。
- AI 超时、失败或低置信度须可观测且安全降级。连接器负责外部调用、配置、生命周期、健康、权限及审计；
  禁止 handler 直连，CLI/Skill 行为不写入核心。

## 2. Native First 与分级

按最高风险选级，向上累加。只读无需认领、建树或提交。交付门禁见 §10。

- T0 文档、注释、无行为变化的配置或代码。检查差异、引用与必要静态项。
- T1 普通功能或缺陷。定位源码和根因，先写行为测试，缺陷按 §9 RED-GREEN，定向回归。
- T2 跨端契约、审批履约、事务、状态机或异步。列影响和不变量，验证生产路径、集成及必要独立审核。
- T3 租户、IAM、迁移、核心事务、并发、核心状态机或执行引擎。独立隔离环境、RED-GREEN、
  检出力复验、真实 PostgreSQL、并发或故障恢复验证、独立代码审核及完整证据。

原生能力 → 已有命令 → 领域指导 → Skill → MCP/委派/外部工具。
能力不足且有收益才升级。简单任务不并发委派，单文件不扫全仓。先验工具可用性，
额度耗尽停止重试，换可用能力；必需审核缺失则阻塞。
L0 本文 → L1 §6 领域规范 → L2 源码/测试/契约 → L3 历史证据 → L4 技能、外部资料或独立分析。
按需读片段，同版本同条件复用可信证据，复杂问题充分推理。
MEMORY.md 只留决策、约束和索引，日志按现有机制归档。

## 3. 环境与资源

按需查依赖（Go 见 itsm-backend/go.mod）。重任务先用 scripts/parallel/resource-guard.sh check，
结合 CPU、内存、Swap、磁盘、Docker 配额及并行构建和测试负载判断。
资源紧张先定向、降并发，复用版本匹配且隔离的缓存和环境。延后非必要全量测试并列明缺口。
禁停他人进程、容器或清共享缓存。

## 4. 并行写入与认领

写前核对当前主干 SHA、开放 PR、工作树、未提交差异、活跃认领与 QA 归属。主干推进按影响同步复验。
同缺陷不重复开发。新编号按[隔离守卫](docs/engineering/multi-agent-isolation-guards.md)分配，并核对 PR。
一会话一工作区，独占可复用；并行写入有风险或涉及生成文件必须独立树和分支。独立克隆需协调共享账本。
在仓库根复用有效认领或设置唯一 ID 和逗号分隔的实际路径 FILES。

```bash
ledger=scripts/parallel/session-ledger.py
python3 "$ledger" status
python3 "$ledger" enter --id "$ID" --claim "$FILES"
```

临近到期用 heartbeat --id "$ID"。冲突即停写重叠路径，协调分工，不抢占或释放他人租约。
共享台账冲突先单存证据，解除后回填。写入及验证结束仅 release --id "$ID" 自己的认领。
禁止共享 stash pop，恢复按登记的 owner 和 SHA。不得覆盖他人 WIP。

## 5. Worktree 生命周期

树放 `/private/tmp/itsm-<topic>` 或 `.worktrees/<topic>`。仅清理自己资源。合并后逐文件确认成果、依赖与归档，按[回收清单](docs/standards/engineering-gates.md#回收工作树)执行。不确定则保留。

## 6. 按需参考

[领域规范](docs/standards/)含 API、TypeScript、数据与命名；[开发命令](docs/dev-commands-reference.md)、
[发布说明](docs/changelog/README.md)、[文档治理](docs/documentation-governance.md)、
[缺陷台账](docs/quality/defect-backlog.md)与[覆盖矩阵](docs/quality/test-coverage-matrix.md)。

## 7. Ent 与数据库

按[数据库清单](docs/standards/engineering-gates.md#数据库变更)设计租户键、索引、关联与初始化。
改 schema 必须再生成并审查 Ent 代码，禁手改产物。存量库只用版本化手写 SQL，禁启动自动建表。

## 8. 租户与 IAM

身份、租户、请求人、创建人和操作者取认证中间件上下文，禁止信任客户端同名字段、默认租户或按角色名跨租。
按[授权清单](docs/standards/engineering-gates.md#授权检查)在 Handler 校验完整角色和引用权限，SQL 限定租户与用户。
跨租任务显式授权并审计。新增租户接口必测跨租拒绝。

## 9. RED-GREEN 守卫与验收

所有可复现业务缺陷执行 A–G。证据脱敏留存，明确区分推断与实测。

- A. 记录 main SHA、QA、契约、不变量、模块与真实生产路径。
- B. 修复前须因目标业务断言失败，留命令、输出、退出码与原因。环境错误无效，无 RED 说明原因和替代验证，不得关闭。
- C. 定位首次偏离契约的根因。
- D. 最小修复，同用例、数据、断言转绿。
- E. P0、关键不变量、复杂一致性与 T3 必做原版 RED → 修复 GREEN → 隔离中和 RED → 恢复 GREEN。
- F. 回归真实入口成功与高风险失败路径，核对外部结果，跨端补 API 或浏览器闭环。
   事务、行锁、约束、并发及持久化须真实 PostgreSQL，精确匹配、零跳过。
- G. 永久保留守卫与自测，追溯至提交、PR、CI 与验收。

具体判据、生产入口断言与命令按[验证清单](docs/standards/engineering-gates.md#缺陷验证)执行。

## 10. Git、PR 与 CI

按授权提交、推送和合并。一提交一主题。审查差异、证据与台账，排除噪声及敏感信息。
按[提交清单](docs/standards/engineering-gates.md#提交门禁)同提交同步分片与文档，账本 diff → 显式暂存 → check --commit → 提交守卫与各门禁。禁止全量暂存、跳钩子和强推。

逐项确认结果和暂存文件归属，失败即处理。HEAD 对比只作归因。PR 写问题、根因、方案、影响、适用的红绿及回归证据、
未验证项、兼容和回滚风险。main 仅经 PR，核对目标、无冲突与当前 head 全部必需检查，禁止绕过保护或自行批准。

## 11. 发布与人工审批

禁止自行建生产 Tag、发生产镜像或部署未经审批的后端。规范不授予自动合并或部署权。
发布经 changelog-release.yml 手动触发，核实 release 环境及人工审批规则生效，最小权限、重复执行幂等、Tag 对齐发布提交。
不得代替用户验收、删除远端分支或删除发布、迁移与审计记录。

## 12. 状态与交接

沿用原台账，历史不改写。疑似 DISCOVERED、确认 CONFIRMED、有效复现 REPRODUCED、代码修复 FIXED、
相应验证 VERIFIED、合入 MERGED、完整关闭验收 CLOSED_VERIFIED、目标环境部署确认 DEPLOYED。
合入不代表部署，CI 不代替验收。阻塞标 BLOCKED 并写原因。
逐项区分 PASS、FAIL、SKIPPED、NOT_RUN、BLOCKED。证据在 PR 或指定位置留一份，交接引用。

## 13. 工具适配

适配层只引用本文并保留加载配置。嵌套指导只补本域约束，不放宽门禁。核实钩子生效。
