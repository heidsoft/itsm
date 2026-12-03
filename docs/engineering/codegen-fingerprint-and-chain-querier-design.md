# 生成输入指纹与审批链事务句柄（R6 设计）

- **Run**：`hardening-r6-codegen-fingerprint-and-chain-querier`
- **日期**：2026-12-03
- **前置**：R4（entgen 漂移归零 + 连接池自锁）、R5（事务作用域连接归属全仓清查）
- **性质**：两项均为 R4/R5 明确登记的遗留项；零 schema、零迁移、零权限码、零路由

---

## 一、为什么是这两件

R4 与 R5 各自收口时都留了一个「知道该做、但这轮不做」的口子：

| 遗留 | 来源 | 不做的后果 |
|---|---|---|
| Codegen Fingerprint | R4 | 工具链/ent 版本一换，`entgen-check` 只报「有漂移」，不报「为什么」。生成 diff 是几百个文件的格式重排，评审无法区分「schema 改了」与「换了 Go 版本」；最坏情况是有人 `git checkout -- ent/` 把真实 schema 变更一起丢掉。 |
| 审批链 querier | R5 | R5 把开事务推迟到只读校验之后，消除了自锁，但审批链变成**事务外快照**。快照与事务之间仍有窗口：链被并发改写时，授权判定与会签求值基于失效的链。 |

两者都不是「再加一个功能」，而是把上一轮**用论证换来的正确性**换成**结构性正确**：一个把「靠人判断漂移原因」换成机器判断，一个把「快照与事务内重读等价（在特定前提下）」换成「本来就是同一次读」。

---

## 二、生成输入指纹

### 2.1 记录什么，不记录什么

生成物是输入的纯函数。输入的完备集合是：

1. `go` / `toolchain` 指令（决定 `go/format` 的排版行为）
2. `entgo.io/ent` 的版本与**模块字节**
3. 生成器源码（`cmd/entgen`）
4. schema

第 4 项已经有 `entgen-check` 在语义层强制（schema 变了就必须重新生成），再塞进指纹只会让每个 schema PR 多一步无信息量的基线刷新。所以指纹只比对前三项：

```json
"compared": {
  "goDirective": "1.26.11",
  "toolchainDirective": "",
  "entVersion": "v0.14.6",
  "entModuleSum": "h1:/f2696...",
  "entModuleGoModSum": "h1:z46QB...",
  "generatorSha256": "288ef5e8..."
}
```

三个设计决定，每个都有反面理由：

**① ent 的校验和直接读 `go.sum`，不哈希整个 `go.sum`。**
哈希 `go.sum` 会让任何无关依赖升级都触发指纹漂移，人就会习惯性 `make entgen-fingerprint` 洗掉告警——告警一旦可以无脑洗掉，就等于不存在。而 `go.sum` 里 `entgo.io/ent v0.14.6 h1:...` 这一行只在 ent 模块字节变化时才变，且离线可读、不依赖模块缓存。

**② `goRuntimeVersion` 只记录、不比对。**
开发者本机的 Go 补丁版本不该让构建变红（`GOTOOLCHAIN=auto` 会自动对齐 go.mod 指令）。但完全静默也不行——「我这台机器上生成的文件跟仓库不一样」是真实存在的困惑来源。折中：记进 JSON，差异只打 warning。

> 实测踩到过这个坑：`go version` 在**模块内**执行才会命中 go.mod 的 `go 1.26.11`，在仓库根执行报的是裸本机 `go1.25.6`。脚本第一版没设 `cwd`，同一台机器从两个目录跑出两个值——一个「确定性」工具本身不确定，等于没做。

**③ `schemaSha256` 只记录、不比对。** 理由同第 4 项，但保留摘要便于报告里回答「这条指纹对应哪版 schema」。

### 2.2 触发点

- `make entgen-fingerprint` → `--write`
- `make entgen-fingerprint-check` → `--check`（秒级，不生成、不写盘）
- CI `entgen-drift` job 在 **`Detect schema change` 之前**无条件执行 check

最后一条是关键。原来的路径过滤只覆盖 `ent/schema/**`、`ent/**`、`cmd/entgen/**`、`go.mod` 等；工具链变更**只动 `go.mod`** 时过滤能命中，但「只刷新了指纹却没重新生成」的提交不会命中任何生成路径——check 步骤必须无条件跑，且成本足够低（毫秒级哈希）才敢这么做。

`entgen.sh` 在 apply 模式末尾再检查一次指纹，陈旧就提示 `make entgen-fingerprint`，把「红在 CI」提前到「本地生成完就说」。

### 2.3 判定纪律

指纹 FAIL 时**不要**直接 `make entgen-fingerprint`。先看哪个字段变了：

- `goDirective` / `entVersion` / `entModule*`：工具链或依赖变更。先 `make entgen`，逐文件确认差异只来自工具链，再刷新指纹。
- `generatorSha256`：生成逻辑本身被改过。必须重新生成并评审生成物，不能只刷新指纹。

这条纪律写进了 runbook 与脚本的失败信息里，因为指纹这个机制唯一的风险就是「被当成噪音洗掉」。

---

## 三、审批链事务句柄

### 3.1 残留形态

R5 之后 `TransitionStatus` 的形状是：

```
读 change → 权限/状态机/回滚清单/窗口冲突校验 → 读审批链（池）→ 读决策（池）→ 授权判定
→ 开事务 → 桥接写 → 会签求值（事务内读决策）→ 状态 CAS → 收口审批链 → commit
```

没有自锁，因为所有池读都在开事务之前。但有两个真实缺口：

1. **TOCTOU**：审批链快照与事务之间，链可被并发改写（改派审批人、增删层级）。授权判定与会签求值用的是旧链，而写入用的是新事务。
2. **授权失败分支的跨句柄读**：`isApprover == false` 时要重读状态以区分 403/409，那次重读走 `s.repo.Get`（池）。此时事务**已经开着**——正是 R5 修掉的那类自锁，只是藏在一个错误分支里，正常路径测不到。

### 3.2 为什么不能简单「把读挪进事务」

`change_approval_chains` 没有 ent schema，只能用原生 SQL 读；而原生 SQL 读的入口是 `database.WithTenantSQL(ctx, r.db, ...)`，它签名要求 `*sql.DB`——在事务内调用会**从池里再取一条连接**。于是「把读挪进事务」直接变成 R4/R5 修的自锁。

所以缺的不是顺序，是**连接归属的表达能力**。

### 3.3 改法

```
database.WithTenantQuerier(ctx, q SQLExecutor, tenantID, fn)
    ↑ 连接无关版本：调用方已持有句柄时只做租户前置校验并透传

changeApprovalChainRepository.ListByChangeWithQuerier(ctx, q, changeID, tenantID)
changeApprovalChainRepository.ListByChange(ctx, changeID, tenantID)   // 委托，仍走池
    ↑ 两者共用 scanApprovalChain

WorkflowTx.Querier() database.SQLExecutor
    ↑ sqlTx；纯 ent 事务返回 nil
```

`TransitionStatus` 据此分两条路：

```
needApproval && entClient != nil && repo 实现 workflowTxStarter + approvalChainQuerier
  → 先开事务 → 用 tx.Querier() 读链 → 用 tx.Client() 读决策 → 授权判定（重读也走 tx.Client()）
  → 桥接 → 会签 → CAS → 收口 → commit
否则（mock / 纯 ent 事务）
  → 读留在事务外（原 R5 行为）→ 开事务 → 其余不变
```

「两条路」不是保守，是必要：退化装配没有原生句柄，硬把读塞进事务会退化成「事务内用全局 client」，正是自锁。**能力探测必须显式**，不能靠「反正有事务就用事务」。

### 3.4 为什么用可选接口而不是改 `Repository`

`Repository` 是 change 域的对外契约，mock 仓储（单测）没有 `*sql.DB`，加一个 `GetApprovalChainWithQuerier` 会让所有既有 mock 编译失败，而且对它们语义上不成立。用 `approvalChainQuerier` 可选接口 + 类型断言，与既有 `workflowTxStarter`、`statusNoteUpdater` 同一模式。

### 3.5 回归的确定性接缝

「读有没有走事务句柄」不能靠超时来测——超时只能证明「慢了」，不能证明「读走了哪条路」。所以用一个装饰器：

```go
type poolChainGuardRepo struct {
    Repository          // 其余方法透传
    inner     *EntRepository
    poolReads int32
}
func (r *poolChainGuardRepo) GetApprovalChain(...) { poolReads++; return nil, err }  // 池路径：一调用就红
func (r *poolChainGuardRepo) GetApprovalChainWithQuerier(...) { return r.inner... }   // 事务路径：透传
func (r *poolChainGuardRepo) BeginWorkflowTx(...) { return r.inner... }
```

断言 `poolReads == 0` 就是「读走了事务句柄」的直接证据，而不是间接推断。同时把池压到 1，让**任何**残留的第二条连接（包括未来新增的读）变成确定性超时。

反向验证两路：

| 注入 | 预期红点 | 实测 |
|---|---|---|
| `readThroughTx := ... && false` | 第一例：审批链必须用事务句柄读取 | 红（`poolReads=1`，返回「pool-based GetApprovalChain must not be called」） |
| 状态重读改回 `s.repo.Get` | 第二例：10s 未返回（自锁） | 红（10.14s） |

第二路尤其重要：它证明那条**错误分支**的自锁是真的能被测出来，而不是只存在于代码阅读里。

---

## 四、边界与遗留

- 不改 `SaveDeadlines` / `EnsureDeadlines`（R3 语义已定）。
- 不改 `change_approval_chains` 的写入路径（`Replace` / `InsertTx` 已正确）。
- `BeginWorkflowTx` 用 `r.db.BeginTx` 而非 `WithTenantTx`，即事务内没有设置 RLS 租户会话变量。RLS 当前为 off/shadow，且 `ClosePendingApprovalChains` 早就是同一形态，故本轮不动；若将来 RLS 转 enforce，这条路径需要单独评估。
- 判据 B（跨句柄调辅助方法）仍为启发式，升级到 `go/types` 精确定位是独立工作。
