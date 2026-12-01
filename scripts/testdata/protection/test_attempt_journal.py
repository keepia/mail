"""Metadata-only restart identities; no new synthetic mail is dispatched."""
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

ROOT = Path(__file__).resolve().parent


class AttemptJournal(unittest.TestCase):
    def test_retry_restart_and_new_spool(self):
        with tempfile.TemporaryDirectory(prefix="attempt-proof-", dir=os.environ["PROTECTION_SCRATCH"]) as temp:
            def reserve(spool, queue_id):
                result = subprocess.run([sys.executable, str(ROOT / "attempt_journal.py"),
                                         str(Path(temp) / spool), queue_id], text=True,
                                        capture_output=True, check=True, timeout=5)
                return json.loads(result.stdout)
            first = reserve("first", "ABCDE12345")
            self.assertEqual(first, reserve("first", "ABCDE12345"))
            self.assertEqual(len(first["attempt"]), 64)
            second = reserve("first", "ABCDE54321")
            self.assertNotEqual(first["attempt"], second["attempt"])
            self.assertEqual(first["incarnation"], second["incarnation"])
            new_spool = reserve("second", "ABCDE12345")
            self.assertNotEqual(first["attempt"], new_spool["attempt"])
            self.assertNotEqual(first["incarnation"], new_spool["incarnation"])


if __name__ == "__main__":
    unittest.main(verbosity=2)
