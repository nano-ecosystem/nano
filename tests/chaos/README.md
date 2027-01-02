# Seed fault tests

Compare a **single-Seed control** with the **multi-Seed runtime** under
faults ([#278](https://github.com/nano-ecosystem/nano/issues/278)). The
latter tests failover against an isolated, atomic store model, not the
durability of any particular database.

## Run

Use Go 1.26+, a race-enabled toolchain and Make on Linux or macOS:

```sh
go test -race ./tests/chaos      # synthetic negative controls; no subprocesses
make chaos-smoke                # also run the native process tests
make chaos-smoke CHAOS_RUNS=3   # repeat from a clean topology
```

Run from the repository root. Docker is not needed. The existing
[`make e2e-chaos`](../e2e/README.md) still covers the Compose topology,
Domain loss and Edge drain. The resilience CI job runs the native check
once per PR and three times on the existing nightly schedule.

The live test builds [the E2E fixture](../e2e/app/main.go) with the race
detector into a temporary directory. It allocates loopback ports in
20000–31999, passes a clean child environment, does not follow health
redirects and signals only processes it starts. It takes no external
cluster addresses or process IDs. Run on an isolated development host or
CI worker; do not share its port range with production processes.

## Demo process checks

The same target launches the real custom routing Seed, Edge and Domain.
It verifies the Seed's web UI, discovery, a TCP login, a routed message
and push, and session cleanup on disconnect. The WebSocket chat demo
serves its own index and delivers a broadcast to two joined clients.
A separate Tadpole check holds its port to require
a clear startup failure, then releases it, compares the served index with
the on-disk asset and completes a WebSocket game handshake. These are
startup and cleanup checks, not evidence of multi-Seed failover.

Run just the demos with `go test -tags chaos -race -count=1 -run
'Test(CustomRouteProcesses|TadpoleProcess|ChatProcess)' ./tests/chaos`. In CI their
graceful exits flush the same native counters as the outage control.

## Single-Seed control

1. One Seed admits two Domains and two Edges. Two UIDs select different
   shards. Both clients verify SID, UID, routed calls and group pushes.
2. The test sends SIGKILL to that Seed and continues sending distinct
   payloads while the process is down for at least two heartbeat intervals.
   It checks the original connections, session identities and shard names.
3. The same Seed address comes back. The observer measures time to recover
   four peers using heartbeat registration. This is **not** election time.
4. The clients disconnect and each Edge and Domain drains its connection,
   session and scheduler counters. A new chat Domain joins, both Edges
   discover it and a fresh client completes a call through that Domain.
   Counters must drain again. The test reports child failures and races.

The test logs outage duration, re-registration latency, the last observed
stats on timeout and local fixture logs on failure. Per-request deadlines
and bounded condition checks fail the test instead of waiting indefinitely.

## Multi-Seed checks

Run the HA case alone with a reproducible Seed startup order:

```sh
out=$(mktemp -d)
NANO_CHAOS_SEED=384 go test -race -tags chaos -v -run '^TestSeedHA$' \
  -artifacts -outputdir "$out" -count=1 -timeout=2m ./tests/chaos
find "$out" -name timeline.txt -print
```

The default seed is 278. The nightly run uses its GitHub run ID. Port
numbers, scheduling and election winners are intentionally not fixed.
Each child inherits exactly one private test socket. Only the three Seeds
can access the atomic store. The two Edges and two Rooms report resource
counts over their own sockets. Node traffic uses real gRPC and temporary
mTLS certificates. No credentials, payloads or addresses go into the
timeline. CI retains it for seven days, including on failure. The test
log identifies the failing phase and child; Compose logs are separate.

1. Warm the connection pools. On distinct shards, correlate each request,
   call and group push by token, SID and UID. Missing, wrong, unmatched
   or duplicate responses fail; do not replay requests.
2. Kill a standby. Isolate the leader from storage without stopping its
   RPC server and require an authenticated leave to fail. Disable storage
   for all Seeds, reject new clients and require no writes. Restore access,
   kill the leader, then restart all Seeds while retaining the store.
   Established sessions must continue working throughout.
3. Use a monotonic observer: detect loss within 8 s, elect within 12 s
   of injection or restoration and converge within 10 s of election.
   Compare peer digests, membership counts and remote services with the
   committed snapshot. The linearized write history must show one writer
   per epoch. Synthetic controls inject conflicting owners and stale views.
4. Compare surviving peer goroutine and socket counts after four failovers
   with warmed baselines. Allow five seconds to settle and at most eight
   extra workers and two extra sockets per peer for transport activity.
   These are regression bounds, not a proof of leak freedom.
5. Add a Chat Domain. Kill it and the leader, then reuse its address
   while the new leader still holds the prior incarnation. Require expiry
   followed by registration, reject delayed leaves and plaintext RPCs.
   Join a fresh client and reach two different Rooms directly and via Chat.
   Remove Chat, verify the direct route and disconnect. All remaining
   peers must drain connections, active sessions and scheduler queues.

The store can reject access by Seed or for the whole topology. This models
the externally visible loss of authority, not an actual etcd partition,
SQL failover or recovery from lost acknowledged writes. See the
[design and limits](../../docs/dev/v0.13-design.md).
