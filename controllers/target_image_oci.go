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

package controllers

import (
	"fmt"
	"regexp"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
)

// ociTargetImagePattern is the oci:// half of the targetImageURL CRD pattern: registry, repository, optional tag.
var ociTargetImagePattern = regexp.MustCompile(`^oci://[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?` +
	`(:([0-9]{1,4}|[1-5][0-9]{4}|6[0-4][0-9]{3}|65[0-4][0-9]{2}|655[0-2][0-9]|6553[0-5]))?` +
	`(/[a-z0-9]+((\.|_|__|-+)[a-z0-9]+)*)+(:[A-Za-z0-9_][A-Za-z0-9._-]{0,127})?$`)

// validateTargetImageURL checks the target image URL /boot is about to render (contract §5, SEC-7).
func validateTargetImageURL(spec *infrav1.Beskar7MachineSpec) error {
	if !spec.HasOCITargetImage() {
		return validateBootURL("TargetImageURL", spec.TargetImageURL)
	}
	if !ociTargetImagePattern.MatchString(spec.TargetImageURL) {
		return fmt.Errorf("TargetImageURL is not a valid oci://<registry>/<repository>[:<tag>] reference")
	}
	return nil
}
