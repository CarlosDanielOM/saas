"""Opt-in real Docker test of config-begin/config-plan/config-apply/rollback. Disposable resources only.

A throwaway Compose project (own name, own default network, no ports, no host mounts) stands in for production.
It runs the locally present, digest-pinned Valkey test image; nothing is pulled, built or deployed.
"""
import contextlib
import io
import json
import os
from pathlib import Path
import sys
import tempfile
import uuid

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import saas_ops as mod

# Exits before serving when FIXTURE_FAIL=1, so readiness fails and the previous configuration must come back.
COMMAND = ["sh", "-c", 'test "$$FIXTURE_FAIL" = 1 && exit 3; exec valkey-server --save "" --appendonly no']


class FixtureOps(mod.Ops):
    def production_root(self):
        pass  # the fixture project lives in a temporary checkout; real production stays restricted to /root/saas


def production_ids(ops, project):
    listed = ops.docker("ps", "--all", "--format", "{{.ID}} {{.Names}}", capture=True)
    return {line for line in listed.splitlines() if project not in line}


def quiet(function, *args):
    output = io.StringIO()
    with contextlib.redirect_stdout(output), contextlib.redirect_stderr(output):
        function(*args)
    return output.getvalue()


def main():
    image = mod.VALKEY_IMAGE
    with tempfile.TemporaryDirectory(prefix="saas-ops-config-test-") as temp:
        project = "saasopscfg" + uuid.uuid4().hex[:8]
        root = Path(temp) / "repo"
        (root / project).mkdir(parents=True)
        common = {"image": image, "pull_policy": "never", "mem_limit": "256m", "pids_limit": 64, "security_opt": ["no-new-privileges:true"]}
        # A sibling service of the same project must survive every single-service apply, even with orphan removal on.
        compose = {"services": {"app": dict(common, container_name=project + "-app", command=COMMAND, env_file=".env"),
                                "sibling": dict(common, container_name=project + "-sibling", command=["valkey-server", "--save", ""])}}
        (root / project / "docker-compose.yaml").write_text(json.dumps(compose))
        env = root / project / ".env"
        orphans = "COMPOSE_REMOVE_ORPHANS=true\n"
        env.write_text(orphans + "FIXTURE_HOST=dragonfly\nFIXTURE_SECRET=fixture-secret-before\n")
        mod.TARGETS["fixture"] = target = mod.Target(project, "app", project + "-app")
        ops = FixtureOps(root, Path(temp) / "state")
        ops.initialize()
        before = production_ids(ops, project)
        runs = []
        try:
            ops.compose(target, "up", "--detach", "--pull", "never", capture=True)
            original = ops.live(target)
            sibling = ops.inspect("container", project + "-sibling")["Id"]

            # 1. A reviewed change: begin before editing, plan (redacted), apply with a check inside the new container.
            quiet(ops.config_begin, "fixture")
            runs.append(sorted(ops.state.iterdir(), key=lambda p: p.stat().st_mtime)[-1].name)
            env.write_text(orphans + "FIXTURE_HOST=10.10.0.23\nFIXTURE_SECRET=fixture-secret-after\nFIXTURE_USERNAME=default\n")
            plan = quiet(ops.config_plan, runs[0])
            for line in ("environment.FIXTURE_HOST: changed", "environment.FIXTURE_SECRET: changed", "environment.FIXTURE_USERNAME: added"):
                assert line in plan, plan
            for value in ("fixture-secret", "10.10.0.23"):
                assert value not in plan, "plan printed an environment value"
            check = Path(temp) / "check.sh"
            check.write_text('test "$FIXTURE_HOST" = 10.10.0.23 && test "$SAAS_TARGET" = fixture && valkey-cli ping | grep -qx PONG\n')
            quiet(ops.config_apply, runs[0], check)
            applied = ops.live(target)
            receipt = ops.load(runs[0])[1]
            assert receipt["status"] == "config-applied", receipt["status"]
            assert applied["Id"] != original["Id"] and applied["Id"] == receipt["applied_container"]
            assert applied["Image"] == original["Image"], "configuration change replaced the image"
            assert "FIXTURE_HOST=10.10.0.23" in applied["Config"]["Env"]
            ops.baseline(target)  # the next code release accepts the applied configuration
            assert ops.inspect("container", project + "-sibling")["Id"] == sibling, "apply removed or recreated a sibling service"

            # 2. Edited first, begun afterwards: the restore point comes from run 1's saved copy. Readiness fails -> restore.
            env.write_text(orphans + "FIXTURE_HOST=10.10.0.23\nFIXTURE_SECRET=fixture-secret-after\nFIXTURE_USERNAME=default\nFIXTURE_FAIL=1\n")
            quiet(ops.config_begin, "fixture")
            runs.append(sorted(ops.state.iterdir(), key=lambda p: p.stat().st_mtime)[-1].name)
            assert ops.load(runs[1])[1]["restore_point"] == runs[0]
            quiet(ops.config_plan, runs[1])
            try:
                quiet(ops.config_apply, runs[1])
            except mod.OpsError:
                pass
            else:
                raise AssertionError("A container that exits at start was accepted")
            restored = ops.live(target)
            assert ops.load(runs[1])[1]["status"] == "config-restored"
            assert restored["Image"] == original["Image"] and "FIXTURE_HOST=10.10.0.23" in restored["Config"]["Env"]
            assert not any(item.startswith("FIXTURE_FAIL=") for item in restored["Config"]["Env"])
            assert ops.live_config_hash(restored) == receipt["config_hash"]

            # 3. Run 1 no longer owns the running container, so it cannot roll back over the restore.
            try:
                ops.rollback(runs[0])
            except mod.OpsError:
                pass
            else:
                raise AssertionError("An old configuration run rolled back a newer container")

            # 4. Fix the files, apply again, then roll that change back manually.
            env.write_text(orphans + "FIXTURE_HOST=10.10.0.24\nFIXTURE_SECRET=fixture-secret-after\nFIXTURE_USERNAME=default\n")
            quiet(ops.config_begin, "fixture")
            runs.append(sorted(ops.state.iterdir(), key=lambda p: p.stat().st_mtime)[-1].name)
            quiet(ops.config_plan, runs[2])
            quiet(ops.config_apply, runs[2])
            assert "FIXTURE_HOST=10.10.0.24" in ops.live(target)["Config"]["Env"]
            # The applied container dies after readiness: rollback still recovers it.
            ops.docker("stop", "--time", "1", project + "-app", capture=True)
            quiet(ops.rollback, runs[2])
            back = ops.live(target)
            assert ops.load(runs[2])[1]["status"] == "config-rolled-back"
            assert "FIXTURE_HOST=10.10.0.23" in back["Config"]["Env"] and back["Image"] == original["Image"]
            assert ops.inspect("container", project + "-sibling")["Id"] == sibling, "a sibling service was touched"

            # 5. The files still hold the rolled-back values: begin must use the saved copy that created the running
            #    container (run 3's previous configuration, recreated by its rollback), verified against the container's
            #    environment and networks; once the files are reverted they are accepted directly.
            quiet(ops.config_begin, "fixture")
            runs.append(sorted(ops.state.iterdir(), key=lambda p: p.stat().st_mtime)[-1].name)
            assert ops.load(runs[2])[1]["restored_container"] == ops.live(target)["Id"]
            assert ops.load(runs[3])[1]["restore_point"] == runs[2], ops.load(runs[3])[1]["restore_point"]
            env.write_text(orphans + "FIXTURE_HOST=10.10.0.23\nFIXTURE_SECRET=fixture-secret-after\nFIXTURE_USERNAME=default\n")
            quiet(ops.config_begin, "fixture")
            runs.append(sorted(ops.state.iterdir(), key=lambda p: p.stat().st_mtime)[-1].name)
            assert ops.load(runs[4])[1]["restore_point"] == "current files"
        finally:
            ops.compose(target, "down", "--remove-orphans", capture=True)
            for run_id in runs:
                with contextlib.suppress(mod.OpsError):
                    # Untag only: the pinned image keeps its digest reference.
                    ops.docker("image", "rm", "saas-ops/rollback:" + run_id, capture=True)
            mod.TARGETS.pop("fixture", None)
            assert production_ids(ops, project) == before, "Production container identities changed"
            assert not ops.docker("ps", "--all", "--quiet", "--filter", "name=" + project, capture=True).strip(), "Fixture containers remain"
        assert ops.inspect("image", image)["Id"], "Pinned Valkey image was removed"
    print("Real Docker: config begin/plan (redacted)/apply with check, restore after failed readiness, restore point "
          "from a saved run, stale rollback refusal, rollback of a stopped container, sibling service untouched with "
          "COMPOSE_REMOVE_ORPHANS=true passed; image kept; production containers unchanged.")


if __name__ == "__main__":
    os.umask(0o077)
    main()
