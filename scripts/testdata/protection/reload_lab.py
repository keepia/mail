"""Fixture generation switch using actual rspamadm and master SIGHUP."""
import argparse
import json
import os
import time

from client import message
from lab import Lab, ROOT


def run(lab):
    directory = lab.scratch / (lab.run_id + "-config")
    directory.mkdir(mode=0o755)
    directory.chmod(0o755)
    active = directory / "rspamd.conf"
    original = (ROOT / "rspamd.conf").read_text()

    def write(name, content):
        path = directory / name
        path.write_text(content)
        path.chmod(0o644)
        return path

    write("rspamd.conf", original)
    intake = lab.start("olefy", ["python3", "/fixture/intake.py"], mounts=[(ROOT, "/fixture")])
    worker = lab.start("rspamd", ["rspamd", "-f", "-c", "/config/rspamd.conf"], network=intake,
                       mounts=[(ROOT, "/fixture"), (directory, "/config")])
    probe = ["python3", "/fixture/client.py"]
    lab.wait(intake, probe + ["ping"], marker="pong")

    def scan(want):
        lab.message("reload-" + want, message("clean"))
        result = json.loads(lab.execute(intake, probe + ["scan"]).stdout)
        assert result["status"] == 200, result
        result = json.loads(result["body"])
        got = result["symbols"]["FIXTURE_GENERATION"]["options"]
        assert got == [want], (want, got)
        lab.record("assertion", case="reload-generation", result="PASS", generation=want)

    def configtest(name, good):
        result = lab.execute(worker, ["rspamadm", "configtest", "-c", "/config/" + name], check=False)
        assert (result.returncode == 0) == good, (name, result.stdout, result.stderr)

    def processes():
        result = lab.execute(worker, ["sh", "-c", "for f in /proc/[0-9]*/status; do sed -n '/^[NP]ame:/p;/^Pid:/p;/^PPid:/p;/^VmRSS:/p' \"$f\"; done"]).stdout
        lab.record("worker-processes", output=result)
        return result

    def signal():
        lab.command(["docker", "kill", "--signal", "HUP", worker])

    def generation_log(generation):
        # On-load acknowledgement is written by the real worker callback.
        deadline = time.monotonic() + 15
        while time.monotonic() < deadline:
            result = lab.command(["docker", "logs", "--tail", "100", worker]).stderr
            if "fixture generation loaded: " + generation in result:
                return
        raise AssertionError("generation acknowledgement absent: " + generation)

    scan("generation-1")
    before = processes()
    write("candidate.conf", original.replace("generation-1", "generation-2"))
    configtest("candidate.conf", True)
    os.replace(directory / "candidate.conf", active)
    signal()
    generation_log("generation-2")
    scan("generation-2")
    after = processes()
    assert before != after, "master did not replace workers"

    write("invalid.conf", "options { invalid syntax (((")
    configtest("invalid.conf", False)
    scan("generation-2")
    lab.record("assertion", case="invalid-stage-preserves-last-good", result="PASS")

    # Syntactically valid but unbindable worker address. Candidate never claims
    # applied; the fixture coordinator restores the previously validated file.
    bad = original.replace("generation-1", "generation-bad").replace("127.0.0.1:11333", "192.0.2.254:11333")
    write("runtime-bad.conf", bad)
    configtest("runtime-bad.conf", True)
    os.replace(directory / "runtime-bad.conf", active)
    signal()
    deadline = time.monotonic() + 15
    while time.monotonic() < deadline:
        result = lab.command(["docker", "logs", "--tail", "150", worker]).stderr
        if "192.0.2.254" in result and ("bind" in result or "assign" in result):
            break
    else:
        raise AssertionError("runtime bind failure absent")
    write("restore.conf", original.replace("generation-1", "generation-3-restored"))
    configtest("restore.conf", True)
    os.replace(directory / "restore.conf", active)
    signal()
    generation_log("generation-3-restored")
    scan("generation-3-restored")
    lab.record("assertion", case="runtime-worker-failure-explicit-rollback", result="PASS")
    return {"result": "PASS", "scope": "actual master SIGHUP with fixture generation coordinator"}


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
