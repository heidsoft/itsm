# 事件创建元数据持久化修复设计（V4.0 r49）

## 1. 问题证据

2026-12-11 prod 滚动更新后的 r48 闭环实测记录了一条待办观察：
`CreateIncidentRequest` 有 `Metadata` 字段，handler 也透传了 `Metadata: req.Metadata`，
但 `POST /api/v1/incidents` 创建后 `metadata` 未落库，而 PUT 更新却能落库。

在最新 main（`74dd2080b` 真源）复核确认：

- `handlers/incident/handler.go:Create` 构造领域对象时写入
  `Metadata / Source / Subcategory / ImpactAnalysis / IsAutomated`；
- `handlers/incident/service.go:Create` 为把「事件创建 + command outbox」放进同一事务，
  复刻了一份 `tx.Incident.Create()` 建库语句，**该语句只覆盖标题/编号/优先级/影响度等 14 个字段，
  漏掉了上述 5 个已透传字段**；
- 对照两条正确路径均带 `SetMetadata`：
  - `handlers/incident/repository_impl.go:Create`（PUT 更新、以及非 outbox 创建路径走这里）；
  - `internal/services/incident_service.go:createIncident`（告警/邮件等自动化建单路径）。

根因属于**复刻式建库语句的字段漂移**：同一实体有两条写入实现，新增字段只补进了其中一条。

## 2. 业务影响

- `metadata` 是执行证据载体：告警来源（`alertId`/`cloudProvider`）、CI 关联、跟进工单
  （`ticketId`）都放在这里；r48 的业务恢复确认依赖 `metadata.ticketId` / `alertId`。
  创建时丢失意味着证据链从源头断裂，且接口返回 200 无任何报错。
- 同一份请求数据「创建丢、更新留」，行为不一致，无法据接口回显判断是否落库。
- `source` 丢失后被 schema 默认 `manual` 覆盖，监控自动接入的事件在创建那一刻被误标为手动。

## 3. 修复方案（最小安全修复）

文件：`itsm-backend/handlers/incident/service.go` 的 `Create`。

1. 把链式建库语句改为可变 `create := tx.Incident.Create()...`，补齐透传：
   - `SetSubcategory(i.Subcategory)`、`SetIsAutomated(i.IsAutomated)`：无条件写（Optional / 有默认值，零值即期望值）；
   - `SetSource(i.Source)`：**仅当非空**，空串时保留 schema 默认 `manual`；
   - `SetImpactAnalysis(...)` / `SetMetadata(...)`：**仅当非 nil**，保留 Optional 语义，不臆造空对象。
2. 创建响应对象 `created` 的这些字段一律取自 `createdEnt`（落库后的实体），与库一致；
   延续 `TestCreateIncidentPersistsImpactFields` 已确立的「回显必须与库一致」契约。

**边界**：零 schema / 迁移 / 权限码 / 路由 / DTO / swagger 注解 / 前端改动；
API 响应字段集合不变（原本就声明了这些字段，只是值为空）。
自动化建单路径本就有 `SetMetadata`，本次使两条路径行为对齐。

## 4. 验证

- **TDD 红前置**：`TestCreateIncidentPersistsRequestMetadata` 在修复前断言
  `metadata != nil` 失败（实测 `Expected value not to be nil`），证明缺陷真实可复现。
- **反向验证**：中和 `SetMetadata`（注释掉写入）后同一断言精确变红并报出目标信息，
  `cp` + `cmp` 逐字恢复后复绿；证明测试确实守护该行为，而非假绿。
- **反保护**：未传 `metadata` 时不臆造（保持 NULL）；未传 `source` 时沿用 `manual` 默认。
- 全量 `go test ./...`、全仓 gofumpt v0.7.0、go vet、静态门禁 8/8、gate-at-head 见本轮报告。

## 5. 回滚点

单 commit 回滚即可恢复原建库语句；无数据库 schema 变更，无需数据迁移或回滚脚本。
回滚后影响：手动创建事件的 metadata/source/subcategory/impact_analysis/is_automated 再次静默丢失。
