import unittest
from metrics_config import render


class MetricsConfig(unittest.TestCase):
    old = b"MONGO_METRICS_URI=mongodb://observability_monitor:" + b"a"*64 + b"@mongodb:27017/domdimabot?authSource=admin\n"
    new = b"b"*64

    def test_scoped(self):
        data = b"DATABASE_URL=unchanged\n" + self.old + b"REDIS_URL=unchanged"
        result = render(data, self.new)
        self.assertEqual(result.splitlines()[::2], data.splitlines()[::2])
        self.assertIn(self.new + b"@10.10.0.21:27017/domdimabot?authSource=admin&replicaSet=rs0&tls=true&tlsCAFile=/run/secrets/mongo-ca.pem", result)
        self.assertNotIn(b"a"*64, result)
        with self.assertRaises(ValueError):
            render(result, self.new)

    def test_private(self):
        result = render(self.old, self.new, private_network=True)
        self.assertTrue(result.endswith(b"@10.10.0.21:27017/domdimabot?authSource=admin&replicaSet=rs0\n"))

    def test_refusals(self):
        for env in (b"", self.old * 2, self.old.replace(b"domdimabot", b"admin"), self.old.replace(b"mongodb:", b"other:")):
            with self.assertRaises(ValueError):
                render(env, self.new)
        for password in (b"", b"a"*64, self.new + b"\n", b"$"*64):
            with self.assertRaises(ValueError):
                render(self.old, password)
