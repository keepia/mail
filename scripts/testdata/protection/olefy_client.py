"""Small synthetic documents against the actual pinned olefy protocol."""
import argparse
import io
import json
import socket
import zipfile


def document():
    output = io.BytesIO()
    with zipfile.ZipFile(output, "w", compression=zipfile.ZIP_STORED) as archive:
        archive.writestr("[Content_Types].xml", '<?xml version="1.0"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="xml" ContentType="application/xml"/><Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/></Types>')
        archive.writestr("_rels/.rels", '<?xml version="1.0"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/></Relationships>')
        archive.writestr("word/document.xml", '<?xml version="1.0"?><w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body><w:p><w:r><w:t>Bounded synthetic Office fixture</w:t></w:r></w:p></w:body></w:document>')
    return output.getvalue()


def request(payload):
    with socket.create_connection(("127.0.0.1", 10050), timeout=3) as conn:
        conn.sendall(payload)
        conn.shutdown(socket.SHUT_WR)
        response = bytearray()
        while len(response) < 65536:
            chunk = conn.recv(65536 - len(response))
            if not chunk:
                break
            response.extend(chunk)
        return response.decode()


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("case", choices=("ping", "small", "malformed", "office", "text"))
    case = parser.parse_args().case
    payload = {"ping": b"PING\n\n", "small": b"", "malformed": b"not-an-olefy-message",
               "office": document(), "text": b"Synthetic text only. " * 40}[case]
    if case not in ("ping", "malformed"):
        payload = b"OLEFY/1.0\nMethod: oletools\nRspamd-ID: fixture\n\n" + payload
    print(json.dumps({"case": case, "bytes": len(payload), "response": request(payload)}))
