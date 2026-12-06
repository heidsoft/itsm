# P0 租户隔离与软删硬化计划

> 状态：**P0-1 / P0-3 / P0-4 / P0-5 已实施并各自单主题提交**（P0-2 仍为计划）
> - P0-1 `39444a5d2`：软删读过滤单点化，只在 web 运行时注册一次
> - P0-3 `5aeeba2df`：`users.email` 唯一性收窄到未删除行
> - P0-4 `fc6061789`：`ci_relationships` 唯一键补 `tenant_id`
> - P0-5 本文档所在批次：`escalation_matrix` 请求上下文收敛
> - 以上均已实现 / 已测试 / 已本地提交，**未 push、未合并、未部署、未打 tag**
>
> 基线：`feat/agent-learning-plane` @ `508078548`（worktree `itsm-wt-agent-learning`）
> 日期：2026-12-06
> 关联评审：后端架构/Ent/多租户/并发只读审阅（本文件对其结论做了逐条回证与更正）

本文只覆盖「数据安全与约束」类 P0。P1（并发、outbox、包结构）与 P2（Ent Edge、JSON 反范式）不在本批范围。

---

## 0. 判定口径

- 「计划完成」不等于「已修复」，更不等于 `tested / committed / merged / deployed`。
- 每项必须能回答四个问题：**真实生产入口** → **影响面** → **迁移与存量处理** → **回滚与回归**。
- 只测试未接线的 helper 不算完成；必须覆盖真实 Router/Worker/Repository 调用链。
- 涉及约束变更的迁移，必须在**存量重复检测失败时拒绝执行**，禁止静默去重或伪造数据。
- 涉及 `ent/schema/*.go` 的修改，必须重新生成 Ent 并审查 generated diff；禁止手改 generated 文件。
- 每项一个 commit，一个主题；禁止 `git add -A`；不推送、不合并、不部署，除非单独授权。

---

## 1. 证据基线（已回证）

| 事实 | 证据位置 |
|:---|:---|
| 142 个 Ent schema；11 个含 `deleted_at`；11 个含 `version` | `ent/schema/*.go`（`grep -l` 实测） |
| 两套软删拦截器并存 | `database/security.go:64`、`database/softdelete.go:31` |
| 两套拦截器实体覆盖不同 | security 覆盖 9 个 + CI 生命周期；softdelete 覆盖 6 个（含 Change/User） |
| Web 入口重复注册 | `internal/bootstrap/app.go:389` 在 `InitDatabaseWithRLS` 之后又注册一次 |
| `InitDatabaseWithRLS` 内部自动注册软删过滤 | `database/database.go:375,473` → `RegisterSecurityInterceptors` |
| 写守卫只处理 Create | `database/security.go:116`（`m.Op().Is(ent.OpCreate)`） |
| 无租户上下文时写守卫直接放行 | `database/security.go:110-114` |
| RLS 默认 `off` | `config/config.go:303-305`；`database/rls/driver.go:58-60` |
| `users.email` 字段级全局唯一 | `ent/schema/user.go:27` |
| `ci_relationships` 唯一键不含 `tenant_id` | `ent/schema/ci_relationship.go:215` |
| `incident_number` 字段级全局唯一 + 全局 PG 序列 | `ent/schema/incident.go:92`；`database/incident_number.go:14-21` |
| `handlers/incident` 注释声称存在 `(tenant_id, incident_number)` 唯一索引 | `handlers/incident/repository_impl.go:473-481`（与 schema 不符） |
| `escalation_matrix` 读写都用 `context.Background()` | `handlers/escalation_matrix/escalation_matrix.go:132,171` |
| `dingtalk/wecom` 的 `context.Background()` 是刻意行为 | `handlers/dingtalk/context.go:5-7`；`handlers/wecom/context.go:5` |
| `permission_definitions` 在非测试代码中无读取方 | 全仓 `grep PermissionDefinition`（排除 `ent/`）为空 |

---

## 2. 对原评审结论的更正（先修正，再排期）

以下四条如果照原评审直接执行，会引入错误改动：

### 2.1 「Change/User 软删过滤在 web 入口失效」——不成立

Web 入口实际是**重复注册**而非漏注册：

- `InitDatabaseWithRLS` → `RegisterSecurityInterceptors` → `registerSoftDeleteInterceptor`（9 实体 + CI）；
- `internal/bootstrap/app.go:389` 再调用 `RegisterSoftDeleteInterceptors`（6 实体，补上 Change/User）。

也就是说 Ticket/Incident/Problem/ServiceRequest 在 web 请求里各被附加了两次 `DeletedAtIsNil()`。**真正的缺陷是分裂与重复，不是覆盖缺失。**

### 2.2 「初始化入口漏注册」——需要区分语义，不能直接算 bug

`RunInitialization`（`internal/bootstrap/app.go:1838`）只走 `InitDatabaseWithRLS`，确实拿不到 Change/User 过滤。但源码注释明确写着 init/种子/`provision_tenant` **刻意不注册**，「迁移与巡检需要全量可见」。

真正的问题是：`InitDatabaseWithRLS` 内部**无条件**注册了另外 9 个实体的软删过滤，导致「刻意不注册」的 opt-out 语义只对 2 个实体成立。这才是需要收敛的矛盾点。

### 2.3 `incident_number` 不应改成租户维度

Ticket 当年必须改成 `(tenant_id, ticket_number)`，是因为**号源按租户**（`sequence:ticket:<tenantID>:<YYYYMM>`），生成域与约束域不一致。

Incident 不同：号源是**全局 PostgreSQL 序列** `incident_number_seq`（`database/incident_number.go:17`），生成即全局单调。因此：

- 不存在「新租户当月首单撞号」；
- 把唯一索引改成租户维度不会带来收益，反而与全局序列语义冲突。

真正要修的是 `handlers/incident/repository_impl.go:473-481` 那段**声称存在 `(tenant_id, incident_number)` 唯一索引**的注释——它描述了一个不存在的约束。属于文档/测试缺陷，不是 schema 缺陷。

### 2.4 `permission_definition` 唯一键不能简单加 `tenant_id`

`permission_definition.tenant_id` 是 `Optional()`，注释是「为空时表示共享权限定义」，且唯一键是 `(resource, action)`。若直接改成 `(tenant_id, resource, action)`：

- PostgreSQL 视 `NULL` 互不相等，**全局共享定义会失去去重**；
- 语义从「一条共享定义」退化为「任意多条 NULL 定义」。

而且该表在非测试代码中**没有读取方**（`migrations/20260501_rbac_endpoint_acls.sql` 也记录过这一点）。因此本批**不做**，列为产品决策。

### 2.5 数量口径更正

- Schema 数：**142**（不是 137）；
- 含 `version`：**11**（不是 16）；
- 含 `deleted_at`：**11**。

### 2.6 `ci_number` 全局唯一是刻意设计

`internal/bootstrap/app.go:244-246` 注释明确：`ci_number` 是全局唯一约束、跨租户取最大。改成租户维度会影响发号器与已发编号。**不在本批**；「编号暴露租户资产规模」属于产品/合规决策。

---

## 3. P0 项

排序原则：先消除「隔离静默失效」，再修「约束与语义冲突」，最后做「上下文收敛」。

### P0-1 软删拦截器单点化 + 显式接线

**现状**

- `database/security.go:55-61` 的 `RegisterSecurityInterceptors` 同时做了两件事：软删过滤 + 写守卫；
- `database/softdelete.go:31` 又维护一份重叠清单；
- `database/database.go:375,473` 无条件调用第一份；
- `internal/bootstrap/app.go:389` 再调用第二份 → 重复。

**修复方案（已实施）**

1. 把实体清单收敛到**唯一函数** `RegisterSoftDeleteInterceptors(client)`，覆盖全部 11 个 `deleted_at` 实体 + CI 的 `lifecycle_status != scrapped`；清单以 `map[reflect.Type]` 形式只存在于 `database/softdelete.go`。
2. 原 `RegisterSecurityInterceptors` 拆开：写守卫独立为 `RegisterTenantWriteGuard(client)`（不再接收无用的 `rlsMode`，也不再隐式装软删过滤）。
3. `InitDatabase` / `InitDatabaseWithRLS` **只装写守卫**，不注册软删过滤：
   - Web runtime：`internal/bootstrap/app.go` 显式调用一次 `RegisterSoftDeleteInterceptors`；
   - init / seed / `provision_tenant` / `migrate` 工具：不调用，保持全量可见。
4. 删除 `database/softdelete.go` 里的重叠清单与 `security.go` 里的 switch 式清单，二者合并为唯一 map。
5. 加静态门禁 `TestSoftDeleteInterceptorHasSingleRuntimeCallSite`：非测试源码中 `RegisterSoftDeleteInterceptors(` 的调用点必须**恰好是** `internal/bootstrap/app.go`。

**实施时的补充判断（需评审）**

- `cmd/service-request-maintenance`、`cmd/bpmn-compensation`、`cmd/pending-task-migration` 走 `InitDatabaseWithRLS`，本项后不再获得软删拦截器。已核对它们读取的业务实体都经领域 repository `Get(...DeletedAtIsNil())`，流程表（ProcessInstance/ProcessTask/ProcessDefinition）本身没有 `deleted_at`；因此这是「安全网收窄到 web 读面」，不是读语义漂移。若评审要求这些运维命令也保留安全网，应显式调用统一函数，并同步放宽门禁。
- init 路径「全量可见」由静态门禁保证（连接层不再注册），而不是在单测里构造真实 PostgreSQL 客户端；`enttest` 无法覆盖 `InitDatabase*` 的连接路径。

**迁移**

- 无 schema/DDL 变更；纯代码接线调整。
- 不需要数据回填。

**回归**

- 新增 `database/softdelete_test.go`：
  - `TestSoftDeleteRegistryCoversEveryDeletedAtSchema`：用 `entc/load` 读取 `ent/schema`，凡是声明 `deleted_at` 的 schema 都必须出现在唯一清单里，CI 的 `scrapped` 过滤必须保留；
  - `TestSoftDeleteInterceptorHasSingleRuntimeCallSite`：非测试源码中软删注册点恰好是 `internal/bootstrap/app.go`，防止连接层重新隐式注册；
  - `TestSoftDeleteFilterAppliesToDepartmentUserChange`：写三条墓碑行，经一次 `RegisterSoftDeleteInterceptors` 后默认读全部不可见。
- 既有的 `internal/services/user_soft_delete_test.go`、`tenant_usage_stats_test.go` 改为只注册软删过滤，删除「两个注册点都要」的注释与第二次调用；`tenant_service_test.go`、`handlers/tenant/initialization_test.go` 改为显式装「写守卫 + 软删」两件套，模拟 web 运行时。
- 既有测试注释里对 `RegisterSecurityInterceptors` 的引用同步改名，避免文档指向已删除的符号。

**回滚**

- 纯代码回滚：把 `database.RegisterSoftDeleteInterceptors(client)` 重新塞回 `InitDatabase` / `InitDatabaseWithRLS`，并移除 `internal/bootstrap/app.go` 的显式调用。无数据风险。
- 注意：回滚会把 init/seed 重新变成「被过滤」，即恢复本项要修的旧行为，只能作为发布事故的临时手段。

**风险**

- `bpmn_process_binding_service.go:225` 提到 department 软删但不在旧清单内——合并后会开始过滤 department，需确认该调用点是否依赖「能看到已删部门」。这是本项**唯一的语义变化点**，已由 `TestSoftDeleteFilterAppliesToDepartmentUserChange` 覆盖；该调用点另有显式 `DeletedAtIsNil()`，属纵深防御。
- 维护命令（`cmd/service-request-maintenance`、`cmd/bpmn-compensation`、`cmd/pending-task-migration`）只走连接层，本项后不再有拦截器安全网；已核对业务实体读取均经领域 repository 显式过滤，流程表无 `deleted_at`。
- `enttest` 测试客户端不带版本化迁移，部分唯一索引类约束在 SQLite 上不生效；本项不涉及，但相关测试需注明。

**验收**

- 生产 web 路径：11 实体软删全部不可见；
- init 路径：全量可见（由单点门禁保证连接层不注册）；
- 全仓只有一个非测试软删注册点（`internal/bootstrap/app.go`）；
- `go test ./database/... ./internal/services/... ./pkg/seeder/... ./handlers/tenant/... ./handlers/cmdb/... ./internal/bootstrap/...` 通过。

---

### P0-2 写路径租户守卫补强（明确可做边界）

**现状**

- `database/security.go:104-152` 只拦截 `ent.OpCreate`；
- 无租户上下文时直接放行（`:110-114`）；
- Update/Delete 的 `WHERE` 谓词在拦截器层**不可见**——`ent.Mutation` 接口没有 `Where()`。

**必须承认的边界**

拦截器**无法**校验「这次 Update/Delete 的 WHERE 是否带了 tenant 条件」。任何声称「把守卫扩展到 Update/Delete 就安全了」的方案都是不成立的。真正的纵深是三层：

1. 拦截器能做的：拒绝**显式**跨租户 `tenant_id` 写入；
2. Repository 能做的：强制 `Where(TenantIDEQ(...))`；
3. 数据库能做的：RLS `enforce`。

**本批可做（低风险）**

1. 把 `tenant_id` 校验从 `OpCreate` 扩展到所有 op：
   - `OpUpdate`/`OpUpdateOne`：若 `m.Field("tenant_id")` 被设置且 `!= ctx tenant` → 拒绝；若被 clear → 拒绝；
   - 类型分支补齐 `int32`/`uint`/`json.Number` 等，避免静默放行。
2. 无租户上下文时，对**有 `tenant_id` 字段**的实体改为可配置严格模式：
   - 新增 `TENANT_GUARD_STRICT=1`（默认 off）；
   - strict 下：无 tenant ctx 且非 `tenantctx.IsSystemBypass` → 拒绝；
   - 默认 off 是為了不误伤尚未设置 tenant ctx 的后台作业，**但必须在计划里列出待盘点调用方**。
3. 新增只读审计脚本（先报告、后门禁）：
   - 扫描 `handlers/`、`internal/services/` 中 `UpdateOneID(`、`DeleteOneID(`、`.Update().`、`.Delete().` 调用；
   - 标记同一语句链中没有 `TenantIDEQ` 的位置；
   - 首版输出 baseline，只对**新增行**做门禁，避免一次性 384 文件的存量噪声。

**本批不做（需独立设计/审批）**

- RLS `enforce` 全量开启：需要先证明每张 tenant-owned 表都有策略、每个后台作业都设置了 system bypass。现有迁移只覆盖 core/AI/alerts/SSO/cloud 等部分表（`migrations/20261028_rls_core_tables.sql`、`20261031_rls_policy_alignment.sql` 等），不足以直接 enforce。
- Ent privacy policy：仓库当前未启用。

**回归**

- 跨租户 Create 被拒（既有）；
- 跨租户 Update 设置 `tenant_id` 被拒（新增）；
- Update 清空 `tenant_id` 被拒（新增）；
- `IsSystemBypass` 下放行（既有 + 新增 strict 用例）；
- `CreateBulk` 场景单独验证（Ent 批处理 mutation 的 `Field` 语义需确认）。

**风险**

- strict 模式可能让未设置 tenant ctx 的 worker 失败；必须先跑「盘点 → 白名单 → 再开启」。
- 拦截器拒绝的是「显式写错租户」，不能替代 repository 谓词；文档必须写清，避免误以为已闭环。

---

### P0-3 `users.email` 软删后不可复用（已实施）

**现状（修复前取证）**

- `ent/schema/user.go:27` `field.String("email").Unique()` → 全局唯一约束 `users_email_key`；
- `20261029_users_soft_delete.sql` 加了 `deleted_at`；
- 结果：软删用户后，其 email **永久不可再注册/再邀请**；
- `20261006_tenant_scope_user_username_unique.sql` 的注释明确要求 email 保持全局唯一（找回密码按 email 单独定位）。

**实施结果**

保留「email 全局唯一」的产品语义，只把唯一性限定在**未删除行**：

1. `ent/schema/user.go` 移除 `email` 字段级 `.Unique()`，注释写明唯一性由版本化迁移保证；`make entgen` 后 generated diff 只有 `ent/migrate/schema.go` 一行（`{Name: "email", Type: field.TypeString, Unique: true}` → 去掉 `Unique`），无其他生成噪声。
2. 新增 `migrations/20261206_users_email_active_unique.sql`：
   - `LOCK TABLE users IN SHARE ROW EXCLUSIVE MODE` 把「重复检测 → 建索引」关进同一个锁窗口；
   - 只统计 `deleted_at IS NULL` 的重复 email，存在即 `RAISE EXCEPTION ... ERRCODE = 'unique_violation'`，**拒绝静默去重**；
   - 幂等删除旧约束与旧索引（`users_email_key` 可能是 ent 的索引，也可能是手工约束，两者都处理）；
   - `CREATE UNIQUE INDEX IF NOT EXISTS users_email_active_unique ON users (email) WHERE deleted_at IS NULL`。
3. 新增 `_down.sql`：先检测「活跃行与墓碑共用 email」；有则显式失败（不删墓碑、不改 email），清理后才删除 partial unique 并恢复全表唯一。
4. 迁移文件不写内嵌 `BEGIN/COMMIT`（与 `20261006`、`20261013` 同口径）：bootstrap 的 `ApplyMigration` 会剥离事务控制并放进自己的事务；直接 `Exec` 多语句时 PostgreSQL 也按单个隐式事务执行，失败整批回滚，不会留下半个索引。

**为什么安全**

- `handlers/auth/service.go:127,172` 与 `internal/services/user_service.go:51,755` 的 email 查询都走全局 ent client，已被 `UserQuery` 软删拦截器过滤；
- 因此「已删除用户不可登录/不可找回」不依赖数据库唯一约束，而依赖读拦截器；
- partial unique 只放开「墓碑不占位」，不放开「两个活跃用户同 email」。

**回归**

新增 `migration/user_email_active_unique_postgres_test.go`（需要 `ITSM_INITIALIZATION_TEST_DSN` 指向 `itsm_init_test_<name>` 数据库，每个用例建独立 schema 并在结束后删除）：

- `AllowsReuseAfterSoftDelete`：先断言修复前墓碑确实挡住复用，再跑迁移，证明同 email 可重新创建、两个活跃账号仍被拒绝、索引定义确实带 `WHERE (deleted_at IS NULL)`；
- `RefusesActiveDuplicates`：存量两个活跃同 email 必须让迁移报错，且不留下 partial index；
- `MatchesGeneratedEntSchema`：ent 生成 schema 不再声明全表唯一；迁移可重复执行；用 ent client 走真实创建/软删/再创建路径验证行为；
- `DownRequiresNoDuplicateEmails`：活跃/墓碑共用 email 时 down 必须拒绝，清理后才允许回滚并恢复全表唯一。

**实施时的补充判断（含偏差）**

- **测试夹具改写（非断言削弱）**：`handlers/auth/sso_service_test.go` 的 `TestSSOResolveUser_BindingBeatsEmail` 原来用「插入第二个同邮箱活跃用户」来构造竞争，并依赖旧全局唯一键报错。partial unique 下这种状态在数据库层已非法；enttest 的 SQLite 又不跑版本化迁移，因此没有 partial index 可依赖。改为「绑定账号邮箱 A，另一账号邮箱 B，IdP 断言 subject 属于绑定账号但 email 改成 B」，仍严格断言绑定优先、且不会返回另一个账号。原场景在新不变量下不可构造，不是放宽断言。
- **迁移执行方式**：up/down 文件不写 `BEGIN/COMMIT`，与仓库既有版本化迁移一致；生产执行器负责事务边界。
- **回归范围**：数据库级回归必须显式提供 `ITSM_INITIALIZATION_TEST_DSN`；未提供时相关用例 `Skip`，不会用应用配置或本地 `itsm` 库兜底。

**验证（已跑）**

- `go build ./...` 通过；`go vet ./migration/` 0 问题；`gofmt -l` 干净；
- `ITSM_INITIALIZATION_TEST_DSN=... go test ./migration/ -run 'TestUserEmailActiveUnique' -count=1` 4/4 通过；
- `go test ./handlers/auth/ ./internal/services/ ./router/ -run 'Auth|SSO'` 通过（`handlers/auth` 全包通过）；
- `make entgen-check`（见最终提交验证）与 generated diff 审查通过。

**存量红（非本批引入）**

在干净 detached worktree（提交 `39444a5d2`，即本批之前）用同一测试库运行：

- `TestTicketNumberUniqueMigration_ReplacesGlobalKeyWithTenantScope` 在**迁移前**就断言「只有 `ticket_ticket_number`」，但 `legacyTicketsDDL` 同时创建了 `tickets_ticket_number_key`，实际得到两个索引；
- `TestVendorContractUniqueMigration_RefusesExistingDuplicates/contracts` 报 `relation "vendors" does not exist`。

两者在基线同样失败，与 P0-3 无关，记录在此避免误判。

**回滚**

- 前滚修数据后再执行 `_down.sql`；只要存在活跃/墓碑共用 email，down 会显式失败，这是设计行为。
- 纯代码回滚需同时恢复 `email.Unique()` 并重建 `users_email_key`，否则新旧两套唯一性声明会冲突。

**风险**

- 若生产已有两个活跃用户共用同一 email（历史脏数据），迁移会失败——这是预期行为，需人工先清理。
- `feishu_open_id` 也是 Optional Unique，存在同类墓碑占位问题；本批不处理，列入 P1。

---

### P0-4 `ci_relationships` 唯一键补 `tenant_id`（已实施）

**现状（修复前取证）**

- `ent/schema/ci_relationship.go`：`index.Fields("source_ci_id","target_ci_id","relationship_type").Unique()`；
- `tenant_id` 已经是必填（存量由 `20260614_ci_relationship_tenant_id.sql` 回填）；
- 后果：不同租户无法对「相同 source/target/type 的 ID」建关系——虽然 CI ID 全局唯一，正常不会撞，但约束语义与租户隔离模型不一致；一旦未来引入租户内 ID 或 CI 复制，会立刻变成跨租户阻塞。

**实施结果**

唯一键改为 `(tenant_id, source_ci_id, target_ci_id, relationship_type)`，并显式固定索引名：

```go
index.Fields("tenant_id", "source_ci_id", "target_ci_id", "relationship_type").
    Unique().
    StorageKey("cirelationship_tenant_source_target_type")
```

- **必须写 `StorageKey`（实施中发现）**：Ent 默认名 `cirelationship_tenant_id_source_ci_id_target_ci_id_relationship_type` 有 68 字节，超过 PostgreSQL 63 字节标识符上限。Ent 生成时会加哈希后缀截断成
  `cirelationship_tenant_id_sourc_fccc83bc1db2606c5698b2c471f108f6`，而手写 SQL 里的长名会被 PostgreSQL 截成**另一个**名字。结果是同一个库上出现两个内容相同的唯一索引，`DROP INDEX` 只能删掉其中一个，永远不会收敛。固定短名（40 字节）后两侧逐字一致。回归里同时断言生成名 `<= 63` 字节。
- `make entgen` 后 generated diff 只有 `ent/migrate/schema.go` 一处索引项（名字 + 列顺序），无其他噪声。
- 新增 `migrations/20261206_ci_relationship_tenant_unique.sql`：
  - `LOCK TABLE ci_relationships IN SHARE ROW EXCLUSIVE MODE` 把「重复检测 → 建索引」关进同一个锁窗口；
  - 先检测新唯一键下的重复组，存在即 `RAISE EXCEPTION ... ERRCODE = 'unique_violation'`，**拒绝静默去重**；
  - 再检测越界行：`LEFT JOIN configuration_items` + `IS DISTINCT FROM`，同时覆盖
    (a) `relationship.tenant_id` 与 source/target CI 的 tenant 不一致；
    (b) `tenant_id IS NULL`（`20260614` 在 source CI 缺失时会留下 NULL）；
    (c) CI 记录缺失（LEFT JOIN 后为 NULL）。
    用普通 `<>` 会漏掉 NULL——NULL 在唯一索引里互不相等，等于直接绕过租户唯一键，因此必须 `IS DISTINCT FROM`；
  - 幂等删除旧约束/旧索引后建 `cirelationship_tenant_source_target_type`。
- 新增 `_down.sql`：先检测「同一 `(source, target, type)` 跨租户出现多行」；存在即显式失败，不自动删关系、不改 `tenant_id`；清理后才恢复旧全局唯一索引。
- 与 P0-3 同口径，迁移不写内嵌 `BEGIN/COMMIT`，由 `ApplyMigration` 的托管事务保证原子性。

**为什么现在改也安全**

- Ent `client.Schema.Create` 是 additive，不会删除旧索引；bootstrap 的顺序是 `Schema.Create`（先建新索引）→ `runPostSchemaMigrations`（本文件删旧索引），因此全新库与存量库都收敛到同一个索引。
- 存量数据本来受更严格的旧唯一键约束，所以新唯一键下不可能已有重复；真正需要拦的是越界/NULL 租户行，迁移已 fail-closed。

**回归**

新增 `migration/ci_relationship_tenant_unique_postgres_test.go`（同样要求 `ITSM_INITIALIZATION_TEST_DSN` 指向 `itsm_init_test_<name>`，每例独立 schema 并在结束后删除）：

- `ReplacesGlobalKeyWithTenantScope`：先断言修复前跨租户同构关系被旧键拒绝，跑迁移后两个租户可各自建模同一逻辑关系，同租户重复仍被拒，旧索引消失、新索引列顺序以 `tenant_id` 开头；
- `RefusesCrossTenantRows`：relationship 的 tenant 与 source/target CI 不一致时迁移必须失败且不留下新索引，修数据后可重跑成功；
- `RefusesNullTenantRows`：`tenant_id IS NULL` 的残留行必须被拦下，不能靠唯一索引的 NULL 不等性绕过；
- `RefusesExistingDuplicates`：同租户重复行让迁移报错，且不留半索引；
- `MatchesGeneratedEntSchema`：先断言 generated schema 的索引名与列顺序，再交给 ent 建库，断言数据库里的索引名/列定义与 generated 完全一致、迁移可重复执行；
- `DownRequiresNoCrossTenantDuplicates`：跨租户同构关系存在时 down 拒绝；清理后恢复旧全局唯一索引，且任意租户重复会再次被拒。

**验证（已跑）**

- `go build ./...` 通过；`go vet ./migration/` 0 问题；`gofmt -l` 干净；
- `ITSM_INITIALIZATION_TEST_DSN=... go test ./migration/ -run 'TestCIRelationshipTenantUnique' -count=1` 6/6 通过；
- 同一次运行里 P0-3（4 例）与既有 username 唯一键用例全部通过，互不影响；
- 反向验证（三次，均 `cmp` 逐字恢复后复绿）：
  1. 迁移索引去掉 `tenant_id` → `ReplacesGlobalKeyWithTenantScope` 精确红在「the unique key must start with tenant_id」；
  2. 禁用越界检测（`IF FALSE`）→ `RefusesCrossTenantRows` 与 `RefusesNullTenantRows` 同时红在「An error is expected but got nil」；
  3. 删除 `StorageKey` → `MatchesGeneratedEntSchema` 精确红在「generated index name must match the migration byte for byte」。

**风险**

- 大表上 `LOCK TABLE ... SHARE ROW EXCLUSIVE` + 建唯一索引会阻塞写入；本机/中小部署可接受，超大表应改用 `CONCURRENTLY` 的非事务迁移路径（仓库已支持）。
- 若生产存在越界/NULL 租户关系，迁移会失败，需人工修复后重跑——这是设计行为。

### P0-5 `escalation_matrix` 请求上下文收敛（已实施）

**现状（修复前取证）**

- `handlers/escalation_matrix/escalation_matrix.go`：`store.Load(context.Background(), tenantID)` / `store.Save(context.Background(), tenantID, matrix)`；
- `GetMatrix(tenantID int)` / `SetMatrix(tenantID int, ...)` / `FindNextEscalationLevel(tenantID int, ...)` 都没有 `ctx`；
- `handlers/escalation_matrix/contracts.go` 的 `MatrixService` 同样没有；
- 后果：请求取消/超时后仍继续读库，失去超时控制与 trace，也无法正确携带 `tenantctx`。

**实施结果**

1. `GetMatrix` / `SetMatrix` / `FindNextEscalationLevel` 全部增加 `ctx context.Context` 首参，`MatrixService` 接口同步：
   ```go
   GetMatrix(ctx context.Context, tenantID int) dto.EscalationMatrix
   SetMatrix(ctx context.Context, tenantID int, matrix dto.EscalationMatrix) error
   ```
2. 调用点逐个传递真实 ctx：
   - `handler.go` 的 GET/PUT `escalation-matrices`：`ctx.Request.Context()`；
   - `escalation_service.go` 的 SLA 扫描器：已有的扫描 `ctx`；
   - `GetMatrix` 内部：不再出现 `context.Background()`；
   - `tests/scenarios/scenario5_*` 与域内测试同步。
3. 失败语义（本批同时修正的隐患）：
   - **ctx 已结束**：`GetMatrix` 不再访问 store，直接返回默认矩阵且**不入缓存**；`SetMatrix` 直接返回 `ctx.Err()`，不落库、不更新缓存、不假装成功。
   - **store 读失败**：仍降级默认矩阵（升级是 SLA 兜底，不能停摆），但**不再把默认矩阵写进缓存**。修复前这里会把一次 DB 抖动或一次被取消的请求永久钉成默认值，配置恢复后仍读不到——ctx 透传后这个隐患会从偶发变常态，因此必须一起改。

**明确不改**

- `handlers/dingtalk/context.go`、`handlers/wecom/context.go` 的 `callerContext()` 是**刻意**让审计写入存活于请求取消之后，且 tenantID 显式传入，不属于缺陷。
- `internal/services/priority_matrix_service.go` 的 `GetMatrix/SetMatrix` 是**另一个**服务（影响/紧急度→优先级矩阵），不在本项范围。

**回归（`handlers/escalation_matrix/escalation_matrix_persistence_test.go`）**

- `PassesCallerContextToStore`：用 `context.WithValue` 探针证明 store.Load/Save 收到的是**调用方 ctx**，而不是内部替换的 `context.Background()`；
- `GetMatrixSkipsStoreAfterContextDone`：ctx 取消后 store 读取次数为 0，且仍返回非空默认矩阵；随后正常 ctx 会重新读库并命中持久化值；
- `FindNextEscalationLevelHonorsContext`：覆盖 SLA 扫描器调用点，ctx 结束后不再触发 store 读取；
- `SetMatrixRefusesCancelledContext`：取消的 ctx 返回 `context.Canceled`、不调用 Save、不污染已预热缓存；正常 ctx 才落库；
- `LoadErrorIsNotCached`：读失败返回默认矩阵，但 DB 恢复后必须读到持久化配置（证明降级结果没有被缓存）。

**验证（已跑）**

- `go build ./...` 通过；`go vet ./...` 0 问题；`gofmt -l` 干净；
- `go test ./handlers/escalation_matrix/ -count=1` 全包通过（含新增 5 例）；
- `go test ./tests/scenarios/ -run 'Scenario5|Escalation'` 通过（升级矩阵 3 级/2 级链断言不变）；
- 反向验证（5 次，均 `cmp` 逐字恢复后复绿）：
  1. `store.Load` 改回 `context.Background()` → `PassesCallerContextToStore` 红在「调用方 ctx 未透传」；
  2. `store.Save` 改回 `context.Background()` → 同上精确红在 Save 分支；
  3. 删除 `SetMatrix` 的取消前置检查 → `SetMatrixRefusesCancelledContext` 红在「必须返回 context.Canceled，实际=<nil>」；
  4. 把读失败降级结果改为可缓存 → `LoadErrorIsNotCached` 红在「DB 恢复后仍读到 15，期望 3」；
  5. `FindNextEscalationLevel` 内部改回 `context.Background()` → `HonorsContext` 红在「ctx 已取消却仍读取 store 1 次」。

**存量红（非本批引入）**

- `make docs-gate` 仍红在 C.6.4 `shared_services_go_files = 376 > 基线 375`；
- `go test ./internal/layering/` 的 `TestSPRGatesStayStrongAfterRelocation` 红在「基线缺少 shared_services_go_files=373」——这是测试内钉值（373）落后于基线文件（375）的历史不一致。在干净 detached worktree `fc6061789` 上同样失败，且本批未改动 `scripts/docs-gate/**` 或 `internal/services/**`。

**风险**

- 接口签名变更一次性改完，未保留无 ctx 的兼容重载；后续新增调用点必须传 ctx。
- 取消的写请求返回 `context.Canceled` 而非业务错误码；HTTP 层此时通常已无客户端可回，行为可接受。

---

## 4. 明确降级为非 P0 的项

| 原结论 | 处理 | 理由 |
|:---|:---|:---|
| `incident_number` 改租户维度 | **不改**，只修注释 | 号源是全局 PG 序列，改索引会与生成语义冲突（见 2.3） |
| `permission_definition` 唯一键加 `tenant_id` | **不做**，产品决策 | `tenant_id` 可空 + 共享定义 + 无读取方；直接改会破坏 NULL 去重（见 2.4） |
| `ci_number` 改租户维度 | **不做** | 全局发号器刻意设计，涉及已发编号（见 2.6） |
| `dingtalk/wecom` 的 `context.Background()` | **不改** | 审计需存活于请求取消，且 tenantID 显式传入（见 P0-5） |
| 26 个「有 `*_id` 无 Edge」 | **P2** | 需逐表确认是领域外键、外部 ID 还是 JSON 内引用，不能批量建 Edge |
| `Change`/`Problem` 无 `version` | **P1** | 并发正确性，不属于本批「隔离/约束」 |
| `Change` 无 `Indexes()` | **P1** | 性能问题，不改变安全语义 |
| `internal/services/` 等五层并存 | **P2** | 结构性重构，风险远大于收益 |
| `ServiceRequest.approval_history` JSON | **P2** | 需要数据模型演进，不是 P0 |

---

## 5. 执行顺序与依赖

```
P0-1 软删拦截器单点化
   │  （先做，因为它会改变测试夹具与所有域的读语义）
   ├── P0-3 users.email partial unique
   ├── P0-4 ci_relationships tenant unique
   └── P0-5 escalation ctx
P0-2 写守卫补强（可并行，但 strict 模式必须最后开启）
```

依赖说明：

- P0-1 必须先于 P0-3：P0-3 的正确性依赖 `UserQuery` 软删拦截器**在 web 路径确实生效**；若拦截器接线仍分裂，partial unique 会掩盖真实的读隔离问题。
- P0-2 的 strict 模式必须等 P0-1 完成并盘点完后台作业后再开启。
- P0-4 与 P0-3 都涉及 `make entgen`，建议分开提交，避免 generated diff 混杂。

---

## 6. 每项的统一验收模板

实施每个 P0 时，提交信息与完成报告必须包含：

1. **生产入口链**：`route → handler → service → repository`（或 `worker → command → repository`）。
2. **回归命令与结果**：先窄包，再领域包；明确哪些是存量失败、为什么与本次无关。
3. **反向验证**：临时回退修复，证明新增用例会红；恢复后转绿。
4. **迁移证据**：在真实 PostgreSQL 上跑过迁移 + down；贴出重复检测失败与成功两种结果。
5. **diff 审查**：`git diff --check`，确认无 generated 噪声、无调试代码、无临时白名单。
6. **文档同步**：`CHANGELOG.md [Unreleased]`；若改 API/迁移口径，同步 `docs/api-reference.md` 或 `docs/engineering/`。
7. **能力状态**：明确写「已实现 / 已测试 / 已提交」，不得写成 production-ready 或 customer-accepted。

---

## 7. 完成判定

本计划整体完成需同时满足：

- [ ] Web 路径 11 个软删实体全部不可见，且只有一个非测试注册点；
- [ ] init/seed 路径保持全量可见；
- [ ] 跨租户 `tenant_id` 显式写入在 Create/Update/Delete 全部被拒；
- [ ] `users.email` 软删后可复用、活跃唯一仍受约束；
- [ ] `ci_relationships` 唯一键含 `tenant_id`，跨租户可建同构关系；
- [ ] `escalation_matrix` 不再使用 `context.Background()`；
- [ ] 每项都有修复前红 / 修复后绿的回归证据；
- [ ] 迁移都有 down 文件并在真实 PostgreSQL 验证；
- [ ] `CHANGELOG.md` 与相关文档同步。

未满足上述任一项时，只能声明「部分完成」，不得声明 P0 已关闭。
