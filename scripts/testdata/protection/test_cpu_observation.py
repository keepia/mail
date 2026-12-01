"""Synthetic cpu.stat parser/delta cases; no native measurement is claimed."""
import unittest

from cpu_observation import COUNTERS, FIELDS, PREFIX, interval, pair, snapshot


def wire(values):
    return PREFIX + " ".join(name + "=" + str(values[name]) for name in FIELDS)


class CPUObservation(unittest.TestCase):
    def setUp(self):
        self.start = dict(zip(FIELDS, (10000000, 1000, 600, 400, 20, 1, 5000)))
        self.end = dict(zip(FIELDS, (12000000, 251000, 200600, 50400, 40, 3, 45000)))

    def test_snapshot_validation(self):
        self.assertEqual(snapshot(wire(self.start)), self.start)
        self.assertEqual(snapshot(wire(dict.fromkeys(FIELDS, 0))), dict.fromkeys(FIELDS, 0))
        for field in FIELDS:
            with self.subTest(missing=field), self.assertRaisesRegex(ValueError, "missing CPU fields"):
                snapshot(PREFIX + " ".join(k + "=" + str(v) for k, v in self.start.items() if k != field))
        for value in ("-1", "1.5", "true", "١", str(2**64)):
            with self.subTest(value=value), self.assertRaises(ValueError):
                snapshot(wire(self.start).replace("usage_usec=1000", "usage_usec=" + value))
        for invalid in ("wrong-prefix " + wire(self.start), wire(self.start) + " usage_usec=1",
                        wire(self.start) + " unknown=1", PREFIX + "x" * 4096):
            with self.subTest(invalid=invalid[:100]), self.assertRaises(ValueError):
                snapshot(invalid)

    def test_interval_and_restart_validation(self):
        observed = interval(self.start, self.end)
        self.assertEqual(observed["start"], self.start)
        self.assertEqual(observed["end"], self.end)
        self.assertEqual(observed["elapsed_usec"], 2000000)
        self.assertEqual(observed["delta"], dict(zip(COUNTERS, (250000, 200000, 50000, 20, 2, 40000))))
        self.assertEqual(observed["mean_cores"], 0.125)
        self.assertEqual(observed["clock_resolution_usec"], 10000)
        zero = interval(self.start, self.start)
        self.assertEqual(zero["elapsed_usec"], 0)
        self.assertIsNone(zero["mean_cores"])
        self.assertEqual(zero["delta"], dict.fromkeys(COUNTERS, 0))
        for field in FIELDS:
            reset = {**self.end, field: self.start[field] - 1}
            with self.subTest(reset=field), self.assertRaisesRegex(ValueError, "went backwards"):
                interval(self.start, reset)

    def test_process_log_pairs(self):
        lines = wire(self.start) + "\n" + wire(self.end) + "\n"
        self.assertEqual(pair("daemon output\n" + lines + "other output\n"), (self.start, self.end))
        for invalid in ("", wire(self.start), lines + wire(self.end)):
            with self.subTest(invalid=invalid[:100]), self.assertRaisesRegex(ValueError, "exactly two"):
                pair(invalid)


if __name__ == "__main__":
    unittest.main(verbosity=2)
