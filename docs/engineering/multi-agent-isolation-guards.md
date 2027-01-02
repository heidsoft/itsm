# 多 Agent 并行研发环境隔离守卫（K1.4 P0-C）

- 状态：已落地（守卫脚本 + 本设计文档）
- 范围：`scripts/parallel/` 五件套，复用现有 session-ledger，不引入重量级基础设施
- 背景：K1.3 期间实测到的三类共享状态污染——`git stash pop` 误弹其他会话的
  incident WIP、外来测试文件被集成分支误纳入提交导致 CI gofumpt 漂移、
  QA-0506/QA-0507 编号被 SLA 线与审批内核线并行占用。

## 1. Worktree Ownership

**规则**：每个 Agent 必须有唯一 `session_id`、认领路径与独立 worktree/分支；
写入前验证当前工作目录与认领一致；禁止操作其他会话的工作树。

**落点**：`scripts/parallel/session-ledger.py enter --claim` 已承载认领事实。
新增 `scripts/parallel/commit-guard.sh --session <id> --worktree <path>` 在提交前
校验 `git rev-parse --show-toplevel` 与登记的 worktree 一致。

**判据**：脚本对账本中不存在的会话、路径不匹配的工作树直接失败关闭。

## 2. Stash Isolation

**规则**：
1. 共享仓库默认禁止 `git stash pop`（pop 会消耗队列位置，`stash@{0}` 归属随
   其他会话的操作漂移）。
2. 优先独立 WIP commit 或 `git format-patch` 归档的归属明确补丁文件。
3. 确需 stash：`git stash create` + `git stash store -m` 拿到唯一对象 SHA，
   用 `scripts/parallel/stash-registry.py register <sha> --owner <id> --note <用途>`
   登记；恢复时 `stash-registry.py apply <sha> --owner <id>` 校验归属后按 SHA
   apply，禁止通过 `stash@{0}` 判断归属。
4. `stash-registry.py list / gc` 维护登记与失效清理。

**判据**：apply 未登记对象、owner 不一致、对象已 drop 都会被拒绝。

## 3. Commit Guard

**规则**：提交前（替代裸 `git commit` 直跑 hooks）执行
`scripts/parallel/commit-guard.sh --session <id>`：

| 检查 | 失败关闭条件 |
|:--|:--|
| 暂存 ⊆ 认领 | 暂存文件不在 session-ledger 认领范围内 |
| 冲突标记 | 暂存内容含 `<<<<<<<` / `=======` / `>>>>>>>` |
| `git diff --check` | 空白错误或冲突残留 |
| gofumpt | 暂存 `.go` 文件漂移（gofumpt 不可用时直接失败，不静默跳过） |
| 空暂存区 | 提示显式 `git add`（禁 `git add -A` / `git add .`） |

**判据**：任何一项不过退出码非 0；hooks（commitlint 等）仍由 `git commit` 正常执行，不得跳过。

## 4. Resource Guard

**规则**：重型构建/测试前跑 `scripts/parallel/resource-guard.sh check`
（判据沿用 2026-12-24 实测基线：swap >30% 或物理空闲 <1GB 即换页抖动）；
资源紧张时串行构建（`GOFLAGS=-p=1`）、必要时 `wait` 模式轮询等待收敛。
**禁止在其他会话编译期间清理共享构建缓存**（go-build/npm/Docker cache）。

## 5. QA ID Allocator

**规则**：缺陷编号由 `scripts/parallel/qa-id-allocator.py allocate` 原子分配
（registry 文件 flock，双源校验台账 `## QA-XXXX` 标题），分配即登记 owner 与
摘要；手工登记既有编号用 `register`；发现重复时保留历史追溯、不覆盖其他
缺陷记录；`verify` 校验台账无重复标题、registry 无多 owner 冲突。

**已处理的实证冲突**（K1.4 前置检查发现）：
- QA-0506：审批内核线（K1.2 台账治理条目）vs PR #547 标题（事件取消 SLA 收口）
  → SLA 线合并前改号。
- QA-0507：PR #543（前端优先级，台账已落）vs PR #549 标题（三域 SLA 通知）
  → SLA 线合并前改号。
- QA-0508：K1.3 原占用已改号 QA-0515 腾位，PR #550 可用。

## 6. AGENTS.md 集成补丁（待协调落地）

AGENTS.md 当前正被其他会话大规模重写（工作树 -879/+210 行），本节内容在其
重写落地后由拥有 AGENTS.md 认领的会话合入 §4/§10 相应位置：

- §4 并行写入：追加 Stash Isolation 三条规则与 `stash-registry.py` 用法。
- §10 提交：`gate-at-head.sh` 前追加 `commit-guard.sh --session <id>`；
  QA 编号分配必须走 `qa-id-allocator.py allocate`，禁止自选编号。
- §9 验证：重型构建前 `resource-guard.sh check`。
