// Copyright 2026 The Kaptain Authors.
// SPDX-License-Identifier: MIT

// Package lab shares Kubernetes access and defaults across the development commands.
package lab

import (
	"time"

	coreclient "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

const (
	OwnerLabel             = "kaptain.sh/dev-cluster"
	DefaultCluster         = "kind"
	DefaultClusterEndpoint = "https://kubernetes.default.svc"
	ServiceAccountCA       = "/var/run/secrets/kubernetes.io/serviceaccount/ca.crt"
	FixturesConfigMap      = "kaptain-dev-fixtures"
	Namespace              = "kaptain-system"
)

func NewKubernetesClient(kubeconfig string) (coreclient.CoreV1Interface, error) {
	var cfg *rest.Config
	var err error
	if kubeconfig == "" {
		cfg, err = rest.InClusterConfig()
	} else {
		cfg, err = clientcmd.BuildConfigFromFlags("", kubeconfig)
	}
	if err != nil {
		return nil, err
	}
	cfg.Timeout = 30 * time.Second
	return coreclient.NewForConfig(cfg)
}
