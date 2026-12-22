#!/bin/sh
set -eu
dir=/etc/kind-capacity
# A systemd BindReadOnlyPaths drop-in would also isolate kubelet's Pod
# volume mounts from containerd. Keep /var shared and privatize only the
# two mounts that contain the simulated hardware files.
mount --make-private /proc
mount --make-private /sys
mount -o bind,ro "$dir/online" /sys/devices/system/cpu/online
mount -o bind,ro "$dir/node" /sys/devices/system/node
mount -o bind,ro "$dir/meminfo" /proc/meminfo
if [ -d "$dir/kubelet.conf.d" ]; then
  set -- "$@" --config-dir="$dir/kubelet.conf.d"
fi
exec /usr/bin/kubelet "$@"
