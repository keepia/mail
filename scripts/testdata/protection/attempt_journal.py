"""Metadata-only durable attempt prototype; no production queue integration.

Caller must be the trusted edge admission process, before its first dispatch.
The actual-image fixture supplies a Postfix queue ID only after enqueue, so it
does NOT prove the required production dispatch barrier.
"""
import json
import os
from pathlib import Path
import re
import secrets
import sys


def reserve(directory, queue_id):
    if not re.fullmatch(r"[A-Za-z0-9]{5,32}", queue_id):
        raise ValueError("queue ID shape")
    directory = Path(directory)
    directory.mkdir(mode=0o700, exist_ok=True)
    path = directory / "attempts.json"
    value = json.loads(path.read_text()) if path.exists() else {"incarnation": secrets.token_hex(32), "attempts": {}}
    if queue_id not in value["attempts"]:
        if len(value["attempts"]) >= 100:
            raise ValueError("fixture journal bound")
        value["attempts"][queue_id] = secrets.token_hex(32)
        temporary = directory / "candidate.json"
        with temporary.open("x") as stream:
            json.dump(value, stream, sort_keys=True)
            stream.flush()
            os.fsync(stream.fileno())
        os.replace(temporary, path)
        descriptor = os.open(directory, os.O_RDONLY | os.O_DIRECTORY)
        try:
            os.fsync(descriptor)
        finally:
            os.close(descriptor)
    return {"incarnation": value["incarnation"], "queue_id": queue_id, "attempt": value["attempts"][queue_id]}


if __name__ == "__main__":
    print(json.dumps(reserve(sys.argv[1], sys.argv[2])))
