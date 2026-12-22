// Copyright 2026 The Kaptain Authors.
// SPDX-License-Identifier: MIT

// Package app joins real workers to a local Docker-backed Kind cluster.
package app

import (
	"context"
	"fmt"
	"os"
	"regexp"

	"github.com/spf13/cobra"
	"k8s.io/client-go/tools/clientcmd"

	lab "github.com/kaptain-sh/cloudemu/kaptain-dev/pkg"
	"github.com/kaptain-sh/cloudemu/kaptain-dev/pkg/backend/kind"
)

type options struct {
	cluster         string
	cpus, memoryGiB int64
	limits          kind.WorkerLimits
}

func NewCommand() *cobra.Command {
	o := &options{}
	cmd := &cobra.Command{
		Use: "kind-worker", Args: cobra.NoArgs, SilenceUsage: true, SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error { return o.run(cmd.Context()) },
	}
	flags := cmd.Flags()
	flags.StringVar(&o.cluster, "cluster", lab.DefaultCluster, "Kind cluster name")
	flags.Int64Var(&o.cpus, "simulate-cpus", 0, "CPU count for a standalone worker")
	flags.Int64Var(&o.memoryGiB, "simulate-memory-gib", 0, "Memory in GiB for a standalone worker")
	flags.Uint32Var(&o.limits.MemoryMiB, "worker-memory-mib", kind.DefaultWorkerMemoryMiB, "Docker memory limit per worker in MiB")
	flags.Uint32Var(&o.limits.SwapMiB, "worker-swap-mib", kind.DefaultWorkerSwapMiB, "Additional swap per worker in MiB (0 disables swap)")
	cmd.MarkFlagsRequiredTogether("simulate-cpus", "simulate-memory-gib")
	return cmd
}

func (o *options) run(ctx context.Context) error {
	if !regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`).MatchString(o.cluster) {
		return fmt.Errorf("invalid cluster name")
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
	backend, err := kind.New(ctx, o.cluster, ca, o.limits)
	if err != nil {
		return err
	}
	return backend.Standalone(ctx, o.cpus, o.memoryGiB)
}
