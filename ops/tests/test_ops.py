"""Safety regression tests. All production deployment operations use an in-memory engine."""
import contextlib
import copy
import importlib.util
import io
import json
import os
import shutil
import socket
from pathlib import Path
import subprocess
import sys
import tarfile
import tempfile
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import saas_ops as mod


OLD = "sha256:" + "1" * 64
NEW = "sha256:" + "2" * 64
RUN = "dimadb-123456abcdef"


class FakeOps(mod.Ops):
    def __init__(self, root, state):
        super().__init__(root, state)
        self.calls = []
        self.archives = []  # tar streams piped into `docker cp -`
        self.objects = {}
        self.current = {"Id": "old-container", "Image": OLD}
        self.fail_candidate = False
        self.fail_rollback = False
        self.config_changed = False
        self.fail_labels = set()
        self.production = False  # config tests opt in to stand in for /root/saas

    def inspect(self, kind, name, missing=False):
        obj = self.objects.get((kind, name))
        if obj is None and not missing:
            raise mod.OpsError("Missing object")
        return copy.deepcopy(obj)

    def docker(self, *args, **kwargs):
        self.calls.append(args)
        if kwargs.get("stdin_file") is not None:
            self.archives.append(kwargs["stdin_file"].read())
        if args[:2] == ("container", "rm"):
            for key, value in list(self.objects.items()):
                if key[0] == "container" and value["Id"] == args[-1]:
                    del self.objects[key]
        return ""

    def live(self, target):
        return copy.deepcopy(self.current)

    def target_container(self, target):
        return copy.deepcopy(self.current) if self.current else None

    def unchanged(self, receipt, target):
        if self.config_changed:
            raise mod.OpsError("Configuration changed")
        return self.live(target)

    def replace_container(self, path, receipt, target, image, label, previous=False):
        self.calls.append(("replace", target.service, image, label) + (("previous",) if previous else ()))
        self.current = {"Id": label + "-container", "Image": image}
        if (image == NEW and self.fail_candidate) or (image == OLD and self.fail_rollback) or label in self.fail_labels:
            raise mod.OpsError("Readiness failed")
        return self.current["Id"]

    def production_root(self):
        if not self.production:
            super().production_root()


class OpsTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.root = Path(self.temp.name) / "repo"
        self.root.mkdir()
        self.ops = FakeOps(self.root, Path(self.temp.name) / "state")
        self.ops.initialize()
        self.path = self.ops.state / RUN
        self.path.mkdir()
        self.receipt = {"run": RUN, "repo": str(self.root), "target": "dimadb", "status": "verified",
                        "baseline_container": "old-container", "baseline_image": OLD, "image": NEW,
                        "resources": [], "tag": "saas-ops/dimadb:" + RUN}
        self.ops.save(self.path, self.receipt)
        self.ops.objects[("image", NEW)] = {"Id": NEW, "Config": {"Labels": self.labels()}}

    def tearDown(self):
        self.temp.cleanup()

    def labels(self):
        return {mod.OWNER + ".repo": self.ops.repo_id, mod.OWNER + ".run": RUN}

    def saved(self):
        return self.ops.load(RUN)[1]

    def test_no_arguments_have_no_side_effects(self):
        with patch.object(mod, "Ops") as engine, contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(mod.main([]), 0)
            engine.assert_not_called()

    def test_all_and_container_names_are_not_targets(self):
        for target in ("all", "backend", "dima-server", "postgres", "NPM", "api;docker", "../piper"):
            with contextlib.redirect_stderr(io.StringIO()), self.assertRaises(SystemExit):
                mod.main(["build", target])

    def test_run_path_traversal_is_rejected(self):
        for value in ("../anything", "/root", "piper", RUN + "/../../"):
            with self.assertRaises(mod.OpsError):
                self.ops.path(value)

    def test_deployment_requires_successful_verification(self):
        for state in ("built", "verifying", "verify-failed", "cleaned"):
            self.receipt["status"] = state
            self.ops.save(self.path, self.receipt)
            with self.assertRaises(mod.OpsError):
                self.ops.deploy(RUN)
        self.assertEqual(self.ops.calls, [])

    def test_deployment_refuses_leftover_tests(self):
        self.receipt["resources"] = [{"kind": "container", "name": "leftover"}]
        self.ops.save(self.path, self.receipt)
        with self.assertRaises(mod.OpsError):
            self.ops.deploy(RUN)
        self.assertEqual(self.ops.calls, [])

    def test_stale_container_or_environment_cannot_deploy(self):
        self.ops.current["Id"] = "someone-elses-release"
        with self.assertRaises(mod.OpsError):
            self.ops.deploy(RUN)
        self.ops.current["Id"] = "old-container"
        self.ops.config_changed = True
        with self.assertRaises(mod.OpsError):
            self.ops.deploy(RUN)
        self.assertEqual(self.ops.calls, [])

    def test_deploy_promotes_same_image_without_building(self):
        self.ops.deploy(RUN)
        self.assertEqual(self.ops.current["Image"], NEW)
        self.assertEqual(self.saved()["status"], "deployed")
        self.assertEqual(self.ops.calls, [("tag", OLD, "saas-ops/rollback:" + RUN),
                                        ("replace", "dimadb", NEW, "deploy")])

    def test_readiness_failure_restores_previous_image(self):
        self.ops.fail_candidate = True
        with self.assertRaises(mod.OpsError):
            self.ops.deploy(RUN)
        self.assertEqual(self.ops.current["Image"], OLD)
        self.assertEqual(self.saved()["status"], "rolled-back")

    def test_rollback_failure_is_not_reported_as_success(self):
        self.ops.fail_candidate = self.ops.fail_rollback = True
        with self.assertRaises(mod.OpsError), contextlib.redirect_stderr(io.StringIO()):
            self.ops.deploy(RUN)
        self.assertEqual(self.saved()["status"], "rollback-failed")

    def test_old_receipt_cannot_roll_back_newer_deployment(self):
        self.ops.deploy(RUN)
        self.ops.current["Id"] = "newer-release"
        with self.assertRaises(mod.OpsError):
            self.ops.rollback(RUN)
        self.assertEqual(self.ops.current["Id"], "newer-release")

    def test_current_release_can_roll_back(self):
        self.ops.deploy(RUN)
        self.ops.rollback(RUN)
        self.assertEqual(self.ops.current["Image"], OLD)

    def test_manual_rollback_failure_preserves_recovery_state(self):
        self.ops.deploy(RUN)
        self.ops.fail_rollback = True
        with self.assertRaises(mod.OpsError):
            self.ops.rollback(RUN)
        self.assertEqual(self.saved()["status"], "rollback-failed")
        self.ops.calls.clear()
        self.ops.cleanup(RUN)
        self.assertEqual(self.ops.calls, [])

    def test_cleanup_refuses_unowned_resources_even_with_expected_name(self):
        name = "saas-ops-" + RUN + "-app"
        self.receipt["resources"] = [{"kind": "container", "name": name}]
        self.ops.objects[("container", name)] = {"Id": "production-id", "Config": {"Labels": {}}}
        with self.assertRaises(mod.OpsError):
            self.ops.cleanup_resources(self.path, self.receipt)
        self.assertEqual(self.ops.calls, [])

    def test_cleanup_refuses_production_name_even_with_labels(self):
        self.receipt["resources"] = [{"kind": "container", "name": "dimadb"}]
        self.ops.objects[("container", "dimadb")] = {"Id": "production-id", "Config": {"Labels": self.labels()}}
        with self.assertRaises(mod.OpsError):
            self.ops.cleanup_resources(self.path, self.receipt)
        self.assertEqual(self.ops.calls, [])

    def test_cleanup_uses_inspected_id_and_only_removes_owned_test(self):
        name = "saas-ops-" + RUN + "-app"
        self.receipt["resources"] = [{"kind": "container", "name": name}]
        self.ops.objects[("container", name)] = {"Id": "test-id", "Config": {"Labels": self.labels()}}
        self.ops.objects[("container", "production")] = {"Id": "production-id"}
        self.ops.cleanup_resources(self.path, self.receipt)
        self.assertEqual(self.ops.calls, [("container", "rm", "--force", "--volumes", "test-id")])
        self.assertIn(("container", "production"), self.ops.objects)
        self.assertEqual(self.receipt["resources"], [])

    def test_cleanup_preserves_deployed_candidate_and_rollback(self):
        self.ops.deploy(RUN)
        self.ops.calls.clear()
        self.ops.cleanup(RUN)
        self.assertEqual(self.ops.calls, [])
        self.assertEqual(self.saved()["status"], "deployed")

    def test_behavior_script_is_readable_by_non_root_candidate(self):
        check = self.root / "check.mjs"
        check.write_text("process.exit(0)")
        check.chmod(0o600)
        with patch.object(self.ops, "verify_container") as verify:
            self.ops.verify(RUN, check)
        copied = verify.call_args.args[3]
        self.assertEqual(copied.stat().st_mode & 0o777, 0o644)
        self.assertEqual(copied.read_bytes(), check.read_bytes())
        self.assertEqual(self.ops.state.stat().st_mode & 0o777, 0o700)

    def test_receipt_records_the_check_and_its_options(self):
        check = self.root / "ops/checks/thing.mjs"
        (check.parent / "thing-fixtures").mkdir(parents=True)
        check.write_text("process.exit(0)")
        (check.parent / "thing-fixtures/env.json").write_text("{}")
        with patch.object(self.ops, "verify_container"):
            self.ops.verify(RUN, check, fixtures=check.parent / "thing-fixtures", test_env=check.parent / "thing-fixtures/env.json",
                            dependencies=["mongo", "redis", "mongo"])
        recorded = self.saved()["check"]
        self.assertEqual({key: recorded[key] for key in ("file", "dependencies", "fixtures", "test_env", "passed")},
                         {"file": "ops/checks/thing.mjs", "dependencies": ["mongo", "redis"], "fixtures": "ops/checks/thing-fixtures",
                          "test_env": "ops/checks/thing-fixtures/env.json", "passed": True})
        self.assertGreater(recorded["started_at"], 1_700_000_000)

    def test_failed_behavior_check_cleans_up_and_blocks_deploy(self):
        check = self.root / "check.py"
        check.write_text("raise RuntimeError('test failure')")
        def failing(*args):
            receipt = args[1]
            name = "saas-ops-" + RUN + "-app"
            self.ops.add_resource(self.path, receipt, "container", name)
            self.ops.objects[("container", name)] = {"Id": "test-id", "Config": {"Labels": self.labels()}}
            raise mod.OpsError("Behavior check failed")
        with patch.object(self.ops, "verify_container", side_effect=failing), self.assertRaises(mod.OpsError):
            self.ops.verify(RUN, check)
        self.assertEqual(self.saved()["status"], "verify-failed")
        self.assertEqual(self.saved()["resources"], [])
        with self.assertRaises(mod.OpsError):
            self.ops.deploy(RUN)

    def test_image_labels_must_match_run_before_deploy(self):
        self.ops.objects[("image", NEW)]["Config"]["Labels"] = {}
        with self.assertRaises(mod.OpsError):
            self.ops.deploy(RUN)
        self.assertEqual(self.ops.calls, [])

    def test_release_config_only_contains_selected_service_and_exact_image(self):
        config = {"services": {"dimadb": {"build": {"context": "x"}, "image": "dimadb:latest", "container_name": "dimadb"},
                               "unrelated": {"image": "postgres"}}, "networks": {"databases": {"external": True}}}
        mod.atomic_json(self.path / "compose.json", config)
        self.receipt.update(saved_config_digest=mod.digest(json.dumps(config).encode()), config_hash="canonical")
        file = self.ops.release_config(self.path, self.receipt, mod.TARGETS["dimadb"], NEW, "deploy")
        actual = json.loads(file.read_text())
        self.assertEqual(list(actual["services"]), ["dimadb"])
        service = actual["services"]["dimadb"]
        self.assertNotIn("build", service)
        self.assertEqual(service["image"], NEW)
        self.assertEqual(service["pull_policy"], "never")
        self.assertEqual(file.stat().st_mode & 0o777, 0o600)
        config["services"]["dimadb"]["privileged"] = True
        mod.atomic_json(self.path / "compose.json", config)
        with self.assertRaises(mod.OpsError):
            self.ops.release_config(self.path, self.receipt, mod.TARGETS["dimadb"], NEW, "deploy")

    def test_production_command_has_no_build_pull_dependencies_or_other_services(self):
        target = mod.TARGETS["dimadb"]
        with patch.object(self.ops, "release_config", return_value=self.path / "deploy.json"), \
             patch.object(self.ops, "compose") as compose, patch.object(self.ops, "readiness"):
            mod.Ops.replace_container(self.ops, self.path, self.receipt, target, NEW, "deploy")
            self.assertEqual(compose.call_args.args[1:], ("up", "--detach", "--no-build", "--no-deps", "--pull", "never", "--force-recreate", "--remove-orphans=false", "dimadb"))

    def test_bundle_publish_preserves_mount_inode_and_old_assets(self):
        source, destination = self.root / "candidate", self.root / "live"
        source.mkdir()
        destination.mkdir()
        (source / "index.html").write_text('new page')
        (source / "asset-new.js").write_text('new asset')
        (source / "es").mkdir()
        (source / "es/index.html").write_text('translated page')
        (destination / "index.html").write_text('old page')
        (destination / "asset-old.js").write_text('old asset')
        (destination / "removed-page.html").write_text('old page')
        inode = destination.stat().st_ino
        mask = os.umask(0o077)
        try:
            self.ops.publish(source, destination)
        finally:
            os.umask(mask)
        self.assertEqual(destination.stat().st_ino, inode)
        self.assertEqual((destination / "index.html").read_text(), 'new page')
        self.assertTrue((destination / "asset-old.js").is_file())
        self.assertFalse((destination / "removed-page.html").exists())
        self.assertEqual((destination / "es").stat().st_mode & 0o777, 0o755)
        self.assertEqual((destination / "es/index.html").stat().st_mode & 0o777, 0o644)

    def test_bundle_tampering_is_rejected(self):
        bundle = self.path / "bundle"
        bundle.mkdir()
        (bundle / "index.html").write_text("tested")
        self.receipt["artifact_digest"] = mod.tree_hash(bundle)
        (bundle / "index.html").write_text("untested")
        with self.assertRaises(mod.OpsError):
            self.ops.artifact(self.path, self.receipt, mod.TARGETS["site"])

    def test_symlinks_cannot_publish_outside_live_directory(self):
        source, live, unrelated = self.root / "candidate", self.root / "live", self.root / "unrelated"
        for path in (source, live, unrelated):
            path.mkdir()
        (source / "nested").mkdir()
        (source / "nested/index.html").write_text("page")
        (live / "nested").symlink_to(unrelated, target_is_directory=True)
        with self.assertRaises(mod.OpsError):
            self.ops.publish(source, live)
        self.assertFalse((unrelated / "index.html").exists())

    def test_worktree_snapshot_uses_isolated_source_and_preserves_owner(self):
        subprocess.run(["git", "init", "-q", str(self.root)], check=True)
        project = self.root / "dimadb"
        project.mkdir()
        (project / "source.js").write_text("committed")
        subprocess.run(["git", "-C", str(self.root), "add", "."], check=True)
        subprocess.run(["git", "-C", str(self.root), "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-qm", "fixture"], check=True)
        worktree = Path(self.temp.name) / "isolated"
        subprocess.run(["git", "-C", str(self.root), "worktree", "add", "--detach", "-q", str(worktree)], check=True)
        (project / "source.js").write_text("unrelated unfinished change")
        (worktree / "dimadb/source.js").write_text("verified feature")
        self.ops.snapshot(mod.TARGETS["dimadb"], self.path / "source", worktree)
        self.assertEqual((self.path / "source/source.js").read_text(), "verified feature")
        self.assertEqual((project / "source.js").read_text(), "unrelated unfinished change")
        self.assertEqual(self.ops.root, self.root)
        with self.assertRaises(mod.OpsError):
            self.ops.source_root(worktree / "dimadb")
        unrelated = Path(self.temp.name) / "other"
        subprocess.run(["git", "init", "-q", str(unrelated)], check=True)
        with self.assertRaises(mod.OpsError):
            self.ops.source_root(unrelated)

    def test_source_snapshot_excludes_secrets_outputs_and_preserves_edits(self):
        subprocess.run(["git", "init", "-q", str(self.root)], check=True)
        project = self.root / "dimadb"
        project.mkdir()
        (project / "source.js").write_text("current uncommitted source")
        (project / "static").mkdir()
        (project / "static/index.html").write_text("test asset")
        (project / ".env").write_text("SECRET=do-not-copy")
        (project / "data").mkdir()
        (project / "data/prod.json").write_text("private")
        (project / "dist").mkdir()
        (project / "dist/index.html").write_text("live")
        previous_umask = os.umask(0o077)
        try:
            self.ops.snapshot(mod.TARGETS["dimadb"], self.path / "source")
        finally:
            os.umask(previous_umask)
        self.assertEqual((self.path / "source").stat().st_mode & 0o777, 0o755)
        self.assertEqual((self.path / "source/static").stat().st_mode & 0o777, 0o755)
        self.assertEqual(sorted(f.name for f in mod.files_under(self.path / "source")), ["index.html", "source.js"])
        self.assertEqual((project / "source.js").read_text(), "current uncommitted source")
        self.assertEqual((project / "dist/index.html").read_text(), "live")

    def test_docker_and_compose_environment_overrides_are_removed(self):
        with patch.dict(os.environ, {"DOCKER_HOST": "tcp://remote", "COMPOSE_FILE": "wrong.yml", "TWITCH_TOKEN": "secret"}):
            env = mod.clean_env()
        self.assertNotIn("DOCKER_HOST", env)
        self.assertNotIn("COMPOSE_FILE", env)
        self.assertNotIn("TWITCH_TOKEN", env)

    def test_dimafx_readiness_needs_no_node_and_still_reports_failure(self):
        # The Go image has no Node, and a rollback restores a Node image without curl: BusyBox wget is in both.
        target = mod.TARGETS["dimafx-server"]
        self.ops.objects[("container", "app")] = {"Id": "app-id", "Image": NEW, "RestartCount": 0, "State": {"Running": True}}
        self.ops.readiness("app", target, image=NEW)
        self.assertEqual(self.ops.calls[-1], ("exec", "app-id", "wget", "-q", "-O", "/dev/null", "-T", "3", "-Y", "off",
                                              "http://127.0.0.1:8080/health"))
        with patch.object(self.ops, "docker", side_effect=mod.OpsError("wget failed")), patch("time.sleep"), \
             patch("time.monotonic", side_effect=[0, 1, 200]), self.assertRaisesRegex(mod.OpsError, "timed out"):
            self.ops.readiness("app", target, image=NEW)

    def test_explicit_test_database_settings_survive_defaults_but_storage_stays_disposable(self):
        settings = self.root / "test-env.json"
        settings.write_text(json.dumps({"DIMADB_REDIS_DRAGONFLY": "redis://redis:6379", "DATA_DIR": "/data"}))
        check = self.root / "check.mjs"
        check.write_text("process.exit(0)")
        inspected = {"Id": "test-id", "Config": {"Labels": self.labels()}}
        with patch.object(self.ops, "readiness"), patch.object(self.ops, "inspect", return_value=inspected):
            self.ops.verify_container(self.path, self.receipt, mod.TARGETS["dimadb"], check, None, settings, ())
        create = next(call for call in self.ops.calls if call[0] == "create")
        self.assertIn("DIMADB_REDIS_DRAGONFLY=redis://redis:6379", create)
        self.assertIn("DATA_DIR=/tmp/saas-data", create)
        self.assertNotIn("DATA_DIR=/data", create)
        self.assertEqual(create[create.index("--network") + 1], "none")
        self.assertNotIn("--env-file", create)
        self.assertNotIn("--mount", create)
        self.assertNotIn("--privileged", create)

    def test_cross_checkout_production_deploy_is_rejected(self):
        with self.assertRaises(mod.OpsError):
            mod.Ops.unchanged(self.ops, self.receipt, mod.TARGETS["dimadb"])

    def test_two_operations_cannot_share_checkout_lock(self):
        with self.ops.lock(), self.assertRaises(mod.OpsError):
            with mod.Ops(self.root, self.ops.state).lock():
                pass

    def cron_pair(self):
        plan = "cron-abcdefabc123"
        path = self.ops.state / plan
        path.mkdir()
        old = {"services": {"dima-cron": {"command": ["node", "dist/workers/cron.index.js"],
                                          "container_name": "dima-cron", "environment": {"KEEP": "1"}}}}
        new = copy.deepcopy(old)
        new["services"]["dima-cron"].update(command=["/app/cron"], build={
            "context": str(self.root / "cron-go-trio"), "dockerfile": "Dockerfile"})
        mod.atomic_json(path / "previous-compose.json", old)
        mod.atomic_json(path / "compose.json", new)
        self.ops.current["Config"] = {"Cmd": old["services"]["dima-cron"]["command"],
                                      "Labels": {mod.OWNER + ".config-hash": "old"}}
        self.ops.save(path, dict(self.receipt, run=plan, target="cron", kind="config", status="config-planned",
                                 previous_config_hash="old", config_hash="new", config_digest="full",
                                 previous_saved_config_digest=mod.digest(json.dumps(old).encode())))
        self.ops.production = True
        return plan, old, new

    def test_cron_transition_rejects_environment_drift_and_standalone_apply(self):
        plan, old, new = self.cron_pair()
        with patch.object(self.ops, "config", return_value=(new, "new", "full")):
            self.assertEqual(self.ops.cron_transition(plan)[1], old)
            with self.assertRaisesRegex(mod.OpsError, "paired image"):
                self.ops.config_apply(plan)
            new["services"]["dima-cron"]["environment"]["KEEP"] = "2"
            with self.assertRaisesRegex(mod.OpsError, "only the Go build"):
                self.ops.cron_transition(plan)
        with self.assertRaisesRegex(mod.OpsError, "only to cron"):
            self.ops.build("api", cron_plan=plan)
        self.assertFalse(self.ops.calls)

    def test_cron_process_probe_requires_domain_parent_and_all_children(self):
        import runpy
        check = runpy.run_path(str(mod.ROOT / "ops/checks/cron-go-health.py"))
        workers = check["WORKERS"]
        consumers = check["CONSUMERS"]
        self.assertEqual((len(workers), len(consumers)), (31, 15))
        self.assertNotIn("eventsub-reconciliation", workers)

        class Proc:
            st_uid = 10001

            def __init__(self, pid, parent, *args):
                self.name, self.parent, self.args = str(pid), parent, args

            def __truediv__(self, filename):
                return self

            def read_bytes(self):
                return "\0".join(["/app/cron", *self.args, ""]).encode()

            def read_text(self):
                return f"{self.name} (cron) S {self.parent} " + "1 " * 24

            def stat(self):
                return self

        processes = [Proc(1, 0)] + [Proc(i, 1, "--worker=" + w) for i, w in enumerate(workers, 2)]
        parent = workers.index("domain-events") + 2
        processes += [Proc(i, parent, "--worker=domain-events", "--consumer=" + c)
                      for i, c in enumerate(consumers, 100)]
        with patch.object(Path, "glob", return_value=processes), patch("os.readlink", return_value="/app/cron"):
            self.assertEqual(len(check["snapshot"]()), 47)
            zombie = Proc(200, 1)
            zombie.read_text = lambda: "200 (cron) Z 1 " + "1 " * 24
            processes.append(zombie)
            with self.assertRaisesRegex(RuntimeError, "Dead process"):
                check["snapshot"]()
            processes.pop()
            processes[-1].parent = 1
            with self.assertRaises(RuntimeError):
                check["snapshot"]()
            processes.pop()
            with self.assertRaises(RuntimeError):
                check["snapshot"]()

    def test_cutover_waits_for_consumers_then_requires_stability(self):
        import runpy
        check = runpy.run_path(str(mod.ROOT / "ops/checks/cron-go-health.py"))["check_stable"]
        with patch.dict(check.__globals__, snapshot=unittest.mock.Mock(side_effect=[RuntimeError(), 1, 1])), \
             patch("time.sleep") as sleep:
            check()
            self.assertEqual([call.args for call in sleep.call_args_list], [(0.5,), (8,)])
        with patch.dict(check.__globals__, snapshot=unittest.mock.Mock(side_effect=[1, 2])), \
             patch("time.sleep"), self.assertRaisesRegex(RuntimeError, "changed"):
            check()
        with patch.dict(check.__globals__, snapshot=unittest.mock.Mock(side_effect=RuntimeError("missing"))), \
             patch("time.monotonic", side_effect=[0, 26]), self.assertRaisesRegex(RuntimeError, "missing"):
            check()

    def test_cron_candidate_runtime_and_verification_inputs(self):
        target = mod.TARGETS["cron"]
        self.receipt["target"] = "cron"
        cfg = self.ops.objects[("image", NEW)]["Config"]
        cfg.update(Cmd=["/app/cron"], Entrypoint=None, User="10001:10001", Env=["NODE_ENV=production"])
        self.ops.artifact(self.path, self.receipt, target)
        for key, bad in dict(Cmd=["node"], Entrypoint=["sh"], User="root", Env=[]).items():
            with self.subTest(key=key), patch.dict(cfg, {key: bad}), self.assertRaisesRegex(mod.OpsError, "production Go"):
                self.ops.artifact(self.path, self.receipt, target)
        source = self.path / "source"
        checks = source / "checks"
        checks.mkdir(parents=True)
        check, env = checks / "verify.sh", checks / "test-env.json"
        check.write_text("exit 0")
        env.write_text("{}")
        self.receipt.update(status="built", source_digest=mod.tree_hash(source))
        self.ops.save(self.path, self.receipt)
        with self.assertRaisesRegex(mod.OpsError, "full isolated"):
            self.ops.verify(RUN, check, test_env=env, dependencies=["mongo"])
        def compile_cases(argv, cwd, env):
            self.assertEqual(cwd, source)
            self.assertEqual((env["CGO_ENABLED"], env["GOPROXY"], argv[-1]), ("0", "off", "./checks/cases"))
            argv[-2].write_bytes(b"fixture")
        with patch.object(mod.shutil, "which", return_value="/tools/go"), patch.object(mod, "run", compile_cases), \
             patch.object(self.ops, "verify_container"), contextlib.redirect_stdout(io.StringIO()):
            self.ops.verify(RUN, check, test_env=env, dependencies=["mongo", "redis"])
        self.assertEqual(self.saved()["fixture_digest"], mod.digest(b"fixture"))

    def test_interrupted_cron_rollback_requires_own_release(self):
        plan, old, new = self.cron_pair()
        run = "cron-0123456789ab"
        path = self.ops.state / run
        path.mkdir()
        for state, image in (("deploying", NEW), ("deploy-failed", NEW), ("rolling-back", OLD), ("rollback-failed", OLD)):
            with self.subTest(state=state):
                self.ops.save(path, dict(self.receipt, run=run, status=state, target="cron", cron_plan=plan))
                labels = {mod.OWNER + ".cron-cutover": "different"}
                self.ops.current = {"Image": image, "Config": {"Labels": labels}, "State": {"Running": False}}
                with self.assertRaisesRegex(mod.OpsError, "no longer owns"):
                    self.ops.rollback(run)
                labels[mod.OWNER + ".cron-cutover"] = run
                with contextlib.redirect_stdout(io.StringIO()):
                    self.ops.rollback(run)
                self.assertEqual(self.ops.calls[-1], ("replace", "dima-cron", OLD, "rollback", "previous"))
                self.assertEqual(self.ops.load(run)[1]["restored_container"], "rollback-container")

    def test_cron_paired_manual_and_automatic_rollback(self):
        plan, old, new = self.cron_pair()
        original = self.ops.current.copy()
        for healthy in (True, False):
            with self.subTest(healthy=healthy):
                self.ops.current = original.copy()
                with patch.object(self.ops, "config", return_value=(new, "new", "full")), \
                     patch.object(self.ops, "snapshot", side_effect=lambda target, dest, src:
                                  (dest.mkdir(), (dest / target.dockerfile).write_text("FROM scratch"))), \
                     patch.object(self.ops, "inspect", return_value={"Id": NEW}), contextlib.redirect_stdout(io.StringIO()):
                    self.ops.build("cron", cron_plan=plan)
                path = next(p for p in self.ops.state.glob("cron-*") if self.ops.load(p.name)[1]["status"] == "built")
                _, receipt, _ = self.ops.load(path.name)
                receipt.update(status="verified", fixture_digest="fixture")
                self.ops.save(path, receipt)
                self.ops.calls.clear()
                with patch.object(self.ops, "artifact"), patch.object(self.ops, "check_file"), \
                     patch.object(self.ops, "run_check", side_effect=None if healthy else mod.OpsError("tree missing")), \
                     contextlib.redirect_stdout(io.StringIO()):
                    if healthy:
                        self.ops.deploy(path.name)
                        self.ops.cleanup(path.name)
                        self.ops.rollback(path.name)
                    else:
                        with self.assertRaisesRegex(mod.OpsError, "tree missing"):
                            self.ops.deploy(path.name)
                self.assertEqual(self.ops.calls[-1], ("replace", "dima-cron", OLD, "rollback", "previous"))
                for label, image, cmd, config_hash in (("deploy", NEW, ["/app/cron"], "new"),
                                                        ("rollback", OLD, ["node", "dist/workers/cron.index.js"], "old")):
                    service = json.loads((path / (label + ".json")).read_text())["services"]["dima-cron"]
                    self.assertEqual((service["image"], service["command"], service["labels"][mod.OWNER + ".config-hash"]),
                                     (image, cmd, config_hash))
                    self.assertEqual(service["environment"], {"KEEP": "1"})

    def cron_build(self, dockerfile, extra=()):
        def snapshot(target, destination, source_dir):
            destination.mkdir()
            (destination / target.dockerfile).write_text(dockerfile)
            for name in extra:
                (destination / name).parent.mkdir(parents=True, exist_ok=True)
                (destination / name).write_text("")
        with patch.object(self.ops, "baseline", return_value=(self.ops.current, {"services": {"dima-cron": {"command": ["/app/cron"]}}}, "hash", "digest")), \
             patch.object(self.ops, "snapshot", side_effect=snapshot), \
             patch.object(self.ops, "inspect", return_value={"Id": NEW}), contextlib.redirect_stdout(io.StringIO()):
            self.ops.build("cron")
        return json.loads(next(self.ops.state.glob("cron-*/receipt.json")).read_text())

    def test_cron_build_is_a_plain_image_build_with_no_compiler_step(self):
        receipt = self.cron_build("FROM golang:1.25-alpine\nRUN go build ./cmd/cron\n")
        self.assertEqual(receipt["status"], "built")
        self.assertEqual(receipt["image"], NEW)
        self.assertFalse([key for key in receipt if key.startswith("rust")])
        # One docker call in total: the image build. No compiler container, pull or cache.
        self.assertEqual([call[0] for call in self.ops.calls], ["build"])

    def test_cron_build_refuses_source_that_still_expects_rust_binaries(self):
        for dockerfile, extra in (("RUN install -m 0755 .saas-native/cron_index /usr/local/bin/cron_index\n", ()),
                                  ("FROM node:24-alpine\n", ("src/workers/cron_native_bridge.ts",))):
            with self.subTest(extra=extra), self.assertRaisesRegex(mod.OpsError, "still expects Rust worker binaries"):
                self.cron_build(dockerfile, extra)
            receipt = json.loads(sorted(self.ops.state.glob("cron-*/receipt.json"))[-1].read_text())
            self.assertEqual(receipt["status"], "build-failed")
            self.assertEqual(self.ops.calls, [])
            for stale in self.ops.state.glob("cron-*"):
                shutil.rmtree(stale)

    def test_shared_overlay_files_are_checked_before_api_bot_cron_and_site_builds(self):
        checked = []
        with patch.object(mod, "run", side_effect=lambda argv, **kw: checked.append([str(a) for a in argv]) or ""):
            (self.root / "scripts").mkdir(exist_ok=True)
            (self.root / mod.SHARED_FILE_CHECK).write_text("")
            self.ops.check_shared_files()
        # The helper's own checkout supplies the script; the source is only passed as data.
        self.assertEqual(checked, [["node", str(self.root / mod.SHARED_FILE_CHECK), "--check", "--root", str(self.root)]])
        self.assertEqual(mod.SHARED_FILE_TARGETS, {"api", "bot", "cron", "site"})

    def test_build_refuses_stale_shared_overlay_files(self):
        def stale(argv, **kw):
            raise mod.OpsError("node failed (exit 1)")
        (self.root / "scripts").mkdir(exist_ok=True)
        (self.root / mod.SHARED_FILE_CHECK).write_text("")
        with patch.object(mod, "run", side_effect=stale), self.assertRaisesRegex(mod.OpsError, "Shared overlay files are out of sync"):
            self.cron_build("FROM node:24-alpine\n")
        receipt = json.loads(next(self.ops.state.glob("cron-*/receipt.json")).read_text())
        self.assertEqual(receipt["status"], "build-failed")
        self.assertEqual(self.ops.calls, [])

    def test_build_takes_no_compiler_options(self):
        for option in ("--rust-cpus", "--rust-memory-gib", "--rust-feature-matrix"):
            with self.subTest(option=option), self.assertRaises(SystemExit), contextlib.redirect_stderr(io.StringIO()):
                mod.main(["build", "cron", option, "4"])
        with patch.object(mod, "Ops") as engine:
            mod.main(["build", "cron"])
            engine.return_value.build.assert_called_once_with("cron", None)

    def test_cron_plan_is_the_same_shape_as_every_other_container_target(self):
        output = io.StringIO()
        with patch.object(mod.Ops, "baseline", return_value=({"Image": OLD}, {}, "hash", "digest")), contextlib.redirect_stdout(output):
            self.assertEqual(mod.main(["plan", "cron"]), 0)
        self.assertEqual(sorted(json.loads(output.getvalue())), ["bulk_operations", "container", "current_image", "project",
                                                                 "rollback", "service", "target", "workflow"])

    def test_candidates_run_without_added_capabilities(self):
        check = self.root / "check.mjs"
        check.write_text("process.exit(0)")
        inspected = {"Id": "test-id", "Config": {"Labels": self.labels()}}
        for target in ("cron", "bot", "api"):
            self.ops.calls.clear()
            self.receipt["target"] = target
            with patch.object(self.ops, "readiness"), patch.object(self.ops, "inspect", return_value=inspected):
                self.ops.verify_container(self.path, self.receipt, mod.TARGETS[target], check, None, None, ())
            create = next(call for call in self.ops.calls if call[0] == "create")
            self.assertNotIn("--cap-add", create)
            self.assertEqual(create[create.index("--cap-drop") + 1], "ALL")

    def fixture_tree(self):
        fixtures = self.root / "fixtures"
        (fixtures / "nested").mkdir(parents=True)
        (fixtures / "providers.mjs").write_text("export {};")
        (fixtures / "nested" / "seed.json").write_text("{}")
        (fixtures / "tool").write_text("#!/bin/sh")
        fixtures.chmod(0o700)
        (fixtures / "providers.mjs").chmod(0o600)
        (fixtures / "tool").chmod(0o6755)
        (fixtures / "nested" / "seed.json").chmod(0o444)
        (fixtures / "nested").chmod(0o555)
        return fixtures

    def verify_with_fixtures(self, target, fixtures):
        check = self.root / "check.mjs"
        check.write_text("process.exit(0)")
        self.receipt["target"] = target
        inspected = {"Id": "test-id", "Config": {"Labels": self.labels()}}
        with patch.object(self.ops, "readiness"), patch.object(self.ops, "inspect", return_value=inspected):
            self.ops.verify_container(self.path, self.receipt, mod.TARGETS[target], check, fixtures, None, ("redis",))

    def test_fixtures_are_owned_by_the_candidate_user_not_the_host_user(self):
        # Agents run as dev (uid 1000); the candidate's root has no CAP_DAC_OVERRIDE and must still
        # be able to write call logs into /tmp/saas-fixtures. Entries go in as 0:0 and --archive lets
        # Docker hand them to the image's USER when one is set.
        fixtures = self.fixture_tree()
        for target in ("api", "bot", "cron", "analytics"):
            self.ops.calls.clear()
            self.ops.archives.clear()
            self.verify_with_fixtures(target, fixtures)
            copies = [call for call in self.ops.calls if call[0] == "cp"]
            self.assertEqual(copies[0], ("cp", "--archive", "-", "test-id:/tmp"))
            self.assertFalse(any(Path(str(call[1])) == fixtures for call in copies), "no plain docker cp of the host folder")
            self.assertEqual(len(self.ops.archives), 1)
            with tarfile.open(fileobj=io.BytesIO(self.ops.archives[0])) as tar:
                members = {member.name: member for member in tar.getmembers()}
                self.assertEqual(tar.extractfile("saas-fixtures/nested/seed.json").read(), b"{}")
            self.assertEqual(sorted(members), ["saas-fixtures", "saas-fixtures/nested", "saas-fixtures/nested/seed.json",
                                               "saas-fixtures/providers.mjs", "saas-fixtures/tool"])
            for member in members.values():
                self.assertEqual((member.uid, member.gid, member.uname, member.gname), (0, 0, "", ""), member.name)
            modes = {name: member.mode for name, member in members.items()}
            self.assertEqual(modes, {"saas-fixtures": 0o700, "saas-fixtures/providers.mjs": 0o600,
                                     "saas-fixtures/tool": 0o755,  # setuid/setgid bits are dropped
                                     "saas-fixtures/nested": 0o755, "saas-fixtures/nested/seed.json": 0o644})  # owner may write
        self.assertEqual(sorted(p.name for p in self.path.iterdir()), ["receipt.json", "test.log"], "the spooled archive is removed")
        self.assertEqual((fixtures / "nested").stat().st_mode & 0o7777, 0o555, "host files are never changed")

    def test_fixtures_with_anything_but_files_and_folders_are_refused_before_any_container(self):
        fixtures = self.fixture_tree()
        server = socket.socket(socket.AF_UNIX)
        self.addCleanup(server.close)
        specials = [lambda: os.mkfifo(fixtures / "special"), lambda: server.bind(str(fixtures / "special")),
                    lambda: (fixtures / "special").symlink_to("/etc/hostname")]
        for make in specials:
            make()
            self.ops.calls.clear()
            with self.assertRaises(mod.OpsError):
                self.verify_with_fixtures("api", fixtures)
            self.assertEqual(self.ops.calls, [], "no network, dependency or candidate was created")
            with self.assertRaises(mod.OpsError):
                mod.fixture_archive(fixtures, io.BytesIO())  # tarfile alone would skip a socket silently
            (fixtures / "special").unlink()
        self.assertEqual(self.ops.archives, [])
        with self.assertRaises(mod.OpsError):
            mod.fixture_archive(fixtures / "providers.mjs", io.BytesIO())

    def test_commands_can_read_a_binary_file_as_standard_input(self):
        with tempfile.TemporaryFile(dir=self.temp.name) as stream:
            stream.write(b"\x00\x80\xff" * 400)  # not UTF-8: passes through untouched despite text=True
            stream.seek(0)
            self.assertEqual(mod.run(["wc", "-c"], capture=True, stdin_file=stream).strip(), "1200")
            with self.assertRaises(mod.OpsError):
                mod.run(["wc", "-c"], stdin_text="x", stdin_file=stream)

    def test_cleanup_still_removes_compiler_directories_left_by_older_runs(self):
        for name in ("source", "rust-source", "rust-work", "rust-artifacts"):
            (self.path / name).mkdir()
        self.receipt["status"] = "verified"
        self.ops.save(self.path, self.receipt)
        self.ops.cleanup(RUN)
        self.assertFalse([entry.name for entry in self.path.iterdir() if entry.is_dir()])

    def stored_run(self, target, index, status="deployed", **extra):
        run = f"{target}-{index:012x}"
        path = self.ops.state / run
        for name in ("previous-bundle", "bundle"):
            (path / name).mkdir(parents=True)
            (path / name / "index.html").write_text(run)
        self.ops.save(path, {"run": run, "repo": str(self.root), "target": target, "status": status, "resources": [], **extra})
        return path

    def test_retention_keeps_the_newest_ten_releases_and_every_receipt(self):
        runs = [self.stored_run("site", index, deployed_at=1000 + index) for index in range(13)]
        other_target = self.stored_run("docs", 99, deployed_at=1)
        foreign = self.stored_run("site", 500, deployed_at=1)
        receipt = json.loads((foreign / "receipt.json").read_text())
        self.ops.save(foreign, {**receipt, "repo": "/another/checkout"})
        outside = Path(self.temp.name) / "outside"
        outside.mkdir()
        (outside / "keep.txt").write_text("unrelated")
        (runs[0] / "source").symlink_to(outside)
        self.assertEqual(self.ops.retain("site"), 3)
        for path in runs[:3]:
            self.assertFalse((path / "previous-bundle").exists() or (path / "bundle").exists())
            self.assertTrue(json.loads((path / "receipt.json").read_text())["pruned"])
        for path in [*runs[3:], other_target, foreign]:
            self.assertTrue((path / "previous-bundle/index.html").is_file() and (path / "bundle/index.html").is_file())
            self.assertNotIn("pruned", json.loads((path / "receipt.json").read_text()))
        self.assertEqual((outside / "keep.txt").read_text(), "unrelated")  # a symlink is never followed
        self.assertEqual(self.ops.retain("site"), 0)  # nothing left to trim

    def test_retention_orders_older_receipts_by_their_backup_time(self):
        runs = [self.stored_run("site", index) for index in range(12)]
        for age, path in enumerate(reversed(runs)):
            os.utime(path / "previous-bundle", (10_000 - age, 10_000 - age))
        self.ops.retain("site")
        self.assertEqual([(path / "bundle").exists() for path in runs], [False, False] + [True] * 10)

    def test_trimmed_runs_never_look_newer_than_the_releases_kept(self):
        runs = [self.stored_run("site", index) for index in range(14)]
        for age, path in enumerate(reversed(runs)):
            os.utime(path / "previous-bundle", (10_000 - age, 10_000 - age))
        self.assertEqual(self.ops.retain("site"), 4)
        # Trimming rewrote the oldest receipts just now and removed their rollback copies.
        newest = [path.name for _, path, _ in self.ops.releases("site")[:10]]
        self.assertEqual(newest, [path.name for path in reversed(runs[4:])])
        self.assertEqual([json.loads((path / "receipt.json").read_text())["released_at"] for path in runs[:4]], [9987, 9988, 9989, 9990])
        # Later passes trim nothing more, however often they run.
        for _ in range(3):
            self.assertEqual(self.ops.retain("site"), 0)
        self.assertTrue(all((path / "previous-bundle").is_dir() for path in runs[4:]))

    def test_retention_drops_stale_candidates_but_never_a_run_in_flight(self):
        old = 1_000_000
        stale = [self.stored_run("site", index, status) for index, status in enumerate(("verified", "built", "verify-failed", "build-failed", "building"))]
        busy = [self.stored_run("site", 100 + index, status) for index, status in enumerate(("verifying", "deploying", "deploy-failed", "rolling-back", "rollback-failed"))]
        fresh = self.stored_run("site", 200, "verified")
        for path in stale + busy:
            os.utime(path / "receipt.json", (old, old))
        self.assertEqual(self.ops.retain("site"), len(stale))
        self.assertFalse(any((path / "bundle").exists() for path in stale))
        self.assertTrue(all((path / "bundle").is_dir() and (path / "previous-bundle").is_dir() for path in [*busy, fresh]))

    def test_a_trimmed_run_cannot_be_verified_deployed_or_rolled_back(self):
        self.receipt["pruned"] = True
        self.ops.save(self.path, self.receipt)
        check = self.root / "check.mjs"
        check.write_text("")
        for action in (lambda: self.ops.deploy(RUN), lambda: self.ops.rollback(RUN), lambda: self.ops.verify(RUN, check)):
            with self.assertRaisesRegex(mod.OpsError, "retention window"):
                action()
        self.assertEqual(self.ops.calls, [])
        self.ops.cleanup(RUN)  # status and cleanup still work

    def test_deploy_timestamps_the_release_and_survives_a_retention_failure(self):
        self.ops.objects[("image", NEW)] = {"Id": NEW, "Config": {"Labels": self.labels()}}
        errors = io.StringIO()
        with patch.object(self.ops, "retain", side_effect=OSError("disk")) as retain, \
             contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(errors):
            self.ops.deploy(RUN)
        retain.assert_called_once_with("dimadb")
        self.assertEqual(self.saved()["status"], "deployed")
        self.assertGreater(self.saved()["deployed_at"], 1_700_000_000)
        self.assertIn("Retention skipped", errors.getvalue())

    def site_releases(self, count, newest_status="deployed"):
        """Stored site releases (newest last), each with one hashed file of its own in its bundle."""
        paths = []
        for index in range(count):
            path = self.stored_run("site", 300 + index, newest_status if index == count - 1 else "deployed", deployed_at=2000 + index)
            (path / "bundle" / f"chunk-R{index:07d}.js").write_text("release")
            paths.append(path)
        return paths

    def live_assets(self, output):
        """Hashed and other files in a served folder: two unused old ones, the rest must survive pruning."""
        old = {"chunk-OLD00001.js": "unused", "styles-OLD00002.css": "unused"}
        kept = {"chunk-R0000000.js": "oldest kept release", "chunk-NEW00001.js": "written recently by other means",
                "robots.txt": "not hashed", "favicon.ico": "not hashed", "main-legacy.js": "not hash-shaped"}
        for name, text in {**old, **kept}.items():
            (output / name).write_text(text)
        (output / "assets").mkdir(exist_ok=True)
        (output / "assets" / "chunk-OLD00003.js").write_text("subfolders are never pruned")
        for name in [*old, "robots.txt", "favicon.ico", "main-legacy.js", "chunk-R0000000.js", "assets/chunk-OLD00003.js"]:
            os.utime(output / name, (1000, 1000))
        return set(old), set(kept) | {"assets/chunk-OLD00003.js"}

    def test_site_deploy_removes_build_files_no_recent_release_uses(self):
        output = self.website()
        self.site_releases(9)
        old, kept = self.live_assets(output)
        (self.path / "bundle" / "chunk-CUR00001.js").write_text("this release")
        self.receipt.update(artifact_digest=mod.tree_hash(self.path / "bundle"), baseline_bundle=mod.tree_hash(output))
        self.ops.save(self.path, self.receipt)
        with patch.object(self.ops, "verify_served"), contextlib.redirect_stdout(io.StringIO()):
            self.ops.deploy(RUN)
        self.assertFalse(any((output / name).exists() for name in old))
        self.assertTrue(all((output / name).exists() for name in kept | {"chunk-CUR00001.js", "index.html", "new.js", "old.js"}))
        self.assertEqual(self.saved()["assets_pruned"], len(old))
        self.assertEqual(self.saved()["deployed_bundle"], mod.tree_hash(output))

    def test_site_deploy_keeps_every_file_until_ten_releases_define_the_window(self):
        output = self.website()
        self.site_releases(8)
        old, kept = self.live_assets(output)
        self.receipt["baseline_bundle"] = mod.tree_hash(output)
        self.ops.save(self.path, self.receipt)
        with patch.object(self.ops, "verify_served"), contextlib.redirect_stdout(io.StringIO()):
            self.ops.deploy(RUN)
        self.assertTrue(all((output / name).exists() for name in old | kept))
        self.assertEqual(self.saved()["assets_pruned"], 0)

    def test_asset_pruning_failure_never_fails_a_release(self):
        output = self.website()
        errors = io.StringIO()
        with patch.object(self.ops, "verify_served"), patch.object(self.ops, "prune_assets", side_effect=OSError("disk")), \
             contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(errors):
            self.ops.deploy(RUN)
        self.assertEqual(self.saved()["status"], "deployed")
        self.assertEqual((output / "index.html").read_text(), "new homepage")
        self.assertIn("Asset pruning skipped", errors.getvalue())

    def test_prune_command_trims_the_live_folder_and_the_current_release_can_still_roll_back(self):
        target = mod.TARGETS["site"]
        output = self.root / target.project / target.output
        output.mkdir(parents=True)
        (output / "index.html").write_text("current homepage")
        self.ops.current["Mounts"] = [{"Destination": "/usr/share/nginx/html", "Source": str(output), "Type": "bind", "RW": False}]
        releases = self.site_releases(10)
        trimmed = self.stored_run("site", 900, deployed_at=9_999, pruned=True)  # rewritten recently, outside the window
        shutil.rmtree(trimmed / "bundle")
        old, kept = self.live_assets(output)
        (output / "chunk-R0000009.js").write_text("current release")
        current = releases[-1]
        receipt = json.loads((current / "receipt.json").read_text())
        receipt.update(deployed_bundle=mod.tree_hash(output), previous_bundle_digest=mod.tree_hash(current / "previous-bundle"))
        self.ops.save(current, receipt)
        (output / "index.html").write_text("changed outside the helper")
        with self.assertRaisesRegex(mod.OpsError, "differ from the current release"):
            self.ops.prune("site")
        self.assertTrue(all((output / name).exists() for name in old))
        (output / "index.html").write_text("current homepage")
        with contextlib.redirect_stdout(io.StringIO()):
            self.ops.prune("site")
        self.assertFalse(any((output / name).exists() for name in old))
        self.assertTrue(all((output / name).exists() for name in kept | {"chunk-R0000009.js", "index.html"}))
        saved = json.loads((current / "receipt.json").read_text())
        self.assertEqual((saved["deployed_bundle"], saved["assets_pruned"]), (mod.tree_hash(output), len(old)))
        with patch.object(self.ops, "verify_served"), contextlib.redirect_stdout(io.StringIO()):
            self.ops.rollback(current.name)
        self.assertEqual(json.loads((current / "receipt.json").read_text())["status"], "rolled-back")

    def test_prune_is_only_offered_for_served_folders(self):
        for target in ("cron", "api"):
            with self.subTest(target=target), self.assertRaises(SystemExit), contextlib.redirect_stderr(io.StringIO()):
                mod.main(["prune", target])

    def website(self):
        target = mod.TARGETS["site"]
        output = self.root / target.project / target.output
        output.mkdir(parents=True)
        (output / "index.html").write_text("old homepage")
        (output / "old.js").write_text("old script")
        bundle = self.path / "bundle"
        bundle.mkdir()
        (bundle / "index.html").write_text("new homepage")
        (bundle / "new.js").write_text("new script")
        (bundle / "new-page.html").write_text("new page")
        self.receipt.update(target="site", artifact_digest=mod.tree_hash(bundle), baseline_bundle=mod.tree_hash(output))
        self.ops.current["Mounts"] = [{"Destination": "/usr/share/nginx/html", "Source": str(output), "Type": "bind", "RW": False}]
        self.ops.save(self.path, self.receipt)
        return output

    def test_frontend_failure_restores_previous_pages_and_keeps_old_assets(self):
        output = self.website()
        with patch.object(self.ops, "verify_served", side_effect=[mod.OpsError("new page failed"), None]), self.assertRaises(mod.OpsError):
            self.ops.deploy(RUN)
        self.assertEqual((output / "index.html").read_text(), "old homepage")
        self.assertTrue((output / "old.js").exists())
        self.assertFalse((output / "new-page.html").exists())
        self.assertEqual(self.saved()["status"], "rolled-back")
        self.assertEqual(self.ops.calls, [])

    def test_retire_obsolete_chunks_only_and_restore_on_rollback(self):
        output = self.website()
        name = "chunk-ABCDEF12.js"
        (output / name).write_text("retired SDK")
        self.receipt.update(baseline_bundle=mod.tree_hash(output))
        self.ops.save(self.path, self.receipt)
        for invalid in ("old.js", "../" + name, "index.html", "chunk-XXXXXXXX.js"):
            with self.assertRaises(mod.OpsError):
                self.ops.deploy(RUN, [invalid])
        with patch.object(self.ops, "verify_served"):
            self.ops.deploy(RUN, [name])
            self.assertFalse((output / name).exists())
            self.assertTrue((output / "old.js").is_file())
            self.assertEqual(self.saved()["retired_chunks"], [name])
            self.ops.rollback(RUN)
        self.assertEqual((output / name).read_text(), "retired SDK")

    def test_retire_refuses_current_bundle_files(self):
        output = self.website()
        name = "chunk-ABCDEF12.js"
        (output / name).write_text("same")
        (self.path / "bundle" / name).write_text("same")
        self.receipt.update(baseline_bundle=mod.tree_hash(output), artifact_digest=mod.tree_hash(self.path / "bundle"))
        self.ops.save(self.path, self.receipt)
        with self.assertRaises(mod.OpsError):
            self.ops.deploy(RUN, [name])
        self.assertEqual((output / name).read_text(), "same")

    def test_frontend_publish_refuses_wrong_mount(self):
        output = self.website()
        self.ops.current["Mounts"][0]["Source"] = str(self.root / "wrong")
        with self.assertRaises(mod.OpsError):
            self.ops.deploy(RUN)
        self.assertEqual((output / "index.html").read_text(), "old homepage")

    def test_frontend_newer_external_build_blocks_publication(self):
        output = self.website()
        (output / "index.html").write_text("someone else's work")
        with self.assertRaises(mod.OpsError):
            self.ops.deploy(RUN)
        self.assertEqual((output / "index.html").read_text(), "someone else's work")

    def test_frontend_rollback_does_not_overwrite_newer_release(self):
        output = self.website()
        with patch.object(self.ops, "verify_served"):
            self.ops.deploy(RUN)
        (output / "index.html").write_text("newer release")
        with self.assertRaises(mod.OpsError):
            self.ops.rollback(RUN)
        self.assertEqual((output / "index.html").read_text(), "newer release")

    def test_frontend_verification_serves_exact_bundle_without_changing_live_files(self):
        output = self.website()
        (self.path / "bundle/index.html").write_text('<html><script src="new.js"></script></html>')
        (self.path / "bundle/index.csr.html").write_text('<html><script src="new.js"></script></html>')
        self.receipt["artifact_digest"] = mod.tree_hash(self.path / "bundle")
        self.ops.save(self.path, self.receipt)
        self.ops.verify(RUN, Path(__file__).resolve().parents[1] / "checks/web.py")
        self.assertEqual(self.saved()["status"], "verified")
        self.assertEqual((output / "index.html").read_text(), "old homepage")
        self.assertEqual(self.ops.calls, [])

    def test_frontend_check_can_import_helpers_from_the_lib_folder_beside_it(self):
        self.website()
        (self.path / "bundle/index.html").write_text("<html>candidate</html>")
        self.receipt["artifact_digest"] = mod.tree_hash(self.path / "bundle")
        self.ops.save(self.path, self.receipt)
        with tempfile.TemporaryDirectory() as checks:
            checks = Path(checks)
            (checks / "lib").mkdir()
            (checks / "lib/helper.mjs").write_text("export const answer = 'first';\n")
            check = checks / "page.mjs"
            check.write_text(
                "import { answer } from './lib/helper.mjs';\n"
                "const html = await (await fetch(process.env.SAAS_PREVIEW_URL)).text();\n"
                "if (!html.includes('candidate') || process.env.SAAS_TARGET !== 'site' || answer !== 'first') process.exit(1);\n")
            self.ops.verify(RUN, check)
            self.assertEqual(self.saved()["status"], "verified")
            self.assertFalse((self.path / "lib").exists(), "the helper copy lives only while the check runs")
            recorded = self.saved()["check"]
            self.assertEqual((recorded["file"], recorded["dependencies"], recorded["fixtures"], recorded["test_env"], recorded["passed"]),
                             (str(check.resolve()), [], None, None, True))
            self.assertLess(recorded["seconds"], 60)
            # A later verify uses the helpers as they are now, and a check without a lib folder leaves none behind.
            (checks / "lib/helper.mjs").write_text("export const answer = 'second';\n")
            with self.assertRaises(mod.OpsError):
                self.ops.verify(RUN, check)
            self.assertEqual(self.saved()["status"], "verify-failed")
            self.assertFalse(self.saved()["check"]["passed"])
            self.assertFalse((self.path / "lib").exists(), "removed after a failed check too")
            # A symlink inside the helpers could load code from outside the copy: refused before the check runs.
            (checks / "lib/outside.mjs").symlink_to(check)
            check.write_text("process.exit(0);\n")
            with self.assertRaises(mod.OpsError):
                self.ops.verify(RUN, check)
            self.assertEqual(self.saved()["status"], "verify-failed")
            shutil.rmtree(checks / "lib")
            self.ops.verify(RUN, check)
            self.assertEqual(self.saved()["status"], "verified")

    def test_frontend_verify_rejects_missing_asset_returning_fallback_html(self):
        self.website()
        (self.path / "bundle/index.html").write_text('<html><script src="missing.js"></script></html>')
        (self.path / "bundle/index.csr.html").write_text('<html>fallback</html>')
        self.receipt["artifact_digest"] = mod.tree_hash(self.path / "bundle")
        self.ops.save(self.path, self.receipt)
        with self.assertRaises(mod.OpsError):
            self.ops.verify(RUN, Path(__file__).resolve().parents[1] / "checks/web.py")
        self.assertEqual(self.saved()["status"], "verify-failed")


def service_config(**environment):
    return {"image": "dimabot/api-server:latest", "build": {"context": "."}, "container_name": "dima-server", "environment": environment,
            "mem_limit": "2g", "command": ["node", "dist/server/index.js"], "networks": {"databases": None}}


class ConfigChangeTests(unittest.TestCase):
    """Compose/.env changes: the running image is kept, the new configuration hash is recorded, failures restore."""

    BEFORE = {"name": "dimabot", "services": {"api-server": service_config(DRAGONFLY_HOST="dragonfly", DRAGONFLY_PASSWORD="old-secret-value"),
                                              "chat-bot": service_config(DRAGONFLY_HOST="dragonfly")},
              "networks": {"databases": {"external": True}}}
    AFTER = {"name": "dimabot", "services": {"api-server": dict(service_config(DRAGONFLY_HOST="10.10.0.23", DRAGONFLY_PASSWORD="new-secret-value",
                                                                               DRAGONFLY_USERNAME="dimabot"),
                                                                command=["node", "--token=hidden-arg", "dist/server/index.js"], mem_limit="3g"),
                                             "chat-bot": service_config(DRAGONFLY_HOST="10.10.0.23")},
             "networks": {"databases": {"external": True}}}

    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        root = Path(self.temp.name) / "repo"
        root.mkdir()
        self.ops = FakeOps(root, Path(self.temp.name) / "state")
        self.ops.initialize()
        self.ops.production = True
        self.ops.current = self.container("prod-container", "h-before")
        self.files = (self.BEFORE, "h-before", "d-before")
        patcher = patch.object(self.ops, "config", side_effect=lambda target: copy.deepcopy(self.files))
        patcher.start()
        self.addCleanup(patcher.stop)

    def tearDown(self):
        self.temp.cleanup()

    @staticmethod
    def container(container_id, config_hash, config=None, run=None):
        """A container created from `config` (default BEFORE): its environment, networks and labels."""
        service = (config or ConfigChangeTests.BEFORE)["services"]["api-server"]
        labels = {mod.OWNER + ".config-hash": config_hash, **({mod.OWNER + ".config-run": run} if run else {})}
        return {"Id": container_id, "Image": OLD, "Config": {"Labels": labels, "Env": ["PATH=/usr/bin"] + [f"{k}={v}" for k, v in service["environment"].items()]},
                "NetworkSettings": {"Networks": {"databases": {}}}, "Mounts": []}

    def quiet(self, function, *args, **kwargs):
        output = io.StringIO()
        with contextlib.redirect_stdout(output), contextlib.redirect_stderr(output):
            function(*args, **kwargs)
        return output.getvalue()

    def begin(self):
        self.quiet(self.ops.config_begin, "api")
        return next(path.name for path in self.ops.state.iterdir() if path.is_dir() and path.name.startswith("api-"))

    def planned(self):
        run_id = self.begin()
        self.files = (self.AFTER, "h-after", "d-after")
        self.quiet(self.ops.config_plan, run_id)
        return run_id

    def receipt(self, run_id):
        return self.ops.load(run_id)[1]

    def test_only_container_targets_take_configuration_changes(self):
        for target in ("site", "admin", "docs", "all", "dima-server"):
            with self.subTest(target=target), self.assertRaises(SystemExit), contextlib.redirect_stderr(io.StringIO()):
                mod.main(["config-begin", target])
        with self.assertRaises(mod.OpsError):
            self.ops.config_begin("site")

    def test_begin_records_the_running_configuration_before_an_edit(self):
        run_id = self.begin()
        receipt = self.receipt(run_id)
        self.assertEqual((receipt["kind"], receipt["status"], receipt["restore_point"]), ("config", "config-open", "current files"))
        self.assertEqual((receipt["baseline_container"], receipt["baseline_image"], receipt["previous_config_hash"]), ("prod-container", OLD, "h-before"))
        saved = self.ops.state / run_id / "previous-compose.json"
        self.assertEqual(json.loads(saved.read_text()), self.BEFORE)
        self.assertEqual(saved.stat().st_mode & 0o777, 0o600)
        self.assertEqual(self.ops.calls, [], "begin changes nothing")

    def test_begin_after_an_edit_uses_the_saved_copy_that_created_the_running_container(self):
        for name, container, config in (("api-00000000000a", "other-container", {"services": {"api-server": {"stale": True}}}),
                                         ("api-00000000000b", "prod-container", self.BEFORE)):
            path = self.ops.state / name
            path.mkdir()
            mod.atomic_json(path / "compose.json", config)
            self.ops.save(path, {"run": name, "repo": str(self.ops.root), "target": "api", "status": "deployed", "resources": [],
                                 "config_hash": "h-before", "saved_config_digest": mod.digest(json.dumps(config).encode()),
                                 "deployed_container": container, "deployed_at": 1 if container == "prod-container" else 2})
        self.files = (self.AFTER, "h-after", "d-after")
        run_id = next(iter(set(self.begin_names()) - {"api-00000000000a", "api-00000000000b"}))
        receipt = self.receipt(run_id)
        self.assertEqual(receipt["restore_point"], "api-00000000000b")
        self.assertEqual(json.loads((self.ops.state / run_id / "previous-compose.json").read_text()), self.BEFORE)

    def begin_names(self):
        self.quiet(self.ops.config_begin, "api")
        return [path.name for path in self.ops.state.iterdir() if path.is_dir()]

    def test_begin_after_an_edit_without_a_saved_copy_is_refused(self):
        self.files = (self.AFTER, "h-after", "d-after")
        with self.assertRaisesRegex(mod.OpsError, "Revert the edit"):
            self.ops.config_begin("api")
        self.assertEqual([path for path in self.ops.state.iterdir() if path.is_dir()], [])

    def test_plan_lists_changes_by_name_and_never_prints_values(self):
        run_id = self.begin()
        self.files = (self.AFTER, "h-after", "d-after")
        output = self.quiet(self.ops.config_plan, run_id)
        receipt_text = (self.ops.state / run_id / "receipt.json").read_text()
        for line in ("environment.DRAGONFLY_HOST: changed", "environment.DRAGONFLY_PASSWORD: changed",
                     "environment.DRAGONFLY_USERNAME: added", 'mem_limit: "2g" -> "3g"', "command: changed (value not shown)",
                     "chat-bot", OLD):
            self.assertIn(line, output)
        for secret in ("old-secret-value", "new-secret-value", "10.10.0.23", "hidden-arg"):
            self.assertNotIn(secret, output)
            self.assertNotIn(secret, receipt_text)
        receipt = self.receipt(run_id)
        self.assertEqual((receipt["status"], receipt["config_hash"], receipt["config_digest"]), ("config-planned", "h-after", "d-after"))
        self.assertEqual(receipt["other_services_changed"], ["chat-bot"])
        self.assertEqual(self.ops.calls, [], "plan changes nothing")

    def test_plan_with_no_change_is_refused(self):
        run_id = self.begin()
        with self.assertRaisesRegex(mod.OpsError, "nothing to apply"):
            self.ops.config_plan(run_id)

    def test_plan_refuses_when_production_changed_since_begin(self):
        run_id = self.begin()
        self.ops.current = self.container("someone-elses-release", "h-before")
        self.files = (self.AFTER, "h-after", "d-after")
        with self.assertRaisesRegex(mod.OpsError, "Production changed"):
            self.ops.config_plan(run_id)

    def test_apply_keeps_the_running_image_and_records_the_new_configuration_hash(self):
        run_id = self.planned()
        self.quiet(self.ops.config_apply, run_id)
        self.assertEqual(self.ops.calls, [("tag", OLD, "saas-ops/rollback:" + run_id), ("replace", "api-server", OLD, "config")])
        receipt = self.receipt(run_id)
        self.assertEqual((receipt["status"], receipt["applied_container"]), ("config-applied", "config-container"))
        path = self.ops.state / run_id
        applied = json.loads(mod.Ops.release_config(self.ops, path, receipt, mod.TARGETS["api"], OLD, "config").read_text())
        service = applied["services"]["api-server"]
        self.assertEqual(list(applied["services"]), ["api-server"])
        self.assertEqual((service["image"], service["pull_policy"]), (OLD, "never"))
        self.assertNotIn("build", service)
        self.assertEqual(service["labels"][mod.OWNER + ".config-hash"], "h-after")
        self.assertEqual(service["environment"]["DRAGONFLY_HOST"], "10.10.0.23")
        restore = json.loads(mod.Ops.release_config(self.ops, path, receipt, mod.TARGETS["api"], OLD, "config-restore", previous=True).read_text())
        self.assertEqual(restore["services"]["api-server"]["labels"][mod.OWNER + ".config-hash"], "h-before")
        self.assertEqual(restore["services"]["api-server"]["environment"]["DRAGONFLY_HOST"], "dragonfly")
        # The applied container carries the hash of the current files, so baseline() accepts the next code release.
        self.ops.current = self.container("config-container", "h-after", self.AFTER)
        self.assertEqual(self.ops.baseline(mod.TARGETS["api"])[2], "h-after")

    def test_tampered_saved_configuration_is_refused(self):
        run_id = self.planned()
        path = self.ops.state / run_id
        mod.atomic_json(path / "previous-compose.json", self.AFTER)
        with self.assertRaisesRegex(mod.OpsError, "Saved configuration changed"):
            mod.Ops.release_config(self.ops, path, self.receipt(run_id), mod.TARGETS["api"], OLD, "config-restore", previous=True)

    def test_apply_refuses_files_changed_since_plan(self):
        run_id = self.planned()
        self.files = (self.AFTER, "h-after", "d-edited-again")
        with self.assertRaisesRegex(mod.OpsError, "run config-plan again"):
            self.ops.config_apply(run_id)
        self.assertEqual(self.ops.calls, [])
        self.assertEqual(self.receipt(run_id)["status"], "config-planned")

    def test_apply_refuses_production_changed_since_begin(self):
        run_id = self.planned()
        self.ops.current = self.container("newer-release", "h-before")
        with self.assertRaisesRegex(mod.OpsError, "Production changed"):
            self.ops.config_apply(run_id)
        self.assertEqual(self.ops.calls, [])

    def test_apply_is_restricted_to_the_production_checkout(self):
        run_id = self.planned()
        self.ops.production = False
        with self.assertRaisesRegex(mod.OpsError, "restricted to /root/saas"):
            self.ops.config_apply(run_id)
        self.assertEqual(self.ops.calls, [])

    def test_apply_requires_a_plan(self):
        run_id = self.begin()
        with self.assertRaisesRegex(mod.OpsError, "expected config-planned"):
            self.ops.config_apply(run_id)
        with self.assertRaisesRegex(mod.OpsError, "Not a configuration change"):
            receipt = self.receipt(run_id)
            receipt.pop("kind")
            self.ops.save(self.ops.state / run_id, receipt)
            self.ops.config_plan(run_id)

    def test_readiness_failure_restores_the_previous_configuration_with_the_same_image(self):
        run_id = self.planned()
        self.ops.fail_labels = {"config"}
        with self.assertRaises(mod.OpsError):
            self.quiet(self.ops.config_apply, run_id)
        self.assertEqual(self.ops.calls[1:], [("replace", "api-server", OLD, "config"), ("replace", "api-server", OLD, "config-restore", "previous")])
        self.assertEqual(self.receipt(run_id)["status"], "config-restored")

    def test_failed_restore_is_not_reported_as_success(self):
        run_id = self.planned()
        self.ops.fail_labels = {"config", "config-restore"}
        with self.assertRaises(mod.OpsError):
            self.quiet(self.ops.config_apply, run_id)
        self.assertEqual(self.receipt(run_id)["status"], "rollback-failed")

    def test_check_failure_restores_the_previous_configuration(self):
        run_id = self.planned()
        check = self.ops.root / "cache-check.mjs"
        check.write_text("process.exit(1)")
        with patch.object(self.ops, "run_check", side_effect=mod.OpsError("node failed (exit 1)")) as checked, \
             patch.object(self.ops, "readiness"), self.assertRaises(mod.OpsError):
            self.quiet(self.ops.config_apply, run_id, check)
        self.assertEqual(checked.call_args.args[0], "config-container")
        self.assertEqual(self.ops.calls[-1], ("replace", "api-server", OLD, "config-restore", "previous"))
        self.assertEqual(self.receipt(run_id)["status"], "config-restored")

    def test_checks_are_piped_into_the_container_not_copied(self):
        check = self.ops.root / "cache-check.mjs"
        check.write_text("console.log('ok')")
        with patch.object(self.ops, "docker") as docker:
            mod.Ops.run_check(self.ops, "container-id", check, "api")
        self.assertEqual(docker.call_args.args, ("exec", "--interactive", "--env", "SAAS_TARGET=api", "container-id", "node", "--input-type=module", "-"))
        self.assertEqual(docker.call_args.kwargs["stdin_text"], "console.log('ok')")

    def test_rollback_restores_only_the_current_configuration_change(self):
        run_id = self.planned()
        self.quiet(self.ops.config_apply, run_id)
        self.ops.current = self.container("newer-release", "h-after", self.AFTER)
        with self.assertRaisesRegex(mod.OpsError, "newer/external"):
            self.ops.rollback(run_id)
        self.ops.current = self.container("config-container", "h-after", self.AFTER)
        self.quiet(self.ops.rollback, run_id)
        self.assertEqual(self.ops.calls[-1], ("replace", "api-server", OLD, "config-rollback", "previous"))
        self.assertEqual(self.receipt(run_id)["status"], "config-rolled-back")
        with self.assertRaises(mod.OpsError):
            self.ops.rollback(run_id)

    def test_configuration_runs_cannot_be_verified_or_deployed(self):
        run_id = self.planned()
        check = self.ops.root / "check.mjs"
        check.write_text("")
        with self.assertRaises(mod.OpsError):
            self.ops.verify(run_id, check)
        with self.assertRaises(mod.OpsError):
            self.ops.deploy(run_id)

    def test_begin_refuses_files_that_do_not_reproduce_the_running_container(self):
        # Same service hash, but the container runs other values (e.g. a top-level change the hash does not cover).
        self.ops.current = self.container("prod-container", "h-before", self.AFTER)
        with self.assertRaisesRegex(mod.OpsError, r"do not reproduce the running container \(environment\)"):
            self.quiet(self.ops.config_begin, "api")
        self.ops.current["NetworkSettings"]["Networks"] = {"other": {}}
        with self.assertRaisesRegex(mod.OpsError, r"environment, networks"):
            self.quiet(self.ops.config_begin, "api")
        self.assertEqual([path for path in self.ops.state.iterdir() if path.is_dir()], [])

    def test_plan_refuses_a_change_the_compose_hash_does_not_track(self):
        run_id = self.begin()
        self.files = (self.AFTER, "h-before", "d-after")
        with self.assertRaisesRegex(mod.OpsError, "cannot track"):
            self.ops.config_plan(run_id)

    def test_plan_never_shows_volume_sources(self):
        run_id = self.begin()
        after = copy.deepcopy(self.BEFORE)
        after["services"]["api-server"]["volumes"] = [{"type": "bind", "source": "/srv/token-abc123", "target": "/data"}]
        self.files = (after, "h-after", "d-after")
        output = self.quiet(self.ops.config_plan, run_id)
        self.assertIn("volumes: changed (value not shown)", output)
        self.assertNotIn("token-abc123", output + (self.ops.state / run_id / "receipt.json").read_text())

    def test_apply_validates_both_release_files_before_replacing_anything(self):
        run_id = self.planned()
        mod.atomic_json(self.ops.state / run_id / "previous-compose.json", self.AFTER)
        with self.assertRaisesRegex(mod.OpsError, "Saved configuration changed"):
            self.ops.config_apply(run_id)
        self.assertEqual(self.ops.calls, [], "nothing was tagged or replaced")

    def test_config_containers_carry_their_run_label(self):
        run_id = self.planned()
        receipt = self.receipt(run_id)
        for previous in (False, True):
            file = mod.Ops.release_config(self.ops, self.ops.state / run_id, receipt, mod.TARGETS["api"], OLD, "label-test", previous)
            self.assertEqual(json.loads(file.read_text())["services"]["api-server"]["labels"][mod.OWNER + ".config-run"], run_id)

    def test_a_failed_receipt_write_does_not_stop_the_restore(self):
        run_id = self.planned()
        self.ops.fail_labels = {"config"}
        original = self.ops.save
        def save(path, receipt):
            if receipt.get("status") == "config-failed":
                raise OSError("disk full")
            original(path, receipt)
        with patch.object(self.ops, "save", side_effect=save), self.assertRaises(mod.OpsError):
            self.quiet(self.ops.config_apply, run_id)
        self.assertEqual(self.ops.calls[-1], ("replace", "api-server", OLD, "config-restore", "previous"))
        self.assertEqual(self.receipt(run_id)["status"], "config-restored")

    def test_rollback_recovers_a_stopped_or_interrupted_apply_of_this_run_only(self):
        run_id = self.planned()
        receipt = self.receipt(run_id)
        receipt["status"] = "config-applying"  # e.g. the helper was killed while Compose recreated the container
        self.ops.save(self.ops.state / run_id, receipt)
        self.ops.current = self.container("unknown-id", "h-after", self.AFTER, run="api-0123456789ab")
        with self.assertRaisesRegex(mod.OpsError, "newer/external"):
            self.ops.rollback(run_id)
        self.ops.current = None
        with self.assertRaisesRegex(mod.OpsError, "missing"):
            self.ops.rollback(run_id)
        self.ops.current = self.container("unknown-id", "h-after", self.AFTER, run=run_id)
        self.ops.current["State"] = {"Running": False}
        self.quiet(self.ops.rollback, run_id)
        self.assertEqual(self.ops.calls[-1], ("replace", "api-server", OLD, "config-rollback", "previous"))
        self.assertEqual(self.receipt(run_id)["status"], "config-rolled-back")

    def test_plan_refuses_a_renamed_container_and_image_only_changes(self):
        run_id = self.begin()
        renamed = copy.deepcopy(self.AFTER)
        renamed["services"]["api-server"]["container_name"] = "dima-server-2"
        self.files = (renamed, "h-after", "d-after")
        with self.assertRaisesRegex(mod.OpsError, "container_name dima-server"):
            self.ops.config_plan(run_id)
        image_only = copy.deepcopy(self.BEFORE)
        image_only["services"]["api-server"]["image"] = "dimabot/api-server:next"
        self.files = (image_only, "h-image", "d-image")
        with self.assertRaisesRegex(mod.OpsError, "build, verify and deploy"):
            self.ops.config_plan(run_id)

    def test_after_an_automatic_restore_the_next_change_can_begin_without_reverting(self):
        # No earlier build/deploy history: the restore point of run 1 came from the files themselves.
        first = self.planned()
        self.ops.fail_labels = {"config"}
        with self.assertRaises(mod.OpsError):
            self.quiet(self.ops.config_apply, first)
        self.assertEqual(self.receipt(first)["restored_container"], "config-restore-container")
        # The restored container runs BEFORE again while the files still hold AFTER (or a fix of it).
        self.ops.fail_labels = set()
        self.ops.current = self.container("config-restore-container", "h-before", run=first)
        self.quiet(self.ops.config_begin, "api")
        second = sorted((p for p in self.ops.state.iterdir() if p.is_dir() and p.name != first), key=lambda p: p.stat().st_mtime)[-1].name
        self.assertEqual(self.receipt(second)["restore_point"], first)
        self.assertEqual(json.loads((self.ops.state / second / "previous-compose.json").read_text()), self.BEFORE)

    def test_interrupting_an_apply_restores_the_previous_configuration(self):
        run_id = self.planned()
        original = self.ops.replace_container
        def interrupted(path, receipt, target, image, label, previous=False):
            if label == "config":
                raise KeyboardInterrupt  # SIGINT/SIGTERM (the CLI maps SIGTERM to KeyboardInterrupt)
            return original(path, receipt, target, image, label, previous)
        with patch.object(self.ops, "replace_container", side_effect=interrupted), self.assertRaises(KeyboardInterrupt):
            self.quiet(self.ops.config_apply, run_id)
        self.assertEqual(self.ops.calls[-1], ("replace", "api-server", OLD, "config-restore", "previous"))
        self.assertEqual(self.receipt(run_id)["status"], "config-restored")

    def test_analytics_bootstrap_builds_the_cache_url_from_the_api_settings(self):
        import bootstrap_analytics as bootstrap
        cases = [({"DRAGONFLY_HOST": "10.10.0.23", "DRAGONFLY_PORT": "6379"}, "redis://10.10.0.23:6379"),
                 ({"DRAGONFLY_HOST": " dragonfly ", "DRAGONFLY_PORT": " 6379 ", "DRAGONFLY_USERNAME": "", "DRAGONFLY_PASSWORD": "p@ss:/x"},
                  "redis://default:p%40ss%3A%2Fx@dragonfly:6379"),
                 ({"DRAGONFLY_HOST": "h", "DRAGONFLY_USERNAME": "app", "DRAGONFLY_PASSWORD": "s"}, "redis://app:s@h:6379"),
                 ({"DRAGONFLY_HOST": "fd00::23"}, "redis://[fd00::23]:6379"),
                 ({"DRAGONFLY_HOST": "[fd00::23]"}, "redis://[fd00::23]:6379"),
                 ({}, "redis://dragonfly:6379")]
        for env, expected in cases:
            with self.subTest(env=env):
                self.assertEqual(bootstrap.cache_url(env), expected)

    def test_cli_dispatches_configuration_commands(self):
        with patch.object(mod, "Ops") as engine:
            mod.main(["config-begin", "cron"])
            mod.main(["config-plan", "cron-0123456789ab"])
            mod.main(["config-apply", "cron-0123456789ab", "--check", "ops/checks/cache-valkey.mjs"])
        ops = engine.return_value
        ops.config_begin.assert_called_once_with("cron")
        ops.config_plan.assert_called_once_with("cron-0123456789ab")
        ops.config_apply.assert_called_once_with("cron-0123456789ab", "ops/checks/cache-valkey.mjs")

    def test_redacted_changes_mark_fields_that_are_never_applied(self):
        before = service_config(A="1")
        after = dict(service_config(A="1"), image="other:tag", healthcheck={"test": ["x"]}, networks={"databases": None, "web-proxy": {"aliases": ["x"]}})
        self.assertEqual(mod.config_changes(before, after), ["healthcheck: changed (value not shown)",
                                                            "image: changed (not applied: the running image is kept)",
                                                            "networks: ['databases'] -> ['databases', 'web-proxy']"])
        self.assertEqual(mod.config_changes(before, before), [])

    def test_redis_test_dependency_is_valkey_pinned_by_digest_with_production_eviction(self):
        image, command = mod.DEPENDENCIES["redis"]
        self.assertRegex(image, r"\Avalkey/valkey:9\.2\.0@sha256:[0-9a-f]{64}\Z")
        self.assertEqual(command[0], "valkey-server")
        self.assertEqual(command[command.index("--maxmemory-policy") + 1], "volatile-lru")


if __name__ == "__main__":
    unittest.main()
