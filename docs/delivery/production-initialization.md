# 生产数据初始化运行手册

> Status: current

## 发布前提

- 使用 PostgreSQL 17，并已完成可恢复备份和恢复抽检。
- 发布制品、迁移文件和初始化 manifest 来自同一 release version。
- 显式提供生产环境变量文件；不得使用仓库默认凭据。
- `VERSION` 必须是通过全部发布门禁的固定 release tag；禁止使用 `latest`。
- 后端、Worker、init、AI sidecar 与前端必须由同一个 `VERSION` 驱动：Compose 中所有应用镜像都显式使用 `<service>:${VERSION}`，禁止依赖 Compose 自动生成的 `project-service` 或 `latest` 标签。发布前执行 `docker compose --env-file .env.prod -f docker-compose.prod.yml config --images`，确认每个应用镜像均带有同一 release tag。
- Compose 仅提供 HTTP 上游，必须由受信任的企业入口网关终止 TLS，且不得将 80/8090 直接暴露到不受信任网络。
- 普通 Web 容器必须设置 `ITSM_AUTO_MIGRATE=false`、`ITSM_AUTO_SEED=false`。

## 标准发布

1. 停止新变更，记录数据库版本、应用版本和租户模板版本。
2. 校验备份、可用磁盘、数据库 DDL/DML 权限和连接数余量。
3. 运行一次性 `itsm-init` Job。该 Job 是唯一允许启用
   `ITSM_BOOTSTRAP_ONLY=true` 的生产进程。
4. 查看初始化 run 和 component attempt，确认六个组件均为 `succeeded`：
   `identity-rbac`、`itil-core`、`workflow-core`、`sla-core`、`cmdb-core`、
   `extension-core`。
5. 启动 Web 实例。只有 `GET /api/v1/readyz` 返回 200 才允许接入流量。
6. 对 private、saas 或 saas_msp 的目标租户执行开通验证，并保留 run ID。

## 环境文件生成（首次部署必做）

生产 compose 用 `${VAR:?...}` 声明必需变量：**缺任意一个，compose 会在解析阶段
直接退出**，容器一个都起不来。生成流程如下。

```bash
make prod-init          # 生成 .env.prod，自动填入随机密钥
# 手工设置 ADMIN_PASSWORD（系统管理员口令）与 VERSION（固定 release tag）
make prod-service-token # 用发行镜像内的生成器签发 ITSM_BACKEND_TOKEN
make prod-init-check    # 校验核心必需变量齐全，不通过则拒绝部署
```

`make prod-init` 自动生成的随机密钥：

| 变量 | 用途 | 生成方式 |
|:---|:---|:---|
| `DB_PASSWORD` | PostgreSQL 口令 | `openssl rand -hex 32` |
| `REDIS_PASSWORD` | Redis 口令 | `openssl rand -hex 32` |
| `JWT_SECRET` | 会话与 service token 签名密钥 | `openssl rand -hex 32` |
| `CONNECTOR_CONFIG_ENCRYPTION_KEY` | 连接器配置加密密钥（≥16 字符） | `openssl rand -hex 32` |
| `AI_SERVICE_TOKEN` | backend / worker / ai-service 之间的 X-Service-Token | `openssl rand -hex 32` |

必须由人设定的项：

| 变量 | 说明 |
|:---|:---|
| `ADMIN_PASSWORD` | 系统管理员口令。init 容器用它一次性创建管理员账号 |
| `VERSION` | 固定 release tag（如 `v1.6.74`），禁止 `latest` |
| `ITSM_BACKEND_TOKEN` | ai-service 回连 Go 后端的**签名 service JWT** |

`ITSM_BACKEND_TOKEN` 不能填随机串：随机串会被后端 `AuthMiddleware` 以 JWT 解析失败
拒绝，sidecar 回连 401 后**静默降级**为规则分诊，AI 分诊能力静默失效且无报错。
`make prod-service-token` 用发行镜像内的 `./service-token-gen` 签发，底层命令形如：

```bash
docker run --rm --entrypoint ./service-token-gen \
  --env-file .env.prod itsm-backend:<version> \
  -tenant-id 1 -ttl 8760h
```

`--env-file .env.prod` 让生成器直接读到与后端同一份签名密钥，无需手工传递。
`-tenant-id` 必须填 sidecar 被允许访问的固定租户（私有化部署为 `1`），禁止由请求
参数自报租户。轮换时重新签发并覆盖 `.env.prod`，旧 token 到期即失效。

Docker Compose 必须显式传入环境文件：

```bash
docker compose -f docker-compose.prod.yml --env-file .env.prod config
docker compose -f docker-compose.prod.yml --env-file .env.prod up itsm-init
docker compose -f docker-compose.prod.yml --env-file .env.prod up -d
```

## 失败与重试

- 不得手工修改账本为成功。
- 先通过 run ID 定位失败组件和错误；修复根因后使用初始化 CLI 的 `retry`。
- 组件写入和组件内验证在同一事务内执行；失败组件不会提交部分数据。
- lease 未过期时禁止强制接管。executor 崩溃后，等待 lease 到期并确认原进程已停止，
  再由新 executor 重试。
- checksum 不匹配表示发布制品或 manifest 被修改，必须停止发布并重新生成制品。
- 单租户失败只隔离该租户；平台组件失败必须保持全局 Not Ready。

## 回滚与恢复

- 数据库迁移遵循 expand/contract；优先回滚应用镜像，不反向删除运行数据。
- 初始化模板采用 forward-fix。已经被流程实例引用的定义不得物理删除。
- 若结构迁移不可兼容，恢复到发布前备份，在隔离环境验证后再恢复服务。
- 恢复完成后先运行 migration verify，再执行初始化 `verify`；不得直接绕过 readiness。

## 发布证据

归档以下内容：release version、migration 状态与 checksum、初始化 run ID、六组件版本与
checksum、三种部署模式测试结果、R0 零写入结果、备份/恢复演练记录、已知风险与签字人。
