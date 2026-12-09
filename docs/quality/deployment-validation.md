# 部署、升级与恢复验证基线

> 证据截止：2026-12-09。本文件记录**入口与未执行项**，不把脚本存在写成执行通过。

## 1. 可用入口

| 能力 | 入口 | 关键断言/说明 |
|:---|:---|:---|
| Docker Compose | `docker-compose*.yml`、`scripts/build-images.sh` | Docker 29.6.1 本机可用；本轮未构建镜像 |
| 全新安装门禁 | `scripts/fresh-install-gate.sh` | 空卷跑 `ITSM_BOOTSTRAP_ONLY + AUTO_MIGRATE + AUTO_SEED`；入账数下限、每条迁移非空 checksum、活跃 process_definitions、process_bindings 无悬空 key、基线租户流程绑定 >0；r31 起追加身份/RBAC/服务目录基线下限断言 |
| 升级预检 | `scripts/preflight.sh` | r28 已接入发布流程（PR #227 已合并 `7f7de01da`）；本轮未执行 |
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

## 3. 本轮执行记录（r31 / 2026-12-09，隔离 worktree `fix/v4-r31-fresh-install-gate`）

| 项 | 结果 |
|:---|:---|
| Docker 可用性探测 | `docker info` → 29.6.1；compose 5.2.0 |
| 空卷首装（镜像从源码构建） | **PASS**，`GATE_RUN_ID=r31fresh1 scripts/fresh-install-gate.sh`；itsm-init EXIT=0；迁移 98 条（空 checksum 0）、活跃流程定义 21、活跃流程绑定 10（悬空 0）、运营性索引/序列 4/4、重复索引 0 对 |
| 空卷首装基线实测（保留栈查询） | 平台租户 `code=default` 1 个；admin 1（role=`super_admin`，active=true）；super_admin 角色 1；roles 20 / permissions 173 / menus 101 / role_permissions 745 / departments 14 / teams 10 / service_catalogs 22 / service_catalog_items 16 |
| 增强后门禁复验 | **PASS** ×2（`r31verify1`、`r31final`，复用已构建镜像）；新增断言的保守下限取自上述实测 |
| 判别性验证 | 在一次性门禁库注入回归（admin `active=false`、删光基线 menus）后，同一 SQL 探针分别返回 `admin=0` / `menus=0`，两条新断言都会 FAIL；探针库随即 `down -v` 销毁，未触碰任何生产数据 |
| 升级预检 | **未执行**（`scripts/preflight.sh` 依赖 prod compose 与 `.env.prod`） |
| 备份恢复演练 | **未执行**（无可用客户备份） |

证据文件：`reports/fresh-install-gate/2026-12-09-run-r31fresh1/itsm-init.log`（含逐组件 seed 日志与 `exited with code 0`）。

## 4. 交付前必须补齐

- ~~一次完整空卷首装日志（含 migration checksum 核验）。~~（r31 已补齐）
- 一次从上一稳定版本升级的预检 + schema 迁移 + 配置保留核验。
- 一次备份→破坏→恢复→业务读写的恢复演练。
- 不可逆迁移风险提示与客户确认记录。
- 首装后「默认账号立即改密」的浏览器级验证（当前只证明凭据强度校验在 seed 阶段生效）。
