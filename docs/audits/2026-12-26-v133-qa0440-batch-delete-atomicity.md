# V13.3 QA-0440 — 工单批量删除的全有或全无与结果真实性

- 日期：2026-12-26（UTC 15:20–16:20 执行）
- 分支 / 提交：`fix/v133-qa0440-batch-delete-atomic` @ `8b3ce151b`（已 rebase 到 `origin/main@039b1d1e1`）
- 状态：**代码与证据已在本地提交，未推送、未建 PR、未合并、未部署**；人工验收待办
- 缺陷：QA-0440（批量删除部分执行 + 结果失真）
- 本轮唯一实施对象的选择依据见 §2

## 1 结论

`POST /api/v1/tickets/batch-delete` 在 main 上会把「部分软删」报成「整体失败」：响应 409、
`{"code":4090,"message":"操作失败"}`，同时被命中的合法行已经随语句提交。修复后整批拒绝等于
零业务副作用，且响应透传可操作的原因。镜像级实测：同一份仪表，红腿 7 项失败、绿腿 0 项失败。

| 不变量 | 红（main 镜像） | 绿（修复镜像） |
|:--|:--|:--|
| 拒绝批次零软删（Q1） | 违反：工单 1、2 已删 | 满足：1、2、3 均未删 |
| 存在性 oracle 不写库（Q4） | 违反：4、5 已删 | 满足 |
| 重复 ID 不半途删除（Q7） | 违反：8 已删 | 满足 |
| 并发对手先提交时整批回滚（Q9） | 违反：10 已删 | 满足：仅 11（栅栏自身） |
| 被拒请求不留副作用（Q10） | 违反：12 已删 | 满足 |
| 文案透传真实原因（Q2/Q6） | 违反：`操作失败` | 满足：`批量删除未完成：请求 N 条，实际删除 0 条…` |
| 权限层拒绝（Q8） | 满足：403/2003，零写入 | 满足 |
| 租户谓词（Q3） | 满足：他租工单未被触碰 | 满足 |

## 2 开工前集成治理（实测，非文档转述）

- `origin/main` 开工时为 `039b1d1e1`（#439 合并提交），其中已含 **#437 QA-0447 租户生命周期**
  （合并提交 `56f56baa9`）。按任务书「PR 已合并不得重复建立修复分支」，本轮不再为 #437 建分支，
  只做 §3.1 的实测复核（§8）与 P0-B2 的独立证据（§9）。
- **#438 G2 验收报告** 属另一会话产出，本轮未介入其门禁修复。
- `session-ledger.py status`（2026-12-26T16:20Z 复核）：
  `claude-v13-p0b-20261226` claims=0；`claude-v13-g2-spine` 仅认领 `scripts/build-images.sh`；
  本会话 `v133-qa0440-batch-atomic` claims=10。
- 选择 QA-0440 的理由：缺陷为 P1 但直接影响管理员删除动作的真实性（API 与数据库相反），
  且其落点文件当时全部未被认领。**刻意未触碰** `handlers/ticket/service.go` 与
  `internal/services/ticket_service.go`（当时属 `claude-v13-g2-spine`），
  因此「逐项结果返回」与 legacy 路径退役移交而非实施（§10）。

## 3 根因

仓储 `EntRepository.BatchDeleteWithCount` 直接把 `UPDATE … WHERE id IN (…) AND tenant_id = ? AND deleted_at IS NULL`
的影响行数交给上层。该谓词会静默跳过越权、不存在、已软删、重复的 ID，于是：

1. `n < len(ids)` → service 判定失败并返回 409，但语句命中的行**已经提交**（无事务边界）。
2. 文案丢失：`handlers/ticket/handler.go` 原先走 `failTicketOperation`，它只处理 forbidden 与
   `*BusinessError` 之外的分支，最终落到 `common.FailWithErr`。
   `common/response.go:213 FailWithErr` 只从 `classifyError` 取**错误码**，消息使用调用方兜底串，
   因此 `批量删除未完成：请求 N 条…` 被替换成 `操作失败`；
   `common/response.go:392 RespondError` 才会保留 `safeMsg`。

结论：这是「Check-Then-Act + 静默跳过 + 兜底文案覆盖」三层叠加，不是单点漏判。

## 4 修复

- `itsm-backend/repository/ticket/repository_impl.go:623`：`BatchDeleteWithCount` 改为
  `r.Client().Tx(ctx)` 包裹，`n != len(ids)` 时回滚并返回 0；返回值只可能是 0 或 `len(ids)`。
  不加 `SELECT FOR UPDATE`：拒绝靠回滚保证零副作用，命中行的锁由 UPDATE 自身取得；
  并发对手先提交时谓词不再命中，影响行数变小，同样落到回滚分支。
- `itsm-backend/repository/ticket/repository_impl.go:664`：`BatchDelete` 补注释说明其在拒绝时仍返回
  nil（旧调用方语义），需要真实结果必须用 `BatchDeleteWithCount`。
- `itsm-backend/handlers/ticket/handler.go:585`：拒绝分支改用 `common.RespondError`，
  swagger 注释补 `@Failure 409` 并把描述改为「全有或全无（fail-closed）」。
- 生成物：`itsm-backend/docs/{docs.go,swagger.json,swagger.yaml}` 由 `make swagger-gen` 重生成，
  diff 仅含该接口的描述与新增 409 项。
- 发布说明：`.changes/unreleased/cl-20261226-489d22ca.yaml`（Fixed / ticket / QA-0440，PR 字段待回填）。
- 未做：不改权限判定、不改租户谓词、不引入 per-item 响应结构、不回填存量数据。

## 5 单元测试（先 RED 后 GREEN）

| 证据 | 内容 |
|:--|:--|
| `reports/v133/unit/qa0440-red.log` | 修复前 4 项失败：MissingID / CrossTenant / AlreadyDeleted / DuplicateID 的「零写入」断言 |
| `reports/v133/unit/qa0440-green-rebased.log` | rebase 后 `handlers/ticket`、`repository/ticket`、`internal/layering` 全部 `ok` |
| `reports/v133/unit/qa0440-http-contract.log` | 中间态：HTTP 契约测试抓到文案被吞（`"操作失败" does not contain "请求 2 条，实际删除 0 条"`），据此把路由从 `failTicketOperation` 改为 `RespondError` |
| `reports/v133/unit/qa0440-restore-green.log` | 中和实验后按备份还原，三包再次 `ok` |

新增测试均为真实入口：`repository_batch_delete_atomic_test.go`（enttest + 7 场景）与
`batch_delete_http_contract_test.go`（gin router + 真 Handler + 完整 Ent 链，断言 HTTP status、
业务码、DTO 字段与跨租存在性 oracle 的等文案性）。

### 反向中和（两条独立、机制可辨）

- **A 去掉拒绝分支的回滚**（保留「报告 0 条」）：`reports/v133/unit/qa0440-neutralize-a.log` 变红，
  但失败原因是 SQLite `database table is locked: tickets`——未提交事务悬挂所致。
  **该中和不足以证明零副作用断言本身**，仅记录以免被当作有效守卫。
- **B 保留回滚、破坏计数诚实性**（`return n, nil`）：`reports/v133/unit/qa0440-neutralize-b.log`
  精确命中 `…_OnlyCountsRowsItDeleted`、三个 ZeroWrites 以及
  `TestBatchDeleteHTTP_RejectedBatchReportsConflictWithRealMessage`，报错为
  `"批量删除未完成：请求 2 条，实际删除 1 条…" does not contain "请求 2 条，实际删除 0 条"`，
  其余测试保持绿色。中和后由 `/tmp/qa0440-repository_impl.go.bak` 还原（`git status` 干净）。

## 6 真实 HTTP + PostgreSQL 双腿验收

隔离栈（不复用任何他人资源）：网络 `itsm-v133-net`，容器 `v133-pg` / `v133-redis` / `v133-api`，
宿主端口 127.0.0.1:15459 / 16399 / 18116，每腿从零重建（bootstrap-only 容器 migrate+seed，
API 容器关闭自动迁移）。仪表 `reports/v133/flow_qa0440.py` 每项同时记录 HTTP 状态、业务码、
响应文案与数据库落库标志，双腿共用同一份脚本。

并发场景不用 sleep 猜时序：`pg_advisory_xact_lock(6133)` + 栅栏内 `UPDATE tickets SET deleted_at=now()`，
探针轮询 `pg_locks` 观察到 `ExclusiveLock` 后才发请求；栅栏自身的落库效果单独断言
（`Q9-barrier-effect` 双腿均 PASS，未观察到时脚本判 NOT_RUN 而不归因产品）。

红腿（`reports/v133/red-flow.log`，`fails=7`）与绿腿（`green-flow.log`，`fails=0`）的逐场景
数据库事实已列在 §1 表格。审计面度量：`audit_logs` 按 `path like '%batch-delete%'` 计数
红 8→9、绿 8→9（每次请求含被拒请求各留一行），总行数红 58→62、绿 62→66。

## 7 镜像来源证明

| 腿 | tag | IMAGE_ID | label `itsm.git-sha` | 构建上下文工作树 | 构建 UTC | `BIN_SHA` | `M_ATOMIC_EN` | `M_CONFLICT_BASE` |
|:--|:--|:--|:--|:--|:--|:--|:--|:--|
| 红 | `itsm-backend:v133-red-039b1d1e1` | `sha256:423127a62fd5…66dae990` | `039b1d1e147f…` | `/private/tmp/itsm-v133-base`，dirty 0 | 15:40:52–15:41:01 | `31a35881532672fb0293f40073ab9ccd` | 0 | 1 |
| 绿 | `itsm-backend:v133-green-8b3ce151b` | `sha256:47da5ce03489…4a294c6880` | `8b3ce151bb02…` | `.worktrees/v133-qa0440`，dirty 0 | 15:41:01–15:44:50 | `771fc2b38dd945d44591c7d9a3676f42` | 1 | 1 |

标记取自容器内 `/app/main`，用 `LC_ALL=C grep -c -a`（`strings` 不输出中文会造成假 0）。
两点如实说明，避免误读：

- 红镜像 `CREATED=15:27:47Z` 早于本次构建起点 `15:40:52Z`：BuildKit 全层命中缓存保留了旧时间戳。
  因此来源判定依据是 label + `BIN_SHA` + 标记计数，而非 tag 名或时间戳。
- `M_ATOMIC_ZH`（中文注释串）双腿皆为 0：注释不进二进制。有效标记是英文错误串
  `begin batch delete tickets`（仅绿镜像为 1）。

## 8 #437 租户生命周期复核（任务书 §3.1 六项）

脚本 `reports/v133/probe_tenant.py`，对红绿两镜像各跑一次，判定完全一致（本修复不影响租户域）。

| 场景 | 实测 | 判定 |
|:--|:--|:--|
| PUT 直写 `deleted` 绕过删除守卫 | 409/4090，DB 仍 `active` | 守卫生效 |
| 创建时声明 `deleted` | 400/1001 | 拒绝 |
| `deleted` 终态不可恢复 | DELETE→200 后 `deleted`；PUT `active`→409，DB 仍 `deleted` | 守卫生效 |
| 系统默认租户保护 | PUT `/tenants/1/status` suspended→409，文案「系统默认租户不允许暂停或过期」 | 生效 |
| 跨租户状态变更 | B 租管理员改 A 租→403/2003，A 仍 `active` | 拒绝 |
| 非活跃租户禁止登录 | suspended 登录被拒（「所属租户已被暂停、过期或删除…」），恢复 active 后登录 OK | 生效 |
| 真实用户存在时 DELETE | 409，DB `active` | 拒绝 |

前端租户表单核对（`itsm-frontend/src/app/(main)/admin/tenants/page.tsx`）只提供状态过滤与
终态只读展示，未把 `deleted` 作为可选项写入，与后端一致；本轮未改前端。

## 9 P0-B2 并发一致性 — 确定性证据（未修复，移交）

任务书 §4 要求用真实 PostgreSQL 与确定性事务栅栏证明 `internal/services/tenant_service.go` 的
Check-Then-Act。证据（红腿 `red-tenant5.log`、绿腿 `green-tenant.log` 结论相同）：

- 新租户 38（绿腿：10）仅有 `system-baseline-*` 账号，删除守卫只看真实用户。
- 栅栏会话内 `pg_advisory_xact_lock(6140)` + `INSERT INTO users …`（真实用户
  `pbt8race…`，显式 `id` 因该列无 DB 默认值、由应用侧分配）后 `pg_sleep` 挂起未提交。
- 观察到咨询锁后发 `DELETE /tenants/38` → **HTTP 200**，`tenants.status` 变为 `deleted`。
- 栅栏提交后：`users` 中存在 `active=true` 的真实用户 `1061/pbt8race…/tenant=38`，
  即**已删除租户下遗留活跃用户**（孤儿）。

因此 P0-B2 的竞争窗口在真实入口下可确定性赢得，`DeleteTenant` 仍为「查询计数 → 无条件 UPDATE」，
无事务、无锁协议。该文件属租户域（`claude-v13-p0b-20261226`），本轮不实施修复，避免双实现；
建议的收口方向：把「真实用户计数 + 终态写入」置于同一事务并采用与用户创建方一致的锁顺序，
存量孤儿数据只做只读统计、不做未经审批的回填。

## 10 其他实测发现（移交清单）

1. **`deleted` 仍被声明为合法创建/更新状态**：`itsm-backend/dto/tenant_dto.go:11`（创建）、
   `:31`（更新）、`:50`（列表过滤）的 `oneof=active suspended expired deleted` 与运行时拒绝
   （§8 前两项）矛盾——契约漂移属实，需与租户生命周期收口同批处理，并同步 Swagger 与前端表单。
2. **租户 handler 吞掉 service 的真实原因**：`handlers/tenant/handler.go` 的
   54/141/218/257/305/347/393/407 全部走 `common.FailWithErr`，而
   `validateTenantStatusChange` / `DeleteTenant` 已返回带可操作文案的 `*BusinessError`
   （`internal/services/tenant_service.go:45-66`、`:425-468`）；
   §8 中带真实文案的拒绝都来自 `blockIfLockingSystemTenant` 这类直接 `common.Fail` 路径。
   与 QA-0440 属同一缺陷类，改法同为改用 `common.RespondError`。
3. **`internal/services/ticket_service.go` 的 legacy 批量删除路径**（`BatchDelete` 不返回受影响行数）
   与域包实现并存；按 §2 归属未动，建议随双实现清理一并退役。
4. **登录限流干扰夹具**：租户基线轮询期间出现 `4290 登录请求过于频繁`，属仪表噪声而非产品缺陷；
   脚本在限流后重试成功，未据此下任何产品结论。

## 11 仪表自身的修正记录

首版 `flow_qa0440.py` 把 `psql -At -F'|'` 的多行输出按 `|` 整体切分，多行结果解析为空，导致
Q1/Q5/Q9/Q10 误报 `deleted=[]`、把红腿的写侧缺陷错标成 `DEFECT_ABSENT`。发现依据是直接对
`v133-pg` 执行 `select id, tenant_id, title, status, deleted_at is not null from tickets` 的转储
与脚本报表不一致。修正为「先按行切、再按字段切」并逐项输出 DB before/after 字典，
同时把审计列探测改为真实存在的 `audit_logs.path`，然后**红绿双腿全部重跑**。
T8 也同理修正：首版 `insert_user_sql` 因未覆盖 `id/created_at/updated_at` 而 NOT_RUN，
第二次运行又因在语句内用 `max(id)+1` 与租户基线初始化抢号而 `duplicate key users_pkey`——
两次都没有把失败归因给产品，改为脚本侧预算 `max(id)+1000` 并在写入失败时判 NOT_RUN。

## 12 未执行与边界

- 未推送、未建 PR、未合并、未部署、未打 tag；`8b3ce151b` 仅存在于本地 worktree。
- 前端无改动，故未跑 Jest / type-check / `lint:antd`。
- 存量工单数据未做任何回填或修复（需人工审批）。
- QA-0438 的绑定优先级收口需产品决策，本轮只交付根因校正叙述与守卫保留，未改绑定选择逻辑。

## 13 复现命令

```bash
# 镜像（红=main，绿=本分支 HEAD）
bash reports/v133/build.sh                       # 记录 SHA / IMAGE_ID / 工作树状态
bash reports/v133/run.sh red                     # 起隔离栈 → flow_qa0440.py red
python3 -I reports/v133/probe_tenant.py red      # §8 + §9
bash reports/v133/run.sh green                   # 同一仪表重跑绿腿
python3 -I reports/v133/probe_tenant.py green

# 单测与静态检查
cd .worktrees/v133-qa0440/itsm-backend
go test -count=1 ./repository/ticket/ ./handlers/ticket/ ./internal/layering/
GOFLAGS=-p=1 GOMAXPROCS=2 go build ./... && go vet ./repository/ticket/ ./handlers/ticket/
make swagger-gen
```
