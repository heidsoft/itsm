# AGENTS.md

CloudMesh ITSM 仓库统一研发规范。**优先用模型自身能力完成任务。**

- 已有上下文足以完成的分析、评审、设计、解释和改写，直接作答。无需调用工具、加载技能或委派子任务。
- 仅在缺少必要事实、需要执行操作或验证结果时调用工具。优先使用最小范围的本地证据，复用仍有效的结果。用户明确指定的方法按要求执行。
- 区分代码推断与实际运行结果。不得凭推断声称测试通过、权限生效、已提交或已合并。

## 1. CloudMesh ITSM 架构

- Go/Gin + Ent 是业务规则、授权、流程和审计的事实源。新代码放 `itsm-backend/handlers/<domain>/`，路由在 `router/` 接线。仅跨域逻辑可留在 `service/`，禁止恢复 controller 目录或双实现。
- 前端使用 Next.js App Router、TypeScript、Ant Design v6。路由变更同步 RBAC、API 客户端、Mock、契约测试和文档。
- AI 服务失败须可观测且安全。外部集成经过连接器的生命周期、健康、权限和审计检查，禁止在 handler 中直接调用。

## 2. 工作范围

- 仓库任务先检查工作树、归属及租约，复用同一任务的工作树。独立变更用专用分支，保留他人改动。只读任务无需登记或创建分支。
- 默认直接推理。按问题定位少量相关代码，先查摘要和失败行，必要时展开上下文。相同输入与环境下复用验证结果。长日志存本地，回复只给结论和证据位置。

## 3. 环境

按任务检查依赖，Go 版本见 `itsm-backend/go.mod`。涉及远端状态时实时查询，不把动态状态写入规范。

## 4. 并行写入与认领

并行修改同一文件须先协调归属。可使用 `scripts/parallel/agent-enter.sh` 包装命令，或直接使用下方账本。写入前复用本任务的有效认领，或在仓库根目录按实际路径登记。认领冲突时停止写入冲突路径。共享账本覆盖同一仓库的各工作树，独立克隆间需另行协调。

```bash
python3 scripts/parallel/session-ledger.py enter --id <id> --claim "path/a,path/b"
python3 scripts/parallel/session-ledger.py heartbeat --id <id>  # 仅临近到期时
python3 scripts/parallel/session-ledger.py release --id <id>    # 写入和验证结束后
```

## 5. Worktree 生命周期

PR 合并后按以下条件回收工作树。自动清理遵循相同条件，无法确认安全时保留并记录阻断原因。

- 一会话一 worktree。涉及生成文件（如 `middleware/rbac_precheck_gen.go`）时**必须**独立树。
- 树命名：`/private/tmp/itsm-<topic>` 或仓库内 `.worktrees/<topic>`。
- 回收前必须逐棵确认：无未提交改动、无未推送提交、无独有成果、无活跃租约、
  无运行中进程、无容器依赖。
  **不能仅凭「HEAD 已合并」判定安全** —— squash / cherry-pick / rebase 会改写历史，
  必须用**逐文件内容比对**确认成果已等价进入 main。
- 回收用 `git worktree remove <path>`（先归档再删），随后 `git worktree prune`。
- **禁止**：`git reset --hard` 清他人工作、`git clean -fdx` 批量清理、
  `git worktree remove --force`（除非成果已归档为 patch 并验证可恢复）、
  无差别 `rm -rf`、未经确认删远端分支。
- 本地分支清理前先确认成果已推送或已 `git format-patch` 归档。

---

## 6. 按需参考

契约、前端、数据和命名见 [领域规范](docs/standards/)。交付按需查 [开发命令](docs/dev-commands-reference.md)、[发布说明](docs/changelog/README.md) 和 [文档治理](docs/documentation-governance.md)。

## 7. Ent 与数据库变更约束

- 新 tenant-owned 表通常必须含 `tenant_id`、时间戳、业务状态/所有权字段，以及**匹配真实查询**的索引；业务唯一键默认按 tenant 组合唯一。
- 外键、Ent edge、级联/限制/软删行为必须显式设计，不得依赖 ORM 默认行为猜测数据生命周期。
- 改 `ent/schema` 后**必须**重新生成 Ent 代码并审查 generated diff；**禁止手改 generated 文件**。
  生成产物不得手工编辑；生成器漂移由 `Ent generated code drift` 检查拦截。
- 生产 schema 变更用显式可版本化迁移，**不得依赖服务启动自动建表**。
- 新增唯一约束前必须提供**存量重复检测与修复方案**；只在空库验证通过不算完成。
- 初始化/seed 必须可重复执行、带版本与 checksum；只创建产品模板/基线配置，
  **禁止写入伪造客户业务数据**。
- 初始化 Worker 用 lease/fencing 防并发重复执行；恢复或重试不得重复创建租户基线数据。
- 迁移一律用 SQL 手写；`ent/schema` 只是 DSL 声明，**不得跑 generate 改存量 schema**。

---

## 8. 租户与 IAM 安全红线

- `tenantId` / `userId` / `requester` / `creator` / `actor` 必须来自**认证中间件上下文**；
  禁止信任请求体、查询参数或客户端 Header 中的同名字段。
- 缺租户上下文必须 **fail closed**；禁止默认租户、回退 tenant 1、无租户查询，
  或用全局管理员角色名推断跨租权限。
- tenant scope 必须覆盖 Get/Only/Exist/Count/List/Update/Delete、关联表、聚合统计、
  唯一性检查、后台扫描、导入导出、Raw SQL、缓存 key 与异步消费者。
- 写入关联 ID 前必须验证目标资源**同租户且当前用户有权引用**。
- MSP 场景必须明确 operator tenant / customer tenant / delegated scope；
  跨租系统任务只能使用显式 system context，并记录原因、范围与审计。
- 数据库 RLS 是纵深防御，**不能替代**应用层 tenant predicate；两层都应 fail closed。
- 每个新增租户资源接口至少一个**跨租户拒绝测试**，覆盖真实 Router/Handler 入口。
- 权限判定留在 handler 层：中间件只写主角色进 ctx，service 拿不到 m2m 附加角色。
  注入回调给 service 会静默丢授权。
- 读面收窄必须在 **SQL 层**（`user_id` 谓词），查全量再内存过滤等于数据已越过 DB 边界。

---

## 9. 验证

- 纯文档核对路径、引用及差异。修复缺陷先复现再验证，覆盖生产入口的成功与高风险失败路径。权限测试含跨租拒绝，数据库测试检查事务回滚，异步测试覆盖重试、幂等、死信和 fencing。验证最终业务结果。
- 后端在 `itsm-backend` 下执行 `go test ./handlers/<domain>/ ./internal/layering/`，构建用 `GOFLAGS=-p=1 GOMAXPROCS=2 go build ./...`。PG 守卫精确指定 `-run`，检查 `-v` 输出，跳过即失败。
- 前端在 `itsm-frontend` 下按范围执行 `npm test`、`npm run type-check`、`npm run lint:antd`。
- 交付前检查 `git diff --check`、暂存差异和敏感信息。执行 `bash scripts/docs-gate/run-all.sh`、`bash scripts/static-gates/run-all.sh` 以及 `node scripts/changelog/validate.js --base origin/main`（设置 CHANGIE_BIN）。基线失败须有隔离复现证据。

## 10. 提交与 PR

- 仅在授权范围提交、推送和合并。一提交一主题。运行 `session-ledger.py diff`，显式 `git add <file>`，再执行 `session-ledger.py check --commit` 和 `bash scripts/parallel/gate-at-head.sh`。禁止全量暂存、跳过 hooks、强推和自批。
- 用户可见改动同提交附 `.changes/unreleased/` 分片，不直接改根 CHANGELOG。契约变更更新 API 文档，破坏性变更加升级指南。命令、成熟度或路线图变更同步对应文档。
- main 只经 PR 合并。核对目标分支、冲突和当前提交的所有必需检查，禁止绕过门禁。合并后逐文件验证并按 §5 回收。

## 11. 发布与人工审批边界

- **禁止**创建正式生产 Tag、发布生产镜像、部署未经审批的后端变更。
- 发布走 `changelog-release.yml`（`workflow_dispatch` + `release` environment 人工审批）。
  仓库必须存在名为 `release` 的 environment 才有审批门槛；缺失时审批**形同虚设**。
- 发布权限最小化；重复执行必须幂等；Tag 与 Release Commit 必须一致。
- 人工审批边界：Agent 不得自行宣布验收通过、不得自行 approve、不得强推、不得删远端分支。
- 发布记录、迁移记录、审计证据属长期资产，不得为减少文件数而删除。

---

## 12. 结果与交接

按请求说明结果、验证范围和遗留风险。涉及交接时，在 PR 描述或用户指定的位置记录改动、测试证据、未执行的关键验证及下一步。无需重复抄写到多个位置。

## 13. 工具适配层

各工具配置只引用本文件，保留必要的加载配置。不得复制规范正文或假定本地钩子已生效。
