"""Loopback fake coordinator and two bounded failure endpoints."""
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import socketserver
import threading

from scan_coverage import evaluate

released = threading.Event()


class Failure(socketserver.BaseRequestHandler):
    def handle(self):
        self.request.settimeout(3)
        while self.request.recv(4096):
            pass
        if self.server.server_address[1] == 10053:
            self.request.sendall(b"malformed olefy response")
        else:
            # The HTTP result releases this endpoint after the real caller's
            # socket deadline fires. No elapsed-time guess of pending state.
            if not released.wait(3):
                raise RuntimeError("fixture timeout endpoint not released")


class HTTP(BaseHTTPRequestHandler):
    def do_GET(self):
        self.send_response(200)
        self.end_headers()
        self.wfile.write(b"coverage-ready")

    def do_POST(self):
        length = int(self.headers.get("Content-Length", "0"))
        released.clear()
        try:
            result = evaluate(self.rfile.read(min(length, 65537)))
        finally:
            released.set()
        print(json.dumps(result), flush=True)
        payload = json.dumps(result).encode()
        self.send_response(200)
        self.send_header("Content-Length", str(len(payload)))
        self.end_headers()
        self.wfile.write(payload)

    def log_message(self, *_):
        pass


if __name__ == "__main__":
    for port in (10052, 10053):
        server = socketserver.ThreadingTCPServer(("127.0.0.1", port), Failure)
        server.daemon_threads = True
        threading.Thread(target=server.serve_forever, daemon=True).start()
    ThreadingHTTPServer(("127.0.0.1", 17444), HTTP).serve_forever()
