#!/bin/sh
# cron-go-lab: exact /app/cron supervisor with all 31 registered workers healthy,
# single-child restart, graceful shutdown without survivors, all-worker dry-runs,
# no Node, and the compiled static black-box cases.
# The lab target runs the disposable image with an inert non-root placeholder
# (sleep); this check starts the real /app/cron supervisor itself, stops it
# before running destructive fixtures, and starts it again for final readiness.
# verify: scripts/saas-ops verify cron-go-lab-<run> --dependency mongo --dependency redis \
#   --test-env cron-go-deepseek/checks/test-env.json \
#   --fixtures <fixture directory containing the compiled static cases binary> \
#   --check cron-go-deepseek/checks/verify.sh
set -eu

if [ "${SAAS_TARGET:-}" != "cron-go-lab" ]; then
  printf 'FAIL: SAAS_TARGET must be cron-go-lab (got %s)\n' "${SAAS_TARGET:-unset}" >&2
  exit 1
fi
export SAAS_TARGET=cron-go-lab
export LC_ALL=C

APP=/app/cron
CASES=/tmp/saas-fixtures/cases
WORKER_COUNT=31
EXPECTED_WORKERS='dashboard-activity raid-analytics stream-activity goals duel widgets credit-gifts semantic-moderation roulette-actions roulette-completion follow-defense-baseline raid-sessions follow-defense-actions follow-defense follow-ledger stream-analytics domain-events eventsub-reconciliation free-credit-reset ai-usage-receipts ai-usage-backfill tts-usage stream-memory temporary-roles timer activation-reminder vod-clip-recommender chat-log-retention media-optimize growth-commercial growth-delivery'
RESTART_WORKER=timer

START=$(date +%s)
DEADLINE=$((START + 270))
STABILITY_INTERVAL=3
STARTUP_WAIT=30
RESTART_WAIT=20
STOP_WAIT=30
FINAL_WAIT=20
FINAL_RESERVE=70
DRY_LIMIT=5
QDRANT_PORT=16333

WORK=/tmp/cron-go-verify.$$
QDRANT_FAKE_PID=''
SUP_PID=''
SUP_LOG=''
ACTIVE_PID=''
if ! mkdir -m 700 "$WORK"; then
  printf 'FAIL: cannot create temporary directory %s\n' "$WORK" >&2
  exit 1
fi

fail() {
  printf 'FAIL: %s\n' "$*" >&2
  exit 1
}

now() {
  date +%s
}

proc_alive() {
  pa_pid=$1
  if [ ! -r "/proc/$pa_pid/stat" ]; then
    return 1
  fi
  pa_stat=$(cat "/proc/$pa_pid/stat" 2>/dev/null) || return 1
  pa_parsed=$(printf '%s\n' "$pa_stat" | awk '{ sub(/^.*\) /, ""); print $1; exit }' 2>/dev/null) || return 1
  case "$pa_parsed" in
    ''|Z|X|x)
      return 1
      ;;
    *)
      return 0
      ;;
  esac
}

proc_ppid() {
  pp_pid=$1
  if [ ! -r "/proc/$pp_pid/stat" ]; then
    return 1
  fi
  pp_stat=$(cat "/proc/$pp_pid/stat" 2>/dev/null) || return 1
  printf '%s\n' "$pp_stat" | awk '{ sub(/^.*\) /, ""); print $2; exit }'
}

safe_signal() {
  ss_pid=$1
  ss_sig=$2
  case "$ss_pid" in
    ''|*[!0-9]*)
      return 0
      ;;
  esac
  if [ "$ss_pid" -le 1 ] || [ "$ss_pid" = "$$" ]; then
    return 0
  fi
  if proc_alive "$ss_pid"; then
    kill "-$ss_sig" "$ss_pid" 2>/dev/null || true
  fi
}

descendants_of() {
  do_root=$1
  do_out=$2
  : > "$do_out"
  if ! proc_alive "$do_root"; then
    return 0
  fi
  do_table="$WORK/proc.table.$$"
  : > "$do_table"
  for do_pdir in /proc/[0-9]*; do
    if [ ! -d "$do_pdir" ] || [ ! -r "$do_pdir/stat" ]; then
      continue
    fi
    do_pid=${do_pdir#/proc/}
    do_stat=$(cat "$do_pdir/stat" 2>/dev/null) || continue
    do_ppid=$(printf '%s\n' "$do_stat" | awk '{ sub(/^.*\) /, ""); print $2; exit }' 2>/dev/null) || continue
    printf '%s %s\n' "$do_pid" "${do_ppid:-0}" >> "$do_table"
  done
  printf '%s\n' "$do_root" > "$do_out"
  do_changed=1
  while [ "$do_changed" -eq 1 ]; do
    do_changed=0
    while read -r do_pid do_ppid; do
      if [ "$do_pid" = "$$" ]; then
        continue
      fi
      if grep -qx "$do_ppid" "$do_out" && ! grep -qx "$do_pid" "$do_out"; then
        printf '%s\n' "$do_pid" >> "$do_out"
        do_changed=1
      fi
    done < "$do_table"
  done
  rm -f "$do_table"
}

# Terminate exactly the captured process tree rooted at an own child. This is
# used only for timeout and cleanup paths; graceful supervisor shutdown signals
# only the supervisor PID and lets it stop its workers.
force_stop_tree() {
  ft_root=$1
  case "$ft_root" in
    ''|*[!0-9]*)
      return 0
      ;;
  esac
  if [ "$ft_root" -le 1 ] || [ "$ft_root" = "$$" ]; then
    return 0
  fi
  ft_list="$WORK/stop.$$.pids"
  descendants_of "$ft_root" "$ft_list"
  if [ ! -s "$ft_list" ]; then
    return 0
  fi
  while read -r ft_pid; do
    safe_signal "$ft_pid" TERM
  done < "$ft_list"
  ft_waited=0
  while [ "$ft_waited" -lt 2 ]; do
    ft_any=0
    while read -r ft_pid; do
      if proc_alive "$ft_pid"; then
        ft_any=1
        break
      fi
    done < "$ft_list"
    if [ "$ft_any" -eq 0 ]; then
      break
    fi
    sleep 1
    ft_waited=$((ft_waited + 1))
  done
  ft_more="$WORK/stop.more.$$"
  descendants_of "$ft_root" "$ft_more"
  if [ -s "$ft_more" ]; then
    cat "$ft_more" >> "$ft_list"
  fi
  if ! LC_ALL=C sort -u "$ft_list" > "$ft_list.sorted"; then
    cp "$ft_list" "$ft_list.sorted"
  fi
  mv "$ft_list.sorted" "$ft_list"
  while read -r ft_pid; do
    if proc_alive "$ft_pid"; then
      safe_signal "$ft_pid" KILL
    fi
  done < "$ft_list"
  rm -f "$ft_list" "$ft_more" "$ft_list.sorted"
}

cleanup() {
  set +e
  trap '' 1 2 15 2>/dev/null || true
  trap - 0 2>/dev/null || true
  if [ -n "${ACTIVE_PID:-}" ]; then
    force_stop_tree "$ACTIVE_PID"
    ACTIVE_PID=''
  fi
  if [ -n "${SUP_PID:-}" ]; then
    force_stop_tree "$SUP_PID"
    SUP_PID=''
  fi
  if [ -n "${QDRANT_FAKE_PID:-}" ]; then
    force_stop_tree "$QDRANT_FAKE_PID"
    QDRANT_FAKE_PID=''
  fi
  if [ -n "${WORK:-}" ] && [ -d "$WORK" ]; then
    rm -f "$WORK"/* 2>/dev/null || true
    rmdir "$WORK" 2>/dev/null || true
  fi
  return 0
}
trap cleanup 0
trap 'exit 1' 1 2 15

run_bounded() {
  rb_limit=$1
  rb_outfile=$2
  shift 2
  "$@" </dev/null >"$rb_outfile" 2>&1 &
  rb_child=$!
  ACTIVE_PID=$rb_child
  rb_waited=0
  while proc_alive "$rb_child"; do
    if [ "$rb_waited" -ge "$rb_limit" ]; then
      force_stop_tree "$rb_child"
      if wait "$rb_child" 2>/dev/null; then
        :
      else
        :
      fi
      ACTIVE_PID=''
      return 124
    fi
    sleep 1
    rb_waited=$((rb_waited + 1))
  done
  if wait "$rb_child"; then
    rb_status=0
  else
    rb_status=$?
  fi
  ACTIVE_PID=''
  return "$rb_status"
}

verify_inert_pid1() {
  if ! proc_alive 1; then
    fail "PID 1 placeholder is not alive"
  fi
  uid=$(awk '/^Uid:/ { print $2; exit }' /proc/1/status 2>/dev/null || true)
  if [ -z "$uid" ]; then
    fail "cannot read PID 1 uid"
  fi
  if [ "$uid" = "0" ]; then
    fail "PID 1 placeholder must run as a non-root user"
  fi
  exe=$(readlink /proc/1/exe 2>/dev/null || true)
  if [ "$exe" = "$APP" ]; then
    fail "PID 1 must be the inert lab placeholder, not $APP"
  fi
  first=$(tr '\000' '\n' < /proc/1/cmdline 2>/dev/null | head -n 1 || true)
  case "$first" in
    sleep|*/sleep)
      ;;
    *)
      fail "PID 1 must be the inert sleep placeholder (got ${first:-unknown})"
      ;;
  esac
  printf 'ok pid1: non-root inert sleep placeholder\n'
}

verify_supervisor() {
  if [ ! -x "$APP" ]; then
    fail "$APP is missing or not executable"
  fi
  sp_pid=${SUP_PID:-}
  if [ -z "$sp_pid" ] || ! proc_alive "$sp_pid"; then
    fail "lab supervisor is not alive"
  fi
  if [ ! -r "/proc/$sp_pid/exe" ]; then
    fail "cannot inspect lab supervisor /proc/$sp_pid/exe"
  fi
  exe=$(readlink "/proc/$sp_pid/exe" 2>/dev/null || true)
  if [ "$exe" != "$APP" ]; then
    fail "lab supervisor PID $sp_pid must run $APP (got ${exe:-unknown})"
  fi
  ppid=$(proc_ppid "$sp_pid" || true)
  if [ "$ppid" != "$$" ]; then
    fail "lab supervisor PID $sp_pid is not a child of this check (ppid ${ppid:-unknown})"
  fi
  uid=$(awk '/^Uid:/ { print $2; exit }' "/proc/$sp_pid/status" 2>/dev/null || true)
  if [ -z "$uid" ]; then
    fail "cannot read lab supervisor uid"
  fi
  if [ "$uid" = "0" ]; then
    fail "supervisor must run as a non-root user"
  fi
}

start_supervisor() {
  ss_label=$1
  SUP_LOG="$WORK/supervisor.$ss_label.log"
  "$APP" </dev/null >"$SUP_LOG" 2>&1 &
  SUP_PID=$!
  ss_started=0
  ss_tries=0
  while [ "$ss_tries" -lt 5 ]; do
    if proc_alive "$SUP_PID"; then
      ss_started=1
      break
    fi
    sleep 1
    ss_tries=$((ss_tries + 1))
  done
  if [ "$ss_started" -ne 1 ]; then
    if wait "$SUP_PID" 2>/dev/null; then
      :
    else
      :
    fi
    SUP_PID=''
    printf '%s\n' "--- supervisor $ss_label output ---" >&2
    cat "$SUP_LOG" >&2 || true
    fail "lab supervisor $ss_label did not stay running"
  fi
  verify_supervisor
}

snapshot_children() {
  sc_out=$1
  : > "$sc_out"
  sc_sup=${SUP_PID:-}
  if [ -z "$sc_sup" ]; then
    return 0
  fi
  for sc_pdir in /proc/[0-9]*; do
    if [ ! -d "$sc_pdir" ]; then
      continue
    fi
    sc_pid=${sc_pdir#/proc/}
    if [ "$sc_pid" = "1" ] || [ "$sc_pid" = "$sc_sup" ]; then
      continue
    fi
    if [ ! -r "$sc_pdir/stat" ]; then
      continue
    fi
    sc_stat=$(cat "$sc_pdir/stat" 2>/dev/null) || continue
    sc_parsed=$(printf '%s\n' "$sc_stat" | awk '{ sub(/^.*\) /, ""); print $1, $2, $20 }') || continue
    if [ -z "$sc_parsed" ]; then
      continue
    fi
    read -r sc_state sc_ppid sc_start_tick <<EOF
$sc_parsed
EOF
    if [ "${sc_ppid:-}" != "$sc_sup" ]; then
      continue
    fi
    case "${sc_state:-}" in
      Z|X|x)
        printf 'zombie %s %s\n' "$sc_pid" "${sc_start_tick:-0}" >> "$sc_out"
        continue
        ;;
    esac
    sc_args=$(tr '\000' '\n' < "$sc_pdir/cmdline" 2>/dev/null) || continue
    if [ -z "$sc_args" ]; then
      continue
    fi
    sc_first=''
    sc_name=''
    sc_expect_worker=0
    sc_idx=0
    while IFS= read -r sc_arg; do
      if [ "$sc_idx" -eq 0 ]; then
        sc_first=$sc_arg
      fi
      sc_idx=$((sc_idx + 1))
      case "$sc_arg" in
        --worker=*) sc_name=${sc_arg#--worker=} ;;
        --worker) sc_expect_worker=1 ;;
        *)
          if [ "$sc_expect_worker" -eq 1 ]; then
            sc_name=$sc_arg
            sc_expect_worker=0
          fi
          ;;
      esac
    done <<EOF
$sc_args
EOF
    if [ "$sc_first" != "$APP" ]; then
      printf 'wrong-exe %s %s\n' "$sc_pid" "${sc_start_tick:-0}" >> "$sc_out"
      continue
    fi
    if [ -z "$sc_name" ]; then
      printf 'unnamed %s %s\n' "$sc_pid" "${sc_start_tick:-0}" >> "$sc_out"
      continue
    fi
    printf '%s %s %s\n' "$sc_name" "$sc_pid" "${sc_start_tick:-0}" >> "$sc_out"
  done
  LC_ALL=C sort "$sc_out" > "$sc_out.tmp"
  mv "$sc_out.tmp" "$sc_out"
}

wait_stable() {
  ws_label=$1
  ws_limit=$2
  ws_begin=$(now)
  ws_deadline=$((ws_begin + ws_limit))
  if [ "$ws_deadline" -gt "$DEADLINE" ]; then
    ws_deadline=$DEADLINE
  fi
  if [ "$ws_deadline" -le "$ws_begin" ]; then
    fail "$ws_label: no time budget remaining for supervisor stability"
  fi
  ws_a="$WORK/children.$ws_label.a"
  ws_b="$WORK/children.$ws_label.b"
  while [ "$(now)" -le "$ws_deadline" ]; do
    if ! proc_alive "${SUP_PID:-0}"; then
      if [ -n "${SUP_LOG:-}" ] && [ -f "$SUP_LOG" ]; then
        cat "$SUP_LOG" >&2 || true
      fi
      fail "$ws_label: lab supervisor exited before workers were stable"
    fi
    snapshot_children "$ws_a"
    ws_count=$(wc -l < "$ws_a" | tr -d ' ')
    ws_names_ok=0
    if [ "$ws_count" = "$WORKER_COUNT" ]; then
      LC_ALL=C awk '{ print $1 }' "$ws_a" | LC_ALL=C sort > "$WORK/sorted.names"
      if cmp -s "$WORK/sorted.names" "$WORK/expected.names"; then
        ws_names_ok=1
      fi
    fi
    if [ "$ws_names_ok" -eq 1 ]; then
      sleep "$STABILITY_INTERVAL"
      snapshot_children "$ws_b"
      if cmp -s "$ws_a" "$ws_b"; then
        return 0
      fi
    else
      sleep 1
    fi
  done
  printf '%s\n' "--- $ws_label child snapshot ---" >&2
  cat "$ws_a" >&2 || true
  if [ -n "${SUP_LOG:-}" ] && [ -f "$SUP_LOG" ]; then
    printf '%s\n' "--- supervisor $ws_label output (tail) ---" >&2
    tail -n 40 "$SUP_LOG" >&2 || true
  fi
  fail "$ws_label: expected $WORKER_COUNT healthy and stable worker processes"
}

cmdline_has_restart_worker() {
  cw_worker=$RESTART_WORKER
  cw_pid=$1
  if [ ! -r "/proc/$cw_pid/cmdline" ]; then
    return 1
  fi
  tr '\000' '\n' < "/proc/$cw_pid/cmdline" 2>/dev/null | awk -v want="--worker=$cw_worker" '$0 == want { found = 1 } END { exit found ? 0 : 1 }'
}

verify_single_restart() {
  verify_supervisor
  rs_before="$WORK/restart.before"
  snapshot_children "$rs_before"
  rs_old_count=$(awk -v worker="$RESTART_WORKER" '$1 == worker { n++ } END { print n + 0 }' "$rs_before")
  if [ "$rs_old_count" != "1" ]; then
    fail "restart: expected one $RESTART_WORKER child, got $rs_old_count"
  fi
  rs_old_line=$(awk -v worker="$RESTART_WORKER" '$1 == worker { print; exit }' "$rs_before")
  rs_old_pid=$(printf '%s\n' "$rs_old_line" | awk '{ print $2 }')
  if [ -z "$rs_old_pid" ]; then
    fail "restart: missing PID for $RESTART_WORKER"
  fi
  rs_ppid=$(proc_ppid "$rs_old_pid" || true)
  if [ "$rs_ppid" != "$SUP_PID" ]; then
    fail "restart: refusing to signal PID $rs_old_pid not owned by the lab supervisor"
  fi
  rs_exe=$(readlink "/proc/$rs_old_pid/exe" 2>/dev/null || true)
  if [ "$rs_exe" != "$APP" ]; then
    fail "restart: PID $rs_old_pid does not run $APP"
  fi
  if ! cmdline_has_restart_worker "$rs_old_pid"; then
    fail "restart: PID $rs_old_pid is not worker $RESTART_WORKER"
  fi
  safe_signal "$rs_old_pid" KILL

  rs_deadline=$(( $(now) + RESTART_WAIT ))
  if [ "$rs_deadline" -gt "$DEADLINE" ]; then
    rs_deadline=$DEADLINE
  fi
  rs_restarted=0
  rs_new_pid=''
  while [ "$(now)" -le "$rs_deadline" ]; do
    if ! proc_alive "$SUP_PID"; then
      fail "restart: lab supervisor exited while waiting for $RESTART_WORKER"
    fi
    rs_after="$WORK/restart.after"
    snapshot_children "$rs_after"
    rs_count=$(wc -l < "$rs_after" | tr -d ' ')
    rs_new_count=$(awk -v worker="$RESTART_WORKER" '$1 == worker { n++ } END { print n + 0 }' "$rs_after")
    if [ "$rs_count" = "$WORKER_COUNT" ] && [ "$rs_new_count" = "1" ]; then
      rs_new_line=$(awk -v worker="$RESTART_WORKER" '$1 == worker { print; exit }' "$rs_after")
      rs_new_pid=$(printf '%s\n' "$rs_new_line" | awk '{ print $2 }')
      if [ -n "$rs_new_pid" ] && [ "$rs_new_pid" != "$rs_old_pid" ]; then
        LC_ALL=C awk -v worker="$RESTART_WORKER" '$1 != worker' "$rs_before" > "$WORK/restart.others.before"
        LC_ALL=C awk -v worker="$RESTART_WORKER" '$1 != worker' "$rs_after" > "$WORK/restart.others.after"
        if cmp -s "$WORK/restart.others.before" "$WORK/restart.others.after"; then
          rs_restarted=1
          break
        fi
      fi
    fi
    sleep 1
  done
  if [ "$rs_restarted" -ne 1 ]; then
    fail "restart: $RESTART_WORKER did not get a new PID while other child PIDs stayed preserved"
  fi
  wait_stable restart-stable "$RESTART_WAIT"
  rs_final="$WORK/restart.final"
  snapshot_children "$rs_final"
  rs_final_count=$(awk -v worker="$RESTART_WORKER" '$1 == worker { n++ } END { print n + 0 }' "$rs_final")
  if [ "$rs_final_count" != "1" ]; then
    fail "restart: expected one $RESTART_WORKER child after restart stabilized"
  fi
  rs_final_line=$(awk -v worker="$RESTART_WORKER" '$1 == worker { print; exit }' "$rs_final")
  rs_final_pid=$(printf '%s\n' "$rs_final_line" | awk '{ print $2 }')
  if [ "$rs_final_pid" != "$rs_new_pid" ] || [ "$rs_final_pid" = "$rs_old_pid" ]; then
    fail "restart: $RESTART_WORKER PID changed unexpectedly after stability wait"
  fi
  LC_ALL=C awk -v worker="$RESTART_WORKER" '$1 != worker' "$rs_final" > "$WORK/restart.others.final"
  if ! cmp -s "$WORK/restart.others.before" "$WORK/restart.others.final"; then
    fail "restart: other child PIDs were not preserved after restart"
  fi
  if proc_alive "$rs_old_pid"; then
    fail "restart: old $RESTART_WORKER PID $rs_old_pid is still alive"
  fi
  verify_supervisor
  printf 'ok restart: %s restarted as PID %s while the other %s child PIDs were preserved\n' \
    "$RESTART_WORKER" "$rs_final_pid" "$((WORKER_COUNT - 1))"
}

verify_no_surviving_app() {
  ns_label=$1
  for ns_pdir in /proc/[0-9]*; do
    if [ ! -d "$ns_pdir" ]; then
      continue
    fi
    ns_pid=${ns_pdir#/proc/}
    if [ "$ns_pid" = "$$" ] || ! proc_alive "$ns_pid"; then
      continue
    fi
    ns_exe=$(readlink "$ns_pdir/exe" 2>/dev/null || true)
    if [ "$ns_exe" = "$APP" ]; then
      fail "surviving cron process $ns_pid after $ns_label"
    fi
    ns_first=$(tr '\000' '\n' < "$ns_pdir/cmdline" 2>/dev/null | head -n 1 || true)
    if [ "$ns_first" = "$APP" ]; then
      fail "surviving cron process $ns_pid after $ns_label"
    fi
  done
}

stop_supervisor_gracefully() {
  sg_label=$1
  sg_pid=${SUP_PID:-}
  if [ -z "$sg_pid" ] || ! proc_alive "$sg_pid"; then
    fail "$sg_label: lab supervisor is not running"
  fi
  sg_ppid=$(proc_ppid "$sg_pid" || true)
  if [ "$sg_ppid" != "$$" ]; then
    fail "$sg_label: refusing to signal supervisor PID $sg_pid not owned by this check"
  fi
  sg_tree="$WORK/shutdown.$sg_label.tree"
  descendants_of "$sg_pid" "$sg_tree"
  if [ ! -s "$sg_tree" ]; then
    fail "$sg_label: supervisor process tree is empty"
  fi
  safe_signal "$sg_pid" TERM
  sg_deadline=$(( $(now) + STOP_WAIT ))
  if [ "$sg_deadline" -gt "$DEADLINE" ]; then
    sg_deadline=$DEADLINE
  fi
  sg_stopped=0
  while [ "$(now)" -le "$sg_deadline" ]; do
    if ! proc_alive "$sg_pid"; then
      sg_stopped=1
      break
    fi
    sleep 1
  done
  if [ "$sg_stopped" -ne 1 ]; then
    printf '%s\n' "--- supervisor $sg_label output (tail) ---" >&2
    if [ -n "${SUP_LOG:-}" ] && [ -f "$SUP_LOG" ]; then
      tail -n 80 "$SUP_LOG" >&2 || true
    fi
    force_stop_tree "$sg_pid"
    while read -r sg_tpid; do
      if proc_alive "$sg_tpid"; then
        safe_signal "$sg_tpid" KILL
      fi
    done < "$sg_tree"
    if wait "$sg_pid" 2>/dev/null; then
      :
    else
      :
    fi
    SUP_PID=''
    fail "$sg_label: supervisor did not exit within ${STOP_WAIT}s after SIGTERM"
  fi
  if wait "$sg_pid"; then
    sg_status=0
  else
    sg_status=$?
  fi
  SUP_PID=''
  if [ "$sg_status" -ne 0 ]; then
    printf '%s\n' "--- supervisor $sg_label output (tail) ---" >&2
    if [ -n "${SUP_LOG:-}" ] && [ -f "$SUP_LOG" ]; then
      tail -n 80 "$SUP_LOG" >&2 || true
    fi
    while read -r sg_tpid; do
      if proc_alive "$sg_tpid"; then
        safe_signal "$sg_tpid" KILL
      fi
    done < "$sg_tree"
    fail "$sg_label: supervisor exited with status $sg_status after SIGTERM"
  fi
  sg_surviving=''
  while read -r sg_tpid; do
    if [ "$sg_tpid" = "$sg_pid" ]; then
      continue
    fi
    if proc_alive "$sg_tpid"; then
      sg_surviving="$sg_surviving $sg_tpid"
    fi
  done < "$sg_tree"
  if [ -n "$sg_surviving" ]; then
    while read -r sg_tpid; do
      if proc_alive "$sg_tpid"; then
        safe_signal "$sg_tpid" KILL
      fi
    done < "$sg_tree"
    fail "$sg_label: surviving processes after graceful shutdown:$sg_surviving"
  fi
  verify_no_surviving_app "$sg_label shutdown"
  printf 'ok shutdown %s: supervisor exited 0 with no surviving workers\n' "$sg_label"
}

start_qdrant_fake() {
  qf_port=$QDRANT_PORT
  if ! command -v python3 >/dev/null 2>&1; then
    fail "python3 is required for the loopback Qdrant fixture"
  fi
  cat > "$WORK/qdrant_fake.py" <<'PY'
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer


class Handler(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def _respond(self):
        if self.command == "GET" and self.path.split("?")[0] == "/collections":
            body = b'{"result":{"collections":[]},"status":"ok","time":0.0}'
        elif self.command == "POST" and "/facet" in self.path:
            body = b'{"result":{"hits":[]},"status":"ok","time":0.0}'
        elif self.command == "POST" and "/points/count" in self.path:
            body = b'{"result":{"count":0},"status":"ok","time":0.0}'
        elif self.command == "POST" and "/points/delete" in self.path:
            body = b'{"result":{"status":"completed","operation_id":0},"status":"ok","time":0.0}'
        else:
            body = b'{"result":{},"status":"ok","time":0.0}'
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    do_GET = _respond
    do_POST = _respond
    do_PUT = _respond
    do_DELETE = _respond


ThreadingHTTPServer(("127.0.0.1", 16333), Handler).serve_forever()
PY
  python3 "$WORK/qdrant_fake.py" >"$WORK/qdrant_fake.log" 2>&1 &
  QDRANT_FAKE_PID=$!
  if ! python3 - <<'PY'
import sys
import time
import urllib.request

deadline = time.monotonic() + 5.0
while time.monotonic() < deadline:
    try:
        with urllib.request.urlopen("http://127.0.0.1:16333/collections", timeout=1) as response:
            if response.status == 200:
                sys.exit(0)
    except Exception:
        pass
    time.sleep(0.1)
sys.exit(1)
PY
  then
    cat "$WORK/qdrant_fake.log" >&2 || true
    fail "local Qdrant fixture did not start on 127.0.0.1:16333"
  fi
  if ! proc_alive "$QDRANT_FAKE_PID"; then
    cat "$WORK/qdrant_fake.log" >&2 || true
    fail "local Qdrant fixture exited after startup"
  fi
  qf_ppid=$(proc_ppid "$QDRANT_FAKE_PID" || true)
  if [ "$qf_ppid" != "$$" ]; then
    fail "local Qdrant fixture is not owned by this check"
  fi
  printf 'ok qdrant: loopback fixture ready on 127.0.0.1:%s before supervisor start\n' "$qf_port"
}

run_dry_runs() {
  dry_count=0
  for name in $EXPECTED_WORKERS; do
    if [ "$(now)" -ge "$((DEADLINE - FINAL_RESERVE - 10))" ]; then
      fail "time budget exceeded before dry-run of $name"
    fi
    out="$WORK/dry.$name"
    dr_left=$((DEADLINE - $(now) - FINAL_RESERVE))
    if [ "$dr_left" -gt "$DRY_LIMIT" ]; then
      dr_left=$DRY_LIMIT
    fi
    if [ "$dr_left" -lt 1 ]; then
      fail "time budget too small for dry-run of $name"
    fi
    if run_bounded "$dr_left" "$out" env -i \
        PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin HOME=/tmp \
        LANG=C.UTF-8 LC_ALL=C.UTF-8 TZ=UTC NODE_ENV=production \
        SAAS_TARGET="$SAAS_TARGET" CRON_SUPERVISOR=true CRON_WORKER_NAME="$name" \
        "$APP" --worker "$name" --dry-run --once; then
      status=0
    else
      status=$?
    fi
    if [ "$status" -eq 124 ]; then
      fail "dry-run timed out for $name"
    fi
    if [ "$status" -ne 0 ]; then
      printf '%s\n' "--- dry-run output for $name ---" >&2
      cat "$out" >&2 || true
      fail "dry-run failed for $name (exit $status)"
    fi
    if [ ! -s "$out" ]; then
      fail "dry-run produced no description for $name"
    fi
    dry_count=$((dry_count + 1))
  done
  if [ "$dry_count" != "$WORKER_COUNT" ]; then
    fail "dry-ran $dry_count workers, expected $WORKER_COUNT"
  fi
  printf 'ok dry-run: %s workers ran with no connection environment\n' "$WORKER_COUNT"
}

verify_no_node() {
  if command -v node >/dev/null 2>&1; then
    fail "node executable found in PATH"
  fi
  for path in /usr/bin/node /usr/local/bin/node /bin/node /usr/sbin/node /usr/local/bin/nodejs /usr/bin/nodejs; do
    if [ -e "$path" ]; then
      fail "node executable exists at $path"
    fi
  done
  for pdir in /proc/[0-9]*; do
    if [ ! -d "$pdir" ]; then
      continue
    fi
    pid=${pdir#/proc/}
    comm=$(cat "$pdir/comm" 2>/dev/null || true)
    case "$comm" in
      node|nodejs)
        fail "node process $pid is running"
        ;;
    esac
    exe=$(readlink "$pdir/exe" 2>/dev/null || true)
    case "${exe##*/}" in
      node|nodejs)
        fail "node process $pid is running ($exe)"
        ;;
    esac
  done
}

validate_case_results() {
  vc_out=$1
  LC_ALL=C awk -v expected_file="$WORK/expected.names" '
    BEGIN {
      while ((getline line < expected_file) > 0) {
        expected[line] = 1
        want++
      }
      close(expected_file)
      summary = 0
      result_lines = 0
      bad = 0
    }
    {
      if ($1 == "ok" || $1 == "FAIL") {
        result_lines++
        worker = $2
        if (!(worker in expected)) {
          printf "unexpected case result line: %s\n", $0 > "/dev/stderr"
          bad = 1
          next
        }
        count[worker]++
        if ($1 != "ok") {
          printf "failed case result: %s\n", $0 > "/dev/stderr"
          bad = 1
        }
        if (count[worker] > 1) {
          printf "duplicate case result for %s\n", worker > "/dev/stderr"
          bad = 1
        }
        next
      }
      if ($0 == want " passed, 0 failed") {
        summary++
      } else if ($0 ~ /^[0-9]+ passed, [0-9]+ failed$/) {
        printf "unexpected case summary line: %s\n", $0 > "/dev/stderr"
        bad = 1
      }
    }
    END {
      for (w in expected) {
        if (!(w in count)) {
          printf "missing case result for %s\n", w > "/dev/stderr"
          bad = 1
        } else if (count[w] != 1) {
          printf "worker %s has %d case results\n", w, count[w] > "/dev/stderr"
          bad = 1
        }
      }
      if (result_lines != want) {
        printf "case result lines: got %d, expected %d\n", result_lines, want > "/dev/stderr"
        bad = 1
      }
      if (summary != 1) {
        printf "expected one summary line \"%d passed, 0 failed\" (got %d)\n", want, summary > "/dev/stderr"
        bad = 1
      }
      exit bad ? 1 : 0
    }
  ' "$vc_out"
}

run_cases() {
  if [ -n "${SUP_PID:-}" ]; then
    fail "refusing to run cases while a lab supervisor is active"
  fi
  verify_no_surviving_app "before cases"
  if [ ! -f "$CASES" ]; then
    fail "missing fixture binary $CASES (compile checks/cases into the fixture directory)"
  fi
  if [ ! -x "$CASES" ]; then
    fail "fixture binary is not executable: $CASES"
  fi
  rc_left=$((DEADLINE - $(now) - FINAL_RESERVE))
  if [ "$rc_left" -lt 10 ]; then
    fail "time budget too small for cases ($rc_left s remaining)"
  fi
  rc_out="$WORK/cases.out"
  if run_bounded "$rc_left" "$rc_out" "$CASES"; then
    cases_status=0
  else
    cases_status=$?
  fi
  if [ -f "$rc_out" ]; then
    cat "$rc_out"
  fi
  if [ "$cases_status" -eq 124 ]; then
    fail "cases binary timed out after ${rc_left}s"
  fi
  if [ "$cases_status" -ne 0 ]; then
    fail "cases binary failed with status $cases_status"
  fi
  if ! validate_case_results "$rc_out"; then
    fail "cases output did not report each of $WORKER_COUNT workers exactly once as ok"
  fi
  verify_no_surviving_app "after cases"
  printf 'ok cases: all %s case results reported exactly once with exit 0\n' "$WORKER_COUNT"
}

final_supervisor() {
  fs_remaining=$((DEADLINE - $(now)))
  if [ "$fs_remaining" -lt 10 ]; then
    fail "time budget exhausted before final supervisor readiness"
  fi
  start_supervisor final
  fs_limit=$FINAL_WAIT
  if [ "$fs_limit" -gt "$STARTUP_WAIT" ]; then
    fs_limit=$STARTUP_WAIT
  fi
  fs_remaining=$((DEADLINE - $(now)))
  if [ "$fs_remaining" -lt 8 ]; then
    fail "time budget exhausted before final supervisor stability"
  fi
  if [ "$fs_limit" -gt "$((fs_remaining - 5))" ]; then
    fs_limit=$((fs_remaining - 5))
  fi
  if [ "$fs_limit" -lt 1 ]; then
    fail "time budget too small for final supervisor stability"
  fi
  wait_stable final "$fs_limit"
  verify_supervisor
  printf 'ok final: supervisor alive and %s child workers stable\n' "$WORKER_COUNT"
  stop_supervisor_gracefully final
}

for name in $EXPECTED_WORKERS; do
  printf '%s\n' "$name"
done | LC_ALL=C sort > "$WORK/expected.names"
expected_count=$(wc -l < "$WORK/expected.names" | tr -d ' ')
if [ "$expected_count" != "$WORKER_COUNT" ]; then
  fail "internal expected worker list has $expected_count names, expected $WORKER_COUNT"
fi
unique_count=$(LC_ALL=C sort -u "$WORK/expected.names" | wc -l | tr -d ' ')
if [ "$unique_count" != "$WORKER_COUNT" ]; then
  fail "internal expected worker list contains duplicates"
fi

verify_inert_pid1
start_qdrant_fake

start_supervisor phase1
wait_stable startup "$STARTUP_WAIT"
printf 'ok startup: %s healthy stable child workers under non-root %s\n' "$WORKER_COUNT" "$APP"
verify_single_restart
stop_supervisor_gracefully phase1

run_dry_runs
verify_no_node
printf 'ok no Node executable or process present\n'

run_cases
final_supervisor

elapsed=$(( $(now) - START ))
if [ "$elapsed" -ge 300 ]; then
  fail "verification exceeded the 300s budget (${elapsed}s)"
fi
printf 'ok cron-go-lab verification passed in %ss\n' "$elapsed"
