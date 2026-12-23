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
	"fmt"
	"strings"
	"time"

	"github.com/go-logr/logr"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/cluster-api/util/conditions"
	"sigs.k8s.io/controller-runtime/pkg/client"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
)

// Pre-boot hooks: while a PhysicalHost carries a PreBootHookAnnotationPrefix key, Beskar7 starts no boot on it.
// Removing the last key reconciles the host and its machine at once, so the requeue is only a backstop.

const (
	// bootHookRequeue is how often a held boot is looked at when no event comes.
	bootHookRequeue = 5 * time.Minute
	// bootHeldMessagePrefix starts the message of a run whose boot is held.
	bootHeldMessagePrefix = "Boot held by "
)

// bootHoldOwners returns the pre-boot hook owners of host as the API server holds it now.
func bootHoldOwners(ctx context.Context, reader client.Reader, host *infrav1.PhysicalHost) ([]string, error) {
	live := &infrav1.PhysicalHost{}
	if err := reader.Get(ctx, client.ObjectKeyFromObject(host), live); err != nil {
		return nil, fmt.Errorf("read the PhysicalHost's pre-boot hooks: %w", err)
	}
	return live.PreBootHookOwners(), nil
}

// hasBootHook reports whether host, as this pass read it, carries a pre-boot hook.
func hasBootHook(host *infrav1.PhysicalHost) bool {
	return len(host.PreBootHookOwners()) > 0
}

// runBootHold says how a held onboarding or cleaning run shows on its host.
type runBootHold struct {
	// Condition is the run's own condition: HostCleaned or HardwareInventoried.
	Condition string
	// PendingReason and PendingMessage are what Condition goes back to when the hold ends.
	PendingReason  string
	PendingMessage string
	// MirrorToInspection copies Condition's message into status.inspection.message.
	MirrorToInspection bool
	// RetireCredentials clears the run's token and nonce, so /boot serves nothing while the hold lasts.
	RetireCredentials retireRunCredentials
}

// retireRunCredentials is the PhysicalHostReconciler method that retires one kind of run's credentials.
type retireRunCredentials func(*PhysicalHostReconciler, context.Context, logr.Logger, *infrav1.PhysicalHost) error

var (
	cleaningBootHold = runBootHold{
		Condition:         infrav1.HostCleanedCondition,
		PendingReason:     infrav1.CleaningPendingReason,
		PendingMessage:    cleaningPendingMessage,
		RetireCredentials: (*PhysicalHostReconciler).retireCleaningCredentials,
	}
	onboardingBootHold = runBootHold{
		Condition:          infrav1.HardwareInventoriedCondition,
		PendingReason:      infrav1.OnboardingInProgressReason,
		PendingMessage:     onboardingPendingMessage,
		MirrorToInspection: true,
		RetireCredentials:  (*PhysicalHostReconciler).retireInspectCredentials,
	}
)

// bootHoldWait returns how long the run's boot on host waits for pre-boot hooks, zero to boot now. A hold that
// starts or ends is saved at once and boots nothing this pass, so its InspectorBooted time is fresh. Every held
// pass retires the run's credentials, since a hook can come after they were minted.
func (r *PhysicalHostReconciler) bootHoldWait(ctx context.Context, pass hostRunPass, hold runBootHold) (time.Duration, error) {
	host := pass.Host
	owners, err := bootHoldOwners(ctx, r.bindingReader(), host)
	if err != nil {
		return 0, err
	}
	wasHeld := bootHeld(host)
	condHeld := runConditionHeld(host, hold)
	if len(owners) == 0 && !wasHeld && !condHeld {
		return 0, nil
	}
	base := host.DeepCopy()

	if len(owners) > 0 && hold.RetireCredentials != nil {
		if err := hold.RetireCredentials(r, ctx, pass.Logger, host); err != nil {
			return 0, fmt.Errorf("retire the held run's credentials: %w", err)
		}
	}

	if len(owners) == 0 {
		endBootHold(host, hold)
	} else {
		startBootHold(host, hold, owners)
	}
	if hold.MirrorToInspection {
		host.EnsureInspectionStatus().Message = conditions.GetMessage(host, hold.Condition)
	}
	if wasHeld && len(owners) > 0 {
		pass.Logger.V(1).Info("Boot held by pre-boot hooks", "message", conditions.GetMessage(host, hold.Condition))
		return bootHookRequeue, nil
	}
	if err := r.saveBootClock(ctx, host, base); err != nil {
		return 0, fmt.Errorf("save the pre-boot hold: %w", err)
	}
	if len(owners) == 0 {
		pass.Logger.Info("Pre-boot hooks removed; booting the run on the next pass")
		return requeueShortly, nil
	}
	pass.Logger.Info("Boot held by pre-boot hooks", "owners", owners)
	return bootHookRequeue, nil
}

// startBootHold marks the run on host as held by owners. The hold's start is InspectorBooted's lastTransitionTime.
func startBootHold(host *infrav1.PhysicalHost, hold runBootHold, owners []string) {
	since := metav1.Now()
	if bootHeld(host) {
		since = conditions.Get(host, infrav1.InspectorBootedCondition).LastTransitionTime
	}
	// A fixed start time, never an age, keeps the status still between passes.
	msg := fmt.Sprintf("%s%s since %s", bootHeldMessagePrefix, strings.Join(owners, ", "),
		since.UTC().Format(time.RFC3339))
	if !bootHeld(host) {
		// Deleted first, since a False InspectorBooted would keep its old lastTransitionTime.
		conditions.Delete(host, infrav1.InspectorBootedCondition)
	}
	setFalse(host, infrav1.InspectorBootedCondition, infrav1.WaitingForBootHookReason, "%s", msg)
	setFalse(host, hold.Condition, infrav1.WaitingForBootHookReason, "%s", msg)
}

// endBootHold starts the boot clock of a run whose hold has just ended, so its timeout counts from the boot.
func endBootHold(host *infrav1.PhysicalHost, hold runBootHold) {
	startBootClock(host)
	setFalse(host, hold.Condition, hold.PendingReason, "%s", hold.PendingMessage)
}

// bootHeld reports whether InspectorBooted says the run waits for pre-boot hooks.
func bootHeld(host *infrav1.PhysicalHost) bool {
	return conditions.IsFalse(host, infrav1.InspectorBootedCondition) &&
		conditions.GetReason(host, infrav1.InspectorBootedCondition) == infrav1.WaitingForBootHookReason
}

// runConditionHeld reports whether the run's own condition records a pre-boot hold.
// During a BMC outage InspectorBooted is removed so outage time does not count against
// the boot clock, while the run condition retains WaitingForBootHook.
func runConditionHeld(host *infrav1.PhysicalHost, hold runBootHold) bool {
	return conditions.IsFalse(host, hold.Condition) &&
		conditions.GetReason(host, hold.Condition) == infrav1.WaitingForBootHookReason
}

// inspectionBootHeld reports whether the claimed host's inspection boot waits for pre-boot hooks, and says so on
// b7machine. A boot this process already sent for the claim is not held: the inspector is on its way.
func (r *Beskar7MachineReconciler) inspectionBootHeld(ctx context.Context, b7machine *infrav1.Beskar7Machine, host *infrav1.PhysicalHost) (bool, error) {
	if r.bootedForClaim(host, b7machine) {
		return false, nil
	}
	owners, err := bootHoldOwners(ctx, r.liveReader(), host)
	if err != nil || len(owners) == 0 {
		return false, err
	}
	setFalse(b7machine, infrav1.InfrastructureReadyCondition, infrav1.WaitingForBootHookReason,
		"Waiting for PhysicalHost %q: boot held by %s", host.Name, strings.Join(owners, ", "))
	if err := r.expireUnbootedClaimNonce(ctx, b7machine, host); err != nil {
		return true, err
	}

	return true, nil
}

// heldHostsLast returns hosts with the ones that carry a pre-boot hook moved last, each group in its order.
func heldHostsLast(hosts []infrav1.PhysicalHost) []infrav1.PhysicalHost {
	free := make([]infrav1.PhysicalHost, 0, len(hosts))
	var held []infrav1.PhysicalHost
	for i := range hosts {
		if hasBootHook(&hosts[i]) {
			held = append(held, hosts[i])
			continue
		}
		free = append(free, hosts[i])
	}
	return append(free, held...)
}
