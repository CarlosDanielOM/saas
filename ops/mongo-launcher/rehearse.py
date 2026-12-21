#!/usr/bin/env python3
"""Disposable launcher test against the current api, bot, cron, dimadb and analytics images.

Run from the repository root after ops/mongo-launcher/build.sh:  python3 ops/mongo-launcher/rehearse.py [--private-network]
--private-network rehearses the owner-approved unencrypted rs0 transport instead of TLS: private URIs,
DIMA_MONGO_PRIVATE_NETWORK=1 on every container, `authority write --private-network`, plus a TLS-URI negative.
Production is only read (`docker inspect` of the five containers for their image IDs and image config).
Test containers: --network none, read-only root, no env files, fake URIs, no app command: the launcher
releases into `sleep` (cron) or `docker-entrypoint.sh node -e <idle>` (Node images), never the app.
Pause transitions use the real ops/mongo-maintenance controller. Everything is removed at the end.
"""
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import time
import uuid

REPO = Path(__file__).resolve().parents[2]
BINARY = REPO / "tmp/mongo-launcher/launcher"
CTL = REPO / "ops/mongo-maintenance/bin/maintenance-ctl.mjs"
RUN = "mlt" + uuid.uuid4().hex[:8]
IDLE = ["node", "-e", "setInterval(()=>{},1<<30)"]
PRIVATE = sys.argv[1:] == ["--private-network"]
if sys.argv[1:] not in ([], ["--private-network"]):
    sys.exit("usage: rehearse.py [--private-network]")
TLS_URI = "mongodb://app:not-a-secret@10.10.0.21:27017/domdimabot?authSource=admin&replicaSet=rs0&tls=true"
REMOTE_URI = "mongodb://app:not-a-secret@10.10.0.21:27017/domdimabot?authSource=admin&replicaSet=rs0" if PRIVATE else TLS_URI
REMOTE_TARGET = "10.10.0.21:27017/domdimabot?replicaSet=rs0&tls=" + ("false" if PRIVATE else "true")
LOCAL_URI = "mongodb://mongodb:27017/domdimabot?authSource=admin"
# instance: (production container, readiness port/path or None, Mongo variable, expected image Entrypoint, Cmd)
INSTANCES = {
    "api": ("dima-server", (3000, "/config/site/analytics"), "MONGO_URI", ["docker-entrypoint.sh"], None),
    "bot": ("dima-bot", None, "MONGO_URI", ["docker-entrypoint.sh"], None),
    "cron": ("dima-cron", None, "MONGO_URI", None, ["/app/cron"]),
    "dimadb": ("dimadb", (80, "/api/health"), None, ["docker-entrypoint.sh"], ["node", "server/index.mjs"]),
    "analytics": ("dima-analytics", (3210, "/health"), "MONGO_METRICS_URI", ["docker-entrypoint.sh"], ["node", "src/index.mjs"]),
}


def sh(*argv, check=True, timeout=60):
    result = subprocess.run([str(a) for a in argv], stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, timeout=timeout)
    if check and result.returncode:
        raise AssertionError(f"{argv[:4]} exited {result.returncode}: {result.stdout[-800:]}")
    return result.returncode, result.stdout


def until(what, fn, timeout=15):
    deadline = time.monotonic() + timeout
    while True:
        try:
            if fn():
                return
        except (AssertionError, subprocess.SubprocessError, ValueError, OSError):
            pass
        if time.monotonic() > deadline:
            raise AssertionError("timed out: " + what)
        time.sleep(0.3)


class Lab:
    def __init__(self, work):
        self.work = work
        self.bin, self.control, self.acks, self.neg_acks = (work / n for n in ("bin", "control", "acks", "neg-acks"))
        for d, mode in ((self.bin, 0o755), (self.control, 0o755), (self.acks, 0o1777), (self.neg_acks, 0o1777)):
            d.mkdir()
            d.chmod(mode)
        shutil.copyfile(BINARY, self.bin / "launcher")
        (self.bin / "launcher").chmod(0o755)
        self.pause, self.authority = self.control / "writer-pause.json", self.control / "mongo-authority.json"
        self.names = []
        self.images = {}

    def ctl(self, *args, check=True):
        return sh("node", CTL, "pause", *args, check=check)

    def set_pause(self, sub):
        self.ctl(sub, "--file", self.pause, "--reason", "launcher-test")

    def drained(self, expected):
        rc, out = self.ctl("status", "--file", self.pause, "--ack-dir", self.acks, "--expect", ",".join(expected), check=False)
        return rc == 0

    def set_authority(self, authority, target):
        transport = ["--private-network"] if PRIVATE and authority == "remote" else []
        sh(BINARY, "authority", "write", "--file", self.authority, "--authority", authority, *transport, "--target", target, "--reason", "launcher-test")
        time.sleep(0.01)

    def start(self, label, instance, child, env, acks=None, control_ro=True):
        name = f"{RUN}-{label}"
        image = self.images[instance]
        base = {"DIMA_LAUNCHER_INSTANCE": instance, "DIMA_WRITER_PAUSE_FILE": "/run/dima-maint/writer-pause.json",
                "DIMA_WRITER_PAUSE_ACK_DIR": "/run/dima-acks", "DIMA_LAUNCHER_AUTHORITY_FILE": "/run/dima-maint/mongo-authority.json",
                "DIMA_MONGO_PRIVATE_NETWORK": "1" if PRIVATE else None}
        base.update(env)
        argv = ["docker", "run", "--detach", "--name", name, "--label", "dima-launcher-test=" + RUN, "--network", "none",
                "--pull", "never", "--read-only", "--tmpfs", "/tmp:size=8m", "--memory", "192m", "--cpus", "0.5",
                "--pids-limit", "64", "--cap-drop", "ALL", "--cap-add", "NET_BIND_SERVICE", "--security-opt", "no-new-privileges:true",
                "-v", f"{self.bin}:/opt/dima-launcher:ro", "-v", f"{self.control}:/run/dima-maint:{'ro' if control_ro else 'rw'}",
                "-v", f"{acks or self.acks}:/run/dima-acks", "--entrypoint", "/opt/dima-launcher/launcher"]
        for k, v in base.items():
            if v is not None:
                argv += ["--env", f"{k}={v}"]
        self.names.append(name)
        sh(*argv, image, "--", *child)
        return name

    def pid1(self, name):
        return sh("docker", "exec", name, "cat", "/proc/1/cmdline")[1].rstrip("\0").split("\0")

    def status(self, name, expect):
        rc, out = sh("docker", "exec", name, "/opt/dima-launcher/launcher", "status", "--expect", expect, check=False)
        return rc, json.loads(out[out.index("{"):])

    def paused_check(self, name, instance):
        cmd = ["docker", "exec", "-i", "-e", "SAAS_TARGET=" + instance, name, "sh", "-s"]
        check = Path(__file__).with_name("launcher-closed.sh").read_bytes()
        return subprocess.run(cmd, input=check, timeout=10).returncode == 0

    def http(self, name, port, path):
        url = f"http://127.0.0.1:{port}{path}"
        js = f"fetch({json.dumps(url)},{{signal:AbortSignal.timeout(3000)}}).then(r=>process.exit(r.status===200?0:r.status===503?3:1)).catch(()=>process.exit(2))"
        return sh("docker", "exec", name, "node", "-e", js, check=False)[0]

    def listeners(self, name):
        out = sh("docker", "exec", name, "cat", "/proc/net/tcp", "/proc/net/tcp6", check=False)[1]
        return [line.split()[1] for line in out.splitlines()[1:] if len(line.split()) > 3 and line.split()[3] == "0A"]

    def ack(self, instance, acks=None):
        return json.loads(((acks or self.acks) / f"{instance}.json").read_text())


def exercise(lab):
    for instance, (container, _, _, entrypoint, cmd) in INSTANCES.items():
        live = json.loads(sh("docker", "inspect", "--type", "container", container)[1])[0]
        image = json.loads(sh("docker", "inspect", "--type", "image", live["Image"])[1])[0]["Config"]
        assert image.get("Entrypoint") == entrypoint, f"{instance} image entrypoint changed: {image.get('Entrypoint')}"
        assert cmd is None or image.get("Cmd") == cmd, f"{instance} image command changed: {image.get('Cmd')}"
        lab.images[instance] = live["Image"]
    print("Image contract: Node images use docker-entrypoint.sh, cron has no entrypoint and Cmd /app/cron")

    main, expected_pid1 = {}, {}
    for instance, (_, _, mongo_env, entrypoint, _) in INSTANCES.items():
        env = {"DIMA_LAUNCHER_EXPECT_AUTHORITY": "remote"}
        if mongo_env:
            env[mongo_env] = REMOTE_URI
        else:
            env["DIMA_LAUNCHER_DIMADB_MONGO"] = "unconfigured"
        child = ["/bin/sleep", "600"] if entrypoint is None else ["docker-entrypoint.sh", *IDLE]
        expected_pid1[instance] = ["/bin/sleep", "600"] if entrypoint is None else IDLE
        main[instance] = lab.start(instance, instance, child, env)
    neg = {
        "stale-uri": lab.start("neg-stale", "api", ["docker-entrypoint.sh", *IDLE],
                               {"DIMA_LAUNCHER_EXPECT_AUTHORITY": "remote", "MONGO_URI": LOCAL_URI}, lab.neg_acks),
        "dimadb-set": lab.start("neg-dimadb", "dimadb", ["docker-entrypoint.sh", *IDLE],
                                {"DIMA_LAUNCHER_EXPECT_AUTHORITY": "remote", "DIMA_LAUNCHER_DIMADB_MONGO": "unconfigured",
                                 "DIMADB_MONGO_DIMABOT": LOCAL_URI}, lab.neg_acks),
        "rw-control": lab.start("neg-rw", "bot", ["docker-entrypoint.sh", *IDLE],
                                {"DIMA_LAUNCHER_EXPECT_AUTHORITY": "remote", "MONGO_URI": REMOTE_URI}, lab.neg_acks, control_ro=False),
        "no-expect": lab.start("neg-config", "cron", ["/bin/sleep", "600"], {"MONGO_URI": REMOTE_URI}, lab.neg_acks),
    }
    if PRIVATE:  # a TLS URI in a private-network container is a transport mismatch, never a fallback
        neg["tls-uri"] = lab.start("neg-tls", "bot", ["docker-entrypoint.sh", *IDLE],
                                   {"DIMA_LAUNCHER_EXPECT_AUTHORITY": "remote", "MONGO_URI": TLS_URI}, lab.neg_acks)
    every = list(main.values()) + list(neg.values())

    def all_closed():
        for name in every:
            assert lab.pid1(name)[0] == "/opt/dima-launcher/launcher", name
        for instance, name in main.items():
            rc, st = lab.status(name, "closed")
            assert rc == 0 and not st["wouldStart"], (instance, st)
        return True

    # 1. No pause or authority file: alive, closed, loopback-only readiness, "unknown" acknowledgements.
    until("acknowledgements", lambda: all(lab.ack(i)["state"] == "unknown" for i in main))
    all_closed()
    for instance, name in main.items():
        ready = INSTANCES[instance][1]
        if ready:
            assert lab.http(name, *ready) == 0, f"{instance} readiness not 200"
            assert lab.http(name, ready[0], "/anything") == 3, f"{instance} other path not 503"
            ports = lab.listeners(name)
            assert ports == ["0100007F:%04X" % ready[0]], f"{instance} listeners {ports}"
        else:
            assert lab.listeners(name) == [], f"{instance} has a listener"
    assert lab.http(neg["dimadb-set"], 80, "/api/health") == 0
    print("1 missing files: closed, launcher is PID 1, readiness 200 only on its loopback path, no other listeners")

    # 2. Malformed pause file.
    bad = lab.control / ".bad"
    bad.write_text("{not json")
    bad.chmod(0o644)
    bad.rename(lab.pause)
    until("malformed", lambda: all(lab.status(n, "closed")[1]["blocker"] == "pause file unparseable" for n in main.values()))
    all_closed()
    assert not lab.paused_check(main["api"], "api")
    print("2 malformed pause file: closed")

    # 3. Paused: every launcher acknowledges the current epoch with no writes; the controller accepts it.
    lab.set_pause("close")
    until("drained", lambda: lab.drained(list(main)))
    print("3 paused: maintenance-ctl pause status reports all five drained")

    # 4. Open, but the authority is local and these containers expect remote.
    lab.set_authority("local", "mongodb:27017/domdimabot")
    lab.set_pause("release")
    until("authority blocker", lambda: all("expects remote" in lab.status(n, "closed")[1]["blocker"] for n in main.values()))
    all_closed()
    epoch = json.loads(lab.pause.read_text())["epoch"]
    until("unknown acks", lambda: all(lab.ack(i)["state"] == "unknown" and lab.ack(i)["epoch"] == epoch for i in main))
    print("4 open + wrong authority: closed, acknowledged as unknown (never open)")

    # 5. Correct authority recorded after the open state: stale open never starts anything.
    lab.set_authority("remote", REMOTE_TARGET)
    until("stale open", lambda: all("predates" in lab.status(n, "closed")[1]["blocker"] for n in main.values()))
    all_closed()
    print("5 stale open (older than the authority decision): closed")

    # 6. Close, release: each main container execs its command as PID 1; negatives stay closed.
    lab.set_pause("close")
    until("drained again", lambda: lab.drained(list(main)))
    for instance, name in main.items():
        assert lab.paused_check(name, instance), instance
    assert not lab.paused_check(main["api"], "bot")
    assert not lab.paused_check(neg["stale-uri"], "api")
    assert all(lab.status(name, "match")[0] == 0 for name in main.values())
    lab.set_pause("release")
    until("exec", lambda: all(lab.pid1(main[i]) == expected_pid1[i] for i in main))
    for instance, name in main.items():
        assert not (lab.acks / f"{instance}.json").exists(), f"{instance} acknowledgement left for a running command"
        assert lab.listeners(name) == [], f"{instance} launcher listener survived exec"
        env = sh("docker", "exec", name, "printenv", "DIMA_LAUNCHER_INSTANCE")[1].strip()
        assert env == instance
    blockers = {k: lab.status(n, "closed")[1] for k, n in neg.items()}
    assert "not to the remote authority" in blockers["stale-uri"]["blocker"], blockers
    assert "unconfigured" in blockers["dimadb-set"]["blocker"], blockers
    assert "read-only" in blockers["rw-control"]["blocker"], blockers
    assert not blockers["no-expect"]["configOk"], blockers
    if PRIVATE:
        assert "transport mismatch" in blockers["tls-uri"]["blocker"], blockers
    for name in neg.values():
        assert lab.pid1(name)[0] == "/opt/dima-launcher/launcher", name
    print("6 release: five commands exec'd as PID 1 with argv kept, acks removed, listeners closed; "
          "stale URI, set dimadb URI, writable control mount and missing setting stay closed")

    lab.set_pause("close")
    time.sleep(2)
    assert not lab.paused_check(main["api"], "api")
    assert lab.status(main["api"], "closed")[0] == 3
    rc, out = lab.ctl("status", "--file", lab.pause, "--ack-dir", lab.acks, "--expect", ",".join(main), check=False)
    assert rc == 3 and out.count('"no acknowledgement"') == len(main), out
    print("  re-close after start: the controller sees no acknowledgement from any started command")

    # 7. SIGTERM while closed exits promptly with 0.
    for name in neg.values():
        started = time.monotonic()
        sh("docker", "stop", "--time", "10", name)
        took = time.monotonic() - started
        code = sh("docker", "inspect", "--format", "{{.State.ExitCode}}", name)[1].strip()
        assert code == "0" and took < 5, (name, code, took)
    print("7 SIGTERM while closed: exit 0 within seconds")


def main():
    assert BINARY.is_file(), "build first: ops/mongo-launcher/build.sh"
    os.umask(0o022)
    work = Path(tempfile.mkdtemp(dir=REPO / "tmp", prefix="mongo-launcher-"))
    lab = Lab(work)
    try:
        exercise(lab)
        print("PASS (private network)" if PRIVATE else "PASS")
    except BaseException:
        for name in lab.names:  # launcher logs hold no secrets: states, epochs, host names only
            print(f"--- {name}\n" + subprocess.run(["docker", "logs", "--tail", "8", name], stdout=subprocess.PIPE,
                                                    stderr=subprocess.STDOUT, text=True).stdout)
        raise
    finally:
        for name in lab.names:
            subprocess.run(["docker", "rm", "--force", name], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        left = subprocess.run(["docker", "ps", "-aq", "--filter", "label=dima-launcher-test=" + RUN], stdout=subprocess.PIPE, text=True).stdout
        shutil.rmtree(work)
        assert not left.strip(), "test containers left behind"


if __name__ == "__main__":
    main()
