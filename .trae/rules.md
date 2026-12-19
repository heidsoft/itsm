# Trae 项目规则（适配层）

**规范唯一事实源是仓库根目录的 `AGENTS.md`** —— 开工前必须完整阅读它。
领域细则按需加载，索引见 `AGENTS.md` §6：

- API 契约与响应格式 → `docs/standards/api-contract.md`
- TypeScript / Ant Design v6 → `docs/standards/typescript.md`
- 数据结构与字段命名 → `docs/standards/data-conventions.md`
- 文件命名 → `docs/standards/file-naming.md`

本文件只保留 Trae 特有的最小适配说明，不复制规范正文。

## Trae 特有约定

- **任务入口**：Trae 无强制 Hook，执行任务前显式认领：

  ```bash
  scripts/parallel/agent-enter.sh --id <session-id> --claim "path/a,path/b" -- <command>
  ```

  或手动登记后 `export ITSM_SESSION_ID=<session-id>`，结束时
  `python3 scripts/parallel/session-ledger.py release --id <session-id>`。

- **规则文件**：`rules/` 下的分册与 `AGENTS.md` / `docs/standards/` 内容重叠，
  已收敛为「本文件指向统一事实源 + 工具特有提示」，不再各自维护规范正文。
- **技能**：`skills/` 下的 Skill 是**可重复执行的专项能力**（测试、CI 修复、E2E、
  UX 巡检、路线图管理等），与规范正文不重复，保留。

## UI 快速提示

- 组件库：Ant Design v6；样式优先 Tailwind / CSS Modules。
- 图标统一用 `lucide-react`（除非必须用 `@ant-design/icons`）。
