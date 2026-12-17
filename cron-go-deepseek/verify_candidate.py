#!/usr/bin/env python3
"""Isolated, nondeployable validation for the native Go cron experiment candidate.

This small adapter imports the existing ops.saas_ops library and reuses its
build, verify, cleanup, lock, snapshot, image-integrity, ownership and resource
safeguards. It supports exactly one experiment-only target (cron-go-lab) with a
synthetic empty config baseline and private state under ignored tmp/cron-go-lab.
The lab target overrides PID 1 with an inert non-root placeholder so checks own
the real /app/cron supervisor lifecycle; the production image CMD stays
/app/cron. It has no production, Compose, deploy or rollback path.

The black-box cases executable is always compiled for static linux/amd64 from
the exact source snapshot used to build the candidate image, using the fixed
host toolchain and offline module resolution. A manual executable under
tmp/cron-go-lab/fixtures is never trusted. The fixture, check and test-env
digests are recorded in the run receipt. The disposable Mongo dependency gets
one scoped nofile limit while every other canonical helper flag and resource
limit stays untouched.
"""
from __future__ import annotations

import contextlib
import json
import os
from pathlib import Path
import re
import select
import shutil
import signal
import stat
import subprocess
import sys
import time
import uuid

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

GO_BIN = Path("/root/saas/tmp/cron-go-lab/go/bin/go")
GO_CACHE = Path("/home/dev/.cache/go-build")
GO_MODCACHE = Path("/home/dev/go/pkg/mod")
GO_TARGET_OS = "linux"
GO_TARGET_ARCH = "amd64"
GO_BUILD_TIMEOUT = 900
CASES_PACKAGE = "./checks/cases"

CHECK_DIAGNOSTIC_LIMIT = 64 * 1024
CHECK_ERROR_TAIL = 4 * 1024
MONGO_NOFILE = "nofile=65536:65536"

REQUIRED_SOURCE_FILES = (
    Path("go.mod"),
    Path("go.sum"),
    Path("cmd/cron/main.go"),
    Path("checks/cases/main.go"),
    Path("checks/lab/lab.go"),
    Path("internal/widgets/dbd.json"),
)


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
        for path in (root / "tmp", root / "tmp" / "cron-go-lab"):
            if path.is_symlink():
                raise saas_ops.OpsError("Lab directories must not be symlinks")
        allowed_base = root / "tmp" / "cron-go-lab"
        if state is None:
            state = root / STATE_RELATIVE
        state_path = Path(state)
        if state_path.is_symlink():
            raise saas_ops.OpsError("Lab state must not be a symlink")
        state = state_path.resolve()
        if not state.is_relative_to(allowed_base):
            raise saas_ops.OpsError("Lab state must stay under tmp/cron-go-lab")
        super().__init__(root=root, state=state)
        self._active_run = None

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

    def compile_cases(self, source_dir, output):
        """Compile static linux/amd64 cases from one exact source snapshot offline."""
        _validate_go_toolchain()
        _validate_source_snapshot(source_dir)
        env = _go_build_env(self)
        argv = [
            GO_BIN,
            "build",
            "-mod=readonly",
            "-trimpath",
            "-buildvcs=false",
            "-p",
            "2",
            "-o",
            output,
            CASES_PACKAGE,
        ]
        code, tail = _run_bounded(
            argv,
            cwd=source_dir,
            env=env,
            timeout=GO_BUILD_TIMEOUT,
            limit=CHECK_DIAGNOSTIC_LIMIT,
        )
        if code != 0:
            detail = _decode_bounded(tail, CHECK_ERROR_TAIL)
            message = f"Static cases build failed (exit {code})"
            if detail:
                message += ":\n" + detail
            raise saas_ops.OpsError(message)

    def verify(self, run_id, check, fixtures=None, test_env=None, dependencies=()):
        previous = getattr(self, "_active_run", None)
        if isinstance(run_id, str) and saas_ops.RUN_RE.fullmatch(run_id) and run_id.startswith(TARGET_NAME + "-"):
            self._active_run = run_id
        try:
            return super().verify(
                run_id,
                check,
                fixtures=fixtures,
                test_env=test_env,
                dependencies=dependencies,
            )
        finally:
            self._active_run = previous

    def docker(self, *args, **kwargs):
        guarded = _guard_mongo_run(self.repo_id, args)
        if _is_lab_check_exec(guarded, self._active_run):
            return self._run_check_exec(guarded, **kwargs)
        return super().docker(*guarded, **kwargs)

    def _run_check_exec(self, args, **kwargs):
        timeout = kwargs.pop("timeout", 300)
        if kwargs:
            raise saas_ops.OpsError("Unexpected disposable lab check docker options")
        if not isinstance(timeout, (int, float)) or isinstance(timeout, bool) or timeout <= 0:
            raise saas_ops.OpsError("Invalid disposable lab check timeout")
        argv = ["docker", "--host", "unix:///var/run/docker.sock", *args]
        echo = getattr(sys.stdout, "buffer", None)
        try:
            code, tail = _run_bounded(
                argv,
                env=saas_ops.clean_env(),
                timeout=timeout,
                limit=CHECK_DIAGNOSTIC_LIMIT,
                echo=echo,
            )
        except saas_ops.OpsError:
            raise
        log_path = None
        try:
            run_path = self.path(self._active_run)
            log_path = run_path / "check.log"
            _write_private_file(log_path, tail)
        except (saas_ops.OpsError, OSError):
            log_path = None
        if code != 0:
            detail = _decode_bounded(tail, CHECK_ERROR_TAIL)
            message = f"docker exec check failed (exit {code})"
            if log_path is not None:
                message += f"; bounded diagnostics saved in {log_path}"
            if detail:
                message += ":\n" + detail
            raise saas_ops.OpsError(message)
        return ""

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


def _lab_base(ops, create=False):
    root = ops.root
    for path in (root / "tmp", root / "tmp" / "cron-go-lab"):
        if path.is_symlink():
            raise saas_ops.OpsError(f"Lab paths must not be symlinks: {path}")
        if path.exists():
            if not path.is_dir():
                raise saas_ops.OpsError(f"Lab path must be a directory: {path}")
        elif create:
            path.mkdir(mode=0o700)
            if path.is_symlink() or not path.is_dir():
                raise saas_ops.OpsError(f"Cannot create a safe lab directory: {path}")
    return root / "tmp" / "cron-go-lab"


def _fixtures_destination(ops):
    """Validate the fixed fixture parent and any existing stale fixture safely."""
    _lab_base(ops, create=False)
    fixtures = ops.root / FIXTURES_RELATIVE
    if fixtures.is_symlink():
        raise saas_ops.OpsError("Refusing a symlinked lab fixtures path")
    if not fixtures.exists():
        return fixtures
    if not fixtures.is_dir():
        raise saas_ops.OpsError("Lab fixtures path must be a real directory")
    saas_ops.check_fixtures(fixtures)
    entries = sorted(fixtures.iterdir(), key=lambda path: path.name)
    if not entries:
        return fixtures
    if len(entries) == 1 and entries[0].name == FIXTURE_NAME:
        info = entries[0].lstat()
        if stat.S_ISREG(info.st_mode) and (info.st_mode & stat.S_IXUSR) and info.st_size > 0:
            return fixtures
    raise saas_ops.OpsError("Existing lab fixtures must be empty or hold only a plain executable cases file")


def _clear_fixtures(ops):
    fixtures = _fixtures_destination(ops)
    if not fixtures.exists():
        return
    cases = fixtures / FIXTURE_NAME
    if cases.exists() or cases.is_symlink():
        info = cases.lstat()
        if not stat.S_ISREG(info.st_mode):
            raise saas_ops.OpsError("Refusing to remove a non-regular stale lab fixture")
        cases.unlink()
    fixtures.rmdir()


def _create_staging_dir(ops):
    base = _lab_base(ops, create=True)
    staging = base / f"fixtures.staging.{os.getpid()}.{uuid.uuid4().hex[:12]}"
    staging.mkdir(mode=0o700)
    if staging.is_symlink() or not staging.is_dir():
        raise saas_ops.OpsError("Could not create a safe fixture staging directory")
    return staging


def _remove_tree(path):
    if path.is_symlink():
        path.unlink()
    elif path.is_dir():
        shutil.rmtree(path)
    elif path.exists():
        path.unlink()


def _install_fixtures(ops, staging):
    fixtures = _fixtures_destination(ops)
    if fixtures.exists():
        _clear_fixtures(ops)
    entries = sorted(staging.iterdir(), key=lambda path: path.name)
    if len(entries) != 1 or entries[0].name != FIXTURE_NAME:
        raise saas_ops.OpsError("Static fixture staging must contain only the cases binary")
    os.replace(staging, fixtures)
    fixtures.chmod(0o700)
    binary = fixtures / FIXTURE_NAME
    binary.chmod(0o700)
    info = binary.lstat()
    if stat.S_ISLNK(info.st_mode) or not stat.S_ISREG(info.st_mode) or not (info.st_mode & stat.S_IXUSR) or info.st_size <= 0:
        raise saas_ops.OpsError("Lab fixtures must contain a non-empty plain executable cases file")
    return fixtures, saas_ops.digest(binary.read_bytes())


def _read_fixed_input(root, relative, *, suffix, test_env=False):
    relative = Path(relative)
    if relative.is_absolute() or ".." in relative.parts:
        raise saas_ops.OpsError("Fixed lab input path is unsafe")
    current = root
    info = None
    for part in relative.parts:
        current = current / part
        try:
            info = current.lstat()
        except OSError as exc:
            raise saas_ops.OpsError(f"Missing required lab input: {relative}") from exc
        if stat.S_ISLNK(info.st_mode):
            raise saas_ops.OpsError(f"Unsafe symlink in fixed lab input path: {relative}")
    if not stat.S_ISREG(info.st_mode) or current.suffix != suffix:
        raise saas_ops.OpsError(f"Fixed lab input must be a plain {suffix} file: {relative}")
    data = current.read_bytes()
    try:
        text = data.decode("utf-8")
    except UnicodeDecodeError as exc:
        raise saas_ops.OpsError(f"Fixed lab input must be UTF-8: {relative}") from exc
    if test_env:
        try:
            supplied = json.loads(text)
        except ValueError as exc:
            raise saas_ops.OpsError("Test environment must be valid UTF-8 JSON") from exc
        if not isinstance(supplied, dict) or not all(
            isinstance(key, str)
            and re.fullmatch(r"[A-Z][A-Z0-9_]*", key)
            and isinstance(value, str)
            for key, value in supplied.items()
        ):
            raise saas_ops.OpsError("Test environment must be a JSON object of uppercase names and string values")
    return current, saas_ops.digest(data), data


def _validate_source_snapshot(source):
    source = Path(source)
    try:
        root_info = source.lstat()
    except OSError as exc:
        raise saas_ops.OpsError("Build source snapshot directory is missing") from exc
    if stat.S_ISLNK(root_info.st_mode) or not stat.S_ISDIR(root_info.st_mode):
        raise saas_ops.OpsError("Build source snapshot must be a real directory")
    if source.resolve() != source:
        raise saas_ops.OpsError("Build source snapshot path must not traverse symlinks")
    for base, dirs, files in os.walk(source, followlinks=False):
        base_path = Path(base)
        for name in dirs + files:
            child = base_path / name
            info = child.lstat()
            rel = child.relative_to(source)
            if stat.S_ISLNK(info.st_mode):
                raise saas_ops.OpsError(f"Unsafe symlink in source snapshot: {rel}")
            if name in dirs:
                if not stat.S_ISDIR(info.st_mode):
                    raise saas_ops.OpsError(f"Unsupported directory entry in source snapshot: {rel}")
            elif not stat.S_ISREG(info.st_mode):
                raise saas_ops.OpsError(f"Unsupported file type in source snapshot: {rel}")
    for required in REQUIRED_SOURCE_FILES:
        path = source / required
        try:
            info = path.lstat()
        except OSError as exc:
            raise saas_ops.OpsError(f"Missing required source snapshot input: {required}") from exc
        if stat.S_ISLNK(info.st_mode) or not stat.S_ISREG(info.st_mode) or info.st_size <= 0:
            raise saas_ops.OpsError(f"Required source snapshot input must be a non-empty plain file: {required}")
    return saas_ops.tree_hash(source)


def _validate_go_toolchain():
    checks = (
        ("Go toolchain", GO_BIN, False),
        ("Go build cache", GO_CACHE, True),
        ("Go module cache", GO_MODCACHE, True),
    )
    for label, path, want_dir in checks:
        try:
            info = path.lstat()
        except OSError as exc:
            raise saas_ops.OpsError(f"{label} is unavailable: {path}") from exc
        if stat.S_ISLNK(info.st_mode):
            raise saas_ops.OpsError(f"{label} must not be a symlink: {path}")
        if want_dir:
            if not stat.S_ISDIR(info.st_mode):
                raise saas_ops.OpsError(f"{label} must be a directory: {path}")
        elif not stat.S_ISREG(info.st_mode) or not os.access(path, os.X_OK):
            raise saas_ops.OpsError(f"{label} must be an executable file: {path}")


def _go_build_env(ops):
    base = _lab_base(ops, create=True)
    gotmp = base / "gotmp"
    if gotmp.is_symlink():
        raise saas_ops.OpsError("Go temporary directory must not be a symlink")
    if gotmp.exists():
        if not gotmp.is_dir():
            raise saas_ops.OpsError("Go temporary path must be a directory")
    else:
        gotmp.mkdir(mode=0o700)
    env = saas_ops.clean_env()
    env.update(
        {
            "CGO_ENABLED": "0",
            "GOOS": GO_TARGET_OS,
            "GOARCH": GO_TARGET_ARCH,
            "GOPROXY": "off",
            "GOSUMDB": "off",
            "GOTOOLCHAIN": "local",
            "GOFLAGS": "-mod=readonly",
            "GOENV": "off",
            "GOWORK": "off",
            "GOTELEMETRY": "off",
            "GOCACHE": str(GO_CACHE),
            "GOMODCACHE": str(GO_MODCACHE),
            "GOTMPDIR": str(gotmp),
            "GOMAXPROCS": "2",
        }
    )
    return env


def _validate_cases_binary(path):
    path = Path(path)
    try:
        info = path.lstat()
    except OSError as exc:
        raise saas_ops.OpsError("Static cases binary is missing") from exc
    if stat.S_ISLNK(info.st_mode) or not stat.S_ISREG(info.st_mode) or info.st_size < 120:
        raise saas_ops.OpsError("Static cases binary must be a non-empty regular file")
    with path.open("rb") as binary:
        ident = binary.read(16)
        if len(ident) != 16 or ident[:4] != b"\x7fELF":
            raise saas_ops.OpsError("Static cases binary is not an ELF file")
        if ident[4] != 2 or ident[5] != 1 or ident[6] != 1:
            raise saas_ops.OpsError("Static cases binary must be a 64-bit little-endian ELF")
        header = binary.read(48)
        if len(header) != 48:
            raise saas_ops.OpsError("Static cases binary has a truncated ELF header")
        e_type = int.from_bytes(header[0:2], "little")
        e_machine = int.from_bytes(header[2:4], "little")
        e_version = int.from_bytes(header[4:8], "little")
        if e_type not in (2, 3) or e_machine != 62 or e_version != 1:
            raise saas_ops.OpsError("Static cases binary must be a Linux amd64 executable")
        e_phoff = int.from_bytes(header[16:24], "little")
        e_phentsize = int.from_bytes(header[38:40], "little")
        e_phnum = int.from_bytes(header[40:42], "little")
        if (
            e_phentsize != 56
            or e_phnum <= 0
            or e_phoff <= 0
            or e_phoff + e_phentsize * e_phnum > info.st_size
        ):
            raise saas_ops.OpsError("Static cases binary has an invalid ELF program header table")
        binary.seek(e_phoff)
        for _ in range(e_phnum):
            entry = binary.read(56)
            if len(entry) != 56:
                raise saas_ops.OpsError("Static cases binary has a truncated ELF program header")
            if int.from_bytes(entry[0:4], "little") == 3:
                raise saas_ops.OpsError("Static cases binary must not request an ELF interpreter")


def _load_lab_receipt(ops, run_id):
    path, receipt, target = ops.load(run_id)
    _require_lab_target(target)
    if receipt.get("target") != TARGET_NAME or receipt.get("repo") != str(ops.root):
        raise saas_ops.OpsError("Unexpected lab run receipt")
    if receipt.get("status") != "built":
        raise saas_ops.OpsError("Build did not finish a built lab candidate")
    if not isinstance(receipt.get("resources"), list):
        raise saas_ops.OpsError("Lab receipt has invalid resource tracking")
    return path, receipt


def _record_receipt(ops, run_id, updates):
    path, receipt = _load_lab_receipt(ops, run_id)
    receipt.update(updates)
    ops.save(path, receipt)


def _is_lab_check_exec(args, active_run):
    if not args or args[0] != "exec":
        return False
    if len(args) != 6 or args[1] != "--env" or args[2] != "SAAS_TARGET=" + TARGET_NAME:
        return False
    if args[5] != "/tmp/saas-check.sh":
        return False
    if not active_run or not isinstance(active_run, str) or not active_run.startswith(TARGET_NAME + "-") or not saas_ops.RUN_RE.fullmatch(active_run):
        raise saas_ops.OpsError("Refusing lab check exec without an active lab run")
    if not re.fullmatch(r"[0-9a-f]{64}\Z", args[3]):
        raise saas_ops.OpsError("Refusing lab check exec without a container ID")
    if args[4] != "sh":
        raise saas_ops.OpsError("Unexpected lab check interpreter")
    return True


def _guard_mongo_run(repo_id, args):
    """Add the scoped nofile limit only to the disposable lab Mongo dependency run."""
    tokens = list(args)
    if not tokens or tokens[0] != "run":
        return tokens
    name = None
    for index in range(1, len(tokens) - 1):
        if tokens[index] == "--name":
            name = tokens[index + 1]
            break
    if not name or not name.startswith("saas-ops-") or not name.endswith("-mongo"):
        return tokens
    match = re.fullmatch(
        "saas-ops-(" + re.escape(TARGET_NAME) + r"-[0-9a-f]{12})-mongo\Z",
        name,
    )
    if not match:
        raise saas_ops.OpsError("Refusing to modify an unowned disposable Mongo run")
    run = match.group(1)
    if not saas_ops.RUN_RE.fullmatch(run):
        raise saas_ops.OpsError("Refusing to modify an invalid disposable lab Mongo run")
    flags = []
    index = 1
    while index < len(tokens):
        token = tokens[index]
        if not token.startswith("--"):
            break
        if token in {"--detach", "--pull=never"}:
            flags.append((token, None))
            index += 1
            continue
        if token in {
            "--name",
            "--label",
            "--network",
            "--network-alias",
            "--memory",
            "--cpus",
            "--pids-limit",
            "--security-opt",
            "--ulimit",
        }:
            if index + 1 >= len(tokens):
                raise saas_ops.OpsError("Incomplete disposable lab Mongo docker flag")
            flags.append((token, tokens[index + 1]))
            index += 2
            continue
        raise saas_ops.OpsError(f"Unexpected disposable lab Mongo docker flag: {token}")
    if index >= len(tokens):
        raise saas_ops.OpsError("Missing image for disposable lab Mongo")
    image = tokens[index]
    index += 1
    command = tokens[index:]

    def single(flag):
        values = [value for key, value in flags if key == flag]
        if len(values) != 1:
            raise saas_ops.OpsError(f"Disposable lab Mongo requires exactly one {flag}")
        return values[0]

    def boolean(flag):
        if sum(1 for key, _ in flags if key == flag) != 1:
            raise saas_ops.OpsError(f"Disposable lab Mongo requires exactly one {flag}")

    boolean("--detach")
    boolean("--pull=never")
    if single("--name") != name:
        raise saas_ops.OpsError("Disposable lab Mongo name mismatch")
    labels = [value for key, value in flags if key == "--label"]
    expected_labels = {
        saas_ops.OWNER + ".repo=" + repo_id,
        saas_ops.OWNER + ".run=" + run,
    }
    if len(labels) != 2 or set(labels) != expected_labels:
        raise saas_ops.OpsError("Disposable lab Mongo labels must be the exact lab ownership labels")
    if single("--network") != "saas-ops-" + run + "-net":
        raise saas_ops.OpsError("Disposable lab Mongo network must be the private lab network")
    if single("--network-alias") != "mongo":
        raise saas_ops.OpsError("Disposable lab Mongo alias must be mongo")
    if single("--memory") != "1g" or single("--cpus") != "1":
        raise saas_ops.OpsError("Disposable lab Mongo resource limits changed")
    if single("--pids-limit") != "256":
        raise saas_ops.OpsError("Disposable lab Mongo PID limit changed")
    if single("--security-opt") != "no-new-privileges":
        raise saas_ops.OpsError("Disposable lab Mongo security option changed")
    if not re.fullmatch(r"sha256:[0-9a-f]{64}\Z", image):
        raise saas_ops.OpsError("Disposable lab Mongo image must be a local image ID")
    if command != ["mongod", "--bind_ip_all"]:
        raise saas_ops.OpsError("Disposable lab Mongo command changed")
    ulimits = [value for key, value in flags if key == "--ulimit"]
    if ulimits:
        if ulimits != [MONGO_NOFILE]:
            raise saas_ops.OpsError("Disposable lab Mongo nofile limit must be exactly " + MONGO_NOFILE)
        return tokens
    image_index = index - 1
    tokens.insert(image_index, "--ulimit")
    tokens.insert(image_index + 1, MONGO_NOFILE)
    return tokens


def _retain_bounded(buffer, chunk, limit):
    buffer.extend(chunk)
    if len(buffer) > limit:
        del buffer[: len(buffer) - limit]


def _decode_bounded(data, limit):
    if limit is not None and len(data) > limit:
        data = data[-limit:]
    return data.decode("utf-8", errors="replace").strip()


def _terminate_process_group(process):
    try:
        os.killpg(process.pid, signal.SIGTERM)
    except ProcessLookupError:
        return
    except OSError:
        try:
            process.terminate()
        except OSError:
            pass
    try:
        process.wait(timeout=5)
    except subprocess.TimeoutExpired:
        try:
            os.killpg(process.pid, signal.SIGKILL)
        except (ProcessLookupError, OSError):
            try:
                process.kill()
            except OSError:
                pass
        try:
            process.wait(timeout=5)
        except subprocess.TimeoutExpired:
            pass


def _run_bounded(argv, *, cwd=None, env=None, timeout, limit=CHECK_DIAGNOSTIC_LIMIT, echo=None):
    process = None
    tail = bytearray()
    deadline = time.monotonic() + timeout
    try:
        process = subprocess.Popen(
            [str(arg) for arg in argv],
            cwd=cwd,
            env=env,
            text=False,
            stdout=subprocess.PIPE,
            stderr=subprocess.STDOUT,
            stdin=subprocess.DEVNULL,
            start_new_session=True,
        )
        fd = process.stdout.fileno()
        while True:
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                raise subprocess.TimeoutExpired(argv, timeout)
            ready, _, _ = select.select([fd], [], [], remaining)
            if not ready:
                continue
            chunk = os.read(fd, 65536)
            if not chunk:
                break
            _retain_bounded(tail, chunk, limit)
            if echo is not None:
                try:
                    echo.write(chunk)
                    echo.flush()
                except OSError:
                    pass
        remaining = max(deadline - time.monotonic(), 0.1)
        try:
            code = process.wait(timeout=remaining)
        except subprocess.TimeoutExpired as exc:
            raise subprocess.TimeoutExpired(argv, timeout) from exc
        return code, bytes(tail)
    except subprocess.TimeoutExpired as exc:
        if process is not None:
            _terminate_process_group(process)
        detail = _decode_bounded(bytes(tail), CHECK_ERROR_TAIL)
        message = f"{Path(argv[0]).name} {argv[1] if len(argv) > 1 else ''} timed out after {timeout}s"
        if detail:
            message += ":\n" + detail
        raise saas_ops.OpsError(message) from exc
    except OSError as exc:
        if process is not None and process.poll() is None:
            _terminate_process_group(process)
        raise saas_ops.OpsError(f"{Path(argv[0]).name} failed: {exc}") from exc
    finally:
        if process is not None and process.poll() is None:
            _terminate_process_group(process)


def _write_private_file(path, data):
    path = Path(path)
    if path.is_symlink():
        raise saas_ops.OpsError("Refusing to replace a symlinked private diagnostics file")
    temporary = path.parent / f".{path.name}.tmp.{os.getpid()}.{uuid.uuid4().hex}"
    fd = os.open(temporary, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    try:
        with os.fdopen(fd, "wb") as stream:
            stream.write(data)
        os.chmod(temporary, 0o600)
        os.replace(temporary, path)
    finally:
        with contextlib.suppress(OSError):
            temporary.unlink()


@contextlib.contextmanager
def _shared_checkout_lock(ops):
    """Also take the normal saas-ops checkout lock without reading live config or secrets."""
    with saas_ops.Ops(root=ops.root).lock():
        yield


def _cleanup_lab_run(ops, before, run_id):
    if run_id is None:
        run_id = _new_run_id(ops, before, required=False)
    if run_id is not None:
        ops.cleanup(run_id)


def _check_fixture_digest(fixtures, expected):
    binary = Path(fixtures) / FIXTURE_NAME
    info = binary.lstat()
    if stat.S_ISLNK(info.st_mode) or not stat.S_ISREG(info.st_mode) or not (info.st_mode & stat.S_IXUSR):
        raise saas_ops.OpsError("Lab fixture changed after static cases build")
    if saas_ops.digest(binary.read_bytes()) != expected:
        raise saas_ops.OpsError("Lab fixture digest changed after static cases build")


def run_candidate(ops):
    """Run locked build -> snapshot cases compile -> verify -> cleanup for one lab candidate."""
    if not isinstance(ops, LabOps):
        raise saas_ops.OpsError("run_candidate requires LabOps for the isolated lab target")
    check, check_digest, _ = _read_fixed_input(ops.root, CHECK_RELATIVE, suffix=".sh")
    test_env, test_env_digest, _ = _read_fixed_input(
        ops.root,
        TEST_ENV_RELATIVE,
        suffix=".json",
        test_env=True,
    )
    _fixtures_destination(ops)
    with _shared_checkout_lock(ops):
        with ops.lock():
            before = _run_ids(ops)
            run_id = None
            primary_error = None
            try:
                _clear_fixtures(ops)
                ops.build(TARGET_NAME)
                run_id = _new_run_id(ops, before)
                run_path, receipt = _load_lab_receipt(ops, run_id)
                source = run_path / "source"
                snapshot_digest = _validate_source_snapshot(source)
                if receipt.get("source_digest") != snapshot_digest:
                    raise saas_ops.OpsError("Build source snapshot digest does not match the built candidate")
                staging = _create_staging_dir(ops)
                installed_fixtures = None
                fixture_digest = None
                try:
                    staged_cases = staging / FIXTURE_NAME
                    ops.compile_cases(source, staged_cases)
                    _validate_cases_binary(staged_cases)
                    if _validate_source_snapshot(source) != snapshot_digest:
                        raise saas_ops.OpsError("Source snapshot changed during static cases build")
                    installed_fixtures, fixture_digest = _install_fixtures(ops, staging)
                finally:
                    if staging.exists() or staging.is_symlink():
                        _remove_tree(staging)
                _, current_check_digest, _ = _read_fixed_input(ops.root, CHECK_RELATIVE, suffix=".sh")
                if current_check_digest != check_digest:
                    raise saas_ops.OpsError("Check script changed during candidate build")
                _, current_env_digest, _ = _read_fixed_input(
                    ops.root,
                    TEST_ENV_RELATIVE,
                    suffix=".json",
                    test_env=True,
                )
                if current_env_digest != test_env_digest:
                    raise saas_ops.OpsError("Test environment changed during candidate build")
                if _validate_source_snapshot(source) != snapshot_digest:
                    raise saas_ops.OpsError("Source snapshot changed before candidate verification")
                _record_receipt(
                    ops,
                    run_id,
                    {
                        "fixture_digest": fixture_digest,
                        "test_env_digest": test_env_digest,
                        "check_digest": check_digest,
                    },
                )
                ops.verify(
                    run_id,
                    check,
                    fixtures=installed_fixtures,
                    test_env=test_env,
                    dependencies=DEPENDENCIES,
                )
                _, after_check_digest, _ = _read_fixed_input(ops.root, CHECK_RELATIVE, suffix=".sh")
                if after_check_digest != check_digest:
                    raise saas_ops.OpsError("Check script changed during candidate verification")
                _, after_env_digest, _ = _read_fixed_input(
                    ops.root,
                    TEST_ENV_RELATIVE,
                    suffix=".json",
                    test_env=True,
                )
                if after_env_digest != test_env_digest:
                    raise saas_ops.OpsError("Test environment changed during candidate verification")
                _check_fixture_digest(installed_fixtures, fixture_digest)
                if _validate_source_snapshot(source) != snapshot_digest:
                    raise saas_ops.OpsError("Source snapshot changed during candidate verification")
                _, final_receipt, final_target = ops.load(run_id)
                _require_lab_target(final_target)
                if (
                    final_receipt.get("fixture_digest") != fixture_digest
                    or final_receipt.get("test_env_digest") != test_env_digest
                    or final_receipt.get("check_digest") != check_digest
                ):
                    raise saas_ops.OpsError("Run receipt digests changed during candidate verification")
            except BaseException as exc:
                primary_error = exc
                raise
            finally:
                if primary_error is not None:
                    try:
                        _cleanup_lab_run(ops, before, run_id)
                    except BaseException as cleanup_exc:
                        print(
                            f"Cleanup also failed after the original error: {cleanup_exc}",
                            file=sys.stderr,
                        )
                else:
                    _cleanup_lab_run(ops, before, run_id)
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
