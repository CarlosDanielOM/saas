#!/usr/bin/env python3
"""Stdlib-only mocked tests for the isolated cron-go-lab verification adapter."""
from __future__ import annotations

import contextlib
import os
from pathlib import Path
import shutil
import sys
import tempfile
import unittest
from unittest.mock import patch

HERE = Path(__file__).resolve().parent
if str(HERE) not in sys.path:
    sys.path.insert(0, str(HERE))

import verify_candidate as candidate
from ops import saas_ops


RUN_ID = "cron-go-lab-0123456789ab"


class FakeLabOps(candidate.LabOps):
    def __init__(self, root, *, fail_build=False, fail_verify=False, fail_cleanup=False):
        super().__init__(root=root)
        self.calls = []
        self.fail_build = fail_build
        self.fail_verify = fail_verify
        self.fail_cleanup = fail_cleanup
        self.created = False

    @contextlib.contextmanager
    def lock(self):
        self.calls.append(("lock",))
        with super().lock():
            self.calls.append(("locked",))
            try:
                yield
            finally:
                self.calls.append(("unlock",))

    def _create_run(self):
        if self.created:
            return
        run_dir = self.state / RUN_ID
        run_dir.mkdir(parents=True, exist_ok=True)
        self.save(run_dir, {"run": RUN_ID, "repo": str(self.root),
                            "target": candidate.TARGET_NAME, "status": "built", "resources": []})
        self.created = True

    def build(self, name, source_dir=None):
        self.calls.append(("build", name, source_dir))
        if name != candidate.TARGET_NAME:
            raise AssertionError(f"unexpected target {name}")
        self._create_run()
        if self.fail_build:
            raise saas_ops.OpsError("synthetic build failure")

    def verify(self, run_id, check, fixtures=None, test_env=None, dependencies=()):
        self.calls.append(("verify", run_id, Path(check), Path(test_env), fixtures, tuple(dependencies)))
        if self.fail_verify:
            raise saas_ops.OpsError("synthetic verify failure")
        self.save(self.state / run_id, {"run": run_id, "repo": str(self.root),
                                        "target": candidate.TARGET_NAME, "status": "verified", "resources": []})

    def cleanup(self, run_id):
        self.calls.append(("cleanup", run_id))
        if self.fail_cleanup:
            raise saas_ops.OpsError("synthetic cleanup failure")


class VerifyCandidateTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name) / "repo"
        self.root.mkdir()
        home = Path(self.temp.name) / "home"
        home.mkdir()
        home_patch = patch.dict(os.environ, {"HOME": str(home)})
        home_patch.start()
        self.addCleanup(home_patch.stop)
        self.fixtures = self.root / candidate.FIXTURES_RELATIVE
        self._reset_fixtures()

    def _reset_fixtures(self):
        if self.fixtures.is_symlink() or self.fixtures.is_file():
            self.fixtures.unlink()
        elif self.fixtures.is_dir():
            shutil.rmtree(self.fixtures)
        self.fixtures.mkdir(parents=True)
        binary = self.fixtures / candidate.FIXTURE_NAME
        binary.write_bytes(b"\x7fELF synthetic fixture")
        binary.chmod(0o700)

    def test_target_is_experiment_only(self):
        target = candidate.LAB_TARGET
        self.assertEqual(candidate.TARGET_NAME, "cron-go-lab")
        self.assertEqual(target.project, "cron-go-deepseek")
        self.assertEqual(target.dockerfile, "Dockerfile")
        self.assertEqual(candidate.LAB_PLACEHOLDER_COMMAND, ("sleep", "86400"))
        self.assertEqual(target.command, ("sleep", "86400"))
        self.assertNotIn("/app/cron", target.command)
        self.assertEqual(target.test_memory, "3g")
        self.assertEqual(candidate.DEPENDENCIES, ("mongo", "redis"))
        self.assertNotIn(candidate.TARGET_NAME, saas_ops.TARGETS)
        for name, production in saas_ops.TARGETS.items():
            self.assertNotEqual(target, production, name)

    def test_image_keeps_default_cron_cmd_and_explicit_python3(self):
        dockerfile = (HERE / "Dockerfile").read_text(encoding="utf-8")
        self.assertIn('CMD ["/app/cron"]', dockerfile)
        self.assertIn("USER 10001:10001", dockerfile)
        runtime = dockerfile.split("FROM alpine:", 1)[1]
        self.assertIn("python3", runtime.split("&&", 1)[0])

    def test_state_stays_under_ignored_tmp_and_rejects_outside(self):
        ops = candidate.LabOps(root=self.root)
        base = (self.root / "tmp" / "cron-go-lab").resolve()
        self.assertTrue(ops.state.is_relative_to(base))
        self.assertNotEqual(ops.state, Path.home() / ".local/state/saas-ops" / ops.repo_id)
        with self.assertRaises(saas_ops.OpsError):
            candidate.LabOps(root=self.root, state=self.root / "tmp" / "elsewhere")

    def test_baseline_is_synthetic_empty_and_rejects_other_targets(self):
        ops = candidate.LabOps(root=self.root)
        live, config, config_hash, config_digest = ops.baseline(candidate.LAB_TARGET)
        self.assertEqual(live, {"Id": None, "Image": None})
        self.assertEqual(config, {})
        self.assertEqual((config_hash, config_digest), ("", ""))
        for name in ("cron", "api", "site", "analytics"):
            with self.subTest(name=name), self.assertRaises(saas_ops.OpsError):
                ops.baseline(saas_ops.TARGETS[name])
        with self.assertRaises(saas_ops.OpsError):
            ops.build("cron")

    def test_load_rejects_receipts_for_other_targets(self):
        ops = candidate.LabOps(root=self.root)
        run_dir = ops.state / RUN_ID
        run_dir.mkdir(parents=True)
        ops.save(run_dir, {"run": RUN_ID, "repo": str(ops.root),
                           "target": "cron", "status": "built", "resources": []})
        with self.assertRaises(saas_ops.OpsError):
            ops.load(RUN_ID)
        self.assertNotIn(candidate.TARGET_NAME, saas_ops.TARGETS)

    def test_production_and_deploy_paths_are_disabled(self):
        ops = candidate.LabOps(root=self.root)
        disabled = (
            "compose", "live", "config", "target_container", "unchanged", "production_root",
            "live_output", "deploy", "rollback", "restore", "preview", "prune",
            "config_begin", "config_plan", "config_apply", "config_rollback",
            "config_run", "config_live", "saved_restore_point",
            "install_growth", "remove_growth_install", "release_config", "replace_container",
            "publish", "verify_served", "prune_assets", "run_check",
        )
        for name in disabled:
            with self.subTest(name=name), self.assertRaises(saas_ops.OpsError):
                getattr(ops, name)("unused")

    def test_reuses_ops_safeguards(self):
        for name in ("lock", "docker", "inspect", "snapshot", "source_root", "artifact", "owned",
                     "add_resource", "cleanup_resources", "check_file", "readiness",
                     "verify", "verify_container", "cleanup", "save"):
            with self.subTest(name=name):
                self.assertIs(getattr(candidate.LabOps, name), getattr(saas_ops.Ops, name))

    def test_target_registration_is_scoped(self):
        self.assertNotIn(candidate.TARGET_NAME, saas_ops.TARGETS)
        with self.assertRaises(saas_ops.OpsError):
            with candidate._registered_lab_target():
                self.assertIs(saas_ops.TARGETS[candidate.TARGET_NAME], candidate.LAB_TARGET)
                raise saas_ops.OpsError("synthetic failure")
        self.assertNotIn(candidate.TARGET_NAME, saas_ops.TARGETS)

    def test_run_candidate_builds_fixed_inputs_verifies_and_cleans_up(self):
        ops = FakeLabOps(self.root)
        run_id = candidate.run_candidate(ops)
        self.assertEqual(run_id, RUN_ID)
        self.assertEqual(
            ops.calls,
            [
                ("lock",),
                ("locked",),
                ("build", candidate.TARGET_NAME, None),
                ("verify", RUN_ID,
                 ops.root / "cron-go-deepseek/checks/verify.sh",
                 ops.root / "cron-go-deepseek/checks/test-env.json",
                 ops.root / "tmp/cron-go-lab/fixtures", ("mongo", "redis")),
                ("cleanup", RUN_ID),
                ("unlock",),
            ],
        )
        self.assertTrue((ops.state / "operation.lock").is_file())
        self.assertTrue(ops.state.is_relative_to(ops.root / "tmp" / "cron-go-lab"))

    def test_cleanup_runs_when_verify_fails(self):
        ops = FakeLabOps(self.root, fail_verify=True)
        with self.assertRaisesRegex(saas_ops.OpsError, "synthetic verify failure"):
            candidate.run_candidate(ops)
        self.assertEqual([call[0] for call in ops.calls],
                         ["lock", "locked", "build", "verify", "cleanup", "unlock"])
        self.assertEqual(ops.calls[4], ("cleanup", RUN_ID))

    def test_cleanup_runs_when_build_fails_after_receipt(self):
        ops = FakeLabOps(self.root, fail_build=True)
        with self.assertRaisesRegex(saas_ops.OpsError, "synthetic build failure"):
            candidate.run_candidate(ops)
        self.assertEqual([call[0] for call in ops.calls],
                         ["lock", "locked", "build", "cleanup", "unlock"])
        self.assertEqual(ops.calls[3], ("cleanup", RUN_ID))

    def test_run_candidate_refuses_when_lab_lock_is_held(self):
        holder = candidate.LabOps(root=self.root)
        contender = FakeLabOps(self.root)
        with holder.lock():
            with self.assertRaisesRegex(saas_ops.OpsError, "Another build/verify/deploy/cleanup"):
                candidate.run_candidate(contender)
        self.assertEqual(contender.calls, [("lock",)])

    def test_run_candidate_coordinates_with_normal_saas_ops_lock_and_keeps_receipts_private(self):
        ops = FakeLabOps(self.root)
        normal_state = Path.home() / ".local/state/saas-ops" / ops.repo_id
        with saas_ops.Ops(root=self.root).lock():
            with self.assertRaisesRegex(saas_ops.OpsError, "Another build/verify/deploy/cleanup"):
                candidate.run_candidate(ops)
        self.assertEqual(ops.calls, [])
        self.assertEqual(candidate._run_ids(ops), set())
        run_id = candidate.run_candidate(ops)
        self.assertEqual(run_id, RUN_ID)
        self.assertEqual([p.name for p in normal_state.iterdir()], ["operation.lock"])
        self.assertTrue((ops.state / run_id / "receipt.json").is_file())
        self.assertFalse((normal_state / run_id).exists())

    def test_fixtures_must_hold_only_a_plain_executable_cases_file(self):
        def rejected():
            ops = FakeLabOps(self.root)
            with self.assertRaisesRegex(saas_ops.OpsError, "fixture|fixtures"):
                candidate.run_candidate(ops)
            self.assertEqual(ops.calls, [])

        self._reset_fixtures()
        (self.fixtures / "extra").write_text("unexpected")
        rejected()

        self._reset_fixtures()
        (self.fixtures / candidate.FIXTURE_NAME).chmod(0o600)
        rejected()

        self._reset_fixtures()
        (self.fixtures / candidate.FIXTURE_NAME).rename(self.fixtures / "other")
        rejected()

        self._reset_fixtures()
        outside = Path(self.temp.name) / "outside-cases"
        outside.write_bytes(b"\x7fELF outside fixture")
        outside.chmod(0o700)
        (self.fixtures / candidate.FIXTURE_NAME).unlink()
        (self.fixtures / candidate.FIXTURE_NAME).symlink_to(outside)
        rejected()

        self._reset_fixtures()
        shutil.rmtree(self.fixtures)
        rejected()

    def test_unlock_runs_when_cleanup_fails(self):
        ops = FakeLabOps(self.root, fail_cleanup=True)
        with self.assertRaisesRegex(saas_ops.OpsError, "synthetic cleanup failure"):
            candidate.run_candidate(ops)
        self.assertEqual([call[0] for call in ops.calls],
                         ["lock", "locked", "build", "verify", "cleanup", "unlock"])
        with saas_ops.Ops(root=self.root).lock(), candidate.LabOps(root=self.root).lock():
            pass

    def test_run_candidate_rejects_plain_ops(self):
        ops = saas_ops.Ops(root=self.root, state=self.root / "tmp" / "cron-go-lab" / "plain")
        with self.assertRaises(saas_ops.OpsError):
            candidate.run_candidate(ops)

    def test_main_takes_no_arguments_and_runs_isolated_flow(self):
        with self.assertRaises(saas_ops.OpsError):
            candidate.main(["cron"])
        with patch.object(candidate, "LabOps") as ops_class, \
                patch.object(candidate, "run_candidate", return_value=RUN_ID) as run:
            self.assertEqual(candidate.main([]), 0)
            ops_class.assert_called_once_with()
            run.assert_called_once_with(ops_class.return_value)


if __name__ == "__main__":
    unittest.main()
