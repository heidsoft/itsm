# CloudMesh Product Hardening V2.0 — 本轮交付报告（共享弹窗视口边界）

RUN_ID: `2026-11-27-layout-hardening` · 执行时间：2026-11-27 23:26 → 2026-11-28 01:35 CST

## 0. 状态总览（严格区分）

| 状态 | 内容 |
|:--|:--|
| 已分析 | 四类截图症状均在真实浏览器复现；弹窗根因锁定为共享 Ant Design modal shell |
| 已实现 | 1 个共享样式修复 + 1 个回归测试 + CHANGELOG 条目 |
| 已验证 | 生产构建 148/148 页；Playwright 2/2；docs-gate 8/8；六页无回归；1280/1440/1920、浅/深主题 |
| 已提交 | commit `2005ce3d2402c007d0ec900e1df1e603ea0da97b`，独立分支 `fix/admin-modal-viewport-height` |
| 已推送 / PR | branch 已 push；PR **#145** OPEN（未合并） |
| 已部署 | **否**（未部署后端，未部署前端到任何共享/生产环境；仅本地 127.0.0.1:3010 临时验证） |

## 1. 实际执行环境

- macOS 26.7.1 (25G241), x86_64；Docker 29.6.1；Playwright CLI 1.59.1；真实 Google Chrome（agent-browser 会话）。
- 后端/数据：复用既有独立 QA 栈 `itsm-qa-*`（`127.0.0.1:18080` nginx，`127.0.0.1:18090` backend，`/api/v1/version` = v1.6.72）。**未触碰生产容器/卷**。
- 前端：独立 git worktree `/Users/heidsoft/itsm-ui-modal-20261127`，`npm ci` 到 `/tmp/cm-fresh-deps` 后以 symlink 挂入；生产构建跑在 `127.0.0.1:3010`（`ITSM_BACKEND_URL=http://127.0.0.1:18090`）。
- 主树 `/Users/heidsoft/Downloads/research/itsm` 全程未编辑；收尾 `git status` 与进入时一致（17 处既有 WIP + 4 个未跟踪项）。

## 2. 当前代码版本

- 主树本地 `main` HEAD `ec6c5bb11`，相对 `origin/main` **ahead 3 / behind 41**，带 17 处并行会话 WIP。
- 本轮基线：最新 `origin/main` `021f08c0e808be85f8fffd68c59a0012c5773e4a`。
- QA 栈镜像源码基线：`7ac678529`（+ QA-001 本地修复），前端与 `origin/main` 差异仅 8 个文件；本轮问题在该基线与最新生产构建上均可复现。
- PR：`https://github.com/heidsoft/itsm/pull/145`。

## 3. 问题复现证据（浏览器实测，非静态推断）

| 症状 | 视口 | 证据 |
|:--|:--|:--|
| 权限管理「选择角色：」逐字换行、工具栏溢出卡片 | 1280×720 | `before/permissions-1280x720.png`；标签 computed `width=48px, height=42px, word-break=break-word`；父 flex 宽 264px，兄弟 Select `min-width:200px`；卡片高 154px（1440 下 82px） |
| 能力矩阵能力名逐字竖排 | 1024×768 | `before/capabilities-1024x768.png`；`serviceRequest` span `13px × 306px`，单元格宽 30px；1280 下单元格 104px 尚不触发 |
| 系统配置卡片高度不一致 | 1280×720 | `before/system-config-1280x720.png`；四卡 104/104/104/158px；末卡是 `flex header + ant-progress` 双子元素，前三卡是单个 `ant-statistic` |
| 新建菜单弹窗超出视口 | 1280×720 | `before/menus-new-dialog-1280x720.png` + `metrics/before-menu-dialog-1280x720.json`；`rect=[293,100,680,645]`、`bottom=745>720`、页脚 `bottom=725`、`body overflow=visible`、不可滚动 |

## 4. 根因分析

- **本轮修复项（弹窗）**：`globals.css` 只给 `.ant-modal` 设了圆角与 `overflow:hidden`，没有高度上限；Ant Design v6 的 `.ant-modal` 默认 `top:100px`、内容高度自适应，任一较高表单即把 footer 推过视口底边；`.ant-modal-body` 继承 `overflow:visible`，用户无法滚到被裁掉的按钮。
- **未修复项（另根因）**：
  - Ant Design `.ant-typography { word-break: break-word }` 与 `flex:0 1 auto` 组合，标签在窄容器里按字符折行；权限页 `Col md={6}`（25%）+ Select `min-width:200px` 把标签挤到 48px。
  - 能力表 `table-layout:auto` 且首列无最小宽度，窄视口下被压缩到 30px 后 `overflow-wrap:break-word` 把英文标识逐字符折断。
  - 系统配置卡片 DOM 结构不同（Statistic vs flex+Progress），高度自然不等。

## 5. 影响范围

- `globals.css` 是全局入口，仓库内共有 **148 处 `<Modal>` 标签 / 91 个文件**，理论上都受共享 shell 约束；本次对六类管理页做了回归抽样。
- 明确不改：API 契约、权限码、数据库、后端、初始化数据、路由；无 Schema/迁移变更。

## 6. 本轮任务及选择依据

按第 18 节第三步，从「共享布局」与「弹窗」候选中选择 **共享弹窗 shell**：
- 影响面最大（148 处 Modal 统一受益），且是当前唯一造成**核心操作不可达**（保存/取消掉出视口）的缺陷；
- 风险可控：只加高度边界与 body 滚动，不改像素宽度、不改页面级补丁、不用 `!important`；
- 另三项虽然已复现并定位，但属 typography/table 列宽体系，修复需跨多页协同，留下一轮单独评审。

## 7. 修改文件和实现说明

| 文件 | 说明 |
|:--|:--|
| `itsm-frontend/src/app/globals.css` | `.ant-modal` / `.ant-modal-container` 上限 `calc(100dvh - 128px)`（含 `vh` 回退）；容器 flex-column；body `flex:1; min-height:0; overflow-y:auto`；header/footer 不压缩；`max-height:640px` 用 16px 顶距。用 `html` 前缀提升一级特异性以覆盖 antd v6 运行时 `:where(.css-*)` 规则。+42 行 |
| `itsm-frontend/tests/e2e/admin-modal-viewport.spec.ts` | 新增 2 个 Playwright 用例：1280×720 弹窗/页脚几何 + body 滚动；portal 下拉框不越界。+54 行 |
| `CHANGELOG.md` | `[Unreleased]` 增 Fix 条目，并与本轮未修项边界写入同一条 |

代码 Diff：`code-diff.patch`；提交元信息：`commit.txt`。

## 8. 修改前后截图

- 修复前：`before/permissions-1280x720.png`、`before/capabilities-1024x768.png`、`before/system-config-1280x720.png`、`before/menus-new-dialog-1280x720.png`（另含 1440/1920 与 6 页基线）。
- 修复后：`after/menus-dialog-1280x720.png`（可见页脚 + 滚动条）、`after/production-menu-dialog-1280x720.png`、`after/production-menu-dialog-1920x1080.png`、`after/production-menu-dialog-dark-1920x1080.png`、`after/{6 页}-1280x720.png`。
- 结构化读数：`metrics/before-*.json`、`metrics/after-*.json`、`metrics/production-*.json`。

## 9. 测试与构建结果

| 项目 | 结果 |
|:--|:--|
| `NODE_OPTIONS= ITSM_BACKEND_URL=... npm run build` | **PASS**，编译 108s，静态预渲染 **148/148**（`build.log`） |
| Playwright `admin-modal-viewport.spec.ts --project=chrome`（生产构建） | **2 passed / 0 failed**（`playwright.log`） |
| `npx eslint tests/e2e/admin-modal-viewport.spec.ts` | **0 error / 0 warning** |
| 新增测试文件定向 `tsc --ignoreConfig --noEmit ...` | **0 error** |
| `make docs-gate`（worktree） | **8 total / 0 failed / 0 warning**（`docs-gate.log`） |
| 六页 × 1280/1440 几何读数 | 无新增横向溢出，卡片高度无回归 |
| 单独的 `npm run type-check`（全量 tsc --noEmit） | **未完成**：两次运行分别被 420s/19min 超时终止且无输出；但生产构建内置的 TypeScript 校验步骤通过。如实记录，未宣称该项绿。 |
| Go 测试 / Jest 全量 / `lint:antd` / 125% 缩放 | **本轮未运行**（无 Go/API 改动；范围收敛到共享弹窗）。未宣称通过。 |

生产构建浏览器读数：`bottom=745→692`，页脚 `bottom=725→672`；`body overflow visible→auto`；1920×1080 与深色主题下弹窗保持原自然高度 645px、无裁切。

## 10. 安全及兼容性分析

- 纯 CSS + 测试文件，无鉴权/授权/审批/租户逻辑变更；本轮未做完整权限绕过审计，**未发现也不宣称发现 P0 安全漏洞**；无需转 P0 专项。
- `vh` 回退 + `dvh` 主值；`html` 前缀仅提高特异性，避免 `!important` 与固定像素补丁；`overscroll-behavior:contain` 防止滚动链穿透到背景。
- 已验证 antd v6 portal 下拉框（Select）不受 body 滚动裁剪；短视口（≤640px）走 16px 顶距分支未做真实浏览器专项复测（列为遗留）。
- 无数据库迁移，无回滚脚本需求。

## 11. Commit 与 PR 链接

- Commit：`2005ce3d2402c007d0ec900e1df1e603ea0da97b`
- Branch：`fix/admin-modal-viewport-height`（已推送）
- PR：https://github.com/heidsoft/itsm/pull/145 （OPEN，未合并、未部署）

## 12. 回滚方式

```bash
git revert 2005ce3d2402c007d0ec900e1df1e603ea0da97b
```
或删除 `globals.css` 中「弹窗高度边界」注释块及其后 40 行规则，并删除新增 spec 与 CHANGELOG 条目。无数据迁移、无生产状态需要回滚。

## 13. 遗留问题

1. 权限页标签逐字换行与工具栏溢出（Ant typography + flex shrink + `Col md=6`），已定位未修。
2. 能力矩阵窄视口逐字断行（表格首列无 min-width），已定位未修。
3. 系统配置四卡 DOM 结构不同导致高度差，已定位未修。
4. 未做 125% 缩放、Jest 全量、Go 全量、lint:antd 与 ≤640px 高度的专项复测。
5. 第 8–15 节的能力矩阵真实状态审计、配置继承、权限体系、HITL 等大范围任务本轮未启动（每轮一个主要任务）。

## 14. 下一轮建议

- 下一轮优先修 `typography` + 共享工具栏：把短标签与 code token 收敛为不折行的共享类，并给权限页 `Col` 改合理的响应式跨度；能力表首列设 `min-width` + `scroll={{x}}`。这两项可直接复用本轮已采集的 DOM 证据。
- 在 CI 增加「1280×720 管理页弹窗几何」Playwright 门禁，避免后续引入新的无界 modal。
- 能力矩阵真实状态、配置继承 Resolver、权限主体三分与 HITL 闭环应各开独立轮次，先审计后改动。
