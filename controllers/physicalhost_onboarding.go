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
	"errors"
	"fmt"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/uuid"
	"sigs.k8s.io/cluster-api/util/conditions"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	internalredfish "github.com/beskar7/beskar7/internal/redfish"
)

// Onboarding run of an unclaimed host: Available -> Onboarding -> Available.

const (
	eventOnboardingStarted  = "OnboardingStarted"
	eventOnboardingBooted   = "OnboardingBooted"
	eventOnboardingFinished = "OnboardingFinished"
	eventOnboardingTimedOut = "OnboardingTimedOut"
	eventOnboardingFailed   = "OnboardingFailed"

	eventOnboardingRequestIgnored = "OnboardingRequestIgnored"
	// eventOnboardingWaiting marks a host that wants a run and waits for a free slot under the cap.
	eventOnboardingWaiting = "OnboardingWaiting"

	// eventActionOnboard is the action of every onboarding event.
	eventActionOnboard = "Onboard"

	// onboardingPollInterval is how often a booted onboarding run is looked at.
	onboardingPollInterval = 30 * time.Second
	// onboardingIdleRequeue is how often a host is looked at once its run has ended.
	onboardingIdleRequeue = 5 * time.Minute

	onboardingPendingMessage  = "Waiting to boot the inspector in inspect mode"
	onboardingBootingMessage  = "Booted the inspector in inspect mode"
	onboardingReportMessage   = "Applied the inspector's report"
	onboardingClaimedMessage  = "The host was claimed during the run"
	onboardingCanceledMessage = "spec.inspection was removed during the run"
)

// onboardingRequested reports whether host has a spec.inspection.request it has not acted on yet.
func onboardingRequested(host *infrav1.PhysicalHost) bool {
	request := host.InspectionRequest()
	return request != "" && request != host.ObservedInspectionRequest()
}

// autoOnboardingDue reports whether host has policy OnRegistration and no onboarding run in status.inspection.runID.
func autoOnboardingDue(host *infrav1.PhysicalHost) bool {
	return host.OnboardingPolicy() == infrav1.OnboardingPolicyOnRegistration && host.InspectionRunID() == ""
}

// awaitsOnboardingReport reports whether host has policy OnRegistration and no applied onboarding report.
func awaitsOnboardingReport(host *infrav1.PhysicalHost) bool {
	return host.OnboardingPolicy() == infrav1.OnboardingPolicyOnRegistration &&
		!conditions.IsTrue(host, infrav1.HardwareInventoriedCondition)
}

// mayStartOnboarding reports whether host starts a run now: Available, unclaimed, not deleted, and requested or due.
func mayStartOnboarding(host *infrav1.PhysicalHost) bool {
	return host.DeletionTimestamp.IsZero() && host.Spec.ConsumerRef == nil &&
		host.Status.State == infrav1.StateAvailable && (onboardingRequested(host) || autoOnboardingDue(host))
}

// onboardingBlocker returns why a new request cannot start a run on host, or "" when it may.
func onboardingBlocker(host *infrav1.PhysicalHost) string {
	switch {
	case !host.DeletionTimestamp.IsZero():
		return "the host is being deleted"
	case host.Spec.ConsumerRef != nil:
		return "the host is claimed"
	case host.Status.State == infrav1.StateOnboarding:
		return "an onboarding run is in progress"
	case host.Status.State == infrav1.StateCleaning || cleaningHeld(host):
		return "the host is being cleaned"
	default:
		return ""
	}
}

// ignoreInspectionRequest records a new request a host cannot act on now, so it never starts a run later.
func (r *PhysicalHostReconciler) ignoreInspectionRequest(logger logr.Logger, host *infrav1.PhysicalHost) {
	if !onboardingRequested(host) {
		return
	}
	blocker := onboardingBlocker(host)
	if blocker == "" {
		return
	}
	request := host.InspectionRequest()
	host.SetObservedInspectionRequest(request)
	host.Status.Inspection.Message = "Ignored spec.inspection.request: " + blocker
	logger.Info("Ignoring spec.inspection.request", "request", request, "reason", blocker, "state", host.Status.State)
	r.onboardingEvent(host, corev1.EventTypeWarning, eventOnboardingRequestIgnored,
		fmt.Sprintf("Ignored spec.inspection.request %q: %s (%s)", request, blocker, describeState(host)))
}

// onboardingEvent records an onboarding event when the reconciler has a recorder.
func (r *PhysicalHostReconciler) onboardingEvent(host *infrav1.PhysicalHost, eventType, reason, message string) {
	if r.Recorder == nil {
		return
	}
	r.Recorder.Eventf(host, nil, eventType, reason, eventActionOnboard, "%s", message)
}

// syncInventoryCondition removes HardwareInventoried from a host without spec.inspection, unless a run is still on.
func syncInventoryCondition(host *infrav1.PhysicalHost) {
	if host.Spec.Inspection == nil && host.Status.State != infrav1.StateOnboarding {
		conditions.Delete(host, infrav1.HardwareInventoriedCondition)
	}
}

// markOnboardingStarted puts host at the start of the run runID, before anything is booted.
func markOnboardingStarted(host *infrav1.PhysicalHost, runID string) {
	host.Status.State = infrav1.StateOnboarding
	host.Status.Ready = false
	host.Status.ErrorMessage = ""
	status := host.EnsureInspectionStatus()
	status.Phase = infrav1.InspectionPhasePending
	status.ObservedRequest = host.InspectionRequest()
	status.RunID = runID
	status.StartedAt = nil
	status.CompletedAt = nil
	status.Message = onboardingPendingMessage
	setFalse(host, infrav1.HardwareInventoriedCondition, infrav1.OnboardingInProgressReason, onboardingPendingMessage)
	startBootClock(host)
	setFalse(host, infrav1.HostAvailableCondition, infrav1.OnboardingInProgressReason,
		"Inspecting the host before it is Available again")
}

// enterOnboarding starts a run on an Available host. The status write is checked
// against a live read under an optimistic lock, which the claim patch takes as
// well, so a host is never both claimed and Onboarding.
func (r *PhysicalHostReconciler) enterOnboarding(ctx context.Context, logger logr.Logger, host *infrav1.PhysicalHost) (ctrl.Result, error) {
	live := &infrav1.PhysicalHost{}
	key := types.NamespacedName{Namespace: host.Namespace, Name: host.Name}
	if err := r.bindingReader().Get(ctx, key, live); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, fmt.Errorf("read the PhysicalHost before starting an onboarding run: %w", err)
	}
	if !mayStartOnboarding(live) {
		logger.V(1).Info("The API server's host cannot start an onboarding run yet; retrying", "state", live.Status.State)
		return ctrl.Result{RequeueAfter: requeueShortly}, nil
	}
	if hasBootHook(live) {
		// The cache has not seen the hook yet; the next pass leaves the host waiting for it.
		return ctrl.Result{RequeueAfter: requeueShortly}, nil
	}
	runID := string(uuid.NewUUID())
	base := live.DeepCopy()
	markOnboardingStarted(live, runID)
	if err := r.Status().Patch(ctx, live, optimisticMergeFrom(base)); err != nil {
		if apierrors.IsConflict(err) {
			return ctrl.Result{RequeueAfter: requeueShortly}, nil
		}
		return ctrl.Result{}, fmt.Errorf("record the onboarding run: %w", err)
	}
	markOnboardingStarted(host, runID)
	logger.Info("Starting an onboarding run", "runID", runID)
	r.onboardingEvent(host, corev1.EventTypeNormal, eventOnboardingStarted, "Starting an onboarding run")
	return ctrl.Result{RequeueAfter: requeueShortly}, nil
}

// abandonOnboardingOnClaim ends the run of a host claimed while Onboarding, with no power action.
func (r *PhysicalHostReconciler) abandonOnboardingOnClaim(ctx context.Context, logger logr.Logger, host *infrav1.PhysicalHost) {
	if host.Spec.ConsumerRef == nil || host.Status.State != infrav1.StateOnboarding {
		return
	}
	phase := host.OnboardingPhase()
	if phase == infrav1.InspectionPhasePending || phase == infrav1.InspectionPhaseBooting {
		markOnboardingEnded(host, infrav1.InspectionPhaseFailed, onboardingClaimedMessage)
		setFalse(host, infrav1.HardwareInventoriedCondition, infrav1.OnboardingFailedReason, onboardingClaimedMessage)
	}
	if err := r.retireInspectCredentials(ctx, logger, host); err != nil {
		logger.Error(err, "Failed to retire the credentials of an onboarding run the host was claimed during")
	}
	logger.Info("Host claimed during its onboarding run; leaving it to its claim")
}

// reconcileOnboarding advances an Onboarding host whose BMC answered.
func (r *PhysicalHostReconciler) reconcileOnboarding(ctx context.Context, pass hostRunPass) (ctrl.Result, error) {
	host := pass.Host
	if host.InspectionImageURL() == "" {
		return r.cancelOnboarding(ctx, pass)
	}
	switch host.OnboardingPhase() {
	case infrav1.InspectionPhaseComplete:
		return r.finishOnboarding(ctx, pass)
	case infrav1.InspectionPhaseBooting:
		if host.OnboardingStartedAt() == nil {
			return r.powerOnForOnboarding(ctx, pass)
		}
		return r.watchOnboardingRun(ctx, pass)
	case infrav1.InspectionPhasePending, "":
		return r.bootOnboardingRun(ctx, pass)
	default:
		// Timeout or Failed with the host still Onboarding: only the state is left to move.
		leaveOnboarding(host)
		return ctrl.Result{RequeueAfter: onboardingIdleRequeue}, nil
	}
}

// bootOnboardingRun mints the run's credentials and records the run as Booting, which opens /boot to it.
func (r *PhysicalHostReconciler) bootOnboardingRun(ctx context.Context, pass hostRunPass) (ctrl.Result, error) {
	host := pass.Host
	wait, err := r.bootHoldWait(ctx, pass, onboardingBootHold)
	if err != nil || wait > 0 {
		return ctrl.Result{RequeueAfter: wait}, err
	}
	creds, err := r.mintInspectCredentials(ctx, host, host.InspectionRunID())
	if errors.Is(err, errOnboardingClaimedHost) {
		return ctrl.Result{RequeueAfter: requeueShortly}, nil
	}
	if errors.Is(err, errBootstrapSecretNotOwned) || errors.Is(err, errOnboardingNoRunID) {
		return r.failOnboarding(ctx, pass, fmt.Sprintf("Cannot mint the run's credentials: %v", err))
	}
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("mint the onboarding run's credentials: %w", err)
	}
	setBootstrapMirror(host, creds)
	status := host.EnsureInspectionStatus()
	status.Phase = infrav1.InspectionPhaseBooting
	status.StartedAt = nil
	return ctrl.Result{RequeueAfter: requeueShortly}, nil
}

// powerOnForOnboarding sets a one-time PXE boot and powers the host on into the inspector.
func (r *PhysicalHostReconciler) powerOnForOnboarding(ctx context.Context, pass hostRunPass) (ctrl.Result, error) {
	host, logger := pass.Host, pass.Logger
	wait, err := r.bootHoldWait(ctx, pass, onboardingBootHold)
	if err != nil || wait > 0 {
		return ctrl.Result{RequeueAfter: wait}, err
	}
	// Mint again: the nonce may have expired since the run was recorded as Booting.
	creds, err := r.mintInspectCredentials(ctx, host, host.InspectionRunID())
	if errors.Is(err, errOnboardingClaimedHost) {
		// A claim landed after this pass read the host; the next pass hands the host to it.
		return ctrl.Result{RequeueAfter: requeueShortly}, nil
	}
	if errors.Is(err, errBootstrapSecretNotOwned) {
		return r.failOnboarding(ctx, pass, fmt.Sprintf("Cannot mint the run's credentials: %v", err))
	}
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("mint the onboarding run's credentials: %w", err)
	}
	setBootstrapMirror(host, creds)
	if err := pass.Redfish.SetBootSourcePXE(ctx); err != nil {
		if internalredfish.IsTransientConnectionError(err) {
			return r.retryOnboardingBoot(ctx, pass, err)
		}
		return r.failOnboarding(ctx, pass, fmt.Sprintf("Cannot set a one-time PXE boot: %v", err))
	}
	if err := r.powerOnForRun(ctx, pass); err != nil {
		// A passing BMC fault keeps the run Booting; the next pass boots it again.
		if internalredfish.IsTransientConnectionError(err) {
			return r.retryOnboardingBoot(ctx, pass, err)
		}
		// The BMC may have acted despite the error, and the boot override is set.
		if offErr := r.powerOffAfterRun(ctx, pass); offErr != nil {
			logger.Info("Could not force the host off after a failed power-on; continuing", "err", offErr.Error())
		}
		return r.failOnboarding(ctx, pass, err.Error())
	}
	now := metav1.Now()
	status := host.EnsureInspectionStatus()
	status.StartedAt = &now
	status.Message = onboardingBootingMessage
	markInspectorBooted(host)
	setFalse(host, infrav1.HardwareInventoriedCondition, infrav1.OnboardingInProgressReason, onboardingBootingMessage)
	logger.Info("Booted the onboarding run", "runID", host.InspectionRunID())
	r.onboardingEvent(host, corev1.EventTypeNormal, eventOnboardingBooted, onboardingBootingMessage)
	return ctrl.Result{RequeueAfter: onboardingPollInterval}, nil
}

// retryOnboardingBoot retries a boot the BMC refused with a transient error, until the onboarding timeout
// has passed on the run's boot clock; then it ends the run as Timeout.
func (r *PhysicalHostReconciler) retryOnboardingBoot(ctx context.Context, pass hostRunPass, bootErr error) (ctrl.Result, error) {
	host, logger := pass.Host, pass.Logger
	timeout := r.onboardingTimeout()
	if !bootTimedOut(host, bootErr, timeout) {
		return r.retryTransientRedfishFailure(logger, host, bootErr), nil
	}
	r.powerOffAfterRefusedBoot(ctx, pass)
	if err := r.retireInspectCredentials(ctx, logger, host); err != nil {
		return ctrl.Result{}, err
	}
	msg := endBootClock(host, bootErr, timeout)
	markOnboardingEnded(host, infrav1.InspectionPhaseTimeout, msg)
	setFalse(host, infrav1.HardwareInventoriedCondition, infrav1.OnboardingTimedOutReason, "%s", msg)
	setFalse(host, infrav1.RedfishConnectionReadyCondition, infrav1.BMCUnreachableReason,
		"BMC unreachable (%s)", describeBootFailure(bootErr))
	leaveOnboarding(host)
	logger.Info("Onboarding run timed out before the boot went through; host is Available",
		"timeout", timeout, "cause", bootErr.Error())
	r.onboardingEvent(host, corev1.EventTypeWarning, eventOnboardingTimedOut, msg)
	return ctrl.Result{RequeueAfter: onboardingIdleRequeue}, nil
}

// watchOnboardingRun ends a booted run that has not reported within the onboarding timeout.
func (r *PhysicalHostReconciler) watchOnboardingRun(ctx context.Context, pass hostRunPass) (ctrl.Result, error) {
	timeout := r.onboardingTimeout()
	elapsed := time.Since(pass.Host.OnboardingStartedAt().Time)
	if elapsed < timeout {
		return ctrl.Result{RequeueAfter: min(onboardingPollInterval, timeout-elapsed)}, nil
	}
	// A report that could not be checked yet is applied before the run's credentials are removed.
	if _, pending := pass.Host.Annotations[InspectionResultAnnotation]; pending {
		return ctrl.Result{RequeueAfter: requeueShortly}, nil
	}
	return r.timeoutOnboarding(ctx, pass, timeout)
}

// timeoutOnboarding forces the host off and makes it Available without a report.
func (r *PhysicalHostReconciler) timeoutOnboarding(ctx context.Context, pass hostRunPass, timeout time.Duration) (ctrl.Result, error) {
	if err := r.closeOnboardingRun(ctx, pass); err != nil {
		return ctrl.Result{}, err
	}
	host := pass.Host
	msg := fmt.Sprintf("The inspector did not report within %s; it may be older than contract v4.5, "+
		"which has no inspect mode", timeout)
	markOnboardingEnded(host, infrav1.InspectionPhaseTimeout, msg)
	setFalse(host, infrav1.HardwareInventoriedCondition, infrav1.OnboardingTimedOutReason, "%s", msg)
	leaveOnboarding(host)
	pass.Logger.Info("Onboarding run timed out; host is Available", "timeout", timeout)
	r.onboardingEvent(host, corev1.EventTypeWarning, eventOnboardingTimedOut, msg)
	return ctrl.Result{RequeueAfter: onboardingIdleRequeue}, nil
}

// finishOnboarding forces the host off after its report was applied and makes it Available.
func (r *PhysicalHostReconciler) finishOnboarding(ctx context.Context, pass hostRunPass) (ctrl.Result, error) {
	if err := r.closeOnboardingRun(ctx, pass); err != nil {
		return ctrl.Result{}, err
	}
	leaveOnboarding(pass.Host)
	pass.Logger.Info("Onboarding run reported; host is Available")
	r.onboardingEvent(pass.Host, corev1.EventTypeNormal, eventOnboardingFinished, "Hardware inventoried; host is Available")
	return ctrl.Result{RequeueAfter: onboardingIdleRequeue}, nil
}

// cancelOnboarding ends a run whose spec.inspection was removed and makes the host Available.
func (r *PhysicalHostReconciler) cancelOnboarding(ctx context.Context, pass hostRunPass) (ctrl.Result, error) {
	if err := r.closeOnboardingRun(ctx, pass); err != nil {
		return ctrl.Result{}, err
	}
	host := pass.Host
	if host.OnboardingPhase() != infrav1.InspectionPhaseComplete {
		markOnboardingEnded(host, infrav1.InspectionPhaseFailed, onboardingCanceledMessage)
	}
	conditions.Delete(host, infrav1.HardwareInventoriedCondition)
	leaveOnboarding(host)
	pass.Logger.Info("spec.inspection removed; ended the onboarding run")
	r.onboardingEvent(host, corev1.EventTypeWarning, eventOnboardingFailed, onboardingCanceledMessage)
	return ctrl.Result{RequeueAfter: onboardingIdleRequeue}, nil
}

// failOnboarding ends a run the controller could not boot and makes the host Available.
func (r *PhysicalHostReconciler) failOnboarding(ctx context.Context, pass hostRunPass, msg string) (ctrl.Result, error) {
	host := pass.Host
	if err := r.retireInspectCredentials(ctx, pass.Logger, host); err != nil {
		return ctrl.Result{}, err
	}
	markOnboardingEnded(host, infrav1.InspectionPhaseFailed, msg)
	setFalse(host, infrav1.HardwareInventoriedCondition, infrav1.OnboardingFailedReason, "%s", msg)
	leaveOnboarding(host)
	pass.Logger.Info("Onboarding run failed; host is Available", "message", msg)
	r.onboardingEvent(host, corev1.EventTypeWarning, eventOnboardingFailed, msg)
	return ctrl.Result{RequeueAfter: onboardingIdleRequeue}, nil
}

// closeOnboardingRun forces the host off if the run powered it on, then expires the run's credentials.
func (r *PhysicalHostReconciler) closeOnboardingRun(ctx context.Context, pass hostRunPass) error {
	if pass.Host.OnboardingStartedAt() != nil {
		if err := r.powerOffAfterRun(ctx, pass); err != nil {
			return err
		}
	}
	return r.retireInspectCredentials(ctx, pass.Logger, pass.Host)
}

// optimisticMergeFrom is a merge patch from base that fails if the object changed since base was read.
func optimisticMergeFrom(base client.Object) client.Patch {
	return client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})
}

// markOnboardingEnded records how the run ended.
func markOnboardingEnded(host *infrav1.PhysicalHost, phase infrav1.InspectionPhase, msg string) {
	now := metav1.Now()
	status := host.EnsureInspectionStatus()
	status.Phase = phase
	status.CompletedAt = &now
	status.Message = msg
	stopBootClock(host)
}

// leaveOnboarding makes the host Available.
func leaveOnboarding(host *infrav1.PhysicalHost) {
	host.Status.State = infrav1.StateAvailable
	host.Status.Ready = true
	host.Status.ErrorMessage = ""
	setTrue(host, infrav1.HostAvailableCondition, infrav1.HostAvailableReason)
}

// reportFromOnboardingRun reports whether a report on host is checked against an onboarding run's credentials.
func reportFromOnboardingRun(host *infrav1.PhysicalHost) bool {
	return host.Spec.ConsumerRef == nil && host.InspectionRunID() != ""
}

// applyOnboardingReport stores the report of the host's onboarding run and marks the run Complete.
func applyOnboardingReport(host *infrav1.PhysicalHost, report *infrav1.InspectionReport) {
	host.Status.InspectionReport = report
	markOnboardingEnded(host, infrav1.InspectionPhaseComplete, onboardingReportMessage)
	setTrue(host, infrav1.HardwareInventoriedCondition, infrav1.InventoryCompleteReason)
}
