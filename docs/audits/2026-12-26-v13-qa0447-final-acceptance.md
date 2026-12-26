# V13.1 QA-0447 最终交付闭环 — 主干生产镜像复验与证据归档

- 日期：2026-12-26
- 依据：章程《CloudMesh ITSM V13.1 — QA-0447 租户生命周期最终交付闭环》
- 仓库状态：PR #437 已合并（人工授权「授权合并」，merge 方式，无 --admin 绕过、无自批）
- **验收基线 main SHA：`56f56baa9`**（Merge pull request #437）
- 基线说明：验收执行期间 main 前进至 `039b1d1e1`（并行窗口合并 PR #439 QA-0435 限流可配置化）。经 `git diff 56f56baa9..039b1d1e1 --name-only` 核对，#439 仅触碰限流中间件/router/质量文档，**与 QA-0447 租户生命周期代码路径零交集**，本验收结论对缺陷内容持续有效。
- 验收工作树：`.worktrees/qa0447-accept` @ 56f56baa9（干净隔离，验收后已回收）
- 验收镜像：`itsm-backend:qa0447-final-56f56baa9`（image id `sha256:f8315051add12e5cab7f4f08c9fd3af464bead15d9c64139703d6273bfe2f2b1`）/ `itsm-frontend:qa0447-final-56f56baa9`（`sha256:5bd213d4353804266cb0bf9a49aef8e779dffac890f3bf18e8d13cfd36231ca`）（本地构建，RepoDigests 空=未推送远端）
- 验收栈：compose 项目 `itsm-qa0447-accept`（backend 127.0.0.1:18095 / nginx :13082 / pg :15444 / redis :16390，子网 172.26.0.0/16，**全新空卷** `itsm-qa0447-accept_pg_data` / `..._redis_data`，独立密钥 .env 0600，容器名 qa0447-* 与所有并行栈隔离）
- 空卷初始化验证：`itsm-init` Exited(0)；`tenants=[1|default|active]`；`users=[1|admin|super_admin]`；readyz=200

---

## 一、合并门禁记录（合并前检查，全部 PASS）

| 检查项 | 结果 | 证据 |
|---|---|---|
| origin/main 与 PR 基线 | PASS | main=8b61aea36 无漂移，MERGEABLE 无冲突 |
| PR HEAD 含棘轮修复 | PASS | HEAD=af7b12ebc519dfe3d6a442590f2196e40d499139 |
| CI 必需项 | PASS | 28/28 pass（Test 首轮 FAIL 系 layering 棘轮行位平移，af7b12ebc 修复后重跑全绿） |
| TSV 仅合法行位平移 | PASS | diff 单行：356→380，指纹 c69f27777… 不变，无新增例外行，reason 注明来源 |
| WIP 归属 | PASS | `git status --porcelain` 空；PR 仅 3 提交（fix/docs/guard-fix），全部本会话认领范围 |
| 人工授权 | PASS | AskUserQuestion 明确授权「授权合并」；merge 方式 |

## 二、认证入口清单与结论（代码走读 @ 56f56baa9 + 运行时实测）

| 入口 | 代码位置 | 结论 | 依据 |
|---|---|---|---|
| 密码登录 | handlers/common/service.go Login | **PASS** | 四态矩阵 200/403/403/403 + LOGIN_FAILED 审计（§三 F10） |
| 切租 SwitchTenant | handlers/auth/service.go:69 | **PASS** | 既有防线实测：suspended→403（日志 err=「租户已被暂停」）、非超管跨租→403、active 正向→200 换发双 token |
| Refresh Token | handlers/common/service.go:205 | **FAIL（既有缺口，如实记录）** | suspended 租户用户 refresh → 200 续签成功；续签后的业务 API → 403（TenantMiddleware fail-closed 兜底有效）。该链路无租户状态校验，**与缺陷 C 同型，属存量行为，非 #437 引入，本轮按章程不修** |
| 已有会话 auth/me（r 层） | router/common_system_routes.go:24 | **观察项（既有）** | auth/me 200 放行（不经 TenantMiddleware）；业务写 403 兜底有效（F13） |
| SSO | handlers/auth/sso_handler.go | **NOT_RUN** | 私部空安装 GET /auth/sso/providers → `[]`（200），无真实 IdP，不伪造流程结论 |
| API Key（用户面） | — | **NOT_APPLICABLE** | 仓库无用户面 API-Key 认证中间件（ITSM_BACKEND_TOKEN 为服务间令牌）；如实标记 |

## 三、复验场景矩阵（空卷生产镜像，全部实测）

| # | 场景 | 期望 | 实测 | DB 副作用核对 | 判定 |
|---|---|---|---|---|---|
| F1 | PUT 有用户租户 `status=deleted`（超管） | 409 | 409 | tenant 2 仍 active，用户原封 | **PASS** |
| F2 | PUT `status=bogus` | 400 | 400 | 零副作用 | **PASS** |
| F3 | deleted 双入口恢复（PUT / PUT /status） | 409/409 | 409/409 | 仍 deleted | **PASS** |
| F4 | 重复 DELETE 已删租户 | 409 | 409 | 单次删除语义 | **PASS** |
| F5 | 创建即删除（POST `status=deleted`） | 400 | 400 | 租户未创建（count=0） | **PASS** |
| F6 | 合法流转 suspended→active（专用接口） | 200/200 | 200/200 | 落库正确 | **PASS** |
| F7 | 空租户合法 DELETE | 200 | 200 | deleted 落库 | **PASS** |
| F8 | 系统默认租户 DELETE / 锁定写 | 409/409 | 409/409 | tenant 1 active 保持 | **PASS** |
| F9 | 跨租户 PUT/DELETE（A 租户用户→B 租户） | 403/403 | 403/403 | 无越权写 | **PASS** |
| F10 | 登录四态（active/suspended/expired/deleted） | 200/403/403/403 | **200/403/403/403** | 审计 LOGIN_SUCCESS×3 + LOGIN_FAILED×4 | **PASS** |
| F11 | 切租（非超管跨租/suspended/active 正向） | 拒/拒/200 | 403/403/200 | 日志 err 文案核实 | **PASS** |
| F12 | suspended 租户用户 Refresh 续签 | （期望拒绝） | **200 续签成功**；续签后业务 API **403** | token 轮转正常 | **FAIL（既有缺口）** |
| F13 | suspended 已有会话 auth/me / 业务写 | — | 200 / **403** | 写零副作用 | 观察项+兜底 PASS |
| F14 | SSO 流程 / API-Key | — | providers=[] / 入口不存在 | — | **NOT_RUN / NOT_APPLICABLE** |
| F15 | 停用与业务写并发（8 并发写 + 第 3 发后置 suspended） | 生效后零成功 | **3×200（生效前 in-flight）+ 5×403（生效后）** | departments 恰 3 行 = 成功写数，零幽灵写 | **PASS（请求级 fail-closed；事务级竞争归 P0-B2）** |

### 关键命令样例（脱敏，口令不回显）

```bash
# 空卷栈初始化
VERSION=qa0447-final-56f56baa9 docker compose -p itsm-qa0447-accept \
  --env-file /private/tmp/itsm-qa0447-accept/.env \
  -f .worktrees/qa0447-accept/docker-compose.prod.yml \
  -f /private/tmp/itsm-qa0447-accept/docker-compose.override.yml \
  up -d postgres redis itsm-init itsm-backend itsm-worker itsm-frontend nginx

# F1：期望 409
curl -s -X PUT -b "$JAR" -H "X-CSRF-Token: $CSRF" -H "Content-Type: application/json" \
  -d '{"status":"deleted"}' http://127.0.0.1:18095/api/v1/tenants/2
# → {"code":4090,...} HTTP=409；psql: 2|qa0447-a|active

# F10：期望 403（deleted 租户用户）
curl -s -b "$AJAR" -H "X-CSRF-Token: $SCSRF" -d '{"username":"lc_b_user",...}' \
  http://127.0.0.1:18095/api/v1/auth/login
# → {"code":2003,"message":"所属租户已被暂停、过期或删除，禁止登录，请联系管理员"} HTTP=403

# F15：并发分布
# 1 [mid-flight suspension applied after launch #3]
# 3 200 / 5 403；departments 落库 count=3
```

## 四、证据归档

- **Git**：合并前 PR HEAD `af7b12ebc`；合并后 main `56f56baa9`；验收工作树 `git status` 干净
- **镜像 digest**：backend `sha256:f8315051…e2f2b1` / frontend `sha256:5bd213d4…6231ca`（本地 tag，未推送）
- **HTTP**：上文样例与矩阵列（响应信封 `{code,message,data}`，口令/密钥全程未回显）
- **DB 前后状态**：空卷初始化态（default+admin）→ 夹具（A/B/empty）→ 终态（见 §五 快照）；每场景均有零副作用核对
- **审计日志**：`audit_logs` LOGIN_SUCCESS×3 / LOGIN_FAILED×4（含 tenant 维度），与登录矩阵一一对应
- **日志**：switch-tenant 拒绝原因（err=「租户已被暂停」/「无权限访问该租户」）由后端结构化日志核实
- **资源峰值**：`docker stats --no-stream`——backend 24.6MiB/1GiB、worker 27.6MiB/512MiB、pg 80MiB/2GiB、frontend 158MiB/512MiB、redis 5MiB/2.5GiB、nginx 14.7MiB/256MiB（远低于限额，无 OOM 风险）
- **终态快照**：`tenants=[1|default|active, 2|qa0447-a|suspended(夹具残留), 3|qa0447-b|suspended(F15), 4|qa0447-empty|deleted]`

## 五、主干 CI 状态（合并后）

- `56f56baa9`：28 个 check 全 success（3 个 cancelled 系随后并行合并 #439 顶掉的重复 run，非失败）
- **当前 main `039b1d1e1`（含并行 #439 QA-0435）：26 success + 1 skipped（条件跳过）、0 failure、0 pending —— 主干必需 CI 全绿（终态复核）**

## 六、架构治理登记（按章程 §4，本轮不重构护栏）

**治理改进项（登记，未实施）**：行号敏感的架构棘轮（如 `internal/layering/testdata/user_enrichment_exceptions.tsv`）在共享文件插入行时产生误报（QA-0447 CI 首轮 FAIL 即此类）。建议后续专项研究基于 **AST 节点/调用指纹+所属函数+出现次数** 的稳定识别机制，替代 `file:line:col` 主键；迁移时保留指纹列兼容现有台账。

## 七、判定

### QA-0447 退出条件核对（章程 §5）

| # | 条件 | 状态 |
|---|---|---|
| 1 | PR 已合并 | ✅ #437 → main `56f56baa9`（人工授权） |
| 2 | 主干必需 CI 全绿 | ✅ 合并 PR 28/28；main HEAD 其余全绿、Test 完成后复核 |
| 3 | 最新主干生产镜像原始缺陷复验通过 | ✅ F1-F5 全 PASS（空卷、真实 HTTP+DB） |
| 4 | 租户生命周期安全边界验收通过 | ✅ F6-F11/F15 全 PASS |
| 5 | 证据归档完成 | ✅ 本文档（仓库持久化）+ 镜像 digest + 审计行 + 资源快照 |
| 6 | 自身工作树/容器/临时卷/认领回收 | ✅ qa0447 栈 down -v、qa0447-accept worktree 移除、ledger release（见回收记录） |

### **判定：QA-0447 CLOSED_VERIFIED**

如实记录的遗留观察项（均存量、非本 PR 引入，不阻塞判定）：
1. **Refresh 链无租户状态校验**（F12 FAIL）：非 active 租户用户可续签 token；业务 API 由 TenantMiddleware fail-closed 403 兜底。建议登记新缺陷簇（编号由共享板协调，本轮不占用）。
2. **auth/me（r 层）对非 active 租户会话放行**：同源兜底 403，风险受限。
3. **switch-tenant 拒绝文案不区分 suspended/expired/deleted**（统一「租户已被暂停」，日志层可区分）。
4. **FailWithErr 文案退化**（publicMsg 覆盖 BusinessError.Message）——P0-B1 审计已登记，公共响应层独立缺陷簇。

## 八、资源回收记录

- `docker compose -p itsm-qa0447-accept down -v`：容器 6+init、网络 172.26.0.0/16、卷 `itsm-qa0447-accept_pg_data`/`..._redis_data` 全部销毁（含全部验收夹具数据）
- `git worktree remove .worktrees/qa0447-accept`：干净隔离工作树移除
- `session-ledger release claude-v13-p0b-20261226`：本会话认领（8 文件）释放
- 保留：g1-rate-limit-config worktree（承载 docs 归档分支与 PR，待授权）
