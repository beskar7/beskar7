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
	"strconv"

	"github.com/go-logr/logr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
)

// genericLayoutMinContractMajor is the first inspector contract major that writes the Generic config drive.
const genericLayoutMinContractMajor = 5

// reportContractVersionPattern is the contractVersion form a report may declare (contract §6.1), major captured.
var reportContractVersionPattern = regexp.MustCompile(`^v([0-9]{1,4})(\.[0-9]{1,4}){0,2}$`)

// recordableContractVersion is the report's contractVersion when it has the §6.1 form, else "", so status never
// carries a value its CRD pattern refuses.
func recordableContractVersion(version string) string {
	if !reportContractVersionPattern.MatchString(version) {
		return ""
	}
	return version
}

// repairLegacyContractVersion clears a status contractVersion its CRD pattern refuses, which a manager before the
// pattern could store, so the status patch is not rejected; it reports whether it changed anything.
func repairLegacyContractVersion(host *infrav1.PhysicalHost, log logr.Logger) bool {
	report := host.Status.InspectionReport
	if report == nil || report.ContractVersion == recordableContractVersion(report.ContractVersion) {
		return false
	}
	log.Info("Clearing a stored inspection report contractVersion the status schema refuses",
		"contractVersion", fmt.Sprintf("%.32q", report.ContractVersion))
	report.ContractVersion = ""
	return true
}

// patchLegacyContractVersion stores the repair of repairLegacyContractVersion, when there is one, with a status patch.
func (r *PhysicalHostReconciler) patchLegacyContractVersion(ctx context.Context, log logr.Logger, host *infrav1.PhysicalHost) error {
	base := host.DeepCopy()
	if !repairLegacyContractVersion(host, log) {
		return nil
	}
	if err := r.Status().Patch(ctx, host, client.MergeFrom(base)); err != nil {
		return fmt.Errorf("clear the stored inspection report contractVersion: %w", err)
	}
	return nil
}

// contractMajor is the major number of a contractVersion, false when the value does not parse.
func contractMajor(version string) (int, bool) {
	m := reportContractVersionPattern.FindStringSubmatch(version)
	if m == nil {
		return 0, false
	}
	major, err := strconv.Atoi(m[1])
	if err != nil {
		return 0, false
	}
	return major, true
}

// reportSupportsGenericLayout reports whether the inspector that sent report can write the config drive (§9.5).
func reportSupportsGenericLayout(report *infrav1.InspectionReport) bool {
	if report == nil {
		return false
	}
	major, ok := contractMajor(report.ContractVersion)
	return ok && major >= genericLayoutMinContractMajor
}

// genericBootstrapAllowed reports whether the host holds this run's report from a Generic-capable inspector (§4.3).
func genericBootstrapAllowed(host *infrav1.PhysicalHost) bool {
	if host.Status.InspectionPhase != infrav1.InspectionPhaseComplete {
		return false
	}
	return reportSupportsGenericLayout(host.Status.InspectionReport)
}
