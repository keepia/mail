# Edge service

`keepia-mail edge` is the local lookup service of the edge role
([architecture](architecture.md) section 3). It reads the
[validated replica](edge-contracts.md) that the agent writes and serves
Postfix socketmaps, a loopback health endpoint and the agent's status
socket, each over a private socket. It opens no database, has no network
listener beyond loopback, contacts no agent or control endpoint and writes
no credentials. Without a pinned identity and a valid, fresh replica every
answer is a temporary failure.

This page covers part 1 of keepia/mail#4 (keepia/mail#33): the core, the
maps and the status socket. Dovecot authentication over the Lua passdb is
part 2 (keepia/mail#34); the Compose service, its volumes and groups are
part 3 (keepia/mail#35). The agent's replica writer and status reader are
keepia/mail#2; production Postfix map wiring is keepia/mail#5.

## Startup and private paths

| Flag | Default and requirement |
|---|---|
| `--replica-dir` | `/var/lib/keepia-edge`: agent RW, edge RO; owner 65532, mode 0700 |
| `--identity-file` | `/var/lib/keepia-edge/identity.json`: exactly `<replica-dir>/identity.json`; owner 65532, mode 0400 |
| `--edge-gate-ip` | required: canonical IPv4 literal of this edge's private gate |
| `--map-socket` | `/run/keepia-edge-maps/maps.sock`: edge RW, Postfix RO |
| `--status-socket` | `/run/keepia-edge-status/status.sock`: edge RW, agent RO |
| `--health-listen` | `127.0.0.1:8083`: a numeric loopback address only |

The replica directory and the two socket directories are absolute, clean,
distinct and do not contain each other; the socket basenames are fixed.
A configuration outside these rules is refused before anything is bound.

| Socket | Parent | Socket mode | Group |
|---|---|---|---|
| maps | owner 65532, group 2525, mode 0750 | 0660 | 2525 (Postfix's supplementary group) |
| status | owner 65532, mode 0700 | 0600 | unchanged (owner only) |

The service runs with the supplementary group 2525. Binding walks the
parent without following symlinks, checks owner, group and mode on the
directory descriptor, takes a lock on it and binds relative to that
descriptor. A second edge process, a live listener, a regular file, a
foreign socket or a symlink is never removed to force a start; an owned
stale socket is replaced only after a connection to it is refused
(`ECONNREFUSED`; any other dial error, such as `EACCES`, keeps it). The
socket's inode is recorded right after binding; on exit the service removes
only that inode. The owner check on an existing socket is not tested: it
needs a second uid.

The identity file is a closed JSON object with exactly `deployment_id`
(32 lowercase hex characters) and `edge_server_id` (a positive 64-bit
integer), at most 1024 bytes; unknown, duplicate or null members are
refused. A symlink, FIFO, device, wrong owner, wrong mode or a parent open
to group or others is refused without blocking. With `--edge-gate-ip` it
pins the loader identity for the process lifetime; a different identity
needs a restart.

The identity is read every two seconds until it is pinned, so provisioning
after the start needs no restart and no dependency on agent health. An
absent identity is *waiting*; a present but unusable one is *refused*
(status `identity_refused`) and is read again on the next round. Once
pinned, the loader watches atomic renames of `replica.json` and rereads it
every minute ([edge contracts](edge-contracts.md), "Bounds and atomicity").

`GET /healthz` on the loopback address is liveness for Docker. It returns
JSON with `Generation`, `Loaded`, `StoreReady` and `ReloadError`; HTTP 200
needs a loaded replica and a ready store, everything else is 503. A
refused later candidate keeps the applied replica and health stays as it
was; the status socket reports the refusal.

## Postfix socketmaps

The map socket speaks netstrings: a canonical decimal length (at most four
digits, no leading zero), a colon, exactly that many bytes, a comma. A
request is a map name, one space and the key, at most 4096 bytes. A
connection may send requests one after another. Malformed frames close the
connection; a malformed request (unknown map, empty key, a space, tab,
CR, LF or NUL in the key) gets `TEMP unavailable`.

| Map | Lookup ([edge contracts](edge-contracts.md)) | `OK` value |
|---|---|---|
| `domains` | canonical and alias domains, also inactive ones | `1` |
| `mailboxes` | complete recipient resolution | `1` |
| `aliases` | a required complete rewrite only, never a bare `@domain` | comma-separated canonical recipients |
| `sender_logins` | canonical SMTP identities owning the sender | comma-separated canonical logins |

Replies are `OK <value>`, `NOTFOUND` or `TEMP unavailable`. A temporary
result is never turned into `NOTFOUND` or `PERM`; Postfix defers it (451).
A reply is at most 64 KiB including its prefix; a longer complete result is
`TEMP`, never truncated. There are at most 128 accepted connections, held
before accept so idle clients cannot allocate more; read and write
deadlines are two seconds per request.

**Store deadline.** Before the first load, and from the store deadline on
(`CRL.NextUpdate - 24h` or the anchor's end, whichever is earlier), every
map answers `TEMP`, `domains` and `sender_logins` included, and also keys
that would be `NOTFOUND`. Readiness is checked before and after each
lookup, so a deadline crossed during a lookup tempfails it too. Postfix
then defers every recipient, also foreign ones, so a stale edge neither
rejects nor relays. A valid higher publication restores the maps.

Recipient semantics as Postfix applies them (tested with real Postfix,
below): a disabled exact mailbox is not rescued by the catch-all; an
inactive exact alias falls through to the catch-all; an active alias whose
targets are all disabled is unknown; an alias with an unroutable active
target defers as a whole; unknown, disabled and inactive-domain recipients
get the same `550 5.1.1` text (R-DISABLED-AS-UNKNOWN); unauthenticated
foreign recipients get `554` (no relay), also with the null sender.

## Status socket

The agent reads the edge's applied state from the status socket
(keepia/mail#2), as it does for the gates. Admission is the gate status
socket's: `GET /status` only (no query, body or other path), no keep-alive,
at most 4 raw connections (a fifth is closed at accept), 2 handlers at a
time, a 1 s header deadline and an absolute 2 s deadline per connection,
headers bounded by `MaxHeaderBytes: 4096` (net/http allows about 4 KiB
of slack on top, so roughly 8 KiB in practice) and at most 4 KiB of response.

Schema 1 has exactly these fields; it carries no credentials, routes or
user data:

| Field | Meaning |
|---|---|
| `schema` | `1` |
| `ready` | a replica is applied, no candidate is refused and the store is ready now (time is checked on every read) |
| `applied_generation` | the applied generation (uint64), or `null` before the first load |
| `replica_sha256` | SHA-256 (hex) of the applied `replica.json` bytes; empty before the first load |
| `refusal_code` | empty when ready, else one code below |
| `store_deadline` | the applied replica's store deadline, RFC 3339 UTC; empty before the first load |
| `counters` | the closed key set below, unsigned integers |

| `refusal_code` | When (first match wins) |
|---|---|
| `stopped` | the service is shutting down |
| `identity_refused` | the identity file is present but unusable |
| `candidate_refused` | the last candidate was refused: invalid, unreadable, a rollback, a different file at the applied generation, or empty after a nonempty one |
| `expired` | the applied replica is past its store deadline |
| `waiting` | no identity, no replica yet, or a replica not yet valid |

A refused candidate keeps `applied_generation`, `replica_sha256` and
`store_deadline` of the applied replica and sets `ready=false`; the maps
keep answering from the applied replica until its own deadline. An absent
`replica.json` is no candidate. The next candidate that is applied, or that
equals the applied one byte for byte, clears the refusal. The agent maps
the edge component to `{applied_generation, sha256: replica_sha256,
healthy: ready}` ([agent API](agent-api.md)).

| Counter | Counts |
|---|---|
| `auth_requests` | authentication and LMTP lookup requests |
| `auth_ok` | `ok` verdicts |
| `auth_failed` | `auth_failed` verdicts |
| `auth_tempfail` | `tempfail` verdicts |
| `closes_client_first` | auth connections the client closed first |
| `closes_server_idle` | auth connections the server closed at its idle timeout |
| `queue_full` | logins refused because the password queue was full |

All seven keys are always present. They count the auth socket, which
part 2 adds; until then they stay 0. They are process counters and start
at 0 on every start. The agent's own `local_counter` stays the agent's.

## Tests

Focused checks (in the Linux test container; CI runs everything):

```sh
go test -race -shuffle=on -count=1 ./internal/edge ./internal/edgereplica
go test -race -count=1 -run '^TestEdgeCommand' ./cmd/keepia-mail
```

They cover configuration refusal, socket modes and groups, stale-socket
recovery, the parent lock, the refused-only removal and the owned-inode
cleanup, identity sources and duplicate or null identity members, the identity wait, connection admission,
netstring framing, the map semantics, the store deadline, status schema 1
with every refusal code and its admission bounds. Tests wait for signals
or a fake clock, never for time.

`scripts/edge-postfix-test.sh` runs real Postfix against the real service
(`keepia-mail edge` built from the checkout, inside the verified Keepia
image) with synthetic signed replicas, `network=none` containers and no
`DATA`. It checks `postmap` for all four maps and unauthenticated `RCPT`
and relay replies through: no identity or replica (every map `TEMP`,
every recipient 451, health 503, status `waiting`); generation 1 (the
recipient semantics above); an alias with an unroutable target (451 as a
whole, a healthy recipient 250); a publication past its store deadline
(every map `TEMP`, every recipient 451, status `expired`); renewal; and a
stopped and restarted service. CI runs it natively on amd64 and arm64 in
the `compose` job with the verified Keepia and Postfix images:

```sh
KEEPIA_EDGE_TEST_IMAGE=sha256:<verified keepia image ID> \
KEEPIA_POSTFIX_TEST_IMAGE=sha256:<verified postfix image ID> \
  sh scripts/edge-postfix-test.sh
```

SASL, sender ownership and authenticated relay checks come with part 2;
socket access from other containers, the Compose service and the native
384 MiB workload with part 3.
