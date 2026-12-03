# 事务作用域内的连接归属：缺陷类别、静态判据与全仓清查

- 日期：2026-12-03
- 范围：CloudMesh Hardening 第 5 轮
- 关联：`CHANGELOG.md [Unreleased]`「连接池自锁·全仓清查」；第 4 轮 `docs/engineering/entgen-drift-and-pool-selflock-design.md`

## 1. 为什么这是一个「类别」而不是三个 bug

第 4 轮在 `handlers/service_request/repository_impl.go` 的 `Create` 里发现：唯一约束冲突后、事务尚未回滚，就用走 `r.client` 的回查再要一条连接。当时的结论是「池=1 时串行重复提交永久阻塞」。

这类缺陷的形状是固定的：

> **在一个已开启事务的函数里，出现一个不经过该事务句柄的数据库往返。**

后果分两档：

| 池配置 | 现象 |
|---|---|
| `MaxOpenConns=1` | 只要走到该路径就**永久阻塞**：没有超时、没有错误、没有日志，只有挂住 |
| `MaxOpenConns=N` | N 个并发请求各自占 1 条事务连接，又各自再要 1 条 → 池被自己耗死；请求量越大越难恢复 |

它不会被压测以外的测试发现：单测的 SQLite 默认连接池足够大，mock 仓储根本不碰连接。所以必须用**静态判据**扫全仓，而不是等它再次出现在生产。

## 2. 两条静态判据

### 判据 A：同句柄（可以直接用 AST 判定）

在函数 `f` 内，若存在 `x, err := R.Tx(ctx)`，则在 `R.Commit()` / `R.Rollback()`（非 `defer`）之前出现的任何 `R.<Selector>` 都是可疑的。

判定要点：

1. **终止点取「开启之后最早的一次」**，不是最晚。取最晚会把前面已经回滚的分支当成不存在，产生大量误报（`email_intake.Ingest` 就是这种：唯一约束冲突分支先 `tx.Rollback()` 再回查，是正确写法）。
2. **必须覆盖四种终止写法**：`tx.Commit()` 语句、`if err := tx.Commit(); err != nil`（在 `IfStmt.Init` 里）、`_ = tx.Rollback()`（在 `AssignStmt` 里）、`return tx.Commit()`（在 `ReturnStmt` 里）。只认第一种会漏掉绝大多数正确写法。
3. **按 `switch` 分支隔离**：一个函数里多个 `case` 各开各的事务时，用「函数内第一个 Tx」当基准会把后一个分支的读误判成事务内。`sla_monitor_service.PauseSLA` 就是这样：ticket 分支的事务在 1108 行、incident 分支的读在 1153 行、incident 自己的事务在 1158 行——用「最早终止点」后自然消失。
4. 排除非往返方法（如 `driver.Dialect()`）。

### 判据 B：跨句柄（只能用启发式）

事务里调用**另一个** receiver 的方法，而该方法内部用自己的 client 取连接。这类无法用纯语法判定，需要类型信息。可用的近似：

1. 建方法表：`(包, 方法名) → {收 ctx?, 收 *ent.Tx?, 收 *ent.Client?, 方法体是否触碰 DB?}`。
2. 「触碰 DB」= 方法体内出现 `a.b.Verb(...)`，`Verb ∈ {Query,Create,Update,Delete,Get,All,Count,Only,Exec,Save,Tx,...}`。
3. 在事务作用域内找 `recv.M(...)`，若 `M` 命中「收 ctx ∧ 不收 tx ∧ 不收 client ∧ 触碰 DB」，判为可疑。
4. **收 `*ent.Client` 的方法不算可疑**：连接归属由调用方显式决定（传 `tx.Client()` 即可），这正是正确修法的形态。
5. 名字里带 `WithClient` / `WithTx` 的直接跳过（约定即契约）。

近似会漏（同名方法跨包混淆）也会误报（tx 绑定的局部包装 `txService := &T{client: tx.Client()}`）。所以判据 B 的输出只能当**候选清单**，必须逐条读代码定性。

## 3. 全仓清查结果

扫描范围：`itsm-backend/` 全部非 `_test.go` 的 `.go`（1059 个包）。

| 判据 | 命中 | 定性 |
|---|---|---|
| A（同句柄） | 32 处 / 128 个事务函数 | **0 处缺陷**：全部在 `Commit`/`Rollback` 之后，或属 `Tx()` 失败后的错误分支（此时没有事务持有连接） |
| B（跨句柄） | 28 处 | **3 处缺陷**，其余为 tx 绑定 builder 链、ent 实体 `.Update()`（实体自带 tx config）、`tx.Client()` 正确用法、`Tx()` 失败分支 |

判据 A 归零有直接意义：第 4 轮修的那一处，在这个形态下是**唯一**的。

### 三处真缺陷

| 位置 | 事务内做了什么 | 为什么会自锁 |
|---|---|---|
| `internal/services/provisioning_service.go` `ResolveTaskManually` | 调 `assertServiceRequestDeliverable`，它用 `s.client` 查 `service_requests` | 事务持有 1 条连接，交付前置守卫再要 1 条 |
| `internal/services/bpmn_task_service.go` `ReassignTask` | 调 `AuthorizeTaskAccess`，它用 `s.client` 读 user / candidate | 同上；授权是纯读，本不需要独立连接 |
| `handlers/change/service.go` `TransitionStatus` | 开事务在「审批人校验」**之前**，校验块里 `s.repo.GetApprovalChain`（原生 SQL）、`GetBPMNApprovalDecisions`（全局 entClient）、`s.repo.Get`（仓储 client） | 一次审批流转最多要 4 条连接（1 事务 + 3 读），并发审批直接打穿池 |

三处都在**业务主链路**上：人工判定交付、重新分配任务、审批变更。前两条是低频管理动作，第三条是高频审批。

## 4. 三种修法（按侵入性排序）

1. **显式传连接**（首选，适用于自研辅助方法）：把 `*ent.Client` 加成参数，调用方在事务内传 `tx.Client()`，事务外传 `s.client`。`nil` 时退回 `s.client` 以兼容单测/legacy 装配。用于 `assertServiceRequestDeliverable`、`authorizeTaskAccessWithClient`。
2. **推迟事务开启点**（适用于「事务只服务写入、前面全是只读校验」）：把 `BeginTx` 挪到只读校验之后。不改变任何可见性语义，反而缩短持锁时间。用于 `TransitionStatus`。
3. **复用只读快照**（配合第 2 条）：事务内原本要重读、但事务本身不写该表时，用开事务前的快照。`change_approval_chains` 只在终态收口时才被写（`obsolete`），桥接写的是 `ProcessApprovalDecision`，所以快照与重读等价。用于会签门禁与纯业务回退门禁。

**不采用**：把连接池调大。那只是把 N 从 25 抬到 50，把「12 个并发审批打穿」推迟成「24 个」，缺陷本身还在，且掩盖了「事务不该占两条连接」这个事实。

## 5. 回归测试的构造方式（关键）

单连接池是把竞态变成**确定性顺序**的最便宜手段：

```go
drv, _ := entsql.Open(dialect.SQLite, dsn)
db := drv.DB()
db.SetMaxOpenConns(1)   // 池里只有一条连接
db.SetMaxIdleConns(1)
client := ent.NewClient(ent.Driver(drv))
```

此时「事务持连接 + 事务内再取连接」不可能被调度成功，必然阻塞。用例必须用 goroutine + `select` 超时，否则挂住的是整个测试进程：

```go
done := make(chan error, 1)
go func() { _, err := svc.Do(ctx); done <- err }()
select {
case err := <-done: require.NoError(t, err)
case <-time.After(10 * time.Second): t.Fatalf("10s 未返回：事务内又向池里要了第二条连接（自锁）")
}
```

两个易踩的点：

- **必须在种子数据建好之后再压池**，否则 `Schema.Create` 与 seed 自己就会卡住。
- **`enttest.Open` 拿不到 `*sql.DB`**（`ent.Client` 的 `driver` 字段未导出、没有 `Driver()` 访问器），要自建驱动；`handlers/change` 侧则可以直接用既有 `setupChangeChainTest` 返回的 `*sql.DB`。

反向验证必须做，否则用例可能是假绿（第 4 轮的教训）：把修法还原成旧写法，用例应精确红在「10s 未返回」。本轮三条用例的实测：修复后 0.07s 绿；还原后 10.07s / 10.06s / 10.06s 红。

## 6. 后续（需人工评审）

- 把判据 A 固化成 `scripts/docs-gate` 的第 9 条规则（判据 B 只作 advisory 报告）。这会改变所有并行会话的 CI 行为，属治理面变更，需单独评审后再接入，本批**未**接入。
- 判据 B 目前用方法名近似匹配，跨包同名方法会误报。若要常态化，应改为 `go/types` 全量类型解析。
- 本轮只覆盖了「同进程内的连接归属」。`handlers/change` 的原生 SQL 事务（`WorkflowTx.sqlTx`）与 ent client 混用是另一条线：`WorkflowTx` 用 `nopTxDriver` 把两者绑到同一 `*sql.Tx`，形态正确，但 `Change` 仓储的只读方法（`GetApprovalChain`）仍无法接受事务句柄——若要彻底消除事务内读，需要给审批链仓储加 `querier` 参数，属独立重构。
