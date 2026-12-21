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
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	internalmetrics "github.com/beskar7/beskar7/internal/metrics"
	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/cluster-api/util/conditions"
)

// adoptProvisionedClaim recognises a host that already reached Ready under its
// current claim and restores that state without waiting on the BMC (D-028).
//
// clusterctl move only Creates objects on the target and drops .status
// entirely (cmd/clusterctl/client/cluster/mover.go), so a moved host always
// lands at State "" with its Spec (including ConsumerRef) intact. Left alone,
// the claimed branch below reads that as a fresh claim and moves the host to
// InUse, and the Beskar7Machine that already held it to Ready boots the
// inspector again on hardware that is already serving (MOVE-1). State is
// derived here from Spec.ProviderID rather than mirrored across the move
// through an annotation: a mirror would reopen the SEC-12 route into status,
// and restoring it verbatim risks D-026 if the target's status schema has
// tightened since the source wrote it.
//
// Adopts only a host that is claimed and still at State "" or InUse — never
// Inspecting, Deploying, Ready or Error, which are driven by the annotation
// handlers and must not be second-guessed here — whose ConsumerRef resolves to
// a Beskar7Machine in this host's own namespace or in one its claim's pool
// grants (resolveConsumer, SEC-12) and whose
// Spec.ProviderID equals this host's own b7://<namespace>/<name> form. That
// form is produced only by handleReadyHost once this exact host reached
// Ready, so the match is proof the consumer already provisioned this host,
// not a guess. Idempotent: once adopted the host is inProvisioningSubState,
// so a second call finds State already outside {"", InUse} and does nothing.
func (r *PhysicalHostReconciler) adoptProvisionedClaim(ctx context.Context, logger logr.Logger, physicalHost *infrav1.PhysicalHost) {
	if physicalHost.Status.State != infrav1.StateNone && physicalHost.Status.State != infrav1.StateInUse {
		return
	}
	consumer, ok, err := resolveConsumer(ctx, claimReader{Reader: r.Client, hostPools: r.HostPools}, physicalHost)
	if err != nil {
		logger.Error(err, "Failed to resolve the consumer of the PhysicalHost for adoption")
		return
	}
	if !ok {
		return
	}

	b7machine := &infrav1.Beskar7Machine{}
	if err := r.Get(ctx, consumer.key, b7machine); err != nil {
		if !apierrors.IsNotFound(err) {
			logger.Error(err, "Failed to get consumer Beskar7Machine for adoption", "beskar7machine", consumer.key)
		}
		// NotFound is the ordinary case right after a move: the mover creates
		// PhysicalHost well before the Beskar7Machine that claims it. The
		// Beskar7Machine watch (SetupWithManager) re-queues this host the
		// moment it lands.
		return
	}

	if b7machine.Spec.ProviderID == "" || b7machine.Spec.ProviderID != providerID(physicalHost.Namespace, physicalHost.Name) {
		return
	}

	logger.Info("Adopting Ready: consumer already holds this host by ProviderID", "beskar7machine", consumer.key.Name)
	physicalHost.Status.State = infrav1.StateReady
	physicalHost.Status.Ready = true
	physicalHost.Status.ErrorMessage = ""
	if r.Recorder != nil {
		r.Recorder.Eventf(physicalHost, nil, corev1.EventTypeNormal, "AdoptedProvisionedClaim", "Adopt",
			"Adopted Ready: consumer %s already holds this host by ProviderID", consumer.key.Name)
	}
}

// applyRunAnnotations acts on the annotations through which the Beskar7Machine
// controller and the inspection handler drive a provisioning run: the
// inspection requests and the inspection report. It also mirrors the run's
// callback credentials from their Secret into status, with the bootstrap URL.
// The inspector's /provision-failed and /provisioned reports are applied at the
// top of reconcileNormal instead.
//
// reconcileNormal calls it once the BMC has answered, and also when it has
// not: before retryTransientRedfishFailure for a network-level outage, and
// before setConnectionError for a failure that needs a fix (credentials, TLS,
// a rejected certificate, a BMC with no system). Nothing here needs the BMC,
// and a claimed host keeps its provisioning state through any of those, so its
// run goes on. Left for the BMC, the host read no inspection report, so a
// machine whose inspection timeout ran out meanwhile failed with
// InspectionTimedOut on a host that went on to deploy, and a waiting
// inspect-complete left the machine Inspecting until a MachineHealthCheck
// replaced it.
//
// Calling it ahead of a connection failure relies on neither failure path
// overwriting a claimed host's provisioning state. A failure that wrote Error
// over the state a request had just produced would put the host back at InUse
// once the BMC answered, where its machine boots the inspector again.
func (r *PhysicalHostReconciler) applyRunAnnotations(ctx context.Context, logger logr.Logger, physicalHost *infrav1.PhysicalHost) {
	// Drop anything left over from a previous provisioning run before the
	// handlers below, so a host that is claimed again starts clean.
	//
	// Deliberately BEFORE the handlers, not after: they legitimately write
	// inspection state onto an unclaimed host (the Beskar7Machine controller
	// signals through annotations, and consumption is not gated on ConsumerRef).
	// Clearing afterwards would erase what they just wrote.
	if physicalHost.Spec.ConsumerRef == nil {
		r.clearProvisioningRunState(logger, physicalHost)
	}

	// Act on inspection-request annotation set by Beskar7Machine controller.
	// The Beskar7Machine controller writes only to PhysicalHost.Spec.Annotations (a spec
	// write via MergeFrom patch); we read it here and drive the Status transition ourselves,
	// keeping status ownership inside this controller.
	r.applyInspectionRequest(ctx, logger, physicalHost)

	// The callback credentials live only in the bootstrap-token Secret (D-029),
	// and the bootstrap URL is derived here: drop the annotations that used to
	// carry them, unread, and mirror the Secret into Status.Bootstrap for
	// operators.
	r.dropRetiredAnnotations(logger, physicalHost)
	r.mirrorBootstrapCredentials(ctx, logger, physicalHost)

	// Consume the inspection-result annotation (PR-5.2 / D-005): the inspection
	// HTTP handler stored the validated InspectionReport on a ConfigMap and
	// pointed at it via this annotation. We persist the report to Status, mark
	// HostInspectedCondition and InspectionPhase Complete, then delete the
	// ConfigMap and clear the annotation so we don't act on it twice.
	r.applyInspectionResultAnnotation(ctx, logger, physicalHost)
}

// clearProvisioningRunState drops the status that belongs to one provisioning
// run, so the host can be claimed again.
//
// Without this a PhysicalHost could only ever be provisioned once. The timeouts
// are measured as time.Since(InspectionTimestamp) and
// time.Since(DeployingTimestamp) by the Beskar7Machine controller, and both were
// only ever set (guarded by `== nil`) and never cleared. A host released after a
// successful provision therefore kept the timestamps of that run, and the next
// Beskar7Machine to claim it was marked terminally failed with
// InspectionTimedOut within seconds — before its host had even powered on.
//
// That broke every reuse path a bare-metal provider depends on: a
// MachineDeployment replacing a replica, rebuilding a cluster on the same
// hardware, and MachineHealthCheck remediation.
//
// Status.Bootstrap is deliberately NOT cleared here. It is not run-scoped in the
// way the timestamps are: it holds the bootstrap URL, the /boot handler's
// consume record (D-010) and a mirror of the bootstrap-token Secret, which
// follows the Secret rather than the claim. A released host's credentials
// stop authenticating without it: the callback server accepts them only while
// the host's claim names the machine they were minted for (D-029).
//
// Idempotent: safe to call on every reconcile of an unclaimed host.
func (r *PhysicalHostReconciler) clearProvisioningRunState(logger logr.Logger, physicalHost *infrav1.PhysicalHost) {
	if physicalHost.Status.InspectionTimestamp == nil &&
		physicalHost.Status.DeployingTimestamp == nil &&
		physicalHost.Status.InspectionPhase == "" &&
		conditions.Get(physicalHost, infrav1.InstalledOSBootedCondition) == nil {
		return
	}

	logger.Info("Clearing previous provisioning-run state from released host",
		"host", physicalHost.Name)

	physicalHost.Status.InspectionTimestamp = nil
	physicalHost.Status.DeployingTimestamp = nil
	physicalHost.Status.InspectionPhase = ""

	// HostInspected describes the run that just ended, not the host. Leaving it
	// True would tell the next consumer the box had already been inspected.
	setFalse(physicalHost, infrav1.HostInspectedCondition, infrav1.HostReleasedReason, "Host released; previous inspection no longer applies")
	// It describes the installed OS of the run that just ended.
	conditions.Delete(physicalHost, infrav1.InstalledOSBootedCondition)
}

// dropRetiredAnnotations removes the bootstrap-token, boot-nonce and
// bootstrap-url annotations on sight, without reading them. Releases before
// D-029 copied the hash and expiry the first two carried into Status.Bootstrap,
// which the callback server trusted, so anyone allowed to patch a PhysicalHost
// could mint a bearer token or boot nonce of their own (SEC-12). Releases
// before the third was retired copied its value into Status.Bootstrap.URL, so
// anyone with that patch right could put any URL in that field. Nothing in the
// manager writes any of them: one found on a host is a leftover from an older
// manager or a forgery, and either way it is never promoted. Reconcile removes
// them by key after its status patch (restoreConsumedAnnotations), like every
// other annotation a pass consumes.
func (r *PhysicalHostReconciler) dropRetiredAnnotations(logger logr.Logger, physicalHost *infrav1.PhysicalHost) {
	for _, key := range []string{BootstrapTokenAnnotation, BootNonceAnnotation, BootstrapURLAnnotation} {
		if _, ok := physicalHost.Annotations[key]; ok {
			// The value is never logged: it is not trusted, and not read.
			logger.Info("Removing a retired annotation without applying it; callback credentials come only from the bootstrap-token Secret and the bootstrap URL is derived from the manager's flag",
				"host", physicalHost.Name, "annotation", key)
			delete(physicalHost.Annotations, key)
		}
	}
}

// applyProvisionedRequestAnnotation acts on the ProvisionedRequestAnnotation: the
// inspector's /provisioned report, as the provisioned HTTP handler (its sole writer)
// stored it (D-015). Applying the report moves the host from Deploying to Ready, which
// is what lets the Beskar7Machine controller complete provisioning; that controller
// never writes PhysicalHost.Status (BUG-1 invariant).
//
// reconcileNormal calls it before it tries the BMC, which the report does not need,
// and right after applyProvisionFailedRequestAnnotation, so a failure report that is
// waiting as well is applied instead.
//
// The annotation counts only with the binding the handler wrote next to it (D-034):
// one that is not bound is removed, and nothing else happens. A report whose binding
// cannot be checked because the host's credentials cannot be read just now is left for
// the next pass. What becomes of a bound report depends on the host:
//
//   - Deploying, or claimed and in an Error about its BMC that overwrote the deployment
//     (deployInterruptedByBMCError): applied, and the annotation stays until a pass finds
//     the host Ready, so a status write that fails cannot lose the report and leave the
//     host Deploying for a deployment that was over. The inspector does not need the BMC
//     and finished deploying; dropped, the report would leave the host to go back to
//     InUse once the BMC answers, and its machine would boot the inspector again.
//     From an inspector of contract v5.2 or later (reportHandsOffFirstBoot) the host stays
//     Deploying instead, and waits for Beskar7 to power it on (startInstalledOSBoot); a repeat
//     changes nothing.
//   - Ready: cleared. Status shows the report, or this is a duplicate of it.
//   - Claimed, still Inspecting, and in possession of this run's inspection report
//     (inspectionReportReceived): kept, and applied once the host is Deploying. The
//     inspector deploys as soon as /bootstrap answers (contract §9.2) and does not wait
//     for the host, which goes to Deploying only once the Beskar7Machine has validated
//     the inspection report and sent inspect-complete: when the controllers were away
//     while a callback-only instance kept answering the inspector, the whole deployment
//     can finish first. A machine that rejects the hardware (HardwareRequirementsNotMet)
//     never sends inspect-complete, so a kept report is never applied over that verdict.
//   - Anything else is cleared without a transition: a released host (the claim the
//     report was about has ended, and the host cannot be claimed again before a pass
//     that clears it), a run that has failed (the failure stands, including one
//     reported while this report was waiting), a host that is InUse or in an Error about
//     its BMC that did not interrupt a deployment, and a report that came before this
//     run's inspection report, which is not about this run's deployment.
func (r *PhysicalHostReconciler) applyProvisionedRequestAnnotation(ctx context.Context, logger logr.Logger, physicalHost *infrav1.PhysicalHost) {
	val, present := physicalHost.Annotations[ProvisionedRequestAnnotation]
	if !present {
		// A binding with no signal next to it was not written by the handler.
		dropCallbackAnnotation(physicalHost, ProvisionedRequestAnnotation)
		return
	}
	if verifyCallbackAnnotation(ctx, r.bindingClaims(), logger, physicalHost, ProvisionedRequestAnnotation, "") != callbackBound {
		return
	}
	if val != "provisioned" {
		return
	}

	switch state := physicalHost.Status.State; {
	case physicalHost.Spec.ConsumerRef == nil:
		logger.Info("Provisioned annotation on a released host; clearing without transition",
			"host", physicalHost.Name, "state", state)
	case state == infrav1.StateDeploying && installedOSBootStarted(physicalHost):
		// Applied already: a repeat changes nothing, and the token cut is retried.
		r.startInstalledOSBoot(ctx, logger, physicalHost)
		return
	case (state == infrav1.StateDeploying || deployInterruptedByBMCError(physicalHost)) &&
		reportHandsOffFirstBoot(physicalHost.Status.InspectionReport):
		r.startInstalledOSBoot(ctx, logger, physicalHost)
		return
	case state == infrav1.StateDeploying || deployInterruptedByBMCError(physicalHost):
		logger.Info("Applying provisioned annotation: transitioning to Ready", "host", physicalHost.Name, "state", state)
		physicalHost.Status.State = infrav1.StateReady
		physicalHost.Status.Ready = true
		// Empty on a Deploying host. On one a BMC Error was written over it is the
		// BMC's message, which RedfishConnectionReady already reports.
		physicalHost.Status.ErrorMessage = ""
		return
	case state == infrav1.StateReady:
		logger.V(1).Info("Provisioned annotation on a Ready host; clearing", "host", physicalHost.Name)
	case state == infrav1.StateInspecting && inspectionReportReceived(physicalHost):
		logger.Info("Keeping provisioned annotation until the host is Deploying",
			"host", physicalHost.Name, "inspectionPhase", physicalHost.Status.InspectionPhase)
		return
	case provisioningRunFailed(physicalHost):
		logger.Info("Provisioned annotation on a host whose run has failed; clearing without transition",
			"host", physicalHost.Name, "errorMessage", physicalHost.Status.ErrorMessage)
	default:
		logger.Info("Provisioned annotation on host in unexpected state; clearing without transition",
			"host", physicalHost.Name, "state", state, "inspectionPhase", physicalHost.Status.InspectionPhase)
	}

	dropCallbackAnnotation(physicalHost, ProvisionedRequestAnnotation)
}

// applyProvisionFailedRequestAnnotation acts on the ProvisionFailedRequestAnnotation:
// the inspector's /provision-failed report, as the provision-failed HTTP handler (its
// sole writer) stored it, the sanitized failure reason (v4.1). Applying the report
// moves the host to StateError with that reason in Status.ErrorMessage. A claimed host
// keeps that Error until it is released (provisioningRunFailed), which is what lets
// the Beskar7Machine controller see the reason and fail with DeploymentFailed.
//
// reconcileNormal calls it before it tries the BMC, so a connection failure cannot
// get in first.
//
// The annotation counts only with the binding the handler wrote next to it (D-034):
// one that is not bound is removed, and nothing else happens. A report whose binding
// cannot be checked because the host's credentials cannot be read just now is left for
// the next pass. What becomes of a bound report depends on the host:
//
//   - Deploying, or claimed and in an Error about its BMC that overwrote the
//     deployment (deployInterruptedByBMCError): applied.
//   - Claimed, still Inspecting, and in possession of this run's inspection report
//     (inspectionReportReceived): kept, and applied once the host is Deploying. The
//     inspector starts Phase 2 as soon as it has posted the inspection report
//     (contract §9.2), so a fast failure — a target image URL that answers 404 —
//     reports before the Beskar7Machine has validated the inspection report and
//     sent inspect-complete. A machine that rejects the hardware
//     (HardwareRequirementsNotMet) never sends it, so a kept report is never applied
//     over that verdict.
//   - Anything else is cleared without a transition: a released host (the claim the
//     report was about has ended, and the host cannot be claimed again before a pass
//     that clears it), a host whose /provisioned report is applied and waits for its
//     first boot (installedOSBootStarted), a run that has already failed (the first failure stands), a
//     host that is InUse or Ready, an Error that did not interrupt a deployment, and
//     a report that came before this run's inspection report, which is not about
//     this run's deployment.
func (r *PhysicalHostReconciler) applyProvisionFailedRequestAnnotation(ctx context.Context, logger logr.Logger, physicalHost *infrav1.PhysicalHost) {
	val, ok := physicalHost.Annotations[ProvisionFailedRequestAnnotation]
	if !ok {
		// A binding with no signal next to it was not written by the handler.
		dropCallbackAnnotation(physicalHost, ProvisionFailedRequestAnnotation)
		return
	}
	if verifyCallbackAnnotation(ctx, r.bindingClaims(), logger, physicalHost, ProvisionFailedRequestAnnotation, "") != callbackBound {
		return
	}

	switch state := physicalHost.Status.State; {
	case physicalHost.Spec.ConsumerRef == nil:
		logger.Info("Provision-failed annotation on a released host; clearing without transition",
			"host", physicalHost.Name, "state", state)
	case installedOSBootStarted(physicalHost):
		logger.Info("Provision-failed annotation on a host whose provisioned report is applied; clearing without transition",
			"host", physicalHost.Name, "state", state)
	case state == infrav1.StateDeploying || deployInterruptedByBMCError(physicalHost):
		logger.Info("Applying provision-failed annotation: transitioning to Error",
			"host", physicalHost.Name, "state", state)
		// The handler stores the reason sanitized and prefixed. The prefix is
		// what keeps this Error on a claimed host, so a bound value that lacks
		// it gets it here.
		if !strings.HasPrefix(val, provisionFailedReasonPrefix) {
			val = sanitizeFailureReason(val)
		}
		physicalHost.Status.State = infrav1.StateError
		physicalHost.Status.Ready = false
		physicalHost.Status.ErrorMessage = val
	case state == infrav1.StateInspecting && inspectionReportReceived(physicalHost):
		logger.Info("Keeping provision-failed annotation until the host is Deploying",
			"host", physicalHost.Name, "inspectionPhase", physicalHost.Status.InspectionPhase)
		return
	case provisioningRunFailed(physicalHost):
		// Duplicate delivery, or a second report before the first was cleared.
		logger.V(1).Info("Provision-failed annotation on a host whose run already failed; clearing idempotently",
			"host", physicalHost.Name)
	default:
		logger.Info("Provision-failed annotation on host in unexpected state; clearing without transition",
			"host", physicalHost.Name, "state", state, "inspectionPhase", physicalHost.Status.InspectionPhase)
	}

	dropCallbackAnnotation(physicalHost, ProvisionFailedRequestAnnotation)
}

// applyCleaningRequest records a changed spec.cleaning.request and, on a held host, starts one new cleaning run. It
// reports whether it started one, which boots on the next pass.
func (r *PhysicalHostReconciler) applyCleaningRequest(ctx context.Context, logger logr.Logger, host *infrav1.PhysicalHost) (bool, error) {
	request := host.CleaningRequest()
	if request == host.ObservedCleaningRequest() {
		return false, nil
	}
	base := host.DeepCopy()
	host.SetObservedCleaningRequest(request)
	if request == "" {
		logger.Info("Recorded a cleared spec.cleaning.request")
		return false, nil
	}
	if blocker := cleaningRequestBlocker(host); blocker != "" {
		logger.Info("Ignoring spec.cleaning.request", "request", request, "reason", blocker, "state", host.Status.State)
		r.event(host, corev1.EventTypeWarning, eventCleaningRequestIgnored,
			fmt.Sprintf("Ignored spec.cleaning.request %q: %s (%s)", request, blocker, describeState(host)))
		return false, nil
	}
	enterCleaning(host)
	if err := r.saveBootClock(ctx, host, base); err != nil {
		return false, fmt.Errorf("save the new cleaning run: %w", err)
	}
	logger.Info("Retrying the cleaning run as requested by spec.cleaning.request", "request", request)
	r.event(host, corev1.EventTypeNormal, eventCleaningStarted,
		fmt.Sprintf("Cleaning retried by spec.cleaning.request %q", request))
	return true, nil
}

// applyCleanedRequestAnnotation marks HostCleaned True for a bound /cleaned report on a booted run.
func (r *PhysicalHostReconciler) applyCleanedRequestAnnotation(ctx context.Context, logger logr.Logger, host *infrav1.PhysicalHost) {
	val, present := host.Annotations[CleanedRequestAnnotation]
	if !present {
		dropCallbackAnnotation(host, CleanedRequestAnnotation)
		return
	}
	if r.verifyCleaningReport(ctx, logger, host, CleanedRequestAnnotation) != callbackBound {
		return
	}
	dropCallbackAnnotation(host, CleanedRequestAnnotation)
	if val != cleanedRequestValue || host.CleaningStartedAt() == nil {
		logger.Info("Ignoring a cleaned report the host's cleaning run cannot have sent",
			"booted", host.CleaningStartedAt() != nil)
		return
	}
	logger.Info("Inspector reported the disks wiped")
	setTrue(host, infrav1.HostCleanedCondition, infrav1.HostCleanedReason)
}

// applyCleanFailedRequestAnnotation fails a booted run on a bound /clean-failed report.
func (r *PhysicalHostReconciler) applyCleanFailedRequestAnnotation(ctx context.Context, logger logr.Logger, host *infrav1.PhysicalHost) {
	val, present := host.Annotations[CleanFailedRequestAnnotation]
	if !present {
		dropCallbackAnnotation(host, CleanFailedRequestAnnotation)
		return
	}
	if r.verifyCleaningReport(ctx, logger, host, CleanFailedRequestAnnotation) != callbackBound {
		return
	}
	dropCallbackAnnotation(host, CleanFailedRequestAnnotation)
	if host.CleaningStartedAt() == nil || conditions.IsTrue(host, infrav1.HostCleanedCondition) {
		logger.Info("Ignoring a clean-failed report the host's cleaning run cannot have sent")
		return
	}
	if !strings.HasPrefix(val, cleanFailedReasonPrefix) {
		val = sanitizeReportedReason(val, cleanFailedReasonPrefix)
	}
	r.failCleaning(ctx, logger, host, cleaningFailure{
		Reason:  infrav1.CleaningFailedReason,
		Message: val,
		Outcome: internalmetrics.CleaningOutcomeFailed,
	})
}

// verifyCleaningReport checks a cleaning report annotation against the host's cleaning credentials.
func (r *PhysicalHostReconciler) verifyCleaningReport(ctx context.Context, logger logr.Logger, host *infrav1.PhysicalHost, key string) callbackVerdict {
	creds, err := boundCleaningCredentials(ctx, r.bindingReader(), host)
	return checkCallbackAnnotation(callbackCheck{Logger: logger, Host: host, Key: key, Creds: creds, CredsErr: err})
}

// verifyInspectionResult checks the inspection-result annotation against the
// onboarding run's credentials on an unclaimed host with a run ID, and the
// claim's otherwise. It does not ask whether the run is still booting: a report
// the handler accepted stays bound to its run after the run ends.
func (r *PhysicalHostReconciler) verifyInspectionResult(ctx context.Context, logger logr.Logger, host *infrav1.PhysicalHost, digest string) callbackVerdict {
	if !reportFromOnboardingRun(host) {
		return verifyCallbackAnnotation(ctx, r.bindingClaims(), logger, host, InspectionResultAnnotation, digest)
	}
	creds, err := inspectRunCredentials(ctx, r.bindingReader(), host)
	switch {
	case err != nil:
	case host.OnboardingPhase() == infrav1.InspectionPhaseComplete:
		// One report per run: until the BMC lets the run close, its credentials are still in the Secret.
		err = errInspectRunComplete
	case inspectReportTooLate(creds, time.Now()):
		err = errInspectReportTooLate
	}
	return checkCallbackAnnotation(callbackCheck{
		Logger:   logger,
		Host:     host,
		Key:      InspectionResultAnnotation,
		Digest:   digest,
		Creds:    creds,
		CredsErr: err,
	})
}

// applyInspectionRequest reads the InspectionRequestAnnotation and, when present, drives
// Status.State and Status.InspectionPhase accordingly, then removes the annotation, and
// the binding next to it, so it is not acted on twice.
//
// The request counts only with the binding the Beskar7Machine controller wrote next to
// it (D-037, the scheme of D-034): without that, anyone allowed to patch PhysicalHosts
// could record an inspection timeout, which fails the run at once, or send
// inspect-complete, which takes the host to Deploying and ends in DeploymentTimedOut.
// One that is not bound is removed, and nothing else happens: not even the log names
// its value. A request whose binding cannot be checked because the host's credentials
// cannot be read just now is left for the next pass.
//
// inspect starts an inspection only on a host that is InUse. On a host in any other
// state it is removed and nothing else changes (state, phase, timestamps, report), so a
// duplicate never takes an Inspecting or Deploying host back to the start of its run.
func (r *PhysicalHostReconciler) applyInspectionRequest(ctx context.Context, logger logr.Logger, physicalHost *infrav1.PhysicalHost) {
	ann, present := physicalHost.Annotations[InspectionRequestAnnotation]
	if !present {
		// A binding with no request next to it was not written by the machine controller.
		dropCallbackAnnotation(physicalHost, InspectionRequestAnnotation)
		return
	}
	if verifyCallbackAnnotation(ctx, r.bindingClaims(), logger, physicalHost, InspectionRequestAnnotation, "") != callbackBound {
		return
	}

	// A failed run's Error ends only when the host is released
	// (provisioningRunFailed), so no request may start another step of the run.
	// The Beskar7Machine sends inspect-complete again whenever it reads the host
	// before its first one has been applied, and with an inspector that fails
	// fast that second request can land after the report has moved the host to
	// Error. Applied, it would put the host back in Deploying, and the machine
	// would wait out the deployment timeout instead of failing with
	// DeploymentFailed.
	if provisioningRunFailed(physicalHost) {
		logger.Info("Ignoring inspection-request annotation: the host's provisioning run has failed", "value", ann)
		dropCallbackAnnotation(physicalHost, InspectionRequestAnnotation)
		return
	}

	// A claimed host that is Ready has been provisioned, and its run has no step
	// left for a request to start. The same second inspect-complete reaches such
	// a host when it kept the inspector's /provisioned report while Inspecting:
	// the report is applied in the pass after the host goes to Deploying.
	// Applied, a request would take a provisioned host back into its run
	// (inspect-complete to Deploying, inspect to Inspecting, timeout to Error),
	// and its machine would stop reporting it provisioned.
	if physicalHost.Spec.ConsumerRef != nil && physicalHost.Status.State == infrav1.StateReady {
		logger.Info("Ignoring inspection-request annotation: the host has been provisioned", "value", ann)
		dropCallbackAnnotation(physicalHost, InspectionRequestAnnotation)
		return
	}

	switch ann {
	case "inspect":
		// An inspection starts from InUse, the state a claimed host is in when its
		// machine boots it, and the machine sends the request only to a host it has
		// read there. A host in any other state has already acted on the request, or
		// has left the run. The request is dropped and nothing else changes: a
		// second one applied here would set InspectionPhase back to Booting over the
		// report the host has received, and the machine, which validated the report
		// and is sending inspect-complete, would find the inspection no longer
		// complete and wait for a report that already came, until InspectionTimedOut.
		// The same request reaches an Inspecting host in the window between the pass
		// that applied it and the pass that removes it (Reconcile removes it after
		// its status patch), and a machine that read the host before the first
		// request was applied sends another.
		//
		// A host in an Error about its BMC is dropped the same way. Its machine
		// waits for the BMC (hostWaitingForBMC) and sends the request again once the
		// host is back at InUse, without restarting the host it has booted for this
		// claim (bootedForClaim).
		if physicalHost.Status.State != infrav1.StateInUse {
			logger.Info("Ignoring inspection-request annotation: an inspection starts only on a host that is InUse",
				"value", ann, "state", physicalHost.Status.State)
			dropCallbackAnnotation(physicalHost, InspectionRequestAnnotation)
			return
		}
		logger.Info("Applying inspection-request annotation: starting inspection")
		if physicalHost.Status.InspectionTimestamp == nil {
			t := metav1.Now()
			physicalHost.Status.InspectionTimestamp = &t
		}
		physicalHost.Status.State = infrav1.StateInspecting
		// A host can be InUse with this run's report already in: the inspector
		// does not need the BMC, so one booted just before an outage posts its
		// report while the host sits in Error, and the request dropped there is
		// sent again once the host is back at InUse. Booting would wipe the report
		// and leave the machine waiting for one that has come. A released host
		// starts its next claim without a phase (clearProvisioningRunState), so
		// Complete here is always this run's.
		if physicalHost.Status.InspectionPhase != infrav1.InspectionPhaseComplete {
			physicalHost.Status.InspectionPhase = infrav1.InspectionPhaseBooting
		}

	case "inspect-complete":
		// D-015: inspection-complete transitions to StateDeploying (not StateReady).
		// StateReady is now reached only after the provisioned callback signals that
		// the OS image has been written and the host has rebooted successfully.
		logger.Info("Applying inspection-request annotation: transitioning to Deploying")
		physicalHost.Status.State = infrav1.StateDeploying
		physicalHost.Status.InspectionPhase = infrav1.InspectionPhaseComplete
		setTrue(physicalHost, infrav1.HostInspectedCondition, infrav1.HostInspectedReason)
		// Record when Deploying started so Beskar7Machine can enforce the deploy timeout.
		if physicalHost.Status.DeployingTimestamp == nil {
			t := metav1.Now()
			physicalHost.Status.DeployingTimestamp = &t
		}

	case "timeout":
		// Terminal for the run: a claimed host keeps this Error until it is
		// released (provisioningRunFailed).
		logger.Info("Applying inspection-request annotation: recording inspection timeout")
		physicalHost.Status.InspectionPhase = infrav1.InspectionPhaseTimeout
		physicalHost.Status.State = infrav1.StateError
		physicalHost.Status.Ready = false
		physicalHost.Status.ErrorMessage = inspectionTimedOutMessage

	default:
		logger.Info("Unknown inspection-request annotation value, ignoring", "value", ann)
	}

	// Remove the annotation so we don't act on it again. The deferred patch persists this.
	dropCallbackAnnotation(physicalHost, InspectionRequestAnnotation)
}

// applyInspectionResultAnnotation reads the InspectionResultAnnotation, fetches
// the referenced ConfigMap, decodes the JSON-encoded InspectionReport, and
// persists it to Status. Then transitions Status.InspectionPhase to Complete,
// marks HostInspectedCondition true, and best-effort deletes the ConfigMap and
// clears the annotation so the result is consumed exactly once (D-005).
//
// The annotation counts only with the binding the inspection handler wrote next
// to it (D-034), and the binding covers the report: it is checked against the
// digest of the report.json read here, the very bytes decoded below, so a
// ConfigMap rewritten after the handler bound it is ignored. An annotation that
// is not bound is removed and does nothing else; in particular its ConfigMap is
// left alone, because the name is the annotation's to choose, and the one-shot
// deletion below must not be a way to delete any ConfigMap in the namespace.
//
// Errors fetching/decoding the ConfigMap are logged but not returned: the
// reconcile's deferred patch still proceeds. The annotation is cleared only
// after a successful read, so a missing or malformed ConfigMap doesn't strand
// the state machine — the inspector can re-POST and replace it.
func (r *PhysicalHostReconciler) applyInspectionResultAnnotation(ctx context.Context, logger logr.Logger, physicalHost *infrav1.PhysicalHost) {
	cmName, present := physicalHost.Annotations[InspectionResultAnnotation]
	if !present {
		// A binding with no signal next to it was not written by the handler.
		dropCallbackAnnotation(physicalHost, InspectionResultAnnotation)
		return
	}

	cm := &corev1.ConfigMap{}
	cmKey := types.NamespacedName{Namespace: physicalHost.Namespace, Name: cmName}
	if err := r.Get(ctx, cmKey, cm); err != nil {
		if apierrors.IsNotFound(err) {
			// The handler created an annotation but the ConfigMap is gone (deleted
			// by GC or out-of-band cleanup). Clear the annotation so we stop
			// trying to consume it; the inspector can re-POST.
			logger.Info("Inspection-result ConfigMap not found; clearing annotation",
				"configmap", cmName)
			dropCallbackAnnotation(physicalHost, InspectionResultAnnotation)
			return
		}
		logger.Error(err, "Failed to fetch inspection-result ConfigMap; will retry on next reconcile",
			"configmap", cmName)
		return
	}

	raw, ok := cm.Data[inspectionResultDataKey]
	if !ok {
		// The handler always stores report.json, so there is nothing here a
		// binding could cover. Not deleted: until the binding has been checked
		// the ConfigMap is only something the annotation names.
		logger.Info("Inspection-result ConfigMap missing report.json; clearing annotation", "configmap", cmName)
		dropCallbackAnnotation(physicalHost, InspectionResultAnnotation)
		return
	}
	if r.verifyInspectionResult(ctx, logger, physicalHost, contentDigest(raw)) != callbackBound {
		return
	}

	report := &infrav1.InspectionReport{}
	if err := json.Unmarshal([]byte(raw), report); err != nil {
		logger.Error(err, "Failed to decode inspection report from ConfigMap; deleting bad ConfigMap",
			"configmap", cmName)
		_ = r.Delete(ctx, cm)
		dropCallbackAnnotation(physicalHost, InspectionResultAnnotation)
		return
	}
	// A report stored by an older manager may carry a value the status schema refuses; the binding covers raw, not this.
	report.ContractVersion = recordableContractVersion(report.ContractVersion)

	// Persist to Status. This is the SOLE place Status.InspectionReport is
	// set by the controller (D-005); enterCleaning clears it at every wipe.
	// An onboarding run's report leaves the claim's phase and HostInspected alone.
	if reportFromOnboardingRun(physicalHost) {
		applyOnboardingReport(physicalHost, report)
	} else {
		physicalHost.Status.InspectionReport = report
		physicalHost.Status.InspectionPhase = infrav1.InspectionPhaseComplete
		setTrue(physicalHost, infrav1.HostInspectedCondition, infrav1.HostInspectedReason)
	}
	logger.Info("Applied inspection report to Status.InspectionReport", "host", physicalHost.Name)

	// One-shot consumption: delete the ConfigMap and clear the annotation.
	// Errors deleting the ConfigMap are logged at V(1); the OwnerReference
	// already guarantees GC if the host is later deleted.
	if err := r.Delete(ctx, cm); err != nil && !apierrors.IsNotFound(err) {
		logger.V(1).Info("Failed to delete inspection-result ConfigMap (will be retried by GC)",
			"configmap", cmName, "err", err.Error())
	}
	dropCallbackAnnotation(physicalHost, InspectionResultAnnotation)
}
