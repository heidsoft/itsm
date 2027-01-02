#!/usr/bin/env bash
# commit-guard.sh — 提交前置守卫（K1.4 P0-C）
#
# 用法：
#   commit-guard.sh --session <id> [--worktree <path>]
#
# 检查项（全部失败关闭，任何一项不过退出码非 0）：
#   1. 当前工作树与会话认领一致（Worktree Ownership）
#   2. 暂存文件全部落在本会话认领范围内（禁止误提交其他会话文件）
#   3. 暂存内容无冲突标记（<<<<<<< / ======= / >>>>>>>）
#   4. git diff --check 无空白错误
#   5. 暂存的 .go 文件通过 pinned gofumpt -l（若可用；不可用时提示而非跳过）
#
# 本脚本不做 stash 检查——Stash Isolation 由 AGENTS.md 约定 +
# stash-registry.py 登记，见 docs/engineering/multi-agent-isolation-guards.md。
set -euo pipefail

SESSION=""
EXPECT_WORKTREE=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    --session) SESSION="$2"; shift 2 ;;
    --worktree) EXPECT_WORKTREE="$2"; shift 2 ;;
    *) echo "[commit-guard] 未知参数: $1" >&2; exit 2 ;;
  esac
done

REPO_ROOT="$(git rev-parse --show-toplevel)"
LEDGER="$REPO_ROOT/scripts/parallel/session-ledger.py"
FAIL=0

fail() { echo "[commit-guard] ❌ $1" >&2; FAIL=1; }
ok()   { echo "[commit-guard] ✅ $1"; }

# ---- 1. Worktree Ownership -------------------------------------------------
CURRENT_WT="$(git rev-parse --show-toplevel)"
if [[ -n "$EXPECT_WORKTREE" ]]; then
  if [[ "$CURRENT_WT" != "$EXPECT_WORKTREE" ]]; then
    fail "当前工作树 $CURRENT_WT ≠ 会话登记的 $EXPECT_WORKTREE"
  else
    ok "工作树归属：$CURRENT_WT"
  fi
fi
if [[ "$SESSION" == "" ]]; then
  fail "缺少 --session；提交前必须在 session-ledger 登记"
fi

# ---- 会话认领读取 -----------------------------------------------------------
CLAIMS=""
if [[ -n "$SESSION" && -f "$LEDGER" ]]; then
  CLAIMS="$(python3 - "$LEDGER" "$SESSION" <<'PY'
import json, sys, pathlib
ledger, sid = sys.argv[1], sys.argv[2]
p = pathlib.Path(ledger).parent.parent.parent / ".workbuddy/parallel/sessions" / f"{sid}.json"
if not p.exists():
    print("__MISSING__")
else:
    d = json.loads(p.read_text())
    print("\n".join(d.get("claims") or []))
PY
)"
  [[ "$CLAIMS" == "__MISSING__" ]] && fail "会话 $SESSION 在账本中不存在"
fi

# ---- 2. 暂存文件 ⊆ 认领范围 -------------------------------------------------
STAGED="$(git diff --cached --name-only)"
if [[ -z "$STAGED" ]]; then
  fail "暂存区为空：请显式 git add <file>（禁止 git add -A / git add .）"
else
  while IFS= read -r f; do
    [[ -z "$f" ]] && continue
    claimed=0
    while IFS= read -r c; do
      [[ -z "$c" ]] && continue
      # 前缀匹配：目录认领可能带尾斜杠（scripts/parallel/）或不带
      if [[ "$f" == "$c"* || "$c" == "$f" ]]; then claimed=1; break; fi
    done <<< "$CLAIMS"
    if [[ $claimed -eq 0 ]]; then
      fail "暂存文件不在认领范围: ${f}（认领: ${CLAIMS//$'\n'/, }）"
    fi
  done <<< "$STAGED"
  [[ $FAIL -eq 0 ]] && ok "暂存文件全部在认领范围内（$(echo "$STAGED" | wc -l | tr -d ' ') 个）"
fi

# ---- 3. 冲突标记 ------------------------------------------------------------
MARKERS="$(git diff --cached --name-only -z | xargs -0 -I{} grep -lE '^(<{7} |={7}$|>{7} )' {} 2>/dev/null || true)"
if [[ -n "$MARKERS" ]]; then
  fail "暂存文件含未解决冲突标记: ${MARKERS//$'\n'/, }"
else
  ok "无冲突标记"
fi

# ---- 4. git diff --check ----------------------------------------------------
if ! out="$(git diff --cached --check)" || [[ -n "$out" ]]; then
  fail "git diff --check 报告问题（空白错误/冲突残留）：$out"
else
  ok "git diff --check 干净"
fi

# ---- 5. gofumpt（pinned）----------------------------------------------------
GO_FILES="$(git diff --cached --name-only --diff-filter=ACMR -- '*.go' || true)"
if [[ -n "$GO_FILES" ]]; then
  if command -v gofumpt >/dev/null 2>&1; then
    BAD=""
    while IFS= read -r f; do
      [[ -f "$f" ]] || continue
      if ! gofumpt -l "$f" | grep -q .; then :; else BAD="$BAD $f"; fi
    done <<< "$GO_FILES"
    if [[ -n "$BAD" ]]; then fail "gofumpt 漂移:$BAD"; else ok "gofumpt 通过"; fi
  else
    fail "暂存含 .go 文件但 gofumpt 不可用：请安装（go run mvdan.cc/gofumpt@latest -l）后重检，CI Lint 会拦截"
  fi
fi

# ---- 结果 -------------------------------------------------------------------
if [[ $FAIL -ne 0 ]]; then
  echo "[commit-guard] 提交被阻止：请修复上述问题后重试。" >&2
  exit 1
fi
echo "[commit-guard] 全部通过，可以提交。"
