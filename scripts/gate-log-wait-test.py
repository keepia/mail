#!/usr/bin/env python3
"""Exercise the real shell log waiter with an isolated synthetic Docker stream."""
import os
from pathlib import Path
import signal
import subprocess
import tempfile
import unittest


class GateLogWaitTest(unittest.TestCase):
    def probe(self, stream, expected):
        script = Path(__file__).resolve().with_name('compose-gate-test.sh')
        with tempfile.TemporaryDirectory(prefix='gate-log-wait-') as directory:
            docker = Path(directory) / 'docker'
            docker.write_text('#!/usr/bin/env python3\nimport os, signal\n' + stream)
            docker.chmod(0o700)
            env = dict(os.environ, PATH=directory + os.pathsep + os.environ['PATH'])
            # Keep timeout in the test's process group so a failed hang guard
            # cleans up the entire synthetic stream, not just its parent shell.
            command = 'source "$1"; timeout() { command timeout --foreground "$@"; }; gate_log_wait synthetic "EXPECTED marker"'
            child = subprocess.Popen(['bash', '-c', command, 'test', str(script)],
                                     env=env, stdout=subprocess.PIPE,
                                     stderr=subprocess.STDOUT, start_new_session=True)
            try:
                output, _ = child.communicate(timeout=5)
            except subprocess.TimeoutExpired:
                os.killpg(child.pid, signal.SIGTERM)
                child.communicate(timeout=5)
                self.fail('log waiter hung on a synthetic stream')
            self.assertEqual(child.returncode, expected, output.decode(errors='replace'))
            return output

    def test_marker_after_lines_in_one_write(self):
        output = self.probe('os.write(1, b"old one\\nold two\\nEXPECTED marker\\n")\nsignal.pause()\n', 0)
        self.assertIn(b'EXPECTED marker', output)

    def test_eof_without_marker(self):
        self.probe('os.write(1, b"unrelated line\\n")\n', 1)

    def test_unterminated_line_is_bounded(self):
        self.probe('os.write(1, b"x" * 70000)\nsignal.pause()\n', 1)


if __name__ == '__main__':
    unittest.main()
