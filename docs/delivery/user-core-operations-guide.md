# 核心 IT 服务管理 · 用户操作路径（QA-0500 交付件）

> 面向首次使用 CloudMesh ITSM 的团队管理员与业务用户。
> 本文所有路径与命令均来自 2027-01-01 在全新隔离环境（PostgreSQL 17 + Redis 7 + 发行镜像）
> 的真实验收，接口与状态机以 `origin/main@33c8df02f` 为准。
> 完整验收证据见 `docs/audits/2027-01-01-r10-prod-install-acceptance.md`。

---

## 0. 你需要准备什么

| 项 | 要求 |
|:---|:---|
| Docker | Docker Desktop 或 Docker Engine，Compose **v2.24 及以上**（`!override` 语法依赖该版本） |
| 硬件 | 建议 4 核 CPU / 8 GB 内存；首次构建预留 20 GB 磁盘 |
| 网络 | 能访问 Docker Hub（PostgreSQL / Redis / MinIO 等基础镜像）与 GHCR（发行镜像） |
| 工具 | **不需要**预装 Go、Node.js、psql |

> 端口说明：本文所有示例用默认端口。若你改了端口，WebSocket 通知通道需要额外配置
> `WEBSOCKET_ALLOWED_ORIGINS`（后端默认只允许同源连接），否则浏览器控制台会出现
> `WebSocket handshake: Unexpected resp`，通知实时推送不生效（其余功能正常）。

---

## 1. 团队管理员：安装到第一次登录

### 1.1 选安装方式

| 方式 | 适合 | 命令 |
|:---|:---|:---|
| **Git Clone** | 参与开发、想改代码 | `git clone https://github.com/heidsoft/itsm.git && cd itsm` |
| **ZIP 下载** | 只想用，不想装 Git | 下载 <https://github.com/heidsoft/itsm/archive/refs/heads/main.zip> 后解压 |
| **发行镜像** | 生产环境 | `docker pull ghcr.io/heidsoft/itsm-backend:v1.6.74` 等（见 §1.5） |

> ZIP 注意：main 分支 ZIP 内有 9 个中文名的文档截图，macOS 自带 `unzip` 遇到它们会报错。
> 用图形工具解压，或 `ditto -x -k itsm-main.zip`；除 `docs/images/` 外其余内容不受影响。

### 1.2 本地试用（开发环境，最快路径）

```bash
make dev-start-docker        # 等价：docker compose -f docker-compose.dev.yml up -d --build --wait --wait-timeout 420
```

首次启动会构建镜像并初始化数据库，**首次耗时较长**（本机实测镜像构建约 3 分钟，初始化约 25 秒）。

启动完成后：

| 服务 | 地址 |
|:---|:---|
| Web 界面 | <http://localhost:3000> |
| 后端 API | <http://localhost:8090> |
| Swagger | <http://localhost:8090/swagger/index.html> |

### 1.3 首次登录

打开 <http://localhost:3000/login>：

```text
用户名：admin
密码：dev12345678!
```

这是**本地开发**的默认口令（来自 `docker-compose.dev.yml` 的 `ADMIN_PASSWORD`）。
如果你在 `.env` 里改过 `ADMIN_PASSWORD`，首次初始化会用你的值。
**已有数据卷的密码不会随配置修改而重置** —— 忘了就清卷重建。

### 1.4 生产环境部署

```bash
make prod-init          # ① 生成 .env.prod，自动填入 5 个随机密钥 + 预创建数据卷
# ② 手工编辑 .env.prod：至少设置 ADMIN_PASSWORD，确认 VERSION 是固定 release tag
make prod-service-token # ③ 签发 ITSM_BACKEND_TOKEN（签名 service JWT）
make prod-init-check    # ④ 预检：核心必需变量齐全才允许部署
make prod-deploy        # ⑤ 部署
make prod-health        # ⑥ 健康检查
```

**① `make prod-init` 自动生成的密钥**（无需你操心）：

| 变量 | 用途 |
|:---|:---|
| `DB_PASSWORD` | PostgreSQL 口令 |
| `REDIS_PASSWORD` | Redis 口令 |
| `JWT_SECRET` | 会话与 service token 签名密钥 |
| `CONNECTOR_CONFIG_ENCRYPTION_KEY` | 连接器配置加密密钥 |
| `AI_SERVICE_TOKEN` | backend / worker / ai-service 间的服务令牌 |

**② 必须你手工设置的**：

| 变量 | 说明 |
|:---|:---|
| `ADMIN_PASSWORD` | 系统管理员口令。init 容器用它一次性创建管理员账号 |
| `VERSION` | 固定 release tag（如 `v1.6.74`），**禁止 `latest`** |
| `ITSM_BACKEND_TOKEN` | 由 `make prod-service-token` 签发，**不能填随机串** |

> `ITSM_BACKEND_TOKEN` 为什么不能随手填随机串：它是 ai-service 回连 Go 后端的凭证，
> 必须是带 `principal=service` 的签名 JWT。填随机串会导致 sidecar 回连 401 后
> **静默降级**为规则分诊 —— AI 分诊能力失效且没有任何报错。`make prod-service-token`
> 用发行镜像里的生成器签发，不需要你装 Go。

**④ `make prod-init-check` 的意义**：生产 compose 用强制变量语法声明必需项，
缺任意一个，compose 会在**解析阶段**就退出（容器一个都起不来）。
这个预检把「起不来」变成「一行明确提示」。

### 1.5 用发行镜像部署（生产）

```bash
docker pull ghcr.io/heidsoft/itsm-backend:v1.6.74
docker pull ghcr.io/heidsoft/itsm-frontend:v1.6.74
```

> ⚠️ 发行镜像目前**仅 linux/amd64**。Apple Silicon / ARM64 服务器需要本地构建
> （`make build-images`）或用 `docker buildx build --platform linux/arm64` 自行构建。

### 1.6 首次启动成功的判据

```bash
make prod-status          # 5 个容器应全为 healthy
curl -s http://localhost/api/v1/readyz
```

| 判据 | 期望值 |
|:---|:---|
| `postgres` / `redis` / `itsm-init` / `itsm-backend` / `itsm-worker` | 全 healthy |
| `GET /api/v1/readyz` | `200` |
| 初始化账本 | `initialization_runs` 一行 `succeeded`；组件全部 `succeeded` |
| 数据库表数 | 约 186 张 |
| 种子基线 | 12 工单类型 / 16 服务目录项 / 6 SLA 定义 / 6 工作流模板 |

---

## 2. 业务用户：提交并跟踪一张工单

### 2.1 创建工单

浏览器 → **工单管理** → 新建。填写标题、描述、优先级、分类。

对应 API：

```bash
POST /api/v1/tickets
{ "title": "网络无法访问", "description": "三楼会议室连不上", "priority": "high", "type": "ticket" }
```

创建成功后工单号形如 `TKT-202701-000002`，状态 `new`。

### 2.2 工单状态怎么流转

状态机的单一事实源（`common.ticketStatusTransitions`）：

```text
new ──────→ open（分派后） ──────→ in_progress（处理中）
                                        │
                                        ├──→ pending（挂起/等待） ──→ in_progress（恢复）
                                        │
                                        └──→ resolved（已解决） ──→ closed（已关闭）
```

任何状态都可转 `cancelled`（已取消）或 `rejected`（已驳回）；`closed` / `cancelled` 是终态。

| 动作 | API | 谁能做 |
|:---|:---|:---|
| 分派 | `POST /tickets/:id/assign` | 服务台 |
| 改状态 | `PUT /tickets/:id/status` | 处理人 / 服务台 |
| 解决 | `POST /tickets/:id/resolve` | 处理人 |
| 关闭 | `POST /tickets/:id/close` | 申请人 / 服务台 |
| 挂起 SLA 计时 | `PUT /tickets/:id/sla/pause` | 处理人 |
| 恢复 SLA 计时 | `PUT /tickets/:id/sla/resume` | 处理人 |

> 「挂起」在工单域对应状态 `pending`（等待态）；`on_hold` 是事件域用词，两者不同。

### 2.3 SLA 怎么算

工单创建时按类型与优先级自动绑定 SLA 定义（如高优先级 → `SLA-P1-高`），
在工单详情页可看到响应截止时间与解决截止时间。

处理过程中若需等待外部信息：

1. `PUT /tickets/:id/sla/pause`（填原因）→ 计时暂停；
2. 条件具备后 `PUT /tickets/:id/sla/resume` → 截止时间按暂停时长顺延。

超时由 worker 周期扫描并生成告警（`sla_states` 状态转 `breached`）。

### 2.4 自动分派规则

管理员 → **工单管理 → 分配规则**。规则由「条件」与「动作」组成：

- 条件字段：分类 `category_id`、部门 `department_id`、优先级 `priority` 等
- 运算符：`equals` / `not_equals` / `contains` / `greater_than` / `less_than`
- 动作：分派给指定用户 / 班组

配好后可在规则列表点「测试」，选一张工单试运行，看是否命中。
绑定了规则的工单类型在创建工单时会自动分派。

> 数值型条件（分类、部门）支持等值判断。若规则一直「条件不匹配」，
> 先确认条件的字段名与实际工单一致。

---

## 3. 业务用户：申请服务目录里的服务

### 3.1 提交申请

**服务目录** → 选目录项 → 填写申请表单 → 提交。

对应 API：

```bash
POST /api/v1/service-requests
{
  "catalogId": 22,
  "title": "申请 API 网关资源",
  "complianceAck": true,
  "expireAt": "2027-12-31T23:59:59Z"
}
```

必填项：`catalogId`、`complianceAck`（合规确认）、`expireAt`（到期日）；
申请带公网 IP 时还需填 IP 白名单。缺哪项，后端会明确告诉你哪项。

### 3.2 审批

提交后状态 `submitted`。审批人从**待审批**列表处理：

```bash
GET  /api/v1/service-requests/approvals/pending
POST /api/v1/service-requests/:id/approval
{ "action": "approve", "comment": "同意" }
```

审批链按级推进：`submitted → manager_approved → it_approved → security_approved`
（具体级数由目录项配置的审批链决定）。

> **常见卡点**：如果提示「以下审批级别没有可审批的人：第 N 级（xxx，需 role=xxx）」，
> 说明租户里还没有该角色的在职用户。请让管理员为每个审批角色至少创建一名用户
> （且不能是申请人本人 —— 系统禁止自审）。

### 3.3 履约与交付

审批全部通过后进入履约：

```text
submitted →（受理）→ provisioning → delivered
```

- 分派责任人：`POST /service-requests/:id/assign`（**仅已受理的请求可分派**）
- 状态流转：`PUT /service-requests/:id/status`
- 人工交付：在履约任务里填交付结果并提交

---

## 4. 遇到问题怎么办

| 现象 | 原因 | 处理 |
|:---|:---|:---|
| `make prod-deploy` 报 `required variable X is missing a value` | compose 强制变量缺失 | 跑 `make prod-init-check` 看缺哪些；缺密钥就 `make prod-init` 重生成 |
| `make prod-service-token` 报签发失败 | 镜像未构建或不含生成器 | `make build-images` 后重试 |
| `external volume ... not found` | 生产数据卷不存在 | `make prod-volumes`（幂等，已有卷不动） |
| `invalid pool request: Pool overlaps` | Docker 子网与既有网络冲突 | 在 `.env.prod` 设 `ITSM_PROD_SUBNET=172.31.0.0/16` 换一个空闲段 |
| init 日志出现 `relation "xxx" does not exist` | 索引脚本在建表前执行（已知缺口） | 不影响启动与功能；索引会在后续迁移补齐 |
| 浏览器控制台 WebSocket 握手失败 | 非默认端口未配 `WEBSOCKET_ALLOWED_ORIGINS` | 后端加该环境变量，填你的访问源（如 `http://localhost:3000`） |
| 忘记管理员密码 | 首次创建后不随配置变更 | 清空数据卷重新初始化（**会丢数据**） |
| 后端启动报 `JWT_SECRET` 为默认值 | 密钥含 `secret` 等弱词子串或长度 < 32 | 换成 `openssl rand -hex 32` 的纯随机值 |
| 后端启动报 `CONNECTOR_CONFIG_ENCRYPTION_KEY is required` | 生产环境强制要求 | `make prod-init` 已自动生成；若手工编辑过 `.env.prod` 请补上 |

诊断命令：

```bash
make prod-status          # 容器状态
make prod-health          # 健康检查
docker compose -f docker-compose.prod.yml --env-file .env.prod logs --tail 100 itsm-backend
docker compose -f docker-compose.prod.yml --env-file .env.prod config   # 校验变量与最终装配
```

---

## 5. 常用 API 速查

所有写操作需要 CSRF 令牌：

```bash
CSRF=$(curl -s -b cookies.txt -c cookies.txt http://localhost:8090/api/v1/csrf-token | jq -r .data.csrfToken)
curl -b cookies.txt -c cookies.txt -X POST http://localhost:8090/api/v1/tickets \
  -H 'Content-Type: application/json' -H "X-CSRF-Token: $CSRF" -d '{...}'
```

| 域 | 关键端点 |
|:---|:---|
| 工单 | `GET/POST /tickets` · `GET /tickets/:id` · `POST /tickets/:id/assign` · `PUT /tickets/:id/status` · `POST /tickets/:id/resolve` · `POST /tickets/:id/close` · `PUT /tickets/:id/sla/pause` · `PUT /tickets/:id/sla/resume` · `GET /tickets/:id/sla` |
| 分派规则 | `GET/POST /tickets/assignment-rules` · `POST /tickets/assignment-rules/test` |
| 服务目录 | `GET /service-catalog` · `GET/POST /service-requests` · `GET /service-requests/approvals/pending` · `POST /service-requests/:id/approval` · `PUT /service-requests/:id/status` |
| SLA | `GET /api/v1/sla/definitions` · `GET /api/v1/sla/policies` |
| CMDB | `GET/POST /cmdb/configuration-items` · `GET /cmdb/ci-types` · `POST /cmdb/configuration-items/:id/relations` |
| 事件 / 问题 / 变更 | `GET/POST /incidents` · `GET/POST /problems` · `GET/POST /changes` · `POST /changes/:id/approve` |
| 通知 | `GET /notifications` · `GET /notification-deliveries` · `GET /notifications/channels` |
| 审计 | `GET /audit-logs` |
| 健康与版本 | `GET /api/v1/health` · `GET /api/v1/readyz` · `GET /api/v1/version` |

完整 API 参考：<https://github.com/heidsoft/itsm/blob/main/docs/api-reference.md>
