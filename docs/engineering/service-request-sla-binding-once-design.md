# 服务申请创建期 SLA 绑定：只初始化一次

## 问题

服务申请提交幂等（`request_key`）把「重复提交」实现为「唯一约束回查后原样返回既有申请」。
调用方 `Service.Create` 拿到的是一个**零新业务记录的既有聚合根**，但随后仍无条件执行
`bindSLAOnCreate`。

创建期绑定此前走 `sla.Store.SaveDeadlines`，语义是「把这行改成这组截止时间」（覆盖）。
于是重复提交路径上：

1. 第二次算出的响应/解决截止时间把首次的写掉 —— 存量请求的 SLA 计时窗口被静默重置；
2. `SaveDeadlines` 在既有行上强制 `status="active"` —— 已 resolved（met/breached）的
   SLA 被改回进行中，重新进入超时扫描与 SLA 报表分子。

两条都不产生任何报错、不留痕迹，界面与 API 看起来完全正常。

### 触发条件

- **串行重复提交不会触发**：`Service.Create` 的快速路径按 `(tenant, requester, request_key)`
  回查命中即返回，不进入绑定。
- **并发重复提交会触发**：两个请求都在对方提交前通过快速路径，一个插入成功，
  另一个撞唯一约束后回查既有行并原样返回，两条路径都会执行 `bindSLAOnCreate`。
  典型场景是用户双击、网关重试、前端超时后重发。

## 修复

在存储层新增 `sla.Store.EnsureDeadlines`：只在聚合根尚无 SLA 状态时插入，返回是否真正落库；
冲突即视为「已初始化」，不写入任何字段。

`Service.bindSLAOnCreate` 改用 `EnsureDeadlines`，命中已初始化时只记 debug 日志。

选择在存储层收口而不是在 Service 层判断「是否新建」：

- 不变量是「每个聚合根的 SLA 状态只初始化一次」，它属于存储层的职责，与调用方有几个、
  调用几次无关；
- 无需给 `Repository.Create` 增加 `Created/Replayed` 返回值（会牵动 6 处测试夹具与
  两条 Create 路径的签名），也不必在 Service 层复刻唯一约束语义；
- 并发安全由 `(tenant_id, aggregate_type, aggregate_id)` 唯一索引保证，不存在先查后插的
  TOCTOU 窗口。

`SaveDeadlines` 保留原覆盖语义，供将来的合法重算（如服务申请重新打开）显式调用——
「创建期绑定」与「业务重算」是两种语义，不能共用一个入口。

## 回归锁

| 用例 | 锁什么 |
| --- | --- |
| `TestCreate_BindsSLAExactlyOnce` | 首次创建恰好一条 SLA 状态且带截止时间 |
| `TestCreate_RaceReplayDoesNotResetSLA` | 全链路：快速路径「看不见」既有行 → 唯一约束冲突 → 回查重放 → 截止时间不变、仍一条 |
| `TestBindSLAOnCreate_DoesNotResurrectResolvedState` | 已 breached 的 SLA 不被改回 active，解决时间不被抹掉 |
| `TestPostgres_RaceReplayDoesNotResetSLA` | 同上，在真实 PostgreSQL 的 23505/25P02 语义下 |
| `TestPostgres_ConcurrentDuplicateSubmitConvergesToSingleSLA` | 8 路并发提交收敛到一条申请、一条 SLA 状态 |

`TestCreate_RaceReplayDoesNotResetSLA` 用 `fastPathMissRepo`（只让第一次幂等回查强制未命中）
把竞态确定化：靠调度时序碰运气的并发用例在注入缺陷时经常仍然全绿，而这条在旧实现下
稳定红在「首次 09:30 / 重复后 11:30」。

反向验证：把 `bindSLAOnCreate` 退回 `SaveDeadlines` 后，上表 3 条覆盖类用例精确变红
（含 PG 一条），恢复后逐字一致。

## 已知边界（本轮未做）

- `ticket` / `incident` / `problem` 的创建期绑定仍走 `SaveDeadlines`。它们的创建路径没有
  幂等重放语义（重复提交会得到新的聚合根 ID），因此不会被同一缺陷命中；若将来这些域
  也引入幂等重放，必须同步改用 `EnsureDeadlines`。
- 创建期绑定在事务外执行（与既有口径一致）。绑定失败只告警不阻断创建；此时
  `EnsureDeadlines` 未落库，后续重复提交仍会补绑，语义仍然正确。
