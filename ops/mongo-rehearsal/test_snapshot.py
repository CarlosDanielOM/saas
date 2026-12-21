import io
import os
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch
from contextlib import nullcontext

from cryptography.exceptions import InvalidTag
import snapshot


class SealedSnapshot(unittest.TestCase):
    def setUp(self):
        work = tempfile.TemporaryDirectory()
        self.addCleanup(work.cleanup)
        self.folder = Path(work.name) / "backup"
        self.key = self.folder.parent / "key"
        self.key.write_bytes(os.urandom(32))
        self.key.chmod(0o600)
        self.catalog = [{"name": "a"}, {"name": "b"}]
        with patch.object(snapshot, "tool", side_effect=lambda *a, **k: nullcontext(io.BytesIO(os.urandom(1024)))):
            self.receipt = snapshot.dump(self.folder, self.key, self.catalog, [])

    def verify(self):
        return snapshot.verify(self.folder, self.key, self.receipt)

    def test_roundtrip(self):
        self.assertEqual(self.verify(), self.catalog)
        with self.assertRaises(RuntimeError):
            snapshot.restore(self.folder, self.key, self.receipt, [], lambda rows: False)
        for size in (0, snapshot.BLOCK, snapshot.BLOCK + 10):
            data = os.urandom(size)
            path = self.folder / str(size)
            cipher = snapshot.key_for(self.key, self.folder)
            snapshot.seal(path, cipher, io.BytesIO(data))
            self.assertEqual(b"".join(snapshot.unseal(path, cipher)), data)
            path.write_bytes(path.read_bytes()[:-20])
            with self.assertRaises(ValueError):
                list(snapshot.unseal(path, cipher))

    def test_tamper(self):
        (self.folder / "b.bson.enc").write_bytes((self.folder / "a.bson.enc").read_bytes())
        with self.assertRaises(ValueError):
            self.verify()

    def test_wrong_key(self):
        self.key.write_bytes(os.urandom(32))
        with self.assertRaises(InvalidTag):
            self.verify()

    def test_permissions(self):
        self.key.chmod(0o644)
        with self.assertRaises(ValueError):
            self.verify()

    def test_scratch_scope(self):
        for name in ("", "domdimabot", "saas_lab_demo", "admin", "local"):
            with self.assertRaises(ValueError):
                snapshot.restore(self.folder, self.key, self.receipt, [], lambda rows: self.fail(), scratch=name)

    def test_excluded(self):
        for name in ("../../outside", "system.users", "system.roles", "x/y"):
            with self.assertRaises(ValueError):
                snapshot.collections([{"name": name}])
