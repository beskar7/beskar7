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

	"github.com/go-logr/logr"
	"github.com/stmcginnis/gofish/schemas"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	internalmetrics "github.com/beskar7/beskar7/internal/metrics"
	internalredfish "github.com/beskar7/beskar7/internal/redfish"
)

// Names of the runs an unclaimed host boots the inspector for, as log and error messages say them.
const (
	runCleaning   = "cleaning run"
	runOnboarding = "onboarding run"
)

// hostRunPass is one reconcile pass whose BMC answered over a host in a run: a cleaning or onboarding run, or the
// first boot of the installed OS.
type hostRunPass struct {
	Logger  logr.Logger
	Host    *infrav1.PhysicalHost
	Redfish internalredfish.Client
	// Run names the run in messages: runCleaning, runOnboarding or runFirstBoot.
	Run string
}

// powerOnForRun powers the host on, or restarts it so the PXE override takes effect.
func (r *PhysicalHostReconciler) powerOnForRun(ctx context.Context, pass hostRunPass) error {
	host := pass.Host
	state, err := pass.Redfish.GetPowerState(ctx)
	if err != nil {
		return fmt.Errorf("read the power state before the %s boot: %w", pass.Run, err)
	}
	operation := internalmetrics.PowerOperationOn
	if state == schemas.OnPowerState {
		operation = internalmetrics.PowerOperationReset
		err = pass.Redfish.Reset(ctx)
	} else {
		err = pass.Redfish.SetPowerState(ctx, schemas.OnPowerState)
	}
	if err != nil {
		internalmetrics.RecordPhysicalHostPowerOperation(operation, host.Namespace, internalmetrics.ProvisioningOutcomeFailed)
		return fmt.Errorf("boot the host for the %s: %w", pass.Run, err)
	}
	internalmetrics.RecordPhysicalHostPowerOperation(operation, host.Namespace, internalmetrics.ProvisioningOutcomeSuccess)
	return nil
}

// powerOffAfterRun clears the boot override and forces the host off; the inspector ignores ACPI.
func (r *PhysicalHostReconciler) powerOffAfterRun(ctx context.Context, pass hostRunPass) error {
	host := pass.Host
	if err := pass.Redfish.ClearBootSourceOverride(ctx); err != nil {
		pass.Logger.Info("Failed to clear the boot source override after the run; continuing",
			"run", pass.Run, "err", err.Error())
	}
	state, err := pass.Redfish.GetPowerState(ctx)
	if err == nil && state == schemas.OffPowerState {
		return nil
	}
	if err := pass.Redfish.ForcePowerOff(ctx); err != nil {
		internalmetrics.RecordPhysicalHostPowerOperation(internalmetrics.PowerOperationOff, host.Namespace,
			internalmetrics.ProvisioningOutcomeFailed)
		return fmt.Errorf("power off the host after its %s: %w", pass.Run, err)
	}
	internalmetrics.RecordPhysicalHostPowerOperation(internalmetrics.PowerOperationOff, host.Namespace,
		internalmetrics.ProvisioningOutcomeSuccess)
	return nil
}
