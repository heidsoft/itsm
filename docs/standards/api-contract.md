# API 响应规范

> 本文件由 AGENTS.md 迁出（2026-12-19 CloudMesh Development Harness V1.0 统一规范整理）。
> 事实源仍是 [AGENTS.md](../../AGENTS.md)；本文件承载细则，AGENTS.md 承载入口与不可违背的硬约束。

### Handler 必须返回 DTO，禁止直接返回 Ent 模型

- ✅ `common.Success(c, dto.ToTicketResponse(ticket))`
- ❌ `common.Success(c, ticket)` // ticket是*ent.Ticket

### 使用已有的Mapper函数

- `dto.ToTicketResponse()` / `ToTicketResponseList()`
- `dto.ToIncidentResponse()` / `ToIncidentResponseList()`
- `dto.ToUserDetailResponse()` / `ToUserDetailResponseList()`
- `dto.ToTenantResponse()` / `ToTenantResponseList()`

### List响应必须通过Service层转换

- Service层返回 `*TicketListResponse` 而非 `[]*ent.Ticket`
- Handler 层使用 Mapper 包装单个对象

### API 契约单一事实来源（强制）

每个接口只能有一套正式契约。后端 DTO、Mapper 和 Router 是服务端实现依据，前端 `src/lib/api/` 类型与调用必须逐字段匹配；禁止让页面、Hook 或组件自行猜测接口结构。

- 成功响应统一为 `{ code: 0, message: string, data: T }`；业务成功不得返回 `code: 200`、`success: true` 等第二套标识
- 失败响应仍遵循 `{ code, message, data }`，HTTP status 表达传输层结果，业务 `code` 表达应用错误；两者职责不得混用
- 单对象响应的 `data` 直接承载 DTO，不得额外嵌套 `{ data: { data: ... } }`
- 新增列表接口统一使用 `data: { items, total, page, pageSize, totalPages }`；领域名只出现在 item 类型中，不得把 `items` 改成 `tickets`、`incidents`、`records` 或 `list`
- 请求分页字段统一为 `page`、`pageSize`；响应统计字段统一为 `total`、`totalPages`，禁止同时支持 `size`、`limit`、`offset`、`totalCount` 等别名，除非接口本身采用经过评审的另一种分页协议
- 请求 DTO、响应 DTO、查询参数、前端类型、Mock 和测试夹具必须在同一变更中更新
- API 字段新增、删除、改名或类型变化属于契约变更，必须先更新 DTO/Mapper 和契约测试，再更新前端调用；禁止只修前端适配

标准列表响应示例：

```json
{
  "code": 0,
  "message": "success",
  "data": {
    "items": [],
    "total": 0,
    "page": 1,
    "pageSize": 20,
    "totalPages": 0
  }
}
```

### API URL 与路由规范（强制）

- 后端注册路由是 URL 契约的唯一来源；前端路径必须与实际 Gin Router 的 HTTP method、完整前缀、静态段和动态段一致
- API 统一使用 `/api/v1` 前缀；资源路径使用复数、全小写 `kebab-case`，例如 `/api/v1/service-requests/:id`
- 动态资源标识放在路径段中：后端使用 `:id`，前端使用包含 `${ticketId}` 的模板字面量；禁止用字符串拼接隐藏路径结构
- CRUD 使用 HTTP method 表达动作：`GET /tickets/:id`、`POST /tickets`、`PATCH /tickets/:id`、`DELETE /tickets/:id`；禁止新增 `/getTicket`、`/create-ticket` 等 RPC 风格路径
- 非 CRUD 领域动作采用资源下的明确动作段并保持审计语义，例如 `POST /changes/:id/approve`；不得把动作伪装成查询参数
- 查询参数只用于过滤、排序、搜索和分页，字段必须使用 camelCase；禁止同时发送 `pageSize` 与 `size` 或 `assigneeId` 与 `assignee_id`
- 页面和组件不得直接拼 API URL 或调用裸 `fetch/axios`；统一通过 `src/lib/api/` 客户端，并复用模块内静态 base path 常量
- 禁止在多个 API client 为同一后端资源维护不同 base path；跨领域调用应复用资源所属 API client
- 修改或新增路由时，必须同时更新 Router、权限/RBAC 注册、前端 API client、Mock、契约测试和相关文档；隐藏菜单不能替代后端路由授权

前端 API 路径应保持静态可分析：

```typescript
const TICKETS_PATH = '/api/v1/tickets';

httpClient.get<TicketResponse>(`${TICKETS_PATH}/${ticketId}`);
```

禁止无法被契约测试可靠解析的写法：

```typescript
httpClient.get('/api/v1/' + resource + '/' + id);
```

### 请求/响应多字段兼容零新增（强制）

禁止用多个候选字段“兼容”不确定契约。以下写法会掩盖后端 DTO 错误并制造永久双轨，均不得新增：

```typescript
// ❌ 禁止
const items = response.items ?? response.incidents ?? response.data ?? [];
const pageSize = response.pageSize ?? response.size ?? 20;
const total = response.total ?? response.totalCount ?? items.length;
const id = response.id ?? response.ID;
```

必须按唯一 DTO 读取：

```typescript
// ✅ 正确
const { items, total, page, pageSize, totalPages } = response;
```

- 禁止同一请求同时发送新旧字段，或同一响应同时返回多个同义字段
- 禁止在通用工具中做递归 camelCase/snake_case 猜测、`data.data` 自动解包或按字段存在性推断响应版本
- 禁止使用 `||` 给数字、布尔值和字符串字段兜底，因为 `0`、`false`、空字符串可能是合法值；可选字段应在 DTO 中明确定义，并只对该字段使用 `??`
- 默认值只能用于契约明确声明为可选的字段，不能用默认值隐藏必填字段缺失
- 历史接口迁移必须使用明确、局部、可删除的 adapter，写明旧版本、移除条件和跟踪事项；adapter 不得进入页面、Hook、领域 Store 或通用响应工具
- 若后端与前端不一致，应修复后端 DTO/Mapper 或前端声明中的错误一方，并添加回归测试；不得用多字段 fallback 让两套错误格式继续共存

### API 契约验证（强制）

涉及 Router、Handler DTO、查询参数或 `src/lib/api/` 的变更，至少执行：

```bash
cd itsm-frontend
npm run test:unit -- --runTestsByPath src/lib/__tests__/api-contract.test.ts
npm run type-check
```

- 契约测试必须使用完整路径和准确 HTTP method，禁止用 `stringContaining`、宽泛正则或只断言部分 URL
- 动态 base path 导致契约扫描器无法解析时，优先改成静态常量；不得直接加入跳过列表
- `KNOWN_UNMATCHED_FRONTEND_PATHS`、禁用契约或其他 allowlist 只能用于有产品开关且有明确原因的临时例外，不得用于绕过真实路由漂移
- 当前路由契约测试主要校验 URL；新增或修改接口还必须增加请求 DTO、响应 DTO 和分页字段的行为测试

### 字段命名规范

- Ent/Go 字段使用 Go 导出命名（`AssigneeID`、`TicketNumber`），对应数据库列使用 snake_case（`assignee_id`、`ticket_number`）
- 所有 HTTP 接口字段统一使用 camelCase（`assigneeId`、`ticketNumber`），前端不得继续传播 snake_case
- 请求 DTO、响应 DTO、JSON tag、query/form 参数、动态 Map key 都必须使用 camelCase
- Mapper 负责持久化模型与 API DTO 之间的转换；禁止为省事直接序列化 Ent 模型

