#!/usr/bin/env bash
# Runs inside a fresh Kind worker before kubeadm starts the kubelet.
set -euo pipefail
if [[ ! -f /kind/version || -e /etc/kubernetes/kubelet.conf ]]; then
  echo 'Expected an unregistered Kind worker.' >&2
  exit 1
fi
cpus=$1
memory_kib=$2
dir=/etc/kind-capacity
numa="$dir/node/node0"
mkdir -p "$numa/hugepages"
# The host streams the kubelet wrapper on stdin.
cat > "$dir/start-kubelet.sh"
# cAdvisor enumerates CPU directories per NUMA node and filters by online CPUs.
for ((i=0; i<cpus; i++)); do
  topology="$numa/cpu$i/topology"
  mkdir -p "$topology"
  echo "$i" > "$topology/core_id"
  echo 0 > "$topology/physical_package_id"
done
echo "0-$((cpus - 1))" > "$dir/online"
echo 10 > "$numa/distance"
echo "Node 0 MemTotal: $memory_kib kB" > "$numa/meminfo"
sed "s/^MemTotal:.*/MemTotal: $memory_kib kB/" /proc/meminfo > "$dir/meminfo"

# Virtual CPU IDs cannot be applied to a real cpuset. For oversized workers
# leave the aggregate limit to Docker. Without a kubelet QoS parent, containerd
# needs cgroupfs to create its own container cgroups.
if (( cpus > $(nproc) )); then
  sed -i 's/SystemdCgroup = true/SystemdCgroup = false/g' /etc/containerd/config.toml
  systemctl restart containerd
  mkdir -p "$dir/kubelet.conf.d"
  cat > "$dir/kubelet.conf.d/capacity.conf" <<'KUBELET'
apiVersion: kubelet.config.k8s.io/v1beta1
kind: KubeletConfiguration
cgroupRoot: /
cgroupsPerQOS: false
enforceNodeAllocatable: [none]
KUBELET
fi

cat > /etc/systemd/system/kubelet.service.d/40-kind-capacity.conf <<'CONF'
[Service]
ExecStart=
ExecStart=/usr/bin/unshare --mount --propagation unchanged /bin/sh /etc/kind-capacity/start-kubelet.sh $KUBELET_KUBECONFIG_ARGS $KUBELET_CONFIG_ARGS $KUBELET_KUBEADM_ARGS $KUBELET_EXTRA_ARGS
CONF
systemctl daemon-reload
