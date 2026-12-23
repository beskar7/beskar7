# Development Setup

> **Audience:** Developers

This page covers building Beskar7 from source and deploying it into a development cluster. For installing a released version, see [Installation](installation.md).

## Prerequisites

- Go 1.27 (matches `go.mod` and the CI toolchain in `.github/workflows/ci.yml`)
- Docker with `buildx` configured (`make docker-build` builds for `linux/amd64` only):
  ```bash
  docker buildx create --use
  ```
- Access to a container registry your cluster can pull from (ghcr.io, Docker Hub, a local registry, etc.)
- A running Kubernetes cluster with `kubectl` configured (kind, minikube, or remote)
- controller-gen (installed by `make install-controller-gen`) and `kustomize` on your `PATH`: the Makefile does not install kustomize, and `make install` and `make deploy` call it (`KUSTOMIZE ?= kustomize`)

## Clone and install tools

```bash
git clone https://github.com/beskar7/beskar7.git
cd beskar7
make install-controller-gen
```

`make install-golangci-lint` installs the lint binary at the version CI uses. Install kustomize yourself.

## Build and push the manager image

```bash
make docker-build docker-push IMG=my-registry/my-repo:dev
```

The default `IMG` value in the Makefile is `ghcr.io/beskar7/manager:v0.17.0`. Override it to push to your own registry.

## Regenerate CRDs and RBAC

Run this after any change to `api/v1beta2/` or any `+kubebuilder:` marker:

```bash
make manifests
```

This regenerates `config/crd/bases/*.yaml`, `config/rbac/role.yaml`, and `api/v1beta2/zz_generated.deepcopy.go`. Also run `make sync-chart-crds` to keep `charts/beskar7/crds/` in sync.

## Run tests

```bash
make test
```

`make test` runs `go test ./...` with a coverage profile and without `-race`; CI adds `-race`. The integration tests need `-tags integration` and run on envtest (a local etcd and kube-apiserver), not on a cluster. See [CI/CD and Testing](ci-cd-and-testing.md) for the envtest setup and the full suite.

## Install CRDs into the cluster

```bash
make install
```

This runs `make manifests` first, then applies the CRDs through `kustomize build config/crd`.

## Deploy the controller

```bash
make deploy IMG=my-registry/my-repo:dev
```

This runs `make manifests` first, sets the image in `config/manager/kustomization.yaml` with `kustomize edit set image` (so the working tree changes), and applies the full kustomize overlay including RBAC, the deployment, and the webhook configuration. Ensure cert-manager is installed first (see [Installation](installation.md#prerequisites)).

To exercise the clusterctl install path against the current tree, publish it as a clusterctl local repository and let `clusterctl init` install it:

```bash
make clusterctl-override VERSION=v0.17.99-dev       # writes ~/.cluster-api/overrides/infrastructure-beskar7/v0.17.99-dev/
clusterctl init --infrastructure beskar7:v0.17.99-dev # needs the provider in ~/.cluster-api/clusterctl.yaml, see Installation
```

`VERSION` must be a semantic version that no release uses, in a major.minor series listed in `metadata.yaml`. It names
the repository directory and the image tag in the components, so point clusterctl at the image you built with an
`images:` entry for `infrastructure-beskar7` in its config. Never use a released version: clusterctl reads the override
before GitHub, so it would replace that release in every later `clusterctl init`, `generate cluster` and `upgrade` on
the machine.

## Verify

```bash
kubectl get pods -n capb7-system
```

## See also

- [CI/CD and Testing](ci-cd-and-testing.md) — unit/integration/lint pipeline and release workflow.
- [Architecture](architecture.md) — controller design and reconcile flow.
