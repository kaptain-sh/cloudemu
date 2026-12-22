// Copyright 2026 The Kaptain Authors.
// SPDX-License-Identifier: MIT

package kind

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestRecoveryProtectsRegisteredNodes(t *testing.T) {
	w := worker{name: "kind-worker-i-123", providerID: "aws:///us-east-1a/i-123", state: "running"}
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: w.name},
		Spec:       corev1.NodeSpec{ProviderID: w.providerID},
		Status:     corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionFalse}}},
	}
	d := Backend{nodes: fake.NewSimpleClientset(node).CoreV1().Nodes()}
	if retry, err := d.needsRetry(t.Context(), w); err != nil || retry {
		t.Fatalf("registered NotReady node should be retained: retry=%v err=%v", retry, err)
	}
	w.providerID = "aws:///us-east-1a/i-456"
	if retry, err := d.needsRetry(t.Context(), w); err == nil || retry {
		t.Fatal("expected recovery to stop on a provider ID mismatch")
	}
}
