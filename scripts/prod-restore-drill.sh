#!/bin/bash
# prod-restore-drill.sh - ITSM prod 备份恢复演练（隔离临时库，不触碰 prod 数据）
#
# 用法:
#   ./scripts/prod-restore-drill.sh              # 演练最新备份
#   ./scripts/prod-restore-drill.sh <file>       # 演练指定备份
#
# 演练流程:
#   1. 选定备份（默认最新 itsm_prod_*.sql.gz）
#   2. 在 prod PG 实例内创建隔离临时库（并发安全标识）
#   3. 以 ON_ERROR_STOP=1 恢复备份到临时库 —— 任何 SQL 错误立即失败
#   4. 断言：关键表存在 + 关键基线表非零 + 索引/约束/序列完整 + 关联无孤儿
#   5. 记录 RTO/RPO 并输出恢复后 Manifest 摘要
#   6. DROP 临时库清理（无论成败）
#
# 判定契约（重要）：
#   - 任何一步失败 → 退出码非 0，且绝不输出 "RESTORE DRILL PASSED"。
#   - 恢复错误不允许降级为警告：psql 必须带 -v ON_ERROR_STOP=1。
#   - 断言失败必须影响最终退出码（不得用管道子 shell 里的 exit 1）。
#
# 共享判定库：scripts/prod-backup-lib.sh

set -euo pipefail

# launchd/cron 环境无用户 PATH，显式补齐 docker 所在目录（与 prod-backup.sh 对齐）
export PATH="/Applications/Docker.app/Contents/Resources/bin:/usr/local/bin:/opt/homebrew/bin:${PATH}"

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"

# shellcheck source=scripts/prod-backup-lib.sh
source "${SCRIPT_DIR}/prod-backup-lib.sh"

BACKUP_DIR="${BACKUP_DIR:-${REPO_ROOT}/backups}"
PG_CONTAINER="${PG_CONTAINER:-itsm-postgres-prod}"
PG_USER="${PG_USER:-itsm}"
PG_DATABASE="${PG_DATABASE:-itsm_prod}"

GREEN='\033[0;32m'; RED='\033[0;31m'; YELLOW='\033[1;33m'; NC='\033[0m'
log_info() { echo -e "${GREEN}[DRILL]${NC} $1"; }
log_warn() { echo -e "${YELLOW}[DRILL]${NC} $1"; }
log_err()  { echo -e "${RED}[DRILL]${NC} $1" >&2; }

# 1) 选定备份
BACKUP_FILE="${1:-}"
if [ -z "${BACKUP_FILE}" ]; then
  BACKUP_FILE="$(ls -t "${BACKUP_DIR}"/itsm_prod_*.sql.gz 2>/dev/null | head -1 || true)"
fi
if [ -z "${BACKUP_FILE}" ] || [ ! -f "${BACKUP_FILE}" ]; then
  log_err "no backup found in ${BACKUP_DIR}（先跑 scripts/prod-backup.sh）"
  exit 1
fi
log_info "drill target: $(basename "${BACKUP_FILE}")"

# 备份 Manifest（若与备份同目录存在，作为恢复来源基线读取）
BACKUP_MANIFEST="${BACKUP_FILE%.sql.gz}.manifest"
if [ -f "${BACKUP_MANIFEST}" ]; then
  log_info "backup manifest found: $(basename "${BACKUP_MANIFEST}")"
fi

# 并发安全标识：PID + 纳秒 + 随机串。
# 原实现用秒级时间戳，同一秒内启动两个演练必然撞库（CREATE DATABASE 冲突）
# 且共用同一个 /tmp/drill.sql 临时文件 → 演练互相污染，结论不可信。
make_drill_identifiers
PLAIN_SQL="${BACKUP_DIR}/.${DRILL_SQL_PREFIX}.sql"
DRILL_START="$(date +%s)"

cleanup() {
  docker exec "${PG_CONTAINER}" psql -U "${PG_USER}" -d postgres \
    -c "DROP DATABASE IF EXISTS ${DRILL_DB};" > /dev/null 2>&1 || true
  rm -f "${PLAIN_SQL}"
  docker exec "${PG_CONTAINER}" rm -f "/tmp/${DRILL_SQL_PREFIX}.sql" 2>/dev/null || true
}
trap cleanup EXIT

# 2) 创建隔离临时库
log_info "creating isolated drill database: ${DRILL_DB}"
if ! docker exec "${PG_CONTAINER}" psql -U "${PG_USER}" -d postgres \
    -c "CREATE DATABASE ${DRILL_DB};" > /dev/null; then
  log_err "failed to create drill database ${DRILL_DB}"
  exit 1
fi

# 3) 复制备份进容器并恢复
#
# 关键修复点：psql 必须带 -v ON_ERROR_STOP=1。
# 默认行为下 psql 遇到错误只打印到 stderr 并继续执行剩余语句，最后仍返回 0
# —— 这正是「恢复中途失败 / 关键表缺失，但演练报 PASSED」的根因。
# ON_ERROR_STOP=1 让第一条错误立刻中止并返回非 0；再用 -1（单事务）保证
# 半途失败不会在演练库里留下「恢复了一半」的残留状态。
log_info "restoring (ON_ERROR_STOP=1, single-transaction) ..."
gunzip -c "${BACKUP_FILE}" > "${PLAIN_SQL}"
docker cp "${PLAIN_SQL}" "${PG_CONTAINER}:/tmp/${DRILL_SQL_PREFIX}.sql"

restore_runner() {
  docker exec "${PG_CONTAINER}" psql -U "${PG_USER}" -d "${DRILL_DB}" \
    -v ON_ERROR_STOP=1 -1 -f "/tmp/${DRILL_SQL_PREFIX}.sql"
}

if ! restore_run_psql_strict "/tmp/${DRILL_SQL_PREFIX}.sql" restore_runner; then
  log_err "restore FAILED: SQL error during restore（不再继续断言，绝不报告 PASSED）"
  restore_drill_print_failures >&2
  exit 1
fi
log_info "restore completed with no SQL errors"

# 4) 断言
#    全部判定逻辑在 prod-backup-lib.sh 中，通过执行器注入 docker/psql，
#    保证判定可被反向故障注入测试真实驱动。
log_info "asserting restored schema and data ..."

query_runner() {
  docker exec "${PG_CONTAINER}" psql -U "${PG_USER}" -d "${DRILL_DB}" -At -c "$1"
}

# 容错查询：表不存在等查询错误不应终止脚本（否则运维看到的是"脚本莫名退出"，
# 而不是"哪张表缺失"这个可行动信息）。错误文本写入全局 QUERY_ERRORS。
#
# 注意 errexit 的处理：函数内不能裸 `set -e`/`set +e`（会污染全局开关，
# 且在管道子 shell 里 return 1 会让整条管道非 0 → set -e 终止脚本）。
# 这里用「命令后接 || true」吸收失败，并用 if 捕获真实退出码。
QUERY_ERRORS=""
query_runner_soft() {
  local sql="$1"
  local out rc
  out="$(docker exec "${PG_CONTAINER}" psql -U "${PG_USER}" -d "${DRILL_DB}" -At -c "${sql}" 2>&1)" || rc=$?
  rc="${rc:-0}"
  if [ "${rc}" -ne 0 ]; then
    QUERY_ERRORS="${QUERY_ERRORS}
${out}"
    return 1
  fi
  printf '%s' "${out}"
  return 0
}

# 4.1 关键表存在性（存在性失败 = 恢复断裂 = FAIL）
# 关键表清单以**真实生产 schema** 为准（表名已在真实 prod 库上逐一核对：
# configuration_items / ticket_ccs 均为复数形式，写错会让断言恒失败或漏检）。
CRITICAL_TABLES="users roles tenants permissions tickets incidents problems changes process_instances process_tasks sla_states operational_commands configuration_items ci_types ci_relationships ticket_approvals approval_records"
restore_assert_tables_exist "${CRITICAL_TABLES}" query_runner || true

# 4.2 关键表行数（记录进 Manifest；users/roles 必须非零）
#
# 逐表独立查询而非一个大 UNION ALL：UNION ALL 里任一表缺失会让整条查询
# 报错，导致**所有**表的行数都取不到（连存在的 users/roles 也一并丢失），
# 报错信息还会淹没真实失败点。
ROW_COUNT_TABLES="users roles tenants tickets incidents problems changes process_instances process_tasks sla_states operational_commands configuration_items"
ROW_COUNTS=""
for tbl in ${ROW_COUNT_TABLES}; do
  # 查询失败（表不存在等）必须被容忍 —— 否则 set -e 会让脚本在第一张缺表处
  # 静默退出，运维看到的是「脚本莫名退出」而非「哪张表缺失」。
  cnt="$(query_runner_soft "SELECT count(*) FROM ${tbl};" | tr -d '[:space:]' || true)"
  if [ -z "${cnt}" ]; then
    cnt="(missing)"
  fi
  ROW_COUNTS="${ROW_COUNTS}${tbl}|${cnt}
"
  log_info "  ${tbl}: ${cnt} rows"
done

if [ -z "${ROW_COUNTS}" ]; then
  restore_drill_fail "cannot query restored database for row counts"
else
  restore_assert_rows_nonzero "${ROW_COUNTS}" "users roles" || true
  # 关键表缺行数（查询失败/表不存在）同样算恢复不完整 ——
  # 「表在但查不出数据」与「表不存在」是同一类故障的不同表现。
  missing_cnt="$(echo "${ROW_COUNTS}" | awk -F'|' '$2=="(missing)"{print $1}' | tr '\n' ' ')"
  if [ -n "${missing_cnt}" ]; then
    restore_drill_fail "tables present in manifest but not queryable after restore:${missing_cnt}"
  fi
fi

# 4.3 结构完整性：索引 / 约束 / 序列（只导表不导索引是最常见的隐性恢复失败）
restore_assert_structure query_runner "index constraint sequence" || true

# 4.4 关联完整性：孤儿记录必须为 0
restore_assert_referential_integrity query_runner || true

# 4.5 汇总判定 —— 任一断言失败 → FAIL
#
# 原实现用 `FAIL=0` + 管道内 `exit 1`：while 在子 shell 中执行，exit 只退出子 shell，
# 外层 FAIL 永远是 0 —— 死代码。现改为把失败原因累积到全局数组，
# 由本处统一判定并影响最终退出码。
FAIL_COUNT="$(restore_drill_failure_count)"
if [ "${FAIL_COUNT}" -ne 0 ]; then
  log_err "RESTORE DRILL FAILED — ${FAIL_COUNT} assertion(s) failed:"
  restore_drill_print_failures >&2
  exit 1
fi

# 5) RTO/RPO 记录
DRILL_END="$(date +%s)"
RTO=$((DRILL_END - DRILL_START))
BACKUP_MTIME="$(stat -f '%Sm' -t '%Y-%m-%d %H:%M:%S' "${BACKUP_FILE}" 2>/dev/null || date -r "${BACKUP_FILE}" '+%Y-%m-%d %H:%M:%S' 2>/dev/null || echo unknown)"
NOW_EPOCH="$(date +%s)"
FILE_EPOCH="$(stat -f '%m' "${BACKUP_FILE}" 2>/dev/null || echo "${NOW_EPOCH}")"
RPO_HOURS=$(( (NOW_EPOCH - FILE_EPOCH) / 3600 ))

USERS_CNT="$(echo "${ROW_COUNTS}" | awk -F'|' '$1=="users"{print $2}')"
ROLES_CNT="$(echo "${ROW_COUNTS}" | awk -F'|' '$1=="roles"{print $2}')"

log_info "=========================================="
log_info "RESTORE DRILL PASSED"
log_info "  RTO（恢复耗时）: ${RTO}s"
log_info "  RPO（数据新鲜度）: 备份时间点 ${BACKUP_MTIME}（约 ${RPO_HOURS}h 前）"
log_info "  断言: 关键表存在 / users=${USERS_CNT} roles=${ROLES_CNT} 非零 / 索引+约束+序列完整 / 关联无孤儿"
log_info "=========================================="

# 6) 输出恢复后 Manifest 摘要（便于归档与人工复核）
MANIFEST_BACKUP_FILE="${BACKUP_FILE}"
MANIFEST_GIT_SHA="$(grep -m1 '^git_sha:' "${BACKUP_MANIFEST}" 2>/dev/null | sed 's/^git_sha: *//' || echo unknown)"
MANIFEST_PRODUCT_VERSION="$(grep -m1 '^product_version:' "${BACKUP_MANIFEST}" 2>/dev/null | sed 's/^product_version: *//' || echo unknown)"
MANIFEST_PG_VERSION="$(docker exec "${PG_CONTAINER}" psql -U "${PG_USER}" -d "${DRILL_DB}" -At -c 'SHOW server_version;' 2>/dev/null || echo unknown)"
MANIFEST_SCHEMA_VERSION="$(query_runner "SELECT max(version) FROM schema_migrations;" 2>/dev/null || echo unknown)"
MANIFEST_BACKUP_TIME="${BACKUP_MTIME}"
MANIFEST_CONSISTENT_SNAPSHOT="pg_dump default transactional snapshot (single-transaction restore)"
MANIFEST_ROW_COUNTS="${ROW_COUNTS}"
MANIFEST_INTEGRITY_SUMMARY="tables=$(echo "${CRITICAL_TABLES}" | tr ' ' ',')
indexes=$(query_runner "SELECT count(*) FROM pg_indexes WHERE schemaname='public';" 2>/dev/null || echo unknown)
constraints=$(query_runner "SELECT count(*) FROM pg_constraint c JOIN pg_namespace n ON n.oid=c.connamespace WHERE n.nspname='public';" 2>/dev/null || echo unknown)
sequences=$(query_runner "SELECT count(*) FROM information_schema.sequences WHERE sequence_schema='public';" 2>/dev/null || echo unknown)
orphan_rows=0"

build_backup_manifest
