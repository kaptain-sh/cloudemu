// Copyright 2026 The Kaptain Authors.
// SPDX-License-Identifier: MIT

package bridge

import (
	"fmt"
	"iter"

	corev1 "k8s.io/api/core/v1"
)

// Snapshot retains the entire provider listing, including pending instances.
type Snapshot struct {
	nodes    map[string]*corev1.Node
	provider Provider
}

func newSnapshot(provider Provider, nodes map[string]*corev1.Node) (Snapshot, error) {
	// Validate the complete listing before allowing either backend to delete anything.
	if nodes == nil {
		return Snapshot{}, fmt.Errorf("missing provider snapshot")
	}
	for id, node := range nodes {
		if !provider.MatchesProviderID(id) || (node != nil && node.Spec.ProviderID != id) {
			return Snapshot{}, fmt.Errorf("inconsistent provider ID %q in snapshot", id)
		}
	}
	return Snapshot{nodes: nodes, provider: provider}, nil
}

// Desired yields only instances ready for registration.
func (s Snapshot) Desired() iter.Seq2[string, *corev1.Node] {
	return func(yield func(string, *corev1.Node) bool) {
		for id, node := range s.nodes {
			if node != nil && !yield(id, node) {
				return
			}
		}
	}
}

func (s Snapshot) Ready(id string) bool {
	return s.nodes[id] != nil
}

// Terminated excludes both pending instances and IDs owned by another provider.
func (s Snapshot) Terminated(id string) bool {
	_, active := s.nodes[id]
	return !active && s.provider.MatchesProviderID(id)
}
