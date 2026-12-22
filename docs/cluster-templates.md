# Cluster templates for clusterctl

Releases from v0.16.0 on ship workload cluster templates and ClusterClasses next to `infrastructure-components.yaml`,
so `clusterctl generate cluster` can render a Beskar7 cluster. v0.16.1, the latest release, ships the four Kairos
templates and the two ClusterClasses below. The default `cluster-template.yaml` (kubeadm) and the kubeadm ClusterClass
`beskar7` are on `main` and ship from the first release after v0.16.1:

| Template | Flavor | Distribution | ClusterClass |
|---|---|---|---|
| `cluster-template.yaml` | none (the default; after v0.16.1) | kubeadm on a cloud image | none |
| `cluster-template-clusterclass.yaml` | `clusterclass` (after v0.16.1) | kubeadm on a cloud image | `beskar7` (`clusterclass-beskar7.yaml`) |
| `cluster-template-kairos-k0s.yaml` | `kairos-k0s` | k0s | none |
| `cluster-template-kairos-k3s.yaml` | `kairos-k3s` | k3s | none |
| `cluster-template-kairos-k0s-clusterclass.yaml` | `kairos-k0s-clusterclass` | k0s | `beskar7-kairos-k0s` (`clusterclass-beskar7-kairos-k0s.yaml`) |
| `cluster-template-kairos-k3s-clusterclass.yaml` | `kairos-k3s-clusterclass` | k3s | `beskar7-kairos-k3s` (`clusterclass-beskar7-kairos-k3s.yaml`) |

From the first release after v0.16.1, `cluster-template.yaml` is the default: `clusterctl generate cluster` without
`--flavor` renders it. With v0.16.0 and v0.16.1, `--flavor` is required; without it clusterctl fails with `failed to get file
"cluster-template.yaml" from "v0.16.1" release`. The default template renders a
`Cluster`, a `Beskar7Cluster`, a `KubeadmControlPlane` with its `Beskar7MachineTemplate`, and a worker
`MachineDeployment` with its own `Beskar7MachineTemplate` and `KubeadmConfigTemplate`. The control plane runs kube-vip
for the endpoint.

The `kairos-k0s` and `kairos-k3s` files differ only in `distribution` and the worker token field
(`workerTokenSecretRef` for k0s, `k3sTokenSecretRef` for k3s). Both render a `Cluster`, a `Beskar7Cluster`, a
`KairosControlPlane` with its `Beskar7MachineTemplate` and `KairosConfigTemplate`, and a worker `MachineDeployment`
with its own `Beskar7MachineTemplate` and `KairosConfigTemplate`.

The ClusterClass flavors (`clusterclass`, `kairos-k0s-clusterclass` and `kairos-k3s-clusterclass`) render only a
`Cluster` that names a ClusterClass, and Cluster API generates the rest from the class; see
[ClusterClass](#clusterclass).

The two kinds of template put the bootstrap data in different places, so each needs its own kind of image:

- **The kubeadm templates**, the default and `clusterclass`, use a cloud image with `targetImageLayout: Generic`. The
  inspector adds a cloud-init NoCloud config drive at the end of the target disk and writes the bootstrap data there
  ([inspector contract](inspector-contract.md) section 9.5). Cluster API's kubeadm bootstrap provider produces it, and
  `clusterctl init` installs that provider by default.
- **The Kairos templates** use Kairos, because the inspector writes the bootstrap data verbatim into the target
  image's `COS_OEM` partition (section 9.1), so the bootstrap data must be a Kairos cloud-config.
  [cluster-api-provider-kairos](https://github.com/kairos-io/cluster-api-provider-kairos) (CAPK) produces it.

## Prerequisites

1. **Beskar7 installed with clusterctl**, as in [Installation](installation.md#install-via-clusterctl). Set
   `--bootstrap-url-base` (clusterctl: `BESKAR7_BOOTSTRAP_URL_BASE`) to an address the hosts can reach, or they
   cannot fetch their bootstrap data.
2. **For the kubeadm templates, a kubeadm cloud image and a contract v5 inspector.** The image, served at
   `TARGET_IMAGE_URL`, must:
   - have kubeadm, the kubelet and containerd installed, at `KUBERNETES_VERSION`. The control plane pulls its images
     and kube-vip (`KUBE_VIP_IMAGE`) unless the image has them;
   - run cloud-init with `NoCloud` in its datasource list, so it reads the `CIDATA` config drive. Generic cloud
     images do, cloud-specific builds do not;
   - be a raw whole-disk image with a GPT partition table (an MBR one works only on disks up to 2 TiB).

   Kubernetes [image-builder](https://github.com/kubernetes-sigs/image-builder) builds one, for example with
   `make build-raw-ubuntu-2404-efi` in `images/capi`. The inspection image at `INSPECTION_IMAGE_URL` must implement
   contract `v5` or later, or the machines fail with `InspectorContractUnsupported`; see
   [Cloud images](beskar7machine.md#cloud-images-targetimagelayout-generic) for what the `Generic` layout needs.

   Each control-plane host needs a default route once it boots the image, because kubeadm takes the API server's
   address from it. On a host without one, `kubeadm init` stops with `no default routes found` and the Machine never
   gets a Node. Without network data, cloud-init configures DHCP on one NIC only. If that NIC's network has no gateway
   (a separate provisioning network, for example), give the host network data that brings up its routed NIC and the
   kube-vip interface (`CONTROL_PLANE_VIP_INTERFACE`): `spec.networkDataSecretRef` on the `PhysicalHost`
   ([API Reference](api-reference.md#specnetworkdatasecretref)).
3. **For the Kairos templates, CAPK installed with clusterctl.** CAPK registers upstream as `kairos-io`, one
   bootstrap and one control-plane provider. clusterctl v1.15 and later know it. With an older clusterctl, add it to
   `~/.cluster-api/clusterctl.yaml`:

   ```yaml
   providers:
     - name: "kairos-io"
       url: "https://github.com/kairos-io/cluster-api-provider-kairos/releases/latest/bootstrap-components.yaml"
       type: "BootstrapProvider"
     - name: "kairos-io"
       url: "https://github.com/kairos-io/cluster-api-provider-kairos/releases/latest/control-plane-components.yaml"
       type: "ControlPlaneProvider"
   ```

   ```bash
   clusterctl init --bootstrap kairos-io --control-plane kairos-io
   ```

   The templates need CAPK v0.3.1 or later, and the Kairos [ClusterClasses](#clusterclass) v0.3.2 or later. v0.3.0 forms
   a multi-replica k0s control plane on hosts whose Machines publish no addresses, as Beskar7's don't
   ([kairos-io/kairos#6291](https://github.com/kairos-io/kairos/issues/6291)), and adds
   `machineTemplate.spec.infrastructureRef`, which the templates set. v0.3.1 points k0s worker tokens at the
   control-plane endpoint ([kairos-io/kairos#6292](https://github.com/kairos-io/kairos/issues/6292)).

   Each control-plane node pushes its kubeconfig back to the management cluster, so it has to reach the management
   API server. CAPK hands nodes its own in-cluster URL (`https://10.96.0.1:443`) unless you tell it otherwise, and a
   bare-metal host cannot reach that: the `KairosControlPlane` then waits on `KubeconfigReady` forever. Set
   `KAIROS_MANAGEMENT_API_OVERRIDE` to an address the hosts can reach, after `clusterctl init` and again after every
   `clusterctl upgrade`:

   ```bash
   kubectl -n capi-kairos-bootstrap-system set env \
     deployment/capi-kairos-bootstrap-controller-manager \
     KAIROS_MANAGEMENT_API_OVERRIDE=https://<management-api-address>:6443
   ```
4. **For the Kairos templates, a Kairos target image with Beskar7's image-side stages**, served at `TARGET_IMAGE_URL`
   ([building an image](building-images.md)):
   - the provider-ID stage, which sets `Node.spec.providerID` to `b7://<namespace>/<host>`:
     [`examples/kairos-k0s-providerid-stage.yaml`](../examples/kairos-k0s-providerid-stage.yaml) for k0s,
     [`examples/kairos-providerid-stage.yaml`](../examples/kairos-providerid-stage.yaml) for k3s;
   - for a k0s image only, the start gate
     [`examples/kairos-k0s-start-gate.yaml`](../examples/kairos-k0s-start-gate.yaml). Without it a multi-replica
     k0s control plane does not form.
5. **`PhysicalHost`s in the cluster's namespace, labelled `node-role: control-plane` or `node-role: worker`.** The
   machine templates select on those labels, so a control plane never claims a worker's host. With no matching
   host the Machines wait with `NoMatchingPhysicalHost`.
6. **The namespace.** The templates assume `${NAMESPACE}` exists and put every object in it.
7. **For the ClusterClass flavors, Cluster API's topology controller.** It is off by default: install Cluster API
   with `CLUSTER_TOPOLOGY=true clusterctl init`, or set `--feature-gates=ClusterTopology=true` on
   `capi-controller-manager`. Without it a Cluster made from a class is accepted and then never reconciled.

## Variables

clusterctl fills `CLUSTER_NAME`, `NAMESPACE`, `KUBERNETES_VERSION`, `CONTROL_PLANE_MACHINE_COUNT` and
`WORKER_MACHINE_COUNT` from the command line (the cluster name argument, `--target-namespace`, `--kubernetes-version`,
`--control-plane-machine-count`, `--worker-machine-count`); set every other variable in the environment or in
`clusterctl.yaml`. The Templates column says which templates use a variable: `all`, the `kubeadm` ones (the default
and `clusterclass`), or the `Kairos` ones.

| Variable | Required / default | Templates | Meaning |
|---|---|---|---|
| `CLUSTER_NAME` | required | all | Cluster name; every object is named from it. With the kubeadm templates it must have no dots, so that every Machine name is a single DNS label ([Cloud images](beskar7machine.md#cloud-images-targetimagelayout-generic)); Cluster API shortens a Machine name that would be longer than 63 characters. |
| `NAMESPACE` | required | all | Namespace of every object. It must already exist. |
| `KUBERNETES_VERSION` | required | all | The version the image's kubelet reports, exactly: for example `v1.34.3` for kubeadm, `v1.34.8+k0s` for k0s, `v1.34.3+k3s3` for k3s. See [The Kubernetes version](#the-kubernetes-version). |
| `CONTROL_PLANE_MACHINE_COUNT` | required | all | Control-plane replicas: 1, 3 or 5. |
| `WORKER_MACHINE_COUNT` | required | all | Worker replicas. |
| `CONTROL_PLANE_ENDPOINT_HOST` | required | all | Address of the Kubernetes API, see below. |
| `CONTROL_PLANE_ENDPOINT_PORT` | `6443` | all | Port of the Kubernetes API. |
| `CONTROL_PLANE_VIP_INTERFACE` | required | all | Interface kube-vip announces the VIP on, identical on every control-plane host (check with `ip link` on the image). The Kairos templates ignore it with one replica, but still require it. |
| `INSPECTION_IMAGE_URL` | required | all | Base URL of the inspection image (`vmlinuz` and `initrd.img`). |
| `TARGET_IMAGE_URL` | required | all | URL of the raw image for the target disk: a kubeadm cloud image or a Kairos image. |
| `TARGET_IMAGE_DIGEST` | required | all | `sha256:<hex>` digest of that image. |
| `SSH_PUBLIC_KEY` | required | kubeadm | SSH public key for the `capb7` user, which has passwordless sudo. |
| `POD_CIDR` | `10.244.0.0/16` | kubeadm | Pod network. It must not overlap the hosts' network or `SERVICE_CIDR`. |
| `SERVICE_CIDR` | `10.96.0.0/12` | kubeadm | Service network. |
| `KUBE_VIP_IMAGE` | `ghcr.io/kube-vip/kube-vip:v1.3.2` | kubeadm | kube-vip image the control-plane nodes run, for a mirror or another version. |
| `KAIROS_SSH_PUBLIC_KEY` | required | Kairos | SSH public key for the `kairos` user; every Kairos config needs one credential. |

Beskar7 never discovers a control-plane endpoint, so `CONTROL_PLANE_ENDPOINT_HOST` is always yours to provide:

- **The kubeadm templates:** a free address on the hosts' L2 segment, with any number of control planes. kube-vip runs
  on every control-plane node and claims it by ARP, so it must be unused and reachable from the management cluster
  and the workers.
- **The Kairos templates, 3 or 5 control planes:** a free address, as for kubeadm.
- **The Kairos templates, 1 control plane:** the reserved address of that single host. There is no VIP to announce.
  The `kairos-k0s` and `kairos-k3s` templates still set `spec.ha.vip`, so `kubectl apply` prints CAPK's warning that
  kube-vip is not rendered for a single-node control plane. That is expected. The Kairos ClusterClasses leave
  `spec.ha` out with one replica.

### The Kubernetes version

`KUBERNETES_VERSION` must be the version the image's kubelet reports, character for character: the `VERSION`
column of `kubectl get nodes` for a node running that image. The kubelet comes with the image, not from this value,
and Cluster API v1.14 and later compare the two as plain strings
([kubernetes-sigs/cluster-api#14086](https://github.com/kubernetes-sigs/cluster-api/issues/14086)). On a mismatch
the MachineDeployment never reports its workers up to date, and Cluster API refuses every later change of a
ClusterClass cluster's `spec.topology.version`.

For kubeadm it is the upstream version the image was built with, for example `v1.34.3`; kubeadm also deploys the
control-plane components at that version. For k0s it is not the release name: k0s `v1.34.8+k0s.0` runs a kubelet
that reports `v1.34.8+k0s`, so use `v1.34.8+k0s`. k3s reports its release name, for example `v1.34.3+k3s3`.

## Generate and apply

The default template, a kubeadm cluster (after v0.16.1; with v0.16.0 or v0.16.1 use a Kairos flavor below):

```bash
export CONTROL_PLANE_ENDPOINT_HOST=192.0.2.50
export CONTROL_PLANE_VIP_INTERFACE=enp1s0
export INSPECTION_IMAGE_URL=http://192.0.2.1:8090
export TARGET_IMAGE_URL=http://192.0.2.1:8090/ubuntu-2404-kube-v1.34.3.raw
export TARGET_IMAGE_DIGEST=sha256:<hex>
export SSH_PUBLIC_KEY="$(cat ~/.ssh/id_ed25519.pub)"

kubectl create namespace demo
clusterctl generate cluster demo --infrastructure beskar7 \
  --target-namespace demo \
  --kubernetes-version v1.34.3 \
  --control-plane-machine-count 3 --worker-machine-count 2 \
  > demo.yaml
kubectl apply -f demo.yaml
```

Then install a pod network ([kubeadm: the pod network](#kubeadm-the-pod-network)).

A Kairos cluster on k0s:

```bash
export CONTROL_PLANE_ENDPOINT_HOST=192.0.2.50
export CONTROL_PLANE_VIP_INTERFACE=enp1s0
export INSPECTION_IMAGE_URL=http://192.0.2.1:8090
export TARGET_IMAGE_URL=http://192.0.2.1:8090/kairos-k0s.raw
export TARGET_IMAGE_DIGEST=sha256:<hex>
export KAIROS_SSH_PUBLIC_KEY="$(cat ~/.ssh/id_ed25519.pub)"

kubectl create namespace demo
clusterctl generate cluster demo --infrastructure beskar7 --flavor kairos-k0s \
  --target-namespace demo \
  --kubernetes-version v1.34.8+k0s \
  --control-plane-machine-count 3 --worker-machine-count 2 \
  > demo.yaml
kubectl apply -f demo.yaml
```

For a kubeadm cluster from the ClusterClass use `--flavor clusterclass`. For k3s use `--flavor kairos-k3s` and a k3s
`--kubernetes-version`; for a Kairos cluster from a ClusterClass, `--flavor kairos-k0s-clusterclass` or
`--flavor kairos-k3s-clusterclass`.
`clusterctl generate cluster demo --infrastructure beskar7 --flavor <flavor> --list-variables` prints the variables of
a template.

## kubeadm: the pod network

A kubeadm cluster has no pod network until you install one: its Nodes stay `NotReady` and CoreDNS stays `Pending`.
Install a CNI (Calico or Cilium, for example) once the first control-plane Machine is running, configured for
`POD_CIDR`:

```bash
clusterctl get kubeconfig demo -n demo > demo.kubeconfig
kubectl --kubeconfig demo.kubeconfig apply -f <your CNI's manifest>
```

The Kairos images bring their distribution's own pod network.

## ClusterClass

The ClusterClass flavors render a `Cluster` with `spec.topology`, which names the ClusterClass `beskar7` (kubeadm),
`beskar7-kairos-k0s` or `beskar7-kairos-k3s`. When the namespace has no class of that name, clusterctl adds it to the
output from `clusterclass-<class>.yaml`: the `ClusterClass`, its `Beskar7ClusterTemplate`, its control-plane template
(`KubeadmControlPlaneTemplate` or `KairosControlPlaneTemplate`) and `Beskar7MachineTemplate`s, and its bootstrap
templates. Every later cluster in that namespace uses the class already there.

`beskar7`, which ships with the default template from the first release after v0.16.1, generates what the default
template renders, and a test keeps the two in step. The `clusterclass` flavor sets the pod and service networks on the
`Cluster` (`spec.clusterNetwork`) from `POD_CIDR` and `SERVICE_CIDR`.

The Kairos classes need CAPK v0.3.2 or later. With v0.3.1, deleting the first cluster of a class also deletes the
class's control-plane `KairosConfigTemplate`, and every later cluster of the class waits for a control plane that never
comes ([kairos-io/kairos#6336](https://github.com/kairos-io/kairos/issues/6336)). v0.3.2 makes the class own that
template.

What differs between clusters is a class variable on the `Cluster`, which Cluster API patches into the objects it
generates for that cluster:

| Variable | Required / default | Meaning |
|---|---|---|
| `controlPlaneEndpoint` | required | `host` and `port` (default `6443`) of the Kubernetes API, as for `CONTROL_PLANE_ENDPOINT_HOST`. Set on the `Beskar7Cluster` and the kube-vip VIP; with `beskar7` the API server also listens on the port, with the Kairos classes it is the workers' `serverAddress`. Cannot be changed ([Changing a variable](#changing-a-variable)). |
| `controlPlaneVIPInterface` | required for `beskar7`; for the Kairos classes, needed with 3 or 5 control planes | Interface kube-vip announces the VIP on. Without it a multi-replica Kairos cluster fails with `TopologyReconciled=False` (`spec.ha.vip.interface: Required value`). |
| `image` | required | `url` and `digest` of the raw image, for the control plane and the workers: a kubeadm cloud image for `beskar7`, a Kairos image for the Kairos classes. |
| `poolRef` | unset | [PhysicalHostPool](physicalhostpool.md) every machine claims its host from, instead of the Cluster's namespace. |
| `controlPlaneHostSelector` | `node-role: control-plane` | Label selector for the control-plane hosts, replacing the class's. |
| `workerHostSelector` | `node-role: worker` | Label selector for the worker hosts, replacing the class's. A MachineDeployment can override it. |

For example, a second cluster from the class, on its own image and pool, with its workers on one rack:

```yaml
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata:
  name: edge-02
  namespace: demo
spec:
  topology:
    classRef:
      name: beskar7-kairos-k0s
    version: v1.34.8+k0s
    controlPlane:
      replicas: 3
    workers:
      machineDeployments:
      - class: default-worker
        name: md-0
        replicas: 2
        variables:
          overrides:
          - name: workerHostSelector
            value:
              matchLabels:
                node-role: worker
                rack: b
    variables:
    - name: controlPlaneEndpoint
      value:
        host: 192.0.2.60
    - name: controlPlaneVIPInterface
      value: enp1s0
    - name: image
      value:
        url: http://192.0.2.1:8090/kairos-k0s-v2.raw
        digest: sha256:<hex>
    - name: poolRef
      value: rack-b
```

A class takes `INSPECTION_IMAGE_URL` and an SSH key (`SSH_PUBLIC_KEY` for `beskar7`, `KAIROS_SSH_PUBLIC_KEY` for the
Kairos classes) when clusterctl renders it, and `beskar7` also takes `KUBE_VIP_IMAGE`, so every cluster of a class
boots the same inspection image, has the same SSH key and runs the same kube-vip. For another key, inspection image or
kube-vip image, use another class in another namespace. A Kairos class could not take the key per cluster anyway: a
ClusterClass has no control-plane bootstrap template, so all its control planes share one `KairosConfigTemplate`,
which Cluster API never patches.

### Changing a variable

`controlPlaneEndpoint` cannot be changed: Cluster API rejects the update with `controlPlaneEndpoint is immutable`.
Cluster API copies the endpoint into the `Cluster` only while the `Cluster` has none, so a new endpoint would move
kube-vip, the `Beskar7Cluster` and, with the Kairos classes, the workers' `serverAddress`, but leave the `Cluster` and
its kubeconfig on the old address, and with `beskar7` the API server certificates too. For another endpoint, create
another cluster.

The rule does not cover overrides. Cluster API checks a control-plane or MachineDeployment override
(`variables.overrides`) only against an earlier value of the same override, so adding or removing a
`controlPlaneEndpoint` override is accepted and moves kube-vip anyway: with `beskar7` the API server's port too, with
the Kairos classes that MachineDeployment's `serverAddress`. Do not override `controlPlaneEndpoint`.

Changing `image`, `poolRef` or a host selector on a `Cluster` makes Cluster API generate new machine templates for
it. What that rolls out:

- **Workers** are replaced one at a time, the usual MachineDeployment rollout. With the default strategy (one surge
  machine, none unavailable) each replacement first needs a free host that matches the new template.
- **kubeadm control-plane machines** (`beskar7`) are replaced one at a time, the usual KubeadmControlPlane rollout.
  Each replacement first needs a free host that matches the new template, with a single control plane too.
- **Kairos control-plane machines are not replaced.** CAPK replaces a control-plane machine only when its Kubernetes
  version differs from the control plane's, so the new template reaches only the control-plane machines created
  after the change: by a Kubernetes version upgrade (`spec.topology.version`) or a scale-up. A single-node control
  plane is never replaced.

With `beskar7`, a `controlPlaneVIPInterface` change rolls the control plane the same way, though no machine template
changes: the interface is in kube-vip's manifest in the `KubeadmControlPlane`'s `kubeadmConfigSpec`, so the
`KubeadmControlPlane` replaces its machines one at a time, each replacement first needing a free host. The workers are
not replaced.

`spec.topology.version` follows the rule for `KUBERNETES_VERSION` ([The Kubernetes version](#the-kubernetes-version)):
change it together with an `image` whose kubelet reports the new version.

## Worker join token

The kubeadm templates need none: the kubeadm bootstrap provider creates the workers' join tokens. Kairos workers
join with a token from the live control plane, which does not exist when the manifest is applied. Create the
Secret `${CLUSTER_NAME}-worker-token`, key `token`, in the cluster's namespace once the control plane is up; a
cluster from a ClusterClass uses the same name. The
worker Machines wait on the missing Secret and continue when it appears.

**k0s.** From a machine that can SSH to a control-plane node:

```bash
ssh kairos@<control-plane-node> 'sudo k0s token create --role=worker' | tr -d '\n' > worker-token
kubectl -n demo create secret generic demo-worker-token --from-file=token=worker-token
rm -f worker-token
```

The token must not end in a newline: CAPK rejects it and the worker never gets bootstrap data. `tr -d '\n'` takes
care of that.

`k0s token create` writes the address of the controller that ran it into the token. With 3 or 5 control-plane
replicas, CAPK replaces it with the control-plane endpoint when it renders each worker's bootstrap data, so the
workers don't depend on that one controller. With one replica the token keeps the controller's address, which is
the endpoint anyway.

**k3s.** Use the server's node token, `/var/lib/rancher/k3s/server/node-token` on a control-plane node, the same way
(`--from-file`, no trailing newline). k3s workers join through `serverAddress`, which the template already points at
the endpoint.
