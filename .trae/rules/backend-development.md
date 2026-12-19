---
alwaysApply: false
description: ITSM 后端开发适配提示（规范正文见 AGENTS.md）
---

# 后端开发（Trae 适配层）

**规范唯一事实源：[AGENTS.md](../../AGENTS.md)。** 本文件只列 Trae 执行后端任务时的入口与易错点。

## 开工前

1. 读 `AGENTS.md` §1（架构与分层）、§7（Ent 与数据库）、§8（租户红线）、§9（测试标准）。
2. 需要细则时读 `docs/standards/api-contract.md` 与 `docs/standards/data-conventions.md`。
3. 认领文件后再动手（见 `.trae/rules.md`）。

## 硬约束速查

- 新代码进 `handlers/<domain>/`；**不得**创建 `controller/` 下的文件。
- 一个用例只有一个业务规则所有者；**禁止** `service/` 与域包各留一份实现。
- 改路由必须同步 `router/` + 权限注册 + 前端 API client + 契约测试。
- 手写 Ent schema 时，**用 `make entgen` 生成**（不要直接 `go generate ./ent` ——
  生成器与入仓基线存在版本漂移，`cmd/entgen` 用暂存目录 + SHA-256 同步，
  中断不会留半成品）；生产 schema 变更另配显式 SQL 迁移。
- 新 tenant-owned 表必须带 `tenant_id` 与匹配真实查询的索引。
- 改 `ent/schema` 后必须审查 generated diff，**禁止手改 generated 文件**。

## 测试

- 用 `stretchr/testify` 表驱动；DB 用 `enttest.NewClient()`。
- 必须覆盖真实 Router/Handler/Worker 入口；只测 helper 不算完成。
- 租户/权限/事务/并发/幂等/状态机改动需覆盖最高风险失败路径。
