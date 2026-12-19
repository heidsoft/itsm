#!/usr/bin/env bash
#
# scripts/static-gates/check-repo-go-quality.sh
#
# Repo-level Go quality gate (QA-0363). Replaces the `cd itsm-backend && gofumpt`
# subtree check that left itsm-agent/ and scripts/*.go outside every Lint gate.
#
# What it does:
#   1. Auto-discovers every supported Go module (any directory containing a
#      go.mod, excluding .git / node_modules / .worktrees and third-party vendor
#      trees identified by vendor/modules.txt). Zero modules = FAIL (discovery
#      must never silently pass on an empty set).
#   2. Format: pinned gofumpt across ALL modules plus loose .go files that live
#      outside any module (e.g. scripts/verify-acl-coverage.go). Fail-closed:
#      a missing or crashing gofumpt is an error, never a silent pass.
#   3. Static analysis: `go vet ./...` per module (skipped in --format-only;
#      backend staticcheck stays in the CI Lint job, agent vet in extensions-ci).
#   4. Build: `go build ./...` per module (skipped in --format-only).
#   5. Optional: --with-ent runs the Ent generated-code drift check;
#      --with-swagger regenerates OpenAPI into a temp dir and diffs against the
#      committed docs (never dirties the tree).
#
# Exit-code contract (anti-false-green):
#   - `set -euo pipefail`; every component's non-zero status is captured into
#     FAIL and printed in the summary; the script exits 1 if anything failed.
#   - Components not requested print an explicit `SKIP[explicit]` line and are
#     reported as SKIPPED in the summary — never as PASS.
#   - No `|| true` on any check, no continue-on-error, no pipeline masking.
#   - Bash 3.2 compatible (macOS stock bash): no mapfile, no assoc arrays.
#
# Usage:
#   bash scripts/static-gates/check-repo-go-quality.sh [--format-only] [--with-ent] [--with-swagger]
#
# Environment:
#   GOFUMPT_BIN   Explicit gofumpt binary (used by guard tests to inject a
#                 missing tool and prove fail-closed behavior).

set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "${ROOT_DIR}"

FORMAT_ONLY=0
WITH_ENT=0
WITH_SWAGGER=0
for arg in "$@"; do
  case "${arg}" in
    --format-only) FORMAT_ONLY=1 ;;
    --with-ent) WITH_ENT=1 ;;
    --with-swagger) WITH_SWAGGER=1 ;;
    -h|--help)
      sed -n '2,36p' "${BASH_SOURCE[0]}"
      exit 0
      ;;
    *)
      echo "ERROR: unknown argument: ${arg}" >&2
      exit 2
      ;;
  esac
done

FAIL=0
FAILED_COMPONENTS=""

note_fail() {
  FAIL=1
  FAILED_COMPONENTS="${FAILED_COMPONENTS} ${1}"
  echo "FAIL: ${1}"
}

# ---------------------------------------------------------------------------
# 1. Discover supported Go modules (fail-closed on empty discovery)
# ---------------------------------------------------------------------------
# Third-party vendor trees (classic Go vendor layout marked by
# vendor/modules.txt) are excluded from discovery and from format targets.
# Project-local packages that happen to sit in a directory named vendor
# (ent codegen output) are NOT third-party and stay in scope.
MODULES=""
MODULE_COUNT=0
while IFS= read -r gomod; do
  [ -n "${gomod}" ] || continue
  moddir="$(dirname "${gomod}")"
  MODULES="${MODULES}${moddir}"$'\n'
  MODULE_COUNT=$((MODULE_COUNT + 1))
done < <(find . -name go.mod -type f \
           ! -path './.git/*' ! -path '*/node_modules/*' ! -path './.worktrees/*' \
           | sort)

THIRD_PARTY_VENDOR=""
THIRD_PARTY_COUNT=0
while IFS= read -r vmod; do
  [ -n "${vmod}" ] || continue
  vdir="$(dirname "$(dirname "${vmod}")")"
  THIRD_PARTY_VENDOR="${THIRD_PARTY_VENDOR}${vdir}"$'\n'
  THIRD_PARTY_COUNT=$((THIRD_PARTY_COUNT + 1))
done < <(find . -name modules.txt -path '*/vendor/modules.txt' -type f \
           ! -path './.git/*' ! -path '*/node_modules/*' 2>/dev/null)

is_third_party_vendor() {
  # $1 = directory path
  [ "${THIRD_PARTY_COUNT}" -gt 0 ] || return 1
  local line
  while IFS= read -r line; do
    [ -n "${line}" ] || continue
    case "$1" in
      "${line}"|"${line}"/*) return 0 ;;
    esac
  done <<< "${THIRD_PARTY_VENDOR}"
  return 1
}

if [ "${MODULE_COUNT}" -eq 0 ]; then
  echo "::error::repo-go-gate: no go.mod discovered — refusing to pass vacuously"
  exit 1
fi

echo "[repo-go-gate] modules discovered (${MODULE_COUNT}):"
while IFS= read -r m; do
  if [ -n "${m}" ]; then echo "  - ${m}"; fi
done <<< "${MODULES}"
if [ "${THIRD_PARTY_COUNT}" -gt 0 ]; then
  echo "[repo-go-gate] third-party vendor dirs excluded (${THIRD_PARTY_COUNT}):"
  while IFS= read -r v; do
    if [ -n "${v}" ]; then echo "  - ${v}"; fi
  done <<< "${THIRD_PARTY_VENDOR}"
fi

# ---------------------------------------------------------------------------
# 2. Resolve pinned gofumpt (fail-closed)
# ---------------------------------------------------------------------------
if [ -n "${GOFUMPT_BIN:-}" ]; then
  GOFUMPT="${GOFUMPT_BIN}"
else
  GOPATH_BIN="$(go env GOPATH 2>/dev/null)/bin"
  if [ -x "${GOPATH_BIN}/gofumpt" ]; then
    GOFUMPT="${GOPATH_BIN}/gofumpt"
  else
    echo "[repo-go-gate] installing pinned gofumpt v0.7.0 ..."
    go install mvdan.cc/gofumpt@v0.7.0
    GOFUMPT="$(go env GOPATH)/bin/gofumpt"
  fi
fi
if [ ! -x "${GOFUMPT}" ]; then
  echo "::error::repo-go-gate: gofumpt unavailable at ${GOFUMPT} — failing closed"
  exit 1
fi
echo "[repo-go-gate] gofumpt: $("${GOFUMPT}" --version 2>&1 | head -1)"

# ---------------------------------------------------------------------------
# 3. Format check: every module + loose .go files outside any module
# ---------------------------------------------------------------------------
# Loose = a .go file whose directory tree up to the repo root contains no
# go.mod. Module-owned files are covered by the per-module gofumpt run.
LOOSE_FILES=""
LOOSE_COUNT=0
while IFS= read -r gofile; do
  [ -n "${gofile}" ] || continue
  case "${gofile}" in
    ./.git/*|*/node_modules/*|./.worktrees/*) continue ;;
  esac
  owner=""
  dir="$(dirname "${gofile}")"
  while [ "${dir}" != "." ] && [ "${dir}" != "/" ] && [ "${dir}" != "" ]; do
    if [ -f "${dir}/go.mod" ]; then
      owner="${dir}"
      break
    fi
    dir="$(dirname "${dir}")"
  done
  if [ -z "${owner}" ]; then
    if is_third_party_vendor "$(dirname "${gofile}")"; then
      continue
    fi
    LOOSE_FILES="${LOOSE_FILES}${gofile}"$'\n'
    LOOSE_COUNT=$((LOOSE_COUNT + 1))
  fi
done < <(find . -name '*.go' -type f \
           ! -path './.git/*' ! -path '*/node_modules/*' ! -path './.worktrees/*')

echo "[repo-go-gate] format: checking ${MODULE_COUNT} module(s) + ${LOOSE_COUNT} loose .go file(s)"

FORMAT_DRIFT=""
FORMAT_DRIFT_COUNT=0
add_drift() {
  FORMAT_DRIFT="${FORMAT_DRIFT}  ${1}"$'\n'
  FORMAT_DRIFT_COUNT=$((FORMAT_DRIFT_COUNT + 1))
}

# Per-module gofumpt. `gofumpt -l` exits 0 whether or not it lists files, so a
# non-zero status here means the tool itself crashed — fail closed on it.
while IFS= read -r m; do
  [ -n "${m}" ] || continue
  if ! out="$("${GOFUMPT}" -l "${m}")"; then
    note_fail "format(tool-crash:${m})"
    continue
  fi
  if [ -n "${out}" ]; then
    while IFS= read -r line; do
      if [ -n "${line}" ]; then add_drift "${line}"; fi
    done <<< "${out}"
  fi
done <<< "${MODULES}"

while IFS= read -r f; do
  [ -n "${f}" ] || continue
  if ! out="$("${GOFUMPT}" -l "${f}")"; then
    note_fail "format(tool-crash:${f})"
    continue
  fi
  if [ -n "${out}" ]; then
    add_drift "${out}"
  fi
done <<< "${LOOSE_FILES}"

if [ "${FORMAT_DRIFT_COUNT}" -gt 0 ]; then
  echo "::error::repo-go-gate: gofumpt drift in ${FORMAT_DRIFT_COUNT} file(s)"
  printf '%s' "${FORMAT_DRIFT}"
  note_fail "format(gofumpt:${FORMAT_DRIFT_COUNT}_files)"
fi

# ---------------------------------------------------------------------------
# 4/5. vet + build per module (skipped in --format-only, reported as SKIPPED)
# ---------------------------------------------------------------------------
if [ "${FORMAT_ONLY}" -eq 1 ]; then
  echo "SKIP[explicit]: vet/build not requested (--format-only mode)"
else
  while IFS= read -r m; do
    [ -n "${m}" ] || continue
    if (cd "${m}" && go vet ./...); then
      echo "PASS: vet ${m}"
    else
      note_fail "vet(${m})"
    fi
    if (cd "${m}" && go build ./...); then
      echo "PASS: build ${m}"
    else
      note_fail "build(${m})"
    fi
  done <<< "${MODULES}"
fi

# ---------------------------------------------------------------------------
# 6. Ent generated-code drift (opt-in)
# ---------------------------------------------------------------------------
if [ "${WITH_ENT}" -eq 1 ]; then
  if [ -f itsm-backend/scripts/entgen.sh ]; then
    if bash itsm-backend/scripts/entgen.sh --check; then
      echo "PASS: ent generated code drift"
    else
      note_fail "ent-drift"
    fi
  else
    echo "SKIP[explicit]: itsm-backend/scripts/entgen.sh not present in this tree"
  fi
else
  echo "SKIP[explicit]: Ent drift check not requested (run with --with-ent)"
fi

# ---------------------------------------------------------------------------
# 7. Swagger freshness (opt-in, temp-dir regen — never dirties the tree)
# ---------------------------------------------------------------------------
if [ "${WITH_SWAGGER}" -eq 1 ]; then
  if [ -f itsm-backend/main.go ] && [ -f itsm-backend/docs/swagger.json ]; then
    SWAG_TMP="$(mktemp -d)"
    trap "rm -rf '${SWAG_TMP}'" EXIT
    if (cd itsm-backend && go run github.com/swaggo/swag/cmd/swag init \
          -d . -g main.go -o "${SWAG_TMP}" --parseDependency --parseInternal); then
      SWAG_DRIFT=0
      for f in docs.go swagger.json swagger.yaml; do
        if ! diff -q "itsm-backend/docs/${f}" "${SWAG_TMP}/${f}" >/dev/null 2>&1; then
          echo "SWAGGER DRIFT: itsm-backend/docs/${f}"
          # Display-only diff (the pass/fail decision is diff -q above);
          # `|| :` keeps pipefail from killing the summary mid-run.
          diff -u "itsm-backend/docs/${f}" "${SWAG_TMP}/${f}" | sed -n '1,40p' || :
          SWAG_DRIFT=1
        fi
      done
      if [ "${SWAG_DRIFT}" -eq 0 ]; then
        echo "PASS: swagger docs fresh"
      else
        note_fail "swagger-freshness"
      fi
    else
      note_fail "swagger(regen failed)"
    fi
  else
    echo "SKIP[explicit]: backend docs not present in this tree"
  fi
else
  echo "SKIP[explicit]: Swagger freshness not requested (run with --with-swagger)"
fi

# ---------------------------------------------------------------------------
# Summary
# ---------------------------------------------------------------------------
echo "----------------------------------------"
if [ "${FAIL}" -eq 0 ]; then
  VETBUILD_STATUS="PASS"
  if [ "${FORMAT_ONLY}" -eq 1 ]; then VETBUILD_STATUS="SKIPPED"; fi
  ENT_STATUS="SKIPPED"
  if [ "${WITH_ENT}" -eq 1 ]; then ENT_STATUS="PASS"; fi
  SWAG_STATUS="SKIPPED"
  if [ "${WITH_SWAGGER}" -eq 1 ]; then SWAG_STATUS="PASS"; fi
  echo "repo-go-gate: PASS modules=${MODULE_COUNT} format=PASS vet_build=${VETBUILD_STATUS} ent=${ENT_STATUS} swagger=${SWAG_STATUS}"
  exit 0
fi
echo "repo-go-gate: FAIL — failed components:${FAILED_COMPONENTS}"
exit 1
