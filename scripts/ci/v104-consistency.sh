#!/usr/bin/env bash
# Run from itsm-backend. The ordinary unit suite may run without PostgreSQL.
set -euo pipefail
suite=TestV104_P0A_TerminalCommitDuringWorkflowStartGuard_RealPG
domains=(ticket service_request problem incident change release)
required=(ticket/terminate_first ticket/complete_first)
for domain in "${domains[@]}"; do
  for scenario in commit rollback start_first; do
    required+=("$domain/$scenario")
  done
done

verify() {
  local log=$1 skips name
  skips=$(grep -c -- '--- SKIP:' "$log" || true)
  if [[ "$skips" != 0 ]]; then
    echo "::error::V104 PostgreSQL skipped $skips tests"
    return 1
  fi
  for name in "${required[@]}"; do
    if ! grep -Eq "^[[:space:]]*--- PASS: $suite/$name " "$log"; then
      echo "::error::Missing PostgreSQL result $suite/$name"
      return 1
    fi
  done
  grep -q "^--- PASS: $suite " "$log" || { echo "::error::Missing suite result"; return 1; }
}

log=$(mktemp)
trap 'rm -f "$log"' EXIT
if [[ ${1:-} == --self-test ]]; then
  echo "--- PASS: $suite (1s)" > "$log"
  if verify "$log" >/dev/null; then exit 1; fi
  for name in "${required[@]}"; do
    if verify "$log" >/dev/null; then exit 1; fi
    echo "    --- PASS: $suite/$name (1s)" >> "$log"
  done
  verify "$log"
  echo "--- SKIP: $suite/extra (0s)" >> "$log"
  if verify "$log" >/dev/null; then exit 1; fi
  exit 0
fi
if [[ -z ${ITSM_V104_CONSISTENCY_DSN:-} ]]; then
  echo "::error::Missing ITSM_V104_CONSISTENCY_DSN"
  exit 1
fi
go test ./integration -count=1 -v -run "^${suite}$" 2>&1 | tee "$log"
verify "$log"
