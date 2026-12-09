# SLA 无样本合规率诚实展示设计（V4.0 r17）

## 1. 问题与证据

规范 §5.5 明确要求「避免将没有样本的数据展示为 0% 达成率」「所有报表指标必须明确计算公式、统计周期、数据范围和数据来源」。

实测代码（`handlers/sla/service.go: GetSLAStats`）：当租户没有任何工单、也没有任何 SLA 违规记录时，`complianceRate` 保持 `0.0` 返回；`dto.SLAStatsResponse` 没有任何字段区分「无样本」与「有样本但 0% 合规」。前端 `sla-monitor/page.tsx` 把 `overallComplianceRate` 直接渲染为「总体合规率 0.0%」。

后果：一个全新租户/新接入的租户，打开 SLA 监控页会看到「总体合规率 0.0%」——被读成「全员不合规」，而真实情况是「还没有可统计的样本」。这是用 0 伪装成达成率，属于规范明令禁止的假统计。

## 2. 根因

合规率是一个二元语义被压进单个 float64 的典型案例：

- `0.0` 既可能是「10 张工单全不达标」（真实 0% 合规，必须展示），
- 也可能是「0 张工单、0 条违规」（无样本，必须展示「暂无数据」）。

`GetSLAStats` 已有注释说明「两者都为 0 则诚实返回 0（暂无数据）」，但「诚实」只发生在后端注释里——契约层没有把这个语义传给前端，前端无法区分，只能把它当成数字渲染。

## 3. 修复

### 3.1 后端（API 契约新增可选字段，非破坏性）

- `dto.SLAStatsResponse` 新增 `HasData bool json:"hasData"`：
  - `true`：`totalTickets > 0`（工单样本）或 `totalViolations > 0`（历史违规处理率样本）。
  - `false`：二者皆为 0，合规率无样本。
- `GetSLAStats` 设置 `HasData`；`OverallComplianceRate` 的值与计算口径**完全不变**（保持 `0.0` 作为占位以兼容旧客户端），仅新增 `hasData` 供新客户端区分语义。

### 3.2 前端

- `SLAApi.getSLAStats()` 返回类型新增 `hasData: boolean`。
- 页面 state 与 `serviceSummary` 携带 `hasData`。
- 「总体合规率」Statistic：
  - `hasData=true`：`value={complianceRate}`、`precision=1`、`suffix="%"`（含真实 0%）。
  - `hasData=false`：标题改为「总体合规率（暂无数据）」，`value="—"`，不渲染 precision/suffix，杜绝拼出误导性的 `0.0%`。

### 3.3 附带前置修复（同一页面、同一数据可信度主题）

审计中发现该页面 `fetchStats` 首行 `if (listLoading) return`，而 `listLoading` 初值为 `true`（为隐藏首帧假统计卡），`useEffect(() => fetchStats(), [])` 的首次调用被该守卫直接挡掉，导致页面数据永不加载、统计卡被 `!listLoading` 永久隐藏。移除该守卫；防重复交给刷新按钮的 `loading` 态与 `useEffect` 空依赖。这是 hasData 信号能在前端展示的必要前提。

## 4. 兼容性

- 零 schema / 迁移 / 权限码 / 路由 / 前端路由。
- API 契约仅新增字段 `hasData`，对旧客户端完全向后兼容（旧客户端忽略未知字段）。
- Swagger 三件套重生成。

## 5. 验证

### 5.1 后端 TDD

`handlers/sla/stats_contract_test.go::TestGetSLAStats_HasDataSignal` 四例：

1. 完全无样本 → `HasData=false`、`complianceRate=0`。
2. 有工单样本 → `HasData=true`、`complianceRate=95`。
3. 仅历史违规无工单 → `HasData=true`、`complianceRate=80`（违规处理率）。
4. 有工单样本但全不达标 → `HasData=true`、`complianceRate=0`（真实 0% 不能被吞掉）。

红前置：旧 service 未设置 `HasData`，用例 2/3/4 精确红在 `Should be true`。

### 5.2 前端 TDD

`src/app/(main)/sla-monitor/__tests__/page.hasdata.test.tsx` 四例：

1. 首次 mount 即触发 `getSLAStats`（锁定 loading 守卫修复）。
2. `hasData=false` → 标题含「暂无数据」、值「—」、无 `0.0`。
3. `hasData=true, rate=95` → 显示 `95.0%`。
4. `hasData=true, rate=0` → 仍显示 `0.0%`（真 0% 不吞）。

红前置：用例 1 旧代码 `getSLAStats` 调用 0 次；用例 2 旧代码显示 `0.0%`。

### 5.3 反向验证

- 后端：中和 `hasData` 判定为恒 false → 用例 2/3/4 精确红；`cmp` 逐字恢复。
- 前端展示：恢复无条件显示数字 → 用例 2 精确红、其余绿；`cmp` 逐字恢复。
- 前端首拉：恢复 `if (listLoading) return` → 用例 1 及后续全部红；`cmp` 逐字恢复。

## 6. 边界与遗留

- 本轮只改「总体合规率」卡片。仪表盘 KPI 卡、工单分析页等其他合规率展示点来自不同数据源（`/dashboard/overview`、`/tickets/analytics`），不在本轮范围；其无样本处理由各自组件负责。
- `GetComplianceReport`（区间报表）已返回 `totalTickets`，调用方可自行判断样本量，本轮不动其契约。
