// Copyright 2026 The Kaptain Authors.
// SPDX-License-Identifier: MIT

// Package bridge reconciles Cloudemu instances with a node backend.
package bridge

import (
	"context"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/klog/v2"
)

type Provider interface {
	// Pending or unresolved instances retain their ID with a nil Node.
	ListNodes(context.Context) (map[string]*corev1.Node, error)
	MatchesProviderID(string) bool
}

// Backend owns the lifecycle of its local resources for one cluster.
type Backend interface {
	Sync(context.Context, Snapshot) error
}

type Bridge struct {
	provider Provider
	backend  Backend
}

func New(provider Provider, backend Backend) *Bridge {
	return &Bridge{provider: provider, backend: backend}
}

func (b *Bridge) Run(ctx context.Context, interval, retryInterval time.Duration) error {
	for {
		delay := interval
		if err := b.Reconcile(ctx); err != nil && ctx.Err() == nil {
			klog.ErrorS(err, "Node reconciliation failed")
			delay = retryInterval
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(delay):
		}
	}
}

func (b *Bridge) Reconcile(ctx context.Context) error {
	active, err := b.provider.ListNodes(ctx)
	if err != nil {
		return err
	}
	snapshot, err := newSnapshot(b.provider, active)
	if err != nil {
		return err
	}
	return b.backend.Sync(ctx, snapshot)
}
