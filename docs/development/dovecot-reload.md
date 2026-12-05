# Stock Dovecot reload measurement (#37)

Part 1 of #2 (plan revision 2, step 1; maintainer decisions on Q1 and Q2 in
#2). It measures whether a stock `doveadm reload` of the source-built
`mail-dovecot` image (Dovecot 2.4.5) keeps old sessions alive within the
container limits, with the service limits chosen in Q2 (b). Nothing here
changes production: the fixture configurations live in
`scripts/testdata/dovecot-reload/` and are never mounted by Compose.

**Result on arm64 (local): M2-CPU passes; M3 passes apart from the login
failures after reloads (below); M1, M2 and M4 fail in part.**

- **M2 fails: K_old = 2** (one run of five: 1), below the required 3. With
  three old generations pinned at capacity the edge container's memory peaks
  at 97.1–99.99 % of its 256 MiB limit (criterion ≤ 90 %); with two at
  87.6–90.1 %. At four, the 16 MiB `base_dir` tmpfs of
  the fixture fills with per-generation configuration dumps, the config
  process panics and new logins fail on edge and store until a restart.
- **M1 fails for new logins after an edge reload**: every old session and
  every held LMTP transaction survives all 15 reloads, but in a burst of 16
  logins right after an edge reload 1–8 fail with `Temporary authentication
  failure` (auth-worker `process_limit` reached), after 30 of 40 edge or
  both-side reloads in four runs and after none of 20 store-only reloads.
- **M4 fails for the key refusals**: a request with a wrong or missing API
  key gets no answer (none within 90 s) and keeps its doveadm process; two
  such requests block the API (`who`, `reload`, `proxyKick`) for the
  container's lifetime in the measurement. Everything else in M4 passes.

Under the plan, part 1 stops here and the figures go to the maintainer;
nothing was tuned.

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
| Memory (no swap) | 256 MiB | 512 MiB |
| pids | 160 (Q2 (b)) | 256 |
| CPUs | 2 | 2 |
| Capabilities | none but `SYS_CHROOT`, `no-new-privileges` | same |
| User, root | 1000:1000, read-only root | same |
| tmpfs | `/run/dovecot` (`base_dir`) and `/tmp`, 16 MiB each | same |
| `shutdown_clients` | `no` (`yes` only in the counter-proof) | same |
| Services | imap-login and pop3-login high-performance (`restart_request_count = unlimited`), `client_limit = 64`, process_limit 12 / 4, `process_min_avail = 2`; lmtp `client_limit = 1`, process_limit 10; auth-worker 8; doveadm process_limit 2, client_limit 1 | `imap` and `pop3` one process per session |
| Start | `keepia-dovecot-start`: a fresh 128-bit `KEEPIA_START` per start, imported with `import_environment` | same |

The 16 MiB tmpfs size is a fixture choice; the plan fixes a read-only root but
no size for `base_dir`. Production Compose today has no read-only root and no
tmpfs there.

Material is agent-shaped: `keepia.conf` (written last, atomically) points to a
material set directory and carries the API key and `login_greeting = Keepia
ready <T> %{env:KEEPIA_START}`; `users` and `master` are passwd-files. Edge
passwords are SHA512-CRYPT with 50,000 rounds so that a login burst queues work
for the auth-workers.

Workload: 512 edge-proxied sessions (41 on the store: 31 IMAP and 10 POP3; 471
on the sink), every IMAP session `SELECT INBOX` and in `IDLE`; LMTP at the
edge's process limit (10 held transactions, at `RCPT`).

## Results (arm64, OrbStack, local)

Figures from five full local runs on OrbStack's arm64 engine (Apple
M-series host, Dovecot 2.4.5 image built from this tree; M3, M4 and N5 from
the later runs, after fixture fixes); where runs differ, the range is given.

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
134 MiB for 512 sessions), inside Q2's prediction of 0.15–0.35 MiB. The
workload opens in 6–7 s; the login burst starts all 8 auth-workers (cap 8).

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
- **Failure: logins right after an edge reload.** The fixture opens 16 new
  sessions (a burst) right after each reload. In four full runs, 1–8 of the
  16 failed with `NO [UNAVAILABLE] Temporary authentication failure` after 30
  of the 40 edge-only or both-side reloads (mostly 8, the auth-worker cap),
  and after none of the 20 store-only reloads. The edge log shows
  `service(auth-worker): process_limit (8) reached, client connections are
  being dropped` for about 10 s, then `auth-worker: Aborted PASSV request …
  Worker process died unexpectedly`. Store-only reloads never showed it, and
  single logins after a reload (earlier runs without the burst) did not hit
  it. The cause is not established: either the old generation's
  auth-workers still count against the limit while they finish, or they take
  connections from the shared listener and exit. The same failure made one
  M3 or M4 group open fail (1–2 of 10–20 logins) when it ran right after a
  reload.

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

Each step pins one more old generation with sessions on every login process
it opened (verified: login pids from `who` cover every login process of the
generation), holds 10 LMTP transactions and measures the window maximum.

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
- **Wrong and missing key: no refusal.** Neither request gets an answer within
  90 s; each keeps one `doveadm-server` process (`client_limit = 1`), and with
  `process_limit = 2` the API then refuses even a `who` with the right key
  (no answer within 10 s). Only the restart recovered it in the measurement.
  No log line is written for these requests.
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

The plan's wrong-key and missing-key refusals could not be shown, because the
requests are not refused (M4).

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
- **16 MiB `base_dir` tmpfs.** The plan fixes a read-only root but no size for
  `base_dir`; 16 MiB is the fixture's choice. A larger tmpfs moves the K = 4
  panic, but the memory limit is already exceeded at K = 3.
- **M2-CPU CPU per reload** includes the competitor, which runs in the same
  cgroup; the reload's own CPU time is taken from M1.
- **Pinning check.** Each M2 step compares the login processes of the pinned
  generation with the pids in `who`, so a generation counts as pinned only if
  all of its login processes hold sessions.
- **Wrong and missing key** are checked for an HTTP 401, not for any non-200
  outcome: a timeout is not a refusal. They run last in M4, before the
  restart, because they block the API.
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
- A freshly built image in CI: the local run used images built from this tree
  with `check-image-pins -bake-local`.
