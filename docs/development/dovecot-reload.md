# Stock Dovecot reload measurement (#37)

Part 1 of #2 (plan revision 2, step 1; maintainer decisions on Q1 and Q2 in
#2). It measures whether a stock `doveadm reload` of the source-built
`mail-dovecot` image (Dovecot 2.4.5) keeps old sessions alive within the
container limits, with the service limits chosen in Q2 (b). Nothing here
changes production: the fixture configurations live in
`scripts/testdata/dovecot-reload/` and are never mounted by Compose.

**Result on arm64 (local), measured at the first limits (256 MiB, pids 160,
16 MiB `base_dir` tmpfs, auth-worker 8):** M2-CPU and M3 pass; M1, M2 and M4
failed in part. The maintainer's decisions on #2 (2026-12-06) and the fix
round give:

- **M2: K_old = 1 at the edge limits of 384 MiB, pids 200, 32 MiB
  `base_dir` tmpfs, auth-worker 16** (as on `main`), measured with a
  realistic load: each pinned generation starts 16 auth-workers, keeps 10–12
  login processes and costs about 100 MB
  ([figures](#old-generations-at-the-new-limits)). **Maintainer decision
  (#2, 2026-12-06): keep these limits with a budget of one old generation.
  Before a reload, if an older generation still holds sessions, the agent
  kicks that generation's sessions first, then reloads** (#39, #40). M2
  requires K_old ≥ 1 and measures kick-then-reload: K stays 1 at 74 % of
  384 MiB, while the same reload without the kick reaches 98 %. This
  replaces the plan's budget p ≤ K_old − 2 with K_old ≥ 3.
- **M1: the failed logins after an edge reload are a Dovecot 2.4.5 auth
  limit.** The auth process opens up to 16 auth-worker connections even when
  the service's `process_limit` is lower; the connections above the limit
  are never served and their logins fail after about 10 s. From 16 up it
  stays within the limit, except in the window after a start or reload,
  before its first worker has answered: a burst of lookups then opens more
  connections than the limit at 16 too
  ([M1](#m1-sessions-survive-edge-store-both-5-reloads-each)). With
  `process_limit = 16` (`main` since #46, now the fixture's) every TLS login
  burst passed, up to 48 at once; the counter-proof with 8 fails again. After
  each reload the agent answers one lookup first (warm-up), which narrows the
  window.
- **M4: the unanswered key refusals come from `Connection: close`.** Dovecot
  2.4.5 answers a wrong or missing key with 401 on a connection the client
  keeps open, but never answers it when the request asks to close the
  connection (as the probe's did, and as every HTTP/1.0 client does), and
  the doveadm process stays busy with it. Any peer that reaches the listener
  can block the API this way, and two idle TCP connections block it as well
  (`client_limit 1`, `process_limit 2`). **Consequence for #40:** the doveadm
  HTTP API is served only on a Unix socket that only the agent can open.

## Running it

```sh
KEEPIA_DOVECOT_TEST_IMAGE=<verified mail-dovecot image ID> \
KEEPIA_GATE_TEST_IMAGE=<verified Keepia image ID> \
  bash scripts/dovecot-reload-test.sh
```

CI runs it natively in both compose jobs (`compose`, `compose (arm64)`) with
the images built, loaded and verified earlier in the job
(`check-image-pins -verify-built`). The script needs Docker with cgroup v2,
Go and `jq`. Every container, network and volume it creates carries a random
`keepia-reload-<hex>` prefix and is removed at its end, on success and on
failure; on failure it first prints the last Dovecot log lines.
`RELOAD_PHASES` (default: all, in order
`kill seed workload m1 marker m2cpu m2 m2proofs m3 m4 n5`) runs a subset
while developing; the phases depend on `kill` and `seed`.

Output lines: `PASS`/`FAIL` per named check, `RESULT` for figures and
`COUNTER-PROOF` for each mutation whose named check failed as it must.

## Topology and fixture

Probe → edge Dovecot (proxy, imaps/pop3s and LMTP) → real edge gate (egress)
→ real store gate (mTLS, `keepia-mail gate`) → store Dovecot. Sessions beyond
the store's capacity go to an unmeasured sink Dovecot behind a second real
store gate. `tools/dovecot-reload-probe` is one static binary in four roles:
the driver (IMAP, POP3 and LMTP clients, greetings, the doveadm HTTP API), one
cgroup sampler per measured container (joined to its PID namespace, cgroup
v2 read-only), the synthetic PKI writer and the gate positive control.

| Parameter | Edge | Store |
|---|---|---|
| Memory (no swap) | 384 MiB (measured at 256 MiB) | 512 MiB |
| pids | 200 (measured at 160) | 256 |
| CPUs | 2 | 2 |
| Capabilities | none but `SYS_CHROOT`, `no-new-privileges` | same |
| User, root | 1000:1000, read-only root | same |
| tmpfs | `/run/dovecot` (`base_dir`) 32 MiB (measured at 16), `/tmp` 16 MiB | same |
| `shutdown_clients` | `no` (`yes` only in the counter-proof) | same |
| Services | imap-login and pop3-login high-performance (`restart_request_count = unlimited`), `client_limit = 64`, process_limit 12 / 4, `process_min_avail = 2`; lmtp `client_limit = 1`, process_limit 10; auth-worker 16 (measured at 8); doveadm process_limit 2, client_limit 1 | `imap` and `pop3` one process per session |
| Start | `keepia-dovecot-start`: a fresh 128-bit `KEEPIA_START` per start, imported with `import_environment` | same |

The edge limits are the maintainer's decision of 2026-12-06 on #2 (they
supersede 256 MiB and pids 160 of Q2); the store keeps its limits, with the
same 32 MiB `base_dir` tmpfs. Production Compose today has no read-only root
and no tmpfs there. The figures under Results were measured at the first
limits, where marked.

Material is agent-shaped: `keepia.conf` (written last, atomically) points to a
material set directory and carries the API key and `login_greeting = Keepia
ready <T> %{env:KEEPIA_START}`; `users` and `master` are passwd-files. Edge
passwords are SHA512-CRYPT with 50,000 rounds so that a login burst queues work
for the auth-workers.

Workload: 512 edge-proxied sessions (41 on the store: 31 IMAP and 10 POP3; 471
on the sink), every IMAP session `SELECT INBOX` and in `IDLE`; LMTP at the
edge's process limit (10 held transactions, at `RCPT`).

## Results (arm64, OrbStack, local)

Unless marked otherwise, measured at the first limits (256 MiB, pids 160,
16 MiB tmpfs, auth-worker 8). Figures from five full local runs on
OrbStack's arm64 engine (Apple M-series host, Dovecot 2.4.5 image built from
this tree; M3, M4 and N5 from the later runs, after fixture fixes), and from
focused runs of the fix round at the new limits; where runs differ, the
range is given.

### Kill time and hold

With `shutdown_clients = yes` (counter-proof run) old sessions end 30.0 s
after the reload on edge and store (edge: proxied IMAP and POP3 sessions see
EOF; store: IMAP gets `* BYE Server shutting down.`, POP3 EOF). The M1 hold
after each reload is therefore 38 s (kill time × 1.2 + 2 s), waited on after
the new marker was seen.

### Baselines and workload

| | Edge | Store |
|---|---|---|
| Idle baseline | 27 MB, 11 pids | 9 MB, 7 pids |
| With the workload | 163–168 MB, 25 pids (window max 30) | 56–57 MB, 48 pids |
| Processes | auth 1, auth-worker 8, config 1, imap-login 7, pop3-login 3, shared 5 | auth 1, config 1, imap 31, pop3 10, shared 5 |

Per session at the edge (both TLS legs): 247–267 KiB (anonymous memory about
134 MiB for 512 sessions), inside Q2's prediction of 0.15–0.35 MiB. This
divides the whole rise from the idle baseline by 512, so it includes the 8
auth-workers the burst started (about 11 MB, 22 KiB per session); at 16
workers the same figure is 271–284 KiB. The
workload opens in 6–7 s; the login burst starts all 8 auth-workers (cap 8).
At the new limits (fix round, two runs) the workload starts all 16 workers:
edge 162.5–168.2 MB, 33 pids (window max 37).

### M1: sessions survive (edge, store, both; 5 reloads each)

- All 512 sessions kept their TCP connection through all 15 reloads: tagged
  OK for `DONE`, `NOOP` and `FETCH`, no BYE, no reconnect.
- The 10 LMTP transactions held at `RCPT` across each series completed with
  250.
- New connections showed the new marker after every reload. SIGHUP (API
  `reload`) to new marker: p95 0.041–0.074 s, max 0.085 s.
- CPU time per reload (cgroup `usage_usec`): edge 49–97 ms, store 33–58 ms.
- Window maxima: edge 198–230 MB of 256 MiB (≤ 86 %), 45–57 pids; store
  74–111 MB of 512 MiB, 63–69 pids.
- **Failure at auth-worker 8: logins right after an edge reload.** The
  fixture opens 16 new sessions (a burst, 16 at once) right after each
  reload. In four full runs, 1–8 of the 16 failed with `NO [UNAVAILABLE]
  Temporary authentication failure` after 30 of the 40 edge-only or both-side
  reloads (mostly 8), and after none of the 20 store-only reloads. The edge
  log shows `service(auth-worker): process_limit (8) reached, client
  connections are being dropped` for about 10 s, then `auth-worker: Aborted
  PASSV request … Worker process died unexpectedly`.
- **Cause (focused runs in the fix rounds; each trial a reload, then N logins
  at once).** It is not the reload as such:
  - With the old generation pinned by 40 sessions and its 16 workers alive,
    a new generation started 16 workers of its own (32 in all) and every
    login passed: old workers do not count against the new generation.
  - Without a reload, at `process_limit = 8`, 16 logins at once failed the
    same way (8 of 16) with 8 workers already running.
  - Below 16 it fails intermittently: `process_limit` 8 with 12–32 logins
    at once lost 2–8 in 7 of 13 trials; 10 with 16 lost 5 in 1 trial; 12
    with 48 lost 11 in 1 of 4 trials. Every failing trial logged
    `process_limit reached` for about 10 s.
  - From 16 up it does not: 16 with 32 or 48 at once, 9 trials; 20 with 48,
    3 trials; 30 with 48, 1 trial. All logins passed, no `process_limit`
    warning, and the worker count equalled the limit (16, 20, 30).

  So the auth process of 2.4.5 may open up to 16 auth-worker connections
  even when `process_limit` is lower, and stays within the limit from 16 up
  except in the window after a start or reload (next bullets).
  The connections above the limit wait in the listener unserved, and the
  requests sent on them fail after about 10 s. A reload makes it likely
  because the new generation starts without workers, so a burst opens many
  connections at once. (The first fix round's "48 at once" figures were 16 at
  once: the driver ran its commands one after the other; the open width is a
  parameter now.)
- **With `process_limit = 16`** (the value on `main`, now the fixture's) one
  M1 run passed all 15 bursts, and the focused bursts above passed. M1
  requires every burst to pass; the counter-proof sets 8 and opens 32 at
  once.
- **Bound for the design:** the edge's auth-worker `process_limit` must stay
  at least 16; a lower value turns a login burst into failed logins.
- **At 16 too, right after a reload (#47's review, reproduced here).** The
  auth process learns the auth-worker `process_limit` from its first worker
  (#37, note from #47's delta review). Before that, a
  burst of lookups opens more worker connections than the limit; the master
  drops the excess (`process_limit (16) reached`) and the requests queued on
  them fail as `internal auth failure` (temporary; no refusal). After every
  reload the new auth process starts without workers, so the window opens
  again. M1's TLS burst (16 logins at once, each after a TLS handshake) does
  not reach it: its lookups arrive spread out. 32 lookups at once on the
  auth-client socket (`doveadm auth test`, inside the container) right after
  `doveadm reload` do: in a focused run, 6–7 of 32 failed with worker drops
  in 2 of 3 trials, and 9–14 more failed to connect to `auth-client` while
  the new auth process was starting. With one lookup answered first (a
  warm-up) and then the same 32, 5 of 5 trials passed 32 of 32 with no
  `process_limit` warning. In the M1 run of the second fix round: 3, 16 and
  15 of 32 lost to worker drops without warm-up, 32 of 32 three times with
  it. A one-second pause without a lookup also passed
  (3 of 3), but nothing guarantees it.
- **M1 now records and asserts this:** three trials without warm-up are
  recorded (ok, worker drops, connect errors, warnings per trial); three
  trials with the warm-up must pass 32 of 32 with no warning.
- **Mitigation for #40:** after each reload the agent issues one passdb
  lookup through the new generation's auth (and waits for its answer) before
  it reports the reload as applied; Dovecot 2.4.5 has no setting that bounds
  the auth process's worker connections (`doveconf -a` lists none besides
  the service's `process_limit`). The warm-up narrows the window but does
  not close it: lookups that arrive between the reload and the first
  answered one can still open too many worker connections and lose logins.
  Its value is that every later burst finds the limit learned. Logins that
  fall into the window get a temporary failure and retry.

### M2-CPU (two busy loops per container, pinger on 64 sessions, 6 reloads per role)

- SIGHUP to new marker: p95 0.092–0.105 s (criterion ≤ 5 s).
- `NOOP` on old sessions during the reloads: p50 1.8–2.1 ms, p95 7.8–9.5 ms,
  max 30–107 ms (criterion ≤ 1 s); 6,200–8,100 NOOPs per run, 0 errors, 0
  timeouts.
- Held LMTP transactions completed with 250.
- Throttling over the run: edge 56 of 60 periods throttled, 1.15 s
  `throttled_usec`; store 57 of 60, 0.77 s.
- Cgroup CPU per reload 0.79–0.90 s; this includes the competitor, which
  shares the cgroup, so it is not the reload's own cost (see M1 for that).

### M2: overlap within limits (edge limit 268,435,456 bytes, 160 pids)

First load (these runs): each step opened 16 sessions in a fresh generation,
which pinned the 2 + 2 login processes of `process_min_avail` and started 8
auth-workers; it held 10 LMTP transactions and measured the window maximum.
The pinning check was recorded, not enforced. The second fix round replaced
this load (see "Old generations at the new limits").

| K old | Edge memory peak | % of 256 MiB | Edge pids peak | Edge `base_dir` tmpfs | Store memory peak | Store pids | Result |
|---|---|---|---|---|---|---|---|
| 1 | 209.0–214.9 MB | 77.9–80.1 % | 41 | 6.4 of 16 MiB | 75 MB | 55 | pass |
| 2 | 235.3–241.8 MB | 87.6–90.1 % | 56 | 10.7 MiB | 81 MB | 57 | pass in 4 of 5 runs (90.08 % in one) |
| 3 | 260.6–268.4 MB | 97.1–99.99 % | 71 | 14.9 MiB | 86 MB | 59 | **fail** in every run |
| 4 | — | — | — | 16 MiB (full) | — | — | **fail**: config panics, reload and new logins fail |
| 5 | — | — | — | full | — | — | **fail** (as 4) |

No OOM kill, no `pids.max` event and no restart at K ≤ 3; `memory.events max`
counted 7 reclaim events at K = 4. **K_old = 2** (1 in the run where K = 2
peaked at 90.08 %).

Cost of one pinned old generation at the edge: about +22 MB anonymous memory,
+4.3 MB shmem (its configuration dump `dovecot.conf.binary` in the `base_dir`
tmpfs, which counts as shmem), and +15 pids (auth 1, auth-worker 8,
imap-login 2, pop3-login 2, log 1, stats 1). Pids at K = 1/2/3: 41/56/71
(Q2 predicted 45 + 26·K). `memory.current` includes 37–48 MB of page cache
(`file`); anonymous plus shmem at K = 3 is 236 MB (88 %). The criterion is
the plan's (peak of `memory.current`), so the page cache counts.

At K = 4 the `base_dir` tmpfs is full (16,384 of 16,384 KiB): `config:
Panic: file config-dump-full.c: line 168 (output_blob_size): assertion failed`,
the reload's new generation never greets, and new processes fail with
`Failed to read configuration` on edge and store; old sessions continue. Only
a restart recovers. After the old sessions are closed, every old generation
ends and `pids.current` returns to the baseline (11 edge, 7 store), waited
on as a signal.

### Old generations at the new limits

Edge 384 MiB (402,653,184 bytes; 90 % = 362.4 MB), pids 200 (90 % = 180),
`base_dir` tmpfs 32 MiB, auth-worker `process_limit` 16.

**Decision (maintainer, #2, 2026-12-06):** keep 384 MiB, pids 200 and the
32 MiB tmpfs, with a budget of **one old generation**. Before a reload, if an
older generation than the current one still holds sessions, the agent kicks
that generation's sessions (the clients reconnect into the current
generation), waits until it has drained, then reloads. Reloads happen only on
need (material within 72 h of expiry, own leaf revoked, trust-anchor change).
#39 and #40 implement the rule; it replaces the plan's generation budget
p ≤ K_old − 2 with K_old ≥ 3.

For #39/#40: `proxyKick` selects by username, so kicking the users of the
old generation also ends their sessions in the current generation (a user
with a phone session from last week and a laptop session from today loses
both and reconnects both). The fixture's users have one session each, so M2
cannot show this cost. This measurement used only `proxyKick` with user masks
and did not look for a kick by destination or process; #39/#40 should check
whether 2.4.5 offers one before accepting the cost on multi-device users.

**M2 now (local run of the third fix round, arm64).** The K = 1 step starts
its generation with a 16-wide login burst (16 auth-workers, checked) and
spreads 48 IMAP and 13 POP3 sessions over 8 + 3 login processes (filler
connections, closed again; maxima taken before and after them); once old,
every login process of the generation must hold a session and at least 10
must remain. Then the kick-then-reload step, then the reload without the
kick as the counter-proof.

| Step | Edge memory peak | % of 384 MiB | Edge pids peak | oom / oom_kill | Edge tmpfs | Result |
|---|---|---|---|---|---|---|
| K = 1 (g0's generation old, g1 current) | 319.7 MB | 79.4 % | 75 | 0 / 0 | 6.2 of 32 MiB | pass |
| Kick-then-reload (435 users of generation 0 kicked in 9 `proxyKick` calls, generation 0 drained, reload, all 435 logged in again; g1's generation old) | 299.2 MB | 74.3 % | 72 | 0 / 0 | 10.4 MiB | pass: only g1's and the new generation have processes, g1's sessions and the 435 again work, held LMTP 250 |
| Reload without the kick (K = 2) | 396.1 MB | 98.4 % | 104 | 0 / 0 | 14.6 MiB | fail (counter-proof) |

g1's generation kept 12 login processes, every one with a session (required:
10; g0 has 10). The store stayed below 76 MB of 512 MiB throughout. After the
unwind, pids returned to the baselines (11, 7).

**K_old = 1 measured.** In the second fix round's run with the same load,
K = 2 reached the limit (402.6 MB) with 83 of 384 sessions ended, and K = 3
to 5 OOM-killed 9 to 31 processes; M2 now stops at the counter-proof instead
of measuring K ≥ 3, so that no later check depends on sessions an OOM kill
may end.

Where the memory goes, from a focused run of one such step (fresh
generation, `smaps_rollup` `Pss_Anon` by process): the 16-wide burst adds
the auth process and 16 workers (20 MB) and 4 MB in the two login processes;
the spread brings imap-login to 9 processes with 61 MB and pop3-login to 4
with 21 MB: **about 100 MB for one generation with 77 sessions.** Login
processes do not return heap they once used: 448 filler connections alone
(no sessions) left 14 MB behind after they closed, and closing 48 sessions
released nothing measurable. Part of the step's cost is the filler
connections (about 20 MB); the rest is what a generation that served real
logins keeps.

Historical note: the first fix round computed K_old = 4 from the first
load's per-generation cost, which pinned only 4 login processes and started
8 workers; with the login processes a generation keeps, the computation
gave 3 (about 10 per generation) or 2 (Q2's ceiling of 16). The measurement
above is authoritative.

### M3: material

- (a) A new public certificate in a new set, then reload: new connections
  present public leaf B; old sessions continue.
- (b) A new edge client leaf, reload: old proxied sessions continue and new
  store logins succeed. After the store gate showed the new list (number and
  digest), the positive control on the mesh was refused with leaf 1 and
  accepted with leaf 2, and new store logins succeeded. The store gate's G6
  recheck closed the store sessions proxied with the now revoked leaf 1 (20
  ended, EOF), as the gate is designed to; sink sessions, whose gate did not
  revoke leaf 1, continued. See Deviations.
- (c) A configuration naming a missing set: the API answers the reload with
  `doveadmResponse` 200, the log shows `Failed to read configuration …
  ssl_client_cert_file: open(…/sets/99/client.pem) failed`, the marker and S
  stay, new connections still get public leaf B, and sessions continue.
- (d) `users` and `master` replaced atomically are used without a reload; the
  store neither reloads nor restarts. N1: an equal-size rewrite in the same
  second is used once its mtime is raised by 1 s.
- (e) Starting from one generation with its own sessions (see Deviations):
  a mismatched leaf and key (TLS reset or EOF) and a garbled public certificate
  (store login `UNAVAILABLE`): in both cases the marker advances although new
  logins fail. The marker does not prove valid material; this is the reason
  for the pre-write validation in part 3.

### M4: observation, kick, API

- The allowlist refuses `quotaRecalc` (`unknownMethod`) and `mailboxDelete`
  (`unAuthorized`), both as HTTP 200 with an `error` tuple.
- **Wrong and missing key.** A request that keeps its connection open is
  refused at once: HTTP 401 within 5 ms, and the API answers the right key
  afterwards. A refused request that asks to close the connection
  (`Connection: close`, as the probe sent at first and as every HTTP/1.0
  client does) **gets no answer**: none within 90 s, and its
  `doveadm-server` process stays busy at least 9 minutes after the client
  has gone. With `client_limit = 1` and `process_limit = 2`, two such
  requests block the API: a `who` with the right key gets no answer either.
  A `doveadm reload` over the Unix socket starts a new doveadm service and
  the API answers again; the two stuck processes stay in the old
  generation. A restart also recovers it.
- **Cause, from focused runs in the fix round** (curl 8.14 and the probe's
  Go client against the same listener): wrong key, HTTP/1.1, no
  `Connection` header: 401; missing key, same: 401; wrong key or missing key
  with `Connection: close`: no answer; wrong key with HTTP/1.0: no answer.
  The right key with `Connection: close` is answered (every reload, `who`
  and kick of the measurement used it). Dovecot logs `Invalid authentication
  attempt to HTTP API` for the wrong key but no response line. This is
  Dovecot 2.4.5 behaviour, not the probe's.
- **Two idle connections block it too** (first review of #48, same image):
  with `process_limit 2` and `client_limit 1`, two TCP connections that send
  nothing kept a right-key request from being answered for the 3 minutes
  they were held; it was answered at once after they closed. No key and no
  bug is needed for that.
- **Design consequence (#40):** any peer that can reach the HTTP listener can
  block reload, `who` and kick, with two refused requests or with two idle
  connections. The doveadm HTTP API is therefore served only on a Unix
  socket that only the agent can open (file permissions), not on a network
  listener, private or not; and the agent itself must not leave connections
  open on that socket (one request per connection, closed after the
  answer). M4 asserts both
  behaviours: the 401 with the connection kept, and the documented hang
  (no answer within 10 s and one more busy `doveadm-server` process per
  request), the blocked API, and its recovery by a reload over the Unix
  socket.
- `who` (separate connections) columns: `dest_ip`, `ip`, `pid`, `service`,
  `username`. Edge: proxied sessions appear under `imap-login`/`pop3-login`
  with the store's address in `dest_ip`; held LMTP transactions do not
  appear. Store: `imap`, `pop3` and `lmtp` sessions appear (LMTP without
  `ip`).
- Per-start token: after a reload a new connection shows the new T and the
  same S; after a restart S changes. `doveconf import_environment` still has
  the defaults (`CORE_ERROR`, `CORE_OUTOFMEM`, `MALLOC_MMAP_THRESHOLD_`,
  `PATH`, `TZ`) besides `KEEPIA_START`.
- Classification by (S, pid, user, IP) matched the generation every session
  was opened in: edge 15–19 of 15–19 over three generations, store all, and
  6 of 6 (all generation 0) after a restart.
- `proxyKick` with one user ended that user's sessions in generations 2, 3
  and 4 (current and two old; answer `count 3`); the 3 other users' sessions
  survived. Two users in one call are accepted (`count 2`), both kicked.
- Registration lag: with the store gate paused, the login does not complete
  and the user does not appear in `who` (27 polls); after the gate resumes,
  the login completes and the session appears in `who` 2–4 ms after the
  tagged OK (never before it).

### N5: LMTP at the process limit

With 10 transactions held (lmtp `process_limit` 10, `client_limit` 1) an
extra TCP connection is accepted but gets no greeting within 5 s. After one
held transaction completes, the waiting client gets the `220 … Keepia ready`
greeting 0.015–0.018 s later. A client such as Postfix therefore sees a
connected socket that stays silent until a slot frees, not a refusal.

## Counter-proofs

Each mutation made the named check fail; after the restore the check passed.

| Mutation | Check that failed | Restored |
|---|---|---|
| `shutdown_clients = yes` | M1: edge sessions ended (EOF) 30.0 s after the reload; store IMAP got BYE | the measured runs use `no` |
| Marker unchanged | new-marker check (generation advanced, greeting kept the old T) | new marker after 0.03 s |
| pids limit at baseline + 1 (12) | M2 reference step (reload API connection reset, no new generation) | passes with 160 |
| Memory limit 1 MiB below the measured peak | M2 reference step | passes with 256 MiB |
| Certificate swapped without reload | M3b: new store login `UNAVAILABLE` | passes after the reload to leaf 3 |
| M3b without waiting for the gate's new list | positive control: leaf 2 still accepted | refused after waiting |
| Start token from a file the reload rereads | token-survives-reload: S changed | S kept |
| One session misattributed (edge and store) | M4 classification names the session | passes |
| `proxyKick` with a probe that wrongly expects survival | kick check (3 sessions ended) | passes |
| N1: same-size rewrite without raising the mtime | M3d: old password still used (`AUTHENTICATIONFAILED` for the new one) | used after raising the mtime by 1 s |
| Reload without kicking the older generation (third fix round) | M2 gates: edge peak 98.4 % of 384 MiB with two old generations | kick-then-reload: 74.3 %, one old generation |
| No warm-up lookup after the reload (second fix round) | auth-client burst of 32 right after a reload: 3–16 lookups lost to worker drops in each of 3 trials (recorded, since this is Dovecot's behaviour) | with one answered lookup first: 32 of 32 in 3 trials |
| auth-worker `process_limit` 8, below the auth process's 16 connections (fix rounds) | login burst after a reload (32 at once, up to five reloads): logins fail with `Temporary authentication failure` | M1's 16-wide burst passes again with 16, two reloads |

The plan's wrong-key and missing-key refusals pass when the request keeps its
connection; with `Connection: close` the check records the documented hang
instead (M4).

## Deviations from the plan

- **G6 closes revoked sessions (M3b).** The plan expects old proxied
  sessions to continue after the old edge leaf is revoked. The real store
  gate rechecks open connections when its list changes and closes those whose
  client leaf is now revoked (its G6 recheck), so those store sessions end.
  This is the gate's design, not a Dovecot effect; the step records it and
  checks that unrevoked (sink) sessions continue.
- **Login burst added to M1.** The plan asks for new connections to show the
  new marker. The fixture also opens 16 sessions right after each reload, so
  a reload's effect on logins is measured; this exposed the auth-worker
  failure.
- **`base_dir` tmpfs.** The plan fixes a read-only root but no size for
  `base_dir`; the measurement used 16 MiB, which fills at K = 4. The
  maintainer set 32 MiB (2026-12-06), which holds K = 6 and fills at K = 7.
- **M2 criterion K_old ≥ 1 and kick-then-reload** (maintainer, 2026-12-06),
  instead of K = 1 to 5 with K_old ≥ 3. The reload without the kick (K = 2)
  is the counter-proof and the last load step of M2.
- **M2-CPU CPU per reload** includes the competitor, which runs in the same
  cgroup; the reload's own CPU time is taken from M1.
- **M2 load per generation (second fix round).** Each step starts its
  generation with one 16-wide login burst (16 auth-workers, checked) and
  spreads its other sessions over 8 imap-login and 3 pop3-login processes
  with filler connections that are closed again. The window maxima cover the
  reload and the 16-wide burst, and then everything after the spread; they
  exclude the spread phase itself, both the filler connections and the
  transient of the 61 logins spread among them. The heap that phase leaves
  behind stays in the login processes and is measured (the fillers inflate
  it by about 14–20 MB per generation), so the figures err high. Once the generation is old,
  every login process it keeps must hold a session (`who`) and it must keep
  at least 10 (g0 keeps 10–11); either miss fails the step.
- **Wrong and missing key** are checked for an HTTP 401, not for any non-200
  outcome: a timeout is not a refusal. The `Connection: close` variants run
  last in M4, before the restart, because they block the API.
- **Phases start fresh.** Every pinned old generation keeps a configuration
  dump (about 4.3 MB) in the `base_dir` tmpfs, so a long sequence of reloads
  with sessions kept fills it as in M2 at K = 4. M3, M3e and M4 therefore
  first close the sessions of earlier steps and wait until their old
  generations are gone. In an earlier full run without this, M3a–d left
  three generations pinned and the two M3e reloads filled the tmpfs (config
  panic, M3e and M4 failed); that is the M2 finding again, not a separate
  one. M3 checks "sessions kept" after M3a–d and again after M3e.
- **Classification history.** The token counter-proof changes S, which
  starts a new snapshot history (by design: S marks a new Dovecot start). The
  classification step therefore opens its sessions after it.

## Not yet measured

- amd64: the CI job `compose` runs the same script; its figures are added here
  from that run.
- M2 and kick-then-reload at the new edge limits on amd64: CI.
- A freshly built image in CI: the local run used images built from this tree
  with `check-image-pins -bake-local`.
