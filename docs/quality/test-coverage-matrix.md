

## r151 执行记录（QA-0384 审批组四条写路径租户谓词收口）

> 隔离树 `.worktrees/r151-group-write-tenant`，基线 `origin/main@7df5c9312`（未合并、未部署）。

| 判据 | 命令/口径 | 结果 |
|:---|:---|:---:|
| 判别用例（修复前） | `go test ./handlers/group -run 'Test(UpdateGroup\|DeleteGroup\|AddUserToGroup\|RemoveUserFromGroup)WriteCarriesTenantScope' -count=1 -v` | FAIL（4 例精确红：`An error is expected but got nil`；本租正控制绿） |
| 判别用例（修复后） | 同命令（含 `TestGroupWritesSameTenantStillSucceed`） | PASS（5/5，0.36s） |
| 反向注入 A（只摘 UpdateGroup 写侧 `Where`，`MATCH_COUNT=1`） | 同命令 | FAIL（仅 `TestUpdateGroupWriteCarriesTenantScope` 红） |
| 反向注入 B（只摘 DeleteGroup 写侧 `Where`） | 同命令 | FAIL（仅 `TestDeleteGroupWriteCarriesTenantScope` 红） |
| 反向注入 C（只摘 AddUserToGroup `Where`+`SetUpdatedAt`） | 同命令 | FAIL（仅 `TestAddUserToGroupWriteCarriesTenantScope` 红） |
| 反向注入 D（只摘 RemoveUserFromGroup `Where`+`SetUpdatedAt`） | 同命令 | FAIL（仅 `TestRemoveUserFromGroupWriteCarriesTenantScope` 红） |
| 探针 E（保留 `Where`、仅摘 `SetUpdatedAt`） | 同命令 | PASS（假绿 → 证明 ent 纯边更新跳过谓词，`SetUpdatedAt` 不可省） |
| 逐字恢复 | `cp` + `cmp` vs FIXED 备份 | BYTE_IDENTICAL，SHA256 `5720da3ae50233ebd2f76f9d924bbb28ac1be74b51aa45dfb01cbf0829384b14` |
| 整包回归 | `go test ./handlers/group ./internal/layering -count=1` | PASS（group 2.098s / layering 4.062s；TSV 行号指纹 75:3→76:3） |
| 全 handler 包回归 | `go test ./handlers/... -count=1` | PASS（EXIT=0，12m22s） |
| 静态门禁 | `bash scripts/static-gates/check-repo-go-quality.sh` | PASS（gofumpt v0.7.0 / vet / build 两模块） |
| 判据口径 | 真实 ent + enttest SQLite 内存库（`_fk=1`），两租户 + A 租用户 + A 租组；ent Query 拦截器在读与写之间迁组，确定性复现 TOCTOU | 未执行 Playwright / 真实 PG 并发 / 场景 A–G（无隔离栈授权） |

## r167 执行记录（QA-0388 Workflow 节点分配规则事务作用域）

> 隔离树 `.worktrees/r167-workflow-ticket-closure`，基线 `origin/main@299a5e9ab`（未合并、未部署）；零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更，零新增 `internal/services` 生产文件。

| 判据 | 命令/口径 | 结果 |
|:---|:---|:---:|
| 判别用例（修复前） | `go test ./internal/services -run '^TestQa0388CompleteTaskUsesTxClientForAssignmentRule$' -count=1 -v` | FAIL（3.08s，`查询分配规则失败: context deadline exceeded`，`创建用户任务失败: context deadline exceeded`） |
| 判别用例（修复后） | 同命令 | PASS（0.06s；下一节点 assignee=200，assignmentSource=assignment_rule） |
| 反向注入 | 把 `getAssigneeFromDBRules` 的 `txc.TicketAssignmentRule.Query()` 改回 `e.client...`（可编译，`MATCH_COUNT=1`） | 同用例 FAIL（精确红：3s deadline）；`cp`+`cmp` vs FIXED 恢复 BYTE_IDENTICAL |
| 真实 PostgreSQL 17 | `ITSM_BPMN_ASSIGNEE_DSN=... go test ./internal/services -run '^TestQa0388PostgresCompleteTaskUsesTxClientForAssignmentRule$' -count=1 -v` | PASS（2.80s；专用隔离库 `itsm_r167_test`，池容量=1，下一节点 assignee=200；无 DSN 时 SKIP，绝不用 SQLite 冒充） |
| 包级回归 | `go test ./internal/services -count=1` | PASS（154.205s，EXIT=0） |
| 编译与静态检查 | `go build ./... && go vet ./...`；`bash scripts/static-gates/check-repo-go-quality.sh` | PASS（13m21s，无输出）；repo-go-gate PASS（gofumpt v0.7.0 / vet / build 两模块） |
| 产品门禁 | `bash scripts/parallel/gate-at-head.sh --drift` | PASS（判定行一致，C.6.4 棘轮不变：shared_services=388 / handlers_dirs=71 / frontend_pages=173） |
| docs-gate | `CHANGIE_BIN=... CHANGELOG_BASE_REF=origin/main bash scripts/docs-gate/run-all.sh --strict` | PASS 9/9（修正分片 ID 格式后；CHANGELOG 生成 sha256 `b5845bd974746d2e…`） |
| Playwright / 部署 | — | NOT_RUN/BLOCKED（本轮为后端事务边界修复，零前端/路由变更；未取得部署与浏览器验收授权，不复用其他分支过期证据） |

- 业务闭环载体：`TestQa0388PostgresCompleteTaskUsesTxClientForAssignmentRule` 走真实 `CustomProcessEngine.CompleteTask` 生产入口，在事务内推进两节点流程并断言下一节点分配结果，非 mock service / 未接线 helper。

## QA-0377 自动化规则创建人（PR #362）

在 itsm-backend 下运行 `go test ./internal/services ./handlers/automation_rule -run '^Test(AutomationRuleCreatorTenantScope|CreateAutomationRuleTenantScope)$' -count=1 -v`。
本地组合验证通过（Gin 测试上下文、Ent、SQLite）。同租户创建成功，伪造字段不生效，跨租户及缺少租户分别返回 403 和 401 且零写入。软删除及跨租户创建人不返回身份。未验证生产认证链。

## r130 执行记录（QA-0370 工单通知收件人跨租身份泄漏）

> 隔离树 `/private/tmp/itsm-r130-notif-tenant`，基线 `origin/main@1120e34f957c`（未合并、未部署）。

| 判据 | 命令/口径 | 结果 |
|:---|:---|:---:|
| 判别用例（修复前） | `go test ./internal/services -run '^TestListTicketNotifications_NoCrossTenantRecipientLeak$' -count=1 -v` | FAIL（精确红：`"&{ID:3 Username:LEAK-Stranger-B ... Email:stranger-b-r130@example.com ... TenantID:2}" should not contain "LEAK-Stranger-B"`） |
| 判别用例（修复后） | 同命令 | PASS（1/1，0.09s） |
| 反向注入 A（只摘 `WithUser` 租户谓词，`MATCH_COUNT=1`） | 同命令 | FAIL（同一负例精确红，兜底固定仍绿） |
| 反向注入 B（只把兜底退回裸 `User.Get`，`MATCH_COUNT=1`） | 同命令 | FAIL（同一负例精确红，eager 固定仍绿） |
| 逐字恢复 | `cp` + `cmp` vs FIXED 备份 | BYTE_IDENTICAL，SHA256 `cc106fa32dcd3c4b09ce3836794bafc1fb5cbffdc2d4457ae2b5fdc141eda83e`；裸 `User.Get(ctx, notification.UserID)` / 无谓词 `WithUser()` 哨兵 0 |
| 包级结果 | `go test ./internal/services -count=1` | 见 `output/v65-r130-commercial-quality-report.md` |
| 判据口径 | 真实 ent + SQLite 内存库（`cache=shared&_fk=1`），两租户 + 一工单 + 两条通知（脏引用/正控制）；admin 角色可见全量 | 未执行 Playwright / 真实 PG / 场景 A–G（无隔离栈授权） |

## r139 执行记录（QA-0374 读面富化裸主键反查静态棘轮守卫）

**更新（da23fc4a6）** 运行 `go test internal/layering/read_face_enrichment_scope_guard_test.go -count=1 -v` 通过。9 类关联，34 处历史例外。隔离叠加 #357、#361、#362 后旧清单失败，移除 9 处并核对两处行号后 25 处通过。

### 初版历史记录（已被上述实现取代）


> 隔离树 `/private/tmp/itsm-r139-enrichment-guard`，基线 `origin/main@29eb9a34d`（rebase 后；未合并、未部署）。

| 判据 | 命令/口径 | 结果 |
|:---|:---|:---:|
| 守卫三例（修复后） | `go test ./internal/layering -run 'TestReadFaceEnrichment' -count=1 -v` | PASS（3/3，0.491s；全仓扫描 494 文件 / 14 命中文件 / 23 命中，基线 23） |
| 反向注入 A | 中和 `User.Get` 正则为 `User\.Get\(NEVER`（可编译，`MATCH_COUNT=1`） | FAIL（`bare-call hits = 2, want 3`），`cp`+`cmp` 逐字恢复 BYTE_IDENTICAL |
| 反向注入 B | 中和 `WithUser|WithUploader` 正则（可编译，`MATCH_COUNT=1`） | FAIL（`bare-call hits = 1, want 3`），`cp`+`cmp` 逐字恢复 BYTE_IDENTICAL |
| 反向注入 C | 向 `internal/services/ticket_workflow_service.go` 追加一条真裸 `c.User.Get(ctx, id)` 调用 | FAIL（`unscoped read-face user enrichment grew to 24 (baseline 23)`），`cp`+`cmp` 逐字恢复 BYTE_IDENTICAL |
| 反向注入 D | 跳过 `stripGoComments`（注释串重新计入，可编译，`MATCH_COUNT=1`） | FAIL（`scoped-call fixture hits = 2, want 0`），`cp`+`cmp` 逐字恢复 BYTE_IDENTICAL |
| 恢复后复验 | 同守卫三例命令 | PASS（3/3，EXIT=0） |
| 包级回归 | `go test ./internal/layering -count=1` | 见本轮质量报告 |
| 判据口径 | 纯静态扫描 + 临时夹具自证，不依赖 PG / 浏览器；扫描数下限 400 文件 + 命中文件下限 10 防假绿 | 未执行 Playwright / 真实 PG / 场景 A–G（无隔离栈授权） |

## r131 执行记录（QA-0371 单工单评分详情读面跨租身份泄漏）

> 隔离树 `/private/tmp/itsm-r131-rating-tenant`，基线 `origin/main@fcfad8a1d`（未合并、未部署）。

| 判据 | 命令/口径 | 结果 |
|:---|:---|:---:|
| 判别用例（修复前） | `go test ./handlers/ticket_rating -run 'TestGetRatingNoCrossTenantRaterNameLeak' -count=1 -v` | FAIL（精确红：`Should be empty, but was LEAK-Rater-Stranger-B`，HTTP 200） |
| 判别用例（修复后） | 同命令 | PASS（1/1，0.06s；同租正控制 `Local-Rater-A` 正常解析） |
| 反向注入（恢复裸 `User.Get(ctx, ticketEntity.RatedBy)`，MATCH_COUNT=1，可编译） | 同命令 | FAIL（同一负例精确红，判别力独立） |
| 逐字恢复 | `cp` + `cmp` service.go vs FIXED 备份 | BYTE_IDENTICAL；SHA256 `ef3f85d6...`；裸 `User.Get(ctx, ticketEntity.RatedBy)` 哨兵 0 |
| 整包测试 | `go test ./handlers/ticket_rating -count=1` | PASS（0.679s，EXIT=0，存量全绿） |
| E2E / 真实 PG / 场景 A–G | 未执行 | NOT_RUN（本轮纯 Go 后端读面修复，未部署、无浏览器/PG 授权） |

## r140 执行记录（QA-0375 飞书出站被指派人跨租身份泄漏）

> 隔离树 `/private/tmp/itsm-r140-feishu-assignee-tenant`，基线 `origin/main@29eb9a34d`（未合并、未部署）。

| 判据 | 命令/口径 | 结果 |
|:---|:---|:---:|
| 判别用例（修复前） | `go test ./handlers/feishu -run 'TestTicketToFeishuTask_(CrossTenantAssigneeNotLeaked\|SameTenantAssigneeStillResolved)' -count=1 -v` | FAIL（精确红：`Should not be: "ou-STRANGER-B-QA0375"`；正控制 PASS） |
| 判别用例（修复后） | 同命令 | PASS（2/2，0.09s / 0.08s） |
| 反向注入（恢复裸 `User.Get(ctx, ticket.AssigneeID)`，`MATCH_COUNT=1`，可编译） | 同命令 | FAIL（同一负例精确红，正控制仍绿，判别力独立） |
| 逐字恢复 | `cp` + `cmp` vs FIXED 备份 | BYTE_IDENTICAL，SHA256 `7c41eba29856d9c54369d18109b7a19272da8dbe6d0fd19950e0eff682660449`；裸 `User.Get(ctx, ticket.AssigneeID)` 哨兵 0 |
| 包级结果 | `go test ./handlers/feishu -count=1` | PASS（2.379s，EXIT=0，存量全绿） |
| 判据口径 | 真实 ent + SQLite 内存库（`cache=shared&_fk=1`），两租户 + 他租/本租被指派人；测生产载荷构造器 `ticketToFeishuTask` | 未执行 Playwright / 真实 PG / 场景 A–G（无隔离栈授权） |
## r141 执行记录（QA-0376 变更评审组成员写路径租户谓词）

> 隔离树 `/private/tmp/itsm-r141-change-review-member-write`，基线 `origin/main@29eb9a34d`（未合并、未部署）。

| 判据 | 命令/口径 | 结果 |
|:---|:---|:---:|
| 判别用例（修复前） | `go test ./handlers/change_review -run 'Test(RemoveMemberWriteCarriesTenantScope\|UpdateMemberWriteCarriesTenantScope\|WriteGuardSameTenantStillSucceeds)' -count=1 -v` | FAIL（2 负例精确红：`An error is expected but got nil` + 产品日志 `member removed/updated`；正控制 PASS） |
| 判别用例（修复后） | 同命令 | PASS 3/3（0.08s ×3） |
| 反向注入 A（摘掉 DELETE 的 `Where(TenantID)`，`MATCH_COUNT=1`，可编译） | 同命令 | FAIL（Remove 负例精确红；Update 负例与正控制仍绿，判别力独立） |
| 反向注入 B（摘掉 UPDATE 的 `Where(TenantID)`，`MATCH_COUNT=1`，可编译） | 同命令 | FAIL（Update 负例精确红；Remove 负例与正控制仍绿，判别力独立） |
| 逐字恢复 | `cp` + `cmp` vs FIXED 备份（两次） | BYTE_IDENTICAL，SHA256 `929cb1c32d25e19d1650249344866c271a0563e4af4da13c6923f3c48674cd47` |
| 整包回归 | `go test ./handlers/change_review -count=1` | PASS（0.408s，EXIT=0，存量 2 个测试文件全绿） |
| 判据口径 | 真实 ent + SQLite 内存库（`cache=shared&_fk=1`）；`baseent.Interceptor` 在首次 `ChangeReviewMemberQuery` 返回后把行迁到他租，精确模拟 TOCTOU，不复制业务逻辑、不改产品代码 | 未执行 Playwright / 真实 PG / 场景 A–G（无部署授权） |

### Gate 4 两租户 IDOR 矩阵（本轮实跑，非本 PR 代码）

- 命令：`EVIDENCE_DIR=/tmp/r141-idor-evidence IDOR_EXTRA_PKGS=1 bash scripts/acceptance/tenant-idor-matrix.sh`（main 工作树，只读测试）。
- 结果：15 个包 `ok`、0 FAIL、**1 SKIP**（`TestBPMNBottleneckPG_TenantIsolation`：`ITSM_BPMN_BOTTLENECK_DSN not set`）→ 脚本 fail-closed 判 **FAIL**（`go_test_exit=0`）。
- 定性：SKIP 属环境缺口（无真实 PG DSN），非产品缺陷；不把跳过当通过。Gate 4 仍未闭合。
- 证据：`/tmp/r141-idor-evidence/summary.json`、`go-test.log`、`summary.md`。

### Gate 5 升级预检（本轮实跑，只读）

- 命令：`bash scripts/preflight.sh --json`（main 工作树，未写生产库）。
- 结果：EXIT=2（0 BLOCKER / 5 WARN）：本机 5432/6379 端口提示、22 张 SERIAL 风格 id 表、仅 PK 索引 4 张、**`change_review_members` 有 `tenant_id` 但无租户前缀索引 1 张**。
- 定性：升级可继续（带 WARN）；租户索引缺口与 QA-0376 同域，登记为后续性能/隔离证据项，不改本 PR 范围。

## r145 执行记录（QA-0381 BPMN 候选审批组跨租成员泄漏）

> 隔离树 `.worktrees/r145-bpmn-group-tenant`，基线 `origin/main@cace9007c`（未合并、未部署）。

| 判据 | 命令/口径 | 结果 |
|:---|:---|:---:|
| 判别用例（修复前） | `go test ./service/bpmn -run TestExpandGroupsToUsersTenantScope -count=1 -v`；`go test ./internal/services -run TestPublishApprovalReadiness_CrossTenantMemberNotApprover -count=1 -v` | FAIL：`[]int{1, 2} should not contain 2` + `"qa0381-LOCAL-A,qa0381-STRANGER-B" should not contain "STRANGER-B"`；`Should be false` + reason 为空。本租正控制均绿 |
| 判别用例（修复后） | 同命令 | PASS 2/2（`service/bpmn` 0.106s；`internal/services` 0.126s） |
| 反向注入 A（只摘运行时 `WithMembers` 租户谓词，`MATCH_COUNT=1`，可编译） | 两条判别用例各跑一次 | 运行时 FAIL / 发布判定 PASS → 两处判别力独立 |
| 反向注入 B（只摘发布判定 `WithMembers` 租户谓词，`MATCH_COUNT=1`，可编译） | 两条判别用例各跑一次 | 发布判定 FAIL / 运行时 PASS → 两处判别力独立 |
| 逐字恢复 | `cp` + `cmp` vs FIXED 备份（两文件各一次） | BYTE_IDENTICAL，`RESTORE_CMP=0` |
| 静态棘轮 | `go test ./internal/layering -run TestReadFaceEnrichment -count=1 -v` | PASS：Scanner 18/18、Exceptions、ScanBoundary、Ratchet 全绿；例外清单 retire 2 条旧指纹后仍绿 |
| 判据口径 | 真实 ent + SQLite 内存库，`enttest.Open(...&_fk=1)`；先落 tenants A/B 行再建用户（user.tenant_id 是必填 FK）；不复制业务逻辑、不改产品代码 | 未执行 Playwright / 真实 PG / 场景 A–G（无部署授权） |

## r152 执行记录（QA-0385 配置继承组织作用域与并发版本 CAS）

> 隔离树 `.worktrees/r152-config-inherit-scope`，基线 `origin/main@7df5c9312`（未合并、未部署）。

| 判据 | 命令/口径 | 结果 |
|:---|:---|:---:|
| 判别用例（修复前） | `go test ./handlers/bpmn -run 'Test(SetDomainConfig_RejectsForeignOrMissingOrgScope\|GetEffectiveDomainConfig_ExcludesForeignOrMissingOrgFromChain\|SetConfig_ConcurrentVersionAdvanceRetriesInsteadOfOverwriting\|SetConfig_ConcurrentCreateRetriesAsUpdate)' -count=1 -v` | FAIL：5 子例 HTTP 200/0（应为 400/4000）；链测试命中他租/悬空组织（`department:<B>`/`team:<B>`/`department:99999`）；版本 `expected 3 actual 2`；并发创建返回唯一约束错误。4 个既有作用域用例正控制 PASS |
| 判别用例（修复后） | 同命令 + 既有 8 例 | PASS 9/9（含表驱动 4 子例）（0.740s） |
| 反向注入 A（中和写入口组织校验） | `validateOrgScope` 调用改为 `error(nil)`，`MATCH_COUNT=1` 可编译 | 仅 5 子例 FAIL，判别力独立 |
| 反向注入 B1（中和团队存在校验） | `if teamExists` → `if teamExists \|\| true` | 仅团队跨租断言 FAIL（`source=team:<B>`） |
| 反向注入 B2（部门恢复先入链后查存在） | 把 `append` 移回查询前 | 仅部门断言 FAIL（`department:<B>` / `department:99999`） |
| 反向注入 C（去掉版本 CAS） | 移除 `VersionEQ(existing.Version)` | 仅并发版本用例 FAIL（版本 2），并发创建仍 PASS |
| 反向注入 D（去掉唯一索引重试） | 删除 `ent.IsConstraintError` 分支 | 仅并发创建用例 FAIL，并发版本仍 PASS |
| 逐字恢复 | `cp` + `cmp` vs FIXED 备份 | BYTE_IDENTICAL，sha256 `e16313bbed0f088ebface423017cdee6e859a0aeecb0c54211b9a09e5be6d55f` |
| 包级回归 | `go test ./handlers/bpmn ./internal/layering ./internal/services -count=1` | PASS（3.286s / 3.432s / 100.436s） |
| 静态门禁 | `bash scripts/static-gates/check-repo-go-quality.sh` | PASS（gofumpt v0.7.0 / vet / build 两模块） |
| docs-gate | `CHANGELOG_BASE_REF=origin/main bash scripts/docs-gate/run-all.sh --strict` | PASS 9/9（amend 补 PR 号前后各一次） |
| 真实 PG 并发 / Playwright / 部署 | — | NOT_RUN（零 schema/路由/前端变更；enttest SQLite + 确定性拦截器覆盖并发与 TOCTOU） |

## r153 执行记录（QA-0386 字段级来源解释 + 审批策略真实消费链路）

> 隔离树 `.worktrees/r153-config-inherit-closure`，基线 `origin/main@7df5c9312` + QA-0385 分支 `4abe8fda1`（未合并、未部署）。

| 判据 | 命令/口径 | 结果 |
|:---|:---|:---:|
| 字段来源契约（绿后置） | `go test ./handlers/bpmn -run 'Test(GetEffectiveDomainConfig\|SetDomainConfig\|SetConfig)' -count=1 -v` | PASS 18/18（含新增 6 个字段来源用例） |
| 审批策略/创建链路（绿后置） | `go test ./internal/services -run 'TestApprovalPolicy\|TestTicketCreation_ConsumesApprovalPolicyEffectiveConfig\|TestApprovalService_TriggerApproval\|TestTriggerApproval' -count=1 -v` | PASS 9/9（含新增 6 个业务消费用例与表驱动 4 子例） |
| 包级回归 | `go test ./handlers/bpmn ./internal/layering ./internal/services -count=1` | 见执行结果 |
| 前端 API client 契约 | `npx jest src/lib/api/__tests__/domain-config-api.test.ts --runInBand` | PASS 11/11（新增 fieldSources 保留用例） |
| 前端类型检查 | `npx tsc --noEmit` | PASS |
| Swagger 契约 | `go run github.com/swaggo/swag/cmd/swag init -d . -g main.go -o docs --parseDependency --parseInternal` | docs 三件新增 endpoint 与 `dto.ConfigFieldSource`/`dto.ResolvedConfig` 定义（341 行纯新增） |
| 静态门禁 | `bash scripts/static-gates/check-repo-go-quality.sh --with-swagger` | 见执行结果 |
| docs-gate | `CHANGELOG_BASE_REF=origin/main bash scripts/docs-gate/run-all.sh --strict` | 见执行结果 |
| 真实 PG 并发 / Playwright / 部署 | — | NOT_RUN（无可用 PG DSN 与部署授权；enttest SQLite + 真实生产 Service 入口覆盖业务闭环） |

## r156 执行记录（QA-0388：审批策略硬失败 fail-closed + override 形状冲突来源解释）

> 隔离树 `/private/tmp/itsm-r156-qa0388`，基线 `origin/main@95cdbdf3a`（#375/#386 已合入 main）。

| 判据 | 命令/口径 | 结果 |
|:---|:---|:---:|
| 判别性用例（修复前） | `go test ./handlers/bpmn -run 'TestGetEffectiveDomainConfig_Override(ScalarReplacesObject\|ObjectReplacesScalar)MarksOverridden' -count=1`；`go test ./internal/services -run 'TestTicketCreation_RequireWithoutWorkflowFailsBeforePersisting\|TestApprovalPolicy_RequireWithoutWorkflowErrorIsSentinel' -count=1` | FAIL 4/4（精确红：`Overridden` 期望 true 实际 false；CreateTicket 期望 error 实际 nil；sentinel 不在错误链） |
| 判别性用例（修复后） | 同上 | PASS 4/4 |
| 反向验证 | 中和 override 判定回精确键 / `if false &&` 中和预检 / 去掉 `%w` 哨兵包装（保持可编译） | FAIL 4/4（判别力确认），`cp`+`cmp` 逐字恢复 BYTE_IDENTICAL |
| 包级回归（二次） | `go test ./handlers/bpmn ./internal/services -count=1` | PASS（3.729s / 101.580s 与 102.507s） |
| 静态门禁 | `go vet ./internal/services ./handlers/bpmn`、`go build ./...`、`gofumpt -l <改动文件>` | PASS（全净） |
| 前端 / Swagger / schema | — | NOT_RUN / 不适用（零前端、零 API 契约、零 schema 变更） |
| 真实 PG 并发 / Playwright / 部署 | — | NOT_RUN（无 PG DSN 与部署授权；enttest SQLite + 真实生产 Service 入口覆盖业务闭环，不冒充 PG/E2E） |

- 业务闭环载体：`TestTicketCreation_RequireWithoutWorkflowFailsBeforePersisting` 走真实 `TicketService.CreateTicket`（含事务与通知入箱），断言事务边界无半完成工单，非 mock service / 未接线 helper。

## r157 执行记录（QA-0389 审批链写路径 TOCTOU 跨租越权）

- 基准：`origin/main@f8a0a40b7`；隔离树 `fix/v7.16-r157-audit-20261222`；零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更，零新增 `internal/services` 文件。
- 判别性测试：`internal/services/approval_chain_service_test.go` 的 `TestUpdateApprovalChainWriteCarriesTenantScope` / `TestDeleteApprovalChainWriteCarriesTenantScope`，用 `baseent.Interceptor` 拦截 `ApprovalChainQuery` 的 `Only`/`Exist`，命中后把行搬到他租模拟 TOCTOU 窗口；断言 `require.True(t, takeover.fired)`（用例判别力）+ 写被拒 + 他租行未被改写/删除。

| 判据 | 命令/口径 | 结果 |
|:---|:---|:---:|
| 判别性用例（修复前） | `go test ./internal/services -run 'TestUpdateApprovalChainWriteCarriesTenantScope\|TestDeleteApprovalChainWriteCarriesTenantScope' -count=1` | FAIL 2/2（精确红：`error expected but got nil`，拦截器真实 fired） |
| 判别性用例（修复后） | 同上 | PASS 2/2 |
| 反向验证 | 分别中和 Update/Delete 写谓词为恒真 `approvalchain.IDGT(0)`（保持可编译） | 各自精确红、另一条仍绿（判别力独立）；`cp`+`cmp` 逐字恢复 BYTE_IDENTICAL、哨兵 0 |
| 域回归 | `go test ./internal/services -run ApprovalChain -count=1` | PASS（5.674s） |
| 守卫 | `go test ./internal/layering -count=1` | PASS（3.487s） |
| 静态门禁 | `gofmt -l`（改动文件）/ `go vet ./internal/services/` | 净 |
| 产品门禁 | `gate-at-head.sh` | 0 FAIL / 0 WARN；棘轮基线不变（shared_services=388 / handlers_dirs=71 / frontend_pages=173） |
| 真实 PG 并发 / Playwright / 部署 | — | NOT_RUN（无 DSN 与部署授权；enttest SQLite + 真实 Service 方法入口覆盖业务闭环，不冒充 PG/E2E） |

- 业务闭环载体：两条回归测试走真实 `ApprovalChainService.UpdateApprovalChain` / `DeleteApprovalChain`（生产装配使用的方法），断言的是「他租行不被本租请求改写/删除」这一安全不变量，非 mock service / 未接线 helper。

## r166 执行记录（QA-0387 SLA 策略消费统一配置）

> 隔离树 `.worktrees/r166-sla-config-closure`，基线 `origin/main@299a5e9ab`（QA-0386/0388 已合入）。

| 判据 | 命令/口径 | 结果 |
|:---|:---|:---:|
| 域配置继承 + 审计 + 安全默认 | `go test ./internal/services -run TestQA0387 -count=1 -v` | PASS 4/4（全链继承、部门隔离、恢复继承/快照、失败安全、创建工单闭环；用例已并入既有 `ticket_sla_service_test.go`，不新增产品表面文件） |
| 真实 PostgreSQL 并发/回滚/唯一约束 | `ITSM_QA0387_SLA_DSN=... go test ./integration -run TestQA0387 -count=1` | PASS（专用 PG 17 容器 `itsm_qa0387_test`；4 写 8 读并发、版本 CAS 无丢更新、事务回滚不可见、唯一索引拒绝重复、跨租不泄漏） |
| 包级回归 | `go test ./internal/services ./service/sla ./integration -count=1` | PASS（184.088s / 2.665s / 1.112s） |
| 静态门禁 | `bash scripts/static-gates/check-repo-go-quality.sh` | PASS（gofumpt v0.7.0 / vet / build 两模块；首跑漂移 1 文件已修） |
| docs-gate | `CHANGELOG_BASE_REF=origin/main bash scripts/docs-gate/run-all.sh --strict` | PASS 9/9（C.6.4 首跑因新增测试文件 +1 失败，已并入既有测试文件后归零） |
| Playwright E2E | — | NOT_RUN（本分支未构建部署栈；现有 :3001 栈来自其他分支且 proof 过期，不能作为本轮证据） |
| P0-B Workflow 完整生命周期 | — | NOT_RUN（本轮范围收敛至 P0-A，未修改 BPMN 定义/任务/状态机） |
| P0-C 工单与流程实例状态一致性 | — | NOT_RUN（未修改跨服务事务边界；仅验证 SLA 与工单落库一致性） |
| P1-B 权限/Agent/撤销全矩阵 | — | PARTIAL（本轮覆盖租户/组织归属与跨租不可见；Agent 权限码与撤销行为未执行） |
| 缺陷台账同步 | — | BLOCKED（`docs/quality/defect-backlog.md` 被活跃会话 r164 认领，未越界写入） |

## r168 执行记录（QA-0386 真实 PostgreSQL 配置继承审批闭环验收）

> 隔离树 `.worktrees/r168-qa0386-pg-closure`，基线 `origin/main@299a5e9ab`（#386 已合入）；零生产代码/schema/迁移/路由/权限码/API/前端变更；新增测试位于 `itsm-backend/integration/`，不增加 `internal/services` 文件数（C.6.4 / L.1 不变）。

| 判据 | 命令/口径 | 结果 |
|:---|:---|:---:|
| 字段级来源解释（真实 PG） | `ITSM_QA0386_CONFIG_DSN=... go test ./integration/ -run 'TestQA0386_' -count=1 -v` | PASS 3/3（字段来源链 0.79s / 审批闭环 0.95s / 并发版本 0.72s） |
| 反向注入 A（去掉版本 CAS） | `VersionEQ(existing.Version)` → `VersionGTE(0)`，可编译 | 仅并发用例 FAIL（版本期望 4 实际 3；期望 8 实际 5）；`cp`+`cmp` 恢复 BYTE_IDENTICAL |
| 反向注入 B（去掉跳过审批判定） | `if !required {` → `if !required && false {` | 仅审批闭环 FAIL（`skip_by_config` vs `require_by_config`）；`cp`+`cmp` 恢复 BYTE_IDENTICAL |
| 包级回归 | `go test ./integration/ ./handlers/bpmn ./internal/layering -count=1`；`go test ./internal/services/ -count=1` | PASS（4.934s / 4.560s / 4.212s）；services 见执行记录 |
| 静态门禁 | `go build ./...`、`go vet ./integration/`、pinned gofumpt v0.7.0、`scripts/static-gates/check-repo-go-quality.sh` | 见执行记录 |
| 文档/产品门禁 | `DOCS_GATE_ARGS=--strict make docs-gate`、`bash scripts/parallel/gate-at-head.sh` | 见执行记录 |
| CI 接线 | `.github/workflows/pg-integration-guard.yml` | 新增 `ITSM_QA0386_CONFIG_DSN` / `itsm_init_test_config_inherit` / `go test ./integration/ -run 'TestQA0386_'` 并纳入 SKIP 统计 |
| Playwright E2E / 部署 | — | NOT_RUN（无部署授权与前端变更，不伪造 E2E） |

## r183 / r165 执行记录（QA-0412 内置 BPMN 模板 service task 动作失配与 lint 放行修复）

> 隔离树 `/private/tmp/itsm-r165-commercial-audit`，分支 `fix/v8.5-r165-commercial-audit`，基线 `origin/main@9961890a6`；零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。

| 判据 | 命令/口径 | 结果 |
|:---|:---|:---:|
| 内置模板门禁（修复后） | `go test ./internal/services -run '^TestBuiltinTemplates_Gate$' -count=1 -v` | PASS（21 个模板，0 error） |
| 未知动作 lint 判别 | `TestBPMNLint_ServiceTaskUnsupportedActionIsError`（3 组非法 action） + 反向中和 `!containsString(allowed, action)` | 修复后 PASS；中和后精确 FAIL 3/3，逐字恢复后 PASS |
| generic_task 空转告警 | `TestBPMNLint_GenericTaskWithActionWarns` | PASS |
| handler 未知动作 | `TestNotificationHandler_UnknownAction` / `TestWebhookHandler_UnknownAction` / `TestServiceTaskActionCatalog_MatchesHandlers` | PASS |
| 派单网关输出 | `TestTicketServiceTaskHandler_AssignTicket`（反向中和移除 `OutputVars` 精确 FAIL 2 子例后恢复） | PASS |
| 通知默认文案 | `TestTicketNotify_DefaultContentWhenOmitted` | PASS |
| 包级回归 | `go test ./service/bpmn/ ./internal/services/ ./internal/layering/ -count=1` | PASS（5.525s / 95.870s / 3.656s） |
| 静态门禁 | `go vet ./service/bpmn/ ./internal/services/ ./internal/layering/`、`go build ./...`、`git diff --check` | PASS |
| 真实 PG / Playwright E2E / 部署 | — | NOT_RUN（无 DSN 与部署授权，如实标注） |
## r166 执行记录（QA-0413 BPMN generic_task action 执行契约与 complete_service 切片）

> 隔离树 `.worktrees/r166-generic-task`，基线 `origin/main@9961890a6`（未合并、未部署）。注：上方已有另一个并行会话的 r166（QA-0387 SLA 配置消费）记录，本记录为 QA-0413 专项，互不改写。

| 判据 | 命令/口径 | 结果 |
|:---|:---|:---:|
| 反向中和（修复前） | 临时回退 `service/bpmn/generic_handler.go` 至 HEAD → `go test ./service/bpmn -run TestGenericHandler_ -count=1` | **FAIL 7/7** 顶层（精确红：缺 action/未实现/Validate 返回 nil；complete_service 假成功、不写库、version 1、输入原样透传、无结构化输出）；`cp`+`cmp` 恢复 BYTE_IDENTICAL |
| 判别用例（修复后） | `go test ./service/bpmn -run 'TestGenericHandler_' -count=1 -v` | **PASS 7/7** 顶层（含 13 子用例：缺 action、5 类未实现/未知 action、Validate、成功写库、5 类缺租户/参数/租户冲突、跨租拒绝、cancelled/rejected/delivered 不一致、delivered 幂等重放） |
| BPMN 端到端 + lint/内置模板 | `go test ./internal/services -run 'TestBPMNGenericTask_\|TestBPMNLint_ServiceTaskMissingActionIsError\|TestBuiltinTemplates_Gate\|TestServiceTaskAction_' -count=1 -v` | **PASS**（成功流程推进到 completed 且 SR delivered/completed_at/note/version=2；未实现 action 失败不推进流程；lint missing action error + 未实现 warning；21 内置模板门禁绿） |
| 受影响包全量 | `go test ./service/bpmn ./internal/services ./internal/layering -count=1` | **PASS**（7.781s / 115.764s / 4.072s） |
| 编译 / Vet | `GOFLAGS=-p=1 GOMAXPROCS=2 go build ./...`；`go vet ./service/bpmn ./internal/services ./internal/layering` | **PASS**（`BUILD_VET_OK`） |
| 格式 / 空白 | `gofmt -l`（改动文件）、`git diff --check` | **PASS**（净） |
| 产品门禁 / docs-gate / static-gates / C.9 | `gate-at-head.sh`；`CHANGELOG_BASE_REF=origin/main bash scripts/docs-gate/run-all.sh --strict`；`bash scripts/static-gates/run-all.sh`；C.9 validate | **PASS**（判定行一致；docs-gate 9/9；static-gates 8/8；C.6.4 388 不变；C.9 OK） |
| 真实 PostgreSQL / 浏览器 E2E / 外部系统 | — | **BLOCKED / NOT_RUN**（无 DSN / 部署授权 / 外部环境；enttest SQLite + 真实 BPMN 命令链路覆盖业务闭环，不冒充 PG/E2E） |

- 业务闭环载体：`TestBPMNGenericTask_CompleteServiceEndToEnd` 走真实 `CustomProcessEngine.StartProcess → OperationalCommand（BPMN service task）→ lease → HandleBPMNServiceTaskCommand → generic_task 注册表 → complete_service → SR 更新 → 流程 completed`，非 mock service / 未接线 helper；失败用例验证未实现 action 不写流程变量、不推进、不产生 SR 副作用。

## r1018 执行记录（QA-0417 终态工单忽略迟到 workflow.start 命令）

> 隔离树 `/private/tmp/itsm-v1018-ticket-late`，分支 `fix/v10-ticket-late-workflow`，基线 `origin/main@d85f0fc194165e5a73677f3e4cdfb8183697ea5d`；零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；零新增 `_test.go`（C.6.4 棘轮不变）。

| 判据 | 命令/口径 | 结果 |
|:---|:---|:---:|
| 红前置（未修） | `GOFLAGS=-p=1 GOMAXPROCS=2 go test ./internal/services -run '^TestWorkflowStart_TicketTerminalStatusSkipsLateCommand$' -count=1 -v` | **FAIL**：`终态 closed 不得补建流程实例`（trigger.reqs 2 条） |
| 绿后置 | 同命令 | **PASS**（`ticket already terminal; workflow start obsolete` 日志 4 条；跨租拒绝 + 幂等 + 非终态正向对照全通过） |
| 反向中和（保持可编译） | `case common.TicketStatusClosed, common.TicketStatusCancelled:` → `case common.TicketStatusRejected:` | **精确 FAIL**（同上 2 条 TriggerProcess）；`cp`+`cmp` 恢复 BYTE_IDENTICAL |
| 包级回归 | `go test ./internal/services ./internal/layering -count=1` | 见提交记录 |
| 静态 / 门禁 | `gofumpt -l`、`go vet`、`go build ./...`、`git diff --check`、`gate-at-head.sh`、docs-gate、C.9 | 见提交记录 |
| 真实 PostgreSQL / 生产容器 / 浏览器 E2E | — | **NOT_RUN**（本轮未获部署授权；enttest SQLite 走真实 `WorkflowStartCommandHandler.Handle` + `fakeWorkflowTrigger`） |

## QA-0418 普通变更独立风险评估

| 场景 | 回归入口 | 判据 |
|---|---|---|
| 提交保留评估 | `TestSubmitChangeCommitsBPMNAndBusinessStateAtomically` | 基线自动完成，修复后保留待办。无候选人或业务写失败时保持草稿 |
| 问题与变更分离 | `TestBPMNApprovalBridge_BuiltinClaimScope` | 问题登记可推进，普通变更评估不可由桥接代办 |
| HTTP 与 PostgreSQL | 在隔离库 itsm_qa414_pg 设置 ITSM_CHANGE_ASSESSMENT_DSN，从 itsm-backend 执行 `go test -tags integration ./handlers/change -v -count=1 -run '^TestChangeAssessmentPostgresHTTP$'` | 缺权限、跨租户身份、申请人被拒绝。行锁强制两个认领请求重叠，仅一人成功。评估后才能评审，审批后进入排期。CI 拒绝跳过或缺失 |
| 三账号 Chromium | 隔离环境设置 ITSM_E2E_ISOLATED_STACK=1、PLAYWRIGHT_BASE_URL 和 E2E_ADMIN_PASSWORD，从 itsm-frontend 执行 `npx playwright test tests/e2e/change-assessment.spec.ts --project chromium` | 创建独立账号，登录会话调用提交和审批 API，评估人通过审批中心领取并完成任务。仅在可丢弃环境执行 |

## r103 执行记录（QA-0419 业务终态并发提交仍补建流程实例）

> 隔离树 `/private/tmp/itsm-v103-concurrency`，分支 `fix/v103-terminal-concurrency`，基线 `origin/main@27e4e2b03` / PR #420 合并 `b9aac9df7`；零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；零新增 `_test.go`（C.6.4 棘轮不变）。

| 判据 | 命令/口径 | 结果 |
|:---|:---|:---:|
| 红前置（未修） | `TestWorkflowStart_TerminalCommitDuringConsumption_BlockedAtInstanceCreation`（同步屏障在消费侧读取后提交 `closed`） | **FAIL**：`Should be zero, but was 1`（补建 1 条 `ProcessInstance`） |
| 绿后置 | 同上 | **PASS**：零 `ProcessInstance`、零 `ProcessTask`；非终态正向对照正常起流并推进至 `completed` |
| 反向中和（可编译） | `if terminal {` → `if false && terminal {` | **精确 FAIL**（同上）；`cp`+`cmp` 逐字恢复 `BYTE_IDENTICAL` |
| 既有回归 | QA-0417 终态跳过与路由相关用例 | **PASS**（11 子例） |
| 包级全量 | `go test ./internal/services ./internal/layering -count=1` | **PASS**（111.708s / 3.930s） |
| 静态与门禁 | `gofumpt -l`、`go vet`、`go build ./...`、`git diff --check`、`gate-at-head.sh`、docs-gate、C.9 | 净 / PASS（C.9 分片 88） |
| 真实 PostgreSQL / 生产容器 / 浏览器 E2E | — | **NOT_RUN**（无 DSN / 部署授权；enttest SQLite 走真实 Handler + TriggerService + ProcessInstance.Create 事务） |

## r104 执行记录（QA-0420 incident/change/release 终态迟到起流）

> 隔离树 `/private/tmp/itsm-v104-terminal`，分支 `fix/v104-terminal-aggregates`，基线 `origin/main@b9aac9df7`，PR #421 合并 `f6103a902`；零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；零新增 `_test.go`（C.6.4 棘轮不变）。

| 判据 | 命令/口径 | 结果 |
|:---|:---|:---:|
| 红前置（未修） | `TestWorkflowStart_RemainingAggregatesTerminalStatusSkipsLateCommand`（真实 enttest + ProcessTriggerService + CustomProcessEngine） | **FAIL**：`incident status=closed` 仍补建 1 条 `ProcessInstance` |
| 绿后置 | 同上 | **PASS**：三域 10 个终态全部丢弃、重放幂等、跨租户拒绝、零遗留待办；三域非终态正向起流推进至 `completed` |
| 并发面同步屏障 | `TestWorkflowStart_RemainingAggregateTerminalCommitDuringConsumption`（消费侧读后立即提交 `release completed`） | **PASS**：事务级守卫阻止补建实例 |
| 反向中和（可编译） | 三 case 改为 `*_disabled` | **精确 FAIL**（同上 1 条实例）；`cp`+`cmp` 逐字恢复 `BYTE_IDENTICAL` |
| 包级全量 | `go test ./internal/services ./internal/layering -count=1` | **PASS**（103.365s / 3.959s） |
| 静态 / 门禁 | `gofumpt`、`go vet`、`go build ./...`、`git diff --check`；`gate-at-head.sh`、docs-gate 9/9、C.9 | 净 / PASS |
| 真实 PostgreSQL / 生产容器 / 浏览器 E2E | — | **NOT_RUN**（无 DSN / 部署授权；enttest SQLite 覆盖真实命令链路） |

## r105 执行记录（QA-0422 incident_task 服务任务状态机与终态守卫）

> 隔离树 `/private/tmp/itsm-v104-incident-guard`，分支 `fix/v104-incident-guard`，基线 `origin/main@f6103a902`，PR #422 合并 `11f11ef4b`；零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。

| 判据 | 命令/口径 | 结果 |
|:---|:---|:---:|
| 红前置（未修） | `GOFLAGS=-p=1 GOMAXPROCS=2 go test ./service/bpmn -run 'TestIncidentServiceTask_' -count=1` | **FAIL**：终态 `closed`/`cancelled` 的 assign/escalate/resolve/acknowledge/categorize/update 未拒绝；非法状态字符串被接受 |
| 绿后置 | 同命令 | **PASS**：终态全部拒绝且零写入；非法迁移拒绝或保留原状态；合法迁移/幂等/版本递增/时间戳落库全部通过 |
| 判别覆盖 | `incident_handler_transition_test.go` 四组用例 | 终态 `closed`/`cancelled` × 8 类动作零写入；`resolved` 禁止升级/绕过重开改状态；跨租/停用/不存在处理人拒绝；软删除拒绝；合法分配/确认/解决/关闭/升级/更新与版本 CAS |
| 包级回归 | `GOFLAGS=-p=1 GOMAXPROCS=2 go test ./service/bpmn -count=1`；`go test ./internal/layering -count=1` | **PASS**（9.769s / 7.176s） |
| 构建 / Vet / 静态检查 | `GOFLAGS=-p=1 GOMAXPROCS=2 go build ./...`；`go vet ./service/bpmn`；`staticcheck ./service/bpmn` | **PASS**（BUILD_VET_OK；staticcheck 无输出） |
| 格式 / 差异 / 分片 | `gofmt -l`（改动文件）、`git diff --check`、`node scripts/changelog/validate.js --base origin/main` | **PASS**（净；C.9 PASS） |
| CI（PR #422 final head） | `.github/workflows` 全部检查 | **PASS**（Lint / Build / Test / Frontend / GA Gate / Real PostgreSQL integration guards / Fresh install / Trivy Gate 等全绿；Go Security Scan 非必需 skipped；0 FAIL） |
| 真实 PostgreSQL / 浏览器 E2E / 生产容器 | — | **NOT_RUN**（无隔离 DSN / 部署授权；enttest SQLite + 真实 `IncidentServiceTaskHandler.Execute`） |

- 业务闭环载体：`incident_handler_transition_test.go` 走真实 `IncidentServiceTaskHandler.Execute` 与真实 `ent.Client`（SQLite 外键开启），断言终态/非法迁移拒绝后的数据库零写入、合法迁移后状态/时间戳/版本真实落库，非 mock service / 未接线 helper。

## r106 执行记录（QA-0423 change_task 服务任务状态机与租户条件写入）

> 隔离树 `/private/tmp/itsm-v110-change-task`，分支 `fix/v110-change-task-machine`，基线 `origin/main@0fda1c467`；零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；零新增 `_test.go`（C.6.4 棘轮 388/71/173 不变）。

| 判据 | 命令/口径 | 结果 |
|:---|:---|:---:|
| 红前置（未修） | 原始 `change_handler.go` + `TestBPMNChangeServiceTask\|TestBPMNChangeWriteCarriesTenantScope` | **FAIL**：42 子例精确红（终态复活、非法迁移、跨租 TOCTOU、软删除写回） |
| 绿后置 | `GOFLAGS=-p=1 GOMAXPROCS=2 go test ./service/bpmn -run 'TestBPMN(Change\|UpdateChange)' -count=1` | **PASS** |
| 判别覆盖 | `change_status_vocabulary_test.go` 新增 4 组用例 | 3 终态 × 8 动作零写入；12 非法迁移拒绝、10 合法迁移成功；3 动作跨租 TOCTOU 拦截器 fired 且他租行未改；软删除拒绝 |
| 反向中和 1（可编译） | `isTerminalChangeStatus` 恒 false | **精确 FAIL 4**（终态字段改写放行）→ `cp`+`cmp` `BYTE_IDENTICAL` |
| 反向中和 2（可编译） | `validateChangeStatusTransition` 恒 nil | **精确 FAIL 13**（非法迁移放行）→ `cp`+`cmp` `BYTE_IDENTICAL` |
| 反向中和 3（可编译） | CAS 去掉 `TenantIDEQ` 与 `DeletedAtIsNil` | **精确 FAIL 3**（跨租 TOCTOU 放行）→ `cp`+`cmp` `BYTE_IDENTICAL` |
| 包级回归 | `GOFLAGS=-p=1 GOMAXPROCS=2 go test ./service/bpmn ./internal/layering -count=1` | **PASS**（11.462s / 11.659s） |
| 静态 / 门禁 | `gofumpt -l`、`go vet ./service/bpmn`、`git diff --check`、`gate-at-head.sh`、docs-gate 9/9、C.9 | 净 / PASS（0 FAIL 0 WARN；C.9 分片 91，sha256=b5845bd9…） |
| 真实 PostgreSQL / 浏览器 E2E / 生产容器 | — | **NOT_RUN**（无隔离 DSN / 部署授权；enttest SQLite 外键开启 + 真实 `ChangeServiceTaskHandler.Execute`） |

- 业务闭环载体：新增用例全部调用真实 `ChangeServiceTaskHandler.Execute` 与真实 `ent.Client`，跨租 TOCTOU 用 `baseent.InterceptFunc` 在读校验返回后搬运行归属，断言数据库外部事实（归属、状态、标题不变），非 mock service / 复刻逻辑。

## QA-0430 六域起流及流程任务锁顺序

必需 Test 作业执行 scripts/ci/v104-consistency.sh。六域各覆盖终结提交、终结回滚、起流先持锁后业务回滚。另以实际引擎验证终止先行和完成先行，要求失败方返回业务冲突，成功方保留正确实例和任务状态。所有 20 个子例均需观察 PostgreSQL 指定阻塞关系，缺项或 SKIP 即失败。[锁矩阵与证据](v105-workflow-consistency.md)

## QA-0431 与 QA-0433 发布生命周期及编号

| 入口 | 不变量 | 回归证据 |
|---|---|---|
| 取消、拒绝、专用回滚 | 收回活动工作，保留已完成决定，失租 Worker 不得推进 | [PostgreSQL A–L、CAS 与锁矩阵](v106-release-lifecycle.md)，[主干 Test](https://github.com/heidsoft/itsm/actions/runs/51871026255/job/160370934434) |
| POST /api/v1/releases | 省略编号和旧请求均可创建，标题必填；响应返回服务端编号 | handlers/release 的 TestCreateReleaseNumberContract，internal/services 的 TestReleaseNumberIsIDDerivedAndUnique |
| 创建、列表刷新、编辑 | 页面不发送编号，编号后缀匹配返回 ID，同一标题所在行及编辑页编号与响应一致 | itsm-frontend/tests/e2e/releases.spec.ts，使用隔离环境的管理员凭据 |

## r112 执行记录（QA-0434 升级隐式重开不复活权威 SLA 计时）

> 隔离树 `.worktrees/r112-escalate-parity`，分支 `fix/v112-escalate-reopen-sla`，基线 `origin/main@7d6aa3012`，修复提交 `952082ecc`；零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更；表面棘轮 71/0/388/173 不变。[实测报告](../audits/2026-12-26-v10.4-r112-escalate-parity.md)

| 判据 | 命令/口径 | 结果 |
|:---|:---|:---:|
| 红前置（主干） | `go test -c ./handlers/ticket` + `-test.run 'TestEscalateReopenRevivesSLA\|TestEscalateReopenHookFailureRollsBack\|TestEscalateOnInProgressTicketKeepsSLA'` | **FAIL**：revive（`resolved_at` 仍有值、`status=met`）、rollback（返回 200，钩子不存在）；对照组 PASS（`redtest2.log`） |
| 绿后置 | 同命令（真实 gin 路由 + 真实 `Handler.EscalateTicket` + 真实 `ent.Client`，外键开启，无 mock service） | **PASS** 三例（`green1.log`，`TEST_EXIT=0`） |
| 既有契约回归 | `TestEscalateTicket_RaisesPriority`（5 子例含 `critical-capped`）/`_KeepsUnknownPriority`/`_RejectsCrossTenantTicket` | **PASS**（同批，零放宽） |
| 反向中和 N0 | 三个产品文件整体退回主干版本 | revive/rollback **FAIL**、keep PASS → 红绿完全归因本次改动 |
| 反向中和 N1 | 去掉 `isTicketReopen` 范围判定（无条件挂钩子） | keep **FAIL**（证明范围判定是防过度修复的真闸门） |
| 反向中和 N2 | 摘掉 service 侧 `recorder.ReopenTx` 调用 | revive/rollback **FAIL** |
| 反向中和 N4 | 摘掉仓储适配器事务内 `hook(...)` 执行 | revive/rollback **FAIL**；四次中和均 `COMPILE_EXIT=0`、恢复后 `BYTE_IDENTICAL`（`reverse.log`） |
| 真实 HTTP 红（主干镜像） | 一次性栈（PG17 + Redis7 + `itsm-backend:r112base-7d6aa3012`）跑 `flow_k.py` 24 判据，`base4-flow.log` | K4 `DEFECT_REPRODUCED`、K10/K12/K15/K9 **FAIL**，其余 19 项 PASS，NOT_RUN=0 |
| 真实 HTTP 绿（修复镜像） | 同一份最终仪表 + `itsm-backend:r112fix-952082ecc`（IMAGE_ID `97eacbed855c`，容器内 `sha256sum ./main`=`1049c41b153c…`），`fix-flow.log` | K4 `DEFECT_ABSENT`、K10/K12/K15 **PASS**；19 项对照仍全 PASS；唯一残留 FAIL=K9（P2 留痕，未在本轮修复面） |
| 并发 / 幂等 / 零副作用（真实 PG） | K7 并发 4 次升级、K12 连续两次、K13 按 `ticket_id` 归因的通知与出站行数、K16 落败请求副作用 | **PASS**：成功/冲突计数与版本增量恒等（`base4` 1/3、v1→2；`fix` 2/2、v1→3）；SLA 恒唯一一行；三次升级后按工单归因 1/1/4 零增长；全库重复聚合行 dup=0 |
| 终态与迟到任务 | K14 `resolved → closed` 后升级 | **PASS**：HTTP 409 / code 4090，行前后 `closed\|low\|4\|met` 一致（零写入） |
| Worker/进程重启恢复 | K15 `docker restart` API 容器后用同一账号重登 | **PASS**：`sla_state=active\|false` 持久，逾期接口 HTTP 200 |
| 跨租户隔离 | K8 / K17（GLOBEX 打 ACME 的已重开工单） | **PASS**：HTTP 404 / code 4004 且目标行零改写 |
| 逾期分母业务后果（K18） | `flow_k18.py`：两侧各用 `stack.sh` 从零重建的干净库重放同一份仪表，SQL 只把 `sla_states` 截止时间改到过去（构造条件、不改产品写路径），再走真实 `GET /tickets/overdue` | 主干 **FAIL**（重开工单 `met`、`ids=[]`，`k18-trunk.log`）；修复 **PASS**（`active`、`ids=[5]`，`k18-fix2.log`）；`met` 对照组两侧均不入列 → 差异只由 `status` 驱动 |
| 构建 / Vet / 格式 | `GOFLAGS=-p=1 GOMAXPROCS=2 go build ./...`；`go vet ./handlers/ticket`；`gofumpt -l handlers/ticket/` | **PASS**（三者 exit 0、输出为空；`regress.log` + `regress2.log`） |
| 门禁 | `gate-at-head.sh --all`、`docs-gate/run-all.sh`（9/9）、`static-gates/run-all.sh`（8/8）、`changelog/validate.js --base origin/main`（97 分片，sha256 `b5845bd9…`） | **PASS**（exit 0；首轮 C.9 红为 `CHANGIE_BIN` 未导出的环境假红） |
| 合并后主干镜像验收 / 远程生产部署 | — | **BLOCKED**（Agent 不得自行 approve 或合并 PR；未获远程部署授权） |
| 浏览器 E2E | — | **NOT_RUN**（本次为后端事务内钩子补齐，零前端与契约变更） |

- 业务闭环载体：单元三例走真实 `POST /api/v1/tickets/:id/escalate` 路由入口与真实 ent 事务；持久化、并发、重启恢复与逾期分母四类事实全部落在真实 PostgreSQL 17 生产镜像上（非 Mock、非未接线 helper）。

## QA-0434 合并后主干镜像验收（V13.0 G0 · 2026-12-26）

> 基准 `origin/main@ee8ad9085`（PR #432 合并后）。真实生产镜像对照栈：PG17（pgvector）+ Redis7，空卷经 `itsm-init`（`ITSM_BOOTSTRAP_ONLY` + `ITSM_AUTO_MIGRATE` + `ITSM_AUTO_SEED`）迁移与基线 seed 后起服务；缺陷对照镜像 `itsm-backend:v130base-6732c0c12a`（修复前主干），主干镜像 `itsm-backend:v130main-ee8ad9085`。r112 节中「合并后主干镜像验收」一项由本节解除 BLOCKED（远程生产部署仍 BLOCKED，未获授权）。逐条流程与 SQL 证据见 `docs/audits/2026-12-26-v13-g0-qa0434-main-accept.md`，原始日志 `reports/v130-main-qa0434/`（隔离树 `/private/tmp/itsm-v130-ratelimit`）。

| 判据 | 口径 | base（无修复） | main（修复） |
|:--|:--|:--:|:--:|
| J0 就绪 | `GET /readyz` 200 | PASS | PASS |
| J1 管理员登录 | `POST /auth/login` → 200/code=0（HttpOnly cookie；CSRF 经 `/csrf-token` 配对） | PASS | PASS |
| J2 建单 | `POST /tickets` → id=1 | PASS | PASS |
| J3 解决收口（前置） | PG `sla_states` = `met` + `resolved_at` 有值（`aggregate_type='ticket'`） | PASS | PASS |
| J4 升级 | `POST /:id/escalate` → 200，`tickets` = `in_progress|null` | PASS | PASS |
| J5 权威复活 | PG `sla_states` = `active` + `resolved_at` 空 | **FAIL**（`met|有值`，缺陷复现） | **PASS**（`active|null`） |
| J6 逾期分母（K18 口径：仅拨 `response_deadline`/`resolution_deadline` 到过去，不动产品写路径） | `GET /tickets/overdue` 含该单 | **FAIL**（缺单） | **PASS**（含单） |
| 单元回归（主干树） | `go test ./handlers/ticket -run TestEscalate -v`：`ReopenRevivesSLA` / `ReopenHookFailureRollsBack` / `OnInProgressTicketKeepsSLA` + 既有 `RaisesPriority`(5 子例)/`KeepsUnknownPriority`/`RejectsCrossTenantTicket` | — | **6/6 PASS**；包全绿 2.741s；`go build ./...` + `go vet` exit 0 |

- 红绿归因：同一 HTTP 流程与同一构造下，J5/J6 仅由镜像是否包含 PR #432 修复决定（base 红腿 verdict `2026-12-26T10:47:28Z`，main 绿腿 verdict `2026-12-26T10:48:15Z`），满足「先证明问题真实存在」与反向验证要求。

## QA-0435 限流可配置化红绿与生产镜像验收（V13.1 G1 · 2026-12-26）

> 基准 `origin/main@017ca93f1`，分支 `fix/v131-rate-limit-config`（修复提交 rebase 前为 `72c05a3554`，后为 `8ac699069`；两树后端代码零差异，差异仅 #436 质量文档）。镜像 `itsm-backend:v131qa0435-72c05a3554`（ID `74d746a4f10c`）。栈：PG17（pgvector）+ Redis7，空卷 `itsm-init` 迁移+seed；独立项目 `itsm-v131-rl`（55522/56522/18081/13082，与其他会话栈零交叉）。证据 `docs/audits/run-manifests/qa0435-*`（已入库）。

### 单元层（middleware 包，真实 gin 路由 + 真实 ulule memory store）

| 用例 | 判据 | 结果 |
|:--|:--|:--:|
| TestLoginRateLimiterEnvOverrideBudget | LOGIN_RATE_LIMIT=2 → 预算 3，第 4 发 429 | 修复前精确红（5×200，env 被忽略）→ 修复后 PASS |
| TestRateLimitFromEnv | 10 子例：未设置/空白/合法/裁剪/非法/零/负/护栏边界 | PASS（非法一律显式报错） |
| TestLoginRateLimiterPerIPIsolation | 双 IP 独立预算互不挤占 | PASS |
| TestLoginRateLimiterRecoversAfterWindow | 秒级窗口注入，滑动后恢复 | PASS |
| TestRedisFallbackMiddleware*（4 例） | 放行/明确拒绝/故障切内存严格回退/回退按 IP 独立 | PASS |
| 回归 | middleware 全量套件、router 包、internal/layering、build/vet | 全绿 |

### 生产镜像层（九场景 + 浏览器）

| 场景 | 口径 | 结果 |
|:--|:--|:--:|
| S1 默认与历史一致 | 未注入 env：health 520 发 = 500×200+20×429；登录 12 发 = 11×401+1×429 | PASS |
| S2 自定义生效 | RATE_LIMIT=100 → 100×200+10×429；LOGIN_RATE_LIMIT=3 → 4×401+1×429 | PASS |
| S3 429 契约 | HTTP 429 + Retry-After 头 + retryAfterSeconds + code 4290 | PASS |
| S4 窗口恢复 | 预算耗尽 → 窗口滑动（62s）→ 恢复 200 | PASS |
| S5 非法配置明确失败 | RATE_LIMIT=abc → 容器 exit=1，日志含明确报错（fail-fast） | PASS |
| S6 可信代理可配置 | TRUSTED_PROXIES=10.99.0.0/16 → 启动 cidrs 实测含追加网段 | PASS |
| S7 多实例共享窗口 | 同 Redis 双实例分摊 120 发，合计放行=100（≤100±1） | PASS |
| S8 资源采样 | burst 期间 CPU 0.55% / MEM 26.94MiB | PASS（采集完成） |
| 浏览器黄金路径 | login.spec（chromium）：登录表单/空提交校验/成功登录跳转仪表盘/未认证重定向，真实 cookie+CSRF 经前端代理 | **8/8 PASS** |
| E2E 会话复用 | harness storageState 复用未实现 | NOT_RUN（G1 跟进项，见台账） |

> 首轮脚本记账缺陷（共享全局窗口未隔离、`--rm` 丢失退出容器日志、uniq 输出锚点不匹配）造成的中间 FAIL 已如实留档于 verdicts.jsonl，修正后复测全绿——修正的是验收脚本，不是产品代码。

## QA-0437~QA-0448 G2/P0 批次收敛登记（V13.x · 2026-12-26/27）

> G2 双账号全生命周期验收（判定 FAIL）产出的缺陷批次与 P0 专项的状态收敛；逐项验收细节见
> `defect-backlog.md`「QA-0437~QA-0448 批次补登」节与各 PR / 审计报告。本节登记主干收敛状态。

| 缺陷 | 修复（merge commit） | 状态 | 验收等级与残留 | 证据 |
|:---|:---|:---|:---|:---|
| QA-0437 提交死锁（P0） | PR #434（`78662988f`） | 已合并 | 主干镜像真实浏览器 10/10 PASS → **CLOSED_VERIFIED** | G2 报告 §8 |
| QA-0438 类型绑定死字段（P1） | PR #448（`5c0c72bac`）+ 销账 #449 | 已合并 | 生产镜像红绿对照（真实根因=域守卫白名单回退）→ **CLOSED_VERIFIED** | `docs/audits/2026-12-27-v132-qa0438-acceptance.md` |
| QA-0439 历史操作者失真（P1） | PR #440（`637636c3d`）+ 残留续修 #460（`0a48e2a21`） | 已合并 | **镜像级复验 9/9 PASS（2026-12-28）→ CLOSED_VERIFIED**：真实动作落 record+操作者三面一致+rated 富化+浏览器三面一致 | `docs/audits/2026-12-28-v134-qa0439-mirror-reverify.md` + run-manifests |
| QA-0440 批量删除假失败（P1） | PR #450（`301035215`） | 已合并 | 单元 7 例 + HTTP 契约 3 例 + layering + docs-gate 9/9；**PR-head 镜像复跑 NOT_RUN** → CLOSED（代码级） | `docs/audits/2026-12-26-v133-qa0440-batch-delete-atomicity.md` |
| QA-0441 升级不重算 SLA（P2） | — | OPEN | 需产品确认 SLA 语义 | G2 报告 §3 |
| QA-0442 pending 不联动暂停（P2） | — | OPEN | 需产品确认 SLA 语义 | G2 报告 §3 |
| QA-0443 /sla paused 无感知（P3） | — | OPEN | 无在飞修复 | G2 报告 §3 |
| QA-0444 分派规则统计恒 0（P3） | PR #452（`b02cafc7e`） | 已合并 | 单元红绿 + 反向注入 A/B/C/D + 整包回归；**真实 PG / 浏览器 E2E NOT_RUN** → CLOSED（代码级） | PR #452 描述 |
| QA-0445 WS 通知 403（P3） | — | OPEN | 无在飞修复 | G2 报告 §3 |
| QA-0446 审批失败关闭（P0） | PR #435（`017ca93f1`） | 已合并 | 镜像四场景 PASS（S1'/S2'/C2'/S3'）→ **CLOSED_VERIFIED** | PR #435 描述 + changelog 分片 |
| QA-0447 租户生命周期状态机（P0） | PR #437（`56f56baa9`）+ 归档 #442（`15377ebf3`） | 已合并 | 空卷生产镜像 F1-F15 全 PASS → **CLOSED_VERIFIED**；Refresh 链缺口另案在飞（v14-refresh-tenant） | `docs/audits/2026-12-26-v13-qa0447-final-acceptance.md` |
| QA-0448 开户并发一致性（P0） | PR #446（`73a3bc7cf`）+ 归档 #447（`cca03fdf7`） | 已合并 | P1-P4 并发场景 + 空卷镜像 → **CLOSED_VERIFIED** | `docs/audits/2026-12-27-v13-p0b2-final-acceptance.md` |

## PR #451 SSO 回调原子提交 —— 真实 PostgreSQL 并发复验（V14 · 2026-12-27）

> PR #451（merge `7cbf183f9`）交付时「真实 PG 并发 NOT_RUN」；本轮补齐。PG 专属事实：`ForUpdate()` 行锁仅在
> `dialect.Postgres` 分支生效，SQLite 既有用例不覆盖锁面。环境：本地 Docker `pgvector/pgvector:pg17`
> （容器 `itsm-qa451-pg`，:55433），每场景独立库，测试文件 `handlers/auth/sso_atomic_pg_test.go`
> （门控 `ITSM_SSO_ATOMIC_PG_DSN`，未设置整组 SKIP）随本报告入库。三轮工具红腿（r4/r5）如实留档。

| 判据 | 口径 | 结果 |
|:---|:---|:---:|
| 九场景顺序复跑（active/suspended/expired/deleted/pastDeadline/bindingFailure/existingFailure/inactiveUser/existing） | 真实 PG17 + 固定 RoundTripper IdP 替身 + PG 版拒绝触发器 | PASS（9/9：成功=200+1用户+1绑定；拒绝=401+零写入；**绑定失败→已建用户随事务回滚零残留**） |
| 并发双 state 回调（行锁串行化） | 同租户同 subject 双 state 并发 | PASS（200/200、users=1、bindings=1，无重复开户） |
| 暂停与回调交错 | 确定性先手 12 轮（偶数轮先暂停 / 奇数轮先锁 + 300ms 迟到方） | PASS（12/12：先暂停→401 零写入；先锁→200+1+1 且暂停行锁阻塞至提交后生效） |
| 连接池自锁对照（BPMN ReassignTask 缺陷类） | `MaxOpenConns=1` 单次 + 并发双回调 | PASS（均 200 完成；事务内不混用根 client） |
| 稳定性 | 两次连续全绿（r6 34.6s / r7 71.6s，后者 CPU 争抢下不变式依旧成立） | PASS |
| `-race` 构建 | 宿主机内存临界被系统终止两次 | NOT_RUN（如实留档；断言基于 DB 状态与 HTTP 事实） |
| 生产镜像级 / 浏览器 E2E / pg-integration-guard 接线 | — | NOT_RUN / NOT_RUN / NOT_RUN（建议后续把 `ITSM_SSO_ATOMIC_PG_DSN` 加入 pg-integration-guard 常驻 CI） |

判定：**PASS → CLOSED_VERIFIED（PG 并发面）**。证据：`docs/audits/2026-12-27-v14-sso-atomic-pg-reverify.md`。

## V25 · QA-0501 分派规则数字型条件等值判断（2027-01-01，基准 `origin/main@8a9eeb7d7`）

| 判据 | 结果 | 证据 |
|:---|:---:|:---|
| 分类/部门 `equals` 命中、`not_equals` 不命中（真实 Router/Handler + 真实规则写面） | PASS | `TestAssignmentRuleNumericConditionMatchHttp`（5 子例）；修复前 4 红 1 绿 → 修复后 5 绿 |
| 绑定规则自动分派真实落库 `assignee_id` | PASS | 同上子例 `绑定规则自动分派真实落库`；主干镜像对照：等值规则 `assignee_id=NULL` vs `greater_than` 规则 `assignee_id=1` |
| 修复镜像 API 复验 | PASS | `itsm-backend:v25-qa0495-wip`：`/assignment-rules/test` 等值 `matched=true`、不等值 `matched=false`；新工单自动分派 `assignee_id=1` |
| 真实浏览器验证（管理员 → 分配规则页 → 测试弹窗） | PASS | 修复前「未匹配。条件不匹配: category_id equals 9」→ 修复后「匹配成功，会分配给用户 ID 1…」（`output/v25-qa0495-rule-conditions/evidence/browser-*.png`） |
| 整包/相关回归 | PASS | `handlers/assignment_smart` ok；`internal/services` 相关用例 ok |
| 真实 PG 并发 / K8s / 生产部署 | NOT_RUN | 纯比较逻辑，不涉及事务写面；生产部署未授权 |

完整记录：`docs/audits/2027-01-01-v25-qa0495-assignment-rule-conditions.md`。
