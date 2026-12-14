// Copyright 2026 The Kaptain Authors.
// SPDX-License-Identifier: MIT

package bridge

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	"k8s.io/klog/v2"

	lab "github.com/kaptain-sh/cloudemu/kaptain-dev/pkg"
)

const (
	initializingAnnotation = "kaptain.sh/dev-initializing"
	kwokAnnotation         = "kwok.x-k8s.io/node"
)

func (b *Bridge) owned(node *corev1.Node) bool {
	return b.provider.MatchesProviderID(node.Spec.ProviderID) &&
		node.Labels[lab.OwnerLabel] == b.cluster &&
		node.Annotations[kwokAnnotation] == "fake"
}

func (b *Bridge) ensureNode(ctx context.Context, desired, existing *corev1.Node) error {
	if existing == nil {
		spec := desired.DeepCopy()
		spec.Status = corev1.NodeStatus{}
		spec.Spec.Unschedulable = true
		if spec.Labels == nil {
			spec.Labels = map[string]string{}
		}
		// User-data must never override the lab's ownership markers.
		spec.Labels[lab.OwnerLabel] = b.cluster
		if spec.Annotations == nil {
			spec.Annotations = map[string]string{}
		}
		spec.Annotations[kwokAnnotation] = "fake"
		spec.Annotations[initializingAnnotation] = "true"
		var err error
		existing, err = b.kube.Nodes().Create(ctx, spec, metav1.CreateOptions{})
		if apierrors.IsAlreadyExists(err) {
			existing, err = b.kube.Nodes().Get(ctx, desired.Name, metav1.GetOptions{})
		}
		if err != nil {
			return err
		}
		klog.InfoS("Registered simulated Node", "node", existing.Name)
	}
	if !b.owned(existing) || existing.Spec.ProviderID != desired.Spec.ProviderID {
		return fmt.Errorf("refusing to modify unrelated Node %s", existing.Name)
	}
	if existing.DeletionTimestamp != nil {
		return nil
	}
	return b.updateStatus(ctx, existing, desired)
}

func (b *Bridge) updateStatus(ctx context.Context, existing, desired *corev1.Node) error {
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		node, err := b.kube.Nodes().Get(ctx, existing.Name, metav1.GetOptions{})
		if err != nil {
			return err
		}
		if !b.owned(node) || node.Spec.ProviderID != desired.Spec.ProviderID || node.UID != existing.UID {
			return fmt.Errorf("Node ownership changed")
		}
		if node.DeletionTimestamp != nil {
			return nil
		}
		changed := false
		for _, pair := range []struct {
			current *corev1.ResourceList
			desired corev1.ResourceList
		}{{&node.Status.Capacity, desired.Status.Capacity}, {&node.Status.Allocatable, desired.Status.Allocatable}} {
			if *pair.current == nil {
				*pair.current = corev1.ResourceList{}
			}
			for key, value := range pair.desired {
				if current := (*pair.current)[key]; current.Cmp(value) != 0 {
					(*pair.current)[key] = value
					changed = true
				}
			}
		}
		if node.Status.NodeInfo.Architecture == "" {
			node.Status.NodeInfo = desired.Status.NodeInfo
			changed = true
		}
		if !changed {
			return nil
		}
		_, err = b.kube.Nodes().UpdateStatus(ctx, node, metav1.UpdateOptions{})
		return err
	})
	if err != nil {
		return err
	}
	// KWOK must see its management annotation on Node creation. Keep the Node
	// cordoned until KWOK has initialized status and real capacity is populated.
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		node, err := b.kube.Nodes().Get(ctx, existing.Name, metav1.GetOptions{})
		if err != nil {
			return err
		}
		if !b.owned(node) || node.UID != existing.UID || node.Spec.ProviderID != desired.Spec.ProviderID {
			return fmt.Errorf("Node ownership changed")
		}
		if node.DeletionTimestamp != nil || node.Annotations[initializingAnnotation] != "true" {
			return nil
		}
		ready := false
		for _, condition := range node.Status.Conditions {
			if condition.Type == corev1.NodeReady && condition.Status == corev1.ConditionTrue {
				ready = true
			}
		}
		if !ready {
			return nil
		}
		node.Spec.Unschedulable = false
		delete(node.Annotations, initializingAnnotation)
		_, err = b.kube.Nodes().Update(ctx, node, metav1.UpdateOptions{})
		return err
	})
}

func (b *Bridge) deleteNode(ctx context.Context, node *corev1.Node) error {
	err := b.kube.Nodes().Delete(ctx, node.Name, metav1.DeleteOptions{
		Preconditions: &metav1.Preconditions{UID: &node.UID, ResourceVersion: &node.ResourceVersion},
	})
	if err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	klog.InfoS("Deleted simulated Node", "node", node.Name)
	return nil
}
