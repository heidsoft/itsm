# CloudMesh ITSM 商业化成熟度基线

> 证据截止：2026-12-12 · 基线：`origin/main@1dd23e7f1a`（r59 隔离树，由 `7bdcd16aa` 开发后 rebase；r31/r51/r52/r53 已并入 main，r32/r34/r44/r45/r46/r48/r54/r55/r57 仍在各自未合并 PR 中）

### r126（PIR 审查人身份与写入完整性，2026-12-19）

- 基线 `origin/main@8f6f90c11`，隔离树 `fix/v5.3-r126-pir-reviewer`（未合并、未部署）。主树并行 WIP 与 79 个 worktree 全程只读。
- 修复 QA-0367（P1）：`POST /changes/:id/pir` 接收登录用户作为审查人但未写 `reviewer_id`，且可选字段走第二次 UPDATE、失败吞错后空指针崩溃；现为单次写入并持久化审查人。
- 验证：修复前两例精确红（0 与 nil-pointer panic），两路反向注入分别再红且逐字恢复；`go test ./handlers/change -count=1` EXIT=0（5.728s）。
- 交付结论不变：Gate 3/5/6 未执行，本次不声称商业可交付；main required check 双红的修复仍在 PR #324 待人工审批。

### 4.5 r57（重开再接单保留首次响应时间）

- 本轮分支：`fix/v4-r57-accept-first-response`（隔离 worktree，基于 `origin/main@7bdcd16aa`，未合并/未部署）。
- 修复 QA-0317（P1）：`AcceptTicket` 无条件写 `first_response_at`，重开工单再次接单会把首次响应改成第二次接单时间，污染 SLA 首次响应耗时/仪表盘/报表（API 200 但 DB 状态错误）。现仅在尚未落戳时写入。
- 验证：保留用例修复前精确红、反向注入再次精确红、`cmp` 逐字恢复后两例全绿；`internal/services` 全包 95.54s、`handlers/ticket` 包、vet、pinned gofumpt v0.7.0 全绿。
- **本轮未执行**：场景 A–G、Playwright E2E、真实 PG 并发、空卷首装、升级预检、备份恢复、两租户 IDOR 矩阵；Gate 3/4/5/6 状态不变。

### 4.6 r59（邮件报修人工修正原子性）

- 本轮分支：`fix/v4-r58-email-correction-atomicity`（隔离 worktree，基于 `origin/main@7bdcd16aa` 开发，rebase 到 `1dd23e7f1a` 后未合并/未部署）。分支名沿用创建时编号；与并行会话 #263 的轮次号撞车，故本报告记为 r59、缺陷号顺延为 QA-0319。
- 修复 QA-0319（P1）：人工修正的会话更新、字段来源与 AI 分析修订原为三次独立写入，后两次失败会留下「版本已推进、分析仍 pending」的半提交状态，操作员用原版本重试永久冲突。现三处写入同一事务，失败整笔回滚。
- 验证：保留用例修复前精确红、两路反向注入再次精确红、`cmp` 逐字恢复后两例全绿；`handlers/email_intake` 整包与全 handler 包、build/vet/pinned gofumpt 全绿；严格文档门禁在复审 `documentation-governance.md` 后恢复。
- **本轮未执行**：场景 A–G、Playwright E2E、真实 PG 并发、空卷首装复跑、升级预检、备份恢复、两租户 IDOR 矩阵；Gate 3/4/5/6 状态不变。

> 证据截止：2026-12-11 · 基线：`origin/main@9195502ec`（r47 隔离树；r31 已并入 main，r32/r34/r44/r45/r46 仍在未合并 PR 中）

> 证据截止：2026-12-11 · 基线：`origin/main@3d07db231`（r48 复核已合并 #248；r31 已并入 main，
> r32/r34/r42/r44–r47 仍为各自未合并 PR，本文件保留其原轮次证据口径）
fix(incident): keep business recovery confirmation retryable)
>
> 本文件只记录**可核查的事实**：代码路径、可执行门禁、已实际跑过的测试。
> 菜单存在、API 返回 200、设计文档写明「已实现」都不构成通过证据。
> 未执行的验证一律写「本轮未执行」，不写「预期通过」。

## 1. 版本与可交付状态

| 项 | 事实 | 证据 |
|:---|:---|:---|
| 当前版本 | v1.6.73 | `itsm-frontend/package.json:3`；`CHANGELOG.md` `[1.6.73] - 2026-12-08` |
| 官方定位 | **生产加固阶段，尚未 GA** | `README.md:90`、README §能力与成熟度 |
| 能力矩阵 | 已发布并绑定验收基线（2026.12.08） | `handlers/capability/`、`docs/product/` 三处同改 |
| 本轮分支 | `fix/v4-r41-workflow-instance-pagination`（独立 worktree，未合并、未部署） | `git worktree list` |
| 商业可交付结论 | **否**——Gate 4/5/6 缺本轮可复现证据，场景 A–G 未端到端跑通 | 见 `release-gates.md` |

## 2. 已通过 / 未通过的核心场景

| 场景 | 证据状态 | 说明 |
|:---|:---|:---|
| 员工工单闭环（场景 A） | 部分静态证据 | 状态机、SLA resolve hook、分派队列均有代码与单测；**本轮未做真实浏览器全链路** |
| 变更审批（事务一致性） | 已验证（r25） | 单连接池判别用例 + 三路反向注入；见 `docs/engineering/change-approval-tx-connection-selflock-design.md` |
| CMDB ↔ 工单关联写租户谓词（场景 B 子集） | 已验证（r23） | 真实 PG 5 子例 + 绕过读校验的判别性用例 |
| 空库首装（P0-02） | **已验证（r31）** | 空卷真实容器首装 EXIT=0，98 条迁移零空 checksum、流程模板/绑定零悬空、身份/RBAC/服务目录基线达标；见 `deployment-validation.md` §3 |
| 两租户 IDOR 隔离（P0-04） | 部分验证 | 多处写路径已钉租户谓词；完整负向矩阵未执行 |
| 工业/医院/园区/DB 变更（场景 C–F） | 本轮未执行 | 无模拟数据集与端到端证据链 |
| 多租户 SaaS 交付（场景 G） | 本轮未执行 | 配置导出/升级保留仅有单测级证据 |

## 3. 当前 P0 / P1

| ID | 级别 | 状态 | 摘要 |
|:---|:---|:---|:---|
| QA-0301 | P1 | **本轮修复 + 守卫** | 事务内二次借连接只修过单条路径，缺少静态防线；同类改动可重新引入静默挂死 |
| QA-0302 | P2（潜伏） | 未修 | 22 处 `WithTenantSQL` 仍在独立请求路径；被包进事务即变 QA-0301 |
| QA-0303 | P0（能力缺口） | 已交付并合入 main | 值班确认回执已实现：权限码 on_call:acknowledge（internal/authz/catalog.go）、迁移 20261213_create_on_call_acknowledgements.sql、四态状态机 + handler/路由测试齐全（commit 9ee209fb6 / PR #282）；端到端场景 A/B 浏览器证据仍待补（QA-0305） |
| QA-0304 | P1（流程） | 持续隔离 | 主工作树有并行会话未提交 WIP，直接提交会产生编译不过的快照 |
| QA-0306 | P1（门禁漏检） | **r31 修复** | 首装门禁不校验管理员/角色/权限/菜单/服务目录基线，seed 组件整体跳过仍会假绿 |
| QA-0308 | P1 | **r34 修复 + 判别性回归** | SLA 多级升级一次扫描只升到 L1，超时升级链滞后；claim-once CAS 用未推进的旧快照 |
| QA-0312 | P1 | **r46 修复 + 判别性回归** | 技能发布门禁在事务外读快照，状态写入无 CAS；并发拒绝被静默覆盖（HITL 审批可绕过） |

| QA-0313 | P1 | **r47 修复 + 判别性回归** | 技能审批并发发布被拒绝覆盖，接口成功但 DB 状态与已发布版本不一致 |

| QA-0314 | P1 | **r48 修复 + 判别性回归** | #248 新增业务恢复确认：生命周期写失败后落正式确认标记，重试被 409 永久拒绝，事件无法关闭 |
| QA-0316 | P1 | **r54 修复 + 判别性回归** | 列表页 `PUT /tickets/:id/status` 重开时未回写 SLA 权威表，重开工单永久退出逾期扫描 |
fix(incident): keep business recovery confirmation retryable)
fix(incident): keep business recovery confirmation retryable)
| QA-0319 | P1 | **r59 修复 + 判别性回归** | 邮件报修人工修正失败后会话版本已推进、AI 分析仍 pending，重试永久冲突 |
| QA-0320 | P1 | **r60 修复 + 判别性回归** | 问题单 `PUT /problems/:id` 从 resolved 改回 investigating 时未回写 SLA 权威表，重开问题永久退出逾期扫描 |

| B-r54-1 | P2 | **r55 修复 + 判别性回归** | 业务恢复确认白名单手写 `assigned`，与状态机漂移：先落 pending 意图再被生命周期拒绝，同类拒绝两种文案 |
| QA-0321 | P1 | **r61 修复 + 判别性回归** | 告警提升回写事件-工单关联用旧快照 CAS，冲突后静默丢弃；事件永久无法业务恢复确认，API 却报成功 |
| QA-0336 | P1 | **r94 修复 + 判别性回归** | 规则自动分派把工单指派给跨租户/已停用用户：API 200 + AssignedTo，DB 落悬空引用，工单闭环断裂；落库前补归属+激活校验 |

| QA-0334 | P1 | **r92 修复 + 判别性回归** | 通知偏好批量保存吞错：HTTP 200 + 部分落库，用户以为保存成功但失败渠道不生效；整批事务回滚 + 带序号错误上抛（待 PR 合入） |

详见 `defect-backlog.md`。

## 4. 近期轮次新增验证

### 4.6 r60（问题重开 SLA 权威态回写 QA-0320）

- 本轮分支：`fix/v4-r60-problem-reopen-sla`（独立 worktree，基于 `origin/main@0439958cd2`，未合并/未部署）。
- 修复 QA-0320（P1）：`handlers/problem.Service.Update` 的 `resolved→investigating` 重开只清业务时间戳，`sla_states` 仍 `met|breached + resolved_at` → 逾期扫描漏单、下次解决早退。原子路径同事务调 `ReopenInTx`（失败整笔回滚），非原子仓储路径降级补写并告警。
- 验证：修复前三项精确红（active≠breached / resolved_at 未清 / 逾期列表空），未绑定对照绿；反向注入移除 hook（`MATCH_COUNT=1`）再精确红；`cp`+`cmp` 逐字恢复后两例全绿。相关包 `go test` 全绿。
- **本轮未执行**：场景 A–G、Playwright E2E、真实 PG、空卷首装、升级预检、备份恢复；Gate 3/5/6 状态不变。

### 4.7 r61（告警提升事件-工单关联可靠性 QA-0321）

- 本轮分支：`fix/v4-r61-scoped-hardening`（独立 worktree，基于 `origin/main@6223c8cf5`，未合并/未部署）。
- 复核对象：#248 告警提升新域的事件↔工单双向关联。关联写失败旧实现只告警并返回成功，
  事件缺 `ticketId` 后 `ConfirmRecovery` 永久 422；去重已标记 processed，重投不能修复。
- 修复：可选窄读面 + 版本冲突重读重试（≤3 次、基于最新 metadata）；永久失败上抛且保留去重，
  不重复建单。零 schema/迁移/路由/权限码/API 契约/前端变更。
- 验证：两例判别用例修复前精确红；两路反向注入各精确红；逐字恢复后三包全绿
  （`internal/alertpromotion` 0.276s、`handlers/incident` 4.690s、`internal/services` 106.867s）。
- **本轮未执行**：场景 A–G、Playwright E2E、真实 PG 并发、空卷首装、升级预检、备份恢复、两租户 IDOR 矩阵；
  Gate 3/4/5/6 状态不变。

### 4.8 r65（PR #268 rebase 复核，无新增业务代码）

- 目标：清除 r61 在途 PR 因上游 #266 合并产生的 `CONFLICTING` 技术阻断；把 `fix/v4-r61-scoped-hardening`
  从 `origin/main@b2ef6d94a` rebase 到 `origin/main@8e4b98fe4`，未改修复语义、未合并、未部署。
- 冲突处理四处：`CHANGELOG.md`、`docs/documentation-governance.md`、`commercial-readiness.md`、`defect-backlog.md`
  均保留双方条目（QA-0320 r60 与 QA-0321 r61 并存，审查日保持 2026-12-12）；冲突标记数复核为 0。
- 新基线复验：`go test ./internal/alertpromotion/ ./handlers/incident/ ./internal/services/ -count=1` EXIT=0
  （0.394s / 4.702s / 105.135s）；反向注入「关闭版本冲突重试」（`MATCH_COUNT=1`，仍可编译）使判别用例精确红，
  `cp` + `cmp` 逐字恢复；`go build -p 1 -ldflags='-s -w' ./...` / `go vet` / pinned gofumpt v0.7.0 均 EXIT=0；
  `DOCS_GATE_ARGS=--strict make docs-gate` 8 gates / 0 failed。
- 推送后 GitHub 复核：PR #268 `mergeable=MERGEABLE`（`mergeStateStatus=BLOCKED` 为分支保护等待 human review，
  按项目口径属用户自有动作，不计技术阻断）。
- Gate 3/4/5/6 不变：场景 A–G、Playwright E2E、真实 PG 并发、两租户 IDOR 矩阵、升级预检、备份恢复本轮未执行。

### 4.5 r46（技能发布 CAS 门禁）

- 本轮分支：`fix/v4-r46-scoped-hardening`（独立 worktree，基于 `origin/main@9195502ec`，未合并/未部署）。
- 修复 QA-0312（P1）：`PublishCandidate` 六门禁判定基于事务外快照、写回无 `status=accepted` CAS，并发拒绝可被覆盖；补同语句 CAS + 0 行命中报冲突回滚。
- 验证：新例修复前精确红；反向注入移除 CAS 与 0 行守卫（各 `MATCH_COUNT=1`）再次精确红；`cp`+`cmp` 逐字恢复后复绿；`handlers/learning` 全量绿、`go build ./...`、`go vet`、pinned gofumpt v0.7.0、docs-gate `--strict` 全绿。
- **本轮未执行**：场景 A–G、Playwright E2E、空卷首装、升级预检、备份恢复；Gate 3/5/6 状态不变。


### 4.1 r31（空卷首装门禁）

隔离 worktree 中执行：空卷首装门禁三轮（源码构建镜像 1 次、增强后复验 2 次）全部 PASS；
新断言的判别性探针精确变红（admin=0 / menus=0）；`docs-gate --strict` 8/8；`bash -n` 通过。
r30 的 Go 全量测试结果仍是存量证据，r31 未重跑 Go 测试（只改 bash 门禁与文档）。
完整命令与结果见 `test-coverage-matrix.md`；未在该表出现的命令均不得视为已执行。

**注意**：空卷首装现在有真实执行证据（P0-02 通过），但**不等于** Gate 3/5/6 均已满足——
场景 A–G、真实浏览器 E2E、升级预检、备份恢复仍未执行。

### 4.2 r32（升级矩阵软删后重存）

- 本轮分支：`fix/v4-r32-escalation-config-revive`（独立 worktree，基于 `origin/main@3ce450f1c`，未合并/未部署）。
- 修复 QA-0307（P1）：升级矩阵配置软删后重存丢失、Delete 抹除软删历史；两处存在性查询与 `Load` 对齐 `DeletedAtIsNil()`。
- 验证：新回归三例修复前两红一绿 → 两路反向注入精确红 → `cmp` 逐字恢复 → 修复后全绿；
  相关三包 `go test` 全绿；build/vet/pinned gofumpt EXIT=0；docs-gate `--strict` 8/8。
- **本轮未执行**：场景 A–G、Playwright E2E、空卷首装、升级预检、备份恢复；Gate 3/5/6 状态不变。

### 4.4 r44（工单重开时间戳清理）

- 本轮分支：`fix/v4-r44-ticket-reopen-state`（独立 worktree，基于 `origin/main@68090d869`，未合并/未部署）。
- 修复 QA-0310（P1）：工作流 `ReopenTicket` 重开后遗留 `resolved_at`/`closed_at`，与 SLA 报表/状态展示分叉；在同一 CAS 更新补 `ClearResolvedAt().ClearClosedAt()`，对齐生命周期与事件重开路径。
- 验证：新回归用例修复前精确红 → 反向注入移除两行修复再次精确红 → `cp`/`cmp` 逐字恢复 → 修复后 reopen 2/2、相关三包 `go test` 全绿；build/vet/pinned gofumpt EXIT=0；docs-gate `--strict` 8/8。
- **本轮未执行**：场景 A–G、Playwright E2E、空卷首装、升级预检、备份恢复；Gate 3/5/6 状态不变。

### 4.3 r34（SLA 多级升级）

r34 隔离 worktree 中执行：`go test ./... -count=1`（全量全绿，EXIT=0，4m20s，含 `tests/multi_tenant`、`tests/rbac`、`tests/scenarios`、`tests/contract`）、
`go test ./handlers/escalation_matrix/ -count=1`（全绿，0.946s）、`go build ./...`（EXIT=0）、
`go vet ./handlers/escalation_matrix/`（EXIT=0）、pinned gofumpt v0.7.0（零输出）、`docs-gate --strict`（8/8）。
新增 SLA 多级升级两例：修复前精确红、反向注入移除修复行再次精确红（EXIT=1）、逐字恢复后复绿，
claim-once 去重用例仍绿。
完整命令与结果见 `test-coverage-matrix.md`；未在该表出现的命令均不得视为已执行。

**注意**：上述通过的门禁**只覆盖代码质量与领域/契约单测**；
场景 A–G、真实浏览器 E2E、空卷首装、升级预检、备份恢复在 r34 仍未执行，Gate 3/5/6 不因此转为通过。

### 4.4 r48（#248 新域复核：业务恢复确认 QA-0314）

- 本轮分支：`fix/v4-r48-incident-recovery-retry`（隔离 worktree，基于 `origin/main@3d07db231`，未合并/未部署）。
- 复核对象：#248 新合并的告警→事件/工单提升、工业模板、邮件报修与 `confirm-recovery` 端点。
  前三者本轮只做静态代码审计；`confirm-recovery` 做了可执行复现与修复。
- 缺陷：确认恢复先写 `recoveryConfirmed=true` 再走权威生命周期；生命周期失败后重试被 409 永久拒绝，
  事件停在未关闭状态（P1，场景 B 最后一环）。
- 修复：两阶段 pending 意图 → 生命周期收口 → 正式确认回写；零 schema/迁移/路由/权限码/API 契约变更。
- 验证：两例判别性用例修复前精确红、反向注入精确红、`cmp` 逐字恢复后复绿；
  `handlers/incident` 全包、后端全量 139 包（独占 `GOTMPDIR`，首次默认临时目录被并行会话清除导致环境红）、
  编译/vet/pinned gofumpt 与 docs-gate 结果见 `test-coverage-matrix.md` §6。
- **本轮未执行**：场景 A–G、Playwright E2E、真实 PG、升级预检、备份恢复、两租户 IDOR 矩阵；
  Gate 3/4/5/6 状态不变。

## 5. 主要交付风险

1. **证据链不完整**：场景 A–G 缺 Scenario → Test Case → API → DB → UI → Audit 的逐环截图/日志，无法支持人工签字验收。
2. **会话并发污染**：主工作树与多个 worktree 并行开发，提交快照与门禁归因必须用隔离树复核。
3. **周期性回归**：r18/r19/r23/r25/r27 反复出现「同一类缺陷换域复发」，需靠静态守卫而非逐条补丁收敛。
4. **未 GA 语义**：README 明确「尚未 GA」，商业材料不得宣称已按版本切割授权门禁。

### 4.4 r42（实例详情页错误诚实性）

- 本轮分支：`fix/v4-r42-instance-detail-error-honesty`（独立 worktree，基于 `origin/main@68090d869`，未合并/未部署）。
- 修复 QA-0309（P1）：实例摘要 / 任务列表 / 执行历史三路请求失败被吞成 `null`/`[]`，
  分别伪装成「正在加载中」「暂无任务数据」「无执行历史」；摘要刷新失败还继续展示旧快照。
- 验证：3 个新用例修复前精确红 → 三路反向注入各精确红 1 例 → `cmp` 逐字恢复 → 修复后全绿；
  工作流组件 14 suites / 175 tests 全绿；tsc / lint:check / lint:antd EXIT=0；docs-gate `--strict` 8/8。
- **本轮未执行**：场景 A–G、Playwright E2E、空卷首装、升级预检、备份恢复；Gate 3/5/6 状态不变。

> 证据截止：2026-12-10 · 基线：`origin/main@977ec54b1`（r41；r31/r32/r34 已并入 main，r36–r40 仍在各自未合并 PR 中）
| QA-0309 | P1 | **r41 修复 + 判别性回归** | 工作流实例列表第 51 条起不可达；接口失败显示为空且统计卡不刷新 |
### 4.4 r41（工作流实例列表分页与错误态）

- 本轮分支：`fix/v4-r41-workflow-instance-pagination`（独立 worktree，基于 `origin/main@977ec54b1`，未合并/未部署）。
- 修复 QA-0309（P1）：实例列表固定只取 50 条并本地切页，第 51 条起不可达；接口失败显示「暂无工作流实例」且统计卡保留旧值。现以服务端 `page/pageSize/total` 驱动受控分页，失败进入错误态并清空列表/统计，保留重试入口。
- 验证：两条新例修复前精确红、两路反向注入各精确红 1 例、`cmp` 逐字恢复后 4/4 绿；相关目录 Jest 4/4、全量 Jest 335/340 suites（失败为存量时序不稳定，干净基线更多）、`tsc`/eslint/lint:antd 干净、docs-gate `--strict` 8/8。命令与数字见 `test-coverage-matrix.md` §6。
- **本轮未执行**：场景 A–G、Playwright E2E、Go 全量、真实 PG 集成、空卷首装、升级预检、备份恢复；Gate 3/5/6 状态不变。

## 4.4 r59（事件重开后 SLA 权威状态回写）

- 本轮分支 `fix/v4-r59-incident-reopen-sla`（隔离 worktree，基于 `origin/main@7bdcd16aa`，未合并/未部署）。
- 修复 QA-0318（P1）：事件重开只清事件侧 `resolved_at`/`closed_at`，`sla_states` 仍是 `met`/`breached` 且保留 `resolved_at`，
  `FindOverdueAggregateIDs` 不再扫描该事件；后续再次解决还会被「已 resolved 幂等早退」吞掉。
  现于重开事务内同步调用 `sla.Store.ReopenInTx(... "incident" ...)`（清 `resolved_at` + 回 `active`，截止时间不变），
  未绑定 SLA 幂等跳过。这是 r45（QA-0311 工单域同构修复）的事件域补齐。
- 验证：修复前三项精确红；反向注入移除回写后同三项精确红；`cmp` 逐字恢复后复绿；
  `internal/services` 整包 `go test` 全绿（137.567s）；构建 / vet / gofumpt / docs-gate 见 `test-coverage-matrix.md` §5。
- **本轮未执行**：场景 A–G、Playwright E2E、真实 PG 集成、空卷首装、升级预检、备份恢复；Gate 3/4/5/6 不因此转绿。
- 未覆盖同类路径：`problem` 域重开回写、`PUT /tickets/:id/status` 列表页重开；列入下一轮 Backlog。

## 4.4 r45（工单重开后 SLA 权威状态回写）

- 本轮分支 `fix/v4-r45-scoped-hardening`（隔离 worktree，基于 `origin/main@68090d869`，未合并/未部署）。
- 修复 QA-0311（P1）：`POST /tickets/workflow/reopen` 只改工单表，`sla_states` 仍是 `met`/`breached` 且保留 `resolved_at`，`FindOverdueAggregateIDs` 不再扫描该工单。修复在同事务调用 `sla.Store.ReopenInTx`（清 `resolved_at` + 回 `active`，截止时间不变），未绑定 SLA 幂等跳过。
- 验证：修复前三项精确红；两路反向注入各精确红、`cmp` 逐字恢复后复绿；相关三包 `go test` 全绿（109.95s / 1.70s / 1.09s）；`go build ./...`、`go vet`、pinned gofumpt v0.7.0、docs-gate `--strict` 8/8 全绿。
- **本轮未执行**：场景 A–G、Playwright E2E、真实 PG 集成、空卷首装、升级预检、备份恢复；Gate 3/4/5/6 不因此转绿。
- 未覆盖同类路径：`PUT /tickets/:id/status` 的列表页重开、incident/problem 域重开回写；列入下一轮 Backlog。
## 4.4 r51（告警提升去重记账失败后重投重复建单）

- 本轮分支：`fix/v4-r51-alert-promotion-dedup`（独立 worktree，基于 `origin/main@7bdcd16aa`，未合并/未部署）。
- 修复 QA-0315（P1，场景 B 告警去重）：`MarkProcessed` 在事件+工单均已建成后瞬时失败时，`defer` 无条件 `Forget` 释放去重，监控平台重投会重复建出第二套事件与工单。修复以 `businessRecordsCreated` 区分「建单失败」与「建单成功但记账失败」，仅后者保留去重登记。
- 验证：两例新例修复前精确红（重投建 2 事件+2 工单）；两路反向注入各精确红且可编译；`cp`+`cmp` 逐字恢复后 9/9 绿。零 schema / 迁移 / 路由 / 权限码 / API 契约变更。
- **本轮未执行**：场景 A–G、Playwright E2E、真实 PG 并发、空卷首装、升级预检、备份恢复；Gate 3/4/5/6 状态不变。
### 4.4 r54（列表页重开恢复 SLA 计时）

- 本轮分支：`fix/v4-r54-status-reopen-sla`（隔离 worktree，基于 `origin/main@7bdcd16aa`，未合并/未部署）。
- 修复 QA-0316（P1）：`PUT /tickets/:id/status` 的 `resolved -> open|in_progress` 重开只清工单时间戳，
  未在权威 `sla_states` 清 `resolved_at`/回 `active`，与 r45 已修的 `/tickets/workflow/reopen` 分叉；
  重开后已超期工单永久退出逾期列表。现经窄接口事务钩子在同事务调用 `ReopenInTx`，hook 失败整笔回滚。
- 验证：两例新例修复前精确红；两路反向注入（`isTicketReopen` 恒 false、移除 `SetStatus("active")`）各精确红；
  `cp`+`cmp` 逐字恢复后复绿；`handlers/ticket` / `service/sla` / `internal/services` 三包全绿；
  `go build ./...`、`go vet`、pinned gofumpt v0.7.0、docs-gate `--strict` 8/8。详见 `test-coverage-matrix.md` §7。
- **本轮未执行**：场景 A–G、Playwright E2E、真实 PG 并发、空卷首装、升级预检、备份恢复、两租户 IDOR 矩阵；
  Gate 3/4/5/6 状态不变。

### 4.6 r55（业务恢复确认白名单从状态机推导）

- 本轮分支：`fix/v4-r55-confirm-recovery-status-source`（隔离 worktree，基于 `origin/main@7bdcd16aa`，未合并/未部署）。
- 修复 B-r54-1（P2）：`ConfirmRecovery` 手写白名单含 `assigned`，但状态机不允许 `assigned→resolved`；
  该状态先落 `recoveryPending*` 意图再被权威生命周期拒绝，同类拒绝出现两种文案与两种副作用。
  改为 `switch` 只显式保留 `closed`+pending 重放分支，其余用 `IsValidIncidentStatusTransition`
  从状态机推导放行集合。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- 验证：10 状态全词表契约用例修复前精确红（message 不一致 + `recoveryPendingBy` 残留两断言），
  反向注入补回 `assigned` 放行分支（`MATCH_COUNT=1`，保持可编译）再精确红，
  `cp`+`cmp` 逐字恢复后 9 例全绿；`go vet`、pinned gofumpt v0.7.0 零输出。
- **本轮未执行**：场景 A–G、Playwright E2E、真实 PG、空卷首装、升级预检、备份恢复、两租户 IDOR 矩阵；
  Gate 3/4/5/6 状态不变。默认 `go build ./...` 在本机因 DWARF 链接阶段 temp 空间耗尽失败（环境红），
  `go build -p 1 -ldflags='-s -w' ./...` EXIT=0 证明源码可编译；详见 `test-coverage-matrix.md` r55 记录。

## 4.9 r66（批量删除假成功，QA-0322）

基于 `origin/main@8e4b98fe4` 隔离树实测：`POST /api/v1/tickets/batch-delete` 曾把请求条数当作删除条数返回，`super_admin` 夹带跨租户/不存在 ID 可得到 200 + 假 `deletedCount`。已改为由仓储返回真实受影响行数，请求数 ≠ 落库数即 409 并要求刷新核对；三例判别性回归 + 两路反向注入 + 三包全绿 + 全门禁 PASS。此项属「API 成功但数据库状态错误」类缺陷，修复后批量删除反馈与落库一致。Gate 3/5/6 不变；Gate 4 仅补该单点证据，完整两租户 IDOR 矩阵仍未执行。

## 4.10 r73（系统配置批量保存假成功，QA-0323）

- 本轮分支：`fix/v4-r73-scoped-hardening`（隔离 worktree，基于 `origin/main@bd4365515`，未合并/未部署）。
- 修复 QA-0323（P1）：`PUT /api/v1/system-configs/batch` 单条写入失败被吞掉后仍返回 200 + 部分结果，安全相关配置可能与界面不一致且无可操作失败信号。现整批一个事务，失败整笔回滚并带 key 上抛；更新写路径补租户谓词。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- 验证：三例判别性回归（失败注入 / 全成功正控制 / 跨租户同名 key），修复前 1 红 2 绿，两路反向注入各精确红，`cp`+`cmp` 逐字恢复后 3/3 绿；静态门禁见 `release-gates.md` r73 增补。
- **本轮未执行**：场景 A–G、Playwright E2E、真实 PG 并发、空卷首装复跑、升级预检、备份恢复、两租户 IDOR 全矩阵；Gate 3/5/6 不变，Gate 4 仅补该单点证据。
## 4.10 r74（CMDB 批量删除回滚计数诚实性，QA-0324）

基于 `origin/main@bd4365515` 隔离树实测：`DELETE /api/v1/cmdb/cis/batch` 曾在一批里只要有一条 retire 失败就整笔回滚、一条未删，却仍把回滚前已 retire 的条数计入 `successCount` 返回 200（API 成功但数据库状态错误）。已改为回滚成功后将 `successCount` 归零，与同文件 `BatchCreateCI`/`BatchUpdateCI` 的回滚语义一致。判别性用例修复前精确红、反向注入再次精确红、逐字恢复后两例全绿；`internal/services` 整包 105.345s 全绿、build/vet/pinned gofumpt 通过。零 schema/迁移/路由/权限码/API 契约/前端变更。Gate 3/5/6 不变，Gate 4 不因本单点转绿。


## 4.12 r93（分派规则畸形 actions：保存假成功 + 执行 panic，QA-0335）

- 本轮分支：`fix/v4-r93-scoped-hardening`（隔离 worktree，基于 `origin/main@f8442819c4`，未合并/未部署）。
- 修复 QA-0335（P1）：`POST /api/v1/tickets/assignment-rules` 把任意 `actions` JSON 原样落库返回 200，但 `executeRuleAction` 对 `value` 的 unchecked type assertion 会在 `round_robin`/`load_balance` 配成标量或数组成员非数字时 panic，`auto-assign` / 规则试运行 / 自动化触发器均变 500 且工单未分派。现写面与执行面共用 `validateAssignmentRuleActions`，畸形配置写面 400/4000 + 可操作文案，历史坏规则执行返回原因不 panic；两个 handler 错误分支改用 `RespondError` 透出领域文案。零 schema / 迁移 / 路由 / 权限码 / API 契约 / 前端变更。
- 验证：服务层 2 例（4 子例）+ HTTP 层 1 例，修复前精确红（2 处 panic + 200 假成功），反向注入两处校验各 `MATCH_COUNT=1` 再红，`cp`+`cmp` 逐字恢复；affected 两包 `go test` EXIT=0。build / vet / pinned gofumpt / docs-gate 见质量报告。
- **本轮未执行**：场景 A–G、Playwright E2E、真实 PG 并发、空卷首装复跑、升级预检、备份恢复、两租户 IDOR 全矩阵；Gate 3/4/5/6 不变，总体仍非商业可交付。

## 4.11 r85（评审组审批人跨租户隔离，QA-0330）

基于 `origin/main@42555c9a` 隔离树实测：`review:REVIEW` / `review:EREVIEW` 审批链步骤此前经评审组解析审批人时，成员行 `user_id`（无 FK edge 的整数字段）在历史脏数据场景下可指向他租用户，而无租户谓词的 `User.Get` 把他租 ID 与姓名注入本租审批链，外租人员成为本租变更的合法审批人；停用成员同样被当成可审批人。已改为查询用户时同时带 `TenantIDEQ` + `Active(true)`，与同文件兜底解析口径一致。判别性两例修复前精确红、反向注入（仅移除租户谓词）再次精确红、逐字恢复全绿；`internal/services` 整包 99.994s 全绿，build/vet/pinned gofumpt 通过。零 schema/迁移/路由/权限码/API 契约/前端变更。Gate 3/5/6 不变，Gate 4 仅补单点读面证据，不因本单点转绿。

## 4.12 r97（资产/许可证关联对象租户边界，QA-0338）

基于 `origin/main@f8442819c` 隔离树实测：资产与许可证写面此前只校验目标行属于当前租户，请求体夹带的 `ciId`/`assignedTo`/`parentAssetId`/`assetId` 直接落库，租户 A 可把资产/许可证指向租户 B 的 CI、用户、父资产或资产，接口仍返回 200（API 成功但数据库状态错误，P0-04 数据边界缺口）。现所有关联 ID 写入前按请求租户查存在性，跨租/不存在/非正整数一律 400 + 可操作文案且零写入，handler 用 `RespondError` 透出领域文案。8 子例回归（6 负向 + 2 正控制）修复前精确红、反向注入再红、逐字恢复后整包 EXIT=0；`go vet` / pinned gofumpt 通过。零 schema/迁移/路由/权限码/API 契约/前端变更。Gate 3/5/6 不变，Gate 4 仅补该写面单点证据，不因本单点转绿。
## 4.12 r96（BPMN 任务审计跨租户污染，QA-0337）

基于 `origin/main@f8442819c` 隔离树实测：`RecordTaskAssigned` / `RecordTaskClaimed` / `RecordTaskCompletedWithClient` 三条任务级审计写入，原先以无租户谓词的 `ProcessInstance.Get` 结果反推审计归属。任务实例引用是无 FK edge 的整数字段，历史数据可指向他租实例；实测 A 租户操作人审计落在 B 租户（判别用例 `expected 1, actual 2`），实例不存在时还会写成 `tenant_id=0` 导致审计对所有租户不可见。现审计归属恒取已校验归属的 `task.TenantID`，实例键与定义 ID 仅在任务所属租户内解析，查不到时用不泄漏他租信息的占位值且保证审计不因字段校验失败而丢失。四例判别测试（3 红 + 1 正控制）修复前精确红，反向注入 3 例再红，`cp`+`cmp` 逐字恢复后 4/4 绿；三包 go test、build、vet、pinned gofumpt 全绿。零 schema/迁移/路由/权限码/API 契约/前端变更。Gate 3/5/6 不变，Gate 4 仅补该单点写面证据，两租户 IDOR 全矩阵仍未执行，总体仍**未达商业可交付**。
## 4.12 r100（通用工单自动分配派给非处理角色致服务台接单 409，QA-0341）

基于 `origin/main@f986c8b3f` 隔离树实测：员工提交通用工单（未选工单类型）时，创建路径在 `configuredType == nil` 仍调用智能分配，且候选池是租户内全部活跃用户（含管理员/终端用户），评分并列时先命中管理员（`assignee_id=1`）；服务台坐席接单命中「工单已分配给其他处理人」409，工单卡在 `new`。已改为通用工单不触发自动分配（保持未分配进入待领取队列，`tier1-support` 默认处理人语义保留），自动分配仅在工单类型显式开启 `AutoAssignEnabled` 时触发，且候选池限定 `agent`/`technician`。3 例判别性回归修复前精确红、两路反向注入再次精确红、逐字恢复后全绿；`internal/services` 等 5 包 EXIT=0，build/vet/pinned gofumpt 通过。零 schema/迁移/路由/权限码/API 契约/前端变更。Gate 3 仅在场景 A 真实浏览器闭环跑通后才转绿，本轮不转绿。

## 4.13 r102（变更单受指人跨租户 / 停用写入，QA-0342）

基于 `origin/main@65e79e77d` 隔离树实测：`POST /changes/:id/assign` 把请求体 `assigneeId` 原样写入无 FK 的 `change.assignee_id`，变更域无同租户 / 在职校验（三域已有），导致含风险与回滚方案的变更可被静默指给他租员工或停用账号而 API 200。现 `UpdateChange` 在受指人变化时校验同租户 + 在职，查询失败 fail-closed，未变化历史值不阻断普通编辑。4 例判别回归修复前 2 精确红 + 2 正控制绿、反向注入再精确红、`cp`+`cmp` 逐字恢复后整包 5.562s EXIT=0；build/vet/pinned gofumpt 见质量报告。零 schema/迁移/路由/权限码/API 契约/前端变更。Gate 3/5/6 不变；Gate 4 补单点写面（受指人），两租户 IDOR 全矩阵仍待执行。
