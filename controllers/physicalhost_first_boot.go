/*
Copyright 2026 The Beskar7 Authors.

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
	"strings"
	"time"

	"github.com/go-logr/logr"
	"github.com/stmcginnis/gofish/schemas"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/cluster-api/util/conditions"
	ctrl "sigs.k8s.io/controller-runtime"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	"github.com/beskar7/beskar7/internal/auth"
	internalmetrics "github.com/beskar7/beskar7/internal/metrics"
	internalredfish "github.com/beskar7/beskar7/internal/redfish"
)

// First boot of the installed OS (contract §4.4): an inspector of v5.2 or later powers the host off after its
// /provisioned report, and the PhysicalHost reconciler powers it on once no pre-boot hook holds it.

const (
	// runFirstBoot names the first boot of the installed OS in log and error messages.
	runFirstBoot = "first boot of the installed OS"
	// firstBootPowerOffWait is how long the inspector has to power the host off before it is forced off.
	firstBootPowerOffWait = 5 * time.Minute
	// firstBootPowerOffPoll is how often a host that is still on is looked at.
	firstBootPowerOffPoll = 15 * time.Second
	// eventInstalledOSPoweredOn is the event reason of the power-on into the installed OS.
	eventInstalledOSPoweredOn = "InstalledOSPoweredOn"
	// eventBootOverrideNotCleared is the event reason of a first boot with the boot override still set.
	eventBootOverrideNotCleared = "BootOverrideNotCleared"

	waitingForPowerOffMessage = "Waiting for the inspector to power the host off"
	bootingInstalledOSMessage = "Powering the host on into the installed OS"
	firstBootHeldMessage      = "First boot of the installed OS held by "
	// clearingBootOverrideMessage is fixed, since the BMC's error text belongs in the log, not the status.
	clearingBootOverrideMessage = "Clearing the boot override failed; retrying"
)

// installedOSBootStarted reports whether the host's /provisioned report started the first boot of the installed
// OS: from then on the report is applied, and the host waits for its power-on.
func installedOSBootStarted(host *infrav1.PhysicalHost) bool {
	return host.Spec.ConsumerRef != nil && conditions.Get(host, infrav1.InstalledOSBootedCondition) != nil
}

// installedOSBootPending reports whether the host waits for Beskar7 to power it on into its installed OS.
func installedOSBootPending(host *infrav1.PhysicalHost) bool {
	return installedOSBootStarted(host) && host.Status.State == infrav1.StateDeploying
}

// installedOSPowerOnPending reports whether Beskar7 may be powering the host on into its installed OS right now:
// BootingInstalledOS is saved before the power-on and replaced after it. A host released meanwhile would come on
// while it is free for the next machine.
func installedOSPowerOnPending(host *infrav1.PhysicalHost) bool {
	return conditions.GetReason(host, infrav1.InstalledOSBootedCondition) == infrav1.BootingInstalledOSReason
}

// startInstalledOSBoot keeps the reported host Deploying until its first boot and cuts the token on every pass.
func (r *PhysicalHostReconciler) startInstalledOSBoot(ctx context.Context, logger logr.Logger, host *infrav1.PhysicalHost) {
	if !installedOSBootStarted(host) {
		logger.Info("Applying provisioned annotation: waiting for the inspector to power the host off",
			"host", host.Name, "state", host.Status.State)
		host.Status.State = infrav1.StateDeploying
		host.Status.Ready = false
		// Empty on a Deploying host. On one a BMC Error was written over it is the
		// BMC's message, which RedfishConnectionReady already reports.
		host.Status.ErrorMessage = ""
		setFalse(host, infrav1.InstalledOSBootedCondition, infrav1.WaitingForPowerOffReason, waitingForPowerOffMessage)
	}

	consumer := host.Spec.ConsumerRef.Name
	cut, err := cutBootstrapTokenSecret(ctx, cutTokenParams{
		Client: r.Client,
		Scheme: r.Scheme,
		Logger: logger,
		Host:   host,
		Now:    time.Now(),
		IssuedTo: func(creds bootstrapCredentials) bool {
			return creds.consumer == consumer
		},
	})
	if err != nil {
		logger.Error(err, "Failed to shorten the bootstrap token's life after the provisioned report; retrying")
		return
	}
	if cut {
		logger.Info("Bootstrap token now expires shortly after the provisioned report", "host", host.Name,
			"grace", auth.TokenReadyGrace)
	}
}

// reconcileInstalledOSBoot moves a host that waits for its first boot one step on: wait for the power-off, wait
// for the pre-boot hooks, then clear the boot override and power the host on.
func (r *PhysicalHostReconciler) reconcileInstalledOSBoot(ctx context.Context, pass hostRunPass) (ctrl.Result, error) {
	host := pass.Host
	switch conditions.GetReason(host, infrav1.InstalledOSBootedCondition) {
	case infrav1.BootingInstalledOSReason:
		return r.finishInstalledOSBoot(ctx, pass)
	case infrav1.WaitingForPowerOffReason:
		wait, err := r.waitForInspectorPowerOff(ctx, pass)
		if err != nil || wait > 0 {
			return ctrl.Result{RequeueAfter: wait}, err
		}
	}

	if wait, err := r.holdFirstBoot(ctx, pass); err != nil || wait > 0 {
		return ctrl.Result{RequeueAfter: wait}, err
	}

	return r.powerOnInstalledOS(ctx, pass)
}

// holdFirstBoot returns how long to wait before the pre-boot hooks that hold the first boot are read again, and names
// their owners in the condition. It returns 0 when none does.
func (r *PhysicalHostReconciler) holdFirstBoot(ctx context.Context, pass hostRunPass) (time.Duration, error) {
	owners, err := bootHoldOwners(ctx, r.bindingReader(), pass.Host)
	if err != nil || len(owners) == 0 {
		return 0, err
	}

	setFalse(pass.Host, infrav1.InstalledOSBootedCondition, infrav1.WaitingForBootHookReason, "%s%s",
		firstBootHeldMessage, strings.Join(owners, ", "))
	pass.Logger.Info("First boot of the installed OS held by pre-boot hooks", "owners", owners)

	return bootHookRequeue, nil
}

// waitForInspectorPowerOff returns how long to wait for the host to be off, forcing it off after firstBootPowerOffWait.
func (r *PhysicalHostReconciler) waitForInspectorPowerOff(ctx context.Context, pass hostRunPass) (time.Duration, error) {
	state, err := pass.Redfish.GetPowerState(ctx)
	if err != nil {
		return 0, fmt.Errorf("read the power state before the %s: %w", pass.Run, err)
	}
	if state == schemas.OffPowerState {
		return 0, nil
	}

	since := conditions.Get(pass.Host, infrav1.InstalledOSBootedCondition).LastTransitionTime.Time
	if left := firstBootPowerOffWait - time.Since(since); left > 0 {
		pass.Logger.V(1).Info("Waiting for the inspector to power the host off", "left", left)
		return min(left, firstBootPowerOffPoll), nil
	}

	pass.Logger.Info("The host is still on after the provisioned report; forcing it off", "wait", firstBootPowerOffWait)
	if err := pass.Redfish.ForcePowerOff(ctx); err != nil {
		internalmetrics.RecordPhysicalHostPowerOperation(internalmetrics.PowerOperationOff, pass.Host.Namespace,
			internalmetrics.ProvisioningOutcomeFailed)
		return 0, fmt.Errorf("force the host off before the %s: %w", pass.Run, err)
	}
	internalmetrics.RecordPhysicalHostPowerOperation(internalmetrics.PowerOperationOff, pass.Host.Namespace,
		internalmetrics.ProvisioningOutcomeSuccess)

	return requeueShortly, nil
}

// powerOnInstalledOS clears the boot override and saves BootingInstalledOS before the power-on, so a restart never
// forces the booting OS off. A BMC that refuses the clear, as sushy-tools always does, does not stop the boot: at worst
// the host tries PXE first, and /boot refuses a host whose report is applied.
//
// The save fails if the host changed since it was read. So a host released meanwhile is not powered on, and one marked
// BootingInstalledOS is not released before it is on (reconcileDelete of the Beskar7Machine).
func (r *PhysicalHostReconciler) powerOnInstalledOS(ctx context.Context, pass hostRunPass) (ctrl.Result, error) {
	host := pass.Host
	if err := pass.Redfish.ClearBootSourceOverride(ctx); err != nil {
		if !errors.Is(err, internalredfish.ErrBootOverrideClearRefused) {
			// Not WaitingForPowerOff: the host was seen off, so one that is on at the retry must not be forced off.
			setFalse(host, infrav1.InstalledOSBootedCondition, infrav1.ClearingBootOverrideReason, clearingBootOverrideMessage)
			return ctrl.Result{}, fmt.Errorf("clear the boot source override before the %s: %w", pass.Run, err)
		}
		pass.Logger.Info("The BMC refused to clear the boot override; powering the host on anyway",
			"run", pass.Run, "err", err.Error())
		r.event(host, corev1.EventTypeWarning, eventBootOverrideNotCleared,
			"The BMC refused to clear the boot override; powering the host on anyway")
	}

	base := host.DeepCopy()
	setFalse(host, infrav1.InstalledOSBootedCondition, infrav1.BootingInstalledOSReason, bootingInstalledOSMessage)
	if err := r.saveBootClockIfUnchanged(ctx, host, base); err != nil {
		if apierrors.IsConflict(err) {
			pass.Logger.Info("The host changed since it was read; not powering it on in this pass", "run", pass.Run)
			return ctrl.Result{RequeueAfter: requeueShortly}, nil
		}
		return ctrl.Result{}, fmt.Errorf("save the start of the %s: %w", pass.Run, err)
	}
	on, err := installedOSHostIsOn(ctx, pass)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !on {
		if err := powerOnInstalledOSHost(ctx, pass); err != nil {
			return ctrl.Result{}, err
		}
	}

	return ctrl.Result{RequeueAfter: requeueShortly}, nil
}

// finishInstalledOSBoot powers a host marked BootingInstalledOS on, unless it already is, and moves it to Ready.
func (r *PhysicalHostReconciler) finishInstalledOSBoot(ctx context.Context, pass hostRunPass) (ctrl.Result, error) {
	host := pass.Host
	on, err := installedOSHostIsOn(ctx, pass)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !on {
		// Another boot attempt, so a hook set since the last one holds it.
		if wait, err := r.holdFirstBoot(ctx, pass); err != nil || wait > 0 {
			return ctrl.Result{RequeueAfter: wait}, err
		}
		if err := powerOnInstalledOSHost(ctx, pass); err != nil {
			return ctrl.Result{}, err
		}
	}

	pass.Logger.Info("Powered the host on into its installed OS; transitioning to Ready")
	host.Status.State = infrav1.StateReady
	host.Status.Ready = true
	host.Status.ErrorMessage = ""
	setTrue(host, infrav1.InstalledOSBootedCondition, infrav1.InstalledOSBootedReason)
	r.event(host, corev1.EventTypeNormal, eventInstalledOSPoweredOn, "Powered the host on into its installed OS")

	return ctrl.Result{}, nil
}

// installedOSHostIsOn reports whether the host is already on.
func installedOSHostIsOn(ctx context.Context, pass hostRunPass) (bool, error) {
	state, err := pass.Redfish.GetPowerState(ctx)
	if err != nil {
		return false, fmt.Errorf("read the power state for the %s: %w", pass.Run, err)
	}

	return state == schemas.OnPowerState, nil
}

// powerOnInstalledOSHost powers the host on.
func powerOnInstalledOSHost(ctx context.Context, pass hostRunPass) error {
	if err := pass.Redfish.SetPowerState(ctx, schemas.OnPowerState); err != nil {
		internalmetrics.RecordPhysicalHostPowerOperation(internalmetrics.PowerOperationOn, pass.Host.Namespace,
			internalmetrics.ProvisioningOutcomeFailed)
		return fmt.Errorf("power the host on for the %s: %w", pass.Run, err)
	}
	internalmetrics.RecordPhysicalHostPowerOperation(internalmetrics.PowerOperationOn, pass.Host.Namespace,
		internalmetrics.ProvisioningOutcomeSuccess)

	return nil
}
