// Copyright 2026 The Kaptain Authors.
// SPDX-License-Identifier: MIT

// Package bridge reconciles emulated instances into KWOK-managed Nodes.
package bridge

import (
	"context"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	coreclient "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/klog/v2"

	lab "github.com/kaptain-sh/cloudemu/kaptain-dev/pkg"
)

type Provider interface {
	// ListNodes returns all active provider IDs, with nil for instances that
	// should retain an existing Node but cannot register one yet.
	ListNodes(context.Context) (map[string]*corev1.Node, error)
	MatchesProviderID(string) bool
}

type Bridge struct {
	provider Provider
	kube     coreclient.CoreV1Interface
	cluster  string
}

func New(provider Provider, kube coreclient.CoreV1Interface, cluster string) *Bridge {
	return &Bridge{provider: provider, kube: kube, cluster: cluster}
}

func (b *Bridge) Run(ctx context.Context, interval time.Duration) error {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := b.Reconcile(ctx); err != nil && ctx.Err() == nil {
			klog.ErrorS(err, "Reconcile failed")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

func (b *Bridge) Reconcile(ctx context.Context) error {
	// Never garbage-collect Nodes from an incomplete snapshot.
	active, err := b.provider.ListNodes(ctx)
	if err != nil {
		return err
	}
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
	for id, desired := range active {
		if desired == nil {
			continue
		}
		if err := b.ensureNode(ctx, desired, existing[id]); err != nil {
			klog.ErrorS(err, "Cannot register emulated instance", "providerID", id)
		}
	}
	for id, node := range existing {
		if _, ok := active[id]; ok || node.DeletionTimestamp != nil {
			continue
		}
		if err := b.deleteNode(ctx, node); err != nil {
			return err
		}
	}
	return nil
}
