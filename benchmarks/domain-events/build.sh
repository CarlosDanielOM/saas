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
# Expose the private collection seam in the disposable module only.
mkdir "$src/internal"
for package in "$root"/cron-go-trio/internal/*; do
  if [[ ${package##*/} != domain ]]; then ln -s "$package" "$src/internal/"; fi
done
cp -R "$root/cron-go-trio/internal/domain" "$src/internal/"
cat > "$src/internal/domain/benchmark.go" <<'GO'
package domain
import (
  "context"
  "time"
  "go.mongodb.org/mongo-driver/v2/bson"
)
func (s *Store) BenchmarkQueues(deliveries, checkpoints collection) {
  s.deliveries, s.checkpoints = deliveries, checkpoints
}
func BenchmarkReadyFilter(d Definition,now time.Time) bson.M {return readyFilter(d,now)}
func (s *Store) BenchmarkAdvance(ctx context.Context,d Definition,last bson.ObjectID) error {
 return s.advance(ctx,bson.M{"consumer":d.ID,"topic":d.Topic},last)
}
func (s *Store) BenchmarkMatches(ctx context.Context, d Definition, ids bson.M) ([]bson.ObjectID,error) {
  refs,err:=s.ids(ctx,d.admission(ids))
  matches:=make([]bson.ObjectID,len(refs))
  for i,r:=range refs {matches[i]=r.ID}
  return matches,err
}
func BenchmarkInitial(d Definition,e Event,now time.Time) bson.M {
  if status,reason:=d.policy(e,now);status!=""{panic(reason)}
  return initial(d.ID,e,now)
}
func (s *Store) BenchmarkProcess(ctx context.Context,d Definition,r Runtime,e Event)(string,error){
  return s.process(ctx,d,r,e)
}
GO
cp benchmarks/domain-events/{main,recovery,valkey,native,mongo,outage,hybrid,failover,split}.go "$src/bench/"
sed 's/^package domainevents$/package main/' cron-go-trio/internal/jobs/domainevents/registry.go > "$src/bench/registry.go"
cd "$src"
export GOPROXY=off GOSUMDB=off GOTOOLCHAIN=local CGO_ENABLED=0 GOTMPDIR="$lab/cache"
"${GO_BIN:-$root/tmp/cron-go-lab/go/bin/go}" build -mod=readonly -p 4 -o "$lab/bench" ./bench
