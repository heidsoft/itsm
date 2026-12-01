# CloudMesh ITSM 全新构建、部署与端到端验收测试计划

- RUN_ID: `qa-20261125-225107`
- 生成时间: 2026-11-25 22:58 CST
- 源码基线: HEAD `7ac67852977932b971c49f693fec6d52e5b47a9b`（= origin/main，0/0）
- 目标版本: `v1.6.72`（本次构建，未打 tag / 未 push）
- 环境: macOS 26.7.1 / Intel x86_64 / 16 vCPU / 宿主 16GiB / Docker VM 6.2GiB / Docker 29.6.1 / Compose v5.2.0

## 隔离策略（最高优先级，防止污染生产/他人数据）

| 维度 | 生产栈 itsm-prod | 本次 QA 栈 itsm-qa-r1 |
|:--|:--|:--|
| 数据库 | itsm_prod | **itsm_qa_20261125**（独立空库） |
| PG 卷 | itsm_postgres_prod_data（保护） | **itsm_qa_r1_postgres_data**（新建空卷） |
| Redis 卷 | itsm_redis_prod_data（保护） | **itsm_qa_r1_redis_data**（新建空卷） |
| 网络 | itsm-prod-network | itsm-qa-r1_itsm-prod-network（独立 bridge） |
| 入口 | :80 | **:18080** |
| 后端诊断 | :8090 | **:18090** |
| PG 宿主口 | :5433 | :15433 |
| Redis 宿主口 | :6380 | :16380 |
| 源码树 | 主树（12 处 WIP） | **纯 HEAD 隔离树**（git archive） |

- 主树 12 处未提交修改（feishu/bootstrap/docs）**不进入本次构建与验收**。
- 生产命名卷、宿主机 5432/6379 进程、旧应用镜像一律不动。
- 端到端浏览器测试启用 `ITSM_E2E_ISOLATED_STACK=1` + `PLAYWRIGHT_BASE_URL=http://127.0.0.1:18080`，杜绝夹具写入生产库。

## 阶段与判据

| # | 阶段 | 状态 | 判据 |
|:--|:--|:--|:--|
| 1 | 环境发现与资源归属 | PASS | OS/架构/Docker/端口/卷/Git 全部实测记录 |
| 2 | 代码基线确认 | PASS | HEAD==origin/main；隔离树纯 HEAD |
| 3 | 安全边界清理 | PASS | 仅清本项目 build cache；数据/共享资源保留 |
| 4 | 全新无缓存构建 | IN_PROGRESS | 三镜像 `--no-cache`；记录 ID/SHA/VERSION/耗时 |
| 5 | 部署与初始化健康检查 | PENDING | init 退出码 0；容器 healthy；readyz 200 |
| 6 | API 与核心业务流程 | PENDING | 黑盒冒烟 + 部署后验收 + 菜单矩阵 |
| 7 | 浏览器端到端交互 | PENDING | 真实 Chrome 访问 :18080；采集 console/trace |
| 8 | 权限与多租户隔离 | PENDING | 后端实际拒绝为判据（非前端隐藏） |
| 9 | 异常恢复与性能 | PENDING | 受控中断；记录恢复与 P50/P95/P99 |
| 10 | 缺陷/回归/验收报告 | PENDING | 分级；报告落 .cloudmesh/qa-runs/ |

## 测试状态口径
PASS / FAIL / BLOCKED / NOT_RUN / NOT_IMPLEMENTED / NOT_APPLICABLE。未执行的测试不计入通过率。

## 敏感信息
所有凭据不落报告；`compose-config-resolved.txt` chmod 600 且不入库；QA env 仅在隔离树内。
