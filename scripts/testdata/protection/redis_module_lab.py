"""Observe actual enabled rspamd module commands under a role-prefix ACL."""
import argparse
import json
import re
import subprocess
import threading

from lab import Lab, ROOT
from module_client import body


def run(lab, scans_only=False):
    anchor = lab.start("olefy", ["python3", "/fixture/intake.py"], mounts=[(ROOT, "/fixture")])
    valkey = lab.start("valkey", ["valkey-server", "--bind", "127.0.0.1", "--port", "6379",
                       "--aclfile", "/fixture/valkey-module.acl", "--save", "", "--appendonly", "no",
                       "--maxmemory", "16mb", "--maxmemory-policy", "noeviction"], network=anchor,
                       user="999:999", mounts=[(ROOT, "/fixture")], extra=["--tmpfs", "/data:rw,size=16m,mode=1777"])
    cli = ["valkey-cli", "--no-auth-warning", "--raw", "--user", "observer", "-a", "fixture-observer"]
    lab.wait(valkey, cli + ["PING"], marker="PONG")
    argv = ["docker", "exec", valkey, *cli, "MONITOR"]
    lab.record("monitor-start", argv=argv)
    process = subprocess.Popen(argv, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
    started, barrier = threading.Event(), threading.Event()
    lines, failures = [], []

    def observe():
        total = 0
        try:
            for line in iter(process.stdout.readline, ""):
                total += len(line)
                if total > 1024 * 1024 or len(line) > 131072:
                    raise ValueError("bounded monitor capture exceeded")
                lines.append(line.rstrip())
                if line.strip() == "OK":
                    started.set()
                if "fixture-observation-complete" in line:
                    barrier.set()
        except Exception as error:
            failures.append(str(error))
        finally:
            started.set()
    thread = threading.Thread(target=observe, daemon=True)
    thread.start()
    try:
        assert started.wait(5) and lines == ["OK"], (lines, failures)
        directory = lab.scratch / (lab.run_id + "-module-config")
        directory.mkdir(mode=0o755)
        directory.chmod(0o755)
        config = (ROOT / "rspamd.conf").read_text()
        first, end = config.index('worker "rspamd_proxy"'), config.index('modules {')
        config = (config[:first] + config[end:]).replace("greylist = null", "greylist = 0")
        config += '''
worker "controller" { bind_socket="127.0.0.1:11334"; count=1; password="fixture-controller"; enable_password="fixture-controller"; }
redis { servers="127.0.0.1:6379"; username="filter"; password="fixture-filter"; }
greylist { check_local=true; key_prefix="filter:grey:"; timeout=60s; expire=600s; greylist_min_score=0; }
ratelimit { allow_local=true; prefix="filter:rate:"; lfb_cache_prefix="filter:rate:filled";
  rates { to { bucket { burst=100; rate="1 / 1m"; } } } }
classifier "bayes" { backend="redis"; prefix="filter:bayes"; cache_prefix="filter:learned";
  cache {}; new_schema=true; min_tokens=5; min_learns=1;
  statfile { symbol="filter:BAYES_HAM"; spam=false; }
  statfile { symbol="filter:BAYES_SPAM"; spam=true; }
}
'''
        active = directory / "rspamd.conf"
        active.write_text(config)
        active.chmod(0o644)
        worker = lab.start("rspamd", ["sh", "-c", "rspamadm configtest -c /config/rspamd.conf && exec rspamd -f -c /config/rspamd.conf"],
                           network=anchor, mounts=[(ROOT, "/fixture"), (directory, "/config")])
        lab.wait(anchor, ["python3", "/fixture/client.py", "ping"], marker="pong")
        results = []
        operations = (("scan", "ham"), ("scan", "spam")) if scans_only else (("learn", "ham"), ("learn", "spam"), ("scan", "ham"), ("scan", "spam"))
        for mode, kind in operations:
            lab.message("module-" + mode + "-" + kind, body(kind))
            result = json.loads(lab.execute(anchor, ["python3", "/fixture/module_client.py", mode, kind]).stdout)
            results.append(result)
            lab.record("rspamd-module-result", **result)
        lab.execute(valkey, cli + ["ECHO", "fixture-observation-complete"])
        assert barrier.wait(5) and not failures, failures
        command_names = sorted({match.group(1).upper() for line in lines
                                if (match := re.search(r'\] "([^"]+)"', line))})
        acl = lab.execute(valkey, cli + ["ACL", "LOG", "20"]).stdout
        logs = lab.command(["docker", "logs", "--tail", "200", worker]).stderr
        scripts = dict(re.findall(r"uploaded redis script from file: ([^ ]+).*sha: ([a-f0-9]{40})", logs))
        lab.record("rspamd-module-monitor", commands=command_names, scripts=scripts, lines=lines, acl_log=acl, worker_log=logs)
        assert "SCRIPT" in command_names and "EVALSHA" in command_names, command_names
        # This investigation preserves an incompatibility rather than granting
        # wildcard keys to make upstream scripts' pseudo-KEYS pass the ACL.
        assert "reason\nkey\ncontext\ntoplevel" in acl and "cmd=evalsha user=filter" in acl, acl
        assert "ratelimit_check.lua" in scripts and "bayes_stat.lua" in scripts, scripts
        lab.record("incompatibility", case="upstream-script-pseudo-keys-versus-role-prefix",
                   production_blocker=True, results=results)
        return {"result": "PASS", "scope": "observed stock module incompatibility; production ACL remains blocked",
                "commands": command_names}
    finally:
        process.terminate()
        try:
            process.wait(timeout=5)
        except subprocess.TimeoutExpired:
            process.kill()
            process.wait(timeout=5)
        thread.join(timeout=5)


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--scratch", required=True)
    parser.add_argument("--olefy-image", required=True)
    parser.add_argument("--scans-only", action="store_true")
    args = parser.parse_args()
    lab = Lab(args.scratch, {"olefy": args.olefy_image})
    try:
        print(json.dumps(run(lab, args.scans_only)))
    finally:
        lab.close()
