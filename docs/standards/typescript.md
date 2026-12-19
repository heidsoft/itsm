# TypeScript 开发规范

> 本文件由 AGENTS.md 迁出（2026-12-19 CloudMesh Development Harness V1.0 统一规范整理）。
> 事实源仍是 [AGENTS.md](../../AGENTS.md)；本文件承载细则，AGENTS.md 承载入口与不可违背的硬约束。

### Ant Design 组件导入

```tsx
// ❌ 错误：使用点链式访问 CompoundedComponent
Form.Input
Form.TextArea
Form.Select

// ✅ 正确：使用命名导入
import { Input, TextArea, Select } from 'antd';
```

### 组件迁移（Ant Design 升级）

| 旧API | 新API |
|-------|-------|
| `Space direction="vertical"` | `Space orientation="vertical"` |
| `Tabs.TabPane` | `items` 属性数组 |
| `Form.useForm()` | `const [form] = Form.useForm()` |

### Ant Design `Space.direction` 零新增规则（强制）

Ant Design 已弃用 `Space` 组件的 `direction` 属性。所有新代码和修改过的代码必须使用 `orientation`，禁止继续新增或复制 `Space direction={...}`。

```tsx
// ❌ 禁止：deprecated API
<Space direction="vertical" />
<Space direction={isMobile ? 'vertical' : 'horizontal'} />

// ✅ 正确
<Space orientation="vertical" />
<Space orientation={isMobile ? 'vertical' : 'horizontal'} />
```

- 本规则只针对 `Space.direction`；其他组件仍按其当前类型定义和官方 API 使用，不得机械替换同名但未弃用的属性
- 修改包含 `Space` 的旧组件时，应同步将该组件内现存的 `direction` 迁移为 `orientation`
- 禁止使用 props 展开、类型断言或封装别名规避弃用检查
- Code Review 必须检查新增行是否出现 `<Space ... direction=` 或传给 `Space` 的 `direction` 属性

提交前执行增量检查：

```bash
git diff --unified=0 -- '*.tsx' '*.jsx' | rg '^\+.*<Space\b[^>]*\bdirection\s*='
```

命中即视为违规，必须改为 `orientation`；完成后运行 `cd itsm-frontend && npm run type-check`。

### Ant Design v6 旧 API 零新增规则（强制）

本项目使用 Ant Design v6。新代码禁止继续使用 v4/v5 遗留或已弃用 API；修改旧组件时，应一并迁移该组件内触达的旧 API：

| 禁止写法 | 统一写法 |
|---------|---------|
| `Modal/Drawer visible={...}` | `open={...}` |
| `destroyOnClose` | `destroyOnHidden` |
| `Card bodyStyle={...}` | `styles={{ body: ... }}` |
| `Dropdown overlay={...}` | `menu={...}` |
| `Select dropdownRender={...}` | `popupRender={...}` |
| `Select onDropdownVisibleChange` | `onOpenChange` |
| `Tabs.TabPane` | `Tabs items` |

- 不得通过 `as any`、props 展开或自建兼容包装器继续传递废弃属性
- `visible` 等名称可用于项目自有组件，但 Ant Design 组件必须使用当前 API；Review 时应识别组件归属，不能机械全局替换
- 新增或修改 Ant Design 代码后必须运行 `cd itsm-frontend && npm run lint:antd && npm run type-check`
- 发现 `lint:antd` 未覆盖的新弃用告警时，应同步扩展 `tools/check-antd-legacy.sh`，防止同类问题再次进入

### Ant Design 反馈 API 与上下文（强制）

禁止直接使用静态 `message`、`notification` 和 `Modal.confirm/info/success/error/warning`。静态方法无法可靠继承主题、locale 和 App 上下文，统一从 `App.useApp()` 或项目已有 Hook 获取实例：

```tsx
// ❌ 禁止
import { message, Modal } from 'antd';
message.success('保存成功');
Modal.confirm({ title: '确认删除？' });

// ✅ 正确
import { App } from 'antd';

const { message, modal, notification } = App.useApp();
message.success('保存成功');
modal.confirm({ title: '确认删除？' });
```

- 非 React 模块不得直接导入静态反馈 API；应由调用方注入反馈能力，或通过项目统一的反馈/错误处理抽象返回结果
- 测试使用项目已有的 Ant Design `App` 测试 wrapper，不得为了方便退回静态 API
- 禁止在局部页面重复嵌套 `<App>` 修复上下文；优先复用根布局中的 `AntdProvider`/`App`，确有独立根节点时除外

### TypeScript 类型安全零新增规则（强制）

项目已启用 `strict`。新代码和修改行禁止使用类型逃逸掩盖契约问题：

- 禁止新增显式 `any`、`as any`、`@ts-ignore`、`@ts-nocheck` 或无理由的非空断言 `!`
- 外部/动态数据先使用 `unknown`，再通过类型守卫、schema 校验或判别联合收窄
- Ant Design 表格、表单、Select 等使用官方泛型和事件类型，禁止用 `columns as any`、`values: any` 绕过错误
- API client 必须声明准确的请求/响应泛型；禁止用 `(response as any)?.data ?? response.items ?? response` 猜测多套响应结构
- 测试需要构造非法输入时，可在最小范围使用明确注释的断言；生产代码不得复制测试中的类型逃逸
- 遇到类型错误应修复 DTO、Mapper、API 类型或组件泛型的根因，不得仅以“让 type-check 通过”为目标加入断言

### React Hook 正确性（强制）

- 禁止新增 `eslint-disable react-hooks/exhaustive-deps`；依赖不稳定时用 `useCallback`、`useMemo`、拆分 effect 或调整数据流解决
- Effect 必须清理 timer、subscription、AbortController、observer 和事件监听器，避免卸载后更新状态
- 基于旧状态计算新状态时使用函数式更新，例如 `setItems(previous => ...)`
- 不得在条件、循环、嵌套函数或普通工具函数中调用 Hook

### Frontend Hook 设计基线（Pattern A–G / 审查 H1–H7，强制）

本节是 `src/lib/hooks/` 下 React Hook 的设计与审查基线。新建 hook 必须满足 **Pattern A–G**；code review 按 **H1–H7** 清单拦截。Pattern 来源于 2026-08-08 对 incidents/tickets 模块的重构审查。

#### Pattern A–G（必须满足）

| # | 模式 | 正例 | 反例 |
|---|------|------|------|
| **A** | **requestId 守卫**：async hook 在 deps 变化引发重取时，必须用 `requestIdRef` 防止 stale response 覆盖新数据。 | `useIncidentsQuery.ts` 多检查点（incidents + user enrichment 都守） | `useTickets.ts` 直接 `setTickets(response.tickets)` |
| **B** | **Ref-based 最新值**：`useCallback` 闭包需要最新 state 但身份必须稳定时，用 `useRef` + `ref.current` 读取。 | `useTableKeyboardNav.ts` 的 `handlersRef`；`useTickets.ts` 的 `filtersRef` + `fetchTrigger` 计数器 | `useAccessibility.tsx useKeyboardShortcuts` 每次 `shortcuts` 变都重新绑定监听器 |
| **C** | **useEffect deps 纪律**：deps 必须列出所有 effect 内读取的响应式值；不多不少。 | `useTableKeyboardNav.ts` deps = `[enabled, rows, activeIndex]`（handlers 不在 deps，由 ref 读） | deps 含 `message`（`App.useApp()` 身份变化导致 churn） |
| **D** | **批量操作 partial-failure**：批量 hook 必须用 `Promise.allSettled`，返回 per-id 明细（`{successCount, failedIds, errors}`），让 UI 能保留失败项供重试。 | `useIncidentBatchOps.runBatch` + `useTickets.batchDeleteTickets` 的 `BatchDeleteResult` | `useBatchOperations.useBatchDeleteTicketsMutation` 仍用 `Promise.all` |
| **E** | **批量并发上限**：浏览器单 origin 连接池 ~6，批量 fan-out 必须并发限流（建议 5）。 | `useIncidentBatchOps` 的 `BATCH_CONCURRENCY = 5` worker pool | `useTickets.batchDeleteTickets` 1000 ids ⇒ 1000 并发请求 |
| **F** | **errorMessage ref**：i18n/本地化错误文案若通过 options 传入，必须用 ref 读取，避免 re-fetch。 | `useIncidentsQuery.ts` 的 `errorMessageRef` | 把 `t()` 返回值直接放进 deps |
| **G** | **稳定 callback 身份**：返回的 callback 若会被 caller 放进 `useEffect` deps，必须用空 deps + ref 模式保持身份稳定。 | `useErrorHandler` 的 `handleError`；`useFeedback` 全部 callback 单依赖 | `useCache.fetchData` deps 含调用方传入的 `fetcher` |

#### H1–H7 审查拦截清单

| # | 缺陷类别 | 触发场景 | 阻断？ |
|---|----------|----------|--------|
| **H1** | **stale-index 越界** | 列表缩小时键盘 cursor 未 clamp，按 `o` 调到 `undefined` 行 | ✅ 阻断 |
| **H2** | **批量失败清空选择** | 部分失败时 `setSelectedRowKeys([])` 让失败项无法重试 | ✅ 阻断 |
| **H3** | **N+1 enrichment** | 列表每次拉取都附带 user 目录拉取，无 gate | ⚠️ 警告；超 100 用户的租户必须修 |
| **H4** | **批量失败无明细** | `Promise.all` 任一失败整批 reject，UI 只显示"失败" | ✅ 阻断 |
| **H5** | **监听器每次 render 重绑** | `useEffect` deps 含 closure 变量，未用 ref | ⚠️ 警告 |
| **H6** | **批量并发无上限** | 500 ids 同时 fire，浏览器连接池耗尽，触发 429 误判为业务失败 | ✅ 阻断 |
| **H7** | **状态混用** | hover 与 keyboard 共享同一 `activeIndex` 互相覆盖 | ⚠️ 警告 |

#### 实施要点

- **新 hook 提交 checklist**：(1) Pattern A–G 全部满足；(2) 含至少 3 个单测覆盖 happy / partial / failure 路径；(3) 含 requestId race 回归测试（mock 两次慢速响应，先返回旧数据，断言 UI 显示新数据）。
- **重写旧 hook**：从 `src/lib/hooks/` 顶部开始；旧 hook 缺哪个 pattern 就加哪个，不要为了"完整性"重写没有问题的部分。
- **UI 反模式**：本节不重复；见 `itsm-frontend/RULES/FRONTEND-NO-GO.md` 与 `UI-DEVELOPMENT.md`。
- **CI 集成**：`docs/code-review-guide.md` §3 检查清单为本节的扩展形式；reviewer 看到 H1–H7 任一即按对应 pattern 圈回。

### 富文本与 HTML 渲染安全（强制）

- 禁止新增未经净化的 `dangerouslySetInnerHTML`
- 知识文章、评论、工单描述、AI 输出和外部连接器内容必须先经过项目统一的 `SafeContent` 或 DOMPurify 净化
- 禁止用正则、自制字符串替换或“内容来自后端”作为跳过净化的理由
- 净化策略变更必须包含 XSS 回归测试，至少覆盖 `script`、事件属性、`javascript:` URL 和危险 SVG

### 字段命名一致性

```typescript
// ❌ 错误：与后端API不匹配
threshold_percent
notify_owners

// ✅ 正确：与API响应类型一致
thresholdPercentage
notifyOwners
```

### 类型检查

```bash
cd itsm-frontend && npm run type-check
```

