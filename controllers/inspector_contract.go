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

// reportContractVersionPattern is the form of a reported contractVersion (contract §6.1), major and minor captured.
var reportContractVersionPattern = regexp.MustCompile(`^v([0-9]{1,4})(?:\.([0-9]{1,4})(?:\.[0-9]{1,4})?)?$`)

var (
	// genericLayoutMinContract is the first inspector contract that writes the Generic config drive (§9.5).
	genericLayoutMinContract = contractVersion{major: 5}
	// powerOffHandoffMinContract is the first inspector contract that powers the host off after /provisioned (§4.4).
	powerOffHandoffMinContract = contractVersion{major: 5, minor: 2}
	// ociTargetImageMinContract is the first inspector contract that writes an image from an OCI registry (§8.3).
	ociTargetImageMinContract = contractVersion{major: 5, minor: 3}
	// diskRequirementsMinContract is the first inspector contract that picks a disk by its requirements (section 5.1).
	diskRequirementsMinContract = contractVersion{major: 5, minor: 4}
	// caDERMinContract is the first inspector contract that reads beskar7.ca-der (section 5).
	caDERMinContract = contractVersion{major: 5, minor: 5}
)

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

// contractVersion is the comparable part of a contractVersion; a patch number never changes the wire.
type contractVersion struct {
	major int
	minor int
}

// parseContractVersion reads a declared contractVersion, false when it does not parse.
func parseContractVersion(version string) (contractVersion, bool) {
	m := reportContractVersionPattern.FindStringSubmatch(version)
	if m == nil {
		return contractVersion{}, false
	}
	major, err := strconv.Atoi(m[1])
	if err != nil {
		return contractVersion{}, false
	}
	if m[2] == "" {
		return contractVersion{major: major}, true
	}
	minor, err := strconv.Atoi(m[2])
	if err != nil {
		return contractVersion{}, false
	}
	return contractVersion{major: major, minor: minor}, true
}

// atLeast reports whether v is oldest or later.
func (v contractVersion) atLeast(oldest contractVersion) bool {
	if v.major != oldest.major {
		return v.major > oldest.major
	}
	return v.minor >= oldest.minor
}

// String renders v the way the contract names its versions: v5, v5.3.
func (v contractVersion) String() string {
	if v.minor == 0 {
		return fmt.Sprintf("v%d", v.major)
	}
	return fmt.Sprintf("v%d.%d", v.major, v.minor)
}

// reportContractAtLeast reports whether the inspector that sent report declared oldest or later.
func reportContractAtLeast(report *infrav1.InspectionReport, oldest contractVersion) bool {
	if report == nil {
		return false
	}
	version, ok := parseContractVersion(report.ContractVersion)
	return ok && version.atLeast(oldest)
}

// reportHandsOffFirstBoot reports whether the inspector that sent report powers the host off after /provisioned,
// leaving the first boot of the installed OS to the controller (§4.4).
func reportHandsOffFirstBoot(report *infrav1.InspectionReport) bool {
	return reportContractAtLeast(report, powerOffHandoffMinContract)
}

// inspectorRequirement is the oldest inspector contract a machine can be deployed with, and what asks for it.
type inspectorRequirement struct {
	feature string
	min     contractVersion
}

// inspectorRequirementOf returns what spec needs from the inspector, false when any inspector will do.
func inspectorRequirementOf(spec *infrav1.Beskar7MachineSpec) (inspectorRequirement, bool) {
	// The OCI source needs the newer contract, so it covers a Generic machine too.
	if spec.HasOCITargetImage() {
		return inspectorRequirement{feature: "an oci:// targetImageURL", min: ociTargetImageMinContract}, true
	}
	if spec.EffectiveTargetImageLayout() == infrav1.TargetImageLayoutGeneric {
		return inspectorRequirement{feature: "targetImageLayout Generic", min: genericLayoutMinContract}, true
	}
	return inspectorRequirement{}, false
}

// metBy reports whether the inspector that sent report is new enough.
func (q inspectorRequirement) metBy(report *infrav1.InspectionReport) bool {
	return reportContractAtLeast(report, q.min)
}

// inspectionAccepted reports whether the machine has accepted this run's report, which alone makes a host Deploying.
func inspectionAccepted(host *infrav1.PhysicalHost) bool {
	return host.Status.State == infrav1.StateDeploying
}

// inspectorContractAllowsBootstrap reports whether /bootstrap may be served to the host for spec: when spec needs
// a newer inspector, only once this run's report declared one (§4.3).
func inspectorContractAllowsBootstrap(spec *infrav1.Beskar7MachineSpec, host *infrav1.PhysicalHost) bool {
	requirement, needed := inspectorRequirementOf(spec)
	if !needed {
		return true
	}
	return host.Status.InspectionPhase == infrav1.InspectionPhaseComplete &&
		requirement.metBy(host.Status.InspectionReport)
}
