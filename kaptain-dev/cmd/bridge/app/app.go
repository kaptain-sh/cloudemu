// Copyright 2026 The Kaptain Authors.
// SPDX-License-Identifier: MIT

package app

import (
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"
	"k8s.io/klog/v2"

	lab "github.com/kaptain-sh/cloudemu/kaptain-dev/pkg"
	"github.com/kaptain-sh/cloudemu/kaptain-dev/pkg/backend/kwok"
	"github.com/kaptain-sh/cloudemu/kaptain-dev/pkg/bridge"
	awsprovider "github.com/kaptain-sh/cloudemu/kaptain-dev/pkg/provider/aws"
)

type Options struct {
	Endpoint        string
	Region          string
	Cluster         string
	ClusterEndpoint string
	ClusterCA       string
	Kubeconfig      string
	Interval        time.Duration
}

func NewCommand() *cobra.Command {
	o := &Options{}
	cmd := &cobra.Command{Use: "bridge", SilenceUsage: true, SilenceErrors: true}
	flags := cmd.Flags()
	flags.StringVar(&o.Endpoint, "endpoint", awsprovider.DefaultEndpoint, "Cloudemu AWS endpoint")
	flags.StringVar(&o.Region, "region", awsprovider.DefaultRegion, "AWS region")
	flags.StringVar(&o.Cluster, "cluster", lab.DefaultCluster, "Cluster name in NodeConfig")
	flags.StringVar(&o.ClusterEndpoint, "cluster-endpoint", lab.DefaultClusterEndpoint, "Expected NodeConfig API endpoint")
	flags.StringVar(&o.ClusterCA, "cluster-ca", lab.ServiceAccountCA, "Expected cluster CA PEM file")
	flags.StringVar(&o.Kubeconfig, "kubeconfig", "", "Kubeconfig; empty uses the service account")
	flags.DurationVar(&o.Interval, "interval", 2*time.Second, "Reconciliation interval")
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		if o.Interval <= 0 || o.Cluster == "" {
			return fmt.Errorf("cluster and a positive interval are required")
		}
		config, err := awsprovider.NewConfig(o.Endpoint, o.Region)
		if err != nil {
			return err
		}
		kube, err := lab.NewKubernetesClient(o.Kubeconfig)
		if err != nil {
			return err
		}
		ca, err := os.ReadFile(o.ClusterCA)
		if err != nil {
			return err
		}
		provider := awsprovider.NewProvider(config, o.Cluster, o.ClusterEndpoint, ca)
		b := bridge.New(provider, kwok.New(kube, o.Cluster))
		klog.InfoS("Starting EC2 to Node bridge", "cluster", o.Cluster, "endpoint", o.Endpoint)
		return b.Run(cmd.Context(), o.Interval, o.Interval)
	}
	return cmd
}
