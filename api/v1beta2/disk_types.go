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

// DiskType is a disk type as the inspection report names it.
// +kubebuilder:validation:Enum=HDD;SSD;NVMe
type DiskType string

const (
	// DiskTypeHDD is a rotational disk.
	DiskTypeHDD DiskType = "HDD"
	// DiskTypeSSD is a solid-state disk that is not an NVMe one.
	DiskTypeSSD DiskType = "SSD"
	// DiskTypeNVMe is an NVMe namespace.
	DiskTypeNVMe DiskType = "NVMe"
)

// TargetDiskRequirements describes the disk the OS image is written to. A disk must meet every field that is set.
// +kubebuilder:validation:XValidation:rule="has(self.minSizeGB) || has(self.maxSizeGB) || has(self.type) || has(self.model)",message="set at least one of minSizeGB, maxSizeGB, type and model"
// +kubebuilder:validation:XValidation:rule="!has(self.minSizeGB) || !has(self.maxSizeGB) || self.minSizeGB <= self.maxSizeGB",message="minSizeGB cannot be above maxSizeGB"
type TargetDiskRequirements struct {
	// MinSizeGB is the smallest size allowed, compared with sizeGB in the
	// inspection report: whole decimal GB, rounded down.
	// +optional
	// +kubebuilder:validation:Minimum=1
	MinSizeGB int32 `json:"minSizeGB,omitempty"`

	// MaxSizeGB is the largest size allowed, compared like minSizeGB.
	// +optional
	// +kubebuilder:validation:Minimum=1
	MaxSizeGB int32 `json:"maxSizeGB,omitempty"`

	// Type is the disk type: HDD, SSD or NVMe. For a RAID volume it is only the
	// kernel's guess, so use the size or the model there.
	// +optional
	Type DiskType `json:"type,omitempty"`

	// Model is matched against the whole model in the inspection report, case
	// included. "*" stands for any run of characters and is the only wildcard.
	// +optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=64
	// +kubebuilder:validation:Pattern=`^[ -~]+$`
	Model string `json:"model,omitempty"`
}
