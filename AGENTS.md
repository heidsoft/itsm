# AGENTS.md

CloudMesh ITSM 仓库级**统一研发规范入口**。所有 AI 编码助手、自动化 Agent 与人工开发者
都以此文件为唯一规范源；各工具只维护**必要适配层**（见 §13），不得复制本文件的规范正文。

本文件只承载**长期有效的硬约束**。实时研发状态（Open PR、当前 main SHA、在途任务、
门禁红绿）属于运行时事实，一律现查现用，不得写入本文件。

---

## 1. 项目定位与真实架构

面向中国市场的企业级开源 AI-Native ITSM 平台。长期对标 ServiceNow 的流程能力，
但私有化部署更轻、本地企业集成更深、扩展性更开放。

- **itsm-backend** — Go/Gin + Ent。领域规则、权限、流程执行、租户隔离、审计日志、
  集成契约的**唯一事实源**。
- **itsm-frontend** — Next.js App Router + TypeScript + Ant Design v6。操作者/管理员/
  用户体验层，不得复制后端业务规则。
- **itsm-ai-service** — Python AI 辅助与检索服务，必须可观测且失败安全。
- **itsm-agent / itsm-skill / itsm-cli** — 面向未来的扩展面。属于连接器/Skill/CLI 的行为
  不要硬编码进核心应用。
- **connector marketplace** — 集成必须走生命周期、健康检查、配置、权限、审计边界，
  禁止在 handler 里裸调 HTTP。

### 后端目录

- `handlers/<domain>/` — **唯一的目标架构**。每个域自有 `handler.go` / `service.go` /
  `repository.go` + `repository_impl.go` / `entity.go`。域清单由文件系统决定
  （`ls itsm-backend/handlers/`），不要在文档里手写清单。域包必须被 `router/` 接线，
  由 `scripts/docs-gate/check-product-drift.sh`（C.6.2 / C.6.3）强制。
- `service/` — 仍被各域消费的共享业务逻辑。属于单域的逻辑随改动迁进对应
  `handlers/<domain>/service.go`。**不得在 `service/` 新增无明确归属的业务逻辑。**
- `controller/` — **已于 `48eae74a` 删除**。不得在该目录名下创建任何文件。
- `ent/schema/`、`middleware/`、`dto/`、`cache/`、`router/`、`internal/` — 见
  [docs/architecture/](./docs/architecture/)。

### 分层不变量

1. 新代码进 `handlers/<domain>/`；不存在该域包就新建一个。
2. 域规则归域所有；`service/` 只放真正跨域共享的逻辑，并写明归属。
3. **禁止双实现** —— 同一用例不得同时存在于两个域包，或 `service/` 与某域 handler。
4. 迁移是机会性的：改动 `service/` 里的非琐碎业务逻辑时，同批评估用 `git mv` 迁进域包。
5. 改路由必须同步 `router/`、权限/RBAC 注册、前端 API client、Mock、契约测试与文档。
   隐藏菜单不等于后端授权。

### 前端目录

`src/app/`（App Router）、`src/components/`（按业务域组织）、`src/lib/`（`api/`、
`hooks/`、`services/`、`store/`、`utils/`）、`src/hooks/`、`src/types/`。

---

## 2. 统一研发启动协议（13 步）

新会话**不得默认创建新任务或新 Worktree**。按序执行：

1. 读取本文件与目标领域细则（§6 索引）。
2. **环境预检**：`git --version`、`gh auth status`、`go version`、`node -v`、
   `docker info`、`df -h`。
3. **取最新状态**：`git fetch origin --prune`；`git rev-parse origin/main`；
   `gh pr list --state open`；`git worktree list`；
   `git status --porcelain --untracked-files=all`。不得沿用任何旧报告里的 SHA / PR 列表。
4. **恢复已有任务**：查 `.workbuddy/parallel/sessions/`，确认自己是否已有会话；
   有则续做，不新建。
5. **检查共享认领与租约**（§4）。
6. **优先复用 Worktree**：能用现成树就不新建。
7. 加载相关领域规范与 Skill（§6、§10）。
8. 实施改动。
9. 执行质量门禁（§9）。
10. 提交并交付 PR（§10）。
11. 保存任务状态与测试证据（§12 交接）。
12. **释放租约**：`session-ledger.py release --id <id>`。
13. **安全回收**已完成任务的 Worktree 与运行资源（§5）。

---

## 3. 环境预检

```bash
git --version && gh auth status && go version && node -v && docker info >/dev/null && df -h /
```

- Go 版本唯一真相源 = `itsm-backend/go.mod` 的 `go` 指令（引用点 3 处：两个 Dockerfile + README）。
- 本机 `go build ./...` 需 `GOFLAGS=-p=1 GOMAXPROCS=2`，否则可能 exit 137。
- macOS **没有** `timeout` 命令；需要超时用后台任务 + 读取其输出。
- `gh` / `git` 外网优先直连：`env -u HTTPS_PROXY -u HTTP_PROXY -u https_proxy -u http_proxy -u ALL_PROXY`。

---

## 4. 任务恢复与认领

多 Agent 共用同一仓库时，认领状态必须是**跨 worktree 共享**的。

```bash
# 登记身份 + 认领文件（冲突即拒绝进入）
python3 scripts/parallel/session-ledger.py enter --id <date-topic-n> --claim "path/a,path/b"

# 统一入口（Codex/WorkBuddy 等无 Hook 工具共用；enter 失败即拒绝执行）
scripts/parallel/agent-enter.sh --id <id> --claim <files> -- <command>

# 续租 / 释放
python3 scripts/parallel/session-ledger.py heartbeat --id <id>
python3 scripts/parallel/session-ledger.py release --id <id>
```

- 账本与锁统一解析到**主工作树**（`git rev-parse --git-common-dir`），任何 worktree 里
  读写同一份认领状态。**禁止手工复制 Ledger 文件**作为长期方案。
- 认领互斥用 `fcntl.flock`（内核级，持有者崩溃自动释放）+ `O_EXCL`（首次创建标记）；
  实现见 `scripts/parallel/claims.py`。
- **边界**：同仓库的多个 worktree 共享认领；**跨机器或独立 clone 各有一套账本**，
  无法互斥。跨机协作需靠 PR 状态而非本地账本。
- 认领路径必须规范化；目录认领与其中的文件认领**互为冲突**。
- 租约 4 小时，`heartbeat` 续租，过期可被他人 `--force-reclaim` 接管。
- 强制入口：Claude Code 用 `.claude/settings.json` 的 `PreToolUse` hook
  （`scripts/parallel/hooks/pretooluse_claim.py`；`ITSM_CLAIM_HOOK_STRICT=1` 时阻断
  未认领文件的修改）；其他工具用 `agent-enter.sh`。
- **不得声称**某工具已具备强制 Hook / 强制认领，除非实际验证过其执行入口。

---

## 5. Worktree 生命周期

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

## 6. 领域规范索引（按需加载）

| 主题 | 位置 |
|:--|:--|
| API 契约与响应格式 | [docs/standards/api-contract.md](./docs/standards/api-contract.md) |
| TypeScript / Ant Design v6 | [docs/standards/typescript.md](./docs/standards/typescript.md) |
| 数据结构与字段命名 | [docs/standards/data-conventions.md](./docs/standards/data-conventions.md) |
| 文件命名 | [docs/standards/file-naming.md](./docs/standards/file-naming.md) |
| 文档治理与事实源层级 | [docs/documentation-governance.md](./docs/documentation-governance.md) |
| 发布说明（Changie 分片） | [docs/changelog/README.md](./docs/changelog/README.md) |
| API 参考 | [docs/api-reference.md](./docs/api-reference.md) |
| 开发命令速查 | [docs/dev-commands-reference.md](./docs/dev-commands-reference.md) |
| 代码评审指南 | [docs/code-review-guide.md](./docs/code-review-guide.md) |
| 架构决策与设计 | [docs/architecture/](./docs/architecture/)、[docs/engineering/](./docs/engineering/) |
| 缺陷台账 / 测试矩阵 | [docs/quality/defect-backlog.md](./docs/quality/defect-backlog.md)、[docs/quality/test-coverage-matrix.md](./docs/quality/test-coverage-matrix.md) |
| 产品成熟度与路线 | [README.md](./README.md) 成熟度表、[ROADMAP.md](./ROADMAP.md) |

---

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

## 9. 编译、测试与验收标准

### 命令

```bash
# 后端
cd itsm-backend && GOFLAGS=-p=1 GOMAXPROCS=2 go build ./...
cd itsm-backend && go test ./handlers/<domain>/ ./internal/layering/

# 前端
cd itsm-frontend && npm run type-check && npm run lint:antd
cd itsm-frontend && npm test

# 质量门禁
bash scripts/parallel/gate-at-head.sh
bash scripts/docs-gate/run-all.sh
bash scripts/static-gates/run-all.sh
node scripts/changelog/validate.js --base origin/main   # 需 CHANGIE_BIN
```

### 判定标准

- 测试必须覆盖**真实生产 Router/Handler/Worker 入口**；只测未接线 helper、mock service
  或复制出的逻辑不能证明功能可用。
- 先定义不变量，再覆盖成功路径与**最高风险失败路径**；租户、权限、事务、并发、幂等、
  状态机变更不得只有 happy path。
- Bug 修复必须添加**修复前失败、修复后通过**的回归测试。
- Handler 契约测试断言 HTTP status、业务 code、camelCase DTO 与敏感字段缺失。
- 数据库相关测试验证 rollback 与 tenant scope；异步副作用验证 duplicate / retry /
  dead-letter / fencing。
- 测试数据显式区分 tenant A/B、actor、资源归属与权限。
- **先跑最窄相关测试与静态检查**，再跑领域/全量套件。
- 全量套件有存量失败时，报告准确命令、失败测试与「为何与本次改动无关」的证据，
  同时证明窄测试通过；**禁止声称「全部通过」**。
- 完成前必须 `git diff --check` 并审查最终 diff：无 generated 噪声、调试代码、
  临时 allowlist、密钥、无关用户文件。
- 验收 = 「该做的事真的发生了」（external fact），不是 CI 变绿。
- 「反向验证没红」≠「没缺陷」：先确认靶子覆盖该行为；中和必须保持可编译。
- 「守卫存在」≠「守卫生效」：守卫必须有自测覆盖，否则是假绿许可。
- 零静默跳过：接 PG 的守卫必须统计 `-v` 输出的 `--- SKIP:`，任一次即 `::error::`，
  且统计必须带 `-run` 精确限定。

---

## 10. Git、PR 与 CI 流程

### 提交

- 一 commit 一主题。
- 提交前：`session-ledger.py diff` → `session-ledger.py check --commit` →
  **显式** `git add <file>`（**禁 `git add -A`**）→ `gate-at-head.sh`。
- `git commit` hooks 必须通过，**禁止 `--no-verify`**。
- 暂存区必查敏感信息：`AdminProd` / `RlsAdmin` / 私钥 / `ghp_` 令牌 / 明文密码。
- 提交信息中**禁止写「未触碰 X / not touching X」** —— 并行会话随时可能改动 X，
  该声明在提交时就可能为假。这类排除只写进 session ledger note 或当日日志。

### CHANGELOG

普通 PR **不得**直接改根 `CHANGELOG.md`。改用 Changie 分片：

```bash
export CHANGIE_BIN="$(bash scripts/changelog/install-changie.sh)"
node scripts/changelog/new.js --kind <Kind> --domain <domain> \
  --body "<用户可见描述>" [--qa QA-xxxx] [--pr "#123"] [--breaking --upgrade "..."]
```

门禁 C.9 fail-closed 校验格式、必填字段、重复检测、缺分片、直接改 CHANGELOG、
历史保护与生成确定性。

### PR

- 必须经 PR 合并到 main。
- **禁止 `--admin` 绕过门禁**；禁止自批自己的 PR（GitHub 硬性拒绝）。
- 分支保护现状：`required_approving_review_count = 0`、`enforce_admins = true`、
  禁 force-push、禁删除 main、required checks = `Lint` / `Build` / `Test` / `Frontend`。
- 合并前必须确认 PR 的 `baseRefName` 是 `main`，且 required checks 在**当前 head SHA** 上全绿。
- `mergeable=CONFLICTING` 时 CI 绿不算数（跑的是过期基线）。判定顺序：
  mergeable → 解冲突 → 再看 CI。`mergeable=UNKNOWN` 先疑「已合并 / 后台重算」。
- squash merge 后，用**逐文件内容比对**验证成果确已进入 main，不要只信 `mergeable`。
- 判定 CI 结论一律回 `gh api runs/<id>` + `runs/<id>/jobs`；`gh pr checks --watch` 在弱网下
  会假失败。

### 文档同步

代码 → 文档是**同 commit 义务**，不是下个 PR 的事：

| 变更 | 同步目标 |
|:--|:--|
| 用户可见修复/能力 | `.changes/unreleased/<ID>.yaml` 分片 |
| API 契约变更 | 分片 + `docs/api-reference.md`（破坏性则加 `UPGRADE.md`） |
| 域成熟度变更 | `README.md` 成熟度表 + `docs/product/` |
| make 目标 / 开发命令 | `README.md`（+ `README.en.md`） |
| 路线图状态变更 | `ROADMAP.md` + 刷新 `Last synced` |

---

## 11. 发布与人工审批边界

- **禁止**创建正式生产 Tag、发布生产镜像、部署未经审批的后端变更。
- 发布走 `changelog-release.yml`（`workflow_dispatch` + `release` environment 人工审批）。
  仓库必须存在名为 `release` 的 environment 才有审批门槛；缺失时审批**形同虚设**。
- 发布权限最小化；重复执行必须幂等；Tag 与 Release Commit 必须一致。
- 人工审批边界：Agent 不得自行宣布验收通过、不得自行 approve、不得强推、不得删远端分支。
- 发布记录、迁移记录、审计证据属长期资产，不得为减少文件数而删除。

---

## 12. 任务完成定义与交接

一个任务**完成**需同时满足：

1. 代码/文档已提交，PR 已创建；
2. required checks 在当前 head 上全绿；
3. 窄范围测试通过，并附真实执行命令与输出；
4. 质量门禁（`gate-at-head.sh` / `docs-gate` / `static-gates`）通过，或已记录基线既有失败
   及其隔离树证据；
5. 认领已释放（`session-ledger.py release`）；
6. 交接记录已写入，含：**目标 / 改动范围 / 变更文件 / 测试证据 / 未执行的测试 /
   遗留问题 / 下一步具体操作**。

**未执行的测试必须显式记为 NOT_RUN**，不得留白 —— 留白会让接手者误以为已覆盖。

交接记录写入当日日志（`.workbuddy/memory/YYYY-MM-DD.md`，append-only）与 PR 描述，
两者保持一致。

---

## 13. 工具适配层

| 工具 | 规范加载方式 | 强制认领入口 |
|:--|:--|:--|
| Codex | `AGENTS.md` | `scripts/parallel/agent-enter.sh` |
| Claude Code | `CLAUDE.md` → 引用 `AGENTS.md` | `.claude/settings.json` 的 `PreToolUse` hook |
| WorkBuddy | `AGENTS.md`（本 IDE 注入） | `scripts/parallel/agent-enter.sh` |
| Cursor / OpenCode / Qoder / Trae | 各自配置引用 `AGENTS.md` | 启动时显式调用 `agent-enter.sh` |

各工具**只维护必要适配层**，不复制完整规范正文。无法自动加载统一规范的工具，
在启动指令中写明「先读 AGENTS.md，再执行 agent-enter.sh」。
