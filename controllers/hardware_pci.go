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

// noPCIDevicesReported is why a PCI requirement fails on a missing or empty list.
const noPCIDevicesReported = "report lists no PCI devices"

// checkPCIRequirements returns the first requirement the report misses, or nil when it meets them all.
// Entries are counted apart, so one device can count towards several of them.
func checkPCIRequirements(reqs []infrav1.PCIDeviceRequirement, report *infrav1.InspectionReport) *hardwareShortfall {
	for _, req := range reqs {
		shortfall := &hardwareShortfall{
			check:    "PCIDevices",
			required: req.MinCount,
			what:     "PCI devices with " + describePCIMatch(req),
		}
		if len(report.PCIDevices) == 0 {
			shortfall.notReported = noPCIDevicesReason(report)
			return shortfall
		}
		shortfall.found = countPCIDevices(req, report.PCIDevices)
		if shortfall.found < req.MinCount {
			return shortfall
		}
	}
	return nil
}

// noPCIDevicesReason also says when the controller discarded the list the inspector sent (contract §4.2).
func noPCIDevicesReason(report *infrav1.InspectionReport) string {
	if report.PCIDevicesError == "" {
		return noPCIDevicesReported
	}
	return fmt.Sprintf("%s (the reported list was discarded: %s)", noPCIDevicesReported, report.PCIDevicesError)
}

func countPCIDevices(req infrav1.PCIDeviceRequirement, devices []infrav1.PCIDevice) int32 {
	var count int32
	for _, d := range devices {
		if matchesPCIRequirement(req, d) {
			count++
		}
	}
	return count
}

// matchesPCIRequirement matches the IDs exactly and classCode as a prefix; an unset field matches any device.
func matchesPCIRequirement(req infrav1.PCIDeviceRequirement, d infrav1.PCIDevice) bool {
	if req.VendorID != "" && req.VendorID != d.VendorID {
		return false
	}
	if req.DeviceID != "" && req.DeviceID != d.DeviceID {
		return false
	}
	return strings.HasPrefix(d.ClassCode, req.ClassCode)
}

// describePCIMatch names what a requirement matches, such as "vendorID=10de classCode=0302".
func describePCIMatch(req infrav1.PCIDeviceRequirement) string {
	var parts []string
	if req.VendorID != "" {
		parts = append(parts, "vendorID="+req.VendorID)
	}
	if req.DeviceID != "" {
		parts = append(parts, "deviceID="+req.DeviceID)
	}
	if req.ClassCode != "" {
		parts = append(parts, "classCode="+req.ClassCode)
	}
	return strings.Join(parts, " ")
}

// describePCIRequirement names a requirement in the claim's wait message.
func describePCIRequirement(req infrav1.PCIDeviceRequirement) string {
	return fmt.Sprintf("pciDevices[%s]>=%d", describePCIMatch(req), req.MinCount)
}
