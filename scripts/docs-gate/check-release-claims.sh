#!/usr/bin/env bash
#
# scripts/docs-gate/check-release-claims.sh
#
# Gate C.4 — 发布报告无 revision 锚点断言检测。
#
# 规则（见 docs/delivery/release-guide.md §禁止出现的表述 与 docs/documentation-governance.md §维护规则 #6）：
#   任何 release / certification / readiness 文档若出现"全部通过""立即上线"
#   "零阻断""完美""彻底解决""100% 覆盖"等无 revision 锚点的总结性断言，
#   必须保证同一段落（或紧邻上下文）出现 commit SHA + 日期 + 镜像 digest 之一。
#   缺失即视为不可签字证据。
#
# 检测方式：
#   1. 扫描 docs/delivery/** 与 docs/*certification* 与 docs/*release-*.md。
#   2. 匹配禁用表述列表。
#   3. 抽取同一段（前后 5 行窗口）是否含 commit SHA / 日期 / 镜像 digest。
#
# 当前阶段（v1.5）advisory：仅警告，不阻断。
# v2.0 起升级为 hard。
#
# 用法：
#   ./scripts/docs-gate/check-release-claims.sh [--strict]
#

set -uo pipefail

ROOT_DIR="${DOCS_GATE_ROOT:-$(cd "$(dirname "$0")/../.." && pwd)}"
cd "${ROOT_DIR}"

STRICT="${1:-}"
VIOLATIONS=0

echo "########################################"
echo "# Gate C.4 — 发布报告无 revision 断言检测"
echo "########################################"

# 禁用表述（中文 + 英文）
BANNED_PHRASES=(
  '全部通过'
  '全部 OK'
  '全部完成'
  '立即上线'
  '可以发布'
  '零阻断'
  '零问题'
  '无 P0'
  '完美'
  '彻底解决'
  '100% 覆盖'
  '覆盖率达成'
  'no blocker'
  'all green'
  'ready to ship'
  'production ready'
)

# 锚点正则：commit SHA（短 7 位 / 完整）/ 日期 / 镜像 digest
# Keep this POSIX awk compatible: macOS awk does not enable interval expressions
# such as {7,} consistently.
ANCHOR_REGEX='(commit[[:space:]]+[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]|sha256:[0-9a-f]+|20[0-9][0-9]-[0-9][0-9]-[0-9][0-9])'

scan_claims() {
  local file="$1"
  local phrase="$2"
  awk -v phrase="${phrase}" -v anchor="${ANCHOR_REGEX}" '
    { lines[NR] = $0 }
    END {
      total_lines = NR
      for (line_no = 1; line_no <= total_lines; line_no++) {
        if (lines[line_no] ~ phrase) {
        # 上下文窗口：前后 5 行
        win_start = (line_no > 5) ? line_no - 5 : 1
        win_end = (line_no + 5 < total_lines) ? line_no + 5 : total_lines
        win = ""
        for (i = win_start; i <= win_end; i++) {
          win = win " " lines[i]
        }
        if (win !~ anchor) {
          printf("  - %s:%d :: \"%s\" without anchor (commit/date/digest)\n", FILENAME, line_no, phrase)
          }
        }
      }
    }
  ' "${file}"
}

while IFS= read -r -d '' f; do
  [[ "${f}" =~ (docs/delivery/|docs/.*certification|docs/.*readiness|docs/.*release-|docs/.*GA-) ]] || continue
  # 模板/指南文件本身就是"如何写发布报告"的样例，不应该自带 commit/date 锚点
  [[ "${f}" =~ (-template\.md$|-guide\.md$) ]] && continue
  for phrase in "${BANNED_PHRASES[@]}"; do
    HITS="$(scan_claims "${f}" "${phrase}" 2>/dev/null || true)"
    if [ -n "${HITS}" ]; then
      echo "${HITS}"
      VIOLATIONS=$((VIOLATIONS + $(echo "${HITS}" | wc -l | tr -d ' ')))
    fi
  done
done < <(git ls-files -z '*.md')

# ---------------------------------------------------------------------------
# C.4b — 已交付能力的验收真值一致性
#
# 真值来源必须是代码本身，不是文档自述（r87 审计教训：QA-0303 已合并 main，
# customer-acceptance.md 却仍写"尚未实现/未关闭"，误导商业验收签字）。
#
# delivered-capabilities.txt 每行：`QA-ID|相对仓库根的代码锚点文件|锚点符号`
#   - 锚点文件/符号不存在 → 清单腐烂（能力被回退或 ID 写错）→ FAIL（fail-closed）
#   - 锚点存在（能力已交付）→ 验收文档中该 ID 不得与"未实现/未关闭/尚未实现"
#     等否定声明同现 → 否则 FAIL
# 否定声明必须与 ID 处于同一表格单元格/短句内（分隔段不含换行、长度 ≤ 80），
# 避免跨行误伤"已实现"的历史说明。
# ---------------------------------------------------------------------------
TRUTH_FILE="${ROOT_DIR}/scripts/docs-gate/delivered-capabilities.txt"
DEFAULT_ACCEPT_DOC="docs/quality/customer-acceptance.md"

scan_acceptance_truth() {
  if [ ! -f "${TRUTH_FILE}" ]; then
    return 0
  fi
  while IFS='|' read -r qa_id anchor_file anchor_sym scan_docs _rest; do
    # 跳过空行与注释
    [[ -z "${qa_id}" || "${qa_id}" =~ ^[[:space:]]*# ]] && continue
    qa_id="$(echo "${qa_id}" | tr -d '[:space:]')"
    anchor_file="$(echo "${anchor_file}" | tr -d '[:space:]')"
    anchor_sym="$(echo "${anchor_sym}" | tr -d '[:space:]')"
    scan_docs="$(echo "${scan_docs}" | tr -d '[:space:]')"
    [[ -z "${qa_id}" || -z "${anchor_file}" || -z "${anchor_sym}" ]] && continue
    # 第 4 列缺省：向后兼容 r87 的三列清单，仍扫 customer-acceptance.md
    [[ -z "${scan_docs}" ]] && scan_docs="${DEFAULT_ACCEPT_DOC}"

    # (1) 锚点校验：能力必须真的在代码里（防清单伪造 / 能力回退后清单腐烂）
    if [ ! -f "${ROOT_DIR}/${anchor_file}" ] || ! grep -qF -- "${anchor_sym}" "${ROOT_DIR}/${anchor_file}" 2>/dev/null; then
      echo "  - ${scan_docs%%%,*}:${qa_id} anchor missing (${anchor_file} :: ${anchor_sym})"
      VIOLATIONS=$((VIOLATIONS + 1))
      continue
    fi

    # (2) 真值校验：已交付能力不得在第 4 列声明的每一份文档中与否定声明同现。
    #     同一"单元格/短句"（| 或 ；或 。分段）内同时含 ID 与否定词即违规。
    local doc hits
    local IFS_BACKUP="${IFS}"
    IFS=',' read -r -a doc_list <<< "${scan_docs}"
    IFS="${IFS_BACKUP}"
    for doc in "${doc_list[@]}"; do
      doc="$(echo "${doc}" | tr -d '[:space:]')"
      [[ -z "${doc}" ]] && continue
      if [ ! -f "${ROOT_DIR}/${doc}" ]; then
        # fail-closed：清单声明的文档必须存在，否则守卫可借"删文档"静默失明
        echo "  - ${doc}: scan doc missing for ${qa_id}"
        VIOLATIONS=$((VIOLATIONS + 1))
        continue
      fi
      hits="$(cd "${ROOT_DIR}" && awk \
        -v id="${qa_id}" \
        -v neg='尚未实现|未实现|未关闭|未交付|not implemented|未闭合|待实现|尚未落地' \
        '
        BEGIN { nneg = split(neg, negarr, "|"); placeholder = "__TARGET_ID__" }
        {
          line = $0
          # 状态表常见形态：QA-ID 在第 1 列、状态词在第 3 列（分列）。
          # 因此先看整行：保护目标 ID → 剔除行内其他 QA-ID → 判断否定词，
          # 避免「同一行里别的 ID 被标未实现」误伤目标 ID。
          guarded = line
          gsub(id, placeholder, guarded)
          gsub(/QA-[0-9][0-9][0-9]+/, "", guarded)
          gsub(placeholder, id, guarded)
          if (index(guarded, id) > 0) {
            rest = guarded
            gsub(id, "", rest)
            hit = 0
            for (k = 1; k <= nneg; k++) {
              if (index(rest, negarr[k]) > 0) { hit = 1; break }
            }
            if (hit) {
              printf("%s:%d :: %s marked not-implemented in acceptance doc\n", FILENAME, FNR, id)
              found = 1
              next
            }
          }
          # 叙述句：按短句（；。/分号）切分，仍要求 ID 与否定词同段
          nseg = split(line, segs, /[；;。]/)
          for (s = 1; s <= nseg; s++) {
            seg = segs[s]
            if (index(seg, id) == 0) continue
            rest = seg
            gsub(id, "", rest)
            hit = 0
            for (k = 1; k <= nneg; k++) {
              if (index(rest, negarr[k]) > 0) { hit = 1; break }
            }
            if (hit) {
              printf("%s:%d :: %s marked not-implemented in acceptance doc\n", FILENAME, FNR, id)
              found = 1
            }
          }
        }
        END { exit(found ? 1 : 0) }
        ' "${doc}" 2>/dev/null)"
      if [ -n "${hits}" ]; then
        echo "${hits}"
        VIOLATIONS=$((VIOLATIONS + $(echo "${hits}" | wc -l | tr -d ' ')))
      fi
    done
  done < "${TRUTH_FILE}"
}

scan_acceptance_truth

echo ""
echo "########################################"
echo "# Gate C.4 Summary: ${VIOLATIONS} claim(s) without anchor"
echo "########################################"

if [ "${STRICT}" = "--strict" ]; then
  if [ "${VIOLATIONS}" -gt 0 ]; then
    echo "::error::Release claims without commit/date/digest anchor detected. Add evidence or revise language."
    exit 1
  fi
fi

if [ "${VIOLATIONS}" -gt 0 ]; then
  echo "[advisory] ${VIOLATIONS} claim(s) lack revision anchor. See RELEASE_TEMPLATE for compliant format."
fi
exit 0
