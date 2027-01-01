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
	"sort"
	"strings"
	"testing"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
	. "github.com/onsi/gomega"
)

const (
	pciLabelTestSecondDeviceID      = "2330"
	pciLabelTestAcceleratorVendorID = "1da3"
	pciLabelTestAcceleratorDeviceID = "1020"
	pciLabelTestAcceleratorClass    = "120000"
	pciLabelTestDisplayClass        = "030000"
	pciLabelTestH100Name            = "nvidia-h100"
	pciLabelTestGaudiName           = "habana-gaudi2"
	pciLabelTestAMDName             = "amd-mi300x"
)

func pciLabelTestKey(name string) string {
	return infrav1.PCILabelPrefix + name
}

func TestPCILabelPrefix(t *testing.T) {
	g := NewWithT(t)
	g.Expect(infrav1.PCILabelPrefix).To(Equal("pci.beskar7.infrastructure.cluster.x-k8s.io/"))
}

func TestParsePCILabelMapping(t *testing.T) {
	g := NewWithT(t)
	maxLengthName := strings.Repeat("a", 63)

	names, bad := parsePCILabelMapping(map[string]string{
		"10de-2331":    pciLabelTestH100Name,
		"1da3-1020":    pciLabelTestGaudiName,
		"10de-2330":    maxLengthName,
		"10de-2332":    "",
		"10de-2333":    "nvidia h100",
		"10de-2334":    "nvidia/h100",
		"10de-2335":    "-nvidia-h100",
		"10de-2336":    strings.Repeat("b", 64),
		"10de:2337":    pciLabelTestH100Name,
		"not-a-pci-id": pciLabelTestGaudiName,
	})

	g.Expect(names).To(Equal(map[string]string{
		"10de-2331": pciLabelTestH100Name,
		"1da3-1020": pciLabelTestGaudiName,
		"10de-2330": maxLengthName,
	}))
	g.Expect(bad).To(HaveLen(7))
	for _, key := range []string{
		"10de-2332", "10de-2333", "10de-2334", "10de-2335", "10de-2336", "10de:2337", "not-a-pci-id",
	} {
		g.Expect(bad).To(ContainElement(ContainSubstring(key)), "bad entry for %q", key)
	}
	g.Expect(sort.StringsAreSorted(bad)).To(BeTrue(), "bad entries are reported in a stable order")
}

func TestParsePCILabelMapping_Empty(t *testing.T) {
	g := NewWithT(t)
	names, bad := parsePCILabelMapping(nil)
	g.Expect(names).To(BeEmpty())
	g.Expect(bad).To(BeEmpty())
}

func TestPCILabelsForReport(t *testing.T) {
	g := NewWithT(t)
	report := &infrav1.InspectionReport{PCIDevices: []infrav1.PCIDevice{
		recordedPCIDevice("0000:17:00.0", goldenNVIDIAVendorID, pciTestDeviceID, pciTest3DClassCode),
		recordedPCIDevice("0000:17:00.1", goldenNVIDIAVendorID, "22ba", "040300"),
		recordedPCIDevice("0000:18:00.0", goldenNVIDIAVendorID, pciLabelTestSecondDeviceID, pciTest3DClassCode),
		recordedPCIDevice("0000:19:00.0", pciLabelTestAcceleratorVendorID, pciLabelTestAcceleratorDeviceID,
			pciLabelTestAcceleratorClass),
		recordedPCIDevice("0000:1a:00.0", "1002", "74a1", pciLabelTestDisplayClass),
		recordedPCIDevice(pciTestVFAddress, pciTestMellanoxVendorID, pciTestVFDeviceID, pciTestEthernetClassCode),
		recordedPCIDevice("0000:1b:00.0", goldenNVIDIAVendorID, "aaaa", pciTest3DClassCode),
	}}

	labels := pciLabelsForReport(report, map[string]string{
		"10de-2331": pciLabelTestH100Name,
		"10de-2330": pciLabelTestH100Name,
		"1da3-1020": pciLabelTestGaudiName,
		"1002-74a1": pciLabelTestAMDName,
		"10de-22ba": "nvidia-audio",
		"15b3-101e": "mellanox-dpu",
	})

	g.Expect(labels).To(Equal(map[string]string{
		pciLabelTestKey(pciLabelTestH100Name):  "2",
		pciLabelTestKey(pciLabelTestGaudiName): "1",
		pciLabelTestKey(pciLabelTestAMDName):   "1",
	}))
}

func TestPCILabelsForReport_EmptyWhenReportUnusable(t *testing.T) {
	gpu := recordedPCIDevice("0000:17:00.0", goldenNVIDIAVendorID, pciTestDeviceID, pciTest3DClassCode)
	names := map[string]string{"10de-2331": pciLabelTestH100Name}

	cases := []struct {
		name   string
		report *infrav1.InspectionReport
		names  map[string]string
	}{
		{name: "nil report", report: nil, names: names},
		{name: "empty report", report: &infrav1.InspectionReport{}, names: names},
		{name: "empty device list", report: &infrav1.InspectionReport{PCIDevices: []infrav1.PCIDevice{}}, names: names},
		{
			name: "discarded device list",
			report: &infrav1.InspectionReport{
				PCIDevices:      []infrav1.PCIDevice{gpu},
				PCIDevicesError: "entry 1: bad",
			},
			names: names,
		},
		{name: "no mapping", report: &infrav1.InspectionReport{PCIDevices: []infrav1.PCIDevice{gpu}}, names: nil},
		{name: "unknown device ID", report: &infrav1.InspectionReport{
			PCIDevices: []infrav1.PCIDevice{recordedPCIDevice(
				"0000:17:00.0", goldenNVIDIAVendorID, "aaaa", pciTest3DClassCode)},
		}, names: names},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := NewWithT(t)
			g.Expect(pciLabelsForReport(tc.report, tc.names)).To(BeEmpty())
		})
	}
}
