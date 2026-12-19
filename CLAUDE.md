# CLAUDE.md

Claude Code 的**项目适配入口**。规范唯一事实源是 [AGENTS.md](./AGENTS.md) —— 开工前请先完整阅读它。

本文件不承载规范正文，只做两件事：告诉 Claude Code 去读哪里、保留 Claude Code 特有的必要配置。

## 必读

- **[AGENTS.md](./AGENTS.md)** — 统一研发规范（架构、分层、租户红线、测试与验收标准、
  Git/PR/CI 流程、发布审批边界、任务完成定义）。**这是唯一事实源。**
- 领域细则按需加载，索引见 AGENTS.md §6：`docs/standards/api-contract.md`、
  `docs/standards/typescript.md`、`docs/standards/data-conventions.md`、
  `docs/standards/file-naming.md`。

## Claude Code 特有约定

- **强制认领**：`.claude/settings.json` 配置了 `PreToolUse` hook
  （`scripts/parallel/hooks/pretooluse_claim.py`）。当 `ITSM_CLAIM_HOOK_STRICT=1` 时，
  修改未被当前会话认领的文件会被**阻断**。
- **进入任务前先认领**：

  ```bash
  scripts/parallel/agent-enter.sh --id <session-id> --claim "path/a,path/b" -- <command>
  ```

  或手动登记后导出 `ITSM_SESSION_ID`：

  ```bash
  python3 scripts/parallel/session-ledger.py enter --id <session-id> --claim "path/a,path/b"
  export ITSM_SESSION_ID=<session-id>
  ```

- **结束时释放**：`python3 scripts/parallel/session-ledger.py release --id <session-id>`。
- 不修改用户全局 Claude Code 配置（`~/.claude/`）。

## 事实源层级

源码、迁移、运行时 API 与当前 CI 优先于任何文档。详见
[docs/documentation-governance.md](./docs/documentation-governance.md)。

<!-- SPECKIT START -->
<!-- SPECKIT END -->
