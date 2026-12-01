"""Bounded socket/TLS fixture regressions; no Docker, mail or external network."""
import os
from pathlib import Path
import select
import socket
import ssl
import subprocess
import tempfile
import threading
import traceback
import unittest

from tls_gate import relay


class ObservedSocket:
    def __init__(self, sock, *, tls=False, fin=None, read_progress=None, stall=False, wants=False):
        self.sock, self.tls = sock, tls
        self.owner = threading.get_ident()
        self.owners = set()
        self.foreign = threading.Event()
        self.blocked = threading.Event()
        self.fin, self.read_progress, self.stall = fin, read_progress, stall
        self.reads, self.write_size, self.ssl_shutdowns = 0, 0, 0
        self.want_read, self.want_write, self.retry = wants, wants, None

    def touch(self):
        self.owners.add(threading.get_ident())
        if self.tls and threading.get_ident() != self.owner:
            self.foreign.set()
            # Detect old ownership before forwarding an unsafe SSL operation.
            raise OSError("foreign SSL owner")

    def fileno(self):
        return self.sock.fileno()

    def setblocking(self, value):
        self.touch()
        self.sock.setblocking(value)

    def pending(self):
        self.touch()
        return self.sock.pending() if isinstance(self.sock, ssl.SSLSocket) else 0

    def recv(self, size):
        self.touch()
        if self.want_write:
            self.want_write = False
            raise ssl.SSLWantWriteError()
        block = self.sock.recv(size)
        self.reads += 1
        if not block and self.fin:
            self.fin.set()
        if block and self.read_progress:
            self.read_progress()
        return block

    def send(self, block):
        self.touch()
        self.write_size = max(self.write_size, len(block))
        if self.want_read:
            self.want_read = False
            self.retry = block
            raise ssl.SSLWantReadError()
        if self.retry is not None:
            assert block is self.retry, "SSL retry changed immutable send argument"
            self.retry = None
        if self.stall:
            self.blocked.set()
            raise ssl.SSLWantWriteError()
        return self.sock.send(block[:257])  # Exercise partial-write retries.

    def sendall(self, block):
        self.touch()
        self.sock.sendall(block)

    def shutdown(self, how):
        self.touch()
        if self.tls:
            self.ssl_shutdowns += 1
            raise OSError("raw SSL shutdown forbidden")
        self.sock.shutdown(how)

    def close(self):
        self.touch()
        self.sock.close()


class TLSRelay(unittest.TestCase):
    def setUp(self):
        self.fd_count = len(os.listdir("/proc/self/fd"))
        self.peers, self.threads, self.errors = [], [], []
        self.error_traces = []

    def tearDown(self):
        for peer in self.peers:
            peer.close()
        for thread in self.threads:
            thread.join(timeout=3)
            self.assertFalse(thread.is_alive(), "fixture owner thread leaked")
        self.assertEqual(len(os.listdir("/proc/self/fd")), self.fd_count, "fixture descriptor leaked")

    def pair(self):
        first, second = socket.socketpair()
        first.settimeout(2)
        second.settimeout(2)
        self.peers.extend((first, second))
        return first, second

    def start(self, action):
        def work():
            try:
                action()
            except Exception as error:
                self.errors.append(error)
                self.error_traces.append(traceback.format_exc())
        thread = threading.Thread(target=work, daemon=True)
        self.threads.append(thread)
        thread.start()
        return thread

    def finish(self, thread):
        thread.join(timeout=3)
        self.assertFalse(thread.is_alive(), "bounded relay failed to finish")

    def read(self, sock, count=None):
        result = bytearray()
        while count is None or len(result) < count:
            block = sock.recv(min(16384, count - len(result)) if count is not None else 16384)
            if not block:
                break
            result.extend(block)
            self.assertLessEqual(len(result), 128 * 1024)
        return bytes(result)

    def test_single_owner_bidirectional_eof(self):
        left, incoming = self.pair()
        outgoing, right = self.pair()
        request, response = b"request" * 4096, b"response" * 4096
        left.sendall(request)
        right.sendall(response)
        left.shutdown(socket.SHUT_WR)
        right.shutdown(socket.SHUT_WR)
        observed = []

        def forward():
            tls = ObservedSocket(outgoing, tls=True, wants=True)
            observed.append(tls)
            try:
                relay(incoming, tls, 1)
            finally:
                incoming.close()
                tls.close()

        owner = self.start(forward)
        read_error = None
        try:
            got_response, got_request = self.read(left), self.read(right)
        except OSError as error:
            read_error = error
        self.finish(owner)
        self.assertFalse(observed[0].foreign.is_set(), "old pump accessed SSL from a second owner")
        if read_error:
            raise read_error
        self.assertEqual(self.errors, [], self.error_traces)
        self.assertEqual((got_request, got_response), (request, response))
        self.assertEqual(observed[0].ssl_shutdowns, 0)
        self.assertFalse(observed[0].want_read or observed[0].want_write)
        self.assertLessEqual(observed[0].write_size, 16384)

    def test_real_tls_plaintext_fin_before_delayed_reply(self):
        with tempfile.TemporaryDirectory(prefix="relay-cert-", dir=os.environ["PROTECTION_SCRATCH"]) as directory:
            cert, key = (str(Path(directory) / name) for name in ("cert.pem", "key.pem"))
            subprocess.run(["openssl", "req", "-x509", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:P-256",
                            "-nodes", "-days", "1", "-subj", "/CN=worker.fixture.test",
                            "-addext", "subjectAltName=DNS:worker.fixture.test",
                            "-keyout", key, "-out", cert], check=True, capture_output=True, timeout=5)
            contexts = [ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT), ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)]
            for context in contexts:
                context.minimum_version = ssl.TLSVersion.TLSv1_3
                context.load_verify_locations(cert)
                context.verify_mode = ssl.CERT_REQUIRED
                context.load_cert_chain(cert, key)
            left, incoming = self.pair()
            outgoing, right = self.pair()
            request, response = b"bounded request" * 2048, b"delayed reply" * 4096
            seen_request, seen_fin, reply = threading.Event(), threading.Event(), threading.Event()
            owner_done = threading.Event()

            def peer():
                with contexts[1].wrap_socket(right, server_side=True) as tls:
                    self.assertEqual(self.read(tls, len(request)), request)
                    seen_request.set()
                    self.assertTrue(reply.wait(2), "reply signal missing")
                    tls.sendall(response)
                    # Send close_notify without closing the transport under
                    # the relay's final reads; the owner closes after draining.
                    tls.setblocking(False)
                    try:
                        tls.unwrap()
                    except ssl.SSLWantReadError:
                        pass
                    self.assertTrue(owner_done.wait(2), "relay did not retire after TLS EOF")

            def forward():
                with contexts[0].wrap_socket(outgoing, server_hostname="worker.fixture.test") as tls:
                    source = ObservedSocket(incoming, fin=seen_fin)
                    target = ObservedSocket(tls, tls=True)
                    try:
                        relay(source, target, 1)
                    finally:
                        source.close()
                        target.close()
                        owner_done.set()

            server, owner = self.start(peer), self.start(forward)
            left.sendall(request)
            left.shutdown(socket.SHUT_WR)
            self.assertTrue(seen_request.wait(2), "TLS peer did not receive request")
            self.assertTrue(seen_fin.wait(2), "relay did not observe plaintext FIN")
            reply.set()  # Reverse bytes start only after the relay saw FIN.
            self.assertEqual(self.read(left), response)
            self.finish(server)
            self.finish(owner)
            self.assertEqual(self.errors, [], self.error_traces)

    def test_backpressure_idle_deadline_and_cleanup(self):
        left, incoming = self.pair()
        outgoing, _ = self.pair()
        left.sendall(b"finite input" * 4096)
        paused, release = threading.Event(), threading.Event()
        ticks, observations, observed = [0], [], []

        def forward():
            source = ObservedSocket(incoming, read_progress=lambda: ticks.__setitem__(0, 4))
            target = ObservedSocket(outgoing, tls=True, stall=True)
            observed.extend((source, target))

            def wait(readable, writable, errors, timeout):
                if target.blocked.is_set():
                    observations.append((timeout, source.reads, target.write_size))
                    paused.set()
                    self.assertTrue(release.wait(2), "deadline signal missing")
                    self.assertGreater(timeout, 0, "expired relay reentered wait")
                    return [], [], []
                return select.select(readable, writable, errors, timeout)

            try:
                relay(source, target, 1, clock=lambda: ticks[0], wait=wait)
            finally:
                source.close()
                target.close()

        owner = self.start(forward)
        self.assertTrue(paused.wait(2), "backpressure was not observed")
        ticks[0] = 10
        release.set()
        self.finish(owner)
        self.assertEqual(observations, [(5, 1, 16384)])
        self.assertEqual(len(self.errors), 1)
        self.assertIsInstance(self.errors[0], TimeoutError)
        self.assertEqual(observed[0].fileno(), -1)
        self.assertEqual(observed[1].fileno(), -1)


if __name__ == "__main__":
    unittest.main(verbosity=2)
