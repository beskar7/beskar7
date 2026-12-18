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

import "strings"

// TargetImageURLSchemeOCI starts a targetImageURL that names a raw disk image in an OCI registry.
const TargetImageURLSchemeOCI = "oci://"

// HasOCITargetImage reports whether the target image comes from an OCI registry.
func (s *Beskar7MachineSpec) HasOCITargetImage() bool {
	return strings.HasPrefix(s.TargetImageURL, TargetImageURLSchemeOCI)
}
