# 连接器凭据静态加密与 `pending_config` 状态语义（设计稿，待审批）

> 状态：**仅设计，未实施**。本文不修改 Ent Schema、不重生成 Ent 代码、不新增迁移文件、
> 不执行任何生产数据变更。实施须先通过本文末尾的人工审批清单。

## 1. 问题与证据链

### 1.1 凭据在应用市场侧仍是明文

| 环节 | 证据 | 结论 |
| --- | --- | --- |
| Schema 注释 | `itsm-backend/ent/schema/tenant_installation.go`：`field.JSON("config", ...).Comment("租户的组件配置信息，敏感字段加密存储")` | 契约声称加密 |
| 实际写入 | `itsm-backend/service/marketplace/service.go:506`：`SetConfig(config)`；`config` 来自 `UpdateInstallationConfig` 的请求体 | JSONB 中 `credentials.*` 为明文 |
| 读取与回填 | `service/marketplace/service.go:472-473` 只做键名归一 + 掩码还原；`handlers/marketplace/dto.go` 出站脱敏 | 脱敏只发生在 API 出口，库内仍是明文 |
| 对比实现 | `connector/persistent_store.go:37-44` 用 `middleware.EncryptionService.Encrypt` 写 `connector_config.encrypted_credentials`（实际表名 `connector_configs`）；`ent/schema/connector_config.go:12` 明示「Credentials are stored only as authenticated ciphertext」 | 平台已有可用的加密存储，市场侧绕开了它 |

用户操作 → 「我的应用」保存配置 → `PUT /marketplace/installations/:itemId/config` →
`UpdateInstallationConfig` → `tenant_installations.config` JSONB 明文 → 出站掩码 →
界面显示「已保存」。数据库备份、只读副本、日志采样中的凭据不受 API 掩码保护。

### 1.2 缺凭据被归类为「运行失败」

- `tenant_installation.status` 枚举仅有 `installing / active / disabled / failed / uninstalled`
  （`ent/schema/tenant_installation.go`）。
- `service/marketplace/service.go:302-320`：`provisionRuntime` 失败一律 `SetStatus(failed)`；
  `UpdateInstallationConfig` 失败时只写 `error_message`，状态保持 installing/failed。
- `connector/builtin/wecom/connector.go:56-59`：`corp_id`/`corp_secret` 为空时 `Init` 直接报错；
  feishu 同理（`app_id`/`app_secret`）。这个错误是「还没填」，不是「运行故障」。
- 前端 `itsm-frontend/src/app/(main)/installations/page.tsx:73-99`：`failed` 直接渲染成红色
  「运行失败」，筛选器也没有「待配置」选项。

结果：安装后未配置 → 红色失败；用户补全凭据后又被 `UpdateInstallationConfig` 改成 active，
中间没有可表达的「已安装、等凭据」状态。健康状态、启用状态与安装状态被压在一个枚举里。

### 1.3 重启后运行实例丢失

`service/marketplace/service.go:586-625` 的 `provisionConnector` 只调用
`connector.Manager.Provision`，而 `connector/manager.go:72-110` 只写内存 map。
持久化写入在 `handlers/connector/handler.go:254`，由 `connectorHandler.SetPersistentStore`
注入（`internal/bootstrap/app.go:521-540`），市场路径完全绕过。
因此凭据既明文躺在安装表里，重启后又不会从加密的 `connector_config` 恢复。

## 2. 目标模型

将 Tasks B/C 的逻辑对象映射到现有代码，不新增业务表：

| 逻辑对象 | 现有载体 | 本轮职责 |
| --- | --- | --- |
| Tenant Installation | `tenant_installations` | 安装/版本/启停/状态；**不再持有凭据明文** |
| Connector Instance | `connector_config` | 租户 + provider 维度的凭据与设置；凭据只存 AES-GCM 密文 |
| Provider 注册 | `connector.Registry` / `Manifest` | 唯一声明必填凭据键与能力 |
| Runtime | `connector.Manager` | 只读 Connector Instance 恢复实例 |

不变量：

1. 任一时刻，凭据明文只存在于进程内存与 API 请求的短暂生命周期；库中只有密文。
2. `tenant_installations.status` 表达**安装生命周期**；`connector_config.enabled` 表达**启用**；
   `HealthStatus` 表达**运行健康**。「待配置」不是失败。
3. 市场路径与连接器管理路径共用同一个持久化入口，重启后可恢复。
4. 任何跨租户访问都必须带 `tenant_id` 谓词；RLS 不得作为唯一防线。

## 3. 方案比较

### 方案 A（推荐）：凭据收敛到既有 `connector_config`

- `UpdateInstallationConfig` / `activateInstallation` 在 `Manager.Provision` 成功后，通过注入的
  `ConnectorConfigStore` 接口写 `connector_config`（密文）；失败时 `Revoke` 刚建的实例，
  不写安装表状态，避免内存/DB 分裂。
- `tenant_installation.config` 只留非敏感 `settings` 与 `connector_instance` 引用
  （`tenant_id/name/provider`），旧 `credentials` 在最终阶段清除。
- `Bootstrap` 已有的 `connectorStore.LoadAll` → `Manager.Provision` 恢复链路天然生效。
- 出站 DTO 对连接器从 Connector Instance 解密后按现有规则掩码，补 `missing_credentials` 列表；
  前端字段继续由 provider 契约生成，不接受前端自报必填项。

优点：复用已审计的加密/掩码/恢复链路；同时修复 1.3；不新增列、不新增 Ent 字段。
代价：两张表需要双写一致性；必须定义「安装卸载 → Connector Instance 删除」的边界，
并防止同名 provider 被多个商品重复绑定（需在实施前盘点）。

### 方案 B：在 `tenant_installations` 新增 `credentials_encrypted`

- 新增 `field.Text("credentials_encrypted").Optional()` + 密钥版本字段，marketplace.Service
  注入加密服务；安装表仍是单一事实源。
- 仍需一个 Go backfill 把存量明文搬到新列；重启恢复要在 bootstrap 增加市场侧加载循环。

优点：单表生命周期，卸载无需跨表清理。代价：与 `connector_config` 形成第二套密文存储，
与 Task C「Connector Instance 是独立对象」的模型冲突；需要 Ent 代码生成和列迁移。

### 方案 C：整份 `config` JSONB 加密

否决。`settings` 等非敏感字段参与筛选/诊断，整列加密会让查询与排障失效，且改动面最大。

**推荐 A**。它把「静态加密」和「重启恢复」合并为同一条写入路径，且不引入第二套密码设施。

## 4. `pending_config` 语义

| 状态 | 含义 | 进入条件 | 前端呈现 |
| --- | --- | --- | --- |
| `installing` | 安装流程进行中，尚未得到终态 | 创建安装记录，provision 未返回 | 蓝色「安装中」 |
| `pending_config` | 已安装、未启用；缺必填凭据，等待用户配置 | 连接器商品 + 必填凭据缺失/为空 | 琥珀色「待配置」，主操作是「配置」 |
| `active` | 已启用，最近一次 provision 成功 | 凭据齐备且运行态创建成功 | 绿色「运行中」 |
| `disabled` | 用户主动停用 | 显式 disable | 灰色「已禁用」 |
| `failed` | 凭据齐备但真失败（初始化/健康/升级/依赖） | provision 在凭据完整时报错 | 红色「运行失败」 |
| `uninstalled` | 已卸载，保留审计痕迹 | 显式卸载 | 灰色「已卸载」 |

判定顺序必须是：先看必填凭据 → 缺则 `pending_config`，**不调用 `Init`**；
仅凭据齐备时把 `Init`/provision 错误归为 `failed`。否则缺凭据仍会打外部 token 接口，
产生无意义的网络调用与误导性 `error_message`。

必填凭据键来源优先级：

1. `connector.Manifest.RequiredCredentialKeys`（新增字段，纯代码、无 DB 变更；为 feishu/wecom
   等内置 provider 显式声明）；
2. 兼容回退：商品 `config_schema` 中 `required` 且位于 `credentials` 容器下的键；
3. 两者都没有时不自行猜测，维持现有行为并记录 warn。

`missing_credentials` 只返回键名，绝不返回值或掩码值。

## 5. 兼容性

- API：状态码新增 `pending_config` 字符串，属于向后兼容的枚举扩展；旧前端会落到
  `statusConfig.installing` 兜底，不会崩。新增 `missing_credentials` 可选字段。
- 数据库：实测 `itsm_prod`（PostgreSQL 17.12）的 `tenant_installations.status` 是
  `character varying`，**没有 check 约束也没有 PG enum 类型**（`information_schema` 与
  `pg_constraint` 只读查询确认）。因此 `pending_config` **不需要 DDL**：只需在 Ent Schema
  增加枚举值并重生成代码以拿到常量与校验。方案 A 下同样不新增列。
  若客户现场存在自建 check 约束，必须在 preflight 中逐实例核对，不能假定与本地一致。
- 配置键：继续沿用本轮已落地的 `config_keys.go` snake_case 归一，且**先归一、再还原掩码**。
- 加密：`middleware/encryption.go` 的 v1 密文格式（version/salt/nonce/ciphertext）与 legacy
  回退保持不变；`CONNECTOR_CONFIG_ENCRYPTION_KEY` 已在生产强制校验，缺失时启动失败。
- 密钥轮换：本文不解决；列为独立风险，需 KMS/版本化密钥方案另案审批。

## 6. 回归锁（实施时必须先写）

| 用例 | 锁什么 |
| --- | --- |
| `TestInstallWithoutCredentialsIsPendingConfig` | 缺凭据不 provision、不写 error_message、状态为 pending_config |
| `TestConfigCompletePromotesToActive` | 补全凭据后密文落 connector_config、状态 active |
| `TestProvisionFailsWithCompleteCredentialsIsFailed` | 真故障仍归 failed，不能被误判为待配置 |
| `TestCredentialStoreSaveFailureRollsBackRuntime` | 落库失败时 Revoke 实例、安装表不动 |
| `TestMissingCredentialsOnlyExposesKeys` | DTO 只返回键名，不含明文/掩码值 |
| `TestTenantIsolationOfConnectorInstance` | 跨租户查询/更新均不命中 |
| `TestRestartRestoresMarketplaceConnector` | 重启后从密文恢复到 Manager |
| `TestBackfillIdempotentAndDryRun` | 重复执行不重复写、dry-run 不改库、不打印明文 |
| `TestPostgresEnumAndBackfillShape` | 真实 PG：枚举值可用、明文清零、账本幂等 |

反向验证要求：注入「把 pending_config 当 failed」和「跳过 store.Save」两个缺陷后，
上表对应用例必须精确变红；否则视为假绿。

## 7. 人工审批清单（未获得，禁止进入实施）

- [ ] 架构审批：采用方案 A，确认 `connector_config` 为 Connector Instance 唯一事实源。
- [ ] 安全审批：凭据加密密钥管理、日志/审计脱敏范围、备份中密文的可接受性。
- [ ] DBA/运维审批：见 `connector-credential-at-rest-migration-plan.md` 的变更窗口与备份策略。
- [ ] 产品审批：`pending_config` 文案与状态迁移图，以及旧 `failed` 存量数据如何重分类。

未获批前的允许动作：只读盘点、测试夹具内的 PoC、补充本文证据。
禁止动作：写 Ent Schema、重生成 `ent/`、新增 `migrations/*.sql`、运行 backfill、改生产数据。
