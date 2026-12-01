"""Fixture-only required scan contract, not a production MIME implementation."""
from email import policy
from email.parser import BytesParser
import hashlib
import io
import json
import socket
import struct
import zipfile


class Incomplete(Exception):
    pass


def exchange(port, payload):
    with socket.create_connection(("127.0.0.1", port), timeout=0.3) as conn:
        conn.sendall(payload)
        conn.shutdown(socket.SHUT_WR)
        response = bytearray()
        while len(response) <= 65536:
            chunk = conn.recv(min(4096, 65537 - len(response)))
            if not chunk:
                return bytes(response)
            response.extend(chunk)
        raise Incomplete("engine response bound")


def clam(content, port):
    if not content:
        raise Incomplete("empty required input")
    response = exchange(port, b"zINSTREAM\0" + struct.pack("!I", len(content)) + content + b"\0\0\0\0")
    if response != b"stream: OK\0":
        raise Incomplete("clamd non-clean or incomplete: " + repr(response[:160]))


def office(content, port):
    # Inspect the central directory before handing compressed input to olefy.
    # This bounded Office fixture supports ZIP/OpenXML, not every Office format.
    with zipfile.ZipFile(io.BytesIO(content)) as archive:
        entries = archive.infolist()
        if len(entries) > 10 or sum(e.file_size for e in entries) > 65536:
            raise Incomplete("Office expansion bound")
        if any(e.flag_bits & 1 for e in entries):
            raise Incomplete("encrypted Office part")
    response = exchange(port, b"OLEFY/1.0\nMethod: oletools\nRspamd-ID: coverage\n\n" + content)
    result = json.loads(response)
    if not isinstance(result, list) or any("error" in item for item in result):
        raise Incomplete("olefy malformed or error")
    if not any(item.get("type") == "OpenXML" and item.get("json_conversion_successful") is True
               and item.get("macros") == [] for item in result):
        raise Incomplete("olefy missing required Office result")


def evaluate(raw):
    result = {"version": 1, "digest": hashlib.sha256(raw).hexdigest(), "complete": False, "coverage": []}
    try:
        if not raw or len(raw) > 65536:
            raise Incomplete("message size bound")
        message = BytesParser(policy=policy.default).parsebytes(raw)
        case = message.get("X-Fixture-Case", "")
        if message.defects:
            raise Incomplete("malformed MIME")
        parts = list(message.walk())
        if len(parts) > 8:
            raise Incomplete("part count bound")
        selected = [("message", raw, False)]
        decoded = 0
        for index, part in enumerate(parts):
            if part.is_multipart():
                continue
            payload = part.get_payload(decode=True)
            if not payload or part.defects or len(payload) > 32768:
                raise Incomplete("empty, malformed or oversized required part")
            decoded += len(payload)
            if decoded > 65536:
                raise Incomplete("decoded message bound")
            is_office = ("officedocument" in part.get_content_type()
                         or (part.get_filename() or "").lower().endswith((".docx", ".xlsx", ".pptx")))
            selected.append((str(index), payload, is_office))
        clam_port = 3311 if case == "coverage-no-signatures" else 3312 if case == "coverage-no-clamd" else 3310
        olefy_port = {"coverage-no-office": 10051, "coverage-timeout": 10052,
                      "coverage-malformed": 10053}.get(case, 10050)
        for identity, content, is_office in selected:
            # Simulate stock module non-selection/skip receipts explicitly;
            # neither is transformed into a successful required scan.
            if case in ("coverage-not-selected", "coverage-skipped"):
                raise Incomplete(case)
            clam(content, clam_port)
            if is_office:
                office(content, olefy_port)
            result["coverage"].append({"part": identity, "digest": hashlib.sha256(content).hexdigest(),
                                       "clamd": "clean", "office": "clean" if is_office else "not-required"})
        result["complete"] = True
    except (Incomplete, OSError, ValueError, zipfile.BadZipFile, TypeError) as error:
        result["reason"] = str(error)
    return result
