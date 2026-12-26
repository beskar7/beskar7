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

	"github.com/stmcginnis/gofish/schemas"
)

// Client represents a Redfish client - simplified for power management and iPXE boot only
type Client interface {
	// Close closes the client connection
	Close(ctx context.Context)

	// GetSystemInfo retrieves system information
	GetSystemInfo(ctx context.Context) (*SystemInfo, error)

	// GetPowerState retrieves the current power state
	GetPowerState(ctx context.Context) (schemas.PowerState, error)

	// SetPowerState sets the power state
	SetPowerState(ctx context.Context, state schemas.PowerState) error

	// SetBootSourcePXE configures the system to boot from PXE/network (iPXE)
	SetBootSourcePXE(ctx context.Context) error

	// Reset performs a system reset
	Reset(ctx context.Context) error

	// ForcePowerOff forces an immediate power-off, bypassing OS shutdown. Use it
	// only where nothing running needs a clean shutdown, or nothing would act
	// on one (an abandoned run's inspector); prefer SetPowerState(Off), which
	// performs a graceful shutdown.
	ForcePowerOff(ctx context.Context) error

	// ClearBootSourceOverride disables any pending one-shot or persistent boot
	// source override. Used during host release so the next claimant is not
	// surprised by a stale PXE-once setting. Returns ErrBootOverrideClearRefused
	// when the BMC answered and rejected it.
	ClearBootSourceOverride(ctx context.Context) error
}

// SystemInfo contains basic system information
type SystemInfo struct {
	Manufacturer string         `json:"manufacturer"`
	Model        string         `json:"model"`
	SerialNumber string         `json:"serialNumber"`
	Status       schemas.Status `json:"status"`
}

// RedfishClientFactory defines the signature for a function that creates a Redfish client.
// It is defined here to be shared between PhysicalHost and Beskar7Machine controllers.
//
// caBundle, when non-empty, must be PEM-encoded CA certificates used to verify the
// BMC's TLS server certificate. When empty, the client falls back to system roots
// and honours the insecure flag. caBundle != nil with insecure == true is a
// programming error and is rejected at the factory layer.
type RedfishClientFactory func(ctx context.Context, address, username, password string, insecure bool, caBundle []byte) (Client, error)
