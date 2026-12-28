# ITSM 本地开发命令最佳实践

> Status: current

## 一、本地开发

### 1.1 克隆后首次启动

在仓库根目录运行以下命令。Docker Compose 会构建镜像、启动 PostgreSQL 和 Redis，并通过一次性容器 `itsm-init` 迁移数据库、初始化产品模板。

```bash
make dev-start-docker
make dev-health
```

无需预先创建 `.env`。没有 Make 时可执行 `docker compose -f docker-compose.dev.yml up -d --build --wait --wait-timeout 420`。登录页返回 HTML 且经前端转发的 `/api/v1/readyz` 返回 `ready: true` 后才算就绪。首次构建需要下载依赖，失败时先检查构建输出。

### 1.2 日常启停

```bash
make dev-start-docker     # 构建并启动，保留开发数据
make dev-status           # 包含已退出的初始化容器
make dev-logs             # 持续查看日志，Ctrl-C 退出
docker compose -f docker-compose.dev.yml logs --tail=100 itsm-init itsm-backend
make dev-stop             # 停止开发容器，保留卷
```

如需直接调试源码，使用 `make dev-start-local` 启动数据库、缓存和初始化容器，成功后运行 `make dev-run-api`。该命令自动读取开发容器的数据库及缓存端口，设置 `ITSM_LOCAL_ONLY=true` 将 API 限制在 127.0.0.1。另开终端[启动 Next.js](../README.md#本机热更新开发)。开发环境与生产环境应使用不同的 Compose 项目名和宿主端口，启停时使用同一项目名与同一配置文件。

### 1.3 开发环境默认地址

| 服务 | 地址 |
|------|------|
| 前端 | http://localhost:3000 |
| 后端 API | http://localhost:8090 |
| Swagger 文档 | http://localhost:8090/swagger/index.html |
| 本地开发登录账号 | admin / `dev12345678!`（禁止用于生产） |
| PostgreSQL | localhost:55432 (itsm_user/dev123) |
| Redis | localhost:6379 |
| MinIO 控制台（可选 `storage`） | http://localhost:9001 (minioadmin/minioadmin123) |

---

## 二、测试环境（Testing）

### 2.1 重置开发环境（清除数据）

```bash
make dev-clean             # 停止并删除所有容器 + 数据卷（⚠️ 会清除 DB 数据）
```

### 2.2 数据库初始化

`itsm-init` 负责迁移和模板初始化。要验证空库安装可执行 `make fresh-install-gate`。本机安装了 Go 时，可用 `make dev-seed-demo` 向开发数据库写入演示业务记录。

### 2.3 后端测试

```bash
cd itsm-backend

# 运行所有测试
go test ./...

# 运行指定包测试
go test ./internal/service/... -v

# 运行测试并生成覆盖率报告
go test ./... -coverprofile=coverage.out
go tool cover -html=coverage.out -o coverage.html

# 运行基准测试
go test ./internal/service/... -bench=. -benchmem

# 运行竞态检测
go test -race ./...
```

### 2.4 前端测试

```bash
cd itsm-frontend

# 运行测试
npm test

# 运行测试并生成覆盖率
npm test -- --coverage

# 类型检查
npm run type-check

# Lint 检查（自动修复）
npm run lint

# Lint 检查（仅检查不修复）
npm run lint:check

# 单元测试（无覆盖率）
npm run test:unit

# 集成测试
npm run test:integration

# E2E 测试（需要环境运行）
npm run test:e2e

# 角色权限 E2E
npm run test:e2e:roles

# 业务流程 E2E
npm run test:e2e:flows

# 冒烟测试
npm run test:smoke
```

### 2.5 e2e 一次性隔离栈

写业务数据的 e2e（建用户、建工单、权限夹具）不得对着常驻栈跑。本机实测的污染路径是：
`next.config.ts` 与 `src/app/api/[...path]/route.ts` 的代理 upstream 默认值是
`http://localhost:8090`，而 `127.0.0.1:8090` 属于生产容器（`DB_NAME=itsm_prod`）——
浏览器只打环回 `:3000` 依然会把 `POST /api/v1/users` 代理进生产库。所以隔离靠的不只是端口，
而是**跑前自动证明**。

```bash
# 起栈：新 compose project + 唯一容器名 + 独占端口（127.0.0.1:18090 / :3001），
# 空卷首装（migrate+seed），随后用 canary 写路径证明代理确实落在本栈数据库上。
scripts/e2e-isolated-stack.sh up                      # 构建 + 起栈 + canary 证明
eval "$(scripts/e2e-isolated-stack.sh up --print-env)" # 同时把 5 个测试环境变量注入当前 shell（含 E2E_RUN_ID）
scripts/e2e-isolated-stack.sh status                   # 容器状态与 proof 摘要
scripts/e2e-isolated-stack.sh down                     # 拆栈（含本栈卷）并删除 proof
```

`status`/`down` 必须知道操作哪一次运行：只有 `up` 可以省略 `E2E_RUN_ID`（默认取当前 PID）。
在同一条 shell 里 `eval` 过 `up --print-env` 就自带该变量；换了 shell 要显式
`E2E_RUN_ID=<运行号> scripts/e2e-isolated-stack.sh down`，否则脚本会拒绝执行——
按 PID 猜出来的 project 不存在，`compose down` 返回 0、按 label 复核也「无残留」，
于是日志声称已拆栈，而真实栈和含口令的 proof 文件都还在（2026-10-20 实测）。

`up` 成功后在 `$TMPDIR/itsm-e2e-proofs/`（0700）写出三个 0600 文件：`<project>.json` 是
proof，`<project>.env` 是可直接 source 的环境变量，`<project>.password` 是本栈 admin 口令
（不传 `E2E_ADMIN_PASSWORD` 时随机生成，仓库里不出现可用口令）。Playwright 侧
`tests/e2e/harness.ts` 的 `isolatedBaseURL()` 会硬校验：`ITSM_E2E_ISOLATED_STACK=1`、
显式 `PLAYWRIGHT_BASE_URL` 在环回白名单内、proof 未过期、proof 记录的地址与目标逐字符一致、
且 proof 里的代理 upstream 不是环回地址。任一条不满足就拒绝发请求，跑不绿也不是「在生产上跑绿」。
八条分支的离线回归见 `itsm-frontend/tests/e2e/isolated-stack-guard.spec.ts`（不需要真实栈）。

可调变量：`E2E_RUN_ID`（运行号，默认 PID，决定 project/容器名/镜像 tag）、
`E2E_ADMIN_PASSWORD`、`E2E_SKIP_BUILD=1`（复用已构建镜像提速）、`E2E_PROOF_DIR`、
`E2E_UP_TIMEOUT`（默认 420s，含 Next 冷编译；本机 `/login` 首条请求实测 150s）。
`E2E_FRONTEND_URL` 和 `E2E_BACKEND_URL` 支持带不同端口的环回 HTTP 地址。脚本将这两个端口用于 Compose 发布、浏览器允许来源及 WebSocket 地址。
覆盖层是 `docker-compose.e2e.yml`（叠加在 `docker-compose.dev.yml` 上），
只服务于验证，不改变 dev compose 的业务装配。

### 2.6 工程契约检查

```bash
make check-contracts        # 校验 API 路径、部署配置、Docker 配置一致性
make verify-scripts         # 验证构建/启动脚本语法
make fresh-install-gate     # 空卷首装门禁：postgres+redis+itsm-init 全新安装，断言迁移入账/流程模板已部署/流程绑定零悬空
                            # GATE_BUILD=0 复用镜像；GATE_KEEP=1 失败后保留现场；负向自检见 scripts/fixtures/fresh-gate-negative.override.yml
```

### 2.7 功能冒烟测试

```bash
# Shell 版冒烟测试（健康检查 + 登录 + 核心API + 数据库连接）
./scripts/smoke-test.sh

# 自定义测试参数
# 仅用于本地开发 seed 数据；生产烟测应使用临时测试 actor/secret 注入
ITSM_BACKEND_URL=http://localhost:8090 ITSM_ADMIN_USER=admin ITSM_ADMIN_PASS='dev12345678!' ./scripts/smoke-test.sh
```

---

## 三、生产环境（Production）

### 3.1 初始化配置

```bash
make prod-init              # 生成 .env.prod（自动填充随机密钥）
# 等价于：./scripts/deploy-prod.sh init

# ⚠️ 必须检查以下配置：
#   - CORS_ALLOWED_ORIGINS（改为实际域名）
#   - LLM_PROVIDER / OPENAI_API_KEY
#   - 域名 / SSL 证书路径
```

### 3.2 完整部署（5 阶段流水线）

```bash
make prod-deploy            # validate → backup → build → deploy → verify
# 等价于：./scripts/deploy-prod.sh deploy

# 预览部署计划（不实际执行）
./scripts/deploy-prod.sh deploy --dry-run

# 使用已有镜像部署（跳过构建和备份，快速启动）
make prod-start
# 等价于：./scripts/deploy-prod.sh deploy --skip-build --skip-backup

# 显示完整构建输出
./scripts/deploy-prod.sh deploy --verbose
```

### 3.3 生产运维

```bash
# 状态 / 健康
make prod-status            # 查看服务状态 + 部署信息
make prod-health            # 健康检查（HTTP 端点 + 容器状态）

# 日志
make prod-logs              # 查看所有日志
./scripts/deploy-prod.sh logs itsm-backend   # 查看指定服务

# 停止 / 重启
make prod-stop              # 停止所有生产服务
make prod-restart           # 重启生产环境

# 回滚
make prod-rollback          # 回滚到上一个部署版本

# 备份
make prod-backup            # 手动备份数据库（自动保留最近 5 份）
```

### 3.4 生产环境注意事项

- **端口隔离**：生产 PG 映射到 `127.0.0.1:5433`、Redis 映射到 `127.0.0.1:6380`（不暴露公网）
- **必须先跑 `ent migrate`**：新增 schema 字段后，镜像上线前必须执行迁移（否则 `column does not exist` 500 错误）
- **生产必须显式传 `--env-file .env.prod`**：`deploy-prod.sh` 已自动处理，直接用 docker compose 时需手动传
- **部署锁**：`deploy-prod.sh` 自带部署锁，防止并发部署
- **自动回滚**：部署失败时自动回滚到上一版本

---

## 四、Docker Compose 原生命令（不通过脚本）

> 当脚本不满足需求时，可直接使用 docker compose 原生命令。

### 4.1 开发环境

```bash
# 启动核心开发服务
docker compose -f docker-compose.dev.yml up -d

# 仅启动基础设施（PG + Redis + MinIO）
docker compose -f docker-compose.dev.yml up -d postgres redis minio

# 重新构建并启动后端
docker compose -f docker-compose.dev.yml up -d --build itsm-backend

# 查看日志
docker compose -f docker-compose.dev.yml logs -f itsm-backend

# 进入容器
docker exec -it itsm-backend-dev sh

# 停止（保留数据）
docker compose -f docker-compose.dev.yml down

# 停止并删除数据卷（⚠️ 清除所有数据）
docker compose -f docker-compose.dev.yml down -v
```

### 4.2 可选 Profile

```bash
# 启动 Ollama（本地 LLM）
docker compose -f docker-compose.dev.yml --profile ai up -d ollama

# 启动监控（Prometheus + Grafana）
docker compose -f docker-compose.dev.yml --profile monitoring up -d
```

### 4.3 生产环境

```bash
# 启动生产环境
docker compose --env-file .env.prod -f docker-compose.prod.yml up -d

# 停止
docker compose --env-file .env.prod -f docker-compose.prod.yml down

# 重新构建
docker compose --env-file .env.prod -f docker-compose.prod.yml build --build-arg BUILDKIT_INLINE_CACHE=1
```

---

## 五、镜像构建与发布

```bash
# 构建所有镜像（指定版本和仓库）
VERSION=v1.0.0 REGISTRY=registry.example.com make build-images

# 仅构建后端镜像
VERSION=v1.0.0 make build-backend

# 仅构建前端镜像
VERSION=v1.0.0 make build-frontend

# 创建发布包
VERSION=v1.0.0 make release
```

---

## 六、Docker 维护与清理

### 6.1 日常清理（安全）

```bash
# 查看磁盘使用情况
docker system df

# 清理已停止的容器（安全）
docker container prune -f

# 清理悬空镜像（dangling，安全）
docker image prune -f

# 清理未使用的网络（安全）
docker network prune -f

# 清理构建缓存（⚠️ 下次 build 会变慢）
docker builder prune -f
```

### 6.2 深度清理（⚠️ 谨慎）

```bash
# 清理所有未被使用的资源（镜像、容器、网络，不含数据卷）
docker system prune -f

# 包含数据卷（⚠️ 会删除未挂载的 named volume，可能包含数据）
docker system prune -a --volumes -f

# 清理所有构建缓存（含正在引用的）
docker builder prune --all -f
```

### 6.3 定期维护建议

```bash
# 推荐每月执行一次的安全清理脚本
docker container prune -f && \
docker image prune -f && \
docker network prune -f && \
docker builder prune -f && \
docker system df
```

### 6.4 数据卷管理（⚠️ 高危操作）

```bash
# 查看所有数据卷
docker volume ls

# 查看悬空数据卷（未被任何容器引用）
docker volume ls -f "dangling=true"

# ⚠️ 删除数据卷前务必确认：
#   - itsm_postgres_prod_data / itsm_redis_prod_data = 生产数据，绝对不能删
#   - itsm_postgres_dev_data / itsm_redis_dev_data = 开发数据，可重建
#   - 匿名 volume（hash 命名）= 通常是构建残留，可安全删除

# 备份生产数据库
docker exec itsm-postgres-prod pg_dump -U itsm -d itsm_prod | gzip > backups/itsm_prod_$(date +%Y%m%d).sql.gz
```

---

## 七、常用排查命令

### 7.1 孤儿网络清理

用错配置停服务后，会产生孤儿网络（compose 文件不定义它，`down` 不清理）：

```bash
# 查看 itsm 相关网络
docker network ls --filter "name=itsm"

# 检查网络是否有容器在用（0 表示无引用，可安全删除）
docker network inspect <网络名> --format '{{len .Containers}} containers attached'

# 删除孤儿网络
docker network rm itsm_itsm-dev-network    # dev 网络
docker network rm itsm_itsm-network       # 基础 compose 网络
docker network rm itsm_itsm-prod-network  # prod 网络
```

### 7.2 常用排查命令

```bash
# 查看容器资源使用
docker stats --no-stream

# 查看容器日志（最近 100 行）
docker logs --tail 100 -f itsm-backend-dev

# 进入数据库
docker exec -it itsm-postgres-dev psql -U itsm_user -d itsm

# 进入 Redis
docker exec -it itsm-redis-dev redis-cli

# 查看后端健康
curl -s http://localhost:8090/api/v1/health | jq

# 查看后端路由列表
curl -s http://localhost:8090/swagger/doc.json | jq '.paths | keys'

# 检查端口占用
lsof -nP -iTCP:8090 -sTCP:LISTEN
lsof -nP -iTCP:3000 -sTCP:LISTEN
```

---

## 八、命令速查表

| 场景 | 命令 |
|------|------|
| 首次初始化 | `make dev-start-docker` |
| 日常启动（本地模式） | `make dev-start-local && make dev-run-api` |
| 日常启动（Docker 模式） | `make dev-start-docker` |
| 快速重启（不构建） | `./scripts/deploy-dev.sh up --docker --no-build` |
| 停止 | `make dev-stop` |
| 查看日志 | `make dev-logs` |
| 查看状态 | `make dev-status` |
| 健康检查 | `make dev-health` |
| 重置环境（删数据） | `make dev-clean` |
| 契约检查 | `make check-contracts` |
| 生产初始化 | `make prod-init` |
| 生产部署 | `make prod-deploy` |
| 生产预览 | `./scripts/deploy-prod.sh deploy --dry-run` |
| 生产回滚 | `make prod-rollback` |
| 生产备份 | `make prod-backup` |
| 生产日志 | `make prod-logs` |
| Docker 清理 | `docker system prune -f` |
| 深度清理 | `docker system prune -a --volumes -f` |

---

## 九、实用技巧

### 9.1 快速重启单个服务

```bash
# Docker 模式下重启后端（保留其他服务）
docker compose -f docker-compose.dev.yml restart itsm-backend

# Docker 模式下重建并重启前端
docker compose -f docker-compose.dev.yml up -d --build itsm-frontend
```

### 9.2 查看实时资源占用

```bash
# 实时查看所有容器资源（CPU/内存/网络）
docker stats

# 仅查看特定服务
docker stats itsm-backend-dev itsm-frontend-dev
```

### 9.3 端口冲突快速诊断

```bash
# 检查端口占用
lsof -nP -iTCP:8090 -iTCP:3000 -iTCP:55432 -iTCP:6379 -iTCP:9001

```

### 9.4 进入容器调试

```bash
# 进入后端容器
docker exec -it itsm-backend-dev sh

# 进入前端容器
docker exec -it itsm-frontend-dev sh

# 进入数据库（带自动补全）
docker exec -it itsm-postgres-dev psql -U itsm_user -d itsm

# 进入 Redis
docker exec -it itsm-redis-dev redis-cli
```

### 9.5 数据库常用操作

```bash
# 查看表结构
docker exec -it itsm-postgres-dev psql -U itsm_user -d itsm -c "\d tickets"

# 执行 SQL 文件
docker exec -it itsm-postgres-dev psql -U itsm_user -d itsm -f /path/to/sqlfile.sql

# 备份单个表
docker exec itsm-postgres-dev pg_dump -U itsm_user -d itsm -t users > users.sql
```

### 9.6 端口隔离

前端、Redis、PostgreSQL 分别使用 `DEV_FRONTEND_PORT`、`DEV_REDIS_PORT`、`DEV_POSTGRES_PORT` 配置宿主端口。如果后端 8090 被占用，在根目录 `.env` 设置 `DEV_BACKEND_PORT=18090` 后重新执行 `make dev-start-docker`。前端代理仍走内部服务名，WebSocket 使用新的宿主端口。

### 9.7 构建缓存加速

```bash
# 首次构建后，后续构建会使用 BuildKit 缓存
# 如需强制重新构建：
docker compose -f docker-compose.dev.yml build --no-cache itsm-backend

# 清理特定镜像的缓存
docker builder prune --filter "type=exec.digest::sha256:$(docker images itsm-backend-dev -q | head -1)"
```
