# Nano End-to-End (E2E) Test Suite

This directory contains Nano's containerized end-to-end test framework (`//go:build e2e`), reusable multi-transport Go test client, configurable E2E server harness, and multi-topology Docker Compose definitions aligned with Nano's **Unified Node Architecture** (`Unified`, `Seed`, `Edge`, `Domain`).

## Layout

| Path | Purpose |
| --- | --- |
| `tests/e2e/client` | Reusable Go wire-protocol client (`DialTCP`, `DialTCPTLS`, `DialWS`, `Request`, `Notify`, `WaitPush`, `WaitKick`, `SendRaw`, `WithDict`, `WithSkipHandshake`, `WithHeartbeat`) |
| `tests/e2e/app` | Configurable `e2e-server` binary supporting `unified`, `seed`, `edge`, `room`, and `chat` roles |
| `tests/e2e/docker` | Multi-stage `Dockerfile` and 5 topology-specific Docker Compose specs |
| `tests/e2e/unified_test.go` | Unified-node transport, protocol negotiation, and governance suites |
| `tests/e2e/cluster_test.go` | Minimal and multi-edge sharded cluster suites |
| `tests/e2e/examples_cluster_test.go` | Runnable `examples/cluster` Docker Compose smoke test |
| `tests/e2e/chaos_test.go` | Live container fault-injection and failover suite |
| `tests/e2e/stress_test.go` | Multi-edge concurrency stress, churn, and zero-leak verification suite |

## Topology & CI Matrix

| Topology | Compose Spec | Test Function | Key Coverage | Workflow |
| --- | --- | --- | --- | --- |
| `unified-tcp-tls` | `docker/compose.unified-tcp-tls.yml` | `TestUnifiedTCPAndTLS` | Raw TCP, native TCP+TLS 1.2+, `WithIPFilter`, `WithMaxConnections`, `WithHandshakeTimeout`, `WithSingleSession`, `Session.Kick`, `WithErrorHandler`, panic recovery, malformed/oversized frames, heartbeat eviction | `.github/workflows/e2e-unified.yml` |
| `unified-hybrid` | `docker/compose.unified-hybrid.yml` | `TestUnifiedHybrid` | Single-port Hybrid TCP+WS, custom `"user"` handshake payload, `501` old-client rejection, `dictVersion` route-table caching, around middlewares, cross-transport broadcast, TCP write coalescing | `.github/workflows/e2e-unified.yml` |
| `cluster-minimal` | `docker/compose.cluster-minimal.yml` | `TestClusterMinimal` | Seed + Edge + Room domain registration, authentic `SID`/`UID`/`RemoteAddr` mirroring, `Session.Sync()`, synchronous `Session.Call`, remote error propagation, `Session.RPC` error surfacing, Domain -> Edge `Kick` | `.github/workflows/e2e-cluster.yml` |
| `cluster-sharded` | `docker/compose.cluster-sharded.yml` | `TestClusterSharded` | 1 Seed + 2 Edges (distinct Snowflake NodeIDs) + 2 Room domain shards + 1 Chat domain node; unique Snowflake IDs, deterministic `WithRemoteServiceRoute` sharding, cross-edge `Group.Broadcast` (`HandleBatchPush`), domain-to-domain `Session.Call`, `scheduler.KeyedQueue` per-UID serialization | `.github/workflows/e2e-cluster.yml` |
| `examples-cluster` | `../../examples/cluster/docker-compose.yml` | `TestExamplesClusterSmoke` | Full smoke validation of `examples/cluster` (`/healthz`, `/readyz`, `/stats`, `/web/`, hybrid WS + TCP login, `onMembers`, `onNewUser`, `onMessage`, `onBalance`) | `.github/workflows/e2e-cluster.yml` |
| `cluster-chaos` | `docker/compose.cluster-chaos.yml` | `TestClusterChaos` | Domain `docker kill` heartbeat eviction + sticky `Router` invalidation + transparent failover, domain restart & rejoin, Seed restart heartbeat self-healing without dropping active clients, Edge `SIGTERM` graceful drain & zero-leak cleanup | `.github/workflows/e2e-resilience.yml` |
| `concurrency-stress` | `docker/compose.cluster-sharded.yml` | `TestConcurrencyStressAndZeroLeaks` | 48 concurrent TCP+WS clients across 2 edges + mixed panics + 3 waves of rapid connect/disconnect churn; post-test `/stats` asserts `connections == 0`, `activeSessions == 0`, and `schedulerQueueDepth == 0` on every node | `.github/workflows/e2e-resilience.yml` |

## Running Locally

Prerequisites: Go 1.26+ and Docker with the Compose v2 plugin (`docker compose`).

### Using Makefile Targets

Run any individual topology (automatically builds images, waits for `/readyz` healthchecks, runs the suite, and tears down containers/volumes):

```bash
make e2e-unified-tcp-tls
make e2e-unified-hybrid
make e2e-cluster-minimal
make e2e-cluster-sharded
make e2e-examples-cluster
make e2e-chaos
make e2e-stress
```

Or run the entire E2E suite sequentially:

```bash
make e2e
```

To verify E2E test compilation without Docker:

```bash
make e2e-build
```

### Running Manually with Docker Compose

```bash
docker compose -f tests/e2e/docker/compose.cluster-sharded.yml up -d --build --wait
go test -tags e2e -v -count=1 -timeout 4m -run '^TestClusterSharded$' ./tests/e2e
docker compose -f tests/e2e/docker/compose.cluster-sharded.yml down -v --remove-orphans
```

When running `TestClusterChaos` manually from the repository root, pass the compose file path explicitly:

```bash
E2E_CHAOS_COMPOSE="$(pwd)/tests/e2e/docker/compose.cluster-chaos.yml" \
  go test -tags e2e -v -count=1 -timeout 5m -run '^TestClusterChaos$' ./tests/e2e
```

### Reading a cold RPC trace

The chaos topology sets `NANO_TRACE_RPC=true` on the test Edges and Rooms only.
Inspect `docker compose -f tests/e2e/docker/compose.cluster-chaos.yml logs --no-color | grep 'chaos-rpc '`
before teardown. The CI job also prints these lines on success and archives
container logs on failure. Match `HandleRequest` on an Edge to `HandleResponse`
on the selected Room by target, time and message ID (IDs are session-local).

- `before` and `after` are the gRPC channel states at each end of the call.
- `header` measures time to the first outbound header event. `none` means
  the client did not observe that event before the call ended. It does not
  identify a DNS failure or prove whether an operation took effect.
- `elapsed` is local RPC duration, not end-to-end game latency. The forward
  and reverse calls can overlap. An OK forward status alone does not prove
  the client received the reply.

The trace omits application payloads and does not enable retries. Keep the
original deadlines when comparing cold starts.

### Isolate a delayed service-config lookup

Compose supplies addresses, not gRPC service policies. On a cold channel,
grpc-go can wait for an optional `_grpc_config.<name>` TXT response even
after the address lookup succeeded. In the traced chaos fixture only,
`NANO_STATIC_PEER_DNS=true` opts out of resolver-provided service configs
on both directions of the call. This preserves A/AAAA lookups, the two-second
Edge deadline and the no-replay rule. It is not a change to Nano defaults.
Do not use this option to diagnose a deployment that actually relies on
DNS-provided policy.

On Linux or macOS, compare the two paths without modifying host DNS:

```sh
GRPC_ENABLE_TXT_SERVICE_CONFIG=true go test -race -v -count=1 \
  -run 'TestChaosColdDNS|TestTraceColdRPC' ./tests/e2e/app
```

The private resolver returns a loopback address immediately and holds only
the service-config response. With the default policy the request times out
before outbound headers, with no server invocation. The Compose policy
must make a fresh call within the same deadline, with one delivery and no
TXT query. The stalled-dial control separately checks that a late dial does
not replay a timed-out request. This isolates a reproducible delay, not the
retrospective cause of an untraced incident. If timeouts persist, capture
the first calls in both directions before attributing them to DNS.
