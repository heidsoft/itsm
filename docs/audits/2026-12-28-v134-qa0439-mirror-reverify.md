# QA-0439 残留修复主干镜像复验报告——9 项全 PASS，判定 CLOSED_VERIFIED（2026-12-28）

> 复验对象：PR #460（merge `0a48e2a21`）——生命周期动作落历史记录 + 评价字段映射，收口 PR #444 §9
> 登记的 3 项 FAIL 残留。本报告按 #444 §9 同款方法（同场景、同 9 项判定）在**修复后主干生产镜像**上重跑。
> 基线：origin/main `4bdab2452`（含 #460 与 #463 QA-0441/0442/0443/0445 批次）；复验窗口 2026-12-28 早间，
> 会话 `claude-v134-qa0439-residual-20261227` 续任。

## 1. 环境与方法

| 项 | 值 |
|:---|:---|
| 镜像 | `itsm-backend:main-qa0439r2-4bdab2452`（271MB）/ `itsm-frontend:main-qa0439r2-4bdab2452`（366MB） |
| 构建方式 | clean worktree `.worktrees/qa0439r2-image`（dirty=0）+ `scripts/build-images.sh`，OCI revision 标签 `org.opencontainers.image.revision=4bdab2452…`，构建清单 `.build-manifest.txt`（O-6 生效） |
| 运行容器身份 | `qa0439r2-backend` revision label 核实 = `4bdab2452…`；`GET /version` = `main-qa0439r2-4bdab2452` |
| 隔离栈 | `itsm-qa0439r2`（compose：pgvector pg17 :55445 + redis + init + backend :18096 + worker + frontend :13084，网段 172.32.0.0/16，独立密钥 .env chmod600 不入库，容器名 qa0439r2-*） |
| 初始化 | 空卷 `itsm-init`（ITSM_BOOTSTRAP_ONLY + AUTO_MIGRATE + AUTO_SEED）→ admin 登录 → admin API 建 employee01(end_user)/agent01(agent)/租户 qa0439r2-b/agentb01（P0-B1 教训：租户夹具必须走 API） |
| 场景 | 与 #444 §9 同构：employee01 建单(high, 类型 12) → agent01 accept → escalate → resolve → employee01 close → rating(5)；SQL 注入脏 record（operator_id=99999 的 escalate + 租户 B uid=4 的 comment + 两条过去时间戳）；第二工单 6 路并发 accept（admin×3 + agent01×3） |
| 认证 | Cookie 会话模式（login 响应无 token 体，token 在 Set-Cookie `access_token`），脚本以 Bearer 头携带（Bearer 跳过 CSRF） |
| 证据 | `docs/audits/run-manifests/qa0439r2-verdict-20261228-002342.json`（步骤/ID/history 全量/DB 断言/verdicts） |

## 2. 九项判定（对照 #444 §9.1 逐项）

| # | 验证点 | #444 判定 | 本轮判定 | 本轮证据 |
|---|---|---|:---:|---|
| 1 | 真实动作入 history | FAIL | **PASS** | `/history` 含 escalate/resolve/close 条目；DB `ticket_workflow_records` 中 operator_id=3 的 escalate record=1（真实 HTTP 链路写入，#460 修复①） |
| 2 | 操作者身份一致（DB=API=UI） | FAIL | **PASS** | created uid=2 员工一号-r2 / accept uid=3 坐席一号-r2 / **resolved uid=3 坐席一号-r2** / **closed uid=2 员工一号-r2**（§9 时 resolved/closed uid=0 空名显示「系统」，#460 修复②） |
| 3 | 脏操作者 ID 容忍 | PASS | **PASS** | operator_id=99999 条目：uid=99999、userName 空、UI 回落「系统」、不报错 |
| 4 | 稳定排序 | PASS | **PASS** | 11 条目 createdAt 严格单调递减（含注入的 -20min/-30min 条目） |
| 5 | 跨租户操作者不泄漏 | PASS | **PASS** | uid=4（租户 qa0439r2-b）comment 条目 userName 空，API 与 UI 双面确认 |
| 6 | 真实 record 与兜底合成可区分 | PASS | **PASS** | accept（record 富化 坐席一号-r2）与 created（合成富化 员工一号-r2）两条来源路径行为可辨 |
| 7 | 并发受理防重 | PASS | **PASS** | 6 并发恰 1×200 + 5×409；DB status=in_progress、version=2、assignee 非空 |
| 8 | 浏览器与 DB/API 一致 | PASS | **PASS** | employee01 浏览器打开 /tickets/5 历史 tab：11 条目与 API/DB 逐条一致；真实动作显示真实操作者名，仅脏/跨租户条目回落「系统」（与 #444 §9「UI 全部显示系统」的 FAIL 呈现对照） |
| 9 | rated 操作者富化 | FAIL | **PASS** | DB `rating=5\|rated_by=2\|rated_at=t\|comment=t`；`/history` 含 rated 条目 uid=2 员工一号-r2（#460 修复③：toDomainModel 补 4 字段映射） |

**判定：9/9 PASS → QA-0439 残留修复主干镜像复验 PASS，缺陷转 CLOSED_VERIFIED。**

## 3. 三项 FAIL 修复的镜像级证据对照（#444 §9.2 → 本轮）

| #444 根因 | 本轮闭环证据 |
|:---|:---|
| ① escalate 补写改错层（internal/services 版本不在 HTTP 链路） | 真实 `POST /tickets/5/escalate` 后 `/history` 出现 escalate 条目 uid=3 坐席一号-r2，DB 存在 operator_id=3 的 escalate record——写入已在 HTTP 实际链路生效 |
| ② resolved/closed 合成条目无操作者源 | resolve/close 均落真实 record，`/history` resolved/closed 条目 uid=3/uid=2、userName=坐席一号-r2/员工一号-r2，UI 显示真实姓名而非「系统」 |
| ③ 领域映射漏 rated 四字段 | `toDomainModel` 补映射后 `GET /history` 出现 rated 条目（uid=2 员工一号-r2），DB 四字段全落库 |

## 4. 复验过程留档（工具层，非产品缺陷）

- 脚本首轮三处适配：①登录为 Cookie 会话模式（响应体无 token，取 Set-Cookie `access_token` 作 Bearer）；
  ②创建账号密码策略要求大小写+数字+特殊字符；③`ticket_workflow_records` 无 `details` 列（文本在 `comment`）。
- 幂等化：重复运行时租户/账号已存在 → SQL 兜底查询 ID（tenants.code/users.username）；
  staff 密码统一沿用 #444 §9 先例（SQL 复制 admin hash，`PUT /users/:id` 的 password 字段被忽略）。
- `ticket_type picked=12`：全新栈 seed 与 #444 栈一致（类型 12 存在）；工单 id 不同（本轮 ticket_a=5 / ticket_b=6）。

## 5. 遗留与跟进

- 复验栈 `itsm-qa0439r2` 保留（6 容器 healthy）供审计复查；证据 JSON 已随本报告入库 run-manifests。
- 复验期间截图按仓库惯例本地留存（PNG 全局 ignore）。
- QA-0439 全链就此闭环：#440（第一事实源+富化+排序）→ #460（HTTP 链路落历史+rated 映射）→ 本轮镜像级 9/9 PASS。
