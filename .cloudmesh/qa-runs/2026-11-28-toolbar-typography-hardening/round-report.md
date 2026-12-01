# CloudMesh Product Hardening V2.0 — 本轮交付报告（共享排版与工具栏窄视口塌缩）

RUN_ID: `2026-11-28-toolbar-typography-hardening` · 执行时间：2026-11-28 06:17 → CST · 上一轮：`2026-11-27-layout-hardening`（PR #145，OPEN，未合并）

## 0. 状态总览（严格区分）

| 状态 | 内容 |
|:--|:--|
| 已分析 | 权限页标签逐字折行 / 工具栏溢出、能力矩阵首列塌缩均在真实 Chrome 与生产构建上复现；根因锁定为 antd 运行时 typography + auto 表格布局 + 刚性 Col 跨度 |
| 已实现 | 2 个共享排版类 + 权限页响应式工具栏 + 能力表固定列宽/内部滚动 + 3 个 Playwright 回归 + CHANGELOG |
| 已验证 | 生产构建 148/148 页；Playwright 3/3；eslint 0 warning；目标文件定向 tsc 0 error；`lint:antd` 0 新违规；capabilities 单测 8/8；docs-gate 8/8；六页无新溢出 |
| 已提交 | 见文末 Commit（独立 worktree/分支） |
| 已推送 / PR | 见文末 PR（OPEN，未合并） |
| 已部署 | **否**；仅本地 `127.0.0.1:3011` 生产构建验证，未部署后端/前端到任何共享或生产环境 |

## 1. 实际执行环境

- macOS 26.7.1 (25G241), x86_64；Docker 29.6.1；真实 Google Chrome（agent-browser 会话）；Playwright CLI。
- 后端/数据：复用独立 QA 栈 `itsm-qa-*`（`127.0.0.1:18080` nginx / `18090` backend，`/api/v1/version` = v1.6.72），未触碰生产容器或数据卷。
- 前端：独立 git worktree `/Users/heidsoft/itsm-ui-toolbar-20261128`（基于 `origin/main`），依赖复用 `/tmp/cm-fresh-deps/node_modules` symlink；生产构建运行于 `127.0.0.1:3011`。
- 主树 `/Users/heidsoft/Downloads/research/itsm` 并行 WIP 全程未编辑；收尾 `git status` 与进入时一致。

## 2. 当前代码版本

- 基线：`origin/main` `021f08c0e808be85f8fffd68c59a0012c5773e4a`。
- 主树本地 `main` 相对 origin 为 ahead 3 / behind 41，带并行会话 WIP；本轮未 rebase、未覆盖。
- 上一轮 PR #145（`fix/admin-modal-viewport-height`）仍 OPEN，与本轮分支相互独立，均只改 `globals.css` 的不同区域（本轮改 `typography.css` + 两个页面）。

## 3. 问题复现证据（浏览器实测）

| 症状 | 视口 | 修复前读数 |
|:--|:--|:--|
| 「选择角色：」逐字竖排 | 1280×720 | `16×120px`，`white-space:normal`，`word-break:break-word` |
| 权限工具栏溢出卡片 | 1280×720 | 卡片 `clientW 975 / scrollW 1144`；Row `959 / 1136`；动作列 `clientW 160 / scrollW 337` |
| 同样问题 | 1024×768 | 标签 `16×120px`；卡片 `719 / 931`；Row `703 / 923`；动作列 `117 / 337` |
| 能力矩阵首列塌缩 | 1024×768 | 首列 `30px`，表格 `table-layout:auto`，无内部横向滚动容器 |
| 能力键逐字符竖排 | 1024×768 | `serviceRequest` 所在 span 约 `13×306px`（`before/capabilities-1024x768.png`） |
| 同一表格 | 1280×720 | 首列仅 `104px` |

截图：`before/permissions-1280x720.png`、`before/permissions-1024x768.png`、`before/capabilities-1024x768.png`、`before/capabilities-1280x720.png`；结构化读数：`metrics/before-*.json`。

## 4. 根因分析

1. antd v6 运行时规则 `:where(.css-*).ant-typography { word-break: break-word }` 作用于 `Text strong`；该标签在 `flex items-center gap-2` 中可收缩，兄弟 Select 又写死 `minWidth:200`，在 `Col md=6`（25%）里被压到 16px 后按字符折行。
2. 工具栏把 5 组控件塞进 24 栅格（`6+6+4+4+4`），动作列仅 4 格（160px）却要放 3 个按钮且 `<Space>` 不换行，产生 177px 溢出。
3. 能力表虽然给首列声明 `width:260`，但 `table-layout:auto` 且无 `scroll.x`，浏览器按内容重新分配列宽；窄视口下首列被压到 30px，`word-break:break-word` 再把英文标识逐字符折断，横向溢出推到页面主体。
4. 系统配置卡片高度差（上一轮遗留第 3 项）来自 DOM 结构不同（Statistic vs flex+Progress），与本轮三项不同根因，未混入本轮。

## 5. 影响范围

- 新增共享类 `field-label` / `code-token` / `capability-key-cell` 只在本轮两个页面使用（`grep` 全仓确认），不改既有长文本换行行为。
- 明确不改：API 契约、权限码、数据库、后端、初始化数据、路由、菜单、审批逻辑；无 Ent Schema / 迁移变更。
- 权限页按钮顺序、文案、禁用条件、事件处理均未变；能力表数据源、筛选、分页、详情弹窗未变。

## 6. 本轮任务及选择依据

按上一轮第 14 节建议，收敛为「typography / 工具栏共享根因」一个主要任务：
- 短标签不折行：共享排版类，而不是逐页 `whitespace-nowrap` 补丁；
- 响应式 Col 跨度：让筛选控件与动作区按断点获得足够宽度，消除卡片内溢出；
- 表格首列 `min-width`：antd 列类型不暴露 `minWidth`，采用 `tableLayout=fixed` + 显式列宽 + `scroll.x` + 首列 class 下限，把横向滚动限制在表格内部。
- 系统配置卡片高度差单独留待后续轮次，避免跨根因混提。

## 7. 修改文件和实现说明

| 文件 | 说明 |
|:--|:--|
| `itsm-frontend/src/components/ui/typography.css` | +20 行：共享 `field-label` / `code-token`（`nowrap` + `overflow-wrap:normal` + `word-break:keep-all`），`field-label` 另加 `flex:0 0 auto`；`capability-key-cell` 下限 260px。用 `html` 前缀覆盖 antd `:where()` 规则，无 `!important`。 |
| `itsm-frontend/src/app/(main)/admin/permissions/page.tsx` | 标签套用 `field-label`；角色 Select 由 `minWidth:200` 改为 `flex:1;minWidth:0`；Col 跨度改 `md=12/xl=8`（角色/搜索）、`md=12/xl=4`（分类/视图），动作区独占 `xs=24` 整行并 `Space wrap`。 |
| `itsm-frontend/src/app/(main)/admin/capabilities/page.tsx` | 首列加 `capability-key-cell`、能力键加 `code-token`；说明列宽 320；Table 加 `tableLayout='fixed'` 与 `scroll={{ x: 1080 }}`。 |
| `itsm-frontend/tests/e2e/admin-toolbar-typography.spec.ts` | 新增 3 例：权限工具栏 1280/1024 标签高度与卡片/Row 无溢出；能力表 1024 首列 260、标识单行、表格内部滚动。 |
| `CHANGELOG.md` | `[Unreleased]` 条目，含未修项边界说明。 |

代码 Diff 与提交元信息见同目录 `code-diff.patch` / `commit.txt`。

## 8. 修改前后截图

- 修复前：`before/permissions-1280x720.png`、`before/permissions-1024x768.png`、`before/capabilities-1024x768.png`、`before/capabilities-1280x720.png`。
- 修复后：`after/permissions-1280x720.png`、`after/permissions-1024x768.png`、`after/permissions-1440x900.png`、`after/permissions-dark-1280x720.png`、`after/capabilities-1024x768.png`、`after/capabilities-1280x720.png`、`after/capabilities-1440x900.png`。
- 结构化读数：`metrics/before-*.json`、`metrics/after-*.json`、`metrics/regression-*.json`；采集脚本 `metrics/collect-toolbar.js`。

关键读数对比：
| 指标 | 修复前 | 修复后 |
|:--|:--|:--|
| 权限标签（1280） | 16×120px / break-word | 80×24px / nowrap + keep-all |
| 权限卡片 scrollW-clientW（1280 / 1024） | +169 / +212 | 0 / 0 |
| 动作列 scrollW-clientW（1280 / 1024） | +177 / +220 | 0 / 0 |
| 能力首列（1024 / 1280） | 30 / 104px | 260 / 260px |
| 能力键（1024） | 约 13×306px 竖排 | 43×18px 单行 |
| 表格滚动容器 | 无（`visible`） | `.ant-table-content` `overflow-x:auto`，右边界 969 ≤ 1024 |

## 9. 测试与构建结果

| 项目 | 结果 |
|:--|:--|
| `NODE_OPTIONS= ITSM_BACKEND_URL=... npm run build` | **PASS**，编译成功，静态预渲染 **148/148**（`build.log`） |
| Playwright `admin-toolbar-typography.spec.ts --project=chrome`（生产构建） | **3 passed / 0 failed**（`playwright.log`） |
| `npx eslint`（3 个改动文件） | **0 error / 0 warning** |
| 目标测试文件定向 `tsc --ignoreConfig --noEmit ...` | **0 error** |
| `npm run lint:antd` | **0 新增违规，存量基线内** |
| Jest `capabilities/__tests__/page.test.tsx` | **8 passed / 8 total** |
| `make docs-gate`（隔离 worktree） | **8 total / 0 failed**（`docs-gate.log`） |
| 六页（菜单/配置继承/系统配置/向量存储/权限/能力）1280 回归读数 | 无新横向溢出；卡片高度无回归 |
| 全量 `npm run type-check`（tsc --noEmit） | **PASS**（exit 0，`typecheck.log`） |
| Go 全量 / Jest 全量 / 125% 缩放 / ≤640px 高度 | **本轮未运行**，不宣称通过 |

## 10. 安全及兼容性分析

- 纯前端样式/布局改动 + 测试，无鉴权、授权、审批、租户、API 或数据变更；本轮未做完整权限绕过审计，**未发现也不宣称发现 P0 漏洞**，无需转 P0 专项。
- `word-break:keep-all` 只作用于短标签与英文标识；中文长句不受影响。`html` 前缀只提升特异性，未使用 `!important`、未加固定像素页面补丁。
- Select 去掉 200px 下限后，窄容器下 placeholder 可能被截断，但选项仍完整可选；已将自身宽度交给 flex，避免撑破栅格。
- 表格 `scroll.x=1080` 使横向滚动成为表格内部行为；页头在 1024 仍有 **既存 48px** 溢出（`document.scrollWidth 1057 / clientWidth 1009`），定位在 `Header_mainRow`，属另一根因，未在本轮掩盖或修复。
- 无数据库迁移，无回滚脚本需求；与 PR #145 的 `globals.css` 改动无重叠。

## 11. Commit 与 PR 链接

见文末「交付摘要」。

## 12. 回滚方式

```bash
git revert <本轮 commit sha>
```

或在隔离分支上删除 5 个改动文件的本轮条目；无数据迁移、无生产状态需要回滚。

## 13. 遗留问题

1. 1024 页头 `Header_mainRow` 仍有 48px 页面级溢出（本轮表格溢出已收进表格内部，但页头溢出未改）。
2. 系统配置卡片高度差（DOM 结构不同）未修。
3. 全量 Jest / Go 测试、125% 缩放、≤640px 高度专项未跑。
4. 能力矩阵真实状态审计、配置继承 Resolver、权限主体三分与 HITL 闭环仍待独立轮次（先审计后改动）。

## 14. 下一轮建议

- 优先做 `Header_mainRow` 在 1024 的 flex/min-width 根因治理，与页头共享组件一并修，而不是在页面级 `overflow-x:hidden`。
- 然后处理系统配置卡片高度：统一四卡的内容骨架（header + value + optional progress），而非给末卡单独设固定高度。
- 能力矩阵 GA 晋升证据与配置继承 Resolver 各自单独开轮，先出审计报告再决定是否改动。

## 交付摘要

- Commit：`4eb287122cbcab9571a0975509ce6b4de5c46f42`
- Branch：`fix/admin-toolbar-typography`（已推送）
- PR：https://github.com/heidsoft/itsm/pull/146 （OPEN，未合并、未部署）
- 全量 type-check：`npm run type-check` exit 0
