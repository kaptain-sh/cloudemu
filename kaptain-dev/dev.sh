#!/usr/bin/env bash
set -euo pipefail

KWOK_VERSION=v0.8.0
DEV_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
CLUSTER="${KIND_CLUSTER_NAME:-kind}"
REGION="${AWS_REGION:-us-east-1}"
NAMESPACE=kaptain-system
OWNER="kaptain.sh/dev-cluster=$CLUSTER"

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
  kind load docker-image "$IMAGE" --name "$CLUSTER" >/dev/null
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
  kubectl -n "$NAMESPACE" create configmap "$1" --from-file="$2" --dry-run=client -o yaml |
    kubectl label --local -f - "$OWNER" -o yaml | kubectl apply -f - >/dev/null
}

seed_resources() {
  apply_configmap kaptain-dev-fixture-config "aws.yaml=$DEV_DIR/fixtures/aws.yaml"
  kubectl -n "$NAMESPACE" delete job kaptain-dev-seed --ignore-not-found >/dev/null
  apply_manifests seed-job
  if ! kubectl -n "$NAMESPACE" wait job/kaptain-dev-seed --for=condition=Complete --timeout=180s; then
    kubectl -n "$NAMESPACE" logs job/kaptain-dev-seed --all-containers >&2
    return 1
  fi
}

up() {
  SERVICE_CIDR="$(kubectl -n kube-system get cm kubeadm-config -o jsonpath='{.data.ClusterConfiguration}' | sed -n 's/^  serviceSubnet: //p')"
  : "${SERVICE_CIDR:?Cannot determine the Kind service CIDR}"
  load_image
  install_kwok
  # The namespace is shared with Kaptain. Never apply over its metadata.
  local message
  if ! message=$(kubectl create namespace "$NAMESPACE" 2>&1) && [[ "$message" != *"(AlreadyExists)"* ]]; then
    echo "$message" >&2
    return 1
  fi
  kubectl config view --raw --flatten --minify -o jsonpath='{.clusters[0].cluster.certificate-authority-data}' |
    apply_configmap kaptain-dev-cluster certificate-authority=/dev/stdin
  apply_manifests kaptain-dev-serviceaccount bridge-rbac seed-rbac cloudemu-service cloudemu-deployment
  kubectl -n "$NAMESPACE" rollout status deployment/kaptain-dev-cloudemu --timeout=120s
  seed_resources
  apply_manifests bridge-deployment
  kubectl -n "$NAMESPACE" rollout status deployment/kaptain-dev-bridge --timeout=120s
  apply_manifests imds
  kubectl -n "$NAMESPACE" rollout status daemonset/kaptain-dev-imds --timeout=120s
  apply_manifests aws-profile-configmap
  echo "Ready in Kind cluster $CLUSTER. AWS profile: $NAMESPACE/kaptain-dev-aws-profile"
  echo "Fixture IDs and NodeConfig: $NAMESPACE/kaptain-dev-fixtures"
}

down() {
  # Stop reconciliation before deleting its Nodes. Keep Kind, KWOK and Kaptain.
  kubectl -n "$NAMESPACE" delete deployment kaptain-dev-bridge --ignore-not-found --timeout=120s >/dev/null
  local owned=(-l "$OWNER" --ignore-not-found --timeout=120s)
  kubectl delete nodes "${owned[@]}" >/dev/null
  kubectl -n "$NAMESPACE" delete daemonset,deployment,job,pod,service,configmap,serviceaccount,role,rolebinding "${owned[@]}" >/dev/null
  kubectl delete clusterrole,clusterrolebinding "${owned[@]}" >/dev/null
  echo 'Development resources removed. Kind and shared KWOK remain available.'
}

case "${1:-}" in
  up) up ;;
  down) down ;;
  *) echo 'Usage: kaptain-dev/dev.sh up|down' >&2; exit 2 ;;
esac
