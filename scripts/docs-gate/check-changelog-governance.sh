#!/usr/bin/env bash
#
# scripts/docs-gate/check-changelog-governance.sh
#
# Docs Gate C.9 — CHANGELOG 分片治理（始终 hard / fail-closed）。
#
# 校验项：
#   1. 分片格式（严格 YAML 子集解析，非法 YAML 直接拒绝）；
#   2. 必填字段（ID/QA/PR/Domain/Breaking/Upgrade、kind、body、time）；
#   3. 分片重复（ID 全局唯一、正文重复识别）；
#   4. 用户可见代码变更缺少分片检查（纯测试/文档/内部工具路径按规则豁免）；
#   5. 普通 PR 直接修改 CHANGELOG 检查（CHANGELOG 必须等于 Changie 生成结果）；
#   6. 历史版本记录保护（相对基线版本段不得删除或改写，允许原样移入归档）；
#   7. 生成确定性（连续两次 changie merge --dry-run 输出一致且等于 CHANGELOG.md）；
#   8. 工具缺失/执行失败一律失败（fail-closed）。
#
# 用法：
#   CHANGELOG_BASE_REF=origin/main ./scripts/docs-gate/check-changelog-governance.sh
#   ./scripts/docs-gate/check-changelog-governance.sh --strict   # --strict 仅为接口兼容，本门禁始终 hard
#

set -uo pipefail

ROOT_DIR="${DOCS_GATE_ROOT:-$(cd "$(dirname "$0")/../.." && pwd)}"
cd "${ROOT_DIR}"

BASE="${CHANGELOG_BASE_REF:-}"
HEAD="${CHANGELOG_HEAD_REF:-HEAD}"

if ! command -v node >/dev/null 2>&1; then
  echo "FAIL: 未找到 node，无法执行 CHANGELOG 治理检查（fail-closed）"
  exit 1
fi

if [[ ! -f "${ROOT_DIR}/scripts/changelog/validate.js" ]]; then
  echo "FAIL: 缺少 scripts/changelog/validate.js（fail-closed）"
  exit 1
fi

ARGS=(--root "${ROOT_DIR}" --head "${HEAD}")
if [[ -n "${BASE}" ]]; then
  ARGS+=(--base "${BASE}")
fi

node "${ROOT_DIR}/scripts/changelog/validate.js" ${ARGS[@]+"${ARGS[@]}"}
RC=$?
if [[ "${RC}" -ne 0 ]]; then
  echo "FAIL: Gate C.9 CHANGELOG 治理检查未通过（exit ${RC}）。门禁 fail-closed：工具/校验失败不会被报告为通过。"
  exit 1
fi
exit 0
