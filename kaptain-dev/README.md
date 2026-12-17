# Run Kaptain with Cloudemu

Start with a running Kind cluster and `KUBECONFIG` already set to its kubeconfig.
Use the same shell for both steps. You need Docker, kind, kubectl, Rust and RKO.

Check `kubectl config current-context` before deploying. For the default cluster
`kind`, expect `kind-kind`. For a custom cluster, also set `KIND_CLUSTER_NAME`
to the cluster name shown by `kind get clusters` before running either script.

## Start Cloudemu once

Start the development environment from the Cloudemu repository root.

```sh
./kaptain-dev/dev.sh up
```

The script sets up KWOK, starts Cloudemu, seeds AWS resources, deploys the
bridge and IMDSv2 mock, and creates the AWS profile that Kaptain mounts.

## Deploy Kaptain

Run the deployment script from the [Kaptain repository](https://github.com/kaptain-sh/kaptain) root.

```sh
./hack/local-kind-dev.sh up
```

This installs the CRDs and uses RKO to build and deploy Kaptain into Kind.
After Kaptain code changes, **rerun only this second command**.

## Stop the environment

Run `./hack/local-kind-dev.sh down` in Kaptain first, then
`./kaptain-dev/dev.sh down` in Cloudemu. The Kind cluster, KWOK and Kaptain
CRDs remain installed.

## Optional configuration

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
