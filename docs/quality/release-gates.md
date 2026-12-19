# Release Gate 定义与本轮状态

> 任一强制门禁失败 → 版本不得标记为商业可交付。
> 本表**不把「门禁脚本存在」等同于「门禁通过」**。
>
> r126（QA-0367）补充：变更 PIR 的审查人身份与可选字段现为一次写入，`handlers/change` 整包 `go test -count=1` EXIT=0（5.728s）；两路反向注入均精确红。Gate 3/4/5/6 的既有未执行项不因该单点修复改变。

## r127（2026-12-19）门禁快照（QA-0368 隔离树）

- **Gate 1 代码质量**：目标用例修复前精确红 → 修复后 PASS；反向注入再精确红 → `cp`+`cmp` 逐字恢复；整包 `go test ./internal/services -count=1`、build、vet、pinned gofumpt v0.7.0、docs-gate `--strict` 见 `output/v53-r127-commercial-quality-report.md`（以报告实测值为准）。
- **Gate 4 安全**：补发布详情读面跨租姓名富化单点（QA-0368）；不因单点转绿——两租户 IDOR 全矩阵、真实 PG 并发、Agent 工具越权仍未执行。
- **Gate 2/3/5/6**：不变（领域逻辑未在隔离树做全量回归、场景 A–G / E2E / 空卷首装复跑 / 升级预检 / 备份恢复 / 客户验收均未执行）。
- 交付口径：PR 已创建、未合并、未部署；main 两条 required check（Lint / Swagger Freshness）双红解阻依赖人工审批合并 #324，属用户自身动作，非本批引入。

## Gate 1 — 代码质量

| 判据 | 可执行入口 | 本轮状态 |
|:---|:---|:---|
| 编译 | `go build ./...` | **PASS**（EXIT=0，本轮隔离树） |
| Lint | pinned `gofumpt v0.7.0 -l` 新增文件、`go vet ./...` | **PASS**（两者 EXIT=0，无输出） |
| 单元测试 | `go test ./... -count=1` | **PASS**（EXIT=0，全包无 FAIL） |
| 文档门禁 | `docs-gate --strict` | **PASS**（8 total / 0 failed） |
| 依赖安全 | `.github/workflows/security.yml`（NPM audit / Trivy） | 本轮未执行；r24 已修 dompurify + ws |

## Gate 2 — 领域逻辑

| 判据 | 证据 | 本轮状态 |
|:---|:---|:---|
| 工单状态机 / CAS | `handlers/ticket` 测试、r5/r20 用例 | 存量证据；本轮未重跑 |
| 权限策略 / 菜单后端一致 | `internal/layering/*contract_test.go`、r11/r13/r20 | 存量证据；本轮未重跑 |
| 工作流执行语义 | `scripts/acceptance/workflow-cross-domain-acceptance.sh` | 本轮未执行 |
| CMDB 关系 | r23 真实 PG 判别用例（5 子例） | 存量证据；PR #218 OPEN |
| SLA 计算 | r18 未绑定/单侧配置判别用例；r60 QA-0320 问题重开 SLA 回写三断言判别用例 | 存量证据 + r60 新判别用例全绿 |

## Gate 3 — 业务闭环

| 判据 | 本轮状态 |
|:---|:---|
| P0-01 员工工单闭环（建单→受理→分派→处理→确认→关闭） | 未通过端到端验证 |
| P0-02 空数据库首装 | **PASS（r31）**：空卷真实容器首装 EXIT=0，迁移/流程/身份/RBAC/服务目录基线全断言通过 |
| P0-03 菜单/权限一致 | 存量契约测试；未做权限变化后 UI 复验 |
| P0-04 两租户 IDOR 隔离 | 部分静态/单测证据；完整负向矩阵未执行 |
| 场景 A–G | 未执行 |

## Gate 4 — 安全

| 判据 | 本轮状态 |
|:---|:---|
| 无已确认未缓解 P0/P1 安全缺陷 | QA-0303 是能力缺口非安全缺陷；QA-0304 是流程风险 |
| 租户隔离测试 | 部分证据；完整负向用例待补 |
| 审计绕过 / Agent Tool Abuse | r18/r27/r29 已有守卫；本轮未重跑 |
| 新增静态守卫 | QA-0301 本轮实现：11 夹具 + 全仓零违规 + 反向注入精确红/恢复绿 |

## Gate 5 — 交付

| 判据 | 入口 | 本轮状态 |
|:---|:---|:---|
| 全新环境安装 | `scripts/fresh-install-gate.sh` | **PASS（r31）**，三轮空卷执行；含 r31 新增身份/RBAC/服务目录基线断言 |
| 升级预检 | `scripts/preflight.sh`（r28 已接入发布流程，PR #227 已合并 `7f7de01da`） | 未执行 |
| 备份恢复 | `scripts/prod-backup.sh` / `prod-restore-drill.sh` | 未执行 |
| 迁移幂等 | 101 个迁移 + 版本化迁移测试 | 静态证据；本轮未跑 PG |

## Gate 6 — 客户验收

| 判据 | 本轮状态 |
|:---|:---|
| 完整证据包（Scenario→Case→API→DB→UI→Audit） | **不完整**；见 `customer-acceptance.md` |
| 人工签字支持材料 | 未生成 |

## V4.0 r59 增补（QA-0318，隔离树 `fix/v4-r59-incident-reopen-sla`）

| 门禁 | 本轮增量 | 状态 |
|:---|:---|:---|
| Gate 1 代码质量 | `go build ./...`、`go vet ./internal/services/`、pinned gofumpt v0.7.0（零输出）、docs-gate `--strict` | **PASS**，EXIT=0 |
| Gate 2 领域逻辑 | 事件重开 SLA 回写用例 + 反向注入精确红 + `cmp` 逐字恢复；`internal/services` 整包 `go test` 全绿（137.567s） | **PASS** |
| Gate 3/4/5/6 | 场景 A–G、E2E、租户 IDOR 矩阵、空卷首装、升级预检、备份恢复 | **本轮未执行**，不因上述 PASS 转绿 |

**注意**：本轮 Gate 1/2 PASS 只覆盖 `internal/services` 及相关包；其余门禁沿用上方基线，不重复宣称。

## V4.0 r44 增补（QA-0310，隔离树 `fix/v4-r44-ticket-reopen-state`）

| 门禁 | 本轮增量 | 状态 |
|:---|:---|:---|
| Gate 1 代码质量 | `go build ./...`、`go vet ./internal/services/`、pinned gofumpt v0.7.0（零输出）、docs-gate `--strict` 8/8 | **PASS**，EXIT=0 |
| Gate 2 领域逻辑 | 重开时间戳清理用例 + 反向注入精确红 + `cmp` 逐字恢复；reopen 2/2、三包 `go test` 全绿 | **PASS** |
| Gate 3/4/5/6 | 场景 A–G、E2E、租户 IDOR 矩阵、空卷首装、升级预检、备份恢复 | **本轮未执行**，不因上述 PASS 转绿 |

**注意**：本轮 Gate 1/2 PASS 只覆盖 `internal/services` 及相关包；其余门禁沿用上方基线，不重复宣称。

## 门禁增加纪律

## V4.0 r32 增补（QA-0307，隔离树 `fix/v4-r32-escalation-config-revive`）

| 门禁 | 本轮增量 | 状态 |
|:---|:---|:---|
| Gate 1 代码质量 | `go build ./...`、`go vet ./handlers/escalation_matrix/...`、pinned gofumpt v0.7.0 | **PASS**，三者 EXIT=0；docs-gate `--strict` 8/8 |
| Gate 2 领域逻辑 | 升级矩阵软删/重存/删除/租户隔离三用例 + 两路反向注入精确红 + `cmp` 恢复 | **PASS**；相关三包 `go test` 全绿（`internal/services` 含真实 PG 子例） |
| Gate 3/5/6 | 场景 A–G、E2E、空卷首装、升级预检、备份恢复 | **本轮未执行**，不因上述 PASS 转绿 |

**注意**：Gate 1/2 的本轮 PASS 只覆盖 `handlers/escalation_matrix` 及相关包；
其余门禁沿用上方基线记录，不重复宣称。

新增守卫只能**收紧**，不能为「让 CI 变绿」放宽判据或删除断言。
本轮新增的 AST 守卫是 Gate 1 的附加判据，不是 Gate 4 的替代品。
`[Unreleased]` 段必须永久保留（`docs-gate` C.5），压缩条目 ≠ 发版。

## V4.0 r57 增补（QA-0317，隔离树 `fix/v4-r57-accept-first-response`）

| 门禁 | 本轮增量 | 状态 |
|:---|:---|:---|
| Gate 1 代码质量 | `go vet ./internal/services/`、pinned gofumpt v0.7.0（两文件）、`go test ./internal/services/ ./handlers/ticket/` | **PASS**：VET_EXIT=0 / GOFUMPT 零输出 / 两包 EXIT=0（services 95.54s） |
| Gate 2 领域逻辑 | 首次响应保留用例 + 首次落戳对照用例；修复前精确红、反向注入精确红、`cmp` 逐字恢复后两例全绿 | **PASS** |
| Gate 3/4/5/6 | 场景 A–G、Playwright E2E、真实 PG 并发、空卷首装、升级预检、备份恢复、两租户 IDOR 矩阵 | **本轮未执行**，不因上述 PASS 转绿 |

本轮只改 `internal/services` 接单路径与其已有测试文件；**不**把「相关用例全绿」写成「商业可交付」。

## V4.0 r59 增补（QA-0319，隔离树 `fix/v4-r58-email-correction-atomicity`）

> 由 `origin/main@7bdcd16aa` 开发，最终 rebase 到 `1dd23e7f1a`；rebase 只并入他人的告警去重与定时器确定性修复，本轮代码未变。

| 门禁 | 本轮增量 | 状态 |
|:---|:---|:---|
| Gate 1 代码质量 | `go vet ./handlers/email_intake`、`go build -p 1 -ldflags='-s -w' ./...`、pinned gofumpt v0.7.0（两文件）、`docs-gate/run-all.sh --strict` | **PASS**：EXIT=0 / 零输出；文档复审标记更新后 8/8（复审前 C.5 日期阈值 FAIL） |
| Gate 2 领域逻辑 | 失败注入用例 + 成功路径用例；修复前精确红、两路反向注入精确红、`cmp` 逐字恢复后全绿 | **PASS**；`handlers/email_intake` 整包与全 handler 包 EXIT=0 |
| Gate 3/4/5/6 | 场景 A–G、Playwright E2E、真实 PG 并发、空卷首装复跑、升级预检、备份恢复、两租户 IDOR 矩阵 | **本轮未执行**，不因上述 PASS 转绿 |

本轮只改邮件报修人工修正的事务边界与其新增测试；**不**把「相关用例全绿」写成「商业可交付」。

## V4.0 r42 增补（QA-0309，隔离树 `fix/v4-r42-instance-detail-error-honesty`）

| 门禁 | 本轮增量 | 状态 |
|:---|:---|:---|
| Gate 1 代码质量 | `tsc --noEmit`、`lint:check`（0 errors）、`lint:antd`、docs-gate `--strict` | **PASS**，EXIT=0；docs-gate 8/8 |
| Gate 2 领域逻辑 | 三例错误诚实性回归 + 三路反向注入各精确红 1 例 + `cmp` 恢复 | **PASS**；工作流组件 14 suites / 175 tests 全绿 |
| Gate 3/5/6 | 场景 A–G、E2E、空卷首装、升级预检、备份恢复 | **本轮未执行**，不因上述 PASS 转绿 |

**注意**：Gate 1/2 的本轮 PASS 只覆盖工作流详情页组件及相关测试；其余门禁沿用上方基线记录，不重复宣称。

## V4.0 r41 增补（QA-0309，隔离树 `fix/v4-r41-workflow-instance-pagination`）

| 门禁 | 本轮增量 | 状态 |
|:---|:---|:---|
| Gate 1 代码质量 | 改动两文件 `tsc --noEmit` EXIT=0；eslint 0 error（1 条存量 warning）；`lint:antd` EXIT=0；全量 Jest 335/340 suites（干净基线 325/340，失败为存量时序不稳定） | **PASS（本轮文件）** |
| Gate 2 领域逻辑 | 实例列表服务端分页/错误态两例：修复前红、两路反向注入精确红、`cmp` 恢复后 4/4 绿 | **PASS** |
| Gate 3/5/6 | 场景 A–G、真实浏览器 E2E、首装/升级预检/备份恢复 | **本轮未执行**，不转绿 |

本轮只改前端监控页与其测试；**不**把「相关用例全绿」写成「商业可交付」。

## V4.0 r45 增补（QA-0311，隔离树 `fix/v4-r45-scoped-hardening`）

| 门禁 | 本轮增量 | 状态 |
|:---|:---|:---|
| Gate 1 代码质量 | `go build ./...`、`go vet`（三包）、pinned gofumpt v0.7.0、docs-gate `--strict` | **PASS**：BUILD_OK / VET_OK / GOFUMPT_CLEAN；docs-gate 8/8 |
| Gate 2 领域逻辑 | 重开后 SLA 状态/时间戳/逾期扫描三断言 + 无绑定降级用例 + 两路反向注入 | **PASS**（精确红/逐字恢复/复绿；相关三包 `go test` 全绿） |
| Gate 3/4/5/6 | 场景 A–G、E2E、空卷首装、升级预检、备份恢复、两租户 IDOR 矩阵 | **本轮未执行**，不因上述 PASS 转绿 |
## V4.0 r51 增补（QA-0315，隔离树 `fix/v4-r51-alert-promotion-dedup`）

- **Gate 1（代码质量）**：`go build ./...`、`go vet`（alertpromotion + connector/alert）、pinned gofumpt v0.7.0 三文件零输出、docs-gate `--strict` —— 见本轮 PR body 实测结论。
- **Gate 2（领域逻辑）**：告警提升 `Promote` 9/9 用例绿；两路反向注入精确红、`cmp` 逐字恢复后复绿（QA-0315 判别点）。
- **Gate 3/4/5/6**：**不因本轮转绿**。场景 A–G、真实浏览器 E2E、两租户 IDOR 矩阵、空卷首装复跑、升级预检、备份恢复仍未在本轮执行。
- 结论：本轮是 P1 领域逻辑修复，不改变「未达商业可交付」的总体判定。
## V4.0 r54 增补（QA-0316，隔离树 `fix/v4-r54-status-reopen-sla`）

| 门禁 | 本轮增量 | 状态 |
|:---|:---|:---|
| Gate 1 代码质量 | `go build ./...`、`go vet`（三包）、pinned gofumpt v0.7.0 | **PASS**：BUILD_OK / VET_OK / GOFUMPT_CLEAN（docs-gate 结果以 PR 最终记录为准） |
| Gate 2 领域逻辑 | 重开后 SLA 清戳/回 active/逾期扫描三断言 + hook 失败回滚 + 两路反向注入 | **PASS**（精确红 / 逐字恢复 / 复绿；相关包测试全绿） |
| Gate 3/4/5/6 | 场景 A–G、E2E、空卷首装、升级预检、备份恢复、两租户 IDOR 矩阵 | **本轮未执行**，不因上述 PASS 转绿 |
## V4.0 r55 增补（B-r54-1，隔离树 `fix/v4-r55-confirm-recovery-status-source`）

| 门禁 | 本轮增量 | 状态 |
|:---|:---|:---|
| Gate 1 代码质量 | `go vet ./handlers/incident/`、pinned gofumpt v0.7.0 两文件均 EXIT=0 零输出；默认 `go build ./...` 因 DWARF 链接 temp 空间耗尽报环境红，`go build -p 1 -ldflags='-s -w' ./...` EXIT=0 证源码可编译 | **PASS（代码层）**；默认 build 为环境红非代码错 |
| Gate 2 领域逻辑 | 10 状态全词表契约用例：修复前 `assigned` 两断言精确红（文案不一致 + pending 意图残留），反向注入补回放行分支再精确红，`cp`+`cmp` 逐字恢复后 9 例全绿；整包 `go test` EXIT=0 | **PASS** |
| Gate 3/4/5/6 | 场景 A–G、Playwright E2E、真实 PG、空卷首装、升级预检、备份恢复、两租户 IDOR 矩阵 | **本轮未执行**，不因上述 PASS 转绿 |

本轮为 P2 一致性修复（同类拒绝文案统一、被拒路径无副作用），不改 schema / 路由 / 权限码 / API 契约。

## V4.0 r65 增补（QA-0321 PR #268 rebase 复核，无新增业务代码）

| 门禁 | 本轮增量 | 状态 |
|:---|:---|:---|
| Gate 1 代码质量 | `go build -p 1 -ldflags='-s -w' ./...`、`go vet`（三包）、pinned gofumpt v0.7.0 三文件零输出、`DOCS_GATE_ARGS=--strict make docs-gate` 8/8 | **PASS**（均 EXIT=0） |
| Gate 2 领域逻辑 | 新基线三包 `go test` EXIT=0；r61 判别用例经反向注入仍精确红，`cp`+`cmp` 逐字恢复 | **PASS**（复核，未新增用例） |
| Gate 3/4/5/6 | 场景 A–G、Playwright E2E、真实 PG、两租户 IDOR 矩阵、空卷首装复跑、升级预检、备份恢复 | **本轮未执行**，不因上述 PASS 转绿 |

交付状态：PR #268 从 `CONFLICTING` 变为 `MERGEABLE`（OPEN，未合并/未部署）；`mergeStateStatus=BLOCKED`
是分支保护等待用户 review，按本项目口径不计 P0 技术阻断。总体仍**未达商业可交付**。
## V4.0 r66 增补（QA-0322，隔离树 `fix/v4-r66-batch-delete-honesty`）

| Gate | 增量结论 |
|:---|:---|
| Gate 1 代码质量 | PASS：build / vet / pinned gofumpt / docs-gate --strict 8/8 全绿（新基线 `8e4b98fe4` 实测） |
| Gate 2 领域逻辑 | PASS：三包 go test 全绿 + 两路反向注入精确红 + 正控制保绿；批量删除「请求数=落库数」不变量有判别性守卫 |
| Gate 3 业务闭环 | 不变：场景 A–G 未执行 |
| Gate 4 安全 | 部分增量：批量删除跨租户夹带不再伪造成功，对端行零副作用（Repository/Service 级证据）；两租户 IDOR 全矩阵仍未执行 |
| Gate 5 交付 | 不变：首装 r31 PASS；升级预检 / 备份恢复未执行 |
| Gate 6 客户验收 | 不变：证据包不完整，无签字材料 |

## V4.0 r73 增补（QA-0323，隔离树 `fix/v4-r73-scoped-hardening`）

| Gate | 增量结论 |
|:---|:---|
| Gate 1 代码质量 | PASS：`go build -p 1 -ldflags='-s -w' ./...` EXIT=0（5m15s）、`go vet ./handlers/systemconfig` EXIT=0、pinned gofumpt v0.7.0 两文件零输出、`DOCS_GATE_ARGS=--strict make docs-gate` 8 total / 0 failed。全仓 `go test ./...` 本轮未执行 |
| Gate 2 领域逻辑 | `handlers/systemconfig` 3 例判别性回归：修复前 1 红、两路反向注入各 1 红、`cp`+`cmp` 逐字恢复后 3/3 绿；批量配置「请求项=落库项或整批失败」不变量有守卫 |
| Gate 3 业务闭环 | 不变：场景 A–G 未执行 |
| Gate 4 安全 | 增量：批量配置更新写路径补租户谓词，跨租户同名配置不改写；完整两租户 IDOR 矩阵仍未执行 |
| Gate 5 交付 | 不变：首装 r31 PASS；升级预检 / 备份恢复未执行 |
| Gate 6 客户验收 | 不变：证据包不完整，无签字材料 |
## V4.0 r74 增补（QA-0324，隔离树 `fix/v4-r74-cmdb-batch-delete-honesty`）

| Gate | 增量结论 |
|:---|:---|
| Gate 1 代码质量 | PASS：`go build -p 1 -ldflags='-s -w' ./...` EXIT=0、`go vet ./internal/services` EXIT=0、pinned gofumpt v0.7.0 两文件零输出（docs-gate 结果见提交时补记） |
| Gate 2 领域逻辑 | PASS：`internal/services` 整包 `go test` 105.345s 全绿；部分失败回滚计数用例修复前精确红、反向注入再次精确红、`cmp` 逐字恢复后复绿，正控制保绿 |
| Gate 3 业务闭环 | 不变：场景 A–G 未执行 |
| Gate 4 安全 | 不变：本轮为计数诚实性，非鉴权边界；两租户 IDOR 全矩阵仍未执行 |
| Gate 5 交付 | 不变：首装 r31 PASS；升级预检 / 备份恢复未执行 |
| Gate 6 客户验收 | 不变：证据包不完整，无签字材料 |

交付状态：CMDB 批量删除的「API 200 ≠ 业务成功」单点已修，总体仍**未达商业可交付**。


## V4.0 r83 增补（QA-0329，隔离树 `fix/v4-r83-scoped-hardening`）

| Gate | 增量结论 |
|:---|:---|
| Gate 1 代码质量 | PASS：`go build -p 1 -ldflags='-s -w' ./...` EXIT=0、`go vet ./handlers/ticket_rating/... ./common/...` EXIT=0、pinned gofumpt v0.7.0 两文件零输出、`DOCS_GATE_ARGS=--strict make docs-gate` 8 total / 0 failed；C.6.4 产物面 388=388 不变 |
| Gate 2 领域逻辑 | PASS：`handlers/ticket_rating` 3 例判别性回归——修复前 3 精确红、反向注入（`RespondError`→`FailWithErr`，`MATCH_COUNT=1`）再 3 精确红、`cp`+`cmp` 逐字恢复后整包全绿（含既有 HTTP 契约 7 例）；未分类错误回落 generic 正控制保绿 |
| Gate 3 业务闭环 | 不变：场景 A–G 未执行；评分拒绝文案是闭环可用性增量，不构成完整场景通过 |
| Gate 4 安全 | 不变：本轮为错误文案诚实性，未分类错误仍不泄漏 `err.Error()`（正控制）；两租户 IDOR 全矩阵仍未执行 |
| Gate 5 交付 | 不变：首装 r31 PASS；升级预检 / 备份恢复未执行 |
| Gate 6 客户验收 | 不变：证据包不完整，无签字材料 |

交付状态：评分业务拒绝的可操作文案缺口（需求 #9）单点已修，总体仍**未达商业可交付**。
## r85 增补（QA-0330 评审组审批人跨租户隔离）

- Gate 1（代码质量）：本轮隔离树 `go build -p 1 -ldflags='-s -w' ./...` / `go vet ./internal/services/` / pinned gofumpt v0.7.0 均 EXIT=0；`internal/services` 整包 `go test` EXIT=0（99.994s）。
- Gate 2（领域逻辑）：评审组审批人解析的租户谓词 + active 过滤补齐，判别性回归修复前红、反向注入红、逐字恢复绿。
- Gate 4（安全）：仅补「评审组审批人解析」单点跨租户读面；**不转绿**——完整两租户 IDOR 负向矩阵（列表/搜索/导出/批量/异步/Agent 工具）仍未执行。
- Gate 3/5/6：不变。场景 A–G、Playwright E2E、真实 PG、空卷首装复跑、升级预检、备份恢复本轮未执行。

## V4.0 r97 增补（QA-0338，隔离树 `fix/v4-r97-scoped-hardening`）

| Gate | 增量结论 |
|:---|:---|
| Gate 1 代码质量 | `go vet ./handlers/asset/...` EXIT=0；pinned gofumpt v0.7.0 四文件零输出；`go build -p 1 -ldflags='-s -w' ./...`、`DOCS_GATE_ARGS=--strict make docs-gate` 结果见本轮质量报告 |
| Gate 2 领域逻辑 | `go test -p 1 ./handlers/asset -count=1` EXIT=0；关联对象租户归属由 6 个负向子例 + 2 个正控制守卫，修复前/反向注入均精确红 |
| Gate 3 业务闭环 | 不变：场景 A–G 未执行；资产↔CMDB 引用一致性仅为单点增量，不构成完整闭环 |
| Gate 4 安全 | 增量：资产/许可证写面的请求体引用不再接受跨租 ID（6 条 HTTP 负向证据）；**不转绿**——两租户 IDOR 全矩阵（列表/搜索/导出/批量/异步/Agent 工具）仍未执行 |
| Gate 5 交付 | 不变：首装 r31 PASS；升级预检 / 备份恢复未执行 |
| Gate 6 客户验收 | 不变：证据包不完整，无签字材料 |

交付状态：资产/许可证关联对象跨租写入单点已修，总体仍**未达商业可交付**。
## r96 增补（QA-0337 BPMN 任务审计跨租户污染）

- Gate 1（代码质量）：隔离树 `go build -p 1 -ldflags='-s -w' ./...` EXIT=0；`go vet ./internal/services/ ./handlers/bpmn/ ./service/bpmn/` EXIT=0；pinned gofumpt v0.7.0 两文件零输出；三包 `go test -count=1` EXIT=0（97.405s / 2.819s / 5.884s）。
- Gate 2（领域逻辑）：任务级审计归属统一取 `task.TenantID`，实例键/定义 ID 仅在任务租户内回填；三例判别测试修复前红、反向注入红、`cmp` 逐字恢复绿，正控制保住实例信息回填。
- Gate 4（安全）：仅补「BPMN 任务审计写入跨租户归属」单点；**不转绿**——两租户 IDOR 负向矩阵（列表/搜索/导出/批量/异步/Agent 工具）与真实 PG 审计读面仍未执行。
- Gate 3/5/6：不变。场景 A–G、Playwright E2E、真实 PG 并发、空卷首装复跑、升级预检、备份恢复本轮未执行。

交付状态：本轮关闭一个 P1 跨租户审计污染点，总体仍**未达商业可交付**。
## r94 增补（QA-0336 规则自动分派跨租户/停用被指派人）

- **Gate 1**：`go vet ./internal/services/ ./handlers/assignment_smart/` EXIT=0；pinned gofumpt v0.7.0 两文件零输出；C.6.4 产物面 388=388。整包 `go test -p 1 ./internal/services/` 116.571s ok、`./handlers/assignment_smart/` 0.166s ok（timer 时序用例满载偶发红已在隔离重跑排除，非本批引入）。全仓 `go build ./...` 本轮未单独执行（受冷树 ent 编译成本所限），按既有 Gate 1 基线条目保留。
- **Gate 2**：工单自动分派两入口（绑定规则 + auto-assign）的被指派人归属/校验通过判别性回归；P0-01 工单责任人一致性、P0-04 跨租户引用注入单点收口。
- **Gate 3/4/5/6**：不变——场景 A–G、Playwright E2E、两租户 IDOR 全矩阵、空卷首装复跑、升级预检、备份恢复本轮未执行；QA-0303 已合入 main，其余见 `defect-backlog.md`。

## r93 增补（Gate 4 可重复入口，隔离树 `fix/v4-r93-tenant-idor-matrix`）

| Gate | 增量结论 |
|:---|:---|
| Gate 1 代码质量 | 新增 shell 门禁脚本 `bash -n` 通过；本轮零 Go 业务代码改动 |
| Gate 2 领域逻辑 | 16 个既有跨租户 HTTP 判别用例（analytics/asset/auditlog/change_review/provisioning/ticket_attachment/ticket_comment/ticket_dependency/ticket_notification/ticket_view）基线全绿 `-run 'CrossTenant\|TenantIsolation'` EXIT=0 |
| Gate 3 业务闭环 | 不变：场景 A–G 未执行 |
| Gate 4 安全 | **增量（非转绿）**：新增 `make tenant-idor-matrix` 一条命令覆盖 10 包跨租户负向面，fail-closed 且产出三件证据；判别性自检正控制 PASS / 注入失败精确红 FAIL + 逐字恢复。仍未覆盖列表/搜索/导出/批量/异步/Agent 工具全矩阵，PG DSN 用例由 CI 覆盖——Gate 4 **不因此转绿** |
| Gate 5 交付 | 不变：首装 r31 PASS；升级预检 / 备份恢复未执行 |
| Gate 6 客户验收 | 不变：证据包不完整，无签字材料 |

## r93 增补（QA-0335 分派规则 actions 校验与 panic 收口）

- Gate 1（代码质量）：隔离树 `go build -p 1 -ldflags='-s -w' ./...` / `go vet` / pinned gofumpt v0.7.0 / `docs-gate --strict` 结果见本轮质量报告；affected 两包 `go test` EXIT=0；C.6.4 388=388。
- Gate 2（领域逻辑）：分派规则写面/执行面共用同一校验判据，畸形配置从「保存 200 + 执行 panic」变为「400/4000 + 可操作文案」；服务层 2 例 + HTTP 层 1 例判别性回归修复前红、反向注入红、逐字恢复绿。
- Gate 3（业务闭环）：仍**不变**——这是自动分派入口的可用性增量，不等于员工工单闭环场景 A 完整通过；场景 A–G 本轮未执行。
- Gate 4（安全）：不变。本轮无租户/权限面变更，两租户 IDOR 全矩阵仍未执行。
- Gate 5/6：不变。升级预检、备份恢复、客户验收证据包本轮未执行。
- 商业可交付结论：仍为**否**。
## V4.0 r100 增补（QA-0341，隔离树 `fix/v4-r100-qa0341-untyped-ticket-autoassign`）

| Gate | 增量结论 |
|:---|:---|
| Gate 1 代码质量 | PASS：`go build ./...` EXIT=0、`go vet ./internal/services` EXIT=0、pinned gofumpt v0.7.0 三文件零输出；C.6.4 产物面 388=388 不变（回归用例并入既有 `ticket_service_test.go`，不新增 `internal/services` 文件） |
| Gate 2 领域逻辑 | PASS：`internal/services` 3 例判别性回归——修复前 3 精确红、两路反向注入各精确红、`cp`+`cmp` 逐字恢复后 3/3 绿；`internal/services`（110.075s）、`handlers/ticket`、`handlers/assignment_smart`、`handlers/ticket_workflow`、`router` 全包 EXIT=0；推荐列表 `TestTicketAssignRecommendationsRouteEnvelope` 契约保持绿 |
| Gate 3 业务闭环 | 部分改善：P0-01 服务台闭环的首个阻断点（建单即被派给管理员 → 接单 409）已修；场景 A 真实浏览器完整闭环复跑结果见 r98 证据包，跑通前 Gate 3 不转绿 |
| Gate 4 安全 | 不变：本轮为分配语义修复，未引入跨租户读写变化；两租户 IDOR 全矩阵仍未执行 |
| Gate 5 交付 | 不变：空卷首装 r31 PASS；升级预检 / 备份恢复未执行 |
| Gate 6 客户验收 | 不变：证据包不完整，无签字材料 |

交付状态：P0-01 服务台接单阻断根因已修，总体仍**未达商业可交付**。

## r102 增补（QA-0342 变更单受指人归属）

| Gate | 本轮状态 |
|:---|:---|
| Gate 1 代码质量 | PASS：`go build`（`-p 1 -s -w`）EXIT=0、`go vet` EXIT=0、pinned gofumpt v0.7.0 零输出；C.6.4 产物面 388=388 不变（回归用例在 `handlers/change/`，不计入 `internal/services` 顶层） |
| Gate 2 领域逻辑 | PASS：`handlers/change` 4 例判别回归——修复前 2 精确红、反向注入 2 精确红、逐字恢复后整包 5.562s EXIT=0 |
| Gate 3 业务闭环 | 不变：场景 A 真实浏览器完整闭环未在本轮执行，不转绿 |
| Gate 4 安全 | 部分改善：变更域受指人写面补同租户 + 在职校验（与 ticket/incident/problem 对齐）；两租户 IDOR 全矩阵仍未执行 |
| Gate 5 交付 | 不变：空卷首装 r31 PASS；升级预检 / 备份恢复未执行 |
| Gate 6 客户验收 | 不变：证据包不完整，无签字材料 |

交付状态：变更受指人越权写入已修，总体仍**未达商业可交付**。

## r109 记录（QA-0350）

- Gate 1 代码质量：PASS — `go build -p 1 -ldflags='-s -w' ./...` EXIT=0；两包 `go vet` EXIT=0；pinned gofumpt v0.7.0 四文件无输出；`docs-gate --strict` 8/8。
- Gate 2 领域逻辑：PASS（本切片）— 评论/附件读面用户富化一律带租户谓词，跨租/已删除留空、同租正控制保留；两包整包 `go test -count=1` EXIT=0。判别用例修复前精确红、反向注入再红、`cmp` 逐字恢复。
- Gate 3 业务闭环：不变 — 场景 A–G 未执行（NOT_RUN）。
- Gate 4 安全：本轮补 P0-04 读面越权单点 — 两例跨租身份泄漏由 API 200 变「留空」，负向三断言 + 同租正控制。两租户 IDOR 全矩阵仍未执行。
- Gate 5 交付：不变 — 空卷首装/升级预检/备份恢复本轮未执行。
- Gate 6 客户验收：不变 — 证据包未更新场景 A–G。
- 结论：单一读面越权缺陷已修复并有判别性回归；**不代表整体达到商业可交付**，Gate 3/5/6 仍未闭合。
