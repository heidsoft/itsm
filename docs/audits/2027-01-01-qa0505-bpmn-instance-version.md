# QA-0505 历史流程实例必须使用绑定版本

基线 `6dcfb1c40c45ac7fe64251458bb3566022f458ce`，C01。本轮范围为启动后历史实例的名称、定义图和当前节点。主干集成和人工验收待完成。

## 业务契约与根因

同租户、同 Key 的新定义发布后，旧实例仍以 `process_instances.process_definition_id` 为准。实例自身的整数修订号不能用于选版。旧处理器按 Key 查最新名称，详情组件再次按 Key 拉最新 XML，旧节点被删除时可能看不到高亮，节点复用时可能误读。

实例列表弹窗或详情 → WorkflowInstanceDetail → WorkflowApi → /api/v1/bpmn/process-instances → WorkflowHandler → 实例 DTO → GetDefinitionSummaries → Ent → PostgreSQL。启动、列表和详情共用按租户和绑定 ID 的批量投影，校验 Key，允许历史定义停用。前端按 Key 和定义版本取 XML，由 BPMNDiagramPreview 标记实例当前节点。绑定缺失或异常时保留实例，禁止使用最新版。重试可刷新实例或重载图。无业务写入、迁移、补数据、权限、异步命令或 Worker 变更。

## 验证记录

- FAIL 修复前，TestInstanceBoundDefinition 将老版本名称读成新版本名称，列表及详情均缺少定义版本。组件实际只传 Key，3 项失败。
- PASS 修复后，实例修订号 18 与定义版本 1.0.0/1.1.0 分开，精确取回 XML。覆盖跨租户错误绑定、Key 不符、旧响应迟到、缺版本、响应版本不符，保留默认最新导出和指定版本启动对照。
- PASS 反向验证，编译时仅用基线 workflow.go 覆盖修复，两个新增 Go 测试均重新失败。仅换回旧详情组件，5 项重新失败。还原后四组 Jest 116 项、TypeScript、静态门禁 8 项通过。Go 在基线导出目录复用编译缓存，覆盖的 Go 源文件与工作树逐一比对。
- PASS BPMN 领域 88 项，另 5 项连接池测试初次未配置数据库，专用 PostgreSQL 库精确补跑 5 项通过、零跳过。
- FAIL 前端 npm run lint:antd，基线独立复跑同样命中 CatalogApprovalChainSelect.tsx 的 102、113、116 行。
- NOT_RUN 完整登录、设计器保存发布、审批完成、生产镜像及升级。无产品成熟度升级。

## Chromium 与 PostgreSQL 17

隔离夹具在租户 1 写入流程定义，使用真实 Gin 路由与引擎启动第一条实例，停用旧定义并设置同 Key 新定义后默认启动第二条。测试注入用户 7，浏览器在本机测试页面挂载真实详情组件、客户端和 BPMN 渲染器，先打开旧实例的流程进度，再切至新实例。未模拟业务响应。两个用户任务均待指派。

| 实例 | 数据库定义版本 / 活跃 | 数据库状态 | DOM 高亮元素 | 审计 |
|---|---|---|---|---|
| PI-c10-flow-1798815858878394000 | 1.0.0 / 否 | running | Task_Review0 | started，用户 7 |
| PI-c10-flow-1798815858903557000 | 1.1.0 / 是 | running | Task_Review1 | started，用户 7 |

两个实例各自的详情、tasks、timeline 和 process-definitions/c10-flow?version=对应版本共 8 次 GET 均 HTTP 200、业务码 0。实例切换后审计仍为两条启动记录。测试页面 favicon 请求 404，不涉及业务请求。
