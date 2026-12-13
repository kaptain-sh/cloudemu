// Copyright 2026 The Kaptain Authors.
// SPDX-License-Identifier: MIT

package aws

import (
	"encoding/base64"
	"testing"
)

func TestMultipartNodeConfigMerge(t *testing.T) {
	payload := `MIME-Version: 1.0
Content-Type: multipart/mixed; boundary=NODE

--NODE
Content-Type: text/x-shellscript

#!/bin/bash
exit 1
--NODE
Content-Type: application/node.eks.aws

apiVersion: node.eks.aws/v1alpha1
kind: NodeConfig
spec:
  cluster:
    name: kind
    apiServerEndpoint: https://kubernetes.default.svc
    certificateAuthority: Y2E=
    cidr: 10.96.0.0/12
  kubelet:
    config:
      kubeReserved: {cpu: 80m, memory: 512Mi}
    flags: ["--node-labels=team=a", "--max-pods=20"]
--NODE
Content-Type: application/node.eks.aws

apiVersion: node.eks.aws/v1alpha1
kind: NodeConfig
spec:
  kubelet:
    config:
      kubeReserved: {memory: 256Mi}
    flags: ["--node-labels=env=dev", "--max-pods=30", "--register-with-taints=workload=batch:NoSchedule"]
--NODE--
`
	cfg, err := parseNodeConfig(base64.StdEncoding.EncodeToString([]byte(payload)), "kind", "https://kubernetes.default.svc", []byte("ca"))
	if err != nil {
		t.Fatal(err)
	}
	settings, err := cfg.Settings()
	if err != nil {
		t.Fatal(err)
	}
	if settings.Labels["team"] != "a" ||
		settings.Labels["env"] != "dev" ||
		*settings.MaxPods != 30 ||
		settings.KubeReserved["cpu"] != "80m" ||
		settings.KubeReserved["memory"] != "256Mi" ||
		len(settings.RegisterWithTaints) != 1 {
		t.Fatalf("merged settings: %+v", settings)
	}
	if _,
		err := parseNodeConfig(base64.StdEncoding.EncodeToString([]byte(payload)),
		"another-cluster",
		"https://kubernetes.default.svc",
		[]byte("ca")); err == nil {
		t.Fatal("accepted bootstrap for another cluster")
	}
}
