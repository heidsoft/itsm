# V14 PR #451 SSO 回调原子提交 —— 真实 PostgreSQL 并发复验报告

> 复验对象：PR #451（merge `7cbf183f9`，2026-12-27T08:33:58Z 合并主干）——
> 「SSO 回调拒绝失效租户并原子提交开户与身份绑定」。
> PR 作者在交付说明中如实标注「真实 PG 并发、生产镜像、浏览器未验收」且
> 「当前 pg-integration-guard 路径未覆盖仅变更 handlers/auth 的提交」；本报告补齐真实 PG 一项。
> 复验窗口：2026-12-27 17:0x（本会话 `claude-pg451-backlog-20261227`）。

## 1. 为什么必须在真实 PG 上复验

`sso_service.go::Callback` 的租户行锁包裹在方言分支内：

```go
tenantEntity, err := scoped.client.Tenant.Query().Where(tenant.ID(provider.TenantID), func(sel *entsql.Selector) {
    if sel.Dialect() == dialect.Postgres {
        sel.ForUpdate()
    }
}).Only(ctx)
```

SQLite 路径**根本不产生行锁**——既有 `TestSSOAtomicCallback`（9 场景，随 PR #451 入库）验证的是
业务逻辑与事务边界，而非「锁串行化」这一并发不变式。以下不变式只能在真实 PostgreSQL 上证明：

1. **拒绝路径零副作用**：租户暂停/过期/删除/超期/绑定失败/停用账号 → 401 + 用户与绑定零增量（事务贯穿：开户与绑定同生共死）。
2. **租户行锁串行化**：同一租户并发回调不产生重复开户——第二个事务的 `SELECT ... FOR UPDATE` 等待第一个提交后，按既有绑定链接同一用户。
3. **暂停与回调的两种交错均合法**：先锁 → 200 + 1 用户 + 1 绑定（暂停被行锁阻塞至回调提交后生效）；先暂停 → 401 + 零写入。任何交错下不允许部分写入或 5xx。
4. **连接池自锁不成立**（BPMN ReassignTask 缺陷类对照，`handlers/bpmn/bpmn_reassign_pool_postgres_test.go` 记录过同类缺陷）：`MaxOpenConns=1` 时单次与并发回调均能完成——Callback 事务内全部查询走 `tx.Client()`（`scoped`），不混用根 client。

## 2. 环境与方法

| 项 | 值 |
|:---|:---|
| 基线 | `origin/main@b02cafc7e`（PR #452 合并后，含 #451） |
| 工作树 | `/private/tmp/itsm-pg451/wt`（detached @ `b02cafc7e`，零产品代码改动） |
| 数据库 | 本地 Docker `pgvector/pgvector:pg17`（容器 `itsm-qa451-pg`，端口 55433，与其他会话栈零交叉） |
| 测试文件 | `itsm-backend/handlers/auth/sso_atomic_pg_test.go`（新增，随本报告入库；门控 `ITSM_SSO_ATOMIC_PG_DSN`，未设置整组 SKIP） |
| 隔离 | 每场景独立数据库（`sso_pg_<tag>`，`DROP DATABASE IF EXISTS ... WITH (FORCE)` 重建），与 pg-integration-guard「每守卫独立库」约定一致 |
| 运行 | `go test ./handlers/auth/ -run 'TestSSOAtomic(CallbackPostgres\|PGConcurrentDuplicateCallback\|PGRaceSuspend\|PGPoolSingleConn)' -count=1 -v`（未加 `-race`：宿主机内存临界，`-race` 全量构建被系统终止两次；并发断言基于 DB 状态与 HTTP 事实，不依赖 race 探测器） |
| IdP 替身 | 固定 `RoundTripper`（token/userinfo 固定应答，`email_verified=true`），与既有 SQLite 版同构 |
| 拒绝注入 | PG 版触发器：`CREATE FUNCTION sso_reject_binding() ... RAISE EXCEPTION` + `BEFORE INSERT ON sso_identities` 行级触发器（SQLite 语法不通用，按 PG 重写） |

四个测试函数：

- `TestSSOAtomicCallbackPostgres`：SQLite 版九场景逐一在 PG 上复跑（active / suspended / expired / deleted / pastDeadline / bindingFailure / existingFailure / inactiveUser / existing）。
- `TestSSOAtomicPGConcurrentDuplicateCallback`：同租户双 state 并发回调——行锁串行化后不重复开户。
- `TestSSOAtomicPGRaceSuspend`：12 轮确定性交错（奇数轮回调先手 300ms / 偶数轮暂停先手 300ms），逐轮断言不变式。
- `TestSSOAtomicPGPoolSingleConn`：`MaxOpenConns=1` 单次 + 并发双回调（池自锁对照）。

## 3. 结果

最终绿腿运行 `test-run-r6.log`（`ok itsm-backend/handlers/auth 34.613s`，`TEST_EXIT=0`，四组全 PASS；
稳定性复跑 r7 同样四组全 PASS（`ok 71.606s`，CPU 争抢下迭代时距放大、不变式逐轮依旧成立）。逐项证据：

### 3.1 九场景顺序复跑（TestSSOAtomicCallbackPostgres）

| 场景 | HTTP | code | cookies | users | bindings | 判定 |
|:---|:---:|:---:|:---:|:---:|:---:|:---|
| active | 200 | 0 | 2 | 1 | 1 | PASS（JIT 开户 + 绑定原子落库） |
| suspended | 401 | 2001 | 0 | 0 | 0 | PASS（拒绝 + 零写入） |
| expired | 401 | 2001 | 0 | 0 | 0 | PASS |
| deleted | 401 | 2001 | 0 | 0 | 0 | PASS |
| pastDeadline | 401 | 2001 | 0 | 0 | 0 | PASS |
| bindingFailure（PG 触发器拒绝 sso_identities INSERT） | 401 | 2001 | 0 | **0** | 0 | PASS（**绑定失败 → 已建用户随事务回滚，零残留**） |
| existingFailure（既有账号 + 触发器） | 401 | 2001 | 0 | 1 | 0 | PASS（legacy 用户保留、零新增绑定） |
| inactiveUser | 401 | 2001 | 0 | 1 | 0 | PASS（upsert 发生在事务内，回滚后零绑定） |
| existing | 200 | 0 | 2 | 1 | 1 | PASS（既有账号按邮箱链接，无重复开户） |

### 3.2 并发双 state 回调（TestSSOAtomicPGConcurrentDuplicateCallback）

同租户、同 subject、两个独立 state 并发回调：`http=200/200 cookies=2/2 users=1 bindings=1`
——第二个事务的 `SELECT ... FOR UPDATE` 等待第一个提交后按既有绑定链接同一用户，
**行锁串行化消灭重复开户/重复绑定**（PASS）。

### 3.3 暂停与回调交错 12 轮（TestSSOAtomicPGRaceSuspend）

确定性先手设计（偶数轮暂停先手 / 奇数轮回调先手 + 300ms 迟到方），12/12 轮不变式成立：

| 轮次 | 交错 | HTTP | 写入 | 判定 |
|:---|:---|:---:|:---|:---|
| 0/2/4/6/8/10（先暂停） | 暂停提交 → 回调锁内读到 suspended | 401 | users=0, bindings=0 | PASS |
| 1/3/5/7/9/11（先锁） | 回调持行锁提交后暂停才生效（`suspendAffected=1`） | 200 | users=1, bindings=1 | PASS |

两种合法交错确定性覆盖，无部分写入、无 5xx、无挂死（PASS）。

### 3.4 连接池自锁对照（TestSSOAtomicPGPoolSingleConn）

`MaxOpenConns=1`：单次回调 `http=200 users=1 bindings=1`；并发双回调 `http=200/200 users=1 bindings=1`
——Callback 事务内全部查询走 `tx.Client()`（`scoped`），不嵌套根 client 查询，
**BPMN ReassignTask 池自锁缺陷类在该路径不成立**（PASS）。

### 3.5 复验工具自身缺陷留档（三轮工具红，如实记录）

最终绿腿前，测试夹具自身有 3 个缺陷被逐步抓出（均为工具问题，非产品问题）：

1. **r4 全场景 `oidc_callback_failed`**：IdP 替身按硬编码路径 `/atomic/token` 匹配，
   而 provider code 按 tag 参数化（`atomic-<tag>`）→ 端点路径永不命中。
2. **r4 四场景库不存在**：`CREATE DATABASE sso_pg_pastDeadline` 被 PG 小写化为
   `sso_pg_pastdeadline`，而 DSN 按字面大小写连接（`3D000`）→ 统一小写修复。
3. **r5 仍全 401**：夹具漏抄 SQLite 版的关键一步 `provider.Update().SetClientSecretEncrypted("")`
   ——假密文无法被测试密钥解开，`Decrypt` 失败使所有回调在 exchange 前即 401。

三轮红腿日志（r4/r5）与绿腿（r6/r7）留存于隔离树 `/private/tmp/itsm-pg451/`。

## 4. 判定

**PASS——PR #451 的四类并发不变式在真实 PostgreSQL 17 上全部成立：**

1. 拒绝路径零副作用（含 PG 触发器注入的绑定失败回滚）——九场景 PASS；
2. 租户行锁串行化消灭并发重复开户——PASS；
3. 暂停与回调两种交错均合法且无部分写入——12/12 轮 PASS；
4. 连接池自锁不成立——PASS。

PR 作者标注的「真实 PG 并发 NOT_RUN」缺口就此补齐。**判定 CLOSED_VERIFIED（PG 并发面）**；
生产镜像级与浏览器 E2E 面仍按 §5 留档。

## 5. 未执行 / 跟进

- 生产镜像级复验 NOT_RUN（本轮为库级并发验证；镜像级红绿对照建议随 V14 验收批次执行）。
- 浏览器 E2E NOT_RUN。
- `pg-integration-guard.yml` 未接线 `handlers/auth`（本轮零 CI 变更）；建议后续将
  `ITSM_SSO_ATOMIC_PG_DSN` 加入 pg-integration-guard 使该守卫常驻 CI。
