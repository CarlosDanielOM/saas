#!/usr/bin/env python3
"""Stdlib-only mocked tests for the isolated cron-go-lab verification adapter."""
from __future__ import annotations

import contextlib
import io
import json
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


def static_elf_bytes():
    """A tiny ELF64 little-endian x86_64 executable with no PT_INTERP."""
    ident = b"\x7fELF" + bytes((2, 1, 1, 0)) + b"\x00" * 8
    header = bytearray(64)
    header[0:16] = ident
    header[16:18] = (2).to_bytes(2, "little")
    header[18:20] = (62).to_bytes(2, "little")
    header[20:24] = (1).to_bytes(4, "little")
    header[32:40] = (64).to_bytes(8, "little")
    header[52:54] = (64).to_bytes(2, "little")
    header[54:56] = (56).to_bytes(2, "little")
    header[56:58] = (1).to_bytes(2, "little")
    program = bytearray(56)
    program[0:4] = (1).to_bytes(4, "little")
    program[4:8] = (5).to_bytes(4, "little")
    program[16:24] = (0x400000).to_bytes(8, "little")
    program[24:32] = (0x400000).to_bytes(8, "little")
    program[32:40] = (120).to_bytes(8, "little")
    program[40:48] = (120).to_bytes(8, "little")
    program[48:56] = (0x1000).to_bytes(8, "little")
    return bytes(header) + bytes(program) + b"\x00" * 8


class FakeLabOps(candidate.LabOps):
    def __init__(
        self,
        root,
        *,
        fail_build=False,
        fail_compile=False,
        fail_verify=False,
        fail_cleanup=False,
        mutate_check_on_build=False,
        mutate_env_on_build=False,
        mutate_source_on_compile=False,
        mutate_fixture_on_verify=False,
        mutate_source_on_verify=False,
        corrupt_source_digest=False,
        source_symlink=False,
        cases_bytes=None,
    ):
        super().__init__(root=root)
        self.calls = []
        self.fail_build = fail_build
        self.fail_compile = fail_compile
        self.fail_verify = fail_verify
        self.fail_cleanup = fail_cleanup
        self.mutate_check_on_build = mutate_check_on_build
        self.mutate_env_on_build = mutate_env_on_build
        self.mutate_source_on_compile = mutate_source_on_compile
        self.mutate_fixture_on_verify = mutate_fixture_on_verify
        self.mutate_source_on_verify = mutate_source_on_verify
        self.corrupt_source_digest = corrupt_source_digest
        self.source_symlink = source_symlink
        self.cases_bytes = cases_bytes or static_elf_bytes()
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
        source = run_dir / "source"
        files = {
            "go.mod": "module dimacron\n\ngo 1.25.0\n",
            "go.sum": "synthetic go.sum\n",
            "cmd/cron/main.go": "package main\n",
            "checks/cases/main.go": "package main\n",
            "checks/lab/lab.go": "package lab\n",
            "internal/widgets/dbd.json": "{}\n",
        }
        for relative, content in files.items():
            path = source / relative
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(content, encoding="utf-8")
        digest = saas_ops.tree_hash(source)
        if self.source_symlink:
            outside = self.root / "outside-source"
            outside.write_text("outside\n", encoding="utf-8")
            (source / "unsafe-link").symlink_to(outside)
        if self.corrupt_source_digest:
            digest = "0" * 64
        self.save(
            run_dir,
            {
                "run": RUN_ID,
                "repo": str(self.root),
                "target": candidate.TARGET_NAME,
                "status": "built",
                "resources": [],
                "source_digest": digest,
            },
        )
        self.created = True

    def build(self, name, source_dir=None):
        self.calls.append(("build", name, source_dir))
        if name != candidate.TARGET_NAME:
            raise AssertionError(f"unexpected target {name}")
        self._create_run()
        if self.mutate_check_on_build:
            (self.root / candidate.CHECK_RELATIVE).write_text("#!/bin/sh\n# changed\n", encoding="utf-8")
        if self.mutate_env_on_build:
            (self.root / candidate.TEST_ENV_RELATIVE).write_text('{"TZ": "UTC", "EXTRA": "1"}\n', encoding="utf-8")
        if self.fail_build:
            raise saas_ops.OpsError("synthetic build failure")

    def compile_cases(self, source_dir, output):
        self.calls.append(("compile_cases", Path(source_dir), Path(output)))
        if self.fail_compile:
            raise saas_ops.OpsError("synthetic compile failure")
        if self.mutate_source_on_compile:
            target = Path(source_dir) / "cmd/cron/main.go"
            target.write_text("package changed\n", encoding="utf-8")
        Path(output).write_bytes(self.cases_bytes)
        Path(output).chmod(0o700)

    def verify(self, run_id, check, fixtures=None, test_env=None, dependencies=()):
        self.calls.append(
            (
                "verify",
                run_id,
                Path(check),
                Path(test_env),
                Path(fixtures) if fixtures is not None else None,
                tuple(dependencies),
            )
        )
        if self.mutate_fixture_on_verify:
            (Path(fixtures) / candidate.FIXTURE_NAME).write_bytes(b"mutated fixture")
        if self.mutate_source_on_verify:
            (self.state / run_id / "source" / "cmd/cron/main.go").write_text(
                "package changed\n",
                encoding="utf-8",
            )
        if self.fail_verify:
            raise saas_ops.OpsError("synthetic verify failure")
        receipt_path = self.state / run_id / "receipt.json"
        receipt = json.loads(receipt_path.read_text(encoding="utf-8"))
        receipt["status"] = "verified"
        self.save(self.state / run_id, receipt)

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
        self.check_file = self.root / candidate.CHECK_RELATIVE
        self.check_file.parent.mkdir(parents=True, exist_ok=True)
        self.check_file.write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
        self.test_env_file = self.root / candidate.TEST_ENV_RELATIVE
        self.test_env_file.write_text('{"TZ": "UTC"}\n', encoding="utf-8")
        self.fixtures = self.root / candidate.FIXTURES_RELATIVE
        self._reset_fixtures()

    def _reset_fixtures(self):
        if self.fixtures.is_symlink() or self.fixtures.is_file():
            self.fixtures.unlink()
        elif self.fixtures.is_dir():
            shutil.rmtree(self.fixtures)
        self.fixtures.mkdir(parents=True)
        binary = self.fixtures / candidate.FIXTURE_NAME
        binary.write_bytes(b"\x7fELF stale manual fixture")
        binary.chmod(0o700)

    def _clear_lab_state(self):
        state = self.root / "tmp" / "cron-go-lab" / "ops-state"
        if state.is_symlink() or state.is_file():
            state.unlink()
        elif state.is_dir():
            shutil.rmtree(state)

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
        self.assertEqual(candidate.GO_BIN, Path("/root/saas/tmp/cron-go-lab/go/bin/go"))
        self.assertEqual(candidate.GO_CACHE, Path("/home/dev/.cache/go-build"))
        self.assertEqual(candidate.GO_MODCACHE, Path("/home/dev/go/pkg/mod"))
        self.assertNotIn(candidate.TARGET_NAME, saas_ops.TARGETS)
        for name, production in saas_ops.TARGETS.items():
            self.assertNotEqual(target, production, name)

    def test_image_runtime_limits_account_cmd_cache_and_embed_asset(self):
        dockerfile = (HERE / "Dockerfile").read_text(encoding="utf-8")
        self.assertIn('CMD ["/app/cron"]', dockerfile)
        self.assertIn("USER 10001:10001", dockerfile)
        self.assertIn("python3", dockerfile)
        builder, runtime = dockerfile.split("FROM alpine:", 1)
        self.assertRegex(runtime, r"(?m)^ENV GOMAXPROCS=1\s*$")
        self.assertNotIn("GOMAXPROCS=2", runtime)
        self.assertNotIn("--mount=type=cache", runtime)
        self.assertIn("--mount=type=cache", builder)
        self.assertIn("target=/root/.cache/go-build", builder)
        self.assertIn("sharing=locked", builder)
        self.assertIn("CGO_ENABLED=0", builder)
        self.assertIn("GOTOOLCHAIN=local", builder)
        self.assertIn("test -s internal/widgets/dbd.json", builder)
        self.assertIn("addgroup -S -g 10001 dimacron", dockerfile)
        self.assertIn("adduser -S -D -H -u 10001 -G dimacron", dockerfile)
        self.assertNotIn("addgroup -S -g 10001 cron", dockerfile)
        self.assertNotIn("adduser -S -D -H -u 10001 -G cron", dockerfile)
        self.assertNotRegex(dockerfile, r"add(?:user|group)[^\n]*\s-G?\s+cron\b")
        self.assertIn("python3", runtime.split("&&", 1)[0])

        dockerignore = (HERE / ".dockerignore").read_text(encoding="utf-8")
        patterns = [
            line.strip()
            for line in dockerignore.splitlines()
            if line.strip() and not line.strip().startswith("#")
        ]
        self.assertNotIn("*.json", patterns)
        self.assertNotIn("**/*.json", patterns)
        self.assertNotIn("internal/widgets/dbd.json", patterns)
        self.assertIn("checks", patterns)
        self.assertIn("verify_candidate.py", patterns)
        self.assertIn("verify_candidate_test.py", patterns)

    def test_state_stays_under_ignored_tmp_and_rejects_outside(self):
        ops = candidate.LabOps(root=self.root)
        base = (self.root / "tmp" / "cron-go-lab").resolve()
        self.assertTrue(ops.state.is_relative_to(base))
        self.assertNotEqual(ops.state, Path.home() / ".local/state/saas-ops" / ops.repo_id)
        with self.assertRaises(saas_ops.OpsError):
            candidate.LabOps(root=self.root, state=self.root / "tmp" / "elsewhere")

    def test_state_and_fixture_symlinks_are_rejected(self):
        outside = Path(self.temp.name) / "outside-state"
        outside.mkdir()
        state_link = self.root / "tmp" / "cron-go-lab" / "linked-state"
        state_link.symlink_to(outside)
        with self.assertRaises(saas_ops.OpsError):
            candidate.LabOps(root=self.root, state=state_link)
        self._reset_fixtures()
        shutil.rmtree(self.fixtures)
        self.fixtures.symlink_to(outside)
        ops = FakeLabOps(self.root)
        with self.assertRaisesRegex(saas_ops.OpsError, "symlink|fixtures"):
            candidate.run_candidate(ops)
        self.assertEqual(ops.calls, [])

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
        for name in ("lock", "inspect", "snapshot", "source_root", "artifact", "owned",
                     "add_resource", "cleanup_resources", "check_file", "readiness",
                     "verify_container", "cleanup", "save"):
            with self.subTest(name=name):
                self.assertIs(getattr(candidate.LabOps, name), getattr(saas_ops.Ops, name))

    def test_target_registration_is_scoped(self):
        self.assertNotIn(candidate.TARGET_NAME, saas_ops.TARGETS)
        with self.assertRaises(saas_ops.OpsError):
            with candidate._registered_lab_target():
                self.assertIs(saas_ops.TARGETS[candidate.TARGET_NAME], candidate.LAB_TARGET)
                raise saas_ops.OpsError("synthetic failure")
        self.assertNotIn(candidate.TARGET_NAME, saas_ops.TARGETS)

    def test_run_candidate_builds_snapshot_fixture_verifies_records_digests_and_cleans_up(self):
        ops = FakeLabOps(self.root)
        stale = (self.fixtures / candidate.FIXTURE_NAME).read_bytes()
        check_bytes = self.check_file.read_bytes()
        env_bytes = self.test_env_file.read_bytes()
        run_id = candidate.run_candidate(ops)
        self.assertEqual(run_id, RUN_ID)
        names = [call[0] for call in ops.calls]
        self.assertEqual(names, ["lock", "locked", "build", "compile_cases", "verify", "cleanup", "unlock"])
        self.assertEqual(ops.calls[2], ("build", candidate.TARGET_NAME, None))
        source_dir = ops.state / RUN_ID / "source"
        self.assertEqual(ops.calls[3][1], source_dir)
        self.assertTrue(ops.calls[3][2].is_relative_to(self.root / "tmp/cron-go-lab"))
        self.assertEqual(ops.calls[3][2].name, candidate.FIXTURE_NAME)
        self.assertEqual(
            ops.calls[4],
            (
                "verify",
                RUN_ID,
                self.check_file,
                self.test_env_file,
                self.fixtures,
                ("mongo", "redis"),
            ),
        )
        self.assertEqual(ops.calls[5], ("cleanup", RUN_ID))
        fixture_bytes = (self.fixtures / candidate.FIXTURE_NAME).read_bytes()
        self.assertEqual(fixture_bytes, static_elf_bytes())
        self.assertNotEqual(fixture_bytes, stale)
        self.assertEqual(ops.state.is_relative_to(ops.root / "tmp/cron-go-lab"), True)
        receipt = json.loads((ops.state / RUN_ID / "receipt.json").read_text(encoding="utf-8"))
        self.assertEqual(receipt["status"], "verified")
        self.assertEqual(receipt["fixture_digest"], saas_ops.digest(static_elf_bytes()))
        self.assertEqual(receipt["test_env_digest"], saas_ops.digest(env_bytes))
        self.assertEqual(receipt["check_digest"], saas_ops.digest(check_bytes))
        self.assertEqual(receipt["source_digest"], saas_ops.tree_hash(source_dir))

    def test_run_candidate_recreates_a_missing_fixture_directory(self):
        shutil.rmtree(self.fixtures)
        ops = FakeLabOps(self.root)
        self.assertEqual(candidate.run_candidate(ops), RUN_ID)
        self.assertEqual((self.fixtures / candidate.FIXTURE_NAME).read_bytes(), static_elf_bytes())
        self.assertTrue((self.fixtures / candidate.FIXTURE_NAME).stat().st_mode & 0o100)

    def test_cleanup_runs_when_verify_fails(self):
        ops = FakeLabOps(self.root, fail_verify=True)
        with self.assertRaisesRegex(saas_ops.OpsError, "synthetic verify failure"):
            candidate.run_candidate(ops)
        self.assertEqual([call[0] for call in ops.calls],
                         ["lock", "locked", "build", "compile_cases", "verify", "cleanup", "unlock"])
        self.assertEqual(ops.calls[5], ("cleanup", RUN_ID))

    def test_cleanup_runs_when_build_fails_after_receipt_and_stale_fixture_is_gone(self):
        ops = FakeLabOps(self.root, fail_build=True)
        with self.assertRaisesRegex(saas_ops.OpsError, "synthetic build failure"):
            candidate.run_candidate(ops)
        self.assertEqual([call[0] for call in ops.calls],
                         ["lock", "locked", "build", "cleanup", "unlock"])
        self.assertEqual(ops.calls[3], ("cleanup", RUN_ID))
        self.assertFalse(self.fixtures.exists())

    def test_cleanup_failure_does_not_mask_original_verify_or_build_error(self):
        for options, message in (
            ({"fail_verify": True, "fail_cleanup": True}, "synthetic verify failure"),
            ({"fail_build": True, "fail_cleanup": True}, "synthetic build failure"),
        ):
            with self.subTest(message=message):
                self._reset_fixtures()
                self._clear_lab_state()
                ops = FakeLabOps(self.root, **options)
                stderr = io.StringIO()
                with contextlib.redirect_stderr(stderr), \
                        self.assertRaisesRegex(saas_ops.OpsError, message):
                    candidate.run_candidate(ops)
                self.assertIn("synthetic cleanup failure", stderr.getvalue())
                self.assertIn("cleanup", [call[0] for call in ops.calls])
                self.assertEqual(ops.calls[-1], ("unlock",))

    def test_run_candidate_refuses_when_lab_lock_is_held(self):
        holder = candidate.LabOps(root=self.root)
        contender = FakeLabOps(root=self.root)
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

    def test_fixtures_preflight_rejects_extra_non_executable_wrong_name_and_links(self):
        def rejected():
            ops = FakeLabOps(self.root)
            with self.assertRaisesRegex(saas_ops.OpsError, "fixture|fixtures|symlink"):
                candidate.run_candidate(ops)
            self.assertEqual(ops.calls, [])

        self._reset_fixtures()
        (self.fixtures / "extra").write_text("unexpected", encoding="utf-8")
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

    def test_fixed_check_and_test_env_validate_utf8_links_and_json(self):
        outside = Path(self.temp.name) / "outside-check.sh"
        outside.write_text("#!/bin/sh\n", encoding="utf-8")
        self.check_file.unlink()
        self.check_file.symlink_to(outside)
        ops = FakeLabOps(self.root)
        with self.assertRaisesRegex(saas_ops.OpsError, "symlink"):
            candidate.run_candidate(ops)
        self.assertEqual(ops.calls, [])

        self.check_file.unlink()
        self.check_file.write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
        self.test_env_file.write_text('{"bad-key": "x"}\n', encoding="utf-8")
        with self.assertRaisesRegex(saas_ops.OpsError, "Test environment"):
            candidate.run_candidate(FakeLabOps(self.root))

        self.test_env_file.write_text('{"TZ": 1}\n', encoding="utf-8")
        with self.assertRaisesRegex(saas_ops.OpsError, "Test environment"):
            candidate.run_candidate(FakeLabOps(self.root))

        self.test_env_file.write_bytes(b"\xff\xfe")
        with self.assertRaisesRegex(saas_ops.OpsError, "UTF-8"):
            candidate.run_candidate(FakeLabOps(self.root))

    def test_source_snapshot_must_match_receipt_digest_and_have_no_links(self):
        ops = FakeLabOps(self.root, corrupt_source_digest=True)
        with self.assertRaisesRegex(saas_ops.OpsError, "source snapshot|digest"):
            candidate.run_candidate(ops)
        self.assertNotIn("compile_cases", [call[0] for call in ops.calls])
        self.assertIn("cleanup", [call[0] for call in ops.calls])

        self._reset_fixtures()
        self._clear_lab_state()
        ops = FakeLabOps(self.root, source_symlink=True)
        with self.assertRaisesRegex(saas_ops.OpsError, "symlink"):
            candidate.run_candidate(ops)
        self.assertNotIn("compile_cases", [call[0] for call in ops.calls])
        self.assertIn("cleanup", [call[0] for call in ops.calls])

    def test_source_or_fixed_input_changes_during_build_are_rejected_with_cleanup(self):
        for options, pattern in (
            ({"mutate_source_on_compile": True}, "Source snapshot changed"),
            ({"mutate_check_on_build": True}, "Check script changed"),
            ({"mutate_env_on_build": True}, "Test environment changed"),
        ):
            with self.subTest(pattern=pattern):
                self._reset_fixtures()
                self._clear_lab_state()
                ops = FakeLabOps(self.root, **options)
                with self.assertRaisesRegex(saas_ops.OpsError, pattern):
                    candidate.run_candidate(ops)
                self.assertNotIn("verify", [call[0] for call in ops.calls])
                self.assertIn("cleanup", [call[0] for call in ops.calls])

    def test_changes_during_verify_are_rejected_with_cleanup(self):
        for options, pattern in (
            ({"mutate_fixture_on_verify": True}, "fixture digest changed"),
            ({"mutate_source_on_verify": True}, "Source snapshot changed"),
        ):
            with self.subTest(pattern=pattern):
                self._reset_fixtures()
                self._clear_lab_state()
                ops = FakeLabOps(self.root, **options)
                with self.assertRaisesRegex(saas_ops.OpsError, pattern):
                    candidate.run_candidate(ops)
                self.assertIn("cleanup", [call[0] for call in ops.calls])

    def test_compile_failure_rejects_missing_case_binary_and_cleans_up(self):
        ops = FakeLabOps(self.root, fail_compile=True)
        with self.assertRaisesRegex(saas_ops.OpsError, "synthetic compile failure"):
            candidate.run_candidate(ops)
        self.assertNotIn("verify", [call[0] for call in ops.calls])
        self.assertIn("cleanup", [call[0] for call in ops.calls])
        self.assertFalse(self.fixtures.exists())

        class EmptyBinaryOps(FakeLabOps):
            def compile_cases(self, source_dir, output):
                self.calls.append(("compile_cases", Path(source_dir), Path(output)))
                Path(output).write_bytes(b"not elf")
                Path(output).chmod(0o700)

        self._reset_fixtures()
        self._clear_lab_state()
        ops = EmptyBinaryOps(self.root)
        with self.assertRaisesRegex(saas_ops.OpsError, "ELF|regular"):
            candidate.run_candidate(ops)
        self.assertIn("cleanup", [call[0] for call in ops.calls])

    def test_static_cases_binary_validation_rejects_links_and_interpreters(self):
        binary = self.root / "cases"
        binary.write_bytes(static_elf_bytes())
        binary.chmod(0o700)
        candidate._validate_cases_binary(binary)
        dynamic = bytearray(static_elf_bytes())
        dynamic[64:68] = (3).to_bytes(4, "little")
        binary.write_bytes(bytes(dynamic))
        with self.assertRaisesRegex(saas_ops.OpsError, "interpreter"):
            candidate._validate_cases_binary(binary)
        binary.write_bytes(b"bad header")
        with self.assertRaisesRegex(saas_ops.OpsError, "ELF|regular"):
            candidate._validate_cases_binary(binary)
        binary.unlink()
        outside = Path(self.temp.name) / "outside-elf"
        outside.write_bytes(static_elf_bytes())
        binary.symlink_to(outside)
        with self.assertRaisesRegex(saas_ops.OpsError, "regular"):
            candidate._validate_cases_binary(binary)

    def test_go_build_environment_is_fixed_offline_and_targets_static_linux_amd64(self):
        ops = candidate.LabOps(root=self.root)
        env = candidate._go_build_env(ops)
        self.assertEqual(env["CGO_ENABLED"], "0")
        self.assertEqual(env["GOOS"], "linux")
        self.assertEqual(env["GOARCH"], "amd64")
        self.assertEqual(env["GOPROXY"], "off")
        self.assertEqual(env["GOSUMDB"], "off")
        self.assertEqual(env["GOTOOLCHAIN"], "local")
        self.assertEqual(env["GOFLAGS"], "-mod=readonly")
        self.assertEqual(env["GOENV"], "off")
        self.assertEqual(env["GOWORK"], "off")
        self.assertEqual(env["GOCACHE"], "/home/dev/.cache/go-build")
        self.assertEqual(env["GOMODCACHE"], "/home/dev/go/pkg/mod")
        self.assertTrue(Path(env["GOTMPDIR"]).is_relative_to(self.root / "tmp/cron-go-lab"))

    def test_compile_cases_uses_fixed_toolchain_offline_command(self):
        ops = candidate.LabOps(root=self.root)
        source = self.root / "snapshot-source"
        source.mkdir()
        for relative, content in (
            ("go.mod", "module dimacron\n\ngo 1.25.0\n"),
            ("go.sum", "synthetic\n"),
            ("cmd/cron/main.go", "package main\n"),
            ("checks/cases/main.go", "package main\n"),
            ("checks/lab/lab.go", "package lab\n"),
            ("internal/widgets/dbd.json", "{}\n"),
        ):
            path = source / relative
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(content, encoding="utf-8")
        output = self.root / "out-cases"
        with patch.object(candidate, "_validate_go_toolchain") as toolchain, \
                patch.object(candidate, "_run_bounded", return_value=(0, b"")) as runner:
            ops.compile_cases(source, output)
        toolchain.assert_called_once_with()
        argv = runner.call_args.args[0]
        self.assertEqual(argv[:3], [candidate.GO_BIN, "build", "-mod=readonly"])
        self.assertIn("-trimpath", argv)
        self.assertIn("-buildvcs=false", argv)
        self.assertIn((str(source)), [str(runner.call_args.kwargs["cwd"])])
        self.assertEqual(str(argv[-1]), "./checks/cases")
        self.assertEqual(argv[argv.index("-o") + 1], output)
        env = runner.call_args.kwargs["env"]
        self.assertEqual(env["GOPROXY"], "off")
        self.assertEqual(env["GOCACHE"], "/home/dev/.cache/go-build")
        self.assertEqual(env["GOMODCACHE"], "/home/dev/go/pkg/mod")

    def test_check_exec_captures_bounded_diagnostics_and_refuses_unowned_checks(self):
        ops = candidate.LabOps(root=self.root)
        (ops.state / RUN_ID).mkdir(parents=True, exist_ok=True)
        ops._active_run = RUN_ID
        args = ("exec", "--env", "SAAS_TARGET=cron-go-lab", "a" * 64, "sh", "/tmp/saas-check.sh")
        self.assertTrue(candidate._is_lab_check_exec(args, RUN_ID))
        with self.assertRaisesRegex(saas_ops.OpsError, "active lab run"):
            candidate._is_lab_check_exec(args, None)
        with self.assertRaisesRegex(saas_ops.OpsError, "container ID"):
            candidate._is_lab_check_exec(("exec", "--env", "SAAS_TARGET=cron-go-lab", "bad", "sh", "/tmp/saas-check.sh"), RUN_ID)
        with self.assertRaisesRegex(saas_ops.OpsError, "interpreter"):
            candidate._is_lab_check_exec(("exec", "--env", "SAAS_TARGET=cron-go-lab", "a" * 64, "python3", "/tmp/saas-check.sh"), RUN_ID)

        tail = b"ok line\n" + b"x" * 10000 + b"\nFAIL: final diagnostic\n"
        with patch.object(candidate, "_run_bounded", return_value=(1, tail)) as runner:
            with self.assertRaises(saas_ops.OpsError) as caught:
                ops._run_check_exec(args, timeout=300)
        runner.assert_called_once()
        self.assertEqual(runner.call_args.kwargs["limit"], candidate.CHECK_DIAGNOSTIC_LIMIT)
        self.assertEqual(runner.call_args.kwargs["timeout"], 300)
        message = str(caught.exception)
        self.assertIn("docker exec check failed (exit 1)", message)
        self.assertIn("FAIL: final diagnostic", message)
        self.assertLessEqual(message.count("x"), candidate.CHECK_ERROR_TAIL + 10)
        log = ops.state / RUN_ID / "check.log"
        self.assertEqual(log.read_bytes(), tail)
        self.assertEqual(log.stat().st_mode & 0o777, 0o600)
        with patch.object(candidate, "_run_bounded", return_value=(0, b"all good\n")):
            self.assertEqual(ops._run_check_exec(args, timeout=300), "")
        self.assertEqual(log.read_bytes(), b"all good\n")

    def test_bounded_buffer_and_decode_keep_only_tail(self):
        buffer = bytearray()
        candidate._retain_bounded(buffer, b"a" * 10, 4)
        self.assertEqual(bytes(buffer), b"a" * 4)
        candidate._retain_bounded(buffer, b"bc", 4)
        self.assertEqual(bytes(buffer), b"aabc")
        self.assertEqual(candidate._decode_bounded(b"old-tail", 4), "tail")
        self.assertEqual(candidate._decode_bounded(b"  spaced  \n", 20), "spaced")
        self.assertIn("\ufffd", candidate._decode_bounded(b"\xfftail", 10))

    def test_mongo_run_guard_adds_nofile_only_to_scoped_disposable_mongo(self):
        repo_id = "a" * 16
        run = "cron-go-lab-0123456789ab"
        name = "saas-ops-" + run + "-mongo"
        image = "sha256:" + "b" * 64
        canonical = [
            "run",
            "--detach",
            "--pull=never",
            "--name",
            name,
            "--label",
            saas_ops.OWNER + ".repo=" + repo_id,
            "--label",
            saas_ops.OWNER + ".run=" + run,
            "--network",
            "saas-ops-" + run + "-net",
            "--network-alias",
            "mongo",
            "--memory",
            "1g",
            "--cpus",
            "1",
            "--pids-limit",
            "256",
            "--security-opt",
            "no-new-privileges",
            image,
            "mongod",
            "--bind_ip_all",
        ]
        original = list(canonical)
        guarded = candidate._guard_mongo_run(repo_id, canonical)
        self.assertEqual(canonical, original)
        self.assertEqual(guarded.count("--ulimit"), 1)
        index = guarded.index("--ulimit")
        self.assertEqual(guarded[index + 1], candidate.MONGO_NOFILE)
        self.assertEqual(guarded[:index] + guarded[index + 2:], canonical)
        self.assertEqual(guarded[guarded.index("--memory") + 1], "1g")
        self.assertEqual(guarded[guarded.index("--cpus") + 1], "1")
        self.assertEqual(guarded[guarded.index("--pids-limit") + 1], "256")
        self.assertEqual(guarded[guarded.index("--network") + 1], "saas-ops-" + run + "-net")
        self.assertEqual(candidate._guard_mongo_run(repo_id, guarded), guarded)

        redis = [
            "run", "--detach", "--pull=never", "--name", "saas-ops-" + run + "-redis",
            "--label", saas_ops.OWNER + ".repo=" + repo_id,
            "--label", saas_ops.OWNER + ".run=" + run,
            "--network", "saas-ops-" + run + "-net", "--network-alias", "redis",
            "--memory", "1g", "--cpus", "1", "--pids-limit", "256",
            "--security-opt", "no-new-privileges", image,
            "valkey-server", "--save", "", "--appendonly", "no",
        ]
        self.assertEqual(candidate._guard_mongo_run(repo_id, redis), redis)
        live = ["run", "--name", "dima-cron", "--label", "com.docker.compose.project=dimabot",
                image, "node", "dist/workers/cron.index.js"]
        self.assertEqual(candidate._guard_mongo_run(repo_id, live), live)

        bad_cases = []
        bad_cases.append([token if token != saas_ops.OWNER + ".repo=" + repo_id else "repo=other" for token in canonical])
        bad_cases.append([token if token != name else "saas-ops-cron-0123456789ab-mongo" for token in canonical])
        bad_cases.append([token if token != "mongod" else "sh" for token in canonical])
        bad_cases.append([token for token in canonical if token != "--pull=never"])
        bad_cases.append([token if token != "saas-ops-" + run + "-net" else "host" for token in canonical])
        bad_cases.append(canonical[:-1] + ["--bind_ip_all", "--extra"])
        bad_cases.append([token if token != image else "mongo:8.2.6" for token in canonical])
        bad_cases.append(canonical[:canonical.index(image)] + ["--ulimit", "nofile=1024:1024"] + canonical[canonical.index(image):])
        bad_cases.append(canonical[:canonical.index(image)] + ["--privileged"] + canonical[canonical.index(image):])
        for bad in bad_cases:
            with self.subTest(bad=bad):
                with self.assertRaises(saas_ops.OpsError):
                    candidate._guard_mongo_run(repo_id, bad)

    def test_lab_ops_docker_applies_guard_through_canonical_helper_call(self):
        ops = candidate.LabOps(root=self.root)
        repo_id = ops.repo_id
        run = "cron-go-lab-0123456789ab"
        image = "sha256:" + "b" * 64
        canonical = (
            "run", "--detach", "--pull=never",
            "--name", "saas-ops-" + run + "-mongo",
            "--label", saas_ops.OWNER + ".repo=" + repo_id,
            "--label", saas_ops.OWNER + ".run=" + run,
            "--network", "saas-ops-" + run + "-net", "--network-alias", "mongo",
            "--memory", "1g", "--cpus", "1", "--pids-limit", "256",
            "--security-opt", "no-new-privileges", image,
            "mongod", "--bind_ip_all",
        )
        with patch.object(saas_ops.Ops, "docker", return_value="created") as base:
            self.assertEqual(ops.docker(*canonical, capture=True), "created")
        passed = base.call_args.args
        self.assertIn("--ulimit", passed)
        self.assertEqual(passed[passed.index("--ulimit") + 1], candidate.MONGO_NOFILE)
        self.assertEqual(base.call_args.kwargs, {"capture": True})
        self.assertEqual(passed.count("--pids-limit"), 1)
        self.assertEqual(passed.count("--memory"), 1)
        self.assertEqual(passed.count("--cpus"), 1)
        self.assertEqual(passed.count("--label"), 2)
        self.assertEqual(passed.count("--network"), 1)

    def test_lab_ops_verify_tracks_only_active_lab_run(self):
        ops = candidate.LabOps(root=self.root)
        self.check_file.write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
        with patch.object(saas_ops.Ops, "verify", return_value="verified") as base:
            self.assertEqual(ops.verify(RUN_ID, self.check_file), "verified")
            self.assertEqual(ops._active_run, None)
            base.assert_called_once()
            self.assertEqual(base.call_args.args[0], RUN_ID)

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

    def test_owned_files_are_utf8(self):
        for name in ("verify_candidate.py", "verify_candidate_test.py", "Dockerfile", ".dockerignore"):
            with self.subTest(name=name):
                (HERE / name).read_text(encoding="utf-8")


if __name__ == "__main__":
    unittest.main()
