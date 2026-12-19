#!/usr/bin/env python3
"""Claude Code PreToolUse hook：阻止修改「被其他活跃会话认领」的文件。

接入方式（`.claude/settings.json`，随仓库入库，非提示词）：
    "hooks": {
      "PreToolUse": [{
        "matcher": "Write|Edit|MultiEdit|NotebookEdit",
        "hooks": [{"type": "command",
                   "command": "python3 \\"$CLAUDE_PROJECT_DIR/scripts/parallel/hooks/pretooluse_claim.py\\""}]
      }]
    }

行为（读取共享账本 `.workbuddy/parallel/`，与 session-ledger 同源）：
  - 文件未被任何活跃会话认领           -> exit 0 放行
  - 文件被认领，且 ITSM_SESSION_ID==持有者 -> exit 0 放行（持有者本人）
  - 文件被其他活跃会话认领             -> exit 2 阻断（stderr 反馈给模型）
  - 账本/git 解析异常                  -> exit 0 放行（fail-open：治理脚本
    自身故障不得阻断研发，但告警写 stderr 供排查）

这是「修改代码前必须认领」在工具层的强制执行点（验证点 2/3），
与提示词纪律（AGENTS.md / SKILL.md）互为兜底，不替代。
"""

from __future__ import annotations

import json
import os
import sys
from pathlib import Path

HOOK_DIR = Path(__file__).resolve().parent
sys.path.insert(0, str(HOOK_DIR.parent))
import claims as claimlib  # noqa: E402

# 只拦「写文件」类工具；读操作不设卡。
WRITE_TOOLS = {"Write", "Edit", "MultiEdit", "NotebookEdit"}


def main() -> int:
    try:
        payload = json.load(sys.stdin)
    except Exception:
        return 0  # 非 JSON 输入：不干预

    tool = payload.get("tool_name") or ""
    if tool not in WRITE_TOOLS:
        return 0

    tool_input = payload.get("tool_input") or {}
    file_path = tool_input.get("file_path") or tool_input.get("notebook_path") or ""
    if not file_path:
        return 0

    script = HOOK_DIR.parent / "session-ledger.py"
    try:
        # 以 Claude 会话的工作目录为路径根：会话在哪个树里干活，
        # 就用哪个树把绝对路径规范成账本里的相对认领。
        root = Path(payload.get("cwd") or "") or claimlib.script_tree_root(script)
        ledger = claimlib.shared_ledger_dir(script)
        sessions = claimlib.read_sessions(ledger / "sessions")
        active = claimlib.active_claims(
            sessions, root, lease_seconds=claimlib.DEFAULT_LEASE_SECONDS
        )
        norm = claimlib.normalize_path(file_path, root)
    except Exception as exc:  # noqa: BLE001 —— fail-open 是有意设计
        print(f"[claim-hook] 告警：账本读取失败，放行（fail-open）：{exc}",
              file=sys.stderr)
        return 0

    if not norm:
        return 0

    mine = os.environ.get("ITSM_SESSION_ID", "")
    overlapping = [(p, owners) for p, owners in active.items()
                   if claimlib.paths_overlap(norm, p)]

    # strict 模式（agent-enter.sh 启动的会话自动开启）：
    # 「修改前必须认领」在工具层强制 —— 文件必须被本会话认领覆盖才放行。
    if os.environ.get("ITSM_CLAIM_HOOK_STRICT") == "1":
        if mine and any(mine in owners for _, owners in overlapping):
            return 0  # 本会话已认领（含目录认领覆盖）
        if not overlapping:
            print(
                f"拒绝修改：{norm} 未被本会话认领（strict 模式，修改前必须认领）。"
                f"先运行 session-ledger.py enter --id <本会话> --claim {norm}"
                "（同 id 重入会更新认领），或经 agent-enter.sh 启动本会话。",
                file=sys.stderr,
            )
            return 2
        blocking = sorted({o for _, owners in overlapping for o in owners if o != mine})
        print(
            f"拒绝修改：{norm} 正被并行会话 {', '.join(blocking) or '未知会话'} 认领"
            f"（账本 {ledger}）。请改变认领范围、与对方协调，"
            "或由对方 release / enter --force-reclaim 后重试。",
            file=sys.stderr,
        )
        return 2

    # 默认模式：只阻断「被其他活跃会话认领」的文件（持有者本人放行）。
    for other_path, owners in overlapping:
        blocking = [o for o in sorted(set(owners)) if o != mine]
        if blocking:
            print(
                f"拒绝修改：{norm} 正被并行会话 {', '.join(blocking)} 认领"
                f"（账本 {ledger}）。请改变认领范围、与对方协调，"
                "或由对方 release / enter --force-reclaim 后重试。",
                file=sys.stderr,
            )
            return 2
    return 0


if __name__ == "__main__":
    sys.exit(main())
