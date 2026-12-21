"""One authenticated ciphertext per BSON stream, plus a sealed catalog.

The operator keeps a fresh 32-byte key separately for each snapshot. Credentials
belong in private Database Tools config files, never in the command list.
"""
from contextlib import contextmanager, suppress
import hashlib
import io
import json
import os
import re
import secrets
import stat
import subprocess

from cryptography.hazmat.primitives.ciphers.aead import AESGCM

BLOCK = 4 << 20
DATABASE = "domdimabot"


def private(path, directory=False):
    info = path.lstat()
    kind = stat.S_ISDIR if directory else stat.S_ISREG
    if not kind(info.st_mode) or info.st_uid != os.getuid() or info.st_mode & 0o077:
        raise ValueError("Expected a private owner-only path")


def key_for(path, folder):
    private(path)
    if path.resolve().is_relative_to(folder.resolve()):
        raise ValueError("Keep the key outside the backup")
    data = path.read_bytes()
    if len(data) != 32:
        raise ValueError("Expected a 32-byte backup key")
    return AESGCM(data)


def seal(path, cipher, stream):
    prefix = secrets.token_bytes(8)
    context = b"domdimabot/v1/" + path.name.encode()
    digest = hashlib.sha256()
    with path.open("xb") as file:
        os.fchmod(file.fileno(), 0o600)
        file.write(prefix)
        digest.update(prefix)
        index = 0
        while True:
            data = stream.read(BLOCK)
            # Authenticate an explicit final record so truncation at a block
            # boundary is detected even if the last data block is full.
            length = len(data).to_bytes(4, "big")
            nonce = prefix + index.to_bytes(4, "big")
            block = length + cipher.encrypt(nonce, data, context + length)
            file.write(block)
            digest.update(block)
            if not data:
                break
            index += 1
        file.flush()
        os.fsync(file.fileno())
    return digest.hexdigest()


def unseal(path, cipher):
    private(path)
    context = b"domdimabot/v1/" + path.name.encode()
    with path.open("rb") as file:
        prefix = file.read(8)
        index = 0
        while True:
            length = file.read(4)
            size = int.from_bytes(length, "big")
            if len(prefix) != 8 or len(length) != 4 or size > BLOCK:
                raise ValueError("Invalid snapshot framing")
            nonce = prefix + index.to_bytes(4, "big")
            data = cipher.decrypt(nonce, file.read(size + 16), context + length)
            if not size:
                if file.read(1):
                    raise ValueError("Data after final record")
                return
            yield data
            index += 1


def collections(catalog):
    names = [row["name"] for row in catalog]
    if not names or len(set(names)) != len(names):
        raise ValueError("Invalid collection list")
    for name in names:
        if not re.fullmatch(r"[a-zA-Z0-9_][a-zA-Z0-9_.-]*", name) or name.startswith("system."):
            raise ValueError("Unsupported namespace")
    return names


@contextmanager
def tool(command, *, writing):
    # Never echo Database Tools diagnostics, which may contain a failed row.
    child = subprocess.Popen(command, stdin=subprocess.PIPE if writing else subprocess.DEVNULL,
                             stdout=subprocess.DEVNULL if writing else subprocess.PIPE,
                             stderr=subprocess.DEVNULL)
    pipe = child.stdin if writing else child.stdout
    try:
        yield pipe
        pipe.close()
        if child.wait(timeout=180):
            raise RuntimeError(f"Database Tools exit {child.returncode}, preserve the partial result")
    finally:
        if child.poll() is None:
            child.terminate()
            try:
                child.wait(timeout=3)
            except subprocess.TimeoutExpired:
                child.kill()
                child.wait(timeout=3)
        with suppress(BrokenPipeError):
            pipe.close()


def dump(folder, key, catalog, command):
    names = collections(catalog)
    cipher = key_for(key, folder)
    folder.mkdir(mode=0o700)
    hashes = {}
    for name in names:
        with tool([*command, "--quiet", "--db=" + DATABASE, "--collection=" + name, "--out=-"],
                  writing=False) as stream:
            hashes[name] = seal(folder / (name + ".bson.enc"), cipher, stream)
    manifest = json.dumps(dict(database=DATABASE, catalog=catalog, sha256=hashes)).encode()
    receipt = seal(folder / "manifest.enc", cipher, io.BytesIO(manifest))
    for directory in (folder, folder.parent):
        handle = os.open(directory, os.O_DIRECTORY)
        try:
            os.fsync(handle)
        finally:
            os.close(handle)
    return receipt


def verify(folder, key, receipt):
    private(folder, directory=True)
    cipher = key_for(key, folder)
    manifest = folder / "manifest.enc"
    private(manifest)
    if hashlib.sha256(manifest.read_bytes()).hexdigest() != receipt:
        raise ValueError("Unexpected manifest checksum")
    data = json.loads(b"".join(unseal(manifest, cipher)))
    names = collections(data["catalog"])
    if data["database"] != DATABASE or set(names) != set(data["sha256"]):
        raise ValueError("Unexpected database or collection set")
    expected = {"manifest.enc", *(name + ".bson.enc" for name in names)}
    if {file.name for file in folder.iterdir()} != expected:
        raise ValueError("Incomplete or unexpected backup files")
    for name in names:
        file = folder / (name + ".bson.enc")
        private(file)
        with file.open("rb") as handle:
            if hashlib.file_digest(handle, "sha256").hexdigest() != data["sha256"][name]:
                raise ValueError("BSON file checksum mismatch")
        for _ in unseal(file, cipher):
            pass
    return data["catalog"]


def restore(folder, key, receipt, command, prepare_empty_target, *, scratch=None):
    if scratch is not None and not re.fullmatch(r"saas_lab_[0-9a-f]{24}", scratch):
        raise ValueError("Invalid scratch database")
    # Require the caller to confirm target identity, reject partial DBs and
    # create all collections (including empty ones) before the first insert.
    catalog = verify(folder, key, receipt)
    if prepare_empty_target(catalog) is not True:
        raise RuntimeError("Destination preflight did not pass")
    cipher = key_for(key, folder)
    for name in collections(catalog):
        with tool([*command, "--quiet", "--db=" + (scratch or DATABASE), "--collection=" + name,
                   "--noIndexRestore", "--noOptionsRestore", "--stopOnError", "-"], writing=True) as stream:
            for block in unseal(folder / (name + ".bson.enc"), cipher):
                stream.write(block)
