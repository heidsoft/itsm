# 工程验证与交付操作

由仓库研发规范维护者随门禁变更同步。适用范围见[根规范](../../AGENTS.md) §2。
提交命令从根目录执行。先按根规范 §4 设置 ID、ledger 和 FILES。

## 回收工作树

合并后逐文件核对 main 等价内容（含 squash），确认无脏文件、未推送或独有成果、活跃租约、进程和容器依赖。
先归档，再 git worktree remove 指定树并 prune。不确定则保留。删本地分支前确认已推送或补丁可恢复。
禁止强删工作树、破坏性 reset、批量 clean 或无差别删除。

## 数据库变更

租户表含 tenant_id、时间戳、业务状态/归属、查询索引和租户组合唯一键。显式设计外键、edge 与删除语义。
新增唯一约束先查重并提供修复方案，验证存量数据。
seed 仅写产品基线，带版本和 checksum，可重入。初始化 Worker 用 lease/fencing 防重复。

## 授权检查

Handler 核对完整角色含附加角色，不将仅有主角色的上下文当作完整授权。
SQL 约束租户及可见用户，禁止查全再过滤。覆盖增删改查、关联、聚合、查重、导入导出、裸 SQL、
缓存键、后台扫描和消费者。RLS 不能替代应用谓词，两层缺上下文都拒绝。
引用前验证同租且有权。MSP 区分操作租户、客户租户和委托范围。跨租任务须显式系统上下文，审计原因与范围。
新增租户接口逐个走真实 Router/Handler 验证跨租拒绝。

## 缺陷验证

按根规范 §9 依次执行，以下是判定细则。

- RED 排除编译、依赖、环境、数据库不可用、超时及无关断言失败。
- 区分展示、契约、状态机、持久化、并发事务、租户权限及异步执行，禁止改正确预期。
- 检出力复验可回放旧版或做可编译中和/定向变异，须同一业务断言失败。临时变异不得提交或影响其他树。
  低风险缺陷红绿充分时无需中和。
- 覆盖 Router/Handler/Worker，仅测 helper 或 mock 不足。HTTP 断言状态码、业务码、camelCase DTO 和敏感字段缺失。区分租户 A/B、角色、归属。异步测重复、重试、死信与 fencing。
- PostgreSQL 验证回滚与租户范围。精确 -run，-count=1 -v，
核对目标确实运行、退出码及 --- SKIP: 计数，零匹配或任一跳过即报 ::error:: 并失败。

先窄后宽。后端目录运行 `go test ./handlers/<domain>/ ./internal/layering/`，构建用 `GOFLAGS=-p=1 GOMAXPROCS=2 go build ./...`。
前端目录按范围运行 npm test、npm run type-check、npm run lint:antd。基线失败给出隔离复现及窄测结果。

## 提交门禁

用户可见变化同提交附 .changes/unreleased/ 分片，不改根 CHANGELOG.md。契约同步 docs/api-reference.md，
破坏性变化加 UPGRADE.md。命令同步双语 README，成熟度同步 README 与 docs/product/，路线更新 ROADMAP.md 及同步日期。

提交前沿用根规范 §4 变量，替换实际路径。禁在提交信息声称未改其他文件。

```bash
python3 "$ledger" diff --id "$ID"
git diff --check
git add -- path/a path/b
git diff --cached --check
git diff --cached
python3 "$ledger" check --id "$ID" --commit
bash scripts/parallel/commit-guard.sh --session "$ID" --worktree "$PWD"
bash scripts/parallel/gate-at-head.sh
bash scripts/docs-gate/run-all.sh
bash scripts/static-gates/run-all.sh
node scripts/changelog/validate.js --base origin/main  # 设置 CHANGIE_BIN
```
