# 连接池自锁与 Ent 生成路径漂移

> Status: implemented（已在隔离 worktree 落地并验证；PR 交付，未自动合并）
> Scope: `handlers/service_request`、`itsm-backend/scripts/entgen.sh`、`itsm-backend/ent/`（6 个生成文件归一）、`.github/workflows/backend-ci.yml`、`docs/delivery/entc-codegen-runbook.md`、`itsm-frontend/src/app/globals.css`
> Date: 2026-12-02

本轮处理两个 P0，都来自「报告里的线索必须先证伪」这条纪律：一个证实且比报告描述更严重，另一个证实但**根因与报告推测完全不同**（不是生成物过期）。

---

## 一、服务申请重复提交在约束冲突后自锁连接池

### 现象与影响

`MaxOpenConns=1` 时，**串行**重复提交即永久阻塞；`MaxOpenConns=N` 时，N 个并发重复请求同时撞唯一约束即耗尽连接池，同样永久阻塞。没有错误、没有日志、没有超时，请求只是不返回。

生产默认 `database/database.go:325` 是 `SetMaxOpenConns(25)`，所以这不是理论问题：25 个并发重复提交（用户双击、网关超时重发、客户端自动重试）就能让 `service_requests` 创建路径整体挂死，且因为连接被占满，同进程的其他请求也会被拖住。

### 根因

`handlers/service_request/repository_impl.go` 的 `Create`：

```go
tx, err := r.client.Tx(ctx)
defer tx.Rollback()          // 函数返回时才执行
...
savedReq, err := create.Save(ctx)
if err != nil {
    // 注释：回滚当前事务后从事务外回查既有行
    if ent.IsConstraintError(err) && ... {
        existing, lookupErr := r.idempotentLookup(ctx, req)   // ← tx 仍持有连接
```

`idempotentLookup` → `GetByRequestKey` → `r.client.ServiceRequest.Query()`，需要**第二条**连接。

- 池=1：唯一连接被自己的 `tx` 占着 → 回查永远拿不到连接 → 自锁。
- 池=N：N 个请求各占 1 条 `tx` 连接、又各要第 2 条 → 池内 N 条全被占，无空闲 → 自锁。

注释与实现背离是这次缺陷的形态本身：「回滚后回查」写在了注释里，代码里没有回滚。同文件的 `CreateWithWorkflowCommand`（第 286 行起）早就是正确顺序（先 `tx.Rollback()` 再回查），`Create` 只是漏了——所以修复不需要新设计，只需要对齐同文件既有正确实现。

### 修复

约束冲突分支先显式回滚，再从事务外回查；回滚失败带原因返回；查不到既有行时按原错误返回且不再二次回滚（避免 `ErrTxDone` 覆盖真实错误）。

```go
if ent.IsConstraintError(err) && req.RequestKey != nil && *req.RequestKey != "" {
    if rbErr := tx.Rollback(); rbErr != nil {
        return nil, fmt.Errorf("creating service request: %w; rollback: %v", err, rbErr)
    }
    existing, lookupErr := r.idempotentLookup(ctx, req)
    ...
}
```

### 回归测试（真实 PostgreSQL，受控池）

`handlers/service_request/service_request_pool_postgres_test.go`，用 `entsql.Open` 取底层 `*sql.DB` 后 `SetMaxOpenConns` 构造受限池，`ITSM_SR_IDEM_DSN` 未设置则跳过。

| 用例 | 构造 | 修复前 | 修复后 |
|---|---|---|---|
| `TestPostgres_Pool1_DuplicateCreateDoesNotBlockForever` | 池=1，串行重复 `repo.Create` | **10.67s 超时失败**（自锁） | 0.59–0.71s 通过，返回同一 ID，行数=1 |
| `TestPostgres_PoolSaturation_ConcurrentConflictsDoNotExhaustPool` | 池=5，预置已提交行 + 5 个 goroutine 栅栏后同时 `repo.Create` | **30.63s 超时失败**（池耗尽） | 0.65s 通过，5 个全部返回同一 ID，`InUse` 归零 |

**两次假绿的教训**（都发生在写这两个用例的过程中，值得记下来）：

1. 第一版并发用例走 Service 层，20 并发 / 池=5，注回旧代码**仍然 PASS**。原因：`fastPathMissRepo` 只让第一次提交前回查未命中，其余 19 个被快速路径挡掉、根本没走到插入。
2. 第二版改成「全部强制未命中 + 预置行」，仍 PASS。原因：Service 在进事务前还有 `GetUserContext`、`scRepo.Get` 等独立查询，各自占用并释放连接，goroutine 无法同时停在事务里——池里总有空隙。

最终改到仓储层 + 栅栏：预置行已提交，N 个 goroutine 同时 `repo.Create`，全部立刻撞约束、全部持有事务连接、全部需要第二条连接。这才与「池=并发数」的自锁条件严格对齐。

**反向验证**：把 `tx.Rollback()` 挪回回查之后，两条用例精确红在「池=1 永久阻塞」与「池=5 自锁耗尽」，`cp` 逐字恢复。

---

## 二、`make entgen-check` 的 6 文件漂移

### 报告线索与实测

报告称「六个生成文件漂移」，怀疑生成物过期。实测：`make entgen-check` 报 6 个文件，但

```
schemas=142 staged_files=1012 mutation_lines=198208
  M mutation.go
  M runtime.go
  M servicerequest.go
  M servicerequest/where.go
  M servicerequest_create.go
  M servicerequest_update.go
[entgen] 6 file(s) differ
```

把两边的 import 块整体替换为占位符后，**6 个文件全部逐字节相同**；`request_key` 在 `ent/servicerequest.go` 与 `ent/servicerequest/where.go` 中两边各出现 3 / 16 次。即：生成物**没有过期**，差异 100% 在 import 分组。

### 根因：两条生成路径，字节不同

| 路径 | 输出位置 | goimports 能否解析模块路径 | `"time"` 位置 |
|---|---|---|---|
| `make entgen`（`cmd/entgen`） | `.cache/entgen/runs/stage-XXXXXX`（模块外） | 不能 | local 组末尾 |
| stock `entc` CLI / `go generate ./ent`（runbook 方式 A/B/C） | `ent/`（模块内） | 能，按 `local-prefixes: itsm-backend` 分组 | stdlib 组 |

已提交的 `ent/` 基线是**前者**形态——1012 个文件里 853 个都是 `"time"` 在 local 组末尾。#158（`0606faf54`）用后者重生成，产出的 6 个文件带 goimports 分组，从此 `entgen-check` 恒红。

`docs/delivery/entc-codegen-runbook.md` 里正好留着这个绕行入口（「方式 A：预编译 entc 二进制（应急绕行）」），且其验证步骤写的是「schema 未改动时 `git status --porcelain -- itsm-backend/ent | wc -l` 应为 0」——用方式 A 生成后这条必然非 0，容易被当成正常、直接提交，漂移就此固化。

### 为什么 CI 没拦住

`.github/workflows/backend-ci.yml` 的 `entgen-drift` job 只在 `ENTGEN_PATHS` 命中时运行，而该清单**不含** `itsm-backend/ent/**`：

```
'itsm-backend/ent/schema/**'   ← 只有 schema
'itsm-backend/cmd/entgen/**'
'itsm-backend/scripts/entgen.sh'
'itsm-backend/go.mod' 'itsm-backend/go.sum' 'Makefile' 'itsm-backend/ent/generate.go'
```

于是「只重格式化生成文件、不动 schema」的提交永远不触发检查。本次漂移正是这样漏进去的：`git log` 显示 `servicerequest*.go` 最后修改于 #158（改了 schema，job 会跑），而 `mutation.go` 最后修改于 `e22bb4d0e`（learning 五个 schema 批次）——两次提交各自只覆盖一部分文件，中间任何一次「生成后又格式化」都不会被后续检查发现。

### 修复（三处，都不动 schema）

1. **把 6 个文件还原为 `cmd/entgen` 输出**。刻意**不**给管线加 goimports：那会让 853 个文件全部 churn，且引入 goimports 版本这个新漂移源。基线的规范形态就是生成器裸输出。
2. **CI 触发路径补 `itsm-backend/ent/**`**，并在注释里写明为什么（防止后人「优化」掉）。
3. **`--check` 增加 `F`（formatting-only）分类**：去 import 块后相同即标 `F` 并提示「这是生成路径不同，不是 schema 变更，跑 `make entgen` 归一，见 runbook」。仍然 exit 1（漂移就是漂移），但下一个人不会再为此重跑一次 11 分钟生成 + 人工 diff。

### 顺带修掉的锁缺陷

`scripts/entgen.sh` 的同步锁原来是 `mkdir` 目录 + `owner` 文件，释放依赖 `rmdir`。本轮实测：一次正常结束的 `entgen-check` 之后，锁目录留下了**无 owner 文件**的残骸，下一次 `make entgen` 白等 300 秒后失败——一次完整生成（16 分钟）被浪费。根因是 `rmdir ... || true` 把失败吞掉了（该环境禁止目录删除），而陈旧锁回收逻辑只处理「owner 存在且进程已死」，无 owner 的锁永不回收。

改为 `set -o noclobber` 文件锁：创建是原子的（macOS 无 flock），释放只需 `rm -f`，回收按持有者 PID 判活 + 空锁文件 mtime 超过 1 分钟判陈旧。

### 验证

- **确定性**：两次独立生成（间隔 16 分钟、不同 stage 目录、两次运行峰值 RSS 分别 4.05GB / 6.34GB）**1012 个文件逐字节一致**。这直接满足「相同工具链及相同输入条件下，连续两次生成结果完全一致」。
- **闭环**：同步后 `make entgen-check` exit 0（0 file differ）。
- 峰值内存 6.34GB 说明脚本默认 6000MB 预检并非保守过度；16GB 机器开着 Docker 时可用内存常在 5.2GB 左右，需要 `ENTGEN_MIN_FREE_MB` 覆盖——这是本地可复现性的现实约束，已写入 runbook。

---

## 三、本轮未做（明确划界）

- **未建 Codegen Fingerprint**（报告 7 节要求的 Go/Ent/生成器/Schema/依赖哈希清单）。它是防「工具链换了但没人知道」的正解，但属于新增机制，与本轮「修既有缺陷」不是同一件事；本轮先把漂移归零、把触发缺口补上，指纹留作下一轮独立切片。
- **未做 `MaxOpenConns=1/2/5` 的生产配置化**。`database/database.go` 的 25/5/5min 是硬编码，无 env 入口；本轮用测试夹具构造受控池覆盖了 1 与 5 两档，未改生产配置——连接池容量属于容量规划决策，不应在没有压测数据时顺手改。
- **未排查全部 38 处 `client.Tx(ctx)`**。本轮只处理了 `service_request` 这条已证实会自锁的路径；同类「事务内用独立 client」的形态需要用 AST 扫一遍（`tx` 作用域内出现 `r.client.` / `s.client.`）才能覆盖，属独立切片。
- 未 commit、未 push、未部署、未碰生产库。

---

## 四、本轮新发现（未修，留档）

### `make entgen` 会让 `itsm-backend/go.sum` 增行（+101 行），与本轮修复无关

**现象**：在**纯净的 `origin/main` 隔离树**上跑一次 `make entgen`，`itsm-backend/go.sum` 增 101 行；这些新增行**全部只有 `/go.mod` 哈希、没有 `h1:` 模块哈希**（形如 `cel.dev/expr v0.25.2/go.mod h1:...`）。

**取证**：

| 动作 | go.sum 是否变化 |
|---|---|
| `go build -mod=readonly ./...` | 不变 |
| `go build -mod=mod ./...` | 不变 |
| `GOFLAGS=-mod=mod go list ./ent/schema/...` | 不变 |
| `bash itsm-backend/scripts/entgen.sh`（完整生成） | **+101 行** |

**归因**：`entc.Generate` 加载 schema 时会解析依赖模块图，把传递依赖的 `go.mod` 哈希补进 `go.sum`。这是 `entc` 的加载行为，不是 `cmd/entgen` 的写入行为。

**为什么本轮不带上这 101 行**：

1. 它与本轮两个 P0（连接池自锁、生成路径漂移）**无因果关系**——它是 `entc` 加载 schema 的副作用，不是漂移的成因，也不是漂移的修复。
2. 带上它会让「生成路径漂移」这个主题的 diff 里混进 101 行与主题无关的依赖哈希，违反「一个 commit 一个主题」。
3. 它**不会让 CI 变红**：CI 的 `entgen-drift` job 只看 `make entgen-check` 的退出码，不校验 `go.sum` 是否洁净；`dependency-review` 只跑 `go mod verify`（校验已下载模块的完整性，增行不影响）。

**留作下一切片**：正确做法是让 `entc` 加载阶段使用只读模块模式（如 `GOFLAGS=-mod=mod` 配合生成后归一，或在生成前后 `git checkout -- go.sum`），使 `make entgen` 后的工作树除 `ent/` 外完全干净。这需要先确认 `entc` 在 `-mod=readonly` 下能否完成 schema 加载——属于独立切片，未在本轮验证。

