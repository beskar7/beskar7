# Concepts

> **Audience:** Operators · Developers

Beskar7 is a Cluster API (CAPI) infrastructure provider for bare-metal machines. It manages the lifecycle of physical servers through six CRD kinds. This page explains what each kind represents and how they work together.

## PhysicalHost

`PhysicalHost` is the inventory record for a single bare-metal server. It carries the Redfish BMC connection details (`redfishConnection.address` + `redfishConnection.credentialsSecretRef`), the observed power state, any hardware requirements the server must satisfy, and the inspection report collected by the `beskar7-inspector` image after a PXE boot. A host moves through `Available`, `InUse`, `Inspecting`, `Deploying` and `Ready` while a `Beskar7Machine` holds it, and cycles back to `Available` on release (through `Cleaning` when `spec.cleaning.mode` is `Metadata`, or `Onboarding` while an operator-requested onboarding run inspects it before any claim). `Error` marks a failure. See [State Management](state-management.md). The `ConsumerRef` field is the claim lock — only the `Beskar7MachineReconciler` writes it.

## Beskar7Machine

`Beskar7Machine` is the CAPI infrastructure-machine resource. One `Beskar7Machine` maps to one Kubernetes node. It finds a compatible `PhysicalHost`, claims it, triggers the inspection boot via Redfish + iPXE, validates the returned hardware report against `spec.hardwareRequirements`, and — once validation passes — writes a digest-pinned whole-disk image to the target disk and injects a per-host cloud-config into the image's `COS_OEM` partition (or, with `targetImageLayout: Generic`, into a cloud-init NoCloud config drive at the end of the disk) before rebooting into it. The provisioning workflow is driven by `spec.inspectionImageURL`, `spec.targetImageURL`, and `spec.targetImageDigest` (or `spec.targetImageDigestURL`, a checksum file the controller reads once, before it claims a host). `Beskar7Machine` gets its bootstrap data (a Kairos `#cloud-config` carrying the cluster-join directives) from the CAPI `Machine` object's `spec.bootstrap.dataSecretName`; the manager serves that data over HTTPS at `GET /api/v1/bootstrap/{namespace}/{hostName}`, which the inspector — not the target OS — fetches and embeds into the image.

## Beskar7MachineTemplate

`Beskar7MachineTemplate` is consumed by `KubeadmControlPlane` and `MachineDeployment` objects to mint `Beskar7Machine` resources. It carries the same spec fields as `Beskar7Machine`. Templates survive `clusterctl move` through the owner reference to the `Cluster` that CAPI sets on every template a `KubeadmControlPlane` or `MachineSet` references; all six beskar7 CRDs carry the `clusterctl.cluster.x-k8s.io` label that makes `clusterctl move` discover them in the first place (see [Installation](installation.md#clusterctl-move)).

## Beskar7Cluster

`Beskar7Cluster` is the CAPI infrastructure-cluster resource. It tracks the control-plane endpoint (`spec.controlPlaneEndpoint`) and reports failure domains derived from the `topology.kubernetes.io/zone` label on the `PhysicalHost` objects in its namespace. The `Beskar7ClusterReconciler` does not provision machines; it sets `status.initialization.provisioned` once a control-plane endpoint is in effect, which is the cluster-level infrastructure signal CAPI's core controller reads.

## Beskar7ClusterTemplate

`Beskar7ClusterTemplate` exists so Beskar7 can be used from a Cluster API [`ClusterClass`](https://cluster-api.sigs.k8s.io/tasks/experimental-features/cluster-class/): the class points at one, and CAPI's topology controller creates a `Beskar7Cluster` per `Cluster` from it. Like `Beskar7MachineTemplate` it has no controller — templates are inert. Its `spec.template.spec` is normally empty, because the only field a `Beskar7Cluster` carries is the control-plane endpoint, which Beskar7 does not discover — each cluster supplies its own via a `ClusterClass` variable patch or directly on `Cluster.spec.controlPlaneEndpoint`. See [Beskar7ClusterTemplate](beskar7clustertemplate.md).

## PhysicalHostPool

`PhysicalHostPool` is optional and off by default. It lets machines in other namespaces claim hosts from a shared inventory; the manager serves it only with `--enable-host-pools`. See [PhysicalHostPool](physicalhostpool.md).

## How a node gets provisioned

1. A `Beskar7Machine` is created (by a `MachineDeployment` or directly).
2. The reconciler finds an `Available` `PhysicalHost` and claims it (sets `ConsumerRef`). The claim considers only hosts in the machine's namespace (or in the `poolRef` pool), that match `hostSelector` and the `Machine`'s failure domain; it filters on `hardwareRequirements` only with `hardwareRequirements.matchAt: Claim`.
3. It mints a per-host bearer token and sets a one-time PXE boot flag via Redfish, then powers on the host.
4. The host PXE-boots the inspection image (`beskar7-inspector`), which posts hardware details to `POST /api/v1/inspection/{namespace}/{hostName}` on the manager.
5. The controller validates the report against requirements. On failure it fails the `Beskar7Machine` terminally with reason `HardwareRequirementsNotMet`. A host in the machine's own namespace stays claimed until the machine is deleted; a host claimed through a pool is released, forced off and wiped.
6. On success the inspector fetches the machine's bootstrap data from `GET /api/v1/bootstrap/{namespace}/{hostName}`, streams the digest-verified whole-disk image to the target disk, injects the bootstrap data into the image's `COS_OEM` partition (or the `Generic` layout's config drive), and reboots the host into the provisioned OS via host firmware (no `kexec`). Once the inspector confirms the write with `POST /api/v1/provisioned/{namespace}/{hostName}`, the `Beskar7Machine` sets `Status.Ready = true` and the node joins the cluster.

## Where to go next

**Operators**

- [Installation guide](installation.md) — prerequisites, Helm install, manifest install, verification.
- [iPXE Setup](ipxe-setup.md) — DHCP and HTTP boot server configuration.
- [State Management](state-management.md) — PhysicalHost lifecycle and recovery.

**Developers**

- [Development setup](development-setup.md) — clone, build, test.
- [Architecture](architecture.md) — controller flow, callback endpoint, Redfish integration.
- [API Reference](api-reference.md) — every CRD field.

## Related projects

Beskar7 was inspired by and learns from:

- [Tinkerbell](https://tinkerbell.org/): network boot provisioning.
- [Metal3](https://metal3.io/): Kubernetes bare-metal.
- [Cluster API](https://cluster-api.sigs.k8s.io/): Kubernetes cluster lifecycle.
