# State Management

> **Audience:** Operators
>
> This page describes `main`, which can be ahead of the latest release. Items marked *from v0.17.0*, and
> everything about pre-boot hooks (`WaitingForBootHook`), are not in v0.16.x; for the release you run, read the docs
> at its tag, for example [v0.17.0](https://github.com/beskar7/beskar7/tree/v0.17.0/docs).

This page describes the lifecycle of a `PhysicalHost` — the states it moves through, what triggers each transition, and how to recover when it gets stuck.

The state constants are defined in `api/v1beta2/physicalhost_types.go`. The transitions are driven by `controllers/physicalhost_controller.go` and the `Beskar7Machine` reconciler in `controllers/beskar7machine_controller.go`.

## States

| Constant | Status string | Meaning |
|---|---|---|
| `StateNone` | `""` | A new host, until its first successful BMC contact moves it to `Available` (a failed one moves it to `Error`). An unclaimed host with `spec.cleaning.mode: Metadata` goes to `Cleaning` instead, also after `clusterctl move`, which drops `status`. |
| `StateUnknown` | `"Unknown"` | Defined in the API but never set by the controller. |
| `StateEnrolling` | `"Enrolling"` | Defined in the API but never set by the controller. |
| `StateAvailable` | `"Available"` | BMC reachable; no consumer claim. Eligible for a Beskar7Machine to claim, except a host with `spec.inspection.policy: OnRegistration` that has no onboarding report yet (`HardwareInventoried` not `True`). |
| `StateInUse` | `"InUse"` | A Beskar7Machine has claimed the host (`Spec.ConsumerRef` is set). |
| `StateInspecting` | `"Inspecting"` | The inspection image is booting / running on the host. |
| `StateDeploying` | `"Deploying"` | Hardware inspection passed and the inspector is writing the OS image to disk. Entered when the inspection report is accepted; left through the inspector's provisioned or provision-failed callback. The deployment timeout fails only the Beskar7Machine and does not signal the host. With an inspector of contract v5.2 or later the host stays here after its provisioned callback, with `InstalledOSBooted=False`, until the PhysicalHost reconciler powers it on into the installed OS. |
| `StateReady` | `"Ready"` | OS deployment complete (the inspector's provisioned callback was received). `Beskar7Machine.Spec.ProviderID`, `Status.Ready`, and `Status.Initialization.Provisioned` are set at this point. |
| `StateCleaning` | `"Cleaning"` | A host released with `spec.cleaning.mode: Metadata` is booting the inspector in clean mode to wipe its disks. Left for `Available` on the inspector's `/cleaned` report, or for a held `Error` on `/clean-failed` or the cleaning timeout. Never claimable. A pre-boot hook keeps it here before the boot (`HostCleaned=False`, `WaitingForBootHook`). See [PhysicalHost → Disk cleaning on release](physicalhost.md#disk-cleaning-on-release) and [Holding a boot](physicalhost.md#holding-a-boot). |
| `StateOnboarding` | `"Onboarding"` | An unclaimed host in an onboarding run (`spec.inspection.request`): booting the inspector in inspect mode to report its hardware before any claim. Left for `Available` once the report is applied and the host forced off, on `--onboarding-timeout`, when the BMC refuses the boot or when `spec.inspection` is removed. Never claimable. A pre-boot hook keeps it here before the boot (`HardwareInventoried=False`, `WaitingForBootHook`). See [PhysicalHost → Onboarding](physicalhost.md#onboarding) and [Holding a boot](physicalhost.md#holding-a-boot). |
| `StateError` | `"Error"` | A terminal-or-recoverable error condition. See `Status.ErrorMessage`. An unreachable BMC (`RedfishConnectionReady` reason `BMCUnreachable`) is the kind that clears by itself. A failed provisioning run — the inspector's `/provision-failed` report or an inspection timeout — is the kind that does not: a claimed host keeps that `Error` until it is released. |

The legacy `Claimed`, `Provisioning`, `Provisioned`, `Deprovisioning` strings from v0.3 are gone. The Go code previously kept deprecated alias constants (`StateClaimed = "InUse"`, etc.); those aliases have been removed. Code that imported them must switch to the canonical state constants above.

## State diagram

```
            (object created)
                  │
                  ▼
              Available  ◀───────────────────────────────────────┐
                  │                                              │
   Beskar7Machine │ sets spec.consumerRef                        │ Beskar7Machine
   (atomic claim) │                                              │ deletion releases
                  ▼                                              │ ConsumerRef
                InUse                                            │
                  │                                              │
   Beskar7Machine │ patches inspection-request="inspect"         │
                  ▼                                              │
              Inspecting ── inspection timeout ──► Error ¹       │
                  │                                              │
   PhysicalHost   │ inspection-result ConfigMap consumed,        │
   controller     │ report validated (inspection-complete signal)│
                  ▼                                              │
              Deploying  ── POST /provision-failed ² ─► Error ¹  │
                  │                                              │
   inspector      │ POSTs /api/v1/provisioned (202) ³            │
                  ▼                                              │
                Ready  ───────────────────────────────────────► (deletion)

              ┌───────────────────────────┐
              │   Error  (any state)      │  recovers when the underlying
              └───────────────────────────┘  problem clears (e.g. BMC reachable)

   ¹ The run failed. A claimed host keeps this Error, through any later BMC
     failure, until Beskar7Machine deletion releases it.
   ² Applied before the host tries its BMC, so a BMC failure cannot get in
     first. A report that arrives while the host is still Inspecting is kept
     until the host is Deploying.
   ³ Applied before the host tries its BMC as well, and kept the same way on a
     host still Inspecting. A /provision-failed report waiting with it wins.
     With a v5.2 inspector the host stays Deploying until the PhysicalHost
     controller has powered it on into the installed OS (InstalledOSBooted).
```

## What drives each transition

| From | To | Trigger | Where |
|---|---|---|---|
| (no state) | `Available` | First successful Redfish reconcile, no `ConsumerRef`. | `physicalhost_controller.go:reconcileNormal` |
| (no state) | `Cleaning` | No `ConsumerRef` and `spec.cleaning.mode: Metadata`: a new host, or one moved by `clusterctl move`, which drops `status`. Before the BMC is tried. | `physicalhost_cleaning.go:startCleaningOnRelease` |
| any state but `Cleaning` and `Onboarding` | (no state) | No `ConsumerRef`, but a provisioned `Beskar7Machine` that is not being deleted names the host in its `providerID`: the `PhysicalHost` was deleted and created again without its claim, or the claim was removed by hand. `HostAvailable` is `False (HostClaimLost)`, and the BMC is not contacted. | `physicalhost_lost_claim.go:holdHostWithLostClaim` |
| `Available` | `InUse` | A Beskar7Machine writes `Spec.ConsumerRef`. | `beskar7machine_host.go:findAndClaimOrGetAssociatedHost` |
| `InUse` | `Inspecting` | Beskar7Machine writes `inspection-request: inspect` annotation. It is applied only to a host that is `InUse`; on a host in any other state it is removed and nothing changes, so a duplicate never takes an `Inspecting` or `Deploying` host back to the start of its run. A host that went to `Error` about its BMC just after the machine booted it drops the request, and the machine sends it again once the host is back `InUse`; an inspection report that arrived meanwhile is kept (`InspectionPhase` stays `Complete`). | `beskar7machine_inspection.go:triggerInspection`, `physicalhost_callbacks.go:applyInspectionRequest` |
| `Inspecting` | `Deploying` | PhysicalHost controller consumes the inspection-result ConfigMap, validates the report, and advances the phase. Beskar7Machine then drives the state forward via `inspection-request: inspect-complete`. | `physicalhost_callbacks.go:applyInspectionResultAnnotation`, `beskar7machine_inspection.go:validateInspectionReport` |
| `Inspecting` | `Error` | Inspection timeout (`--inspection-timeout`, default 10 min) — Beskar7Machine writes `inspection-request: timeout`, and the host records `Inspection timed out`. The run has failed: the host keeps this `Error` until it is released. | `beskar7machine_inspection.go:handleInspectingHost`, `physicalhost_callbacks.go:applyInspectionRequest` |
| `Deploying` | `Ready` | Inspector POSTs `POST /api/v1/provisioned/{ns}/{host}` (§4.4 of `docs/inspector-contract.md`). The provisioned handler patches `ProvisionedRequestAnnotation`; the PhysicalHost reconciler transitions to `Ready`, and clears the annotation on a later pass, once status shows `Ready` — the reconciler's patch writes metadata before status, so clearing it in the same pass would lose the report to a status write that fails. It applies the report before it tries the BMC, so a deployment that finishes during an outage provisions the machine rather than timing it out. A `/provision-failed` report waiting on the same host is applied instead, the conservative choice when both are present (one inspector run never sends both). | `controllers/report_handlers.go`, `physicalhost_callbacks.go:applyProvisionedRequestAnnotation` |
| `Inspecting` (claimed) | unchanged, then `Deploying` and `Ready` | `/provisioned` arrives before the host is `Deploying`. `/bootstrap` is served only to a `Deploying` host (§4.3), so this takes a manager or callback-only instance from before that check, which let the inspector deploy before the machine had validated the inspection report. The host keeps the annotation, and applies it in the pass after `inspect-complete` has moved it to `Deploying`. It clears the annotation without a transition if the host goes anywhere else — the machine rejects the hardware (`HardwareRequirementsNotMet`), the host is released — or if the report came before the run's inspection report. | `physicalhost_callbacks.go:applyProvisionedRequestAnnotation` |
| `Deploying` | `Error` | Inspector POSTs `POST /api/v1/provision-failed/{ns}/{host}` (§4.5 of `docs/inspector-contract.md`). The provision-failed handler patches `ProvisionFailedRequestAnnotation`; the PhysicalHost reconciler transitions to `Error` with the inspector's sanitized reason in `Status.ErrorMessage` and clears the annotation. It does so before it tries the BMC, so the report lands during an outage or a BMC failure that needs a fix, and the machine fails with `DeploymentFailed` rather than a BMC reason. The run has failed: the host keeps this `Error` until it is released. | `controllers/report_handlers.go`, `physicalhost_callbacks.go:applyProvisionFailedRequestAnnotation` |
| `Inspecting` (claimed) | unchanged, then `Error` | `/provision-failed` arrives before the host is `Deploying`. An inspector that found no target disk reports that right after its inspection report, before it polls `/bootstrap`. An older instance, as in the `/provisioned` row above, also lets a deploy step fail this early. The host keeps the annotation and applies it once `inspect-complete` has moved it to `Deploying`. It clears the annotation without a transition if the host goes anywhere else — the machine rejects the hardware (`HardwareRequirementsNotMet`), the host is released — or if the report came before the run's inspection report. | `physicalhost_callbacks.go:applyProvisionFailedRequestAnnotation` |
| `Error` about the BMC, during deployment (claimed) | `Error` of the failed run | `/provision-failed` arrives for a host that v0.8.0 or earlier put in `Error` over `Deploying` for a BMC failure that needs a fix (credentials, certificate, TLS config, no `ComputerSystem`); the current controller keeps such a host `Deploying` (rows below), so only a host upgraded in that state reaches this row. The inspector does not need the BMC, so the report still applies; the host takes the inspector's reason and keeps it until it is released. | `physicalhost_state.go:deployInterruptedByBMCError` |
| `Error` about the BMC, during deployment (claimed) | `Ready` | `/provisioned` arrives for the same upgraded host. The inspector finished deploying without the BMC, so the report applies like one on a `Deploying` host: the host goes to `Ready`, drops the BMC's `Status.ErrorMessage` (`RedfishConnectionReady` keeps reporting the BMC), and stays `Ready` once the BMC answers instead of going back to `InUse`, where its machine would boot the inspector again. A `/provision-failed` report waiting with it wins. | `physicalhost_callbacks.go:applyProvisionedRequestAnnotation` |
| `Deploying` | unchanged, then `Ready` | `/provisioned` from an inspector whose report declares contract `v5.2` or later, which powers the host off instead of rebooting (§4.4 of `docs/inspector-contract.md`). The PhysicalHost reconciler sets `InstalledOSBooted=False` (`WaitingForPowerOff`), cuts the bearer token to 5 minutes and ends the pass, so only a pass that read the host live reaches the BMC. Once the BMC answers, it waits for the host to be off and forces it off 5 minutes after the report, then waits while the host carries a pre-boot hook (`WaitingForBootHook`), clears the boot override (if the BMC refuses, it records a `BootOverrideNotCleared` warning event and goes on), saves `BootingInstalledOS`, powers the host on, and on the next pass moves it to `Ready` with `InstalledOSBooted=True`. A later `/provision-failed` or a repeated `/provisioned` changes nothing, and a BMC fault leaves the host `Deploying`. Release removes the condition. | `physicalhost_callbacks.go:applyProvisionedRequestAnnotation`, `physicalhost_first_boot.go` |
| `Deploying` | unchanged | Deployment timeout (`--deployment-timeout`, default 20 min, measured from `Status.DeployingTimestamp`). Only the Beskar7Machine fails (`DeploymentTimedOut`); the timeout does not signal the host. It stops once the host has `InstalledOSBooted`. | `beskar7machine_provisioning.go:handleDeployingHost` |
| any | `Error` | Credentials missing, credentials the Secret does not authorise for the address (`CredentialsNotAuthorized`), TLS-config conflict, Redfish connection or query failed, or an unreachable BMC — on a host that is unclaimed or `InUse`. A claimed host that is `Inspecting`, `Deploying` or `Ready`, or in the `Error` of a failed run, keeps its state (rows below). | `physicalhost_controller.go:reconcileNormal`, `bmc_access.go:resolveBMCAccess` |
| `Inspecting` / `Deploying` / `Ready` (claimed) | unchanged | BMC unreachable, or another Redfish/BMC-level fault that needs a fix — missing or refused credentials, credentials the Secret does not authorise for the address, a certificate the client rejects, a malformed address, a BMC with no `ComputerSystem`, the `insecureSkipVerify`/CA-bundle conflict. The host keeps its state — the inspector and the installed OS do not need the BMC — and `RedfishConnectionReady=False` reports the fault (`BMCUnreachable`, `CredentialsNotAuthorized`, `MissingCredentials`, `InsecureCABundleConflict`, `CABundleFetchFailed`, `RedfishConnectionFailed`, or `RedfishQueryFailed`) until it clears. Provisioning goes on meanwhile: the host still acts on the annotations in the table below, so it moves through its run as it would with the BMC answering. | `physicalhost_state.go:retryTransientRedfishFailure`, `physicalhost_state.go:setConnectionError`, `physicalhost_callbacks.go:applyRunAnnotations` |
| `Ready` (claimed) | unchanged | An `inspection-request` annotation is consumed without effect. The `Beskar7Machine` can send `inspect-complete` a second time after reading a copy of the host from before its first request was applied, and a host that kept a `/provisioned` report while `Inspecting` is `Ready` one pass after it is `Deploying`. | `physicalhost_callbacks.go:applyInspectionRequest` |
| `Error` from a failed run (claimed) | unchanged | Any BMC failure, and the BMC's recovery. `RedfishConnectionReady` reports the BMC; `Status.ErrorMessage` keeps the run's reason. An `inspection-request` annotation is consumed without effect — the `Beskar7Machine` can send `inspect-complete` a second time after reading a copy of the host from before its first request was applied. | `physicalhost_state.go:provisioningRunFailed`, `physicalhost_callbacks.go:applyInspectionRequest` |
| `Error` | `Available`, or `InUse` if claimed | The underlying error clears (BMC reachable again, secret fixed or annotated, TLS config fixed). Not the `Error` of a failed run, which a claimed host keeps until it is released. | `physicalhost_controller.go:reconcileNormal` |
| `InUse` / `Inspecting` / `Deploying` / `Ready` / `Error` | `Available` | Beskar7Machine deletion clears `Spec.ConsumerRef`. | `beskar7machine_host.go:reconcileDelete` |
| `InUse` / `Inspecting` / `Deploying` / `Ready` / `Error` | `Cleaning` | The same release, on a host with `spec.cleaning.mode: Metadata`. Before the BMC is tried, so an outage cannot skip the wipe. Every entry into `Cleaning` drops `status.inspectionReport` and `status.inspection.runID`, so a host with onboarding policy `OnRegistration` is onboarded again once it is `Available`. | `physicalhost_cleaning.go:startCleaningOnRelease` |
| `Cleaning` | `Available` | The inspector's `/cleaned` report, bound to this run's credentials (`HostCleaned=True`). | `physicalhost_cleaning.go:finishCleaning` |
| `Cleaning` | `Error` (held) | The inspector's `/clean-failed` report, or no report within `--cleaning-timeout`, or a BMC that kept refusing the boot for `--cleaning-timeout` since the run started, or since its first refused boot after an outage (`InspectorBooted=False`, `BootTimedOut`). The host stays in `Error` and is never made `Available` by itself. | `physicalhost_cleaning.go:failCleaning`, `retryCleaningBoot` |
| `Error` held after a failed cleaning run | `Cleaning` | A new non-empty `spec.cleaning.request`. A change in any other state is only recorded in `status.cleaning.observedRequest`. | `physicalhost_callbacks.go:applyCleaningRequest` |
| `Cleaning` / `Error` held after a failed cleaning run | `Available` | `spec.cleaning.mode: Disabled` (`HostCleaned=False`, `CleaningSkipped`). | `physicalhost_cleaning.go:skipCleaning` |
| `Available` | `Onboarding` | A new non-empty `spec.inspection.request` on an unclaimed host whose BMC answered, or `spec.inspection.policy: OnRegistration` with an empty `status.inspection.runID`. Only while fewer runs than `--max-concurrent-host-inspections` are in progress (a run held by a BMC outage or a pause does not count), and only while the host has no pre-boot hook (it then waits with `Waiting for pre-boot hooks`); otherwise the host stays `Available`, the request is not used up, and it is looked at again every 30s. Written with an optimistic lock after a read from the API server confirms the host is still `Available` and unclaimed; the claim patch takes the same lock, so only one of the two lands. A request on a host in any other state is only recorded in `status.inspection.observedRequest`. | `physicalhost_onboarding_cap.go:startOnboarding`, `physicalhost_onboarding.go:enterOnboarding`, `physicalhost_onboarding.go:ignoreInspectionRequest` |
| `Onboarding` | `Available` | The run's report applied (`HardwareInventoried=True`), then the boot override cleared and the host forced off. Also, without a report: `--onboarding-timeout` (`OnboardingTimedOut`), from `startedAt` once booted, or from the run's start, or the first refused boot after a BMC outage, while the BMC keeps refusing the boot with a passing fault (`InspectorBooted=False`, `BootTimedOut`), a BMC that refuses the PXE boot or the power-on (`OnboardingFailed`), or `spec.inspection` removed. The run's token and nonce are removed from its Secret in every case, and a report signed with them is no longer applied. | `physicalhost_onboarding.go:finishOnboarding`, `timeoutOnboarding`, `retryOnboardingBoot`, `failOnboarding`, `cancelOnboarding` |
| `Onboarding` | `InUse` | A claim landed during the run (only by hand, given the lock above). The run ends `Failed` with no power action, and the claim takes the host. | `physicalhost_onboarding.go:abandonOnboardingOnClaim` |
| `Onboarding` | unchanged | BMC unreachable, or another BMC fault, including a passing fault (connection error, timeout, HTTP 502/503/504) on the run's PXE boot or power-on, which is retried every 15s. The run keeps its phase, and the first report that arrives meanwhile is applied (any later one is refused); the host goes back to `Available` only once the BMC has forced it off. | `physicalhost_cleaning.go:hostStateHeld` |
| `Cleaning` / `Error` held after a failed cleaning run | unchanged | BMC unreachable, or another BMC fault. A booted run keeps `status.cleaning.startedAt`, and a held host keeps the failure in `Status.ErrorMessage` and `HostCleaned`, also after the BMC recovers. `RedfishConnectionReady` reports the BMC. | `physicalhost_cleaning.go:hostStateHeld` |

## Atomic claim

Two Beskar7Machines can race to claim the same `Available` host. The race is resolved server-side:

1. The reconciler lists `PhysicalHost` filtered by the `status.state` field index for `Available`.
2. It selects the first host with `ConsumerRef == nil`.
3. It patches the host with `MergeFromWithOptions(base, MergeFromWithOptimisticLock{})`. The optimistic-locking option means the patch carries the host's current `resourceVersion`, so a concurrent claim from another reconciler fails fast with `409 Conflict`.
4. The losing reconciler gets the conflict, requeues, re-lists, and either picks a different host or returns empty.

This means exactly one Beskar7Machine succeeds per host. There is no separate state for "claim in flight" — the claim is the patch.

## Bootstrap and inspection signaling

The `Beskar7Machine` reconciler signals work to the host through annotations on `Spec` (never via `Status`); the `PhysicalHost` reconciler is the sole writer of the host's status. This pattern ensures every controller owns its own resource's status.

Annotations consumed by the `PhysicalHost` reconciler. None of them needs the BMC, so the reconciler acts on them in every pass: when the BMC answers, when it cannot be reached at the network level, and when it fails in a way that needs a fix (credentials, certificate, TLS config, no `ComputerSystem`). The inspector's two reports are applied first, before the BMC is tried:

| Annotation | Producer | Consumer action |
|---|---|---|
| `infrastructure.cluster.x-k8s.io/inspection-request` | `Beskar7Machine` controller | Only with its binding (below). Drive `Status.State` and `Status.InspectionPhase`. Values: `inspect`, `inspect-complete`, `timeout`. |
| `infrastructure.cluster.x-k8s.io/bootstrap-token`, `infrastructure.cluster.x-k8s.io/boot-nonce`, `infrastructure.cluster.x-k8s.io/bootstrap-url` | Nothing (retired: the first two now live only in the `<host>-bootstrap-token` Secret, and the URL is derived by the reconciler) | Removed on sight, never read. The callback credentials live only in the `<host>-bootstrap-token` Secret; the reconciler mirrors its hashes and expiries into `Status.Bootstrap.{TokenHash,IssuedAt,ExpiresAt,BootNonceHash,BootNonceExpiresAt}` for operators, and follows it through a Secret watch. `Status.Bootstrap.URL` is derived from `--bootstrap-url-base` and the host's namespace and name in the same write. The consume record is the `/boot` handler's. |
| `infrastructure.cluster.x-k8s.io/inspection-result-ref` | Inspection HTTP handler | Only with its binding (below). Read referenced ConfigMap, persist the `InspectionReport`, mark `HostInspected=True`, delete the ConfigMap. |
| `infrastructure.cluster.x-k8s.io/provisioned-request` | `ProvisionedHandler` (HTTP) | Only with its binding (below). Transition `Status.State` to `Ready`, from `Deploying` or from an `Error` a BMC failure wrote over it. Value: `"provisioned"`. Applied before the BMC is tried, and after `provision-failed-request`, which wins when both are present. On a claimed host still `Inspecting`, left in place until the host is `Deploying`. Cleared on the pass after the action, once status shows `Ready`, or without one when the host cannot be provisioned by it. From an inspector of contract `v5.2` or later the action is to keep the host `Deploying` with `InstalledOSBooted=False` until its first boot, and the annotation stays until then. |
| `infrastructure.cluster.x-k8s.io/provision-failed-request` | `ProvisionFailedHandler` (HTTP) | Only with its binding (below). Transition `Status.State` to `Error` and persist the value — the sanitized reason, prefixed `inspector reported deploy failure: ` — to `Status.ErrorMessage` (contract v4.1), from `Deploying` or from an `Error` a BMC failure wrote over it. Applied before the BMC is tried. On a claimed host still `Inspecting`, left in place until the host is `Deploying`. Clear after action, or without one when the host cannot be failed by it. |

### The inspector's and the machine's annotations carry a binding

Anyone allowed to patch `PhysicalHost` objects could write the three annotations the inspector's callbacks leave, and push a host to `Ready`, inject a hardware report or fail a run with no inspector involved; or the `inspection-request` the `Beskar7Machine` controller writes, and record an inspection timeout (which fails the machine at once) or send `inspect-complete` (which takes the host to `Deploying`, where it ends in `DeploymentTimedOut`) with no machine involved. Each of the four therefore travels with a sibling annotation named `<annotation>-binding` (`inspection-result-ref-binding`, `provisioned-request-binding`, `provision-failed-request-binding`, `inspection-request-binding`), written in the same patch. The binding is an HMAC-SHA256, keyed by the host's bearer token, over the annotation's key and value, the host, the machine and boot nonce of the claim the token was minted for, and, for `inspection-result-ref`, the SHA-256 of the `report.json` the ConfigMap holds. A callback handler can compute it because the bearer middleware has just authenticated the caller with that token. The `Beskar7Machine` controller mints the token, so it signs with the credentials in the Secret: an `inspect` with the ones it wrote in that same pass, an `inspect-complete` or `timeout` with the ones the Secret holds then. It writes no request it cannot sign.

The reconciler recomputes the binding from the `<host>-bootstrap-token` Secret, so forging one takes the Secret, the same bar as reading the host's bootstrap data. It reads the Secret from the API server, not from its cache, because the machine signs an `inspect` in the pass that mints or rotates the credentials, and a cache that had not seen the write yet would show the credentials before it. It acts on an annotation only if its binding matches. An annotation with no binding, a wrong binding, a binding that is for another value (a genuine `inspect` edited into a `timeout`), a binding from an earlier boot cycle or claim (the nonce or the machine's UID has changed), or an `inspection-result-ref` whose ConfigMap was rewritten after the handler bound it is removed, by key, and does nothing else: no state transition, no status write, and its ConfigMap is not deleted. The reconciler logs the host and the annotation key at `Info`, and never the token, the binding or the value. Token expiry is not checked then: the writer held a valid token when it wrote the annotation, and the token is cut to 5 minutes at `Ready` while a `/provisioned` report may still be waiting. If the Secret cannot be read at that moment, the annotation waits for the next pass.

The inspector sends exactly what it always did. The controller and any callback-only instance have to run the same version, since an annotation written by an older release has no binding. A request the older controller had written and the reconciler had not applied yet is removed, and the `Beskar7Machine` controller writes it again, signed, in its next pass: `inspect` while the host is `InUse`, `inspect-complete` while the host is `Inspecting` with its report in. A `timeout` is not written again, since the machine has failed for it already and stays `Failed`; its host keeps its state until it is released. Upgrade with no host `Inspecting` or `Deploying` all the same ([Upgrading](upgrading.md)).

`Status.Bootstrap.URL` takes no annotation at all: the reconciler computes it, so there is nothing to bind. The `bootstrap-url` annotation older releases used is removed on sight and never read. A hand-set `inspect-complete` is ignored; a signed one takes a host to `Deploying`, and no further: `Ready` takes a bound `provisioned-request`.

## Recovery

### Never reaches `Available`

The reconciler cannot complete the first BMC handshake: the host's `state` stays `""` or goes to `Error`.

```bash
kubectl describe physicalhost <name>
```

Look at the `RedfishConnectionReady` condition reason — it is one of `BMCUnreachable`, `CredentialsNotAuthorized`, `MissingCredentials`, `InsecureCABundleConflict`, `CABundleFetchFailed`, `RedfishConnectionFailed`, or `RedfishQueryFailed`. Fix the credentials Secret, its annotations or the BMC address; the next reconcile transitions to `Available`.

Three retry cadences sit behind that. A host whose BMC is simply unreachable — reason `BMCUnreachable`, message `BMC unreachable (connection refused)` or similar, covering a refused or reset connection, no route, a DNS failure, a timeout, or a 502/503/504 from a BMC that is still booting — is retried every 15 seconds, flat, and enrols on the first attempt after the BMC answers. Nothing has to be fixed for that to clear, and a `Beskar7Machine` holding the host waits for it instead of failing (see [Beskar7Machine → A BMC outage is not a terminal failure](beskar7machine.md#a-bmc-outage-is-not-a-terminal-failure)). A host refused with `CredentialsNotAuthorized` (its credentials Secret does not [authorise the address](physicalhost.md#binding-the-credentials-to-their-bmc), so nothing was sent) or `InsecureCABundleConflict` is re-checked every 5 minutes, since only an edit clears it; a `Beskar7Machine` holding a host refused with `CredentialsNotAuthorized` waits for that edit instead of failing. Every other Redfish failure needs a change to the spec, the Secret or the BMC itself, so it backs off exponentially (5s, 10s, 20s, … capped at 30 minutes) and a host that has been failing for a while can take a few minutes to notice the fix. Editing the `PhysicalHost` or its credentials Secret, annotations included, wakes the controller immediately.

### Stuck in `Inspecting`

The host booted but the inspection image never POSTed a report. Check:

```bash
kubectl get physicalhost <name> -o jsonpath='{.status.inspectionPhase}'
kubectl get physicalhost <name> -o jsonpath='{.status.inspectionTimestamp}'
```

If `inspectionTimestamp` is more than 10 minutes ago, the Beskar7Machine controller will mark `InspectionTimedOut` (terminal) and write `inspection-request: timeout`, which moves the host to `Error` for as long as it stays claimed. To recover, fix the underlying iPXE / inspection-image / network issue, then delete-and-recreate the `Beskar7Machine` (which deletes the BMC token Secret, clears `ConsumerRef`, and lets the host return to `Available`).

### Stuck in `Deploying`

The host entered `Deploying` (inspection passed and the inspector is writing the OS image) but the provisioned callback never arrived. Check `Status.DeployingTimestamp`:

```bash
kubectl get physicalhost <name> -o jsonpath='{.status.deployingTimestamp}'
```

If the timestamp is older than the `--deployment-timeout` (default 20 min), the Beskar7Machine controller marks the `Beskar7Machine` terminally failed: `status.phase=Failed` and `InfrastructureReady=False` with reason `DeploymentTimedOut`. The timeout does not signal the host. An inspector that can still report a failure calls `/provision-failed` instead, which moves the host to `Error` at once, whether or not its BMC is reachable (see [Stuck in `Error`](#stuck-in-error)). Its `/provisioned` report does not need the BMC either, so a BMC outage alone does not time out a deployment the inspector reported finished. Common causes of a timeout:

- The OS image download is slow or stalled — check network reachability from the host to `Beskar7Machine.Spec.TargetImageURL`.
- The inspector's TLS verification failed for the provisioned-callback endpoint — check that `beskar7.api` is externally reachable and that the certificate uses a two-tier PKI (CA cert distinct from the server cert; see the TLS note in `docs/inspector-contract.md` §8).
- The inspector aborted after the disk write (e.g. digest mismatch, `COS_OEM` mount failure) — check the host's serial console or BMC event log.

A host with `InstalledOSBooted=False` has already deployed and waits for its first boot, with no timeout. The reason says what it waits for: `WaitingForPowerOff` (the inspector has not powered it off; it is forced off 5 minutes after the report, once the BMC answers), `WaitingForBootHook` (remove the pre-boot hooks the message names), `ClearingBootOverride` (the host is off, but clearing the boot override failed without the BMC refusing it, for example because it did not answer or rejected the credentials; it is retried) or `BootingInstalledOS` (the power-on was sent; the next pass that reaches the BMC moves it to `Ready`). Check `RedfishConnectionReady` if it does not move on.

To recover, delete and recreate the `Beskar7Machine`. This clears `ConsumerRef`, releases the host to `Available`, and starts a fresh provision cycle with new nonce and token.

### Stuck in `Onboarding`

A run ends by itself within `--onboarding-timeout` of `status.inspection.startedAt`, or, if the boot never goes through, of the `lastTransitionTime` of `InspectorBooted=False` (`BootPending`), but only once the BMC answers, since the host is forced off before it is `Available`. A BMC outage removes that condition, so the first boot the BMC refuses once it is back starts the timeout again. Check `RedfishConnectionReady` and `status.inspection.message`. A paused host waits until it is unpaused. Removing `spec.inspection` ends the run in the next pass where the BMC answers.

### Stuck in `Error`

`Status.ErrorMessage` is the source of truth. Common cases:

- `redfishConnection.insecureSkipVerify=true is mutually exclusive with caBundleSecretRef`: edit the spec — pick one. The reconciler resumes once the spec is valid.
- `failed to retrieve credentials: …`: the named Secret does not exist, cannot be read, or is missing `username`/`password`. Create or fix it.
- `BMC credentials not sent: …`: the credentials Secret does not authorise this host's address (`RedfishConnectionReady=False (CredentialsNotAuthorized)`), so nothing was sent to the BMC. The message names what is missing. Check that the address really is this host's BMC, then add it to the Secret's `beskar7.infrastructure.cluster.x-k8s.io/bmc-addresses` annotation (and set `bmc-insecure-transport: "true"` for an `http://` address or `insecureSkipVerify: true`). A `Beskar7Machine` holding the host reports `InfrastructureReady=False (WaitingForBMC)` meanwhile and carries on once the Secret is annotated. See [Troubleshooting → 17](troubleshooting.md#17-physicalhost-reports-credentialsnotauthorized).
- `BMC unreachable (…); retrying every 15s`: nothing to fix on the object. The host retries and leaves `Error` on the first attempt that connects; check the network path from the controller to the BMC if it does not. A `Beskar7Machine` holding the host reports `InfrastructureReady=False (WaitingForBMC)` meanwhile and carries on afterwards — it is not failed and does not need replacing.
- `inspector reported deploy failure: …`: the inspector's `/provision-failed` report, with its reason after the colon (`no details provided` when it sent none). The run failed, and the `Beskar7Machine` is failed with `DeploymentFailed`, quoting the message. The host keeps this `Error` while it is claimed — a later BMC failure or recovery changes only `RedfishConnectionReady` — and returns to `Available` once the `Beskar7Machine` is deleted and releases it.
- `Inspection timed out`: see above. Kept the same way until the host is released.

### Force release

If the BMC is permanently unreachable and you need to delete the consuming Beskar7Machine without waiting for the Redfish power-off / boot-clear, set the force-release annotation on the Beskar7Machine before deleting it:

```bash
kubectl annotate beskar7machine <name> \
  infrastructure.cluster.x-k8s.io/force-release=true
kubectl delete beskar7machine <name>
```

The Beskar7Machine controller skips the Redfish cleanup (and stops waiting for a host whose graceful shutdown it was confirming, [Beskar7Machine → Deletion](beskar7machine.md#deletion)), clears `ConsumerRef`, and removes the finalizer. The host returns to `Available`.

### Last-resort finalizer removal

If a finalizer is genuinely stuck (and only after exhausting the recovery paths above), you can remove it manually. This is destructive — it leaves Redfish state untouched.

```bash
kubectl patch physicalhost <name> --type=merge -p '{"metadata":{"finalizers":[]}}'
```

## Observability

### Conditions

`kubectl describe physicalhost <name>` shows the conditions list — native `metav1.Condition`, no `severity` field, every condition (including `True`) carries a `reason`. Key types:

- `RedfishConnectionReady` — BMC connectivity. True reason `RedfishConnected`; `False (BMCUnreachable)` while the BMC cannot be reached, the one `False` reason that clears by itself.
- `HostAvailable` — no consumer holds the host. True reason `HostAvailable`; `False (HostClaimed)` while `spec.consumerRef` is set; `False (HostClaimLost)` while it is not set, but a provisioned `Beskar7Machine` still names the host in its `providerID`.
- `HostInspected` — inspection report has been persisted. True reason `HostInspected`; `False (HostReleased)` when a host returns to `Available` after a run.

Full reason lists: [PhysicalHost → Conditions](physicalhost.md#conditions).

### Events

```bash
kubectl get events --field-selector involvedObject.kind=PhysicalHost
```

The controller emits two events outside cleaning: `AdoptedProvisionedClaim` (Normal) when a host whose machine already holds it by `providerID` rebuilds its `Ready` state, as after `clusterctl move`, and `DeletingClaimedHost` (Warning) when a host is deleted while still claimed.

A cleaning run emits five more: `CleaningStarted`, `CleaningBooted` and `CleaningFinished` (Normal), and `CleaningFailed` and `CleaningSkipped` (Warning). Other transitions show in the conditions.

### Metrics

See [Metrics](metrics.md) for the Prometheus surface. The relevant metric for state observation is `beskar7_controller_physicalhost_states_total{state=...}`.

## See also

- [PhysicalHost](physicalhost.md)
- [Beskar7Machine](beskar7machine.md)
- [Architecture](architecture.md)
- [Troubleshooting](troubleshooting.md)
