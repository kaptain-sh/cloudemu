// Copyright 2026 The Kaptain Authors.
// SPDX-License-Identifier: MIT

// Package kind manages real kubelets in local Kind worker containers.
package kind

import (
	"context"
	"fmt"
	"path"
	"runtime"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	coreclient "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/klog/v2"

	"github.com/kaptain-sh/cloudemu/kaptain-dev/pkg/bridge"
)

type Backend struct {
	cluster      string
	controlPlane string
	image        string
	network      string
	caHash       string
	limits       WorkerLimits
	maxWorkers   int
	nodes        coreclient.NodeInterface
}

func New(ctx context.Context, cluster string, ca []byte, limits WorkerLimits, maxWorkers int, nodes coreclient.NodeInterface) (*Backend, error) {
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
		maxWorkers:   maxWorkers,
		nodes:        nodes,
	}, nil
}

func (d *Backend) workerName(id string) string {
	return d.cluster + "-worker-" + path.Base(id)
}

func (d *Backend) Sync(ctx context.Context, snapshot bridge.Snapshot) error {
	workers, err := d.workers(ctx)
	if err != nil {
		return err
	}
	existing := map[string]bool{}
	for _, w := range workers {
		id := w.providerID
		remove := snapshot.Terminated(id)
		if snapshot.Ready(id) {
			remove, err = d.needsRetry(ctx, w)
			if err != nil {
				return err
			}
		}
		if remove {
			if err := removeWorker(ctx, w.container); err != nil {
				return err
			}
			klog.InfoS("Removed Kind worker", "providerID", id)
			continue
		}
		existing[id] = true
	}
	if len(existing) >= d.maxWorkers {
		return nil
	}
	for id, node := range snapshot.Desired() {
		if existing[id] || node.Labels["kaptain.sh/nodepool"] == "" {
			continue
		}
		// Refresh the provider snapshot after each join before starting another.
		return d.create(ctx, node, providerLabel+"="+id)
	}
	return nil
}

// A controller restart can leave Docker running before kubeadm ever joins.
// Allow bootstrap to finish. A registered but NotReady node is still joined.
func (d *Backend) needsRetry(ctx context.Context, w worker) (bool, error) {
	switch w.state {
	case "exited", "created", "dead":
		return true, nil
	case "running":
		node, err := d.registeredNode(ctx, w)
		if err != nil || node != nil {
			return false, err
		}
		return w.joinExpired(ctx)
	default:
		return false, nil
	}
}

func (d *Backend) registeredNode(ctx context.Context, w worker) (*corev1.Node, error) {
	node, err := d.nodes.Get(ctx, w.name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if node.Spec.ProviderID != w.providerID {
		return nil, fmt.Errorf("unexpected provider ID for Node %s", w.name)
	}
	return node, nil
}

// Cleanup removes only workers from this cluster's Docker inventory. Kaptain
// retains control of its Node finalizer and the associated NodeInstance.
func (d *Backend) Cleanup(ctx context.Context) error {
	workers, err := d.workers(ctx)
	if err != nil {
		return err
	}
	for _, w := range workers {
		node, err := d.registeredNode(ctx, w)
		if err != nil {
			return err
		}
		if node != nil {
			if err := d.deleteNode(ctx, node); err != nil {
				return err
			}
		}
		if err := removeWorker(ctx, w.container); err != nil {
			return err
		}
	}
	return nil
}

// Keep the kubelet and Cloudemu available while Kaptain drains the Node.
func (d *Backend) deleteNode(ctx context.Context, node *corev1.Node) error {
	opts := metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &node.UID}}
	if err := d.nodes.Delete(ctx, node.Name, opts); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return err
	}
	if len(node.Finalizers) == 0 {
		return nil
	}
	err := wait.PollUntilContextTimeout(ctx, time.Second, 2*time.Minute, true, func(ctx context.Context) (bool, error) {
		current, err := d.nodes.Get(ctx, node.Name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return true, nil
		}
		return err == nil && current.UID != node.UID, err
	})
	if err != nil {
		return fmt.Errorf("waiting for Node %s finalizers (keep Kaptain running): %w", node.Name, err)
	}
	return nil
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
