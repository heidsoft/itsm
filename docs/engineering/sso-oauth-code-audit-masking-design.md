# SSO OAuth 授权码审计脱敏（V4.0 第 13 轮）

## 1. 问题与定级

定级：P1（安全 / 审计脱敏）。不涉及权限绕过、租户边界、状态机或数据结构。

`POST /api/v1/auth/sso/bind|unbind` 的账号自助端点在 2026-12-08（commit `3f2ce6ca1`）刚补上
`AuditMiddleware`——此前这些端点零审计，"谁在什么时间把哪个 IdP 身份挂到哪个账号"事后无法回答。
补审计的同轮，`router/sso_audit_test.go` 明确登记了一个刻意不修的残余风险：

> OAuth 授权码字段 `code` 在 `audit_logs.request_body` 里是明文。

`SSOBindRequest.Code`（`dto/sso_dto.go`）是一次性授权码，回调后即被 IdP 作废，但"持有
`audit:read` 权限即可读到绑定尝试的授权码"仍违反凭据不落明文日志的安全基线。

## 2. 根因

审计中间件 `middleware/audit.go` 在写库前对请求正文统一调用 `MaskSensitiveFields(body)`。
该函数的脱敏判定 `IsSensitiveFieldKey` 是一套键名归一化 + 后缀/精确名单：

- 命中 `password/token/secret/apikey/...` 后缀与若干精确键（含个人隐私字段）即脱敏；
- **刻意不含 `code`**——全仓大量 DTO 用 `code` 表示业务编码（`tenantCode`、`providerCode`、
  `countryCode`、`responseCode`、`SSOBrief.Code` 等），一律掩码会把审计正文里最关键的定位线索抹掉。

于是键名恰好叫 `code` 的 OAuth 授权码，与业务编码共用同一个键名，通用名单无法区分：
"盲目把 `code` 加进名单"会误伤所有业务端点（本轮反向验证 2 实证三个业务端点的 code 被抹成
`***`），"不加"则授权码明文入库。缺的不是键名名单，而是**端点上下文**。

## 3. 修复设计

### 3.1 单一真源：按端点上下文叠加敏感键

`middleware/mask.go` 把脱敏实现收拢为 `maskFields(body, extraExact)`：

- `extraExact` 是"本次请求额外视为敏感的精确键名（已归一化）"；
- 通用名单恒定生效；`extraExact` 只由端点上下文注入；
- `MaskSensitiveFields(body) = maskFields(body, nil)` 保持原行为与全部既有调用方不变。

新增 `MaskSensitiveFieldsForAudit(body, path)`：当 `path` 命中 OAuth 端点集合时，
以 `oauthCodeExtraKeys = {"code": true}` 调用 `maskFields`；否则等价于 `MaskSensitiveFields`。

### 3.2 端点集合：完整路径精确匹配

```go
var oauthCodeEndpoints = map[string]bool{
    "/api/v1/auth/sso/bind":     true,
    "/api/v1/auth/sso/unbind":   true,
    "/api/v1/auth/sso/callback": true,
}
```

用完整路径精确匹配（而非前缀/子串）：新增 SSO 端点必须显式登记，避免一个泛化前缀把
`/api/v1/auth/sso/providers`（其 body 的 `code` 是提供方编码）等业务端点一起误伤。

### 3.3 接线

`middleware/audit.go` 的写库点（原 `:273`）由 `MaskSensitiveFields(requestBody)` 改为
`MaskSensitiveFieldsForAudit(requestBody, path)`，`path` 即同函数已取的 `c.Request.URL.Path`
（不含 query）。这是审计正文脱敏的唯一入口，改一处即覆盖所有审计行。

### 3.4 刻意边界

- **只脱敏 `code`，不脱敏 `state`**：`state` 同为一次性 CSRF 值，但当前缺陷登记与审计契约只针对
  `code`；不扩大范围以免超出本轮证据边界，留作独立评估。
- **callback 端点登记但当前不挂审计**：`/auth/sso/callback` 在 public 组（会话建立前，只有限流），
  本就不产生审计行；登记它使端点集合语义完整，未来若挂审计自动生效。
- **零 schema / 迁移 / 权限码 / 路由 / API 契约 / 前端改动**：纯服务端脱敏逻辑。

## 4. 验证

### 4.1 TDD 红前置与转绿

先在 HTTP 集成层加断言（复用真实 `SetupRoutes` + 真实 ent 审计表），在未改生产代码时跑出红：
两条端点正文均含 `forged-code` 明文、且不含 `"code":"***"`。实现修复后两组测试转绿。

### 4.2 回归覆盖

- HTTP 层（`router/sso_audit_test.go`）：bind/unbind 各留且只留 1 行审计；正文不含授权码明文、
  含 `"code":"***"`、保留 `corp-oidc` 非敏感字段；断言"恰好 1 行"防重复挂载。
- 纯函数层（`middleware/mask_test.go`）：
  - SSO 三端点脱敏 code 且保留其它字段、输出仍是合法 JSON；
  - 反向保护：`/api/v1/tenants`、`/api/v1/auth/sso/providers`、`/api/v1/changes` 的 code 原样保留；
  - 键名大小写（`Code`/`CODE`）与 JSON `\u` 转义变体同样脱敏，且幂等；
  - SSO 端点上通用 password/token 脱敏不被削弱。

### 4.3 两路反向验证（证明非空转、不可退化）

| 反向注入 | 预期变红 | 预期仍绿 |
|---|---|---|
| `oauthCodeEndpoints[path]` 判断恒 false（修复未生效） | SSO 端点 code 脱敏用例 | 业务端点 code 保留用例 |
| 把 `code` 加入 `sensitiveKeySuffixes`（全局掩码的错误修法） | 业务端点 code 保留用例 | SSO 端点脱敏用例 |

两路均以 `cp` 备份 + 精确改串注入，验证后 `cmp` 逐字恢复。

## 5. 复用判据

1. **共用键名的敏感值按端点上下文区分，不是加进全局名单**：识别信号是"同一键名在 A 端点是凭据、
   在 B 端点是业务编码"，此时名单法必然两难，正解是把上下文（这里是 path）作为脱敏入参。
2. **端点集合用完整路径精确匹配**：任何 `strings.Contains`/前缀匹配都会把一个业务端点
   （如 `sso/providers`）拖进脱敏范围，反向验证 2 就是这条边界的哨兵。
3. **脱敏入口收敛到单一函数**：审计正文只有一处写库前脱敏调用，改一处即全覆盖；
   不要在每个 handler 各自脱敏——那会漏掉中间件统一落库的路径。
4. **更新"已知残余风险"登记**：修复后同步改写上一轮 CHANGELOG 里"未修"的说明，
   否则文档与代码矛盾，被 commit 前的 CHANGELOG 矛盾检测判红。
