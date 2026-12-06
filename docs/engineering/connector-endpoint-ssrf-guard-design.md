# 连接器端点 SSRF / 凭据外带守卫设计（V4.0 r4）

## 1. 问题与证据

带凭据的官方连接器（飞书 / 企业微信 / 钉钉）在换取 access_token 时，把**明文密钥**发往配置的 `base_url`：

- 企业微信 `wecom/client.go:63`：`.../cgi-bin/gettoken?corpid=%s&corpsecret=%s`
- 钉钉 `dingtalk/client.go:73`：`.../gettoken?appkey=%s&appsecret=%s`
- 飞书 `feishu/client.go`：`refreshTenantToken` 把 `app_secret` 放进请求体

而 `base_url` 来源是 `connector.Config.Settings["base_url"]`，由 `POST /api/v1/connectors/configs`（`connector:write`）写入，经 Manager 唯一入口 `Init(ctx, cfg)`（`connector/manager.go:82`）落地，无任何校验。触发面：

- `GET /api/v1/connectors/health` 仅需 **`connector:read`**（`router/connector_routes.go:19`），逐实例调用 `HealthCheck` → `Token()`。

危害链：持有低权限 `connector:read` 的主体一旦能影响配置（或管理员被诱导配置恶意 base_url），服务端就会向攻击者可控主机发送明文 `corp_secret` / `app_secret` / `appkey`，同时该主机可以是云元数据 `169.254.169.254` 或内网地址，构成 SSRF。这是「凭据外带 + 内网探测」双 P0。

## 2. 根因

配置入口 `Init` 把外部可控的端点当可信值直接使用，缺少「谁可以成为凭据接收方」的边界约束。对比同仓 `builtin/email` 已有 `validateConfiguredHost` + `isPublicMailIP`（拒绝私网/回环/CGNAT/文档段），证明项目已认可「Init 层 fail-closed 校验端点」这一模式，但三个 IM 连接器与共享层没有对应能力。

## 3. 修复（最小安全修复）

在 `connector` 包新增共享单一真源 `ValidateEndpointURL(raw string, allowedHosts ...string) error`（`connector/endpoint_guard.go`）：

1. 空值放行（表示使用 `NewClient` 内硬编码的官方默认域名）。
2. scheme 仅 http/https；拒绝 userinfo（防 `user@evil` 混淆）；必须有 host。
3. `allowedHosts` 命中即信任官方域名并直接放行（不做 DNS 解析，避免无外网 CI 误伤合法官方地址）。
4. 无白名单时：IP 字面量必须为公网单播（复用 email 同口径：拒绝回环/私网/链路本地/云元数据/CGNAT/文档/保留/组播/未指定）；域名解析后任一 IP 非公网即拒绝。

三个连接器 `Init` 在构造 client 前接线，白名单为其官方域名：

| 连接器 | 允许 host |
|---|---|
| 飞书 | `open.feishu.cn`、`open.larksuite.com` |
| 企业微信 | `qyapi.weixin.qq.com` |
| 钉钉 | `oapi.dingtalk.com`、`eco.taobao.com`（旧版 top 网关） |

错误统一包装 `connector.ErrUnsafeEndpoint`，可用 `errors.Is` 识别，fail-closed（Init 失败 → Manager 不装配实例 → 不发送任何凭据）。

零 schema / 零迁移 / 零权限码 / 零路由 / 零 API 契约变更；前端无需适配（未暴露 base_url 录入）。

## 4. 范围边界（诚实记录）

- **webhook 出站（`builtin/webhook`）**：其定位是「把事件推送到任意端点」，用 HMAC 签名但**不发送 HMAC 密钥本身**，且现有幂等测试经 `Init` 传 `httptest.URL`（127.0.0.1）。若对其套用公网白名单会破坏合法内网投递与既有测试。其 SSRF 面（可 POST 内网）为 P2，本轮未改，登记为后续独立任务（需产品决策：是否允许内网目标 / 是否加目标白名单配置）。
- **连接期 DNS rebinding**：Init 期校验是快照，域名可能在连接时被重解析到内网。带凭据连接器以官方域名白名单为主防线（攻击者无法控制官方域名解析），风险已收敛；通用出站的 rebinding 防护需连接期 `DialContext` 校验，属后续增强。
- 存量已配置恶意 base_url 的实例：重启/重新 Provision 时经 `Init` 会被拒绝并 fail-closed；DB 中的旧配置需管理员清理（不在本轮数据迁移范围）。

## 5. 测试与反向验证

- 纯函数 `connector/endpoint_guard_test.go`：空值、scheme、userinfo、恶意 IP 字面量（回环/私网/169.254/CGNAT/TEST-NET/IPv6 保留）、公网放行、域名解析（公网/私网/混合/失败）、白名单命中与拒绝。DNS 解析用可注入 `resolveEndpointHost` stub 做确定性断言，不依赖外网。
- 三连接器 `endpoint_guard_test.go`：`Init` 拒绝各自恶意 base_url（含 `errors.Is(ErrUnsafeEndpoint)`）、接受官方域名与空默认值。
- **TDD 红前置**：未接线时恶意用例全红（`An error is expected but got nil`）。
- **反向验证**：中和共享守卫（非空端点恒放行）后，三连接器恶意用例全部精确变红、合法用例仍绿；`cp` 备份 + `cmp` 逐字恢复一致。
