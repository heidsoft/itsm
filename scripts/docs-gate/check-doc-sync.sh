#!/usr/bin/env bash
#
# scripts/docs-gate/check-doc-sync.sh
#
# Docs Gate C.5：代码 <-> 文档同步新鲜度检查。
#
# 检查项（可自动化验证的一致性信号）：
#   1. README / README.en 引用的 make 目标必须在 Makefile 中存在
#      （防止文档引导用户执行不存在的命令）。
#   2. ROADMAP.md 的 "Last synced" 日期落后最近一次提交超过 14 天
#      （防止路线图与代码迭代脱节）。
#   3. CHANGELOG.md 必须保留 [Unreleased] 段
#      （发布时才允许把它折叠成版本号）。
#   4. docs/documentation-governance.md 的 "最后审查" 日期超过 90 天
#      （防止治理规则本身过期）。
#
# 用法：
#   ./scripts/docs-gate/check-doc-sync.sh           # advisory 模式
#   ./scripts/docs-gate/check-doc-sync.sh --strict  # hard 模式
#

set -uo pipefail

ROOT_DIR="${DOCS_GATE_ROOT:-$(cd "$(dirname "$0")/../.." && pwd)}"
cd "${ROOT_DIR}"

STRICT="${1:-}"
FAILS=()

fail() {
  FAILS+=("$1")
  echo "FAIL: $1"
}

pass() {
  echo "PASS: $1"
}

# ---------- 跨平台日期解析 ----------
#
# 2026-12-12 实测的 CI 死代码：下面两处新鲜度检查都写成
# `date -j -f '%Y-%m-%d' "$d" +%s`（BSD/macOS 专有）。GitHub Actions 的
# ubuntu-latest 用 GNU coreutils，`date -j` 直接报「invalid option -- 'j'」
# 并返回空 → 旧代码用 `if [ -n "$ts" ]` 包裹判定 → 整段被**静默跳过**：
# 既不 PASS 也不 FAIL。结果是治理文档可以无限期不复审、ROADMAP 可以无限期
# 脱节，而 CI 上 C.5 依然全绿（CI 日志里找不到任何「新鲜度」输出行）。
#
# 修法两条同时成立：
#   1. 解析用跨平台写法（GNU `date -d` 优先，BSD `date -j -f` 兜底）；
#   2. **解析失败必须 fail-closed 显式 FAIL**，禁止再出现「跳过即通过」。
#      守卫自己失效时必须让守卫红，而不是安静地不检查。
#
# 结果通过全局变量 DATE_EPOCH 回传，**不能用命令替换**：
# 命令替换在子 shell 里执行，`fail()` 的 FAILS+= 和输出都传不回父进程，
# 那样 fail-closed 就成了空话。
DATE_EPOCH=""

# 把 'YYYY-MM-DD' 解析为 epoch。成功写 DATE_EPOCH 返回 0；
# 失败显式 FAIL 并返回 1（fail-closed）。
parse_date_epoch() {
  local d="$1"
  local label="$2"
  local ts
  DATE_EPOCH=""

  # 只接受严格的 YYYY-MM-DD。GNU `date -d` 会把任意字符串解释成相对日期
  # （例如 'tomorrow'），若不校验格式，格式写错的声明会被静默当成合法日期。
  if ! [[ "$d" =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}$ ]]; then
    fail "$label 的日期（${d}）不是 YYYY-MM-DD 格式，无法解析"
    return 1
  fi

  # GNU coreutils：date -d 'YYYY-MM-DD' +%s
  ts=$(date -d "$d" +%s 2>/dev/null)
  if [ -z "$ts" ]; then
    # BSD / macOS：date -j -f '%Y-%m-%d' 'YYYY-MM-DD' +%s
    ts=$(date -j -f '%Y-%m-%d' "$d" +%s 2>/dev/null)
  fi

  if [ -z "$ts" ]; then
    fail "$label 的日期（${d}）无法解析为时间戳：当前 date 实现既不支持 GNU 'date -d' 也不支持 BSD 'date -j -f'，新鲜度判定无法执行"
    return 1
  fi

  DATE_EPOCH="$ts"
  return 0
}

# ---------- 1. README 引用的 make 目标必须存在 ----------
check_make_targets() {
  local file="$1"
  [ -f "$file" ] || return 0
  # 提取 `make <target>`（排除 make install/依赖安装类的通配），逐一核对 Makefile
  local targets
  targets=$(grep -oE 'make [a-z][a-z0-9_-]+' "$file" | awk '{print $2}' | sort -u)
  local available
  available=$(grep -E '^[a-zA-Z_-]+:' Makefile | sed 's/:.*//' | sort -u)
  for t in ${targets}; do
    if grep -qx "$t" <<< "$available"; then
      pass "$file: make ${t} 存在于 Makefile"
    else
      fail "$file 引用了 Makefile 中不存在的目标: make ${t}"
    fi
  done
}

check_make_targets README.md
check_make_targets README.en.md

# ---------- 2. ROADMAP Last synced 新鲜度 ----------
if [ -f ROADMAP.md ]; then
  synced=$(grep -m1 -oE 'Last synced: [0-9]{4}-[0-9]{2}-[0-9]{2}' ROADMAP.md | grep -oE '[0-9]{4}-[0-9]{2}-[0-9]{2}')
  if [ -z "$synced" ]; then
    fail "ROADMAP.md 缺少 'Last synced: YYYY-MM-DD' 声明"
  else
    last_commit_date=$(git log -1 --format=%cd --date=format:%Y-%m-%d 2>/dev/null)
    if [ -n "$last_commit_date" ]; then
      if parse_date_epoch "$synced" "ROADMAP.md Last synced"; then
        synced_ts="$DATE_EPOCH"
        if parse_date_epoch "$last_commit_date" "最近提交日期"; then
          commit_ts="$DATE_EPOCH"
          age_days=$(( (commit_ts - synced_ts) / 86400 ))
          if [ "$age_days" -gt 14 ]; then
            fail "ROADMAP Last synced (${synced}) 落后最近提交 (${last_commit_date}) ${age_days} 天，超过 14 天阈值"
          else
            pass "ROADMAP Last synced (${synced}) 与最近提交 (${last_commit_date}) 同步（落后 ${age_days} 天）"
          fi
        fi
      fi
    fi
  fi
else
  fail "ROADMAP.md 不存在"
fi

# ---------- 3. CHANGELOG [Unreleased] 段 ----------
if [ -f CHANGELOG.md ]; then
  if grep -q '^## \[Unreleased\]' CHANGELOG.md; then
    pass "CHANGELOG.md 保留 [Unreleased] 段"
  else
    fail "CHANGELOG.md 缺少 [Unreleased] 段（发布后也必须保留空段）"
  fi
else
  fail "CHANGELOG.md 不存在"
fi

# ---------- 4. 治理文档审查新鲜度 ----------
GOV="docs/documentation-governance.md"
if [ -f "$GOV" ]; then
  reviewed=$(grep -m1 -oE '最后审查：[0-9]{4}-[0-9]{2}-[0-9]{2}' "$GOV" | grep -oE '[0-9]{4}-[0-9]{2}-[0-9]{2}')
  if [ -z "$reviewed" ]; then
    fail "$GOV 缺少 '最后审查：YYYY-MM-DD' 声明"
  else
    if parse_date_epoch "$reviewed" "$GOV 最后审查日期"; then
      now_ts=$(date +%s)
      age_days=$(( (now_ts - DATE_EPOCH) / 86400 ))
      if [ "$age_days" -gt 90 ]; then
        fail "$GOV 最后审查（${reviewed}）已 ${age_days} 天未复审，超过 90 天阈值"
      else
        pass "$GOV 最后审查（${reviewed}）新鲜度正常（${age_days} 天）"
      fi
    fi
  fi
else
  fail "$GOV 不存在"
fi

# ---------- 5. Swagger 文档核心路径冒烟（C.6） ----------
# 检查生成的 OpenAPI 文档包含核心域路径且非陈旧空壳。完整的注解-文档一致性
# 由 CI api-contract-check.yml 的 swagger-docs-freshness job 强制（重新生成 + git diff）。
SWAGGER_JSON="itsm-backend/docs/swagger.json"
if [ -f "$SWAGGER_JSON" ]; then
  for p in '/api/v1/incidents' '/api/v1/problems' '/api/v1/changes' '/api/v1/users'; do
    if grep -q "\"${p}\"" "$SWAGGER_JSON" || grep -q "\"${p}/" "$SWAGGER_JSON"; then
      pass "swagger.json 包含核心域路径 ${p}"
    else
      fail "swagger.json 缺少核心域路径 ${p}（先执行 make swagger-gen 重新生成）"
    fi
  done
else
  fail "$SWAGGER_JSON 不存在（执行 make swagger-gen 生成）"
fi

# ---------- 结果 ----------
echo ""
if [ "${#FAILS[@]}" -gt 0 ]; then
  echo "check-doc-sync: ${#FAILS[@]} 项不一致"
  if [ "$STRICT" = "--strict" ]; then
    exit 1
  fi
  echo "[advisory] 仅报告，不阻断。"
fi
exit 0
