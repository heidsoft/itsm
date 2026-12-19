#!/usr/bin/env bash
# 统一受控启动入口 —— Codex、WorkBuddy 及任何不支持 Hooks 的 Agent 工具共用。
#
# 语义（治理强制落地，不是提示词）：
#   1. 启动任务前先登记任务身份（session-ledger enter，含文件认领）；
#   2. enter 失败（认领冲突/参数错误）则拒绝执行后续命令；
#   3. 执行命令期间导出 ITSM_SESSION_ID，供 pretooluse_claim.py 识别持有者；
#   4. 命令退出后无条件释放认领（无论成败），保证账本不残留。
#
# 用法：
#   agent-enter.sh --id <session-id> [--claim path[,path...]] [--note "任务说明"] -- <command> [args...]
#
# 示例：
#   scripts/parallel/agent-enter.sh --id 2026-12-19-v71-gate \
#     --claim scripts/parallel/claims.py -- bash -c 'make test'
#
# 退出码：enter 失败返回 1；否则返回被包裹命令的退出码。

set -o pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
LEDGER="$SCRIPT_DIR/session-ledger.py"

ID=""
NOTE=""
CLAIM_ARGS=()

while [ $# -gt 0 ]; do
  case "$1" in
    --id)
      ID="$2"; shift 2 ;;
    --claim)
      CLAIM_ARGS+=(--claim "$2"); shift 2 ;;
    --note)
      NOTE="$2"; shift 2 ;;
    --)
      shift; break ;;
    *)
      echo "agent-enter: 未知参数 $1" >&2
      exit 64 ;;
  esac
done

if [ -z "$ID" ]; then
  echo "agent-enter: 必须提供 --id <会话标识>（任务身份登记）" >&2
  exit 64
fi
if [ $# -eq 0 ]; then
  echo "agent-enter: 必须在 -- 之后给出要执行的命令" >&2
  exit 64
fi

ENTER_ARGS=(--id "$ID")
if [ ${#CLAIM_ARGS[@]} -gt 0 ]; then
  ENTER_ARGS+=("${CLAIM_ARGS[@]}")
fi
if [ -n "$NOTE" ]; then
  ENTER_ARGS+=(--note "$NOTE")
fi

# 1) 登记任务身份 + 认领；冲突即拒绝启动（不降级、不绕过）。
if ! python3 "$LEDGER" enter "${ENTER_ARGS[@]}"; then
  echo "agent-enter: 进入账本失败，拒绝启动命令" >&2
  exit 1
fi

# 2) 持有者身份注入子进程（hook 侧豁免依赖它）；strict 模式让 hook
#    强制「修改前必须认领」——未被本会话认领的文件在工具层被阻断。
export ITSM_SESSION_ID="$ID"
export ITSM_CLAIM_HOOK_STRICT=1

# 3) 执行真实任务。
"$@"
rc=$?

# 4) 无条件释放认领（异常退出同样释放，避免 4h 租约占死文件）。
python3 "$LEDGER" release --id "$ID" >/dev/null 2>&1 || true
echo "agent-enter: 会话 $ID 认领已释放（命令退出码 ${rc}）"
exit $rc
