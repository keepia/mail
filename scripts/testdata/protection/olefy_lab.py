"""Actual olefy small/invalid/Office behavior, without synthetic success aliases."""
import argparse
import hashlib
import json

from lab import Lab, ROOT
from olefy_client import document


def run(lab):
    image = lab.image("olefy")
    actual = lab.command(["docker", "run", "--rm", "--pull", "never", "--network", "none", "--read-only",
                          "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
                          "--entrypoint", "cat", image["Id"], "/usr/local/bin/olefy.py"]).stdout
    assert hashlib.sha256(actual.encode()).hexdigest() == "6c06ec692672116f606410e8b806ddabbb06f6d84d5616b15f25f6a004fa6e48"
    server = lab.start("olefy", ["python3", "/usr/local/bin/olefy.py"], mounts=[(ROOT, "/fixture")])
    probe = ["python3", "/fixture/olefy_client.py"]
    lab.wait(server, probe + ["ping"], marker="PONG")
    results = {}
    for case in ("small", "malformed", "text", "office"):
        payload = document() if case == "office" else b"Synthetic fixture " + case.encode()
        lab.message("olefy-" + case, payload)
        result = json.loads(lab.execute(server, probe + [case]).stdout)
        results[case] = result
        lab.record("olefy-result", **result)
    assert "File too small" in results["small"]["response"]
    assert "error" in results["malformed"]["response"]
    office = json.loads(results["office"]["response"].strip())
    assert any(r.get("type") == "MetaInformation" and r.get("version") == "0.60.2" for r in office), office
    assert any(r.get("type") == "OpenXML" and r.get("json_conversion_successful") is True and r.get("macros") == [] for r in office), office
    assert not any("error" in r for r in office), office
    lab.record("assertion", case="actual-olefy-benign-office", result="PASS", response=office)
    lab.record("incompatibility", case="stock-olefy-source-bounds",
               facts=["data_received extends unbounded bytearray", "Popen.communicate has no timeout", "blocking subprocess in asyncio eof callback"],
               production_blocker=True, runtime_size_timeout_acceptance="not established by this experiment")
    return {"result": "PASS", "scope": "pinned-image behavior and explicit unresolved bounds"}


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
