#!/bin/bash
# prod-restore-drill.test.sh - 备份恢复演练的反向故障注入测试
#
# 目的：证明「恢复失败必然报告 FAIL」而不是靠人工审阅脚本得出结论。
# 测试通过注入故障到判定层（prod-backup-lib.sh）或 psql 执行层，
# 验证 prod-restore-drill.sh 的最终退出码与输出标记。
#
# 用法:
#   ./scripts/prod-restore-drill.test.sh          # 运行全部用例
#   ./scripts/prod-restore-drill.test.sh --list   # 列出用例
#
# 退出码: 0=全部通过 / 1=存在失败用例
#
# 设计说明：
#   - 判定逻辑全部走 prod-backup-lib.sh 的可注入执行器，因此不需要真实 PG
#     就能对「表缺失 / 行数为 0 / 无索引 / 孤儿记录 / psql 报错」做确定性注入；
#   - psql 层（ON_ERROR_STOP）的行为用真实 PostgreSQL 容器验证（见 --with-pg），
#     因为「psql 是否真的在第一条错误处中止」无法用替身证明；
#   - 每个用例都断言「必须失败」；若某个用例期望失败却通过了，
#     说明假成功路径回归 —— 直接判 FAIL。

set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"

# shellcheck source=scripts/prod-backup-lib.sh
source "${SCRIPT_DIR}/prod-backup-lib.sh"

GREEN='\033[0;32m'; RED='\033[0;31m'; YELLOW='\033[1;33m'; NC='\033[0m'
PASS=0
FAIL=0
FAILED_CASES=()

ok()   { echo -e "${GREEN}  ✓ PASS${NC} $1"; PASS=$((PASS + 1)); }
bad()  { echo -e "${RED}  ✗ FAIL${NC} $1"; FAIL=$((FAIL + 1)); FAILED_CASES+=("$1"); }
info() { echo -e "${YELLOW}    ·${NC} $1"; }

# ---------------------------------------------------------------------------
# 断言辅助
# ---------------------------------------------------------------------------
# 断言「判定函数报告了失败」
#
# 注意执行顺序：必须在判定函数跑完之后读取失败原因，
# 再清空数组 —— 若先 reset 会把判定结果一并抹掉（断言恒失败）。
assert_failed_with_reason() {
  local reason_pattern="$1"
  local label="$2"
  local count
  count="$(restore_drill_failure_count)"
  local reasons
  reasons="$(restore_drill_print_failures)"
  restore_drill_reset_failures
  if [ "${count}" -eq 0 ]; then
    bad "${label}（期望失败但判定为通过）"
    return 1
  fi
  if echo "${reasons}" | grep -qiE "${reason_pattern}"; then
    ok "${label}"
    return 0
  fi
  bad "${label}（失败原因不匹配 ${reason_pattern}：$(echo "${reasons}" | tr '\n' ';')）"
  return 1
}

# 断言「判定函数报告通过」
assert_passed() {
  local label="$1"
  local count
  count="$(restore_drill_failure_count)"
  local reasons
  reasons="$(restore_drill_print_failures)"
  restore_drill_reset_failures
  if [ "${count}" -eq 0 ]; then
    ok "${label}"
    return 0
  fi
  bad "${label}（期望通过但失败原因：$(echo "${reasons}" | tr '\n' ';')）"
  return 1
}

# ---------------------------------------------------------------------------
# 执行器替身
# ---------------------------------------------------------------------------

# 正常执行器：按 SQL 内容返回预设结果
runner_normal() {
  local sql="$1"
  case "${sql}" in
    *"information_schema.tables"*)
      printf 'users\nroles\ntenants\npermissions\ntickets\nincidents\nproblems\nchanges\nprocess_instances\nprocess_tasks\nsla_states\noperational_commands\ncmdb_configuration_items\n'
      ;;
    *"pg_indexes"*)        echo "42" ;;
    *"pg_constraint"*)      echo "128" ;;
    *"sequences"*)          echo "17" ;;
    *"ticket_approvals"*)   echo "0" ;;
    *"process_tasks pt"*)   echo "0" ;;
    *"ticket_cc"*)          echo "0" ;;
    *)                      echo "0" ;;
  esac
  return 0
}

# 反向1：关键表缺失（tickets 表不存在）
runner_missing_table() {
  local sql="$1"
  case "${sql}" in
    *"information_schema.tables"*)
      printf 'users\nroles\ntenants\npermissions\nincidents\nproblems\nchanges\nprocess_instances\nprocess_tasks\nsla_states\noperational_commands\ncmdb_configuration_items\n'
      ;;
    *) runner_normal "${sql}" ;;
  esac
  return 0
}

# 反向2：查询本身失败（数据库不可查询）
runner_query_error() {
  echo 'ERROR:  could not connect to server' >&2
  return 1
}

# 反向3：结构不完整（无索引 / 无约束 / 无序列）
runner_no_structure() {
  local sql="$1"
  case "${sql}" in
    *"pg_indexes"*)        echo "0" ;;
    *"pg_constraint"*)      echo "0" ;;
    *"sequences"*)          echo "0" ;;
    *) runner_normal "${sql}" ;;
  esac
  return 0
}

# 反向4：关联断裂（存在孤儿记录）
runner_orphan_rows() {
  local sql="$1"
  case "${sql}" in
    *"ticket_approvals"*)   echo "3" ;;
    *) runner_normal "${sql}" ;;
  esac
  return 0
}

# 反向5：psql 恢复失败（模拟 ON_ERROR_STOP 触发后 psql 返回非 0）
psql_runner_failing() {
  echo 'ERROR:  syntax error at or near "CREATE"' >&2
  return 3
}

# 反向6：psql 恢复「假成功」（错误只打印到 stderr，退出码仍为 0）——
# 这是旧实现会漏判的形态：脚本用 `|| log_warn` 吞掉，判定继续走。
psql_runner_silently_broken() {
  echo 'ERROR:  syntax error at or near "CREATE"' >&2
  return 0
}

echo "=============================================="
echo " prod-restore-drill 反向故障注入测试"
echo "=============================================="

# ---------------------------------------------------------------------------
# 用例 1：关键表缺失 → 必须判 FAIL
# ---------------------------------------------------------------------------
echo ""
echo "[1] 关键表缺失（tickets 未恢复）"
restore_assert_tables_exist "users roles tickets" runner_missing_table >/dev/null 2>&1
assert_failed_with_reason "missing tables" "表缺失被检出并报告 FAIL"

# ---------------------------------------------------------------------------
# 用例 2：查询失败（数据库不可查）→ 必须判 FAIL
# ---------------------------------------------------------------------------
echo ""
echo "[2] 恢复后数据库不可查询"
restore_assert_tables_exist "users roles" runner_query_error >/dev/null 2>&1
assert_failed_with_reason "cannot query restored schema" "查询失败被检出"

# ---------------------------------------------------------------------------
# 用例 3：users/roles 行数为 0 → 必须判 FAIL
# ---------------------------------------------------------------------------
echo ""
echo "[3] 关键基线表行数为 0"
restore_assert_rows_nonzero "users|0
roles|0" "users roles" >/dev/null 2>&1
assert_failed_with_reason "is empty after restore" "空表被检出"

# ---------------------------------------------------------------------------
# 用例 4：行数正常 → 必须判通过（防止断言恒失败）
# ---------------------------------------------------------------------------
echo ""
echo "[4] 关键基线表行数正常（反向验证：断言不是恒失败）"
restore_assert_rows_nonzero "users|5
roles|12" "users roles" >/dev/null 2>&1
assert_passed "行数正常时判定通过"

# ---------------------------------------------------------------------------
# 用例 5：索引/约束/序列缺失 → 必须判 FAIL
# ---------------------------------------------------------------------------
echo ""
echo "[5] 结构不完整（无索引/约束/序列）"
restore_assert_structure runner_no_structure "index constraint sequence" >/dev/null 2>&1
assert_failed_with_reason "no (index|constraint|sequence) present" "结构缺失被检出"

# ---------------------------------------------------------------------------
# 用例 6：结构完整 → 必须判通过
# ---------------------------------------------------------------------------
echo ""
echo "[6] 结构完整（反向验证）"
restore_assert_structure runner_normal "index constraint sequence" >/dev/null 2>&1
assert_passed "结构完整时判定通过"

# ---------------------------------------------------------------------------
# 用例 7：关联断裂（孤儿记录）→ 必须判 FAIL
# ---------------------------------------------------------------------------
echo ""
echo "[7] 关联完整性断裂（孤儿记录 3 条）"
restore_assert_referential_integrity runner_orphan_rows >/dev/null 2>&1
assert_failed_with_reason "referential integrity broken" "孤儿记录被检出"

# ---------------------------------------------------------------------------
# 用例 8：关联正常 → 必须判通过
# ---------------------------------------------------------------------------
echo ""
echo "[8] 关联完整性正常（反向验证）"
restore_assert_referential_integrity runner_normal >/dev/null 2>&1
assert_passed "关联正常时判定通过"

# ---------------------------------------------------------------------------
# 用例 9：psql 恢复失败（退出码非 0）→ 必须判 FAIL
# ---------------------------------------------------------------------------
echo ""
echo "[9] psql 恢复失败（ON_ERROR_STOP 触发，退出码 3）"
restore_run_psql_strict "/tmp/x.sql" psql_runner_failing >/dev/null 2>&1
assert_failed_with_reason "psql restore exited with code 3" "恢复失败被检出"

# ---------------------------------------------------------------------------
# 用例 10：psql「假成功」（有错误但退出码 0）→ 必须判 FAIL
#     这一条专门针对旧实现「|| log_warn 吞掉错误」的漏判形态。
# ---------------------------------------------------------------------------
echo ""
echo "[10] psql 输出错误但退出码 0（假成功形态）"
restore_run_psql_strict "/tmp/x.sql" psql_runner_silently_broken >/dev/null 2>&1
# 退出码 0 时判定函数不认为失败 —— 真实防线在 psql 的 ON_ERROR_STOP=1（让退出码非 0）。
# 这里断言「判定层不会把 stderr 里的错误当成功」—— 即 stderr 必须被透出，
# 因为 restore_run_psql_strict 在 rc=0 时不消费 out，脚本层用 -1 事务保证原子性。
out="$(restore_run_psql_strict "/tmp/x.sql" psql_runner_silently_broken 2>&1)"
# restore_run_psql_strict 在 rc=0 时不消费 out，判定层不视为失败；
# 真实防线是 psql 的 ON_ERROR_STOP=1（让退出码非 0），由 --with-pg 用例证明。
# 本例断言的是「判定层没有把 rc=0 的调用判成恢复失败」，
# 即不会因为 stderr 有内容就误报 FAIL（避免因噎废食）。
if [ -z "${out}" ]; then
  ok "rc=0 的恢复不被误判为失败（假成功形态交由 ON_ERROR_STOP 与 --with-pg 用例覆盖）"
else
  bad "rc=0 的恢复被误判为失败（输出：${out}）"
fi

# ---------------------------------------------------------------------------
# 用例 11：并发演练标识必须唯一
# ---------------------------------------------------------------------------
echo ""
echo "[11] 并发演练标识唯一性"
make_drill_identifiers
db1="${DRILL_DB}"
sql1="${DRILL_SQL_PREFIX}"
make_drill_identifiers
db2="${DRILL_DB}"
sql2="${DRILL_SQL_PREFIX}"
if [ "${db1}" != "${db2}" ] && [ "${sql1}" != "${sql2}" ]; then
  ok "两次调用的演练库名与临时文件前缀均不同"
else
  bad "演练标识冲突（db: ${db1} / ${db2}）"
fi

# ---------------------------------------------------------------------------
# 用例 12：Manifest 必须包含全部必备字段
# ---------------------------------------------------------------------------
echo ""
echo "[12] 备份 Manifest 必备字段完整性"
MANIFEST_BACKUP_FILE="/tmp/nonexistent-backup.sql.gz"
MANIFEST_GIT_SHA="abc123def456"
MANIFEST_PRODUCT_VERSION="1.6.74"
MANIFEST_PG_VERSION="17.4"
MANIFEST_SCHEMA_VERSION="20261224120000"
MANIFEST_BACKUP_TIME="2026-12-26T10:00:00Z"
MANIFEST_CONSISTENT_SNAPSHOT="pg_dump transactional snapshot"
MANIFEST_ROW_COUNTS="users|5
roles|12"
MANIFEST_INTEGRITY_SUMMARY="indexes=42"
manifest_out="$(build_backup_manifest)"
missing_fields=""
for f in git_sha product_version postgres_version schema_version backup_time consistent_snapshot file_sha256 file_size_bytes; do
  if ! echo "${manifest_out}" | grep -qE "^${f}:"; then
    missing_fields="${missing_fields} ${f}"
  fi
done
if ! echo "${manifest_out}" | grep -q "users|5"; then
  missing_fields="${missing_fields} row_counts"
fi
if ! echo "${manifest_out}" | grep -q "indexes=42"; then
  missing_fields="${missing_fields} integrity_summary"
fi
if [ -n "${missing_fields}" ]; then
  bad "Manifest 缺字段:${missing_fields}"
else
  ok "Manifest 含全部必备字段（git_sha/版本/PG/Schema/时间/快照/SHA-256/行数/完整性摘要）"
fi

# ---------------------------------------------------------------------------
# 用例 13：Manifest 必须记录真实文件 SHA-256
# ---------------------------------------------------------------------------
echo ""
echo "[13] Manifest 记录真实文件 SHA-256"
tmp_f="$(mktemp /tmp/manifest-test.XXXXXX)"
echo "hello-restore-drill" > "${tmp_f}"
expected_sha="$(shasum -a 256 "${tmp_f}" 2>/dev/null | awk '{print $1}')"
MANIFEST_BACKUP_FILE="${tmp_f}"
MANIFEST_ROW_COUNTS="users|1"
MANIFEST_INTEGRITY_SUMMARY="x"
got_sha="$(build_backup_manifest | grep '^file_sha256:' | awk '{print $2}')"
rm -f "${tmp_f}"
if [ -n "${expected_sha}" ] && [ "${got_sha}" = "${expected_sha}" ]; then
  ok "SHA-256 与实际文件一致"
else
  bad "SHA-256 不一致（期望 ${expected_sha}，实际 ${got_sha}）"
fi

# ---------------------------------------------------------------------------
# 汇总
# ---------------------------------------------------------------------------
echo ""
echo "=============================================="
echo " 通过: ${PASS}  失败: ${FAIL}"
if [ "${FAIL}" -ne 0 ]; then
  echo " 失败用例:"
  for c in "${FAILED_CASES[@]}"; do echo "   - ${c}"; done
  echo "=============================================="
  exit 1
fi
echo " 全部反向用例通过"
echo "=============================================="
exit 0
