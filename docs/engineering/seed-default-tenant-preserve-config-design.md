# 设计：默认租户初始化重放不得覆盖运维自定义配置（V4.0 r8）

- 状态：已实现，待评审（PR 分支）
- 优先级：P1（客户配置丢失 / 基线治理）
- 需求证据：仓库治理约束 §13「禁止初始化脚本无条件覆盖客户配置」「管理员自定义配置保护」；
  `MATRIX_CURRENT_STATE.md` §13 初始化与数据基线治理；V4.0 r4/r5 设计文档登记的遗留 P1c。

## 1. 问题与证据

### 1.1 现象

`itsm-backend/pkg/seeder/seeder.go` 的 `seedDefaultTenant` 在 `code=default` 租户已存在时，
无条件执行：

```go
existing.Update().
    SetName(rootName).
    SetDomain(rootDomain).
    SetStatus("active").
    SetType(tenant.Type(rootType)).
    SetBillingEnabled(true).
    SetUpdatedAt(time.Now()).
    Save(ctx)
```

### 1.2 真实调用链

`seedDefaultTenant` 在每次启动/组件初始化重放时都会被调用，共两条路径：

- `Seeder.SeedAll`（`seeder.go:768`）—— 全场 seed 的入口；
- 生产组件初始化的 `identity-rbac` apply（`initialization_adapter.go:89`）——
  `installsPlatformTenant()` 为真时执行，进入 checksum 账本与 verify 流程。

「服务重启」「重复初始化」「组件重放」都是 §13 明确要求验证的场景。

### 1.3 运维可改性取证

`dto.UpdateTenantRequest`（`dto/tenant_dto.go:27-44`）明确允许客户端修改：
`Name` / `Domain` / `Type` / `Status` / `BillingEnabled` / `Currency` / `ServiceTier` 等字段；
`internal/services/tenant_service.go:UpdateTenant` 逐字段写入。
`PUT /api/v1/tenants/:id` 是运维修改平台租户配置的真实入口。

### 1.4 后果

运维把平台租户的域名改为企业自有域名、调整租户类型、关闭计费后，
下一次进程启动或组件初始化重放会把 `name/domain/type/billingEnabled` 静默改回基线值，
造成：

- 自定义域名丢失（影响租户识别、SSO 绑定等依赖 domain 的逻辑）；
- 租户类型被重置（MSP 场景把 `msp_provider` 改回 `internal`，影响 MSP 相关授权/隔离）；
- 计费开关被重新打开（财务口径错误）；
- 无任何错误日志，运维无从察觉配置已被重置。

这正是 §13 禁止的「初始化脚本无条件覆盖客户配置」。

## 2. 根因

seed 函数把「确保租户存在」与「把租户配置对齐到部署模式基线」两件事混在一起：
创建分支需要写完整基线（正确），但已存在分支沿用了同一组 `Set*`，
没有区分「基线托管字段」与「管理员自定义字段」。

## 3. 修复

### 3.1 决策

已存在分支只做 status 自愈与 `updatedAt`，移除其余字段的覆盖：

```go
updated, updateErr := existing.Update().
    SetStatus("active").
    SetUpdatedAt(time.Now()).
    Save(ctx)
```

逐字段决策与理由：

| 字段 | 已存在分支行为 | 理由 |
|---|---|---|
| `name` | 不覆盖 | 运维可改（`UpdateTenantRequest.Name`），属管理员自定义配置 |
| `domain` | 不覆盖 | 运维可改，自定义域名是真实的交付配置 |
| `type` | 不覆盖 | 运维可改；MSP 场景下被重置会破坏授权/隔离口径 |
| `billingEnabled` | 不覆盖 | 运维可改，财务口径不能被静默重置 |
| `status` | 保持 `active` | 系统默认租户不允许锁定（`handler.blockIfLockingSystemTenant`），自愈语义，非覆盖客户配置 |
| `updatedAt` | 更新 | 记录本次 seed 重放确实到过 |

### 3.2 为什么不采用「仅当仍是基线默认值才更新」

该方案支持「部署模式切换时自动对齐 name/type」，但：

1. 仓库无任何代码/测试/文档表明「运行时切换 deployment mode 并期望 default 租户字段随之更新」
   是受支持场景；基线值断言（`seeder_test.go:99/131`）只发生在全新初始化。
2. 判断「是否等于基线默认值」需要把当前部署模式下的 rootName/rootType 与历史所有模式的
   基线值做集合比较，引入额外复杂度与漂移面，违背「最小安全修复」。
3. default 租户的 `name/domain/type/billingEnabled` 一旦落库应由运维掌管；
   部署形态变更属于变更管理范畴，不应由每次启动的 seed 隐式完成。

因此选择语义更清晰的「已存在即保护，仅 status 自愈」。

### 3.3 兼容性

- 零 schema / 零迁移 / 零权限码 / 零路由 / 零 API 契约 / 零前端改动。
- 全新数据库初始化行为完全不变（创建分支未改）。
- 不触碰 `internal/services`，不影响 C.6.4 shared_services_go_files 棘轮计数。
- 不新增生产文件，L.1 生产文件数棘轮不升；L.3 依赖仍 0。

## 4. 测试与验证

新增 `seed_default_tenant_preserve_test.go`：

- `TestSeedDefaultTenantPreservesOperatorConfig`：先在旧代码上红（name/domain/type/
  billingEnabled 被覆盖），修复后绿；覆盖返回值与数据库真实落库值双重断言；
- `TestSeedDefaultTenantStillSeedsBaselineOnFreshDB`：反向保护，全新初始化仍写入完整基线
  （saas_msp 模式的 name/type/currency/serviceTier），防止「整个跳过写入」的假修复。

反向验证：把 4 个 `Set*` 加回（中和修复）→ 目标用例精确变红、反向保护用例仍绿；
`cp` 备份 + `cmp` 逐字恢复一致。

## 5. 遗留 / 不在本轮范围

- 部署模式切换时的基线对齐：如需支持，应作为独立变更管理场景设计与产品签字，
  不在「每次启动 seed」里隐式完成。
- status 自愈保持现有语义；系统租户锁定的 API 保护在 `handlers/tenant` 层，本轮未改。
