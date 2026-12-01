"""Bounded local fake authority; never forwards or resolves a name."""
import json
import socket
import socketserver
import struct
import sys


def question(packet):
    cursor, labels = 12, []
    while cursor < len(packet) and packet[cursor]:
        size = packet[cursor]
        if size > 63 or cursor + size + 1 >= len(packet):
            raise ValueError("fixture DNS label")
        labels.append(packet[cursor + 1:cursor + 1 + size].decode("ascii"))
        cursor += size + 1
    end = cursor + 5
    if end > len(packet):
        raise ValueError("fixture DNS question")
    return ".".join(labels) + ".", struct.unpack("!H", packet[cursor + 1:cursor + 3])[0], end


class Authority(socketserver.BaseRequestHandler):
    def handle(self):
        packet, sock = self.request
        name, kind, end = question(packet)
        print(json.dumps({"event": "dns-query", "name": name, "type": kind}), flush=True)
        payload = {1: socket.inet_aton("192.0.2.53"), 28: socket.inet_pton(socket.AF_INET6, "2001:db8::53"),
                   16: b"\x0fsynthetic-only!"}.get(kind)
        # TXT text length is derived, never trusted from fixture literal.
        if kind == 16:
            payload = bytes([len(b"synthetic-only!")]) + b"synthetic-only!"
        flags = 0x8180 if payload else 0x8182
        header = packet[:2] + struct.pack("!HHHHH", flags, 1, int(payload is not None), 0, 0)
        answer = b"" if payload is None else b"\xc0\x0c" + struct.pack("!HHIH", kind, 1, 0, len(payload)) + payload
        sock.sendto(header + packet[12:end] + answer, self.client_address)


def query(name, kind, port, family):
    labels = b"".join(bytes([len(p)]) + p.encode() for p in name.rstrip(".").split(".")) + b"\0"
    packet = b"\x12\x34" + struct.pack("!HHHHH", 0x100, 1, 0, 0, 0) + labels + struct.pack("!HH", kind, 1)
    with socket.socket(socket.AF_INET if family == 4 else socket.AF_INET6, socket.SOCK_DGRAM) as conn:
        conn.settimeout(3)
        conn.sendto(packet, ("127.0.0.1" if family == 4 else "::1", port))
        response = conn.recv(4096)
    assert response[:2] == packet[:2]
    flags, questions, answers, _, _ = struct.unpack("!HHHHH", response[2:12])
    return {"rcode": flags & 15, "authenticated": bool(flags & 0x20), "answers": answers, "wire": response.hex()}


if __name__ == "__main__":
    if sys.argv[1] == "serve":
        socketserver.UDPServer(("127.0.0.1", 15353), Authority).serve_forever()
    else:
        print(json.dumps(query(sys.argv[2], int(sys.argv[3]), int(sys.argv[4]), int(sys.argv[5]))))
