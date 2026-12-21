#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")/../.."
# Share the checkout lock used by saas-ops and the standalone cron lab.
lock=$(python3 -B -c 'from ops.saas_ops import Ops; op=Ops(); op.initialize(); print(op.state / "operation.lock")')
exec 9>>"$lock"
flock -n 9 || { echo "Another job owns the checkout lock" >&2; exit 1; }
lab=$PWD/tmp/cron-trio-lab/event-bench
name="domain-synthetic-$(cat /proc/sys/kernel/random/uuid)"
image=mongo:8.2.6
test -x "$lab/bench"
limit=${BENCH_SECONDS:-600}
[[ $limit =~ ^[1-9][0-9]{0,2}$ && $limit -le 600 ]] || exit 2
if [[ ${1:-} == recovery ]]; then
 [[ $# == 1 && $limit -gt 60 ]] || { echo "Recovery needs more than 60 seconds" >&2; exit 2; }
else
 for arg in "$@"; do [[ $arg =~ ^[1-9][0-9]*000$ ]] || exit 2; done
fi
test "$#" -gt 0 || set -- 1000 10000 50000 100000 250000 500000 750000 1000000
function guard_host {
  awk '{exit ($1>16)}' /proc/loadavg &&
  awk '/MemAvailable:/{exit ($2<3145728)}' /proc/meminfo &&
  test "$(df --output=avail -k . | tail -1)" -gt 15728640 &&
  docker logs --since 15s dima-cron 2>&1 | awk '/Cron worker process exited/ {failed=1} END{exit failed+0}'
}
guard_host
awk '{exit ($1>8)}' /proc/loadavg
awk '/MemAvailable:/{exit ($2<9437184)}' /proc/meminfo
docker image inspect "$image" --format '{{.Id}}' >&2
function cleanup {
  if [[ -n ${watcher:-} ]]; then kill -TERM "$watcher" 2>/dev/null || true; wait "$watcher" || true; fi
  docker stop -t 5 "$name" >/dev/null 2>&1 || true
}
trap cleanup EXIT
trap 'exit 130' INT TERM
docker run --name "$name" --rm --pull=never --network none --cpus=4 --memory 6g --memory-swap 6g --pids-limit 256 \
 --user "$(id -u):$(id -g)" --cap-drop ALL --security-opt=no-new-privileges \
 -v "$lab/bench:/bench:ro" -e SYNTHETIC_ISOLATED=yes -e GOMAXPROCS=4 -e BENCH_SECONDS="$limit" \
 --entrypoint bash "$image" -ec '
 mkdir /tmp/db
 mongod --dbpath /tmp/db --bind_ip 127.0.0.1 --wiredTigerCacheSizeGB 2 --logpath /tmp/mongo.log --fork >&2 || { tail -30 /tmp/mongo.log >&2; exit 1; }
 if [[ "$1" == recovery ]]; then
   function recovery {
     if /bench crash; then exit 1; else rc=$?; fi
     [[ $rc == 82 ]] || exit "$rc"
     exec /bench resume
   }
   export -f recovery
   exec timeout -k 1 "$BENCH_SECONDS" bash -ec recovery
 fi
 exec timeout -k 1 "$BENCH_SECONDS" /bench "$@"
 ' bash "$@" &
job=$!
(
 exec 9>&-
 while sleep 5; do
  if ! guard_host; then
   echo 'Stopping isolated benchmark due to host safety limits' >&2
   docker stop -t 2 "$name" >/dev/null
   exit 1
  fi
 done
) &
watcher=$!
if wait "$job"; then exit 0; else status=$?; fi
if [[ $status == 124 ]]; then
 echo "Stopped at ${limit}s. Only completed JSONL rows are verified." >&2
fi
exit "$status"
