"""Actual pinned Valkey ACL/replay/state experiment; all network is loopback."""
import argparse
import hashlib
import json
from pathlib import Path

from lab import Lab, ROOT


def run(lab):
    data = lab.scratch / (lab.run_id + "-valkey-data")
    data.mkdir(mode=0o777)
    data.chmod(0o777)  # Synthetic data only, behind private host scratch ancestor.
    server = ["valkey-server", "--bind", "127.0.0.1", "::1", "--port", "6379",
              "--protected-mode", "yes", "--aclfile", "/fixture/valkey.acl",
              "--dir", "/data", "--appendonly", "yes", "--appendfsync", "always",
              "--save", "", "--maxmemory", "16mb", "--maxmemory-policy", "noeviction"]
    mounts = [(ROOT, "/fixture"), (data, "/data", "writable")]
    container = lab.start("valkey", server, mounts=mounts, user="999:999")

    def command(*args, user="filter", current=None):
        result = lab.execute(current or container, ["valkey-cli", "--no-auth-warning", "--raw",
                             "--user", user, "-a", "fixture-" + user] + list(args), check=False)
        # valkey-cli reports server error replies on stdout with exit zero.
        if result.returncode:
            raise RuntimeError("Valkey transport failure: " + result.stderr)
        return result.stdout.strip()

    def expect(want, *args, **kwargs):
        got = command(*args, **kwargs)
        assert got == want, (args, want, got)
        lab.record("assertion", case="valkey-" + "-".join(args[:2]), result="PASS", value=got)

    def deny(fragment, *args, **kwargs):
        got = command(*args, **kwargs)
        assert fragment in got, (args, fragment, got)
        lab.record("assertion", case="valkey-denial-" + "-".join(args[:2]), result="PASS", value=got)

    lab.wait(container, ["valkey-cli", "--no-auth-warning", "--user", "filter", "-a", "fixture-filter", "PING"], marker="PONG")
    expect("PONG", "PING")
    unauth = lab.execute(container, ["valkey-cli", "PING"]).stdout
    assert "NOAUTH" in unauth
    expect("OK", "SET", "filter:health", "ready")
    deny("NOPERM", "GET", "filter:health", user="edge")
    deny("NOPERM", "SET", "edge:counter", "1")
    for args in (("CONFIG", "GET", "*"), ("ACL", "LIST"), ("FLUSHALL",), ("SCRIPT", "FLUSH")):
        deny("NOPERM", *args)
    deny("NOPERM", "PUBLISH", "edge:events", "fixture")
    expect("0", "PUBLISH", "filter:events", "fixture")
    deny("ACL failure in script", "EVAL", "return redis.call('GET','edge:counter')", "0")
    deny("not allowed from script", "EVAL", "return redis.call('CONFIG','GET','*')", "0")

    script = (ROOT / "debit.lua").read_text()
    sha = command("SCRIPT", "LOAD", script)
    assert sha == hashlib.sha1(script.encode()).hexdigest()
    keys = ["filter:ready", "filter:op:1", "filter:domain:a", "filter:domain:b"]

    def debit(operation="1", digest="digest-a", generation="generation-a", domains=None):
        selected = keys[:] if domains is None else keys[:2] + domains
        selected[1] = "filter:op:" + operation
        return command("EVALSHA", sha, str(len(selected)), *selected, generation, digest, "2", "600")

    assert "NOTREADY" in debit()
    expect("OK", "SET", "filter:ready", "generation-a")
    assert debit() == "debit"
    assert debit() == "replay"
    assert "CONFLICT" in debit(digest="changed-body")
    expect("1\n1", "MGET", keys[2], keys[3])
    assert debit("2") == "debit"
    assert "LIMIT" in debit("3", domains=["filter:domain:c", "filter:domain:b"])
    expect("", "GET", "filter:domain:c")
    expect("2\n2", "MGET", keys[2], keys[3])
    assert "NOTREADY" in debit(generation="wrong-generation")
    lab.record("assertion", case="atomic-replay-domain-debit", result="PASS")

    # Test actual noeviction admission failure, not a fabricated application error.
    expect("OK", "CONFIG", "SET", "maxmemory", "1", user="operator")
    deny("OOM", "SET", "filter:oom", "fixture")
    expect("OK", "CONFIG", "SET", "maxmemory", "16mb", user="operator")
    expect("", "GET", "filter:oom")
    expect("2\n2", "MGET", keys[2], keys[3])
    lab.record("state", kind="oom", readiness=command("GET", "filter:ready"))

    # Named host fixture directory preserves actual AOF across container restart.
    lab.sample_native(container, "before-explicit-restart")
    lab.command(["docker", "stop", "--time", "10", container])
    unavailable = lab.execute(container, ["valkey-cli", "PING"], check=False)
    assert unavailable.returncode != 0
    lab.command(["docker", "start", container])
    lab.wait(container, ["valkey-cli", "--no-auth-warning", "--user", "filter", "-a", "fixture-filter", "PING"], marker="PONG")
    expect("generation-a", "GET", "filter:ready")
    assert "NOSCRIPT" in debit()
    assert command("SCRIPT", "LOAD", script) == sha
    assert debit() == "replay"
    expect("2\n2", "MGET", keys[2], keys[3])
    lab.record("state", kind="persisted-process-and-container-restart", result="PASS")

    # A restore/cold generation must be explicitly re-armed, never inferred
    # from an old persisted operation ledger or a successful PING.
    expect("OK", "SET", "filter:ready", "generation-restored")
    assert "NOTREADY" in debit()
    expect("1", "DEL", "filter:ready")
    assert "NOTREADY" in debit()
    lab.record("state", kind="restored-and-empty-readiness", result="PASS")
    lab.record("valkey-acl-log", output=command("ACL", "LOG", "20", user="operator"))
    # Remove only this run's synthetic data as its owning container UID.
    lab.execute(container, ["sh", "-c", "rm -rf /data/appendonlydir /data/dump.rdb"])
    return {"result": "PASS", "scope": "actual Valkey fixture; not production rspamd policy"}


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--scratch", required=True)
    args = parser.parse_args()
    lab = Lab(args.scratch, {})
    try:
        print(json.dumps(run(lab)))
    finally:
        lab.close()
