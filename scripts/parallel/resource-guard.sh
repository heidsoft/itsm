#!/usr/bin/env bash
# resource-guard.sh — 重型构建/测试前的资源门卫（K1.4 P0-C）
#
# 用法：
#   resource-guard.sh check [--swap-limit 30] [--mem-limit 1024]   # 不达标退出 1
#   resource-guard.sh wait  [--timeout 300]                        # 轮询直到达标或超时
#
# 判据沿用本机实测基线（见用户记忆 2026-12-24）：
#   swap 使用率 > 30% 且物理空闲 < 1GB ⇒ 换页抖动，编译/测试必卡且持续到排空。
# 本脚本只读系统状态，不做任何清理——禁止在其他会话编译期间清共享缓存。
set -euo pipefail

SWAP_LIMIT=30     # percent
MEM_LIMIT=1024    # MB free
ACTION=check
TIMEOUT=300

while [[ $# -gt 0 ]]; do
  case "$1" in
    check|wait) ACTION="$1"; shift ;;
    --swap-limit) SWAP_LIMIT="$2"; shift 2 ;;
    --mem-limit) MEM_LIMIT="$2"; shift 2 ;;
    --timeout) TIMEOUT="$2"; shift 2 ;;
    *) echo "未知参数 $1" >&2; exit 2 ;;
  esac
done

snapshot() {
  local swap_total swap_used free_mb
  swap_total=$(sysctl -n vm.swapusage | awk '{print int($3)}')          # "total = X MB"
  swap_used=$(sysctl -n vm.swapusage | awk '{print int($6)}')           # "used = Y MB"
  free_mb=$(vm_stat | awk '/Pages free/ {f=$NF} /page size/ {s=$NF} END {printf "%d", f*s/1048576}')
  local pct=$(( swap_total > 0 ? swap_used * 100 / swap_total : 0 ))
  echo "$pct $free_mb"
}

pressured() {
  read -r pct free <<< "$(snapshot)"
  if (( pct > SWAP_LIMIT )) || (( free < MEM_LIMIT )); then
    echo "⚠️  资源压力：swap ${pct}%（阈值 ${SWAP_LIMIT}%），物理空闲 ${free}MB（阈值 ${MEM_LIMIT}MB）" >&2
    return 0
  fi
  echo "✅ swap ${pct}% / 空闲 ${free}MB —— 可承载编译/测试" >&2
  return 1
}

case "$ACTION" in
  check)
    if pressured; then
      echo "[resource-guard] 建议：① 串行化构建（GOFLAGS=-p=1）；② 等待其他会话编译收敛；③ 不清共享缓存。" >&2
      exit 1
    fi
    ;;
  wait)
    deadline=$(( $(date +%s) + TIMEOUT ))
    while pressured; do
      if (( $(date +%s) > deadline )); then
        echo "[resource-guard] 等待超时（${TIMEOUT}s），仍处于压力状态。" >&2
        exit 1
      fi
      sleep 15
    done
    ;;
esac
