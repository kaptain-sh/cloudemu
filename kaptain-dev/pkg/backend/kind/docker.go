// Copyright 2026 The Kaptain Authors.
// SPDX-License-Identifier: MIT

package kind

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"
)

const providerLabel = "kaptain.sh/kind-worker-provider-id"

type worker struct {
	container  string
	name       string
	providerID string
	state      string
}

func docker(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "docker", args...)
	out, err := cmd.Output()
	if err != nil {
		if e, ok := err.(*exec.ExitError); ok && len(e.Stderr) != 0 {
			return "", fmt.Errorf("docker %s: %s", args[0], bytes.TrimSpace(e.Stderr))
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func execWithInput(ctx context.Context, container string, input io.Reader, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "docker", append([]string{"exec", "-i", container}, args...)...)
	cmd.Stdin = input
	return cmd.CombinedOutput()
}

func inspectControlPlane(ctx context.Context, cluster, control string) (string, string, error) {
	info, err := docker(ctx, "inspect", "--format",
		`{{.Image}} {{.HostConfig.NetworkMode}} {{index .Config.Labels "io.x-k8s.kind.cluster"}} {{index .Config.Labels "io.x-k8s.kind.role"}}`, control)
	if err != nil {
		return "", "", err
	}
	parts := strings.Fields(info)
	if len(parts) != 4 || parts[2] != cluster || parts[3] != "control-plane" {
		return "", "", fmt.Errorf("expected a Kind control plane named %s", control)
	}
	return parts[0], parts[1], nil
}

func (d *Backend) workers(ctx context.Context) ([]worker, error) {
	out, err := docker(ctx, "ps", "-a", "--no-trunc",
		"--filter", "label=io.x-k8s.kind.cluster="+d.cluster,
		"--filter", "label=io.x-k8s.kind.role=worker", "--filter", "label="+providerLabel,
		"--format", `{{.ID}} {{.Names}} {{.State}} {{.Label "`+providerLabel+`"}}`)
	if err != nil {
		return nil, err
	}
	var workers []worker
	for line := range strings.Lines(out) {
		fields := strings.Fields(line)
		if len(fields) != 4 || fields[1] != d.workerName(fields[3]) {
			return nil, fmt.Errorf("invalid Kind worker inventory")
		}
		workers = append(workers, worker{container: fields[0], name: fields[1], state: fields[2], providerID: fields[3]})
	}
	return workers, nil
}

func removeWorker(ctx context.Context, container string) error {
	_, err := docker(ctx, "rm", "-fv", container)
	return err
}

func (w worker) joinExpired(ctx context.Context) (bool, error) {
	start, err := docker(ctx, "inspect", "--format", "{{.State.StartedAt}}", w.container)
	if err != nil {
		return false, err
	}
	at, err := time.Parse(time.RFC3339Nano, start)
	if err != nil {
		return false, fmt.Errorf("invalid start time for %s: %w", w.name, err)
	}
	return time.Since(at) >= joinTimeout, nil
}

// WorkerLimits bounds the Docker container independently of the capacity advertised by kubelet.
type WorkerLimits struct {
	MemoryMiB uint32
	SwapMiB   uint32
}

func (l WorkerLimits) dockerArgs() []string {
	// Docker's memory-swap value includes both RAM and swap.
	totalMiB := uint64(l.MemoryMiB) + uint64(l.SwapMiB)
	return []string{
		fmt.Sprintf("--memory=%dm", l.MemoryMiB),
		fmt.Sprintf("--memory-swap=%dm", totalMiB),
	}
}

func (d *Backend) startWorker(ctx context.Context, name, owner string) (string, error) {
	// Docker can inject proxy variables even when the host process has none.
	noProxy := "localhost,127.0.0.1,::1,.svc,.cluster.local," + d.controlPlane + "," + name
	args := []string{
		"run", "-dt", "--name", name, "--hostname", name,
		"--label", "io.x-k8s.kind.cluster=" + d.cluster,
		"--label", "io.x-k8s.kind.role=worker",
		"--label", owner,

		"--network", d.network,
		"--env", "NO_PROXY=" + noProxy,
		"--env", "no_proxy=" + noProxy,

		// systemd runs as PID 1 and manages the worker's own cgroups.
		"--privileged", "--init=false", "--cgroupns=private",
		"--tmpfs", "/tmp", "--tmpfs", "/run",
		"-v", "/var", "-v", "/lib/modules:/lib/modules:ro",
	}
	args = append(args, d.limits.dockerArgs()...)
	return docker(ctx, append(args, d.image)...)
}

func waitForContainerd(ctx context.Context, container, name string) error {
	// systemd takes over PID 1 during boot and can kill an early docker exec.
	for {
		if _, err := docker(ctx, "exec", container, "systemctl", "is-active", "--quiet", "containerd"); err == nil {
			return nil
		}
		if running, err := docker(ctx, "inspect", "--format", "{{.State.Running}}", container); err != nil || running != "true" {
			logs, _ := exec.CommandContext(ctx, "docker", "logs", "--tail", "30", container).CombinedOutput()
			if bytes.Contains(logs, []byte("inotify object: Too many open files")) {
				return fmt.Errorf("%s: host inotify instances exhausted, check fs.inotify.max_user_instances", name)
			}
			return fmt.Errorf("%s stopped during boot", name)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for containerd on %s: %w", name, ctx.Err())
		case <-time.After(time.Second):
		}
	}
}
