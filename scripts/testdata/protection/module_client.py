"""Actual module HTTP inputs, including SMTP metadata supplied by the fixture."""
import argparse
from http.client import HTTPConnection
import json


def body(kind):
    words = "meeting agenda project team discussion calendar proposal review" if kind == "ham" else "offer lottery winner promotion discount prize purchase urgent"
    return ("From: sender@origin.test\r\nTo: recipient@local.test\r\nSubject: " + words +
            "\r\nContent-Type: text/plain\r\n\r\n" + " ".join(words.split() * 8) + "\r\n").encode()


def request(mode, kind):
    connection = HTTPConnection("127.0.0.1", 11334 if mode == "learn" else 11333, timeout=6)
    try:
        path = "/learn" + kind if mode == "learn" else "/checkv2"
        connection.request("POST", path, body(kind), headers={"Password": "fixture-controller", "IP": "192.0.2.1",
                           "From": "sender@origin.test", "Rcpt": "recipient@local.test", "Queue-ID": "fixture-module"})
        response = connection.getresponse()
        return {"mode": mode, "kind": kind, "status": response.status, "body": response.read(131073).decode()}
    finally:
        connection.close()


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("mode", choices=("learn", "scan"))
    parser.add_argument("kind", choices=("ham", "spam"))
    args = parser.parse_args()
    print(json.dumps(request(args.mode, args.kind)))
