"""Measure config restore with five disposable, network-disabled launcher fixtures.
Never boot an application. Only the image IDs are taken from the live containers.
"""
import contextlib
import dataclasses
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import uuid

from pause_restore import FixtureOps, mod, quiet
from rehearse import HERE, phase

LAUNCHER = HERE.parent / "mongo-launcher"
CTL = HERE.parent / "mongo-maintenance/bin/maintenance-ctl.mjs"
NAMES = ("api", "bot", "cron", "analytics", "dimadb")


def exercise(work):
    project = "guardtest" + uuid.uuid4().hex[:12]
    root = work / "repo"
    folder = root / project
    folder.mkdir(parents=True)
    ops = FixtureOps(root, work / "state")
    ops.initialize()
    control, binary, acks = (work / k for k in ("control", "binary", "acks"))
    for d in (control, binary, acks):
        d.mkdir()
        d.chmod(0o1777 if d == acks else 0o755)
    launcher = binary / "launcher"
    shutil.copyfile(HERE.parents[1] / "tmp/mongo-launcher/launcher", launcher)
    launcher.chmod(0o755)
    subprocess.run([launcher, "authority", "write", "--authority", "local", "--target", "mongodb:27017/domdimabot",
                    "--file", control / "authority", "--reason", "fixture"], check=True, stdout=subprocess.PIPE)
    subprocess.run(["node", CTL, "pause", "close", "--file", control / "pause", "--reason", "fixture"],
                   check=True, stdout=subprocess.PIPE)
    original = {name: mod.TARGETS[name] for name in NAMES}
    ids = {name: ops.inspect("container", target.container)["Id"] for name, target in original.items()}
    images = {name: ops.inspect("container", cid)["Image"] for name, cid in ids.items()}
    fixtures = {name: dataclasses.replace(target, container=project + "-" + name, project=project, service=name)
                for name, target in original.items()}
    compose = folder / "docker-compose.yaml"
    check = LAUNCHER / "launcher-closed.sh"
    runs = []

    def config(remote, wrong_transport=False):
        services = {}
        for name, fixture in fixtures.items():
            settings = dict(DIMA_LAUNCHER_INSTANCE=name, DIMA_LAUNCHER_EXPECT_AUTHORITY="remote" if remote else "local",
                            DIMA_WRITER_PAUSE_FILE="/control/pause", DIMA_LAUNCHER_AUTHORITY_FILE="/control/authority",
                            DIMA_WRITER_PAUSE_ACK_DIR="/acks")
            if remote:
                settings["DIMA_MONGO_PRIVATE_NETWORK"] = "1"
            if name == "dimadb":
                settings["DIMA_LAUNCHER_DIMADB_MONGO"] = "unconfigured"
            else:
                key = "MONGO_METRICS_URI" if name == "analytics" else "MONGO_URI"
                settings[key] = ("mongodb://fixture:dummy@10.10.0.21:27017/domdimabot?authSource=admin&replicaSet=rs0"
                                 if remote else "mongodb://mongodb:27017/domdimabot")
            if wrong_transport and name == "api":
                settings["MONGO_URI"] += "&tls=true"
            services[name] = dict(container_name=fixture.container, image=images[name], environment=settings,
                                  entrypoint=["/opt/dima-launcher/launcher", "--"], command=["/bin/sleep", "600"],
                                  network_mode="none", read_only=True, pull_policy="never", mem_limit="192m",
                                  cpus=0.5, pids_limit=64, security_opt=["no-new-privileges:true"], cap_drop=["ALL"],
                                  volumes=[f"{control}:/control:ro", f"{binary}:/opt/dima-launcher:ro", f"{acks}:/acks"])
        # Mirror the live collector's health cadence. Docker waits for the
        # first success after replacement even if the loopback probe is ready.
        services["analytics"]["healthcheck"] = dict(
            test=["CMD", "node", "-e", "fetch('http://127.0.0.1:3210/health').then(r=>process.exit(r.ok?0:1)).catch(()=>process.exit(1))"],
            interval="30s", timeout="5s", retries=3)
        compose.write_text(json.dumps({"services": services}))

    def verify_local():
        for name, fixture in fixtures.items():
            ops.baseline(fixture)
            cid = ops.live(fixture)["Id"]
            quiet(ops.run_check, cid, check, name)
            ops.docker("exec", cid, "/opt/dima-launcher/launcher", "status", "--expect", "match", capture=True)

    def begin(name):
        quiet(ops.config_begin, name)
        run, = {f.name for f in ops.state.iterdir()} - set(runs)
        runs.append(run)
        return run

    config(False)
    mod.TARGETS.update(fixtures)
    try:
        ops.compose(fixtures["api"], "up", "--detach", "--pull", "never", capture=True)
        for target in fixtures.values():
            ops.readiness(ops.live(target)["Id"], target, timeout=60)
        verify_local()
        run = begin("api")
        config(True, wrong_transport=True)
        quiet(ops.config_plan, run)
        with phase("API failed check and automatic restore"):
            try:
                quiet(ops.config_apply, run, check)
            except mod.OpsError as error:
                assert "3" in str(error), "unexpected failure mode"
            assert ops.load(run)[1]["status"] == "config-restored"
            config(False)
            verify_local()
        with phase("Five guarded remote replacements"):
            switches = [begin(name) for name in NAMES]
            config(True)
            for run in switches:
                assert "fixture:dummy" not in quiet(ops.config_plan, run)
            for run in switches:
                quiet(ops.config_apply, run, check)
                _, receipt, fixture = ops.load(run)
                assert receipt["status"] == "config-applied"
                assert receipt["applied_container"] != receipt["baseline_container"]
                ops.docker("exec", fixture.container, "sh", "-c",
                           '/opt/dima-launcher/launcher status --expect match >/dev/null; test "$?" = 3', capture=True)
        with phase("Five reverse rollbacks, config restoration and paused checks"):
            for run in reversed(switches):
                quiet(ops.rollback, run)
                assert ops.load(run)[1]["status"] == "config-rolled-back"
            config(False)
            verify_local()
        print("Five services held closed with matching local authority")
    finally:
        mod.TARGETS.update(original)
        try:
            ops.compose(fixtures["api"], "down", capture=True)
        finally:
            for run in runs:
                with contextlib.suppress(mod.OpsError):
                    ops.docker("image", "rm", "saas-ops/rollback:" + run, capture=True)
        assert not ops.docker("ps", "-aq", "--filter", "label=com.docker.compose.project=" + project, capture=True).strip()
        assert all(ops.inspect("container", original[n].container)["Id"] == ids[n] for n in NAMES)


if __name__ == "__main__":
    os.umask(0o077)
    with tempfile.TemporaryDirectory(dir=HERE.parents[1] / "tmp", prefix="mongo-guard-") as temp:
        exercise(Path(temp))
