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
	"sync"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/cluster-api/util/conditions"
	ctrl "sigs.k8s.io/controller-runtime"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
)

// Concurrency cap on onboarding runs (--max-concurrent-host-inspections).

const (
	// DefaultMaxConcurrentHostInspections is the default cap on onboarding runs at once; zero means no cap.
	DefaultMaxConcurrentHostInspections = 5

	// onboardingSlotTTL is how long a started run is counted before the cache shows it.
	onboardingSlotTTL = time.Minute
	// onboardingSlotWaitRequeue is how often a host waiting for a free slot is looked at.
	onboardingSlotWaitRequeue = onboardingPollInterval
	// onboardingWaitMessage is status.inspection.message while a host waits for a free slot.
	onboardingWaitMessage = "Waiting for a free onboarding slot"
	// onboardingHookWaitMessage is status.inspection.message while a host's run waits for its pre-boot hooks.
	onboardingHookWaitMessage = "Waiting for pre-boot hooks"
)

// onboardingSlots holds the hosts this process started a run on that the cache may not show as Onboarding yet.
type onboardingSlots struct {
	mu     sync.Mutex
	recent map[types.UID]time.Time
}

// slotCountParams is the input of onboardingSlots.reserve.
type slotCountParams struct {
	Host       *infrav1.PhysicalHost
	Hosts      []infrav1.PhysicalHost
	Max        int
	Now        time.Time
	SlotMaxAge time.Duration
}

// reserve counts the runs in progress and takes a slot for Host when one is free; it returns the count and the verdict.
func (s *onboardingSlots) reserve(p slotCountParams) (int, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.recent == nil {
		s.recent = map[types.UID]time.Time{}
	}
	cachedStates := make(map[types.UID]string, len(p.Hosts))
	running := 0
	for i := range p.Hosts {
		cachedStates[p.Hosts[i].UID] = p.Hosts[i].Status.State
		if holdsOnboardingSlot(&p.Hosts[i]) {
			running++
		}
	}
	for uid, startedAt := range s.recent {
		state, known := cachedStates[uid]
		if !known || state != infrav1.StateAvailable || p.Now.Sub(startedAt) >= p.SlotMaxAge {
			delete(s.recent, uid)
			continue
		}
		if uid != p.Host.UID {
			running++
		}
	}
	if running >= p.Max {
		return running, false
	}
	s.recent[p.Host.UID] = p.Now
	return running, true
}

// holdsOnboardingSlot reports whether host's run counts against the cap: Onboarding, not paused and its BMC not
// known to be down. A run held by a pre-boot hook keeps counting, since it boots as soon as the hook goes.
func holdsOnboardingSlot(host *infrav1.PhysicalHost) bool {
	return host.Status.State == infrav1.StateOnboarding && !isPaused(host) &&
		!conditions.IsFalse(host, infrav1.RedfishConnectionReadyCondition)
}

// clearOnboardingWait removes the wait message from a host that no longer wants a run.
func clearOnboardingWait(host *infrav1.PhysicalHost) {
	if host.Status.Inspection == nil {
		return
	}
	msg := host.Status.Inspection.Message
	if strings.HasPrefix(msg, onboardingWaitMessage) || strings.HasPrefix(msg, onboardingHookWaitMessage) {
		host.Status.Inspection.Message = ""
	}
}

// waitForBootHooks leaves a host with pre-boot hooks Available with no run, so it takes no slot until they go.
func waitForBootHooks(logger logr.Logger, host *infrav1.PhysicalHost) (ctrl.Result, bool) {
	owners := host.PreBootHookOwners()
	if len(owners) == 0 {
		return ctrl.Result{}, false
	}
	host.EnsureInspectionStatus().Message = fmt.Sprintf("%s: %s", onboardingHookWaitMessage, strings.Join(owners, ", "))
	logger.V(1).Info("Onboarding run waits for pre-boot hooks", "owners", owners)
	return ctrl.Result{RequeueAfter: bootHookRequeue}, true
}

// release frees the slot of a host whose run did not start.
func (s *onboardingSlots) release(uid types.UID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.recent, uid)
}

// startOnboarding starts a run on host once it has no pre-boot hooks and a slot under the cap is free, or leaves
// it waiting.
func (r *PhysicalHostReconciler) startOnboarding(ctx context.Context, logger logr.Logger, host *infrav1.PhysicalHost) (ctrl.Result, error) {
	if result, wait := waitForBootHooks(logger, host); wait {
		return result, nil
	}
	if r.MaxConcurrentHostInspections <= 0 {
		return r.enterOnboarding(ctx, logger, host)
	}
	hosts := &infrav1.PhysicalHostList{}
	if err := r.List(ctx, hosts); err != nil {
		return ctrl.Result{}, fmt.Errorf("list PhysicalHosts to count onboarding runs: %w", err)
	}
	running, ok := r.onboardingSlots.reserve(slotCountParams{
		Host:       host,
		Hosts:      hosts.Items,
		Max:        r.MaxConcurrentHostInspections,
		Now:        time.Now(),
		SlotMaxAge: onboardingSlotTTL,
	})
	if !ok {
		status := host.EnsureInspectionStatus()
		if !strings.HasPrefix(status.Message, onboardingWaitMessage) {
			r.onboardingEvent(host, corev1.EventTypeNormal, eventOnboardingWaiting,
				fmt.Sprintf("%s: %d of %d runs in progress", onboardingWaitMessage, running, r.MaxConcurrentHostInspections))
		}
		status.Message = fmt.Sprintf("%s (%d/%d running)", onboardingWaitMessage, running, r.MaxConcurrentHostInspections)
		logger.V(1).Info("Onboarding cap reached; waiting", "running", running, "max", r.MaxConcurrentHostInspections)
		return ctrl.Result{RequeueAfter: onboardingSlotWaitRequeue}, nil
	}
	result, err := r.enterOnboarding(ctx, logger, host)
	if host.Status.State != infrav1.StateOnboarding {
		r.onboardingSlots.release(host.UID)
	}
	return result, err
}
