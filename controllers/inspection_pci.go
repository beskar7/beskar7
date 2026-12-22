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
	"encoding/json"
	"errors"
	"fmt"
	"regexp"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
)

// Rules for the report's pciDevices (contract §6.1).
const (
	reportPCIMaxDevices      = 2048
	reportPCINUMANodeUnknown = -1

	// reportPCIErrorValueRunes caps a reported value quoted in pciDevicesError, which holds 512 characters.
	reportPCIErrorValueRunes = 32
)

var (
	reportPCIAddressPattern   = regexp.MustCompile(`^[0-9a-f]{4,8}:[0-9a-f]{2}:[0-9a-f]{2}\.[0-7]$`)
	reportPCIIDPattern        = regexp.MustCompile(`^[0-9a-f]{4}$`)
	reportPCIClassCodePattern = regexp.MustCompile(`^[0-9a-f]{6}$`)
)

// decodePCIDevices decodes the list entry by entry, so the error names the first one with a wrong JSON type.
func decodePCIDevices(raw json.RawMessage) ([]PCIDeviceData, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil, errors.New("pciDevices is not a list")
	}
	if entries == nil {
		return nil, nil
	}

	devices := make([]PCIDeviceData, len(entries))
	for i, entry := range entries {
		if err := json.Unmarshal(entry, &devices[i]); err != nil {
			return nil, fmt.Errorf("entry %d: %w", i, pciDecodeError(err))
		}
	}
	return devices, nil
}

// pciDecodeError names the field with the wrong type and leaves out the reported value, which has no length limit.
func pciDecodeError(err error) error {
	var typeErr *json.UnmarshalTypeError
	if !errors.As(err, &typeErr) || typeErr.Field == "" {
		return errors.New("not a PCI device object")
	}
	return fmt.Errorf("%s is not a valid %s", typeErr.Field, typeErr.Type)
}

// recordablePCIDevices converts the reported list for status, keeping nil (not reported) apart from empty.
// A list that breaks §6.1 comes back empty, with the reason: a shortened one would undercount a requirement.
func recordablePCIDevices(req InspectionReportRequest) ([]infrav1.PCIDevice, string) {
	if req.PCIDevicesError != "" {
		return []infrav1.PCIDevice{}, req.PCIDevicesError
	}
	devices := req.PCIDevices
	if devices == nil {
		return nil, ""
	}
	if err := validatePCIDevices(devices); err != nil {
		return []infrav1.PCIDevice{}, err.Error()
	}

	recorded := make([]infrav1.PCIDevice, 0, len(devices))
	for _, d := range devices {
		recorded = append(recorded, infrav1.PCIDevice{
			Address:   d.Address,
			VendorID:  d.VendorID,
			DeviceID:  d.DeviceID,
			ClassCode: d.ClassCode,
			NUMANode:  *d.NUMANode,
		})
	}
	return recorded, ""
}

// validatePCIDevices returns the first §6.1 rule the list breaks, naming the entry.
func validatePCIDevices(devices []PCIDeviceData) error {
	if len(devices) > reportPCIMaxDevices {
		return fmt.Errorf("%d entries, more than the %d allowed", len(devices), reportPCIMaxDevices)
	}
	for i, d := range devices {
		if err := validatePCIDevice(d); err != nil {
			return fmt.Errorf("entry %d: %w", i, err)
		}
		if i > 0 && d.Address <= devices[i-1].Address {
			return fmt.Errorf("entry %d: address %q does not come after %q", i, d.Address, devices[i-1].Address)
		}
	}
	return nil
}

func validatePCIDevice(d PCIDeviceData) error {
	if !reportPCIAddressPattern.MatchString(d.Address) {
		return fmt.Errorf("address %s is not lower-case domain:bus:device.function", quotePCIValue(d.Address))
	}
	if !reportPCIIDPattern.MatchString(d.VendorID) {
		return fmt.Errorf("vendorID %s is not 4 lower-case hex digits", quotePCIValue(d.VendorID))
	}
	if !reportPCIIDPattern.MatchString(d.DeviceID) {
		return fmt.Errorf("deviceID %s is not 4 lower-case hex digits", quotePCIValue(d.DeviceID))
	}
	if !reportPCIClassCodePattern.MatchString(d.ClassCode) {
		return fmt.Errorf("classCode %s is not 6 lower-case hex digits", quotePCIValue(d.ClassCode))
	}
	if d.NUMANode == nil {
		return errors.New("numaNode is missing")
	}
	if *d.NUMANode < reportPCINUMANodeUnknown {
		return fmt.Errorf("numaNode %d is below %d", *d.NUMANode, reportPCINUMANodeUnknown)
	}
	return nil
}

// quotePCIValue quotes a reported value, cut short so a hostile one cannot flood the log or the status.
func quotePCIValue(value string) string {
	return fmt.Sprintf("%.*q", reportPCIErrorValueRunes, value)
}
