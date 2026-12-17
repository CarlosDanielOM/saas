#!/usr/bin/env python3
"""Offline runtime lab. From the repository root, use separate capped invocations.

python3 -B cron-go-trio/verify_candidate.py build
python3 -B cron-go-trio/verify_candidate.py fixture RUN --go /absolute/path/to/go
python3 -B cron-go-trio/verify_candidate.py verify RUN
python3 -B cron-go-trio/verify_candidate.py cleanup RUN
"""
import argparse
import importlib.util
import json
import os
from pathlib import Path
import shutil
import signal
import stat
import struct
import sys
import tempfile

PROJECT = Path(__file__).resolve().parent
ROOT = PROJECT.parent
LAB = ROOT / "tmp/cron-trio-lab"
NAME = "cron-trio-lab"

# Give the helper a private module namespace. The real target table, state and
# checkout remain untouched. Only the canonical per-checkout lock is shared.
sys.dont_write_bytecode = True
spec = importlib.util.spec_from_file_location("trio_saas_ops", ROOT / "ops/saas_ops.py")
ops = importlib.util.module_from_spec(spec)
sys.modules[spec.name] = ops
spec.loader.exec_module(ops)
require = ops.require
TARGET = ops.Target("cron-go-trio", NAME, NAME, compose="", dockerfile="Dockerfile",
                    command=("python3", "-c", "import time; time.sleep(420)"),
                    runtime="python3", test_memory="3g")
ops.TARGETS = {NAME: TARGET}
# Suppress the ordinary release instructions printed by build and verify.
ops.print = lambda message, **kwargs: print(message.partition(" Next:")[0], **kwargs)

ENV = {
    "MONGO_URI": "mongodb://mongo:27017/cron_trio_lab",
    "DRAGONFLY_HOST": "redis", "DRAGONFLY_PORT": "6379",
    "QDRANT_HOST": "127.0.0.1", "QDRANT_PORT": "6333", "QDRANT_API_KEY": "trio-loopback",
    "EVENTSUB_RECONCILIATION_RUN_ON_START": "false",
    "OBSERVABILITY_DISABLED": "true",
    "CRON_WORKER_RESTART_DELAY_MS": "1000", "GOMAXPROCS": "1",
    "PATH": "/usr/local/bin:/usr/bin:/bin", "HOME": "/home/cron", "TZ": "UTC",
}


def require_static(file):
    """Check the Linux/amd64 Go executable without running it on the host."""
    with file.open("rb") as stream:
        header = stream.read(64)
        require(len(header) == 64 and header.startswith(b"\x7fELF\x02\x01\x01")
                and struct.unpack_from("<HH", header, 16) == (2, 62), "Expected an amd64 ELF executable")
        offset, = struct.unpack_from("<Q", header, 32)
        size, count = struct.unpack_from("<HH", header, 54)
        require(offset >= 64 and size == 56 and 0 < count <= 128, "Invalid program headers")
        stream.seek(offset)
        executable = False
        for _ in range(count):
            entry = stream.read(size)
            require(len(entry) == size, "Truncated program headers")
            kind, flags = struct.unpack_from("<II", entry)
            require(kind not in (2, 3), "Build cases statically with CGO_ENABLED=0")
            executable |= kind == 1 and bool(flags & 1)
        require(executable, "Missing executable segment")


def stage_cases(source, destination):
    require(source.resolve() == source and source.is_dir() and
            list(source.iterdir()) == [source / "cases"], "Expected only fixtures/cases")
    file = source / "cases"
    info = file.lstat()
    require(stat.S_ISREG(info.st_mode) and info.st_nlink == 1 and
            info.st_mode & stat.S_IXUSR and not info.st_mode & 0o6000,
            "Expected one plain executable, without links or privileged bits")
    # Only the checked private copy can reach the helper's fixture archive.
    destination.mkdir(mode=0o755)
    copy = destination / "cases"
    shutil.copyfile(file, copy, follow_symlinks=False)
    require(not copy.is_symlink(), "Refusing a linked fixture")
    require_static(copy)
    copy.chmod(0o755)
    destination.chmod(0o755)
    return ops.digest(copy.read_bytes())


class LabOps(ops.Ops):
    _verify_run = None

    def docker(self, *args, **kwargs):
        # The helper issues "run" only for disposable dependencies. WiredTiger
        # exhausts the default 1024 descriptors during the database cases.
        if args[:1] == ("run",):
            run = self._verify_run
            require(run is not None, "Dependency outside lab verification")
            prefix = f"saas-ops-{run}-"
            require(args.count("--network-alias") == 1 and args[-1] != "--network-alias",
                    "Expected one lab dependency alias")
            dependency = args[args.index("--network-alias") + 1]
            require(dependency in ("mongo", "redis"), "Unexpected lab dependency")
            scope = ("--name", prefix + dependency, *self.labels(run),
                     "--network", prefix + "net", "--network-alias", dependency)
            command = ops.DEPENDENCIES[dependency][1]
            require(args[1:3] == ("--detach", "--pull=never") and args[3:3 + len(scope)] == scope
                    and args[-len(command):] == command, "Unexpected lab dependency scope or command")
            if dependency == "mongo":
                require(not any(a.startswith("--ulimit") for a in args), "Unexpected MongoDB ulimit")
                args = (args[0], "--ulimit", "nofile=65536:65536", *args[1:])
        return super().docker(*args, **kwargs)

    def baseline(self, target):
        require(target == TARGET, "Only the lab target is permitted")
        return {"Id": None, "Image": None}, {}, "", ops.digest(b"{}")

    def compose(self, *args, **kwargs):
        raise ops.OpsError("No Compose project in the lab")

    def production_root(self):
        raise ops.OpsError("No release operations in the lab")

    def load(self, run_id):
        require(run_id.startswith(NAME + "-") and len(run_id) == len(NAME) + 13, "Expected lab run ID")
        require(not (self.path(run_id) / "receipt.json").is_symlink(), "Linked receipt")
        path, receipt, target = super().load(run_id)
        require(target == TARGET and receipt["baseline_container"] is None and receipt["baseline_image"] is None,
                "Unexpected baseline")
        require("tag" not in receipt or receipt["tag"] == f"saas-ops/{NAME}:{run_id}", "Unexpected tag")
        return path, receipt, target

    def fresh_source(self, path, receipt):
        source = path / "source"
        require(ops.tree_hash(source) == receipt["source_digest"], "Saved source changed; rebuild the image")
        with tempfile.TemporaryDirectory(dir=path) as staging:
            current = Path(staging) / "current"
            self.snapshot(TARGET, current)
            require(ops.tree_hash(current) == receipt["source_digest"], "Project changed; rebuild the image")
        return source

    def fixture(self, run_id, go):
        path, receipt, _ = self.load(run_id)
        require(receipt["status"] in {"built", "verify-failed", "verified"} and not receipt["resources"],
                "Expected a built, idle lab run")
        require(go.is_absolute() and go.name == "go", "Supply the absolute Go 1.25 tool path")
        source = self.fresh_source(path, receipt)
        fixtures = path / "fixtures"
        require(not fixtures.is_symlink(), "Refusing linked fixtures")
        fixtures.mkdir(exist_ok=True)
        with tempfile.TemporaryDirectory(dir=path) as staging:
            binary = Path(staging) / "cases"
            env = {k: os.environ[k] for k in ("GOCACHE", "GOMODCACHE", "GOPATH") if k in os.environ}
            env.update(PATH=ENV["PATH"], HOME=staging, TMPDIR=staging, TZ="UTC", GOENV="off",
                       CGO_ENABLED="0", GOOS="linux", GOARCH="amd64", GOMAXPROCS="1",
                       GOPROXY="off", GOSUMDB="off", GOTOOLCHAIN="local", GOWORK="off")
            ops.run([go, "build", "-mod=readonly", "-trimpath", "-buildvcs=false",
                     "-o", binary, "./checks/cases"], cwd=source, env=env)
            require_static(binary)
            self.fresh_source(path, receipt)
            receipt["fixture_digest"] = ops.digest(binary.read_bytes())
            receipt["status"] = "built"
            receipt.pop("check", None)
            receipt.pop("check_digest", None)
            os.replace(binary, fixtures / "cases")
            self.save(path, receipt)
        print(f"Built cases for {run_id} from {receipt['source_digest']}")

    def verify_container(self, path, receipt, *args):
        self._verify_run = receipt["run"]
        try:
            super().verify_container(path, receipt, *args)
        finally:
            self._verify_run = None
        # Fail inside the helper's transaction if another edit landed during smoke/cases.
        self.fresh_source(path, receipt)

    def check_candidate(self, run_id):
        path, receipt, _ = self.load(run_id)
        require(not receipt["resources"], "Clean up interrupted test resources first")
        checks = self.fresh_source(path, receipt) / "checks"
        check, env = checks / "verify.sh", checks / "test-env.json"
        require(check.resolve() == check and env.resolve() == env and json.loads(env.read_text()) == ENV,
                "Use the checked-in lab check and isolated settings")
        with tempfile.TemporaryDirectory(dir=path) as staging:
            fixtures = Path(staging) / "fixtures"
            require(receipt.get("fixture_digest"), "Build this run's fixture first")
            digest = stage_cases(path / "fixtures", fixtures)
            require(digest == receipt["fixture_digest"], "Stale or replaced fixture; rebuild cases")
            settings = Path(staging) / "test-env.json"
            ops.atomic_json(settings, ENV)
            self.verify(run_id, check, fixtures=fixtures, test_env=settings, dependencies=("mongo", "redis"))


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    actions = parser.add_subparsers(dest="action", required=True)
    actions.add_parser("build")
    fixture = actions.add_parser("fixture")
    fixture.add_argument("run")
    fixture.add_argument("--go", required=True, type=Path)
    for action in ("verify", "cleanup"):
        actions.add_parser(action).add_argument("run")
    args = parser.parse_args(argv)
    with ops.Ops(root=ROOT).lock():
        state = LAB / "ops-state"
        require(state.resolve() == state, "Refusing linked lab state")
        lab = LabOps(root=ROOT, state=state)
        lab.initialize()
        if args.action == "build":
            lab.build(NAME)
        elif args.action == "fixture":
            lab.fixture(args.run, args.go)
        elif args.action == "verify":
            lab.check_candidate(args.run)
        else:
            lab.cleanup(args.run)


if __name__ == "__main__":
    os.umask(0o077)
    signal.signal(signal.SIGTERM, signal.default_int_handler)
    try:
        main()
    except KeyboardInterrupt:
        sys.exit("Interrupted. Use this script's cleanup RUN for remaining lab resources.")
    except (ops.OpsError, ValueError, KeyError, OSError) as exc:
        sys.exit(f"Stopped: {exc}")
