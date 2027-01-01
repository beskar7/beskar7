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
	"sort"
	"strconv"
	"strings"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	"k8s.io/apimachinery/pkg/util/validation"
)

const (
	pciClassDisplayPrefix     = "03"
	pciClassAcceleratorPrefix = "12"
	pciLabelMappingSeparator  = "-"
)

// parsePCILabelMapping keeps valid vendor-device entries and reports the rest in sorted order.
func parsePCILabelMapping(data map[string]string) (map[string]string, []string) {
	names := make(map[string]string, len(data))
	var bad []string
	for key, value := range data {
		if reason := validatePCILabelMappingEntry(key, value); reason != "" {
			bad = append(bad, fmt.Sprintf("%s: %s", key, reason))
			continue
		}
		names[key] = value
	}
	sort.Strings(bad)
	return names, bad
}

func validatePCILabelMappingEntry(key, value string) string {
	parts := strings.Split(key, pciLabelMappingSeparator)
	if len(parts) != 2 || !reportPCIIDPattern.MatchString(parts[0]) ||
		!reportPCIIDPattern.MatchString(parts[1]) {
		return "key is not vendorID-deviceID"
	}
	if value == "" {
		return "label name is empty"
	}
	if errs := validation.IsValidLabelValue(value); len(errs) > 0 {
		return errs[0]
	}
	return ""
}

// pciLabelsForReport returns the prefixed count labels for GPUs and accelerators present in names.
func pciLabelsForReport(report *infrav1.InspectionReport, names map[string]string) map[string]string {
	labels := make(map[string]string)
	if report == nil || report.PCIDevicesError != "" {
		return labels
	}
	counts := make(map[string]int)
	for _, device := range report.PCIDevices {
		if !isPCILabelDeviceClass(device.ClassCode) {
			continue
		}
		name, ok := names[device.VendorID+pciLabelMappingSeparator+device.DeviceID]
		if !ok {
			continue
		}
		counts[name]++
	}
	for name, count := range counts {
		labels[infrav1.PCILabelPrefix+name] = strconv.Itoa(count)
	}
	return labels
}

func isPCILabelDeviceClass(classCode string) bool {
	return strings.HasPrefix(classCode, pciClassDisplayPrefix) ||
		strings.HasPrefix(classCode, pciClassAcceleratorPrefix)
}
