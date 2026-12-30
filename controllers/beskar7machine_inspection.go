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
	"fmt"
	"strings"
	"time"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	internalmetrics "github.com/beskar7/beskar7/internal/metrics"
	"github.com/go-logr/logr"
	"github.com/pkg/errors"
	"github.com/stmcginnis/gofish/schemas"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/util/retry"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// inspectionTimeout returns the configured inspection timeout, falling back to
// DefaultInspectionTimeout when unset (zero). Guards against a zero-value field
// that would otherwise time out every inspection instantly.
func (r *Beskar7MachineReconciler) inspectionTimeout() time.Duration {
	if r.InspectionTimeout > 0 {
		return r.InspectionTimeout
	}
	return DefaultInspectionTimeout
}

// triggerInspection initiates the inspection phase by booting the inspection image.
//
// Sequence:
//  1. Configure BMC for PXE boot.
//  2. Mint the per-host bearer token (D-004) and boot nonce (D-009) into the
//     host's bootstrap-token Secret, bound to this machine (D-006, D-029), so
//     the host never boots the inspector without credentials.
//  3. Boot the host: power it on, or restart it if it is already on.
//  4. Signal the PhysicalHost controller to transition to Inspecting via the
//     inspection-request annotation (Pattern A; PhysicalHost owns its own status),
//     signed with the credentials step 2 stored (D-037). A write that conflicts
//     is retried on a fresh read of the host, and given up if that read shows
//     the host has left InUse: it has already acted on an earlier request.
//
// The power action comes after everything that can fail but the annotation, so
// a retry of a failed step does not restart a host that is already booting.
//
// We never write to PhysicalHost.Status here — the inspection-request travels
// through metadata.annotations and is applied by the PhysicalHost reconciler on
// its next pass (BUG-1), which also mirrors the Secret into status.
//
// The request is signed with the credentials ensureBootstrapCredentials
// returns, not with a read of the Secret: this pass has just minted or rotated
// them, and this controller's cache may not have seen its own write yet. The
// reconciler checks the signature against a live read for the same reason.
func (r *Beskar7MachineReconciler) triggerInspection(ctx context.Context, logger logr.Logger, b7machine *infrav1.Beskar7Machine, physicalHost *infrav1.PhysicalHost) (ctrl.Result, error) {
	logger.Info("Triggering inspection boot")

	// Get Redfish client
	rfClient, err := r.getRedfishClientForHost(ctx, logger, physicalHost)
	if err != nil {
		logger.Error(err, "Failed to get Redfish client")
		return ctrl.Result{}, err
	}
	defer rfClient.Close(ctx)

	// Set boot to PXE
	if err := rfClient.SetBootSourcePXE(ctx); err != nil {
		logger.Error(err, "Failed to set boot source to PXE")
		return ctrl.Result{}, err
	}

	// Mint the host's callback credentials unless the ones it has are still
	// valid and bound to this machine (ensureBootstrapCredentials). Re-minting
	// on every reconcile would invalidate a token or nonce the inspector or the
	// operator's boot service already holds; the 60-minute token lifetime
	// (D-004) is comfortably above the 10-minute DefaultInspectionTimeout.
	// The Secret is the only place they live (D-029), and the plaintext is
	// never logged.
	creds, err := r.ensureBootstrapCredentials(ctx, logger, b7machine, physicalHost, time.Now())
	if err != nil {
		logger.Error(err, "Failed to ensure the host's bootstrap credentials")
		if errors.Is(err, errBootstrapSecretNotOwned) {
			setFalse(b7machine, infrav1.InfrastructureReadyCondition, infrav1.BootstrapCredentialsConflictReason,
				"Secret %q is not owned by PhysicalHost %q, so the host's callback credentials cannot be stored in it; delete it to let a fresh one be created",
				bootstrapTokenSecretName(physicalHost.Name), physicalHost.Name)
		}
		return ctrl.Result{}, err
	}
	signer, err := newCallbackBinder(physicalHost, creds)
	if err != nil {
		logger.Error(err, "The host's bootstrap credentials cannot sign an inspection request")
		return ctrl.Result{}, fmt.Errorf("sign the inspection request: %w", err)
	}

	// A boot that fails before one was sent for the claim leaves no live nonce for a host that PXE boots on its own.
	bootFailed := func(err error) (ctrl.Result, error) {
		if r.bootedForClaim(physicalHost, b7machine) || inspectRequestPending(physicalHost, signer) {
			return ctrl.Result{}, err
		}
		if expErr := r.expireClaimNonce(ctx, physicalHost, creds); expErr != nil {
			logger.Error(expErr, "Failed to expire the claim's boot nonce after a failed boot")
		}

		return ctrl.Result{}, err
	}

	powerState, err := rfClient.GetPowerState(ctx)
	if err != nil {
		logger.Error(err, "Failed to get power state")
		return bootFailed(err)
	}
	switch {
	case powerState == schemas.OnPowerState &&
		(r.bootedForClaim(physicalHost, b7machine) || inspectRequestPending(physicalHost, signer)):
		// An earlier pass booted the host for this claim, and the PhysicalHost
		// reconciler has yet to apply its request (or this pass cannot see it
		// yet): the host is booting the inspector, and a restart would
		// interrupt it.
	case powerState == schemas.OnPowerState:
		// A host that is already on is running something else: a previous run's
		// inspector, parked after a failure (a graceful shutdown at release
		// leaves it on — nothing in it acts on the ACPI power button), or an
		// OS. The PXE override only takes effect on a fresh boot.
		if err := rfClient.Reset(ctx); err != nil {
			logger.Error(err, "Failed to restart the host into the inspector")
			return bootFailed(err)
		}
		logger.Info("Restarted the host, which was already on, to boot the inspector")
	default:
		if err := rfClient.SetPowerState(ctx, schemas.OnPowerState); err != nil {
			logger.Error(err, "Failed to power on system")
			internalmetrics.RecordPhysicalHostPowerOperation(internalmetrics.PowerOperationOn, physicalHost.Namespace, internalmetrics.ProvisioningOutcomeFailed)
			return bootFailed(err)
		}
		internalmetrics.RecordPhysicalHostPowerOperation(internalmetrics.PowerOperationOn, physicalHost.Namespace, internalmetrics.ProvisioningOutcomeSuccess)
		logger.Info("Powered on system for inspection")
	}
	r.booted.Store(physicalHost.UID, claimOf(b7machine))

	// Signal the PhysicalHost controller to transition to Inspecting. We patch only
	// spec/annotations — never status — so this controller does not violate the
	// "each controller owns its resource's status" rule (BUG-1).
	//
	// The host is booting now, so a conflict must not fail the pass: the next
	// pass would restart it. Conflicts are routine here — the PhysicalHost
	// reconciler mirrors the credentials minted above into the host's status —
	// so retry with a fresh read, as long as the host is still ours and still InUse.
	//
	// A host that has left InUse by the time of the fresh read has already acted
	// on an earlier inspect (this pass read it from a cache that had not seen that
	// request applied), or has left the run. The request no longer applies, and
	// writing it would have the host start its inspection again.
	attempt := 0
	var (
		written     bool
		stateOnRead string
	)
	err = retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		if attempt++; attempt > 1 {
			if err := r.Get(ctx, client.ObjectKeyFromObject(physicalHost), physicalHost); err != nil {
				return err
			}
			if !r.claimedBy(physicalHost, b7machine) {
				return fmt.Errorf("PhysicalHost %s is no longer claimed by this machine", physicalHost.Name)
			}
			if physicalHost.Status.State != infrav1.StateInUse {
				stateOnRead = physicalHost.Status.State
				logger.V(1).Info("Not writing the inspection request: it no longer applies",
					"host", physicalHost.Name, "state", stateOnRead)
				return nil
			}
		}
		if err := r.setInspectionRequestAnnotation(ctx, logger, physicalHost, "inspect", signer); err != nil {
			return err
		}
		written = true
		return nil
	})
	if err != nil {
		return ctrl.Result{}, err
	}

	b7machine.Status.Phase = ptr.To(infrav1.PhaseInspecting)
	if written {
		logger.Info("Inspection boot triggered successfully")
	} else {
		logger.Info("Booted the host for inspection; no inspection request was written because the host has left InUse",
			"state", stateOnRead)
	}
	return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
}

// handleInspectingHost monitors the inspection phase.
// On timeout it signals the PhysicalHost controller via annotation rather than
// writing to PhysicalHost.Status directly (BUG-1 fix).
//
// Evaluation order matters: terminal/complete states are checked before the
// timeout so that an inspection that actually completed is never spuriously
// marked InspectionTimedOut just because the reconcile fires after the timeout
// window.
func (r *Beskar7MachineReconciler) handleInspectingHost(ctx context.Context, logger logr.Logger, b7machine *infrav1.Beskar7Machine, physicalHost *infrav1.PhysicalHost) (ctrl.Result, error) {
	logger.Info("Monitoring inspection phase", "inspectionPhase", physicalHost.Status.InspectionPhase)

	// 1. Inspection succeeded — validate the report. The timeout must NOT fire
	// once a report is in: validateInspectionReport is bounded and idempotent.
	if physicalHost.Status.InspectionPhase == infrav1.InspectionPhaseComplete {
		logger.Info("Inspection complete, validating")
		return r.validateInspectionReport(ctx, logger, b7machine, physicalHost)
	}

	// 2. Inspection hard-failed on the host side (inspector booted but reported
	// an error). Terminal: operator must investigate the PhysicalHost status.
	if physicalHost.Status.InspectionPhase == infrav1.InspectionPhaseFailed {
		msg := fmt.Sprintf("PhysicalHost %s/%s reported inspection failure; inspect PhysicalHost status for details",
			physicalHost.Namespace, physicalHost.Name)
		logger.Info("Inspection failed (terminal)", "host", physicalHost.Name)
		r.markTerminalFailure(b7machine, infrav1.InspectionFailedReason, msg)
		return ctrl.Result{}, nil
	}

	// 3. A host that is powered off cannot be running the inspector, so waiting
	// out the full timeout only delays a failure that is already certain — and
	// the cause is usually recoverable. It happens when the power-on decision
	// at claim time was made from a reading taken while the previous consumer's
	// release shutdown was still in flight: the read returns On, the power-on
	// is skipped, and the host powers itself off moments later (measured on
	// bare metal: the reads said On at 08:44:46-47, the console printed
	// "reboot: Power down" at 08:44:49). Confirm over Redfish rather than
	// trusting the cached reading, then power it back on and let the timeout
	// below still apply if it never comes up.
	if physicalHost.Status.InspectionTimestamp != nil &&
		time.Since(physicalHost.Status.InspectionTimestamp.Time) > InspectionPowerRecheckDelay &&
		physicalHost.Status.ObservedPowerState == string(schemas.OffPowerState) {
		if err := r.ensureHostPoweredOnForInspection(ctx, logger, physicalHost); err != nil {
			// Non-fatal: the timeout below is the backstop, and a BMC that is
			// unreachable right now is not a reason to fail the machine here.
			logger.Error(err, "Failed to power the host back on during inspection")
		}
	}

	// 4. Still in progress — check for timeout. Inspection timeout is terminal:
	// we cannot recover automatically — the operator must investigate (likely an
	// iPXE misconfiguration or unreachable callback endpoint) and either
	// delete-and-recreate the Beskar7Machine or fix the iPXE setup.
	if physicalHost.Status.InspectionTimestamp != nil {
		timeout := r.inspectionTimeout()
		elapsed := time.Since(physicalHost.Status.InspectionTimestamp.Time)
		if elapsed > timeout {
			logger.Info("Inspection timed out (terminal)", "elapsed", elapsed, "timeout", timeout)
			// Best-effort signal to the PhysicalHost controller. Don't block the
			// terminal marking on the annotation patch — the PhysicalHost catches
			// up on its next reconcile regardless. A write that keeps conflicting
			// with the host's own is not a failure worth an Error line.
			switch contended, err := r.writeInspectionRequest(ctx, logger, b7machine, physicalHost, "timeout", nil); {
			case err != nil:
				logger.Error(err, "Failed to set inspection timeout annotation")
			case contended:
				logger.Info("The PhysicalHost kept changing under the inspection timeout annotation; it was not written, and the machine is marked failed regardless",
					"host", physicalHost.Name)
			}
			msg := fmt.Sprintf("Inspection did not complete within %s", timeout)
			r.markTerminalFailure(b7machine, infrav1.InspectionTimedOutReason, msg)
			return ctrl.Result{}, nil
		}
	}

	b7machine.Status.Phase = ptr.To(infrav1.PhaseInspecting)
	return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
}

// ensureHostPoweredOnForInspection powers a host back on if it really is off
// while its inspection is supposed to be running.
//
// PhysicalHost.Status.ObservedPowerState is what makes the caller suspicious,
// but it is maintained by the other reconciler on its own cadence and can be
// stale, so this confirms over Redfish before acting. When the host is already
// on there is nothing to do and no call is made.
func (r *Beskar7MachineReconciler) ensureHostPoweredOnForInspection(ctx context.Context, logger logr.Logger, physicalHost *infrav1.PhysicalHost) error {
	rfClient, err := r.getRedfishClientForHost(ctx, logger, physicalHost)
	if err != nil {
		return err
	}
	defer rfClient.Close(ctx)

	state, err := rfClient.GetPowerState(ctx)
	if err != nil {
		return err
	}
	if state == schemas.OnPowerState {
		// The cached reading was stale; nothing to correct.
		return nil
	}
	owners, err := bootHoldOwners(ctx, r.liveReader(), physicalHost)
	if err != nil {
		return err
	}
	if len(owners) > 0 {
		// The inspection timeout keeps counting: the run was booted before the hook came.
		logger.Info("Host is off during its inspection, but pre-boot hooks hold its boot; not powering it on",
			"host", physicalHost.Name, "owners", owners)
		return nil
	}

	if err := rfClient.SetPowerState(ctx, schemas.OnPowerState); err != nil {
		internalmetrics.RecordPhysicalHostPowerOperation(internalmetrics.PowerOperationOn, physicalHost.Namespace, internalmetrics.ProvisioningOutcomeFailed)
		return err
	}
	internalmetrics.RecordPhysicalHostPowerOperation(internalmetrics.PowerOperationOn, physicalHost.Namespace, internalmetrics.ProvisioningOutcomeSuccess)
	logger.Info("Host was powered off while its inspection was pending; powered it back on", "host", physicalHost.Name)
	return nil
}

// validateInspectionReport validates the inspection report against requirements.
func (r *Beskar7MachineReconciler) validateInspectionReport(ctx context.Context, logger logr.Logger, b7machine *infrav1.Beskar7Machine, physicalHost *infrav1.PhysicalHost) (ctrl.Result, error) {
	logger.Info("Validating inspection report")

	if physicalHost.Status.InspectionReport == nil {
		return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
	}

	report := physicalHost.Status.InspectionReport

	// Hardware-validation failures are terminal. The BMC's hardware does not
	// change at runtime; requeueing forever would just churn. Operator must
	// lower the requirements, allocate to a different host, or replace the
	// hardware. The reason and message surface on the Machine's
	// InfrastructureReady condition in `kubectl describe machine`.
	shortfall, memoryErrs := checkHardwareRequirements(b7machine.Spec.HardwareRequirements, report)
	for _, err := range memoryErrs {
		logger.Error(err, "Failed to parse memory capacity")
	}
	if shortfall != nil {
		logger.Info("Hardware validation failed (terminal)", "check", shortfall.check, "reason", shortfall.message())
		return r.failHardwareRequirements(ctx, logger, b7machine, physicalHost, shortfall.message())
	}

	if miss := checkTargetDisk(b7machine.Spec.TargetDiskRequirements(), report); miss != nil {
		logger.Info("Target disk validation failed (terminal)", "reason", miss.message)
		if miss.inspectorTooOld {
			r.markTerminalFailure(b7machine, infrav1.InspectorContractUnsupportedReason, miss.message)
			return ctrl.Result{}, nil
		}
		return r.failHardwareRequirements(ctx, logger, b7machine, physicalHost, miss.message)
	}

	logger.Info("Hardware validation passed")

	// Terminal: the inspector cannot deploy this machine, and only a new inspector image fixes it.
	if requirement, needed := inspectorRequirementOf(&b7machine.Spec); needed && !requirement.metBy(report) {
		msg := fmt.Sprintf("%s needs an inspector at contract %s or later; the inspection report declared %q",
			requirement.feature, requirement.min, report.ContractVersion)
		logger.Info("Inspector contract is too old for the machine (terminal)",
			"contractVersion", report.ContractVersion, "required", requirement.min.String())
		r.markTerminalFailure(b7machine, infrav1.InspectorContractUnsupportedReason, msg)
		return ctrl.Result{}, nil
	}

	// Mark HostInspectedCondition on PhysicalHost via a spec annotation signal.
	// PhysicalHost owns its own status; we must not call r.Status().Update on it here (BUG-1 fix).
	// The "inspect-complete" value tells the PhysicalHost controller to set StateReady and
	// MarkTrue(HostInspectedCondition) on its next reconcile.
	//
	// The report landing is also when the host's own reconciler writes the host, so this
	// write meets a conflict routinely. writeInspectionRequest retries it in this pass,
	// for as long as the host still holds the report that was validated here.
	validated := report.DeepCopy()
	contended, err := r.writeInspectionRequest(ctx, logger, b7machine, physicalHost, "inspect-complete", func(h *infrav1.PhysicalHost) string {
		switch {
		case h.Status.InspectionPhase != infrav1.InspectionPhaseComplete:
			return "the inspection is no longer complete"
		case !apiequality.Semantic.DeepEqual(h.Status.InspectionReport, validated):
			return "the inspection report is not the one that was validated"
		}
		return ""
	})
	if err != nil {
		return ctrl.Result{}, err
	}
	if contended {
		// Not an error: the host changing is what wakes this machine again (the
		// PhysicalHost watch), and the next pass writes the request.
		logger.Info("The PhysicalHost kept changing under the inspect-complete request; writing it on the next pass", "host", physicalHost.Name)
	}

	return ctrl.Result{RequeueAfter: requeueShortly}, nil
}

// setInspectionRequestAnnotation patches only the annotations of a PhysicalHost to request
// a state transition. The PhysicalHost controller reads the annotation on its next reconcile
// and drives the Status transition, preserving status ownership (BUG-1 fix, Pattern A).
// Uses optimistic locking via MergeFromWithOptions, so it never overwrites another writer's
// change: a conflict is returned (wrapped; apierrors.IsConflict still holds) for the caller to
// retry on a fresh read, as triggerInspection and writeInspectionRequest do.
//
// The request and its binding are written in this one patch, signed by signer (D-037): the
// reconciler acts on a request only with a binding it can recompute from the host's
// bootstrap-token Secret.
func (r *Beskar7MachineReconciler) setInspectionRequestAnnotation(ctx context.Context, logger logr.Logger, physicalHost *infrav1.PhysicalHost, value string, signer *callbackBinder) error {
	base := physicalHost.DeepCopy()
	signer.setAnnotation(physicalHost, InspectionRequestAnnotation, value, "")
	if err := r.Patch(ctx, physicalHost, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
		return fmt.Errorf("failed to set inspection-request annotation %q on PhysicalHost %s: %w", value, physicalHost.Name, err)
	}
	logger.V(1).Info("Set inspection-request annotation", "host", physicalHost.Name, "value", value)
	return nil
}

// setInspectionRequestWithCurrentCredentials writes an inspection request that does not
// follow a mint (inspect-complete, timeout), signed with the credentials the host's
// bootstrap-token Secret holds now (newRequestSigner). Nothing changes the token, the boot
// nonce or the consumer while a run is Inspecting, so a read through this controller's
// cache cannot have missed a change to them. A host whose credentials cannot sign (no
// Secret, one the host does not own, one minted for another machine) is an error: the
// request would only be removed unread.
func (r *Beskar7MachineReconciler) setInspectionRequestWithCurrentCredentials(ctx context.Context, logger logr.Logger, physicalHost *infrav1.PhysicalHost, value string) error {
	signer, err := newRequestSigner(ctx, r.claims(), physicalHost)
	if err != nil {
		return fmt.Errorf("cannot sign inspection-request %q for PhysicalHost %s: %w", value, physicalHost.Name, err)
	}
	return r.setInspectionRequestAnnotation(ctx, logger, physicalHost, value, signer)
}

// writeInspectionRequest writes the inspection request value to a host this
// machine holds while it is Inspecting (inspect-complete, timeout), retrying in
// this pass when the write conflicts with another writer's.
//
// Conflicts are routine. The PhysicalHost reconciler writes the host as the
// inspection report lands, which is when inspect-complete goes out, and
// returning the conflict made controller-runtime log a reconciler error for a
// write the next pass makes without trouble. The write stays optimistic, so it
// never overwrites what the other writer put there.
//
// Every attempt after the first reads the host again and checks that the request
// still applies before it writes: the host is still claimed by b7machine
// (resolveConsumerBeskar7Machine, as the inspect write in triggerInspection
// checks), still Inspecting, and passes extra, which returns why it does not (""
// when it does; nil for none). If it does not, nothing is written, the reason is
// logged at V(1) and the call succeeds: a request must never reach a host that
// has moved on. A read that lags is harmless, since the patch carries its
// resourceVersion and conflicts instead of landing on a newer host.
//
// The request is signed again on every attempt, from the host just read
// (setInspectionRequestWithCurrentCredentials): the binding covers the value and
// the credentials in the host's Secret (D-037), and one computed from an earlier
// read is not reused.
//
// contended reports that every attempt conflicted, which is not an error. Any
// other failure is returned. The log names the host and the value, never the
// binding or the credentials.
func (r *Beskar7MachineReconciler) writeInspectionRequest(ctx context.Context, logger logr.Logger, b7machine *infrav1.Beskar7Machine, physicalHost *infrav1.PhysicalHost, value string, extra func(*infrav1.PhysicalHost) string) (contended bool, err error) {
	host := physicalHost
	attempts := 0
	err = retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		if attempts++; attempts > 1 {
			current := &infrav1.PhysicalHost{}
			var reason string
			switch getErr := r.Get(ctx, client.ObjectKeyFromObject(physicalHost), current); {
			case apierrors.IsNotFound(getErr):
				reason = "the host is gone"
			case getErr != nil:
				return getErr
			default:
				reason = r.inspectionRequestMootReason(b7machine, current, extra)
			}
			if reason != "" {
				logger.V(1).Info("Not writing the inspection request: it no longer applies",
					"host", physicalHost.Name, "value", value, "reason", reason)
				return nil
			}
			logger.V(1).Info("The inspection request conflicted with another write; retrying on a fresh read",
				"host", physicalHost.Name, "value", value, "attempt", attempts)
			host = current
		}
		return r.setInspectionRequestWithCurrentCredentials(ctx, logger, host, value)
	})
	if apierrors.IsConflict(err) {
		return true, nil
	}
	return false, err
}

// inspectionRequestMootReason returns why a request b7machine sends from an
// Inspecting host no longer applies to host, or "" when it still does.
func (r *Beskar7MachineReconciler) inspectionRequestMootReason(b7machine *infrav1.Beskar7Machine, host *infrav1.PhysicalHost, extra func(*infrav1.PhysicalHost) string) string {
	if !r.claimedBy(host, b7machine) {
		return "the host is no longer claimed by this machine"
	}
	if host.Status.State != infrav1.StateInspecting {
		return fmt.Sprintf("the host is %s, not Inspecting", host.Status.State)
	}
	if extra != nil {
		return extra(host)
	}
	return ""
}

// inspectRequestPending reports whether physicalHost carries the "inspect" request this
// controller signed under the credentials signer holds: a request an earlier pass wrote
// for this boot cycle of this claim. One written by hand, or signed under credentials
// since replaced, is not pending, because the PhysicalHost reconciler removes it unread
// and the host would never be booted for it.
func inspectRequestPending(physicalHost *infrav1.PhysicalHost, signer *callbackBinder) bool {
	return physicalHost.Annotations[InspectionRequestAnnotation] == "inspect" &&
		signer.holds(physicalHost, InspectionRequestAnnotation, "")
}

// hardwareShortfall is the first requirement an inspection report misses.
type hardwareShortfall struct {
	check    string
	found    int32
	required int32
	what     string
	unit     string
	// notReported replaces found when the report has nothing to count.
	notReported string
}

func (s *hardwareShortfall) message() string {
	if s.notReported != "" {
		return fmt.Sprintf("insufficient %s: %s, required %d", s.what, s.notReported, s.required)
	}
	return fmt.Sprintf("insufficient %s: found %d%s, required %d%s", s.what, s.found, s.unit, s.required, s.unit)
}

// checkHardwareRequirements aggregates the report's CPU cores, memory and disk
// and compares them with reqs, checking CPU, memory, disk, then PCI devices. It returns
// nil when the report meets them (or reqs is nil). Memory entries whose capacity
// cannot be parsed count as zero and are returned as errors for the caller to log.
// MinDiskGB is the sum over all inspected disks, not any single disk.
func checkHardwareRequirements(reqs *infrav1.HardwareRequirements, report *infrav1.InspectionReport) (*hardwareShortfall, []error) {
	if reqs == nil || report == nil {
		return nil, nil
	}
	var totalCores int32
	for _, cpu := range report.CPUs {
		totalCores += cpu.Cores
	}
	if reqs.MinCPUCores > 0 && totalCores < reqs.MinCPUCores {
		return &hardwareShortfall{check: "MinCPUCores", found: totalCores, required: reqs.MinCPUCores, what: "CPU cores"}, nil
	}

	var totalMemoryGB int32
	var errs []error
	for _, mem := range report.Memory {
		memGB, err := parseMemoryCapacityGB(mem.Capacity)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		totalMemoryGB += int32(memGB)
	}
	if reqs.MinMemoryGB > 0 && totalMemoryGB < reqs.MinMemoryGB {
		return &hardwareShortfall{check: "MinMemoryGB", found: totalMemoryGB, required: reqs.MinMemoryGB, what: "memory", unit: " GB"}, errs
	}

	if reqs.MinDiskGB > 0 {
		var totalDisk int32
		for _, disk := range report.Disks {
			totalDisk += disk.SizeGB
		}
		if totalDisk < reqs.MinDiskGB {
			return &hardwareShortfall{check: "MinDiskGB", found: totalDisk, required: reqs.MinDiskGB, what: "disk space", unit: " GB"}, errs
		}
	}
	return checkPCIRequirements(reqs.PCIDevices, report), errs
}

// claimTimeHardwareMatching reports whether the machine filters claim
// candidates by hardware. With no requirement set there is nothing to match.
func claimTimeHardwareMatching(b7machine *infrav1.Beskar7Machine) bool {
	reqs := b7machine.Spec.HardwareRequirements
	return reqs != nil && reqs.MatchAt == infrav1.HardwareMatchAtClaim &&
		(reqs.MinCPUCores > 0 || reqs.MinMemoryGB > 0 || reqs.MinDiskGB > 0 || len(reqs.PCIDevices) > 0 ||
			reqs.TargetDisk != nil)
}

type claimSkipReason int

const (
	claimSkipNone claimSkipReason = iota
	claimSkipNetworkData
	claimSkipNoReport
	claimSkipHardware
	claimSkipNoPCIDevices
)

// claimSkip says whether the claim passes over an Available host, and why.
func claimSkip(b7machine *infrav1.Beskar7Machine, host *infrav1.PhysicalHost) (claimSkipReason, string) {
	if hostWaitingForNetworkData(host) {
		return claimSkipNetworkData, networkDataWaitMessage(host)
	}
	if !claimTimeHardwareMatching(b7machine) {
		return claimSkipNone, ""
	}
	report := host.Status.InspectionReport
	if report == nil {
		return claimSkipNoReport, "no inspection report"
	}
	shortfall, _ := checkHardwareRequirements(b7machine.Spec.HardwareRequirements, report)
	if shortfall != nil && shortfall.notReported != "" {
		return claimSkipNoPCIDevices, shortfall.message()
	}
	if shortfall != nil {
		return claimSkipHardware, shortfall.message()
	}

	// The stored targetDisk may come from a run without these requirements, so any disk that fits will do.
	if reqs := b7machine.Spec.TargetDiskRequirements(); reqs != nil && !anyDiskMatches(reqs, report.Disks) {
		return claimSkipHardware, "no reported disk meets " + describeTargetDisk(reqs)
	}

	return claimSkipNone, ""
}

// claimConstraintDescription names what a NoMatchingPhysicalHost wait is
// waiting on: the placement constraint, the claim-time hardware requirements,
// or both.
func claimConstraintDescription(b7machine *infrav1.Beskar7Machine, placement labels.Selector) string {
	var parts []string
	if placement != nil {
		parts = append(parts, "the placement constraint "+placement.String())
	}
	if claimTimeHardwareMatching(b7machine) {
		reqs := b7machine.Spec.HardwareRequirements
		var mins []string
		if reqs.MinCPUCores > 0 {
			mins = append(mins, fmt.Sprintf("minCPUCores=%d", reqs.MinCPUCores))
		}
		if reqs.MinMemoryGB > 0 {
			mins = append(mins, fmt.Sprintf("minMemoryGB=%d", reqs.MinMemoryGB))
		}
		if reqs.MinDiskGB > 0 {
			mins = append(mins, fmt.Sprintf("minDiskGB=%d", reqs.MinDiskGB))
		}
		for _, req := range reqs.PCIDevices {
			mins = append(mins, describePCIRequirement(req))
		}
		if reqs.TargetDisk != nil {
			mins = append(mins, describeTargetDisk(reqs.TargetDisk))
		}
		parts = append(parts, "the hardware requirements (matchAt: Claim, "+strings.Join(mins, ", ")+")")
	}
	return strings.Join(parts, " and ")
}

// parseMemoryCapacityGB converts a BMC-reported capacity string to whole decimal gigabytes.
//
// Convention: IEC binary suffixes (GiB, MiB, TiB) are treated as powers of 1024; SI suffixes
// (GB, MB, TB) are treated as powers of 1000. Both are converted to decimal GB (÷1e9) so that
// the resulting integer aligns with the operator-supplied MinMemoryGB threshold (which users
// express in round decimal numbers, e.g. "32 GB" on a datasheet). Fractional GB is truncated.
//
// Accepts: "32GB", "32 GB", "32GiB", "32 GiB", "32768MB", "32768 MiB", "1TB", "1TiB".
// Rejects: bare numbers without unit ("32"), unknown/unsupported units, empty string.
//
// Implementation: strip a trailing 'B' so that "32GB"→"32G" and "32GiB"→"32Gi", validate
// the resulting suffix against an explicit allowlist, then hand the normalised string to
// resource.ParseQuantity, which handles both SI (G=1e9) and IEC (Gi=2^30) correctly.
// The trailing-B strip and allowlist are both necessary: Kubernetes Quantity syntax uses G/Gi
// (not GB/GiB), and resource.ParseQuantity accepts any prefix letter (e.g. 'P' for peta)
// which we do not want to silently accept.
func parseMemoryCapacityGB(s string) (int, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, fmt.Errorf("empty capacity string")
	}

	// Strip internal spaces (e.g. "32 GB" → "32GB"), then normalise the unit suffix.
	noSpace := strings.ReplaceAll(s, " ", "")

	// Strip trailing 'B' so "32GB"→"32G", "32GiB"→"32Gi", "32MB"→"32M", "32MiB"→"32Mi".
	// Only strip when the character before 'B' is also a letter — this avoids turning a
	// hypothetical bare "32B" (32 bytes) into "32", which resource.ParseQuantity would
	// accept as 32 bytes instead of returning an error.
	quantityStr := noSpace
	if len(quantityStr) >= 2 && quantityStr[len(quantityStr)-1] == 'B' {
		prev := quantityStr[len(quantityStr)-2]
		if (prev >= 'A' && prev <= 'Z') || (prev >= 'a' && prev <= 'z') {
			quantityStr = quantityStr[:len(quantityStr)-1]
		}
	}

	// Validate the suffix against an explicit allowlist. This prevents:
	//  - bare integers ("32" → resource.ParseQuantity returns 32 bytes silently)
	//  - unsupported SI prefixes ("32P" = peta, accepted by resource.ParseQuantity)
	// Allowed suffixes after trailing-B strip: G, Gi, M, Mi, T, Ti.
	allowedSuffixes := []string{"Gi", "Mi", "Ti", "G", "M", "T"}
	suffixOK := false
	for _, sfx := range allowedSuffixes {
		if strings.HasSuffix(quantityStr, sfx) {
			suffixOK = true
			break
		}
	}
	if !suffixOK {
		return 0, fmt.Errorf("capacity %q has unsupported unit suffix; expected GB, GiB, MB, MiB, TB, or TiB", s)
	}

	q, err := resource.ParseQuantity(quantityStr)
	if err != nil {
		return 0, fmt.Errorf("cannot parse memory capacity %q: %w", s, err)
	}

	bytes := q.Value() // exact int64 bytes (SI G = 1e9, IEC Gi = 2^30)
	if bytes <= 0 {
		return 0, fmt.Errorf("memory capacity %q parsed to non-positive value %d", s, bytes)
	}

	return int(bytes / 1_000_000_000), nil
}

func (r *Beskar7MachineReconciler) recordClaim(b7machine *infrav1.Beskar7Machine, host *infrav1.PhysicalHost) {
	r.recentClaims.Store(b7machine.UID, client.ObjectKeyFromObject(host))
}

func (r *Beskar7MachineReconciler) forgetClaim(b7machine *infrav1.Beskar7Machine) {
	r.recentClaims.Delete(b7machine.UID)
}

// recordedHost reads the recorded host from the API server, since the cache may not have seen the claim yet.
func (r *Beskar7MachineReconciler) recordedHost(ctx context.Context, b7machine *infrav1.Beskar7Machine, forRelease bool) (*infrav1.PhysicalHost, error) {
	value, ok := r.recentClaims.Load(b7machine.UID)
	if !ok {
		return nil, nil
	}
	key := value.(client.ObjectKey)
	host := &infrav1.PhysicalHost{}
	err := r.liveReader().Get(ctx, key, host)
	if apierrors.IsNotFound(err) {
		r.forgetClaim(b7machine)
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !r.holds(host, b7machine, forRelease) {
		r.forgetClaim(b7machine)
		return nil, nil
	}
	return host, nil
}

func (r *Beskar7MachineReconciler) holds(host *infrav1.PhysicalHost, b7machine *infrav1.Beskar7Machine, forRelease bool) bool {
	if host.Namespace == b7machine.Namespace {
		return r.claimedBy(host, b7machine)
	}
	return r.looksThroughPool(b7machine, forRelease) && provesPoolClaim(host, b7machine)
}

func (r *Beskar7MachineReconciler) looksThroughPool(b7machine *infrav1.Beskar7Machine, forRelease bool) bool {
	return b7machine.Spec.PoolRef != "" && (forRelease || r.HostPools)
}

func (r *Beskar7MachineReconciler) liveReader() client.Reader {
	if r.APIReader != nil {
		return r.APIReader
	}
	return r.Client
}
