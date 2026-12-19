# Harness 层：任务身份、认领、租约与交接

Harness 负责**执行期状态**：任务身份、文件认领、租约、环境、Worktree 生命周期、
质量门禁接线与交接证据。与之对应的 Guidance（长期规范）在根 [AGENTS.md](../../AGENTS.md)。

## 组成

| 能力 | 实现 | 规范位置 |
|:--|:--|:--|
| 任务身份与文件认领 | `scripts/parallel/session-ledger.py` | AGENTS.md §4 |
| 认领互斥（flock + O_EXCL） | `scripts/parallel/claims.py` | AGENTS.md §4 |
| 统一启动入口 | `scripts/parallel/agent-enter.sh` | AGENTS.md §4 |
| Claude Code 强制 Hook | `scripts/parallel/hooks/pretooluse_claim.py` | AGENTS.md §4 |
| 认领回归测试 | `scripts/parallel/tests/test_claims.py`（36 用例） | AGENTS.md §9 |
| CI 归因 | `scripts/parallel/ci-attribution.py`、`ci-attribution-map.json` | AGENTS.md §9 |
| 提交前门禁 | `scripts/parallel/gate-at-head.sh` | AGENTS.md §10 |
| 运行清单 | `scripts/parallel/run-manifest.py` + `run-manifest.schema.json` | AGENTS.md §12 |
| 历史资产快照 | `docs/harness/worktree-inventory-v6.3-snapshot.md` | AGENTS.md §5 |

## 边界

- **同仓库多 worktree**：共享一份账本（解析到主工作树），互斥有效。
- **跨机器 / 独立 clone**：各自一套账本，**无法互斥**；跨机协作靠 PR 状态。
- 不得手工复制 Ledger 文件作为长期方案。
