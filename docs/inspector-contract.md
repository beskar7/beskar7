# Beskar7 Controller ↔ Inspector Contract

**Contract version: `v5.5`**

> The wire contract was **frozen** as of `v0.4.0`. Within a major line, changes
> MUST be additive and backward-compatible, as specified in
> [§14 Backward-compatibility policy](#14-backward-compatibility-policy).
> Breaking changes (removing or retyping a field, changing an endpoint's
> semantics, changing the **ProviderID format** `b7://<ns>/<host>` or the
> **digest algorithm** `sha256:`) require a major bump with a
> deprecation window. `v5` is such a bump (§14): it adds a second way of placing
> the per-host data on the disk, which a `v4.x` inspector cannot follow, and
> the controller keeps serving `v4.x` inspectors for every machine that does
> not ask for it.

This document is the single source of truth for the wire contract between the
Beskar7 controller (`github.com/beskar7/beskar7`) and the inspection
ramdisk (`beskar7-inspector`). Both repositories pin to a contract version; a
change to the wire format, auth, endpoints, or cmdline parameters is a contract
version bump and requires updating this document and the golden fixture
(see [Versioning and anti-drift](#10-versioning-and-anti-drift)).

> **v5.5 in one line:** `beskar7.ca-der` (section 5, #537) carries the callback CA
> in a shorter form than `beskar7.ca`: base64 of the certificate itself instead
> of base64 of a PEM file. `/boot` renders it in place of `beskar7.ca` only when
> the kernel command line does not fit otherwise, so a boot that worked before
> is byte-identical. Additive: an older inspector refuses such a boot before it
> calls any endpoint, and `/boot` answered `404` to it until now.
> **No endpoint or report field added.**

> **v5.4 in one line:** four optional `beskar7.disk-*` parameters (section 5.1,
> #334) describe the target disk by size, type and model instead of naming it,
> so one `Beskar7MachineTemplate` fits hosts whose disks have different names.
> The inspector takes the smallest eligible disk that matches all of them and
> writes to no other. The controller checks the reported `targetDisk` against
> the same rules before the host is `Deploying`, so `/bootstrap` stays closed
> after a miss. Additive: without the parameters the selection is unchanged,
> and an older inspector ignores them and is caught by that check (section 6).
> **No endpoint or report field added.**

> **v5.3 in one line:** `beskar7.target` may be an `oci://` reference to a raw
> disk image stored in chunks in an OCI registry (§8.3, #372), so a host downloads
> only the parts of the disk that hold data, or as one layer.
> `beskar7.target-digest` is then the digest of the image's manifest. Additive: an `http(s)` image is rendered and
> written as before. An older inspector refuses the scheme before it writes
> anything, and the controller does not let it get that far: a machine with an
> `oci://` image is served `/bootstrap` only after a report that declared
> `contractVersion` `v5.3` or later (§4.3), and fails with
> `InspectorContractUnsupported` when the report declares less (§6). **No
> endpoint, cmdline parameter or §6 field added.**

> **v5.2 in one line:** Beskar7 starts the first boot of the installed OS
> (#467), so a pre-boot hook can hold it like any other boot. Every claim boot
> carries the new `beskar7.handoff=power-off` (§5). After a `2xx` on
> `POST /provisioned`, a `v5.2` inspector sets the UEFI `BootNext` variable to
> the boot entry of the disk it wrote and powers the host off instead of
> rebooting (§9.1 step 7). The controller waits for the host to be off and for
> any pre-boot hook, clears the one-time boot override and powers the host on;
> only then is the host `Ready` (§4.4). `/boot` refuses a host whose
> `/provisioned` report it has applied (§4.1). Additive and
> backward-compatible: an older inspector ignores the parameter and reboots,
> and the controller keeps the old path for a host whose report declares a
> `contractVersion` below `v5.2`. **No endpoint or report field added.** The
> claim boot fixtures gain the parameter.

> **v5.1 in one line:** the §6 report gains a `pciDevices` list (#345): every
> PCI function the kernel lists under `/sys/bus/pci/devices`, bridges and
> SR-IOV virtual functions included, as raw lower-case hex IDs with its NUMA
> node, so `hardwareRequirements` can ask for GPUs, DPUs or other accelerators.
> An inspector at `v5.1` or later always sends it; `[]` means it found no PCI
> devices or could not read them, and a report without it comes from an older
> inspector.
> The list is complete or `[]`, never partial. A list with more than 2048
> entries or an entry that breaks §6.1 never fails the report: the controller
> treats it as `[]` (§4.2). Additive and
> backward-compatible: a controller older than `v5.1` ignores the field, and
> the inspector needs nothing new from the controller to send it. **No
> endpoint or cmdline parameter added.** The golden report fixture gains the
> field. The controller records it in `status.inspectionReport` and matches
> `hardwareRequirements.pciDevices` against it.

> **v5 in one line:** adds the `Generic` image layout, for cloud images that
> are not Kairos (Ubuntu, Debian, RHEL-like; #330). A machine with
> `spec.targetImageLayout: Generic` gets `beskar7.layout=generic` and
> `beskar7.hostname` on its cmdline (§5), and the inspector writes the per-host
> data to a small cloud-init NoCloud config drive (`CIDATA`) it adds at the end
> of the target disk, instead of to `COS_OEM` (§9.5). Unset, or `Kairos`, keeps
> the `v4.6` flow byte for byte: no new cmdline parameter, the same `COS_OEM`
> inject. A `v4.x` inspector would ignore the layout, write the whole disk and
> then abort on the missing `COS_OEM`, so the controller serves `/bootstrap`
> for a `Generic` machine only to an inspector whose report declared
> `contractVersion` `v5` or later (§4.3), and fails such a machine with
> `InspectorContractUnsupported` when the report declares less (§6). The
> inspector never writes a disk before `/bootstrap` answers `200` (§9.1), so
> an old inspector leaves the disk untouched. **No endpoint added, no §6 field
> added.** The controller records `contractVersion` (#364) and implements the
> `spec.targetImageLayout` API, the `Generic` render, the `/bootstrap` layout
> gate, `InspectorContractUnsupported`, `BootstrapFormatUnsupported` and
> `InvalidMachineHostname` (#330). A `Kairos` machine, the default, gets the `v4.6` script.

> **v4.6 in one line:** `/boot` renders the kernel's own `console=` (§5) from
> the optional `PhysicalHost.spec.inspector.console` on a claim's, a
> cleaning and an inspect boot, so a serial console shows the boot after iPXE (#343), and
> renders `loglevel=5` on every boot, so the kernel's own print of its command
> line, token included, stays off every console.
> Additive and backward-compatible: the inspector ignores unknown
> `/proc/cmdline` keys, so any v4.x inspector works and needs no code change.
> **No endpoint or §6 report change**; both cmdline golden fixtures gain
> `loglevel=5`.

> **v4.5 in one line:** adds inspect mode, for onboarding a host before any
> claim (#284, #286): a boot with `beskar7.mode=inspect` (§5) carries none of
> a claim's parameters, and the inspector brings up the network, posts the §6
> report to `/inspection` and powers off, never fetching bootstrap data and
> never touching a disk (§9.4). The §6 report gains four optional fields on
> every run: `contractVersion`, `systemUUID`, `bootMACAddress` and
> `targetDisk`. Additive and backward-compatible: the controller tolerates
> their absence, and an older inspector never reports in inspect mode (a v4.3
> one fails on the missing `beskar7.target`, a v4.4 one refuses the unknown
> mode), so the controller's onboarding timeout ends the run. **No endpoint
> added.** The controller renders the inspect boot for an onboarding run
> (`PhysicalHost.spec.inspection`) since #289.

> **v4.4 in one line:** adds an opt-in clean mode for released hosts
> (`PhysicalHost.spec.cleaning.mode: Metadata`, #306): `/boot` renders
> `beskar7.mode=clean` (§5) with none of a claim's parameters, and the inspector
> wipes every disk's metadata and reports through two new endpoints,
> `POST /api/v1/cleaned/{ns}/{host}` (§4.7) and
> `POST /api/v1/clean-failed/{ns}/{host}` (§4.8), gated by a token minted for
> the cleaning run alone. In clean mode the inspector never fetches bootstrap
> data and never writes an image (§9.3). Additive, and it fails safe: a v4.3
> inspector booted for cleaning does not know `beskar7.mode`, finds no
> `beskar7.target` and fails with `MissingRequired`, so it never touches the
> disks and the run times out. Hosts that opt in need a v4.4 inspector.
> **No §6 report or existing endpoint change.**

> **v4.3 in one line:** adds optional per-host network data for the installed
> OS: a new endpoint `GET /api/v1/network-data/{ns}/{host}` (§4.6), same token
> rule as `/bootstrap`, and a new `COS_OEM` artifact `/oem/beskar7/network-data`
> (§9.1) the inspector writes in the same mount session as `99_beskar7.yaml`.
> The bytes come verbatim from the Secret `PhysicalHost.spec.networkDataSecretRef`
> names (cloud-init `network-config` v2 by convention); how the OS applies them
> is out of scope. Additive and backward-compatible: a v4.2 controller has no
> such route and answers `404`, which a v4.3 inspector reads as "no network
> data", and a v4.2 inspector never calls the endpoint. **No §5 cmdline, §6
> report or existing endpoint change.**

> **v4.2 in one line:** adds per-host `ProviderID` delivery for templated
> pools/HA control planes (D-014 P2) — a new required cmdline param
> `beskar7.provider-id=b7://<ns>/<host>` (§5) and a new `COS_OEM` artifact
> `/oem/beskar7/provider-id` (§9.1) the inspector writes alongside
> `99_beskar7.yaml`, so a *shared* bootstrap template can read a *per-host*
> value at boot instead of requiring a hand-authored Machine per host.
> Additive and backward-compatible: a v4.1 inspector ignores the unknown
> cmdline param and simply never writes the new artifact; a v4.2 controller
> tolerates a v4.1 inspector (the operator opts in by upgrading controller +
> inspector + template together). **No §6 report or existing endpoint
> change.** See [Version history](#101-version-history) for the full delta.

Requirement keywords (MUST, MUST NOT, SHOULD, MAY) are used per RFC 2119.

---

## 1. Scope and audience

This contract covers the network boot, hardware-inspection, bootstrap-data
handoff, and OS deployment between a freshly PXE-booted bare-metal host running
the inspector and the Beskar7 controller's callback server. It does **not**
cover Redfish/BMC control (the controller↔BMC channel) or the operator's
DHCP/TFTP/HTTP boot infrastructure, except where that infrastructure carries
contract material (the boot nonce — see §4). It also does **not** cover the
serving of the target OS image itself (an operator-hosted artifact reachable at
`beskar7.target`); the contract governs only how the inspector locates,
integrity-checks, and applies it (§8.1, §9).

Audience: implementers of the inspector, implementers of the controller's
callback + boot endpoints, and operators wiring the provisioning network.

---

## 2. Provisioning sequence

```
Beskar7Machine reconcile (controller)
  ├─ claim PhysicalHost (ConsumerRef) → host StateInUse
  ├─ triggerInspection:
  │    ├─ mint bearer token  → plaintext + expiry in the per-host Secret, bound to the machine
  │    ├─ mint boot nonce    → plaintext + expiry in the same Secret (status mirrors the hashes)
  │    └─ Redfish SetBootSourcePXE + power on
  │
operator DHCP/boot-infra (NOT Beskar7)
  └─ host PXE-boots → chainloads per-host iPXE script (keyed by MAC) over HTTPS,
        whose URL embeds the boot nonce: GET {api}/api/v1/boot/{ns}/{host}/{nonce}
  │
controller /boot endpoint (nonce-gated, NOT bearer-gated)
  └─ verify nonce → consume (single-use) → render kernel cmdline:
        beskar7.api / beskar7.namespace / beskar7.host / beskar7.token
        / beskar7.target / beskar7.target-digest / beskar7.provider-id
        / beskar7.ca (or beskar7.ca-der)
  │
inspector ramdisk (on the host) — Phase 1: enroll & inspect (always)
  ├─ probe hardware (native SMBIOS/DMI + /sys + /proc)
  ├─ select target disk
  └─ POST report  → {api}/api/v1/inspection/{ns}/{host}   (Bearer token, TLS-verified)  → 202
  │
controller
  └─ host → StateDeploying  (PhysicalHost reconciler on inspection-complete signal)
  │
inspector ramdisk — Phase 2: provision (when bootstrap data is available)
  ├─ GET bootstrap → {api}/api/v1/bootstrap/{ns}/{host}    (Bearer token, TLS-verified)  → user-data
  ├─ GET network-data → {api}/api/v1/network-data/{ns}/{host} (Bearer token, TLS-verified) → bytes, or 404 [v4.3]
  ├─ download beskar7.target (plain HTTP) → verify sha256 == beskar7.target-digest
  ├─ write the whole-disk image to the selected target disk (dd-equivalent)
  ├─ re-read the partition table; mount the image's COS_OEM partition
  ├─ inject a per-host cloud-config embedding the fetched user-data into COS_OEM
  ├─ write beskar7.provider-id verbatim to COS_OEM:/oem/beskar7/provider-id
  ├─ write the network data, if any, to COS_OEM:/oem/beskar7/network-data [v4.3]
  │  (on 404, remove a network-data file the image already carries)
  ├─ sync, unmount — zero the in-memory user-data and network data
  │  [v5, beskar7.layout=generic: instead of the COS_OEM steps, add a CIDATA
  │   config drive at the end of the target disk and write user-data,
  │   meta-data and network-config to it (§9.5)]
  │  (on any step failure above)
  │  └─ POST provision-failed → {api}/api/v1/provision-failed/{ns}/{host}
  │         (Bearer token, TLS-verified)  → 202
  │         body: {"reason":"<short description>"}   [advisory, v4.1 fast-fail path]
  ├─ POST provisioned → {api}/api/v1/provisioned/{ns}/{host}  (Bearer token, TLS-verified)  → 202
  └─ reboot(2) → host firmware boots the provisioned OS
     [v5.2, beskar7.handoff=power-off: set BootNext to the disk's boot entry,
      then power off instead of reboot(2) (§9.1 step 7)]
  │
controller
  └─ host → StateReady, Beskar7Machine.Spec.ProviderID set, Ready=true,
            Initialization.Provisioned=true, ClearBootSourceOverride called
     [v5.2: the host stays Deploying until the controller has seen it off,
      waited for any pre-boot hook, cleared the override and powered it on (§4.4)]
```

**Success signal is in-band (v4).** The inspector POSTs
`/api/v1/provisioned/{ns}/{host}` immediately after the verified write and
`COS_OEM` inject succeed and before `reboot(2)`. This is the controller's signal
that OS deployment completed. The controller sets `StateReady` / `ProviderID` /
`Status.Ready=true` / `Status.Initialization.Provisioned=true` only upon
receiving this signal — not at inspection completion. A deployment-timeout guard
(`--deployment-timeout`, default 20 min) converts a silent abort into a terminal
`DeploymentTimedOut` failure.

**Deploy failure is reported promptly (v4.1).** When Phase 2 fails (image fetch,
digest-verify, disk write, `COS_OEM` mount/inject), the inspector SHOULD POST
`/api/v1/provision-failed/{ns}/{host}` with an advisory `{"reason":"..."}` body
before exiting. The controller transitions the `PhysicalHost` to `StateError`
immediately (fast-fail path) and marks the `Beskar7Machine` terminally failed
(`status.phase=Failed`, `InfrastructureReady=False` reason `DeploymentFailed`),
which Cluster API mirrors into the owning Machine's own `InfrastructureReady`
condition, surfacing the error via `kubectl describe machine`
without waiting out the deployment-timeout. If the inspector cannot reach the
endpoint (404 on a v4 controller, or a network failure), the host falls back to
timing out at `--deployment-timeout`.

The *real* proof the host joined the workload cluster correctly is the CAPI
`Machine` advancing to `Running` — that requires the Kubernetes node to appear
in `kubectl get nodes` with its `ProviderID` matching `b7://<namespace>/<name>`.
This remains out-of-band from the controller's perspective.

---

## 3. Trust model (overview)

Two distinct per-host secrets, by design (decision D-009). Do not conflate them.

| Secret | Gates | Lifetime | Reuse | Delivered to host via |
|---|---|---|---|---|
| **Boot nonce** | `GET /api/v1/boot/...` | ~10 min | **single-use**: after its first fetch, served again only to the same client address, within 2 min (§4.1) | the operator's iPXE script URL (the nonce IS the capability) |
| **Bearer token** | `POST /inspection`, `GET /bootstrap`, `GET /network-data` (v4.3), `POST /provisioned`, `POST /provision-failed` | 60 min (`auth.TokenLifetime`), cut to 5 min (`auth.TokenReadyGrace`) once the host is `Ready` (v5.2: once it applies the `/provisioned` report) or its machine has failed terminally; from then on only `/provisioned` and `/provision-failed` accept it | multi-use | rendered into the kernel cmdline by `/boot` |

The booting host holds no bearer token, so the endpoint that *hands out* the
bearer token (`/boot`) cannot itself be bearer-gated. The boot nonce breaks that
chicken-and-egg: possession of an unguessable 256-bit nonce — not a spoofable
MAC and not network placement — is the authorization to receive the bearer
token + boot parameters.

Both secrets are minted with `crypto/rand`. They live only in the per-host
Secret `<hostName>-bootstrap-token` (owner-ref'd to the PhysicalHost, GC'd on
delete) and in host memory. The Secret also holds each secret's expiry, written
by the controller when it mints, and the name of the `Beskar7Machine` they were
minted for; it is the **only** thing the controller checks a presented token or
nonce against (D-029). A presented secret is accepted only while the host's
`ConsumerRef` names that same machine (in the host's own namespace, or, for a pool
claim under `--enable-host-pools`, the namespace the pool grants; §4.1), only from
a Secret whose controller owner reference names that `PhysicalHost` by UID
(D-031: a Secret anyone else created under the name authenticates nothing, and
the controller never takes it over), and a secret whose expiry is missing or
unreadable never verifies.
`PhysicalHost.Status.Bootstrap` carries a read-only mirror of their SHA-256
hashes and expiries for operators and tooling; it is not an input to
authentication. See `internal/auth/token.go` for the primitives.

The bearer token is minted with `auth.TokenLifetime`, lengthened by however
much `--inspection-timeout` exceeds its 10-minute default. It is handed out
again (on a later `/boot` for the same claim) only while it has more than the
nonce lifetime plus the inspection timeout left; otherwise the controller mints
a fresh one, so `/boot` never renders a token that could expire before
inspection ends. When the claiming `Beskar7Machine` sees the host `Ready`, it
brings the token's expiry forward to at most 5 minutes from then
(`auth.TokenReadyGrace`) without changing the token: long enough for the
inspector's retries of a `POST /provisioned` whose `202` was lost (§4.4, §9.1),
and no longer (D-031). From `v5.2` the cut comes when the host applies the
`/provisioned` report of a `v5.2` inspector, not when it is `Ready`, since a
pre-boot hook can hold the first boot in between (§4.4). It does the same, with
the same 5 minutes, when the machine fails terminally (D-036): the inspector may
still be retrying a `POST /provision-failed` (§4.5), and without the cut a failed
machine that still holds the host would leave its token usable for up to an
hour. The failure cut
is not made while the host is in an `Error` about its BMC rather than one the
run reported, because a `/provisioned` report lands on such a host (§4.4) and
authenticates with this token; it follows once the host leaves that `Error`.

A cut token opens only `POST /provisioned` and `POST /provision-failed`, the two
routes the grace is for. `POST /inspection`, `GET /bootstrap` and
`GET /network-data` answer it with the opaque `401` of an expired one, so a late
inspector of a failed machine stops before it writes the disk (§9.2, #369). The
two `GET`s refuse a failed machine from the moment it is marked failed, without
waiting for the cut.

What the bearer-gated callbacks leave for the controller to act on is bound to
the bearer token as well (D-034, SEC-15). `POST /inspection`, `POST /provisioned`
and `POST /provision-failed` do not write status: each leaves an annotation on
the `PhysicalHost`, and the PhysicalHost reconciler turns it into state. Next to
each annotation the handler writes, in the same patch, a binding: an
HMAC-SHA256 keyed by the token the caller presented, over the annotation's key
and value, the host, the machine and boot nonce of the claim, and, for the
hardware report, the digest of the stored report. The reconciler recomputes it
from the Secret and acts on the annotation only if it matches, so the right to
patch `PhysicalHost` objects does not let anyone mark a host `Ready`, inject a
hardware report or fail a run. **This is controller-side only; the wire is
unchanged** and an inspector needs no change. The controller and any
callback-only instance (`--controllers=none`) must run the same version.

---

## 4. Endpoints

All eight endpoints are served by the controller's callback server on a single
HTTPS listener (default `:8082`, set by `--inspection-port`;
`controllers/callback_server.go` `SetupCallbackServer`). TLS is mandatory on all
of them. The listener speaks HTTP/1.1 only and also serves an unauthenticated
`GET /healthz`, which answers `200` with the body `ok` and carries nothing
else.

### 4.1 `GET /api/v1/boot/{namespace}/{hostName}/{nonce}` — boot-param rendering

- **Auth**: the `{nonce}` path segment, verified constant-time against the boot
  nonce in the host's bootstrap-token Secret, within the expiry stored with it,
  and only while the host is claimed by the machine the Secret is bound to (§3).
  NOT bearer-gated.
- **On success**: marks the nonce consumed unless it already is (single-use, see
  §7), recording which client consumed it, and returns the rendered iPXE script
  / kernel cmdline carrying the parameters in §5.
- **Re-serving a consumed nonce** (D-031): a later fetch of the same nonce (a
  NIC retry, or a concurrent fetch that lost the consume race) succeeds only if
  it comes from the **same client address** as the fetch that consumed it, and
  only within **2 minutes** of that consume (`auth.BootNonceRetryWindow`). It
  then MUST return content **identical** to the first. The client address is
  the one the rate limiter uses: the peer address, or the right-most untrusted
  `X-Forwarded-For` entry when the peer is in `--trusted-proxies`. Any other
  fetch of a consumed nonce — from another address, or after the 2 minutes,
  even though the nonce has not yet expired — gets the opaque failure. So does
  a nonce whose consume record names no client (one recorded by a controller
  older than D-031).
- **Failure**: opaque response identical for "no such host", "host not claimed
  by the machine the nonce was minted for", "wrong nonce" (including a nonce a
  newer mint has replaced), "expired", and "consumed, and not re-served to this
  request" — no oracle. The nonce, the URL, and the `{nonce}` path value MUST NOT
  be logged (the nonce hash MAY be).
- **After the report** (v5.2): once the host has applied a `/provisioned`
  report for the claim, `/boot` answers the claim's nonce with the opaque
  failure, re-serve included. A host that PXE boots after the install, because
  its firmware ignored `BootNext`, gets no inspector and the firmware moves on
  to the disk.
- **Rate limiting**: this route is ungated; it MUST be rate-limited per source IP
  (and SHOULD be per `{namespace}/{hostName}`). The controller allows each
  client address 1 request per second with a burst of 5 and answers the excess
  with `429 Too Many Requests`. Every other failure is `404` with the body
  `not found`.

- **Cleaning boot** (v4.4): on a host in state `Cleaning`, the nonce is checked
  against the cleaning run's credentials instead (§4.7), which the
  `PhysicalHost` controller mints for an unclaimed host, and the script boots
  the inspector from `--cleaning-image-url` with only `beskar7.api`,
  `beskar7.namespace`, `beskar7.host`, `beskar7.token`, `beskar7.mode=clean`,
  `beskar7.ca`, the optional `BOOTIF`, `loglevel=5` and the optional
  `console=` parameters (§5). No target image, digest, disk, static IP or provider ID is rendered.
  The cleaning run's nonce lives as
  long as `--cleaning-timeout`, not the 10 minutes of a claim's.

- **Inspect boot** (v4.5): the `/boot` render of an onboarding run for an
  unclaimed host that is `Onboarding` with `status.inspection.phase: Booting`.
  The nonce is the run's (bootstrap-token Secret `purpose: inspect`, bound to
  `status.inspection.runID`), and the image is the `spec.inspection.imageURL`
  the run was started with, kept in the Secret. It boots the inspector with only
  `beskar7.api`, `beskar7.namespace`, `beskar7.host`, `beskar7.token`,
  `beskar7.mode=inspect`, `beskar7.ca`, the optional `BOOTIF`, `loglevel=5` and the optional
  `console=` parameters (§5), in that order
  (`test/contract/golden_inspect_boot_cmdline.txt`, which sets no `console=`), the same shape as a
  cleaning boot. No target image, digest, disk, static IP or provider ID is
  rendered.

**Rendered output** (`Content-Type: text/plain`): a complete iPXE script that
boots the inspector image with the §5 parameters on the kernel cmdline:

```ipxe
#!ipxe
kernel {InspectionImageURL}/vmlinuz beskar7.api={api} beskar7.namespace={ns} beskar7.host={host} beskar7.token={token} beskar7.target={target} beskar7.target-digest={digest} beskar7.provider-id={providerID} (beskar7.ca={base64CA} | beskar7.ca-der={derCA}) [beskar7.layout=generic beskar7.hostname={machine}] [beskar7.disk={disk} | beskar7.disk-min-gb={n} beskar7.disk-max-gb={n} beskar7.disk-type={type} beskar7.disk-model={model}] [beskar7.ip={ip}] [BOOTIF={01-mac}] loglevel=5 [console={c} ...]
initrd {InspectionImageURL}/initrd.img
boot
```

The operator's first-stage iPXE (the one that fetches this `/boot` URL after
DHCP+TFTP) SHOULD append the booting NIC's MAC as a `?mac=${net0/mac}` query
parameter. `/boot` validates it (a well-formed colon-MAC; a malformed value is
omitted, never rendered — no cmdline injection) and renders it as
`BOOTIF=01-<mac-with-dashes>` so the inspector configures the correct interface
on a multi-NIC host (§8.2). Omitted when no valid `mac` is supplied — the
inspector then uses its single NIC, or DHCP-races all links and applies the
gatewayed winner on a multi-NIC host (§8.2).

- `{InspectionImageURL}` is `Beskar7Machine.Spec.InspectionImageURL` (the
  consuming machine, resolved via the host's `ConsumerRef`; see below for the
  namespace it may name) — the base URL of a location serving the inspector
  `vmlinuz` and `initrd.img`. HTTPS is the requirement of §8, but the
  controller accepts any `http://` or `https://` URL with a host
  (`validateBootURL`). (Contract v1 re-purposes this field as the inspector
  image base; it was previously declared-but-unused.) If it is empty or is not
  such a URL, `/boot` returns the opaque failure — the host cannot be booted
  without an inspector image. The same applies to an invalid `beskar7.ip`
  (`spec.staticIP`), `beskar7.disk` (`spec.targetDisk`) or `console=` value: the
  render fails closed with the opaque `404`, because a value dropped silently
  would boot the host with the wrong network or disk. Only a malformed `?mac=`
  is omitted. The kernel keeps at most 2047 bytes of command line, including the
  `vmlinuz ` that iPXE puts in front, and drops what comes after. When the line is
  longer, `/boot` leaves out the `console=` parameters. If that is not enough, it
  renders `beskar7.ca-der` in place of `beskar7.ca` *(v5.5)*, with the `console=`
  parameters if they fit and without them otherwise. A line that is still too long
  fails the render closed in the same way (§10.2).
- The `ConsumerRef` of a claim names a `Beskar7Machine` in the host's own
  namespace. A `ConsumerRef` naming another namespace resolves to no consumer,
  the same as an absent one, with one exception: with `--enable-host-pools`, a
  host claimed through a `PhysicalHostPool` (`spec.consumerPool`) that still
  lists the host and grants the machine's namespace resolves to the machine in
  that other namespace, and the host's credentials Secret is then bound to that
  machine's UID (`controllers/host_pool.go` `resolveConsumer`).
- `{base64CA}` is the callback CA, base64-encoded (see §5 / §8).
- `{target}` is `Beskar7Machine.Spec.TargetImageURL` (the whole-disk raw
  image URL) and `{digest}` is the machine's effective digest (`sha256:<hex>`):
  `Beskar7Machine.Spec.TargetImageDigest`, or, for a machine that sets
  `Spec.TargetImageDigestURL` instead, the `Status.TargetImageDigest` the
  controller resolved from that checksum file and pinned before claiming a host
  (D-038). Only the controller's source for the value differs; the wire parameter
  is the same and the contract version is unchanged. If the URL or the digest is
  empty (a digest URL not yet resolved is empty), or the digest is not in the
  canonical form, `/boot` returns the opaque failure — a host MUST NOT be booted
  without a pinned target.
- `{providerID}` is `b7://{ns}/{host}` — the exact string
  `providerID(PhysicalHost.Namespace, PhysicalHost.Name)` computes, which is
  also the value `Beskar7Machine.Spec.ProviderID` is stamped with once the host
  is ready (§5). It is **always** rendered — the controller always knows the
  host's namespace and name, so this parameter has no omitted/optional form
  (contract v4.2, see §5).
- `beskar7.layout=generic beskar7.hostname={machine}` (v5) is rendered right
  after `beskar7.ca` only for a machine with `spec.targetImageLayout: Generic`,
  and never for `Kairos` or an unset layout, so a Kairos machine's script is
  byte-identical to `v4.6`. `{machine}` is the name of the Cluster API
  `Machine` that owns the `Beskar7Machine`: the workload Node must carry that
  name for the controller to find it (§9.5). A `Generic` machine without an
  owner `Machine` gets the opaque failure.
- `beskar7.disk-min-gb`, `beskar7.disk-max-gb`, `beskar7.disk-type` and
  `beskar7.disk-model` (v5.4, section 5.1) take the place of `beskar7.disk`, in
  that order, one for each field the machine sets in
  `spec.hardwareRequirements.targetDisk`. They are never rendered together with
  `beskar7.disk`. An invalid value fails the render with the opaque `404`, like
  an invalid `beskar7.disk`.
- `beskar7.ca-der` (v5.5, section 5) takes the place of `beskar7.ca` on any boot,
  cleaning and inspect boots included, whose line does not fit with `beskar7.ca`.
  A line that fits always has `beskar7.ca`, which every inspector reads. The two
  are never rendered together.
- The script boots the inspector image directly; it does NOT chainload another
  iPXE script (the per-host script IS this response).

> **Implementation status (v4.2):** this section is **implemented** in this
> repo. `Beskar7Machine.Spec.TargetImageDigest` exists (one of it and
> `Spec.TargetImageDigestURL` is required, D-038; `^sha256:[a-f0-9]{64}$`) and `buildBootIPXEScript` renders `beskar7.target` +
> `beskar7.target-digest` + `beskar7.provider-id`; `TargetImageURL`'s godoc is
> Kairos-correct. The *optional* `beskar7.disk` render shown in brackets above
> is also implemented: `Beskar7Machine.Spec.TargetDisk` (optional,
> `^[A-Za-z0-9._:/+-]+$`) is rendered by `/boot` after `beskar7.ca` (after
> `beskar7.hostname` on a `Generic` machine, v5) when set, and omitted when empty (the default auto-select path). The
> *optional* `beskar7.ip` render is implemented in v3: `Beskar7Machine.Spec.StaticIP`
> (optional pointer, pattern matching the `<ip>::[<gw>]:<mask>[:<dns>]` shape) is
> rendered by `/boot` after `beskar7.disk` (or after `beskar7.ca` when
> `beskar7.disk` is absent) when set, and omitted when nil/empty.
> `beskar7.provider-id` (v4.2) is unconditional — `renderBootScript` computes it
> via the same `providerID()` call `handleReadyHost` uses to stamp
> `Spec.ProviderID`, and `validateProviderID` guards it (SEC-7 defence-in-depth;
> see `test/contract/golden_boot_cmdline.txt` for the byte-pinned render).
> The **inspector** deploy path (§9.1 step 5) is built in the inspector repo
> against this spec.

### 4.2 `POST /api/v1/inspection/{namespace}/{hostName}` — hardware report

- **Auth**: `Authorization: Bearer <token>`; the token's SHA-256 MUST match the
  SHA-256 of the token in the host's bootstrap-token Secret, the expiry stored
  with it MUST be in the future, and the host's `ConsumerRef` MUST name the
  machine the Secret is bound to (§3; `auth.RequireBearer` +
  `newBearerTokenVerifier`). Any failure is the same opaque `401`, including a
  host nobody claims and a token whose run is over (§3).
- **`503`**: the controller could not read what it checks the token against, for
  example during an API server outage. It says nothing about the token, so the
  inspector retries it like any `5xx`. Every bearer route can answer it.
- **Inspect mode** (v4.5): the host of an onboarding run is unclaimed, so this
  rule cannot hold for it as written. The inspector presents `beskar7.token`
  exactly as in a provisioning run. On an unclaimed host that is `Onboarding`
  with `status.inspection.phase: Booting`, the controller accepts the run's
  token instead (bootstrap-token Secret `purpose: inspect`, its `run-id` equal
  to `status.inspection.runID`, unexpired), on this route and no other. Once
  the run has ended, any report gets the opaque `401` above.
- **Body**: JSON, the `InspectionReportRequest` schema in §6. Max 1 MiB
  (`inspectionMaxBodyBytes`); over-limit → `413`; a body that is not valid JSON,
  or has a field of the wrong JSON type outside `pciDevices`, → `400`.
- **Invalid `pciDevices`** (v5.1): a value that is not a list, a list with
  more than 2048 entries, or one with an entry that breaks the §6.1
  `pciDevices` rules or has a wrong JSON type (`"numaNode": "0"`), never fails
  the report. The controller stores the rest of the report, answers `202` and
  treats the list as `[]`, not readable (§6). It never truncates the list,
  since a shortened list would undercount a `pciDevices` requirement. It logs
  the rule the list broke and the first bad entry, and a `pciDevices`
  requirement that fails on such a list says the list was discarded. The same
  reason is in `status.inspectionReport.pciDevicesError`.
- **Success**: **`202 Accepted`** with body `{"status":"accepted"}`. The 202 (not
  200) is deliberate — the report is stored and the reconciler signalled, but
  `Status.InspectionReport`/`InspectionPhase` are written asynchronously by the
  PhysicalHost reconciler (D-005), which does so whether or not it can reach the
  host's BMC at the network level. The inspector MUST treat **202** as success.
- **Controller action**: stores the report on a ConfigMap and annotates the host
  with a reference to it and a binding that covers the stored report (§3, D-034).
  The reconciler ignores and removes a reference whose binding does not hold,
  including one whose ConfigMap was rewritten after the handler bound it. No
  wire change.
- `namespace`/`hostName` come from the URL path. The JSON body MAY also carry
  `namespace`/`hostName` for legacy compatibility but they are ignored.

### 4.3 `GET /api/v1/bootstrap/{namespace}/{hostName}` — CAPI bootstrap user-data

- **Auth**: same bearer token as §4.2.
- **Success**: `200` with the raw CAPI bootstrap user-data bytes
  (`Content-Type: application/octet-stream`, `Cache-Control: no-store`). This is
  the cloud-init/Ignition payload (the CAPI Secret `data["value"]`) — see
  `controllers/bootstrap_credentials.go`. **It may contain cluster join secrets.**
- **Failure**: opaque `401` from the bearer gate (§4.2), which already rejects a
  host whose `ConsumerRef` does not name the machine the token was minted for and
  a token whose run is over (§3); the same `401` for a machine that has failed;
  opaque `404` for every resolution-chain failure (host → ConsumerRef
  → Beskar7Machine → owner Machine → `Spec.Bootstrap.DataSecretName` → Secret);
  `500` only for an oversize secret. The `ConsumerRef` step resolves only within
  the host's own namespace, and only to the machine the host's bootstrap-token
  Secret is bound to: a `ConsumerRef.Namespace` naming a different namespace is
  treated as no consumer at all, so a host can never serve another namespace's
  bootstrap data, and a re-pointed `ConsumerRef` never serves another machine's
  (SEC-12). The one exception is a pool claim under `--enable-host-pools`, which
  resolves to the machine in the namespace the pool grants (§4.1).
- **Accepted report gate**: the controller serves the bytes only while the host
  is `Deploying`, which means the machine has checked this run's report against
  its `hardwareRequirements` and accepted it. Until then it answers the same
  opaque `404`, which the inspector polls (§9.2). A host whose report was
  rejected never gets a `200`: its machine has failed, so the next poll gets
  `401` (§3) and the inspector aborts with the disk untouched. The gate covers
  every layout.
- **Layout gate** (v5): for a machine with `spec.targetImageLayout: Generic`,
  the controller serves the bytes only once the host holds this run's report
  (`status.inspectionPhase: Complete`) and that report declared a
  `contractVersion` of `v5` or later (§6). Until then it answers the same
  opaque `404`, which the inspector polls (§9.2). A report without
  `contractVersion`, or with a lower one, never passes: the machine fails with
  `InspectorContractUnsupported` instead (§6). The next poll of a failed
  machine's inspector gets `401` (§3) and the inspector aborts (§9.2), with the
  disk untouched. This check does not apply to a `Kairos` machine on an
  `http(s)` image.
- **Image source gate** (v5.3): a machine with an `oci://` `spec.targetImageURL`,
  in either layout, is gated the same way on a `contractVersion` of `v5.3` or
  later.

### 4.4 `POST /api/v1/provisioned/{namespace}/{hostName}` — provisioning-complete signal

Added in v4 (D-015). The inspector calls this endpoint after the verified
whole-disk write and `COS_OEM` inject succeed, and **before** `reboot(2)`, or
before the power-off of a `v5.2` handoff (§9.1 step 7).

- **Auth**: `Authorization: Bearer <token>`; same per-host bearer token as §4.2
  and §4.3.
- **Body**: advisory JSON `{"status":"provisioned"}` (~22 bytes). The body content
  is informational only — the authenticated POST itself is the signal. The
  controller reads and discards the body (capped at 64 KiB). A missing or
  non-JSON body does not cause a rejection.
- **Success**: **`202 Accepted`** with body `{"status":"accepted"}`.
- **Failure**: opaque `401` on an expired or invalid bearer; opaque `500` on internal
  error. The call is idempotent — the controller takes a repeat for a host it has
  already moved to `StateReady` — so the inspector SHOULD retry a transport-level
  failure or a transient status (`408`, `429`, `5xx`) with bounded backoff, as for
  §4.2: a response lost after the controller took the call must not stop a host that
  deployed. Any other status, or a call still failing once the retries are exhausted,
  is a failure that **propagates as an error**, and the inspector MUST NOT continue to
  `reboot(2)`, or to the power-off of the `v5.2` handoff (§9.1 step 6). A `401`/`403`
  means the token expired during a long deploy. Once the controller has taken the
  call and the host is `Ready` (v5.2: has applied the report), the token keeps
  authenticating for 5 more minutes (§3), which covers the retries of §9.1 step 6.
- **Controller action**: on a valid call, patches
  `ProvisionedRequestAnnotation="provisioned"` onto the `PhysicalHost` metadata. The
  `PhysicalHostReconciler` reads this on its next pass — before it contacts the
  host's BMC, which the report does not need — transitions `State` from
  `StateDeploying` to `StateReady`, and clears the annotation once status shows
  `StateReady`. This handler does NOT write `PhysicalHost.Status` directly (D-005
  invariant). The annotation carries a binding to the caller's bearer token (§3,
  D-034), and the reconciler ignores and removes one without it. The report is
  honoured on a host that is:
  - `StateDeploying` (or already `StateReady`: a duplicate);
  - claimed and in a BMC-level `StateError` (credentials, certificate, TLS
    configuration) that interrupted `StateDeploying`. The inspector does not need
    the BMC, so the deployment went on and the report applies as it would on a
    `StateDeploying` host: the host goes to `StateReady`, not back to `StateInUse`
    once the BMC answers. Only a host that v0.8.0 or earlier left in that `Error`
    reaches it; the current controller keeps a `StateDeploying` host
    `StateDeploying` through a BMC failure;
  - claimed and still `StateInspecting`: a controller or callback-only instance
    from before the accepted report gate (§4.3) serves `/bootstrap` without
    waiting for the inspection report to be validated, so the whole deployment
    can finish before the host reaches `StateDeploying`. The report is kept until
    the host gets there and applied then; it is dropped if the host never gets there (the hardware fails
    `HardwareRequirementsNotMet`, the host is released), or if it arrived before the
    run's inspection report.

  A `/provision-failed` report (§4.5) waiting on the same host is applied instead.
  One inspector run does not send both — it reports a failure only for a deploy
  step, before it makes this call (§9.1 steps 5–6) — so when both are present the
  controller takes the conservative one. A `/provision-failed` that arrives once the
  host has applied this report is not honoured. Any other host returns 202 but receives no state transition (no-op
  guard). The wire behaviour is unchanged from v4: the inspector sees `202` either
  way.

**Power-off handoff (v5.2).** With `beskar7.handoff=power-off` the inspector
powers the host off after a `2xx` instead of rebooting (§9.1 step 7). For a host
whose inspection report declares a `contractVersion` of `v5.2` or later, the
controller then:

1. keeps the host `Deploying` when it applies the report, with the
   `InstalledOSBooted` condition saying what it waits for, and stops the
   deployment timeout;
2. waits until the BMC reports the host off, and forces it off when it is still
   on 5 minutes after the report (a lost `2xx` leaves the inspector parked);
3. waits while the host carries a pre-boot hook;
4. clears the one-time boot override, which would win over `BootNext`, and
   powers the host on. A BMC that refuses the clear does not stop the
   power-on: should the host PXE boot, `/boot` refuses it (§4.1);
5. moves the host to `Ready`.

These steps need the BMC: a BMC fault makes the machine wait, not fail. For an
older inspector, or a report without `contractVersion`, the host goes to `Ready`
when the report is applied, as before, and the inspector reboots by itself.
While the host waits, a later `/provision-failed` or a repeat of this report
changes nothing.

The inspector MUST call this endpoint after zeroing the in-memory user-data buffer
and before `reboot(2)` or the `v5.2` power-off. After the reboot the inspector is gone; a silent reboot
would leave the controller unable to confirm that OS deployment completed and the
host would eventually fail with `DeploymentTimedOut`.

### 4.5 `POST /api/v1/provision-failed/{namespace}/{hostName}` — deploy-failure signal

Added in v4.1. The inspector SHOULD call this endpoint when Phase 2 fails at any
step (image fetch, digest verify, disk write, `COS_OEM` mount/inject, user-data
injection) so the controller can fail the host promptly instead of waiting out the
deployment-timeout.

- **Auth**: `Authorization: Bearer <token>`; same per-host bearer token as §4.2–§4.4.
- **Body**: advisory JSON `{"reason":"<short failure description>"}`. The body
  content is a human-readable hint for the operator; it is not trusted for control
  flow. The controller sanitizes the reason before storage: strips control
  characters and newlines, caps to 256 characters, and prepends a fixed prefix
  (`"inspector reported deploy failure: "`) so the operator knows the message
  origin. A missing, empty, or non-JSON body results in a generic error message.
  The body is capped at 64 KiB; an oversized body does not cause a rejection.
- **Success**: **`202 Accepted`** with body `{"status":"accepted"}`.
- **Failure**: opaque `401` on expired/invalid bearer; opaque `500` on internal
  error; opaque `404` if the controller is v4 (does not implement this endpoint).
  Once the controller has failed the machine, the token keeps authenticating for
  5 more minutes (§3, D-036), which covers the retries of this call.
- **Controller action**: on a valid call, patches `ProvisionFailedRequestAnnotation`
  carrying the sanitized reason onto the `PhysicalHost` metadata. The
  `PhysicalHostReconciler` reads this on its next pass — before it contacts the
  host's BMC, which the report does not need — transitions `State` to
  `StateError`, sets `Status.ErrorMessage`, and clears the annotation (D-005
  invariant). The annotation carries a binding to the caller's bearer token (§3,
  D-034), and the reconciler ignores and removes one without it. The
  `Beskar7MachineReconciler` then marks a terminal failure
  (`status.phase=Failed`, `InfrastructureReady=False` reason `DeploymentFailed`).
  The report is honoured on a host that is:
  - `StateDeploying`;
  - claimed and still `StateInspecting`: an inspector that found no target disk
    (§9.1 step 2), or was given invalid `beskar7.disk-*` parameters (v5.4,
    section 5.1), reports that right after its inspection report, before it
    polls `/bootstrap`. An instance from before the accepted report gate (§4.3)
    also serves `/bootstrap` early, so a deploy step can fail before the
    controller has validated the inspection report. The failure report is kept
    until the host reaches `StateDeploying` and applied then; it is dropped if
    the host never gets there (the hardware fails `HardwareRequirementsNotMet`,
    the host is released), or if it arrived before the run's inspection report;
  - claimed and in a BMC-level `StateError` (credentials, certificate, TLS
    configuration) that interrupted `StateDeploying`. Only a host that v0.8.0 or
    earlier left in that `Error` reaches it, as for §4.4.

  Any other host returns 202 but receives no state transition (no-op guard). The
  wire behaviour is unchanged from v4.1: the inspector sees `202` either way.
- **Inspector MUST**: call this endpoint on any Phase 2 deploy-step error (image
  fetch, digest verify, disk write, `COS_OEM` mount/inject), then exit (do NOT
  continue to the provisioned POST, `reboot(2)` or the `v5.2` power-off after a
  failure). The inspector
  SHOULD retry transient failures of this call as for §4.4. A provisioned callback
  that fails is not a deploy-step error: the disk is complete by then, and the
  controller may have taken the call (§9.1 step 6), so the inspector does not call
  this endpoint for it.
- **Inspector MUST**: tolerate a `404` response (v4 controller without this
  endpoint). Treat `404` as "endpoint unavailable" — the failure is still visible
  to the operator via the deployment-timeout; do not retry as an error.
- **Backward compatibility**: a v4.1 controller + v4 inspector → endpoint simply
  unused (host times out at `--deployment-timeout`). A v4 controller + v4.1
  inspector → 404, which the inspector tolerates.

### 4.6 `GET /api/v1/network-data/{namespace}/{hostName}`: per-host network data

Added in v4.3. Serves the network configuration a claimed host's installed OS
uses, for addresses that cannot travel in the bootstrap data: the bootstrap
provider renders that per `Machine`, before beskar7 claims a host.

- **Auth**: same bearer token as §4.2, and the same rule as §4.3: only a token
  bound to the machine that claims the host is served. Both handlers resolve the
  host the same way, so a change to who may call `/bootstrap` applies here too.
- **Source**: the Secret `PhysicalHost.spec.networkDataSecretRef` names, in the
  host's namespace, key `networkData`. The Secret MUST carry the annotation
  `beskar7.infrastructure.cluster.x-k8s.io/network-data-host: <hostName>`;
  otherwise it is refused. The annotation sits on the Secret because anyone who
  may patch a PhysicalHost could otherwise point it at any Secret in the
  namespace. The Secret MAY also carry
  `beskar7.infrastructure.cluster.x-k8s.io/network-data-consumer: <uid>`.
  When it does and the host is claimed, the value MUST equal
  `spec.consumerRef.uid`; otherwise it is refused. This binds the Secret to
  one claim, so a host claimed again before its Secret is rendered again is not
  served the network of the previous claim. An unclaimed host does not check
  it. The controller publishes the result of the same checks on the host's
  `NetworkDataReady` condition.
- **Success**: `200` with the `networkData` bytes, verbatim and never parsed
  (`Content-Type: application/octet-stream`, `Cache-Control: no-store`), at most
  64 KiB. The format is cloud-init `network-config` v2 by convention; the
  controller does not check it.
- **`404` means only "no network data"**: the host has no
  `networkDataSecretRef`. A v4.2 controller has no such route and answers `404`
  too, so both read the same to the inspector.
- **`401`**: the bearer gate, and any resolution failure after it: the host is
  not found, its credentials are not bound to a claiming machine, the claim
  changed during the request, or the machine is gone or has failed. Unlike on `/bootstrap` (§4.3), these are not
  `404`s, because a `404` here means "install without the file".
- **`409`**: the ref is set but the controller cannot serve it: the Secret is
  missing, does not opt in for this host, names another consumer, has no
  non-empty `networkData` key, or is over the cap. The endpoint checks all of this on its own live read of
  the Secret; the condition is for operators and is never an input.
- **`500`**: the Secret could not be read (a transient API error).
- **Controller side**: a host whose ref is set and whose `NetworkDataReady` is
  not `True` for its current generation is not claimed. A claimed host whose
  condition goes `False` is not booted; its `Beskar7Machine` waits with
  `InfrastructureReady=False`, reason `WaitingForNetworkData`. So `409` is only
  reached when the Secret changes between that check and the fetch.
- **Inspector MUST**: call it in Phase 2 after `/bootstrap` returns `200` and
  **before** the disk write (§9.1 step 4), so a refusal never costs a wiped
  disk, and hold the bytes in memory.
  - `200`: write the bytes as §9.1 step 5.4 says.
  - `404`: write no network data file, remove any `/oem/beskar7/network-data`
    the image already carries (an image captured from a provisioned disk has
    the source host's file), and go on.
  - `409`: call `/provision-failed` (§4.5) and leave the disk untouched: the
    host must not be installed without the network it was given.
  - `401`/`403`: abort, as on `/bootstrap`.
  - `5xx` or a network error: retry with backoff within `beskar7.timeout`, then
    call `/provision-failed`, leaving the disk untouched.
  - Never log the bytes.
- **Backward compatibility**: a v4.3 controller + v4.2 inspector → endpoint
  unused, so a host that references network data still installs, but without
  the file. The controller docs state the minimum inspector version for
  `networkDataSecretRef`. A v4.2 controller + v4.3 inspector → `404`, no file.

### 4.7 `POST /api/v1/cleaned/{namespace}/{hostName}`: disks wiped

Added in v4.4. The inspector of a cleaning boot (`beskar7.mode=clean`) reports
that every disk has been wiped (§9.3).

- **Auth**: bearer, but only the token of the host's **cleaning run**: the
  bootstrap-token Secret holds it with `purpose: clean` and no consumer, and the
  host is unclaimed and `Cleaning`. No claim's token is accepted here, and the
  cleaning token is accepted on no other bearer-gated route (§4.2 to §4.6), so a
  cleaning boot can never reach bootstrap data. The token lives
  `auth.CleaningTokenLifetime` (30 min) and is removed when the run ends.
- **Body**: advisory, `{"status":"cleaned"}`.
- **Success**: `202 Accepted`. The handler leaves a bound annotation (D-034);
  the `PhysicalHost` controller marks `HostCleaned=True`, clears the boot
  override, forces the host off and moves it to `Available`. A report on a host
  that is not `Cleaning` is acknowledged and ignored.
- **Failure**: opaque `401`; `500` when the host cannot be annotated.
- **Inspector MUST**: call it only after every disk has been wiped, and retry a
  transport failure or `5xx` as for §4.4. After a `2xx` it MAY power off; the
  controller forces the host off either way.

### 4.8 `POST /api/v1/clean-failed/{namespace}/{hostName}`: wipe failed

Added in v4.4. Same auth as §4.7. Body `{"reason":"<short description>"}`,
sanitized and stored like §4.5's with the prefix
`inspector reported clean failure: `. The controller moves the host to `Error`
with `HostCleaned=False`, reason `CleaningFailed`, and holds it there: an
unclaimed host in that Error is never made `Available` until the operator sets
a new `spec.cleaning.request` (a new run) or `spec.cleaning.mode: Disabled`
(release without a wipe). The inspector SHOULD call it
when any disk could not be wiped, then exit.

---

## 5. Kernel cmdline parameters

Rendered by `/boot` into the inspector's kernel cmdline. The inspector parses
these from `/proc/cmdline`.

| Param | Required | Meaning |
|---|---|---|
| `beskar7.api` | yes | Externally-reachable HTTPS base URL of the callback server (e.g. `https://beskar7.example.com:8082`). MUST NOT be a `*.svc` cluster-internal name (see §8). |
| `beskar7.namespace` | yes | PhysicalHost namespace (used in the endpoint paths). |
| `beskar7.host` | yes | PhysicalHost name. |
| `beskar7.token` | yes | The per-host bearer token (43-char `base64url`, no padding). Secret. |
| `beskar7.target` | yes, except with `beskar7.mode` | `Beskar7Machine.Spec.TargetImageURL`, the **whole-disk raw image** the inspector writes to the target disk: a Kairos image, or with `beskar7.layout=generic` a cloud image (v5). MUST be an `http://` or `https://` URL, or *(v5.3)* an `oci://<registry>/<repository>[:<tag>]` reference (§8.3); plain HTTP is permitted (integrity comes from `beskar7.target-digest`, not TLS, see §8.1). Non-secret. |
| `beskar7.target-digest` | yes, except with `beskar7.mode` | `Beskar7Machine.Spec.TargetImageDigest` (or, when the machine sets `Spec.TargetImageDigestURL`, the `Status.TargetImageDigest` the controller pinned from it, D-038; the inspector cannot tell) — the expected SHA-256 of the bytes at `beskar7.target`, or of the image's manifest for an `oci://` one (§8.3), matching `^sha256:[0-9a-f]{64}$`. The inspector MUST verify the written image against this digest and MUST refuse to **boot** (mount/inject/reboot) a non-matching image (§8.1). Non-secret; it is the sole integrity **and authenticity** anchor for the OS image. |
| `beskar7.provider-id` | yes (v4.2), except with `beskar7.mode` | `b7://{PhysicalHost.Namespace}/{PhysicalHost.Name}` — the exact string `providerID(ph.Namespace, ph.Name)` computes, which is also the value stamped onto `Beskar7Machine.Spec.ProviderID` once the host is ready. **Always rendered** (the controller always knows the host's identity); there is no omitted form, unlike the bracketed optional params below. The inspector MUST write it verbatim (no trailing newline, mode `0600`, root-owned) to `/oem/beskar7/provider-id` on the `COS_OEM` partition during the same mount session as `99_beskar7.yaml` (§9.1 step 5.4). This is the P2 mechanism that lets a *shared* bootstrap template produce a *per-host* kubelet `--provider-id`, so the workload Node's `ProviderID` matches its Machine's without a hand-authored-per-host config — required for templated `MachineDeployment` pools and multi-replica control planes (see D-014/D-017, `docs/beskar7machine.md`). Anchored server-side by `validateProviderID` (`^b7://[a-z0-9.-]+/[a-z0-9.-]+$`, SEC-7 defence-in-depth — the value is controller-computed from already-validated k8s object names, so this guard cannot fail in production). Non-secret. |
| `beskar7.ca` | yes, unless `beskar7.ca-der` is there (v5.5) | Base64-encoded PEM of the CA the inspector uses to verify the callback's TLS cert. **Inline only.** `/boot` sources it from the manager's callback cert dir (`ca.crt` if present — cert-manager and the chart's self-signed path both provide it — else the self-signed `tls.crt`). Bounded by the kernel's command line, 2047 bytes for all parameters together (§4.1). When the line is longer, `/boot` renders `beskar7.ca-der` instead. A `beskar7.ca-url` fetch variant for chain delivery is deferred to a later contract version. See §8. Note: this CA verifies **only** the callback endpoints (`/inspection`, `/bootstrap`); it does NOT verify `beskar7.target` (§8.1). |
| `beskar7.ca-der` | no (v5.5) | The same CA as in `beskar7.ca`, in a form that is more than a quarter shorter: the DER bytes of each certificate as base64 (standard alphabet, with padding), separated by commas when there are several. Rendered in place of `beskar7.ca`, at the same position, only when the line does not fit otherwise (§4.1). The inspector MUST trust exactly these certificates, as it does those of `beskar7.ca`, and MUST refuse a value with a part that is empty or not a certificate. It MUST also refuse a boot that carries both parameters or neither: it fails closed, calling no endpoint and touching no disk. An older inspector does not know the parameter and stops because `beskar7.ca` is missing. Even in this form a provisioning boot has no room for an RSA 4096 certificate or for two RSA 2048 ones. Non-secret. |
| `beskar7.handoff` | no (v5.2) | What the inspector does after a `2xx` on `/provisioned` (§9.1 step 7). **Absent** means `reboot(2)`, as before `v5.2`. `power-off` means: set `BootNext` to the boot entry of the disk just written, then power the host off, so the controller starts the first boot of the installed OS (§4.4). Rendered on every claim boot, right after `beskar7.provider-id` and before `beskar7.ca`, and only as `power-off`. Any other value MUST be refused: the inspector fails closed, calling no endpoint and touching no disk. An older inspector ignores it and reboots, and the controller keeps the old path for its host (§4.4). Not rendered with `beskar7.mode`. Non-secret. |
| `beskar7.layout` | no (v5) | How the per-host data lands on the target disk. **Absent** means `kairos`: the `COS_OEM` inject of §9.1 step 5. `generic` means the `CIDATA` config drive of §9.5. Rendered right after `beskar7.ca`, and only as `generic` (from `Beskar7Machine.Spec.TargetImageLayout: Generic`); the controller never renders `kairos`, which the inspector MUST accept as the same as absent. Any other value MUST be refused: the inspector fails closed, calling no endpoint and touching no disk. A `v4.x` inspector ignores the parameter, which is why `/bootstrap` gates a `Generic` machine on the reported `contractVersion` (§4.3). Not rendered with `beskar7.mode`. Non-secret. |
| `beskar7.hostname` | with `beskar7.layout=generic` (v5) | The name of the Cluster API `Machine` that owns the `Beskar7Machine`, rendered right after `beskar7.layout=generic` and never without it. The inspector writes it as `local-hostname` in the config drive's `meta-data` (§9.5), so the installed OS names itself, and its Node, after the `Machine`. A single DNS label (`[a-z0-9-]`, at most 63 characters): cloud-init would use only the first label of a dotted name, and the controller finds the Node by the full `Machine` name. An inspector given `beskar7.layout=generic` without it MUST fail closed like an unknown layout. The controller refuses a `Generic` machine whose `Machine` name is not such a label before it claims a host (§9.5). Non-secret. |
| `beskar7.disk` | no | Operator override pinning the target disk — a device path (`/dev/nvme0n1`, or a `/dev/disk/by-id/...` or `/dev/disk/by-path/...` link) or a kernel name (`sda`). The beskar7-inspector initramfs has no udev, so nothing creates those links in it. Since `v0.9.0` that inspector computes the names udev gives each disk from sysfs instead, and takes the disk with exactly the pinned name; a name that no disk or several disks have aborts the run. Up to `v0.8.0` a pin by link fails as missing (§10.2, #350). When **absent**, the inspector auto-selects the smallest eligible disk (§9.1 step 2). When **present**, the inspector MUST resolve it once to its canonical whole-disk kernel device (`/dev/<kname>`, following any `by-id`/`by-path` symlink) and thereafter use *that resolved node* for both validation and the write, so the device validated is the device written (no TOCTOU re-lookup). It MUST use exactly that device and MUST abort — never silently falling back to auto-selection (a wrong pin fails loudly) — if the device is missing, not a block device, **not a whole disk** (a partition, `dm`/loop, or other non-whole-disk node), removable, read-only, **backs the running ramdisk**, or is smaller than the image. The image's size is known only once it streams, so that last check is the §8.1 size bound: the write is capped at the pinned disk's capacity, and an image that does not fit aborts as a size-limit breach. Sourced from the optional `Beskar7Machine.Spec.TargetDisk` field, rendered by `/boot` after `beskar7.ca` when set. Non-secret. |
| `beskar7.disk-min-gb` | no (v5.4) | Smallest allowed size of the target disk, in the report's `sizeGB`, inclusive. Section 5.1. Non-secret. |
| `beskar7.disk-max-gb` | no (v5.4) | Largest allowed size of the target disk, in the report's `sizeGB`, inclusive. Section 5.1. Non-secret. |
| `beskar7.disk-type` | no (v5.4) | Type of the target disk: `HDD`, `SSD` or `NVMe`. Section 5.1. Non-secret. |
| `beskar7.disk-model` | no (v5.4) | Model of the target disk, percent-encoded, with `*` as the only wildcard. Section 5.1. Non-secret. |
| `beskar7.mode` | no (v4.4) | `clean` on a cleaning boot (§4.1, §9.3), or `inspect` on an onboarding boot (v4.5; §4.1, §9.4). **Absent** means a provisioning run, as before v4.4. A cleaning or inspect boot carries none of `beskar7.target`, `beskar7.target-digest`, `beskar7.provider-id`, `beskar7.disk`, `beskar7.disk-*` (v5.4), `beskar7.ip`, `beskar7.layout` (v5), `beskar7.hostname` (v5) or `beskar7.handoff` (v5.2), so the inspector MUST NOT require them in either mode, and MUST NOT act on them if present. Any other value MUST be refused: the inspector fails closed, calling no endpoint and touching no disk. A v4.4 inspector therefore refuses `inspect`. Non-secret. |
| `beskar7.timeout` | no | Inspector-side overall timeout (seconds): one deadline for the run, counted from the start of the inspector. It bounds the calls before the disk write (the report, the `/bootstrap` poll and `/network-data`), not the write. The controller does not render it today. |
| `beskar7.debug` | no | `true` asks for verbose console logging. The log format is not part of the contract, and the inspector has no shell to drop to. The controller does not render it today. |
| `BOOTIF` | no | The provisioning NIC's MAC in the pxelinux/iPXE form `01-aa-bb-cc-dd-ee-ff` (a `01` hardware-type prefix + the MAC with dashes). **Not** a `beskar7.*` key — it is the established netboot convention. `/boot` renders it from a `?mac=<mac>` query the operator's first-stage iPXE appends (e.g. `${net0/mac}`); see §4.1, §8.2. The inspector DHCP-configures the matching interface. **Absent** → a single-NIC host uses its one NIC; a multi-NIC host DHCP-races all links and applies the gatewayed winner (§8.2). `BOOTIF` is the deterministic pin and is the way to select a specific network. Non-secret. |
| `beskar7.ip` | no | Static-network override for DHCP-less / VLAN-pinned provisioning networks. Format: kernel `ip=` subset `<ip>::[<gw>]:<mask>[:<dns>]` where `<ip>` is a dotted IPv4, `<gw>` is an optional dotted IPv4 gateway (omit for a gateway-less net), `<mask>` is a dotted IPv4 netmask or a bare CIDR prefix-length integer (`0`–`32`), and `<dns>` is an optional dotted IPv4 resolver. Sourced from the optional `Beskar7Machine.Spec.StaticIP` field; rendered by `/boot` after `beskar7.disk` or the `beskar7.disk-*` parameters (or after `beskar7.ca` when there are none) when set, and omitted entirely when absent. When `beskar7.ip` is present, the inspector configures the selected provisioning NIC statically and **skips DHCP**. The inspector selects the NIC by `BOOTIF` (when present); a multi-NIC host with `beskar7.ip` but no `BOOTIF` is rejected by the inspector (§8.2). Non-secret. |
| `console` | no | The kernel's own console parameter, **not** a `beskar7.*` key, so the inspector does not parse it; the kernel does. One `console=` per entry of the optional `PhysicalHost.spec.inspector.console` (at most 4, e.g. `console=tty0 console=ttyS0,115200n8`), rendered last on the kernel line of every boot (a claim's, a cleaning and an inspect boot), in the order given, so the last one is `/dev/console`. The kernel writes its messages to every console listed; the order only decides where an inspector's stdout goes, which matters for one that does not write to every active console itself. Absent, the kernel uses its default console, usually VGA only, and a serial console shows nothing after iPXE. Each value matches `^[A-Za-z][A-Za-z0-9]{0,15}(,[0-9]{1,7}([noe][5-8]?r?)?)?$`, checked by the CRD and again by `/boot` before rendering (SEC-7): an invalid value fails the render with the opaque `404`. Non-secret. |
| `loglevel` | no | The kernel's own console log level, **not** a `beskar7.*` key, so the inspector does not parse it. Always rendered as `loglevel=5`, after every other parameter but `console=`, on every boot, with or without `console=`. The kernel prints a message on a console only when its level is below `loglevel`, so `5` keeps the notice-level (5) `Kernel command line:` print, which carries `beskar7.token`, off every console: VGA, serial and a BMC's virtual KVM, any of which can be recorded. Warnings (4) and worse still show, such as a driver's `Direct firmware load for ... failed`. The line stays in the kernel's ring buffer. It does not filter the inspector's own lines, which the inspector writes to the console devices directly. Non-secret. |

The only **secret** on the cmdline is `beskar7.token`. This is acceptable for a
single-purpose, ephemeral, operator-controlled inspection ramdisk (see §8); the
inspector MUST NOT persist the cmdline to durable logs. The bearer token cannot
leak into the provisioned OS's persistent `/proc/cmdline` — v2 reboots via host
firmware (§9), so the target OS boots with its own cmdline carrying no `beskar7.*`
parameters.

### 5.1 Target disk requirements (v5.4)

Four optional parameters describe the target disk of a provisioning run:

```
beskar7.disk-min-gb=400 beskar7.disk-max-gb=2000 beskar7.disk-type=NVMe beskar7.disk-model=ACME%20SSD*
```

They come from `Beskar7Machine.spec.hardwareRequirements.targetDisk`. A field
that is not set renders no parameter.

**Matching.** A disk matches when it meets every parameter present. Both sides
compare the values of the disk's `disks[]` entry exactly as the report carries
them (section 6):

- `beskar7.disk-min-gb`, `beskar7.disk-max-gb`: compared with `sizeGB`, both
  ends included. `sizeGB` is whole decimal GB, rounded down. The inspector MUST
  NOT compare bytes: a "2 TB" disk of 2,000,398,934,016 bytes reports `2000`
  and meets `beskar7.disk-max-gb=2000`.
- `beskar7.disk-type`: equal to `type`, case included.
- `beskar7.disk-model`: matched against the whole `model`, case included. Each
  `*` stands for any run of characters, an empty one too. Every other character
  stands for itself: there is no `?`, no `[...]` and no escape.

**Encoding of the model.** The controller writes every byte outside
`A-Z a-z 0-9 . _ - *` as `%XX` with upper-case hex digits, so a space is `%20`
and `%` is `%25`. The inspector splits the command line on whitespace, decodes
the value once, and only then reads the wildcards. `%2A` is therefore a wildcard
like a plain `*`.

**Valid values:**

| Parameter | Valid value |
|---|---|
| `beskar7.disk-min-gb`, `beskar7.disk-max-gb` | decimal digits only, 1 to 2147483647; the minimum is not above the maximum |
| `beskar7.disk-type` | `HDD`, `SSD` or `NVMe` |
| `beskar7.disk-model` | 1 to 64 printable ASCII characters (`0x20` to `0x7E`) after decoding; each `%` is followed by two hex digits |

The parameters are invalid as a set when any value is invalid or empty, when one
of them is given twice with different values, or when any of them comes together
with `beskar7.disk`.

**Invalid parameters.** The inspector MUST NOT ignore an invalid parameter or
fall back to the smallest disk. It selects no disk and goes on as if none
matched (section 9.1 step 2): the report goes out without `targetDisk`, then
`/provision-failed` (section 4.5) with the reason `invalid target disk
requirements`. An unknown `beskar7.layout` stops the inspector before it calls
any endpoint, and that run ends only on the inspection timeout. Here the report
lets the controller fail the machine at once. The controller also validates the
values before it renders them.

With `beskar7.mode` the inspector ignores all four, valid or not (section 5).

`test/contract/golden_disk_match.json` lists requirements, disks and whether
they match. The matchers of both repositories MUST agree with it.

---

## 6. Inspection report schema (wire format)

The POST body in §4.2. This is the authoritative JSON shape; the controller
decodes it into `InspectionReportRequest` (`controllers/inspection_handler.go`).
Every field is optional except `pciDevices`, which an inspector at `v5.1` or
later always sends, `[]` included, and each of its entries has all five fields,
`numaNode` `0` included. Unknown fields are ignored.

```jsonc
{
  "manufacturer": "string",
  "model": "string",
  "serialNumber": "string",
  "bootModeDetected": "UEFI" | "Legacy",
  "firmwareVersion": "string",
  "cpus": [
    { "id": "string", "vendor": "string", "model": "string",
      "cores": 0, "threads": 0, "frequency": "string" }
  ],
  "memory": [
    { "id": "string", "type": "string", "capacity": "32GiB", "speed": "string" }
  ],
  "disks": [
    { "name": "string", "model": "string", "sizeGB": 0,
      "type": "HDD" | "SSD" | "NVMe", "serialNumber": "string" }
  ],
  "nics": [
    { "name": "string", "macAddress": "string", "driver": "string",
      "speed": "string", "ipAddresses": ["string"] }
  ],
  "contractVersion": "v4.5",   // v4.5, optional
  "systemUUID": "string",      // v4.5, optional
  "bootMACAddress": "string",  // v4.5, optional
  "targetDisk": "string",      // v4.5, optional
  "pciDevices": [              // v5.1 or later, always sent; [] when none or not readable
    { "address": "0000:17:00.0", "vendorID": "10de", "deviceID": "2331",
      "classCode": "030200", "numaNode": 0 }
  ]
}
```
**Optional fields (v4.5).** The inspector SHOULD send these on every report, in
a provisioning run and in inspect mode, and omits any it cannot determine:

- `contractVersion`: the contract version the inspector implements, its
  `CONTRACT_VERSION` (for example `v4.5`).
- `systemUUID`: the SMBIOS Type 1 (System Information) UUID, in the form Linux
  exposes as `/sys/class/dmi/id/product_uuid`: 36 characters, lower-case hex,
  `8-4-4-4-12`, with the first three fields decoded little-endian as SMBIOS
  2.6 and later specify. Omitted when the firmware reports all zeros (not
  present) or all `FF` bytes (not set).
- `bootMACAddress`: the MAC of the provisioning NIC the inspector brought up
  (§8.2), in the `nics[].macAddress` form: the `BOOTIF` NIC when `BOOTIF` is
  rendered, otherwise the single NIC, or on a multi-NIC host the interface that
  won the DHCP race. Without `BOOTIF` on a multi-NIC host it is therefore the
  NIC that reached the callback server, which need not be the one the firmware
  PXE-booted from. Omitted in `--dry-run`, which brings up no network.
- `targetDisk`: the disk the §9.1 step 2 selection picks, given as that disk's
  `disks[].name`. When `beskar7.disk` is rendered (a provisioning run whose
  machine pins a disk), it is the pin as resolved; when it is not (every
  inspect-mode run, and a provisioning run without a pin), it is the
  auto-selected smallest eligible disk, the one a claim without a pin would
  write. With `beskar7.disk-*` (v5.4, section 5.1) it is the smallest eligible
  disk that matches them, and it is omitted when none does. Selection happens
  before the image size is known (§9.1 step 2), so
  `targetDisk` says nothing about whether a given image fits. Omitted when no
  disk qualifies; in inspect mode that is not a failure, and the report is
  still posted.

A v4.5 controller decodes the four fields and tolerates their absence, whether
from an older inspector or from a field the inspector could not determine.
The controller records them in `status.inspectionReport` (#364).

**PCI devices (v5.1).** An inspector at `v5.1` or later MUST send `pciDevices`
on every report, in a provisioning run and in inspect mode:

- `pciDevices`: one entry per PCI function under `/sys/bus/pci/devices`,
  sorted by `address` as a plain string, so the report stays the same across
  retries. The inspector leaves nothing out: bridges (class `06`) and SR-IOV
  virtual functions are listed too. Each entry carries:
  - `address`: the sysfs directory name, `domain:bus:device.function`
    (`0000:17:00.0`). The domain is at least 4 hex digits and can be longer:
    Intel VMD puts NVMe drives in domains such as `10000`.
  - `vendorID`, `deviceID`: the `vendor` and `device` files, 4 lower-case hex
    digits without `0x` (`10de`, `2331`).
  - `classCode`: the `class` file, 6 lower-case hex digits without `0x`:
    class, subclass and programming interface (`030200`).
  - `numaNode`: the `numa_node` file, or `-1` when the kernel does not know
    it or the file cannot be read, whatever the error. Always sent, since `0`
    is a real node.

  The probe reads only the `vendor`, `device`, `class` and `numa_node` files
  of each function. It MUST NOT open `config`, `resource*` or `rom`, load a
  driver or touch a device. There are no names: the ramdisk ships no
  `pci.ids`, and an ID does not depend on its version. GPUs and accelerators
  show up by class (`03`, `12`); DPUs show up by vendor and device ID, because
  on the host they are network controllers (`02`). A vendor ID alone can cover
  more than the cards: `10de` also matches NVSwitch bridges and GPU audio
  functions, so counting GPUs needs the class too. There is no `driver`: the
  ramdisk loads only a fixed list of storage and NIC drivers, so it would
  describe the inspector, not the host.

  | Report | Meaning |
  |---|---|
  | `pciDevices` with entries | every PCI function of the host |
  | `[]` | the inspector found no PCI devices, or could not read `/sys/bus/pci/devices` or one function; inspection goes on |
  | no `pciDevices` | an inspector older than `v5.1` |

  The list is complete or it is `[]`, never partial, since a partial list
  would undercount a requirement. A function whose `vendor`, `device` or
  `class` file returns `ENOENT` or `ENODEV` during the scan was removed (hot
  unplug, a VF torn down) and is skipped. Any other error reading one of those
  three files makes the whole list `[]`. An error reading `numa_node` never
  does: it only sets that entry's `numaNode` to `-1`. A bare-metal host
  always has PCI functions, bridges at least, so `[]` in practice means a read
  failed. The inspector SHOULD log the read error.

A controller at v5.1 or later decodes `pciDevices` and keeps a missing list
apart from an empty one, and a missing `numaNode` apart from node `0`. It treats
a list that breaks §6.1 as `[]` (§4.2). A `hardwareRequirements.pciDevices`
entry checked against a missing or empty list fails with a reason that says the
report lists no PCI devices, never as "found 0". A controller older than v5.1
ignores the field.

**`contractVersion` and the `Generic` layout (v5).** A `v5` controller records
`contractVersion` on the host's report (`status.inspectionReport.contractVersion`).
For a machine with `spec.targetImageLayout: Generic` it is also a requirement:
a report without it, or with a version below `v5`, comes from an inspector
that cannot write the config drive (§9.5), so the controller fails the machine
terminally with `InfrastructureReady=False`, reason
`InspectorContractUnsupported`, instead of moving the host to `Deploying`,
and `/bootstrap` never serves that run (§4.3). The major and minor numbers are
compared; a value that does not parse counts as absent. A `Kairos` machine on an
`http(s)` image ignores the field.

**`contractVersion` and `oci://` images (v5.3).** A machine with an `oci://`
`spec.targetImageURL` needs a report that declares `v5.3` or later, in either
layout. The controller fails it with the same `InspectorContractUnsupported`
otherwise.

> **Implementation status (v4.5):** `InspectionReportRequest` decodes the four
> fields, and the golden report carries them. The controller records all four
> in `status.inspectionReport` (#364), and renders the inspect boot (#289).

> **Implementation status (v5):** `contractVersion` is recorded, and a
> `Generic` machine is gated on it with `InspectorContractUnsupported` (#330).
> A value outside `^v[0-9]{1,4}(\.[0-9]{1,4}){0,2}$` is recorded as `""`.

> **Implementation status (v5.1):** `InspectionReportRequest` decodes
> `pciDevices` (`PCIDevices`, nil when missing; `NUMANode`, nil when missing),
> and the golden report carries it. The controller checks the list against
> §6.1 (`controllers/inspection_pci.go`), records it in
> `status.inspectionReport.pciDevices`, and matches
> `hardwareRequirements.pciDevices` against it (`controllers/hardware_pci.go`).

**`targetDisk` and disk requirements (v5.4).** For a machine
with `spec.hardwareRequirements.targetDisk` the controller finds the `disks[]`
entry that `targetDisk` names and matches it as section 5.1 says, before it
accepts the report. It does not check that the disk is the smallest match. On a
match the run goes on with any `contractVersion`, since an older inspector that
ignored the parameters still picked a disk that fits. Otherwise (`targetDisk`
misses the requirements, is absent, or names no `disks[]` entry) the machine
fails for good, the host never gets `Deploying`, and `/bootstrap` never answers
`200` (section 4.3), so the disk is not touched. The reason is:

| Report | Reason |
|---|---|
| `contractVersion` below `v5.4` or absent, and a disk in `disks[]` matches | `InspectorContractUnsupported`: the hardware is fine, the inspector needs an upgrade |
| anything else | `HardwareRequirementsNotMet` |

A `/provision-failed` sent after such a report changes nothing: the controller
drops it (section 4.5), and the reason above stays.

### 6.1 Validation rules the inspector MUST satisfy

The controller validates the report against `Beskar7Machine.Spec.HardwareRequirements`
(`checkHardwareRequirements` in `controllers/beskar7machine_inspection.go`). To
produce data the controller can evaluate correctly:

- **CPU cores**: the controller sums `cpus[].cores` across the array for
  `MinCPUCores`. The inspector MUST emit one entry **per physical CPU package**
  with that package's real core count — NOT one entry per logical processor, and
  NOT the per-socket core count repeated. (The previous bash inspector got this
  wrong.)
- **Memory capacity**: `memory[].capacity` MUST carry a unit suffix the
  controller accepts: `GB`, `GiB`, `MB`, `MiB`, `TB`, or `TiB`
  (`parseMemoryCapacityGB`). A bare integer is rejected. Emit one entry per
  populated DIMM where SMBIOS Type 17 exposes it.
- **Disk size**: `disks[].sizeGB` is summed for `MinDiskGB`; emit integer GB.
- **NIC IPs**: `nics[].ipAddresses` MUST be a real JSON array of individual
  address strings — not a single comma-joined string.
- **v4.5 optional fields**: when present, `bootMACAddress` MUST equal the
  `macAddress` of one `nics[]` entry, `targetDisk` MUST equal the `name` of one
  `disks[]` entry, `systemUUID` MUST be the 36-character lower-case form above,
  and `contractVersion` MUST be `v` followed by the version number (`v4.5`). A
  value the inspector cannot determine is omitted, never sent empty or guessed.
- **PCI devices (v5.1)**: from an inspector at `v5.1` or later `pciDevices` is
  always present and lists every PCI function, bridges and virtual functions
  included. Each `address` appears once, and the addresses are strictly
  increasing, compared as plain strings. In each entry `address` is
  lower-case `dddd:bb:dd.f` with a domain of 4 to 8 digits,
  `vendorID` and `deviceID` are 4 and `classCode` is 6 lower-case hex digits
  without `0x`, and `numaNode` is always present and `-1` or more. At most
  2048 entries. The controller never truncates: a list over the cap or with an
  entry that breaks these rules is treated as `[]` (§4.2), so the inspector
  sends the whole list or `[]`. When `/sys/bus/pci/devices`, or a function the
  scan did not see removed, cannot be read the inspector sends `[]`, never
  `null`.

---

## 7. Single-use semantics (boot nonce)

- The nonce is consumed on first successful `/boot` fetch by setting
  `Status.Bootstrap.BootNonceConsumedAt` together with
  `Status.Bootstrap.BootNonceConsumedHash`, the hash of the nonce consumed. The
  consume MUST be atomic (optimistic-locked) so two concurrent fetches cannot both
  treat the nonce as fresh. Note: the existing inspection/bootstrap annotation
  writes deliberately drop optimistic locking (single unique writer); the consume
  is the opposite situation — a Conflict is the desired outcome and MUST be
  enforced.
- The consume record describes one nonce: the nonce in the host's
  bootstrap-token Secret is consumed only while its SHA-256 equals
  `BootNonceConsumedHash`. `Status.Bootstrap`
  outlives a claim, so a re-claimed host's fresh nonce is minted next to the
  record of the nonce before it, and that record MUST NOT count for the fresh
  nonce — otherwise `/boot` records nothing for it and the controller treats it
  as spent before anything has fetched it. Nothing clears the record (a
  reconciler clearing it without an optimistic lock could erase a consume
  `/boot` had already recorded); the fresh nonce's first fetch replaces it. A
  record with no `BootNonceConsumedHash`, written before the field existed, is
  read the safe way by each side: `/boot` records the current nonce's consume
  afresh, and the controller never reuses a nonce such a record might describe.
- The consume record also names the client that consumed the nonce
  (`Status.Bootstrap.BootNonceConsumedClientHash`, an HMAC-SHA256 of the client
  address keyed with the nonce, so the record reveals nothing about the address
  to anyone who does not hold the nonce). A double-fetch from **that same
  client** (race loser, or a legitimate retry) within **2 minutes** of the
  consume is benign and MUST return identical content (§4.1). Any other fetch of
  a consumed nonce gets the opaque failure, even before the nonce expires, so a
  nonce read off the provisioning network is worth nothing once the host has
  fetched it, unless the reader can also send from the host's address within
  those 2 minutes (D-031). A record that names no client was written before
  D-031 and re-serves to nobody. A second fetch for a **different** host's nonce is
  impossible by construction (per-host nonce).
- Re-provision (reboot, inspection-timeout retry, delete-and-recreate) MUST mint
  a **fresh** nonce (and fresh bearer token) — there is no "un-consume" path.
- The consume is a direct status write by the `/boot` handler, under an
  optimistic lock and retried on a conflict (`controllers/boot_handler.go`). It
  is the one callback handler that writes `PhysicalHost.Status`: the others
  leave a bound annotation for the reconciler (§3).

---

## 8. TLS and reachability

- **All eight endpoints are HTTPS-only.** The inspector MUST verify the callback
  server's certificate against the CA delivered inline via `beskar7.ca` or
  `beskar7.ca-der` (v5.5). Below, `beskar7.ca` stands for either.
  The inspector MUST NOT offer or use an insecure-skip-verify option for the
  inspection POST or bootstrap GET — those carry/return cluster join secrets and a
  MITM there is a cluster compromise. This mirrors the `RedfishConnection` posture
  where `InsecureSkipVerify` and `caBundleSecretRef` are mutually exclusive
  (`controllers/bmc_access.go`).
- **External reachability**: the bare-metal host reaches the callback over an
  externally-routable address (LoadBalancer/NodePort/Ingress), NOT cluster DNS.
  `beskar7.api` MUST be that external address, and the callback serving cert MUST
  have a SAN covering it. The current `--bootstrap-url-base` default
  (`https://capb7-controller-manager.capb7-system.svc:8082`) is unreachable
  from bare metal and a `.svc`-only cert forces operators toward insecure-skip —
  operators MUST override it (the manager SHOULD warn at startup if it is a
  `.svc` name).
- **Serving-cert structure (the inspector verifies with rustls/webpki, which is
  stricter than OpenSSL)**: the callback serving cert MUST be a non-CA **leaf**
  (`basicConstraints: CA:FALSE`, `extendedKeyUsage: serverAuth`) issued by a
  separate CA, and `beskar7.ca` MUST be that **issuing CA**, not the leaf. A
  single self-signed cert that is its own CA (`CA:TRUE`) used as both the served
  cert and `beskar7.ca` is **rejected** by the inspector at the TLS handshake
  even though `curl`/OpenSSL accept it — webpki requires the end-entity to differ
  from the trust anchor. cert-manager and the chart's self-signed path
  (`genCA` + `genSignedCert`, with `ca.crt` in the secret so `/boot` sources the
  CA, not the leaf) both satisfy this; a hand-rolled cert dir with only a
  self-signed `tls.crt` and no `ca.crt` does NOT.
- **Chainload hop**: the operator's boot infrastructure serves the per-host iPXE
  script (containing the `/boot/...{nonce}` URL) and the kernel/initrd. That hop
  MUST be HTTPS — it carries the nonce in the clear otherwise, and a plain-HTTP
  kernel/initrd hop is an OS-image MITM. The controller does not enforce this for
  `InspectionImageURL` (§4.1); `docs/ipxe-setup.md` uses HTTPS throughout.
- **TOFU on `/boot`**: the `/boot` fetch precedes the inspector having the CA (the
  CA is delivered by `/boot`), so that single request is trust-on-first-use for
  the callback cert. This is acceptable because `/boot` carries no host secret
  (the nonce is already on the wire by assumption) and the downstream POST/GET
  re-verify against the delivered CA. The inspector MUST NOT cache the TOFU cert
  as a trust anchor across boots.

### 8.1 Target-image integrity (digest pinning, not TLS)

The target OS image (`beskar7.target`) is a **distinct trust domain** from the
callback endpoints and is integrity-checked by **content digest**, not transport
security:

- The image MAY be served over plain HTTP. Its integrity **and authenticity**
  come entirely from `beskar7.target-digest` (`sha256:<hex>`, §5), which the
  inspector receives over the same verified-TLS-derived channel as the rest of the
  cmdline (rendered by `/boot`, whose nonce/CA chain is the trust root). The digest
  is the *only* thing binding the image bytes to the operator — there is no
  signature — so the operator MUST compute `beskar7.target-digest` over the exact
  artifact served at `beskar7.target` (a pinned, immutable image; never a mutable
  `latest`-style URL whose bytes can change out from under the digest).
- **Scheme and redirects.** `beskar7.target` MUST be an `http://` or `https://`
  URL, or *(v5.3)* an `oci://` reference, which §8.3 covers. The inspector MUST reject any other scheme (`file://`, `unix://`, etc.) and
  MUST NOT follow a redirect that changes scheme or host to a non-`http(s)` target;
  the digest gate MUST hold across any redirect that is followed. This prevents a
  plain-HTTP MITM from redirecting the fetch to a local path or an internal address
  (SSRF) — the inspector has no webpki roots and cannot rely on TLS to stop it.
- The inspector's TLS trust store carries **only** the cmdline-delivered callback
  CA (§8) — it has **no** public webpki roots. It therefore cannot, and MUST NOT,
  attempt to verify a TLS certificate for an arbitrary operator image host. The
  image fetch MUST use the digest as its only integrity check.
- **Verification model (stream-to-disk, gate the reboot — not the write).** The
  image is a multi-GB whole-disk raw; the inspector MUST NOT buffer it in RAM/tmpfs.
  It streams the download directly to the target disk while computing the SHA-256
  incrementally over the same byte stream, then compares the computed digest to
  `beskar7.target-digest` with a full-length, exact byte comparison (constant-time
  is **not** required — the digest is public, not a secret) once the write
  completes. The integrity gate is on the **boot decision**, not the disk write:
  only a verified-matching digest permits the inspector to proceed to mount
  `COS_OEM`, inject the user-data, and reboot. On any mismatch, short read, or
  size-limit breach the inspector MUST abort — it MUST NOT mount the image, MUST
  NOT inject the user-data, and MUST NOT reboot the host. A digest-failed write
  leaves the disk unbootable **by design**: the host falls back to PXE and the next
  provisioning attempt mints a fresh nonce (§7) and overwrites the disk. (Writing
  the unverified bytes to disk is safe because the image carries no secret and the
  host never boots them.)
- **Size bound (DoS).** The inspector MUST enforce a maximum image size (a build
  default; no §5 cmdline override is defined in v2) and MUST abort the download
  once it is exceeded, rather than writing or hashing unbounded bytes. The bound
  SHOULD also be capped by the selected target disk's capacity (a whole-disk image
  larger than the disk can never deploy). A plain-HTTP MITM cannot forge the digest,
  but absent a bound it can serve an unbounded body to exhaust the target disk or
  stall provisioning — a pre-verification DoS.
- **Digest format.** `beskar7.target-digest` MUST match `^sha256:[0-9a-f]{64}$`
  (lowercase-normalized before compare). The inspector MUST reject a malformed,
  truncated, or non-`sha256:` digest outright. Only `sha256:` is accepted in v2; a
  stronger or multi-digest scheme is a contract bump, not a silent client
  extension.
- This mirrors the image-handoff posture of Ironic / Metal³ / Tinkerbell, where
  the OS image is a public, non-secret artifact pinned by checksum rather than
  authenticated by TLS. It is acceptable **only** because the image carries no
  secret: the per-host secret (the CAPI join data) arrives separately via the
  verified-TLS `/bootstrap` GET and is injected locally (§9), never embedded in
  the published image.

### 8.2 Network bring-up (the inspector configures its own networking)

The §4 endpoints assume the inspector can reach `beskar7.api`, but the inspector
boots with the provisioning NIC **down and unaddressed**. It MUST therefore
configure networking itself, in Phase 1, **before** the inspection POST:

- **The kernel's `ip=` autoconfiguration MUST NOT be relied upon.** The inspector
  ships a minimal initramfs and loads NIC drivers as modules *after* boot (a
  packaging decision: the distro kernel builds them modular), which is past the
  kernel's ipconfig stage — so kernel-level DHCP cannot bring the link up. The
  inspector brings the link up and acquires an address itself.
- **DHCP is the network mechanism.** The inspector runs a one-shot DHCP exchange
  on the provisioning NIC (the provisioning network is, by construction, the
  DHCP/PXE environment the host already booted from), then applies the leased
  address + default route. No `dhclient`/`udhcpc` — it is done natively, in
  keeping with the single-purpose ramdisk.
- **NIC selection** is by `BOOTIF` (§5): the MAC of the interface that PXE-booted,
  which `/boot` renders from the operator iPXE's `?mac=` query (§4.1) — the
  deterministic pin and the recommended path. When `BOOTIF` is **absent**: a
  single-NIC host uses its one NIC; a **multi-NIC** host brings every link up,
  runs DHCP on all of them concurrently, and applies the winner — preferring a
  lease that carries a default gateway (that network routes toward `beskar7.api`),
  then the lowest-sorted interface name. Only the winner is left addressed; the
  losing links are brought back down. So a multi-NIC host can provision without
  `BOOTIF`, but `BOOTIF` removes the ambiguity (and is the way to pin a specific
  network when several offer gatewayed leases).
- **DNS / `beskar7.api` form.** The inspector writes the DHCP option-6 servers to
  `/etc/resolv.conf`, so a hostname `beskar7.api` resolves. Operators SHOULD
  nonetheless use an **IP-literal** `beskar7.api` (the controller renders
  `--bootstrap-url-base` verbatim, so set that to an IP literal): a hostname additionally
  relies on the semi-trusted DHCP-supplied resolver. Confidentiality is unaffected
  either way — the downstream POST/GET still verify against the cmdline-delivered
  CA (§8.1), so a misdirected hostname **fails the TLS check** rather than leaking
  the join secret. When DHCP offers no option-6 servers, no `/etc/resolv.conf` is
  written and a hostname `beskar7.api` fails at the report POST — use an
  IP-literal.
- **Trust.** DHCP is unauthenticated and the provisioning L2 is **semi-trusted**:
  a rogue DHCP server can deny or misdirect provisioning (a DoS), but it CANNOT
  break join-secret confidentiality — that is gated by the verified-TLS
  `/bootstrap` GET against the cmdline-delivered CA (§8), not by the network. This
  is the same residual the boot-nonce L2 exposure already accepts (§11).
- **Static-network path (v3, `beskar7.ip`).** DHCP is the default; the
  `beskar7.ip` param is the alternative for DHCP-less or VLAN-pinned provisioning
  networks where no DHCP server is present. When `beskar7.ip` is set (rendered from
  `Beskar7Machine.Spec.StaticIP` by `/boot`, §5), the inspector configures the
  selected NIC statically with the given address, gateway, mask, and optional
  resolver, and **skips DHCP entirely**. NIC selection still follows the `BOOTIF`
  pin (§5, §8.2 above) — a multi-NIC host supplying `beskar7.ip` without `BOOTIF`
  is ambiguous and MUST be rejected by the inspector (it cannot know which NIC to
  configure statically). Single-NIC hosts work without `BOOTIF`. The
  confidentiality model is unchanged: the static address is delivered over the same
  verified-TLS `/boot` channel as the rest of the cmdline; a MITM on the
  provisioning L2 cannot lift the join secret from the `/bootstrap` GET regardless
  of whether DHCP or static addressing is used.

Deferred (§11): VLAN-tagged provisioning networks.

### 8.3 OCI image source (v5.3)

With `beskar7.target=oci://<registry>[:<port>]/<repository>[:<tag>]` the image is
a raw disk stored as an OCI artifact, in chunks or as one layer. The trust model is
§8.1's: the manifest is pinned by `beskar7.target-digest`, the manifest pins every blob by
digest, and neither TLS nor the registry is trusted. Where this section and §8.1
differ, this one applies to an `oci://` image.

**The artifact.** It is an OCI image manifest
(`application/vnd.oci.image.manifest.v1+json`) in the
[OCI disk image format](oci-disk-image.md), which is the full specification:

| Part | Type | Meaning |
|---|---|---|
| `artifactType` | `application/vnd.rawdisk.image.v1` | Marks the manifest as a disk image. |
| config | `application/vnd.rawdisk.config.v1+json` | JSON: `totalSize` (disk bytes), `chunkSize` (informational), `format` (`raw`), `osType` (optional, informational). |
| layer | `application/vnd.rawdisk.chunk.v1` | Uncompressed bytes of one range of the disk. The `rawdisk.chunk.offset` annotation holds its byte offset as a decimal string. |

Layer order has no meaning. A range no layer covers is all zeros. An all-zero disk
has only the `application/vnd.oci.empty.v1+json` placeholder layer, which carries
no data.

The inspector MUST also accept the names KubeSwift's `swiftctl image publish`
writes, as [aliases](oci-disk-image.md#kubeswift-names), and MUST refuse a manifest
that mixes the two sets, offset annotations included.

With the neutral names the image MAY be a
[single layer](oci-disk-image.md#one-layer-images). A lone chunk without an offset
starts at 0. The config MAY be the empty one (`application/vnd.oci.empty.v1+json`)
if there is exactly one chunk and it is at offset 0; `totalSize` is then the size
of that layer. In every other case a missing offset or an empty config is an error.

**Resolving it.** The inspector MUST:

1. Fetch the manifest by `beskar7.target-digest`, never by tag. The tag is
   informational. A digest inside the reference is not allowed.
2. Check that the manifest bytes hash to `beskar7.target-digest` before it parses
   them, and refuse a manifest over 4 MiB, an image index, and any other
   `artifactType`, config or layer type.
3. Fetch the config, at most 64 KiB, and check its size and digest. The empty
   config of a one-layer image is not fetched.
4. Refuse the image, **before it writes anything**, unless `format` is `raw`
   (when there is a config), `totalSize` is above zero and no larger than the target disk, and every chunk
   has a valid offset, ends within `totalSize` and overlaps no other chunk.
   `totalSize` and every offset MUST be multiples of 512.

`totalSize`, capped by the disk, is the size bound for an `oci://` image. The build
default of §8.1 does not apply.

**Writing it.** The inspector MUST:

1. Stream each chunk to its offset on the target disk and check its size and
   SHA-256 against the layer descriptor. It MUST NOT hold a whole chunk in memory.
2. Make every range up to `totalSize` that no chunk covers read as zeros
   (`BLKZEROOUT`, for example). The disk can hold a previous tenant's data, which
   would otherwise end up inside the new OS, an old join secret included.
3. Abort on any mismatch, short read or failed write, as after a digest mismatch
   in §8.1: no mount, no inject, no reboot.

Once every chunk is verified and every gap is zeroed, the digest check of §9.1
step 5.2 has passed, and the run continues from there in either layout.

**Talking to the registry.**

- The registry MUST allow anonymous pulls. On a `401` with a `Bearer` challenge the
  inspector MUST support the anonymous token flow: get a token from the challenge's
  `realm`, which MUST be an `http(s)` URL, and repeat the request with it. No
  credentials are ever sent.
- The reference does not say whether the registry speaks TLS. The inspector tries
  `https` first, unverified like every image fetch (§8.1), and then `http` if the
  connection or the handshake fails. It MUST NOT fall back because of an HTTP
  status. An attacker who forces the fallback gains nothing the digests do not
  already stop.
- Registries redirect blobs to other hosts. The inspector MUST follow redirects to
  `http(s)` URLs, with a small fixed limit, and MUST NOT send the registry token to
  another host. It SHOULD refuse a redirect or a `realm` on another host than the
  registry's when that host has a loopback, link-local or unspecified address.
- The inspector MAY retry a request a bounded number of times within the run. A
  blob is written again to the same offset, so this is not the provisioning retry
  §12 rules out.

**Controller side.** `/boot` renders the reference as given, after checking it
against the form above. The CRD refuses `oci://` together with
`spec.targetImageDigestURL`. `spec.inspectionImageURL` stays `http(s)` only.

---

## 9. Inspector required behavior (client contract)

### 9.0 Role of the inspector

The inspector is the **only in-band component** in a Beskar7 provisioning cycle —
the one piece of Beskar7 that runs *on* the bare-metal host. The BMC/Redfish
channel does power and boot-source control only (out-of-band); the controller
runs in the management cluster (out-of-band). Everything that requires being
inside the host — reading firmware inventory, choosing a disk, writing the OS,
planting the join secret — is the inspector's job. Without it, Beskar7 is a
netboot installer, not a Cluster API infrastructure provider.

The inspector has exactly three irreducible responsibilities, run in **two
phases**:

- **Phase 1 — Enroll & inspect (always).** Parse the cmdline, probe hardware from
  firmware truth, select a target disk, and POST the report. This populates
  `PhysicalHost.Status`, lets the controller gate `HardwareRequirements`, and
  records which disk will be written. Phase 1 is idempotent and side-effect-free
  on the host's disks.
- **Phase 2 — Provision (only when bootstrap data is ready).** Fetch the CAPI
  bootstrap user-data, write the digest-pinned target image to the selected disk,
  inject a per-host config embedding that user-data into the image's `COS_OEM`
  partition, and reboot the host into the provisioned OS. Phase 2 is the only
  destructive phase and the only one that handles the join secret.

`--dry-run` runs **Phase 1 only** (steps 1–3 below), making no destructive change
and never rebooting — this is the CI / report-only mode.

Inspect mode (`beskar7.mode=inspect`, v4.5) is the production form of the same
idea: Phase 1 only, for a host nobody has claimed yet, then power off (§9.4).

### 9.1 Required steps

The inspector MUST:

1. Parse the §5 cmdline params from `/proc/cmdline`, then **bring up the
   provisioning network** (§8.2): load the NIC driver, select the interface by
   `BOOTIF` (or the single NIC, or by DHCP-racing all links on a multi-NIC host),
   DHCP for an address, apply the leased address + default route, and write any
   DHCP-supplied DNS to `/etc/resolv.conf` — so the callback is reachable for step
   3. (`--dry-run` skips network bring-up; the CI host is already networked.)
2. Probe hardware natively (SMBIOS/DMI via `/sys/firmware/dmi/tables`, plus `/sys`
   and `/proc`) and build the §6 report satisfying §6.1. **Select the target disk**:
   if `beskar7.disk` is set, resolve it once to its canonical whole-disk kernel node
   (§5) and use exactly that device — aborting if it is missing, not a block device,
   not a whole disk (partition/`dm`/loop), removable, read-only, backs the running
   ramdisk, or smaller than the image, and never silently falling back; otherwise
   auto-select the **smallest** eligible whole disk, excluding partitions, virtual
   devices (`loop`, `ram`, `zram`, `dm`, `md`), removable/USB media, read-only or
   empty devices, and any device backing the running ramdisk. *(v5.4)* With any
   `beskar7.disk-*` parameter, only the eligible disks that match all of them
   (section 5.1) are candidates, and the smallest of those is taken. Between disks
   of the same size the first by kernel name wins. If none matches, the inspector
   MUST NOT fall back to another disk: it sends the report without `targetDisk`,
   then `/provision-failed` (section 4.5) with the reason `no disk matches the
   requirements`, and never asks for `/bootstrap`. The inspector selects
   before it posts the report, so in either mode it does not yet know the image's
   size, and it never sees `MinDiskGB`, which the controller checks against the
   report's summed `disks[].sizeGB` (§6.1). Whether the image fits is settled by the
   write: it is capped at the selected disk's capacity (§8.1), so an image too large
   for the disk aborts there as a size-limit breach, which the inspector reports
   through `/provision-failed` (§4.5) with the reason `image too large`. *(v5.3)* An
   `oci://` image declares its size, so the same refusal comes before the write
   (§8.3). The
   inspector MUST log (non-secret) which disk it chose and why, and MUST refuse to
   provision if no disk qualifies.
3. `POST` the report to `{api}/api/v1/inspection/{ns}/{host}` with the bearer
   token over verified TLS; treat **202** as success; retry transient failures
   with backoff within `beskar7.timeout`. A `401`, or any other
   `4xx` except `408` and `429`, ends the run.
4. *(Phase 2)* `GET` `{api}/api/v1/bootstrap/{ns}/{host}` with the same bearer
   token over verified TLS to fetch the CAPI user-data. *(v4.3)* Then `GET`
   `{api}/api/v1/network-data/{ns}/{host}` the same way and keep the bytes in
   memory, before the disk write, handling the status as §4.6 says.
5. *(Phase 2)* Deploy the OS to the selected disk. *(v5)* With
   `beskar7.layout=generic`, the per-host data goes to a `CIDATA` config drive
   instead of `COS_OEM`: steps 1, 2, 6 and 7 apply as written, and §9.5
   replaces steps 3, 4, 5 and 8. *(v5.3)* For an `oci://` image §8.3 replaces
   steps 1 and 2, in either layout.
   1. Stream `beskar7.target` (scheme/redirect-restricted per §8.1) directly to the
      selected target disk, computing its SHA-256 incrementally and enforcing the
      §8.1 maximum-size bound. The inspector MUST NOT buffer the whole image in
      RAM/tmpfs.
   2. After the write completes, verify the computed digest against
      `beskar7.target-digest` (full-length exact compare, §8.1). On mismatch, short
      read, or size-limit breach the inspector MUST abort: it MUST NOT mount,
      inject, or reboot — the unbootable disk is recovered on the next provisioning
      attempt (§7, §8.1).
   3. Re-read the partition table of the **selected target disk** and locate the
      `COS_OEM` partition **by enumerating that disk's own partitions only** — NOT by a
      system-wide filesystem-label scan. The inspector MUST find the partition whose
      `COS_OEM` filesystem label lives on a partition node whose parent block device is
      the selected target disk, and MUST verify that parentage before mounting. If the
      target disk has no `COS_OEM` partition after the image write, the inspector MUST
      abort — it MUST NOT search other disks or mount a `COS_OEM` belonging to a
      different device (an attacker-supplied or pre-existing disk could otherwise carry
      a `COS_OEM` label and capture the join secret). Mount the verified partition with
      `nodev,nosuid,noexec` and write the fetched user-data as a single **numbered
      Kairos cloud-config file**, `99_beskar7.yaml`, on it. The `99_` prefix orders it
      after the image's baked-in OEM configs so the per-host config takes precedence.
      The file content MUST be a valid Kairos cloud-config; the bootstrap Secret's
      `data["value"]` is placed byte-verbatim and MUST already be a valid Kairos
      `#cloud-config` (D-014 — see §11 for the closed design note). The inspector
      **places** the user-data rather than transcoding it. The user-data MUST be written **only** to the verified target
      `COS_OEM` partition — never to the ramdisk's durable storage or logs — and the
      written file MUST be root-owned with mode `0600`.
   4. *(v4.2)* On the same mounted `COS_OEM` partition, write `beskar7.provider-id`
      **verbatim** to `/oem/beskar7/provider-id`: exactly the bytes of the cmdline
      value (`b7://{ns}/{host}`), **no trailing newline**, mode `0600`, root-owned.
      No new mount, no new fetch — this happens inside the same mount session as
      step 3's `99_beskar7.yaml` write, before `fsync`/unmount (step 5). This is
      non-secret (unlike the user-data), so it MAY be logged for debugging, but the
      inspector SHOULD NOT do so routinely.

      *(v4.3)* If step 4 fetched network data (`200`), write it **verbatim** to
      `/oem/beskar7/network-data` in the same mount session, mode `0600`,
      root-owned. On `404`, write no file and remove any
      `/oem/beskar7/network-data` the image already carries, so the host never
      comes up with another host's addresses. The inspector MUST NOT log the
      bytes.
   5. `fsync` the written files **and** their containing directory, unmount the
      `COS_OEM` partition, and **zero the in-memory user-data buffer**. The
      `COS_OEM` partition MUST be unmounted and the user-data buffer MUST be
      zeroed before the provisioned callback fires. *(v4.3)* The network data
      also comes from a Secret, so the inspector SHOULD zero its buffer too.
   6. `POST` the provisioning-complete callback to
      `{api}/api/v1/provisioned/{ns}/{host}` with the same bearer token over
      verified TLS (§4.4). Treat **202** (any `2xx`) as success. The deploy is already
      committed at this point, so the only question is whether the controller has
      been told, and the call is idempotent (§4.4): the inspector SHOULD retry a
      transport-level failure or a transient status (`408`, `429`, `5xx`) with
      bounded backoff (the reference inspector makes up to 12 attempts of up to 30 s
      each, waiting 0.5 s before the first retry and doubling the wait up to 8 s, and
      it starts a retry only if that attempt can end within 150 s of the first one
      starting — 2.5 minutes at worst). Any other status,
      such as a `401`/`403` from a token that expired during a long deploy (§3), or a
      call still failing once the retries are exhausted, is fatal: the inspector MUST
      NOT proceed to `reboot(2)`, or to the power-off of the `v5.2` handoff, and it
      stops with the disk as it is (step 8 does not
      apply). The controller then fails the machine with `DeploymentTimedOut`, or, if
      it took a call whose responses were all lost, has marked the machine provisioned
      for a host that never boots, which the `MachineHealthCheck`'s
      `nodeStartupTimeoutSeconds` replaces (§13).
   7. `reboot(2)`. The `COS_OEM` partition MUST be unmounted before `reboot(2)` on
      every path. The host firmware boots the provisioned OS; Kairos applies the
      injected config on first boot. (`kexec` is an optional future speed
      optimization — see §11 — not a contract requirement.)
      **With `beskar7.handoff=power-off` (v5.2)** the inspector does not reboot.
      It sets the UEFI `BootNext` variable to the boot entry of the disk it
      wrote, then powers the host off. A `BootNext` it cannot write is logged
      and does not stop the power-off: the disk's boot entry and the `/boot`
      refusal (§4.1) still bring the host to the disk. If the power-off fails,
      the inspector parks, and the controller forces the host off (§4.4).
   8. **Failure cleanup.** If a step fails while `COS_OEM` is mounted (the
      `99_beskar7.yaml` write, the `provider-id` write, the `network-data` write,
      `fsync`), the inspector MUST remove the partial `99_beskar7.yaml` (and, if
      written, the partial `provider-id` and `network-data` files) and unmount
      `COS_OEM` before it stops — it MUST NOT leave the join secret on a
      mounted-then-abandoned partition
      or in the partial file. The user-data buffer MUST still be zeroed on this path.
      A failed provisioned callback (step 6) is not a cleanup trigger: by then both
      files are complete and `COS_OEM` is unmounted (step 5), and the controller may
      have taken the call, so the inspector leaves the disk as it is and does not call
      `/provision-failed` (§4.5). The join secret stays on the disk until the host is
      re-provisioned, as it does after any release (`SECURITY.md`, no disk
      sanitization on host release).
7. Never log the bearer token, the nonce, the cmdline, or the bootstrap/user-data
   bytes. The inspector MUST NOT let the bearer token or the user-data/join secret
   reach swap or any durable medium: the ramdisk MUST run swapless, or the inspector
   MUST `mlock` and zero those buffers.
8. Provide a `--dry-run` / report-only mode that performs steps 1–3 (Phase 1) and
   then exits **without** fetching bootstrap data, writing any disk, POSTing the
   provisioned callback, or rebooting (for CI without real firmware or a real
   target disk).

      > **Who consumes this.** beskar7 only *writes* the artifact; turning it into a kubelet
      > `--provider-id` is operator-side. The verified pattern is a **yip-format** stage baked into
      > the target image (`examples/kairos-providerid-stage.yaml`), not a `#cloud-config` `stages:`
      > block in the bootstrap Secret — Kairos silently ignores the latter. It must also run before
      > the distro first starts, because `Node.spec.providerID` is immutable after registration.
      > On k0s the same artifact is consumed by `examples/kairos-k0s-providerid-stage.yaml`, which
      > patches the Node right after it registers instead — the Kairos k0s provider drops the
      > kubelet flag, and setting a still-empty `providerID` is allowed.

### 9.2 Phase 1 → Phase 2 transition (bootstrap readiness)

The bootstrap user-data is produced asynchronously by the CAPI bootstrap provider
and is **not** guaranteed to exist when the inspector finishes Phase 1. The
controller also holds it back until the machine has accepted the inspection
report (§4.3). The `/bootstrap` endpoint returns an **opaque `404`** for the not-ready case *and* for
genuine resolution failures (§4.3) — it gives the inspector no oracle to tell them
apart. The inspector therefore MUST treat the GET as a **poll**, not a one-shot:

- A `404` (or `5xx`) on `GET /bootstrap` means **not ready yet**: the inspector
  MUST retry with backoff, not abort. A `200` carrying user-data is the signal to
  enter Phase 2 (step 5).
- The inspector MUST bound the poll by what is left of `beskar7.timeout` (or of a build default). On
  timeout it MUST NOT write the disk; it stops or powers off, a non-destructive
  failure that the controller observes as an inspection/provisioning timeout (it
  re-mints a fresh nonce + token on the next attempt, §7).
- A `401`/`403` is **not** retryable the same way — it indicates an expired or
  wrong bearer token (the 60-min token lifetime, §3); the inspector MUST abort
  rather than spin (the controller must re-provision with a fresh token).
- The inspector holds no durable state between attempts: a timed-out host is
  re-driven by the controller (re-PXE → fresh nonce/token → re-inspect), not by
  the inspector retrying across reboots. There is no in-ramdisk persistence of the
  poll position.

### 9.3 Clean mode (v4.4)

With `beskar7.mode=clean` on the cmdline the inspector:

1. Brings up the network (§8.2) and MUST NOT call `/inspection`, `/bootstrap`
   or `/network-data`, and MUST NOT fetch or write any image.
2. Waits for the disk list to settle, then, for every whole disk that target
   selection would accept (physical, non-removable, writable, not backing the
   running ramdisk), zeroes at least the first and the last 8 MiB of the disk
   and of every partition on it. The disk's last range removes the GPT backup
   header, and the partition ranges remove filesystem, RAID and LVM signatures.
   Nothing stale boots or assembles afterwards, but the data blocks, including
   `/oem/99_beskar7.yaml` with the previous join secret, stay on the disk and
   are recoverable. No eligible disk at all is a failure. It is **not** a secure
   erase and MUST NOT be described as one.
3. Calls `/cleaned` (§4.7) when every disk was wiped, or `/clean-failed`
   (§4.8) when any was not.

The controller fails a run that reports nothing within `--cleaning-timeout`
(default 20 min) with `HostCleaned=False`, reason `CleaningTimedOut`, and
holds the host like a reported failure.

### 9.4 Inspect mode (v4.5)

With `beskar7.mode=inspect` on the cmdline the inspector runs Phase 1 for a
host nobody has claimed, so its report is on the `PhysicalHost` before any
claim (#284). It:

1. Parses the cmdline without requiring `beskar7.target`,
   `beskar7.target-digest` or `beskar7.provider-id`, and acts on none of them,
   nor on `beskar7.disk` or `beskar7.ip`, if present (§5). Brings up the
   network (§8.2); an inspect boot carries no `beskar7.ip`, so this is DHCP.
2. Probes the hardware, selects the target disk as §9.1 step 2 does (always by
   auto-selection, since no `beskar7.disk` is rendered) without writing it, and
   builds the §6 report with the v4.5 fields. No eligible disk is not a
   failure: `targetDisk` is omitted.
3. `POST`s the report to `/inspection` (§4.2) as in §9.1 step 3: **202** is
   success, a transient failure is retried with backoff within
   `beskar7.timeout`, and a `401` ends the run without a retry.
4. SHOULD power the host off, once the report is accepted or the inspector
   gives up. Ending the run is the controller's job: it forces the host off
   through the BMC once it has applied the report, or on its onboarding
   timeout. The power-off only keeps the host from sitting in the ramdisk
   until then.

In inspect mode the inspector MUST NOT call `/bootstrap`, `/network-data`,
`/provisioned`, `/provision-failed`, `/cleaned` or `/clean-failed`, MUST NOT
fetch or write any image, and MUST NOT write, wipe or partition any disk,
write the ESP or change the firmware boot entries. There is no failure
callback: an inspector that cannot report stops or powers off, and the
controller ends the run on its onboarding timeout (`--onboarding-timeout`,
default 10 min).

**Older inspectors.** A v4.3 or older inspector given an inspect boot fails
`MissingRequired` on the absent `beskar7.target`, and a v4.4 inspector refuses
`beskar7.mode=inspect` as an unknown value (§5). Neither reports nor touches a
disk, so the controller sees an onboarding timeout and nothing on the host has
changed.

### 9.5 Generic layout (v5)

With `beskar7.layout=generic` the image is a plain cloud image (Ubuntu, Debian,
RHEL-like), which has no `COS_OEM` and reads its first-boot configuration with
cloud-init. The inspector hands cloud-init the per-host data through a NoCloud
config drive: a small vfat partition labelled `CIDATA` that it adds at the end
of the target disk. Like `COS_OEM`, the drive lives on the target disk only,
holds the join secret, and is cleaned up on failure. The artifact is pinned by
[`test/contract/golden_config_drive_artifact.json`](../test/contract/golden_config_drive_artifact.json).

The target image's cloud-init MUST have `NoCloud` in its datasource list.
Generic cloud images do; cloud-specific builds (Ubuntu's AWS or Azure images,
for example) pin their own cloud's datasource and ignore `CIDATA`.

After §9.1 step 5.2 (the digest matched), the inspector MUST:

1. Re-read the partition table of the **selected target disk**. The image MUST
   carry a GPT or an MBR partition table; anything else aborts. On GPT, the
   image's backup header sits where the image ended, not at the end of the
   disk: the inspector MUST move it to the end of the disk (the `sgdisk -e`
   operation) before it adds a partition.
2. Add one partition at the **end** of the disk: 8 MiB, never more than 16
   MiB, ending at the last usable sector and starting on a 1 MiB boundary, in
   the free space after the image's last partition. GPT: type
   `EBD0A0A2-B9E5-4433-87C0-68B6B72699C7` (basic data), partition name
   `CIDATA`. MBR: a free primary slot, type `0x0e` (FAT16, LBA; cloud-init
   finds the drive by its label, so the type is informational). No free space,
   or no free MBR slot, aborts. An MBR image on a disk larger than MBR can
   address (2^32 sectors, 2 TiB with 512-byte sectors) also aborts, with a
   reason naming the config drive: the partition could not sit at the end of
   the disk, and `growpart` could not use the rest. Use a GPT image on such
   disks. Placing it last leaves the space between the image and the
   drive free for cloud-init's `growpart` to grow the root partition into,
   which still has to be confirmed on real images (#330).
3. Re-read the partition table and find the new partition **by enumerating the
   target disk's own partitions**, verifying that its parent block device is
   the selected target disk, as for `COS_OEM` (§9.1 step 5.3). Create a vfat
   filesystem labelled `CIDATA` on it, then mount it with
   `nodev,nosuid,noexec`.
4. Write three files to the root of the filesystem:
   - `user-data`: the `/bootstrap` bytes, **verbatim**. The inspector places
     them and never transcodes them, as for `99_beskar7.yaml`; the controller
     makes sure they are cloud-init user-data before any boot (see below).
   - `meta-data`: a YAML mapping with exactly three keys. `instance-id` and
     `provider-id` both carry `beskar7.provider-id` verbatim, and
     `local-hostname` carries `beskar7.hostname` verbatim. cloud-init exposes
     the keys to `## template: jinja` user-data as
     `{{ ds.meta_data.provider_id }}` and `{{ ds.meta_data.local_hostname }}`,
     so a shared bootstrap template can set the kubelet's `--provider-id` and
     node name per host.
   - `network-config`: the §4.6 network data, verbatim, only when step 4 of
     §9.1 fetched it (`200`). On `404` the file is not written, and cloud-init
     falls back to its default (DHCP on the first NIC). The §4.6 data carries
     a top-level `network:` key; whether every target image's cloud-init
     accepts that form in a NoCloud `network-config` is still to be confirmed
     on real images (#330), and until then the inspector writes it verbatim.

   vfat has no file modes, so the files cannot be `0600`: the inspector writes
   them with the mount's defaults, and the drive is readable only by whoever
   can mount it, which on the installed OS is root (`SECURITY.md`). The
   inspector MUST NOT log the user-data or network-data bytes.
5. `fsync` the files and the directory, unmount, and zero the in-memory
   user-data and network-data buffers, under the same rules as §9.1 step 5.5:
   both before the provisioned callback.
6. **Failure cleanup.** If a step fails after the partition was added, the
   inspector MUST, in this order:
   1. unmount the drive if mounted;
   2. zero the partition's whole range. Removing a file on vfat leaves its
      bytes in the data clusters, and the drive is at most 16 MiB, so this is
      cheap;
   3. only then delete the partition's table entry. If the unmount or the
      zeroing failed, it MUST keep the entry instead, so the §9.3 release wipe
      can still find the partition and zero it;
   4. zero the in-memory user-data and network-data buffers, and report the
      failure through `/provision-failed` (§4.5) with a reason naming the
      config drive.

**Bootstrap format.** For a `Generic` machine,
the controller reads the `format` key of the bootstrap data Secret before it
boots the host. `cloud-config`, or no `format` key, passes. Any other value
(`ignition`) fails the machine terminally with `InfrastructureReady=False`,
reason `BootstrapFormatUnsupported`: the OS would install and silently ignore
its user-data. The controller never parses `value`; the inspector writes it
verbatim. A `Kairos` machine is not checked.

**Machine name.** A `Generic` machine whose owner
`Machine` name is not a single DNS label (§5, `beskar7.hostname`) fails
terminally before boot, with `InfrastructureReady=False`, reason
`InvalidMachineHostname`.

The controller does not read the drive and does not check that cloud-init used
it. Which Node name and provider ID the installed OS ends up with depends on
the bootstrap template: infrastructure providers' cluster templates set
`nodeRegistration.name` from `{{ ds.meta_data.local_hostname }}`, and
Beskar7's `Generic` template will do the same. The controller looks up the
Node by the `Machine`'s name, so `beskar7.hostname` is that name. The Node MUST end up with the `Machine`'s `ProviderID`, by either
of two routes:

- **The bootstrap template** sets the kubelet's `provider-id` to
  `{{ ds.meta_data.provider_id }}`, so the Node registers with it. This is the
  default route, and needs no access to the workload cluster.
- **The controller** sets it after registration (#297,
  `Beskar7Cluster.spec.setNodeProviderID` and `--enable-node-provider-id`), for
  a template that does not read `provider_id`. It is opt-in, as for `Kairos`,
  because it gives the manager access to the workload cluster. It only patches
  an empty `providerID`, so it never conflicts with the template route.

The drive stays on the disk after the first boot, like `COS_OEM`. A
`Metadata` wipe on release (§9.3) zeroes 8 MiB at each end of every partition,
so a drive of 16 MiB or less is zeroed entirely, join secret included.

---

## 10. Versioning and anti-drift

- This document carries a **contract version** (top of file). Both repos record
  the version they implement.
- A **golden report fixture** (a canonical §6 JSON document) lives in both repos.
  The canonical copy is [`test/contract/golden_inspection_report.json`](../test/contract/golden_inspection_report.json)
  (see [`test/contract/README.md`](../test/contract/README.md)). The controller test
  `controllers/contract_test.go` decodes it into `InspectionReportRequest`
  — both leniently (production parity) and strictly (`DisallowUnknownFields`, the
  forward-drift catch) — round-trips it to prove the struct is lossless, runs
  `buildInspectionReport`, and runs the real `parseMemoryCapacityGB` over its memory
  entries to lock the hardware-aggregate math. The inspector mirrors the same bytes
  in a serde round-trip test asserting byte-equivalent JSON. A schema change on
  either side fails one or both tests, forcing a coordinated contract bump.
- **The deploy path (Phase 2) is now partially covered by golden fixtures
  (v4.2).** Two new byte-pinned fixtures close part of the gap the report-only
  fixture left open:
  - [`test/contract/golden_boot_cmdline.txt`](../test/contract/golden_boot_cmdline.txt) —
    the exact, byte-for-byte `/boot` render (including `beskar7.provider-id`)
    for a fixed set of inputs. Guarded by `TestBuildBootIPXEScript_GoldenCmdline`
    (`controllers/contract_test.go`), which calls `buildBootIPXEScript`
    directly — any param reorder, rename, or stray space fails it.
  - [`test/contract/golden_provider_id_artifact.json`](../test/contract/golden_provider_id_artifact.json) —
    a language-neutral descriptor of the `/oem/beskar7/provider-id` artifact
    (path, content, mode, owner, no-trailing-newline). Guarded on the beskar7
    side by `TestGoldenProviderIDArtifact_MatchesComputedValue`, which decodes
    the fixture and asserts its `content` equals the **real** `providerID()`
    output — proving the fixture is not hand-typed drift from what the
    controller actually computes. It does **not** prove the inspector writes
    those bytes correctly; that half is the inspector's own test plus, ultimately, an
    end-to-end run on real hardware — Go CI cannot execute Rust or mount a
    `COS_OEM` block device, so this is a legitimate two-tier guard, not full
    coverage by itself.
  - [`test/contract/golden_network_data_artifact.json`](../test/contract/golden_network_data_artifact.json)
    (v4.3): the `/network-data` endpoint and the `/oem/beskar7/network-data`
    artifact (Secret key, opt-in annotation, cap, status per case, path, mode,
    owner, content). Guarded by `TestGoldenNetworkDataArtifact_MatchesHandler`
    (`controllers/contract_test.go`, added with the controller
    change), which drives the real `NetworkDataHandler` with the fixture and
    checks the served bytes and each status. Like the provider-id fixture, it
    does not prove the inspector writes the file; that half is the inspector's
    own test.
  - [`test/contract/golden_inspect_boot_cmdline.txt`](../test/contract/golden_inspect_boot_cmdline.txt)
    (v4.5): the byte-exact `/boot` render of an inspect boot, for the inputs of
    `golden_boot_cmdline.txt` without a claim's parameters. The inspector's
    cmdline tests parse it. `TestBuildRunIPXEScript_GoldenInspectCmdline`
    (`controllers/contract_test.go`) renders it with the real
    `buildRunIPXEScript` and asserts byte-equality, and
    `TestGoldenInspectBootCmdline_MatchesProvisioningRender` (`test/contract/`)
    still derives it from the provisioning fixture (drop the claim's
    parameters, insert `beskar7.mode=inspect` after `beskar7.token`).
  - [`test/contract/golden_generic_boot_cmdline.txt`](../test/contract/golden_generic_boot_cmdline.txt)
    (v5): the byte-exact `/boot` render for a `Generic` machine, the inputs of
    `golden_boot_cmdline.txt` with a generic target URL and
    `beskar7.layout=generic beskar7.hostname=machine-01` after `beskar7.ca`.
    `TestBuildBootIPXEScript_GoldenGenericCmdline` (`controllers/contract_test.go`)
    pins the render to it byte for byte, and
    `TestGoldenGenericBootCmdline_MatchesProvisioningRender` (`test/contract/`)
    checks it differs from the provisioning fixture only by the layout params.
  - [`test/contract/golden_oci_boot_cmdline.txt`](../test/contract/golden_oci_boot_cmdline.txt)
    (v5.3): the byte-exact `/boot` render for an `oci://` image, the inputs of
    `golden_boot_cmdline.txt` with an `oci://` target.
    `TestBuildBootIPXEScript_GoldenOCICmdline` (`controllers/contract_test.go`)
    pins the render to it byte for byte, and
    `TestGoldenOCIBootCmdline_MatchesProvisioningRender` (`test/contract/`)
    checks it differs from the provisioning fixture only by the target.
  - [`test/contract/golden_disk_requirements_boot_cmdline.txt`](../test/contract/golden_disk_requirements_boot_cmdline.txt)
    (v5.4): the byte-exact `/boot` render for a machine with all four disk
    requirements, the inputs of `golden_boot_cmdline.txt` with the
    `beskar7.disk-*` parameters in place of `beskar7.disk`.
    `TestGoldenDiskRequirementsBootCmdline_MatchesProvisioningRender`
    (`test/contract/`) derives it from the provisioning fixture.
    `TestBuildBootIPXEScript_GoldenDiskRequirementsCmdline`
    (`controllers/contract_disk_test.go`) pins the render to it.
  - [`test/contract/golden_ca_der_boot_cmdline.txt`](../test/contract/golden_ca_der_boot_cmdline.txt)
    (v5.5): the byte-exact `/boot` render with the CA as `beskar7.ca-der`, the
    inputs of `golden_boot_cmdline.txt` with the two certificates of
    [`test/contract/golden_callback_ca.pem`](../test/contract/golden_callback_ca.pem)
    as the CA. `TestGoldenCADERBootCmdline_MatchesProvisioningRender`
    (`test/contract/`) derives it from both files, and
    `TestBuildBootIPXEScript_GoldenCADERCmdline` (`controllers/boot_ca_test.go`)
    pins the render to it.
  - [`test/contract/golden_disk_match.json`](../test/contract/golden_disk_match.json)
    (v5.4): requirements, disks and whether they match (section 5.1), for the
    matchers of both repositories. `TestGoldenDiskMatch_IsWellFormed`
    (`test/contract/`) checks that every case follows the section 5.1 rules.
    `TestMatchesTargetDisk_GoldenCases`
    (`controllers/contract_disk_test.go`) runs them on the controller's matcher.
  - [`test/contract/golden_config_drive_artifact.json`](../test/contract/golden_config_drive_artifact.json)
    (v5): the `CIDATA` config drive of §9.5 (placement, size, filesystem,
    partition types, mount options, the three files and the `meta-data` keys).
    `TestGoldenConfigDriveArtifact_MatchesComputedValue`
    (`controllers/contract_test.go`) checks the `meta-data`
    values against the real `providerID()` and the partition against §9.5.
    Like the other artifact fixtures, it does not prove the inspector writes
    the drive; that half is the inspector's own test.
  - The golden report carries the four v4.5 fields (§6), and
    `controllers/contract_test.go` also decodes, strictly, a copy
    without them, which is what an older inspector sends.
  - `controllers/boot_handler_test.go` additionally proves the render-time and
    stamp-time `ProviderID` values can never diverge (both call the same
    `providerID()`) and that `beskar7.provider-id` renders unconditionally,
    even before the host reaches `Ready`.
  - `validateProviderID` (`^b7://[a-z0-9.-]+/[a-z0-9.-]+$`) is table-tested in
    `TestValidateProviderID_InjectionGuard`. Unlike `TargetImageURL`/`StaticIP`/
    `TargetDisk` (operator-controlled, so their guards are reachable in
    production), this value is always controller-computed from already-validated
    Kubernetes object names — the guard is defence-in-depth against a
    hypothetical future regression in `providerID()`, not a behavioral safety
    net for operator input.
  - **Still open (not closed by v4.2):** a fixture for the `99_beskar7.yaml`
    `COS_OEM` cloud-config *shape* (filename/mode/owner — content is
    operator-supplied, so only the shape is pinnable); and request/response-shape
    guards for `/provisioned` and `/provision-failed`. Until those land, "no
    test failed" does **not** fully imply the deploy contract held for those
    specific surfaces (e.g. a regression to a system-wide `COS_OEM` label scan
    would still pass silently).
  - **Covered on the inspector side:** the §9.1 step 2 disk selection, by the
    inspector's `target_disk` unit tests: a pinned-but-ineligible `beskar7.disk`
    aborts with **no** fallback, and auto-selection picks the smallest eligible
    whole disk, skipping the ramdisk-backing device.

### 10.1 Version history

| Version | Delta |
|---|---|
| **v1** | Initial frozen contract: boot-nonce + bearer-token two-secret trust model, three HTTPS endpoints (`/boot`, `/inspection`, `/bootstrap`), §6 inspection report schema + golden fixture, inline `beskar7.ca`. Handoff was **kexec into `beskar7.target`** (a kernel+initrd image). |
| **v2** | **Handoff redesign — §6 report schema unchanged.** Replaces kexec with whole-disk image deployment: the inspector writes a Kairos whole-disk raw image (`beskar7.target`) to the target disk, injects the per-host config (with CAPI user-data) as a numbered Kairos cloud-config (`99_beskar7.yaml`) into the image's `COS_OEM` partition, and reboots. Adds required cmdline param `beskar7.target-digest` (`sha256:<hex>`) plus optional `beskar7.disk` (operator disk-selection override), the §8.1 digest-pinning trust model (target image over plain HTTP, integrity by content digest, not TLS), and a specified disk-selection policy (smallest eligible disk by default). Reframes §9 around the two-phase enroll/provision role model (§9.0–9.2). **Report path:** the §6 schema and golden fixture are untouched, so the bump forces **no** inspector report-code or fixture change. **Controller side:** the CRD delta is **implemented** in this repo — the required `Beskar7Machine.Spec.TargetImageDigest` field and the `/boot` render of `beskar7.target` + `beskar7.target-digest`, plus the optional `Beskar7Machine.Spec.TargetDisk` field and its `beskar7.disk` render. The inspector deploy path (§9.1 step 5) is a new, separately-tested drift surface (§10). |
| **v3** | **Static-network override — §6 report schema and golden fixture unchanged.** Un-reserves the optional `beskar7.ip` cmdline param (§5): adds `Beskar7Machine.Spec.StaticIP` (optional `*string`, CRD validation pattern for the `<ip>::[<gw>]:<mask>[:<dns>]` shape); `/boot` renders `beskar7.ip=<value>` after `beskar7.disk` (or after `beskar7.ca` when `beskar7.disk` is absent) when set. The inspector configures the selected NIC statically and skips DHCP when `beskar7.ip` is present; a multi-NIC host with `beskar7.ip` and no `BOOTIF` is rejected. Handler-side `validateStaticIP` guard (C-1a, SEC-7) fails the render closed on an invalid value, unlike `formatBootif`, which omits a malformed `?mac=`: `staticIP` exists for DHCP-less networks, where dropping it would leave the host with no usable network. **No inspector report-code or fixture change.** The v2 whole-disk deploy flow (§9.1 steps 4–5) is unchanged. |
| **v4** | **Provisioning-complete callback — §6 report schema and golden fixture unchanged.** Adds a fourth HTTPS endpoint: `POST /api/v1/provisioned/{ns}/{host}` (§4.4), bearer-gated with the same per-host token as §4.2/§4.3, advisory body `{"status":"provisioned"}`, success response `202 Accepted`. The inspector calls it after the verified whole-disk write + `COS_OEM` inject, and **before** `reboot(2)` (§9.1 step 5 renumbered). Adds a new `StateDeploying` phase on `PhysicalHost` (entered at inspection-complete, exited at provisioned-callback or deployment-timeout). `Beskar7Machine.Spec.ProviderID`, `Status.Ready`, and `Status.Initialization.Provisioned` are now set only upon the provisioned callback, not at inspection completion — aligning what "infrastructure provisioned" means with what CAPI's `infrastructureProvisioned` field is supposed to mean. Also fixes `ClearBootSourceOverride` to send `Target=NoneBootSourceOverrideTarget` (Redfish-canonical clear); previously it sent `Enabled=Disabled` with no `Target` which caused a `400` on real BMCs. `TokenLifetime` increased from 30 min to 60 min (SEC-D015-1: `InspectionTimeout(10m) + DeploymentTimeout(20m) = 30m` could expire the token during a slow deploy). **No §5 cmdline or §6 report change.** Controller side: `controllers/report_handlers.go`; route registered in `SetupCallbackServer`. Inspector side: `CONTRACT_VERSION="v4"`, `client::provisioned()` in `src/client.rs`, called from `src/run.rs` before `reboot(2)`. |
| **v4.1** | **Deploy-failure fast-fail callback — §5 cmdline, §6 report schema, and golden fixture unchanged. Backward-compatible additive endpoint.** Adds a fifth HTTPS endpoint: `POST /api/v1/provision-failed/{ns}/{host}` (§4.5), bearer-gated with the same per-host token as §4.2–§4.4, advisory body `{"reason":"<short description>"}`, success response `202 Accepted`. The inspector SHOULD call it when Phase 2 fails (image fetch, digest verify, disk write, `COS_OEM` inject) before exiting, so the controller can fail the `Beskar7Machine` promptly (a terminal `InfrastructureReady=False` reason `DeploymentFailed`) instead of waiting out the 20-min `--deployment-timeout`. The `PhysicalHost` transitions `StateDeploying → StateError` immediately with `Status.ErrorMessage` carrying the sanitized reason. A `404` response (v4 controller without the endpoint) MUST be tolerated by the inspector — the host falls back to timing out. A v4.1 controller with a v4 inspector leaves the endpoint unused. **Controller side**: `controllers/report_handlers.go`; `ProvisionFailedRequestAnnotation` (new); `applyProvisionFailedRequestAnnotation` in `PhysicalHostReconciler`; `DeploymentFailedReason` constant; `handlePhysicalHostState` `StateError` case updated to attribute the failure to `DeploymentFailed` vs. `PhysicalHostError` based on `ErrorMessage` prefix; route registered in `SetupCallbackServer`. Inspector side: `CONTRACT_VERSION="v4.1"`, `client::provision_failed()`, called from `src/run.rs` on Phase 2 errors. |
| **v4.2** | **Per-host `ProviderID` delivery for templated pools/HA (D-014 P2) — §6 report schema and golden fixture unchanged. Additive and backward-compatible.** A shared `Beskar7MachineTemplate`/bootstrap-config template cannot pin a per-host `ProviderID` (P1's hand-authored, one-Machine-at-a-time pattern breaks for `MachineDeployment` pools and multi-replica control planes). Adds a new required cmdline param `beskar7.provider-id=b7://{ns}/{host}` (§5), rendered by `/boot` immediately after `beskar7.target-digest` and before `beskar7.ca`, and **always** rendered (the controller always knows the host's identity — no omitted form). The value is `providerID(ph.Namespace, ph.Name)`, the identical call `handleReadyHost` uses to stamp `Beskar7Machine.Spec.ProviderID`, so the rendered and stamped values cannot diverge by construction. Adds a new `COS_OEM` artifact `/oem/beskar7/provider-id` (§9.1 step 5.4): the inspector writes the cmdline value verbatim (no trailing newline, mode `0600`, root-owned) during the *same* mount session as `99_beskar7.yaml`, no new mount or fetch. A shared boot-time stage in the node's bootstrap config reads this file to set a per-host kubelet `--provider-id` before the k8s distro starts — the residual per-distro glue that lets a shared template still produce a correct, unique `Node.spec.providerID` per replica. **Backward-compatible:** a v4.1 inspector ignores the unknown cmdline param and never writes the new artifact (P1's single hand-authored Machine path is unaffected); a v4.2 controller tolerates a v4.1 inspector. **Controller side**: `controllers/boot_request.go` — `validateProviderID` (anchored `^b7://[a-z0-9.-]+/[a-z0-9.-]+$`, SEC-7 defence-in-depth) + the `beskar7.provider-id` render in `buildBootIPXEScript`/`renderBootScript`; new golden fixtures `test/contract/golden_boot_cmdline.txt` and `test/contract/golden_provider_id_artifact.json` (§10); `controllers/contract_test.go`. Inspector side: `CONTRACT_VERSION="v4.2"`, cmdline parser + `COS_OEM` writer for `/oem/beskar7/provider-id` (spec only from this repo's side — cross-repo). |
| **v4.3** | **Per-host network data for the installed OS (#283, #300). §5 cmdline, §6 report schema and existing golden fixtures unchanged. Additive and backward-compatible.** Adds a sixth HTTPS endpoint, `GET /api/v1/network-data/{ns}/{host}` (§4.6): bearer-gated with the same rule as §4.3, it serves verbatim the `networkData` key of the Secret `PhysicalHost.spec.networkDataSecretRef` names, which must opt in with `beskar7.infrastructure.cluster.x-k8s.io/network-data-host: <hostName>`. `200` bytes (≤64 KiB), `404` only when the host has no ref, `401` for the bearer gate and any resolution failure after it, `409` ref set but Secret refused, `500` read error. A host whose `NetworkDataReady` is not `True` is not claimed, and a claimed one is not booted (`WaitingForNetworkData`), so `409` only covers a Secret that changes after that check. Adds a `COS_OEM` artifact `/oem/beskar7/network-data` (§9.1 step 5.4), written in the same mount session as `99_beskar7.yaml`, removed on inject failure (step 5.8), and removed on `404` when the image already carries one; the inspector fetches it before the disk write (step 4). New golden fixture `test/contract/golden_network_data_artifact.json`. Controller side: #302. Inspector side: `CONTRACT_VERSION="v4.3"`, beskar7-inspector#69. |
| **v4.4** | **Opt-in disk wipe on release (#306). §6 report schema and golden fixtures unchanged. Additive.** `PhysicalHost.spec.cleaning.mode` (`Disabled` default, or `Metadata`), and `spec.cleaning.request` to retry a failed run. A host released with `Metadata` goes `Cleaning` instead of `Available`: the `PhysicalHost` controller mints cleaning credentials (bootstrap-token Secret keys `purpose: clean` and `cleaning-image-url`, no consumer), sets a one-time PXE boot and powers the host on. `/boot` renders `beskar7.mode=clean` (§5) from `--cleaning-image-url` with none of a claim's parameters. Two new endpoints, `POST /api/v1/cleaned/{ns}/{host}` (§4.7) and `POST /api/v1/clean-failed/{ns}/{host}` (§4.8), accept only the cleaning token, which no other route accepts. Clean-mode inspector behaviour in §9.3. **Controller side**: `controllers/physicalhost_cleaning.go`, `controllers/report_handlers.go`; `boundCleaningCredentials`; `StateCleaning`, `HostCleaned` condition, `status.cleaning`; flags `--cleaning-image-url`, `--cleaning-timeout`. Inspector side: `CONTRACT_VERSION="v4.4"`, the clean mode. |
| **v4.5** | **Inspect mode for onboarding (#284, #286). Additive; no endpoint added.** `beskar7.mode=inspect` (§5): a boot carrying it has none of a claim's parameters (§4.1) and targets an unclaimed host in an onboarding run, and the inspector runs Phase 1 only: network, probe, `POST /inspection`, power off. It never calls `/bootstrap`, `/network-data`, `/provisioned`, `/provision-failed`, `/cleaned` or `/clean-failed`, and never touches a disk (§9.4). `beskar7.target`, `beskar7.target-digest` and `beskar7.provider-id` are required only without `beskar7.mode`. The §6 report gains four optional fields on every run: `contractVersion`, `systemUUID` (SMBIOS Type 1), `bootMACAddress` (the provisioning NIC, one of `nics[]`) and `targetDisk` (the §9.1 step 2 selection, one of `disks[]`); the golden report carries them. New fixture `test/contract/golden_inspect_boot_cmdline.txt`. An older inspector never reports in inspect mode (a v4.3 one fails `MissingRequired`, a v4.4 one refuses the mode), so the onboarding timeout ends the run. **Controller side**: `InspectionReportRequest` decodes the four fields (this change); the controller records them on the `PhysicalHost` (#364), mints the onboarding run's credentials and renders and runs the inspect boot (#289). Inspector side: `CONTRACT_VERSION="v4.5"`, beskar7-inspector#66. |
| **v4.6** | **Kernel consoles (#343). §6 report schema unchanged; both cmdline golden fixtures gain `loglevel=5`. Additive; no endpoint added.** `/boot` renders `loglevel=5` (§5) on every boot, so the kernel's print of its command line, token included, stays off every console, then one `console=` (§5) per entry of the optional `PhysicalHost.spec.inspector.console` on a claim's, a cleaning and an inspect boot, after every other parameter, in the order given. It is the kernel's own parameter, so the inspector does not parse it and ignores it as an unknown key (§14); it only decides which devices the kernel lists in `/sys/class/tty/console/active`, where the kernel and the inspector write their console output. **Controller side**: `PhysicalHost.spec.inspector.console`, `validateConsole` and the render in `controllers/boot_handler.go`. Inspector side: no code change, only `CONTRACT_VERSION="v4.6"`. |
| **v5** | **`Generic` image layout (#330). Major: a `v4.x` inspector cannot serve a `Generic` machine, and the controller refuses to let it try. No endpoint and no §6 field added; existing golden fixtures unchanged.** `Beskar7Machine.Spec.TargetImageLayout` (`Kairos` default, `Generic`). A `Generic` machine renders `beskar7.layout=generic beskar7.hostname=<owner Machine>` after `beskar7.ca` (§4.1, §5); a `Kairos` one renders exactly the `v4.6` script. With `generic` the inspector adds an 8 MiB vfat `CIDATA` partition at the end of the target disk and writes `user-data`, `meta-data` (`instance-id`, `provider-id`, `local-hostname`) and `network-config` to it, instead of the `COS_OEM` inject (§9.5). The controller records the report's `contractVersion` on the host (#364), fails a `Generic` machine whose report declares less than `v5` with `InspectorContractUnsupported` (§6), and serves `/bootstrap` for a `Generic` machine only after a `v5` report (§4.3). The controller also refuses a `Generic` machine whose bootstrap Secret's `format` is not `cloud-config` (or absent), with `BootstrapFormatUnsupported`, and one whose owner `Machine` name is not a single DNS label, with `InvalidMachineHostname` (§9.5); its Node gets the `ProviderID` from the template or from the opt-in #297 (§9.5). New fixtures `test/contract/golden_generic_boot_cmdline.txt` and `test/contract/golden_config_drive_artifact.json`. **Controller side**: the spec and fixtures came first (#376); the `TargetImageLayout` API, the `Generic` render, the `/bootstrap` gate, `InspectorContractUnsupported`, `BootstrapFormatUnsupported` and `InvalidMachineHostname` landed with #330's implementation PR. Inspector side: `CONTRACT_VERSION="v5"`, the config drive. A `v5` controller keeps serving `v4.x` inspectors for `Kairos` machines. |
| **v5.1** | **PCI devices in the report (#345). §6 gains `pciDevices`, always sent; the golden report fixture gains it and `contractVersion` `v5.1`. Additive; no endpoint or cmdline parameter added.** The inspector reports every PCI function under `/sys/bus/pci/devices`, bridges and SR-IOV virtual functions included, sorted by address, as `address`, `vendorID`, `deviceID`, `classCode` (lower-case hex, no `0x`) and `numaNode` (`-1` when unknown), reading only `vendor`, `device`, `class` and `numa_node` (§6). `[]` means no PCI devices or an unreadable `/sys/bus/pci/devices`; a report without the field comes from an older inspector. The list is complete or `[]`: a function removed mid-scan is skipped, any other read error sends `[]`. A list over 2048 entries or with an entry that breaks §6.1 never fails the report: the controller treats it as `[]` and never truncates (§4.2). **Controller side**: `InspectionReportRequest.PCIDevices` came with the spec (#421); `status.inspectionReport.pciDevices`, the §4.2 check and `Beskar7Machine.spec.hardwareRequirements.pciDevices` landed with #345's controller PR. Inspector side: `CONTRACT_VERSION="v5.1"`, the PCI probe. A `v5` controller ignores the field, and a `v5.1` controller serves any older inspector, whose report simply has no PCI devices. |
| **v5.2** | **Beskar7 starts the first boot of the installed OS (#467). §5 gains `beskar7.handoff`; the claim boot fixtures `golden_boot_cmdline.txt` and `golden_generic_boot_cmdline.txt` gain `beskar7.handoff=power-off` before `beskar7.ca`. Additive; no endpoint or report field added.** Every claim boot carries `beskar7.handoff=power-off` (§5). After a `2xx` on `/provisioned` a `v5.2` inspector sets `BootNext` to the boot entry of the disk it wrote and powers the host off instead of rebooting (§9.1 step 7). For a host whose report declares `v5.2` or later, the controller keeps it `Deploying`, waits for it to be off (forcing it off after 5 minutes) and for any pre-boot hook, clears the one-time boot override, powers it on and only then moves it to `Ready` (§4.4). `/boot` refuses a host once its `/provisioned` report is applied (§4.1), and the bearer token is cut when the report is applied rather than at `Ready` (§3). An older inspector ignores the parameter and reboots; the controller keeps the old path for its host. **Controller side**: the spec came first (#484); the render in `buildBootIPXEScript`, the `InstalledOSBooted` condition and the first boot on the `PhysicalHost` reconciler, the `/boot` refusal and the token cut at report apply landed with #467's controller PR. Inspector side: `CONTRACT_VERSION="v5.2"`, `BootNext` and the power-off. |
| **v5.3** | **OCI image source (#372). Additive; no endpoint, cmdline parameter or §6 field added; existing golden fixtures unchanged.** `beskar7.target` may be `oci://<registry>/<repository>[:<tag>]`, with `beskar7.target-digest` the manifest digest (§5). The inspector resolves the manifest by digest, writes each chunk at its offset, verifies it, and zeroes every range the image does not carry (§8.3). The image uses the neutral names of the [OCI disk image format](oci-disk-image.md) or KubeSwift's, and with the neutral names can be one layer. Anonymous registries only. The controller compares the major and minor of the report's `contractVersion`: a machine with an `oci://` image on an inspector below `v5.3` fails with `InspectorContractUnsupported` (§6) and is never served `/bootstrap` (§4.3), in either layout. New fixture `test/contract/golden_oci_boot_cmdline.txt`. **Controller side**: the `targetImageURL` pattern and the `targetImageDigestURL` rule in `api/v1beta2`, `controllers/target_image_oci.go`, `controllers/inspector_contract.go`. Inspector side: `CONTRACT_VERSION="v5.3"`, the registry client and the chunked write. |
| **v5.4** | **Target disk by size, type and model (#334). Additive; no endpoint or section 6 field added; existing golden fixtures unchanged.** Four optional parameters, `beskar7.disk-min-gb`, `beskar7.disk-max-gb`, `beskar7.disk-type` and `beskar7.disk-model`, rendered in place of `beskar7.disk` on a claim boot (section 5.1). The inspector takes the smallest eligible disk that matches all of them, comparing the values it reports in `disks[]`; the model is percent-encoded and `*` is its only wildcard. When no disk matches, or a parameter is invalid, it sends the report without `targetDisk` and then `/provision-failed`, and never falls back to another disk (section 9.1 step 2). The controller checks the reported `targetDisk` before the host is `Deploying`, and fails the machine with `HardwareRequirementsNotMet`, or with `InspectorContractUnsupported` when an inspector older than `v5.4` missed a disk that matches (section 6). New fixtures `test/contract/golden_disk_requirements_boot_cmdline.txt` and `test/contract/golden_disk_match.json`. **Controller side**: the spec and fixtures came first (#556); `Beskar7Machine.spec.hardwareRequirements.targetDisk`, the render and the check landed with #334's implementation PR. Inspector side: `CONTRACT_VERSION="v5.4"`, the parser and the selection. |
| **v5.5** | **A shorter form of the callback CA (#537). Additive; no endpoint or section 6 field added; existing golden fixtures unchanged.** `beskar7.ca-der` carries each certificate as base64 DER, separated by commas, in place of `beskar7.ca` (section 5). `/boot` renders it, on every kind of boot, only when the line does not fit in the 2047 bytes the kernel keeps with `beskar7.ca`, even without the `console=` parameters (section 4.1). The inspector refuses both parameters together. New fixtures `test/contract/golden_ca_der_boot_cmdline.txt` and `test/contract/golden_callback_ca.pem`. **Controller side**: the spec, the fixtures and the render (this change). **Inspector side**: reads the parameter and refuses it next to `beskar7.ca`. |

### 10.2 Clarifications (no version bump)

Wording fixes to sections above, recorded here because the wire format did not
change. These are not new contract versions.

- **SEC-12 (2026-09-25):** §4.1 and §4.3 always meant the `ConsumerRef` walk to
  be scoped to the host's own namespace, but said only "resolved via the
  host's `ConsumerRef`" without stating that a `ConsumerRef.Namespace` naming
  a different namespace is rejected. The controller-side handlers
  (`controllers/bootstrap_credentials.go`, `controllers/boot_handler.go`) now
  enforce this explicitly via a shared `resolveConsumerBeskar7Machine` helper.
  No cmdline parameter, endpoint, status code, or report field changed — this
  section is prose-only.
- **SEC-12 / D-029 (2026-09-25):** §3, §4.1, §4.2, §4.3 and §7 said the
  controller checks the bearer token and boot nonce against the hashes in
  `PhysicalHost.Status.Bootstrap`. It checks the per-host
  `<hostName>-bootstrap-token` Secret instead, which holds both plaintexts,
  their controller-written expiries and the `Beskar7Machine` they were minted
  for, and accepts a secret only while the host's `ConsumerRef` names that
  machine. `Status.Bootstrap` keeps the hashes and expiries as a read-only
  mirror; the `bootstrap-token` and `boot-nonce` annotations that fed it are
  retired. **The wire is unchanged** — the `Authorization: Bearer` header, the
  `/boot` nonce URL and the kernel cmdline are exactly as before, and an
  inspector needs no change. Observable server-side differences only: a
  callback for a host nobody claims, or claimed by a different machine than
  the one the secret was minted for, is rejected with the same opaque
  `401`/`404` as any other bad credential, and a secret the controller minted
  before this change stops working on a host that was already `Ready`.
- **SEC-13 / D-031 (2026-10-02):** §4.1 and §7 said a consumed boot nonce
  re-serves the script to any fetch "within the window", which the controller
  read as "until the nonce expires", and §3 gave the bearer token its full mint
  lifetime whatever happened to the run. Now: a consumed nonce
  re-serves only to the client address that consumed it, within 2 minutes of
  the consume; the token's expiry is cut to 5 minutes once the host is
  `Ready`; a token with less life left than the nonce lifetime plus the
  inspection timeout is never handed out again; and only a Secret whose
  controller owner reference names the host by UID is a credential source.
  **The wire is unchanged** and an inspector needs no change: the iPXE
  firmware's retry of a `/boot` chainload normally comes from the address that
  fetched it first, and the inspector's `/provisioned` retries (§9.1 step 6)
  finish inside the 5 minutes. Observable server-side differences only: a `/boot`
  fetch of a consumed nonce from another address, or later than 2 minutes, gets
  the opaque `404`; a callback more than 5 minutes after the host became
  `Ready` gets the opaque `401`.
- **PROV-1 (2026-10-02):** §4.4 listed the hosts a `/provisioned` report is
  honoured on without the claimed host in a BMC-level `StateError` that
  interrupted `StateDeploying`, which §4.5 already listed for `/provision-failed`.
  The controller now takes `/provisioned` there too (`controllers/report_handlers.go`,
  `applyProvisionedRequestAnnotation`): the inspector does not need the BMC and
  finished the deployment, and a dropped report left the host to go back to
  `StateInUse` once the BMC answered, where its machine booted the inspector again.
  Only a host that v0.8.0 or earlier left in that `Error` reaches it. No
  endpoint, status code, cmdline parameter or report field changed, and the
  inspector sees `202` as before.
- **SEC-15 / D-034 (2026-10-03):** §3, §4.2, §4.4 and §4.5 did not say that what
  a callback leaves on the `PhysicalHost` can be written by anyone allowed to
  patch `PhysicalHost` objects. The three annotations the callbacks write
  (`inspection-result-ref`, `provisioned-request`, `provision-failed-request`)
  now carry a binding in a sibling `<annotation>-binding` annotation: an
  HMAC-SHA256, keyed by the bearer token the caller presented, over the
  annotation's key and value, the host, the machine and boot nonce of the claim,
  and, for the hardware report, the digest of the stored `report.json`. The
  reconciler acts on an annotation only if the binding matches what the host's
  bootstrap-token Secret gives. **The wire is unchanged** — no endpoint, status
  code, header, cmdline parameter or report field — and an inspector needs no
  change. Observable server-side differences only: a callback annotation without
  a valid binding is removed and does nothing, and a controller and a
  callback-only instance of different versions no longer interoperate for these
  three callbacks (a report written by an older callback instance is dropped).
- **D-036 (2026-10-03):** §3 gave the bearer token its full mint lifetime
  whatever became of the run, except that D-031 cut it once the host was
  `Ready`; a machine that failed terminally while still claiming its host kept a
  usable token for up to an hour. Now the token's expiry is cut to 5 minutes
  once the claiming `Beskar7Machine` has failed terminally, the same
  `auth.TokenReadyGrace` as at `Ready` and for the same reason: the inspector
  may still be retrying its `POST /provision-failed` (§4.5). The cut brings the
  expiry forward and never extends it, leaves the token itself in place, and is
  made once; a failure recorded before the controller was upgraded is cut on
  the first pass that sees it. It is not made while the host is in an `Error`
  about its BMC rather than one the run reported (§4.4: PROV-1 lets a
  `/provisioned` report land there, and the report needs the token), and
  follows once the host leaves that `Error`. **The wire is unchanged** and an
  inspector needs no change: it retries its callbacks over about 2.5 minutes
  (§9.1 step 6), inside the 5, and treats a `401`/`403` as fatal (§9.2), as
  before. Observable server-side differences only: a callback more than 5
  minutes after the machine failed gets the opaque `401`.
- **DOCS-3 (2026-10-31):** §9.1 step 2 said auto-selection picks the smallest
  disk "large enough to hold the image (and meeting `MinDiskGB`)", and §5 and
  §9.1 step 2 listed "smaller than the image" among the checks on a pinned disk
  as if it were made at selection. The inspector has neither input when it
  selects: it selects before posting the report and before the image streams,
  and `MinDiskGB` is a controller check against the report (§6.1). It picks the
  smallest eligible disk, and whether the image fits is settled by the §8.1 size
  bound, which is capped at the selected disk's capacity: an image too large for
  the disk aborts during the write and is reported through `/provision-failed`.
  The text now says so, and §10 no longer lists disk-selection tests as missing.
  Nothing changed in the inspector, the controller or on the wire.
- **Network data consumer (2026-11-11):** §4.6 bound the network data Secret
  to the host only, so a host claimed again before whatever renders its Secret
  had caught up was served the previous claim's network. The Secret may now
  carry the optional `network-data-consumer` annotation; when it does, a
  claimed host is served only if it equals `spec.consumerRef.uid`, and
  `NetworkDataReady` is `False` with reason `NetworkDataStale` otherwise.
  **The wire is unchanged** and an inspector needs no change: a mismatch is one
  more `409`, which already fails the deploy before the disk write. A Secret
  without the annotation behaves as before.
- **Debug shell (2026-11-26):** §5, §9.1 step 8, §9.2 and §9.4 said a failed
  inspector drops to a debug shell when `beskar7.debug` is set. There is no
  such shell: the initramfs is the inspector binary alone, with no shell or
  userland, the inspector parses `beskar7.debug` but does not act on it, and
  the controller never renders it. On a failure the inspector logs the error to
  the console and stops. Since PID 1 must not exit, today it parks until the
  controller's timeout re-drives the host. The text now says the inspector
  stops or powers off, and §5 describes `beskar7.debug` as a request for
  verbose console logging whose format the contract does not define (#343).
  Nothing changed in the inspector, the controller or on the wire.
- **Disk pins by link (2026-11-26):** §5 recommended pinning `beskar7.disk` by
  a stable `/dev/disk/by-id/...` or `/dev/disk/by-path/...` path. Those links
  are made by udev, which the beskar7-inspector initramfs does not have (`/dev`
  is a bare devtmpfs), so such a pin is missing when the inspector resolves it
  and the run aborts. §5 now says only a kernel name works with that inspector.
  The resolution rules are unchanged, so an inspector whose environment does
  create the links resolves them as before. Whether the inspector should
  resolve these names itself or accept a serial or WWN pin is #350. Nothing
  changed in the inspector, the controller or on the wire.
- **Inspect boot rendered (2026-12-11):** §4.1, §4.2 and §9.4 described the
  inspect boot and its report as not handled by the controller yet. The
  controller now runs onboarding (#289): it renders the inspect boot exactly as
  `test/contract/golden_inspect_boot_cmdline.txt` fixes it, accepts the run's
  token on `/inspection` only, and forces the host off once the report is
  applied or `--onboarding-timeout` passes. The text now says so. Nothing
  changed on the wire, so there is no version bump.
- **v5 controller side (2026-12-13):** the status note, §4.1, §4.3, §5, §9.5,
  §10, §10.1 and §14 marked the `Generic` render, the `/bootstrap` layout gate,
  `BootstrapFormatUnsupported` and `InvalidMachineHostname` as not implemented
  yet. The controller side of #330 now implements them as specified, so the
  markers are gone. Nothing changed on the wire, and no fixture changed.
- **PCI device probe (2026-12-22):** §6 skipped a removed function only on
  `ENOENT`, but sysfs answers `ENODEV` too when a function goes away while its
  file is open; both now skip it. §6 did not say what an unreadable `numa_node`
  does; it gives `-1` and never blanks the list. §6.1 said the list is sorted;
  it now says each `address` appears once, strictly increasing. §4.2 now says
  that the controller logs the broken rule and the first bad entry, and that a
  failed requirement says the list was discarded. The text named a `v5.1`
  inspector as the sender; it now says `v5.1` or later. No inspector has
  shipped `v5.1` yet, the fixtures already follow these rules, and the wire
  format did not change, so there is no version bump.
- **v5.1 controller side (2026-12-22):** the v5.1 summary, §4.2, §6 and §10.1
  marked recording `pciDevices`, the §4.2 check and
  `hardwareRequirements.pciDevices` as not implemented yet. The controller now
  implements them as specified, so the markers are gone. §4.2 now says that a
  wrong JSON type inside `pciDevices` discards the list too, and that one in any
  other field is a `400`. Nothing changed on the wire, and no fixture changed.
- **Accepted report gate (2026-12-25, #511):** §4.3 let a `Kairos` machine have
  `/bootstrap` before its inspection report was checked, so a host that failed
  `hardwareRequirements` still had its disk written. The controller now answers
  `404` until the host is `Deploying`, for every layout. Inspectors need no
  change, because they already have to poll on that `404` (§9.2). No endpoint, cmdline
  parameter, report field or fixture changed.
- **A token whose run is over (2026-12-25, #369):** §3 kept a cut token for the
  retries of `/provisioned` and `/provision-failed`, but every bearer route still
  accepted it. An inspector whose machine had already failed with a timeout could
  post its report, fetch the bootstrap data and install a node while Cluster API
  was replacing the machine. `/inspection`, `/bootstrap` and `/network-data` now
  refuse such a token with the opaque `401`, and the two `GET`s refuse a failed
  machine before its token is cut. **The wire is unchanged** and an inspector
  needs no change: a `401` on these three routes already ends its run (§9.1, §9.2).
  §4.3 gave the token cut as the reason a late poll ends; it is now the failure
  itself.
- **Disk pins by link, resolved (2026-12-26, #350):** §5 said only a kernel name
  works with the beskar7-inspector. Since `v0.9.0` it computes the
  `/dev/disk/by-id` and `/dev/disk/by-path` names of each disk from sysfs, as
  udev would, and compares them with the pin. The rules of §5 hold for the result:
  exactly one disk, or the run aborts, and a partition link is not a whole disk.
  Which names it knows is documented with the inspector, not here. The controller
  and the wire are unchanged: `/boot` has always rendered such a pin as it is.
- **Command line limit (2026-12-26, #536):** §4.1 capped the rendered script at 4096
  bytes and §5 gave the kernel's limit as 2 to 4 KiB. It is 2048 bytes with the
  final NUL on x86_64 and arm64. Past it the kernel's EFI stub drops whole
  parameters from the end and prints `Command line is too long`; iPXE cuts the line
  itself on a BIOS boot. The order of the parameters decides what goes first:
  `console=`, `loglevel`, `BOOTIF`, `beskar7.ip`, then `beskar7.disk`. An inspector
  cannot tell a dropped pin from an absent one and wrote to the smallest disk.
  `/boot` now serves only a line the kernel keeps whole. **The wire is unchanged.**
- **Target disk requirements, implemented (2026-12-29, #334):** sections 4.1, 5.1 and 6
  marked the controller side of `v5.4` as not implemented yet. It now renders the
  parameters and checks the reported `targetDisk`. **The wire is unchanged.**
- **Unchecked tokens and one deadline (2026-12-31, #367, #579):** the bearer gate answered
  `401` also when the controller could not read the host or its token Secret, and an
  inspector stops on a `401`. It now answers `503` (section 4.2), which an inspector already
  retries. `beskar7.timeout` is one deadline for the run (section 5), and section 9.1 step 3
  now gives the report that limit. No parameter, endpoint or report field changed.

---

## 11. Deferred and open items

- **Redfish virtual-media nonce delivery** (future hardening): delivering the boot
  nonce out-of-band via the BMC (BIOS attribute / virtual media) would remove the
  pre-consumption L2 exposure entirely, but requires per-vendor virtual-media
  support that does not exist in `internal/redfish/` today. Revisit only if a
  non-single-purpose provisioning OS reuses the cmdline-token channel.
- **MAC learning** (optional, additive): Beskar7 MAY pin the provisioning-NIC MAC
  into status on first boot / from `InspectionReport.NICs` for inventory. It MUST
  NOT become a required spec field (it duplicates the operator's DHCP mapping and
  is not a trust anchor).
- **Operator-pinned target disk** (implemented): §5/§9.1 specify disk selection —
  the smallest eligible disk by default, or an explicit `beskar7.disk` override.
  The inspector honors `beskar7.disk`, and the controller now renders it from the
  optional `Beskar7Machine.Spec.TargetDisk` field (`/boot`, after `beskar7.ca`,
  only when set). It is **not** required for default (auto-select) provisioning.
- **Network bring-up breadth** (additive, §8.2): implemented — DHCP with `BOOTIF`
  selection, the no-`BOOTIF` multi-NIC "DHCP every link and race"
  (gatewayed-lease preference), the DHCP-option-6 → `/etc/resolv.conf` writer
  that lets `beskar7.api` be a hostname (IP-literal still recommended), and (v3)
  the `beskar7.ip=` static-network fallback for DHCP-less / VLAN-pinned networks
  (`Beskar7Machine.Spec.StaticIP` → `/boot` renders `beskar7.ip=<value>` →
  inspector configures the NIC statically, skips DHCP; multi-NIC requires `BOOTIF`
  — §5, §8.2). Still deferred: VLAN-tagged provisioning networks (additive, does
  not change the Phase-1 flow).
- **kexec for boot-time speed** (future optimization): v2 reboots via host
  firmware (one POST cycle). A later version MAY `kexec` directly into the freshly
  written OS to skip the firmware POST, but kexec needs real firmware and a
  vendor-portable kernel/initrd extraction path; it is an optimization, never a
  correctness requirement, and is out of scope for v2.
- **Generic (non-Kairos) whole-disk images** (closed in v5, #330): the
  `Generic` layout writes the per-host data to a cloud-init NoCloud config
  drive instead of `COS_OEM` (§9.5). Still open: Ignition images (Flatcar),
  and image formats other than raw (`qcow2`).
- **OCI image source** (v5.3, §8.3): still open are registries that need
  credentials, and resolving a tag to a digest on the controller.
- **CAPI-bootstrap → Kairos-config format mapping** (closed, D-014): the
  controller's `/bootstrap` endpoint and the inspector's `COS_OEM` inject are
  **byte-verbatim** — Beskar7 never inspects or transcodes the CAPI bootstrap
  Secret's `data["value"]` bytes. Those bytes are written as-is to `99_beskar7.yaml`
  on `COS_OEM`. The Secret MUST therefore already be a valid **Kairos
  `#cloud-config`** carrying the cluster-join directives. Format mapping is the
  bootstrap provider's (or the in-image Kairos agent's) responsibility, not
  Beskar7's. Two deployment patterns:
  - **Standalone / k3s (validated)**: hand-author a Kairos `#cloud-config` Secret
    with the `k3s:` stanza and reference it via `Machine.Spec.Bootstrap.DataSecretName`.
    See `examples/kairos-k3s-node.yaml` for a proven example.
  - **Production (Kairos bootstrap provider)**: use a maintained Kairos bootstrap
    provider (e.g. `provider-kubeadm` baked into the Kairos image, or
    `cluster-api-provider-kairos`) that emits Kairos-compatible cloud-config. Not
    yet validated against Beskar7 end-to-end; treat as the *production* direction
    rather than a confirmed working path.
- **Provisioning-failure recovery** (partially closed, v4): §8.1 covers the
  digest-mismatch abort, and v4 adds a `--deployment-timeout` (default 20 min,
  measured from `PhysicalHost.Status.DeployingTimestamp`) that converts a silent
  deploy abort into a terminal `DeploymentTimedOut` on the `Beskar7Machine`. An
  inspector that fails after the disk write — a `COS_OEM` mount/inject failure it
  could not report, a network partition, a provisioned callback still failing after
  its retries — will time out at the controller and be re-driven (re-PXE, fresh
  nonce/token, §7). A provisioned callback the controller took but whose every
  response was lost leaves the machine provisioned on a host that never boots;
  `nodeStartupTimeoutSeconds` remediates it (§13, §9.1 step 6).
  An image that writes and injects cleanly but never boots into a joining Kubernetes
  node is still a timeout at the CAPI level (the `Machine` stays `Pending` until
  the node registers with `ProviderID=b7://...`). **Resolved in v4.2:** the retry
  policy is specified in [§12](#12-retry-policy) and the node-join timeout in
  [§13](#13-node-join-timeout). Neither is a wire change.
  **The `POST /api/v1/provision-failed` fast-fail path is now implemented (v4.1,
  §4.5)** — a deploy failure is reported promptly instead of timing out.

---

## 12. Retry policy

**There is no in-controller provisioning-retry loop. Provisioning failures are terminal
on the `Beskar7Machine`; remediation is CAPI's job.**

A bare-metal reprovision is *destructive* — it overwrites the whole disk. That must be an
explicit remediation decision, never an automatic controller loop. A second retry authority
inside beskar7 would also fight CAPI's own remediation, so the controller deliberately does
not own one.

1. **Terminal on failure.** `InspectionTimedOut`, `DeploymentTimedOut` and `DeploymentFailed`
   route through `markTerminalFailure` and stop requeueing. Once `status.phase` reads `Failed`
   the controller does not continue reconciling the machine (it can still be deleted, which is
   how CAPI replaces it) — see `docs/api-reference.md` § Conditions and the CAPI mirror for how
   this surfaces as `InfrastructureReady=False` on the owning `Machine`.
2. **Re-drive means fresh capability, never reuse.** A re-driven Machine — CAPI recreates it, or
   a released host is re-claimed — runs `triggerInspection`, which mints a **fresh single-use
   boot nonce** (`BootNonceLifetime` = 10 min) and a **fresh bearer token** (`TokenLifetime` =
   60 min). There is no un-consume path (§7): a consumed nonce is spent, and a nonce that expires
   unconsumed (the host never PXE-booted) is re-minted on a later reconcile.
3. **Attempt limits belong to CAPI, not beskar7.** Capping attempts across delete-recreate cycles
   is `MachineHealthCheck` (`spec.remediation.triggerIf.unhealthyLessThanOrEqualTo` /
   `unhealthyInRange` — the `cluster.x-k8s.io/v1beta2` MachineHealthCheck schema; these replace the
   older top-level `maxUnhealthy` / `unhealthyRange` fields) and the `MachineDeployment` / control
   plane `remediationStrategy`. Duplicating a counter here would diverge from CAPI's fleet-wide view.
   See [`examples/machinehealthcheck.yaml`](../examples/machinehealthcheck.yaml).
4. **Relationship to `--deployment-timeout`** (default 20 min). It bounds a single `Deploying`
   phase and is deliberately larger than a worst-case whole-disk write; the v4.1
   `POST /provision-failed` fast-fail short-circuits it whenever the inspector can still report.
   Size it as:

   ```
   --deployment-timeout  ≥  (image bytes ÷ slowest provisioning-LAN throughput)
                            + COS_OEM inject + reboot margin
   ```

   A 3.5 GB image over a saturated 100 Mbit segment is ~5 min of transfer alone, so the 20 min
   default is not generous on slow networks — raise it rather than discover it as a spurious
   `DeploymentTimedOut`.

## 13. Node-join timeout

**Delegated to CAPI's `MachineHealthCheck.spec.checks.nodeStartupTimeoutSeconds`. Recommended: 2700
(45 minutes). beskar7 runs no workload-cluster watch.**

A workload Node registering with `ProviderID=b7://<ns>/<host>` is observable *only* with the
workload kubeconfig, which an **infrastructure** provider does not and must not hold. CAPI core's
Machine controller already performs the Node↔Machine association, and `nodeStartupTimeoutSeconds`
already models "no Node appeared in time". A beskar7-side watch would cross the infra/core boundary
and re-implement CAPI.

- **Recommended value: `nodeStartupTimeoutSeconds: 2700`** — the inspection timeout plus the deploy
  timeout plus 15 minutes. CAPI does not measure it from infrastructure-provisioned: it counts from the
  latest of the Machine's creation, the control plane's initialisation and the Machine's
  `InfrastructureReady` turning `True`, and a Beskar7Machine keeps that condition `False` until its host
  is provisioned, so the timeout has to cover the in-band 30 minutes as well as the join. In lab
  runs a Kairos host reboots via firmware, auto-installs on first boot (recovery → reset → reboot →
  active), then the distro starts and the kubelet registers — roughly 2–3 minutes; the 15 minutes leave
  margin for that, for slow POST, large-disk expansion and a control plane that is slow to admit, and
  for waiting before inspection. See
  [Beskar7Machine → Remediating with a `MachineHealthCheck`](beskar7machine.md#remediating-with-a-machinehealthcheck).
- **Pre-boot hooks (v5.2).** With a `v5.2` inspector the first boot of the
  installed OS waits for the host's pre-boot hooks, and `InfrastructureReady`
  stays `False` meanwhile. CAPI counts `nodeStartupTimeoutSeconds` from the
  `Machine`'s creation until that condition turns `True`, so size it for
  provisioning plus the longest hold.
- **Timeout envelope.** Inspection (10 min) and deploy (20 min) are beskar7-owned and in-band; the
  node-join is CAPI-owned and happens *after* the inspector is gone, so no token is needed. Allowing
  15 min for the join, the worst-case provisioning envelope is ≈45 min — the recommended
  `nodeStartupTimeoutSeconds` — and the 60 min `TokenLifetime` covers the in-band 30 min with margin.
- **If a Machine sits at `Provisioned` and never reaches `Running`,** the cause is almost always a
  ProviderID mismatch rather than a timeout — see the troubleshooting entry
  *"CAPI Machine stuck at `Provisioned`, never reaches `Running`"*.

## 14. Backward-compatibility policy

How a controller at `v4.x` tolerates an inspector at `v4.y`, and what is not permitted inside the
frozen line. This generalises the v4.1 pattern where a v4 controller 404s `/provision-failed` and
the v4.1 inspector treats that 404 as "unavailable, fall back to the timeout" (§4.5).

- **Within the `v4.x` line, changes MUST be additive and backward-compatible:**
  - a new endpoint → the peer 404-tolerates it;
  - a new **optional** cmdline parameter → the peer ignores unknown `/proc/cmdline` keys;
  - a new **optional** report field → production lenient-decode ignores it. (The strict golden
    test is a deliberate forward-drift *catch*, not a runtime break.)
- **A controller at `v4.x` tolerates an inspector at `v4.y` for all additive deltas.** This is
  exactly what lets P2 (v4.2) coexist with v4.1 in the field: a v4.1 inspector ignores the extra
  `beskar7.provider-id` cmdline parameter and simply never writes `/oem/beskar7/provider-id`. An
  operator opts into P2 by upgrading controller **and** inspector **and** their bootstrap template
  together.
- **Breaking changes require a major bump (v5) and a deprecation window, and are not permitted
  inside the GA v0.4.x line.** Breaking means: removing or retyping a field, changing an endpoint's
  semantics, changing the **ProviderID format** (`b7://<ns>/<host>`), or changing the **digest
  algorithm** (`sha256:`).
- **v5 is a major bump for one opt-in.** The `Generic` layout (§9.5) is new behaviour an older
  inspector cannot provide: it would ignore `beskar7.layout`, write the whole disk, and then abort
  on the missing `COS_OEM`. A new optional cmdline parameter is only additive when ignoring it does
  no harm, and here it does, so the line moves to `v5`. Nothing else breaks: a `Kairos` machine
  renders the `v4.6` script and a `v5` controller serves any `v4.x` inspector for it. The harm is
  kept out by the controller, not by the inspector: a `Generic` machine is served `/bootstrap` only
  after a report that declared `contractVersion` `v5` or later (§4.3), and since the inspector never
  writes the disk before `/bootstrap` answers `200`, an older inspector polls until the failed
  machine's `401` (§3) ends its run, and leaves the disk as it was. Within `v5.x` the additive rules above apply unchanged.
- **v5.3 is additive although an older inspector cannot serve it.** The `oci://` scheme (§8.3) is
  opt-in and nothing else changes. An older inspector refuses a scheme it does not know before it
  writes, and the controller's gate (§4.3) keeps the machine from getting there.
- **v5.4 is additive although an older inspector ignores the disk requirements.** It takes the
  smallest eligible disk, as it always did. The controller checks that disk against the
  requirements before the host is `Deploying`, and `/bootstrap` answers `404` until then
  (section 4.3), so a wrong choice fails the machine and leaves the disk as it was (section 6).
- **v5.5 is additive although an older inspector cannot read `beskar7.ca-der`.** It stops because
  `beskar7.ca` is missing, before it calls any endpoint, and the run ends on its timeout. `/boot`
  renders the parameter only where it answered `404` before, and that run ended the same way.
