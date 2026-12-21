#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")/../.."
# Share the checkout lock used by saas-ops and the standalone cron lab.
lock=$(python3 -B -c 'from ops.saas_ops import Ops; op=Ops(); op.initialize(); print(op.state / "operation.lock")')
exec 9>>"$lock"
flock -n 9 || { echo "Another job owns the checkout lock" >&2; exit 1; }
root=$PWD
lab=$root/tmp/cron-trio-lab/event-bench
mkdir -p "$lab/cache"
src=$(mktemp -d "$lab/source.XXXXXXXX")
trap 'find "$src" -delete' EXIT
mkdir "$src/bench"
cp cron-go-trio/go.{mod,sum} "$src/"
ln -sfn "$root/cron-go-trio/internal" "$src/internal"
cp benchmarks/domain-events/{main,recovery}.go "$src/bench/"
sed 's/^package domainevents$/package main/' cron-go-trio/internal/jobs/domainevents/registry.go > "$src/bench/registry.go"
cd "$src"
export GOPROXY=off GOSUMDB=off GOTOOLCHAIN=local CGO_ENABLED=0 GOTMPDIR="$lab/cache"
"${GO_BIN:-$root/tmp/cron-go-lab/go/bin/go}" build -mod=readonly -p 4 -o "$lab/bench" ./bench
