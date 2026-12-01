"""Offline compatibility vectors, with a separately compiled upstream oracle."""
import hashlib
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest

from srs_adapter import Adapter, DAY, Defer, bounded

ROOT = Path(__file__).resolve().parent
NOW = 20000 * DAY


class SRS(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        scratch = os.environ["PROTECTION_SCRATCH"]
        cls.temp = tempfile.TemporaryDirectory(prefix="srs-", dir=scratch)
        cls.binary = Path(cls.temp.name) / "reference"
        ref = ROOT / "reference"
        for name, item in json.loads((ref / "manifest.json").read_text()).items():
            if hashlib.sha256((ref / name).read_bytes()).hexdigest() != item["sha256"]:
                raise AssertionError("reference source changed: " + name)
        subprocess.run(["cc", "-O2", "-Wall", "-Wextra", "-I" + str(ref),
                        str(ref / "main.c"), str(ref / "srs2.c"), str(ref / "sha1.c"),
                        "-o", str(cls.binary)], check=True, timeout=30)

    @classmethod
    def tearDownClass(cls):
        cls.temp.cleanup()

    def oracle(self, mode, key, address, domain=None, now=NOW):
        args = [str(self.binary), mode, str(now), key.decode(), address]
        if domain is not None:
            args.append(domain)
        result = subprocess.run(args, text=True, capture_output=True, timeout=5)
        code, value = result.stdout.rstrip("\n").split("\t", 1)
        return int(code), value

    def setUp(self):
        self.a = Adapter("a.test", b"fixture-a", NOW)
        self.b = Adapter("b.test", b"fixture-b", NOW)
        self.c = Adapter("c.test", b"fixture-c", NOW)

    def test_independent_vectors(self):
        for sender in ("a@o.test", "MiXeD@Example.test", "plus+tag@o.test", "equals=x@o.test"):
            with self.subTest(sender=sender):
                forward = self.a.forward(sender, NOW)
                self.assertEqual((0, forward), self.oracle("forward", b"fixture-a", sender, "a.test"))
                self.assertEqual((0, sender), self.oracle("reverse", b"fixture-a", forward))
                self.assertEqual(sender, self.a.reverse(forward, NOW))
        self.assertEqual("SRS0=zbXfIZn1BQFN=RA=o.test=a@a.test", self.a.forward("a@o.test", NOW))

    def test_two_forwarders_and_repeated_forward(self):
        first = self.a.forward("a@o.test", NOW)
        second = self.b.forward(first, NOW)
        third = self.c.forward(second, NOW)
        self.assertEqual((0, second), self.oracle("forward", b"fixture-b", first, "b.test"))
        self.assertEqual((0, third), self.oracle("forward", b"fixture-c", second, "c.test"))
        self.assertEqual(len(second), len(third))
        for adapter, encoded, key in ((self.b, second, b"fixture-b"), (self.c, third, b"fixture-c")):
            self.assertEqual(first, adapter.reverse(encoded, NOW))
            self.assertEqual((0, first), self.oracle("reverse", key, encoded))
        self.assertEqual("a@o.test", self.a.reverse(self.b.reverse(second, NOW), NOW))

    def test_foreign_separators(self):
        first = self.a.forward("a@o.test", NOW)
        for sep in "=+-":
            encoded = first[:4] + sep + first[5:]
            self.assertEqual("a@o.test", self.a.reverse(encoded, NOW))
            second = self.b.forward(encoded, NOW)
            self.assertEqual((0, second), self.oracle("forward", b"fixture-b", encoded, "b.test"))
            self.assertEqual(encoded, self.b.reverse(second, NOW))

    def test_age_and_modular_wrap(self):
        for day in (1023, 20000):
            start = day * DAY
            adapter = Adapter("a.test", b"fixture-a", start)
            encoded = adapter.forward("a@o.test", start)
            self.assertEqual("a@o.test", adapter.reverse(encoded, start + 21 * DAY))
            with self.assertRaises(Defer):
                adapter.reverse(encoded, start + 22 * DAY)
            self.assertNotEqual(0, self.oracle("reverse", b"fixture-a", encoded, now=start + 22 * DAY)[0])

    def test_inner_age_is_additional_policy(self):
        first = self.a.forward("a@o.test", NOW)
        later = NOW + 22 * DAY
        current = Adapter("b.test", b"fixture-b", later)
        second = current.forward(first, later)
        # The pinned reference accepts an authenticated SRS1 outer wrapper;
        # the parent adds required validation of the retained inner age.
        self.assertEqual((0, first), self.oracle("reverse", b"fixture-b", second, now=later))
        with self.assertRaises(Defer):
            current.reverse(second, later)

    def test_rotation_previous_retired_and_stale(self):
        old = self.a.forward("a@o.test", NOW)
        new = Adapter("a.test", b"fixture-new", NOW + DAY, b"fixture-a", NOW + DAY)
        self.assertEqual("a@o.test", new.reverse(old, NOW + DAY))
        fresh = new.forward("a@o.test", NOW + DAY)
        self.assertEqual("a@o.test", new.reverse(fresh, NOW + DAY))
        retired = Adapter("a.test", b"fixture-new", NOW + DAY)
        with self.assertRaises(Defer):
            retired.reverse(old, NOW + DAY)
        with self.assertRaises(Defer):
            self.a.forward("a@o.test", NOW + 30 * DAY)
        self.assertEqual([b"fixture-new"], new.keys(NOW + 23 * DAY))

    def test_null_and_local_copy(self):
        self.assertEqual("", self.a.forward("", NOW))
        recipients = [("local@a.test", True), ("remote@b.test", False)]
        result = self.a.split_delivery("a@o.test", recipients, NOW)
        self.assertEqual("a@o.test", result[0][1])
        self.assertEqual(self.a.forward("a@o.test", NOW), result[1][1])
        self.assertEqual([(r, "") for r, _ in recipients], self.a.split_delivery("", recipients, NOW))

    def test_exact_lengths_and_atomic_preflight(self):
        bounded("a" * 64 + "@o.test")
        with self.assertRaises(Defer):
            bounded("a" * 65 + "@o.test")
        domain = ".".join(("a" * 63, "b" * 63, "c" * 63))
        bounded("a" * 62 + "@" + domain)  # Exactly 254 octets.
        with self.assertRaises(Defer):
            bounded("a" * 63 + "@" + domain)
        with self.assertRaises(Defer):
            self.a.split_delivery("a" * 64 + "@o.test", [("l@a.test", True), ("r@b.test", False)], NOW)

    def test_own_hash_and_domain_negatives(self):
        encoded = self.a.forward("a@o.test", NOW)
        for bad in (encoded[:5] + encoded[6:], encoded[:5] + "A" + encoded[6:], encoded.replace("@a.test", "@foreign.test")):
            with self.subTest(address=bad), self.assertRaises(Defer):
                self.a.reverse(bad, NOW)


if __name__ == "__main__":
    unittest.main(verbosity=2)
