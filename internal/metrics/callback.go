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
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// The callback server answers anyone who can reach its port, so nothing taken
// from a request may become a label: not the namespace or host in its path, which
// a caller could vary without end.
var (
	CallbackRequestDuration = prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Namespace: MetricNamespace,
			Subsystem: MetricSubsystem,
			Name:      "callback_request_duration_seconds",
			Help:      "Time taken by the callback server to answer a request",
			Buckets:   prometheus.DefBuckets,
		},
		[]string{"route", "code"},
	)

	CallbackAuthFailuresTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: MetricNamespace,
			Subsystem: MetricSubsystem,
			Name:      "callback_auth_failures_total",
			Help:      "Total number of callback requests refused for their bearer token, by reason",
		},
		[]string{"route", "reason"},
	)

	CallbackSignalRejectionsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: MetricNamespace,
			Subsystem: MetricSubsystem,
			Name:      "callback_signal_rejections_total",
			Help:      "Total number of signal annotations removed from a PhysicalHost because their signature does not match",
		},
		[]string{"signal", "namespace"},
	)

	BootRequestsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: MetricNamespace,
			Subsystem: MetricSubsystem,
			Name:      "boot_requests_total",
			Help:      "Total number of requests for a host's iPXE boot script, by outcome",
		},
		[]string{"outcome"},
	)

	// CallbackCertificateExpiry is a vector without labels so that it has no
	// series, rather than one at 0, in a process that serves no certificate.
	CallbackCertificateExpiry = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Namespace: MetricNamespace,
			Subsystem: MetricSubsystem,
			Name:      "callback_certificate_expiry_timestamp_seconds",
			Help:      "Unix time at which the certificate the callback server presents expires",
		},
		nil,
	)
)

// CallbackAuthFailure is why the callback server refused a bearer token.
type CallbackAuthFailure string

const (
	// CallbackAuthMissingToken: the request carried no bearer token.
	CallbackAuthMissingToken CallbackAuthFailure = "missing_token"
	// CallbackAuthUnknownHost: there is no such PhysicalHost.
	CallbackAuthUnknownHost CallbackAuthFailure = "unknown_host"
	// CallbackAuthNoCredentials: the host holds no token this route accepts for its current claim or run.
	CallbackAuthNoCredentials CallbackAuthFailure = "no_credentials"
	// CallbackAuthExpired: the host's token has expired, or has no valid expiry.
	CallbackAuthExpired CallbackAuthFailure = "expired"
	// CallbackAuthMismatch: the token is not the host's.
	CallbackAuthMismatch CallbackAuthFailure = "mismatch"
	// CallbackAuthCanceled: the client hung up before the token was checked.
	CallbackAuthCanceled CallbackAuthFailure = "canceled"
	// CallbackAuthError: the host or its credentials could not be read.
	CallbackAuthError CallbackAuthFailure = "error"
)

// BootOutcome is how a request for a boot script ended.
type BootOutcome string

const (
	// BootOutcomeServed: the first fetch of a boot nonce got its script.
	BootOutcomeServed BootOutcome = "served"
	// BootOutcomeServedAgain: the same client fetched the script again within the retry window.
	BootOutcomeServedAgain BootOutcome = "served_again"
	// BootOutcomeRateLimited: the client asked too often.
	BootOutcomeRateLimited BootOutcome = "rate_limited"
	// BootOutcomeUnknownHost: there is no such PhysicalHost.
	BootOutcomeUnknownHost BootOutcome = "unknown_host"
	// BootOutcomeNoCredentials: the host has no credentials for its current claim or run.
	BootOutcomeNoCredentials BootOutcome = "no_credentials"
	// BootOutcomeNonceExpired: the host's boot nonce has expired.
	BootOutcomeNonceExpired BootOutcome = "nonce_expired"
	// BootOutcomeNonceMismatch: the nonce is not the host's current one.
	BootOutcomeNonceMismatch BootOutcome = "nonce_mismatch"
	// BootOutcomeNonceConsumed: the nonce was used, by another client or too long ago to retry.
	BootOutcomeNonceConsumed BootOutcome = "nonce_consumed"
	// BootOutcomeProvisioned: the host's image is written, so it is left to boot from its disk.
	BootOutcomeProvisioned BootOutcome = "provisioned"
	// BootOutcomeRenderFailed: the script could not be rendered from the machine and the configuration.
	BootOutcomeRenderFailed BootOutcome = "render_failed"
	// BootOutcomeCanceled: the client hung up before it got an answer.
	BootOutcomeCanceled BootOutcome = "canceled"
	// BootOutcomeError: an object could not be read or written.
	BootOutcomeError BootOutcome = "error"
)

// StartBootFailureCounters creates the series of the outcomes that are a fault of
// the manager, at 0: increase() does not see the first sample of a series, so an
// alert would miss the first failure after a start.
func StartBootFailureCounters() {
	for _, outcome := range []BootOutcome{BootOutcomeRenderFailed, BootOutcomeError} {
		BootRequestsTotal.WithLabelValues(string(outcome))
	}
}

// RecordCallbackRequest records a request the callback server answered. route must
// be the name of a registered route, never the path of the request.
func RecordCallbackRequest(route string, code int, duration time.Duration) {
	CallbackRequestDuration.WithLabelValues(route, strconv.Itoa(code)).Observe(duration.Seconds())
}

// RecordCallbackAuthFailure counts a request refused for its bearer token.
func RecordCallbackAuthFailure(route string, reason CallbackAuthFailure) {
	CallbackAuthFailuresTotal.WithLabelValues(route, string(reason)).Inc()
}

// RecordCallbackSignalRejection counts a signal removed from a host in namespace.
func RecordCallbackSignalRejection(namespace, signal string) {
	CallbackSignalRejectionsTotal.WithLabelValues(signal, namespace).Inc()
}

// RecordBootRequest counts a request for a boot script.
func RecordBootRequest(outcome BootOutcome) {
	BootRequestsTotal.WithLabelValues(string(outcome)).Inc()
}

// SetCallbackCertificateExpiry records when the certificate now served expires.
func SetCallbackCertificateExpiry(notAfter time.Time) {
	CallbackCertificateExpiry.WithLabelValues().Set(float64(notAfter.Unix()))
}
