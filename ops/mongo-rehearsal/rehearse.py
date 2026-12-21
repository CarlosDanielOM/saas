"""Synthetic ONLY. No published ports, mounts, inherited client settings or live DB path.
See ops/mongodb-migration.md for scope. Run under the host resource caps.
"""
import argparse
import base64
import hashlib
import json
import os
import re
import sys
from pathlib import Path
import secrets
import signal
import subprocess as sp
import tarfile
import snapshot
import tempfile
import time
from contextlib import contextmanager, nullcontext

from cryptography.hazmat.primitives.ciphers.aead import AESGCM

HERE = Path(__file__).resolve().parent
SOURCE = "mongo@sha256:9690b268c50317b2988a7f84f514a2cdcf4de6836e12c295b48f3a203731fce1"
DEST = "mongo@sha256:0c0ec178e3a3af9a3ba1d4364102eb8473e5498d9b1e54c2b458a3d1585834df"
TOOLS = "mongodb-database-tools-ubuntu2404-x86_64-100.20.1"
DIGEST = "20f43dcaa37f5a4841ac5a91da685a488a5ebbd81113c018e25a6b544cc350ea"
DOCKER = ["docker", "--host=unix:///var/run/docker.sock"]
DB = "domdimabot"


def docker(*args, data=None):
    return sp.run([*DOCKER, *args], input=data, stdout=sp.PIPE, check=True, timeout=600).stdout.strip()


@contextmanager
def phase(name):
    start = time.monotonic()
    yield
    print(name, round(time.monotonic() - start, 2), "s", flush=True)


@contextmanager
def sandbox(image, network, memory):
    # All three participants share one loopback-only namespace.
    cid = docker("run", "-d", "--pull=never", "--network", network, "--memory", memory,
                 "--memory-swap", memory, "--cpus=1.5", "--pids-limit=384",
                 "--security-opt=no-new-privileges", "--label", "saas.mongo-rehearsal=synthetic",
                 "--entrypoint", "sleep", image, "1800").decode()
    try:
        yield cid
    finally:
        docker("rm", "--force", "--volumes", cid)


def credentials(folder, scratch):
    def openssl(*args):
        sp.run(["openssl", *args], cwd=folder, check=True, stderr=sp.PIPE)
    common = ["-nodes", "-newkey", "rsa:2048"]
    openssl("req", "-x509", *common, "-days", "1", "-subj", "/CN=labCA",
            "-keyout", "ca.key", "-out", "ca.pem")
    openssl("req", "-new", *common, "-subj", "/CN=localhost", "-keyout", "node.key", "-out", "csr")
    (folder / "extensions").write_text("subjectAltName=DNS:localhost,IP:127.0.0.1\n")
    openssl("x509", "-req", "-in", "csr", "-CA", "ca.pem", "-CAkey", "ca.key",
            "-days", "1", "-extfile", "extensions", "-out", "node.crt")
    (folder / "node.pem").write_bytes((folder / "node.key").read_bytes() + (folder / "node.crt").read_bytes())
    (folder / "keyfile").write_bytes(base64.b64encode(secrets.token_bytes(64)))
    users = {u: secrets.token_hex(24) for u in ("root", "app", "monitor", "loader", "snapshot", "sourceAdmin")}
    users.update(scratch)
    (folder / "users.json").write_text(json.dumps(users))
    (folder / "dump.yml").write_text("password: " + json.dumps(users["snapshot"]) + "\n")
    (folder / "restore.yml").write_text("password: " + json.dumps(users["loader"]) + "\n")


def backup(cid, folder):
    # Transport independent BSON files in authenticated chunks. The key exists
    # only for this run. No plaintext on the host, no Mongo archive format.
    seal = AESGCM(AESGCM.generate_key(256))
    path = folder / "backup.enc"
    checksum = hashlib.sha256()
    count = 0
    with sp.Popen([*DOCKER, "cp", cid + ":/tmp/dump/.", "-"], stdout=sp.PIPE) as stream, path.open("xb") as out:
        while block := stream.stdout.read(4 << 20):
            nonce = count.to_bytes(12, "big")
            ciphertext = seal.encrypt(nonce, block, None)
            checksum.update(ciphertext)
            out.write(ciphertext)
            count += 1
        if stream.wait() or not count:
            raise RuntimeError("Backup failed")
        out.flush()
        os.fsync(out.fileno())
    with path.open("rb") as f:
        if hashlib.file_digest(f, "sha256").digest() != checksum.digest():
            raise RuntimeError("Checksum mismatch")
    docker("exec", cid, "mkdir", "/tmp/recovered")
    with sp.Popen([*DOCKER, "cp", "-", cid + ":/tmp/recovered"], stdin=sp.PIPE) as stream, path.open("rb") as f:
        for i in range(count):
            stream.stdin.write(seal.decrypt(i.to_bytes(12, "big"), f.read((4 << 20) + 16), None))
        stream.stdin.close()
        if stream.wait() or f.read(1):
            raise RuntimeError("Backup recovery failed")
    print("Encrypted bytes", path.stat().st_size, flush=True)


def run(args, folder):
    scratch = {}
    if args.scratch:
        scratch = json.load(sys.stdin)
        if (args.same_version or not args.stream or set(scratch) != {"scratch", "loader", "app", "monitor"}
                or not re.fullmatch(r"saas_lab_[0-9a-f]{24}", scratch["scratch"])
                or not all(re.fullmatch(r"[a-f0-9]{48}", scratch[k]) for k in ("loader", "app", "monitor"))):
            raise ValueError("Invalid disposable target")
    credentials(folder, scratch)
    with args.tools.open("rb") as f:
        if hashlib.file_digest(f, "sha256").hexdigest() != DIGEST:
            raise ValueError("Wrong tools archive")
    with tarfile.open(args.tools) as archive:
        for tool in ("mongodump", "mongorestore"):
            (folder / tool).write_bytes(archive.extractfile(f"{TOOLS}/bin/{tool}").read())
            (folder / tool).chmod(0o700)
    image = docker("inspect", "--type=container", "--format={{.Image}}", "dima-server").decode()
    print("Disposable client from", image, flush=True)
    with sandbox(SOURCE, "bridge" if scratch else "none", "2g") as src, \
            (nullcontext(src) if scratch else sandbox(SOURCE if args.same_version else DEST, "container:" + src, "2500m")) as dst, \
            sandbox(image, "container:" + src, "1g") as node:
        for file in ("node.pem", "ca.pem", "keyfile", "dump.yml", "restore.yml", "mongodump", "mongorestore"):
            docker("cp", str(folder / file), dst + ":/tmp/")
        for file in (folder / "ca.pem", folder / "users.json", args.catalog, HERE / "lab.mjs", args.go_probe):
            docker("cp", str(file), node + ":/app/" + ("catalog.json" if file == args.catalog else file.name))
        common = ["mongod", "--bind_ip", "127.0.0.1" if scratch else "0.0.0.0", "--wiredTigerCacheSizeGB", "0.5",
                  "--logpath", "/tmp/mongod.log", "--fork"]
        docker("exec", src, *common, "--auth", "--setParameter", "ttlMonitorSleepSecs=1")
        if not scratch:
            try:
                docker("exec", dst, *common, "--port", "27018", "--setParameter", "ttlMonitorSleepSecs=1",
                       "--replSet", "rs0", "--oplogSize", "1536",
                       "--keyFile", "/tmp/keyfile", "--tlsMode", "requireTLS", "--tlsCertificateKeyFile",
                       "/tmp/node.pem", "--tlsCAFile", "/tmp/ca.pem", "--tlsAllowConnectionsWithoutCertificates")
            except sp.CalledProcessError as e:
                if b"SERVER-121912" in e.output:
                    raise RuntimeError("Kernel incompatible with MongoDB (SERVER-121912)") from None
                raise

        def lab(action):
            with phase(action):
                print(docker("exec", node, "node", "lab.mjs", action,
                             "full" if args.full else "small", "8.2.6" if args.same_version else "9.0.8").decode(), flush=True)

        def restore(database, partial=False):
            # One file per invocation. Never pass a dump directory or metadata.
            docker("exec", dst, "sh", "-ec", """
              db=$1
              mode=$2
              set -- /tmp/recovered/domdimabot/*.bson
              test "$#" -eq 131
              if test "$mode" = partial; then set -- /tmp/recovered/domdimabot/activity_logs.bson; fi
              for file do
                name=${file##*/}
                /tmp/mongorestore --quiet --host=localhost --port=27018 --ssl --sslCAFile=/tmp/ca.pem \
                  --username=loader --authenticationDatabase=admin --config=/tmp/restore.yml \
                  --noIndexRestore --noOptionsRestore --stopOnError --db="$db" --collection="${name%.bson}" "$file"
              done
            """, "restore", database, "partial" if partial else "full")

        lab("init")
        lab("seed")
        if args.stream:
            # The synthetic source is always on loopback. Only the explicit
            # scratch test has an external NIC and ephemeral destination login.
            root = folder / "sealed"
            key = folder / "recovery.key"
            key.write_bytes(secrets.token_bytes(32))
            catalog = json.loads(args.catalog.read_text())
            if not args.full:
                for c in catalog:
                    c["count"] = min(10, c["count"])
            dump_cmd = [*DOCKER, "exec", dst, "/tmp/mongodump", "--host=127.0.0.1",
                        "--config=/tmp/dump.yml", "--username=snapshot", "--authenticationDatabase=admin"]
            load_cmd = [*DOCKER, "exec", "-i", dst, "/tmp/mongorestore", "--host=localhost",
                        "--port=27018", "--ssl", "--sslCAFile=/tmp/ca.pem", "--username=loader",
                        "--authenticationDatabase=admin", "--config=/tmp/restore.yml"]

            if scratch:
                load_cmd = [*DOCKER, "exec", "-i", src, "/tmp/mongorestore", "--host=rs0/10.10.0.21:27017",
                            "--username=" + scratch["scratch"] + "_loader",
                            "--authenticationDatabase=admin", "--config=/tmp/restore.yml"]

            def prepare(manifest):
                if catalog != manifest:
                    return False
                if scratch:
                    lab("prepare-stream")
                    return True
                # Exercise a failed restart in a separate disposable database.
                def partial():
                    cmd = [*load_cmd, "--quiet", "--db=interrupted", "--collection=activity_logs",
                           "--noIndexRestore", "--noOptionsRestore", "--stopOnError", "-"]
                    cipher = snapshot.key_for(key, root)
                    with snapshot.tool(cmd, writing=True) as pipe:
                        for chunk in snapshot.unseal(root / "activity_logs.bson.enc", cipher):
                            pipe.write(chunk)
                partial()
                try:
                    partial()
                except (RuntimeError, BrokenPipeError):
                    print("Duplicate stream rejected in disposable database", flush=True)
                else:
                    raise RuntimeError("Duplicate import did not stop")
                lab("prepare-stream")
                return True

            lab("pause-expiry")
            try:
                lab("baseline")
                with phase("stream and seal"):
                    receipt = snapshot.dump(root, key, catalog, dump_cmd)
                with phase("validate and load"):
                    snapshot.restore(root, key, receipt, load_cmd, prepare, scratch=scratch.get("scratch"))
                lab("compare-stream")
            finally:
                if not isinstance(sys.exc_info()[1], SystemExit):
                    lab("resume-expiry")
        else:
            lab("pause-expiry")
            lab("lock")
            try:
                with phase("dump"):
                    docker("exec", dst, "/tmp/mongodump", "--quiet", "--host=127.0.0.1", "--port=27017",
                           "--config=/tmp/dump.yml", "--username=snapshot", "--authenticationDatabase=admin",
                           "--db=" + DB, "--out=/tmp/dump", "--numParallelCollections=1")
                    docker("exec", dst, "sh", "-ec", "unlink /tmp/dump/prelude.json 2>/dev/null || true; "
                           "for f in /tmp/dump/domdimabot/*.metadata.json; do unlink \"$f\"; done")
                with phase("encrypt, checksum, recover"):
                    backup(dst, folder)
                restore("interrupted", True)
                try:
                    restore("interrupted", True)
                except sp.CalledProcessError:
                    print("Restore into duplicate fixture failed as expected", flush=True)
                else:
                    raise RuntimeError("Duplicate import did not stop")
                lab("prepare")
                with phase("restore"):
                    restore(DB)
                lab("compare")
            finally:
                lab("unlock")
        lab("activate")
        with phase("Go driver and index bootstrap"):
            docker("exec", node, "./" + args.go_probe.name)
        lab("clients")
        if scratch:
            analytics = docker("inspect", "--type=container", "--format={{.Image}}", "dima-analytics").decode()
            with phase("analytics"), sandbox(analytics, "bridge", "384m") as collector:
                login = {k: scratch[k] for k in ("scratch", "monitor")}
                docker("cp", str(HERE / "analytics.mjs"), collector + ":/app/")
                print(docker("exec", "-i", collector, "node", "analytics.mjs",
                             data=json.dumps(login).encode()).decode(), flush=True)


if __name__ == "__main__":
    os.umask(0o077)
    def interrupt(*_):
        signal.signal(signal.SIGTERM, signal.SIG_IGN)
        signal.signal(signal.SIGINT, signal.SIG_IGN)
        sys.exit(1)
    signal.signal(signal.SIGTERM, interrupt)
    signal.signal(signal.SIGINT, interrupt)
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ("catalog", "tools", "go-probe"):
        parser.add_argument("--" + name, type=Path, required=True)
    parser.add_argument("--scratch", action="store_true", help=argparse.SUPPRESS)
    parser.add_argument("--same-version", action="store_true", help="8.2.6 control only, no migration proof")
    parser.add_argument("--stream", action="store_true", help="test per-collection recovery without global write lock")
    parser.add_argument("--full", action="store_true")
    with tempfile.TemporaryDirectory(dir=Path.home() / ".local/state", prefix="mongo-lab-") as work:
        run(parser.parse_args(), Path(work))
