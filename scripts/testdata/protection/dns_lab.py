"""Actual Unbound against a local fake authority and missing anchor startup."""
import argparse
import json

from lab import Lab, ROOT


def run(lab):
    directory = lab.scratch / (lab.run_id + "-dns")
    directory.mkdir(mode=0o755)
    directory.chmod(0o755)
    config = '''server:
  username: ""
  chroot: ""
  directory: "/tmp"
  pidfile: ""
  do-daemonize: no
  use-syslog: no
  logfile: ""
  interface: 127.0.0.1
  interface: ::1
  port: 15354
  do-not-query-localhost: no
  access-control: 127.0.0.0/8 allow
  access-control: ::1 allow
  module-config: "iterator"
  local-zone: "test." nodefault
  outgoing-range: 16
  num-queries-per-thread: 16
  msg-cache-size: 1m
  rrset-cache-size: 1m
forward-zone:
  name: "."
  forward-addr: 127.0.0.1@15353
'''
    for name, text in (("iterator.conf", config), ("validator.conf", config.replace('"iterator"', '"validator iterator"')
        .replace('  outgoing-range:', '  trust-anchor: "fixture.test. 60 IN DS 12345 8 2 ' + 'AB' * 32 + '"\n  outgoing-range:')),
        ("missing-anchor.conf", config.replace('"iterator"', '"validator iterator"')
         .replace('  outgoing-range:', '  auto-trust-anchor-file: "/tmp/absent-root.key"\n  outgoing-range:'))):
        path = directory / name
        path.write_text(text)
        path.chmod(0o644)
    anchor = lab.start("olefy", ["python3", "/fixture/dns_fixture.py", "serve"], mounts=[(ROOT, "/fixture")])
    resolver = lab.start("unbound", ["unbound", "-d", "-c", "/config/iterator.conf"], network=anchor,
                         mounts=[(ROOT, "/fixture"), (directory, "/config")])
    probe = ["python3", "/fixture/dns_fixture.py", "query"]
    lab.wait(anchor, probe + ["health.fixture.test", "1", "15354", "4"], marker='"rcode": 0')
    for family in (4, 6):
        for name, kind in (("database.fixture.test", 1), ("data.fixture.test", 28), ("current.fixture.test", 16)):
            result = json.loads(lab.execute(anchor, probe + [name, str(kind), "15354", str(family)]).stdout)
            assert result["rcode"] == 0 and result["answers"] == 1 and not result["authenticated"], result
            lab.record("assertion", case="fake-dns-iterator", result="PASS", family=family, type=kind, wire=result)
    # A separate validator uses another port; no live root/provider endpoint.
    validator_path = directory / "validator.conf"
    validator_path.write_text(validator_path.read_text().replace("15354", "15355"))
    validator = lab.start("unbound", ["unbound", "-d", "-c", "/config/validator.conf"], network=anchor,
                         mounts=[(ROOT, "/fixture"), (directory, "/config")])
    lab.wait(anchor, probe + ["unsigned.fixture.test", "1", "15355", "4"], marker='"rcode": 2')
    absent = lab.execute(resolver, ["sh", "-c", "command -v unbound-anchor; command -v unbound-host"], check=False)
    assert absent.returncode != 0 and not absent.stdout.strip(), absent
    missing = lab.execute(resolver, ["unbound", "-d", "-c", "/config/missing-anchor.conf"], check=False, timeout=5)
    assert missing.returncode != 0 and "error reading auto-trust-anchor-file" in missing.stderr and "failed to init modules" in missing.stderr, missing
    lab.record("incompatibility", case="resolver-anchor-bootstrap-absent", production_blocker=True,
               facts=["actual image has no unbound-anchor/unbound-host", "missing auto-trust-anchor startup fails",
                      "iterator accepts unsigned fake records; explicit validator rejects unsigned anchored zone"],
               actual_signed_bootstrap_refresh="not runnable in current image; no fake signature success substituted")
    lab.command(["docker", "logs", anchor])
    return {"result": "PASS", "scope": "local DNS and actual missing-anchor blockers; signed refresh remains unproven"}


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--scratch", required=True)
    parser.add_argument("--olefy-image", required=True)
    parser.add_argument("--unbound-image", required=True)
    args = parser.parse_args()
    lab = Lab(args.scratch, {"olefy": args.olefy_image, "unbound": args.unbound_image})
    try:
        print(json.dumps(run(lab)))
    finally:
        lab.close()
