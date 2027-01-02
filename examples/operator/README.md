# Demo workloads with OpenKruise

Use the external [OpenKruise controller v1.9.3](https://github.com/openkruise/kruise/releases/tag/v1.9.3),
not a fictional Nano resource. [Chart 1.9.3](https://github.com/openkruise/charts/releases/tag/kruise-1.9.3)
installs the namespaced `apps.kruise.io/v1alpha1` CloneSet CRD. The chart
declares Kubernetes >=1.18.0-0; this smoke test targets **only** Kubernetes
1.35.8 on a disposable Linux amd64 kind node. The controller manages Pods.
It does not parse the local CLI's `nano.yaml`, assign Edge IDs, elect a
Seed, provide a registry, or persist sessions.

## One clean run

Use a fresh checkout with no edits, a disposable Linux amd64 host with
Docker, Go 1.26+, a working race toolchain, Bash, Git, curl, jq, tar,
sha256sum and OpenSSL 3+. Run from the repository root. The download helper
verifies kind 0.33.0, kubectl 1.35.8 and Helm 3.22.2 before installation.

```bash
(
  set -e
  work=$(mktemp -d)
  trap 'rm -rf "$work"' EXIT
  bash examples/operator/tools.sh "$work/bin"
  PATH="$work/bin:$PATH" bash examples/operator/smoke.sh
)
```

The script builds the [image](Dockerfile) from the checked-out commit and
loads a unique tag into a new kind cluster. It uses a private kubeconfig
and installs a digest-pinned chart and manager, with no Kruise daemon.
The controller installs cluster-wide RBAC, CRDs and webhooks; **do not**
install it into a shared or production cluster for this exercise. The
`nano-demo` namespace contains only the sample workloads, Services and
three short-lived Secrets. Pods have no API token, run as a non-root
user with read-only filesystems and drop all capabilities.

| Manifest | Role and ports | Why a single replica |
| --- | --- | --- |
| [lobby.yaml](lobby.yaml) | Standalone chat: HTTP `/web/` and WebSocket `/nano` on 3250 | In-memory chat group |
| [seed.yaml](seed.yaml) | `seed:34567`, web UI 12345, probes 18080 | Single authority, not HA |
| [domain.yaml](domain.yaml) | Chat Domain `domain:34580`, probes 18082 | In-memory room and balances |
| [edge.yaml](edge.yaml) | `edge:34570`, hybrid client 24590, probes 18081, node ID 2 | Unique session IDs and local connections |

The Pod hostname resolves locally for bind. Other Pods use the same short
name via Service DNS. Do not scale a Service that represents one peer.
For more Edges, provision separate identities, Services and unique IDs.
The [certificate helper](certs.sh) gives each cluster role a distinct
DNS SAN and both client/server usage. Each Secret is mounted read-only;
the CA private key stays outside the cluster. Partial configuration is
rejected. This secures inter-node RPC, **not** the client, health or web
ports. The demos allow permissive origins. Keep access internal and use
only the script's loopback port-forwards.

## Verify and troubleshoot

The script checks strict server-side dry runs, including rejection of
`replicas: invalid`. If the CRD is unknown, check chart installation and
the controller's rollout. If a CloneSet does not converge, inspect events,
image availability, Secret mounts and the hostname/SAN pair. Readiness
is not membership: the test checks the observed generation, updated ready
replicas, `/stats` mTLS, Seed membership, Edge routes and live traffic.

- Two WebSocket clients join standalone chat and receive the same message.
  After they disconnect, the script changes the Pod template, waits for a
  different Pod UID and repeats the exchange. ReCreate allows downtime.
- The clustered example uses both TCP and WebSocket. It checks login,
  presence, broadcast, balance and drained session counters. A restart
  will not restore the room or connections. Drain ingress first; never
  count on a rolling update to preserve state.

On exit, only the generated kind cluster, its temporary files and the
uniquely tagged local image are removed. If the host is killed, identify
that specific cluster with `kind get clusters` and delete only its exact
name. The [Compose example](../cluster/README.md) remains independent.
The custom-route and Tadpole examples still run as local processes;
neither ships an Operator workload here.
