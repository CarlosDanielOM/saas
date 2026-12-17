#!/bin/sh
# cron-go-lab: exact /app/cron supervisor with all 31 registered workers and
# all 15 domain-event consumer children healthy and stable (non-root,
# GOMAXPROCS=1, bounded cgroup tasks, no limit failures), targeted worker
# restart preserving every other process, graceful SIGTERM with no zombies or
# reparented survivors, supervisor --dry-run and safe empty-state --once
# aggregation, all-worker dry-runs, no Node, and the compiled static black-box
# cases. Failure output is bounded and sanitized. The lab target runs the
# disposable image with an inert non-root placeholder (sleep); this check starts
# the real /app/cron supervisor itself, stops it before running destructive
# fixtures, and starts it again for final readiness.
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
export GOMAXPROCS=1

# Strip ambient proxy variables from the check and every process it starts.
unset http_proxy https_proxy all_proxy no_proxy ftp_proxy socks_proxy \
  HTTP_PROXY HTTPS_PROXY ALL_PROXY NO_PROXY FTP_PROXY SOCKS_PROXY 2>/dev/null || true

APP=/app/cron
CASES=/tmp/saas-fixtures/cases
WORKER_COUNT=31
CONSUMER_COUNT=15
EXPECTED_WORKERS='dashboard-activity raid-analytics stream-activity goals duel widgets credit-gifts semantic-moderation roulette-actions roulette-completion follow-defense-baseline raid-sessions follow-defense-actions follow-defense follow-ledger stream-analytics domain-events eventsub-reconciliation free-credit-reset ai-usage-receipts ai-usage-backfill tts-usage stream-memory temporary-roles timer activation-reminder vod-clip-recommender chat-log-retention media-optimize growth-commercial growth-delivery'
EXPECTED_CONSUMERS='raid-history-v1 stream-timeline-v1 channel-goals-v1 goal-custom-contributions-v1 widget-actions-v1 overlay-interactions-v1 follow-defense-v1 stream-analytics-v1 stream-operations-v1 chat-announcements-v1 account-health-notifications-v1 polar-plan-v1 polar-credits-v1 polar-rewards-v1 polar-gifts-v1'
OPTIONAL_WORKERS='eventsub-reconciliation free-credit-reset ai-usage-receipts ai-usage-backfill chat-log-retention media-optimize growth-commercial growth-delivery'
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
SUPERVISOR_DRY_LIMIT=15
SUPERVISOR_ONCE_LIMIT=60
SUPERVISOR_ONCE_FAIL_LIMIT=20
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

proc_exists() {
  pe_pid=$1
  case "$pe_pid" in
    ''|*[!0-9]*)
      return 1
      ;;
  esac
  if [ -r "/proc/$pe_pid/stat" ]; then
    return 0
  fi
  return 1
}

proc_ppid() {
  pp_pid=$1
  if [ ! -r "/proc/$pp_pid/stat" ]; then
    return 1
  fi
  pp_stat=$(cat "/proc/$pp_pid/stat" 2>/dev/null) || return 1
  printf '%s\n' "$pp_stat" | awk '{ sub(/^.*\) /, ""); print $2; exit }'
}

proc_start() {
  pst_pid=$1
  if [ ! -r "/proc/$pst_pid/stat" ]; then
    return 1
  fi
  pst_stat=$(cat "/proc/$pst_pid/stat" 2>/dev/null) || return 1
  printf '%s\n' "$pst_stat" | awk '{ sub(/^.*\) /, ""); print $20; exit }' 2>/dev/null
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

record_owned_lines() {
  rol_root=$1
  rol_file=$2
  case "$rol_root" in
    ''|*[!0-9]*)
      return 0
      ;;
  esac
  if [ ! -s "$rol_file" ]; then
    return 0
  fi
  rol_owned="$WORK/owned.$rol_root"
  rol_tmp="$WORK/owned.lines.$$"
  cat "$rol_file" > "$rol_tmp" 2>/dev/null || {
    rm -f "$rol_tmp"
    return 0
  }
  if [ -f "$rol_owned" ]; then
    cat "$rol_owned" >> "$rol_tmp" 2>/dev/null || true
  fi
  if LC_ALL=C sort -u "$rol_tmp" > "$rol_tmp.sorted" 2>/dev/null; then
    mv "$rol_tmp.sorted" "$rol_owned" 2>/dev/null || true
  fi
  rm -f "$rol_tmp" "$rol_tmp.sorted"
}

record_snapshot_ownership() {
  rso_snap=$1
  rso_root=${SUP_PID:-}
  case "$rso_root" in
    ''|*[!0-9]*)
      return 0
      ;;
  esac
  if [ ! -s "$rso_snap" ]; then
    return 0
  fi
  rso_tmp="$WORK/owned.snap.$$"
  if LC_ALL=C awk -v root="$rso_root" '
    ($1 == "S" && $3 == root && $5 ~ /^[0-9]+$/) ||
    (($1 == "W" || $1 == "C") && $3 ~ /^[0-9]+$/ && $5 ~ /^[0-9]+$/) {
      print $3, $5
    }' "$rso_snap" > "$rso_tmp" 2>/dev/null; then
    if [ -s "$rso_tmp" ]; then
      record_owned_lines "$rso_root" "$rso_tmp"
    fi
  fi
  rm -f "$rso_tmp"
}

kill_owned_file() {
  kf_file=$1
  kf_sig=$2
  if [ ! -s "$kf_file" ]; then
    return 0
  fi
  kf_out="$WORK/owned.kill.$$"
  if ! python3 "$WORK/support.py" owned-pids "$kf_file" "$APP" > "$kf_out" 2>/dev/null; then
    rm -f "$kf_out"
    return 0
  fi
  while read -r kf_pid kf_start; do
    kf_live=$(proc_start "$kf_pid" 2>/dev/null || true)
    if [ "$kf_live" = "$kf_start" ]; then
      safe_signal "$kf_pid" "$kf_sig"
    fi
  done < "$kf_out"
  rm -f "$kf_out"
}

# Terminate exactly the captured process tree rooted at an own child. This is
# used only for timeout and cleanup paths; graceful supervisor shutdown signals
# only the supervisor PID and lets it stop its workers. When the root already
# exited, only previously verified cron-tree PIDs and start ticks from this
# test container are considered.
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
  python3 "$WORK/support.py" stop-tree "$ft_root" "$APP" "$WORK/owned.$ft_root" >/dev/null 2>&1 || true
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

if ! command -v python3 >/dev/null 2>&1; then
  fail "python3 is required for the process/cgroup/diagnostic helpers"
fi

cat > "$WORK/support.py" <<'PY'
import json
import os
import re
import signal
import socket
import sys
import time
from collections import Counter

PROXY_KEYS = {
    b"http_proxy", b"https_proxy", b"all_proxy", b"no_proxy",
    b"ftp_proxy", b"socks_proxy",
}
ID_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]{0,79}$")


def read_bytes(path, limit=None):
    try:
        with open(path, "rb") as handle:
            if limit is None:
                return handle.read()
            return handle.read(limit)
    except OSError:
        return None


def read_text(path, limit=65536):
    data = read_bytes(path, limit)
    if data is None:
        return None
    return data.decode("utf-8", "replace")


def write_text(path, text):
    with open(path, "wb") as handle:
        handle.write(text.encode("utf-8", "replace"))


def out(text):
    sys.stdout.buffer.write(text.encode("utf-8", "replace"))


def err(text):
    sys.stderr.buffer.write(text.encode("utf-8", "replace"))


def file_lines(path):
    text = read_text(path, 1024 * 1024)
    if text is None:
        return []
    return [line.strip() for line in text.splitlines() if line.strip()]


SECRET_ENV_RE = re.compile(
    r"(?:SECRET|TOKEN|PASSWORD|PASSWD|CREDENTIAL|JWT|API_KEY|ACCESS_KEY|"
    r"PRIVATE_KEY|BUSINESS_KEY|HMAC_KEY|INGEST_KEY|AUTHORIZATION|(?:^|_)OAT$)",
    re.I,
)


def is_secret_env(name):
    up = name.upper()
    if "URL" in up or "URI" in up or "HOST" in up:
        return False
    if up.endswith("_KEY") or up in {
        "SECRET_KEY", "CLIENT_SECRET", "TWITCH_EVENTSUB_SECRET",
        "OPENROUTER_API_KEY", "POLARSH_OAT", "QDRANT_API_KEY",
        "RESEND_API_KEY", "EMAIL_AUTH_JWT_SECRET", "S3_ACCESS_KEY",
        "S3_SECRET_KEY",
    }:
        return True
    return bool(SECRET_ENV_RE.search(up))


def secret_values():
    values = set()
    for name, value in os.environ.items():
        if len(value) >= 4 and is_secret_env(name):
            values.add(value)
    return sorted(values, key=len, reverse=True)


SECRET_VALUES = secret_values()
BODY_KEY = (
    r"(?:authorization|proxy[-_]?authorization|cookie|set[-_]?cookie|"
    r"headers?|request[-_]?body|response[-_]?body|body|"
    r"query(?:[-_]?string)?|payload)"
)
SECRET_KEY = (
    r"(?:access[-_]?token|refresh[-_]?token|id[-_]?token|token|secret|"
    r"client[-_]?secret|password|passwd|api[-_]?key|access[-_]?key|"
    r"secret[-_]?key|private[-_]?key|credentials?|signature|jwt|oat)"
)
BODY_RE = re.compile(
    r"(?i)(?<![A-Za-z0-9_])([\"']?" + BODY_KEY +
    r"[\"']?\s*[:=]\s*)(\"(?:[^\"\\]|\\.)*\"|'(?:[^'\\]|\\.)*'|[^\n]{0,800})"
)
SECRET_RE = re.compile(
    r"(?i)(?<![A-Za-z0-9_])([\"']?" + SECRET_KEY +
    r"[\"']?\s*[:=]\s*)(\"(?:[^\"\\]|\\.)*\"|'(?:[^'\\]|\\.)*'|[^\s,;&}\]]{1,800})"
)
BEARER_RE = re.compile(r"(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]{6,}")
QUERY_RE = re.compile(
    r"(?i)([?&](?:token|key|api[-_]?key|access[-_]?token|signature|sig|secret|password|oat)=)[^&\s\"'<>]+"
)
USERINFO_RE = re.compile(r"([A-Za-z][A-Za-z0-9+.-]*://)[^/\s:@]+(?::[^/\s@]*)?@")


def clip_utf8(text, max_bytes):
    data = text.encode("utf-8", "replace")
    if len(data) <= max_bytes:
        return text
    head = int(max_bytes * 0.55)
    tail = max(0, max_bytes - head - 48)
    marker = "\n... [truncated] ...\n"
    result = data[:head].decode("utf-8", "ignore") + marker
    if tail:
        result += data[-tail:].decode("utf-8", "ignore")
    return result


def sanitize_line(line):
    line = "".join(ch if (ord(ch) >= 32 or ch == "\t") else " " for ch in line)
    for value in SECRET_VALUES:
        if value in line:
            line = line.replace(value, "[redacted]")
    line = BODY_RE.sub(lambda match: match.group(1) + '"[redacted]"', line)
    line = SECRET_RE.sub(lambda match: match.group(1) + '"[redacted]"', line)
    line = BEARER_RE.sub(lambda match: match.group(1) + " [redacted]", line)
    line = QUERY_RE.sub(lambda match: match.group(1) + "[redacted]", line)
    line = USERINFO_RE.sub(lambda match: match.group(1) + "[redacted]@", line)
    if len(line) > 800:
        line = line[:797] + "..."
    return line


def read_bounded_text(path, max_read=262144):
    try:
        size = os.path.getsize(path)
    except OSError:
        return None
    try:
        with open(path, "rb") as handle:
            if size <= max_read:
                data = handle.read()
            else:
                head = handle.read(32768)
                handle.seek(max(0, size - (max_read - 32768)))
                tail = handle.read(max_read - 32768)
                data = head + b"\n[... log truncated ...]\n" + tail
    except OSError:
        return None
    return data.decode("utf-8", "replace").replace("\r\n", "\n").replace("\r", "\n")


def sanitize_log_file(path, max_bytes, max_lines):
    text = read_bounded_text(path)
    if text is None:
        return "[log unavailable]"
    lines = [sanitize_line(line) for line in text.split("\n")]
    if lines and lines[-1] == "":
        lines.pop()
    if len(lines) > max_lines:
        head_n = max(1, max_lines // 4)
        tail_n = max(0, max_lines - head_n - 1)
        omitted = len(lines) - head_n - tail_n
        shown = lines[:head_n] + ["... [%d log lines omitted] ..." % omitted]
        if tail_n:
            shown += lines[-tail_n:]
        lines = shown
    return clip_utf8("\n".join(lines), max_bytes)


def parse_stat(pid):
    raw = read_bytes("/proc/%d/stat" % pid, 4096)
    if raw is None:
        return None
    text = raw.decode("utf-8", "replace")
    close = text.rfind(")")
    if close < 0 or close + 2 > len(text):
        return None
    fields = text[close + 2:].split()
    if len(fields) < 20:
        return None
    try:
        ppid = int(fields[1])
    except ValueError:
        ppid = 0
    return fields[0], ppid, fields[19]


def all_stats():
    stats = {}
    try:
        names = os.listdir("/proc")
    except OSError:
        return stats
    for name in names:
        if not name.isdigit():
            continue
        pid = int(name)
        value = parse_stat(pid)
        if value is not None:
            stats[pid] = value
    return stats


def in_tree(pid, root, stats):
    current = pid
    seen = set()
    for _ in range(32):
        if current == root:
            return True
        if current <= 1 or current in seen:
            return False
        seen.add(current)
        entry = stats.get(current)
        if entry is None:
            return False
        current = entry[1]
    return False


def proc_cmdline(pid):
    raw = read_bytes("/proc/%d/cmdline" % pid, 131072)
    if raw is None:
        return []
    parts = raw.split(b"\0")
    while parts and parts[-1] == b"":
        parts.pop()
    return [part.decode("utf-8", "replace") for part in parts]


def proc_exe(pid):
    try:
        return os.readlink("/proc/%d/exe" % pid)
    except OSError:
        return ""


def proc_comm(pid):
    text = read_text("/proc/%d/comm" % pid, 128)
    if text is None:
        return ""
    return text.strip()


def proc_nonroot(pid):
    text = read_text("/proc/%d/status" % pid, 8192)
    if text is None:
        return 0
    for line in text.splitlines():
        if line.startswith("Uid:"):
            parts = line.split()[1:]
            if len(parts) >= 2:
                try:
                    real_uid = int(parts[0])
                    effective_uid = int(parts[1])
                except ValueError:
                    return 0
                return 1 if real_uid != 0 and effective_uid != 0 else 0
    return 0


def proc_env_flags(pid):
    raw = read_bytes("/proc/%d/environ" % pid, 262144)
    if raw is None:
        return 0, 0
    values = {}
    for entry in raw.split(b"\0"):
        if not entry or b"=" not in entry:
            continue
        key, value = entry.split(b"=", 1)
        values[key] = value
    gomax = 1 if values.get(b"GOMAXPROCS") == b"1" else 0
    proxy_clean = 1
    for key in values:
        if key.lower() in PROXY_KEYS:
            proxy_clean = 0
            break
    return gomax, proxy_clean


def parse_identity(args):
    worker = ""
    consumer = ""
    wc = 0
    cc = 0
    index = 1
    while index < len(args):
        arg = args[index]
        if arg == "--":
            break
        if arg == "--worker":
            if index + 1 < len(args):
                worker = args[index + 1]
                wc += 1
                index += 2
                continue
            wc += 1
        elif arg.startswith("--worker="):
            worker = arg[len("--worker="):]
            wc += 1
        elif arg == "--consumer":
            if index + 1 < len(args):
                consumer = args[index + 1]
                cc += 1
                index += 2
                continue
            cc += 1
        elif arg.startswith("--consumer="):
            consumer = arg[len("--consumer="):]
            cc += 1
        index += 1
    return worker, consumer, wc, cc


def proc_info(pid, stat):
    state, ppid, start = stat
    args = proc_cmdline(pid)
    first = args[0] if args else ""
    worker, consumer, wc, cc = parse_identity(args)
    gm, px = proc_env_flags(pid)
    return {
        "pid": pid, "ppid": ppid, "start": start, "state": state,
        "first": first, "exe": proc_exe(pid), "nr": proc_nonroot(pid),
        "gm": gm, "px": px,
        "worker": worker, "consumer": consumer, "wc": wc, "cc": cc,
    }


def make_snapshot(app, sup):
    stats = all_stats()
    if sup not in stats:
        return []
    pids = sorted(pid for pid in stats if in_tree(pid, sup, stats))
    infos = {}
    for pid in pids:
        state, ppid, start = stats[pid]
        args = proc_cmdline(pid)
        first = args[0] if args else ""
        worker, consumer, wc, cc = parse_identity(args)
        gm, px = proc_env_flags(pid)
        infos[pid] = {
            "pid": pid, "ppid": ppid, "start": start, "state": state,
            "first": first, "exe": proc_exe(pid), "nr": proc_nonroot(pid),
            "gm": gm, "px": px, "worker": worker, "consumer": consumer,
            "wc": wc, "cc": cc,
        }
    lines = []
    for pid in pids:
        info = infos[pid]
        state = info["state"]
        ppid = info["ppid"]
        start = info["start"]
        exeok = 1 if (info["exe"] == app and info["first"] == app) else 0
        if pid == sup:
            lines.append("S supervisor %d %d %s %d %d %d %s %d" % (
                pid, ppid, start, info["nr"], info["gm"], info["px"], state, exeok))
            continue
        if state in ("Z", "X", "x"):
            lines.append("X zombie %d %d %s %s" % (pid, ppid, start, state))
            continue
        if ppid == sup:
            if info["exe"] != app or info["first"] != app:
                reason = "wrong-exe"
            elif info["wc"] != 1 or not info["worker"]:
                reason = "unnamed-worker" if info["wc"] == 0 else "invalid-worker"
            elif not ID_RE.match(info["worker"]):
                reason = "invalid-name"
            elif info["cc"] != 0:
                reason = "misplaced-consumer"
            else:
                lines.append("W %s %d %d %s %d %d %d %s %d" % (
                    info["worker"], pid, ppid, start, info["nr"], info["gm"],
                    info["px"], state, exeok))
                continue
            lines.append("X %s %d %d %s %s" % (reason, pid, ppid, start, state))
            continue
        parent = infos.get(ppid)
        parent_domain = (
            parent is not None
            and parent["ppid"] == sup
            and parent["state"] not in ("Z", "X", "x")
            and parent["exe"] == app
            and parent["first"] == app
            and parent["wc"] == 1
            and parent["cc"] == 0
            and parent["worker"] == "domain-events"
        )
        if parent_domain:
            if info["exe"] != app or info["first"] != app:
                reason = "wrong-exe"
            elif info["worker"] != "domain-events":
                reason = "extra-process"
            elif info["cc"] != 1 or not info["consumer"]:
                reason = "unnamed-consumer" if info["cc"] == 0 else "invalid-consumer"
            elif not ID_RE.match(info["consumer"]):
                reason = "invalid-name"
            else:
                lines.append("C %s %d %d %s %d %d %d %s %d" % (
                    info["consumer"], pid, ppid, start, info["nr"], info["gm"],
                    info["px"], state, exeok))
                continue
            lines.append("X %s %d %d %s %s" % (reason, pid, ppid, start, state))
            continue
        lines.append("X extra-process %d %d %s %s" % (pid, ppid, start, state))
    return sorted(lines)


def snapshot_errors(snapshot_path, expected_workers, expected_consumers):
    errors = []
    s_lines = []
    w_lines = []
    c_lines = []
    x_lines = []
    for line in file_lines(snapshot_path):
        parts = line.split()
        if not parts:
            continue
        role = parts[0]
        if role == "S":
            if len(parts) != 10:
                errors.append("malformed supervisor line")
            else:
                s_lines.append(parts)
        elif role == "W":
            if len(parts) != 10:
                errors.append("malformed worker line")
            else:
                w_lines.append(parts)
        elif role == "C":
            if len(parts) != 10:
                errors.append("malformed consumer line")
            else:
                c_lines.append(parts)
        elif role == "X":
            x_lines.append(" ".join(parts[1:]))
        else:
            errors.append("malformed process line")
    if len(s_lines) != 1:
        errors.append("expected 1 supervisor line, got %d" % len(s_lines))
    sup_pid = s_lines[0][2] if len(s_lines) == 1 else ""
    for parts in s_lines:
        if parts[1] != "supervisor":
            errors.append("supervisor identity mismatch")
        if parts[5] != "1":
            errors.append("supervisor is root or uid unreadable")
        if parts[6] != "1":
            errors.append("supervisor GOMAXPROCS is not 1")
        if parts[7] != "1":
            errors.append("supervisor has ambient proxy variables")
        if parts[8] in ("Z", "X", "x"):
            errors.append("supervisor state is " + parts[8])
        if parts[9] != "1":
            errors.append("supervisor executable/cmdline mismatch")
    worker_lines = {}
    for parts in w_lines:
        name = parts[1]
        if name in worker_lines:
            errors.append("duplicate worker " + name)
        worker_lines[name] = parts
    missing_w = sorted(expected_workers - set(worker_lines))
    extra_w = sorted(set(worker_lines) - expected_workers)
    if missing_w:
        errors.append("missing workers: " + " ".join(missing_w))
    if extra_w:
        errors.append("unexpected workers: " + " ".join(extra_w))
    if len(w_lines) != len(expected_workers):
        errors.append("worker count %d, expected %d" % (len(w_lines), len(expected_workers)))
    for name in sorted(worker_lines):
        parts = worker_lines[name]
        if parts[3] != sup_pid:
            errors.append("worker %s parent %s is not supervisor %s" % (name, parts[3], sup_pid))
        if parts[5] != "1":
            errors.append("worker %s is root or uid unreadable" % name)
        if parts[6] != "1":
            errors.append("worker %s GOMAXPROCS is not 1" % name)
        if parts[7] != "1":
            errors.append("worker %s has ambient proxy variables" % name)
        if parts[8] in ("Z", "X", "x"):
            errors.append("worker %s state is %s" % (name, parts[8]))
        if parts[9] != "1":
            errors.append("worker %s executable/cmdline mismatch" % name)
    domain_pid = worker_lines["domain-events"][2] if "domain-events" in worker_lines else ""
    consumer_lines = {}
    for parts in c_lines:
        name = parts[1]
        if name in consumer_lines:
            errors.append("duplicate consumer " + name)
        consumer_lines[name] = parts
    missing_c = sorted(expected_consumers - set(consumer_lines))
    extra_c = sorted(set(consumer_lines) - expected_consumers)
    if missing_c:
        errors.append("missing consumers: " + " ".join(missing_c))
    if extra_c:
        errors.append("unexpected consumers: " + " ".join(extra_c))
    if len(c_lines) != len(expected_consumers):
        errors.append("consumer count %d, expected %d" % (len(c_lines), len(expected_consumers)))
    for name in sorted(consumer_lines):
        parts = consumer_lines[name]
        if parts[3] != domain_pid:
            errors.append("consumer %s parent %s is not domain-events worker %s" % (name, parts[3], domain_pid))
        if parts[5] != "1":
            errors.append("consumer %s is root or uid unreadable" % name)
        if parts[6] != "1":
            errors.append("consumer %s GOMAXPROCS is not 1" % name)
        if parts[7] != "1":
            errors.append("consumer %s has ambient proxy variables" % name)
        if parts[8] in ("Z", "X", "x"):
            errors.append("consumer %s state is %s" % (name, parts[8]))
        if parts[9] != "1":
            errors.append("consumer %s executable/cmdline mismatch" % name)
    for extra in x_lines:
        errors.append("unexpected process in supervisor tree: " + extra)
    return errors


def safe_comm(value):
    value = (value or "").replace("\n", " ").replace("\r", " ")
    kept = []
    for ch in value:
        if 32 <= ord(ch) < 127 and ch not in "\"'":
            kept.append(ch)
        else:
            kept.append("_")
    text = "".join(kept)[:32]
    return text or "unknown"


def safe_role(worker, consumer):
    if consumer and ID_RE.match(consumer):
        return "consumer=" + consumer
    if worker and ID_RE.match(worker):
        return "worker=" + worker
    return "app"


def survivor_scan(app, captured_path):
    stats = all_stats()
    captured = {}
    if captured_path:
        for line in file_lines(captured_path):
            parts = line.split()
            if len(parts) >= 2:
                try:
                    captured[int(parts[0])] = parts[1]
                except ValueError:
                    pass
    problems = []
    seen = set()
    for pid in sorted(stats):
        state, ppid, start = stats[pid]
        if pid == os.getpid() or pid in seen:
            continue
        if pid in captured and captured[pid] == start:
            if state in ("Z", "X", "x"):
                problems.append(("captured-zombie", pid, ppid, state, start, ""))
            else:
                problems.append(("captured-survivor", pid, ppid, state, start, ""))
            seen.add(pid)
            continue
        if state in ("Z", "X", "x"):
            problems.append(("zombie", pid, ppid, state, start,
                             "comm=" + safe_comm(proc_comm(pid))))
            seen.add(pid)
            continue
        exe = proc_exe(pid)
        args = proc_cmdline(pid)
        first = args[0] if args else ""
        if exe == app or first == app or proc_comm(pid) == "cron":
            worker, consumer, wc, cc = parse_identity(args)
            problems.append(("app", pid, ppid, state, start, safe_role(worker, consumer)))
            seen.add(pid)
            continue
        envraw = read_bytes("/proc/%d/environ" % pid, 262144)
        if envraw is not None and (
            b"DIMACRON_DOMAIN_EVENTS_CHILD=1" in envraw
            or (b"CRON_SUPERVISOR=true" in envraw and b"CRON_WORKER_NAME=" in envraw)
        ):
            problems.append(("orphan", pid, ppid, state, start, "cron-env"))
            seen.add(pid)
    lines = []
    for kind, pid, ppid, state, start, extra in problems:
        rendered = "%s pid=%d ppid=%d state=%s start=%s" % (
            kind, pid, ppid, safe_comm(state), safe_comm(start))
        if extra:
            rendered += " " + extra
        lines.append(rendered)
    return problems, lines


def cmd_snapshot(argv):
    app = argv[1]
    sup = int(argv[2])
    out_path = argv[3]
    lines = make_snapshot(app, sup)
    write_text(out_path, "".join(line + "\n" for line in lines))
    return 0


def cmd_validate(argv):
    path = argv[1]
    expected_workers = set(file_lines(argv[2]))
    expected_consumers = set(file_lines(argv[3]))
    errors = snapshot_errors(path, expected_workers, expected_consumers)
    if errors:
        for line in errors[:12]:
            err(line + "\n")
        if len(errors) > 12:
            err("... %d more validation issues\n" % (len(errors) - 12))
        return 1
    return 0


def cmd_emit_log(argv):
    path = argv[1]
    max_bytes = int(argv[2]) if len(argv) > 2 else 6000
    max_lines = int(argv[3]) if len(argv) > 3 else 90
    out(sanitize_log_file(path, max_bytes, max_lines) + "\n")
    return 0


def cmd_diagnose(argv):
    opts = {}
    index = 1
    while index < len(argv):
        key = argv[index]
        if key.startswith("--") and index + 1 < len(argv):
            opts[key] = argv[index + 1]
            index += 2
        else:
            index += 1
    label = opts.get("--label", "diagnostics")
    snapshot_path = opts.get("--snapshot", "")
    log_path = opts.get("--log", "")
    app = opts.get("--app", "/app/cron")
    expected_workers = set(file_lines(opts.get("--workers", "")))
    expected_consumers = set(file_lines(opts.get("--consumers", "")))
    snapshot_lines = file_lines(snapshot_path) if snapshot_path else []
    worker_names = []
    consumer_names = []
    x_lines = []
    for line in snapshot_lines:
        parts = line.split()
        if not parts:
            continue
        if parts[0] == "W" and len(parts) > 1:
            worker_names.append(parts[1])
        elif parts[0] == "C" and len(parts) > 1:
            consumer_names.append(parts[1])
        elif parts[0] == "X":
            x_lines.append(line)
    missing_w = sorted(expected_workers - set(worker_names))
    missing_c = sorted(expected_consumers - set(consumer_names))
    sections = []
    sections.append("--- diagnostics: %s ---" % sanitize_line(str(label)))
    sections.append(
        "expected %d workers + %d consumers; observed %d workers + %d consumers" % (
            len(expected_workers), len(expected_consumers),
            len(worker_names), len(consumer_names)))
    sections.append("missing workers: " + (" ".join(missing_w) if missing_w else "none"))
    sections.append("missing consumers: " + (" ".join(missing_c) if missing_c else "none"))
    contract_errors = snapshot_errors(snapshot_path, expected_workers, expected_consumers) if snapshot_path else ["no snapshot"]
    if contract_errors:
        sections.append("tree validation: " + " | ".join(contract_errors[:12]))
        if len(contract_errors) > 12:
            sections.append("tree validation: ... %d more issues" % (len(contract_errors) - 12))
    non_x = [line for line in snapshot_lines if not line.startswith("X ")]
    preview = (x_lines[:20] + non_x)[:70]
    sections.append("process tree snapshot (bounded):")
    if preview:
        for line in preview:
            sections.append("  " + sanitize_line(line))
    else:
        sections.append("  [no tree: supervisor tree absent or empty]")
    if len(snapshot_lines) > len(preview):
        sections.append("  ... %d snapshot lines omitted" % (len(snapshot_lines) - len(preview)))
    problems, problem_lines = survivor_scan(app, None)
    if problems:
        sections.append("global app/zombie/orphan scan:")
        for line in problem_lines[:30]:
            sections.append("  " + sanitize_line(line))
        if len(problem_lines) > 30:
            sections.append("  ... %d more processes omitted" % (len(problem_lines) - 30))
    if log_path and os.path.isfile(log_path):
        sections.append("log excerpt (bounded, sanitized):")
        sections.append(sanitize_log_file(log_path, 6000, 90))
    text = "\n".join(sections) + "\n"
    max_total = int(opts.get("--max-bytes", "14000"))
    out(clip_utf8(text, max_total))
    return 0


def cmd_survivors(argv):
    app = "/app/cron"
    captured = ""
    index = 1
    while index < len(argv):
        if argv[index] == "--app" and index + 1 < len(argv):
            app = argv[index + 1]
            index += 2
        elif argv[index] == "--captured" and index + 1 < len(argv):
            captured = argv[index + 1]
            index += 2
        else:
            index += 1
    problems, lines = survivor_scan(app, captured or None)
    if problems:
        for line in lines[:80]:
            out(line + "\n")
        if len(lines) > 80:
            out("... %d processes omitted\n" % (len(lines) - 80))
        return 1
    return 0


def cmd_tree_pids(argv):
    sup = int(argv[1])
    out_path = argv[2]
    stats = all_stats()
    lines = []
    if sup in stats:
        for pid in sorted(stats):
            if in_tree(pid, sup, stats):
                lines.append("%d %s" % (pid, stats[pid][2]))
    write_text(out_path, "".join(line + "\n" for line in lines))
    return 0


def read_pid_starts(path):
    records = set()
    if not path:
        return []
    for line in file_lines(path):
        parts = line.split()
        if len(parts) < 2:
            continue
        if not parts[0].isdigit() or not parts[1].isdigit():
            continue
        records.add((int(parts[0]), parts[1]))
    return sorted(records)


def valid_cron_identity(pid, start, app):
    if pid <= 1 or pid == os.getpid() or pid == os.getppid():
        return False
    value = parse_stat(pid)
    if value is None:
        return False
    state, _ppid, live_start = value
    if state in ("Z", "X", "x") or live_start != start:
        return False
    if proc_exe(pid) != app:
        return False
    if not proc_nonroot(pid):
        return False
    args = proc_cmdline(pid)
    if not args or args[0] != app:
        return False
    worker, consumer, wc, cc = parse_identity(args)
    if wc == 0 and cc == 0:
        pass
    elif cc == 0 and wc == 1 and worker and ID_RE.match(worker):
        pass
    elif wc == 1 and worker == "domain-events" and cc == 1 and consumer and ID_RE.match(consumer):
        pass
    else:
        return False
    gm, px = proc_env_flags(pid)
    return gm == 1 and px == 1


def cmd_owned_pids(argv):
    app = argv[2]
    for pid, start in read_pid_starts(argv[1]):
        if valid_cron_identity(pid, start, app):
            out("%d %s\n" % (pid, start))
    return 0


def stop_tree_collect(root, app, owned_path):
    candidates = {}
    stats = all_stats()
    if root in stats:
        for pid in sorted(stats):
            if pid in (os.getpid(), os.getppid()):
                continue
            if in_tree(pid, root, stats):
                state, _ppid, start = stats[pid]
                if state not in ("Z", "X", "x"):
                    candidates[pid] = ("local", start)
    for pid, start in read_pid_starts(owned_path):
        if valid_cron_identity(pid, start, app):
            candidates[pid] = ("cron", start)
    return candidates


def stop_tree_alive(pid, kind, start, app):
    if pid <= 1 or pid in (os.getpid(), os.getppid()):
        return False
    if kind == "cron":
        return valid_cron_identity(pid, start, app)
    value = parse_stat(pid)
    if value is None:
        return False
    state, _ppid, live_start = value
    return state not in ("Z", "X", "x") and live_start == start


def stop_tree_signal(candidates, sig, app):
    for pid in sorted(candidates, reverse=True):
        kind, start = candidates[pid]
        if not stop_tree_alive(pid, kind, start, app):
            continue
        try:
            os.kill(pid, sig)
        except OSError:
            pass


def cmd_stop_tree(argv):
    try:
        root = int(argv[1])
    except (IndexError, ValueError):
        return 0
    app = argv[2] if len(argv) > 2 else "/app/cron"
    owned_path = argv[3] if len(argv) > 3 else ""
    if root <= 1 or root in (os.getpid(), os.getppid()):
        return 0
    candidates = stop_tree_collect(root, app, owned_path)
    if not candidates:
        return 0
    stop_tree_signal(candidates, signal.SIGTERM, app)
    for _ in range(8):
        fresh = stop_tree_collect(root, app, owned_path)
        for pid, info in fresh.items():
            if pid not in candidates:
                candidates[pid] = info
                if stop_tree_alive(pid, info[0], info[1], app):
                    try:
                        os.kill(pid, signal.SIGTERM)
                    except OSError:
                        pass
        if not any(stop_tree_alive(pid, kind, start, app)
                   for pid, (kind, start) in candidates.items()):
            break
        time.sleep(0.25)
    fresh = stop_tree_collect(root, app, owned_path)
    candidates.update(fresh)
    stop_tree_signal(candidates, signal.SIGKILL, app)
    return 0


def find_cgroup_dir():
    candidates = []
    for cgfile in ("/proc/self/cgroup", "/proc/1/cgroup"):
        text = read_text(cgfile, 8192)
        if not text:
            continue
        for line in text.splitlines():
            parts = line.split(":", 2)
            if len(parts) != 3:
                continue
            _, controllers, path = parts
            rel = path.lstrip("/")
            if controllers == "":
                for base in ("/sys/fs/cgroup",):
                    candidates.append(os.path.join(base, rel) if rel else base)
                    candidates.append(base)
            elif "pids" in controllers.split(","):
                for base in ("/sys/fs/cgroup/pids", "/sys/fs/cgroup"):
                    candidates.append(os.path.join(base, rel) if rel else base)
    candidates.append("/sys/fs/cgroup")
    seen = set()
    for candidate in candidates:
        norm = os.path.normpath(candidate)
        if norm in seen:
            continue
        seen.add(norm)
        if (os.path.isfile(os.path.join(norm, "pids.current"))
                and os.path.isfile(os.path.join(norm, "pids.max"))):
            return norm
    return None


def read_cgroup_int(path):
    text = read_text(path, 256)
    if text is None:
        return None
    try:
        return int(text.strip())
    except ValueError:
        return None


def cgroup_events_max(directory):
    for name in ("pids.events", "pids.events.local"):
        text = read_text(os.path.join(directory, name), 4096)
        if text is None:
            continue
        for line in text.splitlines():
            parts = line.split()
            if len(parts) >= 2 and parts[0] == "max":
                try:
                    return int(parts[1])
                except ValueError:
                    return None
        return 0
    return None


def cmd_cgroup(argv):
    state_path = argv[1]
    label = argv[2]
    final = len(argv) > 3 and argv[3] == "final"
    quiet = len(argv) > 3 and argv[3] == "quiet"
    directory = find_cgroup_dir()
    if directory is None:
        err("FAIL: cgroup pids controller files not readable (pids.current/pids.max not found)\n")
        return 1
    current = read_cgroup_int(os.path.join(directory, "pids.current"))
    if current is None:
        err("FAIL: cgroup %s: pids.current is unreadable\n" % label)
        return 1
    max_text = read_text(os.path.join(directory, "pids.max"), 256)
    if max_text is None or not max_text.strip():
        err("FAIL: cgroup %s: pids.max is unreadable\n" % label)
        return 1
    max_text = max_text.strip()
    limit = None
    if max_text != "max":
        try:
            limit = int(max_text)
        except ValueError:
            err("FAIL: cgroup %s: pids.max has an invalid value\n" % label)
            return 1
    events_max = cgroup_events_max(directory)
    if events_max is None:
        err("FAIL: cgroup %s: pids.events is unreadable\n" % label)
        return 1
    tasks_text = read_text(os.path.join(directory, "tasks"), 1024 * 1024)
    if tasks_text is not None:
        tasks_current = sum(1 for line in tasks_text.splitlines() if line.strip())
    else:
        tasks_current = current
    peak_file = read_cgroup_int(os.path.join(directory, "pids.peak"))
    previous_peak = 0
    if state_path:
        try:
            state_text = read_text(state_path, 256)
            if state_text:
                previous_peak = int(state_text.strip())
        except (OSError, ValueError):
            previous_peak = 0
    peak = max(previous_peak, current, tasks_current, peak_file or 0)
    if state_path:
        try:
            write_text(state_path, str(peak) + "\n")
        except OSError:
            pass
    if events_max > 0:
        err("FAIL: cgroup %s: pids limit failures events_max=%d current=%d peak=%d limit=%s\n" % (
            label, events_max, current, peak, max_text))
        return 1
    if limit is not None:
        if limit <= 0 or current > limit:
            err("FAIL: cgroup %s: tasks current=%d exceed limit=%s\n" % (label, current, max_text))
            return 1
        if peak >= limit:
            err("FAIL: cgroup %s: tasks peak=%d reached limit=%s\n" % (label, peak, max_text))
            return 1
    if not quiet:
        out("ok cgroup %s: tasks current=%d peak=%d limit=%s events_max=0%s\n" % (
            label, current, peak, max_text, " final" if final else ""))
    return 0


def cmd_redis_flush():
    host = os.environ.get("DRAGONFLY_HOST", "")
    port = os.environ.get("DRAGONFLY_PORT", "") or "6379"
    username = os.environ.get("DRAGONFLY_USERNAME", "").strip()
    password = os.environ.get("DRAGONFLY_PASSWORD", "")
    if host != "redis" or port != "6379" or username or password:
        err("refusing FLUSHDB: requires disposable redis:6379 without credentials\n")
        return 1
    try:
        connection = socket.create_connection(("redis", 6379), timeout=5)
        connection.settimeout(5)
        connection.sendall(b"*1\r\n$7\r\nFLUSHDB\r\n")
        response = connection.recv(4096)
        connection.close()
    except OSError:
        err("disposable redis FLUSHDB connection failed\n")
        return 1
    if not response.startswith(b"+OK"):
        err("disposable redis FLUSHDB returned an unexpected response\n")
        return 1
    return 0


def cmd_check_supervisor_log(argv):
    path = argv[1]
    mode = argv[2]
    expected = set(file_lines(argv[3]))
    disabled_expected = set() if argv[4] == "-" else set(file_lines(argv[4]))
    failed_worker = "" if argv[5] == "-" else argv[5]
    errors = []
    starting_events = []
    starts = []
    exits = []
    disabled_logs = []
    failed_logs = []
    text = read_text(path, 8 * 1024 * 1024) or ""
    for raw_line in text.splitlines():
        line = raw_line.strip()
        if not line.startswith("{"):
            continue
        try:
            obj = json.loads(line)
        except Exception:
            continue
        if not isinstance(obj, dict):
            continue
        data = obj.get("data")
        if not isinstance(data, dict):
            continue
        message = data.get("message")
        if message == "Starting cron supervisor":
            starting_events.append(data)
        elif message == "Started cron worker process":
            starts.append(data)
        elif message == "Cron worker process exited":
            exits.append(data)
        elif message == "Cron worker disabled; not starting":
            disabled_logs.append(data)
        elif message == "Cron worker process failed":
            failed_logs.append(data)
    if mode == "dry-run":
        expected_started = expected
        expected_disabled = set()
        expected_mode = "normal"
        expected_dry = True
        failed_worker = ""
    elif mode == "once-ok":
        expected_started = expected - disabled_expected
        expected_disabled = set(disabled_expected)
        expected_mode = "once"
        expected_dry = False
        failed_worker = ""
    elif mode == "once-fail":
        expected_started = expected
        expected_disabled = set()
        expected_mode = "once"
        expected_dry = True
        if failed_worker not in expected:
            errors.append("failure worker is not in expected set")
    else:
        errors.append("unknown supervisor log mode")
        expected_started = expected
        expected_disabled = set()
        expected_mode = ""
        expected_dry = False
    if len(starting_events) != 1:
        errors.append("expected one supervisor start log, got %d" % len(starting_events))
    else:
        starting = starting_events[0]
        if starting.get("mode") != expected_mode:
            errors.append("supervisor mode %r, expected %r" % (starting.get("mode"), expected_mode))
        if bool(starting.get("dryRun")) != expected_dry:
            errors.append("supervisor dryRun %r, expected %r" % (starting.get("dryRun"), expected_dry))
        listed = starting.get("workers")
        if not isinstance(listed, list) or len(listed) != len(expected_started) or set(str(item) for item in listed) != expected_started:
            errors.append("supervisor workers list does not match expected enabled workers")
    start_names = [str(item.get("name", "")) for item in starts]
    start_counts = Counter(start_names)
    if len(start_names) != len(expected_started):
        errors.append("started %d workers, expected %d" % (len(start_names), len(expected_started)))
    for name in sorted(expected_started):
        count = start_counts.get(name, 0)
        if count != 1:
            errors.append("worker %s started %d times" % (name, count))
    for name in sorted(start_counts):
        if name not in expected_started:
            errors.append("unexpected worker started: " + name)
    disabled_names = [str(item.get("name", "")) for item in disabled_logs]
    disabled_counts = Counter(disabled_names)
    if len(disabled_names) != len(expected_disabled):
        errors.append("disabled log count %d, expected %d" % (len(disabled_names), len(expected_disabled)))
    for name in sorted(expected_disabled):
        count = disabled_counts.get(name, 0)
        if count != 1:
            errors.append("disabled worker %s logged %d times" % (name, count))
    for name in sorted(disabled_counts):
        if name not in expected_disabled:
            errors.append("unexpected disabled worker: " + name)
    exit_names = [str(item.get("name", "")) for item in exits]
    exit_counts = Counter(exit_names)
    exit_map = {}
    for item in exits:
        exit_map.setdefault(str(item.get("name", "")), []).append(item)
    if len(exit_names) != len(expected_started):
        errors.append("exit log count %d, expected %d" % (len(exit_names), len(expected_started)))
    for name in sorted(expected_started):
        entries = exit_map.get(name, [])
        if len(entries) != 1:
            errors.append("worker %s exit log count %d" % (name, len(entries)))
            continue
        data = entries[0]
        code = data.get("code")
        if isinstance(code, bool) or not isinstance(code, int):
            errors.append("worker %s exit code missing" % name)
            continue
        if data.get("signal") not in (None, ""):
            errors.append("worker %s exited by signal" % name)
        if data.get("restarting") is not False:
            errors.append("worker %s exit restarting=%r" % (name, data.get("restarting")))
        if failed_worker and name == failed_worker:
            if code == 0:
                errors.append("worker %s unexpectedly exited 0" % name)
        elif code != 0:
            errors.append("worker %s exited with code %d" % (name, code))
    for name in sorted(set(exit_names) - expected_started):
        errors.append("unexpected worker exit: " + name)
    if mode != "once-fail" and failed_logs:
        errors.append("worker failure log present")
    for item in failed_logs:
        name = str(item.get("name", ""))
        if mode == "once-fail" and name != failed_worker:
            errors.append("unexpected worker failure log for " + name)
    if errors:
        for line in errors[:12]:
            err("supervisor log check: " + sanitize_line(line) + "\n")
        if len(errors) > 12:
            err("supervisor log check: ... %d more issues\n" % (len(errors) - 12))
        return 1
    return 0


def main():
    args = sys.argv[1:]
    if not args:
        err("missing support command\n")
        return 2
    command = args[0]
    try:
        if command == "snapshot":
            return cmd_snapshot(args)
        if command == "validate":
            return cmd_validate(args)
        if command == "emit-log":
            return cmd_emit_log(args)
        if command == "diagnose":
            return cmd_diagnose(args)
        if command == "survivors":
            return cmd_survivors(args)
        if command == "tree-pids":
            return cmd_tree_pids(args)
        if command == "owned-pids":
            return cmd_owned_pids(args)
        if command == "stop-tree":
            return cmd_stop_tree(args)
        if command == "cgroup":
            return cmd_cgroup(args)
        if command == "redis-flush":
            return cmd_redis_flush()
        if command == "check-supervisor-log":
            return cmd_check_supervisor_log(args)
    except Exception as exc:
        err("support command %s failed: %s\n" % (command, type(exc).__name__))
        return 2
    err("unknown support command\n")
    return 2


if __name__ == "__main__":
    sys.exit(main())
PY

for name in $EXPECTED_WORKERS; do
  printf '%s\n' "$name"
done | LC_ALL=C sort > "$WORK/expected.workers"
for name in $EXPECTED_CONSUMERS; do
  printf '%s\n' "$name"
done | LC_ALL=C sort > "$WORK/expected.consumers"
for name in $OPTIONAL_WORKERS; do
  printf '%s\n' "$name"
done | LC_ALL=C sort > "$WORK/expected.disabled"
expected_count=$(wc -l < "$WORK/expected.workers" | tr -d ' ')
consumer_count=$(wc -l < "$WORK/expected.consumers" | tr -d ' ')
disabled_count=$(wc -l < "$WORK/expected.disabled" | tr -d ' ')
if [ "$expected_count" != "$WORKER_COUNT" ]; then
  fail "internal expected worker list has $expected_count names, expected $WORKER_COUNT"
fi
if [ "$consumer_count" != "$CONSUMER_COUNT" ]; then
  fail "internal expected consumer list has $consumer_count names, expected $CONSUMER_COUNT"
fi
if [ "$disabled_count" != "8" ]; then
  fail "internal optional worker list has $disabled_count names, expected 8"
fi
unique_count=$(LC_ALL=C sort -u "$WORK/expected.workers" | wc -l | tr -d ' ')
if [ "$unique_count" != "$WORKER_COUNT" ]; then
  fail "internal expected worker list contains duplicates"
fi
unique_consumers=$(LC_ALL=C sort -u "$WORK/expected.consumers" | wc -l | tr -d ' ')
if [ "$unique_consumers" != "$CONSUMER_COUNT" ]; then
  fail "internal expected consumer list contains duplicates"
fi
ONCE_WORKER_COUNT=$((WORKER_COUNT - disabled_count))

snapshot_tree() {
  if python3 "$WORK/support.py" snapshot "$APP" "${SUP_PID:-0}" "$1"; then
    record_snapshot_ownership "$1"
  else
    return 1
  fi
}

validate_snapshot() {
  python3 "$WORK/support.py" validate "$1" "$WORK/expected.workers" "$WORK/expected.consumers"
}

cgroup_check() {
  cc_label=$1
  cc_mode=${2:-}
  if ! python3 "$WORK/support.py" cgroup "$WORK/cgroup.state" "$cc_label" "$cc_mode"; then
    fail "cgroup pids/tasks check failed at $cc_label"
  fi
}

emit_sanitized() {
  es_label=$1
  es_file=$2
  es_bytes=${3:-6000}
  es_lines=${4:-90}
  printf '%s\n' "--- $es_label (bounded, sanitized) ---" >&2
  if [ -f "$es_file" ]; then
    if ! python3 "$WORK/support.py" emit-log "$es_file" "$es_bytes" "$es_lines" >&2 2>&1; then
      printf '%s\n' "[log sanitization unavailable]" >&2
    fi
  else
    printf '%s\n' "[missing diagnostic file]" >&2
  fi
}

diagnose() {
  dg_label=$1
  dg_snap=${2:-}
  dg_log=${3:-${SUP_LOG:-}}
  if [ -z "$dg_snap" ]; then
    dg_snap="$WORK/diag.$dg_label.snap"
    snapshot_tree "$dg_snap" >/dev/null 2>&1 || : > "$dg_snap"
  fi
  python3 "$WORK/support.py" diagnose \
    --label "$dg_label" --sup "${SUP_PID:-0}" --app "$APP" \
    --snapshot "$dg_snap" --log "$dg_log" \
    --workers "$WORK/expected.workers" --consumers "$WORK/expected.consumers" \
    --max-bytes 14000 >&2 2>&1 || true
}

run_bounded() {
  rb_limit=$1
  rb_outfile=$2
  shift 2
  "$@" </dev/null >"$rb_outfile" 2>&1 &
  rb_child=$!
  ACTIVE_PID=$rb_child
  rb_deadline=$(( $(now) + rb_limit ))
  rb_loops=0
  while proc_alive "$rb_child"; do
    if [ "$(now)" -ge "$rb_deadline" ]; then
      force_stop_tree "$rb_child"
      if wait "$rb_child" 2>/dev/null; then
        :
      else
        :
      fi
      ACTIVE_PID=''
      return 124
    fi
    if [ "$rb_loops" -lt 40 ]; then
      sleep 0.05
    else
      sleep 0.25
    fi
    rb_loops=$((rb_loops + 1))
  done
  if wait "$rb_child"; then
    rb_status=0
  else
    rb_status=$?
  fi
  ACTIVE_PID=''
  return "$rb_status"
}

verify_runner_nonroot() {
  vr_uid=$(id -u 2>/dev/null || true)
  if [ -z "$vr_uid" ]; then
    fail "cannot determine check runner uid"
  fi
  if [ "$vr_uid" = "0" ]; then
    fail "check must run as a non-root user"
  fi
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

verify_no_default_egress() {
  if [ ! -r /proc/net/route ]; then
    fail "cannot read /proc/net/route for local default-route check"
  fi
  n4_iface=$(awk 'NR > 1 && $2 == "00000000" && $8 == "00000000" && $1 != "lo" { print $1; exit }' /proc/net/route 2>/dev/null || true)
  if [ -n "$n4_iface" ]; then
    fail "non-loopback IPv4 default egress route present on $n4_iface"
  fi
  if [ -e /proc/net/ipv6_route ]; then
    if [ ! -r /proc/net/ipv6_route ]; then
      fail "cannot read /proc/net/ipv6_route for local default-route check"
    fi
    n6_iface=$(awk '$1 == "00000000000000000000000000000000" && $2 == "00" && $10 != "lo" { print $10; exit }' /proc/net/ipv6_route 2>/dev/null || true)
    if [ -n "$n6_iface" ]; then
      fail "non-loopback IPv6 default egress route present on $n6_iface"
    fi
  fi
  printf 'ok network: no non-loopback default egress route in local /proc route tables (local proc check; does not establish absence of blocked attempts)\n'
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
  while [ "$ss_tries" -lt 20 ]; do
    if proc_alive "$SUP_PID"; then
      ss_started=1
      break
    fi
    sleep 0.25
    ss_tries=$((ss_tries + 1))
  done
  if [ "$ss_started" -ne 1 ]; then
    if wait "$SUP_PID" 2>/dev/null; then
      :
    else
      :
    fi
    snapshot_tree "$WORK/diag.$ss_label.snap" >/dev/null 2>&1 || : > "$WORK/diag.$ss_label.snap"
    SUP_PID=''
    diagnose "$ss_label" "$WORK/diag.$ss_label.snap" "$SUP_LOG" || true
    fail "lab supervisor $ss_label did not stay running"
  fi
  verify_supervisor
  ss_start=$(proc_start "$SUP_PID" 2>/dev/null || true)
  if [ -n "$ss_start" ]; then
    printf '%s %s\n' "$SUP_PID" "$ss_start" > "$WORK/owned.start.$$"
    record_owned_lines "$SUP_PID" "$WORK/owned.start.$$"
    rm -f "$WORK/owned.start.$$"
  fi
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
      snapshot_tree "$WORK/diag.$ws_label.snap" >/dev/null 2>&1 || : > "$WORK/diag.$ws_label.snap"
      diagnose "$ws_label" "$WORK/diag.$ws_label.snap" "${SUP_LOG:-}" || true
      fail "$ws_label: lab supervisor exited before workers were stable"
    fi
    python3 "$WORK/support.py" cgroup "$WORK/cgroup.state" "$ws_label" quiet >/dev/null 2>&1 || true
    snapshot_tree "$ws_a"
    if validate_snapshot "$ws_a" >/dev/null 2>"$WORK/validate.$ws_label.err"; then
      sleep "$STABILITY_INTERVAL"
      if ! proc_alive "${SUP_PID:-0}"; then
        snapshot_tree "$WORK/diag.$ws_label.snap" >/dev/null 2>&1 || : > "$WORK/diag.$ws_label.snap"
        diagnose "$ws_label" "$WORK/diag.$ws_label.snap" "${SUP_LOG:-}" || true
        fail "$ws_label: lab supervisor exited during stability wait"
      fi
      snapshot_tree "$ws_b"
      if cmp -s "$ws_a" "$ws_b" && validate_snapshot "$ws_b" >/dev/null 2>"$WORK/validate.$ws_label.err"; then
        return 0
      fi
    else
      sleep 0.25
    fi
  done
  snapshot_tree "$WORK/diag.$ws_label.snap" >/dev/null 2>&1 || : > "$WORK/diag.$ws_label.snap"
  diagnose "$ws_label" "$WORK/diag.$ws_label.snap" "${SUP_LOG:-}" || true
  fail "$ws_label: expected $WORKER_COUNT workers, $CONSUMER_COUNT consumers, non-root GOMAXPROCS=1 stable PIDs"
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
  snapshot_tree "$rs_before"
  if ! validate_snapshot "$rs_before" >/dev/null 2>"$WORK/validate.restart.before.err"; then
    diagnose "restart-before" "$rs_before" "${SUP_LOG:-}" || true
    fail "restart: supervisor tree is invalid before restart"
  fi
  rs_old_count=$(awk -v worker="$RESTART_WORKER" '$1 == "W" && $2 == worker { n++ } END { print n + 0 }' "$rs_before")
  if [ "$rs_old_count" != "1" ]; then
    diagnose "restart-before" "$rs_before" "${SUP_LOG:-}" || true
    fail "restart: expected one $RESTART_WORKER child, got $rs_old_count"
  fi
  rs_old_line=$(awk -v worker="$RESTART_WORKER" '$1 == "W" && $2 == worker { print; exit }' "$rs_before")
  rs_old_pid=$(printf '%s\n' "$rs_old_line" | awk '{ print $3 }')
  rs_old_start=$(printf '%s\n' "$rs_old_line" | awk '{ print $5 }')
  if [ -z "$rs_old_pid" ] || [ -z "$rs_old_start" ]; then
    diagnose "restart-before" "$rs_before" "${SUP_LOG:-}" || true
    fail "restart: missing PID/start for $RESTART_WORKER"
  fi
  rs_ppid=$(proc_ppid "$rs_old_pid" || true)
  if [ "$rs_ppid" != "$SUP_PID" ]; then
    diagnose "restart-before" "$rs_before" "${SUP_LOG:-}" || true
    fail "restart: refusing to signal PID $rs_old_pid not owned by the lab supervisor"
  fi
  rs_exe=$(readlink "/proc/$rs_old_pid/exe" 2>/dev/null || true)
  if [ "$rs_exe" != "$APP" ]; then
    diagnose "restart-before" "$rs_before" "${SUP_LOG:-}" || true
    fail "restart: PID $rs_old_pid does not run $APP"
  fi
  if ! cmdline_has_restart_worker "$rs_old_pid"; then
    diagnose "restart-before" "$rs_before" "${SUP_LOG:-}" || true
    fail "restart: PID $rs_old_pid is not worker $RESTART_WORKER"
  fi
  if [ "$(proc_start "$rs_old_pid" 2>/dev/null || true)" != "$rs_old_start" ]; then
    diagnose "restart-before" "$rs_before" "${SUP_LOG:-}" || true
    fail "restart: PID $rs_old_pid start tick changed before signal"
  fi
  safe_signal "$rs_old_pid" KILL

  rs_deadline=$(( $(now) + RESTART_WAIT ))
  if [ "$rs_deadline" -gt "$DEADLINE" ]; then
    rs_deadline=$DEADLINE
  fi
  rs_restarted=0
  rs_new_pid=''
  rs_after="$WORK/restart.after"
  while [ "$(now)" -le "$rs_deadline" ]; do
    if ! proc_alive "$SUP_PID"; then
      snapshot_tree "$WORK/diag.restart.snap" >/dev/null 2>&1 || : > "$WORK/diag.restart.snap"
      diagnose "restart" "$WORK/diag.restart.snap" "${SUP_LOG:-}" || true
      fail "restart: lab supervisor exited while waiting for $RESTART_WORKER"
    fi
    python3 "$WORK/support.py" cgroup "$WORK/cgroup.state" restart quiet >/dev/null 2>&1 || true
    snapshot_tree "$rs_after"
    if validate_snapshot "$rs_after" >/dev/null 2>"$WORK/validate.restart.after.err"; then
      rs_new_count=$(awk -v worker="$RESTART_WORKER" '$1 == "W" && $2 == worker { n++ } END { print n + 0 }' "$rs_after")
      if [ "$rs_new_count" = "1" ]; then
        rs_new_line=$(awk -v worker="$RESTART_WORKER" '$1 == "W" && $2 == worker { print; exit }' "$rs_after")
        rs_new_pid=$(printf '%s\n' "$rs_new_line" | awk '{ print $3 }')
        rs_new_start=$(printf '%s\n' "$rs_new_line" | awk '{ print $5 }')
        if [ -n "$rs_new_pid" ] && { [ "$rs_new_pid" != "$rs_old_pid" ] || [ "$rs_new_start" != "$rs_old_start" ]; }; then
          LC_ALL=C awk -v worker="$RESTART_WORKER" '$1 == "W" && $2 == worker { next } { print }' "$rs_before" > "$WORK/restart.others.before"
          LC_ALL=C awk -v worker="$RESTART_WORKER" '$1 == "W" && $2 == worker { next } { print }' "$rs_after" > "$WORK/restart.others.after"
          if cmp -s "$WORK/restart.others.before" "$WORK/restart.others.after"; then
            rs_restarted=1
            break
          fi
        fi
      fi
    fi
    sleep 0.2
  done
  if [ "$rs_restarted" -ne 1 ]; then
    snapshot_tree "$WORK/diag.restart.snap" >/dev/null 2>&1 || : > "$WORK/diag.restart.snap"
    diagnose "restart" "$WORK/diag.restart.snap" "${SUP_LOG:-}" || true
    fail "restart: $RESTART_WORKER did not get a new PID/start while every other worker and consumer stayed preserved"
  fi
  wait_stable restart-stable "$RESTART_WAIT"
  rs_final="$WORK/restart.final"
  snapshot_tree "$rs_final"
  if ! validate_snapshot "$rs_final" >/dev/null 2>"$WORK/validate.restart.final.err"; then
    diagnose "restart-final" "$rs_final" "${SUP_LOG:-}" || true
    fail "restart: supervisor tree became invalid after restart stability wait"
  fi
  rs_final_count=$(awk -v worker="$RESTART_WORKER" '$1 == "W" && $2 == worker { n++ } END { print n + 0 }' "$rs_final")
  if [ "$rs_final_count" != "1" ]; then
    diagnose "restart-final" "$rs_final" "${SUP_LOG:-}" || true
    fail "restart: expected one $RESTART_WORKER child after restart stabilized"
  fi
  rs_final_line=$(awk -v worker="$RESTART_WORKER" '$1 == "W" && $2 == worker { print; exit }' "$rs_final")
  rs_final_pid=$(printf '%s\n' "$rs_final_line" | awk '{ print $3 }')
  if [ "$rs_final_pid" != "$rs_new_pid" ] || [ "$rs_final_pid" = "$rs_old_pid" ]; then
    diagnose "restart-final" "$rs_final" "${SUP_LOG:-}" || true
    fail "restart: $RESTART_WORKER PID changed unexpectedly after stability wait"
  fi
  LC_ALL=C awk -v worker="$RESTART_WORKER" '$1 == "W" && $2 == worker { next } { print }' "$rs_final" > "$WORK/restart.others.final"
  if ! cmp -s "$WORK/restart.others.before" "$WORK/restart.others.final"; then
    diagnose "restart-final" "$rs_final" "${SUP_LOG:-}" || true
    fail "restart: other child worker/consumer PIDs or start ticks were not preserved"
  fi
  if proc_exists "$rs_old_pid"; then
    diagnose "restart-final" "$rs_final" "${SUP_LOG:-}" || true
    fail "restart: old $RESTART_WORKER PID $rs_old_pid still exists (including zombie)"
  fi
  verify_supervisor
  cgroup_check "restart"
  printf 'ok restart: %s restarted as PID %s while %s other workers and %s consumers were preserved\n' \
    "$RESTART_WORKER" "$rs_final_pid" "$((WORKER_COUNT - 1))" "$CONSUMER_COUNT"
}

verify_no_surviving_app() {
  ns_label=$1
  ns_captured=${2:-}
  ns_out="$WORK/survivors.$ns_label"
  if [ -n "$ns_captured" ]; then
    if ! python3 "$WORK/support.py" survivors --app "$APP" --captured "$ns_captured" >"$ns_out" 2>&1; then
      printf '%s\n' "--- survivors after $ns_label (bounded) ---" >&2
      head -c 4096 "$ns_out" >&2 || true
      printf '\n' >&2
      fail "surviving processes or zombies after $ns_label"
    fi
  else
    if ! python3 "$WORK/support.py" survivors --app "$APP" >"$ns_out" 2>&1; then
      printf '%s\n' "--- survivors after $ns_label (bounded) ---" >&2
      head -c 4096 "$ns_out" >&2 || true
      printf '\n' >&2
      fail "surviving processes or zombies after $ns_label"
    fi
  fi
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
  python3 "$WORK/support.py" tree-pids "$sg_pid" "$sg_tree"
  record_owned_lines "$sg_pid" "$sg_tree"
  sg_tree_count=$(wc -l < "$sg_tree" | tr -d ' ')
  sg_expected=$((WORKER_COUNT + CONSUMER_COUNT + 1))
  if [ "$sg_tree_count" != "$sg_expected" ]; then
    snapshot_tree "$WORK/diag.shutdown.$sg_label.snap" >/dev/null 2>&1 || : > "$WORK/diag.shutdown.$sg_label.snap"
    diagnose "shutdown-$sg_label" "$WORK/diag.shutdown.$sg_label.snap" "${SUP_LOG:-}" || true
    fail "$sg_label: expected $sg_expected process tree entries before SIGTERM, got $sg_tree_count"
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
    sleep 0.25
  done
  if [ "$sg_stopped" -ne 1 ]; then
    snapshot_tree "$WORK/diag.shutdown.$sg_label.snap" >/dev/null 2>&1 || : > "$WORK/diag.shutdown.$sg_label.snap"
    diagnose "shutdown-$sg_label" "$WORK/diag.shutdown.$sg_label.snap" "${SUP_LOG:-}" || true
    force_stop_tree "$sg_pid"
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
    snapshot_tree "$WORK/diag.shutdown.$sg_label.status.snap" >/dev/null 2>&1 || : > "$WORK/diag.shutdown.$sg_label.status.snap"
    diagnose "shutdown-$sg_label-status" "$WORK/diag.shutdown.$sg_label.status.snap" "${SUP_LOG:-}" || true
    kill_owned_file "$sg_tree" KILL
    fail "$sg_label: supervisor exited with status $sg_status after SIGTERM"
  fi
  if ! python3 "$WORK/support.py" survivors --app "$APP" --captured "$sg_tree" >"$WORK/survivors.$sg_label" 2>&1; then
    printf '%s\n' "--- survivors after $sg_label SIGTERM (bounded) ---" >&2
    head -c 4096 "$WORK/survivors.$sg_label" >&2 || true
    printf '\n' >&2
    kill_owned_file "$sg_tree" KILL
    fail "$sg_label: surviving or zombie processes after graceful SIGTERM"
  fi
  verify_no_surviving_app "$sg_label-shutdown"
  cgroup_check "shutdown-$sg_label"
  printf 'ok shutdown %s: supervisor exited 0 with no surviving workers, consumers, zombies or reparented processes\n' "$sg_label"
}

start_qdrant_fake() {
  qf_port=$QDRANT_PORT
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
  env -i PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin \
    HOME=/tmp LANG=C.UTF-8 LC_ALL=C.UTF-8 TZ=UTC \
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
    emit_sanitized "qdrant fixture log" "$WORK/qdrant_fake.log" 3000 60
    fail "local Qdrant fixture did not start on 127.0.0.1:16333"
  fi
  if ! proc_alive "$QDRANT_FAKE_PID"; then
    emit_sanitized "qdrant fixture log" "$WORK/qdrant_fake.log" 3000 60
    fail "local Qdrant fixture exited after startup"
  fi
  qf_ppid=$(proc_ppid "$QDRANT_FAKE_PID" || true)
  if [ "$qf_ppid" != "$$" ]; then
    fail "local Qdrant fixture is not owned by this check"
  fi
  qf_uid=$(awk '/^Uid:/ { print $2; exit }' "/proc/$QDRANT_FAKE_PID/status" 2>/dev/null || true)
  if [ -z "$qf_uid" ] || [ "$qf_uid" = "0" ]; then
    fail "local Qdrant fixture must run as a non-root user"
  fi
  printf 'ok qdrant: loopback fixture ready on 127.0.0.1:%s before supervisor start\n' "$qf_port"
}

run_supervisor_dry_run() {
  sd_remaining=$((DEADLINE - $(now) - FINAL_RESERVE))
  if [ "$sd_remaining" -lt 5 ]; then
    fail "time budget too small for supervisor --dry-run ($sd_remaining s)"
  fi
  sd_limit=$SUPERVISOR_DRY_LIMIT
  if [ "$sd_limit" -gt "$sd_remaining" ]; then
    sd_limit=$sd_remaining
  fi
  sd_out="$WORK/supervisor.dry-run.log"
  if run_bounded "$sd_limit" "$sd_out" env -i \
      PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin HOME=/tmp \
      LANG=C.UTF-8 LC_ALL=C.UTF-8 TZ=UTC NODE_ENV=production \
      SAAS_TARGET="$SAAS_TARGET" GOMAXPROCS=1 "$APP" --dry-run; then
    sd_status=0
  else
    sd_status=$?
  fi
  if [ "$sd_status" -eq 124 ]; then
    emit_sanitized "supervisor --dry-run" "$sd_out" 12000 140
    fail "supervisor --dry-run timed out after ${sd_limit}s"
  fi
  if [ "$sd_status" -ne 0 ]; then
    emit_sanitized "supervisor --dry-run" "$sd_out" 12000 140
    fail "supervisor --dry-run failed with status $sd_status"
  fi
  if ! python3 "$WORK/support.py" check-supervisor-log "$sd_out" dry-run "$WORK/expected.workers" - - 2>"$WORK/supervisor.dry-run.check"; then
    emit_sanitized "supervisor --dry-run check" "$WORK/supervisor.dry-run.check" 4000 80
    emit_sanitized "supervisor --dry-run log" "$sd_out" 12000 140
    fail "supervisor --dry-run did not launch and finish all $WORKER_COUNT workers exactly once"
  fi
  verify_no_surviving_app "after-supervisor-dry-run"
  cgroup_check "supervisor-dry-run"
  printf 'ok supervisor --dry-run: %s workers launched once with dry-run descriptions and no connection environment\n' "$WORKER_COUNT"
}

run_supervisor_once() {
  if [ -n "${SUP_PID:-}" ]; then
    fail "refusing supervisor --once while a supervisor is active"
  fi
  verify_no_surviving_app "before-supervisor-once"
  if ! python3 "$WORK/support.py" redis-flush; then
    fail "cannot reset disposable Redis for the empty-state supervisor --once"
  fi
  oc_remaining=$((DEADLINE - $(now) - FINAL_RESERVE))
  if [ "$oc_remaining" -lt 15 ]; then
    fail "time budget too small for supervisor --once ($oc_remaining s)"
  fi
  oc_limit=$SUPERVISOR_ONCE_LIMIT
  if [ "$oc_limit" -gt "$oc_remaining" ]; then
    oc_limit=$oc_remaining
  fi
  oc_out="$WORK/supervisor.once.log"
  if run_bounded "$oc_limit" "$oc_out" env \
      GOMAXPROCS=1 \
      MONGO_URI="mongodb://mongo:27017/cron_go_lab_supervisor_once" \
      CLIP_RECOMMENDATIONS_QUEUE_BLOCK_TIMEOUT_SECONDS=1 \
      EVENTSUB_RECONCILIATION_ENABLED=false \
      FREE_CREDIT_RESET_ENABLED=false \
      AI_USAGE_RECEIPTS_ENABLED=false \
      AI_USAGE_BACKFILL_ENABLED=false \
      CHAT_LOG_RETENTION_ENABLED=false \
      MEDIA_OPTIMIZE_ENABLED=false \
      GROWTH_COMMERCIAL_ENABLED=false \
      GROWTH_DELIVERY_ENABLED=false \
      "$APP" --once; then
    oc_status=0
  else
    oc_status=$?
  fi
  if [ "$oc_status" -eq 124 ]; then
    emit_sanitized "supervisor --once" "$oc_out" 12000 140
    fail "supervisor --once timed out after ${oc_limit}s"
  fi
  if [ "$oc_status" -ne 0 ]; then
    emit_sanitized "supervisor --once" "$oc_out" 12000 140
    fail "supervisor --once failed with status $oc_status on empty disposable state"
  fi
  if ! python3 "$WORK/support.py" check-supervisor-log "$oc_out" once-ok "$WORK/expected.workers" "$WORK/expected.disabled" - 2>"$WORK/supervisor.once.check"; then
    emit_sanitized "supervisor --once check" "$WORK/supervisor.once.check" 4000 80
    emit_sanitized "supervisor --once log" "$oc_out" 12000 140
    fail "supervisor --once did not aggregate the $ONCE_WORKER_COUNT enabled workers cleanly"
  fi
  verify_no_surviving_app "after-supervisor-once"
  if ! python3 "$WORK/support.py" redis-flush; then
    fail "cannot reset disposable Redis after supervisor --once"
  fi
  cgroup_check "supervisor-once"
  printf 'ok supervisor --once: %s enabled workers completed with exit 0 on empty disposable state; %s gated workers disabled\n' "$ONCE_WORKER_COUNT" "$disabled_count"
}

run_supervisor_once_failure() {
  of_remaining=$((DEADLINE - $(now) - FINAL_RESERVE))
  if [ "$of_remaining" -lt 5 ]; then
    fail "time budget too small for supervisor --once failure check ($of_remaining s)"
  fi
  of_limit=$SUPERVISOR_ONCE_FAIL_LIMIT
  if [ "$of_limit" -gt "$of_remaining" ]; then
    of_limit=$of_remaining
  fi
  of_out="$WORK/supervisor.once-fail.log"
  if run_bounded "$of_limit" "$of_out" env -i \
      PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin HOME=/tmp \
      LANG=C.UTF-8 LC_ALL=C.UTF-8 TZ=UTC NODE_ENV=production \
      SAAS_TARGET="$SAAS_TARGET" GOMAXPROCS=1 \
      STREAM_MEMORY_QUEUE_BLOCK_TIMEOUT_SECONDS=not-a-number \
      "$APP" --once --dry-run; then
    of_status=0
  else
    of_status=$?
  fi
  if [ "$of_status" -eq 124 ]; then
    emit_sanitized "supervisor --once failure" "$of_out" 12000 140
    fail "supervisor --once failure check timed out after ${of_limit}s"
  fi
  if [ "$of_status" -eq 0 ]; then
    emit_sanitized "supervisor --once failure" "$of_out" 12000 140
    fail "supervisor --once unexpectedly succeeded with an invalid worker config"
  fi
  if ! python3 "$WORK/support.py" check-supervisor-log "$of_out" once-fail "$WORK/expected.workers" - stream-memory 2>"$WORK/supervisor.once-fail.check"; then
    emit_sanitized "supervisor --once failure check" "$WORK/supervisor.once-fail.check" 4000 80
    emit_sanitized "supervisor --once failure log" "$of_out" 12000 140
    fail "supervisor --once did not aggregate the failed stream-memory worker with all others completed"
  fi
  verify_no_surviving_app "after-supervisor-once-failure"
  cgroup_check "supervisor-once-failure"
  printf 'ok supervisor --once failure: nonzero status aggregated across %s workers with no restart\n' "$WORKER_COUNT"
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
        LANG=C.UTF-8 LC_ALL=C.UTF-8 TZ=UTC NODE_ENV=production GOMAXPROCS=1 \
        SAAS_TARGET="$SAAS_TARGET" CRON_SUPERVISOR=true CRON_WORKER_NAME="$name" \
        "$APP" --worker "$name" --dry-run --once; then
      status=0
    else
      status=$?
    fi
    if [ "$status" -eq 124 ]; then
      emit_sanitized "dry-run $name" "$out" 4000 60
      fail "dry-run timed out for $name"
    fi
    if [ "$status" -ne 0 ]; then
      emit_sanitized "dry-run $name" "$out" 4000 60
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
  verify_no_surviving_app "after-dry-runs"
  cgroup_check "dry-runs"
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
  LC_ALL=C awk -v expected_file="$WORK/expected.workers" '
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
          printf "unexpected case result line for %s\n", worker > "/dev/stderr"
          bad = 1
          next
        }
        count[worker]++
        if ($1 != "ok") {
          printf "failed case result for %s\n", worker > "/dev/stderr"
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
        printf "unexpected case summary line\n" > "/dev/stderr"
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
  verify_no_surviving_app "before-cases"
  cgroup_check "before-cases"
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
  if [ "$cases_status" -eq 124 ]; then
    emit_sanitized "cases log" "$rc_out" 12000 160
    fail "cases binary timed out after ${rc_left}s"
  fi
  if [ "$cases_status" -ne 0 ]; then
    emit_sanitized "cases log" "$rc_out" 12000 160
    fail "cases binary failed with status $cases_status"
  fi
  if ! validate_case_results "$rc_out" 2>"$WORK/cases.validation.err"; then
    emit_sanitized "cases validation" "$WORK/cases.validation.err" 4000 80
    emit_sanitized "cases log" "$rc_out" 12000 160
    fail "cases output did not report each of $WORKER_COUNT workers exactly once as ok"
  fi
  verify_no_surviving_app "after-cases"
  cgroup_check "after-cases"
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
  cgroup_check "final"
  printf 'ok final: supervisor alive with %s stable workers and %s stable consumers\n' "$WORKER_COUNT" "$CONSUMER_COUNT"
  stop_supervisor_gracefully final
  cgroup_check "final-shutdown" final
}

verify_runner_nonroot
verify_inert_pid1
verify_no_default_egress
run_supervisor_dry_run
start_qdrant_fake

start_supervisor phase1
wait_stable startup "$STARTUP_WAIT"
cgroup_check "startup"
printf 'ok startup: %s healthy stable workers and %s domain consumers under non-root %s, GOMAXPROCS=1\n' \
  "$WORKER_COUNT" "$CONSUMER_COUNT" "$APP"
verify_single_restart
stop_supervisor_gracefully phase1

run_supervisor_once
run_supervisor_once_failure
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
