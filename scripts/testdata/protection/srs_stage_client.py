"""Send identical untrusted headers in distinct actual SMTP transactions."""
import json
import smtplib
import sys
from client import message

if __name__ == "__main__":
    with smtplib.SMTP("127.0.0.1", 2525, timeout=5) as client:
        client.ehlo("fixture.test")
        assert client.mail("" if sys.argv[1] == "null" else "a@origin.test")[0] == 250
        for recipient in ("b@local.test", "c@external.test"):
            assert client.rcpt(recipient)[0] == 250
        code, reply = client.data(message("clean"))
        print(json.dumps({"status": code, "reply": reply.decode()}))
