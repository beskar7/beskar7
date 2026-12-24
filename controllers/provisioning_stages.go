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
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	internalmetrics "github.com/beskar7/beskar7/internal/metrics"
)

// provisionedBefore reports whether b7machine has already been provisioned: its
// providerID is set only when its host is Ready. What ends for such a machine
// is not a provisioning run, so the provisioning metrics leave it out.
func provisionedBefore(b7machine *infrav1.Beskar7Machine) bool {
	return b7machine.Spec.ProviderID != ""
}

// stageDuration is the time a provisioning run spent in one stage.
type stageDuration struct {
	stage    internalmetrics.ProvisioningStage
	duration time.Duration
}

// provisioningStages splits a run that ended at end into the stages it reached,
// from the times the PhysicalHost records and clears again on release. host is
// nil for a run that ended before it held one.
func provisioningStages(created metav1.Time, host *infrav1.PhysicalHost, end time.Time) []stageDuration {
	stages := []stageDuration{{stage: internalmetrics.ProvisioningStagePending}}
	started := created.Time
	// The API server and the manager stamp these times on their own clocks.
	closeStage := func(at time.Time) {
		stages[len(stages)-1].duration = max(0, at.Sub(started))
		started = at
	}
	if host != nil {
		for _, next := range []struct {
			stage internalmetrics.ProvisioningStage
			start *metav1.Time
		}{
			{internalmetrics.ProvisioningStageInspection, host.Status.InspectionTimestamp},
			{internalmetrics.ProvisioningStageDeployment, host.Status.DeployingTimestamp},
		} {
			if next.start == nil {
				break
			}
			closeStage(next.start.Time)
			stages = append(stages, stageDuration{stage: next.stage})
		}
	}
	closeStage(end)
	return stages
}

// recordProvisioningStages records the stages of a run this pass ended. The last
// stage of a failed run is the one it failed in; the ones before it succeeded.
func recordProvisioningStages(b7machine *infrav1.Beskar7Machine, host *infrav1.PhysicalHost, end time.Time) {
	failed := isTerminallyFailed(b7machine)
	if !failed && !b7machine.Status.Ready {
		return
	}
	stages := provisioningStages(b7machine.CreationTimestamp, host, end)
	last := len(stages) - 1
	if !failed && stages[last].stage != internalmetrics.ProvisioningStageDeployment {
		// Ready without the times of a run, so there is nothing to split.
		return
	}
	for i, s := range stages {
		outcome := internalmetrics.ProvisioningOutcomeSuccess
		if failed && i == last {
			outcome = internalmetrics.ProvisioningOutcomeFailed
		}
		internalmetrics.RecordProvisioningStage(b7machine.Namespace, s.stage, outcome, s.duration)
	}
}
