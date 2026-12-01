# 缺陷报告 — QA Run qa-20261125-225107

## QA-001 [P1] 全新无缓存构建失败：RecentVisitTracker 位于 QueryProvider 之外导致预渲染崩溃

- 模块: frontend / 根布局
- 环境: 纯 HEAD 隔离树 `7ac678529`，`docker compose build --no-cache itsm-frontend`
- Commit: `7ac67852977932b971c49f693fec6d52e5b47a9b`
- 严重度: **P1**（阻断全新构建/交付；历史增量缓存构建掩盖）
- 状态: 修复中

### 复现步骤
1. 从 HEAD 建立纯隔离树（`git archive HEAD`）
2. `docker compose build --no-cache itsm-frontend`
3. Next.js 编译成功（6min），在 `Generating static pages (0/148)` 阶段崩溃

### 实际结果
```
Error: No QueryClient set, use QueryClientProvider to set one
Export encountered an error on /(auth)/sso/callback/page, /(main)/sla-dashboard,
/(main)/licenses/new, /(main)/cmdb/cloud-resources, /admin/escalation-rules, /_not-found ...
⨯ Next.js build worker exited with code: 1
```
耗时 3443s，EXIT=1。证据：`build/frontend.log`。

### 根因
根布局 `src/app/layout.tsx` 中，`<RecentVisitTracker />`（内部调用 `useUserMenusQuery()`，
依赖 react-query 的 `useQuery`）被放在 `<QueryProvider>` **之前/之外**：

```tsx
<ThemeProvider>
  <RecentVisitTracker />        {/* ← useUserMenusQuery() 需要 QueryClient，此处尚未进入 Provider */}
  <ThemeHtmlClassSync />
  ...
  <ThemeConfig>
    <AntdProvider>
      <QueryProvider>           {/* ← Provider 太晚 */}
        ...{children}
```

SSG 预渲染期 React Query context 未建立 → `useQuery` 抛错 → 148 页预渲染中断。
运行时客户端 hydration 因加载顺序侥幸可用，故长期未被察觉，增量缓存构建也掩盖了该问题。

### 修复方案（最小改动）
将 `<RecentVisitTracker />` 移至 `<QueryProvider>` 内部（`{children}` 之前），
使 `useUserMenusQuery()` 执行时 QueryClient context 已存在。

### 回归测试
1. 单测：断言根布局中 RecentVisitTracker 位于 QueryProvider 子树内（静态结构守卫）
2. 重新 `--no-cache` 构建前端：必须 EXIT=0，148 页全部预渲染成功
3. 浏览器验收：访问此前失败的 6 个路由，无 QueryClient console error

### 涉及文件
- `itsm-frontend/src/app/layout.tsx`（修复）
- 新增回归测试（待定）

--- 以下为后续归因补充 ---

## QA-002 [归因: 测试脚本时序, 非产品缺陷] WebSocket 握手 403

- 现象: 快速 `page.goto` 连续切换 10 页时，console 出现 `ws://.../ws/notifications?ticket=... 403`
- 归因: WS ticket 是一次性短期票据（TTL 30s, single-use），快速跳转触发前端重连竞态。
- 反向验证: 单页稳定观察 3 秒 → `/ws/ticket` 全部 HTTP 200，WebSocket 成功 opened 3 次并正常 close。
- 结论: **非产品缺陷**。nginx WebSocket upgrade 配置正确，后端票据鉴权正常。

## QA-003 [归因: 测试脚本, 非产品缺陷] dead-letter 查询 FAIL

- 现象: `prod-post-deploy-verify.sh` 报 `dead-letter count query failed`
- 根因: 脚本硬编码 `docker exec itsm-postgres-prod`，QA 栈容器名为 `itsm-qa-postgres`。
- 反向验证: 用正确容器名查询 `operational_commands WHERE status='dead_letter'` 返回 count=0，正常。
- 结论: 非产品缺陷；建议脚本参数化容器名。

## QA-004 [P3 观察, 未解决] 登录页 console error

- 现象: 未登录状态 console 出现 `refreshToken 不能为空`(400) 与 `auth/menus` 401。
- 归因: 前端在无 token 时仍尝试刷新会话/拉菜单，属边界行为，不阻断登录。
- 状态: OPEN（P3），建议后续优化前端避免无 token 发起 refresh。

## QA-005 [归因: 测试脚本, 非产品缺陷] 遗留 E2E spec 失败

- 现象: problems.spec.ts 4 FAIL（h1/.ant-table/textarea 选择器找不到）、smoke 登录 FAIL（TEST_USERS 硬编码旧口令 AdminProd2026!，覆盖环境变量）。
- 反向验证: 用语义化 locator + E2E_ADMIN_PASSWORD 的 qa-browser spec，10 页真实浏览器全 200、无 pageerror。
- 结论: 非产品缺陷；遗留 spec 与当前 UI/认证机制漂移。

---

## 修复实施（2026-11-26，会话 20261126-defect-fix-prerender）

分支 `fix/qa-prerender-queryclient-boundary`，提交 `d6b103213`（未 push）。
独立 worktree `~/itsm-qa-fix-20261126`，基于 origin/main `7ac678529`；主树 17 处 WIP 全程未碰。

| 缺陷 | 修复 | 验证证据 |
|:--|:--|:--|
| QA-001 [P1] | `<RecentVisitTracker/>` 从根布局移到 (main) 认证布局 ready 态子树 | 全新 `next build`（容器 npm ci + build）EXIT=0，**148/148 页预渲染通过**（修复前 0/148 崩溃）；`build/frontend-fix-verify.log` |
| QA-004 [P3] | 同上（tracker 只在认证后挂载，未登录页不再拉 /auth/menus） | 结构守卫断言挂载点在三态 early-return 之后；`src/app/__tests__/queryprovider-boundary.test.ts` |
| QA-003 [脚本] | `prod-post-deploy-verify.sh` 新增 `POSTGRES_CONTAINER` 环境变量（默认 itsm-postgres-prod 兼容生产） | QA 栈 `POSTGRES_CONTAINER=itsm-qa-postgres` 实测 **22 PASS / 0 FAIL**（此前 21/1） |

回归门禁全绿：jest 结构守卫 5/5 PASS（含反向验证）、type-check 0、eslint 0 warning、
docs-gate C.6 0 FAIL/0 WARN + C.7 0 FAIL/0 WARN。

**未解决/建议（未擅动，需人工审核）**：
- http-client 对所有 401 无条件 refresh、无公开端点白名单。挂载修复已消除当前 QA-004，但
  其他未登录态读端点仍可能产生 refresh 400 噪音。属影响面大的通用行为变更，未纳入本次最小修复。
- 建议 CI 增加「全新无缓存构建」门禁——增量缓存长期掩盖 QA-001 这类 Provider 边界缺陷。

**操作事故与恢复（如实披露）**：构建验证中曾在 `-v node_modules:/app/node_modules` 容器里
误执行 `npm install`（无 package.json 上下文），导致主树 node_modules 被重写；已用完好副本
`rsync -a` 恢复（670 包，next 15.5.12，.bin 完整）。主树依赖已验证恢复，无遗留影响。
