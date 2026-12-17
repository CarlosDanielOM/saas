#!/usr/bin/env python3
"""Isolated, nondeployable validation for the native Go cron experiment candidate.

This small adapter imports the existing ops.saas_ops library and reuses its
build, verify, cleanup, lock, snapshot, image-integrity, ownership and resource
safeguards. It supports exactly one experiment-only target (cron-go-lab) with a
synthetic empty config baseline and private state under ignored tmp/cron-go-lab.
The lab target overrides PID 1 with an inert non-root placeholder so checks own
the real /app/cron supervisor lifecycle; the production image CMD stays
/app/cron. It has no production, Compose, deploy or rollback path.
"""
from __future__ import annotations

import contextlib
import os
from pathlib import Path
import signal
import stat
import sys

REPO_ROOT = Path(__file__).resolve().parents[1]
if str(REPO_ROOT) not in sys.path:
    sys.path.insert(0, str(REPO_ROOT))

from ops import saas_ops


TARGET_NAME = "cron-go-lab"
PROJECT = "cron-go-deepseek"
DOCKERFILE = "Dockerfile"
STATE_RELATIVE = Path("tmp/cron-go-lab/ops-state")
FIXTURES_RELATIVE = Path("tmp/cron-go-lab/fixtures")
FIXTURE_NAME = "cases"
CHECK_RELATIVE = Path("cron-go-deepseek/checks/verify.sh")
TEST_ENV_RELATIVE = Path("cron-go-deepseek/checks/test-env.json")
DEPENDENCIES = ("mongo", "redis")

LAB_PLACEHOLDER_COMMAND = ("sleep", "86400")

LAB_TARGET = saas_ops.Target(
    project=PROJECT,
    service=TARGET_NAME,
    container=TARGET_NAME,
    dockerfile=DOCKERFILE,
    # Lab-only inert non-root PID 1. The production image default CMD stays
    # /app/cron; checks/verify.sh starts and owns the supervisor itself so
    # destructive fixtures never run concurrently with its workers.
    command=LAB_PLACEHOLDER_COMMAND,
    test_memory="3g",
)


def _require_lab_target(target):
    if not isinstance(target, saas_ops.Target) or target != LAB_TARGET:
        raise saas_ops.OpsError("Only the isolated experiment target cron-go-lab is supported")


def _require_lab_name(name):
    if name != TARGET_NAME:
        raise saas_ops.OpsError("Only the isolated experiment target cron-go-lab is supported")


@contextlib.contextmanager
def _registered_lab_target():
    previous = saas_ops.TARGETS.get(TARGET_NAME)
    if previous is not None and previous != LAB_TARGET:
        raise saas_ops.OpsError("A different target is already registered as cron-go-lab")
    saas_ops.TARGETS[TARGET_NAME] = LAB_TARGET
    try:
        yield
    finally:
        if previous is None:
            saas_ops.TARGETS.pop(TARGET_NAME, None)
        else:
            saas_ops.TARGETS[TARGET_NAME] = previous


class LabOps(saas_ops.Ops):
    """Ops restricted to isolated build, verify and cleanup for cron-go-lab."""

    def __init__(self, root=REPO_ROOT, state=None):
        root = Path(root).resolve()
        allowed_base = root / "tmp" / "cron-go-lab"
        if state is None:
            state = root / STATE_RELATIVE
        state = Path(state).resolve()
        if not state.is_relative_to(allowed_base):
            raise saas_ops.OpsError("Lab state must stay under tmp/cron-go-lab")
        super().__init__(root=root, state=state)

    def baseline(self, target):
        _require_lab_target(target)
        return {"Id": None, "Image": None}, {}, "", ""

    def build(self, name, source_dir=None):
        _require_lab_name(name)
        with _registered_lab_target():
            return super().build(name, source_dir)

    def load(self, run_id):
        with _registered_lab_target():
            path, receipt, target = super().load(run_id)
        _require_lab_target(target)
        if receipt.get("target") != TARGET_NAME:
            raise saas_ops.OpsError("Only the isolated experiment target cron-go-lab is supported")
        return path, receipt, target

    def _disabled(self, *args, **kwargs):
        raise saas_ops.OpsError("Production, Compose, deploy and rollback operations are disabled for cron-go-lab")

    compose = live = config = target_container = unchanged = production_root = live_output = _disabled
    deploy = rollback = restore = preview = prune = _disabled
    config_begin = config_plan = config_apply = config_rollback = _disabled
    config_run = config_live = saved_restore_point = _disabled
    install_growth = remove_growth_install = _disabled
    release_config = replace_container = publish = verify_served = prune_assets = _disabled
    run_check = _disabled


def _run_ids(ops):
    state = ops.state
    if not state.is_dir():
        return set()
    return {
        path.name
        for path in state.iterdir()
        if path.is_dir()
        and not path.is_symlink()
        and path.name.startswith(TARGET_NAME + "-")
        and saas_ops.RUN_RE.fullmatch(path.name)
    }


def _new_run_id(ops, before, required=True):
    created = sorted(_run_ids(ops) - before)
    if len(created) == 1:
        return created[0]
    if not created and not required:
        return None
    raise saas_ops.OpsError(f"Expected exactly one new {TARGET_NAME} run directory")


def _fixtures_path(ops):
    """Validate and return the fixed fixture folder holding only the cases binary."""
    fixtures = ops.root / FIXTURES_RELATIVE
    if fixtures.is_symlink() or not fixtures.is_dir() or fixtures.resolve() != fixtures:
        raise saas_ops.OpsError("Lab fixtures must be a real directory at tmp/cron-go-lab/fixtures")
    saas_ops.check_fixtures(fixtures)
    entries = list(fixtures.iterdir())
    if len(entries) != 1 or entries[0].name != FIXTURE_NAME:
        raise saas_ops.OpsError("Lab fixtures must contain only the plain executable cases fixture")
    binary = entries[0]
    info = binary.lstat()
    if not stat.S_ISREG(info.st_mode) or not (info.st_mode & stat.S_IXUSR) or info.st_size <= 0:
        raise saas_ops.OpsError("Lab fixtures must contain a non-empty plain executable cases file")
    return fixtures


@contextlib.contextmanager
def _shared_checkout_lock(ops):
    """Also take the normal saas-ops checkout lock without reading live config or secrets."""
    with saas_ops.Ops(root=ops.root).lock():
        yield


def run_candidate(ops):
    """Run locked build -> verify -> cleanup for exactly one lab candidate."""
    if not isinstance(ops, LabOps):
        raise saas_ops.OpsError("run_candidate requires LabOps for the isolated lab target")
    fixtures = _fixtures_path(ops)
    check = ops.root / CHECK_RELATIVE
    test_env = ops.root / TEST_ENV_RELATIVE
    with _shared_checkout_lock(ops):
        with ops.lock():
            before = _run_ids(ops)
            run_id = None
            try:
                ops.build(TARGET_NAME)
                run_id = _new_run_id(ops, before)
                ops.verify(run_id, check, fixtures=fixtures, test_env=test_env, dependencies=DEPENDENCIES)
            finally:
                if run_id is None:
                    run_id = _new_run_id(ops, before, required=False)
                if run_id is not None:
                    ops.cleanup(run_id)
    return run_id


def main(argv=None):
    args = list(sys.argv[1:] if argv is None else argv)
    if args:
        raise saas_ops.OpsError("verify_candidate.py takes no arguments and always validates cron-go-lab")
    run_candidate(LabOps())
    return 0


if __name__ == "__main__":
    os.umask(0o077)

    def interrupted(signum, frame):
        raise KeyboardInterrupt

    signal.signal(signal.SIGTERM, interrupted)
    try:
        sys.exit(main())
    except (saas_ops.OpsError, ValueError, KeyError, OSError) as exc:
        print(f"Stopped: {exc}", file=sys.stderr)
        sys.exit(1)
    except KeyboardInterrupt:
        print("Interrupted; inspect any retained lab receipt under tmp/cron-go-lab.", file=sys.stderr)
        sys.exit(130)
