# Monitoring and Metrics

> **Audience:** Operators
>
> This page describes `main`, which can be ahead of the latest release. Items marked *from v0.18.0* are
> not in v0.17.x. For the release you run, read the docs at its tag, for example
> [v0.17.0](https://github.com/beskar7/beskar7/blob/v0.17.0/docs/metrics.md).

Beskar7 exposes Prometheus metrics for its controllers. The callback server (`:8082`) and onboarding runs have no metrics of their own; use the controller log and the `PhysicalHost` conditions and events for them. This page lists what's actually registered (source of truth: `internal/metrics/metrics.go` and `internal/metrics/state_collector.go`), how to scrape them, and which ones are useful for alerting.

## Overview

The manager serves `/metrics` on `:8443` (HTTPS, authenticated via TokenReview/SubjectAccessReview delegated to the kube-apiserver — see [Security Configuration](security/configuration.md)). Scrapers must authenticate as a SA bound to the `capb7-metrics-reader` ClusterRole. For local development, set the manager flag `--secure-metrics=false`.

The metrics provide insights into:

- Controller reconciliation performance
- PhysicalHost provisioning success/failure rates
- Infrastructure resource states and availability
- Error rates and types
- Failure domain discovery
- Target image digest resolution (checksum file fetches)

## Metric Categories

### How the State Gauges Are Computed

`physicalhost_states_total`, `physicalhost_availability`, `beskar7machine_states_total`, `beskar7cluster_states_total` and `beskar7cluster_failure_domains_total` (all with the `beskar7_controller_` prefix) are computed from the manager's cache at each scrape:

- Only the leader exports them. A standby replica and a callback-only manager (`--controllers=none`) have no such series, so a sum over all pods counts each object once.
- A namespace has series while it holds at least one object of the kind. Every state is then exported, at 0 when no object is in it. When the last object is deleted, the series end instead of staying at 0; use `absent()` to alert on that.

### Build Information

#### `beskar7_controller_build_info`
**Type:** Gauge  
**Labels:** `version`, `commit`  
**Description:** *From v0.18.0.* The version and commit the running manager was built from. The value is always 1. Every replica exports it, standby and callback-only ones included.

- A released image has its tag as `version`, for example `v0.17.0`.
- An image built with `make docker-build` has the `git describe` output, for example `v0.17.0-8-ge2abc43`. `commit` ends in `-dirty` when tracked files were changed.
- A binary built with `make build` has the version and commit the Go toolchain records from the checkout.
- An image built with `docker build` alone has `unknown` for both, because `.git` is not in the image build. Pass `--build-arg VERSION=...` and `--build-arg COMMIT=...`.

Show how many managers run each build; more than one row outside a rollout means the replicas differ:

```promql
count by (version, commit) (beskar7_controller_build_info)
```

### Controller Performance Metrics

These metrics track the overall performance and health of the Beskar7 controllers.

#### `beskar7_controller_reconciliation_total`
**Type:** Counter  
**Labels:** `controller`, `outcome`, `namespace`  
**Description:** Total number of reconciliation attempts by controller and outcome. Only the Beskar7Cluster reconciler records this metric, so `controller` is always `beskar7cluster`. For the PhysicalHost and Beskar7Machine controllers, use the controller-runtime metrics (`controller_runtime_reconcile_total`, `controller_runtime_reconcile_time_seconds`).

**Outcomes:**
- `success` - Reconciliation completed successfully
- `error` - Reconciliation failed with an error
- `not_found` - Resource was not found (likely deleted)

#### `beskar7_controller_reconciliation_duration_seconds`
**Type:** Histogram  
**Labels:** `controller`, `outcome`, `namespace`  
**Description:** Time taken to complete reconciliation operations. Recorded by the Beskar7Cluster reconciler only, like the counter above.

#### `beskar7_controller_errors_total`
**Type:** Counter  
**Labels:** `controller`, `error_type`, `namespace`  
**Description:** Total number of errors encountered by controller type.

**Error Types** (the PhysicalHost controller emits `validation`, `connection` and `transient`, the Beskar7Machine controller `transient`, the Beskar7Cluster controller `unknown`):
- `transient` - Temporary errors that may resolve automatically
- `validation` - Input validation errors
- `connection` - Network/connectivity errors
- `unknown` - Unclassified errors

### PhysicalHost Metrics

These metrics track the state and health of physical hosts managed by Beskar7.

#### `beskar7_controller_physicalhost_states_total`
**Type:** Gauge  
**Labels:** `state`, `namespace`  
**Description:** Number of PhysicalHosts in each state.

**States** (match the `Status.State` strings — see the `State*` constants in `api/v1beta2/physicalhost_types.go`):
- `Available`
- `InUse`
- `Inspecting`
- `Deploying`
- `Ready`
- `Cleaning`
- `Onboarding`
- `Error`
- `Enrolling` and `Unknown` — always 0: the API defines these states, but the controller never sets them
- `""` (empty) — a host the controller has not given a state yet

#### `beskar7_controller_physicalhost_power_operations_total`
**Type:** Counter  
**Labels:** `operation`, `outcome`, `namespace`  
**Description:** Total number of power operations performed on PhysicalHosts.

**Operations:**
- `power_on` - Power on operation
- `power_off` - Power off operation
- `power_reset` - Restart of a host that was already powered on, so the PXE boot override takes effect (cleaning and onboarding runs)

`outcome` is `success` or `failed`.

#### `beskar7_controller_physicalhost_redfish_connections_total`
**Type:** Counter  
**Labels:** `outcome`, `namespace`, `error_type`  
**Description:** Total number of Redfish connection attempts by the PhysicalHost controller. `outcome` is `success` or `failed`. `error_type` is empty on `success`; on `failed` it is one of the failures listed under the next metric (*from v0.18.0*; always `connection` before).

A BMC usually answers the first request without credentials, so a wrong password counts as a successful connection here. Look for `outcome="auth"` in the next metric instead.

#### `beskar7_controller_redfish_request_duration_seconds`
**Type:** Histogram  
**Labels:** `operation`, `outcome`  
**Description:** *From v0.18.0.* Time taken by one operation against a BMC, from either controller (buckets from 50 ms to 1 min). One operation can be several HTTP requests, each capped at 30 seconds. There is no `namespace` or host label; `outcome` is `success` or the kind of failure. A host that never got as far as a request, for example because its credentials Secret is missing, is not counted.

**Operations:** `connect`, `get_system_info`, `get_power_state`, `set_power_state`, `force_power_off`, `reset`, `set_boot_source_pxe`, `clear_boot_source_override`.

**Failures:**
- `auth` - The BMC refused the credentials, or the account may not do this (HTTP 401 or 403)
- `tls` - The BMC's certificate is not accepted, or it does not speak a TLS version the manager does
- `timeout` - The BMC did not answer in time
- `unreachable` - The connection was refused, reset or had no route, the name did not resolve, or the BMC answered 502, 503 or 504
- `canceled` - The manager was stopping
- `other` - Anything else: another HTTP error, an answer without a system or, for the connections counter only, an address that is not valid

To find the host behind a failure, look at the `RedfishConnectionReady` condition: `kubectl get physicalhosts -A` shows the hosts that are not ready, and `kubectl describe` shows the condition.

#### `beskar7_controller_physicalhost_availability`
**Type:** Gauge  
**Labels:** `namespace`  
**Description:** Availability ratio of PhysicalHosts: hosts in the `Available` state divided by all PhysicalHosts in the namespace. A namespace without hosts has no series.

#### `beskar7_controller_physicalhost_cleaning_total`
**Type:** Counter  
**Labels:** `outcome`, `namespace`  
**Description:** Finished disk cleaning runs of released PhysicalHosts (`spec.cleaning.mode: Metadata`). `outcome` is `cleaned`, `failed` (the inspector's `/clean-failed`), `timed_out` or `skipped` (`cleaning.mode` set to `Disabled` during the run).

#### `beskar7_controller_physicalhost_cleaning_duration_seconds`
**Type:** Histogram  
**Labels:** `outcome`, `namespace`  
**Description:** Time from the cleaning boot to the run's outcome (buckets from 30 s to 30 min). Zero for a run skipped before it booted.

### Beskar7Machine Metrics

These metrics track machine provisioning and lifecycle management.

#### `beskar7_controller_beskar7machine_states_total`
**Type:** Gauge  
**Labels:** `phase`, `namespace`  
**Description:** Number of Beskar7Machines in each phase.

**Phases** (match the `Status.Phase` strings — see the `Phase*` constants in `api/v1beta2/beskar7machine_types.go`):
- `Pending`
- `Inspecting`
- `Provisioning`
- `Provisioned`
- `Failed`
- `""` (empty) — a machine the controller has not given a phase yet

#### `beskar7_controller_beskar7machine_provisioning_duration_seconds`
**Type:** Histogram  
**Labels:** `outcome`, `namespace`  
**Description:** Time taken to provision a Beskar7Machine from creation to ready. `outcome` is `success` (the machine's first transition to Ready) or `failed` (it failed terminally before it was ever Ready). A machine that was provisioned before is not counted again, for example after `clusterctl move` or when it fails later. The time counts from the machine's creation, so it includes waiting for a free host or a [pre-boot hook](physicalhost.md#holding-a-boot).

**Buckets:** 30s, 60s, 2m, 5m, 10m, 20m, 30m, 1h, and *from v0.18.0* 1.5h, 2h, 3h, 4h

#### `beskar7_controller_beskar7machine_provisioning_stage_duration_seconds`
**Type:** Histogram  
**Labels:** `stage`, `outcome`, `namespace`  
**Description:** *From v0.18.0.* The same time split into consecutive stages. A run's stages are recorded together when it ends, so a machine that is still waiting is not in this metric yet.

| `stage` | From | To | Includes |
|---|---|---|---|
| `pending` | The machine's creation | The start of the inspection | Waiting for bootstrap data, the image digest, a free host, network data, the BMC or a pre-boot hook |
| `inspection` | The start of the inspection | The inspection report is accepted | The host's boot into the inspector |
| `deployment` | The inspection report is accepted | The machine is Ready | Writing the image, and the first boot of the installed OS where Beskar7 starts it, with its pre-boot hook |

A failed run records the stages it completed with `outcome="success"` and the one it failed in with `outcome="failed"`. It records nothing for stages it never reached. A machine that was provisioned before is not counted again, for example after `clusterctl move`.

**Buckets:** the same as `beskar7machine_provisioning_duration_seconds`.

#### `beskar7_controller_beskar7machine_terminal_failures_total`
**Type:** Counter  
**Labels:** `reason`, `namespace`  
**Description:** *From v0.18.0.* Beskar7Machines that failed terminally, counted once each. `reason` is the reason on the machine's `InfrastructureReady` condition. A machine that was Ready and failed later is counted too.

| `reason` | Meaning |
|---|---|
| `InvalidHostSelector` | `spec.hostSelector` can never match |
| `InvalidMachineHostname` | The Machine's name cannot be the hostname the Generic layout needs |
| `BootstrapDataUnavailable` | The bootstrap data Secret does not exist |
| `BootstrapFormatUnsupported` | The Generic layout does not support the bootstrap data's format |
| `HardwareRequirementsNotMet` | The inspected host does not meet `spec.hardwareRequirements` |
| `InspectorContractUnsupported` | The inspector is too old for the Generic layout |
| `InspectionFailed` | The host reported a failed inspection |
| `InspectionTimedOut` | No inspection report came in time |
| `DeploymentFailed` | The inspector reported that it could not deploy the image |
| `DeploymentTimedOut` | The deployment did not finish in time |
| `PhysicalHostError` | The host is in `Error` for another reason |

### Beskar7Cluster Metrics

These metrics track cluster-level operations and failure domain discovery.

#### `beskar7_controller_beskar7cluster_states_total`
**Type:** Gauge  
**Labels:** `ready`, `namespace`  
**Description:** Number of Beskar7Clusters in each readiness state.

#### `beskar7_controller_beskar7cluster_failure_domains_total`
**Type:** Gauge  
**Labels:** `cluster`, `namespace`  
**Description:** Number of failure domains in the cluster's `status.failureDomains`, 0 when it has none. The series ends when the cluster is deleted.

#### `beskar7_controller_beskar7cluster_failure_domain_discovery_total`
**Type:** Counter  
**Labels:** `outcome`, `namespace`  
**Description:** Total number of failure domain discovery operations.

#### `beskar7_host_claim_attempts_total`
**Type:** Counter  
**Labels:** `namespace`, `outcome`, `conflict_reason`  
**Description:** Host claim attempts. `outcome` is `success`, `conflict` (a lost optimistic-locking race), `no_hosts` (no host matched, including a failure-domain mismatch) or `error`. `conflict_reason` is `optimistic_lock` for a `conflict` and `none` for every other outcome, so a cluster starved of hosts (`no_hosts`) looks different from one where two machines raced for the same host (`conflict`).

#### `beskar7_host_claim_duration_seconds`
**Type:** Histogram (default buckets)  
**Labels:** `namespace`, `outcome`  
**Description:** How long a host claim took, from the start of `findAndClaimOrGetAssociatedHost` to the claim patch landing or failing.

### Target Image Digest Metrics

These track the resolution of `spec.targetImageDigestURL`: the controller fetches the checksum file over HTTPS, once, before it claims a host, and pins the digest in `status.targetImageDigest` (see [Beskar7Machine → Naming the digest by URL](beskar7machine.md#naming-the-digest-by-url-targetimagedigesturl)). A file that does not resolve holds the machine at `WaitingForTargetImageDigest` and is retried after 30 seconds, then 1, 2, 4 and every 5 minutes, so a persistent failure adds one count per retry.

Both metrics count **attempts**, one per fetch. A reconcile that finds the digest already pinned, a machine waiting out its backoff (the server is not asked), a machine that sets `spec.targetImageDigest` and a machine whose host has already been `Ready` make no attempt and count nothing. The labels never carry the URL, the host, the image's file name or the digest.

#### `beskar7_controller_target_image_digest_resolutions_total`
**Type:** Counter  
**Labels:** `outcome`, `namespace`  
**Description:** Attempts to resolve a `targetImageDigestURL`, by how they ended.

**Outcomes:**
- `success` - the file named the image and its digest is pinned
- `invalid_spec` - the spec cannot resolve whatever the server says, so nothing was fetched: the URL is not `https://` or carries credentials, `targetImageURL` has no file name, or neither digest field is set
- `fetch_error` - no response came back: the host name does not resolve (`cannot resolve the host name`), the connection failed (`cannot connect`), or the request failed some other way (`request failed`)
- `tls_error` - the server's certificate is not trusted, is for another host or is expired, or the server does not speak TLS (`TLS certificate ...`, `not an HTTPS server`)
- `timeout` - the attempt hit its 10 second cap (`timed out after 10s`), connecting, waiting for the answer or reading the body
- `redirect_refused` - the server redirected to another scheme, host or port, or more than three times
- `http_status` - the server answered with anything but `200` (`HTTP <code>`)
- `too_large` - the checksum file is over 64 KiB
- `no_entry` - the file has no entry for the image's file name (`no entry for "<name>"`)
- `invalid_entry` - the file has an entry for the image that cannot be relied on: not a SHA-256 digest, or two entries that disagree
- `canceled` - the manager's own context ended the attempt (it is shutting down); not a fault of the file or the server

Every outcome but `success` leaves the machine at `WaitingForTargetImageDigest`; the condition message says which one (see [Troubleshooting](troubleshooting.md#18-beskar7machine-reports-waitingfortargetimagedigest)).

#### `beskar7_controller_target_image_digest_resolution_duration_seconds`
**Type:** Histogram  
**Labels:** `outcome`, `namespace`  
**Description:** How long one attempt took, from the start of the fetch to its outcome, so that a histogram's `_count` equals the matching counter series.

**Buckets:** 0.05s, 0.1s, 0.25s, 0.5s, 1s, 2.5s, 5s, 7.5s, 10s, 12.5s

An attempt is capped at 10 seconds and ends a few milliseconds past it, so a `timeout` is counted in the 12.5s bucket. A healthy checksum server answers in well under a second; a `success` that creeps towards the cap is a server about to start timing out.

### Callback Server Metrics

Hosts fetch their boot script and report back through the callback server (`:8082`). Every replica serves it, and so does a callback-only manager, so sum these over the pods.

A callback-only manager set up as in [iPXE setup](ipxe-setup.md#management-cluster-off-the-provisioning-network-a-callback-only-instance) cannot be scraped: its metrics are off (`--metrics-bind-address=0`), and its ServiceAccount may not create the TokenReviews that authenticate a scrape. Hosts then talk to that manager, but these metrics come from the in-cluster one. Its certificate is not covered either: check the expiry of the `tls.crt` you copied to `--inspection-cert-dir` yourself.

The server answers anyone who can reach its port, so no label is taken from a request: there is no `namespace` or host on the request metrics. The manager's log names the host.

#### `beskar7_controller_callback_request_duration_seconds`
**Type:** Histogram  
**Labels:** `route`, `code`  
**Description:** Time taken to answer a request, by HTTP status code. `route` is `inspection`, `bootstrap`, `network-data`, `provisioned`, `provision-failed`, `cleaned`, `clean-failed`, `boot`, or `other` for a request that matches no route. `/healthz` is not counted.

#### `beskar7_controller_callback_auth_failures_total`
**Type:** Counter  
**Labels:** `route`, `reason`  
**Description:** Requests the bearer token check refused. The answer is `401`, except for reason `error`.

**Reasons** (the response never says which; see [Troubleshooting](troubleshooting.md#10-inspection-or-bootstrap-callback-returns-401-unauthorized)):
- `missing_token` - The request carried no bearer token
- `unknown_host` - There is no such PhysicalHost, or its namespace is not watched
- `no_credentials` - The host has no token this route accepts for its current claim or run
- `expired` - The host's token has expired, or has no valid expiry
- `mismatch` - The token is not the host's
- `canceled` - The client hung up before its token was checked
- `error` - The host or its credentials could not be read from the API server. The answer is `503`, but `401` when RBAC forbids the read

#### `beskar7_controller_callback_signal_rejections_total`
**Type:** Counter  
**Labels:** `signal`, `namespace`  
**Description:** Signal annotations the PhysicalHost controller removed because their signature does not match the host's credentials. `signal` is the name of the annotation, such as `provisioned-request`. An annotation written by hand is one cause; a host that was claimed again between the report and its processing is another.

#### `beskar7_controller_boot_requests_total`
**Type:** Counter  
**Labels:** `outcome`  
**Description:** Requests for a host's iPXE boot script.

**Outcomes** (all but the first three are the same `404` to the caller):
- `served` - The first fetch with a boot nonce
- `served_again` - The same client fetched the script again shortly after, as firmware that retries does
- `rate_limited` - The client asked too often (`429`)
- `unknown_host` - There is no such PhysicalHost, or its namespace is not watched
- `no_credentials` - The host has no credentials for its current claim or run
- `nonce_expired` - The host's boot nonce has expired
- `nonce_mismatch` - The nonce is not the host's current one, for example from an earlier boot URL
- `nonce_consumed` - The nonce was already used, by another client or too long ago
- `provisioned` - The image is written; the host is left to boot from its disk. Normal for firmware that boots from the network first
- `render_failed` - The script could not be rendered from the machine's spec or the manager's CA file
- `canceled` - The client hung up before it got an answer
- `error` - An object could not be read or written

#### `beskar7_controller_callback_certificate_expiry_timestamp_seconds`
**Type:** Gauge  
**Labels:** none  
**Description:** Unix time at which the certificate the callback server presents expires. It follows a renewal without a restart. Hosts verify this certificate, so once it expires none can report back. It does not cover the CA in `ca.crt`, or the certificate of a callback-only manager that is not scraped.

## Setting Up Monitoring

### Prerequisites

- Prometheus server
- Grafana (optional, for dashboards)
- ServiceMonitor CRD (if using Prometheus Operator)

### Prometheus Configuration

Metrics are HTTPS-only and require a Kubernetes-authenticated bearer token. Bind your Prometheus ServiceAccount to the metrics-reader ClusterRole; no install path does that for you:

```bash
kubectl create clusterrolebinding prometheus-metrics-reader \
  --clusterrole=capb7-metrics-reader \
  --serviceaccount=monitoring:prometheus
```

**Helm.** *From chart 0.18.0.* The chart creates a `<fullname>-metrics` Service (`capb7-metrics` by default) on `:8443`. With the Prometheus Operator, turn on the `ServiceMonitor` too:

```yaml
monitoring:
  serviceMonitor:
    enabled: true
    labels:
      release: prometheus   # whatever your Prometheus' serviceMonitorSelector matches
```

The chart renders it only when the cluster serves `monitoring.coreos.com/v1`. `helm template`, and GitOps tools that use it, need `--api-versions monitoring.coreos.com/v1`.

**Release manifest, kustomize, or a chart before 0.18.0.** These ship neither object, so create both:

```yaml
apiVersion: v1
kind: Service
metadata:
  name: capb7-metrics
  namespace: capb7-system
  labels:
    app.kubernetes.io/component: metrics
spec:
  ports:
  - name: https-metrics
    port: 8443
    targetPort: 8443
  selector:
    control-plane: controller-manager
---
apiVersion: monitoring.coreos.com/v1
kind: ServiceMonitor
metadata:
  name: capb7-metrics
  namespace: capb7-system
spec:
  selector:
    matchLabels:
      app.kubernetes.io/component: metrics
  endpoints:
  - port: https-metrics
    scheme: https
    honorLabels: true              # keep the metrics' own namespace label
    bearerTokenFile: /var/run/secrets/kubernetes.io/serviceaccount/token
    tlsConfig:
      insecureSkipVerify: true     # the metrics server generates its own self-signed certificate
```

Two settings matter in any scrape config:

- **`honorLabels: true`** (`honor_labels` in a static config). Beskar7 metrics have a `namespace` label, the namespace of the Beskar7 object. Without this setting Prometheus renames it to `exported_namespace` and puts the manager's own namespace in `namespace`, so the queries on this page group by the wrong one.
- **`insecureSkipVerify: true`**. The metrics server generates a new self-signed certificate at every start, so Prometheus cannot verify it, and would send its token to anything that answers at that address. Restrict who can change Services and pods in the manager's namespace.

For static scrape configs (no Operator), point Prometheus at the metrics Service over HTTPS on port 8443 with bearer-token auth using the Prometheus SA's token.

### Grafana Dashboard

Create dashboards to visualize:

1. **Controller Health Dashboard**
   - Reconciliation rate and duration
   - Error rates by type
   - Requeue patterns

2. **Infrastructure Dashboard**
   - PhysicalHost state distribution
   - Host availability trends
   - Provisioning success rates

3. **Performance Dashboard**
   - Machine provisioning times
   - Failure domain discovery

## Key Metrics for Alerting

### Critical Alerts

```yaml
# High error rate
- alert: Beskar7HighErrorRate
  expr: rate(beskar7_controller_errors_total[5m]) > 0.1
  for: 2m
  annotations:
    summary: "High error rate in Beskar7 controllers"

# Controller not reconciling
- alert: Beskar7NoReconciliation
  expr: sum(rate(controller_runtime_reconcile_total{controller=~"physicalhost|beskar7machine|beskar7cluster"}[10m])) == 0
  for: 5m
  annotations:
    summary: "Beskar7 controller not performing reconciliations"

# The callback server's certificate is about to expire (cert-manager renews it 30 days ahead by default).
# Not the copy on a callback-only manager, which is not scraped.
- alert: Beskar7CallbackCertificateExpiring
  expr: min(beskar7_controller_callback_certificate_expiry_timestamp_seconds) - time() < 14 * 86400
  for: 1h
  annotations:
    summary: "The callback certificate expires in {{ $value | humanizeDuration }}; hosts cannot report back after that"

# Low host availability
- alert: Beskar7LowHostAvailability
  expr: beskar7_controller_physicalhost_availability < 0.2
  for: 5m
  annotations:
    summary: "Low PhysicalHost availability"
```

### Warning Alerts

```yaml
# A machine failed terminally
- alert: Beskar7MachineFailed
  expr: |
    increase(beskar7_controller_beskar7machine_terminal_failures_total[15m]) > 0
    or (beskar7_controller_beskar7machine_terminal_failures_total
        unless beskar7_controller_beskar7machine_terminal_failures_total offset 15m)
  annotations:
    summary: "A Beskar7Machine in {{ $labels.namespace }} failed: {{ $labels.reason }}"

# Hosts that ask for their boot script and cannot get one
- alert: Beskar7BootScriptFailing
  expr: sum by (outcome) (increase(beskar7_controller_boot_requests_total{outcome=~"render_failed|error"}[15m])) > 0
  annotations:
    summary: "The manager cannot serve a boot script ({{ $labels.outcome }})"

# Slow provisioning
- alert: Beskar7SlowProvisioning
  expr: histogram_quantile(0.95, rate(beskar7_controller_beskar7machine_provisioning_duration_seconds_bucket[10m])) > 1800
  for: 10m
  annotations:
    summary: "Slow machine provisioning times"

# A BMC that rejects its credentials (the retries back off to one every 30 minutes)
- alert: Beskar7BMCCredentialsRejected
  expr: sum(increase(beskar7_controller_redfish_request_duration_seconds_count{outcome="auth"}[1h])) > 0
  for: 5m
  annotations:
    summary: "A BMC rejects the credentials of its PhysicalHost"

# BMCs that answer slowly
- alert: Beskar7SlowBMC
  expr: histogram_quantile(0.95, sum by (le, operation) (rate(beskar7_controller_redfish_request_duration_seconds_bucket{outcome="success"}[30m]))) > 10
  for: 15m
  annotations:
    summary: "BMCs are slow to answer {{ $labels.operation }}"

# A checksum file (spec.targetImageDigestURL) that does not resolve
- alert: Beskar7TargetImageDigestNotResolving
  expr: sum by (namespace, outcome) (increase(beskar7_controller_target_image_digest_resolutions_total{outcome!~"success|canceled"}[15m])) > 0
  annotations:
    summary: "A Beskar7Machine cannot resolve its targetImageDigestURL ({{ $labels.outcome }} in {{ $labels.namespace }})"

# A checksum server that answers slowly (the attempt is capped at 10s)
- alert: Beskar7SlowChecksumServer
  expr: histogram_quantile(0.95, sum by (le) (rate(beskar7_controller_target_image_digest_resolution_duration_seconds_bucket{outcome="success"}[1h]))) > 5
  for: 30m
  annotations:
    summary: "Checksum fetches for targetImageDigestURL are slow"
```

> `Beskar7MachineFailed`, `Beskar7BMCCredentialsRejected` and `Beskar7SlowBMC` need metrics that come with v0.18.0.
>
> `Beskar7MachineFailed` has a second half because `increase()` does not see the first sample of a new series, and the
> first failure for a reason starts one. `Beskar7BootScriptFailing` needs none: the manager starts its two series at 0.

> A counter series starts at its first attempt, and `increase()` does not see that first sample. A machine that
> keeps failing retries every 30 seconds to 5 minutes, so `Beskar7TargetImageDigestNotResolving` fires at the
> next attempt. Attempts are rare (one per machine, plus retries), so the p95 in `Beskar7SlowChecksumServer` is
> noisy on a small cluster; alert on `outcome="timeout"` instead if that bothers you.

> The controller-runtime workqueue already exports requeue and workqueue-depth metrics
> (`workqueue_*`, `controller_runtime_reconcile_total{result="requeue"}`); alert on those
> rather than a Beskar7-specific requeue counter.

## Troubleshooting with Metrics

### High Error Rates

1. Check `beskar7_controller_errors_total` by `error_type`
2. Look for patterns in `controller` and `namespace` labels
3. Check `beskar7_controller_redfish_request_duration_seconds_count` (*from v0.18.0*) by `outcome` to tell rejected credentials, certificate problems, timeouts and unreachable BMCs apart

### Slow Provisioning

1. Examine `beskar7_controller_beskar7machine_provisioning_duration_seconds` percentiles
2. Check `beskar7_controller_physicalhost_power_operations_total` for failed power operations
3. Check `beskar7_host_claim_attempts_total` for `no_hosts` or `conflict` outcomes

### Resource Exhaustion

1. Monitor `beskar7_controller_physicalhost_availability`
2. Check distribution of `beskar7_controller_physicalhost_states_total`
3. Look for stuck hosts in the `Inspecting`, `Deploying` or `Error` states

### Machines Stuck at `WaitingForTargetImageDigest`

1. Check `beskar7_controller_target_image_digest_resolutions_total` by `outcome` and `namespace`: a rising `http_status`, `tls_error` or `no_entry` points at the checksum file or its server, `timeout` and `fetch_error` at the path from the manager pod to it, `invalid_spec` at the machine's own spec
2. Read the condition message on an affected `Beskar7Machine` for the exact reason (it names the checksum server's host, which the metric deliberately does not); [Troubleshooting](troubleshooting.md#18-beskar7machine-reports-waitingfortargetimagedigest) maps each message to a fix
3. Compare `beskar7_controller_target_image_digest_resolution_duration_seconds` for `success` against the 10 second cap

### Cluster Issues

1. Monitor `beskar7_controller_beskar7cluster_failure_domain_discovery_total` for discovery failures
2. Check if failure domains are being properly detected
3. Verify cluster readiness states

## Metric Retention and Storage

- **Retention Period:** Configure based on your operational needs (30-90 days typical)
- **Storage:** Size storage based on metric cardinality and retention period
- **Backup:** Include metrics in your backup strategy for historical analysis

## Integration with Other Tools

### With Cluster API

Beskar7 metrics complement Cluster API metrics to provide full cluster lifecycle visibility:

- Correlate machine provisioning times with cluster scaling events
- Monitor infrastructure readiness during cluster creation
- Track failure domain availability for cluster placement decisions

### With Hardware Monitoring

Combine with BMC/hardware metrics:

- Correlate Beskar7 host states with hardware health metrics
- Monitor power consumption during provisioning operations
- Track hardware failures that impact host availability

## Best Practices

1. **Alert Tuning:** Start with conservative thresholds and adjust based on observed patterns
2. **Dashboard Organization:** Group metrics by operational concern (health, performance, capacity)
3. **Metric Labels:** Use consistent labeling across your monitoring stack
4. **Historical Analysis:** Retain metrics long enough for trend analysis and capacity planning
5. **Documentation:** Keep runbooks that reference specific metrics for troubleshooting procedures 