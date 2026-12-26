#!/usr/bin/env bash
# Run from itsm-backend. Optional local integration tests become mandatory here.
set -euo pipefail
suite=TestReleaseLifecyclePostgres
required=(A B C D E F G H I J K L_reject L_rollback L_complete CAS)
log=$(mktemp)
trap 'rm -f "$log"' EXIT
verify() {
  local skips item
  skips=$(grep -c -- '--- SKIP:' "$log" || true)
  if [[ "$skips" != 0 ]]; then
    echo "::error::Release lifecycle skipped $skips tests"
    return 1
  fi
  for item in "${required[@]}"; do
    if ! grep -Eq "^[[:space:]]*--- PASS: $suite/$item " "$log"; then
      echo "::error::Missing result $suite/$item"
      return 1
    fi
  done
  grep -q "^--- PASS: $suite " "$log" || { echo "::error::Missing suite result"; return 1; }
}
if [[ ${1:-} == --self-test ]]; then
  echo "--- PASS: $suite (1s)" > "$log"
  for item in "${required[@]}"; do
    if verify >/dev/null; then exit 1; fi
    echo "    --- PASS: $suite/$item (1s)" >> "$log"
  done
  verify
  echo "--- SKIP: $suite/extra (0s)" >> "$log"
  if verify >/dev/null; then exit 1; fi
  exit 0
fi
if [[ -z ${ITSM_RELEASE_LIFECYCLE_DSN:-} ]]; then
  echo "::error::Missing ITSM_RELEASE_LIFECYCLE_DSN"
  exit 1
fi
go test ./internal/services -count=1 -v -run "^${suite}$" 2>&1 | tee "$log"
verify
