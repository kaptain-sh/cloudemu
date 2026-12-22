// Copyright 2026 The Kaptain Authors.
// SPDX-License-Identifier: MIT

// Package app joins real workers to a local Docker-backed Kind cluster.
package app

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"time"

	"github.com/spf13/cobra"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/klog/v2"

	lab "github.com/kaptain-sh/cloudemu/kaptain-dev/pkg"
	"github.com/kaptain-sh/cloudemu/kaptain-dev/pkg/backend/kind"
	"github.com/kaptain-sh/cloudemu/kaptain-dev/pkg/bridge"
	"github.com/kaptain-sh/cloudemu/kaptain-dev/pkg/provider/aws"
)

type options struct {
	cluster, region  string
	port, maxWorkers int
	cpus, memoryGiB  int64
	limits           kind.WorkerLimits
	cleanup          bool
}

func NewCommand() *cobra.Command {
	o := &options{}
	cmd := &cobra.Command{
		Use: "kind-worker", Args: cobra.NoArgs, SilenceUsage: true, SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error { return o.run(cmd.Context()) },
	}
	flags := cmd.Flags()
	flags.StringVar(&o.cluster, "cluster", lab.DefaultCluster, "Kind cluster name")
	flags.StringVar(&o.region, "region", aws.DefaultRegion, "Cloudemu AWS region")
	flags.IntVar(&o.port, "port", 0, "Loopback port forwarded to Cloudemu")
	flags.IntVar(&o.maxWorkers, "max-workers", 1, "Maximum number of Cloudemu workers")
	flags.Int64Var(&o.cpus, "simulate-cpus", 0, "CPU count for a standalone worker")
	flags.Int64Var(&o.memoryGiB, "simulate-memory-gib", 0, "Memory in GiB for a standalone worker")
	flags.Uint32Var(&o.limits.MemoryMiB, "worker-memory-mib", kind.DefaultWorkerMemoryMiB, "Docker memory limit per worker in MiB")
	flags.Uint32Var(&o.limits.SwapMiB, "worker-swap-mib", kind.DefaultWorkerSwapMiB, "Additional swap per worker in MiB (0 disables swap)")
	flags.BoolVar(&o.cleanup, "cleanup", false, "Remove Cloudemu workers owned by this cluster")
	cmd.MarkFlagsRequiredTogether("simulate-cpus", "simulate-memory-gib")
	cmd.MarkFlagsMutuallyExclusive("port", "simulate-cpus", "cleanup")
	return cmd
}

func (o *options) run(ctx context.Context) error {
	if !regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`).MatchString(o.cluster) || o.maxWorkers < 1 {
		return fmt.Errorf("invalid cluster name or worker limit")
	}
	kubeconfig := os.Getenv("KUBECONFIG")
	raw, err := clientcmd.LoadFromFile(kubeconfig)
	if err != nil {
		return err
	}
	name := "kind-" + o.cluster
	if raw.CurrentContext != name || raw.Contexts[name] == nil || raw.Contexts[name].Cluster != name || raw.Clusters[name] == nil {
		return fmt.Errorf("expected the Kind kubeconfig and context for %s", name)
	}
	ca := raw.Clusters[name].CertificateAuthorityData
	kube, err := lab.NewKubernetesClient(kubeconfig)
	if err != nil {
		return err
	}
	backend, err := kind.New(ctx, o.cluster, ca, o.limits, o.maxWorkers, kube.Nodes())
	if err != nil {
		return err
	}
	if o.cleanup {
		return backend.Cleanup(ctx)
	}
	if o.cpus != 0 || o.memoryGiB != 0 {
		return backend.Standalone(ctx, o.cpus, o.memoryGiB)
	}
	if o.port < 1 || o.port > 65535 {
		return fmt.Errorf("a Cloudemu port or standalone CPU and memory values are required")
	}
	cfg, err := aws.NewConfig(fmt.Sprintf("http://127.0.0.1:%d", o.port), o.region)
	if err != nil {
		return err
	}
	provider := aws.NewProvider(cfg, o.cluster, lab.DefaultClusterEndpoint, ca)
	klog.InfoS("Watching Cloudemu instances", "cluster", o.cluster, "maxWorkers", o.maxWorkers)
	return bridge.New(provider, backend).Run(ctx, 3*time.Second, 15*time.Second)
}
