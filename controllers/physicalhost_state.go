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

package controllers

import (
	"fmt"
	"strings"
	"time"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	internalredfish "github.com/beskar7/beskar7/internal/redfish"
	"github.com/go-logr/logr"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/cluster-api/util/conditions"
	ctrl "sigs.k8s.io/controller-runtime"
)

// inProvisioningSubState reports whether a claimed host is Inspecting,
// Deploying or Ready, or in the Error a failed run left: the states the
// claimed-host branch of reconcileNormal leaves alone because the annotation
// handlers drive them.
func inProvisioningSubState(physicalHost *infrav1.PhysicalHost) bool {
	if physicalHost.Spec.ConsumerRef == nil {
		return false
	}
	switch physicalHost.Status.State {
	case infrav1.StateInspecting, infrav1.StateDeploying, infrav1.StateReady:
		return true
	}
	return provisioningRunFailed(physicalHost)
}

// provisioningRunFailed reports whether a claimed host is in an Error its
// provisioning run reported, rather than one about its BMC: the inspector's
// /provision-failed report (the message carries provisionFailedReasonPrefix) or
// the Beskar7Machine's inspection timeout. No later connection result undoes
// either (setConnectionError, retryTransientRedfishFailure), and neither does a
// later inspection request (applyInspectionRequest), so the host keeps such an
// Error until it is released.
func provisioningRunFailed(physicalHost *infrav1.PhysicalHost) bool {
	if physicalHost.Spec.ConsumerRef == nil || physicalHost.Status.State != infrav1.StateError {
		return false
	}
	return strings.HasPrefix(physicalHost.Status.ErrorMessage, provisionFailedReasonPrefix) ||
		physicalHost.Status.ErrorMessage == inspectionTimedOutMessage
}

// deployInterruptedByBMCError reports whether a claimed host is in an Error
// about its BMC that was written over a deployment: the host got as far as
// Deploying (DeployingTimestamp is set then and cleared only when the host is
// released), and the Error is not the run's own. The inspector does not need
// the BMC and carries on deploying, so its /provision-failed and /provisioned
// reports still apply to such a host. The host does not record whether it was
// Deploying or already Ready when the BMC failed; the inspector reports a
// failure only while it deploys.
//
// Neither setConnectionError nor retryTransientRedfishFailure writes Error
// over a Deploying host, so only v0.8.0 and earlier leave this combination
// behind. A host upgraded in that state must still take both reports rather
// than have them cleared as unexpected. A /provisioned report dropped there
// leaves the host to go back to InUse once the BMC answers, where its machine
// boots the inspector again on a disk that is already written.
func deployInterruptedByBMCError(physicalHost *infrav1.PhysicalHost) bool {
	return physicalHost.Spec.ConsumerRef != nil &&
		physicalHost.Status.State == infrav1.StateError &&
		physicalHost.Status.DeployingTimestamp != nil &&
		!provisioningRunFailed(physicalHost)
}

// inspectionReportReceived reports whether the host has received the
// inspection report of its current run, read (InspectionPhase Complete,
// HostInspected True) or still waiting to be read (InspectionResultAnnotation).
// It checks all three because the pass that reads the report publishes the
// condition first, then drops the annotation, then writes the phase (CAPI's
// patch.Helper), and a version in between must not read as "no report yet".
// Releasing the host sets HostInspected False, so a new claim starts without it.
//
// The annotation counts whether or not its binding holds (D-034): the pass that
// finds it unbound removes it, after the /provisioned and /provision-failed
// reports have been weighed, and a report it kept is weighed again without it
// on the next pass.
func inspectionReportReceived(physicalHost *infrav1.PhysicalHost) bool {
	return physicalHost.Status.InspectionPhase == infrav1.InspectionPhaseComplete ||
		conditions.IsTrue(physicalHost, infrav1.HostInspectedCondition) ||
		physicalHost.Annotations[InspectionResultAnnotation] != ""
}

// resolveConsumerBeskar7Machine returns the namespaced name of the
// Beskar7Machine that legitimately consumes host, or ok=false when host has
// no valid consumer.
//
// A ConsumerRef is valid only when it is set, names Kind "Beskar7Machine"
// with the current InfrastructureAPIVersion, and its Namespace is either
// empty or equal to host's own namespace. The returned key is always
// (host.Namespace, ConsumerRef.Name) — never ConsumerRef.Namespace itself —
// so a ConsumerRef naming a different namespace can never resolve to an
// object there; every caller sees the same "no valid consumer" outcome it
// would see for an absent ConsumerRef.
//
// Without a pool, claims are always same-namespace: the Beskar7Machine
// controller only claims a PhysicalHost it has just listed from its own
// namespace, and it stamps ConsumerRef.Namespace with that same namespace. A
// ConsumerRef naming a different namespace is then never the product of a real
// claim — it can only be a value someone with patch access to PhysicalHosts
// wrote directly (SEC-12). Claims through a PhysicalHostPool are the one
// exception, and only resolveConsumer accepts them. Every caller must treat it exactly like no
// consumer at all: the callback handlers return their usual opaque
// not-found, and the Beskar7Machine controller's host-lookup scans skip the
// host rather than adopting or releasing it.
func resolveConsumerBeskar7Machine(host *infrav1.PhysicalHost) (types.NamespacedName, bool) {
	cr := host.Spec.ConsumerRef
	if cr == nil || cr.Kind != "Beskar7Machine" || cr.APIVersion != InfrastructureAPIVersion {
		return types.NamespacedName{}, false
	}
	if cr.Namespace != "" && cr.Namespace != host.Namespace {
		return types.NamespacedName{}, false
	}
	return types.NamespacedName{Namespace: host.Namespace, Name: cr.Name}, true
}

// transientRetryInterval returns the configured flat retry interval for
// network-level BMC failures, falling back to DefaultTransientRetryInterval.
func (r *PhysicalHostReconciler) transientRetryInterval() time.Duration {
	if r.TransientRetryInterval > 0 {
		return r.TransientRetryInterval
	}
	return DefaultTransientRetryInterval
}

// retryTransientRedfishFailure parks the host in Error for a network-level
// failure to reach its BMC and schedules a flat, bounded retry.
//
// The reconcile returns no error on purpose. Returning one hands the retry to
// the workqueue's exponential rate-limiter — and the status write below is a
// watch event on the same host, which controller-runtime's priority queue
// promotes ahead of the rate-limited retry. Every event-driven attempt failed
// again and doubled the backoff, so an endpoint that flapped for a second
// left the host in Error for minutes after the BMC was back: a burst of
// reconciles in the first second, then nothing. A RequeueAfter with no error
// keeps the interval flat and the workqueue's failure count at zero, and the
// host recovers on the first attempt after the BMC answers.
//
// The persisted message is a stable summary of the failure class, not the raw
// error. The raw text names whichever URL failed and differs between attempts
// (the service root one time, /Systems the next), and every distinct status
// write is itself the watch event that triggers the next attempt at once.
// With a stable message the second failed attempt is a no-op patch — no
// event — and the host is next visited by the timer. The raw error is logged.
//
// The class is published as RedfishConnectionReady=False with
// BMCUnreachableReason, which no other path sets. The Beskar7Machine controller
// decides what an unreachable BMC means for its machine, and it reads that
// reason rather than the prose in ErrorMessage.
//
// The state is Error, except on a claimed host that is Inspecting, Deploying or
// Ready, or in the Error a failed run left (inProvisioningSubState). Those
// states are driven by the annotation handlers, and once overwritten they
// cannot be rebuilt: the claimed-host branch of reconcileNormal only knows how
// to put the host back at InUse, and a machine that then saw InUse would boot
// the inspector again on a host it is provisioning or has already provisioned.
// A failed run's message is also the reason its machine fails with, and the
// outage's message in its place would read to the machine as a wait.
// Neither the inspector nor the installed OS needs the BMC, so such a host
// keeps its state and only the condition reports the outage. Its run goes on:
// reconcileNormal acts on the run's annotations before it calls this
// (applyRunAnnotations), so the state weighed here is the one they produced,
// and a host its machine has just asked to inspect is kept Inspecting.
func (r *PhysicalHostReconciler) retryTransientRedfishFailure(logger logr.Logger, physicalHost *infrav1.PhysicalHost, err error) ctrl.Result {
	retry := r.transientRetryInterval()
	msg := fmt.Sprintf("BMC unreachable (%s); retrying every %s", internalredfish.DescribeTransientConnectionError(err), retry)
	if !hostStateHeld(physicalHost) {
		r.updateStatus(physicalHost, infrav1.StateError, false, msg)
	}
	setFalse(physicalHost, infrav1.RedfishConnectionReadyCondition, infrav1.BMCUnreachableReason, "%s", msg)
	logger.Info("BMC unreachable, will retry", "retryAfter", retry, "cause", err.Error())
	return ctrl.Result{RequeueAfter: retry}
}

// setConnectionError puts the host in Error for a BMC it cannot reach or use.
// A claimed host that is Inspecting, Deploying or Ready, or whose run has
// failed (inProvisioningSubState), keeps its state and message, and only the
// RedfishConnectionReady condition the caller sets reports the fault. Neither
// the inspector nor the installed OS needs the BMC. The Beskar7Machine
// controller fails a machine whose host is in an Error it cannot wait out
// (hostWaitingForBMC), so an Error here would get a serving node replaced over
// a rotated BMC password; and once the BMC answered, the host would be put
// back at InUse, where its machine boots the inspector again. A failed run's
// message is also the reason its machine fails with.
func (r *PhysicalHostReconciler) setConnectionError(physicalHost *infrav1.PhysicalHost, msg string) {
	if hostStateHeld(physicalHost) {
		return
	}
	r.updateStatus(physicalHost, infrav1.StateError, false, msg)
}

// describeState names a host's state for an event note, including a host that has none yet.
func describeState(host *infrav1.PhysicalHost) string {
	if host.Status.State == "" {
		return "no state yet"
	}
	return "state " + host.Status.State
}
