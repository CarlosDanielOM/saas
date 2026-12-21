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
if [[ ${1:-} == failover ]]; then
  [[ ( ${QUEUE_BACKEND:-mongo} == hybrid || ${QUEUE_BACKEND:-mongo} == split ) && $# == 1 && $limit -gt 65 ]] || exit 2
fi
if [[ ${1:-} == outage && ${QUEUE_BACKEND:-mongo} != native ]]; then
  echo "Planned restart test requires QUEUE_BACKEND=native" >&2
  exit 2
fi
if [[ ${1:-} == server-recovery && ${QUEUE_BACKEND:-mongo} != native-sync ]]; then
  echo "Server recovery requires QUEUE_BACKEND=native-sync" >&2
  exit 2
fi
if [[ ${1:-} == failover || ${1:-} == outage || ${1:-} == recovery || ${1:-} == server-recovery ]]; then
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
backend=${QUEUE_BACKEND:-mongo}
watcher=
source_id=
vk_dir=
function cleanup {
  if [[ -n ${watcher:-} ]]; then kill -TERM "$watcher" 2>/dev/null || true; wait "$watcher" || true; fi
  docker stop -t 5 "$name" >/dev/null 2>&1 || true
  if [[ -n ${source_id:-} ]]; then docker rm -v "$source_id" >/dev/null 2>&1 || true; fi
  if [[ -n ${vk_dir:-} ]]; then find "$vk_dir" -delete; fi
}
trap cleanup EXIT
trap 'exit 130' INT TERM
mounts=()
case "$backend" in
  mongo|mongo-native) ;;
  valkey|everysec|native|native-sync|hybrid|split)
    vk=valkey/valkey@sha256:1c2b25b09f354c66fe994733acdf12fcfd4bdf6f3bd92b88a93a70378d884056
    # Extract the pinned executable without starting a second container.
    docker image inspect "$vk" --format '{{.Id}}' >&2
    vk_dir=$(mktemp -d "$lab/valkey.XXXXXXXX")
    source_id=$(docker create --network none --pull=never "$vk")
    docker cp "$source_id:/usr/local/bin/valkey-server" "$vk_dir/valkey-server"
    docker rm -v "$source_id" >/dev/null
    source_id=
    mounts=(-v "$vk_dir/valkey-server:/valkey-server:ro")
    ;;
  *) exit 2 ;;
esac
docker run --name "$name" --rm --pull=never --network none --cpus=4 --memory 6g --memory-swap 6g --pids-limit 256 \
 --user "$(id -u):$(id -g)" --cap-drop ALL --security-opt=no-new-privileges \
 "${mounts[@]}" -e QUEUE_BACKEND="$backend" -v "$lab/bench:/bench:ro" -e SYNTHETIC_ISOLATED=yes -e GOMAXPROCS=4 -e BENCH_SECONDS="$limit" \
 --entrypoint bash "$image" -ec '
 mkdir /tmp/db
 mongod --dbpath /tmp/db --bind_ip 127.0.0.1 --wiredTigerCacheSizeGB 2 --logpath /tmp/mongo.log --fork >&2 || { tail -30 /tmp/mongo.log >&2; exit 1; }
 function start_valkey {
   local persist sync_mode
   persist=(--save "" --appendfsync always --auto-aof-rewrite-percentage 0)
   if [[ "$QUEUE_BACKEND" != valkey ]]; then
     sync_mode=everysec
     if [[ "$QUEUE_BACKEND" == native-sync ]]; then sync_mode=always; fi
     persist=(--save "3600 1 300 100 60 10000" --appendfsync "$sync_mode" --auto-aof-rewrite-percentage 100 --auto-aof-rewrite-min-size 64mb --no-appendfsync-on-rewrite no --aof-use-rdb-preamble yes)
   fi
   local server=(/valkey-server --bind 127.0.0.1 --dir /tmp/vk --maxmemory 2gb --maxmemory-policy noeviction --appendonly yes "${persist[@]}" --logfile "$1" --pidfile /tmp/vk.pid)
   if [[ "${2:-}" == child ]]; then
     "${server[@]}" --daemonize no &
     vk_child=$!
   else
     "${server[@]}" --daemonize yes
   fi
   for i in {1..100}; do
     if grep -q "Ready to accept connections" "$1" 2>/dev/null; then break; fi
     sleep 0.05
   done
   grep -q "Ready to accept connections" "$1" || { tail "$1" >&2; exit 1; }
 }
 if [[ "$QUEUE_BACKEND" != mongo && "$QUEUE_BACKEND" != mongo-native ]]; then
   mkdir /tmp/vk
   if [[ "$1" != failover && "$1" != server-recovery && "$1" != outage ]]; then start_valkey /tmp/valkey.log; fi
 fi
 if [[ "$1" == failover ]]; then
   function failover {
     start_valkey /tmp/valkey.log child
     /bench failover &
     local worker=$!
     while [[ ! -s /tmp/claimed ]]; do kill -0 "$worker" || exit 1; sleep 0.01; done
     # Kill only the foreground Valkey child in this disposable PID namespace.
     kill -KILL "$vk_child"
     if wait "$vk_child" 2>/dev/null; then exit 1; else rc=$?; fi
     [[ $rc == 137 ]]
     date +%s%3N | tr -d "\n" >/tmp/down
     while [[ ! -s /tmp/restart ]]; do kill -0 "$worker" || exit 1; sleep 0.01; done
     start_valkey /tmp/restarted.log child
     date +%s%3N | tr -d "\n" >/tmp/up
     wait "$worker"
   }
   export -f failover start_valkey
   exec timeout -k 1 "$BENCH_SECONDS" bash -ec failover
 fi
 if [[ "$1" == outage || "$1" == recovery || "$1" == server-recovery ]]; then
   function recovery {
     set -- "$recovery_mode"
     if [[ "$1" == outage || "$1" == server-recovery ]]; then start_valkey /tmp/valkey.log child; fi
     if /bench crash; then exit 1; else rc=$?; fi
     [[ $rc == 82 ]] || exit "$rc"
     if [[ "$1" == outage ]]; then
       kill -TERM "$vk_child"
       wait "$vk_child"
       stopped=$(date +%s%3N)
       /bench offline
       start_valkey /tmp/restarted.log child
       export OUTAGE_MS=$(( $(date +%s%3N) - stopped ))
       exec /bench catchup
     fi
     if [[ "$1" == server-recovery ]]; then
       # Only the disposable child of this shell, in the container PID namespace.
       kill -KILL "$vk_child"
       if wait "$vk_child" 2>/dev/null; then exit 1; else rc=$?; fi
       [[ $rc == 137 && ! -e /tmp/vk/dump.rdb ]]
       local files=(/tmp/vk/appendonlydir/*.incr.aof)
       [[ -s "${files[0]}" ]]
       start_valkey /tmp/restarted.log child
       echo "Restarted isolated Valkey from its append-only file" >&2
     fi
     exec /bench resume
   }
   export -f recovery start_valkey
   export recovery_mode="$1"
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
