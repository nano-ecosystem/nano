---
title: Observability & Operations
description: "Monitor Nano in production with Metrics hooks, /healthz /readyz /stats probes, Kubernetes manifests, graceful shutdown, and containerized E2E testing."
group: production
order: 30
---

# Observability & Operations

To check a deployment, start with a request, not just a green probe. From a clean Nano checkout with Go 1.26+, Make, Docker and Compose v2, run the [cluster example](https://github.com/nano-ecosystem/nano/tree/v0.12.0/examples/cluster) smoke test below. It starts a Seed, an Edge and a chat Domain, tests client traffic and removes the test stack. Use an isolated environment with the example ports free.

```bash
make e2e-examples-cluster
```

| Status | Capability and evidence |
| --- | --- |
| Built in | [Client TLS](./transports_and_security.md) · [Seed / Edge / Domain](./clustering.md) · [`/readyz`](./configuration_reference.md) |
| Ecosystem release | [Go SDK v0.1.0](https://github.com/nano-ecosystem/nano-client-go/releases/tag/v0.1.0) |
| Requires an adapter | [External registry (`cluster.Discovery`)](./clustering.md) |
| Tested example | [OpenKruise 1.9.3](https://github.com/openkruise/kruise/releases/tag/v1.9.3) · [#275](https://github.com/nano-ecosystem/nano/issues/275) |
| Planned | [KCP / QUIC](https://github.com/nano-ecosystem/nano/issues/280) |

**[Preview: Seed HA with your own store](./clustering.md)** — Preview: requires mTLS and an adapter on Seeds. On Edge or Domain, check `/stats` → `seed` for leader, epoch, revision, peer roles and freshness. No confirmed leader means `stale: true`, no leader field, HTTP 503 on `/readyz` and rejection of new clients; existing direct routes remain available. This does not replicate game state. Migrate in a separate cluster and drain; to roll back, return to the old isolated configuration. [#277](https://github.com/nano-ecosystem/nano/issues/277)

Compare `seed.membershipDigest` only on fresh peers at the same epoch and revision. Different values mean the member lists disagree. In HA mode a Domain records its first session mirror directly with the originating Edge over mTLS. This costs one RPC per mirror, not per message. Disconnect cleanup no longer depends on an intermediate Domain still being online. The Edge must be able to reach every visited Domain.

### Verify a failover

From the [CLI project](./cli.md), open a second terminal. Check the Edge, not just the Seed. The fields below are an example, not fixed values. Never expose the diagnostics port publicly.

```sh
nano stats --json | jq '.nodes[] | {node, status, seed}'
curl -fsS http://127.0.0.1:28081/stats | jq '.seed | {leader, epoch, revision, stale}'
```

```json
{"leader":"seed-b","epoch":1,"revision":2,"stale":false}
```

Use `/healthz` for liveness. Standbys intentionally return 503 on `/readyz`. If you see `expected one mTLS leader`, check the CA, endpoints, schema, privileges and writer latency (750 ms per store call). For `Room routes did not converge`, compare fresh snapshots and check bidirectional RPC. A timeout does not prove a write failed: restore the same authority, never replay blindly or rewind its state.

In an isolated Nano checkout, run `make chaos-smoke` to stop the active Seed and test loss of authority, stale writes and recovery with a controlled store. On disposable Linux with Docker and OpenSSL, `bash .github/coverage/seed.sh` also exercises all four real engines and generated apps. Separate local leader kills across the four engines took 5.91–7.84 s for both peers to see a new epoch; requests and pushes worked before and after. Test budgets: detect within 8 s, elect within 12 s of loss or quorum restoration, converge within 10 s of election. These are not SLAs or tests of database replication.

Upgrade all roles in a separate cluster with a new ID, CA and namespace. Verify a join, request and push before switching ingress and draining old sessions. To roll back, stop new admissions and switch back to the isolated old pool. Never mix HA with legacy peers or switch stores in place. [Design article planned for v0.14](https://github.com/nano-ecosystem/nano/issues/337).

Inter-node gRPC is plaintext by default. Set `WithClusterMTLS` on **every** Seed, Edge and Domain for mutual TLS 1.3, including discovery peers, reverse pushes and calls. `WithTLS` protects only client ingress. Do not combine cluster mTLS with `WithGRPCOptions`.

Check `clusterMTLS: true` in `/stats` and verify a real request and push. Mixed-mode peers cannot join. Migrate via a separate secured pool, validate it, drain the old pool and switch ingress; switch back for rollback. To rotate, distribute both roots, replace leaves, then remove the old root. Restart each node at every stage to reload files and reconnect.

## Health, Readiness & Runtime Stats (`WithHealthAddr`)

Enable Nano's built-in HTTP diagnostics server with `nano.WithHealthAddr(":18080")`:

| Endpoint | Purpose | Response |
| --- | --- | --- |
| `GET /healthz` | Liveness probe | Always `200 OK` (`{"status":"ok"}`) while the process is running. |
| `GET /readyz` | Readiness probe | `200 OK` (`{"status":"ready"}`) once started; flips to `503 Service Unavailable` (`{"status":"not_ready"}`) immediately upon `Node.Shutdown()`. |
| `GET /stats` | Live JSON snapshot | Serialized `cluster.StatsSnapshot` for dashboards, alerting, and leak verification. |

Sample `/stats` payload:

```json
{
  "serviceAddr": "edge-1:24561",
  "label": "edge-1",
  "role": "edge",
  "ready": true,
  "connections": 1420,
  "activeSessions": 1420,
  "schedulerQueueDepth": 0,
  "localServices": ["edge"],
  "remoteServices": ["chat", "room"],
  "clusterMembers": 5
}
```

Use [`nano stats`](./cli.md#live-topology-diagnostics-nano-stats) (`nano stats --watch 2s` or `nano stats --json`) to poll `/healthz`, `/readyz`, and `/stats` across every node in your `nano.yaml` topology at once.

## Metrics Integration (`WithMetrics`)

Attach `nano.WithMetrics(&cluster.MetricsHooks{...})` to export counters and latency histograms to Prometheus, OpenTelemetry, or StatsD without adding third-party dependencies to Nano:

```go
nano.WithMetrics(&cluster.MetricsHooks{
	ConnectionOpened: func() { activeConnsGauge.Inc() },
	ConnectionClosed: func() { activeConnsGauge.Dec() },
	HandlerCompleted: func(route string, d time.Duration, err error) {
		status := "ok"
		if err != nil {
			status = "error"
		}
		handlerLatency.WithLabelValues(route, status).Observe(d.Seconds())
	},
	RPCCallCompleted: func(route string, d time.Duration, err error) {
		rpcLatency.WithLabelValues(route).Observe(d.Seconds())
	},
})
```

You can also inspect global scheduler backpressure at any time with `scheduler.QueueLen()` and live connection counts with `session.Connections.Count()`. Reusable Prometheus and OpenTelemetry exporters belong in the [Nano Ecosystem](https://github.com/nano-ecosystem) organization.

## Graceful Shutdown Sequence

When a Nano process receives `SIGINT`, `SIGQUIT`, or `SIGTERM` (or when `nano.Shutdown()` is called), `Node.Shutdown()` executes a deterministic teardown sequence:

1. Sets `ready = false` so `/readyz` immediately returns `503 Service Unavailable` and load balancers stop routing new traffic.
2. Runs component `BeforeShutdown()` and `Shutdown()` hooks in reverse registration order.
3. Stops cluster heartbeat goroutines.
4. On Edge/Unified nodes, drains active client sessions, delivers `SessionClosed` to all visited Domain nodes (triggering same-lane `component.SessionCloser` cleanup), and closes client connections.
5. Unregisters the node from the Seed node (or external `cluster.Discovery`).
6. Closes outbound gRPC connection pools, client listeners, HTTP health server, calls `grpc.Server.GracefulStop()`, and drains component scheduler lanes alongside `scheduler.Close()`.

## Deploy both demos using an Operator

Use a clean checkout on a disposable Linux amd64 host with Docker, Go 1.26+, a C compiler, Bash, curl, Git, jq, tar, sha256sum and OpenSSL 3+. This is a third-party controller, not a Nano CRD. The CLI reads `nano.yaml`; Kubernetes reads the Service and CloneSet manifests below. A plain Deployment is not an Operator.

[OpenKruise 1.9.3](https://github.com/openkruise/kruise/releases/tag/v1.9.3) · [Chart 1.9.3](https://github.com/openkruise/charts/releases/tag/kruise-1.9.3) · `apps.kruise.io/v1alpha1` / `CloneSet` · kind 0.33.0 · Kubernetes 1.35.8 · Helm 3.22.2

```bash
(
  set -e
  work=$(mktemp -d)
  trap 'rm -rf "$work"' EXIT
  git clone https://github.com/nano-ecosystem/nano.git "$work/nano"
  cd "$work/nano"
  git checkout --detach 6aab2b0d524b461e4667b0c8133d4e5e28d95c19
  bash examples/operator/tools.sh "$work/bin"
  PATH="$work/bin:$PATH" bash examples/operator/smoke.sh
)
```

The script verifies the tools, builds the two binaries from the checked-out commit and loads one uniquely tagged image into a new kind cluster. It installs the pinned chart, CRDs, webhooks and cluster-wide RBAC in that cluster only, with the Kruise daemon disabled. The `nano-demo` Pods have resource limits and no API token. Each cluster role mounts a distinct temporary Secret for inter-node mTLS. The client and probe ports are not secured by it. Use loopback port forwarding only.

| [YAML](https://github.com/nano-ecosystem/nano/tree/6aab2b0d524b461e4667b0c8133d4e5e28d95c19/examples/operator) | Service | HTTP |
| --- | --- | --- |
| [WebSocket](https://github.com/nano-ecosystem/nano/blob/6aab2b0d524b461e4667b0c8133d4e5e28d95c19/examples/operator/lobby.yaml) | `lobby:3250/nano` | `:3250/web/` |
| [Seed](https://github.com/nano-ecosystem/nano/blob/6aab2b0d524b461e4667b0c8133d4e5e28d95c19/examples/operator/seed.yaml) | `seed:34567` | `:18080/readyz` · `:12345/web/` |
| [Domain](https://github.com/nano-ecosystem/nano/blob/6aab2b0d524b461e4667b0c8133d4e5e28d95c19/examples/operator/domain.yaml) | `domain:34580` | `:18082/readyz` |
| [Edge](https://github.com/nano-ecosystem/nano/blob/6aab2b0d524b461e4667b0c8133d4e5e28d95c19/examples/operator/edge.yaml) | `edge:34570` · TCP/WS `:24590` · ID 2 | `:18081/readyz` |

After strict server validation, wait for each CloneSet’s observed generation and updated ready count. The invalid `replicas: invalid` control must fail. Inspect events and `/stats` for `clusterMTLS`, all three members and the Edge’s remote services. The test joins two WebSocket clients, verifies a broadcast, drains them and replaces the standalone Pod. It checks a new UID and repeats the exchange. The clustered test covers login, pushes, balance and session cleanup over TCP and WebSocket.

If reconciliation stalls, check the controller rollout, image tag, Secret mounts and DNS names against the certificate SANs. ReCreate can interrupt traffic and does not restore rooms or sessions. Allow 30 s for termination. Cleanup removes only the temporary cluster, files and tagged image. The standalone chat uses `/web/` as its probe. Tadpole and custom routing remain local examples without Operator YAML.

[Dockerfile](https://github.com/nano-ecosystem/nano/tree/6aab2b0d524b461e4667b0c8133d4e5e28d95c19/examples/operator/Dockerfile) · [Secrets](https://github.com/nano-ecosystem/nano/blob/6aab2b0d524b461e4667b0c8133d4e5e28d95c19/examples/operator/certs.sh) · [CI](https://github.com/nano-ecosystem/nano/blob/6aab2b0d524b461e4667b0c8133d4e5e28d95c19/examples/operator/smoke.sh) · [Compose](https://github.com/nano-ecosystem/nano/tree/6aab2b0d524b461e4667b0c8133d4e5e28d95c19/examples/cluster)

## Kubernetes Deployment Example

```yaml
apiVersion: apps/v1
kind: Deployment
metadata:
  name: nano-edge
spec:
  replicas: 2
  selector:
    matchLabels:
      app: nano-edge
  template:
    metadata:
      labels:
        app: nano-edge
    spec:
      terminationGracePeriodSeconds: 30
      containers:
        - name: edge
          image: ghcr.io/your-org/nano-game:latest
          args:
            - --role=edge
            - --seed=nano-seed:24560
            - --client-addr=:24590
            - --health-addr=:28081
          ports:
            - name: client
              containerPort: 24590
            - name: health
              containerPort: 28081
          livenessProbe:
            httpGet:
              path: /healthz
              port: health
            initialDelaySeconds: 5
            periodSeconds: 10
          readinessProbe:
            httpGet:
              path: /readyz
              port: health
            initialDelaySeconds: 2
            periodSeconds: 5
```

## Containerized E2E, Chaos & Concurrency Testing

Nano ships a complete containerized end-to-end test framework under [`tests/e2e`](../tests/e2e/README.md) with 5 Docker Compose topologies and 4 parallel GitHub Actions workflows:

```bash
# Unified TCP, TLS 1.2+, IPFilter, MaxConnections, HandshakeTimeout, SingleSession, Hybrid TCP+WS
make e2e-unified-tcp-tls
make e2e-unified-hybrid

# Multi-node cluster routing, Session.Sync, Session.Call, cross-edge batch push, KeyedQueue
make e2e-cluster-minimal
make e2e-cluster-sharded
make e2e-examples-cluster

# Live container fault injection (docker kill, seed restart, edge SIGTERM) & 48-client stress/leak checks
make e2e-chaos
make e2e-stress
```
