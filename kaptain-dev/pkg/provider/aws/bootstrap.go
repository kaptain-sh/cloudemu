// Copyright 2026 The Kaptain Authors.
// SPDX-License-Identifier: MIT

package aws

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/mail"
	"net/netip"
	"strings"

	"sigs.k8s.io/yaml"
)

type Cluster struct {
	Name     string `json:"name"`
	Endpoint string `json:"apiServerEndpoint"`
	CA       string `json:"certificateAuthority"`
	CIDR     string `json:"cidr"`
}

type Config struct {
	Cluster Cluster `json:"cluster"`
	Kubelet struct {
		Config            json.RawMessage `json:"config"`
		Flags             []string        `json:"flags"`
		MaxPodsExpression string          `json:"maxPodsExpression"`
	} `json:"kubelet"`
	FeatureGates map[string]bool `json:"featureGates"`
}

func parseNodeConfig(encoded, cluster, endpoint string, ca []byte) (*Config, error) {
	payload, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(payload) == 0 {
		return nil, fmt.Errorf("missing or invalid base64 EC2 user-data")
	}
	parts, err := nodeConfigs(payload)
	if err != nil {
		return nil, err
	}
	merged := map[string]any{}
	for _, part := range parts {
		var doc struct {
			APIVersion string         `json:"apiVersion"`
			Kind       string         `json:"kind"`
			Spec       map[string]any `json:"spec"`
		}
		if err := yaml.Unmarshal(part, &doc); err != nil {
			return nil, fmt.Errorf("parse NodeConfig: %w", err)
		}
		if doc.APIVersion != "node.eks.aws/v1alpha1" || doc.Kind != "NodeConfig" || doc.Spec == nil {
			return nil, fmt.Errorf("user-data must contain node.eks.aws/v1alpha1 NodeConfig")
		}
		merge(merged, doc.Spec, "")
	}
	data, err := json.Marshal(merged)
	if err != nil {
		return nil, err
	}
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, err
	}
	decoded, err := base64.StdEncoding.DecodeString(cfg.Cluster.CA)
	if err != nil || len(decoded) == 0 || !bytes.Equal(bytes.TrimSpace(decoded), bytes.TrimSpace(ca)) {
		return nil, fmt.Errorf("NodeConfig CA differs from the target cluster")
	}
	if cfg.Cluster.Name != cluster || strings.TrimRight(cfg.Cluster.Endpoint, "/") != strings.TrimRight(endpoint, "/") {
		return nil, fmt.Errorf("NodeConfig targets a different cluster or API endpoint")
	}
	if _, err := netip.ParsePrefix(cfg.Cluster.CIDR); err != nil {
		return nil, fmt.Errorf("invalid NodeConfig service CIDR: %w", err)
	}
	if cfg.Kubelet.MaxPodsExpression != "" {
		return nil, fmt.Errorf("maxPodsExpression is not simulated")
	}
	for gate, enabled := range cfg.FeatureGates {
		if enabled && gate != "InstanceIdNodeName" {
			return nil, fmt.Errorf("nodeadm feature gate %s is not simulated", gate)
		}
	}
	return &cfg, nil
}

func nodeConfigs(payload []byte) ([][]byte, error) {
	trimmed := bytes.TrimSpace(payload)
	if !bytes.HasPrefix(bytes.ToLower(trimmed), []byte("mime-version:")) && !bytes.HasPrefix(bytes.ToLower(trimmed), []byte("content-type:")) {
		return [][]byte{payload}, nil
	}
	msg, err := mail.ReadMessage(bytes.NewReader(trimmed))
	if err != nil {
		return nil, err
	}
	kind, params, err := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(kind, "multipart/") || params["boundary"] == "" {
		return nil, fmt.Errorf("invalid multipart user-data")
	}
	reader := multipart.NewReader(msg.Body, params["boundary"])
	var parts [][]byte
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		kind, _, _ := mime.ParseMediaType(part.Header.Get("Content-Type"))
		if kind != "application/node.eks.aws" {
			_ = part.Close()
			continue
		}
		data, err := io.ReadAll(io.LimitReader(part, 1<<20))
		_ = part.Close()
		if err != nil {
			return nil, err
		}
		parts = append(parts, data)
	}
	if len(parts) == 0 {
		return nil, fmt.Errorf("no application/node.eks.aws part in user-data")
	}
	return parts, nil
}

// nodeadm appends kubelet flags; maps merge recursively and later scalars win.
func merge(dst, src map[string]any, path string) {
	for key, value := range src {
		next := path + "/" + key
		if old, ok := dst[key].(map[string]any); ok {
			if object, ok := value.(map[string]any); ok {
				merge(old, object, next)
				continue
			}
		}
		if next == "/kubelet/flags" {
			if flags, ok := value.([]any); ok {
				old, _ := dst[key].([]any)
				dst[key] = append(old, flags...)
				continue
			}
		}
		// Copy maps through merge so flags also append when kubelet is first seen.
		if object, ok := value.(map[string]any); ok {
			out := map[string]any{}
			merge(out, object, next)
			dst[key] = out
		} else {
			dst[key] = value
		}
	}
}
