/*
Copyright 2024 The Beskar7 Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package metrics

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"sigs.k8s.io/controller-runtime/pkg/metrics"

	"github.com/beskar7/beskar7/internal/version"
)

const (
	// Metric name prefixes
	MetricNamespace = "beskar7"
	MetricSubsystem = "controller"
)

// provisioningBuckets is shared by the whole run and its stages, so the two can
// be compared.
var provisioningBuckets = []float64{30, 60, 120, 300, 600, 1200, 1800, 3600, 5400, 7200, 10800, 14400} // 30s to 4h

var (
	// BuildInfo is always 1; the labels carry the information.
	BuildInfo = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Namespace: MetricNamespace,
			Subsystem: MetricSubsystem,
			Name:      "build_info",
			Help:      "The version and commit the running manager was built from; the value is always 1",
		},
		[]string{"version", "commit"},
	)

	// PhysicalHost metrics
	PhysicalHostPowerOperationsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: MetricNamespace,
			Subsystem: MetricSubsystem,
			Name:      "physicalhost_power_operations_total",
			Help:      "Total number of power operations performed on PhysicalHosts",
		},
		[]string{"operation", "outcome", "namespace"},
	)

	PhysicalHostRedfishConnectionsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: MetricNamespace,
			Subsystem: MetricSubsystem,
			Name:      "physicalhost_redfish_connections_total",
			Help:      "Total number of Redfish connection attempts",
		},
		[]string{"outcome", "namespace", "error_type"},
	)

	RedfishRequestDuration = prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Namespace: MetricNamespace,
			Subsystem: MetricSubsystem,
			Name:      "redfish_request_duration_seconds",
			Help:      "Time taken by one Redfish operation against a BMC, which can be several HTTP requests",
			// One HTTP request is capped at 30s and ends slightly past it, so the
			// 35s bucket still holds it.
			Buckets: []float64{0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 20, 35, 60},
		},
		[]string{"operation", "outcome"},
	)

	// Beskar7Machine metrics
	Beskar7MachineProvisioningDuration = prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Namespace: MetricNamespace,
			Subsystem: MetricSubsystem,
			Name:      "beskar7machine_provisioning_duration_seconds",
			Help:      "Time taken to provision a Beskar7Machine from creation to ready",
			Buckets:   provisioningBuckets,
		},
		[]string{"outcome", "namespace"},
	)

	Beskar7MachineProvisioningStageDuration = prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Namespace: MetricNamespace,
			Subsystem: MetricSubsystem,
			Name:      "beskar7machine_provisioning_stage_duration_seconds",
			Help:      "Time a Beskar7Machine spent in each provisioning stage, recorded when provisioning ends",
			Buckets:   provisioningBuckets,
		},
		[]string{"stage", "outcome", "namespace"},
	)

	Beskar7MachineTerminalFailuresTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: MetricNamespace,
			Subsystem: MetricSubsystem,
			Name:      "beskar7machine_terminal_failures_total",
			Help:      "Total number of Beskar7Machines that failed terminally, by reason",
		},
		[]string{"reason", "namespace"},
	)

	// Beskar7Cluster metrics
	Beskar7ClusterFailureDomainDiscoveryTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: MetricNamespace,
			Subsystem: MetricSubsystem,
			Name:      "beskar7cluster_failure_domain_discovery_total",
			Help:      "Total number of failure domain discovery operations",
		},
		[]string{"outcome", "namespace"},
	)

	// Controller performance metrics
	ControllerReconciliationDuration = prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Namespace: MetricNamespace,
			Subsystem: MetricSubsystem,
			Name:      "reconciliation_duration_seconds",
			Help:      "Time taken to complete reconciliation",
			Buckets:   prometheus.DefBuckets, // Default buckets: .005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10
		},
		[]string{"controller", "outcome", "namespace"},
	)

	ControllerReconciliationTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: MetricNamespace,
			Subsystem: MetricSubsystem,
			Name:      "reconciliation_total",
			Help:      "Total number of reconciliation attempts",
		},
		[]string{"controller", "outcome", "namespace"},
	)

	ControllerErrorsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: MetricNamespace,
			Subsystem: MetricSubsystem,
			Name:      "errors_total",
			Help:      "Total number of errors encountered",
		},
		[]string{"controller", "error_type", "namespace"},
	)

	// Concurrent provisioning metrics
	hostClaimAttempts = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "beskar7_host_claim_attempts_total",
			Help: "Total number of host claim attempts",
		},
		[]string{"namespace", "outcome", "conflict_reason"},
	)

	hostClaimDuration = prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "beskar7_host_claim_duration_seconds",
			Help:    "Duration of host claim operations",
			Buckets: prometheus.DefBuckets,
		},
		[]string{"namespace", "outcome"},
	)

	// Target image digest resolution metrics (D-038)
	TargetImageDigestResolutionsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: MetricNamespace,
			Subsystem: MetricSubsystem,
			Name:      "target_image_digest_resolutions_total",
			Help:      "Total number of attempts to resolve spec.targetImageDigestURL into a pinned digest, by outcome",
		},
		[]string{"outcome", "namespace"},
	)

	TargetImageDigestResolutionDuration = prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Namespace: MetricNamespace,
			Subsystem: MetricSubsystem,
			Name:      "target_image_digest_resolution_duration_seconds",
			Help:      "Time taken by one attempt to resolve spec.targetImageDigestURL into a pinned digest",
			// One attempt is capped at 10s; an attempt that hits the cap ends a few
			// milliseconds past it, so the 12.5s bucket still holds it.
			Buckets: []float64{0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 7.5, 10, 12.5},
		},
		[]string{"outcome", "namespace"},
	)

	// PhysicalHost disk cleaning metrics
	PhysicalHostCleaningTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: MetricNamespace,
			Subsystem: MetricSubsystem,
			Name:      "physicalhost_cleaning_total",
			Help:      "Total number of finished PhysicalHost disk cleaning runs, by outcome",
		},
		[]string{"outcome", "namespace"},
	)

	PhysicalHostCleaningDuration = prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Namespace: MetricNamespace,
			Subsystem: MetricSubsystem,
			Name:      "physicalhost_cleaning_duration_seconds",
			Help:      "Time from booting a released PhysicalHost into its cleaning run to the run's outcome",
			Buckets:   []float64{30, 60, 120, 180, 300, 600, 900, 1200, 1800},
		},
		[]string{"outcome", "namespace"},
	)
)

// ReconciliationOutcome represents the result of a reconciliation
type ReconciliationOutcome string

const (
	ReconciliationOutcomeSuccess  ReconciliationOutcome = "success"
	ReconciliationOutcomeError    ReconciliationOutcome = "error"
	ReconciliationOutcomeNotFound ReconciliationOutcome = "not_found"
)

// ErrorType categorizes different types of errors
type ErrorType string

const (
	ErrorTypeTransient  ErrorType = "transient"
	ErrorTypeValidation ErrorType = "validation"
	ErrorTypeConnection ErrorType = "connection"
	ErrorTypeUnknown    ErrorType = "unknown"
)

// ProvisioningOutcome represents the result of a provisioning operation
type ProvisioningOutcome string

const (
	ProvisioningOutcomeSuccess ProvisioningOutcome = "success"
	ProvisioningOutcomeFailed  ProvisioningOutcome = "failed"
)

// ProvisioningStage is one of the consecutive parts of a provisioning run
type ProvisioningStage string

const (
	// ProvisioningStagePending runs from the machine's creation to the start of the inspection.
	ProvisioningStagePending ProvisioningStage = "pending"
	// ProvisioningStageInspection runs until the inspection report is accepted.
	ProvisioningStageInspection ProvisioningStage = "inspection"
	// ProvisioningStageDeployment runs until the machine is Ready.
	ProvisioningStageDeployment ProvisioningStage = "deployment"
)

// PowerOperation represents different power operations
type PowerOperation string

const (
	PowerOperationOn    PowerOperation = "power_on"
	PowerOperationOff   PowerOperation = "power_off"
	PowerOperationReset PowerOperation = "power_reset"
)

// RedfishOperation is one call of the Redfish client. The set is closed: it is a metric label.
type RedfishOperation string

const (
	RedfishOperationConnect                 RedfishOperation = "connect"
	RedfishOperationGetSystemInfo           RedfishOperation = "get_system_info"
	RedfishOperationGetPowerState           RedfishOperation = "get_power_state"
	RedfishOperationSetPowerState           RedfishOperation = "set_power_state"
	RedfishOperationForcePowerOff           RedfishOperation = "force_power_off"
	RedfishOperationReset                   RedfishOperation = "reset"
	RedfishOperationSetBootSourcePXE        RedfishOperation = "set_boot_source_pxe"
	RedfishOperationClearBootSourceOverride RedfishOperation = "clear_boot_source_override"
)

// RedfishFailure is why a call to a BMC failed. The set is closed: it is a metric
// label, and must never carry the address or the error text.
type RedfishFailure string

const (
	// RedfishFailureNone: the call succeeded.
	RedfishFailureNone RedfishFailure = ""
	// RedfishFailureAuth: the BMC refused the credentials, or what they may do (401, 403).
	RedfishFailureAuth RedfishFailure = "auth"
	// RedfishFailureTLS: the certificate is not accepted, or there is no TLS connection to be had.
	RedfishFailureTLS RedfishFailure = "tls"
	// RedfishFailureTimeout: no answer in time.
	RedfishFailureTimeout RedfishFailure = "timeout"
	// RedfishFailureUnreachable: any other network failure, or a 502, 503 or 504.
	RedfishFailureUnreachable RedfishFailure = "unreachable"
	// RedfishFailureCanceled: the manager is stopping.
	RedfishFailureCanceled RedfishFailure = "canceled"
	// RedfishFailureOther: the BMC answered with another error, or with nothing usable.
	RedfishFailureOther RedfishFailure = "other"
)

// Init registers the metrics recorded as events happen with the controller-runtime
// metrics registry. StateCollector registers the gauges computed from the objects.
func Init() {
	metrics.Registry.MustRegister(
		BuildInfo,

		// PhysicalHost metrics
		PhysicalHostPowerOperationsTotal,
		PhysicalHostRedfishConnectionsTotal,
		RedfishRequestDuration,

		// Beskar7Machine metrics
		Beskar7MachineProvisioningDuration,
		Beskar7MachineProvisioningStageDuration,
		Beskar7MachineTerminalFailuresTotal,

		// Beskar7Cluster metrics
		Beskar7ClusterFailureDomainDiscoveryTotal,

		// Controller performance metrics
		ControllerReconciliationDuration,
		ControllerReconciliationTotal,
		ControllerErrorsTotal,

		// Concurrent provisioning metrics
		hostClaimAttempts,
		hostClaimDuration,

		// Target image digest resolution metrics
		TargetImageDigestResolutionsTotal,
		TargetImageDigestResolutionDuration,

		// PhysicalHost disk cleaning metrics
		PhysicalHostCleaningTotal,
		PhysicalHostCleaningDuration,

		// Callback server metrics
		CallbackRequestDuration,
		CallbackAuthFailuresTotal,
		CallbackSignalRejectionsTotal,
		BootRequestsTotal,
		CallbackCertificateExpiry,
	)
	BuildInfo.WithLabelValues(version.Get()).Set(1)
}

// RecordReconciliation records metrics for a reconciliation operation
func RecordReconciliation(controller string, namespace string, outcome ReconciliationOutcome, duration time.Duration) {
	ControllerReconciliationTotal.WithLabelValues(controller, string(outcome), namespace).Inc()
	ControllerReconciliationDuration.WithLabelValues(controller, string(outcome), namespace).Observe(duration.Seconds())
}

// RecordError records an error metric
func RecordError(controller string, namespace string, errorType ErrorType) {
	ControllerErrorsTotal.WithLabelValues(controller, string(errorType), namespace).Inc()
}

// RecordPhysicalHostPowerOperation records a power operation
func RecordPhysicalHostPowerOperation(operation PowerOperation, namespace string, outcome ProvisioningOutcome) {
	PhysicalHostPowerOperationsTotal.WithLabelValues(string(operation), string(outcome), namespace).Inc()
}

// RecordRedfishConnection records a Redfish connection attempt. failure is
// RedfishFailureNone for a successful one.
func RecordRedfishConnection(namespace string, outcome ProvisioningOutcome, failure RedfishFailure) {
	PhysicalHostRedfishConnectionsTotal.WithLabelValues(string(outcome), namespace, string(failure)).Inc()
}

// RecordRedfishRequest records one operation against a BMC and how it ended.
func RecordRedfishRequest(operation RedfishOperation, failure RedfishFailure, duration time.Duration) {
	outcome := string(failure)
	if failure == RedfishFailureNone {
		outcome = string(ProvisioningOutcomeSuccess)
	}
	RedfishRequestDuration.WithLabelValues(string(operation), outcome).Observe(duration.Seconds())
}

// RecordBeskar7MachineProvisioning records provisioning duration and outcome
func RecordBeskar7MachineProvisioning(namespace string, outcome ProvisioningOutcome, duration time.Duration) {
	Beskar7MachineProvisioningDuration.WithLabelValues(string(outcome), namespace).Observe(duration.Seconds())
}

// RecordProvisioningStage records how long a provisioning run spent in a stage and how the stage ended
func RecordProvisioningStage(namespace string, stage ProvisioningStage, outcome ProvisioningOutcome, duration time.Duration) {
	Beskar7MachineProvisioningStageDuration.WithLabelValues(string(stage), string(outcome), namespace).Observe(duration.Seconds())
}

// RecordTerminalFailure counts a Beskar7Machine that failed terminally. reason is its condition reason, a constant.
func RecordTerminalFailure(namespace, reason string) {
	Beskar7MachineTerminalFailuresTotal.WithLabelValues(reason, namespace).Inc()
}

// RecordFailureDomainDiscovery records a failure domain discovery operation
func RecordFailureDomainDiscovery(namespace string, outcome ProvisioningOutcome) {
	Beskar7ClusterFailureDomainDiscoveryTotal.WithLabelValues(string(outcome), namespace).Inc()
}

// ClaimOutcome represents the outcome of a host claim attempt
type ClaimOutcome string

const (
	ClaimOutcomeSuccess  ClaimOutcome = "success"
	ClaimOutcomeConflict ClaimOutcome = "conflict"
	ClaimOutcomeNoHosts  ClaimOutcome = "no_hosts"
	ClaimOutcomeError    ClaimOutcome = "error"
)

// ConflictReason represents the reason for a claim conflict
type ConflictReason string

const (
	ConflictReasonOptimisticLock ConflictReason = "optimistic_lock"
	ConflictReasonNone           ConflictReason = "none"
)

// RecordHostClaimAttempt records a host claim attempt
func RecordHostClaimAttempt(namespace string, outcome ClaimOutcome, conflictReason ConflictReason) {
	hostClaimAttempts.WithLabelValues(namespace, string(outcome), string(conflictReason)).Inc()
}

// RecordHostClaimDuration records the duration of a host claim operation
func RecordHostClaimDuration(namespace string, outcome ClaimOutcome, duration time.Duration) {
	hostClaimDuration.WithLabelValues(namespace, string(outcome)).Observe(duration.Seconds())
}

// DigestResolutionOutcome is how one attempt to resolve spec.targetImageDigestURL
// ended. The set is closed and small on purpose: it is a metric label, and it must
// never carry the URL, the host, the image's file name or the digest.
type DigestResolutionOutcome string

const (
	// DigestResolutionSuccess: the checksum file named the image and its digest is pinned.
	DigestResolutionSuccess DigestResolutionOutcome = "success"
	// DigestResolutionInvalidSpec: the spec cannot be resolved whatever the server
	// says (the URL is not https or carries credentials, the image URL has no file
	// name, or neither digest field is set). Nothing was fetched.
	DigestResolutionInvalidSpec DigestResolutionOutcome = "invalid_spec"
	// DigestResolutionFetchError: no response came back for a reason that is not
	// one of the kinds below: the host name does not resolve, the connection is
	// refused or reset, or the request failed some other way.
	DigestResolutionFetchError DigestResolutionOutcome = "fetch_error"
	// DigestResolutionTLSError: the server's certificate is not trusted, is for
	// another host or is expired, or the server does not speak TLS.
	DigestResolutionTLSError DigestResolutionOutcome = "tls_error"
	// DigestResolutionTimeout: the attempt hit its 10 second cap.
	DigestResolutionTimeout DigestResolutionOutcome = "timeout"
	// DigestResolutionRedirectRefused: the server redirected off the origin that
	// was asked for, or more than three times.
	DigestResolutionRedirectRefused DigestResolutionOutcome = "redirect_refused"
	// DigestResolutionHTTPStatus: the server answered with anything but 200.
	DigestResolutionHTTPStatus DigestResolutionOutcome = "http_status"
	// DigestResolutionTooLarge: the checksum file is over the 64 KiB cap.
	DigestResolutionTooLarge DigestResolutionOutcome = "too_large"
	// DigestResolutionNoEntry: the file has no entry for the image's file name.
	DigestResolutionNoEntry DigestResolutionOutcome = "no_entry"
	// DigestResolutionInvalidEntry: the file has an entry for the image that
	// cannot be relied on: not a SHA-256 digest, or two entries that disagree.
	DigestResolutionInvalidEntry DigestResolutionOutcome = "invalid_entry"
	// DigestResolutionCanceled: the attempt was cut short by the reconcile's own
	// context (the manager is stopping), not by the server.
	DigestResolutionCanceled DigestResolutionOutcome = "canceled"
)

// RecordTargetImageDigestResolution records one attempt to resolve a machine's
// targetImageDigestURL: the counter and the duration histogram move together, so
// a histogram's _count always equals the matching counter series.
func RecordTargetImageDigestResolution(namespace string, outcome DigestResolutionOutcome, duration time.Duration) {
	TargetImageDigestResolutionsTotal.WithLabelValues(string(outcome), namespace).Inc()
	TargetImageDigestResolutionDuration.WithLabelValues(string(outcome), namespace).Observe(duration.Seconds())
}

// CleaningOutcome is how a PhysicalHost cleaning run ended.
type CleaningOutcome string

const (
	// CleaningOutcomeCleaned: the inspector reported the wipe.
	CleaningOutcomeCleaned CleaningOutcome = "cleaned"
	// CleaningOutcomeFailed: the inspector reported that the wipe failed.
	CleaningOutcomeFailed CleaningOutcome = "failed"
	// CleaningOutcomeTimedOut: nothing reported before the cleaning timeout.
	CleaningOutcomeTimedOut CleaningOutcome = "timed_out"
	// CleaningOutcomeSkipped: spec.cleaning.mode was set to Disabled during the run.
	CleaningOutcomeSkipped CleaningOutcome = "skipped"
)

// RecordPhysicalHostCleaning records one finished cleaning run, timed from its boot.
func RecordPhysicalHostCleaning(namespace string, outcome CleaningOutcome, duration time.Duration) {
	PhysicalHostCleaningTotal.WithLabelValues(string(outcome), namespace).Inc()
	PhysicalHostCleaningDuration.WithLabelValues(string(outcome), namespace).Observe(duration.Seconds())
}
