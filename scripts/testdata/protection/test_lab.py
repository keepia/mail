"""Bounded startup mounts and cleanup failures use the real lab handlers."""
import json
import os
import subprocess
import tempfile
import unittest
from unittest.mock import patch

from lab import Lab, PINS, ROOT


class Start(unittest.TestCase):
    def test_image_volumes_remain_bounded_tmpfs(self):
        cases = (
            ("missing", {}, []),
            ("null", {"Volumes": None}, []),
            ("empty", {"Volumes": {}}, []),
            ("declared", {"Volumes": {"/data": {}, "/var/lib/fixture": {}}},
             ["/data:rw,size=16m,mode=1777", "/var/lib/fixture:rw,size=16m,mode=1777"]),
        )
        image_id = "sha256:" + "1" * 64
        for native in (False, True):
            for label, config, volumes in cases:
                with self.subTest(native=native, volumes=label), tempfile.TemporaryDirectory(
                        prefix="start-proof-", dir=os.environ["PROTECTION_SCRATCH"]) as scratch:
                    lab = Lab(scratch, {}, native=native)
                    commands = []

                    def command(argv, **kwargs):
                        commands.append(argv)
                        if len(commands) == 1:
                            self.assertEqual(argv, ["docker", "image", "inspect", PINS["valkey"]])
                            output = json.dumps([{"Id": image_id, "Config": {"User": "", **config}}])
                        else:
                            self.assertEqual(argv[:3], ["docker", "run", "-d"])
                            output = "synthetic-container-id\n"
                        return subprocess.CompletedProcess(argv, 0, output, "")

                    # Simulate only Docker transport; image JSON decoding and
                    # startup argument construction both run unmodified.
                    with patch.object(lab, "command", side_effect=command):
                        name = lab.start("valkey", ["valkey-server", "--port", "6379"])
                    self.assertEqual(len(commands), 2)
                    self.assertEqual(lab.containers, [name])
                    self.assertEqual(lab.roles, {name: "valkey"})
                    run = commands[1]
                    tmpfs = [run[i + 1] for i, value in enumerate(run) if value == "--tmpfs"]
                    self.assertEqual(tmpfs, ["/tmp:rw,size=16m,mode=1777",
                                             "/run:rw,size=4m,mode=1777", *volumes])
                    self.assertIn("--read-only", run)
                    for option, value in (("--pull", "never"), ("--network", "none"),
                                          ("--cap-drop", "ALL"), ("--security-opt", "no-new-privileges"),
                                          ("--memory", "256m"), ("--memory-swap", "256m"),
                                          ("--cpus", "2"), ("--pids-limit", "64"), ("--user", "999:999")):
                        self.assertEqual(run[run.index(option) + 1], value)
                    mounts = [run[i + 1] for i, value in enumerate(run) if value == "--mount"]
                    self.assertEqual(mounts, [f"type=bind,src={ROOT},dst=/fixture,readonly"] if native else [])
                    expected = (["/bin/sh", image_id, "/fixture/native-start.sh", "valkey",
                                 "268435456", "999", "valkey-server"] if native else ["valkey-server", image_id])
                    self.assertEqual(run[run.index("--entrypoint") + 1:], [*expected, "--port", "6379"])


class Cleanup(unittest.TestCase):
    def test_removal_failure_preserves_remaining_cleanup(self):
        for failure in ("exit", "exception"):
            with self.subTest(failure=failure), tempfile.TemporaryDirectory(
                    prefix="cleanup-proof-", dir=os.environ["PROTECTION_SCRATCH"]) as scratch:
                lab = Lab(scratch, {})
                lab.containers = ["fixture-last", "fixture-failed"]
                removals = []

                def command(argv, **kwargs):
                    if argv[:2] == ["docker", "rm"]:
                        self.assertFalse(kwargs["check"])
                        removals.append(argv[-1])
                        if argv[-1] == "fixture-failed":
                            if failure == "exception":
                                raise subprocess.TimeoutExpired(argv, 1)
                            return subprocess.CompletedProcess(argv, 23, "", "synthetic removal failure")
                    return subprocess.CompletedProcess(argv, 0, "", "")

                # Only the command transport is simulated. The real close
                # implementation must propagate the failure after cleanup.
                with patch.object(lab, "command", side_effect=command):
                    with self.assertRaisesRegex(RuntimeError, "fixture-failed: removal failed"):
                        lab.close()
                self.assertEqual(removals, ["fixture-failed", "fixture-last"])


if __name__ == "__main__":
    unittest.main(verbosity=2)
