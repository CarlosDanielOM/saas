"""Read-only process check for the production worker tree."""
import os
from pathlib import Path
import time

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
WORKERS.remove("eventsub-reconciliation")


def snapshot():
    processes = {}
    for folder in Path("/proc").glob("[0-9]*"):
        try:
            fields = (folder / "stat").read_text().rsplit(")", 1)[1].split()
            if fields[0] in ("Z", "X"):
                raise RuntimeError("Dead process in cron container")
            if os.readlink(folder / "exe") != "/app/cron":
                continue
            args = (folder / "cmdline").read_bytes().split(b"\0")
            if folder.stat().st_uid != 10001:
                raise RuntimeError("Unexpected cron process owner")
            processes[int(folder.name)] = (int(fields[1]), fields[19], tuple(args[1:-1]))
        except (FileNotFoundError, ProcessLookupError, PermissionError):
            continue
    workers = {pid: args for pid, (parent, _, args) in processes.items() if parent == 1}
    domain = [pid for pid, args in workers.items() if args == (b"--worker=domain-events",)]
    if (len(domain) != 1 or 1 not in processes or processes[1][2] or len(processes) != 47 or
            set(workers.values()) != {(b"--worker=" + w.encode(),) for w in WORKERS}):
        raise RuntimeError("Expected Go supervisor PID 1 and 31 enabled workers")
    children = {args for parent, _, args in processes.values() if parent == domain[0]}
    if children != {(b"--worker=domain-events", b"--consumer=" + c.encode()) for c in CONSUMERS}:
        raise RuntimeError("Expected 15 domain consumers")
    return processes


def check_stable():
    # Domain consumers start only after the dispatcher confirms its Mongo indexes.
    deadline = time.monotonic() + 25
    while True:
        try:
            first = snapshot()
            break
        except RuntimeError:
            if time.monotonic() >= deadline:
                raise
            time.sleep(0.5)
    time.sleep(8)
    if first != snapshot():
        raise RuntimeError("Go worker tree changed during startup")


if __name__ == "__main__":
    if os.getenv("SAAS_TARGET") != "cron" or os.getenv("EVENTSUB_RECONCILIATION_ENABLED") != "false":
        raise RuntimeError("Unexpected cutover environment")
    check_stable()
    print("Go supervisor, 31 workers and 15 consumers stable. EventSub disabled.")
