#!/usr/bin/env bash
# Runs the M1 validation suite. Unit fixtures always run; the pinned-core
# integration matrix runs only when a Mihomo v1.19.34 binary is provided.
#
# Usage:
#   tools/m1/run.sh                      # fixture unit tests only
#   MIHOMO_BIN=/path/to/mihomo tools/m1/run.sh
set -euo pipefail
cd "$(dirname "$0")/../.." # repo root

if [[ "${1:-}" == "-h" || "${1:-}" == "--help" ]]; then
  sed -n '2,8p' "$0"
  exit 0
fi

# Fail fast on obvious binary mistakes before spending minutes in the matrix.
if [[ -n "${MIHOMO_BIN:-}" ]]; then
  [[ -x "$MIHOMO_BIN" ]] || { echo "MIHOMO_BIN is not executable: $MIHOMO_BIN" >&2; exit 2; }
  "$MIHOMO_BIN" -v | grep -E 'v1\.19\.34' >/dev/null \
    || { echo "MIHOMO_BIN must be Mihomo v1.19.34" >&2; exit 2; }
fi

gofmt -l tools/m1 | sed 's/^/not gofmt-formatted: /' | grep . && exit 1 || true
go vet ./tools/m1/...

go test ./tools/m1/fixture -count=1
if [[ -n "${MIHOMO_BIN:-}" ]]; then
  go test ./tools/m1 -count=1 -v
else
  echo "MIHOMO_BIN unset: skipped the pinned-core integration matrix" >&2
fi
