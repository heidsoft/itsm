# 部署、升级与恢复验证基线

> 证据截止：2026-12-09。本文件记录**入口与未执行项**，不把脚本存在写成执行通过。

## 1. 可用入口

| 能力 | 入口 | 关键断言/说明 |
|:---|:---|:---|
| Docker Compose | `docker-compose*.yml`、`scripts/build-images.sh` | Docker 29.6.1 本机可用；本轮未构建镜像 |
| 全新安装门禁 | `scripts/fresh-install-gate.sh` | 空卷跑 `ITSM_BOOTSTRAP_ONLY + AUTO_MIGRATE + AUTO_SEED`；入账数下限、每条迁移非空 checksum、活跃 process_definitions、process_bindings 无悬空 key、基线租户流程绑定 >0 |
| 升级预检 | `scripts/preflight.sh` | r28 已接入发布流程（PR #227 OPEN）；本轮未执行 |
| 发布准备 | `scripts/prepare-release.sh` | 版本一致性检查 |
| 备份 | `scripts/prod-backup.sh`、`scripts/backup.sh` | 未演练 |
| 恢复演练 | `scripts/prod-restore-drill.sh` | 未演练 |
| 数据库迁移 | `itsm-backend/migrations/*.sql`（101 个） | `Schema.Create` 与版本化迁移同在 `AutoMigrate` 分支内；`AUTO_MIGRATE=false` 实例需单独关注新增列 |
| 部署态核验 | `scripts/prod-post-deploy-verify.sh`、`scripts/prod-dead-letter-guard.sh` | 未执行 |
| CI | `.github/workflows/fresh-install-gate.yml`、`ga-gate.yml`、`release.yml` | 19 个 workflow；本轮未读 CI 运行结果|

## 2. 关键风险（升级前必须人工确认）

1. **迁移双路径**：`internal/bootstrap/app.go` 中 `Schema.Create` 先于 `runPostSchemaMigrations`，
   两者都在 `if cfg.Deployment.AutoMigrate` 内；新增列对 `AUTO_MIGRATE=false` 实例不会自动生效。
2. **`main.go` 无子命令**：历史 k8s Job 的 `./main migrate` 实际会启动 Web 服务器且永不结束；
   升级入口必须同时做 `Schema.Create` + 版本化迁移。
3. **并发索引**：大表唯一索引用 `CREATE UNIQUE INDEX CONCURRENTLY`；`_down` 不能用 CONCURRENTLY
   （回滚在事务内，PG 会报 25001）。
4. **基线覆盖**：seeder 须保留租户自定义配置（r8）；升级验证必须证明客户配置未被覆盖。
5. **凭据**：Secret 走引用（如 `secret://`），不得落到 `system_configs`；外部 URL 走统一 SSRF 校验。

## 3. 本轮执行记录

| 项 | 结果 |
|:---|:---|
| Docker 可用性探测 | `docker version --format '{{.Server.Version}}'` → 29.6.1 |
| PostgreSQL 探测 | `pg_isready -h 127.0.0.1 -p 5433` → accepting connections（本机隔离库，非生产） |
| 空卷首装 | **未执行** |
| 升级预检 | **未执行** |
| 备份恢复演练 | **未执行** |

## 4. 交付前必须补齐

- 一次完整空卷首装日志（含 migration checksum 核验）。
- 一次从上一稳定版本升级的预检 + schema 迁移 + 配置保留核验。
- 一次备份→破坏→恢复→业务读写的恢复演练。
- 不可逆迁移风险提示与客户确认记录。
