"""Measure absent completion module and independently awaited fallback hook."""
import argparse
import json

from client import message
from lab import Lab, ROOT


def run(lab):
    for case, hook_present, terminal in (("missing-completion", False, "a"), ("missing-exporter", True, "d")):
        directory = lab.scratch / (lab.run_id + "-" + case)
        directory.mkdir(mode=0o755)
        directory.chmod(0o755)
        original = (ROOT / "rspamd.conf").read_text()
        config = original[:original.index("metadata_exporter {")]
        if not hook_present:
            config = config.replace('lua = "/fixture/hook.lua";', '')
        path = directory / "rspamd.conf"
        path.write_text(config)
        path.chmod(0o644)
        anchor = lab.start("olefy", ["python3", "/fixture/intake.py"], mounts=[(ROOT, "/fixture")])
        worker = lab.start("rspamd", ["sh", "-c", "rspamadm configtest -c /config/rspamd.conf && exec rspamd -f -c /config/rspamd.conf"],
                           network=anchor, mounts=[(ROOT, "/fixture"), (directory, "/config")])
        probe = ["python3", "/fixture/client.py"]
        lab.wait(anchor, probe + ["ping"], marker="pong")
        lab.message(case, message("committed"))
        result = json.loads(lab.execute(anchor, probe + ["milter", "--case", "committed"]).stdout)
        assert result["terminal"] == terminal, result
        state = json.loads(json.loads(lab.execute(anchor, probe + ["state"]).stdout)["body"])
        assert bool(state["rows"]) == hook_present, state
        if hook_present:
            assert any(event["event"] == "commit" and event["ns"] < result["trace"][-1]["ns"] for event in state["events"])
        lab.record("completion-authority", case=case, wire=result, state=state,
                   production_blocker=not hook_present,
                   contract="trusted generation admission must prove mandatory completion hook loaded before dispatch")
    return {"result": "PASS", "scope": "absent hook accepts without intake; independent awaited hook needs no stock exporter"}


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--scratch", required=True)
    parser.add_argument("--olefy-image", required=True)
    args = parser.parse_args()
    lab = Lab(args.scratch, {"olefy": args.olefy_image})
    try:
        print(json.dumps(run(lab)))
    finally:
        lab.close()
