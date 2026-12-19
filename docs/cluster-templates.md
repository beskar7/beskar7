# Cluster templates for clusterctl

Each release ships four workload cluster templates and two ClusterClasses next to `infrastructure-components.yaml`,
so `clusterctl generate cluster` can render a Beskar7 cluster:

| Template | Flavor | Distribution | ClusterClass |
|---|---|---|---|
| `cluster-template-kairos-k0s.yaml` | `kairos-k0s` | k0s | none |
| `cluster-template-kairos-k3s.yaml` | `kairos-k3s` | k3s | none |
| `cluster-template-kairos-k0s-clusterclass.yaml` | `kairos-k0s-clusterclass` | k0s | `beskar7-kairos-k0s` (`clusterclass-beskar7-kairos-k0s.yaml`) |
| `cluster-template-kairos-k3s-clusterclass.yaml` | `kairos-k3s-clusterclass` | k3s | `beskar7-kairos-k3s` (`clusterclass-beskar7-kairos-k3s.yaml`) |

None is the default template, so `clusterctl generate cluster` needs `--flavor`. Without it clusterctl looks for
`cluster-template.yaml`, which no release ships, and fails.

The `kairos-k0s` and `kairos-k3s` files differ only in `distribution` and the worker token field
(`workerTokenSecretRef` for k0s, `k3sTokenSecretRef` for k3s). Both render a `Cluster`, a `Beskar7Cluster`, a
`KairosControlPlane` with its `Beskar7MachineTemplate` and `KairosConfigTemplate`, and a worker `MachineDeployment`
with its own `Beskar7MachineTemplate` and `KairosConfigTemplate`. The `-clusterclass` flavors render only a
`Cluster` that names a ClusterClass, and Cluster API generates the rest from the class; see
[ClusterClass](#clusterclass).

The templates use Kairos because the inspector writes the Cluster API bootstrap data verbatim into the target image's
`COS_OEM` partition ([inspector contract](inspector-contract.md) section 9.1), so the target OS must be Kairos and the
bootstrap data a Kairos cloud-config. [cluster-api-provider-kairos](https://github.com/kairos-io/cluster-api-provider-kairos)
(CAPK) produces it. There is no kubeadm template.

## Prerequisites

1. **Beskar7 installed with clusterctl**, as in [Installation](installation.md#install-via-clusterctl). Set
   `--bootstrap-url-base` (clusterctl: `BESKAR7_BOOTSTRAP_URL_BASE`) to an address the hosts can reach, or they
   cannot fetch their bootstrap data.
2. **CAPK installed with clusterctl.** CAPK registers upstream as `kairos-io`, one bootstrap and one control-plane
   provider. clusterctl v1.15 and later know it. On v1.13 and v1.14, add it to `~/.cluster-api/clusterctl.yaml`:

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

   The templates need CAPK v0.3.1 or later, and the [ClusterClasses](#clusterclass) v0.3.2 or later. v0.3.0 forms a
   multi-replica k0s control plane on hosts whose Machines publish no addresses, as Beskar7's don't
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
3. **A Kairos target image with Beskar7's image-side stages**, served at `TARGET_IMAGE_URL`
   ([building an image](building-images.md)):
   - the provider-ID stage, which sets `Node.spec.providerID` to `b7://<namespace>/<host>`:
     [`examples/kairos-k0s-providerid-stage.yaml`](../examples/kairos-k0s-providerid-stage.yaml) for k0s,
     [`examples/kairos-providerid-stage.yaml`](../examples/kairos-providerid-stage.yaml) for k3s;
   - for a k0s image only, the start gate
     [`examples/kairos-k0s-start-gate.yaml`](../examples/kairos-k0s-start-gate.yaml). Without it a multi-replica
     k0s control plane does not form.
4. **`PhysicalHost`s in the cluster's namespace, labelled `node-role: control-plane` or `node-role: worker`.** The
   machine templates select on those labels, so a control plane never claims a worker's host. With no matching
   host the Machines wait with `NoMatchingPhysicalHost`.
5. **The namespace.** The templates assume `${NAMESPACE}` exists and put every object in it.
6. **For the `-clusterclass` flavors, Cluster API's topology controller.** It is off by default: install Cluster API
   with `CLUSTER_TOPOLOGY=true clusterctl init`, or set `--feature-gates=ClusterTopology=true` on
   `capi-controller-manager`. Without it a Cluster made from a class is accepted and then never reconciled.

## Variables

clusterctl fills `CLUSTER_NAME`, `NAMESPACE`, `KUBERNETES_VERSION`, `CONTROL_PLANE_MACHINE_COUNT` and
`WORKER_MACHINE_COUNT` from the command line (the cluster name argument, `--target-namespace`, `--kubernetes-version`,
`--control-plane-machine-count`, `--worker-machine-count`); set every other variable in the environment or in
`clusterctl.yaml`.

| Variable | Required / default | Meaning |
|---|---|---|
| `CLUSTER_NAME` | required | Cluster name; every object is named from it. |
| `NAMESPACE` | required | Namespace of every object. It must already exist. |
| `KUBERNETES_VERSION` | required | The version the image's kubelet reports, exactly: `v1.34.8+k0s` for k0s, `v1.34.3+k3s3` for k3s. See [The Kubernetes version](#the-kubernetes-version). |
| `CONTROL_PLANE_MACHINE_COUNT` | required | Control-plane replicas: 1, 3 or 5. |
| `WORKER_MACHINE_COUNT` | required | Worker replicas. |
| `CONTROL_PLANE_ENDPOINT_HOST` | required | Address of the Kubernetes API, see below. |
| `CONTROL_PLANE_ENDPOINT_PORT` | `6443` | Port of the Kubernetes API. |
| `CONTROL_PLANE_VIP_INTERFACE` | required | Interface kube-vip announces the VIP on, identical on every control-plane host (check with `ip link` on the image). Ignored with one replica, but still required. |
| `INSPECTION_IMAGE_URL` | required | Base URL of the inspection image (`vmlinuz` and `initrd.img`). |
| `TARGET_IMAGE_URL` | required | URL of the Kairos raw image for the target disk. |
| `TARGET_IMAGE_DIGEST` | required | `sha256:<hex>` digest of that image. |
| `KAIROS_SSH_PUBLIC_KEY` | required | SSH public key for the `kairos` user; every Kairos config needs one credential. |

Beskar7 never discovers a control-plane endpoint, so `CONTROL_PLANE_ENDPOINT_HOST` is always yours to provide:

- **3 or 5 control planes:** a free address on the hosts' L2 segment. kube-vip claims it by ARP, so it must be
  unused and reachable from the management cluster and the workers.
- **1 control plane:** the reserved address of that single host. There is no VIP to announce. The `kairos-k0s` and
  `kairos-k3s` templates still set `spec.ha.vip`, so `kubectl apply` prints CAPK's warning that kube-vip is not
  rendered for a single-node control plane. That is expected. The ClusterClasses leave `spec.ha` out with one replica.

### The Kubernetes version

`KUBERNETES_VERSION` must be the version the image's kubelet reports, character for character: the `VERSION`
column of `kubectl get nodes` for a node running that image. CAPK installs nothing from it, because the image already
runs Kubernetes, but Cluster API v1.14 and later compare it with the kubelet's version as plain strings
([kubernetes-sigs/cluster-api#14086](https://github.com/kubernetes-sigs/cluster-api/issues/14086)). On a mismatch
the MachineDeployment never reports its workers up to date, and Cluster API refuses every later change of a
ClusterClass cluster's `spec.topology.version`.

For k0s that is not the release name: k0s `v1.34.8+k0s.0` runs a kubelet that reports `v1.34.8+k0s`, so use
`v1.34.8+k0s`. k3s reports its release name, for example `v1.34.3+k3s3`.

## Generate and apply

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

For k3s use `--flavor kairos-k3s` and a k3s `--kubernetes-version`; for a cluster from a ClusterClass,
`--flavor kairos-k0s-clusterclass` or `--flavor kairos-k3s-clusterclass`. `clusterctl generate cluster --flavor <flavor>
--list-variables` prints the variables of a template.

## ClusterClass

The `-clusterclass` flavors render a `Cluster` with `spec.topology`, which names the ClusterClass
`beskar7-kairos-k0s` or `beskar7-kairos-k3s`. When the namespace has no class of that name, clusterctl adds it to the
output from `clusterclass-beskar7-kairos-<distribution>.yaml`: the `ClusterClass`, its `Beskar7ClusterTemplate`,
`KairosControlPlaneTemplate` and `Beskar7MachineTemplate`s, and two `KairosConfigTemplate`s. Every later cluster in
that namespace uses the class already there.

The classes need CAPK v0.3.2 or later. With v0.3.1, deleting the first cluster of a class also deletes the class's
control-plane `KairosConfigTemplate`, and every later cluster of the class waits for a control plane that never comes
([kairos-io/kairos#6336](https://github.com/kairos-io/kairos/issues/6336)). v0.3.2 makes the class own that template.

What differs between clusters is a class variable on the `Cluster`, which Cluster API patches into the objects it
generates for that cluster:

| Variable | Required / default | Meaning |
|---|---|---|
| `controlPlaneEndpoint` | required | `host` and `port` (default `6443`) of the Kubernetes API, as for `CONTROL_PLANE_ENDPOINT_HOST`. Set on the `Beskar7Cluster`, the kube-vip VIP and the workers' `serverAddress`. Cannot be changed ([Changing a variable](#changing-a-variable)). |
| `controlPlaneVIPInterface` | needed with 3 or 5 control planes | Interface kube-vip announces the VIP on. Without it a multi-replica cluster fails with `TopologyReconciled=False` (`spec.ha.vip.interface: Required value`). |
| `image` | required | `url` and `digest` of the Kairos raw image, for the control plane and the workers. |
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

The class itself takes `INSPECTION_IMAGE_URL` and `KAIROS_SSH_PUBLIC_KEY` when clusterctl renders it, so every
cluster of a class boots the same inspection image and has the same SSH key. The SSH key cannot be per cluster: a
ClusterClass has no control-plane bootstrap template, so all its control planes share one `KairosConfigTemplate`,
which Cluster API never patches. For another key or inspection image, use another class in another namespace.

### Changing a variable

`controlPlaneEndpoint` cannot be changed: Cluster API rejects the update with `controlPlaneEndpoint is immutable`.
Cluster API copies the endpoint into the `Cluster` only while the `Cluster` has none, so a new endpoint would reach
kube-vip, the workers' `serverAddress` and the `Beskar7Cluster` but leave the `Cluster` and its kubeconfig on the old
address. For another endpoint, create another cluster.

The rule does not cover overrides. Cluster API checks a control-plane or MachineDeployment override
(`variables.overrides`) only against an earlier value of the same override, so adding or removing a
`controlPlaneEndpoint` override is accepted and moves kube-vip or that MachineDeployment's `serverAddress` anyway.
Do not override `controlPlaneEndpoint`.

Changing `image`, `poolRef` or a host selector on a `Cluster` makes Cluster API generate new machine templates for
it. What that rolls out:

- **Workers** are replaced one at a time, the usual MachineDeployment rollout. With the default strategy (one surge
  machine, none unavailable) each replacement first needs a free host that matches the new template.
- **Control-plane machines are not replaced.** CAPK replaces a control-plane machine only when its Kubernetes
  version differs from the control plane's, so the new template reaches only the control-plane machines created
  after the change: by a Kubernetes version upgrade (`spec.topology.version`) or a scale-up. A single-node control
  plane is never replaced.

`spec.topology.version` follows the rule for `KUBERNETES_VERSION` ([The Kubernetes version](#the-kubernetes-version)):
change it together with an `image` whose kubelet reports the new version.

## Worker join token

Workers join with a token from the live control plane, which does not exist when the manifest is applied. Create the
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
