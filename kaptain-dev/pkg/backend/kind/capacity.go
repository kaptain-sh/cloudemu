// Copyright 2026 The Kaptain Authors.
// SPDX-License-Identifier: MIT

package kind

import (
	"context"
	_ "embed"
	"fmt"
	"runtime"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

const simulationLabel = "kind-worker.kaptain.sh/simulated"

//go:embed scripts/configure-capacity.sh
var configureCapacityScript string

//go:embed scripts/start-kubelet.sh
var startKubeletScript string

// A standalone worker is tainted and excluded from Cloudemu garbage collection.
func (d *Backend) Standalone(ctx context.Context, cpus, memoryGiB int64) error {
	if cpus < 1 || cpus > maxSimulatedCPUs || memoryGiB < 1 || memoryGiB > maxSimulatedMemoryGiB {
		return fmt.Errorf("expected 1..%d CPUs and 1..%d GiB", maxSimulatedCPUs, maxSimulatedMemoryGiB)
	}
	node := &corev1.Node{}
	node.Spec.ProviderID = fmt.Sprintf("kind://docker/%s/sim-%dcpu-%dgi", d.cluster, cpus, memoryGiB)
	node.Status.NodeInfo.Architecture = runtime.GOARCH
	node.Status.Capacity = corev1.ResourceList{
		corev1.ResourceCPU:    *resource.NewQuantity(cpus, resource.DecimalSI),
		corev1.ResourceMemory: *resource.NewQuantity(memoryGiB<<30, resource.BinarySI),
	}
	node.Labels = map[string]string{simulationLabel: "true"}
	node.Spec.Taints = []corev1.Taint{{Key: simulationLabel, Value: "true", Effect: corev1.TaintEffectNoSchedule}}
	return d.create(ctx, node, simulationLabel+"=true")
}

// Only kubelet sees the simulated hardware. Docker enforces the actual memory limit.
func configureCapacity(ctx context.Context, container string, capacity corev1.ResourceList) error {
	cpus, memoryKiB := capacity.Cpu().Value(), capacity.Memory().Value()>>10
	if cpus < 1 || cpus > maxSimulatedCPUs || memoryKiB < 1 {
		return fmt.Errorf("invalid worker capacity: %d CPUs, %d KiB", cpus, memoryKiB)
	}
	out, err := execWithInput(ctx, container, strings.NewReader(startKubeletScript),
		"bash", "-c", configureCapacityScript, "configure-capacity.sh",
		strconv.FormatInt(cpus, 10), strconv.FormatInt(memoryKiB, 10))
	if err != nil {
		return fmt.Errorf("configure kubelet capacity: %w: %s", err, out)
	}
	return nil
}
