"""Bounded loopback-only protocol probe executed inside the fixture namespace."""
import argparse
import hashlib
from http.client import HTTPConnection
import json
import socket
import smtplib
import struct
import time


def message(case):
    operation = hashlib.sha256(("fixture:" + case).encode()).hexdigest()
    return (f"From: a@origin.test\r\nTo: b@local.test\r\nSubject: synthetic {case}\r\n"
            f"X-Fixture-Case: {case}\r\nX-Fixture-Operation: {operation}\r\n"
            "Message-ID: <same-untrusted-header@fixture.test>\r\n\r\nSynthetic fixture body.\r\n").encode()


def http(path, method="GET", body=None, family=4, port=11333, timeout=6):
    connection = HTTPConnection("127.0.0.1" if family == 4 else "::1", port, timeout=timeout)
    try:
        connection.request(method, path, body=body)
        response = connection.getresponse()
        return {"status": response.status, "body": response.read(131073).decode()}
    finally:
        connection.close()


def milter_ping(family):
    # Negotiate and quit without CONNECT, envelope, headers or body. The
    # separate proxy must answer; a worker HTTP ping cannot establish this.
    host = "127.0.0.1" if family == 4 else "::1"
    with socket.create_connection((host, 11332), timeout=1) as sock:
        def exact(size):
            data = b""
            while len(data) < size:
                part = sock.recv(size - len(data))
                if not part:
                    raise EOFError("short milter readiness frame")
                data += part
            return data

        sock.sendall(struct.pack("!I", 13) + b"O" + struct.pack("!III", 6, 0x1ff, 0xfffff))
        if struct.unpack("!I", exact(4))[0] != 13:
            raise ValueError("invalid milter readiness frame size")
        options = exact(13)
        version, actions, protocol = struct.unpack("!III", options[1:])
        if options[:1] != b"O" or version != 6 or protocol & (0x10 | 0x20):
            raise ValueError("invalid milter readiness negotiation")
        sock.sendall(struct.pack("!I", 1) + b"Q")


def gate_ping(family):
    milter_ping(family)
    # The egress listener relays through the authenticated ingress to the
    # worker. This fixed GET has no message or scanner payload.
    result = http("/ping", family=family, port=13334, timeout=1)
    if result["status"] != 200 or result["body"].strip() != "pong":
        raise ValueError("invalid gated worker readiness reply")
    return {"status": "ready", "family": family}


def milter(case, family=4, payload=None):
    sock = socket.socket(socket.AF_INET if family == 4 else socket.AF_INET6)
    sock.settimeout(7)
    sock.connect(("127.0.0.1" if family == 4 else "::1", 11332))
    trace = []
    protocol = 0
    no_reply = {b"C": 0x1000, b"H": 0x2000, b"M": 0x4000, b"R": 0x8000,
                b"L": 0x80, b"N": 0x40000, b"B": 0x80000}
    skip = {b"C": 1, b"H": 2, b"M": 4, b"R": 8, b"L": 0x20, b"N": 0x40, b"B": 0x10}

    def exact(size):
        data = b""
        while len(data) < size:
            part = sock.recv(size - len(data))
            if not part:
                raise EOFError("short milter frame")
            data += part
        return data

    def read():
        size = struct.unpack("!I", exact(4))[0]
        if not 1 <= size <= 65536:
            raise ValueError("milter response size")
        data = exact(size)
        trace.append({"command": chr(data[0]), "data": data[1:].decode(errors="backslashreplace"), "ns": time.monotonic_ns()})
        return data

    def send(code, payload=b"", response=True):
        if protocol & skip.get(code, 0):
            return None
        sock.sendall(struct.pack("!I", 1 + len(payload)) + code + payload)
        return read() if response and not (protocol & no_reply.get(code, 0)) else None

    try:
        options = send(b"O", struct.pack("!III", 6, 0x1ff, 0xfffff))
        if len(options) != 13 or options[:1] != b"O":
            raise ValueError("invalid milter negotiation")
        version, actions, protocol = struct.unpack("!III", options[1:])
        if version != 6 or protocol & (0x10 | 0x20):
            raise ValueError("fixture requires milter message body and headers")
        send(b"C", b"fixture\x004" + struct.pack("!H", 12345) + b"192.0.2.1\x00")
        send(b"H", b"fixture.test\x00")
        send(b"M", b"<a@origin.test>\x00")
        send(b"R", b"<b@local.test>\x00")
        headers, body = (payload if payload is not None else message(case)).split(b"\r\n\r\n", 1)
        for header in headers.split(b"\r\n"):
            key, value = header.split(b": ", 1)
            send(b"L", key + b"\x00" + value + b"\x00")
        send(b"N")
        send(b"B", body)
        send(b"E", response=False)
        while True:
            final = read()
            if final[:1] in (b"a", b"r", b"t", b"d", b"y"):
                return {"case": case, "terminal": final[:1].decode(), "trace": trace}

    finally:
        sock.close()


def smtp(case, family=4, ping=False):
    client = smtplib.SMTP("127.0.0.1" if family == 4 else "::1", 2525, timeout=10)
    try:
        client.ehlo("fixture.test")
        if ping:
            return {"status": "ready"}
        code, reply = client.mail("a@origin.test")
        assert code == 250, (code, reply)
        recipients = ["b@local.test"]
        if case == "mixed":
            recipients.append("c@external.test")
        for recipient in recipients:
            code, reply = client.rcpt(recipient)
            assert code == 250, (code, reply)
        code, reply = client.data(message(case))
        return {"case": case, "status": code, "reply": reply.decode(), "ns": time.monotonic_ns()}
    finally:
        client.close()


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("mode", choices=("ping", "gate-ping", "scan", "milter", "state", "release", "smtp", "smtp-ping"))
    parser.add_argument("--case", default="clean")
    parser.add_argument("--family", type=int, choices=(4, 6), default=4)
    args = parser.parse_args()
    if args.mode == "gate-ping":
        result = gate_ping(args.family)
    elif args.mode == "milter":
        result = milter(args.case, args.family)
    elif args.mode in ("smtp", "smtp-ping"):
        result = smtp(args.case, args.family, args.mode == "smtp-ping")
    elif args.mode in ("state", "release"):
        result = http("/" + args.mode, port=17443)
    else:
        result = http("/ping" if args.mode == "ping" else "/checkv2", "GET" if args.mode == "ping" else "POST",
                      None if args.mode == "ping" else message(args.case), args.family)
    print(json.dumps(result))
