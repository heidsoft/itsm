# V13.1 P0-B1 租户生命周期一致性 — 复现、修复与生产镜像复验（QA-0447）

- 日期：2026-12-26
- 章程：CloudMesh ITSM V13.1 — 租户生命周期与统一授权治理专项（P0-B1 首选）
- 缺陷编号：QA-0447（本轮唯一新编号；QA-0446 为上一轮 P0-A，见 PR #435）
- 分支：`fix/v130-sr-approval-fail-closed`（worktree `g1-rate-limit-config`）
- 代码提交：`867c392e1` fix: 租户生命周期统一状态机与登录租户状态校验（QA-0447，V13.1 P0-B1）
- 验证镜像：`itsm-backend:p0b-fix-867c392e1` / `itsm-frontend:p0b-fix-867c392e1`（本地生产镜像构建，未推送、未部署任何远程环境）
- 复验栈：docker compose 项目 `itsm-v13-mainline`（backend 127.0.0.1:18093，独立卷 `itsm-v13-mainline_pg_data`，override 明确钉死非生产卷）
- **判定：PASS（8/8 场景 + 3 控制组全过；2 项既有观察项登记，不阻塞本轮）**

---

## 一、缺陷清单（运行时复现，非静态推断）

复现环境与复验环境相同（itsm-v13-mainline 栈 + 真实 PostgreSQL 17 + 真实 HTTP 链路：CSRF 双提交 Cookie 认证）。以下「修复前」行为取自本轮复现（镜像 `p0a-fix-fc677c267`，即 P0-A 修复后的主干基线）。

### 缺陷 A：普通更新入口绕过「仍有用户拒绝删除」守卫

- 复现：`PUT /api/v1/tenants/:id` body `{"status":"deleted"}` 对**有 10 名真实用户**的租户 → `200`，`tenants.status` 被直写 `deleted`，用户原封不动留在租户里。
- 变体：**租户管理员（非平台超管）对自己租户**同样 200（缺陷不限于超管路径）。
- 同入口 `{"status":"bogus"}` 任意字符串直写 `tenants.status`（服务层无白名单，DTO binding `oneof=active suspended expired deleted` 反而把 `deleted` 当合法值放行）。
- 根因：`internal/services/tenant_service.go` 的 `UpdateTenant` 对 `req.Status` 无任何校验直写；删除守卫（用户计数检查）只存在于 `DeleteTenant` 专用路径。
- 变体缺陷 D：`POST /api/v1/tenants` 带 `"status":"deleted"` 创建即删除，同样绕过守卫与审计语义（`defaultTenantStatus` 直接接受）。

### 缺陷 B：deleted 终态可双入口非法恢复 + 重复删除 200

- B1 复现：`tenants.status='deleted'` 的租户经普通 `PUT /tenants/:id {"status":"active"}` → `200`，非法复活。
- B2 复现：同一租户经专用接口 `PUT /tenants/:id/status {"status":"active"}` → `200`（service 层白名单 `active/suspended/expired` 只校验目标值，不校验当前值）。
- B3 复现：对已 `deleted` 租户重复 `DELETE /tenants/:id` → `200`（二次软删 + 重复审计写入；无幂等拒绝）。
- 根因：生命周期「当前态 → 目标态」无统一状态机，三个写入口（PUT、PUT /status、DELETE）各自为政。

### 缺陷 C：登录入口不校验租户生命周期

- 复现：`deleted` 租户的在职用户 `POST /api/v1/auth/login` → `200` 正常签发会话 Cookie；`auth/me`（r 层，不经 TenantMiddleware）对旧会话继续 200；业务 API 才被 TenantMiddleware 403 (2003) 拦截。
- 影响：凭证签发与租户生命周期脱钩——租户被删除/暂停/过期后，存量用户仍可换取新会话。
- 根因：`handlers/common/service.go` Login 仅校验 `user.active`，从不读 `tenants.status`。

## 二、修复设计（统一状态机，零权限扩大）

单点收口：`internal/services/tenant_service.go` 新增

```go
func validateTenantStatusChange(current, target string) error
```

契约（HTTP 语义，经既有 `common.NewBusinessError` + `FailWithErr/classifyError` 透传状态码）：

| 输入 | 结果 | 语义 |
|---|---|---|
| `target == "deleted"` | 409 | 走错门的删除请求：删除必须经 `DELETE /tenants/:id`（带用户守卫+审计） |
| `target ∉ {active,suspended,expired}` | 400 | 纯参数错误（HTTP 边界 binding 先拦，service 层纵深防御） |
| `current == "deleted"`（目标合法） | 409 | 终态不可恢复 |
| 其余 | 放行 | 合法流转保留（suspended→active 恢复、→expired 到期等） |

接入点（四个写入口同源过状态机）：

1. `UpdateTenant`（PUT /tenants/:id）：`Exist` 改 `First` 加载实体；`current=="deleted"` → 409 禁止一切修改；`req.Status` 过状态机。
2. `UpdateTenantStatus`（PUT /tenants/:id/status）：`First` 加载 + 状态机（替换原本地目标值白名单）。
3. `DeleteTenant`：`First` 加载；`current=="deleted"` → 409 幂等拒绝（不再重复刷审计）；既有用户守卫原样保留。
4. `CreateTenant`：`defaultTenantStatus(req.Status)=="deleted"` → 400（创建即删除拒绝）。

登录收口（`handlers/common/service.go` + `handlers/common/handler.go`）：

- 新增哨兵 `ErrLoginTenantInactive`；Login 在凭证/active 校验后加载租户实体：
  - `tenants.status != "active"` → 记 `LOGIN_FAILED` 审计 + `ErrLoginTenantInactive`；
  - handler 映射为 **403 (2003)「所属租户已被暂停、过期或删除，禁止登录，请联系管理员」**（fail-closed 文案）；
  - 租户 NotFound → `invalid credentials`（不泄漏存在性）；基础设施故障 → `ErrAuthInfrastructure` 分口径（QA-0360 同源约定）。
- 权限不扩大：`ensureTenantScope`（跨租户 403）、`blockIfLockingSystemTenant`（系统租户 409）、TenantMiddleware 运行时 fail-closed 全部原样保留。

## 三、TDD 证据（RED → GREEN）

### 单元测试（真实 gin Router/Handler + enttest）

`handlers/tenant/tenant_lifecycle_state_machine_test.go`（8 例）+ `handlers/common/login_tenant_lifecycle_test.go`（2 例）。

**修复前（RED）**：缺陷测试按 bug 行为断言 → 6 红 / 3 控制绿（控制组证明夹具本身可走通合法路径）：

```
--- FAIL: TestUpdateTenant_RejectsDeletedStatusOnTenantWithRealUsers   (A)
--- FAIL: TestUpdateTenant_RejectsRevivingDeletedTenant               (B1)
--- FAIL: TestUpdateTenantStatus_RejectsRevivingDeletedTenant         (B2)
--- FAIL: TestUpdateTenant_RejectsInvalidStatusValue                  (C)
--- FAIL: TestCreateTenant_RejectsDeletedStatusAtCreate               (D)
--- FAIL: TestDeleteTenant_RejectsAlreadyDeletedTenant                (B3)
--- PASS: TestUpdateTenantStatus_RejectsDeletedViaStatusEndpoint / RejectsCrossTenantWrite（既有防线）
--- PASS: TestDeleteTenant_RejectsCrossTenant / AllowsEmptyTenantDeletion（控制组）
```

**修复后（GREEN）**：

```
GOFLAGS=-p=1 GOMAXPROCS=2 go test ./handlers/tenant/ ./handlers/common/ -run '...' -count=1
ok  itsm-backend/handlers/tenant   0.763s
ok  itsm-backend/handlers/common   0.300s
```

（说明：C 例期望由 RED 时的 409 修正为 400——垃圾值是纯参数错误，与 target=deleted 的「走错门删除 409」语义区分；该修正在实现契约评审时定案，测试与实现同步更新。）

### 全量回归

```
go test ./handlers/tenant/ ./handlers/common/ ./internal/services/ -count=1
ok  itsm-backend/handlers/tenant      0.886s
ok  itsm-backend/handlers/common      1.997s
ok  itsm-backend/internal/services  106.884s
```

### 门禁

- `go build ./...` → OK（FINAL_BUILD_OK）
- `go vet ./handlers/tenant/ ./handlers/common/ ./internal/services/` → 干净
- `gofmt -l`（三目录）→ 干净
- `scripts/parallel/gate-at-head.sh`（Gate C.6 产品漂移守卫）→ `0 FAIL, 0 WARN, 0 WAIVED`
- changelog 分片 `.changes/unreleased/cl-20261226-561c974c.yaml`（Fixed/workflow/QA-0447）→ `validate.js PASS`（101 分片全量校验）
- ledger：`claude-v13-p0b-20261226` 认领 6 文件，`check --commit` PASS 后提交（无 --no-verify）
- **CI 补课（PR #437 首轮 CI）**：`internal/layering` 读面护栏棘轮 `TestReadFaceEnrichmentScopeRatchet` FAIL——本簇向 `handlers/common/service.go` 插入 24 行登录校验，使 `GetUserTenants` 的 Get 调用自 :356 平移至 :380（指纹 `c69f27777…` 不变、代码未改）。处置：`internal/layering/testdata/user_enrichment_exceptions.tsv` 行位平移并在 reason 注明平移来源；本地复跑 `go test ./internal/layering/` → ok。教训：改共享 handler 文件后，本地回归必须包含 `internal/layering` 等行位敏感护栏包，已入记忆。

## 四、生产镜像运行时复验（八场景矩阵）

镜像 `p0b-fix-867c392e1`，栈 `itsm-v13-mainline`，全部经真实 HTTP（Cookie+CSRF 双提交）+ DB 状态核对（psql 只读核对，夹具造数仅限本验证栈独立卷，零生产触碰）。

| # | 场景 | 修复前主线 | 修复后实测 | DB 副作用核对 | 判定 |
|---|------|-----------|-----------|--------------|------|
| S1 | 超管 PUT 有用户租户 `status=deleted` | 200 软删除 | **409** | tenant 37 仍 active，用户 2 名原封 | PASS |
| S1b | 租户管理员（非超管）对自己租户 PUT `deleted` | 200 | **409** | tenant 2 仍 active | PASS |
| S2 | 专用 `PUT /tenants/:id/status` 目标白名单 | 400 | 400（保持） | — | PASS |
| S3 | deleted 经普通 PUT 恢复 active（B1） | 200 | **409** | 仍 deleted | PASS |
| S3b | deleted 经专用接口恢复 active（B2） | 200 | **409** | 仍 deleted | PASS |
| S3c | 重复 DELETE 已删租户（B3） | 200 | **409** | 单次删除语义 | PASS |
| S4 | 跨租户 PUT/DELETE（租户2 管理员 → 租户37） | 403 | 403 `无权限操作其他租户` | — | PASS |
| S4b | 本租户 GET（控制组） | 200 | 200 | — | PASS |
| S5 | 系统默认租户 DELETE / 锁定写 | 409 | 409（文案完整保留） | tenant 1 仍 active | PASS |
| S6 | 空租户合法 DELETE（控制组） | 200 | 200 | deleted 正常落库 | PASS |
| S7 | 非 active 租户用户登录（suspended/expired/deleted 三态） | 200 签发 | **403** `所属租户已被暂停、过期或删除，禁止登录` | `LOGIN_FAILED` 审计 ×3（audit_logs id 621-623） | PASS |
| S7b | active 租户用户登录（控制组） | 200 | 200 | LOGIN_SUCCESS id 620 | PASS |
| S8 | PUT `status=bogus` | 200 直写 | **400** | 零副作用 | PASS |
| S9 | 创建即删除（POST `status=deleted`） | 200 | **400** | 租户未创建（count=0） | PASS |

补充验证：`DELETE` 有用户租户 → 409（既有用户守卫未回退，S1 组 B0 步骤）。

### 实际命令样例（复验现场）

```bash
# 登录（Cookie+CSRF 双提交）
CSRF=$(curl -s -c "$JAR" "$STACK/api/v1/csrf-token" | python3 -c "…data.csrfToken…")
curl -s -b "$JAR" -c "$JAR" -H "X-CSRF-Token: $CSRF" -d '{"username":"admin",…}' "$STACK/api/v1/auth/login"

# S1：期望 409
curl -s -X PUT -b "$JAR" -H "X-CSRF-Token: $CSRF" -H "Content-Type: application/json" \
  -d '{"status":"deleted"}' "$STACK/api/v1/tenants/37"
# → {"code":4090,"message":"操作失败"} HTTP=409；psql 核对 tenants 37 仍 active

# S7：期望 403（deleted 租户用户）
curl -s -b "$SJAR" -H "X-CSRF-Token: $SCSRF" -d '{"username":"lc_s8_user",…}' "$STACK/api/v1/auth/login"
# → {"code":2003,"message":"所属租户已被暂停、过期或删除，禁止登录，请联系管理员"} HTTP=403
```

## 五、观察项（既有问题，本轮不修，供后续轮次认领）

1. **FailWithErr 文案退化（既有）**：`common.FailWithErr` 走 `classifyError` 后**恒用 handler 的 publicMsg**（如「操作失败」），`BusinessError.Message` 的可行动文案（「删除租户请走 DELETE /tenants/:id」等）不会透出。S1/S3/S3b/S3c 的 body 均为「操作失败」。这是 `common/response.go:213` 层的既有行为，影响所有用 BusinessError 的 handler；建议单独缺陷簇统一修（涉及公共响应层，不在租户簇内夹带）。
2. **限流器 Redis 故障切换放大（G1 相关，供限流窗口参考）**：复验期间观测到 Redis 短暂不可用窗口内，全局限流切 10/min 严格 in-memory fallback（`router/router.go` 故障收紧语义，符合「禁止故障放行」红线），宿主侧浏览器轮询（HeadlessChrome）叠加验证请求即触发整 IP 429。行为正确但值得在限流可配置化（QA-0435）中评估故障窗口的用户体验参数。
3. **并行栈容器名/端口争用（环境风险）**：复验期间并行会话的 `qa0437` compose 项目与本栈共用 `itsm-*-prod` 系容器命名与 18093 端口位，双方一度互相干扰（崩溃循环、日志随容器重建丢失）。建议各窗口使用独立 `-p` 项目名 + 独立 override 端口段（本轮 override 已是独立端口/卷，争用来自对端）。

## 六、剩余风险与后续

- **P0-B2（下一簇，分开提交）**：`DeleteTenant` 仍是 check-then-act（First→用户计数→SetStatus 无事务），并发窗口内用户插入可逃过守卫；章程要求确定性屏障验证后事务化。
- **P0-B3**：`get_ci_tickets` / `ListCITickets` 跨域授权矩阵，未在本轮触碰。
- **存量数据**：复验栈内由复现产生的 `deleted` 租户（id 37/38/39 等）仅存在于一次性验证卷 `itsm-v13-mainline_pg_data`，非生产数据，无需回填审批；生产库是否有历史「带用户 deleted 租户」需只读统计后另行审批（本轮未触碰生产）。
- 前端兼容性：409/400 语义变化不改响应信封结构（`{code,message,data}`），前端仅多出可渲染错误文案路径，无字段增删。

## 七、结论

P0-B1 缺陷簇（A/B/C + 变体 D）在真实 HTTP+PG 环境复现、TDD 修复（RED→GREEN→全量回归）、生产镜像八场景+控制组复验全部通过。统一状态机以单一函数收口四个写入口，合法流转（暂停/恢复/过期/空租户删除/跨租户隔离/系统租户保护）全部保留。代码已提交 `867c392e1`，PR 待用户授权后开出/合并；不自行合并、不发布版本、不部署线上。
