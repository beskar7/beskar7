# Beskar7Machine

> **Audience:** Operators
>
> This page describes `main`, which can be ahead of the latest release. Items marked *from v0.18.0* are
> not in v0.17.x, and items marked *from v0.17.0* are not in v0.16.x. For the release you run, read the docs at its
> tag, for example [v0.17.0](https://github.com/beskar7/beskar7/tree/v0.17.0/docs).

`Beskar7Machine` is the Beskar7 CRD that implements the CAPI infrastructure-machine contract. The reconciler that owns it is `controllers/beskar7machine_controller.go`. One Beskar7Machine maps to one Kubernetes node.

For the full field reference, see [API Reference: Beskar7Machine](api-reference.md#beskar7machine). This page covers operational behavior — the reconcile flow, what conditions mean, how failures surface.

## Identity

- **API:** `infrastructure.cluster.x-k8s.io/v1beta2`
- **Kind:** `Beskar7Machine`
- **Scope:** Namespaced
- **Categories:** `cluster-api`
- **clusterctl:** the CRD carries `clusterctl.cluster.x-k8s.io`, so `clusterctl move` discovers machines; a machine is moved through its owner reference to the CAPI `Machine` (see [Installation](installation.md#clusterctl-move)).

## Spec at a glance

```yaml
spec:
  inspectionImageURL: "https://boot-server.local/inspector"              # base URL serving vmlinuz + initrd.img
  targetImageURL:     "http://boot-server.local/images/kairos-alpine-v2.8.1.raw"  # whole-disk raw image
  targetImageDigest:  "sha256:<64-hex-digest-of-the-bytes-at-targetImageURL>"   # or targetImageDigestURL, see below
  targetImageLayout:  Kairos                                            # default; Generic for cloud images, see below
  hardwareRequirements:                                                 # optional
    minCPUCores: 4
    minMemoryGB: 8
    minDiskGB:   50
    matchAt:     Inspection                                             # default; Claim also filters hosts at claim, see "Matching hardware at claim"
  hostSelector:                                                         # optional; see "Steering the claim"
    matchLabels:
      node-role: control-plane
  # providerID is set by the controller once the host is fully provisioned — do not set manually
```

`inspectionImageURL` must match `^https?://[^\s]+$`; `targetImageURL` takes the same or, *from v0.18.0*, an `oci://` reference, see [below](#images-from-an-oci-registry-oci). **Exactly one** of `targetImageDigest` and `targetImageDigestURL` must be set (a CRD rule, so it holds in a `Beskar7MachineTemplate` too): `targetImageDigest` must match `^sha256:[a-f0-9]{64}$`, and `targetImageDigestURL` must match `^https://[^\s]+$` and is at most 2048 characters, see [below](#naming-the-digest-by-url-targetimagedigesturl). The inspector refuses to mount, inject user-data, or reboot on a digest mismatch (`docs/inspector-contract.md` §8.1). There is no `osFamily`, `imageURL`, `bootMode`, `provisioningMode`, `configURL` (removed v0.3 fields), or `configurationURL` (a dead, never-wired v0.4 field removed before GA).

## Cloud images: `targetImageLayout: Generic`

`targetImageLayout` says where the inspector puts the per-host data (the bootstrap user-data, the provider ID and the network data) after it writes the image:

- **`Kairos`** (the default, also when unset): into the image's `COS_OEM` partition, as `99_beskar7.yaml` and `/oem/beskar7/*`. Only a Kairos image has that partition.
- **`Generic`**: onto a cloud-init NoCloud config drive the inspector adds at the end of the disk, an 8 MiB vfat partition labelled `CIDATA` with `user-data`, `meta-data` and `network-config`. Use it for Ubuntu, Debian or RHEL-like cloud images, as raw whole-disk images.

```yaml
spec:
  targetImageURL:    "http://boot-server.local/images/ubuntu-24.04-server-cloudimg-amd64.raw"
  targetImageDigest: "sha256:<64-hex-digest-of-the-bytes-at-targetImageURL>"
  targetImageLayout: Generic
```

**Pick an image whose kernel can drive the host's NICs and disk controller.** Cloud images are built for virtual machines, and some ship a smaller kernel. Debian's `genericcloud` image runs the `cloud` kernel, which leaves out most drivers for physical NICs, Intel's `e1000e` among them. The machine still reaches `Provisioned`, because the inspector reports before the OS boots, but on a NIC the kernel can't drive the interface never appears: the network data has nothing to configure and the host can't be reached. Without a driver for the disk controller it is worse: the kernel can't find its root disk, and the boot stops before cloud-init runs. On bare metal, use Debian's `generic` image, which has the full kernel.

`targetImageLayout` cannot be changed once the `Beskar7Machine` exists (unset and `Kairos` count as the same value).

A `Generic` machine needs three things the `Kairos` flow does not:

1. **An inspector at contract `v5` or later.** An older one ignores the layout, and would write the disk and then fail on the missing `COS_OEM`. The controller doesn't let it get that far: it serves `/bootstrap` for a `Generic` machine only after a report that declared `contractVersion` `v5` or later, and fails the machine with `InspectorContractUnsupported` when the report declares less, before anything is written.
2. **An owner `Machine` whose name is a single DNS label**: lowercase letters, digits and `-`, at most 63 bytes, no dots. The name becomes the host's `local-hostname`. A machine with any other name fails terminally with `InvalidMachineHostname` before it claims a host. Cluster API shortens the Machine names it generates for a `MachineDeployment` or `KubeadmControlPlane` to 63 characters, so for those only a dot in the cluster or pool name fails them.
3. **A bootstrap Secret in `cloud-config` format** (the `format` key set to `cloud-config`, or not set). A Secret with any other `format`, `ignition` for example, fails the machine with `BootstrapFormatUnsupported` once a host is claimed. Only `Generic` machines are checked, and only until they are provisioned.

`meta-data` carries `instance-id` and `provider-id` (both `b7://<namespace>/<host>`) and `local-hostname`, which is the name of the owner `Machine`. The controller looks the Node up by that name, so the bootstrap config should name the Node from it.

The Node must also end up with the machine's `ProviderID`, by one of two routes:

- **The bootstrap template** (the default) sets the kubelet's `provider-id` from `meta-data`, so the Node registers with it. It needs no access to the workload cluster.
- **The controller** sets it after the Node registers ([below](#the-controller-sets-it-opt-in)): `--enable-node-provider-id` on the manager and `spec.setNodeProviderID: true` on the `Beskar7Cluster`.

Cluster API's kubeadm bootstrap provider renders its user-data as a cloud-init jinja template, so a `KubeadmConfigTemplate` can read both values per host:

```yaml
joinConfiguration:
  nodeRegistration:
    name: "{{ ds.meta_data.local_hostname }}"
    kubeletExtraArgs:
      - name: provider-id                       # the default route; drop it only with the #297 opt-in
        value: "{{ ds.meta_data.provider_id }}"
```

See [`examples/generic-cloud-image.yaml`](../examples/generic-cloud-image.yaml) for a full template. The drive is vfat, which has no file modes, so the join secret in `user-data` is readable by anyone who can mount the partition; on the installed OS that is root ([Security](../SECURITY.md)). cloud-init's `growpart` is expected to grow the root partition into the free space before the drive. The wire details are in the [inspector contract §9.5](inspector-contract.md#95-generic-layout-v5).

## Images from an OCI registry: `oci://`

*From v0.18.0.* `targetImageURL` can name a raw disk image stored in an OCI registry instead of a file on a web server:

```yaml
spec:
  targetImageURL:    "oci://ghcr.io/acme/vm-images:noble-24.04"
  targetImageDigest: "sha256:<digest-of-the-image-manifest>"
  targetImageLayout: Generic      # or Kairos, for a Kairos image
```

The image has to be in the [OCI disk image format](oci-disk-image.md). `swiftctl image publish` from [KubeSwift](https://github.com/kubeswift-io/kubeswift) and `oras push` can both write it; see [Publish to an OCI registry](building-images.md#publish-to-an-oci-registry). An ordinary container image does not work. `swiftctl` stores the disk in chunks and leaves out all-zero ones, so a host downloads only the parts that hold data. `oras push` stores it as one layer, with [some limits](oci-disk-image.md#one-layer-images): the host downloads the zeros too, a broken download starts again from byte 0, and ghcr.io takes at most 10 GB per layer. The inspector writes zeros everywhere else, so nothing from the disk's previous use ends up in the new OS.

- **The digest picks the image, not the tag.** `targetImageDigest` is the digest of the manifest, which `swiftctl` prints as `digest:` and `oras` as `Digest:`. The tag is there for people to read. Moving it changes nothing. A reference with a digest in it (`@sha256:...`) is refused.
- **`targetImageDigestURL` cannot be used** with an `oci://` image.
- **The registry must allow anonymous pulls.** There is no way to give the inspector registry credentials. The registry may speak plain HTTP, since the digest is what vouches for the image.
- **The inspector must be at contract `v5.3` or later.** With an older one the machine fails with `InspectorContractUnsupported` before anything is written to the disk, in either layout.
- **The host reaches the registry itself**, from the provisioning network, and also any host the registry redirects downloads to, as ghcr.io does.

See [`examples/oci-image.yaml`](../examples/oci-image.yaml), and [inspector contract §8.3](inspector-contract.md#83-oci-image-source-v53) for the wire details.

## Naming the digest by URL: `targetImageDigestURL`

`spec.targetImageDigest` is the only thing that vouches for the OS image: the image may be fetched over plain HTTP, so the inspector trusts the bytes only because their SHA-256 equals that digest. Instead of pasting the digest, you can point `spec.targetImageDigestURL` at a checksum file and let the controller read it:

```yaml
spec:
  targetImageURL:       "http://boot-server.local/images/kairos-alpine-v2.8.1.raw"
  targetImageDigestURL: "https://boot-server.local/images/kairos-alpine-v2.8.1/SHA256SUMS"
```

**What changes in the trust model, in plain words.** With `targetImageDigest` the anchor is the value in your manifest, which you computed over the image you meant. With `targetImageDigestURL` the anchor is whatever the file at that URL says when the controller reads it, so whoever can write that file, or intercept the connection to it, decides which image your machines install. TLS is verified (system roots, TLS 1.2 or later), which defends the connection, not the file: it does not help if the file is wrong at the source. Use the URL form when the checksum file is published by the same process that publishes the image, on a host you control, and prefer the pasted digest where the manifests are the thing you audit.

**Point it at a versioned file that never changes after publication** (`.../kairos-alpine-v2.8.1/SHA256SUMS`, not `.../latest/SHA256SUMS`). The controller reads the file once per machine, not once per cluster. A file that changes lets the machines of one `MachineDeployment` get different images, depending on when each one was created or replaced, and the next `Beskar7MachineTemplate` rollout would install whatever the file says that day.

**What the file may look like.** One of:

- GNU `sha256sum` lines: `<64 hex>  <name>` or, for binary mode, `<64 hex> *<name>`;
- BSD lines: `SHA256 (<name>) = <64 hex>`;
- nothing but one bare 64-hex digest (whitespace around it is ignored).

Blank lines and lines starting with `#` are ignored. Hex may be in either case; the controller stores `sha256:` plus the lowercase digest. The entry used is the one whose name equals the **last path segment of `targetImageURL`**, unescaped, with one leading `./` ignored: for `targetImageURL: http://boot-server.local/images/kairos-alpine-v2.8.1.raw` that is `kairos-alpine-v2.8.1.raw`. An entry named `images/kairos-alpine-v2.8.1.raw` does not match. These are errors: no entry for the name; two entries for the name with different digests (two that agree are fine); an entry for the name that is not a SHA-256 digest (63 characters, non-hex, a SHA-512).

**When it is read, and what is pinned.** In the reconcile, **before the machine claims a host** (see [Reconcile flow](#reconcile-flow)), so a URL that does not resolve never holds hardware. The result is written to `status.targetImageDigest` (with the URL it came from in `status.targetImageDigestURL`) and persisted before any host is claimed. From then on:

- `/boot` renders that pinned digest as `beskar7.target-digest` (the spec's `targetImageDigest` when that is what the machine uses). The wire contract is unchanged: the inspector sees the same parameter.
- A run in flight never changes digest, and a re-provisioning of the same machine reuses the pin. A change to the checksum file afterwards reaches only machines created after it.
- If you **change `targetImageDigestURL` while the machine holds no host**, the controller resolves the new URL and replaces the pin. If it **holds a host** (anywhere from the claim up to the host being `Ready`), the pin is kept and the controller logs that it did (`keeping the pinned digest`). To use the new URL, delete the machine and let its owner create a replacement. Changing `targetImageDigest`, or switching a machine to it, takes effect at the next `/boot` and drops the pin from status.
- Once the machine's host has been `Ready` (`spec.providerID` is set), the digest is not needed again and the file is never read for it.

**`clusterctl move`.** `status` is not moved, `spec` is, because state is derived from spec. A machine that was provisioned has its `providerID`, so on the target it neither needs the digest nor fetches the file; `status.targetImageDigest` is simply empty there. A machine that had not reached `Ready` cannot be moved (clusterctl requires a node reference), so a pin is never needed on the target. If an operator wipes `status` mid-run, for example by restoring from a backup, the controller resolves the URL again for that machine, because `/boot` cannot render without a digest.

**When it does not resolve.** The machine reports `InfrastructureReady=False` with reason `WaitingForTargetImageDigest`, and so `Ready=False`. This is **not terminal**: nothing is claimed, the message names the URL's host and one reason (`HTTP 404`, `no entry for "<name>"`, `conflicting entries for "<name>"`, `the entry for "<name>" is not a SHA-256 digest`, `checksum file too large (limit 64 KiB)`, `TLS certificate not trusted`, `redirect to another host refused`, `timed out after 10s`, ...), and the controller tries again after 30 seconds, then 1, 2, 4 and every 5 minutes. Fix the file or the URL; changing the URL retries at once, fixing the file is picked up at the next attempt, at most 5 minutes later (restarting the manager retries at once as well). Nothing the server sent is ever repeated in the message, in a log line or in an event. A `MachineHealthCheck` that keys on `InfrastructureReady` sees this as any other not-yet-ready time (see [Remediating with a `MachineHealthCheck`](#remediating-with-a-machinehealthcheck)).

**Limits of the fetch.** HTTPS only, the certificate verified against the manager's system roots (a private CA has to be in the image, there is no per-machine CA field), TLS 1.2 or later, no credentials in the URL (refused), a `200` answer, 10 seconds for the whole request, a body of at most 64 KiB (larger is an error), at most 3 redirects, each to the same scheme, host and port. The manager's environment proxy (`HTTPS_PROXY`, `NO_PROXY`) applies to this fetch, unlike its BMC connections. See [Security](security/README.md#10-image-digest-from-a-checksum-url-targetimagedigesturl) for the egress this adds.

## Steering the claim: `hostSelector` and failure domains

By default a Beskar7Machine claims the first `Available` PhysicalHost in its namespace, in list order. Two things narrow that, and they are ANDed:

- **`spec.hostSelector`** — a standard label selector over the hosts' `metadata.labels`. Label the inventory by role, rack or hardware class and give each template a selector. A control plane and a worker `MachineDeployment` provisioning at the same time then draw from disjoint pools instead of racing for the same boxes:

  ```yaml
  # on the PhysicalHosts
  metadata:
    labels:
      node-role: control-plane          # or: worker
  ---
  # in the Beskar7MachineTemplate the control plane uses
  spec:
    template:
      spec:
        hostSelector:
          matchLabels:
            node-role: control-plane
  ```

  `matchExpressions` work too (`In`, `NotIn`, `Exists`, `DoesNotExist`). An absent or empty selector means any host, so existing deployments are unaffected. See [`examples/host-selector.yaml`](../examples/host-selector.yaml).

  GPU hosts can be selected through the readable labels set from the inspection report (see [PCI device labels](physicalhost.md#pci-device-labels)):

  ```yaml
  hostSelector:
    matchExpressions:
      - key: pci.beskar7.infrastructure.cluster.x-k8s.io/nvidia-h100
        operator: Exists
  ```

  Those labels exist only on hosts that have already been inspected: a host with no stored inspection report carries none. A cleaning run drops the report and the labels with it, and every pool member cleans on release. With `spec.inspection.policy: OnDemand` (the default) they return only after a new inspection run, so set `OnRegistration` on hosts that should be re-inspected after cleaning. Because a never-inspected or wiped GPU host has no labels either, `DoesNotExist` cannot keep machines off GPU hosts: select GPU hosts with `Exists` and enforce minimums with `hardwareRequirements.pciDevices`. The label value is the device count, but selectors cannot compare numbers, so "at least 4 GPUs" stays in `hardwareRequirements.pciDevices` (`minCount: 4`). A label change, from a new report or a ConfigMap edit, changes which hosts the next claim matches; it never releases a host that is already claimed, because `hostSelector` is evaluated only at claim time.

- **`Machine.spec.failureDomain`** — CAPI's placement. `Beskar7Cluster` publishes failure domains from the `topology.kubernetes.io/zone` label on hosts; when CAPI assigns a Machine to one, the claim only considers hosts carrying that zone label.

Placement applies to a **fresh claim only**: a host the machine already holds is never re-evaluated, so labelling or relabelling hosts moves future claims, not running nodes. By default `hardwareRequirements` does **not** steer the claim — it is validated after inspection, and a mismatch is terminal — so on a mixed inventory use a selector to land on the right class of host in the first place, or opt in to [claim-time matching](#matching-hardware-at-claim-hardwarerequirementsmatchat-claim).

When hosts are `Available` but none satisfies the constraint, `PhysicalHostAssociated=False` carries reason `NoMatchingPhysicalHost` (an empty inventory reports `WaitingForPhysicalHost`) and the machine requeues every minute — sooner if a `PhysicalHost` in the namespace becomes `Available` in the meantime, which re-enqueues every machine still waiting for a host. A selector that cannot be parsed (an unknown operator, for example) is terminal: `InvalidHostSelector`.

To claim hosts that live in another namespace, set `spec.poolRef` to a `PhysicalHostPool` that grants this namespace. `hostSelector` and the failure domain still apply to the pool's members. See [PhysicalHostPool](physicalhostpool.md).

## Matching hardware at claim: `hardwareRequirements.matchAt: Claim`

`spec.hardwareRequirements.matchAt` says when the minimums are checked:

- **`Inspection`** (the default, also when the field is unset) — today's behaviour. The minimums are checked against the report of the claim's own inspection run, and a miss is terminal (`HardwareRequirementsNotMet`). The disk is not touched: the inspector gets the bootstrap data, and starts writing, only after the check passes. In `v0.16.1` and earlier the inspector did not wait for the check, so a miss could still erase the disk.
- **`Claim`** — the minimums are also a claim filter. A host is a candidate only if it **already holds an inspection report** that meets them. A host with no report, or with a report that falls short, is skipped. The filter applies on top of `hostSelector` and the Machine's failure domain; a machine never claims outside its failure domain, however well a host elsewhere fits.

```yaml
spec:
  hardwareRequirements:
    matchAt: Claim
    minCPUCores: 16
    minMemoryGB: 64
```

A report outlives the claim that produced it: releasing a host clears the run state (`inspectionPhase`, timestamps) but keeps `status.inspectionReport` until the next run replaces it. So `Claim` only matches hosts that an earlier claim has already inspected; a host that has never been claimed has no report and is skipped. A set of untouched hosts therefore stays unmatched until something else inspects them. A host with `spec.cleaning.mode: Metadata`, and so every `PhysicalHostPool` member, never matches: its report is dropped when its wipe starts, since the claimant chose the inspector that produced it (see [Disk cleaning on release](physicalhost.md#disk-cleaning-on-release) and [PhysicalHostPool](physicalhostpool.md)).

When no host qualifies the machine waits, which is **not** terminal: `PhysicalHostAssociated=False` with reason `NoMatchingPhysicalHost` and a requeue every minute, sooner when a host becomes `Available`. The message names the hardware constraint and says how many `Available` hosts were skipped for having no report, and how many for a report that falls short. An empty inventory reports `NoMatchingPhysicalHost` too, with the same constraint named, so the reason does not change when the first host appears.

The claim run's own fresh report is still validated after inspection, and a miss there stays terminal: hardware can change between runs. `minDiskGB` keeps its meaning (the sum over all inspected disks; see [Disk capacity requirement](#disk-capacity-requirement)). `matchAt: Claim` does nothing while no minimum, no `pciDevices` entry and no `targetDisk` requirement is set.

A `pciDevices` entry filters the claim too, so a host whose stored report lists no PCI devices is skipped. That includes every report stored before the upgrade to a controller and an inspector that handle `pciDevices`: inspect those hosts again, for example with a new [onboarding request](physicalhost.md#onboarding). The wait message counts these hosts apart from those that fall short.

A [`targetDisk` requirement](#target-disk-requirement) filters the claim too. A host qualifies when any disk in its stored report meets it, whatever `targetDisk` that report has, since the earlier run may not have had this requirement.

## Reconcile flow

The reconciler runs through these phases. Each phase corresponds to a state of the claimed `PhysicalHost`.

1. **Wait for owner Machine.** If the owning CAPI `Machine` does not have an `OwnerReference` to this Beskar7Machine yet, requeue.
2. **Check the `Machine` name** (only for `targetImageLayout: Generic`). `ensureMachineHostname` runs first, before any host is looked up or claimed: when the owner `Machine`'s name is not a single DNS label, the machine fails terminally with `InvalidMachineHostname` and claims nothing. See [Cloud images](#cloud-images-targetimagelayout-generic).
    **Resolve the image digest** (only when the spec has `targetImageDigestURL`). `ensureTargetImageDigest` runs next, also before any host is looked up or claimed. It fetches the checksum file, selects the entry for `targetImageURL`'s file name, writes `sha256:<hex>` to `status.targetImageDigest` and ends the pass, so the pin is persisted before the next pass claims a host. Nothing is fetched when `spec.targetImageDigest` is set, when `spec.providerID` is set (the host has been `Ready`), or when status already holds a pin made from the same URL. A URL that does not resolve sets `InfrastructureReady=False (WaitingForTargetImageDigest)` and requeues with a backoff of 30 seconds to 5 minutes, without claiming anything. See [Naming the digest by URL](#naming-the-digest-by-url-targetimagedigesturl).
3. **Find or claim a host.** `findAndClaimOrGetAssociatedHost` runs three lookups in order:
    1. If `Spec.ProviderID` is set (only once the host has reached `Ready`), `Get` the host directly by the encoded `<ns>/<name>` and return it if its claim names this machine.
    2. List PhysicalHosts in the namespace and return the one whose `Spec.ConsumerRef.Name` matches this Beskar7Machine — covers the window between claim and `ProviderID` assignment. Without this branch the controller would forget its own claim after the first reconcile (the host has transitioned to `InUse` so the next branch's `Available` filter skips it). The match also requires `ConsumerRef.Namespace` to be empty or equal to the host's own namespace (`resolveConsumerBeskar7Machine`), so a host claimed "by" a same-named machine in a different namespace is never mistaken for this machine's host.
    3. List `PhysicalHost` objects in the namespace filtered by the `status.state` field index for `Available` — and, when `hardwareRequirements.matchAt` is `Claim`, by a stored inspection report that meets the minimums (see [Matching hardware at claim](#matching-hardware-at-claim-hardwarerequirementsmatchat-claim)) — and by the machine's placement constraint: `spec.hostSelector` when set, ANDed with the label `topology.kubernetes.io/zone=<domain>` when CAPI has placed the owning `Machine` into a failure domain (`Machine.spec.failureDomain`; the same label `Beskar7Cluster` derives its failure domains from). The first host with no `ConsumerRef` is claimed via an optimistic-locking patch. Concurrent claims fail fast with `Conflict`; the loser requeues. If hosts are `Available` but none is in the Machine's failure domain, the condition `PhysicalHostAssociated=False` carries reason `NoMatchingPhysicalHost` (as opposed to `WaitingForPhysicalHost` for an empty inventory) and the machine requeues; it never claims a host outside its domain. Placement applies only to a fresh claim — lookups 1 and 2 return the host the machine already holds. A machine with a `ProviderID` never gets here: see [When the host of a provisioned machine is gone](#when-the-host-of-a-provisioned-machine-is-gone).

    See `controllers/beskar7machine_host.go:findAndClaimOrGetAssociatedHost`.
4. **Bootstrap data check.** `ensureBootstrapDataReady` runs only *after* a host is claimed, and only until the machine is provisioned (`spec.providerID` set): a serving node no longer needs the data, so deleting or changing the Secret later fails nothing. A host is taken from the pool regardless of whether the bootstrap Secret is ready yet.
    - Read `Machine.Spec.Bootstrap.DataSecretName`. If unset, mark `BootstrapDataReady=False (WaitingForBootstrapData)` and requeue. If set but the Secret is not found, mark `BootstrapDataReady=False (BootstrapDataUnavailable)` and mark the machine terminally failed (terminal). For a `Generic` machine, if the Secret's `format` key is set to anything but `cloud-config`, mark `BootstrapDataReady=False (BootstrapFormatUnsupported)` and fail the machine the same way.
    - Nothing is written to the host here. The bootstrap URL, `<--bootstrap-url-base>/api/v1/bootstrap/<ns>/<host>`, is computed by the host reconciler and published to `Status.Bootstrap.URL` with the credentials' hashes.
5. **Trigger inspection.** When the host transitions to `InUse`:
    - Open a Redfish client with the host's credentials.
    - `SetBootSourcePXE`.
    - Mint the per-host bearer token and boot nonce into the host's Secret (`<host>-bootstrap-token`), with their expiries and the name of this `Beskar7Machine` under `consumer`, in a single write. A credential is reused only when the Secret is already bound to this machine and holds it unexpired (the nonce also unconsumed); re-using avoids invalidating in-flight kernel cmdlines. A Secret bound to the host's previous machine always gets fresh credentials, so a token from one claim never opens the next. The write carries the Secret's `resourceVersion`, so a decision made from a stale cache fails with a conflict and is retried instead of replacing a newer mint. Nothing is written to the PhysicalHost for the credentials: the host reconciler mirrors the Secret into `Status.Bootstrap`, and the callback server reads the Secret itself. The plaintext is never logged. See `internal/auth/token.go`.
    - Boot the host: `SetPowerState(On)` if it is off, or a forced restart (`Reset`) if it is already on, since it is then running something else (an earlier run's inspector, which parks after a failure, or an OS) and only a fresh boot takes the PXE override. A host this controller has already booted for this claim is left alone: it keeps an in-memory record per host of the claim (machine name and UID) it booted the host for, and after a controller restart the host's pending `inspect` request serves the same purpose, provided it is the signed one this machine wrote under the credentials stored above (a hand-set `inspect` is not, and the host is restarted). A restart would otherwise interrupt the inspector booting, since the host stays `InUse` until the host reconciler applies the request and a pass can read it from a cache that has not yet seen the request. The credentials are minted first, so the host never boots without them and nothing but the next step can fail after the host is booting.
    - Patch the `inspection-request` annotation on the host with value `inspect`, together with its binding, signed with the credentials stored above, not with a second read of the Secret (see [PhysicalHost → Inspection requests](physicalhost.md#inspection-requests)). The host reconciler checks the binding and transitions to `Inspecting`. The patch is optimistic-locked and, because the host reconciler is mirroring the new credentials at the same moment, routinely conflicts; it is retried in the same pass with a fresh read (while the host is still claimed by this machine), since failing the pass would restart the booting host on the next one.

    If the host is in `Error` instead because it cannot reach its BMC, or because its credentials Secret does not authorise the BMC's address, the machine waits rather than failing and picks up here once the host is back at `InUse` — see [A BMC outage is not a terminal failure](#a-bmc-outage-is-not-a-terminal-failure).
6. **Wait for inspection.** While the host is `Inspecting`, monitor `Status.InspectionPhase`. If `Status.InspectionTimestamp` is older than the inspection timeout (default 10 minutes; override with the `--inspection-timeout` manager flag for slow-POST hardware), call `markTerminalFailure(InspectionTimedOut, ...)` and stop. Inspection timeout is terminal — the operator must investigate (likely an iPXE misconfiguration) and delete-and-recreate.
7. **Validate hardware.** (One pure function, shared with the claim-time filter.) When `Status.InspectionPhase == Complete`, sum CPU cores across `report.cpus[]`, parse memory across `report.memory[]` (using the `parseMemoryCapacityGB` helper for `GB`/`GiB`/`MB`/`MiB`/`TB`/`TiB` suffixes), sum disk size across `report.disks[]`, and count the devices in `report.pciDevices[]` that match each `pciDevices` entry. Then check the reported `targetDisk` against the `targetDisk` requirement, when there is one. If any of these is not met, call `markTerminalFailure(HardwareRequirementsNotMet, ...)`. Hardware-validation failures are terminal — the BMC's hardware does not change at runtime.
8. **Start deployment.** When validation passes, signal the host (`inspection-request: inspect-complete`, signed like `inspect`), which moves the host to `Deploying` and records `Status.DeployingTimestamp`. `/bootstrap` answers `404` until then (contract §4.3), and the inspector keeps polling it. Once it answers `200`, the inspector writes the digest-pinned image to the target disk, injects the bootstrap data, and reports `POST /provisioned`, or `POST /provision-failed` on a failure.
9. **Wait for deployment.** While the host is `Deploying`, the machine reports phase `Provisioning` and `InfrastructureReady=False` (`PhysicalHostNotReady`). If `Status.DeployingTimestamp` is older than the deployment timeout (default 20 minutes; override with the `--deployment-timeout` manager flag), call `markTerminalFailure(DeploymentTimedOut, ...)` and stop. A `/provision-failed` report puts the host in `Error` with the reported reason, and the machine fails with `DeploymentFailed`.
10. **Mark ready.** When the host's reconciler applies the bound `/provisioned` report, the host moves to `Ready`. The Beskar7Machine then sets `Spec.ProviderID = b7://<ns>/<name>`, sets `InfrastructureReady=True` (`Provisioned`), `Status.Ready=true`, and `Status.Initialization.Provisioned=true` (the CAPI v1beta2 contract field that CAPI core lifts into `Machine.status.initialization.infrastructureProvisioned` and uses to advance the parent Machine past `Pending`). On that first pass it also clears the host's boot override, and it cuts the host's callback token to 5 minutes.
11. **Link the Node (#297, opt-in).** Only when the manager runs with `--enable-node-provider-id` and the `Beskar7Cluster` sets `spec.setNodeProviderID: true`: until the owner `Machine` has `status.nodeRef`, the controller reads the workload cluster Node named after the `Machine` and, if its `spec.providerID` is empty, sets it to the machine's `ProviderID`. It never changes a non-empty value. See [ProviderID & Node association](#providerid--node-association).

### When the host of a provisioned machine is gone

When someone deletes the `PhysicalHost` of a machine that has a `ProviderID`, the server keeps running. The machine waits for that host with `PhysicalHostAssociated=False`, `WaitingForPhysicalHost`, and claims no other one. You can do one of two things:

- **Bring the host back.** Create the `PhysicalHost` again with the same name and its `spec.consumerRef`, for example from a [backup](deployment-best-practices.md#1-backup-and-recovery). A host claimed through a pool also needs its `spec.consumerPool`. The host is then `Ready` again, and its server is not restarted. **Without the `consumerRef` it counts as a free host**: another machine can claim it, or [cleaning](physicalhost.md#disk-cleaning-on-release) can wipe its disks, while the old node still runs.
- **Give up on the host.** Delete the machine, and power off the server yourself. The controller cannot do it, since it reaches the BMC only through the `PhysicalHost`.

## Conditions

Every condition is a native `metav1.Condition` (`status.conditions[]`: `type`, `status`, `reason`, `message`, `lastTransitionTime`, `observedGeneration`) — there is no `severity` field, and a `True` condition carries a `reason` too.

`Ready` is the **summary** condition: the controller computes it every reconcile from the other three (worst status wins), it is not itself hand-set. It is also the condition Cluster API mirrors into the owning `Machine`'s own `InfrastructureReady` condition — a same-named-but-different condition on a different object than this resource's own `InfrastructureReady` row below. See [API Reference → Conditions and the CAPI mirror](api-reference.md#conditions-and-the-capi-mirror).

| Type | Meaning | True reason | Other reasons |
|---|---|---|---|
| `Ready` | Summary of the three rows below. | Derived from the summarized conditions. | Same, `False`/`Unknown`. |
| `InfrastructureReady` | True once the host reaches `Ready` (the inspector's provisioned callback was received) and `ProviderID` is set. | `Provisioned` | `PhysicalHostNotReady` (a host is claimed and not provisioned yet: set from the claim on, through inspection and deployment, so `Ready` never reads `True` early); `WaitingForBMC` (the host cannot reach its BMC, or its credentials Secret does not authorise the BMC's address (`CredentialsNotAuthorized`), not terminal, see [below](#a-bmc-outage-is-not-a-terminal-failure)); `WaitingForTargetImageDigest` (the machine names its digest by `targetImageDigestURL` and the file does not resolve yet: no host is claimed, the controller retries every 30 seconds to 5 minutes, not terminal, see [Naming the digest by URL](#naming-the-digest-by-url-targetimagedigesturl)); `WaitingForNetworkData` (the claimed host names a network data Secret that cannot be served yet: the host is not booted, not terminal, see [API Reference → PhysicalHost spec](api-reference.md#specnetworkdatasecretref)); `WaitingForBootHook` (the claimed host carries a `pre-boot.hook.beskar7.infrastructure.cluster.x-k8s.io/` annotation: the host is not booted until its owners remove it, not terminal, see [PhysicalHost → Holding a boot](physicalhost.md#holding-a-boot)); `WaitingForHostAdoption` (after a `clusterctl move`, the host the machine's `providerID` names is still `InUse` and has not reasserted `Ready`; not terminal, rechecked every 30 seconds); `BootstrapCredentialsConflict` (a Secret the host does not own sits under its `<host>-bootstrap-token` name; not terminal, delete it and the next pass creates the host's own); terminal, see [Terminal failures](#terminal-failures). |
| `PhysicalHostAssociated` | A host has been claimed. | `PhysicalHostAssociated` | `WaitingForPhysicalHost`, `NoMatchingPhysicalHost`, `PhysicalHostAssociationFailed`, `InvalidHostSelector` (terminal), `PoolNotAvailable` (`poolRef` names a pool that does not exist, is deleting, or does not grant this namespace, or the manager runs without `--enable-host-pools`; not terminal, retried every minute). |
| `BootstrapDataReady` | `Machine.Spec.Bootstrap.DataSecretName` is set and the URL has been signalled. | `BootstrapDataReady` | `WaitingForBootstrapData`, `BootstrapDataUnavailable` (terminal), `BootstrapFormatUnsupported` (terminal). |
| `Paused` | Maintained by `sigs.k8s.io/cluster-api/util/paused`. See [Paused](#paused). | `Paused` | `NotPaused`. |
| `PoolClaimValid` | The host the machine claimed through its `poolRef` is still in the pool and the pool still grants this namespace. Set only on a machine with `poolRef` that holds a host in another namespace. **Not** part of the `Ready` summary. | `PoolClaimValid` | `PoolGrantRevoked` (the host stays claimed and powered, but is not booted again and its callbacks are refused; nothing is released automatically). See [PhysicalHostPool](physicalhostpool.md). |
| `NodeProviderIDReady` | The workload cluster Node named after the owner `Machine` carries this machine's `ProviderID`. Written only when the `Beskar7Cluster` opted in (`spec.setNodeProviderID`) and the host is `Ready`; turning the switch off removes it. **Not** part of the `Ready` summary: the Node joins after the infrastructure is ready. | `NodeProviderIDSet` | `NodeNotFound` (no such Node yet, normal while the host boots and joins; checked every 15 seconds); `NodeProviderIDMismatch` (the Node has a different, non-empty `providerID`, which the API server does not let anyone change; the message names both values; checked every 5 minutes); `WorkloadClusterUnreachable` (no client for the workload cluster yet, for example while its control plane comes up; checked every 30 seconds). None is terminal. |

There is no `MachineProvisioned` condition — it was declared but never set by any reconciler and has been removed from the API. Use `Ready` (backed by `Status.Ready` and `Status.Initialization.Provisioned`) as the provisioned signal.

## Paused

`paused.EnsurePausedCondition` (`sigs.k8s.io/cluster-api/util/paused`) runs before every reconcile, including deletion, and pauses when either is true:

- **`Cluster.spec.paused`** — the CAPI `Cluster`'s own spec field. This is what `clusterctl move` sets on the source cluster before moving objects and clears on the target afterwards.
- **The `cluster.x-k8s.io/paused` annotation on this `Beskar7Machine`.**

It does **not** check the annotation on the owning `Cluster` object — only `Cluster.spec.paused` and the annotation on this object. If you were previously pausing by annotating the `Cluster` directly, switch to `Cluster.spec.paused` (or annotate the `Beskar7Machine` itself); the old pattern stopped working when this controller moved off its own hand-rolled `isClusterPaused` check. See [Upgrading](upgrading.md).

While paused, the reconciler returns immediately — a `Beskar7Machine` with a `DeletionTimestamp` does not finish deleting until it is unpaused.

## Terminal failures

A terminal failure is `status.phase: Failed`, `status.ready: false`, and the `InfrastructureReady` condition `False` with the reason below and a message describing the specific cause. `Ready` (the summary) goes `False` too. Once `status.phase` reads `Failed` (`isTerminallyFailed`), the controller stops reconciling that machine — it will never be healed by a later state change; only deletion is still handled, and the cut of the host's callback token ([below](#a-failed-machines-callback-token-is-cut)). Cluster API mirrors `Ready` into the owning `Machine`'s own `InfrastructureReady` condition, which a `MachineHealthCheck`'s `unhealthyMachineConditions` can key on — see [Remediating with a `MachineHealthCheck`](#remediating-with-a-machinehealthcheck) for how, and why its timeout must outlast provisioning. There is no `status.failureReason` / `status.failureMessage` any more, and `MachineHealthCheck` on Cluster API v1.11+ does not read those fields even when present on other providers.

| Reason | Trigger |
|---|---|
| `BootstrapDataUnavailable` | The Secret named by `Machine.Spec.Bootstrap.DataSecretName` does not exist. Checked only until the machine is provisioned. |
| `InspectorContractUnsupported` | The inspection report declared no `contractVersion`, or one too old for the machine: below `v5` for `targetImageLayout: Generic`, below `v5.3` for an `oci://` `targetImageURL`, or below `v5.4` for a [`targetDisk` requirement](#target-disk-requirement) when it picked a disk that does not fit and another one does. That inspector cannot deploy it, so the host is not deployed and `/bootstrap` never answers for the run. Upgrade the inspector image (`inspectionImageURL`). |
| `BootstrapFormatUnsupported` | A `targetImageLayout: Generic` machine's bootstrap data Secret has a `format` key naming something other than `cloud-config` (for example `ignition`), which the config drive cannot place. Checked only until the machine is provisioned. `Kairos` machines are not checked. |
| `InvalidMachineHostname` | A `targetImageLayout: Generic` machine's owner `Machine` name is not a single DNS label (lowercase alphanumerics and `-`, at most 63 bytes, no dots), so it cannot be the host's `local-hostname`. Raised before any host is claimed. Rename the `Machine` (for example the `MachineDeployment`) and roll it. |
| `HardwareRequirementsNotMet` | Inspection report falls below `hardwareRequirements` (CPU, memory, disk, PCI devices, or target disk). |
| `InvalidHostSelector` | `spec.hostSelector` cannot be parsed (for example an unknown `matchExpressions` operator). It can never match; fix the template and roll the machine. |
| `InspectionTimedOut` | No inspection report received within the inspection timeout (default 10 min; `--inspection-timeout` flag). |
| `InspectionFailed` | The claimed `PhysicalHost` has `Status.InspectionPhase = Failed`. No controller writes that value today, so a failed inspection ends as `InspectionTimedOut` instead. Check the host's `Status` and serial console. |
| `DeploymentTimedOut` | The host stayed in `Deploying` (OS image write) longer than the deployment timeout (default 20 min; `--deployment-timeout` flag). |
| `DeploymentFailed` | The inspector explicitly reported a deploy failure via `POST /api/v1/provision-failed` (contract v4.1) — image fetch, digest verify, disk write, or `COS_OEM` inject failed. |
| `PhysicalHostError` | The claimed `PhysicalHost` entered `StateError` for a Redfish/BMC-level reason that needs a change to clear — missing or refused credentials, a certificate the client rejects, a malformed address, a BMC with no `ComputerSystem`, the `insecureSkipVerify`/CA-bundle conflict — rather than a reported deploy failure. Only before inspection, while the host is still `InUse`: the same fault on a host already `Inspecting`, `Deploying` or `Ready` leaves both the host's state and the machine alone. An unreachable BMC is not one of these, and neither is a credentials Secret that does not authorise the BMC's address; see below. |

To recover, delete the Beskar7Machine (and its owner `Machine`); the host returns to `Available` and a fresh attempt can be made.

### A failed machine's callback token is cut

A failed machine keeps its host claimed until it is deleted, and the per-host bearer token in `<host>-bootstrap-token` would keep authenticating the inspector's callbacks for the rest of its mint lifetime, up to an hour. So the first reconcile after the failure is recorded brings the token's expiry forward to 5 minutes later (`auth.TokenReadyGrace`), the same grace the token gets when the host reaches `Ready`. The grace covers the inspector's retries of a `POST /provision-failed` whose `202` was lost; a callback after it gets the opaque `401`. During the grace the token opens only `/provisioned` and `/provision-failed`: the inspection report, `/bootstrap` and `/network-data` answer `401` at once, so an inspector that comes back late cannot install a machine that has already failed. The Secret records that in `run-ended-token-hash`. Nothing else in it changes, the expiry is never extended, and the Secret is written once: a machine that stays failed is not written again. A failure recorded before an upgrade is cut on the first reconcile of the new manager.

The cut is not made while the host is in an `Error` about its BMC rather than one the run reported (the inspector's `/provision-failed`, or the inspection timeout): the inspector does not need the BMC, and a `/provisioned` report is still honoured on such a host and authenticates with the token. It is made once the host leaves that `Error`. A Secret that is bound to another machine, or to an earlier machine of the same name, or that the host does not own, is left alone. If the write fails the reconcile returns the error and retries; the machine stays failed.

### A BMC outage is not a terminal failure

A BMC that cannot be reached at the network level — a refused or reset connection, no route, a DNS failure, a timeout, a 502/503/504 from a BMC that is still starting — is a fact about the world rather than about the machine, and it usually clears by itself. The `PhysicalHost` reports it as `RedfishConnectionReady=False` with reason `BMCUnreachable` (the only reason it sets for this class) and retries every 15 seconds. What the Beskar7Machine does depends on how far provisioning got:

- **Before inspection** (the host was `InUse`): the host goes to `Error`, and the machine waits with `InfrastructureReady=False`, reason `WaitingForBMC`, a message quoting the host's error, and its phase unchanged. It is re-checked every 30 seconds and at once whenever the host changes, and once the host is back at `InUse` it triggers inspection as if nothing had happened, with the reason back at `PhysicalHostNotReady`. If the machine had already powered the host on into the inspector when the outage began, the host goes to `Inspecting` instead and publishes the bearer token and boot nonce the inspector needs, and the machine follows it as below.
- **Inspecting, Deploying or Ready**: the host keeps its state (the inspector and the installed OS do not need the BMC), and only its condition reports the outage. Provisioning goes on without the BMC: the host reads the inspection report, applies the machine's `inspect-complete` and the inspector's `/provisioned` or `/provision-failed` report, so a host that is inspected and deployed during the outage provisions its machine during it (with an inspector of contract v5.2 or later, the host then waits in `Deploying` for the BMC to power it on, and the machine waits with it), and a deployment reported failed fails the machine with `DeploymentFailed` at once. A machine provisioned this way skips its best-effort clear of the one-time boot override, which needs the BMC. A provisioned machine stays `Ready`. The inspection and deployment timeouts keep running meanwhile, and fire only if the inspector itself stops reporting.
- **After the run failed** (the inspector's `/provision-failed` report, or an inspection timeout): the host keeps the run's `Error` and message through the outage, so the machine fails with `DeploymentFailed` or `InspectionTimedOut` rather than waiting.

Credentials the host may not use are handled the same way. When its credentials Secret does not authorise the BMC's address — no `beskar7.infrastructure.cluster.x-k8s.io/bmc-addresses` annotation, an annotation that does not list the address, or an `http://` or `insecureSkipVerify: true` connection without `bmc-insecure-transport: "true"` — the host sends nothing to the BMC and reports `RedfishConnectionReady=False` with reason `CredentialsNotAuthorized`. The machine waits with `WaitingForBMC` before inspection and carries on from `Inspecting`, `Deploying` or `Ready`, exactly as above. Unlike an outage, this does not clear by itself: annotating the Secret recovers the host at once, through its Secret watch, and nothing is reprovisioned. See [PhysicalHost → Binding the credentials to their BMC](physicalhost.md#binding-the-credentials-to-their-bmc).

`WaitingForBMC` is not terminal, but it is still `InfrastructureReady=False`, and so is the `Ready` summary Cluster API mirrors onto the owning `Machine`. A `MachineHealthCheck` sees only that status and how long it has held — not the reason — so the outage counts against its timeouts like any other part of provisioning. The [recommended ones](#remediating-with-a-machinehealthcheck) wait it out as long as the machine still finishes provisioning within `nodeStartupTimeoutSeconds`, and replace it after that, which costs the host nothing: the machine had not started inspection, so it has written nothing to the disk. With `timeoutSeconds: 0` on the `InfrastructureReady` check the waiting machine is replaced at once.

### Remediating with a `MachineHealthCheck`

Beskar7 never retries a failed machine itself ([inspector contract §12](inspector-contract.md#12-retry-policy)); replacing one is a `MachineHealthCheck`'s decision, and [`examples/machinehealthcheck.yaml`](../examples/machinehealthcheck.yaml) is the recommended one. The check can notice a Beskar7 machine in two ways, and neither shows it the reason:

- **An `unhealthyMachineConditions` entry on `InfrastructureReady`** reads the owning `Machine`'s condition, which Cluster API mirrors from this resource's `Ready` summary, by its status and how long it has held it. A Beskar7Machine does not report `Ready=True` until its host is provisioned. Until then it reports `False`: while it waits for its image digest (`WaitingForTargetImageDigest`), for a free host (`WaitingForPhysicalHost`, `NoMatchingPhysicalHost`) or for bootstrap data (`WaitingForBootstrapData`), while its host is inspected and deployed (`PhysicalHostNotReady`), and while it waits out a BMC outage (`WaitingForBMC`). A terminal failure is `False` too. Cluster API sets the `Machine`'s condition `False` as soon as the `Machine` exists, so this clock runs from the `Machine`'s creation through all of provisioning.
- **`nodeStartupTimeoutSeconds`** replaces a `Machine` that still has no Node after the timeout, counted from the latest of the `Machine`'s creation, the control plane's initialisation and the `Machine`'s `InfrastructureReady` turning `True`. Until the host is provisioned that is the `Machine`'s creation, or the control plane's initialisation for a worker created together with its cluster, so this clock runs during provisioning as well, not only after it. Cluster API defaults it to 600 seconds, which replaces machines that are still deploying.

Beskar7 bounds its own part: inspection may take `--inspection-timeout` (10 minutes by default) and deployment `--deployment-timeout` (20 minutes), after which the machine fails terminally. Nothing bounds a wait for a free host, for bootstrap data, or for a BMC to come back. The recommended values follow from that:

| Check | Recommended | Why |
|---|---|---|
| `nodeStartupTimeoutSeconds` | `2700` (45 min) | `--inspection-timeout` + `--deployment-timeout` + 15 minutes for waiting before inspection and, once the host is provisioned, for the Node to register (2–3 minutes observed on real hardware). |
| `unhealthyMachineConditions`: `InfrastructureReady` `False` | `5400` (90 min) | Twice the above. This clock starts at the `Machine`'s creation, and a worker created together with its cluster waits for its bootstrap data through the control plane's own provisioning run before its own begins. |

Raise both whenever you raise either flag. What they mean in practice:

- **A machine that fails while provisioning** never gets a Node, so `nodeStartupTimeoutSeconds` replaces it 45 minutes after it could start, however early it failed. The check cannot tell a failure from a slow run any sooner.
- **A machine that fails after its Node joined** is left to the `InfrastructureReady` check, 90 minutes later; a failed machine never recovers, so the check replaces it even if its Node is still serving. A BMC fault does not fail it: a provisioned host whose BMC credentials, certificate or connection break stays `Ready`, and only its `RedfishConnectionReady` condition reports the fault (see [Terminal failures](#terminal-failures)). Leave the check out, or annotate the `Machine` with `cluster.x-k8s.io/skip-remediation`, if you would rather make that call by hand.
- **A wait that outlasts the timeouts** gets the machine replaced. Before its host is provisioned that costs the hardware nothing — a machine waiting for a host holds none, one waiting for its BMC has not started inspection, and a host part-way through deployment was being overwritten anyway — but the replacement starts over. A pool with more replicas than free hosts is replaced over and over; size it to the inventory. Once more than 40% of the pool is unhealthy, the example's `triggerIf` holds back remediation for the whole pool.
- **A pre-boot hook on the claimed host** ([PhysicalHost → Holding a boot](physicalhost.md#holding-a-boot)) holds the machine before `InfrastructureReady` is `True`, so the hold counts against `nodeStartupTimeoutSeconds`. Size it for provisioning plus the longest hold you expect.
- **`timeoutSeconds: 0`** on the `InfrastructureReady` check replaces every machine the first time the check sees it, before it can finish provisioning.

## Deletion

`reconcileDelete` runs:

1. Locate the claimed host. **`ConsumerRef` ownership is the source of truth**, not `ProviderID`: a machine deleted before inspection completes holds a claimed host but has no `ProviderID` yet, so a ProviderID-only lookup would miss it and strand the host (#107). `ProviderID`, when set and parseable, is used as a fast-path `Get` to avoid a list in the common provisioned case; when it is unset, malformed, or points at a host this machine does not own, the controller scans the namespace for a `PhysicalHost` whose `Spec.ConsumerRef.Name` matches and whose `ConsumerRef.Namespace` is empty or equal to that host's own namespace (a same-named machine claiming a host in a different namespace does not match; a machine with `poolRef` finds its pool claims through the pool). Once found:
    - Best-effort: open the Redfish client and call `ClearBootSourceOverride`, then power the host off: gracefully (`SetPowerState(Off)`) when it is `Ready` or otherwise not mid-run, and forced (`ForcePowerOff`) when it is `Inspecting`, `Deploying` or `Error`. A host released mid-run is running the inspector, which has nothing that acts on the ACPI power button a graceful shutdown presses, so it would stay on. A forced power-off is followed by the release at once.
    - **A graceful shutdown is confirmed before the host is released.** It is only a request: a host released soon after its OS booted can lose it, because the guest is not handling ACPI yet, and the host would then stay on indefinitely. A kubelet on a host that stays on can register a Node into the cluster the `Machine` was just removed from. When the BMC accepts the request and the host is not yet `Off`, the controller records the time in the `infrastructure.cluster.x-k8s.io/release-power-off-requested-at` annotation on the `Beskar7Machine`, keeps the finalizer and the host's claim, and reads the power state every 5 seconds. The host is released when it reads `Off`. If it is still on 90 seconds after the request, the controller sends `ForcePowerOff` once and releases the host. A manager restart does not restart the 90 seconds: they are measured from the annotation.
    - A host that is `Ready` therefore takes as long to release as its OS takes to shut down, and at most about 90 seconds more than before when it ignores the request. The `Machine`'s deletion waits for that.
    - All errors are logged and swallowed, and none fails the machine, so a dead BMC cannot strand the finalizer. An error before the BMC has accepted the shutdown request releases the host at once, as it always has. Once the request is accepted, an unreachable BMC or a refused `ForcePowerOff` is retried every 5 seconds until 30 seconds past the 90. Then the BMC is asked one last time, also when the manager was down for all of that time, and the host is released; if it was not confirmed off, a log line says so. A credentials Secret that does not authorise the host's address skips both calls, and ends a wait that is already under way; nothing is sent to the BMC.
    - A machine deleted right when Beskar7 powers its host on into the installed OS (`InstalledOSBooted=False`, `BootingInstalledOS`) waits until that is done, usually a second or two, and then releases the host as above. It waits at most 2 minutes, so a dead BMC does not hold it up. They start at the first look at the host after the deletion, and start over when the manager restarts, since the restarted manager powers the host on itself.
    - Patch `ConsumerRef = nil` on the host with optimistic locking. The claim is cleared only after the steps above, so no other machine can claim the host, and boot it, while a force-off for this one is still to come.
2. Remove the finalizer (`beskar7machine.infrastructure.cluster.x-k8s.io`).

A paused `Cluster`, or the `cluster.x-k8s.io/paused` annotation on the `Beskar7Machine`, suspends all of this like any other reconciliation; the 90 seconds keep running meanwhile, so the first pass after the resume forces off a host that is still on.

The `infrastructure.cluster.x-k8s.io/force-release: "true"` annotation skips the Redfish steps entirely, and ends a wait that is already under way. Use only when the BMC is permanently unreachable.

## ProviderID format

The provider ID is `b7://<namespace>/<name>`, where `<name>` is the **PhysicalHost** name (the controller builds it from `providerID(physicalHost.Namespace, physicalHost.Name)`). The parser uses `strings.CutPrefix` + `strings.SplitN(rest, "/", 2)` and rejects empty segments and multi-segment names. See `controllers/node_provider_id.go:parseProviderID`.

## ProviderID & Node association

Setting `Beskar7Machine.Spec.ProviderID` marks the **infrastructure** ready, which advances the CAPI `Machine` to `Provisioned`. It does **not**, on its own, advance the Machine to `Running`. CAPI reaches `Running` only after it associates the Machine with a Kubernetes Node, and it does that by matching the Machine's `spec.providerID` against the Node's `spec.providerID` — **the two must be exactly equal**.

### The controller sets it (opt-in)

Since #297 the controller can link the Node itself, so most images need no providerID glue. It is **off by default**: turn it on per cluster on the `Beskar7Cluster` (or on the `Beskar7ClusterTemplate` of a `ClusterClass`):

```yaml
apiVersion: infrastructure.cluster.x-k8s.io/v1beta2
kind: Beskar7Cluster
spec:
  setNodeProviderID: true
```

The operator has to allow it first: the manager flag `--enable-node-provider-id` (Helm: `nodeProviderID.enabled`) is off by default, and without it the manager never connects to a workload cluster, writes no annotation, and removes any `NodeProviderIDReady` condition left from when it was on. Read [Security, control 12](security/README.md#12-setting-nodespecproviderid-on-workload-clusters---enable-node-provider-id-297) before turning it on.

The `Beskar7Cluster` controller mirrors the switch onto the owner `Cluster` as the annotation `beskar7.infrastructure.cluster.x-k8s.io/set-node-provider-id: "true"`, and removes it when the switch is off. The annotation only wakes the ClusterCache up: Cluster API's ClusterCache only connects to a `Cluster` whose `infrastructureRef` names a `Beskar7Cluster` with `spec.setNodeProviderID: true`, and an annotation set by hand does not count, so the manager never reads the kubeconfig of, or health-checks, any other cluster, including clusters of other infrastructure providers on the same management cluster. Flipping the switch on a running cluster takes effect without a restart, and flipping it off disconnects and removes the `NodeProviderIDReady` condition.

A separate controller does this, with its own queue and `--max-concurrent-reconciles` workers, so a slow workload API server never holds the workers that claim, power and release hosts. Each call to a workload API server has a 5 second deadline. Once the host is `Ready`, and until the owner `Machine` has a `nodeRef`, it reads the workload cluster Node **named after the `Machine`** and:

- the Node's `spec.providerID` is empty: it patches it to `b7://<namespace>/<host-name>`. The API server allows setting it once while empty, so this works on any image whose kubelet registers without `--provider-id` (kubeadm does, unless told otherwise);
- it is already equal: nothing to do;
- it is anything else: it does not touch it and reports `NodeProviderIDReady=False (NodeProviderIDMismatch)`, with both values in the message.

Progress shows on the `NodeProviderIDReady` condition (see [Conditions](#conditions)). The controller reaches the workload cluster through Cluster API's ClusterCache, with the `<cluster>-kubeconfig` Secret, which is the admin kubeconfig. Nothing narrows those credentials: that the controller only gets Nodes and patches `spec.providerID` is a property of its code, not of its access. On the management cluster the manager needs `patch` on `clusters` to maintain the annotation.

Two limits:

- **The Node must be named after the `Machine`.** Kubeadm-based bootstrap providers set `nodeRegistration.name` to it. A distro that names the Node after the hostname (k3s, k0s on Kairos by default) never matches, and its machine shows `NodeNotFound` until one of the image-side routes below sets the providerID and Cluster API links the Node.
- **k3s registers `k3s://<hostname>` by default**, which cannot be changed afterwards. Its machines need the k3s route below, or they show `NodeProviderIDMismatch`.

### Setting it on the node

The routes below set the providerID on the node itself, before or as it registers. They are the default, and still needed with the switch on where the controller cannot help (see the limits above); they are harmless alongside it: a Node that already carries the right value is left alone. A kubelet left to its defaults registers either nothing or a ProviderID that does **not** match `b7://...` (k3s, for example, uses `k3s://<hostname>`), so tell it the value Beskar7 assigns:

```
b7://<namespace>/<physicalhost-name>
```

For a hand-authored Machine you set this in the **per-machine bootstrap config** (the `#cloud-config` / `KubeadmConfig` referenced by `Machine.Spec.Bootstrap.DataSecretName`), because the value is only known once you know which PhysicalHost the Machine uses. For **templated pools**, where you cannot know it in advance, see [Templated pools](#templated-pools-the-per-host-value-from-a-shared-template) below.

**k3s** (proven path — see [`examples/kairos-k3s-node.yaml`](../examples/kairos-k3s-node.yaml)):

```yaml
k3s:
  enabled: true
  args:
    - "--kubelet-arg=provider-id=b7://<namespace>/<host-name>"
```

**kubeadm** (CAPI `KubeadmConfig` / `KubeadmConfigTemplate`):

```yaml
initConfiguration:    # use joinConfiguration for worker / secondary control-plane nodes
  nodeRegistration:
    kubeletExtraArgs:
      provider-id: "b7://<namespace>/<host-name>"
```

### Templated pools: the per-host value from a shared template

Both snippets above hard-code one host, which is fine for a hand-authored Machine but impossible
from a shared `Beskar7MachineTemplate` — the template has no idea which `PhysicalHost` a replica
will claim. Since **contract v4.2** the inspector writes the correct per-host value to
**`/oem/beskar7/provider-id`** during provisioning, and a small **image-side** stage turns it into
the kubelet flag. The stage is host-independent, so one image and one template serve every replica:
[`examples/kairos-providerid-stage.yaml`](../examples/kairos-providerid-stage.yaml) for k3s,
[`examples/kairos-k0s-providerid-stage.yaml`](../examples/kairos-k0s-providerid-stage.yaml) for k0s.
[Building a target image](building-images.md) shows how to bake them into `COS_OEM`.

Two constraints, both of which fail silently if ignored:

- **The stage must be a yip config in the image's `/oem`, not a `#cloud-config` `stages:` block in
  the bootstrap Secret.** Kairos honors a `#cloud-config` file's top-level keys but ignores its
  `stages:`, processing it as `'<file>.0'` with `commands: 0` and logging nothing that reads as an
  error. A yip config (top-level `name:` plus `stages:`) executes.
- **It must run before the distro first starts.** `Node.spec.providerID` is immutable after the
  node registers; a node that joins without the flag keeps the distro default and must be
  re-provisioned rather than fixed in place.

Verified end to end on Kairos v4.1.2 (hadron) with k3s v1.34.8: `Node.spec.providerID` came up as
`b7://<namespace>/<host>`, and CAPI advanced the Machine past `Provisioned`.

**k0s** (proven path — [`examples/kairos-k0s-providerid-stage.yaml`](../examples/kairos-k0s-providerid-stage.yaml)):
there is no working kubelet-flag route on k0s. The Kairos k0s provider drops `--kubelet-extra-args`
when it turns `k0s.args` into the systemd override, so the k0s stage patches `Node.spec.providerID`
from `/oem/beskar7/provider-id` right after the node registers — permitted, because immutability
only guards a non-empty value.

The stage picks the kubeconfig the node actually has, and that detail decides whether workers work
at all. `k0s kubectl` with no argument resolves `/var/lib/k0s/pki/admin.conf`, which only a
**controller** ever has; a **worker** has `/var/lib/k0s/kubelet.conf` and nothing else. Those
kubelet credentials are sufficient, because the Node authorizer and `NodeRestriction` let a kubelet
set its *own* `providerID` while it is still empty. An earlier version of the stage assumed the
admin kubeconfig, so on a worker every poll failed, it gave up after 300s with
`node <name> never registered within 300s`, and the Node came up `Ready` with no `providerID` — its
Machine then stalled at `Provisioned` with no `nodeRef` while the control planes were fine.

A k0s image also needs
[`examples/kairos-k0s-start-gate.yaml`](../examples/kairos-k0s-start-gate.yaml): not for the
ProviderID, but because without it a k0s control plane does not form on beskar7 at all
([Building a target image → k0s: the start gate](building-images.md#k0s-the-start-gate)).

Verified on the libvirt + sushy-tools lab with Kairos v4.1.2 + k0s v1.34.8+k0s.0 and cluster-api-provider-kairos:
three control planes registered `b7://<namespace>/<host>` and reached `Running`, and a worker
rolled onto the fixed stage logged `beskar7: set providerID=b7://<ns>/<host> on node <name>` on a
node with **no** `admin.conf`, then reached `Running` with its `nodeRef` — no manual patch.

**Plain kubelet / other distros:** set the kubelet `--provider-id` flag to the same value via your
distro's kubelet-args mechanism, before the kubelet first registers.

If neither the controller nor the node sets it, the node still comes up and is `Ready`, but the CAPI `Machine` stays at `Provisioned` and never reaches `Running` (the Node is never bound). See [Troubleshooting → CAPI Machine stuck at Provisioned](troubleshooting.md#12-capi-machine-stuck-at-provisioned-never-reaches-running-node-not-associated).

> **Scaled deployments:** hand-authoring the value works when you author the per-machine bootstrap config and therefore know which PhysicalHost the Machine will use (a single node, or hosts pinned to specific machines). A templated `MachineDeployment` or a multi-replica control plane cannot pin a per-host ProviderID in one shared template — that is what the image-side stages above are for.

## Disk capacity requirement

`spec.hardwareRequirements.minDiskGB` checks the sum of `sizeGB` across every
disk in the inspection report. For example, two 100 GB disks satisfy
`minDiskGB: 150`, even though neither disk can hold a 150 GB image. The inspector
writes the image to one disk; this field does not check the capacity of that
target disk. To ask for its size, use the [target disk requirement](#target-disk-requirement).

## Target disk requirement

*From v0.18.0.* `spec.hardwareRequirements.targetDisk` describes the disk the image is written to. The inspector takes
the smallest eligible disk that meets every field you set. One `Beskar7MachineTemplate` can then serve hosts whose disks
have different names, which a `targetDisk` pin cannot do.

```yaml
spec:
  hardwareRequirements:
    matchAt: Claim           # optional: claim only a host that has such a disk
    targetDisk:
      minSizeGB: 400
      maxSizeGB: 2000
      type: NVMe             # HDD, SSD or NVMe
      model: "ACME SSD*"     # * is the only wildcard
```

- Set at least one field. Copy the values from `status.inspectionReport.disks[]` of a `PhysicalHost`: Beskar7 compares
  against those, and the kernel cuts the model of some SATA and SAS disks to 16 characters.
- `minSizeGB` and `maxSizeGB` are inclusive and in decimal GB, rounded down, so a "2 TB" disk is 2000.
- `model` must match the whole model, case included. `*` stands for any run of characters.
- `type` is unreliable for a RAID volume, so use the size or the model there.
- If several disks of the same size match, the inspector takes the first by kernel name. That order can change between
  boots.
- `spec.targetDisk` names one exact disk. The API server refuses a machine that sets both.

The controller checks the disk the inspector picked before anything is written. If it does not fit, the machine fails
for good and the disk is not touched:

| Reason | Meaning |
|---|---|
| `HardwareRequirementsNotMet` | No disk fits, or the inspector reported no target disk. In the second case its log on the host's console has the reason. |
| `InspectorContractUnsupported` | A disk fits, but the inspector is older than contract `v5.4` and picked another one. Upgrade the inspector image. |

An older inspector always takes the smallest eligible disk. If that disk fits, the machine is installed as usual.

**Check your callback CA.** The requirement takes up to 297 bytes of the 2047 the kernel keeps of its command line, and
the callback CA takes most of the rest. With an RSA 2048 CA, the default certificate included, `/boot` then usually sends
the CA in a shorter form, which needs an inspector at contract `v5.5` or later. An RSA 4096 CA does not fit. See
[Keep the callback CA small](ipxe-setup.md#keep-the-callback-ca-small).

## PCI device requirement

*From v0.17.0.* `spec.hardwareRequirements.pciDevices` asks for PCI devices, such as GPUs or DPUs, by the raw IDs in the
inspection report. It needs an inspector at contract `v5.1` or later.

```yaml
spec:
  hardwareRequirements:
    pciDevices:
      - vendorID: "10de"     # NVIDIA
        classCode: "0302"    # 3D controllers, any programming interface
        minCount: 2
      - vendorID: "15b3"     # Mellanox
        deviceID: "101d"     # ConnectX-6 Dx
        minCount: 1
```

- A device counts for an entry when it matches every field the entry sets. `vendorID` and `deviceID` match exactly;
  `classCode` is a prefix of 2, 4 or 6 digits. All are lower-case hex without `0x`; quote them, since YAML reads
  `0302` as a number.
- Every entry must be met. Entries are counted apart, so one device can count towards several.
- The report lists PCI functions, not cards. A GPU often has an audio function with the same vendor ID, and a two-port
  NIC has two functions, so set `classCode` or `deviceID` too, not only `vendorID`. SR-IOV virtual functions count.
- `lspci -nn` on a host prints the class, vendor and device IDs.

A report that lists no PCI devices fails every entry with `report lists no PCI devices`, because it says nothing about
the hardware: the inspector is older than `v5.1`, could not read the devices, or sent a list that breaks the contract.
In the last case the message adds why the list was discarded, and so does
`PhysicalHost.status.inspectionReport.pciDevicesError`.

The same report also sets readable GPU labels on the host (for example `pci.beskar7.infrastructure.cluster.x-k8s.io/nvidia-h100: "2"`),
so `hostSelector` can use `operator: Exists` instead of raw IDs. See [PhysicalHost PCI device labels](physicalhost.md#pci-device-labels).

## Example

```yaml
apiVersion: infrastructure.cluster.x-k8s.io/v1beta2
kind: Beskar7Machine
metadata:
  name: control-plane-01
  namespace: default
  labels:
    cluster.x-k8s.io/cluster-name: production-cluster
    cluster.x-k8s.io/control-plane: "true"
spec:
  inspectionImageURL: "https://boot-server.local/inspector"
  targetImageURL:     "http://boot-server.local/images/kairos-alpine-v2.8.1.raw"
  targetImageDigest:  "sha256:0000000000000000000000000000000000000000000000000000000000000000"
  hardwareRequirements:
    minCPUCores: 4
    minMemoryGB: 16
    minDiskGB:   100
```

## Print columns

`kubectl get beskar7machine` shows `Cluster`, `Machine`, `Phase`, and `Age`.

## See also

- [API Reference: Beskar7Machine](api-reference.md#beskar7machine)
- [State Management](state-management.md)
- [Architecture](architecture.md)
- [Beskar7MachineTemplate](beskar7machinetemplate.md)
- [Troubleshooting](troubleshooting.md)
