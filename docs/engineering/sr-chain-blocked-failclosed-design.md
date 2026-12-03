# 服务申请审批链阻塞 fail-closed 设计（V3.0 第 23 轮）

## 1. 问题：链阻塞被吞成 warning 后降级默认三级（审批绕过）

服务申请（`service_request`）与服务目录同属一个审批引擎：租户级激活审批链经
`ApprovalChainService.ResolveApprovalPlan` 求值，产出 `ApprovalChainEvaluation`
（含 `Blocked` 标志与各层审批人/阈值/fallback 策略）。引擎对「必需层无合格审批人
且策略为阻断（默认 `fallback=block`）」的情形置 `plan.Blocked=true`。

在 SR 域，消费这条结果的代码存在 fail-open 缺口（`handlers/service_request/service.go`）：

- `resolveServiceRequestChain` 把「链阻塞」包装成普通 `fmt.Errorf("审批链存在阻塞层级…")`，
  与「无激活链 / 解析异常」返回的普通 error **在类型上无法区分**；
- `Create` 的调用点用 `perr == nil && plan != nil && len(plan.Levels) > 0` 判断成功，
  其余 `perr != nil` 分支只写一条 `Warnw("审批链解析失败，回退默认三级审批")`，
  既不返回错误也不上抛；
- 随后 `len(approvals)==0` 触发「默认三级审批（manager/it/security）」兜底，
  再由 `enrichApprovalsWithApprovers` 用角色 + `super_admin` 兜底填满审批人。

于是一条配置了指定审批人/会签阈值/fallback 策略的审批链，只要某必需层解析不到人
（绑定不存在的角色、空组、全禁用组、畸形 role 等），就会被静默替换成系统默认三级，
申请照常创建并进入流程——这绕过了配置的审批层级结构、指定审批人、会签阈值与
fallback 策略，是实质性的审批绕过；用户侧只有一条日志，运维不可见。

同一引擎的另一消费方 `handlers/change/service.go:resolveChangeChainPlan` 早已是
正确口径：链存在但阻塞 → `Common.NewBusinessError(ConflictCode, "审批链存在阻塞层级…")`，
调用方 `SubmitChange` fail-closed。**SR 只是没跟上既有的产品决策。**

## 2. 修复：域内哨兵区分「链阻塞」与「无链/解析异常」

最小改动落在 `handlers/service_request/` 域内（零 schema / 零迁移 / 零权限码 /
零路由 / 零新生产文件 / 零新依赖）：

1. 新增包级哨兵 `errApprovalChainBlocked`，作为「激活链存在但必需层无审批人且
   策略为阻断」的域内唯一标识；
2. `resolveServiceRequestChain` 在 `plan.Blocked` 时返回该哨兵（不再用裸 error
   文案比较，避免文案漂移使防线失效）；
3. `Create` 的审批链消费分支首位增加 `errors.Is(perr, errApprovalChainBlocked)`
   判定：命中即返回 `common.NewBusinessError(common.ConflictCode,
   "审批链存在阻塞层级（必需层缺少审批人），请先配置审批人", "")`，直接失败关闭，
   零写入（该分支位于 `Save` 之前）；其余 `perr != nil`（无激活链 / 解析异常）仍走
   原有降级默认三级路径，存量契约不变；
4. 同步 `resolveServiceRequestChain` 的函数注释，明确两类返回的语义。

诊断文案与状态码对齐 change 域，前端/CLI 协议一致；`failServiceRequest` 已按
`common.IsAppError` 分类透传 `appErr.Message`，无需改 handler。

### 为什么不是「契约决策」而是「一致性修复」

- 「无激活链 → 默认三级」是受 `TestCreate_DefaultApprovalLevelsCarrySingleApproverThreshold`
  保护的存量合法契约，本修复完整保留（仅拒绝「链存在但阻塞」）；
- 引擎的 `FallbackAutoApprove` / `FallbackEscalate` 是显式配置语义，前者置
  `Status=satisfied`、`Blocked=false`，本修复不触碰；后者解析到兜底审批人时不阻塞；
- 因此本修复不引入新的产品判断，只是让 SR 与 change 域对齐。

## 3. 安全与兼容性分析

- **权限绕过**：闭合「配置链阻塞 → 降级默认三级 → 绕过审批层级/指定审批人/会签
  阈值/fallback」的绕过链；不新增任何可提权面。
- **租户隔离**：哨兵只由本租户 `ResolveApprovalPlan`（内部强制 `TenantID`）产生，
  不引入跨租户读取；租户隔离由既有引擎保证，本修复不触碰。
- **不自动放行**：不自动创建用户、不自动授予角色、不自动通过审批。
- **存量数据**：只影响新建申请；已按默认三级创建、流程在途的 SR 不被动改写
  （与 change 域修复口径一致）。
- **可用性**：无链租户、显式 `auto_approve`、显式 `escalate` 全部保持原行为；
  只有「配置了链且必需层缺审批人且策略阻断」的提交被拒，并给出可操作诊断。

## 4. 验证证据

三例真实 ent 内存 SQLite 回归（`handlers/service_request/service_request_chain_blocked_test.go`）：

1. `TestServiceRequest_Create_ChainBlockedFailsClosed` — active 链必需层绑
   `no_such_role_xyz` → Create 返回 `BusinessError(ConflictCode)`、文案含「审批人」、
   `created==nil`、`approvalWriteSnapshot` 前后逐字相等（零 SR / 审批行 / 流程实例）。
2. `TestServiceRequest_Create_NoChainStillFallsBackToDefault` — 无链 → 成功、
   `TotalLevels=3`、3 条审批行（防「一律拒绝」假修复）。
3. `TestServiceRequest_Create_FallbackAutoApproveNotBlocked` — 显式
   `fallback=auto_approve` → 成功（防误伤显式配置）。

三例**先在旧代码上跑出红**：首例精确红在 "An error is expected but got nil"，
日志逐字显示 `审批链解析失败，回退默认三级审批` → 三级 `super_admin` 兜底，
构成缺口真实存在的根因证据；另两例旧代码绿，证明用例能区分三条路径。

**两路反向验证**（备份 → 断言式替换 → 跑红 → `cmp` 逐字恢复）：

- 中和 fail-closed 判定（`errors.Is(...)` 改 `false`）→ 仅首例红在 "An error is expected
  but got nil"，另两例仍绿，红点精确落在 fail-closed 分支；
- 「一律拒绝」假修复（`errors.Is(...)` 改 `perr != nil`）→ 仅第二例（无链降级）红，
  证明哨兵精确区分「阻塞」与「无链」，避免破坏存量契约。

全量 `go test -p 2 ./...` exit 0 / FAIL 计数 0；`go vet` 0；CI 版 gofumpt v0.7.0 干净；
`internal/layering` 绿；Gate C.8 0 failures（L.1 124 / L.3 0 / L.5 9）；docs-gate 唯一
失败 C.6 `shared_services_go_files=374>373` 为 origin/main 既有漏账（本批零触碰
`internal/services`，`gate-at-head.sh` 差异段判定一致），PR #172 已登记补账，本批不代调。

## 5. 遗留（另轮，不在本批范围）

- SR 消费方对「plan 有层级但全部 satisfied」的相邻语义漂移（auto_approve 层被
  `enrichApprovalsWithApprovers` 改成真实待审批），属显式配置语义边界，需契约确认；
- 审批链降级仅写 `Warnw`、无告警/审计记录，链被绕过在运维侧不可见；
- `ResolveApprovalPlan` 的「无激活链」为普通 error 无 sentinel，若要更细粒度错误
  分类需改引擎签名（契约变更）；
- 存量已按默认三级创建的在途 SR 不回填/回收。

## 6. 回滚方案

单 commit、无 schema/迁移/权限码/路由变更；回滚只需 revert 该 commit：
`service.go` 的三处改动（哨兵定义、消费分支、注释）与新测试文件一并撤销，
SR 审批链消费即回到降级默认三级的原行为。无数据迁移、无需清理数据库。
