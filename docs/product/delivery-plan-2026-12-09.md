# CloudMesh 交付收敛计划（2026-12-09）

> 定位：本文**不是**第二份产品路线图。根 `ROADMAP.md` 是版本与成熟度的唯一事实源，`docs/product/roadmap.md` 是四周工程切片。本文只解决一个更紧迫、且此前无人负责的问题：**已完成的成果如何真正合进 main 并交付出去**。
>
> 基线：`origin/main` = `fa61641bb`（含 #224 r25）
> 数据来源：GitHub API 实测（`gh pr list` / `gh pr checks` / `gh api actions/jobs`），非文档宣称。

---

## 0. 结论摘要

**当前瓶颈不是「功能做得不够」，而是「做完了合不进去」。**

V4.0 期间（11-30 ~ 12-09）合并 40 个 PR，产出扎实。但此刻 main 之外**积压 8 个业务 PR**，全部满足同一组特征：

- `reviewDecision = REVIEW_REQUIRED`（8/8，无一进入评审）
- CI 有 FAILURE（8/8）
- 分支基线落后 main（落后 1 ~ 12 个提交）

这不是 8 个独立问题，而是**一个模式重复了 8 次**。在下述归因核实前，继续开新 PR 只会把积压从 8 变成 9。

---

## 1. 归因：8 个 PR 的红是 3 个根因

对 8 个 PR 逐个取 CI job 日志（`gh api repos/heidsoft/itsm/actions/jobs/<id>/logs`）核实：

| 根因 | 表现 | 影响 PR | 状态 |
|:---|:---|:---|:---|
| **R1 前端版本比较断言过期** | `✕ 比较时以较低版本为 base、最新版本为 target`（`workflow/versions/page.test.tsx`） | #215 #217 #218 #220 #225 | **已由 #226 修复并合入 main** |
| **R2 供应链 HIGH 漏洞** | `Trivy Gate (High and Critical)` + `NPM Security Audit` 双红（dompurify GHSA-qm7q-q8h9-jg8q / ws CVE-2026-140009） | #214 #215 #217 #218 #220 #225 #227 | **已由 #219 修复并合入 main**（本 PR 上 Trivy Gate 与 NPM Audit 均 pass） |
| **R3 静态检查死值** | `handlers/rbac/menu_service_impl_test.go:187:2: this value of navContainers is never used (SA4006)` | #217 | **已在 main 修复**（`836ef00a7` "修 r20 引入的 staticcheck SA4006 死值"） |

**核实结论**：8 个 PR 的 CI 红，**每一个都指向一个已在 main 修好的根因**。它们不是「各自坏了」，而是**基线过旧**——CI 跑的是分支上那份旧代码里的旧依赖与旧断言。

这直接推出本计划的第一动作。

### 1.1 为什么此前没人处理

三条反直觉的原因，都不是「疏忽」：

1. **PR 一直显示红，但没人去读日志**。`gh pr checks` 只给名字不给原因，8 个 PR 各看一遍日志是 8 次网络往返，被推迟是自然结果。
2. **看到红就以为是「我这次改动引入的」**。R1/R2 在分支基线上就存在，与各 PR 的改动无关——**这与「门禁红先隔离树复测再判」的既有纪律同源，但纪律覆盖的是本地门禁，不覆盖远端 CI 的历史红**。
3. **rebase 被当成高风险操作**。实际上本仓库 rebase 风险极低：变更集小、无生成物、CHANGELOG 冲突面窄（已实证 r29 rebase 到 #219 只撞 CHANGELOG 一处，条目插段末即解）。

---

## 2. 第一优先：PR 收敛冲刺（W1）

> **本轮不做任何新功能。** 目标是让 main 之外只剩 0~2 个 PR。

### 2.1 执行顺序（依赖倒序：先合没有依赖的）

| 序 | PR | 主题 | 动作 | 合并后 main 的净变化 |
|:---|:---|:---|:---|:---|
| 1 | #218 | CMDB 配置项↔工单关联写语句带租户谓词 | rebase → 验 CI → 合 | 加一处租户谓词修复 |
| 2 | #227 | 发布流程接入 `preflight.sh` 升级预检 | rebase → 验 CI → 合 | 发版前置预检接线 |
| 3 | #220 | 工单分析页无样本 SLA 合规率诚实展示 | rebase → 验 CI → 合 | 前端 + 契约 |
| 4 | #215 | 单工单 SLA 无样本合规率诚实展示（`hasData`） | rebase → 验 CI → 合 | 后端契约 + 前端 |
| 5 | #225 | AI 审计日志读面按 `ai:write` 分段 | rebase → 验 CI → 合 | 读面安全收口 |
| 6 | #217 | 菜单权限码可读化 + 保护有活跃子项的父菜单 | rebase → 验 CI → 合 | 菜单权限观感 |
| 7 | #214 | dompurify 升 3.5.1 | **关闭**：已被 #219 覆盖 | 无（重复） |
| 8 | #216 | BPMN embed.FS Windows 路径 | **关闭**：需确认是否已被后续覆盖 | 待核 |

**依赖说明**：#215（后端 `hasData`）与 #220（前端无样本展示）同族但不同层——#215 落 API 契约，#220 落前端渲染。两者都基于同一「无样本 ≠ 0%」口径，应一起合，否则前端会拿到没有 `hasData` 的响应。

### 2.2 每个 PR 的 rebase 标准动作

```bash
# 1) 隔离树内 rebase（不在主树做）
git rebase origin/main

# 2) 冲突处理：CHANGELOG 同锚点 → 保留双方条目，新条目插段末
#    C.6.4 棘轮冲突 → 取合并后实测值，同 commit 同步基线 + layering 钉值

# 3) 本地验证（与 CI 等价的项）
cd itsm-backend && go test -count=1 -p 2 ./...
cd itsm-frontend && npm test -- --runInBand
bash scripts/docs-gate/run-all.sh
bash scripts/parallel/gate-at-head.sh

# 4) push（--force-with-lease，禁用 --force）
git push --force-with-lease

# 5) 等 CI，0s fail 必须 gh api jobs 核实 conclusion=cancelled
```

### 2.3 验收标准

- main 之外的业务 PR ≤ 2；
- 每个合并的 PR 在 main 上 CI 全绿（含 Test / Lint / Frontend / Trivy Gate / NPM Audit / Docs Gate）；
- `TestAcceptanceVersionIsNotBehindLatestRelease` 在 main 上绿（能力矩阵复核在发版前统一做一次）。

### 2.4 风险

- **rebase 后可能暴露该 PR 自身的真实红**（此前被 R1/R2 掩盖）。逐个处理，不批量。
- #225 与 #227 触及 CHANGELOG `[Unreleased]`，同锚点冲突概率高——一律「新条目插段末、保留双方条目」。
- #217 的 Lint 修复在 `836ef00a7`（main），rebase 后应自动消除；若仍红，说明 #217 有第二处死值。

---

## 3. 第二优先：发版与能力矩阵闭环（W2）

### 3.1 现状问题

- 最新 tag `v1.6.73`，但 `origin/main` 已含 #224（r25）、#228（r29）等未发版修复 → **代码已超发版面**。
- `handlers/capability/handler.go` 的 `acceptanceVersion = 2026.12.08`，落后于当前实际变更。
- **v1.6.60 / v1.6.61 / v1.6.72 / v1.6.73 四次在同一处踩红**（能力矩阵未复核）。roadmap §13.1 已定性为「把检查当约束是门禁设计最常见的错误」。

### 3.2 动作

1. **发版前必跑门禁固化进 `prepare-release.sh`**（roadmap §13.5 Slice E 的核心，尚未做）：
   - 版本一致性 strict；
   - 能力矩阵复核（对比 `handlers/capability/` 与 README 成熟度表 diff，有变更则要求填新 `acceptanceVersion`）；
   - `go test ./handlers/capability/`。
2. `prepare-release.sh --dry-run` 在「矩阵未复核」模拟态下 exit 1 并给可执行提示。
3. 发版 v1.6.74：包含 #227（发版预检接线）+ 本轮所有已合修复。

### 3.3 验收标准

- `prepare-release.sh --dry-run` 的能力矩阵检查在负例下确实变红；
- v1.6.74 发布后 `TestAcceptanceVersionIsNotBehindLatestRelease` 绿；
- 六个版本表面（tag / CHANGELOG / 官网 / 运行时 `/version` / README / `scripts/version-drift-baseline.json`）一致。

---

## 4. 第三优先：把「检查」升级为「约束」（W2–W3，持续）

roadmap §13.1 的核心教训，本轮尚未完全落地：

| 检查 | 现状 | 目标 |
|:---|:---|:---|
| 能力矩阵复核 | 靠人记得填 `acceptanceVersion` | `prepare-release.sh` 必跑，负例 exit 1 |
| `docs-gate` / `Version Truth` | advisory，**不阻断合并** | 进分支保护必需检查（需 GitHub 设置权限，人工） |
| `shared_services_go_files` 棘轮 | 改基线须同 commit 改两处，漏一处即红 | 保持现状（已有效） |
| 供应链扫描 | 已由 #219 转绿 | 加进必需检查 |

**约束优于检查**：一条能在流程里自动触发的检查，胜过十条写在文档里的规范。V4.0 期间 4 次同处踩红证明「靠人记住」不可靠。

---

## 5. 第四优先：回到业务闭环（W3–W4，PR 收敛之后才动）

PR 积压清零后再开新批次。优先级沿用 roadmap §13.5 与本轮取证结论：

| 序 | 主题 | 理由 | 证据等级 |
|:---|:---|:---|:---|
| 1 | **其余写工具的乐观锁基线** | 本轮 r29 只收了 `update_ticket`，`create_ticket` / `link_ticket_ci` / `create_ci_relationship` / `delete_ci_relationship` 尚未纳入同一口径。AI 代人改工单是制造业/物流高频动作 | E1 + 代码内部矛盾（既有禁令） |
| 2 | **webhook 出站白名单** | r4 已把带凭据连接器收口，但 webhook 任意端点出站仍开放（HMAC 密钥不外发，已有测试用本地 httptest） | E1 |
| 3 | **真实租户飞书验收** | roadmap §13.5 Slice D，唯一「只差人签字」的闭环，`connector.feishu` 从 pilot 晋升 ga 的唯一路径 | 需客户/人工 |
| 4 | **第二渠道（企微或钉钉）** | 渠道无关层缺失；必须先有客户 IM 选型输入 | 需客户输入 |
| 5 | **共享组件几何取证** | Phase 12 统一交互；需隔离栈 Playwright 与真实视口 | E1 |

**明确不在本轮**：RLS（需生产配置变更 + 无客户等保要求）、通用 Agent Runtime（仍是 Hypothesis）、K8s HA（无合同承诺）、官网商业化改版（7 项商业决策未定）。

---

## 6. 一句话的迭代原则（对下一轮开发会话的约束）

> **一个 PR 从创建到合并的周期内，main 会前进 1~12 个提交。因此「PR 绿」不是终点，「PR 与最新 main 合流后仍绿」才是交付。**

这条原则具体化为三条纪律：

1. **PR 创建后不再假设它是绿的**——每次动作前重跑 `gh pr checks`，红就先查日志归因，不要凭印象。
2. **CI 红先问「这是我的改动引入的吗」**——用 `git log --oneline <branch-base>..origin/main` 看根因是否已在 main 修好；若是，则动作是 rebase 而非改代码。
3. **批次上限**：同时在途 PR ≤ 3。超过就是在制造下一个 8 积压。

---

## 7. 本计划的验证与边界

- 所有 PR 状态、CI 结论、根因均来自 GitHub API 实测（`gh pr list` / `gh pr checks` / `gh api actions/jobs/*/logs`），非文档宣称。
- 「R1/R2/R3 均已在 main 修好」这一结论的证据：#226 / #219 / `836ef00a7` 三个 commit 均在 `origin/main` 历史中；本 PR #228 上 Trivy Gate、NPM Audit、Swagger Freshness 等 22 项 SUCCESS。
- **未验证**：rebase 后各 PR 是否全绿——本计划只做归因，未实际执行 rebase 冲刺。
- **未验证**：v1.6.74 发版可行性——需 PR 收敛后重新评估能力矩阵。
- **人工边界**：合并 PR、修改 GitHub 分支保护设置、客户验收签字——均为人工操作，本文只准备材料与判据。

## 8. 配套工具与技能

归因流程已固化为私有技能（`.workbuddy/` 不入库，属本机开发资产）：

- `itsm-delivery-merge` 技能 —— PR 生命周期的唯一入口：CI 红归因、rebase 合流、在途积压收敛、重复 PR 关闭。
- `.workbuddy/skills/itsm-delivery-merge/scripts/pr-triage.sh` —— 只读归因脚本，把「这个红是我的还是基线过旧的」变成一条命令：

```bash
bash .workbuddy/skills/itsm-delivery-merge/scripts/pr-triage.sh          # 盘点全部在途 PR
bash .workbuddy/skills/itsm-delivery-merge/scripts/pr-triage.sh 217      # 单个 PR 归因
bash .workbuddy/skills/itsm-delivery-merge/scripts/pr-triage.sh --logs 217  # 附带失败 job 日志
```

技能分工：`itsm-parallel-dev` 管到 push 为止；`itsm-delivery-merge` 管 push 之后。两者不重复口径。
