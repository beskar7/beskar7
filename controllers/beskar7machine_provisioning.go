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
	"github.com/beskar7/beskar7/internal/auth"
	internalmetrics "github.com/beskar7/beskar7/internal/metrics"
	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/cluster-api/util/conditions"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// handlePhysicalHostState processes the PhysicalHost based on its current state.
//
// Every state but Ready writes InfrastructureReady=False. The Ready summary
// skips a condition that is missing, and Cluster API mirrors that summary onto
// the owning Machine, where a MachineHealthCheck times how long it has been
// False. A state that left the condition alone would report the machine Ready
// while its host was still being inspected, and restart that clock when the
// next state set it False again.
func (r *Beskar7MachineReconciler) handlePhysicalHostState(ctx context.Context, logger logr.Logger, b7machine *infrav1.Beskar7Machine, physicalHost *infrav1.PhysicalHost) (ctrl.Result, error) {
	switch physicalHost.Status.State {
	case infrav1.StateReady:
		// OS deployment complete (provisioned callback received); set ProviderID + Ready.
		logger.V(1).Info("PhysicalHost deployment complete and ready")
		return r.handleReadyHost(ctx, logger, b7machine, physicalHost)

	case infrav1.StateDeploying:
		// Inspector is writing the OS image; monitor for completion or timeout (D-015).
		logger.Info("PhysicalHost OS deployment in progress")
		return r.handleDeployingHost(ctx, logger, b7machine, physicalHost)

	case infrav1.StateInspecting:
		// Inspection in progress
		logger.Info("PhysicalHost inspection in progress")
		setFalse(b7machine, infrav1.InfrastructureReadyCondition, infrav1.PhysicalHostNotReadyReason, "PhysicalHost %q is being inspected", physicalHost.Name)
		return r.handleInspectingHost(ctx, logger, b7machine, physicalHost)

	case infrav1.StateInUse:
		// A ProviderID already set means this machine held this host at Ready
		// before — findAndClaimOrGetAssociatedHost never reassociates a
		// non-empty ProviderID with a different host, so the only host it can
		// name is the one that produced it. InUse here is not a fresh claim:
		// most commonly a clusterctl move landed the pair with status
		// stripped (D-028), and the host has not yet run adoptProvisionedClaim
		// to restore Ready. Booting the inspector would wipe and re-inspect
		// hardware that is already serving. Wait instead — the host's own
		// reconcile wakes this machine again through the existing
		// PhysicalHostToBeskar7Machine watch the moment it adopts.
		if b7machine.Spec.ProviderID != "" {
			logger.Info("PhysicalHost claimed but already held by this machine's ProviderID; waiting for host adoption instead of re-inspecting", "physicalhost", physicalHost.Name)
			setFalse(b7machine, infrav1.InfrastructureReadyCondition, infrav1.WaitingForHostAdoptionReason,
				"Waiting for PhysicalHost %q to reassert Ready (already held by this machine's ProviderID)", physicalHost.Name)
			return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
		}
		if hostWaitingForNetworkData(physicalHost) {
			// The host's Secret watch wakes this machine once it is fixed; the
			// requeue is only a backstop.
			logger.Info("PhysicalHost network data cannot be served yet; waiting before booting it", "physicalhost", physicalHost.Name)
			setFalse(b7machine, infrav1.InfrastructureReadyCondition, infrav1.WaitingForNetworkDataReason,
				"Waiting for PhysicalHost %q: %s", physicalHost.Name, networkDataWaitForMachine(b7machine, physicalHost))
			return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
		}
		held, err := r.inspectionBootHeld(ctx, b7machine, physicalHost)
		if err != nil {
			return ctrl.Result{}, err
		}
		if held {
			logger.Info("PhysicalHost boot held by pre-boot hooks; waiting before booting it",
				"physicalhost", physicalHost.Name)
			return ctrl.Result{RequeueAfter: bootHookRequeue}, nil
		}
		// Host claimed, need to trigger inspection
		logger.Info("PhysicalHost claimed, triggering inspection")
		setFalse(b7machine, infrav1.InfrastructureReadyCondition, infrav1.PhysicalHostNotReadyReason, "Starting inspection of PhysicalHost %q", physicalHost.Name)
		return r.triggerInspection(ctx, logger, b7machine, physicalHost)

	case infrav1.StateError:
		if hostWaitingForBMC(physicalHost) {
			// An unreachable BMC is a fact about the world, not about this
			// machine, and it usually clears by itself; a credentials Secret
			// that does not authorise the host's address yet clears when it is
			// annotated. Failing the machine for either would have its
			// replacement wipe and reprovision a host that was never broken.
			// The host's recovery wakes this machine through the PhysicalHost
			// watch; the requeue is only a backstop.
			logger.Info("PhysicalHost cannot use its BMC; waiting for it to recover", "errorMessage", physicalHost.Status.ErrorMessage)
			setFalse(b7machine, infrav1.InfrastructureReadyCondition, infrav1.WaitingForBMCReason,
				"Waiting for PhysicalHost %q: %s", physicalHost.Name, hostErrorForMachine(b7machine, physicalHost))
			return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
		}
		logger.Error(nil, "PhysicalHost is in error state", "errorMessage", physicalHost.Status.ErrorMessage)
		// Distinguish a deploy-reported failure (inspector POST /provision-failed, v4.1) from
		// a Redfish/BMC-level error. The provision-failed handler prefixes ErrorMessage with
		// provisionFailedReasonPrefix; all other error paths do not use that prefix.
		// Using the prefix as the discriminator keeps the distinction simple and avoids adding
		// a new CRD field — the PhysicalHost.Status.ErrorMessage already carries the full
		// sanitized reason that the operator needs to diagnose the failure.
		//
		// An inspection timeout is named here too, although this controller fails the
		// machine itself when it writes the timeout annotation: the annotation reaches
		// the host before that reconcile's own patch, so if the patch does not land the
		// next reconcile finds the host's Error instead.
		reason := infrav1.PhysicalHostErrorReason
		switch {
		case strings.HasPrefix(physicalHost.Status.ErrorMessage, provisionFailedReasonPrefix):
			reason = infrav1.DeploymentFailedReason
		case physicalHost.Status.ErrorMessage == inspectionTimedOutMessage:
			reason = infrav1.InspectionTimedOutReason
		}
		msg := fmt.Sprintf("PhysicalHost %q in error state: %s", physicalHost.Name, hostErrorForMachine(b7machine, physicalHost))
		// markTerminalFailure sets Phase=Failed, Ready=false and
		// InfrastructureReady=False with this reason in one call.
		r.markTerminalFailure(b7machine, reason, msg)
		return ctrl.Result{}, nil

	default:
		logger.Info("PhysicalHost in intermediate state", "hostState", physicalHost.Status.State)
		setFalse(b7machine, infrav1.InfrastructureReadyCondition, infrav1.PhysicalHostNotReadyReason, "PhysicalHost %q is in state: %s", physicalHost.Name, physicalHost.Status.State)
		b7machine.Status.Phase = ptr.To(infrav1.PhasePending)
		return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
	}
}

// hostWaitingForBMC reports whether a PhysicalHost in StateError is there only
// because it cannot use its BMC yet, in one of two ways that do not mean the
// host is broken:
//
//   - It cannot reach the BMC: the one Error the host clears by itself,
//     retrying on a flat interval until the BMC answers. The host publishes
//     that class on its RedfishConnectionReady condition — False with
//     BMCUnreachableReason, which only retryTransientRedfishFailure sets — so
//     this does not have to guess from the error message.
//   - Its credentials Secret does not authorise the host's address
//     (CredentialsNotAuthorizedReason, D-030). Every Secret written before the
//     annotations existed reads this way after an upgrade, and annotating it
//     recovers the host through its Secret watch. Failing the machine instead
//     would have its replacement wipe and reprovision a host that only waited
//     for its operator, and a re-pointed address is refused before anything
//     is sent, so waiting costs nothing.
//
// True counts as waiting as well. The patch helper writes conditions in a call
// of their own, ahead of the rest of status, so a host whose BMC has just
// answered again is published once with the condition True and State still
// Error; failing the machine on that version would bring the outage's damage
// back through a race.
//
// An Error the provisioning run reported — the inspector's /provision-failed
// report, or the inspection timeout — stays terminal whatever the condition
// says (provisioningRunFailed). The host sets it after a successful
// connection, so it normally reads True, and keeps it through a later outage,
// which turns the condition False with BMCUnreachable.
//
// Without the condition the class is unknown, and the Error stays terminal.
func hostWaitingForBMC(physicalHost *infrav1.PhysicalHost) bool {
	if provisioningRunFailed(physicalHost) {
		return false
	}
	cond := conditions.Get(physicalHost, infrav1.RedfishConnectionReadyCondition)
	if cond == nil {
		return false
	}
	switch cond.Status {
	case metav1.ConditionFalse:
		return cond.Reason == infrav1.BMCUnreachableReason || cond.Reason == infrav1.CredentialsNotAuthorizedReason
	case metav1.ConditionTrue:
		return true
	}
	return false
}

// bootClaim identifies the claim a host was booted for: the claiming machine,
// by name and UID, so a machine recreated under the same name is a new claim.
type bootClaim struct {
	machine types.NamespacedName
	uid     types.UID
}

func claimOf(b7machine *infrav1.Beskar7Machine) bootClaim {
	return bootClaim{machine: client.ObjectKeyFromObject(b7machine), uid: b7machine.UID}
}

// bootedForClaim reports whether this controller has booted physicalHost for
// b7machine's current claim.
func (r *Beskar7MachineReconciler) bootedForClaim(physicalHost *infrav1.PhysicalHost, b7machine *infrav1.Beskar7Machine) bool {
	claim, ok := r.booted.Load(physicalHost.UID)
	return ok && claim == claimOf(b7machine)
}

// deploymentTimeout returns the configured deployment timeout (D-015), falling back
// to DefaultDeploymentTimeout when unset (zero). Guards against a zero-value field
// that would otherwise time out every deployment instantly.
func (r *Beskar7MachineReconciler) deploymentTimeout() time.Duration {
	if r.DeploymentTimeout > 0 {
		return r.DeploymentTimeout
	}
	return DefaultDeploymentTimeout
}

// handleDeployingHost monitors the Deploying phase (D-015).
//
// The host is in StateDeploying when the inspector is writing the OS image to disk.
// We requeue every 30 s and enforce a deployment timeout (--deployment-timeout, default
// 20 m) measured from PhysicalHost.Status.DeployingTimestamp. A timeout is terminal:
// the operator must investigate (e.g. the image URL is unreachable, the disk failed).
//
// The transition to StateReady is driven by the provisioned callback handler setting
// ProvisionedRequestAnnotation, which the PhysicalHostReconciler consumes and applies.
// This function does NOT set StateReady — it only waits for it.
//
// A host whose inspector hands the first boot over (contract v5.2) stays Deploying after the
// report until the PhysicalHostReconciler powers it on; that wait is not timed here.
func (r *Beskar7MachineReconciler) handleDeployingHost(ctx context.Context, logger logr.Logger, b7machine *infrav1.Beskar7Machine, physicalHost *infrav1.PhysicalHost) (ctrl.Result, error) {
	logger.Info("Monitoring deployment phase", "deployingTimestamp", physicalHost.Status.DeployingTimestamp)

	// The deployment is over once the report is applied, and the wait for the power-on has no timeout of its own.
	if installedOSBootStarted(physicalHost) {
		// A held first boot shows as WaitingForBootHook, like a held inspection boot.
		reason := infrav1.PhysicalHostNotReadyReason
		if conditions.GetReason(physicalHost, infrav1.InstalledOSBootedCondition) == infrav1.WaitingForBootHookReason {
			reason = infrav1.WaitingForBootHookReason
		}
		b7machine.Status.Phase = ptr.To(infrav1.PhaseProvisioning)
		setFalse(b7machine, infrav1.InfrastructureReadyCondition, reason,
			"PhysicalHost %q is waiting for its first boot: %s", physicalHost.Name,
			conditions.GetMessage(physicalHost, infrav1.InstalledOSBootedCondition))
		return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
	}

	// Enforce the deployment timeout measured from the DeployingTimestamp recorded by
	// the PhysicalHost controller when it processed the inspect-complete annotation.
	if physicalHost.Status.DeployingTimestamp != nil {
		timeout := r.deploymentTimeout()
		elapsed := time.Since(physicalHost.Status.DeployingTimestamp.Time)
		if elapsed > timeout {
			logger.Info("Deployment timed out (terminal)", "elapsed", elapsed, "timeout", timeout)
			msg := fmt.Sprintf("OS deployment did not complete within %s", timeout)
			r.markTerminalFailure(b7machine, DeploymentTimedOutReason, msg)
			return ctrl.Result{}, nil
		}
	}

	b7machine.Status.Phase = ptr.To(infrav1.PhaseProvisioning)
	setFalse(b7machine, infrav1.InfrastructureReadyCondition, infrav1.PhysicalHostNotReadyReason, "PhysicalHost %q is deploying OS image", physicalHost.Name)
	return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
}

// handleReadyHost handles a host that's ready after inspection.
func (r *Beskar7MachineReconciler) handleReadyHost(ctx context.Context, logger logr.Logger, b7machine *infrav1.Beskar7Machine, physicalHost *infrav1.PhysicalHost) (ctrl.Result, error) {
	logger.V(1).Info("Host ready, marking infrastructure as ready")

	// Read before the providerID is set below. clusterctl move drops status
	// but keeps the providerID, so Status.Ready alone cannot tell a moved machine from a new one.
	newRun := !provisionedBefore(b7machine)
	currentProviderID := providerID(physicalHost.Namespace, physicalHost.Name)
	if b7machine.Spec.ProviderID != currentProviderID {
		logger.Info("Setting ProviderID", "ProviderID", currentProviderID)
		b7machine.Spec.ProviderID = currentProviderID
	}

	// Copy addresses from PhysicalHost
	if len(physicalHost.Status.Addresses) > 0 {
		b7machine.Status.Addresses = physicalHost.Status.Addresses
		logger.V(1).Info("Copied network addresses", "count", len(physicalHost.Status.Addresses))
	}

	// Checked before Status.Ready is updated, so a re-reconcile of a machine that
	// is already provisioned does not repeat the steps below.
	firstProvisioning := !b7machine.Status.Ready

	// Mark as ready
	setTrue(b7machine, infrav1.InfrastructureReadyCondition, infrav1.ProvisionedReason)
	b7machine.Status.Ready = true
	// CAPI v1beta2 contract: surface to Machine.status.initialization.infrastructureProvisioned.
	// Without this, CAPI v1.10+ does not advance the Machine past Pending and
	// the parent Cluster never reaches Available.
	b7machine.Status.Initialization.Provisioned = ptr.To(true)
	b7machine.Status.Phase = ptr.To(infrav1.PhaseProvisioned)

	if firstProvisioning {
		// Clear the PXE boot-source override so the host boots from disk on the
		// next power-on (D-015 / issue #2). The inspector already rebooted into
		// the provisioned OS; this is belt-and-suspenders for firmwares that don't
		// consume Once correctly. Best-effort: log on error, don't fail the reconcile.
		rfClient, rfErr := r.getRedfishClientForHost(ctx, logger, physicalHost)
		if rfErr != nil {
			logger.Info("Could not get Redfish client to clear boot override; skipping", "err", rfErr)
		} else {
			if err := rfClient.ClearBootSourceOverride(ctx); err != nil {
				logger.Info("Failed to clear boot source override on first provisioning; continuing", "err", err)
			} else {
				logger.V(1).Info("Cleared boot source override after first provisioning")
			}
			rfClient.Close(ctx)
		}

		if newRun {
			internalmetrics.RecordBeskar7MachineProvisioning(
				b7machine.Namespace,
				internalmetrics.ProvisioningOutcomeSuccess,
				time.Since(b7machine.CreationTimestamp.Time),
			)
		}
	}

	// The machine is Ready either way; a failed write is retried with the
	// reconcile's backoff.
	if err := r.limitBootstrapTokenAfterReady(ctx, logger, b7machine, physicalHost, time.Now()); err != nil {
		logger.Error(err, "Failed to shorten the bootstrap token's life now that the host is Ready")
		return ctrl.Result{}, err
	}

	if firstProvisioning {
		logger.Info("Beskar7Machine infrastructure is ready")
	}
	// NodeProviderIDReconciler links the Node in its own queue; the Ready path never calls a workload cluster.
	return ctrl.Result{}, nil
}

// markTerminalFailure flips Status.Ready to false and Phase to Failed and
// marks InfrastructureReady=False with the terminal reason and message; the
// Ready summary follows, and Cluster API mirrors it into the owning Machine's
// InfrastructureReady condition, which is what a MachineHealthCheck's
// unhealthyMachineConditions can key on (the v1beta2 contract has no
// failureReason/failureMessage: terminal failures are conditions).
//
// Phase=Failed is the terminal marker: Reconcile returns early on it, so a
// failed machine is never healed by a later state change and the history
// stays visible. Callers return ctrl.Result{}, nil after this helper.
//
// reason is also a metric label: pass a constant, never text from a report or
// an error.
func (r *Beskar7MachineReconciler) markTerminalFailure(b7machine *infrav1.Beskar7Machine, reason, message string) {
	// Only record the metrics on the first terminal transition, to avoid
	// double-counting on re-reconciles that call markTerminalFailure again.
	if !isTerminallyFailed(b7machine) {
		if !provisionedBefore(b7machine) {
			internalmetrics.RecordBeskar7MachineProvisioning(
				b7machine.Namespace,
				internalmetrics.ProvisioningOutcomeFailed,
				time.Since(b7machine.CreationTimestamp.Time),
			)
		}
		internalmetrics.RecordTerminalFailure(b7machine.Namespace, reason)
	}
	b7machine.Status.Ready = false
	b7machine.Status.Phase = ptr.To(infrav1.PhaseFailed)
	setFalse(b7machine, infrav1.InfrastructureReadyCondition, reason, "%s", message)
}

// isTerminallyFailed reports whether markTerminalFailure has run: Phase=Failed
// is the marker (InfrastructureReady=False alone also covers a machine that is
// merely not provisioned yet).
func isTerminallyFailed(b7machine *infrav1.Beskar7Machine) bool {
	return ptr.Deref(b7machine.Status.Phase, "") == infrav1.PhaseFailed
}

// bootstrapTokenMinRemaining is the least life a bearer token may have left to
// be handed out again: a nonce fetched at the end of its own life, then a whole
// inspection (D-031). A token with less could expire while the inspector it
// was rendered into is still inspecting.
func (r *Beskar7MachineReconciler) bootstrapTokenMinRemaining() time.Duration {
	return auth.BootNonceLifetime + r.inspectionTimeout()
}

// bootstrapTokenLifetime is the life a fresh bearer token is minted with:
// auth.TokenLifetime, lengthened by however much the configured inspection
// timeout exceeds its default. A fresh token therefore stays reusable
// (bootstrapTokenMinRemaining) for the same 40 minutes after its mint whatever
// that timeout is. Without it, an inspection timeout of 50 minutes or more
// would make every token too short to reuse the moment it was minted, and each
// pass in InUse would replace the token an inspector may already hold (D-024).
func (r *Beskar7MachineReconciler) bootstrapTokenLifetime() time.Duration {
	return auth.TokenLifetime + max(0, r.inspectionTimeout()-DefaultInspectionTimeout)
}

// ensureBootstrapCredentials makes the host's bootstrap-token Secret hold a
// bearer token and a boot nonce bound to b7machine (D-029), minting whichever
// cannot be reused, and writes the Secret at most once.
//
// A credential is reused only when the Secret is already bound to b7machine by
// name and the credential is unexpired; the token must also have enough life
// left to outlast a boot and an inspection (bootstrapTokenMinRemaining), and
// the nonce must be unconsumed. Anything else — a Secret bound to an earlier
// claim, one from before the binding existed, an expired, nearly expired or
// missing credential — mints afresh, so a token captured during one claim
// never serves the next (SEC-13). Re-minting a credential that is still valid
// would invalidate what the inspector or the boot service already holds, which
// is why a valid one is kept.
//
// A Secret under the host's bootstrap-token name that the host does not own is
// refused with errBootstrapSecretNotOwned, never taken over (D-031).
//
// The write carries the resourceVersion of the Secret the decision was made
// from, and a create fails if the Secret appeared meanwhile. A decision made
// from a stale cache therefore fails with a Conflict (or AlreadyExists) instead
// of replacing a newer mint, and the reconcile retries from a fresh read (the
// mint race of D-024). Neither plaintext is ever logged.
//
// It returns the credentials the Secret holds once the call has succeeded: the
// ones it just wrote, or the ones it kept. The caller signs with these (D-037)
// rather than reading the Secret again, which a cache that has not seen the
// write yet would answer with the credentials before it.
func (r *Beskar7MachineReconciler) ensureBootstrapCredentials(
	ctx context.Context,
	logger logr.Logger,
	b7machine *infrav1.Beskar7Machine,
	physicalHost *infrav1.PhysicalHost,
	now time.Time,
) (bootstrapCredentials, error) {
	secret, err := r.getBootstrapTokenSecret(ctx, physicalHost)
	if err != nil {
		return bootstrapCredentials{}, err
	}
	if secret != nil && !bootstrapSecretOwnedBy(secret, physicalHost) {
		return bootstrapCredentials{}, fmt.Errorf("%w: %s", errBootstrapSecretNotOwned, secret.Name)
	}
	creds := readBootstrapCredentials(secret)

	var changed bool
	switch {
	case creds.purpose != credentialPurposeProvision && creds.purpose != credentialPurposeUnset:
		// A cleaning or onboarding run's credentials never carry into a claim.
		logger.Info("Bootstrap credentials were minted for another purpose; minting fresh ones",
			"host", physicalHost.Name, "purpose", creds.purpose)
		creds = bootstrapCredentials{}
	case creds.consumer == "" && (creds.token != "" || creds.nonce != ""):
		logger.Info("Bootstrap credentials carry no consumer binding (written before D-029); minting fresh ones",
			"host", physicalHost.Name)
	case creds.consumer != "" && creds.consumer != b7machine.Name:
		logger.Info("Bootstrap credentials belong to an earlier claim of the host; minting fresh ones",
			"host", physicalHost.Name)
	case creds.consumer == b7machine.Name && creds.consumerKey(physicalHost).Namespace != b7machine.Namespace:
		// A same-named machine in another namespace claimed the host through a pool before.
		logger.Info("Bootstrap credentials belong to a same-named machine in another namespace; minting fresh ones",
			"host", physicalHost.Name)
		creds.consumer = ""
	case creds.consumer == b7machine.Name && creds.consumerUID != string(b7machine.UID):
		// Verification binds by name only, so it survives clusterctl move; a
		// machine recreated under the same name is still a new claim and must
		// not inherit credentials an earlier run may have exposed.
		logger.Info("Bootstrap credentials belong to an earlier machine of the same name; minting fresh ones",
			"host", physicalHost.Name)
		creds.consumer = ""
	}
	if !bootstrapTokenReusable(creds, b7machine.Name, now, r.bootstrapTokenMinRemaining()) {
		token, _, err := auth.MintToken()
		if err != nil {
			return bootstrapCredentials{}, fmt.Errorf("mint bootstrap token: %w", err)
		}
		creds.token, creds.tokenIssuedAt, creds.tokenExpiresAt = token, now, now.Add(r.bootstrapTokenLifetime())
		creds.runEndedHash = ""
		changed = true
	}
	if !bootNonceReusable(creds, physicalHost.Status.Bootstrap, b7machine.Name, now) {
		nonce, _, err := auth.MintToken()
		if err != nil {
			return bootstrapCredentials{}, fmt.Errorf("mint boot nonce: %w", err)
		}
		creds.nonce, creds.nonceExpiresAt = nonce, auth.NonceLifetimeFor(now).Time
		changed = true
	}
	if !changed {
		logger.V(1).Info("Bootstrap credentials still valid and bound to this machine; skipping mint", "host", physicalHost.Name)
		return creds, nil
	}
	creds.consumer, creds.consumerUID, creds.consumerNS = b7machine.Name, string(b7machine.UID), b7machine.Namespace
	// v0.14 knows only an empty purpose for a claim and refuses any other, so a
	// rollback to it, or a v0.14 callback-only instance next to these
	// controllers, would 401 every run in flight on a Secret that says
	// "provision". Write none for one release; writing
	// credentialPurposeProvision is for a later one.
	creds.purpose = credentialPurposeUnset
	if err := r.writeBootstrapCredentials(ctx, logger, physicalHost, secret, creds); err != nil {
		return bootstrapCredentials{}, fmt.Errorf("store bootstrap credentials: %w", err)
	}
	return creds, nil
}

// bootstrapTokenReusable reports whether the bearer token in creds may be kept
// for the Beskar7Machine named consumer: the Secret is bound to that machine
// and the token has an expiry more than minRemaining away. A token with less
// left could be rendered by /boot and then expire while the inspector still
// needs it (D-031). A token the machine's run has cut (limitBootstrapTokenAfterReady,
// limitBootstrapTokenAfterFailure) has at most auth.TokenReadyGrace left, far
// below that margin, so it is never handed out again. Nothing on the
// PhysicalHost is consulted — its status only mirrors the Secret.
func bootstrapTokenReusable(creds bootstrapCredentials, consumer string, now time.Time, minRemaining time.Duration) bool {
	return creds.consumer == consumer && creds.tokenValid(now.Add(minRemaining))
}

// bootNonceReusable reports whether the boot nonce in creds may be kept for the
// Beskar7Machine named consumer: bound to it, unexpired, and not consumed. A
// consumed nonce is never reused (D-009); the consume record in bs counts only
// when it names this nonce's hash (bootNonceConsumed), since Status.Bootstrap
// outlives a claim and an earlier cycle's record must not spend the fresh
// nonce next to it. A record that names no hash might describe this nonce, so
// it counts as well (bootNonceConsumeUnattributed).
func bootNonceReusable(creds bootstrapCredentials, bs *infrav1.BootstrapStatus, consumer string, now time.Time) bool {
	return creds.consumer == consumer && creds.nonceValid(now) &&
		!bootNonceConsumed(bs, auth.Hash(creds.nonce)) &&
		!bootNonceConsumeUnattributed(bs)
}

// getBootstrapTokenSecret returns the host's bootstrap-token Secret, or nil
// when it does not exist. Any other read error is returned so the reconcile
// retries rather than minting over a transient API failure.
func (r *Beskar7MachineReconciler) getBootstrapTokenSecret(ctx context.Context, physicalHost *infrav1.PhysicalHost) (*corev1.Secret, error) {
	secret := &corev1.Secret{}
	key := types.NamespacedName{Namespace: physicalHost.Namespace, Name: bootstrapTokenSecretName(physicalHost.Name)}
	if err := r.Get(ctx, key, secret); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("get bootstrap-token Secret %s: %w", key.Name, err)
	}
	return secret, nil
}

// writeBootstrapCredentials stores creds in the host's bootstrap-token Secret
// (writeBootstrapCredentialsSecret). Neither plaintext is ever logged.
func (r *Beskar7MachineReconciler) writeBootstrapCredentials(
	ctx context.Context,
	logger logr.Logger,
	physicalHost *infrav1.PhysicalHost,
	existing *corev1.Secret,
	creds bootstrapCredentials,
) error {
	if err := writeBootstrapCredentialsSecret(ctx, writeCredentialsParams{
		Client:   r.Client,
		Scheme:   r.Scheme,
		Host:     physicalHost,
		Existing: existing,
		Creds:    creds,
	}); err != nil {
		return err
	}
	logger.Info("Stored bootstrap credentials", "host", physicalHost.Name, "secret", bootstrapTokenSecretName(physicalHost.Name), "consumer", creds.consumer)
	return nil
}

// limitBootstrapTokenAfterReady ends the bearer token's life auth.TokenReadyGrace
// after this controller first sees the host Ready (D-031). Ready means the run
// is over, and nothing calls back after it but the inspector retrying its
// /provisioned report; without this the token kept authenticating callbacks,
// and fetching the host's bootstrap data, for the rest of its mint lifetime.
//
// The token is bound to the machine by name, as the bearer verifier binds it.
// See cutBootstrapToken for what the cut does and does not touch.
func (r *Beskar7MachineReconciler) limitBootstrapTokenAfterReady(
	ctx context.Context,
	logger logr.Logger,
	b7machine *infrav1.Beskar7Machine,
	physicalHost *infrav1.PhysicalHost,
	now time.Time,
) error {
	cut, err := r.cutBootstrapToken(ctx, logger, physicalHost, now, func(creds bootstrapCredentials) bool {
		return creds.consumer == b7machine.Name
	})
	if cut {
		logger.Info("Bootstrap token now expires shortly after the host became Ready", "host", physicalHost.Name, "grace", auth.TokenReadyGrace)
	}
	return err
}

// limitBootstrapTokenAfterFailure ends the bearer token's life
// auth.TokenReadyGrace after this controller first sees the machine terminally
// failed (D-036), the same grace the Ready cut gives: the run is over, and the
// inspector may still be retrying its /provision-failed report. Without it a
// failed machine whose host stays claimed kept a usable token for the rest of
// its mint lifetime, up to an hour.
//
// Called on every pass over a failed machine, so it is idempotent (see
// cutBootstrapToken) and needs nothing but the machine: the host is found the
// way release finds it. A machine that holds no host has no token to cut.
//
// The cut waits while the host is in an Error about its BMC. PROV-1 applies a
// /provisioned report to such a host, because the inspector does not need the
// BMC and finishes the deployment regardless, and the report authenticates with
// this token: cutting it would strand a deployment that finished. The machine
// can be failed in that state (a BMC failure that is not an outage is terminal
// for it), and the cut follows once the host leaves the Error; every change to
// the host reaches this machine through the PhysicalHost watch. An Error the run
// itself reported (provisioningRunFailed) is not one of these.
//
// Unlike the Ready cut, the token must be bound to this very machine, UID
// included, as ensureBootstrapCredentials decides when it keeps one: a Secret
// minted for an earlier machine of the same name belongs to another claim and
// is left alone.
func (r *Beskar7MachineReconciler) limitBootstrapTokenAfterFailure(
	ctx context.Context,
	logger logr.Logger,
	b7machine *infrav1.Beskar7Machine,
	now time.Time,
) error {
	physicalHost, err := r.findClaimedHostForRelease(ctx, logger, b7machine)
	if err != nil {
		return fmt.Errorf("find the host of a failed machine: %w", err)
	}
	if physicalHost == nil {
		return nil
	}
	if bmcErrorKeepsToken(physicalHost) {
		logger.V(1).Info("PhysicalHost is in an Error about its BMC; leaving the bootstrap token alone so a /provisioned report can still land",
			"host", physicalHost.Name)
		return nil
	}
	cut, err := r.cutBootstrapToken(ctx, logger, physicalHost, now, func(creds bootstrapCredentials) bool {
		return creds.consumer == b7machine.Name && creds.consumerUID == string(b7machine.UID)
	})
	if cut {
		logger.Info("Bootstrap token now expires shortly after the machine failed", "host", physicalHost.Name, "grace", auth.TokenReadyGrace)
	}
	return err
}

// bmcErrorKeepsToken reports whether host is in an Error about its BMC, during
// which a failed machine's token is not cut (limitBootstrapTokenAfterFailure).
func bmcErrorKeepsToken(host *infrav1.PhysicalHost) bool {
	return host.Status.State == infrav1.StateError && !provisioningRunFailed(host)
}

// failureEndedRun reports whether b7machine's terminal failure has ended the
// run on host. The token is cut only on the pass after the failure is marked,
// so what serves a run checks this too (#369). It waits as the cut does.
func failureEndedRun(b7machine *infrav1.Beskar7Machine, host *infrav1.PhysicalHost) bool {
	return isTerminallyFailed(b7machine) && !bmcErrorKeepsToken(host)
}

// cutBootstrapToken calls cutBootstrapTokenSecret with this reconciler's client.
func (r *Beskar7MachineReconciler) cutBootstrapToken(
	ctx context.Context,
	logger logr.Logger,
	physicalHost *infrav1.PhysicalHost,
	now time.Time,
	issuedTo func(bootstrapCredentials) bool,
) (bool, error) {
	return cutBootstrapTokenSecret(ctx, cutTokenParams{
		Client:   r.Client,
		Scheme:   r.Scheme,
		Logger:   logger,
		Host:     physicalHost,
		Now:      now,
		IssuedTo: issuedTo,
	})
}

// ensureBootstrapDataReady verifies that the bootstrap Secret named by
// Machine.Spec.Bootstrap.DataSecretName exists. Returns a non-zero ctrl.Result to
// short-circuit the reconcile when bootstrap data is not yet available.
//
// We verify the Secret exists but do not read its bytes — the server-side bootstrap
// endpoint (PR-5.3) fetches the bytes at request time, which correctly handles
// secret rotation between claim and boot.
//
// The host's bootstrap URL is not signalled from here: the PhysicalHost
// reconciler derives it itself and publishes it with the host's credentials.
//
// A provisioned machine (spec.providerID set) is not checked: it no longer needs
// the data, and a later change to that Secret must not fail a serving node. Its
// condition is set True, so a False stored earlier no longer holds Ready down.
func (r *Beskar7MachineReconciler) ensureBootstrapDataReady(
	ctx context.Context,
	logger logr.Logger,
	b7machine *infrav1.Beskar7Machine,
	machine *clusterv1.Machine,
) (ctrl.Result, error) {
	if b7machine.Spec.ProviderID != "" {
		setTrue(b7machine, infrav1.BootstrapDataReadyCondition, infrav1.BootstrapDataReadyReason)
		return ctrl.Result{}, nil
	}
	if machine.Spec.Bootstrap.DataSecretName == nil {
		logger.Info("Waiting for bootstrap data secret name to be set on Machine.Spec.Bootstrap")
		setFalse(b7machine, infrav1.BootstrapDataReadyCondition, infrav1.WaitingForBootstrapDataReason, "Waiting for Machine.Spec.Bootstrap.DataSecretName to be set")
		return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
	}

	secretName := *machine.Spec.Bootstrap.DataSecretName
	secret := &corev1.Secret{}
	secretKey := types.NamespacedName{Namespace: b7machine.Namespace, Name: secretName}
	if err := r.Get(ctx, secretKey, secret); err != nil {
		if apierrors.IsNotFound(err) {
			// Terminal: the bootstrap provider set a secret name that doesn't exist.
			msg := fmt.Sprintf("bootstrap data secret %q not found in namespace %q", secretName, b7machine.Namespace)
			logger.Error(err, msg)
			setFalse(b7machine, infrav1.BootstrapDataReadyCondition, infrav1.BootstrapDataUnavailableReason, "%s", msg)
			r.markTerminalFailure(b7machine, infrav1.BootstrapDataUnavailableReason, msg)
			// Don't requeue — this is terminal until the operator resolves it.
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, fmt.Errorf("failed to get bootstrap data secret %q: %w", secretName, err)
	}

	// Terminal: a Generic config drive places only cloud-config, so the bootstrap config must change.
	if format := unsupportedBootstrapFormat(secret.Data); format != "" && b7machine.Spec.EffectiveTargetImageLayout() == infrav1.TargetImageLayoutGeneric {
		// The format value is capped, since an unbounded one would push the condition message past its limit.
		msg := fmt.Sprintf("bootstrap data secret %q has format %.64q; only %q is supported", secretName, format, bootstrapFormatCloudConfig)
		logger.Info("Bootstrap data format is not supported (terminal)", "secret", secretName, "format", fmt.Sprintf("%.64q", format))
		setFalse(b7machine, infrav1.BootstrapDataReadyCondition, infrav1.BootstrapFormatUnsupportedReason, "%s", msg)
		r.markTerminalFailure(b7machine, infrav1.BootstrapFormatUnsupportedReason, msg)
		return ctrl.Result{}, nil
	}

	setTrue(b7machine, infrav1.BootstrapDataReadyCondition, infrav1.BootstrapDataReadyReason)
	return ctrl.Result{}, nil
}
