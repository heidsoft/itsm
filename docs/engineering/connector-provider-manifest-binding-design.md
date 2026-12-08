# 连接器 Provision 的 Provider↔Manifest 权威绑定设计（V4.0 r10）

## 1. 问题与证据

`POST /api/v1/connectors/configs`（`handlers/connector/handler.go:Provision`）构造 `connector.Config` 时：

```go
cfg := connector.Config{
    Name:     req.Name,
    Provider: req.Provider,   // ← 直接信任请求体
    ...
}
for _, manifest := range h.registry.List() {
    if manifest.Name == req.Name {
        cfg.Type = manifest.Type   // ← manifest 只用于取 Type
        break
    }
}
```

而运行侧的口径是：

- `connector/manager.go:Provision` 用 `registry.Get(cfg.Name)` 选 factory（真正决定驱动实现的是 **Name**）；
- 实例键 `instanceKey = fmt.Sprintf("%d/%s/%s", tenantID, name, provider)`（`manager.go:68`）包含 **Provider**；
- `manager.Get(tenantID, name)` / `Send` / `HealthCheck` 只按 **Name** 取实例（`manager.go:125`），命中第一个匹配项；
- `manager.Revoke` / 持久化 `store.Delete` 用 `(tenant, name, provider)` 三元组。

因此 `Provider` 字段被当成实例身份的一部分，却由不可信请求体决定，与 `Name`（唯一注册键、真正的行为来源）脱钩。

### 真实危害

1. **同名多实例 + 随机命中**：对同一 `Name=binding-stub`，先以 `provider=canonical` 配置，再以 `provider=forged` 配置，会产生两个实例键 `1/binding-stub/canonical` 与 `1/binding-stub/forged`。`manager.Get(1, "binding-stub")` 遍历 map 取第一个匹配项（Go map 遍历顺序不保证）→ 消息/健康检查随机命中其中一个。凭据、Settings、回调地址可能来自错误实例。
2. **假卸载 / 实例残留**：`Revoke` 按请求 `?provider=` 拼键；若删除时传的 provider 与配置时不一致，键不匹配 → 内存实例残留但 UI 显示已卸载。`service/marketplace/service.go:651` 已有同类注释记录过这个坑（历史上 provider 写错导致假卸载）。
3. **落库与运行态漂移**：`store.Save(cfg)` 落库也用请求体 provider；服务重启 `bootstrap` 从 DB `LoadAll` rehydrate（`app.go:537`），把漂移的 provider 又灌回运行态，重启后仍是多实例。

### 需求证据

E0（内部产品假设）+ E1（r4/r8 审计报告连续登记的同名多实例随机选中缺口）；非客户确认需求，但属 §5.1「工单状态双重事实来源」同类的**事实来源不唯一**问题，定级 P1（核心配置行为错误，非 P0 数据损坏/越权）。

## 2. 根因

`Name` 是 Registry 的唯一键与行为分派键；`Provider` 只是 manifest 的一个描述字段（如飞书=`feishu`、webhook=`generic`、email=`standard`）。把 `Provider` 作为实例身份的一部分由客户端提供，等于让客户端为同一个 `Name` 声明多个身份，破坏「一个已注册连接器 = 一个实例键」的不变量。

正确口径：**Provider 必须由 manifest 决定（服务端权威），请求体 provider 不得作为事实来源**。这与 `enforceRequiredPermissions`（按 name 取 manifest 声明、`handler.go:88`）和 `marketplace service`（`Provider: connectorName` 由商品名派生，非请求体）的既有口径一致。

## 3. 修复

在 `Provision` 构造 `cfg` 时，用 `registry.GetManifest(req.Name)` 取权威 manifest：

- manifest 命中 → `cfg.Provider = manifest.Provider`（覆盖请求体），`cfg.Type = manifest.Type` 一并从同一 manifest 取，消除原来的第二次 `List()` 遍历；
- manifest 未命中 → 保持原流程交由 `manager.Provision` 以 `not registered` 拒绝（fail-closed，与 bootstrap/handler 共用 `Default()` registry 的事实一致）。

效果：
- 同名配置无论请求体 provider 为何，实例键恒为 `tenant/name/manifest.Provider`，唯一且稳定；
- `Get/Send/HealthCheck` 按 name 命中的就是唯一实例，随机命中消失；
- `Revoke` 用同样权威 provider 落库/删键，假卸载消失；
- 重启 rehydrate 从库读到的也是权威 provider，无漂移。

**零 schema / 零迁移 / 零新权限码 / 零路由 / 零 API 契约变更**：请求体 `provider` 字段保留（兼容现有前端），仅服务端不再信任其值。

### 为什么是覆盖而非「请求体不一致就 409 拒绝」

- 前端 `page.tsx:120` 提交 `provider: values.provider || provisionTarget.provider`，历史浏览器可能缓存旧的/手工填的 provider 值；直接拒绝会让合法用户配不上连接器。
- 服务端权威覆盖对调用方透明、向后兼容，且 security by design（不可信输入不参与身份）。
- 覆盖后请求体 provider 与 manifest 的差异不影响任何行为，无需在 API 契约层暴露冲突。

## 4. 验收

TDD（`handlers/connector/provider_binding_test.go`，4 例）：

1. `TestProvision_BindsProviderToManifestAuthoritative`：请求体伪造 provider → 内存与落库实例键均为 manifest 权威值；
2. `TestProvision_MatchingProviderStillWorks`：请求体 provider 与 manifest 一致 → 行为不变（反向保护）；
3. `TestProvision_EmptyProviderFallsBackToManifest`：provider 留空 → 回落 manifest 权威值（反向保护）；
4. `TestProvision_RepeatedCallsKeepSingleAuthoritativeKey`：同名反复以不同 provider 配置 → 始终一个实例键且为权威值（根除随机命中）。

门禁：全量 `go test -count=1 -p 2 ./...`、`go vet`、CI 版 gofumpt v0.7.0、`internal/layering`、`docs-gate`、两路反向验证（中和权威绑定→核心用例精确红，`cmp` 逐字恢复）。

## 5. 边界与遗留

- manifest 未命中（未知 name）：维持现状由 manager 拒绝，本轮不改 fail 口径；
- 已有漂移存量（库里同名多条、provider 各异）：本修复不迁数据，新配置会收敛到权威键，重启后旧漂移键若不再被配置仍可能残留 → 独立数据清理脚本另案；
- marketplace 安装路径（`service/marketplace/service.go`）已用 `Provider=connectorName` 自洽，不在本次请求体信任面内，不动；
- 本轮零前端改动、分支未部署，未做登录后浏览器 UI 取证，如实记录。
