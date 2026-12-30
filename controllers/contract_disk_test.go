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
	"os"
	"path/filepath"
	"testing"

	infrav1 "github.com/beskar7/beskar7/api/v1beta2"
)

const (
	// goldenDiskRequirementsCmdlinePath is the byte-exact /boot render of a machine with disk requirements (v5.4).
	goldenDiskRequirementsCmdlinePath = "../test/contract/golden_disk_requirements_boot_cmdline.txt"
	// goldenDiskMatchPath holds the matching cases shared with the inspector.
	goldenDiskMatchPath = "../test/contract/golden_disk_match.json"
)

// TestBuildBootIPXEScript_GoldenDiskRequirementsCmdline pins the render to the shared fixture.
func TestBuildBootIPXEScript_GoldenDiskRequirementsCmdline(t *testing.T) {
	golden, err := os.ReadFile(filepath.Clean(goldenDiskRequirementsCmdlinePath))
	if err != nil {
		t.Fatalf("read %s: %v", goldenDiskRequirementsCmdlinePath, err)
	}

	reqs := &infrav1.TargetDiskRequirements{
		MinSizeGB: 400,
		MaxSizeGB: 2000,
		Type:      infrav1.DiskTypeNVMe,
		Model:     "ACME SSD*",
	}
	got := buildBootIPXEScript(bootScriptParams{
		InspectionImageURL: goldenBootInspectionImageURL,
		APIBase:            goldenBootAPIBase,
		Namespace:          goldenBootNamespace,
		HostName:           goldenBootHost,
		Token:              goldenBootToken,
		TargetImageURL:     goldenBootTargetImageURL,
		TargetDigest:       goldenBootTargetDigest,
		ProviderID:         providerID(goldenBootNamespace, goldenBootHost),
		CABase64:           goldenBootCAB64,
		DiskRequirements:   reqs,
		Bootif:             goldenBootBootif,
	})

	if got != string(golden) {
		t.Errorf("render does not match %s\n got: %q\nwant: %q", goldenDiskRequirementsCmdlinePath, got, golden)
	}
}

// TestMatchesTargetDisk_GoldenCases runs the cases the inspector's matcher runs too.
func TestMatchesTargetDisk_GoldenCases(t *testing.T) {
	raw, err := os.ReadFile(filepath.Clean(goldenDiskMatchPath))
	if err != nil {
		t.Fatalf("read %s: %v", goldenDiskMatchPath, err)
	}

	var fixture struct {
		Cases []struct {
			Name        string                         `json:"name"`
			Requirement infrav1.TargetDiskRequirements `json:"requirement"`
			Disk        infrav1.DiskInfo               `json:"disk"`
			Match       bool                           `json:"match"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("decode %s: %v", goldenDiskMatchPath, err)
	}
	if len(fixture.Cases) == 0 {
		t.Fatalf("%s has no cases", goldenDiskMatchPath)
	}

	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			if got := matchesTargetDisk(&tc.Requirement, tc.Disk); got != tc.Match {
				t.Errorf("matchesTargetDisk(%+v, %+v) = %t, want %t", tc.Requirement, tc.Disk, got, tc.Match)
			}
		})
	}
}
