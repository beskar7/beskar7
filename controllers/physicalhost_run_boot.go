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
	"time"

	"github.com/stmcginnis/gofish/schemas"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/cluster-api/util/conditions"
	"sigs.k8s.io/controller-runtime/pkg/client"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	internalredfish "github.com/beskar7/beskar7/internal/redfish"
)

// Boot clock of an onboarding or cleaning run: the lastTransitionTime of InspectorBooted=False. It starts with
// the run and starts again at the first refused boot after an outage of the BMC.

const (
	bootPendingMessage = "Waiting for the BMC to boot the inspector"
	// bootRefusedMessage is the same on every attempt, since every status change wakes the reconciler at once.
	bootRefusedMessage = "The BMC refused the boot; check the controller logs for the cause"
)

// startBootClock marks the run on host as not booted, with a fresh transition time.
func startBootClock(host *infrav1.PhysicalHost) {
	conditions.Delete(host, infrav1.InspectorBootedCondition)
	setFalse(host, infrav1.InspectorBootedCondition, infrav1.BootPendingReason, bootPendingMessage)
}

// saveBootClock saves host's status changes since base at once, since the patch helper keeps the old
// lastTransitionTime of a condition whose status stays the same; on error it resets host to base.
func (r *PhysicalHostReconciler) saveBootClock(ctx context.Context, host, base *infrav1.PhysicalHost) error {
	return r.saveRunStatus(ctx, host, base, client.MergeFrom(base))
}

// saveBootClockIfUnchanged is saveBootClock with a Conflict error when the host changed since it was read.
func (r *PhysicalHostReconciler) saveBootClockIfUnchanged(ctx context.Context, host, base *infrav1.PhysicalHost) error {
	return r.saveRunStatus(ctx, host, base, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{}))
}

func (r *PhysicalHostReconciler) saveRunStatus(ctx context.Context, host, base *infrav1.PhysicalHost, patch client.Patch) error {
	if err := r.Status().Patch(ctx, host, patch); err != nil {
		base.DeepCopyInto(host)
		return err
	}
	return nil
}

// markInspectorBooted records that the BMC accepted the run's boot.
func markInspectorBooted(host *infrav1.PhysicalHost) {
	setTrue(host, infrav1.InspectorBootedCondition, infrav1.InspectorBootedReason)
}

// stopBootClock removes a pending or held InspectorBooted, when the run ends before its boot or waits out a BMC
// outage.
func stopBootClock(host *infrav1.PhysicalHost) {
	if bootPending(host) != nil || bootHeld(host) {
		conditions.Delete(host, infrav1.InspectorBootedCondition)
	}
}

// forgetBootOnClaim removes InspectorBooted from a claimed host, since it describes an unclaimed host's run.
func forgetBootOnClaim(host *infrav1.PhysicalHost) {
	if host.Spec.ConsumerRef == nil {
		return
	}
	conditions.Delete(host, infrav1.InspectorBootedCondition)
}

// bootPending returns InspectorBooted when it is False with BootPendingReason, or nil.
func bootPending(host *infrav1.PhysicalHost) *metav1.Condition {
	c := conditions.Get(host, infrav1.InspectorBootedCondition)
	if c == nil || c.Status != metav1.ConditionFalse || c.Reason != infrav1.BootPendingReason {
		return nil
	}
	return c
}

// bootTimedOut records a failed boot attempt and reports whether timeout has passed on the run's boot clock.
func bootTimedOut(host *infrav1.PhysicalHost, err error, timeout time.Duration) bool {
	if bootPending(host) == nil {
		// A run after a BMC outage, or started before the condition existed, counts from its first failed attempt.
		startBootClock(host)
	}
	setFalse(host, infrav1.InspectorBootedCondition, infrav1.BootPendingReason, bootRefusedMessage)
	return time.Since(bootPending(host).LastTransitionTime.Time) >= timeout
}

// endBootClock marks a run whose boot never went through within timeout.
func endBootClock(host *infrav1.PhysicalHost, err error, timeout time.Duration) string {
	msg := fmt.Sprintf("The BMC refused the boot for %s (%s)", timeout, describeBootFailure(err))
	setFalse(host, infrav1.InspectorBootedCondition, infrav1.BootTimedOutReason, "%s", msg)
	return msg
}

// describeBootFailure returns a short description of err for the messages a boot timeout writes.
func describeBootFailure(err error) string {
	if desc := internalredfish.DescribeTransientConnectionError(err); desc != "" {
		return desc
	}
	var httpErr *schemas.Error
	if errors.As(err, &httpErr) && httpErr.HTTPReturnedStatusCode != 0 {
		return fmt.Sprintf("HTTP %d", httpErr.HTTPReturnedStatusCode)
	}
	return "BMC error"
}

// powerOffAfterRefusedBoot forces the host off once, since the BMC may have acted on a power-on it refused.
func (r *PhysicalHostReconciler) powerOffAfterRefusedBoot(ctx context.Context, pass hostRunPass) {
	if err := r.powerOffAfterRun(ctx, pass); err != nil {
		pass.Logger.Info("Could not force the host off after its boot timed out; ending the run anyway",
			"run", pass.Run, "err", err.Error())
	}
}
