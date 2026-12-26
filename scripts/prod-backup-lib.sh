#!/bin/bash
# prod-backup-lib.sh - ITSM prod 备份/恢复演练的共享判定库
#
# 存在理由：备份与恢复的「是否真的成功」判定必须只有一个事实源。
# 原实现把判定逻辑内联在 prod-restore-drill.sh 里，导致：
#   - 恢复错误被 `|| log_warn` 降级为警告；
#   - 断言只覆盖 users/roles 非零，tickets/changes 等目标表为空照样 PASSED；
#   - `while` 管道子 shell 里的 `exit 1` 无法影响外层判定（FAIL=0 是死代码）。
# 本库把判定拆成可注入依赖的纯函数，使反向故障注入（损坏备份 / 非法 SQL /
# 恢复中途失败 / 缺约束索引 / 数据不完整 / 并发演练）可以被真实执行。
#
# 设计约束：
#   - 只做「判定与构造」，不执行 docker/psql（由调用方注入执行器）；
#   - 所有判定函数返回 0=通过 / 1=失败，并把失败原因写入全局数组；
#   - 禁止在任何判定里把失败降级为警告。

# 全局失败原因累积（供调用方统一输出）
RESTORE_DRILL_FAILURES=()

# 记录一条失败原因。
#
# 关键设计：这里**不能** return 1。
# bash 的 `return` 会让整个调用方函数提前返回 —— 若在断言函数中间调用
# （例如「表缺失」分支里再记录第二条原因），第一条记录就会中断后续检查，
# 造成「只报第一个错误就停」的行为差异。
# 正确语义是：记录失败 → 由各断言函数在末尾统一返回自己的判定码。
restore_drill_fail() {
  RESTORE_DRILL_FAILURES+=("$1")
  return 0
}

restore_drill_reset_failures() {
  RESTORE_DRILL_FAILURES=()
}

restore_drill_failure_count() {
  echo "${#RESTORE_DRILL_FAILURES[@]}"
}

restore_drill_print_failures() {
  local i
  for i in "${!RESTORE_DRILL_FAILURES[@]}"; do
    echo "  - ${RESTORE_DRILL_FAILURES[$i]}"
  done
}

# ---------------------------------------------------------------------------
# 1) 恢复执行器契约
# ---------------------------------------------------------------------------
# 恢复必须「遇到任何非预期错误即失败」。psql 以 -v ON_ERROR_STOP=1 运行：
#   - 该开关让 psql 在第一条 SQL 错误上立刻退出并返回非 0；
#   - 不用它时，psql 默认继续执行后续语句并最终返回 0（除非用了 --single-transaction），
#     这正是「恢复中途失败仍报告 PASSED」的根因。
#
# 传入的执行器必须：
#   - 把 psql 的 stderr 合并到 stdout 或单独返回；
#   - 以 psql 的真实退出码作为返回值（不得 `|| true` 吞掉）。
#
# $1: psql 容器内执行的 SQL 文件路径（容器内路径）
# $2: 执行器函数名（接收 SQL 路径，stdout=psql 输出，return code=psql 退出码）
#
# 返回 0=恢复无错误 / 1=恢复出错（错误详情写 stderr）
restore_run_psql_strict() {
  local sql_path="$1"
  local runner="${2:-}"
  local out rc

  if [ -z "${runner}" ]; then
    restore_drill_fail "restore runner not provided"
    return 1
  fi

  local restore_errexit=0
  case "$-" in *e*) restore_errexit=1; set +e ;; esac

  out="$("${runner}" "${sql_path}" 2>&1)"
  rc=$?

  if [ "${rc}" -ne 0 ]; then
    # 保留 psql 的原始错误文本（已脱敏提示：不含凭据），便于定位失败点。
    echo "${out}" | tail -20 >&2
    restore_drill_fail "psql restore exited with code ${rc}（ON_ERROR_STOP=1 已启用，恢复在首个错误处中止）"
    [ "${restore_errexit}" -eq 1 ] && set -e
    return 1
  fi
  [ "${restore_errexit}" -eq 1 ] && set -e
  return 0
}
# ---------------------------------------------------------------------------
# 2) 关键表断言
# ---------------------------------------------------------------------------
# 关键业务表清单与「可接受的空表」判定。
# 注意：tickets / incidents / changes / problems 等业务表在某些部署上可能真的为空
# （新装环境），因此不能简单地「必须非零」；但也绝不能「查都不查」。
# 正确语义是：**表必须存在**（存在性失败 = 恢复断裂 = FAIL），
# 且**用户/角色必须非零**（这两个是租户可用性的最小基线）。
# 行数本身记入 Manifest 供人工复核。
#
# $1: 表名列表（空格分隔）
# $2: 查询执行器（接收 SQL，返回 "表名|行数" 多行文本；失败返回非 0）
restore_assert_tables_exist() {
  local tables="$1"
  local runner="$2"
  local sql tbl rows rc found missing=""
  local -a want got

  # 判定函数内部全程关闭 errexit：判定逻辑里的 grep/条件测试在「不匹配」
  # 时返回非 0 是正常语义（表示"没找到"），不能让 set -e 把整个演练脚本
  # 静默终止 —— 那正是我们要消除的"悄悄不判就退出"。
  local restore_errexit=0
  case "$-" in *e*) restore_errexit=1; set +e ;; esac

  for tbl in ${tables}; do want+=("${tbl}"); done

  sql="SELECT table_name FROM information_schema.tables WHERE table_schema='public' AND table_name IN ($(printf "'%s'," "${want[@]}" | sed 's/,$//')) ORDER BY table_name;"
  rows="$("${runner}" "${sql}" 2>&1)"
  rc=$?
  if [ "${rc}" -ne 0 ]; then
    restore_drill_fail "cannot query restored schema: ${rows}"
    [ "${restore_errexit}" -eq 1 ] && set -e
    return 1
  fi

  got=()
  while IFS= read -r line; do
    [ -n "${line}" ] && got+=("${line}")
  done <<<"${rows}"

  for tbl in "${want[@]}"; do
    if ! printf '%s\n' "${got[@]:-}" | grep -qx "${tbl}"; then
      missing="${missing} ${tbl}"
    fi
  done

  if [ -n "${missing}" ]; then
    restore_drill_fail "missing tables after restore:${missing}"
    [ "${restore_errexit}" -eq 1 ] && set -e
    return 1
  fi
  [ "${restore_errexit}" -eq 1 ] && set -e
  return 0
}

# 关键基线表必须非零（租户可用性最小基线）
# $1: "表名|行数" 多行文本
# $2: 期望非零的表名（空格分隔）
restore_assert_rows_nonzero() {
  local row_counts="$1"
  local must_nonzero="$2"
  local tbl cnt ok=0

  local restore_errexit=0
  case "$-" in *e*) restore_errexit=1; set +e ;; esac

  for tbl in ${must_nonzero}; do
    cnt="$(echo "${row_counts}" | awk -F'|' -v t="${tbl}" '$1==t{print $2}')"
    if [ -z "${cnt}" ]; then
      restore_drill_fail "row count missing for table ${tbl}"
      ok=1
      continue
    fi
    if [ "${cnt}" -eq 0 ] 2>/dev/null; then
      restore_drill_fail "table ${tbl} is empty after restore (expected non-zero)"
      ok=1
    fi
  done
  [ "${restore_errexit}" -eq 1 ] && set -e
  return "${ok}"
}

# ---------------------------------------------------------------------------
# 3) 结构完整性断言：索引 / 约束 / 序列
# ---------------------------------------------------------------------------
# 恢复出来只有表、但索引和约束全丢（只导出了表定义）的情况非常常见，
# 且业务在低并发下看不出问题，直到唯一键冲突或外键失效才爆发。
#
# $1: 查询执行器（接收 SQL，返回计数文本）
# $2: 期望非零的对象种类：索引 / 约束 / 序列（空格分隔）
restore_assert_structure() {
  local runner="$1"
  local expect_kinds="$2"
  local sql kind cnt rc ok=0

  local restore_errexit=0
  case "$-" in *e*) restore_errexit=1; set +e ;; esac

  for kind in ${expect_kinds}; do
    case "${kind}" in
      index)
        sql="SELECT count(*) FROM pg_indexes WHERE schemaname='public';"
        ;;
      constraint)
        sql="SELECT count(*) FROM pg_constraint c JOIN pg_namespace n ON n.oid=c.connamespace WHERE n.nspname='public';"
        ;;
      sequence)
        sql="SELECT count(*) FROM information_schema.sequences WHERE sequence_schema='public';"
        ;;
      *)
        restore_drill_fail "unknown structure kind: ${kind}"
        ok=1
        continue
        ;;
    esac
    cnt="$("${runner}" "${sql}" 2>&1)"
    rc=$?
    if [ "${rc}" -ne 0 ] || [ -z "${cnt}" ]; then
      restore_drill_fail "cannot count ${kind} after restore: ${cnt}"
      ok=1
      continue
    fi
    if [ "${cnt}" -eq 0 ] 2>/dev/null; then
      restore_drill_fail "no ${kind} present after restore (schema incomplete)"
      ok=1
    fi
  done
  [ "${restore_errexit}" -eq 1 ] && set -e
  return "${ok}"
}

# ---------------------------------------------------------------------------
# 4) 业务关联完整性摘要
# ---------------------------------------------------------------------------
# 「行数非零」不等于「数据自洽」。这里对最容易断裂的跨表引用做一次
# LEFT JOIN 计数：孤儿记录数必须为 0。
#
# $1: 查询执行器
restore_assert_referential_integrity() {
  local runner="$1"
  local sql rc out ok=0
  local -a checks=(
    "orphan_ticket_approver|SELECT count(*) FROM ticket_approvals ta LEFT JOIN tickets t ON t.id=ta.ticket_id WHERE t.id IS NULL;"
    "orphan_process_task|SELECT count(*) FROM process_tasks pt LEFT JOIN process_instances pi ON pi.id=pt.process_instance_id WHERE pi.id IS NULL;"
    "orphan_ticket_cc|SELECT count(*) FROM ticket_ccs cc LEFT JOIN tickets t ON t.id=cc.ticket_id WHERE t.id IS NULL;"
  )
  local entry name sql_part cnt

  local restore_errexit=0
  case "$-" in *e*) restore_errexit=1; set +e ;; esac

  for entry in "${checks[@]}"; do
    name="${entry%%|*}"
    sql_part="${entry#*|}"
    out="$("${runner}" "${sql_part}" 2>&1)"
    rc=$?
    if [ "${rc}" -ne 0 ]; then
      # 表不存在 = 该表未启用（可选域），不算失败；但要能区分「查询失败」与「表缺失」。
      if echo "${out}" | grep -qiE 'does not exist'; then
        continue
      fi
      restore_drill_fail "referential check ${name} failed: ${out}"
      ok=1
      continue
    fi
    cnt="$(echo "${out}" | tr -d '[:space:]')"
    if [ "${cnt}" = "0" ]; then
      continue
    fi
    if [ -z "${cnt}" ]; then
      restore_drill_fail "referential check ${name} returned empty result"
      ok=1
      continue
    fi
    restore_drill_fail "referential integrity broken: ${name} = ${cnt} orphan row(s)"
    ok=1
  done
  [ "${restore_errexit}" -eq 1 ] && set -e
  return "${ok}"
}

# ---------------------------------------------------------------------------
# 5) 备份 Manifest 构造
# ---------------------------------------------------------------------------
# 备份文件本身只是一个 SQL 压缩包，缺少「这是哪个版本、哪个 SHA、什么 PG、
# 什么 Schema、关键表多少行」的元数据 → 恢复时无法判断「恢复的是不是
# 期望的那个版本」。Manifest 补齐这一环，并随备份一同落盘。
#
# 参数（全部走环境变量注入，便于测试替身）：
#   MANIFEST_BACKUP_FILE     备份文件路径（算 SHA-256）
#   MANIFEST_GIT_SHA         源码 SHA
#   MANIFEST_PRODUCT_VERSION 产品版本
#   MANIFEST_PG_VERSION      PostgreSQL 版本
#   MANIFEST_SCHEMA_VERSION  Schema/Migration 版本
#   MANIFEST_BACKUP_TIME     备份时间（ISO8601）
#   MANIFEST_CONSISTENT_SNAPSHOT 一致性快照信息（pg_dump 默认即事务快照）
#   MANIFEST_ROW_COUNTS      "表名|行数" 多行文本
#   MANIFEST_INTEGRITY_SUMMARY  关联完整性摘要文本
#
# 输出：manifest 文本（stdout）
build_backup_manifest() {
  local file="${MANIFEST_BACKUP_FILE:-}"
  local sha="unknown"
  if [ -n "${file}" ] && [ -f "${file}" ]; then
    if command -v sha256sum >/dev/null 2>&1; then
      sha="$(sha256sum "${file}" | awk '{print $1}')"
    elif command -v shasum >/dev/null 2>&1; then
      sha="$(shasum -a 256 "${file}" | awk '{print $1}')"
    fi
  fi

  cat <<EOF
# ITSM prod backup manifest
# 生成时间: ${MANIFEST_BACKUP_TIME:-unknown}
git_sha: ${MANIFEST_GIT_SHA:-unknown}
product_version: ${MANIFEST_PRODUCT_VERSION:-unknown}
postgres_version: ${MANIFEST_PG_VERSION:-unknown}
schema_version: ${MANIFEST_SCHEMA_VERSION:-unknown}
backup_time: ${MANIFEST_BACKUP_TIME:-unknown}
consistent_snapshot: ${MANIFEST_CONSISTENT_SNAPSHOT:-pg_dump default transactional snapshot}
backup_file: $(basename "${file:-unknown}")
file_sha256: ${sha}
file_size_bytes: $( [ -n "${file}" ] && [ -f "${file}" ] && wc -c < "${file}" | tr -d ' ' || echo unknown )

## 关键业务表记录数量
${MANIFEST_ROW_COUNTS:-（未采集）}

## 关键业务关联完整性摘要
${MANIFEST_INTEGRITY_SUMMARY:-（未采集）}
EOF
}

# ---------------------------------------------------------------------------
# 6) 演练标识：并发安全
# ---------------------------------------------------------------------------
# 原实现用秒级时间戳（itsm_drill_<TS> / .drill_<TS>.sql），
# 同一秒内启动两个演练必然撞库撞临时文件。
# 这里用 PID + 纳秒 + 随机串，保证同机并发互不冲突。
make_drill_identifiers() {
  local pid=$$
  local nanos
  nanos="$(date +%N 2>/dev/null || echo 0)"
  local rand
  rand="$(head -c 4 /dev/urandom 2>/dev/null | od -An -tx1 | tr -d ' \n' || echo 0)"
  local suffix="${pid}_${nanos}_${rand}"

  DRILL_DB="itsm_drill_${suffix}"
  DRILL_SQL_PREFIX="drill_${suffix}"
  export DRILL_DB DRILL_SQL_PREFIX
}
