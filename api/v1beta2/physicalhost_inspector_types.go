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

package v1beta2

// InspectorSpec configures how the inspector boots on this host, for every run:
// a claim's inspection and deploy, a cleaning run and an onboarding run.
type InspectorSpec struct {
	// Console lists the kernel consoles the inspector writes to, each rendered
	// as a console= kernel parameter in the order given, e.g.
	// ["tty0", "ttyS0,115200n8"]. The serial port depends on the hardware:
	// serial-over-LAN is on ttyS0 or ttyS1 depending on the vendor. The last
	// entry becomes /dev/console. When unset, the kernel picks its default
	// console, usually the VGA one only.
	// +kubebuilder:validation:MaxItems=4
	// +kubebuilder:validation:items:MaxLength=32
	// +kubebuilder:validation:items:Pattern=`^[A-Za-z][A-Za-z0-9]{0,15}(,[0-9]{1,7}([noe][5-8]?r?)?)?$`
	// +listType=atomic
	// +optional
	Console []string `json:"console,omitempty"`
}

// InspectorConsole returns spec.inspector.console, or nil when unset.
func (h *PhysicalHost) InspectorConsole() []string {
	if h.Spec.Inspector == nil {
		return nil
	}
	return h.Spec.Inspector.Console
}
