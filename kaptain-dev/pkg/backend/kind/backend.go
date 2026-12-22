// Copyright 2026 The Kaptain Authors.
// SPDX-License-Identifier: MIT

// Package kind manages real kubelets in local Kind worker containers.
package kind

import (
	"context"
	"fmt"
	"path"
	"runtime"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/klog/v2"
)

type Backend struct {
	cluster      string
	controlPlane string
	image        string
	network      string
	caHash       string
	limits       WorkerLimits
}

func New(ctx context.Context, cluster string, ca []byte, limits WorkerLimits) (*Backend, error) {
	if limits.MemoryMiB == 0 {
		return nil, fmt.Errorf("worker memory limit must be positive")
	}
	control := cluster + "-control-plane"
	image, network, err := inspectControlPlane(ctx, cluster, control)
	if err != nil {
		return nil, err
	}
	hash, err := discoveryHash(ca)
	if err != nil {
		return nil, err
	}
	return &Backend{
		cluster:      cluster,
		controlPlane: control,
		image:        image,
		network:      network,
		caHash:       hash,
		limits:       limits,
	}, nil
}

func (d *Backend) workerName(id string) string {
	return d.cluster + "-worker-" + path.Base(id)
}

func (d *Backend) create(parent context.Context, node *corev1.Node, owner string) error {
	ctx, cancel := context.WithTimeout(parent, joinTimeout)
	defer cancel()
	if node.Status.NodeInfo.Architecture != runtime.GOARCH {
		return fmt.Errorf("instance architecture %s differs from host %s", node.Status.NodeInfo.Architecture, runtime.GOARCH)
	}
	id := node.Spec.ProviderID
	name := d.workerName(id)
	klog.InfoS("Creating Kind worker", "node", name, "providerID", id)
	container, err := d.startWorker(ctx, name, owner)
	if err != nil {
		return err
	}
	if err := d.join(ctx, container, name, node); err != nil {
		cleanup, done := context.WithTimeout(context.Background(), cleanupTimeout)
		defer done()
		if removeErr := removeWorker(cleanup, container); removeErr != nil {
			klog.ErrorS(removeErr, "Failed to clean up worker", "node", name)
		}
		return err
	}
	klog.InfoS("Joined Kind worker", "node", name, "providerID", id)
	return nil
}
