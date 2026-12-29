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

package contract

import (
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

const (
	diskMatchFixturePath          = "golden_disk_match.json"
	diskRequirementsFixturePath   = "golden_disk_requirements_boot_cmdline.txt"
	cmdlineKeyDisk                = "beskar7.disk"
	diskRequirementsFixtureParams = "beskar7.disk-min-gb=400 beskar7.disk-max-gb=2000 " +
		"beskar7.disk-type=NVMe beskar7.disk-model=ACME%20SSD*"
	diskRequirementMaxModelLen = 64
	firstPrintableASCII        = 0x20
	lastPrintableASCII         = 0x7E
)

var diskRequirementTypes = []string{"HDD", "SSD", "NVMe"}

// diskRequirement mirrors hardwareRequirements.targetDisk; nil means the field is not set.
type diskRequirement struct {
	MinSizeGB *int32  `json:"minSizeGB"`
	MaxSizeGB *int32  `json:"maxSizeGB"`
	Type      *string `json:"type"`
	Model     *string `json:"model"`
}

// setFields names the fields the requirement sets.
func (r diskRequirement) setFields() []string {
	var fields []string
	if r.MinSizeGB != nil {
		fields = append(fields, "minSizeGB")
	}
	if r.MaxSizeGB != nil {
		fields = append(fields, "maxSizeGB")
	}
	if r.Type != nil {
		fields = append(fields, "type")
	}
	if r.Model != nil {
		fields = append(fields, "model")
	}

	return fields
}

// invalidReason returns the section 5.1 rule the requirement breaks, or "".
func (r diskRequirement) invalidReason() string {
	if len(r.setFields()) == 0 {
		return "no field is set"
	}
	if r.MinSizeGB != nil && *r.MinSizeGB < 1 {
		return "minSizeGB is below 1"
	}
	if r.MaxSizeGB != nil && *r.MaxSizeGB < 1 {
		return "maxSizeGB is below 1"
	}
	if r.MinSizeGB != nil && r.MaxSizeGB != nil && *r.MinSizeGB > *r.MaxSizeGB {
		return "minSizeGB is above maxSizeGB"
	}
	if r.Type != nil && !slices.Contains(diskRequirementTypes, *r.Type) {
		return "unknown type"
	}
	if r.Model != nil && !validDiskModelPattern(*r.Model) {
		return "model is not 1 to 64 printable ASCII characters"
	}

	return ""
}

func validDiskModelPattern(model string) bool {
	if model == "" || len(model) > diskRequirementMaxModelLen {
		return false
	}

	return !strings.ContainsFunc(model, func(r rune) bool {
		return r < firstPrintableASCII || r > lastPrintableASCII
	})
}

type diskMatchFixture struct {
	Cases []struct {
		Name        string          `json:"name"`
		Requirement diskRequirement `json:"requirement"`
		Disk        *struct {
			Model  *string `json:"model"`
			SizeGB *int32  `json:"sizeGB"`
			Type   *string `json:"type"`
		} `json:"disk"`
		Match *bool `json:"match"`
	} `json:"cases"`
}

// TestGoldenDiskRequirementsBootCmdline_MatchesProvisioningRender keeps the fixture on the provisioning inputs.
func TestGoldenDiskRequirementsBootCmdline_MatchesProvisioningRender(t *testing.T) {
	provisioning, err := os.ReadFile("golden_boot_cmdline.txt")
	if err != nil {
		t.Fatalf("read golden_boot_cmdline.txt: %v", err)
	}

	got, err := os.ReadFile(diskRequirementsFixturePath)
	if err != nil {
		t.Fatalf("read %s: %v", diskRequirementsFixturePath, err)
	}

	fields := strings.Split(string(provisioning), " ")
	for i, field := range fields {
		if key, _, _ := strings.Cut(field, "="); key == cmdlineKeyDisk {
			fields[i] = diskRequirementsFixtureParams
		}
	}

	if want := strings.Join(fields, " "); string(got) != want {
		t.Errorf("%s is not the provisioning render with the disk requirements\n got: %q\nwant: %q",
			diskRequirementsFixturePath, got, want)
	}
}

// TestGoldenDiskMatch_IsWellFormed checks the cases both matchers run, not the matching itself.
func TestGoldenDiskMatch_IsWellFormed(t *testing.T) {
	raw, err := os.ReadFile(diskMatchFixturePath)
	if err != nil {
		t.Fatalf("read %s: %v", diskMatchFixturePath, err)
	}

	var fixture diskMatchFixture
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&fixture); err != nil {
		t.Fatalf("decode %s: %v", diskMatchFixturePath, err)
	}

	names := map[string]bool{}
	matched := map[string]bool{}
	missed := map[string]bool{}
	for _, tc := range fixture.Cases {
		if tc.Name == "" || names[tc.Name] {
			t.Errorf("case name %q is empty or used twice", tc.Name)
		}
		names[tc.Name] = true

		if reason := tc.Requirement.invalidReason(); reason != "" {
			t.Errorf("case %q: %s", tc.Name, reason)
		}
		if tc.Match == nil || tc.Disk == nil || tc.Disk.Model == nil || tc.Disk.SizeGB == nil || tc.Disk.Type == nil {
			t.Errorf("case %q does not set match and every disk field", tc.Name)
			continue
		}

		fields := tc.Requirement.setFields()
		switch {
		case *tc.Match:
			for _, field := range fields {
				matched[field] = true
			}
		case len(fields) == 1:
			missed[fields[0]] = true
		}
	}

	for _, field := range []string{"minSizeGB", "maxSizeGB", "type", "model"} {
		if !matched[field] || !missed[field] {
			t.Errorf("%s needs a case that matches and one that misses on it alone", field)
		}
	}
}
