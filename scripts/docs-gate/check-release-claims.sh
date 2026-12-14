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
ACCEPT_DOC="${ROOT_DIR}/docs/quality/customer-acceptance.md"

scan_acceptance_truth() {
  if [ ! -f "${TRUTH_FILE}" ] || [ ! -f "${ACCEPT_DOC}" ]; then
    return 0
  fi
  while IFS='|' read -r qa_id anchor_file anchor_sym _rest; do
    # 跳过空行与注释
    [[ -z "${qa_id}" || "${qa_id}" =~ ^[[:space:]]*# ]] && continue
    qa_id="$(echo "${qa_id}" | tr -d '[:space:]')"
    anchor_file="$(echo "${anchor_file}" | tr -d '[:space:]')"
    anchor_sym="$(echo "${anchor_sym}" | tr -d '[:space:]')"
    [[ -z "${qa_id}" || -z "${anchor_file}" || -z "${anchor_sym}" ]] && continue

    # (1) 锚点校验：能力必须真的在代码里（防清单伪造 / 能力回退后清单腐烂）
    if [ ! -f "${ROOT_DIR}/${anchor_file}" ] || ! grep -qF -- "${anchor_sym}" "${ROOT_DIR}/${anchor_file}" 2>/dev/null; then
      echo "  - ${ACCEPT_DOC#${ROOT_DIR}/}:${qa_id} anchor missing (${anchor_file} :: ${anchor_sym})"
      VIOLATIONS=$((VIOLATIONS + 1))
      continue
    fi

    # (2) 真值校验：已交付能力不得在验收文档中与否定声明同现。
    #     逐行扫描；同一"单元格/短句"（| 或 ；或 。分段）内同时含 ID 与否定词即违规。
    local hits
    hits="$(awk \
      -v id="${qa_id}" \
      -v neg='尚未实现|未实现|未关闭|未交付|未实现|not implemented|未闭合|待实现' \
      '
      BEGIN { nneg = split(neg, negarr, "|") }
      {
        line = $0
        # 按表格分隔符/句号/分号切成短句，逐段判断
        nseg = split(line, segs, /[|；;。]/)
        for (s = 1; s <= nseg; s++) {
          seg = segs[s]
          if (index(seg, id) == 0) continue
          # 去掉 ID 本身后再找否定词（避免 ID 描述文字误命中）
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
      ' "${ACCEPT_DOC}" 2>/dev/null)"
    if [ -n "${hits}" ]; then
      echo "${hits}"
      VIOLATIONS=$((VIOLATIONS + $(echo "${hits}" | wc -l | tr -d ' ')))
    fi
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
