"""Actual Postfix -> rspamd milter -> fixture receipt/sink, network none."""
import argparse
from concurrent.futures import ThreadPoolExecutor
import json
import time

from client import message
from lab import Lab, ROOT


def run(lab):
    intake = lab.start("olefy", ["python3", "/fixture/intake.py"], mounts=[(ROOT, "/fixture")])
    lab.start("rspamd", ["sh", "-c", "rspamadm configtest -c /fixture/rspamd.conf && exec rspamd -f -c /fixture/rspamd.conf"],
              mounts=[(ROOT, "/fixture")], network=intake)
    caps = [item for cap in ("CHOWN", "DAC_OVERRIDE", "FOWNER", "SETUID", "SETGID")
            for item in ("--cap-add", cap)]
    postfix = lab.start("postfix", ["/usr/bin/tini", "--", "/bin/sh", "-c",
                         "postfix check && exec /usr/lib/postfix/sbin/master -d"], network=intake,
                        user="0:0", mounts=[(ROOT / "postfix-main.cf", "/etc/postfix/main.cf"),
                                              (ROOT / "postfix-master.cf", "/etc/postfix/master.cf")],
                        extra=caps + ["--tmpfs", "/var/spool/postfix:rw,nosuid,size=16m",
                                      "--tmpfs", "/var/lib/postfix:rw,nosuid,size=8m,uid=10025,gid=10025"])
    probe = ["python3", "/fixture/client.py"]
    lab.wait(intake, probe + ["ping"], marker="pong")
    for family in (4, 6):
        lab.wait(intake, probe + ["smtp-ping", "--family", str(family)], marker="ready")

    def state():
        return json.loads(json.loads(lab.execute(intake, probe + ["state"]).stdout)["body"])

    def empty_queue():
        deadline = time.monotonic() + 10
        while time.monotonic() < deadline:
            queued = lab.execute(postfix, ["postqueue", "-j"]).stdout.strip()
            if not queued:
                return
        raise AssertionError("actual Postfix queue did not become empty: " + queued)

    outcomes = {"clean": 250, "reject": 554, "committed": 250, "mixed": 451,
                "ack-202": 451, "ack-body": 451, "ack-fail": 451, "lost-ack": 451, "ack-timeout": 451}
    for case, code in outcomes.items():
        lab.message("smtp-" + case, message(case))
        result = json.loads(lab.execute(intake, probe + ["smtp", "--case", case], timeout=15).stdout)
        assert result["status"] == code, result
        empty_queue()
        observed = state()
        delivered = [e for e in observed["events"] if e["event"] == "delivery" and e["case"] == case]
        assert len(delivered) == (1 if case == "clean" else 0), (case, delivered)
        if case == "committed":
            assert any(e["event"] == "commit" and e["ns"] < result["ns"] for e in observed["events"])
        lab.record("assertion", case="smtp-" + case, result="PASS", wire=result,
                   deliveries=len(delivered), ordinary_and_hold_queue=0)

    lab.message("smtp-pending", message("pending"))
    with ThreadPoolExecutor(max_workers=1) as executor:
        future = executor.submit(lab.execute, intake, probe + ["smtp", "--case", "pending"], timeout=15)
        deadline = time.monotonic() + 5
        while time.monotonic() < deadline:
            observed = state()
            if observed["pending"]:
                break
        else:
            raise AssertionError("intake pending signal missing")
        assert not future.done(), "SMTP completed before pending intake released"
        pending_ops = {e["operation"] for e in observed["events"] if e.get("case") == "pending"}
        assert pending_ops and pending_ops.isdisjoint(observed["rows"])
        lab.execute(intake, probe + ["release"])
        reply = json.loads(future.result(timeout=15).stdout)
        assert reply["status"] == 250, reply
    empty_queue()
    observed = state()
    assert not any(e["event"] == "delivery" and e["case"] == "pending" for e in observed["events"])
    assert pending_ops.issubset(observed["rows"])
    lab.record("assertion", case="smtp-pending-commit-before-success", result="PASS", wire=reply)
    lab.record("intake-state", state=observed)
    return {"result": "PASS", "scope": "actual SMTP/milter/queue plus synthetic durable receipt"}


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
