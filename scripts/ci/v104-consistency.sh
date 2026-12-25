#!/usr/bin/env bash
# Run from itsm-backend. The ordinary unit suite may run without PostgreSQL.
set -euo pipefail
suite=TestV104_P0A_TerminalCommitDuringWorkflowStartGuard_RealPG
domains=(ticket service_request problem incident change release)
cases=(commit rollback start_first)

verify() {
  local log=$1 skips name domain scenario
  skips=$(grep -c -- '--- SKIP:' "$log" || true)
  if [[ "$skips" != 0 ]]; then
    echo "::error::V104 PostgreSQL skipped $skips tests"
    return 1
  fi
  for domain in "${domains[@]}"; do
    for scenario in "${cases[@]}"; do
      name="$suite/$domain/$scenario"
      if ! grep -Eq "^[[:space:]]*--- PASS: $name " "$log"; then
        echo "::error::Missing PostgreSQL result $name"
        return 1
      fi
    done
  done
  grep -q "^--- PASS: $suite " "$log" || { echo "::error::Missing suite result"; return 1; }
}

log=$(mktemp)
trap 'rm -f "$log"' EXIT
if [[ ${1:-} == --self-test ]]; then
  echo "--- PASS: $suite (1s)" > "$log"
  if verify "$log" >/dev/null; then exit 1; fi
  for domain in "${domains[@]}"; do
    for scenario in "${cases[@]}"; do
      if verify "$log" >/dev/null; then exit 1; fi
      echo "    --- PASS: $suite/$domain/$scenario (1s)" >> "$log"
    done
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
