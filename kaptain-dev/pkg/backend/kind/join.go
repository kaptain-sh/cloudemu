// Copyright 2026 The Kaptain Authors.
// SPDX-License-Identifier: MIT

package kind

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
)

func discoveryHash(ca []byte) (string, error) {
	block, _ := pem.Decode(ca)
	if block == nil {
		return "", fmt.Errorf("missing Kind CA")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("sha256:%x", sha256.Sum256(cert.RawSubjectPublicKeyInfo)), nil
}

func (d *Backend) join(ctx context.Context, container, name string, node *corev1.Node) error {
	if err := waitForContainerd(ctx, container, name); err != nil {
		return err
	}
	if err := configureCapacity(ctx, container, node.Status.Capacity); err != nil {
		return err
	}
	ip, err := docker(ctx, "inspect", "--format", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", container)
	if err != nil {
		return err
	}
	token, err := docker(ctx, "exec", d.controlPlane, "kubeadm", "token", "create", "--ttl", tokenTTL.String())
	if err != nil {
		return err
	}
	config, err := d.joinConfig(name, ip, token, node)
	if err != nil {
		return err
	}
	// Pass the short-lived credential only over stdin, never in process arguments.
	out, err := execWithInput(ctx, container, bytes.NewReader(config), "kubeadm", "join", "--config", "/dev/stdin")
	if err != nil {
		return fmt.Errorf("join %s: %w: %s", name, err, strings.ReplaceAll(string(out), token, "[redacted]"))
	}
	return nil
}

func (d *Backend) joinConfig(name, ip, token string, node *corev1.Node) ([]byte, error) {
	var labels []string
	for key, value := range node.Labels {
		switch key {
		case corev1.LabelHostname, corev1.LabelOSStable, corev1.LabelArchStable:
			continue
		}
		labels = append(labels, key+"="+value)
	}
	sort.Strings(labels)
	return json.Marshal(map[string]any{
		"apiVersion": "kubeadm.k8s.io/v1beta4", "kind": "JoinConfiguration",
		"discovery": map[string]any{"bootstrapToken": map[string]any{
			"apiServerEndpoint": d.controlPlane + ":6443", "token": token, "caCertHashes": []string{d.caHash},
		}},
		"nodeRegistration": map[string]any{
			"name": name, "criSocket": "unix:///run/containerd/containerd.sock", "taints": node.Spec.Taints,
			"kubeletExtraArgs": []map[string]string{
				{"name": "node-ip", "value": ip},
				{"name": "provider-id", "value": node.Spec.ProviderID},
				{"name": "node-labels", "value": strings.Join(labels, ",")},
			},
		},
		"skipPhases": []string{"preflight"},
	})
}
