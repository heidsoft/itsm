# 数据结构约定

> 本文件由 AGENTS.md 迁出（2026-12-19 CloudMesh Development Harness V1.0 统一规范整理）。
> 事实源仍是 [AGENTS.md](../../AGENTS.md)；本文件承载细则，AGENTS.md 承载入口与不可违背的硬约束。

### 前后端字段命名规范

| 层级 | 命名风格 | 示例 |
|------|---------|------|
| 后端 Go/Ent 字段 | PascalCase | `AssigneeID`, `TicketNumber`, `CreatedAt` |
| Ent/数据库列名 | snake_case | `assignee_id`, `ticket_number`, `created_at` |
| 后端 DTO JSON tag | camelCase | `assigneeId`, `ticketNumber`, `createdAt` |
| 后端 DTO 响应 | camelCase | `assigneeId`, `ticketNumber`, `createdAt` |
| 前端 TypeScript | camelCase | `assigneeId`, `ticketNumber`, `createdAt` |
| 数据库字段 | snake_case | `assignee_id`, `ticket_number` |

### 核心规则

1. **后端 → 前端**：DTO 必须使用 camelCase 响应
2. **前端 → 后端**：API 请求 payload 使用 camelCase
3. **数据库**：仅数据库列名、SQL 和持久化配置使用 snake_case；Go/Ent 字段本身使用 PascalCase
4. **Mapper 转换**：DTO 层负责 snake_case → camelCase 转换

### API 字段契约（单一事实来源）

- 所有 HTTP/JSON 交互字段统一使用 `camelCase`，包括请求体、响应体、JSON tag、查询参数、表单字段、排序/过滤字段、前端类型定义和运行时对象 key
- `snake_case` 仅允许出现在数据库列名、SQL、Ent 的 storage key/field 配置、数据库迁移及与明确要求 snake_case 的外部系统适配器内部
- Handler 不直接暴露 Ent 模型；进入接口边界前必须通过 DTO/Mapper 完成字段转换
- 新增接口时，先定义前端期望的 `camelCase` DTO，再在后端 Mapper 中完成 `snake_case` 到 `camelCase` 的映射
- 如历史接口仍返回 `snake_case`，应视为待修复兼容问题，不得复制到新 DTO、前端类型或新接口中；兼容逻辑必须集中在明确标注的适配层，并附迁移说明

### Snake_case 零新增规则（强制）

新代码不得在 API 与前端边界新增 snake_case。以下写法均属于违规：

- Go DTO 中出现 `json:"assignee_id"`、`form:"assignee_id"`、`query:"assignee_id"`
- Gin 中读取或输出 snake_case 参数，例如 `c.Query("assignee_id")`、`gin.H{"ticket_number": value}`
- `map[string]any`、事件 payload、Webhook payload 或审计 metadata 使用 snake_case key（外部协议明确要求时除外，且必须封装在适配器内）
- TypeScript interface/type、对象字面量、表单字段名、`URLSearchParams`、表格 `dataIndex` 或状态 Store 使用 `assignee_id`
- 为兼容旧接口而同时长期返回 `assigneeId` 和 `assignee_id`

正确示例：

```go
type AssignTicketRequest struct {
    AssigneeID string `json:"assigneeId" form:"assigneeId"`
}

common.Success(c, gin.H{
    "ticketNumber": ticket.TicketNumber,
    "assigneeId":   ticket.AssigneeID,
})
```

```typescript
const query = new URLSearchParams({ assigneeId });
const payload = { ticketNumber, assigneeId };
```

外部系统确实要求 snake_case 时，必须在 connector/adapter 边界完成双向转换：核心 service、DTO 和前端仍使用 camelCase。禁止把外部协议字段直接泄漏到领域模型或公共 API。

### 提交前命名检查（强制）

涉及 API、DTO、前端类型或接口调用的变更，提交前必须检查本次新增行，而不是只依赖类型检查：

```bash
git diff --unified=0 -- '*.go' '*.ts' '*.tsx' | rg "^\\+.*(json|form|query):\\\"[a-z0-9]+_[a-z0-9_]+\\\"|^\\+.*[\\\"'][a-z][a-z0-9]*_[a-z0-9_]+[\\\"']"
```

- 命中后逐项确认；只有数据库/SQL/迁移、测试夹具中的数据库字段、或封装后的外部协议适配器可以保留
- 对允许的命中，应在代码附近注明边界原因，避免后续 Agent 误用
- 检查无违规后，仍需运行 `npm run type-check`、相关前端测试及后端相关包测试
- Code Review 必须将“新增 snake_case 是否逃出持久化/适配器边界”列为独立检查项

### 请求体与响应体示例

```json
{
  "serviceCatalogId": "svc_123",
  "assigneeId": "user_001",
  "notifyOwners": true,
  "thresholdPercentage": 85
}
```

对应数据库/Schema 字段可为：`service_catalog_id`、`assignee_id`、`notify_owners`、`threshold_percentage`。

### 响应类型驼峰约定

所有 API 响应类型必须使用驼峰命名：

```typescript
// ✅ 正确：使用驼峰命名的响应类型
interface TicketResponse {
  id: string;
  ticketNumber: string;
  title: string;
  assigneeId: string;
  status: string;
  createdAt: string;
  updatedAt: string;
}

// ❌ 错误：使用蛇形命名
interface TicketResponse {
  id: string;
  ticket_number: string;  // 不符合规范
  assignee_id: string;   // 不符合规范
}
```

### DTO Mapper 实现规范

```go
// ✅ 正确：在 DTO 层完成转换
func ToTicketResponse(ticket *ent.Ticket) *TicketResponse {
    return &TicketResponse{
        ID:           ticket.ID.String(),
        TicketNumber: ticket.TicketNumber,
        Title:        ticket.Title,
        AssigneeID:   ticket.AssigneeID,      // Ent 字段 snake_case
        Status:       ticket.Status,            // Ent 字段 snake_case
        CreatedAt:    ticket.CreatedAt.Format(), // 转换为字符串
        UpdatedAt:    ticket.UpdatedAt.Format(),
    }
}

// ❌ 错误：直接返回 Ent 模型
func GetTicket(c echo.Context) error {
    ticket, _ := svc.GetTicket(...)
    return c.JSON(200, ticket) // 泄漏 Ent 模型
}
```

