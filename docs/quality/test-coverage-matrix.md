## 1. 存量测试资产

| 层级 | 数量/入口 | 覆盖范围 | 证据 |
|:---|:---|:---|:---|
| Unit | 1008 个 `itsm-backend/**/*_test.go` | 领域状态机、SLA 计算、权限策略、幂等、租户范围 | `find itsm-backend -name '*_test.go'` |
| Frontend Unit/Integration | 338 个 `*.test.*`（不含 node_modules） | 组件渲染、菜单权限、表单校验 | `find itsm-frontend -name '*.test.*'` |
| E2E | 74 个 `*.spec.ts`；`tests/e2e/`、`scripts/e2e-isolated-stack.sh` | 真实浏览器流程 | `find . -name '*.spec.ts'` |
| API Integration | `tests/api/`、`tests/fixtures/`、`scripts/itsm_api_runner.py` | 鉴权、持久化、租户隔离 | 目录与脚本存在 |
| Security | 19 个 security 相关文件；`.github/workflows/security.yml` | 越权、XSS、SSRF、依赖漏洞 | 目录与 workflow |
| Performance / DB | `tests/database/`、`.github/workflows/pg-pool-guard.yml`、`pg-bottleneck-guard.yml`、`pg-integration-guard.yml` | 连接池、慢查询、迁移唯一约束收敛、租户维度唯一键与幂等键 | workflow 存在 |
| Scenario | `docs/acceptance/`、`scripts/acceptance/` | 跨域工作流验收 | 目录存在 |
| 门禁 | 20 个 `.github/workflows/*.yml`；`scripts/docs-gate/` | 代码质量、契约、fresh install、GA | 文件清单 |

**未覆盖/未证实**：100/500/1000 并发与 10 万/100 万数据的容量结论；场景 A–G 完整证据链；
AI 准确率/命中率/Token 成本度量。


## 8. r61 执行记录（告警提升回写事件-工单关联 QA-0321）

> 隔离树 `fix/v4-r61-scoped-hardening`，基线 `origin/main@6223c8cf5`（未合并、未部署）。

| 命令 / 注入 | 环境 | 结果 | 备注 |
|:---|:---|:---|:---|
| `go test ./internal/alertpromotion/ -run 'TestPromoteRelinksTicketAfterIncidentVersionConflict\|TestPromoteFailsClosedWhenIncidentTicketLinkCannotBeWritten' -count=1 -v` | 修复前 | **FAIL / EXIT=1** | 用例1 写回仅 1 次（未重试）；用例2 期望 error 得到 nil |
| 反向注入 1：`if !errors.As(err, &conflict) \|\| reader == nil \|\| true {`（`MATCH_COUNT=1`，可编译） | 修复后 | **FAIL / EXIT=1** | 用例1 精确红：冲突未重试直接上抛 |
| 反向注入 2：`return result, err` → `_ = err`（`MATCH_COUNT=1`，可编译） | 修复后 | **FAIL / EXIT=1** | 用例2 精确红：关联失败被吞成成功 |
| `cp` + `cmp` 逐字恢复 `promoter.go` | 修复后 | **BYTE_IDENTICAL** | 两路注入后均逐字还原 |
| `go test ./internal/alertpromotion/ ./handlers/incident/ ./internal/services/ -count=1` | 修复后 | **PASS / EXIT=0** | 0.276s / 4.690s / 106.867s |
| `go build -p 1 -ldflags='-s -w' ./...` | 修复后 | **PASS / EXIT=0**（3m26s） | 串行去调试符号，规避本机 temp 卷 DWARF 空间尖峰 |
| `go vet ./internal/alertpromotion/ ./internal/services/`、pinned gofumpt v0.7.0 -l（3 文件） | 修复后 | **PASS / EXIT=0**、零输出 | |
| `DOCS_GATE_ARGS=--strict make docs-gate` | 复审治理文档后 | **PASS / 8 gates 0 failed** | 修复前 C.5 因 `documentation-governance.md` 91 天未复审（既有基线红）失败；复核内容后更新审查日期至 2026-12-12 |
| `bash scripts/parallel/gate-at-head.sh` | 修复后 | **判定行一致 / EXIT=0** | 当前门禁状态与 HEAD 基线一致，无本轮新引入红 |

**新增用例**（`internal/alertpromotion/promoter_test.go`）：
- `TestPromoteRelinksTicketAfterIncidentVersionConflict`：version=1 写回冲突后按服务端 version=2 重试，
  保留并发写入的 `workflowInstanceId` 与原有 `alertId`，落 `ticketId=77`，去重登记不释放。
- `TestPromoteFailsClosedWhenIncidentTicketLinkCannotBeWritten`：关联写永久失败时上抛错误，
  事件/工单 ID 仍回传排障，`forgotten==0`、`marked==0`。

未执行：场景 A–G、Playwright E2E、真实 PG 并发、空卷首装、升级预检、备份恢复、两租户 IDOR 矩阵；Gate 3/4/5/6 不变。


## 9. r65 执行记录（PR #268 rebase 复核，无新增业务代码）

> 隔离树 `/private/tmp/itsm-r65-rebase`，分支 `fix/v4-r61-scoped-hardening`，
> 从 `origin/main@b2ef6d94a` rebase 到 `origin/main@8e4b98fe4`（未合并/未部署）。

| 命令 / 检查 | 环境 | 结果 | 备注 |
|:---|:---|:---|:---|
| `git rebase origin/main` + 四处冲突逐项保留双方条目 | 隔离树 | **SUCCESS**，冲突标记数 0 | CHANGELOG 保留 r43/r56/r61；QA-0320 与 QA-0321 并存；治理审查日 2026-12-12 |
| `go test ./internal/alertpromotion/ ./handlers/incident/ ./internal/services/ -count=1` | 新基线，`GOTMPDIR` 独占 | **PASS / EXIT=0**（0.394s / 4.702s / 105.135s） | 三包无 FAIL |
| 反向注入 `if !errors.As(err, &conflict) \|\| true {`（`MATCH_COUNT=1`，仍可编译） | 新基线 | **FAIL / EXIT=1** | `TestPromoteRelinksTicketAfterIncidentVersionConflict` 精确红：版本冲突未重试直接上抛 |
| `cp` + `cmp` 恢复 `promoter.go` | 新基线 | **RESTORED_BYTE_IDENTICAL=YES** | 工作树无注入残留 |
| `go build -p 1 -ldflags='-s -w' ./...` | 新基线 | **PASS / EXIT=0** | 串行去调试符号规避本机 DWARF temp 尖峰 |
| `go vet ./internal/alertpromotion/... ./handlers/incident/... ./internal/services/...` | 新基线 | **PASS / EXIT=0** | 零输出 |
| `go run mvdan.cc/gofumpt@v0.7.0 -l`（3 个改动 Go 文件） | 新基线 | **PASS / EXIT=0**，零输出 | pinned 版本 |
| `DOCS_GATE_ARGS=--strict make docs-gate` | 新基线 | **PASS / 8 gates 0 failed** | C.8 分层收敛 0 failures |
| `git push --force-with-lease origin HEAD:fix/v4-r61-scoped-hardening` | 推送后 | **SUCCESS** | 仅重写自有 PR 分支 |
| `gh pr view 268 --json mergeable,mergeStateStatus` | 推送后 | **`mergeable=MERGEABLE`, `mergeStateStatus=BLOCKED`** | 技术性 CONFLICTING 已解除；BLOCKED 为分支保护等待用户 review，按口径不计阻断 |

本轮未产生新的业务用例：上表反向注入用于证明 r61 判别用例在新基线仍有判别力。
场景 A–G、Playwright E2E、真实 PG 并发、空卷首装、升级预检、备份恢复、两租户 IDOR 矩阵未执行，Gate 3/4/5/6 不变。


## 7. r55 执行记录（业务恢复确认白名单漂移 B-r54-1）

> 隔离 worktree `fix/v4-r55-confirm-recovery-status-source`，基线 `origin/main@7bdcd16aa`（未合并、未部署）。

| 命令 / 注入 | 结果 | 备注 |
|:---|:---|:---|
| 新增 `TestConfirmRecoveryStatusWhitelistDerivesFromStateMachine`，修复前跑assigned子例 | **FAIL / EXIT=1** | 两条断言精确红：message「当前事件状态不允许此操作」≠「当前事件状态不允许业务恢复确认」；metadata 残留 `recoveryPendingBy/At/Note` |
| 反向注入：在状态机推导 case 前补回 `case current.Status == common.IncidentStatusAssigned:`（`MATCH_COUNT=1`，可编译） | **FAIL / EXIT=1** | 同一子例同样两条断言精确红，证明白名单推导是判别力来源 |
| `cp` + `cmp` 逐字恢复 | `CMP=byte-identical` | 注入后源码与备份逐字一致；无 `REVERSE-INJECTION`/`NEUTRALIZED` 哨兵残留 |
| `go test ./handlers/incident/ -run '^TestConfirmRecovery' -count=1 -v`（修复后） | **PASS / EXIT=0**，9 例含 10 状态子例全绿 | 既有 8 例恢复确认契约不回归；被放行状态 ⊆ 状态机允许 resolve |
| `go test ./handlers/incident/ -count=1`（整包） | **PASS / EXIT=0**，4.772s | 无回归 |
| `go vet ./handlers/incident/` / pinned `gofumpt v0.7.0 -l`（两文件） | 均 EXIT=0、零输出 | Lint 干净 |
| `go build ./...`（默认带 DWARF） | **FAIL（环境红）** | `dsymutil`/`clang` 报 `No space left on device`，发生在链接阶段生成 `.dwarf`，非编译错误；本机 temp 卷并行链接耗尽空间 |
| `go build -p 1 -ldflags='-s -w' ./...`（串行 + 去调试符号） | **PASS / EXIT=0** | 绕开 DWARF 空间尖峰后全量编译链接通过，证明源码无编译错；默认 `go build ./...` 的红为环境红 |

未执行：场景 A–G、Playwright E2E、真实 PostgreSQL、空卷首装、升级预检、备份恢复、两租户 IDOR 矩阵；Gate 3/4/5/6 状态不变。

## 8. r57 执行记录（重开再接单重置首次响应 QA-0317）

> 隔离 worktree `fix/v4-r57-accept-first-response`，基线 `origin/main@7bdcd16aa`（未合并、未部署）。
> 只跑 Go 层；场景 A–G / Playwright E2E / 空卷首装 / 升级预检 / 备份恢复**本轮未执行**，Gate 3/4/5/6 状态不变。

| 命令 / 注入 | 环境 | 结果 | 备注 |
|:---|:---|:---|:---|
| `go test ./internal/services/ -run '^TestAcceptTicket(PreservesFirstResponseAtOnReopen\|SetsFirstResponseAtOnFirstAccept)$' -count=1 -v`（修复前） | 修复前隔离树 | **FAIL / EXIT=1** | 保留用例精确红（期望 `2026-12-01T09:30:00Z`，实际 `2026-12-11T23:07+08:00`）；首次落戳对照用例绿 |
| 反向注入：无条件 `SetFirstResponseAt(now)`（`MATCH_COUNT=1`，仍可编译） | 修复后代码 | **FAIL / EXIT=1** | 同一断言精确红，证明 `IsZero()` 守卫是判别力来源 |
| `cp` + `cmp` 逐字恢复 | 单文件 | **CMP=byte-identical** | 无残留注入（grep 哨兵 0 命中） |
| `go test ./internal/services/ -run '^TestAcceptTicket(Preserves...\|Sets...)$' -count=1 -v`（恢复后） | 修复后 | **PASS / EXIT=0** | 两例全绿 |
| `go test ./internal/services/ -count=1` | 修复后 | **PASS / EXIT=0**，95.540s | 整包全绿 |
| `go test ./handlers/ticket/ -count=1` | 修复后 | **PASS / EXIT=0**，0.935s | 相关域回归 |
| `go vet ./internal/services/`、`go run mvdan.cc/gofumpt@v0.7.0 -l`（两文件） | 修复后 | **PASS**：EXIT=0 / 零输出 | 静态检查干净 |

**新增用例**（并入 `itsm-backend/internal/services/ticket_workflow_accept_owner_test.go`，不新建 `.go` 避免 C.6.4 产物面棘轮）：
- `TestAcceptTicketPreservesFirstResponseAtOnReopen`：`status=open` 且已落首次响应的工单接单后仍保留原 `first_response_at`，状态推进到 `in_progress`。
- `TestAcceptTicketSetsFirstResponseAtOnFirstAccept`：首次接单必须落下 `first_response_at`（防「只保留不写」的假修复）。

**关键数据库验证**：修复前重开再接单后 `ticket.first_response_at` 被改为当前时间；修复后保留 `2026-12-01T09:30:00Z` 原值，而 `sla_states.first_response_at` 从未被本路径触碰——两处一致性不再被覆盖破坏。

## 8. r59 执行记录（邮件报修人工修正半提交 QA-0319）

> 隔离 worktree `fix/v4-r58-email-correction-atomicity`，由 `origin/main@7bdcd16aa` 开发、rebase 到 `1dd23e7f1a`（未合并、未部署）。
> 只跑 Go 层与文档门禁；场景 A–G / Playwright E2E / 空卷首装复跑 / 升级预检 / 备份恢复**本轮未执行**，Gate 3/4/5/6 状态不变。

| 命令 / 注入 | 环境 | 结果 | 备注 |
|:---|:---|:---|:---|
| `go test ./handlers/email_intake -run 'TestApplyCorrections' -count=1`（修复前） | 修复前隔离树 | **FAIL / EXIT=1** | 失败注入用例精确红：`version` 期望 1、实际 2；成功路径用例绿 |
| 反向注入 1：`field_sources` 写回根客户端 `o.client`（`MATCH_COUNT=1`，仍可编译） | 修复后代码 | **FAIL / EXIT=1** | 失败注入用例精确红：写入脱离事务，报 `database table is locked` |
| 反向注入 2：`tx.Commit()` 改为 `tx.Rollback()`（`MATCH_COUNT=1`，仍可编译） | 修复后代码 | **FAIL / EXIT=1** | 成功路径用例精确红：版本仍为 1，三处写入不可见 |
| `cp` + `cmp` 逐字恢复（两次） | 单文件 | **BYTE_IDENTICAL** | 无残留注入 |
| `go test ./handlers/email_intake -count=1` | 修复后 | **PASS / EXIT=0**，1.697s | 整包全绿 |
| `go test ./handlers/... -count=1` | 修复后 | **PASS / EXIT=0**，16m45s | 69 个 handler 包全绿 |
| `go build -p 1 -ldflags='-s -w' ./...`、`go vet ./handlers/email_intake` | 修复后 | **PASS**：EXIT=0 | 全量编译 + 目标包静态检查 |
| `go run mvdan.cc/gofumpt@v0.7.0 -l`（两文件） | 修复后 | **PASS**：零输出 | pinned 版本，非本地新版 |
| `bash scripts/docs-gate/run-all.sh --strict` | 文档复审后 | **PASS**：8/8，EXIT=0 | 复审前因 `documentation-governance.md` 超过 90 天阈值 C.5 FAIL；实际复审后更新审查日期 |

**新增用例**（`itsm-backend/handlers/email_intake/orchestrator_correction_atomicity_test.go`）：
- `TestApplyCorrections_AnalysisWriteFailureRollsBackConversation`：注入 AI 分析写入失败，断言会话版本、状态、字段来源与分析记录全部保持原值。
- `TestApplyCorrections_CommitsAllReviewStateTogether`：成功路径断言会话 `version=2`、`NEED_INFORMATION`、字段来源 `human`，分析记录 `corrected` + 审阅人 + 修订内容同时可见。

**关键数据库验证**：修复前失败注入后 `email_conversations.version` 已是 2、`field_sources.title` 仍为 `ai`、`email_intake_analyses.status` 仍为 `pending`；修复后三处写入同事务，失败整笔回滚，成功整笔落库。

**未执行**：浏览器 E2E（无 Screenshot/Trace/Network Log）、场景 A–G、真实 PG 集成、首装/升级/备份恢复；Gate 3/4/5/6 不因本轮转绿。

## 9. r60 执行记录（问题重开 SLA QA-0320）

> 隔离 worktree `fix/v4-r60-problem-reopen-sla`，基线 `origin/main@0439958cd2`（未合并、未部署）。

| 命令 / 注入 | 结果 | 备注 |
|:---|:---|:---|
| `go test ./handlers/problem/ -run 'TestProblemService_Reopen' -count=1 -v`（修复前） | **FAIL / EXIT=1** | 精确红三项：`active != breached`、`resolved_at` 未清、`FindOverdueAggregateIDs` 空；未绑定对照用例绿 |
| 反向注入：移除原子路径 `recordReopenOnSLAInTx` 调用（`MATCH_COUNT=1`，仍可编译） | **FAIL / EXIT=1** | 同三项精确红，证明判别力来源 |
| `cp` + `cmp` 逐字恢复 | `RESTORE=byte-identical` | 注入后源码与备份逐字一致 |
| 修复后同命令（两例） | **PASS / EXIT=0** | 重开后 SLA 回 active、逾期扫描命中；未绑定重开不失败 |
| `go test ./handlers/problem/ ./service/sla/ ./internal/services/ -count=1` | **PASS / EXIT=0**（2.268s / 1.733s / 124.788s） | 相关三包 |

环境：SQLite 内存库（`enttest.Open`）+ 真实 `sla.Store`；未用真实 PG、未启浏览器、未部署。


## 5. r47 执行记录（技能审批竞态 QA-0313）

> 隔离 worktree `fix/v4-r47-reject-candidate-cas`，基线 `origin/main@9195502ec`（未合并、未部署）。

| 命令 / 注入 | 结果 | 备注 |
|:---|:---|:---|
| `go -C itsm-backend test ./handlers/learning/ -run 'TestRejectCandidate_(ConcurrentPublishMustNotBeOverwritten\|StillRejectsAccepted)$' -count=1 -v`（修复前） | **FAIL / EXIT=1** | 竞态用例精确红：`An error is expected but got nil`；正常拒绝用例绿 |
| 反向注入 1：移除 `StatusNEQ(published)`（`MATCH_COUNT=1`） | **FAIL / EXIT=1** | 同一断言精确红，证明 CAS 谓词是判别力来源 |
| 反向注入 2：`n==0` 守卫替换为 `_ = n`（`MATCH_COUNT=1`） | **FAIL / EXIT=1** | 同一断言精确红；保留编译通过避免「红」来自构建失败 |
| `cp` + `cmp` 逐字恢复（两次） | `RESTORE_*_BYTE_IDENTICAL=0` | 注入后源码与备份逐字一致 |
| 修复后同命令（两例） | **PASS / EXIT=0**，0.931s | 并发发布后拒绝失败、已发布版本保留；正常拒绝仍成功 |
| 环境 | 共享内存 SQLite 双连接 + `s.now()` 注入并发发布 | 确定性复现，无 goroutine / 栅栏；未用真实 PG、未启浏览器、未部署 |

未执行：场景 A–G、Playwright E2E、真实 PostgreSQL、空卷首装、升级预检、备份恢复；Gate 3/4/5/6 状态不变。


## 4. r34 执行记录（SLA 多级升级 QA-0308）

> 隔离 worktree `fix/v4-r34-tenant-write-guard`，基线 `origin/main@d5f538a3`（未合并、未部署）。

| 命令 | 结果 | 备注 |
|:---|:---|:---|
| `go test ./handlers/escalation_matrix/ -run 'TestProcessSLAEscalations_MultiLevel' -count=1 -v`（修复前） | **FAIL**，EXIT=1 | 两例精确红：L1=1≠3 / L2=2≠3；日志 `Alert escalation skipped (claimed by concurrent scan)` 在 L2 误报 |
| 反向注入：脚本移除 `alert.EscalationLevel = nextLevel.Level`（`MATCH_COUNT=1` 断言） | **FAIL（预期）**，两例精确红，EXIT=1 | 证明测试对新缺失效锁有判别力，非假绿 |
| `cp` 恢复 + `cmp` 逐字校验 | `RESTORE_BYTE_IDENTICAL=YES` | 无残留改动 |
| 修复后同命令 + `TestEscalateToLevelByMatrix_ClaimOnce` | **PASS**，0.279s | 多级推进到 L3、幂等不越级、claim-once 去重仍绿 |
| `go test ./handlers/escalation_matrix/ -count=1` | **PASS**，0.946s | 全包回归 |
| `go test ./... -count=1` | **PASS**，EXIT=0，4m20s | 全后端包无 FAIL，含 `tests/{multi_tenant,rbac,scenarios,contract}` |
| `go build ./...` | EXIT=0 | 全模块编译 |
| `go vet ./handlers/escalation_matrix/` | EXIT=0 | 静态检查 |
| `go run mvdan.cc/gofumpt@v0.7.0 -l`（两文件） | 无输出 | pinned 版本格式干净 |
| `bash scripts/docs-gate/run-all.sh --strict` | 8/8 gate PASS，EXIT=0 | docs-gate 全绿 |

未执行：场景 A–G、Playwright E2E、真实 PostgreSQL 集成、空卷首装、升级预检、备份恢复（Gate 3/4/5/6 状态不变）。


## 2. 本轮新增测试

> r34 更新（基于 `origin/main@d5f538a3`）：下表 r30 条目为历史记录；r34 条目见 §4。

| 测试 | 类型 | 判别力 |
|:---|:---|:---|
| `TestTxScopeGuardAnalyzerFixtures` | 单元（AST 自证） | 5 阳性夹具必须红、5 阴性夹具必须绿；分析器变弱即失败 |
| `TestProductionCodeHasNoTxScopePoolBorrow` | 静态门禁 | 扫描数下限 200 防假绿；零违规断言 |

**反向注入要求**（本轮做，结果回填 PR body）：
1. 把 `database.WithTenantSQL` 放进带 `*sql.Tx` 参数的夹具 → 阳性用例必须红；
2. 把判据改成前缀匹配（误伤 `WithTenantSQLTx`）→ 阴性用例必须红；
3. 把扫描目录限制为单个文件 → `files < 200` 守卫必须红。


## 3. 本轮执行记录

> 仅下列命令的结果可视为本轮真实执行；其他轮次的历史数据在对应 PR 中。

| 命令 | 环境 | 结果 | 备注 |
|:---|:---|:---|:---|
| `go test ./internal/layering/ -run 'TestTxScopeGuardAnalyzerFixtures\|TestProductionCodeHasNoTxScopePoolBorrow' -count=1` | 隔离 worktree `fix/v4-r30-tx-scope-guard` | **PASS**，11 夹具 + 全仓扫描，3.634s | 5 阳性 / 5 阴性夹具全绿 |
| 反向注入：新增 `database/zzz_guard_probe_tmp.go`（tx 参数 + 池读） | 同上 | **FAIL（预期）**，精确定位 `database/zzz_guard_probe_tmp.go:10 (guardScopeProbe)`，EXIT=1 | 证明守卫有判别力 |
| 删除探针后重跑上述守卫 | 同上 | **PASS**，EXIT=0 | 恢复后无残留违规 |
| `go test ./... -count=1` | 同上 | **PASS**，EXIT=0，全包无 FAIL | 含 `tests/multi_tenant`、`tests/scenarios`、`tests/rbac`、`internal/services` |
| `go build ./...` | 同上 | **PASS**，EXIT=0 | — |
| `go vet ./...` | 同上 | **PASS**，EXIT=0 | — |
| `go run mvdan.cc/gofumpt@v0.7.0 -l internal/layering/tx_connection_scope_guard_test.go` | 同上 | **PASS**，EXIT=0，零输出 | pinned 版本，非本地新版 |
| `bash scripts/docs-gate/run-all.sh --strict` | 同上 | **PASS**，8 total / 0 failed | C.8 L.1 仍 124 个生产文件，未触发棘轮 |


## 3b. r31（2026-12-09）本轮执行记录

| 命令 | 环境 | 结果 | 备注 |
|:---|:---|:---|:---|
| `GATE_RUN_ID=r31fresh1 scripts/fresh-install-gate.sh` | 隔离 worktree；从源码构建 itsm-init 镜像；全新命名卷 | **PASS**，EXIT=0，12m50s | 迁移 98 / 空 checksum 0 / 流程定义 21 / 绑定 10 / 悬空 0 / 索引序列 4/4 / 重复索引 0 |
| `GATE_RUN_ID=r31inspect1 GATE_BUILD=0 GATE_KEEP=1 scripts/fresh-install-gate.sh` | 同上，复用镜像并保留栈 | **PASS**，21s | 用于读取基线实测值（详见 `deployment-validation.md` §3） |
| 判别性探针：一次性门禁库 `UPDATE users SET active=false`（admin）+ `DELETE FROM menus`（基线租户） | 同一临时库，随后 `down -v` | **非绿（预期）**：`admin=0`、`menus=0` | 证明新增两条断言不是恒真；未触碰 prod |
| `GATE_RUN_ID=r31verify1 GATE_BUILD=0 scripts/fresh-install-gate.sh` | 增强后脚本，全新卷 | **PASS**，EXIT=0 | 新断言 roles≥15 / permissions≥100 / menus≥50 / role_permissions≥300 / departments≥5 / teams≥5 / catalogs≥10 / items≥10 |
| `bash -n scripts/fresh-install-gate.sh` | 同上 | **PASS**，EXIT=0 | — |
| `GATE_RUN_ID=r31final GATE_BUILD=0 scripts/fresh-install-gate.sh` | 汇总日志格式修正后最终复验 | **PASS**，EXIT=0 | `roles=20|permissions=173|menus=101|role_permissions=745|departments=14|teams=10|catalogs=22|catalog_items=16` |
| `bash scripts/docs-gate/run-all.sh --strict` | 同上 | **PASS**，8 total / 0 failed | C.8 棘轮未触发 |

**新增回归资产**：`scripts/fresh-install-gate.sh` 的 10 条身份/RBAC/服务目录断言，随 CI
`fresh-install-gate` workflow 每次运行。r31 未执行 Go 测试、Playwright E2E、场景 A–G。


## 4. E2E 真实性纪律

- 真实浏览器未执行的测试**不得**标记 E2E Passed；本轮没有执行浏览器用例。
- 禁止用直接改数据库代替用户登录/建单/受理/关闭的用户操作。
- 每个 E2E 必须采集：Screenshot、Trace、Network Log、Console Error、API Response、关键 DB 状态。
- 本轮环境探测：Docker 29.6.1 可用；PostgreSQL 127.0.0.1:5433 accepting；
  Playwright chromium 缓存存在；新 worktree 的 `node_modules` 缺失（按项目约定软链规范树）。
  环境可用 ≠ 已执行。


## 5. V4.0 r32 — 升级矩阵配置软删复活回归（QA-0307）

> 证据对应隔离 worktree `fix/v4-r32-escalation-config-revive`，基于 `origin/main@3ce450f1c`。
> 本轮只跑 Go 层；场景 A–G / E2E / 空卷首装 / 备份恢复**本轮未执行**。

| 命令 | 环境 | 结果 | 备注 |
|:---|:---|:---|:---|
| `go test ./handlers/escalation_matrix -run 'TestEscalationMatrixStore_(ReSaveAfterSoftDelete\|DeleteIgnoresSoftDeletedRow\|TenantIsolation)' -count=1 -v` | 修复前隔离树 | **FAIL（预期）** | 两断言红：`ReSave` Load 得到 nil；`Delete` 物理清除软删行；租户隔离用例绿作对照 |
| `go test ./handlers/escalation_matrix -run 'TestEscalationMatrixStore_ReSaveAfterSoftDelete' -count=1` | 反向注入：移除 Save 的 `DeletedAtIsNil()` | **FAIL（预期）**，精确红在「软删后再次保存必须可读回」 | 证明主用例有判别力 |
| `go test ./handlers/escalation_matrix -run 'TestEscalationMatrixStore_DeleteIgnoresSoftDeletedRow' -count=1` | 反向注入：移除 Delete 的 `DeletedAtIsNil()` | **FAIL（预期）**，精确红在「不物理清除软删行」 | 证明第二用例有判别力 |
| `cp` 恢复 + `cmp` | 同上 | **CMP_IDENTICAL=YES** | 与修复后备份逐字一致 |
| 上述 3 用例重跑 | 修复后隔离树 | **PASS**，0.285s | 全部绿 |
| `go test ./handlers/escalation_matrix ./handlers/systemconfig ./internal/services -count=1` | 修复后隔离树 | **PASS**，3 包 ok（`internal/services` 104s，含真实 PG 子例） | — |

**新增用例**（`itsm-backend/handlers/escalation_matrix/escalation_matrix_store_softdelete_test.go`）：
- `TestEscalationMatrixStore_ReSaveAfterSoftDelete`：软删 → 重存 → 读回，锁定「API 成功必须状态正确」。
- `TestEscalationMatrixStore_DeleteIgnoresSoftDeletedRow`：Delete 不物理清除软删历史行。
- `TestEscalationMatrixStore_TenantIsolation`：A 租户软删/重存不影响 B 租户配置（租户边界对照）。


## 6. r46 — 技能发布 CAS 门禁判别性回归

| 命令 | 环境 | 结果 |
|:---|:---|:---|
| `go test ./handlers/learning/ -run TestPublishCandidate_ConcurrentRejectionMustNotBePublished -count=1` | 修复前 | **FAIL**，精确定位 `An error is expected but got nil` |
| 反向注入：移除 `StatusEQ(accepted)` + 0 行守卫（`MATCH_COUNT=1/1`） | 修复后代码 | **FAIL**，同一断言精确红 |
| `cp` + `cmp` 逐字恢复 | — | `RESTORE_BYTE_IDENTICAL=YES` |
| 同上测试 | 修复后 | **PASS** |
| `go test ./handlers/learning/ -count=1` | 修复后 | **PASS**（含既有 31 例） |
| `go build ./...` / `go vet ./handlers/learning/` / pinned gofumpt v0.7.0 | 修复后 | 见本轮 quality report |
| `bash scripts/docs-gate/run-all.sh --strict` | 修复后 | 见本轮 quality report |

环境：隔离 worktree，共享内存 SQLite（两连接经 `SkillVersion.Create` hook 精确注入 TOCTOU 窗口）；**未使用真实 PostgreSQL，未启动浏览器，未部署服务**。


## 6. V4.0 r48 — 业务恢复确认可重试性（QA-0314）

> 隔离 worktree `fix/v4-r48-incident-recovery-retry`，基线 `origin/main@3d07db231`（已含 #248）。
> 本轮只跑 Go 层与文档门禁；场景 A–G / Playwright / 真实 PG / 空卷首装 / 升级预检 / 备份恢复**未执行**。

| 命令 | 环境 | 结果 | 备注 |
|:---|:---|:---|:---|
| `go test ./handlers/incident/ -run 'TestConfirmRecovery' -count=1`（修复前） | 隔离树，未改生产代码 | **FAIL（预期）**，EXIT=1 | 两例精确红在 `Should not be: true`（`recoveryConfirmed` 在生命周期失败后已落库） |
| `go test ./handlers/incident/ -run 'TestConfirmRecovery' -count=1`（反向注入） | 在 pending 写入处提前补 `metadata["recoveryConfirmed"]=true`（`MATCH_COUNT=1`） | **FAIL（预期）**，EXIT=1 | 两例再次精确红，证明用例锁定的是「确认标记不得早于生命周期」而非别的分支 |
| `cp` 备份 + `cmp` 逐字恢复 | 同上 | `RESTORED=byte-identical` | 无残留哨兵 |
| `go test ./handlers/incident/ -run 'TestConfirmRecovery' -count=1`（修复后） | 同上 | **PASS**，0.595s | 两例新增 + 6 例存量（终态/重复 409、租户/非属主、空说明、缺工单、成功闭环）全部绿 |
| `go test ./handlers/incident/ -count=1` | 同上 | **PASS**，5.656s | 事件域全包回归 |
| `go build ./...` | 同上 | **PASS**，EXIT=0 | 全模块编译 |
| `go vet ./handlers/incident/` | 同上 | **PASS**，EXIT=0 | — |
| `go run mvdan.cc/gofumpt@v0.7.0 -l handlers/incident/service.go handlers/incident/recovery_contract_test.go` | 同上 | **PASS**，零输出 | pinned 版本，非本地新版 |
| `go test ./... -count=1`（首次） | 同上，默认 `GOTMPDIR` | **FAIL（环境）**，EXIT=1 | Go 在 14m 运行中把 `$WORK/go-build2757713645` 整个目录删掉：`vet.out` / `importcfg` / 测试二进制 `no such file or directory`。不是编译错误（同树 `go build ./...` EXIT=0），本机另有并行 Go 会话共用 `/var/folders` 临时目录 |
| `GOTMPDIR=/private/tmp/itsm-r48-gotmp go test ./... -count=1` | 同上，独占临时目录 | **PASS**，EXIT=0，25m51s，139 个 `ok` 包，零 `FAIL` | 含 `tests/{contract,multi_tenant,parity,rbac,scenarios}`；首次红按环境问题归因，不作为本批缺陷 |
| `bash scripts/docs-gate/run-all.sh --strict` | 同上 | **PASS**，8 total / 0 failed（最终文档态复跑） | C.8 L.1 仍 124 个生产文件，未触发棘轮 |

**新增判别用例**（`itsm-backend/handlers/incident/recovery_contract_test.go`）：
- `TestConfirmRecoveryResolveFailureRemainsRetryable`：注入 `ResolveIncident` 失败 → 无正式确认标记 → 故障解除后原样重试可关闭，
  原 `alertId` / `recoveryNote` 不丢失。
- `TestConfirmRecoveryCloseFailureRemainsRetryable`：从 `resolved` 起，注入 `CloseIncident` 失败 → 同上可重试闭环。

**未执行/不等于通过**：用例使用共享内存 SQLite 夹具与接口级瞬时故障注入，未覆盖真实 PostgreSQL 事务冲突、
浏览器端操作与审计 UI；因此 Gate 3/4/5/6 状态不变。
fix(incident): keep business recovery confirmation retryable)


## 6. V4.0 r44 — 工单重开时间戳清理回归（QA-0310）

> 证据对应隔离 worktree `fix/v4-r44-ticket-reopen-state`，基于 `origin/main@68090d869`。
> 本轮只跑 Go 层；场景 A–G / E2E / 空卷首装 / 升级预检 / 备份恢复**本轮未执行**。

| 命令 | 环境 | 结果 | 备注 |
|:---|:---|:---|:---|
| `go test ./internal/services -run TestTicketWorkflowService_ReopenTicket_ClearsResolutionTimestamps -count=1 -v` | 修复前隔离树（首次编译 3m43s） | **FAIL（预期）** | 精确红在两断言：`resolved_at`/`closed_at` 仍非空；status/version 通过 |
| 反向注入：从 CAS 更新链移除 `ClearResolvedAt().ClearClosedAt()` | 修复后隔离树 | **FAIL（预期）** | 同样精确红在两断言，证明用例有判别力 |
| `cp` 备份恢复 + `cmp` | 同上 | **逐字一致** | 与修复后源码逐字相同 |
| `go test ./internal/services -run TestTicketWorkflowService_ReopenTicket -count=1 -v` | 修复后隔离树 | **PASS 2/2**，0.252s | 新用例 + 既有 `ClosedIsTerminal` 守卫均绿 |
| `go test ./internal/services ./handlers/ticket ./handlers/ticket_workflow -count=1` | 修复后隔离树 | **PASS 3 包 ok**（`internal/services` 120.6s） | — |
| `go build ./...`、`go vet ./internal/services/` | 修复后隔离树 | **EXIT=0 / EXIT=0** | — |
| `go run mvdan.cc/gofumpt@v0.7.0 -l <2 changed .go>` | 修复后隔离树 | **零输出** | pinned 版本无格式差异 |

**新增用例**（`itsm-backend/internal/services/ticket_workflow_service_test.go`）：
- `TestTicketWorkflowService_ReopenTicket_ClearsResolutionTimestamps`：resolved 工单带非空 `resolved_at`/`closed_at`，重开后断言 status=open、版本 +1、两时间字段清零。为不触发 C.6.4 产物面棘轮，用例并入既有测试文件而非新建 `.go`。


## 6. V4.0 r42 — 实例详情页错误诚实性回归（QA-0309）

> 证据对应隔离 worktree `fix/v4-r42-instance-detail-error-honesty`，基于 `origin/main@68090d869`。
> 本轮只跑前端组件层；场景 A–G / E2E / 空卷首装 / 备份恢复 / Go 全量**本轮未执行**。

| 命令 | 环境 | 结果 | 备注 |
|:---|:---|:---|:---|
| `npx jest --coverage=false --runTestsByPath '.../WorkflowInstanceDetail.error-honesty.test.tsx'` | 修复前隔离树 | **FAIL：3/3** | 摘要失败无「实例信息加载失败」、任务失败无「任务列表加载失败」、历史重试按钮无重发请求 |
| 反向注入 1：移除 `setInstanceFailed(...)` | 修复后隔离树 | **FAIL：1/3（精确）** | 仅摘要用例红 |
| 反向注入 2：移除 `setTasksFailed(...)` | 修复后隔离树 | **FAIL：1/3（精确）** | 仅任务用例红 |
| 反向注入 3：移除执行历史 `onAction` | 修复后隔离树 | **FAIL：1/3（精确）** | 仅历史重试用例红 |
| `cp` 恢复 + `cmp` | 同上 | **逐字一致** | 三次注入后均恢复 |
| 同命令重跑 | 修复后隔离树 | **PASS：3/3** | — |
| `npx jest --coverage=false --runTestsByPath <4 个 Detail 测试文件>` | 修复后隔离树 | **PASS：4 suites / 29 tests** | 含既有进度/终态回归 |
| `npx jest --coverage=false src/components/workflow/__tests__` | 修复后隔离树 | **PASS：14 suites / 175 tests** | 工作流组件全集 |
| `npx tsc --noEmit` | 修复后隔离树 | **EXIT=0** | — |
| `npm run lint:check` | 修复后隔离树 | **EXIT=0**（0 errors / 11 warnings） | warnings 均为存量未使用 disable 指令，本轮 diff 未触及 |
| `npm run lint:antd` | 修复后隔离树 | **EXIT=0** | 存量均在基线内 |
| `DOCS_GATE_ARGS=--strict make docs-gate` | 修复后隔离树 | **PASS：8 total / 0 failed** | C.1–C.8 全绿 |

**新增用例**：`itsm-frontend/src/components/workflow/__tests__/WorkflowInstanceDetail.error-honesty.test.tsx`，
三例分别锁定「摘要失败 ≠ 加载中 / 旧快照」「任务失败 ≠ 暂无任务」「历史重试必须重发请求」。


## 6. V4.0 r41 — 工作流实例列表分页与错误态（QA-0309）

> 隔离 worktree `/private/tmp/itsm-r41-workflow-instance-pagination`，基线 `origin/main@977ec54b1`，未合并/未部署。
> 本轮只跑前端 Jest/类型/静态门禁；场景 A–G、Playwright E2E、Go 全量、PG 集成、空卷首装、升级预检、备份恢复均**未执行**。

| 命令 | 环境 | 结果 | 备注 |
|:---|:---|:---|:---|
| `npx jest --runTestsByPath 'src/app/(main)/workflow/instances/__tests__/page.test.tsx' --coverage=false --runInBand` | 修复前 | **FAIL**，EXIT=1，2 新例红 / 2 存量例绿 | 精确红：`pageSize=50` ≠ 10；找不到「实例列表加载失败」而显示空态 |
| 反向注入 ①：把 `pageSize: INSTANCE_PAGE_SIZE` 改回 `50`（断言匹配数=1） | 修复后代码注入旧缺陷 | **FAIL（预期）**，EXIT=1，仅分页用例红 | 证明第 51 条可达断言有判别力 |
| `cp` 恢复 + `cmp` | 同上 | `RESTORE1_OK` | 逐字一致 |
| 反向注入 ②：渲染 state 去掉 `listError` 分支（断言匹配数=1） | 修复后代码注入旧缺陷 | **FAIL（预期）**，EXIT=1，仅错误态用例红 | 证明「失败伪装为空」断言有判别力 |
| `cp` 恢复 + `cmp` | 同上 | `RESTORE2_OK` | 逐字一致 |
| 同上 Jest 命令 | 修复后 | **PASS**，EXIT=0，4/4 | 防抖/乱序两存量例仍绿 |
| `npx jest --coverage=false --runInBand --testPathPattern='workflow/instances'` | 修复后 | **PASS**，EXIT=0，4/4 | 相关目录全绿 |
| `npm run type-check` | 修复后 | EXIT=0 | `tsc --noEmit` |
| `npx eslint <两个改动文件>` | 修复后 | EXIT=0，0 error / 1 warning | 唯一 warning 是未改动行 107 的存量无效 disable 指令；基线 stdin 同报，非本轮引入 |
| `npm run lint:antd` | 修复后 | EXIT=0 | 无新增旧版 API |
| `npm run test:unit`（全量） | 修复后 | **335/340 suites、3674 passed / 6 failed / 6 skipped**，EXIT=1 | 失败集中在登录反馈、审批文案、市场错误态等与本轮无关套件；同一命令在干净基线 `origin/main@977ec54b1` 上为 **325/340 suites、3653 passed / 25 failed / 6 skipped**，EXIT=1，失败集合更大且高度时序敏感，属存量不稳定，不由本轮引入 |
| `bash scripts/docs-gate/run-all.sh --strict` | 修复后 | 8/8 gate PASS，EXIT=0 | — |

**新增用例**（`itsm-frontend/src/app/(main)/workflow/instances/__tests__/page.test.tsx`）：
- `按服务端 total 分页：第 51 条起可达，不靠本地截断`：断言首拉 `page=1/pageSize=10`、消费 `total=137`、点击第 2 页重新向服务端取 `page=2`。
- `实例接口失败时显示错误态并可重试，不伪装成空列表`：断言错误标题出现、空态不出现、分页器不出现、重试能重新拉数并回到正常空态。

**未执行**：浏览器 E2E（无 Screenshot/Trace/Network Log）、场景 A–G、真实 PG 集成、首装/升级/备份恢复；Gate 3/4/5/6 不因本轮转绿。


## 5. r59 执行记录（QA-0318，隔离树 `fix/v4-r59-incident-reopen-sla`）

> 基线 `origin/main@7bdcd16aa`（未合并、未部署）。只跑 Go 层；场景 A–G / Playwright E2E /
> 真实 PG 集成 / 空卷首装 / 升级预检 / 备份恢复**本轮未执行**，Gate 3/4/5/6 状态不变。

| 命令 | 环境 | 结果 | 备注 |
|:---|:---|:---|:---|
| `go test ./internal/services/ -run 'TestIncidentService_ReopenIncident_(ReactivatesSLAState\|WithoutSLABinding)' -count=1` | 修复前隔离树 | **FAIL**，EXIT=1 | 三项精确红：SLA 状态 `met≠active`、`resolved_at` 非空、逾期扫描返回 `[]int{}`；未绑定用例绿作对照 |
| 反向注入：脚本移除重开事务内的 SLA 回写调用（`MATCH_COUNT=1`，仍可编译） | 修复后代码 | **FAIL（预期）**，EXIT=1 | 同三项精确红，证明事务内回写是判别点 |
| `cp` + `cmp` 逐字恢复 | 生产文件 | **RESTORE_BYTE_IDENTICAL=YES** | `NEUTRALIZED` 哨兵 0 命中 |
| `go test ./internal/services/ -run 'TestIncidentService_ReopenIncident' -count=1` | 修复后 | **PASS**，EXIT=0 | 2/2 绿 |
| `go test ./internal/services/ -count=1`（整包） | 修复后 | **PASS**，EXIT=0，137.567s | 领域全包回归 |
| `go build ./...`、`go vet ./internal/services/`、pinned gofumpt v0.7.0（改动文件） | 修复后 | 见下 | — |
| `bash scripts/docs-gate/run-all.sh --strict` | 修复后 | 见下 | — |

**新增用例**（并入 `itsm-backend/internal/services/incident_service_test.go`，避免新增 `internal/services/` 顶层文件触发 C.6.4 产物面棘轮）：
- `TestIncidentService_ReopenIncident_ReactivatesSLAState`：重开后权威状态回 `active`、`resolved_at` 清空、已超期事件重新进入 `FindOverdueAggregateIDs`。
- `TestIncidentService_ReopenIncident_WithoutSLABinding`：未绑定 SLA 的事件重开不失败（降级语义对照）。


## 5. r45 执行记录（QA-0311，隔离树 `fix/v4-r45-scoped-hardening`）

> 基线 `origin/main@68090d869`（未合并、未部署）。只跑 Go 层；场景 A–G / Playwright E2E / 空卷首装 / 升级预检 / 备份恢复**本轮未执行**，Gate 3/4/5/6 状态不变。

| 命令 | 环境 | 结果 | 备注 |
|:---|:---|:---|:---|
| `go test ./internal/services/ -run 'TestTicketWorkflowService_ReopenTicket_(ReactivatesSLAState\|WithoutSLABinding)' -count=1` | 修复前隔离树 | **FAIL**，EXIT=1 | 三项精确红：SLA 状态 `met≠active`、`resolved_at` 非空、逾期扫描返回 `[]int{}`；无绑定用例绿作对照 |
| 反向注入 1：脚本移除 `ReopenTicket` 中的 `recordWorkflowReopenSLA` 调用（`MATCH_COUNT=1`） | 修复后代码 | **FAIL（预期）**，EXIT=1 | 同三项精确红，证明事务 hook 是判别点 |
| 反向注入 2：脚本移除 `ReopenInTx` 的 `ClearResolvedAt()`（`MATCH_COUNT=1`） | 修复后代码 | **FAIL（预期）**，EXIT=1 | 仅 `resolved_at` 断言红，证明清时间戳是独立判别点 |
| `cp` + `cmp` 逐字恢复 | 两文件 | **RESTORE_BYTE_IDENTICAL=YES** | 无残留注入 |
| `go test ./internal/services/ -run 'TestTicketWorkflowService_ReopenTicket' -count=1` | 修复后 | **PASS**，0.281s | 含既有 closed 终态用例 |
| `go test ./internal/services/ ./service/sla/ ./handlers/ticket/ -count=1` | 修复后 | **PASS**，3 包 ok（`internal/services` 109.95s） | 相关领域全包回归 |
| `go build ./...`、`go vet ./internal/services/ ./service/sla/ ./handlers/ticket/`、`go run mvdan.cc/gofumpt@v0.7.0 -l`（三文件） | 修复后 | **PASS**：`BUILD_OK` / `VET_OK` / `GOFUMPT_CLEAN`（零输出） | 冷缓存 11m41s |
| `bash scripts/docs-gate/run-all.sh --strict` | 修复后 | **PASS**，8 total / 0 failed，EXIT=0 | C.8 分层收敛 0 failures / 0 warnings |

**新增用例**（并入 `itsm-backend/internal/services/ticket_workflow_service_test.go`）：
- `TestTicketWorkflowService_ReopenTicket_ReactivatesSLAState`：重开后权威状态回 `active`、`resolved_at` 清空、已超期工单重新进入 `FindOverdueAggregateIDs`。
- `TestTicketWorkflowService_ReopenTicket_WithoutSLABinding`：未绑定 SLA 的工单重开不失败（降级语义对照）。

## 7. V4.0 r51 — 告警提升去重记账失败可重入（QA-0315）

> 基线 `origin/main@7bdcd16aa`，隔离树 `fix/v4-r51-alert-promotion-dedup`（未合并/未部署）。
> 只跑 Go 层；场景 A–G / Playwright E2E / 真实 PG 并发 / 首装 / 升级 / 备份恢复**本轮未执行**，Gate 3/4/5/6 状态不变。

| 命令 | 环境 | 结果 | 备注 |
|:---|:---|:---|:---|
| `go test ./internal/alertpromotion/ -run 'TestPromoteMarkProcessedFailureKeepsDedup\|TestPromoteWithRealDedupMarkFailureKeepsDedupOnRedelivery' -count=1` | 修复前隔离树 | **FAIL**，EXIT=1 | 精确红：重投建了 2 事件+2 工单、`forgotten==1` |
| 反向注入 1：`businessRecordsCreated = true` 改 false | 修复后代码 | **FAIL（预期）**，EXIT=1 | 两例精确红，证明置位时点是判别点 |
| 反向注入 2：置位从工单建成后挪到 `MarkProcessed` 之后 | 修复后代码 | **FAIL（预期）**，EXIT=1 | 两例精确红，证明置位顺序独立可判别 |
| `cp` + `cmp` 逐字恢复 | promoter.go | **RESTORED_OK / NO_SENTINEL** | 注入前备份、恢复逐字比对，无残留 |
| `go test ./internal/alertpromotion/ -count=1 -v` | 修复后 | **PASS**，9/9，0.236s | 含既有 `TestPromoteFailureReleasesDedup` / `RecoversAfterFailure`，建单失败释放语义不变 |
| `go build ./...`、`go vet ./internal/alertpromotion/... ./connector/alert/...`、pinned gofumpt v0.7.0 -l（三文件） | 修复后 | 见本轮 PR body | 三文件 gofumpt 零输出 |

**新增用例**：
- `promoter_test.go::TestPromoteMarkProcessedFailureKeepsDedup`：记账失败如实上抛，但去重登记不释放（`forgotten==0`），事件/工单 ID 仍回传排障。
- `dedup_integration_test.go::TestPromoteWithRealDedupMarkFailureKeepsDedupOnRedelivery`：真实 `connector.InboundDedup` + `MarkProcessed` 一次性失败，第二次原样重投判 `Duplicate`，事件/工单各只建 1。

## 7. V4.0 r54 — 列表页重开恢复 SLA 计时（QA-0316）

> 隔离树 `fix/v4-r54-status-reopen-sla`，基线 `origin/main@7bdcd16aa`（未合并、未部署）。
> 本轮只跑 Go 层；场景 A–G / Playwright E2E / 真实 PG / 空卷首装 / 升级预检 / 备份恢复**未执行**，Gate 3/4/5/6 不变。

| 命令 | 环境 | 结果 | 备注 |
|:---|:---|:---|:---|
| `go test ./handlers/ticket/ -run '^TestStatusEndpointReopenReactsSLA$' -count=1` | 修复前隔离树 | **FAIL**，EXIT=1 | `resolved_at` 未清（断言 82 行），精确命中 SLA 权威状态未回写 |
| 反向注入 1：`isTicketReopen` 改恒 false（`MATCH_COUNT=1`） | 修复后代码 | **FAIL（预期）**，EXIT=1 | 两例同时精确红：清戳断言 + hook 失败仍返回 200 |
| 反向注入 2：移除 `ReopenInTx` 的 `SetStatus("active")`（`MATCH_COUNT=1`） | 修复后代码 | **FAIL（预期）**，EXIT=1 | 仅 `active` 断言红（expected active / actual met） |
| `cp` + `cmp` 逐字恢复 4 个 Go 文件 | 修复后 | **BYTE_IDENTICAL=YES** | 无 NEUTRALIZED 残留 |
| `go test ./handlers/ticket/ -run '^TestStatusEndpointReopen' -count=1` | 修复后 | **PASS**，2/2 | 含重开成功 + hook 失败回滚 |
| `go build ./...` | 修复后 | **PASS**，EXIT=0（3m57s） | 全后端编译 |
| `go vet ./handlers/ticket/ ./internal/services/ ./service/sla/` | 修复后 | **PASS**，EXIT=0 | |
| `go run mvdan.cc/gofumpt@v0.7.0 -l`（5 个改动文件） | 修复后 | **PASS**，零输出 | pinned 版本 |

**新增用例**（`itsm-backend/handlers/ticket/status_reopen_sla_test.go`）：
- `TestStatusEndpointReopenReactsSLA`：`PUT /tickets/:id/status {"status":"open"}` 后 SLA 清 `resolved_at`、
  回 `active`、已越截止工单重新进入 `FindOverdueAggregateIDs`。
- `TestStatusEndpointReopenHookFailureRollsBack`：注入 `ReopenTx` 失败，请求非 200 且工单/SLA 保持原状（无半截事实）。

**待补**：独立 PostgreSQL 上的两入口并发重开 + CAS 复核本轮未跑；未声称通过。


## 8. V4.0 r66 — 批量删除影响行数诚实性（QA-0322）

| 项 | 内容 |
|:---|:---|
| 隔离树 / 基线 | `fix/v4-r66-batch-delete-honesty` / `origin/main@8e4b98fe4` |
| 新增用例 | `itsm-backend/handlers/ticket/batch_delete_honesty_test.go`（3 例） |
| 用例 1 | `TestBatchDelete_RejectsSilentCrossTenantNoop`：super_admin 夹带他租户 + 不存在 ID → 必须 409，且对端行 `DeletedAt=nil`、本租户两行 `DeletedAt!=nil` |
| 用例 2 | `TestBatchDelete_AllOwnedIdsStillSucceed`：全部本租户 ID → 成功且行真被软删（正控制，防「一律报错」假绿） |
| 用例 3 | `TestRepository_BatchDeleteWithCount_OnlyCountsRowsItDeleted`：计数=2（请求 4），与落库一致 |
| 修复前 | 用例 1 FAIL（期望 error 实得 nil）；用例 2 PASS；用例 3 FAIL（窄接口不存在）——精确红 |
| 反向注入 1 | 服务层 `if false && deleted != len(ids)`（MATCH_COUNT=1，可编译）→ 用例 1 精确红，另两例绿 |
| 反向注入 2 | 仓储层 `_ = n; return len(ids), nil`（MATCH_COUNT=1，可编译）→ 用例 1 与 3 精确红，用例 2 绿 |
| 恢复 | 两次均 `cp` + `cmp`，BYTE_IDENTICAL |
| 包级结果 | `go test ./handlers/ticket/ ./repository/ticket/ ./internal/services/ -count=1`：3 包 ok / 0 FAIL（1.505s / 2.892s / 109.939s） |
| 静态门禁 | `go build -p 1 -ldflags='-s -w' ./...` EXIT=0；`go vet` 两包 EXIT=0；pinned gofumpt v0.7.0 五文件零输出；`DOCS_GATE_ARGS=--strict make docs-gate` 8/8 |
| 未执行 | 真实浏览器 E2E / 场景 A–G / 真实 PG 并发 / 空卷首装复跑 / 升级预检 / 备份恢复：本轮未执行，不标记 Passed |


## 9. V4.0 r73 — 系统配置批量保存诚实性（QA-0323）

| 项 | 内容 |
|:---|:---|
| 隔离树 / 基线 | `fix/v4-r73-scoped-hardening` / `origin/main@bd4365515`（未合并、未部署） |
| 新增用例 | `itsm-backend/handlers/systemconfig/batch_update_honesty_test.go`（3 例） |
| 用例 1 | `TestBatchUpdateSystemConfigs_FailsClosedOnItemError`：ent hook 令第二条 `Create` 失败 → 必须返回该 sentinel error、结果 nil、第一条回滚、第二条未落库 |
| 用例 2 | `TestBatchUpdateSystemConfigs_AllItemsApplied`：两条均成功 → 结果 2 项且库内值正确（正控制） |
| 用例 3 | `TestBatchUpdateSystemConfigs_DoesNotTouchForeignTenantRow`：同名 key 两租户 → 只更新本租户（写谓词守卫） |
| 修复前 | 用例 1 FAIL（`Expected error with "injected config write failure" in chain but got nil`）；用例 2/3 PASS——精确红 |
| 反向注入 1 | 创建失败分支恢复 `logger.Errorf` + `continue`（`MATCH_COUNT=1`，可编译）→ 用例 1 精确红，另两例绿 |
| 反向注入 2 | 错误返回前插入 `_ = tx.Commit()`（`MATCH_COUNT=1`，可编译）→ 用例 1 回滚断言精确红（期望 `30` 实得 `60`），另两例绿 |
| 恢复 | 两次均 `cp` + `cmp`，`BYTE_IDENTICAL`（EXIT=0） |
| 包级结果 | `go test ./handlers/systemconfig -run TestBatchUpdateSystemConfigs -count=1 -v`：修复前 EXIT=1（1 FAIL / 2 PASS），修复后 EXIT=0（3 PASS），反向注入各 EXIT=1 |
| 未执行 | 全仓 `go test ./...`、真实浏览器 E2E / 场景 A–G / 真实 PG 并发 / 空卷首装复跑 / 升级预检 / 备份恢复：本轮未执行，不标记 Passed |

## 12. V4.0 r74 — CMDB 批量删除回滚计数诚实性（QA-0324）

| 项 | 内容 |
|:---|:---|
| 隔离树 / 基线 | `fix/v4-r74-cmdb-batch-delete-honesty` / `origin/main@bd4365515` |
| 新增用例 | 并入既有 `itsm-backend/internal/services/cmdb_audit_regression_test.go`（2 例；未新建文件，C.6.4 产物面仍 388） |
| 用例 1 | `TestCMDBAuditBatchDeleteRollbackReportsZeroSuccess`：ent hook 仅令 ci2 的 `ConfigurationItemHistory.Create` 失败 → ci1 事务内 retire 成功、ci2 失败触发整批回滚 → `successCount` 必须 0，两条 CI 生命周期均未变、历史一行未增 |
| 用例 2 | `TestCMDBAuditBatchDeleteCommitsAllOnSuccess`：正控制——全成功时 `successCount=2` 且两条 CI 确已 scrapped（防「一律报 0」假修复） |
| 修复前 | 用例 1 FAIL（`successCount=1`，期望 0，日志 `{"success":1,"failed":1}`）；用例 2 PASS——精确红 |
| 反向注入 | 把回滚分支 `successCount = 0` 改为 `_ = successCount`（`MATCH_COUNT=1`，保持可编译）→ 用例 1 再次精确红（successCount=1）、用例 2 仍绿 |
| 恢复 | `cp` + `cmp`，BYTE_IDENTICAL；恢复后两例全绿 |
| 包级结果 | `go test ./internal/services -count=1`：ok 105.345s（0 FAIL） |
| 静态门禁 | `go build -p 1 -ldflags='-s -w' ./...` EXIT=0；`go vet ./internal/services` EXIT=0；pinned gofumpt v0.7.0 两文件零输出 |
| 未执行 | 真实浏览器 E2E / 场景 A–G / 真实 PG 并发 / 空卷首装复跑 / 升级预检 / 备份恢复 / 两租户 IDOR 全矩阵：本轮未执行，不标记 Passed |



## 13. V4.0 r83 — 评分业务拒绝文案可操作性（QA-0329）

| 项 | 内容 |
|:---|:---|
| 隔离树 / 基线 | `fix/v4-r83-scoped-hardening` / `origin/main@42555c9a0` |
| 新增用例 | `itsm-backend/handlers/ticket_rating/rating_error_message_test.go`（3+1 例；新建在 handlers 域，不触发 C.6.4——只数 `internal/services/*.go`，仍 388） |
| 用例 1 | `TestSubmitRatingSurfacesActionableDomainMessage`：待解决工单/非申请人/重复评分三类业务拒绝，message 必须分别含「只能对已解决或已关闭的工单进行评分」「只有申请人可以评分」「该工单已经评分过了」 |
| 用例 2 | `TestSubmitRatingDoesNotLeakInternalError`：不存在工单 → 404/4004，body 不含 `ticket not found` / `ent:`（防「为透文案而裸透 err.Error()」假绿） |
| 修复前 | 用例 1 三子例 FAIL（message=`操作失败`，日志可见领域层已构造正确文案）；用例 2 PASS——精确红 |
| 反向注入 | `RespondError`→`FailWithErr`（`MATCH_COUNT=1`，保持可编译）→ 用例 1 三子例再次精确红 |
| 恢复 | `cp` + `cmp`，BYTE_IDENTICAL=YES；恢复后整包全绿 |
| 包级结果 | `go test ./handlers/ticket_rating/... ./common/... -count=1`：全 ok（ticket_rating 0.661s / common 0.568s / handlerctx / tenantctx） |
| 静态门禁 | `go build -p 1 -ldflags='-s -w' ./...` EXIT=0；vet EXIT=0；pinned gofumpt v0.7.0 零输出；docs-gate --strict 8/8 |
| 未执行 | 真实浏览器 E2E / 场景 A–G / 真实 PG 并发 / 空卷首装复跑 / 升级预检 / 备份恢复 / 两租户 IDOR 全矩阵：本轮未执行，不标记 Passed |

## 14. r85 — 评审组审批人租户隔离（QA-0330）

| 项 | 内容 |
|:---|:---|
| 基线 | `origin/main@42555c9a`（隔离树 `/private/tmp/itsm-r85-review-member-tenant`） |
| 回归入口 | `internal/services/approval_chain_evaluation_test.go` 两例（并入既有文件，C.6.4 产物面仍 388） |
| 判别性 | 修复前 2 例精确红（他租用户 id=2 / 停用用户 id=3 进入 ApproverIDs，姓名泄漏）；正控制（本租活跃成员保留）绿 |
| 反向注入 | 仅移除 `TenantIDEQ` 谓词（`MATCH_COUNT=1`，可编译）→ 他租用户再次泄漏、精确红 |
| 逐字恢复 | `cp` + `cmp` 与固定版字节一致，2 例全绿 |
| 包级执行 | `go test -p 1 ./internal/services/ -count=1` EXIT=0（99.994s） |
| 静态门禁 | `go build -p 1 -ldflags='-s -w' ./...`、`go vet ./internal/services/`、pinned gofumpt v0.7.0（两文件零输出） |
| 证据口径 | SQLite 内存库 + 真实 ent + 真实 `ApprovalChainService.Evaluate`；未执行真实 PG、浏览器 E2E |


## 15. V4.0 r81 — 变更评审组成员身份回显租户边界（QA-0327）

| 项 | 内容 |
|:---|:---|
| 隔离树 / 基线 | `fix/v4-r81-change-review-member-tenant` / `origin/main@a9e4c1a1d`（未合并、未部署） |
| 新增用例 | `itsm-backend/handlers/change_review/update_member_user_scope_test.go`（3 例，经真实 `SetupRoutes`+JWT+RBAC+ent sqlite） |
| 用例 1 | 租户 A 成员行 `user_id` 指向租户 B 用户 → `PUT /members/:id` 不得 200、不得含 `Stranger B`/`cr-b@example.com`、须 4xx 且成员角色/激活态未变（零副作用） |
| 用例 2 | 成员行 `user_id` 指向不存在用户 → 4xx 而非 500、不伪装成功、无半提交 |
| 用例 3 | 本租正常成员 → 200、回显本租姓名 `Owner A`、角色真实落库（正控制） |
| 修复前 | 用例 1 FAIL（200 + `"userName":"Stranger B","email":"cr-b@example.com"` 泄漏）；用例 2 FAIL（500 + `runtime error: invalid memory address or nil pointer dereference` 于 `UpdateMember`，body 空）；用例 3 PASS——精确红 |
| 反向注入 | service.go 用户查询移除 `entuser.TenantID(tenantID)`（`MATCH_COUNT=1`，可编译）→ 用例 1 再红（200 泄漏 `Stranger B`），用例 2/3 绿 |
| 恢复 | 两文件 `cp` + `cmp`，均 `BYTE_IDENTICAL`（EXIT=0） |
| 包级结果 | `go test -p 1 ./handlers/change_review/... -count=1`：修复前 EXIT=1（2 FAIL / 1 PASS）、修复后 EXIT=0（8 存量 + 3 新例全绿）、反向注入 EXIT=1、逐字恢复 EXIT=0 |
| 静态门禁 | `go build -p 1 -ldflags='-s -w' ./...` EXIT=0；`go vet ./handlers/change_review/...` EXIT=0；pinned gofumpt v0.7.0 三文件零输出；`DOCS_GATE_ARGS=--strict make docs-gate` 8/8 |
| 未执行 | 全仓 `go test ./...`、真实浏览器 E2E / 场景 A–G / 真实 PG 并发 / 空卷首装复跑 / 升级预检 / 备份恢复：本轮未执行，不标记 Passed |


## 16. V4.0 r97 — 资产/许可证关联对象租户边界（QA-0338）

| 项 | 内容 |
|:---|:---|
| 隔离树 / 基线 | `fix/v4-r97-scoped-hardening` / `origin/main@f8442819c`（未合并、未部署） |
| 回归入口 | 并入既有 `itsm-backend/handlers/asset/cross_tenant_http_test.go`（2 个顶层测试、8 子例，真实 `SetupRoutes`+JWT+ent sqlite） |
| 负向子例 | 创建资产夹带他租 `ciId`/`assignedTo`/`parentAssetId`；更新资产夹带他租 `ciId`；`PUT /assets/:id/assign` 指派他租用户；创建/更新许可证夹带他租 `assetId` |
| 正控制 | 同租 CI + 本租用户 + 本租父资产创建资产，同租资产创建许可证：200 且 DB 引用逐字一致 |
| 修复前 | 6 个负向子例全部 FAIL（实际 200，响应体含他租 ID 且已落库），2 个正控制 PASS——精确红 |
| 反向注入 | 四个查询分别移除 `TenantIDEQ(tenantID)`（`MATCH_COUNT=1`，可编译）→ 6 个负向子例再红、正控制仍绿 |
| 逐字恢复 | 两个 service 文件 `cp` + `cmp` 均 `BYTE_IDENTICAL`；整包重跑全绿 |
| 包级执行 | `GOTMPDIR=/tmp/r97-gotmp GOMAXPROCS=2 go test -p 1 ./handlers/asset -count=1` EXIT=0（1.416s） |
| 静态门禁 | `go vet ./handlers/asset/...` EXIT=0；pinned gofumpt v0.7.0 四文件零输出；`go build -p 1 -ldflags='-s -w' ./...` 见 release-gates r97 |
| 证据口径 | SQLite 内存库 + 真实 ent + 真实 HTTP 路由；未执行真实 PG、浏览器 E2E、场景 A–G |

## 13. r96（QA-0337 BPMN 任务审计跨租户污染）

| 项 | 证据 |
|:---|:---|
| 隔离树 / 基线 | `fix/v4-r96-bpmn-audit-tenant` / `origin/main@f8442819c`（未合并、未部署） |
| 新增用例 | 并入既有 `itsm-backend/internal/services/bpmn_process_executor_audit_test.go`（4 例；不新增 `internal/services` 顶层 `.go`，C.6.4 产物面不增长） |
| 用例 1–3 | 任务属租户 A、实例属租户 B，分别经 `RecordTaskClaimed` / `RecordTaskAssigned` / `RecordTaskCompletedWithClient` 写审计 → 审计行 `TenantID` 必须是 A，操作人姓名不被改写 |
| 用例 4（正控制） | 任务与实例同租户 → `process_instance_key` / `process_definition_id` 仍从实例回填，防「一律置空」假修复 |
| 修复前 | 3 例精确红（`expected: 1, actual: 2`，审计落在 B 租户），正控制绿 |
| 反向注入 | 恢复旧口径：审计归属改由无租户谓词的实例查询反推（`TenantID` 赋值 `MATCH_COUNT=3`，helper 去租户谓词 `MATCH_COUNT=1`，均可编译）→ 3 例再红、正控制仍绿 |
| 恢复 | 生产文件 `cp` + `cmp`，`BYTE_IDENTICAL`；探针计数 0 |
| 包级结果 | `GOMAXPROCS=2 go test -p 1 -count=1 ./internal/services/ ./handlers/bpmn/ ./service/bpmn/` EXIT=0（97.405s / 2.819s / 5.884s） |
| 静态门禁 | `go build -p 1 -ldflags='-s -w' ./...` EXIT=0；`go vet` 三包 EXIT=0；pinned gofumpt v0.7.0 两文件零输出；`DOCS_GATE_ARGS=--strict make docs-gate` 8/8 |
| 未执行 | 场景 A–G、Playwright E2E、真实 PG 并发、空卷首装复跑、升级预检、备份恢复、两租户 IDOR 全矩阵：本轮未执行，不标记 Passed |

## 10. r94 执行记录（规则自动分派跨租户/停用被指派人 QA-0336）

- **命令与环境**：隔离树 `origin/main@f8442819c`；`GOMAXPROCS=4 go test -p 1 ./internal/services/ -run TestRuleAutoAssignRejectsForeignAndInactiveAssignee -count=1`。
- **用例**：4 子例（跨租户被指派人拒绝 / 停用被指派人拒绝 / 本租激活正控制 / auto-assign 入口降级），并入既有 `approval_service_auto_assignment_test.go`（C.6.4 产物面 388=388 不变）。
- **RED**：修复前两入口精确红——`An error is expected but got nil`（跨租户/停用被指派人被接受）+ auto-assign 入口把他租 ID 写入 `assignee_id`（`Should not be: 2`）；正控制绿。
- **反向注入**：把 `validateRuleAssignee` 的租户/激活拒绝中和为 `_ = ok`（`MATCH_COUNT=1`，保留 import 使用、可编译）→ 三子例精确红；`cp`+`cmp` 逐字恢复后 4/4 全绿。
- **GREEN / 整包**：目标例 4/4 PASS；`internal/services` 整包 116.571s ok（首跑 110.992s 因 `TestTimerScheduler_ScheduleAndFire` 在满载下偶发「condition never satisfied」，单独重跑该例 PASS、整包重跑 PASS，非本批引入）、`handlers/assignment_smart` 0.166s ok。
- **静态门禁**：`go vet` EXIT=0；pinned gofumpt v0.7.0 两文件零输出；C.6.4 产物面 388=388。E2E/场景 A–G/真实 PG 并发本轮未执行。


## r93 执行记录（Gate 4 两租户 IDOR 矩阵入口）

> 隔离树 `fix/v4-r93-tenant-idor-matrix`，基线 `origin/main@f8442819c`（未合并、未部署）。

| 命令 | 环境 | 结果 |
|:---|:---|:---|
| `go test -v -p 1 -run 'CrossTenant\|TenantIsolation' <10 handler 包> -count=1` | 隔离树 + SQLite 真实 ent 夹具 | **PASS** EXIT=0，10/10 包 ok，2m57s（冷编 ent 已由缓存命中） |
| `bash scripts/acceptance/tenant-idor-matrix.sh`（正控制） | 同上 + `EVIDENCE_DIR=/tmp/...` | **PASS** EXIT=0，`verdict=PASS`，`packages_passed=10`，产出 go-test.log + summary.json + summary.md |
| 反向注入：单用例 `t.Fatal("INJECTED FAILURE")` 后重跑 | 同上 | **FAIL** EXIT=1，日志精确出现注入串，`verdict=FAIL` |
| `cp` + `cmp` 逐字恢复被注入用例 | 同上 | BYTE_IDENTICAL |

**新增入口**：`make tenant-idor-matrix` → `scripts/acceptance/tenant-idor-matrix.sh`。fail-closed（TEST_EXIT≠0 或任一 FAIL/SKIP 标记即 EXIT=1）；证据三件带统一 `RUN_TAG`。`IDOR_EXTRA_PKGS=1` 可追加 ai/bpmn/incident/skill/internal-services 更多租户测试包。

**边界**：SQLite 夹具面 ≠ 完整 IDOR 矩阵；不含 PG DSN 专属用例（`t.Skip`），不含真实运行栈 HTTP 差距；Gate 4 不因此转绿。

## 9. r93 执行记录（分派规则畸形 actions：保存假成功 + 执行 panic，QA-0335）

> 隔离树 `fix/v4-r93-scoped-hardening`，基线 `origin/main@f8442819c4`（未合并、未部署）。

| 命令 / 注入 | 环境 | 结果 | 备注 |
|:---|:---|:---|:---|
| `GOMAXPROCS=2 go test ./internal/services/ -run 'TestAssignmentRuleMalformedActionsNoPanic\|TestCreateAssignmentRuleRejectsMalformedActions' -count=1 -v` | 修复前 | **FAIL / EXIT=1** | 2 子例 panic（`interface conversion: interface {} is float64, not []interface {}` / `... is string, not float64`），1 例「An error is expected but got nil」——坏规则被成功落库 |
| `GOMAXPROCS=2 go test ./handlers/assignment_smart/ -run TestAssignmentRuleMalformedActionsHttpHonesty -count=1 -v` | 修复前 | **FAIL / EXIT=1** | POST 规则返回 200 + `{"code":0,"message":"success",...}`，畸形 actions 已持久化 |
| 反向注入：从 `executeRuleAction` 与 `CreateAssignmentRule` 分别移除 `validateAssignmentRuleActions` 调用（各 `MATCH_COUNT=1`，可编译） | 修复后 | **FAIL / EXIT=1** | 服务层 panic + 假成功精确红；HTTP 层再红在 `expected: 400 actual: 200` |
| `cp` + `cmp` 逐字恢复两生产文件 | 恢复 | **BYTE_IDENTICAL**，注入标记 0 | — |
| `GOMAXPROCS=2 go test ./internal/services/ ./handlers/assignment_smart/ -count=1` | 修复后 | **PASS / EXIT=0** | `internal/services` 101.757s；`handlers/assignment_smart` 0.234s（含既有规则生命周期用例） |
| 静态门禁（build / vet / gofumpt / docs-gate） | 修复后 | 见本轮质量报告 | C.6.4 产物面 388=388（未新建 `internal/services/*.go`） |
| 未执行 | 全仓 `go test ./...`、Playwright E2E、场景 A–G、真实 PG 并发、空卷首装复跑、升级预检、备份恢复、两租户 IDOR 全矩阵：本轮未执行，不标记 Passed |

## r92 执行记录（通知偏好批量保存原子性 QA-0334）

> 隔离树 `fix/v4-r92-scoped-hardening`，基线 `origin/main@ae55ad674`（未合并、未部署）。

| 命令 / 注入 | 环境 | 结果 | 备注 |
|:---|:---|:---|:---|
| `go test -p 1 -run TestBulkUpdatePreferences ./handlers/notification/ -count=1`（修复前） | 隔离树 + SQLite 内存库（`cache=shared&_fk=1`）+ 真实 ent + hook 注入 | **FAIL / EXIT=1** | 2 例精确红：`Expected error with "injected ... failure" in chain but got nil`；正控制绿 |
| 同上（修复后） | 同上 | **PASS / EXIT=0** | 3/3 全绿 |
| 反向注入 `return nil, fmt.Errorf(...)` → `Warnw + continue`（`MATCH_COUNT=1`，可编译） | 同上 | **FAIL / EXIT=1** | 2 例再精确红 |
| `cp` + `cmp` 逐字恢复固定版 | 同上 | **BYTE_IDENTICAL** | 恢复后整包全绿 |
| `go test -p 1 ./handlers/notification/ -count=1` | 同上 | **PASS / EXIT=0**（1.109s） | 既有 15 例 + 新 3 例 |
| `go build -p 1 -ldflags='-s -w' ./...` | 同上 | 见本轮质量报告 | 串行去符号 |
| `go vet ./handlers/notification/` | 同上 | **PASS / EXIT=0** | 无输出 |
| pinned `gofumpt v0.7.0 -l`（2 文件） | pinned | **PASS** | 零输出 |

**新增用例**（`handlers/notification/preference_bulk_atomicity_test.go`）：`TestBulkUpdatePreferences_WriteFailureMustRollbackAll`（创建失败整批回滚 + 错误文案含事件类型 + 零部分写入）、`TestBulkUpdatePreferences_AllSuccessPersistsAll`（正控制）、`TestBulkUpdatePreferences_UpdateFailureKeepsOldValue`（更新分支回滚保旧值）。


## 16. V4.0 r100 — 通用工单自动分配候选池与触发条件（QA-0341）

| 项 | 内容 |
|:---|:---|
| 隔离树 / 基线 | `fix/v4-r100-qa0341-untyped-ticket-autoassign` / `origin/main@f986c8b3f`（未合并、未部署） |
| 新增用例 | `itsm-backend/internal/services/ticket_service_test.go`（并入既有文件，C.6.4 产物面仍 388；3 例，SQLite 内存库 + 真实 ent + 真实 `TicketService.CreateTicket` / `TicketWorkflowService.AcceptTicket`） |
| 用例 1 | 未配置工单类型的通用工单创建后 `assignee_id=0`（保持未分配进入服务台待领取队列） |
| 用例 2 | 工单类型开启 `AutoAssignEnabled`（无绑定规则）时，自动分配结果只允许 `agent`/`technician`，不得为管理员/申请人 |
| 用例 3 | 端到端（服务层）：员工建单 → 服务台坐席 `AcceptTicket` 成功，状态 `in_progress`、`assignee_id=坐席` |
| 修复前 | 3 例精确红：用例 1 `Should be zero, but was 1`（管理员）；用例 2 `[]int{3, 4} does not contain 1`（派给管理员）；用例 3 `[CONFLICT] 工单已分配给其他处理人，请刷新后查看最新分配` |
| 反向注入 A | 恢复 `configuredType == nil` 触发条件（`MATCH_COUNT=1`，可编译）→ 用例 1 精确红（`assignee_id=3`） |
| 反向注入 B | 移除 `req.AutoAssign` 时的 `RoleIn(ticketAutoAssignRoles...)` 过滤（`MATCH_COUNT=1`，可编译）→ 用例 2 精确红（派给管理员 id=1） |
| 逐字恢复 | `cp` + `cmp` 两文件均 `BYTE_IDENTICAL`，3 例全绿 |
| 包级结果 | `go test ./internal/services ./handlers/ticket ./handlers/assignment_smart ./handlers/ticket_workflow ./router -count=1` EXIT=0（110.075s / 1.910s / 0.206s / 1.365s / 13.886s） |
| 静态门禁 | `go build ./...` EXIT=0；`go vet ./internal/services` EXIT=0；pinned gofumpt v0.7.0 三文件零输出 |
| 证据口径 | SQLite 内存库 + 真实 ent；真实浏览器场景 A 复跑记录见 r98 证据包，未跑通前不标记 Passed；未执行全仓 `go test ./...`、真实 PG 并发、升级/备份恢复 |


## §r102 QA-0342 变更单受指人归属回归

| 项 | 证据 |
|:---|:---|
| 用例文件 | `handlers/change/assignee_tenant_guard_test.go` 4 例（真实 ent + SQLite 内存库，复用同包 `newTestService` 夹具） |
| 覆盖 | ① 跨租户受指人拒绝且零写入；② 本租停用受指人拒绝且零写入；③ 本租在职放行（正控制）；④ 受指人未变化时停用不阻断普通字段编辑（边界） |
| 修复前 | 2 负例精确红（`An error is expected but got nil`：跨租 / 停用 ID 均写入并返回成功），2 正控制绿 |
| 反向注入 | `s.entClient == nil \|\| true`（`MATCH_COUNT=1`，可编译）→ 2 负例再精确红、正控制仍绿，判别力独立 |
| 逐字恢复 | `cp` + `cmp` 逐字恢复，SHA256 一致，哨兵零命中 |
| 包级结果 | `go test ./handlers/change/ -count=1` EXIT=0（5.562s，存量全绿） |
| 证据口径 | 缺陷在同步 HTTP 写漏斗，集成测试以真实 ent 确定性复现；未执行 Playwright / 真实 PG 并发 / 场景 A–G |


## §r129 QA-0369 仪表盘团队负载跨租姓名富化回归

| 项 | 证据 |
|:---|:---|
| 用例文件 | `internal/services/dashboard_overview_failclosed_test.go` 1 例（并入既有文件，C.6.4 388 不增长） |
| 覆盖 | 他租受指人姓名/用户名不得出现在团队负载；本租受指人姓名必须正常展示（正控制） |
| 修复前 | 精确红：`"LEAK-Stranger-B" should not contain "LEAK-Stranger-B"`（API 200 假成功） |
| 反向注入 | 移除 `user.TenantID(tenantID)`（MATCH_COUNT=1，可编译）→ 同一负例再精确红 |
| 逐字恢复 | `cp` + `cmp` 逐字恢复 BYTE_IDENTICAL，SHA256 `0ead4502…`，生产代码哨兵零命中 |
| 证据口径 | SQLite 内存库 + 真实 ent；覆盖 `getTeamWorkload` 服务层，其 HTTP 入口 `GET /api/v1/dashboard/overview` 已核对路由注册；未执行 Playwright / 真实 PG / 场景 A–G |

## r109 执行记录（QA-0350 评论/附件读面跨租身份泄漏）

> 隔离树 `/private/tmp/itsm-r109-qa0350`，基线 `origin/main@8f6f90c11`（未合并、未部署）。

| 判据 | 命令/口径 | 结果 |
|:---|:---|:---:|
| 判别用例（修复前，service.go 还原到 HEAD） | `go test ./handlers/ticket_comment ./handlers/ticket_attachment -run 'TestCommentListNoCrossTenantAuthorIdentity\|TestAttachmentListNoCrossTenantUploaderIdentity' -count=1 -v` | FAIL（2 例精确红；响应实测泄漏 `Stranger B`/`comment-b@example.com`/`att-b@example.com`，HTTP 200） |
| 判别用例（修复后） | 同命令 | PASS（2/2） |
| 反向注入单路（仅摘掉 comment list `WithUser` 租户谓词，MATCH_COUNT=1） | 同上 | FAIL（comment 例红、attachment 例绿，判别力独立） |
| 逐字恢复 | `cp` + `cmp` 两 service.go vs FIXED 备份 | BYTE_IDENTICAL；裸 `User.Get`/`WithUser()`/`WithUploader()` 哨兵 0 |
| 整包测试 | `go test ./handlers/ticket_comment ./handlers/ticket_attachment -count=1` | PASS（0.230s / 0.445s，EXIT=0） |
| 编译 | `go build -p 1 -ldflags='-s -w' ./...` | PASS（EXIT=0） |
| 静态检查 | `go vet` 两包 | PASS（EXIT=0） |
| 格式 | pinned `gofumpt v0.7.0 -l` 四文件 | PASS（无输出） |
| 文档门禁 | `DOCS_GATE_ARGS=--strict make docs-gate` | PASS（8 total / 0 failed；C.8 L.5 扫 388 文件不变） |
| E2E / 真实 PG / 场景 A–G | 未执行 | NOT_RUN（本轮纯 Go 后端读面修复，未部署、无浏览器/PG 授权） |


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

## r126 执行记录（PIR 审查人 QA-0367）

> 隔离树 `fix/v5.3-r126-pir-reviewer`，基线 `origin/main@8f6f90c11`（未合并、未部署）。

| 命令 / 注入 | 环境 | 结果 | 备注 |
|:---|:---|:---|:---|
| `go test ./handlers/change -run 'TestCreatePIR_(PersistsReviewerIdentity\|OptionalFieldsSurviveFailedSecondWrite)' -count=1 -v` | 修复前 | **FAIL / EXIT=1** | `reviewerId` 响应与库内均为 0；第二例 nil-pointer panic（`pir_service.go:128`） |
| 反向注入 1：删除 `SetReviewerID(reviewerID).`（`MATCH_COUNT=1`，可编译） | 修复后 | **FAIL / EXIT=1** | 审查人断言精确红（expected 9 / actual 0） |
| 反向注入 2：恢复二次 UPDATE 且失败时置 `pir=nil`（`MATCH_COUNT=1`，可编译） | 修复后 | **FAIL / EXIT=1** | 仅第二例红，复现 panic 路径 |
| `cp` + `cmp` 逐字恢复 `pir_service.go` | 修复后 | **BYTE_IDENTICAL** | 两路注入后均还原 |
| `go test ./handlers/change -run 'TestCreatePIR_' -count=1 -v` | 修复后 | **PASS / EXIT=0** | 4/4，0.436s |
| `go test ./handlers/change -count=1` | 修复后 | **PASS / EXIT=0** | 整包 5.728s |

**新增用例**（`handlers/change/pir_service_test.go`，并入既有文件）：`TestCreatePIR_PersistsReviewerIdentity`（响应 + 数据库双断言）与 `TestCreatePIR_OptionalFieldsSurviveFailedSecondWrite`（ent hook 注入二次写入失败，断言无 panic、全部可选字段落库）。

## §r129 QA-0369 仪表盘团队负载跨租姓名富化回归

| 项 | 证据 |
|:---|:---|
| 用例文件 | `internal/services/dashboard_overview_failclosed_test.go` 1 例（并入既有文件，C.6.4 388 不增长） |
| 覆盖 | 他租受指人姓名/用户名不得出现在团队负载；本租受指人姓名必须正常展示（正控制） |
| 修复前 | 精确红：`"LEAK-Stranger-B" should not contain "LEAK-Stranger-B"`（API 200 假成功） |
| 反向注入 | 移除 `user.TenantID(tenantID)`（MATCH_COUNT=1，可编译）→ 同一负例再精确红 |
| 逐字恢复 | `cp` + `cmp` 逐字恢复 BYTE_IDENTICAL，SHA256 `0ead4502…`，生产代码哨兵零命中 |
| 证据口径 | SQLite 内存库 + 真实 ent；覆盖 `getTeamWorkload` 服务层，其 HTTP 入口 `GET /api/v1/dashboard/overview` 已核对路由注册；未执行 Playwright / 真实 PG / 场景 A–G |

