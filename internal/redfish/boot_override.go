/*
Copyright 2025 The Beskar7 Authors.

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

package redfish

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/stmcginnis/gofish/schemas"

	internalmetrics "github.com/beskar7/beskar7/internal/metrics"
)

// ErrBootOverrideClearRefused marks a ClearBootSourceOverride the BMC answered and rejected, so a retry would only
// repeat the answer. Any other error leaves open whether the BMC would accept it.
var ErrBootOverrideClearRefused = errors.New("the BMC refused to clear the boot source override")

// rejectedRequest reports whether err is the BMC's rejection of the request itself, not of the session (401, 403), of
// its timing or rate (408, 429), or a passing fault.
func rejectedRequest(err error) bool {
	var httpErr *schemas.Error
	if !errors.As(err, &httpErr) || IsTransientConnectionError(err) {
		return false
	}
	switch httpErr.HTTPReturnedStatusCode {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusRequestTimeout, http.StatusTooManyRequests:
		return false
	}

	return httpErr.HTTPReturnedStatusCode >= http.StatusBadRequest
}

// pxeBootOverride returns a one-time PXE override that asks for UEFI when the BMC reports a boot mode.
func pxeBootOverride(current schemas.Boot) schemas.Boot {
	boot := schemas.Boot{
		BootSourceOverrideTarget:  schemas.PxeBootSource,
		BootSourceOverrideEnabled: schemas.OnceBootSourceOverrideEnabled,
	}
	if current.BootSourceOverrideMode != "" {
		boot.BootSourceOverrideMode = schemas.UEFIBootSourceOverrideMode
	}

	return boot
}

// SetBootSourcePXE sets a one-time PXE boot, in UEFI mode so a BMC that stored Legacy does not miss the iPXE boot.
func (c *gofishClient) SetBootSourcePXE(ctx context.Context) (err error) {
	defer observeRequest(internalmetrics.RedfishOperationSetBootSourcePXE, time.Now(), &err)

	system, err := c.getSystemService(ctx)
	if err != nil {
		return fmt.Errorf("failed to get system to set PXE boot: %w", err)
	}

	boot := pxeBootOverride(system.Boot)
	log.Info("Attempting to set boot source override to PXE", "target", boot.BootSourceOverrideTarget,
		"enabled", boot.BootSourceOverrideEnabled, "mode", boot.BootSourceOverrideMode,
		"currentMode", system.Boot.BootSourceOverrideMode)
	err = doWithCtx(ctx, func() error {
		return system.SetBoot(&boot)
	})
	if err == nil {
		log.Info("Successfully set boot source to PXE")
		return nil
	}
	if boot.BootSourceOverrideMode == "" || ctx.Err() != nil {
		log.Error(err, "Failed to set boot source override to PXE")
		return fmt.Errorf("failed to set boot source override to PXE: %w", err)
	}

	// Some BMCs report the mode but refuse to change it; keep today's behavior there.
	log.Info("BMC refused the UEFI boot mode, retrying the PXE override in its stored mode", "error", err.Error())
	boot.BootSourceOverrideMode = ""
	if err := doWithCtx(ctx, func() error {
		return system.SetBoot(&boot)
	}); err != nil {
		log.Error(err, "Failed to set boot source override to PXE")
		return fmt.Errorf("failed to set boot source override to PXE: %w", err)
	}

	log.Info("Successfully set boot source to PXE in the BMC's stored boot mode")

	return nil
}
