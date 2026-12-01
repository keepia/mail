"""Measure actual transport-specific generic rewriting, including its defect."""
import argparse
import json
import re
import sys
import time

from client import message
from lab import Lab, ROOT
from srs_adapter import Adapter


def run(lab):
    directory = lab.scratch / (lab.run_id + "-srs-stage")
    directory.mkdir(mode=0o755)
    directory.chmod(0o755)
    main = (ROOT / "postfix-main.cf").read_text().replace("smtpd_milters = inet:127.0.0.1:11332", "smtpd_milters =")
    main += "\ntransport_maps = regexp:/fixture-config/transport\n"
    master = (ROOT / "postfix-master.cf").read_text() + "\nsrs unix - - n - - smtp\n  -o smtp_generic_maps=tcp:127.0.0.1:10027\n"
    for name, text in (("main.cf", main), ("master.cf", master),
                       ("transport", "/(^|@)local[.]test$/ smtp:[127.0.0.1]:10025\n/(^|@)external[.]test$/ srs:[127.0.0.1]:10026\n")):
        path = directory / name
        path.write_text(text)
        path.chmod(0o644)
    anchor = lab.start("olefy", ["python3", "/fixture/srs_stage_server.py"], mounts=[(ROOT, "/fixture")])
    caps = [item for cap in ("CHOWN", "DAC_OVERRIDE", "FOWNER", "SETUID", "SETGID") for item in ("--cap-add", cap)]
    postfix = lab.start("postfix", ["/usr/bin/tini", "--", "sh", "-c", "postfix check && exec /usr/lib/postfix/sbin/master -d"],
        network=anchor, user="0:0", mounts=[(ROOT, "/fixture"), (directory, "/fixture-config"),
        (directory / "main.cf", "/etc/postfix/main.cf"), (directory / "master.cf", "/etc/postfix/master.cf")],
        extra=caps + ["--tmpfs", "/var/spool/postfix:rw,nosuid,size=16m", "--tmpfs", "/var/lib/postfix:rw,nosuid,size=8m,uid=10025,gid=10025"])
    probe = ["python3", "/fixture/client.py"]
    lab.wait(anchor, probe + ["smtp-ping"], marker="ready")
    journals = []
    for index, case in enumerate(("mixed", "null", "identical")):
        lab.message("srs-stage-" + case, message("clean"))
        result = json.loads(lab.execute(anchor, ["python3", "/fixture/srs_stage_client.py", case]).stdout)
        assert result["status"] == 250, result
        queue_id = re.search(r"queued as ([A-Za-z0-9]+)", result["reply"]).group(1)
        argv = [sys.executable, str(ROOT / "attempt_journal.py"), str(directory / "journal"), queue_id]
        first = json.loads(lab.command(argv).stdout)
        # A fresh process reopens the fsynced journal, not an in-memory alias.
        second = json.loads(lab.command(argv).stdout)
        assert first == second, (first, second)
        journals.append(first)
        deadline = time.monotonic() + 10
        while time.monotonic() < deadline:
            events = json.loads(json.loads(lab.execute(anchor, probe + ["state"]).stdout)["body"])
            deliveries = [event for event in events if event["event"] == "delivery"]
            if len(deliveries) == (index + 1) * 2:
                break
        else:
            raise AssertionError("both actual transport deliveries absent: " + str(events))
        latest = deliveries[index * 2:]
        local = next(event for event in latest if event["port"] == 10025)
        external = next(event for event in latest if event["port"] == 10026)
        rewritten = Adapter("forward.test", b"synthetic-current-key", 1700000000).forward("a@origin.test", 1700000000)
        assert local["sender"] == ("MAIL FROM:<>" if case == "null" else "MAIL FROM:<a@origin.test>"), local
        assert local["from"] == "a@origin.test", local
        assert external["sender"] == ("MAIL FROM:<>" if case == "null" else "MAIL FROM:<" + rewritten + ">"), external
        assert rewritten in external["from"], external
        assert local["id"] == external["id"] == "<same-untrusted-header@fixture.test>"
        lab.record("srs-stage", case=case, local=local, external=external, journal=first)
    assert len({row["attempt"] for row in journals}) == 3
    assert len({row["incarnation"] for row in journals}) == 1
    # A new spool incarnation may reuse a Postfix queue ID; never reuse attempt.
    other = json.loads(lab.command([sys.executable, str(ROOT / "attempt_journal.py"),
                                   str(directory / "new-spool"), journals[0]["queue_id"]]).stdout)
    assert other["attempt"] != journals[0]["attempt"] and other["incarnation"] != journals[0]["incarnation"]
    lab.record("incompatibility", case="actual-external-generic-maps-also-rewrite-headers", production_blocker=True,
               journal_scope="metadata durability/restart only; future trusted pre-dispatch queue barrier not implemented")
    return {"result": "PASS", "scope": "measured generic-map incompatibility and fixture attempt restart contract"}


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--scratch", required=True)
    parser.add_argument("--olefy-image", required=True)
    parser.add_argument("--postfix-image", required=True)
    args = parser.parse_args()
    lab = Lab(args.scratch, {"olefy": args.olefy_image, "postfix": args.postfix_image})
    try:
        print(json.dumps(run(lab)))
    finally:
        lab.close()
