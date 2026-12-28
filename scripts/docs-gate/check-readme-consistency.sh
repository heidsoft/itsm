#!/usr/bin/env bash
#
# scripts/docs-gate/check-readme-consistency.sh
#
# Gate C.10 — README 双语事实一致性守卫（hard，fail-closed）。
#
# 为什么需要这条守卫（V16.1 专项 §8「文档防漂移」）：
#   README 是开源用户克隆后唯一的第一手说明，它一旦与代码真相源漂移，
#   用户按 README 操作必然踩空——而 README 的错误没有任何测试会替它报警。
#   V15.1 专项实测到两处真实漂移：徽章写 Go 1.26.12、技术栈表写 Go 1.25.13
#   （同文件自相矛盾），以及中英双语技术栈表同为过期值。
#
# 四类检查（全部对着代码真相源校验，不对着 README 自己校验）：
#   1. 技术版本一致性：README/英文 README 声明的 Go / Node / Next.js / React /
#      TypeScript / Ant Design 版本，必须与 go.mod / package.json 一致；
#   2. 图片引用有效性：README 引用的 docs/images/** 必须真实存在；
#   3. 中英关键能力一致性：双语「能力与成熟度」表的条目数必须一一对应；
#   4. 本地链接有效性：README 里的仓库内相对链接目标必须存在
#      （与 C.3 的重叠部分在此做**只针对 README** 的 hard 断言）。
#
# 设计约束（V16.1 §7/§8）：
#   - 低成本：纯 bash + grep/sed，无新框架、无新依赖、不联网；
#   - fail-closed：真相源读不到时判定 FAIL，不静默跳过；
#   - 零静默跳过：任一子检查无法执行都必须显式报错，不得「查不到就当通过」。
#
# 用法：
#   ./scripts/docs-gate/check-readme-consistency.sh [--strict]
#
# 退出码：0 = 全部通过；1 = 存在 FAIL。

set -uo pipefail

ROOT_DIR="${DOCS_GATE_ROOT:-$(cd "$(dirname "$0")/../.." && pwd)}"
cd "${ROOT_DIR}"

STRICT="${1:-}"
VIOLATIONS=0

echo "########################################"
echo "# Gate C.10 — README 双语事实一致性守卫"
echo "########################################"

fail() {
	echo "FAIL: $1"
	VIOLATIONS=$((VIOLATIONS + 1))
}

# ---------------------------------------------------------------------------
# 1. 技术版本一致性：README 声明值必须等于代码真相源
# ---------------------------------------------------------------------------

# 版本真相源：go.mod 的 go 指令；package.json 的各依赖版本。
GOMOD_VERSION=""
if [ -f "itsm-backend/go.mod" ]; then
	GOMOD_VERSION="$(awk '/^go /{print $2; exit}' itsm-backend/go.mod)"
fi
if [ -z "${GOMOD_VERSION}" ]; then
	fail "go.mod 版本真相源读取失败（itsm-backend/go.mod 缺失或无 go 指令）"
fi

# 从 package.json 取依赖版本（grep 精确匹配，避免 jq 依赖）。
# 依赖行的形态是 `"next": "^15.5.28"`，版本号在同一行，取引号里的值即可。
pkg_version() {
	local dep="$1"
	[ -f "itsm-frontend/package.json" ] || return 1
	grep -E "\"${dep}\"[[:space:]]*:" "itsm-frontend/package.json" \
		| head -1 \
		| sed -E 's/.*:[[:space:]]*"([^"]+)".*/\1/' \
		| sed -E 's/^[~^v=]+//'
}

NEXT_VERSION="$(pkg_version next || true)"
REACT_VERSION="$(pkg_version react || true)"
TS_VERSION="$(pkg_version typescript || true)"
ANTD_VERSION="$(pkg_version antd || true)"

for pair in "Next.js:${NEXT_VERSION}" "React:${REACT_VERSION}" "TypeScript:${TS_VERSION}" "Ant Design:${ANTD_VERSION}"; do
	name="${pair%%:*}"
	value="${pair##*:}"
	if [ -z "${value}" ]; then
		fail "${name} 版本真相源读取失败（itsm-frontend/package.json 缺失或无该依赖）"
	fi
done

# README 声明值必须与真相源一致。声明形式：README 里出现的 `Name X.Y.Z`。
# 策略：README 中的版本号允许是真相源的**前缀**（产品表述常用主版本，如
# "Next.js 15.5" 对应真相源 15.5.28），但不得出现真相源之外的版本号。
check_version_in_readme() {
	local file="$1"
	local label="$2"
	local actual="$3"
	local prefix="$4"
	[ -f "${file}" ] || { fail "${file} 不存在"; return; }
	if [ -z "${actual}" ]; then
		return
	fi
	# 抓取该技术名后紧跟的版本号。README 的产品表述常用主版本（"React 19"、
	# "TypeScript 6"），也可能是完整版本号（"Go 1.26.12"），两种都要认。
	local found
	found="$(grep -oE "${prefix}[ ]+[0-9]+(\.[0-9]+)*" "${file}" \
		| sed -E "s/.*[ ]+//" | sort -u)"
	if [ -z "${found}" ]; then
		fail "${file} 未声明 ${label} 版本（真相源 ${actual}）"
		return
	fi
	# 允许声明值是真相源的前缀（"15.5" ⊂ "15.5.28"）；"15.4" 与 "15.5.28" 不匹配。
	local bad=""
	local one
	while IFS= read -r one; do
		[ -n "${one}" ] || continue
		case "${actual}" in
			"${one}" | "${one}".*) ;;
			*) bad="${bad} ${one}" ;;
		esac
	done <<EOF
${found}
EOF
	if [ -n "${bad}" ]; then
		fail "${file} 的 ${label} 版本与真相源不一致：README=${bad//$'\n'/, } 真相源=${actual}"
	fi
}

for f in README.md README.en.md; do
	check_version_in_readme "${f}" "Go" "${GOMOD_VERSION}" "Go"
	check_version_in_readme "${f}" "Next.js" "${NEXT_VERSION}" "Next(\.js)?"
	check_version_in_readme "${f}" "React" "${REACT_VERSION}" "React"
	check_version_in_readme "${f}" "TypeScript" "${TS_VERSION}" "TypeScript"
	check_version_in_readme "${f}" "Ant Design" "${ANTD_VERSION}" "Ant Design"
done

# ---------------------------------------------------------------------------
# 2. 图片引用有效性：README 引用的 docs/images/** 必须存在
# ---------------------------------------------------------------------------

for f in README.md README.en.md; do
	[ -f "${f}" ] || { fail "${f} 不存在"; continue; }
	missing=""
	while IFS= read -r img; do
		[ -n "${img}" ] || continue
		[ -f "${img}" ] || missing="${missing} ${img}"
	done <<EOF
$(grep -ohE 'docs/images/[A-Za-z0-9._%/-]+\.(png|jpg|jpeg|gif|svg|webp)' "${f}" 2>/dev/null | sort -u)
EOF
	if [ -n "${missing}" ]; then
		fail "${f} 引用了不存在的图片：${missing}"
	fi
done

# ---------------------------------------------------------------------------
# 3. 中英关键能力一致性：双语能力表条目数必须一一对应
# ---------------------------------------------------------------------------

zh_rows="$(grep -cE '^\|.*\| (可用|预览) \|' README.md 2>/dev/null || echo 0)"
en_rows="$(grep -cE '^\|.*\| (Available|Preview) \|' README.en.md 2>/dev/null || echo 0)"
if [ "${zh_rows}" -eq 0 ] || [ "${en_rows}" -eq 0 ]; then
	fail "能力表条目读取失败（中文=${zh_rows} 英文=${en_rows}，两者不应为 0）"
elif [ "${zh_rows}" -ne "${en_rows}" ]; then
	fail "中英文能力表条目数不一致：中文=${zh_rows} 英文=${en_rows}"
fi

# ---------------------------------------------------------------------------
# 4. README 本地链接有效性（只针对 README，硬断言）
# ---------------------------------------------------------------------------

for f in README.md README.en.md; do
	[ -f "${f}" ] || { fail "${f} 不存在"; continue; }
	missing_links=""
	while IFS= read -r link; do
		[ -n "${link}" ] || continue
		case "${link}" in
			http://* | https://* | mailto:* | tel:* | '#'* | "www."*) continue ;;
		esac
		# 去掉锚点与行号片段。
		path="${link%%#*}"
		[ -n "${path}" ] || continue
		[ -e "${path}" ] || missing_links="${missing_links} ${link}"
	done <<EOF
$(grep -oE '\[[^]]+\]\([^)]+\)' "${f}" 2>/dev/null \
	| sed -E 's/^\[[^]]+\]\(//; s/\)$//' | sort -u)
EOF
	if [ -n "${missing_links}" ]; then
		fail "${f} 存在失效本地链接：${missing_links}"
	fi
done

echo ""
if [ "${VIOLATIONS}" -eq 0 ]; then
	echo "PASS: README 双语事实一致性检查通过（版本 / 图片 / 能力表 / 本地链接）"
	exit 0
fi

echo "FAIL: README 双语事实一致性检查发现 ${VIOLATIONS} 处问题"
if [ "${STRICT}" != "--strict" ]; then
	echo "提示：非 --strict 模式下本条仍按 hard 判定（README 漂移直接阻断）"
fi
exit 1
