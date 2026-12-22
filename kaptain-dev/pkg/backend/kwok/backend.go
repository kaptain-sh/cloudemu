// Copyright 2026 The Kaptain Authors.
// SPDX-License-Identifier: MIT

// Package kwok registers simulated Nodes managed by KWOK.
package kwok

import (
	"context"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	coreclient "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/klog/v2"

	lab "github.com/kaptain-sh/cloudemu/kaptain-dev/pkg"
	"github.com/kaptain-sh/cloudemu/kaptain-dev/pkg/bridge"
)

type Backend struct {
	kube    coreclient.CoreV1Interface
	cluster string
}

func New(kube coreclient.CoreV1Interface, cluster string) *Backend {
	return &Backend{kube: kube, cluster: cluster}
}

func (b *Backend) Sync(ctx context.Context, snapshot bridge.Snapshot) error {
	nodes, err := b.kube.Nodes().List(ctx, metav1.ListOptions{LabelSelector: lab.OwnerLabel + "=" + b.cluster})
	if err != nil {
		return err
	}
	existing := map[string]*corev1.Node{}
	for i := range nodes.Items {
		node := &nodes.Items[i]
		if b.owned(node) {
			existing[node.Spec.ProviderID] = node
		}
	}
	for id, desired := range snapshot.Desired() {
		if err := b.ensureNode(ctx, desired, existing[id]); err != nil {
			klog.ErrorS(err, "Cannot register emulated instance", "providerID", id)
		}
	}
	for id, node := range existing {
		if !snapshot.Terminated(id) || node.DeletionTimestamp != nil {
			continue
		}
		if err := b.deleteNode(ctx, node); err != nil {
			return err
		}
	}
	return nil
}
