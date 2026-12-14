// Copyright 2026 The Kaptain Authors.
// SPDX-License-Identifier: MIT

package eks

import (
	"testing"

	eksdriver "github.com/stackshy/cloudemu/v2/providers/aws/eks/driver"
)

func TestExternalClusterMetadata(t *testing.T) {
	t.Setenv(externalEndpointEnv, "")
	t.Setenv(externalCAEnv, "")
	cluster := &eksdriver.Cluster{Endpoint: "https://original", CertificateAuthority: "original-ca"}
	if got := toClusterJSON(cluster); got.Endpoint != cluster.Endpoint || got.CertificateAuthority.Data != cluster.CertificateAuthority {
		t.Fatal("default metadata changed")
	}
	t.Setenv(externalEndpointEnv, "https://kubernetes.default.svc")
	t.Setenv(externalCAEnv, "a2luZC1jYQ==")
	got := toClusterJSON(cluster)
	if got.Endpoint != "https://kubernetes.default.svc" || got.CertificateAuthority.Data != "a2luZC1jYQ==" || cluster.Endpoint != "https://original" {
		t.Fatal("external metadata was not applied without mutating provider state")
	}
}
