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
	"strings"
	"testing"

	. "github.com/onsi/gomega"
	"k8s.io/utils/ptr"
)

func reportedGPU(address string) PCIDeviceData {
	return PCIDeviceData{
		Address:   address,
		VendorID:  goldenNVIDIAVendorID,
		DeviceID:  pciTestDeviceID,
		ClassCode: pciTest3DClassCode,
		NUMANode:  ptr.To[int32](0),
	}
}

func TestRecordablePCIDevices_KeepsMissingApartFromEmpty(t *testing.T) {
	g := NewWithT(t)

	missing, reason := recordablePCIDevices(InspectionReportRequest{})
	g.Expect(missing).To(BeNil())
	g.Expect(reason).To(BeEmpty())

	empty, reason := recordablePCIDevices(InspectionReportRequest{PCIDevices: []PCIDeviceData{}})
	g.Expect(empty).NotTo(BeNil())
	g.Expect(empty).To(BeEmpty())
	g.Expect(reason).To(BeEmpty())
}

func TestRecordablePCIDevices_AcceptsTheEdges(t *testing.T) {
	g := NewWithT(t)
	unknownNode := reportedGPU("0000:98:00.0")
	unknownNode.NUMANode = ptr.To[int32](reportPCINUMANodeUnknown)

	// A VMD domain is longer than 4 digits.
	recorded, reason := recordablePCIDevices(InspectionReportRequest{PCIDevices: []PCIDeviceData{
		reportedGPU("0000:17:00.0"),
		unknownNode,
		reportedGPU("10000:01:00.7"),
	}})

	g.Expect(reason).To(BeEmpty())
	g.Expect(recorded).To(HaveLen(3))
	g.Expect(recorded[0].NUMANode).To(BeZero())
	g.Expect(recorded[1].NUMANode).To(Equal(int32(-1)))
	g.Expect(recorded[2].Address).To(Equal("10000:01:00.7"))
}

func TestRecordablePCIDevices_DiscardsABadList(t *testing.T) {
	edited := func(edit func(*PCIDeviceData)) []PCIDeviceData {
		bad := reportedGPU("0000:98:00.0")
		edit(&bad)
		return []PCIDeviceData{reportedGPU("0000:17:00.0"), bad}
	}
	cases := []struct {
		name    string
		devices []PCIDeviceData
		want    string
	}{
		{"upper-case address", edited(func(d *PCIDeviceData) { d.Address = "0000:CA:00.0" }), "entry 1: address"},
		{"short domain", edited(func(d *PCIDeviceData) { d.Address = "98:00.0" }), "entry 1: address"},
		{"trailing newline", edited(func(d *PCIDeviceData) { d.Address += "\n" }), "entry 1: address"},
		{"0x vendor", edited(func(d *PCIDeviceData) { d.VendorID = "0x10de" }), `entry 1: vendorID "0x10de"`},
		{"missing device", edited(func(d *PCIDeviceData) { d.DeviceID = "" }), `entry 1: deviceID ""`},
		{"short class", edited(func(d *PCIDeviceData) { d.ClassCode = "0302" }), `entry 1: classCode "0302"`},
		{"missing node", edited(func(d *PCIDeviceData) { d.NUMANode = nil }), "entry 1: numaNode is missing"},
		{"node below -1", edited(func(d *PCIDeviceData) { d.NUMANode = ptr.To[int32](-2) }), "entry 1: numaNode -2"},
		{"repeated address", edited(func(d *PCIDeviceData) { d.Address = "0000:17:00.0" }), "does not come after"},
		{"unsorted", edited(func(d *PCIDeviceData) { d.Address = "0000:16:00.0" }), "does not come after"},
		{"over the cap", make([]PCIDeviceData, reportPCIMaxDevices+1), "2049 entries"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := NewWithT(t)
			recorded, reason := recordablePCIDevices(InspectionReportRequest{PCIDevices: tc.devices})
			g.Expect(recorded).NotTo(BeNil(), "a discarded list is empty, not missing")
			g.Expect(recorded).To(BeEmpty())
			g.Expect(reason).To(ContainSubstring(tc.want))
		})
	}
}

func TestRecordablePCIDevices_KeepsAHostileValueShort(t *testing.T) {
	const statusFieldMax = 512
	g := NewWithT(t)
	bad := reportedGPU("0000:17:00.0")
	bad.VendorID = strings.Repeat("\U0010ffff", 4096)

	_, reason := recordablePCIDevices(InspectionReportRequest{PCIDevices: []PCIDeviceData{bad}})

	g.Expect(reason).To(ContainSubstring("entry 0: vendorID"))
	g.Expect(len(reason)).To(BeNumerically("<=", statusFieldMax))
}

func TestDecodeInspectionReport_DiscardsOnlyAMistypedPCIList(t *testing.T) {
	const good = `{"address":"0000:17:00.0","vendorID":"10de","deviceID":"2331","classCode":"030200","numaNode":0}`
	cases := []struct {
		name string
		list string
		want string
	}{
		{"string node", `[` + good + `,{"address":"0000:98:00.0","numaNode":"0"}]`, "entry 1: numaNode is not a valid int32"},
		{"node over int32", `[{"numaNode":99999999999}]`, "entry 0: numaNode is not a valid int32"},
		{"number vendor", `[{"vendorID":10}]`, "entry 0: vendorID is not a valid string"},
		{"entry not an object", `["10de"]`, "entry 0: not a PCI device object"},
		{"not a list", `{}`, "pciDevices is not a list"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := NewWithT(t)
			req, err := decodeInspectionReport(strings.NewReader(`{"manufacturer":"Acme","pciDevices":` + tc.list + `}`))
			g.Expect(err).NotTo(HaveOccurred())

			report := buildInspectionReport(req)
			g.Expect(report.Manufacturer).To(Equal("Acme"))
			g.Expect(report.PCIDevices).NotTo(BeNil(), "a discarded list is empty, not missing")
			g.Expect(report.PCIDevices).To(BeEmpty())
			g.Expect(report.PCIDevicesError).To(Equal(tc.want))
		})
	}
}

func TestDecodeInspectionReport_KeepsMissingApartFromEmpty(t *testing.T) {
	g := NewWithT(t)
	for _, body := range []string{`{}`, `{"pciDevices":null}`} {
		req, err := decodeInspectionReport(strings.NewReader(body))
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(req.PCIDevices).To(BeNil())
		g.Expect(req.PCIDevicesError).To(BeEmpty())
	}

	req, err := decodeInspectionReport(strings.NewReader(`{"pciDevices":[]}`))
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(req.PCIDevices).NotTo(BeNil())
	g.Expect(req.PCIDevices).To(BeEmpty())
}

func TestDecodeInspectionReport_RefusesAWrongTypeElsewhere(t *testing.T) {
	g := NewWithT(t)
	_, err := decodeInspectionReport(strings.NewReader(`{"cpus":"many","pciDevices":[]}`))
	g.Expect(err).To(HaveOccurred())
}
