# R1.0 · 开源用户真实安装验收与商业交付收敛报告（2027-01-01）

> 基准：`origin/main@33c8df02f`（2027-01-01 11:08 发布）
> 目标仓库：https://github.com/heidsoft/itsm
> 验收方式：全新隔离环境 + 真实 PostgreSQL 17 + Redis 7 + 发行镜像 + 真实 API 调用
> 关联缺陷：QA-0500（本文档为台账替代记录；`docs/quality/defect-backlog.md` 本轮由其他会话认领，未并发写入）

---

## 1. 结论摘要

**安装阻断已修复 3 处，核心链路已打通。**

陌生用户仅依赖公开发行制品（GitHub Release + GHCR 镜像 + 仓库文档），现在可以：

| 环节 | 修复前 | 修复后 |
|:---|:---:|:---:|
| `make prod-init` → `make prod-deploy` | **失败**（compose 解析期退出 1） | **成功**（退出码 0） |
| 必需密钥准备 | 缺 2 项，用户无从得知 | 自动生成 5 项 + 预检 |
| `ITSM_BACKEND_TOKEN` 签发 | 需本地 Go 工具链 | `make prod-service-token` 一条命令 |
| external 数据卷 | 首次部署必失败 | `prod-init` 幂等预创建 |
| Docker 网络子网 | 硬编码，易与宿主池冲突 | 可配置，默认避开常用段 |
| 初始化 | — | run #1 succeeded，7 组件全绿 |
| 服务健康 | — | 5 容器全 healthy，`readyz=200` |
| 首次登录 | — | `code=0`，super_admin / tenant 1 |
| 核心业务 | — | 创建工单 `TKT-202701-000002` 并落库 |

**未闭合的真实缺口**（本轮未修，见 §6）：发行镜像仅 amd64 单架构；prod compose 镜像名无 registry 前缀、与实际发布位置不一致；初始化索引脚本执行顺序问题；前端浏览器端到端回归未执行。

---

## 2. 前置检查（真实状态）

| 项 | 状态 |
|:---|:---|
| `origin/main` | `33c8df02f`（`fix(service_request): SLA 状态读取失败返回 500`） |
| 开放 PR | 8 个业务 PR（#526/#528/#529/#531/#532/#533/#534/#535）+ 6 个 dependabot |
| QA 编号占用 | 在途 PR 已占 QA-0494/0495/0496/0497/0498；本轮选用 **QA-0500**（经 PR diff 扫描确认未占用） |
| 最新发行版 | `v1.6.74`（2026-12-17），含 `itsm-v1.6.74-backends.zip`（220 MB）、`itsm-v1.6.74-frontend.zip`（30 MB） |
| 镜像仓库 | `ghcr.io/heidsoft/itsm-backend:v1.6.74`、`itsm-frontend:v1.6.74`（实测可拉取）；Docker Hub `heidsoft/itsm-backend` **不存在** |
| 流水线 | `release.yml`（tag 触发 → Release + GHCR 双镜像）、`fresh-install-gate.yml`、`pg-integration-guard.yml`、`pg-disaster-recovery.yml` 均已就绪，本轮**复用未重建** |
| 认领冲突 | `docs/quality/test-coverage-matrix.md` 被 `v25-rule-cond` 占用 → 本轮不写该文件，改写审计报告 |

---

## 3. 发行制品清单（实测）

| 制品 | 位置 | 实测状态 |
|:---|:---|:---|
| 源码 ZIP | `https://github.com/heidsoft/itsm/archive/refs/heads/main.zip` | README 指向 **main 分支 ZIP 而非稳定 tag**（R1.0 发现的版本漂移风险，见 §6） |
| 后端发行包 | Release `v1.6.74` → `itsm-v1.6.74-backends.zip` | 存在，220 MB |
| 前端发行包 | Release `v1.6.74` → `itsm-v1.6.74-frontend.zip` | 存在，30 MB |
| 后端镜像 | `ghcr.io/heidsoft/itsm-backend:v1.6.74` | 可拉取；**仅 `linux/amd64`** |
| 前端镜像 | `ghcr.io/heidsoft/itsm-frontend:v1.6.74` | 可拉取；**仅 `linux/amd64`** |
| 迁移文件 | `itsm-backend/migrations/*.sql`（135 个 SQL 文件） | 随源码分发 |
| 种子基线 | `itsm-backend/config/seed/default.json` | 随源码分发，init 幂等重建 |
| K8s 清单 | `deploy/k8s/`（11 个 YAML） | 镜像已正确指向 `ghcr.io/heidsoft/*:1.6.74` |

---

## 4. 真实安装验收（全新隔离环境）

### 4.1 环境

- PostgreSQL 17（`pgvector/pgvector:pg17`）、Redis 7（`redis:7-alpine`）
- 后端镜像：本次自建 `itsm-backend:r10-svc-token`（含修复）；对照镜像 `ghcr.io/heidsoft/itsm-backend:v1.6.74`
- 外部卷：`itsm_postgres_prod_data`、`itsm_redis_prod_data`（修复前先删除，模拟首次部署）

### 4.2 三处阻断的复现与修复

**阻断一：必需密钥未生成**

```
$ make prod-init                      # 主干版：只生成 3 个密钥
.env.prod 已生成：DB_PASSWORD REDIS_PASSWORD JWT_SECRET 已填入随机值

$ docker compose -f docker-compose.prod.yml --env-file .env.prod config
error while interpolating services.itsm-worker.environment.[]:
  required variable CONNECTOR_CONFIG_ENCRYPTION_KEY is missing a value
# CONFIG_EXIT=1
```

根因：`docker-compose.prod.yml` 用 `${VAR:?message}` 声明必需变量，缺失时在**解析阶段**退出；
而 `prod-init` 的白名单漏了 `CONNECTOR_CONFIG_ENCRYPTION_KEY` 与 `AI_SERVICE_TOKEN`
（后者被核心服务 backend/worker 引用——`itsm-ai-service` 无 profile）。

修复后：

```
$ make prod-init
.env.prod 已生成：DB_PASSWORD REDIS_PASSWORD JWT_SECRET CONNECTOR_CONFIG_ENCRYPTION_KEY AI_SERVICE_TOKEN 已填入随机值
已创建数据卷：itsm_postgres_prod_data
已创建数据卷：itsm_redis_prod_data

$ docker compose -f docker-compose.prod.yml --env-file .env.prod config
# CONFIG_EXIT=0
```

**阻断二：service JWT 无法签发（先有鸡后有蛋死锁）**

`ITSM_BACKEND_TOKEN` 必须是签名 service JWT（随机串会被后端 `AuthMiddleware` 拒绝 → sidecar
回连 401 → **静默降级**为规则分诊，AI 分诊失效且无报错）。此前只能用
`go run ./cmd/service-token-gen` 签发，要求目标机装 Go，与 README「无需在本机安装 Go、
Node.js」直接矛盾；且生产镜像根本不含该二进制。

第一版修复尝试用 `docker compose run` 签发，失败——因为 `ITSM_BACKEND_TOKEN` 本身就是
compose 必需变量，compose 解析要求它已存在：

```
$ docker compose ... run --rm itsm-backend ./service-token-gen -tenant-id 1
error while interpolating services.itsm-ai-service.environment.[]:
  required variable ITSM_BACKEND_TOKEN is missing a value
```

最终方案：`Dockerfile.prod` 编译并 COPY `service-token-gen` 进运行时层；`make prod-service-token`
用 `docker run` 直接调镜像（**不解析 compose**，故不受该约束影响）：

```
$ make prod-service-token
ITSM_BACKEND_TOKEN 已签发并写入 .env.prod

$ docker run --rm --entrypoint ./service-token-gen -e JWT_SECRET=<64位hex> \
    itsm-backend:1.6.74 -tenant-id 1 -ttl 8760h
# 载荷：{"userId":0,"username":"svc-ai-sidecar","role":"audit_admin","tenantId":1,
#         "tokenType":"access","principal":"service","exp":...,"jti":...}
```

**阻断三：external 卷缺失 + 硬编码子网冲突**

```
# 阻断 3a：external 卷不存在
$ docker compose -f docker-compose.prod.yml --env-file .env.prod up -d
external volume itsm_postgres_prod_data not found

# 阻断 3b：子网与宿主机既有池重叠
$ docker compose ... up -d
Error response from daemon: invalid pool request:
  Pool overlaps with other one on this address space
```

子网硬编码 `172.28.0.0/16`（compose 第 757 行）。Docker 默认池常落在
172.18.0.0/16–172.31.0.0/16，真实用户机器上极易与既有项目冲突。

修复：`prod-init` 幂等预创建 external 卷；子网改为 `${ITSM_PROD_SUBNET:-172.30.0.0/16}`。

### 4.3 完整安装结果

```
$ make prod-init                          # 5 个随机密钥 + 2 个数据卷
$ (补 ADMIN_PASSWORD)
$ make prod-service-token                 # 签发 ITSM_BACKEND_TOKEN
$ make prod-init-check                    # .env.prod 核心必需变量齐全
$ docker compose -f docker-compose.prod.yml --env-file .env.prod up -d
```

| 检查项 | 结果 |
|:---|:---|
| `postgres` / `redis` | healthy |
| `itsm-init` | 退出码 0；初始化 run #1 `succeeded`；7 个组件 attempt 全部 `succeeded` |
| 数据库 | 186 张表建成；种子基线 12 工单类型 / 16 服务目录项 / 6 SLA 定义 / 6 工作流模板 |
| `itsm-backend` / `itsm-worker` | healthy |
| `GET /api/v1/readyz` | **200** |
| `POST /api/v1/auth/login` | `code=0`，`role=super_admin`，`tenantId=1`，`permissions=["*"]` |
| `POST /api/v1/tickets` | `TKT-202701-000002`，status=new / priority=high |
| 数据库核对 | `tickets` 表落库一致：`TKT-202701-000002` / tenant_id=1 / requester_id=1 |
| 安装耗时 | 容器启动 ~30 s（含 PG/Redis 健康等待）；init ~25 s；backend 就绪 ~25 s |

### 4.3.1 真实浏览器验收（Chromium / Playwright）

前端用现成发行镜像 `itsm-frontend:v1.6.75-main-33c8df02f`（对应 `origin/main@33c8df02f`），
接入生产网络并以 `itsm-backend` 别名对接后端。

| 页面 | 结果 |
|:---|:---|
| `/login` | 登录页渲染正常，`#username` / `#password` 可填 |
| 登录 | 跳转离开 `/login`，进入主界面 |
| `/dashboard` | 渲染正常，侧边菜单 20+ 模块完整列出 |
| `/tickets` | **真实数据**：`TKT-202701-000002` / `R1.0 安装验收工单` / 新建 / 高 / 未分配，分页显示「第 1-1 条，共 1 条」 |
| `/tickets/1` | 工单详情页渲染正常 |
| `/service-catalog` | 渲染正常（内容区 1126 字符） |
| `/cmdb` | 渲染正常 |
| `/admin/users` | 渲染正常 |
| `/notifications` | 渲染正常 |

**前端无白屏、无崩溃、无未捕获 JS 异常**（`pageerror` 计数 0）。

WebSocket 通知通道握手失败（`Unexpected resp`），已定位为**验收编排问题，非产品缺陷**：
后端 `getAllowedOrigins()` 默认仅允许同源，而本次前端直连 `127.0.0.1:28080`（未走 nginx 同源
代理），故被 origin 校验拒绝。前端重连策略正常（指数退避 1s→2s→4s→8s→16s，上限 5 次，
`maxReconnectAttempts=5`），非无限重连风暴。生产栈经 nginx 同源访问时不受影响。

### 4.3.2 核心业务闭环验收（真实 API + 数据库核对）

在上述生产栈上以真实 HTTP 调用逐条验证，每条都同时核对 API 返回、数据库落库与最终状态。

**工单全生命周期**（`POST /tickets` → 分派 → 处理 → 挂起 → 恢复 → 解决 → 关闭）：

| 步骤 | API | code | 工单 status | 落库核对 |
|:---|:---|:---:|:---|:---|
| 创建 | `POST /api/v1/tickets` | 0 | `new` | `TKT-202701-000002`，assignee 空，tenant_id=1 |
| 分派 | `POST /tickets/:id/assign` | 0 | `open` | assignee_id=1 |
| 处理中 | `PUT /tickets/:id/status` | 0 | `in_progress` | — |
| 挂起 | `PUT /tickets/:id/status` | 0 | `pending` | — |
| 恢复 | `PUT /tickets/:id/status` | 0 | `in_progress` | — |
| 解决 | `POST /tickets/:id/resolve` | 0 | `resolved` | resolved_at 已写 |
| 关闭 | `POST /tickets/:id/close` | 0 | `closed` | resolved_at + closed_at 均已写 |

> 注：工单域的"挂起"对应状态机的 `pending`（等待态），非 `on_hold` —— 后者是事件域用词。
> 状态机单一事实源为 `common.ticketStatusTransitions`。

**SLA 绑定 / 暂停 / 恢复**（`PUT /tickets/:id/sla/pause` · `sla/resume` · `GET /tickets/:id/sla`）：

- 暂停 → `code=0`，自动绑定 SLA 定义 `SLA-P1-高`（slaDefinitionId=2），返回响应/解决截止时间
- 恢复 → `code=0`，截止时间相应顺延（暂停时长被扣除）
- 落库核对：`sla_states` 行 `aggregate_type=ticket`、`aggregate_id=2`、`status=active`
- 说明：`sla_states.sla_policy_id` 为空属设计如此 —— 该列由 BPMN 流程绑定写入，工单未绑定流程时为空；
  实际生效的 SLA 定义通过 API 的 `slaDefinitionId` 暴露

**服务目录申请 → 三级审批链 → 人工交付**：

| 步骤 | 结果 |
|:---|:---|
| 目录查询 | `GET /service-catalog` → 20 项，含需审批（API网关/测试环境/域名申请/网络接入）与免审批（代码仓库/CI-CD流水线）两类 |
| 提交申请 | `POST /service-requests` → `code=0`、`status=submitted`（必填 `complianceAck` + `expireAt`） |
| 审批链解析 | 首次提交被拒并给出**可操作的错误**：「以下审批级别没有可审批的人：第 1 级（manager，需 role=manager）、第 2 级（it，需 role=it_admin）、第 3 级（security，需 role=security_admin）…请为每个角色至少分配一名其他用户」 |
| 补齐审批人 | 创建 `manager` / `it_admin` / `security_admin` 三个用户后，审批链正常解析 |
| 三级审批 | `manager_approved` → `it_approved` → `security_approved`，每级 `code=0` |
| 审批留痕 | `service_request_approvals` 3 行 `approved`，审批人姓名逐级正确 |
| 履约 | `security_approved` → `provisioning` → `delivered`，每步 `code=0` |
| 越权防护 | 在未受理态分派被正确拒绝：`4090 仅已受理的服务请求可分派或转派履约责任人` |
| 审计 | `audit_logs` 58 条 |

**权限与反馈质量**：上述过程中所有拒绝路径均返回**准确且可理解**的中文原因（缺角色说明、状态约束说明、
合规确认必填、IP 白名单必填、过期时间必填），未出现空消息、错误码错配或"前端成功但后端失败"。

### 4.4 安装路径对照（三种方式）

| 路径 | 状态 | 说明 |
|:---|:---:|:---|
| Git Clone | 可用 | `git clone` + `make dev-start-docker`；dev compose 全本地 build |
| ZIP 下载 | **本轮修复后可用** | 实测：`https://github.com/heidsoft/itsm/archive/refs/heads/main.zip`（31 MB / 7213 条目 / CRC 全通 / 111 个迁移 SQL / 种子文件在），在解压目录完整跑通 prod 路径（compose 解析 0 → init 0 → 5 容器 healthy → readyz 200 → 登录 code=0 → 建单 `TKT-202701-000002`）。README 指向 **main 分支 ZIP**（非稳定 tag）→ 版本漂移风险，见 §6 |
| 稳定版镜像 | **本轮修复后可用** | 修复前 prod 路径三处阻断；GHCR 镜像需自行 `docker pull` 并配合 prod compose 的镜像名 |

#### 4.4.1 子网修复的对照实验（同一台机器、同一冲突环境）

为证明子网修复不是纸面改动，在**存在 `172.28.0.0/16` 冲突网络**（`tmp_default`，模拟用户机器上
其他 Docker 项目占用常见网段）的同一台机器上分别用两份 compose 启动：

| compose 来源 | `docker compose up` 结果 |
|:---|:---|
| main 分支 ZIP（未修复，硬编码 `172.28.0.0/16`） | **失败**：`invalid pool request: Pool overlaps with other one on this address space` |
| 本轮修复版（`${ITSM_PROD_SUBNET:-172.30.0.0/16}`） | **成功**：postgres/redis/init/backend/worker 全 healthy，`readyz=200`，登录 code=0，建单 `TKT-202701-000002` |

这正是陌生用户首装最常见的失败形态之一，且**与产品功能无关、纯环境耦合**。

#### 4.4.2 ZIP 路径的次要摩擦点（非阻断）

main 分支 ZIP 中有 9 个含中文文件名的条目（`docs/images/01-仪表盘.png` 等文档截图）。
macOS 自带 `unzip` 遇到这些条目会报 `write error` / `Bad file descriptor` 并以非零码退出，
需改用图形工具或 `ditto -x -k` 解压。**不影响安装与运行**——除 `docs/images/` 外全部条目
正常解压，交付文件（Makefile / 两个 compose / `.env.prod.example` / Dockerfile / 迁移 / 种子）
全部齐全。建议后续把文档截图改为 ASCII 文件名。

---

## 5. 商业交付基础能力核实

| 能力 | 状态 | 依据 |
|:---|:---:|:---|
| 固定版本发行制品 | **可用** | Release `v1.6.74` 含双端 zip；GHCR 双镜像带 `v1.6.74` / `1.6.74` / `1.6` / `latest` 多标签 |
| 安装及环境诊断 | **可用** | `make dev-status` / `dev-health` / `prod-health`；`/api/v1/readyz`；`itsm-frontend/scripts/dev-ready.mjs` |
| 初始化配置 | **本轮修复后可用** | `make prod-init` + `prod-service-token` + `prod-init-check`；init run 账本 7 组件可审计 |
| 数据备份恢复 | **未在本轮验证** | 仓库有 `pg-disaster-recovery.yml` 流水线与 `docs/delivery/pg-upgrade-runbook.md`，本轮未执行真实恢复演练 |
| 版本升级及失败恢复 | **未在本轮验证** | `docs/delivery/rollback-guide.md` / `UPGRADE.md` 存在；本轮未执行真实升级+回滚 |
| 系统健康状态 | **可用** | `/api/v1/health`、`/healthz`、容器 healthcheck、worker 独立健康端口 8091 |
| 管理员操作手册 | **可用** | `docs/delivery/production-initialization.md`（本轮补充密钥生成章节）、`production-readiness-program.md` |
| 用户操作手册 | **可用** | `docs/product/open-source-release-capability.md`、`docs/product/frontend-menu-and-features.md` |
| 产品功能成熟度说明 | **可用** | `docs/product/itsm-commercial-capability-contract.md`；gate-at-head 已核验 README/契约成熟度一致性（13 个域全部 PASS） |

### 5.1 核心业务域交付成熟度矩阵

按 R1.0 验收范围逐条标注。**只写实测结论，不写推断**。

| 业务路径 | 成熟度 | 本轮实测 | 剩余缺口 |
|:---|:---:|:---|:---|
| 工单创建 → 分派 → 处理 → 挂起 → 恢复 → 解决 → 关闭 | **可用** | 全链路 `code=0`，DB 落库一致（含 resolved_at/closed_at） | — |
| 动态表单配置与使用 | **未验证** | 本轮未覆盖 | 需浏览器层验证表单 schema 与申请页一致性 |
| 服务目录申请 → 审批 → 人工交付 | **可用** | 20 项目录；提交 → 三级审批链 → 履约 → delivered 全通；审批留痕正确 | 审批人缺失时的提示可理解，但需产品确认文案口径 |
| SLA 绑定 / 暂停 / 恢复 / 超时 | **可用（本轮覆盖绑定+暂停+恢复）** | 自动绑定 SLA-P1-高；暂停恢复 `code=0` 且截止时间顺延；`sla_states` 落库一致 | **超时路径未验证**（需等待截止时间或构造超时数据）；日历/工作时间未覆盖 |
| CMDB 类型 / 实例 / 关系 / 业务关联 | **未验证** | 仅浏览器渲染正常（`/cmdb`） | 需 API 层验证 CI 创建、关系写入、与工单的关联查询 |
| 事件 / 问题 / 变更业务联动 | **未验证** | 未覆盖 | 需验证事件↔问题↔变更的关联创建与状态联动 |
| 权限控制 | **可用** | 跨角色拒绝路径全部返回准确原因（缺审批角色、状态约束、必填项） | 未做完整权限矩阵穷举 |
| 通知 | **部分验证** | 通知 WS 通道存在（握手受同源策略限制，见 §4.3.1） | 未验证通知实际投递与未读计数 |
| 审计记录 | **可用** | `audit_logs` 58 条，审批与履约动作均留痕 | 敏感字段脱敏未专项验证 |

**成熟度口径**：`可用` = 本轮真实环境端到端验证通过；`部分验证` = 关键路径通过但范围不全；
`未验证` = 本轮未覆盖（不表示不可用，只表示无本轮证据）。业务域本身的成熟度分级以
`docs/product/itsm-commercial-capability-contract.md` 为准，本矩阵只记录**本轮证据覆盖度**。

---

## 6. 未闭合缺口（下一轮候选，按优先级）

| # | 缺口 | 严重度 | 影响 | 建议 |
|:---|:---|:---:|:---|:---|
| 1 | **发行镜像仅 `linux/amd64`**（`release.yml` 缺 `platforms:`） | P1 | Apple Silicon / ARM64 服务器用户无法用预构建镜像；本机为 x86_64 未暴露 | release.yml 的 build-push 步骤加 `platforms: linux/amd64,linux/arm64`；后端 Go 交叉编译已有基础，前端需确认 arm64 依赖 |
| 2 | **prod compose 镜像名无 registry 前缀**（`itsm-backend:${VERSION}` vs 实际 `ghcr.io/heidsoft/itsm-backend`） | P1 | 「拉取预构建镜像」路径在 compose 下走不通，实际依赖本地构建 | prod compose 改用 `${IMAGE_REGISTRY:-ghcr.io/heidsoft}/itsm-backend:${VERSION}`，并保留 `build:` 供本地覆盖 |
| 3 | **README 指向 main 分支 ZIP**（非稳定 tag） | P1 | 用户装到的是未发布代码，版本不可追溯 | 改为指向最新 Release tag 的 ZIP，并保留 main 链接为「开发预览」 |
| 4 | **初始化索引脚本在建表前执行**（`relation "incidents" does not exist`） | P2 | init 日志噪声；实际索引缺失（既知 B4 缺口），影响查询性能 | 把索引脚本纳入迁移账本，在建表之后执行 |
| 5 | **前端浏览器回归仅覆盖核心页面，未覆盖审批/服务目录申请/CMDB 关系写入等交互流** | P2 | 本轮已用真实 Chromium 验证 8 个核心页面渲染 + 工单列表真实数据 + 零未捕获 JS 异常，但**写操作交互流**（审批链、服务目录申请、人工交付、CMDB 关系、SLA 暂停恢复）尚未在浏览器层验证 | 下一轮按「员工 → 服务台 → 审批人 → 租户管理员」四角色补写操作 E2E |
| 6 | **真实备份恢复 / 升级回滚未演练** | P2 | 商业交付的关键证据缺失 | 执行 `pg-disaster-recovery.yml` 对应流程并归档证据 |

---

## 7. 下一轮研发任务（按证据优先级排序）

| 优先级 | 任务 | 依据 | 完成判据 |
|:---:|:---|:---|:---|
| **P0** | **发行镜像多架构发布** —— `release.yml` 的 `build-push-action` 加 `platforms: linux/amd64,linux/arm64` | 实测 GHCR `v1.6.74` 仅有 `linux/amd64`；本机 x86_64 未暴露，Apple Silicon / ARM64 服务器用户无法用预构建镜像 | `docker manifest inspect ghcr.io/heidsoft/itsm-backend:<新tag>` 返回 amd64 + arm64 两条 manifest；ARM64 机器上 `docker pull` 后 `readyz=200` |
| **P0** | **prod compose 镜像名加 registry 前缀** —— 改 `${IMAGE_REGISTRY:-ghcr.io/heidsoft}/itsm-backend:${VERSION}` | 实测 Docker Hub `heidsoft/itsm-backend` 返回 `object not found`；实际发布位置是 GHCR，compose 路径依赖本地构建而非拉取预构建镜像 | 新 tag 下 `docker compose --env-file .env.prod pull` 全部命中 GHCR，无需 `--build` 即可起栈 |
| **P1** | **README 安装路径指向稳定 tag 而非 main ZIP** | 实测 README 指向 `archive/refs/heads/main.zip`，用户装到未发布代码，版本不可追溯 | README 快速开始改为最新 Release tag 的 ZIP，main 链接标注「开发预览」 |
| **P1** | **浏览器层写操作交互流 E2E** | 本轮已验证 8 页面渲染 + 工单真实数据 + 零未捕获 JS 异常，但**写操作**（审批链推进、服务目录申请与人工交付、CMDB 关系写入、SLA 暂停恢复、事件/问题/变更联动）未在浏览器层验证 | 四角色（员工/服务台/审批人/租户管理员）各跑一条完整写路径，断言 API 返回 + DB 落库 + 页面最终状态三者一致 |
| **P1** | **初始化索引执行顺序修正** —— 索引脚本纳入迁移账本，在建表之后执行 | init 日志实测 `relation "incidents" does not exist` / `relation "audit_logs" does not exist` 等多行报错（init 退出码仍为 0，属既知 B4 缺口） | init 日志零 `relation ... does not exist`；`pg_indexes` 中目标索引全部存在 |
| **P2** | **真实备份恢复与升级回滚演练** | 仓库有 `pg-disaster-recovery.yml` 与 `docs/delivery/pg-upgrade-runbook.md`，但本轮未执行真实演练；商业交付的关键证据仍缺 | 隔离环境完成 备份 → 破坏 → 恢复 → 数据一致性核对，以及 v1.6.74 → 最新 升级 → 回滚 两轮，均归档证据 |
| **P2** | **文档截图改 ASCII 文件名** | main ZIP 中 9 个中文名 `docs/images/*.png` 导致 macOS `unzip` 报 `write error` 并非零退出 | `unzip` 全量解压无错误；文档引用同步更新 |

---

## 8. 证据清单

| 证据 | 位置 |
|:---|:---|
| 变更分片 | `.changes/unreleased/cl-20270101-8e9e504b.yaml` |
| 守卫测试 | `scripts/__tests__/prod-init-secrets.test.js`（7 例，含反向验证） |
| 审计报告 | 本文档 |
| 镜像 | `itsm-backend:r10-svc-token`（含 `service-token-gen`）；对照 `ghcr.io/heidsoft/itsm-backend:v1.6.74` |
| 验收环境 | `itsm-postgres-prod` / `itsm-redis-prod` / `itsm-init-prod` / `itsm-backend-prod` / `itsm-worker-prod`，卷 `itsm_postgres_prod_data` / `itsm_redis_prod_data` |
| 初始化账本 | `initialization_runs` #1 `succeeded`；`initialization_component_attempts` 7 × `succeeded` |
| 浏览器验收 | Chromium（Playwright）8 页面渲染 + 工单真实数据核对；截图 `tickets.png` / `catalog.png` / `cmdb.png` / `ticket-detail.png` |
