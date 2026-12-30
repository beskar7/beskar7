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
	"fmt"
	"strings"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
)

const (
	// diskModelWildcard stands for any run of characters in a model pattern.
	diskModelWildcard = "*"
	// noTargetDiskReported is why a report without a targetDisk misses the requirements.
	noTargetDiskReported = "the inspector reported no target disk, check its logs"
)

// targetDiskMiss is why the machine cannot be installed on the disk the inspector picked.
type targetDiskMiss struct {
	// inspectorTooOld is set when a disk fits and the inspector is too old to look for it.
	inspectorTooOld bool
	message         string
}

// checkTargetDisk checks the disk the inspector picked, and returns nil when it meets reqs or reqs is nil.
func checkTargetDisk(reqs *infrav1.TargetDiskRequirements, report *infrav1.InspectionReport) *targetDiskMiss {
	if reqs == nil {
		return nil
	}

	cause := targetDiskMissCause(reqs, report)
	if cause == "" {
		return nil
	}

	if anyDiskMatches(reqs, report.Disks) && !reportContractAtLeast(report, diskRequirementsMinContract) {
		return &targetDiskMiss{
			inspectorTooOld: true,
			message: fmt.Sprintf("hardwareRequirements.targetDisk needs an inspector at contract %s or later; "+
				"the inspection report declared %q: %s", diskRequirementsMinContract, report.ContractVersion, cause),
		}
	}

	return &targetDiskMiss{
		message: fmt.Sprintf("target disk does not meet %s: %s", describeTargetDisk(reqs), cause),
	}
}

// targetDiskMissCause says what is wrong with the reported target disk, or "" when it meets reqs.
func targetDiskMissCause(reqs *infrav1.TargetDiskRequirements, report *infrav1.InspectionReport) string {
	if report.TargetDisk == "" {
		return noTargetDiskReported
	}

	for _, disk := range report.Disks {
		if disk.Name != report.TargetDisk {
			continue
		}
		if matchesTargetDisk(reqs, disk) {
			return ""
		}
		return fmt.Sprintf("the inspector picked %s (%d GB, type %q, model %q)",
			disk.Name, disk.SizeGB, disk.Type, disk.Model)
	}

	return fmt.Sprintf("the reported target disk %q is not in the reported disks", report.TargetDisk)
}

// anyDiskMatches reports whether one of disks meets reqs.
func anyDiskMatches(reqs *infrav1.TargetDiskRequirements, disks []infrav1.DiskInfo) bool {
	for _, disk := range disks {
		if matchesTargetDisk(reqs, disk) {
			return true
		}
	}

	return false
}

// matchesTargetDisk applies the matching rules of contract section 5.1.
func matchesTargetDisk(reqs *infrav1.TargetDiskRequirements, disk infrav1.DiskInfo) bool {
	if reqs.MinSizeGB > 0 && disk.SizeGB < reqs.MinSizeGB {
		return false
	}
	if reqs.MaxSizeGB > 0 && disk.SizeGB > reqs.MaxSizeGB {
		return false
	}
	if reqs.Type != "" && string(reqs.Type) != disk.Type {
		return false
	}

	return reqs.Model == "" || matchesDiskModel(reqs.Model, disk.Model)
}

// matchesDiskModel matches the whole model, with "*" as the only wildcard.
func matchesDiskModel(pattern, model string) bool {
	parts := strings.Split(pattern, diskModelWildcard)
	if len(parts) == 1 {
		return pattern == model
	}

	rest, ok := strings.CutPrefix(model, parts[0])
	if !ok {
		return false
	}

	last := len(parts) - 1
	for _, part := range parts[1:last] {
		if _, rest, ok = strings.Cut(rest, part); !ok {
			return false
		}
	}

	return strings.HasSuffix(rest, parts[last])
}

// describeTargetDisk names the requirement in the machine's conditions.
func describeTargetDisk(reqs *infrav1.TargetDiskRequirements) string {
	var parts []string
	if reqs.MinSizeGB > 0 {
		parts = append(parts, fmt.Sprintf("minSizeGB=%d", reqs.MinSizeGB))
	}
	if reqs.MaxSizeGB > 0 {
		parts = append(parts, fmt.Sprintf("maxSizeGB=%d", reqs.MaxSizeGB))
	}
	if reqs.Type != "" {
		parts = append(parts, "type="+string(reqs.Type))
	}
	if reqs.Model != "" {
		parts = append(parts, fmt.Sprintf("model=%q", reqs.Model))
	}

	return "targetDisk[" + strings.Join(parts, " ") + "]"
}
