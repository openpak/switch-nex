#!/usr/bin/env bash
# Exercise the real connectivity service without changing the production module.
set -euo pipefail
cd "$(dirname "$0")/.."
export GOWORK=off
service=$(realpath "${1:-../../../core/infra/connectivity}")
work=$(mktemp -d "${TMPDIR:?set TMPDIR to a scratch directory}/pair-relay.XXXXXXXX")
trap 'rm -rf "$work"' EXIT
cp go.mod go.sum "$work/"
go mod edit -modfile="$work/go.mod" -require=github.com/openpak/connectivity@v0.0.0 -replace="github.com/openpak/connectivity=$service"
python3 - > "$work/overlay.json" <<'PY'
import json
from pathlib import Path
base = Path.cwd() / "protocols"
print(json.dumps({"Replace": {str(base / "actual_service_test.go"): str(base / "testdata/actual_service_test.go")}}))
PY
args=()
if [[ ${NEX_NETNS_LAB:-} == 1 ]]; then
    args+=(-exec "$PWD/tools/netns-relay.sh")
fi
go test "${args[@]}" -count=1 -modfile="$work/go.mod" -overlay="$work/overlay.json" ./protocols -run '^TestActual(ServiceRelay|HarborAdmission)$' -v
