"""First-install guardrails using fake Docker and temporary credential files only."""
import json
from pathlib import Path
import sys
import tempfile
import unittest
from unittest.mock import Mock, patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import growth_install
import saas_ops as ops


class GrowthTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.target = ops.TARGETS["growth"]
        (self.root / self.target.project).mkdir()
        self.runner = ops.Ops(self.root)
        self.runner.production_root = Mock()
        self.runner.target_container = Mock(return_value=None)
        self.runner.docker = Mock(return_value="f")
        self.runner.inspect = Mock(return_value={
            "Id": "db", "State": {"Running": True}, "NetworkSettings": {"Networks": {"databases": {}}},
            "Config": {"Env": ["POSTGRES_USER=owner"], "Labels": {
                "com.docker.compose.project": "databases", "com.docker.compose.service": "postgres"}}})

    def test_existing_database_or_container_refused(self):
        self.runner.docker.return_value = "t"
        with self.assertRaises(ValueError):
            growth_install.prepare(self.runner, self.target)
        self.runner.target_container.return_value = {"Id": "other"}
        with self.assertRaises(ValueError):
            growth_install.prepare(self.runner, self.target)
        self.assertEqual(self.runner.docker.call_count, 1)
        self.assertFalse((self.root / self.target.project / ".env").exists())

    def test_credentials_private_and_provision_only_own_database(self):
        growth_install.prepare(self.runner, self.target)
        path = self.root / self.target.project / ".env"
        self.assertEqual(path.stat().st_mode & 0o777, 0o600)
        with self.assertRaises(FileExistsError):
            growth_install.prepare(self.runner, self.target)
        env = dict(row.split("=", 1) for row in path.read_text().splitlines())
        service = {"networks": {"databases": {}}, "environment": env}
        config = {"services": {"growth": service}}
        self.runner.docker.side_effect = ["f", "", "11|22|33"]
        with patch.object(Path, "read_bytes", return_value=b"unchanged"):
            identity = growth_install.provision(self.runner, self.target, config)
            self.assertEqual(identity, "11|22|33")
        args, kwargs = self.runner.docker.call_args_list[-2]
        self.assertIn("owner", args)
        self.assertIn("REVOKE ALL ON DATABASE growth FROM PUBLIC", kwargs["stdin_text"])
        self.assertNotIn(env["GROWTH_READ_KEY"], kwargs["stdin_text"])
        with patch.object(Path, "read_bytes", return_value=b"unchanged"):
            self.runner.docker.side_effect = ["t", identity]
            self.assertEqual(growth_install.provision(self.runner,self.target,config,identity), identity)
            self.runner.docker.side_effect = ["t", "11|22|99"]
            with self.assertRaises(ValueError):
                growth_install.provision(self.runner,self.target,config,identity)
        service["ports"] = [3212]
        with self.assertRaises(ValueError):
            growth_install.provision(self.runner, self.target, config)

    def test_readiness_uses_in_image_probe(self):
        self.runner.readiness("db", self.target, timeout=1)
        self.runner.docker.assert_called_once_with("exec", "db", "curl", "-fsS", "--max-time", "3",
                                                   "http://127.0.0.1:3212/health", capture=True, timeout=10)

    def test_first_install_only_removes_its_own_image_and_label(self):
        receipt = {"run": "growth-123456abcdef", "image": "candidate", "baseline_container": None}
        live = {"Id": "new", "Image": "other", "Config": {"Labels": {ops.OWNER+".release": "other"}}}
        self.runner.target_container.return_value = live
        with self.assertRaises(ops.OpsError):
            self.runner.restore(None, receipt, self.target)
        live["Image"] = "candidate"
        with self.assertRaises(ops.OpsError):
            self.runner.restore(None, receipt, self.target)
        self.runner.docker.assert_not_called()
        live["Config"]["Labels"][ops.OWNER+".release"] = receipt["run"]
        self.runner.restore(None, receipt, self.target)
        self.runner.docker.assert_called_once_with("container", "rm", "--force", "new", capture=True)

    def test_changed_configuration_and_missing_postgres_check_refused(self):
        self.runner.config = Mock(return_value=({}, "hash", "changed"))
        receipt = {"config_digest": "sealed", "check": {"dependencies": []}}
        with self.assertRaisesRegex(ops.OpsError, "configuration changed"):
            self.runner.install_growth(None, receipt, self.target)
        receipt["config_digest"] = "changed"
        with self.assertRaisesRegex(ops.OpsError, "PostgreSQL"):
            self.runner.install_growth(None, receipt, self.target)
        self.runner.docker.assert_not_called()

    def test_initial_release_requires_exact_verified_image_and_restores_on_failure(self):
        path = self.root / "install"
        path.mkdir()
        check = self.root / "ops/checks/growth.sh"
        check.parent.mkdir(parents=True)
        check.write_bytes(b"fixture")
        receipt = {"run": "growth-123456abcdef", "image": "sha256:" + "2"*64,
                   "check_digest": ops.digest(check.read_bytes()), "check": {"dependencies": ["postgres"]},
                   "config_digest": "sealed", "config_hash": "hash"}
        config = {"services": {"growth": {"container_name": "dima-growth", "environment": {"DATABASE_URL": "test-db"}}}}
        ops.atomic_json(path / "compose.json", config)
        receipt["saved_config_digest"] = ops.digest(json.dumps(config).encode())
        self.runner.config = Mock(return_value=(config, "hash", "sealed"))
        live = {"Id": "first", "Image": receipt["image"], "Config": {"Labels": {ops.OWNER+".release": receipt["run"]}}}
        self.runner.live = Mock(return_value=live)
        self.runner.target_container.return_value = live
        self.runner.compose = Mock()
        self.runner.readiness = Mock(side_effect=ops.OpsError("not ready"))
        self.runner.releases = Mock(return_value=[])
        self.runner.docker.return_value = "startup diagnostics"
        with patch.object(growth_install, "provision", return_value="11|22|33") as provision:
            with self.assertRaisesRegex(ops.OpsError, "not ready"):
                self.runner.install_growth(path, receipt, self.target)
            provision.assert_called_once()
        self.runner.readiness.assert_called_once_with("first", self.target, image=receipt["image"])
        self.assertIn("--no-recreate", self.runner.compose.call_args.args)
        release = json.loads(self.runner.compose.call_args.kwargs["config"].read_text())["services"]["growth"]
        self.assertEqual(release["image"], receipt["image"])
        self.assertEqual(release["labels"][ops.OWNER+".config-hash"], "hash")
        self.assertEqual(receipt["status"], "rolled-back")
        self.assertEqual((path / "install.log").read_text(), "startup diagnostics")
        self.runner.docker.assert_called_with("container", "rm", "--force", "first", capture=True)

        # A rebuilt image can correct resource limits while retaining the DB.
        self.runner.releases.return_value = [(1, path, dict(receipt))]
        retry = dict(receipt, config_digest="new", run="growth-abcdef123456")
        self.runner.config.return_value = (config, "hash", "new")
        self.runner.release_config = Mock()
        for url, expected in [("test-db", "11|22|33"), ("changed", None)]:
            config["services"]["growth"]["environment"]["DATABASE_URL"] = url
            with patch.object(growth_install, "provision", side_effect=ValueError("stop here")) as provision:
                with self.assertRaisesRegex(ValueError, "stop here"):
                    self.runner.install_growth(path, retry, self.target)
                self.assertEqual(provision.call_args.args[-1], expected)

    def test_cleanup_keeps_rolled_back_first_install_for_recovery(self):
        self.runner.state = self.root / "state"
        run = "growth-123456abcdef"
        path = self.runner.state / run
        path.mkdir(parents=True)
        self.runner.save(path, {"run": run, "repo": str(self.root), "target": "growth",
                               "resources": [], "status": "rolled-back", "tag": "candidate",
                               "growth_database": "11|22|33", "baseline_container": None})
        self.runner.inspect.return_value = None
        self.runner.cleanup(run)
        self.assertEqual(self.runner.releases("growth")[0][2]["growth_database"], "11|22|33")
