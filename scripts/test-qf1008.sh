#!/usr/bin/env bash
set -euo pipefail

linter=${GOLANGCI_LINT:-golangci-lint}
version=$($linter version)
case "$version" in
  *"version 2.15.0 "*) ;;
  *) printf 'expected golangci-lint v2.15.0, got: %s\n' "$version" >&2; exit 1 ;;
esac

if output=$(cd docs/evidence/fixtures/qf1008/red && "$linter" run -E staticcheck ./... 2>&1); then
  printf 'red fixture unexpectedly passed\n%s\n' "$output" >&2
  exit 1
fi
printf '%s\n' "$output"
grep -q 'QF1008: could remove embedded field "Embedded" from selector' <<<"$output"

green=$(cd docs/evidence/fixtures/qf1008/green && "$linter" run -E staticcheck ./... 2>&1)
printf '%s\n' "$green"
grep -q '0 issues' <<<"$green"
