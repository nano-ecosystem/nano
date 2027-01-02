#!/usr/bin/env bash
# This check owns a new, single-use kind cluster. Never target the current context.
set -euo pipefail
umask 077
cd "$(git rev-parse --show-toplevel)"
for tool in go helm kind kubectl docker jq openssl curl sha256sum; do
  command -v "$tool" >/dev/null || { echo "missing: $tool" >&2; exit 1; }
done
dir=examples/operator
sha=$(git rev-parse HEAD)
if [[ -n $(git status --porcelain --untracked-files=normal) ]]; then
  echo "Use a clean checkout: the image is built from git archive HEAD" >&2
  exit 1
fi
tmp=$(mktemp -d)
name=nano-$(openssl rand -hex 8)
image=nano-demo:$sha-$name
# Only use a new kubeconfig. Never merge or delete the user's contexts.
export KUBECONFIG="$tmp/config"
export HELM_CACHE_HOME="$tmp/cache" HELM_CONFIG_HOME="$tmp/helm" HELM_DATA_HOME="$tmp/data"
owned=false
built=false
pids=()
stop_forwards() {
  local pid
  for pid in "${pids[@]}"; do
    kill "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  done
  pids=()
}
k() { kubectl --context "kind-$name" --namespace nano-demo "$@"; }
cleanup() {
  local rc=$?
  trap - EXIT
  set +e
  stop_forwards
  if "$owned"; then
    if ((rc)); then
      k get clonesets,pods,services -o wide
      k get events --sort-by=.lastTimestamp
      kubectl --context "kind-$name" -n kruise-system get pods
      for role in lobby seed domain edge; do
        k logs -l "app.kubernetes.io/name=nano-$role" --tail=30
      done
    fi
    kind delete cluster --name "$name" --kubeconfig "$KUBECONFIG" || rc=1
  fi
  if "$built"; then docker image rm "$image" >/dev/null || rc=1; fi
  rm -rf "$tmp"
  exit "$rc"
}
trap cleanup EXIT
trap 'exit 1' INT TERM

# Verify the published release before executing any template or installing RBAC.
curl -fsSL --retry 3 --max-time 90 -o "$tmp/kruise.tgz" \
  https://github.com/openkruise/charts/releases/download/kruise-1.9.3/kruise-1.9.3.tgz
echo "327c7d186d9b9b0eaff26e0638aaceee5ad73d348384e05c479dfc409edd8c42  $tmp/kruise.tgz" | sha256sum -c -
git archive "$sha" | docker build -f "$dir/Dockerfile" -t "$image" -
built=true
kind create cluster --name "$name" --kubeconfig "$KUBECONFIG" --wait 120s \
  --image kindest/node:v1.35.8@sha256:07b2536e30b803ed61d1677a79df6115f798ce64c80f9e22f6ed45afd09323c0
owned=true
kind load docker-image --name "$name" "$image"
helm install kruise "$tmp/kruise.tgz" --kube-context "kind-$name" --wait --timeout 4m \
  --set manager.replicas=1 --set-string featureGates=KruiseDaemon=false \
  --set-string manager.image.tag=v1.9.3@sha256:c5528dee0dd2d8dc0a7b0380ab88056ec0cbc0bc22f938078bcb94536d035462
k wait --for=condition=Established --timeout=60s crd/clonesets.apps.kruise.io
kubectl --context "kind-$name" -n kruise-system rollout status deployment/kruise-controller-manager --timeout=120s
k create namespace nano-demo
bash "$dir/certs.sh" "$tmp/pki"
for role in seed domain edge; do
  k create secret generic "$role-identity" --from-file="ca.crt=$tmp/pki/ca.crt" \
    --from-file="tls.crt=$tmp/pki/$role.crt" --from-file="tls.key=$tmp/pki/$role.key"
done

# Reject a malformed replica count before creating any workload.
sed 's/replicas: 1/replicas: invalid/' "$dir/lobby.yaml" > "$tmp/invalid.yaml"
if k apply --dry-run=server --validate=strict -f "$tmp/invalid.yaml" > "$tmp/rejected" 2>&1; then
  echo 'invalid CloneSet accepted' >&2
  exit 1
fi
grep -i 'replicas' "$tmp/rejected"

wait_ready() {
  local role=$1
  for _ in {1..90}; do
    if k get cloneset "$role" -o json | jq -e '
      .status.observedGeneration == .metadata.generation and
      .status.updatedReadyReplicas == 1 and .status.readyReplicas == 1 and .status.replicas == 1' >/dev/null; then
      return 0
    fi
    sleep 2
  done
  echo "CloneSet $role did not reconcile" >&2
  return 1
}
for role in lobby seed domain edge; do
  sed "s/nano-demo:local/$image/" "$dir/$role.yaml" > "$tmp/$role.yaml"
  k apply --dry-run=server --validate=strict -f "$tmp/$role.yaml"
  k apply -f "$tmp/$role.yaml"
  wait_ready "$role"
done

# Request ephemeral local ports; never attach a probe to a pre-existing listener.
forward() {
  local role=$1 remote=$2 log="$tmp/fwd-$1-$2" pid
  kubectl --context "kind-$name" --namespace nano-demo port-forward --address 127.0.0.1 "service/$role" ":$remote" >"$log" 2>&1 &
  pid=$!
  pids+=("$pid")
  for _ in {1..100}; do
    if ! kill -0 "$pid" 2>/dev/null; then break; fi
    addr=$(awk '/^Forwarding from 127[.]0[.]0[.]1:/ {print $3; exit}' "$log")
    if [[ "$addr" =~ ^127\.0\.0\.1:[0-9]+$ ]]; then return 0; fi
    sleep 0.2
  done
  cat "$log" >&2
  return 1
}
probe_lobby() {
  forward lobby 3250
  E2E_OPERATOR_CHAT="$addr" go test -race -tags e2e -v -count=1 -run '^TestOperatorChat$' ./tests/e2e | tee "$tmp/chat.log"
  grep -q '^--- PASS: TestOperatorChat ' "$tmp/chat.log"
  stop_forwards
}
probe_lobby
# Both clients have closed. Recreate the standalone chat; expect a new pod, not restored sessions.
uid() { k get pods -l app.kubernetes.io/name=nano-lobby -o json | jq -er '.items | select(length==1) | .[0].metadata.uid'; }
old=$(uid)
k patch cloneset lobby --type merge -p '{"spec":{"template":{"metadata":{"annotations":{"demo.nanogg.dev/revision":"2"}}}}}'
wait_ready lobby
new=$(uid)
test "$new" != "$old"
echo "lobby uid: $old -> $new"
probe_lobby

forward seed 12345; export E2E_EXAMPLE_WEB_URL="http://$addr/web/"
forward seed 18080; export E2E_EXAMPLE_SEED_HEALTH="http://$addr"
forward domain 18082; export E2E_EXAMPLE_CHAT_HEALTH="http://$addr"
forward edge 18081; export E2E_EXAMPLE_EDGE_HEALTH="http://$addr"
forward edge 24590; export E2E_EXAMPLE_EDGE_TCP="$addr" E2E_EXAMPLE_EDGE_WS="ws://$addr/nano"
for url in "$E2E_EXAMPLE_SEED_HEALTH" "$E2E_EXAMPLE_CHAT_HEALTH" "$E2E_EXAMPLE_EDGE_HEALTH"; do
  curl -fsS --max-time 5 "$url/stats" | jq -e 'select(.ready and .clusterMTLS) | {role,serviceAddr,clusterMembers,remoteServices}'
done
go test -race -tags e2e -v -count=1 -run '^TestExamplesClusterSmoke$' ./tests/e2e | tee "$tmp/cluster.log"
grep -q '^--- PASS: TestExamplesClusterSmoke ' "$tmp/cluster.log"
stop_forwards
k get clonesets,pods,services
k get events --sort-by=.lastTimestamp
