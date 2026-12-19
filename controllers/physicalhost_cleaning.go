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
	"sigs.k8s.io/cluster-api/util/conditions"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	"github.com/beskar7/beskar7/internal/auth"
	internalmetrics "github.com/beskar7/beskar7/internal/metrics"
	internalredfish "github.com/beskar7/beskar7/internal/redfish"
)

// Cleaning run of a released host: released -> Cleaning -> Available, or -> Error (held).

const (
	// DefaultCleaningTimeout bounds a cleaning run from boot to report, below auth.CleaningTokenLifetime.
	DefaultCleaningTimeout = 20 * time.Minute

	// cleaningPollInterval is how often a booted cleaning run is looked at.
	cleaningPollInterval = 30 * time.Second

	// cleaningIdleRequeue is how often a host the controller cannot advance is looked at.
	cleaningIdleRequeue = 5 * time.Minute

	// cleanedRequestValue is the only CleanedRequestAnnotation value acted on.
	cleanedRequestValue = "cleaned"

	// cleanFailedReasonPrefix marks an Error message from the inspector's /clean-failed report.
	cleanFailedReasonPrefix = "inspector reported clean failure: "

	// cleaningPendingMessage is HostCleaned's message until the run boots.
	cleaningPendingMessage = "Waiting to boot the cleaning run"
)

// Event reasons of a cleaning run.
const (
	eventCleaningStarted  = "CleaningStarted"
	eventCleaningBooted   = "CleaningBooted"
	eventCleaningFinished = "CleaningFinished"
	eventCleaningFailed   = "CleaningFailed"
	eventCleaningSkipped  = "CleaningSkipped"

	eventCleaningRequestIgnored = "CleaningRequestIgnored"
)

// cleaningEnabled reports whether the host's owner asked for a wipe on release.
func cleaningEnabled(host *infrav1.PhysicalHost) bool {
	return host.CleaningMode() == infrav1.CleaningModeMetadata
}

// cleaningHeld reports whether an unclaimed host is held in Error by a failed cleaning run, read from HostCleaned so a BMC error cannot release it.
func cleaningHeld(host *infrav1.PhysicalHost) bool {
	if host.Spec.ConsumerRef != nil || host.Status.State != infrav1.StateError {
		return false
	}
	c := conditions.Get(host, infrav1.HostCleanedCondition)
	if c == nil || c.Status != metav1.ConditionFalse {
		return false
	}
	return c.Reason == infrav1.CleaningFailedReason || c.Reason == infrav1.CleaningTimedOutReason
}

// cleaningRequestBlocker returns why a new spec.cleaning.request cannot retry a run on host, or "" when it may.
func cleaningRequestBlocker(host *infrav1.PhysicalHost) string {
	switch {
	case host.Spec.ConsumerRef != nil:
		return "the host is claimed"
	case !cleaningEnabled(host):
		return "cleaning is disabled"
	case !cleaningHeld(host):
		return "the host is not held after a failed cleaning run"
	default:
		return ""
	}
}

// hostStateHeld reports whether a connection failure must leave the host's state alone.
func hostStateHeld(host *infrav1.PhysicalHost) bool {
	return inProvisioningSubState(host) || host.Status.State == infrav1.StateCleaning ||
		host.Status.State == infrav1.StateOnboarding || cleaningHeld(host)
}

// releasedForCleaning reports whether an unclaimed host must be wiped first: it carries a claim's state or
// HostClaimed marker, it has no state at all (new, or moved by clusterctl, which drops status), or, with host
// pools on, it is a pool member that is Available without a wipe behind it, since a pool claims only
// HostCleaned=True hosts.
func releasedForCleaning(host *infrav1.PhysicalHost, poolsEnabled bool) bool {
	if host.Spec.ConsumerRef != nil || !cleaningEnabled(host) {
		return false
	}
	switch host.Status.State {
	case infrav1.StateNone, infrav1.StateInUse, infrav1.StateInspecting, infrav1.StateDeploying, infrav1.StateReady:
		return true
	case infrav1.StateAvailable:
		if poolsEnabled && len(hostPools(host)) > 0 && !conditions.IsTrue(host, infrav1.HostCleanedCondition) {
			return true
		}
	}
	c := conditions.Get(host, infrav1.HostAvailableCondition)
	return c != nil && c.Status == metav1.ConditionFalse && c.Reason == infrav1.HostClaimedReason
}

// mayBootCleaning reports whether a pass over host may reach bootCleaningRun: the host is unclaimed, has cleaning
// on and no run booted, and is Cleaning, is released for cleaning (startCleaningOnRelease), or is held after a
// failed run with a retry requested (applyCleaningRequest). Any new way into a cleaning run has to be added here.
func mayBootCleaning(host *infrav1.PhysicalHost, poolsEnabled bool) bool {
	if !host.DeletionTimestamp.IsZero() || host.Spec.ConsumerRef != nil || !cleaningEnabled(host) || host.CleaningStartedAt() != nil {
		return false
	}
	if host.Status.State == infrav1.StateCleaning || releasedForCleaning(host, poolsEnabled) {
		return true
	}
	request := host.CleaningRequest()
	return request != "" && request != host.ObservedCleaningRequest() && cleaningHeld(host)
}

// hostReadBehind reports whether the API server holds a newer host than the one this pass read, or none at all.
func (r *PhysicalHostReconciler) hostReadBehind(ctx context.Context, host *infrav1.PhysicalHost) (bool, error) {
	current := &infrav1.PhysicalHost{}
	if err := r.bindingReader().Get(ctx, types.NamespacedName{Namespace: host.Namespace, Name: host.Name}, current); err != nil {
		if apierrors.IsNotFound(err) {
			return true, nil
		}
		return false, fmt.Errorf("read the PhysicalHost from the API server: %w", err)
	}
	return current.ResourceVersion != host.ResourceVersion, nil
}

// enterCleaning puts host at the start of a cleaning run and drops its inspection report: the claim run's
// inspector was the claimant's choice, and the next claim may come through a pool (matchAt: Claim). It also
// clears the onboarding run ID, so policy OnRegistration onboards the host again; observedRequest stays.
func enterCleaning(host *infrav1.PhysicalHost) {
	if host.Status.InspectionReport != nil && conditions.Get(host, infrav1.HardwareInventoriedCondition) != nil {
		setFalse(host, infrav1.HardwareInventoriedCondition, infrav1.ReportClearedReason,
			"The cleaning run dropped the inspection report")
	}
	host.Status.InspectionReport = nil
	if host.Status.Inspection != nil {
		host.Status.Inspection.RunID = ""
	}
	host.Status.State = infrav1.StateCleaning
	host.Status.Ready = false
	host.Status.ErrorMessage = ""
	host.SetCleaningStartedAt(nil)
	setFalse(host, infrav1.HostCleanedCondition, infrav1.CleaningPendingReason, "%s", cleaningPendingMessage)
	setFalse(host, infrav1.HostAvailableCondition, infrav1.HostCleaningReason, "Wiping the disks before the host is Available again")
	startBootClock(host)
}

// startCleaningOnRelease moves a released host to Cleaning before the BMC is tried, so an outage cannot skip it. It
// reports whether it started a run, which boots on the next pass.
func (r *PhysicalHostReconciler) startCleaningOnRelease(ctx context.Context, logger logr.Logger, host *infrav1.PhysicalHost) (bool, error) {
	if !releasedForCleaning(host, r.HostPools) {
		return false, nil
	}
	base := host.DeepCopy()
	previousState := host.Status.State
	enterCleaning(host)
	if err := r.saveBootClock(ctx, host, base); err != nil {
		return false, fmt.Errorf("save the new cleaning run: %w", err)
	}
	logger.Info("Unclaimed host with spec.cleaning.mode Metadata; wiping its disks before it is Available",
		"previousState", previousState)
	r.event(host, corev1.EventTypeNormal, eventCleaningStarted, "Cleaning the host's disks before it is Available")
	return true, nil
}

// forgetCleaningOnClaim removes HostCleaned from a claimed host, since it describes a run that served an earlier claim.
func forgetCleaningOnClaim(host *infrav1.PhysicalHost) {
	if host.Spec.ConsumerRef == nil {
		return
	}
	conditions.Delete(host, infrav1.HostCleanedCondition)
}

// cleaningFailure describes how a cleaning run failed.
type cleaningFailure struct {
	Reason  string
	Message string
	Outcome internalmetrics.CleaningOutcome
}

// failCleaning holds host in Error and retires the run's credentials.
func (r *PhysicalHostReconciler) failCleaning(ctx context.Context, logger logr.Logger, host *infrav1.PhysicalHost, failure cleaningFailure) {
	logger.Info("Cleaning run failed; holding the host in Error", "reason", failure.Reason, "message", failure.Message)
	stopBootClock(host)
	internalmetrics.RecordPhysicalHostCleaning(host.Namespace, failure.Outcome, cleaningElapsed(host))
	host.SetCleaningStartedAt(nil)
	r.updateStatus(host, infrav1.StateError, false, failure.Message)
	setFalse(host, infrav1.HostCleanedCondition, failure.Reason, "%s", failure.Message)
	setFalse(host, infrav1.HostAvailableCondition, failure.Reason,
		"The disks may still hold the previous claim's data; set a new spec.cleaning.request to retry, "+
			"or spec.cleaning.mode Disabled to release the host as it is")
	if err := r.retireCleaningCredentials(ctx, logger, host); err != nil {
		logger.Error(err, "Failed to retire the cleaning run's credentials")
	}
	r.event(host, corev1.EventTypeWarning, eventCleaningFailed, failure.Message)
}

// cleaningElapsed is the time since the run booted, or zero before it has.
func cleaningElapsed(host *infrav1.PhysicalHost) time.Duration {
	startedAt := host.CleaningStartedAt()
	if startedAt == nil {
		return 0
	}
	return time.Since(startedAt.Time)
}

// reconcileCleaning advances a Cleaning host whose BMC answered.
func (r *PhysicalHostReconciler) reconcileCleaning(ctx context.Context, pass hostRunPass) (ctrl.Result, error) {
	host := pass.Host
	switch {
	case !cleaningEnabled(host):
		return r.skipCleaning(ctx, pass)
	case conditions.IsTrue(host, infrav1.HostCleanedCondition):
		return r.finishCleaning(ctx, pass)
	case host.CleaningStartedAt() != nil:
		return r.watchCleaningRun(ctx, pass)
	default:
		return r.bootCleaningRun(ctx, pass)
	}
}

// bootCleaningRun mints the run's credentials, then boots the inspector in clean mode.
func (r *PhysicalHostReconciler) bootCleaningRun(ctx context.Context, pass hostRunPass) (ctrl.Result, error) {
	host, logger := pass.Host, pass.Logger
	if r.CleaningImageURL == "" {
		setFalse(host, infrav1.HostCleanedCondition, infrav1.CleaningNotConfiguredReason,
			"The manager has no --cleaning-image-url to boot the cleaning run with")
		logger.Info("Cannot clean the host: the manager has no --cleaning-image-url")
		return ctrl.Result{RequeueAfter: cleaningIdleRequeue}, nil
	}
	wait, err := r.bootHoldWait(ctx, pass, cleaningBootHold)
	if err != nil || wait > 0 {
		return ctrl.Result{RequeueAfter: wait}, err
	}

	creds, err := r.mintCleaningCredentials(ctx, host)
	if err != nil {
		if errors.Is(err, errBootstrapSecretNotOwned) {
			setFalse(host, infrav1.HostCleanedCondition, infrav1.CleaningPendingReason,
				"Secret %q is not owned by this host, so the cleaning credentials cannot be stored in it; delete it to let a fresh one be created",
				bootstrapTokenSecretName(host.Name))
		}
		return ctrl.Result{}, fmt.Errorf("mint the cleaning run's credentials: %w", err)
	}
	setBootstrapMirror(host, creds)

	if err := pass.Redfish.SetBootSourcePXE(ctx); err != nil {
		return r.retryCleaningBoot(ctx, pass, fmt.Errorf("set a one-time PXE boot for the cleaning run: %w", err))
	}
	if err := r.powerOnForRun(ctx, pass); err != nil {
		return r.retryCleaningBoot(ctx, pass, err)
	}

	now := metav1.Now()
	host.SetCleaningStartedAt(&now)
	markInspectorBooted(host)
	setFalse(host, infrav1.HostCleanedCondition, infrav1.CleaningInProgressReason, "Booted the inspector in clean mode")
	logger.Info("Booted the cleaning run")
	r.event(host, corev1.EventTypeNormal, eventCleaningBooted, "Booted the inspector in clean mode")
	return ctrl.Result{RequeueAfter: cleaningPollInterval}, nil
}

// retryCleaningBoot retries a failed boot until the cleaning timeout has passed on the run's boot clock; then it
// holds the host in Error. A transient error is retried at the flat BMC interval, any other by the workqueue.
func (r *PhysicalHostReconciler) retryCleaningBoot(ctx context.Context, pass hostRunPass, bootErr error) (ctrl.Result, error) {
	host := pass.Host
	timeout := r.CleaningTimeout
	if !bootTimedOut(host, bootErr, timeout) {
		if internalredfish.IsTransientConnectionError(bootErr) {
			return r.retryTransientRedfishFailure(pass.Logger, host, bootErr), nil
		}
		return ctrl.Result{}, bootErr
	}
	r.powerOffAfterRefusedBoot(ctx, pass)
	msg := endBootClock(host, bootErr, timeout)
	pass.Logger.Info("Cleaning run timed out before the boot went through", "timeout", timeout, "cause", bootErr.Error())
	r.failCleaning(ctx, pass.Logger, host, cleaningFailure{
		Reason:  infrav1.CleaningTimedOutReason,
		Message: msg,
		Outcome: internalmetrics.CleaningOutcomeTimedOut,
	})
	return ctrl.Result{RequeueAfter: cleaningIdleRequeue}, nil
}

// watchCleaningRun fails a booted run that has not reported within the cleaning timeout.
func (r *PhysicalHostReconciler) watchCleaningRun(ctx context.Context, pass hostRunPass) (ctrl.Result, error) {
	host := pass.Host
	elapsed := cleaningElapsed(host)
	timeout := r.CleaningTimeout
	if elapsed < timeout {
		return ctrl.Result{RequeueAfter: min(cleaningPollInterval, timeout-elapsed)}, nil
	}
	if err := r.powerOffAfterRun(ctx, pass); err != nil {
		pass.Logger.Error(err, "Failed to power off the host after its cleaning run timed out")
	}
	r.failCleaning(ctx, pass.Logger, host, cleaningFailure{
		Reason:  infrav1.CleaningTimedOutReason,
		Message: fmt.Sprintf("Cleaning run did not report within %s", timeout),
		Outcome: internalmetrics.CleaningOutcomeTimedOut,
	})
	return ctrl.Result{RequeueAfter: cleaningIdleRequeue}, nil
}

// finishCleaning powers off a wiped host, retires its credentials and makes it Available.
func (r *PhysicalHostReconciler) finishCleaning(ctx context.Context, pass hostRunPass) (ctrl.Result, error) {
	host := pass.Host
	if err := r.powerOffAfterRun(ctx, pass); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.retireCleaningCredentials(ctx, pass.Logger, host); err != nil {
		return ctrl.Result{}, err
	}
	internalmetrics.RecordPhysicalHostCleaning(host.Namespace, internalmetrics.CleaningOutcomeCleaned, cleaningElapsed(host))
	host.SetCleaningStartedAt(nil)
	r.updateStatus(host, infrav1.StateAvailable, true, "")
	setTrue(host, infrav1.HostAvailableCondition, infrav1.HostAvailableReason)
	pass.Logger.Info("Disks wiped; host is Available")
	r.event(host, corev1.EventTypeNormal, eventCleaningFinished, "Disks wiped; host is Available")
	return ctrl.Result{RequeueAfter: cleaningIdleRequeue}, nil
}

// skipCleaning ends a run, or the hold after a failed one, that the owner disabled, and makes the host Available
// without a wipe.
func (r *PhysicalHostReconciler) skipCleaning(ctx context.Context, pass hostRunPass) (ctrl.Result, error) {
	host := pass.Host
	if host.CleaningStartedAt() != nil {
		if err := r.powerOffAfterRun(ctx, pass); err != nil {
			return ctrl.Result{}, err
		}
	}
	if err := r.retireCleaningCredentials(ctx, pass.Logger, host); err != nil {
		return ctrl.Result{}, err
	}
	internalmetrics.RecordPhysicalHostCleaning(host.Namespace, internalmetrics.CleaningOutcomeSkipped, cleaningElapsed(host))
	releaseUncleaned(host)
	pass.Logger.Info("spec.cleaning.mode set to Disabled; host is Available without a wipe")
	r.event(host, corev1.EventTypeWarning, eventCleaningSkipped,
		"spec.cleaning.mode set to Disabled; host is Available without a wipe")
	return ctrl.Result{RequeueAfter: cleaningIdleRequeue}, nil
}

// releaseUncleaned makes a host Available without a wipe and records that in HostCleaned.
func releaseUncleaned(host *infrav1.PhysicalHost) {
	host.SetCleaningStartedAt(nil)
	stopBootClock(host)
	host.Status.State = infrav1.StateAvailable
	host.Status.Ready = true
	host.Status.ErrorMessage = ""
	setFalse(host, infrav1.HostCleanedCondition, infrav1.CleaningSkippedReason,
		"spec.cleaning.mode was set to Disabled; the disks were not wiped")
	setTrue(host, infrav1.HostAvailableCondition, infrav1.HostAvailableReason)
}

// validateCleaningConfig checks the cleaning flags at setup.
func (r *PhysicalHostReconciler) validateCleaningConfig() error {
	if r.CleaningTimeout <= 0 {
		return fmt.Errorf("PhysicalHostReconciler: cleaning timeout %s must be above zero; set --cleaning-timeout",
			r.CleaningTimeout)
	}
	if r.CleaningTimeout >= auth.CleaningTokenLifetime {
		return fmt.Errorf("PhysicalHostReconciler: cleaning timeout %s must be below the cleaning token lifetime %s",
			r.CleaningTimeout, auth.CleaningTokenLifetime)
	}
	if r.CleaningImageURL == "" {
		return nil
	}
	return validateBootURL("--cleaning-image-url", r.CleaningImageURL)
}

// eventActionClean is the action of every cleaning event.
const eventActionClean = "Clean"

// event records a cleaning event when the reconciler has a recorder.
func (r *PhysicalHostReconciler) event(host *infrav1.PhysicalHost, eventType, reason, message string) {
	if r.Recorder == nil {
		return
	}
	r.Recorder.Eventf(host, nil, eventType, reason, eventActionClean, "%s", message)
}

// mintCleaningCredentials replaces whatever the host's bootstrap-token Secret holds with fresh cleaning credentials.
func (r *PhysicalHostReconciler) mintCleaningCredentials(ctx context.Context, host *infrav1.PhysicalHost) (bootstrapCredentials, error) {
	existing, err := r.bootstrapTokenSecret(ctx, host)
	if err != nil {
		return bootstrapCredentials{}, err
	}
	token, _, err := auth.MintToken()
	if err != nil {
		return bootstrapCredentials{}, fmt.Errorf("mint cleaning token: %w", err)
	}
	nonce, _, err := auth.MintToken()
	if err != nil {
		return bootstrapCredentials{}, fmt.Errorf("mint cleaning boot nonce: %w", err)
	}
	now := time.Now()
	creds := bootstrapCredentials{
		token:          token,
		tokenIssuedAt:  now,
		tokenExpiresAt: now.Add(auth.CleaningTokenLifetime),
		nonce:          nonce,
		// The run's nonce lasts as long as the run may, so a slow POST does not fail the boot.
		nonceExpiresAt: now.Add(r.CleaningTimeout),
		purpose:        credentialPurposeClean,
		cleaningImage:  r.CleaningImageURL,
	}
	if err := writeBootstrapCredentialsSecret(ctx, writeCredentialsParams{
		Client:   r.Client,
		Scheme:   r.Scheme,
		Host:     host,
		Existing: existing,
		Creds:    creds,
	}); err != nil {
		return bootstrapCredentials{}, err
	}
	return creds, nil
}

// retireCleaningCredentials removes cleaning credentials, and their status mirror, from the host's own Secret.
func (r *PhysicalHostReconciler) retireCleaningCredentials(ctx context.Context, logger logr.Logger, host *infrav1.PhysicalHost) error {
	existing, err := r.liveBootstrapTokenSecret(ctx, host)
	if err != nil || existing == nil {
		return err
	}
	if !bootstrapSecretOwnedBy(existing, host) || !readBootstrapCredentials(existing).forCleaning() {
		return nil
	}
	if err := writeBootstrapCredentialsSecret(ctx, writeCredentialsParams{
		Client:   r.Client,
		Scheme:   r.Scheme,
		Host:     host,
		Existing: existing,
	}); err != nil {
		return fmt.Errorf("retire the cleaning credentials: %w", err)
	}
	setBootstrapMirror(host, bootstrapCredentials{})
	logger.V(1).Info("Retired the cleaning run's credentials")
	return nil
}

// bootstrapTokenSecret returns the host's bootstrap-token Secret, or nil when there is none.
func (r *PhysicalHostReconciler) bootstrapTokenSecret(ctx context.Context, host *infrav1.PhysicalHost) (*corev1.Secret, error) {
	return getBootstrapTokenSecret(ctx, r.Client, host)
}

// liveBootstrapTokenSecret is bootstrapTokenSecret read from the API server, so a retire never updates a stale copy.
func (r *PhysicalHostReconciler) liveBootstrapTokenSecret(ctx context.Context, host *infrav1.PhysicalHost) (*corev1.Secret, error) {
	return getBootstrapTokenSecret(ctx, r.bindingReader(), host)
}

// getBootstrapTokenSecret reads the host's bootstrap-token Secret through reader, or nil when there is none.
func getBootstrapTokenSecret(ctx context.Context, reader client.Reader, host *infrav1.PhysicalHost) (*corev1.Secret, error) {
	secret := &corev1.Secret{}
	key := types.NamespacedName{Namespace: host.Namespace, Name: bootstrapTokenSecretName(host.Name)}
	if err := reader.Get(ctx, key, secret); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("get bootstrap-token Secret %s: %w", key.Name, err)
	}
	return secret, nil
}
