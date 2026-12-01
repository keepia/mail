"""Fixture-only fixed-target mutual TLS relay, not a production gate mode."""
import argparse
import faulthandler
import json
import select
import socket
import ssl
import threading
import time


def relay(incoming, outgoing, tls_index, *, clock=time.monotonic, wait=select.select):
    """One owner, at most one 16 KiB chunk per direction, five seconds idle.

    A plaintext FIN stops only that direction: the TLS reply may arrive later.
    Never raw-shutdown SSL (which disables its record layer). A plain destination
    gets FIN only after its pending bytes drain. Both EOFs complete the relay.
    """
    sockets = (incoming, outgoing)
    pending = [b"", b""]  # Immutable send arguments also survive SSL retries.
    eof, finished = [False, False], [False, False]
    read_wait, write_wait = ["read", "read"], ["write", "write"]
    for sock in sockets:
        sock.setblocking(False)
    deadline = clock() + 5
    while True:
        for source in (0, 1):
            target = 1 - source
            if eof[source] and not pending[target] and not finished[target]:
                if target != tls_index:
                    sockets[target].shutdown(socket.SHUT_WR)
                finished[target] = True
        if all(eof) and not any(pending):
            return
        remaining = deadline - clock()
        if remaining <= 0:
            raise TimeoutError("fixture relay idle deadline")
        interests = {"read": set(), "write": set()}
        for index, sock in enumerate(sockets):
            if pending[index]:
                interests[write_wait[index]].add(sock)
            if not eof[index] and not pending[1 - index]:
                interests[read_wait[index]].add(sock)
        # Decrypted TLS bytes need no new kernel readability notification.
        buffered = (not eof[tls_index] and not pending[1 - tls_index]
                    and read_wait[tls_index] == "read" and sockets[tls_index].pending())
        readable, writable, _ = wait(list(interests["read"]), list(interests["write"]), [],
                                     0 if buffered else remaining)
        ready = {"read": set(readable), "write": set(writable)}
        if buffered:
            ready["read"].add(sockets[tls_index])
        progress = False
        for index, sock in enumerate(sockets):
            if pending[index] and sock in ready[write_wait[index]]:
                try:
                    sent = sock.send(pending[index])
                    if sent <= 0:
                        raise OSError("fixture relay write closed")
                    pending[index] = pending[index][sent:]
                    write_wait[index] = "write"
                    progress = True
                except ssl.SSLWantReadError:
                    write_wait[index] = "read"
                except (BlockingIOError, ssl.SSLWantWriteError):
                    write_wait[index] = "write"
            if not eof[index] and not pending[1 - index] and sock in ready[read_wait[index]]:
                try:
                    block = sock.recv(16384)
                    pending[1 - index] = block
                    eof[index] = not block
                    read_wait[index] = "read"
                    progress = progress or bool(block)
                except ssl.SSLWantWriteError:
                    read_wait[index] = "write"
                except (BlockingIOError, ssl.SSLWantReadError):
                    read_wait[index] = "read"
        if progress:
            deadline = clock() + 5


def run(mode):
    context = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT if mode == "egress" else ssl.PROTOCOL_TLS_SERVER)
    context.minimum_version = ssl.TLSVersion.TLSv1_3
    context.load_verify_locations("/certs/ca.pem")
    context.verify_mode = ssl.CERT_REQUIRED
    context.load_cert_chain("/certs/" + mode + ".pem", "/certs/" + mode + ".key")
    slots = threading.BoundedSemaphore(8)

    def serve(raw, family):
        incoming, outgoing = raw, None
        try:
            raw.settimeout(5)
            host = "127.0.0.1" if family == socket.AF_INET else "::1"
            if mode == "egress":
                outgoing = context.wrap_socket(socket.create_connection((host, 13335), timeout=5),
                                               server_hostname="worker.fixture.test")
            else:
                incoming = context.wrap_socket(raw, server_side=True)
                peer = incoming.getpeercert()
                names = [value for row in peer["subject"] for key, value in row if key == "commonName"]
                if names != ["edge.fixture.test"]:
                    raise ValueError("wrong fixture client identity")
                outgoing = socket.create_connection((host, 11333), timeout=5)
            print(json.dumps({"mode": mode, "family": 4 if family == socket.AF_INET else 6,
                              "event": "authenticated-forward"}), flush=True)

            relay(incoming, outgoing, 1 if mode == "egress" else 0)
        except (OSError, ValueError, ssl.SSLError) as error:
            print(json.dumps({"mode": mode, "event": "refused", "kind": type(error).__name__}), flush=True)
        finally:
            incoming.close()
            if outgoing:
                outgoing.close()
            slots.release()

    def listener(family):
        with socket.socket(family) as sock:
            sock.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
            if family == socket.AF_INET6:
                sock.setsockopt(socket.IPPROTO_IPV6, socket.IPV6_V6ONLY, 1)
            sock.bind(("127.0.0.1" if family == socket.AF_INET else "::1", 13334 if mode == "egress" else 13335))
            sock.listen(8)
            while True:
                raw, _ = sock.accept()
                if slots.acquire(blocking=False):
                    threading.Thread(target=serve, args=(raw, family), daemon=True).start()
                else:
                    raw.close()

    threading.Thread(target=listener, args=(socket.AF_INET6,), daemon=True).start()
    listener(socket.AF_INET)


if __name__ == "__main__":
    # Fatal diagnostics contain Python frames only, never request bytes/keys.
    # Eight connection slots keep the thread traceback count bounded.
    faulthandler.enable()
    parser = argparse.ArgumentParser()
    parser.add_argument("mode", choices=("egress", "ingress"))
    run(parser.parse_args().mode)
