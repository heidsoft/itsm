# QA-0519 — SLA 统计资源身份与错误语义守卫（V2.6）

- 日期：2027-01-02
- 基线：`origin/main` @ `50959e7ab`（Merge PR #548）
- 分支：`fix/qa0517-sla-metrics-resource-identity`
- 变更：`internal/services/sla_monitor_service.go`（+11/−2）、
  `internal/services/sla_metrics_resource_identity_postgres_test.go`（新增守卫）、
  `.github/workflows/pg-integration-guard.yml`（QA-0519 步骤 + PASS=3 零 SKIP 哨兵）

## 1. 已确认缺陷（真实生产路径）

生产调用链：`tickets/analytics/page.tsx`（SLA 达标率卡片）→ `GET /api/v1/tickets/stats?window=...`
→ `handlers/ticket/service.go GetStats → attachSLACompliance` →
`internal/services/sla_monitor_service.go CalculateSLAMetrics`。

缺陷代码（修复前 `sla_monitor_service.go:1186`）：

```go
hasViolation, _ := s.client.SLAViolation.Query().
    Where(
        slaviolation.TicketID(t.ID),
        slaviolation.TenantIDEQ(tenantID),
    ).
    Exist(ctx)
```

1. **资源身份二元组，缺 ticket_type（INV-01 / INV-08 违反）**
   `sla_violations` 是多态表（`ticket_type ∈ ticket/incident/problem`，schema
   `ent/schema/slaviolation.go:17`）。同租户内工单 #N 与事件 #N / 问题 #N 的数字 ID
   各自独立自增（三张独立表），仅凭 `(tenant_id, ticket_id)` 无法区分资源域：
   事件 #N 的违约会把工单 #N 判成违约，直接污染工单 SLA 达标率。
   该类缺陷在 #542 已于 `handlers/sla` 两处查询修复（`TicketTypeEQ("ticket")`），
   但共享层 `CalculateSLAMetrics` 漏改——同类缺陷的遗漏点。
2. **查询错误被静默吞掉（INV-05 违反）**
   `hasViolation, _ :=` 丢弃错误：数据库故障、上下文取消/超时均返回
   `Exist=false`，被解读为「无违约」→ 虚假 100% 达标。与
   `attachSLACompliance` 的注释契约（「nil 与 0% 必须区分」）相悖：
   失败时 `metrics` 照常返回，`SLACompliance` 按 0 违约算出假数字。

## 2. 修复（最小改动）

```go
hasViolation, err := s.client.SLAViolation.Query().
    Where(
        slaviolation.TicketID(t.ID),
        slaviolation.TicketTypeEQ("ticket"),
        slaviolation.TenantIDEQ(tenantID),
    ).
    Exist(ctx)
if err != nil {
    return nil, fmt.Errorf("failed to query SLA violations for ticket %d: %w", t.ID, err)
}
```

- 资源身份 = `(tenant_id, ticket_type, ticket_id)` 三元组；
- 错误上抛（handler 层 `attachSLACompliance` 已有 `err != nil` 分支保持 nil 不造假）。

## 3. 资源身份查询矩阵（`SLAViolation.Query` 全仓生产点）

| 位置 | 函数 | 生产路径 | TenantID | TicketType | 其他过滤 | 错误处理 |
|:--|:--|:--|:--|:--|:--|:--|
| sla_monitor_service.go:361 | CheckSLAViolations | 扫描 worker | ✅ | ❌（按 ticket 域循环，靠 TicketID+ViolationType） | IsResolved=false | 上抛 |
| sla_monitor_service.go:552 | createIncidentViolation | 事件扫描 | ✅ | ✅ incident | IsResolved=false | 上抛 |
| sla_monitor_service.go:696 | createIncidentViolation 幂等 | 事件扫描 | ✅ | ✅ incident | TicketID+ViolationType+IsResolved | 上抛 |
| sla_monitor_service.go:767 | createProblemViolation | 问题扫描 | ✅ | ✅ problem | IsResolved=false | 上抛 |
| sla_monitor_service.go:910 | createProblemViolation 幂等 | 问题扫描 | ✅ | ✅ problem | TicketID+ViolationType+IsResolved | 上抛 |
| sla_monitor_service.go:1039 | createViolation 幂等 | 工单扫描 | ✅ | ❌（TicketID 域内自洽，无跨域同 ID 风险） | TicketID+ViolationType+IsResolved | 上抛 |
| **sla_monitor_service.go:1190** | **CalculateSLAMetrics** | **tickets/stats API** | ✅ | **修复前 ❌ → 修复后 ✅ ticket** | — | **修复前吞错 → 修复后上抛** |
| sla_monitor_service.go:1269 | GetSLAComplianceByDefinition | 无生产路由（孤儿） | ✅ | ❌ | — | — |
| sla_monitor_service.go:1686/1796/1845 | GetDashboardMetrics | SLA Dashboard 读模型 | ✅ | ❌ | — | 需后续核 |
| dashboard_service.go:158 | GetSLAComplianceData | **`GET /api/v1/dashboard/sla-data`**（生产） | ✅ | **❌ 同类缺陷（残留）** | ResolvedAtIsNil + HasTicketWith(30d, deleted) | 降级 0（有 warn） |
| analytics_service.go:314 | calculateSummary | 运营分析（如接线） | ✅ | **❌ 同类缺陷（残留）** | TicketIDIn(ids) | 上抛 |
| sla_policy_service.go:397 | GetSLAComplianceRate | 无生产调用方 | ✅ | ❌ | — | — |
| handlers/sla/repository_impl.go（6 处） | GetTicketStats / GetComplianceReportData 等 | SLA Dashboard | ✅ | ✅（#542 已修） | — | — |

**结论**：共享层 8 处 `SLAViolation.Query` 中，带 TicketTypeEQ 的只有
incident/problem 专用 4 处（:552/:696/:767/:910）与 #542 修复的 handlers/sla 6 处；
ticket 域聚合（CalculateSLAMetrics、GetSLAComplianceData、calculateSummary、
GetSLAComplianceByDefinition、GetDashboardMetrics）全部缺 ticket_type 过滤。
本轮只修 `CalculateSLAMetrics`（V2.6 授权范围）；其余点列为剩余风险，不擅自扩大改动。

## 4. RED / GREEN / 反向验证（真实 PostgreSQL）

隔离库：`itsm_init_test_sla_metrics_identity`（`ITSM_SLA_METRICS_IDENTITY_DSN`）。
守卫：`internal/services/sla_metrics_resource_identity_postgres_test.go`（3 例）。

| 用例 | 覆盖 | 修复前（RED） | 修复后（GREEN） |
|:--|:--|:--|:--|
| TestSLAMetricsIdentity_Postgres_CrossDomainSameID | T01 ticket#1 vs incident#1（仅事件违约）、T02 vs problem#1、T05 真实工单违约识别、T04 响应+解决双违约只计一次、T06 无违约 | **FAIL**（violatedTickets=1≠0，事件违约串号到工单） | PASS |
| TestSLAMetricsIdentity_Postgres_TenantIsolation | T03 跨租户隔离（租户 A 违约不串号到租户 B） | PASS（基线本就带 TenantIDEQ） | PASS |
| TestSLAMetricsIdentity_Postgres_QueryErrorNotSwallowed | T07 违约表不可查（RENAME 后查询报错）必须上抛；T08 上下文取消必须报错；恢复后正常路径正确 | **FAIL**（错误被吞，返回 nil err + 假 100%） | PASS |

验证链：
1. RED（基线 `50959e7ab`）：3 例中 2 FAIL（CrossDomainSameID、QueryErrorNotSwallowed）+ 1 PASS（TenantIsolation 基线已正确）。
2. GREEN（修复后）：3/3 PASS，`--- SKIP:` = 0（带 vet）。
3. 中和 A（删 `TicketTypeEQ("ticket")`）：CrossDomainSameID **FAIL**（1 例）。
4. 中和 B（保留 ticket_type 过滤但 `_ = err` 吞错）：QueryErrorNotSwallowed **FAIL**（1 例）。
5. 恢复（`cp` + `cmp` → `RESTORED_IDENTICAL`）：3/3 PASS。

## 5. 回归与门禁

- `go test ./internal/services/`（全包）：**ok** 113.5s。
- `go test ./handlers/ticket/ ./handlers/sla/ ./internal/layering/`：全 **ok**（含
  `TestTicketStatsWindowedContract` 等 stats 契约测试——`GetStats → attachSLACompliance`
  真实 handler 入口）。
- `go build ./...`：OK。
- `gofumpt -l`（v0.7.0，CI pinned）：clean。
- `git diff --check`：OK。
- CI 守卫接线：`pg-integration-guard.yml` 新增 `ITSM_SLA_METRICS_IDENTITY_DSN`、
  建库 `itsm_init_test_sla_metrics_identity`、步骤 "Verify SLA metrics resource identity
  (QA-0519)"（SKIP=0 且 PASS=3 否则 `::error::`），并把 `TestSLAMetricsIdentity_Postgres`
  加入汇总批次的零 SKIP `-run` 模式。

## 6. 三套统计口径对照矩阵（P1-D 只读设计，未改）

| 口径 | 入口 | 分母 | 分子 | 窗口 | 未绑 SLA | 未违约前取消 | 违约后取消 | 运行中 | 响应/解决 | IsResolved 语义 |
|:--|:--|:--|:--|:--|:--|:--|:--|:--|:--|:--|
| `CalculateSLAMetrics`（tickets/stats → SLA 达标率卡片） | handlers/ticket `GetStats` | 窗口内创建的全部工单（含未绑 SLA/取消） | 已解决且有任意 ticket 域违约 | createdAt 窗口 | 计为 met | 计为 met | 计为 met（已解决才查违约；cancelled 无 resolvedAt 不计） | 计为 met | **混算**（任一违约即 violated，不分响应/解决） | 任意违约记录（含 is_resolved=true 回收的） |
| `GetTicketStats`（SLA Dashboard 概览） | handlers/sla `GetSLAStats` | 全生命周期全部工单 | 有任意违约记录的去重工单（含已回收） | 无窗口 | 计为 met | 计为 met | 计为 met | 计为 met | 混算 | 任意违约（不筛 is_resolved） |
| `GetComplianceReportData`（合规报表） | handlers/sla `GetComplianceReport` | 窗口内创建的全部工单 | 窗口内 violation_time 且 `is_resolved=false` 的违约去重工单 | createdAt + violation_time 双窗口 | 计为 met | 计为 met | 未解决违约才计 | 未解决违约可计 | 混算 | 仅 `is_resolved=false` |

- `recycleResolvedViolations`（暂停恢复时回收已解决违约）：调用点见
  `internal/services/sla_monitor_service.go`（`CheckSLAViolations` 流程内），
  回收后 `GetTicketStats` 仍计 violated、`GetComplianceReportData` 计 met、
  `CalculateSLAMetrics` 仍计 violated → **同一事实三读数分歧（INV-05）**。
- 三套口径均未区分响应/解决 SLA 粒度（INV-06 未满足）。
- 时间窗口边界：`CreatedAtGTE/LTE` 闭区间（两端含），未按租户时区归一（INV-11）。
- 以上口径分歧待产品契约确认后，在 V2.7 统一；本轮不改历史报表口径。

## 7. Golden Dataset 设计（V2.7 用，未实施）

固定 100 资源数据集（同一租户，窗口内创建）：

| 组 | 数量 | 期望分类 |
|:--|--:|:--|
| 正常完成且达标 | 60 | 达标 |
| 正常完成且违约 | 10 | 违约 |
| 违约后取消 | 5 | 违约（真实违约不因取消消失，INV-04） |
| 未违约前取消 | 8 | 排除（INV-03） |
| 未绑定 SLA | 7 | 排除（INV-02） |
| 运行中且未违约 | 10 | 排除（未判定，不默认达标） |
| **合计** | **100** | 达标 60 / 违约 15 / 排除 25 → 合规率 **80%** |

附加独立场景：跨域同 ID（ticket/incident/problem 同 N）、跨租户同 ID、
响应+解决双违约（资源级只计 1）、窗口边界（created_at 恰在 from/to）、
零分母（窗口无资源 → 不得虚构 100%）、查询异常（表不可查 → 报错不降级）。

## 8. 剩余风险与未决

1. **同类缺陷残留**（不属本轮授权范围，建议 V2.7 首个动作）：
   - `dashboard_service.go:158 GetSLAComplianceData`（生产路由 `/api/v1/dashboard/sla-data`）缺 `TicketTypeEQ("ticket")`，且错误路径降级为 0（有 warn 日志，但仍是「假成功」形态）。
   - `analytics_service.go:314 calculateSummary` 缺 `TicketTypeEQ("ticket")`。
   - `sla_monitor_service.go` GetDashboardMetrics 三处（:1686/:1796/:1845）与 GetSLAComplianceByDefinition（:1269）缺 ticket_type。
2. **口径未统一**：三套合规率读数分歧（见 §6），需产品契约决策。
3. **N+1 查询**：`CalculateSLAMetrics` 对每张已解决工单发一条 `Exist` 查询（窗口内 N 张已解决工单 = N 次 SQL）。本轮不重写（遵循 §5 约束）；已记录为独立优化候选（可改为一次 `TicketIDIn(ids...) + TicketTypeEQ + TenantID` 聚合）。
4. **INV-11 时区/边界**：createdAt 窗口为闭区间且未做时区归一，窗口边界行为未在 Golden Dataset 前固定。
5. **前端真实浏览器验收**：本轮 **NOT_RUN**——无可用前端/后端运行实例（现存容器属并行会话 v17-r10/r8，不占用）；已通过 `page.test.tsx`（11/11 通过）覆盖 SLA 卡片渲染契约（合规率、样本/违约、无样本「不适用」、不可用态）。
6. **T09 工单分析页面真实 API 返回值**：单测层面覆盖（stats 契约测试 + 守卫直接断言 `CalculateSLAMetrics` 返回），真实浏览器链路 NOT_RUN。

## 9. 状态

- IMPLEMENTED：✅ `CalculateSLAMetrics` 三元组过滤 + 错误上抛
- TESTED：✅ 真实 PG 3 例 RED→GREEN 零 SKIP；全 `internal/services` 回归 ok；handlers/ticket、handlers/sla、layering ok
- REVIEWED：✅ 反向中和 2 处各自 FAIL + 恢复 3/3 PASS（RESTORED_IDENTICAL）
- MERGED：❌ 未合并
- VERIFIED：❌ CI 未跑（PR 创建后）
- DEPLOYED：❌ 未部署

## 10. QA 编号治理（V2.6.1，2027-01-02）

- **撞号事实**：PR #547 标题「fix(incident): 事件取消终态与 SLA 生命周期同事务收口 (QA-0517)」与
  本 PR 标题「fix(sla): 统计资源身份三元组与错误上抛（QA-0517）」同用 QA-0517。
  核查：`qa-id-registry.json` 中 QA-0517 登记 owner 为 `qa0506-incident-cancel-sla`（#547），
  本会话 `qa0517-sla-metrics-identity` 从未在分配器登记；#547 已合并且其审计文档
  `docs/audits/2027-01-02-qa0517-incident-cancel-sla.md` 已进 main。
- **处置**：保留 QA-0517 归 #547（已合并、不可回改），本缺陷经
  `qa-id-allocator.py allocate` 重新分配唯一编号 **QA-0519**（原 QA-0517 → QA-0519）。
  追溯关系：本缺陷的历史提交 `65a913321`、PR #552 原描述与分支名
  `fix/qa0517-sla-metrics-resource-identity` 仍含旧号 QA-0517，以本节为改号锚点。
- **同批改号位置**：`.github/workflows/pg-integration-guard.yml`（注释 + step 名
  `Verify SLA metrics resource identity (QA-0519)`）、
  `internal/services/sla_metrics_resource_identity_postgres_test.go` 文件头注释、
  `.changes/unreleased/cl-20270102-a69bbd61.yaml` 的 `QA` 字段、
  `scripts/docs-gate/product-surface-baseline.txt` 的 393 行理由、本审计文档标题与正文、
  审计文件 `git mv` 为 `2027-01-02-qa0519-sla-metrics-resource-identity.md`。
- **未改**：main 上 #547 的 `pg-integration-guard.yml` 中 QA-0506 注释/step 名
  （"Run incident cancel SLA settle guards (QA-0506)"）属已合并 PR 的历史残留，
  不在本 PR 范围内擅改，仅登记于缺陷台账待后续治理。
