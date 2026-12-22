# Run Kaptain with Cloudemu

Start with a running Kind cluster and `KUBECONFIG` already set to its kubeconfig.
Use the same cluster settings in both repositories. You need Docker, kind,
kubectl, Rust and RKO.

Check `kubectl config current-context` before deploying. For the default cluster
`kind`, expect `kind-kind`. For a custom cluster, also set `KIND_CLUSTER_NAME`
to the cluster name shown by `kind get clusters` before running either script.
For both backends, `dev.sh up` and `dev.sh down` check the current context,
API server address and CA against the local Kind cluster before making changes.

## Start Cloudemu once

Start the development environment from the Cloudemu repository root.

```sh
./kaptain-dev/dev.sh up
```

The script starts Cloudemu, seeds AWS resources, deploys the IMDSv2 mock,
and creates the AWS profile that Kaptain mounts. Choose one node backend
per cluster. [Stop the environment](#stop-the-environment) before switching.

| Command | Backend | What runs |
| --- | --- | --- |
| `./kaptain-dev/dev.sh up` | KWOK (default) | Simulated Nodes and Pod status |
| `./kaptain-dev/dev.sh up --kind-workers` | [Kind](#real-kind-workers) | Real kubelets and Pods in Docker workers |

Both commands use the same bridge to read Cloudemu instances. A failed list
skips reconciliation, and pending instances retain existing nodes. The KWOK
backend runs in the cluster. The Kind backend runs on the Docker host.

## Deploy Kaptain

Run the deployment script from the [Kaptain repository](https://github.com/kaptain-sh/kaptain) root.

```sh
./hack/local-kind-dev.sh up
```

This installs the CRDs and uses RKO to build and deploy Kaptain into Kind.
After Kaptain code changes, **rerun only this second command**.

## Stop the environment

Remove test workloads first. The shutdown order depends on the node backend.

- **KWOK** — Run `./hack/local-kind-dev.sh down` in Kaptain, then
  `./kaptain-dev/dev.sh down` in Cloudemu.
- **Kind workers** — Stop the foreground worker controller with Ctrl-C.
  Keep Kaptain running and run `./kaptain-dev/dev.sh down` in Cloudemu.
  It deletes managed Nodes, waits for Kaptain to finish draining them, and
  removes their Docker containers. If a finalizer still blocks a Node after
  two minutes, resolve the blocker and retry. Then run
  `./hack/local-kind-dev.sh down` in Kaptain.

Both paths preserve the Kind cluster, shared KWOK installation, Kaptain CRDs
and standalone simulation workers.

## Optional configuration

### Real Kind workers

For tests that need running containers, use a dedicated, single-control-plane
Kind cluster on Linux with a trusted node image. The host needs Go 1.25+,
`flock`, and Docker with `image save --platform`. This mode starts privileged
worker containers on the host. Keep the foreground process running and deploy
Kaptain from a second terminal using the same cluster settings. Use an absolute
`KUBECONFIG` path. For custom cluster names, match Kaptain's `clusterName`
and the AWSNodeTemplate discovery tags to `KIND_CLUSTER_NAME`.

```sh
./kaptain-dev/dev.sh up --kind-workers
```

For each Kaptain EC2 launch, the host controller joins a worker with the
instance's provider ID, labels and taints. Set `KIND_MAX_WORKERS` to raise
the default limit of one. Use instance types matching the host architecture.

If the host controller stops during bootstrap, rerun the same `up` command.
A running worker gets two minutes from container startup to register. After
that, the controller retries unregistered workers for active, resolved instances.
A registered Node stays in place even if it reports `NotReady`.

Kubelet sees a private view of CPU topology and memory based on the AWS
adapter's capacity, including VM overhead. Kind still controls reservations,
disk and Pod limits. For CPU counts above the available host CPUs, the worker
uses cgroupfs with kubelet QoS cgroups disabled to avoid assigning virtual
CPU IDs to physical cpusets.

Docker limits each worker to 1536 MiB of memory and 128 MiB of additional
swap by default. Set `KIND_WORKER_MEMORY_MIB` and `KIND_WORKER_SWAP_MIB`
before starting the controller to tune these limits. Use lightweight workloads
for scheduling tests.

### Standalone capacity simulation

On a fresh Kind cluster, the host binary can join one tainted worker without
Cloudemu or Kaptain. The example below creates a worker that reports
100 CPUs and 800 GiB of memory.

`--simulate-cpus` and `--simulate-memory-gib` set the capacity kubelet reports
for scheduling. Use `--worker-memory-mib` and `--worker-swap-mib` to change
the Docker limits. Set `--worker-swap-mib=0` to disable swap.

```sh
cluster=${KIND_CLUSTER_NAME:-kind}
go run -C kaptain-dev -p 1 ./cmd/kind-worker --cluster "$cluster" --simulate-cpus 100 --simulate-memory-gib 800
node="$cluster-worker-sim-100cpu-800gi"
kubectl wait --for=condition=Ready "node/$node" --timeout=90s
kubectl get node "$node" -o custom-columns='CPU:.status.capacity.cpu,MEMORY:.status.capacity.memory'
docker rm -fv "$node"
kubectl delete node "$node"
```

### AWS region

The AWS profile directs API calls to Cloudemu. The SDK discovers the region
through the node-local IMDSv2 mock. Set `AWS_REGION` before starting Cloudemu
to override the default `us-east-1`. If you change the region while Kaptain
is running, restart Kaptain after Cloudemu is ready.

```sh
kubectl -n kaptain-system rollout restart deployment/kaptain
```

### Local Cloudemu image

If the prebuilt image is unavailable, run these commands from the Cloudemu
repository root in place of the first step.

```sh
docker build -f kaptain-dev/Dockerfile -t kaptain-dev:local .
KAPTAIN_DEV_IMAGE=kaptain-dev:local ./kaptain-dev/dev.sh up
```
