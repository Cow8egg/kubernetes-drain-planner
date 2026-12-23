#!/usr/bin/env bash
# Run from the repository root with Docker, kind, kubectl, Go and Python 3.
set -euo pipefail
umask 077
scratch=$(mktemp -d)
export KUBECONFIG="$scratch/private"
cluster="drain-$(basename "$scratch" | tr -cd '[:alnum:]' | tr '[:upper:]' '[:lower:]')"
image=kindest/node:v1.37.0@sha256:a1ed56cfb0e7b93589bdf97c8cd566405a265939e3620fc4f5de89adff580ae5
cleanup() {
  kind delete cluster --name "$cluster" >/dev/null
  rm -rf "$scratch"
}
trap cleanup EXIT
trap 'exit 130' INT TERM
go build -o "$scratch/planner" .
code=0
"$scratch/planner" examples/protected.json > "$scratch/blocked" || code=$?
test "$code" = 1
grep -q 'budget blocks api' "$scratch/blocked"
"$scratch/planner" examples/released.json > "$scratch/released"
destination=$(python3 - "$scratch/released" <<'PYTHON'
import json
import sys
with open(sys.argv[1]) as plan:
    evictions = [s for s in json.load(plan)["steps"] if s["action"] == "evict"]
if len(evictions) != 1 or evictions[0]["targets"] != ["sample"]:
    raise SystemExit("expected exactly one eviction")
print(evictions[0]["destination"])
PYTHON
)
test "$destination" = worker2
kind create cluster --config ci/kind.yaml --name "$cluster" --kubeconfig "$KUBECONFIG" --image "$image" --wait 120s

# Restrict every API call to the newly created context.
test "$(kubectl config current-context)" = "kind-$cluster"
k() { kubectl --context "kind-$cluster" --request-timeout=100s "$@"; }
source_node="$cluster-worker"
target="$cluster-$destination"
k wait --for=condition=Ready nodes --all --timeout=90s
k label node "$source_node" lab.dev/eligible=true
k apply -f ci/workload.yaml
k wait --for=create pod -l app=sample --timeout=60s
pod() { k get pod -l app=sample -o jsonpath='{.items[0].metadata.name}'; }
approve() {
  k patch pod "$1" --subresource=status --type=strategic \
    -p '{"status":{"conditions":[{"type":"lab.dev/approved","status":"True"}]}}'
  k wait --for=condition=Ready "pod/$1" --timeout=60s
}
original=$(pod)
k wait --for=condition=ContainersReady "pod/$original" --timeout=60s
approve "$original"
test "$(k get pod "$original" -o jsonpath='{.spec.nodeName}')" = "$source_node"
k label node "$target" lab.dev/eligible=true
k wait --for=jsonpath='{.status.currentHealthy}'=1 pdb/sample --timeout=60s
k cordon "$source_node"
evict() {
  printf '{"apiVersion":"policy/v1","kind":"Eviction","metadata":{"name":"%s","namespace":"default"}}' "$original" |
    k create --raw "/api/v1/namespaces/default/pods/$original/eviction" -f -
}
if evict >"$scratch/rejection" 2>&1; then
  echo "unexpected protected eviction" >&2
  exit 1
fi
grep -i 'disruption budget' "$scratch/rejection"
k wait --for=condition=Ready "pod/$original" --timeout=30s
k patch pdb sample --type=merge -p '{"spec":{"minAvailable":0}}'
k wait --for=jsonpath='{.status.disruptionsAllowed}'=1 pdb/sample --timeout=60s
evict
k wait --for=delete "pod/$original" --timeout=60s
k wait --for=create pod -l app=sample --timeout=60s
replacement=$(pod)
test "$replacement" != "$original"
k wait --for=condition=ContainersReady "pod/$replacement" --timeout=60s
test "$(k get pod "$replacement" -o jsonpath='{.spec.nodeName}')" = "$target"
test "$(k get pod "$replacement" -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}')" = False
echo "Replacement scheduled on worker2. Readiness gate still closed."
approve "$replacement"
k wait --for=jsonpath='{.status.currentHealthy}'=1 pdb/sample --timeout=60s

# Re-register the drained worker in the disposable cluster with a fresh UID.
uid=$(k get node "$source_node" -o jsonpath='{.metadata.uid}')
test "$(docker inspect --format '{{index .Config.Labels "io.x-k8s.kind.cluster"}}' "$source_node")" = "$cluster"
docker stop --time 10 "$source_node" >/dev/null
k delete node "$source_node" --timeout=60s
docker start "$source_node" >/dev/null
k wait --for=create "node/$source_node" --timeout=90s
k wait --for=condition=Ready "node/$source_node" --timeout=90s
test "$(k get node "$source_node" -o jsonpath='{.metadata.uid}')" != "$uid"
k wait --for=condition=Ready "pod/$replacement" --timeout=60s
echo "Worker re-registered with a new node UID. Replacement pod remains Ready."
