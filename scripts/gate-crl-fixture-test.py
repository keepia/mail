#!/usr/bin/env python3
"""Exercise the actual CRL publisher and pinned log formats without Docker."""
import pathlib
import subprocess
import tempfile
import unittest

HELPER = pathlib.Path(__file__).resolve().with_name("gate-crl-fixture.sh")


class CRLFixtureTest(unittest.TestCase):
    def run_shell(self, command, *args, data=""):
        return subprocess.run(["sh", "-c", '. "$1"; shift; ' + command,
                               "test", str(HELPER), *map(str, args)],
                              input=data, text=True, capture_output=True, timeout=5)

    def test_all_four_publications_replace_readonly_file(self):
        with tempfile.TemporaryDirectory() as directory:
            root = pathlib.Path(directory)
            probe = root / "probe"
            probe.mkdir()
            for case in "ABCD":
                source = root / (case + ".pem")
                source.write_text("synthetic CA/CRL variant " + case)
                result = self.run_shell('gate_crl_publish "$1" "$2"', source, probe)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual((probe / "ca.pem").read_bytes(), source.read_bytes())
                self.assertEqual((probe / "ca.pem").stat().st_mode & 0o777, 0o400)
                self.assertEqual([p.name for p in probe.iterdir()], ["ca.pem"])

    def test_failed_copy_stops_before_dovecot(self):
        with tempfile.TemporaryDirectory() as directory:
            root = pathlib.Path(directory)
            (root / "ca.pem").write_text("previous A")
            # A failing copy must remain failure even if chmod/mv succeed.
            result = self.run_shell('cp() { return 1; }; cmp() { return 0; }; mv() { return 0; }; gate_crl_publish "$1" "$2" && echo START',
                                    root / "ca.pem", root)
            self.assertNotEqual(result.returncode, 0)
            self.assertNotIn("START", result.stdout)
            self.assertEqual((root / "ca.pem").read_text(), "previous A")

    def test_installed_bytes_checked_before_dovecot(self):
        with tempfile.TemporaryDirectory() as directory:
            root = pathlib.Path(directory)
            (root / "source").write_text("variant B")
            (root / "ca.pem").write_text("previous A")
            # A nominally successful but ineffective rename leaves stale bytes.
            result = self.run_shell('mv() { return 0; }; gate_crl_publish "$1" "$2" && echo START',
                                    root / "source", root)
            self.assertNotEqual(result.returncode, 0)
            self.assertNotIn("START", result.stdout)

    def test_per_protocol_store_sessions(self):
        imap = "Nov 16 10:00:00 imap-login: Info: Logged in: user=<probe@example.org>, method=PLAIN, rip=127.0.0.1"
        lmtp = "Nov 16 10:00:00 lmtp(123): Info: Connect from 127.0.0.1"
        for text, want_imap, want_lmtp in [(imap, True, False), (lmtp, False, True),
                                         (imap + "\n" + lmtp, True, True),
                                         ("imap-login: Disconnected: auth failed\nlmtp(123): Info: Disconnected", False, False),
                                         ("", False, False)]:
            for protocol, wanted in [("imap", want_imap), ("lmtp", want_lmtp)]:
                with self.subTest(protocol=protocol, text=text):
                    result = self.run_shell('gate_crl_session "$1"', protocol, data=text+"\n")
                    self.assertEqual(result.returncode == 0, wanted, result.stderr)


if __name__ == "__main__":
    unittest.main()
