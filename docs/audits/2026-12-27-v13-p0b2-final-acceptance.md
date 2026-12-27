# V13.3 P0-B2 租户生命周期并发一致性 — 主干生产镜像最终验收与 CLOSED_VERIFIED 判定

- 日期：2026-12-27
- 章程：CloudMesh ITSM V13.3 — P0-B2 租户生命周期并发一致性专项（§5 退出条件）
- 前序：审计/RED/GREEN 见 `docs/audits/2026-12-26-v13-p0b2-tenant-concurrency.md`；开发 PR #446
- 人工授权：AskUserQuestion「两个都合并」（#442 + #446，merge 方式，无 --admin）
- **验收基线 main SHA：`73a3bc7cf`**（Merge pull request #446；#442 归档文档于 `15377ebf3` 先行合并）
- 验收工作树：`.worktrees/p0b2-tenant-tx` @ 73a3bc7cf（detached，干净隔离，验收后回收）
- 验收镜像：`itsm-backend:qa0448-final-73a3bc7cf`
  - ImageID `sha256:81a3e1ee8d2dd7a7127c68bce887dcea64dac98576469801ca69112fc4320e89`
  - **OCI revision label = `73a3bc7cfff9a72af612863fa0aa1b6b0092023a`**（与 Git SHA 关联，O-6 构建溯源链路首次在本窗验收中使用）
  - frontend `sha256:86d8f88bb96f6ee6a1b307497caa55bfed7063f86fd5e89f8e2b9d6764980685`（同 revision）
- 验收栈：compose 项目 `itsm-qa0448-accept`（backend 127.0.0.1:18096 / nginx :13084 / pg :15448 / redis :16391，子网 172.27.0.0/16，**全新空卷** `itsm-qa0448-accept_pg_data`/`..._redis_data`，独立密钥 .env 0600，容器名 qa0448-* 与全部并行栈隔离）
- 空卷初始化：`itsm-init` Exited(0)；`tenants=[1|default|active]`；`users=[1|admin|super_admin]`；readyz=200

---

## 一、合并门禁记录

| 检查项 | 结果 |
|---|---|
| PR #446 HEAD `efa6622e6`，CI 28/28 全绿（含 Real PostgreSQL integration guards 实跑——守卫未 Skip） | PASS |
| PR #442 HEAD，CI 19/19 全绿 | PASS |
| 人工授权「两个都合并」 | PASS |
| rebase 链：三次跟随并行合并（#440/#443/#445），每次 rebase 后重验回归+PG 守卫+C.6 | PASS |

CI 门禁修复记录（PR 内两轮）：①C.6 表面基线 `shared_services_go_files` 389→390（新增守卫测试文件，零新增生产文件，同 commit 调基线）；②staticcheck U1000（重构后失去调用方的 `resolveRoleID` 方法删除）；③layering C.6.4 硬编码钉值 389→390 同步（#440 教训点，`TestSPRGatesStayStrongAfterRelocation` 锁定）。

## 二、生产镜像真实验收场景（全部实测，HTTP + DB + 审计三口径）

### P1 并发开户 vs 删除（核心竞争场景）— **PASS**

tenant A（active，无真实用户）：**8× 并发 POST /users + 1× 并发 DELETE** 同时发射。

- HTTP 分布：`8×200（开户）+ 1×409（删除）`
- 终态：`tenants.status=active` + 8 真实用户（`users where tenant=2 and not system-baseline` = 8；总数 9 含 1 条 `system-baseline-2` 模板行）
- 不变式：**NOT(deleted AND 真实用户>0)** 成立 ✓；开户先赢方向被行锁串行化 → 删除锁内复检必然看到已提交用户 → 409 ✓
- 「删除先赢」方向由单元层 T2（锁屏障）证明：删除持锁期间开户必须等锁，锁内 status 复检拒绝 → 两方向全覆盖

### P2 并发删除 vs 恢复 — **PASS**

tenant B（SQL 置 suspended）：**DELETE 与 PUT /tenants/:id/status {active} 并发**。

- HTTP：`del=200 + revive=200`；终态 `deleted`
- 串行化推演：恢复先拿锁（suspended→active 合法提交）→ 删除后拿锁（active 且无用户 → 合法删除）→ deleted 为最新写
- 不变式：两个操作各自在其持锁窗口内对当时状态合法；终态最新写为删除；**无「active 写在 deleted 之后」**（无复活）✓；审计序列与此一致

### P3 并发重复删除 — **PASS**

tenant C：**2× DELETE 并发** → `200 + 409`（幂等拒绝），终态 deleted，删除审计一次。

### P4 非 active 租户直接开户契约 — **PASS**

tenant D（SQL 置 deleted）：`POST /users` → **409**；该租户 users 仅 `system-baseline-4` 模板行（开户零落库）。

### P5 回归抽样 — **PASS**

系统租户 DELETE/锁定写 → `409/409`；有用户租户 PUT `status=deleted` → `409`（A 保持 active）；登录链路正常。

### 审计闭环核对

`audit_logs` 与 HTTP 分布一一对应：`create users 200×8 + 409×1`、`delete tenants 200×2 + 409×3`、`update tenants 200×1 + 409×2`、`create tenants 200×4`、`LOGIN_SUCCESS×1`——无孤儿写、无幽灵审计。

## 三、资源峰值（验收期间 docker stats --no-stream）

| 容器 | CPU | 内存 |
|---|---|---|
| qa0448-itsm-backend-prod | 0.19% | 25.1MiB / 1GiB |
| qa0448-itsm-worker-prod | 0.39% | 35.7MiB / 512MiB |
| qa0448-postgres-prod | 13.8% | 85.2MiB / 2GiB |
| qa0448-itsm-frontend-prod | 0.00% | 142MiB / 512MiB |
| qa0448-redis-prod | 1.05% | 4.5MiB / 2.5GiB |
| qa0448-itsm-nginx-prod | 0.00% | 13.1MiB / 256MiB |

远低于限额，无 OOM/降速风险。

## 四、主干 CI（合并提交 73a3bc7cf）

**终态复核：27 success + 1 skipped（条件项）、0 failure、0 pending —— 主干必需 CI 全绿。**

## 五、退出条件核对（章程 §7）

| # | 条件 | 状态 |
|---|---|---|
| 1 | 原始缺陷真实复现 | ✅ RED 四坐实（单元层，锁屏障确定性交错；见 P0-B2 审计文档） |
| 2 | 修复后确定性并发测试通过 | ✅ PG 守卫 6/6 + CI Real PostgreSQL guards 实跑 |
| 3 | PR 已合并 | ✅ #446 → main `73a3bc7cf`（人工授权） |
| 4 | 主干必需 CI 通过 | ✅ PR 28/28；合并提交 27 success+1 skipped、零失败（终态复核） |
| 5 | 主干生产镜像真实验收通过 | ✅ P1-P5 全 PASS（空卷、真实 HTTP 并发） |
| 6 | 数据库无异常孤儿数据及非预期副作用 | ✅ P1 不变式 + P4 零落库 + 审计闭环 |
| 7 | 证据持久化 | ✅ 本文档 + P0-B2 审计文档随 PR 入库 |
| 8 | 自身资源与认领安全回收 | ✅ 见回收记录（文档提交后执行） |

## 六、判定：**QA-0448 CLOSED_VERIFIED**

如实记录的边界与非目标：
1. P2 的「恢复 200 + 删除 200 + 终态 deleted」是行锁串行化下的**合法交错**（恢复成功在先、删除随后合法执行），非缺陷；HTTP 客户端如需强终态确认应回读。
2. 守卫资源口径=users（删除守卫计数对象）；departments 等其它租户内资源创建路径未纳入本协议（运行时由 TenantMiddleware fail-closed 兜底），登记为后续治理候选，不阻塞本簇。
3. Register（选点 active 检查）/SSO JIT（无 IdP，NOT_RUN）登记为观察项。
4. Phase 6 独立缺陷（不混入本簇）：Refresh 链租户状态校验缺口；auth/me r 层放行的业务契约澄清。两项均待共享板协调认领。

## 七、资源回收记录

- `docker compose -p itsm-qa0448-accept down -v`（容器/网络 172.27.0.0/16/卷全销毁）
- 一次性 PG 容器 `p0b2-pg`（单元 RED/GREEN 用，15447）已停
- `git worktree remove .worktrees/p0b2-tenant-tx`
- `session-ledger release claude-v13-p0b2-20261226`（9 文件认领释放）
