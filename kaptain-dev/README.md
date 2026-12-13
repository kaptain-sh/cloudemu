# Run Kaptain with Cloudemu

Use an existing Kind cluster with Docker, kubectl and RKO installed. Run both
steps in the same shell. Check that your current kubectl context points to
the cluster named by `KIND_CLUSTER_NAME`.

## Start Cloudemu once

Run these commands from the cloudemu repository root.

```sh
export KIND_CLUSTER_NAME=kind
kubectl config current-context  # expect kind-kind
./kaptain-dev/dev.sh up
```

If the prebuilt image is unavailable, build and start it locally.

```sh
docker build -f kaptain-dev/Dockerfile -t kaptain-dev:local .
KAPTAIN_DEV_IMAGE=kaptain-dev:local ./kaptain-dev/dev.sh up
```

## Deploy Kaptain

In the [Kaptain repository](https://github.com/kaptain-sh/kaptain), open
`config/dev/kaptain-kind.yaml`. In the Deployment's `aws-profile` volume,
change `configMap.name` from `kaptain-aws-profile` to `kaptain-dev-aws-profile`.
Leave the ConfigMap definition unchanged. The current `hack/local-kind-dev.sh`
starts Moto, so run RKO directly from the Kaptain repository root.

```sh
kubectl apply -f config/crd/
rko --config .rko.yaml apply --repository kind.local \
  --kind-cluster "$KIND_CLUSTER_NAME" --jobs 1 -f config/dev/kaptain-kind.yaml
kubectl -n kaptain-system rollout status deployment/kaptain
```

Keep Cloudemu running and repeat `rko apply` after Kaptain changes.
Stop Kaptain before running `./kaptain-dev/dev.sh down` from the cloudemu
repository. This removes the mock AWS endpoint and profile.
