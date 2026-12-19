---
alwaysApply: false
description: ITSM 前端 API 集成适配提示（规范正文见 AGENTS.md 与 docs/standards/typescript.md）
---

# 前端 API 集成（Trae 适配层）

**规范正文：`docs/standards/typescript.md` 与 `docs/standards/api-contract.md`。**
本文件只列入口与易错点。

## 入口

1. 读 `AGENTS.md` §9（测试与验收标准）。
2. 细则读 `docs/standards/typescript.md`（Ant Design v6、Hook 正确性）、
   `docs/standards/api-contract.md`（契约）。
3. 认领文件后再动手。

## 速查

- 服务端状态用 React Query 单一管理；**禁止**同一领域并行维护
  React Query / Zustand / 组件 local state 三份真相。
- Query key 必须含全部影响结果的过滤、排序、分页参数；mutation 后精确 invalidate。
- 请求竞态用 cancellation / AbortSignal / 请求身份解决；禁止旧响应覆盖新过滤结果。
- 列表 `rowKey` 用后端稳定 ID，**禁止**数组 index；分页排序由后端负责。
- 创建/更新/删除必须防重复提交，并区分 processing / success / conflict /
  permission denied / unavailable。
- Ant Design v6：`Space` 用 `orientation`（**不是** `direction`），
  `Modal/Drawer` 用 `open`，`Select` 用 `popupRender`。
