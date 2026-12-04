# 连接器凭据静态加密 + `pending_config`：迁移与割接计划（待审批）

> 状态：**计划稿，未执行**。本文不包含已落地的迁移文件，也没有对任何数据库做写操作。
> 设计依据见 `connector-credential-at-rest-and-pending-config-design.md`。
> 任何生产写操作必须在文末审批清单全部勾选后进行。

## 0. 只读盘点基线（已执行，仅本地 `itsm_prod`）

命令均为只读查询，连接 `itsm-postgres-prod`（127.0.0.1:5433 / `itsm_prod`）：

| 检查 | 结果 |
| --- | --- |
| PostgreSQL | 17.12 |
| `tenant_installations.status` 类型 | `character varying`，无 check 约束、无 PG enum 类型 |
| `tenant_installations` 状态分布 | `active=1, failed=1, uninstalled=1`（共 3 行） |
| `config->'credentials'` 含键的行 | 0 |
| `connector_configs` 行数 | 0 |
| 已发布连接器商品 | `feishu-connector`, `wecom-connector` |
| 同名 provider 重复绑定 | 无 |

结论：**本地样本没有待加密的存量凭据**；但客户现场可能不同，preflight 必须在每个目标实例
重跑同一组查询，不能把本地结果外推。

需要特别记录的事实：`status` 是 varchar 而非 PG enum，因此 `pending_config` 无需
`ALTER TYPE`；若现场存在额外 check 约束，才需要单列 DDL，且必须单独评审。

## 1. 变更原则

- 不重写现有初始化链路；继续走 `cmd/initialize` / `pkg/seeder` / `internal/initialization`。
- 不批量删除历史安装记录；`uninstalled` 保留审计痕迹。
- 不重建生产库；先备份、再小步变更、每步可验证。
- 保持 Go + Ent + PostgreSQL；Ent 代码生成只做增量，不绕过项目既有 codegen 流程。
- 每个阶段都有测试；生产数据变更只在人工批准的时间窗内执行。

## 2. 阶段总览

| 阶段 | 内容 | DB 写 | 可回滚 | 门禁 |
| --- | --- | --- | --- | --- |
| P0 | 审批、备份、冻结配置变更 | 无 | — | 审批清单全绿 |
| P1 | 兼容代码：必填键声明、状态判定、双写密文 | 仅业务双写 | 是 | 单测 + 集成测试全绿 |
| P2 | Preflight 复核 + dry-run backfill | 无 | — | 0 明文泄露到日志 |
| P3 | 正式 backfill（幂等） | 写 `connector_configs`，保留明文 | 是（代码回退） | 账本/校验通过 |
| P4 | 读路径切到密文，保留明文回退 | 无 | 是 | 重启恢复验证 |
| P5 | 清除 `config.credentials` 明文 | 写 JSONB | 需备份恢复 | 明文计数为 0 |
| P6 | 观察期与收尾 | 无 | — | 监控无异常 |

P3 与 P4 之间必须至少跑一次完整服务重启验证；P5 是不可逆点，单独审批。

## 3. P0：审批与备份

1. 记录变更窗口与回滚负责人；冻结连接器配置/安装操作。
2. 对目标库做一致性备份（含 `tenant_installations`、`connector_configs`、
   `schema_migrations`），并验证可恢复。备份本身含明文凭据，按密级存储与限时销毁。
3. 验证所有实例 `CONNECTOR_CONFIG_ENCRYPTION_KEY` 已设置且一致；生产缺失时
   `internal/bootstrap/app.go:521-527` 会 fatal，禁止用开发 fallback 跑生产。
4. 审批清单见第 8 节。

## 4. P1：兼容代码（无 DDL）

实施项与顺序：

1. `connector.Manifest` 增加 `RequiredCredentialKeys []string`，为 feishu（`app_id`,
   `app_secret`）与 wecom（`corp_id`, `corp_secret`）等内置 provider 声明；不改 DTO、
   不新增权限系统。
2. `ent/schema/tenant_installation.go` 的 `status` 增加 `pending_config`，走项目既有
   codegen 流程重生成 `ent/`（只提交本次涉及文件，不把并行 WIP 洗进生成物）。
3. `service/marketplace`：抽 `ConnectorConfigStore` 接口（Save/Delete/Load），
   `provisionConnector` 成功后双写密文；落库失败则 `Revoke` 并阻断安装状态变更。
   `activateInstallation` / `UpdateInstallationConfig` 在必填凭据缺失时写
   `pending_config`，不调用 provider `Init`，不写误导性 `error_message`。
4. `handlers/marketplace/dto.go`：补 `missing_credentials`（仅键名），
   credentials 视图优先解密自 Connector Instance 再按现有片段脱敏。
5. 前端 `installations/page.tsx`：`statusConfig` 增加 `pending_config`（琥珀色「待配置」），
   筛选器增加同名选项；按钮语义从「重试」改为「配置」。

测试（先写、反向验证后再合）：

- 缺凭据 → `pending_config` 且不调用 `Init`；凭据齐备的真失败 → `failed`。
- store.Save 失败 → 运行态 Revoke、安装表状态/配置不变。
- 重启后从 `connector_configs` 密文恢复到 `connector.Manager`。
- 跨租户 `tenant_id` 谓词、DTO 只暴露键名、审计不记录明文。
- 既有 `page.test.tsx` 与 marketplace/middleware Go 测试保持绿。

## 5. P2：Preflight 与 dry-run（只读）

每个目标实例执行（只读，输出不含凭据值）：

```sql
-- 状态与凭据面
SELECT status, count(*) FROM tenant_installations GROUP BY status ORDER BY 1;
SELECT count(*) FROM tenant_installations WHERE config ? 'credentials';
SELECT DISTINCT k FROM tenant_installations ti,
  jsonb_object_keys(coalesce(ti.config->'credentials','{}'::jsonb)) k;

-- Connector Instance 唯一键冲突面
SELECT name, provider, count(*) FROM connector_configs
GROUP BY name, provider HAVING count(*) > 1;

-- 本地样本中已发布商品可作为映射期望
SELECT name, type, status FROM marketplace_items WHERE type='connector';

-- 现场若存在 check 约束，必须在此发现
SELECT conname, pg_get_constraintdef(oid) FROM pg_constraint
WHERE conrelid='tenant_installations'::regclass AND contype='c';
```

再跑 backfill 的 dry-run：只输出「将处理 N 行 / 跳过 M 行 / 冲突 K 行」与键名，
**禁止打印凭据值、密文或完整 config**。

通过条件：无重复绑定冲突、加密密钥可用、每个待处理行都能映射到已注册 provider。

## 6. P3/P4/P5：数据变更

### P3 正式 backfill（Go 任务，非 SQL 迁移）

`migration.FilesystemMigrations` 只执行 SQL；`middleware/encryption.go` 的 AES-GCM v1 密文
（version + salt + nonce + ciphertext）无法用等价 SQL 生成。因此 backfill 必须是显式的
Go 任务，通过环境开关触发（例如 `ITSM_CONNECTOR_CREDENTIAL_BACKFILL=1`，另设 `dry_run`），
不得隐藏在普通启动路径里。

伪流程（实施时再写代码）：

```text
for each tenant_installation where type=connector and config->'credentials' 非空:
    解析 credentials（只取已知 canonical 键）
    若 connector_configs 已存在同名 (tenant,name,provider)：
        解密现存密文并比对；一致则跳过，不一致则 fail-closed 并终止整批
    否则 store.Save(密文)  // 与 handler 同一个加密入口
    记录处理结果与哈希到运行日志（仅摘要，不含值）
```

幂等：重复执行不产生第二行、不重复加密、不覆盖用户后来通过控制台保存的新凭据。
失败：整批 fail-closed，已写行可安全重跑；不允许「部分成功」被记账为完成。

### P4 读路径切换

后端优先从 `connector_configs` 解密并 provision；明文 `config.credentials` 仅作为
回退与回滚材料，不再作为写入源。执行一次完整服务重启，断言所有 `active` 连接器
仍可从密文恢复；`pending_config` 行不参与恢复。

### P5 清除明文（不可逆点）

仅在 P4 验证通过且备份保留期满足要求后执行，按租户小批量：

```sql
UPDATE tenant_installations
SET config = config - 'credentials', last_updated_at = now()
WHERE id IN (...) AND config ? 'credentials';
```

执行前后各跑一次明文计数；必须为「前 N / 后 0」。保留 `settings` 与非凭据字段。
此步之后旧版本代码无法读取凭据，回滚只能走备份恢复或显式反向解密任务，需单独审批。

## 7. 验证与监控

- 测试：`go test ./service/marketplace/... ./handlers/marketplace/... ./connector/... ./migration/...`
  与前端 `installations/page.test.tsx`、type-check、lint。
- 安装链路：全新安装（fresh install）→ 安装未配置连接器 → 显示「待配置」→ 填凭据 → active →
  重启 → 仍 active；已有库升级 → 状态分布不漂移。
- 安全：API 响应、审计日志、应用日志、备份清单中都不出现凭据明文；`encoding_aes_key`
  继续匹配现有脱敏白名单。
- 监控：backfill 行数/`pending_config` 数量/provision 失败数/解密失败数，变更窗内逐小时核对。

## 8. 审批清单（未勾选前禁止实施）

- [ ] 架构：批准方案 A，`connector_configs` 为 Connector Instance 唯一凭据事实源。
- [ ] 安全：批准密钥管理、备份密级、日志脱敏范围与 P5 明文清除窗口。
- [ ] DBA/运维：批准备份、变更窗口、回滚负责人、按租户小批量 P5 策略。
- [ ] 产品：批准 `pending_config` 文案与状态迁移，确认存量 `failed` 如何重分类。
- [ ] 变更委员会：批准 P5 不可逆点与「失败即整批停止」策略。

## 9. 本轮未做（诚实边界）

本文只包含只读盘点与设计/计划文档。未写 Ent Schema、未重生成 `ent/`、未新增
`migrations/*.sql`、未写 backfill 代码、未执行任何生产写操作、未跑迁移。
实施、测试与割接结果必须在后续轮次按实际执行情况另行记录，不得预填为通过。
