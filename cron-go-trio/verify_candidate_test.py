"""python3 -B -m unittest discover -s cron-go-trio -p verify_candidate_test.py"""
from contextlib import redirect_stderr
import io
import json
from pathlib import Path
import shutil
import signal
import struct
import tarfile
import tempfile
import types
import unittest
from unittest.mock import Mock, patch

import verify_candidate as lab

ops = lab.ops
RUN = lab.NAME + "-0123456789ab"
IMAGE = "sha256:" + "a" * 64


def elf(kind=1):
    # Minimal program table for the static-link preflight, never executed.
    binary = bytearray(120)
    struct.pack_into("<7s", binary, 0, b"\x7fELF\x02\x01\x01")
    struct.pack_into("<HH", binary, 16, 2, 62)
    struct.pack_into("<Q", binary, 32, 64)
    struct.pack_into("<HH", binary, 54, 56, 1)
    struct.pack_into("<II", binary, 64, kind, 5)
    return bytes(binary)


class CandidateTest(unittest.TestCase):
    def setUp(self):
        lab.LAB.mkdir(parents=True, exist_ok=True)
        directory = tempfile.TemporaryDirectory(dir=lab.LAB)
        self.addCleanup(directory.cleanup)
        self.start(patch.object(lab, "LAB", Path(directory.name)))
        self.start(patch.object(ops, "run", side_effect=AssertionError("No subprocesses in unit tests")))
        self.start(patch.object(ops, "print"))
        self.app = lab.LabOps(state=lab.LAB / "ops-state")
        self.app.initialize()
        self.cases = lab.LAB / "fixtures/cases"
        self.cases.parent.mkdir()
        self.cases.write_bytes(elf())
        self.cases.chmod(0o755)
        self.docker = self.start(patch.object(ops.Ops, "docker", return_value=""))
        self.app.readiness = Mock()

    def start(self, patcher):
        self.addCleanup(patcher.stop)
        return patcher.start()

    def test_build_context_allows_each_go_embed_by_exact_path(self):
        # This project uses literal filenames, one per directive. A new pattern
        # needs explicit review before adding anything to the image context.
        embeds = set()
        for root in ("cmd/cron", "internal"):
            for file in (lab.PROJECT / root).rglob("*.go"):
                if file.name.endswith("_test.go"):
                    continue
                for line in file.read_text().splitlines():
                    line = line.lstrip()
                    if line.startswith(("//go:embed ", "//go:embed\t")):
                        asset = line.removeprefix("//go:embed").strip()
                        self.assertRegex(asset, r"^[\w.-]+$")
                        embeds.add((file.parent / asset).relative_to(lab.PROJECT).as_posix())

        inputs = {".dockerignore", "Dockerfile", "go.mod", "go.sum", *embeds}
        listing = "".join(f"{lab.TARGET.project}/{name}\0" for name in sorted(inputs))
        self.app.inspect = Mock(return_value={"Id": IMAGE})
        with patch.object(ops, "run", return_value=listing):
            self.app.build(lab.NAME)
        context = self.docker.call_args.args[-1]
        for name in inputs:
            self.assertTrue((context / name).is_file(), name)
        # Directory-wide exceptions also admit private files beneath them.
        rules = (context / ".dockerignore").read_text().splitlines()
        self.assertEqual(rules[:5], ["**", "!go.mod", "!go.sum", "!cmd/cron/*.go", "!internal/**/*.go"])
        self.assertCountEqual(rules[5:-1], ["!" + name for name in embeds])
        self.assertEqual(rules[-1], "**/*_test.go")

    def candidate(self):
        self.source = lab.LAB / "project"
        self.source.mkdir()
        (self.source / "checks").mkdir()
        for name in ("test-env.json", "verify.sh"):
            shutil.copyfile(lab.PROJECT / "checks" / name, self.source / "checks" / name)
        self.app.snapshot = Mock(side_effect=lambda target, dest, src=None: shutil.copytree(self.source, dest))
        self.start(patch.object(ops.uuid, "uuid4", return_value=Mock(hex="0123456789ab" + "0" * 20)))
        labels = {ops.OWNER + ".repo": self.app.repo_id, ops.OWNER + ".run": RUN}
        self.app.inspect = Mock(side_effect=lambda kind, name, **kwargs: {
            "Id": IMAGE if kind == "image" else "id-" + name,
            "Config": {"Labels": labels}, "Labels": labels,
        })
        self.app.build(lab.NAME)
        path, receipt, target = self.app.load(RUN)
        self.assertEqual(target, lab.TARGET)
        self.assertEqual(json.loads((path / "compose.json").read_text()), {})
        self.assertIsNone(receipt["baseline_container"])
        self.app.snapshot.assert_called_once_with(lab.TARGET, path / "source", None)
        def compile_fixture(command, cwd, env):
            self.assertEqual(cwd, path / "source")
            self.assertEqual(command[-1], "./checks/cases")
            for key, value in {"CGO_ENABLED": "0", "GOTOOLCHAIN": "local", "GOPROXY": "off",
                               "GOWORK": "off", "GOMAXPROCS": "1"}.items():
                self.assertEqual(env[key], value)
            output = command[command.index("-o") + 1]
            output.write_bytes(elf())
            output.chmod(0o755)
        with patch.object(ops, "run", side_effect=compile_fixture):
            self.app.fixture(RUN, Path("/lab/go"))
        return path

    def test_refuses_stale_image_snapshot_or_fixture_before_docker(self):
        run = self.candidate()
        self.docker.reset_mock()
        for file, diagnostic in [(self.source / "new.go", "Project changed"),
                                 (run / "source/changed.lua", "Saved source changed"),
                                 (run / "fixtures/cases", "replaced fixture")]:
            file.write_bytes(elf() + b"different")
            with self.assertRaisesRegex(ops.OpsError, diagnostic):
                self.app.check_candidate(RUN)
            file.unlink()
        self.docker.assert_not_called()

    def test_edit_during_verification_fails_receipt(self):
        self.candidate()
        def edit(*args, **kwargs):
            if args[0] == "exec":
                (self.source / "new.go").write_text("changed")
            return ""
        self.docker.side_effect = edit
        with self.assertRaisesRegex(ops.OpsError, "Project changed"):
            self.app.check_candidate(RUN)
        self.assertEqual(self.app.load(RUN)[1]["status"], "verify-failed")

    def test_cli_has_only_lab_actions_and_uses_checkout_lock(self):
        with patch.object(ops.Ops, "lock") as lock, patch.object(lab.LabOps, "build") as build:
            lab.main(["build"])
            lock.return_value.__enter__.assert_called_once()
            build.assert_called_once_with(lab.NAME)
        for action in ["deploy", "rollback", "config-apply", "preview"]:
            with self.assertRaises(SystemExit), redirect_stderr(io.StringIO()):
                lab.main([action, RUN])
        with self.assertRaises(ops.OpsError):
            self.app.cleanup("cron-0123456789ab")
        self.docker.assert_not_called()

    def test_strict_fixture(self):
        dest = lab.LAB / "staged"
        extra = self.cases.parent / "other"
        extra.mkdir()
        with self.assertRaises(ops.OpsError):
            lab.stage_cases(self.cases.parent, dest)
        extra.rmdir()
        self.cases.chmod(0o644)
        with self.assertRaises(ops.OpsError):
            lab.stage_cases(self.cases.parent, dest)
        self.cases.chmod(0o755)
        for i, contents in enumerate([b"#!/bin/sh", elf(2), elf(3), elf()[:-1]]):
            self.cases.write_bytes(contents)
            with self.assertRaises(ops.OpsError):
                lab.stage_cases(self.cases.parent, dest.with_name(f"bad-{i}"))
        self.cases.unlink()
        self.cases.symlink_to(lab.PROJECT / "Dockerfile")
        with self.assertRaises(ops.OpsError):
            lab.stage_cases(self.cases.parent, dest)

    def test_isolated_verify_and_cleanup(self):
        self.candidate()

        def docker(*args, **kwargs):
            if args[:2] == ("cp", "--archive"):
                with tarfile.open(fileobj=kwargs["stdin_file"]) as archive:
                    self.assertEqual(archive.getnames(), ["saas-fixtures", "saas-fixtures/cases"])
                    self.assertEqual(archive.extractfile("saas-fixtures/cases").read(), elf())
                    self.assertEqual(archive.getmember("saas-fixtures/cases").mode, 0o755)
            return ""

        self.docker.side_effect = docker
        self.app.check_candidate(RUN)
        calls = [call.args for call in self.docker.call_args_list]
        network, = [c for c in calls if c[:2] == ("network", "create")]
        self.assertIn("--internal", network)
        deps = [c for c in calls if c[0] == "run"]
        self.assertEqual([c[c.index("--network-alias")+1] for c in deps], ["mongo", "redis"])
        mongo, redis = deps
        self.assertEqual([c for c in calls if "--ulimit" in c], [mongo])
        self.assertEqual(mongo.count("--ulimit"), 1)
        self.assertEqual(mongo[mongo.index("--ulimit")+1], "nofile=65536:65536")
        self.assertLess(mongo.index("--ulimit"), mongo.index(IMAGE))
        for dep, alias in [(mongo, "mongo"), (redis, "redis")]:
            self.assertEqual(dep[dep.index(IMAGE):], (IMAGE, *ops.DEPENDENCIES[alias][1]))
            self.assertEqual(dep[dep.index("--cpus")+1], "1")
            self.assertEqual(dep[dep.index("--pids-limit")+1], "256")
            self.assertEqual(dep[dep.index("--security-opt")+1], "no-new-privileges")
        app, = [c for c in calls if c[0] == "create"]
        self.assertEqual(app[app.index("--pids-limit")+1], "512")
        for c in [app, *deps]:
            self.assertIn("--pull=never", c)
            self.assertIn(ops.OWNER + ".run=" + RUN, c)
            self.assertEqual(c[c.index("--network")+1], network[-1])
            self.assertEqual(c[c.index("--memory")+1], "3g" if c == app else "1g")
        self.assertEqual(app[-4:], (IMAGE, *lab.TARGET.command))
        for k, v in lab.ENV.items():
            self.assertIn(k + "=" + v, app)
        self.assertTrue(any(c[:2] == ("cp", "--archive") for c in calls))
        self.assertEqual(self.app.readiness.call_count, 2)
        self.assertEqual(self.app.load(RUN)[1]["status"], "verified")
        self.app.cleanup(RUN)
        self.assertEqual(self.app.load(RUN)[1]["status"], "cleaned")

    def test_refuses_mismatched_mongo_scope_and_clears_run_on_failure(self):
        self.candidate()
        original = self.app.docker
        prefix = "saas-ops-" + RUN + "-"
        for value in (prefix + "mongo", prefix + "net", ops.OWNER + ".run=" + RUN,
                      ops.OWNER + ".repo=" + self.app.repo_id, "mongo", "mongod"):
            with self.subTest(value=value):
                self.docker.reset_mock()

                def mismatch(*args, **kwargs):
                    if args[0] == "run":
                        changed = list(args)
                        changed[changed.index(value)] = "foreign"
                        return original(*changed, **kwargs)
                    return original(*args, **kwargs)

                with patch.object(self.app, "docker", side_effect=mismatch) as helper:
                    with self.assertRaisesRegex(ops.OpsError, "Unexpected lab dependency"):
                        self.app.check_candidate(RUN)
                self.assertFalse(any(c.args[0] == "run" for c in self.docker.call_args_list))
                receipt = self.app.load(RUN)[1]
                self.assertEqual(receipt["status"], "verify-failed")
                self.assertEqual(receipt["resources"], [])
                mongo, = [c for c in helper.call_args_list if c.args[0] == "run"]
                with self.assertRaisesRegex(ops.OpsError, "outside lab verification"):
                    original(*mongo.args, **mongo.kwargs)

    def test_failure_removes_containers_then_network(self):
        self.candidate()

        def fail(*args, **kwargs):
            if args[0] == "exec":
                raise ops.OpsError("case failed")
            return ""

        self.docker.side_effect = fail
        with self.assertRaisesRegex(ops.OpsError, "case failed"):
            self.app.check_candidate(RUN)
        receipt = self.app.load(RUN)[1]
        self.assertEqual(receipt["status"], "verify-failed")
        self.assertEqual(receipt["resources"], [])
        removed = [c.args[-1] for c in self.docker.call_args_list if c.args[1] == "rm"]
        self.assertEqual(removed, ["id-saas-ops-" + RUN + "-" + n for n in ("app", "redis", "mongo", "net")])

    def test_wrong_image_ownership_blocks_cleanup(self):
        self.candidate()
        self.app.inspect.side_effect = None
        self.app.inspect.return_value = {"Config": {"Labels": {}}}
        with self.assertRaisesRegex(ops.OpsError, "ownership"):
            self.app.cleanup(RUN)
        self.assertEqual(self.docker.call_count, 1)  # build only


class BehaviorTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        source = (lab.PROJECT / "checks/verify.sh").read_text()
        cls.check = types.ModuleType("behavior")
        exec(compile(source, "verify.sh", "exec"), vars(cls.check))

    def test_exact_tree_and_partial_samples_do_not_hide_valid_children(self):
        lab.LAB.mkdir(parents=True, exist_ok=True)
        with tempfile.TemporaryDirectory(dir=lab.LAB) as directory:
            root = Path(directory)
            executable = root / "cron"
            executable.touch()
            procs = []

            def proc(pid, parent, flags="", state="S", group=10):
                p = root / str(pid)
                p.mkdir()
                (p / "exe").symlink_to(executable)
                (p / "cmdline").write_bytes(("/app/cron\0" + flags).encode())
                (p / "stat").write_text(f"{pid} (cron) {state} {parent} {group} 10 0\n")
                procs.append(p)
                return p

            supervisor = Mock(pid=10)
            proc(10, self.check.os.getpid())
            expected = dict(zip(self.check.WORKERS + self.check.CONSUMERS, range(20, 66), strict=True))
            for name in self.check.CONSUMERS:
                proc(expected[name], expected["domain-events"], f"--worker=domain-events\0--consumer={name}\0")
            for name in self.check.WORKERS:
                proc(expected[name], 10, f"--worker={name}\0")
            with patch.object(self.check, "others", return_value=procs), patch.object(self.check, "CRON", executable):
                issues = []
                self.assertEqual(self.check.tree(supervisor, issues), expected)
                self.assertEqual(issues, [])
                proc(80, 1, state="Z")
                proc(81, 10, "--worker=goals\0private-value\0")
                proc(82, 10, "--worker=goals\0", group=82)
                # Even a complete set of names fails with an extra process.
                self.assertEqual(self.check.tree(supervisor, issues), expected)
                self.assertEqual(len(issues), 3)
                self.assertIn("zombie", issues[0])
                self.assertNotIn("private-value", str(issues))
                (root / str(expected.pop("goals")) / "exe").unlink()
                (root / str(expected.pop("polar-gifts-v1")) / "stat").write_text("65 (cron) S 10 10 10")
                self.assertEqual(self.check.tree(supervisor, issues), expected)
                self.assertIn("proc read errno", str(issues))
                self.assertIn("unverified dispatcher", str(issues))

    def test_invalid_sample_blocks_stability_even_with_all_names(self):
        current = dict(zip(sorted(self.check.EXPECTED), range(100, 146)))
        supervisor = Mock()
        supervisor.poll.return_value = None

        def extra_process(_, issues):
            issues.append("pid=17 parent=1 zombie")
            return current

        with patch.object(self.check, "tree", side_effect=extra_process), patch.object(self.check, "time") as clock:
            clock.monotonic.side_effect = range(40)
            with self.assertRaisesRegex(RuntimeError, r"startup verified 46/46, missing \[\].*zombie"):
                self.check.stable(supervisor)

    def test_smoke_log_is_bounded_and_never_relays_arbitrary_fields(self):
        logs = self.check.SmokeLog()

        def record(**data):
            return json.dumps({"data": data}).encode() + b"\n"

        started = record(message="Started cron worker process", name="goals", pid=17, restartCount=1)
        output = (b"secret" * 1000 + started + b"secret\n" +
                  record(message="Domain event consumer ready", consumer="raid-history-v1") +
                  record(message="startup failed", worker="goals", errorCode="secret") * 40 +
                  record(message="secret", worker="goals") +
                  record(message="pass failed", worker="secret") +
                  record(message="Cron worker process exited", name="goals", code=1, signal="SIGKILL") + started)
        self.check.read_lines(io.BytesIO(output), logs.record)
        self.assertEqual(logs.started, {"goals"})
        self.assertEqual(logs.ready, {"raid-history-v1"})
        self.assertEqual(len(logs.events), 16)
        self.assertIn("SIGKILL", logs.events[-2])
        self.assertIn("pid=17 restartCount=1", logs.events[-1])
        self.assertNotIn("secret", str(logs.events))

    def test_case_failure_is_immediate_and_rejects_untrusted_details(self):
        failure = "FAIL goals: case assertion or fixture failure; last operation binary at game_goals.go:32"
        with patch.object(self.check, "print", create=True) as output:
            self.check.case_diagnostic((failure + "\n").encode())
            output.assert_called_once_with(failure, flush=True)
            self.check.case_diagnostic(b"FAIL goals: secret\n")
            output.assert_called_with("FAIL goals (details withheld)", flush=True)
            self.check.case_diagnostic(b"FAIL secret: binary exit 1\n")
            self.check.case_diagnostic(b"provider body\n")
            self.assertEqual(output.call_count, 2)

    def test_requires_exact_results(self):
        ok = ["ok " + name for name in self.check.WORKERS]
        good = "31 passed, 0 failed"
        self.check.check_results("\n".join(ok + [good]))
        for lines in (ok, ok + ["131 passed, 0 failed"], ok[1:] + [ok[1], good],
                      ok + [ok[0], good], ok + [good, good], ok[1:] + ["ok stranger", good],
                      ok + ["FAIL goals", good]):
            with self.assertRaises(RuntimeError):
                self.check.check_results("\n".join(lines))

    def test_records_peak_and_detects_transient_pid_exhaustion(self):
        lab.LAB.mkdir(parents=True, exist_ok=True)
        with tempfile.TemporaryDirectory(dir=lab.LAB) as directory, patch.object(self.check, "print", create=True):
            root = Path(directory)
            for name, value in {"current": "45", "max": "512", "events": "max 0\n", "peak": "340"}.items():
                (root / ("pids." + name)).write_text(value)
            pids = self.check.Pids(root)
            (root / "pids.current").write_text("298")
            pids.sample()
            pids.report()
            self.assertEqual(pids.high, 298)
            self.assertIn("kernel peak 340", self.check.print.call_args.args[0])
            (root / "pids.events").write_text("max 1\n")
            with self.assertRaisesRegex(RuntimeError, "PID budget"):
                pids.report()

    def test_drain_reaps_zombie_and_escalates_only_adopted_processes(self):
        # 12 is an unrelated child. 13 has exited. 14 ignores TERM and
        # reparents a new child in its own session on death.
        groups = [{12, 13, 14}, {12, 14}, {12, 14, 15}, {12}]
        with patch.object(self.check, "children", side_effect=groups), \
                patch.object(self.check, "time") as clock, patch.object(self.check, "os") as system:
            clock.monotonic.side_effect = [0, 0.1, 2.1, 2.2]
            system.waitpid.side_effect = [(13, 0), (0, 0), (0, 0), (14, 9), (15, 0)]
            self.check.drain({12})
            self.assertEqual([c.args for c in system.kill.call_args_list], [
                (14, signal.SIGTERM), (14, signal.SIGKILL),
            ])
            self.assertTrue(all(c.args[0] != 12 for c in system.waitpid.call_args_list))

    def test_restart_must_leave_every_other_pid_intact(self):
        before = dict(zip(sorted(self.check.EXPECTED), range(100, 146)))
        after = before | {"dashboard-activity": 200, "polar-gifts-v1": 201}
        supervisor = Mock()
        supervisor.poll.return_value = None
        with patch.object(self.check, "tree", return_value=after), self.assertRaisesRegex(RuntimeError, "restart"):
            self.check.stable(supervisor, before, "dashboard-activity")

    def test_waits_for_signaled_pid_to_disappear_then_stabilize(self):
        before = dict(zip(sorted(self.check.EXPECTED), range(100, 146)))
        after = before | {"dashboard-activity": 200}
        supervisor = Mock()
        supervisor.poll.return_value = None
        samples = [before, {}] + [after] * 10
        with patch.object(self.check, "tree", side_effect=samples), patch.object(self.check, "time") as clock:
            clock.monotonic.side_effect = range(30)
            self.assertEqual(self.check.stable(supervisor, before, "dashboard-activity"), after)


if __name__ == "__main__":
    unittest.main()
