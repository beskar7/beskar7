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

package contract

import (
	"os"
	"strings"
	"testing"
)

const ociFixtureTargetParam = "beskar7.target=oci://registry.example.invalid/images/kairos:v1"

// TestGoldenOCIBootCmdline_MatchesProvisioningRender keeps the OCI fixture on the provisioning fixture's inputs.
func TestGoldenOCIBootCmdline_MatchesProvisioningRender(t *testing.T) {
	provisioning, err := os.ReadFile("golden_boot_cmdline.txt")
	if err != nil {
		t.Fatalf("read golden_boot_cmdline.txt: %v", err)
	}
	oci, err := os.ReadFile("golden_oci_boot_cmdline.txt")
	if err != nil {
		t.Fatalf("read golden_oci_boot_cmdline.txt: %v", err)
	}

	fields := strings.Split(string(provisioning), " ")
	for i, field := range fields {
		if key, _, _ := strings.Cut(field, "="); key == cmdlineKeyTarget {
			fields[i] = ociFixtureTargetParam
		}
	}

	if want := strings.Join(fields, " "); string(oci) != want {
		t.Errorf("golden_oci_boot_cmdline.txt is not the provisioning render with an oci:// target\n"+
			" got: %q\nwant: %q", oci, want)
	}
}
