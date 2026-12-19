---
alwaysApply: false
description: ITSM API 契约适配提示（规范正文见 AGENTS.md 与 docs/standards/api-contract.md）
---

# API 契约（Trae 适配层）

**规范正文：`docs/standards/api-contract.md`**（由 `AGENTS.md` 迁出）。
本文件只列入口与速查。

## 入口

- 后端 DTO/Mapper/Router 是服务端契约来源；前端 `src/lib/api/` 必须逐字段匹配。
- 完整规则读 `docs/standards/api-contract.md`。

## 速查

- 统一响应 `{ code, message, data }`；`code: 0` 成功。
- 列表响应 `data: { items, total, page, pageSize, totalPages }`；字段名固定 `items`。
- 请求分页字段固定 `page` / `pageSize`；**禁止** `size`/`limit`/`offset` 别名。
- 前端 URL 必须是可静态解析的模板字面量；**禁止**字符串拼接路径。
- **禁止**多字段兼容写法（`response.items ?? response.data ?? []`）——
  这会掩盖后端 DTO 错误并制造永久双轨。
