# PhysicalHost

> **Audience:** Operators
>
> This page describes `main`, which can be ahead of the latest release. Items marked *from v0.17.0*, and
> everything about pre-boot hooks (`WaitingForBootHook`), are not in v0.16.x; for the release you run, read the docs
> at its tag, for example [v0.17.0](https://github.com/beskar7/beskar7/tree/v0.17.0/docs).

`PhysicalHost` is the Beskar7 CRD that represents one bare-metal server and its BMC connection. The reconciler that owns it is `controllers/physicalhost_controller.go`.

For the full field reference, see [API Reference: PhysicalHost](api-reference.md#physicalhost). This page covers operational behavior — when fields move, what conditions mean, how the lifecycle works.

## Identity

- **API:** `infrastructure.cluster.x-k8s.io/v1beta2`
- **Kind:** `PhysicalHost`
- **Short name:** `ph`
- **Scope:** Namespaced
- **Categories:** `cluster-api` (`kubectl get cluster-api` lists hosts)
- **clusterctl:** the CRD carries `clusterctl.cluster.x-k8s.io`, so `clusterctl move` discovers hosts, and `clusterctl.cluster.x-k8s.io/move-hierarchy`, so every host in the namespace is moved together with the Secret and ConfigMap it owns — nothing owns a host, so without it a move would leave all hosts behind. The BMC credentials Secret is yours, not the host's: label it `clusterctl.cluster.x-k8s.io/move=""` or create it on the target first, with its [address annotations](#binding-the-credentials-to-their-bmc) (see [Installation](installation.md#clusterctl-move)).

## Spec at a glance

```yaml
spec:
  redfishConnection:
    address: "https://192.168.1.100"
    credentialsSecretRef: "bmc-credentials"
    insecureSkipVerify: false        # default
    # caBundleSecretRef: bmc-ca-bundle  # optional, mutually exclusive with insecureSkipVerify=true
  # networkDataSecretRef: host-net     # optional, Secret with this host's network config (see the API reference)
  # cleaning:                        # optional, wipe the disks on release
  #   mode: Metadata                 # default Disabled
  #   request: ""                    # set a new value to retry a failed wipe
  # inspection:                      # optional, onboarding run before any claim (see Onboarding)
  #   imageURL: http://images.example.com/inspector
  #   request: ""                    # set a new value to start one run
  # inspector:                       # optional, how the inspector boots
  #   console: ["tty0", "ttyS0,115200n8"]  # kernel consoles, last one is /dev/console
  # consumerRef and consumerPool are set by the Beskar7Machine controller; do not set manually
```

The credentials Secret must contain `username` and `password` keys (Opaque). It must live in the same namespace as the PhysicalHost, and it must say which BMCs its credentials may be sent to — see the next section.

### Binding the credentials to their BMC

Anyone allowed to edit a `PhysicalHost` can change its `address`. Without a binding, pointing a host at an endpoint you control, with `insecureSkipVerify: true`, and naming any Secret in the namespace as its `credentialsSecretRef` made the controller send that Secret's username and password to you on its first Redfish request. So the Secret decides where its credentials go through annotations on the **Secret**, never on the host:

| Annotation (on the credentials Secret) | Required | Meaning |
|---|---|---|
| `beskar7.infrastructure.cluster.x-k8s.io/bmc-addresses` | always | The BMC addresses these credentials may be sent to, separated by commas and/or whitespace. |
| `beskar7.infrastructure.cluster.x-k8s.io/bmc-insecure-transport` | for an `http://` address or `insecureSkipVerify: true` | Must be exactly `"true"`. Allows sending the credentials over a connection that does not verify the BMC. |
| `beskar7.infrastructure.cluster.x-k8s.io/bmc-ca-secret` | for a host with `caBundleSecretRef` | The name of the Secret, in the same namespace, holding the CA these BMCs present. A host's `caBundleSecretRef` must be exactly this name. |

The host of `redfishConnection.address` (the part between `://` and the port) is matched against `bmc-addresses` entries:

| Entry | Matches | Does not match |
|---|---|---|
| `10.0.0.5`, `2001:db8::1` | that IP address | anything else |
| `10.0.0.0/24`, `2001:db8::/32` | IP addresses in the range | hostnames, even `10.0.0.5.nip.io` |
| `bmc01.example.com` | that hostname, case-insensitively | subdomains |
| `*.bmc.example.com` | one or more labels under the suffix: `r1.bmc.example.com`, `a.r1.bmc.example.com` | `bmc.example.com` itself, `xbmc.example.com`, IP addresses |

Matching is literal: a hostname is matched as written, and a CIDR never matches a hostname. A listed name is resolved only when the manager connects, and then as an absolute DNS name, without the pod's search path: `bmc1.lab` is looked up as `bmc1.lab.`, never first as `bmc1.lab.<namespace>.svc.cluster.local`, where a Service named `bmc1` in a namespace called `lab` would otherwise answer. An in-cluster BMC is therefore written fully qualified — `mock-redfish.my-namespace.svc.cluster.local`, with your cluster's domain — in both the host's `address` and `bmc-addresses`; a short in-cluster name fails its DNS lookup (`BMCUnreachable`). (Behind the manager's `--bmc-proxy` the proxy resolves the name instead and none of this applies; see [Reaching BMCs through a proxy](security/configuration.md#reaching-bmcs-through-a-proxy).) List IP addresses where you can, and otherwise fully-qualified names under a domain you control. CIDRs wider than /8 (IPv4) or /32 (IPv6), and wildcards over a public suffix (`*.com`, `*.co.uk`, `*.lab`, `*.svc`), are rejected. The address must be an `http://` or `https://` URL with a host, no `user:password@` part, and no query (`?`) or fragment (`#`). **Any malformed entry authorises no address at all**, so a typo shows up as a refusal instead of silently widening or narrowing the list.

The credentials go only to the address's origin — its scheme, host and port. A redirect from the BMC to anywhere else (another port, another host or a subdomain, or `http://` on the same host), or a link in a BMC response that names another host, is refused before anything is sent, and the call fails with `RedfishConnectionFailed` or `RedfishQueryFailed`.

When the Secret does not authorise the host's address, the controller makes no Redfish request: the host reports `RedfishConnectionReady = False (CredentialsNotAuthorized)` with a message naming the annotation to add and the address's host, never the credentials. An unclaimed or `InUse` host goes to `Error` (and is not claimed); an `Inspecting`, `Deploying` or `Ready` host keeps its state. A `Beskar7Machine` holding the host waits (`InfrastructureReady = False (WaitingForBMC)`) instead of failing, and nothing is reprovisioned. Annotating the Secret recovers the host at once: the controller watches the Secret.

List the addresses your BMCs really have. Do not widen the list to whatever the hosts currently say — a host someone already re-pointed would put their endpoint on it. Re-pointing a host to another address that *is* on the list still works; that is an integrity concern the list does not address, not a credential leak.

When `caBundleSecretRef` is set, the manager builds an HTTP client whose TLS roots include the CA bundle. The Secret data must contain a `ca.crt` (preferred) or `tls.crt` key with PEM bytes, and the credentials Secret must name it in `bmc-ca-secret` (above): the CA decides who can answer as the BMC, so whoever can edit a host must not be the one choosing it. A `caBundleSecretRef` the credentials Secret does not name is refused like an unlisted address, with `CredentialsNotAuthorized`, and the message does not repeat the name the annotation holds. Setting `caBundleSecretRef` together with `insecureSkipVerify: true` is rejected — the controller marks `RedfishConnectionReady = False (InsecureCABundleConflict)` and makes no Redfish request. It rechecks every 5 minutes, and a change to the spec or to the Secret reconciles the host at once.

## Lifecycle

The reconciler drives `Status.State` through these transitions:

```
created → Available                            (BMC reachable, no consumer)
Available → InUse                              (Beskar7Machine claims via spec.consumerRef)
InUse → Inspecting                             (Beskar7Machine sets the signed inspection-request annotation)
Inspecting → Deploying                         (inspection report consumed from ConfigMap, validated)
Deploying → Ready                              (inspector POSTs /api/v1/provisioned; see contract §4.4)
Deploying → Error                              (inspector POSTs /api/v1/provision-failed; see contract §4.5)
Inspecting → unchanged, then Ready             (claimed; /provisioned before Deploying: kept until Deploying)
Inspecting → unchanged, then Error             (claimed; /provision-failed before Deploying: kept until Deploying)
Error about the BMC → Error of a failed run    (claimed; /provision-failed on a host v0.8.0 or earlier left in a BMC Error over Deploying)
Error about the BMC → Ready                    (claimed; /provisioned on a host v0.8.0 or earlier left in a BMC Error over Deploying)
Inspecting → Error                             (inspection timeout, default 10 min)
InUse or unclaimed → Error                     (BMC unreachable, TLS conflict, missing credentials, credentials not authorised for the address)
Inspecting/Deploying/Ready → unchanged         (claimed; BMC unreachable, missing/refused credentials, credentials not authorised for the address, a rejected certificate, a malformed address, no ComputerSystem, or the insecureSkipVerify/CA-bundle conflict: only RedfishConnectionReady reports it, and the run goes on)
Error → Available, or InUse if claimed         (operator fixes spec, BMC recovers)
Error of a failed run (claimed) → unchanged    (the two run failures above: kept until release, whatever the BMC does)
any claimed state → Available                  (Beskar7Machine deletion clears consumerRef; cleaning.mode Disabled)
any claimed state → Cleaning                   (Beskar7Machine deletion clears consumerRef; cleaning.mode Metadata)
Cleaning → Available                           (inspector POSTs /api/v1/cleaned; host powered off)
Cleaning → Error                               (inspector POSTs /api/v1/clean-failed, or --cleaning-timeout, also for a refused boot; held until a new cleaning.request or cleaning.mode Disabled)
Available → Onboarding                         (new spec.inspection.request on an unclaimed host)
Onboarding → Available                         (report applied, --onboarding-timeout, BMC refused the boot, or spec.inspection removed; host forced off)
Onboarding → InUse                             (claimed during the run; the run ends with no power action)
```

For the diagram and the full transition table, see [State Management](state-management.md).

## Disk cleaning on release

By default a released host goes straight back to `Available` with its disks as they were, including the previous OS and the join secret in `/oem/99_beskar7.yaml`. Set `spec.cleaning.mode: Metadata` to have the metadata on its disks wiped first. The field is on the host, so the host's owner decides; the `Beskar7Machine` that held it cannot turn it off.

1. When the claim is released, the host goes to `Cleaning` (`HostCleaned=False`, `CleaningPending`; `HostAvailable=False`, `HostCleaning`). Machine deletion does not wait for the wipe.
2. Once the BMC answers, the controller mints credentials for the run into `<host>-bootstrap-token` (`purpose: clean`, no `consumer`), sets a one-time PXE boot and powers the host on, or restarts it if it is on (`CleaningInProgress`, `status.cleaning.startedAt`).
3. `/boot` renders the inspector from `--cleaning-image-url` with `beskar7.mode=clean` and none of a claim's parameters. The inspector zeroes the first and last 8 MiB of every eligible disk and of every partition on it, then posts `/api/v1/cleaned` (contract v4.4 §4.7, §9.3). A disk is eligible when it is physical, not removable, writable and does not back the running system; removable, read-only, virtual (`loop`, `dm-*`, `md*`) and empty devices are skipped. The cleaning token is accepted there and on `/api/v1/clean-failed` only; it never reaches bootstrap data.
4. On `/cleaned` the controller clears the boot override, forces the host off, removes the run's credentials and makes the host `Available` (`HostCleaned=True`).

This is a metadata reset, not sanitisation or a secure erase. It removes the partition tables, their GPT backups and the filesystem, RAID and LVM signatures, so nothing stale boots or assembles. The data blocks, including the previous join secret in `/oem/99_beskar7.yaml`, stay on the disk and are recoverable, and skipped disks are not touched. Use it to reuse a host within one trust domain. Before a host moves between tenants that do not trust each other, or is decommissioned, take it out of use and sanitise its disks out of band with a method suited to the media ([SECURITY.md](../SECURITY.md#known-limitations-by-design-not-vulnerabilities)).

A run that reports `/clean-failed`, or nothing within `--cleaning-timeout` (default `20m`), leaves the host in `Error` with `HostCleaned=False` (`CleaningFailed` or `CleaningTimedOut`), and the controller holds it there: it is never made `Available` with its disks unwiped. To go on, either set `spec.cleaning.request` to a new non-empty value to run the cleaning again, or set `spec.cleaning.mode: Disabled` to release it as it is (`HostCleaned=False`, `CleaningSkipped`). Setting `Disabled` while the host is `Cleaning` stops the run the same way.

*From v0.17.0:* a BMC that refuses the boot is retried until `--cleaning-timeout` has passed since the run started, or since the first refused boot after a BMC outage. A passing fault (a connection error, a timeout or HTTP `502`, `503` or `504`) is retried every 15 seconds, as for any BMC outage, and `RedfishConnectionReady=False` (`BMCUnreachable`) says why; any other error is retried with a growing delay, up to 30 minutes. Then the run ends the same way, with `HostCleaned=False` (`CleaningTimedOut`) and `InspectorBooted=False` (`BootTimedOut`), and the controller tries once to force the host off, since the BMC may have acted on a power-on it answered with an error. A BMC that does not answer at all is not counted: while it is down the run waits and `InspectorBooted` is removed, and the first boot the BMC refuses once it is back starts a new `--cleaning-timeout`. So a BMC that keeps dropping out between refused boots restarts the timeout each time, and its run does not time out. In v0.16.0 and v0.16.1, a refused cleaning boot is retried with a growing delay, up to 30 minutes, and `--cleaning-timeout` counts only from a boot that went through (`status.cleaning.startedAt`), so a BMC that keeps refusing the boot keeps the host in `Cleaning`.

`spec.cleaning.request` is an opaque string. The controller copies every change to `status.cleaning.observedRequest`, but starts a run only when the host is held after a failed run. A value changed at any other time, for example while the host is still `Cleaning`, is only recorded, so it never retries a later failure on its own. The controller then emits a `CleaningRequestIgnored` Warning event with the reason and the host's state; a conflict on the status write can emit it again:

```sh
kubectl patch physicalhost <host> --type merge -p '{"spec":{"cleaning":{"request":"retry-'"$(date +%s)"'"}}}'
```

An unclaimed host with `Metadata` and no state at all is wiped too. That covers a host created with the field set, which is wiped once before it is first `Available`, and a host moved by `clusterctl move`, which drops `status`: a host that was `Cleaning` or held in `Error` on the source would otherwise arrive unwiped and become `Available`. Setting `Metadata` on any other `Available` host does not wipe it; the wipe runs at its next release. The exception is a `PhysicalHostPool` member: a pool claims only hosts with `HostCleaned=True`, so an `Available` member with `Metadata` and no `HostCleaned=True` is wiped once (see [PhysicalHostPool](physicalhostpool.md)). A wipe also drops the host's `status.inspectionReport`, since it came from the last claimant's inspector, so `hardwareRequirements.matchAt: Claim` does not match the host until a new report exists.

Without `--cleaning-image-url` (chart value `cleaning.imageURL`), hosts that opted in wait in `Cleaning` with `HostCleaned=False`, `CleaningNotConfigured`.

## Onboarding

Onboarding inspects an `Available`, unclaimed host through its BMC before any claim, so its report is on `status.inspectionReport` when a `Beskar7Machine` with `hardwareRequirements.matchAt: Claim` looks for a host, and asset tooling can read it from the `PhysicalHost`. Set `spec.inspection` and a new `request` to start one run, or set `policy: OnRegistration` ([Onboarding policy](#onboarding-policy)):

```yaml
spec:
  inspection:
    imageURL: http://images.example.com/inspector   # the inspector to boot, contract v4.5 or later
    request: "2026-12-11"                           # any new value starts one run
```

1. The controller reads the host from the API server, and only if it is still `Available` and unclaimed it writes `Onboarding` (phase `Pending`, a new `status.inspection.runID`). The write fails if a claim landed meanwhile, and the claim fails if this write landed first, so a host is never both. Claims take only `Available` hosts, so an `Onboarding` host is never claimed; `HostAvailable=False`, `OnboardingInProgress`.
2. It mints credentials for the run into `<host>-bootstrap-token` (`purpose: inspect`, `run-id`, the image URL, no `consumer`) and sets phase `Booting`. Then it sets a one-time PXE boot and powers the host on, or restarts it if it is on (`status.inspection.startedAt`).
3. `/boot` renders the inspector from the run's image URL with `beskar7.mode=inspect` and none of a claim's parameters. The inspector posts its report to `/inspection` with the run's token, the only route that token opens, and powers off (contract §9.4).
4. The controller applies the report to `status.inspectionReport` (`HardwareInventoried=True`, `InventoryComplete`, phase `Complete`), clears the boot override, forces the host off (the inspector ignores ACPI), removes the run's token and nonce from the Secret and makes the host `Available`. A report is applied at most 2 minutes after the run's token expired, so nothing signed with it counts once the run is over. The claim's own `inspectionPhase` and `HostInspected` are left alone.

A run that reports nothing within `--onboarding-timeout` (default `10m`, chart value `onboarding.timeout`) is ended the same way without a report: phase `Timeout`, `HardwareInventoried=False`, `OnboardingTimedOut`. An inspector older than contract `v4.5` never reports in inspect mode, so its run always ends here. If the BMC refuses the PXE boot or the power-on, the run ends at once with phase `Failed` and `OnboardingFailed`. A passing fault is not a refusal: on a connection error, a timeout or HTTP `502`, `503` or `504` the run stays `Booting`, `RedfishConnectionReady=False` (`BMCUnreachable`) says why, and the controller tries the same boot again every 15 seconds, as for any BMC outage, until `--onboarding-timeout` has passed since the run started, or since the first refused boot after a BMC outage. Then the run ends with phase `Timeout`, `HardwareInventoried=False` (`OnboardingTimedOut`) and `InspectorBooted=False` (`BootTimedOut`). A BMC that does not answer at all is not counted: while it is down the run waits and `InspectorBooted` is removed, and the first boot the BMC refuses once it is back starts a new `--onboarding-timeout`. So a BMC that keeps dropping out between refused boots restarts the timeout each time, and its run does not time out; remove `spec.inspection` to end it. A pause is counted. After a refused power-on the controller still clears the boot override and tries to force the host off, since the BMC may have acted despite the error. A report already on the host stays in every case. Set a new `request` to try again; the controller never retries by itself.

`request` acts only on an `Available`, unclaimed host. On a claimed host, a host that is `Cleaning` or held after a failed wipe, or during a run, a new value is recorded in `status.inspection.observedRequest`, `status.inspection.message` says why, the controller emits an `OnboardingRequestIgnored` Warning event with the reason and the host's state (again if the status write conflicts), and it never starts a run later. The controller reads `request` once the host's BMC answers.

A run is held through a BMC outage: the host stays `Onboarding`, and the first report that arrives meanwhile is applied (a run takes one report; any later one is refused), but the host goes back to `Available` only once the controller has forced it off. Removing `spec.inspection` during a run ends it the same way and removes `HardwareInventoried`. A host claimed during a run, which the write in step 1 rules out except by hand, gets no power action: the run ends `Failed` and the claim takes the host. A paused host (`cluster.x-k8s.io/paused`) starts no run, and a run in progress waits, its timeout checked once it is unpaused.

A cleaning run drops the report it wipes the disks under, which sets `HardwareInventoried=False`, `ReportCleared`, and clears `status.inspection.runID`. It keeps `status.inspection.observedRequest`, so a `request` set earlier does not start a run.

### Onboarding policy

*From v0.17.0.* The v0.16.0 and v0.16.1 CRDs have no `spec.inspection.policy` field; every run there starts from a `request`.

`spec.inspection.policy` says when a host is onboarded. `OnDemand`, the default, runs only on a new `request`, as above. `OnRegistration` also starts one run on its own once the host is `Available` and unclaimed and `status.inspection.runID` is empty:

```yaml
spec:
  inspection:
    imageURL: http://images.example.com/inspector
    policy: OnRegistration   # onboard on its own; default OnDemand
```

So an `OnRegistration` host is onboarded when it is registered, when an existing host gets the policy and has no run yet, and again after each cleaning run, since that clears `runID`. A run that ends `Timeout` or `Failed` keeps its `runID`, so it is not retried on its own; set a new `request` to try again.

An `OnRegistration` host is claimable only once an onboarding run has applied its report (`HardwareInventoried=True`). Before its run, during it, after a cleaning run, and after a run that ends `Timeout` or `Failed`, claims skip it. A waiting `Beskar7Machine` says why in its `PhysicalHostAssociated` condition (`... skipped because they wait for their onboarding run`, or `... because their onboarding run did not report`) and is woken as soon as the host is `Available` again. After a failed run, fix the cause and set a new `request`, or set `policy: OnDemand` to use the host without a report. With the cap, hosts become claimable only as fast as their runs go through; keep `OnDemand` for hosts that must be claimable at once.

### Onboarding cap

*From v0.17.0.* The v0.16.0 and v0.16.1 managers have no `--max-concurrent-host-inspections` flag and exit if given one, and charts 0.16.0 and 0.16.1 ignore `onboarding.maxConcurrent`.

`--max-concurrent-host-inspections` (default `5`, chart value `onboarding.maxConcurrent`) caps how many onboarding runs are in progress at once, so registering many hosts together does not boot them all into the inspector at the same time. It counts every run, on `request` or by policy, across all the hosts the manager watches. A run held by a BMC outage (`RedfishConnectionReady=False`) or a pause boots nothing, so it does not count until its BMC answers or the pause ends; the count can then go over the cap for a while. Cleaning runs are not counted. `0` means no cap; a value below `0` stops the manager at startup.

A host over the cap stays `Available` and waits: its `request` is not used up, `status.inspection.message` says `Waiting for a free onboarding slot (N/N running)`, a `Normal` event `OnboardingWaiting` (action `Onboard`) is emitted once when it starts waiting, and the controller looks at it again every 30 seconds. The count comes from the controller's cache plus the runs the manager has just started that the cache does not show yet, so it needs no extra API calls. A run the manager started is counted that way for up to a minute, so the count is exact, with any `--max-concurrent-reconciles`, as long as the cache catches up within a minute. After a manager restart it is rebuilt from the cache.

`clusterctl move` drops `status`, and with it `status.inspection.observedRequest`, so a host whose `spec.inspection.request` is set runs once more on the target, as soon as it is `Available` and its BMC answers. The run writes no disk, so this is harmless; clear `request` before the move if you don't want it.

## Holding a boot

*From v0.17.0.* Pre-boot hooks are not in v0.16.0 or v0.16.1, which boot a host regardless of these annotations.

Another controller can make Beskar7 wait before it boots a host, for example until the host's switch port is back on the boot network, a DHCP entry for its MAC exists, or a firmware update through Redfish has finished. It sets an annotation with the prefix `pre-boot.hook.beskar7.infrastructure.cluster.x-k8s.io/`, one key per owner, named after the owner. The value is ignored:

```yaml
metadata:
  annotations:
    pre-boot.hook.beskar7.infrastructure.cluster.x-k8s.io/fabric-controller: ""
```

While any such key is on the host, Beskar7 starts no boot on it: no cleaning run, no onboarding run, no inspection boot of a claimed host, no power-on of a host found off during its inspection, and no first boot of the installed OS after an inspector of contract `v5.2` or later has powered the host off. A held first boot keeps the host `Deploying` with `InstalledOSBooted=False`, reason `WaitingForBootHook`. Each owner removes its own key; Beskar7 never removes one. A host without the annotation boots as before.

- The controller reads the annotations from the API server right before every boot attempt, retries included, and before it mints a run's credentials. A hook added between two refused boots stops the next one.
- A boot that was already sent goes on. Set the hook while no run can start (the host `Ready`, or claimed and provisioned), or in the manifest that creates the host when it has `spec.inspection.policy: OnRegistration`; otherwise onboarding can boot it first.
- If a hook comes after a run's credentials were minted, Beskar7 retires them, so the host can't fetch the inspector on its own during the hold; the boot after the hold mints new ones. A claimed host gets the same: when its inspection boot fails, or a hook holds it before that boot was sent, Beskar7 expires the claim's boot nonce and keeps its token.
- A held cleaning or onboarding run stays `Cleaning` or `Onboarding`, with its run condition (`HostCleaned` or `HardwareInventoried`) `False`, reason `WaitingForBootHook`, and a message that names the owners and when the hold began: `Boot held by fabric-controller since 2026-12-16T10:00:00Z`. `InspectorBooted` is `False` with the same reason. A held cleaning never makes the host `Available`, so the last claim's data stays unreachable.
- `--cleaning-timeout` and `--onboarding-timeout` do not count the hold: when the last hook goes, the run's boot clock starts again.
- A host with a hook starts no onboarding run: it stays `Available`, its `request` is not used up, and `status.inspection.message` says `Waiting for pre-boot hooks: <owners>`. Once the hooks go, it waits for a slot under [the onboarding cap](#onboarding-cap) like any other host, so removing many hooks at once does not boot past the cap. A run that was already `Onboarding` when its hook came keeps its slot while held, since it boots as soon as the hook goes.
- A claimed host shows the hold on its `Beskar7Machine`: `InfrastructureReady=False`, `WaitingForBootHook`. A hook that comes during the inspection does not stop the inspection timeout, which counts from the boot, so a long hold there fails the machine with `InspectionTimedOut`.
- A new claim takes a host without a hook first, and a held host only when no other matching host is free. A host already claimed keeps its claim.
- A hook that nobody removes holds the host forever, as Cluster API's `pre-drain` and `pre-terminate` hooks do.

The annotation is not bound to the host's token with an HMAC, unlike the annotations that drive the host's status (see [Security](security/README.md)): the owner controllers don't hold that token. It needs no binding, because it can only delay a boot, and anyone who can patch the host can already stop it with `cluster.x-k8s.io/paused`.

## Inspector console

The inspector writes its progress to the kernel's consoles. Without a `console=` parameter the kernel uses its default, usually the VGA console only, so a serial-over-LAN session or a VM's serial log shows nothing after iPXE. Set `spec.inspector.console` to the consoles to write to:

```yaml
spec:
  inspector:
    console: ["tty0", "ttyS0,115200n8"]
```

`/boot` renders one `console=` per entry at the end of the inspector's kernel line, on a claim's boot, on a cleaning boot and on an onboarding run's inspect boot (contract §5). If the kernel line gets longer than the kernel keeps, `/boot` leaves the consoles out and the manager logs it ([Keep the callback CA small](ipxe-setup.md#keep-the-callback-ca-small)). The field is on the host because the serial port depends on the hardware: serial-over-LAN is on `ttyS0` or `ttyS1` depending on the vendor. The kernel writes its messages to every console listed, and beskar7-inspector v0.7.0 and later do the same with their own lines. The order decides which entry becomes `/dev/console`, the last one. Inspector v0.6.0 and older write only to their stdout, which is `/dev/console`, so with one of those put the console you watch last.

Every boot also gets `loglevel=5`, with or without `spec.inspector.console`, so the kernel's print of its command line, which carries the host's bootstrap token, stays off every console, including a BMC's recorded virtual KVM. The kernel prints a message only when its level is below `loglevel`, so that notice-level line is hidden while warnings, such as missing NIC firmware, still show.

Each entry is a device name such as `tty0`, `ttyS1`, `ttyAMA0` or `hvc0`, optionally followed by serial options such as `,115200n8`; at most 4 entries. A value that does not match is refused by the API server, and `/boot` checks it again before rendering: a host whose value slipped through gets the same opaque `404` as any other failed render, and does not boot.

The inspector's [console guide](https://github.com/beskar7/beskar7-inspector/blob/main/docs/console.md) explains what its lines mean.

## Bootstrap signaling

The PhysicalHost reconciler publishes the host's bootstrap URL, `<--bootstrap-url-base>/api/v1/bootstrap/<namespace>/<name>`, in `Status.Bootstrap.URL`. It computes the value itself (`controllers/bootstrap_credentials.go:mirrorBootstrapCredentials`) and writes it in the same pass that mirrors the host's credentials, so the URL and `Status.Bootstrap.TokenHash` appear together, once a machine has claimed the host and minted them. A release does not clear it, and a change to `--bootstrap-url-base` shows in the next reconcile. Nothing is signalled through an annotation, so patching the host cannot change it.

The `infrastructure.cluster.x-k8s.io/bootstrap-url` annotation older releases used for this is retired: the reconciler removes one on sight without reading it.

The callback credentials — the bearer token and the boot nonce — never travel through the PhysicalHost. The Beskar7Machine controller mints them into a Secret named `<host-name>-bootstrap-token`, owned by the PhysicalHost (so it is GC'd when the host is deleted), with keys `plaintext-token`, `token-issued-at`, `token-expires-at`, `plaintext-boot-nonce`, `boot-nonce-expires-at`, `consumer` (the name of the `Beskar7Machine` they were minted for) and, once the run is over, `run-ended-token-hash`. That Secret is the only thing the callback server checks, only while the host's `ConsumerRef` names that machine, and only if its controller owner reference names this PhysicalHost by UID: the controller never uses or takes over a Secret of that name that it did not create for the host. The token's expiry is cut to 5 minutes, and only `/provisioned` and `/provision-failed` still accept it, once the host is `Ready`, and once its claiming `Beskar7Machine` has failed terminally, except while the host is in an `Error` about its BMC (a `/provisioned` report still lands there). The PhysicalHost reconciler watches it and mirrors the hashes and expiries into `Status.Bootstrap.{TokenHash, IssuedAt, ExpiresAt, BootNonceHash, BootNonceExpiresAt}` for operators; nothing authenticates against the mirror.

The Secret's `purpose` key says which routes its token opens:

| `purpose` | Bound to | Routes |
|---|---|---|
| none, or `provision` | `consumer`, the claiming `Beskar7Machine` | `/boot`, `/inspection`, `/bootstrap`, `/network-data`, `/provisioned`, `/provision-failed` |
| `clean` | nothing (unclaimed `Cleaning` host) | `/boot`, `/cleaned`, `/clean-failed` |
| `inspect` | `run-id`, which must equal `status.inspection.runID` (unclaimed `Onboarding` host, run `Booting`) | `/inspection` |

Only a claim's token ever gets a 200 from `/bootstrap`, where the join secret is. A claim's Secret is written without a `purpose` key for now, as v0.14 wrote it: v0.14 refuses a `provision` purpose, so a rollback to v0.14, or a v0.14 callback-only instance (`--controllers=none`) next to newer controllers, would otherwise fail every run in flight. A later release will write `provision`, which is already read as a claim's. A Secret with no `purpose` counts as a claim's only when it has a `consumer`. A report annotation signed with `inspect` credentials uses its own HMAC domain (`beskar7-inspect-binding-v1`) and binds the run ID, so it can't be replayed as a claim's. Nothing mints `inspect` credentials or sets `status.inspection.runID` yet, so today no `inspect` token exists; `/boot` does not render one.

The `infrastructure.cluster.x-k8s.io/bootstrap-token` and `infrastructure.cluster.x-k8s.io/boot-nonce` annotations are retired: earlier releases promoted them into `Status.Bootstrap`, which let anyone allowed to patch a PhysicalHost forge callback credentials. The reconciler removes either one on sight without reading it.

## Inspection requests

The Beskar7Machine controller drives a run through one more annotation, `infrastructure.cluster.x-k8s.io/inspection-request`. The reconciler applies it, then removes it together with its binding:

| Value | The machine writes it when | The reconciler |
|---|---|---|
| `inspect` | it has stored the host's callback credentials and booted the host into the inspector | `Inspecting`, `InspectionPhase=Booting` (kept at `Complete` if the inspection report already arrived); starts the inspection clock. Applied only to a host that is `InUse`; on any other state the request is removed and nothing changes |
| `inspect-complete` | it has validated the inspection report | `Deploying`, `HostInspected=True`; starts the deployment clock |
| `timeout` | the inspection timeout has run out | `Error` (`Inspection timed out`), `InspectionPhase=Timeout`; kept until the host is released |

The request counts only with the binding in `infrastructure.cluster.x-k8s.io/inspection-request-binding`, which the machine writes in the same patch: an HMAC-SHA256, keyed by the host's bearer token, over the request, the host, and the claim and boot cycle the token was minted for. The machine signs with the credentials in the host's `<host>-bootstrap-token` Secret, and an `inspect` with the ones it has just written there. The reconciler checks the binding against that Secret, read from the API server and not through the cache, so a request written by hand, one whose value was edited, or one signed in an earlier boot cycle or claim is removed and does nothing else. A request not applied yet when an older release's controller is replaced has no binding and is removed; the machine writes `inspect` and `inspect-complete` again, signed, in its next pass. See [State Management → The inspector's and the machine's annotations carry a binding](state-management.md#the-inspectors-and-the-machines-annotations-carry-a-binding).

## Inspection result handoff

The inspection HTTP handler does not write to `PhysicalHost.Status` directly. Instead, it stores the validated `InspectionReport` on a ConfigMap named `<host>-inspection-result` (owner-ref → PhysicalHost) and patches an `infrastructure.cluster.x-k8s.io/inspection-result-ref` annotation onto the host. The reconciler consumes the ConfigMap, writes the report to `Status.InspectionReport`, marks `HostInspected=True`, deletes the ConfigMap, and clears the annotation. This keeps the controller as the sole writer of the host's status.

The annotation carries a binding in `infrastructure.cluster.x-k8s.io/inspection-result-ref-binding`, written in the same patch: an HMAC-SHA256, keyed by the host's bearer token, that covers the ConfigMap's name and the SHA-256 of the `report.json` stored in it. The reconciler hashes the `report.json` it reads and checks the binding against the host's `<host>-bootstrap-token` Secret before it uses any of it, so an annotation written by hand, or a ConfigMap rewritten after the handler bound it, is removed and ignored, and the ConfigMap is left alone. The `provisioned-request` and `provision-failed-request` annotations the other two callbacks leave are bound the same way, and so are the machine's inspection requests (above); see [State Management → The inspector's and the machine's annotations carry a binding](state-management.md#the-inspectors-and-the-machines-annotations-carry-a-binding).

## PCI device labels

A separate reconciler, `PhysicalHostPCILabelReconciler`, labels inspected hosts with readable GPU names so a `Beskar7Machine` can pick GPU hosts without knowing raw PCI IDs (see [Steering the claim](beskar7machine.md#steering-the-claim-hostselector-and-failure-domains)).

- Names come from one ConfigMap, `capb7-system/capb7-pci-device-names` (`--pci-label-configmap=<namespace>/<name>`). An empty flag disables the reconciler.
- ConfigMap data maps a lowercase `vendorID-deviceID` key to a label value, for example `10de-2331: nvidia-h100`. ConfigMap keys cannot contain `:`, hence the hyphen.
- Only display (class `03`) and accelerator (class `12`) devices are labeled, and only when their `vendorID-deviceID` is in the ConfigMap. There is no fallback to raw IDs; class alone is not enough because server BMC video chips are also class `03`. The inspector and contract are unchanged.
- Labels use the prefix `pci.beskar7.infrastructure.cluster.x-k8s.io/`; the value is the device count, for example `pci.beskar7.infrastructure.cluster.x-k8s.io/nvidia-h100: "2"`. Only keys under this prefix are patched; other labels on the host are left alone.
- Labels are recomputed on every new inspection report and every ConfigMap change, and stale prefixed keys are removed. A missing ConfigMap clears the prefixed labels. Hosts without a stored inspection report are skipped, and a paused host (`cluster.x-k8s.io/paused`) is not relabeled until it is unpaused.
- A cleaning run drops the inspection report, so the labels go with it. This affects every `PhysicalHostPool` member, and any host with `spec.cleaning.mode: Metadata`, on release. With the default `spec.inspection.policy: OnDemand` the labels return only after a new inspection run, so set `OnRegistration` on hosts that should be re-inspected after cleaning. Until then the host carries no labels, so `DoesNotExist` also matches a GPU host that was never inspected or was wiped; use `Exists` to select GPU hosts and `hardwareRequirements.pciDevices` to keep machines off them.
- Device names must be valid Kubernetes label values, at most 63 characters. Invalid entries are skipped and reported with a Warning event (`PCILabelConfigMapInvalid`) on the ConfigMap; valid entries still work.
- Labels affect only future claims. `hostSelector` is evaluated when a `Beskar7Machine` claims a host, so changing a label or the ConfigMap never releases a claimed host.
- To list candidate keys and names from pci.ids, run `hack/scripts/pci-device-names.sh --filter <regex>` (reads `/usr/share/hwdata/pci.ids` by default, or pass `--url` to fetch from pci-ids.ucw.cz). `make sync-chart-cm-devices` refreshes both `charts/beskar7/files/pci-device-names.yaml` and `config/manager/pci-device-names.yaml` from `hack/scripts/pci-device-families.tsv`; edit that file to add a family, and add a `!vendorID-deviceID` line to leave out an ID a pattern would match (such as an NVSwitch). pci.ids does not map devices to PCI classes, so confirm the class before adding an entry.

## Conditions

Native `metav1.Condition` (`status.conditions[]`) — no `severity` field, and a `True` condition carries a `reason` too. `PhysicalHost` is not a CAPI contract resource: it has no `Ready` summary condition and no `Paused` condition — its pause check (`controllers/conditions.go:isPaused`) is the `cluster.x-k8s.io/paused` annotation on the host itself; a `PhysicalHost` has no owning `Cluster` to read `spec.paused` from. See [API Reference → Conditions and the CAPI mirror](api-reference.md#conditions-and-the-capi-mirror).

| Type | Meaning | True reason | Other reasons |
|---|---|---|---|
| `RedfishConnectionReady` | BMC reachable and authenticating successfully. | `RedfishConnected` | `BMCUnreachable` (the BMC cannot be reached at the network level; retried every 15 s and clears by itself, so a `Beskar7Machine` holding the host waits for it), `CredentialsNotAuthorized` (the credentials Secret does not [authorise the address, or the CA Secret](#binding-the-credentials-to-their-bmc); no request is made, and a `Beskar7Machine` holding the host waits for the Secret to be annotated), `MissingCredentials` (the credentials Secret is missing, unreadable, or lacks `username`/`password`), `RedfishConnectionFailed`, `RedfishQueryFailed`, `InsecureCABundleConflict`, `CABundleFetchFailed`. |
| `HostAvailable` | No consumer holds the host (`spec.consumerRef` is unset). Follows the claim only; BMC health is `RedfishConnectionReady`. | `HostAvailable` | `HostClaimed` (a consumer holds the host; back to `True` once the claim is released), `HostCleaning` (released and being wiped), `CleaningFailed` and `CleaningTimedOut` (held after a failed wipe), `OnboardingInProgress` (in an onboarding run). |
| `HostInspected` | An inspection report has been persisted. | `HostInspected` | `HostReleased` (host went back to `Available`; the prior run's inspection no longer describes it). |
| `HostCleaned` | The disks of a released host with `cleaning.mode: Metadata` were wiped. Present from that host's release until its next claim, which removes it. | `HostCleaned` | `CleaningPending`, `CleaningInProgress`, `CleaningFailed`, `CleaningTimedOut`, `CleaningNotConfigured`, `CleaningSkipped`, `WaitingForBootHook`. See [Disk cleaning on release](#disk-cleaning-on-release) and [Holding a boot](#holding-a-boot). |
| `NetworkDataReady` | The host's `spec.networkDataSecretRef` Secret can be served to the inspector. Present only while the ref is set. | `NetworkDataAvailable` | `NetworkDataSecretNotFound`, `NetworkDataNotAuthorized`, `NetworkDataInvalid`, `NetworkDataStale` (the Secret was rendered for another consumer in its `network-data-consumer` annotation). See [API Reference → Conditions](api-reference.md#conditions). |
| `InstalledOSBooted` | Beskar7 has powered the host on into its installed OS, after an inspector of contract `v5.2` or later powered it off. Set `False` when the `/provisioned` report is applied, and its `lastTransitionTime` is then; the host stays `Deploying` until it turns `True`. Removed on release. Absent for an older inspector, which reboots by itself. | `InstalledOSBooted` | `WaitingForPowerOff` (forced off 5 minutes after the report), `WaitingForBootHook` (see [Holding a boot](#holding-a-boot)), `ClearingBootOverride` (clearing the boot override failed without the BMC refusing it, for example because it did not answer or rejected the credentials; retried), `BootingInstalledOS` (the power-on was sent). |
| `InspectorBooted` (*from v0.17.0*) | The BMC accepted the boot of the host's last onboarding or cleaning run. While `False` with `BootPending`, its `lastTransitionTime` is when the run started, or the first refused boot after a BMC outage, and the run ends once its timeout has passed since then. `False` with `WaitingForBootHook` while a pre-boot hook holds the boot; its `lastTransitionTime` is then when the hold began. Removed when a run ends otherwise before its boot, while the BMC does not answer, and on a claim. | `Booted` | `BootPending`, `BootTimedOut`; `WaitingForBootHook` (see [Holding a boot](#holding-a-boot)). See [Disk cleaning on release](#disk-cleaning-on-release) and [Onboarding](#onboarding). |
| `HardwareInventoried` | The host holds the report of an onboarding run. Present only with `spec.inspection` set. | `InventoryComplete` | `OnboardingInProgress`, `OnboardingTimedOut`, `OnboardingFailed`, `ReportCleared`, `WaitingForBootHook`. See [Onboarding](#onboarding) and [Holding a boot](#holding-a-boot). |

## Deletion

`reconcileDelete` removes the finalizer and lets Kubernetes garbage-collect the host. The PhysicalHost reconciler does NOT call Redfish during deletion; that is the job of the consuming `Beskar7Machine` (best-effort `ClearBootSourceOverride` and a power-off before clearing `ConsumerRef`: graceful and confirmed, or forced for a host released mid-run — see [Beskar7Machine → Deletion](beskar7machine.md#deletion); the claim is held until the host is off, so the host is not `Available` before then). If a host is deleted while still claimed, the controller emits a warning event but does not block.

## Operator escape hatches

- **Force release:** Set `infrastructure.cluster.x-k8s.io/force-release: "true"` on the consuming `Beskar7Machine` before deletion. The Beskar7Machine controller will skip the BMC power-off / boot-clear during release, and stops waiting for a host it is already shutting down. Use only when the BMC is permanently unreachable.

## Example

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: bmc-credentials
  namespace: default
  annotations:
    # The only BMCs these credentials may be sent to (IPs, CIDRs, hostnames, *.suffix).
    beskar7.infrastructure.cluster.x-k8s.io/bmc-addresses: "192.168.1.100"
type: Opaque
stringData:
  username: "admin"
  password: "changeme"
---
apiVersion: infrastructure.cluster.x-k8s.io/v1beta2
kind: PhysicalHost
metadata:
  name: server-01
  namespace: default
  labels:
    topology.kubernetes.io/zone: rack-1   # published by Beskar7Cluster as a failure domain; honoured by Beskar7Machine when claiming
spec:
  redfishConnection:
    address: "https://192.168.1.100"
    credentialsSecretRef: "bmc-credentials"
```

## Print columns

`kubectl get physicalhost` shows `State`, `Ready`, `Inspected` (when the stored inspection report was produced, from `status.inspectionReport.timestamp`) and `Age`.

## See also

- [API Reference: PhysicalHost](api-reference.md#physicalhost)
- [State Management](state-management.md)
- [Architecture](architecture.md)
- [Troubleshooting](troubleshooting.md)
