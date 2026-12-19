#!/usr/bin/env bash
# Print the public notes for a tag. Older tags use their full changelog section.
# 根目录 CHANGELOG.md 仅保留最近 5 个正式版本；更早版本回退到
# docs/changelog/archive/<version>.md（迁移后仍可对旧 tag 重跑发布说明提取）。
set -euo pipefail

version="${1:?Usage: release-notes.sh <tag> [changelog]}"
changelog="${2:-CHANGELOG.md}"
version_no_v="${version#v}"

extract_from() {
  local file="$1"
  # LC_ALL=C：BSD awk（macOS）在 UTF-8 locale 下用排序权重（collation weight）比较
  # 字符串，「### 发布说明」与「### 逐项改动」会被判为相等——中文标题的小节边界识别
  # 因此失效，内部逐项改动会泄漏进对外 Release 正文（2026-12-08 实测复现）。
  # 强制 C locale 后 `==` 退化为逐字节比较，判等才可靠。
  LC_ALL=C awk -v heading="## [${version_no_v}]" '
    /^## / {
      if (found) exit
      if ($0 == heading || index($0, heading " ") == 1) found = 1
      next
    }
    !found { next }
    $0 == "### 发布说明" { has_public = in_public = 1; next }
    /^### / { in_public = 0 }
    {
      full = full $0 ORS
      if (in_public) public = public $0 ORS
    }
    END {
      if (!found) exit 1
      notes = has_public ? public : full
      sub(/^[[:space:]]+/, "", notes)
      sub(/[[:space:]]+$/, "", notes)
      if (!has_public) {
        sub(/(^|\n)---$/, "", notes)
        sub(/[[:space:]]+$/, "", notes)
      }
      if (notes == "") exit 1
      print notes
    }
  ' "$file"
}

notes=""
# 用 -e 而非 -f：测试与调用方会传 /dev/stdin（管道），管道不是普通文件但可读。
if [[ -e "${changelog}" ]]; then
  if notes="$(extract_from "${changelog}" 2>/dev/null)" && [[ -n "${notes}" ]]; then
    printf '%s\n' "${notes}"
    exit 0
  fi
fi

archive="docs/changelog/archive/${version_no_v}.md"
if [[ -f "${archive}" ]]; then
  if notes="$(extract_from "${archive}" 2>/dev/null)" && [[ -n "${notes}" ]]; then
    printf '%s\n' "${notes}"
    exit 0
  fi
fi

printf '找不到 %s 的有效发布说明，请检查 %s 或 %s。\n' "${version}" "${changelog}" "${archive}" >&2
exit 1
