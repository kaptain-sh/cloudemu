#!/usr/bin/env bash
set -euo pipefail

KWOK_VERSION=v0.8.0
DEV_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
CLUSTER="${KIND_CLUSTER_NAME:-kind}"
REGION="${AWS_REGION:-us-east-1}"
NAMESPACE=kaptain-system
OWNER="kaptain.sh/dev-cluster=$CLUSTER"
WORKERS=kind

usage() {
  echo 'Usage: kaptain-dev/dev.sh up [--kwok] | down' >&2
  exit 2
}

if [[ $# == 2 && "$1" == up ]]; then
  case "$2" in
    --kwok) WORKERS=kwok ;;
    --kind-workers) ;; # Keep the original explicit Kind command working.
    *) usage ;;
  esac
elif (( $# > 1 )); then
  usage
fi

# These values are interpolated into manifests and label selectors.
if [[ ! "$CLUSTER" =~ ^[a-z0-9][a-z0-9-]*$ || ! "$REGION" =~ ^[a-z0-9-]+$ ]]; then
  echo 'Invalid Kind cluster name or AWS region.' >&2
  exit 1
fi

load_image() {
  local source="${KAPTAIN_DEV_IMAGE:-ghcr.io/kaptain-sh/kaptain-dev:development}" id
  if [[ -z "${KAPTAIN_DEV_IMAGE:-}" ]] || ! docker image inspect "$source" >/dev/null 2>&1; then
    echo "Pulling $source..."
    docker pull -q "$source" >/dev/null
  fi
  # Pin all three binaries to the same image, even when the source tag moves.
  id="$(docker image inspect --format '{{.Id}}' "$source")"
  IMAGE="kaptain-dev:${id#sha256:}"
  docker tag "$source" "$IMAGE"
  if [[ "$WORKERS" == kind ]]; then
    # A local multi-platform tag may only have blobs for the host platform.
    local platform
    platform=$(docker image inspect --format '{{.Os}}/{{.Architecture}}' "$IMAGE")
    docker image save --platform "$platform" "$IMAGE" |
      docker exec -i "$CLUSTER-control-plane" ctr -n k8s.io images import --platform "$platform" - >/dev/null
  else
    kind load docker-image "$IMAGE" --name "$CLUSTER" >/dev/null
  fi
}

install_kwok() {
  local base="https://github.com/kubernetes-sigs/kwok/releases/download/$KWOK_VERSION"
  if ! kubectl -n kube-system get deployment kwok-controller >/dev/null 2>&1; then
    echo "Installing KWOK $KWOK_VERSION..."
    kubectl apply --server-side -f "$base/kwok.yaml" >/dev/null
    kubectl -n kube-system patch deployment kwok-controller --type=merge -p \
      '{"spec":{"template":{"spec":{"nodeSelector":{"node-role.kubernetes.io/control-plane":""},"tolerations":[{"operator":"Exists"}]}}}}' >/dev/null
  fi
  kubectl wait crd/stages.kwok.x-k8s.io --for=condition=Established --timeout=60s >/dev/null
  # A partial installation can return AlreadyExists. Keep existing custom stages.
  local stages=(stages node-initialize pod-ready pod-delete)
  if ! kubectl get "${stages[@]}" >/dev/null 2>&1; then
    kubectl create -f "$base/stage-fast.yaml" >/dev/null || kubectl get "${stages[@]}" >/dev/null
  fi
  kubectl -n kube-system rollout status deployment/kwok-controller --timeout=120s
}

apply_manifests() {
  local name
  for name in "$@"; do
    sed -e "s|__CLUSTER__|$CLUSTER|g" -e "s|__REGION__|$REGION|g" \
      -e "s|__IMAGE__|$IMAGE|g" -e "s|__SERVICE_CIDR__|$SERVICE_CIDR|g" \
      "$DEV_DIR/manifests/$name.yaml" | kubectl apply -f - >/dev/null
  done
}

apply_configmap() {
  local name=$1
  shift
  kubectl -n "$NAMESPACE" create configmap "$name" "$@" --dry-run=client -o yaml |
    kubectl label --local -f - "$OWNER" -o yaml | kubectl apply -f - >/dev/null
}

seed_resources() {
  apply_configmap kaptain-dev-fixture-config --from-file="aws.yaml=$DEV_DIR/fixtures/aws.yaml"
  kubectl -n "$NAMESPACE" delete job kaptain-dev-seed --ignore-not-found >/dev/null
  apply_manifests seed-job
  if ! kubectl -n "$NAMESPACE" wait job/kaptain-dev-seed --for=condition=Complete --timeout=180s; then
    kubectl -n "$NAMESPACE" logs job/kaptain-dev-seed --all-containers >&2
    return 1
  fi
}

# The Docker client stays on the host. Keep the ephemeral port-forward tied to
# the foreground controller so it cannot silently reconnect to another cluster.
run_kind_workers() {
  local port
  worker_dir=$(mktemp -d)
  worker=
  forward=
  cleanup() {
    if [[ -n "${worker:-}" ]]; then
      kill "$worker" 2>/dev/null || true
      wait "$worker" 2>/dev/null || true
    fi
    if [[ -n "${forward:-}" ]]; then
      kill "$forward" 2>/dev/null || true
    fi
    rm -rf "$worker_dir"
  }
  trap cleanup EXIT
  trap 'exit 0' INT TERM
  go build -C "$DEV_DIR" -p 1 -o "$worker_dir/kind-worker" ./cmd/kind-worker
  kubectl -n "$NAMESPACE" port-forward --address=127.0.0.1 service/kaptain-dev-cloudemu :4566 >"$worker_dir/forward" 2>&1 &
  forward=$!
  for ((n=0;n<100;n++)); do
    port=$(sed -n 's/^Forwarding from 127.0.0.1:\([0-9]*\) .*/\1/p' "$worker_dir/forward")
    [[ -n "$port" ]] && break
    kill -0 "$forward" 2>/dev/null || break
    sleep .1
  done
  if [[ -z "$port" ]]; then
    cat "$worker_dir/forward" >&2
    return 1
  fi
  local args=(--cluster "$CLUSTER" --region "$REGION" --port "$port")
  [[ -z "${KIND_MAX_WORKERS:-}" ]] || args+=(--max-workers "$KIND_MAX_WORKERS")
  [[ -z "${KIND_WORKER_MEMORY_MIB:-}" ]] || args+=(--worker-memory-mib "$KIND_WORKER_MEMORY_MIB")
  [[ -z "${KIND_WORKER_SWAP_MIB:-}" ]] || args+=(--worker-swap-mib "$KIND_WORKER_SWAP_MIB")
  "$worker_dir/kind-worker" "${args[@]}" &
  worker=$!
  wait -n "$forward" "$worker"
}

# Verify both the context and the API endpoint/CA before any cluster changes.
check_cluster() {
  local identity expected actual
  if [[ -z "${KUBECONFIG:-}" || "$(kubectl config current-context)" != "kind-$CLUSTER" ]]; then
    echo "Set KUBECONFIG to the kubeconfig for kind-$CLUSTER." >&2
    return 1
  fi
  identity='{.clusters[0].cluster.server}{" "}{.clusters[0].cluster.certificate-authority-data}'
  actual=$(kubectl config view --raw --minify --flatten -o jsonpath="$identity")
  expected=$(kind get kubeconfig --name "$CLUSTER" | kubectl --kubeconfig=/dev/stdin config view --raw --minify -o jsonpath="$identity")
  if [[ "$actual" != "$expected" || -z "$expected" ]]; then
    echo "KUBECONFIG does not match the local Kind cluster $CLUSTER." >&2
    return 1
  fi
}

check_backend() {
  local current bridge
  current=$(kubectl -n "$NAMESPACE" get configmap kaptain-dev-cluster --ignore-not-found -o jsonpath='{.data.nodeBackend}')
  if [[ "$1" == down ]]; then
    # Clusters created before nodeBackend was recorded used KWOK.
    WORKERS=${current:-kwok}
  elif [[ -n "$current" && "$current" != "$WORKERS" ]]; then
    echo "This cluster uses $current. Stop it with dev.sh down before switching to $WORKERS." >&2
    return 1
  fi
  if [[ "$WORKERS" == kind ]]; then
    # go run -C changes the working directory for cleanup.
    if [[ "$KUBECONFIG" != /* ]]; then export KUBECONFIG="$PWD/$KUBECONFIG"; fi
    exec 9<"$KUBECONFIG"
    flock -n 9 || { echo 'Stop the foreground Kind worker controller with Ctrl-C first.' >&2; return 1; }
    bridge=$(kubectl -n "$NAMESPACE" get deployment kaptain-dev-bridge --ignore-not-found -o name)
    if [[ -n "$bridge" ]]; then
      echo 'Use a dedicated Kind cluster without the KWOK bridge.' >&2
      return 1
    fi
  fi
}

up() {
  SERVICE_CIDR="$(kubectl -n kube-system get cm kubeadm-config -o jsonpath='{.data.ClusterConfiguration}' | sed -n 's/^  serviceSubnet: //p')"
  : "${SERVICE_CIDR:?Cannot determine the Kind service CIDR}"
  load_image
  if [[ "$WORKERS" == kwok ]]; then
    install_kwok
  fi
  # The namespace is shared with Kaptain. Never apply over its metadata.
  local message
  if ! message=$(kubectl create namespace "$NAMESPACE" 2>&1) && [[ "$message" != *"(AlreadyExists)"* ]]; then
    echo "$message" >&2
    return 1
  fi
  kubectl config view --raw --flatten --minify -o jsonpath='{.clusters[0].cluster.certificate-authority-data}' |
    apply_configmap kaptain-dev-cluster --from-file=certificate-authority=/dev/stdin --from-literal="nodeBackend=$WORKERS"
  apply_manifests kaptain-dev-serviceaccount seed-rbac cloudemu-service cloudemu-deployment
  kubectl -n "$NAMESPACE" rollout status deployment/kaptain-dev-cloudemu --timeout=120s
  seed_resources
  if [[ "$WORKERS" == kwok ]]; then
    apply_manifests bridge-rbac bridge-deployment
    kubectl -n "$NAMESPACE" rollout status deployment/kaptain-dev-bridge --timeout=120s
  fi
  apply_manifests imds
  kubectl -n "$NAMESPACE" rollout status daemonset/kaptain-dev-imds --timeout=120s
  apply_manifests aws-profile-configmap
  echo "Ready in Kind cluster $CLUSTER. AWS profile: $NAMESPACE/kaptain-dev-aws-profile"
  echo "Fixture IDs and NodeConfig: $NAMESPACE/kaptain-dev-fixtures"
  if [[ "$WORKERS" == kind ]]; then
    run_kind_workers
  fi
}

down() {
  # Stop reconciliation before deleting its Nodes. Keep Kind, KWOK and Kaptain.
  local owned=(-l "$OWNER" --ignore-not-found --timeout=120s)
  if [[ "$WORKERS" == kind ]]; then
    go run -C "$DEV_DIR" -p 1 ./cmd/kind-worker --cluster "$CLUSTER" --cleanup
  else
    kubectl -n "$NAMESPACE" delete deployment --field-selector=metadata.name=kaptain-dev-bridge "${owned[@]}" >/dev/null
    kubectl delete nodes "${owned[@]}" >/dev/null
  fi
  kubectl -n "$NAMESPACE" delete daemonset,deployment,job,pod,service,configmap,serviceaccount,role,rolebinding "${owned[@]}" >/dev/null
  kubectl delete clusterrole,clusterrolebinding "${owned[@]}" >/dev/null
  echo 'Development resources removed. Kind and shared KWOK remain available.'
}

case "${1:-}" in
  up|down)
    check_cluster
    check_backend "$1"
    if [[ "$1" == up ]]; then up; else down; fi
    ;;
  *) usage ;;
esac
