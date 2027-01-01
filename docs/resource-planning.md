# Resource Planning and Sizing Guide

> **Audience:** Operators

This document provides detailed guidance for sizing the Beskar7 controller manager: the resources the repository ships and the flags that affect load.

## Overview

Beskar7 has no benchmark or sizing data. This page lists the resources the repository ships, the manager flags that affect load, and how to measure your own deployment. Size the manager from what `kubectl top` and your metrics show on your cluster.

What drives the load is the number of `PhysicalHost`s and `Beskar7Machine`s the manager reconciles and the latency of the BMCs it talks to. A healthy `PhysicalHost` reconcile makes a Redfish connect plus three reads, so it is dominated by BMC latency rather than CPU.

## Shipped Resource Configuration

The Helm chart and the kustomize manifests ship different defaults.

| Source | CPU request / limit | Memory request / limit | Ephemeral storage request / limit | Replicas |
|---|---|---|---|---|
| Helm chart (`controllerManager.resources`, `controllerManager.replicas`) | 10m / 500m | 64Mi / 128Mi | not set | 1 |
| Kustomize base (`config/manager/manager.yaml`) | 200m / 1000m | 256Mi / 1Gi | 100Mi / 2Gi | 1 |
| `config/overlays/small` | 100m / 500m | 128Mi / 512Mi | 50Mi / 1Gi | 2 |
| `config/overlays/large` | 200m / 1000m | 256Mi / 1Gi | 100Mi / 2Gi | 3 |
| `config/overlays/extra-large` | 500m / 2000m | 512Mi / 2Gi | 200Mi / 4Gi | 5, with a PodDisruptionBudget |

The overlay names are not tied to a host count. See [Deployment Best Practices](deployment-best-practices.md#4-installation-commands) for what each overlay changes besides resources.

Override the chart values in your values file:

```yaml
controllerManager:
  replicas: 2
  resources:
    limits:
      cpu: 1000m
      memory: 1Gi
    requests:
      cpu: 200m
      memory: 256Mi
```

The kustomize base also mounts a 100Mi `emptyDir` at `/tmp` and sets `priorityClassName: system-cluster-critical`. The Helm chart does neither.

## Resource Optimization

### CPU

The kustomize manifest sets `GOMAXPROCS` from the CPU limit through the downward API, so Go's runtime parallelism follows the container's CPU allocation:

```yaml
env:
- name: GOMAXPROCS
  valueFrom:
    resourceFieldRef:
      resource: limits.cpu
```

The Helm chart does not set it. Add the same entry through `controllerManager.env` if you want it. Load rises during mass provisioning and error recovery.

### Memory and storage

The informer cache holds the objects the manager watches, so memory grows with the number of resources. To reduce it on a large cluster, scope the cache with `--watch-namespaces` (see [RBAC hardening](security/rbac-hardening.md)). Watch `container_memory_working_set_bytes` and raise the limit before the pod is `OOMKilled`.

The root filesystem is read-only, so the kustomize base gives `/tmp` a 100Mi `emptyDir`. An evicted pod shows up in the pod events (the image has no shell, so you cannot run `du` in it).

## Performance Tuning

### Reconciliation Tuning

These are the flags `cmd/manager/main.go` accepts that affect timing and concurrency, with their defaults. The Helm chart has no value for `--inspection-timeout`, `--deployment-timeout`, `--max-concurrent-reconciles` or the leader-election timings: add them to the manager container's `args` with `kubectl edit deployment capb7-controller-manager -n capb7-system` (or a kustomize patch), and check the `args` again after each `helm upgrade`. The chart does have `cleaning.timeout` (`--cleaning-timeout`), `onboarding.timeout` (`--onboarding-timeout`) and `onboarding.maxConcurrent` (`--max-concurrent-host-inspections`).

```yaml
args:
- --leader-elect=true
- --leader-elect-lease-duration=15s   # default 15s
- --leader-elect-renew-deadline=10s   # default 10s
- --leader-elect-retry-period=2s      # default 2s
- --inspection-timeout=10m            # default 10m: how long a host may stay Inspecting
- --deployment-timeout=20m            # default 20m: how long a host may stay Deploying
- --cleaning-timeout=20m              # default 20m; must stay below 30m
- --onboarding-timeout=10m            # default 10m
# From v0.17.0; an older manager exits on this unknown flag:
- --max-concurrent-host-inspections=5 # default 5: onboarding runs at once; 0 = no cap
- --max-concurrent-reconciles=4       # default 1; raise for larger fleets
# Scope informers to specific namespaces. Empty (default) watches all.
# --namespace=<ns> is the single-namespace form (mutually exclusive with
# --watch-namespaces). See docs/security/rbac-hardening.md.
- --watch-namespaces=
```

Other flags: `--bmc-proxy` (Helm: `bmcProxy`; the one `http(s)://` proxy every BMC connection goes through, empty means direct; see [Reaching BMCs through a proxy](security/configuration.md#reaching-bmcs-through-a-proxy)), `--controllers` (`all` by default; `none` runs a callback-only instance, see [iPXE setup](ipxe-setup.md)), `--pci-label-configmap` (Helm: `pciLabels.deviceNames`; `<namespace>/<name>` of the PCI device name ConfigMap, empty disables the PCI label reconciler; see [PCI device labels](physicalhost.md#pci-device-labels)), `--bootstrap-url-base`, `--inspection-port` and `--metrics-bind-address`.

From v0.17.0, `--max-concurrent-host-inspections` caps the onboarding runs in progress at once, so registering many hosts together does not boot them all into the inspector together (see [Onboarding cap](physicalhost.md#onboarding-cap)).

`--max-concurrent-reconciles` sets the worker count of the `Beskar7Machine`, `Beskar7Cluster`, `PhysicalHost`, `PhysicalHostPool` (with `--enable-host-pools`), `PhysicalHostPCILabelReconciler` and Node providerID controllers (default `1`, matching controller-runtime). There is no `--reconciliation-interval` flag; per-resource requeue intervals are encoded in the controllers (steady-state `PhysicalHost` resync is 5 minutes).

The single-worker default is adequate for small fleets. Raise it when the 5-minute resync cannot keep up with your host count, or, more commonly, when unreachable BMCs burning 30s timeouts would otherwise block reconciles for healthy hosts.

### Health Check Tuning

The probes the repository ships:

| Probe | Helm chart | Kustomize base |
|---|---|---|
| Liveness (`/healthz`, port 8081) | `initialDelaySeconds: 15`, `periodSeconds: 20` | the same, plus `timeoutSeconds: 5`, `failureThreshold: 3` |
| Readiness (`/readyz`, port 8081) | `initialDelaySeconds: 5`, `periodSeconds: 10` | the same, plus `timeoutSeconds: 5`, `failureThreshold: 3` |

The chart sets neither `timeoutSeconds` nor `failureThreshold`, so Kubernetes applies its defaults (1 and 3). Change them through the `livenessProbe` and `readinessProbe` values.

## Monitoring Resource Usage

### Key Metrics to Monitor

1. **CPU Usage**
   ```promql
   rate(container_cpu_usage_seconds_total{container="manager"}[5m])
   ```

2. **Memory Usage**
   ```promql
   container_memory_working_set_bytes{container="manager"}
   ```

3. **Storage Usage**
   ```promql
   container_fs_usage_bytes{container="manager"}
   ```

### Resource Alerts

```yaml
# CPU throttling alert
- alert: Beskar7CPUThrottling
  expr: rate(container_cpu_cfs_throttled_seconds_total{container="manager"}[5m]) > 0.1
  for: 5m
  annotations:
    summary: "Beskar7 controller experiencing CPU throttling"

# Memory usage alert  
- alert: Beskar7HighMemoryUsage
  expr: container_memory_working_set_bytes{container="manager"} / container_spec_memory_limit_bytes{container="manager"} > 0.8
  for: 10m
  annotations:
    summary: "Beskar7 controller high memory usage"

# Storage usage alert
- alert: Beskar7HighStorageUsage
  expr: container_fs_usage_bytes{container="manager"} / container_fs_limit_bytes{container="manager"} > 0.8
  for: 5m
  annotations:
    summary: "Beskar7 controller high ephemeral storage usage"
```

## Scaling Strategies

### Horizontal Scaling

Enable multiple replicas with leader election:

```yaml
spec:
  replicas: 3
  template:
    spec:
      containers:
      - args:
        - --leader-elect=true
        - --leader-elect-lease-duration=15s
        - --leader-elect-renew-deadline=10s
        - --leader-elect-retry-period=2s
```

### Vertical Scaling

Change the `resources` of the manager container (Helm: `controllerManager.resources`) and measure again. Beskar7 does not ship a VerticalPodAutoscaler.

## Best Practices

### Resource Planning Checklist

- [ ] **Baseline sizing** from the shipped values, then adjusted to measured usage
- [ ] **Peak load testing** with expected traffic
- [ ] **Resource monitoring** configured
- [ ] **Alerts** configured for resource exhaustion
- [ ] **Scaling strategy** documented
- [ ] **Resource limits** prevent runaway processes
- [ ] **Resource requests** ensure scheduling guarantees

### Common Pitfalls

1. **Under-provisioning requests** -> Poor scheduling
2. **Over-provisioning limits** -> Resource waste
3. **Missing GOMAXPROCS** (the Helm chart does not set it) -> CPU over-subscription
4. **Insufficient ephemeral storage** -> Pod evictions
5. **No monitoring** -> No visibility into actual usage

### Production Recommendations

1. **Start with the shipped values** and monitor
2. **Scale based on metrics** not assumptions
3. **Set appropriate requests** for scheduling
4. **Monitor resource usage trends** over time
5. **Test scaling scenarios** before production deployment
6. **Document your sizing decisions** for future reference

## Troubleshooting Resource Issues

### OOMKilled Pods

```bash
# Check memory usage patterns
kubectl top pod -l control-plane=controller-manager -n capb7-system

# Review resource events
kubectl get events -n capb7-system --field-selector reason=OOMKilling

# Increase memory limits
kubectl patch deployment capb7-controller-manager -n capb7-system \
  --patch '{"spec":{"template":{"spec":{"containers":[{"name":"manager","resources":{"limits":{"memory":"2Gi"}}}]}}}}'
```

### CPU Throttling

```bash
# The manager image is distroless/static:nonroot — no shell and no coreutils, so
# `kubectl exec ... -- cat` cannot work. Read throttling from the metrics endpoint
# or from the node instead:
kubectl top pod -l control-plane=controller-manager -n capb7-system

# Increase CPU limits
kubectl patch deployment capb7-controller-manager -n capb7-system \
  --patch '{"spec":{"template":{"spec":{"containers":[{"name":"manager","resources":{"limits":{"cpu":"2000m"}}}]}}}}'
```

### Storage Issues

```bash
# Check ephemeral storage usage
kubectl describe pod -l control-plane=controller-manager -n capb7-system

# Same constraint as above: no `du` in the image. Ephemeral-storage pressure shows
# up as an evicted pod, so read it from the pod events:
kubectl describe pod -l control-plane=controller-manager -n capb7-system | grep -A5 Events

# Increase storage limits
kubectl patch deployment capb7-controller-manager -n capb7-system \
  --patch '{"spec":{"template":{"spec":{"containers":[{"name":"manager","resources":{"limits":{"ephemeral-storage":"4Gi"}}}]}}}}'
```

This resource planning guide should be used in conjunction with your monitoring and observability systems to ensure optimal performance and resource utilization. 