"""Combine the real config helper's disposable fixture with the reference gate.
Only the dummy process below boots. No app entrypoint, provider or database.
"""
import contextlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import uuid

from rehearse import HERE, phase

sys.path.insert(0, str(HERE.parent / "tests"))
from docker_config_smoke import FixtureOps, mod, production_ids, quiet

BOOT = """
import http from 'node:http';
import fs from 'node:fs/promises';
import {createWriterGate} from './writer-pause.mjs';
const gate = createWriterGate({instance:'api', pollMs:100});
await gate.start();
http.createServer((req, res) => {
  res.statusCode = req.url === '/config/site/analytics' ? 200 : gate.readiness().httpStatus;
  res.end(gate.readiness().state);
}).listen(3000, '127.0.0.1');
await gate.waitForOpen();
await gate.run('startup', () => fs.appendFile('/acks/started', process.env.FIXTURE_DB + '\\n'));
"""
CHECK = """
const r = await fetch('http://127.0.0.1:3000/write');
if (r.status !== 503 || await r.text() !== 'paused') process.exit(1);
"""


def exercise(work):
    project = "mongopause" + uuid.uuid4().hex[:12]
    root = work / "repo"
    folder = root / project
    folder.mkdir(parents=True)
    ops = FixtureOps(root, work / "state")
    ops.initialize()
    previous = production_ids(ops, project)
    fixture = mod.Target(project, "app", project + "-app", port=3000, health="/config/site/analytics")
    image = ops.inspect("container", "dima-server")["Image"]
    mod.TARGETS["fixture"] = fixture
    control, acks = work / "fixture", work / "acks"
    control.mkdir()
    acks.mkdir()
    # Host parent stays private. Share only the disposable ack directory
    # with a non-root process in the operator group.
    control.chmod(0o755)
    acks.chmod(0o770)
    for module in ("writer-pause.mjs", "fs-atomic.mjs"):
        shutil.copyfile(HERE.parent / "mongo-maintenance/src" / module, control / module)
    (control / "boot.mjs").write_text(BOOT)
    for file in control.iterdir():
        file.chmod(0o644)
    service = dict(user=f"10001:{os.getgid()}", container_name=fixture.container, image=image, entrypoint=["node", "/fixture/boot.mjs"],
                   env_file=".env", network_mode="none", pull_policy="never", mem_limit="256m",
                   cpus=1, pids_limit=64, stop_grace_period="2s", security_opt=["no-new-privileges:true"],
                   volumes=[f"{control}:/fixture:ro", f"{acks}:/acks"],
                   environment=dict(DIMA_WRITER_PAUSE_FILE="/fixture/gate", DIMA_WRITER_PAUSE_ACK_DIR="/acks"))
    (folder / "docker-compose.yaml").write_text(json.dumps({"services": {"app": service}}))
    env = folder / ".env"
    env.write_text("FIXTURE_DB=local\n")
    check = work / "check.mjs"
    check.write_text(CHECK)
    failed = work / "fail.mjs"
    failed.write_text(CHECK + "process.exit(42);")
    runs = []

    def transition(state):
        subprocess.run(["node", HERE.parent / "mongo-maintenance/bin/maintenance-ctl.mjs", "pause",
                        state, "--file", control / "gate", "--reason", "fixture"], check=True, stdout=subprocess.PIPE)

    def verify(expected):
        live = ops.live(fixture)
        ops.run_check(live["Id"], check, "fixture")
        assert "FIXTURE_DB=" + expected in live["Config"]["Env"]
        assert not (acks / "started").exists()
        subprocess.run(["node", HERE.parent / "mongo-maintenance/bin/maintenance-ctl.mjs", "pause",
                        "status", "--file", control / "gate", "--ack-dir", acks, "--expect", "api"],
                       check=True, stdout=subprocess.PIPE)

    transition("close")
    try:
        ops.compose(fixture, "up", "--detach", "--pull", "never", capture=True)
        ops.readiness(ops.live(fixture)["Id"], fixture, timeout=10)
        verify("local")
        for fail in (True, False):
            quiet(ops.config_begin, "fixture")
            run, = {f.name for f in ops.state.iterdir()} - set(runs)
            runs.append(run)
            env.write_text("FIXTURE_DB=remote\n")
            quiet(ops.config_plan, run)
            if fail:
                with phase("apply, failed check and auto-restore"):
                    try:
                        quiet(ops.config_apply, run, failed)
                    except mod.OpsError as error:
                        assert "42" in str(error), "unexpected failure mode"
                    assert ops.load(run)[1]["status"] == "config-restored"
            else:
                with phase("apply and paused probe"):
                    quiet(ops.config_apply, run, check)
                    verify("remote")
                with phase("manual rollback"):
                    quiet(ops.rollback, run)
            assert env.read_text() == "FIXTURE_DB=remote\n"
            env.write_text("FIXTURE_DB=local\n")
            verify("local")
        transition("release")
        ops.docker("exec", fixture.container, "node", "-e",
                   "setTimeout(()=>{if(require('fs').readFileSync('/acks/started','utf8')!=='local\\n') process.exit(1)},500)")
        print("Closed through both replacements and restores, one local startup on release")
    finally:
        ops.compose(fixture, "down", capture=True)
        for run in runs:
            with contextlib.suppress(mod.OpsError):
                ops.docker("image", "rm", "saas-ops/rollback:" + run, capture=True)
        mod.TARGETS.pop("fixture")
        assert previous == production_ids(ops, project)


if __name__ == "__main__":
    os.umask(0o077)
    with tempfile.TemporaryDirectory(dir=HERE.parents[1] / "tmp", prefix="mongo-pause-") as temp:
        exercise(Path(temp))
