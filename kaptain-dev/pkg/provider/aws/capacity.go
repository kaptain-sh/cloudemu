// Copyright 2026 The Kaptain Authors.
// SPDX-License-Identifier: MIT

package aws

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

func nodeStatus(info types.InstanceTypeInfo, settings *Kubelet, diskGiB int64) (corev1.NodeStatus, error) {
	if info.GpuInfo != nil || info.FpgaInfo != nil || info.InferenceAcceleratorInfo != nil {
		return corev1.NodeStatus{}, fmt.Errorf("accelerator execution is not simulated")
	}
	if info.VCpuInfo == nil ||
		info.MemoryInfo == nil ||
		info.NetworkInfo == nil ||
		info.ProcessorInfo == nil ||
		len(info.ProcessorInfo.SupportedArchitectures) == 0 {
		return corev1.NodeStatus{}, fmt.Errorf("incomplete instance type metadata")
	}
	cpus, memory := int64(aws.ToInt32(info.VCpuInfo.DefaultVCpus)), aws.ToInt64(info.MemoryInfo.SizeInMiB)*925/1000
	defaultPods := min(int64(110),
		int64(aws.ToInt32(info.NetworkInfo.MaximumNetworkInterfaces))*(int64(aws.ToInt32(info.NetworkInfo.Ipv4AddressesPerInterface))-1)+2)
	pods := defaultPods
	if settings.MaxPods != nil {
		pods = *settings.MaxPods
	}
	if settings.PodsPerCore > 0 {
		pods = min(pods, cpus*settings.PodsPerCore)
	}
	architecture := string(info.ProcessorInfo.SupportedArchitectures[0])
	if architecture == "x86_64" {
		architecture = "amd64"
	}
	if architecture != "amd64" && architecture != "arm64" {
		return corev1.NodeStatus{}, fmt.Errorf("unsupported architecture %s", architecture)
	}
	if cpus <= 0 || memory <= 0 || pods <= 0 || diskGiB <= 0 {
		return corev1.NodeStatus{}, fmt.Errorf("invalid node capacity")
	}
	capacity := corev1.ResourceList{
		corev1.ResourceCPU:              *resource.NewQuantity(cpus, resource.DecimalSI),
		corev1.ResourceMemory:           resource.MustParse(fmt.Sprintf("%dMi", memory)),
		corev1.ResourcePods:             *resource.NewQuantity(pods, resource.DecimalSI),
		corev1.ResourceEphemeralStorage: resource.MustParse(fmt.Sprintf("%dGi", diskGiB)),
	}
	allocatable, err := allocatableResources(capacity, settings, defaultPods)
	if err != nil {
		return corev1.NodeStatus{}, err
	}
	return corev1.NodeStatus{
		Capacity:    capacity,
		Allocatable: allocatable,
		NodeInfo: corev1.NodeSystemInfo{
			Architecture:    architecture,
			OperatingSystem: "linux",
			OSImage:         "Amazon Linux 2023 (simulated)",
		},
	}, nil
}

func allocatableResources(capacity corev1.ResourceList, settings *Kubelet, defaultPods int64) (corev1.ResourceList, error) {
	cpus := capacity.Cpu().Value()
	kube := map[string]string{"cpu": fmt.Sprintf("%dm", reservedCPU(cpus)), "memory": fmt.Sprintf("%dMi", 255+11*defaultPods)}
	if settings.CLIMaps["kube-reserved"] {
		kube = map[string]string{}
	}
	for key, value := range settings.KubeReserved {
		kube[key] = value
	}
	eviction := map[string]string{"memory.available": "100Mi", "nodefs.available": "10%"}
	if settings.CLIMaps["eviction-hard"] {
		eviction = map[string]string{}
	}
	for key, value := range settings.EvictionHard {
		eviction[key] = value
	}
	allocatable := capacity.DeepCopy()
	for key := range capacity {
		if key == corev1.ResourcePods {
			continue
		}
		available := allocatable[key]
		for _, reservation := range []map[string]string{kube, settings.SystemReserved} {
			if value := reservation[string(key)]; value != "" {
				reserved, err := resource.ParseQuantity(value)
				if err != nil || reserved.Sign() < 0 {
					return nil, fmt.Errorf("invalid %s reservation", key)
				}
				available.Sub(reserved)
			}
		}
		signal := ""
		if key == corev1.ResourceMemory {
			signal = "memory.available"
		}
		if key == corev1.ResourceEphemeralStorage {
			signal = "nodefs.available"
		}
		if value := eviction[signal]; signal != "" && value != "" {
			reserved, err := threshold(value, capacity[key])
			if err != nil {
				return nil, err
			}
			available.Sub(reserved)
		}
		if available.Sign() <= 0 {
			return nil, fmt.Errorf("nonpositive allocatable %s", key)
		}
		allocatable[key] = available
	}
	return allocatable, nil
}

func reservedCPU(cpus int64) int64 {
	remaining, total := cpus*1000, int64(0)
	for _, tier := range []struct{ size, rate int64 }{{1000, 60}, {1000, 10}, {2000, 5}} {
		part := min(remaining, tier.size)
		total += part * tier.rate
		remaining -= part
	}
	return (total + remaining*25/10) / 1000
}

func threshold(value string, capacity resource.Quantity) (resource.Quantity, error) {
	if strings.HasSuffix(value, "%") {
		fraction, err := strconv.ParseFloat(strings.TrimSuffix(value, "%"), 64)
		if err != nil || fraction < 0 || fraction > 100 {
			return resource.Quantity{}, fmt.Errorf("invalid eviction threshold %s", value)
		}
		return *resource.NewQuantity(int64(float64(capacity.Value())*fraction/100), resource.BinarySI), nil
	}
	q, err := resource.ParseQuantity(value)
	if err != nil || q.Sign() < 0 {
		return q, fmt.Errorf("invalid eviction threshold %s", value)
	}
	return q, nil
}
