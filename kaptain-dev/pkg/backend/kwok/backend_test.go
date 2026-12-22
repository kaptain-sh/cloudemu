// Copyright 2026 The Kaptain Authors.
// SPDX-License-Identifier: MIT

package kwok

import (
	"context"
	"errors"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	lab "github.com/kaptain-sh/cloudemu/kaptain-dev/pkg"
	"github.com/kaptain-sh/cloudemu/kaptain-dev/pkg/bridge"
)

type providerStub struct {
	nodes map[string]*corev1.Node
	err   error
}

func (p *providerStub) ListNodes(context.Context) (map[string]*corev1.Node, error) {
	return p.nodes, p.err
}

func (*providerStub) MatchesProviderID(id string) bool {
	return strings.HasPrefix(id, "test:///")
}

func TestNodeRegistrationRecoveryAndDeletion(t *testing.T) {
	ctx := context.Background()
	const name, id = "worker", "test:///worker"
	provider := &providerStub{nodes: map[string]*corev1.Node{
		id: {
			ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{lab.OwnerLabel: "from-user-data"}},
			Spec:       corev1.NodeSpec{ProviderID: id},
			Status:     corev1.NodeStatus{Capacity: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2")}},
		},
	}}
	unrelated := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "other-worker",
			Labels:      map[string]string{lab.OwnerLabel: "kind"},
			Annotations: map[string]string{kwokAnnotation: "fake"},
		},
		Spec: corev1.NodeSpec{ProviderID: "other:///worker"},
	}
	kube := fake.NewSimpleClientset(unrelated)
	b := bridge.New(provider, New(kube.CoreV1(), "kind"))
	if err := b.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	node, err := kube.CoreV1().Nodes().Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if node.Spec.ProviderID != id || node.Labels[lab.OwnerLabel] != "kind" || node.Annotations[kwokAnnotation] != "fake" {
		t.Fatalf("registration: %+v", node)
	}
	if node.Status.Capacity.Cpu().Value() != 2 || !node.Spec.Unschedulable {
		t.Fatal("expected populated capacity and a cordoned Node before KWOK initialization")
	}
	node.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}
	if _, err := kube.CoreV1().Nodes().UpdateStatus(ctx, node, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := b.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	node, err = kube.CoreV1().Nodes().Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if node.Spec.Unschedulable || node.Annotations[initializingAnnotation] != "" {
		t.Fatal("Node was not opened for scheduling after KWOK initialization")
	}

	// Unavailable and pending instances must keep an existing Node.
	provider.nodes = nil
	provider.err = errors.New("incomplete snapshot")
	if err := b.Reconcile(ctx); err == nil {
		t.Fatal("expected listing failure")
	}
	provider.err = nil
	if err := b.Reconcile(ctx); err == nil {
		t.Fatal("missing snapshot must not trigger cleanup")
	}
	provider.nodes = map[string]*corev1.Node{id: nil}
	if err := bridge.New(provider, New(kube.CoreV1(), "kind")).Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := kube.CoreV1().Nodes().Get(ctx, name, metav1.GetOptions{}); err != nil {
		t.Fatal("lost existing Node after restart", err)
	}
	delete(provider.nodes, id)
	if err := b.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	nodes, err := kube.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes.Items) != 1 || nodes.Items[0].Name != "other-worker" {
		t.Fatalf("unexpected remaining Nodes: %+v", nodes.Items)
	}
}
