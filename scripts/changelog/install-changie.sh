#!/usr/bin/env bash
# 安装固定版本的 Changie（默认 v1.27.0），并校验官方 sha256。
#
# 用法：
#   bash scripts/changelog/install-changie.sh [install-dir]
#
# 环境变量：
#   CHANGIE_INSTALL_DIR  安装目录（默认：${TMPDIR:-/tmp}/itsm-changie-v1.27.0）
#   CHANGIE_VERSION      覆盖版本（仅用于升级时同步更新 checksums 文件）
#
# 退出码：0 = 已安装且校验通过；非 0 = 下载/校验/解压失败（fail-closed）。
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "$0")/../.." && pwd)"
VERSION_FILE="${ROOT_DIR}/scripts/changelog/changie-version.txt"
CHECKSUMS_FILE="${ROOT_DIR}/scripts/changelog/changie-checksums.txt"

if [[ ! -f "${VERSION_FILE}" || ! -f "${CHECKSUMS_FILE}" ]]; then
  echo "FAIL: 缺少 Changie 版本或校验文件（scripts/changelog/changie-version.txt / changie-checksums.txt）" >&2
  exit 1
fi

VERSION="${CHANGIE_VERSION:-$(tr -d '[:space:]' < "${VERSION_FILE}")}"
VERSION_NO_V="${VERSION#v}"
INSTALL_DIR="${1:-${CHANGIE_INSTALL_DIR:-${TMPDIR:-/tmp}/itsm-changie-${VERSION}}}"
BIN_PATH="${INSTALL_DIR}/changie"

OS="$(uname -s | tr '[:upper:]' '[:lower:]')"
case "${OS}" in
  darwin) OS="darwin" ;;
  linux)  OS="linux" ;;
  *)
    echo "FAIL: 不支持的平台 ${OS}（仅支持 darwin/linux）" >&2
    exit 1
    ;;
esac

ARCH_RAW="$(uname -m)"
case "${ARCH_RAW}" in
  x86_64|amd64) ARCH="amd64" ;;
  arm64|aarch64) ARCH="arm64" ;;
  *)
    echo "FAIL: 不支持的架构 ${ARCH_RAW}（仅支持 amd64/arm64）" >&2
    exit 1
    ;;
esac

ASSET="changie_${VERSION_NO_V}_${OS}_${ARCH}.tar.gz"
EXPECTED="$(awk -v a="${ASSET}" '$2 == a { print $1 }' "${CHECKSUMS_FILE}")"
if [[ -z "${EXPECTED}" ]]; then
  echo "FAIL: 校验文件中没有 ${ASSET} 的记录" >&2
  exit 1
fi

sha256_of() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  else
    shasum -a 256 "$1" | awk '{print $1}'
  fi
}

if [[ -x "${BIN_PATH}" ]] && "${BIN_PATH}" --version 2>/dev/null | grep -q "v${VERSION_NO_V}"; then
  echo "${BIN_PATH}"
  exit 0
fi

TMP_DIR="$(mktemp -d)"
trap 'rm -rf "${TMP_DIR}"' EXIT
TARBALL="${TMP_DIR}/${ASSET}"
URL="https://github.com/miniscruff/changie/releases/download/${VERSION}/${ASSET}"

echo "Downloading ${URL}" >&2
if ! curl -fsSL --retry 3 --retry-delay 1 -o "${TARBALL}" "${URL}"; then
  echo "FAIL: 下载 ${ASSET} 失败" >&2
  exit 1
fi

ACTUAL="$(sha256_of "${TARBALL}")"
if [[ "${ACTUAL}" != "${EXPECTED}" ]]; then
  echo "FAIL: ${ASSET} sha256 校验失败（期望 ${EXPECTED}，实际 ${ACTUAL}）" >&2
  exit 1
fi

mkdir -p "${INSTALL_DIR}"
tar -xzf "${TARBALL}" -C "${TMP_DIR}"
if [[ ! -f "${TMP_DIR}/changie" ]]; then
  echo "FAIL: 压缩包内未找到 changie 可执行文件" >&2
  exit 1
fi
BIN_EXPECTED="$(sha256_of "${TMP_DIR}/changie")"
install -m 0755 "${TMP_DIR}/changie" "${BIN_PATH}"

ACTUAL="$(sha256_of "${BIN_PATH}")"
if [[ "${ACTUAL}" != "${BIN_EXPECTED}" ]]; then
  echo "FAIL: 安装后的 changie sha256 与解压产物不一致" >&2
  exit 1
fi
if ! "${BIN_PATH}" --version 2>/dev/null | grep -q "v${VERSION_NO_V}"; then
  echo "FAIL: 安装后的 changie 版本不是 ${VERSION}" >&2
  exit 1
fi
echo "${BIN_PATH}"
