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
	"regexp"

	"github.com/go-logr/logr"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
)

const (
	// bootstrapFormatSecretKey is the bootstrap data Secret key naming the data's format (CAPI bootstrap contract).
	bootstrapFormatSecretKey = "format"
	// bootstrapFormatCloudConfig is the only format a Generic machine's config drive places.
	bootstrapFormatCloudConfig = "cloud-config"

	// maxMachineHostnameLength is the longest DNS label, which beskar7.hostname carries (contract v5 §5).
	maxMachineHostnameLength = 63
)

// machineHostnamePattern admits a single DNS label, which has no cmdline separator.
var machineHostnamePattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)

// validateMachineHostname checks that a Generic machine's hostname is a single DNS label (contract v5 §9.5, SEC-7).
func validateMachineHostname(hostname string) error {
	if len(hostname) > maxMachineHostnameLength || !machineHostnamePattern.MatchString(hostname) {
		return fmt.Errorf("hostname %q is not a single DNS label (lowercase alphanumerics and '-', at most %d bytes, no dots)",
			hostname, maxMachineHostnameLength)
	}
	return nil
}

// unsupportedBootstrapFormat returns the format a bootstrap data Secret names when the config drive cannot place it, else "".
func unsupportedBootstrapFormat(data map[string][]byte) string {
	format := string(data[bootstrapFormatSecretKey])
	if format == "" || format == bootstrapFormatCloudConfig {
		return ""
	}
	return format
}

// ensureMachineHostname fails a Generic machine terminally before its claim when its owner Machine's name is not a
// single DNS label; a machine that already holds a host carries on.
func (r *Beskar7MachineReconciler) ensureMachineHostname(
	ctx context.Context,
	logger logr.Logger,
	b7machine *infrav1.Beskar7Machine,
	machine *clusterv1.Machine,
) (bool, error) {
	if b7machine.Spec.EffectiveTargetImageLayout() != infrav1.TargetImageLayoutGeneric {
		return true, nil
	}
	hostnameErr := validateMachineHostname(machine.Name)
	if hostnameErr == nil {
		return true, nil
	}

	held, err := r.findClaimedHostForRelease(ctx, logger, b7machine)
	if err != nil {
		return false, fmt.Errorf("check whether the machine holds a host: %w", err)
	}
	if held != nil {
		logger.Info("Generic machine holds a host but its Machine name is not a DNS label; the boot render refuses it",
			"host", held.Name, "machine", machine.Name)
		return true, nil
	}

	msg := fmt.Sprintf("targetImageLayout Generic needs the owner Machine's name as the Node hostname: %v", hostnameErr)
	logger.Info("Machine name is not a valid hostname (terminal)", "machine", machine.Name)
	r.markTerminalFailure(b7machine, infrav1.InvalidMachineHostnameReason, msg)
	return false, nil
}
