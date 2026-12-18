# V5.7 CHANGELOG 分片治理迁移报告

> Status: current（本文件是 V5.7 唯一主要迁移切片的交付说明；不修改业务代码、不创建标签、不重写历史）

## 1. 摘要

- **目标**：消除根 `CHANGELOG.md` 这一公共共享文件的并行冲突热点，把普通 PR 的变更记录改为独立分片，
  由统一发布流程聚合生成；同时完整保留历史版本并提供可校验的归档索引与 CI 门禁。
- **选型**：以 **Changie v1.27.0** 作为分片/聚合引擎（固定版本 + 官方 SHA-256 校验），
  仓库侧仅增加薄治理层（严格校验、差异判定、历史保护、确定性生成、归档索引）。
- **迁移结果**：`origin/main`（`8f6f90c11`，2026-12-17）的 30 个正式版本（v1.0.0–v1.6.74）
  拆分为根目录保留 5 个 + `docs/changelog/archive/` 归档 25 个；`[Unreleased]` 的 9 条历史条目转换为
  8 个独立分片 + 1 个明确标注的历史遗留条目文件；17 个「有标签/GitHub Release 但 CHANGELOG 无版本段」的
  历史缺口登记在迁移清单中，**未改动任何 Git 标签、未改写历史**。
- **门禁**：新增 Docs Gate **C.9**（始终 hard、fail-closed），覆盖分片格式/必填/重复/缺分片/
  直接改根 CHANGELOG/历史保护/归档完整性/生成确定性；现有 C.3 仅对 `.changes/` 与归档目录豁免相对链接解析。
- **验证**：16 项自动化测试（真实 Git 分支合并、并发创建、非法/重复分片、直接改 CHANGELOG 拒绝、
  Release PR 聚合、重复生成逐字节一致、归档不二次消费、历史篡改检测、工具失败 fail-closed、
  发布说明归档回退等）；macOS 与 Linux（Docker `alpine` + 官方 `linux_amd64` Changie）在相同输入下
  生成结果逐字节一致。
- **范围边界**：本切片不迁移审计文档、缺陷台账、质量快照治理（见 §10 方案），不修改业务代码，
  不推送远端、不创建 PR、不创建标签/Release。

## 2. 基线快照（侦察）

| 项目 | 值 |
|:---|:---|
| 远端 `main` | `8f6f90c11006b0a065b7a0031e25f3d36642846e`（2026-12-17） |
| 本地主工作树 | 存在并行会话 WIP（`itsm-backend/handlers/bpmn/ai_generator.go`、`workflow.go` 等），未触碰 |
| 迁移隔离工作树 | `.worktrees/v57-changelog-fragments`，分支 `chore/v5.7-changelog-fragments`（基于 `origin/main`） |
| 本机工具 | go1.25.6 darwin/amd64、node v22.23.4、python 3.13.12、gh 2.86.0、Docker 29.6.1 |
| 网络说明 | 到 GitHub 的 SSH 22 端口不可用；GitHub API / HTTPS（`gh`、`curl`、`git ls-remote`）可用 |

### 2.1 公共文件体量与热度（`origin/main`）

| 文件 | 行数 | 字节 | 提交数 | 说明 |
|:---|---:|---:|---:|:---|
| `CHANGELOG.md` | 2,826 | 1,437,352 | 729 | 单文件承载 31 个段（Unreleased + 30 正式版本），最长行 19,048 字符 |
| `docs/quality/defect-backlog.md` | 696 | 129,039 | 52 | 缺陷台账 |
| `docs/audit/product-audit.md` | 930 | 105,603 | 20 | 多轮审计报告堆叠 |
| `docs/quality/release-gates.md` | 303 | 25,527 | 29 | 发布门禁记录 |
| `docs/quality/quality-snapshot.json` | — | — | — | **基线缺失**；`scripts/quality-snapshot.js` 仅存在于旧工作树 `.worktrees/v53-enrichment-sweep/` |
| `docs/quality/business-scenario-matrix.md` | — | — | — | **基线缺失**（PR #330 新增） |

### 2.2 CHANGELOG 内容异常（迁移前）

- 31 个 `## [...]` 段：`Unreleased` + 30 个正式版本，按版本降序排列。
- 3 条完全重复的条目正文：1.6.74 内 1 组、1.6.60 内 1 组、1.6.16 与 1.6.15 跨版本 1 组。
- 17 个 Git 标签/GitHub Release 在 CHANGELOG 中没有对应版本段：
  v1.0.1、v1.0.2、v1.1.0、v1.2.0、v1.3.0、v1.3.1、v1.4.0、v1.4.1、v1.4.2、v1.4.3、v1.5.1、
  v1.6.1、v1.6.2、v1.6.12、v1.6.57、v1.6.58、v1.6.59（全部登记在 `migration-manifest.json` 的 `releaseGaps`）。
- GitHub Releases 共 46 个；最近 5 个 Release 正文与 CHANGELOG 对应版本的 `### 发布说明` 小节逐字一致，
  证明 `scripts/release-notes.sh` 以 CHANGELOG 为 Release 正文事实源，迁移必须保持该提取路径可用。
- `[Unreleased]` 共 9 条：8 条为 v1.6.74 之后真实未发布变更（提交 `8f6f90c11`、`6d6eb37e6`、
  `aa2ba732f`、`b92a46279`、`f03819414`、`3f1b3ae75`、`21be2eda4`、`b79330eae`），
  1 条为 v1.6.74 标签内遗留的 r105 发布流程修复记录（2,404 字符，无法归属到未发布分片）。

## 3. 公共文件冲突分析

### 3.1 在途 PR × 公共文件矩阵（侦察快照 13 个 PR）

`✓` = 修改；`新` = 新增文件。

| PR | CHANGELOG | product-audit | defect-backlog | release-gates | business-scenario-matrix | 其他共享/公共文件 |
|:---|:---:|:---:|:---:|:---:|:---:|:---|
| #334 | ✓ | ✓ | ✓ | — | — | — |
| #333 | ✓ | ✓ | ✓ | — | — | — |
| #332 | ✓ | ✓ | ✓ | — | — | `handlers/common/*` |
| #331 | ✓ | — | ✓ | — | — | `.github/workflows/docs-gate.yml`、`backend-ci.yml`、`ga-gate.yml`、`Makefile` 等 |
| #330 | — | — | ✓ | — | 新 | `docs/quality/release-readiness.md`、`daily-report-2026-12-18.md`、`e2e-suite-inventory.md` |
| #329 | ✓ | ✓ | ✓ | — | — | — |
| #328 | ✓ | — | ✓ | — | — | — |
| #327 | ✓ | — | ✓ | ✓ | — | `test-coverage-matrix.md` |
| #326 | ✓ | ✓ | ✓ | — | — | — |
| #325 | ✓ | — | — | — | — | `README.md`、`README.en.md`、`ROADMAP.md`、`UPGRADE.md`、`docs/api-reference.md` |
| #324 | ✓ | ✓ | ✓ | — | — | `itsm-backend/docs/*`（swagger 契约） |
| #322 | ✓ | — | ✓ | — | — | — |
| #320 | ✓ | — | ✓ | — | — | — |
| #335（侦察后进入） | ✓ | — | ✓ | — | — | `test-coverage-matrix.md` |

### 3.2 两两合并模拟（`git merge-tree --write-tree --merge-base=origin/main`）

- 13 个在途 PR 共 78 对，**54 对存在合并冲突**。
- 按冲突文件统计（同一对 PR 可在多个文件冲突）：
  - `CHANGELOG.md`：**39 对**（第一热点）
  - `docs/quality/defect-backlog.md`：37 对
  - `docs/audit/product-audit.md`：15 对
- 结论：`CHANGELOG.md` 是唯一一个「几乎每个业务/审计 PR 都会改、且冲突必然发生在文件头部 Unreleased 区域」的文件。
  只要普通 PR 继续直接编辑根 CHANGELOG，并行 PR 的合并成本随在途数量呈平方增长；分片化后每个 PR 只新增
  独占文件 `<ID>.yaml`，合并时不触碰共享文件，冲突面只剩审计/台账类文档（§10 另案治理）。

### 3.3 在途 PR CI 状态（侦察快照）

- 全部 PR `mergeable=MERGEABLE`、`mergeStateStatus=BLOCKED`（分支保护要求人工审核，按约定不视为 P0 阻塞）。
- `main`（`8f6f90c11`）自身 required checks 红：Lint 失败、Swagger Docs Freshness 失败、Test 因 Lint 前置跳过、
  `update`（star-history）失败 —— 这是 #324 存在的根因。
- **#324**：28 pass / 0 fail（Lint、Build、Test、Swagger Docs Freshness 等全绿）—— 唯一可直接恢复 main 基线的 PR。
- **#331**：Lint pass，但 GA Gate·Approved、Swagger Docs Freshness 失败。
- 其余代码 PR：#320、#322、#325、#327、#328、#329、#332、#335 均 Lint 失败 + Swagger Docs Freshness 失败，
  Build/Test 被跳过（基线红灯传导）。
- 审计/文档 PR：#326、#330、#333、#334 主要受 Lint/Swagger 基线或 Docs 检查影响。

## 4. 工具选型

| 候选 | 分片能力 | 自定义字段 | Go/Next.js 单仓适配 | 历史迁移/归档 | 并行冲突面 | 维护/体积 | 结论 |
|:---|:---|:---|:---|:---|:---|:---|:---|
| **Changie v1.27.0** | 原生 `.changes/unreleased/*.yaml`，`batch`/`merge`/`--dry-run`/`--move-dir` | 强类型自定义字段（string/block/enum）、`auto` 语义化版本、`kinds` 中文 label | 单静态 Go 二进制，Mac/Linux 同源，无运行时依赖 | 支持按版本 move 到归档目录，merge 只读 `.changes/*.md` | 每 PR 新增独立文件，零共享文件冲突 | 固定版本 + 官方 sha256，二进制 ~14 MB | **采用** |
| Towncrier | 有分片（Python） | 需插件/模板扩展 | 需 Python 运行时 + 自定义模板 | 支持目录式新闻片段，但版本归档/确定性需自建 | 低 | 中 | 不采用：Python 依赖与自定义字段能力弱于 Changie |
| Changesets | 有分片（Node，面向 npm 包） | 面向包版本/依赖图 | 与 Go 服务版本无关，语义错位 | 弱 | 低 | 中 | 不采用：模型绑定 npm 包发布 |
| Release Please | 基于 Conventional Commits 自动 PR | 无独立分片文件，靠 commit message | 需要约定式提交强约束 | 自动维护 CHANGELOG | 高：自动 PR 仍改根 CHANGELOG，多 PR 竞争同一分支 | 中 | 不采用：不满足「每变更独立分片 + 并发唯一文件名」硬要求 |
| git-cliff | 从 Git 历史生成 | 模板强，无独立分片 | 单二进制 | 仅按 tag 生成，无分片消费/归档语义 | 不适用 | 低 | 不采用：无分片工作流 |
| 现有 GitHub Release 流程 | 无分片 | — | 已有 `release.yml` / `release-notes.sh` | 依赖根 CHANGELOG | 高 | — | 保留并复用：作为标签发布与 Release 正文提取执行器，与 Changie 生成的版本段衔接 |

**决策**：分片与聚合交给成熟的 Changie（不重复造平台）；仓库只写必要的治理胶水：
`scripts/changelog/{new,validate,generate,migrate}.js` + `lib.js`（严格 YAML 子集解析、规则校验、
归档索引、Git 差异判定、确定性日期重写）。Changie 单独无法表达仓库级规则（重复正文、缺分片、
禁止直接改 CHANGELOG、历史保护、归档索引 SHA 校验），这些由 C.9 门禁补齐。

## 5. 分片方案

- 配置：`.changie.yaml`（`changesDir: .changes`、`unreleasedDir: unreleased`、`fragmentFileFormat: '{{.Custom.ID}}'`、
  `headerPath: header.tpl.md`、`changelogPath: CHANGELOG.md`、`kinds` 8 类中文 label + 语义化级别）。
- 分片目录：`.changes/unreleased/<ID>.yaml`；ID 规则 `cl-<UTC 日期 YYYYMMDD>-<8 位随机十六进制>`，
  文件名与 `custom.ID` 强制一致，全局唯一（未发布 + 已归档）。
- 必填字段：`kind`、`body`（4–4000 字符）、`time`（带时区 ISO-8601）、`custom.ID`、`custom.QA`（`QA-xxxx` 或 `N/A`）、
  `custom.PR`（`#123` / 列表 / `commit:<sha>` / `TBD` / `N/A`）、`custom.Domain`（16 个业务域）、
  `custom.Breaking`（`"true"`/`"false"`）、`custom.Upgrade`（Breaking 时必填）。
- 创建：`node scripts/changelog/new.js ...`，通过 `O_EXCL` 独占创建占位文件防止并发覆盖；
  底层仍调用 Changie 原生 `changie new --interactive=false`，分片格式与工具完全兼容。
- 安全：分片禁止写入密钥/令牌/客户数据，校验器扫描私钥头、常见 token 前缀、`password=` 等模式。
- 详细字段与操作说明见 [README.md](./README.md)。

## 6. 历史归档方案

- **保留窗口**：根 `CHANGELOG.md` 保留 `[Unreleased]` + 最近 5 个正式版本：
  `1.6.74`、`1.6.73`、`1.6.72`、`1.6.61`、`1.6.60`；其余 25 个版本（`1.0.0`…`1.6.37`）完整归档到
  `docs/changelog/archive/<version>.md`。
- **根 CHANGELOG 生成方式**：迁移后根 CHANGELOG 由 `.changes/header.tpl.md` + `.changes/<version>.md`（5 个）
  经 `changie merge` 生成，内容与迁移前对应版本段逐字节一致（仅换行归一）。
- **归档索引**：`docs/changelog/archive/index.json` 记录每个归档版本的日期、文件、行数、字节数、条目数与
  SHA-256；`docs/changelog/archive/README.md` 为自动生成的可读索引；C.9 每次校验哈希与集合一致性。
- **未发布条目转换**：8 条真实未发布变更转为独立分片（`cl-20261219-<commit8>`，`PR: "commit:<sha>"`，
  `QA: "N/A"`，`time` 取提交时间）；r105 遗留条目原样保存到 `docs/changelog/archive/legacy-unreleased-r105.md`
  （带 `Status: historical` 标记），不进入新版本发布。
- **可追溯性**：`docs/changelog/migration-manifest.json` 记录源 `CHANGELOG.md` 的 SHA-256
  （`968334893692a7bd…71d197c2`）、行数/字节数、30 个版本的逐版本 SHA-256 与去向、9 条 Unreleased 条目的
  正文哈希与分片映射、17 个发布缺口标签。迁移后源文件未被保留在工作树（由 `origin/main` 历史保存），
  清单中的哈希可用于任意时点复核。
- **不变更**：不修改任何 Git 标签/Release，不删除历史版本，不重写 Git 历史。

## 7. CI 门禁（C.9）

- 入口：`scripts/docs-gate/check-changelog-governance.sh` → `node scripts/changelog/validate.js`，
  已加入 `scripts/docs-gate/run-all.sh`（`C.9 changelog governance`，始终 hard、fail-closed）。
- 工作流：`.github/workflows/docs-gate.yml` 增加 `CHANGELOG.md`、`.changie.yaml`、`.changes/**`、
  `scripts/changelog/**`、`docs/changelog/**` 触发路径；两个 job 安装固定版本 Changie 并传 `CHANGIE_BIN`；
  gate job 传 `CHANGELOG_BASE_REF`（PR base SHA / push 前 SHA）与 `CHANGELOG_HEAD_REF=HEAD`。
- 校验项：
  1. 严格 YAML 子集解析（拒绝 Tab、未知键、重复键、缺字段、非法时间、冲突标记、凭据模式）；
  2. ID 与文件名一致、全局唯一；
  3. 正文归一化去重（未发布之间、未发布与已归档之间）；
  4. 禁止普通 PR 直接改根 `CHANGELOG.md`（CHANGELOG 必须等于 `changie merge --dry-run` 输出）；
  5. 用户可感知代码变更缺分片拒绝，纯测试/文档/内部工具路径按显式规则豁免（不读取 PR 标签）；
  6. 历史版本保护（基线中每个正式版本必须仍在根或归档且内容一致，归档版本不得回流根）；
  7. 归档完整性（index.json SHA、文件存在性、未登记文件、根保留窗口一致）；
  8. 生成确定性（连续两次 `merge --dry-run` 一致且等于 CHANGELOG.md）；
  9. 工具缺失/执行失败/解析异常一律非零退出（fail-closed），门禁脚本不会把失败报告为通过。
- 配套修改：`scripts/release-notes.sh` 对旧标签回退到 `docs/changelog/archive/<version>.md`（保留 `/dev/stdin`
  测试入口与中文小节隔离修复）；C.3 对 `.changes/` 与 `docs/changelog/archive/` 豁免相对链接解析
  （历史原文与根相对分片链接按设计不在新目录重写），根 `CHANGELOG.md` 仍照常校验。

## 8. 发布流程

新增 `.github/workflows/changelog-release.yml`（`workflow_dispatch`，`environment: release`，仅人工触发），
与现有 `release.yml`（标签推送触发）衔接：

1. 确认 `main` SHA 与 CI（`publish` 校验 `HEAD == origin/main`）。
2. `prepare`：运行脚本自测 + 全量 docs-gate `--strict` + `generate.js --dry-run` 预演候选变更日志。
3. `prepare`：真实生成候选版本段、移动已消费分片、执行保留策略、重建归档索引、`changie merge`。
4. 提交单个 Release PR（`release/changelog-v<version>`），同一时刻只允许一个开放的 Release PR。
5. Release PR 走完整 CI（C.9、docs-gate、后端/前端测试）。
6. 人工审批并合并 Release PR。
7. 人工触发 `publish`：校验版本段、`check-release-completeness.js --expect-tag-pending`、发布说明质量。
8. `publish` 创建并推送附注标签 `v<version>`（GITHUB_TOKEN 推送的 tag 不会触发 `release.yml` 的 `push` 事件，
   已用临时仓库实测；因此紧接着显式执行 `gh workflow run release.yml --ref main -f tag=v<version>`）。
9. 既有 `release.yml` 经 `workflow_dispatch` 在标签上构建产物、提取发布说明、创建 GitHub Release、发布镜像。
10. 发布后确认分片已归档、`[Unreleased]` 为空、归档索引一致。

不提前发布、不自动打标签、不绕过人工审批；`prepare` 不会创建标签或 Release。

发布安全约束（V6.1 审查后加固）：顶层 `permissions: {}`，`prepare` 仅 `contents: write` + `pull-requests: write`，
`publish` 仅 `contents: write` + `actions: write`；两个 job 均要求 `github.ref == refs/heads/main`；
`publish` 使用 `environment: release`（须由管理员配置 required reviewers 与仅允许 `main` 的分支策略）；
tag 绑定发布检查时的 main HEAD，Release PR 合并后 main 新增提交仅允许不触碰发布相关文件；
同版本 tag 已存在且指向当前 HEAD 时幂等重试、指向其他提交则拒绝；`prepare`/`publish` 固定并发组串行。

## 9. 测试与验证证据

| 验证项 | 命令 / 方法 | 结果 |
|:---|:---|:---|
| 分片治理自测（16 项） | `CHANGIE_BIN=<changie> node --test scripts/__tests__/changelog-governance.test.js` | 16 pass / 0 fail（本机 macOS + Changie v1.27.0） |
| 现有脚本回归 | `docs-gate.test.js`、`ci-workflow-contract.test.js`、`github-ci-parity.test.js`、`workflow-script-mode.test.js`、`release-notes.test.js` | 59 pass / 0 fail（含新增 C.3 豁免用例） |
| 真实 Git 分支合并 | 测试内临时仓库：`pr-a`、`pr-b` 各自新增分片 + 业务文件，`git merge --no-ff` | 无冲突，根 CHANGELOG 字节不变，合并后 C.9 通过 |
| 并发创建 | 6 个 `new.js` 进程并发创建；同 ID 并发 | 6 个唯一 ID/文件；同 ID 第二个进程被 `O_EXCL` 拒绝 |
| 重复/非法分片 | 重复正文、重复 ID、Tab、未知键、缺字段、非法时间、Breaking 缺 Upgrade、文件名不一致、凭据模式 | 全部 exit 1 并给出明确错误 |
| 普通 PR 直接改 CHANGELOG | 分支内手工往 Unreleased 插入条目 | 被 C.9 拒绝（生成结果不一致 + 禁止直接修改） |
| 合法 Release PR | 分支内 2 个分片 + `generate.js --version 1.0.6 --date 2026-12-19` | 消费 2 个分片、归档到 `.changes/archive/1.0.6/`、1.0.1 移入归档、根 CHANGELOG 出现 `## [1.0.6] - 2026-12-19`、C.9 相对基线通过 |
| 重复生成确定性 | 两个相同 fixture 分别生成（`TZ=UTC/LC_ALL=C` vs `TZ=Asia/Shanghai/LC_ALL=en_US.UTF-8`） | 快照内全部文件 SHA-256 一致；`--dry-run` 两次输出一致且等于正式版本段 |
| 归档分片不二次消费 | 连续生成 1.0.6 → 1.0.7 | 1.0.7 版本段不含 1.0.6 已归档分片；复制归档正文/ID 回未发布目录被拒绝 |
| 历史保护 | 改写/删除归档文件、删除根保留版本 | 全部被 C.9 拒绝（内容修改、SHA 不一致、版本删除） |
| 工具失败 fail-closed | `CHANGIE_BIN` 指向不存在路径；无效 `--base`；门禁入口脚本 | 全部非零退出并输出 `FAIL`，无假绿 |
| 发布说明归档回退 | fixture 中 `release-notes.sh v1.0.0`（根无该版本、归档有） | 成功提取归档版本发布说明；缺失版本仍 exit 1 |
| Mac vs Linux 输出一致 | 同一 fixture 分别用 macOS 官方 Changie 与 Docker `alpine` 内 `linux_amd64` 官方 Changie（sha256 校验通过）执行完整 `generate.js` | `diff -r` 两棵树完全一致；`CHANGELOG.md` sha256 均为 `7b9a690cdd452929073de4a87f080a61ee1e4dc22a5331b9e17d1bd5b617de26`；`.changes/1.0.6.md` 均为 `9cd075fe6776cdcc11ffa11fdfcac64288e021deafa386f0321cede4ac4dfbbc` |
| 迁移仓库校验 | `validate.js --root .worktrees/v57-changelog-fragments --base origin/main` | 通过（9 个未发布分片、30 个版本归档完整、生成结果一致） |
| 业务代码未改动 | `git diff --name-only origin/main...HEAD` 检查 | 仅 `CHANGELOG.md`、`.changes/`、`.changie.yaml`、`docs/`、`scripts/`、`.github/workflows/`、`AGENTS.md`，无 `itsm-backend/`、`itsm-frontend/` 生产代码 |
| 工作流契约/静态门禁 | `docs-gate.yml` 触发路径、action pinning、shell 变量边界等既有门禁 | 见提交前门禁记录（`docs-gate --strict` 全绿） |

## 10. 在途 PR 迁移计划（人工审批后执行）

**原则**：不 force-push、不关闭/合并他人 PR、不修改他人分支；由各 PR 负责人在自己分支执行迁移步骤，
或在获得明确授权后由发布负责人代操作。迁移切片合入 `main` 后，所有在途 PR 的旧 CHANGELOG hunk 都必须替换为分片，
否则会与新根 CHANGELOG 冲突。

### 10.1 统一迁移步骤（每个 PR）

1. 基于最新 `main`（含 #324 与本迁移）rebase；`CHANGELOG.md` 冲突一律取 `main` 版本（`git checkout --theirs` 仅限
   该文件且需人工确认），丢弃该 PR 旧的 CHANGELOG 条目。
2. 用 `node scripts/changelog/new.js` 为该 PR 的**每条用户可感知变更**创建一个分片：
   - 业务修复/安全修复：`--kind Fixed`（跨租户数据泄漏等安全修复可用 `Security`），`--domain` 选对应模块，
     `--qa` 填 QA 编号，`--pr "#<PR 号>"`；
   - 破坏性契约变更：`--breaking --upgrade "<升级说明>"`，并保留 `UPGRADE.md` / `docs/api-reference.md` 同步；
   - 纯 CI/测试/文档治理：`--kind Internal` 或 `--kind Docs`（或不建分片，若路径全部命中豁免规则）。
3. 运行 `CHANGIE_BIN=<changie> node scripts/changelog/validate.js --base origin/main --head HEAD` 自检。
4. 其余文档冲突（`product-audit.md`、`defect-backlog.md` 等）由 PR 负责人按内容人工合并，禁止 `merge=union`。

### 10.2 分类与优先级

| 优先级 | PR | 主题 | 分类 | 当前 CI 关键结果 | 迁移动作 |
|:---:|:---|:---|:---|:---|:---|
| P0 | #324 | 同步 swagger 契约路径并格式化两文件，消除 main 两处 required check 红（QA-0349） | CI 基线修复 | 28 pass / 0 fail | **最先合入**恢复 main；CHANGELOG 条目转 `Internal/platform` 分片（`--pr "#324"`）；审计/台账文档冲突按人工取舍 |
| P1 | #320 | ticket-category 所属部门限定请求租户，阻断跨租引用与裸 FK 500（QA-0345） | 安全/租户隔离 | Lint fail + Swagger freshness fail（基线红灯传导） | 转 `Security/ticket` 分片；保留测试与缺陷台账更新 |
| P1 | #322 | ticket-rating 评分统计姓名富化限定请求租户（QA-0346） | 安全/租户隔离 | 同上 | 转 `Security/ticket` 分片 |
| P1 | #327 | ticket 评论/附件作者富化限定请求租户（QA-0350） | 安全/租户隔离 | 同上 | 转 `Security/ticket` 分片；`release-gates.md`/`test-coverage-matrix.md` 冲突人工合并 |
| P1 | #328 | knowledge 作者名富化限定请求租户（QA-0351） | 安全/租户隔离 | 同上 | 转 `Security/knowledge` 分片 |
| P1 | #329 | ticket-view 创建人富化限定请求租户（QA-0352） | 安全/租户隔离 | 同上 | 转 `Security/ticket` 分片 |
| P1 | #332 | 登录区分数据库故障与凭证错误，基础设施故障返回 503（QA-0360） | 业务缺陷/安全 | 同上 | 转 `Fixed/security` 分片 |
| P1 | #335 | 关单写入活动历史，补齐关闭→审计证据链（QA-0366） | 业务缺陷修复 | 22 pass / 2 fail（Lint、Swagger freshness） | 转 `Fixed/ticket` 分片；`test-coverage-matrix.md` 冲突人工合并 |
| P2 | #331 | Go 质量门禁封死 Lint 子树盲区（QA-0363） | CI/质量门禁 | Lint pass；GA Gate·Approved、Swagger freshness fail | 转 `Internal/platform` 分片；**同时修改 `.github/workflows/docs-gate.yml`**，需在本迁移合入后 rebase 并人工合流触发路径/Changie 安装步骤 |
| P2 | #325 | 加固预览功能租户隔离、审批统计与 Agent 执行可靠性 | 功能加固大 PR | Lint fail + Swagger freshness fail | 拆分为多条分片（至少 1 条 `Security` + 若干 `Fixed/Changed`）；若含 API 契约变化设 `Breaking: "true"` 并填 `Upgrade`；保留 `README/ROADMAP/UPGRADE/api-reference` 同步 |
| P3 | #330 | r118 发布就绪判定（NO-GO）、每日报告与 E2E 分级清单 | 文档/发布就绪 | 文档类 | 无用户可感知代码变更，**无需分片**；仅 `defect-backlog.md` 冲突人工合并 |
| P3 | #326 | 全量审计复核 + PR#324 合流态转绿前瞻验证（r109） | 审计文档 | 文档类 | 移除 CHANGELOG 改动（或改 `Docs` 分片）；评估是否已被 #333/#334 取代 |
| P3 | #333 | 全量现状审计 + 交付级 P0 确定性验证（r122） | 审计文档 | 文档类 | 同上；建议与 #334 二选一或明确先后合并 |
| P3 | #334 | 全量现状审计 + 在途 PR CI 假绿量化取证（r123） | 审计文档 | 文档类 | 作为最新审计证据保留；移除 CHANGELOG 改动（审计结论不是用户可感知变更） |

> 说明：上表 CI 状态为 2026-12-19 侦察快照；#324 合入后，P1 各 PR 需 rebase 到新 main 重跑 CI 才能得到真实红灯信号。
> 在途 PR 的 `CHANGELOG.md` 条目迁移建议由各 PR 负责人在本迁移合入后一次性完成，避免多人在同一 PR 上交叉改写。

## 11. 其他治理项（本轮只出方案，不实施）

1. **审计文档（`docs/audit/product-audit.md`）**：现状是单文件 930 行、20 次提交追加多轮报告，与 CHANGELOG 同样
   是冲突热点（15 对）。建议改为 `docs/audit/index.md`（索引 + 最新结论摘要）+ `docs/audit/rounds/<date>-r<num>-<topic>.md`
   每轮独立文件，每条结论带提交 SHA 与测试证据锚点；索引由脚本生成。审计-only PR 不再改根索引以外的共享正文。
2. **缺陷台账（`docs/quality/defect-backlog.md`）**：现状 696 行、52 次提交，冲突 37 对。建议评估「每缺陷一个结构化记录
   （`docs/quality/defects/<ID>.yaml` 或 GitHub Issue 作为事实源）+ 生成汇总索引」，与本轮分片思路一致；
   迁移前需确认 QA 编号、状态流转与现有字段的一一映射。
3. **质量快照（`docs/quality/quality-snapshot.json`）**：基线缺失，`scripts/quality-snapshot.js` 仅存在于旧工作树。
   建议复用该脚本并把静态规则结果与动态运行结果分开建模，绑定 `sha`、`generatedAt`、CI Run ID、环境与工具版本，
   由 CI 作为 Artifact 上传；待确认脚本归属后再落库，避免在 `main` 引入无来源脚本。
4. **在途 PR 审计去重**：#326/#333/#334 均为审计文档 PR，建议由人工确认最新一轮为唯一事实源，其余关闭或转为
   历史快照引用，减少审计文件冲突面。

## 12. 回滚方案

- 迁移切片为一个本地提交（分支 `chore/v5.7-changelog-fragments`，基于 `origin/main` `8f6f90c11`）。
- **整批回滚**：`git revert <迁移提交>`；删除新增路径 `.changie.yaml`、`.changes/`、`scripts/changelog/`、
  `docs/changelog/`、`.github/workflows/changelog-release.yml`、`scripts/docs-gate/check-changelog-governance.sh`；
  恢复 `CHANGELOG.md`、`scripts/release-notes.sh`、`scripts/docs-gate/run-all.sh`、
  `scripts/docs-gate/check-broken-links.sh`、`.github/workflows/docs-gate.yml`、`AGENTS.md`、
  `docs/documentation-governance.md` 为迁移前版本。
- **只停用门禁**：从 `scripts/docs-gate/run-all.sh` 移除 C.9 的 `run_gate` 调用，保留分片与归档数据。
- **数据完整性**：迁移前 `CHANGELOG.md` 可由 `migration-manifest.json` 的 `sourceChangelog.sha256` 复核；
  归档文件均来自原文，回滚不删除任何已发布版本记录、不触碰标签。

## 13. 人工审批事项

1. 审阅本迁移提交（`.worktrees/v57-changelog-fragments`，分支 `chore/v5.7-changelog-fragments`），确认后由人工决定
   是否创建 PR / 合并；本切片未推送、未创建 PR、未打标签。
2. 批准后按 §10 顺序推进在途 PR：#324 → P1 安全/缺陷修复 → #331 → #325 → 审计文档去重。
3. 确认 §11 三项治理是否进入后续迭代（各自独立切片，不并入本迁移）。
4. 发布流程 `changelog-release.yml` 首次使用前，确认仓库已配置 `release` Environment 审批人。
