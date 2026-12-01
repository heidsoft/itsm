# CloudMesh ITSM 全新构建、部署与端到端验收报告

- RUN_ID: `qa-20261125-225107`
- 执行时间: 2026-11-25 22:51 → 2026-11-26 00:26 CST（约 95 分钟）
- 测试源码版本: **HEAD `7ac67852977932b971c49f693fec6d52e5b47a9b`**（= origin/main, 0/0）+ QA-001 本地修复补丁
- 目标版本: **v1.6.72**（未打 tag / 未 push / 未宣称 GA）
- 环境: macOS 26.7.1 Intel x86_64 / Docker 29.6.1 / Compose v5.2.0 / Docker VM 6.2GiB

## 一、验收结论

**结论：具备本地交付条件（CONDITIONAL PASS）** —— 核心构建/部署/功能/权限/性能全部通过，1 个 P1 缺陷（QA-001）已在本次验收中修复并回归验证，但修复补丁尚未提交到仓库、后端镜像走了交叉编译兜底路径，两项需人工确认后才可正式发布。

## 二、执行统计（严格区分状态，未执行不计入通过率）

| 测试套件 | 结果 | 说明 |
|:--|:--|:--|
| 环境发现 / 资源归属 | PASS | 全程实测，无假设 |
| 代码基线确认 | PASS | HEAD==origin/main；纯 HEAD 隔离树 |
| 安全边界清理 | PASS | 仅清本项目 build cache 19.47GB |
| 三镜像构建 | PASS* | 前端/AI 标准构建；后端交叉编译兜底（披露见下） |
| 全新安装基线 | PASS | init exit 0；180 表/1 租户/1 admin/20 角色/173 权限/101 菜单 |
| 健康检查 | PASS | readyz/health/version/nginx 全 200；8 容器健康 |
| 黑盒功能冒烟 | PASS | 75 PASS / 3 WARN / 0 FAIL（WARN=刻意能力边界） |
| 部署后验收 | PASS* | 21 PASS / 1 FAIL（FAIL=验收脚本硬编码生产容器名，脚本缺陷） |
| 菜单逐模块矩阵 | PASS | 99 菜单 / 99 页 / 99 API / 0 FAIL |
| 权限+异常补充测试 | PASS | 10/10 |
| 多租户隔离 | PASS | 10/10（跨租户读写被后端拒绝） |
| 浏览器 E2E（真实 Chrome） | PASS | 10 页真实访问全 200、无 pageerror；WS 单独验证正常 |
| 异常恢复 | PASS | 后端重启 8s 恢复、数据零丢失 |
| 性能基线 | PASS | API P50=11.7ms/P95=13.6ms/P99=14ms |
| 文档门禁 docs-gate | PASS | 8 total / 0 failed |

## 三、缺陷清单

| ID | 等级 | 问题 | 状态 |
|:--|:--|:--|:--|
| QA-001 | **P1** | 全新无缓存前端构建崩溃：`RecentVisitTracker`（调用 useUserMenusQuery）位于 QueryProvider 之外，SSG 预渲染 148 页时无 QueryClient context 报错 | **已修复+回归**：移入 QueryProvider 子树；重建后 148/148 页通过 |
| QA-002 | 归因:测试脚本 | 快速切换 10 页时 WS 握手 403（一次性票据 TTL 30s + 页面跳转竞态） | 非产品缺陷：单页稳定观察 3 次 WS 成功 opened |
| QA-003 | 归因:测试脚本 | 部署后验收 dead-letter 查询 FAIL | 非产品缺陷：脚本硬编码 `itsm-postgres-prod`，QA 容器名为 `itsm-qa-postgres`；手动查表正常(count=0) |
| QA-004 | P3 观察 | 登录页 console error：`refreshToken 不能为空`(400) + `auth/menus` 401（未登录态前端尝试刷新会话） | 已知边界行为，不影响登录；建议后续优化前端避免无 token 调 refresh |
| QA-005 | 归因:测试脚本 | 遗留 E2E spec（problems/smoke 等）选择器 `h1`/`.ant-table` 与实际 UI 漂移导致 FAIL；TEST_USERS 硬编码旧密码 | 非产品缺陷：应用 UI 语义化 locator 验证全部正常 |

**未解决 P0/P1：无。**

## 四、关键披露（审计链）

1. **后端镜像构建方式**：标准 `Dockerfile.prod` 容器内 go build 在 ent 包编译阶段停滞 47 分钟（6GiB VM + GOMEMLIMIT=2GiB/GOGC=50 导致 GC 抖动，宿主 swap 7.1GB/8GB thrashing）。按项目 runbook（技能 itsm-prod-redeploy 地雷 #7）转**宿主机交叉编译**（CGO_ENABLED=0 GOOS=linux GOARCH=amd64 GOMEMLIMIT=8GiB GOGC=100，11 分钟产出），再用与 Dockerfile.prod runtime 阶段**逐字一致**的临时 Dockerfile 打包。runtime 层/启动命令/健康检查/非 root 用户/文件布局完全一致；**但后端镜像非仓库 builder 阶段产出，特此披露**。
2. **VERSION 一致性**：首轮构建未带 `--build-arg VERSION` 导致二进制内嵌 `dev`；运行时 `/api/v1/version` 由 `APP_VERSION=v1.6.72` 覆盖（已验证返回 v1.6.72，无漂移）。前端重建已带正确 build-arg。可追溯性以 Commit SHA + buildTime ldflags + 镜像 ID + main SHA256(746c62e9...) 保证。
3. **QA-001 补丁归属**：修复在隔离树应用，**未提交、未 push**。主树 12→22 处 WIP 为并行会话成果，全程未触碰。补丁内容见 `defect-report.md`，请人工审核后决定是否合入。
4. **测试状态边界**：NOT_RUN（未执行）= 升级环境数据兼容性测试（无授权生产数据副本）、长时间 soak test、并发压测 N+1 分析；NOT_IMPLEMENTED（产品明确未实现）= 文章评论、MSP 分配（冒烟 3 WARN 已如实保留）。

## 五、回滚方案
- 数据：QA 栈独立卷 `itsm_qa_r1_postgres_data`/`itsm_qa_r1_redis_data`，可随时删除重建；生产卷从未触碰。
- 镜像：旧 v1.6.70/71 镜像全部保留可回滚。
- 源码：QA-001 补丁为单文件改动，可 `git checkout` 回退（隔离树内）。

## 六、后续改进建议（优先级）
1. **P1**：将 QA-001 修复补丁提交合入主线，并在 CI 增加"全新无缓存构建"门禁（当前增量缓存掩盖了此类 Provider 边界缺陷）。
2. **P2**：升级前端 e2e 套件选择器到语义化 locator，替换硬编码口令，与 httpOnly cookie 认证对齐。
3. **P2**：修复 `prod-post-deploy-verify.sh` 硬编码生产容器名问题，支持 `COMPOSE_PROJECT`/容器名参数化。
4. **P3**：优化未登录态 `refreshToken 不能为空` 的 console error。
5. **环境**：为 6GiB Docker VM 场景提供官方交叉编译构建 target，避免每次全新构建卡滞。

## 七、交付物路径
`.cloudmesh/qa-runs/2026-11-25/qa-20261125-225107/`（本目录，含 environment/source-baseline/cleanup-report/build-report/image-manifest/deployment-report/test-plan/test-results/defect-report/performance-report/acceptance-report/run-manifest + screenshots/traces/logs）。所有敏感信息脱敏，未提交到 Git。
