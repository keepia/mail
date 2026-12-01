"""Actual Postfix TCP generic map and two local synthetic delivery sinks."""
import email
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import socketserver
import threading
from urllib.parse import quote, unquote

from srs_adapter import Adapter

events, lock = [], threading.Lock()
adapter = Adapter("forward.test", b"synthetic-current-key", 1700000000)


class Map(socketserver.StreamRequestHandler):
    def handle(self):
        self.request.settimeout(3)
        while line := self.rfile.readline(4096):
            key = unquote(line.decode().strip().removeprefix("get "))
            value = adapter.forward(key, 1700000000) if key == "a@origin.test" else None
            with lock:
                events.append({"event": "map", "key": key, "value": value})
            self.wfile.write(("200 " + quote(value, safe="") + "\n" if value else "500 not-found\n").encode())


class Sink(socketserver.StreamRequestHandler):
    def handle(self):
        self.request.settimeout(5)
        self.wfile.write(b"220 fixture\r\n")
        sender, recipients = "", []
        while line := self.rfile.readline(4096):
            command = line.split(b" ", 1)[0].strip().upper()
            if command in (b"EHLO", b"HELO"):
                result = b"250 fixture\r\n"
            elif command == b"MAIL":
                sender, recipients = line.decode().strip(), []
                result = b"250 sender\r\n"
            elif command == b"RCPT":
                recipients.append(line.decode().strip())
                result = b"250 recipient\r\n"
            elif command == b"DATA":
                self.wfile.write(b"354 data\r\n")
                content = bytearray()
                while part := self.rfile.readline(65537):
                    if part == b".\r\n":
                        break
                    content.extend(part[1:] if part.startswith(b"..") else part)
                    if len(content) > 65536:
                        return
                value = email.message_from_bytes(bytes(content))
                with lock:
                    events.append({"event": "delivery", "port": self.server.server_address[1], "sender": sender,
                                   "recipients": recipients, "from": value.get("From"), "id": value.get("Message-ID")})
                result = b"250 delivered\r\n"
            elif command == b"QUIT":
                self.wfile.write(b"221 bye\r\n")
                return
            else:
                result = b"250 reset\r\n"
            self.wfile.write(result)


class State(BaseHTTPRequestHandler):
    def do_GET(self):
        with lock:
            payload = json.dumps(events).encode()
        self.send_response(200)
        self.send_header("Content-Length", str(len(payload)))
        self.end_headers()
        self.wfile.write(payload)

    def log_message(self, *_):
        pass


if __name__ == "__main__":
    for port, handler in ((10025, Sink), (10026, Sink), (10027, Map)):
        server = socketserver.ThreadingTCPServer(("127.0.0.1", port), handler)
        server.daemon_threads = True
        threading.Thread(target=server.serve_forever, daemon=True).start()
    ThreadingHTTPServer(("127.0.0.1", 17443), State).serve_forever()
