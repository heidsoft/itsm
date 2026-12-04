# 菜单缓存失效桥设计（菜单管理回归验收 · V4.0 r1）

## 1. 问题与证据

V4.0 要求复查「菜单修改后的缓存刷新」（§4.1）。基于 `origin/main@f03ad9fa5` 逐字核验，确认这是**真实的功能断链**，不是文档宣称：

- 菜单管理页 `src/app/(main)/admin/menus/page.tsx` 在新增/编辑/删除/切换启用/切换可见五处成功后均调用 `notifyMenusUpdated()`（`menu-api.ts:88-94`）派发 `itsm:menus-updated` 事件。
- 监听逻辑 `useInvalidateUserMenus()`（`useUserMenusQuery.ts:47-62`）已定义：监听该事件并 `invalidateQueries({ queryKey: ['auth','menus'] })`。
- **全仓 grep `useInvalidateUserMenus` 只有定义处，零调用点**——事件发出后没有任何监听者。
- 后果：Sidebar（`Sidebar.tsx:109`）、Header 面包屑（`breadcrumb-utils.ts:291`）、AdminRouteGuard（`AdminRouteGuard.tsx:40`）、RecentVisitTracker（`RecentVisitTracker.tsx:21`）共享的 `['auth','menus']` 缓存不会失效。叠加 `QueryProvider` 的 `staleTime=5min` 与 `refetchOnWindowFocus:false`，管理员改完菜单后导航可长时间不更新，甚至需重新登录/刷新整页才生效。

这是典型的「事件已派发、监听已定义、但没接线」形式化功能：接口齐全、代码齐全，用户价值为零。

## 2. 根因

`notifyMenusUpdated()` 与 `useInvalidateUserMenus()` 成对设计，后者依赖某个常驻组件挂载其 `useEffect` 监听。历史重构中挂载点丢失，只剩发布端与监听定义，中间"订阅者"缺位。因为事件派发是 fire-and-forget，缺失监听不会报错、不会有任何可观测信号，所以 CI/人工都难以发现。

## 3. 修复（最小）

- 新增不渲染 UI 的桥组件 `MenuCacheInvalidationBridge`（`components/common/`），内部仅调用 `useInvalidateUserMenus()`。
- 挂载到认证后的 `(main)/layout.tsx` ready 态子树，与 `RecentVisitTracker` 并列。

挂载点约束（对齐既有 QA-001/QA-004）：

1. **必须在根布局 `<QueryProvider>` 子树内**（QA-001）：桥内部用 `useQueryClient()`，放 Provider 之外会在 SSG 预渲染抛 `No QueryClient set`，增量缓存构建会掩盖、全新构建才暴露。
2. **必须只在认证后的 `(main)` 布局渲染**（QA-004）：未登录页注册菜单事件监听属无意义副作用，且三态提前 return 之后才是 ready 子树。

零 schema / 零迁移 / 零权限码 / 零路由 / 零 API 契约改动；只改 2 个既有生产文件 + 1 个新组件。

## 4. 测试与反向验证

- **行为全链路**（`useUserMenusQuery.test.tsx`，3 例）：挂载桥 + 消费组件，派发事件后菜单被重新拉取且渲染新值；不挂载桥时同样事件不触发重拉；卸载桥后不再响应（监听器随生命周期清理）。
- **装配契约**（`menucache-boundary.test.ts`，5 例）：桥挂载于 `(main)` 认证布局、不在根布局、位于 ready 态 return 之后、在 QueryProvider 子树内，含反向验证。
- **两路反向验证**（`cp` 备份 + `cmp` 逐字恢复）：
  - 中和桥内 `useInvalidateUserMenus()` → 正向用例精确变红（1064ms 超时在"重新拉取新值"），其余 2 例仍绿。
  - 从 layout 摘除桥挂载 → 装配契约 2 例精确变红，其余 3 例仍绿。

两路均证明测试能区分"接线"与"未接线"两条路径，非假绿。

## 5. 验收边界

- 前端 tsc 0 error、eslint 0 warning、全量单测通过（见当轮日志）。
- 浏览器验收：本分支未部署到运行栈，且为纯前端缓存接线修复，无后端/Schema 依赖；按真实栈可达性如实记录，不虚构登录后 UI 取证。
