"""Real rspamd proxy -> two fixture mTLS relays -> real worker, IPv4/IPv6."""
import argparse
import json

from client import message
from lab import Lab, ROOT


def run(lab):
    directory = lab.scratch / (lab.run_id + "-gates")
    directory.mkdir(mode=0o755)
    directory.chmod(0o755)
    def openssl(*args):
        lab.command(["openssl", *args])
    openssl("req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1", "-subj", "/CN=fixture-ca",
            "-keyout", str(directory / "ca.key"), "-out", str(directory / "ca.pem"))
    for role, name, usage in (("egress", "edge.fixture.test", "clientAuth"), ("ingress", "worker.fixture.test", "serverAuth")):
        openssl("req", "-new", "-newkey", "rsa:2048", "-nodes", "-subj", "/CN=" + name,
                "-keyout", str(directory / (role + ".key")), "-out", str(directory / (role + ".csr")))
        extension = directory / (role + ".ext")
        extension.write_text("subjectAltName=DNS:" + name + "\nextendedKeyUsage=" + usage + "\n")
        openssl("x509", "-req", "-days", "1", "-in", str(directory / (role + ".csr")),
                "-CA", str(directory / "ca.pem"), "-CAkey", str(directory / "ca.key"), "-CAcreateserial",
                "-extfile", str(extension), "-out", str(directory / (role + ".pem")))
    for path in directory.iterdir():
        # Disposable synthetic certificates only, not role-key confinement proof.
        path.chmod(0o644)
    config = (ROOT / "rspamd.conf").read_text()
    first, end = config.index('worker "rspamd_proxy"'), config.index('modules {')
    proxies = ""
    for host in ("127.0.0.1", "[::1]"):
        proxies += ('worker "rspamd_proxy" { bind_socket = "' + host + ':11332"; count=1; milter=true; timeout=5s; '
                    'allow_file_and_shm_inputs=false; upstream "fixture" { default=yes; hosts="' + host + ':13334"; } }\n')
    active = directory / "rspamd.conf"
    active.write_text(config[:first] + config[end:])
    active.chmod(0o644)
    proxy_config = directory / "proxy.conf"
    proxy_config.write_text(config[:config.index('worker "normal"')] + proxies + config[end:])
    proxy_config.chmod(0o644)
    anchor = lab.start("olefy", ["python3", "/fixture/intake.py"], mounts=[(ROOT, "/fixture")])
    gates = []
    lab.own_images["gate"] = lab.own_images["olefy"]
    for mode in ("ingress", "egress"):
        gates.append(lab.start("gate", ["python3", "/fixture/tls_gate.py", mode], network=anchor,
                              mounts=[(ROOT, "/fixture"), (directory, "/certs")]))
    lab.start("rspamd", ["rspamd", "-f", "-c", "/config/rspamd.conf"], network=anchor,
              mounts=[(ROOT, "/fixture"), (directory, "/config")])
    lab.own_images["proxy"] = lab.image("rspamd")["Id"]
    lab.start("proxy", ["rspamd", "-f", "-c", "/config/proxy.conf"], network=anchor,
              mounts=[(ROOT, "/fixture"), (directory, "/config")])
    probe = ["python3", "/fixture/client.py"]
    for family in (4, 6):
        lab.wait(anchor, probe + ["gate-ping", "--family", str(family)], marker='"status": "ready"')

    def forwards(gate, family):
        logs = lab.command(["docker", "logs", gate]).stdout
        return sum(json.loads(line).get("family") == family and
                   json.loads(line).get("event") == "authenticated-forward"
                   for line in logs.splitlines() if line.startswith("{"))

    for family in (4, 6):
        before = {gate: forwards(gate, family) for gate in gates}
        lab.message("gated-milter-v" + str(family), message("clean"))
        result = json.loads(lab.execute(anchor, probe + ["milter", "--family", str(family)]).stdout)
        assert result["terminal"] == "a", result
        for gate in gates:
            assert forwards(gate, family) > before[gate], (gate, family, before)
        lab.record("assertion", case="proxy-fixture-mtls-gates-worker-v" + str(family), result="PASS")
    return {"result": "PASS", "scope": "fixture mutualTLS paths; not production gate authorization or cgroup proof"}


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
