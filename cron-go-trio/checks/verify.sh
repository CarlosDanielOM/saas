#!/bin/sh
# Exercise the candidate process tree before giving the disposable stores to cases.
# verify: python3 -B cron-go-trio/verify_candidate.py verify RUN
# Run this file directly. A large here-document can leave a writer zombie
# under the inert PID 1 when ash execs the command substitution's last child.
""":"
set -eu
exec python3 -u "$0"
# Keep the Python body opaque to shell syntax checks. Never executed.
: <<'# END PYTHON'
":"""
from collections import deque
from contextlib import contextmanager, suppress
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import ctypes
import json
import os
from pathlib import Path
import re
import shutil
import signal
import socket
import subprocess
import threading
import time

CRON = "/app/cron"
CASES = "/tmp/saas-fixtures/cases"
WORKERS = """
dashboard-activity raid-analytics stream-activity goals duel widgets credit-gifts
semantic-moderation roulette-actions roulette-completion follow-defense-baseline
raid-sessions follow-defense-actions follow-defense follow-ledger stream-analytics
domain-events eventsub-reconciliation free-credit-reset ai-usage-receipts
ai-usage-backfill tts-usage stream-memory temporary-roles timer activation-reminder
vod-clip-recommender chat-log-retention media-optimize growth-commercial growth-delivery
billing-emails
""".split()
CONSUMERS = """
raid-history-v1 stream-timeline-v1 channel-goals-v1 goal-custom-contributions-v1
widget-actions-v1 overlay-interactions-v1 follow-defense-v1 stream-analytics-v1
stream-operations-v1 chat-announcements-v1 account-health-notifications-v1
polar-plan-v1 polar-credits-v1 polar-rewards-v1 polar-gifts-v1
""".split()
EXPECTED = set(WORKERS + CONSUMERS)
COMMANDS = {(CRON + "\0--worker=" + name + "\0").encode(): name for name in WORKERS}
COMMANDS.update({(CRON + "\0--worker=domain-events\0--consumer=" + name + "\0").encode(): name
                 for name in CONSUMERS})
BASE = {"PATH": "/usr/local/bin:/usr/bin:/bin", "HOME": "/home/cron", "TZ": "UTC", "GOMAXPROCS": "1"}


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


def guard():
    settings = BASE | {
        "SAAS_TARGET": "cron-trio-lab",
        "MONGO_URI": "mongodb://mongo:27017/cron_trio_lab",
        "DRAGONFLY_HOST": "redis", "DRAGONFLY_PORT": "6379",
        "QDRANT_HOST": "127.0.0.1", "QDRANT_PORT": "6333",
        "QDRANT_API_KEY": "trio-loopback", "CRON_WORKER_RESTART_DELAY_MS": "1000",
        "EVENTSUB_RECONCILIATION_RUN_ON_START": "false",
        "OBSERVABILITY_DISABLED": "true",
    }
    # The release helper and the standalone lab use the same inert, isolated container.
    if os.getenv("SAAS_TARGET") == "cron":
        os.environ["SAAS_TARGET"] = "cron-trio-lab"
    for key, value in settings.items():
        require(os.getenv(key) == value, f"Unexpected {key}")
    os.environ.clear()
    os.environ.update(settings)
    require(Path("/proc/1/cmdline").read_bytes().split(b"\0") ==
            [b"python3", b"-c", b"import time; time.sleep(420)", b""], "Expected inert lab PID 1")
    require(os.getresuid() == os.getresgid() == (10001,) * 3 and not shutil.which("node"),
            "Expected nonroot Go runtime without Node")
    require(os.access(CASES, os.X_OK) and os.access(CRON, os.X_OK), "Missing executable")
    require(Path("/app/clip-clock.ttf").stat().st_size > 0, "Missing clip clock font")
    # PR_SET_CHILD_SUBREAPER: adopt descendants even if they create new groups.
    require(ctypes.CDLL(None).prctl(36, 1, 0, 0, 0) == 0, "Cannot adopt lab descendants")
    for args in (["--worker=domain-events", "--consumer=raid-history-v1"], [""]):
        with process([CASES, *args], env=BASE) as rejected:
            require(rejected.wait(2) == 2, "Fixture must reject all arguments before lab setup")
    for command in (["ffmpeg", "-version"], ["ffprobe", "-version"], ["yt-dlp", "--version"]):
        with process(command) as tool:
            require(tool.wait(5) == 0, f"{command[0]} unavailable")
    require(not others(), f"Unexpected processes before smoke: {others()}")


class Qdrant(BaseHTTPRequestHandler):
    listed = threading.Event()

    def log_message(self, *args):
        pass

    def reply(self, result):
        body = json.dumps({"result": result, "status": "ok", "time": 0.001}).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):
        if self.path == "/collections":
            self.reply({"collections": [{"name": "twitch_chat_logs"}]})
        elif self.path == "/":
            self.reply({"version": "1.20.2"})
        else:
            self.send_error(404)

    def do_POST(self):
        if self.path.split("?")[0] != "/collections/twitch_chat_logs/facet":
            return self.send_error(404)
        self.rfile.read(int(self.headers["Content-Length"]))
        self.reply({"hits": []})
        self.listed.set()


def children():
    # This check launches subprocesses only from its main thread.
    return set(map(int, Path(f"/proc/self/task/{os.getpid()}/children").read_text().split()))


def drain(before):
    sent = set()
    grace = time.monotonic() + 2
    while adopted := children() - before:
        now = time.monotonic()
        require(now < grace + 2, "Unreaped lab descendants")
        for pid in sorted(adopted):
            with suppress(ChildProcessError, ProcessLookupError):
                if os.waitpid(pid, os.WNOHANG)[0]:
                    continue
                if now >= grace:
                    os.kill(pid, signal.SIGKILL)
                elif pid not in sent:
                    os.kill(pid, signal.SIGTERM)
                    sent.add(pid)
        time.sleep(0.02)


def read_lines(pipe, observe):
    # Keep draining even for oversized or malformed output. Never forward a
    # fragment of an oversized line as an independent diagnostic.
    while line := pipe.readline(4097):
        if len(line) > 4096:
            while line and not line.endswith(b"\n"):
                line = pipe.readline(4097)
            observe(b"")
        else:
            observe(line)


@contextmanager
def process(args, observe=None, diagnostics=None, **options):
    before = children()
    options.setdefault("stdout", subprocess.PIPE if observe else subprocess.DEVNULL)
    options.setdefault("stderr", subprocess.PIPE if diagnostics else subprocess.DEVNULL)
    child = subprocess.Popen(args, start_new_session=True, **options)
    readers = []
    try:
        for pipe, callback in ((child.stdout, observe), (child.stderr, diagnostics)):
            if callback:
                reader = threading.Thread(target=read_lines, args=(pipe, callback), daemon=True)
                reader.start()
                readers.append(reader)
        yield child
    finally:
        if child.poll() is None:
            child.terminate()
            try:
                child.wait(timeout=5)
            except subprocess.TimeoutExpired:
                child.kill()
                child.wait(timeout=2)
        drain(before)
        for reader in readers:
            reader.join(1)
            require(not reader.is_alive(), "Output pipe did not close")
        for pipe in (child.stdout, child.stderr):
            if pipe:
                pipe.close()


class Pids:
    def __init__(self, root=Path("/sys/fs/cgroup")):
        self.root = root if (root / "pids.current").exists() else root / "pids"
        self.limit = int((self.root / "pids.max").read_text())
        require(self.limit == 512, "Expected lab PID limit of 512")
        self.high = 0
        self.sample()

    def sample(self):
        current = int((self.root / "pids.current").read_text())
        self.high = max(self.high, current)

    def report(self):
        peak = self.root / "pids.peak"
        events = self.root / "pids.events"
        high = max(self.high, int(peak.read_text())) if peak.exists() else self.high
        hits = int(dict(line.split() for line in events.read_text().splitlines())["max"]) if events.exists() else None
        print(f"Smoke cgroup tasks: sampled max {self.high}/{self.limit}, "
              f"kernel peak {high if peak.exists() else 'unavailable'}, limit hits {hits}")
        require(high < self.limit and not hits, "Smoke exhausted PID budget")


def others():
    return [p for p in Path("/proc").glob("[0-9]*") if int(p.name) not in (1, os.getpid())]


def tree(supervisor, issues):
    # Inspect the entire namespace. One transient fork, zombie or inaccessible
    # exe invalidates the sample but must not erase the other 46 identities.
    found = {}
    consumers = {}
    leader = False
    for p in others():
        pid = int(p.name)
        try:
            status = (p / "stat").read_bytes().rsplit(b")", 1)[1].split()
            parent, group, session = map(int, status[1:4])
            if status[0] == b"Z":
                issues.append(f"pid={pid} parent={parent} zombie")
                continue
            command = (p / "cmdline").read_bytes()
            role = COMMANDS.get(command)
            if pid == supervisor.pid:
                role = "supervisor" if command == b"/app/cron\0" else None
            if role is None:
                argc = command.count(b"\0")
                issues.append(f"pid={pid} parent={parent} unexpected argv (argc={argc})")
                continue
            if group != supervisor.pid or session != supervisor.pid:
                issues.append(f"{role} pid={pid} wrong group={group} session={session}")
                continue
            if p.stat().st_uid != os.getuid() or not (p / "exe").samefile(CRON):
                issues.append(f"{role} pid={pid} wrong uid or executable")
                continue
        except OSError as exc:
            issues.append(f"pid={pid} proc read errno={exc.errno}")
            continue
        if role == "supervisor":
            leader = parent == os.getpid()
        elif role in found or role in consumers:
            raise RuntimeError(f"Duplicate {role}")
        elif role in CONSUMERS:
            consumers[role] = (pid, parent)
        elif parent == supervisor.pid:
            found[role] = pid
        else:
            issues.append(f"{role} pid={pid} wrong parent={parent}")
    if not leader:
        issues.append("supervisor identity not verified")
    for role, (pid, parent) in consumers.items():
        if parent == found.get("domain-events"):
            found[role] = pid
        else:
            issues.append(f"{role} pid={pid} unverified dispatcher parent={parent}")
    return found


def stable(supervisor, previous=None, victim=None, pids=None, end=float("inf")):
    deadline = min(end, time.monotonic() + 25)
    phase = "restart" if previous is not None else "startup"
    first = None
    detail = "no sample"
    while time.monotonic() < deadline:
        if pids:
            pids.sample()
        require(supervisor.poll() is None, f"Supervisor exited during {phase}: {supervisor.returncode}")
        issues = []
        current = tree(supervisor, issues)
        missing = EXPECTED - current.keys()
        detail = (f"{phase} verified {len(current)}/47, missing {sorted(missing)}, "
                  f"{len(issues)} issues {issues[:5]}")
        if first is not None:
            changed = sorted(name for name in first if first[name] != current.get(name))
            require(not issues and current == first, f"Tree changed during stability window {changed}: {detail}")
            if time.monotonic() - started >= 5:
                return first
        elif not issues and not missing and current != previous:
            if previous is not None:
                changed = {name for name in current if current[name] != previous[name]}
                require(changed == {victim}, f"Unexpected restart set {changed}")
            first, started = current, time.monotonic()
        time.sleep(0.25)
    raise RuntimeError(f"Worker tree did not stabilize: {detail}")


class SmokeLog:
    def __init__(self):
        self.started = set()
        self.ready = set()
        self.events = deque(maxlen=16)

    def record(self, line):
        # A Go log message or error may contain arbitrary text. Retain only
        # fixed lifecycle labels, registry names, and bounded counters.
        try:
            data = json.loads(line)["data"]
            message = data["message"]
        except (ValueError, KeyError, TypeError, RecursionError):
            if line in (b"cron: execution failed\n", b"cron: invalid arguments or child identity\n"):
                self.events.append(line.decode().strip())
            return
        role = data.get("name") or data.get("consumer") or data.get("worker")
        if not isinstance(role, str) or role not in EXPECTED:
            return
        if message == "Started cron worker process":
            self.started.add(role)
            if not data.get("restartCount"):
                return
        elif message == "Domain event consumer ready":
            self.ready.add(role)
            return
        elif message == "Cron worker process exited" and data.get("restarting") is False:
            return
        elif message not in ("Cron worker process exited", "Cron worker process failed", "startup failed",
                             "pass failed", "Domain event consumer process exited", "Domain event consumer failed"):
            return
        details = [f"{key}={value}" for key in ("pid", "restartCount", "code")
                   if type(value := data.get(key)) is int and 0 <= value < 2**31]
        if data.get("signal") == "SIGKILL":
            details.append("SIGKILL")
        self.events.append(" ".join([role, message, *details]))

    def report(self):
        print(f"Smoke logs: {len(self.started)} workers started, {len(self.ready)} consumers ready, "
              f"recent lifecycle events {list(self.events)}")


def worker_metrics(end):
    # The disposable lab has no analytics daemon. Consume its inbox ourselves
    # while the full supervisor is running, never printing worker payloads.
    seen, depths, counters = set(), set(), set()
    tracked = {"domain-events", "ai-usage-receipts", "ai-usage-backfill", "stream-memory",
               "follow-ledger", "vod-clip-recommender", "growth-delivery"}
    auth = False
    required = {"ai-usage-receipts", "ai-usage-backfill", "stream-memory",
                "vod-clip-recommender", "follow-ledger", "follow-defense", "stream-activity",
                "dashboard-activity", "domain-events", "credit-gifts", "duel", "widgets",
                "roulette-actions", "roulette-completion", "semantic-moderation",
                "follow-defense-actions", "media-optimize"}
    deadline = min(end, time.monotonic() + 16)
    with socket.create_connection(("redis", 6379), timeout=2) as sock, sock.makefile("rb") as stream:
        while time.monotonic() < deadline:
            sock.sendall(b"RPOP observability:v1:inbox\r\n")
            header = stream.readline(40)
            require(header.startswith(b"$"), "Invalid inbox reply")
            size = int(header[1:])
            if size == -1:
                if seen == set(WORKERS) and required <= depths and tracked <= counters and auth:
                    print("Verified 32 worker heartbeats and Redis/Mongo queue probes")
                    return
                time.sleep(0.1)
                continue
            require(0 < size <= 256000, "Invalid telemetry batch size")
            batch = json.loads(stream.read(size))
            require(stream.read(2) == b"\r\n" and batch["service"] == "cron"
                    and len(batch["metrics"]) <= 100, "Invalid telemetry envelope")
            for row in batch["metrics"]:
                if row["kind"] != "cron_worker":
                    continue
                worker, field = row["name"].split(".")
                require(worker in WORKERS and not row["channel"] and len(row["histogram"]) == 16
                        and sum(row["histogram"]) == row["count"], "Invalid worker metric")
                if field == "heartbeat" and row["sum"] == 1:
                    seen.add(worker)
                if field == "dead_added" and row["sum"] == 0:
                    counters.add(worker)
                if worker == "domain-events" and field == "dead_auth" and row["sum"] == 0:
                    auth = True
                if field == "pending" and row["sum"] == 0:
                    depths.add(worker)
    raise RuntimeError(f"Missing heartbeats {sorted(set(WORKERS)-seen)}, depths {sorted(required-depths)}, counters {sorted(tracked-counters)}, auth probe {auth}")


def smoke(end):
    pids = Pids()
    logs = SmokeLog()
    with ThreadingHTTPServer(("127.0.0.1", 6333), Qdrant) as server:
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        try:
            # Enable the real exporter only in the guarded child tree.
            with process([CRON], observe=logs.record, stderr=subprocess.STDOUT,
                         env=dict(os.environ, OBSERVABILITY_DISABLED="false")) as supervisor:
                before = stable(supervisor, pids=pids, end=end)
                victim = "dashboard-activity"
                print(f"Stable startup, restarting {victim} pid={before[victim]}")
                os.kill(before[victim], signal.SIGKILL)
                after = stable(supervisor, before, victim, pids, end)
                print(f"Stable restart, {victim} pid={after[victim]}")
                require(Qdrant.listed.wait(min(5, end - time.monotonic())),
                        "Retention never reached the loopback facet endpoint")
                worker_metrics(end)
                require(tree(supervisor, []) == after, "Tree changed during telemetry sampling")
                supervisor.terminate()
                require(supervisor.wait(min(30, end - time.monotonic())) == 0, "Supervisor failed on SIGTERM")
                require(not others(), f"Processes survived SIGTERM: {others()}")
                print("Stable 32 workers and 15 consumers, targeted restart and clean SIGTERM")
        finally:
            logs.report()
            server.shutdown()
            thread.join(2)
            pids.report()


def check_results(output):
    lines = output.splitlines()
    successes = [line for line in lines if line.startswith("ok ")]
    require(len(successes) == 32 and set(successes) == {"ok " + name for name in WORKERS},
            "Expected one success for every worker")
    summary = "32 passed, 0 failed"
    require(lines[-1] == summary and len(lines) == 33, "Missing exact final case summary")


def case_diagnostic(line):
    # Only the lab's own bounded status records may pass through. In-process
    # workers and their libraries share this descriptor with the runner.
    text = line.decode("utf-8", "replace").removesuffix("\n")
    provider = re.fullmatch(r"in-process fake provider ([a-z-]+) \([0-9]{1,6} passes\)", text)
    if provider and provider[1] in WORKERS:
        print(text, flush=True)
        return
    head, _, detail = text.partition(": ")
    if not head.startswith("FAIL ") or head[5:] not in WORKERS:
        return
    safe = re.fullmatch(
        r"skipped after context (?:deadline exceeded|canceled)|"
        r"(?:deadline exceeded|canceled|unexpected HTTP|binary exit -?[0-9]{1,3}|startup failed|watchdog|"
        r"pass failed|case assertion or fixture failure); last operation "
        r"(?:initial reset|binary dry run|case setup|binary|binary consumer|injected|missing binary --once)"
        r"(?: at [a-z_]{1,64}\.go:[0-9]{1,6}){0,12}", detail)
    print(text if safe else head + " (details withheld)", flush=True)


def main():
    start = time.monotonic()
    # 80 s preflight, 205 s for stores/cases/close, 15 s for exceptional cleanup.
    deadline = start + 285
    guard()
    smoke(start + 80)
    for name in WORKERS:
        args = [CRON, "--worker=" + name, "--dry-run"]
        with process(args, stdout=subprocess.PIPE, env=BASE) as dry:
            remaining = start + 80 - time.monotonic()
            require(remaining > 0, f"80-second preflight budget exhausted before dry run for {name}")
            output, _ = dry.communicate(timeout=min(5, remaining))
            require(dry.returncode == 0 and output.strip(), f"Dry run failed for {name}")
    require(not others(), "Leftover processes before database cases")
    print("All 32 dry runs passed")
    # Stream both descriptors so a later timeout cannot hide progress.
    results = []

    def progress(line):
        if len(results) >= 34:
            return
        result = line.decode("utf-8", "replace").removesuffix("\n")
        if (result.startswith("ok ") and result[3:] in WORKERS) or result == "32 passed, 0 failed":
            print(result, flush=True)
        else:
            result = "invalid case output"
        results.append(result)

    with process([CASES], observe=progress, diagnostics=case_diagnostic) as cases:
        cases.wait(timeout=deadline - time.monotonic())
    require(cases.returncode == 0, f"Case runner exited {cases.returncode}")
    check_results("\n".join(results))
    require(not others(), "Leftover processes after database cases")


if __name__ == "__main__":
    main()
# END PYTHON
