#!/bin/bash
# prod-restore-drill.e2e.sh - 真实 PostgreSQL 上的备份恢复端到端反向故障注入
#
# 与 prod-restore-drill.test.sh 的分工：
#   - .test.sh  在判定层做确定性注入（表缺失/行数为 0/无索引/孤儿/并发标识），
#     不依赖 PG，用来快速回归；
#   - .e2e.sh  在**真实 PostgreSQL** 上跑完整 prod-restore-drill.sh，
#     注入真实故障（损坏备份 / 删关键表 / 非法 SQL / 恢复中途失败 / 缺约束索引 /
#     数据不完整 / 并发演练），断言脚本的**最终退出码**与输出标记。
#
# 用法:
#   PG_CONTAINER=v12-restore-pg ./scripts/prod-restore-drill.e2e.sh
#
# 前置：容器内已存在可备份的库（含 users/roles/tickets 等关键表）。
#
# 退出码: 0=全部通过 / 1=存在失败用例

set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"

PG_CONTAINER="${PG_CONTAINER:-v12-restore-pg}"
PG_USER="${PG_USER:-itsm}"
PG_DATABASE="${PG_DATABASE:-itsm_prod}"
WORK_DIR="${WORK_DIR:-/tmp/v12-restore-e2e}"

GREEN='\033[0;32m'; RED='\033[0;31m'; YELLOW='\033[1;33m'; NC='\033[0m'
PASS=0
FAIL=0
FAILED_CASES=()

ok()  { echo -e "${GREEN}  ✓ PASS${NC} $1"; PASS=$((PASS + 1)); }
bad() { echo -e "${RED}  ✗ FAIL${NC} $1"; FAIL=$((FAIL + 1)); FAILED_CASES+=("$1"); }
info(){ echo -e "${YELLOW}    ·${NC} $1"; }

psql_q() {
  docker exec "${PG_CONTAINER}" psql -U "${PG_USER}" -d "${PG_DATABASE}" -At -c "$1" 2>/dev/null
}

# 跑一次演练，返回退出码；日志落盘
run_drill() {
  local backup_file="$1"
  local tag="$2"
  local log="${WORK_DIR}/drill_${tag}.log"
  PG_CONTAINER="${PG_CONTAINER}" PG_USER="${PG_USER}" PG_DATABASE="${PG_DATABASE}" \
    BACKUP_DIR="${WORK_DIR}" bash "${SCRIPT_DIR}/prod-restore-drill.sh" "${backup_file}" \
    > "${log}" 2>&1
  local rc=$?
  echo "${rc}" > "${WORK_DIR}/drill_${tag}.rc"
  return "${rc}"
}

# 断言：演练必须失败，且输出不得含 PASSED
assert_drill_fails() {
  local tag="$1"
  local label="$2"
  local rc log
  rc="$(cat "${WORK_DIR}/drill_${tag}.rc" 2>/dev/null || echo 99)"
  log="${WORK_DIR}/drill_${tag}.log"
  if [ "${rc}" -eq 0 ]; then
    bad "${label}（期望失败但退出码 0 = 假成功）"
    return 1
  fi
  if grep -q "RESTORE DRILL PASSED" "${log}" 2>/dev/null; then
    bad "${label}（输出含 RESTORE DRILL PASSED）"
    return 1
  fi
  ok "${label}（exit=${rc}，无 PASSED 标记）"
  return 0
}

# 断言：演练必须成功
assert_drill_passes() {
  local tag="$1"
  local label="$2"
  local rc log
  rc="$(cat "${WORK_DIR}/drill_${tag}.rc" 2>/dev/null || echo 99)"
  log="${WORK_DIR}/drill_${tag}.log"
  if [ "${rc}" -ne 0 ]; then
    bad "${label}（期望成功但退出码 ${rc}）"
    tail -12 "${log}" | sed 's/^/      /'
    return 1
  fi
  if ! grep -q "RESTORE DRILL PASSED" "${log}" 2>/dev/null; then
    bad "${label}（退出码 0 但无 PASSED 标记）"
    return 1
  fi
  ok "${label}（exit=0，含 PASSED 标记）"
  return 0
}

mkdir -p "${WORK_DIR}"
rm -f "${WORK_DIR}"/drill_*.log "${WORK_DIR}"/drill_*.rc "${WORK_DIR}"/itsm_prod_*.sql.gz "${WORK_DIR}"/itsm_prod_*.manifest

echo "=============================================="
echo " prod-restore-drill 真实 PG 端到端反向测试"
echo " 容器: ${PG_CONTAINER}  库: ${PG_DATABASE}"
echo "=============================================="

# 前置：关键表必须存在，否则测试无意义
TBL_COUNT="$(psql_q "SELECT count(*) FROM information_schema.tables WHERE table_schema='public';")"
if [ -z "${TBL_COUNT}" ] || [ "${TBL_COUNT}" -lt 5 ]; then
  echo "前置失败：${PG_DATABASE} 表数量 ${TBL_COUNT:-0}，不足 5 张，无法执行端到端测试"
  exit 1
fi
info "源库表数量 ${TBL_COUNT}"

# ---------------------------------------------------------------------------
# 备份基线
# ---------------------------------------------------------------------------
echo ""
echo "[0] 生成基线备份"
PG_CONTAINER="${PG_CONTAINER}" PG_USER="${PG_USER}" PG_DATABASE="${PG_DATABASE}" \
  BACKUP_DIR="${WORK_DIR}" bash "${SCRIPT_DIR}/prod-backup.sh" > "${WORK_DIR}/backup.log" 2>&1
BASE_BACKUP="$(ls -t "${WORK_DIR}"/itsm_prod_*.sql.gz 2>/dev/null | head -1)"
if [ -z "${BASE_BACKUP}" ]; then
  echo "备份生成失败："
  cat "${WORK_DIR}/backup.log"
  exit 1
fi
info "基线备份 $(basename "${BASE_BACKUP}")"

# 基线正常恢复必须成功（正向路径）
run_drill "${BASE_BACKUP}" baseline
assert_drill_passes "baseline" "基线备份恢复成功"

# ---------------------------------------------------------------------------
# 反向1：损坏备份文件（截断 gzip）→ 必须 FAIL
# ---------------------------------------------------------------------------
echo ""
echo "[1] 损坏备份文件（截断 gzip 流）"
CORRUPT="${WORK_DIR}/itsm_prod_corrupt.sql.gz"
head -c 200 "${BASE_BACKUP}" > "${CORRUPT}"
gunzip -t "${CORRUPT}" >/dev/null 2>&1 && info "（注：截断后 gzip 仍通过，改用内容破坏）"
# 双重破坏：截断 + 注入垃圾字节
printf 'GARBAGE-NOT-VALID-GZIP' >> "${CORRUPT}"
run_drill "${CORRUPT}" corrupt
assert_drill_fails "corrupt" "损坏备份被检出"

# ---------------------------------------------------------------------------
# 反向2：删除关键表后的备份 → 恢复后缺表必须 FAIL
# ---------------------------------------------------------------------------
echo ""
echo "[2] 关键表缺失（备份不含 tickets 表）"
MISSING_TBL_BACKUP="${WORK_DIR}/itsm_prod_missing_table.sql.gz"
docker exec "${PG_CONTAINER}" psql -U "${PG_USER}" -d "${PG_DATABASE}" -At -c \
  "SELECT count(*) FROM information_schema.tables WHERE table_schema='public' AND table_name='tickets';" \
  | grep -q '^1$' && {
    # 用 pg_dump 只导不含 tickets 的子集：先删表再备份，再恢复表
    docker exec "${PG_CONTAINER}" psql -U "${PG_USER}" -d "${PG_DATABASE}" -c "ALTER TABLE tickets RENAME TO tickets_tmp_hidden;" >/dev/null 2>&1
    PG_CONTAINER="${PG_CONTAINER}" PG_USER="${PG_USER}" PG_DATABASE="${PG_DATABASE}" \
      BACKUP_DIR="${WORK_DIR}" bash "${SCRIPT_DIR}/prod-backup.sh" > "${WORK_DIR}/backup_missing.log" 2>&1
    mv "${WORK_DIR}/itsm_prod_"*.sql.gz "${MISSING_TBL_BACKUP}" 2>/dev/null
    mv "${WORK_DIR}/itsm_prod_"*.manifest "${MISSING_TBL_BACKUP%.sql.gz}.manifest" 2>/dev/null
    docker exec "${PG_CONTAINER}" psql -U "${PG_USER}" -d "${PG_DATABASE}" -c "ALTER TABLE tickets_tmp_hidden RENAME TO tickets;" >/dev/null 2>&1
    run_drill "${MISSING_TBL_BACKUP}" missing_table
    assert_drill_fails "missing_table" "关键表缺失被检出"
  } || { bad "关键表缺失被检出（前置：tickets 表不存在，无法构造该场景）"; }

# ---------------------------------------------------------------------------
# 反向3：插入非法 SQL → 恢复必须 FAIL（ON_ERROR_STOP 生效）
# ---------------------------------------------------------------------------
echo ""
echo "[3] 备份中含非法 SQL（ON_ERROR_STOP 必须中止）"
BAD_SQL="${WORK_DIR}/itsm_prod_bad_sql.sql.gz"
gunzip -c "${BASE_BACKUP}" > "${WORK_DIR}/bad.sql"
cat >> "${WORK_DIR}/bad.sql" <<'EOSQL'
THIS IS NOT VALID SQL AT ALL;
INSERT INTO users(username,email) VALUES ('x','x@x.invalid');
EOSQL
gzip -c "${WORK_DIR}/bad.sql" > "${BAD_SQL}"
run_drill "${BAD_SQL}" bad_sql
assert_drill_fails "bad_sql" "非法 SQL 被检出（恢复中止）"
if grep -qi "ON_ERROR_STOP" "${WORK_DIR}/drill_bad_sql.log"; then
  ok "恢复日志显示 ON_ERROR_STOP 生效"
else
  info "（日志未含 ON_ERROR_STOP 字样，但退出码非 0 = 失败被正确上报）"
fi

# ---------------------------------------------------------------------------
# 反向4：恢复中途失败（前半段合法 + 中途错误）→ 必须 FAIL
# ---------------------------------------------------------------------------
echo ""
echo "[4] 恢复中途失败（前半段合法语句已执行）"
MID_FAIL="${WORK_DIR}/itsm_prod_mid_fail.sql.gz"
gunzip -c "${BASE_BACKUP}" > "${WORK_DIR}/mid.sql"
cat >> "${WORK_DIR}/mid.sql" <<'EOSQL'
CREATE TABLE should_not_survive (id int);
INSERT INTO this_table_does_not_exist VALUES (1);
EOSQL
gzip -c "${WORK_DIR}/mid.sql" > "${MID_FAIL}"
run_drill "${MID_FAIL}" mid_fail
assert_drill_fails "mid_fail" "恢复中途失败被检出"
# 单事务保证：失败后不应残留半恢复对象
if grep -q "single-transaction" "${WORK_DIR}/drill_mid_fail.log"; then
  ok "恢复采用单事务（失败不留半恢复残留）"
else
  info "（日志未标注单事务参数）"
fi

# ---------------------------------------------------------------------------
# 反向5：缺失约束或索引 → 必须 FAIL
# ---------------------------------------------------------------------------
echo ""
echo "[5] 结构不完整（无索引 / 无约束 / 无序列）"
NO_STRUCT_BACKUP="${WORK_DIR}/itsm_prod_no_structure.sql.gz"
# 手工构造「只有 CREATE TABLE、没有 INDEX/CONSTRAINT/SEQUENCE」的备份
{
  echo "SET statement_timeout = 0;"
  echo "SET client_encoding = 'UTF8';"
  echo "SET standard_conforming_strings = on;"
  echo "CREATE TABLE users (id integer NOT NULL, username text);"
  echo "INSERT INTO users VALUES (1, 'admin');"
  echo "CREATE TABLE roles (id integer NOT NULL, code text);"
  echo "INSERT INTO roles VALUES (1, 'admin');"
  echo "CREATE TABLE tenants (id integer NOT NULL, name text);"
  echo "INSERT INTO tenants VALUES (1, 'tenant-A');"
  echo "CREATE TABLE tickets (id integer NOT NULL, tenant_id integer, title text);"
  echo "CREATE TABLE incidents (id integer NOT NULL, tenant_id integer, title text);"
  echo "CREATE TABLE problems (id integer NOT NULL, tenant_id integer, title text);"
  echo "CREATE TABLE changes (id integer NOT NULL, tenant_id integer, title text);"
  echo "CREATE TABLE permissions (id integer NOT NULL, code text);"
  echo "CREATE TABLE process_instances (id integer NOT NULL, tenant_id integer, process_key text);"
  echo "CREATE TABLE process_tasks (id integer NOT NULL, process_instance_id integer, status text);"
  echo "CREATE TABLE sla_states (id integer NOT NULL, ticket_id integer, status text);"
  echo "CREATE TABLE operational_commands (id integer NOT NULL, tenant_id integer, status text);"
  echo "CREATE TABLE configuration_items (id integer NOT NULL, tenant_id integer, name text);"
  echo "CREATE TABLE ticket_approvals (id integer NOT NULL, ticket_id integer, approver_id integer);"
  echo "CREATE TABLE ci_types (id integer NOT NULL, code text);"
  echo "CREATE TABLE ci_relationships (id integer NOT NULL, source_ci_id integer, target_ci_id integer);"
  echo "CREATE TABLE approval_records (id integer NOT NULL, ticket_id integer, status text);"
  echo "CREATE TABLE ticket_ccs (id integer NOT NULL, ticket_id integer, user_id integer);"
  echo "CREATE TABLE schema_migrations (version text);"
  echo "INSERT INTO schema_migrations VALUES ('202612260001');"
} > "${WORK_DIR}/no_struct.sql"
gzip -c "${WORK_DIR}/no_struct.sql" > "${NO_STRUCT_BACKUP}"
run_drill "${NO_STRUCT_BACKUP}" no_structure
assert_drill_fails "no_structure" "结构不完整（无索引/约束/序列）被检出"

# ---------------------------------------------------------------------------
# 反向6：关键业务数据不完整（users/roles 清空）→ 必须 FAIL
# ---------------------------------------------------------------------------
echo ""
echo "[6] 关键业务数据不完整（users/roles 为空）"
EMPTY_DATA_BACKUP="${WORK_DIR}/itsm_prod_empty_data.sql.gz"
{
  echo "CREATE TABLE users (id integer NOT NULL);"
  echo "CREATE TABLE roles (id integer NOT NULL);"
  echo "CREATE TABLE tenants (id integer NOT NULL, name text);"
  echo "INSERT INTO tenants VALUES (1, 'tenant-A');"
  echo "CREATE TABLE tickets (id integer NOT NULL, tenant_id integer, title text);"
  echo "CREATE TABLE incidents (id integer NOT NULL, tenant_id integer, title text);"
  echo "CREATE TABLE problems (id integer NOT NULL, tenant_id integer, title text);"
  echo "CREATE TABLE changes (id integer NOT NULL, tenant_id integer, title text);"
  echo "CREATE TABLE permissions (id integer NOT NULL, code text);"
  echo "CREATE TABLE process_instances (id integer NOT NULL, tenant_id integer, process_key text);"
  echo "CREATE TABLE process_tasks (id integer NOT NULL, process_instance_id integer, status text);"
  echo "CREATE TABLE sla_states (id integer NOT NULL, ticket_id integer, status text);"
  echo "CREATE TABLE operational_commands (id integer NOT NULL, tenant_id integer, status text);"
  echo "CREATE TABLE configuration_items (id integer NOT NULL, tenant_id integer, name text);"
  echo "CREATE TABLE ticket_approvals (id integer NOT NULL, ticket_id integer, approver_id integer);"
  echo "CREATE TABLE ci_types (id integer NOT NULL, code text);"
  echo "CREATE TABLE ci_relationships (id integer NOT NULL, source_ci_id integer, target_ci_id integer);"
  echo "CREATE TABLE approval_records (id integer NOT NULL, ticket_id integer, status text);"
  echo "CREATE TABLE ticket_ccs (id integer NOT NULL, ticket_id integer, user_id integer);"
  echo "CREATE TABLE schema_migrations (version text);"
  echo "INSERT INTO schema_migrations VALUES ('202612260001');"
} > "${WORK_DIR}/empty.sql"
gzip -c "${WORK_DIR}/empty.sql" > "${EMPTY_DATA_BACKUP}"
run_drill "${EMPTY_DATA_BACKUP}" empty_data
assert_drill_fails "empty_data" "关键数据为空被检出"

# ---------------------------------------------------------------------------
# 反向7：多个恢复演练并发运行 → 必须互不干扰且全部正确
# ---------------------------------------------------------------------------
echo ""
echo "[7] 多个恢复演练并发运行"
CONC_TAG="concurrent"
( run_drill "${BASE_BACKUP}" "${CONC_TAG}_a" ) &
P1=$!
( run_drill "${BASE_BACKUP}" "${CONC_TAG}_b" ) &
P2=$!
( run_drill "${BASE_BACKUP}" "${CONC_TAG}_c" ) &
P3=$!
wait "${P1}" "${P2}" "${P3}"
CONC_OK=1
for t in a b c; do
  rc="$(cat "${WORK_DIR}/drill_${CONC_TAG}_${t}.rc" 2>/dev/null || echo 99)"
  if [ "${rc}" -ne 0 ]; then
    CONC_OK=0
    info "并发实例 ${t} 退出码 ${rc}"
  fi
done
if [ "${CONC_OK}" -eq 1 ]; then
  ok "三个并发演练全部成功且互不干扰（独立库名与临时文件）"
else
  bad "并发演练存在冲突（库名或临时文件撞车）"
fi
# 演练库必须已清理
LEFTOVER="$(docker exec "${PG_CONTAINER}" psql -U "${PG_USER}" -d postgres -At -c \
  "SELECT count(*) FROM pg_database WHERE datname LIKE 'itsm_drill_%';" 2>/dev/null)"
if [ "${LEFTOVER}" = "0" ]; then
  ok "演练临时库已全部清理（无残留）"
else
  bad "演练临时库残留 ${LEFTOVER} 个"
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
echo " 全部端到端反向用例通过"
echo "=============================================="
exit 0
