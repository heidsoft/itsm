#!/usr/bin/env bash
# Generate ent code into an isolated staging directory, then sync only the
# files whose content actually changed.
#
# Usage:
#   bash scripts/entgen.sh            # generate and sync into ent/
#   bash scripts/entgen.sh --check    # generate, compare, never write ent/
#
# A failed or interrupted generation leaves ent/ untouched: the previous
# workflow wrote hundreds of half-finished files into the tracked tree and
# produced unreviewable 854-file diffs.
set -euo pipefail

MODE=apply
case "${1:-}" in
  "" | --apply) MODE=apply ;;
  --check) MODE=check ;;
  -h | --help)
    sed -n '2,9p' "${BASH_SOURCE[0]}"
    exit 0
    ;;
  *)
    echo "entgen: unknown argument: $1" >&2
    exit 2
    ;;
esac

BACKEND_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
CACHE_DIR="${BACKEND_DIR}/.cache/entgen"
BIN_DIR="${CACHE_DIR}/bin"
STAGE_ROOT="${CACHE_DIR}/runs"
LOG_FILE="${CACHE_DIR}/last-run.log"
mkdir -p "${BIN_DIR}" "${STAGE_ROOT}"

# The generation itself is isolated in a per-run staging dir, but the diff +
# write-back phase must be serialized: two concurrent runs could otherwise
# interleave deletes and copies into ent/.
#
# The lock is a single file created with `set -o noclobber` (atomic on macOS,
# where flock is unavailable). It used to be a directory created with mkdir,
# but releasing it needed `rmdir`, and any environment that denies directory
# removal (sandboxed agents, some CI sandboxes) silently left the lock behind —
# every later run then spun for 300s and aborted. A file lock only needs
# `rm -f`, which is far more universally permitted. Stale locks are reclaimed
# by owner-PID liveness, plus a mtime grace period for the window between
# creating the file and writing the PID into it.
SYNC_LOCK_FILE="${CACHE_DIR}/.sync.lock.pid"
LOCK_HELD=0

acquire_sync_lock() {
  local deadline=$((SECONDS + 300))
  while true; do
    if ( set -o noclobber; printf '%s\n' "$$" > "${SYNC_LOCK_FILE}" ) 2>/dev/null; then
      LOCK_HELD=1
      return 0
    fi
    local owner=""
    owner="$(cat "${SYNC_LOCK_FILE}" 2>/dev/null || true)"
    if [ -n "${owner}" ] && ! kill -0 "${owner}" 2>/dev/null; then
      # 持有者进程已消失（崩溃 / 被 kill -9）：立即回收。
      rm -f "${SYNC_LOCK_FILE}" 2>/dev/null || true
      continue
    fi
    if [ -z "${owner}" ] && [ -n "$(find "${SYNC_LOCK_FILE}" -maxdepth 0 -mmin +1 2>/dev/null)" ]; then
      # 锁文件为空且已存在超过 1 分钟：创建者在写 PID 之前就死了。
      rm -f "${SYNC_LOCK_FILE}" 2>/dev/null || true
      continue
    fi
    if [ "${SECONDS}" -ge "${deadline}" ]; then
      echo "[entgen] another sync holds ${SYNC_LOCK_FILE}; aborting after 300s" >&2
      return 1
    fi
    sleep 1
  done
}

release_sync_lock() {
  if [ "${LOCK_HELD}" = "1" ]; then
    rm -f "${SYNC_LOCK_FILE}" 2>/dev/null || true
    LOCK_HELD=0
  fi
  return 0
}

on_signal() {
  release_sync_lock
  exit 130
}

trap release_sync_lock EXIT
trap on_signal INT TERM

# The generator is pinned by entgo.io/ent in go.mod. Rebuilding whenever that
# version changes prevents stale generated code after a dependency bump.
ENT_VERSION="$(awk '$1 == "entgo.io/ent" { print $2; exit }' "${BACKEND_DIR}/go.mod")"
if [ -z "${ENT_VERSION}" ]; then
  echo "entgen: cannot resolve entgo.io/ent version from go.mod" >&2
  exit 1
fi
ENTGEN_SRC_HASH="$(cksum < "${BACKEND_DIR}/cmd/entgen/main.go" | awk '{print $1}')"
ENTGEN_BIN="${BIN_DIR}/entgen-${ENT_VERSION}-${ENTGEN_SRC_HASH}"

if [ ! -x "${ENTGEN_BIN}" ]; then
  echo "[entgen] building generator pinned to ent ${ENT_VERSION}"
  (cd "${BACKEND_DIR}" && go build -tags entgen -o "${ENTGEN_BIN}" ./cmd/entgen)
fi

available_mb() {
  if command -v vm_stat >/dev/null 2>&1; then
    vm_stat | awk '/Pages free/{f=$3} /Pages inactive/{i=$3} END {printf "%.0f", (f+i)*4096/1048576}'
  else
    free -m | awk '/^Mem:/{printf "%.0f", $7}'
  fi
}

MIN_FREE_MB="${ENTGEN_MIN_FREE_MB:-6000}"
if [ "${ENTGEN_SKIP_MEM_CHECK:-0}" != "1" ]; then
  AVAILABLE_MB="$(available_mb)"
  if [ "${AVAILABLE_MB}" -lt "${MIN_FREE_MB}" ]; then
    echo "[entgen] abort: only ${AVAILABLE_MB} MB reclaimable memory, need ${MIN_FREE_MB} MB." >&2
    echo "[entgen] close Docker/IDE/browser, or set ENTGEN_MIN_FREE_MB to override." >&2
    exit 1
  fi
fi

# Each run gets its own staging directory. Nothing is ever bulk-deleted: the
# old runs stay in the gitignored cache until the user reclaims .cache, and
# parallel worktrees/sessions cannot clobber each other's staging output.
STAGE_DIR="$(mktemp -d "${STAGE_ROOT}/stage-XXXXXX")"

echo "[entgen] generating into ${STAGE_DIR}"
echo "[entgen] log: ${LOG_FILE}"
if ! (cd "${BACKEND_DIR}" && "${ENTGEN_BIN}" -target "${STAGE_DIR}") >"${LOG_FILE}" 2>&1; then
  echo "[entgen] generation failed; ent/ was not touched. Last log lines:" >&2
  tail -40 "${LOG_FILE}" >&2
  exit 1
fi

for required in client.go mutation.go migrate/schema.go; do
  if [ ! -f "${STAGE_DIR}/${required}" ]; then
    echo "[entgen] staged output is incomplete: missing ${required}" >&2
    exit 1
  fi
done

# Serialize the diff decision and write-back. The lock is acquired only after
# a complete staging tree exists, so failed generations never hold it.
acquire_sync_lock

python3 - "${BACKEND_DIR}" "${STAGE_DIR}" "${MODE}" <<'PY'
import hashlib
import os
import re
import shutil
import sys
from pathlib import Path

backend, stage, mode = Path(sys.argv[1]), Path(sys.argv[2]), sys.argv[3]
ent = backend / "ent"
header = b"// Code generated by ent, DO NOT EDIT."

def list_files(root):
    return {p.relative_to(root).as_posix(): p for p in root.rglob("*") if p.is_file()}

def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()

IMPORT_BLOCK = re.compile(rb"import \([^)]*\)", re.S)

def importless(path):
    """去掉 import 块后的内容：用来把「纯格式化漂移」与「真实生成漂移」区分开。"""
    return IMPORT_BLOCK.sub(b"import (IMPORTS)", path.read_bytes(), count=1)

staged = list_files(stage)
current = list_files(ent)

bad = sorted(rel for rel, p in staged.items() if not p.read_bytes().startswith(header))
if bad:
    print("[entgen] staged files without the ent generated header:", file=sys.stderr)
    for rel in bad:
        print("  " + rel, file=sys.stderr)
    sys.exit(1)

changes = []
for rel, src in sorted(staged.items()):
    dst = ent / rel
    if not dst.exists():
        changes.append(("A", rel))
        continue
    if digest(dst) == digest(src):
        continue
    # 只有 import 块不同 → 生成路径不同（stock entc 会跑 goimports 重排分组，
    # cmd/entgen 的暂存在模块外、留裸输出）。这不是 schema 变更，报出来时要
    # 说清楚，否则下一个人会以为生成物过期、白跑一次完整生成。
    if importless(dst) == importless(src):
        changes.append(("F", rel))
        continue
    changes.append(("M", rel))

for rel, dst in sorted(current.items()):
    if rel in staged or rel == "generate.go" or rel.startswith("schema/"):
        continue
    # Only generated leftovers are removable. Handwritten helpers (mixin/,
    # migrate/*_test.go, SQL migrations) do not carry the ent header.
    if dst.read_bytes().startswith(header):
        changes.append(("D", rel))

schema_count = len(list((backend / "ent" / "schema").glob("*.go")))
mutation = stage / "mutation.go"
mutation_lines = sum(1 for _ in mutation.open(encoding="utf-8"))

print(f"[entgen] schemas={schema_count} staged_files={len(staged)} mutation_lines={mutation_lines}")
for kind, rel in changes:
    print(f"  {kind} {rel}")
print(f"[entgen] {len(changes)} file(s) differ")

formatting_only = sum(1 for kind, _ in changes if kind == "F")
if formatting_only:
    print(
        f"[entgen] {formatting_only} of them differ ONLY in import grouping "
        "(F). That means they were produced by a different path — stock `entc` "
        "CLI, `go generate ./ent`, or IDE format-on-save — not by a schema change. "
        "Run `make entgen` to normalise; see docs/delivery/entc-codegen-runbook.md.",
        file=sys.stderr,
    )

budget = int(os.environ.get("ENTGEN_MUTATION_BUDGET", "250000"))
if mutation_lines > budget:
    print(
        f"[entgen] BUDGET TRIPWIRE: mutation.go {mutation_lines} lines > {budget}. "
        "Start the domain-split plan (option B) before the next schema batch.",
        file=sys.stderr,
    )

if mode == "check":
    sys.exit(1 if changes else 0)

for kind, rel in changes:
    dst = ent / rel
    if kind == "D":
        dst.unlink()
        continue
    # Atomic replace avoids a truncated tracked file if the process is killed
    # mid-copy; the lock above makes the temp name collision-free in practice.
    dst.parent.mkdir(parents=True, exist_ok=True)
    tmp = dst.with_name(f".{dst.name}.entgen-{os.getpid()}.tmp")
    try:
        shutil.copyfile(staged[rel], tmp)
        os.replace(tmp, dst)
    finally:
        if tmp.exists():
            tmp.unlink()
print("[entgen] synced into ent/")
PY

if [ "${MODE}" = "apply" ]; then
  # The fingerprint records the *inputs* (go directive, ent version/checksums,
  # generator source). Regenerating after an input change leaves it stale until
  # someone refreshes it; saying so here is cheaper than a red CI run later.
  if ! bash "${BACKEND_DIR}/scripts/codegen-fingerprint.sh" --check >/dev/null 2>&1; then
    echo "[entgen] note: codegen inputs changed since the committed fingerprint."
    echo "[entgen]       run 'make entgen-fingerprint' and commit codegen-fingerprint.json."
  fi
fi
