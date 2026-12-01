"""Actual pinned rspamd exporter/milter experiment; fixture-only intake/hook."""
import argparse
import json

from client import message
from lab import Lab, ROOT


def run(lab, selected=None):
    intake = lab.start("olefy", ["python3", "/fixture/intake.py"], mounts=[(ROOT, "/fixture")])
    rspamd = lab.start("rspamd", ["sh", "-c", "rspamadm configtest -c /fixture/rspamd.conf && exec rspamd -f -c /fixture/rspamd.conf"],
                       mounts=[(ROOT, "/fixture")], network=intake)
    probe = ["python3", "/fixture/client.py"]
    lab.wait(intake, probe + ["ping"], marker="pong", timeout=25)
    results = []
    for family in (() if selected else (4, 6)):
        lab.message("clean-http-v" + str(family), message("clean"))
        result = json.loads(lab.execute(intake, probe + ["scan", "--family", str(family)]).stdout)
        assert result["status"] == 200, result
        scan = json.loads(result["body"])
        assert scan["action"] == "no action", scan
        assert scan["symbols"]["FIXTURE_GENERATION"]["options"] == ["generation-1"], scan
        lab.record("assertion", case="rspamd-http-ipv" + str(family), result="PASS", scan=scan)

    expected = {"clean": "a", "reject": "y", "native-quarantine": "a",
                "stock-202": "a", "stock-scheduling": "a", "stock-precedence-fail": "d", "stock-body": "a", "stock-skip": "a", "stock-formatter": "a",
                "stock-fail": "y", "stock-timeout": "y", "committed": "d", "mixed": "y",
                "ack-fail": "y", "ack-202": "y", "ack-body": "y", "lost-ack": "y", "ack-timeout": "y"}
    for case, terminal in expected.items():
        if selected and case not in selected:
            continue
        lab.message("milter-" + case, message(case))
        result = json.loads(lab.execute(intake, probe + ["milter", "--case", case], timeout=15).stdout)
        results.append(result)
        assert result["terminal"] == terminal, result
        if case == "native-quarantine":
            assert any(frame["command"] == "q" for frame in result["trace"]), result
        lab.record("assertion", case="milter-" + case, result="PASS", wire=result)
        if case in ("stock-scheduling", "stock-precedence-fail"):
            lab.record("incompatibility", case=case, required="defer", observed=terminal, production_blocker=True)
    state = json.loads(json.loads(lab.execute(intake, probe + ["state"]).stdout)["body"])
    if selected:
        lab.record("intake-state", state=state)
        return {"result": "PASS", "selected": selected}
    committed = next(result for result in results if result["case"] == "committed")
    commit = next(event for event in state["events"] if event["event"] == "commit" and event["operation"] in state["rows"]
                  and any(request.get("case") == "committed" and request["operation"] == event["operation"] for request in state["events"]))
    assert commit["ns"] < committed["trace"][-1]["ns"]
    assert not any(event.get("case") == "mixed" for event in state["events"])
    lab.record("intake-state", state=state)
    lab.record("compatibility", conclusion="stock exporter lacks required receipt validation; awaited fixture hook necessary",
               evidence=["stock-202", "stock-body", "stock-skip", "stock-formatter"])
    return {"result": "PASS", "messages": len(expected) + 2, "scope": "actual milter, fixture completion hook; SMTP/queue proof separate"}


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--scratch", required=True)
    parser.add_argument("--olefy-image", required=True)
    parser.add_argument("--cases", nargs="+")
    args = parser.parse_args()
    lab = Lab(args.scratch, {"olefy": args.olefy_image})
    try:
        print(json.dumps(run(lab, args.cases)))
    finally:
        lab.close()
