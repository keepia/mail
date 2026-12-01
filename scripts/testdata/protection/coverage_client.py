"""Synthetic MIME inputs used identically for reservation and dispatch."""
from email.message import EmailMessage
from email import policy
import io
import json
import sys
import zipfile

from client import milter
from olefy_client import document


def message(case):
    value = EmailMessage(policy=policy.SMTP)
    value["From"] = "a@origin.test"
    value["To"] = "b@local.test"
    value["Subject"] = "Synthetic required coverage"
    value["X-Fixture-Case"] = case
    value.set_content("Synthetic text body.")
    payload = document()
    if case == "coverage-expansion":
        stream = io.BytesIO()
        with zipfile.ZipFile(stream, "w", compression=zipfile.ZIP_DEFLATED) as archive:
            archive.writestr("word/document.xml", b"x" * 65537)
        payload = stream.getvalue()
    elif case == "coverage-size":
        payload = b"x" * 32769
    elif case == "coverage-empty":
        payload = b""
    value.add_attachment(payload, maintype="application",
                         subtype="vnd.openxmlformats-officedocument.wordprocessingml.document",
                         filename="fixture.docx")
    value.set_boundary("bounded-fixture-boundary")
    return value.as_bytes()


if __name__ == "__main__":
    print(json.dumps(milter(sys.argv[1], payload=message(sys.argv[1]))))
