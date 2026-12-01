"""Hold an actual old-worker scan across SIGHUP and new-worker scan."""
import argparse
from concurrent.futures import ThreadPoolExecutor
import json
import os
import re
import time

from client import message
from lab import Lab, ROOT


def run(lab):
    directory = lab.scratch / (lab.run_id + "-overlap")
    directory.mkdir(mode=0o755)
    directory.chmod(0o755)
    config = (ROOT / "rspamd.conf").read_text().replace("task_timeout = 5s", "task_timeout = 15s")
    config = config.replace('generation = "generation-1";', 'generation = "overlap-old"; receipt_timeout = 10.0;')
    active = directory / "rspamd.conf"
    active.write_text(config)
    active.chmod(0o644)
    anchor = lab.start("olefy", ["python3", "/fixture/intake.py"], mounts=[(ROOT, "/fixture")],
                       env=["FIXTURE_PENDING_TIMEOUT=10"])
    worker = lab.start("rspamd", ["rspamd", "-f", "-c", "/config/rspamd.conf"], network=anchor,
                       mounts=[(ROOT, "/fixture"), (directory, "/config")])
    probe = ["python3", "/fixture/client.py"]
    lab.wait(anchor, probe + ["ping"], marker="pong")

    def pids():
        text = lab.execute(worker, ["sh", "-c", "for f in /proc/[0-9]*/status; do sed -n '/^Name:/p;/^Pid:/p' \"$f\"; done"]).stdout
        return {int(pid) for name, pid in re.findall(r"Name:\s*([^\n]+)\nPid:\s*(\d+)", text)
                if "rspamd" in name and int(pid) != 1}

    old = pids()
    assert old, "no real old workers"
    cpu_start = lab.cpu_snapshot(worker)
    lab.message("overlap-old-pending", message("pending"))
    with ThreadPoolExecutor(max_workers=1) as executor:
        future = executor.submit(lab.execute, anchor, probe + ["scan", "--case", "pending"], timeout=10)
        deadline = time.monotonic() + 3
        while time.monotonic() < deadline:
            state = json.loads(json.loads(lab.execute(anchor, probe + ["state"]).stdout)["body"])
            if state["pending"]:
                break
        else:
            raise AssertionError("old worker intake never entered")
        candidate = directory / "candidate.conf"
        candidate.write_text(config.replace("overlap-old", "overlap-new"))
        candidate.chmod(0o644)
        lab.execute(worker, ["rspamadm", "configtest", "-c", "/config/candidate.conf"])
        os.replace(candidate, active)
        lab.command(["docker", "kill", "--signal", "HUP", worker])
        deadline = time.monotonic() + 3
        while time.monotonic() < deadline:
            logs = lab.command(["docker", "logs", "--tail", "100", worker]).stderr
            if "fixture generation loaded: overlap-new" in logs:
                break
        else:
            raise AssertionError("new generation acknowledgement absent")
        during = pids()
        assert during & old and during - old, (old, during)
        assert not future.done(), "old-worker request ended before overlap observation"
        if lab.native:
            peak = lab.execute(worker, ["cat", "/sys/fs/cgroup/memory.peak"]).stdout.strip()
            lab.record("native-overlap-peak", bytes=int(peak), limit=512 * 1024 * 1024)
            assert 0 < int(peak) < 512 * 1024 * 1024
        lab.message("overlap-new-clean", message("clean"))
        result = json.loads(json.loads(lab.execute(anchor, probe + ["scan"]).stdout)["body"])
        assert result["symbols"]["FIXTURE_GENERATION"]["options"] == ["overlap-new"], result
        lab.sample_cpu(worker, "held-old-new-overlap", start=cpu_start)
        lab.execute(anchor, probe + ["release"])
        previous = json.loads(json.loads(future.result(timeout=10).stdout)["body"])
        assert previous["action"] == "discard", previous
        assert previous["symbols"]["FIXTURE_GENERATION"]["options"] == ["overlap-old"], previous
    lab.record("assertion", case="actual-old-new-worker-overlap", result="PASS", old=sorted(old), during=sorted(during),
               native_memory_proven=lab.native)
    return {"result": "PASS", "scope": "actual held old worker and new worker; cgroup proof only in --native"}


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
