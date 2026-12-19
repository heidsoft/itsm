# 文件命名规范

> 本文件由 AGENTS.md 迁出（2026-12-19 CloudMesh Development Harness V1.0 统一规范整理）。
> 事实源仍是 [AGENTS.md](../../AGENTS.md)；本文件承载细则，AGENTS.md 承载入口与不可违背的硬约束。

### 命名边界原则

- 接口字段命名与文件命名是两套规则：JSON/API 字段使用 `camelCase`，文件名按语言与框架约定执行
- 不要因为接口字段是 `camelCase`，就把 Go 后端文件命名成 `ticketService.go`
- 不要因为数据库字段是 `snake_case`，就把前端 TypeScript 文件命名成 `ticket_service.ts`
- 优先保持“看文件名就知道它属于哪一层、承担什么职责”

### 后端 (Go)

| 类型 | 命名风格 | 示例 |
|------|---------|------|
| Handler | `handler.go`（域内） | `handlers/ticket/handler.go` |
| Service | `*_service.go` | `ticket_service.go` |
| DTO | `*_dto.go` | `ticket_dto.go` |
| Schema | `*.go` (ent) | `ticket.go` |
| Middleware | `*_middleware.go` | `auth_middleware.go` |
| Repository | `*_repository.go` / `repository_impl.go` | `ticket_repository.go` |
| Router | `*_router.go` / `router.go` | `ticket_router.go` |

后端补充规则：

- Go 文件统一使用 `snake_case`
- 同一域的文件固定落在 `handlers/<domain>/` 内，按职责命名：`handler.go`、`service.go`、`repository.go`、`entity.go`
- 避免无语义后缀：`ticket_handler_new.go`、`ticket_final.go`、`ticket_temp.go`
- 若文件承载的是实现细分，可使用职责后缀：`ticket_query_service.go`、`ticket_mapper.go`

### 前端 (TypeScript/Next.js)

| 类型 | 命名风格 | 示例 |
|------|---------|------|
| 页面 | `page.tsx` | `tickets/page.tsx` |
| 组件 | `*.tsx` (PascalCase) | `TicketList.tsx` |
| 工具函数 | `*.ts` (camelCase) | `formatDate.ts` |
| API 客户端 | `*Api.ts` | `TicketApi.ts` |
| 类型定义 | `*.ts` | `types/ticket.ts` |
| Hooks | `use*.ts` | `useTicket.ts` |
| Store | `*Store.ts` / `use*Store.ts` | `ticketStore.ts` |

前端补充规则：

- React 组件文件使用 `PascalCase`
- Hook、工具函数、store、API client 文件使用 `camelCase`
- Next.js 路由目录使用 `kebab-case`，动态路由使用 `[id]` 形式
- 同一模块的页面、组件、API、类型命名尽量围绕同一个业务词根，例如 `ticket` / `Ticket`
- 避免混用风格：不要同时出现 `TicketList.tsx`、`ticket-list.tsx`、`ticket_list.tsx`

### 目录结构命名

```
src/
├── app/                    # Next.js App Router
│   └── (main)/            # 路由组 (括号命名)
│       └── tickets/       # 页面目录 (kebab-case)
│           ├── page.tsx
│           └── [ticketId]/
│               └── page.tsx
├── components/            # 组件目录 (按业务域分子目录)
│   ├── ticket/            # 领域组件目录
│   │   └── TicketList.tsx # 组件文件 (PascalCase)
│   └── ui/                # 通用组件
├── hooks/                 # 全局 Hooks
├── types/                 # 类型定义
└── lib/
    ├── api/               # API 客户端
    ├── hooks/             # 业务 Hooks
    ├── services/          # 前端服务层
    ├── store/             # Zustand stores
    └── utils/             # 工具函数
```

### 禁止的命名方式

- ❌ `TicketListComponent.tsx` → ✅ `TicketList.tsx`
- ❌ `ticket_service.ts` → ✅ `ticketService.ts`
- ❌ `get_tickets.go` → ✅ `ticket_service.go`
- ❌ `APIUtils.ts` → ✅ `apiUtils.ts`
- ❌ `ticketService.go` → ✅ `ticket_service.go`
- ❌ `ticket_list.tsx` → ✅ `TicketList.tsx`
- ❌ `ticket-list-api.ts` → ✅ `ticketApi.ts` 或 `TicketApi.ts`

