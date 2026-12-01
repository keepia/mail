"""Deterministic protocol readiness; loopback only, no mail or Docker dispatch."""
from contextlib import ExitStack
import json
import os
from pathlib import Path
import socket
import struct
import subprocess
import tempfile
import threading
import unittest
from unittest.mock import Mock, patch

import client
import gate_lab
from lab import Lab


OPTIONS = b"O" + struct.pack("!III", 6, 0x1ff, 0)


class DelayedProxy:
    """Bind without listening, then start on the first observed refusal."""
    def __init__(self):
        self.listener = socket.socket()
        self.listener.bind(("127.0.0.1", 0))
        self.listener.settimeout(2)
        self.address = self.listener.getsockname()
        self.thread = None
        self.errors = []
        self.commands = []

    def start(self):
        self.listener.listen(1)
        self.thread = threading.Thread(target=self.serve, daemon=True)
        self.thread.start()

    def serve(self):
        try:
            with self.listener.accept()[0] as sock:
                sock.settimeout(2)

                def exact(size):
                    result = b""
                    while len(result) < size:
                        part = sock.recv(size - len(result))
                        if not part:
                            raise EOFError("probe closed before negotiation/quit")
                        result += part
                    return result

                size = struct.unpack("!I", exact(4))[0]
                assert size == 13, size
                self.commands.append(exact(size))
                sock.sendall(struct.pack("!I", 13) + OPTIONS)
                size = struct.unpack("!I", exact(4))[0]
                assert size == 1, size
                self.commands.append(exact(size))
                assert sock.recv(1) == b"", "probe did not close"
        except Exception as error:
            self.errors.append(error)

    def close(self):
        self.listener.close()
        if self.thread:
            self.thread.join(timeout=3)
            assert not self.thread.is_alive(), "bounded proxy fixture failed to exit"
        assert not self.errors, self.errors


class Harness:
    """Real gate orchestration/wait/ledger; simulated container transport."""
    def __init__(self, scratch, probe, *, forward=True):
        self.lab = Lab(scratch, {"olefy": "sha256:" + "1" * 64})
        self.probe = probe
        self.forward = forward
        self.gates = {}
        self.ready = set()
        self.sent = []
        self.attempts = []
        self.names = []

    def start(self, role, *args, **kwargs):
        name = role + str(len(self.names))
        self.names.append(name)
        if role == "gate":
            self.gates[name] = []
        return name

    def command(self, argv, **kwargs):
        output = ""
        if argv[:2] == ["docker", "logs"]:
            output = "\n".join(json.dumps(row) for row in self.gates[argv[2]])
        else:
            assert argv[0] == "openssl", argv
        return subprocess.CompletedProcess(argv, 0, output, "")

    def forwarded(self, family):
        for rows in self.gates.values():
            rows.append({"event": "authenticated-forward", "family": family})

    def execute(self, name, argv, **kwargs):
        mode = argv[2]
        family = int(argv[-1]) if "--family" in argv else 4
        if mode == "ping":
            # The old worker-only wait is already successful while the proxy
            # listeners deliberately have not started.
            return subprocess.CompletedProcess(argv, 0, '{"body": "pong"}', "")
        if mode == "gate-ping":
            self.attempts.append(family)
            try:
                result = self.probe(family)
            except (OSError, ValueError, EOFError) as error:
                return subprocess.CompletedProcess(argv, 1, "", str(error))
            self.ready.add(family)
            self.forwarded(family)  # Readiness traffic is not mail evidence.
        else:
            assert mode == "milter", argv
            assert self.ready == {4, 6}, ("mail before both paths ready", self.ready)
            assert family not in self.sent, "mail dispatch must not be retried"
            self.sent.append(family)
            if self.forward:
                self.forwarded(family)
            result = {"terminal": "a"}
        return subprocess.CompletedProcess(argv, 0, json.dumps(result), "")

    def run(self):
        with patch.object(self.lab, "start", side_effect=self.start), \
                patch.object(self.lab, "image", return_value={"Id": "sha256:" + "2" * 64}), \
                patch.object(self.lab, "command", side_effect=self.command), \
                patch.object(self.lab, "execute", side_effect=self.execute):
            return gate_lab.run(self.lab)


class GateReadiness(unittest.TestCase):
    def test_delayed_proxy_precedes_dispatch_for_both_families(self):
        with ExitStack() as stack:
            scratch = stack.enter_context(tempfile.TemporaryDirectory(
                prefix="gate-delay-", dir=os.environ["PROTECTION_SCRATCH"]))
            proxies = {family: DelayedProxy() for family in (4, 6)}
            for proxy in proxies.values():
                stack.callback(proxy.close)
            connect = socket.create_connection
            refused = []
            gated_pings = []

            def connection(address, timeout):
                host, port = address
                self.assertEqual(port, 11332)
                self.assertEqual(timeout, 1)
                family = {"127.0.0.1": 4, "::1": 6}[host]
                proxy = proxies[family]
                try:
                    # Two independent loopback listeners model both families;
                    # host-family routing is asserted, not native IPv6 support.
                    return connect(proxy.address, timeout=timeout)
                except ConnectionRefusedError:
                    self.assertIsNone(proxy.thread)
                    refused.append(family)
                    proxy.start()
                    raise

            def http(path, **kwargs):
                self.assertEqual(path, "/ping")
                self.assertEqual(kwargs, {"family": kwargs["family"], "port": 13334, "timeout": 1})
                self.assertIn(kwargs["family"], (4, 6))
                gated_pings.append(kwargs["family"])
                return {"status": 200, "body": "pong\r\n"}

            harness = Harness(scratch, client.gate_ping)
            with patch.object(client.socket, "create_connection", side_effect=connection), \
                    patch.object(client, "http", side_effect=http):
                self.assertEqual(harness.run()["result"], "PASS")
            self.assertEqual(refused, [4, 6])
            self.assertEqual(harness.attempts, [4, 4, 6, 6])
            self.assertEqual(gated_pings, [4, 6])
            self.assertEqual(harness.sent, [4, 6])
            self.assertEqual(len((Path(scratch) / "messages.jsonl").read_text().splitlines()), 2)
            for proxy in proxies.values():
                proxy.thread.join(timeout=3)
                self.assertEqual(proxy.commands, [b"O" + struct.pack("!III", 6, 0x1ff, 0xfffff), b"Q"])

    def test_protocol_validation_and_socket_cleanup(self):
        cases = [struct.pack("!I", 13) + OPTIONS,
                 struct.pack("!I", 14), b"", struct.pack("!I", 13) + b"O",
                 struct.pack("!I", 13) + b"X" + OPTIONS[1:],
                 struct.pack("!I", 13) + b"O" + struct.pack("!III", 5, 0x1ff, 0),
                 struct.pack("!I", 13) + b"O" + struct.pack("!III", 6, 0x1ff, 0x10),
                 struct.pack("!I", 13) + b"O" + struct.pack("!III", 6, 0x1ff, 0x20),
                 TimeoutError("no protocol reply")]
        for index, wire in enumerate(cases):
            with self.subTest(case=index):
                sock = Mock()
                sock.__enter__ = Mock(return_value=sock)
                sock.__exit__ = Mock(return_value=False)
                remaining = wire

                def recv(size):
                    nonlocal remaining
                    if isinstance(remaining, Exception):
                        raise remaining
                    part, remaining = remaining[:size], remaining[size:]
                    return part

                sock.recv.side_effect = recv
                with patch.object(client.socket, "create_connection", return_value=sock) as connect:
                    if index == 0:
                        client.milter_ping(6)
                        self.assertEqual(sock.sendall.call_args.args[0], struct.pack("!I", 1) + b"Q")
                    else:
                        with self.assertRaises((ValueError, EOFError, TimeoutError)):
                            client.milter_ping(6)
                    connect.assert_called_once_with(("::1", 11332), timeout=1)
                sock.__exit__.assert_called_once()
        for status, body in ((503, "pong"), (200, "wrong"), (200, "")):
            with self.subTest(status=status, body=body), patch.object(client, "milter_ping"), \
                    patch.object(client, "HTTPConnection") as connection:
                response = connection.return_value.getresponse.return_value
                response.status = status
                response.read.return_value = body.encode()
                with self.assertRaisesRegex(ValueError, "gated worker readiness"):
                    client.gate_ping(4)
                connection.assert_called_once_with("127.0.0.1", 13334, timeout=1)
                connection.return_value.close.assert_called_once()

    def test_absent_family_fails_before_any_message(self):
        with tempfile.TemporaryDirectory(prefix="gate-absent-", dir=os.environ["PROTECTION_SCRATCH"]) as scratch:
            def probe(family):
                if family == 6:
                    raise ConnectionRefusedError("absent IPv6 fixture listener")
                return {"status": "ready", "family": family}

            harness = Harness(scratch, probe)
            ticks = iter(range(100))
            with patch("lab.time.monotonic", side_effect=lambda: next(ticks)), \
                    self.assertRaisesRegex(RuntimeError, "bounded readiness deadline"):
                harness.run()
            self.assertEqual(harness.sent, [])
            self.assertFalse((Path(scratch) / "messages.jsonl").exists())
            self.assertLessEqual(len(harness.attempts), 12)
            self.assertIn(6, harness.attempts)

    def test_readiness_forward_cannot_replace_mail_forward(self):
        with tempfile.TemporaryDirectory(prefix="gate-forward-", dir=os.environ["PROTECTION_SCRATCH"]) as scratch:
            harness = Harness(scratch, lambda family: {"status": "ready", "family": family}, forward=False)
            with self.assertRaises(AssertionError):
                harness.run()
            self.assertEqual(harness.ready, {4, 6})
            self.assertEqual(harness.sent, [4])


if __name__ == "__main__":
    unittest.main(verbosity=2)
