#!/usr/bin/env bash
# 两租户 IDOR 负向矩阵 —  Gate 4 的可重复执行入口。
#
# 背景：跨租户读/写/批量/异步/附件的 16 个判别性用例散落在 10 个 handler 包中，
# CI 里同类测试要么依赖真实 PostgreSQL DSN（缺失即 t.Skip），要么是静态语句扫描，
# 本地从无「一条命令跑完全部跨租户负向面并留证」的入口 —— 这是 Gate 4 长期停在
# 「部分验证」的机制性原因。本脚本把这些既有用例串成一个 fail-closed 门禁。
#
# 判据：全部用例通过才 EXIT=0；任一 FAIL / SKIP / 编译错误即 EXIT=1（不把跳过当通过）。
# 证据：stdout 全量 tee 到带时间戳的日志 + 结构化摘要 JSON + Markdown。
# 不做的事：不创建/修改业务数据（全部用例走各自内存库夹具），不连生产库，不伪造结果。
#
# 用法：
#   bash scripts/acceptance/tenant-idor-matrix.sh
#   EVIDENCE_DIR=/tmp/idor-evidence bash scripts/acceptance/tenant-idor-matrix.sh
#   IDOR_EXTRA_PKGS=1 bash scripts/acceptance/tenant-idor-matrix.sh   # 追加更多租户测试包

set -uo pipefail

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
BE="$REPO/itsm-backend"
RUN_TAG="$(date -u +%Y%m%dT%H%M%SZ)"
EVIDENCE_DIR="${EVIDENCE_DIR:-$REPO/output/acceptance/tenant-idor-matrix-$RUN_TAG}"
mkdir -p "$EVIDENCE_DIR"
LOG="$EVIDENCE_DIR/go-test.log"
SUMMARY_JSON="$EVIDENCE_DIR/summary.json"
SUMMARY_MD="$EVIDENCE_DIR/summary.md"

# 核心矩阵：覆盖用户可读资源域的跨租户 HTTP 负向面。
# 每个包内 -run 只匹配跨租户/租户隔离用例，避免把无关正例算进矩阵。
PACKAGES=(
  ./handlers/analytics/
  ./handlers/asset/
  ./handlers/auditlog/
  ./handlers/change_review/
  ./handlers/provisioning/
  ./handlers/ticket_attachment/
  ./handlers/ticket_comment/
  ./handlers/ticket_dependency/
  ./handlers/ticket_notification/
  ./handlers/ticket_view/
)
RUN_PATTERN='CrossTenant|TenantIsolation'

if [[ "${IDOR_EXTRA_PKGS:-0}" == "1" ]]; then
  PACKAGES+=(
    ./handlers/ai/
    ./handlers/bpmn/
    ./handlers/incident/
    ./handlers/skill/
    ./internal/services/
  )
fi

echo "== 两租户 IDOR 负向矩阵 ==" | tee "$LOG"
echo "RUN_TAG=$RUN_TAG" | tee -a "$LOG"
echo "REPO=$REPO" | tee -a "$LOG"
echo "PATTERN=$RUN_PATTERN" | tee -a "$LOG"
echo "PKGS=${PACKAGES[*]}" | tee -a "$LOG"
echo "EVIDENCE_DIR=$EVIDENCE_DIR" | tee -a "$LOG"

command -v go >/dev/null 2>&1 || { echo "FAIL: go 不可用" | tee -a "$LOG" >&2; exit 2; }
[[ -d "$BE" ]] || { echo "FAIL: 找不到 itsm-backend" | tee -a "$LOG" >&2; exit 2; }

cd "$BE"
export GOMAXPROCS="${GOMAXPROCS:-2}"

if [[ -n "${GOTMPDIR_OVERRIDE:-}" ]]; then
  mkdir -p "$GOTMPDIR_OVERRIDE"
  export GOTMPDIR="$GOTMPDIR_OVERRIDE"
fi

set +e
# -v 必须保留：非 -v 模式下 t.Skip 只输出 "?  pkg [no test files]" 或 ok 行，
# 不会打印 "--- SKIP:"，会让下方 SKIP_N 恒为 0、把跳过误判为通过。
GOMAXPROCS="$GOMAXPROCS" go test -v -p 1 -run "$RUN_PATTERN" "${PACKAGES[@]}" -count=1 2>&1 | tee -a "$LOG"
TEST_EXIT=${PIPESTATUS[0]}
set -e

PASS_N=$(grep -cE '^ok[[:space:]]' "$LOG" || true)
FAIL_N=$(grep -cE '^FAIL[[:space:]]|^--- FAIL:' "$LOG" || true)
SKIP_N=$(grep -cE '^--- SKIP:' "$LOG" || true)

if [[ "$TEST_EXIT" -eq 0 && "$FAIL_N" -eq 0 && "$SKIP_N" -eq 0 && "$PASS_N" -gt 0 ]]; then
  VERDICT=PASS
else
  VERDICT=FAIL
fi

cat > "$SUMMARY_JSON" <<EOF
{
  "run_tag": "$RUN_TAG",
  "verdict": "$VERDICT",
  "go_test_exit": $TEST_EXIT,
  "packages_passed": $PASS_N,
  "fail_markers": $FAIL_N,
  "skip_markers": $SKIP_N,
  "run_pattern": "$RUN_PATTERN",
  "packages": [$(printf '"%s",' "${PACKAGES[@]}" | sed 's/,$//')],
  "log": "$LOG"
}
EOF

{
  echo "# 两租户 IDOR 负向矩阵 — $RUN_TAG"
  echo
  echo "- 判据: ${VERDICT}"
  echo "- go test EXIT: ${TEST_EXIT}"
  echo "- 通过包数: ${PASS_N} / FAIL 标记: ${FAIL_N} / SKIP 标记: ${SKIP_N}"
  echo "- 执行命令: \`go test -v -p 1 -run ${RUN_PATTERN} ${PACKAGES[*]} -count=1\`"
  echo "- 完整日志: \`$(basename "$LOG")\`"
  echo
  echo "> 本地 SQLite 真实 ent 夹具面；不含 PG DSN 专属用例（DSL 不在即 t.Skip，另由 CI 的 pg-integration-guard 覆盖）。"
  echo "> 本矩阵证明「这 16 个跨租户负向用例全绿」，不等于覆盖列表/搜索/导出/批量/异步/Agent 工具的完整 IDOR 面。"
} > "$SUMMARY_MD"

echo "VERDICT=$VERDICT" | tee -a "$LOG"
echo "SUMMARY_JSON=$SUMMARY_JSON" | tee -a "$LOG"
echo "SUMMARY_MD=$SUMMARY_MD" | tee -a "$LOG"

[[ "$VERDICT" == "PASS" ]] && exit 0 || exit 1
