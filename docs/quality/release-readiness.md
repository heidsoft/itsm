# Release Readiness — V5.1（2026-12-18）

> 判定依据：`docs/quality/release-gates.md` Gate 1–6。任一强制门禁失败 → **NO-GO**。
> 状态口径：**[HEAD实测]** / **[历史证据]** / **[部分验证]** / **[未执行]** / **[阻塞]**。
> 本文件是发布就绪的**单一事实源**；每日随 `daily-report-*.md` 更新，不使用百分比描述完成度。

## 总判定：🔴 NO-GO

**阻断项（任一即 NO-GO，当前 4 项）**：

| # | 阻断项 | 门禁 | 状态 |
|:---|:---|:---|:---|
| B1 | main `Lint` failure（5 文件 gofumpt 漂移，run `50040502265`） | Gate 1 | [HEAD实测] |
| B2 | main `Swagger Docs Freshness` failure（analytics/export 路径迁移未重生成，本轮复现 90+/90− diff） | Gate 1 | [HEAD实测] |
| B3 | Gate 3 场景 A–G 端到端证据全部未填充（`customer-acceptance.md` §2 七行全「待填」）；员工工单闭环未端到端验证 | Gate 3/6 | [未执行] |
| B4 | Gate 5 升级预检 / 备份恢复 / 迁移幂等实跑（仅首装 r31 有历史证据） | Gate 5 | [未执行] |

**修复载体已就绪待人工审批**：B1+B2 = PR **#324**（31 checks 全绿、零审批 BLOCKED）。
合并 #324 后 B1/B2 关闭；B3/B4 需后续切片实跑。

## Gate 1 — 代码质量

| 判据 | 结论 | 状态 |
|:---|:---|:---|
| 编译 `go build ./...` | CI `Build=SUCCESS`（#324 checks，12-18） | [历史证据] |
| Lint（gofumpt v0.7.0 + go vet） | **FAIL**：5 文件漂移；其中 3 个在 CI 盲区（`cd itsm-backend` 只查后端，QA-0363） | [HEAD实测] |
| 单元测试 | CI `Test=SUCCESS`（#324 checks） | [历史证据] |
| 文档门禁 | `Docs Gate (C.6 hard)=SUCCESS`（#324 checks） | [历史证据] |
| 依赖安全 | `Trivy`/`NPM Security Audit`/`Go Vulnerability Check` SUCCESS（#324 checks） | [历史证据] |
| Swagger 契约新鲜度 | **FAIL**（main）；#324 分支 SUCCESS | [HEAD实测] |
| Ent 生成代码漂移 | `Ent generated code drift=SUCCESS`（#324 checks）；本机 `entgen --check` 被内存护栏 fail-closed 未跑 | [历史证据]+[阻塞]本机资源 |

## Gate 2 — 领域逻辑

| 判据 | 结论 | 状态 |
|:---|:---|:---|
| 工单状态机 / CAS | 存量契约测试 + r110 验收栈全生命周期实测（accept→resolve→reopen→close） | [部分验证] |
| 权限策略 / 菜单一致 | `internal/layering/*contract_test.go` 存量；**权限变化后 UI 复验未做** | [部分验证] |
| 工作流执行语义 | **审批节点尚未运行验证**（任务书点名优先项）；r110 实测发现接单竞态 QA-0359（P1，未修） | [部分验证]+开放 P1 |
| CMDB 关系 | r23 写谓词判别用例（存量）；r110 基础 CRUD/类型/告警实测 PASS | [部分验证] |
| SLA 计算 | r18/r60 判别用例（存量）；**工作日/节假日/暂停恢复/升级通知联动未端到端** | [部分验证] |

## Gate 3 — 业务闭环

| 判据 | 结论 | 状态 |
|:---|:---|:---|
| P0-01 员工工单闭环 | r110 真实浏览器三角色主体旅程 PASS（建单→接单→解决→关闭），但**含 P1 竞态死卡缺陷 QA-0359** | [部分验证] |
| P0-02 空数据库首装 | PASS（r31 历史证据） | [历史证据] |
| P0-03 菜单/权限一致 | 存量契约测试 | [部分验证] |
| P0-04 两租户 IDOR 隔离 | r110 API 面两租户矩阵 PASS（双向 404/403、写归属、越权 2003）；**页面层面未验证**；r116 E2E spec 已重写为真实断言（本地未推送） | [部分验证] |
| 场景 A–G | **全部未填充**（`customer-acceptance.md` §2）；映射层已建（`business-scenario-matrix.md`，证据状态四分法标注）；r110 覆盖 A 的部分旅程 | [未执行] B3 |

## Gate 4 — 安全

| 判据 | 结论 | 状态 |
|:---|:---|:---|
| 无未缓解 P0/P1 安全缺陷 | 台账无开放 P0 安全项；P1 租户族（QA-0350/0351/0352）修复在途未合 | [部分验证] |
| 租户隔离测试 | API 面矩阵 PASS（r110）；E2E 页面面 r116 已写待合 | [部分验证] |
| 审计绕过 / Agent Tool Abuse | r18/r27/r29 守卫存量；本轮未重跑 | [未执行] |
| 敏感信息扫描 | CI `Secret Detection=SUCCESS`（#324 checks）；r110 提交前人工扫描 0 命中 | [历史证据]+[HEAD实测] |

## Gate 5 — 交付

| 判据 | 结论 | 状态 |
|:---|:---|:---|
| 全新环境安装 | PASS（r31 历史证据 + r110 验收栈二次实测：8 容器 healthy、102 迁移、readyz 双对齐） | [历史证据]+[HEAD实测] |
| 升级预检 / 迁移升级 | **未执行** | [未执行] B4 |
| 备份恢复演练 | **未执行** | [未执行] B4 |
| 容器异常退出重启 / 故障恢复 / 升级回滚 | **未执行** | [未执行] |
| 配置错误检测与可理解提示 | 部分（r110：SMTP 未配置 503 fail-closed 正确；审批链缺人 400 文案自解释 QA-0362） | [部分验证] |

## Gate 6 — 客户验收

| 判据 | 结论 | 状态 |
|:---|:---|:---|
| Scenario→Case→API→DB→UI→Audit 完整证据包 | **不完整**（七场景证据位全空） | [未执行] B3 |
| 人工签字支持材料 | 未生成 | [未执行] |
| 已知限制披露 | `customer-acceptance.md` §4 已列（README 未 GA、插件 501、云发现未验收等） | [历史证据] |

## E2E 执行分层（Gate 1/3 支撑，详见 `docs/testing/e2e-suite-inventory.md`）

| 层 | 设计 | 现状 |
|:---|:---|:---|
| PR 冒烟 | Smoke 9 spec | **未接线**（frontend-ci 无 E2E） |
| main 关键回归 | Critical 28 spec | **未接线**（ga-gate 仅跑 1 spec） |
| 定时全量 | 75 spec | **未接线** |
| 失败证据 | trace/screenshot/video retain-on-failure + report retention 14d | ✅ 配置已具备（[HEAD实测] playwright.config.ts） |

## 关闭 NO-GO 的最短路径

1. **[人工] 审批合并 #324** → B1/B2 关闭，main required checks 转绿。
2. QA-0363：Lint 改全仓覆盖 + 格式化剩余 3 文件（防盲区复燃）。
3. B3：按 `business-scenario-matrix.md`（证据链）+ `e2e-suite-inventory.md`（spec 分级）补证据，优先场景 C/D（任务书点名）与场景 A（已有部分旅程）。
4. B4：隔离环境执行 preflight + 备份恢复 + 升级回滚三个脚本（`scripts/preflight.sh`、`prod-backup.sh`、`prod-restore-drill.sh`）。
