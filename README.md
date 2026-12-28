<div align="center">

<p><img src="./docs/images/itsm-logo.svg" alt="ITSM" width="280" height="60"></p>

# AI-Native ITSM

一个面向国内企业的开源 IT 服务管理系统，覆盖 ITIL 核心流程，支持 BPMN 工作流编排、CMDB、SLA、知识库和多租户。

[![Go](https://img.shields.io/badge/Go-1.26.12-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![Next.js](https://img.shields.io/badge/Next.js-15.5-black?logo=next.js)](https://nextjs.org/)
[![TypeScript](https://img.shields.io/badge/TypeScript-6.0-3178C6?logo=typescript&logoColor=white)](https://www.typescriptlang.org/)
[![License](https://img.shields.io/badge/License-Apache--2.0-green)](./LICENSE)

[![Release](https://img.shields.io/github/v/release/heidsoft/itsm?label=Release)](https://github.com/heidsoft/itsm/releases)
[![Backend CI](https://github.com/heidsoft/itsm/actions/workflows/backend-ci.yml/badge.svg)](https://github.com/heidsoft/itsm/actions/workflows/backend-ci.yml)
[![Frontend CI](https://github.com/heidsoft/itsm/actions/workflows/frontend-ci.yml/badge.svg)](https://github.com/heidsoft/itsm/actions/workflows/frontend-ci.yml)
[![Go Report Card](https://goreportcard.com/badge/github.com/heidsoft/itsm)](https://goreportcard.com/report/github.com/heidsoft/itsm)
[![Docker](https://img.shields.io/badge/Container-GHCR-blue?logo=docker&logoColor=white)](https://github.com/heidsoft/itsm/pkgs/container)
[![Last Commit](https://img.shields.io/github/last-commit/heidsoft/itsm)](https://github.com/heidsoft/itsm/commits/main)
[![Stars](https://img.shields.io/github/stars/heidsoft/itsm?style=flat)](https://github.com/heidsoft/itsm/stargazers)

[简体中文](./README.md) · [English](./README.en.md)

[快速启动](#快速开始) · [创建第一张工单](#创建第一张工单) · [验证管理功能](#验证管理功能) · [升级指南](./UPGRADE.md)

</div>

**首次试用**只需 Git 和 Docker Compose。运行下面的命令，等服务就绪后[登录并创建第一张工单](#创建第一张工单)。环境要求、ZIP 安装和端口冲突处理见[快速开始](#快速开始)。

```bash
git clone https://github.com/heidsoft/itsm.git
cd itsm
docker compose -f docker-compose.dev.yml up -d --build --wait --wait-timeout 420
```

打开[本地登录页](http://localhost:3000/login)，使用开发账号 `admin` 和密码 `dev12345678!`。仅限本机试用。

## 社区信号

<p align="center">
  <a href="https://github.com/heidsoft/itsm/graphs/contributors"><img src="https://img.shields.io/github/contributors/heidsoft/itsm?style=for-the-badge&label=%F0%9F%A4%9D%20Contributors&color=informational" alt="Contributors"></a>
  <a href="https://github.com/heidsoft/itsm/discussions"><img src="https://img.shields.io/badge/%F0%9F%92%AC%20Discussions-参与讨论-2ea44f?style=for-the-badge" alt="Discussions"></a>
</p>

<p align="center">
  <a href="https://github.com/heidsoft/itsm/stargazers"><img src="./docs/images/star-history.svg" alt="Star 增长趋势" width="560"></a>
</p>

<p align="center">
  <!-- CONTRIBUTORS-WALL:START -->
<a href="https://github.com/heidsoft" title="heidsoft · 818 commits"><img src="https://avatars.githubusercontent.com/u/1329974?v=4&amp;s=64" width="56" height="56" alt="heidsoft" style="border-radius:50%;margin:4px;vertical-align:middle;"></a>
<!-- CONTRIBUTORS-WALL:END -->
</p>

<p align="center">
  🤝 社区驱动 · ⭐ Star 持续增长 —— <a href="./COMMUNITY.md">了解社区与联系</a> · <a href="https://github.com/heidsoft/itsm/discussions">参与讨论</a>
</p>

---

## 目录

- [项目定位](#项目定位)
- [适用场景](#适用场景)
- [能力与成熟度](#能力与成熟度)
- [快速开始](#快速开始)
  - [环境要求](#环境要求)
  - [使用 Docker 启动开发环境](#使用-docker-启动开发环境)
  - [验证启动结果](#验证启动结果)
  - [创建第一张工单](#创建第一张工单)
  - [验证管理功能](#验证管理功能)
  - [验证审批与人工交付](#验证审批与人工交付)
  - [本机热更新开发](#本机热更新开发)
  - [可选 AI 与监控组件](#可选-ai-与监控组件)
- [使用示例](#使用示例)
  - [API 调用示例](#api-调用示例)
  - [常用开发命令](#常用开发命令)
  - [通过 MCP 接入](#通过-mcp-接入agent-直接操作-itsm)
  - [常见场景](#常见场景)
- [核心业务流程](#核心业务流程)
- [可靠执行架构](#可靠执行架构)
- [插件化集成](#插件化集成)
- [界面预览](#界面预览)
- [技术栈与仓库结构](#技术栈与仓库结构)
- [开发与测试](#开发与测试)
- [生产部署](#生产部署)
- [文档导航](#文档导航)
- [参与贡献](#参与贡献)
- [Star 趋势](#star-趋势)
- [License](#license)

![ITSM 仪表盘](./docs/images/01-仪表盘.png)

## 项目定位

这个项目的目标是提供一个能真正跑起来的企业级 ITSM 系统。不是堆功能菜单，而是让工单、事件、问题、变更、SLA、CMDB 和知识库能够串成完整的业务流程，并且支持审计追踪、权限控制和多租户隔离。

几个核心设计选择：

- **BPMN 做流程编排**：审批、工作流用 BPMN 2.0 标准，不自己造轮子
- **CMDB 不只是资产表**：配置项和关系会进入事件、变更等流程，用于影响分析
- **AI 是辅助不是替代**：分诊、摘要、知识检索可以用 AI，但必须能降级、有审计记录，不会绕过人工审批
- **异步操作要可靠**：工作流启动、通知发送等关键操作用事务 + outbox 模式，不依赖 goroutine  fire-and-forget

> **当前版本 v1.6.x**：处于生产加固阶段。核心 ITIL 流程（工单、事件、问题、变更、SLA、CMDB）已经可用，但不同模块成熟度不同。有些功能还在预览阶段，生产使用前建议先看[开源产品能力说明](./docs/product/open-source-release-capability.md)。

## 适用场景

- IT 服务台：统一受理、分派和跟踪员工请求
- 运维治理：事件、CI、SLA、问题、变更闭环管理
- 流程自动化：通过 BPMN 配置审批和跨系统流程
- 多组织服务：私有化、SaaS 或 MSP 模式下的多租户管理
- 二次开发：基于 Go + Next.js 和开放 API 定制

## 能力与成熟度

| 能力域 | 状态 | 说明 |
|:---|:---:|:---|
| 工单与事件 | 可用 | 状态流转、分派、SLA、BPMN 绑定、租户隔离已完整。工作台保留领域原始状态，按生命周期阶段筛选列表及总数（见 `TestQueryPhaseFilterSkipsDomainsWithoutMatchingStatuses`）。审批限定本人当前级别的待办（见 `TestTicketApprovalOwnershipRoutes`） |
| 工单类型与动态表单 | 可用 | 自定义字段、表单 Preset、Workflow/SLA 绑定 |
| 变更管理 | 可用 | 风险评估、审批链、回滚清单、PIR；提交门禁已收口（关键 CI/开放事件强制 high 风险等级 + 窗口冲突拦截）；审批主链路已原子化，会签/阈值/多级链在审批端点真实生效（未达阈值返回 pending），终态流转与审批链收口同事务；实施结果可如实记录（失败入口 + 失败/回滚原因必填并落 `outcomeNote`，PIR 仅对 completed/rolled_back/failed 开放）；失败可回退可验证——回滚清单逐项确认（done/skipped/failed + 备注/确认人/时间），未确认完所有步骤不许标记已回滚，实施开始后清单锁定；支持按创建人所属部门匹配已部署的 BPMN 流程 |
| 问题与 Known Error | 可用 | 根因分析、临时方案、关联事件、SLA（与工单/事件同一引擎）、评论、知识沉淀及评审结果回显（见 `TestProblemKnowledgeRouteContract`） |
| 服务目录与请求 | 预览 | 待我审批支持跨页查询与重试，履约统计使用服务端总数。目录管理、请求审批、服务任务，审批队列支持跨页处理，人工服务支持开始履约和确认交付（见 `ServiceQueue.test.tsx`、`TestManualDeliveryDetailAndStatus`）；审批由 BPMN 唯一编排（三级审批网关 + 审批计划变量），免审批目录项直接履约；审批入口按当前节点审批人集合门控，非本级审批人看不到审批按钮；交付链路已收口「失败即终态」——执行权原子领取（重复执行 409 不再二次交付）、失败可重试（尝试次数封顶 5 次）、可人工判定并留痕；交付已接阿里云 ECS 真实 Provider（租户凭据库 `secret://` 引用，未配置即失败关闭），目前仅覆盖 ECS，中途失败的回滚补偿尚未实现 |
| CMDB | 可用 | 类型列表使用 `cmdb:read`，新建和编辑另需 `cmdb:write`，删除另需 `cmdb:delete`（见 `cmdb-types/__tests__/permissions.test.tsx`）。CI 类型、配置项、关系、拓扑、影响分析。关系页支持服务端搜索根配置项（见 `relationships-search.test.tsx`） |
| CMDB 云发现 | 预览 | 发现缓存按租户和用户隔离，认证后刷新配置项。云资源核对页列出达到连续缺失阈值的配置项供人工复核（`TestReconciliationRetirementReview`），系统不会自动退役。 数据认证支持[周期排期与验收](./docs/operations/cmdb-certification.md)、按租户与类型去重、逾期筛选和确认历史。PostgreSQL 并发回归见 `TestCertificationSchedulerPostgres`，仍需真实租户签字。 阿里云/腾讯云/AWS/火山引擎/K8s 五类资源自动发现，差异落云资源后按云服务类型回写配置项（表外类型显式跳过、必填属性凑不齐时转人工补全、资源失联只标同步滞后不改生命周期）；覆盖水位线：中断 scope 断点续扫、缺失判定按窗口水位线（补采不误退役）、连续失败自动重置；主流云 API 无修改时间过滤，增量体现为覆盖进度推进；真实账号验收待做 |
| BPMN 与审批 | 预览 | 实例按业务键和状态统计（见 `TestInstanceStatsScopedBusinessKey`）。手动发起人取自登录身份（见 `TestStartProcess_AuthenticatedStarterIsImmutable`）。多版本定义、按版本读写人工审批配置与 SLA（见 `TestDesignerVersionConfiguration`）、实例、任务、变量、执行历史；审批是 BPMN 唯一编排（业务侧无直批通道），三级审批网关 + 审批计划变量驱动，会签/阈值/多级链在审批端点真实生效；审批资格由后端判定并随响应下发，前端据此决定是否渲染审批入口，越权者拿不到可点击的审批按钮 |
| SLA | 可用 | 策略、截止时间、预警、违规统计 |
| 知识与 RAG | 预览 | 知识搜索区分无结果与服务降级，历史事件按事件权限和数据范围检索（见 `TestIncidentSearchUsesIncidentScope`）、文章管理、评审分页与版本冲突保护（见 `TestStaleReviewCannotPublishOrAppendHistory`）、关键词/向量检索、问答降级、问题→知识沉淀（`POST /problems/:id/knowledge`，草稿进评审流）、发布门禁（未过评审不可发布，通过即入检索、驳回即出检索） |
| AI 辅助 | 预览 | 单次流式请求中重复的工具调用 ID 复用首次回执。LLM Gateway、分诊、摘要、RAG。会话按租户与用户隔离，Agent 复核和工具调用有权限检查，见 `TestChatContinuationOwnership` 和 `TestAgentChatRejectsInvalidOrUnlistedTools` |
| 通知与连接器 | 预览 | 探测失败可重试，未知状态单独显示。站内通知、投递审计、渠道诊断（通知已达可用）；飞书/企微/钉钉连接器均已实现（预览，部署就绪由 READY 环境变量申报） |
| 应用市场与扩展交付 | 可用 | 商品目录、版本行与上下架；连接器与技能是可交付类型，技能安装按版本行 `skill://<技能码>` 激活本进程已注册的运行时技能，装不上即 `status=failed` 并给出可用技能码而不是假成功；`POST /marketplace/items/:id/upgrade` 承担升级与回滚（目标版本可点名、更旧即回滚、升级前按目标版本复核依赖、运行态起不来保持原版本），界面侧以弹窗列出该商品已发布版本供选择并写明「从 vX 变更为 vY」后二次确认，换版本会重新装载运行态；`auto_upgrade` 是可生效的显式开关并由 worker 周期执行；`GET /marketplace/dependency-status` 逐条复核存量安装的前置依赖，缺版本声明的存量商品单列 `declaration_missing` 不并入健康；**插件（plugin）暂不交付**——平台没有宿主运行时，安装/升级返回 `501`、上架返回 `400`；技能随发布分发，制品仓库/签名校验/沙箱执行尚未实现 |
| RBAC/多租户 | 可用 | 角色权限、独立只读权限目录、部门操作权限、租户分页与筛选、Endpoint ACL、租户隔离、审计日志（见 `admin-access-flows.test.tsx`、`TestTenantAdminListHonorsFiltersAndPagination`） |
| 报表与运营 | 预览 | 服务质量总览按租户和用户隔离缓存。SLA 与事件局部指标、Dashboard；管理者统一视图 `GET /reports/service-quality` 单请求聚合 KPI/SLA/满意度/趋势与工单/问题/变更统计（行级 tenant/own 口径），报表中心顶部总览已接入，窗口 30/60/90 天可切换。工单分析与预测导出记录范围、行数和 SHA-256，审计失败则阻止下载 (`TestReportArtifact`)。预测导出使用历史数据规则估算，置信度未经校准 |

> **成熟度说明**：**可用** = 核心功能完整，可进入生产验收；**预览** = 功能已实现但仍在打磨，生产使用前请评估限制条件。详细限制和验收要点见各模块文档。

## 快速开始

> **语言说明**：v1.6.x 产品界面为**中文优先**（面向中国私有化部署场景），英文 README 提供入门指引；完整界面多语言（en-US 等）规划在 v1.7，详见 [ROADMAP](ROADMAP.md)。

### 环境要求

- Docker Desktop 或 Docker Engine，使用 Compose v2.24 及以上版本
- 使用 Git 克隆，或[下载 main 分支 ZIP](https://github.com/heidsoft/itsm/archive/refs/heads/main.zip) 后解压。
- 建议至少 4 核 CPU、8 GB 内存。首次构建建议预留 20 GB 磁盘空间，并确认 Docker 数据目录和宿主机都有余量。

### 使用 Docker 启动开发环境

本地试用选择 `docker-compose.dev.yml`。默认启动 PostgreSQL、Redis、一次性初始化服务、后端和前端。AI、对象存储和监控组件可按需启用。

| 文件 | 用途 |
|:---|:---|
| `docker-compose.dev.yml` | 本地开发。核心服务默认启动；`--profile ai` 加 Guidance 和 Ollama，`--profile storage` 加 MinIO，`--profile monitoring` 加 Prometheus + Grafana |
| `docker-compose.prod.yml` | 生产部署。需要 `.env.prod`，包含 nginx 与后台 worker |

**获取源码**。使用 ZIP 时，解压后进入包含 `Makefile` 和 `docker-compose.dev.yml` 的目录，跳过下面的克隆命令。

```bash
git clone https://github.com/heidsoft/itsm.git
cd itsm
```

**启动服务**。在项目根目录执行以下命令。

```bash
make dev-start-docker
```

首次启动会下载镜像和依赖，无需在本机安装 Go、Node.js 或手动创建 `.env`。没有 Make 时，在仓库根目录执行以下等价命令。

```bash
docker compose -f docker-compose.dev.yml up -d --build --wait --wait-timeout 420
```

命令会等待登录页和数据库初始化就绪。本地端口仅绑定 `127.0.0.1`，以下地址使用默认端口。

| 服务 | 地址 |
|:---|:---|
| Web（`DEV_FRONTEND_PORT`） | <http://localhost:3000> |
| 后端 API（`DEV_BACKEND_PORT`） | <http://localhost:8090> |
| PostgreSQL（`DEV_POSTGRES_PORT`） | `127.0.0.1:55432` |
| Redis（`DEV_REDIS_PORT`） | `127.0.0.1:6379` |
| Swagger | <http://localhost:8090/swagger/index.html> |
| MinIO Console (`storage`) | <http://localhost:9001> |

**首次登录**。打开 [本地登录页](http://localhost:3000/login)，使用本地开发账号。

```text
用户名：admin
密码：dev12345678!
```

该账号只用于本地开发，口令是 `docker-compose.dev.yml` 中 `ADMIN_PASSWORD` 的默认值；若你在 `.env` 里自定义了 `ADMIN_PASSWORD`，首次初始化会使用该值。已有数据卷的密码不会随配置修改而重置。生产环境的管理员密码由 `.env.prod` 中的 `ADMIN_PASSWORD` 决定（初始化容器 `itsm-init` 首次启动时写入），请以你自己的 `.env.prod` 为准，不要使用任何文档示例密码。任何可被其他人访问的部署都必须先修改管理员密码、`JWT_SECRET`、数据库、Redis 和对象存储凭据。

### 验证启动结果

```bash
make dev-status
make dev-health
```

健康检查会从前端容器访问登录页和同源 API。看到 `OK /login + /api/v1/readyz` 表示两项检查都通过。没有 Make 时，可执行以下命令。

```bash
docker compose -f docker-compose.dev.yml ps -a
docker compose -f docker-compose.dev.yml exec -T itsm-frontend node scripts/dev-ready.mjs
```

| 现象 | 处理方式 |
|:---|:---|
| `itsm-init` 显示 `Exited (0)` | 初始化已完成。它只运行一次，其他四个服务应保持运行。 |
| 启动超时或健康检查失败 | 用 `make dev-logs` 查看日志，按 Ctrl+C 退出日志跟踪。修复原因后重新执行启动命令。 |
| 端口被占用 | 在根目录 `.env` 中修改上表对应端口并重新启动。例如设置 `DEV_FRONTEND_PORT=3100` 后访问 `http://localhost:3100/login`。 |
| 登录后列表为空 | 新装环境只创建基础配置。可以直接建单，也可以按下文导入演示数据。 |

日常停止使用 `make dev-stop-docker`，下次启动保留数据。**`make dev-clean` 会删除本地数据库和对象存储数据**，仅在确认需要重置环境时使用。

### 创建第一张工单

1. 用开发管理员账号登录，打开[创建工单](http://localhost:3000/tickets/create)，填写标题和描述后提交。
2. 记录工单编号，在详情页依次执行「接单」「解决」「关闭」，按提示填写处理结果和关闭说明。
3. 刷新详情，确认同一编号的工单仍显示「已关闭」。如果已配置自动分派或审批，先检查当前处理人和待办，再由对应账号继续。

这条路径适合单人试用，不需要预先导入演示数据。多人流程见[验证审批与人工交付](#验证审批与人工交付)。

### 验证管理功能

- **工作流**。在「工作流管理」选择具体版本，打开设计器，保存后重新打开同一版本核对审批人和 SLA。实际任务分派仍按 BPMN 节点配置执行。批量删除确认框逐项列出流程标识和版本。
- **CMDB**。在「CI 关系管理」输入名称、资产标签或序列号，选择根配置项。搜索只改变候选，选中后才切换关系视图。相同名称可通过 ID 区分。
- **系统与组织**。配置页只提交修改过的字段。SMTP 密码留空保留原值。查看部门负责人需要用户读取权限，新增、编辑、删除部门分别由后端独立授权。
- **角色与租户**。仅具备权限目录读取权时可查权限码，查看角色授权还需 `role:read`。租户总数对应当前筛选，状态统计只计算本页。普通租户管理员只能查询本租户。

工作流、部门负责人和系统配置目录每次最多读取 50 页，每页 100 条。超出限制时页面会提示加载失败，避免用不完整数据生成选项或统计。

### 验证审批与人工交付

新装环境的管理员账号可以建单。多人评审需要独立账号。请在本地测试环境创建测试用户，分别登录验证以下流程。

1. **问题转知识**。在问题详情补充根因或解决方案，打开「知识沉淀」并生成草稿。点击「查看」并提交评审。由另一名有知识读写权限的用户打开「知识审核」批准。重新打开问题详情，应显示「已发布」。作者不能自审。
2. **服务请求审批**。默认三级审批依次需要主管（`manager`）、IT 管理员（`it_admin`）和安全管理员（`security_admin`）。为每一级配置申请人以外的在职审批人。自定义流程按实际审批链配置。提交需要审批的服务后，由各级审批人打开「目录审批」核对申请理由并批准。
3. **人工交付**。选择类型为 `custom` 的服务。审批结束后，由具备请求写权限且可查看该请求的服务台处理人或管理员打开「服务请求」详情，点击「开始人工履约」。实际办妥后再点击「确认已交付」。申请人可在「我的请求」查看结果。交付确认不可撤回。

### （可选）填充演示数据（需本机 Go）

空系统只有功能模板，没有业务记录。执行以下命令可播种一套演示数据
（8 条事件、2 个问题、3 个变更、5 篇知识库文章），方便快速了解各模块的实际使用效果：

```bash
make dev-seed-demo   # 幂等，可重复执行
```

演示数据使用 `INC-DEMO-xxxx` / `PRB-DEMO-xxxx` / `CHG-DEMO-xxxx` 固定编号，
覆盖事件生命周期各状态（new → escalated → closed）。生产部署**不会**预置这些虚构记录。

### 本机热更新开发

修改源码时使用此模式。准备好 Make、Go 1.26.12、Node.js 22 及以上版本和 npm。如果之前启动了整套 Docker 环境，先运行 `make dev-stop` 释放 8090 和 3000 端口，已有数据会保留。两个终端都从仓库根目录开始。

```bash
# 终端一
make dev-start-local
make dev-run-api
```

```bash
# 终端二
cd itsm-frontend
npm ci --legacy-peer-deps
ITSM_BACKEND_URL=http://127.0.0.1:8090 npm run dev -- --hostname 127.0.0.1
```

如果锁文件指定的镜像站下载超时，可在 `itsm-frontend` 目录用下面的命令重试安装。它只对本次安装使用 npm 官方源。

```bash
npm ci --legacy-peer-deps --prefer-offline --registry=https://registry.npmjs.org --replace-registry-host=always --fetch-timeout=600000
```

第一步会等待 PostgreSQL、Redis 和初始化任务完成。后端从 Compose 读取数据库和缓存实际映射的端口。[就绪接口](http://127.0.0.1:8090/api/v1/readyz) 返回 `"ready":true` 后，打开[登录页](http://127.0.0.1:3000/login)。Next.js 会自动刷新，修改 Go 代码后需重新运行 `make dev-run-api`。停止时在两个终端分别按 Ctrl+C，再从根目录运行 `make dev-stop`。

本机模式、PostgreSQL 17/pgvector 和代理排查见[本地开发命令](./docs/dev-commands-reference.md)。

### 可选 AI 与监控组件

基础开发栈不会强制启动 Ollama 和监控组件：

```bash
# MinIO
docker compose -f docker-compose.dev.yml --profile storage up -d minio

# Guidance + Ollama
docker compose -f docker-compose.dev.yml \
  --profile ai up -d

# Prometheus + Grafana
docker compose -f docker-compose.dev.yml \
  --profile monitoring up -d
```

没有可用模型时，ITIL 主流程应保持运行；AI 能力必须按配置降级。

## 使用示例

### API 调用示例

准备 Bash、curl 和 jq，在本机开发环境执行。每次运行会创建一张工单和一条变更草稿。复制输出中的 `ticketNumber`，就能在工单列表中查找并继续处理。

```bash
(
set -eo pipefail
cookies=$(mktemp)
trap 'rm -f "$cookies"' EXIT
# 1. 登录并保存 HttpOnly 会话 Cookie（示例账号仅限本地开发）
curl -fsS -X POST http://localhost:8090/api/v1/auth/login \
  -H "Content-Type: application/json" \
  -c "$cookies" \
  -d '{"username":"admin","password":"dev12345678!"}' | jq -e '{code,message} | select(.code == 0)'

# 登录响应不向 JavaScript 暴露 access token。
# 写操作还需要双提交 CSRF token；以下示例需要 jq。
CSRF_TOKEN=$(curl -fsS -b "$cookies" -c "$cookies" \
  http://localhost:8090/api/v1/csrf-token | jq -er '.data.csrfToken')

# 2. 按编码查找当前租户的「其他工单」类型
TICKET_TYPE_ID=$(curl -fsS "http://localhost:8090/api/v1/ticket-types?status=active&page=1&pageSize=100" \
  -b "$cookies" | jq -er '.data.items[] | select(.code == "general") | .id')

# 3. 创建通用工单
curl -fsS -X POST http://localhost:8090/api/v1/tickets \
  -H "Content-Type: application/json" \
  -H "X-CSRF-Token: $CSRF_TOKEN" \
  -b "$cookies" \
  -d '{
    "title": "打印机无法使用",
    "description": "3楼会议室打印机故障",
    "priority": "medium",
    "ticketTypeId": '"$TICKET_TYPE_ID"',
    "formFields": {}
  }' | jq -e 'select(.code == 0) | .data | {id,ticketNumber,status}'

# 4. 查询工单列表
curl -fsS -X GET "http://localhost:8090/api/v1/tickets?page=1&pageSize=10" \
  -b "$cookies" | jq -e 'select(.code == 0) | .data | {total, tickets: [.items[].ticketNumber]}'

# 5. 创建变更请求
curl -fsS -X POST http://localhost:8090/api/v1/changes \
  -H "Content-Type: application/json" \
  -H "X-CSRF-Token: $CSRF_TOKEN" \
  -b "$cookies" \
  -d '{
    "title": "数据库升级计划",
    "description": "PostgreSQL 14 升级到 16",
    "type": "standard",
    "riskLevel": "medium",
    "implementationPlan": "采用蓝绿部署"
  }' | jq -e 'select(.code == 0) | .data | {changeNumber,status}'

# 6. 查询 SLA 策略（正式路由；/sla/policies 为兼容旧路径）
curl -fsS -X GET "http://localhost:8090/api/v1/sla/definitions?page=1&pageSize=20" \
  -b "$cookies" | jq -e 'select(.code == 0) | .data | {total}'
)
```

### 工业服务模板

完成平台初始化后，可为指定租户安装工业设备与维修工单配置。安装、角色分配、升级和停用见 [工业模板运维说明](docs/product/cloudmesh-industrial-service-gap-analysis.md#ind-002-运维说明)。

### 常用开发命令

```bash
# 完成本机环境初始化后，在仓库根目录按需单独执行
make dev-run-api
(cd itsm-backend && go test ./...)
(cd itsm-backend && go build -o itsm-backend .)
make entgen
make entgen-check
make entgen-verify
(cd itsm-frontend && npm ci --legacy-peer-deps)
(cd itsm-frontend && npm run build)

# 查看 API 文档
open http://localhost:8090/swagger/index.html
```

### 通过 MCP 接入（Agent 直接操作 ITSM）

`itsm-cli/bin/itsm-mcp.js` 是一个零依赖的 MCP server（stdio / JSON-RPC），把 **353 条命令**暴露给 WorkBuddy、Claude Desktop 等客户端：**27 个精选工具** + `itsm_discover`/`itsm_describe`/`itsm_call` 覆盖全部命令，高风险写操作需显式确认，列表默认裁剪到 50 条（`meta` 里带 `total` 与 `truncated`，需要更多请用 `limit`/`pageSize` 分页取）。

> 上面的命令数与工具数以 `node itsm-cli/bin/itsm.js --json schema | jq .data.count` 和 `node itsm-cli/bin/itsm-mcp.js --describe` 的实测输出为准——两者随路由增加而变化，本文档不逐条列举。

```json
{
  "mcpServers": {
    "itsm": {
      "command": "node",
      "args": ["/path/to/itsm/itsm-cli/bin/itsm-mcp.js"],
      "env": { "ITSM_BASE_URL": "http://localhost:8090" }
    }
  }
}
```

启动方式、安全模型、工具清单与排障见 [ITSM MCP Server](./docs/tools/itsm-mcp.md)。

### 常见场景

| 场景 | 操作 |
|:---|:---|
| 创建租户 | `POST /api/v1/tenants` 创建租户后，可在该租户下创建用户 |
| 配置 SLA | 通过 `POST /api/v1/sla/definitions` 创建 SLA 策略，用 `conditions` 按优先级等条件绑定 |
| 设计工作流 | 在前端「工作流」模块设计 BPMN 流程，绑定到业务对象 |
| 管理 CMDB | 通过 `POST /api/v1/cmdb/cis` 创建配置项，建立 CI 关系 |
| 知识库检索 | `POST /api/v1/knowledge/search` 搜索知识文章 |
| 接入外部告警 | 配置 `ALERT_SOURCE_CONFIG` 后，通过 `POST /api/v1/alerts/sources/:source/ingest` 接收告警 Webhook |

完整 API 文档见 [API 参考](./docs/api-reference.md)。

## 核心业务流程

```mermaid
flowchart LR
    A[告警或报障] --> B[事件]
    B --> C[关联 CI 与影响范围]
    C --> D[SLA 与 BPMN]
    D --> E[处理与恢复]
    E --> F[问题 / Known Error / 知识]
    C --> G[受控变更]
    G --> H[风险与审批]
    H --> I[实施 / 验证 / 回滚 / PIR]
```

四条主要验收旅程：

1. **事件管理**：报障 → 事件 → CI 关联 → SLA → 流程 → 恢复 → 审计
2. **问题管理**：重复事件 → 问题 → Known Error → 知识发布 → RAG
3. **变更管理**：变更 → 影响分析 → 风险 → 审批 → 实施/回滚 → PIR
4. **服务请求**：目录 → 请求 → 三级审批 → 交付 → CI 创建或变更

第 4 条的验收口径值得展开（这是最容易"看起来能跑、实际卡住"的一段）：

- **审批入口是有条件的**。请求详情页是否出现「通过/拒绝」，由服务端按「当前登录用户是否落在当前级审批人集合内」判定并随响应下发；发起人本人和不属于该级审批人的账号不会看到审批按钮。
- **越权调用会拿到可行动结论**。非本级审批人直接调审批端点返回 `403` 与原因（如「当前用户不是该任务的审批人或候选人，请确认审批节点配置的审批人」），而不是无信息量的服务端错误。
- **审批人是解析出来的，不是默认填的**。审批计划按步骤角色（主管 / IT / 安全）在租户内解析候选审批人并剔除发起人；解析不到时会退回超级管理员兜底并记录告警，因此租户里必须真的配有对应角色的用户。
- **交付失败要给出下一步**。交付任务落到 `failed` 时，`errorMessage` 说明是参数缺失、凭据未配置还是云侧拒绝，可据此修配置后重试或人工接管，而不是笼统的"操作失败"。

## 可靠执行架构

生产环境使用同一后端镜像的三个进程角色：

- `itsm-init`：执行数据库迁移和初始化
- `ITSM_PROCESS_MODE=api`：提供 HTTP/WebSocket 服务
- `ITSM_PROCESS_MODE=worker`：执行异步任务（工作流、SLA 检查、通知、索引等）

```mermaid
flowchart TB
    UI[Next.js Web / Open API] --> API[Go / Gin API]
    API --> DOMAIN[ITIL 领域服务]
    DOMAIN --> TX[(业务数据 + Operational Command)]
    TX --> WORKER[Lease + Heartbeat Worker]
    WORKER --> BPMN[BPMN]
    WORKER --> NOTICE[站内通知 / 企业连接器]
    WORKER --> FUTURE[AI / CMDB 同步 / 索引]
    DOMAIN --> AUDIT[(审计与历史)]
    API --> REDIS[(Redis)]
    API --> OBJECT[(MinIO / S3)]
```

关键异步操作（工作流启动、通知发送、SLA 违规等）通过事务 + outbox 模式保证可靠性，支持重试、死信和投递审计。

## 插件化集成

系统通过连接器框架对接外部系统，支持配置驱动注册：

| 扩展点 | 当前实现 | 配置方式 |
|:---|:---|:---|
| 告警源 | 通用 Webhook（支持 Prometheus Alertmanager、PagerDuty 等） | `ALERT_SOURCE_CONFIG` 指向 YAML |
| 向量存储 | Milvus、Qdrant、PGVector，以及内存关键词后备 | `VECTOR_STORE_CONFIG` 指向 YAML 或内联配置 |

> 未配置向量存储时，默认使用内存关键词检索，重启后数据丢失，不适合生产环境独立使用。

### 告警源接入

配置 YAML 声明告警源、字段映射和 Webhook 签名参数。仓库提供 Prometheus Alertmanager 示例：

```bash
cd itsm-backend
export ALERT_SOURCE_CONFIG=etc/alert-sources/prometheus-alertmanager.yaml
```

接入端点：`POST /api/v1/alerts/sources/:source/ingest`（需要认证和 `alert:write` 权限）。

### 向量存储配置

```bash
cd itsm-backend
cp etc/vector-store/config.yaml.example etc/vector-store/config.yaml
export VECTOR_STORE_CONFIG=etc/vector-store/config.yaml
```

配置支持 `${ENV_VAR}` 展开。启用 `fallback: true` 后，主存储不可用时会自动回退到关键词检索。

## 界面预览

工单是服务台的主入口：列表页把状态、优先级、SLA 倒计时、处理人和行内操作收在同一屏，
支持列表/看板/分析三种视图切换与批量分派。

![工单管理](./docs/images/02-工单管理.png)

| 事件与问题 | 变更与 CMDB |
|:---:|:---:|
| ![事件管理](./docs/images/03-事件管理.png) | ![变更管理](./docs/images/06-变更管理.png) |
| ![问题管理](./docs/images/04-问题管理.png) | ![CMDB](./docs/images/08-cmdb.png) |

| 服务目录与知识 | 工作流与权限 |
|:---:|:---:|
| ![服务目录](./docs/images/09-服务目录.png) | ![工作流](./docs/images/11-工作流.png) |
| ![知识库](./docs/images/10-知识库.png) | ![角色管理](./docs/images/12-角色管理.png) |

## 技术栈与仓库结构

| 层 | 技术 |
|:---|:---|
| 后端 | Go 1.25.13、Gin、Ent、PostgreSQL、Redis |
| 前端 | Next.js 15.5、React 19、TypeScript 6、Ant Design 6、Tailwind CSS |
| 工作流 | BPMN 2.0、流程定义/实例/任务/变量/历史 |
| AI/RAG | LLM Gateway、pgvector、OpenAI/兼容接口、Ollama 可选 |
| 交付 | Docker Compose、GHCR、GitHub Actions、Prometheus/Grafana 可选 |

```text
itsm/
├── itsm-backend/     # Go API、领域服务、Ent Schema、Worker
├── itsm-frontend/    # Next.js 管理端、服务台与用户门户
├── itsm-ai-service/  # AI/RAG 辅助服务
├── itsm-agent/       # Agent 扩展
├── itsm-skill/       # Skill 扩展
├── itsm-cli/         # CLI + Agent 协议 + MCP Server
├── docs/             # 产品、架构、开发、部署、测试文档
├── scripts/          # 开发、生产、发布与诊断脚本
└── monitoring/       # Prometheus/Grafana 配置
```

后端是业务规则、权限、租户隔离、工作流执行和审计的事实来源；前端不复制生命周期规则。

## 开发与测试

```bash
# 后端
cd itsm-backend
GOTOOLCHAIN=auto go test ./...
GOTOOLCHAIN=auto go vet ./...

# 前端
cd ../itsm-frontend
npm ci --legacy-peer-deps
npm run type-check
npm test

# 根目录工程契约
cd ..
make check-contracts

# 会写业务数据的 e2e（建用户/建工单/权限夹具）一律对着一次性隔离栈跑，
# 不对常驻栈跑：up 会用 canary 写路径证明前端代理确实落在本栈数据库上，
# 证明不成立时 Playwright 侧守卫直接拒绝运行。
eval "$(scripts/e2e-isolated-stack.sh up --print-env)"   # 起栈并把测试环境变量（含 E2E_RUN_ID）注入当前 shell
cd itsm-frontend && npm run test:e2e:roles               # 用上面的环境变量跑夹具
cd .. && scripts/e2e-isolated-stack.sh down              # 拆栈（含本栈卷）并删除证明文件；换了 shell 需显式 E2E_RUN_ID=<运行号>

# 业务流程回归（需先启动开发环境；覆盖事件/问题全生命周期、变更拒绝路径、
# 状态机负例、伪造 token 负例与通知/仪表盘联动，共 26 项断言）
python3 output/dev_business_flow_test.py
```

端口被占用时，可通过 `E2E_FRONTEND_URL=http://127.0.0.1:23196` 和 `E2E_BACKEND_URL=http://127.0.0.1:28196` 指定备用端口。

详细分层、测试策略和 E2E 用法见[本地开发命令](./docs/dev-commands-reference.md)（隔离栈见 §2.5）和[测试指南](./docs/testing/README.md)。

## 生产部署

支持三种部署模式：

- **private**：私有化部署，单企业使用
- **saas**：多租户 SaaS，平台托管
- **saas_msp**：SaaS + MSP，平台与服务商协同

```bash
make prod-init        # 生成生产配置
# 编辑 .env.prod，修改密码、JWT、域名等
make fresh-install-gate  # 交付前空卷首装自检：migrate+seed 链路必须通，账本/流程模板/绑定不变量必须成立
make prod-deploy      # 部署
make prod-health      # 检查状态
```

上线前检查清单：

- [ ] 修改所有默认密码和密钥（`ADMIN_PASSWORD`、`JWT_SECRET`、数据库、Redis）
- [ ] 配置 TLS 证书（在网关/负载均衡器终止）
- [ ] 执行数据库迁移和备份恢复演练
- [ ] 验证租户隔离和 RBAC 权限
- [ ] 测试容量、故障恢复和死信重放
- [ ] 验收 CMDB、AI、连接器等已启用模块

> 不要把开发默认配置用于生产。详细步骤见[生产就绪计划](./docs/delivery/production-readiness-program.md)和[运维手册](./docs/delivery/production-initialization.md)。

## 文档导航

| 文档 | 用途 |
|:---|:---|
| [文档中心](./docs/README.md) | 按角色和主题查找资料 |
| [开源产品能力说明](./docs/product/open-source-release-capability.md) | 角色、业务闭环、成熟度、限制与验收入口 |
| [商业能力契约](./docs/product/itsm-commercial-capability-contract.md) | 能力成熟度、商业 MVP 和非目标 |
| [商业化架构](./docs/architecture/commercial-ready-architecture.md) | 生产级总体架构 |
| [CMDB 商业 MVP](./docs/product/cmdb-commercial-mvp.md) | CMDB 可用/预览边界和验收门槛 |
| [Outbox 架构](./docs/architecture/operational-command-outbox.md) | 可靠异步执行规范 |
| [API 参考](./docs/api-reference.md) | HTTP 接口文档 |
| [本地开发命令](./docs/dev-commands-reference.md) | 开发命令、调试与故障排查 |
| [测试指南](./docs/testing/README.md) | 单元、集成、契约和 E2E 测试 |
| [Roadmap](./ROADMAP.md) | 当前迭代方向唯一事实源 |
| [升级指南](./UPGRADE.md) | v1.6.x → 最新：破坏性变更、环境变量、迁移与回滚 |

## 参与贡献

欢迎提交 Issue、文档和代码。开始前请阅读 [CONTRIBUTING.md](./CONTRIBUTING.md)。

### 快速贡献流程

```bash
# 1. Fork 并克隆仓库
git clone https://github.com/heidsoft/itsm.git
cd itsm

# 2. 创建功能分支
git checkout -b feature/your-feature

# 3. 安装开发环境
make dev-start-docker

# 4. 开发并测试
# 后端：cd itsm-backend && go test ./...
# 前端：cd itsm-frontend && npm test

# 5. 提交（使用 Conventional Commits）
# 显式挑选文件，不要用 git add . / git add -A 一键暂存
git add itsm-backend/handlers/incident/service.go
git commit -m "feat: describe your change"

# 6. 推送并创建 PR
git push origin feature/your-feature
```

### 贡献方式

| 方式 | 说明 |
|:---|:---|
| 🐛 报告 Bug | 使用 [GitHub Issues](https://github.com/heidsoft/itsm/issues/new) |
| 💡 提出功能 | 在 [Discussions](https://github.com/heidsoft/itsm/discussions) 中讨论 |
| 📖 完善文档 | 提交文档改进 PR |
| 🔧 提交代码 | 通过 Pull Request 贡献代码 |
| 👀 代码审查 | 参与 PR 审查 |

### 贡献要求

代码风格（ESLint + gofmt）、提交信息规范、测试要求与 PR 流程见 [CONTRIBUTING.md](./CONTRIBUTING.md)；PR 需通过全部 CI 检查才会合并。

提交前请显式挑选文件，并确认暂存区不含密码、密钥或 token 等凭据（`git add .` / `git add -A` 容易把本地凭据文件一并暂存）。

- [查看贡献者](https://github.com/heidsoft/itsm/graphs/contributors)

## 社区与联系

ITSM 是社区驱动的开源项目，欢迎所有关注、使用与贡献的朋友加入：

- 🤝 **社区主交流区**：[GitHub Discussions](https://github.com/heidsoft/itsm/discussions)（公告 / 问答 / Show and tell）
- 🐛 **问题反馈**：[Issues](https://github.com/heidsoft/itsm/issues)
- 🌐 **官网 / 博客**：[cloudmesh.top](https://cloudmesh.top)
- 📱 **微信公众号**：「云与数字化」（AI / 云原生 / ITSM 实践分享）
- 📖 **社区与联系文档**：[COMMUNITY.md](./COMMUNITY.md)（含沟通渠道、参与方式与 Star 致谢名单）

## License

本项目采用 [Apache License 2.0](./LICENSE)。允许商业使用、修改和分发；使用时请遵守许可证和 [NOTICE](./NOTICE) 要求。

<div align="center">

[GitHub](https://github.com/heidsoft/itsm) · [Issues](https://github.com/heidsoft/itsm/issues) · [Discussions](https://github.com/heidsoft/itsm/discussions)

如果这个项目对你有帮助，欢迎 Star、试用并反馈真实场景。

</div>
