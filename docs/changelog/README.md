# CHANGELOG 分片治理（V5.7）

本目录与根目录 `CHANGELOG.md`、`.changes/`、`.changie.yaml` 共同构成 CloudMesh ITSM 的变更日志治理方案：
普通研发 PR 不再直接修改根 `CHANGELOG.md`，而是各自新增一份独立分片；正式发布时由统一流程聚合成分片对应的版本段，
并按保留策略把更早的版本归档到本目录。

## 为什么改

迁移前，`CHANGELOG.md` 是 2,826 行、约 1.4 MB 的单文件，所有 PR 都在同一位置插入 `[Unreleased]` 条目。
对 13 个在途 PR 做两两合并模拟（`git merge-tree`）的结果：78 对中有 54 对冲突，其中 39 对冲突发生在
`CHANGELOG.md`，是当时排名第一的冲突热点（其次为 `docs/quality/defect-backlog.md` 37 对、
`docs/audit/product-audit.md` 15 对）。分片化后，每个变更只新增自己独占的文件，合并不再触碰共享文件。

## 目录与文件

| 路径 | 作用 |
|:---|:---|
| `.changie.yaml` | Changie v1.27.0 配置：分片目录、版本段格式、`kind`、自定义字段 |
| `.changes/unreleased/<ID>.yaml` | 未发布变更分片（普通 PR 唯一需要新增的文件） |
| `.changes/header.tpl.md` | 根 `CHANGELOG.md` 头部模板（生成时自动拼接） |
| `.changes/<version>.md` | 根 `CHANGELOG.md` 保留的最近 5 个正式版本段（由发布流程生成，勿手改） |
| `.changes/archive/<version>/` | 已发布版本消费掉的分片原件（留档，不再参与生成） |
| `docs/changelog/archive/<version>.md` | 超出根保留窗口的历史版本完整正文（冻结副本，勿手改） |
| `docs/changelog/archive/index.json` | 归档索引：版本、日期、文件、行数、字节数、条目数、SHA-256 |
| `docs/changelog/migration-manifest.json` | V5.7 一次性迁移清单：源文件哈希、逐版本去向、未发布条目→分片映射、缺口标签 |
| `docs/changelog/archive/legacy-unreleased-r105.md` | 迁移时无法归属到未发布分片的历史条目（v1.6.74 之前遗留的 r105 记录） |
| `scripts/changelog/` | 分片创建、校验、生成、迁移脚本与 Changie 版本锁定/校验和 |
| `scripts/docs-gate/check-changelog-governance.sh` | Docs Gate C.9 入口（调用 `scripts/changelog/validate.js`） |

## 新增分片（普通 PR 必做）

只有**用户可感知**的变更才需要分片（新能力、行为修复、安全修复、接口契约变化、弃用/移除、升级注意事项）。
纯测试、内部重构、不改变外部行为的文档修订不需要分片，但必须符合下方「豁免规则」。

```bash
node scripts/changelog/new.js \
  --kind Fixed \
  --domain ticket \
  --body "修复工单审批驳回后仍可继续审批的问题。" \
  --qa QA-0361 \
  --pr "#335"
```

- 脚本调用固定版本 Changie（`scripts/changelog/install-changie.sh` 下载并按 `changie-checksums.txt` 校验），
  使用 `O_EXCL` 独占创建 `<ID>.yaml`，ID 为 `cl-<UTC 日期 YYYYMMDD>-<8 位随机十六进制>`，并发创建不会互相覆盖。
- 也可以手工编写同格式 YAML（Changie 原生分片格式，无需额外依赖）。
- 分片文件**只能新增**，不要修改或删除别人已提交的分片；后续补充信息请在自己的 PR 内更新自己的分片。
- 禁止在分片中写入密钥、令牌、客户数据或内部主机名（校验器会扫描常见凭据模式）。

### 分片格式

```yaml
kind: Fixed
body: 修复工单审批驳回后仍可继续审批的问题。
time: 2026-12-19T10:00:00+08:00
custom:
    Breaking: "false"
    Domain: ticket
    ID: cl-20261219-1a2b3c4d
    PR: "#335"
    QA: QA-0361
    Upgrade: ""
```

| 字段 | 必填 | 说明 |
|:---|:---|:---|
| `kind` | 是 | `Security` / `Added` / `Changed` / `Fixed` / `Deprecated` / `Removed` / `Docs` / `Internal`；对应根 CHANGELOG 的 `### <Kind>` 小节 |
| `body` | 是 | 面向用户的一句话说明（4–4000 字符），不写内部实现细节 |
| `time` | 是 | 带时区的 ISO-8601 时间；`new.js` 自动写入 |
| `custom.ID` | 是 | 分片唯一 ID，必须与文件名 `<ID>.yaml` 一致；全局唯一（未发布 + 已归档） |
| `custom.QA` | 是 | `QA-xxxx` 或 `N/A`（无对应 QA 编号时） |
| `custom.PR` | 是 | `#123`、`#123, #124`、`commit:<7-40 位 sha>`、`TBD` 或 `N/A`；发布前必须落为真实编号/提交 |
| `custom.Domain` | 是 | `ticket` / `incident` / `problem` / `change` / `cmdb` / `knowledge` / `service_catalog` / `workflow` / `ai` / `reporting` / `platform` / `security` / `connector` / `frontend` / `docs` / `other` |
| `custom.Breaking` | 是 | `"false"` 或 `"true"`（带引号字符串） |
| `custom.Upgrade` | Breaking 时必填 | 升级注意事项；`Breaking: "true"` 时不能为空 |

分片正文中的相对链接按**仓库根**书写（例如把 `UPGRADE.md` 写成 `./UPGRADE.md`），因为版本段最终渲染进根 `CHANGELOG.md`。

## 校验规则（Docs Gate C.9，始终 hard 且 fail-closed）

C.9 已接入 `scripts/docs-gate/run-all.sh`（`C.9 changelog governance`），在 `docs-gate` 工作流中对 PR 与 `main` 推送执行。
规则由 `scripts/changelog/validate.js` 实现，任何工具缺失、命令失败、解析异常都按失败处理，不会静默跳过：

1. **分片格式与必填字段**：只接受 Changie 原生键（`kind`/`body`/`time`/`custom`），拒绝 Tab、顶层缩进、重复键、
   未知键、缺失必填项、非 ISO 时间、`body` 过短/过长、冲突标记、疑似凭据。
2. **ID 与文件名一致且全局唯一**：未发布分片与 `.changes/archive/**` 中已归档分片一并查重。
3. **重复变更检测**：归一化正文（压缩空白、去首尾空白）后，未发布分片之间、未发布与已归档之间不得重复。
4. **禁止普通 PR 直接改根 CHANGELOG.md**：与基线（PR base / 推送前 SHA）相比，若 `CHANGELOG.md` 被修改但未新增正式版本段，
   则失败。只有合法发布 PR（新增了正式版本段）与迁移 PR 可改根 CHANGELOG。
5. **用户可感知变更缺少分片**：diff 命中生产代码路径（`itsm-backend/`、`itsm-frontend/` 等）却没有任何
   `.changes/unreleased/*.yaml` 新增/修改，且未新增正式版本段时失败。
6. **历史保护**：基线中存在的每个正式版本，在变更后必须仍存在于根 `CHANGELOG.md` 或 `docs/changelog/archive/<version>.md`，
   且归一化正文逐字节一致；归档版本不得重新出现在根 CHANGELOG。
7. **归档完整性**：归档索引 `index.json` 的 SHA-256、文件存在性、版本集合与根保留集合（最近 5 个正式版本）一致，
   根 CHANGELOG 的正式版本段与 `.changes/<version>.md` 一致，归档目录不得出现索引未登记的文件。
8. **生成确定性**：连续两次 `changie merge --dry-run` 输出必须一致，且与当前 `CHANGELOG.md` 一致（PR 场景下 `--skip-generated`
   由工作流按需使用；主分支/发布流程始终校验）。

### 豁免规则（显式，不依赖标签）

以下路径变更不要求分片：

- 测试：`*_test.go`、`__tests__/`、`tests/`、`*.test.*`、`*.spec.*`
- 非用户可感知的文档与内部资料：`*.md` / `*.mdx`、`docs/`、`plans/`、`.workbuddy/`
- 治理与工程配置：`.github/`、`.changes/`、`.changie.yaml`、`scripts/`、`Makefile`、`mkdocs.yml`、`requirements-docs.txt`

豁免按**路径规则**判定，不读取 PR 标签、标题或作者；无法通过给 PR 打标签绕过。命中豁免路径但同时修改了生产代码时，
仍按生产代码变更要求分片。

## 发布流程（人工审批，禁止提前发布）

发布由 `.github/workflows/changelog-release.yml`（`workflow_dispatch`，`environment: release`）与既有 `release.yml` 协作：

1. 确认 `main` 最新提交 SHA 与 CI 状态（`publish` 任务校验 `HEAD == origin/main`）。
2. 运行 `prepare` 模式：在 `main` 上校验全量 docs-gate（`--strict`）、运行脚本自测，并调用
   `node scripts/changelog/generate.js --version <x.y.z> --date <UTC 日期> --dry-run` 预演候选变更日志。
3. 生成候选版本段与根 `CHANGELOG.md`（真实执行时 `generate.js` 调用 `changie batch`，把消费掉的分片移动到
   `.changes/archive/<version>/`，写 `.changes/<version>.md`，执行保留策略与归档索引重建，再 `changie merge`）。
4. 以单个 Release PR（分支 `release/changelog-v<version>`）提交候选变更日志；同一时刻只允许一个开放的 Release PR。
5. 在 Release PR 上跑完整 CI（含 `validate.js`、`docs-gate --strict`、后端/前端测试）；确认分片 `PR` 字段均为真实编号/提交、
   `QA` 与 `Upgrade` 完整。
6. 人工审批 Release PR 后合并到 `main`。
7. 人工触发 `publish` 模式：再次校验版本段存在、`check-release-completeness.js --expect-tag-pending` 通过、
   `scripts/release-notes.sh v<version>` 可提取发布说明且通过 `check-release-notes-quality.sh`。
8. 由 `publish` 任务创建并推送附注标签 `v<version>`（不直接创建 GitHub Release，不绕过人工审批）。
   **GITHUB_TOKEN 推送的 tag 不会触发 `release.yml` 的 `push` 事件工作流**（2026-12-19 临时仓库实测），
   因此 `publish` 在推 tag 后显式执行 `gh workflow run release.yml --ref main -f tag=v<version>`
   （`workflow_dispatch` 是 GITHUB_TOKEN 允许触发新运行的例外）。
9. 既有 `release.yml` 通过 `workflow_dispatch` 在标签上构建产物、提取 Release Notes、创建 GitHub Release、发布镜像。
10. 发布后确认：已消费分片位于 `.changes/archive/<version>/`，`[Unreleased]` 为空，归档索引与根保留窗口一致。

发布安全约束（`changelog-release.yml`）：

- 顶层 `permissions: {}`，`prepare` 仅 `contents: write` + `pull-requests: write`，`publish` 仅 `contents: write` + `actions: write`；
- 两个 job 都要求 `github.ref == refs/heads/main`（`workflow_dispatch` 可运行任意 ref 上的工作流文件，防止从特性分支绕过检查）；
- `publish` 使用 `environment: release`：**管理员必须预先创建该 environment 并配置 required reviewers 与仅允许 `main` 部署的分支策略**，
  否则不存在人工审批门槛；
- tag 绑定发布检查时的 main HEAD；Release PR 合并后 main 若新增提交，只允许未触碰 `CHANGELOG.md`/`.changes/`/`docs/changelog/`/
  `scripts/changelog/`/`scripts/release-notes.sh` 的提交，否则拒绝并要求重新 prepare；
- 同版本重复发布保护：tag 已存在且指向当前 HEAD 时按幂等重试（跳过建 tag，继续触发 `release.yml`）；指向其他提交则拒绝；
- `prepare`/`publish` 分别使用固定并发组串行执行，避免并发创建多个 Release PR 或并发打 tag。

`scripts/changelog/generate.js` 的确定性约定：

- 版本段头部日期由 `--date` 固定（默认 UTC 当日），不依赖执行机器的时钟格式；
- 分片 `time` 在创建时写入；同一批分片在任意机器上重复生成，版本段正文、根 `CHANGELOG.md` 与归档索引逐字节一致；
- `--dry-run` 只输出候选版本段（同样重写日期），不修改工作树。

## 归档与保留策略

- 根 `CHANGELOG.md` 仅保留 `[Unreleased]` 与**最近 5 个正式版本**（`scripts/changelog/lib.js` 的 `ROOT_RETENTION = 5`）。
- 更早的版本由 `enforceRetention` 移入 `docs/changelog/archive/<version>.md`，同时更新
  `docs/changelog/archive/index.json` 与自动生成的 `docs/changelog/archive/README.md`。
- 已发布版本消费掉的分片原件保留在 `.changes/archive/<version>/`，仅作审计留档；生成流程只读取 `.changes/unreleased/`，
  **不会二次消费**归档分片。
- 归档正文是历史原文的冻结副本（仅做换行归一与去尾部空白），不重写历史链接；因此 Docs Gate C.3 不对
  `docs/changelog/archive/` 与 `.changes/` 做相对链接解析，根 `CHANGELOG.md` 仍照常校验。
- 归档索引中的 SHA-256 由 C.9 校验；任何归档文件被改动或丢失都会使门禁失败。
- 本方案不修改 Git 标签、不重写历史、不删除任何版本记录。迁移前的源文件哈希、逐版本去向、17 个「有标签/Release
  但 CHANGELOG 无对应版本段」的缺口清单均记录在 [migration-manifest.json](./migration-manifest.json)。

## 本地验证

```bash
# 1. 安装固定版本 Changie（输出二进制路径）
CHANGIE=$(bash scripts/changelog/install-changie.sh)

# 2. 校验全部分片与仓库状态（以 origin/main 为基线）
CHANGIE_BIN="$CHANGIE" node scripts/changelog/validate.js --base origin/main --head HEAD

# 3. 预演下一个版本的变更日志（不写工作树）
CHANGIE_BIN="$CHANGIE" node scripts/changelog/generate.js --version 1.6.75 --date 2026-12-19 --dry-run

# 4. 运行完整 docs-gate（含 C.9）
CHANGIE_BIN="$CHANGIE" CHANGELOG_BASE_REF=origin/main bash scripts/docs-gate/run-all.sh --strict
```

## 回滚方案

本迁移不涉及业务代码、不改标签、不重写历史，回滚代价可控：

1. **整批回滚**：`git revert <迁移提交>`，同时删除新增的 `.changie.yaml`、`.changes/`、`scripts/changelog/`、
   `docs/changelog/`、`.github/workflows/changelog-release.yml`、`scripts/docs-gate/check-changelog-governance.sh`，
   恢复 `CHANGELOG.md`、`scripts/release-notes.sh`、`scripts/docs-gate/run-all.sh`、`scripts/docs-gate/check-broken-links.sh`、
   `.github/workflows/docs-gate.yml` 为迁移前内容。`CHANGELOG.md` 的历史版本与归档文件均源自迁移前原文，
   回滚后内容与 `origin/main` 一致（可由 `migration-manifest.json` 中的 `sourceChangelog.sha256` 复核）。
2. **只停用门禁**：从 `scripts/docs-gate/run-all.sh` 移除 C.9 的 `run_gate` 调用，保留分片与归档数据。
3. **已发布版本不回滚**：发布后产生的版本段与已消费分片保留在 `.changes/`、`.changes/archive/` 与归档索引中，
   回滚只影响后续流程，不删除已发布记录。

## 相关文档

- [历史归档索引](./archive/README.md)
- [迁移清单](./migration-manifest.json)
- [迁移与冲突分析报告](./migration-v5.7.md)
- [项目协作约定](../../AGENTS.md)
- [文档治理规则](../documentation-governance.md)
