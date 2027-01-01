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
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/cluster-api/util/conditions"
	"sigs.k8s.io/controller-runtime/pkg/client"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
)

const (
	eventHostClaimLost = "HostClaimLost"

	// lostClaimRecheck is a fallback: the Beskar7Machine watch wakes the host
	// when its machine is deleted, and a new consumerRef is a host event.
	lostClaimRecheck = time.Minute
)

// holdHostWithLostClaim keeps an unclaimed host out of Available, and so out of
// reach of a claim, a wipe and an onboarding run, while a provisioned
// Beskar7Machine still runs on it (#587). That is a PhysicalHost deleted and
// created again from a manifest without spec.consumerRef, or one whose
// consumerRef was removed by hand. It reports whether it holds the host.
//
// The state is cleared, as on a new host: with the consumerRef back,
// adoptProvisionedClaim makes the host Ready from there, and once the machine is
// deleted, the host goes the way of any new one. The claim is not restored here:
// for a host in another namespace, a providerID alone never proves one
// (adoptsPoolClaim).
//
// A run that has started is left alone: it has the host booted already.
func (r *PhysicalHostReconciler) holdHostWithLostClaim(ctx context.Context, logger logr.Logger, host *infrav1.PhysicalHost) (bool, error) {
	if host.Spec.ConsumerRef != nil || host.Status.State == infrav1.StateCleaning || host.Status.State == infrav1.StateOnboarding {
		return false, nil
	}
	b7machine, err := r.machineOnUnclaimedHost(ctx, host)
	if err != nil {
		return false, fmt.Errorf("look for a Beskar7Machine that runs on the unclaimed host: %w", err)
	}
	if b7machine == nil {
		return false, nil
	}

	message := fmt.Sprintf("Beskar7Machine %s/%s runs on this host, but spec.consumerRef is not set; set it again, or delete the machine",
		b7machine.Namespace, b7machine.Name)
	if conditions.GetReason(host, infrav1.HostAvailableCondition) != infrav1.HostClaimLostReason {
		logger.Info("Holding an unclaimed host that a Beskar7Machine still names in its providerID",
			"beskar7machine", client.ObjectKeyFromObject(b7machine), "previousState", host.Status.State)
		if r.Recorder != nil {
			r.Recorder.Eventf(host, nil, corev1.EventTypeWarning, eventHostClaimLost, "Hold", "%s", message)
		}
	}
	r.updateStatus(host, infrav1.StateNone, false, "")
	setFalse(host, infrav1.HostAvailableCondition, infrav1.HostClaimLostReason, "%s", message)
	return true, nil
}

// machineOnUnclaimedHost returns a Beskar7Machine whose providerID names host,
// or nil. Only handleReadyHost writes a providerID, once the host is Ready under
// the machine's claim.
//
// Whoever may create a Beskar7Machine can write any providerID into it, so one in
// another namespace counts only where it could claim the host: through a pool
// that has host as a member and grants that namespace.
func (r *PhysicalHostReconciler) machineOnUnclaimedHost(ctx context.Context, host *infrav1.PhysicalHost) (*infrav1.Beskar7Machine, error) {
	own := &infrav1.Beskar7MachineList{}
	if err := r.List(ctx, own, client.InNamespace(host.Namespace)); err != nil {
		return nil, err
	}
	for i := range own.Items {
		if runs, err := r.runsOn(ctx, &own.Items[i], host); err != nil || runs {
			return &own.Items[i], err
		}
	}
	if !r.HostPools {
		return nil, nil
	}
	for _, name := range hostPools(host) {
		pool, err := getPool(ctx, r.Client, name)
		if err != nil {
			return nil, err
		}
		if pool == nil || !poolMember(host, pool) {
			continue
		}
		pooled := &infrav1.Beskar7MachineList{}
		if err := r.List(ctx, pooled, client.MatchingFields{Beskar7MachinePoolRefIndex: name}); err != nil {
			return nil, err
		}
		for i := range pooled.Items {
			b7machine := &pooled.Items[i]
			runs, err := r.runsOn(ctx, b7machine, host)
			if err != nil {
				return nil, err
			}
			if !runs {
				continue
			}
			granted, err := poolGrants(ctx, r.Client, pool, b7machine.Namespace)
			if err != nil {
				return nil, err
			}
			if granted {
				return b7machine, nil
			}
		}
	}
	return nil, nil
}

// runsOn reports whether b7machine, read from the cache, names host in its
// providerID and is not being deleted. A release clears the claim before the
// machine is gone, and the cache may show the released host before it shows the
// deletion, so a match is confirmed with the API server.
func (r *PhysicalHostReconciler) runsOn(ctx context.Context, b7machine *infrav1.Beskar7Machine, host *infrav1.PhysicalHost) (bool, error) {
	names := func(m *infrav1.Beskar7Machine) bool {
		return m.DeletionTimestamp.IsZero() && m.Spec.ProviderID == providerID(host.Namespace, host.Name)
	}
	if !names(b7machine) {
		return false, nil
	}
	current := &infrav1.Beskar7Machine{}
	if err := r.bindingReader().Get(ctx, client.ObjectKeyFromObject(b7machine), current); err != nil {
		return false, client.IgnoreNotFound(err)
	}
	return names(current), nil
}
