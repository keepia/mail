# Provisioning an agent

`keepia-mail agent` joins a server and publishes its validated role files. It needs
neither a database URL nor a KEK. This part does not reload services or activate a
store; `configuration_incomplete` is expected until the subsequent integration is
installed. See the [agent contract](../development/agent.md) for the exact files,
permissions and resource limits.

Prepare separate private identity, journal and staging volumes owned by uid65532,
mode0700. Give the agent only the role output volumes it manages. Dovecot output
directories must be0750, uid65532/group1000, with that supplemental group on the
agent; consumers mount these volumes read-only. The image creates the standard
mountpoints with these permissions. Never mount control's KEK or gate key into the
agent, or mount local agent keys into a gate or other consumer.

On control, create the server with `server add`, and use `server configure` to
install its actual role addresses. Put the one-time token into a private0600 file
inside a0700 directory on the target server. Do not put it in argv, an environment
variable, logs or a URL. An illustrative private-network invocation is:

```sh
keepia-mail agent --name mail-one --roles control,edge,store \
  --gates 172.29.2.20 \
  --private-net 172.29.1.0/24,172.29.2.0/24,172.29.4.0/24 \
  --mesh-net 172.29.8.0/24 --edge-gate-ipv4 172.29.2.20 \
  --token-file /var/lib/keepia/agent-token/token
```

Use the installation's actual private addresses. The agent connects through its
local gate, never directly to mesh or public endpoints. The default output roots
are `/var/lib/keepia/{store-gate,edge-gate,edge-replica,store-dovecot,edge-dovecot}`;
identity, journal and staging use `agent-identity`, `agent-journal` and
`agent-staging`. Each root has a corresponding `--<name>-dir` flag. Gate status
roots use `--store-gate-status-dir` and `--edge-gate-status-dir`.

An absent initial token leaves the process waiting. A valid existing identity
restarts without reading the token. The pinned server name, enabled roles, edge
private IP, deployment/server identity and accepted store identity cannot be
silently changed in place.

`join_outcome_unknown` means redemption may have consumed the token. Keep the
identity volume and its pending key/CSR; do not delete it, supply a new key, or
repeat an automatic rejoin. Recovery after key loss or an ambiguous join belongs
to a reviewed rejoin workflow for a lost agent key or certificate (planned,
not built yet).

`agent journal recovery required` means a durable identity/list/G/counter or file
invariant failed. Preserve both identity and journal and the role volumes. Do not
remove markers, reset counters, rewrite a lower control G as a higher value, or
restore only selected files to make the error disappear. A lower restored control
publication remains refused even after agent restart. Recovery of a simultaneous
control and agent disk rollback is not claimed.

**No image downgrade across the journal upgrade.** A release with journal
version 2 (keepia/mail#39) upgrades a version 1 journal once when the agent
starts. An older agent image refuses the upgraded journal with `agent journal
recovery required`; going back to it is not supported. Keep the journal volume
and start the newer image again.

`control_rollback: agent journal recovery required` identifies a lower control G,
conflicting content at an accepted G, or a signed list that regresses or conflicts
with accepted history. The agent stops and records `control_rollback` locally in
its journal, preserving every accepted floor, counter and published file. If that
diagnostic cannot be written, the terminal error also says persistence failed;
publication remains refused and diagnostic durability is not claimed. This does not
depend on the restored controller accepting a status report at the held G.

After a long control outage, public-list recovery can restore strict agent TLS.
It does not refresh an already-published consumer replica: the edge continues to
enforce its original signed deadline independently of agent/control health.
