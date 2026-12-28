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

package v1beta2

// PCILabelPrefix is the prefix of labels the PCI label reconciler sets on inspected PhysicalHosts.
const PCILabelPrefix = "pci.beskar7.infrastructure.cluster.x-k8s.io/"

// PCIDevice is one PCI function from the inspection report, with the raw IDs the kernel reads from the device.
type PCIDevice struct {
	// Address is the PCI address in sysfs form, "domain:bus:device.function", such as "0000:17:00.0".
	// +kubebuilder:validation:MaxLength=16
	// +kubebuilder:validation:Pattern=`^[0-9a-f]{4,8}:[0-9a-f]{2}:[0-9a-f]{2}\.[0-7]$`
	Address string `json:"address"`

	// VendorID is the PCI vendor ID, 4 lower-case hex digits without "0x", such as "10de".
	// +kubebuilder:validation:MaxLength=4
	// +kubebuilder:validation:Pattern=`^[0-9a-f]{4}$`
	VendorID string `json:"vendorID"`

	// DeviceID is the PCI device ID, 4 lower-case hex digits without "0x", such as "2331".
	// +kubebuilder:validation:MaxLength=4
	// +kubebuilder:validation:Pattern=`^[0-9a-f]{4}$`
	DeviceID string `json:"deviceID"`

	// ClassCode is the PCI class, subclass and programming interface, 6
	// lower-case hex digits without "0x", such as "030200".
	// +kubebuilder:validation:MaxLength=6
	// +kubebuilder:validation:Pattern=`^[0-9a-f]{6}$`
	ClassCode string `json:"classCode"`

	// NUMANode is the NUMA node the device is attached to, or -1 when it is not known.
	// +kubebuilder:validation:Minimum=-1
	NUMANode int32 `json:"numaNode"`
}

// PCIDeviceRequirement asks for a number of PCI functions that match every ID and class it sets.
// +kubebuilder:validation:XValidation:rule="has(self.vendorID) || has(self.deviceID) || has(self.classCode)",message="set at least one of vendorID, deviceID and classCode"
type PCIDeviceRequirement struct {
	// VendorID is the PCI vendor ID to match, 4 lower-case hex digits without "0x", such as "10de".
	// +optional
	// +kubebuilder:validation:MaxLength=4
	// +kubebuilder:validation:Pattern=`^[0-9a-f]{4}$`
	VendorID string `json:"vendorID,omitempty"`

	// DeviceID is the PCI device ID to match, 4 lower-case hex digits without "0x", such as "2331".
	// +optional
	// +kubebuilder:validation:MaxLength=4
	// +kubebuilder:validation:Pattern=`^[0-9a-f]{4}$`
	DeviceID string `json:"deviceID,omitempty"`

	// ClassCode is a prefix of the PCI class code to match, in lower-case hex
	// without "0x": 2 digits for the class ("03"), 4 with the subclass ("0302")
	// or 6 with the programming interface ("030200").
	// +optional
	// +kubebuilder:validation:MaxLength=6
	// +kubebuilder:validation:Pattern=`^([0-9a-f]{2}|[0-9a-f]{4}|[0-9a-f]{6})$`
	ClassCode string `json:"classCode,omitempty"`

	// MinCount is the minimum number of PCI functions in the report that must
	// match. Every function counts, SR-IOV virtual functions included.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Minimum=1
	MinCount int32 `json:"minCount"`
}
