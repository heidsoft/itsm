# BPMN 流程导出/克隆缺省版本口径修复设计（V4.0 r9）

## 1. 问题与证据

`handlers/bpmn/workflow.go` 的 `ExportProcessDefinition` 与 `CloneProcessDefinition`
在 `version` 查询参数缺省时硬编码 `"1.0.0"`：

```go
version := ctx.Query("version")
if version == "" {
    version = "1.0.0"
}
```

而前端两个调用点都不传 version：

- `workflow-api.ts:1627 exportProcessDefinition(key)` —— URL 无 `?version=`；
- `admin/workflows/page.tsx:251 cloneProcessDefinition(key, ...)` —— 同样不传。

`process_definitions.version` 是**版本寻址键**，且同一 `(tenant_id, key)` 下可有多个 semver 版本
（唯一索引 `(tenant_id, key, version)`）。当一个流程发布过两次（1.0.0 → 1.1.0）后：

- 导出：`GetProcessDefinition(key, "1.0.0")` 取到的是旧定义，或当 1.0.0 已被清理时直接 404
  「获取流程定义失败」；
- 克隆：以 1.0.0 为蓝本复制，用户以为克隆的是当前流程；且由于当前 `CloneProcessDefinition`
  只复制 `Key/Name/Description/Category/BPMNXML`，克隆结果丢失审批/SLA/变量配置
  （此项为独立遗留，见 §5），发布后可能无人可批。

这是 §5.1「核心业务流程无法完成」级的 P1：用户点击「导出」/「克隆」，功能直接不可用或给出错误结果。

证据链：`docs/audits/workflow-code-review-2026-12-06.md` §3.2 首次登记；
本轮回代码核实 `origin.main@a15175f6f` 上两处硬编码仍在，且所有活跃分支均未认领 export/clone
的版本逻辑（`workflow.go` 的并行改动集中在分页/审计，与本轮零重叠）。

## 2. 根因

版本号在本模块曾经历「int 主版本号 vs 原始字符串」的口径断裂（PR #204 / W-V1 已修复，`ParseVersionNumber`
已退役）。`GetProcessDefinition` handler 已按新口径实现缺省取最新：

```go
if version != "" {
    definition, err = svc.GetProcessDefinition(ctx, key, version)
} else {
    definition, err = svc.GetLatestProcessDefinition(ctx, key)
}
```

但 Export/Clone 在 W-V1 修复时漏改，仍保留硬编码 `1.0.0`。属于同族版本口径迁移的遗漏面。

## 3. 修复（最小安全）

Export 与 Clone 均对齐 `GetProcessDefinition` 的缺省口径：

- `version != ""` → `GetProcessDefinition(ctx, key, version)`（显式版本精确寻址，语义不变）；
- `version == ""` → `GetLatestProcessDefinition(ctx, key)`（按 `is_latest=true` + tenant 取当前版本）。

`GetLatestProcessDefinition` 是 `dto.ProcessDefinitionCatalog` 既有方法，`WorkflowEngine.ProcessDefinitionService()`
已暴露，无需新增接口方法。零 schema / 迁移 / 权限码 / 路由 / API 契约 / 前端改动。
不改变显式 version 的行为，不改变鉴权、租户隔离与错误语义（仍 `NotFoundWithErr`）。

## 4. 测试与反向验证

新增 `export_clone_latest_version_test.go`，用真实 ent SQLite engine + 真实路由注册，
构造同一 key 下两个真实版本（1.0.0 `IsLatest=false`、1.1.0 `IsLatest=true`，name 与 BPMN 注释串可区分）：

1. `TestExportProcessDefinition_DefaultUsesLatest` —— 缺省导出必须返回 1.1.0（旧代码返回 1.0.0，精确红）；
2. `TestExportProcessDefinition_ExplicitVersionStillHonored` —— 显式 `?version=1.0.0` 仍取旧版本（反向保护，
   防「一律取最新」的假修复）；
3. `TestCloneProcessDefinition_DefaultUsesLatest` —— 缺省克隆以 1.1.0 为蓝本，返回值与数据库落库双重断言
   （旧代码克隆 1.0.0，精确红）。

TDD 红前置：用例 1、3 在旧代码上红，用例 2 绿（证明能区分两条路径）。
反向验证：把两处缺省改回硬编码 `1.0.0`（中和修复）→ 用例 1、3 精确红、用例 2 仍绿；
`cp` 备份 + `cmp` 逐字恢复一致。

单版本夹具对缺省版本错误是盲的（`Number("1.0.0")||1` 在只有一版时恰好等于 1，测试假绿），
因此夹具强制建两个真实 semver 版本。

## 5. 遗留（本轮不处理）

- 克隆只复制 `Key/Name/Description/Category/BPMNXML`，不复制 `ProcessVariables/ApprovalConfig/SLAConfig`——
  克隆出的审批流可能无审批配置、发布后无人可批。这涉及「复制哪些字段/是否在响应里说明复制范围」的产品决策，
  需独立任务签字后处理。
- 前端 `exportProcessDefinition` 声明返回 `string`，后端实际返回 `{workflow, exportTime, exportVersion}` 对象——
  类型契约不一致，当前无调用方消费返回值，属潜伏缺陷，另轮修正。

## 6. 交付边界

本轮零部署、未打 tag。回滚点 = revert 本提交（仅 1 个生产文件 + 1 个测试文件 + CHANGELOG + 本文档），
无 schema/迁移副作用。
