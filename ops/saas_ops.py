#!/usr/bin/env python3
"""Bounded production delivery commands. Python standard library only."""
from __future__ import annotations

import argparse
import contextlib
import dataclasses
import fcntl
import hashlib
import http.server
import json
import os
from pathlib import Path
import re
import shutil
import signal
import subprocess
import sys
import tarfile
import tempfile
import threading
import time
import uuid


ROOT = Path(__file__).resolve().parents[1]
OWNER = "io.domdimabot.saas-ops"
RUN_RE = re.compile(r"[a-z][a-z0-9-]*-[0-9a-f]{12}\Z")
IMAGE_RE = re.compile(r"sha256:[0-9a-f]{64}\Z")
EXCLUDED = {"node_modules", "dist", "target", ".git", ".angular", ".astro", "data", "coverage"}
# Only the current release can ever be rolled back, and a site release stores a full copy of the
# live folder. Keep those copies for the newest releases of each target; older runs keep their receipt.
RETAINED_RELEASES = 10
STALE_CANDIDATE_SECONDS = 7 * 24 * 3600
RETAINED_DIRECTORIES = ("previous-bundle", "bundle", "source", "fixtures", "rust-source", "rust-work", "rust-artifacts")
# Content-hashed build files at the top of a served folder (Angular's `chunk-ABCD1234.js`). Publishing keeps
# old ones for open tabs; files no release in the retention window uses are removed. Nothing else is pruned.
HASHED_ASSET = re.compile(r"[a-z][a-z0-9-]*-[A-Z0-9]{8}\.(?:js|css)(?:\.map)?")


class OpsError(Exception):
    pass


@dataclasses.dataclass(frozen=True)
class Target:
    project: str
    service: str
    container: str
    compose: str = "docker-compose.yaml"
    context: str = ""
    dockerfile: str = "dockerfile"
    command: tuple[str, ...] = ()
    port: int = 0
    health: str = "/"
    runtime: str = "node"
    output: str = ""
    test_memory: str = "3g"
    source_project: str = ""  # Separate image context when Compose ownership stays with another project.


TARGETS = {
    "analytics": Target("dima-analytics", "analytics", "dima-analytics", command=("node", "src/index.mjs"), port=3210, health="/health"),
    "api": Target("dimabot", "api-server", "dima-server", command=("node", "dist/server/index.js"), port=3000, health="/config/site/analytics"),
    "bot": Target("dimabot", "chat-bot", "dima-bot", command=("node", "dist/bot/index.js")),
    "cron": Target("dimabot", "dima-cron", "dima-cron", source_project="cron-go-trio", dockerfile="Dockerfile",
                   command=("python3", "-c", "import time; time.sleep(420)"), runtime="python3"),
    "embeddings": Target("dimabot", "lfm2.5-embeddings", "lfm2.5-embeddings", dockerfile="dockerfile.lfm2-embeddings", port=8080, health="/health", runtime="python3"),
    "dimafx-server": Target("dimafx", "dimafx-server", "dimafx-server", compose="docker-compose.yml", context="server", dockerfile="Dockerfile", port=8080, health="/health", runtime="wget"),
    "dimadb": Target("dimadb", "dimadb", "dimadb", port=80, health="/api/health"),
    "growth": Target("dima-growth", "growth", "dima-growth", port=3212, health="/health", runtime="curl"),
    "hoststats": Target("dima-hoststats", "hoststats", "dima-hoststats", command=("node", "src/index.mjs"), port=3211, health="/health"),
    "site": Target("dimasite", "dimabot-site", "dimabot-site", output="dist/dimasite/browser"),
    "admin": Target("admin", "dima-admin", "dima-admin", output="dist/admin/browser"),
    "docs": Target("dimadocs", "dimadocs", "dimadocs", compose="docker-compose.yml", output="dist"),
}
# Targets that compile the overlay files dimabot shares with dimasite (generated copies, see the script).
SHARED_FILE_TARGETS = {"api", "bot", "cron", "site"}
SHARED_FILE_CHECK = "scripts/sync-overlay-widget-contract.mjs"
# Production's cache server is Valkey 9.2.0 (since 2026-11; Dragonfly before). The test copy is pinned by the
# multi-platform index digest and never pulled by this tool; pull it once on the host:
#   docker pull valkey/valkey:9.2.0@sha256:1c2b25b09f354c66fe994733acdf12fcfd4bdf6f3bd92b88a93a70378d884056
VALKEY_IMAGE = "valkey/valkey:9.2.0@sha256:1c2b25b09f354c66fe994733acdf12fcfd4bdf6f3bd92b88a93a70378d884056"
DEPENDENCIES = {
    "postgres": ("pgvector/pgvector:0.8.1-pg17", ("sh", "-c", "export POSTGRES_HOST_AUTH_METHOD=trust POSTGRES_DB=observability_test; exec docker-entrypoint.sh postgres")),
    "mongo": ("mongo:8.2.6", ("mongod", "--bind_ip_all")),
    # Same eviction policy as production (only keys with a TTL can be evicted), no persistence, below the 1 GB cap.
    "redis": (VALKEY_IMAGE, ("valkey-server", "--save", "", "--appendonly", "no", "--maxmemory", "768mb", "--maxmemory-policy", "volatile-lru")),
}
# Fields of a resolved Compose service whose values never hold credentials; config-plan shows their old and new
# values. Every other field, and every environment value, is reported by name only.
SHOWN_CONFIG_FIELDS = {"cap_add", "cap_drop", "cpus", "init", "mem_limit", "mem_reservation",
                       "memswap_limit", "network_mode", "pids_limit", "read_only", "restart", "security_opt", "shm_size",
                       "stop_grace_period", "ulimits", "user", "working_dir"}
# Fields a configuration change never applies: the running image stays, nothing is built or pulled.
IGNORED_CONFIG_FIELDS = {"build", "image", "pull_policy"}
CHECK_INTERPRETERS = {".py": ("python3", "-"), ".mjs": ("node", "--input-type=module", "-"), ".sh": ("sh", "-s")}


def config_changes(before, after):
    """Redacted differences between two resolved Compose service definitions."""
    changes = []
    old_env, new_env = before.get("environment") or {}, after.get("environment") or {}
    for key in sorted(set(old_env) | set(new_env)):
        if key not in old_env:
            changes.append(f"environment.{key}: added")
        elif key not in new_env:
            changes.append(f"environment.{key}: removed")
        elif old_env[key] != new_env[key]:
            changes.append(f"environment.{key}: changed")
    for field in sorted((set(before) | set(after)) - {"environment"}):
        old, new = before.get(field), after.get(field)
        if old == new:
            continue
        if field in IGNORED_CONFIG_FIELDS:
            changes.append(f"{field}: changed (not applied: the running image is kept)")
        elif field == "networks":
            changes.append(f"networks: {sorted(old or {})} -> {sorted(new or {})}")
        elif field in SHOWN_CONFIG_FIELDS:
            changes.append(f"{field}: {json.dumps(old, sort_keys=True)} -> {json.dumps(new, sort_keys=True)}")
        else:
            changes.append(f"{field}: changed (value not shown)")
    return changes


def require(condition, message):
    if not condition:
        raise OpsError(message)


def digest(data):
    return hashlib.sha256(data).hexdigest()


def clean_env():
    # Never inherit DOCKER_HOST, COMPOSE_FILE, npm overrides, or app credentials.
    return {k: v for k, v in os.environ.items() if k in {"PATH", "HOME", "LANG", "TERM"}}


def run(argv, *, cwd=None, capture=False, timeout=1800, env=None, combine_stderr=False, stdin_text=None, stdin_file=None):
    """`stdin_file` is an open binary file passed to the command as its standard input."""
    require(stdin_text is None or stdin_file is None, "Give a command either stdin_text or stdin_file")
    process = None
    try:
        process = subprocess.Popen([str(a) for a in argv], cwd=cwd, env=env or clean_env(),
                                   text=True, stdout=subprocess.PIPE if capture else None,
                                   stderr=subprocess.STDOUT if combine_stderr else (subprocess.PIPE if capture else None),
                                   stdin=subprocess.PIPE if stdin_text is not None else stdin_file,
                                   start_new_session=True)
        stdout, _ = process.communicate(input=stdin_text, timeout=timeout)
    except (OSError, subprocess.TimeoutExpired) as exc:
        raise OpsError(f"{argv[0]} failed: {exc}") from exc
    finally:
        if process and process.poll() is None:
            try:
                os.killpg(process.pid, signal.SIGTERM)
                process.wait(timeout=5)
            except ProcessLookupError:
                pass
            except subprocess.TimeoutExpired:
                os.killpg(process.pid, signal.SIGKILL)
                process.wait()
    if process.returncode:
        # Captured Compose output may contain secrets; never dump it on errors.
        raise OpsError(f"{argv[0]} {argv[1] if len(argv) > 1 else ''} failed (exit {process.returncode})")
    return stdout or ""


def atomic_json(path, value):
    tmp = path.with_suffix(".tmp")
    tmp.write_text(json.dumps(value, indent=2) + "\n")
    tmp.chmod(0o600)
    os.replace(tmp, path)


def files_under(path):
    """Do not follow symlinks, including a symlinked directory root."""
    require(path.is_dir() and not path.is_symlink(), f"Expected real directory: {path}")
    result = []
    for base, dirs, files in os.walk(path, followlinks=False):
        for name in dirs + files:
            child = Path(base) / name
            require(not child.is_symlink(), f"Symlinks are not supported: {child}")
        result.extend(Path(base) / name for name in sorted(files))
    return sorted(result)


def check_fixtures(source):
    """A fixture folder holds only plain files and folders: no symlinks, sockets, FIFOs or devices."""
    for file in files_under(source):
        require(file.is_file(), f"Fixtures must be plain files and folders: {file}")


def fixture_archive(source, stream):
    """Write the fixture folder to `stream` as a tar of `saas-fixtures/...` with every entry owned by 0:0.

    A plain `docker cp DIR` keeps the host owner (uid 1000 when agents run as `dev`), and a candidate's root
    has no CAP_DAC_OVERRIDE, so checks got EACCES writing there. Sent with `docker cp --archive`, Docker keeps
    0:0 for an image without USER and chowns every entry to the image's USER (looked up in the container's
    own /etc/passwd) when one is set, so the folder belongs to whoever the candidate runs as."""
    check_fixtures(source)  # tarfile silently skips sockets, so they are refused before archiving

    def entry(info):
        # Checked again as each entry is archived: a symlink must never reach the container.
        require(info.isdir() or info.isreg() or info.islnk(), f"Fixtures must be plain files and folders: {info.name}")
        info.uid = info.gid = 0
        info.uname = info.gname = ""
        # Entries are now root-owned: never carry setuid/setgid bits. The owner may always read and change them.
        info.mode = (info.mode & 0o777) | (0o700 if info.isdir() else 0o600)
        return info
    with tarfile.open(fileobj=stream, mode="w") as tar:
        tar.add(source, arcname="saas-fixtures", filter=entry)


def tree_hash(path):
    hasher = hashlib.sha256()
    for file in files_under(path):
        hasher.update(str(file.relative_to(path)).encode() + b"\0")
        hasher.update(str(file.stat().st_mode & 0o777).encode() + b"\0")
        hasher.update(file.read_bytes())
    return hasher.hexdigest()


class Ops:
    def __init__(self, root=ROOT, state=None):
        self.root = root.resolve()
        self.repo_id = digest(str(self.root).encode())[:16]
        self.state = state or Path.home() / ".local/state/saas-ops" / self.repo_id

    def initialize(self):
        self.state.mkdir(parents=True, exist_ok=True, mode=0o700)
        require(not self.state.is_symlink(), "State directory must not be a symlink")
        self.state.chmod(0o700)

    @contextlib.contextmanager
    def lock(self):
        self.initialize()
        with (self.state / "operation.lock").open("a") as lock:
            try:
                fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
            except BlockingIOError as exc:
                raise OpsError("Another build/verify/deploy/cleanup is running for this checkout") from exc
            yield

    def docker(self, *args, **kwargs):
        return run(["docker", "--host", "unix:///var/run/docker.sock", *args], **kwargs)

    def inspect(self, kind, name, missing=False):
        try:
            return json.loads(self.docker(kind, "inspect", name, capture=True, timeout=30))[0]
        except OpsError:
            if missing:
                # Distinguish a missing object from an unavailable daemon.
                self.docker("info", "--format", "{{.ServerVersion}}", capture=True, timeout=30)
                return None
            raise

    def compose(self, target, *args, config=None, **kwargs):
        project = self.root / target.project
        return self.docker("compose", "--project-directory", project, "--project-name", target.project,
                           "--file", config or project / target.compose, *args, **kwargs)

    def owned_target(self, obj, target):
        labels = obj["Config"].get("Labels") or {}
        require(obj["Name"] == "/" + target.container, "Production container name mismatch")
        require(labels.get("com.docker.compose.project") == target.project and
                labels.get("com.docker.compose.service") == target.service and
                labels.get("com.docker.compose.project.working_dir") == str(self.root / target.project),
                "Container Compose ownership does not match this checkout/target")
        return obj

    def live(self, target):
        obj = self.owned_target(self.inspect("container", target.container), target)
        require(obj["State"]["Running"], "Production target is not running; use a separate recovery procedure")
        return obj

    def target_container(self, target):
        """The target's container in any state, or None when it is missing; same ownership checks as live()."""
        obj = self.inspect("container", target.container, missing=True)
        return self.owned_target(obj, target) if obj else None

    def config(self, target):
        raw = self.compose(target, "config", "--format", "json", capture=True)
        config = json.loads(raw)
        value = self.compose(target, "config", "--hash", target.service, capture=True).split()
        require(len(value) == 2 and value[0] == target.service, "Cannot determine Compose config hash")
        return config, value[1], digest(raw.encode())

    @staticmethod
    def live_config_hash(live):
        labels = live["Config"].get("Labels") or {}
        return labels.get(OWNER + ".config-hash", labels.get("com.docker.compose.config-hash"))

    def baseline(self, target):
        if target == TARGETS["growth"] and self.target_container(target) is None:
            # The first verified growth release has no previous container or rollback image.
            return {"Id": None, "Image": None}, *self.config(target)
        live = self.live(target)
        config, config_hash, full_hash = self.config(target)
        require(self.live_config_hash(live) == config_hash,
                "Compose/environment configuration differs from production. Code/asset releases never change it; "
                "apply a reviewed configuration change with config-begin, config-plan and config-apply (ops/README.md).")
        return live, config, config_hash, full_hash

    def path(self, run_id):
        require(bool(RUN_RE.fullmatch(run_id)), "Invalid run ID; use the exact ID printed by build")
        path = self.state / run_id
        require(path.is_dir() and not path.is_symlink(), "Unknown run ID")
        return path

    def load(self, run_id):
        path = self.path(run_id)
        receipt = json.loads((path / "receipt.json").read_text())
        require(receipt.get("run") == run_id and receipt.get("repo") == str(self.root), "Run ownership mismatch")
        require(receipt.get("target") in TARGETS, "Unknown target in receipt")
        return path, receipt, TARGETS[receipt["target"]]

    def save(self, path, receipt):
        atomic_json(path / "receipt.json", receipt)

    @staticmethod
    def intact(receipt):
        require(not receipt.get("pruned"), "This run is older than the retention window and its stored files were removed; build a new run")

    def runs(self, name):
        """(release time, path, receipt) of every run of one target that belongs to this checkout."""
        runs = []
        for path in self.state.glob(name + "-*"):
            if path.is_symlink() or not path.is_dir() or not RUN_RE.fullmatch(path.name):
                continue
            try:
                receipt = json.loads((path / "receipt.json").read_text())
            except (OSError, ValueError):
                continue
            if receipt.get("run") != path.name or receipt.get("repo") != str(self.root) or receipt.get("target") != name:
                continue
            backup = path / "previous-bundle"
            # Releases made before deploys were timestamped are dated by their rollback copy, made at deploy
            # time; trimming records that date first, because the copy goes and the receipt is rewritten.
            when = (receipt.get("deployed_at") or receipt.get("released_at") or receipt.get("applied_at")
                    or (backup if backup.is_dir() else path / "receipt.json").stat().st_mtime)
            runs.append((when, path, receipt))
        return runs

    def releases(self, name, runs=None):
        """Released runs of one target, newest first. Trimmed runs are outside the window, so they always come last."""
        return sorted((run for run in (self.runs(name) if runs is None else runs) if run[2].get("status") in {"deployed", "rolled-back"}),
                      key=lambda run: (not run[2].get("pruned"), run[0]), reverse=True)

    def retain(self, name):
        """Remove the stored bundles and sources of old runs for one target. Returns how many runs were trimmed."""
        runs = self.runs(name)
        releases = self.releases(name, runs)
        cutoff = time.time() - STALE_CANDIDATE_SECONDS
        # Candidates that were never released are dropped once stale. A run that is mid-verify,
        # mid-deploy or holds recovery state is never touched, however old.
        expired = releases[RETAINED_RELEASES:] + [
            run for run in runs if run[2].get("status") in {"built", "verified", "verify-failed", "build-failed", "cleaned", "building"}
            and (run[1] / "receipt.json").stat().st_mtime < cutoff]
        trimmed = 0
        for when, path, receipt in expired:
            removed = False
            for directory in (path / entry for entry in RETAINED_DIRECTORIES):
                if directory.is_dir() and not directory.is_symlink():
                    shutil.rmtree(directory)
                    removed = True
            if removed:
                receipt["pruned"] = True
                receipt.setdefault("released_at" if receipt.get("status") in {"deployed", "rolled-back"} else "trimmed_at", int(when))
                self.save(path, receipt)
                trimmed += 1
        return trimmed

    def labels(self, run_id):
        return ["--label", OWNER + ".repo=" + self.repo_id, "--label", OWNER + ".run=" + run_id]

    def owned(self, obj, run_id, kind):
        labels = (obj.get("Config", {}).get("Labels") if kind in {"container", "image"} else obj.get("Labels")) or {}
        require(labels.get(OWNER + ".repo") == self.repo_id and labels.get(OWNER + ".run") == run_id,
                "Refusing to remove a resource without matching repository/run ownership labels")

    def source_root(self, source_dir=None):
        if source_dir is None:
            return self.root
        source = Path(source_dir).resolve()
        common = lambda root: Path(run(["git", "rev-parse", "--path-format=absolute", "--git-common-dir"], cwd=root, capture=True).strip()).resolve()
        require(common(source) == common(self.root), "Source must be a worktree of this repository")
        top = run(["git", "rev-parse", "--show-toplevel"], cwd=source, capture=True).strip()
        require(Path(top).resolve() == source, "Source must be a worktree root")
        return source

    def snapshot(self, target, destination, source_dir=None):
        source_root = self.source_root(source_dir)
        source = source_root / (target.source_project or target.project) / target.context
        relative = source.relative_to(source_root)
        listed = run(["git", "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--", relative],
                     cwd=source_root, capture=True).split("\0")
        destination.mkdir()
        for name in sorted(set(filter(None, listed))):
            file = source_root / name
            rel = file.relative_to(source)
            if any(part in EXCLUDED or part.startswith(".env") for part in rel.parts):
                continue
            require(not file.is_symlink() and source in file.resolve().parents, f"Unsafe build input: {name}")
            if not file.exists():  # tracked deletions are part of the candidate
                continue
            require(file.is_file(), f"Unsupported build input: {name}")
            dest = destination / rel
            dest.parent.mkdir(parents=True, exist_ok=True)
            shutil.copy2(file, dest)
        # State ancestors stay 0700. Build input directories need normal traversal
        # permissions after Docker COPY changes their owner inside the image.
        for directory in [destination, *(p for p in destination.rglob("*") if p.is_dir())]:
            directory.chmod(0o755)
        require(any(destination.iterdir()), "Empty build context")

    def check_shared_files(self, source_dir=None):
        """dimabot's shared overlay files and their dimasite copies must match before either side is built.

        Runs this checkout's own copy of the check (as trusted as this helper) with the source as data: a worktree's
        scripts never run on the host."""
        root = self.source_root(source_dir)
        script = self.root / SHARED_FILE_CHECK
        if not script.is_file():
            return  # a checkout from before shared files
        try:
            run(["node", script, "--check", "--root", root], cwd=self.root, timeout=120)
        except OpsError as exc:
            raise OpsError("Shared overlay files are out of sync: run node " + SHARED_FILE_CHECK + " in the source, then build again") from exc

    def cron_transition(self, plan_id):
        """Bind the reviewed TS -> Go command change to the matching image replacement."""
        path, plan, target = self.config_run(plan_id, {"config-planned"})
        require(plan["target"] == "cron", "Expected a cron configuration plan")
        live = self.config_live(plan, target)
        config, config_hash, full_hash = self.config(target)
        require(self.live_config_hash(live) == plan["previous_config_hash"] and
                config_hash == plan["config_hash"] and full_hash == plan["config_digest"],
                "Cron configuration changed since review")
        previous = json.loads((path / "previous-compose.json").read_text())
        require(digest(json.dumps(previous).encode()) == plan["previous_saved_config_digest"],
                "Saved configuration changed")
        service = previous["services"][target.service]
        require(service.get("command") == ["node", "dist/workers/cron.index.js"] and
                live["Config"]["Cmd"] == service["command"], "Expected the running TypeScript supervisor")
        expected = dict(previous, services=dict(previous["services"]))
        expected["services"][target.service] = dict(service, command=["/app/cron"], build={
            "context": str(self.root / target.source_project), "dockerfile": target.dockerfile})
        require(config == expected, "Cron cutover permits only the Go build and command change")
        return (live, config, config_hash, full_hash), previous, plan

    def build(self, name, source_dir=None, *, cron_plan=None):
        target = TARGETS[name]
        if cron_plan:
            require(name == "cron", "--cron-plan applies only to cron")
            baseline, previous, plan = self.cron_transition(cron_plan)
        else:
            baseline = self.baseline(target)
        live, config, config_hash, full_hash = baseline
        if name == "cron":
            require(config["services"][target.service].get("command") == ["/app/cron"],
                    "Expected the Go supervisor command. Use --cron-plan for the TypeScript cutover")
        run_id = name + "-" + uuid.uuid4().hex[:12]
        path = self.state / run_id
        path.mkdir(mode=0o700)
        receipt = {"run": run_id, "repo": str(self.root), "target": name, "status": "building",
                   "baseline_container": live["Id"], "baseline_image": live["Image"],
                   "config_hash": config_hash, "config_digest": full_hash,
                   "saved_config_digest": digest(json.dumps(config).encode()), "resources": []}
        self.save(path, receipt)
        print(f"Run: {run_id}", flush=True)
        try:
            atomic_json(path / "compose.json", config)  # private: resolved config contains credentials
            if cron_plan:
                atomic_json(path / "previous-compose.json", previous)
                receipt.update(cron_plan=cron_plan, previous_config_hash=plan["previous_config_hash"],
                               previous_saved_config_digest=plan["previous_saved_config_digest"])
            if name in SHARED_FILE_TARGETS:
                self.check_shared_files(source_dir)
            self.snapshot(target, path / "source", source_dir)
            if name == "cron":
                # The Go image compiles the supervisor and workers together.
                dockerfile = (path / "source" / target.dockerfile).read_text()
                require(".saas-native" not in dockerfile and not (path / "source/src/workers/cron_native_bridge.ts").exists(),
                        "This source still expects Rust worker binaries; update it to the Go cron workers first")
            receipt["source_digest"] = tree_hash(path / "source")
            if target.output:
                # Install/build only inside an unserved snapshot, never inside the live output.
                run(["npm", "ci"], cwd=path / "source")
                run(["npm", "run", "build"], cwd=path / "source")
                output = path / "source" / target.output
                require((output / "index.html").is_file(), "Build did not produce index.html")
                if name == "site":
                    require((output / "index.csr.html").is_file(), "Missing Angular CSR fallback")
                shutil.copytree(output, path / "bundle")
                receipt["artifact_digest"] = tree_hash(path / "bundle")
                receipt["baseline_bundle"] = tree_hash(self.live_output(target, live))
            else:
                tag = "saas-ops/" + name + ":" + run_id
                receipt["tag"] = tag
                self.save(path, receipt)
                self.docker("build", *self.labels(run_id), "--tag", tag, "--file", path / "source" / target.dockerfile,
                            path / "source")
                receipt["image"] = self.inspect("image", tag)["Id"]
            receipt["status"] = "built"
        except BaseException:
            receipt["status"] = "build-failed"
            raise
        finally:
            self.save(path, receipt)
        print(f"Built {run_id}. Next: scripts/saas-ops verify {run_id} --check <behavior-check>")

    def live_output(self, target, live):
        expected = self.root / target.project / target.output
        require(expected.resolve() == expected and expected.is_dir(), "Live output must be an existing real directory")
        matches = [m for m in live["Mounts"] if m["Destination"] == "/usr/share/nginx/html"]
        require(len(matches) == 1 and matches[0]["Type"] == "bind" and
                matches[0]["Source"] == str(expected) and not matches[0]["RW"], "Unexpected nginx content mount")
        return expected

    def artifact(self, path, receipt, target):
        if target.output:
            require(tree_hash(path / "bundle") == receipt["artifact_digest"], "Built bundle changed after build/verification")
        else:
            image = self.inspect("image", receipt["image"])
            self.owned(image, receipt["run"], "image")
            require(image["Id"] == receipt["image"] and bool(IMAGE_RE.fullmatch(image["Id"])), "Candidate image mismatch")
            if receipt["target"] == "cron":
                cfg = image["Config"]
                require(cfg.get("Cmd") == ["/app/cron"] and not cfg.get("Entrypoint") and
                        cfg.get("User") == "10001:10001" and "NODE_ENV=production" in cfg.get("Env", []),
                        "Expected the production Go cron image")

    def add_resource(self, path, receipt, kind, name):
        receipt["resources"].append({"kind": kind, "name": name})
        self.save(path, receipt)  # record before creation so interrupted runs remain cleanable

    def cleanup_resources(self, path, receipt):
        for resource in list(reversed(receipt["resources"])):
            kind, name = resource["kind"], resource["name"]
            require(kind in {"container", "network"} and name.startswith("saas-ops-" + receipt["run"] + "-"),
                    "Unexpected cleanup resource")
            obj = self.inspect(kind, name, missing=True)
            if obj:
                self.owned(obj, receipt["run"], kind)
                if kind == "container":
                    # Inspect the generated name, remove the immutable ID; no name race.
                    self.docker("container", "rm", "--force", "--volumes", obj["Id"], capture=True)
                else:
                    require(not obj.get("Containers"), "Test network still has attached containers")
                    self.docker("network", "rm", obj["Id"], capture=True)
            receipt["resources"].remove(resource)
            self.save(path, receipt)

    def shown(self, file):
        """A path as recorded in a receipt: relative to the repository when it is inside it."""
        if not file:
            return None
        file = Path(file).resolve()
        return str(file.relative_to(self.root)) if file.is_relative_to(self.root) else str(file)

    def check_file(self, file):
        file = Path(file).resolve()
        require(file.is_file() and file.suffix in {".py", ".mjs", ".sh"}, "Check must be an existing .py, .mjs, or .sh script")
        return file

    def readiness(self, container, target, timeout=120, image=None):
        deadline = time.monotonic() + timeout
        stable = 0
        while time.monotonic() < deadline:
            obj = self.inspect("container", container)
            require(not image or obj["Image"] == image, "Running image does not match the expected image")
            state = obj["State"]
            require(state["Running"] and not state.get("Restarting") and obj.get("RestartCount", 0) == 0,
                    "Container exited or restarted during verification")
            health = state.get("Health", {}).get("Status")
            require(health != "unhealthy", "Container is unhealthy")
            if target.port:
                url = f"http://127.0.0.1:{target.port}{target.health}"
                if target.runtime == "curl":
                    command = ["curl", "-fsS", "--max-time", "3", url]
                elif target.runtime == "wget":  # BusyBox: in every Alpine image, so also in the Node image a rollback restores
                    command = ["wget", "-q", "-O", "/dev/null", "-T", "3", "-Y", "off", url]
                elif target.runtime == "python3":
                    command = ["python3", "-c", "import urllib.request; urllib.request.urlopen(" + repr(url) + ", timeout=3).read()"]
                else:
                    command = ["node", "-e", "fetch(" + json.dumps(url) + ", {signal:AbortSignal.timeout(3000)}).then(r=>{if(!r.ok)process.exit(1)}).catch(()=>process.exit(1))"]
                try:
                    self.docker("exec", obj["Id"], *command, capture=True, timeout=10)
                    if health in {None, "healthy"}:
                        return
                except OpsError:
                    pass
            elif health in {None, "healthy"}:
                stable += 1
                if stable >= 5:
                    return  # behavior check must still establish bot/worker functionality
            time.sleep(1)
        raise OpsError("Readiness timed out")

    @contextlib.contextmanager
    def serve_bundle(self, bundle):
        class Handler(http.server.SimpleHTTPRequestHandler):
            def __init__(self, *args, **kwargs):
                super().__init__(*args, directory=str(bundle), **kwargs)

            def log_message(self, *args):
                pass

            def do_GET(self):
                # Match the Angular fallback for preview; Astro files resolve normally.
                path = self.translate_path(self.path)
                if not os.path.exists(path) and (bundle / "index.csr.html").exists():
                    self.path = "/index.csr.html"
                elif not os.path.exists(path) and not (bundle / "_astro").exists():
                    self.path = "/index.html"
                super().do_GET()

        server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        try:
            yield f"http://127.0.0.1:{server.server_port}"
        finally:
            server.shutdown()
            server.server_close()
            thread.join()

    def cron_cases(self, path, receipt):
        """Compile the companion check offline from the same private snapshot as the image."""
        go = shutil.which("go")
        require(go, "Put the prepared Go 1.25 toolchain on PATH for cron verification")
        fixtures = path / "fixtures"
        require(not fixtures.is_symlink(), "Refusing linked fixtures")
        fixtures.mkdir(exist_ok=True)
        require(all(f.name == "cases" for f in fixtures.iterdir()), "Unexpected cron fixtures")
        with tempfile.TemporaryDirectory(dir=path) as staging:
            binary = Path(staging) / "cases"
            env = {k: os.environ[k] for k in ("GOCACHE", "GOMODCACHE") if k in os.environ}
            env.update(PATH="/usr/bin:/bin", HOME=staging, TMPDIR=staging, GOENV="off",
                       CGO_ENABLED="0", GOOS="linux", GOARCH="amd64", GOMAXPROCS="1",
                       GOPROXY="off", GOSUMDB="off", GOTOOLCHAIN="local", GOWORK="off", GOTELEMETRY="off")
            run([go, "build", "-mod=readonly", "-trimpath", "-buildvcs=false",
                 "-o", binary, "./checks/cases"], cwd=path / "source", env=env)
            binary.chmod(0o755)
            receipt["fixture_digest"] = digest(binary.read_bytes())
            os.replace(binary, fixtures / "cases")
        fixtures.chmod(0o755)
        return fixtures

    def verify(self, run_id, check, fixtures=None, test_env=None, dependencies=()):
        path, receipt, target = self.load(run_id)
        self.intact(receipt)
        require(receipt["status"] in {"built", "verify-failed", "verified"}, "Run is not available for verification")
        require(not receipt["resources"], "Clean up interrupted test resources first")
        self.artifact(path, receipt, target)
        check = self.check_file(check)
        if receipt["target"] == "cron":
            source = path / "source"
            require(tree_hash(source) == receipt["source_digest"] and check.suffix == ".sh" and
                    check.read_bytes() == (source / "checks/verify.sh").read_bytes() and
                    test_env and Path(test_env).read_bytes() == (source / "checks/test-env.json").read_bytes() and
                    not fixtures and set(dependencies) == {"redis", "mongo"}, "Use the full isolated Go cron check")
            fixtures = self.cron_cases(path, receipt)
            receipt["test_env_digest"] = digest((source / "checks/test-env.json").read_bytes())
            check, test_env = source / "checks/verify.sh", source / "checks/test-env.json"
        saved_check = path / ("behavior-check" + check.suffix)
        shutil.copyfile(check, saved_check)
        # Test containers may run as a non-root user. The enclosing state
        # directory stays private; only the copied behavior script is readable.
        saved_check.chmod(0o644)
        receipt["status"] = "verifying"
        receipt["check_digest"] = digest(saved_check.read_bytes())
        # What was run, so scripts/find-check.mjs can show the real command of a check's last verify.
        receipt["check"] = {"file": self.shown(check), "dependencies": list(dict.fromkeys(dependencies)),
                            "fixtures": self.shown(fixtures), "test_env": self.shown(test_env), "started_at": int(time.time())}
        self.save(path, receipt)
        started = time.monotonic()
        try:
            if target.output:
                require(not (fixtures or test_env or dependencies), "Container options do not apply to websites")
                # Website checks may import shared helpers as ./lib/<name> (ops/checks/lib). The copy holds plain
                # files only (a symlink could load code from outside it) and lives only while the check runs.
                lib, saved_lib = check.parent / "lib", path / "lib"
                require(not saved_lib.is_symlink(), "Refusing a symlinked helper directory")
                shutil.rmtree(saved_lib, ignore_errors=True)
                try:
                    if lib.is_dir():
                        require(not lib.is_symlink(), "The lib folder beside a check must not be a symlink")
                        check_fixtures(lib)
                        shutil.copytree(lib, saved_lib)
                    with self.serve_bundle(path / "bundle") as url:
                        print(f"Candidate URL: {url}", flush=True)
                        env = clean_env() | {"SAAS_PREVIEW_URL": url, "SAAS_TARGET": receipt["target"]}
                        interpreter = {".py": "python3", ".mjs": "node", ".sh": "sh"}[check.suffix]
                        run([interpreter, saved_check], env=env, timeout=300)
                finally:
                    shutil.rmtree(saved_lib, ignore_errors=True)
            else:
                self.verify_container(path, receipt, target, saved_check, fixtures, test_env, dependencies)
            self.artifact(path, receipt, target)
            if receipt["target"] == "cron":
                require(tree_hash(source) == receipt["source_digest"] and
                        digest((fixtures / "cases").read_bytes()) == receipt["fixture_digest"],
                        "Go cron verification inputs changed")
            receipt["status"] = "verified"
        except BaseException:
            receipt["status"] = "verify-failed"
            raise
        finally:
            try:
                self.cleanup_resources(path, receipt)
            except BaseException:
                receipt["status"] = "verify-failed"
                raise
            finally:
                receipt["check"].update(seconds=round(time.monotonic() - started), passed=receipt["status"] == "verified")
                self.save(path, receipt)
        print(f"Verified {run_id}; temporary containers removed. Next: scripts/saas-ops deploy {run_id}")

    def verify_container(self, path, receipt, target, check, fixtures, test_env, dependencies):
        prefix = "saas-ops-" + receipt["run"] + "-"
        network = "none"
        if fixtures:
            check_fixtures(Path(fixtures))  # before any test network or container exists
        if dependencies:
            network = prefix + "net"
            self.add_resource(path, receipt, "network", network)
            self.docker("network", "create", "--internal", *self.labels(receipt["run"]), network, capture=True)
            for dependency in dict.fromkeys(dependencies):
                image, command = DEPENDENCIES[dependency]
                image_id = self.inspect("image", image)["Id"]  # local-only; never pull a surprise dependency
                name = prefix + dependency
                self.add_resource(path, receipt, "container", name)
                # The cron cases open many isolated databases in one disposable mongod.
                limits = ("--ulimit", "nofile=65536:65536") if receipt["target"] == "cron" and dependency == "mongo" else ()
                self.docker("run", "--detach", "--pull=never", *limits, "--name", name, *self.labels(receipt["run"]),
                            "--network", network, "--network-alias", dependency, "--memory", "1g", "--cpus", "1",
                            "--pids-limit", "256", "--security-opt", "no-new-privileges", image_id, *command, capture=True)
        env = {"NODE_ENV": "production"}
        if receipt["target"] == "dimadb":
            env.update(DIMADB_REDIS_DRAGONFLY="", DIMADB_MONGO_DIMABOT="")
        if test_env:
            supplied = json.loads(Path(test_env).read_text())
            require(isinstance(supplied, dict) and all(re.fullmatch(r"[A-Z][A-Z0-9_]*", k) and isinstance(v, str) for k, v in supplied.items()),
                    "Test environment must be a JSON object of uppercase names and string values")
            env.update(supplied)
        if receipt["target"] == "dimadb":
            env["DATA_DIR"] = "/tmp/saas-data"
        name = prefix + "app"
        self.add_resource(path, receipt, "container", name)
        env_args = [part for key, value in env.items() for part in ("--env", key + "=" + value)]
        self.docker("create", "--pull=never", "--name", name, *self.labels(receipt["run"]),
                    "--network", network, "--memory", target.test_memory, "--cpus", "2", "--pids-limit", "512",
                    "--security-opt", "no-new-privileges", "--cap-drop", "ALL", *env_args,
                    receipt["image"], *target.command, capture=True)
        obj = self.inspect("container", name)
        self.owned(obj, receipt["run"], "container")
        container = obj["Id"]
        if fixtures:
            self.copy_fixtures(path, container, Path(fixtures))
        self.docker("cp", check, container + ":/tmp/saas-check" + check.suffix, capture=True)
        self.docker("start", container, capture=True)
        try:
            self.readiness(container, target, image=receipt["image"])
            interpreter = {".py": "python3", ".mjs": "node", ".sh": "sh"}[check.suffix]
            self.docker("exec", "--env", "SAAS_TARGET=" + receipt["target"], container,
                        interpreter, "/tmp/saas-check" + check.suffix, timeout=300)
            self.readiness(container, target, timeout=15, image=receipt["image"])
        finally:
            logs = self.docker("logs", "--tail", "150", container, capture=True, combine_stderr=True)
            (path / "test.log").write_text(logs)
            print(f"Test logs saved privately in {path / 'test.log'}")

    def copy_fixtures(self, path, container, fixtures):
        """Fixtures land in /tmp/saas-fixtures owned by the candidate's own user, whoever runs saas-ops."""
        # Spooled in the private run folder, not /tmp (RAM-backed on this host).
        with tempfile.TemporaryFile(dir=path) as archive:
            fixture_archive(fixtures, archive)
            archive.seek(0)
            self.docker("cp", "--archive", "-", container + ":/tmp", capture=True, stdin_file=archive)

    def production_root(self):
        require(self.root == Path("/root/saas"), "Production deploy/rollback is restricted to /root/saas")

    def unchanged(self, receipt, target):
        self.production_root()
        live = self.live(target)
        _, _, config_digest = self.config(target)
        require(config_digest == receipt["config_digest"], "Compose/environment changed since build; rebuild and reverify")
        return live

    def release_config(self, path, receipt, target, image, label, previous=False):
        """Single-service Compose file for the exact image. `previous` selects a config run's restore point."""
        require(bool(IMAGE_RE.fullmatch(image)), "Invalid image ID")
        name, prefix = ("previous-compose.json", "previous_") if previous else ("compose.json", "")
        config = json.loads((path / name).read_text())
        require(digest(json.dumps(config).encode()) == receipt[prefix + "saved_config_digest"], "Saved configuration changed")
        service = config["services"][target.service]
        require(not service.get("depends_on") and not service.get("links"), "This service requires a reviewed dependency deployment adapter")
        require(service.get("container_name") == target.container, f"The service must keep container_name {target.container}")
        config["services"] = {target.service: service}
        service.pop("build", None)
        service["image"] = image
        service["pull_policy"] = "never"
        labels = {OWNER + ".config-hash": receipt[prefix + "config_hash"], OWNER + ".release": label}
        if receipt.get("cron_plan"):
            labels[OWNER + ".cron-cutover"] = receipt["run"]
        if receipt.get("kind") == "config":
            labels[OWNER + ".config-run"] = receipt["run"]  # lets an interrupted apply recognize its own container
        service.setdefault("labels", {}).update(labels)
        file = path / (label + ".json")
        atomic_json(file, config)
        return file

    def replace_container(self, path, receipt, target, image, label, previous=False):
        config = self.release_config(path, receipt, target, image, label, previous)
        # The release file holds one service; never let Compose (or COMPOSE_REMOVE_ORPHANS in the project .env)
        # treat the project's other services as orphans.
        self.compose(target, "up", "--detach", "--no-build", "--no-deps", "--pull", "never", "--force-recreate",
                     "--remove-orphans=false", target.service, config=config)
        live = self.live(target)
        self.readiness(live["Id"], target, image=image)
        return live["Id"]

    def publish(self, source, destination):
        # Keep the bind-mounted directory inode and previous hashed assets intact.
        # Each file is replaced atomically, with HTML last; this is not a whole-site atomic switch.
        files = files_under(source)
        require((source / "index.html").is_file(), "Refusing to publish a bundle without index.html")
        old_html = {file.relative_to(destination): file for file in files_under(destination) if file.suffix == ".html"}
        for file in sorted(files, key=lambda f: (f.suffix == ".html", str(f))):
            rel = file.relative_to(source)
            dest = destination / rel
            require(destination in dest.resolve().parents, "Publication path escapes output directory")
            dest.parent.mkdir(parents=True, exist_ok=True)
            directory = dest.parent
            while directory != destination:
                directory.chmod(0o755)
                directory = directory.parent
            require(not dest.is_symlink(), "Refusing to replace a symlink in served output")
            temp = dest.parent / (".saas-ops-" + uuid.uuid4().hex)
            try:
                shutil.copyfile(file, temp)
                temp.chmod(0o644)
                os.replace(temp, dest)
            finally:
                temp.unlink(missing_ok=True)
        # Remove obsolete page entrypoints only; keep old assets for open browser tabs.
        new_paths = {file.relative_to(source) for file in files}
        for rel, file in old_html.items():
            if rel not in new_paths:
                file.unlink()

    def verify_served(self, target, live, bundle):
        # Read through the exact nginx container; no public DNS/proxy ambiguity.
        self.docker("exec", live["Id"], "wget", "-q", "-O", "/dev/null", "http://127.0.0.1/", capture=True, timeout=15)
        for name in ("index.html", "index.csr.html"):
            file = bundle / name
            if file.exists():
                served = self.docker("exec", live["Id"], "wget", "-qO-", "http://127.0.0.1/" + name, capture=True, timeout=15)
                require(served.encode() == file.read_bytes(), f"Served {name} differs from tested bundle")

    def prune_assets(self, name, output, bundle, current_run):
        """Delete hashed build files that none of the newest RETAINED_RELEASES releases use. Returns how many."""
        others = [run for run in self.releases(name) if run[1].name != current_run][:RETAINED_RELEASES - 1]
        # Until ten releases with known file lists define the window, keep everything.
        if len(others) < RETAINED_RELEASES - 1 or any(not (path / "bundle").is_dir() for _, path, _ in others):
            return 0
        keep = {file.name for file in bundle.iterdir() if file.is_file()}
        for _, path, _ in others:
            keep |= {file.name for file in (path / "bundle").iterdir() if file.is_file()}
        # A file written since the oldest kept release stays as well, e.g. from a build published by other means.
        since = others[-1][0]
        removed = 0
        for file in output.iterdir():
            if (file.is_symlink() or not file.is_file() or not HASHED_ASSET.fullmatch(file.name)
                    or file.name in keep or file.stat().st_mtime >= since):
                continue
            file.unlink()
            removed += 1
        return removed

    def prune(self, name):
        """Apply the asset window to the live folder now; the current release's rollback keeps working."""
        target = TARGETS[name]
        require(bool(target.output), "prune applies to site, admin and docs")
        output = self.live_output(target, self.live(target))
        live_hash = tree_hash(output)
        # The current release is the one whose recorded result is exactly what is served now.
        current = [run for run in self.releases(name) if run[2].get("status") == "deployed" and run[2].get("deployed_bundle") == live_hash]
        require(len(current) == 1, "Live files differ from the current release; deploy through the helper first")
        _, path, receipt = current[0]
        self.intact(receipt)
        removed = self.prune_assets(name, output, path / "bundle", receipt["run"])
        receipt["deployed_bundle"] = tree_hash(output)
        receipt["assets_pruned"] = receipt.get("assets_pruned", 0) + removed
        self.save(path, receipt)
        print(f"Removed {removed} build files no {name} release among the newest {RETAINED_RELEASES} uses; current release {receipt['run']} can still be rolled back")

    def install_growth(self, path, receipt, target):
        import growth_install
        self.production_root()
        config, _, config_digest = self.config(target)
        require(config_digest == receipt["config_digest"], "Growth configuration changed since build")
        require(receipt["check"]["dependencies"] == ["postgres"] and
                receipt["check_digest"] == digest((self.root / "ops/checks/growth.sh").read_bytes()),
                "Initial growth install requires the current PostgreSQL behavior check")
        release = self.release_config(path, receipt, target, receipt["image"], receipt["run"])
        # Only the most recent rolled-back first install can authorize reuse.
        db_url = config["services"]["growth"]["environment"]["DATABASE_URL"]
        receipt["growth_url_digest"] = digest(db_url.encode())
        prior = self.releases("growth")
        recovery = None
        if prior:
            last = prior[0][2]
            if last["status"] == "rolled-back" and last.get("growth_url_digest") == receipt["growth_url_digest"]:
                recovery = last.get("growth_database")
        receipt["growth_database"] = growth_install.provision(self, target, config, recovery)
        receipt["status"] = "deploying"
        self.save(path, receipt)
        try:
            self.compose(target, "up", "--detach", "--no-build", "--no-deps", "--pull", "never",
                         "--no-recreate", "--remove-orphans=false", target.service, config=release)
            live = self.live(target)
            require(live["Config"]["Labels"].get(OWNER + ".release") == receipt["run"], "Unexpected growth release")
            self.readiness(live["Id"], target, image=receipt["image"])
            receipt.update(status="deployed", deployed_container=live["Id"], deployed_at=int(time.time()))
        except BaseException:
            receipt["status"] = "rollback-failed"
            self.remove_growth_install(receipt, target, path)
            receipt["status"] = "rolled-back"
            raise
        finally:
            self.save(path, receipt)
        print(f"Installed {receipt['run']}. Rollback: scripts/saas-ops rollback {receipt['run']}")

    def remove_growth_install(self, receipt, target, failed_path=None):
        live = self.target_container(target)
        if live:
            require(target == TARGETS["growth"] and live["Image"] == receipt["image"] and
                    live["Config"]["Labels"].get(OWNER + ".release") == receipt["run"],
                    "Refusing to remove a different growth release")
            if failed_path:
                with contextlib.suppress(OpsError, OSError):
                    logs = self.docker("logs", "--tail", "100", live["Id"], capture=True, combine_stderr=True)
                    (failed_path / "install.log").write_text(logs)
            self.docker("container", "rm", "--force", live["Id"], capture=True)
        print("Growth database and credentials retained for recovery.")

    def deploy(self, run_id, retire_chunks=()):
        path, receipt, target = self.load(run_id)
        require(not retire_chunks or target == TARGETS["site"], "Only site deployments can retire old chunks")
        self.intact(receipt)
        require(receipt["status"] == "verified" and not receipt["resources"], "Deployment requires a verified run with test resources cleaned up")
        self.artifact(path, receipt, target)
        if target == TARGETS["growth"] and receipt["baseline_container"] is None:
            return self.install_growth(path, receipt, target)
        live = self.unchanged(receipt, target)
        require(live["Id"] == receipt["baseline_container"] and live["Image"] == receipt["baseline_image"], "Production changed since build; create a new run")
        if target.output:
            output = self.live_output(target, live)
            require(tree_hash(output) == receipt["baseline_bundle"], "Live bundle changed since build; create a new run")
            # A decommissioned integration can survive ordinary asset retention.
            # Only explicitly named, obsolete JS chunks backed up by this release qualify.
            for chunk in retire_chunks:
                require(re.fullmatch(r"chunk-[A-Z0-9]{8}\.js", chunk)
                        and not (path / "bundle" / chunk).exists()
                        and (output / chunk).is_file() and not (output / chunk).is_symlink(),
                        "Only obsolete, regular site chunks can be retired")
            if retire_chunks:
                receipt["retired_chunks"] = sorted(set(retire_chunks))
            shutil.copytree(output, path / "previous-bundle")
            receipt["previous_bundle_digest"] = tree_hash(path / "previous-bundle")
        else:
            if receipt.get("cron_plan"):
                self.release_config(path, receipt, target, receipt["baseline_image"], "rollback", previous=True)
                self.release_config(path, receipt, target, receipt["image"], "deploy")
                require(receipt.get("fixture_digest"), "Missing Go cron verification")
                self.check_file(self.root / "ops/checks/cron-go-health.py")
            rollback_tag = "saas-ops/rollback:" + run_id
            self.docker("tag", live["Image"], rollback_tag)
            receipt["rollback_tag"] = rollback_tag
        receipt["status"] = "deploying"
        self.save(path, receipt)
        try:
            if target.output:
                self.publish(path / "bundle", output)
                for chunk in set(retire_chunks):
                    old = output / chunk
                    require(not old.is_symlink() and old.read_bytes() == (path / "previous-bundle" / chunk).read_bytes(),
                            "Retired chunk changed during publication")
                    old.unlink()
                try:
                    receipt["assets_pruned"] = self.prune_assets(receipt["target"], output, path / "bundle", run_id)
                except Exception as exc:  # housekeeping never fails a release
                    print(f"Asset pruning skipped: {exc}", file=sys.stderr)
                self.verify_served(target, live, path / "bundle")
                receipt["deployed_bundle"] = tree_hash(output)
            else:
                receipt["deployed_container"] = self.replace_container(path, receipt, target, receipt["image"], "deploy")
                if receipt.get("cron_plan"):
                    self.run_check(receipt["deployed_container"], self.root / "ops/checks/cron-go-health.py", "cron")
            receipt["status"] = "deployed"
            receipt["deployed_at"] = int(time.time())
        except BaseException:
            receipt["status"] = "deploy-failed"
            with contextlib.suppress(Exception):
                self.save(path, receipt)
            try:
                self.restore(path, receipt, target)
                receipt["status"] = "rolled-back"
            except BaseException:
                receipt["status"] = "rollback-failed"
                print(f"Automatic rollback failed. Preserve {path} and inspect this target.", file=sys.stderr)
                raise
            raise
        finally:
            self.save(path, receipt)
        print(f"Deployed {run_id}. Rollback: scripts/saas-ops rollback {run_id}")
        try:
            trimmed = self.retain(receipt["target"])
            if trimmed:
                print(f"Retention: removed stored files of {trimmed} older {receipt['target']} run(s); the newest {RETAINED_RELEASES} releases are kept")
        except Exception as exc:  # housekeeping never fails a finished release
            print(f"Retention skipped: {exc}", file=sys.stderr)

    def restore(self, path, receipt, target):
        if target == TARGETS["growth"] and receipt["baseline_container"] is None:
            self.remove_growth_install(receipt, target)
        elif target.output:
            previous = path / "previous-bundle"
            require(tree_hash(previous) == receipt["previous_bundle_digest"], "Rollback bundle was modified")
            live = self.live(target)
            self.publish(previous, self.live_output(target, live))
            self.verify_served(target, live, previous)
        else:
            receipt["restored_container"] = self.replace_container(
                path, receipt, target, receipt["baseline_image"], "rollback", previous=bool(receipt.get("cron_plan")))

    def rollback(self, run_id):
        path, receipt, target = self.load(run_id)
        if receipt.get("kind") == "config":
            return self.config_rollback(path, receipt, target)
        self.intact(receipt)
        interrupted = receipt.get("cron_plan") and receipt["status"] in {
            "deploying", "deploy-failed", "rolling-back", "rollback-failed"}
        require(receipt["status"] == "deployed" or interrupted, "Only the currently deployed run can be rolled back")
        # A stopped Go container must still be recoverable. Keep exact container and image ownership checks.
        if receipt.get("cron_plan"):
            self.production_root()
            live = self.target_container(target)
            require(live is not None, "Missing current cron release")
        else:
            live = self.unchanged(receipt, target)
        if target.output:
            require(tree_hash(self.live_output(target, live)) == receipt["deployed_bundle"], "A newer/external website deployment exists")
        elif interrupted:
            require(live["Image"] in {receipt["image"], receipt["baseline_image"]} and
                    live["Config"]["Labels"].get(OWNER + ".cron-cutover") == run_id,
                    "Interrupted release no longer owns the cron container")
        else:
            require(live["Id"] == receipt["deployed_container"] and live["Image"] == receipt["image"], "A newer/external container deployment exists")
        receipt["status"] = "rolling-back"
        self.save(path, receipt)
        try:
            self.restore(path, receipt, target)
            receipt["status"] = "rolled-back"
        except BaseException:
            receipt["status"] = "rollback-failed"
            raise
        finally:
            self.save(path, receipt)
        print(f"Rolled back {run_id}")

    # Configuration changes: recreate a container target with its running image and the current Compose/.env
    # configuration. config-begin records the restore point, config-plan shows a redacted preview, config-apply
    # replaces the container, checks readiness (and an optional read-only check) and restores the previous
    # configuration on failure. The image never changes; code releases stay with build/verify/deploy.

    @staticmethod
    def mismatches(config, service_name, live):
        """What of a resolved configuration the container does not have: environment, networks, bind mounts.

        Names only; values never leave this function."""
        service = config["services"][service_name]
        env = set(live["Config"].get("Env") or [])
        wrong = []
        if any(value is not None and f"{key}={value}" not in env for key, value in (service.get("environment") or {}).items()):
            wrong.append("environment")
        if not service.get("network_mode"):
            defined = config.get("networks") or {}
            wanted = {(defined.get(name) or {}).get("name", name) for name in (service.get("networks") or {})}
            if wanted != set((live.get("NetworkSettings") or {}).get("Networks") or {}):
                wrong.append("networks")
        binds = {(m.get("Source"), m.get("Destination")) for m in live.get("Mounts") or [] if m.get("Type") == "bind"}
        wanted_binds = {(v.get("source"), v.get("target")) for v in service.get("volumes") or [] if v.get("type") == "bind"}
        if wanted_binds != binds:
            wrong.append("bind mounts")
        return wrong

    def saved_restore_point(self, name, target, live, config_hash):
        """Newest saved resolved configuration of this target that reproduces the running container.

        Prefers the run that created the running container. Every build, deploy and config run keeps one."""
        found = []
        for when, path, receipt in self.runs(name):
            # A config run's previous configuration is what its automatic restore or rollback recreated.
            for file, prefix, containers in (("compose.json", "", ("deployed_container", "applied_container")),
                                              ("previous-compose.json", "previous_", ("restored_container",))):
                file = path / file
                if receipt.get(prefix + "config_hash") != config_hash or file.is_symlink() or not file.is_file():
                    continue
                try:
                    config = json.loads(file.read_text())
                except (OSError, ValueError):
                    continue
                if (digest(json.dumps(config).encode()) != receipt.get(prefix + "saved_config_digest")
                        or target.service not in config.get("services", {}) or self.mismatches(config, target.service, live)):
                    continue
                created = live["Id"] in {receipt.get(key) for key in containers}
                found.append((created, when, path.name, config))
        if not found:
            return None
        _, _, run_id, config = max(found, key=lambda item: (item[0], item[1]))
        return run_id, config

    def config_begin(self, name):
        target = TARGETS[name]
        require(not target.output, "Configuration changes apply to container targets; site, admin and docs publish files")
        live = self.live(target)
        live_hash = self.live_config_hash(live)
        require(bool(live_hash), "The running container has no configuration hash label")
        config, config_hash, _ = self.config(target)
        if config_hash == live_hash:
            source, previous = "current files", config
            # Equal service hashes do not cover everything (e.g. a top-level network definition); check the container.
            wrong = self.mismatches(config, target.service, live)
            require(not wrong, f"The current files do not reproduce the running container ({', '.join(wrong)}). "
                    "Revert the edit, or recreate it through a reviewed procedure first.")
        else:
            found = self.saved_restore_point(name, target, live, live_hash)
            require(found is not None, "The configuration files were already edited and no saved copy reproduces the running "
                    "container. Revert the edit, run config-begin, then edit again.")
            source, previous = found
        service = previous["services"][target.service]
        require(not service.get("depends_on") and not service.get("links"), "This service requires a reviewed dependency deployment adapter")
        run_id = name + "-" + uuid.uuid4().hex[:12]
        path = self.state / run_id
        path.mkdir(mode=0o700)
        atomic_json(path / "previous-compose.json", previous)  # private: resolved config contains credentials
        self.save(path, {"run": run_id, "repo": str(self.root), "target": name, "kind": "config", "status": "config-open",
                         "baseline_container": live["Id"], "baseline_image": live["Image"], "restore_point": source,
                         "previous_config_hash": live_hash, "previous_saved_config_digest": digest(json.dumps(previous).encode()),
                         "resources": []})
        print(f"Configuration change {run_id} for {name}: restore point recorded from {source}.")
        print(f"Edit {target.project}/{target.compose} or {target.project}/.env if not done yet, then: scripts/saas-ops config-plan {run_id}")

    def config_run(self, run_id, statuses):
        path, receipt, target = self.load(run_id)
        require(receipt.get("kind") == "config", "Not a configuration change run")
        require(receipt["status"] in statuses, f"Configuration change is {receipt['status']}; expected {' or '.join(sorted(statuses))}")
        return path, receipt, target

    def config_live(self, receipt, target):
        live = self.live(target)
        require(live["Id"] == receipt["baseline_container"] and live["Image"] == receipt["baseline_image"],
                "Production changed since config-begin; start a new configuration change")
        return live

    def config_plan(self, run_id):
        path, receipt, target = self.config_run(run_id, {"config-open", "config-planned"})
        self.config_live(receipt, target)
        config, config_hash, full_hash = self.config(target)
        service = config["services"][target.service]
        require(not service.get("depends_on") and not service.get("links"), "This service requires a reviewed dependency deployment adapter")
        require(service.get("container_name") == target.container, f"The service must keep container_name {target.container}")
        previous = json.loads((path / "previous-compose.json").read_text())
        require(digest(json.dumps(previous).encode()) == receipt["previous_saved_config_digest"], "Saved configuration changed")
        if config_hash == receipt["previous_config_hash"]:
            # The hash label is what later builds compare; a change it does not cover could never be recorded.
            require(previous["services"][target.service] == service,
                    "The service changed but Compose reports the same configuration hash; this Compose version cannot track it")
            raise OpsError("The configuration files match the running container; nothing to apply")
        before, after = previous.get("services", {}), config.get("services", {})
        changes = config_changes(before[target.service], service)
        others = sorted(name for name in set(before) | set(after) if name != target.service and before.get(name) != after.get(name))
        top = sorted(key for key in set(previous) | set(config) if key not in {"services", "name"} and previous.get(key) != config.get(key))
        require(top or any("(not applied" not in line for line in changes),
                "Only image, build or pull_policy changed; release code with build, verify and deploy")
        atomic_json(path / "compose.json", config)
        receipt.update(status="config-planned", config_hash=config_hash, config_digest=full_hash,
                       saved_config_digest=digest(json.dumps(config).encode()), changes=changes,
                       other_services_changed=others, top_level_changed=top)
        self.save(path, receipt)
        print(f"Configuration change {run_id}: {target.project}/{target.compose} service {target.service} (container {target.container})")
        print(f"Image kept: {receipt['baseline_image']}; restore point: {receipt['restore_point']}")
        print("Changes (environment values and unlisted fields are never shown):")
        for line in changes:
            print("  " + line)
        if top:
            print("Top-level Compose sections that changed (kept in the release file): " + ", ".join(top))
        if others:
            print(f"Other {target.project} services whose configuration also changed: {', '.join(others)} (each needs its own config change)")
        if receipt["target"] == "cron" and before[target.service].get("command") != service.get("command"):
            print(f"Changing the cron executable requires a paired release: scripts/saas-ops build cron --cron-plan {run_id}")
        else:
            print(f"Next: scripts/saas-ops config-apply {run_id} [--check <read-only check>]")

    def run_check(self, container, check, name):
        """Pipe a check into a running container (production filesystems may be read-only)."""
        self.docker("exec", "--interactive", "--env", "SAAS_TARGET=" + name, container, *CHECK_INTERPRETERS[check.suffix],
                    stdin_text=check.read_text(), timeout=300)

    def config_apply(self, run_id, check=None):
        path, receipt, target = self.config_run(run_id, {"config-planned"})
        self.production_root()
        check = self.check_file(check) if check else None
        live = self.config_live(receipt, target)
        _, config_hash, full_hash = self.config(target)
        require(config_hash == receipt["config_hash"] and full_hash == receipt["config_digest"],
                "Configuration files changed since config-plan; run config-plan again and review it")
        if receipt["target"] == "cron":
            require(json.loads((path / "compose.json").read_text())["services"][target.service].get("command") ==
                    live["Config"]["Cmd"], "Changing the cron executable requires a paired image release")
        image = receipt["baseline_image"]
        # Both release files must be valid before anything is replaced, so a restore can always start.
        self.release_config(path, receipt, target, image, "config")
        self.release_config(path, receipt, target, image, "config-restore", previous=True)
        rollback_tag = "saas-ops/rollback:" + run_id
        self.docker("tag", live["Image"], rollback_tag)
        receipt.update(rollback_tag=rollback_tag, status="config-applying")
        if check:
            saved_check = path / ("config-check" + check.suffix)
            shutil.copyfile(check, saved_check)
            receipt["check_digest"] = digest(saved_check.read_bytes())
        self.save(path, receipt)
        try:
            receipt["applied_container"] = self.replace_container(path, receipt, target, image, "config")
            self.save(path, receipt)
            if check:
                self.run_check(receipt["applied_container"], saved_check, receipt["target"])
                self.readiness(receipt["applied_container"], target, timeout=15, image=image)
            receipt["status"] = "config-applied"
            receipt["applied_at"] = int(time.time())
        except BaseException:
            receipt["status"] = "config-failed"
            with contextlib.suppress(Exception):
                self.save(path, receipt)  # a failed receipt write must not stop the restore
            try:
                receipt["restored_container"] = self.replace_container(path, receipt, target, image, "config-restore", previous=True)
                receipt["status"] = "config-restored"
            except BaseException:
                receipt["status"] = "rollback-failed"
                print(f"Automatic restore failed. Preserve {path} and inspect this target.", file=sys.stderr)
                raise
            print("The previous configuration was restored. The configuration files still hold the new values: "
                  "revert them, or fix them and start a new configuration change.", file=sys.stderr)
            print(f"If the restore failed or was interrupted, retry it with: scripts/saas-ops rollback {run_id}", file=sys.stderr)
            raise
        finally:
            self.save(path, receipt)
        print(f"Applied configuration change {run_id} with the same image. Rollback: scripts/saas-ops rollback {run_id}")

    def config_rollback(self, path, receipt, target):
        """Restore the previous configuration after an apply, or recover an interrupted or failed one.

        Works when the target is stopped or crash-looping, as long as the container is still this run's."""
        require(receipt["status"] in {"config-applied", "config-applying", "config-failed", "rollback-failed"},
                "Only an applied, interrupted or failed configuration change can be rolled back")
        self.production_root()
        container = self.target_container(target)
        require(container is not None, "The target container is missing; inspect the target before recovering it")
        labels = container["Config"].get("Labels") or {}
        ours = (container["Id"] in {receipt.get("applied_container"), receipt["baseline_container"]}
                or labels.get(OWNER + ".config-run") == receipt["run"])
        require(ours and container["Image"] == receipt["baseline_image"], "A newer/external container deployment exists")
        receipt["status"] = "rolling-back"
        self.save(path, receipt)
        try:
            receipt["restored_container"] = self.replace_container(path, receipt, target, receipt["baseline_image"], "config-rollback", previous=True)
            receipt["status"] = "config-rolled-back"
        except BaseException:
            receipt["status"] = "rollback-failed"
            raise
        finally:
            self.save(path, receipt)
        print(f"Rolled back {receipt['run']}. Revert the configuration files too; until then builds of this target refuse the drift.")

    def cleanup(self, run_id):
        path, receipt, target = self.load(run_id)
        self.cleanup_resources(path, receipt)
        # Never delete candidate/rollback images needed by a release.
        if receipt["status"] not in {"deployed", "deploying", "deploy-failed", "rolling-back", "rollback-failed"} and receipt.get("tag"):
            image = self.inspect("image", receipt["tag"], missing=True)
            if image:
                self.owned(image, run_id, "image")
                self.docker("image", "rm", receipt["tag"], capture=True)  # no force; Docker protects in-use images
            # First-install recovery needs the rollback receipt after image cleanup.
            if not (receipt["status"] == "rolled-back" and receipt.get("growth_database")):
                receipt["status"] = "cleaned"
        if receipt["status"] not in {"building", "verifying", "deploying", "rolling-back", "rollback-failed"}:
            # The rust-* directories only exist in runs built while cron compiled Rust workers.
            for name in ("source", "fixtures", "rust-source", "rust-work", "rust-artifacts"):
                directory = path / name
                require(not directory.is_symlink(), "Refusing a symlinked temporary directory")
                if directory.is_dir():
                    shutil.rmtree(directory)
        self.save(path, receipt)
        print(f"Cleaned temporary resources for {run_id}; receipts and rollback artifacts retained")

    def preview(self, name, port, source_dir=None):
        target = TARGETS[name]
        require(bool(target.output), "preview supports site, admin, and docs")
        require(1024 <= port <= 65535, "Preview port must be between 1024 and 65535")
        self.initialize()
        # Copy source so even a project script cannot accidentally use the live output directory.
        with tempfile.TemporaryDirectory(prefix="preview-", dir=self.state) as temp:
            source = Path(temp) / "source"
            self.snapshot(target, source, source_dir)
            run(["npm", "ci"], cwd=source)
            command = ["npm", "run", "dev" if name == "docs" else "start", "--", "--host", "127.0.0.1", "--port", str(port)]
            if name != "docs":
                command += ["--configuration", "development"]
            print(f"Preview http://127.0.0.1:{port}; Ctrl-C stops it and removes its isolated copy.", flush=True)
            process = subprocess.Popen(command, cwd=source, env=clean_env(), start_new_session=True)
            try:
                require(process.wait() == 0, "Preview exited with an error")
            finally:
                try:
                    os.killpg(process.pid, signal.SIGTERM)
                    process.wait(timeout=10)
                except ProcessLookupError:
                    pass
                except subprocess.TimeoutExpired:
                    os.killpg(process.pid, signal.SIGKILL)
                    process.wait()


def main(argv=None):
    parser = argparse.ArgumentParser(description="Explicit, isolated SaaS delivery. No default deploy, bulk target, pull, prune, or arbitrary container names.")
    commands = parser.add_subparsers(dest="command")
    commands.add_parser("growth-init", help="first install only: prepare private growth credentials")
    commands.add_parser("list", help="show fixed target mappings")
    for command in ("plan", "build"):
        sub = commands.add_parser(command)
        sub.add_argument("target", choices=TARGETS)
        if command == "build":
            sub.add_argument("--cron-plan", help="reviewed config-plan ID for the TypeScript to Go cron cutover")
            sub.add_argument("--source-dir", type=Path, help="isolated worktree of this repository; production ownership remains here")
    sub = commands.add_parser("prune", help="remove build files no release among the newest 10 uses")
    sub.add_argument("target", choices=[n for n, t in TARGETS.items() if t.output])
    sub = commands.add_parser("preview")
    sub.add_argument("target", choices=[n for n, t in TARGETS.items() if t.output])
    sub.add_argument("--port", type=int, default=4201)
    sub.add_argument("--source-dir", type=Path)
    sub = commands.add_parser("verify")
    sub.add_argument("run")
    sub.add_argument("--check", required=True, help="behavior script; runs inside candidate container, or against candidate web URL")
    sub.add_argument("--fixtures", type=Path)
    sub.add_argument("--test-env", type=Path, help="JSON test settings; never inherits production .env")
    sub.add_argument("--dependency", action="append", choices=DEPENDENCIES, default=[])
    sub = commands.add_parser("deploy")
    sub.add_argument("run")
    sub.add_argument("--retire-chunk", action="append", default=[], help="site only: withdraw one obsolete hashed JS file, preserving it in the rollback")
    for command in ("status", "rollback", "cleanup"):
        commands.add_parser(command).add_argument("run")
    sub = commands.add_parser("config-begin", help="start a Compose/.env change: record the running configuration as its restore point")
    sub.add_argument("target", choices=[n for n, t in TARGETS.items() if not t.output])
    commands.add_parser("config-plan", help="preview a configuration change; environment values are never shown").add_argument("run")
    sub = commands.add_parser("config-apply", help="recreate the container with its running image and the planned configuration")
    sub.add_argument("run")
    sub.add_argument("--check", help="read-only check run inside the new container; failure restores the previous configuration")
    args = parser.parse_args(argv)
    if not args.command:
        parser.print_help()
        return 0
    ops = Ops()
    if args.command == "list":
        for name, target in TARGETS.items():
            print(f"{name:16} {target.project}/{target.compose} -> {target.service} ({target.container})")
        return 0
    if args.command == "plan":
        target = TARGETS[args.target]
        live, _, _, _ = ops.baseline(target)
        if target.output:
            ops.live_output(target, live)
        details = {"target": args.target, "container": target.container, "project": target.project,
                          "service": target.service, "current_image": live["Image"],
                          "workflow": "build -> verify RUN --check SCRIPT -> deploy RUN",
                          "rollback": "rollback RUN", "bulk_operations": False}
        print(json.dumps(details, indent=2))
        return 0
    if args.command == "preview":
        ops.preview(args.target, args.port, args.source_dir)
        return 0
    with ops.lock():
        if args.command == "growth-init":
            import growth_install
            growth_install.prepare(ops, TARGETS["growth"])
        elif args.command == "status":
            _, receipt, _ = ops.load(args.run)
            print(json.dumps(receipt, indent=2))
        elif args.command == "build":
            if args.cron_plan:
                ops.build(args.target, args.source_dir, cron_plan=args.cron_plan)
            else:
                ops.build(args.target, args.source_dir)
        elif args.command == "verify":
            ops.verify(args.run, args.check, args.fixtures, args.test_env, args.dependency)
        elif args.command == "deploy":
            ops.deploy(args.run, args.retire_chunk)
        elif args.command == "prune":
            ops.prune(args.target)
        elif args.command == "config-begin":
            ops.config_begin(args.target)
        elif args.command == "config-plan":
            ops.config_plan(args.run)
        elif args.command == "config-apply":
            ops.config_apply(args.run, args.check)
        else:
            getattr(ops, args.command)(args.run)
    return 0


if __name__ == "__main__":
    os.umask(0o077)
    def interrupted(signum, frame):
        raise KeyboardInterrupt
    signal.signal(signal.SIGTERM, interrupted)
    try:
        sys.exit(main())
    except (OpsError, ValueError, KeyError, OSError) as exc:
        print(f"Stopped: {exc}", file=sys.stderr)
        sys.exit(1)
    except KeyboardInterrupt:
        print("Interrupted; use cleanup RUN if test resources remain.", file=sys.stderr)
        sys.exit(130)
